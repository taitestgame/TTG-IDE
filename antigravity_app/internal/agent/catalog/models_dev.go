// ============================================================================
// TỆP: internal/agent/catalog/models_dev.go
// MỤC ĐÍCH: Tra cứu danh mục thông số mô hình AI (context window, max output,
//           hỗ trợ vision) và lưu bộ nhớ đệm cục bộ.
// ============================================================================

package catalog

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const modelCatalogURL = "https://models.dev/api.json"

type ModelIdentity struct {
	ID           string
	Model        string
	ProviderID   string
	ProviderName string
	BaseURL      string
}

type modelCatalogProvider struct {
	Models map[string]modelCatalogEntry `json:"models"`
}

type modelCatalogEntry struct {
	Attachment *bool `json:"attachment"`
	Modalities struct {
		Input []string `json:"input"`
	} `json:"modalities"`
}

type modelCatalogCache struct {
	ETag      string                          `json:"etag,omitempty"`
	FetchedAt time.Time                       `json:"fetchedAt"`
	Providers map[string]modelCatalogProvider `json:"providers"`
}

var modelCatalogState struct {
	sync.Once
	sync.RWMutex
	cache       modelCatalogCache
	lastAttempt time.Time
	refreshing  bool
}

// LookupVision: Tra cứu khả năng xử lý hình ảnh (Vision) của mô hình từ cache models.dev.
// Tác dụng: Trả về (hỗ trợ ảnh hay không, và đã tìm thấy thông số trong catalog hay chưa).
func LookupVision(model ModelIdentity) (bool, bool) {
	loadModelCatalogCache()
	refreshModelCatalogIfNeeded()
	return cachedModelCatalogVision(model)
}

// LoadCache: Tải dữ liệu danh mục mô hình models.dev đã lưu trong ổ đĩa vào RAM một lần duy nhất.
// Tác dụng: Giúp IDE khởi động nhanh và không phải đọc ổ đĩa lặp lại nhiều lần.
func LoadCache() {
	loadModelCatalogCache()
}

// RefreshIfNeeded: Làm mới danh mục mô hình models.dev nếu cache đã cũ hơn 4 giờ.
// Tác dụng: Tự động chạy nền tải cập nhật model mới mà không làm đơ giao diện IDE.
func RefreshIfNeeded() {
	refreshModelCatalogIfNeeded()
}

// CachedVision: Tra cứu nhanh khả năng Vision của mô hình trực tiếp từ bộ nhớ RAM.
// Tác dụng: Không kích hoạt refresh mạng, dùng cho các kiểm tra điều kiện tức thì.
func CachedVision(model ModelIdentity) (bool, bool) {
	return cachedModelCatalogVision(model)
}

// cachedModelCatalogVision: Đọc cache nội bộ và đối chiếu Model ID / Provider để xác định hỗ trợ Vision.
// Tác dụng: Dò qua danh sách providers tiềm năng và trích xuất trường modalities.input hoặc attachment.
func cachedModelCatalogVision(model ModelIdentity) (bool, bool) {
	modelID := strings.ToLower(strings.TrimSpace(model.Model))
	if modelID == "" {
		modelID = strings.ToLower(strings.TrimSpace(model.ID))
	}
	providers := modelCatalogProviderCandidates(model)
	modelCatalogState.RLock()
	defer modelCatalogState.RUnlock()
	for _, provider := range providers {
		cat, ok := modelCatalogState.cache.Providers[provider]
		if !ok {
			continue
		}
		if entry, found := findModelCatalogEntry(cat.Models, modelID); found {
			if entry.Modalities.Input != nil {
				return modalitySupportsImage(entry.Modalities.Input), true
			}
			if entry.Attachment != nil {
				return *entry.Attachment, true
			}
		}
	}
	return false, false
}

// modalitySupportsImage: Kiểm tra mảng modalities đầu vào của model có chứa "image" hay không.
// Tác dụng: Trả về true nếu danh sách input modalities cho phép gửi ảnh.
func modalitySupportsImage(modalities []string) bool {
	for _, modality := range modalities {
		modality = strings.ToLower(strings.TrimSpace(modality))
		if modality == "image" || strings.HasPrefix(modality, "image/") {
			return true
		}
	}
	return false
}

// findModelCatalogEntry: Tìm kiếm thông tin cấu hình của model trong bảng tra cứu của provider.
// Tác dụng: Tìm khớp chính xác trước, nếu không thấy sẽ tìm không phân biệt chữ hoa thường (case-insensitive).
func findModelCatalogEntry(models map[string]modelCatalogEntry, model string) (modelCatalogEntry, bool) {
	if entry, ok := models[model]; ok {
		return entry, true
	}
	for id, entry := range models {
		if strings.EqualFold(id, model) {
			return entry, true
		}
	}
	return modelCatalogEntry{}, false
}

// modelCatalogProviderCandidates: Rút trích và chuẩn hóa danh sách mã định danh Provider từ ModelIdentity.
// Tác dụng: Phân giải alias (như z-ai -> zai, google-ai-studio -> google) và parse host từ BaseURL (openrouter, anthropic, openai...).
func modelCatalogProviderCandidates(model ModelIdentity) []string {
	var candidates []string
	add := func(value string) {
		value = strings.ToLower(strings.TrimSpace(value))
		if value == "" {
			return
		}
		value = strings.TrimPrefix(value, "models.dev:")
		if alias := map[string]string{
			"z-ai": "zai", "zhipu": "zai", "google-ai-studio": "google",
			"openai-api": "openai", "openai-codex": "openai",
		}[value]; alias != "" {
			value = alias
		}
		for _, known := range candidates {
			if known == value {
				return
			}
		}
		candidates = append(candidates, value)
	}
	add(model.ProviderID)
	add(model.ProviderName)
	if parsed, err := url.Parse(strings.TrimSpace(model.BaseURL)); err == nil {
		host := strings.ToLower(parsed.Hostname())
		switch {
		case strings.Contains(host, "openrouter.ai"):
			add("openrouter")
		case strings.Contains(host, "anthropic.com"):
			add("anthropic")
		case strings.Contains(host, "openai.com"):
			add("openai")
		case strings.Contains(host, "deepseek.com"):
			add("deepseek")
		case strings.Contains(host, "z.ai"), strings.Contains(host, "zhipu"):
			add("zai")
		case strings.Contains(host, "googleapis.com"):
			add("google")
		}
	}
	return candidates
}

// loadModelCatalogCache: Đọc tệp models-dev.json từ ổ cứng và nạp vào bộ nhớ RAM.
// Tác dụng: Khởi tạo dữ liệu cache ban đầu một cách an toàn bằng sync.Once.
func loadModelCatalogCache() {
	modelCatalogState.Do(func() {
		path, err := modelCatalogCachePath()
		if err != nil {
			return
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return
		}
		var cache modelCatalogCache
		if json.Unmarshal(data, &cache) == nil && cache.Providers != nil {
			modelCatalogState.Lock()
			modelCatalogState.cache = cache
			modelCatalogState.Unlock()
		}
	})
}

// refreshModelCatalogIfNeeded: Kiểm tra xem cache catalog đã hết hạn (4 tiếng) hay chưa để cập nhật từ API.
// Tác dụng: Ngăn chặn gửi quá nhiều request liên tục (cooldown 5 phút giữa các lần thất bại) và tải ngầm không chặn luồng chính.
func refreshModelCatalogIfNeeded() {
	modelCatalogState.Lock()
	now := time.Now()
	if modelCatalogState.refreshing || (!modelCatalogState.cache.FetchedAt.IsZero() && now.Sub(modelCatalogState.cache.FetchedAt) < 4*time.Hour) ||
		(!modelCatalogState.lastAttempt.IsZero() && now.Sub(modelCatalogState.lastAttempt) < 5*time.Minute) {
		modelCatalogState.Unlock()
		return
	}
	modelCatalogState.refreshing = true
	modelCatalogState.lastAttempt = now
	etag := modelCatalogState.cache.ETag
	hasCache := len(modelCatalogState.cache.Providers) > 0
	modelCatalogState.Unlock()
	if hasCache {
		go refreshModelCatalog(etag)
		return
	}
	refreshModelCatalog(etag)
}

// refreshModelCatalog: Gửi HTTP GET lên models.dev/api.json có hỗ trợ ETag để kiểm tra phiên bản mới.
// Tác dụng: Nếu máy chủ trả về 304 Not Modified thì chỉ cập nhật thời gian; nếu có dữ liệu mới thì giải mã và lưu cache xuống ổ đĩa.
func refreshModelCatalog(etag string) {
	defer func() {
		modelCatalogState.Lock()
		modelCatalogState.refreshing = false
		modelCatalogState.Unlock()
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, modelCatalogURL, nil)
	if err != nil {
		return
	}
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	response, err := (&http.Client{Timeout: 8 * time.Second}).Do(req)
	if err != nil {
		return
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusNotModified {
		modelCatalogState.Lock()
		modelCatalogState.cache.FetchedAt = time.Now()
		cache := modelCatalogState.cache
		modelCatalogState.Unlock()
		persistModelCatalogCache(cache)
		return
	}
	if response.StatusCode != http.StatusOK {
		return
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, 12<<20))
	if err != nil || len(data) == 0 || len(data) >= 12<<20 {
		return
	}
	providers, err := parseModelCatalog(data)
	if err != nil {
		return
	}
	cache := modelCatalogCache{ETag: response.Header.Get("ETag"), FetchedAt: time.Now(), Providers: providers}
	modelCatalogState.Lock()
	modelCatalogState.cache = cache
	modelCatalogState.Unlock()
	persistModelCatalogCache(cache)
}

// modelCatalogCachePath: Xác định đường dẫn file cache models-dev.json trong thư mục cấu hình hệ điều hành.
// Tác dụng: Tạo đường dẫn chuẩn: %AppData%/TTGIDE/models-dev.json trên Windows hoặc ~/.config trên Linux/macOS.
func modelCatalogCachePath() (string, error) {
	root, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(root, "TTGIDE", "models-dev.json"), nil
}

// persistModelCatalogCache: Ghi cache danh mục model ra tệp tạm rồi đổi tên (atomic write).
// Tác dụng: Đảm bảo dữ liệu cache không bị hỏng nếu ứng dụng bị đóng đột ngột khi đang ghi file.
func persistModelCatalogCache(cache modelCatalogCache) {
	path, err := modelCatalogCachePath()
	if err != nil {
		return
	}
	data, err := json.Marshal(cache)
	if err != nil || os.MkdirAll(filepath.Dir(path), 0700) != nil {
		return
	}
	file, err := os.CreateTemp(filepath.Dir(path), "models-dev-*.tmp")
	if err != nil {
		return
	}
	name := file.Name()
	if _, err = file.Write(data); err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		_ = os.Remove(path)
		err = os.Rename(name, path)
	}
	if err != nil {
		_ = os.Remove(name)
	}
}

// parseModelCatalog: Phân tích JSON thô nhận từ models.dev thành map chứa danh sách các providers và models.
// Tác dụng: Kiểm tra kích thước an toàn (< 12MB) và giải mã đối tượng cấu hình model.
func parseModelCatalog(data []byte) (map[string]modelCatalogProvider, error) {
	var providers map[string]modelCatalogProvider
	if len(data) == 0 || len(data) > 12<<20 {
		return nil, fmt.Errorf("invalid models.dev catalog size")
	}
	if err := json.Unmarshal(data, &providers); err != nil {
		return nil, err
	}
	if len(providers) == 0 {
		return nil, fmt.Errorf("models.dev catalog is empty")
	}
	return providers, nil
}
