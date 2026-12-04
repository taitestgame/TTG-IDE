// ============================================================================
// TỆP: internal/agent/model_client.go
// MỤC ĐÍCH: Client giao tiếp với các mô hình LLM (OpenAI-compatible, DeepSeek
//           R1), quản lý stream token suy luận (Thinking Token Isolator) và
//           tự động chuyển đổi tài khoản/model dự phòng khi lỗi.
// ============================================================================

package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"ttgide/internal/agent/ertb"
	"ttgide/internal/agent/stream"

	"ttgide/internal/capabilities"
	"ttgide/internal/logger"
)

// =============================================================================
// MODEL CLIENT & THINKING TOKEN ISOLATOR (DeepSeek R1 + OpenAI Compat)
// =============================================================================

// [ParsedModelOutput] Cấu trúc dữ liệu (struct) biểu diễn parsed Model AI output (internal/agent/model_client.go).
type ParsedModelOutput struct {
	TurnProposal           *TurnExecutionProposal
	TurnContractStatus     TurnContractStatus
	TurnContractIssue      string
	ThinkingText           string
	ContentText            string
	ERTBWire               string // Validated execution payload; never user-visible text.
	ToolCalls              []ToolCall
	ProtocolError          string
	ProtocolErrors         []ertb.ERTBProtocolError
	RejectedProtocolText   string // Diagnostic input only; never used as executable wire or UI text.
	RequestedOutputMode    string
	OrchestratorModeSource string
	ResolvedOutputMode     string
	GatewayModeSource      string
	RawMessage             map[string]any
	FinishReason           string
	Usage                  *ModelUsage
}

type turnOutputModeContextValue struct {
	Mode   ertb.OutputMode
	Source string
}

type turnOutputModeContextKey struct{}

// WithTurnOutputMode gắn chế độ đầu ra (OutputMode) do Orchestrator quyết định cho lượt gọi Model hiện tại.
func WithTurnOutputMode(ctx context.Context, mode ertb.OutputMode, source string) context.Context {
	return context.WithValue(ctx, turnOutputModeContextKey{}, turnOutputModeContextValue{
		Mode:   mode,
		Source: source,
	})
}

// TurnOutputModeFromContext lấy chế độ đầu ra (OutputMode) và nguồn quyết định của Orchestrator từ context.
func TurnOutputModeFromContext(ctx context.Context) (ertb.OutputMode, string) {
	if ctx != nil {
		if v, ok := ctx.Value(turnOutputModeContextKey{}).(turnOutputModeContextValue); ok {
			return v.Mode, v.Source
		}
	}
	return ertb.OutputModeAuto, "orchestrator_default_auto"
}

// [ModelUsage] Cấu trúc dữ liệu (struct) biểu diễn Model AI thống kê mức sử dụng (internal/agent/model_client.go).
type ModelUsage struct {
	CorrelationID      string               `json:"correlationId,omitempty"`
	ProviderResponseID string               `json:"providerResponseId,omitempty"`
	RootTaskID         string               `json:"rootTaskId,omitempty"`
	ParentSessionID    string               `json:"parentSessionId,omitempty"`
	ChildTaskID        string               `json:"childTaskId,omitempty"`
	CallerRole         string               `json:"callerRole,omitempty"`
	SessionID          string               `json:"sessionId"`
	Provider           string               `json:"provider"`
	Model              string               `json:"model"`
	Transport          string               `json:"transport,omitempty"`
	Attempt            int                  `json:"attempt,omitempty"`
	HTTPStatus         int                  `json:"httpStatus,omitempty"`
	LatencyMs          int64                `json:"latencyMs,omitempty"`
	UsageProvided      bool                 `json:"usageProvided"`
	PromptTokens       int                  `json:"promptTokens"`
	CompletionTokens   int                  `json:"completionTokens"`
	TotalTokens        int                  `json:"totalTokens"`
	CachedTokens       int                  `json:"cachedTokens,omitempty"`
	ReasoningTokens    int                  `json:"reasoningTokens,omitempty"`
	RateLimits         *ModelRateLimitState `json:"rateLimits,omitempty"`
}

// UsageAttribution binds root task, parent session, child task, and caller role
// onto a context so every downstream model call (Coding Agent, Subagent, Background Review,
// Research Lab, Compaction/Memory) rolls up accurately into the unified UsageAccumulator
// and global token budget.
type UsageAttribution struct {
	RootTaskID      string
	ParentSessionID string
	ChildTaskID     string
	CallerRole      string
}

type usageAttributionKey struct{}

func WithUsageAttribution(ctx context.Context, rootTaskID, parentSessionID, childTaskID, callerRole string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	existing, _ := ctx.Value(usageAttributionKey{}).(UsageAttribution)
	if strings.TrimSpace(rootTaskID) == "" {
		rootTaskID = existing.RootTaskID
	}
	if strings.TrimSpace(parentSessionID) == "" {
		parentSessionID = existing.ParentSessionID
	}
	if strings.TrimSpace(childTaskID) == "" {
		childTaskID = existing.ChildTaskID
	}
	if strings.TrimSpace(callerRole) == "" {
		callerRole = existing.CallerRole
	}
	return context.WithValue(ctx, usageAttributionKey{}, UsageAttribution{
		RootTaskID:      strings.TrimSpace(rootTaskID),
		ParentSessionID: strings.TrimSpace(parentSessionID),
		ChildTaskID:     strings.TrimSpace(childTaskID),
		CallerRole:      strings.TrimSpace(callerRole),
	})
}

func UsageAttributionFromContext(ctx context.Context) UsageAttribution {
	if ctx == nil {
		return UsageAttribution{}
	}
	attr, _ := ctx.Value(usageAttributionKey{}).(UsageAttribution)
	return attr
}

var usageCorrelationSeq atomic.Uint64

func nextUsageCorrelationID() string {
	return fmt.Sprintf("req_%d_%d", time.Now().UnixNano(), usageCorrelationSeq.Add(1))
}

func extractProviderResponseID(resp *http.Response) string {
	if resp == nil {
		return ""
	}
	for _, hdr := range []string{"x-request-id", "x-goog-request-id", "openai-request-id", "request-id", "cf-ray"} {
		if v := strings.TrimSpace(resp.Header.Get(hdr)); v != "" {
			return v
		}
	}
	return ""
}

// openAIUsageDetails holds the optional OpenAI-compatible usage breakdown.
type openAIUsageDetails struct {
	PromptTokensDetails struct {
		CachedTokens int `json:"cached_tokens"`
	} `json:"prompt_tokens_details"`
	CompletionTokensDetails struct {
		ReasoningTokens int `json:"reasoning_tokens"`
	} `json:"completion_tokens_details"`
}

// ModelRateLimitState mirrors the common Nous/OpenRouter rate-limit response
// headers. Reset values are durations in seconds captured at CapturedAt.
// [ModelRateLimitState] Cấu trúc dữ liệu (struct) biểu diễn Model AI hạn mức (Rate Limit) giới hạn state (internal/agent/model_client.go).
type ModelRateLimitState struct {
	Provider     string               `json:"provider"`
	Model        string               `json:"model"`
	CapturedAt   time.Time            `json:"capturedAt"`
	RequestsMin  ModelRateLimitBucket `json:"requestsMin"`
	RequestsHour ModelRateLimitBucket `json:"requestsHour"`
	TokensMin    ModelRateLimitBucket `json:"tokensMin"`
	TokensHour   ModelRateLimitBucket `json:"tokensHour"`
}

// [ModelRateLimitBucket] Cấu trúc dữ liệu (struct) biểu diễn Model AI hạn mức (Rate Limit) giới hạn bucket (internal/agent/model_client.go).
type ModelRateLimitBucket struct {
	Limit        int     `json:"limit"`
	Remaining    int     `json:"remaining"`
	ResetSeconds float64 `json:"resetSeconds"`
}

// [parseModelRateLimitHeaders] Tác dụng: Phân tích cú pháp (parse) dữ liệu Model AI hạn mức (Rate Limit) giới hạn headers | Gọi tới: headers.Get, uint.
func parseModelRateLimitHeaders(headers http.Header) *ModelRateLimitState {
	if headers == nil {
		return nil
	}
	state := &ModelRateLimitState{CapturedAt: time.Now()}
	buckets := []struct {
		prefix string
		tag    string
		target *ModelRateLimitBucket
	}{
		{"x-ratelimit", "requests", &state.RequestsMin},
		{"x-ratelimit", "requests-1h", &state.RequestsHour},
		{"x-ratelimit", "tokens", &state.TokensMin},
		{"x-ratelimit", "tokens-1h", &state.TokensHour},
	}
	found := false
	for _, bucket := range buckets {
		for _, metric := range []string{"limit", "remaining"} {
			key := bucket.prefix + "-" + metric + "-" + bucket.tag
			value := strings.TrimSpace(headers.Get(key))
			if value == "" {
				continue
			}
			n, err := strconv.ParseFloat(value, 64)
			if err != nil || n < 0 || math.IsInf(n, 0) || math.IsNaN(n) || n > float64(int(^uint(0)>>1)) {
				continue
			}
			if metric == "limit" {
				bucket.target.Limit = int(n)
			} else {
				bucket.target.Remaining = int(n)
			}
			found = true
		}
		key := bucket.prefix + "-reset-" + bucket.tag
		value := strings.TrimSpace(headers.Get(key))
		if value != "" {
			if n, err := strconv.ParseFloat(value, 64); err == nil && n >= 0 && !math.IsInf(n, 0) && !math.IsNaN(n) {
				bucket.target.ResetSeconds = n
				found = true
			}
		}
	}
	if !found {
		return nil
	}
	return state
}

// IsolateThinking tách reasoning tokens <think>...</think>, <thought>...</thought>, hoặc scratchpad block khỏi nội dung thực thi
// [IsolateThinking] Tác dụng: Xử lý nghiệp vụ isolate thinking | Tệp: internal/agent/model_client.go.
func IsolateThinking(content string) (thinking, cleanText string) {
	// 1. Trích xuất tất cả các khối <think>...</think> (kể cả trường hợp không có thẻ đóng)
	if strings.Contains(content, "<think>") {
		var thinkBlocks []string
		curr := content
		for {
			start := strings.Index(curr, "<think>")
			if start < 0 {
				break
			}
			end := strings.Index(curr, "</think>")
			if end > start {
				th := strings.TrimSpace(curr[start+7 : end])
				if th != "" {
					thinkBlocks = append(thinkBlocks, th)
				}
				curr = curr[:start] + curr[end+8:]
			} else {
				th := strings.TrimSpace(curr[start+7:])
				if th != "" {
					thinkBlocks = append(thinkBlocks, th)
				}
				curr = curr[:start]
				break
			}
		}
		if len(thinkBlocks) > 0 {
			return strings.Join(thinkBlocks, "\n\n---\n\n"), strings.TrimSpace(curr)
		}
	}

	// 2. Thẻ <thought>...</thought> hoặc <thinking>...</thinking>
	if strings.Contains(content, "<thought>") {
		var thinkBlocks []string
		curr := content
		for {
			startThought := strings.Index(curr, "<thought>")
			if startThought < 0 {
				break
			}
			endThought := strings.Index(curr, "</thought>")
			if endThought > startThought {
				th := strings.TrimSpace(curr[startThought+9 : endThought])
				if th != "" {
					thinkBlocks = append(thinkBlocks, th)
				}
				curr = curr[:startThought] + curr[endThought+10:]
			} else {
				th := strings.TrimSpace(curr[startThought+9:])
				if th != "" {
					thinkBlocks = append(thinkBlocks, th)
				}
				curr = curr[:startThought]
				break
			}
		}
		if len(thinkBlocks) > 0 {
			return strings.Join(thinkBlocks, "\n\n---\n\n"), strings.TrimSpace(curr)
		}
	}
	if strings.Contains(content, "<thinking>") {
		var thinkBlocks []string
		curr := content
		for {
			startThinking := strings.Index(curr, "<thinking>")
			if startThinking < 0 {
				break
			}
			endThinking := strings.Index(curr, "</thinking>")
			if endThinking > startThinking {
				th := strings.TrimSpace(curr[startThinking+10 : endThinking])
				if th != "" {
					thinkBlocks = append(thinkBlocks, th)
				}
				curr = curr[:startThinking] + curr[endThinking+11:]
			} else {
				th := strings.TrimSpace(curr[startThinking+10:])
				if th != "" {
					thinkBlocks = append(thinkBlocks, th)
				}
				curr = curr[:startThinking]
				break
			}
		}
		if len(thinkBlocks) > 0 {
			return strings.Join(thinkBlocks, "\n\n---\n\n"), strings.TrimSpace(curr)
		}
	}

	// 3. Khối markdown scratchpad planning / thinking dump từ OpenCode / DeepSeek.
	// Tránh nuốt câu trả lời Markdown hợp lệ của Assistant chỉ vì chứa tiêu đề `## Objective` hay `## Work State`.
	trimmedContent := strings.TrimSpace(content)
	lowerContent := strings.ToLower(content)
	hasExplicitScratchpadMarker := strings.HasPrefix(trimmedContent, "Thought:") ||
		strings.Contains(lowerContent, "thought for ") ||
		strings.Contains(lowerContent, "anchored summary")
	scratchpadHeadingHits := 0
	for _, heading := range []string{"## Objective", "## Work State", "## Important Details", "## Tool Calls"} {
		if strings.Contains(content, heading) {
			scratchpadHeadingHits++
		}
	}
	hasAnswerOrCallSeparator := strings.Contains(content, "## Answer") ||
		strings.Contains(content, "Answer:") ||
		strings.Contains(content, "!call ")
	isMultiSectionScratchpadDump := scratchpadHeadingHits >= 2 &&
		(hasAnswerOrCallSeparator ||
			strings.HasPrefix(trimmedContent, "## Objective") ||
			strings.HasPrefix(trimmedContent, "## Work State"))

	if hasExplicitScratchpadMarker || isMultiSectionScratchpadDump {
		if idx := strings.Index(content, "## Answer"); idx >= 0 {
			thinking = strings.TrimSpace(content[:idx])
			cleanText = strings.TrimSpace(content[idx+9:])
			return thinking, cleanText
		}
		if idx := strings.Index(content, "Answer:"); idx >= 0 {
			thinking = strings.TrimSpace(content[:idx])
			cleanText = strings.TrimSpace(content[idx+7:])
			return thinking, cleanText
		}
		if idx := strings.Index(content, "!call "); idx >= 0 {
			thinking = strings.TrimSpace(content[:idx])
			cleanText = strings.TrimSpace(content[idx:])
			return thinking, cleanText
		}

		// Chỉ coi toàn bộ khối là reasoning nội bộ khi thực sự là explicit reasoning/scratchpad dump
		return trimmedContent, ""
	}

	return "", strings.TrimSpace(content)
}

// buildOpenAIToolSchemas chuẩn hóa tool definitions thành OpenAI JSON Schema
// [AgentRuntime.buildOpenAIToolSchemas] Tác dụng: Xây dựng cấu trúc dữ liệu open ai công cụ (Tool Call) schemas | Gọi tới: h.buildOpenAIToolSchemasForManager.
func (h *AgentRuntime) buildOpenAIToolSchemas(includeDeferred ...bool) []map[string]any {
	return h.buildOpenAIToolSchemasForManager(h.capManager, includeDeferred...)
}

// [AgentRuntime.buildOpenAIToolSchemasForManager] Tác dụng: Xây dựng cấu trúc dữ liệu open ai công cụ (Tool Call) schemas for manager | Gọi tới: manager.GetDefinitions, h.IsToolDeferred, isRedundantDuplicateToolDef, legacyParameterSchema, isOptionalLegacyParameter, toolSearchToolDescription.
func (h *AgentRuntime) buildOpenAIToolSchemasForManager(manager *capabilities.Manager, includeDeferred ...bool) []map[string]any {
	if manager == nil {
		return nil
	}
	defs := manager.GetDefinitions()
	includeAll := len(includeDeferred) > 0 && includeDeferred[0]
	schemas := make([]map[string]any, 0, len(defs))
	for _, def := range defs {
		if !includeAll && (h.IsToolDeferred(def.Name) || isRedundantDuplicateToolDef(def.Name, defs)) {
			continue
		}
		params := def.Parameters
		if params == nil {
			params = map[string]any{"type": "object", "properties": map[string]any{}}
		} else if _, hasType := params["type"]; !hasType {
			params = map[string]any{"type": "object", "properties": map[string]any{}}
		}
		description := def.Description
		if def.Name == "tool_search" {
			description = toolSearchToolDescription(defs, h.IsToolDeferred, h.GetConfig().TokenLimit)
		}

		schemas = append(schemas, map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        def.Name,
				"description": description,
				"parameters":  params,
			},
		})
	}
	return schemas
}

// [AgentRuntime.DescribeTools] Tác dụng: Xử lý nghiệp vụ describe danh sách công cụ (Tools) | Gọi tới: h.describeToolsForSession.
func (h *AgentRuntime) DescribeTools(names []string) (string, error) {
	return h.describeToolsForSession("", names, false)
}

// [AgentRuntime.DescribeToolsForSession] Tác dụng: Xử lý nghiệp vụ describe danh sách công cụ (Tools) for phiên hội thoại (Session) | Gọi tới: h.describeToolsForSession.
func (h *AgentRuntime) DescribeToolsForSession(sessionID string, names []string) (string, error) {
	return h.describeToolsForSession(sessionID, names, true)
}

// [AgentRuntime.describeToolsForSession] Tác dụng: Xử lý nghiệp vụ describe danh sách công cụ (Tools) for phiên hội thoại (Session) | Gọi tới: CanonicalToolName, h.buildOpenAIToolSchemas, json.Marshal.
func (h *AgentRuntime) describeToolsForSession(sessionID string, names []string, scoped bool) (string, error) {
	if h.capManager == nil {
		return "", fmt.Errorf("tool catalog is unavailable")
	}
	requested := make(map[string]bool, len(names))
	var disabledRequested []string
	for _, name := range names {
		trimmed := strings.TrimSpace(name)
		if trimmed == "" {
			continue
		}
		canon := h.capManager.CanonicalToolName(trimmed)
		if !h.capManager.ToolEnabled(canon) || !h.capManager.ToolEnabled(trimmed) {
			if _, known := h.capManager.GetDefinition(canon); known {
				disabledRequested = append(disabledRequested, canon)
				continue
			}
		}
		requested[canon] = true
	}
	if len(requested) == 0 && len(disabledRequested) > 0 {
		return "", fmt.Errorf("TOOL_DISABLED_BY_USER: requested tool(s) %v are disabled by user preferences and cannot be disclosed", disabledRequested)
	}
	var schemas []map[string]any
	capMeta := make(map[string][]string)
	for _, schema := range h.buildOpenAIToolSchemas(true) {
		function, _ := schema["function"].(map[string]any)
		name, _ := function["name"].(string)
		if requested[name] && h.capManager.ToolEnabled(name) {
			schemas = append(schemas, schema)
			if reqCaps := h.ToolRequiredCapabilities(name); len(reqCaps) > 0 {
				capMeta[name] = reqCaps
			}
			if scoped && sessionID != "" {
				h.toolScopeMu.Lock()
				if h.describedTools == nil {
					h.describedTools = make(map[string]map[string]bool)
				}
				if h.describedTools[sessionID] == nil {
					h.describedTools[sessionID] = make(map[string]bool)
				}
				h.describedTools[sessionID][name] = true
				h.toolScopeMu.Unlock()
			}
		}
	}
	payload := map[string]any{"schemas": schemas}
	if len(capMeta) > 0 {
		payload["capabilities"] = capMeta
	}
	if len(disabledRequested) > 0 {
		payload["disabled"] = disabledRequested
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	return string(encoded), nil
}

// [pruneToolCallArguments] Tác dụng: Xử lý nghiệp vụ prune công cụ (Tool Call) call arguments | Gọi tới: Replace.
func pruneToolCallArguments(args map[string]any) map[string]any {
	pruned := make(map[string]any, len(args))
	for key, value := range args {
		text, ok := value.(string)
		normalizedKey := strings.NewReplacer("_", "", "-", "").Replace(strings.ToLower(key))
		if ok && len(text) > 1000 && (normalizedKey == "content" || normalizedKey == "oldstring" || normalizedKey == "newstring" || normalizedKey == "patch") {
			pruned[key] = fmt.Sprintf("[omitted %d characters from an already executed tool call; read the file if needed]", len(text))
		} else {
			pruned[key] = value
		}
	}
	return pruned
}

// formatOpenAIMessages chuẩn hóa định dạng tin nhắn và bảo vệ tính toàn vẹn thứ tự hội thoại cho OpenAI / Gemini API
// [formatOpenAIMessages] Tác dụng: Định dạng dữ liệu đầu ra open ai danh sách tin nhắn | Gọi tới: toolCallNamesByID, browserScreenshotVisionContent, mcpImageVisionContent, wrapUntrustedToolOutput, json.Marshal, mergeUserContent.
func formatOpenAIMessages(messages []map[string]any, useNativeTools bool, screenshotWorkspace ...string) []map[string]any {
	if len(messages) == 0 {
		return messages
	}

	// 1. Tách và gộp toàn bộ system messages vào duy nhất 1 system prompt ở đầu
	var systemParts []string
	var nonSystem []map[string]any

	for _, m := range messages {
		r, _ := m["role"].(string)
		if r == "system" {
			if s, ok := m["content"].(string); ok && strings.TrimSpace(s) != "" {
				systemParts = append(systemParts, s)
			}
		} else {
			nonSystem = append(nonSystem, m)
		}
	}

	var result []map[string]any
	if len(systemParts) > 0 {
		result = append(result, map[string]any{
			"role":    "system",
			"content": strings.Join(systemParts, "\n\n"),
		})
	}

	if len(nonSystem) == 0 {
		return result
	}

	// 2. Chuyển đổi và chuẩn hóa từng tin nhắn (áp dụng Claude Code Tool Output Pruning)
	var preNormalized []map[string]any
	workspaceRoot := ""
	if len(screenshotWorkspace) > 0 {
		workspaceRoot = screenshotWorkspace[0]
	}
	var pendingScreenshotMessages []map[string]any
	toolNames := toolCallNamesByID(nonSystem)
	for msgIdx, msg := range nonSystem {
		r, _ := msg["role"].(string)
		if r != "tool" && len(pendingScreenshotMessages) > 0 {
			preNormalized = append(preNormalized, pendingScreenshotMessages...)
			pendingScreenshotMessages = nil
		}

		if r == "tool" {
			toolContent, _ := msg["content"].(string)
			callID, _ := msg["tool_call_id"].(string)
			var screenshotContent []map[string]any
			if msgIdx >= len(nonSystem)-4 {
				if text, blocks, ok := browserScreenshotVisionContent(toolContent, workspaceRoot); ok {
					toolContent, screenshotContent = text, blocks
				} else if text, blocks, ok := mcpImageVisionContent(toolContent, workspaceRoot); ok {
					toolContent, screenshotContent = text, blocks
				}
			}

			// CLAUDE CODE & ANTIGRAVITY PATTERN:
			// Thu gọn kết quả công cụ cũ (hơn 16 tin nhắn trước) và dài > 12000 ký tự
			// để bảo vệ ngân sách max_tokens mà không làm mất nội dung read_file trong bài toán đa file
			if msgIdx < len(nonSystem)-16 && len(toolContent) > 12000 {
				cutLen := len(toolContent) - 8000
				toolContent = toolContent[:4000] + fmt.Sprintf("\n... [Truncated %d characters of older tool output] ...\n", cutLen) + toolContent[len(toolContent)-4000:]
			}
			toolName := toolNames[callID]
			if explicit, ok := msg["name"].(string); ok && explicit != "" {
				toolName = explicit
			}
			if toolName == "" {
				toolName = "workspace_tool"
			}
			statusStr := "success"
			if isErr, ok := msg["is_error"].(bool); ok && isErr {
				statusStr = "error"
			}
			toolContent = wrapUntrustedToolOutput(toolName, toolContent)

			if !useNativeTools {
				preNormalized = append(preNormalized, map[string]any{
					"role":    "user",
					"content": fmt.Sprintf("[TOOL RESULT]\nTool: %s\nStatus: %s\nContent:\n%s", toolName, statusStr, toolContent),
				})
			} else {
				preNormalized = append(preNormalized, map[string]any{
					"role":         "tool",
					"tool_call_id": callID,
					"content":      toolContent,
				})
			}
			if len(screenshotContent) > 0 {
				pendingScreenshotMessages = append(pendingScreenshotMessages, map[string]any{"role": "user", "content": screenshotContent})
			}
		} else if r == "assistant" {
			contentStr, _ := msg["content"].(string)
			cleanMsg := map[string]any{
				"role":    "assistant",
				"content": contentStr,
			}

			if reasoning, ok := msg["reasoning_content"].(string); ok && useNativeTools {
				cleanMsg["reasoning_content"] = reasoning
			}

			// Kiểm tra tool_calls
			if tcs, ok := msg["tool_calls"].([]ToolCall); ok && len(tcs) > 0 {
				if useNativeTools {
					var openAIToolCalls []map[string]any
					for _, tc := range tcs {
						b, _ := json.Marshal(pruneToolCallArguments(tc.Arguments))
						tcMap := map[string]any{
							"id":   tc.ID,
							"type": "function",
							"function": map[string]any{
								"name":      tc.Name,
								"arguments": string(b),
							},
						}
						if tc.ExtraContent != nil {
							tcMap["extra_content"] = tc.ExtraContent
						}
						openAIToolCalls = append(openAIToolCalls, tcMap)
					}
					cleanMsg["tool_calls"] = openAIToolCalls
				} else {
					var callsText []string
					for _, tc := range tcs {
						callsText = append(callsText, FormatERTBDirectCallLine(tc.Name, pruneToolCallArguments(tc.Arguments)))
					}
					if contentStr == "" {
						cleanMsg["content"] = strings.Join(callsText, "\n")
					} else {
						cleanMsg["content"] = contentStr + "\n" + strings.Join(callsText, "\n")
					}
				}
			} else if rawTC, ok := msg["tool_calls"].([]any); ok && len(rawTC) > 0 {
				if useNativeTools {
					cleanMsg["tool_calls"] = rawTC
				} else {
					cleanMsg["content"] = contentStr
				}
			} else if mapTC, ok := msg["tool_calls"].([]map[string]any); ok && len(mapTC) > 0 {
				if useNativeTools {
					cleanMsg["tool_calls"] = mapTC
				} else {
					cleanMsg["content"] = contentStr
				}
			}
			preNormalized = append(preNormalized, cleanMsg)
		} else {
			cleanOther := map[string]any{
				"role":    r,
				"content": msg["content"],
			}
			preNormalized = append(preNormalized, cleanOther)
		}
	}
	if len(pendingScreenshotMessages) > 0 {
		preNormalized = append(preNormalized, pendingScreenshotMessages...)
	}

	// Keep native batches only when every call has exactly one contiguous result.
	// Interrupted or malformed history remains text; formatting never invents execution.
	var finalSeq []map[string]any
	pendingIDs := map[string]bool{}
	for i, msg := range preNormalized {
		r, _ := msg["role"].(string)

		if i == 0 && r != "user" {
			finalSeq = append(finalSeq, map[string]any{
				"role":    "user",
				"content": "Begin request.",
			})
		}

		if r == "tool" {
			id, _ := msg["tool_call_id"].(string)
			if pendingIDs[id] {
				delete(pendingIDs, id)
				finalSeq = append(finalSeq, msg)
			} else {
				c, _ := msg["content"].(string)
				finalSeq = append(finalSeq, map[string]any{
					"role":    "user",
					"content": fmt.Sprintf("[TOOL RESULT]\n%s", c),
				})
			}
		} else if r == "assistant" {
			clear(pendingIDs)
			if _, hasTC := msg["tool_calls"]; hasTC {
				end := i + 1
				for end < len(preNormalized) && preNormalized[end]["role"] == "tool" {
					end++
				}
				if !completeNativeToolBatch(msg["tool_calls"], preNormalized[i+1:end]) {
					callsJSON, _ := json.Marshal(msg["tool_calls"])
					newMsg := map[string]any{
						"role":    "assistant",
						"content": fmt.Sprintf("%s\n[INCOMPLETE NATIVE TOOL CALL HISTORY; not an execution request]\n%s", msg["content"], callsJSON),
					}
					finalSeq = append(finalSeq, newMsg)
					continue
				}
				for _, result := range preNormalized[i+1 : end] {
					id, _ := result["tool_call_id"].(string)
					pendingIDs[id] = true
				}
			}
			finalSeq = append(finalSeq, msg)
		} else {
			clear(pendingIDs)
			finalSeq = append(finalSeq, msg)
		}
	}

	// 4. Hợp nhất các tin nhắn liên tiếp cùng role="user"
	// để bảo đảm 100% không bao giờ vi phạm quy tắc xoay tua (turn alternation) của Gemini / Claude API
	var alternatingSeq []map[string]any
	for _, msg := range finalSeq {
		r, _ := msg["role"].(string)
		if len(alternatingSeq) > 0 && r == "user" {
			prev := alternatingSeq[len(alternatingSeq)-1]
			prevR, _ := prev["role"].(string)
			if prevR == "user" {
				if merged, ok := mergeUserContent(prev["content"], msg["content"]); ok {
					prev["content"] = merged
					continue
				}
			}
		}
		alternatingSeq = append(alternatingSeq, msg)
	}

	result = append(result, alternatingSeq...)
	return result
}

// The extra system message exists only for this request, including its retries.
func messagesWithRuntimeNotice(messages []map[string]any, notice ...string) []map[string]any {
	if len(notice) == 0 || strings.TrimSpace(notice[0]) == "" {
		return messages
	}
	request := make([]map[string]any, len(messages), len(messages)+1)
	copy(request, messages)
	return append(request, map[string]any{"role": "system", "content": notice[0]})
}

func completeNativeToolBatch(rawCalls any, results []map[string]any) bool {
	var calls []struct {
		ID       string `json:"id"`
		Type     string `json:"type"`
		Function struct {
			Name string `json:"name"`
		} `json:"function"`
	}
	encoded, err := json.Marshal(rawCalls)
	if err != nil || json.Unmarshal(encoded, &calls) != nil || len(calls) == 0 || len(calls) != len(results) {
		return false
	}
	pending := make(map[string]bool, len(calls))
	for _, call := range calls {
		if strings.TrimSpace(call.ID) == "" || call.Type != "function" || strings.TrimSpace(call.Function.Name) == "" || pending[call.ID] {
			return false
		}
		pending[call.ID] = true
	}
	for _, result := range results {
		id, _ := result["tool_call_id"].(string)
		if !pending[id] {
			return false
		}
		delete(pending, id)
	}
	return len(pending) == 0
}

// BuildERTBUltraToolProtocolPrompt nén danh sách schema công cụ thành chỉ dẫn ERTB-Ultra Unified siêu gọn
// (~80% ít token hơn so với gửi 46 Native JSON Tool Schemas), hướng dẫn model gọi công cụ trực tiếp qua `!call`, `!patch`, `!delta`, `!graph`.
func BuildERTBUltraToolProtocolPrompt(tools []map[string]any) string {
	var sb strings.Builder
	sb.WriteString("## [ERTB-ULTRA UNIFIED WIRE PROTOCOL — ACTIVE PRIMARY TOOL PROTOCOL]\n")
	sb.WriteString("Invoke only listed exact tool IDs and parameters. Each directive must start at column 0, lowercase ASCII; never embed it in prose, translate it, or wrap it in Markdown.\n!call <tool_name> {\"param\":\"value\"}\nUse JSON arguments for multiline strings, backslashes, arrays and objects; decode escapes exactly once. Simple CLI key=\"value\" values are literal. Never double-encode requested JSON strings.\nYou may batch independent read/search calls, one per line. STOP after the directives. Wait for real tool results; never invent results or emit standalone [TOOL RESULT] / <tool_result> markers. Quote literal markers inline or in code fences when explaining them. Never claim success before tool evidence.\n")
	fileTools := len(tools) == 0 // Keep standalone protocol documentation complete.
	for _, tool := range tools {
		fn, _ := tool["function"].(map[string]any)
		name, _ := fn["name"].(string)
		fileTools = fileTools || name == "read_file" || name == "write_file" || name == "edit_file"
	}
	if fileTools {
		sb.WriteString("Atomic patch: read the target range first; copy its exact [ERTB_ANCHOR @Lstart..Lend#hash], never invent/shorten it. Model-generated 64-hex anchors require encoding=json; do not bypass rejected patches using another write tool.\n```text\n!patch <file> @L<start>..L<end>#<hash> encoding=json\n<<<ERTB_PATCH\n<replacement JSON string>\n>>>ERTB_PATCH\n```\n")
		sb.WriteString("Body: ONE JSON string decoded ONCE into replacement bytes. If requested content is already a JSON string, copy it directly; do not encode it again. Preserve tabs, CRLF, Unicode, trailing spaces and EOF newline exactly. The decoded body replaces only selected lines, including their separators; unselected bytes stay unchanged. read_file includes the final empty EOF line; select it to replace the whole file. An empty file is L1..L1. The newline before the closing delimiter is framing. Choose a delimiter tag absent as a complete closing line in the payload. Optional len counts encoded UTF-8 body bytes; omit rather than guess. Legacy 12-hex wire anchors retain compatibility semantics.\nEmit either !call lines OR one atomic !patch/!delta/!graph block per response; do not mix paths. Wait for results and read back after writing. UNKNOWN_OUTCOME means halt, never replay or bypass.\nGo AST delta: !delta <file>::<FuncOrMethod> then EXPECT <lhs> = <old_rhs>, REPLACE <old_expr> -> <new_expr>, >>> on separate lines. Read first and reject ambiguous/stale targets.\n")
	}
	sb.WriteString("### Available Session Tools (Exact Tool IDs & Parameters):\n")
	sb.WriteString("Use only the parameter names listed for that exact tool. Never add parameters borrowed from another provider or similarly named tool.\n")
	for _, t := range tools {
		fn, ok := t["function"].(map[string]any)
		if !ok {
			continue
		}
		name, _ := fn["name"].(string)
		if name == "" {
			continue
		}
		desc, _ := fn["description"].(string)
		const deferredDirMarker = "\n\nDeferred capability directory:"
		if idx := strings.Index(desc, deferredDirMarker); idx >= 0 {
			// Preserve the token-budgeted deferred capability directory intact for tool_search
			// (D08): never clip the directory with the 110-rune summary cap.
			head := truncateRunes(strings.TrimSpace(desc[:idx]), 160)
			dirBlock := strings.TrimSpace(desc[idx+2:])
			dirBlock = truncateRunes(dirBlock, 2400)
			desc = head + "\n  " + strings.ReplaceAll(dirBlock, "\n", "\n  ")
		} else {
			desc = truncateRunes(desc, 110)
		}
		var paramParts []string
		if params, ok := fn["parameters"].(map[string]any); ok {
			reqSet := make(map[string]bool)
			if reqList, ok := params["required"].([]string); ok {
				for _, r := range reqList {
					reqSet[r] = true
				}
			} else if reqAny, ok := params["required"].([]any); ok {
				for _, r := range reqAny {
					if rs, isS := r.(string); isS {
						reqSet[rs] = true
					}
				}
			}
			if props, ok := params["properties"].(map[string]any); ok {
				keys := make([]string, 0, len(props))
				for k := range props {
					keys = append(keys, k)
				}
				sort.Strings(keys)
				for _, k := range keys {
					pType := "string"
					if pMap, isM := props[k].(map[string]any); isM {
						if pt, isS := pMap["type"].(string); isS && pt != "" {
							pType = pt
						}
					}
					marker := "?"
					if reqSet[k] {
						marker = "*"
					}
					paramParts = append(paramParts, fmt.Sprintf("%s%s:%s", k, marker, pType))
				}
			}
		}
		sb.WriteString(fmt.Sprintf("- `%s`(%s): %s\n", name, strings.Join(paramParts, ", "), desc))
	}
	sb.WriteString("\nIMPORTANT: Invoke registered tools with `!call <tool_name> {...}` on its own line. For raw patch/delta/graph operations, use the dedicated block syntax above instead. Never claim an action succeeded before receiving its `[TOOL RESULT]`.")
	return sb.String()
}

func addERTBUltraToolProtocol(messages, tools []map[string]any) []map[string]any {
	if len(tools) == 0 {
		return messages
	}
	instructions := BuildERTBUltraToolProtocolPrompt(tools)
	result := make([]map[string]any, len(messages))
	copy(result, messages)
	for i, message := range result {
		if message["role"] != "system" {
			continue
		}
		updated := make(map[string]any, len(message))
		for key, value := range message {
			updated[key] = value
		}
		content, _ := updated["content"].(string)
		updated["content"] = content + "\n\n" + instructions
		result[i] = updated
		return result
	}
	return append([]map[string]any{{"role": "system", "content": instructions}}, result...)
}

// callModelOrFallback is the Cline-style model lifecycle seam around the provider adapter.
// [AgentRuntime.callModelOrFallback] Tác dụng: Gọi kết nối tới Model AI or Model dự phòng tự xoay | Gọi tới: h.callModelOrFallbackWithConfig, h.GetConfig.
func (h *AgentRuntime) callModelOrFallback(ctx context.Context, sessionID string, messages []map[string]any, tools []map[string]any, requireToolChoice ...bool) (*ParsedModelOutput, error) {
	return h.callModelOrFallbackWithConfig(ctx, sessionID, h.GetConfig(), messages, tools, requireToolChoice...)
}

// [AgentRuntime.callModelOrFallbackWithConfig] Tác dụng: Gọi kết nối tới Model AI or Model dự phòng tự xoay with cấu hình hệ thống | Gọi tới: reportProgress, h.emit, stream.WithIdleTimeout, stopIdle, h.runtimeHooks, hooks.BeforeModel, h.callModelWithConfig, context.Cause, hooks.AfterModel.
func (h *AgentRuntime) callModelOrFallbackWithConfig(ctx context.Context, sessionID string, cfg AgentRuntimeConfig, messages []map[string]any, tools []map[string]any, requireToolChoice ...bool) (*ParsedModelOutput, error) {
	requestLimit := timeoutSeconds(cfg.Timeouts.RequestSeconds, 120)
	if useTaskDeadline, _ := ctx.Value(nativeFinalResponseKey{}).(bool); useTaskDeadline {
		if deadline, ok := ctx.Deadline(); ok {
			requestLimit = time.Until(deadline)
		}
	}
	ctx, stopRequest := context.WithTimeoutCause(ctx, requestLimit, &providerPhaseTimeout{"REQUEST", requestLimit})
	defer stopRequest()
	reportProgress(ctx, "Đang chờ model: "+cfg.Model)
	h.emit("model_started", sessionID, map[string]any{"model": cfg.Model})
	// Honor an explicitly longer first-data allowance for slow local GPUs.
	// The request deadline still bounds the entire provider operation.
	idleLimit := max(2*time.Minute, timeoutSeconds(cfg.Timeouts.FirstDataSeconds, 45))
	ctx, stopIdle := stream.WithIdleTimeout(ctx, idleLimit)
	defer stopIdle()
	hooks := h.runtimeHooks()
	if hooks.BeforeModel != nil {
		if err := hooks.BeforeModel(ctx, sessionID, messages, tools); err != nil {
			return nil, err
		}
	}
	output, err := h.callModelWithConfig(ctx, sessionID, cfg, messages, tools, requireToolChoice...)
	if cause := context.Cause(ctx); cause != nil {
		err = cause
	}
	if hooks.AfterModel != nil {
		hooks.AfterModel(ctx, sessionID, output, err)
	}
	return output, err
}

// CallQuickChat executes a single-turn chat completion without tool schemas using the configured model route and fallbacks.
// [AgentRuntime.CallQuickChat] Tác dụng: Gọi kết nối tới quick chat | Gọi tới: h.callModelOrFallbackWithConfig.
func (h *AgentRuntime) CallQuickChat(ctx context.Context, cfg AgentRuntimeConfig, systemPrompt, userPrompt string) (string, error) {
	messages := []map[string]any{
		{"role": "system", "content": systemPrompt},
		{"role": "user", "content": userPrompt},
	}
	out, err := h.callModelOrFallbackWithConfig(ctx, "quantum_council", cfg, messages, nil)
	if err != nil {
		return "", err
	}
	if out == nil {
		return "", fmt.Errorf("empty model output")
	}
	return strings.TrimSpace(out.ContentText), nil
}

// callOpenAICompatible implements OpenAI-style chat/completions gateways.
// [openAICompatibleEndpoint] Tác dụng: Mở phiên / tài nguyên ai compatible endpoint | Gọi tới: url.Parse, isAzureOpenAIConfig, Get, u.Query, u.String.
func openAICompatibleEndpoint(cfg AgentRuntimeConfig) (string, error) {
	u, err := url.Parse(strings.TrimSpace(cfg.BaseURL))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", fmt.Errorf("invalid OpenAI-compatible base URL")
	}
	path := strings.TrimRight(u.Path, "/")
	if isAzureOpenAIConfig(cfg) {
		deploymentRoute := strings.Contains(path, "/openai/deployments/")
		v1Route := strings.HasSuffix(path, "/openai/v1") || strings.HasSuffix(path, "/openai/v1/chat/completions")
		switch {
		case strings.HasSuffix(path, "/chat/completions"):
		case deploymentRoute:
			u.Path = path + "/chat/completions"
		case v1Route:
			u.Path = path + "/chat/completions"
		default:
			return "", fmt.Errorf("Azure OpenAI base URL must include /openai/deployments/{deployment} or /openai/v1")
		}
		if deploymentRoute && strings.TrimSpace(u.Query().Get("api-version")) == "" {
			return "", fmt.Errorf("Azure OpenAI deployment URL requires the api-version query parameter")
		}
		return u.String(), nil
	}

	// Google Gemini OpenAI-compatible endpoint:
	// Official base is https://generativelanguage.googleapis.com/v1beta/openai
	// Target chat endpoint is /v1beta/openai/chat/completions (NEVER /v1beta/openai/v1/chat/completions)
	if strings.Contains(strings.ToLower(u.Host), "googleapis.com") {
		cleanPath := strings.TrimRight(u.Path, "/")
		cleanPath = strings.TrimSuffix(cleanPath, "/chat/completions")
		cleanPath = strings.TrimSuffix(cleanPath, "/v1")
		if !strings.HasSuffix(cleanPath, "/openai") {
			if strings.HasSuffix(cleanPath, "/v1beta") {
				cleanPath = cleanPath + "/openai"
			} else if cleanPath == "" || cleanPath == "/" {
				cleanPath = "/v1beta/openai"
			}
		}
		u.Path = cleanPath + "/chat/completions"
		return u.String(), nil
	}

	// If path ends with /openai (e.g. custom reverse proxy or gemini mirror), do not append redundant /v1
	if strings.HasSuffix(strings.ToLower(path), "/openai") {
		u.Path = path + "/chat/completions"
		return u.String(), nil
	}

	if !strings.HasSuffix(path, "/chat/completions") {
		if !strings.HasSuffix(path, "/v1") {
			path += "/v1"
		}
		path += "/chat/completions"
		u.Path = path
	}
	return u.String(), nil
}

// [isAzureOpenAIConfig] Tác dụng: Kiểm tra điều kiện azure open ai cấu hình hệ thống | Gọi tới: url.Parse, u.Hostname.
func isAzureOpenAIConfig(cfg AgentRuntimeConfig) bool {
	provider := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(cfg.ProviderID), "_", "-"))
	if provider == "azure-openai" || provider == "azure" {
		return true
	}
	u, err := url.Parse(strings.TrimSpace(cfg.BaseURL))
	if err != nil {
		return false
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	return host == "openai.azure.com" || strings.HasSuffix(host, ".openai.azure.com")
}

// [setOpenAICompatibleAuth] Tác dụng: Thiết lập cấu hình / giá trị cho open ai compatible auth | Gọi tới: isAzureOpenAIConfig, Set.
func setOpenAICompatibleAuth(req *http.Request, cfg AgentRuntimeConfig, apiKey string) {
	if apiKey == "" {
		return
	}
	if isAzureOpenAIConfig(cfg) {
		req.Header.Set("api-key", apiKey)
		return
	}
	if req.URL != nil && strings.Contains(strings.ToLower(req.URL.Host), "googleapis.com") {
		req.Header.Set("x-goog-api-key", apiKey)
		req.Header.Set("Authorization", "Bearer "+apiKey)
		return
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)
}

// [callOpenAICompatible] Tác dụng: Gọi kết nối tới open ai compatible | Gọi tới: DefaultOutputTokenLimit, formatOpenAIMessages, addTextToolProtocol, OutputTokenField, imageBlockCount, sanitizeToolSchemas, requiresNoneReasoningForChatTools, ApplyOpenAIReasoning, json.Marshal, logger.Log, callbacks.emit, openAICompatibleEndpoint, http.NewRequestWithContext, Set, setOpenAICompatibleAuth, modelHTTPTransport, client.Do, callbacks.captureRateLimits, ctx.Err, Close, io.ReadAll, isUnsupportedUsageOption, switchOutputTokenField, isUnsupportedToolChoice, isUnsupportedToolSchema, io.NopCloser, parseRateLimitDetails, Seconds, Get, NewStreamAccumulator, bufio.NewScanner, scanner.Buffer, scanner.Scan, json.Unmarshal, accumulator.IngestFinishReason, accumulator.IngestDelta, scanner.Err, accumulator.GetFinishReason, accumulator.Finalize, accumulator.HasUserVisibleOutput, extractUserStreamText, IsolateThinking, scanErr.Error, finalizeErr.Error, repairStreamRequest, regexp.MustCompile, reTitle.FindStringSubmatch, contentText, EnrichToolCallMetadata, reFileTag.FindStringSubmatch, extractTextToolCalls.
func callOpenAICompatible(ctx context.Context, sessionID string, cfg AgentRuntimeConfig, messages []map[string]any, tools []map[string]any, callbacks modelCallbacks, requireToolChoice ...bool) (*ParsedModelOutput, error) {
	apiKey := cfg.APIKey
	isLocal := strings.Contains(cfg.BaseURL, "127.0.0.1") || strings.Contains(cfg.BaseURL, "localhost")
	if apiKey == "" {
		if isLocal {
			apiKey = "free"
		}
	}

	ertbActive := usesERTBTextTransport(cfg) && len(tools) > 0
	useNativeTools := len(tools) > 0 && !ertbActive
	requireNativeToolChoice := useNativeTools && len(requireToolChoice) > 0 && requireToolChoice[0]
	outputLimit := cfg.MaxOutputTokens
	if outputLimit <= 0 {
		outputLimit = DefaultOutputTokenLimit(cfg.BaseURL)
	}
	normalizedMessages := formatOpenAIMessages(messages, useNativeTools || isNativeToolTransport(cfg), cfg.WorkspaceRoot)
	if len(tools) > 0 && !useNativeTools {
		normalizedMessages = addERTBUltraToolProtocol(normalizedMessages, tools)
	}

	reqBody := map[string]any{
		"model":                                  cfg.Model,
		"messages":                               normalizedMessages,
		OutputTokenField(cfg.BaseURL, cfg.Model): outputLimit,
		"stream":                                 true,
		"stream_options":                         map[string]any{"include_usage": true},
	}
	visionCount := imageBlockCount(normalizedMessages)
	if useNativeTools {
		reqBody["tools"] = sanitizeToolSchemas(tools)
		reqBody["tool_choice"] = "auto"
		if requireNativeToolChoice {
			reqBody["tool_choice"] = "required"
		}
	}
	effectiveEffort := strings.TrimSpace(cfg.ReasoningEffort)
	if effectiveEffort == "" {
		effectiveEffort = ResolveConfiguredEffort(cfg.Model)
	}
	ApplyOpenAIReasoning(reqBody, cfg.Model, effectiveEffort)
	jsonData, _ := json.Marshal(reqBody)
	toolSchemaBytes, _ := json.Marshal(tools)
	toolChoice := "ertb_ultra_unified"
	if useNativeTools {
		toolChoice = "auto"
		if requireNativeToolChoice {
			toolChoice = "required"
		}
	} else if !ertbActive {
		toolChoice = "none"
	}
	logger.Log("INFO", "AI-RequestBudget", fmt.Sprintf("Request size=%dB, estimated_input_tokens=%d, messages=%d, tool_schemas=%d (%dB, omitted_by_ertb=%v), protocol_mode=%s, max_output_tokens=%d, image_count=%d", len(jsonData), (len(jsonData)+3)/4, len(normalizedMessages), len(tools), len(toolSchemaBytes), ertbActive, toolChoice, outputLimit, visionCount))
	if visionCount > 0 {
		callbacks.emit("status", sessionID, fmt.Sprintf("Đã gửi %d ảnh tới model %s; model phải hỗ trợ vision để phân tích được ảnh.", visionCount, cfg.Model))
	}

	reqURL, err := openAICompatibleEndpoint(cfg)
	if err != nil {
		return nil, err
	}
	reqTimeout := timeoutSeconds(cfg.Timeouts.RequestSeconds, 120)
	startTime := time.Now()
	logger.Log("INFO", "AI-Req", fmt.Sprintf("Bắt đầu gọi AI model='%s' tại %s (timeout: %v)", cfg.Model, reqURL, reqTimeout))

	resolveOutputLimitFromBody := func(bodyMap map[string]any) int {
		for _, field := range []string{"max_tokens", "max_completion_tokens"} {
			if lim, ok := requestTokenLimit(bodyMap[field]); ok && lim > 0 {
				return lim
			}
		}
		return outputLimit
	}
	dispatchAttempt := func(bodyBytes []byte, curOutLimit int) (*modelHTTPAttempt, *http.Response, error) {
		return doTrackedModelAttempt(ctx, cfg, "openai-compatible", sessionID, &callbacks, reqURL, bodyBytes, visionCount, curOutLimit, func(reqCtx context.Context) (*http.Request, error) {
			r, rErr := http.NewRequestWithContext(reqCtx, http.MethodPost, reqURL, bytes.NewReader(bodyBytes))
			if rErr != nil {
				return nil, rErr
			}
			r.Header.Set("Content-Type", "application/json")
			setOpenAICompatibleAuth(r, cfg, apiKey)
			return r, nil
		})
	}
	isNonRetryableAttemptErr := func(e error) bool {
		if e == nil {
			return false
		}
		if isProviderPhaseTimeout(e) || errors.Is(e, ErrProviderDailyQuotaExhausted) || modelRequestGuardFromContext(ctx) != nil {
			return true
		}
		msg := e.Error()
		return strings.Contains(msg, "GLOBAL_TOKEN_BUDGET_EXCEEDED") ||
			strings.Contains(msg, "REQUEST_BUDGET_EXCEEDED") ||
			strings.Contains(msg, "STREAM_REPAIR_BUDGET_BLOCKED") ||
			strings.Contains(msg, "LOCAL_ONLY_BLOCKED") ||
			isRedirectPolicyBlockError(e) ||
			strings.Contains(msg, "PROVIDER_TPM_LIMIT_EXCEEDED")
	}

	curAttempt, resp, err := dispatchAttempt(jsonData, resolveOutputLimitFromBody(reqBody))
	if isNonRetryableAttemptErr(err) {
		return nil, err
	}
	capturedRateLimits := callbacks.captureRateLimits(sessionID, "openai-compatible", cfg.Model, responseHeaders(resp))
	const maxTransportRetries = 3
	for attempt := 0; attempt < maxTransportRetries; attempt++ {
		if isNonRetryableAttemptErr(err) {
			break
		}
		if len(cfg.FallbackModels) > 0 {
			break
		}
		retryable := err != nil
		if resp != nil {
			switch resp.StatusCode {
			case http.StatusRequestTimeout, http.StatusTooEarly, http.StatusInternalServerError,
				http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
				retryable = true
			default:
				retryable = false
			}
		}
		if !retryable || ctx.Err() != nil {
			break
		}
		if resp != nil && curAttempt != nil {
			errBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
			curAttempt.FinishHTTPError(resp.StatusCode, errBytes, 0, false, false)
			resp = nil
			curAttempt = nil
		}
		retryDelay := 750 * time.Millisecond * time.Duration(1<<attempt)
		callbacks.emit("status", sessionID, fmt.Sprintf("AI provider temporarily unavailable; retrying in %s (%d/%d).", retryDelay, attempt+1, maxTransportRetries))
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(retryDelay):
		}
		curAttempt, resp, err = dispatchAttempt(jsonData, resolveOutputLimitFromBody(reqBody))
		if isNonRetryableAttemptErr(err) {
			return nil, err
		}
		if state := callbacks.captureRateLimits(sessionID, "openai-compatible", cfg.Model, responseHeaders(resp)); state != nil {
			capturedRateLimits = state
		}
	}
	for attempt := 0; resp != nil && resp.StatusCode == http.StatusBadRequest && attempt < 2; attempt++ {
		body, _ := io.ReadAll(resp.Body)
		adapted := false
		if isUnsupportedUsageOption(body) {
			curAttempt.FinishHTTPError(resp.StatusCode, body, 0, false, false)
			resp, curAttempt = nil, nil
			delete(reqBody, "stream_options")
			adapted = true
		} else if switchOutputTokenField(body, reqBody) {
			curAttempt.FinishHTTPError(resp.StatusCode, body, 0, false, false)
			resp, curAttempt = nil, nil
			callbacks.emit("status", sessionID, "The provider requires a different output-token parameter; retrying with a compatible schema.")
			adapted = true
		} else if useNativeTools && isUnsupportedToolChoice(body) {
			curAttempt.FinishHTTPError(resp.StatusCode, body, 0, false, false)
			resp, curAttempt = nil, nil
			if requireNativeToolChoice {
				message := strings.TrimSpace(string(body))
				if len(message) > 500 {
					message = message[:500] + "..."
				}
				logger.Log("ERROR", "AI-ToolProtocol", fmt.Sprintf("Provider rejected required tool_choice for model='%s': %s", cfg.Model, message))
				return nil, fmt.Errorf("provider/model %s does not support required native tool calls: %s", cfg.Model, message)
			}
			reqBody["tool_choice"] = "auto"
			callbacks.emit("status", sessionID, "The provider does not support required tool choice; retrying with automatic tool selection.")
			adapted = true
		} else if useNativeTools && isUnsupportedToolSchema(body) {
			curAttempt.FinishHTTPError(resp.StatusCode, body, 0, false, false)
			resp, curAttempt = nil, nil
			if isNativeToolTransport(cfg) {
				return nil, fmt.Errorf("provider rejected native tool schemas; automatic ERTB text fallback is disabled")
			}
			delete(reqBody, "tools")
			delete(reqBody, "tool_choice")
			reqBody["messages"] = addERTBUltraToolProtocol(formatOpenAIMessages(messages, false, cfg.WorkspaceRoot), tools)
			callbacks.emit("status", sessionID, "The provider does not support native tool schemas; retrying with ERTB-Ultra Unified tool calls.")
			useNativeTools = false
			ertbActive = len(tools) > 0
			adapted = true
		} else if _, hasReasoningEffort := reqBody["reasoning_effort"]; hasReasoningEffort && strings.Contains(strings.ToLower(string(body)), "reasoning_effort") {
			candMap := cloneStreamRequestBody(reqBody)
			delete(candMap, "reasoning_effort")
			candBytes, _ := json.Marshal(candMap)
			if _, _, bErr := validateBoundedStreamRetry(ctx, sessionID, cfg, &callbacks, candMap, candBytes, visionCount, outputLimit, "unsupported_reasoning_effort"); bErr != nil {
				curAttempt.FinishHTTPError(resp.StatusCode, body, 0, false, false)
				return nil, bErr
			}
			curAttempt.FinishHTTPError(resp.StatusCode, body, 0, false, false)
			resp, curAttempt = nil, nil
			delete(reqBody, "reasoning_effort")
			callbacks.emit("status", sessionID, "The provider does not support reasoning_effort; retrying once without reasoning_effort within budget.")
			adapted = true
		} else {
			curAttempt.FinishHTTPError(resp.StatusCode, body, 0, false, false)
			resp.Body = io.NopCloser(bytes.NewReader(body))
		}
		if !adapted {
			break
		}
		jsonData, _ = json.Marshal(reqBody)
		curAttempt, resp, err = dispatchAttempt(jsonData, resolveOutputLimitFromBody(reqBody))
		if isNonRetryableAttemptErr(err) {
			return nil, err
		}
		if state := callbacks.captureRateLimits(sessionID, "openai-compatible", cfg.Model, responseHeaders(resp)); state != nil {
			capturedRateLimits = state
		}
	}

	var origStatusCode int
	var origBodyStr string

	// Follow explicit provider Retry-After values for up to two retries / two minutes total.
	var retryWaited time.Duration
	for retries := 0; resp != nil && resp.StatusCode == http.StatusTooManyRequests; {
		body, _ := io.ReadAll(resp.Body)
		retryAfter, providerMessage := parseRateLimitDetails(body, resp.Header.Get("Retry-After"))
		daily := retryAfter >= 10*time.Minute || strings.Contains(strings.ToLower(providerMessage), "per day") || strings.Contains(strings.ToLower(providerMessage), "requestsperday")
		if curAttempt != nil {
			curAttempt.FinishHTTPError(resp.StatusCode, body, retryAfter, true, daily)
		} else {
			_ = resp.Body.Close()
		}
		resp, curAttempt = nil, nil
		logger.Log("WARN", "AI-RateLimit", fmt.Sprintf("HTTP 429 model='%s': %s", cfg.Model, string(body)))

		_, viaRecoveryRoute := ctx.Value(modelStreamActivityKey{}).(*modelStreamActivity)
		if daily || viaRecoveryRoute || len(cfg.FallbackModels) > 0 || retries >= 2 || retryAfter <= 0 || retryAfter > time.Minute || retryWaited+retryAfter > 2*time.Minute {
			delay := ""
			if retryAfter > 0 {
				delay = fmt.Sprintf(" Hãy thử lại sau khoảng %s.", formatRetryDelay(retryAfter))
			}
			return nil, &providerRateLimitError{
				message:    fmt.Sprintf("mô hình %s bị giới hạn yêu cầu (HTTP 429). %s%s", cfg.Model, providerMessage, delay),
				retryAfter: retryAfter,
			}
		}

		callbacks.emit("status", sessionID, fmt.Sprintf("Provider rate-limited the request. Retrying in %s (%d/2). %s", formatRetryDelay(retryAfter), retries+1, providerMessage))
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(retryAfter + 100*time.Millisecond):
		}
		retryWaited += retryAfter
		retries++
		curAttempt, resp, err = dispatchAttempt(jsonData, resolveOutputLimitFromBody(reqBody))
		if isNonRetryableAttemptErr(err) {
			return nil, err
		}
		if state := callbacks.captureRateLimits(sessionID, "openai-compatible", cfg.Model, responseHeaders(resp)); state != nil {
			capturedRateLimits = state
		}
	}

	// Preserve final HTTP errors so they can be reported with provider details.
	if resp != nil && resp.StatusCode >= 400 {
		origStatusCode = resp.StatusCode
		b, _ := io.ReadAll(resp.Body)
		origBodyStr = string(b)
		if curAttempt != nil {
			curAttempt.FinishHTTPError(resp.StatusCode, b, 0, false, false)
		} else {
			_ = resp.Body.Close()
		}
		resp, curAttempt = nil, nil
	}

	if err != nil || resp == nil {
		duration := time.Since(startTime).Seconds()
		if !hostOwnsModelEvidence(ctx) {
			LogAIWireTraffic(cfg.WorkspaceRoot, reqURL, cfg.Model, sessionID, jsonData, nil, duration, origStatusCode, err)
		}
		if err != nil {
			logger.Log("ERROR", "AI-Req", fmt.Sprintf("Lỗi kết nối AI: %v", err))
		}
		if origStatusCode > 0 {
			provErr := parseProviderErrorFromBody("OpenAI-compatible API", origStatusCode, []byte(origBodyStr))
			if visionCount > 0 && (origStatusCode == 400 || origStatusCode == 422) {
				provErr.Message += fmt.Sprintf(" (Lưu ý: Lượt gửi có đính kèm %d ảnh. Endpoint/Model %q có thể không hỗ trợ nhận ảnh trực tiếp hoặc từ chối định dạng ảnh này)", visionCount, cfg.Model)
			}
			return nil, provErr
		}
		if isLocal && strings.Contains(reqURL, ":5050") {
			return nil, fmt.Errorf("không thể kết nối OpenCode Bridge tại %s: %w. Đang kiểm tra kết nối :5050", reqURL, err)
		}
		if err != nil {
			return nil, fmt.Errorf("lỗi kết nối máy chủ AI tại %s: %w", reqURL, err)
		}
		return nil, fmt.Errorf("máy chủ AI tại %s không trả về dữ liệu", reqURL)
	}
	defer func() {
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
	}()

	duration := time.Since(startTime).Seconds()
	logger.Log("INFO", "AI-Resp", fmt.Sprintf("Nhận phản hồi từ model='%s' sau %.2fs. StatusCode=%d", cfg.Model, duration, resp.StatusCode))

	var msgMap map[string]any
	var thinking string
	var cleanText string

	activeSessID := sessionID
	if activeSessID == "" {
		activeSessID = callbacks.ActiveSessionID
	}
	if activeSessID == "" {
		activeSessID = "active_session"
	}

	contentType := resp.Header.Get("Content-Type")
	isSSE := strings.Contains(contentType, "text/event-stream")

	var toolCalls []ToolCall
	var finishReason string
	var promptTokens, completionTokens, totalTokens int
	var cachedTokens, reasoningTokens int
	var hasConfirmedInput, hasConfirmedOutput, usageIsPartial bool
	usageProvided := false
	providerRespID := extractProviderResponseID(resp)
	activeCapture := &streamAttemptCapture{ProviderResponseID: providerRespID}

	if resp.StatusCode < 400 && isSSE {
		for streamAttempt := 0; ; streamAttempt++ {
			promptTokens, completionTokens, totalTokens, cachedTokens, reasoningTokens = 0, 0, 0, 0, 0
			hasConfirmedInput, hasConfirmedOutput, usageIsPartial = false, false, false
			usageProvided = false
			providerRespID = extractProviderResponseID(resp)
			activeCapture = &streamAttemptCapture{ProviderResponseID: providerRespID}
			syncSSECapture := func(acc *StreamAccumulator, interrupted bool) {
				activeCapture.ProviderResponseID = providerRespID
				activeCapture.StreamInterrupted = interrupted
				if acc != nil {
					activeCapture.OutputBytes = acc.contentBuilder.Len() + acc.reasoningBuilder.Len()
				}
				activeCapture.HasConfirmedInput = hasConfirmedInput
				activeCapture.HasConfirmedOutput = hasConfirmedOutput
				activeCapture.PartialUsage = usageProvided && (usageIsPartial || (interrupted && (!hasConfirmedOutput || completionTokens == 0)))
				activeCapture.Usage = ModelUsage{
					UsageProvided:    usageProvided,
					PromptTokens:     promptTokens,
					CompletionTokens: completionTokens,
					TotalTokens:      totalTokens,
					CachedTokens:     cachedTokens,
					ReasoningTokens:  reasoningTokens,
				}
			}

			accumulator := NewStreamAccumulatorForTransport(activeSessID, callbacks.emit, ertbActive)
			accumulator.requireNativeIdentity = isNativeToolTransport(cfg)
			scanner := bufio.NewScanner(resp.Body)
			scanner.Buffer(make([]byte, 64*1024), 5*1024*1024)
			sawDone := false
			sseChunkCount := 0
			for scanner.Scan() {
				line := strings.TrimSpace(scanner.Text())
				if line == "" || strings.HasPrefix(line, ":") {
					continue
				}
				if !strings.HasPrefix(line, "data:") {
					continue
				}
				payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
				if payload == "[DONE]" {
					sawDone = true
					break
				}
				if payload == "" {
					continue
				}
				sseChunkCount++
				var chunk struct {
					ID      string `json:"id"`
					Choices []struct {
						Delta        map[string]any `json:"delta"`
						FinishReason string         `json:"finish_reason"`
					} `json:"choices"`
				}
				if json.Unmarshal([]byte(payload), &chunk) != nil {
					continue
				}
				if providerRespID == "" && strings.TrimSpace(chunk.ID) != "" {
					providerRespID = strings.TrimSpace(chunk.ID)
				}
				if parsedU, uOK := parseBodyUsageDetailed([]byte(payload)); uOK {
					usageProvided = true
					promptTokens = parsedU.PromptTokens
					completionTokens = parsedU.CompletionTokens
					totalTokens = parsedU.TotalTokens
					cachedTokens = parsedU.CachedTokens
					reasoningTokens = parsedU.ReasoningTokens
					hasConfirmedInput = parsedU.HasConfirmedInput
					hasConfirmedOutput = parsedU.HasConfirmedOutput
					usageIsPartial = parsedU.Partial
				}
				if len(chunk.Choices) == 0 {
					syncSSECapture(accumulator, false)
					continue
				}
				if chunk.Choices[0].FinishReason != "" {
					accumulator.IngestFinishReason(chunk.Choices[0].FinishReason)
				}
				accumulator.IngestDelta(chunk.Choices[0].Delta)
				syncSSECapture(accumulator, false)
			}

			scanErr := scanner.Err()
			var partialFinal *ParsedModelOutput
			if _, final := ctx.Value(nativeFinalResponseKey{}).(bool); final && !useNativeTools {
				if prefix := strings.TrimSpace(extractUserStreamText(accumulator.contentBuilder.String())); prefix != "" {
					partialFinal = &ParsedModelOutput{ContentText: prefix}
				}
			}
			if isProviderPhaseTimeout(scanErr) {
				syncSSECapture(accumulator, true)
				if curAttempt != nil {
					curAttempt.FinishResponse(activeCapture, scanErr, capturedRateLimits)
				}
				return partialFinal, scanErr
			}
			finishReason = accumulator.GetFinishReason()
			var finalizeErr error
			cleanText, thinking, toolCalls, msgMap, finalizeErr = accumulator.Finalize()
			// Never treat bare usage metadata alone as proof of a complete stream.
			// Completion requires explicit [DONE] or provider finish_reason != "" (and not "length").
			streamFailed := scanErr != nil || (!sawDone && finishReason == "") || finishReason == "length" || finalizeErr != nil
			syncSSECapture(accumulator, scanErr != nil || (!sawDone && finishReason == ""))
			if !streamFailed {
				if sawDone && finishReason == "" {
					switch {
					case len(toolCalls) > 0:
						finishReason = "tool_calls"
					case strings.TrimSpace(cleanText) != "":
						finishReason = "stop"
					}
				}
				break
			}
			logger.Log("WARN", "AI-Stream", fmt.Sprintf("model=%s attempt=%d stream incomplete: sawDone=%v finishReason=%q chunks=%d visible=%v toolCalls=%d scanErr=%v finalizeErr=%v",
				cfg.Model, streamAttempt, sawDone, finishReason, sseChunkCount, accumulator.HasUserVisibleOutput(), len(toolCalls), scanErr, finalizeErr))
			if ctx.Err() != nil {
				syncSSECapture(accumulator, true)
				if curAttempt != nil {
					curAttempt.FinishResponse(activeCapture, ctx.Err(), capturedRateLimits)
				}
				return partialFinal, ctx.Err()
			}
			// A token-limit stop is a valid, resumable turn. Return the visible
			// prefix to the ReAct loop so it can append a continuation prompt;
			// replaying the whole request would duplicate the streamed prefix.
			if finishReason == "length" && accumulator.HasUserVisibleOutput() {
				partialContent := extractUserStreamText(accumulator.contentBuilder.String())
				partialThinking, _ := IsolateThinking(accumulator.reasoningBuilder.String())
				callbacks.emit("status", sessionID, "The provider reached the output limit. Continuing from the received prefix without replaying it.")
				var finalUsage *ModelUsage
				if curAttempt != nil {
					finalUsage = curAttempt.FinishResponse(activeCapture, nil, capturedRateLimits)
				} else {
					finalUsage = &ModelUsage{SessionID: sessionID, Model: cfg.Model, ProviderResponseID: providerRespID, UsageProvided: usageProvided, PromptTokens: promptTokens, CompletionTokens: completionTokens, TotalTokens: totalTokens, CachedTokens: cachedTokens, ReasoningTokens: reasoningTokens, RateLimits: capturedRateLimits}
				}
				return &ParsedModelOutput{
					ThinkingText: partialThinking,
					ContentText:  partialContent,
					RawMessage: map[string]any{
						"role":    "assistant",
						"content": partialContent,
					},
					FinishReason: finishReason,
					Usage:        finalUsage,
				}, nil
			}
			if accumulator.HasUserVisibleOutput() && (scanErr != nil || (!sawDone && finishReason == "")) {
				detail := fmt.Sprintf("incomplete streamed response (missing completion marker and finish reason; chunks=%d)", sseChunkCount)
				if scanErr != nil {
					detail = scanErr.Error()
				}
				pErr := &ProviderError{
					Provider:       "OpenAI-compatible stream",
					HTTPStatus:     http.StatusServiceUnavailable,
					ProviderStatus: "UNAVAILABLE",
					Message:        fmt.Sprintf("model %s stream interrupted after partial output: %s", cfg.Model, detail),
					Cause:          scanErr,
				}
				syncSSECapture(accumulator, true)
				if curAttempt != nil {
					curAttempt.FinishResponse(activeCapture, pErr, capturedRateLimits)
				}
				return partialFinal, pErr
			}
			if streamAttempt == 0 && accumulator.HasUserVisibleOutput() {
				message := fmt.Sprintf("model %s stream failed after emitting partial output (finish_reason=%q); the partial response is preserved and the request was not replayed to prevent duplicate output", cfg.Model, finishReason)
				if finalizeErr != nil {
					message += ": " + finalizeErr.Error()
				} else if finishReason == "length" {
					message += " (output limit reached)"
				}
				callbacks.emit("status", sessionID, "The provider stream stopped after partial output. Keeping it visible and stopping to prevent duplicate text; send 'continue' to resume.")
				retErr := fmt.Errorf("%s", message)
				syncSSECapture(accumulator, true)
				if curAttempt != nil {
					curAttempt.FinishResponse(activeCapture, retErr, capturedRateLimits)
				}
				return nil, retErr
			}
			if streamAttempt >= 1 {
				var retErr error
				if finalizeErr != nil {
					retErr = fmt.Errorf("invalid streamed response from model %s after retry: %w", cfg.Model, finalizeErr)
				} else if finishReason == "length" {
					retErr = fmt.Errorf("model %s response remained truncated after retry; it exceeded the output limit and was not accepted", cfg.Model)
				} else if scanErr != nil {
					retErr = fmt.Errorf("model %s stream closed before completion after retry: %w", cfg.Model, scanErr)
				} else {
					retErr = fmt.Errorf("model %s stream ended without a completion marker or finish reason after retry (chunks=%d); partial response discarded", cfg.Model, sseChunkCount)
				}
				syncSSECapture(accumulator, true)
				if curAttempt != nil {
					curAttempt.FinishResponse(activeCapture, retErr, capturedRateLimits)
				}
				return nil, retErr
			}

			// Reconcile and close Attempt 1 BEFORE sleeping or dispatching the fallback retry attempt.
			syncSSECapture(accumulator, true)
			if curAttempt != nil {
				curAttempt.FinishResponse(activeCapture, fmt.Errorf("incomplete stream before fallback retry"), capturedRateLimits)
				curAttempt = nil
			} else {
				_ = resp.Body.Close()
			}
			resp = nil

			if err := ctx.Err(); err != nil {
				return nil, err
			}

			var retryBody []byte
			retryOutLimit := resolveOutputLimitFromBody(reqBody)
			useNonStreamFallback := false
			if finalizeErr != nil || finishReason == "length" {
				var prepErr error
				retryBody, retryOutLimit, prepErr = prepareBoundedStreamRepair(ctx, sessionID, cfg, &callbacks, reqBody, visionCount, outputLimit, finishReason, finalizeErr)
				if prepErr != nil {
					return nil, prepErr
				}
				callbacks.emit("status", sessionID, "The provider returned a truncated or malformed response. Retrying once within the configured budget with a correction instruction.")
			} else if scanErr == nil && !sawDone && finishReason == "" && !accumulator.HasUserVisibleOutput() && len(toolCalls) == 0 {
				candidateBody := jsonData
				if nonStreamBytes, ok := disableStreamOnRequest(reqBody); ok {
					candidateBody = nonStreamBytes
					useNonStreamFallback = true
				}
				var prepErr error
				retryBody, retryOutLimit, prepErr = validateBoundedStreamRetry(ctx, sessionID, cfg, &callbacks, reqBody, candidateBody, visionCount, outputLimit, "empty_sse_without_completion")
				if prepErr != nil {
					return nil, prepErr
				}
				select {
				case <-time.After(250 * time.Millisecond):
				case <-ctx.Done():
					return nil, ctx.Err()
				}
				callbacks.emit("status", sessionID, "The AI SSE stream ended without a completion marker before emitting output. Retrying once cleanly.")
			} else {
				var prepErr error
				retryBody, retryOutLimit, prepErr = validateBoundedStreamRetry(ctx, sessionID, cfg, &callbacks, reqBody, jsonData, visionCount, outputLimit, "early_stream_eof")
				if prepErr != nil {
					return nil, prepErr
				}
				callbacks.emit("status", sessionID, "The AI stream ended early. Retrying once; the partial response will not be treated as complete.")
			}
			curAttempt, resp, err = dispatchAttempt(retryBody, retryOutLimit)
			if isNonRetryableAttemptErr(err) {
				return nil, err
			}
			if state := callbacks.captureRateLimits(sessionID, "openai-compatible", cfg.Model, responseHeaders(resp)); state != nil {
				capturedRateLimits = state
			}
			if err != nil {
				return nil, fmt.Errorf("model %s stream retry failed: %w", cfg.Model, err)
			}
			if resp.StatusCode >= 400 {
				body, _ := io.ReadAll(resp.Body)
				if curAttempt != nil {
					curAttempt.FinishHTTPError(resp.StatusCode, body, 0, false, false)
					curAttempt = nil
				}
				return nil, fmt.Errorf("model %s stream retry returned HTTP %d: %s", cfg.Model, resp.StatusCode, strings.TrimSpace(string(body)))
			}
			if !strings.Contains(resp.Header.Get("Content-Type"), "text/event-stream") {
				if useNonStreamFallback {
					isSSE = false
					break
				}
				rawNonSSE, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
				if curAttempt != nil {
					curAttempt.FinishHTTPError(http.StatusBadGateway, rawNonSSE, 0, false, false)
					curAttempt = nil
				}
				return nil, fmt.Errorf("model %s stream retry returned a non-streaming response", cfg.Model)
			}
		}
	}
	if !(resp.StatusCode < 400 && isSSE) {
		bodyBytes, readErr := io.ReadAll(resp.Body)
		if readErr != nil {
			if curAttempt != nil {
				curAttempt.FinishResponse(&streamAttemptCapture{ProviderResponseID: providerRespID, StreamInterrupted: true}, readErr, capturedRateLimits)
			}
			return nil, fmt.Errorf("lỗi đọc dữ liệu phản hồi từ AI: %w", readErr)
		}

		if resp.StatusCode >= 400 {
			if curAttempt != nil {
				curAttempt.FinishHTTPError(resp.StatusCode, bodyBytes, 0, false, false)
			}
			errText := string(bodyBytes)
			if resp.StatusCode == 504 || strings.Contains(errText, "504 Gateway Time-out") {
				return nil, fmt.Errorf("máy chủ AI phản hồi quá thời gian (504 Gateway Timeout). Vui lòng thử lại hoặc đổi sang model nhanh hơn như laguna-s-2.1-free / longcat-2.5-preview-free")
			}
			if resp.StatusCode == 502 || resp.StatusCode == 503 {
				return nil, fmt.Errorf("máy chủ AI tạm thời gián đoạn (HTTP %d). Vui lòng thử lại sau giây lát", resp.StatusCode)
			}
			if strings.Contains(errText, "<html") {
				reTitle := regexp.MustCompile(`(?i)<title>(.*?)</title>`)
				if m := reTitle.FindStringSubmatch(errText); len(m) > 1 {
					errText = m[1]
				}
			}
			return nil, fmt.Errorf("mô hình AI trả về lỗi HTTP %d: %s", resp.StatusCode, errText)
		}

		var aiResp struct {
			ID      string `json:"id"`
			Choices []struct {
				Message      map[string]any `json:"message"`
				FinishReason string         `json:"finish_reason"`
			} `json:"choices"`
		}

		if err := json.Unmarshal(bodyBytes, &aiResp); err != nil {
			if curAttempt != nil {
				curAttempt.FinishResponse(&streamAttemptCapture{ProviderResponseID: providerRespID, OutputBytes: len(bodyBytes), StreamInterrupted: true}, err, capturedRateLimits)
			}
			return nil, fmt.Errorf("lỗi giải mã JSON từ Model (%s): %w", string(bodyBytes), err)
		}

		if providerRespID == "" && strings.TrimSpace(aiResp.ID) != "" {
			providerRespID = strings.TrimSpace(aiResp.ID)
		}
		if parsedU, uOK := parseBodyUsageDetailed(bodyBytes); uOK {
			usageProvided = true
			promptTokens = parsedU.PromptTokens
			completionTokens = parsedU.CompletionTokens
			totalTokens = parsedU.TotalTokens
			cachedTokens = parsedU.CachedTokens
			reasoningTokens = parsedU.ReasoningTokens
			hasConfirmedInput = parsedU.HasConfirmedInput
			hasConfirmedOutput = parsedU.HasConfirmedOutput
			usageIsPartial = parsedU.Partial
		}
		activeCapture = &streamAttemptCapture{
			ProviderResponseID: providerRespID,
			OutputBytes:        len(bodyBytes),
			PartialUsage:       usageProvided && usageIsPartial,
			HasConfirmedInput:  hasConfirmedInput,
			HasConfirmedOutput: hasConfirmedOutput,
			Usage: ModelUsage{
				UsageProvided:    usageProvided,
				PromptTokens:     promptTokens,
				CompletionTokens: completionTokens,
				TotalTokens:      totalTokens,
				CachedTokens:     cachedTokens,
				ReasoningTokens:  reasoningTokens,
			},
		}

		if len(aiResp.Choices) == 0 {
			noChoiceErr := fmt.Errorf("không nhận được phản hồi từ AI: %s", string(bodyBytes))
			if curAttempt != nil {
				curAttempt.FinishResponse(activeCapture, noChoiceErr, capturedRateLimits)
			}
			return nil, noChoiceErr
		}

		finishReason = aiResp.Choices[0].FinishReason
		msgMap = aiResp.Choices[0].Message
		contentStr := contentText(msgMap["content"])
		activeCapture.OutputBytes = len(contentStr)
		thinking, cleanText = IsolateThinking(contentStr)

		var apiReasoning string
		if rc, ok := msgMap["reasoning_content"].(string); ok && strings.TrimSpace(rc) != "" {
			apiReasoning = strings.TrimSpace(rc)
		} else if r, ok := msgMap["reasoning"].(string); ok && strings.TrimSpace(r) != "" {
			apiReasoning = strings.TrimSpace(r)
		} else if th, ok := msgMap["thought"].(string); ok && strings.TrimSpace(th) != "" {
			apiReasoning = strings.TrimSpace(th)
		}
		if apiReasoning != "" {
			activeCapture.OutputBytes += len(apiReasoning)
			if thinking != "" {
				thinking = thinking + "\n\n---\n\n" + apiReasoning
			} else {
				thinking = apiReasoning
			}
		}
	}
	if len(toolCalls) == 0 {
		if rawTC, ok := msgMap["tool_calls"].([]any); ok && len(rawTC) > 0 {
			seenNonStreamIDs := make(map[string]bool, len(rawTC))
			parsedBatch := make([]ToolCall, 0, len(rawTC))
			for _, tcItem := range rawTC {
				tcBytes, mErr := json.Marshal(tcItem)
				if mErr != nil {
					parseErr := fmt.Errorf("native tool call batch contains unserializable element: %w", mErr)
					if curAttempt != nil {
						curAttempt.FinishResponse(activeCapture, parseErr, capturedRateLimits)
					}
					return nil, parseErr
				}
				var tc struct {
					ID           string `json:"id"`
					ExtraContent any    `json:"extra_content,omitempty"`
					Function     struct {
						Name      string `json:"name"`
						Arguments string `json:"arguments"`
					} `json:"function"`
				}
				if uErr := json.Unmarshal(tcBytes, &tc); uErr != nil {
					parseErr := fmt.Errorf("native tool call batch contains malformed element: %w", uErr)
					if curAttempt != nil {
						curAttempt.FinishResponse(activeCapture, parseErr, capturedRateLimits)
					}
					return nil, parseErr
				}
				if strings.TrimSpace(tc.Function.Name) == "" {
					parseErr := fmt.Errorf("INVALID_NATIVE_CALL_NAME: native tool call is missing its function name")
					if curAttempt != nil {
						curAttempt.FinishResponse(activeCapture, parseErr, capturedRateLimits)
					}
					return nil, parseErr
				}
				cleanID := strings.TrimSpace(tc.ID)
				if cleanID == "" && isNativeToolTransport(cfg) {
					parseErr := fmt.Errorf("INVALID_NATIVE_CALL_ID: native tool call %q is missing its id", tc.Function.Name)
					if curAttempt != nil {
						curAttempt.FinishResponse(activeCapture, parseErr, capturedRateLimits)
					}
					return nil, parseErr
				}
				if cleanID != "" {
					if seenNonStreamIDs[cleanID] {
						parseErr := fmt.Errorf("DUPLICATE_TOOL_CALL_ID: duplicate native tool call id %q", cleanID)
						if curAttempt != nil {
							curAttempt.FinishResponse(activeCapture, parseErr, capturedRateLimits)
						}
						return nil, parseErr
					}
					seenNonStreamIDs[cleanID] = true
				}
				args := make(map[string]any)
				if strings.TrimSpace(tc.Function.Arguments) != "" {
					var decodeErr error
					args, decodeErr = ertb.DecodeToolArgumentObject(tc.Function.Arguments)
					if decodeErr != nil {
						parseErr := fmt.Errorf("native tool call %q has invalid JSON object arguments: %w", tc.Function.Name, decodeErr)
						if curAttempt != nil {
							curAttempt.FinishResponse(activeCapture, parseErr, capturedRateLimits)
						}
						return nil, parseErr
					}
				}
				toolCallObj := ToolCall{
					ID:           cleanID,
					Name:         tc.Function.Name,
					Arguments:    args,
					ExtraContent: cloneExtraContentValue(tc.ExtraContent),
				}
				EnrichToolCallMetadata(&toolCallObj)
				parsedBatch = append(parsedBatch, toolCallObj)
			}
			toolCalls = parsedBatch
		}
	}
	usageLog := "provider_usage=unreported"
	if totalTokens > 0 {
		usageLog = fmt.Sprintf("prompt_tokens=%d completion_tokens=%d total_tokens=%d", promptTokens, completionTokens, totalTokens)
	}
	logger.Log("INFO", "AI-Usage", fmt.Sprintf("model='%s' finish_reason=%s tool_calls=%d %s", cfg.Model, finishReason, len(toolCalls), usageLog))
	if requireNativeToolChoice && len(toolCalls) == 0 {
		logger.Log("WARN", "AI-ToolProtocol", fmt.Sprintf("Provider returned a normal response without a tool call despite tool_choice=required (model='%s', finish_reason=%s)", cfg.Model, finishReason))
	}

	norm := normalizeProviderModelOutput(ctx, cleanText, thinking, toolCalls, ertbActive, msgMap)
	cleanText = norm.ContentText
	thinking = norm.ThinkingText
	toolCalls = norm.ToolCalls
	msgMap = norm.RawMessage

	var finalUsage *ModelUsage
	if curAttempt != nil {
		finalUsage = curAttempt.FinishResponse(activeCapture, nil, capturedRateLimits)
	} else {
		finalUsage = &ModelUsage{
			CorrelationID:      nextUsageCorrelationID(),
			ProviderResponseID: providerRespID,
			SessionID:          sessionID,
			Model:              cfg.Model,
			Transport:          cfg.ERTBToolTransport,
			Attempt:            1,
			HTTPStatus:         resp.StatusCode,
			LatencyMs:          time.Since(startTime).Milliseconds(),
			UsageProvided:      usageProvided,
			PromptTokens:       promptTokens,
			CompletionTokens:   completionTokens,
			TotalTokens:        totalTokens,
			CachedTokens:       cachedTokens,
			ReasoningTokens:    reasoningTokens,
			RateLimits:         capturedRateLimits,
		}
	}

	output := &ParsedModelOutput{
		TurnProposal:           norm.TurnProposal,
		TurnContractStatus:     norm.TurnContractStatus,
		TurnContractIssue:      norm.TurnContractIssue,
		ThinkingText:           thinking,
		ContentText:            cleanText,
		ERTBWire:               norm.ERTBWire,
		ToolCalls:              toolCalls,
		ProtocolError:          norm.ProtocolError,
		ProtocolErrors:         norm.ProtocolErrors,
		RejectedProtocolText:   norm.RejectedProtocolText,
		RequestedOutputMode:    norm.RequestedOutputMode,
		OrchestratorModeSource: norm.OrchestratorModeSource,
		ResolvedOutputMode:     norm.ResolvedOutputMode,
		GatewayModeSource:      norm.GatewayModeSource,
		RawMessage:             msgMap,
		FinishReason:           finishReason,
		Usage:                  finalUsage,
	}
	if !hostOwnsModelEvidence(ctx) {
		LogAIWireTraffic(cfg.WorkspaceRoot, reqURL, cfg.Model, sessionID, jsonData, output, duration, resp.StatusCode, nil)
	}
	return output, nil
}

// ModelBudgetInspector may be implemented by a ModelRequestGuard to expose remaining
// request and token budgets before stream repair or retry dispatch.
// Negative values (-1) indicate no explicit cap on that dimension.
type ModelBudgetInspector interface {
	RemainingModelBudget(ctx context.Context) (remainingRequests int, remainingTokens int64)
}

// ModelCallBudget enforces cumulative request and token ceilings across model calls,
// repairs, and retries without ever resetting prior attempt usage.
type ModelCallBudget struct {
	beforeDispatch   func(usedRequests int, usedTokens int64, reservedRequests int, reservedTokens int64) error
	mu               sync.Mutex
	maxRequests      int
	maxTokens        int64
	usedRequests     int
	inFlightRequests int
	usedTokens       int64
	reservedTokens   int64
}

type modelCallBudgetKey struct{}
type modelRequestFloorKey struct{}

var errReservedSynthesisRequest = errors.New("remaining model requests reserved for synthesis")

func modelRequestFloor(ctx context.Context) int {
	floor, _ := ctx.Value(modelRequestFloorKey{}).(int)
	return floor
}

func reserveSynthesisRequest(ctx context.Context) context.Context {
	return context.WithValue(ctx, modelRequestFloorKey{}, modelRequestFloor(ctx)+1)
}

// NewModelCallBudget creates a cumulative request/token budget (<= 0 means unlimited on that dimension).
func NewModelCallBudget(maxRequests int, maxTokens int64) *ModelCallBudget {
	return &ModelCallBudget{
		maxRequests: maxRequests,
		maxTokens:   maxTokens,
	}
}

func WithModelCallBudget(ctx context.Context, budget *ModelCallBudget) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, modelCallBudgetKey{}, budget)
}

func ModelCallBudgetFromContext(ctx context.Context) *ModelCallBudget {
	if ctx == nil {
		return nil
	}
	b, _ := ctx.Value(modelCallBudgetKey{}).(*ModelCallBudget)
	return b
}

func (b *ModelCallBudget) Remaining() (remainingRequests int, remainingTokens int64) {
	if b == nil {
		return -1, -1
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	remReq := -1
	if b.maxRequests > 0 {
		remReq = b.maxRequests - (b.usedRequests + b.inFlightRequests)
		if remReq < 0 {
			remReq = 0
		}
	}
	remTok := int64(-1)
	if b.maxTokens > 0 {
		remTok = b.maxTokens - (b.usedTokens + b.reservedTokens)
		if remTok < 0 {
			remTok = 0
		}
	}
	return remReq, remTok
}

func (b *ModelCallBudget) Snapshot() (usedRequests int, usedTokens int64) {
	if b == nil {
		return 0, 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.usedRequests, b.usedTokens
}

func (b *ModelCallBudget) reserveAttempt(estTokens int64, requestFloor int) error {
	if b == nil {
		return nil
	}
	if estTokens < 0 {
		estTokens = 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.maxRequests > 0 && b.usedRequests+b.inFlightRequests+1+requestFloor > b.maxRequests {
		if requestFloor > 0 && b.usedRequests+b.inFlightRequests < b.maxRequests {
			return errReservedSynthesisRequest
		}
		return fmt.Errorf("REQUEST_BUDGET_EXCEEDED: used=%d in_flight=%d max_requests=%d", b.usedRequests, b.inFlightRequests, b.maxRequests)
	}
	if b.maxTokens > 0 && (b.usedTokens+b.reservedTokens >= b.maxTokens || b.usedTokens+b.reservedTokens+estTokens > b.maxTokens) {
		return fmt.Errorf("GLOBAL_TOKEN_BUDGET_EXCEEDED: used=%d reserved=%d requested=%d limit=%d", b.usedTokens, b.reservedTokens, estTokens, b.maxTokens)
	}
	if b.beforeDispatch != nil {
		if err := b.beforeDispatch(b.usedRequests, b.usedTokens, b.inFlightRequests+1, b.reservedTokens+estTokens); err != nil {
			return err
		}
	}
	b.inFlightRequests++
	b.reservedTokens += estTokens
	return nil
}

func (b *ModelCallBudget) abortPreDispatch(estTokens int64) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.inFlightRequests > 0 {
		b.inFlightRequests--
	}
	b.reservedTokens -= estTokens
	if b.reservedTokens < 0 {
		b.reservedTokens = 0
	}
}

func (b *ModelCallBudget) settleAttempt(estTokens, settledTokens int64) {
	if b == nil {
		return
	}
	if settledTokens < 0 {
		settledTokens = 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.inFlightRequests > 0 {
		b.inFlightRequests--
	}
	b.usedRequests++
	b.reservedTokens -= estTokens
	if b.reservedTokens < 0 {
		b.reservedTokens = 0
	}
	b.usedTokens += settledTokens
}

func cloneStreamRequestBody(reqBody map[string]any) map[string]any {
	cloned := make(map[string]any, len(reqBody))
	for k, v := range reqBody {
		cloned[k] = v
	}
	return cloned
}

func resolveRepairOutputFieldAndCap(reqBody map[string]any, cfg AgentRuntimeConfig, fallbackOutLimit int) (string, int) {
	outField := "max_tokens"
	bodyLimit := 0
	for _, field := range []string{"max_tokens", "max_completion_tokens"} {
		if lim, ok := requestTokenLimit(reqBody[field]); ok && lim > 0 {
			outField = field
			bodyLimit = lim
			break
		}
	}
	if bodyLimit == 0 {
		outField = OutputTokenField(cfg.BaseURL, cfg.Model)
	}
	targetOut := fallbackOutLimit
	if cfg.MaxOutputTokens > 0 && (targetOut <= 0 || targetOut > cfg.MaxOutputTokens) {
		targetOut = cfg.MaxOutputTokens
	}
	if bodyLimit > 0 && (targetOut <= 0 || bodyLimit < targetOut) {
		targetOut = bodyLimit
	}
	return outField, targetOut
}

func collectRemainingStreamRepairBudgets(ctx context.Context, sessionID string, cfg AgentRuntimeConfig, callbacks *modelCallbacks) (remReqs int, remTokens int64, blockErr error) {
	remReqs = -1
	remTokens = -1

	if cb := ModelCallBudgetFromContext(ctx); cb != nil {
		rReq, rTok := cb.Remaining()
		if rReq >= 0 {
			remReqs = rReq
		}
		if rTok >= 0 {
			remTokens = rTok
		}
	}
	if inspector, ok := modelRequestGuardFromContext(ctx).(ModelBudgetInspector); ok {
		rReq, rTok := inspector.RemainingModelBudget(ctx)
		if rReq >= 0 && (remReqs < 0 || rReq < remReqs) {
			remReqs = rReq
		}
		if rTok >= 0 && (remTokens < 0 || rTok < remTokens) {
			remTokens = rTok
		}
	}
	if callbacks != nil {
		logical := ensureModelLogicalCallState(ctx, sessionID, cfg, callbacks)
		if logical != nil && logical.acc != nil && strings.TrimSpace(logical.rootTaskID) != "" {
			st := logical.acc.TaskBudgetStatus(logical.rootTaskID)
			if st.Limit > 0 {
				if st.Exceeded || st.RemainingTokens <= 0 {
					return remReqs, 0, fmt.Errorf("STREAM_REPAIR_BUDGET_BLOCKED: GLOBAL_TOKEN_BUDGET_EXCEEDED: root_task=%s effective_used=%d reserved=%d limit=%d", st.RootTaskID, st.EffectiveUsedTokens, st.ReservedTokens, st.Limit)
				}
				if remTokens < 0 || st.RemainingTokens < remTokens {
					remTokens = st.RemainingTokens
				}
			}
		}
	}
	if remReqs == 0 {
		return 0, remTokens, fmt.Errorf("STREAM_REPAIR_BUDGET_BLOCKED: REQUEST_BUDGET_EXCEEDED: zero remaining requests available for stream repair/retry")
	}
	if remReqs > 0 {
		remReqs = max(0, remReqs-modelRequestFloor(ctx))
		if remReqs == 0 {
			return 0, remTokens, fmt.Errorf("STREAM_REPAIR_BUDGET_BLOCKED: requests reserved for final synthesis")
		}
	}
	return remReqs, remTokens, nil
}

const minStreamRepairOutputTokens = 16

func prepareBoundedStreamRepair(
	ctx context.Context,
	sessionID string,
	cfg AgentRuntimeConfig,
	callbacks *modelCallbacks,
	reqBody map[string]any,
	visionCount int,
	fallbackOutLimit int,
	finishReason string,
	finalizeErr error,
) ([]byte, int, error) {
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	if cfg.MaxOutputTokens < 0 {
		return nil, 0, fmt.Errorf("STREAM_REPAIR_BUDGET_BLOCKED: invalid negative MaxOutputTokens (%d)", cfg.MaxOutputTokens)
	}
	_, remTokens, budgetErr := collectRemainingStreamRepairBudgets(ctx, sessionID, cfg, callbacks)
	if budgetErr != nil {
		return nil, 0, fmt.Errorf("%w (incomplete stream finish_reason=%q finalize_err=%v)", budgetErr, finishReason, finalizeErr)
	}

	outField, targetOut := resolveRepairOutputFieldAndCap(reqBody, cfg, fallbackOutLimit)
	if finishReason == "length" && cfg.AdaptiveMaxOutputCeiling > targetOut && targetOut > 0 {
		scaled := targetOut * 2
		if scaled > cfg.AdaptiveMaxOutputCeiling {
			scaled = cfg.AdaptiveMaxOutputCeiling
		}
		targetOut = scaled
	}
	if targetOut <= 0 {
		return nil, 0, fmt.Errorf("STREAM_REPAIR_BUDGET_BLOCKED: configured output limit leaves 0 tokens for repair (finish_reason=%q)", finishReason)
	}

	repairMap := buildRepairRequestMap(reqBody, outField, targetOut, finishReason, finalizeErr)
	encoded, err := json.Marshal(repairMap)
	if err != nil {
		return nil, 0, err
	}

	if remTokens >= 0 {
		estIn, _, estReas, reserveTot := estimateWireAttemptBudget(cfg, encoded, visionCount, targetOut)
		availOut := remTokens - estIn - estReas
		if availOut < minStreamRepairOutputTokens {
			return nil, 0, fmt.Errorf("STREAM_REPAIR_BUDGET_BLOCKED: GLOBAL_TOKEN_BUDGET_EXCEEDED: remaining_tokens=%d insufficient for input_plus_reasoning=%d + min_output=%d (finish_reason=%q finalize_err=%v)", remTokens, estIn+estReas, minStreamRepairOutputTokens, finishReason, finalizeErr)
		}
		if reserveTot > remTokens {
			clampedOut := int(availOut)
			if clampedOut < targetOut {
				targetOut = clampedOut
			}
			repairMap[outField] = targetOut
			encoded, err = json.Marshal(repairMap)
			if err != nil {
				return nil, 0, err
			}
			_, _, _, recheckReserve := estimateWireAttemptBudget(cfg, encoded, visionCount, targetOut)
			if recheckReserve > remTokens {
				return nil, 0, fmt.Errorf("STREAM_REPAIR_BUDGET_BLOCKED: GLOBAL_TOKEN_BUDGET_EXCEEDED: remaining_tokens=%d cannot accommodate repair reservation=%d", remTokens, recheckReserve)
			}
		}
	}
	return encoded, targetOut, nil
}

func validateBoundedStreamRetry(
	ctx context.Context,
	sessionID string,
	cfg AgentRuntimeConfig,
	callbacks *modelCallbacks,
	reqBody map[string]any,
	candidateBody []byte,
	visionCount int,
	fallbackOutLimit int,
	reason string,
) ([]byte, int, error) {
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	_, remTokens, budgetErr := collectRemainingStreamRepairBudgets(ctx, sessionID, cfg, callbacks)
	if budgetErr != nil {
		return nil, 0, fmt.Errorf("%w (retry_reason=%s)", budgetErr, reason)
	}
	_, targetOut := resolveRepairOutputFieldAndCap(reqBody, cfg, fallbackOutLimit)
	if targetOut <= 0 {
		return nil, 0, fmt.Errorf("STREAM_REPAIR_BUDGET_BLOCKED: configured output limit leaves 0 tokens for retry (%s)", reason)
	}
	if remTokens >= 0 {
		_, _, _, reserveTot := estimateWireAttemptBudget(cfg, candidateBody, visionCount, targetOut)
		if reserveTot > remTokens {
			return nil, 0, fmt.Errorf("STREAM_REPAIR_BUDGET_BLOCKED: GLOBAL_TOKEN_BUDGET_EXCEEDED: remaining_tokens=%d insufficient for retry reservation=%d (%s)", remTokens, reserveTot, reason)
		}
	}
	return candidateBody, targetOut, nil
}

func buildRepairRequestMap(reqBody map[string]any, outField string, targetOut int, finishReason string, finalizeErr error) map[string]any {
	repairMap := cloneStreamRequestBody(reqBody)
	if messages, ok := reqBody["messages"].([]map[string]any); ok {
		correction := "Your previous response was incomplete or malformed. Do not execute or repeat any action from it. Return one complete, valid response now; if using a tool, emit one complete tool call with valid JSON arguments and all required fields."
		if finishReason == "length" {
			correction = "Your previous response was cut off by the output limit. Return one complete, concise response now within the output token limit. If using a tool, emit one complete tool call with valid JSON arguments and all required fields."
		}
		if finalizeErr != nil {
			correction += " The previous tool call was rejected because its arguments were invalid JSON."
		}
		repairMap["messages"] = append(append([]map[string]any(nil), messages...), map[string]any{
			"role":    "user",
			"content": correction,
		})
	}
	if outField != "" && targetOut > 0 {
		repairMap[outField] = targetOut
	}
	return repairMap
}

// [repairStreamRequest] Tác dụng: Xử lý nghiệp vụ repair luồng dữ liệu SSE Stream request (giữ nguyên giới hạn max_tokens đã cấu hình, tuyệt đối không tự nâng lên 4096).
func repairStreamRequest(reqBody map[string]any, finishReason string, finalizeErr error) []byte {
	outField := ""
	targetOut := 0
	for _, field := range []string{"max_tokens", "max_completion_tokens"} {
		if limit, ok := requestTokenLimit(reqBody[field]); ok && limit > 0 {
			outField = field
			targetOut = limit
			break
		}
	}
	repairMap := buildRepairRequestMap(reqBody, outField, targetOut, finishReason, finalizeErr)
	data, _ := json.Marshal(repairMap)
	return data
}

// [requestTokenLimit] Tác dụng: Xử lý nghiệp vụ request Token giới hạn | Tệp: internal/agent/model_client.go.
func requestTokenLimit(value any) (int, bool) {
	switch n := value.(type) {
	case int:
		return n, n > 0
	case float64:
		return int(n), n > 0
	default:
		return 0, false
	}
}

// [parseRateLimitDetails] Tác dụng: Phân tích cú pháp (parse) dữ liệu hạn mức (Rate Limit) giới hạn details | Gọi tới: json.Unmarshal, findRetry, http.ParseTime, Seconds, FindSubmatch.
func parseRateLimitDetails(body []byte, retryAfterHeader string) (time.Duration, string) {
	var payload map[string]any
	_ = json.Unmarshal(body, &payload)
	message := ""
	if errObj, ok := payload["error"].(map[string]any); ok {
		message, _ = errObj["message"].(string)
	}
	if message == "" {
		message, _ = payload["message"].(string)
	}

	var retrySeconds float64
	var findRetry func(any)
	findRetry = func(value any) {
		if retrySeconds > 0 {
			return
		}
		obj, ok := value.(map[string]any)
		if !ok {
			return
		}
		for _, key := range []string{"retry_after_seconds", "retryAfterSeconds", "retry_after"} {
			switch v := obj[key].(type) {
			case float64:
				retrySeconds = v
			case string:
				retrySeconds, _ = strconv.ParseFloat(v, 64)
			}
			if retrySeconds > 0 {
				return
			}
		}
		for _, key := range []string{"metadata", "error"} {
			findRetry(obj[key])
		}
	}
	findRetry(payload)

	if retrySeconds == 0 {
		if seconds, err := strconv.ParseFloat(strings.TrimSpace(retryAfterHeader), 64); err == nil && seconds > 0 {
			retrySeconds = seconds
		} else if retryAt, err := http.ParseTime(retryAfterHeader); err == nil {
			retrySeconds = time.Until(retryAt).Seconds()
		}
	}
	if retrySeconds == 0 {
		if match := regexp.MustCompile(`(?i)retry\s+(?:after|in)\s+([0-9.]+)\s*(?:s|seconds?)`).FindSubmatch(body); len(match) > 1 {
			retrySeconds, _ = strconv.ParseFloat(string(match[1]), 64)
		}
	}
	if message == "" {
		message = strings.TrimSpace(string(body))
	}
	return time.Duration(retrySeconds * float64(time.Second)), message
}

// [formatRetryDelay] Tác dụng: Định dạng dữ liệu đầu ra retry delay | Gọi tới: delay.Round, delay.Seconds.
func formatRetryDelay(delay time.Duration) string {
	delay = delay.Round(time.Second)
	if delay < 2*time.Minute {
		return fmt.Sprintf("%.0f giây", delay.Seconds())
	}
	if delay < time.Hour {
		minutes := int(delay / time.Minute)
		seconds := int(delay % time.Minute / time.Second)
		if seconds == 0 {
			return fmt.Sprintf("%d phút", minutes)
		}
		return fmt.Sprintf("%d phút %d giây", minutes, seconds)
	}
	hours := int(delay / time.Hour)
	minutes := int(delay % time.Hour / time.Minute)
	return fmt.Sprintf("%d giờ %d phút", hours, minutes)
}

// [isUnsupportedUsageOption] Tác dụng: Kiểm tra điều kiện unsupported thống kê mức sử dụng option | Tệp: internal/agent/model_client.go.
func isUnsupportedUsageOption(body []byte) bool {
	message := strings.ToLower(string(body))
	if !strings.Contains(message, "stream_options") && !strings.Contains(message, "include_usage") {
		return false
	}
	for _, hint := range []string{"unsupported", "unknown", "unrecognized", "not support", "invalid parameter", "extra inputs are not permitted"} {
		if strings.Contains(message, hint) {
			return true
		}
	}
	return false
}

// [isUnsupportedToolChoice] Tác dụng: Kiểm tra điều kiện unsupported công cụ (Tool Call) choice | Tệp: internal/agent/model_client.go.
func isUnsupportedToolChoice(body []byte) bool {
	message := strings.ToLower(string(body))
	if !strings.Contains(message, "tool_choice") && !strings.Contains(message, "tool choice") {
		return false
	}
	for _, marker := range []string{"unsupported", "not supported", "does not support", "invalid", "unknown"} {
		if strings.Contains(message, marker) {
			return true
		}
	}
	return false
}

// sanitizeToolSchemas ensures all tool schemas strictly adhere to JSON Schema specifications,
// converting any improper types (like required as map or enum as non-slice) to valid schemas,
// which prevents providers like Google Gemini from throwing "value at top-level must be a list".
// [sanitizeToolSchemas] Tác dụng: Làm sạch dữ liệu an toàn công cụ (Tool Call) schemas | Tệp: internal/agent/model_client.go.
func sanitizeToolSchemas(tools []map[string]any) []map[string]any {
	if len(tools) == 0 {
		return tools
	}
	cleaned := make([]map[string]any, 0, len(tools))
	for _, t := range tools {
		tCopy := make(map[string]any)
		for k, v := range t {
			tCopy[k] = v
		}
		if fn, ok := tCopy["function"].(map[string]any); ok {
			fnCopy := make(map[string]any)
			for k, v := range fn {
				fnCopy[k] = v
			}
			if params, ok := fnCopy["parameters"].(map[string]any); ok {
				paramsCopy := make(map[string]any)
				for k, v := range params {
					paramsCopy[k] = v
				}
				// 1. Ensure type is "object"
				if _, hasType := paramsCopy["type"]; !hasType {
					paramsCopy["type"] = "object"
				}
				// 2. Ensure properties is an object/map
				if props, ok := paramsCopy["properties"].(map[string]any); ok {
					cleanedProps := make(map[string]any)
					for pk, pv := range props {
						if pMap, isP := pv.(map[string]any); isP {
							pCopy := make(map[string]any)
							for pKey, pVal := range pMap {
								pCopy[pKey] = pVal
							}
							// Clean enum if not a valid slice
							if enumVal, hasEnum := pCopy["enum"]; hasEnum {
								if _, isSlice := enumVal.([]string); !isSlice {
									if anySlice, isAnySlice := enumVal.([]any); isAnySlice {
										var strList []string
										for _, e := range anySlice {
											if es, ok := e.(string); ok {
												strList = append(strList, es)
											}
										}
										pCopy["enum"] = strList
									} else {
										delete(pCopy, "enum")
									}
								}
							}
							cleanedProps[pk] = pCopy
						}
					}
					paramsCopy["properties"] = cleanedProps
				} else {
					paramsCopy["properties"] = map[string]any{}
				}
				// 3. Ensure required is ALWAYS a string slice, NEVER an object/map!
				if rawReq, hasReq := paramsCopy["required"]; hasReq {
					var reqList []string
					if strList, isStrList := rawReq.([]string); isStrList {
						reqList = strList
					} else if anyList, isAnyList := rawReq.([]any); isAnyList {
						for _, item := range anyList {
							if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
								reqList = append(reqList, s)
							}
						}
					}
					if len(reqList) > 0 {
						paramsCopy["required"] = reqList
					} else {
						delete(paramsCopy, "required")
					}
				}
				fnCopy["parameters"] = paramsCopy
			}
			tCopy["function"] = fnCopy
		}
		cleaned = append(cleaned, tCopy)
	}
	return cleaned
}

// [isUnsupportedToolSchema] Tác dụng: Kiểm tra điều kiện unsupported công cụ (Tool Call) schema | Tệp: internal/agent/model_client.go.
func isUnsupportedToolSchema(body []byte) bool {
	message := strings.ToLower(string(body))
	if strings.Contains(message, "must be a list") || strings.Contains(message, "must be an object") ||
		strings.Contains(message, "invalid tool") || strings.Contains(message, "function_declarations") {
		return true
	}
	if !strings.Contains(message, "tool") && !strings.Contains(message, "function") {
		return false
	}
	for _, hint := range []string{"unsupported", "unknown", "unrecognized", "not support", "invalid parameter", "extra inputs are not permitted"} {
		if strings.Contains(message, hint) {
			return true
		}
	}
	return false
}

// [switchOutputTokenField] Tác dụng: Xử lý nghiệp vụ switch output Token field | Tệp: internal/agent/model_client.go.
func switchOutputTokenField(body []byte, reqBody map[string]any) bool {
	message := strings.ToLower(string(body))
	if !strings.Contains(message, "max_tokens") && !strings.Contains(message, "max_completion_tokens") {
		return false
	}
	unsupported := false
	for _, hint := range []string{"unsupported", "unknown", "unrecognized", "not support", "invalid parameter"} {
		if strings.Contains(message, hint) {
			unsupported = true
			break
		}
	}
	if !unsupported {
		return false
	}
	if value, ok := reqBody["max_tokens"]; ok {
		delete(reqBody, "max_tokens")
		reqBody["max_completion_tokens"] = value
		return true
	}
	if value, ok := reqBody["max_completion_tokens"]; ok {
		delete(reqBody, "max_completion_tokens")
		reqBody["max_tokens"] = value
		return true
	}
	return false
}

// [OutputTokenField] Tác dụng: Xử lý nghiệp vụ output Token field | Tệp: internal/agent/model_client.go.
func OutputTokenField(baseURL, model string) string {
	if !strings.Contains(strings.ToLower(baseURL), "api.openai.com") {
		return "max_tokens"
	}
	model = strings.ToLower(strings.TrimSpace(model))
	for _, prefix := range []string{"o1", "o3", "o4", "gpt-5"} {
		if strings.HasPrefix(model, prefix) {
			return "max_completion_tokens"
		}
	}
	return "max_tokens"
}

// FormatERTBDirectCallLine định dạng một lệnh gọi công cụ sang cú pháp ERTB-Ultra Unified CLI-like
// (ví dụ: `!call read_file path="src/App.jsx"`), hoặc JSON phẳng nếu có đối số mảng/object phức tạp.
func FormatERTBDirectCallLine(toolName string, args map[string]any) string {
	if len(args) == 0 {
		return "!call " + toolName
	}
	keys := make([]string, 0, len(args))
	for k := range args {
		if k == "AbsolutePath" || k == "TargetFile" {
			continue
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		v := args[k]
		switch val := v.(type) {
		case string:
			if strconv.Quote(val) == "\""+val+"\"" {
				parts = append(parts, fmt.Sprintf("%s=%q", k, val))
			} else {
				b, _ := json.Marshal(args)
				return fmt.Sprintf("!call %s %s", toolName, string(b))
			}
		case bool, int, int64, float64:
			parts = append(parts, fmt.Sprintf("%s=%v", k, val))
		default:
			b, _ := json.Marshal(val)
			parts = append(parts, fmt.Sprintf("%s=%s", k, string(b)))
		}
	}
	if len(parts) == 0 {
		return "!call " + toolName
	}
	return fmt.Sprintf("!call %s %s", toolName, strings.Join(parts, " "))
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 || s == "" {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return string(runes[:maxRunes]) + "..."
}

// extractERTBTextToolCallsAndProtocolErrors chạy văn bản qua ERTBStreamingGateway một lượt duy nhất
// để tách văn bản chat sạch, các lệnh !call hợp lệ, và các lỗi giao thức có cấu trúc (nếu model sinh !콜, !gọi, sai cú pháp...).
func extractERTBTextToolCallsAndProtocolErrors(text string) (cleanText string, calls []ToolCall, wireLines []string, protocolError string, hallucinatedStripped bool) {
	cleanText, calls, wireLines, protocolError, hallucinatedStripped, _, _ = extractERTBTextToolCallsAndProtocolErrorsWithMode(text, ertb.OutputModeAuto)
	return
}

var corruptedColumn0DirectivePattern = regexp.MustCompile(`^[A-Za-z0-9_]+!(?:call|patch|delta|graph)$`)

// detectAndStripCorruptedColumn0Directives quét các dòng ngoài Markdown code fence (``` / ~~~) và trích dẫn (>)
// để phát hiện lỗi kẹt token ở cột 0 (ví dụ: `typ!call search_web ...`) mà không chạm vào ERTB Strict Parser.
// Tuyệt đối KHÔNG tự động sửa hay thực thi lệnh hỏng (bảo toàn No Unintended Execution), chỉ trả về lỗi giao thức có cấu trúc và lọc khỏi văn bản chat.
func detectAndStripCorruptedColumn0Directives(text string) (cleaned string, firstBadToken string) {
	if text == "" || !strings.Contains(text, "!") {
		return text, ""
	}
	lines := strings.Split(text, "\n")
	inFence := false
	var kept []string
	for _, rawLine := range lines {
		line := strings.TrimRight(rawLine, "\r")
		trimmedLeft := strings.TrimLeft(line, " \t")
		if strings.HasPrefix(trimmedLeft, "```") || strings.HasPrefix(trimmedLeft, "~~~") {
			inFence = !inFence
			kept = append(kept, rawLine)
			continue
		}
		if inFence || line == "" || line[0] == ' ' || line[0] == '\t' || line[0] == '>' || line[0] == '`' {
			kept = append(kept, rawLine)
			continue
		}
		fields := strings.Fields(line)
		if len(fields) >= 2 && corruptedColumn0DirectivePattern.MatchString(fields[0]) {
			if firstBadToken == "" {
				firstBadToken = fields[0]
			}
			continue
		}
		kept = append(kept, rawLine)
	}
	if firstBadToken == "" {
		return text, ""
	}
	return strings.TrimSpace(strings.Join(kept, "\n")), firstBadToken
}

func disableStreamOnRequest(reqBody map[string]any) ([]byte, bool) {
	if reqBody == nil {
		return nil, false
	}
	clone := make(map[string]any, len(reqBody))
	for k, v := range reqBody {
		if k == "stream_options" {
			continue
		}
		clone[k] = v
	}
	clone["stream"] = false
	encoded, err := json.Marshal(clone)
	if err != nil {
		return nil, false
	}
	return encoded, true
}

func looksLikePartialERTBDirective(text string) bool {
	for _, ln := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		t := strings.TrimSpace(ln)
		if strings.HasPrefix(t, "!call") || strings.HasPrefix(t, "!patch") || strings.HasPrefix(t, "!delta") || strings.HasPrefix(t, "!graph") || strings.HasPrefix(t, "<<<") {
			return true
		}
	}
	return false
}

type normalizedProviderOutput struct {
	TurnProposal           *TurnExecutionProposal
	TurnContractStatus     TurnContractStatus
	TurnContractIssue      string
	ThinkingText           string
	ContentText            string
	ERTBWire               string
	ToolCalls              []ToolCall
	ProtocolError          string
	ProtocolErrors         []ertb.ERTBProtocolError
	RejectedProtocolText   string
	RequestedOutputMode    string
	OrchestratorModeSource string
	ResolvedOutputMode     string
	GatewayModeSource      string
	RawMessage             map[string]any
	ExtractedFromERTB      bool
}

// normalizeProviderModelOutput is the SINGLE canonical metadata normalization and protocol
// classification boundary shared by ALL provider adapters (OpenAI-compatible Chat Completions,
// Gemini Native, Anthropic Messages, and OpenAI Responses).
//
// Invariants enforced:
//  1. Context-aware <turn_contract> normalization runs BEFORE ERTB/Native protocol parsing,
//     handling valid inline, multiline, and fragmented-SSE headers while NEVER stripping tags
//     inside Markdown code fences, inline backticks, blockquotes, !call JSON arguments, or
//     ERTB patch/delta/graph bodies.
//  2. Valid/Malformed/Conflicting <turn_contract> status is preserved explicitly on output so
//     InspectTurnExecutionProposal never loses fail-closed status after stripping.
//  3. Native mode never promotes textual ERTB directives into executable tool calls.
//  4. ERTB mode preserves structured ProtocolErrors alongside formatted ProtocolError and
//     never executes a batch when any protocol error is detected.
func normalizeProviderModelOutput(
	ctx context.Context,
	rawContent string,
	rawThinking string,
	nativeCalls []ToolCall,
	ertbActive bool,
	rawMsg map[string]any,
) normalizedProviderOutput {
	reqOutputMode, orchModeSource := TurnOutputModeFromContext(ctx)
	res := normalizedProviderOutput{
		TurnContractStatus:     TurnContractAbsent,
		ThinkingText:           rawThinking,
		ContentText:            rawContent,
		ToolCalls:              nativeCalls,
		RequestedOutputMode:    reqOutputMode.String(),
		OrchestratorModeSource: orchModeSource,
		ResolvedOutputMode:     reqOutputMode.String(),
		GatewayModeSource:      "native_tool_calls",
		RawMessage:             rawMsg,
	}
	if res.RawMessage == nil {
		res.RawMessage = map[string]any{"role": "assistant"}
	}

	// Step 1: Context-aware <turn_contract> metadata normalization across content & thinking.
	cProp, cClean, cStatus, cReason := inspectTurnContractInText(rawContent)
	tProp, tClean, tStatus, tReason := inspectTurnContractInText(rawThinking)
	res.ContentText = cClean
	res.ThinkingText = tClean

	switch {
	case cStatus == TurnContractMalformed || cStatus == TurnContractConflicting:
		res.TurnContractStatus = cStatus
		res.TurnContractIssue = cReason
	case tStatus == TurnContractMalformed || tStatus == TurnContractConflicting:
		res.TurnContractStatus = tStatus
		res.TurnContractIssue = tReason
	case cStatus == TurnContractValid && tStatus == TurnContractValid:
		if !sameTurnProposalAuthority(cProp, tProp) {
			res.TurnContractStatus = TurnContractConflicting
			res.TurnContractIssue = "conflicting <turn_contract> proposals between reasoning and content"
		} else {
			cp := cloneTurnProposal(cProp)
			res.TurnProposal = &cp
			res.TurnContractStatus = TurnContractValid
		}
	case cStatus == TurnContractValid:
		cp := cloneTurnProposal(cProp)
		res.TurnProposal = &cp
		res.TurnContractStatus = TurnContractValid
	case tStatus == TurnContractValid:
		cp := cloneTurnProposal(tProp)
		res.TurnProposal = &cp
		res.TurnContractStatus = TurnContractValid
	}

	// Step 2: Protocol classification on metadata-normalized content.
	protocolInput := res.ContentText
	hallucinatedResultStripped := false
	var ertbWireLines []string

	if len(res.ToolCalls) == 0 {
		if ertbActive {
			var extractedCalls []ToolCall
			res.ContentText, extractedCalls, ertbWireLines, res.ProtocolError, res.ProtocolErrors, hallucinatedResultStripped, res.ResolvedOutputMode, res.GatewayModeSource =
				extractERTBTextToolCallsAndStructuredErrorsWithMode(res.ContentText, reqOutputMode)
			if hallucinatedResultStripped {
				res.RawMessage["hallucinated_tool_result_stripped"] = true
			}
			res.ToolCalls = extractedCalls
			if len(extractedCalls) > 0 {
				res.ExtractedFromERTB = true
			}
		} else {
			// Native-First Stabilization: Native JSON Tool Calling MUST NEVER invoke the ERTB
			// !call/!patch/!delta/!graph parser or ERTBStreamingGateway.
			// Only detect a pure rogue textual-directive-only output (zero normal prose lines)
			// using a lightweight prefix check so a misbehaving model cannot smuggle textual calls.
			if sanitized, stripped := ertb.StripHallucinatedToolResults(res.ContentText); stripped {
				res.ContentText = sanitized
				hallucinatedResultStripped = true
				res.RawMessage["hallucinated_tool_result_stripped"] = true
			}
			if isPureTextualDirectiveOnly(res.ContentText) {
				res.RejectedProtocolText = res.ContentText
				res.ContentText = ""
				res.ProtocolError = "NATIVE_TOOL_CALL_REQUIRED: textual directive rejected by native transport"
				res.ResolvedOutputMode = ertb.OutputToolDirective.String()
				res.GatewayModeSource = "native_directive_rejected"
			} else {
				res.ContentText = stripBareDirectiveLinesPure(res.ContentText)
				res.ResolvedOutputMode = ertb.OutputAssistantText.String()
				res.GatewayModeSource = "native_final_text"
			}
		}
	} else {
		if sanitized, stripped := ertb.StripHallucinatedToolResults(res.ContentText); stripped {
			res.ContentText = sanitized
			hallucinatedResultStripped = true
			res.RawMessage["hallucinated_tool_result_stripped"] = true
		}
		if ertbActive {
			res.ContentText = stripERTBCallLinesFromChatText(res.ContentText)
		}
		res.ResolvedOutputMode = ertb.OutputToolDirective.String()
		res.GatewayModeSource = "native_tool_calls"
	}

	for i := range res.ToolCalls {
		EnrichToolCallMetadata(&res.ToolCalls[i])
	}
	res.ERTBWire = strings.Join(ertbWireLines, "\n")

	if res.ProtocolError != "" {
		res.RejectedProtocolText = protocolInput
	}

	// Step 3: Canonical RawMessage synchronization.
	res.RawMessage["role"] = "assistant"
	if len(res.ToolCalls) > 0 {
		if res.ExtractedFromERTB || (ertbActive && len(nativeCalls) == 0) {
			if len(ertbWireLines) > 0 {
				res.RawMessage["content"] = strings.Join(ertbWireLines, "\n")
			} else {
				var rebuilt []string
				for _, tc := range res.ToolCalls {
					rebuilt = append(rebuilt, FormatERTBDirectCallLine(tc.Name, tc.Arguments))
				}
				res.RawMessage["content"] = strings.Join(rebuilt, "\n")
			}
			delete(res.RawMessage, "tool_calls")
		} else {
			res.RawMessage["content"] = res.ContentText
			if res.RawMessage["tool_calls"] == nil {
				var openAIToolCalls []map[string]any
				for _, tc := range res.ToolCalls {
					b, _ := json.Marshal(tc.Arguments)
					tcMap := map[string]any{
						"id":   tc.ID,
						"type": "function",
						"function": map[string]any{
							"name":      tc.Name,
							"arguments": string(b),
						},
					}
					if tc.ExtraContent != nil {
						tcMap["extra_content"] = tc.ExtraContent
					}
					openAIToolCalls = append(openAIToolCalls, tcMap)
				}
				res.RawMessage["tool_calls"] = openAIToolCalls
			}
		}
	} else {
		res.RawMessage["content"] = res.ContentText
	}
	if res.ThinkingText != "" {
		res.RawMessage["reasoning_content"] = res.ThinkingText
	}
	return res
}

func extractERTBTextToolCallsAndProtocolErrorsWithMode(text string, reqMode ertb.OutputMode) (cleanText string, calls []ToolCall, wireLines []string, protocolError string, hallucinatedStripped bool, resolvedMode string, modeSource string) {
	cleanText, calls, wireLines, protocolError, _, hallucinatedStripped, resolvedMode, modeSource =
		extractERTBTextToolCallsAndStructuredErrorsWithMode(text, reqMode)
	return
}

func extractERTBTextToolCallsAndStructuredErrorsWithMode(text string, reqMode ertb.OutputMode) (cleanText string, calls []ToolCall, wireLines []string, protocolError string, protocolErrors []ertb.ERTBProtocolError, hallucinatedStripped bool, resolvedMode string, modeSource string) {
	if text == "" {
		return "", nil, nil, "", nil, false, reqMode.String(), "empty_response"
	}
	gw := ertb.NewERTBStreamingGatewayWithMode(reqMode)
	gw.IngestChunk(text)
	gwRes := gw.Finalize()
	cleanText = gwRes.CleanChatText
	wireLines = append(append([]string(nil), gwRes.CanonicalCallLines...), gwRes.CanonicalMultilineBlocks...)
	protocolError = gwRes.FormatProtocolErrors()
	if len(gwRes.ProtocolErrors) > 0 {
		protocolErrors = append(protocolErrors, gwRes.ProtocolErrors...)
	}
	hallucinatedStripped = gwRes.HallucinatedResultStripped
	resolvedMode = gwRes.ResolvedMode.String()
	modeSource = gwRes.ModeDecisionSource

	if len(gwRes.CanonicalCallLines) > 0 {
		env, err := ertb.DecodeERTBUltraUnified(strings.Join(gwRes.CanonicalCallLines, "\n"))
		if err != nil {
			pe := ertb.FormatERTBProtocolError("INVALID_CALL_SYNTAX", "!call", err.Error())
			protocolErrors = append(protocolErrors, pe)
			if protocolError == "" {
				protocolError = pe.FormattedMessage
			} else {
				protocolError += "\n\n" + pe.FormattedMessage
			}
		} else if env != nil {
			for i, dc := range env.DirectCalls {
				calls = append(calls, ToolCall{
					ID:        fmt.Sprintf("ertb_call_%d_%d", time.Now().UnixMilli(), i+1),
					Name:      dc.ToolName,
					Arguments: dc.Arguments,
				})
			}
		}
	}
	if reqMode != ertb.OutputAssistantText && len(calls) == 0 && protocolError == "" {
		if strippedText, badToken := detectAndStripCorruptedColumn0Directives(cleanText); badToken != "" {
			cleanText = strippedText
			pe := ertb.FormatERTBProtocolError(
				"INVALID_DIRECTIVE_PREFIX",
				badToken,
				"corrupted token prefix before ERTB directive at column 0; emit exact lowercase '!call <tool_name>' at column 0 or provide the final natural-language answer without tool directives",
			)
			protocolErrors = append(protocolErrors, pe)
			protocolError = pe.FormattedMessage
			resolvedMode = ertb.OutputToolDirective.String()
			modeSource = "corrupted_column0_directive_prefix"
		}
	}
	return cleanText, calls, wireLines, protocolError, protocolErrors, hallucinatedStripped, resolvedMode, modeSource
}

// stripERTBCallLinesFromChatText phân tách văn bản chat qua ERTBStreamingGateway:
//   - Loại bỏ các dòng lệnh `!call` hợp lệ cũng như các dòng chỉ thị sai (`!콜`, `!gọi`, `typ!call`...) ở ngoài code block.
//   - Giữ nguyên các dòng `!call` nằm bên trong Markdown code block (``` ... ```) hoặc trích dẫn (`> !call ...`) như dữ liệu hiển thị thông thường.
func stripERTBCallLinesFromChatText(text string) string {
	if text == "" {
		return ""
	}
	gw := ertb.NewERTBStreamingGateway()
	gw.IngestChunk(text)
	cleaned, _ := detectAndStripCorruptedColumn0Directives(gw.Finalize().CleanChatText)
	return cleaned
}

// extractTextToolCalls giải mã chỉ thị ERTB-Ultra Unified (`!call`) qua ERTBStreamingGateway.
// Không có định dạng cũ (XML/DSML/Markdown/JSON) nào được chấp nhận; ExactToolID được xác thực bởi Registry của ResearchHarness20.
func extractTextToolCalls(text string, _ ...string) []ToolCall {
	_, calls, _, _, _ := extractERTBTextToolCallsAndProtocolErrors(text)
	return calls
}
