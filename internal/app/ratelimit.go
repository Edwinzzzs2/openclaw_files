package app

import (
	"context"
	"encoding/json"
	"errors"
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
	defaultExternalDownloadLimitKBps = 1024 // 1 MiB/s
	maxExternalDownloadLimitKBps     = 10 * 1024 * 1024
	rateLimitSliceBytes              = 32 * 1024
	settingsFileName                 = "settings.json"
)

type persistedSettings struct {
	ExternalDownloadLimitKBps *int64 `json:"externalDownloadLimitKBps,omitempty"`
}

type outboundRateLimiter struct {
	mu           sync.Mutex
	settingsPath string
	lanHost      string
	limitKBps    int64
	tokens       float64
	lastRefill   time.Time
	limitChanged chan struct{}
}

func newOutboundRateLimiter(metadataDirectory string, lanTransferOrigin string, defaultLimitKBps int64) *outboundRateLimiter {
	if defaultLimitKBps < 0 {
		defaultLimitKBps = 0
	}
	var lanHost string
	if lanTransferOrigin != "" {
		if parsed, err := url.Parse(lanTransferOrigin); err == nil {
			lanHost = strings.ToLower(stripHostPort(parsed.Host))
		}
	}
	limiter := &outboundRateLimiter{
		settingsPath: filepath.Join(metadataDirectory, settingsFileName),
		lanHost:      lanHost,
		limitKBps:    defaultLimitKBps,
		lastRefill:   time.Now(),
		limitChanged: make(chan struct{}),
	}
	if data, err := os.ReadFile(limiter.settingsPath); err == nil {
		var saved persistedSettings
		if json.Unmarshal(data, &saved) == nil && saved.ExternalDownloadLimitKBps != nil && *saved.ExternalDownloadLimitKBps >= 0 {
			limiter.limitKBps = *saved.ExternalDownloadLimitKBps
		}
	}
	limiter.resetBucketLocked(time.Now())
	return limiter
}

func (l *outboundRateLimiter) resetBucketLocked(now time.Time) {
	// Keep burst small (0.125s of bandwidth, bounded to 32–256 KiB).
	rateBytesPerSec := float64(l.limitKBps) * 1024
	burst := rateBytesPerSec * 0.125
	if burst < rateLimitSliceBytes {
		burst = rateLimitSliceBytes
	}
	if burst > 256*1024 {
		burst = 256 * 1024
	}
	if l.tokens > burst {
		l.tokens = burst
	}
	l.lastRefill = now
}

func (l *outboundRateLimiter) getLimitKBps() int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.limitKBps
}

func (l *outboundRateLimiter) setLimitKBps(kbps int64) error {
	if kbps < 0 || kbps > maxExternalDownloadLimitKBps {
		return errors.New("限速数值超出有效范围")
	}
	if err := os.MkdirAll(filepath.Dir(l.settingsPath), 0o750); err != nil {
		return err
	}
	payload := persistedSettings{
		ExternalDownloadLimitKBps: &kbps,
	}
	encoded, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return err
	}
	tmpPath := l.settingsPath + ".tmp"
	if err := os.WriteFile(tmpPath, encoded, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, l.settingsPath); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}

	l.mu.Lock()
	l.limitKBps = kbps
	l.resetBucketLocked(time.Now())
	close(l.limitChanged)
	l.limitChanged = make(chan struct{})
	l.mu.Unlock()
	return nil
}

func (l *outboundRateLimiter) wait(ctx context.Context, n int) error {
	if n <= 0 {
		return nil
	}
	for {
		l.mu.Lock()
		if err := ctx.Err(); err != nil {
			l.mu.Unlock()
			return err
		}
		if l.limitKBps <= 0 {
			l.mu.Unlock()
			return nil
		}
		rate := float64(l.limitKBps) * 1024.0
		burst := rate * 0.125
		if burst < rateLimitSliceBytes {
			burst = rateLimitSliceBytes
		}
		if burst > 256*1024 {
			burst = 256 * 1024
		}

		now := time.Now()
		elapsed := now.Sub(l.lastRefill).Seconds()
		if elapsed > 0 {
			l.tokens += elapsed * rate
			if l.tokens > burst {
				l.tokens = burst
			}
			l.lastRefill = now
		}

		need := float64(n)
		if l.tokens >= need {
			l.tokens -= need
			l.mu.Unlock()
			return nil
		}

		// Waiting does not reserve a future slot or remove partial tokens.
		// Every downloader must recheck and debit the same bucket after waking.
		// This prevents concurrent timers from granting the same bandwidth, and
		// a canceled waiter leaves no future reservation behind.
		deficit := need - l.tokens
		waitDuration := time.Duration((deficit / rate) * float64(time.Second))
		if waitDuration <= 0 {
			waitDuration = time.Nanosecond
		}
		changed := l.limitChanged
		l.mu.Unlock()

		timer := time.NewTimer(waitDuration)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-changed:
			timer.Stop()
		case <-timer.C:
		}
	}
}

func (l *outboundRateLimiter) isExternalRequest(r *http.Request) bool {
	// 1. Check forwarded client IPs first: any public IP in X-Forwarded-For / X-Real-IP is external.
	for _, raw := range []string{r.Header.Get("X-Forwarded-For"), r.Header.Get("X-Real-IP")} {
		for _, part := range strings.Split(raw, ",") {
			candidate := strings.TrimSpace(part)
			if candidate == "" {
				continue
			}
			if ip := net.ParseIP(candidate); ip != nil && isPublicIP(ip) {
				return true
			}
		}
	}

	reqHost := strings.ToLower(stripHostPort(r.Host))
	// 2. Explicit LAN transfer domain (e.g. macfiles-lan.dolast.top) with no public forwarded IP -> LAN.
	if l.lanHost != "" && reqHost == l.lanHost {
		return false
	}

	// 3. Direct localhost / .local / private IP host -> LAN (unless direct RemoteAddr is somehow public).
	if reqHost == "" || reqHost == "localhost" || strings.HasSuffix(reqHost, ".local") {
		if remoteIP := net.ParseIP(stripHostPort(r.RemoteAddr)); remoteIP != nil && isPublicIP(remoteIP) {
			return true
		}
		return false
	}
	if hostIP := net.ParseIP(reqHost); hostIP != nil {
		return isPublicIP(hostIP)
	}

	// 4. Any non-LAN domain (STUN domain, shard domain, FRP / tunnel relay domain) -> external.
	return true
}

func (l *outboundRateLimiter) wrapDownloadWriter(w http.ResponseWriter, r *http.Request) http.ResponseWriter {
	if l == nil || l.getLimitKBps() <= 0 || !l.isExternalRequest(r) {
		return w
	}
	return &throttledResponseWriter{
		ResponseWriter: w,
		ctx:            r.Context(),
		limiter:        l,
	}
}

type throttledResponseWriter struct {
	http.ResponseWriter
	ctx     context.Context
	limiter *outboundRateLimiter
}

// Unwrap allows http.ResponseController to reach SetWriteDeadline / Flush while
// preventing io.CopyN from bypassing Write via io.ReaderFrom (sendfile).
func (tw *throttledResponseWriter) Unwrap() http.ResponseWriter {
	return tw.ResponseWriter
}

func (tw *throttledResponseWriter) Flush() {
	if flusher, ok := tw.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (tw *throttledResponseWriter) Write(p []byte) (int, error) {
	total := 0
	for len(p) > 0 {
		chunk := p
		if len(chunk) > rateLimitSliceBytes {
			chunk = chunk[:rateLimitSliceBytes]
		}
		if err := tw.limiter.wait(tw.ctx, len(chunk)); err != nil {
			return total, err
		}
		n, err := tw.ResponseWriter.Write(chunk)
		total += n
		if err != nil {
			return total, err
		}
		p = p[n:]
	}
	return total, nil
}

func isPublicIP(ip net.IP) bool {
	return !ip.IsLoopback() &&
		!ip.IsPrivate() &&
		!ip.IsLinkLocalUnicast() &&
		!ip.IsLinkLocalMulticast() &&
		!ip.IsUnspecified()
}

func stripHostPort(hostport string) string {
	trimmed := strings.TrimSpace(hostport)
	if host, _, err := net.SplitHostPort(trimmed); err == nil {
		return strings.Trim(host, "[]")
	}
	return strings.Trim(trimmed, "[]")
}

func (s *Server) handleGetAdminSettings(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"externalDownloadLimitKBps": s.downloadLimiter.getLimitKBps(),
	})
}

func (s *Server) handleUpdateAdminSettings(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	var req struct {
		ExternalDownloadLimitKBps *int64 `json:"externalDownloadLimitKBps"`
	}
	if err := decodeJSON(w, r, &req); err != nil || req.ExternalDownloadLimitKBps == nil {
		writeError(w, http.StatusBadRequest, errors.New("设置参数无效"))
		return
	}
	if err := s.downloadLimiter.setLimitKBps(*req.ExternalDownloadLimitKBps); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"externalDownloadLimitKBps": s.downloadLimiter.getLimitKBps(),
	})
}
