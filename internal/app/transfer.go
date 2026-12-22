package app

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	transferStateFileName = "stun.json"
	uploadTokenLifetime   = uploadExpiry
	contentTokenLifetime  = 5 * time.Minute
	stunShardCount        = 4
)

type transferState struct {
	IP           string    `json:"ip"`
	Port         int       `json:"port"`
	PreviousPort int       `json:"previousPort,omitempty"`
	UpdatedAt    time.Time `json:"updatedAt"`
	ReceivedAt   time.Time `json:"receivedAt"`
}

type transferClaims struct {
	Kind     string `json:"kind"`
	Resource string `json:"resource"`
	Username string `json:"username,omitempty"`
	RootPath string `json:"rootPath,omitempty"`
	Expires  int64  `json:"expires"`
}

type transferManager struct {
	mu           sync.RWMutex
	statePath    string
	domain       string
	webhookToken string
	signingKey   []byte
	state        transferState
}

func newTransferManager(metadataDirectory string, config Config) (*transferManager, error) {
	manager := &transferManager{
		statePath:    filepath.Join(metadataDirectory, transferStateFileName),
		domain:       config.STUNTransferDomain,
		webhookToken: config.STUNWebhookToken,
		signingKey:   []byte(config.TransferSigningKey),
	}
	if !manager.enabled() {
		return manager, nil
	}
	data, err := os.ReadFile(manager.statePath)
	if err != nil {
		if os.IsNotExist(err) {
			return manager, nil
		}
		return nil, fmt.Errorf("read STUN transfer state: %w", err)
	}
	if err := json.Unmarshal(data, &manager.state); err != nil {
		return nil, fmt.Errorf("decode STUN transfer state: %w", err)
	}
	if manager.state.Port < 1 || manager.state.Port > 65535 || net.ParseIP(manager.state.IP) == nil {
		return nil, errors.New("stored STUN transfer state is invalid")
	}
	return manager, nil
}

func (t *transferManager) enabled() bool {
	return t != nil && t.domain != "" && t.webhookToken != "" && len(t.signingKey) > 0
}

func (t *transferManager) shardDomains() []string {
	if !t.enabled() {
		return nil
	}
	prefix, rest, ok := strings.Cut(t.domain, ".")
	if !ok || prefix == "" || !strings.Contains(rest, ".") {
		return nil
	}
	domains := make([]string, 0, stunShardCount)
	for i := 1; i <= stunShardCount; i++ {
		domains = append(domains, fmt.Sprintf("%s-%d.%s", prefix, i, rest))
	}
	return domains
}

func (t *transferManager) snapshot() (transferState, string) {
	if !t.enabled() {
		return transferState{}, ""
	}
	t.mu.RLock()
	defer t.mu.RUnlock()
	if t.state.Port == 0 {
		return transferState{}, ""
	}
	return t.state, fmt.Sprintf("https://%s:%d", t.domain, t.state.Port)
}

func (t *transferManager) snapshotWithShards() (transferState, string, []string) {
	state, endpoint := t.snapshot()
	if endpoint == "" || state.Port == 0 {
		return state, endpoint, nil
	}
	domains := t.shardDomains()
	if len(domains) == 0 {
		return state, endpoint, nil
	}
	shards := make([]string, 0, len(domains))
	for _, d := range domains {
		shards = append(shards, fmt.Sprintf("https://%s:%d", d, state.Port))
	}
	return state, endpoint, shards
}

func (t *transferManager) signToken(kind, resource, username, rootPath string, lifetime time.Duration) string {
	if !t.enabled() {
		return ""
	}
	claims := transferClaims{
		Kind:     kind,
		Resource: resource,
		Username: username,
		RootPath: rootPath,
		Expires:  time.Now().Add(lifetime).Unix(),
	}
	payload, _ := json.Marshal(claims)
	payloadPart := base64.RawURLEncoding.EncodeToString(payload)
	mac := hmac.New(sha256.New, t.signingKey)
	_, _ = mac.Write([]byte(payloadPart))
	signature := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return payloadPart + "." + signature
}

func (t *transferManager) verifyToken(token, kind, resource string) (transferClaims, bool) {
	if !t.enabled() {
		return transferClaims{}, false
	}
	parts := strings.Split(token, ".")
	if len(parts) != 2 {
		return transferClaims{}, false
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return transferClaims{}, false
	}
	mac := hmac.New(sha256.New, t.signingKey)
	_, _ = mac.Write([]byte(parts[0]))
	if !hmac.Equal(signature, mac.Sum(nil)) {
		return transferClaims{}, false
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return transferClaims{}, false
	}
	var claims transferClaims
	if err := json.Unmarshal(payload, &claims); err != nil {
		return transferClaims{}, false
	}
	if claims.Kind == kind &&
		claims.Resource == resource &&
		claims.Expires > time.Now().Unix() {
		return claims, true
	}
	return transferClaims{}, false
}

func (s *Server) handleSTUNWebhook(w http.ResponseWriter, r *http.Request) {
	if !s.transfer.enabled() {
		writeError(w, http.StatusNotFound, errors.New("STUN 高速通道未启用"))
		return
	}
	authorization := strings.TrimSpace(r.Header.Get("Authorization"))
	if !strings.HasPrefix(authorization, "Bearer ") {
		writeError(w, http.StatusUnauthorized, errors.New("Webhook 令牌无效"))
		return
	}
	providedToken := strings.TrimSpace(strings.TrimPrefix(authorization, "Bearer "))
	if providedToken == "" ||
		!hmac.Equal([]byte(providedToken), []byte(s.transfer.webhookToken)) {
		writeError(w, http.StatusUnauthorized, errors.New("Webhook 令牌无效"))
		return
	}

	var request struct {
		Event        string          `json:"event"`
		IP           string          `json:"ip"`
		Port         int             `json:"port"`
		PreviousPort int             `json:"previous_port"`
		UpdatedAt    json.RawMessage `json:"updated_at"`
	}
	if err := decodeJSONAllowUnknown(w, r, &request); err != nil {
		writeError(w, http.StatusBadRequest, fmt.Errorf("Webhook JSON 格式错误: %w", err))
		return
	}
	request.Event = strings.TrimSpace(request.Event)
	request.IP = strings.TrimSpace(request.IP)
	isTest := request.Event == "test"
	if !isTest && request.Event != "stun_port_changed" {
		writeError(w, http.StatusBadRequest, errors.New("不支持的 Webhook 事件"))
		return
	}
	if net.ParseIP(request.IP) == nil {
		writeError(w, http.StatusBadRequest, errors.New("公网 IP 无效"))
		return
	}
	if request.Port < 1 || request.Port > 65535 {
		writeError(w, http.StatusBadRequest, errors.New("STUN 端口无效"))
		return
	}
	receivedAt := time.Now().UTC()
	var updatedAt time.Time
	if isTest {
		updatedAt = receivedAt
	} else {
		if len(request.UpdatedAt) == 0 ||
			json.Unmarshal(request.UpdatedAt, &updatedAt) != nil ||
			updatedAt.IsZero() {
			writeError(
				w,
				http.StatusBadRequest,
				errors.New("updated_at 必须是 RFC3339 时间，例如 2026-07-24T13:37:00.000Z"),
			)
			return
		}
		updatedAt = updatedAt.UTC()
	}

	state := transferState{
		IP:           request.IP,
		Port:         request.Port,
		PreviousPort: request.PreviousPort,
		UpdatedAt:    updatedAt,
		ReceivedAt:   receivedAt,
	}
	s.transfer.mu.Lock()
	accepted := isTest ||
		s.transfer.state.UpdatedAt.IsZero() ||
		state.UpdatedAt.After(s.transfer.state.UpdatedAt)
	if accepted {
		if err := writeJSONFileAtomic(s.transfer.statePath, state, 0o600); err != nil {
			s.transfer.mu.Unlock()
			writeError(w, http.StatusInternalServerError, errors.New("无法保存 STUN 端口"))
			return
		}
		s.transfer.state = state
	}
	current := s.transfer.state
	endpoint := ""
	if current.Port != 0 {
		endpoint = fmt.Sprintf("https://%s:%d", s.transfer.domain, current.Port)
	}
	s.transfer.mu.Unlock()

	message := "STUN 地址已更新"
	if isTest {
		message = "Webhook 测试成功，STUN 地址已更新"
	}
	if !accepted {
		message = "通知已接收，现有 STUN 地址时间较新，未覆盖"
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"event":        request.Event,
		"message":      message,
		"accepted":     accepted,
		"stateUpdated": accepted,
		"ip":           current.IP,
		"port":         current.Port,
		"endpoint":     endpoint,
		"updatedAt":    current.UpdatedAt,
		"receivedAt":   current.ReceivedAt,
	})
}

func (s *Server) handleGetTransfer(w http.ResponseWriter, _ *http.Request) {
	state, endpoint, shards := s.transfer.snapshotWithShards()
	if shards == nil {
		shards = []string{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"enabled":           s.transfer.enabled(),
		"available":         s.config.LANTransferOrigin != "" || endpoint != "",
		"lanBaseUrl":        s.config.LANTransferOrigin,
		"stunBaseUrl":       endpoint,
		"stunShardBaseUrls": shards,
		"baseUrl":           endpoint,
		"updatedAt":         state.UpdatedAt,
	})
}

func (s *Server) handleTransferContentPlan(w http.ResponseWriter, r *http.Request) {
	principal, paths, err := s.requestPaths(r)
	if err != nil {
		s.writePathError(w, err)
		return
	}
	var request struct {
		Path     string `json:"path"`
		Download bool   `json:"download"`
	}
	if err := decodeJSON(w, r, &request); err != nil {
		writeError(w, http.StatusBadRequest, errors.New("下载请求格式错误"))
		return
	}
	relative, absolute, err := paths.resolveExisting(request.Path)
	if err != nil {
		s.writePathError(w, err)
		return
	}
	info, err := os.Stat(absolute)
	if err != nil {
		s.writePathError(w, err)
		return
	}
	if !info.Mode().IsRegular() {
		writeError(w, http.StatusBadRequest, errors.New("目标不是普通文件"))
		return
	}

	query := url.Values{"path": []string{relative}}
	if request.Download {
		query.Set("download", "1")
	}
	fallbackURL := "/api/content?" + query.Encode()
	_, endpoint := s.transfer.snapshot()
	lanURL := ""
	directURL := ""
	if s.config.LANTransferOrigin != "" || endpoint != "" {
		query.Set("transfer_token", s.transfer.signToken("content", relative, principal.Username, principal.RootPath, contentTokenLifetime))
		transferPath := "/api/content?" + query.Encode()
		if s.config.LANTransferOrigin != "" {
			lanURL = s.config.LANTransferOrigin + transferPath
		}
		if endpoint != "" {
			directURL = endpoint + transferPath
		}
	}
	writeJSON(w, http.StatusOK, map[string]string{
		"lanUrl":      lanURL,
		"directUrl":   directURL,
		"fallbackUrl": fallbackURL,
	})
}

func (s *Server) attachUploadTransferToken(status *uploadStatus, owner, rootPath string) {
	if status == nil || !s.transfer.enabled() {
		return
	}
	status.TransferToken = s.transfer.signToken("upload", status.ID, owner, rootPath, uploadTokenLifetime)
}

func (s *Server) authorizeTransferRequest(r *http.Request) (authPrincipal, bool) {
	if !s.transfer.enabled() {
		return authPrincipal{}, false
	}
	if strings.HasPrefix(r.URL.Path, "/api/uploads/") &&
		(r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodPatch) {
		rest := strings.TrimPrefix(r.URL.Path, "/api/uploads/")
		isWS := false
		id := rest
		if strings.HasSuffix(rest, "/ws") && r.Method == http.MethodGet {
			id = strings.TrimSuffix(rest, "/ws")
			isWS = true
		}
		if !validUploadID(id) {
			return authPrincipal{}, false
		}
		token := r.Header.Get("X-ClawFiles-Transfer-Token")
		if token == "" && isWS {
			token = r.URL.Query().Get("transfer_token")
		}
		claims, ok := s.transfer.verifyToken(token, "upload", id)
		if !ok {
			return authPrincipal{}, false
		}
		return authPrincipal{
			Username:  claims.Username,
			RootPath:  claims.RootPath,
			FromToken: true,
		}, true
	}
	if r.URL.Path == "/api/content" &&
		(r.Method == http.MethodGet || r.Method == http.MethodHead) {
		relative, _, err := s.paths.resolve(r.URL.Query().Get("path"))
		if err != nil {
			return authPrincipal{}, false
		}
		claims, ok := s.transfer.verifyToken(r.URL.Query().Get("transfer_token"), "content", relative)
		if !ok {
			return authPrincipal{}, false
		}
		return authPrincipal{
			Username:  claims.Username,
			RootPath:  claims.RootPath,
			FromToken: true,
		}, true
	}
	if strings.HasPrefix(r.URL.Path, "/api/selection/archive/") &&
		(r.Method == http.MethodGet || r.Method == http.MethodHead) {
		id := strings.TrimPrefix(r.URL.Path, "/api/selection/archive/")
		if !validUploadID(id) {
			return authPrincipal{}, false
		}
		claims, ok := s.transfer.verifyToken(r.URL.Query().Get("transfer_token"), "archive", id)
		if !ok {
			return authPrincipal{}, false
		}
		return authPrincipal{
			Username:  claims.Username,
			RootPath:  claims.RootPath,
			FromToken: true,
		}, true
	}
	return authPrincipal{}, false
}

func (s *Server) transferCORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isTransferResource(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}
		origin := r.Header.Get("Origin")
		if origin == "" {
			next.ServeHTTP(w, r)
			return
		}
		if !validTransferOrigin(origin) {
			writeError(w, http.StatusForbidden, errors.New("跨域来源无效"))
			return
		}
		w.Header().Set("Access-Control-Allow-Origin", origin)
		w.Header().Add("Vary", "Origin")
		w.Header().Set("Access-Control-Allow-Methods", "GET, HEAD, PATCH, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers",
			"Accept, Content-Type, Range, Upload-Offset, Upload-Chunk-Length, X-ClawFiles-Request, X-ClawFiles-Transfer-Token")
		w.Header().Set("Access-Control-Expose-Headers",
			"Accept-Ranges, Content-Disposition, Content-Length, Content-Range, Upload-Length, Upload-Offset, X-ClawFiles-Estimated-Size")
		w.Header().Set("Access-Control-Max-Age", "86400")
		if r.Header.Get("Access-Control-Request-Private-Network") == "true" {
			w.Header().Set("Access-Control-Allow-Private-Network", "true")
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func isTransferResource(path string) bool {
	return path == "/api/health" ||
		path == "/api/content" ||
		strings.HasPrefix(path, "/api/uploads/") ||
		strings.HasPrefix(path, "/api/selection/archive/")
}

func validTransferOrigin(origin string) bool {
	parsed, err := url.Parse(origin)
	if err != nil || parsed.Host == "" || parsed.Path != "" || parsed.RawQuery != "" || parsed.Fragment != "" {
		return false
	}
	if parsed.Scheme == "https" {
		return true
	}
	if parsed.Scheme != "http" {
		return false
	}
	host := parsed.Hostname()
	return host == "localhost" || host == "127.0.0.1" || host == "::1"
}
