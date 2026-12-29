package app

import (
	"archive/zip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	maxSelectionItems     = 500
	maxArchiveTickets     = 128
	archiveTicketLifetime = 5 * time.Minute
)

type selectionRequest struct {
	Directory string   `json:"directory"`
	Paths     []string `json:"paths"`
}

type selectionTarget struct {
	relative string
	absolute string
	info     os.FileInfo
}

type archiveTicket struct {
	owner     string
	rootPath  string
	directory string
	paths     []string
	expiresAt time.Time
}

type archiveTicketStore struct {
	mu      sync.Mutex
	tickets map[string]archiveTicket
}

func newArchiveTicketStore() *archiveTicketStore {
	return &archiveTicketStore{tickets: make(map[string]archiveTicket)}
}

func (s *archiveTicketStore) create(owner, rootPath, directory string, paths []string) (string, error) {
	id, err := randomID()
	if err != nil {
		return "", err
	}
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	for ticketID, ticket := range s.tickets {
		if !ticket.expiresAt.After(now) {
			delete(s.tickets, ticketID)
		}
	}
	if len(s.tickets) >= maxArchiveTickets {
		var oldestID string
		var oldestExpiry time.Time
		for ticketID, ticket := range s.tickets {
			if oldestID == "" || ticket.expiresAt.Before(oldestExpiry) {
				oldestID = ticketID
				oldestExpiry = ticket.expiresAt
			}
		}
		delete(s.tickets, oldestID)
	}
	s.tickets[id] = archiveTicket{
		owner:     owner,
		rootPath:  rootPath,
		directory: directory,
		paths:     append([]string(nil), paths...),
		expiresAt: now.Add(archiveTicketLifetime),
	}
	return id, nil
}

func (s *archiveTicketStore) get(id string) (archiveTicket, bool) {
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	ticket, ok := s.tickets[id]
	if !ok || !ticket.expiresAt.After(now) {
		delete(s.tickets, id)
		return archiveTicket{}, false
	}
	ticket.paths = append([]string(nil), ticket.paths...)
	return ticket, true
}

func (s *Server) handlePrepareSelectionArchive(w http.ResponseWriter, r *http.Request) {
	principal, paths, err := s.requestPaths(r)
	if err != nil {
		s.writePathError(w, err)
		return
	}
	var request selectionRequest
	if err := decodeJSON(w, r, &request); err != nil {
		writeError(w, http.StatusBadRequest, errors.New("下载选择格式错误"))
		return
	}
	targets, err := s.resolveSelectionTargets(paths, request.Directory, request.Paths)
	if err != nil {
		s.writeSelectionError(w, err)
		return
	}
	targetPaths := make([]string, 0, len(targets))
	for _, target := range targets {
		targetPaths = append(targetPaths, target.relative)
	}
	id, err := s.archiveTickets.create(principal.Username, principal.RootPath, request.Directory, targetPaths)
	if err != nil {
		writeError(w, http.StatusInternalServerError, errors.New("无法准备下载"))
		return
	}
	estimatedSize := estimateSelectionSize(targets)
	archiveName := buildSelectionArchiveName(targets)
	writeJSON(w, http.StatusCreated, map[string]any{
		"url":           "/selection/archive/" + id,
		"name":          archiveName,
		"estimatedSize": estimatedSize,
	})
}

func (s *Server) handleDownloadSelectionArchive(w http.ResponseWriter, r *http.Request) {
	principal, ok := principalFromRequest(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, errors.New("请先登录"))
		return
	}
	id := r.PathValue("id")
	if !validUploadID(id) {
		writeError(w, http.StatusNotFound, errors.New("下载任务不存在或已过期"))
		return
	}
	ticket, ok := s.archiveTickets.get(id)
	if !ok {
		writeError(w, http.StatusNotFound, errors.New("下载任务不存在或已过期"))
		return
	}
	if !principal.FromToken && !principal.isAdmin() && ticket.owner != principal.Username {
		writeError(w, http.StatusNotFound, errors.New("下载任务不存在或已过期"))
		return
	}
	paths, err := s.paths.scoped(ticket.rootPath)
	if err != nil {
		s.writePathError(w, err)
		return
	}
	targets, err := s.resolveSelectionTargets(paths, ticket.directory, ticket.paths)
	if err != nil {
		s.writeSelectionError(w, err)
		return
	}

	name := buildSelectionArchiveName(targets)
	estimatedSize := estimateSelectionSize(targets)
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", contentDispositionHeader("attachment", name))
	w.Header().Set("X-Download-Options", "noopen")
	if estimatedSize > 0 {
		w.Header().Set("X-ClawFiles-Estimated-Size", strconv.FormatInt(estimatedSize, 10))
	}
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Accel-Buffering", "no")

	if r.Method == http.MethodHead {
		return
	}
	audit, finish := s.beginDownloadAudit(w, r, principal, name, "zip", append([]string(nil), ticket.paths...))
	defer finish()
	writer := zip.NewWriter(s.downloadLimiter.wrapDownloadWriter(audit, r))
	for _, target := range targets {
		if err := s.writeArchiveTarget(paths, writer, target); err != nil {
			audit.failed = true
			log.Printf("stream selection archive: %v", err)
			_ = writer.Close()
			return
		}
	}
	if err := writer.Close(); err != nil {
		audit.failed = true
		log.Printf("close selection archive: %v", err)
	}
}

func (s *Server) handleSelectionArchivePlan(w http.ResponseWriter, r *http.Request) {
	principal, ok := principalFromRequest(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, errors.New("请先登录"))
		return
	}
	var request struct {
		ID string `json:"id"`
	}
	if err := decodeJSON(w, r, &request); err != nil || !validUploadID(request.ID) {
		writeError(w, http.StatusBadRequest, errors.New("下载任务无效"))
		return
	}
	ticket, ok := s.archiveTickets.get(request.ID)
	if !ok || (!principal.isAdmin() && ticket.owner != principal.Username) {
		writeError(w, http.StatusNotFound, errors.New("下载任务不存在或已过期"))
		return
	}
	fallbackURL := "/api/selection/archive/" + request.ID
	lanURL := ""
	directURL := ""
	_, endpoint := s.transfer.snapshot()
	if s.config.LANTransferOrigin != "" || endpoint != "" {
		token := s.transfer.signToken("archive", request.ID, ticket.owner, ticket.rootPath, contentTokenLifetime)
		transferPath := fallbackURL + "?transfer_token=" + url.QueryEscape(token)
		if s.config.LANTransferOrigin != "" {
			lanURL = s.config.LANTransferOrigin + transferPath
		}
		if endpoint != "" {
			directURL = endpoint + transferPath
		}
	}
	writeJSON(w, http.StatusOK, map[string]string{
		"lanUrl":      lanURL,
		"directUrl":   directURL,
		"fallbackUrl": fallbackURL,
	})
}

func (s *Server) handleDeleteSelection(w http.ResponseWriter, r *http.Request) {
	_, paths, err := s.requestPaths(r)
	if err != nil {
		s.writePathError(w, err)
		return
	}
	var request selectionRequest
	if err := decodeJSON(w, r, &request); err != nil {
		writeError(w, http.StatusBadRequest, errors.New("删除选择格式错误"))
		return
	}
	audit, finish := s.beginFileAudit(w, r, "delete", request.Paths, "")
	defer finish()
	w = audit

	targets, err := s.resolveSelectionTargets(paths, request.Directory, request.Paths)
	if err != nil {
		s.writeSelectionError(w, err)
		return
	}
	audit.record.Paths = make([]string, 0, len(targets))
	for _, target := range targets {
		audit.record.Paths = append(audit.record.Paths, target.relative)
	}
	deleted := make([]string, 0, len(targets))
	for _, target := range targets {
		relative, absolute, err := paths.resolveExisting(target.relative)
		if err != nil {
			s.writeSelectionError(w, err)
			return
		}
		info, err := os.Lstat(absolute)
		if err != nil {
			s.writeSelectionError(w, err)
			return
		}
		if info.Mode()&os.ModeSymlink != 0 {
			s.writeSelectionError(w, errSymlinkPath)
			return
		}
		if err := os.RemoveAll(absolute); err != nil {
			writeError(w, http.StatusInternalServerError, errors.New("无法删除所选文件"))
			return
		}
		deleted = append(deleted, relative)
		audit.record.Completed = deleted
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": deleted})
}

func buildSelectionArchiveName(targets []selectionTarget) string {
	if len(targets) == 1 {
		base := filepath.Base(targets[0].absolute)
		if base != "" && base != "." && base != "/" {
			return base + ".zip"
		}
	}
	return "clawfiles-" + time.Now().Format("20060102-150405") + ".zip"
}

func estimateSelectionSize(targets []selectionTarget) int64 {
	var total int64
	var files int
	for _, target := range targets {
		if !target.info.IsDir() {
			total += target.info.Size()
			files++
			continue
		}
		_ = filepath.WalkDir(target.absolute, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || d.Type()&os.ModeSymlink != 0 {
				return nil
			}
			if files >= 5000 {
				return fs.SkipAll
			}
			if info, statErr := d.Info(); statErr == nil && info.Mode().IsRegular() {
				total += info.Size()
				files++
			}
			return nil
		})
	}
	return total
}

func (s *Server) resolveSelectionTargets(paths pathResolver, rawDirectory string, rawPaths []string) ([]selectionTarget, error) {
	if len(rawPaths) == 0 {
		return nil, errors.New("请至少选择一个文件或文件夹")
	}
	if len(rawPaths) > maxSelectionItems {
		return nil, fmt.Errorf("一次最多选择 %d 项", maxSelectionItems)
	}
	directory, absoluteDirectory, err := paths.resolveExisting(rawDirectory)
	if err != nil {
		return nil, err
	}
	directoryInfo, err := os.Stat(absoluteDirectory)
	if err != nil {
		return nil, err
	}
	if !directoryInfo.IsDir() {
		return nil, errors.New("选择目录不存在")
	}

	byPath := make(map[string]selectionTarget, len(rawPaths))
	for _, rawPath := range rawPaths {
		relative, absolute, err := paths.resolveExisting(rawPath)
		if err != nil {
			return nil, err
		}
		if relative == "" {
			return nil, errors.New("不能选择根目录")
		}
		parent := strings.TrimPrefix(path.Dir("/"+relative), "/")
		if parent == "." {
			parent = ""
		}
		if parent != directory {
			return nil, errors.New("只能操作当前目录中的项目")
		}
		info, err := os.Stat(absolute)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() && !info.Mode().IsRegular() {
			return nil, errors.New("只能选择普通文件或文件夹")
		}
		byPath[relative] = selectionTarget{
			relative: relative,
			absolute: absolute,
			info:     info,
		}
	}

	targets := make([]selectionTarget, 0, len(byPath))
	for _, target := range byPath {
		targets = append(targets, target)
	}
	sort.Slice(targets, func(i, j int) bool {
		if len(targets[i].relative) != len(targets[j].relative) {
			return len(targets[i].relative) < len(targets[j].relative)
		}
		return targets[i].relative < targets[j].relative
	})

	filtered := make([]selectionTarget, 0, len(targets))
	for _, target := range targets {
		covered := false
		for _, parent := range filtered {
			if strings.HasPrefix(target.relative, parent.relative+"/") {
				covered = true
				break
			}
		}
		if !covered {
			filtered = append(filtered, target)
		}
	}
	return filtered, nil
}

func (s *Server) writeArchiveTarget(paths pathResolver, writer *zip.Writer, target selectionTarget) error {
	archiveRoot := path.Base(target.relative)
	if target.info.Mode().IsRegular() {
		return writeArchiveFile(writer, target.absolute, archiveRoot, target.info)
	}
	return filepath.WalkDir(target.absolute, func(currentPath string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if !paths.withinRoot(currentPath) {
			return errInvalidPath
		}
		if entry.Type()&os.ModeSymlink != 0 {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.IsDir() && !info.Mode().IsRegular() {
			return nil
		}
		relativeToTarget, err := filepath.Rel(target.absolute, currentPath)
		if err != nil {
			return err
		}
		archiveName := archiveRoot
		if relativeToTarget != "." {
			archiveName = filepath.ToSlash(filepath.Join(archiveRoot, relativeToTarget))
		}
		if info.IsDir() {
			header, err := zip.FileInfoHeader(info)
			if err != nil {
				return err
			}
			header.Name = strings.TrimSuffix(filepath.ToSlash(archiveName), "/") + "/"
			_, err = writer.CreateHeader(header)
			return err
		}
		return writeArchiveFile(writer, currentPath, archiveName, info)
	})
}

func writeArchiveFile(writer *zip.Writer, absolutePath, archiveName string, info os.FileInfo) error {
	file, err := os.Open(absolutePath)
	if err != nil {
		return err
	}
	defer file.Close()

	header, err := zip.FileInfoHeader(info)
	if err != nil {
		return err
	}
	header.Name = filepath.ToSlash(archiveName)
	header.Method = zip.Store
	target, err := writer.CreateHeader(header)
	if err != nil {
		return err
	}
	_, err = io.Copy(target, file)
	return err
}

func (s *Server) writeSelectionError(w http.ResponseWriter, err error) {
	switch {
	case os.IsNotExist(err):
		writeError(w, http.StatusNotFound, errors.New("所选文件或文件夹不存在"))
	case errors.Is(err, errInvalidPath), errors.Is(err, errSymlinkPath):
		writeError(w, http.StatusBadRequest, err)
	case os.IsPermission(err):
		writeError(w, http.StatusForbidden, errors.New("没有权限操作所选文件"))
	default:
		writeError(w, http.StatusBadRequest, err)
	}
}
