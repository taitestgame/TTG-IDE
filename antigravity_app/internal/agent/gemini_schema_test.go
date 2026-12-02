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
)

func nativeFixtureTool(name string, properties map[string]any) map[string]any {
	return map[string]any{"type": "function", "function": map[string]any{
		"name": name, "parameters": map[string]any{"type": "object", "properties": properties},
	}}
}

func TestGeminiNativeParameterProjection(t *testing.T) {
	zero := map[string]any{"type": "integer", "enum": []int{0}}
	nested := map[string]any{"type": "array", "items": map[string]any{
		"type": "object", "properties": map[string]any{"limit": zero},
	}}
	for _, tc := range []struct {
		name     string
		property any
		mustHave []string
	}{
		{"zero", zero, []string{`"type":"INTEGER"`, `"minimum":0`, `"maximum":0`}},
		{"arrays", nested, []string{`"type":"ARRAY"`, `"maximum":0`}},
		{"numeric", map[string]any{"type": "number", "enum": []float64{1.2, 4.5}}, []string{`"parametersJsonSchema"`, `"enum":[1.2,4.5]`}},
		{"boolean", map[string]any{"type": "boolean", "enum": []bool{false}}, []string{`"parametersJsonSchema"`, `"enum":[false]`}},
		{"mcp", map[string]any{"type": "object", "additionalProperties": false, "properties": map[string]any{"mode": map[string]any{"type": "integer", "enum": []int{0, 2}}}}, []string{`"parametersJsonSchema"`, `"additionalProperties":false`, `"enum":[0,2]`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tool := nativeFixtureTool("read_measurements", map[string]any{"options": tc.property})
			before, _ := json.Marshal(tool)
			body, err := geminiRequestBody(DefaultAgentRuntimeConfig(), []map[string]any{{"role": "user", "content": "measure"}}, []map[string]any{tool}, false)
			if err != nil {
				t.Fatal(err)
			}
			wire, _ := json.Marshal(body)
			for _, expected := range tc.mustHave {
				if !strings.Contains(string(wire), expected) {
					t.Fatalf("expected %s in %s", expected, wire)
				}
			}
			after, _ := json.Marshal(tool)
			if string(before) != string(after) {
				t.Fatal("canonical declaration changed")
			}
		})
	}
}

func TestGeminiNativeBadSchemaMakesNoHTTPAttempt(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()
	cfg := DefaultAgentRuntimeConfig()
	cfg.BaseURL, cfg.Model, cfg.APIKey = server.URL, "gemini-3.5-flash-lite", "fixture-key"
	bad := nativeFixtureTool("measure", map[string]any{"limit": map[string]any{"type": "integer", "enum": []string{"0"}}})
	_, err := callGeminiNative(context.Background(), "invalid_schema", cfg, []map[string]any{{"role": "user", "content": "measure"}}, []map[string]any{bad}, false, modelCallbacks{})
	if err == nil || !strings.Contains(err.Error(), "GEMINI_SCHEMA_INVALID") || requests.Load() != 0 {
		t.Fatalf("schema error=%v requests=%d", err, requests.Load())
	}
}

func TestGeminiContinuationHTTPFixture(t *testing.T) {
	for _, scenario := range []struct{ name, window, field, query string }{
		{"incident_today", "today", "created", "github trending repositories today"},
		{"incident_week", "week", "", "site:github.com trending repositories"},
		{"holdout_notices", "today", "published", "regional transport notices"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			var requests atomic.Int32
			msgs := []map[string]any{{"role": "user", "content": "Collect the requested records today."}}
			var serverErrors []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				body, _ := io.ReadAll(req.Body)
				request := string(body)
				n := requests.Add(1)
				if n == 2 || n == 3 {
					if strings.Count(request, `"functionResponse"`) != 1 || !strings.Contains(request, "recorded search: 0 verified") {
						serverErrors = append(serverErrors, "continuation omitted or duplicated the tool result")
					}
				}
				if n == 2 {
					if !strings.Contains(request, `"minimum":0`) || strings.Contains(request, `"enum":[0]`) {
						serverErrors = append(serverErrors, "first projection was not integer 0..0")
					}
					w.WriteHeader(http.StatusBadRequest)
					fmt.Fprint(w, `{"error":{"code":400,"status":"INVALID_ARGUMENT","message":"Invalid value at 'tools[0].function_declarations[2].parameters.properties[1].value.enum[0]' (TYPE_STRING), 0"}}`)
					return
				}
				if n == 3 && (!strings.Contains(request, `"parametersJsonSchema"`) || !strings.Contains(request, `"enum":[0]`)) {
					serverErrors = append(serverErrors, "fallback did not preserve canonical integer enum")
				}
				w.Header().Set("Content-Type", "text/event-stream")
				part := map[string]any{"text": "Verified records collected."}
				if n == 1 {
					args := map[string]any{"query": scenario.query, "time_range": scenario.window}
					if scenario.field != "" {
						args["date_field"] = scenario.field
					}
					part = map[string]any{"functionCall": map[string]any{"id": "search", "name": "search_web", "args": args}}
				} else if n == 3 {
					part = map[string]any{"functionCall": map[string]any{"id": "fetch", "name": "fetch_web_request", "args": map[string]any{"url": "https://fixture.invalid/records"}}}
				}
				data, _ := json.Marshal(map[string]any{"responseId": fmt.Sprint("fixture-", n), "candidates": []any{
					map[string]any{"content": map[string]any{"parts": []any{part}}, "finishReason": "STOP"},
				}})
				fmt.Fprintf(w, "data: %s\n\n", data)
			}))
			defer server.Close()
			cfg := DefaultAgentRuntimeConfig()
			cfg.BaseURL, cfg.Model, cfg.APIKey = server.URL, "gemini-3.5-flash-lite", "fixture-key"
			search := nativeFixtureTool("search_web", map[string]any{"query": map[string]any{"type": "string"}})
			fetch := nativeFixtureTool("fetch_web_request", map[string]any{"url": map[string]any{"type": "string"}})
			pure := narrowExecuteCodeSchemaToPureComputation(nativeFixtureTool("execute_code", map[string]any{"code": map[string]any{"type": "string"}}))
			tools := []map[string]any{search, fetch, pure}
			out, err := callGeminiNative(context.Background(), "fixture", cfg, msgs, tools, false, modelCallbacks{})
			if err != nil || out == nil || len(out.ToolCalls) != 1 || out.ToolCalls[0].Name != "search_web" {
				t.Fatalf("first call: %+v %v", out, err)
			}
			msgs = append(msgs, map[string]any{"role": "assistant", "tool_calls": out.ToolCalls}, map[string]any{
				"role": "tool", "tool_call_id": out.ToolCalls[0].ID, "name": "search_web", "content": "recorded search: 0 verified",
			})
			out, err = callGeminiNative(context.Background(), "fixture", cfg, msgs, tools, false, modelCallbacks{})
			if err != nil || out == nil || len(out.ToolCalls) != 1 || out.ToolCalls[0].Name != "fetch_web_request" || requests.Load() != 3 {
				t.Fatalf("recovered continuation: %+v %v requests=%d", out, err, requests.Load())
			}
			msgs = append(msgs, map[string]any{"role": "assistant", "tool_calls": out.ToolCalls}, map[string]any{
				"role": "tool", "tool_call_id": out.ToolCalls[0].ID, "name": "fetch_web_request", "content": "verified structured records",
			})
			out, err = callGeminiNative(context.Background(), "fixture", cfg, msgs, tools, false, modelCallbacks{})
			if err != nil || out == nil || out.ContentText != "Verified records collected." || requests.Load() != 4 || len(serverErrors) != 0 {
				t.Fatalf("final: %+v %v requests=%d assertions=%v", out, err, requests.Load(), serverErrors)
			}
		})
	}
}

func TestProviderFailureSurvivesHostRendering(t *testing.T) {
	failure := &ProviderFailureDetails{
		Provider: "Gemini", HTTPStatus: 400, Reason: "INVALID_ARGUMENT", StopReason: "PROVIDER_TOOL_SCHEMA_REJECTED",
	}
	got := EvaluateUnifiedCompletion(UnifiedCompletionInput{
		FinalAnswer:     "Nhà cung cấp từ chối cấu hình công cụ.",
		HostReport:      &HostAuthoritativeReport{ComposedFinalAnswer: "Host report: 0/10"},
		ProviderFailure: failure,
	})
	if got.TaskCompleted || got.Verdict.Accepted || got.TaskStatus != "FAILED" ||
		got.CheckpointReason != failure.StopReason || strings.Contains(got.FinalAnswer, "0/10") {
		t.Fatalf("unexpected completion %+v", got)
	}
}

func TestGoalCalendarWindowIsNotReplacedByProposal(t *testing.T) {
	for _, goal := range []string{"Find notices posted today", "Tìm tài liệu xuất bản hôm nay"} {
		proposal := &TurnExecutionProposal{GoalCategory: GoalCategoryExternalResearch, TimeWindow: "week", TimestampField: "published"}
		ledger := ReconcileGoalLedgerTurn(nil, GoalReconcileInput{SessionID: "fixture", TurnUserText: goal, Proposal: proposal})
		if ledger.ActiveGoal == nil || ledger.ActiveGoal.Constraints.TimeWindow != "today" ||
			ledger.ActiveGoal.Constraints.TimestampField != "published" || proposal.TimeWindow != "week" {
			t.Fatalf("goal=%q ledger=%+v proposal=%+v", goal, ledger.ActiveGoal, proposal)
		}
	}
}

func TestNativeFirstZeroVerifiedRecordsDoesNotComplete(t *testing.T) {
	receipts := []ExecutionReceipt{{CanonicalID: "search_web", Success: true, Verified: true, Metadata: map[string]string{
		"search_evidence_present": "true", "search_requested_count": "10", "search_retrieved_count": "1",
		"search_verified_matched_count": "0", "search_unverified_count": "1", "search_time_range": "week",
	}}}
	ledger := ReconcileGoalLedgerTurn(nil, GoalReconcileInput{
		SessionID: "fixture", TurnUserText: "Find ten public notices today.",
		Proposal: &TurnExecutionProposal{GoalCategory: GoalCategoryExternalResearch, TimeWindow: "week"},
	})
	got := EvaluateUnifiedCompletion(UnifiedCompletionInput{
		UserGoal: "Find ten public notices today.", FinalAnswer: "I completed the request.",
		GoalLedger: ledger, Receipts: receipts, StructuredLedger: BuildHostStructuredEvidenceLedger(receipts),
	})
	if got.TaskCompleted || ledger.ActiveGoal.VerifiedCount != 0 || ledger.ActiveGoal.Constraints.TimeWindow != "today" {
		t.Fatalf("insufficient evidence accepted: %+v", got)
	}
}

func TestNativeForensicBodiesRedactCredentialAndPrivateWireFields(t *testing.T) {
	const secret = "fixture-exact-key"
	value, ok := diagnosticJSON([]byte(`{"authorization":"Basic hidden","parts":[{"text":"see fixture-exact-key","thoughtSignature":"signature"},{"inlineData":{"data":"binary"}}]}`), secret)
	if !ok {
		t.Fatal("valid body was omitted")
	}
	raw, _ := json.Marshal(value)
	for _, unwanted := range []string{"Basic hidden", secret, `"signature"`, `"binary"`} {
		if strings.Contains(string(raw), unwanted) {
			t.Fatalf("diagnostic retained %q", unwanted)
		}
	}
	d := &diagnosticResponseBody{}
	d.record(make([]byte, maxDiagnosticBodyBytes+1))
	if d.snapshot(secret) != "[OMITTED: body exceeds capture limit]" {
		t.Fatal("oversized raw body was retained")
	}
}
