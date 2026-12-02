// File: internal/agent/orchestrator_v2.go
// Purpose: Option B M5/M6 OrchestratorV2 — explicit 9-phase modular agent orchestration
//          state machine owning lifecycle transitions, recorded offline Shadow Replay,
//          tool discovery, capability negotiation, observation, diagnostic pivoting,
//          unified completion evaluation, and verified history persistence over the
//          SINGLE shared execution engine:
//
//          Understand -> Plan -> Discover -> Authorize -> Execute -> Observe -> Verify -> Adapt -> Complete
//
// Invariants:
//   - Reuses PromptProjector, ConversationalFastPath, GoalLedger, AdaptiveToolBroker,
//     PermissionNegotiator, DiagnosticPivotEngine, UnifiedCompletionEvaluator, and the
//     SINGLE existing Shared Execution Engine (PreparedOperation, RegistryBinding,
//     Typed Dataflow, ResearchHarness20, WAL, idempotency, exactly-once).
//   - Zero duplicate execution engines, registries, parsers, WALs, or databases.
//   - Compatibility/rollback switch (`UseLegacyOrchestrator` / `TTG_HARNESS_ORCHESTRATOR_LEGACY=1`):
//     honestly documented as an orchestration compatibility mode that disables
//     DiagnosticPivotEngine multi-strategy pivoting (reverting to bounded legacy
//     continuation) while preserving the single shared execution engine and M1-M4 safety
//     foundations (PromptProjector, GoalLedger, ToolBroker, Unified CompletionEvaluator).
//   - True Offline Shadow/Replay mode (`ShadowReplayMode` + `ShadowReplayRecording`):
//     consumes ONLY recorded model responses, recorded tool results, and recorded receipts,
//     blocking ALL live model API calls, live network tools, live MCP dispatch, mutations,
//     and duplicate side effects (verified at 0 outbound HTTP requests).

package agent

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"
	"ttgide/internal/capabilities"
)

// OrchestratorPhase represents one explicit stage in the Option B OrchestratorV2 state machine.
type OrchestratorPhase string

const (
	PhaseUnderstand OrchestratorPhase = "Understand"
	PhasePlan       OrchestratorPhase = "Plan"
	PhaseDiscover   OrchestratorPhase = "Discover"
	PhaseAuthorize  OrchestratorPhase = "Authorize"
	PhaseExecute    OrchestratorPhase = "Execute"
	PhaseObserve    OrchestratorPhase = "Observe"
	PhaseVerify     OrchestratorPhase = "Verify"
	PhaseAdapt      OrchestratorPhase = "Adapt"
	PhaseComplete   OrchestratorPhase = "Complete"
)

// allowedOrchestratorTransitions defines the valid deterministic state-machine edges.
var allowedOrchestratorTransitions = map[OrchestratorPhase]map[OrchestratorPhase]bool{
	PhaseUnderstand: {PhasePlan: true, PhaseDiscover: true, PhaseComplete: true},
	PhasePlan:       {PhaseDiscover: true, PhaseComplete: true},
	PhaseDiscover:   {PhaseAuthorize: true, PhaseVerify: true, PhaseComplete: true, PhaseDiscover: true},
	PhaseAuthorize:  {PhaseExecute: true, PhaseDiscover: true, PhaseVerify: true, PhaseComplete: true},
	PhaseExecute:    {PhaseObserve: true, PhaseComplete: true},
	PhaseObserve:    {PhaseDiscover: true, PhaseVerify: true, PhaseComplete: true},
	PhaseVerify:     {PhaseAdapt: true, PhaseComplete: true, PhaseDiscover: true},
	PhaseAdapt:      {PhaseDiscover: true, PhaseComplete: true},
	PhaseComplete:   {},
}

// OrchestratorTraceEvent records one deterministic state-machine transition for auditability,
// self-diagnostics, and replay verification.
type OrchestratorTraceEvent struct {
	Turn      int               `json:"turn"`
	Phase     OrchestratorPhase `json:"phase"`
	Detail    string            `json:"detail,omitempty"`
	Timestamp time.Time         `json:"timestamp"`
}

// ShadowReplayToolResult holds one host-recorded tool result and optional receipt
// replayed deterministically without dispatching live tools, network requests, or mutations.
type ShadowReplayToolResult struct {
	CallID   string                     `json:"callId,omitempty"`
	ToolName string                     `json:"toolName"`
	Result   string                     `json:"result"`
	IsError  bool                       `json:"isError,omitempty"`
	Outcome  capabilities.EffectOutcome `json:"outcome,omitempty"`
	Receipt  *ExecutionReceipt          `json:"receipt,omitempty"`
}

// ShadowReplayTurn holds one recorded model response turn and its recorded tool outcomes.
type ShadowReplayTurn struct {
	ModelOutput *ParsedModelOutput       `json:"modelOutput"`
	ToolResults []ShadowReplayToolResult `json:"toolResults,omitempty"`
}

// ShadowReplayRecording supplies recorded model responses, tool results, and receipts
// for deterministic zero-outbound-request offline Shadow/Replay verification.
type ShadowReplayRecording struct {
	Turns []ShadowReplayTurn `json:"turns"`
}

// OrchestratorV2 coordinates the 9-phase agent lifecycle while delegating all live tool
// execution to the single shared execution engine in AgentRuntime.
type OrchestratorV2 struct {
	SessionID          string
	RequestID          string
	LegacyMode         bool
	ShadowReplay       bool
	ReplayRecording    *ShadowReplayRecording
	Phase              OrchestratorPhase
	Trace              []OrchestratorTraceEvent
	InvalidTransitions []string
	Negotiator         *PermissionNegotiator
	PivotEngine        *DiagnosticPivotEngine

	replayTurnCursor    int
	activeReplayTurnIdx int
	usedReplayToolSlots map[int]bool
}

// IsLegacyOrchestratorEnabled evaluates the M5/M6 orchestration compatibility switch cleanly.
func IsLegacyOrchestratorEnabled(cfg AgentRuntimeConfig) bool {
	if cfg.UseLegacyOrchestrator {
		return true
	}
	v := strings.TrimSpace(os.Getenv("TTG_HARNESS_ORCHESTRATOR_LEGACY"))
	return v == "1" || strings.EqualFold(v, "true")
}

// NewOrchestratorV2 constructs a per-run OrchestratorV2 state machine.
func NewOrchestratorV2(sessionID, requestID string, cfg AgentRuntimeConfig) *OrchestratorV2 {
	return &OrchestratorV2{
		SessionID:           sessionID,
		RequestID:           requestID,
		LegacyMode:          IsLegacyOrchestratorEnabled(cfg),
		ShadowReplay:        cfg.ShadowReplayMode,
		ReplayRecording:     cfg.ShadowReplayRecording,
		Phase:               PhaseUnderstand,
		Negotiator:          newPermissionNegotiator(),
		PivotEngine:         newDiagnosticPivotEngine(2),
		activeReplayTurnIdx: -1,
		usedReplayToolSlots: make(map[int]bool),
	}
}

// Transition validates and records a deterministic phase transition in the trace log.
func (o *OrchestratorV2) Transition(turn int, phase OrchestratorPhase, detail string) {
	if o == nil {
		return
	}
	if len(o.Trace) > 0 {
		prev := o.Phase
		if nexts, ok := allowedOrchestratorTransitions[prev]; ok && !nexts[phase] {
			o.InvalidTransitions = append(o.InvalidTransitions, fmt.Sprintf("turn=%d:%s->%s", turn, prev, phase))
		}
	}
	o.Phase = phase
	o.Trace = append(o.Trace, OrchestratorTraceEvent{
		Turn:      turn,
		Phase:     phase,
		Detail:    detail,
		Timestamp: time.Now().UTC(),
	})
}

// VersionLabel returns "legacy_killswitch" (compatibility mode) or "orchestrator_v2".
func (o *OrchestratorV2) VersionLabel() string {
	if o == nil || o.LegacyMode {
		return "legacy_killswitch"
	}
	return "orchestrator_v2"
}

// OrchestrationModeDetail states the exact operational scope of the active mode honestly.
func (o *OrchestratorV2) OrchestrationModeDetail() string {
	if o == nil || o.LegacyMode {
		return "compatibility_mode:disables_diagnostic_pivot_engine_uses_bounded_legacy_continuation_on_single_execution_engine"
	}
	if o.ShadowReplay {
		return "orchestrator_v2_offline_shadow_replay:recorded_model_and_tools_only_zero_outbound_requests"
	}
	return "orchestrator_v2_active:9_phase_lifecycle_with_diagnostic_pivot_engine_and_unified_completion_evaluator"
}

// PhaseSequence returns the ordered list of phase names traversed during this run.
func (o *OrchestratorV2) PhaseSequence() []string {
	if o == nil || len(o.Trace) == 0 {
		return nil
	}
	out := make([]string, 0, len(o.Trace))
	for _, ev := range o.Trace {
		out = append(out, string(ev.Phase))
	}
	return out
}

// ExecuteModelTurn owns model turn dispatch. In ShadowReplayMode, it strictly serves
// recorded ParsedModelOutput from ReplayRecording and NEVER invokes a live model provider.
func (o *OrchestratorV2) ExecuteModelTurn(
	ctx context.Context,
	h *AgentRuntime,
	turn int,
	sessionID string,
	history *ContextHistory,
	activeTurnTools []map[string]any,
	requireNativeCall bool,
	runConfig AgentRuntimeConfig,
	runtimeNotice string,
) (*ParsedModelOutput, AgentRuntimeConfig, error) {
	if o != nil && o.ShadowReplay {
		if o.ReplayRecording == nil || o.replayTurnCursor >= len(o.ReplayRecording.Turns) {
			return nil, runConfig, fmt.Errorf("SHADOW_REPLAY_LIVE_PROVIDER_BLOCKED: no recorded model turn %d available; live model API calls are forbidden in ShadowReplayMode", turn)
		}
		idx := o.replayTurnCursor
		o.replayTurnCursor++
		o.activeReplayTurnIdx = idx
		o.usedReplayToolSlots = make(map[int]bool)
		recTurn := o.ReplayRecording.Turns[idx]
		if recTurn.ModelOutput == nil {
			return nil, runConfig, fmt.Errorf("SHADOW_REPLAY_LIVE_PROVIDER_BLOCKED: recorded turn %d has nil ModelOutput", idx)
		}
		outCopy := *recTurn.ModelOutput
		if len(recTurn.ModelOutput.ToolCalls) > 0 {
			outCopy.ToolCalls = append([]ToolCall(nil), recTurn.ModelOutput.ToolCalls...)
		}
		if outCopy.FinishReason == "" {
			outCopy.FinishReason = "stop"
		}
		if outCopy.GatewayModeSource == "" {
			outCopy.GatewayModeSource = "shadow_replay_recorded"
		}
		return &outCopy, runConfig, nil
	}
	return h.callModelWithRecoveryRoute(ctx, sessionID, history, activeTurnTools, requireNativeCall, runConfig, runtimeNotice)
}

// ExecuteSynthesisTurn owns fallback synthesis dispatch. In ShadowReplayMode, live provider
// calls are strictly forbidden (returns SHADOW_REPLAY_LIVE_PROVIDER_BLOCKED).
func (o *OrchestratorV2) ExecuteSynthesisTurn(
	ctx context.Context,
	h *AgentRuntime,
	sessionID string,
	runConfig AgentRuntimeConfig,
	messages []map[string]any,
) (*ParsedModelOutput, error) {
	if o != nil && o.ShadowReplay {
		return nil, fmt.Errorf("SHADOW_REPLAY_LIVE_PROVIDER_BLOCKED: live synthesis call blocked in ShadowReplayMode")
	}
	return h.callModelOrFallbackWithConfig(ctx, sessionID, runConfig, messages, nil)
}

// DiscoverTurnTools (Phase: Discover) computes the active tool schemas for the current turn
// using AdaptiveToolBroker JIT schema hydration without granting permissions.
func (o *OrchestratorV2) DiscoverTurnTools(
	h *AgentRuntime,
	turn int,
	baseSchemas []map[string]any,
	scopeLocked bool,
	planningRequest bool,
	hasCallerPinnedScope bool,
	taskAuth TaskAuthorization,
	actionScope ActionScope,
	resumedPermScope *TaskPermissionScope,
) []map[string]any {
	o.Transition(turn, PhaseDiscover, fmt.Sprintf("scopeLocked=%t planning=%t", scopeLocked, planningRequest))
	activeTurnTools := h.appendSessionDescribedTools(o.SessionID, baseSchemas)
	if scopeLocked && !planningRequest {
		allowNegotiableHydration := taskAuth.AllowInteractiveUpgrade &&
			!hasCallerPinnedScope &&
			!o.Negotiator.IsRevoked() &&
			h.taskAuthorizationHandlerSnapshot() != nil
		activeTurnTools = h.filterToolSchemasForActiveTurn(o.SessionID, activeTurnTools, actionScope, taskAuth.HostCeiling, allowNegotiableHydration)
	}
	if resumedPermScope != nil {
		filtered := make([]map[string]any, 0, len(activeTurnTools))
		for _, ts := range activeTurnTools {
			if fn, ok := ts["function"].(map[string]any); ok {
				if nm, ok := fn["name"].(string); ok && resumedPermScope.AllowsTool(nm) {
					filtered = append(filtered, ts)
				}
			}
		}
		activeTurnTools = filtered
	}
	return activeTurnTools
}

// AuthorizeBatchForExecution (Phase: Authorize) performs Turn 2+ tool-driven capability
// negotiation strictly within HostCeiling before delegating to the single shared validator.
func (o *OrchestratorV2) AuthorizeBatchForExecution(
	ctx context.Context,
	h *AgentRuntime,
	turn int,
	workspaceRoot string,
	calls []ToolCall,
	taskAuth *TaskAuthorization,
	actionScope ActionScope,
	planningRequest bool,
	hasCallerPinnedScope bool,
) (updatedScope ActionScope, negotiated bool, newlyGranted []ActionCapability) {
	o.Transition(turn, PhaseAuthorize, fmt.Sprintf("batch_tools=%d", len(calls)))
	updatedScope = actionScope
	if len(calls) == 0 || taskAuth == nil || !taskAuth.AllowInteractiveUpgrade || planningRequest || hasCallerPinnedScope || o.Negotiator.IsRevoked() {
		return updatedScope, false, nil
	}
	missingCaps, batchTargets := h.MissingCapabilitiesForToolBatch(o.SessionID, calls, actionScope, taskAuth.HostCeiling)
	if len(missingCaps) == 0 {
		return updatedScope, false, nil
	}
	proposedExp := ExpectationInspectionReport
	for _, mc := range missingCaps {
		if mc != CapProjectRead && mc != CapCommandExec {
			proposedExp = ExpectationStateChange
			break
		}
	}
	approved, grantedCaps, authErr := o.Negotiator.NegotiateCapabilities(ctx, h, taskAuth, TaskAuthorizationRequest{
		SessionID:             o.SessionID,
		RequestID:             o.RequestID,
		PermissionMode:        h.GetPermissionMode(),
		WorkspaceRoot:         workspaceRoot,
		ProposedExpectation:   proposedExp,
		RequestedCapabilities: missingCaps,
		RequestedTargets:      batchTargets,
	})
	appendForensicDiagnostic(workspaceRoot, o.SessionID, "permission_negotiation", map[string]any{
		"turn": turn, "requested": missingCaps, "approved": approved,
		"granted": grantedCaps, "handler_error": authErr != nil,
	})
	if authErr == nil && approved && len(grantedCaps) > 0 {
		updatedScope = applyNegotiatedCapabilitiesToScope(actionScope, taskAuth.TrustedTaskScope, taskAuth.HostCeiling, grantedCaps)
		updatedScope.SessionID = o.SessionID
		updatedScope.RequestID = o.RequestID
		return updatedScope, true, grantedCaps
	}
	return updatedScope, false, nil
}

func isExternalOrNetworkToolName(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	if strings.HasPrefix(lower, "mcp__") {
		return true
	}
	switch lower {
	case "fetch_web_request", "search_web", "web_search", "browser_control", "send_file", "send_message", "telegram_send":
		return true
	}
	return strings.HasPrefix(lower, "http_") || strings.HasPrefix(lower, "web_") || strings.HasPrefix(lower, "browser_")
}

func (o *OrchestratorV2) matchRecordedToolResult(tc ToolCall) (ShadowReplayToolResult, bool) {
	if o == nil || o.ReplayRecording == nil || o.activeReplayTurnIdx < 0 || o.activeReplayTurnIdx >= len(o.ReplayRecording.Turns) {
		return ShadowReplayToolResult{}, false
	}
	recorded := o.ReplayRecording.Turns[o.activeReplayTurnIdx].ToolResults
	// Pass 1: exact CallID match.
	if strings.TrimSpace(tc.ID) != "" {
		for i, r := range recorded {
			if o.usedReplayToolSlots[i] {
				continue
			}
			if strings.TrimSpace(r.CallID) != "" && r.CallID == tc.ID {
				o.usedReplayToolSlots[i] = true
				return r, true
			}
		}
	}
	// Pass 2: tool name match in recorded order.
	wantName := strings.ToLower(strings.TrimSpace(tc.Name))
	for i, r := range recorded {
		if o.usedReplayToolSlots[i] {
			continue
		}
		if strings.ToLower(strings.TrimSpace(r.ToolName)) == wantName {
			o.usedReplayToolSlots[i] = true
			return r, true
		}
	}
	return ShadowReplayToolResult{}, false
}

// ReplayOrSuppressToolBatch (Phase: Execute guard) enforces strict zero-outbound offline
// Shadow/Replay execution. In ShadowReplayMode:
//   - Returns executable = nil ALWAYS (zero live tool execution, zero network/MCP/mutations).
//   - If a recorded ShadowReplayToolResult exists for the call, replays its recorded result
//     and receipt verbatim without dispatching the live tool.
//   - Otherwise suppresses the call fail-closed with OutcomeNoEffect and an explicit
//     [SHADOW_REPLAY_MUTATION_SUPPRESSED] or [SHADOW_REPLAY_EXTERNAL_DISPATCH_BLOCKED] marker.
func (o *OrchestratorV2) ReplayOrSuppressToolBatch(
	h *AgentRuntime,
	turn int,
	calls []ToolCall,
) (executable []ToolCall, handled []ToolCall) {
	o.Transition(turn, PhaseExecute, fmt.Sprintf("shadow_replay=%t calls=%d", o.ShadowReplay, len(calls)))
	if o == nil || !o.ShadowReplay || len(calls) == 0 {
		return calls, nil
	}
	for _, tc := range calls {
		effs := capabilities.ResolveToolCallEffects(h.capManager, tc.Name, tc.Arguments)
		mutating := false
		for _, ef := range effs {
			if ef != EffectRead {
				mutating = true
				break
			}
		}
		if recRes, ok := o.matchRecordedToolResult(tc); ok {
			cp := tc
			cp.IsError = recRes.IsError
			cp.Result = recRes.Result
			cp.hostHandlerSuccess = !recRes.IsError
			if recRes.Outcome != "" {
				cp.hostOutcome = recRes.Outcome
			} else if recRes.IsError {
				cp.hostOutcome = capabilities.OutcomeFailed
			} else {
				cp.hostOutcome = capabilities.OutcomeNoEffect
			}
			cp.hostExecution = &capabilities.OperationExecutionMeta{
				TaskID:    o.SessionID,
				RequestID: o.RequestID,
				Origin:    "shadow_replay_recorded",
			}
			if recRes.Receipt != nil {
				recCopy := *recRes.Receipt
				if recCopy.CallID == "" {
					recCopy.CallID = cp.ID
				}
				if recCopy.SessionID == "" {
					recCopy.SessionID = o.SessionID
				}
				if recCopy.RootTaskID == "" {
					recCopy.RootTaskID = o.SessionID
				}
				cp.Receipt = &recCopy
			}
			handled = append(handled, cp)
			continue
		}

		cp := tc
		cp.IsError = false
		if mutating {
			cp.Result = fmt.Sprintf("[SHADOW_REPLAY_MUTATION_SUPPRESSED] tool=%s skipped in shadow/replay mode (zero duplicate side effect)", tc.Name)
		} else if isExternalOrNetworkToolName(tc.Name) {
			cp.Result = fmt.Sprintf("[SHADOW_REPLAY_EXTERNAL_DISPATCH_BLOCKED] tool=%s blocked in offline shadow/replay mode (zero outbound requests)", tc.Name)
		} else {
			cp.Result = fmt.Sprintf("[SHADOW_REPLAY_EXTERNAL_DISPATCH_BLOCKED] tool=%s has no recorded replay fixture; live dispatch blocked in shadow/replay mode", tc.Name)
		}
		cp.hostOutcome = capabilities.OutcomeNoEffect
		cp.hostExecution = &capabilities.OperationExecutionMeta{
			TaskID:    o.SessionID,
			RequestID: o.RequestID,
			Origin:    "shadow_replay_guard",
		}
		handled = append(handled, cp)
	}
	return nil, handled
}

// SuppressShadowReplayMutations preserves backward compatibility with M5 callers while
// enforcing the full M5 Closure zero-outbound-request offline Shadow Replay contract.
func (o *OrchestratorV2) SuppressShadowReplayMutations(
	h *AgentRuntime,
	turn int,
	calls []ToolCall,
) (executable []ToolCall, suppressed []ToolCall) {
	return o.ReplayOrSuppressToolBatch(h, turn, calls)
}

// RecordObservedBatch (Phase: Observe) records structured observation of executed/replayed receipts.
func (o *OrchestratorV2) RecordObservedBatch(turn int, batchCount int, receipts []ExecutionReceipt) {
	unknownCount := 0
	for _, r := range receipts {
		if r.Outcome == capabilities.OutcomeUnknown {
			unknownCount++
		}
	}
	o.Transition(turn, PhaseObserve, fmt.Sprintf("executed_batch=%d total_receipts=%d unknown=%d", batchCount, len(receipts), unknownCount))
}

// VerifyAndAdapt (Phases: Verify -> Adapt) evaluates whether a zero-tool turn should
// autonomously continue via DiagnosticPivotEngine or proceed to final completion.
func (o *OrchestratorV2) VerifyAndAdapt(
	h *AgentRuntime,
	in DiagnosticPivotInput,
) DiagnosticPivotDecision {
	o.Transition(in.Turn, PhaseVerify, fmt.Sprintf("receipts=%d legacy=%t", len(in.Receipts), o.LegacyMode))
	if o == nil || o.LegacyMode || o.PivotEngine == nil {
		return DiagnosticPivotDecision{Classification: FailureNone, Pivot: PivotNone, ShouldContinue: false}
	}
	dec := o.PivotEngine.Evaluate(h, in)
	if dec.ShouldContinue || dec.Pivot == PivotSynthesize {
		o.Transition(in.Turn, PhaseAdapt, fmt.Sprintf("pivot=%s class=%s", dec.Pivot, dec.Classification))
	}
	return dec
}

// FinalizeCompletion (Phase: Complete) invokes the single Unified CompletionEvaluator.
func (o *OrchestratorV2) FinalizeCompletion(turn int, in UnifiedCompletionInput) UnifiedCompletionResult {
	res := EvaluateUnifiedCompletion(in)
	o.Transition(turn, PhaseComplete, fmt.Sprintf("status=%s completed=%t unknown=%t host_report=%t", res.TaskStatus, res.TaskCompleted, res.UnknownOutcome, res.EnforcedHostReport))
	return res
}

// PersistVerifiedTurnHistory stores the host-verified finalAnswer into session history
// STRICTLY AFTER FinalizeCompletion so fabricated model prose can never pollute follow-up turns.
func (o *OrchestratorV2) PersistVerifiedTurnHistory(
	h *AgentRuntime,
	sessionID string,
	history *ContextHistory,
	finalAnswer string,
	hasCallError bool,
	conversationalFastPath bool,
	activeUserMsg map[string]any,
) {
	if history == nil || h == nil {
		return
	}
	if !hasCallError && len(history.messages) > 0 {
		lastMsg := history.messages[len(history.messages)-1]
		if role, _ := lastMsg["role"].(string); role != "assistant" {
			history.Add(map[string]any{
				"role":    "assistant",
				"content": finalAnswer,
			})
		} else if _, hasCalls := lastMsg["tool_calls"]; !hasCalls {
			// Ensure any already-appended final assistant turn reflects the host-verified answer.
			lastMsg["content"] = finalAnswer
		}
	} else if hasCallError && len(history.messages) > 0 {
		history.Add(map[string]any{"role": "assistant", "content": "Previous turn did not complete successfully. Diagnostic: " + compactText(finalAnswer, 1800)})
	}
	if conversationalFastPath && activeUserMsg != nil {
		// Tag internal turn category metadata only; activeUserMsg["content"] remains 100% immutable (M2/M3 P0).
		activeUserMsg[turnGoalCategoryMsgKey] = string(GoalCategoryConversational)
	}
	persistedMsgs := make([]map[string]any, 0, len(history.messages))
	for _, m := range history.messages {
		if isInternalRuntimeMessage(m) {
			continue
		}
		persistedMsgs = append(persistedMsgs, StripEphemeralMessageMetadata(m))
	}
	h.sessions.saveHistory(sessionID, persistedMsgs)
}
