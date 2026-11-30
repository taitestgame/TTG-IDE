// ============================================================================
// TỆP: internal/agent/vision.go
// MỤC ĐÍCH: Xử lý thị giác máy tính và đa phương thức (Vision & Multimodal),
//           chuyển đổi ảnh chụp màn hình/tệp ảnh sang định dạng phù hợp với
//           từng mô hình hoặc qua mô hình thị giác phụ trợ.
// ============================================================================

package agent

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
	"ttgide/internal/agent/media"
)

// =============================================================================
// VISION & MULTIMODAL SUBSYSTEM (TTG OmniCore Transparent Standard)
// =============================================================================

const imagePromptMarker = "[IMAGE_BASE64:"
const browserScreenshotResultPrefix = "Screenshot saved to "
const maxMCPVisionImageBytes = 8 << 20
const maxVisionAuxImageBytes = 16 << 20

const visionAuxDescriptionPrompt = "Describe everything visible in this image in thorough detail. " +
	"Include any text, code, UI, data, objects, people, layout, colors, " +
	"and any other notable visual information."

var dataURLSuffixes = map[string]string{
	"image/png": ".png", "image/gif": ".gif", "image/webp": ".webp",
	"image/jpeg": ".jpg", "image/jpg": ".jpg",
}

// -----------------------------------------------------------------------------
// Vision Prompt & Content Helpers
// -----------------------------------------------------------------------------

// [browserScreenshotVisionContent] Tác dụng: Xử lý nghiệp vụ trình duyệt tự động screenshot năng lực xử lý ảnh (Vision) content | Gọi tới: filepath.IsAbs, filepath.Ext, filepath.EvalSymlinks, filepath.Rel, os.Stat, IsRegular, info.Size, os.ReadFile, EncodeToString.
func browserScreenshotVisionContent(toolResult, workspaceRoot string) (string, []map[string]any, bool) {
	if workspaceRoot == "" || !strings.HasPrefix(toolResult, browserScreenshotResultPrefix) {
		return toolResult, nil, false
	}
	remainder := strings.TrimPrefix(toolResult, browserScreenshotResultPrefix)
	end := strings.LastIndex(remainder, " (")
	if end <= 0 {
		return toolResult, nil, false
	}
	path := strings.Trim(strings.TrimSpace(remainder[:end]), "`\"")
	if !filepath.IsAbs(path) || strings.ToLower(filepath.Ext(path)) != ".png" {
		return toolResult, nil, false
	}
	root, err := filepath.EvalSymlinks(filepath.Join(workspaceRoot, ".ttgide", "browser"))
	if err != nil {
		return toolResult, nil, false
	}
	imagePath, err := filepath.EvalSymlinks(path)
	if err != nil {
		return toolResult, nil, false
	}
	rel, err := filepath.Rel(root, imagePath)
	if err != nil || rel == "." || rel == ".." || filepath.IsAbs(rel) || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return toolResult, nil, false
	}
	info, err := os.Stat(imagePath)
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > 8*1024*1024 {
		return toolResult, nil, false
	}
	data, err := os.ReadFile(imagePath)
	if err != nil || len(data) == 0 || len(data) > 8*1024*1024 {
		return toolResult, nil, false
	}
	imageURL := "data:image/png;base64," + base64.StdEncoding.EncodeToString(data)
	content := []map[string]any{
		{"type": "text", "text": "Attached is the screenshot from the preceding Chrome action. Inspect the visual content and use it to answer the user's request."},
		{"type": "image_url", "image_url": map[string]any{"url": imageURL}},
	}
	return toolResult, content, true
}

// [mcpImageVisionContent] Tác dụng: Xử lý nghiệp vụ máy chủ giao thức MCP hình ảnh năng lực xử lý ảnh (Vision) content | Gọi tới: json.Unmarshal, filepath.EvalSymlinks, filepath.Rel, filepath.IsAbs, os.Stat, IsRegular, info.Size, os.ReadFile.
func mcpImageVisionContent(toolResult, workspaceRoot string) (string, []map[string]any, bool) {
	if workspaceRoot == "" {
		return toolResult, nil, false
	}
	var envelope struct {
		Result string `json:"result"`
		Images []struct {
			Path     string `json:"path"`
			MimeType string `json:"mimeType"`
		} `json:"_ttgide_mcp_images"`
	}
	if json.Unmarshal([]byte(toolResult), &envelope) != nil || len(envelope.Images) == 0 {
		return toolResult, nil, false
	}
	workspace, err := filepath.EvalSymlinks(workspaceRoot)
	if err != nil {
		return toolResult, nil, false
	}
	root, err := filepath.EvalSymlinks(filepath.Join(workspaceRoot, ".ttgide", "mcp-media"))
	if err != nil {
		return toolResult, nil, false
	}
	rootRel, err := filepath.Rel(workspace, root)
	if err != nil || rootRel == ".." || filepath.IsAbs(rootRel) || strings.HasPrefix(rootRel, ".."+string(filepath.Separator)) {
		return toolResult, nil, false
	}
	blocks := make([]map[string]any, 0, len(envelope.Images)+1)
	if strings.TrimSpace(envelope.Result) != "" {
		blocks = append(blocks, map[string]any{"type": "text", "text": envelope.Result})
	}
	for _, image := range envelope.Images {
		if !filepath.IsAbs(image.Path) || !strings.HasPrefix(strings.ToLower(strings.TrimSpace(image.MimeType)), "image/") || strings.EqualFold(strings.TrimSpace(image.MimeType), "image/svg+xml") {
			continue
		}
		path, err := filepath.EvalSymlinks(image.Path)
		if err != nil {
			continue
		}
		rel, err := filepath.Rel(root, path)
		if err != nil || rel == "." || rel == ".." || filepath.IsAbs(rel) || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxMCPVisionImageBytes {
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil || len(data) == 0 || len(data) > maxMCPVisionImageBytes {
			continue
		}
		dataURL := fmt.Sprintf("data:%s;base64,%s", strings.TrimSpace(image.MimeType), base64.StdEncoding.EncodeToString(data))
		blocks = append(blocks, map[string]any{"type": "image_url", "image_url": map[string]any{"url": dataURL}})
	}
	if len(blocks) == 0 || (len(blocks) == 1 && blocks[0]["type"] == "text") {
		return toolResult, nil, false
	}
	return envelope.Result, blocks, true
}

// [parseVisionPrompt] Tác dụng: Phân tích cú pháp (parse) dữ liệu năng lực xử lý ảnh (Vision) câu lệnh Prompt | Tệp: internal/agent/vision.go.
func parseVisionPrompt(prompt string) (any, int) {
	if !strings.Contains(prompt, imagePromptMarker) {
		return prompt, 0
	}
	parts := strings.Split(prompt, imagePromptMarker)
	blocks := make([]map[string]any, 0, len(parts))
	if text := strings.TrimSpace(parts[0]); text != "" {
		blocks = append(blocks, map[string]any{"type": "text", "text": text})
	}
	imageCount := 0
	for _, part := range parts[1:] {
		end := strings.IndexByte(part, ']')
		if end <= 0 {
			continue
		}
		imageURL := strings.TrimSpace(part[:end])
		if imageURL == "" {
			continue
		}
		blocks = append(blocks, map[string]any{
			"type":      "image_url",
			"image_url": map[string]any{"url": imageURL},
		})
		imageCount++
		if rest := strings.TrimSpace(part[end+1:]); rest != "" {
			blocks = append(blocks, map[string]any{"type": "text", "text": rest})
		}
	}
	if imageCount == 0 {
		return prompt, 0
	}
	return blocks, imageCount
}

// [visionContentFromImages] Tác dụng: Xử lý nghiệp vụ năng lực xử lý ảnh (Vision) content from danh sách hình ảnh | Tệp: internal/agent/vision.go.
func visionContentFromImages(text string, images []string) any {
	if len(images) == 0 {
		return text
	}
	blocks := make([]map[string]any, 0, len(images)+1)
	if strings.TrimSpace(text) != "" {
		blocks = append(blocks, map[string]any{"type": "text", "text": text})
	}
	for _, imageURL := range images {
		if strings.TrimSpace(imageURL) == "" {
			continue
		}
		blocks = append(blocks, map[string]any{
			"type":      "image_url",
			"image_url": map[string]any{"url": imageURL},
		})
	}
	if len(blocks) == 0 {
		return text
	}
	return blocks
}

// [contentText] Tác dụng: Xử lý nghiệp vụ content text | Tệp: internal/agent/vision.go.
func contentText(content any) string {
	if text, ok := content.(string); ok {
		return text
	}
	var out []string
	switch blocks := content.(type) {
	case []any:
		for _, raw := range blocks {
			if block, ok := raw.(map[string]any); ok && block["type"] == "text" {
				if text, ok := block["text"].(string); ok {
					out = append(out, text)
				}
			}
		}
	case []map[string]any:
		for _, block := range blocks {
			if block["type"] == "text" {
				if text, ok := block["text"].(string); ok {
					out = append(out, text)
				}
			}
		}
	}
	return strings.Join(out, "\n")
}

// [imageBlockCount] Tác dụng: Xử lý nghiệp vụ hình ảnh block count | Tệp: internal/agent/vision.go.
func imageBlockCount(messages []map[string]any) int {
	count := 0
	for _, message := range messages {
		switch blocks := message["content"].(type) {
		case []any:
			for _, raw := range blocks {
				if block, ok := raw.(map[string]any); ok && block["type"] == "image_url" {
					count++
				}
			}
		case []map[string]any:
			for _, block := range blocks {
				if block["type"] == "image_url" {
					count++
				}
			}
		}
	}
	return count
}

// [mergeUserContent] Tác dụng: Hợp nhất dữ liệu user content | Gọi tới: toBlocks.
func mergeUserContent(left, right any) (any, bool) {
	if leftText, leftOK := left.(string); leftOK {
		if rightText, rightOK := right.(string); rightOK {
			return strings.TrimSpace(leftText + "\n\n" + rightText), true
		}
	}
	toBlocks := func(value any) ([]any, bool) {
		switch blocks := value.(type) {
		case []any:
			return append([]any(nil), blocks...), true
		case []map[string]any:
			result := make([]any, len(blocks))
			for i, block := range blocks {
				result[i] = block
			}
			return result, true
		case string:
			return []any{map[string]any{"type": "text", "text": blocks}}, true
		default:
			return nil, false
		}
	}
	leftBlocks, leftOK := toBlocks(left)
	rightBlocks, rightOK := toBlocks(right)
	if !leftOK || !rightOK {
		return nil, false
	}
	return append(leftBlocks, rightBlocks...), true
}

// -----------------------------------------------------------------------------
// TTG OmniCore Vision Routing & Message Preparation
// -----------------------------------------------------------------------------

// prepareMessagesForVision decides how attached images reach the model.
//
// Following TTG OmniCore's transparent contract:
//   - "auto" / "native": Images are sent directly to the selected endpoint.
//     The IDE never silently diverts the stream to a lossy auxiliary text description.
//     If the endpoint does not support images, its error is surfaced clearly to the user.
//   - "text": Explicit user opt-in: describes images as text via the auxiliary vision pipeline.
//
// [AgentRuntime.prepareMessagesForVision] Tác dụng: Xử lý nghiệp vụ prepare danh sách tin nhắn for năng lực xử lý ảnh (Vision) | Gọi tới: imageBlockCount, media.NormalizeMessagesImages, h.describeImagesAsText.
func (h *AgentRuntime) prepareMessagesForVision(ctx context.Context, sessionID string, cfg AgentRuntimeConfig, messages []map[string]any) ([]map[string]any, error) {
	if imageBlockCount(messages) == 0 {
		return messages, nil
	}
	mode := strings.ToLower(strings.TrimSpace(cfg.ImageInputMode))
	if mode == "" {
		mode = "auto"
	}
	switch mode {
	case "native", "auto":
		if cfg.SupportsVision != nil && !*cfg.SupportsVision {
			return nil, fmt.Errorf("model %q được cấu hình không hỗ trợ ảnh (SupportsVision: false); endpoint không nhận ảnh. Chọn model có Vision hoặc bật hỗ trợ ảnh trong Cài đặt", cfg.Model)
		}
		// TTG OmniCore contract: only the per-model override above may block. Catalog
		// metadata and name heuristics describe a model, not the endpoint in front
		// of it, so they never deny here — the endpoint's own error is the answer.
		//
		// Proactive normalization: an image above the size/dimension limits is
		// downscaled before it reaches the wire, so a provider never has to
		// reject the payload first. Images inside the limits pass untouched.
		return media.NormalizeMessagesImages(messages), nil
	case "text":
		return h.describeImagesAsText(ctx, cfg, messages), nil
	default:
		return nil, fmt.Errorf("image input mode %q không hợp lệ; dùng auto, native hoặc text", mode)
	}
}

// [AgentRuntime.describeImagesAsText] Tác dụng: Xử lý nghiệp vụ describe danh sách hình ảnh as text | Gọi tới: media.Blocks, media.ImageSource, h.describeImageForTextModel.
func (h *AgentRuntime) describeImagesAsText(ctx context.Context, cfg AgentRuntimeConfig, messages []map[string]any) []map[string]any {
	out := make([]map[string]any, 0, len(messages))
	for _, message := range messages {
		blocks, ok := media.Blocks(message["content"])
		if !ok {
			out = append(out, message)
			continue
		}
		role, _ := message["role"].(string)
		var notes, texts []string
		for _, block := range blocks {
			switch block["type"] {
			case "image_url":
				source := media.ImageSource(block)
				if source == "" {
					notes = append(notes, "[An image was attached but no image source was available.]")
					continue
				}
				notes = append(notes, h.describeImageForTextModel(ctx, source, role))
			case "text":
				if text, ok := block["text"].(string); ok && strings.TrimSpace(text) != "" {
					texts = append(texts, strings.TrimSpace(text))
				}
			}
		}
		parts := make([]string, 0, 2)
		if prefix := strings.TrimSpace(strings.Join(notes, "\n\n")); prefix != "" {
			parts = append(parts, prefix)
		}
		if suffix := strings.Join(texts, "\n"); suffix != "" {
			parts = append(parts, suffix)
		}
		content := strings.Join(parts, "\n\n")
		if content == "" {
			content = "[A multimodal message was converted to text for a model without image support.]"
		}
		converted := make(map[string]any, len(message))
		for key, value := range message {
			converted[key] = value
		}
		converted["content"] = content
		out = append(out, converted)
	}
	_ = cfg
	return out
}

// -----------------------------------------------------------------------------
// Auxiliary Vision Pass
// -----------------------------------------------------------------------------

// [AgentRuntime.SetVisionModelResolver] Tác dụng: Thiết lập cấu hình / giá trị cho năng lực xử lý ảnh (Vision) Model AI resolver | Tệp: internal/agent/vision.go.
func (h *AgentRuntime) SetVisionModelResolver(resolve func() *MultiAIConfig) {
	h.configMu.Lock()
	h.visionModelResolver = resolve
	h.configMu.Unlock()
}

// [AgentRuntime.visionAuxConfig] Tác dụng: Xử lý nghiệp vụ năng lực xử lý ảnh (Vision) aux cấu hình hệ thống | Gọi tới: runtimeConfigForVisionAux, resolver.
func (h *AgentRuntime) visionAuxConfig(main AgentRuntimeConfig) AgentRuntimeConfig {
	if main.LocalOnly {
		aux := main
		aux.FallbackModels, aux.SubagentModel, aux.VisionModel = nil, nil, nil
		return aux
	}
	h.configMu.RLock()
	resolver := h.visionModelResolver
	h.configMu.RUnlock()
	if main.VisionModel != nil {
		return runtimeConfigForVisionAux(main, *main.VisionModel)
	}
	if resolver != nil {
		if model := resolver(); model != nil && strings.TrimSpace(model.Model) != "" {
			return runtimeConfigForVisionAux(main, *model)
		}
	}
	aux := main
	aux.FallbackModels = nil
	aux.SubagentModel = nil
	aux.SupportsVision = nil
	return aux
}

// [runtimeConfigForVisionAux] Tác dụng: Xử lý nghiệp vụ bộ thực thi AgentRuntime cấu hình hệ thống for năng lực xử lý ảnh (Vision) aux | Gọi tới: ExplicitVisionCapability.
func runtimeConfigForVisionAux(base AgentRuntimeConfig, model MultiAIConfig) AgentRuntimeConfig {
	aux := base
	aux.Model = model.Model
	aux.ModelConfigID = model.ID
	aux.ProviderID = model.ProviderID
	aux.ProviderName = model.ProviderName
	if aux.ProviderName == "" {
		aux.ProviderName = model.Name
	}
	if strings.TrimSpace(model.BaseURL) != "" {
		aux.BaseURL = model.BaseURL
	}
	if strings.TrimSpace(model.APIKey) != "" {
		aux.APIKey = model.APIKey
	}
	aux.LocalOnly = aux.LocalOnly || model.LocalOnly
	aux.AllowedRedirectHosts = append([]string(nil), model.AllowedRedirectHosts...)
	if strings.TrimSpace(model.QuotaGroup) != "" {
		aux.QuotaGroup = model.QuotaGroup
	}
	if strings.TrimSpace(model.QuotaScopeMode) != "" {
		aux.QuotaScopeMode = model.QuotaScopeMode
	}
	aux.SupportsVision = ExplicitVisionCapability(model)
	aux.FallbackModels = nil
	aux.SubagentModel = nil
	if model.MaxOutputTokens > 0 {
		aux.MaxOutputTokens = model.MaxOutputTokens
	}
	return aux
}

// [visionSourceDataURL] Tác dụng: Xử lý nghiệp vụ năng lực xử lý ảnh (Vision) source data url | Gọi tới: filepath.FromSlash, os.Stat, IsRegular, info.Mode, info.Size, os.ReadFile.
func visionSourceDataURL(source string) (string, error) {
	source = strings.TrimSpace(source)
	if source == "" {
		return "", fmt.Errorf("no image source provided")
	}
	if strings.HasPrefix(source, "data:") {
		if len(source) > maxVisionAuxImageBytes {
			return "", fmt.Errorf("image payload exceeds the %d MiB limit", maxVisionAuxImageBytes>>20)
		}
		return source, nil
	}
	path := strings.TrimPrefix(strings.TrimPrefix(source, "file://"), "file:")
	path = filepath.FromSlash(strings.TrimSpace(path))
	if path == "" {
		return "", fmt.Errorf("no image source provided")
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("image path is not readable: %w", err)
	}
	if !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxVisionAuxImageBytes {
		return "", fmt.Errorf("image file is not a readable regular file under the size limit")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read image: %w", err)
	}
	mimeType := strings.TrimPrefix(strings.ToLower(filepath.Ext(path)), ".")
	switch mimeType {
	case "png", "gif", "webp", "jpg", "jpeg":
	default:
		mimeType = "jpeg"
	}
	return fmt.Sprintf("data:image/%s;base64,%s", mimeType, base64.StdEncoding.EncodeToString(data)), nil
}

// [AgentRuntime.DescribeImage] Tác dụng: Xử lý nghiệp vụ describe hình ảnh | Gọi tới: visionSourceDataURL, h.visionAuxConfig, h.GetConfig, h.callModelWithConfigRaw, err.Error.
func (h *AgentRuntime) DescribeImage(ctx context.Context, source, prompt string) (string, error) {
	dataURL, err := visionSourceDataURL(source)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(prompt) == "" {
		prompt = visionAuxDescriptionPrompt
	}
	aux := h.visionAuxConfig(h.GetConfig())
	isLocal := strings.Contains(aux.BaseURL, "localhost") || strings.Contains(aux.BaseURL, "127.0.0.1")
	if strings.TrimSpace(aux.APIKey) == "" && !isLocal {
		return "", fmt.Errorf("chưa cấu hình API Key cho Vision Model phụ (%s) trong Cài đặt", aux.Model)
	}
	messages := []map[string]any{{"role": "user", "content": []map[string]any{
		{"type": "text", "text": prompt},
		{"type": "image_url", "image_url": map[string]any{"url": dataURL}},
	}}}
	attr := UsageAttributionFromContext(ctx)
	visionSessionID := strings.TrimSpace(attr.ChildTaskID)
	if visionSessionID == "" {
		visionSessionID = strings.TrimSpace(attr.ParentSessionID)
	}
	if visionSessionID == "" {
		visionSessionID = "vision-aux"
	}
	visionRootID := strings.TrimSpace(attr.RootTaskID)
	if visionRootID == "" {
		visionRootID = visionSessionID
	}
	visionCtx := WithUsageAttribution(ctx, visionRootID, attr.ParentSessionID, attr.ChildTaskID, "vision_aux")
	output, err := h.callModelWithConfigRaw(visionCtx, visionSessionID, aux, messages, nil)
	if err != nil {
		errStr := err.Error()
		if strings.Contains(errStr, "401") || strings.Contains(errStr, "invalid x-api-key") || strings.Contains(errStr, "Unauthorized") {
			return "", fmt.Errorf("lỗi xác thực Vision Model phụ (HTTP 401: API Key của model %q không hợp lệ hoặc hết hạn). Cần cập nhật lại API Key trong Cài đặt", aux.Model)
		}
		return "", err
	}
	if output == nil {
		return "", fmt.Errorf("vision model returned no output")
	}
	if text := strings.TrimSpace(output.ContentText); text != "" {
		return text, nil
	}
	if text := strings.TrimSpace(output.ThinkingText); text != "" {
		return text, nil
	}
	return "Image attached (no specific visual details or text could be extracted by the vision provider).", nil
}

// [AgentRuntime.describeImageForTextModel] Tác dụng: Xử lý nghiệp vụ describe hình ảnh for text Model AI | Gọi tới: h.DescribeImage, err.Error.
func (h *AgentRuntime) describeImageForTextModel(ctx context.Context, source, role string) string {
	roleLabel := "user"
	if role == "assistant" || role == "tool" {
		roleLabel = role + " result"
	}
	description, err := h.DescribeImage(ctx, source, visionAuxDescriptionPrompt)
	if err != nil {
		description = "Image analysis failed: " + err.Error()
	}
	note := fmt.Sprintf("[The %s attached an image. Here's what it contains:\n%s]", roleLabel, description)
	if source != "" && !strings.HasPrefix(source, "data:") {
		note += fmt.Sprintf("\n[If you need a closer look, use vision_analyze with image_url: %s]", source)
	}
	return note
}

// -----------------------------------------------------------------------------
// Vision Capability Resolution
// -----------------------------------------------------------------------------

// [modelVisionCapability] Tác dụng: Xử lý nghiệp vụ Model AI năng lực xử lý ảnh (Vision) capability | Tệp: internal/agent/vision.go.
func modelVisionCapability(model string) (known, supported bool) {
	model = strings.ToLower(strings.TrimSpace(model))
	if model == "" {
		return false, false
	}
	// 1. Explicit Vision markers (multimodal models)
	for _, marker := range []string{
		"deepseek-flash", "deepseek-v4.1-flash", "deepseek-vl", "gemini", "claude",
		"-vl", "_vl", " vl", "vision", "gpt-4o", "gpt-4.1", "gpt-6-luna",
		"pixtral", "omni", "minicpm-v", "glm-4v", "llava", "internvl",
	} {
		if strings.Contains(model, marker) {
			return true, true
		}
	}
	// 2. Explicit Text-only markers (TTG OmniCore transparent standard: never treat text-only as vision-capable)
	for _, textMarker := range []string{
		"deepseek-chat", "deepseek-reasoner", "deepseek-coder", "deepseek-v3", "deepseek-r1", "deepseek",
		"qwen-2.5-coder", "qwen-2.5", "llama", "codellama", "mistral", "codestral", "command-r", "phi-3",
	} {
		if strings.Contains(model, textMarker) {
			return true, false
		}
	}
	return false, false
}

// [exactKnownVisionModel] Tác dụng: Xử lý nghiệp vụ exact known năng lực xử lý ảnh (Vision) Model AI | Tệp: internal/agent/vision.go.
func exactKnownVisionModel(model MultiAIConfig) bool {
	for _, id := range []string{model.Model, model.ID} {
		id = strings.ToLower(strings.TrimSpace(id))
		if slash := strings.LastIndexByte(id, '/'); slash >= 0 {
			id = id[slash+1:]
		}
		if id == "glm-5.3-flash" || id == "glm-5.3-flash-free" || id == "glm-5.3-flash:free" {
			return true
		}
	}
	return false
}

// [ConfiguredModelVisionCapability] Tác dụng: Xử lý nghiệp vụ configured Model AI năng lực xử lý ảnh (Vision) capability | Gọi tới: resolveModelVisionCapability.
func ConfiguredModelVisionCapability(model MultiAIConfig) *bool {
	return resolveModelVisionCapability(model, false)
}

// [ExplicitVisionCapability] Tác dụng: Xử lý nghiệp vụ explicit năng lực xử lý ảnh (Vision) capability | Tệp: internal/agent/vision.go.
func ExplicitVisionCapability(model MultiAIConfig) *bool {
	if model.SupportsVision == nil {
		return nil
	}
	supported := *model.SupportsVision
	return &supported
}

// [ResolveImageModelVisionCapability] Tác dụng: Phân giải và đối chiếu hình ảnh Model AI năng lực xử lý ảnh (Vision) capability | Gọi tới: resolveModelVisionCapability.
func ResolveImageModelVisionCapability(model MultiAIConfig) *bool {
	return resolveModelVisionCapability(model, true)
}

// [resolveModelVisionCapability] Tác dụng: Phân giải và đối chiếu Model AI năng lực xử lý ảnh (Vision) capability | Gọi tới: loadModelCatalogCache, queryOllamaVisionCapability, exactKnownVisionModel, cachedModelCatalogVision, refreshModelCatalogIfNeeded, modelVisionCapability, lookupModelCatalogVision.
func resolveModelVisionCapability(model MultiAIConfig, allowNetwork bool) *bool {
	if model.SupportsVision != nil {
		return model.SupportsVision
	}
	loadModelCatalogCache()
	if supported := queryOllamaVisionCapability(model); supported != nil {
		return supported
	}
	if exactKnownVisionModel(model) {
		supported := true
		return &supported
	}
	if supported, ok := cachedModelCatalogVision(model); ok {
		refreshModelCatalogIfNeeded()
		return &supported
	}
	known, supports := modelVisionCapability(model.Model + " " + model.ID + " " + model.Name)
	if known {
		return &supports
	}
	if allowNetwork {
		if supported, ok := lookupModelCatalogVision(model); ok {
			return &supported
		}
	}
	return nil
}

// [queryOllamaVisionCapability] Tác dụng: Truy vấn dữ liệu ollama năng lực xử lý ảnh (Vision) capability | Gọi tới: url.Parse, json.Marshal, context.WithTimeout, context.Background, cancel, http.NewRequestWithContext, Set, Do, Close, Decode.
func queryOllamaVisionCapability(model MultiAIConfig) *bool {
	if !strings.EqualFold(strings.TrimSpace(model.ProviderID), "ollama") && !strings.EqualFold(strings.TrimSpace(model.ProviderName), "ollama") {
		return nil
	}
	endpoint, err := url.Parse(strings.TrimSpace(model.BaseURL))
	if err != nil || endpoint.Scheme == "" || endpoint.Host == "" {
		return nil
	}
	if model.LocalOnly && !endpointIsLoopback(endpoint.String()) {
		return nil
	}
	endpoint.Path = strings.TrimSuffix(strings.TrimSuffix(endpoint.Path, "/"), "/v1")
	endpoint.RawQuery = ""
	endpoint.Fragment = ""
	endpoint.Path = strings.TrimRight(endpoint.Path, "/") + "/api/show"
	modelName := strings.TrimSpace(model.Model)
	if slash := strings.LastIndexByte(modelName, '/'); slash >= 0 {
		modelName = modelName[slash+1:]
	}
	if strings.HasPrefix(strings.ToLower(modelName), "ollama:") {
		modelName = modelName[len("ollama:"):]
	}
	if modelName == "" {
		return nil
	}
	body, _ := json.Marshal(map[string]string{"name": modelName})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint.String(), bytes.NewReader(body))
	if err != nil {
		return nil
	}
	request.Header.Set("Content-Type", "application/json")
	if strings.TrimSpace(model.APIKey) != "" {
		request.Header.Set("Authorization", "Bearer "+strings.TrimSpace(model.APIKey))
	}
	response, err := (&http.Client{Timeout: 3 * time.Second}).Do(request)
	if err != nil {
		return nil
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil
	}
	var result struct {
		Capabilities []string       `json:"capabilities"`
		ModelInfo    map[string]any `json:"model_info"`
	}
	if json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&result) != nil {
		return nil
	}
	if len(result.Capabilities) > 0 {
		vision := false
		for _, capability := range result.Capabilities {
			vision = vision || strings.EqualFold(capability, "vision")
		}
		return &vision
	}
	for key := range result.ModelInfo {
		if strings.Contains(strings.ToLower(key), "vision.block_count") {
			vision := true
			return &vision
		}
	}
	return nil
}
