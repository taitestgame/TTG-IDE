// File: internal/agent/orchestrator_v2.go
// Purpose: Option B M5 OrchestratorV2 — explicit 9-phase modular agent orchestration
//          state machine composing M1-M4 building blocks over the SINGLE shared execution
//          engine:
//
//          Understand -> Plan -> Discover -> Authorize -> Execute -> Observe -> Verify -> Adapt -> Complete
//
// Invariants:
//   - Reuses PromptProjector, ConversationalFastPath, GoalLedger, AdaptiveToolBroker,
//     PermissionNegotiator, DiagnosticPivotEngine, UnifiedCompletionEvaluator, and the
//     SINGLE existing Shared Execution Engine (PreparedOperation, RegistryBinding,
//     Typed Dataflow, ResearchHarness20, WAL, idempotency, exactly-once).
//   - Zero duplicate execution engines, registries, parsers, WALs, or databases.
//   - Supports legacy kill-switch (`UseLegacyOrchestrator` / `TTG_HARNESS_ORCHESTRATOR_LEGACY=1`)
//     sharing the exact same execution engine and security primitives.
//   - Supports Shadow/Replay mode (`ShadowReplayMode`) that NEVER dispatches mutating tools
//     or live external APIs twice.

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

// OrchestratorTraceEvent records one deterministic state-machine transition for auditability,
// self-diagnostics, and replay verification.
type OrchestratorTraceEvent struct {
	Turn      int               `json:"turn"`
	Phase     OrchestratorPhase `json:"phase"`
	Detail    string            `json:"detail,omitempty"`
	Timestamp time.Time         `json:"timestamp"`
}

// OrchestratorV2 coordinates the 9-phase agent lifecycle while delegating all tool execution
// to the single shared execution engine in AgentRuntime.
type OrchestratorV2 struct {
	SessionID    string
	RequestID    string
	LegacyMode   bool
	ShadowReplay bool
	Phase        OrchestratorPhase
	Trace        []OrchestratorTraceEvent
	Negotiator   *PermissionNegotiator
	PivotEngine  *DiagnosticPivotEngine
}

// IsLegacyOrchestratorEnabled evaluates the M5 migration kill-switch cleanly.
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
		SessionID:    sessionID,
		RequestID:    requestID,
		LegacyMode:   IsLegacyOrchestratorEnabled(cfg),
		ShadowReplay: cfg.ShadowReplayMode,
		Phase:        PhaseUnderstand,
		Negotiator:   newPermissionNegotiator(),
		PivotEngine:  newDiagnosticPivotEngine(2),
	}
}

// Transition records a phase change in the deterministic trace log.
func (o *OrchestratorV2) Transition(turn int, phase OrchestratorPhase, detail string) {
	if o == nil {
		return
	}
	o.Phase = phase
	o.Trace = append(o.Trace, OrchestratorTraceEvent{
		Turn:      turn,
		Phase:     phase,
		Detail:    detail,
		Timestamp: time.Now().UTC(),
	})
}

// VersionLabel returns "legacy_killswitch" or "orchestrator_v2" for telemetry/audit trails.
func (o *OrchestratorV2) VersionLabel() string {
	if o == nil || o.LegacyMode {
		return "legacy_killswitch"
	}
	return "orchestrator_v2"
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
	if authErr == nil && approved && len(grantedCaps) > 0 {
		updatedScope = applyNegotiatedCapabilitiesToScope(actionScope, taskAuth.TrustedTaskScope, taskAuth.HostCeiling, grantedCaps)
		updatedScope.SessionID = o.SessionID
		updatedScope.RequestID = o.RequestID
		return updatedScope, true, grantedCaps
	}
	return updatedScope, false, nil
}

// SuppressShadowReplayMutations (Phase: Execute guard) ensures Shadow/Replay mode NEVER
// dispatches mutating tools or live external API calls twice. Read-only inspection tools
// may run; any mutating/external/system/schedule call is cleanly suppressed with an explicit
// OutcomeNoEffect shadow receipt.
func (o *OrchestratorV2) SuppressShadowReplayMutations(
	h *AgentRuntime,
	turn int,
	calls []ToolCall,
) (executable []ToolCall, suppressed []ToolCall) {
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
		if mutating {
			cp := tc
			cp.IsError = false
			cp.Result = fmt.Sprintf("[SHADOW_REPLAY_MUTATION_SUPPRESSED] tool=%s skipped in shadow/replay mode (zero duplicate side effect)", tc.Name)
			cp.hostOutcome = capabilities.OutcomeNoEffect
			cp.hostExecution = &capabilities.OperationExecutionMeta{
				TaskID:    o.SessionID,
				RequestID: o.RequestID,
				Origin:    "shadow_replay_guard",
			}
			suppressed = append(suppressed, cp)
			continue
		}
		executable = append(executable, tc)
	}
	return executable, suppressed
}

// VerifyAndAdapt (Phases: Observe -> Verify -> Adapt) evaluates whether a zero-tool turn
// should autonomously continue via DiagnosticPivotEngine or proceed to final completion.
func (o *OrchestratorV2) VerifyAndAdapt(
	h *AgentRuntime,
	in DiagnosticPivotInput,
) DiagnosticPivotDecision {
	o.Transition(in.Turn, PhaseVerify, fmt.Sprintf("receipts=%d", len(in.Receipts)))
	if o == nil || o.LegacyMode || o.PivotEngine == nil {
		return DiagnosticPivotDecision{Classification: FailureNone, Pivot: PivotNone, ShouldContinue: false}
	}
	dec := o.PivotEngine.Evaluate(h, in)
	if dec.ShouldContinue {
		o.Transition(in.Turn, PhaseAdapt, fmt.Sprintf("pivot=%s class=%s", dec.Pivot, dec.Classification))
	}
	return dec
}

// FinalizeCompletion (Phase: Complete) invokes the single Unified CompletionEvaluator.
func (o *OrchestratorV2) FinalizeCompletion(turn int, in UnifiedCompletionInput) UnifiedCompletionResult {
	res := EvaluateUnifiedCompletion(in)
	o.Transition(turn, PhaseComplete, fmt.Sprintf("status=%s completed=%t unknown=%t", res.TaskStatus, res.TaskCompleted, res.UnknownOutcome))
	return res
}
