package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"ttgide/internal/capabilities"
)

// =============================================================================
// M3 Closure P0-1: Observed vs Constraint-Matched Goal Evidence Validation
// Covers: wrong date, timezone boundary, missing timestamp, timestamp field
// semantics (created_at vs updated_at), wrong resource type, unrelated receipts,
// duplicate records, and cumulative pagination.
// =============================================================================
func TestM3Closure_P0_GoalEvidenceValidation_AllConstraintRejections(t *testing.T) {
	scope := NewActionScope("readonly", []EffectKind{EffectRead}, nil, "/ws")
	// Fixed reference clock: 2026-12-02 12:00:00 +07:00
	loc07 := time.FixedZone("+07:00", 7*3600)
	refClock := time.Date(2026, 12, 2, 12, 0, 0, 0, loc07)

	ledger := ReconcileGoalLedgerTurn(nil, GoalReconcileInput{
		SessionID: "sess_m3_closure_p0_val",
		Proposal: &TurnExecutionProposal{
			Expectation:          ExpectationInspectionReport,
			Capabilities:         []ActionCapability{CapProjectRead},
			GoalCategory:         GoalCategoryExternalResearch,
			GoalAction:           GoalActionNew,
			Objective:            "Find 4 repositories created today (+07:00)",
			TargetCount:          4,
			TimeWindow:           "today",
			Timezone:             "+07:00",
			TimestampField:       "created_at",
			ResourceType:         "repository",
			RequiresToolEvidence: true,
		},
		EffectiveScope: scope,
	})
	ledger.ReferenceTime = &refClock

	// Unrelated read receipts (list_dir, read_file) MUST NOT increment VerifiedCount!
	unrelatedReceipts := []ExecutionReceipt{
		{CallID: "c_ls", CanonicalID: "list_dir", Success: true, Verified: true, Effects: []EffectKind{EffectRead}},
		{CallID: "c_rd", CanonicalID: "read_file", Success: true, Verified: true, Effects: []EffectKind{EffectRead}},
	}

	// Batch 1 mixes valid records, timezone-edge valid record, wrong date, missing timestamp,
	// wrong timestamp field (only updated_at), wrong resource types, and duplicates.
	batch1 := &HostStructuredEvidenceLedger{
		HostObserved: true,
		Records: []HostStructuredEvidenceRecord{
			// VALID #1: created today in +07:00
			{Identity: "org/repo-valid-1", URL: "https://example.org/org/repo-valid-1", ResourceType: "repository", CreatedAt: "2026-12-02T03:00:00Z", ReceiptCallID: "call_1", CanonicalTool: "fetch_web_request"},
			// VALID #2: 2026-12-01T18:00:00Z == 2026-12-02 01:00:00 +07:00 (TODAY in +07:00!)
			{Identity: "org/repo-tz-edge", URL: "https://example.org/org/repo-tz-edge", ResourceType: "repository", CreatedAt: "2026-12-01T18:00:00Z", ReceiptCallID: "call_1", CanonicalTool: "fetch_web_request"},
			// DUPLICATE of VALID #1: must count strictly once!
			{Identity: "org/repo-valid-1", URL: "https://example.org/org/repo-valid-1", ResourceType: "repository", CreatedAt: "2026-12-02T03:00:00Z", ReceiptCallID: "call_1", CanonicalTool: "fetch_web_request"},
			// REJECT: wrong date (2026-12-01 12:00 +07:00 -> yesterday)
			{Identity: "org/repo-old", URL: "https://example.org/org/repo-old", ResourceType: "repository", CreatedAt: "2026-12-01T05:00:00Z", ReceiptCallID: "call_1", CanonicalTool: "fetch_web_request"},
			// REJECT: missing timestamp completely
			{Identity: "org/repo-no-ts", URL: "https://example.org/org/repo-no-ts", ResourceType: "repository", ReceiptCallID: "call_1", CanonicalTool: "fetch_web_request"},
			// REJECT: wrong timestamp field semantics (only UpdatedAt present when TimestampField=="created_at")
			{Identity: "org/repo-only-updated", URL: "https://example.org/org/repo-only-updated", ResourceType: "repository", UpdatedAt: "2026-12-02T04:00:00Z", ReceiptCallID: "call_1", CanonicalTool: "fetch_web_request"},
			// REJECT: explicit wrong resource_type ("issue")
			{Identity: "org/repo/issues/1", URL: "https://example.org/org/repo/issues/1", ResourceType: "issue", CreatedAt: "2026-12-02T04:00:00Z", ReceiptCallID: "call_1", CanonicalTool: "fetch_web_request"},
			// REJECT: structural wrong resource type (URL contains /pull/)
			{Identity: "org/repo/pull/9", URL: "https://example.org/org/repo/pull/9", CreatedAt: "2026-12-02T04:00:00Z", ReceiptCallID: "call_1", CanonicalTool: "fetch_web_request"},
		},
	}

	ledger.RecordTurnEvidence(unrelatedReceipts, batch1, "/ws", true)
	g := ledger.ActiveGoal
	if g.ObservedCount != 7 {
		t.Fatalf("expected 7 distinct observed external resources, got ObservedCount=%d", g.ObservedCount)
	}
	if g.VerifiedCount != 2 {
		t.Fatalf("expected strictly 2 constraint-matched verified items (not 7!), got VerifiedCount=%d; observed=%+v", g.VerifiedCount, g.ObservedResources)
	}
	if g.Status != GoalStatusPartial {
		t.Fatalf("expected GoalStatusPartial (2/4), got %s", g.Status)
	}

	// Verify exact mismatch reasons recorded on rejected observed items.
	reasons := map[string]string{}
	for _, obs := range g.ObservedResources {
		if obs.Display != "" {
			reasons[obs.Display] = obs.MismatchReason
		}
	}
	wantReasons := map[string]string{
		"org/repo-valid-1":      "",
		"org/repo-tz-edge":      "",
		"org/repo-old":          "out_of_time_window",
		"org/repo-no-ts":        "missing_timestamp",
		"org/repo-only-updated": "timestamp_field_mismatch",
		"org/repo/issues/1":     "resource_type_mismatch",
		"org/repo/pull/9":       "resource_type_mismatch",
	}
	for id, want := range wantReasons {
		if got := reasons[id]; got != want {
			t.Errorf("item %s: MismatchReason = %q, want %q", id, got, want)
		}
	}

	// Batch 2 (cumulative pagination): 1 duplicate + 2 new valid items -> reaches 4/4 COMPLETED!
	batch2 := &HostStructuredEvidenceLedger{
		HostObserved: true,
		Records: []HostStructuredEvidenceRecord{
			{Identity: "org/repo-tz-edge", URL: "https://example.org/org/repo-tz-edge", ResourceType: "repository", CreatedAt: "2026-12-01T18:00:00Z", ReceiptCallID: "call_2", CanonicalTool: "fetch_web_request"},
			{Identity: "org/repo-valid-3", URL: "https://example.org/org/repo-valid-3", ResourceType: "repository", CreatedAt: "2026-12-02T04:30:00Z", ReceiptCallID: "call_2", CanonicalTool: "fetch_web_request"},
			{Identity: "org/repo-valid-4", URL: "https://example.org/org/repo-valid-4", ResourceType: "repository", CreatedAt: "2026-12-02T04:45:00Z", ReceiptCallID: "call_2", CanonicalTool: "fetch_web_request"},
		},
	}
	ledger.RecordTurnEvidence(nil, batch2, "/ws", true)
	if g.VerifiedCount != 4 || g.RemainingCount() != 0 || g.Status != GoalStatusCompleted {
		t.Fatalf("after cumulative pagination expected 4/4 completed, got verified=%d rem=%d status=%s", g.VerifiedCount, g.RemainingCount(), g.Status)
	}
}

// =============================================================================
// M3 Closure P0-2: Goal Revision Re-Evaluates Previously Observed Evidence
// =============================================================================
func TestM3Closure_P0_GoalRevisionReevaluatesPriorEvidence(t *testing.T) {
	scope := NewActionScope("readonly", []EffectKind{EffectRead}, nil, "/ws")
	refClock := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)

	ledger := ReconcileGoalLedgerTurn(nil, GoalReconcileInput{
		SessionID: "sess_m3_closure_revise",
		Proposal: &TurnExecutionProposal{
			GoalCategory: GoalCategoryExternalResearch,
			GoalAction:   GoalActionNew,
			Objective:    "Find 4 arxiv papers from last 7 days",
			TargetCount:  4,
			TimeWindow:   "last_7_days",
			Timezone:     "UTC",
			ResourceType: "arxiv_paper",
		},
		EffectiveScope: scope,
	})
	ledger.ReferenceTime = &refClock

	ledger.RecordTurnEvidence(nil, &HostStructuredEvidenceLedger{
		HostObserved: true,
		Records: []HostStructuredEvidenceRecord{
			{Identity: "arxiv:2612.0001", URL: "https://arxiv.org/abs/2612.0001", ResourceType: "arxiv_paper", PublishedAt: "2026-12-02T01:00:00Z", ReceiptCallID: "c1", CanonicalTool: "fetch_web_request"},
			{Identity: "arxiv:2612.0002", URL: "https://arxiv.org/abs/2612.0002", ResourceType: "arxiv_paper", PublishedAt: "2026-12-02T02:00:00Z", ReceiptCallID: "c1", CanonicalTool: "fetch_web_request"},
			{Identity: "arxiv:2611.9998", URL: "https://arxiv.org/abs/2611.9998", ResourceType: "arxiv_paper", PublishedAt: "2026-11-29T10:00:00Z", ReceiptCallID: "c1", CanonicalTool: "fetch_web_request"},
			{Identity: "arxiv:2611.9999", URL: "https://arxiv.org/abs/2611.9999", ResourceType: "arxiv_paper", PublishedAt: "2026-11-30T10:00:00Z", ReceiptCallID: "c1", CanonicalTool: "fetch_web_request"},
		},
	}, "/ws", true)

	if ledger.ActiveGoal.VerifiedCount != 4 || ledger.ActiveGoal.Status != GoalStatusCompleted {
		t.Fatalf("before revision expected 4/4 completed, got verified=%d status=%s", ledger.ActiveGoal.VerifiedCount, ledger.ActiveGoal.Status)
	}

	// User narrows time_window to "today": 2 older papers MUST be invalidated immediately!
	ledger = ReconcileGoalLedgerTurn(ledger, GoalReconcileInput{
		SessionID: "sess_m3_closure_revise",
		Proposal: &TurnExecutionProposal{
			GoalAction: GoalActionRevise,
			TimeWindow: "today",
		},
		EffectiveScope: scope,
	})
	if ledger.ActiveGoal.VerifiedCount != 2 {
		t.Fatalf("revision to 'today' MUST drop VerifiedCount from 4 to 2, got %d", ledger.ActiveGoal.VerifiedCount)
	}
	if ledger.ActiveGoal.Status != GoalStatusPartial {
		t.Fatalf("revision with 2/4 remaining MUST flip status to GoalStatusPartial, got %s", ledger.ActiveGoal.Status)
	}
}

// =============================================================================
// M3 Closure P0-3: Count Alone NEVER Marks Completed When Other Obligations Open
// =============================================================================
func TestM3Closure_P0_MandatoryObligationBlocksPrematureCompletion(t *testing.T) {
	ws := t.TempDir()
	scope := NewActionScope("full", []EffectKind{EffectRead, EffectFileWrite}, nil, ws)
	scope.Capabilities = map[ActionCapability]bool{CapProjectRead: true, CapProjectWrite: true, CapScratchWrite: true}

	ledger := ReconcileGoalLedgerTurn(nil, GoalReconcileInput{
		SessionID: "sess_m3_closure_multi_ob",
		Proposal: &TurnExecutionProposal{
			Expectation:          ExpectationDeliverableArtifact,
			Capabilities:         []ActionCapability{CapProjectRead, CapScratchWrite},
			GoalCategory:         GoalCategoryExternalResearch,
			GoalAction:           GoalActionNew,
			Objective:            "Find 2 packages and write summary.md",
			TargetCount:          2,
			ResourceType:         "npm_package",
			ExpectedDeliverables: []string{"summary.md"},
		},
		EffectiveScope: scope,
	})

	// 2/2 items verified, BUT deliverable file has NOT been written yet -> MUST remain PARTIAL!
	ledger.RecordTurnEvidence(nil, &HostStructuredEvidenceLedger{
		HostObserved: true,
		Records: []HostStructuredEvidenceRecord{
			{Identity: "@acme/a", ResourceType: "npm_package", ReceiptCallID: "c1", CanonicalTool: "fetch_web_request"},
			{Identity: "@acme/b", ResourceType: "npm_package", ReceiptCallID: "c1", CanonicalTool: "fetch_web_request"},
		},
	}, ws, true)

	if ledger.ActiveGoal.VerifiedCount != 2 {
		t.Fatalf("expected 2 verified packages, got %d", ledger.ActiveGoal.VerifiedCount)
	}
	if ledger.ActiveGoal.Status == GoalStatusCompleted {
		t.Fatalf("MUST NOT mark GoalStatusCompleted when ExpectedDeliverables is still unwritten!")
	}
	if ledger.ActiveGoal.Status != GoalStatusPartial {
		t.Fatalf("expected GoalStatusPartial until deliverable written, got %s", ledger.ActiveGoal.Status)
	}

	// Now record verified file write receipt -> NOW transitions to GoalStatusCompleted!
	ledger.RecordTurnEvidence([]ExecutionReceipt{{
		CallID:          "c2",
		CanonicalID:     "write_file",
		Success:         true,
		Verified:        true,
		Effects:         []EffectKind{EffectFileWrite},
		CanonicalTarget: ws + "/summary.md",
	}}, nil, ws, true)

	if ledger.ActiveGoal.Status != GoalStatusCompleted {
		t.Fatalf("expected GoalStatusCompleted after both count and deliverable satisfied, got %s", ledger.ActiveGoal.Status)
	}
}

// =============================================================================
// M3 Closure: Completion State Consistency Across GoalLedger, Plan & Checkpoint
// =============================================================================
func TestM3Closure_CompletionStateConsistency_CheckpointAndPlan(t *testing.T) {
	ws := t.TempDir()
	callIdx := 0
	todayStr := time.Now().UTC().Format("2006-01-02")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		callIdx++
		switch callIdx {
		case 1:
			tc := map[string]any{
				"index": 0, "id": "call_d1", "type": "function",
				"function": map[string]any{"name": "tool_describe", "arguments": `{"names":["fetch_web_request"]}`},
			}
			writeM2OpenAISSE(w, `<turn_contract>{"expectation":"inspection_report","capabilities":["project_read"],"goal_category":"external_research","goal_action":"new","objective":"Find 10 repos today","target_count":10,"time_window":"today","timezone":"UTC","resource_type":"repository","requires_tool_evidence":true}</turn_contract>`, tc)
		case 2:
			tc := map[string]any{
				"index": 0, "id": "call_f1", "type": "function",
				"function": map[string]any{"name": "fetch_web_request", "arguments": `{"url":"https://api.example.org/repos"}`},
			}
			writeM2OpenAISSE(w, "", tc)
		default:
			writeM2OpenAISSE(w, "Đã tìm thấy 3/10 repo hôm nay, còn thiếu 7.", nil)
		}
	}))
	defer srv.Close()

	rt := newM2TestRuntime(t, srv.URL, ws, "native", "ask", nil)
	mgr := newM3SQLiteResumableManager(t, ws)
	rt.SetResumableManager(mgr)
	rt.capManager.Register(capabilities.Tool{
		Definition: capabilities.ToolDefinition{
			Name:        "fetch_web_request",
			Description: "Deterministic fetch returning 3/10 today repos",
			Category:    "web",
			Effects:     []capabilities.EffectKind{capabilities.EffectRead},
			Parameters:  map[string]any{"type": "object", "properties": map[string]any{"url": map[string]any{"type": "string"}}},
		},
		Handler: func(ctx context.Context, args map[string]any) (string, error) {
			var recs []HostStructuredEvidenceRecord
			for i := 1; i <= 3; i++ {
				recs = append(recs, HostStructuredEvidenceRecord{
					Identity:     fmt.Sprintf("org/r-%d", i),
					URL:          fmt.Sprintf("https://example.org/org/r-%d", i),
					ResourceType: "repository",
					CreatedAt:    todayStr + "T01:00:00Z",
				})
			}
			metaJSON, _ := json.Marshal(map[string]any{
				"final_url": "https://api.example.org/repos", "status_code": 200,
				"items_received": 5, "items_delivered": 3, "extracted_records": recs,
			})
			return "ok\n<fetch_web_metadata_json>\n" + string(metaJSON) + "\n</fetch_web_metadata_json>", nil
		},
	})

	sessID := "asst_m3_consistency"
	plan, err := rt.Execute(context.Background(), sessID, "Find 10 repos today", "", nil)
	if err != nil {
		t.Fatalf("Execute failed: %v", err)
	}
	if plan.GoalLedger == nil || plan.GoalLedger.ActiveGoal == nil || plan.GoalLedger.ActiveGoal.Status != GoalStatusPartial {
		t.Fatalf("expected GoalLedger PARTIAL, got %+v", plan.GoalLedger)
	}
	if plan.TaskStatus != "PARTIAL" || plan.TaskCompleted {
		t.Fatalf("Plan contradicted GoalLedger! status=%s completed=%v", plan.TaskStatus, plan.TaskCompleted)
	}
	if plan.CompletionVerdict == nil || plan.CompletionVerdict.Accepted {
		t.Fatalf("CompletionVerdict contradicted GoalLedger! verdict=%+v", plan.CompletionVerdict)
	}
	saved, err := mgr.store.GetTask("res_" + sessID)
	if err != nil {
		t.Fatalf("checkpoint missing: %v", err)
	}
	if saved.Status == TaskStateCompleted {
		t.Fatalf("ResumableTask checkpoint contradicted PARTIAL GoalLedger by saving Status=%s!", saved.Status)
	}
}

// =============================================================================
// M3 Closure: User Message Integrity — Prefix Strings Are NEVER Filtered by Content
// =============================================================================
func TestM3Closure_UserMessagePrefixIntegrity_MetadataOnlyFiltering(t *testing.T) {
	ws := t.TempDir()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeM2OpenAISSE(w, "Đã giữ nguyên toàn bộ tin nhắn của bạn.", nil)
	}))
	defer srv.Close()

	rt := newM2TestRuntime(t, srv.URL, ws, "native", "ask", nil)
	literalMessages := []string{
		"Action protocol (continuation 1/2): đây là câu hỏi thật của người dùng, không được xóa!",
		"[System: Your previous message was a confused log excerpt] Hãy giải thích dòng log này giúp mình.",
	}

	sessID := "asst_m3_prefix_integrity"
	for i, msg := range literalMessages {
		plan, err := rt.Execute(context.Background(), sessID, msg, "", nil)
		if err != nil {
			t.Fatalf("turn %d Execute failed: %v", i+1, err)
		}
		if !plan.TaskCompleted {
			t.Fatalf("turn %d expected TaskCompleted=true, got %s", i+1, plan.TaskStatus)
		}
	}

	hist := rt.sessions.historySnapshot(sessID)
	var storedUsers []string
	for _, m := range hist {
		if m["role"] == "user" {
			if s, ok := m["content"].(string); ok {
				storedUsers = append(storedUsers, s)
			}
		}
	}
	if len(storedUsers) != len(literalMessages) {
		t.Fatalf("expected %d user messages preserved, got %d (%#v)", len(literalMessages), len(storedUsers), storedUsers)
	}
	for i, want := range literalMessages {
		if storedUsers[i] != want {
			t.Fatalf("user message %d mutated or filtered!\nwant: %q\ngot:  %q", i, want, storedUsers[i])
		}
		if gotGoal := extractActiveGoalForIntent(want); !strings.Contains(gotGoal, want) {
			t.Fatalf("extractActiveGoalForIntent stripped literal user text!\nwant: %q\ngot:  %q", want, gotGoal)
		}
	}
}
