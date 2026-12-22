package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDownloadAuditAccessAndPersistence(t *testing.T) {
	root := t.TempDir()
	config := Config{ListenAddr: ":0", StorageRoot: root, HostPathPrefix: "/host/data", Password: "admin-password", MaxUploadSize: 10 * 1024 * 1024, MaxPreviewSize: 2 * 1024 * 1024, UploadChunkSize: 1024 * 1024, LANTransferOrigin: "https://lan.example.com", STUNTransferDomain: "test.example.com", STUNWebhookToken: "test-token", TransferSigningKey: "test-signing-key"}
	handler, err := NewServer(config)
	if err != nil {
		t.Fatal(err)
	}
	admin := loginTestUser(t, handler, "admin", "admin-password")
	created := doJSONRequest(t, handler, http.MethodPost, "/api/admin/users", map[string]any{"username": "alice", "password": "alice-password", "role": "user", "rootPath": "alice"}, admin)
	if created.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", created.Code, created.Body.String())
	}
	data := []byte("example download")
	if err := os.WriteFile(filepath.Join(root, "alice", "report.md"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	alice := loginTestUser(t, handler, "alice", "alice-password")
	for _, method := range []string{http.MethodHead, http.MethodGet} {
		res := doJSONRequest(t, handler, method, "/api/content?path=report.md", nil, alice)
		if res.Code != http.StatusOK {
			t.Fatalf("preview %s: %d", method, res.Code)
		}
	}
	res := doJSONRequest(t, handler, http.MethodGet, "/api/content?path=report.md&download=1", nil, alice)
	if res.Code != http.StatusOK || res.Body.String() != string(data) {
		t.Fatalf("download: %d", res.Code)
	}
	// A signed transfer has no login cookie but retains the authenticated owner's identity.
	plan := doJSONRequest(t, handler, http.MethodPost, "/api/transfer/content", map[string]any{"path": "report.md", "download": true}, alice)
	var urls struct {
		LAN string `json:"lanUrl"`
	}
	if plan.Code != http.StatusOK || json.Unmarshal(plan.Body.Bytes(), &urls) != nil || urls.LAN == "" {
		t.Fatalf("plan: %d %s", plan.Code, plan.Body.String())
	}
	parsed, err := url.Parse(urls.LAN)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, parsed.String(), nil)
	req.Header.Set("Range", "bytes=0-3")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusPartialContent || rec.Body.String() != string(data[:4]) {
		t.Fatalf("range: %d %s", rec.Code, rec.Body.String())
	}

	zipPlan := doJSONRequest(t, handler, http.MethodPost, "/api/selection/archive", map[string]any{"directory": "", "paths": []string{"report.md"}}, alice)
	var zipURL struct {
		URL string `json:"url"`
	}
	if zipPlan.Code != http.StatusCreated || json.Unmarshal(zipPlan.Body.Bytes(), &zipURL) != nil {
		t.Fatalf("zip plan: %d", zipPlan.Code)
	}
	zr := doJSONRequest(t, handler, http.MethodGet, zipURL.URL, nil, alice)
	if zr.Code != http.StatusOK {
		t.Fatalf("zip download: %d", zr.Code)
	}

	for _, c := range [][]*http.Cookie{alice, nil} {
		response := doJSONRequest(t, handler, http.MethodGet, "/api/admin/download-audit", nil, c)
		if response.Code != http.StatusForbidden && response.Code != http.StatusUnauthorized {
			t.Fatalf("audit exposed: %d", response.Code)
		}
	}
	// Read after recreating server, proving logs are persistent.
	handler, err = NewServer(config)
	if err != nil {
		t.Fatal(err)
	}
	admin = loginTestUser(t, handler, "admin", "admin-password")
	list := doJSONRequest(t, handler, http.MethodGet, "/api/admin/download-audit?username=alice&filename=report", nil, admin)
	var response struct {
		Records []downloadAuditRecord `json:"records"`
	}
	if list.Code != http.StatusOK || json.Unmarshal(list.Body.Bytes(), &response) != nil || len(response.Records) != 3 {
		t.Fatalf("audit: %d %s", list.Code, list.Body.String())
	}
	records := response.Records
	if records[0].Kind != "zip" || records[0].Bytes != int64(zr.Body.Len()) || records[0].Status != "complete" || len(records[0].Paths) != 1 {
		t.Fatalf("zip record: %+v", records[0])
	}
	if records[1].Username != "alice" || records[1].Bytes != 4 || records[1].Status != "partial" || records[1].Network != "lan" {
		t.Fatalf("signed range record: %+v", records[1])
	}
	if records[2].Kind != "file" || records[2].Bytes != int64(len(data)) || records[2].Status != "complete" {
		t.Fatalf("file record: %+v", records[2])
	}
	partial := doJSONRequest(t, handler, http.MethodGet, "/api/admin/download-audit?status=partial", nil, admin)
	if err := json.Unmarshal(partial.Body.Bytes(), &response); err != nil || len(response.Records) != 1 {
		t.Fatalf("filter: %s", partial.Body.String())
	}
	invalid := doJSONRequest(t, handler, http.MethodGet, "/api/admin/download-audit?from=invalid", nil, admin)
	if invalid.Code != http.StatusBadRequest {
		t.Fatalf("invalid date: %d", invalid.Code)
	}
	// Clients must never be able to access raw audit files via ordinary file browsing.
	private := doJSONRequest(t, handler, http.MethodGet, "/api/content?download=1&path=.clawfiles/download-audit/"+time.Now().UTC().Format("2006-01-02")+".jsonl", nil, admin)
	if private.Code == http.StatusOK {
		t.Fatal("audit files readable through file API")
	}
}

func TestDownloadAuditPaginationAndRetention(t *testing.T) {
	store := newDownloadAuditStore(t.TempDir())
	for i := 0; i < downloadAuditPageSize+2; i++ {
		if err := store.append(downloadAuditRecord{Username: "alice", Name: "sample", Status: "complete"}); err != nil {
			t.Fatal(err)
		}
	}
	old := filepath.Join(store.dir, time.Now().UTC().AddDate(0, 0, -91).Format("2006-01-02")+".jsonl")
	if err := os.WriteFile(old, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	first, more, err := store.list(downloadAuditFilter{})
	if err != nil || len(first) != downloadAuditPageSize || !more {
		t.Fatalf("first page %d %v %v", len(first), more, err)
	}
	second, more, err := store.list(downloadAuditFilter{offset: len(first)})
	if err != nil || len(second) != 2 || more {
		t.Fatalf("second page %d %v %v", len(second), more, err)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatalf("expired data still present: %v", err)
	}
}
