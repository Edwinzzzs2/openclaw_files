package app

import (
	"encoding/json"
	"net"
	"net/http"
	"path/filepath"
	"testing"
)

func TestOpenClawPermissionsAndMockDockerControl(t *testing.T) {
	socketPath := filepath.Join(t.TempDir(), "docker.sock")
	listener, err := net.Listen("unix", socketPath)
	if err != nil {
		t.Fatalf("listen unix socket: %v", err)
	}
	defer listener.Close()

	restarted := false
	dockerMux := http.NewServeMux()
	dockerMux.HandleFunc("GET /containers/openclaw-test/json", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"RestartCount": 1,
			"Config":       map[string]any{"Image": "ghcr.io/openclaw/openclaw:latest"},
			"State": map[string]any{
				"Status":    "running",
				"Running":   true,
				"StartedAt": "2026-12-20T00:00:00Z",
				"Health":    map[string]any{"Status": "healthy"},
			},
		})
	})
	dockerMux.HandleFunc("GET /containers/openclaw-test/stats", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"cpu_stats": map[string]any{
				"cpu_usage":        map[string]any{"total_usage": 200000000},
				"system_cpu_usage": 2000000000,
				"online_cpus":      4,
			},
			"precpu_stats": map[string]any{
				"cpu_usage":        map[string]any{"total_usage": 100000000},
				"system_cpu_usage": 1000000000,
			},
			"memory_stats": map[string]any{
				"usage": 128 * 1024 * 1024,
				"limit": 1024 * 1024 * 1024,
			},
		})
	})
	dockerMux.HandleFunc("POST /containers/openclaw-test/restart", func(w http.ResponseWriter, _ *http.Request) {
		restarted = true
		w.WriteHeader(http.StatusNoContent)
	})

	dockerServer := &http.Server{Handler: dockerMux}
	go func() { _ = dockerServer.Serve(listener) }()
	defer dockerServer.Close()

	root := t.TempDir()
	handler, err := NewServer(Config{
		ListenAddr:        ":0",
		StorageRoot:       root,
		HostPathPrefix:    "/host/data",
		Password:          "admin-secret",
		MaxUploadSize:     10 * 1024 * 1024,
		MaxPreviewSize:    2 * 1024 * 1024,
		UploadChunkSize:   8 * 1024 * 1024,
		OpenClawContainer: "openclaw-test",
		DockerSocketPath:  socketPath,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	adminCookies := loginTestUser(t, handler, "admin", "admin-secret")

	// Create two regular users: bob (no OpenClaw permission) and alice (with OpenClaw permission).
	bobCreate := doJSONRequest(t, handler, http.MethodPost, "/api/admin/users", map[string]any{
		"username":           "bob",
		"password":           "bob-pass",
		"role":               "user",
		"rootPath":           "bob",
		"canControlOpenClaw": false,
	}, adminCookies)
	if bobCreate.Code != http.StatusCreated {
		t.Fatalf("create bob status=%d body=%s", bobCreate.Code, bobCreate.Body.String())
	}
	aliceCreate := doJSONRequest(t, handler, http.MethodPost, "/api/admin/users", map[string]any{
		"username":           "alice",
		"password":           "alice-pass",
		"role":               "user",
		"rootPath":           "alice",
		"canControlOpenClaw": true,
	}, adminCookies)
	if aliceCreate.Code != http.StatusCreated {
		t.Fatalf("create alice status=%d body=%s", aliceCreate.Code, aliceCreate.Body.String())
	}

	// Bob is denied access to OpenClaw status and actions.
	bobCookies := loginTestUser(t, handler, "bob", "bob-pass")
	bobStatus := doJSONRequest(t, handler, http.MethodGet, "/api/admin/openclaw/status", nil, bobCookies)
	if bobStatus.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for bob openclaw status, got %d", bobStatus.Code)
	}
	bobRestart := doJSONRequest(t, handler, http.MethodPost, "/api/admin/openclaw/action", map[string]string{
		"action": "restart",
	}, bobCookies)
	if bobRestart.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for bob openclaw restart, got %d", bobRestart.Code)
	}

	// Alice has delegated permission: can view status and restart OpenClaw, but still cannot manage users.
	aliceCookies := loginTestUser(t, handler, "alice", "alice-pass")
	aliceUsers := doJSONRequest(t, handler, http.MethodGet, "/api/admin/users", nil, aliceCookies)
	if aliceUsers.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for alice /api/admin/users, got %d", aliceUsers.Code)
	}

	aliceStatus := doJSONRequest(t, handler, http.MethodGet, "/api/admin/openclaw/status", nil, aliceCookies)
	if aliceStatus.Code != http.StatusOK {
		t.Fatalf("expected 200 for alice openclaw status, got %d body=%s", aliceStatus.Code, aliceStatus.Body.String())
	}
	var statusPayload openClawStatus
	if err := json.Unmarshal(aliceStatus.Body.Bytes(), &statusPayload); err != nil {
		t.Fatalf("decode openclaw status: %v", err)
	}
	if !statusPayload.Running || statusPayload.Health != "healthy" || statusPayload.Container != "openclaw-test" {
		t.Fatalf("unexpected openclaw status: %+v", statusPayload)
	}

	aliceRestart := doJSONRequest(t, handler, http.MethodPost, "/api/admin/openclaw/action", map[string]string{
		"action": "restart",
	}, aliceCookies)
	if aliceRestart.Code != http.StatusOK {
		t.Fatalf("expected 200 for alice openclaw restart, got %d body=%s", aliceRestart.Code, aliceRestart.Body.String())
	}
	if !restarted {
		t.Fatalf("expected mock docker restart endpoint to be called")
	}
}
