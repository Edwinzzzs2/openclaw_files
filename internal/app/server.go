package app

import (
	"errors"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"time"

	"clawfiles/internal/webassets"
)

type Server struct {
	config          Config
	paths           pathResolver
	users           *userStore
	auth            *authenticator
	recent          *recentStore
	uploads         *uploadManager
	transfer        *transferManager
	openclaw        *openClawController
	tokenUsage      *tokenUsageService
	downloadLimiter *outboundRateLimiter
	downloadAudit   *downloadAuditStore
	archiveTickets  *archiveTicketStore
	handler         http.Handler
}

func NewServer(config Config) (http.Handler, error) {
	if config.MaxPreviewSize <= 0 {
		config.MaxPreviewSize = defaultMaxPreviewSize
	}
	metadataDirectory := filepath.Join(config.StorageRoot, metadataDirectoryName)
	uploadDirectory := filepath.Join(metadataDirectory, "uploads")
	if err := os.MkdirAll(uploadDirectory, 0o700); err != nil {
		return nil, err
	}

	paths := newPathResolver(config.StorageRoot, config.HostPathPrefix)
	users, err := newUserStore(metadataDirectory, paths)
	if err != nil {
		return nil, err
	}
	recent := newRecentStore(metadataDirectory, paths, config.MaxPreviewSize)
	openclaw := newOpenClawController(config.OpenClawContainer, config.DockerSocketPath, config.HostMetricsURL)
	tokenUsage := newTokenUsageService(config.StorageRoot, metadataDirectory)
	downloadLimiter := newOutboundRateLimiter(metadataDirectory, config.LANTransferOrigin, config.ExternalDownloadLimitKBps)
	server := &Server{
		config:          config,
		paths:           paths,
		users:           users,
		auth:            newAuthenticator(config.Password, config.CookieSecure, openclaw.enabled(), tokenUsage, users),
		recent:          recent,
		openclaw:        openclaw,
		tokenUsage:      tokenUsage,
		downloadLimiter: downloadLimiter,
		downloadAudit:   newDownloadAuditStore(metadataDirectory),
		archiveTickets:  newArchiveTicketStore(),
	}
	transfer, err := newTransferManager(metadataDirectory, config)
	if err != nil {
		return nil, err
	}
	server.transfer = transfer
	server.uploads = newUploadManager(
		uploadDirectory,
		paths,
		recent,
		config.MaxUploadSize,
		config.MaxPreviewSize,
		config.UploadChunkSize,
	)
	server.handler = server.routes()
	return server, nil
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.handler.ServeHTTP(w, r)
}

func (s *Server) routes() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /api/health", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{
			"status":     "ok",
			"version":    webassets.Version(),
			"appVersion": webassets.AppVersion,
		})
	})
	mux.HandleFunc("GET /api/session", func(w http.ResponseWriter, r *http.Request) {
		principal, ok := s.auth.authenticate(r)
		payload := map[string]any{
			"authenticated": ok,
			"authRequired":  s.auth.enabled(),
			"appVersion":    webassets.AppVersion,
		}
		if ok {
			payload["user"] = s.users.viewForPrincipal(principal)
			if principal.canManageOpenClaw() {
				payload["openclawEnabled"] = s.openclaw.enabled()
			}
			if principal.isAdmin() || len(s.tokenUsage.allowedProviders(principal)) > 0 {
				payload["tokenUsageEnabled"] = true
			}
		}
		writeJSON(w, http.StatusOK, payload)
	})
	mux.HandleFunc("POST /api/auth/login", s.auth.login)
	mux.HandleFunc("POST /api/auth/logout", func(w http.ResponseWriter, _ *http.Request) {
		s.auth.logout(w)
	})
	mux.HandleFunc("GET /api/config", func(w http.ResponseWriter, r *http.Request) {
		_, paths, err := s.requestPaths(r)
		if err != nil {
			s.writePathError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"hostPathPrefix": paths.serverPath(""),
			"maxUploadSize":  s.config.MaxUploadSize,
			"maxPreviewSize": s.config.MaxPreviewSize,
			"chunkSize":      s.config.UploadChunkSize,
		})
	})

	mux.HandleFunc("GET /api/admin/users", s.handleListUsers)
	mux.HandleFunc("POST /api/admin/users", s.handleCreateUser)
	mux.HandleFunc("PUT /api/admin/users/{username}", s.handleUpdateUser)
	mux.HandleFunc("DELETE /api/admin/users/{username}", s.handleDeleteUser)
	mux.HandleFunc("GET /api/admin/openclaw/status", s.handleOpenClawStatus)
	mux.HandleFunc("POST /api/admin/openclaw/action", s.handleOpenClawAction)
	mux.HandleFunc("GET /api/admin/token-providers", s.handleListTokenProviders)
	mux.HandleFunc("PUT /api/admin/token-providers/aliases", s.handleSaveTokenProviderAliases)
	mux.HandleFunc("GET /api/admin/download-audit", s.handleListOperationAudit)
	mux.HandleFunc("GET /api/admin/operation-audit", s.handleListOperationAudit)
	mux.HandleFunc("GET /api/admin/settings", s.handleGetAdminSettings)
	mux.HandleFunc("PUT /api/admin/settings", s.handleUpdateAdminSettings)
	mux.HandleFunc("GET /api/token-usage", s.handleTokenUsage)

	mux.HandleFunc("GET /api/files", s.handleListFiles)
	mux.HandleFunc("POST /api/selection/delete", s.handleDeleteSelection)
	mux.HandleFunc("POST /api/selection/rename", s.handleRenameSelection)
	mux.HandleFunc("POST /api/selection/move", s.handleMoveSelection)
	mux.HandleFunc("POST /api/selection/extract", s.handleExtractSelection)
	mux.HandleFunc("POST /api/folders", s.handleCreateFolder)
	mux.HandleFunc("GET /api/content", s.handleContent)
	mux.HandleFunc("HEAD /api/content", s.handleContent)
	mux.HandleFunc("GET /api/preview", s.handleStructuredPreview)
	mux.HandleFunc("GET /api/recent", s.handleRecent)
	mux.HandleFunc("GET /api/transfer", s.handleGetTransfer)
	mux.HandleFunc("POST /api/transfer/content", s.handleTransferContentPlan)
	mux.HandleFunc("POST /api/webhooks/stun", s.handleSTUNWebhook)
	mux.HandleFunc("POST /api/selection/archive", s.handlePrepareSelectionArchive)
	mux.HandleFunc("POST /api/selection/archive/plan", s.handleSelectionArchivePlan)
	mux.HandleFunc("GET /api/selection/archive/{id}", s.handleDownloadSelectionArchive)

	mux.HandleFunc("POST /api/uploads", s.handleCreateUpload)
	mux.HandleFunc("GET /api/uploads/{id}", s.handleGetUpload)
	mux.HandleFunc("HEAD /api/uploads/{id}", s.handleGetUpload)
	mux.HandleFunc("PATCH /api/uploads/{id}", s.handlePatchUpload)
	mux.HandleFunc("DELETE /api/uploads/{id}", s.handleDeleteUpload)
	mux.HandleFunc("GET /api/uploads/{id}/ws", s.handleUploadWebSocket)
	mux.HandleFunc("GET /transfer/content", s.handleContent)
	mux.HandleFunc("HEAD /transfer/content", s.handleContent)
	mux.HandleFunc("GET /selection/archive/{id}", s.handleDownloadSelectionArchive)

	mux.Handle("/", webassets.Handler())

	var handler http.Handler = mux
	handler = s.requireAuthentication(handler)
	handler = requireApplicationRequestHeader(handler)
	handler = s.transferCORS(handler)
	handler = requestLogger(handler)
	handler = recoverPanics(handler)
	handler = s.securityHeaders(handler)
	return handler
}

func (s *Server) requireAuthentication(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/transfer/content" || strings.HasPrefix(r.URL.Path, "/selection/archive/") {
			principal, ok := s.auth.authenticate(r)
			if !ok {
				writeError(w, http.StatusUnauthorized, errors.New("请先登录"))
				return
			}
			next.ServeHTTP(w, withPrincipal(r, principal))
			return
		}
		if !strings.HasPrefix(r.URL.Path, "/api/") {
			next.ServeHTTP(w, r)
			return
		}
		switch r.URL.Path {
		case "/api/health", "/api/session", "/api/auth/login", "/api/webhooks/stun":
			next.ServeHTTP(w, r)
			return
		}
		if principal, ok := s.auth.authenticate(r); ok {
			next.ServeHTTP(w, withPrincipal(r, principal))
			return
		}
		if principal, ok := s.authorizeTransferRequest(r); ok {
			next.ServeHTTP(w, withPrincipal(r, principal))
			return
		}
		writeError(w, http.StatusUnauthorized, errors.New("请先登录"))
	})
}

func (s *Server) requestPaths(r *http.Request) (authPrincipal, pathResolver, error) {
	principal, ok := principalFromRequest(r)
	if !ok {
		return authPrincipal{}, pathResolver{}, errors.New("请先登录")
	}
	if principal.RootPath == "" {
		return principal, s.paths, nil
	}
	if _, err := s.paths.ensureSubdirectory(principal.RootPath); err != nil {
		return authPrincipal{}, pathResolver{}, err
	}
	scoped, err := s.paths.scoped(principal.RootPath)
	if err != nil {
		return authPrincipal{}, pathResolver{}, err
	}
	return principal, scoped, nil
}

func requireApplicationRequestHeader(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") &&
			r.URL.Path != "/api/webhooks/stun" &&
			r.Method != http.MethodGet &&
			r.Method != http.MethodHead &&
			r.Method != http.MethodOptions &&
			r.Header.Get("X-ClawFiles-Request") != "1" {
			writeError(w, http.StatusForbidden, errors.New("请求来源无效"))
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		connectSource := "'self'"
		frameSource := "'self'"
		if r.Host != "" {
			connectSource += " ws://" + r.Host + " wss://" + r.Host
		}
		if s.config.LANTransferOrigin != "" {
			connectSource += " " + s.config.LANTransferOrigin
			frameSource += " " + s.config.LANTransferOrigin
			if wsLAN := toWebSocketOrigin(s.config.LANTransferOrigin); wsLAN != "" {
				connectSource += " " + wsLAN
			}
		}
		if s.transfer.enabled() {
			connectSource += " https://" + s.config.STUNTransferDomain + ":* wss://" + s.config.STUNTransferDomain + ":*"
			frameSource += " https://" + s.config.STUNTransferDomain + ":*"
			for _, shardDomain := range s.transfer.shardDomains() {
				connectSource += " https://" + shardDomain + ":* wss://" + shardDomain + ":*"
			}
		}
		w.Header().Set("Content-Security-Policy",
			"default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' blob: data:; media-src 'self' blob:; frame-src "+frameSource+"; connect-src "+connectSource+"; object-src 'none'; base-uri 'none'; form-action 'self'")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "SAMEORIGIN")
		w.Header().Set("Permissions-Policy", "geolocation=(), microphone=()")
		switch r.URL.Path {
		case "/", "/index.html", "/sw.js", "/app.js", "/api.js", "/uploads.js", "/styles.css", "/manifest.webmanifest":
			w.Header().Set("Cache-Control", "no-cache")
		}
		next.ServeHTTP(w, r)
	})
}

func toWebSocketOrigin(origin string) string {
	if strings.HasPrefix(origin, "https://") {
		return "wss://" + strings.TrimPrefix(origin, "https://")
	}
	if strings.HasPrefix(origin, "http://") {
		return "ws://" + strings.TrimPrefix(origin, "http://")
	}
	return ""
}

func recoverPanics(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if recovered := recover(); recovered != nil {
				log.Printf("panic handling %s %s: %v\n%s", r.Method, r.URL.Path, recovered, debug.Stack())
				writeError(w, http.StatusInternalServerError, errors.New("服务器发生内部错误"))
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func requestLogger(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		next.ServeHTTP(w, r)
		if strings.HasPrefix(r.URL.Path, "/api/") {
			log.Printf("%s %s %s", r.Method, r.URL.Path, time.Since(start).Round(time.Millisecond))
		}
	})
}
