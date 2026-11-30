// ============================================================================
// TỆP: internal/agent/credentials/store.go
// MỤC ĐÍCH: Lưu trữ an toàn danh sách API Key và trạng thái tài khoản xuống tệp
//           JSON trên đĩa.
// ============================================================================

package credentials

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// [AuthStore] Cấu trúc dữ liệu (struct) biểu diễn auth store (internal/agent/credentials/store.go).
type AuthStore struct {
	mu   sync.Mutex
	path string
	pool map[string][]PooledCredential
	rest map[string]json.RawMessage
}

// [OpenAuthStore] Tác dụng: Mở phiên / tài nguyên auth store | Gọi tới: os.ReadFile, errors.Is, json.Unmarshal.
func OpenAuthStore(path string) (*AuthStore, error) {
	s := &AuthStore{
		path: path,
		pool: make(map[string][]PooledCredential),
		rest: make(map[string]json.RawMessage),
	}
	if strings.TrimSpace(path) == "" {
		return s, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return s, nil
		}
		return nil, fmt.Errorf("auth store: read %s: %w", path, err)
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return s, nil
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("auth store: parse %s: %w", path, err)
	}
	if poolRaw, ok := doc["credential_pool"]; ok {
		var pool map[string][]PooledCredential
		if err := json.Unmarshal(poolRaw, &pool); err != nil {
			return nil, fmt.Errorf("auth store: parse credential_pool: %w", err)
		}
		for provider, rows := range pool {
			s.pool[strings.ToLower(provider)] = rows
		}
		delete(doc, "credential_pool")
	}
	s.rest = doc
	return s, nil
}

// [AuthStore.ReadPool] Tác dụng: Đọc dữ liệu nhóm tài khoản xoay vòng (Pool) | Tệp: internal/agent/credentials/store.go.
func (s *AuthStore) ReadPool(provider string) ([]PooledCredential, error) {
	if s == nil {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rows := s.pool[strings.ToLower(strings.TrimSpace(provider))]
	out := make([]PooledCredential, len(rows))
	copy(out, rows)
	return out, nil
}

// [AuthStore.WritePool] Tác dụng: Ghi dữ liệu nhóm tài khoản xoay vòng (Pool) | Gọi tới: s.flushLocked.
func (s *AuthStore) WritePool(provider string, rows []PooledCredential) error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	key := strings.ToLower(strings.TrimSpace(provider))
	stored := make([]PooledCredential, len(rows))
	copy(stored, rows)
	s.pool[key] = stored
	return s.flushLocked()
}

// [AuthStore.WriteProviderState] Tác dụng: Ghi dữ liệu nhà cung cấp AI (Provider) state | Gọi tới: json.Unmarshal, json.Marshal, s.flushLocked.
func (s *AuthStore) WriteProviderState(provider string, state any) error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var providers map[string]json.RawMessage
	if raw, ok := s.rest["providers"]; ok {
		_ = json.Unmarshal(raw, &providers)
	}
	if providers == nil {
		providers = make(map[string]json.RawMessage)
	}
	encoded, err := json.Marshal(state)
	if err != nil {
		return fmt.Errorf("auth store: encode provider state: %w", err)
	}
	providers[strings.ToLower(strings.TrimSpace(provider))] = encoded
	providersRaw, err := json.Marshal(providers)
	if err != nil {
		return fmt.Errorf("auth store: encode providers: %w", err)
	}
	s.rest["providers"] = providersRaw
	return s.flushLocked()
}

// [AuthStore.flushLocked] Tác dụng: Xử lý nghiệp vụ flush locked | Gọi tới: json.Marshal, json.MarshalIndent, writeFileAtomic.
func (s *AuthStore) flushLocked() error {
	doc := make(map[string]json.RawMessage, len(s.rest)+1)
	for k, v := range s.rest {
		doc[k] = v
	}
	poolRaw, err := json.Marshal(s.pool)
	if err != nil {
		return fmt.Errorf("auth store: encode credential_pool: %w", err)
	}
	doc["credential_pool"] = poolRaw
	encoded, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return fmt.Errorf("auth store: encode document: %w", err)
	}
	if strings.TrimSpace(s.path) == "" {
		return nil
	}
	return writeFileAtomic(s.path, encoded, 0o600)
}

// [writeFileAtomic] Tác dụng: Ghi dữ liệu tệp tin atomic | Gọi tới: filepath.Dir, os.MkdirAll, os.CreateTemp, tmp.Name, os.Remove, tmp.Write, tmp.Close, tmp.Sync, os.Chmod, errors.Is, os.Rename.
func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("auth store: create dir: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".auth-*.tmp")
	if err != nil {
		return fmt.Errorf("auth store: temp file: %w", err)
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("auth store: write: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("auth store: sync: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("auth store: close: %w", err)
	}
	if err := os.Chmod(tmpName, perm); err != nil && !errors.Is(err, os.ErrPermission) {
		return fmt.Errorf("auth store: chmod: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("auth store: rename: %w", err)
	}
	return nil
}

