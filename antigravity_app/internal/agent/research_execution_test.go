package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ttgide/internal/capabilities"
)

func TestExecutionClosureCalendarContractAndWrongEvidence(t *testing.T) {
	now := time.Date(2026, 6, 5, 0, 30, 0, 0, time.FixedZone("+07", 7*3600))
	ledger := NewGoalLedger("calendar")
	ledger.ReferenceTime = &now
	user := "Find the 2 latest papers published yesterday"
	ledger = ReconcileGoalLedgerTurn(ledger, GoalReconcileInput{
		TurnUserText: user,
		Proposal: &TurnExecutionProposal{
			GoalCategory: GoalCategoryDiagnostic, GoalAction: GoalActionNew, Expectation: ExpectationInspectionReport,
			TargetCount: 7, TimeWindow: "week", Timezone: "+07:00", TimestampField: "published_at", ResourceType: "paper",
		},
	})
	g := ledger.ActiveGoal
	if g.Category != GoalCategoryExternalResearch || g.Constraints.TargetCount != 2 ||
		g.Constraints.WindowStart != "2026-06-03T17:00:00Z" || g.Constraints.SortOrder != "timestamp_desc" ||
		g.Constraints.WindowEnd != "2026-06-04T16:59:59.999999999Z" {
		t.Fatalf("host constraints: %+v", g.Constraints)
	}
	ledger.RecordTurnEvidence(nil, &HostStructuredEvidenceLedger{HostObserved: true, Records: []HostStructuredEvidenceRecord{
		{URL: "https://example.test/good", ResourceType: "paper", PublishedAt: "2026-06-04T00:00:00Z", CreatedAt: "2026-06-02T00:00:00Z"},
		{URL: "https://example.test/wrong-date", ResourceType: "paper", PublishedAt: "2026-06-04T17:01:00Z", CreatedAt: "2026-06-04T00:00:00Z"},
		{URL: "https://example.test/wrong-type", ResourceType: "repository", PublishedAt: "2026-06-04T00:00:00Z"},
	}}, "", true)
	if g.VerifiedCount != 1 || g.ObservedCount != 3 {
		t.Fatalf("wrong type/timestamp matched: verified=%d observed=%d", g.VerifiedCount, g.ObservedCount)
	}
	// A checkpoint crossing midnight must keep the already bound window.
	later := now.Add(24 * time.Hour)
	ledger.ReferenceTime = &later
	ledger = ReconcileGoalLedgerTurn(ledger, GoalReconcileInput{
		TurnUserText: user, IsResume: true, ExecutedToolCount: 1,
		Proposal: &TurnExecutionProposal{GoalCategory: GoalCategoryExternalResearch, GoalAction: GoalActionContinue, TimeWindow: "week"},
	})
	if ledger.ActiveGoal.Constraints.WindowStart != "2026-06-03T17:00:00Z" || ledger.ActiveGoal.VerifiedCount != 1 {
		t.Fatalf("resume shifted the calendar: %+v", ledger.ActiveGoal)
	}
}

func TestExecutionClosureUnknownReadAndMutation(t *testing.T) {
	read := ExecutionReceipt{CanonicalID: "read_file", Effects: []EffectKind{EffectRead}, Outcome: capabilities.OutcomeUnknown}
	write := ExecutionReceipt{CanonicalID: "run_command", Effects: []EffectKind{EffectSystem}, Outcome: capabilities.OutcomeUnknown}
	pivot := newDiagnosticPivotEngine(2)
	for _, tc := range []struct {
		receipts []ExecutionReceipt
		class    FailureClassification
	}{
		{[]ExecutionReceipt{read}, FailureUncertainRead},
		{[]ExecutionReceipt{read, write}, FailureUncertainSideEffects},
		{[]ExecutionReceipt{{Outcome: capabilities.OutcomeUnknown}}, FailureUncertainSideEffects},
	} {
		decision := pivot.Evaluate(nil, DiagnosticPivotInput{Receipts: tc.receipts, AfterResearchBatch: true})
		if decision.Pivot != PivotHaltUncertain || decision.Classification != tc.class || decision.ShouldContinue {
			t.Fatalf("unknown outcome was retried or misclassified: %+v", decision)
		}
	}
}

func TestExecutionClosureProjectionPreservesCanonicalPairs(t *testing.T) {
	raw := strings.Repeat("retained full result\t", 100)
	h := &ContextHistory{messages: []map[string]any{
		{"role": "system", "content": "system controls"},
		{"role": "assistant", "tool_calls": []map[string]any{{"id": "x"}, {"id": "y"}}},
		{"role": "tool", "tool_call_id": "x", "content": raw},
		{"role": "tool", "tool_call_id": "y", "content": raw},
		{"role": "tool", "tool_call_id": "unverified", "content": raw},
	}}
	receipts := []ExecutionReceipt{
		{CallID: "x", Success: true, Verified: true, Metadata: map[string]string{
			"fetch_evidence_present": "true", "fetch_final_url": "https://example.test/page1",
			"fetch_extracted_records_json": "[{\"identity\":\"paper-a\",\"url\":\"https://example.test/paper-a\"}]",
		}},
		{CallID: "y", Success: true, Verified: true, Metadata: map[string]string{
			"fetch_evidence_present": "true", "fetch_final_url": "https://alternate.test/page2",
			"fetch_extracted_records_json": "[{\"identity\":\"paper-a\",\"url\":\"https://example.test/paper-a\"}]",
		}},
	}
	projected := projectResearchHistory(h, receipts, nil)
	if !strings.Contains(fmt.Sprint(projected.messages[3]["content"]), "repeated_records_by_tool_call") ||
		strings.Contains(fmt.Sprint(projected.messages[3]["content"]), "paper-a") || h.messages[3]["content"] != raw ||
		projected.messages[4]["content"] != raw || projected.messages[2]["tool_call_id"] != "x" ||
		projected.messages[3]["tool_call_id"] != "y" {
		t.Fatalf("projection lost provenance or mutated history: %+v", projected.messages)
	}
	cfg := DefaultAgentRuntimeConfig()
	cfg.TokenLimit, cfg.MaxOutputTokens = 1200, 100
	if size, _, ok := researchContextSize(projected.messages, []map[string]any{{"description": raw + raw}}, "mandatory", cfg); ok || size < len(raw)*2 {
		t.Fatalf("whole context guard missed tool schema bytes: %d", size)
	}
}

func TestExecutionClosureRuntimeSynthesisAndDeadline(t *testing.T) {
	for _, mode := range []string{"synthesis", "deadline", "context_limit"} {
		t.Run(mode, func(t *testing.T) {
			var sourceCalls, requests atomic.Int32
			source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				sourceCalls.Add(1)
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode([]map[string]any{{
					"name": "Paper A", "url": "https://example.test/paper-a", "resource_type": "paper", "published_at": "2026-06-04T01:30:00Z",
				}})
			}))
			defer source.Close()
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !strings.Contains(r.URL.Path, "generateContent") && !strings.Contains(strings.ToLower(r.URL.Path), "streamgeneratecontent") {
					t.Logf("auxiliary local HTTP request: %s", r.URL.Path)
					http.Error(w, "unsupported fixture endpoint", 404)
					return
				}
				n := requests.Add(1)
				body, _ := io.ReadAll(r.Body)
				if n == 2 && mode == "deadline" {
					<-r.Context().Done()
					return
				}
				if n == 2 && mode == "synthesis" && !strings.Contains(string(body), "functionResponse") {
					t.Error("synthesis dropped the provider call/result pair")
				}
				if n > 2 {
					t.Error("the model was dispatched after the final boundary")
				}
				w.Header().Set("Content-Type", "text/event-stream")
				// The provider proposes a fetch even at synthesis. It must not execute twice.
				_, _ = io.WriteString(w, makeGeminiSSEChunks(nil, map[string]any{
					"name": "fetch_web_request", "args": map[string]any{"url": fmt.Sprintf("%s/papers?page=%d", source.URL, n)},
				}, 1500, 40))
			}))
			defer provider.Close()
			rt, _ := newAutonomousTestRuntime(t, provider.URL, "gemini-native", "native", "")
			var checkpoints *ResumableManager
			if mode == "deadline" {
				checkpoints = newM3SQLiteResumableManager(t, rt.contextEngine.GetWorkspaceRoot())
				rt.SetResumableManager(checkpoints)
				rt.SetResumableBudgetLimits(0, 3, 0)
			}
			cfg := rt.GetConfig()
			cfg.ERTBCanaryEnabled = false
			cfg.Timeouts.TaskSeconds = 3
			count := 1
			if mode != "synthesis" {
				count = 2
			}
			if mode == "context_limit" {
				cfg.TokenLimit, cfg.MaxOutputTokens = 100, 100
			}
			ctx := WithTurnExecutionProposal(context.Background(), TurnExecutionProposal{
				GoalCategory: GoalCategoryExternalResearch, GoalAction: GoalActionNew, Expectation: ExpectationInspectionReport,
				TargetCount: count, TimeWindow: "2026-06-04", Timezone: "UTC", TimestampField: "published_at", ResourceType: "paper",
				RequiresToolEvidence: true, Capabilities: []ActionCapability{CapProjectRead},
			})
			plan, err := rt.ExecuteWithSystemAndConfig(ctx, "asst_closure_"+mode, "", fmt.Sprintf("Collect %d papers published on 2026-06-04", count), nil, cfg)
			if err != nil || plan == nil {
				t.Fatalf("runtime: %v", err)
			}
			if mode == "context_limit" {
				if requests.Load() != 0 || plan.StopReason != StopResearchContext || plan.TaskCompleted {
					t.Fatalf("oversize request dispatched: requests=%d plan=%+v", requests.Load(), plan)
				}
				return
			}
			if requests.Load() != 2 || sourceCalls.Load() != 1 || !strings.Contains(plan.Answer, "paper-a") {
				t.Fatalf("requests=%d execution=%d answer=%q", requests.Load(), sourceCalls.Load(), plan.Answer)
			}
			if mode == "deadline" {
				if plan.TaskCompleted || plan.StopReason != StopResearchDeadline || !strings.Contains(plan.Answer, "deadline") {
					t.Fatalf("deadline discarded evidence or misreported completion: %+v", plan)
				}
				task, err := checkpoints.store.GetTask("res_asst_closure_deadline")
				if err != nil || task.Budget == nil || !task.Budget.UnknownUsagePending || task.Budget.ReservedRequests != 1 ||
					task.ContextSnapshot == nil || task.Status != TaskStateInterrupted {
					t.Fatalf("checkpoint did not preserve unresolved usage: %+v err=%v", task, err)
				}
				messages := task.ContextSnapshot.ConversationMessages
				if len(messages) == 0 || messages[len(messages)-1]["content"] != plan.Answer {
					t.Fatal("checkpoint and UI answer do not match")
				}
			} else if !plan.TaskCompleted || plan.StopReason != "" {
				t.Fatalf("verified result not completed: %+v", plan)
			}
		})
	}
}
