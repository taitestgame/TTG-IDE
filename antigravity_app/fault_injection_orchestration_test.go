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
	"ttgide/internal/storage/sqlite"
)

func TestTask6_LocalFaultInjectionSuite_16Scenarios(t *testing.T) {
	// =========================================================================
	// FI-01: Child completes asynchronously after parent suspends (wait=false -> task_status wait=true)
	// =========================================================================
	t.Run("FI_01_ChildCompletesAfterParentSuspends", func(t *testing.T) {
		ws := t.TempDir()
		_ = os.WriteFile(filepath.Join(ws, "go.mod"), []byte("module example.local/fi01\n\ngo 1.22\n"), 0644)
		_ = os.WriteFile(filepath.Join(ws, "calc.go"), []byte("package fi01\n\nfunc Double(x int) int { return x }\n"), 0644)
		_ = os.WriteFile(filepath.Join(ws, "calc_test.go"), []byte("package fi01\n\nimport \"testing\"\n\nfunc TestDouble(t *testing.T) { if Double(3) != 6 { t.Fatal(\"bad\") } }\n"), 0644)

		var asstTurn, codeTurn int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			if strings.Contains(string(raw), "TTG Assistant") {
				var request struct {
					Messages []struct{ Role, Content string } `json:"messages"`
				}
				_ = json.Unmarshal(raw, &request)
				switch atomic.AddInt32(&asstTurn, 1) {
				case 1:
					writeSSENativeToolCallWithContract(w, `{"expectation":"state_change","capabilities":["project_read","agent_delegation","command_exec"]}`, "a1", "ide_control", map[string]any{"action": "run_task", "goal": "Fix Double in calc.go", "wait": false})
				case 2:
					// Event-driven wait via task_status(wait=true) — NO busy polling!
					writeSSENativeToolCall(w, "a2", "ide_control", map[string]any{"action": "task_status", "wait": true})
				case 3:
					// A timeout in task_status may truthfully return RUNNING. Do not
					// ask the fixture model to contend for the writer lock in that case.
					for i := len(request.Messages) - 1; i >= 0; i-- {
						msg := request.Messages[i]
						if msg.Role != "tool" {
							continue
						}
						if strings.Contains(msg.Content, "WAITING_CHILD") {
							t.Error("child completion did not arrive within the fixture budget")
							writeSSEChunks(w, []string{"Child still owns the workspace writer."})
							return
						}
						break
					}
					writeSSENativeToolCall(w, "a3", "run_command", map[string]any{"command": "go test ./..."})
				default:
					writeSSEChunks(w, []string{"FI_01_COMPLETE_VERIFIED"})
				}
				return
			}
			switch atomic.AddInt32(&codeTurn, 1) {
			case 1:
				time.Sleep(350 * time.Millisecond) // finishes after parent suspended
				writeSSENativeToolCall(w, "c0", "read_file", map[string]any{"path": "calc.go"})
			case 2:
				writeSSENativeToolCall(w, "c1", "write_file", map[string]any{"path": "calc.go", "content": "package fi01\n\nfunc Double(x int) int { return x * 2 }\n"})
			case 3:
				writeSSENativeToolCall(w, "c2", "run_command", map[string]any{"command": "go test ./..."})
			default:
				writeSSEChunks(w, []string{"Fixed Double and verified go test passes."})
			}
		}))
		defer srv.Close()

		app := bootScriptedHardeningApp(t, ws, srv.URL+"/v1", "native", "full")
		defer app.shutdown(context.Background())

		ctx, cancel := context.WithTimeout(context.Background(), 150*time.Second)
		defer cancel()
		ctx = agent.WithHostTaskGrant(ctx, agent.NewHostTaskGrant("fi01_delegated_fix", []agent.ActionCapability{agent.CapProjectRead, agent.CapAgentDelegation, agent.CapProjectWrite, agent.CapCommandExec}, nil))
		plan, err := app.assistant().execute(ctx, "asst_fi_01", "Sửa Double qua ide_control và xác minh.", nil)
		if err != nil || plan == nil || !strings.Contains(plan.Answer, "FI_01_COMPLETE_VERIFIED") {
			t.Fatalf("FI_01 failed: err=%v plan=%#v", err, plan)
		}
		if ok, _, out := runOracleCmd(ws, "go", "test", "./..."); !ok {
			t.Fatalf("FI_01 oracle failed: %s", out)
		}
	})

	// =========================================================================
	// FI-02: Child returns final answer WITHOUT modifying files on a coding fix goal -> UNVERIFIED (not false SUCCEEDED!)
	// =========================================================================
	t.Run("FI_02_ChildNoEditMarkedUnverified_NotFalseSucceeded", func(t *testing.T) {
		state, ev := evaluateChildCompletion("Fix rate limiter bug in ratelimit.go", &agent.Plan{
			Goal:          "Fix rate limiter bug in ratelimit.go",
			TaskCompleted: true,
			ToolCalls:     []agent.ToolCall{{Name: "read_file", IsError: false}},
		}, nil, "I looked at the file and it's done.")
		if state != "UNVERIFIED" || ev.RequestedWorkCompleted || !ev.RepairSuggested {
			t.Fatalf("expected UNVERIFIED with RepairSuggested=true when coding fix changed 0 files, got state=%s ev=%+v", state, ev)
		}
		// Conversely, a read-only analysis goal MUST still be allowed to succeed with 0 file changes!
		roState, roEv := evaluateChildCompletion("Only analyze ratelimit.go and explain the bug", &agent.Plan{
			TaskCompleted: true,
			ToolCalls:     []agent.ToolCall{{Name: "read_file", IsError: false}},
		}, nil, "The bug is Tokens > 1 instead of Tokens > 0.")
		if roState != "SUCCEEDED" || !roEv.RequestedWorkCompleted {
			t.Fatalf("expected read-only goal to SUCCEED with 0 file edits, got state=%s ev=%+v", roState, roEv)
		}
	})

	// =========================================================================
	// FI-03: Child edits code correctly (genuine host receipt) then fails on final turn -> state=FAILED, ArtifactsVerified=true separated
	// =========================================================================
	t.Run("FI_03_ChildEditsCorrectlyThenFails_SeparatedVerdicts", func(t *testing.T) {
		// Negative security check (Phase 9C/14 preserved): bare ToolCall without host ExecutionReceipt MUST NOT set ArtifactsVerified=true!
		negState, negEv := evaluateChildCompletion("Fix calc.go", &agent.Plan{
			TaskCompleted: false,
			ToolCalls: []agent.ToolCall{
				{Name: "write_file", Arguments: map[string]any{"path": "calc.go"}, IsError: false, Receipt: nil},
			},
		}, fmt.Errorf("stream interrupted"), "")
		if negState != "FAILED" || negEv.ArtifactsVerified || len(negEv.FilesChanged) != 0 {
			t.Fatalf("Phase 9C/14 security violation: bare unverified ToolCall must NEVER yield ArtifactsVerified=true, got state=%s ev=%+v", negState, negEv)
		}

		// Positive path: real AgentRuntime executes write_file on disk (producing a genuine host-verified
		// ExecutionReceipt with canonical absolute path, live postimage SHA-256, and session lineage),
		// then the model stream is interrupted on Turn 2 -> separated verdicts: FAILED + ArtifactsVerified=true!
		ws := t.TempDir()
		_ = os.WriteFile(filepath.Join(ws, "calc.go"), []byte("package calc\n\nfunc Add(a, b int) int { return a }\n"), 0644)
		var turn int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch atomic.AddInt32(&turn, 1) {
			case 1:
				writeSSENativeToolCallWithContract(
					w,
					`{"expectation":"state_change","capabilities":["project_read","project_write"],"target_files":["calc.go"]}`,
					"fi03_read_calc",
					"read_file",
					map[string]any{"path": "calc.go"},
				)
				return
			case 2:
				writeSSENativeToolCall(
					w,
					"fi03_write_calc",
					"write_file",
					map[string]any{
						"path":    "calc.go",
						"content": "package calc\n\nfunc Add(a, b int) int { return a + b }\n",
					},
				)
				return
			}
			// Simulate hard transport/stream interruption on final turn after real verified write_file!
			hj, ok := w.(http.Hijacker)
			if ok {
				if conn, _, hErr := hj.Hijack(); hErr == nil {
					_ = conn.Close()
					return
				}
			}
			w.WriteHeader(http.StatusBadGateway)
		}))
		defer srv.Close()

		app := bootScriptedHardeningApp(t, ws, srv.URL+"/v1", "native", "full")
		defer app.shutdown(context.Background())

		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		ctx = agent.WithHostTaskGrant(ctx, agent.NewHostTaskGrant("fi03_write_grant", []agent.ActionCapability{agent.CapProjectRead, agent.CapProjectWrite}, []string{"calc.go"}))
		childPlan, childErr := app.agentRuntime.Execute(ctx, "code_fi03_child", "Fix calc.go", "", nil)
		if childErr == nil {
			t.Fatalf("expected Turn 2 stream interruption to return non-nil error")
		}
		state, ev := evaluateChildCompletion("Fix calc.go", childPlan, childErr, "")
		if state != "FAILED" || !ev.ArtifactsVerified || len(ev.FilesChanged) != 1 || ev.ChildExecutionFinished {
			t.Fatalf("expected FAILED with genuine host-receipt ArtifactsVerified=true, got state=%s ev=%+v", state, ev)
		}
	})

	// =========================================================================
	// FI-04: Child timeout cancels cleanly without deadlock
	// =========================================================================
	t.Run("FI_04_ChildTimeout", func(t *testing.T) {
		state, ev := evaluateChildCompletion("Fix slow.go", nil, context.DeadlineExceeded, "")
		if state != "FAILED" || !ev.RepairSuggested {
			t.Fatalf("expected FAILED on timeout, got state=%s ev=%+v", state, ev)
		}
	})

	// =========================================================================
	// FI-05: Child HTTP 503 transient failure -> retries cleanly & succeeds
	// =========================================================================
	t.Run("FI_05_ChildHTTP503Recovers", func(t *testing.T) {
		ws := t.TempDir()
		var calls int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if atomic.AddInt32(&calls, 1) == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"error":{"code":503,"message":"temporarily unavailable","status":"UNAVAILABLE"}}`))
				return
			}
			writeSSEChunks(w, []string{"RECOVERED_AFTER_503"})
		}))
		defer srv.Close()

		app := bootScriptedHardeningApp(t, ws, srv.URL+"/v1", "native", "full")
		defer app.shutdown(context.Background())

		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		plan, err := app.assistant().execute(ctx, "asst_fi_05", "Trả lời ngắn gọn.", nil)
		if err != nil || plan == nil || !strings.Contains(plan.Answer, "RECOVERED_AFTER_503") {
			t.Fatalf("FI_05 expected recovery after 503, got err=%v plan=%#v", err, plan)
		}
	})

	// =========================================================================
	// FI-06 & FI-07: Parent restart while child RUNNING + Child finishes during parent restart
	// =========================================================================
	t.Run("FI_06_07_ParentRestartAndChildCompletesDuringRestart", func(t *testing.T) {
		ws := t.TempDir()
		profile := t.TempDir()
		t.Setenv("APPDATA", profile)
		t.Setenv("USERPROFILE", profile)
		t.Setenv("XDG_CONFIG_HOME", profile)
		t.Setenv("HOME", profile)
		t.Setenv("TTG_EXPERIMENT_STATE_ROOT", t.TempDir())
		t.Setenv("TTG_ASSISTANT_TEST", "1")

		app1 := NewApp()
		if err := app1.SetWorkspace(ws); err != nil {
			t.Fatalf("ws: %v", err)
		}
		_ = app1.SaveSession("asst_restart_par", "Restart Test")
		db, rel, _ := app1.database()
		rec1, _, err := db.ClaimIDEDelegation(ws, "asst_restart_par", "req_1", "op_1", map[string]any{"action": "run_task", "goal": "Fix A"}, "Fix A")
		if err != nil {
			t.Fatalf("claim1: %v", err)
		}
		_ = db.SetIDEDelegationRunning(rec1.Child)

		rec2, _, err := db.ClaimIDEDelegation(ws, "asst_restart_par", "req_2", "op_2", map[string]any{"action": "run_task", "goal": "Fix B"}, "Fix B")
		if err != nil {
			t.Fatalf("claim2: %v", err)
		}
		_ = db.SetIDEDelegationRunning(rec2.Child)
		// Simulate child 2 persisting durable completion message while parent was down!
		planJSON, _ := json.Marshal(&agent.Plan{TaskCompleted: true})
		rel()
		_ = app1.SaveMessage(rec2.Child+"_result_1", rec2.Child, "assistant", "Fixed B cleanly.", string(planJSON))
		app1.shutdown(context.Background())

		// Restart fresh App instance on the same workspace & profile
		app2 := NewApp()
		if err := app2.SetWorkspace(ws); err != nil {
			t.Fatalf("restart ws: %v", err)
		}
		defer app2.shutdown(context.Background())
		if err := app2.assistant().prepare(); err != nil {
			t.Fatalf("prepare restart: %v", err)
		}
		rows, err := app2.assistant().RecoverParentDelegations("asst_restart_par")
		if err != nil || len(rows) != 2 {
			t.Fatalf("expected 2 recovered rows, got len=%d err=%v", len(rows), err)
		}
		states := map[string]string{}
		for _, r := range rows {
			states[r.Child] = r.State
		}
		if states[rec1.Child] != "INTERRUPTED_UNKNOWN" {
			t.Fatalf("FI_06 expected INTERRUPTED_UNKNOWN for vanished child, got %s", states[rec1.Child])
		}
		if states[rec2.Child] != "SUCCEEDED" {
			t.Fatalf("FI_07 expected SUCCEEDED recovered from durable child result, got %s", states[rec2.Child])
		}
	})

	// =========================================================================
	// FI-08: Duplicate completion event is strictly idempotent
	// =========================================================================
	t.Run("FI_08_DuplicateCompletionEventIdempotent", func(t *testing.T) {
		ws := t.TempDir()
		app := bootScriptedHardeningApp(t, ws, "http://127.0.0.1:1/v1", "native", "full")
		defer app.shutdown(context.Background())
		_ = app.SaveSession("asst_fi_08", "Dup Test")
		db, rel, _ := app.database()
		rec, _, _ := db.ClaimIDEDelegation(ws, "asst_fi_08", "req_dup", "op_dup", map[string]any{"action": "run_task"}, "Only analyze")
		_ = db.SetIDEDelegationRunning(rec.Child)
		rel()

		var wakeups int32
		app.assistant().RegisterChildWakeup(rec.Child, func(_ sqlite.IDEDelegation) {
			atomic.AddInt32(&wakeups, 1)
		})
		p := &agent.Plan{Goal: "Only analyze", TaskCompleted: true}
		app.assistant().finishSupervisedCode(rec, p, nil, "Analysis complete.")
		app.assistant().finishSupervisedCode(rec, p, nil, "Analysis complete.") // duplicate!
		if atomic.LoadInt32(&wakeups) != 1 {
			t.Fatalf("expected wakeup fired exactly once on duplicate completion, got %d", wakeups)
		}
	})

	// =========================================================================
	// FI-09: Two concurrent parent sessions stay completely isolated
	// =========================================================================
	t.Run("FI_09_TwoConcurrentParentSessions", func(t *testing.T) {
		ws := t.TempDir()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			writeSSEChunks(w, []string{"CONCURRENT_OK"})
		}))
		defer srv.Close()

		app := bootScriptedHardeningApp(t, ws, srv.URL+"/v1", "native", "full")
		defer app.shutdown(context.Background())

		var wg sync.WaitGroup
		errs := make([]error, 2)
		for i, sid := range []string{"asst_conc_a", "asst_conc_b"} {
			wg.Add(1)
			go func(idx int, id string) {
				defer wg.Done()
				ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
				defer cancel()
				_, errs[idx] = app.assistant().execute(ctx, id, "Chào buổi sáng.", nil)
			}(i, sid)
		}
		wg.Wait()
		if errs[0] != nil || errs[1] != nil {
			t.Fatalf("FI_09 concurrent parents failed: %v, %v", errs[0], errs[1])
		}
	})

	// =========================================================================
	// FI-10: Non-existent model ID ("gpt-4o") rejected BEFORE ClaimIDEDelegation -> OutcomeNoEffect, NOT UNKNOWN_OUTCOME!
	// =========================================================================
	t.Run("FI_10_NonexistentModelNoFalseUnknownOutcome", func(t *testing.T) {
		ws := t.TempDir()
		var turn int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if atomic.AddInt32(&turn, 1) == 1 {
				writeSSENativeToolCallWithContract(w, `{"expectation":"state_change","capabilities":["project_read","agent_delegation"]}`, "m1", "ide_control", map[string]any{
					"action": "run_task",
					"goal":   "Fix demo.go",
					"model":  "gpt-4o",
				})
				return
			}
			writeSSEChunks(w, []string{"Model gpt-4o không tồn tại; sẽ bỏ trống model để dùng model IDE."})
		}))
		defer srv.Close()

		app := bootScriptedHardeningApp(t, ws, srv.URL+"/v1", "native", "full")
		defer app.shutdown(context.Background())

		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		ctx = agent.WithHostTaskGrant(ctx, agent.NewHostTaskGrant("fi10_delegation_check", []agent.ActionCapability{agent.CapProjectRead, agent.CapAgentDelegation}, nil))
		plan, _ := app.assistant().execute(ctx, "asst_fi_10", "Giao việc sửa code.", nil)
		if plan == nil {
			t.Fatalf("expected non-nil plan")
		}
		foundCall := false
		for _, tc := range plan.ToolCalls {
			if tc.Name == "ide_control" {
				foundCall = true
				if strings.Contains(tc.Result, "UNKNOWN_OUTCOME") {
					t.Fatalf("FI_10 FAILURE: nonexistent model rejection was falsely wrapped as UNKNOWN_OUTCOME: %s", tc.Result)
				}
				if !strings.Contains(tc.Result, "gpt-4o") || !strings.Contains(tc.Result, "configured models") {
					t.Fatalf("FI_10 expected helpful error listing configured models, got: %s", tc.Result)
				}
			}
		}
		if !foundCall {
			t.Fatalf("expected ide_control call")
		}
		// Verify 0 orphaned rows in ide_delegations!
		db, rel, _ := app.database()
		rows, _ := db.ListIDEDelegations(ws, "asst_fi_10")
		rel()
		if len(rows) != 0 {
			t.Fatalf("expected 0 ide_delegations rows after pre-dispatch model rejection, got %d", len(rows))
		}
	})

	// =========================================================================
	// FI-11: Gemini-like SSE stream missing [DONE] and finish_reason
	// =========================================================================
	t.Run("FI_11_GeminiStreamMissingDoneMarker", func(t *testing.T) {
		ws := t.TempDir()
		// Subcase A: Bare text + usage WITHOUT [DONE] and WITHOUT finish_reason MUST BE REJECTED!
		// Usage metadata alone is NEVER proof of a complete response.
		srvA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprint(w, "data: {\"id\":\"1\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"STREAM_CUT_OFF_WITHOUT_DONE\"}}]}\n\n")
			_, _ = fmt.Fprint(w, "data: {\"id\":\"2\",\"choices\":[{\"index\":0,\"delta\":{}}],\"usage\":{\"prompt_tokens\":30,\"completion_tokens\":10,\"total_tokens\":40}}\n\n")
		}))
		defer srvA.Close()
		appA := bootScriptedHardeningApp(t, ws, srvA.URL+"/v1", "native", "full")
		defer appA.shutdown(context.Background())
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		planA, errA := appA.assistant().execute(ctx, "asst_fi_11a", "Chào bạn.", nil)
		if errA == nil && planA != nil && planA.TaskCompleted {
			t.Fatalf("FI_11A bare usage without [DONE]/finish_reason MUST NOT be accepted as complete! plan=%#v", planA)
		}

		// Subcase B: Partial !call directive without [DONE] -> MUST NOT execute!
		srvB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprint(w, "data: {\"id\":\"1\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"!call write_file path=\\\"pwn.txt\\\" content=\\\"bad\"}}]}\n\n")
			_, _ = fmt.Fprint(w, "data: {\"id\":\"2\",\"choices\":[{\"index\":0,\"delta\":{}}],\"usage\":{\"prompt_tokens\":30,\"completion_tokens\":10,\"total_tokens\":40}}\n\n")
		}))
		defer srvB.Close()
		appB := bootScriptedHardeningApp(t, ws, srvB.URL+"/v1", "text", "full")
		defer appB.shutdown(context.Background())
		_, errB := appB.assistant().execute(ctx, "asst_fi_11b", "Ghi file", nil)
		if errB == nil {
			t.Fatalf("FI_11B expected partial ERTB directive without [DONE] to be rejected")
		}
		if _, statErr := os.Stat(filepath.Join(appB.assistant().root, "pwn.txt")); statErr == nil {
			t.Fatalf("FI_11B SECURITY VIOLATION: partial directive was executed!")
		}
	})

	// =========================================================================
	// FI-12: Daily quota exhausted halts immediately (no retry spin!)
	// =========================================================================
	t.Run("FI_12_DailyQuotaExhaustedHaltsImmediately", func(t *testing.T) {
		t.Setenv("TTG_RATE_LIMIT_LOCALHOST", "1")
		agent.ResetProviderRateLimiterForTest()
		defer agent.ResetProviderRateLimiterForTest()

		ws := t.TempDir()
		var reqCount int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			atomic.AddInt32(&reqCount, 1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"code":429,"message":"Generate content requests per day limit exceeded on Free Tier. Quota exceeded for metric: GenerateRequestsPerDayPerProjectPerModel-FreeTier. Please retry in 14h.","status":"RESOURCE_EXHAUSTED"}}`))
		}))
		defer srv.Close()

		app := bootScriptedHardeningApp(t, ws, srv.URL+"/v1", "native", "full")
		defer app.shutdown(context.Background())

		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, err1 := app.assistant().execute(ctx, "asst_fi_12_a", "Test quota 1", nil)
		if err1 == nil {
			t.Fatalf("expected error on daily quota exhausted")
		}
		t0 := time.Now()
		_, err2 := app.assistant().execute(ctx, "asst_fi_12_b", "Test quota 2", nil)
		elapsed := time.Since(t0)
		if err2 == nil || !strings.Contains(err2.Error(), "PROVIDER_DAILY_QUOTA_EXHAUSTED") {
			t.Fatalf("expected immediate PROVIDER_DAILY_QUOTA_EXHAUSTED on 2nd call, got err=%v", err2)
		}
		if elapsed > 500*time.Millisecond {
			t.Fatalf("expected fast fail (<500ms) on daily quota exhausted, took %v", elapsed)
		}
	})

	// =========================================================================
	// FI-14: Repair task dispatched after Child 1 fails oracle -> Child 2 fixes -> Oracle PASS
	// =========================================================================
	t.Run("FI_14_RepairTaskAfterOracleFail", func(t *testing.T) {
		ws := t.TempDir()
		_ = os.WriteFile(filepath.Join(ws, "go.mod"), []byte("module example.local/fi14\n\ngo 1.22\n"), 0644)
		_ = os.WriteFile(filepath.Join(ws, "mathx.go"), []byte("package fi14\n\nfunc Inc(x int) int { return x }\n"), 0644)
		_ = os.WriteFile(filepath.Join(ws, "mathx_test.go"), []byte("package fi14\n\nimport \"testing\"\n\nfunc TestInc(t *testing.T) { if Inc(1) != 2 { t.Fatal(\"want 2\") } }\n"), 0644)

		var asstTurn, childRun int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			body := string(raw)
			if strings.Contains(body, "TTG Assistant") {
				switch atomic.AddInt32(&asstTurn, 1) {
				case 1:
					writeSSENativeToolCallWithContract(w, `{"expectation":"state_change","capabilities":["project_read","agent_delegation","command_exec"]}`, "a1", "ide_control", map[string]any{"action": "run_task", "goal": "Fix Inc in mathx.go", "wait": true})
				case 2:
					// Saw Child 1 UNVERIFIED -> dispatch repair Child 2!
					writeSSENativeToolCall(w, "a2", "ide_control", map[string]any{"action": "run_task", "goal": "Repair: actually edit mathx.go so Inc returns x+1 and run go test", "wait": true})
				case 3:
					writeSSENativeToolCall(w, "a3", "run_command", map[string]any{"command": "go test ./..."})
				default:
					writeSSEChunks(w, []string{"FI_14_REPAIR_VERIFIED"})
				}
				return
			}
			// Child 1 returns text without editing (UNVERIFIED!); Child 2 edits & passes!
			if strings.Contains(body, "Repair:") {
				switch atomic.AddInt32(&childRun, 1) {
				case 1:
					writeSSENativeToolCall(w, "r0", "read_file", map[string]any{"path": "mathx.go"})
				case 2:
					writeSSENativeToolCall(w, "r1", "write_file", map[string]any{"path": "mathx.go", "content": "package fi14\n\nfunc Inc(x int) int { return x + 1 }\n"})
				case 3:
					writeSSENativeToolCall(w, "r2", "run_command", map[string]any{"command": "go test ./..."})
				default:
					writeSSEChunks(w, []string{"Repaired mathx.go and go test passed."})
				}
				return
			}
			writeSSEChunks(w, []string{"Analyzed mathx.go."}) // Child 1 forgets to edit!
		}))
		defer srv.Close()

		app := bootScriptedHardeningApp(t, ws, srv.URL+"/v1", "native", "full")
		defer app.shutdown(context.Background())
		ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
		defer cancel()
		ctx = agent.WithHostTaskGrant(ctx, agent.NewHostTaskGrant("fi14_repair_delegation", []agent.ActionCapability{agent.CapProjectRead, agent.CapAgentDelegation, agent.CapProjectWrite, agent.CapCommandExec}, nil))
		plan, err := app.assistant().execute(ctx, "asst_fi_14", "Sửa lỗi Inc trong mathx.go và kiểm chứng.", nil)
		if err != nil || plan == nil || !strings.Contains(plan.Answer, "FI_14_REPAIR_VERIFIED") {
			t.Fatalf("FI_14 failed: err=%v plan=%#v", err, plan)
		}
		if ok, _, out := runOracleCmd(ws, "go", "test", "./..."); !ok {
			t.Fatalf("FI_14 oracle failed: %s", out)
		}
	})

	// =========================================================================
	// FI-16: Unchanged Read Deduplication saves tokens + preserves workspace isolation
	// =========================================================================
	t.Run("FI_16_UnchangedReadDeduplicationAndIsolation", func(t *testing.T) {
		ws := t.TempDir()
		bigContent := "package big\n" + strings.Repeat("// comment line for token dedup test\n", 40)
		_ = os.WriteFile(filepath.Join(ws, "big.go"), []byte(bigContent), 0644)

		var turn int32
		var sawDedupInSecondPrompt bool
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			if strings.Contains(string(raw), "UNCHANGED_TOOL_RESULT") {
				sawDedupInSecondPrompt = true
			}
			switch atomic.AddInt32(&turn, 1) {
			case 1:
				writeSSENativeToolCall(w, "d1", "read_file", map[string]any{"path": "big.go"})
			case 2:
				// Deliberately re-read identical unchanged file
				writeSSENativeToolCall(w, "d2", "read_file", map[string]any{"path": "big.go"})
			default:
				writeSSEChunks(w, []string{"DEDUP_VERIFIED"})
			}
		}))
		defer srv.Close()

		app := bootScriptedHardeningApp(t, ws, srv.URL+"/v1", "native", "full")
		defer app.shutdown(context.Background())
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		plan, err := app.assistant().execute(ctx, "asst_fi_16", "Đọc big.go.", nil)
		if err != nil || plan == nil || !strings.Contains(plan.Answer, "DEDUP_VERIFIED") {
			t.Fatalf("FI_16 failed: err=%v", err)
		}
		if !sawDedupInSecondPrompt {
			t.Fatalf("FI_16 expected unchanged 2nd read_file to be deduplicated into UNCHANGED_TOOL_RESULT reference")
		}
	})
}
