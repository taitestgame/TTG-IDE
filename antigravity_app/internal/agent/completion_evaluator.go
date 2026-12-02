// File: internal/agent/completion_evaluator.go
// Purpose: Option B M5/M6 Unified CompletionEvaluator — SINGLE source of truth reconciling
//          GoalLedger, CompletionContract, EvaluateCompletionVerdict, Plan, child agents,
//          Evidence-Bound Authoritative Host Rendering, and resumable checkpoints.
//
// Invariants:
//   - Zero parallel verifiers: delegates execution/oracle checks to EvaluateCompletionVerdict
//     and BuildHostAuthoritativeReport, then enforces GoalLedger & mandatory obligation truth.
//   - TargetCount alone NEVER marks COMPLETED while any mandatory obligation remains open.
//   - NEVER marks COMPLETED when GoalLedger has open mandatory obligations in ANY non-terminal
//     state (PARTIAL, ACTIVE, or BLOCKED).
//   - NEVER trusts model-emitted markers (e.g. [HOST_VERIFIED_GOAL_EVIDENCE]); strips any
//     forged markers unconditionally.
//   - For structured verifiable deliverables (TargetCount > 0 or host-observed structured
//     shortfall/truncation), REPLACES model prose with authoritative host rendering built
//     exclusively from constraint-matched verified evidence so fabricated items and false
//     completion claims (e.g., claiming 10/10 when host verified 3/10) are eliminated from
//     both Plan.Answer and persisted session history.
//   - Domain-agnostic: zero hardcoded GitHub or site-specific logic.
//   - Preserves UNKNOWN_OUTCOME (HALTED_UNCERTAIN) strictly without masking uncertain effects.

package agent

import (
	"fmt"
	"sort"
	"strings"
)

const (
	hostGoalEvidenceOpenMarker  = "[HOST_VERIFIED_GOAL_EVIDENCE]"
	hostGoalEvidenceCloseMarker = "[/HOST_VERIFIED_GOAL_EVIDENCE]"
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
	ProviderFailure          *ProviderFailureDetails
	StopReason               ExecutionStopReason
}

// UnifiedCompletionResult is the single authoritative completion decision consumed by
// OrchestratorV2, Plan persistence, history persistence, UI telemetry, and resumable checkpoints.
type UnifiedCompletionResult struct {
	Verdict                   CompletionVerdict
	FinalAnswer               string
	TaskStatus                string
	TaskCompleted             bool
	UnknownOutcome            bool
	ExecutionEvidenceVerified bool
	CheckpointStatus          string
	CheckpointReason          string
	StopReason                ExecutionStopReason
	OpenObligations           []string
	EnforcedHostReport        bool
}

// stripForgedHostEvidenceMarkers removes any model-authored [HOST_VERIFIED_GOAL_EVIDENCE]
// tags so a model can never forge or suppress authoritative host rendering.
func stripForgedHostEvidenceMarkers(raw string) string {
	if !strings.Contains(raw, hostGoalEvidenceOpenMarker) && !strings.Contains(raw, hostGoalEvidenceCloseMarker) {
		return strings.TrimSpace(raw)
	}
	cleaned := strings.ReplaceAll(raw, hostGoalEvidenceOpenMarker, "")
	cleaned = strings.ReplaceAll(cleaned, hostGoalEvidenceCloseMarker, "")
	return strings.TrimSpace(cleaned)
}

// EvaluateUnifiedCompletion reconciles every completion dimension into one consistent truth.
func EvaluateUnifiedCompletion(in UnifiedCompletionInput) UnifiedCompletionResult {
	rawModelAnswer := stripForgedHostEvidenceMarkers(in.FinalAnswer)
	answer := rawModelAnswer
	enforcedHostReport := false

	// 1. Apply existing Phase 13/14 Host-Rendered Authoritative Report when present.
	if in.ProviderFailure == nil && in.HostReport != nil && strings.TrimSpace(in.HostReport.ComposedFinalAnswer) != "" {
		answer = in.HostReport.ComposedFinalAnswer
		enforcedHostReport = true
	}

	// 2. Run canonical execution & oracle verifier (Phase 00-20 security invariants preserved 100%).
	verdict := EvaluateCompletionVerdict(in.Contract, in.Scope, in.Receipts, answer)

	// 3. Reconcile GoalLedger with verified receipts, structured evidence, and todo items
	//    BEFORE rendering the final evidence-bound answer.
	var openObligations []string
	goalUnsatisfiedStatus := ""
	goalUnsatisfiedReason := ""

	if in.GoalLedger != nil {
		// Propagate host-observed requested count from structured tool receipts when the model
		// omitted target_count in <turn_contract>, ensuring multi-batch evidence reconciliation
		// never silently skips count verification (Native-First M6 Live Incident Fix).
		if !in.ConversationalFastPath && in.GoalLedger.ActiveGoal != nil && !in.GoalLedger.ActiveGoal.IsConversational() &&
			in.GoalLedger.ActiveGoal.Constraints.TargetCount == 0 && in.GoalLedger.ActiveGoal.Constraints.SortOrder == "" &&
			in.StructuredLedger != nil && in.StructuredLedger.SearchRequestedCount > 0 {
			in.GoalLedger.ActiveGoal.Constraints.TargetCount = in.StructuredLedger.SearchRequestedCount
		}
		if len(in.Receipts) > 0 || in.StructuredLedger != nil {
			in.GoalLedger.RecordTurnEvidence(in.Receipts, in.StructuredLedger, in.WorkspaceRoot, verdict.Accepted)
		}
		in.GoalLedger.SyncFromTodos(in.Todos)

		if !in.ConversationalFastPath && in.GoalLedger.ActiveGoal != nil && !in.GoalLedger.ActiveGoal.IsConversational() {
			g := in.GoalLedger.ActiveGoal
			openObligations = collectOpenGoalObligations(g, len(in.Receipts))

			// CRITICAL M5/M6 INVARIANT:
			// NEVER allow COMPLETED when mandatory obligations remain open — whether GoalLedger
			// status is PARTIAL, ACTIVE, BLOCKED, or even provisionally COMPLETED!
			switch {
			case g.Constraints.SortOrder != "" && g.Status != GoalStatusBlocked:
				g.Status = GoalStatusPartial
				goalUnsatisfiedStatus = "PARTIAL"
				goalUnsatisfiedReason = string(StopResearchRanking)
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

			// M5 Closure P0 — Evidence-Bound Authoritative Host Rendering (REPLACEMENT, NOT APPEND):
			// For structured count-constrained deliverables (TargetCount > 0), render the final
			// deliverable EXCLUSIVELY from host constraint-matched evidence whenever there is any
			// shortfall, excluded/unmatched records, non-completed status, or verified structured
			// list — completely eliminating fabricated items and false count claims (e.g., 10/10 vs 3/10).
			if in.ProviderFailure == nil && !enforcedHostReport && g.Constraints.TargetCount > 0 &&
				(g.VerifiedCount < g.Constraints.TargetCount ||
					g.ObservedCount > g.VerifiedCount ||
					len(g.VerifiedResources) > 0 ||
					g.Status == GoalStatusPartial ||
					g.Status == GoalStatusBlocked) {
				if authAnswer := renderAuthoritativeGoalDeliverable(g, in.StructuredLedger, in.UserGoal, rawModelAnswer); authAnswer != "" {
					answer = authAnswer
					enforcedHostReport = true
				}
			}
		}
	}

	// Fallback authoritative replacement when StructuredLedger itself proves truncation shortfall,
	// search_web count shortfall, OR multi-batch under-reporting (e.g., host collected 13 verified
	// records across batches for a requested count of 10, yet the model only summarized 6 from one batch).
	if in.ProviderFailure == nil && !enforcedHostReport && !in.ConversationalFastPath && in.StructuredLedger != nil {
		needCoverageRepair := false
		if in.StructuredLedger.SearchRequestedCount > 0 && len(in.StructuredLedger.Records) > 0 {
			wantCoverage := in.StructuredLedger.SearchRequestedCount
			if len(in.StructuredLedger.Records) < wantCoverage {
				wantCoverage = len(in.StructuredLedger.Records)
			}
			if countVerifiedRecordsInAnswer(answer, in.StructuredLedger.Records) < wantCoverage {
				needCoverageRepair = true
			}
		}
		if needCoverageRepair {
			if authMulti := renderAuthoritativeMultiBatchRecordsAnswer(in.StructuredLedger, in.UserGoal, rawModelAnswer); authMulti != "" {
				answer = authMulti
				enforcedHostReport = true
			}
		} else if in.StructuredLedger.NeedsHostEvidenceDisclosure() {
			if authLedger := renderAuthoritativeStructuredLedgerAnswer(in.StructuredLedger, in.UserGoal, rawModelAnswer); authLedger != "" {
				answer = authLedger
				enforcedHostReport = true
			}
		}
	}

	stop := in.StopReason
	if stop == "" && goalUnsatisfiedReason == string(StopResearchRanking) && in.ProviderFailure == nil && !in.HasCallError {
		stop = StopResearchRanking
	}
	if stop != "" && in.ProviderFailure == nil {
		verdict.Accepted = false
		verdict.Reason = string(stop)
		reason := describeResearchStop(stop, in.UserGoal)
		if stop == StopResearchRanking && strings.Contains(answer, hostGoalEvidenceOpenMarker) {
			// The ranked report already discloses its coverage limitation.
		} else if enforcedHostReport && answer != "" {
			answer += "\n\n" + reason
		} else {
			answer = reason
		}
	}
	unknownOutcome := in.HaltedUncertain || verdict.UnknownOutcome
	execVerified := verdict.ExecutionEvidenceVerified && len(in.ExecutedToolCalls) > 0
	if in.ProviderFailure != nil {
		verdict.Accepted = false
		verdict.Reason = in.ProviderFailure.StopReason
	}

	res := UnifiedCompletionResult{
		Verdict:                   verdict,
		FinalAnswer:               answer,
		UnknownOutcome:            unknownOutcome,
		ExecutionEvidenceVerified: execVerified,
		OpenObligations:           openObligations,
		EnforcedHostReport:        enforcedHostReport,
		StopReason:                stop,
	}

	// 4. Derive single consistent TaskStatus, TaskCompleted, and CheckpointStatus.
	switch {
	case unknownOutcome:
		res.TaskStatus = "HALTED_UNCERTAIN"
		res.TaskCompleted = false
		res.CheckpointStatus = TaskStateUnknownOutcome
		res.CheckpointReason = "HALTED_UNCERTAIN"
	case stop == StopResearchBudget:
		res.TaskStatus = "BUDGET_EXHAUSTED"
		res.CheckpointStatus = TaskStateBudgetExhausted
		res.CheckpointReason = string(stop)
	case stop == StopResearchPermission:
		res.TaskStatus = "BLOCKED"
		res.CheckpointStatus = TaskStatePaused
		res.CheckpointReason = string(stop)
	case stop != "":
		res.TaskStatus = "PARTIAL"
		res.CheckpointStatus = TaskStatePaused
		if stop == StopResearchDeadline {
			res.CheckpointStatus = TaskStateInterrupted
		}
		res.CheckpointReason = string(stop)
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
	case in.HasCallError || in.ProviderFailure != nil:
		res.TaskStatus = "FAILED"
		res.TaskCompleted = false
		res.CheckpointStatus = TaskStateFailed
		res.CheckpointReason = "FAILED"
		if in.ProviderFailure != nil {
			res.CheckpointReason = in.ProviderFailure.StopReason
		}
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

// renderAuthoritativeGoalDeliverable renders a complete, standalone final answer constructed
// EXCLUSIVELY from host-validated GoalLedger constraint-matched evidence and StructuredLedger
// telemetry. Raw unverified model prose is intentionally omitted so fabricated records or
// false count claims cannot survive in Plan.Answer or follow-up session history.
func renderAuthoritativeGoalDeliverable(g *GoalRecord, ledger *HostStructuredEvidenceLedger, userGoal, modelHintLang string) string {
	if g == nil || g.Constraints.TargetCount <= 0 {
		return ""
	}
	isVI := detectHostReportLanguage(userGoal, modelHintLang) == HostReportLangVietnamese
	statusLabel := strings.ToUpper(strings.TrimSpace(string(g.Status)))
	if statusLabel == "" {
		if g.VerifiedCount >= g.Constraints.TargetCount {
			statusLabel = "COMPLETED"
		} else {
			statusLabel = "PARTIAL"
		}
	}
	unmatched := max(0, g.ObservedCount-g.VerifiedCount)

	var sb strings.Builder
	sb.WriteString(hostGoalEvidenceOpenMarker + "\n")
	if isVI {
		sb.WriteString(fmt.Sprintf("**Kết quả xác minh trực tiếp từ Host (`%s`)**\n", statusLabel))
		sb.WriteString(fmt.Sprintf("- Mục đạt đủ điều kiện được Host xác minh: `%d / %d` (tổng quan sát: `%d`, loại bỏ do không khớp điều kiện: `%d`).\n",
			g.VerifiedCount, g.Constraints.TargetCount, g.ObservedCount, unmatched))
		if g.VerifiedCount < g.Constraints.TargetCount {
			sb.WriteString(fmt.Sprintf("- **Chưa đủ số lượng yêu cầu**: Hiện chỉ xác minh được `%d/%d` mục từ biên nhận công cụ; nội dung ngoài danh sách dưới đây không được hiển thị để tránh suy diễn.\n",
				g.VerifiedCount, g.Constraints.TargetCount))
		}
	} else {
		sb.WriteString(fmt.Sprintf("**Host-Verified Authoritative Result (`%s`)**\n", statusLabel))
		sb.WriteString(fmt.Sprintf("- Verified constraint-matched items: `%d / %d` (observed_total=`%d`, unmatched_excluded=`%d`).\n",
			g.VerifiedCount, g.Constraints.TargetCount, g.ObservedCount, unmatched))
		if g.VerifiedCount < g.Constraints.TargetCount {
			sb.WriteString(fmt.Sprintf("- **Shortfall Disclosure**: Only `%d/%d` constraint-matched items were verified from host tool receipts; unverified model claims were omitted.\n",
				g.VerifiedCount, g.Constraints.TargetCount))
		}
	}

	var constraintParts []string
	if strings.TrimSpace(g.Constraints.ResourceType) != "" {
		constraintParts = append(constraintParts, "resource_type="+strings.TrimSpace(g.Constraints.ResourceType))
	}
	if strings.TrimSpace(g.Constraints.TimeWindow) != "" {
		constraintParts = append(constraintParts, "time_window="+strings.TrimSpace(g.Constraints.TimeWindow))
	}
	if strings.TrimSpace(g.Constraints.Timezone) != "" {
		constraintParts = append(constraintParts, "timezone="+strings.TrimSpace(g.Constraints.Timezone))
	}
	if strings.TrimSpace(g.Constraints.TimestampField) != "" {
		constraintParts = append(constraintParts, "timestamp_field="+strings.TrimSpace(g.Constraints.TimestampField))
	}
	if len(constraintParts) > 0 {
		if isVI {
			sb.WriteString(fmt.Sprintf("- Điều kiện đối chiếu: `%s`.\n", strings.Join(constraintParts, ", ")))
		} else {
			sb.WriteString(fmt.Sprintf("- Active constraints: `%s`.\n", strings.Join(constraintParts, ", ")))
		}
	}

	if ledger != nil && ledger.AnyTruncatedShortfall {
		if isVI {
			sb.WriteString(fmt.Sprintf("- **Cảnh báo cắt bớt dữ liệu (`PARTIAL_TRUNCATED`)**: Phản hồi công cụ đã bị cắt bớt (`truncated=true`, `next_offset=%d`).\n", ledger.NextOffsetHint))
		} else {
			sb.WriteString(fmt.Sprintf("- **Truncation Notice (`PARTIAL_TRUNCATED`)**: Tool payload was truncated (`truncated=true`, `next_offset=%d`).\n", ledger.NextOffsetHint))
		}
	}

	if g.Constraints.SortOrder != "" {
		sb.WriteString("\n" + describeResearchStop(StopResearchRanking, userGoal) + "\n")
	}
	if selected := selectGoalCandidates(g.VerifiedResources, g.Constraints); len(selected) > 0 {
		if isVI {
			if g.Constraints.TargetCount > 0 && g.VerifiedCount > g.Constraints.TargetCount {
				sb.WriteString(fmt.Sprintf("- **Danh sách %d ứng viên đã được Host xác minh** (tổng hợp từ `%d` bản ghi duy nhất qua các lượt truy xuất):\n", len(selected), g.VerifiedCount))
			} else {
				sb.WriteString("- **Danh sách mục đã được Host xác minh**:\n")
			}
		} else {
			if g.Constraints.TargetCount > 0 && g.VerifiedCount > g.Constraints.TargetCount {
				sb.WriteString(fmt.Sprintf("- **Host-Verified %d Collected Candidates** (selected across `%d` deduplicated verified records):\n", len(selected), g.VerifiedCount))
			} else {
				sb.WriteString("- **Host-Verified Items**:\n")
			}
		}
		limit := len(selected)
		if limit > 50 {
			limit = 50
		}
		for i := 0; i < limit; i++ {
			r := selected[i]
			label := strings.TrimSpace(r.Value)
			if r.Display != "" && r.Display != r.Value {
				label = fmt.Sprintf("%s (%s)", r.Display, r.Value)
			}
			var meta []string
			if strings.TrimSpace(r.Timestamp) != "" {
				tf := strings.TrimSpace(g.Constraints.TimestampField)
				if tf == "" {
					tf = "time"
				}
				meta = append(meta, fmt.Sprintf("%s=%s", tf, strings.TrimSpace(r.Timestamp)))
			}
			if strings.TrimSpace(r.SourceTool) != "" {
				meta = append(meta, "source="+strings.TrimSpace(r.SourceTool))
			}
			if len(meta) > 0 {
				sb.WriteString(fmt.Sprintf("  %d. %s (`%s`)\n", i+1, label, strings.Join(meta, ", ")))
			} else {
				sb.WriteString(fmt.Sprintf("  %d. %s\n", i+1, label))
			}
		}
	} else {
		if isVI {
			sb.WriteString("- Không có mục nào vượt qua đối chiếu điều kiện từ biên nhận công cụ.\n")
		} else {
			sb.WriteString("- No items passed host constraint validation from tool receipts.\n")
		}
	}
	sb.WriteString(hostGoalEvidenceCloseMarker)
	return sb.String()
}

// renderAuthoritativeStructuredLedgerAnswer renders a standalone host-verified answer
// from HostStructuredEvidenceLedger when payload truncation or search shortfall occurs,
// replacing unverified model prose instead of appending to it.
func renderAuthoritativeStructuredLedgerAnswer(ledger *HostStructuredEvidenceLedger, userGoal, modelHintLang string) string {
	disclosure := RenderHostStructuredEvidenceDisclosure(ledger, userGoal, modelHintLang)
	if disclosure == "" {
		return ""
	}
	cleaned := strings.TrimSpace(disclosure)
	cleaned = strings.TrimPrefix(cleaned, "---")
	return strings.TrimSpace(cleaned)
}

func selectAuthoritativeVerifiedResources(resources []GoalResourceRef, targetCount int) []GoalResourceRef {
	ordered := make([]GoalResourceRef, len(resources))
	copy(ordered, resources)
	hasAnyTS := false
	for _, r := range ordered {
		if _, ok := parseFlexibleEvidenceTimestamp(r.Timestamp); ok {
			hasAnyTS = true
			break
		}
	}
	if hasAnyTS {
		sort.SliceStable(ordered, func(i, j int) bool {
			ti, okI := parseFlexibleEvidenceTimestamp(ordered[i].Timestamp)
			tj, okJ := parseFlexibleEvidenceTimestamp(ordered[j].Timestamp)
			if okI && okJ {
				return ti.After(tj)
			}
			return okI && !okJ
		})
	}
	if targetCount > 0 && len(ordered) > targetCount {
		ordered = ordered[:targetCount]
	}
	return ordered
}

func countVerifiedRecordsInAnswer(answer string, records []HostStructuredEvidenceRecord) int {
	lowerAns := strings.ToLower(answer)
	if strings.TrimSpace(lowerAns) == "" || len(records) == 0 {
		return 0
	}
	matched := 0
	for _, rec := range records {
		id := strings.ToLower(strings.TrimSpace(rec.Identity))
		u := strings.ToLower(strings.TrimSpace(rec.URL))
		if (u != "" && strings.Contains(lowerAns, u)) || (id != "" && strings.Contains(lowerAns, id)) {
			matched++
		}
	}
	return matched
}

func recordPrimaryTimestamp(rec HostStructuredEvidenceRecord) string {
	if strings.TrimSpace(rec.CreatedAt) != "" {
		return strings.TrimSpace(rec.CreatedAt)
	}
	if strings.TrimSpace(rec.PublishedAt) != "" {
		return strings.TrimSpace(rec.PublishedAt)
	}
	return strings.TrimSpace(rec.UpdatedAt)
}

func renderAuthoritativeMultiBatchRecordsAnswer(ledger *HostStructuredEvidenceLedger, userGoal, modelHintLang string) string {
	if ledger == nil || len(ledger.Records) == 0 {
		return ""
	}
	ordered := make([]HostStructuredEvidenceRecord, len(ledger.Records))
	copy(ordered, ledger.Records)
	hasAnyTS := false
	for _, r := range ordered {
		if _, ok := parseFlexibleEvidenceTimestamp(recordPrimaryTimestamp(r)); ok {
			hasAnyTS = true
			break
		}
	}
	if hasAnyTS {
		sort.SliceStable(ordered, func(i, j int) bool {
			ti, okI := parseFlexibleEvidenceTimestamp(recordPrimaryTimestamp(ordered[i]))
			tj, okJ := parseFlexibleEvidenceTimestamp(recordPrimaryTimestamp(ordered[j]))
			if okI && okJ {
				return ti.After(tj)
			}
			return okI && !okJ
		})
	}
	limit := len(ordered)
	if ledger.SearchRequestedCount > 0 && limit > ledger.SearchRequestedCount {
		limit = ledger.SearchRequestedCount
	}
	if limit > 50 {
		limit = 50
	}
	selected := ordered[:limit]
	isVI := detectHostReportLanguage(userGoal, modelHintLang) == HostReportLangVietnamese
	statusLabel := "COMPLETED"
	if ledger.SearchRequestedCount > 0 && len(selected) < ledger.SearchRequestedCount {
		statusLabel = "PARTIAL"
	}
	var sb strings.Builder
	sb.WriteString(hostGoalEvidenceOpenMarker + "\n")
	if isVI {
		sb.WriteString(fmt.Sprintf("**Kết quả tổng hợp và xác minh trực tiếp từ Host (`%s`)**\n", statusLabel))
		if ledger.SearchRequestedCount > 0 {
			sb.WriteString(fmt.Sprintf("- Số mục đã xác minh và trình bày: `%d / %d` (tổng bản ghi duy nhất từ các lượt truy xuất: `%d`).\n",
				len(selected), ledger.SearchRequestedCount, len(ledger.Records)))
		}
		sb.WriteString("- **Danh sách bản ghi đã được Host xác minh**:\n")
	} else {
		sb.WriteString(fmt.Sprintf("**Host-Verified Aggregated Result (`%s`)**\n", statusLabel))
		if ledger.SearchRequestedCount > 0 {
			sb.WriteString(fmt.Sprintf("- Verified items delivered: `%d / %d` (deduplicated across tool batches: `%d`).\n",
				len(selected), ledger.SearchRequestedCount, len(ledger.Records)))
		}
		sb.WriteString("- **Host-Verified Items**:\n")
	}
	for i, r := range selected {
		label := strings.TrimSpace(r.Identity)
		if label == "" {
			label = strings.TrimSpace(r.URL)
		}
		if r.URL != "" && r.URL != label {
			label = fmt.Sprintf("%s (%s)", label, r.URL)
		}
		var meta []string
		if ts := recordPrimaryTimestamp(r); ts != "" {
			meta = append(meta, "time="+ts)
		}
		if r.CanonicalTool != "" {
			meta = append(meta, "source="+r.CanonicalTool)
		}
		if len(meta) > 0 {
			sb.WriteString(fmt.Sprintf("  %d. %s (`%s`)\n", i+1, label, strings.Join(meta, ", ")))
		} else {
			sb.WriteString(fmt.Sprintf("  %d. %s\n", i+1, label))
		}
	}
	sb.WriteString(hostGoalEvidenceCloseMarker)
	return sb.String()
}
