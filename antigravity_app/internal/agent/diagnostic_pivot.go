// File: internal/agent/diagnostic_pivot.go
// Purpose: Option B M5 DiagnosticPivotEngine — autonomous evidence-driven investigation
//          and strategy pivoting when goals/tools stall or fail deterministically.
//
// Invariants:
//   - Zero hardcoded domain/site/keyword routing.
//   - STRICTLY NEVER retries or continues automatically after ANY UNKNOWN_OUTCOME mutation.
//   - Distinguishes deterministic recoverable failures (non-zero command exit with verified
//     snapshot coverage, truncated payloads, unverified search results, missing files) from
//     uncertain side effects (OutcomeUnknown) and permission/scope denials.
//   - Dynamically recommends ONLY tools that live ToolBroker reports as available or
//     discoverable/negotiable (e.g., diagnose_session, causal_debug_analyze, fetch_web_request,
//     connected mcp__* tools).
//   - Strictly bounded (max pivots per run + progress gating -> zero infinite loops).

package agent

import (
	"fmt"
	"sort"
	"strings"
	"ttgide/internal/capabilities"
)

// FailureClassification separates deterministic recoverable failures from permission blocks
// and uncertain side effects (UNKNOWN_OUTCOME).
type FailureClassification string

const (
	FailureNone                     FailureClassification = "none"
	FailureUncertainRead            FailureClassification = "uncertain_read"
	FailureDeterministicRecoverable FailureClassification = "deterministic_recoverable"
	FailurePermissionOrScopeBlocked FailureClassification = "permission_or_scope_blocked"
	FailureUncertainSideEffects     FailureClassification = "uncertain_side_effects"
)

// PivotKind identifies the autonomous adaptation strategy selected by DiagnosticPivotEngine.
type PivotKind string

const (
	PivotNone                    PivotKind = "none"
	PivotSynthesize              PivotKind = "synthesize_verified"
	PivotContinuePagination      PivotKind = "continue_pagination"
	PivotSwitchDataSource        PivotKind = "switch_data_source"
	PivotSelfRepairDeterministic PivotKind = "self_repair_deterministic"
	PivotInvestigateDiagnostics  PivotKind = "investigate_diagnostics"
	PivotHaltUncertain           PivotKind = "halt_uncertain"
	PivotReportHonestBlocker     PivotKind = "report_honest_blocker"
)

// DiagnosticPivotInput supplies host-observed runtime evidence to DiagnosticPivotEngine.
type DiagnosticPivotInput struct {
	SessionID          string
	Turn               int
	MaxTurns           int
	PermissionMode     string
	ActiveScope        ActionScope
	HostCeiling        ActionScope
	GoalLedger         *GoalLedger
	Receipts           []ExecutionReceipt
	ExecutedToolCalls  []ToolCall
	StructuredLedger   *HostStructuredEvidenceLedger
	HaltedUncertain    bool
	AfterResearchBatch bool
	MatchedProgress    int
	NoProgressBatches  int
	NoProgressLimit    int
}

// DiagnosticPivotDecision captures the deterministic pivot choice and grounded continuation guidance.
type DiagnosticPivotDecision struct {
	Classification    FailureClassification `json:"classification"`
	Pivot             PivotKind             `json:"pivot"`
	ShouldContinue    bool                  `json:"should_continue"`
	NudgeMessage      string                `json:"nudge_message,omitempty"`
	SuggestedTools    []string              `json:"suggested_tools,omitempty"`
	DiagnosticSummary string                `json:"diagnostic_summary,omitempty"`
	ProgressCount     int                   `json:"progress_count"`
}

// DiagnosticPivotEngine tracks bounded per-run pivot attempts and progress to guarantee termination.
type DiagnosticPivotEngine struct {
	maxPivots         int
	pivotCount        int
	lastProgressCount int
	usedPivots        map[PivotKind]int
}

func newDiagnosticPivotEngine(maxPivots int) *DiagnosticPivotEngine {
	if maxPivots <= 0 {
		maxPivots = 2
	}
	return &DiagnosticPivotEngine{
		maxPivots:         maxPivots,
		lastProgressCount: -1,
		usedPivots:        make(map[PivotKind]int),
	}
}

// ClassifyReceipts deterministically separates uncertain side effects, permission blocks,
// and deterministic recoverable tool failures purely from host ExecutionReceipts.
func ClassifyReceipts(receipts []ExecutionReceipt, haltedUncertain bool) (FailureClassification, string) {
	if haltedUncertain || hasUnknownOutcomeReceipt(receipts) {
		readUnknown := false
		for _, r := range receipts {
			if r.Outcome != capabilities.OutcomeUnknown {
				continue
			}
			if len(r.Effects) == 1 && r.Effects[0] == EffectRead {
				readUnknown = true
				continue
			}
			return FailureUncertainSideEffects, fmt.Sprintf("tool=%s outcome=UNKNOWN_OUTCOME reason=%s", r.CanonicalID, r.Metadata["unverified_reason"])
		}
		if readUnknown && !haltedUncertain {
			return FailureUncertainRead, "verified_read_effect_with_unknown_result"
		}
		return FailureUncertainSideEffects, "halted_uncertain_outcome"
	}
	if len(receipts) == 0 {
		return FailureNone, ""
	}
	last := receipts[len(receipts)-1]
	if last.Metadata != nil && last.Metadata["scope_blocked"] == "true" {
		return FailurePermissionOrScopeBlocked, fmt.Sprintf("tool=%s blocked by host ActionScope", last.CanonicalID)
	}
	if !last.Success {
		if last.Outcome == capabilities.OutcomeFailed || last.Outcome == capabilities.OutcomeNoEffect {
			return FailureDeterministicRecoverable, fmt.Sprintf("tool=%s deterministic failure (outcome=%s)", last.CanonicalID, last.Outcome)
		}
		return FailureDeterministicRecoverable, fmt.Sprintf("tool=%s failed deterministically", last.CanonicalID)
	}
	return FailureNone, ""
}

// Evaluate inspects current host evidence, receipts, GoalLedger, and live ToolBroker inventory
// to decide whether the agent should autonomously paginate, switch data source, self-diagnose
// via diagnose_session/Causal Debugger, self-repair a deterministic failure, or stop honestly.
func (e *DiagnosticPivotEngine) Evaluate(h *AgentRuntime, in DiagnosticPivotInput) DiagnosticPivotDecision {
	class, summary := ClassifyReceipts(in.Receipts, in.HaltedUncertain)

	// 1. ABSOLUTE SAFETY INVARIANT: NEVER retry or continue after UNKNOWN_OUTCOME!
	if class == FailureUncertainSideEffects || class == FailureUncertainRead {
		return DiagnosticPivotDecision{
			Classification:    class,
			Pivot:             PivotHaltUncertain,
			ShouldContinue:    false,
			DiagnosticSummary: summary,
		}
	}

	// Never pivot if permission-blocked or pivot/turn budget is exhausted.
	if class == FailurePermissionOrScopeBlocked {
		return DiagnosticPivotDecision{
			Classification:    FailurePermissionOrScopeBlocked,
			Pivot:             PivotReportHonestBlocker,
			ShouldContinue:    false,
			DiagnosticSummary: summary,
		}
	}
	if in.AfterResearchBatch {
		if g := structuredResearchGoal(in.GoalLedger); g != nil {
			countReached := g.VerifiedCount >= g.Constraints.TargetCount
			if countReached && g.Constraints.SortOrder == "" && allMandatoryObligationsSatisfied(g) && class == FailureNone {
				return DiagnosticPivotDecision{Pivot: PivotSynthesize, DiagnosticSummary: "verified_goal_evidence", ProgressCount: g.VerifiedCount}
			}
			if in.NoProgressLimit > 0 && in.NoProgressBatches >= in.NoProgressLimit {
				return DiagnosticPivotDecision{Pivot: PivotReportHonestBlocker, DiagnosticSummary: string(StopResearchNoProgress), ProgressCount: g.VerifiedCount}
			}
			if in.MatchedProgress == 0 && in.NoProgressBatches == 1 &&
				(in.StructuredLedger == nil || !in.StructuredLedger.AnyTruncatedShortfall) &&
				(in.StructuredLedger == nil || in.StructuredLedger.SearchRequestedCount <= in.StructuredLedger.SearchVerifiedMatchedCount || in.StructuredLedger.FetchCalls > 0) {
				return DiagnosticPivotDecision{Pivot: PivotSwitchDataSource, ShouldContinue: true, ProgressCount: g.VerifiedCount,
					NudgeMessage: "[HOST EVIDENCE] The last retrieval added no items matching the active goal. Continue only with a distinct authorized source, a new page, or a query that corrects the unmatched constraint."}
			}
		}
	}
	if e == nil || e.pivotCount >= e.maxPivots || (in.MaxTurns > 0 && in.Turn >= in.MaxTurns) ||
		(in.AfterResearchBatch && in.NoProgressBatches > 1 && in.MatchedProgress == 0) {
		return DiagnosticPivotDecision{
			Classification:    class,
			Pivot:             PivotNone,
			ShouldContinue:    false,
			DiagnosticSummary: summary,
		}
	}

	// Compute live ToolBroker-backed available/discoverable tools (never hardcode unavailable tools).
	canUseTool := func(name string) bool {
		if h == nil || h.capManager == nil || !h.capManager.ToolEnabled(name) {
			return false
		}
		vis := h.EvaluateToolVisibility(in.SessionID, name, in.ActiveScope, in.HostCeiling, in.PermissionMode)
		return vis.Visibility == ToolVisibilityAvailable || vis.Visibility == ToolVisibilityDiscoverable
	}
	connectedMCPTools := func() []string {
		if h == nil || h.capManager == nil {
			return nil
		}
		var out []string
		for _, entry := range h.ListBrokerInventory(in.SessionID, in.ActiveScope, in.HostCeiling, in.PermissionMode) {
			if strings.HasPrefix(entry.Name, "mcp__") &&
				(entry.Visibility == ToolVisibilityAvailable || entry.Visibility == ToolVisibilityDiscoverable) {
				out = append(out, entry.Name)
			}
		}
		sort.Strings(out)
		if len(out) > 4 {
			out = out[:4]
		}
		return out
	}

	curVerified := 0
	if in.StructuredLedger != nil {
		curVerified = in.StructuredLedger.UniqueVerifiedRecords
		if in.StructuredLedger.SearchVerifiedMatchedCount > curVerified {
			curVerified = in.StructuredLedger.SearchVerifiedMatchedCount
		}
	}
	if in.GoalLedger != nil && in.GoalLedger.ActiveGoal != nil && in.GoalLedger.ActiveGoal.VerifiedCount > curVerified {
		curVerified = in.GoalLedger.ActiveGoal.VerifiedCount
	}

	// 2. Recoverable truncation pagination shortfall (host receipt proves more items exist).
	if len(in.ExecutedToolCalls) > 0 && !in.ExecutedToolCalls[len(in.ExecutedToolCalls)-1].IsError &&
		in.StructuredLedger != nil && in.StructuredLedger.AnyTruncatedShortfall {
		madeProgress := e.lastProgressCount < 0 || curVerified > e.lastProgressCount
		if madeProgress {
			attempt := e.pivotCount + 1
			if !in.AfterResearchBatch {
				e.lastProgressCount = curVerified
				e.pivotCount++
				e.usedPivots[PivotContinuePagination]++
			}
			msg := fmt.Sprintf(
				"[AUTONOMOUS EVIDENCE CONTINUATION %d/%d] Host receipt shows truncated structured payload (unique_verified_records=%d, items_delivered=%d/%d, next_offset=%d, url=%s). Do NOT fabricate missing items or timestamps. Continue by fetching remaining items using `fetch_web_request` (with `offset=%d` or `max_items`/`json_fields`) or an authorized alternative tool; if no more verified items can be retrieved within permissions/budget, explicitly report PARTIAL or BLOCKED with exact verified count and real cause.",
				attempt, e.maxPivots, curVerified,
				in.StructuredLedger.FetchItemsDeliveredTotal, in.StructuredLedger.FetchItemsReceivedTotal,
				in.StructuredLedger.NextOffsetHint, in.StructuredLedger.LastTruncatedFetchURL,
				in.StructuredLedger.NextOffsetHint,
			)
			return DiagnosticPivotDecision{
				Classification:    FailureDeterministicRecoverable,
				Pivot:             PivotContinuePagination,
				ShouldContinue:    true,
				NudgeMessage:      msg,
				SuggestedTools:    []string{"fetch_web_request"},
				DiagnosticSummary: "truncated_structured_payload_shortfall",
				ProgressCount:     curVerified,
			}
		}
	}

	// 3. Search tool insufficient -> pivot to structured source (fetch_web_request or connected MCP tools).
	canAutoFetch := false
	if canUseTool("fetch_web_request") && in.ActiveScope.AllowsEffects([]EffectKind{EffectRead}) {
		if def, ok := h.capManager.GetDefinition("fetch_web_request"); ok {
			canAutoFetch = !def.RequiresAuth || strings.EqualFold(strings.TrimSpace(in.PermissionMode), "full")
		}
	}
	mcpAlternatives := connectedMCPTools()
	if len(in.ExecutedToolCalls) > 0 && !in.ExecutedToolCalls[len(in.ExecutedToolCalls)-1].IsError &&
		in.StructuredLedger != nil &&
		in.StructuredLedger.SearchRequestedCount > 0 &&
		in.StructuredLedger.SearchVerifiedMatchedCount < in.StructuredLedger.SearchRequestedCount &&
		in.StructuredLedger.FetchCalls == 0 &&
		(canAutoFetch || len(mcpAlternatives) > 0) {
		madeProgress := e.lastProgressCount < 0 || curVerified > e.lastProgressCount
		if madeProgress {
			attempt := e.pivotCount + 1
			if !in.AfterResearchBatch {
				e.lastProgressCount = curVerified
				e.pivotCount++
				e.usedPivots[PivotSwitchDataSource]++
			}
			var suggested []string
			if canAutoFetch {
				suggested = append(suggested, "fetch_web_request")
			}
			suggested = append(suggested, mcpAlternatives...)
			msg := fmt.Sprintf(
				"[AUTONOMOUS EVIDENCE CONTINUATION %d/%d] Host receipt shows search_web verified only %d of %d requested items (unverified_timestamps=%d). Do NOT pad or fabricate items/timestamps. Pivot to authorized structured sources (%s) or refined queries to collect verified evidence; if the requested count/time window cannot be satisfied, report PARTIAL or BLOCKED honestly with exact verified count and cause.",
				attempt, e.maxPivots,
				in.StructuredLedger.SearchVerifiedMatchedCount, in.StructuredLedger.SearchRequestedCount,
				in.StructuredLedger.SearchUnverifiedCount,
				strings.Join(suggested, ", "),
			)
			return DiagnosticPivotDecision{
				Classification:    FailureDeterministicRecoverable,
				Pivot:             PivotSwitchDataSource,
				ShouldContinue:    true,
				NudgeMessage:      msg,
				SuggestedTools:    suggested,
				DiagnosticSummary: "search_constraints_unverified_pivot_structured_source",
				ProgressCount:     curVerified,
			}
		}
	}

	// 4. Diagnostic goal with zero diagnostic tool evidence yet -> pivot to diagnose_session / Causal Debugger.
	if in.GoalLedger != nil && in.GoalLedger.ActiveGoal != nil &&
		in.GoalLedger.ActiveGoal.Category == GoalCategoryDiagnostic &&
		len(in.ExecutedToolCalls) == 0 &&
		e.usedPivots[PivotInvestigateDiagnostics] == 0 {
		var diagTools []string
		if canUseTool("diagnose_session") {
			diagTools = append(diagTools, "diagnose_session")
		}
		if canUseTool("causal_debug_analyze") {
			diagTools = append(diagTools, "causal_debug_analyze")
		}
		if canUseTool("read_file") {
			diagTools = append(diagTools, "read_file")
		}
		if len(diagTools) > 0 {
			e.pivotCount++
			e.usedPivots[PivotInvestigateDiagnostics]++
			msg := fmt.Sprintf(
				"[DIAGNOSTIC PIVOT %d/%d] Active goal is a diagnostic investigation, but zero diagnostic tools have been executed yet. Inspect real session telemetry, receipts, and error logs using %s before answering; never speculate or give generic apologies without verified root-cause evidence.",
				e.pivotCount, e.maxPivots, strings.Join(diagTools, ", "),
			)
			return DiagnosticPivotDecision{
				Classification:    FailureDeterministicRecoverable,
				Pivot:             PivotInvestigateDiagnostics,
				ShouldContinue:    true,
				NudgeMessage:      msg,
				SuggestedTools:    diagTools,
				DiagnosticSummary: "diagnostic_goal_requires_real_telemetry_inspection",
				ProgressCount:     curVerified,
			}
		}
	}

	// 5. Deterministic recoverable failure (e.g., non-zero command exit with verified zero-uncertain-effects)
	//    where the model stopped early without repairing or investigating -> bounded self-repair/diagnostic pivot.
	if class == FailureDeterministicRecoverable && len(in.ExecutedToolCalls) > 0 && e.usedPivots[PivotSelfRepairDeterministic] == 0 {
		lastTC := in.ExecutedToolCalls[len(in.ExecutedToolCalls)-1]
		if lastTC.IsError && lastTC.hostOutcome != capabilities.OutcomeUnknown {
			var repairTools []string
			if canUseTool("diagnose_session") {
				repairTools = append(repairTools, "diagnose_session")
			}
			if canUseTool("causal_debug_analyze") {
				repairTools = append(repairTools, "causal_debug_analyze")
			}
			e.pivotCount++
			e.usedPivots[PivotSelfRepairDeterministic]++
			extra := ""
			if len(repairTools) > 0 {
				extra = fmt.Sprintf(" You may also inspect root cause with %s.", strings.Join(repairTools, ", "))
			}
			msg := fmt.Sprintf(
				"[DETERMINISTIC FAILURE RECOVERY %d/%d] Previous tool %q failed deterministically (%s) with zero uncertain side effects. Diagnose the exact error output and retry with a corrected command, path, or alternative authorized tool; if genuinely blocked, report the exact root cause honestly.%s",
				e.pivotCount, e.maxPivots, lastTC.Name, summary, extra,
			)
			return DiagnosticPivotDecision{
				Classification:    FailureDeterministicRecoverable,
				Pivot:             PivotSelfRepairDeterministic,
				ShouldContinue:    true,
				NudgeMessage:      msg,
				SuggestedTools:    repairTools,
				DiagnosticSummary: summary,
				ProgressCount:     curVerified,
			}
		}
	}

	return DiagnosticPivotDecision{
		Classification:    class,
		Pivot:             PivotNone,
		ShouldContinue:    false,
		DiagnosticSummary: summary,
		ProgressCount:     curVerified,
	}
}
