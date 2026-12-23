// ============================================================================
// TỆP: internal/context/memory_provider.go
// MỤC ĐÍCH: Định nghĩa giao diện MemoryProvider và bản HTTPMemoryProvider lưu/nạp bộ nhớ qua HTTP.
// LIÊN KẾT: MemoryManager.SetProvider dùng; NewHTTPMemoryProvider gọi endpoint từ xa (Load, Save, Prefetch, SyncTurn).
// ============================================================================

package context

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// MemoryProvider is the optional external-memory boundary. The built-in JSON
// files remain the local fallback when a provider is unavailable.
// [MemoryProvider] Giao diện (interface) định nghĩa hợp đồng phương thức cho bộ nhớ dài hạn nhà cung cấp AI (Provider) (internal/context/memory_provider.go).
type MemoryProvider interface {
	Name() string
	Load(workspace string) (ProjectMemory, []string, error)
	Save(workspace string, memory ProjectMemory, preferences []string) error
}

// MemoryPrefetcher is the optional recall lifecycle supported by external
// providers. Providers without it remain compatible with load/save only.
// [MemoryPrefetcher] Giao diện (interface) định nghĩa hợp đồng phương thức cho bộ nhớ dài hạn prefetcher (internal/context/memory_provider.go).
type MemoryPrefetcher interface {
	Prefetch(ctx context.Context, workspace, query, sessionID string) (string, error)
}

// MemoryTurnSyncer receives the redacted user/assistant pair after a successful turn.
// [MemoryTurnSyncer] Giao diện (interface) định nghĩa hợp đồng phương thức cho bộ nhớ dài hạn turn syncer (internal/context/memory_provider.go).
type MemoryTurnSyncer interface {
	SyncTurn(ctx context.Context, workspace, userContent, assistantContent, sessionID string) error
}

// [memoryEnvelope] Cấu trúc dữ liệu (struct) biểu diễn bộ nhớ dài hạn envelope (internal/context/memory_provider.go).
type memoryEnvelope struct {
	Memory      ProjectMemory `json:"memory"`
	Preferences []string      `json:"preferences"`
}

// HTTPMemoryProvider lets a separate process provide memory without coupling
// the IDE to a Go plugin ABI (which is not portable on Windows).
// [HTTPMemoryProvider] Cấu trúc dữ liệu (struct) biểu diễn http bộ nhớ dài hạn nhà cung cấp AI (Provider) (internal/context/memory_provider.go).
type HTTPMemoryProvider struct {
	baseURL string
	client  *http.Client
}

// [NewHTTPMemoryProvider] Tác dụng: Khởi tạo đối tượng mới cho http bộ nhớ dài hạn nhà cung cấp AI (Provider) | Tệp: internal/context/memory_provider.go.
func NewHTTPMemoryProvider(baseURL string) *HTTPMemoryProvider {
	return &HTTPMemoryProvider{
		baseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		client:  &http.Client{Timeout: 8 * time.Second},
	}
}

// [HTTPMemoryProvider.Name] Tác dụng: Xử lý nghiệp vụ name | Tệp: internal/context/memory_provider.go.
func (p *HTTPMemoryProvider) Name() string { return "http:" + p.baseURL }

// [HTTPMemoryProvider.endpoint] Tác dụng: Xử lý nghiệp vụ endpoint | Gọi tới: url.Parse, u.Query, q.Set, q.Encode, u.String.
func (p *HTTPMemoryProvider) endpoint(workspace string) (string, error) {
	u, err := url.Parse(p.baseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("invalid memory provider URL")
	}
	q := u.Query()
	q.Set("workspace", workspace)
	u.Path = strings.TrimRight(u.Path, "/") + "/memory"
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// [HTTPMemoryProvider.prefetchEndpoint] Tác dụng: Xử lý nghiệp vụ prefetch endpoint | Gọi tới: p.endpoint, url.Parse, u.String.
func (p *HTTPMemoryProvider) prefetchEndpoint(workspace string) (string, error) {
	endpoint, err := p.endpoint(workspace)
	if err != nil {
		return "", err
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		return "", err
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/prefetch"
	return u.String(), nil
}

// [HTTPMemoryProvider.Prefetch] Tác dụng: Xử lý nghiệp vụ prefetch | Gọi tới: p.prefetchEndpoint, json.Marshal, redactMemoryEgress, http.NewRequestWithContext, Set, Do, Close, Decode.
func (p *HTTPMemoryProvider) Prefetch(ctx context.Context, workspace, query, sessionID string) (string, error) {
	endpoint, err := p.prefetchEndpoint(workspace)
	if err != nil {
		return "", err
	}
	body, err := json.Marshal(map[string]string{"query": redactMemoryEgress(query), "sessionId": sessionID})
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(string(body)))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := p.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("memory provider prefetch returned HTTP %d", resp.StatusCode)
	}
	var result struct {
		Context string `json:"context"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64*1024)).Decode(&result); err != nil {
		return "", err
	}
	return redactMemoryEgress(result.Context), nil
}

// [HTTPMemoryProvider.SyncTurn] Tác dụng: Xử lý nghiệp vụ sync turn | Gọi tới: p.turnEndpoint, json.Marshal, redactMemoryEgress, http.NewRequestWithContext, Set, Do, Close.
func (p *HTTPMemoryProvider) SyncTurn(ctx context.Context, workspace, userContent, assistantContent, sessionID string) error {
	endpoint, err := p.turnEndpoint(workspace)
	if err != nil {
		return err
	}
	body, err := json.Marshal(map[string]string{
		"userContent":      redactMemoryEgress(userContent),
		"assistantContent": redactMemoryEgress(assistantContent),
		"sessionId":        sessionID,
	})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(string(body)))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := p.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("memory provider turn sync returned HTTP %d", resp.StatusCode)
	}
	return nil
}

// [HTTPMemoryProvider.turnEndpoint] Tác dụng: Xử lý nghiệp vụ turn endpoint | Gọi tới: p.endpoint, url.Parse, u.String.
func (p *HTTPMemoryProvider) turnEndpoint(workspace string) (string, error) {
	endpoint, err := p.endpoint(workspace)
	if err != nil {
		return "", err
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		return "", err
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/turn"
	return u.String(), nil
}

// [HTTPMemoryProvider.Load] Tác dụng: Nạp dữ liệu load | Gọi tới: p.endpoint, http.NewRequest, Do, Close, Decode.
func (p *HTTPMemoryProvider) Load(workspace string) (ProjectMemory, []string, error) {
	var zero ProjectMemory
	endpoint, err := p.endpoint(workspace)
	if err != nil {
		return zero, nil, err
	}
	req, err := http.NewRequest(http.MethodGet, endpoint, nil)
	if err != nil {
		return zero, nil, err
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return zero, nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return zero, nil, fmt.Errorf("memory provider returned HTTP %d", resp.StatusCode)
	}
	var envelope memoryEnvelope
	if err := json.NewDecoder(resp.Body).Decode(&envelope); err != nil {
		return zero, nil, err
	}
	return sanitizedMemory(envelope.Memory), sanitizedStrings(envelope.Preferences), nil
}

// [HTTPMemoryProvider.Save] Tác dụng: Lưu trữ dữ liệu save | Gọi tới: p.endpoint, json.Marshal, http.NewRequest, Set, Do, Close.
func (p *HTTPMemoryProvider) Save(workspace string, memory ProjectMemory, preferences []string) error {
	endpoint, err := p.endpoint(workspace)
	if err != nil {
		return err
	}
	body, err := json.Marshal(memoryEnvelope{Memory: sanitizedMemory(memory), Preferences: sanitizedStrings(preferences)})
	if err != nil {
		return err
	}
	req, err := http.NewRequest(http.MethodPut, endpoint, strings.NewReader(string(body)))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := p.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("memory provider returned HTTP %d", resp.StatusCode)
	}
	return nil
}
