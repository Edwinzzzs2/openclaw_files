package app

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"io"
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

// Test the actual download handlers, including a ZIP and a file sharing one limiter.
func TestConcurrentExternalDownloadsShareLimit(t *testing.T) {
	for _, archive := range []bool{false, true} {
		name := "two_files"
		if archive {
			name = "file_and_zip"
		}
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			payload := make([]byte, 512*1024)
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
				ExternalDownloadLimitKBps: 512,
			})
			if err != nil {
				t.Fatal(err)
			}
			cookies := loginTestUser(t, handler, "admin", "admin-pass")
			urls := []string{"/api/content?path=sample.bin&download=1", "/api/content?path=sample.bin&download=1"}
			if archive {
				res := doJSONRequest(t, handler, http.MethodPost, "/api/selection/archive",
					map[string]any{"directory": "", "paths": []string{"sample.bin"}}, cookies)
				var prepared struct {
					URL string `json:"url"`
				}
				if res.Code != http.StatusCreated || json.Unmarshal(res.Body.Bytes(), &prepared) != nil || prepared.URL == "" {
					t.Fatalf("prepare ZIP: status=%d body=%s", res.Code, res.Body.String())
				}
				urls[1] = prepared.URL
			}

			start := make(chan struct{})
			results := make(chan *httptest.ResponseRecorder, len(urls))
			ready := make(chan struct{}, len(urls))
			for _, url := range urls {
				go func(url string) {
					req := httptest.NewRequest(http.MethodGet, url, nil)
					req.Host = "external.example.com"
					for _, c := range cookies {
						req.AddCookie(c)
					}
					rec := httptest.NewRecorder()
					ready <- struct{}{}
					<-start
					handler.ServeHTTP(rec, req)
					results <- rec
				}(url)
			}
			for range urls {
				<-ready
			}
			started := time.Now()
			close(start)
			recs := []*httptest.ResponseRecorder{<-results, <-results}
			elapsed := time.Since(started)
			total := 0
			zipCount := 0
			for _, rec := range recs {
				if rec.Code != http.StatusOK {
					t.Fatalf("download status=%d", rec.Code)
				}
				total += rec.Body.Len()
				if rec.Header().Get("Content-Type") == "application/zip" {
					zipCount++
					zr, err := zip.NewReader(bytes.NewReader(rec.Body.Bytes()), int64(rec.Body.Len()))
					if err != nil || len(zr.File) != 1 {
						t.Fatalf("invalid ZIP: %v", err)
					}
					f, err := zr.File[0].Open()
					if err != nil {
						t.Fatal(err)
					}
					got, err := io.ReadAll(f)
					f.Close()
					if err != nil || !bytes.Equal(got, payload) {
						t.Fatalf("archive contents differ: %v", err)
					}
				} else if !bytes.Equal(rec.Body.Bytes(), payload) {
					t.Fatal("file contents differ")
				}
			}
			if (zipCount == 1) != archive {
				t.Fatalf("unexpected ZIP count: %d", zipCount)
			}
			// 1 MiB at 512 KiB/s needs about 2 s; allow 125 ms of bucket burst
			// and 100 ms of tolerance. The broken scheduler takes about 1 s.
			minimum := time.Duration(float64(total)/float64(512*1024)*float64(time.Second)) - 225*time.Millisecond
			t.Logf("combined %d bytes in %s (minimum %s)", total, elapsed, minimum)
			if elapsed < minimum {
				t.Fatalf("concurrent downloads exceeded shared limit: %s < %s", elapsed, minimum)
			}
		})
	}
}

func TestOutboundLimiterWaitCancelAndLimitChange(t *testing.T) {
	limiter := newOutboundRateLimiter(t.TempDir(), "", 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan error, 1)
	go func() {
		result <- limiter.wait(ctx, rateLimitSliceBytes)
	}()
	// At 1 KiB/s a full chunk cannot be granted yet.
	select {
	case err := <-result:
		t.Fatalf("wait escaped the rate limit: %v", err)
	case <-time.After(20 * time.Millisecond):
	}
	cancel()
	select {
	case err := <-result:
		if err != context.Canceled {
			t.Fatalf("expected cancellation, got %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("canceled waiter did not exit")
	}

	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	go func() {
		result <- limiter.wait(ctx2, rateLimitSliceBytes)
	}()
	select {
	case err := <-result:
		t.Fatalf("second wait escaped the rate limit: %v", err)
	case <-time.After(20 * time.Millisecond):
	}
	if err := limiter.setLimitKBps(0); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-result:
		if err != nil {
			t.Fatalf("disabled limit: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("disabling the rate limit did not wake a waiting download")
	}
}
