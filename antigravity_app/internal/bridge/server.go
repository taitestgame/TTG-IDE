// ============================================================================
// TỆP: internal/bridge/server.go
// MỤC ĐÍCH: Máy chủ HTTP cầu nối cục bộ: nhận yêu cầu, chuyển tiếp tới upstream hoặc trả lời dự phòng.
// LIÊN KẾT: Start/Close tạo và tắt Server; UpstreamFromEnv, APIKeyFromEnv đọc cấu hình môi trường; dùng handle, proxyOrFallback, writeJSON.
// ============================================================================

package bridge

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

// Config controls the small OpenAI-compatible bridge kept inside the Go app.
// [Config] Cấu trúc dữ liệu (struct) biểu diễn cấu hình hệ thống (internal/bridge/server.go).
type Config struct {
	ListenAddr        string
	UpstreamURL       string
	APIKey            string
	InboundToken      string // Empty: dedicated env credential or random per-process secret.
	AllowedOrigins    []string
	MaxBodyBytes      int64
	RequestTimeout    time.Duration
	RequestsPerMinute int
	MaxConcurrent     int
	ClientAliasPort   string // Host-only alias for in-process callers (normally 5050).
}

// Server exposes the stable local API used by the UI and external clients.
// [Server] Cấu trúc dữ liệu (struct) biểu diễn server (internal/bridge/server.go).
type Server struct {
	server            *http.Server
	listener          net.Listener
	upstream          *url.URL
	apiKey            string
	inboundToken      string
	allowedOrigins    map[string]bool
	maxBodyBytes      int64
	requestTimeout    time.Duration
	requestsPerMinute int
	client            *http.Client
	slots             chan struct{}
	rateMu            sync.Mutex
	windowStart       time.Time
	windowRequests    int
}

// UpstreamFromEnv resolves the optional remote provider without coupling the
// bridge to Python, Node, or a particular vendor.
// [UpstreamFromEnv] Tác dụng: Xử lý nghiệp vụ upstream from env | Gọi tới: os.Getenv.
func UpstreamFromEnv() string {
	for _, key := range []string{"TTGIDE_BRIDGE_UPSTREAM_URL", "AI_UPSTREAM_BASE_URL", "AI_BASE_URL", "OPENAI_BASE_URL"} {
		value := strings.TrimSpace(os.Getenv(key))
		if value == "" {
			continue
		}
		lower := strings.ToLower(strings.TrimRight(value, "/"))
		if strings.Contains(lower, "127.0.0.1:5050") || strings.Contains(lower, "localhost:5050") {
			continue
		}
		return value
	}
	return ""
}

// [APIKeyFromEnv] Tác dụng: Xử lý nghiệp vụ api key from env | Gọi tới: os.Getenv.
func APIKeyFromEnv() string {
	for _, key := range []string{"TTGIDE_BRIDGE_UPSTREAM_API_KEY", "AI_API_KEY", "OPENAI_API_KEY"} {
		if value := strings.TrimSpace(os.Getenv(key)); value != "" {
			return value
		}
	}
	return ""
}

// Start binds the local bridge and returns immediately. Chat requests are
// forwarded byte-for-byte so SSE streaming and tool-call payloads survive.
// [Start] Tác dụng: Khởi chạy tiến trình start | Gọi tới: url.Parse, http.HandlerFunc, net.Listen, Serve.
func Start(cfg Config) (*Server, error) {
	addr := cfg.ListenAddr
	if addr == "" {
		addr = "127.0.0.1:5050"
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil || net.ParseIP(host) == nil || !net.ParseIP(host).IsLoopback() {
		return nil, fmt.Errorf("model bridge must bind to a literal loopback address")
	}
	token := cfg.InboundToken
	if token == "" {
		token = os.Getenv("TTGIDE_BRIDGE_INBOUND_TOKEN")
	}
	if token == "" {
		secret := make([]byte, 32)
		if _, err := rand.Read(secret); err != nil {
			return nil, fmt.Errorf("cannot initialize bridge authentication")
		}
		token = hex.EncodeToString(secret)
	}
	if len(token) < 32 || strings.ContainsAny(token, " \t\r\n") || (cfg.APIKey != "" && token == cfg.APIKey) {
		return nil, fmt.Errorf("bridge inbound credential must be independent and at least 32 non-whitespace characters")
	}
	origins := cfg.AllowedOrigins
	if origins == nil {
		origins = []string{"http://localhost:5173", "http://127.0.0.1:5173"}
	}
	allowedOrigins := map[string]bool{}
	for _, origin := range origins {
		u, err := url.Parse(origin)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || strings.Contains(origin, "*") {
			return nil, fmt.Errorf("invalid bridge origin allowlist")
		}
		allowedOrigins[origin] = true
	}
	if cfg.MaxBodyBytes <= 0 {
		cfg.MaxBodyBytes = 16 << 20
	}
	if cfg.RequestTimeout <= 0 {
		cfg.RequestTimeout = 2 * time.Minute
	}
	if cfg.RequestsPerMinute <= 0 {
		cfg.RequestsPerMinute = 240
	}
	if cfg.MaxConcurrent <= 0 {
		cfg.MaxConcurrent = 8
	}
	var upstream *url.URL
	if strings.TrimSpace(cfg.UpstreamURL) != "" {
		parsed, err := url.Parse(strings.TrimRight(strings.TrimSpace(cfg.UpstreamURL), "/"))
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
			return nil, fmt.Errorf("invalid bridge upstream URL")
		}
		upstream = parsed
	}
	s := &Server{upstream: upstream, apiKey: cfg.APIKey, inboundToken: token, allowedOrigins: allowedOrigins,
		maxBodyBytes: cfg.MaxBodyBytes, requestTimeout: cfg.RequestTimeout, requestsPerMinute: cfg.RequestsPerMinute,
		slots: make(chan struct{}, cfg.MaxConcurrent), client: &http.Client{Timeout: cfg.RequestTimeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	s.server = &http.Server{Handler: http.HandlerFunc(s.handle), ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout: 30 * time.Second, WriteTimeout: cfg.RequestTimeout + 10*time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 32 << 10}
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	s.listener = listener
	registerLocalBridge(s, cfg.ClientAliasPort)
	go func() { _ = s.server.Serve(listener) }()
	return s, nil
}

// [Server.Close] Tác dụng: Đóng kết nối / giải phóng tài nguyên close | Gọi tới: Shutdown.
func (s *Server) Close(ctx context.Context) error {
	if s == nil || s.server == nil {
		return nil
	}
	unregisterLocalBridge(s)
	return s.server.Shutdown(ctx)
}

// Addr exposes only the loopback address, never the inbound credential.
func (s *Server) Addr() string {
	if s == nil || s.listener == nil {
		return ""
	}
	return s.listener.Addr().String()
}

// [Server.handle] Tác dụng: Xử lý sự kiện / yêu cầu handle | Gọi tới: Set, w.Header, w.WriteHeader, s.writeJSON, s.writeError, s.proxyOrFallback.
func (s *Server) handle(w http.ResponseWriter, r *http.Request) {
	origin := r.Header.Get("Origin")
	if origin != "" {
		if !s.allowedOrigins[origin] {
			s.writeError(w, http.StatusForbidden, "origin_denied", "origin is not permitted")
			return
		}
		w.Header().Set("Access-Control-Allow-Origin", origin)
		w.Header().Add("Vary", "Origin")
	}
	if r.Method == http.MethodOptions {
		if origin == "" {
			s.writeError(w, http.StatusForbidden, "origin_denied", "preflight requires an allowed origin")
			return
		}
		w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, "+LocalTokenHeader)
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
		w.WriteHeader(http.StatusNoContent)
		return
	}
	provided := r.Header.Get(LocalTokenHeader)
	if fields := strings.Fields(r.Header.Get("Authorization")); provided == "" && len(fields) == 2 && strings.EqualFold(fields[0], "Bearer") {
		provided = fields[1]
	}
	if s.inboundToken == "" || subtle.ConstantTimeCompare([]byte(provided), []byte(s.inboundToken)) != 1 {
		s.writeError(w, http.StatusUnauthorized, "unauthorized", "valid bridge authentication is required")
		return
	}
	if !s.admitRequest() {
		w.Header().Set("Retry-After", "60")
		s.writeError(w, http.StatusTooManyRequests, "rate_limited", "bridge request limit reached")
		return
	}
	select {
	case s.slots <- struct{}{}:
		defer func() { <-s.slots }()
	default:
		w.Header().Set("Retry-After", "1")
		s.writeError(w, http.StatusTooManyRequests, "busy", "bridge concurrency limit reached")
		return
	}
	if r.Body != nil {
		r.Body = http.MaxBytesReader(w, r.Body, s.maxBodyBytes)
		body, err := io.ReadAll(r.Body)
		_ = r.Body.Close()
		if err != nil {
			s.writeError(w, http.StatusRequestEntityTooLarge, "body_rejected", "request body exceeds limit or could not be read")
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		r.ContentLength = int64(len(body))
	}
	switch r.URL.Path {
	case "/health", "/v1/health":
		s.writeJSON(w, http.StatusOK, map[string]any{"status": "healthy", "service": "TTGIDE Go Bridge", "upstream": s.upstream != nil})
	case "/models", "/v1/models":
		if r.Method != http.MethodGet {
			s.writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "models requires GET")
			return
		}
		s.proxyOrFallback(w, r, true)
	case "/chat/completions", "/v1/chat/completions":
		if r.Method != http.MethodPost {
			s.writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "chat completions requires POST")
			return
		}
		s.proxyOrFallback(w, r, false)
	default:
		s.writeError(w, http.StatusNotFound, "not_found", "unknown bridge endpoint")
	}
}

// [Server.proxyOrFallback] Tác dụng: Xử lý nghiệp vụ proxy or Model dự phòng tự xoay | Gọi tới: s.writeJSON, s.writeError, http.NewRequestWithContext, r.Context, target.String, Clone, Get, Set, Do, Close, w.WriteHeader, io.Copy.
func (s *Server) proxyOrFallback(w http.ResponseWriter, r *http.Request, models bool) {
	if s.upstream == nil {
		if models {
			s.writeJSON(w, http.StatusOK, map[string]any{"object": "list", "data": []map[string]any{}})
			return
		}
		s.writeError(w, http.StatusServiceUnavailable, "upstream_not_configured", "set TTGIDE_BRIDGE_UPSTREAM_URL or AI_UPSTREAM_BASE_URL")
		return
	}
	target := *s.upstream
	incoming := r.URL.Path
	if strings.HasSuffix(target.Path, "/v1") && strings.HasPrefix(incoming, "/v1/") {
		incoming = strings.TrimPrefix(incoming, "/v1")
	}
	target.Path = strings.TrimRight(target.Path, "/") + incoming
	target.RawQuery = r.URL.RawQuery
	ctx, cancel := context.WithTimeout(r.Context(), s.requestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, r.Method, target.String(), r.Body)
	if err != nil {
		s.writeError(w, http.StatusBadGateway, "upstream_request_error", "cannot construct upstream request")
		return
	}
	req.ContentLength = r.ContentLength
	for _, name := range []string{"Content-Type", "Accept", "OpenAI-Organization", "OpenAI-Project", "OpenAI-Beta"} {
		if value := r.Header.Get(name); value != "" {
			req.Header.Set(name, value)
		}
	}
	if s.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+s.apiKey)
	} else if fields := strings.Fields(r.Header.Get("Authorization")); len(fields) == 2 && strings.EqualFold(fields[0], "Bearer") && fields[1] != s.inboundToken {
		// A separately authenticated client may supply its own upstream key.
		// Never reuse the bridge's inbound bearer credential upstream.
		req.Header.Set("Authorization", "Bearer "+fields[1])
	}
	resp, err := s.client.Do(req)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			s.writeError(w, http.StatusGatewayTimeout, "upstream_timeout", "upstream request timed out")
		} else {
			s.writeError(w, http.StatusBadGateway, "upstream_unreachable", "upstream request failed")
		}
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		s.writeError(w, http.StatusBadGateway, "upstream_redirect_denied", "upstream redirects are not permitted")
		return
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if retry := resp.Header.Get("Retry-After"); retry != "" {
			w.Header().Set("Retry-After", retry)
		}
		s.writeError(w, resp.StatusCode, "upstream_failed", "upstream returned an unsuccessful response")
		return
	}
	// Do not let upstream cookies/CORS/Location/credential headers cross this boundary.
	for _, key := range []string{"Content-Type", "Cache-Control"} {
		if value := resp.Header.Get(key); value != "" {
			w.Header().Set(key, value)
		}
	}
	w.WriteHeader(resp.StatusCode)
	if strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "text/event-stream") {
		_, _ = io.Copy(flushingWriter{w}, resp.Body)
	} else {
		_, _ = io.Copy(w, resp.Body)
	}
}

func (s *Server) admitRequest() bool {
	s.rateMu.Lock()
	defer s.rateMu.Unlock()
	now := time.Now()
	if s.windowStart.IsZero() || now.Sub(s.windowStart) >= time.Minute {
		s.windowStart = now
		s.windowRequests = 0
	}
	if s.windowRequests >= s.requestsPerMinute {
		return false
	}
	s.windowRequests++
	return true
}

type flushingWriter struct{ http.ResponseWriter }

func (w flushingWriter) Write(b []byte) (int, error) {
	n, err := w.ResponseWriter.Write(b)
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
	return n, err
}

// [Server.writeJSON] Tác dụng: Ghi dữ liệu json | Gọi tới: Set, w.Header, w.WriteHeader, Encode, json.NewEncoder.
func (s *Server) writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

// [Server.writeError] Tác dụng: Ghi dữ liệu lỗi phát sinh | Gọi tới: s.writeJSON.
func (s *Server) writeError(w http.ResponseWriter, status int, code, message string) {
	s.writeJSON(w, status, map[string]any{"error": map[string]string{"type": code, "code": code, "message": message}})
}
