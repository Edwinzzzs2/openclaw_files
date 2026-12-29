package app

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	metadataDirectoryName      = ".clawfiles"
	uploadExpiry               = 7 * 24 * time.Hour
	uploadChunkReadIdleTimeout = 30 * time.Second
)

type uploadBodyDeadlineReader struct {
	body        io.Reader
	controller  *http.ResponseController
	timeout     time.Duration
	lastRefresh time.Time
}

func (r *uploadBodyDeadlineReader) Read(buffer []byte) (int, error) {
	now := time.Now()
	if now.Sub(r.lastRefresh) >= time.Second {
		_ = r.controller.SetReadDeadline(now.Add(r.timeout))
		r.lastRefresh = now
	}
	return r.body.Read(buffer)
}

type uploadRange struct {
	Start int64 `json:"start"`
	End   int64 `json:"end"`
}

type uploadMetadata struct {
	ID            string        `json:"id"`
	Owner         string        `json:"owner,omitempty"`
	RootPath      string        `json:"rootPath,omitempty"`
	Name          string        `json:"name"`
	Directory     string        `json:"directory"`
	Size          int64         `json:"size"`
	Offset        int64         `json:"offset"`
	UploadedBytes int64         `json:"uploadedBytes,omitempty"`
	Ranges        []uploadRange `json:"ranges,omitempty"`
	LastModified  int64         `json:"lastModified,omitempty"`
	CreatedAt     time.Time     `json:"createdAt"`
	UpdatedAt     time.Time     `json:"updatedAt"`
}

type uploadStatus struct {
	ID            string        `json:"id"`
	Name          string        `json:"name"`
	Directory     string        `json:"directory"`
	Size          int64         `json:"size"`
	Offset        int64         `json:"offset"`
	UploadedBytes int64         `json:"uploadedBytes"`
	Ranges        []uploadRange `json:"ranges,omitempty"`
	ChunkSize     int64         `json:"chunkSize"`
	Completed     bool          `json:"completed"`
	File          *recentEntry  `json:"file,omitempty"`
	TransferToken string        `json:"transferToken,omitempty"`
}

type uploadManager struct {
	directory      string
	paths          pathResolver
	recent         *recentStore
	maxSize        int64
	maxPreviewSize int64
	chunkSize      int64
	locks          sync.Map
}

func newUploadManager(
	directory string,
	paths pathResolver,
	recent *recentStore,
	maxSize int64,
	maxPreviewSize int64,
	chunkSize int64,
) *uploadManager {
	manager := &uploadManager{
		directory:      directory,
		paths:          paths,
		recent:         recent,
		maxSize:        maxSize,
		maxPreviewSize: maxPreviewSize,
		chunkSize:      chunkSize,
	}
	manager.cleanupExpired()
	return manager
}

func (s *Server) handleCreateUpload(w http.ResponseWriter, r *http.Request) {
	principal, paths, err := s.requestPaths(r)
	if err != nil {
		s.writePathError(w, err)
		return
	}
	var request struct {
		Directory    string `json:"directory"`
		Name         string `json:"name"`
		Size         int64  `json:"size"`
		LastModified int64  `json:"lastModified,omitempty"`
	}
	if err := decodeJSON(w, r, &request); err != nil {
		writeError(w, http.StatusBadRequest, errors.New("上传请求格式错误"))
		return
	}
	name, err := cleanFileName(request.Name)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if request.Size < 0 {
		writeError(w, http.StatusBadRequest, errors.New("文件大小无效"))
		return
	}
	if request.Size > s.uploads.maxSize {
		writeError(w, http.StatusRequestEntityTooLarge, fmt.Errorf("文件超过上传上限"))
		return
	}
	relativeDirectory, absoluteDirectory, err := paths.resolveExisting(request.Directory)
	if err != nil {
		s.writePathError(w, err)
		return
	}
	directoryInfo, err := os.Stat(absoluteDirectory)
	if err != nil || !directoryInfo.IsDir() {
		writeError(w, http.StatusBadRequest, errors.New("上传目录不存在"))
		return
	}

	id, err := randomID()
	if err != nil {
		writeError(w, http.StatusInternalServerError, errors.New("无法创建上传任务"))
		return
	}
	now := time.Now().UTC()
	metadata := uploadMetadata{
		ID:           id,
		Owner:        principal.Username,
		RootPath:     principal.RootPath,
		Name:         name,
		Directory:    relativeDirectory,
		Size:         request.Size,
		LastModified: request.LastModified,
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	partFile, err := os.OpenFile(s.uploads.partPath(id), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		writeError(w, http.StatusInternalServerError, errors.New("无法创建临时上传文件"))
		return
	}
	if err := partFile.Close(); err != nil {
		_ = os.Remove(s.uploads.partPath(id))
		writeError(w, http.StatusInternalServerError, errors.New("无法初始化上传任务"))
		return
	}
	if err := s.uploads.save(metadata); err != nil {
		_ = os.Remove(s.uploads.partPath(id))
		writeError(w, http.StatusInternalServerError, errors.New("无法保存上传任务"))
		return
	}

	status := uploadStatusFromMetadata(metadata, s.uploads.chunkSize)
	w.Header().Set("Location", "/api/uploads/"+id)
	w.Header().Set("Upload-Offset", "0")
	w.Header().Set("Upload-Length", strconv.FormatInt(request.Size, 10))

	if request.Size == 0 {
		file, err := s.completeAuditedUpload(r, metadata)
		if err != nil {
			writeError(w, http.StatusInternalServerError, errors.New("无法保存空文件"))
			return
		}
		status.Completed = true
		status.File = &file
	}
	s.attachUploadTransferToken(&status, metadata.Owner, metadata.RootPath)
	writeJSON(w, http.StatusCreated, status)
}

func (s *Server) canAccessUpload(r *http.Request, metadata uploadMetadata) bool {
	principal, ok := principalFromRequest(r)
	if !ok {
		return false
	}
	if principal.FromToken || principal.isAdmin() {
		return true
	}
	return metadata.Owner != "" && metadata.Owner == principal.Username
}

func (s *Server) handleGetUpload(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !validUploadID(id) {
		writeError(w, http.StatusNotFound, errors.New("上传任务不存在"))
		return
	}
	unlock := s.uploads.lock(id)
	defer unlock()

	metadata, err := s.uploads.load(id)
	if err != nil {
		if os.IsNotExist(err) {
			writeError(w, http.StatusNotFound, errors.New("上传任务不存在"))
			return
		}
		writeError(w, http.StatusInternalServerError, errors.New("无法读取上传任务"))
		return
	}
	if !s.canAccessUpload(r, metadata) {
		writeError(w, http.StatusNotFound, errors.New("上传任务不存在"))
		return
	}
	w.Header().Set("Upload-Offset", strconv.FormatInt(metadata.Offset, 10))
	w.Header().Set("Upload-Length", strconv.FormatInt(metadata.Size, 10))
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	status := uploadStatusFromMetadata(metadata, s.uploads.chunkSize)
	s.attachUploadTransferToken(&status, metadata.Owner, metadata.RootPath)
	writeJSON(w, http.StatusOK, status)
}

func (s *Server) handlePatchUpload(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !validUploadID(id) {
		writeError(w, http.StatusNotFound, errors.New("上传任务不存在"))
		return
	}
	if contentType := strings.ToLower(strings.TrimSpace(strings.Split(r.Header.Get("Content-Type"), ";")[0])); contentType != "application/offset+octet-stream" {
		writeError(w, http.StatusUnsupportedMediaType, errors.New("上传分块格式错误"))
		return
	}
	offset, err := strconv.ParseInt(r.Header.Get("Upload-Offset"), 10, 64)
	if err != nil || offset < 0 {
		writeError(w, http.StatusBadRequest, errors.New("上传偏移量无效"))
		return
	}
	declaredChunkLength := r.ContentLength
	if headerValue := strings.TrimSpace(r.Header.Get("Upload-Chunk-Length")); headerValue != "" {
		headerLength, err := strconv.ParseInt(headerValue, 10, 64)
		if err != nil || headerLength <= 0 {
			writeError(w, http.StatusBadRequest, errors.New("上传分块长度无效"))
			return
		}
		if r.ContentLength > 0 && r.ContentLength != headerLength {
			writeError(w, http.StatusBadRequest, errors.New("上传分块长度不一致"))
			return
		}
		declaredChunkLength = headerLength
	}
	if declaredChunkLength <= 0 {
		writeError(w, http.StatusLengthRequired, errors.New("上传分块不能为空"))
		return
	}

	unlock := s.uploads.lock(id)
	metadata, err := s.uploads.load(id)
	unlock()
	if err != nil {
		if os.IsNotExist(err) {
			writeError(w, http.StatusNotFound, errors.New("上传任务不存在"))
			return
		}
		writeError(w, http.StatusInternalServerError, errors.New("无法读取上传任务"))
		return
	}
	if !s.canAccessUpload(r, metadata) {
		writeError(w, http.StatusNotFound, errors.New("上传任务不存在"))
		return
	}
	if metadata.Offset >= metadata.Size {
		writeError(w, http.StatusConflict, errors.New("上传任务已经完成"))
		return
	}
	if offset >= metadata.Size || declaredChunkLength > metadata.Size-offset {
		writeError(w, http.StatusBadRequest, errors.New("上传分块超出文件大小范围"))
		return
	}
	if declaredChunkLength > s.uploads.chunkSize {
		writeError(w, http.StatusRequestEntityTooLarge, errors.New("上传分块超过允许大小"))
		return
	}

	file, err := os.OpenFile(s.uploads.partPath(id), os.O_WRONLY, 0o600)
	if err != nil {
		if os.IsNotExist(err) {
			writeError(w, http.StatusNotFound, errors.New("上传任务不存在"))
			return
		}
		writeError(w, http.StatusInternalServerError, errors.New("无法打开临时上传文件"))
		return
	}
	responseController := http.NewResponseController(w)
	deadlineSet := responseController.SetReadDeadline(
		time.Now().Add(uploadChunkReadIdleTimeout),
	) == nil
	bodyReader := io.Reader(r.Body)
	if deadlineSet {
		bodyReader = &uploadBodyDeadlineReader{
			body:       r.Body,
			controller: responseController,
			timeout:    uploadChunkReadIdleTimeout,
		}
	}
	// Stop as soon as the declared chunk is complete. Some mobile WebViews and
	// reverse proxies delay the final request-body EOF even after all bytes have
	// arrived, which otherwise leaves a completed chunk waiting indefinitely.
	written, copyErr := writeChunkAt(file, bodyReader, offset, declaredChunkLength)
	if deadlineSet {
		_ = responseController.SetReadDeadline(time.Time{})
	}
	closeErr := file.Close()
	if copyErr != nil || written != declaredChunkLength || closeErr != nil {
		log.Printf(
			"upload chunk failed id=%s offset=%d declared=%d written=%d error=%v",
			id,
			offset,
			declaredChunkLength,
			written,
			copyErr,
		)
		writeError(w, http.StatusBadRequest, errors.New("上传分块不完整，请重试"))
		return
	}

	unlock = s.uploads.lock(id)
	defer unlock()

	metadata, err = s.uploads.load(id)
	if err != nil {
		if os.IsNotExist(err) {
			writeError(w, http.StatusNotFound, errors.New("上传任务不存在"))
			return
		}
		writeError(w, http.StatusInternalServerError, errors.New("无法读取上传任务"))
		return
	}
	if !s.canAccessUpload(r, metadata) {
		writeError(w, http.StatusNotFound, errors.New("上传任务不存在"))
		return
	}

	if len(metadata.Ranges) == 0 && metadata.Offset > 0 {
		metadata.Ranges = []uploadRange{{Start: 0, End: metadata.Offset}}
	}
	metadata.Ranges = mergeUploadRange(metadata.Ranges, offset, offset+written)
	metadata.Offset, metadata.UploadedBytes = uploadProgressFromRanges(metadata.Ranges)
	metadata.UpdatedAt = time.Now().UTC()
	if err := s.uploads.save(metadata); err != nil {
		writeError(w, http.StatusInternalServerError, errors.New("无法保存上传进度"))
		return
	}

	status := uploadStatusFromMetadata(metadata, s.uploads.chunkSize)
	w.Header().Set("Upload-Offset", strconv.FormatInt(metadata.Offset, 10))
	if metadata.Offset == metadata.Size {
		if err := syncFile(s.uploads.partPath(id)); err != nil {
			writeError(w, http.StatusInternalServerError, errors.New("上传完成但刷盘失败"))
			return
		}
		completedFile, err := s.completeAuditedUpload(r, metadata)
		if err != nil {
			writeError(w, http.StatusInternalServerError, errors.New("上传完成但文件落盘失败"))
			return
		}
		status.Completed = true
		status.File = &completedFile
	}
	s.attachUploadTransferToken(&status, metadata.Owner, metadata.RootPath)
	writeJSON(w, http.StatusOK, status)
}

func (s *Server) handleDeleteUpload(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !validUploadID(id) {
		writeError(w, http.StatusNotFound, errors.New("上传任务不存在"))
		return
	}
	unlock := s.uploads.lock(id)
	defer unlock()

	if metadata, err := s.uploads.load(id); err == nil {
		if !s.canAccessUpload(r, metadata) {
			writeError(w, http.StatusNotFound, errors.New("上传任务不存在"))
			return
		}
	}

	metadataErr := os.Remove(s.uploads.metadataPath(id))
	partErr := os.Remove(s.uploads.partPath(id))
	if os.IsNotExist(metadataErr) && os.IsNotExist(partErr) {
		writeError(w, http.StatusNotFound, errors.New("上传任务不存在"))
		return
	}
	if metadataErr != nil && !os.IsNotExist(metadataErr) {
		writeError(w, http.StatusInternalServerError, errors.New("无法取消上传任务"))
		return
	}
	if partErr != nil && !os.IsNotExist(partErr) {
		writeError(w, http.StatusInternalServerError, errors.New("无法清理临时上传文件"))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (u *uploadManager) complete(metadata uploadMetadata) (recentEntry, error) {
	scopedPaths := u.paths
	if metadata.RootPath != "" {
		if _, err := u.paths.ensureSubdirectory(metadata.RootPath); err != nil {
			return recentEntry{}, err
		}
		var err error
		scopedPaths, err = u.paths.scoped(metadata.RootPath)
		if err != nil {
			return recentEntry{}, err
		}
	}
	relativeDirectory, absoluteDirectory, err := scopedPaths.resolveExisting(metadata.Directory)
	if err != nil {
		return recentEntry{}, err
	}
	info, err := os.Stat(absoluteDirectory)
	if err != nil || !info.IsDir() {
		return recentEntry{}, errors.New("上传目标目录不存在")
	}

	source := u.partPath(metadata.ID)
	finalName, finalPath, err := u.linkWithAvailableName(scopedPaths, source, absoluteDirectory, metadata.Name)
	if err != nil {
		return recentEntry{}, err
	}
	if err := os.Remove(source); err != nil && !os.IsNotExist(err) {
		log.Printf("remove completed upload temp file %s: %v", metadata.ID, err)
	}
	if err := os.Remove(u.metadataPath(metadata.ID)); err != nil && !os.IsNotExist(err) {
		log.Printf("remove completed upload metadata %s: %v", metadata.ID, err)
	}

	info, err = os.Stat(finalPath)
	if err != nil {
		return recentEntry{}, err
	}
	userRelative := filepath.ToSlash(filepath.Join(relativeDirectory, finalName))
	globalRelative := joinRelativePath(metadata.RootPath, userRelative)
	entry := recentEntry{
		Name:       finalName,
		Path:       userRelative,
		ServerPath: scopedPaths.serverPath(userRelative),
		UploadedBy: metadata.Owner,
		Size:       info.Size(),
		ModifiedAt: info.ModTime(),
		UploadedAt: time.Now().UTC(),
		MIME:       mimeTypeForName(finalName),
	}
	entry.Preview, entry.PreviewTooLarge = previewKindForSize(
		finalName,
		entry.MIME,
		entry.Size,
		u.maxPreviewSize,
	)
	storedEntry := entry
	storedEntry.Path = globalRelative
	storedEntry.ServerPath = u.paths.serverPath(globalRelative)
	if err := u.recent.add(storedEntry); err != nil {
		log.Printf("save recent upload %s: %v", globalRelative, err)
	}
	return entry, nil
}

func (u *uploadManager) linkWithAvailableName(paths pathResolver, source, directory, originalName string) (string, string, error) {
	extension := filepath.Ext(originalName)
	base := strings.TrimSuffix(originalName, extension)
	for index := 0; index < 10000; index++ {
		name := originalName
		if index > 0 {
			name = fmt.Sprintf("%s (%d)%s", base, index, extension)
		}
		target := filepath.Join(directory, name)
		if !paths.withinRoot(target) {
			return "", "", errInvalidPath
		}
		err := os.Link(source, target)
		if err == nil {
			return name, target, nil
		}
		if os.IsExist(err) {
			continue
		}
		return "", "", err
	}
	return "", "", errors.New("同名文件过多")
}

func (u *uploadManager) save(metadata uploadMetadata) error {
	return writeJSONFileAtomic(u.metadataPath(metadata.ID), metadata, 0o600)
}

func (u *uploadManager) load(id string) (uploadMetadata, error) {
	var metadata uploadMetadata
	data, err := os.ReadFile(u.metadataPath(id))
	if err != nil {
		return metadata, err
	}
	if err := json.Unmarshal(data, &metadata); err != nil {
		return metadata, err
	}
	if metadata.ID != id {
		return metadata, errors.New("上传任务元数据不匹配")
	}
	return metadata, nil
}

func (u *uploadManager) metadataPath(id string) string {
	return filepath.Join(u.directory, id+".json")
}

func (u *uploadManager) partPath(id string) string {
	return filepath.Join(u.directory, id+".part")
}

func (u *uploadManager) lock(id string) func() {
	value, _ := u.locks.LoadOrStore(id, &sync.Mutex{})
	mutex := value.(*sync.Mutex)
	mutex.Lock()
	return func() {
		mutex.Unlock()
	}
}

func (u *uploadManager) cleanupExpired() {
	entries, err := os.ReadDir(u.directory)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-uploadExpiry)
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		id := strings.TrimSuffix(entry.Name(), ".json")
		if !validUploadID(id) {
			continue
		}
		metadata, err := u.load(id)
		if err != nil || metadata.UpdatedAt.Before(cutoff) {
			_ = os.Remove(u.metadataPath(id))
			_ = os.Remove(u.partPath(id))
		}
	}
}

func uploadStatusFromMetadata(metadata uploadMetadata, chunkSize int64) uploadStatus {
	ranges := metadata.Ranges
	if len(ranges) == 0 && metadata.Offset > 0 {
		ranges = []uploadRange{{Start: 0, End: metadata.Offset}}
	}
	uploadedBytes := metadata.UploadedBytes
	if uploadedBytes == 0 && metadata.Offset > 0 {
		uploadedBytes = metadata.Offset
	}
	return uploadStatus{
		ID:            metadata.ID,
		Name:          metadata.Name,
		Directory:     metadata.Directory,
		Size:          metadata.Size,
		Offset:        metadata.Offset,
		UploadedBytes: uploadedBytes,
		Ranges:        append([]uploadRange(nil), ranges...),
		ChunkSize:     chunkSize,
	}
}

func writeChunkAt(file *os.File, body io.Reader, offset, length int64) (int64, error) {
	buffer := make([]byte, 256*1024)
	var written int64
	for written < length {
		remaining := length - written
		slice := buffer
		if int64(len(slice)) > remaining {
			slice = slice[:remaining]
		}
		n, readErr := body.Read(slice)
		if n > 0 {
			wn, writeErr := file.WriteAt(slice[:n], offset+written)
			written += int64(wn)
			if writeErr != nil {
				return written, writeErr
			}
			if wn != n {
				return written, io.ErrShortWrite
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) && written == length {
				return written, nil
			}
			return written, readErr
		}
	}
	return written, nil
}

func syncFile(path string) error {
	file, err := os.OpenFile(path, os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	syncErr := file.Sync()
	closeErr := file.Close()
	if syncErr != nil {
		return syncErr
	}
	return closeErr
}

func mergeUploadRange(ranges []uploadRange, start, end int64) []uploadRange {
	if end <= start {
		return ranges
	}
	combined := make([]uploadRange, 0, len(ranges)+1)
	combined = append(combined, ranges...)
	combined = append(combined, uploadRange{Start: start, End: end})
	sort.Slice(combined, func(i, j int) bool {
		if combined[i].Start != combined[j].Start {
			return combined[i].Start < combined[j].Start
		}
		return combined[i].End < combined[j].End
	})
	merged := make([]uploadRange, 0, len(combined))
	for _, r := range combined {
		if len(merged) == 0 || r.Start > merged[len(merged)-1].End {
			merged = append(merged, r)
		} else if r.End > merged[len(merged)-1].End {
			merged[len(merged)-1].End = r.End
		}
	}
	return merged
}

func uploadProgressFromRanges(ranges []uploadRange) (int64, int64) {
	var uploadedBytes int64
	for _, r := range ranges {
		if r.End > r.Start {
			uploadedBytes += r.End - r.Start
		}
	}
	var contiguousOffset int64
	if len(ranges) > 0 && ranges[0].Start == 0 {
		contiguousOffset = ranges[0].End
	}
	return contiguousOffset, uploadedBytes
}

func randomID() (string, error) {
	buffer := make([]byte, 16)
	if _, err := rand.Read(buffer); err != nil {
		return "", err
	}
	return hex.EncodeToString(buffer), nil
}

func validUploadID(value string) bool {
	if len(value) != 32 {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}
