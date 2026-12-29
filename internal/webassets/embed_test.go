package webassets

import (
	"image/png"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHandlerServesIndexWithoutRedirect(t *testing.T) {
	handler := Handler()
	for _, requestPath := range []string{"/", "/index.html", "/files/example"} {
		t.Run(requestPath, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, requestPath, nil)
			response := httptest.NewRecorder()

			handler.ServeHTTP(response, request)

			if response.Code != http.StatusOK {
				t.Fatalf("GET %s returned %d, want %d", requestPath, response.Code, http.StatusOK)
			}
			if location := response.Header().Get("Location"); location != "" {
				t.Fatalf("GET %s redirected to %q", requestPath, location)
			}
		})
	}
}

func TestHandlerServesPWAIcons(t *testing.T) {
	handler := Handler()
	for _, iconPath := range []string{
		"/apple-touch-icon.png",
		"/apple-touch-icon-precomposed.png",
		"/apple-touch-icon-180x180.png",
		"/apple-touch-icon-180x180-precomposed.png",
		"/favicon.ico",
		"/icon-192.png",
		"/icon-512.png",
		"/icon.svg",
	} {
		t.Run(iconPath, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, iconPath, nil)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != http.StatusOK {
				t.Fatalf("GET %s returned %d, want %d", iconPath, response.Code, http.StatusOK)
			}
			if iconPath == "/icon.svg" {
				if response.Header().Get("Content-Type") != "image/svg+xml" {
					t.Fatal("expected SVG icon")
				}
				return
			}
			size := 180
			switch iconPath {
			case "/icon-192.png", "/favicon.ico":
				size = 192
			case "/icon-512.png":
				size = 512
			}
			img, err := png.DecodeConfig(response.Body)
			if err != nil || img.Width != size || img.Height != size || response.Header().Get("Content-Type") != "image/png" {
				t.Fatalf("expected a %dx%d PNG for %s, got %+v, err=%v", size, size, iconPath, img, err)
			}
		})
	}
}

func TestManifestContentType(t *testing.T) {
	response := httptest.NewRecorder()
	Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/manifest.webmanifest", nil))
	if response.Code != http.StatusOK || response.Header().Get("Content-Type") != "application/manifest+json" {
		t.Fatal("expected a public web app manifest")
	}
}
