package app

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestExternalDownloadRateLimiterAndSettings(t *testing.T) {
	root := t.TempDir()
	payload := make([]byte, 256*1024) // 256 KiB
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "sample.bin"), payload, 0o640); err != nil {
		t.Fatal(err)
	}

	handler, err := NewServer(Config{
		ListenAddr:                ":0",
		StorageRoot:               root,
		HostPathPrefix:            "/host/data",
		Password:                  "admin-pass",
		MaxUploadSize:             10 * 1024 * 1024,
		MaxPreviewSize:            2 * 1024 * 1024,
		UploadChunkSize:           1024 * 1024,
		LANTransferOrigin:         "https://macfiles-lan.dolast.top:10010",
		STUNTransferDomain:        "macfiles.dolast.top",
		STUNWebhookToken:          "wh-token",
		TransferSigningKey:        "sign-key-123456",
		ExternalDownloadLimitKBps: 512, // 512 KiB/s
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	adminCookies := loginTestUser(t, handler, "admin", "admin-pass")

	// 1. LAN domain request is NOT throttled (< 80ms for 256 KiB).
	lanStart := time.Now()
	lanReq := httptest.NewRequest(http.MethodGet, "/api/content?path=sample.bin&download=1", nil)
	lanReq.Host = "macfiles-lan.dolast.top:10010"
	lanReq.RemoteAddr = "192.168.31.90:54321"
	lanReq.Header.Set("X-Forwarded-For", "192.168.31.55")
	for _, c := range adminCookies {
		lanReq.AddCookie(c)
	}
	lanRec := httptest.NewRecorder()
	handler.ServeHTTP(lanRec, lanReq)
	lanElapsed := time.Since(lanStart)
	if lanRec.Code != http.StatusOK || !bytes.Equal(lanRec.Body.Bytes(), payload) {
		t.Fatalf("LAN download failed: code=%d len=%d", lanRec.Code, lanRec.Body.Len())
	}
	if lanElapsed > 100*time.Millisecond {
		t.Fatalf("expected LAN download to be unthrottled, took %s", lanElapsed)
	}

	// 2. External STUN domain request IS throttled (~400ms for 256 KiB at 512 KiB/s).
	extStart := time.Now()
	extReq := httptest.NewRequest(http.MethodGet, "/api/content?path=sample.bin&download=1", nil)
	extReq.Host = "macfiles.dolast.top:13020"
	extReq.RemoteAddr = "192.168.31.90:54322"
	for _, c := range adminCookies {
		extReq.AddCookie(c)
	}
	extRec := httptest.NewRecorder()
	handler.ServeHTTP(extRec, extReq)
	extElapsed := time.Since(extStart)
	if extRec.Code != http.StatusOK || !bytes.Equal(extRec.Body.Bytes(), payload) {
		t.Fatalf("External download failed: code=%d len=%d", extRec.Code, extRec.Body.Len())
	}
	if extElapsed < 320*time.Millisecond {
		t.Fatalf("expected external download to be throttled (>=320ms), took %s", extElapsed)
	}

	// 3. Admin updates rate limit to 0 (unlimited) via API; subsequent external download is instant.
	res := doJSONRequest(t, handler, http.MethodGet, "/api/admin/settings", nil, adminCookies)
	if res.Code != http.StatusOK {
		t.Fatalf("get settings status=%d", res.Code)
	}
	var gotSettings struct {
		Limit int64 `json:"externalDownloadLimitKBps"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &gotSettings); err != nil || gotSettings.Limit != 512 {
		t.Fatalf("unexpected initial settings: %+v err=%v", gotSettings, err)
	}

	res = doJSONRequest(t, handler, http.MethodPut, "/api/admin/settings", map[string]any{
		"externalDownloadLimitKBps": 0,
	}, adminCookies)
	if res.Code != http.StatusOK {
		t.Fatalf("put settings status=%d body=%s", res.Code, res.Body.String())
	}

	unlimStart := time.Now()
	unlimReq := httptest.NewRequest(http.MethodGet, "/api/content?path=sample.bin&download=1", nil)
	unlimReq.Host = "macfiles.dolast.top:13020"
	unlimReq.Header.Set("X-Forwarded-For", "223.104.10.20")
	for _, c := range adminCookies {
		unlimReq.AddCookie(c)
	}
	unlimRec := httptest.NewRecorder()
	handler.ServeHTTP(unlimRec, unlimReq)
	unlimElapsed := time.Since(unlimStart)
	if unlimRec.Code != http.StatusOK || unlimElapsed > 100*time.Millisecond {
		t.Fatalf("expected disabled rate limit to be fast, code=%d took=%s", unlimRec.Code, unlimElapsed)
	}
}
