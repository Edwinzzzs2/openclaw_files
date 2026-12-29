package app

import (
	"bufio"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	downloadAuditRetentionDays = 90
	downloadAuditPageSize      = 50
)

type downloadAuditRecord struct {
	Action      string    `json:"action,omitempty"`
	Destination string    `json:"destination,omitempty"`
	Completed   []string  `json:"completed,omitempty"`
	Username    string    `json:"username"`
	Name        string    `json:"name"`
	Paths       []string  `json:"paths"`
	Kind        string    `json:"kind"`
	Network     string    `json:"network"`
	Bytes       int64     `json:"bytes"`
	Status      string    `json:"status"`
	HTTPStatus  int       `json:"httpStatus"`
	StartedAt   time.Time `json:"startedAt"`
	FinishedAt  time.Time `json:"finishedAt"`
}

type downloadAuditStore struct {
	mu  sync.Mutex
	dir string
}

func newDownloadAuditStore(metadataDirectory string) *downloadAuditStore {
	return &downloadAuditStore{dir: filepath.Join(metadataDirectory, "download-audit")}
}

func (s *downloadAuditStore) pruneLocked(now time.Time) error {
	entries, err := os.ReadDir(s.dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	cutoff := now.UTC().Truncate(24*time.Hour).AddDate(0, 0, 1-downloadAuditRetentionDays)
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".jsonl") {
			continue
		}
		day, err := time.Parse("2006-01-02", strings.TrimSuffix(entry.Name(), ".jsonl"))
		if err == nil && day.Before(cutoff) {
			if err := os.Remove(filepath.Join(s.dir, entry.Name())); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}
	return nil
}

func (s *downloadAuditStore) append(record downloadAuditRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	record.FinishedAt = time.Now().UTC()
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return err
	}
	if err := s.pruneLocked(record.FinishedAt); err != nil {
		log.Printf("prune download audit: %v", err)
	}
	encoded, err := json.Marshal(record)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(s.dir, record.FinishedAt.Format("2006-01-02")+".jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(append(encoded, '\n'))
	closeErr := f.Close()
	if err != nil {
		return err
	}
	return closeErr
}

type downloadAuditFilter struct {
	downloadsOnly              bool
	username, filename, status string
	from, until                time.Time
	offset                     int
}

func (f downloadAuditFilter) matches(r downloadAuditRecord) bool {
	if f.downloadsOnly && r.Action != "download" {
		return false
	}
	if f.username != "" && !strings.Contains(strings.ToLower(r.Username), f.username) {
		return false
	}
	if f.status != "" && r.Status != f.status {
		return false
	}
	if !f.from.IsZero() && r.FinishedAt.Before(f.from) {
		return false
	}
	if !f.until.IsZero() && !r.FinishedAt.Before(f.until) {
		return false
	}
	if f.filename != "" {
		if strings.Contains(strings.ToLower(r.Name), f.filename) || strings.Contains(strings.ToLower(r.Destination), f.filename) {
			return true
		}
		for _, p := range r.Paths {
			if strings.Contains(strings.ToLower(p), f.filename) {
				return true
			}
		}
		return false
	}
	return true
}

// Newest first, read at most one day's log into memory at a time.
func (s *downloadAuditStore) list(f downloadAuditFilter) ([]downloadAuditRecord, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]downloadAuditRecord, 0, downloadAuditPageSize)
	if err := s.pruneLocked(time.Now()); err != nil {
		return nil, false, err
	}
	entries, err := os.ReadDir(s.dir)
	if errors.Is(err, os.ErrNotExist) {
		return out, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	skip := f.offset
	for i := len(entries) - 1; i >= 0; i-- {
		entry := entries[i]
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".jsonl") {
			continue
		}
		day, err := time.Parse("2006-01-02", strings.TrimSuffix(entry.Name(), ".jsonl"))
		if err != nil {
			continue
		}
		if (!f.from.IsZero() && !day.AddDate(0, 0, 1).After(f.from)) || (!f.until.IsZero() && !day.Before(f.until)) {
			continue
		}
		file, err := os.Open(filepath.Join(s.dir, entry.Name()))
		if err != nil {
			return nil, false, err
		}
		var matches []downloadAuditRecord
		scanner := bufio.NewScanner(file)
		scanner.Buffer(make([]byte, 64*1024), 8*1024*1024)
		for scanner.Scan() {
			var r downloadAuditRecord
			if json.Unmarshal(scanner.Bytes(), &r) != nil {
				continue
			}
			if r.Action == "" {
				r.Action = "download" // Legacy download-only logs.
			}
			if f.matches(r) {
				matches = append(matches, r)
			}
		}
		err = scanner.Err()
		file.Close()
		if err != nil {
			return nil, false, err
		}
		for j := len(matches) - 1; j >= 0; j-- {
			if skip > 0 {
				skip--
				continue
			}
			if len(out) == downloadAuditPageSize {
				return out, true, nil
			}
			out = append(out, matches[j])
		}
	}
	return out, false, nil
}

func (s *Server) handleListOperationAudit(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	// In unauthenticated installation mode, do not expose cross-user history.
	if !s.auth.enabled() {
		writeError(w, http.StatusForbidden, errors.New("请先启用管理员登录认证"))
		return
	}
	q := r.URL.Query()
	f := downloadAuditFilter{username: strings.ToLower(strings.TrimSpace(q.Get("username"))), filename: strings.ToLower(strings.TrimSpace(q.Get("filename"))), status: q.Get("status")}
	var err error
	f.downloadsOnly = r.URL.Path == "/api/admin/download-audit"
	if raw := q.Get("from"); raw != "" {
		f.from, err = time.Parse(time.RFC3339, raw)
		if err != nil {
			writeError(w, http.StatusBadRequest, errors.New("起始时间无效"))
			return
		}
	}
	if raw := q.Get("until"); raw != "" {
		f.until, err = time.Parse(time.RFC3339, raw)
		if err != nil {
			writeError(w, http.StatusBadRequest, errors.New("结束时间无效"))
			return
		}
	}
	if !f.from.IsZero() && !f.until.IsZero() && !f.from.Before(f.until) {
		writeError(w, http.StatusBadRequest, errors.New("时间范围无效"))
		return
	}
	if raw := q.Get("offset"); raw != "" {
		f.offset, err = strconv.Atoi(raw)
		if err != nil || f.offset < 0 {
			writeError(w, http.StatusBadRequest, errors.New("分页参数无效"))
			return
		}
	}
	switch f.status {
	case "", "complete", "partial", "interrupted", "failed":
	default:
		writeError(w, http.StatusBadRequest, errors.New("状态无效"))
		return
	}
	records, more, err := s.downloadAudit.list(f)
	if err != nil {
		log.Printf("read download audit: %v", err)
		writeError(w, http.StatusInternalServerError, errors.New("无法读取操作日志"))
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	writeJSON(w, http.StatusOK, map[string]any{"records": records, "hasMore": more, "nextOffset": f.offset + len(records)})
}

// Count bytes actually accepted by the underlying HTTP writer, after throttling.
type downloadAuditWriter struct {
	http.ResponseWriter
	status int
	bytes  int64
	failed bool
}

func (w *downloadAuditWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w *downloadAuditWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
		w.ResponseWriter.WriteHeader(status)
	}
}
func (w *downloadAuditWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	n, err := w.ResponseWriter.Write(p)
	w.bytes += int64(n)
	if err != nil || n != len(p) {
		w.failed = true
	}
	return n, err
}
func (w *downloadAuditWriter) Flush() {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (s *Server) beginDownloadAudit(w http.ResponseWriter, r *http.Request, principal authPrincipal, name, kind string, paths []string) (*downloadAuditWriter, func()) {
	writer := &downloadAuditWriter{ResponseWriter: w}
	record := downloadAuditRecord{Action: "download", Username: principal.Username, Name: name, Kind: kind, Paths: paths, Network: "lan", StartedAt: time.Now().UTC()}
	if s.downloadLimiter.isExternalRequest(r) {
		record.Network = "external"
	}
	return writer, func() {
		if r.Method != http.MethodGet || writer.status == http.StatusNotModified {
			return
		}
		record.HTTPStatus = writer.status
		record.Bytes = writer.bytes
		record.Status = "complete"
		switch {
		case r.Context().Err() != nil:
			record.Status = "interrupted"
		case writer.status >= 400 || writer.status == 0:
			record.Status = "failed"
			record.Bytes = 0
		case writer.failed:
			record.Status = "failed"
		case writer.status == http.StatusPartialContent:
			record.Status = "partial"
		}
		if size, err := strconv.ParseInt(writer.Header().Get("Content-Length"), 10, 64); err == nil && record.Bytes != size && (record.Status == "complete" || record.Status == "partial") {
			record.Status = "interrupted"
		}
		if err := s.downloadAudit.append(record); err != nil {
			log.Printf("write download audit: %v", err)
		}
	}
}
