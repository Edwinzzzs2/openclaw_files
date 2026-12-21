package app

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func newTestServerWithAuth(t *testing.T, password string) (http.Handler, string) {
	t.Helper()
	root := t.TempDir()
	handler, err := NewServer(Config{
		ListenAddr:      ":0",
		StorageRoot:     root,
		HostPathPrefix:  "/host/data",
		Password:        password,
		MaxUploadSize:   10 * 1024 * 1024,
		MaxPreviewSize:  2 * 1024 * 1024,
		UploadChunkSize: 1 * 1024 * 1024,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	return handler, root
}

func doJSONRequest(
	t *testing.T,
	handler http.Handler,
	method string,
	target string,
	body any,
	cookies []*http.Cookie,
) *httptest.ResponseRecorder {
	t.Helper()
	var payload []byte
	if body != nil {
		var err error
		payload, err = json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal request body: %v", err)
		}
	}
	req := httptest.NewRequest(method, target, bytes.NewReader(payload))
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if method != http.MethodGet && method != http.MethodHead {
		req.Header.Set("X-ClawFiles-Request", "1")
	}
	for _, cookie := range cookies {
		req.AddCookie(cookie)
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, req)
	return recorder
}

func loginTestUser(t *testing.T, handler http.Handler, username, password string) []*http.Cookie {
	t.Helper()
	res := doJSONRequest(t, handler, http.MethodPost, "/api/auth/login", map[string]string{
		"username": username,
		"password": password,
	}, nil)
	if res.Code != http.StatusOK {
		t.Fatalf("login %q failed: status=%d body=%s", username, res.Code, res.Body.String())
	}
	return res.Result().Cookies()
}

func TestUserManagementAndRootIsolation(t *testing.T) {
	handler, root := newTestServerWithAuth(t, "admin-secret")

	// Prepare a secret file in global root and a shared sibling directory.
	if err := os.WriteFile(filepath.Join(root, "top-secret.txt"), []byte("root-only"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "bob"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "bob", "bob.txt"), []byte("bob-data"), 0o640); err != nil {
		t.Fatal(err)
	}

	// Admin login works with default username or explicit "admin".
	adminCookies := loginTestUser(t, handler, "", "admin-secret")

	// Create user "alice" with a non-existent root path "team/alice" -> should auto-create.
	createRes := doJSONRequest(t, handler, http.MethodPost, "/api/admin/users", map[string]any{
		"username": "alice",
		"password": "alice-password",
		"role":     "user",
		"rootPath": "team/alice",
	}, adminCookies)
	if createRes.Code != http.StatusCreated {
		t.Fatalf("create user status=%d body=%s", createRes.Code, createRes.Body.String())
	}
	if info, err := os.Stat(filepath.Join(root, "team", "alice")); err != nil || !info.IsDir() {
		t.Fatalf("expected team/alice directory to be auto-created, err=%v", err)
	}

	// Put a file inside alice's root.
	if err := os.WriteFile(filepath.Join(root, "team", "alice", "hello.txt"), []byte("hi alice"), 0o640); err != nil {
		t.Fatal(err)
	}

	// Login as alice.
	aliceCookies := loginTestUser(t, handler, "alice", "alice-password")

	// Alice cannot access admin endpoints.
	forbiddenRes := doJSONRequest(t, handler, http.MethodGet, "/api/admin/users", nil, aliceCookies)
	if forbiddenRes.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin /api/admin/users, got %d", forbiddenRes.Code)
	}

	// Alice lists her root: should only see hello.txt with host path /host/data/team/alice/hello.txt.
	listRes := doJSONRequest(t, handler, http.MethodGet, "/api/files", nil, aliceCookies)
	if listRes.Code != http.StatusOK {
		t.Fatalf("alice list files status=%d body=%s", listRes.Code, listRes.Body.String())
	}
	var listPayload fileListResponse
	if err := json.Unmarshal(listRes.Body.Bytes(), &listPayload); err != nil {
		t.Fatalf("decode list response: %v", err)
	}
	if listPayload.ServerPath != "/host/data/team/alice" {
		t.Fatalf("unexpected alice serverPath: %q", listPayload.ServerPath)
	}
	if len(listPayload.Entries) != 1 || listPayload.Entries[0].Name != "hello.txt" || listPayload.Entries[0].Path != "hello.txt" {
		t.Fatalf("unexpected alice entries: %+v", listPayload.Entries)
	}

	// Alice cannot escape her root via .. to read top-secret.txt or bob/bob.txt.
	for _, attempt := range []string{"../top-secret.txt", "../../top-secret.txt", "../../bob/bob.txt"} {
		escapeRes := doJSONRequest(t, handler, http.MethodGet, "/api/content?path="+attempt, nil, aliceCookies)
		if escapeRes.Code == http.StatusOK {
			t.Fatalf("alice unexpectedly accessed %q: body=%s", attempt, escapeRes.Body.String())
		}
	}

	// Alice uploads a 0-byte file to her root; it lands in team/alice and appears in her recent list.
	uploadRes := doJSONRequest(t, handler, http.MethodPost, "/api/uploads", map[string]any{
		"directory": "",
		"name":      "alice-note.txt",
		"size":      0,
	}, aliceCookies)
	if uploadRes.Code != http.StatusCreated {
		t.Fatalf("alice create upload status=%d body=%s", uploadRes.Code, uploadRes.Body.String())
	}
	if _, err := os.Stat(filepath.Join(root, "team", "alice", "alice-note.txt")); err != nil {
		t.Fatalf("expected uploaded file in team/alice: %v", err)
	}

	// Admin uploads a file in bob/; alice must NOT see it in her /api/recent.
	adminUpload := doJSONRequest(t, handler, http.MethodPost, "/api/uploads", map[string]any{
		"directory": "bob",
		"name":      "bob-note.txt",
		"size":      0,
	}, adminCookies)
	if adminUpload.Code != http.StatusCreated {
		t.Fatalf("admin upload status=%d body=%s", adminUpload.Code, adminUpload.Body.String())
	}

	aliceRecentRes := doJSONRequest(t, handler, http.MethodGet, "/api/recent", nil, aliceCookies)
	if aliceRecentRes.Code != http.StatusOK {
		t.Fatalf("alice recent status=%d", aliceRecentRes.Code)
	}
	var aliceRecent struct {
		Entries []recentEntry `json:"entries"`
	}
	if err := json.Unmarshal(aliceRecentRes.Body.Bytes(), &aliceRecent); err != nil {
		t.Fatalf("decode alice recent: %v", err)
	}
	if len(aliceRecent.Entries) != 1 || aliceRecent.Entries[0].Path != "alice-note.txt" {
		t.Fatalf("expected only alice-note.txt in alice recent, got %+v", aliceRecent.Entries)
	}
	if aliceRecent.Entries[0].UploadedBy != "" {
		t.Fatalf("expected uploadedBy hidden from regular user, got %q", aliceRecent.Entries[0].UploadedBy)
	}

	// Admin recent list includes uploadedBy for auditing.
	adminRecentRes := doJSONRequest(t, handler, http.MethodGet, "/api/recent", nil, adminCookies)
	if adminRecentRes.Code != http.StatusOK {
		t.Fatalf("admin recent status=%d", adminRecentRes.Code)
	}
	var adminRecent struct {
		Entries []recentEntry `json:"entries"`
	}
	if err := json.Unmarshal(adminRecentRes.Body.Bytes(), &adminRecent); err != nil {
		t.Fatalf("decode admin recent: %v", err)
	}
	foundAliceUploader := false
	for _, entry := range adminRecent.Entries {
		if entry.Name == "alice-note.txt" && entry.UploadedBy == "alice" {
			foundAliceUploader = true
		}
	}
	if !foundAliceUploader {
		t.Fatalf("expected admin recent to include uploadedBy=alice, got %+v", adminRecent.Entries)
	}

	// Admin updates alice's password -> alice's existing session cookie must be invalidated.
	updateRes := doJSONRequest(t, handler, http.MethodPut, "/api/admin/users/alice", map[string]any{
		"password": "new-alice-password",
		"role":     "user",
		"rootPath": "team/alice",
		"disabled": false,
	}, adminCookies)
	if updateRes.Code != http.StatusOK {
		t.Fatalf("update user status=%d body=%s", updateRes.Code, updateRes.Body.String())
	}
	staleRes := doJSONRequest(t, handler, http.MethodGet, "/api/files", nil, aliceCookies)
	if staleRes.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 after password change, got %d", staleRes.Code)
	}

	// Re-login with new password works.
	newAliceCookies := loginTestUser(t, handler, "alice", "new-alice-password")
	okRes := doJSONRequest(t, handler, http.MethodGet, "/api/files", nil, newAliceCookies)
	if okRes.Code != http.StatusOK {
		t.Fatalf("expected 200 with new password cookie, got %d", okRes.Code)
	}

	// Admin deletes alice -> session invalidated, files preserved on disk.
	delRes := doJSONRequest(t, handler, http.MethodDelete, "/api/admin/users/alice", nil, adminCookies)
	if delRes.Code != http.StatusNoContent {
		t.Fatalf("delete user status=%d body=%s", delRes.Code, delRes.Body.String())
	}
	afterDeleteRes := doJSONRequest(t, handler, http.MethodGet, "/api/files", nil, newAliceCookies)
	if afterDeleteRes.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 after user deletion, got %d", afterDeleteRes.Code)
	}
	if _, err := os.Stat(filepath.Join(root, "team", "alice", "hello.txt")); err != nil {
		t.Fatalf("expected user files to be preserved after user deletion: %v", err)
	}
}

func TestLoadConfigRequiresLoginByDefault(t *testing.T) {
	t.Setenv("STORAGE_ROOT", t.TempDir())
	t.Setenv("APP_PASSWORD", "")

	cfg, err := LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if cfg.Password != defaultAdminPassword || !cfg.UsingDefaultPassword {
		t.Fatalf("expected default admin password, got %q (usingDefault=%v)", cfg.Password, cfg.UsingDefaultPassword)
	}

	handler, err := NewServer(cfg)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	sessionRes := doJSONRequest(t, handler, http.MethodGet, "/api/session", nil, nil)
	if sessionRes.Code != http.StatusOK {
		t.Fatalf("session status=%d", sessionRes.Code)
	}
	var sessionPayload struct {
		Authenticated bool `json:"authenticated"`
		AuthRequired  bool `json:"authRequired"`
	}
	if err := json.Unmarshal(sessionRes.Body.Bytes(), &sessionPayload); err != nil {
		t.Fatalf("decode session: %v", err)
	}
	if !sessionPayload.AuthRequired || sessionPayload.Authenticated {
		t.Fatalf("expected authRequired=true and authenticated=false by default, got %+v", sessionPayload)
	}

	unauthFiles := doJSONRequest(t, handler, http.MethodGet, "/api/files", nil, nil)
	if unauthFiles.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without login, got %d", unauthFiles.Code)
	}

	adminCookies := loginTestUser(t, handler, "admin", defaultAdminPassword)
	adminUsers := doJSONRequest(t, handler, http.MethodGet, "/api/admin/users", nil, adminCookies)
	if adminUsers.Code != http.StatusOK {
		t.Fatalf("expected admin to access /api/admin/users, got %d", adminUsers.Code)
	}
}
