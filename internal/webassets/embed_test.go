package webassets

import (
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
			if response.Body.Len() == 0 {
				t.Fatalf("GET %s returned empty body", iconPath)
			}
		})
	}
}
