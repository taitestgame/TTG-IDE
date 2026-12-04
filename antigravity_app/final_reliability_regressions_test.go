package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"ttgide/internal/agent"
)

func TestAssistantCanContinueWithUnresolvedMCPReceipt(t *testing.T) {
	root := t.TempDir()
	catalog, dispatches := startLocalMCPCatalog(t, nil, nil)
	defer catalog.Close()
	var modelRequests atomic.Int32
	var followUpHasDanglingCall atomic.Bool
	args := map[string]any{"server_name": "unknown_receipt", "tool_name": "flaky_query", "arguments": map[string]any{"key": "case"}}
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch modelRequests.Add(1) {
		case 1:
			writeSSENativeToolCall(w, "unconfirmed", "call_mcp_tool", args)
		case 2:
			var request struct {
				Messages []json.RawMessage `json:"messages"`
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				followUpHasDanglingCall.Store(true)
			}
			for _, message := range request.Messages {
				if strings.Contains(string(message), `"id":"unconfirmed"`) {
					followUpHasDanglingCall.Store(true)
				}
			}
			writeSSEChunks(w, []string{"I can continue. The previous tool result is unconfirmed."})
		case 3:
			writeSSENativeToolCall(w, "catalog-read", "list_mcp_tools", map[string]any{"server_name": "unknown_receipt"})
		case 4:
			writeSSEChunks(w, []string{"The read-only catalog is available."})
		case 5:
			writeSSENativeToolCall(w, "different-request", "call_mcp_tool", args)
		default:
			writeSSEChunks(w, []string{"The earlier operation needs reconciliation."})
		}
	}))
	defer provider.Close()
	app := bootScriptedHardeningApp(t, root, provider.URL+"/v1", "native", "full")
	defer app.shutdown(context.Background())
	if err := app.SaveMCPHTTPServer("unknown_receipt", catalog.URL, nil); err != nil {
		t.Fatal(err)
	}
	const session = "asst_unresolved_mcp_followup"
	grant := agent.NewHostTaskGrant("isolated MCP receipt fixture", []agent.ActionCapability{agent.CapProjectRead, agent.CapExternalMutation}, nil)
	execute := func(request, prompt string) (*agent.Plan, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		defer cancel()
		ctx = agent.WithHostTaskGrant(agent.WithRequestID(ctx, request), grant)
		return app.assistant().execute(ctx, session, prompt, nil)
	}
	first, err := execute("first", "Run the MCP query")
	if err == nil || first == nil || !first.UnknownOutcome || dispatches.Load() != 1 {
		t.Fatalf("expected one unresolved dispatch, got count=%d plan=%+v err=%v", dispatches.Load(), first, err)
	}
	next, err := execute("followup", "What happened?")
	if err != nil || next == nil || !strings.Contains(next.Answer, "I can continue") || followUpHasDanglingCall.Load() {
		t.Fatalf("ordinary follow-up did not recover, plan=%+v err=%v", next, err)
	}
	read, err := execute("readonly", "List the available MCP tools")
	if err != nil || read == nil || len(read.ToolCalls) != 1 || read.ToolCalls[0].IsError || !strings.Contains(read.ToolCalls[0].Result, "flaky_query") {
		t.Fatalf("read-only tool was unable to run, plan=%+v err=%v", read, err)
	}
	retry, err := execute("retry", "Run the query again")
	if err == nil || retry == nil || !retry.UnknownOutcome || modelRequests.Load() < 5 || dispatches.Load() != 1 {
		t.Fatalf("unreconciled mutation was not reported as blocked, requests=%d dispatches=%d err=%v", modelRequests.Load(), dispatches.Load(), err)
	}
}

// =============================================================================
// TASK 2 REGRESSION: edit_file Reconciler (OutcomeNoEffect vs UNKNOWN_OUTCOME)
// =============================================================================
func TestFinalTask2_EditFileReconcilerAndSandboxGuidance(t *testing.T) {
	ws := t.TempDir()
	origCode := "package demo\n\nfunc Foo() int { return 1 }\n"
	_ = os.WriteFile(filepath.Join(ws, "demo.go"), []byte(origCode), 0644)

	t.Run("AssistantDirectEditProjectFileReturnsStructuredGuidanceAndNoUnknownOutcome", func(t *testing.T) {
		var turn int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch atomic.AddInt32(&turn, 1) {
			case 1:
				writeSSENativeToolCallWithContract(w, `{"expectation":"deliverable_artifact","capabilities":["project_read","scratch_write"]}`, "td_e1", "tool_describe", map[string]any{"names": []string{"edit_file"}})
			case 2:
				// Model mistakenly calls edit_file("demo.go") directly on Assistant
				writeSSENativeToolCall(w, "e1", "edit_file", map[string]any{
					"path":        "demo.go",
					"target":      "return 1",
					"replacement": "return 2",
				})
			default:
				writeSSEChunks(w, []string{"Đã nhận lỗi sandbox, sẽ dùng ide_control để sửa dự án."})
			}
		}))
		defer srv.Close()

		app := bootScriptedHardeningApp(t, ws, srv.URL+"/v1", "native", "full")
		defer app.shutdown(context.Background())

		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		ctx = agent.WithHostTaskGrant(ctx, agent.NewHostTaskGrant("final_task2_scratch_only", []agent.ActionCapability{agent.CapProjectRead, agent.CapScratchWrite}, nil))
		plan, err := app.assistant().execute(ctx, "asst_edit_sandbox", "Sửa demo.go", nil)
		// Even if completion verifier flags error tool, the tool result MUST NOT be UNKNOWN_OUTCOME
		// and MUST contain structured guidance pointing to ide_control!
		if plan == nil {
			t.Fatalf("expected non-nil plan, err=%v", err)
		}
		foundEdit := false
		for _, tc := range plan.ToolCalls {
			if tc.Name == "edit_file" {
				foundEdit = true
				if strings.Contains(tc.Result, "UNKNOWN_OUTCOME") {
					t.Fatalf("pre-write missing file in scratch must be OutcomeNoEffect, NOT UNKNOWN_OUTCOME: %s", tc.Result)
				}
				if !strings.Contains(tc.Result, "ASSISTANT_SANDBOX_READ_ONLY_PROJECT") || !strings.Contains(tc.Result, "ide_control") {
					t.Fatalf("expected structured sandbox guidance pointing to ide_control, got: %s", tc.Result)
				}
			}
		}
		if !foundEdit {
			t.Fatalf("expected edit_file call to be recorded")
		}
		// Project demo.go MUST remain untouched!
		after, _ := os.ReadFile(filepath.Join(ws, "demo.go"))
		if string(after) != origCode {
			t.Fatalf("SECURITY VIOLATION: project demo.go was modified!")
		}
	})

	t.Run("PatchMismatchOnScratchFileReturnsOutcomeNoEffectNotUnknownOutcome", func(t *testing.T) {
		var turn int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch atomic.AddInt32(&turn, 1) {
			case 1:
				writeSSENativeToolCallWithContract(w, `{"expectation":"deliverable_artifact","capabilities":["project_read","scratch_write"]}`, "td_em", "tool_describe", map[string]any{"names": []string{"edit_file"}})
			case 2:
				writeSSENativeToolCall(w, "e_mis", "edit_file", map[string]any{
					"path":        "scratch.txt",
					"target":      "NON_EXISTENT_SNIPPET",
					"replacement": "NEW",
				})
			case 3:
				// Follow-up valid edit proves session was NOT poisoned by UNKNOWN_OUTCOME!
				writeSSENativeToolCall(w, "e_ok", "edit_file", map[string]any{
					"path":        "scratch.txt",
					"target":      "OLD_VALUE",
					"replacement": "NEW_VALUE",
				})
			default:
				writeSSEChunks(w, []string{"Đã sửa scratch.txt thành NEW_VALUE sau khi nhận lỗi target không khớp."})
			}
		}))
		defer srv.Close()

		app := bootScriptedHardeningApp(t, ws, srv.URL+"/v1", "native", "full")
		defer app.shutdown(context.Background())
		sessScratchDir := app.assistant().sessionWorkspaceDir("asst_edit_mismatch")
		_ = os.WriteFile(filepath.Join(sessScratchDir, "scratch.txt"), []byte("OLD_VALUE\n"), 0644)

		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		ctx = agent.WithHostTaskGrant(ctx, agent.NewHostTaskGrant("final_task2_scratch_mismatch", []agent.ActionCapability{agent.CapProjectRead, agent.CapScratchWrite}, nil))
		plan, err := app.assistant().execute(ctx, "asst_edit_mismatch", "Sửa scratch.txt", nil)
		if err != nil {
			t.Fatalf("expected recovery after patch mismatch without UNKNOWN_OUTCOME halt, got: %v", err)
		}
		if plan == nil || !strings.Contains(plan.Answer, "NEW_VALUE") {
			t.Fatalf("unexpected plan: %#v", plan)
		}
		after, _ := os.ReadFile(filepath.Join(sessScratchDir, "scratch.txt"))
		if !strings.Contains(string(after), "NEW_VALUE") {
			t.Fatalf("expected scratch.txt updated to NEW_VALUE, got: %q", string(after))
		}
	})
}

// =============================================================================
// TASK 4 REGRESSION: Final Response Protocol Recovery (No Tool Replay)
// =============================================================================
func TestFinalTask4_FinalResponseSummaryRecoveryWithoutReplay(t *testing.T) {
	ws := t.TempDir()
	var turn int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&turn, 1)
		switch n {
		case 1:
			writeSSENativeToolCallWithContract(w, `{"expectation":"deliverable_artifact","capabilities":["project_read","scratch_write"]}`, "w1", "write_file", map[string]any{
				"path":    "report.md",
				"content": "TOTAL: 3950\n",
			})
		case 2:
			// Simulate model emitting pure malformed textual directive on final turn
			writeSSEChunks(w, []string{"!call nonexistent_tool foo=\"bar\""})
		default:
			// Bounded text-only summary recovery turn (tools=nil) succeeds!
			writeSSEChunks(w, []string{"Đã ghi tệp report.md với tổng TOTAL: 3950 thành công."})
		}
	}))
	defer srv.Close()

	app := bootScriptedHardeningApp(t, ws, srv.URL+"/v1", "native", "full")
	defer app.shutdown(context.Background())

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	// Phase 4.1 Group B + P14-LIVE-01: Valid summary recovery requires an authorized, genuinely
	// committed artifact write (an unauthorized blocked write must never trigger completion summary).
	ctx = agent.WithHostTaskGrant(ctx, agent.NewHostTaskGrant("task4_valid_summary_recovery", []agent.ActionCapability{agent.CapProjectRead, agent.CapScratchWrite}, nil))
	plan, err := app.assistant().execute(ctx, "asst_task4_summary_rec", "Ghi report.md với TOTAL: 3950.", nil)
	if err != nil {
		t.Fatalf("expected bounded text-only summary recovery to succeed, got: %v", err)
	}
	if plan == nil || !plan.TaskCompleted || !strings.Contains(plan.Answer, "3950") {
		t.Fatalf("expected clean completed final summary containing 3950, got: %#v", plan)
	}
	// Verify write_file ran ONCE and succeeded (no mutation replay!)
	writeCount := 0
	for _, tc := range plan.ToolCalls {
		if tc.Name == "write_file" && !tc.IsError {
			writeCount++
		}
	}
	if writeCount != 1 {
		t.Fatalf("expected write_file executed and succeeded exactly once (no replay), got %d", writeCount)
	}
}

func TestNativeProviderDeadlineKeepsVerifiedProgress(t *testing.T) {
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "report.txt"), []byte("known result\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var requests atomic.Int32
	stop := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 1 {
			writeSSENativeToolCall(w, "read1", "read_file", map[string]any{"path": "report.txt"})
			return
		}
		select {
		case <-r.Context().Done():
		case <-stop:
		}
	}))
	defer srv.Close()
	defer close(stop)
	app := bootScriptedHardeningApp(t, ws, srv.URL+"/v1", "native", "full")
	defer app.shutdown(context.Background())
	cfg := app.agentRuntime.GetConfig()
	cfg.Timeouts.RequestSeconds = 1
	plan, err := app.assistant().executeConfigured(context.Background(), "asst_timeout_progress", "Read report.txt and tell me what you find.", nil, &cfg)
	if err != nil || plan == nil {
		t.Fatalf("expected partial result, got %v", err)
	}
	if plan.TaskCompleted || plan.TaskStatus != "PARTIAL" || plan.ProviderFailure == nil || !strings.Contains(plan.Answer, "known result") {
		t.Fatalf("provider deadline did not preserve verified progress: status=%q answer=%q", plan.TaskStatus, plan.Answer)
	}
	if len(plan.ToolCalls) != 1 || plan.ToolCalls[0].Receipt == nil || !plan.ToolCalls[0].Receipt.Verified {
		t.Fatalf("missing verified read receipt after provider deadline: %#v", plan.ToolCalls)
	}
}

func TestNativeExplorationCannotConsumeFinalSynthesisWindow(t *testing.T) {
	ws := t.TempDir()
	const finding = "verified sample 7618"
	if err := os.WriteFile(filepath.Join(ws, "sample.txt"), []byte(finding), 0600); err != nil {
		t.Fatal(err)
	}
	var requests atomic.Int32
	var finalOnly atomic.Bool
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Tools    []json.RawMessage `json:"tools"`
			Effort   string            `json:"reasoning_effort"`
			Messages []json.RawMessage
		}
		_ = json.NewDecoder(r.Body).Decode(&request)
		switch requests.Add(1) {
		case 1:
			writeSSENativeToolCall(w, "observed", "read_file", map[string]any{"path": "sample.txt"})
		case 2:
			<-r.Context().Done()
		case 3:
			for _, message := range request.Messages {
				if strings.Contains(string(message), finding) {
					finalOnly.Store(len(request.Tools) == 0 && request.Effort == "low")
				}
			}
			writeSSEChunks(w, []string{finding})
		}
	}))
	defer provider.Close()
	app := bootScriptedHardeningApp(t, ws, provider.URL+"/v1", "native", "full")
	defer app.shutdown(context.Background())
	cfg := app.agentRuntime.GetConfig()
	cfg.Model, cfg.MaxTurns = "deepseek-v4-fixture", 5
	cfg.Timeouts.TaskSeconds, cfg.Timeouts.SynthesisReserveSeconds = 9, 2
	cfg.Timeouts.RequestSeconds = 20
	plan, err := app.assistant().executeConfigured(context.Background(), "asst_reserved_synthesis", "Read sample.txt and report the sample.", nil, &cfg)
	if err != nil || plan == nil {
		t.Fatalf("expected synthesis after the exploratory deadline: %v", err)
	}
	if requests.Load() != 3 || !finalOnly.Load() || plan.StopReason != "" || !strings.Contains(plan.Answer, finding) ||
		len(plan.ToolCalls) != 1 || plan.ToolCalls[0].Receipt == nil || !plan.ToolCalls[0].Receipt.Verified {
		t.Fatalf("verified read was not synthesized once: requests=%d final_only=%t stop=%s answer=%q", requests.Load(), finalOnly.Load(), plan.StopReason, plan.Answer)
	}
}

func TestNativeIncompleteSynthesisRetainsVisiblePrefixAndVerifiedRead(t *testing.T) {
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "report.txt"), []byte("verified record 7618"), 0600); err != nil {
		t.Fatal(err)
	}
	var requests atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if requests.Add(1) == 1 {
			writeSSENativeToolCall(w, "read", "read_file", map[string]any{"path": "report.txt"})
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"Incomplete model sentence\"}}]}\n\n"))
	}))
	defer provider.Close()
	app := bootScriptedHardeningApp(t, ws, provider.URL+"/v1", "native", "full")
	defer app.shutdown(context.Background())
	cfg := app.agentRuntime.GetConfig()
	cfg.MaxTurns = 2
	plan, err := app.assistant().executeConfigured(context.Background(), "asst_truncated_synthesis", "Read report.txt and report the record.", nil, &cfg)
	if err != nil || plan == nil {
		t.Fatalf("expected an incomplete answer with evidence: %v", err)
	}
	if plan.TaskCompleted || plan.TaskStatus != "PARTIAL" || requests.Load() != 2 ||
		!strings.Contains(plan.Answer, "verified record 7618") ||
		!strings.Contains(plan.Answer, "Incomplete model response (not verified as final):\nIncomplete model sentence") {
		t.Fatalf("interrupted synthesis was replayed or lost: requests=%d status=%s answer=%q",
			requests.Load(), plan.TaskStatus, plan.Answer)
	}
}

func TestNativeFinalizationRetainsVerifiedResult(t *testing.T) {
	for _, tt := range []struct {
		name  string
		stop  agent.ExecutionStopReason
		final func(http.ResponseWriter)
	}{
		{"DSML", "INVALID_FINAL_TOOL_CALL", func(w http.ResponseWriter) {
			writeSSEChunks(w, []string{"The answer begins here\n<｜DSML｜function_calls>\n<｜DSML｜invoke name=\"write_file\">"})
		}},
		{"budget", agent.StopResearchBudget, func(w http.ResponseWriter) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"The analysis is still in progress\"},\"finish_reason\":\"length\"}]}\n\ndata: [DONE]\n\n"))
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ws := t.TempDir()
			if err := os.WriteFile(filepath.Join(ws, "findings.txt"), []byte("Verified finding: glacier violet\n"), 0600); err != nil {
				t.Fatal(err)
			}
			var requests atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if requests.Add(1) == 1 {
					writeSSENativeToolCall(w, "evidence", "read_file", map[string]any{"path": "findings.txt"})
					return
				}
				tt.final(w)
			}))
			defer srv.Close()
			app := bootScriptedHardeningApp(t, ws, srv.URL+"/v1", "native", "full")
			defer app.shutdown(context.Background())
			cfg := app.agentRuntime.GetConfig()
			cfg.MaxTurns = 2
			plan, err := app.assistant().executeConfigured(context.Background(), "asst_partial_evidence", "Read findings.txt and report the finding.", nil, &cfg)
			if err != nil || plan == nil || plan.TaskCompleted || plan.TaskStatus != "PARTIAL" || plan.StopReason != tt.stop {
				t.Fatalf("expected a partial result for %s, got %+v err=%v", tt.stop, plan, err)
			}
			if requests.Load() != 2 || len(plan.ToolCalls) != 1 || !strings.Contains(plan.Answer, "Verified finding: glacier violet") || strings.Contains(plan.Answer, "<｜DSML｜") {
				t.Fatalf("verified result missing or rejected call leaked: requests=%d calls=%d answer=%q", requests.Load(), len(plan.ToolCalls), plan.Answer)
			}
		})
	}
}

func TestNativeEmptyResponseRetriesWithoutReplayingTools(t *testing.T) {
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "verified.txt"), []byte("verified result cobalt"), 0600); err != nil {
		t.Fatal(err)
	}
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch requests.Add(1) {
		case 1:
			writeSSENativeToolCall(w, "verified", "read_file", map[string]any{"path": "verified.txt"})
		case 2:
			writeSSEChunks(w, nil)
		default:
			writeSSEChunks(w, []string{"verified result cobalt"})
		}
	}))
	defer srv.Close()
	app := bootScriptedHardeningApp(t, ws, srv.URL+"/v1", "native", "full")
	defer app.shutdown(context.Background())
	cfg := app.agentRuntime.GetConfig()
	cfg.MaxTurns = 4
	plan, err := app.assistant().executeConfigured(context.Background(), "asst_empty_retry", "Read verified.txt and summarize it.", nil, &cfg)
	if err != nil || plan == nil || plan.Answer != "verified result cobalt" || plan.UnknownOutcome ||
		requests.Load() != 3 || len(plan.ToolCalls) != 1 || plan.ToolCalls[0].Receipt == nil || !plan.ToolCalls[0].Receipt.Verified {
		t.Fatalf("empty response did not recover from prior receipt: requests=%d plan=%+v err=%v", requests.Load(), plan, err)
	}
}

func TestNativeCheckpointRequiresVerificationBeforeCompletion(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeSSEChunks(w, []string{"The requested verification passed."})
	}))
	defer srv.Close()
	app := bootScriptedHardeningApp(t, t.TempDir(), srv.URL+"/v1", "native", "full")
	defer app.shutdown(context.Background())
	for _, requirement := range []struct {
		session, command string
		ctx              context.Context
	}{
		{"sess_native_required_verification", "go test ./...", context.Background()},
		{"sess_native_required_action", "", agent.WithActionRequired(context.Background(), true)},
	} {
		plan, err := app.triggerAgent(requirement.ctx, requirement.session, "Verify this workspace.", requirement.command, nil)
		if err != nil || plan == nil || plan.TaskCompleted || plan.StopReason != "REQUIRED_EVIDENCE_MISSING" {
			t.Fatalf("unverified model claim completed %s: plan=%+v err=%v", requirement.session, plan, err)
		}
	}
	tasks, err := app.ListResumableTasks()
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, task := range tasks {
		switch task.SessionID {
		case "sess_native_required_verification", "sess_native_required_action":
			if task.Status != agent.TaskStatePartial || task.LeaseInstanceID != "" || task.LeaseOwnerPID != 0 {
				t.Fatalf("unverified result for %s should be PARTIAL with a released lease: %+v", task.SessionID, task)
			}
			found++
		}
	}
	if found != 2 {
		t.Fatalf("missing durable checkpoints for incomplete tasks: got %d", found)
	}
}

func TestNativeResumeKeepsVerifiedReadsAfterRecoverableFailure(t *testing.T) {
	for _, startupFailure := range []bool{false, true} {
		name := "restart-and-resume"
		if startupFailure {
			name = "pre-Core-startup-failure"
		}
		t.Run(name, func(t *testing.T) {
			testNativeResumeAfterRecoverableFailure(t, startupFailure)
		})
	}
}

func testNativeResumeAfterRecoverableFailure(t *testing.T, startupFailure bool) {
	t.Helper()
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "result.txt"), []byte("Result: DUNE-84\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch requests.Add(1) {
		case 1:
			writeSSENativeToolCall(w, "missing", "read_file", map[string]any{"path": "absent.txt"})
		case 2:
			writeSSENativeToolCall(w, "result", "read_file", map[string]any{"path": "result.txt"})
		default:
			writeSSEChunks(w, []string{"DUNE-84"})
		}
	}))
	defer srv.Close()
	app := bootScriptedHardeningApp(t, ws, srv.URL+"/v1", "native", "full")
	defer func() {
		if app != nil {
			app.shutdown(context.Background())
		}
	}()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ctx = agent.WithActionScope(ctx, agent.NewActionScope("native read-only replay", []agent.EffectKind{agent.EffectRead}, nil, ws))
	var taskID string
	app.agentRuntime.SetAfterTurnCheckpointHook(func(turn int, id string) {
		if turn == 2 {
			taskID = id
			cancel()
		}
	})
	_, err := app.triggerAgent(ctx, "sess_native_read_recovery", "Read result.txt and return its reference.", "", nil)
	app.agentRuntime.SetAfterTurnCheckpointHook(nil)
	if err == nil || taskID == "" {
		t.Fatalf("expected interruption at the second checkpoint: task=%q err=%v", taskID, err)
	}
	fingerprint := agent.ComputeWorkspaceSourceFingerprint(ws)
	recovery, err := app.PlanTaskRecovery(taskID, fingerprint)
	if err != nil || !recovery.CanResumeAutomatically || len(recovery.SafePendingSteps) != 0 {
		t.Fatalf("a recorded failed read must not block resume: %#v %v", recovery, err)
	}
	cfg := app.agentRuntime.GetConfig()
	if startupFailure {
		cfg.HarnessProfile = "invalid-fixture-profile"
		app.agentRuntime.SetConfig(cfg)
		failed, runErr := app.ResumeTaskSafe(taskID, fingerprint, recovery.FencingToken)
		if runErr == nil || !strings.Contains(runErr.Error(), "unknown Harness profile") ||
			failed.Status != agent.TaskStateFailed || failed.LeaseInstanceID != "" || failed.LeaseOwnerPID != 0 ||
			failed.FencingToken <= recovery.FencingToken || requests.Load() != 2 ||
			len(failed.Receipts) == 0 || failed.ContextSnapshot == nil {
			t.Fatalf("startup failure must release just its own lease: %+v requests=%d err=%v", failed, requests.Load(), runErr)
		}
		return
	}
	app.shutdown(context.Background())
	app = NewApp()
	if err := app.SetWorkspace(ws); err != nil {
		t.Fatal(err)
	}
	app.agentRuntime.SetConfig(cfg)
	app.agentRuntime.SetPermissionMode("full")
	resumed, err := app.ResumeTaskSafe(taskID, fingerprint, recovery.FencingToken)
	if err != nil || resumed.Status != agent.TaskStateCompleted || requests.Load() != 3 {
		t.Fatalf("expected one synthesis request and no replay: status=%s requests=%d err=%v", resumed.Status, requests.Load(), err)
	}
	if resumed.ContextSnapshot == nil || recovery.RestoredContext == nil || resumed.ContextSnapshot.RequestID == "" || resumed.ContextSnapshot.RequestID != recovery.RestoredContext.RequestID {
		t.Fatal("resume lost the original WAL request identity")
	}
}

func TestNativeCancellationDuringResponseReleasesCheckpointLease(t *testing.T) {
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "result.txt"), []byte("Result: DUNE-84\n"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch requests.Add(1) {
		case 1:
			writeSSENativeToolCall(w, "read", "read_file", map[string]any{"path": "result.txt"})
		case 2:
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"Verified result: \"}}]}\n\n"))
			w.(http.Flusher).Flush()
			cancel()
			<-r.Context().Done()
		default:
			writeSSEChunks(w, []string{"DUNE-84"})
		}
	}))
	defer srv.Close()
	app := bootScriptedHardeningApp(t, ws, srv.URL+"/v1", "native", "full")
	defer app.shutdown(context.Background())
	readOnly := agent.NewActionScope("native read-only replay", []agent.EffectKind{agent.EffectRead}, nil, ws)
	ctx = agent.WithActionScope(ctx, readOnly)
	var taskID string
	app.agentRuntime.SetAfterTurnCheckpointHook(func(_ int, id string) { taskID = id })
	_, err := app.triggerAgent(ctx, "sess_native_cancel_during_response", "Read result.txt and return its reference.", "", nil)
	app.agentRuntime.SetAfterTurnCheckpointHook(nil)
	if !errors.Is(err, context.Canceled) || taskID == "" || requests.Load() != 2 {
		t.Fatalf("expected cancellation during synthesis: task=%q requests=%d err=%v", taskID, requests.Load(), err)
	}
	recovery, err := app.PlanTaskRecovery(taskID, agent.ComputeWorkspaceSourceFingerprint(ws))
	if err != nil || recovery.CurrentStatus != agent.TaskStateInterrupted || !recovery.CanResumeAutomatically ||
		recovery.BudgetSnapshot == nil || recovery.BudgetSnapshot.UsedRequests < 2 ||
		len(recovery.UnknownEffectSteps) != 0 || len(recovery.SafePendingSteps) != 0 {
		t.Fatalf("expected a released lease and retained model usage: %#v %v", recovery, err)
	}
	resumed, err := app.ResumeTaskSafe(taskID, agent.ComputeWorkspaceSourceFingerprint(ws), recovery.FencingToken)
	if err != nil || resumed.Status != agent.TaskStateCompleted || requests.Load() != 3 {
		t.Fatalf("resume should synthesize once without repeating the read: state=%s requests=%d err=%v", resumed.Status, requests.Load(), err)
	}
}

func TestNativeProviderExitReleasesCheckpointLease(t *testing.T) {
	cases := []struct {
		name       string
		httpStatus int
		readFirst  bool
		state      string
	}{
		{"rate-limit-first", http.StatusTooManyRequests, false, agent.TaskStateProviderRateLimited},
		{"rate-limit-after-read", http.StatusTooManyRequests, true, agent.TaskStateProviderRateLimited},
		{"bad-request", http.StatusBadRequest, false, agent.TaskStateFailed},
		{"server-error", http.StatusInternalServerError, false, agent.TaskStateFailed},
		{"answered-after-read", http.StatusOK, true, agent.TaskStateAnswered},
		{"answered-without-tools", http.StatusOK, false, agent.TaskStateAnswered},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ws := t.TempDir()
			if err := os.WriteFile(filepath.Join(ws, "result.txt"), []byte("DUNE-84\n"), 0600); err != nil {
				t.Fatal(err)
			}
			var requests atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if requests.Add(1) == 1 && tc.readFirst {
					writeSSENativeToolCall(w, "read", "read_file", map[string]any{"path": "result.txt"})
					return
				}
				if tc.httpStatus == http.StatusOK {
					writeSSEChunks(w, []string{"DUNE-84"})
					return
				}
				http.Error(w, "fixture provider rejection", tc.httpStatus)
			}))
			defer srv.Close()
			app := bootScriptedHardeningApp(t, ws, srv.URL+"/v1", "native", "full")
			defer app.shutdown(context.Background())
			ctx := agent.WithActionScope(context.Background(), agent.NewActionScope("read-only", []agent.EffectKind{agent.EffectRead}, nil, ws))
			plan, runErr := app.triggerAgent(ctx, "sess_native_provider_exit", "What identifier is listed?", "", nil)
			tasks, err := app.ListResumableTasks()
			if err != nil || len(tasks) != 1 {
				t.Fatalf("missing checkpoint: count=%d error=%v (run error %v)", len(tasks), err, runErr)
			}
			task := tasks[0]
			if task.Status != tc.state || task.LeaseInstanceID != "" || task.LeaseOwnerPID != 0 ||
				task.Budget == nil || task.Budget.UsedRequests != int(requests.Load()) || task.Budget.ReservedRequests != 0 {
				t.Fatalf("wrong terminal state or accounting: state=%s lease=%q budget=%+v (run error %v)", task.Status, task.LeaseInstanceID, task.Budget, runErr)
			}
			if tc.readFirst && len(task.Receipts) != 1 {
				t.Fatalf("lost verified read: %+v", task.Receipts)
			}
			if tc.state == agent.TaskStateAnswered {
				if plan == nil || plan.TaskCompleted || plan.TaskStatus != agent.TaskStateAnswered {
					t.Fatalf("ordinary answer must not certify task completion: %+v", plan)
				}
				after, cancelErr := app.CancelResumableTask(task.TaskID)
				if cancelErr == nil || after.Status != agent.TaskStateAnswered || after.FencingToken != task.FencingToken {
					t.Fatalf("cancel must preserve an answered checkpoint: %+v err=%v", after, cancelErr)
				}
			}
		})
	}
}

func TestNativeVibeBindingUsesExistingTaskApproval(t *testing.T) {
	for _, allow := range []bool{true, false} {
		name := "denied"
		if allow {
			name = "approved"
		}
		t.Run(name, func(t *testing.T) {
			ws := t.TempDir()
			var requests atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch requests.Add(1) {
				case 1:
					writeSSENativeToolCall(w, "describe", "tool_describe", map[string]any{"names": []string{"write_file"}})
				case 2:
					writeSSENativeToolCall(w, "target", "write_file", map[string]any{"path": "chosen.txt", "content": "fixture result\n"})
				case 3:
					if allow {
						writeSSENativeToolCall(w, "unrelated", "write_file", map[string]any{"path": "unrelated.txt", "content": "out of scope"})
					} else {
						writeSSEChunks(w, []string{"Permission denied."})
					}
				default:
					writeSSEChunks(w, []string{"The approved file was written."})
				}
			}))
			defer srv.Close()
			app := bootScriptedHardeningApp(t, ws, srv.URL+"/v1", "native", "full")
			defer app.shutdown(context.Background())
			var approvals int
			app.agentRuntime.SetTaskAuthorizationHandler(func(_ context.Context, req agent.TaskAuthorizationRequest) (agent.HostTaskGrant, bool, error) {
				approvals++
				if len(req.RequestedTargets) != 1 || req.RequestedTargets[0] != "chosen.txt" {
					t.Errorf("unexpected approval targets: %v", req.RequestedTargets)
					return agent.HostTaskGrant{}, false, nil
				}
				return agent.NewHostTaskGrant("fixture operator approval", req.RequestedCapabilities, req.RequestedTargets), allow, nil
			})
			plan, err := app.TriggerAgent("sess_native_interactive", "Write the approved result to chosen.txt.", "", nil)
			if err != nil || plan == nil || approvals != 1 {
				t.Fatalf("expected one task approval on the Vibe binding: approvals=%d err=%v", approvals, err)
			}
			chosen, err := os.ReadFile(filepath.Join(ws, "chosen.txt"))
			if allow && (err != nil || string(chosen) != "fixture result\n") || !allow && !os.IsNotExist(err) {
				t.Fatalf("storage outcome did not follow the operator's decision: contents=%q err=%v", chosen, err)
			}
			if _, err := os.Stat(filepath.Join(ws, "unrelated.txt")); !os.IsNotExist(err) {
				t.Fatalf("approval widened the target boundary: %v", err)
			}
		})
	}
}

func TestNativeTerminalCheckpointRetriesOnlyPersistence(t *testing.T) {
	ws := t.TempDir()
	var requests atomic.Int32
	var pendingFault atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		pendingFault.Store(true)
		writeSSEChunks(w, []string{"The identifier is DUNE-84."})
	}))
	defer srv.Close()
	app := bootScriptedHardeningApp(t, ws, srv.URL+"/v1", "native", "full")
	defer app.shutdown(context.Background())
	rm, release, err := app.resumableManager()
	if err != nil {
		t.Fatal(err)
	}
	var faults atomic.Int32
	rm.SetPersistFault(func() error {
		if pendingFault.Swap(false) {
			faults.Add(1)
			return errors.New("fixture terminal checkpoint write failed")
		}
		return nil
	})
	app.agentRuntime.SetResumableManager(rm)
	release()
	ctx := agent.WithActionScope(context.Background(), agent.NewActionScope("read-only", []agent.EffectKind{agent.EffectRead}, nil, ws))
	_, err = app.triggerAgent(ctx, "sess_native_terminal_persist", "What does the identifier mean?", "", nil)
	if err == nil || !strings.Contains(err.Error(), "CHECKPOINT_PERSIST_FAILED") || requests.Load() != 1 || faults.Load() != 1 {
		t.Fatalf("expected a visible persistence fault without model replay: requests=%d faults=%d error=%v", requests.Load(), faults.Load(), err)
	}
	tasks, err := app.ListResumableTasks()
	if err != nil || len(tasks) != 1 || tasks[0].Status != agent.TaskStateAnswered ||
		tasks[0].LeaseInstanceID != "" || tasks[0].LeaseOwnerPID != 0 ||
		tasks[0].Budget == nil || tasks[0].Budget.UsedRequests != 1 || tasks[0].Budget.ReservedRequests != 0 {
		t.Fatalf("terminal CAS did not settle the original attempt: %+v %v", tasks, err)
	}
}

func TestNativeProviderDNSFailureReleasesCheckpointLease(t *testing.T) {
	ws := t.TempDir()
	app := bootScriptedHardeningApp(t, ws, "http://ttg-native-checkpoint.invalid/v1", "native", "full")
	defer app.shutdown(context.Background())
	ctx := agent.WithActionScope(context.Background(), agent.NewActionScope("read-only", []agent.EffectKind{agent.EffectRead}, nil, ws))
	_, err := app.triggerAgent(ctx, "sess_native_dns_failure", "What identifier is listed?", "", nil)
	if err == nil || !strings.Contains(err.Error(), "lookup ") {
		t.Fatalf("expected the DNS lookup to fail: %v", err)
	}
	tasks, err := app.ListResumableTasks()
	if err != nil || len(tasks) != 1 || tasks[0].Status != agent.TaskStateFailed ||
		tasks[0].LeaseInstanceID != "" || tasks[0].LeaseOwnerPID != 0 ||
		tasks[0].Budget == nil || tasks[0].Budget.ReservedRequests != 0 {
		t.Fatalf("DNS failure left a reservation or lease behind: %+v %v", tasks, err)
	}
}
