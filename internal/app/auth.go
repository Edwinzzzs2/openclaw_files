package app

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	sessionCookieName = "clawfiles_session"
	sessionLifetime   = 30 * 24 * time.Hour
)

type principalContextKey struct{}

func withPrincipal(r *http.Request, principal authPrincipal) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), principalContextKey{}, principal))
}

func principalFromRequest(r *http.Request) (authPrincipal, bool) {
	principal, ok := r.Context().Value(principalContextKey{}).(authPrincipal)
	return principal, ok
}

type sessionPayload struct {
	Username string `json:"u"`
	Expires  int64  `json:"e"`
	Version  string `json:"v"`
}

type loginAttempt struct {
	windowStart time.Time
	count       int
}

type authenticator struct {
	password        string
	cookieSecure    bool
	openclawEnabled bool
	tokenUsage      *tokenUsageService
	users           *userStore
	key             []byte
	mu              sync.Mutex
	attempts        map[string]loginAttempt
}

func newAuthenticator(password string, cookieSecure, openclawEnabled bool, tokenUsage *tokenUsageService, users *userStore) *authenticator {
	var key []byte
	if password != "" {
		sum := sha256.Sum256([]byte("clawfiles/session/" + password))
		key = sum[:]
	} else {
		key = make([]byte, 32)
		_, _ = rand.Read(key)
	}
	return &authenticator{
		password:        password,
		cookieSecure:    cookieSecure,
		openclawEnabled: openclawEnabled,
		tokenUsage:      tokenUsage,
		users:           users,
		key:             key,
		attempts:        make(map[string]loginAttempt),
	}
}

func (a *authenticator) enabled() bool {
	return a.password != "" || (a.users != nil && a.users.hasUsers())
}

func (a *authenticator) authenticate(r *http.Request) (authPrincipal, bool) {
	if !a.enabled() {
		return authPrincipal{
			Username: builtInAdminUsername,
			Role:     roleAdmin,
			RootPath: "",
			BuiltIn:  true,
		}, true
	}
	cookie, err := r.Cookie(sessionCookieName)
	if err != nil {
		return authPrincipal{}, false
	}
	parts := strings.Split(cookie.Value, ".")
	if len(parts) != 2 {
		return authPrincipal{}, false
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return authPrincipal{}, false
	}
	if !hmac.Equal(signature, a.sign(parts[0])) {
		return authPrincipal{}, false
	}
	rawPayload, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return authPrincipal{}, false
	}
	var payload sessionPayload
	if err := json.Unmarshal(rawPayload, &payload); err != nil {
		return authPrincipal{}, false
	}
	if time.Now().Unix() >= payload.Expires {
		return authPrincipal{}, false
	}
	username := normalizeUsername(payload.Username)
	if username == builtInAdminUsername {
		if a.password == "" || payload.Version != a.adminSessionVersion() {
			return authPrincipal{}, false
		}
		return authPrincipal{
			Username: builtInAdminUsername,
			Role:     roleAdmin,
			RootPath: "",
			BuiltIn:  true,
		}, true
	}
	if a.users == nil {
		return authPrincipal{}, false
	}
	record, ok := a.users.get(username)
	if !ok || record.Disabled {
		return authPrincipal{}, false
	}
	if payload.Version != sessionVersionForSecret(record.PasswordHash) {
		return authPrincipal{}, false
	}
	return authPrincipal{
		Username:           record.Username,
		Role:               record.Role,
		RootPath:           record.RootPath,
		CanControlOpenClaw: record.Role == roleAdmin || record.CanControlOpenClaw,
		TokenProviders:     append([]string(nil), record.TokenProviders...),
		BuiltIn:            false,
	}, true
}

func (a *authenticator) authenticated(r *http.Request) bool {
	_, ok := a.authenticate(r)
	return ok
}

func (a *authenticator) login(w http.ResponseWriter, r *http.Request) {
	if !a.allowAttempt(clientIP(r)) {
		writeError(w, http.StatusTooManyRequests, errors.New("登录尝试过多，请稍后再试"))
		return
	}

	var request struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := decodeJSON(w, r, &request); err != nil {
		writeError(w, http.StatusBadRequest, errors.New("登录请求格式错误"))
		return
	}
	if !a.enabled() {
		principal := authPrincipal{
			Username: builtInAdminUsername,
			Role:     roleAdmin,
			RootPath: "",
			BuiltIn:  true,
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"authenticated": true,
			"user":          a.users.viewForPrincipal(principal),
		})
		return
	}

	username := normalizeUsername(request.Username)
	if username == "" {
		username = builtInAdminUsername
	}

	var principal authPrincipal
	var version string
	if username == builtInAdminUsername {
		if a.password == "" || subtle.ConstantTimeCompare([]byte(request.Password), []byte(a.password)) != 1 {
			writeError(w, http.StatusUnauthorized, errors.New("用户名或密码错误"))
			return
		}
		principal = authPrincipal{
			Username: builtInAdminUsername,
			Role:     roleAdmin,
			RootPath: "",
			BuiltIn:  true,
		}
		version = a.adminSessionVersion()
	} else {
		if a.users == nil {
			writeError(w, http.StatusUnauthorized, errors.New("用户名或密码错误"))
			return
		}
		record, ok := a.users.get(username)
		if !ok || !verifyPassword(request.Password, record.PasswordHash) {
			writeError(w, http.StatusUnauthorized, errors.New("用户名或密码错误"))
			return
		}
		if record.Disabled {
			writeError(w, http.StatusForbidden, errors.New("该账号已被禁用"))
			return
		}
		if record.RootPath != "" {
			if _, err := a.users.paths.ensureSubdirectory(record.RootPath); err != nil {
				writeError(w, http.StatusInternalServerError, errors.New("无法初始化用户根目录"))
				return
			}
		}
		principal = authPrincipal{
			Username:           record.Username,
			Role:               record.Role,
			RootPath:           record.RootPath,
			CanControlOpenClaw: record.Role == roleAdmin || record.CanControlOpenClaw,
			TokenProviders:     append([]string(nil), record.TokenProviders...),
			BuiltIn:            false,
		}
		version = sessionVersionForSecret(record.PasswordHash)
	}

	expiry := time.Now().Add(sessionLifetime)
	payloadBytes, err := json.Marshal(sessionPayload{
		Username: principal.Username,
		Expires:  expiry.Unix(),
		Version:  version,
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, errors.New("无法创建登录会话"))
		return
	}
	payloadPart := base64.RawURLEncoding.EncodeToString(payloadBytes)
	signaturePart := base64.RawURLEncoding.EncodeToString(a.sign(payloadPart))
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    payloadPart + "." + signaturePart,
		Path:     "/",
		Expires:  expiry,
		MaxAge:   int(sessionLifetime.Seconds()),
		HttpOnly: true,
		Secure:   a.cookieSecure,
		SameSite: http.SameSiteStrictMode,
	})
	response := map[string]any{
		"authenticated": true,
		"user":          a.users.viewForPrincipal(principal),
	}
	if principal.canManageOpenClaw() {
		response["openclawEnabled"] = a.openclawEnabled
	}
	if principal.isAdmin() || (a.tokenUsage != nil && len(a.tokenUsage.allowedProviders(principal)) > 0) {
		response["tokenUsageEnabled"] = true
	}
	writeJSON(w, http.StatusOK, response)
}

func (a *authenticator) logout(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   a.cookieSecure,
		SameSite: http.SameSiteStrictMode,
	})
	writeJSON(w, http.StatusOK, map[string]bool{"authenticated": false})
}

func (a *authenticator) adminSessionVersion() string {
	return sessionVersionForSecret(a.password)
}

func sessionVersionForSecret(secret string) string {
	sum := sha256.Sum256([]byte("clawfiles/session-version/" + secret))
	return hex.EncodeToString(sum[:8])
}

func (a *authenticator) sign(value string) []byte {
	mac := hmac.New(sha256.New, a.key)
	_, _ = mac.Write([]byte(value))
	return mac.Sum(nil)
}

func (a *authenticator) allowAttempt(ip string) bool {
	const window = 5 * time.Minute
	const maxAttempts = 10

	now := time.Now()
	a.mu.Lock()
	defer a.mu.Unlock()
	entry := a.attempts[ip]
	if entry.windowStart.IsZero() || now.Sub(entry.windowStart) > window {
		entry = loginAttempt{windowStart: now}
	}
	entry.count++
	a.attempts[ip] = entry
	return entry.count <= maxAttempts
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err == nil {
		return host
	}
	return r.RemoteAddr
}
