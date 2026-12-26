package app

import (
	"cmp"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const recentPageSize = 50

type recentEntry struct {
	Name            string    `json:"name"`
	Path            string    `json:"path"`
	ServerPath      string    `json:"serverPath"`
	UploadedBy      string    `json:"uploadedBy,omitempty"`
	Size            int64     `json:"size"`
	ModifiedAt      time.Time `json:"modifiedAt"`
	UploadedAt      time.Time `json:"uploadedAt"`
	MIME            string    `json:"mime,omitempty"`
	Preview         string    `json:"preview,omitempty"`
	PreviewTooLarge bool      `json:"previewTooLarge,omitempty"`
}

type recentStore struct {
	mu             sync.Mutex
	filePath       string
	paths          pathResolver
	maxPreviewSize int64
}

func newRecentStore(metadataDirectory string, paths pathResolver, maxPreviewSize int64) *recentStore {
	return &recentStore{
		filePath:       filepath.Join(metadataDirectory, "recent.json"),
		paths:          paths,
		maxPreviewSize: maxPreviewSize,
	}
}

func (r *recentStore) add(entry recentEntry) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	entries, err := r.readUnlocked()
	if err != nil {
		return err
	}
	filtered := make([]recentEntry, 0, len(entries)+1)
	filtered = append(filtered, entry)
	for _, current := range entries {
		if current.Path != entry.Path {
			filtered = append(filtered, current)
		}
	}
	return writeJSONFileAtomic(r.filePath, filtered, 0o600)
}

type recentPage struct {
	Entries []recentEntry `json:"entries"`
	Next    string        `json:"next,omitempty"`
}

// Compare runs of digits by value so file2 sorts before file10.
func compareRecentNames(a, b string) int {
	a, b = strings.ToLower(a), strings.ToLower(b)
	digits := func(s string) (string, string) {
		i := 0
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
		}
		return strings.TrimLeft(s[:i], "0"), s[i:]
	}
	for len(a) > 0 && len(b) > 0 {
		if a[0] >= '0' && a[0] <= '9' && b[0] >= '0' && b[0] <= '9' {
			x, restA := digits(a)
			y, restB := digits(b)
			if len(x) != len(y) {
				return cmp.Compare(len(x), len(y))
			}
			if x != y {
				return strings.Compare(x, y)
			}
			a, b = restA, restB
			continue
		}
		if a[0] != b[0] {
			return cmp.Compare(a[0], b[0])
		}
		a, b = a[1:], b[1:]
	}
	return cmp.Compare(len(a), len(b))
}

func (r *recentStore) list(rootPath string, includeUploader bool, key, direction, after string) (recentPage, error) {
	r.mu.Lock()
	entries, err := r.readUnlocked()
	r.mu.Unlock()
	if err != nil {
		return recentPage{}, err
	}

	// For name and upload time, only resolve files needed for the requested page.
	candidates := entries[:0]
	seen := make(map[string]bool, len(entries))
	for _, entry := range entries {
		if relative, ok := trimRelativePrefix(entry.Path, rootPath); !ok || relative == "" {
			continue
		}
		// A move may have reused a path from an older, deleted file.
		if seen[entry.Path] {
			continue
		}
		seen[entry.Path] = true
		if key == "size" {
			_, absolute, err := r.paths.resolveExisting(entry.Path)
			if err != nil {
				continue
			}
			info, err := os.Stat(absolute)
			if err != nil || !info.Mode().IsRegular() {
				continue
			}
			entry.Size = info.Size()
		}
		candidates = append(candidates, entry)
	}
	sort.Slice(candidates, func(i, j int) bool {
		a, b := candidates[i], candidates[j]
		var order int
		switch key {
		case "name":
			order = compareRecentNames(a.Name, b.Name)
		case "size":
			order = cmp.Compare(a.Size, b.Size)
		default:
			order = a.UploadedAt.Compare(b.UploadedAt)
		}
		if order == 0 {
			return a.Path < b.Path
		}
		if direction == "asc" {
			return order < 0
		}
		return order > 0
	})

	page := recentPage{Entries: make([]recentEntry, 0, recentPageSize)}
	if after != "" {
		after = joinRelativePath(rootPath, after)
	}
	for _, entry := range candidates {
		if after != "" {
			if entry.Path == after {
				after = ""
			}
			continue
		}
		relative, absolute, err := r.paths.resolveExisting(entry.Path)
		if err != nil {
			continue
		}
		userRelative, ok := trimRelativePrefix(relative, rootPath)
		if !ok || userRelative == "" {
			continue
		}
		info, err := os.Stat(absolute)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if len(page.Entries) == recentPageSize {
			page.Next = page.Entries[recentPageSize-1].Path
			break
		}
		entry.Path = userRelative
		entry.ServerPath = r.paths.serverPath(relative)
		if !includeUploader {
			entry.UploadedBy = ""
		}
		entry.Name = filepath.Base(absolute)
		entry.Size = info.Size()
		entry.ModifiedAt = info.ModTime()
		entry.MIME = mimeTypeForName(entry.Name)
		entry.Preview, entry.PreviewTooLarge = previewKindForSize(
			entry.Name,
			entry.MIME,
			entry.Size,
			r.maxPreviewSize,
		)
		page.Entries = append(page.Entries, entry)
	}
	if after != "" {
		return recentPage{}, errRecentCursor
	}
	return page, nil
}

var errRecentCursor = errors.New("上传记录已变化，请刷新")

func (r *recentStore) remapPaths(remaps []pathRemap) error {
	if len(remaps) == 0 {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()

	entries, err := r.readUnlocked()
	if err != nil {
		return err
	}
	changed := false
	for index := range entries {
		for _, remap := range remaps {
			if entries[index].Path != remap.From &&
				!strings.HasPrefix(entries[index].Path, remap.From+"/") {
				continue
			}
			suffix := strings.TrimPrefix(entries[index].Path, remap.From)
			entries[index].Path = strings.TrimPrefix(path.Clean("/"+remap.To+suffix), "/")
			entries[index].ServerPath = r.paths.serverPath(entries[index].Path)
			entries[index].Name = path.Base(entries[index].Path)
			changed = true
			break
		}
	}
	if !changed {
		return nil
	}
	return writeJSONFileAtomic(r.filePath, entries, 0o600)
}

func (r *recentStore) readUnlocked() ([]recentEntry, error) {
	data, err := os.ReadFile(r.filePath)
	if os.IsNotExist(err) {
		return []recentEntry{}, nil
	}
	if err != nil {
		return nil, err
	}
	var entries []recentEntry
	if err := json.Unmarshal(data, &entries); err != nil {
		return nil, err
	}
	return entries, nil
}

func (s *Server) handleRecent(w http.ResponseWriter, r *http.Request) {
	principal, _, err := s.requestPaths(r)
	if err != nil {
		s.writePathError(w, err)
		return
	}
	query := r.URL.Query()
	key, direction := query.Get("sort"), query.Get("direction")
	if (key != "" && key != "uploadedAt" && key != "size" && key != "name") ||
		(direction != "" && direction != "asc" && direction != "desc") {
		writeError(w, http.StatusBadRequest, errors.New("无效的排序参数"))
		return
	}
	page, err := s.recent.list(principal.RootPath, principal.isAdmin(), key, direction, query.Get("after"))
	if errors.Is(err, errRecentCursor) {
		writeError(w, http.StatusConflict, err)
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, errors.New("无法读取最近上传记录"))
		return
	}
	writeJSON(w, http.StatusOK, page)
}

func writeJSONFileAtomic(filePath string, value any, mode os.FileMode) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	tempPath := filePath + ".tmp"
	if err := os.WriteFile(tempPath, data, mode); err != nil {
		return err
	}
	return os.Rename(tempPath, filePath)
}
