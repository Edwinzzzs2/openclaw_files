package app

import (
	"log"
	"net/http"
	"time"
)

// File paths are relative to the user's root, as in the download history.
type fileAuditWriter struct {
	http.ResponseWriter
	record downloadAuditRecord
}

func (a *fileAuditWriter) WriteHeader(status int) {
	a.record.HTTPStatus = status
	a.ResponseWriter.WriteHeader(status)
}

func (s *Server) beginFileAudit(w http.ResponseWriter, r *http.Request, action string, paths []string, destination string) (*fileAuditWriter, func()) {
	principal, _ := principalFromRequest(r)
	a := &fileAuditWriter{ResponseWriter: w, record: downloadAuditRecord{
		Action: action, Username: principal.Username, Paths: paths,
		Destination: destination, StartedAt: time.Now().UTC(),
	}}
	return a, func() {
		switch {
		case a.record.HTTPStatus >= 200 && a.record.HTTPStatus < 300:
			a.record.Status = "complete"
			a.record.Completed = nil
		case len(a.record.Completed) > 0:
			a.record.Status = "partial"
		default:
			a.record.Status = "failed"
		}
		s.saveFileAudit(r, a.record)
	}
}

func (s *Server) saveFileAudit(r *http.Request, record downloadAuditRecord) {
	record.Network = "lan"
	if s.downloadLimiter.isExternalRequest(r) {
		record.Network = "external"
	}
	if err := s.downloadAudit.append(record); err != nil {
		log.Printf("write operation audit: %v", err)
	}
}

// Record one final result per upload, not one event per HTTP or WebSocket chunk.
func (s *Server) completeAuditedUpload(r *http.Request, metadata uploadMetadata) (recentEntry, error) {
	record := downloadAuditRecord{
		Action: "upload", Username: metadata.Owner, StartedAt: metadata.CreatedAt,
		Paths: []string{joinRelativePath(metadata.Directory, metadata.Name)}, Status: "failed",
	}
	file, err := s.uploads.complete(metadata)
	if err == nil {
		record.Paths[0] = file.Path
		record.Status = "complete"
		record.Bytes = file.Size
	}
	s.saveFileAudit(r, record)
	return file, err
}
