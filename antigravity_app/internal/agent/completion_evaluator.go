// File: internal/agent/completion_evaluator.go
// Purpose: Option B M5 Unified CompletionEvaluator — SINGLE source of truth reconciling
//          GoalLedger, CompletionContract, EvaluateCompletionVerdict, Plan, child agents,
//          Host-Rendered Authoritative Reports, and resumable checkpoints.
//
// Invariants:
//   - Zero parallel verifiers: delegates execution/oracle checks to EvaluateCompletionVerdict
//     and BuildHostAuthoritativeReport, then enforces GoalLedger & mandatory obligation truth.
//   - TargetCount alone NEVER marks COMPLETED while any mandatory obligation remains open.
//   - NEVER marks COMPLETED when GoalLedger has open mandatory obligations in ANY non-terminal
//     state (PARTIAL, ACTIVE, or BLOCKED).
//   - NEVER lets the model smuggle unverified items into verified lists (enforces Host-Rendered
//     Report or structured host-verified disclosure whenever observed/claimed items exceed
//     constraint-matched verified evidence).
//   - Preserves UNKNOWN_OUTCOME (HALTED_UNCERTAIN) strictly without masking uncertain effects.

package agent

import (
	"fmt"
	"strings"
)

// UnifiedCompletionInput carries all host-observed state needed for a single authoritative
// completion decision across GoalLedger, CompletionContract, Plan, and resumable checkpoints.
type UnifiedCompletionInput struct {
	SessionID                string
	UserGoal                 string
	FinalAnswer              string
	WorkspaceRoot            string
	ConversationalFastPath   bool
	Contract                 CompletionContract
	Scope                    ActionScope
	Receipts                 []ExecutionReceipt
	ExecutedToolCalls        []ToolCall
	GoalLedger               *GoalLedger
	Todos                    []todoItem
	StructuredLedger         *HostStructuredEvidenceLedger
	HostReport               *HostAuthoritativeReport
	HaltedUncertain          bool
	TurnBudgetExhausted      bool
	IncompleteRecoveryReason string
	HasCallError             bool
}

// UnifiedCompletionResult is the single authoritative completion decision consumed by
// OrchestratorV2, Plan persistence, UI telemetry, and resumable checkpoints.
type UnifiedCompletionResult struct {
	Verdict                   CompletionVerdict
	FinalAnswer               string
	TaskStatus                string
	TaskCompleted             bool
	UnknownOutcome            bool
	ExecutionEvidenceVerified bool
	CheckpointStatus          string
	CheckpointReason          string
	OpenObligations           []string
	EnforcedHostReport        bool
}

// EvaluateUnifiedCompletion reconciles every completion dimension into one consistent truth.
func EvaluateUnifiedCompletion(in UnifiedCompletionInput) UnifiedCompletionResult {
	answer := strings.TrimSpace(in.FinalAnswer)
	enforcedHostReport := false

	// 1. Host-Rendered Authoritative Report enforcement: model prose can NEVER alter or
	//    pad verified retrieval lists produced by the host report renderer.
	if in.HostReport != nil && strings.TrimSpace(in.HostReport.ComposedFinalAnswer) != "" {
		answer = in.HostReport.ComposedFinalAnswer
		enforcedHostReport = true
	} else if !in.ConversationalFastPath && in.StructuredLedger != nil && in.StructuredLedger.NeedsHostEvidenceDisclosure() {
		if disclosure := RenderHostStructuredEvidenceDisclosure(in.StructuredLedger, in.UserGoal, answer); disclosure != "" {
			answer = strings.TrimRight(answer, "\n") + disclosure
			enforcedHostReport = true
		}
	}

	// 2. Run canonical execution & oracle verifier (Phase 00-20 security invariants preserved 100%).
	verdict := EvaluateCompletionVerdict(in.Contract, in.Scope, in.Receipts, answer)

	// 3. Reconcile GoalLedger with verified receipts, structured evidence, and todo items.
	var openObligations []string
	goalUnsatisfiedStatus := ""
	goalUnsatisfiedReason := ""

	if in.GoalLedger != nil {
		if len(in.Receipts) > 0 || in.StructuredLedger != nil {
			in.GoalLedger.RecordTurnEvidence(in.Receipts, in.StructuredLedger, in.WorkspaceRoot, verdict.Accepted)
		}
		in.GoalLedger.SyncFromTodos(in.Todos)

		if !in.ConversationalFastPath && in.GoalLedger.ActiveGoal != nil && !in.GoalLedger.ActiveGoal.IsConversational() {
			g := in.GoalLedger.ActiveGoal
			openObligations = collectOpenGoalObligations(g, len(in.Receipts))

			// Enforce host-verified count disclosure if model answer lacks HostReport yet
			// GoalLedger has observed/unmatched records or a verified count shortfall (anti-smuggling!).
			if !enforcedHostReport && g.Constraints.TargetCount > 0 && (g.VerifiedCount < g.Constraints.TargetCount || g.ObservedCount > g.VerifiedCount) {
				notice := renderGoalLedgerEvidenceTruthNotice(g)
				if notice != "" && !strings.Contains(answer, "[HOST_VERIFIED_GOAL_EVIDENCE]") {
					answer = strings.TrimRight(answer, "\n") + "\n\n" + notice
					enforcedHostReport = true
				}
			}

			// CRITICAL M5 INVARIANT:
			// NEVER allow COMPLETED when mandatory obligations remain open — whether GoalLedger
			// status is PARTIAL, ACTIVE, BLOCKED, or even provisionally COMPLETED!
			switch {
			case g.Status == GoalStatusBlocked:
				goalUnsatisfiedStatus = "BLOCKED"
				goalUnsatisfiedReason = fmt.Sprintf("GOAL_LEDGER_BLOCKED(%s)", strings.Join(openObligations, ","))
			case g.Status == GoalStatusPartial:
				goalUnsatisfiedStatus = "PARTIAL"
				if g.Constraints.TargetCount > 0 && g.VerifiedCount < g.Constraints.TargetCount {
					goalUnsatisfiedReason = fmt.Sprintf("GOAL_LEDGER_PARTIAL(%d/%d verified)", g.VerifiedCount, g.Constraints.TargetCount)
				} else {
					goalUnsatisfiedReason = fmt.Sprintf("GOAL_LEDGER_PARTIAL(%s)", strings.Join(openObligations, ","))
				}
			case g.Status == GoalStatusActive && len(openObligations) > 0:
				goalUnsatisfiedStatus = "PARTIAL"
				goalUnsatisfiedReason = fmt.Sprintf("GOAL_LEDGER_ACTIVE_OPEN_OBLIGATIONS(%s)", strings.Join(openObligations, ","))
			case g.Status == GoalStatusCompleted && !allMandatoryObligationsSatisfied(g):
				// Even if count reached TargetCount, unmet mandatory obligations block completion!
				g.Status = GoalStatusPartial
				goalUnsatisfiedStatus = "PARTIAL"
				goalUnsatisfiedReason = fmt.Sprintf("GOAL_LEDGER_MANDATORY_OBLIGATION_UNSATISFIED(%s)", strings.Join(openObligations, ","))
			}

			if goalUnsatisfiedReason != "" && verdict.Accepted {
				verdict.Accepted = false
				if goalUnsatisfiedStatus == "BLOCKED" {
					verdict.ConstraintSatisfaction = ConstraintSatisfactionUnsatisfied
				} else {
					verdict.ConstraintSatisfaction = ConstraintSatisfactionPartialUnverified
				}
				verdict.VerificationCoverage = VerificationCoveragePartialUnverifiedEvidence
				if strings.TrimSpace(verdict.Reason) != "" {
					verdict.Reason += " | " + goalUnsatisfiedReason
				} else {
					verdict.Reason = goalUnsatisfiedReason
				}
			}
		}
	}

	unknownOutcome := in.HaltedUncertain || verdict.UnknownOutcome
	execVerified := verdict.ExecutionEvidenceVerified && len(in.ExecutedToolCalls) > 0

	res := UnifiedCompletionResult{
		Verdict:                   verdict,
		FinalAnswer:               answer,
		UnknownOutcome:            unknownOutcome,
		ExecutionEvidenceVerified: execVerified,
		OpenObligations:           openObligations,
		EnforcedHostReport:        enforcedHostReport,
	}

	// 4. Derive single consistent TaskStatus, TaskCompleted, and CheckpointStatus.
	switch {
	case unknownOutcome:
		res.TaskStatus = "HALTED_UNCERTAIN"
		res.TaskCompleted = false
		res.CheckpointStatus = TaskStateUnknownOutcome
		res.CheckpointReason = "HALTED_UNCERTAIN"
	case in.TurnBudgetExhausted:
		res.TaskStatus = "BUDGET_EXHAUSTED"
		res.TaskCompleted = false
		res.CheckpointStatus = TaskStateBudgetExhausted
		res.CheckpointReason = "TURN_BUDGET_EXHAUSTED"
	case in.IncompleteRecoveryReason != "":
		res.TaskStatus = "INCOMPLETE"
		res.TaskCompleted = false
		res.CheckpointStatus = TaskStateInterrupted
		res.CheckpointReason = "INCOMPLETE:" + in.IncompleteRecoveryReason
	case in.HasCallError:
		res.TaskStatus = "FAILED"
		res.TaskCompleted = false
		res.CheckpointStatus = TaskStateFailed
		res.CheckpointReason = "FAILED"
	case goalUnsatisfiedStatus == "BLOCKED":
		res.TaskStatus = "BLOCKED"
		res.TaskCompleted = false
		res.CheckpointStatus = TaskStatePaused
		res.CheckpointReason = goalUnsatisfiedReason
	case goalUnsatisfiedStatus == "PARTIAL":
		res.TaskStatus = "PARTIAL"
		res.TaskCompleted = false
		res.CheckpointStatus = TaskStatePaused
		res.CheckpointReason = goalUnsatisfiedReason
	case !verdict.Accepted:
		res.TaskStatus = "INCOMPLETE_UNVERIFIED"
		res.TaskCompleted = false
		res.CheckpointStatus = TaskStateInterrupted
		res.CheckpointReason = "INCOMPLETE_UNVERIFIED"
	default:
		res.TaskStatus = "COMPLETED"
		res.TaskCompleted = true
		res.CheckpointStatus = TaskStateCompleted
		res.CheckpointReason = ""
	}
	return res
}

func collectOpenGoalObligations(g *GoalRecord, receiptCount int) []string {
	if g == nil || g.IsConversational() {
		return nil
	}
	var open []string
	if g.Constraints.TargetCount > 0 && g.VerifiedCount < g.Constraints.TargetCount {
		open = append(open, fmt.Sprintf("verified_count=%d/%d", g.VerifiedCount, g.Constraints.TargetCount))
	}
	if g.RequiresToolEvidence && receiptCount == 0 && g.VerifiedCount == 0 {
		open = append(open, "tool_evidence_missing")
	}
	if g.RequiresStateMutation && !g.VerifiedFileWrite {
		open = append(open, "state_mutation_unverified")
	}
	if g.RequiresDeliverableArtifact && !g.VerifiedDeliverable {
		open = append(open, "deliverable_artifact_unverified")
	}
	if strings.TrimSpace(g.Constraints.VerifyCommand) != "" && !g.VerifiedGateCommand {
		open = append(open, "verify_command_unverified")
	}
	for _, ob := range g.Obligations {
		if ob.ID == "ob_primary" {
			continue
		}
		if ob.Status == "open" || ob.Status == "in_progress" || ob.Status == "blocked" {
			open = append(open, ob.ID+":"+ob.Status)
		}
	}
	return open
}

func renderGoalLedgerEvidenceTruthNotice(g *GoalRecord) string {
	if g == nil || g.Constraints.TargetCount <= 0 {
		return ""
	}
	var sb strings.Builder
	sb.WriteString("[HOST_VERIFIED_GOAL_EVIDENCE]\n")
	sb.WriteString(fmt.Sprintf("- Verified constraint-matched items: %d / %d (observed_total=%d, unmatched_excluded=%d)\n",
		g.VerifiedCount, g.Constraints.TargetCount, g.ObservedCount, max(0, g.ObservedCount-g.VerifiedCount)))
	if len(g.VerifiedResources) > 0 {
		limit := len(g.VerifiedResources)
		if limit > 15 {
			limit = 15
		}
		sb.WriteString("- Verified items (host-observed only):\n")
		for i := 0; i < limit; i++ {
			r := g.VerifiedResources[i]
			label := r.Value
			if r.Display != "" && r.Display != r.Value {
				label = fmt.Sprintf("%s (%s)", r.Display, r.Value)
			}
			sb.WriteString(fmt.Sprintf("  %d. %s\n", i+1, label))
		}
	}
	sb.WriteString("[/HOST_VERIFIED_GOAL_EVIDENCE]")
	return sb.String()
}
