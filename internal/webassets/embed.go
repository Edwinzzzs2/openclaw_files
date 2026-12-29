package webassets

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"io/fs"
	"net/http"
	"path"
	"sort"
	"strings"
	"sync"
)

//go:embed static
var staticFiles embed.FS

// AppVersion is the user-visible release version displayed in the UI and /api/health.
const AppVersion = "1.0.15"

var (
	versionOnce sync.Once
	versionHash string
)

// Version returns a short deterministic hash of all embedded static assets.
func Version() string {
	versionOnce.Do(func() {
		h := sha256.New()
		var names []string
		_ = fs.WalkDir(staticFiles, "static", func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			names = append(names, p)
			return nil
		})
		sort.Strings(names)
		for _, name := range names {
			_, _ = h.Write([]byte(name))
			if data, err := staticFiles.ReadFile(name); err == nil {
				_, _ = h.Write(data)
			}
		}
		versionHash = hex.EncodeToString(h.Sum(nil))[:12]
	})
	return versionHash
}

func Handler() http.Handler {
	content, err := fs.Sub(staticFiles, "static")
	if err != nil {
		panic(err)
	}
	fileServer := http.FileServer(http.FS(content))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestPath := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		// Serve real icons for home-screen probes even without a session.
		switch requestPath {
		case "apple-touch-icon-precomposed.png", "apple-touch-icon-180x180.png", "apple-touch-icon-180x180-precomposed.png":
			requestPath = "apple-touch-icon.png"
		case "favicon.ico":
			requestPath = "icon-192.png"
		case "manifest.webmanifest":
			w.Header().Set("Content-Type", "application/manifest+json")
		}
		serveIndex := requestPath == "" || requestPath == "." || requestPath == "index.html"
		info, err := fs.Stat(content, requestPath)
		if err != nil || info.IsDir() {
			serveIndex = true
		}
		cloned := r.Clone(r.Context())
		urlCopy := *r.URL
		if serveIndex {
			urlCopy.Path = "/"
		} else {
			urlCopy.Path = "/" + requestPath
		}
		cloned.URL = &urlCopy
		fileServer.ServeHTTP(w, cloned)
	})
}
