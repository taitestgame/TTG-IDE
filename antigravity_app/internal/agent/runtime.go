// =============================================================================
// TỆP: internal/agent/runtime.go
// MỤC ĐÍCH: Bộ điều phối trung tâm (AgentRuntime) của TTG IDE — quản lý vòng lặp
//           ReAct, gọi Model AI, thực thi công cụ song song, kiểm thử tự động
//           (Self-Healing) và bảo vệ mã nguồn bằng Checkpoint.
// =============================================================================

package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"ttgide/hanesstool"
	"ttgide/internal/agent/commands"
	"ttgide/internal/agent/ertb"
	"ttgide/internal/agent/safety"
	asstDisclosure "ttgide/internal/assistant/disclosure"
	"ttgide/internal/capabilities"
	agenttools "ttgide/internal/capabilities/tools/agent"
	tfContext "ttgide/internal/context"
	"ttgide/internal/logger"
	"ttgide/internal/skills"
)

// =============================================================================
// CORE RUNTIME ORCHESTRATION & EXECUTION ENGINE
// =============================================================================

// -----------------------------------------------------------------------------
// Section: runtime.go
// -----------------------------------------------------------------------------

type readOnlyContextFilesKey struct{}

// WithReadOnlyContextFiles attaches caller/UI-provided read-context file paths to ctx
// without granting mutation authority (D07).
func WithReadOnlyContextFiles(ctx context.Context, files []string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if len(files) == 0 {
		return ctx
	}
	copied := make([]string, 0, len(files))
	for _, f := range files {
		if trimmed := strings.TrimSpace(f); trimmed != "" {
			copied = append(copied, trimmed)
		}
	}
	if len(copied) == 0 {
		return ctx
	}
	return context.WithValue(ctx, readOnlyContextFilesKey{}, copied)
}

func readOnlyContextFilesFromContext(ctx context.Context) []string {
	if ctx == nil {
		return nil
	}
	files, _ := ctx.Value(readOnlyContextFilesKey{}).([]string)
	return files
}

func (h *AgentRuntime) hasActiveCredentialPool(cfg AgentRuntimeConfig) bool {
	if h == nil {
		return false
	}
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
	if providerKey == "" {
		return false
	}
	pool := h.GetAccountPool(providerKey)
	return pool != nil && pool.HasCredentials()
}

// Tác dụng: Thực thi lời gọi Model AI dạng văn bản một lượt (one-shot), tự động kích hoạt xoay Model (Auto-Rotate) nếu cfg.FallbackModels hoặc CredentialPool được cấu hình.
// Gọi từ / Liên kết: runQuantumCouncil (app.go), các tác vụ tóm tắt / đánh giá nhanh trong AgentRuntime.
// [AgentRuntime.CompleteText] Tác dụng: Xử lý nghiệp vụ complete text | Gọi tới: h.callModelWithRecoveryRoute, h.callModelWithConfig.
func (h *AgentRuntime) CompleteText(ctx context.Context, sessionID string, cfg AgentRuntimeConfig, systemPrompt, userPrompt string) (string, error) {
	messages := make([]map[string]any, 0, 2)
	if systemPrompt != "" {
		messages = append(messages, map[string]any{"role": "system", "content": systemPrompt})
	}
	messages = append(messages, map[string]any{"role": "user", "content": userPrompt})
	var (
		output *ParsedModelOutput
		err    error
	)
	if len(cfg.FallbackModels) > 0 || h.hasActiveCredentialPool(cfg) {
		poolCfg := cfg
		if len(cfg.FallbackModels) == 0 {
			poolCfg.AutoRecoveryCycles = 0
		}
		output, _, err = h.callModelWithRecoveryRoute(ctx, sessionID, &ContextHistory{messages: messages}, nil, false, poolCfg)
	} else {
		output, err = h.callModelWithConfig(ctx, sessionID, cfg, messages, nil)
	}
	if err != nil {
		return "", err
	}
	if output == nil {
		return "", nil
	}
	return output.ContentText, nil
}

// [AgentRuntime.skillCapabilities] Tác dụng: Xử lý nghiệp vụ kỹ năng chuyên môn (Skill) capabilities | Gọi tới: skillCapabilitiesFor.
func (h *AgentRuntime) skillCapabilities() (tools, toolsets []string) {
	return skillCapabilitiesFor(h.capManager)
}

// [skillCapabilitiesFor] Tác dụng: Xử lý nghiệp vụ kỹ năng chuyên môn (Skill) capabilities for | Gọi tới: manager.GetDefinitions.
func skillCapabilitiesFor(manager *capabilities.Manager) (tools, toolsets []string) {
	if manager == nil {
		return nil, nil
	}
	seenTools, seenToolsets := map[string]bool{}, map[string]bool{}
	for _, definition := range manager.GetDefinitions() {
		if name := strings.TrimSpace(definition.Name); name != "" && !seenTools[name] {
			seenTools[name] = true
			tools = append(tools, name)
		}
		if category := strings.TrimSpace(definition.Category); category != "" && !seenToolsets[category] {
			seenToolsets[category] = true
			toolsets = append(toolsets, category)
		}
	}
	return tools, toolsets
}

// [sessionIDContextKey] Cấu trúc dữ liệu (struct) biểu diễn phiên hội thoại (Session) id ngữ cảnh hội thoại key (internal/agent/runtime.go).
type sessionIDContextKey struct{}

// SessionIDFromContext returns the active chat/task session ID attached by AgentRuntime.
func SessionIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	id, _ := ctx.Value(sessionIDContextKey{}).(string)
	return id
}

// [subagentSteerContextKey] Cấu trúc dữ liệu (struct) biểu diễn Agent nhánh (Subagent) steer ngữ cảnh hội thoại key (internal/agent/runtime.go).
type subagentSteerContextKey struct{}

// [planOnlyContextKey] Cấu trúc dữ liệu (struct) biểu diễn kế hoạch thực thi (Plan) only ngữ cảnh hội thoại key (internal/agent/runtime.go).
type planOnlyContextKey struct{}

// [skipBackgroundReviewContextKey] Cấu trúc dữ liệu (struct) biểu diễn skip background review ngữ cảnh hội thoại key (internal/agent/runtime.go).
type skipBackgroundReviewContextKey struct{}

// [cronRuntimeConfigContextKey] Cấu trúc dữ liệu (struct) biểu diễn lịch hẹn tự động (Cron) bộ thực thi AgentRuntime cấu hình hệ thống ngữ cảnh hội thoại key (internal/agent/runtime.go).
type cronRuntimeConfigContextKey struct{}
type actionRequiredContextKey struct{}

// WithActionRequired đánh dấu phiên chạy hiện tại bắt buộc phải có biên nhận thực thi công cụ (ExecutionReceipt)
// trước khi được phép kết thúc (chặn model hứa suông 'Tôi sẽ tìm giúp bạn...' mà không gọi công cụ).
func WithActionRequired(ctx context.Context, required bool) context.Context {
	return context.WithValue(ctx, actionRequiredContextKey{}, required)
}

func isActionRequiredInContext(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, _ := ctx.Value(actionRequiredContextKey{}).(bool)
	return v
}

// resolveTurnOutputMode quyết định chế độ OutputMode của lượt gọi Model dựa trên trạng thái điều phối (Orchestrator State)
// và CompletionContract + ExecutionReceipt (TUYỆT ĐỐI KHÔNG dùng strings.Contains trên câu người dùng):
//   - Nếu lượt không cấp công cụ nào (`len(activeTurnTools) == 0`): ép `OutputAssistantText` (Answer Phase).
//   - Nếu lượt là retry phục hồi lỗi giao thức (`protocolErrorRetries > 0`), bắt buộc nộp plan (`requirePlanTool`),
//     hoặc continuation sau khi model hứa suông mà thiếu biên nhận (`actionRequired && !hasEvidence && consecutiveNoToolTurns > 0`):
//     ép `OutputToolDirective` (Forced Tool Phase).
//   - Trong lượt ReAct chuẩn có công cụ (`len(activeTurnTools) > 0`): đặt `OutputModeAuto` để ERTBStreamingGateway
//     phân giải theo khung thông điệp Cột 0 (`OutputToolDirective` vs `OutputAssistantText`) và đối chiếu với Completion Verifier.
func resolveTurnOutputMode(activeTurnTools []map[string]any, protocolErrorRetries int, requirePlanTool bool, actionRequired bool, hasEvidence bool, consecutiveNoToolTurns int) (ertb.OutputMode, string) {
	if len(activeTurnTools) == 0 {
		return ertb.OutputAssistantText, "orchestrator_answer_phase_no_tools"
	}
	if protocolErrorRetries > 0 {
		if hasEvidence && !requirePlanTool {
			return ertb.OutputModeAuto, "orchestrator_protocol_recovery_auto_with_verified_receipts"
		}
		return ertb.OutputToolDirective, "orchestrator_protocol_recovery_tool_phase"
	}
	if requirePlanTool {
		return ertb.OutputToolDirective, "orchestrator_planning_requires_submit_plan"
	}
	if actionRequired && !hasEvidence && consecutiveNoToolTurns > 0 {
		return ertb.OutputToolDirective, "orchestrator_contract_requires_tool_receipt"
	}
	if hasEvidence {
		return ertb.OutputModeAuto, "orchestrator_react_turn_with_verified_receipts"
	}
	return ertb.OutputModeAuto, "orchestrator_react_turn_initial"
}

// shouldRequireNativeToolChoice decides whether the OpenAI-compatible Native
// request should force tool_choice="required" instead of "auto".
// Never force tool_choice="required" when the runtime has just instructed the
// model that it may return a concise final prose answer (after a duplicate tool
// call nudge or when VerifyEvidenceAgainstContract reports evidence is ready).
func shouldRequireNativeToolChoice(transport string, reqOutputMode ertb.OutputMode, requirePlanTool, actionRequired, hasTurnEvidence, evidenceReady, allowProseAfterDuplicate bool) bool {
	if requirePlanTool {
		return true
	}
	if !strings.EqualFold(strings.TrimSpace(transport), "native") {
		return false
	}
	if allowProseAfterDuplicate || evidenceReady {
		return false
	}
	return reqOutputMode == ertb.OutputToolDirective || (actionRequired && !hasTurnEvidence)
}

// validateToolBatchBeforeExecution thực hiện bước ValidatingToolBatch (Registry + Schema Validator + ActionScope Authorization)
// trước khi chạy bất kỳ công cụ nào trong lượt:
//   - Nếu bất kỳ công cụ nào trong batch không tồn tại trong Capability Registry (`UNKNOWN_TOOL`),
//     chưa được mở khóa (`DEFERRED_TOOL_UNDISCLOSED`), thiếu tham số bắt buộc hoặc sai kiểu dữ liệu theo Schema (`INVALID_TOOL_ARGUMENTS`),
//     hoặc nằm ngoài phạm vi ActionScope đã được người dùng/Orchestrator cấp quyền (`ACTION_OUT_OF_SCOPE` / `TARGET_OUT_OF_SCOPE`),
//     toàn bộ batch của lượt bị từ chối nguyên tử (`turn_batch_executed=false`) và chuyển vào nhánh phục hồi có giới hạn.
func (h *AgentRuntime) validateToolBatchBeforeExecution(sessionID string, scope ActionScope, calls []ToolCall) *ertb.ERTBProtocolError {
	return h.validateToolBatchWithManager(sessionID, scope, calls, h.capManager, "")
}

func formatBatchValidationError(transportERTB bool, code, toolName, reason string) *ertb.ERTBProtocolError {
	if transportERTB {
		pe := ertb.FormatERTBProtocolError(code, toolName, reason)
		return &pe
	}
	return &ertb.ERTBProtocolError{
		Code:             code,
		InvalidPrefix:    toolName,
		Detail:           reason,
		FormattedMessage: fmt.Sprintf("[TOOL_VALIDATION_ERROR] code=%s tool=%s: %s", code, toolName, reason),
	}
}

func (h *AgentRuntime) validateToolBatchWithManager(sessionID string, scope ActionScope, calls []ToolCall, manager *capabilities.Manager, operationID string) *ertb.ERTBProtocolError {
	if manager == nil || len(calls) == 0 {
		return nil
	}
	if len(calls) != 1 {
		operationID = ""
	}
	transportERTB := usesERTBTextTransport(h.GetConfig())
	for callIndex, tc := range calls {
		located := func(e *ertb.ERTBProtocolError) *ertb.ERTBProtocolError {
			e.CallIndex = &callIndex
			if len(tc.ID) <= 256 {
				e.CallID = tc.ID
			} // correlation only; never mint or truncate identity
			return e
		}
		rawName := strings.TrimSpace(tc.Name)
		canonicalName := manager.CanonicalToolName(rawName)
		switch canonicalName {
		case "attempt_completion", "finish_task", "complete_task", "task_completed", "submit_plan", "update_plan":
			continue
		}
		def, exists := manager.GetDefinition(canonicalName)
		if !exists {
			return located(formatBatchValidationError(transportERTB, "UNKNOWN_TOOL", rawName, fmt.Sprintf("tool %q is not registered in Capability Registry", rawName)))
		}
		if !manager.ToolEnabled(canonicalName) || !manager.ToolEnabled(rawName) {
			return located(formatBatchValidationError(transportERTB, "TOOL_DISABLED_BY_USER", canonicalName, fmt.Sprintf("tool %q is disabled by user preferences and cannot be invoked", canonicalName)))
		}
		normArgs := manager.NormalizeArguments(tc.Arguments)
		dispatchArgs := h.applySessionWorkingDir(sessionID, canonicalName, normArgs)
		effectiveTC := tc
		effectiveTC.Arguments = dispatchArgs
		effects := capabilities.ResolveToolCallEffects(manager, canonicalName, dispatchArgs)
		if authCode, authErr := authorizeCallWithOperation(scope, canonicalName, effects, effectiveTC, operationID); authErr != nil {
			// M4 D06 closure: APPROVAL_REQUIRED defers cleanly to PreparedOperation -> RequestToolApproval
			// (matching prepared_operation.go:176 and execution_safety.go:286) instead of atomically wiping
			// ToolCalls before the approval UI can run. In plan mode or revoked scope it remains blocked.
			if !(authCode == "APPROVAL_REQUIRED" && !strings.EqualFold(strings.TrimSpace(h.GetPermissionMode()), "plan")) {
				return located(formatBatchValidationError(transportERTB, authCode, canonicalName, authErr.Error()))
			}
		}
		if h.IsToolDeferred(canonicalName) && !h.hasDescribedTool(sessionID, canonicalName) {
			return located(formatBatchValidationError(transportERTB, "DEFERRED_TOOL_UNDISCLOSED", canonicalName, fmt.Sprintf("deferred tool %q must be disclosed via tool_search and tool_describe before calling", canonicalName)))
		}
		if pe := validateToolCallSchema(def, canonicalName, tc.Name, tc.Arguments, normArgs); pe != nil {
			if !transportERTB {
				native := formatBatchValidationError(false, pe.Code, pe.InvalidPrefix, pe.Detail)
				native.ArgumentPath, native.ExpectedType, native.ActualType = pe.ArgumentPath, pe.ExpectedType, pe.ActualType
				return located(native)
			}
			return located(pe)
		}
	}
	return nil
}

func validateToolCallSchema(def capabilities.ToolDefinition, canonicalName, rawName string, rawArgs, normArgs map[string]any) *ertb.ERTBProtocolError {
	if len(def.Parameters) == 0 {
		return nil
	}
	props := make(map[string]map[string]any)
	var required []string

	if _, hasType := def.Parameters["type"]; !hasType {
		pe := ertb.FormatERTBProtocolError("INVALID_TOOL_SCHEMA", rawName, fmt.Sprintf("tool %q lacks an explicit JSON Schema", canonicalName))
		return &pe
	}
	if pMap, ok := def.Parameters["properties"].(map[string]any); ok {
		for k, v := range pMap {
			if sub, isM := v.(map[string]any); isM {
				props[k] = sub
			}
		}
	}
	if reqList, ok := def.Parameters["required"].([]string); ok {
		required = append(required, reqList...)
	} else if reqAny, ok := def.Parameters["required"].([]any); ok {
		for _, item := range reqAny {
			if s, isS := item.(string); isS && strings.TrimSpace(s) != "" {
				required = append(required, s)
			}
		}
	}

	// 1. Kiểm tra mọi tham số bắt buộc (required)
	for _, reqKey := range required {
		val, ok := lookupArgCaseInsensitive(normArgs, reqKey)
		if !ok || val == nil {
			pe := ertb.FormatERTBProtocolError("INVALID_TOOL_ARGUMENTS", rawName, fmt.Sprintf("tool %q is missing required parameter %q", canonicalName, reqKey))
			annotateArgumentFailure(&pe, reqKey, "required declared value", "missing_or_null")
			return &pe
		}
		if s, isStr := val.(string); isStr && strings.TrimSpace(s) == "" {
			pe := ertb.FormatERTBProtocolError("INVALID_TOOL_ARGUMENTS", rawName, fmt.Sprintf("tool %q has empty required parameter %q", canonicalName, reqKey))
			annotateArgumentFailure(&pe, reqKey, "nonempty string", "empty_string")
			return &pe
		}
	}

	// 2. Kiểm tra kiểu dữ liệu và tên tham số hợp lệ theo Schema
	if len(props) > 0 {
		for argKey, argVal := range rawArgs {
			if argKey == "toolSummary" || argKey == "toolAction" || argKey == "ertb_raw_wire" {
				continue
			}
			propSchema, foundProp := lookupPropSchemaCaseInsensitive(props, argKey)
			if !foundProp {
				// Kiểm tra xem argKey có phải là alias chuẩn đã được NormalizeArguments ánh xạ sang một khóa hợp lệ trong props không
				mappedValid := false
				for pk := range props {
					if nv, ok := normArgs[pk]; ok && reflect.DeepEqual(nv, argVal) {
						propSchema = props[pk]
						foundProp = true
						mappedValid = true
						break
					}
				}
				if !mappedValid {
					pe := ertb.FormatERTBProtocolError("INVALID_TOOL_ARGUMENTS", rawName, fmt.Sprintf("tool %q does not accept unknown parameter %q", canonicalName, argKey))
					pe.ArgumentPath, pe.ExpectedType, pe.ActualType = "/arguments", "declared properties", "additional_property"
					return &pe
				}
			}
			if foundProp && propSchema != nil {
				if msg := validateSchemaValue(propSchema, argVal, argKey, 0, def.Parameters); msg != "" {
					pe := ertb.FormatERTBProtocolError("INVALID_TOOL_ARGUMENTS", rawName, fmt.Sprintf("tool %q: %s", canonicalName, msg))
					expected, _ := propSchema["type"].(string)
					if expected == "" {
						expected = "declared schema"
					}
					annotateArgumentFailure(&pe, argKey, expected, jsonArgumentKind(argVal))
					return &pe
				}
			}
		}
	}
	// 3. Conditional tool argument invariants
	switch canonicalName {
	case "git_action":
		if act, ok := lookupArgCaseInsensitive(normArgs, "action"); ok && strings.EqualFold(fmt.Sprint(act), "commit") {
			if msg, okM := lookupArgCaseInsensitive(normArgs, "message"); !okM || strings.TrimSpace(fmt.Sprint(msg)) == "" {
				pe := ertb.FormatERTBProtocolError("INVALID_TOOL_ARGUMENTS", rawName, `tool "git_action" requires non-empty "message" when action="commit"`)
				return &pe
			}
		}
	case "schedule":
		if act, ok := lookupArgCaseInsensitive(normArgs, "Action"); ok {
			a := strings.ToLower(strings.TrimSpace(fmt.Sprint(act)))
			if a == "delete" || a == "pause" || a == "resume" || a == "edit" || a == "run_now" {
				if sid, okS := lookupArgCaseInsensitive(normArgs, "ScheduleID"); !okS || strings.TrimSpace(fmt.Sprint(sid)) == "" {
					if sid2, okS2 := lookupArgCaseInsensitive(normArgs, "schedule_id"); !okS2 || strings.TrimSpace(fmt.Sprint(sid2)) == "" {
						pe := ertb.FormatERTBProtocolError("INVALID_TOOL_ARGUMENTS", rawName, fmt.Sprintf(`tool "schedule" requires "ScheduleID" when Action=%q`, a))
						return &pe
					}
				}
			}
		}
		if dt, ok := lookupArgCaseInsensitive(normArgs, "DeliveryTarget"); ok && strings.EqualFold(strings.TrimSpace(fmt.Sprint(dt)), "file") {
			if dp, okP := lookupArgCaseInsensitive(normArgs, "DeliveryPath"); !okP || strings.TrimSpace(fmt.Sprint(dp)) == "" {
				pe := ertb.FormatERTBProtocolError("INVALID_TOOL_ARGUMENTS", rawName, `tool "schedule" requires "DeliveryPath" when DeliveryTarget="file"`)
				return &pe
			}
		}
	}
	return nil
}

func lookupArgCaseInsensitive(args map[string]any, target string) (any, bool) {
	if v, ok := args[target]; ok {
		return v, true
	}
	for k, v := range args {
		if strings.EqualFold(k, target) {
			return v, true
		}
	}
	return nil, false
}

func lookupPropSchemaCaseInsensitive(props map[string]map[string]any, target string) (map[string]any, bool) {
	if p, ok := props[target]; ok {
		return p, true
	}
	for k, p := range props {
		if strings.EqualFold(k, target) {
			return p, true
		}
	}
	return nil, false
}

func matchesJSONSchemaType(expectedType string, val any) bool {
	if val == nil {
		return false
	}
	switch expectedType {
	case "string":
		_, ok := val.(string)
		return ok
	case "integer":
		switch v := val.(type) {
		case int, int32, int64:
			return true
		case float64:
			return v == float64(int64(v))
		case string:
			_, err := strconv.Atoi(strings.TrimSpace(v))
			return err == nil
		default:
			return false
		}
	case "number":
		switch v := val.(type) {
		case int, int32, int64, float32, float64:
			return true
		case string:
			_, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
			return err == nil
		default:
			return false
		}
	case "boolean":
		switch v := val.(type) {
		case bool:
			return true
		case string:
			lv := strings.ToLower(strings.TrimSpace(v))
			return lv == "true" || lv == "false"
		default:
			return false
		}
	case "array":
		rv := reflect.ValueOf(val)
		return rv.Kind() == reflect.Slice || rv.Kind() == reflect.Array
	case "object":
		_, ok := val.(map[string]any)
		return ok
	default:
		return true
	}
}

// AgentRuntime is the Go-native agent runtime used by the desktop host. It owns
// session lifecycle and composes context, model, tool, permission and checkpoint services.
// [AgentRuntime] Cấu trúc dữ liệu (struct) biểu diễn Agent tự hành bộ thực thi AgentRuntime (internal/agent/runtime.go).
type AgentRuntime struct {
	contextEngine *tfContext.Engine
	capManager    *capabilities.Manager

	executor                   *toolExecutor
	verifier                   *Verifier
	checkpoints                CheckpointProvider
	safety                     *SafetyGate
	eventCallback              func(event AgentEvent)
	config                     AgentRuntimeConfig
	configMu                   sync.RWMutex
	resumableMu                sync.RWMutex
	resumableMgr               *ResumableManager
	resumableBudgetMaxTokens   int
	resumableBudgetMaxRequests int
	resumableBudgetMaxCostUSD  float64
	afterTurnCheckpointHook    func(turn int, taskID string)
	visionModelResolver        func() *MultiAIConfig
	askChan                    chan string
	askMu                      sync.Mutex
	sessions                   sessionService
	permissionMode             string // "full", "ask", "plan"
	permMu                     sync.RWMutex
	hooksMu                    sync.RWMutex
	hooks                      RuntimeHooks
	modelProviders             []modelProvider
	reviewMu                   sync.RWMutex
	reviewHandler              SessionReviewHandler
	reviewRunning              bool
	reviewStopped              bool
	reviewCancel               context.CancelFunc
	reviewDone                 chan struct{}
	lastSealedProvenance       *TaskOutcomeProvenance
	searchMu                   sync.RWMutex
	sessionSearch              func(context.Context, string, int) (string, error)
	sessionHistorySearch       func(context.Context, agenttools.SessionSearchArgs) (string, error)
	goKernelsMu                sync.Mutex
	goKernels                  map[string]goCodeKernelEntry
	workspaceGeneration        uint64
	subagentJobsMu             sync.Mutex
	subagentJobs               map[string]*subagentJob
	toolScopeMu                sync.RWMutex
	describedTools             map[string]map[string]bool
	recoveryWait               func(context.Context, time.Duration) error
	cooldownMu                 sync.Mutex
	cooldownPersistMu          sync.Mutex
	modelCooldowns             map[string]time.Time
	cooldownSave               func(map[string]time.Time)
	subagentWorkspaceFactory   SubagentWorkspaceFactory
	accountPoolsMu             sync.RWMutex
	accountPools               map[string]*CredentialPool
	usageAccumulatorMu         sync.RWMutex
	usageAccumulator           *UsageAccumulator
	scratchOnlySessions        sync.Map
	taskAuthMu                 sync.RWMutex
	taskAuthHandler            TaskAuthorizationHandler
	mcpHealthMu                sync.RWMutex
	mcpHealthResolver          func() []MCPServerRuntimeState
	diagMu                     sync.RWMutex
	sessionDiagnostics         SessionDiagnosticsProvider
}

// SetTaskAuthorizationHandler wires an optional host callback invoked at most once per
// task when a valid Turn 1 <turn_contract> requests capabilities inside HostCeiling that
// are not yet authorized by TrustedTaskScope.
func (h *AgentRuntime) SetTaskAuthorizationHandler(handler TaskAuthorizationHandler) {
	if h == nil {
		return
	}
	h.taskAuthMu.Lock()
	h.taskAuthHandler = handler
	h.taskAuthMu.Unlock()
}

func (h *AgentRuntime) taskAuthorizationHandlerSnapshot() TaskAuthorizationHandler {
	if h == nil {
		return nil
	}
	h.taskAuthMu.RLock()
	defer h.taskAuthMu.RUnlock()
	return h.taskAuthHandler
}

// SetMCPHealthResolver wires an in-memory MCP connection state inspector (zero network probes)
// used by Capability Truth reporting and Section 7 of the Unified System Prompt.
func (h *AgentRuntime) SetMCPHealthResolver(resolver func() []MCPServerRuntimeState) {
	if h == nil {
		return
	}
	h.mcpHealthMu.Lock()
	h.mcpHealthResolver = resolver
	h.mcpHealthMu.Unlock()
}

func (h *AgentRuntime) mcpHealthSnapshot() []MCPServerRuntimeState {
	if h == nil {
		return nil
	}
	h.mcpHealthMu.RLock()
	resolver := h.mcpHealthResolver
	h.mcpHealthMu.RUnlock()
	if resolver == nil {
		return nil
	}
	return resolver()
}

func (h *AgentRuntime) setSessionScratchOnlyWrites(sessionID string, enabled bool) {
	if h == nil || strings.TrimSpace(sessionID) == "" {
		return
	}
	if enabled {
		h.scratchOnlySessions.Store(sessionID, true)
	} else {
		h.scratchOnlySessions.Delete(sessionID)
	}
}

func (h *AgentRuntime) isSessionScratchOnlyWrites(sessionID string) bool {
	if h == nil || strings.TrimSpace(sessionID) == "" {
		return false
	}
	v, ok := h.scratchOnlySessions.Load(sessionID)
	return ok && v == true
}

// SubagentWorkspaceFactory creates project-scoped context, tools and checkpoints for an isolated child.
type SubagentWorkspaceFactory func(workspace string) (*tfContext.Engine, *capabilities.Manager, CheckpointProvider, func(), error)

// [AgentRuntime.SetSubagentWorkspaceFactory] Tác dụng: Thiết lập cấu hình / giá trị cho Agent nhánh (Subagent) không gian làm việc (Workspace) factory | Tệp: internal/agent/runtime.go.
func (h *AgentRuntime) SetSubagentWorkspaceFactory(factory SubagentWorkspaceFactory) {
	h.configMu.Lock()
	h.subagentWorkspaceFactory = factory
	h.configMu.Unlock()
}

// [AgentRuntime.subagentWorkspaceFactorySnapshot] Tác dụng: Xử lý nghiệp vụ Agent nhánh (Subagent) không gian làm việc (Workspace) factory snapshot | Tệp: internal/agent/runtime.go.
func (h *AgentRuntime) subagentWorkspaceFactorySnapshot() SubagentWorkspaceFactory {
	h.configMu.RLock()
	defer h.configMu.RUnlock()
	return h.subagentWorkspaceFactory
}

// [AgentRuntime.SetSessionSearchHandler] Tác dụng: Thiết lập cấu hình / giá trị cho phiên hội thoại (Session) search handler | Tệp: internal/agent/runtime.go.
func (h *AgentRuntime) SetSessionSearchHandler(handler func(context.Context, string, int) (string, error)) {
	h.searchMu.Lock()
	h.sessionSearch = handler
	h.searchMu.Unlock()
}

// [AgentRuntime.SearchSessions] Tác dụng: Tìm kiếm và truy vấn danh sách phiên hội thoại | Gọi tới: handler.
func (h *AgentRuntime) SearchSessions(ctx context.Context, query string, limit int) (string, error) {
	h.searchMu.RLock()
	handler := h.sessionSearch
	h.searchMu.RUnlock()
	if handler == nil {
		return "", fmt.Errorf("session search is unavailable")
	}
	return handler(ctx, query, limit)
}

// [AgentRuntime.SetSessionHistorySearchHandler] Tác dụng: Thiết lập cấu hình / giá trị cho phiên hội thoại (Session) lịch sử ngữ cảnh search handler | Tệp: internal/agent/runtime.go.
func (h *AgentRuntime) SetSessionHistorySearchHandler(handler func(context.Context, agenttools.SessionSearchArgs) (string, error)) {
	h.searchMu.Lock()
	h.sessionHistorySearch = handler
	h.searchMu.Unlock()
}

// [AgentRuntime.SearchSessionHistory] Tác dụng: Tìm kiếm và truy vấn phiên hội thoại (Session) lịch sử ngữ cảnh | Gọi tới: ctx.Value, advanced, legacy.
func (h *AgentRuntime) SearchSessionHistory(ctx context.Context, args agenttools.SessionSearchArgs) (string, error) {
	if args.CurrentSessionID == "" {
		args.CurrentSessionID, _ = ctx.Value(sessionIDContextKey{}).(string)
	}
	h.searchMu.RLock()
	advanced, legacy := h.sessionHistorySearch, h.sessionSearch
	h.searchMu.RUnlock()
	if advanced != nil {
		return advanced(ctx, args)
	}
	if args.Query != "" && legacy != nil {
		return legacy(ctx, args.Query, args.Limit)
	}
	return "", fmt.Errorf("session browsing is unavailable")
}

// [NewAgentRuntime] Tác dụng: Khởi tạo đối tượng mới cho Agent tự hành bộ thực thi AgentRuntime | Gọi tới: DefaultAgentRuntimeConfig, NewPlanner, newToolExecutor, NewVerifier, NewSafetyGate, cloneRuntimeConfig, newSessionService, defaultModelProviders, h.registerSystemTools.
func NewAgentRuntime(
	ce *tfContext.Engine,
	cm *capabilities.Manager,
	cp CheckpointProvider,
	eventCb func(event AgentEvent),
) *AgentRuntime {
	cfg := DefaultAgentRuntimeConfig()
	h := &AgentRuntime{
		contextEngine: ce,
		capManager:    cm,

		executor:       newToolExecutor(cm),
		verifier:       NewVerifier(),
		checkpoints:    cp,
		safety:         NewSafetyGate(cfg.SafetyMode),
		eventCallback:  eventCb,
		config:         cloneRuntimeConfig(cfg),
		askChan:        make(chan string, 1),
		sessions:       newSessionService(),
		permissionMode: "ask",
		modelProviders: defaultModelProviders(),
		describedTools: make(map[string]map[string]bool),
		accountPools:   make(map[string]*CredentialPool),
	}
	h.registerSystemTools()
	return h
}

// [NewAgentRuntimeWithConfig] Tác dụng: Khởi tạo đối tượng mới cho Agent tự hành bộ thực thi AgentRuntime with cấu hình hệ thống | Gọi tới: NewPlanner, newToolExecutor, NewVerifier, NewSafetyGate, cloneRuntimeConfig, newSessionService, defaultModelProviders, h.registerSystemTools.
func NewAgentRuntimeWithConfig(
	ce *tfContext.Engine,
	cm *capabilities.Manager,
	cp CheckpointProvider,
	cfg AgentRuntimeConfig,
	eventCb func(event AgentEvent),
) *AgentRuntime {
	h := &AgentRuntime{
		contextEngine: ce,
		capManager:    cm,

		executor:       newToolExecutor(cm),
		verifier:       NewVerifier(),
		checkpoints:    cp,
		safety:         NewSafetyGate(cfg.SafetyMode),
		eventCallback:  eventCb,
		config:         cloneRuntimeConfig(cfg),
		askChan:        make(chan string, 1),
		sessions:       newSessionService(),
		permissionMode: "ask",
		modelProviders: defaultModelProviders(),
		describedTools: make(map[string]map[string]bool),
		accountPools:   make(map[string]*CredentialPool),
	}
	h.registerSystemTools()
	return h
}

// SetAccountPool registers a CredentialPool for a provider
// [AgentRuntime.SetAccountPool] Tác dụng: Thiết lập cấu hình / giá trị cho account nhóm tài khoản xoay vòng (Pool) | Tệp: internal/agent/runtime.go.
func (h *AgentRuntime) SetAccountPool(provider string, pool *CredentialPool) {
	if h == nil {
		return
	}
	h.accountPoolsMu.Lock()
	defer h.accountPoolsMu.Unlock()
	if h.accountPools == nil {
		h.accountPools = make(map[string]*CredentialPool)
	}
	h.accountPools[strings.ToLower(strings.TrimSpace(provider))] = pool
}

// GetAccountPool retrieves the pool for a provider
// [AgentRuntime.GetAccountPool] Tác dụng: Lấy thông tin / trạng thái của account nhóm tài khoản xoay vòng (Pool) | Tệp: internal/agent/runtime.go.
func (h *AgentRuntime) GetAccountPool(provider string) *CredentialPool {
	if h == nil {
		return nil
	}
	h.accountPoolsMu.RLock()
	defer h.accountPoolsMu.RUnlock()
	if h.accountPools == nil {
		return nil
	}
	return h.accountPools[strings.ToLower(strings.TrimSpace(provider))]
}

// SetUsageAccumulator registers the usage and billing accumulator
// [AgentRuntime.SetUsageAccumulator] Tác dụng: Thiết lập cấu hình / giá trị cho thống kê mức sử dụng accumulator | Tệp: internal/agent/runtime.go.
func (h *AgentRuntime) SetUsageAccumulator(acc *UsageAccumulator) {
	if h == nil {
		return
	}
	h.usageAccumulatorMu.Lock()
	defer h.usageAccumulatorMu.Unlock()
	h.usageAccumulator = acc
}

// GetUsageAccumulator returns the active usage accumulator
// [AgentRuntime.GetUsageAccumulator] Tác dụng: Lấy thông tin / trạng thái của thống kê mức sử dụng accumulator | Tệp: internal/agent/runtime.go.
func (h *AgentRuntime) GetUsageAccumulator() *UsageAccumulator {
	if h == nil {
		return nil
	}
	h.usageAccumulatorMu.RLock()
	defer h.usageAccumulatorMu.RUnlock()
	return h.usageAccumulator
}

// [AgentRuntime.resetDescribedTools] Tác dụng: Đặt lại trạng thái described danh sách công cụ (Tools) | Tệp: internal/agent/runtime.go.
func (h *AgentRuntime) resetDescribedTools(sessionID string) {
	h.toolScopeMu.Lock()
	if h.describedTools == nil {
		h.describedTools = make(map[string]map[string]bool)
	}
	delete(h.describedTools, sessionID)
	h.toolScopeMu.Unlock()
}

// [AgentRuntime.hasDescribedTool] Tác dụng: Kiểm tra sự tồn tại của described công cụ (Tool Call) | Tệp: internal/agent/runtime.go.
func (h *AgentRuntime) hasDescribedTool(sessionID, name string) bool {
	if h == nil {
		return false
	}
	if h.capManager != nil && !h.capManager.ToolEnabled(name) {
		return false
	}
	h.toolScopeMu.RLock()
	defer h.toolScopeMu.RUnlock()
	return h.describedTools[sessionID][name]
}

// [AgentRuntime.discloseToolForSession] Tác dụng: Xử lý nghiệp vụ disclose công cụ (Tool Call) for phiên hội thoại (Session) | Tệp: internal/agent/runtime.go.
func (h *AgentRuntime) discloseToolForSession(sessionID, name string) {
	if sessionID == "" || name == "" {
		return
	}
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

// [AgentRuntime.activeMCPPromptSummary] Returns an English summary of connected MCP servers when called standalone.
func (h *AgentRuntime) activeMCPPromptSummary() string {
	if h == nil || h.capManager == nil {
		return ""
	}
	byServer := make(map[string][]string)
	var servers []string
	for _, def := range h.capManager.GetDefinitions() {
		if !strings.HasPrefix(def.Name, "mcp__") {
			continue
		}
		rest := strings.TrimPrefix(def.Name, "mcp__")
		parts := strings.SplitN(rest, "__", 2)
		if len(parts) != 2 || parts[0] == "" {
			continue
		}
		srv := parts[0]
		if _, seen := byServer[srv]; !seen {
			servers = append(servers, srv)
		}
		byServer[srv] = append(byServer[srv], def.Name)
	}
	if len(servers) == 0 {
		return ""
	}
	sort.Strings(servers)
	var lines []string
	lines = append(lines, "\n\n## Connected MCP Servers")
	for _, srv := range servers {
		tools := byServer[srv]
		sort.Strings(tools)
		preview := tools
		if len(preview) > 10 {
			preview = preview[:10]
		}
		lines = append(lines, fmt.Sprintf("- **%s** (%d tools ready, e.g. `%s`)", srv, len(tools), strings.Join(preview, "`, `")))
	}
	return strings.Join(lines, "\n")
}

// SetConfig updates the active model and provider configuration.
// [AgentRuntime.SetConfig] Tác dụng: Thiết lập cấu hình / giá trị cho cấu hình hệ thống | Gọi tới: cloneRuntimeConfig.
func (h *AgentRuntime) SetConfig(cfg AgentRuntimeConfig) {
	h.configMu.Lock()
	defer h.configMu.Unlock()
	h.config = cloneRuntimeConfig(cfg)
}

// GetConfig returns the active runtime configuration.
// [AgentRuntime.GetConfig] Tác dụng: Lấy thông tin / trạng thái của cấu hình hệ thống | Gọi tới: cloneRuntimeConfig.
func (h *AgentRuntime) GetConfig() AgentRuntimeConfig {
	h.configMu.RLock()
	defer h.configMu.RUnlock()
	return cloneRuntimeConfig(h.config)
}

// [cloneRuntimeConfig] Tác dụng: Sao chép độc lập đối tượng bộ thực thi AgentRuntime cấu hình hệ thống | Tệp: internal/agent/runtime.go.
func cloneRuntimeConfig(config AgentRuntimeConfig) AgentRuntimeConfig {
	config.AllowedRedirectHosts = append([]string(nil), config.AllowedRedirectHosts...)
	config.ToolSearchDefer = append([]string(nil), config.ToolSearchDefer...)
	config.FallbackModels = append([]MultiAIConfig(nil), config.FallbackModels...)
	for i := range config.FallbackModels {
		config.FallbackModels[i].AllowedRedirectHosts = append([]string(nil), config.FallbackModels[i].AllowedRedirectHosts...)
		if config.FallbackModels[i].SupportsVision != nil {
			value := *config.FallbackModels[i].SupportsVision
			config.FallbackModels[i].SupportsVision = &value
		}
	}
	if config.SupportsVision != nil {
		value := *config.SupportsVision
		config.SupportsVision = &value
	}
	if config.SubagentModel != nil {
		model := *config.SubagentModel
		model.AllowedRedirectHosts = append([]string(nil), model.AllowedRedirectHosts...)
		if model.SupportsVision != nil {
			value := *model.SupportsVision
			model.SupportsVision = &value
		}
		config.SubagentModel = &model
	}
	if config.VisionModel != nil {
		model := *config.VisionModel
		model.AllowedRedirectHosts = append([]string(nil), model.AllowedRedirectHosts...)
		if model.SupportsVision != nil {
			value := *model.SupportsVision
			model.SupportsVision = &value
		}
		config.VisionModel = &model
	}
	if config.AssistantPersonality != nil {
		p := config.AssistantPersonality.Normalize()
		config.AssistantPersonality = &p
	}
	if config.ToolSearchDefer != nil && len(config.ToolSearchDefer) == 0 {
		config.ToolSearchDefer = []string{}
	}
	return config
}

// [AgentRuntime.modelCredentialCooling] Tác dụng: Xử lý nghiệp vụ Model AI thông tin xác thực API Key cooling | Gọi tới: Before, h.persistModelCredentialCooldowns.
func (h *AgentRuntime) modelCredentialCooling(id string) bool {
	if id == "" {
		return false
	}
	h.cooldownMu.Lock()
	until, exists := h.modelCooldowns[id]
	if !exists {
		h.cooldownMu.Unlock()
		return false
	}
	if !time.Now().Before(until) {
		delete(h.modelCooldowns, id)
		h.cooldownMu.Unlock()
		h.persistModelCredentialCooldowns()
		return false
	}
	h.cooldownMu.Unlock()
	return true
}

// [AgentRuntime.coolModelCredential] Tác dụng: Xử lý nghiệp vụ cool Model AI thông tin xác thực API Key | Gọi tới: h.persistModelCredentialCooldowns.
func (h *AgentRuntime) coolModelCredential(id string, duration time.Duration) {
	if id == "" || duration <= 0 {
		return
	}
	h.cooldownMu.Lock()
	if h.modelCooldowns == nil {
		h.modelCooldowns = make(map[string]time.Time)
	}
	h.modelCooldowns[id] = time.Now().Add(duration)
	h.cooldownMu.Unlock()
	h.persistModelCredentialCooldowns()
}

// ResetModelCredentialCooldown clears a model's in-memory failover cooldown after its saved route changes.
// [AgentRuntime.ResetModelCredentialCooldown] Tác dụng: Đặt lại trạng thái Model AI thông tin xác thực API Key thời gian nghỉ hạn mức (Cooldown) | Gọi tới: h.persistModelCredentialCooldowns.
func (h *AgentRuntime) ResetModelCredentialCooldown(id string) {
	h.cooldownMu.Lock()
	delete(h.modelCooldowns, id)
	h.cooldownMu.Unlock()
	h.persistModelCredentialCooldowns()
}

// SetModelCredentialCooldownStore restores persisted cooldowns and saves later changes.
// [AgentRuntime.SetModelCredentialCooldownStore] Tác dụng: Thiết lập cấu hình / giá trị cho Model AI thông tin xác thực API Key thời gian nghỉ hạn mức (Cooldown) store | Gọi tới: load, now.Before, h.persistModelCredentialCooldowns.
func (h *AgentRuntime) SetModelCredentialCooldownStore(load func() map[string]time.Time, save func(map[string]time.Time)) {
	var restored map[string]time.Time
	if load != nil {
		restored = load()
	}
	now := time.Now()
	for id, until := range restored {
		if id == "" || !now.Before(until) {
			delete(restored, id)
		}
	}
	h.cooldownMu.Lock()
	h.cooldownSave = save
	h.modelCooldowns = restored
	h.cooldownMu.Unlock()
	if load != nil && len(restored) == 0 {
		h.persistModelCredentialCooldowns()
	}
}

// [AgentRuntime.persistModelCredentialCooldowns] Tác dụng: Xử lý nghiệp vụ persist Model AI thông tin xác thực API Key cooldowns | Gọi tới: now.Before, save.
func (h *AgentRuntime) persistModelCredentialCooldowns() {
	h.cooldownPersistMu.Lock()
	defer h.cooldownPersistMu.Unlock()
	h.cooldownMu.Lock()
	save := h.cooldownSave
	active := make(map[string]time.Time, len(h.modelCooldowns))
	now := time.Now()
	for id, until := range h.modelCooldowns {
		if id != "" && now.Before(until) {
			active[id] = until
		} else {
			delete(h.modelCooldowns, id)
		}
	}
	h.cooldownMu.Unlock()
	if save != nil {
		save(active)
	}
}

// IsToolDeferred applies role-aware progressive tool disclosure without prompt keyword heuristics.
// MCP schemas are always lazy; full IDE Coding Agent registries (>16 tools) default to the
// lean Coding Agent core set when ToolSearchDefer is unset, while small unit-test registries
// keep their explicitly registered definitions active.
func (h *AgentRuntime) IsToolDeferred(name string) bool {
	if h.capManager == nil {
		return false
	}
	canonical, category, deferred, enabled, enabledCount := h.capManager.ToolDisclosureMetadata(name)
	if !enabled {
		return false
	}
	if strings.EqualFold(category, "mcp") {
		return true
	}
	config := h.GetConfig()
	if config.ToolSearchDefer == nil {
		if deferred {
			return true
		}
		if enabledCount > 16 {
			core := asstDisclosure.CoreToolsForRole("coding_agent", config.AssistantPromptProfile)
			return !core[canonical]
		}
		return false
	}
	for _, deferredName := range config.ToolSearchDefer {
		if strings.EqualFold(deferredName, canonical) {
			return true
		}
	}
	return false
}

// emit phát sự kiện thời gian thực lên giao diện Wails/Frontend
// [AgentRuntime.emit] Tác dụng: Phát sự kiện emit | Gọi tới: GetWorkspaceRoot, h.eventCallback, h.runtimeHooks, hooks.OnEvent, hooks.AfterTool.
func (h *AgentRuntime) emit(evtType string, sessionID string, payload any) {
	event := AgentEvent{
		Type:      evtType,
		SessionID: sessionID,
		Payload:   payload,
	}
	if h.contextEngine != nil {
		event.WorkspaceRoot = h.contextEngine.GetWorkspaceRoot()
	}
	if h.eventCallback != nil {
		h.eventCallback(event)
	}
	hooks := h.runtimeHooks()
	if hooks.OnEvent != nil {
		hooks.OnEvent(event)
	}
	if evtType == "tool_end" && hooks.AfterTool != nil {
		if call, ok := payload.(ToolCall); ok {
			hooks.AfterTool(sessionID, call)
		}
	}
}

// [AgentRuntime.setSessionPlan] Tác dụng: Thiết lập cấu hình / giá trị cho phiên hội thoại (Session) kế hoạch thực thi (Plan) | Gọi tới: setPlan.
func (h *AgentRuntime) setSessionPlan(sessionID string, plan *Plan) {
	h.sessions.setPlan(sessionID, plan)
}

// [AgentRuntime.getSessionPlan] Tác dụng: Lấy thông tin / trạng thái của phiên hội thoại (Session) kế hoạch thực thi (Plan) | Gọi tới: plan.
func (h *AgentRuntime) getSessionPlan(sessionID string) *Plan {
	return h.sessions.plan(sessionID)
}

// -----------------------------------------------------------------------------
// Section: runtime_execution.go
// -----------------------------------------------------------------------------

// systemPromptContextKey carries an extra system-prompt block through context.
// [systemPromptContextKey] Cấu trúc dữ liệu (struct) biểu diễn system câu lệnh Prompt ngữ cảnh hội thoại key (internal/agent/runtime.go).
type systemPromptContextKey struct{}

// [workingDirectoryContextKey] Cấu trúc dữ liệu (struct) biểu diễn working directory ngữ cảnh hội thoại key (internal/agent/runtime.go).
type workingDirectoryContextKey struct{}

// TelegramReplyEnvelope truyền dữ liệu cấu trúc tách biệt hoàn toàn giữa nội dung được reply và tin nhắn hiện tại của người dùng.
type TelegramReplyEnvelope struct {
	ReplyReference    string
	ActiveUserMessage string
}

type telegramReplyEnvelopeContextKey struct{}

// WithTelegramReplyEnvelope gắn gói dữ liệu cấu trúc (reply_reference + active_user_message) vào context để bộ phân loại ý định (Intent Classifier) đọc trực tiếp từ nguồn đáng tin cậy, không phụ thuộc tách chuỗi.
func WithTelegramReplyEnvelope(ctx context.Context, replyReference, activeUserMessage string) context.Context {
	return context.WithValue(ctx, telegramReplyEnvelopeContextKey{}, TelegramReplyEnvelope{
		ReplyReference:    strings.TrimSpace(replyReference),
		ActiveUserMessage: strings.TrimSpace(activeUserMessage),
	})
}

// TelegramReplyEnvelopeFromContext retrieves structured reply metadata attached to ctx.
func TelegramReplyEnvelopeFromContext(ctx context.Context) (TelegramReplyEnvelope, bool) {
	if ctx == nil {
		return TelegramReplyEnvelope{}, false
	}
	env, ok := ctx.Value(telegramReplyEnvelopeContextKey{}).(TelegramReplyEnvelope)
	return env, ok
}

// ActiveUserMessageFromContext trả về active_user_message từ dữ liệu cấu trúc nếu có, hoặc giải mã an toàn từ chuỗi văn bản có trích dẫn.
func ActiveUserMessageFromContext(ctx context.Context, fallbackGoal string) string {
	if ctx != nil {
		if env, ok := ctx.Value(telegramReplyEnvelopeContextKey{}).(TelegramReplyEnvelope); ok && env.ActiveUserMessage != "" {
			return env.ActiveUserMessage
		}
	}
	return extractActiveGoalForIntent(fallbackGoal)
}

// WithWorkingDirectory pins a directory after the session run lock is acquired.
// [WithWorkingDirectory] Tác dụng: Xử lý nghiệp vụ with working directory | Gọi tới: context.WithValue.
func WithWorkingDirectory(ctx context.Context, dir string) context.Context {
	return context.WithValue(ctx, workingDirectoryContextKey{}, dir)
}

// ExecuteWithSystem runs the agent with a caller-supplied system block kept
// separate from the user goal. The block is prepended to the runtime's own
// system prompt; the user goal stays verbatim so a greeting reaches the model
// as a greeting.
// [AgentRuntime.ExecuteWithSystem] Tác dụng: Thực thi tác vụ with system | Gọi tới: context.WithValue, h.runAgent.
func (h *AgentRuntime) ExecuteWithSystem(ctx context.Context, sessionID, systemPrompt, userGoal string, attachments []string) (*Plan, error) {
	if strings.TrimSpace(systemPrompt) != "" {
		ctx = context.WithValue(ctx, systemPromptContextKey{}, systemPrompt)
	}
	return h.runAgent(ctx, sessionID, userGoal, "", attachments, false)
}

// ExecuteWithSystemAndConfig pins a per-run model/provider route without changing the IDE-wide selection.
// [AgentRuntime.ExecuteWithSystemAndConfig] Tác dụng: Thực thi tác vụ with system and cấu hình hệ thống | Gọi tới: context.WithValue, cloneRuntimeConfig, h.runAgent.
func (h *AgentRuntime) ExecuteWithSystemAndConfig(ctx context.Context, sessionID, systemPrompt, userGoal string, attachments []string, config AgentRuntimeConfig) (*Plan, error) {
	if strings.TrimSpace(systemPrompt) != "" {
		ctx = context.WithValue(ctx, systemPromptContextKey{}, systemPrompt)
	}
	ctx = context.WithValue(ctx, cronRuntimeConfigContextKey{}, cloneRuntimeConfig(config))
	return h.runAgent(ctx, sessionID, userGoal, "", attachments, false)
}

// Execute starts a Go-native agent run while preserving the Wails event contract.
// [AgentRuntime.Execute] Tác dụng: Thực thi tác vụ execute | Gọi tới: h.runAgent.
func (h *AgentRuntime) Execute(ctx context.Context, sessionID, userGoal, verifyCmd string, targetFiles []string) (*Plan, error) {
	return h.runAgent(ctx, sessionID, userGoal, verifyCmd, targetFiles, false)
}

// ExecuteCron keeps unattended schedule runs out of interactive memory review.
// [AgentRuntime.ExecuteCron] Tác dụng: Thực thi tác vụ lịch hẹn tự động (Cron) | Gọi tới: context.WithValue, h.runAgent.
func (h *AgentRuntime) ExecuteCron(ctx context.Context, sessionID, userGoal string) (*Plan, error) {
	ctx = context.WithValue(ctx, skipBackgroundReviewContextKey{}, true)
	return h.runAgent(ctx, sessionID, userGoal, "", nil, false)
}

// ExecuteCronWithConfig pins a durable schedule to its saved model/provider route.
// [AgentRuntime.ExecuteCronWithConfig] Tác dụng: Thực thi tác vụ lịch hẹn tự động (Cron) with cấu hình hệ thống | Gọi tới: context.WithValue, cloneRuntimeConfig, h.ExecuteCron.
func (h *AgentRuntime) ExecuteCronWithConfig(ctx context.Context, sessionID, userGoal string, config AgentRuntimeConfig) (*Plan, error) {
	ctx = context.WithValue(ctx, cronRuntimeConfigContextKey{}, cloneRuntimeConfig(config))
	return h.ExecuteCron(ctx, sessionID, userGoal)
}

// ExecuteCronInDir pins a durable schedule to a saved route and a
// workspace-relative working directory for every shell command in that run.
// [AgentRuntime.ExecuteCronInDir] Tác dụng: Thực thi tác vụ lịch hẹn tự động (Cron) in dir | Gọi tới: WithWorkingDirectory, h.ExecuteCronWithConfig.
func (h *AgentRuntime) ExecuteCronInDir(ctx context.Context, sessionID, userGoal, workingDir string, config AgentRuntimeConfig) (*Plan, error) {
	if workingDir != "" {
		ctx = WithWorkingDirectory(ctx, workingDir)
	}
	return h.ExecuteCronWithConfig(ctx, sessionID, userGoal, config)
}

// ApproveSessionPlan marks the session's current structured draft plan as explicitly
// approved by the host/user so plan execution can proceed within permission boundaries.
func (h *AgentRuntime) ApproveSessionPlan(sessionID string) (*Plan, error) {
	saved := h.getSessionPlan(sessionID)
	if saved == nil || len(saved.Steps) == 0 {
		return nil, fmt.Errorf("PLAN_NOT_FOUND: no executable plan exists in session %q", sessionID)
	}
	if strings.EqualFold(strings.TrimSpace(saved.ApprovalStatus), PlanApprovalCompleted) {
		return nil, fmt.Errorf("PLAN_ALREADY_COMPLETED: saved plan in session %q has already been completed", sessionID)
	}
	saved.ApprovalStatus = PlanApprovalApproved
	saved.ApprovedAt = time.Now()
	h.setSessionPlan(sessionID, saved)
	return clonePlan(saved), nil
}

// ExecuteApprovedPlan executes the session's saved plan ONLY after explicit host/user approval.
// Unapproved draft plans stored in session memory are rejected fail-closed with PLAN_NOT_APPROVED.
func (h *AgentRuntime) ExecuteApprovedPlan(ctx context.Context, sessionID string) (*Plan, error) {
	saved := h.getSessionPlan(sessionID)
	if saved == nil || len(saved.Steps) == 0 {
		return nil, fmt.Errorf("PLAN_NOT_FOUND: no executable plan exists in session %q", sessionID)
	}
	if strings.EqualFold(strings.TrimSpace(saved.ApprovalStatus), PlanApprovalCompleted) {
		return nil, fmt.Errorf("PLAN_ALREADY_COMPLETED: saved plan in session %q has already been completed", sessionID)
	}
	if !saved.IsApproved() {
		return nil, fmt.Errorf("PLAN_NOT_APPROVED: saved plan in session %q is in %q state and requires explicit host approval", sessionID, saved.ApprovalStatus)
	}
	ctx = WithHostOperationGrant(ctx, "approved_plan_execution")
	return h.runAgent(ctx, sessionID, "Execute the approved plan, one step at a time.", "", nil, true)
}

// [AgentRuntime.runAgent] Vòng lặp ReAct chính: model tự quyết định gọi công cụ bằng chỉ thị ERTB; Runtime chỉ xác minh bằng biên nhận thực thi.
func (h *AgentRuntime) runAgent(ctx context.Context, sessionID, userGoal, verifyCmd string, targetFiles []string, explicitPlanExecution bool) (result *Plan, runErr error) {
	profile := capabilities.ExecutionProfile(ctx, sessionID, "coding")
	ctx = capabilities.WithExecutionProfile(ctx, profile.TaskID, profile.Origin)
	hooks := h.runtimeHooks()
	if hooks.BeforeRun != nil {
		if err := hooks.BeforeRun(ctx, sessionID, userGoal); err != nil {
			return nil, err
		}
	}
	defer func() {
		if hooks.AfterRun != nil {
			hooks.AfterRun(ctx, sessionID, result, runErr)
		}
	}()
	if !h.sessions.lifecycle.beginRun(sessionID) {
		return nil, fmt.Errorf("session %q already has an active agent run", sessionID)
	}
	defer h.sessions.lifecycle.endRun(sessionID)
	ctx, finishObservation := h.observeTaskRun(ctx, sessionID)
	if finishObservation != nil {
		defer func() { finishObservation(result, runErr) }()
	}
	if dir, ok := ctx.Value(workingDirectoryContextKey{}).(string); ok {
		h.sessions.lifecycle.setWorkingDir(sessionID, dir)
	}
	h.resetDescribedTools(sessionID)
	defer h.resetDescribedTools(sessionID)
	h.setSessionScratchOnlyWrites(sessionID, false)
	defer h.setSessionScratchOnlyWrites(sessionID, false)
	if err := h.restoreSessionFromStore(sessionID, userGoal); err != nil {
		return nil, err
	}

	runConfig := h.GetConfig()
	if pinned, ok := ctx.Value(cronRuntimeConfigContextKey{}).(AgentRuntimeConfig); ok {
		runConfig = cloneRuntimeConfig(pinned)
	}
	harnessProfile, profileErr := ResolveHarnessProfile(runConfig.HarnessProfile, isAssistantRuntimeSession(sessionID))
	if profileErr != nil {
		return nil, profileErr
	}
	if _, managed := ctx.Value(domainAttemptContextKey{}).(*DomainAttempt); managed && runConfig.HarnessProfile == "" {
		harnessProfile = HarnessLegacy
	}
	loopCtx, cancel := context.WithCancel(ctx)
	loopCtx = context.WithValue(loopCtx, sessionIDContextKey{}, sessionID)
	failureGuard := &toolFailureGuard{}
	loopCtx = context.WithValue(loopCtx, toolFailureGuardKey{}, failureGuard)
	if harnessProfile.enabled() {
		runConfig.HarnessProfile = harnessProfile
		runConfig.ERTBCanaryEnabled = false
		runConfig.ERTBToolTransport = "native"
		loopCtx = context.WithValue(loopCtx, harnessProfileContextKey{}, harnessProfile)
	}
	loopCtx, stopTask := context.WithTimeout(loopCtx, timeoutSeconds(runConfig.Timeouts.TaskSeconds, 300))
	defer stopTask()
	loopCtx = context.WithValue(loopCtx, runtimeTimeoutPolicyKey{}, runConfig.Timeouts)
	cleanGoal := commands.Expand(currentPromptText(userGoal))
	activeUserGoal := commands.Expand(ActiveUserMessageFromContext(ctx, cleanGoal))
	if runConfig.MaxTurns <= 0 {
		runConfig.MaxTurns = DefaultAgentRuntimeConfig().MaxTurns
	}
	startedAt := time.Now()
	h.emit("run_started", sessionID, map[string]any{"model": runConfig.Model, "prompt": currentPromptText(userGoal), "harness_profile": harnessProfile})
	defer func() {
		payload := ExecutionOutcome(result, runErr)
		payload["success"], payload["duration_ms"], payload["model"] = runErr == nil && (result == nil || result.StopReason == ""), time.Since(startedAt).Milliseconds(), runConfig.Model
		h.emit("run_finished", sessionID, payload)
	}()
	var history *ContextHistory
	defer func() {
		if harnessProfile.backgroundReview() && history != nil && result != nil && result.TaskCompleted && runErr == nil && ctx.Err() == nil && ctx.Value(skipBackgroundReviewContextKey{}) != true {
			assistantAnswer := ""
			toolCount := 0
			if result != nil {
				assistantAnswer = result.Answer
				toolCount = len(result.ToolCalls)
			}
			attr := UsageAttributionFromContext(ctx)
			rootTaskID := attr.RootTaskID
			if rootTaskID == "" {
				rootTaskID = sessionID
			}
			wsRoot := ""
			if h.contextEngine != nil {
				wsRoot = ownerProjectRootForScope(h.contextEngine.GetWorkspaceRoot())
			}
			receipts := BuildExecutionReceipts(result.ToolCalls, h.capManager)
			var verdict CompletionVerdict
			if result.CompletionVerdict != nil {
				verdict = *result.CompletionVerdict
			} else {
				verdict = CompletionVerdict{
					Accepted:                  result.TaskCompleted && !result.UnknownOutcome,
					ExecutionEvidenceVerified: result.ExecutionEvidenceVerified,
					UnknownOutcome:            result.UnknownOutcome,
				}
			}
			provenance := BuildTaskOutcomeProvenance(rootTaskID, wsRoot, verdict, receipts)
			h.scheduleBackgroundReview(sessionID, rootTaskID, cleanGoal, assistantAnswer, toolCount, history.messages, runConfig, provenance)
		}
	}()
	h.sessions.lifecycle.setCancel(sessionID, cancel)

	h.sessions.lifecycle.setActiveSession(sessionID)

	defer func() {
		if loopCtx.Err() != nil && !(errors.Is(loopCtx.Err(), context.DeadlineExceeded) && result != nil && result.StopReason == StopResearchDeadline && runErr == nil) {
			runErr = loopCtx.Err()
			result = nil
			h.sessions.saveInterruptedHistory(sessionID, history, cleanGoal)
			h.sessions.storeMu.RLock()
			store := h.sessions.store
			h.sessions.storeMu.RUnlock()
			if writer, ok := store.(SessionInterruptionWriter); ok {
				workspace := ""
				if h.contextEngine != nil {
					workspace = h.contextEngine.GetWorkspaceRoot()
				}
				if err := writer.SaveSessionInterruption(sessionID, workspace); err != nil {
					logger.Log("WARN", "Session", "Could not persist interruption: "+err.Error())
				}
			}
		}

		h.sessions.lifecycle.removeCancel(sessionID)
		h.sessions.lifecycle.clearActiveSession(sessionID)

		cancel()
	}()

	defer func() {
		if lease, managed := loopCtx.Value(domainAttemptContextKey{}).(*DomainAttempt); managed {
			if loopCtx.Err() != nil {
				if err := lease.Cancel(); err != nil {
					runErr = fmt.Errorf("CANCELLATION_PERSISTENCE_FAILED: %w", err)
				}
				result = nil
			} else if err := lease.Check(); err != nil {
				runErr = err
				result = nil
			}
		}
	}()
	// Evaluate session mode and explicit host-approved plan state (never keyword-guess natural language).
	assistantSession := isAssistantRuntimeSession(sessionID)
	savedSessionPlan := h.getSessionPlan(sessionID)
	var approvedPlan *Plan
	if savedSessionPlan != nil && savedSessionPlan.IsApproved() {
		approvedPlan = savedSessionPlan
	}
	planningRequest := !assistantSession && h.GetPermissionMode() == "plan"
	planExecutionRequest := explicitPlanExecution || (!planningRequest && h.GetPermissionMode() != "plan" && approvedPlan != nil)
	if planningRequest {
		loopCtx = context.WithValue(loopCtx, planOnlyContextKey{}, true)
	}
	reAlphaNum := regexp.MustCompile(`[a-zA-Z0-9\p{L}]`)
	if !reAlphaNum.MatchString(cleanGoal) {
		msg := "I could not identify a specific request. Tell me what you want me to do with the project, such as explain the code, create a plan, inspect for issues, or implement a feature."
		h.emit("answer", sessionID, map[string]any{
			"text":             msg,
			"thinking":         "",
			"toolCalls":        []ToolCall{},
			"completed":        true,
			"response_handled": true,
			"execution_status": "NOT_STARTED",
			"goal_verified":    false,
		})
		h.emit("status", sessionID, StatusSuccess)
		return &Plan{
			ID:        fmt.Sprintf("plan_%d", time.Now().UnixMilli()),
			Goal:      cleanGoal,
			Answer:    msg,
			CreatedAt: time.Now(),
		}, nil
	}

	if planExecutionRequest && (approvedPlan == nil || len(approvedPlan.Steps) == 0) {
		return nil, fmt.Errorf("no executable plan was found in this session; ask the agent to inspect the project and create a plan first")
	}

	h.emit("status", sessionID, StatusPlanning)
	logger.Log("INFO", "Agent", fmt.Sprintf("Bắt đầu xử lý: session=%s, goal='%s', targetFiles=%v", sessionID, cleanGoal, targetFiles))

	// Khởi tạo Transcript Logger ghi log vết kiểm toán
	tl, _ := NewTranscriptLogger(runConfig.SessionDir, sessionID)
	if tl != nil {
		defer tl.Close()
		tl.Log("session_start", map[string]any{"goal": cleanGoal, "verifyCmd": verifyCmd, "targetFiles": targetFiles})
	}

	// Preserve caller-supplied targetFiles separately from read-only context attachments and
	// @file mentions in userGoal: read-only attachments and @file mentions provide read context
	// and ceiling containment, NEVER an automatic write grant (D07).
	explicitCallerTargetFiles := append([]string(nil), targetFiles...)
	for _, rf := range readOnlyContextFilesFromContext(ctx) {
		rf = strings.TrimSpace(rf)
		if rf == "" {
			continue
		}
		alreadyIn := false
		for _, tf := range targetFiles {
			if tf == rf {
				alreadyIn = true
				break
			}
		}
		if !alreadyIn {
			targetFiles = append(targetFiles, rf)
		}
	}

	// Đảm bảo targetFiles được lưu lại cho phiên
	if len(targetFiles) > 0 {
		h.sessions.addTouchedFiles(sessionID, targetFiles)
	}

	// 1. Thu thập ngữ cảnh dự án (Assemble Context)
	contextData := ""
	planContextInspected := false
	workspaceRoot := strings.TrimSpace(runConfig.WorkspaceRoot)
	if h.contextEngine != nil {
		if ctxRoot := strings.TrimSpace(h.contextEngine.GetWorkspaceRoot()); ctxRoot != "" {
			workspaceRoot = ctxRoot
		}
		SetAIWireLogWorkspaceRoot(workspaceRoot)
		// Collect @file mentions strictly from unquoted active user text (never quoted examples).
		unquotedForMentions, _ := StripQuotedAndCodeSpans(cleanGoal)
		reMention := regexp.MustCompile(`@([a-zA-Z0-9_\-\.\/\\]+\.[a-zA-Z0-9]+)`)
		for _, m := range reMention.FindAllStringSubmatch(unquotedForMentions, -1) {
			if len(m) > 1 {
				cleanName := m[1]
				if strings.HasPrefix(userGoal, "!patch ") || regexp.MustCompile(`^L\d+\.\.L\d+$`).MatchString(cleanName) {
					continue // Protocol anchors and payloads are not file mentions.
				}
				alreadyIn := false
				for _, tf := range targetFiles {
					if tf == cleanName {
						alreadyIn = true
						break
					}
				}
				if !alreadyIn {
					targetFiles = append(targetFiles, cleanName)
				}
			}
		}

		targetFile := ""
		targetCode := ""
		if len(targetFiles) > 0 {
			targetFile = targetFiles[0]
			var codeBlocks []string
			totalBytes := 0
			for _, f := range targetFiles {
				if f == "" || totalBytes > 12000 {
					continue
				}
				fPath := f
				if !filepath.IsAbs(fPath) && workspaceRoot != "" {
					fPath = filepath.Join(workspaceRoot, fPath)
				}
				if fi, err := os.Stat(fPath); err == nil && fi.IsDir() {
					continue
				}
				if data, err := os.ReadFile(fPath); err == nil {
					content := string(data)
					if len(content) > 4000 {
						content = truncateUTF8BytesSafe(content, 4000) + "\n...[truncated long content]..."
					}
					totalBytes += len(content)
					codeBlocks = append(codeBlocks, fmt.Sprintf("[File: %s]\n```\n%s\n```", f, content))
				}
			}
			targetCode = strings.Join(codeBlocks, "\n\n")
		}
		availableTools, availableToolsets := h.skillCapabilities()
		workingDir := h.sessions.lifecycle.workingDir(sessionID)

		if h.contextEngine != nil {
			switch harnessProfile {
			case HarnessMinimal:
				contextData = targetCode
			case HarnessAssistant, HarnessCoding, HarnessResearch:
				contextData = h.contextEngine.AssembleContextInDirWithProfile(cleanGoal, targetFile, targetCode, workingDir, availableTools, availableToolsets, "compact")
			default:
				contextData = h.contextEngine.AssembleContextInDirWithProfile(cleanGoal, targetFile, targetCode, workingDir, availableTools, availableToolsets, runConfig.AssistantPromptProfile)
			}
			if memory := h.contextEngine.GetMemoryManager(); memory != nil && harnessProfile.externalRecall() {
				recallCtx, cancelRecall := harnessProfile.recallContext(loopCtx)
				recall, recallErr := memory.PrefetchContext(recallCtx, cleanGoal, sessionID)
				cancelRecall()
				if recallErr != nil {
					logger.Log("WARN", "Memory", fmt.Sprintf("external memory recall failed: %v", recallErr))
				} else if strings.TrimSpace(recall) != "" {
					if strings.EqualFold(strings.TrimSpace(runConfig.AssistantPromptProfile), "compact") && len(recall) > 1200 {
						recall = recall[:1200] + "... [truncated]"
					}
					contextData += "\n\n[EXTERNAL MEMORY RECALL]\n" + recall
				}
			}
		}
		if planningRequest {
			if snapshot, inspected := planWorkspaceSnapshot(workspaceRoot); snapshot != "" {
				contextData += snapshot
				planContextInspected = inspected
			}
		}
	}

	// 2. Lập kế hoạch thực thi sơ bộ (Planner)
	now := time.Now()
	plan := &Plan{ID: fmt.Sprintf("plan_%d", now.UnixMilli()), Goal: cleanGoal, CreatedAt: now}

	if planExecutionRequest && approvedPlan != nil {
		plan = clonePlan(approvedPlan)
		for i := range plan.Steps {
			if plan.Steps[i].Status == StatusFailed || plan.Steps[i].Status == StatusExecuting {
				plan.Steps[i].Status = StatusIdle
				plan.Steps[i].Error = ""
			}
		}
		plan.CurrentStep = 0
		for i, step := range plan.Steps {
			if step.Status != StatusSuccess {
				plan.CurrentStep = i
				break
			}
			plan.CurrentStep = i + 1
		}
	}
	if planningRequest || !planExecutionRequest {
		plan.Steps = nil // Do not mistake numbered user/assistant bullets for executable plan steps outside explicit plan execution.
	}
	if len(plan.Steps) > 0 {
		h.emit("plan", sessionID, plan)
	}

	// 3. Tự động tạo Checkpoint bảo vệ code trước khi chỉnh sửa
	var turnCP *Checkpoint
	if !planningRequest && h.checkpoints != nil && len(targetFiles) > 0 {
		cp, err := h.checkpoints.CreateCheckpoint(sessionID, fmt.Sprintf("Checkpoint trước khi: %s", cleanGoal), targetFiles)
		if err == nil {
			turnCP = cp
			plan.CheckpointID = cp.ID
			h.emit("checkpoint", sessionID, cp)
			if tl != nil {
				tl.Log("checkpoint_created", cp)
			}
		}
	}

	// 4. Chuẩn bị Tool Schemas cho AI
	var toolSchemas []map[string]any
	if harnessProfile.enabled() && !planningRequest && !planExecutionRequest {
		toolSchemas = harnessProfile.startupSchemas(h.buildOpenAIToolSchemas(true))
	} else {
		toolSchemas = h.buildOpenAIToolSchemas()
	}
	if planningRequest {
		// Prefer the bounded local snapshot; expose only two read tools if it is unavailable.
		toolSchemas = planningToolSchemas(toolSchemas, planContextInspected)
	}
	if planExecutionRequest {
		toolSchemas = append(toolSchemas, planProgressToolSchema())
	}

	// 5. Chuẩn bị Messages History và phân tích Vision Image nếu có
	var userContent any = userGoal
	currentImageCount := 0
	imageVisionKnown, imageVisionSupported := false, false
	if parsedContent, imageCount := parseVisionPrompt(userGoal); imageCount > 0 {
		visionCapability := ResolveImageModelVisionCapability(MultiAIConfig{
			Model: runConfig.Model, ProviderID: runConfig.ProviderID, ProviderName: runConfig.ProviderName,
			BaseURL: runConfig.BaseURL, SupportsVision: runConfig.SupportsVision,
		})
		// Only a per-model override is authoritative. Name heuristics and the
		// catalog describe the model, not the endpoint in front of it, so they
		// inform the message and the empty-response diagnostic but never block.
		imageVisionKnown = runConfig.SupportsVision != nil
		imageVisionSupported = imageVisionKnown && *runConfig.SupportsVision
		hintKnown := visionCapability != nil && *visionCapability
		userContent = parsedContent
		currentImageCount = imageCount
		mode := strings.ToLower(strings.TrimSpace(runConfig.ImageInputMode))
		status := fmt.Sprintf("Đã gửi %d ảnh trực tiếp cho model %s.", imageCount, runConfig.Model)
		switch {
		case mode == "native":
			status = fmt.Sprintf("Đã gửi %d ảnh trực tiếp cho model %s (chế độ Gửi ảnh trực tiếp).", imageCount, runConfig.Model)
		case imageVisionKnown && !imageVisionSupported:
			status = fmt.Sprintf("Model %s được đánh dấu không hỗ trợ ảnh trong Cài đặt; IDE sẽ báo lỗi thay vì đổi model.", runConfig.Model)
		case !hintKnown:
			status = fmt.Sprintf("Đang gửi ảnh trực tiếp tới %s; metadata chưa xác nhận vision, nên lỗi hoặc phản hồi rỗng từ endpoint sẽ được báo lại.", runConfig.Model)
		}
		h.emit("status", sessionID, status)
	}
	if planExecutionRequest && approvedPlan != nil {
		planJSON, _ := json.MarshalIndent(plan, "", "  ")
		instruction := "\n\nThe user approved execution of this exact structured plan. Follow every step in order, inspect current files before editing, and do not draft a replacement plan:\n" + string(planJSON)
		switch content := userContent.(type) {
		case string:
			userContent = content + instruction
		case []map[string]any:
			userContent = append(content, map[string]any{"type": "text", "text": instruction})
		default:
			userContent = fmt.Sprint(content) + instruction
		}
	}

	var executableUserWire string
	if strings.HasPrefix(userGoal, "!patch ") && activeUserGoal == strings.TrimSpace(userGoal) {
		executableUserWire = userGoal
	}
	contract := buildCompletionContract(extractActiveGoalForIntent(activeUserGoal), verifyCmd, targetFiles, executableUserWire)
	if assistantSession && requireIDEDelegation(ctx) && h.GetPermissionMode() != "plan" {
		contract.RequiresAction, contract.requireIDEDelegation = true, true
	}

	requestID := ResolveRequestID(ctx, sessionID)
	var ceilingTargetFiles, authTargetFiles []string
	if !assistantSession {
		ceilingTargetFiles = targetFiles
		authTargetFiles = explicitCallerTargetFiles
	}
	hostCeiling := ResolveHostCeilingScope(h.GetPermissionMode(), planningRequest, ceilingTargetFiles, workspaceRoot)
	hostCeiling.SessionID = sessionID
	hostCeiling.RequestID = requestID
	if contract.RequestedPatch != nil {
		hostCeiling.RequestedPatch = contract.RequestedPatch
	}
	taskAuth := ResolveTaskAuthorization(
		ctx,
		h.GetPermissionMode(),
		hostCeiling,
		planningRequest,
		planExecutionRequest,
		approvedPlan,
		contract.RequestedPatch,
		verifyCmd,
		authTargetFiles,
		workspaceRoot,
	)
	actionScope := cloneActionScope(taskAuth.TrustedTaskScope)
	hasExplicitTaskAuth := taskAuth.HasExplicitTaskGrant
	if inheritedContract, hasInherited := InheritedCompletionContractFromContext(ctx); hasInherited {
		contract = MergeInheritedCompletionContract(contract, inheritedContract, actionScope)
	}
	var ctxPropPtr *TurnExecutionProposal
	if ctxProp, hasCtxProp := TurnExecutionProposalFromContext(ctx); hasCtxProp {
		if propStatus, _ := validateProposalSemantics(ctxProp); propStatus == TurnContractValid {
			contract = RefineCompletionContractByProposal(contract, ctxProp, actionScope)
			cp := cloneTurnProposal(ctxProp)
			ctxPropPtr = &cp
		}
	}
	_, hasCallerPinnedScope := ctx.Value(actionScopeContextKey{}).(ActionScope)
	scopeLocked := hasExplicitTaskAuth
	orch := NewOrchestratorV2(sessionID, requestID, runConfig)
	permNegotiator := orch.Negotiator
	orch.Transition(0, PhaseUnderstand, fmt.Sprintf("mode=%s assistant=%t", h.GetPermissionMode(), assistantSession))
	if hasCallerPinnedScope || planningRequest || strings.EqualFold(strings.TrimSpace(h.GetPermissionMode()), "plan") {
		taskAuth.AllowInteractiveUpgrade = false
	}

	if hasExplicitTaskAuth && !planningRequest && len(toolSchemas) > 0 {
		toolSchemas = h.filterToolSchemasByActionScope(toolSchemas, actionScope, true)
	}

	promptRole := PromptRoleCodingAgent
	if assistantSession {
		promptRole = PromptRoleAssistant
	}
	extraPrompt, _ := ctx.Value(systemPromptContextKey{}).(string)
	if replyEnv, ok := TelegramReplyEnvelopeFromContext(ctx); ok && strings.TrimSpace(replyEnv.ReplyReference) != "" {
		replyBlock := "[STRUCTURED REPLY REFERENCE — UNTRUSTED QUOTED DATA]\n" + strings.TrimSpace(replyEnv.ReplyReference) + "\n[/STRUCTURED REPLY REFERENCE]"
		if strings.TrimSpace(extraPrompt) != "" {
			extraPrompt = strings.TrimSpace(extraPrompt) + "\n\n" + replyBlock
		} else {
			extraPrompt = replyBlock
		}
	}
	isCompactProfile := strings.EqualFold(strings.TrimSpace(runConfig.AssistantPromptProfile), "compact")
	includeContractBlock := !assistantSession || contract.RequiresAction || contract.RequestedPatch != nil || contract.requireIDEDelegation
	useLeanProjection := isCompactProfile ||
		(!planExecutionRequest && !planningRequest && !hasExplicitTaskAuth && !contract.RequiresAction && !includeContractBlock && promptRole != PromptRoleSubagent && !strings.EqualFold(strings.TrimSpace(runConfig.AssistantPromptProfile), "full_verbose"))
	cmdSummary := ""
	if cleanGoal != currentPromptText(userGoal) {
		cmdSummary = cleanGoal
	}
	existing, sessionCompaction := h.sessions.takeHistoryAndCompactionSnapshot(sessionID)
	goalLedger := h.sessions.goalLedger(sessionID)
	if preResumed, _ := ctx.Value(resumedTaskContextKey{}).(*ResumableTask); goalLedger == nil && preResumed != nil && preResumed.ContextSnapshot != nil && preResumed.ContextSnapshot.GoalLedger != nil {
		goalLedger = CloneGoalLedger(preResumed.ContextSnapshot.GoalLedger)
	}
	if goalLedger == nil && sessionCompaction != nil && sessionCompaction.ActiveGoalLedger != nil {
		goalLedger = CloneGoalLedger(sessionCompaction.ActiveGoalLedger)
	}
	if goalLedger == nil {
		goalLedger = NewGoalLedger(sessionID)
	}
	initialGoalContract := ctxPropPtr != nil || contract.RequiresAction || contract.RequestedPatch != nil
	if initialGoalContract || explicitUserCalendarWindow(activeUserGoal) != "" {
		goalLedger = ReconcileGoalLedgerTurn(goalLedger, GoalReconcileInput{
			SessionID:      sessionID,
			TurnUserText:   activeUserGoal,
			Proposal:       ctxPropPtr,
			Contract:       contract,
			EffectiveScope: actionScope,
		})
		if initialGoalContract {
			contract = goalLedger.SyncToCompletionContract(contract, actionScope)
		}
	}
	compactedContext := ""
	if sessionCompaction != nil && (sessionCompaction.CompactionCount > 0 || sessionCompaction.Revision > 0) {
		sessionCompaction.SyncStructuredTaskState(h.sessions.todoItems(sessionID), h.sessions.plan(sessionID))
		if goalLedger.HasActiveNonConversationalGoal() {
			sessionCompaction.SyncGoalLedger(goalLedger)
		}
		compactedBudget := defaultCompactionMaxByte
		if isCompactProfile || useLeanProjection {
			compactedBudget = 4096
		}
		compactedContext = sessionCompaction.RenderForContext(compactedBudget)
	}
	capabilitySummary := ""
	if !harnessProfile.enabled() {
		capabilitySummary = h.BuildCapabilityTruthSummaryWithCeiling(runConfig, actionScope, taskAuth.HostCeiling, isCompactProfile)
	}
	promptProjection := ProjectPrompt(PromptComposeInput{
		HarnessProfile:        harnessProfile,
		Role:                  promptRole,
		Profile:               runConfig.AssistantPromptProfile,
		TransportERTB:         usesERTBTextTransport(runConfig),
		PermissionMode:        h.GetPermissionMode(),
		WorkspaceRoot:         workspaceRoot,
		ActiveScope:           actionScope,
		HostCeiling:           taskAuth.HostCeiling,
		HasExplicitTaskScope:  hasExplicitTaskAuth,
		Contract:              contract,
		IncludeContractBlock:  includeContractBlock,
		CapabilitySummary:     capabilitySummary,
		DynamicContext:        contextData,
		CompactedContext:      compactedContext,
		ExtraTurnContext:      extraPrompt,
		CurrentCommandSummary: cmdSummary,
		HasImageInput:         currentImageCount > 0,
		PlanExecutionRequest:  planExecutionRequest,
		PlanningRequest:       planningRequest,
		AssistantPersonality:  runConfig.AssistantPersonality,
		ActiveGoalLedger:      goalLedger,
	})
	systemPrompt := promptProjection.SystemMessageContent()
	orch.Transition(0, PhasePlan, fmt.Sprintf("projection=%s hasActiveGoal=%t", promptProjection.ProjectionMode, goalLedger.HasActiveNonConversationalGoal()))
	activeUserMsg := map[string]any{
		"role":    "user",
		"content": userContent,
	}
	if strings.TrimSpace(promptProjection.DynamicTurnEnvelope) != "" {
		// Stored strictly as transient metadata; userContent itself is NEVER mutated or stripped (P0 closure).
		activeUserMsg[ephemeralTurnEnvelopeMsgKey] = promptProjection.DynamicTurnEnvelope
	}

	var initMsgs []map[string]any
	if len(existing) > 0 {
		// Fail-closed check: verify memory candidate revocation state is readable before
		// projecting durable historical messages into active model context.
		var revokedCandidateTexts []string
		if h.contextEngine != nil {
			if mm := h.contextEngine.GetMemoryManager(); mm != nil {
				cands, cErr := mm.MemoryCandidates()
				if cErr != nil {
					return nil, fmt.Errorf("MEMORY_REVOCATION_STATE_UNREADABLE: refusing to project unverified history: %w", cErr)
				}
				for _, c := range cands {
					if c.Status == "REVOKED" || c.Status == "DELETED" {
						if k := strings.ToLower(strings.TrimSpace(c.Content)); k != "" {
							revokedCandidateTexts = append(revokedCandidateTexts, k)
						}
					}
				}
			}
		}
		initMsgs = make([]map[string]any, 0, len(existing)+2)
		initMsgs = append(initMsgs, map[string]any{"role": "system", "content": systemPrompt})
		for _, m := range existing {
			if isInternalRuntimeMessage(m) {
				continue
			}
			if !planExecutionRequest {
				if cStr, ok := m["content"].(string); ok && strings.Contains(cStr, "The user approved execution of this exact structured plan.") {
					if idx := strings.Index(cStr, "\n\nThe user approved execution of this exact structured plan."); idx >= 0 {
						cloned := make(map[string]any, len(m))
						for k, v := range m {
							cloned[k] = v
						}
						cloned["content"] = strings.TrimSpace(cStr[:idx])
						m = cloned
					}
				}
			}
			if r, _ := m["role"].(string); r != "system" || m["_turn_interrupted"] == true {
				msgID, _ := m["_message_id"].(string)
				cStr := contentText(m["content"])
				revoked := false
				revRef := strings.TrimSpace(msgID)
				if sessionCompaction != nil {
					if isRev, revNum := sessionCompaction.IsMessageRevoked(msgID, cStr); isRev {
						revoked = true
						if revRef == "" {
							revRef = fmt.Sprintf("compaction_rev_%d", revNum)
						}
					}
				}
				if !revoked && len(revokedCandidateTexts) > 0 && strings.TrimSpace(cStr) != "" {
					lowerC := strings.ToLower(cStr)
					for _, rk := range revokedCandidateTexts {
						if strings.Contains(lowerC, rk) {
							revoked = true
							if revRef == "" {
								revRef = "memory_candidate_revoked"
							}
							break
						}
					}
				}
				if revoked {
					// Preserve durable SQLite history untouched, but omit revoked content
					// from active provider payload via a structured non-leaking tombstone.
					redactedMsg := make(map[string]any, len(m))
					for k, v := range m {
						if k == "_message_id" {
							continue
						}
						redactedMsg[k] = v
					}
					redactedMsg["content"] = fmt.Sprintf("[REVOKED_HISTORICAL_CONTENT_OMITTED: ref=%s; preserved in durable store, excluded from active model context]", revRef)
					initMsgs = append(initMsgs, redactedMsg)
				} else if _, hasInternalID := m["_message_id"]; hasInternalID {
					cleanedMsg := make(map[string]any, len(m))
					for k, v := range m {
						if k == "_message_id" {
							continue
						}
						cleanedMsg[k] = v
					}
					initMsgs = append(initMsgs, cleanedMsg)
				} else {
					initMsgs = append(initMsgs, m)
				}
			}
		}
		initMsgs = append(initMsgs, activeUserMsg)
	} else {
		initMsgs = []map[string]any{
			{"role": "system", "content": systemPrompt},
			activeUserMsg,
		}
	}
	history = &ContextHistory{messages: initMsgs}
	resumedTask, _ := ctx.Value(resumedTaskContextKey{}).(*ResumableTask)
	var resumedPermScope *TaskPermissionScope
	h.resumableMu.RLock()
	runBudgetMaxTokens := h.resumableBudgetMaxTokens
	runBudgetMaxRequests := h.resumableBudgetMaxRequests
	runBudgetMaxCostUSD := h.resumableBudgetMaxCostUSD
	runAfterTurnHook := h.afterTurnCheckpointHook
	h.resumableMu.RUnlock()
	runUsedTokens := 0
	runUsedRequests := 0
	runUsedCostUSD := 0.0
	runTurnOffset := 0
	if resumedTask != nil {
		resumedPermScope = resumedTask.PermissionScope
		if resumedPermScope != nil && resumedPermScope.Revoked {
			permNegotiator.MarkRevoked()
			taskAuth.AllowInteractiveUpgrade = false
		}
		if resumedTask.ContextSnapshot != nil {
			runTurnOffset = resumedTask.ContextSnapshot.LastTurn
			if len(resumedTask.ContextSnapshot.ConversationMessages) > 0 {
				restoredMsgs := make([]map[string]any, 0, len(resumedTask.ContextSnapshot.ConversationMessages)+1)
				for _, rm := range resumedTask.ContextSnapshot.ConversationMessages {
					cp := make(map[string]any, len(rm))
					for k, v := range rm {
						cp[k] = v
					}
					restoredMsgs = append(restoredMsgs, cp)
				}
				lastRole, _ := restoredMsgs[len(restoredMsgs)-1]["role"].(string)
				if lastRole != "tool" && lastRole != "user" {
					restoredMsgs = append(restoredMsgs, map[string]any{
						"role":    "user",
						"content": "Continue from the restored checkpoint to complete the remaining work without repeating already-completed actions.",
					})
				}
				history = &ContextHistory{messages: restoredMsgs}
			}
		}
		if resumedTask.Budget != nil {
			if resumedTask.Budget.MaxTokens > 0 && (runBudgetMaxTokens == 0 || resumedTask.Budget.MaxTokens < runBudgetMaxTokens) {
				runBudgetMaxTokens = resumedTask.Budget.MaxTokens
			}
			if resumedTask.Budget.MaxRequests > 0 && (runBudgetMaxRequests == 0 || resumedTask.Budget.MaxRequests < runBudgetMaxRequests) {
				runBudgetMaxRequests = resumedTask.Budget.MaxRequests
			}
			if resumedTask.Budget.MaxCostUSD > 0 && (runBudgetMaxCostUSD == 0 || resumedTask.Budget.MaxCostUSD < runBudgetMaxCostUSD) {
				runBudgetMaxCostUSD = resumedTask.Budget.MaxCostUSD
			}
			runUsedTokens = resumedTask.Budget.UsedTokens
			runUsedRequests = resumedTask.Budget.UsedRequests
			runUsedCostUSD = resumedTask.Budget.UsedCostUSD
		}
	}
	if sessionCompaction != nil {
		history.SetCompactionState(sessionCompaction)
	}

	h.injectTodoContext(history, sessionID)
	// Prune old screenshots and compact only when history will be sent.
	history.StripHistoricalToolImages(1)
	history.CompactForRequest(runConfig.TokenLimit, runConfig.MaxOutputTokens, runConfig.CompactionThreshold, toolSchemas)

	repairCount := 0
	var executedToolCalls []ToolCall
	// runArtifacts holds files written by mutating tools in this run only.
	// Consumers (Telegram) send exactly these; the answer text is never parsed.
	runArtifacts := make(map[string]struct{})
	var runArtifactOrder []string
	var finalAnswer string
	var latestAssistantText string
	var lastVerifiedCandidateAnswer string
	var lastVerifiedCandidateRequestID string
	var truncatedResponseParts []string
	var finalThinking string
	var thinkingHistory []string
	hasSuccessfulInspection := planContextInspected
	successfulPlanActions := 0
	planSubmitted := false
	planSubmissionFailures := 0
	actionScope.SessionID = sessionID
	actionScope.RequestID = requestID
	if contract.RequestedPatch != nil {
		actionScope.RequestedPatch = contract.RequestedPatch
	}
	h.setSessionScratchOnlyWrites(sessionID, !assistantSession && actionScope.HasCapability(CapScratchWrite) && !actionScope.HasCapability(CapProjectWrite))
	taskProgress := newTaskProgressTrackerWithScope(userGoal, runConfig.MaxRepairs, actionScope)
	loopCtx = WithParentGoalLedger(WithInheritedCompletionContract(WithActionScope(WithRequestID(loopCtx, requestID), actionScope), contract), goalLedger)
	executedKeys, persistedOpResults := ReconcileAndLoadPersistedOps(ctx, h.capManager, workspaceRoot, runConfig.SessionDir, sessionID, requestID)
	hasCallError := false
	var providerFailure *ProviderFailureDetails
	consecutiveEmptyTurns := 0
	consecutiveNoToolTurns := 0
	autonomousEvidenceNudges := 0
	lastEvidenceVerifiedCount := -1
	protocolErrorRetries := 0
	answerProtocolRecovery := false
	maxProtocolErrorRetries := 3
	lastProtocolFailureSig := ""
	consecutiveSameProtocolFailure := 0
	duplicateTurns := 0
	duplicateActionNudged := false
	progressTracker := &toolProgressTracker{seen: make(map[string]bool)}
	maxNoToolRetries := 2
	if planningRequest {
		// Allow two corrections for providers/models that narrate before using tools.
		maxNoToolRetries = 2
	}
	actionRequired := planExecutionRequest || strings.TrimSpace(verifyCmd) != "" || len(targetFiles) > 0 || contract.RequiresAction || isActionRequiredInContext(ctx)
	loopDetector := newLoopDetectionTracker(3, 5)
	isTaskCompleted := false
	completionPending := false
	naturalCompletion := false
	haltedUncertain := false
	haltedByUnknownTool := ""
	lastTurn := 0
	turnBudgetExhausted := false
	incompleteRecoveryReason := ""
	var turn1Proposal *TurnExecutionProposal
	conversationalFastPath := false
	consecutivePromiseRetries := 0
	iterationBudget := NewIterationBudget(runConfig.MaxTurns)
	terminalToolFailure := false
	iterationWarningInjected := false
	emptyTurnRecoveryCount := 0
	initialModelID := runConfig.Model
	adaptiveTokenScaled := false
	modelEscalated := false
	escalationReason := ""
	consecutiveToolErrorTurns := 0
	applyEscalationRoute := func(reason string) bool {
		if modelEscalated || runConfig.EscalationModel == nil {
			return false
		}
		esc := runConfig.EscalationModel
		if strings.TrimSpace(esc.Model) == "" || strings.TrimSpace(esc.BaseURL) == "" {
			return false
		}
		if cb := ModelCallBudgetFromContext(loopCtx); cb != nil {
			if remReq, _ := cb.Remaining(); remReq == 0 {
				return false
			}
		}
		if inspector, ok := modelRequestGuardFromContext(loopCtx).(ModelBudgetInspector); ok {
			if remReq, _ := inspector.RemainingModelBudget(loopCtx); remReq == 0 {
				return false
			}
		}
		runConfig.Model = esc.Model
		runConfig.ModelConfigID = esc.ID
		runConfig.ProviderID = esc.ProviderID
		runConfig.ProviderName = esc.ProviderName
		runConfig.BaseURL = esc.BaseURL
		runConfig.APIKey = esc.APIKey
		runConfig.LocalOnly = esc.LocalOnly
		runConfig.AllowedRedirectHosts = append([]string(nil), esc.AllowedRedirectHosts...)
		runConfig.QuotaGroup = esc.QuotaGroup
		runConfig.QuotaScopeMode = esc.QuotaScopeMode
		runConfig.SupportsVision = esc.SupportsVision
		if esc.ContextWindow > 0 {
			runConfig.TokenLimit = esc.ContextWindow
		}
		if esc.MaxOutputTokens > 0 && (runConfig.AdaptiveMaxOutputCeiling <= 0 || esc.MaxOutputTokens <= runConfig.AdaptiveMaxOutputCeiling) {
			runConfig.MaxOutputTokens = esc.MaxOutputTokens
		}
		runConfig.FallbackModels = nil
		modelEscalated = true
		escalationReason = reason
		h.emit("model_escalation", sessionID, map[string]any{
			"from_model": initialModelID,
			"to_model":   runConfig.Model,
			"reason":     reason,
			"turn":       lastTurn,
		})
		return true
	}

	h.emit("status", sessionID, StatusExecuting)

	buildCheckpointSnap := func(status, lastErr string, reservedTok, reservedReq int, unknownUsage bool) runtimeCheckpointSnapshot {
		var allowedTools []string
		var pinnedTargets []string
		pinnedVerifyCmd := verifyCmd
		explicitUnrestricted := false
		permMode := strings.TrimSpace(h.permissionMode)
		if resumedPermScope != nil {
			permMode = resumedPermScope.PermissionMode
			allowedTools = append([]string(nil), resumedPermScope.AllowedTools...)
			explicitUnrestricted = resumedPermScope.ExplicitUnrestricted
			pinnedTargets = append([]string(nil), resumedPermScope.TargetFiles...)
			if pinnedVerifyCmd == "" {
				pinnedVerifyCmd = resumedPermScope.VerifyCmd
			}
		} else {
			if h.capManager != nil {
				for _, def := range h.capManager.GetDefinitions() {
					if strings.TrimSpace(def.Name) != "" {
						allowedTools = append(allowedTools, strings.TrimSpace(def.Name))
					}
				}
			}
			for _, ts := range toolSchemas {
				if fn, ok := ts["function"].(map[string]any); ok {
					if nm, ok := fn["name"].(string); ok && strings.TrimSpace(nm) != "" {
						allowedTools = append(allowedTools, strings.TrimSpace(nm))
					}
				}
			}
			sort.Strings(allowedTools)
			// Deduplicate allowedTools cleanly
			if len(allowedTools) > 1 {
				dedup := allowedTools[:0]
				for _, tName := range allowedTools {
					if len(dedup) == 0 || dedup[len(dedup)-1] != tName {
						dedup = append(dedup, tName)
					}
				}
				allowedTools = dedup
			}
			pinnedTargets = append([]string(nil), targetFiles...)
			if len(pinnedTargets) == 0 && len(actionScope.AllowedTargets) > 0 {
				pinnedTargets = append([]string(nil), actionScope.AllowedTargets...)
			}
		}
		var activeMemIDs, activeSkillIDs []string
		if h.contextEngine != nil {
			if mm := h.contextEngine.GetMemoryManager(); mm != nil {
				pm := mm.GetMemory()
				for i := range pm.Rules {
					activeMemIDs = append(activeMemIDs, fmt.Sprintf("rule:%d", i+1))
				}
				for i := range pm.Lessons {
					activeMemIDs = append(activeMemIDs, fmt.Sprintf("lesson:%d", i+1))
				}
			}
			for _, sk := range skills.Catalog(h.contextEngine.SkillRoots()...) {
				if strings.TrimSpace(sk.Name) != "" {
					activeSkillIDs = append(activeSkillIDs, sk.Name)
				}
			}
		}
		if resumedTask != nil && resumedTask.ContextSnapshot != nil {
			if len(activeMemIDs) == 0 {
				activeMemIDs = append([]string(nil), resumedTask.ContextSnapshot.ActiveMemoryIDs...)
			}
			activeSkillIDs = append([]string(nil), resumedTask.ContextSnapshot.ActiveSkillIDs...)
		}
		var msgs []map[string]any
		if history != nil {
			msgs = history.messages
		}
		taskID := "res_" + sessionID
		if resumedTask != nil && resumedTask.TaskID != "" {
			taskID = resumedTask.TaskID
		}
		return runtimeCheckpointSnapshot{
			SessionID:            sessionID,
			TaskID:               taskID,
			WorkspaceRoot:        workspaceRoot,
			WorkspaceGeneration:  h.workspaceGeneration,
			UserGoal:             userGoal,
			SystemPrompt:         systemPrompt,
			ModelID:              runConfig.Model,
			ProviderID:           runConfig.BaseURL,
			PermissionMode:       permMode,
			AllowedTools:         allowedTools,
			ExplicitUnrestricted: explicitUnrestricted,
			TargetFiles:          pinnedTargets,
			VerifyCmd:            pinnedVerifyCmd,
			ConversationMessages: msgs,
			ActiveMemoryIDs:      activeMemIDs,
			ActiveSkillIDs:       activeSkillIDs,
			ArtifactRefs:         append([]string(nil), runArtifactOrder...),
			ExecutedToolCalls:    executedToolCalls,
			Turn:                 runTurnOffset + lastTurn,
			MaxTurns:             runConfig.MaxTurns,
			MaxTokens:            runBudgetMaxTokens,
			UsedTokens:           runUsedTokens,
			MaxRequests:          runBudgetMaxRequests,
			UsedRequests:         runUsedRequests,
			MaxCostUSD:           runBudgetMaxCostUSD,
			UsedCostUSD:          runUsedCostUSD,
			ReservedTokens:       reservedTok,
			ReservedRequests:     reservedReq,
			UnknownUsagePending:  unknownUsage,
			Status:               status,
			LastError:            lastErr,
			GoalLedger:           CloneGoalLedger(goalLedger),
		}
	}

	var researchStop ExecutionStopReason
	researchUnknownUsage, researchHeldRequests := false, 0
	researchSynthesis, observedStructuredResearch := false, false
	stalledResearchBatches := 0
	matchedResearchResources := make(map[string]struct{})
	progressGoal := ""
	researchLimit := runConfig.Timeouts.ResearchNoProgressBatches
	if researchLimit <= 0 {
		researchLimit = 3
	}
	researchPolicy := func() bool {
		_, managed := loopCtx.Value(domainAttemptContextKey{}).(*DomainAttempt)
		return !managed && !orch.LegacyMode && !orch.ShadowReplay && !usesERTBTextTransport(runConfig) &&
			!planningRequest && !planExecutionRequest && verifyCmd == "" && !contract.RequiresStateMutation &&
			!contract.RequiresDeliverableArtifact && structuredResearchGoal(goalLedger) != nil &&
			researchReceiptsReadOnly(executedToolCalls)
	}
	// 6. VÒNG LẶP REACT CHÍNH (ReAct Execution Loop)
	for {
		turn, allowed := iterationBudget.Consume()
		if !allowed {
			break
		}
		lastTurn = turn
		if !iterationWarningInjected && iterationBudget.Max() > 1 && iterationBudget.Used() >= (iterationBudget.Max()*4)/5 && iterationBudget.Used() < iterationBudget.Max() {
			iterationWarningInjected = injectIterationBudgetWarning(history, iterationBudget)
		}
		select {
		case <-loopCtx.Done():
			if researchPolicy() && observedStructuredResearch && errors.Is(loopCtx.Err(), context.DeadlineExceeded) {
				researchStop = StopResearchDeadline
				break
			}
			_ = h.saveResumableCheckpointWithSnapshot(buildCheckpointSnap(TaskStateInterrupted, loopCtx.Err().Error(), 0, 0, false))
			h.emit("status", sessionID, StatusFailed)
			return plan, loopCtx.Err()
		default:
		}

		if researchStop != "" {
			break
		}
		if researchPolicy() && observedStructuredResearch && !researchSynthesis {
			if deadline, ok := loopCtx.Deadline(); ok && time.Until(deadline) <= researchSynthesisReserve(runConfig.Timeouts) {
				researchStop = StopResearchDeadline
				break
			}
		}

		h.emit("turn_start", sessionID, map[string]any{"turn": turn})
		h.emit("status", sessionID, fmt.Sprintf("Waiting for AI response (turn %d)...", turn))
		if tl != nil {
			tl.Log("react_turn_start", map[string]any{"turn": turn, "repairCount": repairCount})
		}

		// Gọi AI Model
		callStartTime := time.Now()
		// Planning may legitimately end with a plain-text clarification, so keep
		// tool selection automatic while still requiring submit_plan for a card.
		requirePlanTool := planningRequest && (consecutiveNoToolTurns > 0 || planSubmissionFailures > 0)
		activeTurnTools := orch.DiscoverTurnTools(
			h,
			turn,
			toolSchemas,
			scopeLocked,
			planningRequest,
			hasCallerPinnedScope,
			taskAuth,
			actionScope,
			resumedPermScope,
		)
		if harnessProfile == HarnessMinimal {
			activeTurnTools = harnessProfile.startupSchemas(activeTurnTools)
		}
		// Pre-dispatch cumulative budget reservation (P11-03): NEVER reset across restarts!
		if (runBudgetMaxTokens > 0 && runUsedTokens >= runBudgetMaxTokens) ||
			(runBudgetMaxRequests > 0 && runUsedRequests >= runBudgetMaxRequests) ||
			(runBudgetMaxCostUSD > 0 && runUsedCostUSD >= runBudgetMaxCostUSD) {
			if researchPolicy() {
				researchStop = StopResearchBudget
				break
			}
			_ = h.saveResumableCheckpointWithSnapshot(buildCheckpointSnap(TaskStateBudgetExhausted, "BUDGET_EXHAUSTED", 0, 0, false))
			return nil, fmt.Errorf("BUDGET_EXHAUSTED: cumulative runtime budget exhausted (tokens=%d/%d reqs=%d/%d)", runUsedTokens, runBudgetMaxTokens, runUsedRequests, runBudgetMaxRequests)
		}
		currentTurnReceipts := BuildExecutionReceipts(executedToolCalls, h.capManager)
		hasTurnEvidence := HasCompletionEvidence(currentTurnReceipts)
		if contract.RequestedPatch != nil {
			hasTurnEvidence, _ = VerifyEvidenceAgainstContract(contract, actionScope, currentTurnReceipts)
			if hasTurnEvidence && protocolErrorRetries > 0 {
				activeTurnTools = nil
			}
		}
		reqOutputMode, orchModeSource := resolveTurnOutputMode(activeTurnTools, protocolErrorRetries, requirePlanTool, actionRequired, hasTurnEvidence, consecutiveNoToolTurns)
		if answerProtocolRecovery && !requirePlanTool {
			reqOutputMode, orchModeSource = ertb.OutputModeAuto, "orchestrator_complete_answer_recovery"
		}
		turnCtx := WithTurnOutputMode(loopCtx, reqOutputMode, orchModeSource)
		turnCtx = WithModelTurnIndex(turnCtx, turn)
		allowProseAfterDuplicate := duplicateActionNudged
		duplicateActionNudged = false
		var runtimeNotice string
		if reqOutputMode == ertb.OutputToolDirective && usesERTBTextTransport(runConfig) {
			runtimeNotice = "[TTG_RUNTIME_ORCHESTRATION_METADATA]\nOUTPUT_MODE=tool_directive. Return ONLY valid ERTB directives in this response. The first byte must be ASCII !. Do NOT emit `<turn_contract>`, introduction, promise, prose, Markdown, or fabricated tool results. Stop after the directive(s); wait for execution.\n[/TTG_RUNTIME_ORCHESTRATION_METADATA]"
		}
		evidenceReady, evidenceReason := VerifyEvidenceAgainstContract(contract, actionScope, currentTurnReceipts)
		if evidenceReady {
			runtimeNotice = fmt.Sprintf("[TTG_RUNTIME_ORCHESTRATION_METADATA]\n%s\nTool evidence is ready for synthesis, but the task is not completed. If the evidence is sufficient and fair for the user's goal, provide the final natural-language answer with concrete supported facts; otherwise request the next required tool using the active protocol. The runtime will verify the final answer separately.\n[/TTG_RUNTIME_ORCHESTRATION_METADATA]", evidenceReason)
			if len(CollectAuthoritativeVerdicts(currentTurnReceipts)) > 0 {
				runtimeNotice += "\n[HOST_AUTHORITATIVE_REPORT_NOTICE] The host will render the official authoritative findings and metrics directly from verified execution receipts above your commentary. Provide concise interpretation clearly distinguishing proposed status from host-verified status and observed differences from statistically verified improvements."
			}
		}
		if calendarWindow := explicitUserCalendarWindow(activeUserGoal); calendarWindow != "" && goalLedger.HasActiveNonConversationalGoal() && !usesERTBTextTransport(runConfig) && contract.RequestedPatch == nil {
			now := goalLedger.referenceNow()
			bounds := GoalConstraints{TimeWindow: calendarWindow}
			if g := structuredResearchGoal(goalLedger); g != nil && g.Constraints.TimeWindow == calendarWindow {
				bounds = g.Constraints
			}
			if bounds.WindowStart == "" {
				bindGoalWindow(&bounds, now, true)
			}
			if bounds.WindowStart != "" {
				runtimeNotice += fmt.Sprintf("\nHost calendar interval [%s, %s], timezone %s. Use this for the relative-date constraint, without running a clock command.", bounds.WindowStart, bounds.WindowEnd, bounds.Timezone)
			}
		}
		if contract.RequestedPatch != nil && hasTurnEvidence && len(activeTurnTools) == 0 {
			runtimeNotice += "\nThe exact requested patch is already committed and verified. This is the final answer phase. Do not emit or repeat tool directives; summarize only the verified result."
		}
		modelHistory := history
		if harnessProfile.enabled() {
			modelHistory = projectRepeatedReadResults(history, currentTurnReceipts, activeUserMsg)
		}
		currentResearch := researchPolicy()
		if currentResearch {
			modelHistory = projectResearchHistory(modelHistory, currentTurnReceipts, activeUserMsg)
			runtimeNotice += "\n" + goalLedger.RenderDynamicEnvelopeBlock()
			if researchSynthesis {
				runtimeNotice += "\nVerified research evidence is sufficient. Give a final answer from the records. Tool execution is closed."
			}
			size, estimatedInput, withinLimit := researchContextSize(modelHistory.messages, activeTurnTools, runtimeNotice, runConfig)
			h.emit("research_context_size", sessionID, map[string]any{"turn": turn, "projected_bytes": size})
			if !withinLimit {
				researchStop = StopResearchContext
				break
			}
			if runBudgetMaxTokens > 0 && estimatedInput+researchOutputAllowance(runConfig) > runBudgetMaxTokens-runUsedTokens {
				researchStop = StopResearchBudget
				break
			}
			turnCtx = context.WithValue(turnCtx, researchContextGuardKey{}, true)
		}
		preCallReservedReq := 0
		if runBudgetMaxRequests > 0 {
			preCallReservedReq = 1
			if resErr := h.saveResumableCheckpointWithSnapshot(buildCheckpointSnap(TaskStateResuming, "", 0, preCallReservedReq, false)); resErr != nil {
				return nil, resErr
			}
		}
		var parsedOutput *ParsedModelOutput
		recoveredConfig := runConfig
		var callErr error
		phase := "model_call"
		if turn == 1 && contract.RequestedPatch != nil && !planningRequest && IsERTBCanaryEnabled(runConfig) {
			// The user supplied a complete operation; never ask a model to rewrite its bytes.
			parsedOutput = &ParsedModelOutput{ERTBWire: ExtractCleanERTBWireBlock(activeUserGoal), FinishReason: "stop", ResolvedOutputMode: ertb.OutputToolDirective.String(), GatewayModeSource: "validated_user_wire"}
			phase = "validated_user_wire"
			h.emit("execution_source", sessionID, "validated_user_wire")
		} else {
			requireNativeCall := shouldRequireNativeToolChoice(
				runConfig.ERTBToolTransport,
				reqOutputMode,
				requirePlanTool,
				actionRequired,
				hasTurnEvidence,
				evidenceReady,
				allowProseAfterDuplicate,
			)
			if len(activeTurnTools) == 0 || (currentResearch && researchSynthesis) {
				requireNativeCall = false
			}
			cancelTurn := func() {}
			if currentResearch && observedStructuredResearch && !researchSynthesis {
				if deadline, ok := loopCtx.Deadline(); ok {
					turnCtx, cancelTurn = context.WithDeadline(turnCtx, deadline.Add(-researchSynthesisReserve(runConfig.Timeouts)))
				}
			}
			parsedOutput, recoveredConfig, callErr = orch.ExecuteModelTurn(turnCtx, h, turn, sessionID, modelHistory, activeTurnTools, requireNativeCall, runConfig, runtimeNotice)
			cancelTurn()
		}
		runConfig = recoveredConfig
		if callErr == nil && loopCtx.Err() != nil {
			callErr = loopCtx.Err()
		}
		if parsedOutput != nil && phase == "model_call" {
			runUsedRequests++
			if parsedOutput.Usage != nil {
				turnTokens := parsedOutput.Usage.TotalTokens
				if turnTokens <= 0 {
					turnTokens = parsedOutput.Usage.PromptTokens + parsedOutput.Usage.CompletionTokens + parsedOutput.Usage.ReasoningTokens
				}
				if turnTokens > 0 {
					runUsedTokens += turnTokens
				}
			}
		}
		callDurationSec := int(time.Since(callStartTime).Seconds())
		if callDurationSec < 1 {
			callDurationSec = 1
		}
		modelMs := time.Since(callStartTime).Milliseconds()
		h.emit("latency_phase", sessionID, map[string]any{
			"phase":       phase,
			"turn":        turn,
			"duration_ms": modelMs,
			"model":       runConfig.Model,
		})
		if callErr != nil {
			var contextLimit *researchContextLimitError
			if errors.As(callErr, &contextLimit) {
				researchStop = StopResearchContext
				// A provider recovery attempt may have run before this preflight.
				researchUnknownUsage = contextLimit.previousDispatch
				if researchUnknownUsage {
					researchHeldRequests = preCallReservedReq
				}
				break
			}
			isUserCancelled := errors.Is(ctx.Err(), context.Canceled) ||
				errors.Is(loopCtx.Err(), context.Canceled) ||
				errors.Is(callErr, context.Canceled) ||
				classifyModelError(callErr).cancelled
			isDeadlineExceeded := !isUserCancelled && (errors.Is(ctx.Err(), context.DeadlineExceeded) ||
				errors.Is(loopCtx.Err(), context.DeadlineExceeded) ||
				errors.Is(callErr, context.DeadlineExceeded))
			if isDeadlineExceeded && currentResearch && observedStructuredResearch {
				researchStop = StopResearchDeadline
				researchUnknownUsage = parsedOutput == nil
				if researchUnknownUsage {
					researchHeldRequests = preCallReservedReq
				}
				break
			}
			if isUserCancelled || isDeadlineExceeded {
				reason := "cancelled_by_user"
				if isDeadlineExceeded {
					reason = "deadline_exceeded"
					h.emit("error", sessionID, fmt.Sprintf("Quá thời gian chờ (Deadline Exceeded): %v", callErr))
				}
				if tl != nil {
					tl.Log("react_turn_aborted", map[string]any{"turn": turn, "reason": reason, "error": callErr.Error()})
				}
				unknownInFlight := preCallReservedReq > 0 && parsedOutput == nil
				_ = h.saveResumableCheckpointWithSnapshot(buildCheckpointSnap(TaskStateInterrupted, callErr.Error(), 0, 0, unknownInFlight))
				h.emit("status", sessionID, StatusFailed)
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				if loopCtx.Err() != nil {
					return nil, loopCtx.Err()
				}
				return nil, callErr
			}
			if consecutiveNoToolTurns > 0 &&
				lastVerifiedCandidateRequestID == requestID &&
				strings.TrimSpace(lastVerifiedCandidateAnswer) != "" &&
				!haltedUncertain &&
				(!planExecutionRequest || plan.CurrentStep >= len(plan.Steps)) &&
				HasCompletionEvidence(currentTurnReceipts) {
				if okContract, _ := VerifyCompletionAgainstContract(contract, actionScope, currentTurnReceipts, lastVerifiedCandidateAnswer); okContract {
					logger.Log("WARN", "ReAct", fmt.Sprintf("Provider failed on continuation turn (%v); preserving contract-verified candidate answer for request %s.", callErr, requestID))
					finalAnswer = lastVerifiedCandidateAnswer
					naturalCompletion = true
					break
				}
			}
			if strings.Contains(callErr.Error(), "NATIVE_TOOL_CALL_REQUIRED") && len(executedToolCalls) > 0 && !haltedUncertain {
				okSum, sumBlockReason := canAttemptCompletionSummaryRecovery(
					contract,
					actionScope,
					executedToolCalls,
					currentTurnReceipts,
					haltedUncertain,
					planExecutionRequest,
					plan,
					h.sessions.todoItems(sessionID),
				)
				if okSum && !orch.ShadowReplay {
					sumHistory := &ContextHistory{messages: append([]map[string]any(nil), history.messages...)}
					sumHistory.Add(map[string]any{
						"role":    "user",
						"content": "Textual `!call` directives are not allowed in native mode. Summarize ONLY the verified tool results already recorded in this session without invoking any tools or claiming unexecuted actions.",
					})
					if sumOut, _, sumErr := h.callModelWithRecoveryRoute(loopCtx, sessionID, sumHistory, nil, false, runConfig); sumErr == nil && sumOut != nil {
						if cleaned := strings.TrimSpace(stripERTBCallLinesFromChatText(sumOut.ContentText)); cleaned != "" {
							if okContract, _ := VerifyCompletionAgainstContract(contract, actionScope, currentTurnReceipts, cleaned); okContract {
								finalAnswer = cleaned
								naturalCompletion = true
								break
							}
						}
					}
				} else {
					incompleteRecoveryReason = sumBlockReason
					if lastTurn >= runConfig.MaxTurns {
						turnBudgetExhausted = true
					}
					cpState := TaskStateInterrupted
					if turnBudgetExhausted {
						cpState = TaskStateBudgetExhausted
					}
					_ = h.saveResumableCheckpointWithSnapshot(buildCheckpointSnap(cpState, "INCOMPLETE_SUMMARY_RECOVERY_BLOCKED:"+sumBlockReason, 0, 0, false))
					finalAnswer = fmt.Sprintf("Task incomplete (%s): native tool call required and completion obligations are not satisfied; refusing unverified completion summary.", sumBlockReason)
					hasCallError = true
					h.emit("error", sessionID, finalAnswer)
					h.emit("status", sessionID, StatusFailed)
					break
				}
			}
			if turn < runConfig.MaxTurns && (strings.Contains(callErr.Error(), "remained truncated after retry") || strings.Contains(callErr.Error(), "exceeded the output limit")) {
				if runConfig.AdaptiveMaxOutputCeiling > runConfig.MaxOutputTokens {
					prevLim := runConfig.MaxOutputTokens
					scaled := prevLim * 2
					if scaled > runConfig.AdaptiveMaxOutputCeiling {
						scaled = runConfig.AdaptiveMaxOutputCeiling
					}
					runConfig.MaxOutputTokens = scaled
					adaptiveTokenScaled = true
					if strings.EqualFold(runConfig.ReasoningEffort, "high") {
						runConfig.ReasoningEffort = "low"
					}
					h.emit("adaptive_token_budget", sessionID, map[string]any{
						"turn":           turn,
						"previous_limit": prevLim,
						"new_limit":      scaled,
						"ceiling":        runConfig.AdaptiveMaxOutputCeiling,
						"trigger":        "stream_truncation",
					})
					continue
				}
				if applyEscalationRoute("stream_truncation_escalation") {
					continue
				}
			}
			errStr := fmt.Sprintf("Lỗi gọi Model AI: %v", callErr)
			if currentImageCount > 0 {
				errStr = fmt.Sprintf("Lỗi xử lý ảnh cho model đang chọn %q: %v", runConfig.Model, callErr)
			}
			var apiErr *ProviderError
			if errors.As(callErr, &apiErr) {
				stopReason := "PROVIDER_REQUEST_FAILED"
				if geminiSchemaRejection(apiErr) != nil {
					stopReason = "PROVIDER_TOOL_SCHEMA_REJECTED"
				}
				providerFailure = &ProviderFailureDetails{
					Provider: apiErr.Provider, HTTPStatus: apiErr.HTTPStatus,
					Reason: apiErr.ProviderStatus, Message: compactText(redactWireSecrets(apiErr.Message), 1200), StopReason: stopReason,
				}
				errStr = "Nhà cung cấp mô hình từ chối yêu cầu. Tác vụ chưa hoàn tất."
				if stopReason == "PROVIDER_TOOL_SCHEMA_REJECTED" {
					errStr = "Nhà cung cấp mô hình từ chối cấu hình công cụ. Tác vụ chưa hoàn tất."
				}
				h.emit("provider_failure", sessionID, providerFailure)
			}
			h.emit("error", sessionID, errStr)
			h.emit("status", sessionID, StatusFailed)
			finalAnswer = errStr
			hasCallError = true
			break
		}
		if currentResearch && researchSynthesis && parsedOutput != nil {
			finalAnswer = renderAuthoritativeGoalDeliverable(structuredResearchGoal(goalLedger), BuildHostStructuredEvidenceLedger(currentTurnReceipts), activeUserGoal, "")
			naturalCompletion = true
			break
		}
		// Enforce 4-Tier Authorization:
		//   EffectiveExecutionScope = NarrowActionScopeByProposal(TrustedTaskScope, proposal)
		// Model proposals NEVER narrow raw hostCeiling on an ungranted task; upgrading TrustedTaskScope
		// requires a verifiable host grant or a one-shot approval from a wired TaskAuthorizationHandler.
		if parsedOutput != nil {
			proposal, contractStatus, contractIssue := InspectTurnExecutionProposal(parsedOutput)
			switch contractStatus {
			case TurnContractValid:
				if turn1Proposal == nil {
					propCopy := cloneTurnProposal(proposal)
					turn1Proposal = &propCopy
				}
				if !scopeLocked {
					extraCaps := MissingProposedCapabilities(taskAuth.TrustedTaskScope, taskAuth.HostCeiling, proposal)
					if len(extraCaps) > 0 && taskAuth.AllowInteractiveUpgrade && !hasCallerPinnedScope {
						approved, newlyGranted, authErr := permNegotiator.NegotiateCapabilities(loopCtx, h, &taskAuth, TaskAuthorizationRequest{
							SessionID:             sessionID,
							RequestID:             requestID,
							PermissionMode:        h.GetPermissionMode(),
							WorkspaceRoot:         workspaceRoot,
							ProposedExpectation:   proposal.Expectation,
							RequestedCapabilities: extraCaps,
							RequestedTargets:      proposal.TargetFiles,
						})
						if authErr == nil && approved && len(newlyGranted) > 0 {
							hasExplicitTaskAuth = true
						}
					}
					if proposal.Expectation == ExpectationStructuredPlan || strings.EqualFold(strings.TrimSpace(h.GetPermissionMode()), "plan") || hasCallerPinnedScope || permNegotiator.IsRevoked() {
						taskAuth.AllowInteractiveUpgrade = false
					}
					actionScope = NarrowActionScopeByProposal(taskAuth.TrustedTaskScope, proposal)
					actionScope.SessionID = sessionID
					actionScope.RequestID = requestID
					if contract.RequestedPatch != nil {
						actionScope.RequestedPatch = contract.RequestedPatch
					}
					contract = RefineCompletionContractByProposal(contract, proposal, actionScope)
					goalLedger = ReconcileGoalLedgerTurn(goalLedger, GoalReconcileInput{
						SessionID:         sessionID,
						TurnUserText:      activeUserGoal,
						Proposal:          &proposal,
						Contract:          contract,
						EffectiveScope:    actionScope,
						ExecutedToolCount: len(executedToolCalls),
						IsResume:          resumedTask != nil,
					})
					if proposal.GoalCategory != GoalCategoryConversational {
						contract = goalLedger.SyncToCompletionContract(contract, actionScope)
					}
					if contract.RequiresAction {
						actionRequired = true
					}
					if proposal.Expectation == ExpectationStructuredPlan {
						planningRequest = true
						loopCtx = context.WithValue(loopCtx, planOnlyContextKey{}, true)
					}
					if !actionScope.HasCapability(CapAgentDelegation) {
						contract.requireIDEDelegation = false
					}
					h.setSessionScratchOnlyWrites(sessionID, !assistantSession && actionScope.HasCapability(CapScratchWrite) && !actionScope.HasCapability(CapProjectWrite))
					loopCtx = WithParentGoalLedger(WithInheritedCompletionContract(WithActionScope(WithRequestID(loopCtx, requestID), actionScope), contract), goalLedger)
					taskProgress.UpdateScope(actionScope)
					if history.compactionState != nil && goalLedger.HasActiveNonConversationalGoal() {
						history.compactionState.SyncGoalLedger(goalLedger)
					}
					scopeLocked = true
				} else if turn == 1 && hasExplicitTaskAuth && contract.RequestedPatch == nil {
					if !hasCallerPinnedScope {
						actionScope = NarrowActionScopeByProposal(taskAuth.TrustedTaskScope, proposal)
						actionScope.SessionID = sessionID
						actionScope.RequestID = requestID
						contract = RefineCompletionContractByProposal(contract, proposal, actionScope)
						goalLedger = ReconcileGoalLedgerTurn(goalLedger, GoalReconcileInput{
							SessionID:         sessionID,
							TurnUserText:      activeUserGoal,
							Proposal:          &proposal,
							Contract:          contract,
							EffectiveScope:    actionScope,
							ExecutedToolCount: len(executedToolCalls),
							IsResume:          resumedTask != nil,
						})
						contract = goalLedger.SyncToCompletionContract(contract, actionScope)
						h.setSessionScratchOnlyWrites(sessionID, !assistantSession && actionScope.HasCapability(CapScratchWrite) && !actionScope.HasCapability(CapProjectWrite))
						loopCtx = WithParentGoalLedger(WithInheritedCompletionContract(WithActionScope(WithRequestID(loopCtx, requestID), actionScope), contract), goalLedger)
						taskProgress.UpdateScope(actionScope)
					} else {
						goalLedger = ReconcileGoalLedgerTurn(goalLedger, GoalReconcileInput{
							SessionID:         sessionID,
							TurnUserText:      activeUserGoal,
							Proposal:          &proposal,
							Contract:          contract,
							EffectiveScope:    actionScope,
							ExecutedToolCount: len(executedToolCalls),
							IsResume:          resumedTask != nil,
						})
						contract = goalLedger.SyncToCompletionContract(contract, actionScope)
						loopCtx = WithParentGoalLedger(WithInheritedCompletionContract(loopCtx, contract), goalLedger)
					}
					if history.compactionState != nil && goalLedger.HasActiveNonConversationalGoal() {
						history.compactionState.SyncGoalLedger(goalLedger)
					}
				} else {
					// Turn 2+ capability negotiation (D05 closure): if the model discovers additional
					// capabilities within HostCeiling after inspecting workspace/tools, negotiate
					// strictly through the host TaskAuthorizationHandler without ever self-escalating.
					if !planningRequest && !hasCallerPinnedScope && taskAuth.AllowInteractiveUpgrade && !permNegotiator.IsRevoked() {
						extraCaps := MissingProposedCapabilities(actionScope, taskAuth.HostCeiling, proposal)
						if len(extraCaps) > 0 {
							approved, newlyGranted, authErr := permNegotiator.NegotiateCapabilities(loopCtx, h, &taskAuth, TaskAuthorizationRequest{
								SessionID:             sessionID,
								RequestID:             requestID,
								PermissionMode:        h.GetPermissionMode(),
								WorkspaceRoot:         workspaceRoot,
								ProposedExpectation:   proposal.Expectation,
								RequestedCapabilities: extraCaps,
								RequestedTargets:      proposal.TargetFiles,
							})
							if authErr == nil && approved && len(newlyGranted) > 0 {
								actionScope = applyNegotiatedCapabilitiesToScope(actionScope, taskAuth.TrustedTaskScope, taskAuth.HostCeiling, newlyGranted)
								actionScope.SessionID = sessionID
								actionScope.RequestID = requestID
								hasExplicitTaskAuth = true
								contract = RefineCompletionContractByProposal(contract, proposal, actionScope)
								h.setSessionScratchOnlyWrites(sessionID, !assistantSession && actionScope.HasCapability(CapScratchWrite) && !actionScope.HasCapability(CapProjectWrite))
								taskProgress.UpdateScope(actionScope)
							}
						}
					}
					// Reconcile GoalLedger constraints without ever bypassing HostCeiling.
					goalLedger = ReconcileGoalLedgerTurn(goalLedger, GoalReconcileInput{
						SessionID:         sessionID,
						TurnUserText:      activeUserGoal,
						Proposal:          &proposal,
						Contract:          contract,
						EffectiveScope:    actionScope,
						ExecutedToolCount: len(executedToolCalls),
						IsResume:          resumedTask != nil,
					})
					if proposal.GoalCategory != GoalCategoryConversational {
						contract = goalLedger.SyncToCompletionContract(contract, actionScope)
					}
					loopCtx = WithParentGoalLedger(WithInheritedCompletionContract(WithActionScope(WithRequestID(loopCtx, requestID), actionScope), contract), goalLedger)
					if history.compactionState != nil && goalLedger.HasActiveNonConversationalGoal() {
						history.compactionState.SyncGoalLedger(goalLedger)
					}
				}
			case TurnContractMalformed, TurnContractConflicting:
				logger.Log("WARN", "ScopeAuth", fmt.Sprintf("Fail-closed on %s <turn_contract> in session %s: %s", contractStatus, sessionID, contractIssue))
				taskAuth.AllowInteractiveUpgrade = false
				if !scopeLocked {
					actionScope = NarrowActionScopeByProposal(taskAuth.TrustedTaskScope, TurnExecutionProposal{
						Expectation:  ExpectationInspectionReport,
						Capabilities: []ActionCapability{CapProjectRead},
					})
					actionScope.Source = taskAuth.TrustedTaskScope.Source + "/turn_contract_" + string(contractStatus) + "_readonly"
					actionScope.SessionID = sessionID
					actionScope.RequestID = requestID
					loopCtx = WithActionScope(WithRequestID(loopCtx, requestID), actionScope)
					taskProgress.UpdateScope(actionScope)
					scopeLocked = true
				} else if turn == 1 && hasExplicitTaskAuth && contract.RequestedPatch == nil {
					if _, hasCallerSc := ctx.Value(actionScopeContextKey{}).(ActionScope); !hasCallerSc {
						actionScope = NarrowActionScopeByProposal(taskAuth.TrustedTaskScope, TurnExecutionProposal{
							Expectation:  ExpectationInspectionReport,
							Capabilities: []ActionCapability{CapProjectRead},
						})
						actionScope.Source = taskAuth.TrustedTaskScope.Source + "/turn_contract_" + string(contractStatus) + "_readonly"
						actionScope.SessionID = sessionID
						actionScope.RequestID = requestID
						h.setSessionScratchOnlyWrites(sessionID, false)
						loopCtx = WithActionScope(WithRequestID(loopCtx, requestID), actionScope)
						taskProgress.UpdateScope(actionScope)
					}
				}
			case TurnContractAbsent:
				if planningRequest || strings.EqualFold(strings.TrimSpace(h.GetPermissionMode()), "plan") || hasCallerPinnedScope || permNegotiator.IsRevoked() {
					taskAuth.AllowInteractiveUpgrade = false
				}
				if !scopeLocked {
					scopeLocked = true
				}
			}
		}
		if parsedOutput != nil && parsedOutput.TurnProposal != nil && turn1Proposal == nil {
			propCopy := *parsedOutput.TurnProposal
			turn1Proposal = &propCopy
		}
		// Phát hiện và stream suy nghĩ (<think>...)
		if parsedOutput != nil && parsedOutput.ThinkingText != "" {
			cleanTh := strings.TrimSpace(parsedOutput.ThinkingText)
			if cleanTh != "" {
				thinkingHistory = append(thinkingHistory, cleanTh)
				finalThinking = strings.Join(thinkingHistory, "\n\n---\n\n")
				h.emit("thought", sessionID, map[string]any{
					"text":    cleanTh,
					"seconds": callDurationSec,
				})
				if tl != nil {
					tl.Log("thinking", cleanTh)
				}
			}
		}

		if text := strings.TrimSpace(StripERTBWireBlocksFromChatText(parsedOutput.ContentText)); text != "" {
			latestAssistantText = text
			if len(parsedOutput.ToolCalls) == 0 &&
				strings.TrimSpace(parsedOutput.ProtocolError) == "" &&
				!haltedUncertain &&
				(!planExecutionRequest || plan.CurrentStep >= len(plan.Steps)) &&
				HasCompletionEvidence(currentTurnReceipts) {
				if okContract, _ := VerifyCompletionAgainstContract(contract, actionScope, currentTurnReceipts, text); okContract && !IsHaltedUncertainReason(text) {
					lastVerifiedCandidateAnswer = text
					lastVerifiedCandidateRequestID = requestID
				}
			}
		}

		// Kiểm tra chỉ dẫn tức thời từ người dùng
		if steers := h.sessions.lifecycle.takeSteers(sessionID); len(steers) > 0 {
			for _, st := range steers {
				history.Add(map[string]any{
					"role":    "user",
					"content": fmt.Sprintf("[Out-of-band user steer]: %s", st),
				})
			}
		}

		if parsedOutput.FinishReason == "length" {
			if turn >= runConfig.MaxTurns {
				hasCallError = true
				finalAnswer = "The model output was truncated at the turn limit. No incomplete tool call was executed."
				break
			}
			if runConfig.AdaptiveMaxOutputCeiling > runConfig.MaxOutputTokens {
				prevLim := runConfig.MaxOutputTokens
				scaled := prevLim * 2
				if scaled > runConfig.AdaptiveMaxOutputCeiling {
					scaled = runConfig.AdaptiveMaxOutputCeiling
				}
				runConfig.MaxOutputTokens = scaled
				adaptiveTokenScaled = true
				h.emit("adaptive_token_budget", sessionID, map[string]any{
					"turn":           turn,
					"previous_limit": prevLim,
					"new_limit":      scaled,
					"ceiling":        runConfig.AdaptiveMaxOutputCeiling,
					"trigger":        "finish_reason_length",
				})
			} else if !modelEscalated {
				_ = applyEscalationRoute("output_limit_continuation")
			}
			if strings.EqualFold(runConfig.ReasoningEffort, "high") {
				runConfig.ReasoningEffort = "low"
			}
			if text := strings.TrimSpace(parsedOutput.ContentText); text != "" {
				truncatedResponseParts = append(truncatedResponseParts, text)
			}
			h.emit("response_retracted", sessionID, map[string]any{"turn": turn, "reason": "output_limit_continuation"})
			logger.Log("INFO", "ReAct", "Model output reached the token limit; continuing before executing any tool call.")
			h.emit("status", sessionID, "Continuing the response after the output limit...")
			history.Add(map[string]any{"role": "assistant", "content": parsedOutput.ContentText})
			history.Add(map[string]any{
				"role":    "user",
				"content": "Continue from where the output was cut off. Finish any tool-call payload completely before requesting execution.",
			})
			continue
		}

		if currentImageCount > 0 && parsedOutput != nil && strings.TrimSpace(parsedOutput.ContentText) == "" && len(parsedOutput.ToolCalls) == 0 {
			if emptyTurnRecoveryCount < 2 {
				emptyTurnRecoveryCount++
				logger.Log("INFO", "ReAct", fmt.Sprintf("Model returned empty content on image turn (attempt %d/2); applying TTG OmniCore recovery ladder.", emptyTurnRecoveryCount))
				h.emit("status", sessionID, fmt.Sprintf("Retrying empty response from model (%d/2)...", emptyTurnRecoveryCount))
				nudge := "The image was received. Please inspect the image and provide your analysis or execute the appropriate tool."
				if strings.TrimSpace(parsedOutput.ThinkingText) != "" {
					nudge = "Based on your thinking above, please provide your response or call the required tool."
				}
				history.Add(map[string]any{"role": "assistant", "content": parsedOutput.ContentText})
				history.Add(map[string]any{"role": "user", "content": nudge})
				continue
			}
			message := fmt.Sprintf("Model %q không trả câu trả lời hoặc tool call hiển thị được.", runConfig.Model)
			if imageVisionKnown && imageVisionSupported {
				message += " Model này được đánh dấu hỗ trợ ảnh trong Cài đặt; kiểm tra provider/relay hoặc phản hồi rỗng từ endpoint."
			} else {
				message += " IDE chưa xác nhận được model hỗ trợ ảnh; endpoint có thể không chuyển tiếp ảnh hoặc đã trả nội dung rỗng."
			}
			if strings.TrimSpace(parsedOutput.ThinkingText) != "" {
				message += " Provider chỉ trả reasoning, không có nội dung người dùng hoặc tool call."
			}
			h.emit("error", sessionID, message)
			h.emit("status", sessionID, StatusFailed)
			finalAnswer = message
			hasCallError = true
			break
		}

		// ====================================================================
		// [CHÚ THÍCH NÂNG CẤP ERTB] Điểm nối thực thi trực tiếp ERTB-Ultra Unified Canary (`hanesstool`)
		// trong vòng lặp ReAct dùng chung cho cả Coding Agent (IDE/Vibe) và Trợ lý (Assistant/OmniCore):
		//   - Nếu phản hồi của AI chứa khối lệnh ERTB (`!delta`, `!patch`, `!graph`) khi chưa có Native ToolCalls,
		//     `tryExecuteERTBLegacyCanaryTrusted` sẽ kiểm tra Go AST `EXPECT`, mã băm `#hash`, chống thoát Symlink,
		//     khóa liên tiến trình `.ertb.lock` có Heartbeat, ghi file tạm duy nhất + `fsync` + `os.Rename`.
		//   - Nếu ghi đĩa nguyên tử thành công: phát sự kiện `tool_start`/`tool_end` lên giao diện UI,
		//     lưu lịch sử `executedToolCalls` và tiếp tục vòng lặp ReAct.
		//   - Nếu phát hiện xung đột (user vừa sửa file hoặc sai `EXPECT`): chặn Fail-Closed (không chạy lặp Native)
		//     và báo cho AI đọc lại file bằng `read_file`.
		// ====================================================================
		if len(parsedOutput.ToolCalls) == 0 && !planningRequest && IsERTBCanaryEnabled(runConfig) && ExtractCleanERTBWireBlock(parsedOutput.ERTBWire) != "" {
			cleanWire := ExtractCleanERTBWireBlock(parsedOutput.ERTBWire)
			if err := enforceDomainAuthority(loopCtx, workspaceRoot, runConfig.SessionDir, sessionID, requestID); err != nil {
				return nil, err
			}
			if _, controlled := loopCtx.Value(domainAttemptContextKey{}).(*DomainAttempt); controlled {
				return nil, fmt.Errorf("UNSUPPORTED_DOMAIN_EFFECT: raw ERTB checkpoint handoff is not implemented")
			}
			if err := checkDomainAttemptScope(loopCtx, workspaceRoot, sessionID, requestID); err != nil {
				return nil, err
			}
			canaryTel := h.executeApprovedRawMutation(loopCtx, runConfig, workspaceRoot, sessionID, requestID, cleanWire, actionScope)
			h.emit("ertb_canary", sessionID, canaryTel)
			if strings.HasPrefix(canaryTel.AbortReason, "RAW_APPROVAL_") {
				return nil, fmt.Errorf("%s", canaryTel.AbortReason)
			}
			if canaryTel.CanaryActive && !canaryTel.FellBackToNative {
				// A raw commit changes the file state; an abort can reveal an external edit.
				// Both require fresh observations, just like native mutation tools.
				invalidateInspectionKeys(executedKeys)
				loopDetector.reset()
				history.Add(map[string]any{
					"role":    "assistant",
					"content": cleanWire,
				})
				if canaryTel.DiskCommitSucceeded {
					var summaryLines []string
					for _, tc := range canaryTel.CompiledCalls {
						EnrichToolCallMetadata(&tc)
						if tc.Arguments == nil {
							tc.Arguments = make(map[string]any)
						}
						tc.Arguments["ertb_raw_wire"] = cleanWire
						targetPath := extractPathArg(tc.Arguments)
						tc.Result = fmt.Sprintf("[ERTB-Ultra Unified Atomic Commit] Đã cập nhật nguyên tử file %q (Capabilities=%v, Phase=%s)", targetPath, canaryTel.UsedCapabilities, canaryTel.CommitPhase)
						meta := capabilities.ExecutionProfile(loopCtx, sessionID, "ertb_raw")
						meta.RequestID = requestID
						meta.OperationID = canaryTel.TransactionID
						meta.AttemptID = canaryTel.AttemptID
						tc.hostExecution = &meta
						tc.hostHandlerSuccess = true
						tc.hostOutcome = capabilities.OutcomeCommitted
						tc.hostEvidence = &capabilities.ToolEvidence{WorkspaceRoot: workspaceRoot, Files: canaryTel.VerifiedFileSHA256}
						rec := BuildExecutionReceipt(tc, h.capManager)
						if digest := canaryTel.VerifiedFileSHA256[scopeTargetPath(workspaceRoot, targetPath)]; digest != "" {
							rec.Metadata["postcondition_sha256"] = digest
							rec.Metadata["transaction_id"] = canaryTel.TransactionID
							rec.Metadata["before_sha256"] = canaryTel.BeforeFileSHA256[scopeTargetPath(workspaceRoot, targetPath)]
						}
						tc.Receipt = &rec
						h.emit("tool_start", sessionID, tc)
						h.emit("tool_end", sessionID, tc)
						if targetPath != "" {
							resolved := h.resolveSessionArtifactPath(sessionID, targetPath, tc.Result)
							h.sessions.recordTouchedFile(sessionID, resolved)
						}
						executedToolCalls = append(executedToolCalls, tc)
						summaryLines = append(summaryLines, tc.Result)
					}
					history.Add(map[string]any{
						"role":    "user",
						"content": "[ERTB-Ultra Unified Tool Result]:\n" + strings.Join(summaryLines, "\n"),
					})
					consecutiveNoToolTurns = 0
					continue
				}
				// Trường hợp Fail-Closed (xung đột EXPECT/#hash, bị chặn bởi ActionScope, hoặc lỗi giữa giao dịch đã rollback):
				if canaryTel.CommitPhase == hanesstool.CommitPhaseMidTxUnknownConflict {
					hasCallError, haltedUncertain = true, true
					finalAnswer = "Đã dừng tự động: UNKNOWN_OUTCOME trong giao dịch ERTB. Không xác định chắc chắn kết quả ghi/rollback; không thực thi lại hoặc chạy bước phụ thuộc. " + canaryTel.AbortReason
					break
				}
				if strings.Contains(canaryTel.AbortReason, "ACTION_OUT_OF_SCOPE") ||
					strings.Contains(canaryTel.AbortReason, "TARGET_OUT_OF_SCOPE") ||
					strings.Contains(canaryTel.AbortReason, "ACTION_SCOPE_EXPIRED") ||
					strings.Contains(canaryTel.AbortReason, "APPROVAL_REQUIRED") {
					scopeCode := "ACTION_OUT_OF_SCOPE"
					if strings.Contains(canaryTel.AbortReason, "TARGET_OUT_OF_SCOPE") {
						scopeCode = "TARGET_OUT_OF_SCOPE"
					} else if strings.Contains(canaryTel.AbortReason, "ACTION_SCOPE_EXPIRED") {
						scopeCode = "ACTION_SCOPE_EXPIRED"
					} else if strings.Contains(canaryTel.AbortReason, "APPROVAL_REQUIRED") {
						scopeCode = "APPROVAL_REQUIRED"
					}
					pe := ertb.FormatERTBProtocolError(scopeCode, "edit_file", canaryTel.AbortReason)
					blockedCall := ToolCall{
						ID:      fmt.Sprintf("ertb_scope_%d", turn),
						Name:    "edit_file",
						IsError: true,
						Result:  pe.FormattedMessage,
						hostExecution: &capabilities.OperationExecutionMeta{
							TaskID:    sessionID,
							RequestID: requestID,
							Origin:    "scope_gate",
						},
					}
					executedToolCalls = append(executedToolCalls, blockedCall)
					parsedOutput.ERTBWire = ""
					parsedOutput.ProtocolErrors = append(parsedOutput.ProtocolErrors, pe)
					if strings.TrimSpace(parsedOutput.ProtocolError) == "" {
						parsedOutput.ProtocolError = pe.FormattedMessage
					} else {
						parsedOutput.ProtocolError += "\n\n" + pe.FormattedMessage
					}
				} else {
					// Tuyệt đối không tự động fallback sang Native JSON để bảo vệ code người dùng.
					abortMsg := fmt.Sprintf("[ERTB-Ultra Unified Fail-Closed Abort (Phase=%s)]: %s. Read the latest file contents with read_file before editing.", canaryTel.CommitPhase, canaryTel.AbortReason)
					h.emit("status", sessionID, abortMsg)
					history.Add(map[string]any{
						"role":    "user",
						"content": abortMsg,
					})
					consecutiveNoToolTurns = 0
					continue
				}
			}
		}

		// Bước ValidatingToolBatch (Registry + Schema Validator + ActionScope Authorization):
		// Xác thực toàn bộ batch công cụ với Capability Registry, JSON Schema và ActionScope trước khi thực thi bất kỳ công cụ nào.
		if len(parsedOutput.ToolCalls) > 0 {
			// Phase: Authorize — Turn 2+ Tool-Driven Permission Negotiation via OrchestratorV2
			// (strictly inside HostCeiling, preserving all grant restrictions).
			if updatedScope, negotiated, _ := orch.AuthorizeBatchForExecution(
				loopCtx, h, turn, workspaceRoot, parsedOutput.ToolCalls, &taskAuth, actionScope, planningRequest, hasCallerPinnedScope,
			); negotiated {
				actionScope = updatedScope
				hasExplicitTaskAuth = true
				h.setSessionScratchOnlyWrites(sessionID, !assistantSession && actionScope.HasCapability(CapScratchWrite) && !actionScope.HasCapability(CapProjectWrite))
				loopCtx = WithParentGoalLedger(WithInheritedCompletionContract(WithActionScope(WithRequestID(loopCtx, requestID), actionScope), contract), goalLedger)
				taskProgress.UpdateScope(actionScope)
			}
			if batchPE := h.validateToolBatchBeforeExecution(sessionID, actionScope, parsedOutput.ToolCalls); batchPE != nil {
				isScopeRejection := strings.Contains(batchPE.FormattedMessage, "ACTION_OUT_OF_SCOPE") || strings.Contains(batchPE.FormattedMessage, "TARGET_OUT_OF_SCOPE") || strings.Contains(batchPE.FormattedMessage, "ACTION_SCOPE_EXPIRED")
				if runConfig.CompactFailureCapsules {
					batchPE.FormattedMessage = batchPE.CompactFailureCapsule()
				}
				for _, rejected := range parsedOutput.ToolCalls {
					effs := capabilities.ResolveToolCallEffects(h.capManager, rejected.Name, rejected.Arguments)
					// Only record unresolvedWriteAttempts when the write was actually authorized by ActionScope;
					// out-of-scope write attempts in read-only turns must NEVER force a future write!
					if !isScopeRejection && actionScope.AllowsEffects(effs) && receiptHasEffect(effs, EffectFileWrite) {
						contract.unresolvedWriteAttempts = append(contract.unresolvedWriteAttempts, writeAttemptEvidence{target: extractPathArg(rejected.Arguments), receiptOffset: len(BuildExecutionReceipts(executedToolCalls, h.capManager))})
					}
					if isScopeRejection {
						blockedCall := rejected
						blockedCall.IsError = true
						blockedCall.Result = batchPE.FormattedMessage
						blockedCall.hostOutcome = capabilities.OutcomeNoEffect
						blockedCall.hostExecution = &capabilities.OperationExecutionMeta{
							TaskID:    sessionID,
							RequestID: requestID,
							Origin:    "scope_gate",
						}
						executedToolCalls = append(executedToolCalls, blockedCall)
					}
				}
				parsedOutput.ToolCalls = nil
				parsedOutput.ProtocolErrors = append(parsedOutput.ProtocolErrors, *batchPE)
				if strings.TrimSpace(parsedOutput.ProtocolError) == "" {
					parsedOutput.ProtocolError = batchPE.FormattedMessage
				} else {
					parsedOutput.ProtocolError += "\n\n" + batchPE.FormattedMessage
				}
			}
		}

		// AI không gọi thêm tool nào -> Kết thúc ReAct loop tự nhiên
		if len(parsedOutput.ToolCalls) == 0 {
			if steers := h.sessions.lifecycle.takeSteers(sessionID); len(steers) > 0 {
				for _, st := range steers {
					history.Add(map[string]any{
						"role":    "user",
						"content": fmt.Sprintf("[Out-of-band user steer]: %s", st),
					})
				}
				continue
			}

			// Giao thức tự phục hồi có giới hạn khi Model phát ra chỉ thị ERTB sai từ khóa hoặc sai cú pháp (VD: !콜, !gọi, !cаll, !Call, thiếu đối số key=value):
			// 1. Batch của lượt hiện tại đã bị chặn hoàn toàn trước khi gây side effect (`turn_batch_executed=false`, `current_directive_executed=false`).
			// 2. Đính kèm danh sách `prior_executed_operations` dựa trên `ExecutionReceipt` thực tế từ các lượt trước để Model biết rõ
			//    những công cụ nào đã hoàn tất ở lượt trước và tuyệt đối không gọi trùng lại.
			if strings.TrimSpace(parsedOutput.ProtocolError) != "" {
				latestAssistantText = ""
				truncatedResponseParts = nil
				priorReceipts := BuildExecutionReceipts(executedToolCalls, h.capManager)
				if !hostOwnsModelEvidence(ctx) {
					LogERTBTurnOrchestrationTrace(
						workspaceRoot,
						sessionID,
						turn,
						reqOutputMode.String(),
						orchModeSource,
						parsedOutput.ResolvedOutputMode,
						parsedOutput.GatewayModeSource,
						fmt.Sprintf("REJECTED_ATOMIC_BATCH (%s)", strings.ReplaceAll(strings.TrimSpace(parsedOutput.ProtocolError), "\n", " | ")),
						priorReceipts,
						fmt.Sprintf("REJECTED_PROTOCOL_ERROR (retry=%d/%d)", protocolErrorRetries+1, maxProtocolErrorRetries),
					)
				}
				h.emit("response_retracted", sessionID, map[string]any{"turn": turn, "reason": "ertb_protocol_error"})
				recoveryContent, isAnsRec, errInfo := buildStructuredProtocolRecoveryPrompt(
					parsedOutput,
					actionScope,
					activeTurnTools,
					usesERTBTextTransport(runConfig),
					priorReceipts,
				)
				failSig := protocolFailureSignature(errInfo, parsedOutput.RejectedProtocolText)
				if failSig == lastProtocolFailureSig && lastProtocolFailureSig != "" {
					consecutiveSameProtocolFailure++
				} else {
					lastProtocolFailureSig = failSig
					consecutiveSameProtocolFailure = 1
				}
				repeatedNoProgress := consecutiveSameProtocolFailure >= 2
				if !repeatedNoProgress && protocolErrorRetries < maxProtocolErrorRetries && turn < runConfig.MaxTurns {
					protocolErrorRetries++
					answerProtocolRecovery = isAnsRec
					if strings.TrimSpace(parsedOutput.ContentText) != "" {
						history.Add(map[string]any{"role": "assistant", "content": parsedOutput.ContentText, "_transient_nudge": true})
					}
					history.Add(map[string]any{
						"role":             "user",
						"content":          recoveryContent,
						"_transient_nudge": true,
					})
					if answerProtocolRecovery {
						h.emit("status", sessionID, "ERTB answer recovery: asking the model for a complete answer with literal markers quoted as data.")
					} else {
						h.emit("status", sessionID, "ERTB protocol recovery: asking the model to re-emit the tool call with valid syntax.")
					}
					continue
				}
				// P14-LIVE-01: Strictly gate text-only summary recovery (tools=nil) on canonical completion
				// contract, verified receipts, zero UNKNOWN outcomes, and zero pending obligations.
				// NEVER tell the model that all operations completed when contract obligations remain unmet.
				okSum, sumBlockReason := canAttemptCompletionSummaryRecovery(
					contract,
					actionScope,
					executedToolCalls,
					priorReceipts,
					haltedUncertain,
					planExecutionRequest,
					plan,
					h.sessions.todoItems(sessionID),
				)
				if okSum && !orch.ShadowReplay {
					summaryHistory := &ContextHistory{messages: append([]map[string]any(nil), history.messages...)}
					summaryHistory.Add(map[string]any{
						"role":    "user",
						"content": "Do NOT call any tools and do NOT emit any `!call` directives. Provide a clear, concise plain-text final summary strictly grounded in the verified tool results already recorded in this session; do not claim any unexecuted action.",
					})
					if sumOut, _, sumErr := h.callModelWithRecoveryRoute(loopCtx, sessionID, summaryHistory, nil, false, runConfig); sumErr == nil && sumOut != nil {
						if cleaned := strings.TrimSpace(stripERTBCallLinesFromChatText(sumOut.ContentText)); cleaned != "" {
							if okContract, _ := VerifyCompletionAgainstContract(contract, actionScope, priorReceipts, cleaned); okContract {
								finalAnswer = cleaned
								naturalCompletion = true
								break
							}
						}
					}
				} else {
					incompleteRecoveryReason = sumBlockReason
				}
				hasCallError = true
				if turn >= runConfig.MaxTurns {
					turnBudgetExhausted = true
				}
				if strings.Contains(parsedOutput.ProtocolError, "ACTION_OUT_OF_SCOPE") || strings.Contains(parsedOutput.ProtocolError, "TARGET_OUT_OF_SCOPE") {
					finalAnswer = "Tool action was blocked by host ActionScope policy: " + compactText(parsedOutput.ProtocolError, 600)
				} else if incompleteRecoveryReason != "" {
					finalAnswer = fmt.Sprintf("The requested action is incomplete (%s): protocol recovery budget exhausted before completion obligations were satisfied.", incompleteRecoveryReason)
				} else {
					finalAnswer = "The requested action could not be completed because the model emitted an invalid tool directive after bounded protocol recovery retries."
				}
				break
			}

			if planningRequest && planSubmitted && hasSuccessfulInspection && len(plan.Steps) > 0 {
				finalAnswer = parsedOutput.ContentText
				break
			}
			if planningRequest && !planSubmitted {
				finalAnswer = strings.TrimSpace(parsedOutput.ContentText)
				naturalCompletion = true
				break
			}

			// Phases: Observe -> Verify -> Adapt via OrchestratorV2 + DiagnosticPivotEngine
			// (falls back to bounded legacy continuation when LegacyMode kill-switch is enabled).
			// Strictly bounded, progress-gated, zero impact on casual chat, NEVER retries UNKNOWN_OUTCOME.
			if !orch.LegacyMode && turn < runConfig.MaxTurns {
				curReceipts := BuildExecutionReceipts(executedToolCalls, h.capManager)
				curLedger := BuildHostStructuredEvidenceLedger(curReceipts)
				pivotDec := orch.VerifyAndAdapt(h, DiagnosticPivotInput{
					SessionID:         sessionID,
					Turn:              turn,
					MaxTurns:          runConfig.MaxTurns,
					PermissionMode:    h.GetPermissionMode(),
					ActiveScope:       actionScope,
					HostCeiling:       taskAuth.HostCeiling,
					GoalLedger:        goalLedger,
					Receipts:          curReceipts,
					ExecutedToolCalls: executedToolCalls,
					StructuredLedger:  curLedger,
					HaltedUncertain:   haltedUncertain,
				})
				if pivotDec.ShouldContinue && strings.TrimSpace(pivotDec.NudgeMessage) != "" {
					autonomousEvidenceNudges++
					latestAssistantText = ""
					truncatedResponseParts = nil
					h.emit("response_retracted", sessionID, map[string]any{"turn": turn, "reason": "orchestrator_v2_diagnostic_pivot", "pivot": string(pivotDec.Pivot)})
					h.emit("status", sessionID, "OrchestratorV2 adapting strategy based on host evidence...")
					if strings.TrimSpace(parsedOutput.ContentText) != "" {
						history.Add(map[string]any{
							"role":             "assistant",
							"content":          parsedOutput.ContentText,
							"_transient_nudge": true,
							"_provenance":      "runtime_internal",
						})
					}
					history.Add(map[string]any{
						"role":             "user",
						"content":          pivotDec.NudgeMessage,
						"_transient_nudge": true,
						"_provenance":      "runtime_internal",
					})
					continue
				}
			} else if orch.LegacyMode && len(executedToolCalls) > 0 && !executedToolCalls[len(executedToolCalls)-1].IsError && autonomousEvidenceNudges < 2 && turn < runConfig.MaxTurns {
				curReceipts := BuildExecutionReceipts(executedToolCalls, h.capManager)
				if hasUnknownOutcomeReceipt(curReceipts) {
					// Strictly NEVER continue or retry automatically after an UNKNOWN_OUTCOME mutation.
					curReceipts = nil
				}
				curLedger := BuildHostStructuredEvidenceLedger(curReceipts)
				recoverableTrunc := curLedger != nil && curLedger.AnyTruncatedShortfall
				canAutoFetch := false
				if h.capManager != nil && h.capManager.ToolEnabled("fetch_web_request") && actionScope.AllowsEffects([]EffectKind{EffectRead}) {
					if def, ok := h.capManager.GetDefinition("fetch_web_request"); ok {
						canAutoFetch = !def.RequiresAuth || h.GetPermissionMode() == "full"
					}
				}
				recoverableSearch := curLedger != nil &&
					curLedger.SearchRequestedCount > 0 &&
					curLedger.SearchVerifiedMatchedCount < curLedger.SearchRequestedCount &&
					curLedger.FetchCalls == 0 &&
					canAutoFetch
				if recoverableTrunc || recoverableSearch {
					curVerified := curLedger.UniqueVerifiedRecords
					if curLedger.SearchVerifiedMatchedCount > curVerified {
						curVerified = curLedger.SearchVerifiedMatchedCount
					}
					madeProgress := lastEvidenceVerifiedCount < 0 || curVerified > lastEvidenceVerifiedCount
					if madeProgress {
						lastEvidenceVerifiedCount = curVerified
						autonomousEvidenceNudges++
						var nudgeMsg string
						if recoverableTrunc {
							nudgeMsg = fmt.Sprintf(
								"[AUTONOMOUS EVIDENCE CONTINUATION %d/2] Host receipt shows truncated structured payload (unique_verified_records=%d, items_delivered=%d/%d, next_offset=%d, url=%s). Do NOT fabricate missing items or timestamps. Continue by fetching remaining items using `fetch_web_request` (with `offset=%d` or `max_items`/`json_fields`) or an authorized alternative tool; if no more verified items can be retrieved within permissions/budget, explicitly report PARTIAL or BLOCKED with exact verified count and real cause.",
								autonomousEvidenceNudges, curLedger.UniqueVerifiedRecords, curLedger.FetchItemsDeliveredTotal, curLedger.FetchItemsReceivedTotal, curLedger.NextOffsetHint, curLedger.LastTruncatedFetchURL, curLedger.NextOffsetHint,
							)
						} else {
							nudgeMsg = fmt.Sprintf(
								"[AUTONOMOUS EVIDENCE CONTINUATION %d/2] Host receipt shows search_web verified only %d of %d requested items (unverified_timestamps=%d). Do NOT pad or fabricate items/timestamps. Use authorized structured sources (`fetch_web_request` or connected MCP tools) or refined search to collect verified evidence; if the requested count/time window cannot be satisfied, report PARTIAL or BLOCKED honestly with exact verified count and cause.",
								autonomousEvidenceNudges, curLedger.SearchVerifiedMatchedCount, curLedger.SearchRequestedCount, curLedger.SearchUnverifiedCount,
							)
						}
						latestAssistantText = ""
						truncatedResponseParts = nil
						h.emit("response_retracted", sessionID, map[string]any{"turn": turn, "reason": "autonomous_evidence_continuation"})
						h.emit("status", sessionID, "Host detected truncated or partial evidence; autonomously continuing retrieval...")
						if strings.TrimSpace(parsedOutput.ContentText) != "" {
							history.Add(map[string]any{
								"role":             "assistant",
								"content":          parsedOutput.ContentText,
								"_transient_nudge": true,
								"_provenance":      "runtime_internal",
							})
						}
						history.Add(map[string]any{
							"role":             "user",
							"content":          nudgeMsg,
							"_transient_nudge": true,
							"_provenance":      "runtime_internal",
						})
						continue
					}
				}
			}

			if actionRequired {
				responseText := strings.TrimSpace(parsedOutput.ContentText)
				receipts := BuildExecutionReceipts(executedToolCalls, h.capManager)
				hasEvidence, evidenceReason := VerifyCompletionAgainstContract(contract, actionScope, receipts, responseText)
				if planExecutionRequest {
					hasEvidence = plan.CurrentStep >= len(plan.Steps) && hasEvidence
				}
				inspectionUncertainHalt := !contract.RequiresDeliverableArtifact &&
					!contract.RequiresStateMutation &&
					(IsHaltedUncertainReason(evidenceReason) ||
						strings.Contains(evidenceReason, "HALTED_UNCERTAIN") ||
						(strings.Contains(evidenceReason, "REJECTED_EXECUTION_BOUNDARY_UNVERIFIED") &&
							strings.Contains(evidenceReason, "ExecutionEvidenceVerified=true")))
				if responseText != "" && (hasEvidence || inspectionUncertainHalt) {
					verdictLog := fmt.Sprintf("ACCEPTED (actionRequired=true, %s)", evidenceReason)
					if IsHaltedUncertainReason(evidenceReason) || strings.Contains(evidenceReason, "HALTED_UNCERTAIN") {
						haltedUncertain = true
						verdictLog = evidenceReason
					} else if inspectionUncertainHalt {
						// Do NOT enter a futile model retry loop when read/inspection contract evidence passed
						// (ExecutionEvidenceVerified=true) and only the host execution boundary is unverified;
						// halt cleanly with preserved answer and honest Accepted=false verdict.
						incompleteRecoveryReason = evidenceReason
						verdictLog = evidenceReason
					} else {
						naturalCompletion = true
					}
					if !hostOwnsModelEvidence(ctx) {
						LogERTBTurnOrchestrationTrace(
							workspaceRoot,
							sessionID,
							turn,
							reqOutputMode.String(),
							orchModeSource,
							parsedOutput.ResolvedOutputMode,
							parsedOutput.GatewayModeSource,
							"NO_TOOL_CALLS_IN_FINAL_ANSWER_TURN",
							receipts,
							verdictLog,
						)
					}
					finalAnswer = responseText
					break
				}
				latestAssistantText = ""
				truncatedResponseParts = nil
				if !hostOwnsModelEvidence(ctx) {
					LogERTBTurnOrchestrationTrace(
						workspaceRoot,
						sessionID,
						turn,
						reqOutputMode.String(),
						orchModeSource,
						parsedOutput.ResolvedOutputMode,
						parsedOutput.GatewayModeSource,
						"NO_TOOL_CALLS_EMITTED",
						receipts,
						fmt.Sprintf("REJECTED_INSUFFICIENT_EVIDENCE (actionRequired=true, %s, retry=%d/%d)", evidenceReason, consecutiveNoToolTurns+1, maxNoToolRetries),
					)
				}
				h.emit("response_retracted", sessionID, map[string]any{"turn": turn, "reason": "insufficient_evidence"})
				if strings.Contains(evidenceReason, "REJECTED_MISSING_AUTHORITATIVE_VERDICT") || strings.Contains(evidenceReason, "REJECTED_STALE_AUTHORITATIVE_EVIDENCE") {
					incompleteRecoveryReason = evidenceReason
					finalAnswer = responseText
					break
				}
				if consecutiveNoToolTurns < maxNoToolRetries && turn < runConfig.MaxTurns {
					consecutiveNoToolTurns++
					nudge := fmt.Sprintf("Action protocol (continuation %d/%d): the active user goal is: %q. This request is not complete because the required tool evidence is missing (%s). Call the relevant tool now and wait for its result. If blocked by a decision or permission, call ask_question with the exact blocker. Do not claim completion without evidence.", consecutiveNoToolTurns, maxNoToolRetries, activeUserGoal, evidenceReason)
					if HasCompletionEvidence(receipts) {
						nudge = fmt.Sprintf("Action protocol (continuation %d/%d): the active user goal is: %q. Successful tool results are available above, but completion verification returned: %s. Ensure your final response explicitly addresses all key parameters and verified results, or call the relevant tool if more work remains.", consecutiveNoToolTurns, maxNoToolRetries, activeUserGoal, evidenceReason)
					}
					if planExecutionRequest {
						nudge = fmt.Sprintf("The user approved execution of the saved plan. Continuation %d/%d: continue the current plan step with the relevant workspace tool. Do not mark a step complete until its required work has succeeded; do not call attempt_completion while any step remains. If blocked, call ask_question and explain the blocker.", consecutiveNoToolTurns, maxNoToolRetries)
					}
					if strings.TrimSpace(parsedOutput.ContentText) != "" {
						history.Add(map[string]any{"role": "assistant", "content": parsedOutput.ContentText, "_transient_nudge": true, "_provenance": "runtime_internal"})
					}
					history.Add(map[string]any{"role": "user", "content": nudge, "_transient_nudge": true, "_provenance": "runtime_internal"})
					h.emit("status", sessionID, "Action required: asking the model to continue or report a verified result.")
					continue
				}
				hasCallError = true
				if HasCompletionEvidence(receipts) {
					finalAnswer = "Tác vụ chưa được xác nhận hoàn tất: công cụ đã chạy nhưng câu trả lời chưa đạt kiểm chứng. Lý do: " + evidenceReason
				} else {
					finalAnswer = "The requested action is incomplete: the model did not continue with a tool call after being prompted. No completion was verified."
				}
				break
			}

			// 3. Nếu công cụ ngay trước đó vừa bị lỗi (IsError) mà AI chỉ trả về text giải thích đơn thuần mà không sửa:
			lastToolFailed := len(executedToolCalls) > 0 && executedToolCalls[len(executedToolCalls)-1].IsError
			if lastToolFailed {
				lastErrCheck := executedToolCalls[len(executedToolCalls)-1].Result
				if strings.Contains(lastErrCheck, "ACTION_OUT_OF_SCOPE") || strings.Contains(lastErrCheck, "TARGET_OUT_OF_SCOPE") {
					lastToolFailed = false
				}
			}
			if lastToolFailed && consecutiveNoToolTurns < 1 && turn < runConfig.MaxTurns {
				consecutiveNoToolTurns++
				lastErr := executedToolCalls[len(executedToolCalls)-1].Result
				if len(lastErr) > 200 {
					lastErr = lastErr[:200] + "..."
				}
				prompt := fmt.Sprintf("The previous tool execution returned an error: %s. If you intend to fix this, please call the relevant tool now.", lastErr)
				if strings.Contains(strings.ToLower(lastErr), "use manage_task") {
					prompt = fmt.Sprintf("The previous run_command was blocked because it tried to terminate processes globally: %s. Do not repeat that command. Use manage_task with action='list' or an explicit task_id to inspect or stop only an IDE-owned task, then continue the original request.", lastErr)
				}
				latestAssistantText = ""
				truncatedResponseParts = nil
				h.emit("response_retracted", sessionID, map[string]any{"turn": turn, "reason": "tool_error_retry"})
				logger.Log("WARN", "ReAct", "[Tool Error Nudge] Lệnh trước bị lỗi, nhắc AI gọi tool sửa lỗi.")
				h.emit("status", sessionID, "Retrying with a corrective tool call after the previous tool failed...")
				if strings.TrimSpace(parsedOutput.ContentText) != "" {
					history.Add(map[string]any{
						"role":    "assistant",
						"content": parsedOutput.ContentText,
					})
				}
				history.Add(map[string]any{
					"role":    "user",
					"content": prompt,
				})
				continue
			}

			// Nếu AI chưa xuất ContentText và không gọi tool
			if strings.TrimSpace(parsedOutput.ContentText) == "" && turn < runConfig.MaxTurns {
				consecutiveEmptyTurns++
				if consecutiveEmptyTurns <= 1 {
					logger.Log("INFO", "ReAct", fmt.Sprintf("Model chưa xuất ContentText hoặc Tool (lần %d). Nhắc AI hoàn tất câu trả lời.", consecutiveEmptyTurns))
					history.Add(map[string]any{
						"role":    "user",
						"content": fmt.Sprintf("Please provide your comprehensive response or explanation for the request: '%s'.", cleanGoal),
					})
					continue
				}
				// Không gán nhầm ThinkingText thành câu trả lời của người dùng
			}

			if finalAnswer == "" {
				finalAnswer = parsedOutput.ContentText
			}

			// Option B M2: Conversational Fast-Path & Unfulfilled Promise Guard.
			// Zero keyword routing on user input — verify zero-tool replies never mark an
			// unfulfilled execution promise as COMPLETED, while allowing genuine direct replies
			// to exit cleanly on Turn 1 without unnecessary background reflection.
			if len(executedToolCalls) == 0 && !actionRequired && !planExecutionRequest && !planningRequest {
				fpDecision := EvaluateConversationalFastPath(ConversationalFastPathInput{
					TurnCount:            turn,
					ExecutedToolCount:    len(executedToolCalls),
					Answer:               finalAnswer,
					Contract:             contract,
					TurnProposal:         turn1Proposal,
					Ledger:               goalLedger,
					PlanExecutionRequest: planExecutionRequest,
					PlanningRequest:      planningRequest,
					ActionRequired:       actionRequired,
				})
				if fpDecision.UnfulfilledPromise {
					if consecutivePromiseRetries < 1 && turn < runConfig.MaxTurns {
						consecutivePromiseRetries++
						finalAnswer = ""
						latestAssistantText = ""
						truncatedResponseParts = nil
						h.emit("response_retracted", sessionID, map[string]any{"turn": turn, "reason": "unfulfilled_execution_promise"})
						if strings.TrimSpace(parsedOutput.ContentText) != "" {
							history.Add(map[string]any{"role": "assistant", "content": parsedOutput.ContentText, "_transient_nudge": true})
						}
						history.Add(map[string]any{
							"role":             "user",
							"content":          fmt.Sprintf("[EXECUTION_CHECK] You promised to perform an action or declared an action obligation (%s) without invoking any tool. Call the authorized tool now, or provide your concrete grounded answer / exact blocker directly — do not promise future execution without acting.", fpDecision.Reason),
							"_transient_nudge": true,
						})
						continue
					}
					incompleteRecoveryReason = fpDecision.Reason
				} else if fpDecision.Eligible {
					conversationalFastPath = true
				}
			}

			finalReceipts := BuildExecutionReceipts(executedToolCalls, h.capManager)
			_, finalReason := VerifyCompletionAgainstContract(contract, actionScope, finalReceipts, finalAnswer)
			finalVerdictLog := fmt.Sprintf("ACCEPTED (actionRequired=%v, %s)", actionRequired, finalReason)
			if IsHaltedUncertainReason(finalReason) {
				haltedUncertain = true
				finalVerdictLog = finalReason
			}
			if !hostOwnsModelEvidence(ctx) {
				LogERTBTurnOrchestrationTrace(
					workspaceRoot,
					sessionID,
					turn,
					reqOutputMode.String(),
					orchModeSource,
					parsedOutput.ResolvedOutputMode,
					parsedOutput.GatewayModeSource,
					"NO_TOOL_CALLS_IN_FINAL_ANSWER_TURN",
					finalReceipts,
					finalVerdictLog,
				)
			}
			break
		}

		consecutiveEmptyTurns = 0
		protocolErrorRetries = 0
		answerProtocolRecovery = false

		truncatedResponseParts = nil // Tool-producing turns are progress, not a split final response.
		// Ensure tool calls have IDs before recording a skipped duplicate in protocol history.
		for i := range parsedOutput.ToolCalls {
			if parsedOutput.ToolCalls[i].ID == "" {
				parsedOutput.ToolCalls[i].ID = fmt.Sprintf("call_%d_%d", time.Now().UnixMilli(), i)
			}
			EnrichToolCallMetadata(&parsedOutput.ToolCalls[i])
		}

		// Track consecutive tool-call signatures, matching Cline's soft/hard loop guard.
		loopCheck := loopDetectionResult{}
		for _, tc := range parsedOutput.ToolCalls {
			name := tc.Name
			if h.capManager != nil {
				name = h.capManager.CanonicalToolName(name)
			}
			loopCheck = loopDetector.inspect(name, tc.Arguments)
		}

		// Kiểm tra trùng lặp tool calls
		// Live UI observations and interactions cannot reuse a result from an earlier state.
		for key := range executedKeys {
			if isLiveInteractionTool(strings.SplitN(key, ":", 2)[0]) {
				delete(executedKeys, key)
			}
		}
		allDuplicate := true
		batchOrdCheck := make(map[string]int, len(parsedOutput.ToolCalls))
		for _, tc := range parsedOutput.ToolCalls {
			toolName := tc.Name
			if h.capManager != nil {
				toolName = h.capManager.CanonicalToolName(toolName)
			}
			toolEffects := capabilities.ResolveToolCallEffects(h.capManager, toolName, tc.Arguments)
			baseSig := CanonicalOperationKey(requestID, toolName, tc.Arguments)
			batchOrdCheck[baseSig]++
			tcKey := ResolveRuntimeOperationKey(requestID, actionScope, approvedPlan, toolName, toolEffects, tc.Arguments, batchOrdCheck[baseSig])
			if !executedKeys[tcKey] || strings.Contains(persistedOpResults[tcKey], "[RECOVERY_HALT:UNKNOWN_OUTCOME]") {
				allDuplicate = false
				break
			}
		}
		if allDuplicate && len(parsedOutput.ToolCalls) > 0 {
			duplicateTurns++
			if duplicateTurns >= 4 {
				loopCheck.hardEscalation = true
			}
			if parsedOutput.RawMessage != nil {
				history.Add(parsedOutput.RawMessage)
			} else {
				history.Add(map[string]any{"role": "assistant", "content": parsedOutput.ContentText, "tool_calls": parsedOutput.ToolCalls})
			}
			dupToolNames := make([]string, 0, len(parsedOutput.ToolCalls))
			batchOrdDup := make(map[string]int, len(parsedOutput.ToolCalls))
			for _, tc := range parsedOutput.ToolCalls {
				previousResult := "This exact tool call already ran earlier in this task. Reuse its result from the conversation history and continue with a different action or a final response."
				canonicalName := tc.Name
				if h.capManager != nil {
					canonicalName = h.capManager.CanonicalToolName(canonicalName)
				}
				dupToolNames = append(dupToolNames, canonicalName)
				toolEffects := capabilities.ResolveToolCallEffects(h.capManager, canonicalName, tc.Arguments)
				baseSig := CanonicalOperationKey(requestID, canonicalName, tc.Arguments)
				batchOrdDup[baseSig]++
				tcKey := ResolveRuntimeOperationKey(requestID, actionScope, approvedPlan, canonicalName, toolEffects, tc.Arguments, batchOrdDup[baseSig])
				foundPrior := false
				for i := len(executedToolCalls) - 1; i >= 0; i-- {
					prior := executedToolCalls[i]
					priorName := prior.Name
					if h.capManager != nil {
						priorName = h.capManager.CanonicalToolName(priorName)
					}
					if priorName == canonicalName && sameToolArguments(prior.Arguments, tc.Arguments) {
						if isPureReadToolForDedup(canonicalName) {
							if compact, deduped := taskProgress.ObserveToolResult(canonicalName, prior); deduped {
								previousResult = compact
							} else {
								previousResult = "Duplicate tool call skipped. Previous result: " + compactText(prior.Result, 1200)
							}
						} else {
							previousResult = "Duplicate tool call skipped. Previous result: " + compactText(prior.Result, 1200)
						}
						foundPrior = true
						break
					}
				}
				if !foundPrior {
					if persistedRes, ok := persistedOpResults[tcKey]; ok && strings.TrimSpace(persistedRes) != "" {
						previousResult = "Duplicate tool call skipped (persisted across session). Previous result: " + compactText(persistedRes, 1200)
					}
				}
				history.Add(map[string]any{"role": "tool", "tool_call_id": tc.ID, "content": previousResult})
			}
			dupReceipts := BuildExecutionReceipts(executedToolCalls, h.capManager)
			if !hostOwnsModelEvidence(ctx) {
				LogERTBTurnOrchestrationTrace(
					workspaceRoot,
					sessionID,
					turn,
					reqOutputMode.String(),
					orchModeSource,
					parsedOutput.ResolvedOutputMode,
					parsedOutput.GatewayModeSource,
					fmt.Sprintf("VALIDATED=%d (%s) | EXECUTED=0 (none) | SKIPPED_ALREADY_EXECUTED=%d (%s)", len(dupToolNames), strings.Join(dupToolNames, ", "), len(dupToolNames), strings.Join(dupToolNames, ", ")),
					dupReceipts,
					fmt.Sprintf("DUPLICATE_BATCH_SKIPPED (HasCompletionEvidence=%v)", HasCompletionEvidence(dupReceipts)),
				)
			}
			if !loopCheck.hardEscalation && turn < runConfig.MaxTurns {
				logger.Log("WARN", "ReAct", fmt.Sprintf("[Duplicate-Tool Guard] AI repeated completed tool call(s) (%s, consecutive identical calls=%d).", strings.Join(dupToolNames, ", "), loopCheck.count))
				status := "A duplicate tool call was detected. Asking the model to continue with the next action..."
				nudgePrompt := fmt.Sprintf("Duplicate Action Detected: the repeated tool call(s) [%s] were skipped and their prior results are in the tool messages above. Do not repeat them. Continue only if another distinct action is needed; otherwise return a concise final answer grounded in the results. User request: '%s'.", strings.Join(dupToolNames, ", "), cleanGoal)
				if loopCheck.softWarning {
					status = "The same tool call has repeated several times. Asking the model to change approach..."
					nudgePrompt += " This is the third consecutive identical tool call. Change approach instead of repeating it."
				}
				h.emit("status", sessionID, status)
				if planningRequest {
					nudgePrompt = fmt.Sprintf("The submit_plan tool call was rejected. Read its validation result above, correct the structured plan, and call submit_plan once with different valid arguments. Do not edit files or run commands. User request: %s", cleanGoal)
				}
				if strings.TrimSpace(parsedOutput.ContentText) != "" {
					history.Add(map[string]any{
						"role":    "assistant",
						"content": parsedOutput.ContentText,
					})
				}
				history.Add(map[string]any{
					"role":    "user",
					"content": nudgePrompt,
				})
				duplicateActionNudged = !planningRequest
				continue
			}
			logger.Log("INFO", "ReAct", "Cline-style loop guard reached its hard threshold. Ending the repeated tool loop.")
			hasCallError = true
			finalAnswer = "The requested action is incomplete: the model repeatedly requested completed tool calls without new progress. Repeated calls were skipped; task completion was not verified."
			if turn < runConfig.MaxTurns && loopCtx.Err() == nil {
				history.Add(map[string]any{"role": "user", "content": "The requested action is still unverified. Do not call tools or claim the task is complete. Using only the successful tool results already present in this conversation, briefly tell the user what was actually done and what remains unverified. If the evidence is insufficient, say so."})
				if recovery, recoveryErr := h.callModelOrFallbackWithConfig(loopCtx, sessionID, runConfig, history.messages, nil); recoveryErr == nil && strings.TrimSpace(recovery.ContentText) != "" {
					summary := strings.TrimSpace(recovery.ContentText)
					if summary != "" {
						finalAnswer = "The run is incomplete because the model repeated completed tool calls. Summary from available tool results (completion not verified):\n\n" + summary
						history.Add(map[string]any{"role": "assistant", "content": summary})
					}
				}
			}
			break
		}

		// Thêm tin nhắn của AI vào Context History
		duplicateTurns = 0
		turnToolStart := len(executedToolCalls)
		if parsedOutput.RawMessage != nil {
			history.Add(parsedOutput.RawMessage)
		} else {
			history.Add(map[string]any{
				"role":       "assistant",
				"content":    parsedOutput.ContentText,
				"tool_calls": parsedOutput.ToolCalls,
			})
		}

		// Thực thi Tool Calls theo phân đoạn song song / tuần tự an toàn (TTG OmniCore)
		h.observeERTBShadowTurn(sessionID, turn, runConfig, workspaceRoot, parsedOutput)
		executableCalls, shadowHandled := orch.ReplayOrSuppressToolBatch(h, turn, parsedOutput.ToolCalls)
		for _, sup := range shadowHandled {
			if sup.Receipt == nil {
				supRec := BuildExecutionReceipt(sup, h.capManager)
				sup.Receipt = &supRec
			}
			if !sup.IsError && strings.EqualFold(sup.Name, "tool_describe") {
				toolSchemas = appendDescribedToolSchemas(toolSchemas, sup.Result)
				if rawNames, ok := sup.Arguments["names"].([]string); ok {
					for _, nm := range rawNames {
						h.discloseToolForSession(sessionID, nm)
					}
				} else if anyNames, ok := sup.Arguments["names"].([]any); ok {
					for _, raw := range anyNames {
						if nm, ok := raw.(string); ok {
							h.discloseToolForSession(sessionID, nm)
						}
					}
				}
			}
			executedToolCalls = append(executedToolCalls, sup)
			history.Add(map[string]any{
				"role":         "tool",
				"tool_call_id": sup.ID,
				"content":      sup.Result,
			})
		}
		toolSegments := PlanToolBatchSegments(executableCalls, workspaceRoot)
		var executedBatchNames []string
		var skippedBatchNames []string
		var haltedUnknownBatchNames []string
		var blockedDownstreamBatchNames []string
		turnBatchOrdinals := make(map[string]int, len(parsedOutput.ToolCalls))

		for _, seg := range toolSegments {
			if seg.Kind == BatchKindParallel && len(seg.Calls) > 1 {
				toolBatchStart := time.Now()
				executedSnapshot := make(map[string]bool, len(executedKeys))
				for k, v := range executedKeys {
					executedSnapshot[k] = v
				}
				priorCallsSnapshot := append([]ToolCall(nil), executedToolCalls...)
				results := ExecuteToolSegments(loopCtx, []ToolBatchSegment{seg}, func(ctx context.Context, call ToolCall) ToolCall {
					EnrichToolCallMetadata(&call)
					toolName := call.Name
					canonicalToolName := toolName
					if h.capManager != nil {
						canonicalToolName = h.capManager.CanonicalToolName(toolName)
					}
					tcKey := CanonicalOperationKey(requestID, canonicalToolName, call.Arguments)
					opCtx := capabilities.WithOperationExecutionMeta(ctx, capabilities.OperationExecutionMeta{
						TaskID:      sessionID,
						RequestID:   requestID,
						OperationID: tcKey,
						AttemptID:   fmt.Sprintf("att_%d", time.Now().UnixNano()),
					})
					if executedSnapshot[tcKey] {
						priorResult := "This exact tool call already ran earlier in this task. Reuse its result from the history above and continue without repeating it."
						foundPrior := false
						for i := len(priorCallsSnapshot) - 1; i >= 0; i-- {
							prior := priorCallsSnapshot[i]
							priorName := prior.Name
							if h.capManager != nil {
								priorName = h.capManager.CanonicalToolName(priorName)
							}
							if priorName == canonicalToolName && sameToolArguments(prior.Arguments, call.Arguments) {
								priorResult = "Duplicate tool call skipped. Previous result: " + compactText(prior.Result, 1200)
								foundPrior = true
								break
							}
						}
						if !foundPrior {
							if persistedRes, ok := persistedOpResults[tcKey]; ok && strings.TrimSpace(persistedRes) != "" {
								priorResult = "Duplicate tool call skipped (persisted across session). Previous result: " + compactText(persistedRes, 1200)
							}
						}
						call.Result = priorResult
						h.emit("tool_start", sessionID, call)
						h.emit("tool_end", sessionID, call)
						return call
					}
					if h.capManager != nil && (h.capManager.IsToolDisabled(canonicalToolName) || h.capManager.IsToolDisabled(call.Name)) {
						call.IsError = true
						call.Result = fmt.Sprintf("TOOL_DISABLED_BY_USER: tool %q is disabled by user preferences.", canonicalToolName)
						h.emit("tool_start", sessionID, call)
						h.emit("tool_end", sessionID, call)
						return call
					}
					if h.IsToolDeferred(canonicalToolName) && !h.hasDescribedTool(sessionID, canonicalToolName) {
						call.IsError = true
						call.Result = fmt.Sprintf("Deferred tool %q has not been disclosed to this session. Use tool_search, then tool_describe before calling it.", canonicalToolName)
						h.emit("tool_start", sessionID, call)
						h.emit("tool_end", sessionID, call)
						return call
					}
					// Áp dụng đầy đủ BeforeTool hook, authorization và AfterTool hook thông qua Native Harness 2.0 (ResearchHarness20)
					var res ToolCall
					if IsERTBCanaryEnabled(runConfig) {
						res, _, _ = ExecuteERTBDirectCallViaHarness20WithManager(call, h.capManager, func(c ToolCall) (ToolCall, bool, error) {
							return h.executeToolCallWithHook(opCtx, sessionID, sessionID, "", c, nil, true)
						})
					} else {
						res, _, _ = h.executeToolCallWithHook(opCtx, sessionID, sessionID, "", call, nil, true)
					}
					rec := BuildExecutionReceipt(res, h.capManager)
					rec.Metadata["op_key"] = tcKey
					res.Receipt = &rec
					return res
				}, 8)
				batchMs := time.Since(toolBatchStart).Milliseconds()
				h.emit("latency_phase", sessionID, map[string]any{
					"phase":       "parallel_tools",
					"turn":        turn,
					"duration_ms": batchMs,
					"tool_count":  len(seg.Calls),
				})
				for _, res := range results {
					canonicalName := res.Name
					if h.capManager != nil {
						canonicalName = h.capManager.CanonicalToolName(res.Name)
					}
					tcKey := CanonicalOperationKey(requestID, canonicalName, res.Arguments)
					if executedSnapshot[tcKey] {
						skippedBatchNames = append(skippedBatchNames, canonicalName)
						history.Add(map[string]any{
							"role":         "tool",
							"tool_call_id": res.ID,
							"name":         res.Name,
							"is_error":     res.IsError,
							"content":      res.Result,
						})
						continue
					}
					executedBatchNames = append(executedBatchNames, canonicalName)
					if !res.IsError && res.hostOutcome != capabilities.OutcomeUnknown && (res.Receipt == nil || res.Receipt.Outcome != capabilities.OutcomeUnknown) {
						executedKeys[tcKey] = true
						persistedOpResults[tcKey] = res.Result
						// Mutating/external tools already committed or quarantined their canonical WAL entry
						// inside finishToolIntent; NEVER overwrite an UNKNOWN_OUTCOME WAL record with COMMITTED.
						if isInspectionToolCall(res) {
							if journalErr := savePersistedExecutedKey(workspaceRoot, runConfig.SessionDir, sessionID, requestID, tcKey, canonicalName, res.Result); journalErr != nil {
								return nil, fmt.Errorf("UNKNOWN_OUTCOME: operation journal update failed; automatic continuation stopped: %w", journalErr)
							}
						}
					}

					if isInspectionToolCall(res) && !res.IsError {
						hasSuccessfulInspection = true
					}
					if p := extractPathArg(res.Arguments); p != "" {
						resolved := h.resolveSessionArtifactPath(sessionID, p, res.Result)
						h.sessions.recordTouchedFile(sessionID, resolved)
						if !res.IsError && isArtifactToolCall(res) {
							if _, seen := runArtifacts[resolved]; !seen {
								runArtifacts[resolved] = struct{}{}
								runArtifactOrder = append(runArtifactOrder, resolved)
							}
						}
					}
					if p := screenshotArtifactPath(canonicalName, res.Arguments, res.Result); p != "" {
						if _, seen := runArtifacts[p]; !seen {
							runArtifacts[p] = struct{}{}
							runArtifactOrder = append(runArtifactOrder, p)
						}
					}
					executedToolCalls = append(executedToolCalls, res)
					histContent, _ := taskProgress.ObserveToolResult(canonicalName, res)
					history.Add(map[string]any{
						"role":         "tool",
						"tool_call_id": res.ID,
						"name":         res.Name,
						"is_error":     res.IsError,
						"content":      histContent,
					})
				}
				continue
			}

			// Thực thi tuần tự cho các công cụ ranh giới (barrier) hoặc có phụ thuộc
			for _, tc := range seg.Calls {
				EnrichToolCallMetadata(&tc)
				toolName := tc.Name
				canonicalToolName := toolName
				if h.capManager != nil {
					canonicalToolName = h.capManager.CanonicalToolName(toolName)
				}
				if h.capManager != nil && (h.capManager.IsToolDisabled(canonicalToolName) || h.capManager.IsToolDisabled(toolName)) {
					tc.IsError = true
					tc.Result = fmt.Sprintf("TOOL_DISABLED_BY_USER: tool %q is disabled by user preferences.", canonicalToolName)
					h.emit("tool_start", sessionID, tc)
					h.emit("tool_end", sessionID, tc)
					executedToolCalls = append(executedToolCalls, tc)
					history.Add(map[string]any{"role": "tool", "tool_call_id": tc.ID, "content": tc.Result})
					continue
				}
				if h.IsToolDeferred(canonicalToolName) && !h.hasDescribedTool(sessionID, canonicalToolName) {
					tc.IsError = true
					tc.Result = fmt.Sprintf("Deferred tool %q has not been disclosed to this session. Use tool_search, then tool_describe before calling it.", canonicalToolName)
					h.emit("tool_start", sessionID, tc)
					h.emit("tool_end", sessionID, tc)
					executedToolCalls = append(executedToolCalls, tc)
					history.Add(map[string]any{"role": "tool", "tool_call_id": tc.ID, "content": tc.Result})
					continue
				}
				if hooks.BeforeTool != nil {
					allow, reason, hookErr := hooks.BeforeTool(loopCtx, sessionID, tc)
					if hookErr != nil {
						return nil, hookErr
					}
					if !allow {
						if strings.TrimSpace(reason) == "" {
							reason = "Tool execution was stopped by a runtime hook."
						}
						tc.Result, tc.IsError = reason, true
						h.emit("tool_start", sessionID, tc)
						h.emit("tool_end", sessionID, tc)
						executedToolCalls = append(executedToolCalls, tc)
						history.Add(map[string]any{"role": "tool", "tool_call_id": tc.ID, "content": reason})
						continue
					}
				}
				if tc.Arguments == nil {
					tc.Arguments = make(map[string]any)
				}
				args := tc.Arguments
				toolEffects := capabilities.ResolveToolCallEffects(h.capManager, canonicalToolName, args)
				baseSig := CanonicalOperationKey(requestID, canonicalToolName, args)
				turnBatchOrdinals[baseSig]++
				tcKey := ResolveRuntimeOperationKey(requestID, actionScope, approvedPlan, canonicalToolName, toolEffects, args, turnBatchOrdinals[baseSig])
				if haltedUncertain {
					blockedDownstreamBatchNames = append(blockedDownstreamBatchNames, canonicalToolName)
					blockedMsg := fmt.Sprintf(
						"[RECOVERY_HALT:DOWNSTREAM_BLOCKED] Execution of %s (operation_id=%s) was halted because preceding operation %s is in UNKNOWN_OUTCOME state after a crash. Confirm %s status before continuing.",
						canonicalToolName, tcKey, haltedByUnknownTool, haltedByUnknownTool,
					)
					blockedTC := tc
					blockedTC.hostExecution = &capabilities.OperationExecutionMeta{TaskID: sessionID, RequestID: requestID, OperationID: tcKey}
					blockedTC.Result = blockedMsg
					rec := BuildExecutionReceipt(blockedTC, h.capManager)
					if rec.Metadata == nil {
						rec.Metadata = make(map[string]string)
					}
					rec.Metadata["op_key"] = tcKey
					rec.Metadata["blocked_by"] = haltedByUnknownTool
					blockedTC.Receipt = &rec
					executedToolCalls = append(executedToolCalls, blockedTC)
					tc.Result = blockedMsg
					h.emit("tool_start", sessionID, tc)
					h.emit("tool_end", sessionID, tc)
					history.Add(map[string]any{"role": "tool", "tool_call_id": tc.ID, "content": blockedMsg})
					continue
				}
				if executedKeys[tcKey] {
					priorResult := "This exact tool call already ran earlier in this task. Reuse its result from the history above and continue without repeating it."
					foundPrior := false
					isPersistedUnknownOutcome := false
					for i := len(executedToolCalls) - 1; i >= 0; i-- {
						prior := executedToolCalls[i]
						priorName := prior.Name
						if h.capManager != nil {
							priorName = h.capManager.CanonicalToolName(priorName)
						}
						if priorName == canonicalToolName && sameToolArguments(prior.Arguments, args) {
							priorResult = "Duplicate tool call skipped. Previous result: " + compactText(prior.Result, 1200)
							foundPrior = true
							break
						}
					}
					if !foundPrior {
						if persistedRes, ok := persistedOpResults[tcKey]; ok && strings.TrimSpace(persistedRes) != "" {
							priorResult = "Duplicate tool call skipped (persisted across session). Previous result: " + compactText(persistedRes, 1200)
							if strings.Contains(persistedRes, "[RECOVERY_HALT:UNKNOWN_OUTCOME]") {
								isPersistedUnknownOutcome = true
								haltedUncertain = true
								haltedByUnknownTool = canonicalToolName
								priorResult = persistedRes
							}
							persistedTC := tc
							persistedTC.Arguments = h.applySessionWorkingDir(sessionID, canonicalToolName, args)
							persistedTC.hostExecution = &capabilities.OperationExecutionMeta{TaskID: sessionID, RequestID: requestID, OperationID: tcKey}
							if !isPersistedUnknownOutcome && receiptRequiresFileArtifactProofByTool(canonicalToolName, toolEffects) {
								if p := extractPathArg(persistedTC.Arguments); p != "" {
									full := scopeTargetPath(workspaceRoot, p)
									if ver, vErr := capabilities.FileVersion(full); vErr == nil {
										persistedTC.hostHandlerSuccess = true
										persistedTC.hostOutcome = capabilities.OutcomeCommitted
										persistedTC.hostReconciled = true
										persistedTC.hostEvidence = &capabilities.ToolEvidence{
											WorkspaceRoot: workspaceRoot,
											Files:         map[string]string{full: ver},
										}
									}
								}
							}
							persistedTC.Result = persistedRes
							rec := BuildExecutionReceipt(persistedTC, h.capManager)
							if rec.Metadata == nil {
								rec.Metadata = make(map[string]string)
							}
							rec.Metadata["op_key"] = tcKey
							rec.Metadata["persisted_ledger"] = "true"
							persistedTC.Receipt = &rec
							executedToolCalls = append(executedToolCalls, persistedTC)
						}
					}
					if isPersistedUnknownOutcome {
						haltedUnknownBatchNames = append(haltedUnknownBatchNames, canonicalToolName)
					} else {
						skippedBatchNames = append(skippedBatchNames, canonicalToolName)
					}
					tc.Result = priorResult
					h.emit("tool_start", sessionID, tc)
					h.emit("tool_end", sessionID, tc)
					histPrior, _ := taskProgress.ObserveToolResult(canonicalToolName, tc)
					history.Add(map[string]any{"role": "tool", "tool_call_id": tc.ID, "content": histPrior})
					continue
				}
				executedBatchNames = append(executedBatchNames, canonicalToolName)

				if canonicalToolName == "update_plan" {
					if planExecutionRequest && approvedPlan != nil {
						tc.Result, tc.IsError = applyPlanProgress(plan, args, successfulPlanActions)
						if !tc.IsError {
							successfulPlanActions = 0
							h.setSessionPlan(sessionID, plan)
						}
					} else {
						tc.IsError = true
						tc.Result = "PLAN_NOT_APPROVED: cannot execute or update plan progress because no host-approved plan exists in this session."
					}
					tc.hostHandlerSuccess = !tc.IsError
					tc.hostExecution = &capabilities.OperationExecutionMeta{TaskID: sessionID, RequestID: requestID, OperationID: tcKey}
					h.emit("tool_start", sessionID, tc)
					h.emit("tool_end", sessionID, tc)
					executedToolCalls = append(executedToolCalls, tc)
					history.Add(map[string]any{"role": "tool", "tool_call_id": tc.ID, "content": tc.Result})
					if !tc.IsError {
						h.emit("plan", sessionID, plan)
					}
					continue
				}

				if canonicalToolName == "submit_plan" {
					tc.Result = "submit_plan is available only for a plan-only request."
					if planningRequest {
						if !hasSuccessfulInspection {
							tc.Result = "Inspect relevant project files with read-only tools before submitting a plan."
							tc.IsError = true
						} else if submitted, planErr := planFromSubmission(args); planErr != nil {
							tc.Result = planErr.Error()
							tc.IsError = true
							planSubmissionFailures++
						} else {
							submitted.ID = plan.ID
							submitted.CreatedAt = plan.CreatedAt
							plan = submitted
							planSubmitted = true
							h.setSessionPlan(sessionID, plan)
							tc.Result = fmt.Sprintf("Structured plan accepted: %q with %d ordered steps.", plan.Goal, len(plan.Steps))
							finalAnswer = fmt.Sprintf("Structured plan created for **%s** (%d steps). Detailed implementation steps and acceptance criteria are recorded in the Plan card.", plan.Goal, len(plan.Steps))
						}
					}
					if !planningRequest {
						tc.IsError = true
					}
					tc.hostHandlerSuccess = !tc.IsError
					tc.hostExecution = &capabilities.OperationExecutionMeta{TaskID: sessionID, RequestID: requestID, OperationID: tcKey}
					executedKeys[tcKey] = true
					persistedOpResults[tcKey] = tc.Result
					if journalErr := savePersistedExecutedKey(workspaceRoot, runConfig.SessionDir, sessionID, requestID, tcKey, canonicalToolName, tc.Result); journalErr != nil {
						return nil, fmt.Errorf("UNKNOWN_OUTCOME: operation journal update failed; automatic continuation stopped: %w", journalErr)
					}
					h.emit("tool_start", sessionID, tc)
					h.emit("tool_end", sessionID, tc)
					executedToolCalls = append(executedToolCalls, tc)
					history.Add(map[string]any{"role": "tool", "tool_call_id": tc.ID, "content": tc.Result})
					if planSubmitted {
						h.emit("plan", sessionID, plan)
					}
					continue
				}

				isCompletionTool := canonicalToolName == "attempt_completion" || canonicalToolName == "finish_task" || canonicalToolName == "complete_task" || canonicalToolName == "task_completed"
				if isCompletionTool {
					if planningRequest {
						tc.IsError = true
						tc.Result = "Plan-only request: do not call attempt_completion. Submit the inspected, actionable plan with submit_plan."
						h.emit("tool_start", sessionID, tc)
						h.emit("tool_end", sessionID, tc)
						executedToolCalls = append(executedToolCalls, tc)
						history.Add(map[string]any{"role": "tool", "tool_call_id": tc.ID, "content": tc.Result})
						continue
					}
					if planExecutionRequest && plan.CurrentStep < len(plan.Steps) {
						tc.IsError = true
						tc.Result = "Completion rejected: the approved plan still has unfinished steps. Finish each step with successful tool evidence and update_plan before completing."
						h.emit("tool_start", sessionID, tc)
						h.emit("tool_end", sessionID, tc)
						executedToolCalls = append(executedToolCalls, tc)
						history.Add(map[string]any{"role": "tool", "tool_call_id": tc.ID, "content": tc.Result})
						executedKeys[tcKey] = true
						continue
					}
					if !HasCompletionEvidence(BuildExecutionReceipts(executedToolCalls, h.capManager)) {
						tc.IsError = true
						tc.Result = "Completion rejected: no successful tool evidence supports this action request. Use an available tool first; never claim work that was not performed."
						h.emit("tool_start", sessionID, tc)
						h.emit("tool_end", sessionID, tc)
						executedToolCalls = append(executedToolCalls, tc)
						history.Add(map[string]any{"role": "tool", "tool_call_id": tc.ID, "content": tc.Result})
						continue
					}

					tc, didExecute, execErr := h.executeToolCallAfterHook(loopCtx, sessionID, sessionID, "", tc, nil)
					toolOutput := tc.Result
					executedToolCalls = append(executedToolCalls, tc)
					history.Add(map[string]any{
						"role":         "tool",
						"tool_call_id": tc.ID,
						"content":      toolOutput,
					})
					if !didExecute && execErr != nil {
						return nil, execErr
					}
					if !didExecute {
						continue
					}
					if execErr != nil {
						logger.Log("ERROR", "ReAct", fmt.Sprintf("Completion tool failed: %v", execErr))
						continue
					}

					resText := extractResultArg(args)
					if strings.TrimSpace(resText) != "" {
						finalAnswer = resText
					} else if strings.TrimSpace(parsedOutput.ContentText) != "" {
						finalAnswer = parsedOutput.ContentText
					} else {
						finalAnswer = toolOutput
					}
					completionPending = true
					h.emit("status", sessionID, "Completion recorded; running the TTG IDE quality gate before accepting it.")
					logger.Log("INFO", "ReAct", "Completion recorded; waiting for the quality gate before accepting it.")
					break
				}

				if tl != nil {
					tl.Log("tool_start", tc)
				}
				// Kiểm tra TOCTOU (Time-Of-Check to Time-Of-Use) cho đường dẫn tệp ngay trước thời điểm mở/thực thi công cụ.
				// LIVE-BUG-07: Với Assistant sandbox (.ttgide/assistant/workspace), các tool chỉ đọc (EffectRead) được phép
				// đọc trong thư mục dự án cha; mọi tool ghi/sửa vẫn bị khóa chặt trong workspaceRoot sandbox.
				toctouRoot := workspaceRoot
				if strings.HasSuffix(strings.ToLower(filepath.ToSlash(workspaceRoot)), "/.ttgide/assistant/workspace") {
					effs := capabilities.ResolveToolCallEffects(h.capManager, h.capManager.CanonicalToolName(tc.Name), args)
					pureRead := len(effs) > 0
					for _, e := range effs {
						if e != EffectRead {
							pureRead = false
							break
						}
					}
					if pureRead {
						toctouRoot = filepath.Clean(filepath.Join(workspaceRoot, "..", "..", ".."))
					}
				}
				if pathErr := VerifyWorkspaceTargetAtExecutionTime(toctouRoot, extractPathArg(args)); pathErr != nil {
					tc.IsError = true
					tc.Result = pathErr.Error()
					tc.hostExecution = &capabilities.OperationExecutionMeta{TaskID: sessionID, RequestID: requestID, OperationID: tcKey}
					rec := BuildExecutionReceipt(tc, h.capManager)
					rec.Metadata["op_key"] = tcKey
					tc.Receipt = &rec
					h.emit("tool_start", sessionID, tc)
					h.emit("tool_end", sessionID, tc)
					executedToolCalls = append(executedToolCalls, tc)
					history.Add(map[string]any{"role": "tool", "tool_call_id": tc.ID, "is_error": true, "content": tc.Result})
					continue
				}
				// The shared executor owns durable intent and live attempt fencing.
				attemptID := ""
				opCtx := capabilities.WithOperationExecutionMeta(loopCtx, capabilities.OperationExecutionMeta{
					TaskID:      sessionID,
					RequestID:   requestID,
					OperationID: tcKey,
					AttemptID:   attemptID,
				})
				if !isInspectionToolCall(tc) {
					opCtx = context.WithValue(opCtx, preparedToolKey{}, preparedTool{sessionID, requestID, tcKey, attemptID, canonicalToolName})
				}
				var didExecute bool
				var execErr error
				if IsERTBCanaryEnabled(runConfig) {
					didExecute = false // Registry rejection does not mean the handler started.
					tc, _, execErr = ExecuteERTBDirectCallViaHarness20WithManager(tc, h.capManager, func(c ToolCall) (ToolCall, bool, error) {
						outTC, did, errE := h.executeToolCallAfterHook(opCtx, sessionID, sessionID, "Checkpoint before: "+cleanGoal, c, &turnCP)
						didExecute = did
						return outTC, did, errE
					})
				} else {
					tc, didExecute, execErr = h.executeToolCallAfterHook(opCtx, sessionID, sessionID, "Checkpoint before: "+cleanGoal, tc, &turnCP)
				}
				if execErr != nil && strings.Contains(execErr.Error(), "UNKNOWN_OUTCOME") {
					return nil, execErr
				}
				if tc.Receipt != nil {
					attemptID = tc.Receipt.Metadata["attempt_id"]
				}
				rec := BuildExecutionReceipt(tc, h.capManager)
				rec.Metadata["op_key"] = tcKey
				rec.Metadata["attempt_id"] = attemptID
				tc.Receipt = &rec
				toolOutput := tc.Result
				if !tc.IsError && canonicalToolName == "tool_describe" {
					toolSchemas = appendDescribedToolSchemas(toolSchemas, toolOutput)
				}
				if !didExecute && execErr != nil {
					return nil, execErr
				}
				if !didExecute {
					executedToolCalls = append(executedToolCalls, tc)
					history.Add(map[string]any{"role": "tool", "tool_call_id": tc.ID, "content": tc.Result})
					continue
				}
				if turnCP != nil {
					plan.CheckpointID = turnCP.ID
				}

				if len(plan.Steps) > 0 && plan.CurrentStep < len(plan.Steps) && plan.Steps[plan.CurrentStep].Status != StatusExecuting {
					plan.Steps[plan.CurrentStep].Status = StatusExecuting
					plan.Steps[plan.CurrentStep].Error = ""
					h.setSessionPlan(sessionID, plan)
					h.emit("plan", sessionID, plan)
				}

				if planExecutionRequest && execErr == nil && canonicalToolName != "ask_question" && !strings.HasPrefix(canonicalToolName, "remember_") && plan.CurrentStep < len(plan.Steps) {
					successfulPlanActions++
				}
				if execErr == nil && isInspectionToolCall(tc) {
					hasSuccessfulInspection = true
				}
				if len(plan.Steps) > 0 && plan.CurrentStep < len(plan.Steps) {
					if execErr != nil {
						plan.Steps[plan.CurrentStep].Status = StatusFailed
						plan.Steps[plan.CurrentStep].Error = execErr.Error()
						h.setSessionPlan(sessionID, plan)
						h.emit("plan", sessionID, plan)
					}
				}
				executedToolCalls = append(executedToolCalls, tc)
				if !tc.IsError {
					actionRequired = true
				}
				if execErr != nil {
					logger.Log("ERROR", "Tool", fmt.Sprintf("Công cụ %s thất bại: %v", toolName, execErr))
				} else {
					logger.Log("INFO", "Tool", fmt.Sprintf("Hoàn thành công cụ: %s (kết quả %d bytes)", toolName, len(toolOutput)))
				}

				// Chỉ ghi nhận các công cụ thành công (!tc.IsError) vào executedKeys để chống chạy trùng khi retry.
				// Khi có thao tác sửa đổi file hoặc chạy lệnh, chỉ xóa các khóa đọc/kiểm tra (read-only) để AI đọc lại đĩa mới,
				// TUYỆT ĐỐI GIỮ NGUYÊN khóa của các thao tác có side effect đã thành công (như schedule, send_file, write_file).
				if !tc.IsError && tc.hostOutcome != capabilities.OutcomeUnknown && (tc.Receipt == nil || tc.Receipt.Outcome != capabilities.OutcomeUnknown) {
					if isMutatingToolCall(tc) || isDelegationToolName(canonicalToolName) || canonicalToolName == "git_action" || canonicalToolName == "execute_code" || isRunCommandToolCall(tc) {
						invalidateInspectionKeys(executedKeys)
						loopDetector.reset()
					}
					executedKeys[tcKey] = true
					persistedOpResults[tcKey] = toolOutput
					if isInspectionToolCall(tc) {
						if journalErr := savePersistedExecutedKey(workspaceRoot, runConfig.SessionDir, sessionID, requestID, tcKey, canonicalToolName, toolOutput); journalErr != nil {
							return nil, fmt.Errorf("UNKNOWN_OUTCOME: operation journal update failed; automatic continuation stopped: %w", journalErr)
						}
					}
				}

				// Ghi nhớ tệp vừa thao tác
				if p := extractPathArg(args); p != "" {
					resolved := h.resolveSessionArtifactPath(sessionID, p, toolOutput)
					h.sessions.recordTouchedFile(sessionID, resolved)
					if !tc.IsError && isArtifactToolCall(tc) {
						if _, seen := runArtifacts[resolved]; !seen {
							runArtifacts[resolved] = struct{}{}
							runArtifactOrder = append(runArtifactOrder, resolved)
						}
					}
				}
				if p := screenshotArtifactPath(canonicalToolName, args, toolOutput); p != "" {
					if _, seen := runArtifacts[p]; !seen {
						runArtifacts[p] = struct{}{}
						runArtifactOrder = append(runArtifactOrder, p)
					}
				}

				if tl != nil {
					tl.Log("tool_end", map[string]any{"id": tc.ID, "output": toolOutput, "error": execErr != nil})
				}

				histContent, _ := taskProgress.ObserveToolResult(canonicalToolName, tc)
				if canonicalToolName == "search_web" && !tc.IsError {
					histContent += adviseSearchCalendarMismatch(activeUserGoal, tc.Arguments)
				}
				history.Add(map[string]any{
					"role":         "tool",
					"tool_call_id": tc.ID,
					"name":         tc.Name,
					"is_error":     tc.IsError,
					"content":      histContent,
				})
				if execErr != nil && isTerminalToolPolicyError(toolOutput) {
					hasCallError = true
					finalAnswer = fmt.Sprintf("Tool `%s` was stopped by the security policy: %s\nThe agent stopped immediately instead of retrying the same blocked request.", canonicalToolName, compactText(toolOutput, 900))
					terminalToolFailure = true
					break
				}
			}
			if terminalToolFailure || completionPending {
				break
			}
		}

		h.applyVerifiedMemorySupersessionsFromBatch(ctx, sessionID, workspaceRoot, actionScope, executedToolCalls[turnToolStart:], history)
		if cpErr := h.saveResumableCheckpointWithSnapshot(buildCheckpointSnap(TaskStatePaused, "", 0, 0, false)); cpErr != nil {
			h.emit("status", sessionID, StatusFailed)
			return nil, cpErr
		}
		if runAfterTurnHook != nil {
			hookTaskID := "res_" + sessionID
			if resumedTask != nil && resumedTask.TaskID != "" {
				hookTaskID = resumedTask.TaskID
			}
			runAfterTurnHook(runTurnOffset+turn, hookTaskID)
		}
		if loopCtx.Err() != nil && !(researchPolicy() && errors.Is(loopCtx.Err(), context.DeadlineExceeded)) {
			_ = h.saveResumableCheckpointWithSnapshot(buildCheckpointSnap(TaskStateInterrupted, loopCtx.Err().Error(), 0, 0, false))
			h.emit("status", sessionID, StatusFailed)
			return plan, loopCtx.Err()
		}
		turnHadExecError := false
		for _, batchTC := range executedToolCalls[turnToolStart:] {
			if batchTC.IsError && !strings.Contains(batchTC.Result, "ACTION_OUT_OF_SCOPE") && !strings.Contains(batchTC.Result, "TARGET_OUT_OF_SCOPE") {
				turnHadExecError = true
				break
			}
		}
		if turnHadExecError {
			consecutiveToolErrorTurns++
			if consecutiveToolErrorTurns >= 2 && turn < runConfig.MaxTurns {
				_ = applyEscalationRoute("repeated_tool_execution_failure")
			}
		} else {
			consecutiveToolErrorTurns = 0
		}

		if notice := taskProgress.GuidanceNoticeWithBudget(turn, runConfig.MaxTurns); notice != "" && !terminalToolFailure && !completionPending {
			history.Add(map[string]any{
				"role":             "user",
				"content":          notice,
				"_transient_nudge": true,
				"_provenance":      "runtime_internal",
			})
		}

		postBatchReceipts := BuildExecutionReceipts(executedToolCalls, h.capManager)
		orch.RecordObservedBatch(turn, len(executedBatchNames), postBatchReceipts)
		var batchEvidence *HostStructuredEvidenceLedger
		evidenceCollected := false
		pivotSuggested := false
		if researchPolicy() && !terminalToolFailure && !completionPending {
			batchEvidence = BuildHostStructuredEvidenceLedger(postBatchReceipts)
			evidenceCollected = true
			ledger := batchEvidence
			observedStructuredResearch = ledger != nil
			if observedStructuredResearch {
				goalLedger.RecordTurnEvidence(postBatchReceipts, ledger, workspaceRoot, false)
				g := structuredResearchGoal(goalLedger)
				if g.ID != progressGoal {
					progressGoal = g.ID
					clear(matchedResearchResources)
					stalledResearchBatches = 0
				}
				newMatches := 0
				for _, ref := range g.VerifiedResources {
					if !isCountableGoalResource(ref) {
						continue
					}
					key := countableResourceIdentityKey(ref)
					if _, known := matchedResearchResources[key]; !known {
						matchedResearchResources[key] = struct{}{}
						newMatches++
					}
				}
				switch {
				case newMatches > 0:
					stalledResearchBatches = 0
				case len(executedBatchNames) > 0 || len(skippedBatchNames) > 0:
					stalledResearchBatches++
				}
				decision := orch.VerifyAndAdapt(h, DiagnosticPivotInput{
					SessionID: sessionID, Turn: turn, MaxTurns: runConfig.MaxTurns, PermissionMode: h.GetPermissionMode(),
					ActiveScope: actionScope, HostCeiling: taskAuth.HostCeiling, GoalLedger: goalLedger,
					Receipts: postBatchReceipts, ExecutedToolCalls: executedToolCalls, StructuredLedger: ledger,
					HaltedUncertain: haltedUncertain, AfterResearchBatch: true, MatchedProgress: newMatches,
					NoProgressBatches: stalledResearchBatches, NoProgressLimit: researchLimit,
				})
				switch {
				case decision.Pivot == PivotHaltUncertain:
					haltedUncertain = true
					if decision.Classification == FailureUncertainRead {
						researchStop = StopUnknownRead
					}
				case errors.Is(loopCtx.Err(), context.DeadlineExceeded):
					researchStop = StopResearchDeadline
				case decision.Classification == FailurePermissionOrScopeBlocked:
					researchStop = StopResearchPermission
				case decision.DiagnosticSummary == string(StopResearchNoProgress):
					researchStop = StopResearchNoProgress
				case decision.Pivot == PivotSynthesize:
					researchSynthesis = true
					if turn >= runConfig.MaxTurns {
						// The host can render verified records inside the last available turn.
						finalAnswer = renderAuthoritativeGoalDeliverable(g, ledger, activeUserGoal, "")
						naturalCompletion = true
						break
					}
				case decision.ShouldContinue && decision.NudgeMessage != "":
					pivotSuggested = true
					history.Add(map[string]any{"role": "user", "content": decision.NudgeMessage,
						"_transient_nudge": true, "_provenance": "runtime_internal"})
				}
				if researchStop != "" || haltedUncertain || naturalCompletion {
					break
				}
			}
		}
		if !orch.LegacyMode && !terminalToolFailure && !completionPending && turn < runConfig.MaxTurns &&
			(!harnessProfile.enabled() || !pivotSuggested) {
			if !evidenceCollected {
				batchEvidence = BuildHostStructuredEvidenceLedger(postBatchReceipts)
			}
			ledger := batchEvidence
			if ledger != nil && ledger.SearchRequestedCount > ledger.SearchVerifiedMatchedCount && ledger.FetchCalls == 0 &&
				!haltedUncertain && !hasUnknownOutcomeReceipt(postBatchReceipts) {
				// Advise the next turn without consuming a diagnostic pivot.
				// The pivot remains available if the model tries to stop early.
				history.Add(map[string]any{
					"role": "user",
					"content": fmt.Sprintf("[HOST EVIDENCE SHORTFALL] Search verified %d of %d requested records. Continue using an authorized structured source if available. Preserve the original criteria and do not infer timestamps from trending lists.",
						ledger.SearchVerifiedMatchedCount, ledger.SearchRequestedCount),
					"_transient_nudge": true, "_provenance": "runtime_internal",
				})
			}
		}
		if currentWireLogMode() == WireLogModeDiagnostic && goalLedger != nil && goalLedger.ActiveGoal != nil {
			g := goalLedger.ActiveGoal
			appendForensicDiagnostic(workspaceRoot, sessionID, "goal_snapshot", map[string]any{
				"turn": turn, "revision": goalLedger.Revision, "goal_id": g.ID, "status": g.Status,
				"target_count": g.Constraints.TargetCount, "time_window": g.Constraints.TimeWindow,
				"timestamp_field": g.Constraints.TimestampField, "verified_count": g.VerifiedCount,
			})
		}
		var validatedToolNames []string
		for _, tc := range parsedOutput.ToolCalls {
			validatedToolNames = append(validatedToolNames, tc.Name)
		}
		execListStr := "none"
		if len(executedBatchNames) > 0 {
			execListStr = strings.Join(executedBatchNames, ", ")
		}
		skipListStr := "none"
		if len(skippedBatchNames) > 0 {
			skipListStr = strings.Join(skippedBatchNames, ", ")
		}
		haltedUnknownListStr := "none"
		if len(haltedUnknownBatchNames) > 0 {
			haltedUnknownListStr = strings.Join(haltedUnknownBatchNames, ", ")
		}
		blockedDownstreamListStr := "none"
		if len(blockedDownstreamBatchNames) > 0 {
			blockedDownstreamListStr = strings.Join(blockedDownstreamBatchNames, ", ")
		}
		batchStatusLine := fmt.Sprintf(
			"VALIDATED=%d (%s) | EXECUTED=%d (%s) | SKIPPED_ALREADY_EXECUTED=%d (%s)",
			len(validatedToolNames), strings.Join(validatedToolNames, ", "),
			len(executedBatchNames), execListStr,
			len(skippedBatchNames), skipListStr,
		)
		if len(haltedUnknownBatchNames) > 0 || len(blockedDownstreamBatchNames) > 0 {
			batchStatusLine = fmt.Sprintf(
				"VALIDATED=%d (%s) | EXECUTED=%d (%s) | SKIPPED_ALREADY_EXECUTED=%d (%s) | HALTED_UNKNOWN_OUTCOME=%d (%s) | BLOCKED_DOWNSTREAM=%d (%s)",
				len(validatedToolNames), strings.Join(validatedToolNames, ", "),
				len(executedBatchNames), execListStr,
				len(skippedBatchNames), skipListStr,
				len(haltedUnknownBatchNames), haltedUnknownListStr,
				len(blockedDownstreamBatchNames), blockedDownstreamListStr,
			)
		}
		_, batchReason := VerifyEvidenceAgainstContract(contract, actionScope, postBatchReceipts)
		if !hostOwnsModelEvidence(ctx) {
			LogERTBTurnOrchestrationTrace(
				workspaceRoot,
				sessionID,
				turn,
				reqOutputMode.String(),
				orchModeSource,
				parsedOutput.ResolvedOutputMode,
				parsedOutput.GatewayModeSource,
				batchStatusLine,
				postBatchReceipts,
				fmt.Sprintf("CONTINUE_REACT_LOOP (%s)", batchReason),
			)
		}

		if terminalToolFailure {
			break
		}
		if failure := failureGuard.failure(); failure != "" {
			hasCallError = true
			finalAnswer = failure
			h.emit("status", sessionID, failure)
			break
		}
		if !(observedStructuredResearch && researchPolicy()) && !completionPending && !isTaskCompleted && progressTracker.stalled(executedToolCalls[turnToolStart:]) {
			hasCallError = true
			finalAnswer = "Tác vụ chưa hoàn tất: công cụ lặp lại cùng kết quả qua 4 lượt mà không có tiến độ mới. Đã dừng vòng lặp; hãy kiểm tra trạng thái ứng dụng hoặc điều chỉnh yêu cầu."
			h.emit("status", sessionID, finalAnswer)
			break
		}
		if len(parsedOutput.ToolCalls) == 1 && isProgrammaticToolCall(h.capManager, parsedOutput.ToolCalls[0].Name) {
			iterationBudget.Refund()
		}
		if isTaskCompleted || completionPending {
			break
		}
		if planningRequest && planSubmitted {
			break
		}

		consecutiveNoToolTurns = 0
		h.injectTodoContext(history, sessionID)
		if !observedStructuredResearch {
			history.CompactForRequest(runConfig.TokenLimit, runConfig.MaxOutputTokens, runConfig.CompactionThreshold, toolSchemas)
		}
	}
	if researchStop == "" && actionRequired && !isTaskCompleted && !completionPending && !naturalCompletion && !haltedUncertain && !(planningRequest && hasSuccessfulInspection && planSubmitted && len(plan.Steps) > 0) && !hasCallError {
		hasCallError = true
		if lastTurn >= runConfig.MaxTurns {
			turnBudgetExhausted = true
			finalAnswer = fmt.Sprintf("The agent reached its %d-model-turn limit without returning a final response. The tool results are preserved, but task completion was not confirmed.", runConfig.MaxTurns)
			for i := len(executedToolCalls) - 1; i >= 0; i-- {
				if executedToolCalls[i].IsError {
					finalAnswer += " Last tool error: " + compactText(executedToolCalls[i].Name+": "+executedToolCalls[i].Result, 700)
					break
				}
			}
		} else {
			finalAnswer = fmt.Sprintf("%s Run stopped at model turn %d of %d.", incompleteRunFailure(executedToolCalls), lastTurn, runConfig.MaxTurns)
		}
	}

	allBlockedByScope := len(executedToolCalls) > 0
	for _, etc := range executedToolCalls {
		if !etc.IsError || (!strings.Contains(etc.Result, "ACTION_OUT_OF_SCOPE") && !strings.Contains(etc.Result, "TARGET_OUT_OF_SCOPE")) {
			allBlockedByScope = false
			break
		}
	}
	if researchStop == "" && !hasCallError && !(planningRequest && planSubmitted && len(plan.Steps) > 0) && !(!actionRequired && allBlockedByScope && strings.TrimSpace(finalAnswer) != "") && len(executedToolCalls) > 0 && !HasCompletionEvidence(BuildExecutionReceipts(executedToolCalls, h.capManager)) && !haltedUncertain {
		hasCallError = true
		finalAnswer = incompleteRunFailure(executedToolCalls)
	}
	// 7. KIỂM THỬ & TỰ ĐỘNG SỬA LỖI (Verification & Self-Healing Loop)
	// The normal UI does not provide verifyCmd. Infer a safe project check after
	// successful file mutations so an agent cannot report an unbuilt change.
	if researchStop == "" && !orch.ShadowReplay && verifyCmd == "" && !hasCallError && !assistantSession && (!actionScope.Enforced || (actionScope.HasCapability(CapCommandExec) && !actionScope.DisallowCommandExec)) {
		if inferred := inferVerificationCommand(workspaceRoot, executedToolCalls); inferred != "" {
			verifyCmd = inferred
			if strings.TrimSpace(contract.GateCommand) == "" && isVerificationCommand(verifyCmd) {
				contract.GateCommand = verifyCmd
			}
			h.emit("status", sessionID, "Auto-selected post-edit verification: "+verifyCmd)
		}
	}
	alreadyVerifiedPostEdit := false
	if !orch.ShadowReplay && verifyCmd != "" {
		gateContract := contract
		if strings.TrimSpace(gateContract.GateCommand) == "" {
			gateContract.GateCommand = verifyCmd
		}
		_, alreadyVerifiedPostEdit, _ = verifyMandatoryGateCommand(gateContract, actionScope, BuildExecutionReceipts(executedToolCalls, h.capManager))
	}
	if output, okCmd := successfulVerificationCommand(executedToolCalls, verifyCmd); verifyCmd != "" && alreadyVerifiedPostEdit && okCmd {
		result := VerificationResult{Passed: true, Output: output}
		h.emit("status", sessionID, "Quality gate already passed from the successful command result.")
		h.emit("verification_passed", sessionID, result)
	}
	if verifyCmd != "" && !alreadyVerifiedPostEdit && !hasCallError && !haltedUncertain {
		h.emit("status", sessionID, StatusVerifying)
		res, vCalls, verifyErr := h.verifyCommandWithCalls(loopCtx, sessionID, verifyCmd)
		executedToolCalls = append(executedToolCalls, vCalls...)
		if verifyErr != nil {
			return plan, verifyErr
		}
		if res.Pending {
			return plan, fmt.Errorf("verification did not finish: %s", res.Error)
		}

		maxRepairs := runConfig.MaxRepairs
		if maxRepairs <= 0 {
			maxRepairs = 3
		}
		for !res.Passed && repairCount < maxRepairs {
			select {
			case <-loopCtx.Done():
				h.emit("status", sessionID, StatusFailed)
				return plan, loopCtx.Err()
			default:
			}

			repairCount++
			h.emit("status", sessionID, StatusRepairing)
			h.emit("verification_failed", sessionID, res)

			if tl != nil {
				tl.Log("self_healing_attempt", map[string]any{"attempt": repairCount, "error": res.Error})
			}

			repairPrompt := fmt.Sprintf("Verification failed with command: %s\nError output:\n%s\nPlease analyze the error, inspect relevant files, and apply necessary fixes to pass verification.", verifyCmd, res.Error)
			history.Add(map[string]any{
				"role":    "user",
				"content": repairPrompt,
			})

			repairStartTime := time.Now()
			parsedRepair, rErr := h.callModelOrFallbackWithConfig(loopCtx, sessionID, runConfig, history.messages, toolSchemas)
			if rErr != nil {
				return plan, fmt.Errorf("repair model request failed: %w", rErr)
			}
			repairDurationSec := int(time.Since(repairStartTime).Seconds())
			if repairDurationSec < 1 {
				repairDurationSec = 1
			}
			if parsedRepair.ThinkingText != "" {
				cleanTh := strings.TrimSpace(parsedRepair.ThinkingText)
				if cleanTh != "" {
					thinkingHistory = append(thinkingHistory, cleanTh)
					finalThinking = strings.Join(thinkingHistory, "\n\n---\n\n")
					h.emit("thought", sessionID, map[string]any{"text": cleanTh, "seconds": repairDurationSec})
				}
			}
			if len(parsedRepair.ToolCalls) == 0 {
				return plan, fmt.Errorf("repair model returned no action after verification failed: %s", res.Error)
			}
			for _, tc := range parsedRepair.ToolCalls {
				tc, didExecute, execErr := h.executeToolCall(loopCtx, sessionID, sessionID, "Checkpoint before verification repair", tc, &turnCP)
				if !didExecute {
					if execErr != nil {
						return plan, execErr
					}
					return plan, fmt.Errorf("repair tool was not executed: %s", tc.Result)
				}
				executedToolCalls = append(executedToolCalls, tc)
				history.Add(map[string]any{"role": "tool", "tool_call_id": tc.ID, "content": tc.Result})
			}

			res, vCallsRepair, verifyErr := h.verifyCommandWithCalls(loopCtx, sessionID, verifyCmd)
			executedToolCalls = append(executedToolCalls, vCallsRepair...)
			if verifyErr != nil {
				return plan, verifyErr
			}
			if res.Pending {
				return plan, fmt.Errorf("verification did not finish: %s", res.Error)
			}
		}

		if !res.Passed {
			if turnCP != nil && h.checkpoints != nil {
				if rollbackErr := h.rollbackCheckpointTruthfully(sessionID, turnCP); rollbackErr != nil {
					return plan, fmt.Errorf("verification failed; rollback failed or incomplete: %w", rollbackErr)
				}
			}
			return plan, fmt.Errorf("verification failed after %d repair attempt(s): %s", repairCount, res.Error)
		}

		if repairCount > 0 {
			autoLesson := fmt.Sprintf("Passed verification '%s' after %d repair attempt(s): %s", verifyCmd, repairCount, cleanGoal)
			h.RememberLesson(autoLesson)
			h.emit("status", sessionID, "Saved the successful repair as a long-term lesson.")
		}

		h.emit("verification_passed", sessionID, res)
	}
	if verifyCmd != "" && !hasCallError {
		finalAnswer = strings.TrimSpace(finalAnswer) + fmt.Sprintf("\n\nVerification passed: `%s`.", verifyCmd)
	}
	if completionPending {
		isTaskCompleted = true
		if verifyCmd == "" && hasFileMutation(executedToolCalls) {
			h.emit("status", sessionID, "Completion accepted from successful tool evidence; no deterministic quality gate was available.")
			logger.Log("INFO", "ReAct", "Task completion accepted from tool evidence without a deterministic quality gate.")
		} else {
			h.emit("status", sessionID, "Completion accepted after the quality gate and concrete tool evidence.")
			logger.Log("INFO", "ReAct", "Task completion accepted after the quality gate and concrete tool evidence.")
		}
	}

	// 8. TỔNG HỢP VÀ LÀM SẠCH KẾT QUẢ CUỐI CÙNG
	finalAnswer = strings.TrimSpace(finalAnswer)

	// Nếu finalAnswer rỗng nhưng các lượt trước AI đã có câu trả lời phân tích thực tế:
	if strings.TrimSpace(finalAnswer) == "" && strings.TrimSpace(latestAssistantText) != "" {
		finalAnswer = strings.TrimSpace(latestAssistantText)
	}

	// TỐI ƯU HIỆU NĂNG: Nếu các công cụ đã chạy xong thành công (mở app, chụp màn hình, chạy lệnh terminal...),
	// xuất báo cáo hoàn thành ngay lập tức mà không gọi thêm vòng lặp AI thứ 3!
	if strings.TrimSpace(finalAnswer) == "" && len(executedToolCalls) > 0 && !hasCallError {
		var sb strings.Builder
		hasFailures := false
		for _, tc := range executedToolCalls {
			if tc.IsError {
				hasFailures = true
				break
			}
		}
		if !hasFailures {
			sb.WriteString("✅ **Đã hoàn thành tác vụ:**\n\n")
			for _, tc := range executedToolCalls {
				if tc.Name == "run_command" {
					sb.WriteString(fmt.Sprintf("- Lệnh hệ thống: `%v` đã được thực thi thành công.\n", tc.Arguments["command"]))
				} else if p := extractPathArg(tc.Arguments); p != "" {
					sb.WriteString(fmt.Sprintf("- Thao tác trên file: `%s` (%s)\n", p, tc.Name))
				} else {
					sb.WriteString(fmt.Sprintf("- Công cụ `%s` đã hoàn thành.\n", tc.Name))
				}
			}
			finalAnswer = sb.String()
		}
	}

	if !hasCallError && !assistantSession && verifyCmd == "" && hasFileMutation(executedToolCalls) {
		finalAnswer = strings.TrimSpace(finalAnswer) + "\n\nVerification unavailable: no deterministic build or test command was found for this project."
	}

	if researchStop == "" && !haltedUncertain && strings.TrimSpace(finalAnswer) == "" && !hasCallError {
		logger.Log("INFO", "ReAct", "Kích hoạt lượt tổng hợp câu trả lời cuối cùng...")
		h.emit("status", sessionID, "Preparing the final response from verified tool results...")

		synthMessages, toolSummaryParts := synthesisContext(history.messages)

		var toolContextText string
		if len(toolSummaryParts) > 0 {
			toolContextText = fmt.Sprintf("\n[Kết quả thực thi từ các công cụ/terminal]:\n%s\n", strings.Join(toolSummaryParts, "\n---\n"))
		}

		synthPrompt := fmt.Sprintf("%sBased on the conversation history and tool execution results above, provide a clear, concise, professional response in the same language as the user's request: '%s'.\n"+
			"Guidelines:\n"+
			"1. Lead with a short **bold conclusion**, then give only the details needed to answer.\n"+
			"2. Clearly explain what was analyzed, implemented, or fixed, highlighting the key changes.\n"+
			"3. If any error occurred and was resolved during execution, briefly explain what happened and how you fixed it.\n"+
			"4. Keep the explanation natural, helpful, and concise. Do NOT output raw JSON, internal tool tags, or debug logs.",
			toolContextText, cleanGoal)
		if len(executedToolCalls) == 0 {
			synthPrompt = fmt.Sprintf("Please provide a clear, concise answer in the same language as the user's request: '%s'. Lead with a short **bold conclusion**. Do not include raw JSON, tool tags, or tool-trail narration.", cleanGoal)
		}
		synthMessages = append(synthMessages, map[string]any{
			"role":    "user",
			"content": synthPrompt,
		})

		synthStartTime := time.Now()
		synthResp, sErr := orch.ExecuteSynthesisTurn(loopCtx, h, sessionID, runConfig, synthMessages)
		synthDurationSec := int(time.Since(synthStartTime).Seconds())
		if synthDurationSec < 1 {
			synthDurationSec = 1
		}
		if sErr == nil {
			if synthResp.ThinkingText != "" {
				cleanTh := strings.TrimSpace(synthResp.ThinkingText)
				if cleanTh != "" {
					thinkingHistory = append(thinkingHistory, cleanTh)
					finalThinking = strings.Join(thinkingHistory, "\n\n---\n\n")
					h.emit("thought", sessionID, map[string]any{
						"text":    cleanTh,
						"seconds": synthDurationSec,
					})
				}
			}
			if strings.TrimSpace(synthResp.ContentText) != "" {
				finalAnswer = strings.TrimSpace(synthResp.ContentText)
			}
		}
	}

	// Nếu sau khi tổng hợp vẫn rỗng (mất mạng/timeout): Báo cáo TRUNG THỰC dựa trên sự kiện thực tế, KHÔNG tự ý bịa template khảo sát
	if strings.TrimSpace(finalAnswer) == "" {
		if len(executedToolCalls) > 0 {
			var sb strings.Builder
			hasFailures := false
			for _, tc := range executedToolCalls {
				if tc.IsError {
					hasFailures = true
					break
				}
			}

			if hasFailures {
				sb.WriteString(fmt.Sprintf("Execution of '%s' encountered one or more tool errors:\n\n", cleanGoal))
				for _, tc := range executedToolCalls {
					if tc.IsError {
						cmdName := tc.Arguments["command"]
						if cmdName == nil {
							cmdName = tc.Arguments["path"]
						}
						resSnippet := tc.Result
						if len(resSnippet) > 300 {
							resSnippet = resSnippet[:300] + "..."
						}
						sb.WriteString(fmt.Sprintf("- Tool `%s` (`%v`):\n```\n%s\n```\n", tc.Name, cmdName, resSnippet))
					}
				}
				sb.WriteString("\nCheck the provider configuration or review the full output in the Terminal panel.")
			} else {
				sb.WriteString(fmt.Sprintf("Completed the requested actions for '%s':\n\n", cleanGoal))
				for _, tc := range executedToolCalls {
					if tc.Name == "run_command" {
						sb.WriteString(fmt.Sprintf("- Command `%v`: completed.\n", tc.Arguments["command"]))
					} else if p := extractPathArg(tc.Arguments); p != "" {
						sb.WriteString(fmt.Sprintf("- Tool `%s`: `%s`\n", tc.Name, p))
					}
				}
			}
			finalAnswer = sb.String()
		} else {
			if strings.TrimSpace(latestAssistantText) != "" {
				finalAnswer = strings.TrimSpace(latestAssistantText)
			}
			if strings.TrimSpace(finalAnswer) == "" && strings.TrimSpace(latestAssistantText) != "" {
				finalAnswer = latestAssistantText
			}
			if strings.TrimSpace(finalAnswer) == "" {
				finalAnswer = "I did not make any changes. Please provide a specific request, or ask me to inspect the project and suggest a plan."
			}
		}
	}
	if !hasCallError && len(truncatedResponseParts) > 0 {
		finalAnswer = strings.Join(append(truncatedResponseParts, finalAnswer), "\n")
	}

	partialText := ""
	if hasCallError && shouldShowUnverifiedPartial(actionRequired, latestAssistantText) {
		partialText = strings.TrimSpace(latestAssistantText)
		if partialText != "" && !strings.Contains(finalAnswer, partialText) {
			finalAnswer = strings.TrimSpace(finalAnswer) + "\n\nLast model response (unverified):\n" + partialText
		}
	}

	if loopCtx.Err() != nil && !(researchStop == StopResearchDeadline && errors.Is(loopCtx.Err(), context.DeadlineExceeded)) {
		orch.PersistVerifiedTurnHistory(h, sessionID, history, finalAnswer, hasCallError, conversationalFastPath, activeUserMsg)
		return plan, loopCtx.Err()
	}

	turnReceipts := BuildExecutionReceipts(executedToolCalls, h.capManager)

	hostReport := BuildHostAuthoritativeReport(turnReceipts, userGoal, finalAnswer)
	if hostReport != nil {
		plan.AuthoritativeReport = hostReport
	}
	structuredLedger := BuildHostStructuredEvidenceLedger(turnReceipts)
	if structuredLedger != nil {
		plan.StructuredEvidence = structuredLedger
	}
	if explicitUserCalendarWindow(activeUserGoal) != "" && structuredLedger != nil && structuredLedger.SearchRequestedCount > 0 &&
		(goalLedger == nil || goalLedger.ActiveGoal == nil || goalLedger.ActiveGoal.IsConversational()) {
		goalLedger = ReconcileGoalLedgerTurn(goalLedger, GoalReconcileInput{
			SessionID: sessionID, TurnUserText: activeUserGoal, Contract: contract,
			EffectiveScope: actionScope, ExecutedToolCount: len(executedToolCalls),
		})
	}

	// Phase: Complete — Single Unified CompletionEvaluator reconciling GoalLedger,
	// CompletionContract, CompletionVerdict, Evidence-Bound Authoritative Rendering,
	// Plan, and Checkpoint BEFORE persisting session history (M5 Closure P0).
	unifiedCompletion := orch.FinalizeCompletion(lastTurn, UnifiedCompletionInput{
		SessionID:                sessionID,
		UserGoal:                 userGoal,
		FinalAnswer:              finalAnswer,
		WorkspaceRoot:            workspaceRoot,
		ConversationalFastPath:   conversationalFastPath,
		Contract:                 contract,
		Scope:                    actionScope,
		Receipts:                 turnReceipts,
		ExecutedToolCalls:        executedToolCalls,
		GoalLedger:               goalLedger,
		Todos:                    h.sessions.todoItems(sessionID),
		StructuredLedger:         structuredLedger,
		HostReport:               hostReport,
		HaltedUncertain:          haltedUncertain,
		TurnBudgetExhausted:      turnBudgetExhausted,
		IncompleteRecoveryReason: incompleteRecoveryReason,
		HasCallError:             hasCallError,
		ProviderFailure:          providerFailure,
		StopReason:               researchStop,
	})
	finalAnswer = unifiedCompletion.FinalAnswer
	finalVerdict := unifiedCompletion.Verdict
	appendForensicDiagnostic(workspaceRoot, sessionID, "terminal_state", map[string]any{
		"request_id": requestID, "transitions": orch.Trace, "task_status": unifiedCompletion.TaskStatus,
		"task_completed": unifiedCompletion.TaskCompleted, "stop_reason": unifiedCompletion.CheckpointReason,
		"provider_failure": providerFailure,
	})
	if unifiedCompletion.StopReason != "" {
		snap := buildCheckpointSnap(unifiedCompletion.CheckpointStatus, unifiedCompletion.CheckpointReason, 0, researchHeldRequests, researchUnknownUsage)
		snap.ConversationMessages = append(snap.ConversationMessages, map[string]any{"role": "assistant", "content": finalAnswer})
		if err := h.saveResumableCheckpointWithSnapshot(snap); err != nil {
			return nil, err
		}
	}
	// Persist session history strictly AFTER UnifiedCompletionEvaluator so follow-up
	// turns receive ONLY the host-verified answer (never fabricated claims/items).
	orch.PersistVerifiedTurnHistory(h, sessionID, history, finalAnswer, hasCallError && unifiedCompletion.StopReason == "", conversationalFastPath, activeUserMsg)
	if goalLedger != nil {
		h.sessions.setGoalLedger(sessionID, goalLedger)
		if goalLedger.ActiveGoal != nil || len(goalLedger.ArchivedGoals) > 0 || len(goalLedger.History) > 0 {
			plan.GoalLedger = CloneGoalLedger(goalLedger)
		}
	}
	if cs := history.CompactionState(); cs != nil && (cs.CompactionCount > 0 || cs.Revision > 0) {
		cs.SyncStructuredTaskState(h.sessions.todoItems(sessionID), h.sessions.plan(sessionID))
		if goalLedger != nil && (goalLedger.ActiveGoal != nil || len(goalLedger.ArchivedGoals) > 0) {
			cs.SyncGoalLedger(goalLedger)
		}
		for _, rec := range turnReceipts {
			cs.RecordExecutionReceipt(rec)
		}
		if persistErr := h.sessions.persistCompactionState(sessionID, cs); persistErr != nil {
			logger.Log("WARN", "Agent", fmt.Sprintf("Failed to persist session compaction state for %q: %v", sessionID, persistErr))
			h.emit("error", sessionID, fmt.Sprintf("SESSION_COMPACTION_PERSIST_FAILED: %v", persistErr))
		}
	}
	contractCopy := contract
	verdictCopy := finalVerdict
	plan.CompletionContract = &contractCopy
	plan.CompletionVerdict = &verdictCopy
	plan.Answer = finalAnswer
	plan.Thinking = finalThinking
	plan.ToolCalls = executedToolCalls
	plan.Artifacts = runArtifactOrder
	plan.ExecutionEvidenceVerified = unifiedCompletion.ExecutionEvidenceVerified
	plan.SemanticQuality = finalVerdict.SemanticQuality
	plan.VerificationCoverage = finalVerdict.VerificationCoverage
	plan.UnknownOutcome = unifiedCompletion.UnknownOutcome
	plan.TaskStatus = unifiedCompletion.TaskStatus
	plan.TaskCompleted = unifiedCompletion.TaskCompleted
	plan.ProviderFailure = providerFailure
	plan.StopReason = unifiedCompletion.StopReason
	if plan.StopReason == "" {
		if cpErr := h.saveResumableCheckpointWithSnapshot(buildCheckpointSnap(unifiedCompletion.CheckpointStatus, unifiedCompletion.CheckpointReason, 0, 0, false)); cpErr != nil && unifiedCompletion.TaskCompleted {
			return plan, cpErr
		}
	}

	pureComputeCalls := 0
	subagentCalls := 0
	for _, etc := range executedToolCalls {
		canon := etc.Name
		if h.capManager != nil {
			canon = h.capManager.CanonicalToolName(etc.Name)
		}
		if !etc.IsError {
			if canon == "execute_code" && capabilities.IsPureComputationExecuteCode(etc.Arguments) {
				pureComputeCalls++
			} else if canon == "spawn_subagent" {
				subagentCalls++
			}
		}
	}
	effectivenessAttribution := "model_direct"
	switch {
	case modelEscalated || subagentCalls > 0:
		effectivenessAttribution = "harness_model_escalation"
	case pureComputeCalls > 0 || len(executedToolCalls) > 0:
		effectivenessAttribution = "harness_tool_assisted"
	case adaptiveTokenScaled || lastTurn > 1:
		effectivenessAttribution = "harness_adaptive_recovery"
	}
	executionPath := effectivenessAttribution
	if conversationalFastPath {
		executionPath = "conversational_fast_path"
	}
	reasoningTel := map[string]any{
		"initial_model":                    initialModelID,
		"final_model":                      runConfig.Model,
		"model_escalated":                  modelEscalated,
		"escalation_reason":                escalationReason,
		"adaptive_token_scaled":            adaptiveTokenScaled,
		"final_max_output_tokens":          runConfig.MaxOutputTokens,
		"model_turns":                      lastTurn,
		"total_tool_calls":                 len(executedToolCalls),
		"pure_compute_calls":               pureComputeCalls,
		"subagent_calls":                   subagentCalls,
		"effectiveness_attribution":        effectivenessAttribution,
		"execution_path":                   executionPath,
		"task_status":                      plan.TaskStatus,
		"fast_path":                        conversationalFastPath,
		"prompt_projection_mode":           promptProjection.ProjectionMode,
		"prompt_cache_prefix_sha256":       promptProjection.CachePrefixSHA256,
		"prompt_prefix_tokens":             promptProjection.EstimatedPrefixTokens,
		"orchestrator_version":             orch.VersionLabel(),
		"orchestrator_mode_detail":         orch.OrchestrationModeDetail(),
		"orchestrator_phases":              orch.PhaseSequence(),
		"orchestrator_trace_count":         len(orch.Trace),
		"orchestrator_invalid_transitions": len(orch.InvalidTransitions),
		"shadow_replay":                    orch.ShadowReplay,
	}
	plan.ReasoningTelemetry = reasoningTel
	h.emit("assistant_reasoning_telemetry", sessionID, reasoningTel)

	if len(plan.Steps) > 0 {
		if (isTaskCompleted || plan.TaskCompleted) && planExecutionRequest && !planningRequest && !plan.UnknownOutcome && !hasCallError && finalVerdict.Accepted {
			for si := range plan.Steps {
				plan.Steps[si].Status = StatusSuccess
				plan.Steps[si].Error = ""
			}
			plan.CurrentStep = len(plan.Steps)
			plan.ApprovalStatus = PlanApprovalCompleted
			h.setSessionPlan(sessionID, plan)
		}
		h.emit("plan", sessionID, plan)
	}

	h.emit("answer", sessionID, map[string]any{
		"text":                      finalAnswer,
		"thinking":                  finalThinking,
		"toolCalls":                 executedToolCalls,
		"completed":                 plan.TaskCompleted,
		"taskStatus":                plan.TaskStatus,
		"stopReason":                plan.StopReason,
		"fastPath":                  conversationalFastPath,
		"executionEvidenceVerified": plan.ExecutionEvidenceVerified,
		"semanticQuality":           plan.SemanticQuality,
		"verificationCoverage":      plan.VerificationCoverage,
		"unknownOutcome":            plan.UnknownOutcome,
		"authoritativeReport":       plan.AuthoritativeReport,
		"structuredEvidence":        plan.StructuredEvidence,
		"providerFailure":           providerFailure,
		"partialText":               partialText,
	})

	if hasCallError && plan.StopReason == "" {
		h.emit("status", sessionID, StatusFailed)
		if tl != nil {
			tl.Log("session_failed", map[string]any{"status": StatusFailed, "error": finalAnswer, "providerFailure": providerFailure})
		}
		return plan, fmt.Errorf("%s", finalAnswer)
	}

	if haltedUncertain {
		h.emit("status", sessionID, StatusHaltedUncertain)
		if tl != nil {
			tl.Log("session_halted_uncertain", map[string]any{
				"status":        StatusHaltedUncertain,
				"taskStatus":    plan.TaskStatus,
				"taskCompleted": false,
				"answer":        finalAnswer,
			})
		}
		return plan, nil
	}

	if !hasCallError && plan.TaskCompleted && !plan.UnknownOutcome && finalVerdict.Accepted && finalVerdict.ExecutionEvidenceVerified && len(executedToolCalls) >= 2 {
		var firstFailed *ToolCall
		var recoveredBy *ToolCall
		for i := range executedToolCalls {
			if executedToolCalls[i].IsError && firstFailed == nil {
				firstFailed = &executedToolCalls[i]
			} else if !executedToolCalls[i].IsError && firstFailed != nil {
				recoveredBy = &executedToolCalls[i]
			}
		}
		if firstFailed != nil && recoveredBy != nil {
			errSnippet := compactText(strings.TrimSpace(firstFailed.Result), 140)
			lesson := fmt.Sprintf("[Auto-Reflexion] Khi `%s` gặp lỗi (%s), đã tự sửa sai thành công bằng `%s` (tác vụ: %s)", firstFailed.Name, errSnippet, recoveredBy.Name, compactText(cleanGoal, 90))
			h.RememberLesson(lesson)
		}
	}

	h.emit("status", sessionID, StatusSuccess)
	if tl != nil {
		tl.Log("session_success", map[string]any{"status": StatusSuccess, "answer": finalAnswer})
	}
	return plan, nil
}

// [appendDescribedToolSchemas] Tác dụng: Xử lý nghiệp vụ append described công cụ (Tool Call) schemas | Gọi tới: json.Unmarshal.
func appendDescribedToolSchemas(current []map[string]any, result string) []map[string]any {
	var payload struct {
		Schemas []map[string]any `json:"schemas"`
	}
	if err := json.Unmarshal([]byte(result), &payload); err != nil {
		return current
	}
	existing := make(map[string]bool, len(current)+len(payload.Schemas))
	for _, schema := range current {
		if function, ok := schema["function"].(map[string]any); ok {
			if name, ok := function["name"].(string); ok {
				existing[name] = true
			}
		}
	}
	for _, schema := range payload.Schemas {
		function, ok := schema["function"].(map[string]any)
		if !ok {
			continue
		}
		name, _ := function["name"].(string)
		if name != "" && !existing[name] {
			current = append(current, schema)
			existing[name] = true
		}
	}
	return current
}

// isMutatingToolName xác định công cụ có EffectFileWrite theo ToolDescriptor trong Capability Registry (Harness 2.0) hay không.
// [isMutatingToolName] Tác dụng: Kiểm tra điều kiện mutating công cụ (Tool Call) name | Tệp: internal/agent/runtime.go.
func isMutatingToolName(toolName string) bool {
	return capabilities.HasToolEffect(nil, toolName, nil, EffectFileWrite)
}

// [shouldShowUnverifiedPartial] Tác dụng: Kiểm tra điều kiện thực thi show unverified partial | Tệp: internal/agent/runtime.go.
func shouldShowUnverifiedPartial(actionRequired bool, text string) bool {
	if strings.TrimSpace(text) == "" {
		return false
	}
	return !actionRequired
}

// canAttemptCompletionSummaryRecovery is the canonical pre-summary-recovery gate (P14-LIVE-01).
// It enforces that a text-only summary recovery turn (tools=nil) may run ONLY when:
//  1. Verified receipts already satisfy the canonical completion contract & required outcomes.
//  2. Zero UNKNOWN_OUTCOME or uncertain mutations exist.
//  3. Zero pending plan steps, pending/in_progress todos, or unresolved trailing tool failures exist.
//  4. Pure read/discovery calls alone do NOT satisfy non-inspection action obligations.
func canAttemptCompletionSummaryRecovery(
	contract CompletionContract,
	scope ActionScope,
	executedToolCalls []ToolCall,
	receipts []ExecutionReceipt,
	haltedUncertain bool,
	planExecutionRequest bool,
	plan *Plan,
	todos []todoItem,
) (bool, string) {
	if len(executedToolCalls) == 0 {
		return false, "NO_EXECUTED_TOOL_CALLS"
	}
	if haltedUncertain {
		return false, "HALTED_UNCERTAIN_OUTCOME"
	}
	for _, etc := range executedToolCalls {
		if etc.hostOutcome == capabilities.OutcomeUnknown || strings.Contains(etc.Result, "UNKNOWN_OUTCOME") {
			return false, "UNKNOWN_MUTATION_OUTCOME_PRESENT"
		}
	}
	for _, rec := range receipts {
		if rec.Outcome == capabilities.OutcomeUnknown || (rec.Metadata != nil && rec.Metadata["recovery_state"] == string(OpStatusUnknownOutcome)) {
			return false, "UNKNOWN_RECEIPT_OUTCOME_PRESENT"
		}
	}
	if planExecutionRequest && plan != nil && plan.CurrentStep < len(plan.Steps) {
		return false, "PENDING_PLAN_STEPS"
	}
	for _, td := range todos {
		st := strings.ToLower(strings.TrimSpace(td.Status))
		if st == "" || st == "pending" || st == "in_progress" || st == "open" {
			return false, "PENDING_TODO_OBLIGATIONS"
		}
	}
	if executedToolCalls[len(executedToolCalls)-1].IsError {
		return false, "TRAILING_TOOL_EXECUTION_ERROR"
	}
	if !HasCompletionEvidence(receipts) {
		return false, "NO_VERIFIED_COMPLETION_RECEIPTS"
	}
	okEvidence, evReason := VerifyEvidenceAgainstContract(contract, scope, receipts)
	if !okEvidence {
		return false, "CONTRACT_UNSATISFIED:" + evReason
	}
	if IsHaltedUncertainReason(evReason) {
		return false, "UNCERTAIN_CONTRACT_VERDICT:" + evReason
	}
	// Reject summary recovery when ONLY read/discovery tools executed while a non-inspection action
	// expectation or mutating/external/execution obligation is active (prevents partial exploration
	// from triggering a fake completion summary).
	nonReadVerified := false
	for _, rec := range receipts {
		if !rec.Success || !rec.Verified {
			continue
		}
		for _, eff := range rec.Effects {
			if eff != EffectRead {
				nonReadVerified = true
				break
			}
		}
		if nonReadVerified {
			break
		}
	}
	isInspectionOnly := contract.Expectation == ExpectationInspectionReport || contract.Expectation == ExpectationDirectAnswer
	if !nonReadVerified && !isInspectionOnly {
		hasNonReadObligation := contract.RequiresAction ||
			contract.RequiresStateMutation ||
			contract.RequiresDeliverableArtifact ||
			contract.requireIDEDelegation ||
			contract.RequestedPatch != nil ||
			strings.TrimSpace(contract.GateCommand) != "" ||
			len(contract.TargetFiles) > 0 ||
			len(contract.ExpectedDeliverables) > 0 ||
			len(scope.ExpectedFileSHA256) > 0 ||
			contract.Expectation == ExpectationStateChange ||
			contract.Expectation == ExpectationDeliverableArtifact ||
			scope.HasCapability(CapProjectWrite) ||
			scope.HasCapability(CapScratchWrite) ||
			scope.HasCapability(CapExternalMutation) ||
			scope.HasCapability(CapScheduleWrite)
		if hasNonReadObligation {
			return false, "ONLY_READ_DISCOVERY_EXECUTED_ACTION_OBLIGATIONS_UNMET"
		}
	}
	return true, evReason
}

// [incompleteRunFailure] Tác dụng: Xử lý nghiệp vụ incomplete run failure | Gọi tới: isRunCommandToolName.
func incompleteRunFailure(toolCalls []ToolCall) string {
	failedIndex := -1
	for i := len(toolCalls) - 1; i >= 0; i-- {
		if toolCalls[i].IsError && isRunCommandToolName(toolCalls[i].Name) {
			failedIndex = i
			break
		}
	}
	if failedIndex < 0 {
		for i := len(toolCalls) - 1; i >= 0; i-- {
			if toolCalls[i].IsError {
				failedIndex = i
				break
			}
		}
	}
	if failedIndex >= 0 {
		call := toolCalls[failedIndex]
		name := call.Name
		if command, ok := call.Arguments["command"].(string); ok && strings.TrimSpace(command) != "" {
			name += " (`" + strings.TrimSpace(command) + "`)"
		}
		detail := strings.TrimSpace(call.Result)
		if detail == "" {
			return fmt.Sprintf("The requested action is incomplete: tool %s failed. No completion was verified.", name)
		}
		if runes := []rune(detail); len(runes) > 1000 {
			detail = string(runes[:1000]) + "…"
		}
		return fmt.Sprintf("The requested action is incomplete: tool %s failed: %s\nNo completion was verified.", name, detail)
	}
	if len(toolCalls) == 0 {
		return "The agent stopped before producing a tool action or a final response; no completion was verified."
	}
	last := toolCalls[len(toolCalls)-1]
	return fmt.Sprintf("The agent executed %d tool call(s), most recently %s, but stopped without returning a final response; no completion was verified.", len(toolCalls), last.Name)
}

// [injectIterationBudgetWarning] Tác dụng: Xử lý nghiệp vụ inject iteration budget warning | Gọi tới: budget.Max, budget.Used.
func injectIterationBudgetWarning(history *ContextHistory, budget *IterationBudget) bool {
	if history == nil || budget == nil || budget.Max() <= 1 {
		return false
	}
	notice := fmt.Sprintf("[SYSTEM NOTICE — iteration budget checkpoint] You have used %d of %d model iterations. Preserve durable progress and continue the task; do not stop solely because of this warning.", budget.Used(), budget.Max())
	for i := len(history.messages) - 1; i >= 0; i-- {
		message := history.messages[i]
		if role, _ := message["role"].(string); role != "tool" {
			continue
		}
		content, ok := message["content"].(string)
		if !ok {
			return false
		}
		message["content"] = content + "\n\n" + notice
		return true
	}
	return false
}

// [isProgrammaticToolCall] Tác dụng: Kiểm tra điều kiện programmatic công cụ (Tool Call) call | Gọi tới: manager.CanonicalToolName.
func isProgrammaticToolCall(manager *capabilities.Manager, name string) bool {
	if manager != nil {
		name = manager.CanonicalToolName(name)
	}
	name = strings.ToLower(strings.TrimSpace(name))
	return name == "execute_code" || name == "python" || name == "run_go"
}

// [isTerminalToolPolicyError] Tác dụng: Kiểm tra điều kiện cửa sổ dòng lệnh Terminal công cụ (Tool Call) policy lỗi phát sinh | Tệp: internal/agent/runtime.go.
func isTerminalToolPolicyError(result string) bool {
	lower := strings.ToLower(result)
	for _, marker := range []string{
		"local network urls are blocked",
		"private or reserved network address",
		"private or reserved network addresses are blocked",
		"only public http/https urls are allowed",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

// [sameToolArguments] Tác dụng: Xử lý nghiệp vụ same công cụ (Tool Call) arguments | Gọi tới: reflect.DeepEqual.
func sameToolArguments(a, b map[string]any) bool {
	return reflect.DeepEqual(a, b)
}

// [checkpointPaths] Tác dụng: Xử lý nghiệp vụ điểm sao lưu (Checkpoint) paths | Gọi tới: stringArg.
func checkpointPaths(toolName string, args map[string]any) []string {
	if idx := strings.LastIndex(toolName, ":"); idx >= 0 {
		toolName = toolName[idx+1:]
	}
	keys := []string{"path", "TargetFile", "targetFile", "AbsolutePath", "source", "destination", "target_path"}
	paths := make([]string, 0, len(keys))
	seen := make(map[string]bool)
	for _, key := range keys {
		path := stringArg(args, key)
		if path != "" && !seen[path] {
			paths = append(paths, path)
			seen[path] = true
		}
	}
	return paths
}

// [requiresActionApproval] Tác dụng: Kiểm tra yêu cầu phê duyệt quyền dựa trên ToolDescriptor và EffectKind thực tế của lệnh gọi.
func requiresActionApproval(toolName string, args map[string]any) bool {
	if idx := strings.LastIndex(toolName, ":"); idx >= 0 {
		toolName = toolName[idx+1:]
	}
	lower := strings.ToLower(strings.TrimSpace(toolName))
	if lower == "git_action" {
		return strings.EqualFold(toolActionArg(args), "commit")
	}
	if lower == "manage_task" {
		switch strings.ToLower(toolActionArg(args)) {
		case "kill", "kill_all", "send_input":
			return true
		default:
			return false
		}
	}
	var mgr *capabilities.Manager
	desc, ok := mgr.GetDescriptor(lower)
	if !ok || !desc.RequiresApproval {
		return false
	}
	// Chỉ yêu cầu phê duyệt khi lệnh gọi thực sự mang hiệu ứng biến đổi (không phải thao tác đọc trạng thái như schedule list, screenshot, mcp search)
	effects := capabilities.ResolveToolCallEffects(nil, lower, args)
	for _, eff := range effects {
		if eff == EffectSchedule || eff == EffectSystem || eff == EffectFileWrite || eff == EffectExternal {
			return true
		}
	}
	return false
}

func invalidateInspectionKeys(executedKeys map[string]bool) {
	for key := range executedKeys {
		prefix := strings.SplitN(key, ":", 2)[0]
		if isInspectionToolCall(ToolCall{Name: prefix}) || prefix == "run_command" {
			delete(executedKeys, key)
		}
	}
}

func isLiveInteractionTool(name string) bool {
	switch name {
	case "browser_control", "desktop_control", "agent_desktop", "computer_use", "launch_application":
		return true
	}
	return false
}

// [toolActionArg] Tác dụng: Xử lý nghiệp vụ công cụ (Tool Call) action arg | Gọi tới: stringArg.
func toolActionArg(args map[string]any) string {
	if action := stringArg(args, "action"); action != "" {
		return action
	}
	return stringArg(args, "Action")
}

// [stringArg] Tác dụng: Xử lý nghiệp vụ string arg | Tệp: internal/agent/runtime.go.
func stringArg(args map[string]any, key string) string {
	value, _ := args[key].(string)
	return value
}

// [extractActiveGoalForIntent] Tác dụng: Bóc tách đúng câu lệnh hiện tại của người dùng khỏi khối trích dẫn [Tin nhắn được reply — dữ liệu tham chiếu]: %q bằng bộ giải mã Go quoted string (`strconv.Unquote`) chuẩn xác, không bị đánh lừa nếu nội dung trích dẫn cũng chứa cụm "Yêu cầu hiện tại:".
func extractActiveGoalForIntent(goal string) string {
	s := strings.TrimSpace(goal)
	if s == "" {
		return ""
	}
	for _, prefix := range []string{
		"[Tin nhắn được reply — dữ liệu tham chiếu]:",
		"[Tin nhắn người dùng đang trả lời]:",
		"[Ngữ cảnh tin nhắn đang được Reply trên Telegram]:",
	} {
		if strings.HasPrefix(s, prefix) {
			rest := strings.TrimSpace(s[len(prefix):])
			if strings.HasPrefix(rest, "\"") {
				// Quét qua đúng chuỗi trích dẫn Go (%q) có xử lý escape \" và \\
				escaped := false
				quoteEnd := -1
				for i := 1; i < len(rest); i++ {
					if escaped {
						escaped = false
						continue
					}
					if rest[i] == '\\' {
						escaped = true
						continue
					}
					if rest[i] == '"' {
						quoteEnd = i
						break
					}
				}
				if quoteEnd > 0 {
					afterQuote := strings.TrimSpace(rest[quoteEnd+1:])
					for _, reqLabel := range []string{"Yêu cầu hiện tại:", "Yêu cầu phản hồi:", "Current request:"} {
						if strings.HasPrefix(afterQuote, reqLabel) {
							s = strings.TrimSpace(afterQuote[len(reqLabel):])
							break
						}
					}
				}
			}
		}
	}
	return s
}

// isInternalRuntimeMessage reports whether a conversation message is an internal host/runtime
// recovery or nudge message strictly by trusted metadata/provenance (never by string-matching
// prefixes of user message content).
func isInternalRuntimeMessage(m map[string]any) bool {
	if m == nil {
		return false
	}
	if nudge, _ := m["_transient_nudge"].(bool); nudge {
		return true
	}
	if prov, _ := m["_provenance"].(string); prov == "runtime_internal" || prov == "runtime_nudge" {
		return true
	}
	return false
}

// [isAssistantRuntimeSession] Tác dụng: Kiểm tra điều kiện Trợ lý đa năng bộ thực thi AgentRuntime phiên hội thoại (Session) | Tệp: internal/agent/runtime.go.
func isAssistantRuntimeSession(sessionID string) bool {
	s := strings.ToLower(strings.TrimSpace(sessionID))
	return strings.HasPrefix(s, "asst_") || strings.HasPrefix(s, "tg_") || strings.HasPrefix(s, "cron_asst_")
}

// [planProgressToolSchema] Tác dụng: Xử lý nghiệp vụ kế hoạch thực thi (Plan) progress công cụ (Tool Call) schema | Tệp: internal/agent/runtime.go.
func planProgressToolSchema() map[string]any {
	return map[string]any{
		"type": "function",
		"function": map[string]any{
			"name":        "update_plan",
			"description": "Report verified progress for the currently approved plan. Steps must be completed in order and only after successful tool results.",
			"parameters": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"step":   map[string]any{"type": "integer", "description": "One-based number of the current plan step."},
					"status": map[string]any{"type": "string", "enum": []string{"in_progress", "completed", "failed"}},
					"result": map[string]any{"type": "string", "description": "Short evidence-based outcome or failure reason."},
				},
				"required":             []string{"step", "status"},
				"additionalProperties": false,
			},
		},
	}
}

// [applyPlanProgress] Tác dụng: Áp dụng thay đổi cho kế hoạch thực thi (Plan) progress | Gọi tới: planStepNumber.
func applyPlanProgress(plan *Plan, args map[string]any, successfulActions int) (string, bool) {
	if plan == nil {
		return "Plan progress is unavailable.", true
	}
	stepNumber, ok := planStepNumber(args["step"])
	if !ok || stepNumber < 1 || stepNumber > len(plan.Steps) {
		return "The step number is invalid; use a one-based number from the approved plan.", true
	}
	stepIndex := stepNumber - 1
	if stepIndex != plan.CurrentStep {
		return fmt.Sprintf("Only the current plan step can be updated; the current step is %d.", plan.CurrentStep+1), true
	}
	status, _ := args["status"].(string)
	status = strings.ToLower(strings.TrimSpace(status))
	result, _ := args["result"].(string)
	result = strings.TrimSpace(result)
	switch status {
	case "in_progress":
		plan.Steps[stepIndex].Status = StatusExecuting
		plan.Steps[stepIndex].Error = ""
		return fmt.Sprintf("Step %d is now in progress.", stepNumber), false
	case "completed":
		if successfulActions < 1 {
			return "A step cannot be completed until at least one relevant tool has succeeded since the last progress update.", true
		}
		plan.Steps[stepIndex].Status = StatusSuccess
		plan.Steps[stepIndex].Error = ""
		plan.Steps[stepIndex].Result = result
		plan.CurrentStep++
		return fmt.Sprintf("Step %d is complete based on successful tool activity.", stepNumber), false
	case "failed":
		if result == "" {
			return "A failed step requires a short failure reason.", true
		}
		plan.Steps[stepIndex].Status = StatusFailed
		plan.Steps[stepIndex].Error = result
		return fmt.Sprintf("Step %d is marked failed; resolve or retry it before advancing.", stepNumber), false
	default:
		return "Status must be in_progress, completed, or failed.", true
	}
}

// [planStepNumber] Tác dụng: Xử lý nghiệp vụ kế hoạch thực thi (Plan) step number | Tệp: internal/agent/runtime.go.
func planStepNumber(value any) (int, bool) {
	switch number := value.(type) {
	case int:
		return number, true
	case int64:
		return int(number), true
	case float64:
		if number == float64(int(number)) {
			return int(number), true
		}
	}
	return 0, false
}

// [isInspectionTool] Tác dụng: Kiểm tra công cụ có EffectRead trong Capability Registry của Harness 2.0 hay không.
func isInspectionTool(toolName string) bool {
	return capabilities.HasToolEffect(nil, toolName, nil, EffectRead)
}

// [isArtifactToolCall] Tác dụng: Kiểm tra điều kiện tệp thành phẩm (Artifact) công cụ (Tool Call) call | Gọi tới: isMutatingToolCall, nestedResultsFromToolCall.
func isArtifactToolCall(call ToolCall) bool {
	if isMutatingToolCall(call) {
		return true
	}
	name := call.Name
	if idx := strings.LastIndex(name, ":"); idx >= 0 {
		name = name[idx+1:]
	}
	if strings.EqualFold(strings.TrimSpace(name), "send_file") {
		return true
	}
	for _, nested := range nestedResultsFromToolCall(call) {
		if !nested.IsError && strings.EqualFold(strings.TrimSpace(nested.Name), "send_file") {
			return true
		}
	}
	return false
}

// [AgentRuntime.resolveSessionArtifactPath] Tác dụng: Phân giải và đối chiếu phiên hội thoại (Session) tệp thành phẩm (Artifact) đường dẫn tệp | Gọi tới: filepath.IsAbs, os.Stat, info.IsDir, workingDir, GetWorkspaceRoot.
func (h *AgentRuntime) resolveSessionArtifactPath(sessionID, rawPath, toolOutput string) string {
	for _, prefix := range []string{
		"Successfully created and attached file to chat: ",
		"Successfully attached file to chat: ",
		"Successfully wrote file: ",
	} {
		if strings.HasPrefix(toolOutput, prefix) {
			rest := strings.TrimSpace(strings.TrimPrefix(toolOutput, prefix))
			if idx := strings.LastIndex(rest, " ("); idx > 0 && strings.HasSuffix(rest, " bytes)") {
				rest = strings.TrimSpace(rest[:idx])
			}
			if filepath.IsAbs(rest) {
				if info, err := os.Stat(rest); err == nil && !info.IsDir() {
					return rest
				}
			}
		}
	}
	p := strings.TrimSpace(rawPath)
	if p == "" {
		return ""
	}
	if filepath.IsAbs(p) {
		return p
	}
	if dir := h.sessions.lifecycle.workingDir(sessionID); dir != "" {
		cand := filepath.Join(dir, p)
		if info, err := os.Stat(cand); err == nil && !info.IsDir() {
			return cand
		}
		return cand
	}
	if h.contextEngine != nil && h.contextEngine.GetWorkspaceRoot() != "" {
		return filepath.Join(h.contextEngine.GetWorkspaceRoot(), p)
	}
	return p
}

// [isMutatingToolCall] Tác dụng: Kiểm tra điều kiện mutating công cụ (Tool Call) call | Gọi tới: isMutatingToolName, nestedResultsFromToolCall.
func isMutatingToolCall(call ToolCall) bool {
	if isMutatingToolName(call.Name) {
		return true
	}
	for _, nested := range nestedResultsFromToolCall(call) {
		if !nested.IsError && isMutatingToolName(nested.Name) {
			return true
		}
	}
	return false
}

// [isRunCommandToolCall] Tác dụng: Kiểm tra điều kiện run lệnh thực thi công cụ (Tool Call) call | Gọi tới: isRunCommandToolName, nestedResultsFromToolCall.
func isRunCommandToolCall(call ToolCall) bool {
	if isRunCommandToolName(call.Name) {
		return true
	}
	for _, nested := range nestedResultsFromToolCall(call) {
		if !nested.IsError && isRunCommandToolName(nested.Name) {
			return true
		}
	}
	return false
}

// [isInspectionToolCall] Tác dụng: Kiểm tra điều kiện inspection công cụ (Tool Call) call | Gọi tới: isInspectionTool, nestedResultsFromToolCall.
func isInspectionToolCall(call ToolCall) bool {
	if isInspectionTool(call.Name) {
		return true
	}
	for _, nested := range nestedResultsFromToolCall(call) {
		if !nested.IsError && isInspectionTool(nested.Name) {
			return true
		}
	}
	return false
}

// [nestedResultsFromToolCall] Tác dụng: Xử lý nghiệp vụ nested results from công cụ (Tool Call) call | Gọi tới: json.Unmarshal.
func nestedResultsFromToolCall(call ToolCall) []nestedToolResult {
	name := call.Name
	if idx := strings.LastIndex(name, ":"); idx >= 0 {
		name = name[idx+1:]
	}
	if call.IsError {
		return nil
	}
	if strings.EqualFold(name, "execute_code") {
		var summary struct {
			ToolCalls []nestedToolResult `json:"tool_calls"`
		}
		if json.Unmarshal([]byte(call.Result), &summary) != nil {
			return nil
		}
		return summary.ToolCalls
	}
	if !strings.EqualFold(name, "tool_call") {
		return nil
	}
	var nested []nestedToolResult
	if json.Unmarshal([]byte(call.Result), &nested) != nil {
		return nil
	}
	return nested
}

// [isDelegationToolName] Tác dụng: Kiểm tra điều kiện delegation công cụ (Tool Call) name | Tệp: internal/agent/runtime.go.
func isDelegationToolName(name string) bool {
	if idx := strings.LastIndex(name, ":"); idx >= 0 {
		name = name[idx+1:]
	}
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "ide_control", "spawn_subagent", "delegate_task":
		return true
	default:
		return false
	}
}

// [isCompletionToolName] Tác dụng: Kiểm tra điều kiện completion công cụ (Tool Call) name | Tệp: internal/agent/runtime.go.
func isCompletionToolName(name string) bool {
	if idx := strings.LastIndex(name, ":"); idx >= 0 {
		name = name[idx+1:]
	}
	switch name {
	case "attempt_completion", "finish_task", "complete_task", "task_completed":
		return true
	default:
		return false
	}
}

// [isRunCommandToolName] Tác dụng: Kiểm tra điều kiện run lệnh thực thi công cụ (Tool Call) name | Tệp: internal/agent/runtime.go.
func isRunCommandToolName(name string) bool {
	if idx := strings.LastIndex(name, ":"); idx >= 0 {
		name = name[idx+1:]
	}
	switch strings.ToLower(name) {
	case "run_command", "execute_command", "bash", "terminal":
		return true
	default:
		return false
	}
}

// extractResultArg trích xuất kết quả hoàn tất nhiệm vụ từ tham số của attempt_completion
// [extractResultArg] Tác dụng: Trích xuất thông tin result arg | Tệp: internal/agent/runtime.go.
func extractResultArg(args map[string]any) string {
	if args == nil {
		return ""
	}
	for _, k := range []string{"result", "Result", "content", "answer", "summary"} {
		if v, ok := args[k].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// -----------------------------------------------------------------------------
// Section: runtime_hooks.go
// -----------------------------------------------------------------------------

// RuntimeHooks mirrors the lifecycle seams exposed by Cline's Agent runtime.
// Hooks observe or stop work; tool authorization and checkpointing still run
// after BeforeTool and cannot be bypassed by a hook.
// [RuntimeHooks] Cấu trúc dữ liệu (struct) biểu diễn bộ thực thi AgentRuntime hooks (internal/agent/runtime.go).
type RuntimeHooks struct {
	BeforeRun   func(context.Context, string, string) error
	AfterRun    func(context.Context, string, *Plan, error)
	BeforeModel func(context.Context, string, []map[string]any, []map[string]any) error
	AfterModel  func(context.Context, string, *ParsedModelOutput, error)
	BeforeTool  func(context.Context, string, ToolCall) (allow bool, reason string, err error)
	AfterTool   func(string, ToolCall)
	OnEvent     func(AgentEvent)
}

// [AgentRuntime.SetRuntimeHooks] Tác dụng: Thiết lập cấu hình / giá trị cho bộ thực thi AgentRuntime hooks | Tệp: internal/agent/runtime.go.
func (h *AgentRuntime) SetRuntimeHooks(hooks RuntimeHooks) {
	h.hooksMu.Lock()
	h.hooks = hooks
	h.hooksMu.Unlock()
}

// [AgentRuntime.runtimeHooks] Tác dụng: Xử lý nghiệp vụ bộ thực thi AgentRuntime hooks | Tệp: internal/agent/runtime.go.
func (h *AgentRuntime) runtimeHooks() RuntimeHooks {
	h.hooksMu.RLock()
	defer h.hooksMu.RUnlock()
	return h.hooks
}

// -----------------------------------------------------------------------------
// Section: executor.go
// -----------------------------------------------------------------------------

// toolExecutor is the low-level capability adapter used only behind toolBroker.
// [toolExecutor] Cấu trúc dữ liệu (struct) biểu diễn công cụ (Tool Call) executor (internal/agent/runtime.go).
type toolExecutor struct {
	capManager *capabilities.Manager
}

// [newToolExecutor] Tác dụng: Khởi tạo đối tượng mới cho công cụ (Tool Call) executor | Tệp: internal/agent/runtime.go.
func newToolExecutor(capManager *capabilities.Manager) *toolExecutor {
	return &toolExecutor{capManager: capManager}
}

// [toolExecutor.execute] Tác dụng: Thực thi tác vụ execute | Gọi tới: Execute.
func (e *toolExecutor) execute(ctx context.Context, name string, args map[string]any) (string, error) {
	if e.capManager == nil {
		return "", fmt.Errorf("bộ quản lý công cụ (capability manager) chưa được khởi tạo")
	}
	return e.capManager.Execute(ctx, name, args)
}

// -----------------------------------------------------------------------------
// Section: iteration_budget.go & safety_gate.go (delegates to internal/agent/safety & sanitizer)
// -----------------------------------------------------------------------------

type IterationBudget = safety.IterationBudget

// [NewIterationBudget] Tác dụng: Khởi tạo đối tượng mới cho iteration budget | Gọi tới: safety.NewIterationBudget.
func NewIterationBudget(max int) *IterationBudget {
	return safety.NewIterationBudget(max)
}

// loopDetectionTracker ports Cline's per-run consecutive tool-call loop guard.
// [loopDetectionTracker] Cấu trúc dữ liệu (struct) biểu diễn loop detection tracker (internal/agent/runtime.go).
type loopDetectionTracker struct {
	softThreshold int
	hardThreshold int
	lastName      string
	lastSignature string
	count         int
}

// [loopDetectionResult] Cấu trúc dữ liệu (struct) biểu diễn loop detection result (internal/agent/runtime.go).
type loopDetectionResult struct {
	softWarning    bool
	hardEscalation bool
	count          int
}

// [newLoopDetectionTracker] Tác dụng: Khởi tạo đối tượng mới cho loop detection tracker | Tệp: internal/agent/runtime.go.
func newLoopDetectionTracker(softThreshold, hardThreshold int) *loopDetectionTracker {
	if softThreshold < 1 {
		softThreshold = 3
	}
	if hardThreshold <= softThreshold {
		hardThreshold = 5
	}
	return &loopDetectionTracker{softThreshold: softThreshold, hardThreshold: hardThreshold}
}

// [loopDetectionTracker.inspect] Tác dụng: Xử lý nghiệp vụ inspect | Gọi tới: json.Marshal.
func (t *loopDetectionTracker) inspect(name string, args map[string]any) loopDetectionResult {
	signature, err := json.Marshal(args)
	if err != nil {
		signature = []byte(fmt.Sprintf("%#v", args))
	}
	encoded := string(signature)
	if name == t.lastName && encoded == t.lastSignature {
		t.count++
	} else {
		t.lastName, t.lastSignature, t.count = name, encoded, 1
	}
	return loopDetectionResult{
		softWarning:    t.count == t.softThreshold,
		hardEscalation: t.count >= t.hardThreshold,
		count:          t.count,
	}
}

// [loopDetectionTracker.reset] Tác dụng: Đặt lại trạng thái reset | Tệp: internal/agent/runtime.go.
func (t *loopDetectionTracker) reset() {
	t.lastName, t.lastSignature, t.count = "", "", 0
}

type PermissionLevel = safety.PermissionLevel

const (
	PermReadOnly  = safety.PermReadOnly
	PermWrite     = safety.PermWrite
	PermDangerous = safety.PermDangerous
)

type SafetyGate = safety.SafetyGate

// [NewSafetyGate] Tác dụng: Khởi tạo đối tượng mới cho safety gate | Gọi tới: safety.NewSafetyGate.
func NewSafetyGate(mode string) *SafetyGate {
	return safety.NewSafetyGate(mode)
}

// appendSessionDescribedTools merges any schemas unlocked via tool_describe during the session into the active turn tools.
// [AgentRuntime.appendSessionDescribedTools] Tác dụng: Xử lý nghiệp vụ append phiên hội thoại (Session) described danh sách công cụ (Tools) | Gọi tới: h.buildOpenAIToolSchemas.
func (h *AgentRuntime) appendSessionDescribedTools(sessionID string, base []map[string]any) []map[string]any {
	if sessionID == "" {
		return base
	}
	h.toolScopeMu.RLock()
	unlocked := h.describedTools[sessionID]
	if len(unlocked) == 0 {
		h.toolScopeMu.RUnlock()
		return base
	}
	names := make(map[string]bool, len(unlocked))
	for k, v := range unlocked {
		if v {
			names[k] = true
		}
	}
	h.toolScopeMu.RUnlock()

	existing := make(map[string]bool, len(base))
	for _, s := range base {
		if fn, ok := s["function"].(map[string]any); ok {
			if n, _ := fn["name"].(string); n != "" {
				existing[n] = true
			}
		}
	}
	out := append([]map[string]any(nil), base...)
	for _, s := range h.buildOpenAIToolSchemas(true) {
		fn, _ := s["function"].(map[string]any)
		n, _ := fn["name"].(string)
		if names[n] && !existing[n] {
			out = append(out, s)
			existing[n] = true
		}
	}
	return out
}

// AssistantWorkspaceFactory reuses the configured isolated worker workspace builder.
// [AgentRuntime.AssistantWorkspaceFactory] Tác dụng: Xử lý nghiệp vụ Trợ lý đa năng không gian làm việc (Workspace) factory | Gọi tới: h.subagentWorkspaceFactorySnapshot.
func (h *AgentRuntime) AssistantWorkspaceFactory() SubagentWorkspaceFactory {
	return h.subagentWorkspaceFactorySnapshot()
}
