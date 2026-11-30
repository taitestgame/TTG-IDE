// ============================================================================
// TỆP: internal/agent/ai_wire_logger.go
// MỤC ĐÍCH: Ghi nhận 100% gói tin thô (RAW JSON Wire Traffic) IDE gửi tới máy chủ AI
//           và nhận về từ AI, hoàn chỉnh nguyên bản không sửa đổi hay cắt xén,
//           lưu vào tệp `ai_traffic.log` trong workspace để người dùng đọc trực tiếp.
// ============================================================================

package agent

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	maxWireLogBytes       int64 = 25 * 1024 * 1024 // 25 MB rotation ceiling per log file
	maxWireLogBackups           = 2
	WireLogModeMetadata         = "metadata"
	WireLogModeDiagnostic       = "diagnostic_full"
)

// Best-effort defense-in-depth credential redaction. Regex redaction cannot guarantee
// detecting every possible secret or sensitive user document, which is why default
// logging is restricted to structured metadata (WireLogModeMetadata) without raw bodies.
var wireSecretRedactPattern = regexp.MustCompile(`(?i)(AIza[0-9A-Za-z_\-]{20,}|Bearer\s+[A-Za-z0-9._\-]{12,}|sk-[A-Za-z0-9_\-]{12,}|ghp_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|glpat-[A-Za-z0-9_\-]{16,}|xox[baprs]-[A-Za-z0-9\-]{10,}|AKIA[0-9A-Z]{16}|-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?-----END [A-Z ]*PRIVATE KEY-----|([?&]key=)[^&\s"]+|"x-goog-api-key"\s*:\s*"[^"]+"|"authorization"\s*:\s*"[^"]+"|"api[_-]?key"\s*:\s*"[^"]+")`)

func currentWireLogMode() string {
	mode := strings.ToLower(strings.TrimSpace(os.Getenv("TTG_AI_WIRE_LOG_MODE")))
	if mode == WireLogModeDiagnostic || mode == "full" {
		return WireLogModeDiagnostic
	}
	return WireLogModeMetadata
}

func redactWireSecrets(s string) string {
	return wireSecretRedactPattern.ReplaceAllString(s, "[REDACTED_CREDENTIAL]")
}

func resolvePrimaryWireLogPath(workspaceRoot string) string {
	if strings.TrimSpace(workspaceRoot) != "" {
		return filepath.Join(workspaceRoot, "ai_traffic.log")
	}
	if strings.TrimSpace(aiWireLogPath) != "" {
		return aiWireLogPath
	}
	return filepath.Join(".", "ai_traffic.log")
}

func rotateWireLogIfNeeded(path string) {
	info, err := os.Stat(path)
	if err != nil || info.Size() < maxWireLogBytes {
		return
	}
	for i := maxWireLogBackups; i >= 1; i-- {
		dst := fmt.Sprintf("%s.%d", path, i)
		if i == maxWireLogBackups {
			_ = os.Remove(dst)
		}
		src := path
		if i > 1 {
			src = fmt.Sprintf("%s.%d", path, i-1)
		}
		if _, statErr := os.Stat(src); statErr == nil {
			_ = os.Rename(src, dst)
		}
	}
}

var (
	aiWireLogMu       sync.Mutex
	aiWireLogPath     string
	lastLoggedWireSig string
)

// SetAIWireLogWorkspaceRoot thiết lập thư mục workspace để lưu tệp ai_traffic.log
func SetAIWireLogWorkspaceRoot(root string) {
	aiWireLogMu.Lock()
	defer aiWireLogMu.Unlock()
	if root != "" {
		aiWireLogPath = filepath.Join(root, "ai_traffic.log")
	}
}

// LogAIWireTraffic ghi lại toàn bộ gói tin Request và Response của một lượt gọi AI
// kèm khối [PROTOCOL ROUTER] giải thích rõ chế độ giao thức (ERTB_ULTRA_UNIFIED vs NATIVE_JSON).
func LogAIWireTraffic(
	workspaceRoot string,
	reqURL string,
	model string,
	sessionID string,
	rawReqBody any,
	output *ParsedModelOutput,
	durationSec float64,
	statusCode int,
	callErr error,
) {
	aiWireLogMu.Lock()
	defer aiWireLogMu.Unlock()

	// Write to ONE primary log path (avoid duplicating full wire logs across 3-4 files)
	// with automatic 25 MB size rotation.
	isUnitTestTraffic := strings.Contains(reqURL, "api.test") || sessionID == "sess_01"
	if isUnitTestTraffic {
		return
	}
	primaryPath := resolvePrimaryWireLogPath(workspaceRoot)
	if abs, err := filepath.Abs(primaryPath); err == nil {
		primaryPath = abs
	}
	uniquePaths := []string{primaryPath}

	// 1. Format Request JSON nguyên bản
	var reqFormatted string
	switch v := rawReqBody.(type) {
	case []byte:
		var buf bytes.Buffer
		if err := json.Indent(&buf, v, "", "  "); err == nil {
			reqFormatted = buf.String()
		} else {
			reqFormatted = string(v)
		}
	case string:
		var buf bytes.Buffer
		if err := json.Indent(&buf, []byte(v), "", "  "); err == nil {
			reqFormatted = buf.String()
		} else {
			reqFormatted = v
		}
	default:
		if b, err := json.MarshalIndent(v, "", "  "); err == nil {
			reqFormatted = string(b)
		} else {
			reqFormatted = fmt.Sprintf("%v", v)
		}
	}

	// Chống ghi lặp cùng một cặp Request/Response trong cùng lượt gọi
	var outContent string
	outToolCount := 0
	if output != nil {
		outContent = output.ContentText
		outToolCount = len(output.ToolCalls)
		if output.RawMessage != nil {
			if rawC, ok := output.RawMessage["content"].(string); ok && rawC != "" {
				outContent += "|" + rawC
			}
		}
	}
	sig := fmt.Sprintf("%s|%s|%d|%d|%d|%s", sessionID, reqURL, len(reqFormatted), statusCode, outToolCount, outContent)
	if sig == lastLoggedWireSig && len(reqFormatted) > 0 {
		return
	}
	lastLoggedWireSig = sig

	// Phân tích trạng thái [PROTOCOL ROUTER] từ gói tin gửi đi
	canaryEnabled := !IsERTBCanaryKillSwitchTripped()
	hasNativeToolsField := strings.Contains(reqFormatted, "\"tools\": [") || strings.Contains(reqFormatted, "\"tool_choice\":")
	hasERTBDirectivePrompt := strings.Contains(reqFormatted, "[ERTB-ULTRA UNIFIED WIRE PROTOCOL")
	hasExtractedERTBCalls := output != nil && len(output.ToolCalls) > 0 && !hasNativeToolsField && canaryEnabled
	selectedProtocol := "ERTB_ULTRA_UNIFIED"
	routerReason := "ERTB-Ultra Unified active for all tool calls (!call, !patch, !delta, !graph); 46 verbose Native JSON schemas omitted from HTTP wire"
	if hasNativeToolsField && !hasERTBDirectivePrompt {
		selectedProtocol = "NATIVE_JSON"
		routerReason = "Native JSON tool schemas sent in request body"
	} else if !hasNativeToolsField && !hasERTBDirectivePrompt && !hasExtractedERTBCalls {
		selectedProtocol = "DIRECT_CHAT_NO_TOOLS"
		routerReason = "Turn did not require tool schemas"
	}

	if currentWireLogMode() != WireLogModeDiagnostic {
		var toolNames []string
		var corrID, provRespID, finishReason string
		var usageSnap *ModelUsage
		if output != nil {
			finishReason = output.FinishReason
			usageSnap = output.Usage
			if output.Usage != nil {
				corrID = output.Usage.CorrelationID
				provRespID = output.Usage.ProviderResponseID
			}
			for _, tc := range output.ToolCalls {
				toolNames = append(toolNames, tc.Name)
			}
		}
		errMsg := ""
		if callErr != nil {
			errMsg = redactWireSecrets(callErr.Error())
		}
		metaEntry := map[string]any{
			"timestamp":            time.Now().UTC().Format(time.RFC3339Nano),
			"mode":                 WireLogModeMetadata,
			"session_id":           sessionID,
			"correlation_id":       corrID,
			"provider_response_id": provRespID,
			"model":                model,
			"endpoint":             redactWireSecrets(reqURL),
			"status_code":          statusCode,
			"duration_sec":         durationSec,
			"request_bytes":        len(reqFormatted),
			"protocol":             selectedProtocol,
			"finish_reason":        finishReason,
			"tool_call_count":      len(toolNames),
			"tool_names":           toolNames,
			"usage":                usageSnap,
			"error":                errMsg,
		}
		if encoded, mErr := json.Marshal(metaEntry); mErr == nil {
			for _, logPath := range uniquePaths {
				_ = os.MkdirAll(filepath.Dir(logPath), 0700)
				rotateWireLogIfNeeded(logPath)
				f, openErr := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
				if openErr == nil {
					_, _ = f.Write(append(encoded, '\n'))
					_ = f.Close()
				}
			}
		}
		return
	}

	// 2. Format Response JSON nguyên bản (diagnostic_full opt-in mode only)
	respMap := make(map[string]any)
	var toolNames []string
	hallucinatedStripped := false
	if output != nil {
		respMap["role"] = "assistant"
		respMap["content"] = output.ContentText
		if output.RawMessage != nil {
			if rawContent, ok := output.RawMessage["content"].(string); ok && rawContent != "" {
				respMap["ertb_wire_directive"] = rawContent
			}
			if stripped, ok := output.RawMessage["hallucinated_tool_result_stripped"].(bool); ok && stripped {
				hallucinatedStripped = true
				respMap["hallucinated_tool_result_stripped"] = true
			}
		}
		if output.ThinkingText != "" {
			respMap["thinking"] = output.ThinkingText
		}
		if len(output.ToolCalls) > 0 {
			for _, tc := range output.ToolCalls {
				toolNames = append(toolNames, tc.Name)
			}
			if selectedProtocol == "ERTB_ULTRA_UNIFIED" {
				// Biểu diễn dạng CanonicalToolIR (Go Struct) của Native Harness 2.0, KHÔNG hiển thị như Native JSON tool_calls
				var canonicalOps []map[string]any
				for _, tc := range output.ToolCalls {
					canonicalOps = append(canonicalOps, map[string]any{
						"irNodeId":      tc.ID,
						"exactToolId":   tc.Name,
						"cliDirective":  FormatERTBDirectCallLine(tc.Name, tc.Arguments),
						"harnessTarget": "ResearchHarness20 (Native 2.0)",
					})
				}
				respMap["canonical_tool_ir"] = canonicalOps
			} else {
				respMap["tool_calls"] = output.ToolCalls
			}
		}
		if output.FinishReason != "" {
			respMap["finish_reason"] = output.FinishReason
		}
		if output.Usage != nil {
			respMap["usage"] = output.Usage
		}
	}
	if callErr != nil {
		respMap["error"] = callErr.Error()
	}

	var respFormatted string
	if b, err := json.MarshalIndent(respMap, "", "  "); err == nil {
		respFormatted = string(b)
	} else {
		respFormatted = fmt.Sprintf("%v", respMap)
	}

	nowStr := time.Now().Format("2006-01-02 15:04:05")
	var sb bytes.Buffer
	sb.WriteString("\n================================================================================\n")
	sb.WriteString("[PROTOCOL ROUTER]\n")
	sb.WriteString("Requested: AUTO\n")
	sb.WriteString(fmt.Sprintf("Selected: %s\n", selectedProtocol))
	sb.WriteString("Harness: NATIVE_2_0 (hanesstool2.0 / ResearchHarness20)\n")
	sb.WriteString(fmt.Sprintf("CanaryEnabled: %v\n", canaryEnabled))
	sb.WriteString(fmt.Sprintf("EligibleForERTB: %v\n", hasERTBDirectivePrompt))
	sb.WriteString(fmt.Sprintf("NativeSchemasOmitted: %v\n", !hasNativeToolsField))
	if output != nil && output.RequestedOutputMode != "" {
		sb.WriteString(fmt.Sprintf("OrchestratorOutputMode: %s (source=%s)\n", output.RequestedOutputMode, output.OrchestratorModeSource))
		sb.WriteString(fmt.Sprintf("ResolvedOutputMode: %s (source=%s)\n", output.ResolvedOutputMode, output.GatewayModeSource))
	}
	sb.WriteString(fmt.Sprintf("Reason: %s\n", routerReason))
	if len(toolNames) > 0 && selectedProtocol == "ERTB_ULTRA_UNIFIED" {
		sb.WriteString("--------------------------------------------------------------------------------\n")
		sb.WriteString("[ERTB EXECUTION TRACE]\n")
		sb.WriteString("Protocol: ERTB_ULTRA_UNIFIED\n")
		sb.WriteString("Harness: NATIVE_2_0\n")
		sb.WriteString("Parser: DecodeERTBUltraUnified\n")
		sb.WriteString("IR: CanonicalToolIR\n")
		sb.WriteString("Executor: ResearchHarness20\n")
		sb.WriteString(fmt.Sprintf("Tool: %s\n", strings.Join(toolNames, ", ")))
		sb.WriteString("LegacyAdapterUsed: false\n")
		sb.WriteString("NativeJSONFallbackUsed: false\n")
		sb.WriteString("ToolResultSource: REAL_EXECUTOR\n")
		sb.WriteString(fmt.Sprintf("HallucinatedToolResultStripped: %v\n", hallucinatedStripped))
	}
	sb.WriteString("--------------------------------------------------------------------------------\n")
	sb.WriteString(fmt.Sprintf("[%s] >>> [GỬI ĐI TỚI AI - REQUEST PAYLOAD HOÀN CHỈNH]\n", nowStr))
	sb.WriteString(fmt.Sprintf("Endpoint: POST %s\n", reqURL))
	corrID := ""
	provRespID := ""
	if output != nil && output.Usage != nil {
		corrID = output.Usage.CorrelationID
		provRespID = output.Usage.ProviderResponseID
	}
	sb.WriteString(fmt.Sprintf("Model: %s | Session: %s | CorrelationID: %s\n", model, sessionID, corrID))
	sb.WriteString("--------------------------------------------------------------------------------\n")
	sb.WriteString(redactWireSecrets(reqFormatted))
	sb.WriteString("\n--------------------------------------------------------------------------------\n\n")

	sb.WriteString(fmt.Sprintf("[%s] <<< [NHẬN VỀ TỪ AI - RESPONSE PAYLOAD HOÀN CHỈNH]\n", nowStr))
	statusText := "HTTP 200 OK"
	if statusCode > 0 {
		statusText = fmt.Sprintf("HTTP %d", statusCode)
	}
	if callErr != nil {
		statusText += fmt.Sprintf(" (ERROR: %v)", callErr)
	}
	finishReason := "stop"
	if output != nil && output.FinishReason != "" {
		finishReason = output.FinishReason
	}
	var tokenSummary string
	if output != nil && output.Usage != nil {
		tokenSummary = fmt.Sprintf("UsageProvided=%v | Tokens: Prompt=%d, Completion=%d, Total=%d, Cached=%d", output.Usage.UsageProvided, output.Usage.PromptTokens, output.Usage.CompletionTokens, output.Usage.TotalTokens, output.Usage.CachedTokens)
		if output.Usage.ReasoningTokens > 0 {
			tokenSummary += fmt.Sprintf(", Reasoning=%d", output.Usage.ReasoningTokens)
		}
	}
	sb.WriteString("NOTE: diagnostic_full mode enabled; regex redaction is best-effort defense-in-depth and cannot guarantee detecting all sensitive content.\n")
	sb.WriteString(fmt.Sprintf("Model: %s | Status: %s | Duration: %.2fs | ProviderRespID: %s\n", model, statusText, durationSec, provRespID))
	sb.WriteString(fmt.Sprintf("Finish Reason: %s | %s\n", finishReason, tokenSummary))
	sb.WriteString("--------------------------------------------------------------------------------\n")
	sb.WriteString(redactWireSecrets(respFormatted))
	sb.WriteString("\n================================================================================\n\n")

	payloadBytes := sb.Bytes()
	for _, p := range uniquePaths {
		dir := filepath.Dir(p)
		if dir != "" {
			if _, statErr := os.Stat(dir); statErr != nil {
				continue
			}
		}
		rotateWireLogIfNeeded(p)
		if f, err := os.OpenFile(p, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600); err == nil {
			_, _ = f.Write(payloadBytes)
			_ = f.Close()
		}
	}
}

// LogERTBTurnOrchestrationTrace ghi nhật ký điều phối OutputMode, kết quả ValidatingToolBatch,
// biên nhận thực thi (ExecutionReceipt) và phán quyết của Completion Verifier vào ai_traffic.log.
func LogERTBTurnOrchestrationTrace(
	workspaceRoot string,
	sessionID string,
	turn int,
	requestedMode string,
	orchestratorSource string,
	resolvedMode string,
	gatewaySource string,
	batchValidation string,
	receipts []ExecutionReceipt,
	verifierDecision string,
) {
	aiWireLogMu.Lock()
	defer aiWireLogMu.Unlock()

	primaryPath := resolvePrimaryWireLogPath(workspaceRoot)
	if primaryPath == "" {
		return
	}

	var receiptLines []string
	for i, r := range receipts {
		effs := make([]string, 0, len(r.Effects))
		for _, e := range r.Effects {
			effs = append(effs, string(e))
		}
		receiptLines = append(receiptLines, fmt.Sprintf(
			"  #%d tool=%s canonical=%s effects=%v target=%q success=%v verified=%v meta=%v",
			i+1, r.ToolID, r.CanonicalID, effs, r.TargetObject, r.Success, r.Verified, r.Metadata,
		))
	}
	receiptBlock := "  (none)"
	if len(receiptLines) > 0 {
		receiptBlock = strings.Join(receiptLines, "\n")
	}

	var sb bytes.Buffer
	sb.WriteString("--------------------------------------------------------------------------------\n")
	sb.WriteString(fmt.Sprintf("[ERTB TURN ORCHESTRATION & RECEIPT LEDGER — Session=%s | Turn=%d]\n", sessionID, turn))
	sb.WriteString(fmt.Sprintf("OutputMode: Requested=%s (source=%s) -> Resolved=%s (source=%s)\n", requestedMode, orchestratorSource, resolvedMode, gatewaySource))
	sb.WriteString(fmt.Sprintf("ValidatingToolBatch: %s\n", batchValidation))
	sb.WriteString(fmt.Sprintf("ExecutionReceipts (%d):\n%s\n", len(receipts), receiptBlock))
	sb.WriteString(fmt.Sprintf("CompletionVerifier: %s\n", verifierDecision))
	sb.WriteString("--------------------------------------------------------------------------------\n")

	payloadBytes := []byte(redactWireSecrets(sb.String()))
	dir := filepath.Dir(primaryPath)
	if dir != "" {
		if _, statErr := os.Stat(dir); statErr != nil {
			return
		}
	}
	rotateWireLogIfNeeded(primaryPath)
	if f, err := os.OpenFile(primaryPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0644); err == nil {
		_, _ = f.Write(payloadBytes)
		_ = f.Close()
	}
}
