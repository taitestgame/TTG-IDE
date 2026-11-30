// ============================================================================
// TỆP: internal/modelrouter/router.go
// MỤC ĐÍCH: Định tuyến cấu hình model AI theo phân khúc (ModelTier).
// ============================================================================

package modelrouter

import (
	"fmt"
)

// ModelTier định nghĩa phân khúc/vai trò của từng nhóm AI Model
type ModelTier string

const (
	TierFast      ModelTier = "fast"      // Model tốc độ cao: Dùng để phân tích nhanh, tóm tắt, chọn tool
	TierCoding    ModelTier = "coding"    // Model chuyên lập trình: Dùng để sinh code, refactor code
	TierReasoning ModelTier = "reasoning" // Model suy luận sâu: Dùng để thiết kế kiến trúc, lập kế hoạch phức tạp
)

// ModelConfig chứa thông tin kết nối API cho từng phân khúc model
type ModelConfig struct {
	Provider string `json:"provider"` // Nhà cung cấp: "openai", "anthropic", "gemini", "ollama"
	Model    string `json:"model"`    // Tên model: ví dụ "gpt-4o", "claude-3-7-sonnet", "deepseek-coder"
	BaseURL  string `json:"baseUrl"`
	APIKey   string `json:"apiKey"`
}

// Router chịu trách nhiệm ánh xạ phân khúc (ModelTier) sang cấu hình ModelConfig.
// Thực thi inference thật do Provider Registry trong internal/agent đảm nhiệm.
type Router struct {
	FastModel      ModelConfig
	CodingModel    ModelConfig
	ReasoningModel ModelConfig
}

// NewRouter khởi tạo Model Router với các giá trị mặc định
func NewRouter() *Router {
	return &Router{
		FastModel: ModelConfig{
			Provider: "openai",
			Model:    "gpt-4o-mini",
		},
		CodingModel: ModelConfig{
			Provider: "openai",
			Model:    "gpt-4o",
		},
		ReasoningModel: ModelConfig{
			Provider: "openai",
			Model:    "o1",
		},
	}
}

// GetConfigForTier lấy cấu hình tương ứng với phân khúc yêu cầu
func (r *Router) GetConfigForTier(tier ModelTier) (ModelConfig, error) {
	switch tier {
	case TierFast:
		return r.FastModel, nil
	case TierCoding:
		return r.CodingModel, nil
	case TierReasoning:
		return r.ReasoningModel, nil
	default:
		return r.CodingModel, fmt.Errorf("unknown model tier %q; defaulting to coding tier", tier)
	}
}
