// ============================================================================
// TỆP: internal/agent/providers.go
// MỤC ĐÍCH: Bộ điều hợp giao thức (Provider Adapters) cho Anthropic Messages,
//           Google Gemini Native API và OpenAI Chat Completions, bao gồm chuẩn
//           hóa tin nhắn và khôi phục lỗi định dạng.
// ============================================================================

package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"ttgide/internal/agent/billing"
	"ttgide/internal/agent/catalog"
	"ttgide/internal/agent/ertb"
	"ttgide/internal/agent/media"
	"ttgide/internal/agent/stream"
)

// =============================================================================
// AI MODEL PROVIDERS, REGISTRY & RESPONSE PARSERS
// =============================================================================

// -----------------------------------------------------------------------------
// Section: provider_registry.go
// -----------------------------------------------------------------------------

// modelProvider is the Go SDK boundary for provider-specific request/stream
// protocols. AgentRuntime owns orchestration; adapters only translate I/O.
// [modelProvider] Giao diện (interface) định nghĩa hợp đồng phương thức cho Model AI nhà cung cấp AI (Provider) (internal/agent/providers.go).
type modelProvider interface {
	Name() string
	Supports(AgentRuntimeConfig) bool
	Complete(context.Context, AgentRuntimeConfig, string, []map[string]any, []map[string]any, bool, modelCallbacks) (*ParsedModelOutput, error)
}

type modelLogicalCallState struct {
	logicalRequestID string
	rootTaskID       string
	sessionID        string
	parentSessionID  string
	childTaskID      string
	callerRole       string
	transport        string
	acc              *UsageAccumulator
	emit             func(string, string, any)
	attemptSeq       atomic.Int32
}

// [modelCallbacks] Cấu trúc dữ liệu (struct) biểu diễn Model AI callbacks (internal/agent/providers.go).
type modelCallbacks struct {
	Emit             func(string, string, any)
	ActiveSessionID  string
	FallbackFilePath []string
	Logical          *modelLogicalCallState
}

func resolveCallerRoleForUsage(usageAttr UsageAttribution, sessionID string) string {
	if r := strings.TrimSpace(usageAttr.CallerRole); r != "" {
		return r
	}
	switch {
	case strings.HasSuffix(sessionID, "_background_review"):
		return "background_review"
	case strings.Contains(sessionID, "_sub_"):
		return "subagent"
	case strings.HasPrefix(sessionID, "sess_assistant_"):
		return "coding_agent"
	case strings.HasPrefix(sessionID, "asst_"):
		return "assistant"
	default:
		return "other"
	}
}

func newModelLogicalCallState(ctx context.Context, sessionID string, cfg AgentRuntimeConfig, acc *UsageAccumulator, emit func(string, string, any)) *modelLogicalCallState {
	usageAttr := UsageAttributionFromContext(ctx)
	rootTaskID := strings.TrimSpace(usageAttr.RootTaskID)
	if rootTaskID == "" {
		if usageAttr.ParentSessionID != "" {
			rootTaskID = usageAttr.ParentSessionID
		} else {
			rootTaskID = sessionID
		}
	}
	return &modelLogicalCallState{
		logicalRequestID: fmt.Sprintf("lreq_%d_%d", time.Now().UnixNano(), usageCorrelationSeq.Add(1)),
		rootTaskID:       rootTaskID,
		sessionID:        sessionID,
		parentSessionID:  usageAttr.ParentSessionID,
		childTaskID:      usageAttr.ChildTaskID,
		callerRole:       resolveCallerRoleForUsage(usageAttr, sessionID),
		transport:        cfg.ERTBToolTransport,
		acc:              acc,
		emit:             emit,
	}
}

func ensureModelLogicalCallState(ctx context.Context, sessionID string, cfg AgentRuntimeConfig, callbacks *modelCallbacks) *modelLogicalCallState {
	if callbacks.Logical != nil {
		return callbacks.Logical
	}
	st := newModelLogicalCallState(ctx, sessionID, cfg, nil, callbacks.Emit)
	callbacks.Logical = st
	return st
}

func encodedJSONStringContentLen(s string) int {
	if len(s) == 0 {
		return 0
	}
	encoded, err := json.Marshal(s)
	if err != nil || len(encoded) < 2 {
		return len(s)
	}
	return len(encoded) - 2
}

func extractDataURIBase64Payload(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	lower := strings.ToLower(trimmed)
	if !strings.HasPrefix(lower, "data:") {
		return "", false
	}
	header, data, ok := strings.Cut(trimmed, ",")
	if !ok || len(data) == 0 {
		return "", false
	}
	lowerHeader := strings.ToLower(header)
	if !strings.Contains(lowerHeader, ";base64") {
		return "", false
	}
	if !strings.HasPrefix(lowerHeader, "data:image/") &&
		!strings.HasPrefix(lowerHeader, "data:audio/") &&
		!strings.HasPrefix(lowerHeader, "data:video/") &&
		!strings.HasPrefix(lowerHeader, "data:application/pdf") {
		return "", false
	}
	return data, true
}

func isSupportedWireMediaMIME(mime string) bool {
	m := strings.ToLower(strings.TrimSpace(mime))
	if idx := strings.IndexByte(m, ';'); idx >= 0 {
		m = strings.TrimSpace(m[:idx])
	}
	return strings.HasPrefix(m, "image/") ||
		strings.HasPrefix(m, "audio/") ||
		strings.HasPrefix(m, "video/") ||
		m == "application/pdf"
}

func looksLikeBase64Payload(s string) bool {
	trimmed := strings.TrimSpace(s)
	if len(trimmed) == 0 {
		return false
	}
	for i := 0; i < len(trimmed); i++ {
		c := trimmed[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') ||
			c == '+' || c == '/' || c == '=' || c == '-' || c == '_' || c == '\r' || c == '\n' {
			continue
		}
		return false
	}
	return true
}

func hasJSONSchemaKeywords(m map[string]any) bool {
	for _, k := range []string{"properties", "items", "required", "$schema", "$ref", "example", "examples", "additionalProperties", "oneOf", "anyOf", "allOf"} {
		if _, exists := m[k]; exists {
			return true
		}
	}
	return false
}

// extractProtocolEnvelopeMedia inspects ONLY canonical multimodal content positions at the top-level
// provider request envelope (Gemini contents, Anthropic/OpenAI user messages, OpenAI Responses user input).
// It NEVER traverses tools, functionDeclarations, JSON Schema examples/defaults, structured output schemas,
// assistant tool_calls/tool_use arguments, tool/function_call_output results, or arbitrary JSON objects.
func extractProtocolEnvelopeMedia(root map[string]any) (excludedBytes int, imageCount int) {
	if root == nil || hasJSONSchemaKeywords(root) {
		return 0, 0
	}

	// 1. Gemini Native envelope: root["contents"][i]["parts"][j]["inlineData" | "inline_data"]
	if rawContents, ok := root["contents"].([]any); ok {
		for _, rawTurn := range rawContents {
			turn, ok := rawTurn.(map[string]any)
			if !ok || hasJSONSchemaKeywords(turn) {
				continue
			}
			role, _ := turn["role"].(string)
			cleanRole := strings.ToLower(strings.TrimSpace(role))
			if cleanRole != "" && cleanRole != "user" {
				continue
			}
			parts, ok := turn["parts"].([]any)
			if !ok {
				continue
			}
			for _, rawPart := range parts {
				part, ok := rawPart.(map[string]any)
				if !ok || hasJSONSchemaKeywords(part) {
					continue
				}
				if _, isFC := part["functionCall"]; isFC {
					continue
				}
				if _, isFR := part["functionResponse"]; isFR {
					continue
				}
				if _, hasType := part["type"]; hasType {
					continue
				}
				for _, inlineKey := range []string{"inlineData", "inline_data"} {
					inner, ok := part[inlineKey].(map[string]any)
					if !ok || hasJSONSchemaKeywords(inner) {
						continue
					}
					mimeStr, _ := inner["mimeType"].(string)
					if mimeStr == "" {
						mimeStr, _ = inner["mime_type"].(string)
					}
					dataStr, okData := inner["data"].(string)
					if okData && isSupportedWireMediaMIME(mimeStr) && looksLikeBase64Payload(dataStr) {
						excludedBytes += encodedJSONStringContentLen(dataStr)
						imageCount++
						break
					}
				}
			}
		}
	}

	// 2. OpenAI Chat Completions & Anthropic Messages envelope: root["messages"][i] (role == "user")
	if rawMessages, ok := root["messages"].([]any); ok {
		for _, rawMsg := range rawMessages {
			msg, ok := rawMsg.(map[string]any)
			if !ok || hasJSONSchemaKeywords(msg) {
				continue
			}
			role, _ := msg["role"].(string)
			if !strings.EqualFold(strings.TrimSpace(role), "user") {
				continue
			}
			contentBlocks, ok := msg["content"].([]any)
			if !ok {
				continue
			}
			for _, rawBlock := range contentBlocks {
				block, ok := rawBlock.(map[string]any)
				if !ok || hasJSONSchemaKeywords(block) {
					continue
				}
				blockType, _ := block["type"].(string)
				switch blockType {
				case "image":
					src, ok := block["source"].(map[string]any)
					if !ok || hasJSONSchemaKeywords(src) {
						continue
					}
					srcType, _ := src["type"].(string)
					mediaType, _ := src["media_type"].(string)
					dataStr, okData := src["data"].(string)
					if srcType == "base64" && isSupportedWireMediaMIME(mediaType) && okData && looksLikeBase64Payload(dataStr) {
						excludedBytes += encodedJSONStringContentLen(dataStr)
						imageCount++
					}
				case "image_url", "input_image":
					var urlStr string
					if imgObj, ok := block["image_url"].(map[string]any); ok {
						urlStr, _ = imgObj["url"].(string)
					} else if directStr, ok := block["image_url"].(string); ok {
						urlStr = directStr
					}
					if b64Part, ok := extractDataURIBase64Payload(urlStr); ok && looksLikeBase64Payload(b64Part) {
						excludedBytes += encodedJSONStringContentLen(b64Part)
						imageCount++
					}
				}
			}
		}
	}

	// 3. OpenAI Responses envelope: root["input"][i] (type == ""|"message" && role == "user")
	if rawInputs, ok := root["input"].([]any); ok {
		for _, rawItem := range rawInputs {
			item, ok := rawItem.(map[string]any)
			if !ok || hasJSONSchemaKeywords(item) {
				continue
			}
			itemType, _ := item["type"].(string)
			if itemType != "" && itemType != "message" {
				continue
			}
			role, _ := item["role"].(string)
			if !strings.EqualFold(strings.TrimSpace(role), "user") {
				continue
			}
			contentParts, ok := item["content"].([]any)
			if !ok {
				continue
			}
			for _, rawPart := range contentParts {
				part, ok := rawPart.(map[string]any)
				if !ok || hasJSONSchemaKeywords(part) {
					continue
				}
				partType, _ := part["type"].(string)
				if partType != "input_image" && partType != "image_url" {
					continue
				}
				var urlStr string
				if imgObj, ok := part["image_url"].(map[string]any); ok {
					urlStr, _ = imgObj["url"].(string)
				} else if directStr, ok := part["image_url"].(string); ok {
					urlStr = directStr
				}
				if b64Part, ok := extractDataURIBase64Payload(urlStr); ok && looksLikeBase64Payload(b64Part) {
					excludedBytes += encodedJSONStringContentLen(b64Part)
					imageCount++
				}
			}
		}
	}

	return excludedBytes, imageCount
}

func measureWirePayloadMedia(payload []byte) (nonMediaBytes int, detectedImages int) {
	total := len(payload)
	if total == 0 {
		return 0, 0
	}
	var root any
	dec := json.NewDecoder(bytes.NewReader(payload))
	dec.UseNumber()
	if err := dec.Decode(&root); err != nil {
		return total, 0
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return total, 0
	}
	rootMap, ok := root.(map[string]any)
	if !ok {
		return total, 0
	}
	excluded, imgs := extractProtocolEnvelopeMedia(rootMap)
	rem := total - excluded
	if rem < 1 {
		rem = 1
	}
	return rem, imgs
}

// nonImageWireTextBytes structurally parses serialized JSON wire payloads and excludes ONLY
// genuine multimodal base64 media payloads (Gemini inlineData, Anthropic base64 image source,
// OpenAI image_url/input_image data URIs), never double-subtracting an image and never stripping
// ordinary JSON/tool-argument fields named "data" or prompt text resembling base64 markers.
func nonImageWireTextBytes(payload []byte) int {
	textBytes, _ := measureWirePayloadMedia(payload)
	return textBytes
}

func estimateWireReasoningAllowance(cfg AgentRuntimeConfig, payload []byte) int64 {
	level := strings.ToLower(strings.TrimSpace(ResolveConfiguredEffort(cfg.Model)))
	switch level {
	case "low", "minimal":
		return 512
	case "medium":
		return 2048
	case "high", "max":
		return 4096
	}
	if bytes.Contains(payload, []byte(`"thinking":{"type":"adaptive"`)) || bytes.Contains(payload, []byte(`"includeThoughts":true`)) {
		return 1024
	}
	return 0
}

const wireImageTokenEstimate = 1024

func estimateWireAttemptBudget(cfg AgentRuntimeConfig, payload []byte, imageCount int, outputLimit int) (estInput, estOutput, estReasoning, reserveTotal int64) {
	textBytes, wireImages := measureWirePayloadMedia(payload)
	if wireImages > imageCount {
		imageCount = wireImages
	}
	estInput = int64((textBytes+3)/4) + 32 + int64(imageCount)*wireImageTokenEstimate
	if estInput < 32 {
		estInput = 32
	}
	if outputLimit > 0 {
		estOutput = int64(outputLimit)
	}
	estReasoning = estimateWireReasoningAllowance(cfg, payload)
	reserveTotal = estInput + estOutput + estReasoning
	return estInput, estOutput, estReasoning, reserveTotal
}

// isPreDispatchAttemptBlock reports whether an HTTP attempt failed BEFORE any physical network
// dispatch occurred. Never uses error-message substrings to override dispatched=true.
func isPreDispatchAttemptBlock(dispatched bool, _ error) bool {
	return !dispatched
}

func isRedirectPolicyBlockError(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "MODEL_INFERENCE_REDIRECT_BLOCKED") ||
		strings.Contains(msg, "MODEL_CROSS_ORIGIN_REDIRECT_BLOCKED") ||
		strings.Contains(msg, "MODEL_REDIRECT_SCHEME_DOWNGRADE_BLOCKED") ||
		strings.Contains(msg, "MODEL_REDIRECT_LIMIT_EXCEEDED") ||
		strings.Contains(msg, "MODEL_REDIRECT_INVALID_TARGET")
}

// isProvenNoInferenceHTTPStatus checks status codes eligible for pre-inference rejection when paired
// with body verification in isProvenNoInferenceHTTPResponse.
func isProvenNoInferenceHTTPStatus(statusCode int) bool {
	switch statusCode {
	case http.StatusBadRequest,
		http.StatusUnauthorized,
		http.StatusForbidden,
		http.StatusNotFound,
		http.StatusMethodNotAllowed,
		http.StatusRequestEntityTooLarge,
		http.StatusUnsupportedMediaType,
		http.StatusUnprocessableEntity,
		http.StatusTooManyRequests:
		return true
	default:
		return false
	}
}

// isProvenNoInferenceHTTPResponse returns true ONLY when transport/provider evidence confirms a pre-inference
// gate rejection rather than an arbitrary reverse-proxy HTML page or ambiguous upstream crash.
func isProvenNoInferenceHTTPResponse(statusCode int, rawBody []byte) bool {
	if !isProvenNoInferenceHTTPStatus(statusCode) {
		return false
	}
	trimmed := bytes.TrimSpace(rawBody)
	lower := bytes.ToLower(trimmed)
	if bytes.Contains(lower, []byte("<html")) || bytes.Contains(lower, []byte("<!doctype")) {
		return false
	}
	switch statusCode {
	case http.StatusUnauthorized,
		http.StatusForbidden,
		http.StatusNotFound,
		http.StatusMethodNotAllowed,
		http.StatusRequestEntityTooLarge,
		http.StatusUnsupportedMediaType:
		return true
	case http.StatusBadRequest,
		http.StatusUnprocessableEntity,
		http.StatusTooManyRequests:
		if len(trimmed) == 0 {
			return true
		}
		if trimmed[0] != '{' || !json.Valid(trimmed) {
			return false
		}
		if bytes.Contains(lower, []byte("upstream worker failed")) ||
			bytes.Contains(lower, []byte("bad gateway")) ||
			bytes.Contains(lower, []byte("gateway timeout")) {
			return false
		}
		return true
	default:
		return false
	}
}

func isPureTCPConnectFailure(err error) bool {
	if err == nil {
		return false
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) && opErr.Op == "dial" {
		return true
	}
	lower := strings.ToLower(err.Error())
	return strings.Contains(lower, "connection refused") || strings.Contains(lower, "actively refused") || strings.Contains(lower, "no connection could be made")
}

type parsedWireUsage struct {
	PromptTokens       int
	CompletionTokens   int
	TotalTokens        int
	CachedTokens       int
	ReasoningTokens    int
	HasConfirmedInput  bool
	HasConfirmedOutput bool
	HasConfirmedTotal  bool
	Partial            bool
}

func decodeNonNegativeIntField(m map[string]any, key string) (val int, present bool, valid bool) {
	raw, exists := m[key]
	if !exists || raw == nil {
		return 0, false, true
	}
	switch v := raw.(type) {
	case json.Number:
		n, err := v.Int64()
		if err != nil || n < 0 {
			return 0, true, false
		}
		return int(n), true, true
	case float64:
		if v < 0 || float64(int64(v)) != v {
			return 0, true, false
		}
		return int(v), true, true
	case int:
		if v < 0 {
			return 0, true, false
		}
		return v, true, true
	case int64:
		if v < 0 {
			return 0, true, false
		}
		return int(v), true, true
	default:
		return 0, true, false
	}
}

// inspectBodyUsagePayload parses OpenAI/Anthropic ("usage") or Gemini ("usageMetadata") token usage
// from a JSON response/error/SSE chunk without conflating missing fields with explicit 0.
// Returns (u, ok=true, malformed=false) when valid complete or partial usage is present;
// (zero, ok=false, malformed=true) when negative/non-integer/inconsistent usage is present;
// (zero, ok=false, malformed=false) when no usage object or fields exist.
func inspectBodyUsagePayload(raw []byte) (parsedWireUsage, bool, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' || !bytes.Contains(trimmed, []byte("usage")) {
		return parsedWireUsage{}, false, false
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var root map[string]any
	if err := dec.Decode(&root); err != nil || root == nil {
		return parsedWireUsage{}, false, false
	}

	// 1. OpenAI / Anthropic "usage" envelope (or nested response.usage)
	var rawUsageVal any
	var hasUsageKey bool
	if v, exists := root["usage"]; exists && v != nil {
		rawUsageVal = v
		hasUsageKey = true
	} else if respObj, ok := root["response"].(map[string]any); ok {
		if v, exists := respObj["usage"]; exists && v != nil {
			rawUsageVal = v
			hasUsageKey = true
		}
	} else if msgObj, ok := root["message"].(map[string]any); ok {
		if v, exists := msgObj["usage"]; exists && v != nil {
			rawUsageVal = v
			hasUsageKey = true
		}
	}

	if hasUsageKey {
		uMap, ok := rawUsageVal.(map[string]any)
		if !ok {
			return parsedWireUsage{}, false, true
		}
		pt, hasPT, okPT := decodeNonNegativeIntField(uMap, "prompt_tokens")
		it, hasIT, okIT := decodeNonNegativeIntField(uMap, "input_tokens")
		ct, hasCT, okCT := decodeNonNegativeIntField(uMap, "completion_tokens")
		ot, hasOT, okOT := decodeNonNegativeIntField(uMap, "output_tokens")
		tt, hasTT, okTT := decodeNonNegativeIntField(uMap, "total_tokens")
		cacheRead, hasCR, okCR := decodeNonNegativeIntField(uMap, "cache_read_input_tokens")
		cacheCreate, hasCC, okCC := decodeNonNegativeIntField(uMap, "cache_creation_input_tokens")
		if !okPT || !okIT || !okCT || !okOT || !okTT || !okCR || !okCC {
			return parsedWireUsage{}, false, true
		}

		cached := 0
		if hasCR {
			cached = cacheRead
		}
		if ptd, ok := uMap["prompt_tokens_details"].(map[string]any); ok {
			cTok, hasC, okC := decodeNonNegativeIntField(ptd, "cached_tokens")
			if !okC {
				return parsedWireUsage{}, false, true
			}
			if hasC {
				cached = cTok
			}
		}
		if itd, ok := uMap["input_tokens_details"].(map[string]any); ok {
			cTok, hasC, okC := decodeNonNegativeIntField(itd, "cached_tokens")
			if !okC {
				return parsedWireUsage{}, false, true
			}
			if hasC {
				cached = cTok
			}
		}

		reasoning := 0
		if ctd, ok := uMap["completion_tokens_details"].(map[string]any); ok {
			rTok, hasR, okR := decodeNonNegativeIntField(ctd, "reasoning_tokens")
			if !okR {
				return parsedWireUsage{}, false, true
			}
			if hasR {
				reasoning = rTok
			}
		}
		if otd, ok := uMap["output_tokens_details"].(map[string]any); ok {
			rTok, hasR, okR := decodeNonNegativeIntField(otd, "reasoning_tokens")
			if !okR {
				return parsedWireUsage{}, false, true
			}
			if hasR {
				reasoning = rTok
			}
		}

		hasInput := hasPT || hasIT
		inputVal := 0
		if hasPT {
			inputVal = pt
		} else if hasIT {
			inputVal = it + cacheRead + cacheCreate
		} else if hasCR || hasCC {
			hasInput = true
			inputVal = cacheRead + cacheCreate
		}

		hasOutput := hasCT || hasOT
		outputVal := 0
		if hasCT {
			outputVal = ct
		} else if hasOT {
			outputVal = ot
		}

		if !hasInput && !hasOutput && !hasTT {
			return parsedWireUsage{}, false, false
		}
		if hasTT {
			if tt < inputVal+outputVal {
				return parsedWireUsage{}, false, true
			}
			if hasInput && !hasOutput {
				outputVal = tt - inputVal
				hasOutput = true
			} else if !hasInput && hasOutput {
				inputVal = tt - outputVal
				hasInput = true
			}
			return parsedWireUsage{
				PromptTokens:       inputVal,
				CompletionTokens:   outputVal,
				TotalTokens:        tt,
				CachedTokens:       cached,
				ReasoningTokens:    reasoning,
				HasConfirmedInput:  hasInput,
				HasConfirmedOutput: hasOutput,
				HasConfirmedTotal:  true,
				Partial:            false,
			}, true, false
		}

		if hasInput && hasOutput {
			return parsedWireUsage{
				PromptTokens:       inputVal,
				CompletionTokens:   outputVal,
				TotalTokens:        inputVal + outputVal,
				CachedTokens:       cached,
				ReasoningTokens:    reasoning,
				HasConfirmedInput:  true,
				HasConfirmedOutput: true,
				HasConfirmedTotal:  true,
				Partial:            false,
			}, true, false
		}

		// Partial usage: either input-only or output-only (missing field is NOT assumed to be 0!).
		return parsedWireUsage{
			PromptTokens:       inputVal,
			CompletionTokens:   outputVal,
			TotalTokens:        inputVal + outputVal,
			CachedTokens:       cached,
			ReasoningTokens:    reasoning,
			HasConfirmedInput:  hasInput,
			HasConfirmedOutput: hasOutput,
			HasConfirmedTotal:  false,
			Partial:            true,
		}, true, false
	}

	// 2. Gemini "usageMetadata" envelope
	if rawMeta, exists := root["usageMetadata"]; exists && rawMeta != nil {
		mMap, ok := rawMeta.(map[string]any)
		if !ok {
			return parsedWireUsage{}, false, true
		}
		pt, hasPT, okPT := decodeNonNegativeIntField(mMap, "promptTokenCount")
		ct, hasCT, okCT := decodeNonNegativeIntField(mMap, "candidatesTokenCount")
		th, hasTH, okTH := decodeNonNegativeIntField(mMap, "thoughtsTokenCount")
		tt, hasTT, okTT := decodeNonNegativeIntField(mMap, "totalTokenCount")
		ca, _, okCA := decodeNonNegativeIntField(mMap, "cachedContentTokenCount")
		if !okPT || !okCT || !okTH || !okTT || !okCA {
			return parsedWireUsage{}, false, true
		}
		if !hasPT && !hasCT && !hasTH && !hasTT {
			return parsedWireUsage{}, false, false
		}
		outVal := ct + th
		hasOut := hasCT || hasTH
		if hasTT {
			if tt < pt+outVal {
				return parsedWireUsage{}, false, true
			}
			if hasPT && !hasOut {
				outVal = tt - pt
				hasOut = true
			} else if !hasPT && hasOut {
				pt = tt - outVal
				hasPT = true
			}
			return parsedWireUsage{
				PromptTokens:       pt,
				CompletionTokens:   outVal,
				TotalTokens:        tt,
				CachedTokens:       ca,
				ReasoningTokens:    th,
				HasConfirmedInput:  hasPT,
				HasConfirmedOutput: hasOut,
				HasConfirmedTotal:  true,
				Partial:            false,
			}, true, false
		}
		if hasPT && hasOut {
			return parsedWireUsage{
				PromptTokens:       pt,
				CompletionTokens:   outVal,
				TotalTokens:        pt + outVal,
				CachedTokens:       ca,
				ReasoningTokens:    th,
				HasConfirmedInput:  true,
				HasConfirmedOutput: true,
				HasConfirmedTotal:  true,
				Partial:            false,
			}, true, false
		}
		return parsedWireUsage{
			PromptTokens:       pt,
			CompletionTokens:   outVal,
			TotalTokens:        pt + outVal,
			CachedTokens:       ca,
			ReasoningTokens:    th,
			HasConfirmedInput:  hasPT,
			HasConfirmedOutput: hasOut,
			HasConfirmedTotal:  false,
			Partial:            true,
		}, true, false
	}

	return parsedWireUsage{}, false, false
}

func parseBodyUsageDetailed(raw []byte) (parsedWireUsage, bool) {
	u, ok, _ := inspectBodyUsagePayload(raw)
	return u, ok
}

func parseErrorBodyUsage(raw []byte) (ModelUsage, bool) {
	u, ok := parseBodyUsageDetailed(raw)
	if !ok {
		return ModelUsage{}, false
	}
	return ModelUsage{
		UsageProvided:    !u.Partial,
		PromptTokens:     u.PromptTokens,
		CompletionTokens: u.CompletionTokens,
		CachedTokens:     u.CachedTokens,
		ReasoningTokens:  u.ReasoningTokens,
		TotalTokens:      u.TotalTokens,
	}, true
}

func nonOverlappingPartialUncertainty(hasInput, hasOutput bool, estInput, estOutput, estReasoning, minStreamedOut int64) int64 {
	var unconfirmed int64
	switch {
	case hasInput && !hasOutput:
		unconfirmed = max(minStreamedOut, estOutput+estReasoning)
	case hasOutput && !hasInput:
		unconfirmed = estInput + estReasoning
	default:
		unconfirmed = max(minStreamedOut, estOutput+estReasoning)
	}
	if unconfirmed < 16 {
		unconfirmed = 16
	}
	return unconfirmed
}

// classifyAttemptBodyUsage reconciles an HTTP response/error body into confirmed complete, confirmed partial,
// proven-no-inference, or conservative full-allowance unknown usage (shared by modelHTTPAttempt & CallGenerationData).
func classifyAttemptBodyUsage(baseRec UsageRecord, statusCode int, rawBody []byte, estInput, estOutput, estReasoning, reserveTokens int64) (rec UsageRecord, limiterTokens int64, countLimiterTokens bool) {
	rec = baseRec
	u, ok, malformed := inspectBodyUsagePayload(rawBody)
	if ok && !u.Partial {
		rec.UsageProvided = true
		rec.PartialUsage = false
		rec.UsageState = billing.UsageStateConfirmedComplete
		rec.InputTokens = u.PromptTokens
		rec.OutputTokens = u.CompletionTokens
		rec.CachedTokens = u.CachedTokens
		rec.ReasoningTokens = u.ReasoningTokens
		rec.TotalTokens = u.TotalTokens
		rec.UncertainTokens = 0
		rec.ReconciliationStatus = billing.ReconcileConfirmed
		return rec, int64(rec.TotalTokens), true
	}
	if ok && u.Partial {
		uncertain := nonOverlappingPartialUncertainty(u.HasConfirmedInput, u.HasConfirmedOutput, estInput, estOutput, estReasoning, 0)
		rec.UsageProvided = true
		rec.PartialUsage = true
		rec.UsageState = billing.UsageStateConfirmedPartial
		rec.InputTokens = u.PromptTokens
		rec.OutputTokens = u.CompletionTokens
		rec.CachedTokens = u.CachedTokens
		rec.ReasoningTokens = u.ReasoningTokens
		rec.TotalTokens = u.TotalTokens
		rec.UncertainTokens = uncertain
		if u.HasConfirmedInput && !u.HasConfirmedOutput {
			rec.UncertaintyReason = "partial_usage_input_confirmed_output_unknown"
		} else if u.HasConfirmedOutput && !u.HasConfirmedInput {
			rec.UncertaintyReason = "partial_usage_output_confirmed_input_unknown"
		} else {
			rec.UncertaintyReason = "partial_provider_usage"
		}
		rec.ReconciliationStatus = billing.ReconcileConfirmedPartial
		return rec, int64(rec.TotalTokens) + uncertain, true
	}
	if !malformed && statusCode >= 400 && isProvenNoInferenceHTTPResponse(statusCode, rawBody) {
		rec.UsageProvided = false
		rec.PartialUsage = false
		rec.UncertainTokens = 0
		rec.UsageState = billing.UsageStateProvenNoInference
		rec.ReconciliationStatus = billing.ReconcileHTTPErrorReleased
		return rec, 0, false
	}
	// Ambiguous upstream outcome (e.g. HTTP 408/500/502/503/504, HTML gateway error, or malformed usage):
	// retain full unconfirmed input + output + reasoning allowance (never drop output allowance on 503!).
	uncertain := max(reserveTokens, estInput+estOutput+estReasoning)
	if uncertain < 16 {
		uncertain = 16
	}
	rec.UsageProvided = false
	rec.PartialUsage = false
	rec.UncertainTokens = uncertain
	rec.UsageState = billing.UsageStateUnknownUsage
	if malformed {
		rec.UncertaintyReason = fmt.Sprintf("http_%d_malformed_provider_usage", statusCode)
	} else {
		rec.UncertaintyReason = fmt.Sprintf("http_%d_upstream_outcome_unknown", statusCode)
	}
	rec.ReconciliationStatus = billing.ReconcileUnknownUsage
	return rec, uncertain, true
}

type streamAttemptCapture struct {
	ProviderResponseID string
	Usage              ModelUsage
	PartialUsage       bool
	HasConfirmedInput  bool
	HasConfirmedOutput bool
	OutputBytes        int
	StreamInterrupted  bool
}

type modelHTTPAttempt struct {
	logical       *modelLogicalCallState
	cfg           AgentRuntimeConfig
	provider      string
	scope         providerQuotaScope
	lease         *providerLimiterLease
	resID         string
	callBudget    *ModelCallBudget
	corrID        string
	attemptNum    int
	estInput      int64
	estOutput     int64
	estReasoning  int64
	reserveTokens int64
	startedAt     time.Time
	dispatchState *modelAttemptDispatchState
	resp          *http.Response
	rawBody       io.ReadCloser
	diagnostic    *diagnosticResponseBody
	closeOnce     sync.Once
	finalizeOnce  sync.Once
}

func (a *modelHTTPAttempt) settleCallBudget(settledTokens int64) {
	if a.callBudget != nil {
		a.callBudget.settleAttempt(a.reserveTokens, settledTokens)
	}
}

type trackedAttemptBody struct {
	attempt *modelHTTPAttempt
}

func (b *trackedAttemptBody) Read(p []byte) (int, error) {
	n, err := b.attempt.rawBody.Read(p)
	if b.attempt.diagnostic != nil {
		b.attempt.diagnostic.record(p[:n])
	}
	return n, err
}

func (b *trackedAttemptBody) Close() error {
	err := b.attempt.closeRawBody()
	// Safety net: if caller closes resp.Body without calling FinishHTTPError or FinishResponse,
	// reconcile any open reservation and release the limiter slot immediately.
	b.attempt.ensureFinalizedOnAbandonedBody()
	return err
}

func (a *modelHTTPAttempt) closeRawBody() error {
	var err error
	a.closeOnce.Do(func() {
		if a.rawBody != nil {
			err = a.rawBody.Close()
		}
		if a.diagnostic != nil {
			appendForensicDiagnostic(a.cfg.WorkspaceRoot, a.logical.sessionID, "provider_response_body", map[string]any{
				"provider": a.provider, "model": a.cfg.Model, "correlation_id": a.corrID,
				"http_status": a.resp.StatusCode, "body": a.diagnostic.snapshot(a.cfg.APIKey),
			})
		}
	})
	return err
}

func (a *modelHTTPAttempt) releaseAttemptLease(actualTokens int64, countTokens bool) {
	if a.dispatchState != nil {
		if a.dispatchState.releaseActiveLease(actualTokens, countTokens) {
			return
		}
		if countTokens && actualTokens > 0 {
			globalProviderLimiter.ObserveUsageScope(a.scope, actualTokens)
		}
		return
	}
	if a.lease != nil {
		a.lease.Release(actualTokens, countTokens)
	}
}

func (a *modelHTTPAttempt) redirectCount() int {
	if a.dispatchState == nil {
		return 0
	}
	redirects := int(a.dispatchState.redirectCount.Load())
	hops := int(a.dispatchState.hops.Load())
	if hops > 1 && hops-1 > redirects {
		redirects = hops - 1
	}
	return redirects
}

func (a *modelHTTPAttempt) recordToAccumulator(rec UsageRecord) {
	if a.logical == nil || a.logical.acc == nil {
		return
	}
	cost, recorded := a.logical.acc.RecordEventWithReservation(rec, a.resID)
	if recorded && a.logical.emit != nil {
		a.logical.emit("model_usage_recorded", a.logical.sessionID, map[string]any{
			"logical_request_id":    rec.LogicalRequestID,
			"correlation_id":        rec.CorrelationID,
			"provider_response_id":  rec.ProviderResponseID,
			"root_task_id":          rec.RootTaskID,
			"caller_role":           rec.CallerRole,
			"attempt":               rec.Attempt,
			"physical_hops":         rec.PhysicalHops,
			"admitted_hops":         rec.AdmittedHops,
			"redirect_count":        rec.RedirectCount,
			"http_status":           rec.HTTPStatus,
			"model":                 rec.Model,
			"usage_provided":        rec.UsageProvided,
			"input_tokens":          rec.InputTokens,
			"output_tokens":         rec.OutputTokens,
			"cached_tokens":         rec.CachedTokens,
			"reasoning_tokens":      rec.ReasoningTokens,
			"uncertain_tokens":      rec.UncertainTokens,
			"reconciliation_status": rec.ReconciliationStatus,
			"cost_usd":              cost,
		})
	}
}

func (a *modelHTTPAttempt) baseUsageRecord(httpStatus int, providerRespID string) UsageRecord {
	return UsageRecord{
		LogicalRequestID:         a.logical.logicalRequestID,
		CorrelationID:            a.corrID,
		ProviderResponseID:       providerRespID,
		RootTaskID:               a.logical.rootTaskID,
		ParentSessionID:          a.logical.parentSessionID,
		SessionID:                a.logical.sessionID,
		ChildTaskID:              a.logical.childTaskID,
		CallerRole:               a.logical.callerRole,
		Model:                    a.cfg.Model,
		Provider:                 a.provider,
		Transport:                a.logical.transport,
		Attempt:                  a.attemptNum,
		HTTPStatus:               httpStatus,
		RedirectCount:            a.redirectCount(),
		PhysicalHops:             a.dispatchState.physicalHopsCount(),
		AdmittedHops:             a.dispatchState.admittedHopsCount(),
		LatencyMs:                time.Since(a.startedAt).Milliseconds(),
		EstimatedInputTokens:     int(a.estInput),
		ReservedTokens:           int(a.reserveTokens),
		ReservedOutputTokens:     int(a.estOutput),
		ReasoningAllowanceTokens: int(a.estReasoning),
	}
}

func (a *modelHTTPAttempt) ensureFinalizedOnAbandonedBody() {
	a.finalizeOnce.Do(func() {
		status := 0
		provID := ""
		if a.resp != nil {
			status = a.resp.StatusCode
			provID = extractProviderResponseID(a.resp)
		}
		rec := a.baseUsageRecord(status, provID)
		if status == http.StatusUnauthorized || status == http.StatusForbidden || status == http.StatusNotFound ||
			status == http.StatusMethodNotAllowed || status == http.StatusRequestEntityTooLarge || status == http.StatusUnsupportedMediaType {
			rec.UsageState = billing.UsageStateProvenNoInference
			rec.ReconciliationStatus = billing.ReconcileHTTPErrorReleased
			a.recordToAccumulator(rec)
			a.settleCallBudget(0)
			a.releaseAttemptLease(0, false)
			return
		}
		// Abandoned error or stream body without reading final usage: retain full unconfirmed allowance
		// (input + output + reasoning) rather than dropping output allowance.
		uncertain := max(a.reserveTokens, a.estInput+a.estOutput+a.estReasoning)
		if uncertain < 16 {
			uncertain = 16
		}
		rec.UncertainTokens = uncertain
		rec.UsageState = billing.UsageStateUnknownUsage
		if status >= 400 {
			rec.UncertaintyReason = fmt.Sprintf("http_%d_abandoned_without_reconciliation", status)
			rec.ReconciliationStatus = billing.ReconcileUnknownUsage
		} else {
			rec.UncertaintyReason = "response_closed_without_reconciliation"
			rec.ReconciliationStatus = billing.ReconcileStreamInterruptedUnc
		}
		a.recordToAccumulator(rec)
		a.settleCallBudget(uncertain)
		a.releaseAttemptLease(uncertain, true)
	})
}

func (a *modelHTTPAttempt) FinishHTTPError(statusCode int, rawErrBody []byte, retryAfter time.Duration, rateLimited bool, quotaExhausted bool) {
	_ = a.closeRawBody()
	a.finalizeOnce.Do(func() {
		if quotaExhausted {
			globalProviderLimiter.ObserveDailyQuotaExhaustedScope(a.scope, retryAfter, strings.TrimSpace(string(rawErrBody)))
		} else if rateLimited || statusCode == http.StatusTooManyRequests {
			globalProviderLimiter.ObserveRateLimitScope(a.scope, retryAfter)
		} else if statusCode == http.StatusServiceUnavailable || statusCode == http.StatusBadGateway || statusCode == http.StatusGatewayTimeout {
			globalProviderLimiter.ObserveRateLimitScope(a.scope, 3*time.Second)
		}
		provID := ""
		if a.resp != nil {
			provID = extractProviderResponseID(a.resp)
		}
		baseRec := a.baseUsageRecord(statusCode, provID)
		rec, limTok, countTok := classifyAttemptBodyUsage(baseRec, statusCode, rawErrBody, a.estInput, a.estOutput, a.estReasoning, a.reserveTokens)
		a.recordToAccumulator(rec)
		if countTok {
			a.settleCallBudget(limTok)
		} else {
			a.settleCallBudget(0)
		}
		a.releaseAttemptLease(limTok, countTok)
	})
}

func (a *modelHTTPAttempt) FinishResponse(capture *streamAttemptCapture, streamOrParseErr error, rateLimits *ModelRateLimitState) *ModelUsage {
	_ = a.closeRawBody()
	statusCode := http.StatusOK
	provID := ""
	if a.resp != nil {
		statusCode = a.resp.StatusCode
		provID = extractProviderResponseID(a.resp)
	}
	if capture != nil && strings.TrimSpace(capture.ProviderResponseID) != "" {
		provID = strings.TrimSpace(capture.ProviderResponseID)
	}
	latencyMs := time.Since(a.startedAt).Milliseconds()
	outUsage := &ModelUsage{
		CorrelationID:      a.corrID,
		ProviderResponseID: provID,
		RootTaskID:         a.logical.rootTaskID,
		ParentSessionID:    a.logical.parentSessionID,
		SessionID:          a.logical.sessionID,
		ChildTaskID:        a.logical.childTaskID,
		CallerRole:         a.logical.callerRole,
		Provider:           a.provider,
		Model:              a.cfg.Model,
		Transport:          a.logical.transport,
		Attempt:            a.attemptNum,
		HTTPStatus:         statusCode,
		LatencyMs:          latencyMs,
		RateLimits:         rateLimits,
	}
	isPartialUsage := capture != nil && capture.PartialUsage
	if capture != nil && capture.Usage.UsageProvided {
		outUsage.UsageProvided = !isPartialUsage
		outUsage.PromptTokens = capture.Usage.PromptTokens
		outUsage.CompletionTokens = capture.Usage.CompletionTokens
		outUsage.CachedTokens = capture.Usage.CachedTokens
		outUsage.ReasoningTokens = capture.Usage.ReasoningTokens
		outUsage.TotalTokens = capture.Usage.TotalTokens
		if outUsage.TotalTokens == 0 && (outUsage.PromptTokens > 0 || outUsage.CompletionTokens > 0) {
			outUsage.TotalTokens = outUsage.PromptTokens + outUsage.CompletionTokens
		}
	}
	a.finalizeOnce.Do(func() {
		rec := a.baseUsageRecord(statusCode, provID)
		rec.LatencyMs = latencyMs
		if streamOrParseErr != nil {
			rec.TransportError = boundedTransportError(streamOrParseErr)
		}
		outBytes := 0
		interrupted := streamOrParseErr != nil
		if capture != nil {
			outBytes = capture.OutputBytes
			interrupted = interrupted || capture.StreamInterrupted
		}
		estStreamedOut := int64((outBytes + 3) / 4)
		if estStreamedOut < 16 {
			estStreamedOut = 16
		}
		if capture != nil && capture.Usage.UsageProvided && isPartialUsage {
			hasIn := capture.HasConfirmedInput || outUsage.PromptTokens > 0
			hasOut := capture.HasConfirmedOutput || (outUsage.CompletionTokens > 0 && !capture.HasConfirmedInput)
			unconfirmedTail := nonOverlappingPartialUncertainty(hasIn, hasOut, a.estInput, a.estOutput, a.estReasoning, estStreamedOut)
			rec.UsageProvided = true
			rec.PartialUsage = true
			rec.UsageState = billing.UsageStateConfirmedPartial
			rec.InputTokens = outUsage.PromptTokens
			rec.OutputTokens = outUsage.CompletionTokens
			rec.CachedTokens = outUsage.CachedTokens
			rec.ReasoningTokens = outUsage.ReasoningTokens
			rec.TotalTokens = outUsage.TotalTokens
			rec.UncertainTokens = unconfirmedTail
			if interrupted {
				rec.UncertaintyReason = "partial_stream_usage_missing_final_delta"
			} else if hasIn && !hasOut {
				rec.UncertaintyReason = "partial_usage_input_confirmed_output_unknown"
			} else if hasOut && !hasIn {
				rec.UncertaintyReason = "partial_usage_output_confirmed_input_unknown"
			} else {
				rec.UncertaintyReason = "partial_provider_usage"
			}
			rec.ReconciliationStatus = billing.ReconcileConfirmedPartial
			a.recordToAccumulator(rec)
			a.settleCallBudget(int64(rec.TotalTokens) + unconfirmedTail)
			a.releaseAttemptLease(int64(rec.TotalTokens)+unconfirmedTail, true)
			return
		}
		if outUsage.UsageProvided {
			rec.UsageProvided = true
			rec.PartialUsage = false
			rec.UsageState = billing.UsageStateConfirmedComplete
			rec.InputTokens = outUsage.PromptTokens
			rec.OutputTokens = outUsage.CompletionTokens
			rec.CachedTokens = outUsage.CachedTokens
			rec.ReasoningTokens = outUsage.ReasoningTokens
			rec.TotalTokens = outUsage.TotalTokens
			a.recordToAccumulator(rec)
			a.settleCallBudget(int64(outUsage.TotalTokens))
			a.releaseAttemptLease(int64(outUsage.TotalTokens), true)
			return
		}
		var uncertain int64
		if interrupted {
			// Stream interrupted/canceled before final usage: do NOT release output/reasoning allowance.
			uncertain = a.estInput + max(estStreamedOut, a.estOutput+a.estReasoning)
			rec.UncertaintyReason = "stream_interrupted_without_usage"
			rec.ReconciliationStatus = billing.ReconcileStreamInterruptedUnc
		} else {
			uncertain = a.estInput + estStreamedOut + a.estReasoning
			rec.UncertaintyReason = "missing_provider_usage"
			rec.ReconciliationStatus = billing.ReconcileEstimatedMissingUsage
		}
		rec.UsageProvided = false
		rec.UsageState = billing.UsageStateUnknownUsage
		rec.UncertainTokens = uncertain
		a.recordToAccumulator(rec)
		a.settleCallBudget(uncertain)
		a.releaseAttemptLease(uncertain, true)
	})
	return outUsage
}

func boundedTransportError(err error) string {
	if err == nil {
		return ""
	}
	msg := redactWireSecrets(err.Error())
	if len(msg) > 512 {
		msg = msg[:512]
	}
	return msg
}

func doTrackedModelAttempt(
	ctx context.Context,
	cfg AgentRuntimeConfig,
	providerName string,
	sessionID string,
	callbacks *modelCallbacks,
	endpoint string,
	payload []byte,
	imageCount int,
	outputLimit int,
	buildRequest func(reqCtx context.Context) (*http.Request, error),
) (*modelHTTPAttempt, *http.Response, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if _, ok := NormalizeQuotaScopeMode(cfg.QuotaScopeMode); !ok {
		return nil, nil, fmt.Errorf("INVALID_QUOTA_SCOPE_MODE: unsupported quota scope mode %q", cfg.QuotaScopeMode)
	}
	logical := ensureModelLogicalCallState(ctx, sessionID, cfg, callbacks)
	estInput, estOutput, estReasoning, reserveTokens := estimateWireAttemptBudget(cfg, payload, imageCount, outputLimit)

	callBudget := ModelCallBudgetFromContext(ctx)
	if callBudget != nil {
		if cbErr := callBudget.reserveAttempt(reserveTokens, modelRequestFloor(ctx)); cbErr != nil {
			return nil, nil, cbErr
		}
	}

	var resID string
	if logical.acc != nil && logical.rootTaskID != "" {
		var rErr error
		resID, _, _, _, rErr = logical.acc.ReserveTaskBudget(logical.rootTaskID, reserveTokens)
		if rErr != nil {
			if callBudget != nil {
				callBudget.abortPreDispatch(reserveTokens)
			}
			return nil, nil, rErr
		}
	}

	scope := quotaScopeFromConfig(cfg)
	lease, limErr := globalProviderLimiter.AcquireAttempt(ctx, scope, reserveTokens)
	if limErr != nil {
		if resID != "" && logical.acc != nil {
			logical.acc.ReleaseReservation(resID)
		}
		if callBudget != nil {
			callBudget.abortPreDispatch(reserveTokens)
		}
		return nil, nil, limErr
	}

	attemptCtx, dispatchState := withModelAttemptDispatchState(ctx)
	dispatchState.setInitialLease(lease)
	dispatchState.hopAdmit = func(hopCtx context.Context, nextReq *http.Request, _ []*http.Request) error {
		// Previous hop has already returned its 3xx headers; release its active concurrency/inFlightTokens
		// slot (while keeping its consumed RPM/RPD counters permanent) before acquiring Hop N+1's slot.
		dispatchState.releaseActiveLease(0, false)
		hopScope := scope
		if nextReq != nil && nextReq.URL != nil && nextReq.URL.Scheme != "" && nextReq.URL.Host != "" {
			hopScope.BaseURL = nextReq.URL.Scheme + "://" + nextReq.URL.Host
		}
		hopLease, hopErr := globalProviderLimiter.AcquireAttempt(hopCtx, hopScope, reserveTokens)
		if hopErr != nil {
			return hopErr
		}
		dispatchState.attachNextHopLease(hopLease)
		return nil
	}

	req, reqErr := buildRequest(attemptCtx)
	if reqErr != nil {
		if resID != "" && logical.acc != nil {
			logical.acc.ReleaseReservation(resID)
		}
		if callBudget != nil {
			callBudget.abortPreDispatch(reserveTokens)
		}
		dispatchState.releaseActiveLease(0, false)
		return nil, nil, reqErr
	}

	reqTimeout := timeoutSeconds(cfg.Timeouts.RequestSeconds, 120)
	client := newModelHTTPClient(attemptCtx, cfg, endpoint, reqTimeout)
	attemptNum := int(logical.attemptSeq.Add(1))
	corrID := nextUsageCorrelationID()
	startedAt := time.Now()

	resp, err := client.Do(req)
	if err != nil {
		dispatched := dispatchState.dispatched.Load()
		dialAttempted := dispatchState.dialAttempted.Load()
		if isPreDispatchAttemptBlock(dispatched, err) && !dialAttempted {
			if resID != "" && logical.acc != nil {
				logical.acc.ReleaseReservation(resID)
			}
			if callBudget != nil {
				callBudget.abortPreDispatch(reserveTokens)
			}
			dispatchState.releaseActiveLease(0, false)
			return nil, nil, err
		}
		att := &modelHTTPAttempt{
			logical:       logical,
			cfg:           cfg,
			provider:      providerName,
			scope:         scope,
			lease:         lease,
			resID:         resID,
			callBudget:    callBudget,
			corrID:        corrID,
			attemptNum:    attemptNum,
			estInput:      estInput,
			estOutput:     estOutput,
			estReasoning:  estReasoning,
			reserveTokens: reserveTokens,
			startedAt:     startedAt,
			dispatchState: dispatchState,
		}
		att.finalizeOnce.Do(func() {
			lastStatus := int(dispatchState.lastHTTPStatus.Load())
			lastRespID := dispatchState.lastResponseID()
			rec := att.baseUsageRecord(lastStatus, lastRespID)
			rec.TransportError = boundedTransportError(err)
			if !dispatched && isPureTCPConnectFailure(err) {
				rec.UsageState = billing.UsageStateProvenNoInference
				rec.ReconciliationStatus = billing.ReconcileConnectFailedReleased
				rec.UncertainTokens = 0
				att.recordToAccumulator(rec)
				att.settleCallBudget(0)
				att.releaseAttemptLease(0, false)
				return
			}
			uncertain := max(reserveTokens, estInput+estOutput+estReasoning)
			if uncertain < 16 {
				uncertain = 16
			}
			rec.UsageState = billing.UsageStateUnknownUsage
			rec.UncertainTokens = uncertain
			rec.UncertaintyReason = "transport_or_redirect_block_after_dispatch"
			rec.ReconciliationStatus = billing.ReconcileDispatchedTransportUnc
			att.recordToAccumulator(rec)
			att.settleCallBudget(uncertain)
			att.releaseAttemptLease(uncertain, true)
		})
		return nil, nil, err
	}

	att := &modelHTTPAttempt{
		logical:       logical,
		cfg:           cfg,
		provider:      providerName,
		scope:         scope,
		lease:         lease,
		resID:         resID,
		callBudget:    callBudget,
		corrID:        corrID,
		attemptNum:    attemptNum,
		estInput:      estInput,
		estOutput:     estOutput,
		estReasoning:  estReasoning,
		reserveTokens: reserveTokens,
		startedAt:     startedAt,
		dispatchState: dispatchState,
		resp:          resp,
		rawBody:       resp.Body,
	}
	if currentWireLogMode() == WireLogModeDiagnostic {
		att.diagnostic = &diagnosticResponseBody{}
		requestBody, ok := diagnosticJSON(payload, cfg.APIKey)
		if !ok {
			requestBody = "[OMITTED: invalid JSON or body exceeds capture limit]"
		}
		appendForensicDiagnostic(cfg.WorkspaceRoot, sessionID, "provider_request_body", map[string]any{
			"provider": providerName, "model": cfg.Model, "correlation_id": corrID, "attempt": attemptNum,
			"body": requestBody,
		})
	}
	resp.Body = &trackedAttemptBody{attempt: att}
	return att, resp, nil
}

// [modelCallbacks.emit] Tác dụng: Phát sự kiện emit | Gọi tới: c.Emit.
func (c modelCallbacks) emit(eventType, sessionID string, payload any) {
	if c.Emit != nil {
		c.Emit(eventType, sessionID, payload)
	}
}

// [modelCallbacks.captureRateLimits] Tác dụng: Xử lý nghiệp vụ capture hạn mức (Rate Limit) limits | Gọi tới: parseModelRateLimitHeaders, c.emit.
func (c modelCallbacks) captureRateLimits(sessionID, provider, model string, headers http.Header) *ModelRateLimitState {
	state := parseModelRateLimitHeaders(headers)
	if state != nil {
		state.Provider = provider
		state.Model = model
		c.emit("model_rate_limits", sessionID, state)
	}
	return state
}

// [responseHeaders] Tác dụng: Xử lý nghiệp vụ response headers | Tệp: internal/agent/providers.go.
func responseHeaders(response *http.Response) http.Header {
	if response == nil {
		return nil
	}
	return response.Header
}

// [anthropicMessagesProvider] Cấu trúc dữ liệu (struct) biểu diễn anthropic danh sách tin nhắn nhà cung cấp AI (Provider) (internal/agent/providers.go).
type anthropicMessagesProvider struct{}

// [anthropicMessagesProvider.Name] Tác dụng: Xử lý nghiệp vụ name | Tệp: internal/agent/providers.go.
func (anthropicMessagesProvider) Name() string { return "anthropic-messages" }

// [anthropicMessagesProvider.Supports] Tác dụng: Xử lý nghiệp vụ supports | Gọi tới: isNativeAnthropicEndpoint.
func (anthropicMessagesProvider) Supports(cfg AgentRuntimeConfig) bool {
	if strings.EqualFold(strings.ReplaceAll(strings.TrimSpace(cfg.ProviderID), "_", "-"), "anthropic-messages") {
		return true
	}
	return isNativeAnthropicEndpoint(cfg.BaseURL)
}

// [geminiNativeProvider] Cấu trúc dữ liệu (struct) biểu diễn gemini native nhà cung cấp AI (Provider) (internal/agent/providers.go).
type geminiNativeProvider struct{}

// [geminiNativeProvider.Name] Tác dụng: Xử lý nghiệp vụ name | Tệp: internal/agent/providers.go.
func (geminiNativeProvider) Name() string { return "gemini-native" }

// [geminiNativeProvider.Supports] Tác dụng: Xử lý nghiệp vụ supports | Gọi tới: isNativeGeminiEndpoint.
func (geminiNativeProvider) Supports(cfg AgentRuntimeConfig) bool {
	if strings.EqualFold(strings.ReplaceAll(strings.TrimSpace(cfg.ProviderID), "_", "-"), "gemini-native") {
		return true
	}
	return isNativeGeminiEndpoint(cfg.BaseURL)
}

// [geminiNativeProvider.Complete] Tác dụng: Xử lý nghiệp vụ complete | Gọi tới: callGeminiNative.
func (geminiNativeProvider) Complete(ctx context.Context, cfg AgentRuntimeConfig, sessionID string, messages, tools []map[string]any, requireToolChoice bool, callbacks modelCallbacks) (*ParsedModelOutput, error) {
	return callGeminiNative(ctx, sessionID, cfg, messages, tools, requireToolChoice, callbacks)
}

// [anthropicMessagesProvider.Complete] Tác dụng: Xử lý nghiệp vụ complete | Gọi tới: callAnthropicMessages.
func (anthropicMessagesProvider) Complete(ctx context.Context, cfg AgentRuntimeConfig, sessionID string, messages, tools []map[string]any, requireToolChoice bool, callbacks modelCallbacks) (*ParsedModelOutput, error) {
	return callAnthropicMessages(ctx, sessionID, cfg, messages, tools, callbacks, requireToolChoice)
}

// [openAICompatibleProvider] Cấu trúc dữ liệu (struct) biểu diễn open ai compatible nhà cung cấp AI (Provider) (internal/agent/providers.go).
type openAICompatibleProvider struct{}

// [openAICompatibleProvider.Name] Tác dụng: Xử lý nghiệp vụ name | Tệp: internal/agent/providers.go.
func (openAICompatibleProvider) Name() string { return "openai-compatible" }

// [openAICompatibleProvider.Supports] Tác dụng: Xử lý nghiệp vụ supports | Gọi tới: isNativeAnthropicEndpoint, isNativeGeminiEndpoint.
func (openAICompatibleProvider) Supports(cfg AgentRuntimeConfig) bool {
	return !(anthropicMessagesProvider{}).Supports(cfg) && !(geminiNativeProvider{}).Supports(cfg) && !(openAIResponsesProvider{}).Supports(cfg)
}

// [openAICompatibleProvider.Complete] Tác dụng: Xử lý nghiệp vụ complete | Gọi tới: callOpenAICompatible.
func (openAICompatibleProvider) Complete(ctx context.Context, cfg AgentRuntimeConfig, sessionID string, messages, tools []map[string]any, requireToolChoice bool, callbacks modelCallbacks) (*ParsedModelOutput, error) {
	return callOpenAICompatible(ctx, sessionID, cfg, messages, tools, callbacks, requireToolChoice)
}

// [defaultModelProviders] Tác dụng: Xử lý nghiệp vụ default Model AI các nhà cung cấp AI | Tệp: internal/agent/providers.go.
func defaultModelProviders() []modelProvider {
	return []modelProvider{anthropicMessagesProvider{}, geminiNativeProvider{}, openAIResponsesProvider{}, openAICompatibleProvider{}}
}

// [AgentRuntime.callModel] Tác dụng: Gọi kết nối tới Model AI | Gọi tới: h.callModelWithConfig, h.GetConfig.
func (h *AgentRuntime) callModel(ctx context.Context, sessionID string, messages, tools []map[string]any, requireToolChoice ...bool) (*ParsedModelOutput, error) {
	return h.callModelWithConfig(ctx, sessionID, h.GetConfig(), messages, tools, requireToolChoice...)
}

// [AgentRuntime.callModelWithConfig] Tác dụng: Gọi kết nối tới Model AI with cấu hình hệ thống | Gọi tới: h.prepareMessagesForVision, h.callModelWithConfigRaw.
func (h *AgentRuntime) callModelWithConfig(ctx context.Context, sessionID string, cfg AgentRuntimeConfig, messages, tools []map[string]any, requireToolChoice ...bool) (*ParsedModelOutput, error) {
	if err := validateERTBTransport(cfg); err != nil {
		return nil, err
	}
	prepared, err := h.prepareMessagesForVision(ctx, sessionID, cfg, messages)
	if err != nil {
		return nil, err
	}
	return h.callModelWithConfigRaw(ctx, sessionID, cfg, prepared, tools, requireToolChoice...)
}

// [AgentRuntime.callModelWithConfigRaw] Tác dụng: Gọi kết nối tới Model AI with cấu hình hệ thống raw | Gọi tới: GetWorkspaceRoot, defaultModelProviders, provider.Supports, ctx.Value, activeSession, stream.Touch, Swap, reportProgress, h.emit, touchedFiles, provider.Complete, provider.Name.
func (h *AgentRuntime) callModelWithConfigRaw(ctx context.Context, sessionID string, cfg AgentRuntimeConfig, messages, tools []map[string]any, requireToolChoice ...bool) (*ParsedModelOutput, error) {
	if err := validateERTBTransport(cfg); err != nil {
		return nil, err
	}
	// Project ephemeral per-turn dynamic envelopes ONLY onto the outgoing API request copy;
	// original user messages in history, checkpoints, and SQLite remain 100% immutable (M2 P0 closure).
	messages = ProjectMessagesForAPIRequest(messages)
	if h.contextEngine != nil {
		cfg.WorkspaceRoot = h.contextEngine.GetWorkspaceRoot()
	}
	require := len(requireToolChoice) > 0 && requireToolChoice[0]
	providers := h.modelProviders
	if len(providers) == 0 {
		providers = defaultModelProviders()
	}
	for _, provider := range providers {
		if provider.Supports(cfg) {
			activity, _ := ctx.Value(modelStreamActivityKey{}).(*modelStreamActivity)
			callbacks := modelCallbacks{ActiveSessionID: h.sessions.lifecycle.activeSession()}
			callbacks.Emit = func(eventType, eventSession string, payload any) {
				stream.Touch(ctx)
				if activity != nil {
					switch eventType {
					case "token", "content_stream", "thinking", "thought_stream":
						hasContent := false
						switch v := payload.(type) {
						case string:
							hasContent = strings.TrimSpace(v) != ""
						case map[string]any:
							if m := make(map[string]any, len(v)+2); true {
								for k, val := range v {
									m[k] = val
								}
								m["turn"] = activity.turn
								m["attemptId"] = activity.attemptID
								payload = m
							}
							if s, _ := v["full"].(string); strings.TrimSpace(s) != "" {
								hasContent = true
							} else if s, _ := v["delta"].(string); strings.TrimSpace(s) != "" {
								hasContent = true
							}
						}
						if hasContent {
							if (eventType == "token" || eventType == "content_stream") && !activity.emitted.Swap(true) {
								reportProgress(ctx, "Model đang tạo phản hồi: "+cfg.Model)
							} else {
								activity.emitted.Store(true)
							}
						}
					}
				}
				h.emit(eventType, eventSession, payload)
			}
			for _, file := range h.sessions.touchedFiles(sessionID) {
				if file != "" {
					callbacks.FallbackFilePath = append(callbacks.FallbackFilePath, file)
				}
			}
			// Logical request attribution & per-attempt budget/rate-limit state are bound here;
			// each physical HTTP attempt inside provider.Complete reserves, acquires, and reconciles independently.
			callbacks.Logical = newModelLogicalCallState(ctx, sessionID, cfg, h.GetUsageAccumulator(), h.emit)
			startReqTime := time.Now()
			output, err := provider.Complete(ctx, cfg, sessionID, messages, tools, require, callbacks)
			if err != nil {
				cls := classifyModelError(err)
				scope := quotaScopeFromConfig(cfg)
				var rlErr *providerRateLimitError
				if errors.As(err, &rlErr) {
					if cls.quotaExhausted || rlErr.retryAfter >= 10*time.Minute || strings.Contains(strings.ToLower(rlErr.message), "per day") || strings.Contains(strings.ToLower(rlErr.message), "requestsperday") {
						globalProviderLimiter.ObserveDailyQuotaExhaustedScope(scope, rlErr.retryAfter, rlErr.message)
					} else {
						delay := rlErr.retryAfter
						if delay <= 0 {
							delay = 5 * time.Second
						}
						globalProviderLimiter.ObserveRateLimitScope(scope, delay)
					}
				} else if cls.quotaExhausted {
					globalProviderLimiter.ObserveDailyQuotaExhaustedScope(scope, 1*time.Hour, err.Error())
				} else if strings.Contains(strings.ToLower(err.Error()), "503") || strings.Contains(strings.ToLower(err.Error()), "unavailable") {
					globalProviderLimiter.ObserveRateLimitScope(scope, 3*time.Second)
				}
			}
			if err == nil && output != nil && isNativeToolTransport(cfg) {
				if envelopeErr := validateNativeCallIdentity(output.ToolCalls); envelopeErr != nil {
					output.ToolCalls = nil
					err = envelopeErr
				}
			}
			if err == nil && output != nil && isNativeToolTransport(cfg) {
				hasTextualDirectives := output.ERTBWire != ""
				hasPureMalformedDirective := output.ProtocolError != "" && len(output.ToolCalls) == 0 && strings.TrimSpace(output.ContentText) == ""
				if hasTextualDirectives {
					hasNativeCalls := false
					for _, tc := range output.ToolCalls {
						if !strings.HasPrefix(tc.ID, "ertb_call_") {
							hasNativeCalls = true
							break
						}
					}
					if !hasNativeCalls {
						output.ToolCalls = nil
					}
					output.ERTBWire = ""
					if strings.TrimSpace(output.ContentText) == "" && !hasNativeCalls {
						err = fmt.Errorf("%w: textual directives were rejected by the selected transport", errNativeDirective)
					} else {
						output.ProtocolError = ""
					}
				} else if hasPureMalformedDirective {
					output.ToolCalls = nil
					output.ERTBWire = ""
					err = fmt.Errorf("%w: malformed textual directive rejected by native transport", errNativeDirective)
				} else if output.ProtocolError != "" && len(output.ToolCalls) == 0 && strings.TrimSpace(output.ContentText) != "" {
					output.ProtocolError = ""
				}
			}
			reqDuration := time.Since(startReqTime).Seconds()
			if provider.Name() != "openai-compatible" {
				ertbActive := usesERTBTextTransport(cfg) && len(tools) > 0
				loggedMessages := formatOpenAIMessages(messages, !ertbActive, cfg.WorkspaceRoot)
				if ertbActive {
					loggedMessages = addERTBUltraToolProtocol(loggedMessages, tools)
				}
				reqMap := map[string]any{
					"provider": provider.Name(),
					"model":    cfg.Model,
					"messages": loggedMessages,
				}
				if len(tools) > 0 && !ertbActive {
					reqMap["tools"] = tools
				}
				statusCode := 200
				if err != nil {
					statusCode = 500
					var providerErr *ProviderError
					if errors.As(err, &providerErr) && providerErr.HTTPStatus > 0 {
						statusCode = providerErr.HTTPStatus
					}
				}
				if !hostOwnsModelEvidence(ctx) {
					LogAIWireTraffic(cfg.WorkspaceRoot, cfg.BaseURL, cfg.Model, sessionID, reqMap, output, reqDuration, statusCode, err)
				}
			}
			if err == nil && output != nil {
				if output.Usage == nil {
					output.Usage = &ModelUsage{
						CorrelationID: nextUsageCorrelationID(),
						SessionID:     sessionID,
						Provider:      provider.Name(),
						Model:         cfg.Model,
						Transport:     cfg.ERTBToolTransport,
						Attempt:       max(1, int(callbacks.Logical.attemptSeq.Load())),
						HTTPStatus:    200,
						LatencyMs:     int64(reqDuration * 1000),
						UsageProvided: false,
					}
				}
				if output.Usage.CorrelationID == "" {
					output.Usage.CorrelationID = nextUsageCorrelationID()
				}
				output.Usage.SessionID = sessionID
				output.Usage.Provider = provider.Name()
				output.Usage.Model = cfg.Model
				if output.Usage.Transport == "" {
					output.Usage.Transport = cfg.ERTBToolTransport
				}
				if output.Usage.LatencyMs == 0 {
					output.Usage.LatencyMs = int64(reqDuration * 1000)
				}
				if output.Usage.HTTPStatus == 0 {
					output.Usage.HTTPStatus = 200
				}
				if output.Usage.Attempt == 0 {
					output.Usage.Attempt = max(1, int(callbacks.Logical.attemptSeq.Load()))
				}
				output.Usage.RootTaskID = callbacks.Logical.rootTaskID
				output.Usage.ParentSessionID = callbacks.Logical.parentSessionID
				output.Usage.ChildTaskID = callbacks.Logical.childTaskID
				output.Usage.CallerRole = callbacks.Logical.callerRole
				if output.Usage.RateLimits != nil {
					output.Usage.RateLimits.Provider = provider.Name()
					output.Usage.RateLimits.Model = cfg.Model
				}
				if output.Usage.TotalTokens == 0 && output.Usage.UsageProvided {
					output.Usage.TotalTokens = output.Usage.PromptTokens + output.Usage.CompletionTokens
				}
				h.emit("model_usage", sessionID, output.Usage)
			}
			return output, err
		}
	}
	return nil, fmt.Errorf("no model provider supports endpoint %q", cfg.BaseURL)
}

// -----------------------------------------------------------------------------
// Section: anthropic_client.go
// -----------------------------------------------------------------------------

// Use Anthropic's native Messages API only for Anthropic's own endpoint. Claude
// models behind OpenAI-compatible gateways must continue through chat/completions.
// [isNativeAnthropicEndpoint] Tác dụng: Kiểm tra điều kiện native anthropic endpoint | Gọi tới: url.Parse, u.Hostname.
func isNativeAnthropicEndpoint(baseURL string) bool {
	u, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	path := strings.TrimRight(strings.ToLower(u.Path), "/")
	return host == "api.anthropic.com" || strings.HasSuffix(path, "/messages")
}

// [callAnthropicMessages] Tác dụng: Gọi kết nối tới anthropic danh sách tin nhắn | Gọi tới: anthropicRequestBody, imageBlockCount, callbacks.emit, json.Marshal, anthropicHTTPClient, http.NewRequestWithContext, Set, client.Do, callbacks.captureRateLimits, io.ReadAll, parseRateLimitDetails, Close, ctx.Err, readAnthropicEventStream, parseModelRateLimitHeaders.
func callAnthropicMessages(ctx context.Context, sessionID string, cfg AgentRuntimeConfig, messages, tools []map[string]any, callbacks modelCallbacks, requireToolChoice ...bool) (*ParsedModelOutput, error) {
	endpoint := strings.TrimRight(cfg.BaseURL, "/")
	if !strings.HasSuffix(endpoint, "/messages") {
		endpoint += "/messages"
	}
	body, err := anthropicRequestBody(cfg, messages, tools, len(requireToolChoice) > 0 && requireToolChoice[0])
	if err != nil {
		return nil, err
	}
	imgCount := imageBlockCount(messages)
	if imgCount > 0 {
		callbacks.emit("status", sessionID, fmt.Sprintf("Đang gửi %d ảnh trực tiếp tới model %s qua API Anthropic.", imgCount, cfg.Model))
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("encode Anthropic request: %w", err)
	}
	outputLimit := cfg.MaxOutputTokens
	if outputLimit <= 0 {
		outputLimit = DefaultOutputTokenLimit(cfg.BaseURL)
	}
	if lim, ok := requestTokenLimit(body["max_tokens"]); ok && lim > 0 {
		outputLimit = lim
	}

	buildReq := func(reqCtx context.Context) (*http.Request, error) {
		req, reqErr := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, bytes.NewReader(payload))
		if reqErr != nil {
			return nil, reqErr
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "text/event-stream")
		req.Header.Set("anthropic-version", "2023-06-01")
		if cfg.APIKey != "" {
			req.Header.Set("x-api-key", cfg.APIKey)
		}
		return req, nil
	}

	var curAttempt *modelHTTPAttempt
	var resp *http.Response
	var capturedLimits *ModelRateLimitState
	for attempt := 0; attempt < 3; attempt++ {
		curAttempt, resp, err = doTrackedModelAttempt(ctx, cfg, "anthropic-messages", sessionID, &callbacks, endpoint, payload, imgCount, outputLimit, buildReq)
		if resp != nil {
			if st := callbacks.captureRateLimits(sessionID, "anthropic-messages", cfg.Model, resp.Header); st != nil {
				capturedLimits = st
			}
		}
		if err != nil {
			if strings.Contains(err.Error(), "GLOBAL_TOKEN_BUDGET_EXCEEDED") || strings.Contains(err.Error(), "LOCAL_ONLY_BLOCKED") || isRedirectPolicyBlockError(err) || errors.Is(err, ErrProviderDailyQuotaExhausted) || isProviderPhaseTimeout(err) || modelRequestGuardFromContext(ctx) != nil {
				return nil, err
			}
			if len(cfg.FallbackModels) > 0 || attempt == 2 || ctx.Err() != nil {
				break
			}
			delay := 750 * time.Millisecond * time.Duration(1<<attempt)
			callbacks.emit("status", sessionID, fmt.Sprintf("Anthropic is temporarily unavailable; retrying in %s (%d/2).", delay, attempt+1))
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(delay):
			}
			continue
		}
		if resp.StatusCode == http.StatusTooManyRequests {
			responseBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
			delay, providerMessage := parseRateLimitDetails(responseBody, resp.Header.Get("Retry-After"))
			daily := delay >= 10*time.Minute || strings.Contains(strings.ToLower(providerMessage), "per day")
			curAttempt.FinishHTTPError(resp.StatusCode, responseBody, delay, true, daily)
			resp = nil
			curAttempt = nil
			if daily || len(cfg.FallbackModels) > 0 || attempt == 2 || delay <= 0 || delay > time.Minute {
				return nil, &providerRateLimitError{
					message:    fmt.Sprintf("Anthropic rate-limited the request (HTTP 429): %s", strings.TrimSpace(providerMessage)),
					retryAfter: delay,
				}
			}
			callbacks.emit("status", sessionID, fmt.Sprintf("Anthropic rate-limited the request; retrying in %s (%d/2).", formatRetryDelay(delay), attempt+1))
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(delay):
			}
			continue
		}
		if resp.StatusCode == http.StatusRequestTimeout || resp.StatusCode >= 500 {
			responseBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
			curAttempt.FinishHTTPError(resp.StatusCode, responseBody, 0, false, false)
			status := resp.StatusCode
			resp = nil
			curAttempt = nil
			if len(cfg.FallbackModels) > 0 || attempt == 2 || ctx.Err() != nil {
				return nil, parseProviderErrorFromBody("Anthropic Messages API", status, responseBody)
			}
			delay := 750 * time.Millisecond * time.Duration(1<<attempt)
			callbacks.emit("status", sessionID, fmt.Sprintf("Anthropic is temporarily unavailable; retrying in %s (%d/2).", delay, attempt+1))
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(delay):
			}
			continue
		}
		break
	}
	if err != nil {
		return nil, fmt.Errorf("Anthropic request failed: %w", err)
	}
	if resp == nil || curAttempt == nil {
		return nil, fmt.Errorf("Anthropic returned no response")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		responseBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		curAttempt.FinishHTTPError(resp.StatusCode, responseBody, 0, false, false)
		return nil, parseProviderErrorFromBody("Anthropic Messages API", resp.StatusCode, responseBody)
	}
	if !strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "text/event-stream") {
		responseBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		curAttempt.FinishHTTPError(http.StatusBadGateway, responseBody, 0, false, false)
		return nil, fmt.Errorf("Anthropic Messages API returned a non-streaming response: %s", strings.TrimSpace(string(responseBody)))
	}
	capture := &streamAttemptCapture{}
	ertbActive := usesERTBTextTransport(cfg) && len(tools) > 0
	output, streamErr := readAnthropicEventStreamWithCapture(ctx, sessionID, resp.Body, callbacks, capture, ertbActive)
	if capturedLimits == nil {
		capturedLimits = parseModelRateLimitHeaders(resp.Header)
	}
	finalUsage := curAttempt.FinishResponse(capture, streamErr, capturedLimits)
	if streamErr != nil {
		return nil, streamErr
	}
	if output != nil {
		output.Usage = finalUsage
	}
	return output, nil
}

// [anthropicHTTPClient] Tác dụng: Xử lý nghiệp vụ anthropic http client | Gọi tới: newModelHTTPClient.
func anthropicHTTPClient(cfg AgentRuntimeConfig) *http.Client {
	timeout := timeoutSeconds(cfg.Timeouts.RequestSeconds, 120)
	return newModelHTTPClient(context.Background(), cfg, cfg.BaseURL, timeout)
}

func collectToolErrorMap(messages []map[string]any) map[string]bool {
	out := make(map[string]bool)
	for _, m := range messages {
		if role, _ := m["role"].(string); role != "tool" {
			continue
		}
		if id, _ := m["tool_call_id"].(string); strings.TrimSpace(id) != "" {
			if isErr, ok := m["is_error"].(bool); ok && isErr {
				out[id] = true
			}
		}
	}
	return out
}

// [anthropicRequestBody] Tác dụng: Xử lý nghiệp vụ anthropic request body | Gọi tới: formatOpenAIMessages, DefaultOutputTokenLimit, anthropicContent, mergeUserContent, json.Unmarshal, ApplyAnthropicThinking.
func anthropicRequestBody(cfg AgentRuntimeConfig, messages, tools []map[string]any, requireToolChoice bool) (map[string]any, error) {
	toolErrors := collectToolErrorMap(messages)
	ertbActive := usesERTBTextTransport(cfg) && len(tools) > 0
	useNativeTools := len(tools) > 0 && !ertbActive
	messages = formatOpenAIMessages(messages, useNativeTools || isNativeToolTransport(cfg), cfg.WorkspaceRoot)
	if ertbActive {
		messages = addERTBUltraToolProtocol(messages, tools)
	}
	outputLimit := cfg.MaxOutputTokens
	if outputLimit <= 0 {
		outputLimit = DefaultOutputTokenLimit(cfg.BaseURL)
	}
	systemParts := make([]string, 0)
	apiMessages := make([]map[string]any, 0, len(messages))
	for _, message := range messages {
		role, _ := message["role"].(string)
		content := message["content"]
		switch role {
		case "system", "developer":
			if text, ok := content.(string); ok && strings.TrimSpace(text) != "" {
				systemParts = append(systemParts, text)
			}
		case "user":
			blocks := anthropicContent(content)
			if len(apiMessages) > 0 && apiMessages[len(apiMessages)-1]["role"] == "user" {
				if merged, ok := mergeUserContent(apiMessages[len(apiMessages)-1]["content"], blocks); ok {
					apiMessages[len(apiMessages)-1]["content"] = merged
					break
				}
			}
			apiMessages = append(apiMessages, map[string]any{"role": "user", "content": blocks})
		case "assistant":
			blocks := anthropicContent(content)
			for _, call := range responseFunctionCalls(message["tool_calls"]) {
				name, _ := call["name"].(string)
				id, _ := call["call_id"].(string)
				if name == "" || id == "" {
					continue
				}
				args := map[string]any{}
				if text, ok := call["arguments"].(string); ok && strings.TrimSpace(text) != "" {
					if err := json.Unmarshal([]byte(text), &args); err != nil {
						return nil, fmt.Errorf("assistant tool call %q has invalid JSON arguments: %w", name, err)
					}
				}
				blocks = append(blocks, map[string]any{"type": "tool_use", "id": id, "name": name, "input": args})
			}
			if len(blocks) > 0 {
				apiMessages = append(apiMessages, map[string]any{"role": "assistant", "content": blocks})
			}
		case "tool":
			id, _ := message["tool_call_id"].(string)
			if id == "" {
				continue
			}
			block := map[string]any{"type": "tool_result", "tool_use_id": id, "content": fmt.Sprint(content)}
			if isErr, ok := message["is_error"].(bool); (ok && isErr) || toolErrors[id] {
				block["is_error"] = true
			}
			if len(apiMessages) > 0 && apiMessages[len(apiMessages)-1]["role"] == "user" {
				previous := apiMessages[len(apiMessages)-1]
				previous["content"] = append(previous["content"].([]any), block)
			} else {
				apiMessages = append(apiMessages, map[string]any{"role": "user", "content": []any{block}})
			}
		}
	}
	if len(apiMessages) == 0 {
		return nil, fmt.Errorf("Anthropic request has no user or assistant messages")
	}
	request := map[string]any{"model": cfg.Model, "max_tokens": outputLimit, "stream": true, "messages": apiMessages}
	if len(systemParts) > 0 {
		request["system"] = strings.Join(systemParts, "\n\n")
	}
	if useNativeTools {
		nativeTools := make([]map[string]any, 0, len(tools))
		for _, raw := range tools {
			fn, _ := raw["function"].(map[string]any)
			if fn == nil {
				continue
			}
			inputSchema := fn["parameters"]
			if inputSchema == nil {
				inputSchema = map[string]any{"type": "object", "properties": map[string]any{}}
			}
			native := map[string]any{"name": fn["name"], "input_schema": inputSchema}
			if desc, ok := fn["description"]; ok {
				native["description"] = desc
			}
			if strict, ok := fn["strict"].(bool); ok && strict {
				native["strict"] = true
			}
			nativeTools = append(nativeTools, native)
		}
		request["tools"] = nativeTools
		request["tool_choice"] = map[string]any{"type": "auto"}
		if requireToolChoice {
			request["tool_choice"] = map[string]any{"type": "any"}
		}
	}
	ApplyAnthropicThinking(request, cfg.Model, ResolveConfiguredEffort(cfg.Model), outputLimit)
	return request, nil
}

// [anthropicContent] Tác dụng: Xử lý nghiệp vụ anthropic content | Gọi tới: anthropicImageBlock.
func anthropicContent(content any) []any {
	var raw []any
	switch value := content.(type) {
	case string:
		if value == "" {
			return nil
		}
		return []any{map[string]any{"type": "text", "text": value}}
	case []any:
		raw = value
	case []map[string]any:
		raw = make([]any, len(value))
		for i := range value {
			raw[i] = value[i]
		}
	default:
		return nil
	}
	result := make([]any, 0, len(raw))
	for _, item := range raw {
		block, ok := item.(map[string]any)
		if !ok || block["type"] != "image_url" {
			result = append(result, item)
			continue
		}
		imageURL, _ := block["image_url"].(map[string]any)
		urlValue, _ := imageURL["url"].(string)
		if converted, ok := anthropicImageBlock(urlValue); ok {
			result = append(result, converted)
		} else {
			result = append(result, item)
		}
	}
	return result
}

// [anthropicImageBlock] Tác dụng: Xử lý nghiệp vụ anthropic hình ảnh block | Tệp: internal/agent/providers.go.
func anthropicImageBlock(imageURL string) (map[string]any, bool) {
	trimmed := strings.TrimSpace(imageURL)
	lower := strings.ToLower(trimmed)
	if strings.HasPrefix(lower, "data:image/") {
		header, data, ok := strings.Cut(trimmed, ",")
		if !ok || !strings.Contains(strings.ToLower(header), ";base64") || strings.TrimSpace(data) == "" {
			return nil, false
		}
		mediaType := strings.TrimSuffix(strings.TrimPrefix(header, "data:"), ";base64")
		return map[string]any{
			"type": "image",
			"source": map[string]any{
				"type":       "base64",
				"media_type": mediaType,
				"data":       data,
			},
		}, true
	}
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		return map[string]any{
			"type": "image",
			"source": map[string]any{
				"type": "url",
				"url":  trimmed,
			},
		}, true
	}
	return nil, false
}

// [readAnthropicEventStream] Tác dụng: Đọc dữ liệu anthropic sự kiện hệ thống luồng dữ liệu SSE Stream | Gọi tới: NewStreamAccumulator, bufio.NewScanner, scanner.Buffer, data.Len, json.Unmarshal, data.Reset, acc.IngestDelta, acc.IngestFinishReason, scanner.Scan, ctx.Err, scanner.Text, process, data.WriteByte, data.WriteString, scanner.Err, acc.Finalize, acc.GetFinishReason.
func readAnthropicEventStream(ctx context.Context, sessionID string, body io.Reader, callbacks modelCallbacks) (*ParsedModelOutput, error) {
	return readAnthropicEventStreamWithCapture(ctx, sessionID, body, callbacks, &streamAttemptCapture{})
}

func readAnthropicEventStreamWithCapture(ctx context.Context, sessionID string, body io.Reader, callbacks modelCallbacks, capture *streamAttemptCapture, ertbActiveOpt ...bool) (*ParsedModelOutput, error) {
	ertbActive := len(ertbActiveOpt) > 0 && ertbActiveOpt[0]
	acc := NewStreamAccumulatorForTransport(sessionID, callbacks.emit, ertbActive)
	acc.requireNativeIdentity = !ertbActive
	blocks := make(map[int]map[string]any)
	var eventName string
	var data strings.Builder
	completed := false
	usage := map[string]any{}
	sawStartUsage := false
	sawDeltaUsage := false
	providerRespID := ""
	streamedBytes := 0
	syncCapture := func(interrupted bool) {
		if capture == nil {
			return
		}
		pt := int(numberValue(usage["prompt_tokens"]))
		ct := int(numberValue(usage["completion_tokens"]))
		cached := int(numberValue(usage["cached_tokens"]))
		usageProvided := sawStartUsage || sawDeltaUsage
		partialUsage := sawStartUsage && (!sawDeltaUsage || !completed)
		capture.ProviderResponseID = providerRespID
		capture.OutputBytes = streamedBytes
		capture.StreamInterrupted = interrupted
		capture.PartialUsage = partialUsage
		capture.Usage = ModelUsage{
			UsageProvided:    usageProvided,
			PromptTokens:     pt,
			CompletionTokens: ct,
			CachedTokens:     cached,
			TotalTokens:      pt + ct,
		}
	}
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	process := func() error {
		if data.Len() == 0 {
			eventName = ""
			return nil
		}
		var payload map[string]any
		if err := json.Unmarshal([]byte(data.String()), &payload); err != nil {
			return fmt.Errorf("invalid Anthropic SSE payload: %w", err)
		}
		data.Reset()
		switch eventName {
		case "message_start":
			msg, _ := payload["message"].(map[string]any)
			if id, _ := msg["id"].(string); strings.TrimSpace(id) != "" {
				providerRespID = strings.TrimSpace(id)
			}
			if u, ok := msg["usage"].(map[string]any); ok {
				sawStartUsage = true
				usage["prompt_tokens"] = numberValue(u["input_tokens"]) + numberValue(u["cache_read_input_tokens"]) + numberValue(u["cache_creation_input_tokens"])
				usage["cached_tokens"] = numberValue(u["cache_read_input_tokens"])
				if outTok := numberValue(u["output_tokens"]); outTok > 0 {
					usage["completion_tokens"] = outTok
				}
			}
		case "content_block_start":
			index := int(numberValue(payload["index"]))
			block, _ := payload["content_block"].(map[string]any)
			blocks[index] = block
			if block != nil && block["type"] == "tool_use" {
				acc.IngestDelta(map[string]any{"tool_calls": []any{map[string]any{"index": index, "id": block["id"], "function": map[string]any{"name": block["name"]}}}})
			}
		case "content_block_delta":
			index := int(numberValue(payload["index"]))
			delta, _ := payload["delta"].(map[string]any)
			if delta == nil {
				break
			}
			switch delta["type"] {
			case "text_delta":
				if txt, _ := delta["text"].(string); txt != "" {
					streamedBytes += len(txt)
				}
				acc.IngestDelta(map[string]any{"content": delta["text"]})
			case "thinking_delta":
				if th, _ := delta["thinking"].(string); th != "" {
					streamedBytes += len(th)
				}
				acc.IngestDelta(map[string]any{"reasoning_content": delta["thinking"]})
			case "input_json_delta":
				block := blocks[index]
				if block == nil || block["type"] != "tool_use" {
					return fmt.Errorf("Anthropic streamed tool arguments before tool_use block")
				}
				if pj, _ := delta["partial_json"].(string); pj != "" {
					streamedBytes += len(pj)
				}
				acc.IngestDelta(map[string]any{"tool_calls": []any{map[string]any{"index": index, "function": map[string]any{"arguments": delta["partial_json"]}}}})
			}
		case "message_delta":
			delta, _ := payload["delta"].(map[string]any)
			if delta != nil {
				switch delta["stop_reason"] {
				case "tool_use":
					acc.IngestFinishReason("tool_calls")
				case "end_turn":
					acc.IngestFinishReason("stop")
				case "max_tokens":
					acc.IngestFinishReason("length")
				}
			}
			if u, ok := payload["usage"].(map[string]any); ok {
				sawDeltaUsage = true
				usage["completion_tokens"] = u["output_tokens"]
			}
		case "error":
			syncCapture(true)
			return fmt.Errorf("Anthropic stream error: %v", payload["error"])
		case "message_stop":
			completed = true
		}
		syncCapture(!completed)
		eventName = ""
		return nil
	}
	for scanner.Scan() {
		if err := ctx.Err(); err != nil {
			syncCapture(true)
			return nil, err
		}
		line := scanner.Text()
		if line == "" {
			if err := process(); err != nil {
				syncCapture(true)
				return nil, err
			}
			continue
		}
		if strings.HasPrefix(line, "event:") {
			eventName = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		} else if strings.HasPrefix(line, "data:") {
			if data.Len() > 0 {
				data.WriteByte('\n')
			}
			data.WriteString(strings.TrimSpace(strings.TrimPrefix(line, "data:")))
		}
	}
	if err := scanner.Err(); err != nil {
		syncCapture(true)
		return nil, fmt.Errorf("read Anthropic event stream: %w", err)
	}
	if data.Len() > 0 {
		if err := process(); err != nil {
			syncCapture(true)
			return nil, err
		}
	}
	if !completed {
		syncCapture(true)
		return nil, fmt.Errorf("Anthropic stream ended without message_stop")
	}
	syncCapture(false)
	content, thinking, calls, raw, err := acc.Finalize()
	if err != nil {
		return nil, err
	}
	norm := normalizeProviderModelOutput(ctx, content, thinking, calls, ertbActive, raw)
	raw = norm.RawMessage
	raw["usage"] = usage
	raw["finish_reason"] = acc.GetFinishReason()
	promptTokens := int(numberValue(usage["prompt_tokens"]))
	completionTokens := int(numberValue(usage["completion_tokens"]))
	cachedTokens := int(numberValue(usage["cached_tokens"]))
	finalUsageProvided := sawDeltaUsage && completed
	return &ParsedModelOutput{
		TurnProposal:           norm.TurnProposal,
		TurnContractStatus:     norm.TurnContractStatus,
		TurnContractIssue:      norm.TurnContractIssue,
		ThinkingText:           norm.ThinkingText,
		ContentText:            norm.ContentText,
		ERTBWire:               norm.ERTBWire,
		ToolCalls:              norm.ToolCalls,
		ProtocolError:          norm.ProtocolError,
		ProtocolErrors:         norm.ProtocolErrors,
		RejectedProtocolText:   norm.RejectedProtocolText,
		RequestedOutputMode:    norm.RequestedOutputMode,
		OrchestratorModeSource: norm.OrchestratorModeSource,
		ResolvedOutputMode:     norm.ResolvedOutputMode,
		GatewayModeSource:      norm.GatewayModeSource,
		RawMessage:             raw,
		FinishReason:           acc.GetFinishReason(),
		Usage:                  &ModelUsage{SessionID: sessionID, ProviderResponseID: providerRespID, Model: "", UsageProvided: finalUsageProvided, PromptTokens: promptTokens, CompletionTokens: completionTokens, CachedTokens: cachedTokens, TotalTokens: promptTokens + completionTokens},
	}, nil
}

// [numberValue] Tác dụng: Xử lý nghiệp vụ number value | Tệp: internal/agent/providers.go.
func numberValue(value any) float64 {
	switch n := value.(type) {
	case float64:
		return n
	case int:
		return float64(n)
	default:
		return 0
	}
}

// -----------------------------------------------------------------------------
// Section: gemini_client.go
// -----------------------------------------------------------------------------

const defaultGeminiBaseURL = "https://generativelanguage.googleapis.com/v1beta"

// [geminiFunctionCall] Cấu trúc dữ liệu (struct) biểu diễn gemini function call (internal/agent/providers.go).
type geminiFunctionCall struct {
	ID   string         `json:"id"`
	Name string         `json:"name"`
	Args map[string]any `json:"args"`
}

// [isNativeGeminiEndpoint] Tác dụng: Kiểm tra điều kiện native gemini endpoint | Gọi tới: url.Parse, u.Hostname.
func isNativeGeminiEndpoint(baseURL string) bool {
	u, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil {
		return false
	}
	path := strings.ToLower(strings.TrimRight(u.Path, "/"))
	if strings.Contains(path, "/openai") || strings.Contains(path, "/endpoints/") {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "generativelanguage.googleapis.com" || host == "aiplatform.googleapis.com"
}

// [normalizeGeminiEndpoint] Tác dụng: Chuẩn hóa dữ liệu gemini endpoint | Gọi tới: url.Parse, url.PathEscape, u.Query, query.Set, query.Encode, u.String.
func normalizeGeminiEndpoint(baseURL, model string) (string, error) {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if baseURL == "" {
		baseURL = defaultGeminiBaseURL
	}
	u, err := url.Parse(baseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("invalid Gemini base URL")
	}
	path := strings.TrimRight(u.Path, "/")
	if strings.HasSuffix(strings.ToLower(path), "/openai") {
		return "", fmt.Errorf("Gemini native endpoint cannot use the OpenAI compatibility path")
	}
	lowerPath := strings.ToLower(path)
	hasVersion := strings.Contains(lowerPath, "/v1/") || strings.Contains(lowerPath, "/v1beta") || strings.Contains(lowerPath, "/v1alpha")
	if !hasVersion {
		path += "/v1beta"
	}
	if strings.Contains(strings.ToLower(u.Host), "aiplatform.googleapis.com") && !strings.HasSuffix(strings.ToLower(path), "/publishers/google") {
		path += "/publishers/google"
	}
	u.Path = strings.TrimRight(path, "/")
	model = strings.TrimSpace(model)
	for _, prefix := range []string{"google/", "gemini/"} {
		if strings.HasPrefix(strings.ToLower(model), prefix) {
			model = model[len(prefix):]
			break
		}
	}
	if model == "" || strings.Contains(model, "/") || strings.ContainsAny(model, "?#") {
		return "", fmt.Errorf("invalid Gemini model name")
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/models/" + url.PathEscape(model) + ":streamGenerateContent"
	query := u.Query()
	query.Set("alt", "sse")
	u.RawQuery = query.Encode()
	return u.String(), nil
}

// [geminiRequiresToolCallIDs] Tác dụng: Xử lý nghiệp vụ gemini requires công cụ (Tool Call) call ids | Tệp: internal/agent/providers.go.
func geminiRequiresToolCallIDs(model string) bool {
	model = strings.ToLower(strings.TrimSpace(model))
	for _, prefix := range []string{"google/", "gemini/"} {
		model = strings.TrimPrefix(model, prefix)
	}
	if strings.HasSuffix(model, "-latest") {
		return true
	}
	if !strings.HasPrefix(model, "gemini-") {
		return false
	}
	majorText := strings.TrimPrefix(model, "gemini-")
	majorText, _, _ = strings.Cut(majorText, ".")
	majorText, _, _ = strings.Cut(majorText, "-")
	major, err := strconv.Atoi(majorText)
	return err == nil && major >= 3
}

// [callGeminiNative] Tác dụng: Gọi kết nối tới gemini native | Gọi tới: normalizeGeminiEndpoint, geminiRequestBody, json.Marshal, http.NewRequestWithContext, Set, anthropicHTTPClient, client.Do, callbacks.captureRateLimits, io.ReadAll, parseRateLimitDetails, Close, callbacks.emit, ctx.Err, readGeminiEventStream, parseModelRateLimitHeaders.
func callGeminiNative(ctx context.Context, sessionID string, cfg AgentRuntimeConfig, messages, tools []map[string]any, requireToolChoice bool, callbacks modelCallbacks) (*ParsedModelOutput, error) {
	endpoint, err := normalizeGeminiEndpoint(cfg.BaseURL, cfg.Model)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(cfg.APIKey) == "" {
		return nil, fmt.Errorf("Gemini native API requires an API key")
	}
	body, err := geminiRequestBody(cfg, messages, tools, requireToolChoice)
	if err != nil {
		return nil, err
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("encode Gemini request: %w", err)
	}
	imgCount := imageBlockCount(messages)
	outputLimit := cfg.MaxOutputTokens
	if outputLimit <= 0 {
		outputLimit = DefaultOutputTokenLimit(cfg.BaseURL)
	}
	if genCfg, ok := body["generationConfig"].(map[string]any); ok {
		if lim, ok := requestTokenLimit(genCfg["maxOutputTokens"]); ok && lim > 0 {
			outputLimit = lim
		}
	}
	buildReq := func(reqCtx context.Context) (*http.Request, error) {
		req, reqErr := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, bytes.NewReader(payload))
		if reqErr != nil {
			return nil, reqErr
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "text/event-stream")
		req.Header.Set("x-goog-api-key", cfg.APIKey)
		return req, nil
	}

	var curAttempt *modelHTTPAttempt
	var resp *http.Response
	var capturedLimits *ModelRateLimitState
	var retryWaited time.Duration
	schemaRecovered := false
	for retries := 0; ; retries++ {
		curAttempt, resp, err = doTrackedModelAttempt(ctx, cfg, "gemini-native", sessionID, &callbacks, endpoint, payload, imgCount, outputLimit, buildReq)
		if err != nil {
			if strings.Contains(err.Error(), "GLOBAL_TOKEN_BUDGET_EXCEEDED") || strings.Contains(err.Error(), "LOCAL_ONLY_BLOCKED") || isRedirectPolicyBlockError(err) || errors.Is(err, ErrProviderDailyQuotaExhausted) || isProviderPhaseTimeout(err) || modelRequestGuardFromContext(ctx) != nil {
				return nil, err
			}
			return nil, fmt.Errorf("Gemini request failed: %w", err)
		}
		if st := callbacks.captureRateLimits(sessionID, "gemini-native", cfg.Model, resp.Header); st != nil {
			capturedLimits = st
		}
		if resp.StatusCode == http.StatusBadRequest {
			errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
			curAttempt.FinishHTTPError(resp.StatusCode, errBody, 0, false, false)
			providerErr := parseProviderErrorFromBody("Gemini API", resp.StatusCode, errBody)
			if !schemaRecovered && recoverGeminiDeclaration(body, tools, providerErr) {
				payload, err = json.Marshal(body)
				if err != nil {
					return nil, fmt.Errorf("encode Gemini schema recovery: %w", err)
				}
				schemaRecovered = true
				callbacks.emit("provider_schema_recovery", sessionID, map[string]any{"http_status": providerErr.HTTPStatus, "reason": providerErr.ProviderStatus})
				continue
			}
			return nil, providerErr
		}
		if resp.StatusCode == http.StatusTooManyRequests {
			errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
			delay, providerMessage := parseRateLimitDetails(errBody, resp.Header.Get("Retry-After"))
			daily := delay >= 10*time.Minute || strings.Contains(strings.ToLower(providerMessage), "per day") || strings.Contains(strings.ToLower(providerMessage), "requestsperday")
			curAttempt.FinishHTTPError(resp.StatusCode, errBody, delay, true, daily)
			resp = nil
			curAttempt = nil
			if daily || len(cfg.FallbackModels) > 0 || retries >= 2 || delay <= 0 || delay > time.Minute || retryWaited+delay > 2*time.Minute {
				return nil, &providerRateLimitError{
					message:    fmt.Sprintf("Gemini rate-limited the request (HTTP 429): %s", strings.TrimSpace(providerMessage)),
					retryAfter: delay,
				}
			}
			callbacks.emit("status", sessionID, fmt.Sprintf("Gemini rate-limited the request; retrying in %s (%d/2).", formatRetryDelay(delay), retries+1))
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(delay + 100*time.Millisecond):
			}
			retryWaited += delay
			continue
		}
		if resp.StatusCode == http.StatusRequestTimeout || resp.StatusCode >= 500 {
			errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
			curAttempt.FinishHTTPError(resp.StatusCode, errBody, 0, false, false)
			status := resp.StatusCode
			resp = nil
			curAttempt = nil
			if len(cfg.FallbackModels) > 0 || retries >= 2 || ctx.Err() != nil {
				return nil, parseProviderErrorFromBody("Gemini API", status, errBody)
			}
			delay := 750 * time.Millisecond * time.Duration(1<<retries)
			callbacks.emit("status", sessionID, fmt.Sprintf("Gemini is temporarily unavailable; retrying in %s (%d/2).", delay, retries+1))
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(delay):
			}
			continue
		}
		break
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		message, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		curAttempt.FinishHTTPError(resp.StatusCode, message, 0, false, false)
		return nil, parseProviderErrorFromBody("Gemini API", resp.StatusCode, message)
	}
	if !strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "text/event-stream") {
		message, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		curAttempt.FinishHTTPError(http.StatusBadGateway, message, 0, false, false)
		return nil, fmt.Errorf("Gemini returned a non-streaming response: %s", strings.TrimSpace(string(message)))
	}
	capture := &streamAttemptCapture{}
	ertbActive := usesERTBTextTransport(cfg) && len(tools) > 0
	output, err := readGeminiEventStreamWithCapture(ctx, sessionID, resp.Body, callbacks, capture, ertbActive)
	if capturedLimits == nil {
		capturedLimits = parseModelRateLimitHeaders(resp.Header)
	}
	finalUsage := curAttempt.FinishResponse(capture, err, capturedLimits)
	if err != nil {
		return nil, err
	}
	if output != nil {
		output.Usage = finalUsage
	}
	return output, nil
}

// [geminiRequestBody] Tác dụng: Xử lý nghiệp vụ gemini request body | Gọi tới: geminiRequiresToolCallIDs, formatOpenAIMessages, geminiContentParts, json.Unmarshal, geminiThoughtSignature, geminiFunctionResponse, sanitizeGeminiSchema, ApplyGeminiThinking.
func geminiRequestBody(cfg AgentRuntimeConfig, messages, tools []map[string]any, requireToolChoice bool) (map[string]any, error) {
	toolErrors := collectToolErrorMap(messages)
	ertbActive := usesERTBTextTransport(cfg) && len(tools) > 0
	useNativeTools := len(tools) > 0 && !ertbActive
	formatted := formatOpenAIMessages(messages, useNativeTools || isNativeToolTransport(cfg), cfg.WorkspaceRoot)
	if ertbActive {
		formatted = addERTBUltraToolProtocol(formatted, tools)
	}
	contents := make([]map[string]any, 0, len(messages))
	toolNames := make(map[string]string)
	includeToolIDs := geminiRequiresToolCallIDs(cfg.Model)
	var systemParts []map[string]any
	for _, message := range formatted {
		role, _ := message["role"].(string)
		switch role {
		case "system", "developer":
			if text, ok := message["content"].(string); ok && strings.TrimSpace(text) != "" {
				systemParts = append(systemParts, map[string]any{"text": text})
			}
		case "user", "assistant":
			geminiRole := "user"
			if role == "assistant" {
				geminiRole = "model"
			}
			parts := geminiContentParts(message["content"])
			calls, _ := message["tool_calls"].([]any)
			if calls == nil {
				if typed, ok := message["tool_calls"].([]map[string]any); ok {
					calls = make([]any, len(typed))
					for i := range typed {
						calls[i] = typed[i]
					}
				}
			}
			if len(calls) > 0 {
				for _, raw := range calls {
					call, ok := raw.(map[string]any)
					if !ok {
						continue
					}
					id, _ := call["id"].(string)
					function, _ := call["function"].(map[string]any)
					name, _ := function["name"].(string)
					args := map[string]any{}
					switch rawArgs := function["arguments"].(type) {
					case string:
						if rawArgs != "" {
							if err := json.Unmarshal([]byte(rawArgs), &args); err != nil {
								return nil, fmt.Errorf("invalid arguments for Gemini tool %q: %w", name, err)
							}
						}
					case map[string]any:
						args = rawArgs
					}
					if name != "" {
						functionCall := map[string]any{"name": name, "args": args}
						if id != "" {
							functionCall["id"] = id
							toolNames[id] = name
						}
						if !includeToolIDs {
							delete(functionCall, "id")
						}
						part := map[string]any{"functionCall": functionCall}
						if sig := geminiThoughtSignature(call["extra_content"]); sig != "" {
							part["thoughtSignature"] = sig
						}
						parts = append(parts, part)
					}
				}
			}
			if len(parts) > 0 {
				if len(contents) > 0 && contents[len(contents)-1]["role"] == geminiRole {
					if prevParts, ok := contents[len(contents)-1]["parts"].([]any); ok {
						contents[len(contents)-1]["parts"] = append(prevParts, parts...)
					} else {
						contents = append(contents, map[string]any{"role": geminiRole, "parts": parts})
					}
				} else {
					contents = append(contents, map[string]any{"role": geminiRole, "parts": parts})
				}
			}
		case "tool":
			id, _ := message["tool_call_id"].(string)
			name := toolNames[id]
			if name == "" {
				return nil, fmt.Errorf("Gemini tool result %q has no matching function call", id)
			}
			respPayload := geminiFunctionResponse(message["content"])
			if isErr, ok := message["is_error"].(bool); (ok && isErr) || toolErrors[id] {
				if _, hasErr := respPayload["error"]; !hasErr {
					respPayload["is_error"] = true
				}
			}
			response := map[string]any{"name": name, "response": respPayload}
			if includeToolIDs && id != "" {
				response["id"] = id
			}
			part := map[string]any{"functionResponse": response}
			if len(contents) > 0 && contents[len(contents)-1]["role"] == "user" {
				if prevParts, ok := contents[len(contents)-1]["parts"].([]any); ok {
					contents[len(contents)-1]["parts"] = append(prevParts, part)
				} else {
					contents = append(contents, map[string]any{"role": "user", "parts": []any{part}})
				}
			} else {
				contents = append(contents, map[string]any{"role": "user", "parts": []any{part}})
			}
		}
	}
	if len(contents) == 0 {
		return nil, fmt.Errorf("Gemini request has no user content")
	}
	body := map[string]any{"contents": contents}
	if len(systemParts) > 0 {
		body["systemInstruction"] = map[string]any{"parts": systemParts}
	}
	maxOutput := cfg.MaxOutputTokens
	if maxOutput <= 0 {
		maxOutput = DefaultOutputTokenLimit(cfg.BaseURL)
	}
	body["generationConfig"] = map[string]any{"maxOutputTokens": maxOutput}
	if useNativeTools {
		declarations := make([]map[string]any, 0, len(tools))
		names := make(map[string]bool, len(tools))
		for _, tool := range tools {
			function, _ := tool["function"].(map[string]any)
			if function == nil {
				return nil, fmt.Errorf("GEMINI_SCHEMA_INVALID: tool is missing a function declaration")
			}
			name, _ := function["name"].(string)
			if !geminiFunctionName.MatchString(name) {
				return nil, fmt.Errorf("GEMINI_SCHEMA_INVALID: invalid function name %q", name)
			}
			if names[name] {
				return nil, fmt.Errorf("GEMINI_SCHEMA_INVALID: duplicate function %q", name)
			}
			names[name] = true
			declaration := map[string]any{"name": name}
			if description, ok := function["description"]; ok {
				declaration["description"] = description
			}
			if parameters, ok := function["parameters"]; ok {
				canonical, wire, useJSON, _, err := prepareGeminiParameters(parameters)
				if err != nil {
					return nil, fmt.Errorf("GEMINI_SCHEMA_INVALID: %s: %w", name, err)
				}
				if useJSON {
					declaration["parametersJsonSchema"] = canonical
				} else {
					declaration["parameters"] = wire
				}
			}
			if _, hasParameters := function["parameters"]; !hasParameters {
				declaration["parameters"] = map[string]any{
					"type":       "OBJECT",
					"properties": map[string]any{},
				}
			}
			declarations = append(declarations, declaration)
		}
		if len(declarations) > 0 {
			body["tools"] = []any{map[string]any{"functionDeclarations": declarations}}
			mode := "AUTO"
			if requireToolChoice {
				mode = "ANY"
			}
			body["toolConfig"] = map[string]any{"functionCallingConfig": map[string]any{"mode": mode}}
		}
	}
	ApplyGeminiThinking(body, cfg.Model, ResolveConfiguredEffort(cfg.Model))
	return body, nil
}

// [geminiFunctionResponse] Tác dụng: Xử lý nghiệp vụ gemini function response | Gọi tới: json.Unmarshal, schemaHasLocalRef.
func geminiFunctionResponse(content any) map[string]any {
	text := fmt.Sprint(content)
	var structured map[string]any
	if strings.HasPrefix(strings.TrimSpace(text), "{") && json.Unmarshal([]byte(text), &structured) == nil && structured != nil && !schemaHasLocalRef(structured) {
		return structured
	}
	return map[string]any{"output": text}
}

// [schemaHasLocalRef] Tác dụng: Xử lý nghiệp vụ schema has local ref | Gọi tới: schemaHasLocalRef.
func schemaHasLocalRef(value any) bool {
	switch node := value.(type) {
	case map[string]any:
		if ref, ok := node["$ref"].(string); ok && strings.HasPrefix(ref, "#/") {
			return true
		}
		for _, child := range node {
			if schemaHasLocalRef(child) {
				return true
			}
		}
	case []any:
		for _, child := range node {
			if schemaHasLocalRef(child) {
				return true
			}
		}
	}
	return false
}

// [sanitizeGeminiSchema] Tác dụng: Làm sạch dữ liệu an toàn gemini schema | Gọi tới: sanitizeGeminiSchema.
func sanitizeGeminiSchema(value any) any {
	switch node := value.(type) {
	case map[string]any:
		allowed := map[string]bool{
			"type": true, "format": true, "description": true, "nullable": true, "enum": true,
			"items": true, "properties": true, "required": true, "minimum": true, "maximum": true,
			"minLength": true, "maxLength": true, "minItems": true, "maxItems": true, "pattern": true,
			"minProperties": true, "maxProperties": true, "anyOf": true, "title": true,
			"default": true, "propertyOrdering": true,
		}
		clean := make(map[string]any)

		// 1. Convert Type to UPPERCASE (OBJECT, STRING, INTEGER, NUMBER, BOOLEAN, ARRAY)
		if rawTypes, ok := node["type"].([]any); ok {
			for _, rawType := range rawTypes {
				if typeName, ok := rawType.(string); ok {
					if typeName == "null" {
						clean["nullable"] = true
						continue
					}
					clean["type"] = strings.ToUpper(typeName)
					break
				}
			}
		} else if rawTypes, ok := node["type"].([]string); ok {
			for _, typeName := range rawTypes {
				if typeName == "null" {
					clean["nullable"] = true
					continue
				}
				clean["type"] = strings.ToUpper(typeName)
				break
			}
		} else if typeName, ok := node["type"].(string); ok && typeName != "" {
			clean["type"] = strings.ToUpper(typeName)
		}

		// 2. Sanitize Properties:
		// CRITICAL: The keys of "properties" are parameter names (e.g. "path", "command"),
		// NOT schema keywords! They must be preserved and their schema values recursively sanitized.
		cleanProps := make(map[string]any)
		if rawProps, ok := node["properties"].(map[string]any); ok {
			for propName, propSchema := range rawProps {
				cleanProps[propName] = sanitizeGeminiSchema(propSchema)
			}
			clean["properties"] = cleanProps
		}

		// 3. Sanitize Items (for ARRAY types)
		if rawItems, ok := node["items"]; ok && rawItems != nil {
			clean["items"] = sanitizeGeminiSchema(rawItems)
		}

		// 4. Copy other allowed keywords
		for key, child := range node {
			if key == "type" || key == "properties" || key == "items" || key == "required" || key == "enum" {
				continue
			}
			if !allowed[key] {
				continue
			}
			if key == "anyOf" {
				clean[key] = sanitizeGeminiSchema(child)
			} else {
				clean[key] = child
			}
		}
		if values, ok := node["enum"].([]any); ok && len(values) > 0 {
			if clean["type"] == "STRING" {
				clean["enum"] = values
			} else if len(values) == 1 {
				if n, ok := values[0].(json.Number); ok {
					clean["minimum"], clean["maximum"] = n, n
				}
			}
		}

		// 5. Sanitize Required:
		// CRITICAL: Google Gemini API strictly requires that every item in "required"
		// MUST be defined in "properties". Any missing property causes HTTP 400:
		// "parameters.required[X]: property is not defined".
		var validRequired []any
		var rawReq []any
		if r, ok := node["required"].([]any); ok {
			rawReq = r
		} else if r, ok := node["required"].([]string); ok {
			rawReq = make([]any, len(r))
			for i, v := range r {
				rawReq[i] = v
			}
		}
		for _, reqItem := range rawReq {
			reqStr, ok := reqItem.(string)
			if !ok || reqStr == "" {
				continue
			}
			if _, exists := cleanProps[reqStr]; exists {
				validRequired = append(validRequired, reqStr)
			}
		}
		if len(validRequired) > 0 {
			clean["required"] = validRequired
		}

		// 6. Default type to OBJECT if properties are present but type was omitted
		if clean["type"] == nil || clean["type"] == "" {
			if len(cleanProps) > 0 {
				clean["type"] = "OBJECT"
			}
		}

		return clean
	case []any:
		clean := make([]any, len(node))
		for i, child := range node {
			clean[i] = sanitizeGeminiSchema(child)
		}
		return clean
	case []string:
		clean := make([]any, len(node))
		for i, child := range node {
			clean[i] = child
		}
		return clean
	default:
		return value
	}
}

// [geminiContentParts] Tác dụng: Xử lý nghiệp vụ gemini content parts | Gọi tới: DecodeString, geminiContentParts.
func geminiContentParts(content any) []any {
	var parts []any
	switch value := content.(type) {
	case string:
		if value != "" {
			parts = append(parts, map[string]any{"text": value})
		}
	case []any:
		for _, raw := range value {
			block, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			if block["type"] == "text" {
				if text, ok := block["text"].(string); ok {
					parts = append(parts, map[string]any{"text": text})
				}
				continue
			}
			if block["type"] != "image_url" {
				continue
			}
			imageURL, _ := block["image_url"].(map[string]any)
			dataURL, _ := imageURL["url"].(string)
			header, data, ok := strings.Cut(dataURL, ",")
			if !ok || !strings.HasPrefix(strings.ToLower(header), "data:image/") || !strings.Contains(strings.ToLower(header), ";base64") {
				continue
			}
			if _, err := base64.StdEncoding.DecodeString(data); err != nil {
				continue
			}
			mimeType := strings.TrimSuffix(strings.TrimPrefix(header, "data:"), ";base64")
			parts = append(parts, map[string]any{"inlineData": map[string]any{"mimeType": mimeType, "data": data}})
		}
	case []map[string]any:
		for _, block := range value {
			parts = append(parts, geminiContentParts([]any{block})...)
		}
	}
	return parts
}

// [readGeminiEventStream] Tác dụng: Đọc dữ liệu gemini sự kiện hệ thống luồng dữ liệu SSE Stream | Gọi tới: bufio.NewScanner, scanner.Buffer, scanner.Scan, ctx.Err, scanner.Text, data.Len, data.WriteByte, data.WriteString, ingestGeminiChunk, data.Reset, scanner.Err, json.Marshal.
func readGeminiEventStream(ctx context.Context, sessionID string, source io.Reader, callbacks modelCallbacks) (*ParsedModelOutput, error) {
	return readGeminiEventStreamWithCapture(ctx, sessionID, source, callbacks, &streamAttemptCapture{})
}

func readGeminiEventStreamWithCapture(ctx context.Context, sessionID string, source io.Reader, callbacks modelCallbacks, capture *streamAttemptCapture, ertbActiveOpt ...bool) (*ParsedModelOutput, error) {
	ertbActive := len(ertbActiveOpt) > 0 && ertbActiveOpt[0]
	output := &ParsedModelOutput{RawMessage: map[string]any{}, Usage: &ModelUsage{}}
	reqMode, _ := TurnOutputModeFromContext(ctx)
	streamFilter := newIncrementalStreamFilterForTransport(reqMode, ertbActive)
	var contentBuf, thinkingBuf strings.Builder
	scanner := bufio.NewScanner(source)
	scanner.Buffer(make([]byte, 64*1024), 8*1024*1024)
	var data strings.Builder
	var calls []ToolCall
	callSlots := make(map[string]int)
	syncCapture := func(interrupted bool) {
		if capture == nil {
			return
		}
		if output.Usage != nil {
			capture.Usage = *output.Usage
			capture.PartialUsage = interrupted && output.Usage.UsageProvided && output.FinishReason == "" && output.Usage.CompletionTokens == 0
			if capture.ProviderResponseID == "" && output.Usage.ProviderResponseID != "" {
				capture.ProviderResponseID = output.Usage.ProviderResponseID
			}
		}
		capture.OutputBytes = contentBuf.Len() + thinkingBuf.Len()
		capture.StreamInterrupted = interrupted
	}
	for scanner.Scan() {
		if err := ctx.Err(); err != nil {
			syncCapture(true)
			return nil, err
		}
		line := scanner.Text()
		if strings.HasPrefix(line, "data:") {
			if data.Len() > 0 {
				data.WriteByte('\n')
			}
			data.WriteString(strings.TrimSpace(strings.TrimPrefix(line, "data:")))
			continue
		}
		if line != "" || data.Len() == 0 {
			continue
		}
		if err := ingestGeminiChunk(data.String(), output, &contentBuf, &thinkingBuf, streamFilter, &calls, callSlots, callbacks, sessionID); err != nil {
			syncCapture(true)
			return nil, err
		}
		syncCapture(false)
		data.Reset()
	}
	if err := scanner.Err(); err != nil {
		syncCapture(true)
		return nil, fmt.Errorf("read Gemini stream: %w", err)
	}
	if data.Len() > 0 {
		if err := ingestGeminiChunk(data.String(), output, &contentBuf, &thinkingBuf, streamFilter, &calls, callSlots, callbacks, sessionID); err != nil {
			syncCapture(true)
			return nil, err
		}
	}
	if output.FinishReason == "" {
		syncCapture(true)
		return nil, fmt.Errorf("Gemini stream ended without a completion reason")
	}
	output.ContentText = contentBuf.String()
	output.ThinkingText = thinkingBuf.String()
	syncCapture(false)
	if streamFilter.ertbGateway != nil {
		_ = streamFilter.ertbGateway.Finalize()
	}
	norm := normalizeProviderModelOutput(ctx, output.ContentText, output.ThinkingText, calls, ertbActive, map[string]any{"role": "assistant"})
	output.TurnProposal = norm.TurnProposal
	output.TurnContractStatus = norm.TurnContractStatus
	output.TurnContractIssue = norm.TurnContractIssue
	output.ContentText = norm.ContentText
	output.ThinkingText = norm.ThinkingText
	output.ERTBWire = norm.ERTBWire
	output.ToolCalls = norm.ToolCalls
	output.ProtocolError = norm.ProtocolError
	output.ProtocolErrors = norm.ProtocolErrors
	output.RejectedProtocolText = norm.RejectedProtocolText
	output.RequestedOutputMode = norm.RequestedOutputMode
	output.OrchestratorModeSource = norm.OrchestratorModeSource
	output.ResolvedOutputMode = norm.ResolvedOutputMode
	output.GatewayModeSource = norm.GatewayModeSource
	output.RawMessage = norm.RawMessage
	return output, nil
}

// [ingestGeminiChunk] Tác dụng: Xử lý nghiệp vụ ingest gemini chunk | Gọi tới: json.Unmarshal, callbacks.emit, upsertGeminiFunctionCall, normalizeGeminiFinishReason.
func ingestGeminiChunk(raw string, output *ParsedModelOutput, contentBuf, thinkingBuf *strings.Builder, streamFilter *incrementalStreamFilter, calls *[]ToolCall, callSlots map[string]int, callbacks modelCallbacks, sessionID string) error {
	var chunk struct {
		Candidates []struct {
			Content struct {
				Parts []struct {
					Text             string              `json:"text"`
					Thought          bool                `json:"thought"`
					FunctionCall     *geminiFunctionCall `json:"functionCall"`
					ThoughtSignature string              `json:"thoughtSignature"`
				} `json:"parts"`
			} `json:"content"`
			FinishReason string `json:"finishReason"`
		} `json:"candidates"`
		Usage *struct {
			Prompt     *int `json:"promptTokenCount"`
			Completion *int `json:"candidatesTokenCount"`
			Total      *int `json:"totalTokenCount"`
			Thoughts   *int `json:"thoughtsTokenCount"`
			Cached     *int `json:"cachedContentTokenCount"`
		} `json:"usageMetadata"`
		Error *struct {
			Code    int    `json:"code"`
			Status  string `json:"status"`
			Message string `json:"message"`
		} `json:"error"`
		ResponseID string `json:"responseId"`
	}
	if err := json.Unmarshal([]byte(raw), &chunk); err != nil {
		return fmt.Errorf("decode Gemini stream event: %w", err)
	}
	if strings.TrimSpace(chunk.ResponseID) != "" && output.Usage != nil && output.Usage.ProviderResponseID == "" {
		output.Usage.ProviderResponseID = strings.TrimSpace(chunk.ResponseID)
	}
	if chunk.Error != nil {
		return &ProviderError{
			Provider:       "Gemini stream",
			HTTPStatus:     chunk.Error.Code,
			ProviderStatus: strings.TrimSpace(chunk.Error.Status),
			Message:        strings.TrimSpace(chunk.Error.Message),
		}
	}
	for candidateIndex, candidate := range chunk.Candidates {
		for partIndex, part := range candidate.Content.Parts {
			if part.Text != "" {
				if part.Thought {
					thinkingBuf.WriteString(part.Text)
					callbacks.emit("thinking", sessionID, part.Text)
					callbacks.emit("thought_stream", sessionID, map[string]any{
						"delta": part.Text,
						"full":  thinkingBuf.String(),
					})
				} else {
					contentBuf.WriteString(part.Text)
					visible := ""
					if streamFilter != nil {
						streamFilter.Ingest(part.Text)
						visible = streamFilter.VisibleStream()
					} else {
						visible = contentBuf.String()
					}
					if visible != "" {
						callbacks.emit("token", sessionID, part.Text)
						callbacks.emit("content_stream", sessionID, map[string]any{
							"delta": part.Text,
							"full":  visible,
						})
					}
				}
			}
			if function := part.FunctionCall; function != nil && function.Name != "" {
				key := function.ID
				if key == "" {
					key = fmt.Sprintf("candidate:%d:part:%d", candidateIndex, partIndex)
				}
				upsertGeminiFunctionCall(calls, callSlots, key, *function, part.ThoughtSignature)
			}
		}
		if candidate.FinishReason != "" {
			output.FinishReason = normalizeGeminiFinishReason(candidate.FinishReason)
		}
	}
	if chunk.Usage != nil && (chunk.Usage.Prompt != nil || chunk.Usage.Completion != nil || chunk.Usage.Total != nil || chunk.Usage.Thoughts != nil) {
		pt, ct, th, ca := 0, 0, 0, 0
		if chunk.Usage.Prompt != nil {
			pt = *chunk.Usage.Prompt
		}
		if chunk.Usage.Completion != nil {
			ct = *chunk.Usage.Completion
		}
		if chunk.Usage.Thoughts != nil {
			th = *chunk.Usage.Thoughts
		}
		if chunk.Usage.Cached != nil {
			ca = *chunk.Usage.Cached
		}
		tot := pt + ct + th
		if chunk.Usage.Total != nil && (*chunk.Usage.Total > 0 || (pt == 0 && ct == 0 && th == 0)) {
			tot = *chunk.Usage.Total
		}
		output.Usage.UsageProvided = true
		output.Usage.PromptTokens = pt
		output.Usage.CompletionTokens = ct + th
		output.Usage.ReasoningTokens = th
		output.Usage.CachedTokens = ca
		output.Usage.TotalTokens = tot
	}
	return nil
}

// [normalizeGeminiFinishReason] Tác dụng: Chuẩn hóa dữ liệu gemini finish reason | Tệp: internal/agent/providers.go.
func normalizeGeminiFinishReason(reason string) string {
	switch strings.ToUpper(reason) {
	case "MAX_TOKENS", "CONTINUATION":
		return "length"
	case "SAFETY", "RECITATION":
		return "content_filter"
	case "STOP", "OTHER":
		return "stop"
	default:
		return strings.ToLower(reason)
	}
}

// [upsertGeminiFunctionCall] Tác dụng: Xử lý nghiệp vụ upsert gemini function call | Gọi tới: geminiThoughtSignatureExtra, UnixNano.
func upsertGeminiFunctionCall(calls *[]ToolCall, slots map[string]int, key string, function geminiFunctionCall, signature string) {
	if index, exists := slots[key]; exists {
		if (*calls)[index].Arguments == nil {
			(*calls)[index].Arguments = make(map[string]any)
		}
		for name, value := range function.Args {
			(*calls)[index].Arguments[name] = value
		}
		if signature != "" {
			(*calls)[index].ExtraContent = geminiThoughtSignatureExtra(signature)
		}
		return
	}
	id := function.ID
	if id == "" {
		id = fmt.Sprintf("gemini_call_%d_%d", time.Now().UnixNano(), len(*calls)+1)
	}
	call := ToolCall{ID: id, Name: function.Name, Arguments: function.Args}
	if signature != "" {
		call.ExtraContent = geminiThoughtSignatureExtra(signature)
	}
	*calls = append(*calls, call)
	slots[key] = len(*calls) - 1
}

// [geminiThoughtSignature] Tác dụng: Xử lý nghiệp vụ gemini thought signature | Tệp: internal/agent/providers.go.
func geminiThoughtSignature(extra any) string {
	values, _ := extra.(map[string]any)
	google, _ := values["google"].(map[string]any)
	for _, candidate := range []any{google["thought_signature"], google["thoughtSignature"], values["thought_signature"], values["thoughtSignature"]} {
		if signature, ok := candidate.(string); ok && signature != "" {
			return signature
		}
	}
	return "skip_thought_signature_validator"
}

// [geminiThoughtSignatureExtra] Tác dụng: Xử lý nghiệp vụ gemini thought signature extra | Tệp: internal/agent/providers.go.
func geminiThoughtSignatureExtra(signature string) map[string]any {
	return map[string]any{"google": map[string]any{"thought_signature": signature}}
}

// -----------------------------------------------------------------------------
// Section: openai_responses.go
// -----------------------------------------------------------------------------

// [openAIResponsesProvider] Cấu trúc dữ liệu (struct) biểu diễn open ai responses nhà cung cấp AI (Provider) (internal/agent/providers.go).
type openAIResponsesProvider struct{}

// [openAIResponsesProvider.Name] Tác dụng: Xử lý nghiệp vụ name | Tệp: internal/agent/providers.go.
func (openAIResponsesProvider) Name() string { return "openai-responses" }

// [openAIResponsesProvider.Supports] Tác dụng: Xử lý nghiệp vụ supports | Gọi tới: isAzureOpenAIConfig, url.Parse, u.Hostname.
func (openAIResponsesProvider) Supports(cfg AgentRuntimeConfig) bool {
	if isAzureOpenAIConfig(cfg) {
		return false
	}
	provider := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(cfg.ProviderID), "_", "-"))
	if provider == "openai-responses" || provider == "responses" {
		return true
	}
	u, err := url.Parse(strings.TrimSpace(cfg.BaseURL))
	if err != nil {
		return false
	}
	if strings.HasSuffix(strings.TrimRight(u.Path, "/"), "/responses") {
		return true
	}
	if !strings.EqualFold(u.Hostname(), "api.openai.com") {
		return false
	}
	model := strings.ToLower(strings.TrimSpace(cfg.Model))
	return strings.HasPrefix(model, "gpt-5") ||
		strings.HasPrefix(model, "gpt-4.1") ||
		strings.HasPrefix(model, "gpt-4o") ||
		strings.HasPrefix(model, "o1") ||
		strings.HasPrefix(model, "o3") ||
		strings.HasPrefix(model, "o4")
}

// [openAIResponsesProvider.Complete] Tác dụng: Xử lý nghiệp vụ complete | Gọi tới: callOpenAIResponses.
func (openAIResponsesProvider) Complete(ctx context.Context, cfg AgentRuntimeConfig, sessionID string, messages, tools []map[string]any, requireToolChoice bool, callbacks modelCallbacks) (*ParsedModelOutput, error) {
	return callOpenAIResponses(ctx, cfg, sessionID, messages, tools, requireToolChoice, callbacks)
}

// [openAIResponsesEndpoint] Tác dụng: Mở phiên / tài nguyên ai responses endpoint | Gọi tới: url.Parse, u.String.
func openAIResponsesEndpoint(baseURL string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", fmt.Errorf("invalid OpenAI Responses base URL")
	}
	u.Path = strings.TrimRight(u.Path, "/")
	if strings.HasSuffix(u.Path, "/chat/completions") {
		u.Path = strings.TrimSuffix(u.Path, "/chat/completions") + "/responses"
	} else if !strings.HasSuffix(u.Path, "/responses") {
		if !strings.HasSuffix(u.Path, "/v1") {
			u.Path += "/v1"
		}
		u.Path += "/responses"
	}
	return u.String(), nil
}

// [callOpenAIResponses] Tác dụng: Gọi kết nối tới open ai responses | Gọi tới: openAIResponsesEndpoint, formatOpenAIMessages, responsesInput, DefaultOutputTokenLimit, responsesTools, json.Marshal, http.NewRequestWithContext, Set, setOpenAICompatibleAuth, Do, Close, callbacks.captureRateLimits, io.ReadAll, parseRateLimitDetails, json.Unmarshal, readOpenAIResponsesStream.
func callOpenAIResponses(ctx context.Context, cfg AgentRuntimeConfig, sessionID string, messages, tools []map[string]any, requireToolChoice bool, callbacks modelCallbacks) (*ParsedModelOutput, error) {
	endpoint, err := openAIResponsesEndpoint(cfg.BaseURL)
	if err != nil {
		return nil, err
	}
	ertbActive := usesERTBTextTransport(cfg) && len(tools) > 0
	useNativeTools := len(tools) > 0 && !ertbActive
	formatted := formatOpenAIMessages(messages, useNativeTools || isNativeToolTransport(cfg), cfg.WorkspaceRoot)
	if ertbActive {
		formatted = addERTBUltraToolProtocol(formatted, tools)
	}
	input, err := responsesInput(formatted)
	if err != nil {
		return nil, err
	}
	outputLimit := cfg.MaxOutputTokens
	if outputLimit <= 0 {
		outputLimit = DefaultOutputTokenLimit(cfg.BaseURL)
	}
	body := map[string]any{
		"model": cfg.Model, "input": input, "max_output_tokens": outputLimit, "stream": true,
	}
	if useNativeTools {
		body["tools"] = responsesTools(tools)
		body["tool_choice"] = "auto"
		if requireToolChoice {
			body["tool_choice"] = "required"
		}
	}
	data, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	imgCount := imageBlockCount(messages)
	buildReq := func(reqCtx context.Context) (*http.Request, error) {
		req, reqErr := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, bytes.NewReader(data))
		if reqErr != nil {
			return nil, reqErr
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "text/event-stream")
		setOpenAICompatibleAuth(req, cfg, cfg.APIKey)
		return req, nil
	}

	var curAttempt *modelHTTPAttempt
	var resp *http.Response
	var rateLimits *ModelRateLimitState
	for retries := 0; retries < 3; retries++ {
		curAttempt, resp, err = doTrackedModelAttempt(ctx, cfg, "openai-responses", sessionID, &callbacks, endpoint, data, imgCount, outputLimit, buildReq)
		if err != nil {
			if strings.Contains(err.Error(), "GLOBAL_TOKEN_BUDGET_EXCEEDED") || strings.Contains(err.Error(), "LOCAL_ONLY_BLOCKED") || isRedirectPolicyBlockError(err) || errors.Is(err, ErrProviderDailyQuotaExhausted) || isProviderPhaseTimeout(err) || modelRequestGuardFromContext(ctx) != nil {
				return nil, err
			}
			return nil, fmt.Errorf("OpenAI Responses request failed: %w", err)
		}
		if st := callbacks.captureRateLimits(sessionID, "openai-responses", cfg.Model, responseHeaders(resp)); st != nil {
			rateLimits = st
		}
		if resp.StatusCode == http.StatusTooManyRequests {
			responseBody, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
			retryAfter, message := parseRateLimitDetails(responseBody, resp.Header.Get("Retry-After"))
			daily := retryAfter >= 10*time.Minute || strings.Contains(strings.ToLower(message), "per day")
			curAttempt.FinishHTTPError(resp.StatusCode, responseBody, retryAfter, true, daily)
			resp = nil
			curAttempt = nil
			if daily || len(cfg.FallbackModels) > 0 || retries >= 2 || retryAfter <= 0 || retryAfter > time.Minute {
				return nil, &providerRateLimitError{message: fmt.Sprintf("OpenAI Responses rate limited the request: %s", message), retryAfter: retryAfter}
			}
			callbacks.emit("status", sessionID, fmt.Sprintf("OpenAI Responses rate-limited the request; retrying in %s (%d/2).", formatRetryDelay(retryAfter), retries+1))
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(retryAfter + 100*time.Millisecond):
			}
			continue
		}
		if resp.StatusCode >= 400 {
			responseBody, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
			curAttempt.FinishHTTPError(resp.StatusCode, responseBody, 0, false, false)
			status := resp.StatusCode
			resp = nil
			curAttempt = nil
			if (status == http.StatusRequestTimeout || status >= 500) && len(cfg.FallbackModels) == 0 && retries < 2 && ctx.Err() == nil {
				delay := 750 * time.Millisecond * time.Duration(1<<retries)
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-time.After(delay):
				}
				continue
			}
			return nil, parseProviderErrorFromBody("OpenAI Responses", status, responseBody)
		}
		break
	}
	defer resp.Body.Close()
	if !strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "text/event-stream") {
		rawBody, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
		curAttempt.FinishHTTPError(http.StatusBadGateway, rawBody, 0, false, false)
		return nil, fmt.Errorf("OpenAI Responses returned a non-streaming response")
	}
	capture := &streamAttemptCapture{}
	output, err := readOpenAIResponsesStreamWithCapture(ctx, sessionID, resp.Body, callbacks, capture, ertbActive)
	finalUsage := curAttempt.FinishResponse(capture, err, rateLimits)
	if err != nil {
		return nil, err
	}
	if output != nil {
		output.Usage = finalUsage
	}
	return output, nil
}

// [responsesInput] Tác dụng: Xử lý nghiệp vụ responses input | Gọi tới: responsesContent, responseFunctionCalls, contentText.
func responsesInput(messages []map[string]any) ([]map[string]any, error) {
	input := make([]map[string]any, 0, len(messages))
	for _, message := range messages {
		role, _ := message["role"].(string)
		switch role {
		case "system", "developer", "user", "assistant":
			content := responsesContent(message["content"], role)
			if len(content) > 0 {
				input = append(input, map[string]any{"type": "message", "role": role, "content": content})
			}
			for _, call := range responseFunctionCalls(message["tool_calls"]) {
				input = append(input, call)
			}
		case "tool":
			callID, _ := message["tool_call_id"].(string)
			if callID == "" {
				return nil, fmt.Errorf("Responses API tool result is missing tool_call_id")
			}
			toolOutput := contentText(message["content"])
			input = append(input, map[string]any{"type": "function_call_output", "call_id": callID, "output": toolOutput})
		}
	}
	return input, nil
}

// [responsesContent] Tác dụng: Xử lý nghiệp vụ responses content | Tệp: internal/agent/providers.go.
func responsesContent(content any, role string) []map[string]any {
	textType := "input_text"
	if role == "assistant" {
		textType = "output_text"
	}
	if text, ok := content.(string); ok {
		if strings.TrimSpace(text) == "" {
			return nil
		}
		return []map[string]any{{"type": textType, "text": text}}
	}
	var parts []any
	switch value := content.(type) {
	case []any:
		parts = value
	case []map[string]any:
		for _, part := range value {
			parts = append(parts, part)
		}
	default:
		return nil
	}
	result := make([]map[string]any, 0, len(parts))
	for _, raw := range parts {
		part, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		switch part["type"] {
		case "text", "input_text", "output_text":
			text, _ := part["text"].(string)
			if text != "" {
				result = append(result, map[string]any{"type": textType, "text": text})
			}
		case "image_url":
			if role != "user" {
				continue
			}
			image, _ := part["image_url"].(map[string]any)
			imageURL, _ := image["url"].(string)
			if imageURL == "" {
				imageURL, _ = part["image_url"].(string)
			}
			if imageURL != "" {
				result = append(result, map[string]any{"type": "input_image", "image_url": imageURL})
			}
		}
	}
	return result
}

// isStrictCompatibleToolSchema returns true when a JSON Schema object satisfies OpenAI's
// strict function calling requirements (additionalProperties: false and every property listed
// in required), so strict: true is enabled safely without rejecting tools with optional fields.
func isStrictCompatibleToolSchema(raw any) bool {
	schema, ok := raw.(map[string]any)
	if !ok || schema == nil {
		return false
	}
	ap, hasAP := schema["additionalProperties"]
	if !hasAP {
		return false
	}
	apBool, ok := ap.(bool)
	if !ok || apBool {
		return false
	}
	props, _ := schema["properties"].(map[string]any)
	if len(props) == 0 {
		return true
	}
	reqSet := make(map[string]bool)
	switch req := schema["required"].(type) {
	case []string:
		for _, k := range req {
			reqSet[k] = true
		}
	case []any:
		for _, item := range req {
			if k, ok := item.(string); ok {
				reqSet[k] = true
			}
		}
	}
	for k := range props {
		if !reqSet[k] {
			return false
		}
	}
	return true
}

// [responsesTools] Tác dụng: Xử lý nghiệp vụ responses danh sách công cụ (Tools) | Tệp: internal/agent/providers.go.
func responsesTools(tools []map[string]any) []map[string]any {
	result := make([]map[string]any, 0, len(tools))
	for _, tool := range tools {
		function, ok := tool["function"].(map[string]any)
		if !ok {
			continue
		}
		converted := map[string]any{"type": "function"}
		for _, key := range []string{"name", "description", "parameters", "strict"} {
			if value, exists := function[key]; exists {
				converted[key] = value
			}
		}
		if converted["parameters"] == nil {
			converted["parameters"] = map[string]any{
				"type":                 "object",
				"properties":           map[string]any{},
				"additionalProperties": false,
			}
		}
		if _, hasStrict := converted["strict"]; !hasStrict && isStrictCompatibleToolSchema(converted["parameters"]) {
			converted["strict"] = true
		}
		result = append(result, converted)
	}
	return result
}

// [responseFunctionCalls] Tác dụng: Xử lý nghiệp vụ response function calls | Gọi tới: json.Marshal, json.Unmarshal.
func responseFunctionCalls(raw any) []map[string]any {
	data, err := json.Marshal(raw)
	if err != nil || string(data) == "null" {
		return nil
	}
	var calls []struct {
		ID       string `json:"id"`
		Type     string `json:"type"`
		Function struct {
			Name      string `json:"name"`
			Arguments any    `json:"arguments"`
		} `json:"function"`
	}
	if json.Unmarshal(data, &calls) != nil {
		return nil
	}
	result := make([]map[string]any, 0, len(calls))
	for _, call := range calls {
		if call.Function.Name == "" {
			continue
		}
		arguments := call.Function.Arguments
		if text, ok := arguments.(string); !ok {
			encoded, _ := json.Marshal(arguments)
			arguments = string(encoded)
		} else if strings.TrimSpace(text) == "" {
			arguments = "{}"
		}
		result = append(result, map[string]any{"type": "function_call", "call_id": call.ID, "name": call.Function.Name, "arguments": arguments})
	}
	return result
}

// [readOpenAIResponsesStream] Tác dụng: Đọc dữ liệu open ai responses luồng dữ liệu SSE Stream | Gọi tới: bufio.NewScanner, scanner.Buffer, scanner.Scan, ctx.Err, scanner.Text, json.Unmarshal, text.WriteString, callbacks.emit, thinking.WriteString, getStreamedResponseToolCall, responseMessageFromOutput, responseUsage, scanner.Err, text.String, contentText, text.Len, completedStreamedResponseToolCalls, thinking.String.
func readOpenAIResponsesStream(ctx context.Context, sessionID string, body io.Reader, callbacks modelCallbacks) (*ParsedModelOutput, error) {
	return readOpenAIResponsesStreamWithCapture(ctx, sessionID, body, callbacks, &streamAttemptCapture{})
}

func readOpenAIResponsesStreamWithCapture(ctx context.Context, sessionID string, body io.Reader, callbacks modelCallbacks, capture *streamAttemptCapture, ertbActiveOpt ...bool) (*ParsedModelOutput, error) {
	ertbActive := len(ertbActiveOpt) > 0 && ertbActiveOpt[0]
	reqMode, _ := TurnOutputModeFromContext(ctx)
	var text strings.Builder
	var thinking strings.Builder
	streamCalls := make(map[string]*streamedResponseToolCall)
	var streamCallOrder []string
	var rawMessage map[string]any
	finishReason := ""
	var usage *ModelUsage
	var sawFinalResponseUsage bool
	var providerRespID string
	syncCapture := func(interrupted bool) {
		if capture == nil {
			return
		}
		capture.ProviderResponseID = providerRespID
		if usage != nil {
			capture.Usage = *usage
			capture.PartialUsage = interrupted && !sawFinalResponseUsage
			if capture.ProviderResponseID == "" && usage.ProviderResponseID != "" {
				capture.ProviderResponseID = usage.ProviderResponseID
			}
		}
		capture.OutputBytes = text.Len() + thinking.Len()
		capture.StreamInterrupted = interrupted
	}
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 64*1024), 5*1024*1024)
	respStreamFilter := newIncrementalStreamFilterForTransport(reqMode, ertbActive)
	for scanner.Scan() {
		select {
		case <-ctx.Done():
			syncCapture(true)
			return nil, ctx.Err()
		default:
		}
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if payload == "[DONE]" || payload == "" {
			continue
		}
		var event map[string]any
		if err := json.Unmarshal([]byte(payload), &event); err != nil {
			continue
		}
		eventType, _ := event["type"].(string)
		if response, ok := event["response"].(map[string]any); ok {
			if id, _ := response["id"].(string); strings.TrimSpace(id) != "" && providerRespID == "" {
				providerRespID = strings.TrimSpace(id)
			}
			if parsed := responseUsage(response); parsed != nil {
				usage = parsed
			}
		}
		switch eventType {
		case "response.output_text.delta", "response.text.delta":
			delta, _ := event["delta"].(string)
			if delta != "" {
				text.WriteString(delta)
				respStreamFilter.Ingest(delta)
				if respStreamFilter.HasVisibleOutput() {
					callbacks.emit("token", sessionID, delta)
					callbacks.emit("content_stream", sessionID, map[string]any{
						"delta": delta,
						"full":  respStreamFilter.VisibleStream(),
					})
				}
			}
		case "response.reasoning_text.delta", "response.reasoning_summary_text.delta":
			delta, _ := event["delta"].(string)
			if delta != "" {
				thinking.WriteString(delta)
				callbacks.emit("thinking", sessionID, delta)
			}
		case "response.output_item.added", "response.output_item.done":
			item, _ := event["item"].(map[string]any)
			if item["type"] == "function_call" {
				itemID, _ := item["id"].(string)
				call := getStreamedResponseToolCall(streamCalls, &streamCallOrder, itemID)
				if cid, _ := item["call_id"].(string); strings.TrimSpace(cid) != "" {
					call.callID = cid
				}
				if name, _ := item["name"].(string); strings.TrimSpace(name) != "" {
					call.name = name
				}
				if arguments, ok := item["arguments"].(string); ok && arguments != "" {
					call.arguments = arguments
				}
			}
		case "response.function_call_arguments.delta", "response.function_call_arguments.done":
			itemID, _ := event["item_id"].(string)
			call := getStreamedResponseToolCall(streamCalls, &streamCallOrder, itemID)
			if eventType == "response.function_call_arguments.delta" {
				delta, _ := event["delta"].(string)
				call.arguments += delta
			} else if arguments, ok := event["arguments"].(string); ok {
				call.arguments = arguments
			}
		case "response.completed", "response.incomplete":
			response, _ := event["response"].(map[string]any)
			rawMessage = responseMessageFromOutput(response)
			finishReason = "stop"
			if eventType == "response.incomplete" {
				finishReason = "incomplete"
				if details, ok := response["incomplete_details"].(map[string]any); ok {
					if reason, _ := details["reason"].(string); reason == "max_output_tokens" {
						finishReason = "length"
					} else if reason != "" {
						finishReason = reason
					}
				}
			}
			if parsed := responseUsage(response); parsed != nil {
				usage = parsed
				sawFinalResponseUsage = true
			}
		case "response.failed", "error":
			syncCapture(true)
			return nil, fmt.Errorf("OpenAI Responses stream failed: %s", responseEventError(event))
		}
		syncCapture(finishReason == "")
		if finishReason != "" {
			break
		}
	}
	if err := scanner.Err(); err != nil {
		syncCapture(true)
		return nil, fmt.Errorf("OpenAI Responses stream read failed: %w", err)
	}
	if finishReason == "" {
		syncCapture(true)
		return nil, fmt.Errorf("OpenAI Responses stream ended without a completion event")
	}
	syncCapture(false)
	if rawMessage == nil {
		rawMessage = map[string]any{"role": "assistant", "content": text.String()}
	}
	content := contentText(rawMessage["content"])
	if content == "" {
		content = text.String()
		if content != "" && text.Len() == 0 {
			callbacks.emit("token", sessionID, content)
		}
	}
	var calls []ToolCall
	if raw, ok := rawMessage["tool_calls"].([]ToolCall); ok {
		calls = raw
	}
	if len(calls) == 0 && len(streamCalls) > 0 {
		var err error
		calls, err = completedStreamedResponseToolCalls(streamCalls, streamCallOrder)
		if err != nil {
			return nil, err
		}
		rawMessage["tool_calls"] = calls
	}
	norm := normalizeProviderModelOutput(ctx, content, thinking.String(), calls, ertbActive, rawMessage)
	calls = norm.ToolCalls
	if len(calls) > 0 {
		finishReason = "tool_calls"
	}
	if usage != nil {
		usage.SessionID = sessionID
	}
	return &ParsedModelOutput{
		TurnProposal:           norm.TurnProposal,
		TurnContractStatus:     norm.TurnContractStatus,
		TurnContractIssue:      norm.TurnContractIssue,
		ThinkingText:           norm.ThinkingText,
		ContentText:            norm.ContentText,
		ERTBWire:               norm.ERTBWire,
		ToolCalls:              calls,
		ProtocolError:          norm.ProtocolError,
		ProtocolErrors:         norm.ProtocolErrors,
		RejectedProtocolText:   norm.RejectedProtocolText,
		RequestedOutputMode:    norm.RequestedOutputMode,
		OrchestratorModeSource: norm.OrchestratorModeSource,
		ResolvedOutputMode:     norm.ResolvedOutputMode,
		GatewayModeSource:      norm.GatewayModeSource,
		RawMessage:             norm.RawMessage,
		FinishReason:           finishReason,
		Usage:                  usage,
	}, nil
}

// [streamedResponseToolCall] Cấu trúc dữ liệu (struct) biểu diễn streamed response công cụ (Tool Call) call (internal/agent/providers.go).
type streamedResponseToolCall struct {
	callID    string
	name      string
	arguments string
}

// [getStreamedResponseToolCall] Tác dụng: Lấy thông tin / trạng thái của streamed response công cụ (Tool Call) call | Tệp: internal/agent/providers.go.
func getStreamedResponseToolCall(calls map[string]*streamedResponseToolCall, order *[]string, itemID string) *streamedResponseToolCall {
	key := itemID
	if key == "" {
		key = fmt.Sprintf("call-%d", len(*order)+1)
	}
	call := calls[key]
	if call == nil {
		call = &streamedResponseToolCall{}
		calls[key] = call
		*order = append(*order, key)
	}
	return call
}

// [completedStreamedResponseToolCalls] Tác dụng: Xử lý nghiệp vụ completed streamed response công cụ (Tool Call) calls | Gọi tới: json.Unmarshal, EnrichToolCallMetadata.
func completedStreamedResponseToolCalls(calls map[string]*streamedResponseToolCall, order []string) ([]ToolCall, error) {
	result := make([]ToolCall, 0, len(order))
	for _, key := range order {
		call := calls[key]
		if call == nil || call.name == "" {
			continue
		}
		arguments := strings.TrimSpace(call.arguments)
		if arguments == "" {
			arguments = "{}"
		}
		var parsed map[string]any
		if err := json.Unmarshal([]byte(arguments), &parsed); err != nil {
			return nil, fmt.Errorf("OpenAI Responses returned invalid arguments for tool %s: %w", call.name, err)
		}
		if parsed == nil {
			parsed = map[string]any{}
		}
		toolCall := ToolCall{ID: call.callID, Name: call.name, Arguments: parsed}
		EnrichToolCallMetadata(&toolCall)
		result = append(result, toolCall)
	}
	return result, nil
}

// [responseMessageFromOutput] Tác dụng: Xử lý nghiệp vụ response tin nhắn hội thoại from output | Gọi tới: json.Unmarshal, EnrichToolCallMetadata.
func responseMessageFromOutput(response map[string]any) map[string]any {
	message := map[string]any{"role": "assistant"}
	var parts []any
	var calls []ToolCall
	output, _ := response["output"].([]any)
	for _, raw := range output {
		item, _ := raw.(map[string]any)
		switch item["type"] {
		case "message":
			content, _ := item["content"].([]any)
			for _, rawPart := range content {
				part, _ := rawPart.(map[string]any)
				if part["type"] == "output_text" {
					textValue, _ := part["text"].(string)
					parts = append(parts, map[string]any{"type": "text", "text": textValue})
				}
			}
		case "function_call":
			name, _ := item["name"].(string)
			callID, _ := item["call_id"].(string)
			if callID == "" {
				callID, _ = item["id"].(string)
			}
			arguments, _ := item["arguments"].(string)
			var parsed map[string]any
			if json.Unmarshal([]byte(arguments), &parsed) != nil {
				parsed = map[string]any{}
			}
			if name != "" {
				call := ToolCall{ID: callID, Name: name, Arguments: parsed}
				EnrichToolCallMetadata(&call)
				calls = append(calls, call)
			}
		}
	}
	message["content"] = parts
	message["tool_calls"] = calls
	return message
}

// [responseUsage] Tác dụng: Xử lý nghiệp vụ response thống kê mức sử dụng | Gọi tới: value.
func responseUsage(response map[string]any) *ModelUsage {
	usageMap, _ := response["usage"].(map[string]any)
	if usageMap == nil {
		return nil
	}
	_, hasIn := usageMap["input_tokens"]
	_, hasOut := usageMap["output_tokens"]
	_, hasTot := usageMap["total_tokens"]
	if !hasIn && !hasOut && !hasTot {
		return nil
	}
	value := func(key string) int {
		if number, ok := usageMap[key].(float64); ok {
			return int(number)
		}
		return 0
	}
	cached := 0
	if details, ok := usageMap["input_tokens_details"].(map[string]any); ok {
		if n, ok := details["cached_tokens"].(float64); ok {
			cached = int(n)
		}
	}
	reasoning := 0
	if details, ok := usageMap["output_tokens_details"].(map[string]any); ok {
		if n, ok := details["reasoning_tokens"].(float64); ok {
			reasoning = int(n)
		}
	}
	respID, _ := response["id"].(string)
	usage := &ModelUsage{
		ProviderResponseID: strings.TrimSpace(respID),
		UsageProvided:      true,
		PromptTokens:       value("input_tokens"),
		CompletionTokens:   value("output_tokens"),
		CachedTokens:       cached,
		ReasoningTokens:    reasoning,
		TotalTokens:        value("total_tokens"),
	}
	if usage.TotalTokens == 0 {
		usage.TotalTokens = usage.PromptTokens + usage.CompletionTokens
	}
	return usage
}

// [responseEventError] Tác dụng: Xử lý nghiệp vụ response sự kiện hệ thống lỗi phát sinh | Tệp: internal/agent/providers.go.
func responseEventError(event map[string]any) string {
	if response, ok := event["response"].(map[string]any); ok {
		if errObj, ok := response["error"].(map[string]any); ok {
			if message, ok := errObj["message"].(string); ok && message != "" {
				return message
			}
		}
	}
	if errObj, ok := event["error"].(map[string]any); ok {
		if message, ok := errObj["message"].(string); ok && message != "" {
			return message
		}
	}
	return "provider returned a failed response"
}

// -----------------------------------------------------------------------------
// Section: sse_accumulator.go
// -----------------------------------------------------------------------------

// RawToolCallChunk đại diện cho một mẩu tool call nhận được từ SSE chunk
// [rawToolCallDelta] Cấu trúc dữ liệu (struct) biểu diễn raw công cụ (Tool Call) call delta (internal/agent/providers.go).
type rawToolCallDelta struct {
	SlotID       int
	HasIndex     bool
	Index        int
	ID           string
	Name         string
	ArgumentsBuf strings.Builder
	ExtraContent any
}

// incrementalStreamFilter performs strictly O(N) single-pass incremental filtering of SSE
// text deltas across all providers (D21), isolating <think>/<thought>/<thinking> blocks and
// stripping top-level <turn_contract>...</turn_contract> metadata outside protected Markdown
// code fences, inline code spans, blockquotes, and ERTB directives before feeding the SINGLE
// stateful ertb.ERTBStreamingGateway. Zero parallel parsers or full-buffer re-scans.
type incrementalStreamFilter struct {
	ertbEnabled   bool
	ertbGateway   *ertb.ERTBStreamingGateway
	nativeBuf     strings.Builder
	nativeVisible bool

	// Stage 1: incremental <think>/<thought>/<thinking> tag isolation
	inThinkCloseTag string
	thinkTagPending []byte
	thinkBuilder    strings.Builder

	// Stage 2: incremental top-level <turn_contract>...</turn_contract> filter
	inTurnContract  bool
	tcPending       []byte
	postCloseWS     bool
	atLineStart     bool
	leadingSpaces   int
	fenceChar       byte
	fenceLen        int
	fenceRunChar    byte
	fenceRunLen     int
	inlineCodeTicks int
	backtickRun     int
	inBlockquote    bool
}

func newIncrementalStreamFilter() *incrementalStreamFilter {
	return newIncrementalStreamFilterForTransport(ertb.OutputModeAuto, true)
}

func newIncrementalStreamFilterWithMode(mode ertb.OutputMode) *incrementalStreamFilter {
	return newIncrementalStreamFilterForTransport(mode, true)
}

// newIncrementalStreamFilterForTransport creates an O(N) incremental SSE filter.
// When ertbEnabled is false (Native JSON Tool Calling mode), ertbGateway is NEVER
// instantiated or called — streaming only strips <think> and <turn_contract> tags.
func newIncrementalStreamFilterForTransport(mode ertb.OutputMode, ertbEnabled bool) *incrementalStreamFilter {
	f := &incrementalStreamFilter{
		ertbEnabled: ertbEnabled,
		atLineStart: true,
	}
	if ertbEnabled {
		f.ertbGateway = ertb.NewERTBStreamingGatewayWithMode(mode)
	}
	return f
}

var thinkOpenTags = []struct {
	open  string
	close string
}{
	{"<think>", "</think>"},
	{"<thought>", "</thought>"},
	{"<thinking>", "</thinking>"},
}

func isThinkOpenPrefix(b []byte) (exactClose string, isPrefix bool) {
	for _, t := range thinkOpenTags {
		if len(b) == len(t.open) && string(b) == t.open {
			return t.close, true
		}
		if len(b) < len(t.open) && strings.HasPrefix(t.open, string(b)) {
			isPrefix = true
		}
	}
	return "", isPrefix
}

func isASCIICasePrefix(b []byte, lowerTarget string) (exact bool, isPrefix bool) {
	if len(b) > len(lowerTarget) {
		return false, false
	}
	for i := 0; i < len(b); i++ {
		c := b[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != lowerTarget[i] {
			return false, false
		}
	}
	return len(b) == len(lowerTarget), true
}

// Ingest processes one SSE text delta in O(len(chunk)) amortized time and returns
// whether any new thinking bytes were added during this chunk.
func (f *incrementalStreamFilter) Ingest(chunk string) (thinkAdded bool) {
	if f == nil || chunk == "" {
		return false
	}
	prevThinkLen := f.thinkBuilder.Len()

	// Stage 1: isolate <think>/<thought>/<thinking> incrementally without rescanning history.
	var nonThinkBuf []byte
	flushNonThink := func() {
		if len(nonThinkBuf) > 0 {
			f.ingestAfterThinking(nonThinkBuf)
			nonThinkBuf = nonThinkBuf[:0]
		}
	}

	i := 0
	for i < len(chunk) {
		if f.inThinkCloseTag != "" {
			if len(f.thinkTagPending) == 0 {
				if idx := strings.IndexByte(chunk[i:], '<'); idx < 0 {
					f.thinkBuilder.WriteString(chunk[i:])
					break
				} else if idx > 0 {
					f.thinkBuilder.WriteString(chunk[i : i+idx])
					i += idx
				}
			}
			ch := chunk[i]
			i++
			f.thinkTagPending = append(f.thinkTagPending, ch)
			if string(f.thinkTagPending) == f.inThinkCloseTag {
				f.inThinkCloseTag = ""
				f.thinkTagPending = f.thinkTagPending[:0]
				if f.thinkBuilder.Len() > 0 {
					f.thinkBuilder.WriteString("\n\n---\n\n")
				}
				continue
			}
			if !strings.HasPrefix(f.inThinkCloseTag, string(f.thinkTagPending)) {
				// Current byte might itself start a fresh closing tag '<'.
				if ch == '<' && len(f.thinkTagPending) > 1 {
					f.thinkBuilder.Write(f.thinkTagPending[:len(f.thinkTagPending)-1])
					f.thinkTagPending = append(f.thinkTagPending[:0], '<')
				} else {
					f.thinkBuilder.Write(f.thinkTagPending)
					f.thinkTagPending = f.thinkTagPending[:0]
				}
			}
			continue
		}

		// Outside thinking tag: fast-forward straight to next '<' when no pending prefix.
		if len(f.thinkTagPending) == 0 {
			if idx := strings.IndexByte(chunk[i:], '<'); idx < 0 {
				nonThinkBuf = append(nonThinkBuf, chunk[i:]...)
				break
			} else if idx > 0 {
				nonThinkBuf = append(nonThinkBuf, chunk[i:i+idx]...)
				i += idx
			}
		}

		ch := chunk[i]
		i++
		f.thinkTagPending = append(f.thinkTagPending, ch)
		closeTag, isPrefix := isThinkOpenPrefix(f.thinkTagPending)
		if closeTag != "" {
			flushNonThink()
			f.inThinkCloseTag = closeTag
			f.thinkTagPending = f.thinkTagPending[:0]
			continue
		}
		if !isPrefix {
			if ch == '<' && len(f.thinkTagPending) > 1 {
				nonThinkBuf = append(nonThinkBuf, f.thinkTagPending[:len(f.thinkTagPending)-1]...)
				f.thinkTagPending = append(f.thinkTagPending[:0], '<')
			} else {
				nonThinkBuf = append(nonThinkBuf, f.thinkTagPending...)
				f.thinkTagPending = f.thinkTagPending[:0]
			}
		}
	}
	flushNonThink()
	return f.thinkBuilder.Len() > prevThinkLen
}

func (f *incrementalStreamFilter) isTurnContractProtected() bool {
	if f.fenceLen > 0 || f.inlineCodeTicks > 0 || f.inBlockquote {
		return true
	}
	if f.ertbGateway != nil {
		if f.ertbGateway.Mode == ertb.StreamToolDirective || f.ertbGateway.Mode == ertb.StreamMultilineDirective {
			return true
		}
	}
	return false
}

func (f *incrementalStreamFilter) feedGatewayBytes(b []byte) {
	if len(b) == 0 {
		return
	}
	if !f.ertbEnabled {
		f.nativeBuf.Write(b)
		if !f.nativeVisible {
			for _, ch := range b {
				if ch != ' ' && ch != '\t' && ch != '\r' && ch != '\n' {
					f.nativeVisible = true
					break
				}
			}
		}
		return
	}
	if f.ertbGateway == nil {
		return
	}
	f.ertbGateway.IngestChunk(string(b))
}

func (f *incrementalStreamFilter) advanceMarkdownState(ch byte) {
	if ch == '\n' {
		// Finalize any pending fence toggle at line start
		if f.fenceRunLen >= 3 && f.leadingSpaces <= 3 {
			if f.fenceLen == 0 {
				f.fenceChar = f.fenceRunChar
				f.fenceLen = f.fenceRunLen
			} else if f.fenceChar == f.fenceRunChar && f.fenceRunLen >= f.fenceLen {
				f.fenceChar = 0
				f.fenceLen = 0
			}
		}
		f.atLineStart = true
		f.leadingSpaces = 0
		f.fenceRunChar = 0
		f.fenceRunLen = 0
		f.inlineCodeTicks = 0
		f.backtickRun = 0
		f.inBlockquote = false
		return
	}
	if ch == '\r' {
		return
	}
	if f.atLineStart {
		if ch == ' ' && f.fenceRunLen == 0 {
			f.leadingSpaces++
			return
		}
		if f.leadingSpaces <= 3 && (ch == '`' || ch == '~') && (f.fenceRunLen == 0 || f.fenceRunChar == ch) {
			f.fenceRunChar = ch
			f.fenceRunLen++
			return
		}
		if f.fenceRunLen >= 3 && f.leadingSpaces <= 3 {
			if f.fenceLen == 0 {
				f.fenceChar = f.fenceRunChar
				f.fenceLen = f.fenceRunLen
				f.fenceRunChar = 0
				f.fenceRunLen = 0
			} else if f.fenceChar == f.fenceRunChar && f.fenceRunLen >= f.fenceLen && (ch == ' ' || ch == '\t') {
				return
			} else {
				// Non-whitespace after potential closing backticks means this line is NOT a closing fence.
				f.fenceRunChar = 0
				f.fenceRunLen = 0
			}
		}
		if f.fenceRunLen == 0 && ch == '>' && f.fenceLen == 0 {
			f.inBlockquote = true
		}
		f.atLineStart = false
	}
	if f.fenceLen > 0 {
		return
	}
	if ch == '`' {
		f.backtickRun++
		return
	}
	if f.backtickRun > 0 {
		if f.inlineCodeTicks == 0 {
			f.inlineCodeTicks = f.backtickRun
		} else if f.inlineCodeTicks == f.backtickRun {
			f.inlineCodeTicks = 0
		}
		f.backtickRun = 0
	}
}

func (f *incrementalStreamFilter) ingestAfterThinking(data []byte) {
	if len(data) == 0 {
		return
	}
	var out []byte
	flushOut := func() {
		if len(out) > 0 {
			f.feedGatewayBytes(out)
			out = out[:0]
		}
	}

	i := 0
	for i < len(data) {
		ch := data[i]

		if f.inTurnContract {
			i++
			f.tcPending = append(f.tcPending, ch)
			exact, isPrefix := isASCIICasePrefix(f.tcPending, turnContractCloseTag)
			if exact {
				f.inTurnContract = false
				f.tcPending = f.tcPending[:0]
				f.postCloseWS = true
				continue
			}
			if !isPrefix {
				if ch == '<' && len(f.tcPending) > 1 {
					f.tcPending = append(f.tcPending[:0], '<')
				} else {
					f.tcPending = f.tcPending[:0]
				}
			}
			continue
		}

		if f.postCloseWS {
			if ch == ' ' || ch == '\t' || ch == '\r' {
				i++
				continue
			}
			if ch == '\n' {
				i++
				f.postCloseWS = false
				continue
			}
			f.postCloseWS = false
			// If an inline ERTB directive immediately follows </turn_contract> on the same
			// line (e.g. `</turn_contract> !patch ...`), ensure column-0 alignment for gateway.
			if ch == '!' && !f.atLineStart {
				out = append(out, '\n')
				f.advanceMarkdownState('\n')
				flushOut()
			}
		}

		if f.isTurnContractProtected() {
			if len(f.tcPending) > 0 {
				for _, pb := range f.tcPending {
					out = append(out, pb)
					f.advanceMarkdownState(pb)
				}
				f.tcPending = f.tcPending[:0]
			}
			i++
			out = append(out, ch)
			f.advanceMarkdownState(ch)
			if ch == '\n' {
				flushOut()
			}
			continue
		}

		// Fast path outside protection when no pending `<turn_contract>` prefix:
		if len(f.tcPending) == 0 && ch != '<' {
			// Check for inline backtick completion before processing normal byte
			if f.backtickRun > 0 && ch != '`' {
				if f.inlineCodeTicks == 0 {
					f.inlineCodeTicks = f.backtickRun
				} else if f.inlineCodeTicks == f.backtickRun {
					f.inlineCodeTicks = 0
				}
				f.backtickRun = 0
			}
			i++
			out = append(out, ch)
			f.advanceMarkdownState(ch)
			if ch == '\n' {
				flushOut()
			}
			continue
		}

		// Potential `<turn_contract>` open tag matching
		if f.backtickRun > 0 {
			if f.inlineCodeTicks == 0 {
				f.inlineCodeTicks = f.backtickRun
			} else if f.inlineCodeTicks == f.backtickRun {
				f.inlineCodeTicks = 0
			}
			f.backtickRun = 0
			if f.inlineCodeTicks > 0 {
				i++
				out = append(out, ch)
				f.advanceMarkdownState(ch)
				continue
			}
		}
		i++
		f.tcPending = append(f.tcPending, ch)
		exact, isPrefix := isASCIICasePrefix(f.tcPending, turnContractOpenTag)
		if exact {
			flushOut()
			f.inTurnContract = true
			f.tcPending = f.tcPending[:0]
			continue
		}
		if !isPrefix {
			if ch == '<' && len(f.tcPending) > 1 {
				for _, pb := range f.tcPending[:len(f.tcPending)-1] {
					out = append(out, pb)
					f.advanceMarkdownState(pb)
				}
				f.tcPending = append(f.tcPending[:0], '<')
			} else {
				for _, pb := range f.tcPending {
					out = append(out, pb)
					f.advanceMarkdownState(pb)
				}
				f.tcPending = f.tcPending[:0]
			}
		}
	}
	flushOut()
}

func (f *incrementalStreamFilter) HasVisibleOutput() bool {
	if f == nil {
		return false
	}
	if !f.ertbEnabled {
		return f.nativeVisible
	}
	return f.ertbGateway != nil && f.ertbGateway.HasVisibleUIOutput()
}

func (f *incrementalStreamFilter) VisibleStream() string {
	if f == nil {
		return ""
	}
	if !f.ertbEnabled {
		return f.nativeBuf.String()
	}
	if f.ertbGateway == nil {
		return ""
	}
	return f.ertbGateway.VisibleUIStream()
}

func (f *incrementalStreamFilter) ThinkingFull() string {
	if f == nil || f.thinkBuilder.Len() == 0 {
		return ""
	}
	return strings.TrimSpace(f.thinkBuilder.String())
}

// StreamAccumulator tích lũy và ráp nối toàn bộ các mẩu stream (Content, Reasoning, Native Tool Calls)
// [StreamAccumulator] Cấu trúc dữ liệu (struct) biểu diễn luồng dữ liệu SSE Stream accumulator (internal/agent/providers.go).
type StreamAccumulator struct {
	contentBuilder        strings.Builder
	reasoningBuilder      strings.Builder
	toolCalls             []*rawToolCallDelta
	byIndex               map[int]*rawToolCallDelta
	byID                  map[string]*rawToolCallDelta
	ingestErr             error
	activeSessID          string
	startTime             time.Time
	eventEmitter          func(evtType string, sessionID string, payload any)
	finishReason          string
	emittedVisibleStream  bool
	ertbGateway           *ertb.ERTBStreamingGateway
	streamFilter          *incrementalStreamFilter
	requireNativeIdentity bool
}

// NewStreamAccumulator khởi tạo bộ tích lũy stream
// [NewStreamAccumulator] Tác dụng: Khởi tạo đối tượng mới cho luồng dữ liệu SSE Stream accumulator | Tệp: internal/agent/providers.go.
func NewStreamAccumulator(activeSessID string, emit func(evtType string, sessionID string, payload any)) *StreamAccumulator {
	return NewStreamAccumulatorForTransport(activeSessID, emit, true)
}

// NewStreamAccumulatorForTransport creates a StreamAccumulator scoped to the active transport.
// When ertbActive is false (Native mode), no ERTBStreamingGateway is instantiated or called.
func NewStreamAccumulatorForTransport(activeSessID string, emit func(evtType string, sessionID string, payload any), ertbActive bool) *StreamAccumulator {
	sf := newIncrementalStreamFilterForTransport(ertb.OutputModeAuto, ertbActive)
	return &StreamAccumulator{
		byIndex:      make(map[int]*rawToolCallDelta),
		byID:         make(map[string]*rawToolCallDelta),
		activeSessID: activeSessID,
		startTime:    time.Now(),
		eventEmitter: emit,
		ertbGateway:  sf.ertbGateway,
		streamFilter: sf,
	}
}

func (acc *StreamAccumulator) failToolStream(msg string) {
	if acc.ingestErr == nil {
		acc.ingestErr = fmt.Errorf("%s", msg)
	}
}

func parseStreamToolCallIndex(tcMap map[string]any) (idx int, hasIndex bool, err error) {
	raw, exists := tcMap["index"]
	if !exists || raw == nil {
		return 0, false, nil
	}
	switch v := raw.(type) {
	case float64:
		n := int(v)
		if v < 0 || float64(n) != v {
			return 0, false, fmt.Errorf("INVALID_TOOL_CALL_INDEX: negative or non-integer tool call index %v", v)
		}
		return n, true, nil
	case int:
		if v < 0 {
			return 0, false, fmt.Errorf("INVALID_TOOL_CALL_INDEX: negative tool call index %d", v)
		}
		return v, true, nil
	case int64:
		if v < 0 {
			return 0, false, fmt.Errorf("INVALID_TOOL_CALL_INDEX: negative tool call index %d", v)
		}
		return int(v), true, nil
	case json.Number:
		n, nErr := v.Int64()
		if nErr != nil || n < 0 {
			return 0, false, fmt.Errorf("INVALID_TOOL_CALL_INDEX: invalid tool call index %q", v.String())
		}
		return int(n), true, nil
	default:
		return 0, false, fmt.Errorf("INVALID_TOOL_CALL_INDEX: unsupported index type %T", raw)
	}
}

func isCompleteStreamJSONObject(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) < 2 || trimmed[0] != '{' || trimmed[len(trimmed)-1] != '}' {
		return false
	}
	_, err := ertb.DecodeToolArgumentObject(trimmed)
	return err == nil
}

func cloneExtraContentValue(v any) any {
	switch typed := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(typed))
		for k, val := range typed {
			out[k] = cloneExtraContentValue(val)
		}
		return out
	case []any:
		out := make([]any, len(typed))
		for i, val := range typed {
			out[i] = cloneExtraContentValue(val)
		}
		return out
	default:
		return v
	}
}

func mergeToolCallExtraContent(existing, incoming any) any {
	if incoming == nil {
		return existing
	}
	inMap, inIsMap := incoming.(map[string]any)
	if inIsMap && len(inMap) == 0 && existing != nil {
		return existing
	}
	if existing == nil {
		return cloneExtraContentValue(incoming)
	}
	exMap, exIsMap := existing.(map[string]any)
	if exIsMap && inIsMap {
		merged := make(map[string]any, len(exMap)+len(inMap))
		for k, v := range exMap {
			merged[k] = cloneExtraContentValue(v)
		}
		for k, v := range inMap {
			merged[k] = mergeToolCallExtraContent(merged[k], v)
		}
		return merged
	}
	return cloneExtraContentValue(incoming)
}

func normalizeStreamToolCallSlice(raw any) ([]map[string]any, bool, error) {
	if raw == nil {
		return nil, false, nil
	}
	switch s := raw.(type) {
	case []any:
		out := make([]map[string]any, 0, len(s))
		for _, item := range s {
			m, ok := item.(map[string]any)
			if !ok {
				return nil, true, fmt.Errorf("INVALID_TOOL_CALL_DELTA: tool_calls element must be an object")
			}
			out = append(out, m)
		}
		return out, true, nil
	case []map[string]any:
		return s, true, nil
	default:
		return nil, true, fmt.Errorf("INVALID_TOOL_CALL_DELTA: tool_calls must be an array")
	}
}

// IngestFinishReason ghi nhận lý do kết thúc stream (ví dụ "length", "stop", "tool_calls")
// [StreamAccumulator.IngestFinishReason] Tác dụng: Xử lý nghiệp vụ ingest finish reason | Tệp: internal/agent/providers.go.
func (acc *StreamAccumulator) IngestFinishReason(reason string) {
	if reason != "" {
		acc.finishReason = reason
	}
}

// GetFinishReason trả về lý do kết thúc của stream
// [StreamAccumulator.GetFinishReason] Tác dụng: Lấy thông tin / trạng thái của finish reason | Tệp: internal/agent/providers.go.
func (acc *StreamAccumulator) GetFinishReason() string {
	return acc.finishReason
}

// HasUserVisibleOutput reports in O(1) whether response text or reasoning has already
// been streamed. Tool-call argument deltas alone are not user-visible output.
// [StreamAccumulator.HasUserVisibleOutput] Tác dụng: Kiểm tra sự tồn tại của user visible output | Gọi tới: HasVisibleOutput, Len.
func (acc *StreamAccumulator) HasUserVisibleOutput() bool {
	if acc.streamFilter != nil && acc.streamFilter.HasVisibleOutput() {
		return true
	}
	return acc.reasoningBuilder.Len() > 0 || (acc.streamFilter != nil && acc.streamFilter.thinkBuilder.Len() > 0)
}

// IngestDelta xử lý một delta chunk từ OpenAI / Gemini / DeepSeek SSE stream theo độ phức tạp O(|delta|) (D21).
// [StreamAccumulator.IngestDelta] Tác dụng: Xử lý nghiệp vụ ingest delta | Gọi tới: WriteString, acc.eventEmitter, String, Seconds, contentText, Len, streamFilter.Ingest.
func (acc *StreamAccumulator) IngestDelta(delta map[string]any) {
	if delta == nil {
		return
	}

	// 1. Thinking / Reasoning delta
	var rDelta string
	if rc, ok := delta["reasoning_content"].(string); ok && rc != "" {
		rDelta = rc
	} else if r, ok := delta["reasoning"].(string); ok && r != "" {
		rDelta = r
	} else if th, ok := delta["thought"].(string); ok && th != "" {
		rDelta = th
	}
	if rDelta != "" {
		acc.reasoningBuilder.WriteString(rDelta)
		if acc.eventEmitter != nil {
			acc.eventEmitter("thought_stream", acc.activeSessID, map[string]any{
				"delta":   rDelta,
				"full":    acc.reasoningBuilder.String(),
				"seconds": int(time.Since(acc.startTime).Seconds()),
			})
		}
	}

	// 2. Content delta (strictly O(len(c)) incremental filtering via acc.streamFilter -> acc.ertbGateway)
	if c := contentText(delta["content"]); c != "" {
		acc.contentBuilder.WriteString(c)
		if acc.streamFilter == nil {
			acc.streamFilter = newIncrementalStreamFilter()
			acc.ertbGateway = acc.streamFilter.ertbGateway
		}
		thinkAdded := acc.streamFilter.Ingest(c)
		if acc.eventEmitter != nil {
			if acc.reasoningBuilder.Len() == 0 && thinkAdded {
				if thSoFar := acc.streamFilter.ThinkingFull(); thSoFar != "" {
					acc.eventEmitter("thought_stream", acc.activeSessID, map[string]any{
						"delta":   c,
						"full":    thSoFar,
						"seconds": int(time.Since(acc.startTime).Seconds()),
					})
				}
			}
			cleanStream := acc.streamFilter.VisibleStream()
			if cleanStream != "" {
				acc.emittedVisibleStream = true
				acc.eventEmitter("content_stream", acc.activeSessID, map[string]any{
					"delta": c,
					"full":  cleanStream,
				})
			} else if acc.emittedVisibleStream {
				acc.emittedVisibleStream = false
				acc.eventEmitter("content_stream", acc.activeSessID, map[string]any{
					"delta": "",
					"full":  "",
				})
			}
		}
	}

	// 3. Native Tool Calls delta chunking with strict index + ID identity resolution
	tcSlice, hasTCField, tcSliceErr := normalizeStreamToolCallSlice(delta["tool_calls"])
	if !hasTCField {
		return
	}
	if acc.ingestErr != nil {
		return
	}
	if tcSliceErr != nil {
		acc.failToolStream(tcSliceErr.Error())
		return
	}

	seenDeltaIDs := make(map[string]bool, len(tcSlice))
	for _, tcMap := range tcSlice {
		idx, hasIndex, idxErr := parseStreamToolCallIndex(tcMap)
		if idxErr != nil {
			acc.failToolStream(idxErr.Error())
			return
		}

		var id string
		hasID := false
		if rawID, idExists := tcMap["id"]; idExists && rawID != nil {
			idStr, ok := rawID.(string)
			if !ok {
				acc.failToolStream(fmt.Sprintf("INVALID_NATIVE_CALL_ID: tool call id must be a string, got %T", rawID))
				return
			}
			if trimmed := strings.TrimSpace(idStr); trimmed != "" {
				if seenDeltaIDs[trimmed] {
					acc.failToolStream(fmt.Sprintf("DUPLICATE_TOOL_CALL_ID: duplicate tool call id %q in same delta batch", trimmed))
					return
				}
				seenDeltaIDs[trimmed] = true
				id = trimmed
				hasID = true
			}
		}

		tcType := ""
		if rawType, typeExists := tcMap["type"]; typeExists && rawType != nil {
			tStr, ok := rawType.(string)
			if !ok {
				acc.failToolStream("INVALID_TOOL_CALL_TYPE: tool call type must be a string")
				return
			}
			tcType = strings.TrimSpace(tStr)
		}

		var fnName, argsChunk string
		if rawFn, fnExists := tcMap["function"]; fnExists && rawFn != nil {
			fn, ok := rawFn.(map[string]any)
			if !ok {
				acc.failToolStream("INVALID_TOOL_CALL_FUNCTION: tool call function must be an object")
				return
			}
			if rawName, nExists := fn["name"]; nExists && rawName != nil {
				nStr, ok := rawName.(string)
				if !ok {
					acc.failToolStream("INVALID_NATIVE_CALL_NAME: function.name must be a string")
					return
				}
				fnName = nStr
			}
			if rawArgs, aExists := fn["arguments"]; aExists && rawArgs != nil {
				aStr, ok := rawArgs.(string)
				if !ok {
					acc.failToolStream("INVALID_TOOL_CALL_ARGUMENTS: function.arguments must be a JSON string")
					return
				}
				argsChunk = aStr
			}
		}

		var itemDelta *rawToolCallDelta
		isExisting := false

		switch {
		case hasIndex && hasID:
			byIdx := acc.byIndex[idx]
			byID := acc.byID[id]
			switch {
			case byIdx != nil && byID != nil:
				if byIdx != byID {
					acc.failToolStream(fmt.Sprintf("INDEX_ID_CONFLICT: tool call index %d is bound to id %q, conflicting with id %q", idx, byIdx.ID, id))
					return
				}
				itemDelta = byIdx
				isExisting = true
			case byIdx != nil && byID == nil:
				if byIdx.ID != "" && byIdx.ID != id {
					acc.failToolStream(fmt.Sprintf("INDEX_ID_CONFLICT: tool call index %d already bound to id %q, got %q", idx, byIdx.ID, id))
					return
				}
				byIdx.ID = id
				acc.byID[id] = byIdx
				itemDelta = byIdx
				isExisting = true
			case byIdx == nil && byID != nil:
				if byID.HasIndex && byID.Index != idx {
					acc.failToolStream(fmt.Sprintf("INDEX_ID_CONFLICT: tool call id %q already bound to index %d, got index %d", id, byID.Index, idx))
					return
				}
				byID.HasIndex = true
				byID.Index = idx
				acc.byIndex[idx] = byID
				itemDelta = byID
				isExisting = true
			default:
				for _, prev := range acc.toolCalls {
					if !prev.HasIndex && prev.ID == "" {
						acc.failToolStream("AMBIGUOUS_TOOL_CALL_DELTA: indexed tool call arrived after anonymous unindexed fragment")
						return
					}
				}
				itemDelta = &rawToolCallDelta{SlotID: len(acc.toolCalls), HasIndex: true, Index: idx, ID: id}
				acc.toolCalls = append(acc.toolCalls, itemDelta)
				acc.byIndex[idx] = itemDelta
				acc.byID[id] = itemDelta
			}

		case !hasIndex && hasID:
			if byID := acc.byID[id]; byID != nil {
				itemDelta = byID
				isExisting = true
			} else {
				for _, prev := range acc.toolCalls {
					if prev.ID == "" {
						acc.failToolStream(fmt.Sprintf("AMBIGUOUS_TOOL_CALL_DELTA: unindexed tool call %q arrived while an earlier tool call has no id", id))
						return
					}
				}
				itemDelta = &rawToolCallDelta{SlotID: len(acc.toolCalls), HasIndex: false, ID: id}
				acc.toolCalls = append(acc.toolCalls, itemDelta)
				acc.byID[id] = itemDelta
			}

		case hasIndex && !hasID:
			if byIdx := acc.byIndex[idx]; byIdx != nil {
				itemDelta = byIdx
				isExisting = true
			} else {
				for _, prev := range acc.toolCalls {
					if !prev.HasIndex {
						acc.failToolStream(fmt.Sprintf("AMBIGUOUS_TOOL_CALL_DELTA: indexed fragment (index=%d) without id conflicts with unindexed tool calls", idx))
						return
					}
				}
				itemDelta = &rawToolCallDelta{SlotID: len(acc.toolCalls), HasIndex: true, Index: idx}
				acc.toolCalls = append(acc.toolCalls, itemDelta)
				acc.byIndex[idx] = itemDelta
			}

		default: // !hasIndex && !hasID
			switch len(acc.toolCalls) {
			case 0:
				if acc.requireNativeIdentity || strings.TrimSpace(fnName) == "" {
					acc.failToolStream("MISSING_TOOL_CALL_IDENTITY: tool call fragment is missing both index and id")
					return
				}
				itemDelta = &rawToolCallDelta{SlotID: 0, HasIndex: false}
				acc.toolCalls = append(acc.toolCalls, itemDelta)
			case 1:
				only := acc.toolCalls[0]
				if isCompleteStreamJSONObject(only.ArgumentsBuf.String()) && (fnName != "" || strings.TrimSpace(argsChunk) != "" || tcType != "") {
					acc.failToolStream("AMBIGUOUS_TOOL_CALL_DELTA: fragment missing both index and id arrived after completed tool call")
					return
				}
				if fnName != "" && only.Name != "" && fnName != only.Name && (only.ArgumentsBuf.Len() > 0 || tcType != "") {
					acc.failToolStream(fmt.Sprintf("AMBIGUOUS_TOOL_CALL_DELTA: unindexed fragment name %q conflicts with active tool call %q", fnName, only.Name))
					return
				}
				itemDelta = only
				isExisting = true
			default:
				acc.failToolStream("AMBIGUOUS_TOOL_CALL_DELTA: fragment missing both index and id cannot be uniquely bound across multiple active tool calls")
				return
			}
		}

		if isExisting && hasID {
			if isCompleteStreamJSONObject(itemDelta.ArgumentsBuf.String()) && (fnName != "" || strings.TrimSpace(argsChunk) != "" || tcType != "") {
				acc.failToolStream(fmt.Sprintf("DUPLICATE_TOOL_CALL_ID: duplicate tool call identity %q", id))
				return
			}
			if itemDelta.Name != "" && fnName != "" && fnName != itemDelta.Name {
				acc.failToolStream(fmt.Sprintf("DUPLICATE_TOOL_CALL_ID: tool call id %q reused with conflicting function name %q vs %q", id, itemDelta.Name, fnName))
				return
			}
			if itemDelta.Name != "" && fnName == itemDelta.Name && itemDelta.ArgumentsBuf.Len() == 0 && argsChunk == "" && tcType != "" {
				acc.failToolStream(fmt.Sprintf("DUPLICATE_TOOL_CALL_ID: duplicate header for tool call id %q", id))
				return
			}
		}

		if ec, ok := tcMap["extra_content"]; ok && ec != nil {
			itemDelta.ExtraContent = mergeToolCallExtraContent(itemDelta.ExtraContent, ec)
		}

		if fnName != "" {
			switch {
			case itemDelta.Name == "":
				itemDelta.Name = fnName
			case fnName == itemDelta.Name:
				// Provider re-emitted the complete function name on a continuation chunk; do not duplicate.
			default:
				if itemDelta.ArgumentsBuf.Len() > 0 || hasID || tcType != "" {
					acc.failToolStream(fmt.Sprintf("CONFLICTING_TOOL_CALL_NAME: tool call %q received conflicting function name %q", itemDelta.Name, fnName))
					return
				}
				itemDelta.Name += fnName
			}
		}

		if argsChunk != "" {
			itemDelta.ArgumentsBuf.WriteString(argsChunk)
		}
	}
}

// extractUserStreamText chuyển văn bản đang stream qua ERTBStreamingGateway có trạng thái
// để không bao giờ rò rỉ lệnh ERTB (!call, !patch, !delta, !graph) hoặc tiền tố 1-byte (!) ra màn hình chat.
func extractUserStreamText(full string) string {
	_, userText := IsolateThinking(full)
	trimmed := strings.TrimLeft(userText, " \t\r\n")
	// Hold back partial leading <turn_contract> header fragments during SSE streaming
	// so incomplete metadata tags never flash in the live UI stream.
	lowerTrimmed := strings.ToLower(trimmed)
	if strings.HasPrefix(lowerTrimmed, "<") && len(lowerTrimmed) < len(turnContractOpenTag) && strings.HasPrefix(turnContractOpenTag, lowerTrimmed) {
		return ""
	}
	userText = StripTurnContractBlocks(userText)
	return ertb.NewERTBStreamingGateway().IngestChunk(userText)
}

// Finalize ráp nối toàn bộ dữ liệu hoàn chỉnh sau khi kết thúc stream (data: [DONE])
// [StreamAccumulator.Finalize] Tác dụng: Xử lý nghiệp vụ finalize | Gọi tới: String, IsolateThinking, Len, UnixMilli, json.Unmarshal, EnrichToolCallMetadata.
func (acc *StreamAccumulator) Finalize() (string, string, []ToolCall, map[string]any, error) {
	if acc.ingestErr != nil {
		return "", "", nil, nil, acc.ingestErr
	}

	rawContent := acc.contentBuilder.String()
	rawReasoning := acc.reasoningBuilder.String()

	th, cleanText := IsolateThinking(rawContent)
	var finalThinking string
	if rawReasoning != "" {
		if th != "" {
			finalThinking = th + "\n\n---\n\n" + rawReasoning
		} else {
			finalThinking = rawReasoning
		}
	} else {
		finalThinking = th
	}

	ordered := append([]*rawToolCallDelta(nil), acc.toolCalls...)
	sort.SliceStable(ordered, func(i, j int) bool {
		if ordered[i].HasIndex && ordered[j].HasIndex {
			return ordered[i].Index < ordered[j].Index
		}
		return ordered[i].SlotID < ordered[j].SlotID
	})

	var toolCalls []ToolCall
	var rawOpenAIToolCalls []map[string]any
	seenFinalIDs := make(map[string]bool, len(ordered))

	for pos, d := range ordered {
		if d.Name == "" && d.ArgumentsBuf.Len() == 0 && d.ID == "" {
			continue
		}
		if strings.TrimSpace(d.Name) == "" {
			return "", "", nil, nil, fmt.Errorf("streamed tool call is missing its function name")
		}

		callID := strings.TrimSpace(d.ID)
		if callID == "" {
			if acc.requireNativeIdentity {
				return "", "", nil, nil, fmt.Errorf("INVALID_NATIVE_CALL_ID: streamed tool call %q is missing its identity", d.Name)
			}
			idxTag := pos
			if d.HasIndex {
				idxTag = d.Index
			}
			callID = fmt.Sprintf("call_stream_%d_%d", time.Now().UnixMilli(), idxTag)
		}
		if seenFinalIDs[callID] {
			return "", "", nil, nil, fmt.Errorf("DUPLICATE_TOOL_CALL_ID: duplicate tool call identity %q", callID)
		}
		seenFinalIDs[callID] = true

		argsStr := d.ArgumentsBuf.String()
		args := make(map[string]any)
		if strings.TrimSpace(argsStr) != "" {
			var decodeErr error
			args, decodeErr = ertb.DecodeToolArgumentObject(argsStr)
			if decodeErr != nil {
				return "", "", nil, nil, fmt.Errorf("streamed tool call %q has incomplete or invalid JSON arguments: %w", d.Name, decodeErr)
			}
		}

		extraCopy := cloneExtraContentValue(d.ExtraContent)
		tc := ToolCall{
			ID:           callID,
			Name:         d.Name,
			Arguments:    args,
			ExtraContent: extraCopy,
		}
		EnrichToolCallMetadata(&tc)
		toolCalls = append(toolCalls, tc)

		tcMap := map[string]any{
			"id":   callID,
			"type": "function",
			"function": map[string]any{
				"name":      d.Name,
				"arguments": argsStr,
			},
		}
		if extraCopy != nil {
			tcMap["extra_content"] = extraCopy
		}
		rawOpenAIToolCalls = append(rawOpenAIToolCalls, tcMap)
	}

	msgMap := map[string]any{
		"role":              "assistant",
		"content":           cleanText,
		"reasoning_content": finalThinking,
	}
	if len(rawOpenAIToolCalls) > 0 {
		msgMap["tool_calls"] = rawOpenAIToolCalls
	}

	return cleanText, finalThinking, toolCalls, msgMap, nil
}

// -----------------------------------------------------------------------------
// Section: model_catalog.go (delegates to internal/agent/catalog)
// -----------------------------------------------------------------------------

// [toCatalogIdentity] Tác dụng: Chuyển đổi dữ liệu sang catalog identity | Tệp: internal/agent/providers.go.
func toCatalogIdentity(model MultiAIConfig) catalog.ModelIdentity {
	return catalog.ModelIdentity{
		ID:           model.ID,
		Model:        model.Model,
		ProviderID:   model.ProviderID,
		ProviderName: model.ProviderName,
		BaseURL:      model.BaseURL,
	}
}

// [loadModelCatalogCache] Tác dụng: Nạp dữ liệu Model AI catalog cache | Gọi tới: catalog.LoadCache.
func loadModelCatalogCache() {
	catalog.LoadCache()
}

// [refreshModelCatalogIfNeeded] Tác dụng: Làm mới dữ liệu Model AI catalog if needed | Gọi tới: catalog.RefreshIfNeeded.
func refreshModelCatalogIfNeeded() {
	catalog.RefreshIfNeeded()
}

// [cachedModelCatalogVision] Tác dụng: Xử lý nghiệp vụ cached Model AI catalog năng lực xử lý ảnh (Vision) | Gọi tới: catalog.CachedVision, toCatalogIdentity.
func cachedModelCatalogVision(model MultiAIConfig) (bool, bool) {
	return catalog.CachedVision(toCatalogIdentity(model))
}

// [lookupModelCatalogVision] Tác dụng: Xử lý nghiệp vụ lookup Model AI catalog năng lực xử lý ảnh (Vision) | Gọi tới: catalog.LookupVision, toCatalogIdentity.
func lookupModelCatalogVision(model MultiAIConfig) (bool, bool) {
	return catalog.LookupVision(toCatalogIdentity(model))
}

// [stringInSlice] Tác dụng: Xử lý nghiệp vụ string in slice | Tệp: internal/agent/providers.go.
func stringInSlice(values []string, want string) bool {
	for _, value := range values {
		if strings.EqualFold(value, want) {
			return true
		}
	}
	return false
}

// -----------------------------------------------------------------------------
// Section: model_recovery.go
// -----------------------------------------------------------------------------

// [modelStreamActivityKey] Cấu trúc dữ liệu (struct) biểu diễn Model AI luồng dữ liệu SSE Stream activity key (internal/agent/providers.go).
type modelStreamActivityKey struct{}

// [modelTurnIndexKey] Khóa context lưu số thứ tự turn hiện tại để đính kèm vào sự kiện response_retracted.
type modelTurnIndexKey struct{}

// WithModelTurnIndex gắn số thứ tự turn hiện tại vào context gọi Model.
func WithModelTurnIndex(ctx context.Context, turn int) context.Context {
	return context.WithValue(ctx, modelTurnIndexKey{}, turn)
}

// ModelTurnIndexFromContext lấy số thứ tự turn hiện tại từ context.
func ModelTurnIndexFromContext(ctx context.Context) int {
	if ctx != nil {
		if t, ok := ctx.Value(modelTurnIndexKey{}).(int); ok {
			return t
		}
	}
	return 0
}

// [modelStreamActivity] Cấu trúc dữ liệu (struct) biểu diễn Model AI luồng dữ liệu SSE Stream activity (internal/agent/providers.go).
type modelStreamActivity struct {
	emitted   atomic.Bool
	turn      int
	attemptID string
}

// [ProviderError] Cấu trúc lỗi có cấu trúc từ nhà cung cấp AI (giữ nguyên HTTPStatus, ProviderStatus, Message để phân loại chính xác, không phụ thuộc tìm chuỗi số lỏng lẻo).
var errNativeDirective = errors.New("NATIVE_TOOL_CALL_REQUIRED")

type ProviderError struct {
	Provider       string
	HTTPStatus     int
	ProviderStatus string
	Message        string
	RetryAfter     time.Duration
	Cause          error
}

// [ProviderError.Error] Định dạng thông báo lỗi có cấu trúc.
func (e *ProviderError) Error() string {
	if e == nil {
		return ""
	}
	prefix := strings.TrimSpace(e.Provider)
	if prefix == "" {
		prefix = "Provider"
	}
	statusPart := strings.TrimSpace(e.ProviderStatus)
	switch {
	case e.HTTPStatus > 0 && statusPart != "":
		return fmt.Sprintf("%s error (HTTP %d, status=%s): %s", prefix, e.HTTPStatus, statusPart, e.Message)
	case e.HTTPStatus > 0:
		return fmt.Sprintf("%s returned HTTP %d: %s", prefix, e.HTTPStatus, e.Message)
	case statusPart != "":
		return fmt.Sprintf("%s error (status=%s): %s", prefix, statusPart, e.Message)
	default:
		return fmt.Sprintf("%s error: %s", prefix, e.Message)
	}
}

// [ProviderError.Unwrap] Hỗ trợ errors.Is / errors.As.
func (e *ProviderError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

// [parseProviderErrorFromBody] Trích xuất ProviderStatus và Message từ JSON body khi HTTP status >= 400.
func parseProviderErrorFromBody(provider string, httpStatus int, body []byte) *ProviderError {
	var envelope struct {
		Error struct {
			Code    int    `json:"code"`
			Status  string `json:"status"`
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
		Message string `json:"message"`
	}
	_ = json.Unmarshal(body, &envelope)
	status := strings.TrimSpace(envelope.Error.Status)
	if status == "" {
		status = strings.TrimSpace(envelope.Error.Type)
	}
	msg := strings.TrimSpace(envelope.Error.Message)
	if msg == "" {
		msg = strings.TrimSpace(envelope.Message)
	}
	if msg == "" {
		msg = strings.TrimSpace(string(body))
	}
	if httpStatus == 0 && envelope.Error.Code > 0 {
		httpStatus = envelope.Error.Code
	}
	var retryAfter time.Duration
	if httpStatus == http.StatusTooManyRequests || strings.EqualFold(status, "RESOURCE_EXHAUSTED") {
		retryAfter, _ = parseRateLimitDetails(body, "")
	}
	return &ProviderError{
		Provider:       provider,
		HTTPStatus:     httpStatus,
		ProviderStatus: status,
		Message:        msg,
		RetryAfter:     retryAfter,
	}
}

// [providerRateLimitError] Cấu trúc dữ liệu (struct) biểu diễn nhà cung cấp AI (Provider) hạn mức (Rate Limit) giới hạn lỗi phát sinh (internal/agent/providers.go).
type providerRateLimitError struct {
	message    string
	retryAfter time.Duration
}

// [providerRateLimitError.Error] Tác dụng: Xử lý nghiệp vụ lỗi phát sinh | Tệp: internal/agent/providers.go.
func (e *providerRateLimitError) Error() string { return e.message }

// [modelErrorClass] Cấu trúc dữ liệu (struct) biểu diễn Model AI lỗi phát sinh class (internal/agent/providers.go).
type modelErrorClass struct {
	retryable      bool
	compact        bool
	imageOversize  bool
	permanent      bool
	cancelled      bool
	quotaExhausted bool
	retryAfter     time.Duration
	label          string
}

// classifyModelError follows TTG IDE' useful rule: classify once, then let the
// retry loop act on the category instead of scattering string checks through
// the conversation loop.
// [classifyModelError] Tác dụng: Xử lý nghiệp vụ classify Model AI lỗi phát sinh | Gọi tới: errors.As, errors.Is, err.Error, containsAny.
func classifyModelError(err error) modelErrorClass {
	if err == nil {
		return modelErrorClass{}
	}
	if errors.Is(err, ErrProviderDailyQuotaExhausted) {
		return modelErrorClass{permanent: true, quotaExhausted: true, label: "daily quota exhausted"}
	}
	if strings.Contains(err.Error(), "GLOBAL_TOKEN_BUDGET_EXCEEDED") {
		return modelErrorClass{permanent: true, quotaExhausted: true, label: "global token budget exceeded"}
	}
	if strings.Contains(err.Error(), "LOCAL_ONLY_BLOCKED") || isRedirectPolicyBlockError(err) {
		return modelErrorClass{permanent: true, label: "outbound security policy blocked"}
	}
	if isProviderPhaseTimeout(err) {
		return modelErrorClass{permanent: true, label: "provider phase timeout"}
	}
	if errors.Is(err, context.Canceled) {
		return modelErrorClass{permanent: true, cancelled: true, label: "cancelled"}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return modelErrorClass{retryable: true, label: "transient provider error"}
	}
	var idle *stream.IdleError
	if errors.As(err, &idle) {
		// Luồng SSE bị treo (idle timeout) khi chưa bị người dùng Cancel là lỗi tạm thời có thể retry.
		return modelErrorClass{retryable: true, label: "stalled provider"}
	}
	var rateLimitErr *providerRateLimitError
	if errors.As(err, &rateLimitErr) {
		msgLower := strings.ToLower(rateLimitErr.message)
		if containsAny(msgLower, "quota exceeded", "insufficient_quota", "billing", "plan and billing", "daily limit", "monthly limit", "credit balance") {
			return modelErrorClass{quotaExhausted: true, label: "quota exhausted"}
		}
		return modelErrorClass{label: "rate limit", retryAfter: rateLimitErr.retryAfter}
	}
	var provErr *ProviderError
	if errors.As(err, &provErr) {
		if geminiSchemaRejection(provErr) != nil {
			return modelErrorClass{permanent: true, label: "provider tool schema rejection"}
		}
		statusUpper := strings.ToUpper(strings.TrimSpace(provErr.ProviderStatus))
		msgLower := strings.ToLower(provErr.Message)
		if containsAny(msgLower, "image too large", "image dimensions", "image size", "exceeds maximum") ||
			(provErr.HTTPStatus == http.StatusRequestEntityTooLarge && containsAny(msgLower, "image", "media", "photo", "picture")) {
			return modelErrorClass{imageOversize: true, label: "image payload size"}
		}
		if provErr.HTTPStatus == http.StatusRequestEntityTooLarge ||
			containsAny(msgLower, "context length", "context window", "too many tokens", "prompt is too long", "maximum model length", "payload too large", "request entity too large") {
			return modelErrorClass{compact: true, label: "context window"}
		}
		switch {
		case provErr.HTTPStatus == http.StatusBadRequest || statusUpper == "INVALID_ARGUMENT" || statusUpper == "INVALID_REQUEST_ERROR":
			return modelErrorClass{permanent: true, label: "invalid request"}
		case provErr.HTTPStatus == http.StatusUnauthorized || provErr.HTTPStatus == http.StatusForbidden ||
			statusUpper == "UNAUTHENTICATED" || statusUpper == "PERMISSION_DENIED" || statusUpper == "NOT_FOUND":
			return modelErrorClass{label: "provider configuration"}
		case provErr.HTTPStatus == http.StatusTooManyRequests || statusUpper == "RESOURCE_EXHAUSTED":
			if containsAny(msgLower, "quota exceeded", "insufficient_quota", "billing", "plan and billing", "daily limit", "monthly limit", "credit balance") {
				return modelErrorClass{quotaExhausted: true, label: "quota exhausted"}
			}
			return modelErrorClass{label: "rate limit", retryAfter: provErr.RetryAfter}
		case provErr.HTTPStatus == http.StatusRequestTimeout ||
			provErr.HTTPStatus == http.StatusInternalServerError ||
			provErr.HTTPStatus == http.StatusBadGateway ||
			provErr.HTTPStatus == http.StatusServiceUnavailable ||
			provErr.HTTPStatus == http.StatusGatewayTimeout ||
			provErr.HTTPStatus == 529 ||
			statusUpper == "UNAVAILABLE" ||
			statusUpper == "INTERNAL" ||
			statusUpper == "DEADLINE_EXCEEDED" ||
			statusUpper == "OVERLOADED_ERROR":
			return modelErrorClass{retryable: true, label: "transient provider error"}
		}
	}
	message := strings.ToLower(err.Error())
	if containsAny(message, "context canceled", "operation was canceled", "request canceled") {
		return modelErrorClass{permanent: true, cancelled: true, label: "cancelled"}
	}
	if containsAny(message, "image too large", "image dimensions", "image size", "exceeds maximum") {
		return modelErrorClass{imageOversize: true, label: "image payload size"}
	}
	if containsAny(message, "context length", "context window", "too many tokens", "prompt is too long", "maximum model length", "payload too large", "request entity too large", "http 413", "status 413") {
		return modelErrorClass{compact: true, label: "context window"}
	}
	if containsAny(message, "http 400", "status 400", "status=invalid_argument", "invalid_argument", "bad request", "malformed request") {
		return modelErrorClass{permanent: true, label: "invalid request"}
	}
	if containsAny(message, "invalid streamed response", "incomplete or invalid json arguments", "malformed tool call", "invalid tool arguments") {
		return modelErrorClass{permanent: true, label: "malformed model output"}
	}
	if containsAny(message, "http 401", "http 403", "status 401", "status 403", "status=unauthenticated", "status=permission_denied", "unauthorized", "forbidden", "invalid api key", "model not found", "invalid model", "unsupported model") {
		return modelErrorClass{label: "provider configuration"}
	}
	if containsAny(message, "quota exceeded", "insufficient_quota", "billing", "plan and billing", "daily limit", "monthly limit", "credit balance") {
		return modelErrorClass{quotaExhausted: true, label: "quota exhausted"}
	}
	if containsAny(message, "http 429", "status 429", "rate limit", "too many requests", "retry after", "status=resource_exhausted") {
		// callOpenAICompatible already honors explicit Retry-After values. A
		// second blind retry would violate the provider's requested wait.
		return modelErrorClass{label: "rate limit"}
	}
	if containsAny(message, "http 500", "http 502", "http 503", "http 504", "http 529", "status 500", "status 502", "status 503", "status 504", "status 529", "status=unavailable", "status=internal", "status=deadline_exceeded", "experiencing high demand", "spikes in demand", "temporarily unavailable", "overloaded", "service unavailable", "timeout", "timed out", "deadline exceeded", "connection reset", "connection refused", "stream ended early", "incomplete streamed response", "no completion marker") {
		return modelErrorClass{retryable: true, label: "transient provider error"}
	}
	if strings.Contains(message, "partial model output was emitted and the request was not replayed") {
		return modelErrorClass{permanent: true, label: "partial provider response"}
	}
	return modelErrorClass{label: "model error"}
}

// [modelRecoveryDelay] Tác dụng: Xử lý nghiệp vụ Model AI recovery delay | Gọi tới: rand.Int63n.
func modelRecoveryDelay(cycle int) time.Duration {
	var base time.Duration
	switch cycle {
	case 1:
		base = 15 * time.Second
	case 2:
		base = 30 * time.Second
	default:
		base = 60 * time.Second
	}
	jitter := time.Duration(rand.Int63n(int64(base*2/5+1))) - base/5
	return base + jitter
}

// [AgentRuntime.waitForModelRecovery] Tác dụng: Xử lý nghiệp vụ wait for Model AI recovery | Gọi tới: h.recoveryWait, timer.Stop, ctx.Err.
func (h *AgentRuntime) waitForModelRecovery(ctx context.Context, delay time.Duration) error {
	if h.recoveryWait != nil {
		return h.recoveryWait(ctx, delay)
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// [containsAny] Tác dụng: Xử lý nghiệp vụ contains any | Tệp: internal/agent/providers.go.
func containsAny(value string, needles ...string) bool {
	for _, needle := range needles {
		if strings.Contains(value, needle) {
			return true
		}
	}
	return false
}

// callModelWithRecovery adds bounded recovery around the provider adapter:
// compact once for an oversized request, or retry short-lived transport/server
// failures twice with cancellation-aware backoff.
// [AgentRuntime.callModelWithRecovery] Tác dụng: Gọi kết nối tới Model AI with recovery | Gọi tới: h.callModelWithRecoveryRoute.
func (h *AgentRuntime) callModelWithRecovery(
	ctx context.Context,
	sessionID string,
	history *ContextHistory,
	tools []map[string]any,
	requireToolChoice bool,
	cfg AgentRuntimeConfig,
) (*ParsedModelOutput, error) {
	output, _, err := h.callModelWithRecoveryRoute(ctx, sessionID, history, tools, requireToolChoice, cfg)
	return output, err
}

// [runtimeConfigForFallback] Tác dụng: Xử lý nghiệp vụ bộ thực thi AgentRuntime cấu hình hệ thống for Model dự phòng tự xoay | Gọi tới: ExplicitVisionCapability, DefaultOutputTokenLimit.
func runtimeConfigForFallback(current AgentRuntimeConfig, model MultiAIConfig, remaining []MultiAIConfig) AgentRuntimeConfig {
	current.Model = model.Model
	current.ModelConfigID = model.ID
	current.ProviderID = model.ProviderID
	current.ProviderName = model.ProviderName
	if current.ProviderName == "" {
		current.ProviderName = model.Name
	}
	current.BaseURL = model.BaseURL
	current.APIKey = model.APIKey
	// A fallback re-resolves only the explicit override. A name/catalog guess
	// must not become a hard text-only verdict on the new route.
	current.SupportsVision = ExplicitVisionCapability(model)
	current.MaxOutputTokens = DefaultOutputTokenLimit(model.BaseURL)
	if model.ContextWindow > 0 {
		current.TokenLimit = model.ContextWindow
	}
	if model.MaxOutputTokens > 0 {
		current.MaxOutputTokens = model.MaxOutputTokens
	}
	if model.Timeouts != nil {
		current.Timeouts = *model.Timeouts
	}
	if model.ToolTransport == "native" || (model.ToolTransport == "text" && IsERTBCanaryEnabled(current)) {
		current.ERTBToolTransport = model.ToolTransport
	} else {
		current.ERTBToolTransport = "native"
	}
	current.AssistantPromptProfile = model.AssistantPromptProfile
	current.LocalOnly = model.LocalOnly
	current.AllowedRedirectHosts = append([]string(nil), model.AllowedRedirectHosts...)
	current.QuotaGroup = model.QuotaGroup
	current.QuotaScopeMode = model.QuotaScopeMode
	current.FallbackModels = append([]MultiAIConfig(nil), remaining...)
	if model.LocalOnly {
		current.FallbackModels, current.SubagentModel, current.VisionModel = nil, nil, nil
	}
	return current
}

func isLocalEndpointURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Hostname() == "" {
		return false
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "localhost" || host == "127.0.0.1" || host == "::1" {
		return true
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		return true
	}
	return false
}

// [credentialCooldownForFailure] Tác dụng: Xử lý nghiệp vụ thông tin xác thực API Key thời gian nghỉ hạn mức (Cooldown) for failure | Gọi tới: errors.As.
func credentialCooldownForFailure(reason string, failure error) time.Duration {
	switch reason {
	case "rate limit":
		var rateLimit *providerRateLimitError
		if errors.As(failure, &rateLimit) && rateLimit.retryAfter > 0 {
			return min(rateLimit.retryAfter, 24*time.Hour)
		}
		var provErr *ProviderError
		if errors.As(failure, &provErr) && provErr.RetryAfter > 0 {
			return min(provErr.RetryAfter, 24*time.Hour)
		}
		return time.Minute
	case "provider configuration":
		return 5 * time.Minute
	default:
		return 30 * time.Second
	}
}

// Tác dụng: Điều phối gọi Model AI kèm cơ chế Tự động Xoay Model (Auto-Rotate) khi gặp Rate Limit (429), hết Quota hoặc lỗi kết nối, giúp cuộc trò chuyện tiếp tục liền mạch không bị ngắt quãng.
// Gọi từ / Liên kết: callModelWithRecovery -> callModelOrFallbackWithConfig (internal/agent/providers.go) & Phát sự kiện "model_rotated" tới App.tsx / AssistantWindow.tsx.
// [AgentRuntime.callModelWithRecoveryRoute] Tác dụng: Gọi kết nối tới Model AI with recovery route | Gọi tới: cloneRuntimeConfig, imageBlockCount, h.modelCredentialCooling, h.ResetModelCredentialCooldown, h.coolModelCredential, runtimeConfigForFallback, h.SetConfig, h.emit, activateFallback, context.WithValue, h.callModelOrFallbackWithConfig, Load, h.GetAccountPool, pool.HasCredentials, pool.Select, selectCredential, call, pool.MarkOK, h.GetUsageAccumulator, acc.Record, ctx.Err, pool.MarkExhausted, pool.HasAvailable, classifyModelError, containsAny, media.ShrinkMessagesImages, history.CompactForRequest, history.ReduceToolResults, modelRecoveryDelay, h.waitForModelRecovery.
func (h *AgentRuntime) callModelWithRecoveryRoute(
	ctx context.Context,
	sessionID string,
	history *ContextHistory,
	tools []map[string]any,
	requireToolChoice bool,
	cfg AgentRuntimeConfig,
	runtimeNotice ...string,
) (*ParsedModelOutput, AgentRuntimeConfig, error) {
	cfg = cloneRuntimeConfig(cfg)
	if history == nil {
		history = &ContextHistory{}
	}
	fallbacks := append([]MultiAIConfig(nil), cfg.FallbackModels...)
	if cfg.LocalOnly {
		fallbacks = nil
	} else if isLocalEndpointURL(cfg.BaseURL) {
		filtered := make([]MultiAIConfig, 0, len(fallbacks))
		for _, fb := range fallbacks {
			if isLocalEndpointURL(fb.BaseURL) {
				filtered = append(filtered, fb)
			}
		}
		fallbacks = filtered
	}
	cfg.FallbackModels = append([]MultiAIConfig(nil), fallbacks...)
	imageInput := imageBlockCount(history.messages) > 0
	activateFallback := func(reason string, failure error) bool {
		// Lượt 1: Ưu tiên chọn model trong danh sách xoay chưa bị cooldown.
		// Lượt 2: Nếu toàn bộ ứng viên đều đang vướng cooldown cũ, tự động mở khóa ứng viên kế tiếp để tiếp tục xoay.
		for pass := 0; pass < 2; pass++ {
			for i := 0; i < len(fallbacks); i++ {
				next := fallbacks[i]
				if next.ID == "" || (next.Model == cfg.Model && next.BaseURL == cfg.BaseURL && next.APIKey == cfg.APIKey && next.ProviderID == cfg.ProviderID) {
					continue
				}
				if pass == 0 && h.modelCredentialCooling(next.ID) {
					continue
				}
				if pass == 1 {
					h.ResetModelCredentialCooldown(next.ID)
				}
				fallbacks = append(fallbacks[:i], fallbacks[i+1:]...)
				oldModel, oldProvider := cfg.Model, cfg.ProviderName
				if reason != "credential cooldown" {
					h.coolModelCredential(cfg.ModelConfigID, credentialCooldownForFailure(reason, failure))
				}
				cfg = runtimeConfigForFallback(cfg, next, fallbacks)
				h.SetConfig(cfg)
				h.emit("status", sessionID, fmt.Sprintf("🔄 Model %s (%s) gặp giới hạn/lỗi (%s) → Tự động xoay sang %s (%s) và tiếp tục chat...", oldModel, oldProvider, reason, next.Model, cfg.ProviderName))
				h.emit("model_rotated", sessionID, map[string]any{
					"fromModel":    oldModel,
					"fromProvider": oldProvider,
					"toModel":      next.Model,
					"toModelId":    next.ID,
					"toProvider":   cfg.ProviderName,
					"reason":       reason,
				})
				return true
			}
		}
		return false
	}
	if !imageInput && h.modelCredentialCooling(cfg.ModelConfigID) {
		if !activateFallback("credential cooldown", nil) {
			return nil, cfg, fmt.Errorf("model credential %q is cooling down and no configured fallback is available", cfg.ModelConfigID)
		}
	}
	turnIndex := ModelTurnIndexFromContext(ctx)
	var attemptSeq int64
	var historyCompacted bool
	var imageShrunk bool
	call := func() (*ParsedModelOutput, error) {
		seq := atomic.AddInt64(&attemptSeq, 1)
		activity := &modelStreamActivity{
			turn:      turnIndex,
			attemptID: fmt.Sprintf("turn_%d_attempt_%d", turnIndex, seq),
		}
		callCtx := context.WithValue(ctx, modelStreamActivityKey{}, activity)
		requestMessages := messagesWithRuntimeNotice(history.messages, runtimeNotice...)
		if ctx.Value(researchContextGuardKey{}) == true {
			if _, _, withinLimit := researchContextSize(requestMessages, tools, "", cfg); !withinLimit {
				return nil, &researchContextLimitError{previousDispatch: seq > 1}
			}
		}
		output, err := h.callModelOrFallbackWithConfig(callCtx, sessionID, cfg, requestMessages, tools, requireToolChoice)
		if err != nil && activity.emitted.Load() {
			cls := classifyModelError(err)
			canRecover := !cls.cancelled && !cls.permanent && (cls.retryable || (cls.imageOversize && imageInput && !imageShrunk) || (cls.compact && !historyCompacted) || cls.label == "rate limit" || (cls.quotaExhausted && len(fallbacks) > 0) || len(fallbacks) > 0)
			if canRecover {
				h.emit("response_retracted", sessionID, map[string]any{
					"turn":      activity.turn,
					"attemptId": activity.attemptID,
					"reason":    "transient_stream_error_retry",
				})
				return output, err
			}
			h.emit("status", sessionID, "The provider failed after emitting partial output; the request was not replayed to avoid duplicate output.")
			return output, fmt.Errorf("partial model output was emitted and the request was not replayed: %w", err)
		}
		return output, err
	}

	transientRetries := 0
	recoveryCycles := 0
	rateLimitRetries := 0

	providerKey := strings.ToLower(strings.TrimSpace(cfg.ProviderName))
	if providerKey == "" {
		providerKey = strings.ToLower(strings.TrimSpace(cfg.ProviderID))
	}
	if providerKey == "" {
		if strings.Contains(cfg.BaseURL, "anthropic") {
			providerKey = "anthropic"
		} else if strings.Contains(cfg.BaseURL, "openrouter") {
			providerKey = "openrouter"
		} else if strings.Contains(cfg.BaseURL, "openai") {
			providerKey = "openai"
		} else if strings.Contains(cfg.BaseURL, "deepseek") {
			providerKey = "deepseek"
		} else if strings.Contains(cfg.BaseURL, "gemini") || strings.Contains(cfg.BaseURL, "googleapis") {
			providerKey = "gemini"
		}
	}

	pool := h.GetAccountPool(providerKey)
	baseQuotaGroup := cfg.QuotaGroup
	baseQuotaScopeMode := cfg.QuotaScopeMode
	var activeCred *PooledCredential
	selectCredential := func() {
		if pool != nil && pool.HasCredentials() {
			if cred, err := pool.Select(cfg.Model); err == nil && cred != nil {
				activeCred = cred
				if strings.TrimSpace(cred.AccessToken) != "" {
					cfg.APIKey = cred.AccessToken
				}
				if strings.TrimSpace(cred.BaseURL) != "" {
					cfg.BaseURL = cred.BaseURL
				}
				if strings.TrimSpace(cred.QuotaGroup) != "" {
					cfg.QuotaGroup = cred.QuotaGroup
				} else {
					cfg.QuotaGroup = baseQuotaGroup
				}
				if strings.TrimSpace(cred.QuotaScopeMode) != "" {
					cfg.QuotaScopeMode = cred.QuotaScopeMode
				} else {
					cfg.QuotaScopeMode = baseQuotaScopeMode
				}
			}
		}
	}
	selectCredential()

	for {
		output, err := call()
		if err == nil {
			if activeCred != nil && pool != nil {
				pool.MarkOK(activeCred.ID)
			}
			return output, cfg, nil
		}
		if ctx.Err() != nil {
			return nil, cfg, ctx.Err()
		}
		var contextLimit *researchContextLimitError
		if errors.As(err, &contextLimit) {
			return nil, cfg, err
		}

		errLower := strings.ToLower(err.Error())
		if activeCred != nil && pool != nil {
			if strings.Contains(errLower, "401") || strings.Contains(errLower, "unauthorized") || strings.Contains(errLower, "invalid_token") || strings.Contains(errLower, "token_revoked") {
				pool.MarkExhausted(activeCred.ID, 401, "invalid_token", err.Error(), time.Time{}, "")
				h.emit("status", sessionID, fmt.Sprintf("Credential %q failed authentication; rotating to next account in pool.", activeCred.Label))
				if pool.HasAvailable(cfg.Model) {
					selectCredential()
					transientRetries, recoveryCycles, rateLimitRetries, historyCompacted = 0, 0, 0, false
					continue
				}
			} else if errors.Is(err, ErrProviderDailyQuotaExhausted) || strings.Contains(errLower, "429") || strings.Contains(errLower, "rate limit") || strings.Contains(errLower, "too many requests") {
				pool.MarkExhausted(activeCred.ID, 429, "rate_limit_exceeded", err.Error(), time.Time{}, "")
				h.emit("status", sessionID, fmt.Sprintf("Credential %q rate limited; rotating to next account in pool.", activeCred.Label))
				if pool.HasAvailable(cfg.Model) {
					selectCredential()
					transientRetries, recoveryCycles, rateLimitRetries, historyCompacted = 0, 0, 0, false
					continue
				}
			}
		}

		classified := classifyModelError(err)
		if classified.cancelled {
			return nil, cfg, err
		}
		if imageInput && !imageShrunk && (classified.imageOversize || (classified.compact && containsAny(errLower, "payload too large", "request entity too large", "413"))) {
			imageShrunk = true
			history.messages = media.ShrinkMessagesImages(history.messages, 1200, 75)
			h.emit("status", sessionID, "The provider rejected image payload size; downscaling images and retrying once.")
			continue
		}
		if classified.permanent {
			return nil, cfg, err
		}
		if classified.compact && !historyCompacted {
			historyCompacted = true
			history.CompactForRequest(cfg.TokenLimit, cfg.MaxOutputTokens, cfg.CompactionThreshold, tools)
			if cfg.TokenLimit > 0 {
				history.ReduceToolResults(max(2048, cfg.TokenLimit/2))
			}
			h.emit("status", sessionID, "The provider rejected the context size; compacting history and retrying once.")
			continue
		}
		if !classified.retryable {
			if activateFallback(classified.label, err) {
				transientRetries, recoveryCycles, rateLimitRetries, historyCompacted = 0, 0, 0, false
				continue
			}
			if classified.label == "rate limit" && !classified.quotaExhausted && classified.retryAfter > 0 && classified.retryAfter <= time.Minute && rateLimitRetries < 2 {
				rateLimitRetries++
				h.emit("status", sessionID, fmt.Sprintf("Rate limit reached; waiting %s as requested by provider (%d/2).", formatRetryDelay(classified.retryAfter), rateLimitRetries))
				if waitErr := h.waitForModelRecovery(ctx, classified.retryAfter); waitErr != nil {
					return nil, cfg, waitErr
				}
				continue
			}
			if !imageInput {
				if classified.retryable && (len(cfg.FallbackModels) > 0 || classified.label == "quota" || classified.label == "auth") {
					h.coolModelCredential(cfg.ModelConfigID, credentialCooldownForFailure(classified.label, err))
				}
			}
			return nil, cfg, err
		}
		// Khi đang bật Auto-Rotate và có sẵn Model dự phòng, xoay ngay sang Model tiếp theo sau tối đa 1 lần thử nhanh thay vì chờ chu kỳ 15s-60s.
		if len(fallbacks) > 0 && transientRetries >= 1 {
			if activateFallback(classified.label, err) {
				transientRetries, recoveryCycles, rateLimitRetries, historyCompacted = 0, 0, 0, false
				continue
			}
		}
		var delay time.Duration
		if transientRetries < 2 {
			delay = 500 * time.Millisecond * time.Duration(1<<transientRetries)
			transientRetries++
			h.emit("status", sessionID, "The AI provider had a temporary error; retrying in "+delay.String()+".")
		} else {
			if recoveryCycles >= cfg.AutoRecoveryCycles {
				if activateFallback(classified.label, err) {
					transientRetries, recoveryCycles, rateLimitRetries, historyCompacted = 0, 0, 0, false
					continue
				}
				return nil, cfg, err
			}
			recoveryCycles++
			delay = modelRecoveryDelay(recoveryCycles)
			h.emit("status", sessionID, fmt.Sprintf("Provider temporarily unavailable; automatic recovery in %s (cycle %d/%d). Stop the request to cancel.", delay.Round(time.Second), recoveryCycles, cfg.AutoRecoveryCycles))
			transientRetries = 0
		}
		if err := h.waitForModelRecovery(ctx, delay); err != nil {
			return nil, cfg, err
		}
	}
}

// ModelProbeResult reports reachability, tool-calling capability, latency, and token usage
// from a tracked per-attempt model probe.
type ModelProbeResult struct {
	ModelID          string
	ModelName        string
	BaseURL          string
	Reachable        bool
	SupportsTools    bool
	SupportsUsage    bool
	TTFTMs           int64
	PromptTokens     int
	CompletionTokens int
	TotalTokens      int
	Error            string
}

var defaultProbeUsageAccumulator = billing.NewUsageAccumulator(billing.DefaultCostTable())

// DefaultProbeUsageAccumulator exposes aggregated usage recorded by standalone model probes
// when callers do not pass a dedicated UsageAccumulator.
func DefaultProbeUsageAccumulator() *UsageAccumulator {
	return defaultProbeUsageAccumulator
}

// ProbeModelInference executes a bounded single-attempt model readiness & tool-support probe
// through doTrackedModelAttempt so every probe honors sharedProviderRateLimiter, budget reservation,
// ModelRequestGuard, LocalOnly, cross-origin redirect blocking, and UsageAccumulator reconciliation.
func ProbeModelInference(ctx context.Context, cfg AgentRuntimeConfig, acc *UsageAccumulator) ModelProbeResult {
	res := ModelProbeResult{
		ModelID:   cfg.ModelConfigID,
		ModelName: cfg.Model,
		BaseURL:   cfg.BaseURL,
	}
	if acc == nil {
		acc = defaultProbeUsageAccumulator
	}
	endpoint, err := openAICompatibleEndpoint(cfg)
	if err != nil {
		res.Error = err.Error()
		return res
	}
	const maxTok = 128
	payloadMap := map[string]any{
		"model": cfg.Model,
		"messages": []map[string]any{
			{"role": "user", "content": "Call tool ping_check with value 'ok'."},
		},
		"tools": []map[string]any{{
			"type": "function",
			"function": map[string]any{
				"name":        "ping_check",
				"description": "Echo ping",
				"parameters": map[string]any{
					"type":       "object",
					"properties": map[string]any{"value": map[string]any{"type": "string"}},
					"required":   []string{"value"},
				},
			},
		}},
		"max_tokens": maxTok,
		"stream":     false,
	}
	body, err := json.Marshal(payloadMap)
	if err != nil {
		res.Error = err.Error()
		return res
	}
	if ctx == nil {
		ctx = context.Background()
	}
	probeCtx, cancel := context.WithTimeout(ctx, timeoutSeconds(cfg.Timeouts.RequestSeconds, 20))
	defer cancel()
	sessionID := "probe_" + strings.TrimSpace(cfg.ModelConfigID)
	if sessionID == "probe_" {
		sessionID = "probe_" + strings.TrimSpace(cfg.Model)
	}
	attr := UsageAttributionFromContext(probeCtx)
	rootID := strings.TrimSpace(attr.RootTaskID)
	if rootID == "" {
		rootID = sessionID
	}
	probeCtx = WithUsageAttribution(probeCtx, rootID, attr.ParentSessionID, attr.ChildTaskID, "probe")
	callbacks := modelCallbacks{
		ActiveSessionID: sessionID,
		Logical:         newModelLogicalCallState(probeCtx, sessionID, cfg, acc, nil),
	}

	t0 := time.Now()
	attempt, resp, doErr := doTrackedModelAttempt(probeCtx, cfg, "openai-compatible", sessionID, &callbacks, endpoint, body, 0, maxTok, func(reqCtx context.Context) (*http.Request, error) {
		req, rErr := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, bytes.NewReader(body))
		if rErr != nil {
			return nil, rErr
		}
		req.Header.Set("Content-Type", "application/json")
		setOpenAICompatibleAuth(req, cfg, cfg.APIKey)
		return req, nil
	})
	res.TTFTMs = time.Since(t0).Milliseconds()
	if doErr != nil {
		res.Error = doErr.Error()
		return res
	}
	defer resp.Body.Close()
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if readErr != nil {
		attempt.FinishResponse(&streamAttemptCapture{StreamInterrupted: true}, readErr, parseModelRateLimitHeaders(resp.Header))
		res.Error = readErr.Error()
		return res
	}
	if resp.StatusCode != http.StatusOK {
		delay, msg := parseRateLimitDetails(raw, resp.Header.Get("Retry-After"))
		daily := resp.StatusCode == http.StatusTooManyRequests && (delay >= 10*time.Minute || strings.Contains(strings.ToLower(msg), "per day"))
		attempt.FinishHTTPError(resp.StatusCode, raw, delay, resp.StatusCode == http.StatusTooManyRequests, daily)
		res.Error = fmt.Sprintf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw[:min(len(raw), 180)])))
		return res
	}
	var parsed struct {
		ID      string `json:"id"`
		Choices []struct {
			Message struct {
				Content   string `json:"content"`
				ToolCalls []any  `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
	}
	if uErr := json.Unmarshal(raw, &parsed); uErr != nil {
		attempt.FinishResponse(&streamAttemptCapture{OutputBytes: len(raw), StreamInterrupted: true}, uErr, parseModelRateLimitHeaders(resp.Header))
		res.Error = "invalid JSON response: " + uErr.Error()
		return res
	}
	capture := &streamAttemptCapture{
		ProviderResponseID: strings.TrimSpace(parsed.ID),
		OutputBytes:        len(raw),
	}
	if parsedU, uOK := parseBodyUsageDetailed(raw); uOK {
		capture.PartialUsage = parsedU.Partial
		capture.HasConfirmedInput = parsedU.HasConfirmedInput
		capture.HasConfirmedOutput = parsedU.HasConfirmedOutput
		capture.Usage = ModelUsage{
			UsageProvided:    true,
			PromptTokens:     parsedU.PromptTokens,
			CompletionTokens: parsedU.CompletionTokens,
			CachedTokens:     parsedU.CachedTokens,
			ReasoningTokens:  parsedU.ReasoningTokens,
			TotalTokens:      parsedU.TotalTokens,
		}
		res.SupportsUsage = !parsedU.Partial
		res.PromptTokens = parsedU.PromptTokens
		res.CompletionTokens = parsedU.CompletionTokens
		res.TotalTokens = parsedU.TotalTokens
	}
	attempt.FinishResponse(capture, nil, parseModelRateLimitHeaders(resp.Header))
	res.Reachable = true
	if len(parsed.Choices) > 0 && len(parsed.Choices[0].Message.ToolCalls) > 0 {
		res.SupportsTools = true
	}
	return res
}
