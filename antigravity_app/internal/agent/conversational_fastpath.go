// File: internal/agent/conversational_fastpath.go
// Purpose: Option B M2 Conversational Fast-Path & Unfulfilled Promise Guard.
//          Zero user-prompt keyword routing: the model decides freely whether to
//          converse directly (0 tool calls) or invoke tools. Host verifies that
//          zero-tool replies never get marked COMPLETED when an action obligation
//          or unfulfilled execution promise remains unmet, while genuine direct
//          conversation exits cleanly on Turn 1 without unnecessary background
//          reflection or technical Host Ledger boilerplate.

package agent

import (
	"regexp"
	"strings"
)

// ConversationalFastPathInput captures host-observed signals after a zero-tool model turn.
type ConversationalFastPathInput struct {
	TurnCount            int
	ExecutedToolCount    int
	Answer               string
	Contract             CompletionContract
	TurnProposal         *TurnExecutionProposal
	Ledger               *GoalLedger
	PlanExecutionRequest bool
	PlanningRequest      bool
	ActionRequired       bool
}

// ConversationalFastPathDecision summarizes whether a zero-tool turn qualifies as a
// clean Conversational Fast-Path completion or must be rejected as an unfulfilled promise.
type ConversationalFastPathDecision struct {
	Eligible           bool   `json:"eligible"`
	UnfulfilledPromise bool   `json:"unfulfilled_promise"`
	Reason             string `json:"reason"`
	SkipPostTaskReview bool   `json:"skip_post_task_review"`
}

var (
	// Structural deferred-action promise patterns (evaluated ONLY when ExecutedToolCount == 0
	// and reply is short without delivering a substantive answer or asking a clarifying question).
	// Covers both Vietnamese and English "I'm about to check/run/edit it now, wait..." promises
	// that previously caused the runtime to mark a stalled zero-tool turn as COMPLETED (D13).
	unfulfilledPromisePatterns = []*regexp.Regexp{
		// Vietnamese pure execution promises without action
		regexp.MustCompile(`(?i)^\s*(?:ok(?:e|ey)?|được rồi|vâng|dạ|rồi)[,!.\s-]*(?:để\s+)?(?:mình|tôi|em)\s+(?:sẽ\s+)?(?:kiểm tra|đọc|xem|tra cứu|tìm|chạy|sửa|viết|tạo|cập nhật|thực hiện|triển khai|kiểm chứng)`),
		regexp.MustCompile(`(?i)^\s*(?:để\s+)?(?:mình|tôi|em)\s+(?:sẽ\s+)?(?:đi\s+)?(?:kiểm tra|đọc|xem|tra cứu|tìm kiếm|chạy|sửa|viết|tạo|cập nhật|thực hiện|triển khai|kiểm chứng)\b[^?\n]{0,180}(?:ngay|luôn|bây giờ|nhé|nha|cho bạn|cho anh|cho chị|trước đã|nhé!|\.\.\.)?\s*[.!]*\s*$`),
		// English pure execution promises without action
		regexp.MustCompile(`(?i)^\s*(?:sure|okay|ok|alright|got it|on it|certainly)[,!.\s-]*(?:let me|i(?:'ll| will|'m going to)|allow me to)\s+(?:check|read|inspect|search|look up|run|execute|fix|edit|update|write|create|build|test|verify|investigate)`),
		regexp.MustCompile(`(?i)^\s*(?:let me|i(?:'ll| will|'m going to)|one moment,?\s+i(?:'ll| will))\s+(?:check|read|inspect|search|look up|run|execute|fix|edit|update|write|create|build|test|verify|investigate)\b[^?\n]{0,180}$`),
	}
)

// DetectUnfulfilledActionPromise reports whether a zero-tool assistant turn either
// violated its own action-bearing <turn_contract> proposal or emitted a pure forward-looking
// promise to perform an action without executing any tool (D13).
func DetectUnfulfilledActionPromise(answer string, proposal *TurnExecutionProposal, executedToolCount int) (bool, string) {
	if executedToolCount > 0 {
		return false, ""
	}
	// 1. Structured model self-declaration check (highest confidence, language-independent):
	// If the model's own <turn_contract> declared a state-changing/deliverable/inspection/plan
	// obligation or non-read execution capabilities, yet executed 0 tools, it cannot be COMPLETED.
	if proposal != nil {
		switch strings.ToLower(strings.TrimSpace(string(proposal.Expectation))) {
		case string(ExpectationStateChange), string(ExpectationDeliverableArtifact), string(ExpectationStructuredPlan):
			return true, "PROPOSAL_DECLARED_ACTION_WITHOUT_EXECUTION"
		case string(ExpectationInspectionReport):
			// Inspection report declared with 0 tools executed is an unfulfilled inspection obligation.
			return true, "PROPOSAL_DECLARED_INSPECTION_WITHOUT_TOOL"
		}
		for _, capName := range proposal.Capabilities {
			switch capName {
			case CapProjectWrite, CapScratchWrite, CapCommandExec, CapDesktopControl, CapExternalMutation, CapAgentDelegation, CapScheduleWrite:
				return true, "PROPOSAL_DECLARED_CAPABILITY_WITHOUT_EXECUTION:" + string(capName)
			}
		}
		if len(proposal.ExpectedDeliverables) > 0 {
			return true, "PROPOSAL_DECLARED_DELIVERABLE_WITHOUT_EXECUTION"
		}
	}

	// 2. Pure short zero-tool deferral check:
	// Never flag substantive multi-paragraph explanations, code snippets, or clarifying questions.
	trimmed := strings.TrimSpace(answer)
	if trimmed == "" {
		return false, ""
	}
	if strings.Contains(trimmed, "```") || strings.Contains(trimmed, "?") {
		return false, ""
	}
	// Only inspect compact single/two-sentence deferrals (<= 260 runes).
	if len([]rune(trimmed)) > 260 {
		return false, ""
	}
	for _, pat := range unfulfilledPromisePatterns {
		if pat.MatchString(trimmed) {
			return true, "UNFULFILLED_EXECUTION_PROMISE_NO_TOOL_CALL"
		}
	}
	return false, ""
}

// EvaluateConversationalFastPath determines whether a zero-tool reply is a verified
// conversational fast-path completion or an unfulfilled obligation.
// Primary gate (M3): structured GoalLedger & CompletionContract obligations.
// Secondary fallback: compact deferred-promise regex heuristic (never expanded endlessly).
func EvaluateConversationalFastPath(in ConversationalFastPathInput) ConversationalFastPathDecision {
	if in.ExecutedToolCount > 0 {
		return ConversationalFastPathDecision{
			Eligible:           false,
			UnfulfilledPromise: false,
			Reason:             "TOOL_EXECUTED_AGENT_LOOP",
		}
	}
	if in.PlanExecutionRequest || in.PlanningRequest {
		return ConversationalFastPathDecision{
			Eligible:           false,
			UnfulfilledPromise: false,
			Reason:             "STRUCTURED_PLAN_FLOW_ACTIVE",
		}
	}
	// Primary structured M3 gate: if GoalLedger carries an open execution obligation
	// (external_research, diagnostic, coding, mutation, or unmet target_count) and the
	// turn is NOT an explicitly conversational side-turn, a zero-tool reply cannot be
	// marked COMPLETED regardless of prose phrasing (D13 structured closure).
	turnCat := GoalCategory("")
	if in.TurnProposal != nil {
		turnCat = in.TurnProposal.GoalCategory
	}
	if in.Ledger != nil {
		if openOb, obReason := in.Ledger.HasOpenExecutionObligation(turnCat, in.ExecutedToolCount); openOb {
			return ConversationalFastPathDecision{
				Eligible:           false,
				UnfulfilledPromise: true,
				Reason:             obReason,
			}
		}
	}
	// Secondary structured proposal & compact regex fallback:
	if promised, reason := DetectUnfulfilledActionPromise(in.Answer, in.TurnProposal, in.ExecutedToolCount); promised {
		return ConversationalFastPathDecision{
			Eligible:           false,
			UnfulfilledPromise: true,
			Reason:             reason,
		}
	}
	if in.ActionRequired || in.Contract.RequiresAction || in.Contract.RequiresStateMutation || in.Contract.RequiresDeliverableArtifact || in.Contract.RequestedPatch != nil || in.Contract.requireIDEDelegation {
		return ConversationalFastPathDecision{
			Eligible:           false,
			UnfulfilledPromise: false,
			Reason:             "CONTRACT_REQUIRES_ACTION",
		}
	}
	if strings.TrimSpace(in.Answer) == "" {
		return ConversationalFastPathDecision{
			Eligible:           false,
			UnfulfilledPromise: false,
			Reason:             "EMPTY_ANSWER",
		}
	}
	return ConversationalFastPathDecision{
		Eligible:           true,
		UnfulfilledPromise: false,
		Reason:             "DIRECT_CONVERSATIONAL_FAST_PATH",
		SkipPostTaskReview: true,
	}
}
