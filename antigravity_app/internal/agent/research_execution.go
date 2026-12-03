package agent

import (
	"encoding/json"
	"fmt"
	"maps"
	"sort"
	"strings"
	"time"
)

type ExecutionStopReason string

const (
	StopResearchDeadline   ExecutionStopReason = "DEADLINE_EXCEEDED"
	StopResearchContext    ExecutionStopReason = "REQUEST_CONTEXT_LIMIT"
	StopResearchBudget     ExecutionStopReason = "BUDGET_EXHAUSTED"
	StopResearchNoProgress ExecutionStopReason = "NO_CONSTRAINT_MATCHED_PROGRESS"
	StopResearchPermission ExecutionStopReason = "RESEARCH_PERMISSION_BLOCKED"
	StopResearchRanking    ExecutionStopReason = "RANKING_UNVERIFIED"
	StopUnknownRead        ExecutionStopReason = "UNKNOWN_READ_OUTCOME"
)

func structuredResearchGoal(ledger *GoalLedger) *GoalRecord {
	if ledger == nil || ledger.ActiveGoal == nil {
		return nil
	}
	g := ledger.ActiveGoal
	if g.Category != GoalCategoryExternalResearch || g.RequiresStateMutation ||
		g.RequiresDeliverableArtifact || g.Constraints.TargetCount <= 0 {
		return nil
	}
	return g
}

func researchSynthesisReserve(p RuntimeTimeoutPolicy) time.Duration {
	task := timeoutSeconds(p.TaskSeconds, 300)
	return min(task/5, timeoutSeconds(p.SynthesisReserveSeconds, 15))
}

// Project only the current run's receipt-backed structured results. Keep the
// canonical conversation and the full ToolCall results used by checkpoint,
// Inspector and evidence verification. All native call/result pairs survive.
func projectResearchHistory(history *ContextHistory, receipts []ExecutionReceipt, activeUser map[string]any) *ContextHistory {
	byCall := make(map[string]*HostStructuredEvidenceLedger)
	for _, receipt := range receipts {
		if receipt.CallID == "" || receipt.Metadata["fetch_evidence_present"] != "true" {
			continue
		}
		if evidence := BuildHostStructuredEvidenceLedger([]ExecutionReceipt{receipt}); evidence != nil && len(evidence.Records) > 0 {
			byCall[receipt.CallID] = evidence
		}
	}
	view := *history
	view.messages = make([]map[string]any, 0, len(history.messages))
	seen := make(map[HostStructuredEvidenceRecord]string)
	boundary := activeTurnBoundary(history, activeUser)
	for i, original := range history.messages {
		message := maps.Clone(original)
		id, _ := message["tool_call_id"].(string)
		if result := byCall[id]; i >= boundary && message["role"] == "tool" && result != nil && message["is_error"] != true {
			records := make([]HostStructuredEvidenceRecord, 0, len(result.Records))
			repeated := make(map[string]int)
			for _, item := range result.Records {
				item.ReceiptCallID, item.CanonicalTool, item.SourceURL = "", "", ""
				if prior, exists := seen[item]; exists {
					repeated[prior]++
					continue
				}
				seen[item] = id
				records = append(records, item)
			}
			compact, err := json.Marshal(map[string]any{
				"host_projection": "structured evidence, full result retained by host",
				"records":         records, "repeated_records_by_tool_call": repeated,
				"source":          result.Records[0].SourceURL,
				"items_delivered": result.FetchItemsDeliveredTotal, "items_received": result.FetchItemsReceivedTotal,
				"truncated": result.FetchTruncatedCalls > 0, "next_offset": result.NextOffsetHint,
			})
			if raw, ok := message["content"].(string); ok && err == nil && len(compact) < len(raw) {
				message["content"] = string(compact)
			}
		}
		view.messages = append(view.messages, message)
	}
	return &view
}

// Estimate logical request tokens. Provider accounting remains authoritative.
// This guard includes the whole conversation, system blocks, notices and tools.
type researchContextGuardKey struct{}

type researchContextLimitError struct {
	previousDispatch bool
}

func (e *researchContextLimitError) Error() string { return string(StopResearchContext) }

func researchOutputAllowance(cfg AgentRuntimeConfig) int {
	if cfg.MaxOutputTokens > 0 {
		return cfg.MaxOutputTokens
	}
	return 1024
}

func researchContextSize(messages []map[string]any, tools []map[string]any, notice string, cfg AgentRuntimeConfig) (int, int, bool) {
	body, err := json.Marshal(struct {
		Messages []map[string]any
		Tools    []map[string]any
		Model    string
	}{messagesWithRuntimeNotice(messages, notice), tools, cfg.Model})
	if err != nil {
		return 0, 0, false
	}
	window := cfg.TokenLimit
	if window <= 0 {
		window = 24000
	}
	limit := window - researchOutputAllowance(cfg) - window/20
	estimate := (len(body) + 2) / 3
	return len(body), estimate, limit > 0 && estimate <= limit && len(body) <= 8<<20
}

func describeResearchStop(reason ExecutionStopReason, userGoal string) string {
	if reason == "" {
		return ""
	}
	vi := detectHostReportLanguage(userGoal, "") == HostReportLangVietnamese
	switch reason {
	case StopResearchDeadline:
		if vi {
			return "Đã hết thời gian cho tác vụ."
		}
		return "The task deadline was reached."
	case StopResearchContext:
		if vi {
			return "Lượt tiếp theo vượt giới hạn ngữ cảnh."
		}
		return "The next request would exceed the context limit."
	case StopResearchBudget:
		if vi {
			return "Đã hết ngân sách thực thi."
		}
		return "The execution budget was exhausted."
	case StopResearchNoProgress:
		if vi {
			return "Các lượt truy xuất gần đây không bổ sung mục nào đạt điều kiện."
		}
		return "Recent retrievals added no new constraint-matched items."
	case StopResearchPermission:
		if vi {
			return "Quyền hiện tại không cho phép truy xuất nguồn tiếp theo."
		}
		return "The current permission scope blocks further retrieval."
	case StopResearchRanking:
		if vi {
			return "Chưa xác minh được thứ tự trên toàn bộ nguồn. Danh sách chỉ gồm các ứng viên đã thu thập."
		}
		return "Global ranking remains unverified. The list covers only collected candidates."
	case StopUnknownRead:
		if vi {
			return "Một thao tác đọc không có kết quả đã đối soát."
		}
		return "A read operation ended without a reconciled result."
	default:
		return strings.TrimSpace(fmt.Sprint(reason))
	}
}

func isCountableGoalResource(ref GoalResourceRef) bool {
	return ref.Kind == ResourceKindURL || ref.Kind == ResourceKindResourceIdentity
}

func selectGoalCandidates(resources []GoalResourceRef, constraints GoalConstraints) []GoalResourceRef {
	if constraints.SortOrder == "" {
		countable := make([]GoalResourceRef, 0, len(resources))
		for _, r := range resources {
			if isCountableGoalResource(r) {
				countable = append(countable, r)
			}
		}
		return selectAuthoritativeVerifiedResources(countable, constraints.TargetCount)
	}
	type candidate struct {
		resource  GoalResourceRef
		timestamp time.Time
		valid     bool
	}
	candidates := make([]candidate, 0, len(resources))
	for _, r := range resources {
		if !isCountableGoalResource(r) {
			continue
		}
		raw, reason := selectTimestampForSemantics(r, constraints.TimestampField)
		stamp, ok := parseFlexibleEvidenceTimestamp(raw)
		r.Timestamp = raw
		candidates = append(candidates, candidate{r, stamp, ok && reason == ""})
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		a, b := candidates[i], candidates[j]
		if !a.valid || !b.valid {
			return a.valid && !b.valid
		}
		if constraints.SortOrder == "timestamp_asc" {
			return a.timestamp.Before(b.timestamp)
		}
		return a.timestamp.After(b.timestamp)
	})
	count := len(candidates)
	if constraints.TargetCount > 0 {
		count = min(count, constraints.TargetCount)
	}
	selected := make([]GoalResourceRef, count)
	for i := range selected {
		selected[i] = candidates[i].resource
	}
	return selected
}

// Use canonical receipts. Missing effect metadata is not proof of a read.
func researchReceiptsReadOnly(calls []ToolCall) bool {
	for _, call := range calls {
		if call.Receipt == nil || len(call.Receipt.Effects) == 0 {
			return false
		}
		for _, effect := range call.Receipt.Effects {
			if effect != EffectRead {
				return false
			}
		}
	}
	return true
}

// Collapse exact verified read repeats only in the provider projection. Keep
// every function-response ID and leave the host's conversation and evidence intact.
func projectRepeatedReadResults(history *ContextHistory, receipts []ExecutionReceipt, activeUser map[string]any) *ContextHistory {
	readIDs := map[string]bool{}
	for _, r := range receipts {
		if r.Success && r.Verified && len(r.Effects) == 1 && r.Effects[0] == EffectRead {
			readIDs[r.CallID] = true
		}
	}
	if len(readIDs) < 2 {
		return history
	}
	view := *history
	var projected []map[string]any
	prior := map[string]string{}
	for i := activeTurnBoundary(history, activeUser); i < len(history.messages); i++ {
		m := history.messages[i]
		id, _ := m["tool_call_id"].(string)
		raw, _ := m["content"].(string)
		if m["role"] != "tool" || !readIDs[id] || len(raw) < 240 || m["is_error"] == true {
			continue
		}
		if earlier, found := prior[raw]; found && earlier != id {
			if projected == nil {
				projected = append([]map[string]any(nil), history.messages...)
			}
			msg := maps.Clone(m)
			encoded, _ := json.Marshal(map[string]string{"repeat_of_tool_call": earlier, "status": "identical verified read result"})
			msg["content"] = string(encoded)
			projected[i] = msg
		} else {
			prior[raw] = id
		}
	}
	if projected == nil {
		return history
	}
	view.messages = projected
	return &view
}

func activeTurnBoundary(history *ContextHistory, activeUser map[string]any) int {
	if activeUser == nil {
		return 0
	}
	activeContent := contentText(activeUser["content"])
	for i := len(history.messages) - 1; i >= 0; i-- {
		message := history.messages[i]
		if message["role"] == "user" && !isInternalRuntimeMessage(message) && contentText(message["content"]) == activeContent {
			return i + 1
		}
	}
	return len(history.messages)
}
