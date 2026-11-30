// ============================================================================
// TỆP: internal/agent/effort/effort.go
// MỤC ĐÍCH: Quản lý cấu hình mức độ suy luận (Reasoning Effort) do người dùng
//           chỉ định mà không gán cứng bảng tên model hay ngân sách mặc định.
// ============================================================================

package effort

import (
	"encoding/json"
	"os"
	"strings"
	"sync"
)

// [ReasoningSettings] Cấu trúc dữ liệu (struct) biểu diễn cấu hình mức độ suy luận.
type ReasoningSettings struct {
	Global    string            `json:"global,omitempty"`
	Overrides map[string]string `json:"overrides,omitempty"`
}

var (
	reasoningSettingsMu sync.RWMutex
	reasoningSettings   ReasoningSettings
)

func normalizeEffort(level string) string {
	return strings.ToLower(strings.TrimSpace(level))
}

func bareModelSlug(model string) string {
	bare := strings.ToLower(strings.TrimSpace(model))
	if i := strings.LastIndex(bare, "/"); i >= 0 {
		bare = bare[i+1:]
	}
	return bare
}

// [SetReasoningSettings] Thiết lập cấu hình reasoning effort hiện hành.
func SetReasoningSettings(settings ReasoningSettings) {
	reasoningSettingsMu.Lock()
	reasoningSettings = ReasoningSettings{
		Global:    normalizeEffort(settings.Global),
		Overrides: make(map[string]string, len(settings.Overrides)),
	}
	for key, value := range settings.Overrides {
		reasoningSettings.Overrides[key] = normalizeEffort(value)
	}
	reasoningSettingsMu.Unlock()
}

// [CurrentReasoningSettings] Trả về bản sao cấu hình reasoning effort hiện hành.
func CurrentReasoningSettings() ReasoningSettings {
	reasoningSettingsMu.RLock()
	defer reasoningSettingsMu.RUnlock()
	copied := ReasoningSettings{Global: reasoningSettings.Global}
	if len(reasoningSettings.Overrides) > 0 {
		copied.Overrides = make(map[string]string, len(reasoningSettings.Overrides))
		for k, v := range reasoningSettings.Overrides {
			copied.Overrides[k] = v
		}
	}
	return copied
}

// [LoadReasoningSettingsFromEnv] Nạp cấu hình reasoning effort từ biến môi trường.
func LoadReasoningSettingsFromEnv() ReasoningSettings {
	settings := ReasoningSettings{Global: normalizeEffort(os.Getenv("TTGIDE_REASONING_EFFORT"))}
	if raw := strings.TrimSpace(os.Getenv("TTGIDE_REASONING_EFFORT_OVERRIDES")); raw != "" {
		var overrides map[string]string
		if json.Unmarshal([]byte(raw), &overrides) == nil && len(overrides) > 0 {
			settings.Overrides = overrides
		}
	}
	return settings
}

// [ResolveReasoningEffort] Phân giải mức reasoning effort cho một model cụ thể từ cấu hình.
func ResolveReasoningEffort(model string, global string, overrides map[string]string) string {
	if len(overrides) > 0 {
		if v, ok := overrides[bareModelSlug(model)]; ok && normalizeEffort(v) != "" {
			return normalizeEffort(v)
		}
		if v, ok := overrides[strings.ToLower(strings.TrimSpace(model))]; ok && normalizeEffort(v) != "" {
			return normalizeEffort(v)
		}
	}
	return normalizeEffort(global)
}

// [ResolveConfiguredEffort] Lấy mức reasoning effort đã cấu hình cho model.
func ResolveConfiguredEffort(model string) string {
	settings := CurrentReasoningSettings()
	return ResolveReasoningEffort(model, settings.Global, settings.Overrides)
}

// [ApplyOpenAIReasoning] Gắn trực tiếp reasoning_effort theo cấu hình người dùng (nếu có).
func ApplyOpenAIReasoning(reqBody map[string]any, _ string, level string) {
	if reqBody == nil {
		return
	}
	normalized := normalizeEffort(level)
	if normalized == "" {
		delete(reqBody, "reasoning_effort")
		return
	}
	reqBody["reasoning_effort"] = normalized
}

// [ApplyAnthropicThinking] Gắn cấu hình thinking cho Anthropic API khi người dùng cấu hình rõ ràng.
func ApplyAnthropicThinking(reqBody map[string]any, _ string, level string, _ int) {
	if reqBody == nil {
		return
	}
	normalized := normalizeEffort(level)
	if normalized == "" {
		return
	}
	delete(reqBody, "output_config")
	if normalized == "none" {
		reqBody["thinking"] = map[string]any{"type": "disabled"}
		return
	}
	reqBody["thinking"] = map[string]any{"type": "adaptive", "display": "summarized"}
	reqBody["output_config"] = map[string]any{"effort": normalized}
	delete(reqBody, "temperature")
}

// [ApplyGeminiThinking] Gắn cấu hình thinkingConfig cho Gemini API khi người dùng cấu hình rõ ràng.
func ApplyGeminiThinking(reqBody map[string]any, _ string, level string) {
	if reqBody == nil {
		return
	}
	genConfig, _ := reqBody["generationConfig"].(map[string]any)
	if genConfig == nil {
		genConfig = map[string]any{}
	}
	normalized := normalizeEffort(level)
	if normalized == "" {
		delete(genConfig, "thinkingConfig")
		if len(genConfig) > 0 {
			reqBody["generationConfig"] = genConfig
		}
		return
	}
	if normalized == "none" {
		genConfig["thinkingConfig"] = map[string]any{"includeThoughts": false}
		reqBody["generationConfig"] = genConfig
		return
	}
	genConfig["thinkingConfig"] = map[string]any{
		"thinkingLevel":   normalized,
		"includeThoughts": true,
	}
	reqBody["generationConfig"] = genConfig
}
