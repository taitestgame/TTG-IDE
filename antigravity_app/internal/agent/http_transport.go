// ============================================================================
// TỆP: internal/agent/http_transport.go
// MỤC ĐÍCH: Quản lý kết nối HTTP Pool, bảo vệ chính sách LocalOnly/Redirect
//           và tự động kiểm tra/bỏ qua Proxy cục bộ khi Proxy không hoạt động.
// ============================================================================

package agent

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"ttgide/internal/bridge"
	"ttgide/internal/logger"
)

var (
	transportPoolMu sync.RWMutex
	transportCache  = make(map[string]*http.Transport)

	proxyProbeMu    sync.RWMutex
	proxyProbeCache = make(map[string]proxyProbeResult)
	proxyProbeTTL   = 30 * time.Second
)

// [proxyProbeResult] Cấu trúc dữ liệu (struct) biểu diễn proxy probe result (internal/agent/http_transport.go).
type proxyProbeResult struct {
	alive   bool
	checked time.Time
}

type blockedModelTransport struct {
	err error
}

func (t blockedModelTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, t.err
}

type perHopLocalOnlyTransport struct {
	cfg  AgentRuntimeConfig
	base http.RoundTripper
}

func (t perHopLocalOnlyTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	target := ""
	if r != nil && r.URL != nil {
		target = r.URL.String()
	}
	if err := validateLocalOnlyEndpoint(t.cfg, target); err != nil {
		return nil, err
	}
	return t.base.RoundTrip(r)
}

// defaultPooledTransport returns an optimized http.Transport with explicit
// connection pooling parameters (MaxIdleConns, MaxIdleConnsPerHost, IdleConnTimeout).
// [defaultPooledTransport] Tác dụng: Xử lý nghiệp vụ default pooled transport | Gọi tới: http.ProxyURL.
func defaultPooledTransport(proxyURL *url.URL) *http.Transport {
	t := &http.Transport{
		DialContext: (&net.Dialer{
			Timeout:   30 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          100,
		MaxIdleConnsPerHost:   20,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}
	if proxyURL != nil {
		t.Proxy = http.ProxyURL(proxyURL)
	}
	return t
}

func localOnlyPooledTransport() *http.Transport {
	return &http.Transport{
		DialContext:           loopbackOnlyDialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          64,
		MaxIdleConnsPerHost:   16,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}
}

// [getOrCreateTransport] Tác dụng: Lấy thông tin / trạng thái của or create transport | Gọi tới: defaultPooledTransport.
func getOrCreateTransport(cacheKey string, proxyURL *url.URL) *http.Transport {
	transportPoolMu.RLock()
	t, exists := transportCache[cacheKey]
	transportPoolMu.RUnlock()
	if exists {
		return t
	}

	transportPoolMu.Lock()
	defer transportPoolMu.Unlock()
	if t, exists = transportCache[cacheKey]; exists {
		return t
	}
	if cacheKey == "local_only" {
		t = localOnlyPooledTransport()
	} else {
		t = defaultPooledTransport(proxyURL)
	}
	transportCache[cacheKey] = t
	return t
}

// isProxyAlive checks if the target proxy is reachable, caching the probe
// result for 30 seconds to avoid a 200ms TCP dial penalty on every model request.
// [isProxyAlive] Tác dụng: Kiểm tra điều kiện proxy alive | Gọi tới: now.Sub, net.DialTimeout, conn.Close, logger.Log.
func isProxyAlive(targetProxy, hostPort string) bool {
	now := time.Now()
	proxyProbeMu.RLock()
	cached, ok := proxyProbeCache[targetProxy]
	proxyProbeMu.RUnlock()
	if ok && now.Sub(cached.checked) < proxyProbeTTL {
		return cached.alive
	}

	conn, dialErr := net.DialTimeout("tcp", hostPort, 200*time.Millisecond)
	alive := dialErr == nil
	if alive {
		_ = conn.Close()
	}

	proxyProbeMu.Lock()
	proxyProbeCache[targetProxy] = proxyProbeResult{alive: alive, checked: now}
	proxyProbeMu.Unlock()

	if !alive {
		logger.Log("DEBUG", "AI-Proxy", "Proxy "+targetProxy+" không phản hồi, kết nối trực tiếp")
	} else {
		logger.Log("DEBUG", "AI-Proxy", "Đã kết nối qua proxy: "+targetProxy)
	}
	return alive
}

func validateLocalOnlyEndpoint(cfg AgentRuntimeConfig, endpoint string) error {
	if !cfg.LocalOnly {
		return nil
	}
	target := strings.TrimSpace(endpoint)
	if target == "" {
		target = strings.TrimSpace(cfg.BaseURL)
	}
	if !endpointIsLoopback(target) {
		return fmt.Errorf("LOCAL_ONLY_BLOCKED: non-local model endpoint %q is forbidden", target)
	}
	return nil
}

// modelHTTPTransport returns the pooled transport for outbound model requests.
//
// A request to loopback never goes through the proxy: the proxy is a local
// helper for reaching remote providers, and routing a 127.0.0.1 target through
// it either loops back on itself or fails opaquely.
// [modelHTTPTransport] Tác dụng: Xử lý nghiệp vụ Model AI http transport | Gọi tới: endpointIsLoopback, getOrCreateTransport, url.Parse, isProxyAlive.
func modelHTTPTransport(cfg AgentRuntimeConfig, endpoint string) http.RoundTripper {
	if err := validateLocalOnlyEndpoint(cfg, endpoint); err != nil {
		return blockedModelTransport{err: err}
	}
	wire := wireDispatchTrackingTransport{
		base: modelDeadlineTransport{
			base:   bridge.WithLocalAuthentication(modelPooledHTTPTransport(cfg, endpoint)),
			policy: cfg.Timeouts,
		},
	}
	return perHopLocalOnlyTransport{cfg: cfg, base: wire}
}

func modelPooledHTTPTransport(cfg AgentRuntimeConfig, endpoint string) http.RoundTripper {
	if cfg.LocalOnly {
		return getOrCreateTransport("local_only", nil)
	}
	if endpointIsLoopback(endpoint) {
		return getOrCreateTransport("direct", nil)
	}
	targetProxy := strings.TrimSpace(cfg.ProxyURL)
	if targetProxy == "" {
		targetProxy = "http://127.0.0.1:2080"
	}
	proxyURL, err := url.Parse(targetProxy)
	if err != nil || proxyURL.Host == "" {
		return getOrCreateTransport("direct", nil)
	}
	hostPort := proxyURL.Host
	if !strings.Contains(hostPort, ":") {
		hostPort += ":80"
	}

	if !isProxyAlive(targetProxy, hostPort) {
		return getOrCreateTransport("direct", nil)
	}

	return getOrCreateTransport("proxy:"+targetProxy, proxyURL)
}

func normalizedOriginAuthority(u *url.URL) (scheme, hostPort string, ok bool) {
	if u == nil {
		return "", "", false
	}
	scheme = strings.ToLower(strings.TrimSpace(u.Scheme))
	if scheme != "http" && scheme != "https" {
		return "", "", false
	}
	host := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(u.Hostname())), ".")
	if host == "" {
		return "", "", false
	}
	port := u.Port()
	if port == "" {
		if scheme == "https" {
			port = "443"
		} else {
			port = "80"
		}
	}
	return scheme, net.JoinHostPort(host, port), true
}

func sameModelRedirectOrigin(a, b *url.URL) bool {
	sa, ha, oka := normalizedOriginAuthority(a)
	sb, hb, okb := normalizedOriginAuthority(b)
	return oka && okb && sa == sb && ha == hb
}

func isAuthorizedModelRedirectHost(target *url.URL, allowedHosts []string) bool {
	if target == nil || len(allowedHosts) == 0 {
		return false
	}
	_, targetHostPort, ok := normalizedOriginAuthority(target)
	if !ok {
		return false
	}
	targetHostOnly := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(target.Hostname())), ".")
	for _, raw := range allowedHosts {
		entry := strings.ToLower(strings.TrimSpace(raw))
		if entry == "" || strings.Contains(entry, "*") {
			continue
		}
		if strings.Contains(entry, "://") {
			if parsed, err := url.Parse(entry); err == nil {
				if sameModelRedirectOrigin(parsed, target) {
					return true
				}
			}
			continue
		}
		if h, p, splitErr := net.SplitHostPort(entry); splitErr == nil {
			clean := net.JoinHostPort(strings.TrimSuffix(h, "."), p)
			if clean == targetHostPort {
				return true
			}
			continue
		}
		if strings.TrimSuffix(entry, ".") == targetHostOnly {
			return true
		}
	}
	return false
}

// modelCheckRedirect enforces strict redirect safety and per-hop admission across all AI model HTTP adapters:
// 1. Caps redirect chains to 3 hops.
// 2. Rejects invalid redirect targets and blocks any HTTPS -> HTTP scheme downgrade.
// 3. Blocks any redirect away from loopback when cfg.LocalOnly is enabled.
// 4. Rejects ALL inference redirects by default (both cross-origin and same-origin) unless the destination
//    host is explicitly authorized in cfg.AllowedRedirectHosts; cross-origin redirects always strip credentials.
// 5. When a redirect is explicitly authorized, enforces physical per-hop rate-limiter/quota admission before Hop N+1.
func modelCheckRedirect(cfg AgentRuntimeConfig) func(req *http.Request, via []*http.Request) error {
	return func(req *http.Request, via []*http.Request) error {
		st := modelAttemptDispatchStateFromContext(req.Context())
		if st != nil {
			st.redirectCount.Add(1)
		}
		if len(via) > 3 {
			return fmt.Errorf("MODEL_REDIRECT_LIMIT_EXCEEDED: stopped after %d redirects", len(via)-1)
		}
		if req == nil || req.URL == nil || (!strings.EqualFold(req.URL.Scheme, "http") && !strings.EqualFold(req.URL.Scheme, "https")) || strings.TrimSpace(req.URL.Host) == "" {
			return fmt.Errorf("MODEL_REDIRECT_INVALID_TARGET: invalid redirect destination")
		}
		for _, prev := range via {
			if prev != nil && prev.URL != nil && strings.EqualFold(prev.URL.Scheme, "https") && !strings.EqualFold(req.URL.Scheme, "https") {
				return fmt.Errorf("MODEL_REDIRECT_SCHEME_DOWNGRADE_BLOCKED: redirect from https to %q is forbidden", req.URL.Scheme)
			}
		}
		if cfg.LocalOnly && !endpointIsLoopback(req.URL.String()) {
			return fmt.Errorf("LOCAL_ONLY_BLOCKED: redirect to non-local host %q is forbidden", req.URL.Host)
		}
		crossOrigin := len(via) > 0 && !sameModelRedirectOrigin(via[0].URL, req.URL)
		originHost := ""
		if len(via) > 0 && via[0] != nil && via[0].URL != nil {
			originHost = via[0].URL.Host
		}
		if !isAuthorizedModelRedirectHost(req.URL, cfg.AllowedRedirectHosts) {
			if crossOrigin {
				return fmt.Errorf("MODEL_CROSS_ORIGIN_REDIRECT_BLOCKED: cross-origin inference redirect from %q to %q is forbidden", originHost, req.URL.Host)
			}
			return fmt.Errorf("MODEL_INFERENCE_REDIRECT_BLOCKED: inference redirect from %q to %q is disabled by default; configure exact endpoint or AllowedRedirectHosts", originHost, req.URL.String())
		}
		if crossOrigin {
			// Explicitly authorized secondary redirect host: never forward origin credentials.
			req.Header.Del("Authorization")
			req.Header.Del("x-api-key")
			req.Header.Del("x-goog-api-key")
			req.Header.Del("api-key")
		}
		// Every authorized physical HTTP redirect hop must acquire its own rate-limiter/quota admission.
		if st != nil && st.hopAdmit != nil {
			if err := st.hopAdmit(req.Context(), req, via); err != nil {
				return err
			}
		}
		return nil
	}
}

// newModelHTTPClient builds a consistently guarded http.Client for all model inference adapters
// (OpenAI Chat, OpenAI Responses, Anthropic Messages, Gemini Native, and Model Probes), preserving
// ModelRequestGuard (including researchGuard), timeout watchdogs, LocalOnly enforcement, and strict redirect blocking.
func newModelHTTPClient(ctx context.Context, cfg AgentRuntimeConfig, endpoint string, timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout:       timeout,
		Transport:     guardModelTransport(ctx, modelHTTPTransport(cfg, endpoint)),
		CheckRedirect: modelCheckRedirect(cfg),
	}
}

func loopbackOnlyDialContext(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, fmt.Errorf("LOCAL_ONLY_BLOCKED: invalid dial address %q", address)
	}
	if ip := net.ParseIP(host); ip != nil {
		if !ip.IsLoopback() {
			return nil, fmt.Errorf("LOCAL_ONLY_BLOCKED: non-loopback IP %s is forbidden", ip)
		}
		return (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
	}
	cleanHost := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if cleanHost != "localhost" {
		return nil, fmt.Errorf("LOCAL_ONLY_BLOCKED: non-local host %q is forbidden", host)
	}
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, cleanHost)
	if err != nil || len(addrs) == 0 {
		return nil, fmt.Errorf("LOCAL_ONLY_BLOCKED: localhost resolution failed")
	}
	for _, addr := range addrs {
		if !addr.IP.IsLoopback() {
			return nil, fmt.Errorf("LOCAL_ONLY_BLOCKED: localhost resolved to non-loopback IP %s", addr.IP)
		}
	}
	return (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext(ctx, network, net.JoinHostPort(addrs[0].IP.String(), port))
}

// endpointIsLoopback reports whether a URL targets this machine.
// [endpointIsLoopback] Tác dụng: Xử lý nghiệp vụ endpoint is loopback | Gọi tới: url.Parse, u.Hostname, net.ParseIP, ip.IsLoopback.
func endpointIsLoopback(endpoint string) bool {
	u, err := url.Parse(strings.TrimSpace(endpoint))
	if err != nil {
		return false
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	switch host {
	case "localhost", "127.0.0.1", "::1", "0.0.0.0":
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
