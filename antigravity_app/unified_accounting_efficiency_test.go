package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"ttgide/internal/agent"
	asstDisclosure "ttgide/internal/assistant/disclosure"
)

func accountingNativeCall(id, name, arguments string) map[string]any {
	return map[string]any{
		"index": 0, "id": "native-" + id, "type": "function",
		"function": map[string]any{"name": name, "arguments": arguments},
	}
}

func writeSSETextWithUsageAndID(w http.ResponseWriter, chunkID, reqHdrID, content string, pt, ct int, includeUsage bool, calls ...map[string]any) {
	reason := "stop"
	delta := map[string]any{}
	if len(calls) > 0 {
		delta["tool_calls"] = calls
		reason = "tool_calls"
	}
	if content != "" {
		delta["content"] = content
	}

	if reqHdrID != "" {
		w.Header().Set("x-request-id", reqHdrID)
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	flusher, _ := w.(http.Flusher)
	if len(delta) != 0 {
		p := map[string]any{
			"id":      chunkID,
			"choices": []map[string]any{{"index": 0, "delta": delta}},
		}
		b, _ := json.Marshal(p)
		fmt.Fprintf(w, "data: %s\n\n", b)
	}
	fin := map[string]any{
		"id":      chunkID,
		"choices": []map[string]any{{"index": 0, "delta": map[string]any{}, "finish_reason": reason}},
	}
	if includeUsage {
		fin["usage"] = map[string]any{
			"prompt_tokens":     pt,
			"completion_tokens": ct,
			"total_tokens":      pt + ct,
			"prompt_tokens_details": map[string]any{
				"cached_tokens": pt / 4,
			},
		}
	}
	b, _ := json.Marshal(fin)
	fmt.Fprintf(w, "data: %s\n\n", b)
	fmt.Fprint(w, "data: [DONE]\n\n")
	if flusher != nil {
		flusher.Flush()
	}
}

// =============================================================================
// WORKSTREAM 1: Unified Usage Accounting (Parent + Child + Subagent + Dedup + Missing vs 0)
// =============================================================================
func TestUnifiedAccounting_ParentChildSubagentDedupAndMissingUsage(t *testing.T) {
	ws := t.TempDir()
	_ = os.WriteFile(filepath.Join(ws, "go.mod"), []byte("module example.local/uacc\n\ngo 1.22\n"), 0644)
	_ = os.WriteFile(filepath.Join(ws, "val.go"), []byte("package uacc\n\nfunc Val() int { return 1 }\n"), 0644)
	_ = os.WriteFile(filepath.Join(ws, "val_test.go"), []byte("package uacc\n\nimport \"testing\"\n\nfunc TestVal(t *testing.T) { if Val() != 2 { t.Fatal(\"bad\") } }\n"), 0644)

	var asstTurn, codeTurn int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body := string(raw)
		if strings.Contains(body, "TTG Assistant") {
			switch atomic.AddInt32(&asstTurn, 1) {
			case 1:
				w.Header().Set("x-request-id", "hdr-parent-1")
				writeSSETextWithUsageAndID(w, "chatcmpl-p1", "hdr-parent-1", "<turn_contract>{\"expectation\":\"state_change\",\"capabilities\":[\"project_read\",\"agent_delegation\",\"command_exec\"]}</turn_contract>", 100, 20, true, accountingNativeCall("chatcmpl-p1", "ide_control", `{"action":"run_task","goal":"Fix Val in val.go to return 2","wait":true}`))
			case 2:
				writeSSETextWithUsageAndID(w, "chatcmpl-p2", "hdr-parent-2", "", 150, 15, true, accountingNativeCall("chatcmpl-p2", "run_command", `{"command":"go test ./..."}`))
			default:
				// Simulate provider omitting usage on final turn -> UsageProvided=false!
				writeSSETextWithUsageAndID(w, "chatcmpl-p3", "hdr-parent-3", "UNIFIED_ACCOUNTING_VERIFIED", 0, 0, false)
			}
			return
		}
		switch atomic.AddInt32(&codeTurn, 1) {
		case 1:
			writeSSETextWithUsageAndID(w, "chatcmpl-c0", "hdr-child-0", "", 100, 10, true, accountingNativeCall("chatcmpl-c0", "read_file", `{"path":"val.go"}`))
		case 2:
			writeSSETextWithUsageAndID(w, "chatcmpl-c1", "hdr-child-1", "", 200, 30, true, accountingNativeCall("chatcmpl-c1", "write_file", `{"path":"val.go","content":"package uacc\n\nfunc Val() int { return 2 }\n"}`))
		case 3:
			writeSSETextWithUsageAndID(w, "chatcmpl-c2", "hdr-child-2", "", 220, 10, true, accountingNativeCall("chatcmpl-c2", "run_command", `{"command":"go test ./..."}`))
		default:
			writeSSETextWithUsageAndID(w, "chatcmpl-c3", "hdr-child-3", "Fixed Val to return 2 and verified go test passes.", 240, 20, true)
		}
	}))
	defer srv.Close()

	app := bootScriptedHardeningApp(t, ws, srv.URL+"/v1", "native", "full")
	defer app.shutdown(context.Background())

	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()
	ctx = agent.WithHostTaskGrant(ctx, agent.NewHostTaskGrant("unified_acc_delegated_fix", []agent.ActionCapability{agent.CapProjectRead, agent.CapAgentDelegation, agent.CapProjectWrite, agent.CapCommandExec}, nil))
	rootID := "asst_unified_acc_1"
	plan, err := app.assistant().execute(ctx, rootID, "Fix Val in val.go via ide_control and verify with go test.", nil)
	if err != nil || plan == nil || !strings.Contains(plan.Answer, "UNIFIED_ACCOUNTING_VERIFIED") {
		t.Fatalf("expected clean E2E pass, err=%v plan=%#v", err, plan)
	}

	// Verify unified UsageAccumulator captured parent (120 + 165 = 285), coding child (110 + 230 + 230 + 260 = 830),
	// AND any rolled-up background_review under the SAME rootID!
	rootTot := app.usageAcc.TotalsByRootTask(rootID)
	roles := app.usageAcc.TotalsByRole()
	expectedTotal := roles["assistant"].TotalTokens + roles["coding_agent"].TotalTokens + roles["background_review"].TotalTokens
	if roles["assistant"].TotalTokens != 285 || roles["coding_agent"].TotalTokens != 830 {
		t.Fatalf("expected role breakdown assistant=285 coding_agent=830, got %+v", roles)
	}
	if rootTot.TotalTokens != expectedTotal || rootTot.TotalTokens < 1115 {
		t.Fatalf("expected unified root task total=%d (assistant+coding_agent+background_review >= 1115), got %+v (roles=%+v, events=%+v)", expectedTotal, rootTot, roles, app.usageAcc.Events())
	}
	if rootTot.MissingUsageCalls != 1 {
		t.Fatalf("expected exactly 1 call with UsageProvided=false (distinguished from 0), got %d", rootTot.MissingUsageCalls)
	}
	if rootTot.CachedTokens == 0 {
		t.Fatalf("expected non-zero cached tokens tracked in unified accumulator, got %+v", rootTot)
	}
	// Verify correlation-ID deduplication prevents double counting on replayed event
	ev0 := app.usageAcc.Events()[0]
	if _, recorded := app.usageAcc.RecordEvent(ev0); recorded {
		t.Fatalf("duplicate CorrelationID %q MUST NOT be double-counted", ev0.CorrelationID)
	}
	// Verify explicit 0 usage (UsageProvided=true) does NOT increment MissingUsageCalls
	app.usageAcc.RecordEvent(agent.UsageRecord{
		CorrelationID: "req_explicit_zero",
		RootTaskID:    rootID,
		SessionID:     rootID,
		CallerRole:    "probe",
		Model:         "scripted-model",
		UsageProvided: true,
		InputTokens:   0,
		OutputTokens:  0,
		TotalTokens:   0,
	})
	afterZero := app.usageAcc.TotalsByRootTask(rootID)
	if afterZero.MissingUsageCalls != 1 {
		t.Fatalf("explicit 0 tokens with UsageProvided=true must NOT increment MissingUsageCalls, got %d", afterZero.MissingUsageCalls)
	}
	// Verify wire provenance captured CorrelationID and ProviderResponseID under H17 metadata_only JSON-lines contract
	// (no raw prompt/secret leakage while preserving full request/response correlation provenance).
	wirePath := filepath.Join(ws, "ai_traffic.log")
	wireBytes, rErr := os.ReadFile(wirePath)
	if rErr != nil {
		t.Fatalf("expected primary workspace ai_traffic.log at %s: %v", wirePath, rErr)
	}
	var sawCorrID, sawChildRespID bool
	var jsonEntryCount int
	for _, line := range strings.Split(strings.TrimSpace(string(wireBytes)), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var entry struct {
			Mode               string `json:"mode"`
			CorrelationID      string `json:"correlation_id"`
			ProviderResponseID string `json:"provider_response_id"`
		}
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			continue
		}
		if entry.Mode == "" {
			continue
		}
		jsonEntryCount++
		if entry.Mode != agent.WireLogModeMetadata {
			t.Fatalf("expected default wire log mode=%q, got %q", agent.WireLogModeMetadata, entry.Mode)
		}
		if strings.HasPrefix(entry.CorrelationID, "req_") {
			sawCorrID = true
		}
		if entry.ProviderResponseID == "hdr-child-1" {
			sawChildRespID = true
		}
	}
	if jsonEntryCount == 0 || !sawCorrID || !sawChildRespID {
		t.Fatalf("expected metadata_only JSON entries with correlation_id=req_* and provider_response_id=hdr-child-1 in ai_traffic.log, got count=%d corr=%v resp=%v:\n%s", jsonEntryCount, sawCorrID, sawChildRespID, string(wireBytes))
	}
}

// =============================================================================
// WORKSTREAM 2: Global Token Budget Enforcement (Parent + Child Combined Ceiling)
// =============================================================================
func TestGlobalBudgetEnforcement_StopsParentAndChildAcrossRuntimes(t *testing.T) {
	ws := t.TempDir()
	var httpCalls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&httpCalls, 1)
		raw, _ := io.ReadAll(r.Body)
		if strings.Contains(string(raw), "TTG Assistant") {
			// Turn 1 uses 150 tokens (below 200 budget) and delegates to Coding Agent
			writeSSETextWithUsageAndID(w, "c-b1", "hdr-b1", "", 130, 20, true, accountingNativeCall("c-b1", "ide_control", `{"action":"run_task","goal":"Edit app.go","wait":true}`))
			return
		}
		// Coding Agent turn 1 uses 100 tokens -> root total becomes 250 >= 200 budget!
		writeSSETextWithUsageAndID(w, "c-b2", "hdr-b2", "", 80, 20, true, accountingNativeCall("c-b2", "read_file", `{"path":"app.go"}`))
	}))
	defer srv.Close()
	_ = os.WriteFile(filepath.Join(ws, "app.go"), []byte("package app\n"), 0644)

	app := bootScriptedHardeningApp(t, ws, srv.URL+"/v1", "native", "full")
	defer app.shutdown(context.Background())

	rootID := "asst_global_budget_1"
	app.usageAcc.SetTaskBudget(rootID, 200)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	plan, err := app.assistant().execute(ctx, rootID, "Delegate app.go edit.", nil)
	if err == nil && plan != nil && plan.TaskCompleted {
		t.Fatalf("expected task halted by GLOBAL_TOKEN_BUDGET_EXCEEDED, got completed plan=%+v", plan)
	}
	errMsg := ""
	if err != nil {
		errMsg = err.Error()
	}
	if plan != nil {
		errMsg += " " + plan.Answer
	}
	if !strings.Contains(errMsg, "GLOBAL_TOKEN_BUDGET_EXCEEDED") {
		t.Fatalf("expected GLOBAL_TOKEN_BUDGET_EXCEEDED error, got: %s", errMsg)
	}
	// Only 2 HTTP calls should have fired (Parent T1=150, Child T1=100 -> total 250 >= 200 -> Child T2 & Parent T2 blocked BEFORE HTTP!)
	if got := atomic.LoadInt32(&httpCalls); got > 2 {
		t.Fatalf("budget gate must block BEFORE outgoing HTTP request! expected <=2 HTTP calls, got %d", got)
	}
}

// =============================================================================
// WORKSTREAM 5: Coding Agent recovery and varying-range read deduplication on the provider wire
// =============================================================================
func TestCodingAgentEfficiency_InvalidPatchFallbackAndOutgoingHTTPPayloadDedup(t *testing.T) {
	ws := t.TempDir()
	bigContent := "package eff\n\n" + strings.Repeat("// comment_marker_efficiency_test_line\n", 25) + "func F() int { return 1 }\n"
	_ = os.WriteFile(filepath.Join(ws, "eff.go"), []byte(bigContent), 0644)

	var mu sync.Mutex
	var reqBodies []string
	var turn int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		reqBodies = append(reqBodies, string(raw))
		mu.Unlock()
		switch atomic.AddInt32(&turn, 1) {
		case 1:
			writeSSETextWithUsageAndID(w, "e1", "h1", "", 100, 10, true, accountingNativeCall("e1", "read_file", `{"path":"eff.go"}`))
		case 2:
			// Send an invalid native argument frame. It must be rejected before dispatch.
			writeSSETextWithUsageAndID(w, "e2", "h2", "", 120, 15, true, accountingNativeCall("e2", "edit_file", `[]`))
		case 3:
			// Re-read same file with explicit start_line/end_line covering same bytes -> must still deduplicate!
			writeSSETextWithUsageAndID(w, "e3", "h3", "", 130, 12, true, accountingNativeCall("e3", "read_file", `{"path":"eff.go","start_line":1,"end_line":50}`))
		default:
			writeSSETextWithUsageAndID(w, "e4", "h4", "EFFICIENCY_VERIFIED", 140, 10, true)
		}
	}))
	defer srv.Close()

	app := bootScriptedHardeningApp(t, ws, srv.URL+"/v1", "native", "full")
	defer app.shutdown(context.Background())

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	ctx = agent.WithHostTaskGrant(ctx, agent.NewHostTaskGrant("native-schema-regression", []agent.ActionCapability{agent.CapProjectWrite}, []string{"eff.go"}))
	plan, err := app.assistant().execute(ctx, "asst_eff_test", "Inspect eff.go without changing it.", nil)
	if err != nil || plan == nil || plan.UnknownOutcome || !strings.Contains(plan.Answer, "EFFICIENCY_VERIFIED") {
		t.Fatalf("expected recovery and final synthesis, got plan=%+v err=%v", plan, err)
	}
	if actual, err := os.ReadFile(filepath.Join(ws, "eff.go")); err != nil || string(actual) != bigContent {
		t.Fatalf("invalid edit changed the source file: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(reqBodies) < 4 {
		t.Fatalf("expected >=4 outgoing HTTP requests, got %d", len(reqBodies))
	}
	if !strings.Contains(reqBodies[2], "Your previous response was incomplete or malformed") ||
		!strings.Contains(reqBodies[2], "valid JSON arguments and all required fields") {
		t.Fatal("expected the native protocol repair request after malformed edit arguments")
	}
	for _, call := range plan.ToolCalls {
		if call.Name == "edit_file" {
			t.Fatal("malformed native edit reached the execution broker")
		}
	}
	if !strings.Contains(reqBodies[3], "[UNCHANGED_TOOL_RESULT") {
		t.Fatalf("expected varying-range identical read_file to collapse to [UNCHANGED_TOOL_RESULT] in outgoing HTTP payload")
	}
	if cnt := strings.Count(reqBodies[3], "comment_marker_efficiency_test_line"); cnt > 30 {
		t.Fatalf("outgoing HTTP payload duplicated unchanged file bytes: marker count=%d (expected <=30)", cnt)
	}
}

// =============================================================================
// WORKSTREAM 6: Research Lab Reconciler, Subagent ERTB Empty Recovery, & Skill Disclosure
// =============================================================================
func TestBlockers_ExperimentReconcilerSubagentEmptyRecoveryAndSkillDisclosure(t *testing.T) {
	t.Run("ExperimentRunControlledPolicyRejectReturnsOutcomeNoEffectNotUnknownOutcome", func(t *testing.T) {
		ws := t.TempDir()
		_ = os.WriteFile(filepath.Join(ws, "go.mod"), []byte("module example.local/rlrec\n\ngo 1.22\n"), 0644)
		_ = os.WriteFile(filepath.Join(ws, "impl.go"), []byte("package rlrec\n\nfunc Score(n int) int { return n * 2 }\n"), 0644)

		var turn int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			body := string(raw)
			switch atomic.AddInt32(&turn, 1) {
			case 1:
				writeSSETextWithUsageAndID(w, "r0", "hr0", "<turn_contract>{\"expectation\":\"inspection_report\",\"capabilities\":[\"project_read\",\"command_exec\"]}</turn_contract>", 100, 15, true, accountingNativeCall("r0", "tool_describe", `{"names":["experiment_run_controlled"]}`))
			case 2:
				// Deliberately pass disallowed target_file to trigger CANDIDATE_POLICY_REJECTED!
				writeSSETextWithUsageAndID(w, "r1", "hr1", "", 100, 20, true, accountingNativeCall("r1", "experiment_run_controlled", `{"objective":"test policy rejection","target_file":"nonexistent_outside.go","arm_a_source":"package x"}`))
			case 3:
				if strings.Contains(body, "UNKNOWN_OUTCOME: mutating tool") {
					writeSSETextWithUsageAndID(w, "r2", "hr2", "FAILED_GOT_UNKNOWN_OUTCOME", 100, 10, true)
					return
				}
				// Recover by omitting invalid candidate source to run baseline controlled oracle cleanly!
				writeSSETextWithUsageAndID(w, "r2", "hr2", "", 120, 20, true, accountingNativeCall("r2", "experiment_run_controlled", `{"objective":"run clean baseline experiment"}`))
			default:
				writeSSETextWithUsageAndID(w, "r3", "hr3", "EXPERIMENT_RECONCILED_AND_RECOVERED", 130, 15, true)
			}
		}))
		defer srv.Close()

		app := bootScriptedHardeningApp(t, ws, srv.URL+"/v1", "native", "full")
		defer app.shutdown(context.Background())

		ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
		defer cancel()
		plan, err := app.assistant().execute(ctx, "asst_exp_reconcile", "Chạy kiểm chứng experiment_run_controlled trong Research Lab.", nil)
		if err != nil || plan == nil || !strings.Contains(plan.Answer, "EXPERIMENT_RECONCILED_AND_RECOVERED") {
			t.Fatalf("expected clean recovery after CANDIDATE_POLICY_REJECTED without UNKNOWN_OUTCOME, got err=%v plan=%#v", err, plan)
		}
	})

	t.Run("NativeSubagentEmptyResponseRecoversAndRollsUpUsage", func(t *testing.T) {
		ws := t.TempDir()
		_ = os.WriteFile(filepath.Join(ws, "cache.go"), []byte("package app\n\nconst MaxCacheEntries = 512\n"), 0644)

		var parentTurn, subTurn int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			body := string(raw)
			if !strings.Contains(body, "TTG Assistant") {
				switch atomic.AddInt32(&subTurn, 1) {
				case 1:
					// Simulate a native provider stopping before emitting content or a tool call.
					writeSSETextWithUsageAndID(w, "s1", "hs1", "", 80, 15, true)
				case 2:
					writeSSETextWithUsageAndID(w, "s2", "hs2", "", 100, 12, true, accountingNativeCall("s2", "read_file", `{"path":"cache.go"}`))
				default:
					writeSSETextWithUsageAndID(w, "s3", "hs3", "MaxCacheEntries = 512", 120, 10, true)
				}
				return
			}
			switch atomic.AddInt32(&parentTurn, 1) {
			case 1:
				writeSSETextWithUsageAndID(w, "p0", "hp0", "<turn_contract>{\"expectation\":\"inspection_report\",\"capabilities\":[\"project_read\",\"agent_delegation\"]}</turn_contract>", 100, 15, true, accountingNativeCall("p0", "tool_describe", `{"names":["spawn_subagent"]}`))
			case 2:
				writeSSETextWithUsageAndID(w, "p1", "hp1", "", 100, 20, true, accountingNativeCall("p1", "spawn_subagent", `{"tasks":[{"task":"Inspect cache.go and report MaxCacheEntries"}]}`))
			default:
				if strings.Contains(body, "512") {
					writeSSETextWithUsageAndID(w, "p2", "hp2", "SUBAGENT_RECOVERED_512", 150, 15, true)
				} else {
					writeSSETextWithUsageAndID(w, "p2", "hp2", "SUBAGENT_FAILED", 150, 15, true)
				}
			}
		}))
		defer srv.Close()

		app := bootScriptedHardeningApp(t, ws, srv.URL+"/v1", "native", "full")
		defer app.shutdown(context.Background())

		ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		defer cancel()
		rootID := "asst_sub_recover_1"
		plan, err := app.assistant().execute(ctx, rootID, "Dùng subagent phân tích cache.go.", nil)
		if err != nil || plan == nil || !strings.Contains(plan.Answer, "SUBAGENT_RECOVERED_512") {
			t.Fatalf("expected subagent empty-turn recovery + 512 synthesis, got err=%v plan=%#v", err, plan)
		}
		// Verify subagent usage (95 + 112 + 130 = 337) rolled up into parent's unified root total (400 + 337 = 737)!
		roles := app.usageAcc.TotalsByRole()
		if roles["subagent"].TotalTokens != 337 {
			t.Fatalf("expected subagent usage=337 rolled into UsageAccumulator, got %+v", roles)
		}
		rootTot := app.usageAcc.TotalsByRootTask(rootID)
		if rootTot.TotalTokens != 737 {
			t.Fatalf("expected unified root total=737 (parent 400 + subagent 337), got %+v", rootTot)
		}
	})

	t.Run("RecurringWorkflowPromptKeepsSkillViewActiveAndDiscoversSkillManageViaToolSearch", func(t *testing.T) {
		deferred := asstDisclosure.DeferredTools("Chuẩn hóa quy trình compliance CSV-to-JSON lặp lại thường xuyên cho các đợt dữ liệu sau để tái sử dụng.")
		for _, name := range deferred {
			if name == "skill_view" {
				t.Fatalf("expected skill_view in core tools so installed skills load immediately without keyword heuristics")
			}
		}
		foundSkillManage := false
		for _, name := range deferred {
			if name == "skill_manage" {
				foundSkillManage = true
			}
		}
		if !foundSkillManage {
			t.Fatalf("expected skill_manage to stay deferred (discovered semantically via tool_search -> tool_describe, never via Vietnamese keyword matching)")
		}
	})
}
