package app

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
)

type failAfterDataReader struct {
	data []byte
}

func (r *failAfterDataReader) Read(buffer []byte) (int, error) {
	if len(r.data) == 0 {
		return 0, errors.New("server read past declared chunk length")
	}
	count := copy(buffer, r.data)
	r.data = r.data[count:]
	return count, nil
}

func TestUploadAcceptsUnknownContentLength(t *testing.T) {
	storageRoot := t.TempDir()
	handler, err := NewServer(Config{
		StorageRoot:     storageRoot,
		HostPathPrefix:  storageRoot,
		MaxUploadSize:   1024 * 1024,
		UploadChunkSize: 1024 * 1024,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	createBody := bytes.NewBufferString(`{"directory":"","name":"mobile.txt","size":6}`)
	createRequest := httptest.NewRequest(http.MethodPost, "/api/uploads", createBody)
	createRequest.Header.Set("Content-Type", "application/json")
	createRequest.Header.Set("X-ClawFiles-Request", "1")
	createResponse := httptest.NewRecorder()
	handler.ServeHTTP(createResponse, createRequest)
	if createResponse.Code != http.StatusCreated {
		t.Fatalf("create upload returned %d: %s", createResponse.Code, createResponse.Body.String())
	}

	var upload uploadStatus
	if err := json.Unmarshal(createResponse.Body.Bytes(), &upload); err != nil {
		t.Fatalf("decode create upload response: %v", err)
	}

	chunkRequest := httptest.NewRequest(
		http.MethodPatch,
		"/api/uploads/"+upload.ID,
		&failAfterDataReader{data: []byte("mobile")},
	)
	chunkRequest.ContentLength = -1
	chunkRequest.TransferEncoding = []string{"chunked"}
	chunkRequest.Header.Set("Content-Type", "application/offset+octet-stream")
	chunkRequest.Header.Set("Upload-Offset", "0")
	chunkRequest.Header.Set("Upload-Chunk-Length", "6")
	chunkRequest.Header.Set("X-ClawFiles-Request", "1")
	chunkResponse := httptest.NewRecorder()
	handler.ServeHTTP(chunkResponse, chunkRequest)
	if chunkResponse.Code != http.StatusOK {
		t.Fatalf("upload chunk returned %d: %s", chunkResponse.Code, chunkResponse.Body.String())
	}

	content, err := os.ReadFile(filepath.Join(storageRoot, "mobile.txt"))
	if err != nil {
		t.Fatalf("read completed upload: %v", err)
	}
	if string(content) != "mobile" {
		t.Fatalf("completed upload contains %q", content)
	}
}

func TestUploadSupportsParallelOutOfOrderChunks(t *testing.T) {
	storageRoot := t.TempDir()
	handler, err := NewServer(Config{
		StorageRoot:     storageRoot,
		HostPathPrefix:  storageRoot,
		MaxUploadSize:   10 * 1024 * 1024,
		UploadChunkSize: 1 * 1024 * 1024,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	payload := bytes.Repeat([]byte("0123456789abcdef"), 16*1024) // 256 KiB
	chunkSize := 64 * 1024                                       // 4 chunks of 64 KiB

	createBody := bytes.NewBufferString(`{"directory":"","name":"parallel.bin","size":` + strconv.Itoa(len(payload)) + `}`)
	createRequest := httptest.NewRequest(http.MethodPost, "/api/uploads", createBody)
	createRequest.Header.Set("Content-Type", "application/json")
	createRequest.Header.Set("X-ClawFiles-Request", "1")
	createResponse := httptest.NewRecorder()
	handler.ServeHTTP(createResponse, createRequest)
	if createResponse.Code != http.StatusCreated {
		t.Fatalf("create upload returned %d: %s", createResponse.Code, createResponse.Body.String())
	}
	var upload uploadStatus
	if err := json.Unmarshal(createResponse.Body.Bytes(), &upload); err != nil {
		t.Fatalf("decode create upload response: %v", err)
	}

	// Send chunks 3, 1, 2 in parallel first (leaving gap at chunk 0), then verify GET status ranges.
	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for _, index := range []int{3, 1, 2} {
		wg.Add(1)
		go func(chunkIndex int) {
			defer wg.Done()
			start := chunkIndex * chunkSize
			end := start + chunkSize
			req := httptest.NewRequest(http.MethodPatch, "/api/uploads/"+upload.ID, bytes.NewReader(payload[start:end]))
			req.Header.Set("Content-Type", "application/offset+octet-stream")
			req.Header.Set("Upload-Offset", strconv.Itoa(start))
			req.Header.Set("Upload-Chunk-Length", strconv.Itoa(chunkSize))
			req.Header.Set("X-ClawFiles-Request", "1")
			res := httptest.NewRecorder()
			handler.ServeHTTP(res, req)
			if res.Code != http.StatusOK {
				errs <- errors.New(res.Body.String())
			}
		}(index)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("parallel chunk failed: %v", err)
	}

	getReq := httptest.NewRequest(http.MethodGet, "/api/uploads/"+upload.ID, nil)
	getRes := httptest.NewRecorder()
	handler.ServeHTTP(getRes, getReq)
	if getRes.Code != http.StatusOK {
		t.Fatalf("get upload status=%d", getRes.Code)
	}
	var midStatus uploadStatus
	if err := json.Unmarshal(getRes.Body.Bytes(), &midStatus); err != nil {
		t.Fatalf("decode mid status: %v", err)
	}
	if midStatus.Offset != 0 || midStatus.UploadedBytes != int64(3*chunkSize) {
		t.Fatalf("expected offset=0 uploadedBytes=%d, got offset=%d uploadedBytes=%d ranges=%+v",
			3*chunkSize, midStatus.Offset, midStatus.UploadedBytes, midStatus.Ranges)
	}
	if len(midStatus.Ranges) != 1 || midStatus.Ranges[0].Start != int64(chunkSize) || midStatus.Ranges[0].End != int64(len(payload)) {
		t.Fatalf("unexpected merged ranges: %+v", midStatus.Ranges)
	}

	// Send final missing chunk 0 to complete the file.
	finalReq := httptest.NewRequest(http.MethodPatch, "/api/uploads/"+upload.ID, bytes.NewReader(payload[:chunkSize]))
	finalReq.Header.Set("Content-Type", "application/offset+octet-stream")
	finalReq.Header.Set("Upload-Offset", "0")
	finalReq.Header.Set("Upload-Chunk-Length", strconv.Itoa(chunkSize))
	finalReq.Header.Set("X-ClawFiles-Request", "1")
	finalRes := httptest.NewRecorder()
	handler.ServeHTTP(finalRes, finalReq)
	if finalRes.Code != http.StatusOK {
		t.Fatalf("final chunk returned %d: %s", finalRes.Code, finalRes.Body.String())
	}
	var finalStatus uploadStatus
	if err := json.Unmarshal(finalRes.Body.Bytes(), &finalStatus); err != nil {
		t.Fatalf("decode final status: %v", err)
	}
	if !finalStatus.Completed || finalStatus.File == nil {
		t.Fatalf("expected completed upload, got %+v", finalStatus)
	}

	content, err := os.ReadFile(filepath.Join(storageRoot, "parallel.bin"))
	if err != nil {
		t.Fatalf("read parallel.bin: %v", err)
	}
	if !bytes.Equal(content, payload) {
		t.Fatalf("parallel.bin content mismatch (len=%d, want=%d)", len(content), len(payload))
	}
}
