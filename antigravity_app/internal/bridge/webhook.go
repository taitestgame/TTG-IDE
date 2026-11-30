// ============================================================================
// TỆP: internal/bridge/webhook.go
// MỤC ĐÍCH: Máy chủ webhook: nhận lời gọi có xác thực bearer token, chống trùng và giới hạn tốc độ rồi chạy job.
// LIÊN KẾT: NewWebhookServer, Start, SetTargets, Close được ứng dụng/scheduler gọi; callback WebhookRun thực thi job; NewWebhookToken tạo token.
// ============================================================================

package bridge

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

const webhookMaxBody = 64 * 1024
const webhookPathPrefix = "/cron/webhook/"

// WebhookTarget is one cron job reachable through the webhook receiver.
// Token is the per-job secret; it never leaves the workspace database.
// [WebhookTarget] Cấu trúc dữ liệu (struct) biểu diễn webhook target (internal/bridge/webhook.go).
type WebhookTarget struct {
	ID    string
	Token string
}

// WebhookRun is the callback invoked after a webhook request validates.
// It must not block the HTTP handler beyond the request deadline.
type WebhookRun func(ctx context.Context, jobID string, payload map[string]any)

// webhookRateWindow and webhookRateBurst bound how often one job can be
// triggered. A leaked token then cannot be used as a run amplifier.
const (
	webhookRateWindow = time.Minute
	webhookRateBurst  = 6
)

// WebhookServer receives external cron triggers. It binds to loopback only,
// requires a per-job bearer token, rejects replayed X-TTG-Delivery IDs, caps
// request bodies and rate-limits each job.
// [WebhookServer] Cấu trúc dữ liệu (struct) biểu diễn webhook server (internal/bridge/webhook.go).
type WebhookServer struct {
	server   *http.Server
	listener net.Listener
	run      WebhookRun

	mu      sync.RWMutex
	targets map[string]WebhookTarget
	seen    map[string]time.Time
	hits    map[string][]time.Time
}

// NewWebhookServer builds a receiver with no targets registered.
// [NewWebhookServer] Tác dụng: Khởi tạo đối tượng mới cho webhook server | Tệp: internal/bridge/webhook.go.
func NewWebhookServer(run WebhookRun) *WebhookServer {
	return &WebhookServer{
		run:     run,
		targets: make(map[string]WebhookTarget),
		seen:    make(map[string]time.Time),
		hits:    make(map[string][]time.Time),
	}
}

// Start binds the receiver on a loopback address. An empty addr means
// 127.0.0.1:0 (ephemeral port, readable from Addr()).
// [WebhookServer.Start] Tác dụng: Khởi chạy tiến trình start | Gọi tới: net.SplitHostPort, net.ParseIP, ip.IsLoopback, net.Listen, http.HandlerFunc.
func (s *WebhookServer) Start(addr string) error {
	if addr == "" {
		addr = "127.0.0.1:0"
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("invalid webhook listen address: %w", err)
	}
	if ip := net.ParseIP(host); ip != nil && !ip.IsLoopback() {
		return fmt.Errorf("webhook receiver must bind to loopback")
	}
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	s.listener = listener
	s.server = &http.Server{Handler: http.HandlerFunc(s.handle), ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = s.server.Serve(listener) }()
	return nil
}

// Addr returns the bound address, or "" before Start.
// [WebhookServer.Addr] Tác dụng: Xử lý nghiệp vụ addr | Gọi tới: String, Addr.
func (s *WebhookServer) Addr() string {
	if s == nil || s.listener == nil {
		return ""
	}
	return s.listener.Addr().String()
}

// URL returns the full trigger URL for a job.
// [WebhookServer.URL] Tác dụng: Xử lý nghiệp vụ url | Gọi tới: s.Addr.
func (s *WebhookServer) URL(jobID string) string {
	if s.Addr() == "" || jobID == "" {
		return ""
	}
	return "http://" + s.Addr() + webhookPathPrefix + jobID
}

// SetTargets replaces the registered jobs. Called after any schedule edit.
// [WebhookServer.SetTargets] Tác dụng: Thiết lập cấu hình / giá trị cho targets | Tệp: internal/bridge/webhook.go.
func (s *WebhookServer) SetTargets(targets []WebhookTarget) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.targets = make(map[string]WebhookTarget, len(targets))
	for _, target := range targets {
		if strings.TrimSpace(target.ID) == "" || strings.TrimSpace(target.Token) == "" {
			continue
		}
		s.targets[target.ID] = target
	}
}

// Close shuts the receiver down.
// [WebhookServer.Close] Tác dụng: Đóng kết nối / giải phóng tài nguyên close | Gọi tới: Shutdown.
func (s *WebhookServer) Close(ctx context.Context) error {
	if s == nil || s.server == nil {
		return nil
	}
	return s.server.Shutdown(ctx)
}

// NewWebhookToken returns a 32-byte hex secret for a job.
// [NewWebhookToken] Tác dụng: Khởi tạo đối tượng mới cho webhook Token | Gọi tới: rand.Read, hex.EncodeToString.
func NewWebhookToken() (string, error) {
	var buf [32]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf[:]), nil
}

// [WebhookServer.handle] Tác dụng: Xử lý sự kiện / yêu cầu handle | Gọi tới: http.Error, bearerToken, Get, sha256.Sum256, subtle.ConstantTimeCompare, s.allow, io.ReadAll, json.Unmarshal, s.claimDelivery, context.WithTimeout, cancel, s.run, Set, Encode.
func (s *WebhookServer) handle(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	jobID := strings.TrimPrefix(r.URL.Path, webhookPathPrefix)
	if jobID == r.URL.Path || strings.TrimSpace(jobID) == "" || strings.Contains(jobID, "/") {
		http.Error(w, "unknown webhook", http.StatusNotFound)
		return
	}
	s.mu.RLock()
	target, ok := s.targets[jobID]
	s.mu.RUnlock()
	if !ok {
		http.Error(w, "unknown webhook", http.StatusNotFound)
		return
	}
	provided := bearerToken(r.Header.Get("Authorization"))
	if provided == "" {
		provided = r.Header.Get("X-TTG-Token")
	}
	expected := sha256.Sum256([]byte(target.Token))
	actual := sha256.Sum256([]byte(provided))
	if subtle.ConstantTimeCompare(expected[:], actual[:]) != 1 {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if !s.allow(target.ID) {
		http.Error(w, "too many triggers", http.StatusTooManyRequests)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, webhookMaxBody+1))
	if err != nil {
		http.Error(w, "unreadable body", http.StatusBadRequest)
		return
	}
	if len(body) > webhookMaxBody {
		http.Error(w, "payload too large", http.StatusRequestEntityTooLarge)
		return
	}
	payload := map[string]any{}
	if len(strings.TrimSpace(string(body))) > 0 {
		var decoded any
		if err := json.Unmarshal(body, &decoded); err != nil {
			http.Error(w, "payload must be a JSON object", http.StatusBadRequest)
			return
		}
		// `null`, an array or a scalar is not a JSON object.
		object, ok := decoded.(map[string]any)
		if !ok {
			http.Error(w, "payload must be a JSON object", http.StatusBadRequest)
			return
		}
		payload = object
	}
	// Replay protection runs last, once the request is known to be
	// authentic and well formed: a retry after a syntax error must not be
	// mistaken for a replay, and the id is scoped per job so two jobs may
	// legitimately share one delivery id.
	delivery := strings.TrimSpace(r.Header.Get("X-TTG-Delivery"))
	if delivery != "" {
		if !s.claimDelivery(target.ID + ":" + delivery) {
			http.Error(w, "replayed delivery", http.StatusConflict)
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	if s.run != nil {
		s.run(ctx, target.ID, payload)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"status": "accepted", "job": target.ID})
}

// claimDelivery records a delivery key and reports false when it was already
// seen. Callers pass `jobID:deliveryID`, so one job cannot shadow another.
// The seen set is pruned to one hour.
// [WebhookServer.claimDelivery] Tác dụng: Xử lý nghiệp vụ claim delivery | Gọi tới: now.Sub.
func (s *WebhookServer) claimDelivery(id string) bool {
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	for seenID, at := range s.seen {
		if now.Sub(at) > time.Hour {
			delete(s.seen, seenID)
		}
	}
	if _, exists := s.seen[id]; exists {
		return false
	}
	s.seen[id] = now
	return true
}

// allow applies a sliding-window rate limit per job. It runs after the token
// check, so an unauthenticated caller can never consume a job's budget.
// [WebhookServer.allow] Tác dụng: Xử lý nghiệp vụ allow | Gọi tới: at.After.
func (s *WebhookServer) allow(jobID string) bool {
	now := time.Now()
	cutoff := now.Add(-webhookRateWindow)
	s.mu.Lock()
	defer s.mu.Unlock()
	recent := s.hits[jobID][:0]
	for _, at := range s.hits[jobID] {
		if at.After(cutoff) {
			recent = append(recent, at)
		}
	}
	if len(recent) >= webhookRateBurst {
		s.hits[jobID] = recent
		return false
	}
	s.hits[jobID] = append(recent, now)
	return true
}

// [bearerToken] Tác dụng: Xử lý nghiệp vụ bearer Token | Tệp: internal/bridge/webhook.go.
func bearerToken(header string) string {
	header = strings.TrimSpace(header)
	if len(header) > 7 && strings.EqualFold(header[:7], "Bearer ") {
		return strings.TrimSpace(header[7:])
	}
	return ""
}
