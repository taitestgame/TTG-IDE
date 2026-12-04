package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"ttgide/internal/agent"
	"ttgide/internal/capabilities"
	agenttools "ttgide/internal/capabilities/tools/agent"
)

// =============================================================================
// TASK 1 REGRESSION: Checkpoint Postimage Ownership & Delegated SHA-256 Integrity
// =============================================================================
func TestReliability_Task1_CheckpointPostimageAndDelegatedWorkspaceOwnership(t *testing.T) {
	t.Run("ExactNewTSQueryParserReproduction_EditBounceThenIdeControlSucceeds", func(t *testing.T) {
		if runtime.GOOS != "windows" {
			t.Skip("the delegated Node incident uses the Windows terminal sandbox")
		}
		ws := t.TempDir()
		_ = os.WriteFile(filepath.Join(ws, "qparse.mjs"), []byte("export function parseQuery(qs) { return {}; }\n"), 0644)
		_ = os.WriteFile(filepath.Join(ws, "qparse.test.mjs"), []byte("import test from 'node:test';\nimport assert from 'node:assert/strict';\nimport { parseQuery } from './qparse.mjs';\ntest('decodes query', () => { assert.deepEqual(parseQuery('?a=1&b=hello+world'), { a: '1', b: 'hello world' }); });\n"), 0644)

		var asstTurn, codeTurn int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			if strings.Contains(string(raw), "TTG Assistant") {
				switch atomic.AddInt32(&asstTurn, 1) {
				case 1:
					writeSSENativeToolCallWithContract(w, `{"expectation":"state_change","capabilities":["project_read","scratch_write","agent_delegation","command_exec"]}`, "a_td", "tool_describe", map[string]any{
						"names": []string{"edit_file"},
					})
				case 2:
					// Reproduce exact turn 7 of NEW_TS_QUERY_PARSER: Assistant tries edit_file("qparse.mjs")
					// which creates a scratch checkpoint snapshotting scratch/qparse.mjs = nil (MISSING)
					// before failing cleanly with [ASSISTANT_SANDBOX_READ_ONLY_PROJECT].
					writeSSENativeToolCall(w, "a_edit", "edit_file", map[string]any{
						"path":        "qparse.mjs",
						"target":      "return {};",
						"replacement": "return { fixed: true };",
					})
				case 3:
					// Reproduce exact turn 8: Assistant delegates via ide_control(action="run_task", wait=true).
					// Previously, tools.go:321 passed delegated project-root qparse.mjs into Assistant's
					// scratch checkpoint.Manager.RecordCommittedFiles, crashing with
					// "checkpoint postimage changed before persistence"!
					writeSSENativeToolCall(w, "a_ide", "ide_control", map[string]any{
						"action": "run_task",
						"goal":   "Fix parseQuery in qparse.mjs so node --test passes",
						"wait":   true,
					})
				case 4:
					writeSSENativeToolCall(w, "a_test", "run_command", map[string]any{"command": "node --test"})
				default:
					writeSSEChunks(w, []string{"TASK1_DELEGATED_POSTIMAGE_VERIFIED_E2E"})
				}
				return
			}
			switch atomic.AddInt32(&codeTurn, 1) {
			case 1:
				writeSSENativeToolCall(w, "c_read", "read_file", map[string]any{"path": "qparse.mjs"})
			case 2:
				fixed := "export function parseQuery(qs) {\n  const out = {};\n  if (!qs) return out;\n  const clean = qs.startsWith('?') ? qs.slice(1) : qs;\n  if (!clean) return out;\n  for (const part of clean.split('&')) {\n    if (!part) continue;\n    const [k, v = ''] = part.split('=');\n    out[decodeURIComponent(k.replace(/\\+/g, ' '))] = decodeURIComponent(v.replace(/\\+/g, ' '));\n  }\n  return out;\n}\n"
				writeSSENativeToolCall(w, "c_write", "write_file", map[string]any{"path": "qparse.mjs", "content": fixed})
			case 3:
				writeSSENativeToolCall(w, "c_test", "run_command", map[string]any{"command": "node --test"})
			default:
				writeSSEChunks(w, []string{"Fixed parseQuery in qparse.mjs and verified node --test passes."})
			}
		}))
		defer srv.Close()

		app := bootScriptedHardeningApp(t, ws, srv.URL+"/v1", "native", "full")
		defer app.shutdown(context.Background())

		ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
		defer cancel()
		ctx = agent.WithHostTaskGrant(ctx, agent.NewHostTaskGrant("rel_task1_delegated_fix", []agent.ActionCapability{agent.CapProjectRead, agent.CapScratchWrite, agent.CapAgentDelegation, agent.CapProjectWrite, agent.CapCommandExec}, nil))
		plan, err := app.assistant().execute(ctx, "asst_task1_repro", "Fix parseQuery in qparse.mjs and verify with node --test.", nil)
		if err != nil || plan == nil {
			t.Fatalf("expected clean E2E pass after edit bounce + ide_control, got err=%v plan=%#v", err, plan)
		}
		if !strings.Contains(plan.Answer, "TASK1_DELEGATED_POSTIMAGE_VERIFIED_E2E") {
			t.Fatalf("expected verified final answer, got: %s", plan.Answer)
		}
		foundIDE, verifiedParentTest := false, false
		for _, tc := range plan.ToolCalls {
			if tc.Name == "ide_control" {
				foundIDE = true
				if tc.IsError {
					t.Fatalf("ide_control MUST NOT error with checkpoint postimage mismatch: %s", tc.Result)
				}
				if strings.Contains(tc.Result, "checkpoint postimage changed") {
					t.Fatalf("regression: checkpoint postimage error resurfaced: %s", tc.Result)
				}
				var delegation struct {
					Verified bool `json:"worker_completion_verified"`
				}
				if err := json.Unmarshal([]byte(tc.Result), &delegation); err != nil || !delegation.Verified {
					t.Fatalf("Coding Agent did not complete its sandboxed test: %s", tc.Result)
				}
			}
			if tc.Name == "run_command" && tc.Receipt != nil {
				verifiedParentTest = tc.Receipt.Verified && tc.Receipt.Success &&
					tc.Receipt.Metadata["boundary_kind"] == capabilities.NodeTestBoundary &&
					tc.Receipt.Metadata["external_side_effects"] == "blocked_by_host_boundary"
			}
		}
		if !foundIDE {
			t.Fatalf("expected ide_control call in tool trace")
		}
		if !verifiedParentTest {
			t.Fatalf("Assistant did not independently verify node --test in the sandbox")
		}
		if ok, _, out := runOracleCmd(ws, "node", "--test"); !ok {
			t.Fatalf("oracle failed: %s", out)
		}
	})

	t.Run("RealConcurrentTamperStillRejectedBySHA256Verification", func(t *testing.T) {
		ws := t.TempDir()
		target := filepath.Join(ws, "qparse.mjs")
		good := []byte("export function parseQuery() { return { ok: true }; }\n")
		_ = os.WriteFile(target, good, 0644)
		sum := sha256.Sum256(good)
		wantedHash := hex.EncodeToString(sum[:])

		// Simulate concurrent external tamper AFTER child finished
		_ = os.WriteFile(target, []byte("export function parseQuery() { return { tampered: true }; }\n"), 0644)

		encodedFiles, _ := json.Marshal(map[string]string{"qparse.mjs": wantedHash})
		receipts := []agent.ExecutionReceipt{{
			CanonicalID: "ide_control",
			Success:     true,
			Verified:    true,
			Metadata: map[string]string{
				"delegated_artifacts":  string(encodedFiles),
				"delegated_task_id":    "sess_child_1",
				"delegated_attempt_id": "sess_child_1",
			},
		}}
		scope := agent.ActionScope{
			WorkspaceRoot: filepath.Join(ws, ".ttgide", "assistant", "workspace"),
			Source:        "test",
		}
		ok, reason := agent.VerifyCompletionAgainstContract(agent.CompletionContract{}, scope, receipts, "Done.")
		if ok || !strings.Contains(reason, "REJECTED_DELEGATED_ARTIFACT_CHANGED") {
			t.Fatalf("expected concurrent tamper to be REJECTED_DELEGATED_ARTIFACT_CHANGED, got ok=%v reason=%s", ok, reason)
		}
	})
}

// =============================================================================
// TASK 2 REGRESSION: spawn_subagent Validation, Reconciler, No Duplicate, ERTB & Native
// =============================================================================
func TestReliability_Task2_SpawnSubagentValidationReconcileBothTransports(t *testing.T) {
	runCase := func(t *testing.T, transport string) {
		ws := t.TempDir()
		var parentTurn int32
		var childAlphaCalls, childBetaCalls int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			body := string(raw)
			worker := strings.Contains(body, "You are a specialized subagent of TTG IDE")
			if worker && strings.Contains(body, "Analyze module alpha thoroughly") {
				atomic.AddInt32(&childAlphaCalls, 1)
				writeSSEChunks(w, []string{"ALPHA_FINDING: rate_limit=100rps"})
				return
			}
			if worker && strings.Contains(body, "Analyze module beta thoroughly") {
				atomic.AddInt32(&childBetaCalls, 1)
				writeSSEChunks(w, []string{"BETA_FINDING: cache_ttl=30s"})
				return
			}
			if !strings.Contains(body, "TTG Assistant") {
				writeSSEChunks(w, []string{"Subagent observations recorded."})
				return
			}
			switch atomic.AddInt32(&parentTurn, 1) {
			case 1:
				if transport == "text" {
					writeSSEChunks(w, []string{"<turn_contract>{\"expectation\":\"inspection_report\",\"capabilities\":[\"project_read\",\"agent_delegation\"]}</turn_contract>\n!call tool_describe {\"names\":[\"spawn_subagent\"]}"})
				} else {
					writeSSENativeToolCallWithContract(w, `{"expectation":"inspection_report","capabilities":["project_read","agent_delegation"]}`, "sp_td", "tool_describe", map[string]any{
						"names": []string{"spawn_subagent"},
					})
				}
			case 2:
				// Intentionally emit malformed tasks=["a","b"] -> must return OutcomeNoEffect (NOT UNKNOWN_OUTCOME!)
				if transport == "text" {
					writeSSEChunks(w, []string{`!call spawn_subagent tasks=["Analyze module alpha","Analyze module beta"]`})
				} else {
					writeSSENativeToolCall(w, "sp_bad", "spawn_subagent", map[string]any{
						"tasks": []any{"Analyze module alpha", "Analyze module beta"},
					})
				}
			case 3:
				// Verify the tool error fed back to parent did NOT contain UNKNOWN_OUTCOME
				if strings.Contains(body, "UNKNOWN_OUTCOME: mutating tool") {
					writeSSEChunks(w, []string{"FAILED_SAW_UNKNOWN_OUTCOME"})
					return
				}
				// Now emit valid tasks array of objects!
				if transport == "text" {
					writeSSEChunks(w, []string{`!call spawn_subagent tasks=[{"task":"Analyze module alpha thoroughly"},{"task":"Analyze module beta thoroughly"}]`})
				} else {
					writeSSENativeToolCall(w, "sp_ok", "spawn_subagent", map[string]any{
						"tasks": []any{
							map[string]any{"task": "Analyze module alpha thoroughly"},
							map[string]any{"task": "Analyze module beta thoroughly"},
						},
					})
				}
			default:
				if strings.Contains(body, "ALPHA_FINDING") && strings.Contains(body, "BETA_FINDING") {
					writeSSEChunks(w, []string{"SYNTHESIZED_BOTH_CHILDREN: ALPHA_FINDING + BETA_FINDING"})
				} else {
					writeSSEChunks(w, []string{"MISSING_CHILD_RESULTS"})
				}
			}
		}))
		defer srv.Close()

		app := bootScriptedHardeningApp(t, ws, srv.URL+"/v1", transport, "full")
		defer app.shutdown(context.Background())

		ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
		defer cancel()
		plan, err := app.assistant().execute(ctx, "asst_task2_"+transport, "Use spawn_subagent to analyze alpha and beta in parallel and synthesize both results.", nil)
		if transport == "text" {
			if err == nil || !strings.Contains(err.Error(), "NATIVE_TOOL_CALL_REQUIRED") || atomic.LoadInt32(&childAlphaCalls) != 0 || atomic.LoadInt32(&childBetaCalls) != 0 {
				t.Fatalf("disabled text transport reached a subagent or succeeded, err=%v", err)
			}
			return
		}
		if err != nil || plan == nil {
			t.Fatalf("[%s] expected clean recovery and synthesis, got err=%v plan=%#v", transport, err, plan)
		}
		if !strings.Contains(plan.Answer, "SYNTHESIZED_BOTH_CHILDREN") {
			t.Fatalf("[%s] expected synthesized answer, got: %s", transport, plan.Answer)
		}
		if atomic.LoadInt32(&childAlphaCalls) != 1 || atomic.LoadInt32(&childBetaCalls) != 1 {
			t.Fatalf("[%s] expected exactly 1 execution per child (no duplicates!), got alpha=%d beta=%d",
				transport, atomic.LoadInt32(&childAlphaCalls), atomic.LoadInt32(&childBetaCalls))
		}
		sawMalformedNoEffect := false
		sawSuccessBatch := false
		for _, tc := range plan.ToolCalls {
			if tc.Name == "spawn_subagent" {
				if tc.IsError {
					if strings.Contains(tc.Result, "UNKNOWN_OUTCOME") {
						t.Fatalf("[%s] malformed spawn_subagent MUST NOT produce UNKNOWN_OUTCOME: %s", transport, tc.Result)
					}
					if tc.ID == "sp_bad" && strings.Contains(tc.Result, "tasks") && strings.Contains(tc.Result, "object") {
						sawMalformedNoEffect = true
					}
				} else if strings.Contains(tc.Result, `"all_succeeded":true`) {
					sawSuccessBatch = true
				}
			}
		}
		if !sawMalformedNoEffect || !sawSuccessBatch {
			t.Fatalf("[%s] expected malformed call refused (%v) followed by a successful batch (%v), calls=%+v", transport, sawMalformedNoEffect, sawSuccessBatch, plan.ToolCalls)
		}
	}

	t.Run("ERTB_TextTransportIsBlocked", func(t *testing.T) { runCase(t, "text") })
	t.Run("NativeJSONTransport", func(t *testing.T) { runCase(t, "native") })

	t.Run("PostDispatchFailurePreservesUnknownOutcomeAndBlocksDuplicates", func(t *testing.T) {
		mgr := capabilities.NewManager()
		var runs int32
		host := &stubSubagentHost{
			runFn: func(ctx context.Context, parent, task, inst string) (string, error) {
				atomic.AddInt32(&runs, 1)
				return "", fmt.Errorf("simulated mid-flight child crash")
			},
		}
		agenttools.RegisterSpawnSubagentTool(mgr, host)

		// 1. Pre-dispatch validation error -> Reconciler returns committed=false, err=nil (OutcomeNoEffect)
		metaPre := capabilities.ExecutionProfile(context.Background(), "sess1", "agent")
		metaPre.RequestID, metaPre.OperationID, metaPre.AttemptID = "req1", "op_pre_bad", "att1"
		ctxPre := capabilities.WithOperationExecutionMeta(context.Background(), metaPre)
		_, errPre := mgr.Execute(ctxPre, "spawn_subagent", map[string]any{"tasks": []any{"bad_string"}})
		if errPre == nil {
			t.Fatalf("expected validation error")
		}
		committed, _, supported, recErr := mgr.ReconcileOperation(ctxPre, "spawn_subagent", "op_pre_bad", nil)
		if !supported || committed || recErr != nil {
			t.Fatalf("expected pre-dispatch rejection to reconcile as OutcomeNoEffect (supported=true, committed=false, err=nil), got supported=%v committed=%v err=%v", supported, committed, recErr)
		}
		if atomic.LoadInt32(&runs) != 0 {
			t.Fatalf("expected 0 dispatches on invalid args, got %d", runs)
		}

		// 2. Post-dispatch mid-flight crash -> Reconciler returns err != nil (preserves UNKNOWN_OUTCOME!)
		metaPost := capabilities.ExecutionProfile(context.Background(), "sess1", "agent")
		metaPost.RequestID, metaPost.OperationID, metaPost.AttemptID = "req1", "op_post_crash", "att1"
		ctxPost := capabilities.WithOperationExecutionMeta(context.Background(), metaPost)
		_, errPost := mgr.Execute(ctxPost, "spawn_subagent", map[string]any{"task": "Run a real task that crashes mid-flight"})
		if errPost == nil {
			t.Fatalf("expected mid-flight error")
		}
		committed2, _, supported2, recErr2 := mgr.ReconcileOperation(ctxPost, "spawn_subagent", "op_post_crash", nil)
		if !supported2 || committed2 || recErr2 == nil {
			t.Fatalf("expected post-dispatch crash to preserve UNKNOWN_OUTCOME (recErr != nil), got supported=%v committed=%v err=%v", supported2, committed2, recErr2)
		}
		// Duplicate execution with same opID must be blocked without spawning a second child
		_, errDup := mgr.Execute(ctxPost, "spawn_subagent", map[string]any{"task": "Run a real task that crashes mid-flight"})
		if errDup == nil || atomic.LoadInt32(&runs) != 1 {
			t.Fatalf("expected duplicate spawn blocked (runs=1), got runs=%d err=%v", runs, errDup)
		}
	})
}

type stubSubagentHost struct {
	agenttools.AgentHost
	runFn func(ctx context.Context, parent, task, inst string) (string, error)
}

func (s *stubSubagentHost) RunSubAgent(ctx context.Context, parentSessionID, task, instructions string) (string, error) {
	return s.runFn(ctx, parentSessionID, task, instructions)
}

// =============================================================================
// TASK 3 REGRESSION: Stream Completion Integrity (No Bare-Usage Pass) & Suspend/Resume
// =============================================================================
func TestReliability_Task3_StreamCompletionAndSuspendResume(t *testing.T) {
	t.Run("BareUsageMetadataWithoutDoneOrFinishReasonIsRejected", func(t *testing.T) {
		ws := t.TempDir()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			// Emit partial text + usage chunk, then close EOF WITHOUT [DONE] and WITHOUT finish_reason!
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Partial answer cut off\"}}]}\n\n")
			fmt.Fprint(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":5,\"total_tokens\":15}}\n\n")
		}))
		defer srv.Close()

		app := bootScriptedHardeningApp(t, ws, srv.URL+"/v1", "text", "full")
		defer app.shutdown(context.Background())

		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		plan, err := app.assistant().execute(ctx, "asst_bare_usage", "Say hello.", nil)
		if err == nil && plan != nil && plan.TaskCompleted && strings.Contains(plan.Answer, "Partial answer cut off") {
			t.Fatalf("REGRESSION: bare usage metadata without [DONE]/finish_reason MUST NOT be accepted as complete! plan=%+v", plan)
		}
	})

	t.Run("EmptySSEEOFBeforeOutputRetriesCleanlyWithAtomicNonStreamJSON", func(t *testing.T) {
		ws := t.TempDir()
		var attempts int32
		var sawStreamFalse int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			if atomic.AddInt32(&attempts, 1) == 1 {
				// Attempt 0: provider drops SSE cleanly with 0 chunks and no [DONE]/finish_reason
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(http.StatusOK)
				return
			}
			// Attempt 1: verify client switched to stream=false atomic JSON request
			if strings.Contains(string(raw), `"stream":false`) {
				atomic.StoreInt32(&sawStreamFalse, 1)
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{
					"finish_reason": "stop",
					"message":       map[string]any{"role": "assistant", "content": "ATOMIC_JSON_RECOVERY_OK"},
				}},
				"usage": map[string]any{"prompt_tokens": 12, "completion_tokens": 6, "total_tokens": 18},
			})
		}))
		defer srv.Close()

		app := bootScriptedHardeningApp(t, ws, srv.URL+"/v1", "text", "full")
		defer app.shutdown(context.Background())

		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		plan, err := app.assistant().execute(ctx, "asst_empty_sse", "Say hello.", nil)
		if err != nil || plan == nil {
			t.Fatalf("expected atomic non-stream recovery on empty SSE EOF, got err=%v plan=%#v", err, plan)
		}
		if atomic.LoadInt32(&sawStreamFalse) != 1 || !strings.Contains(plan.Answer, "ATOMIC_JSON_RECOVERY_OK") {
			t.Fatalf("expected stream=false fallback and ATOMIC_JSON_RECOVERY_OK, got sawStreamFalse=%d text=%q", sawStreamFalse, plan.Answer)
		}
	})

	t.Run("WHATWG_SSE_NoSpaceAfterDataColonAccepted", func(t *testing.T) {
		ws := t.TempDir()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data:{\"choices\":[{\"delta\":{\"content\":\"NO_SPACE_OK\"}}]}\n\n")
			fmt.Fprint(w, "data:[DONE]\n\n")
		}))
		defer srv.Close()

		app := bootScriptedHardeningApp(t, ws, srv.URL+"/v1", "text", "full")
		defer app.shutdown(context.Background())

		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		plan, err := app.assistant().execute(ctx, "asst_nospace", "Say hello.", nil)
		if err != nil || plan == nil || !strings.Contains(plan.Answer, "NO_SPACE_OK") {
			t.Fatalf("expected WHATWG data:[DONE] without space to parse cleanly, got err=%v plan=%+v", err, plan)
		}
	})
}

// =============================================================================
// TASK 4 REGRESSION: Compact Status (No Offline Bridge Trap) & Error Classification
// =============================================================================
func TestReliability_Task4_AutonomousRepairAndCompactStatus(t *testing.T) {
	t.Run("EvaluateChildCompletionClassifiesErrorsAccurately", func(t *testing.T) {
		st1, ev1 := evaluateChildCompletion("Fix ttlcache.go", nil, fmt.Errorf("Lỗi gọi Model AI: không thể kết nối OpenCode Bridge tại http://localhost:5050"), "")
		if st1 != "FAILED" || ev1.ErrorClass != "provider_connection" || !ev1.RepairSuggested || !strings.Contains(ev1.RepairGuidance, "OMITTING") {
			t.Fatalf("expected provider_connection classification with omit-model repair guidance, got state=%s ev=%+v", st1, ev1)
		}
		st2, ev2 := evaluateChildCompletion("Fix ttlcache.go", nil, fmt.Errorf("HTTP 429 RESOURCE_EXHAUSTED daily quota"), "")
		if st2 != "FAILED" || ev2.ErrorClass != "provider_quota" || ev2.RepairSuggested {
			t.Fatalf("expected provider_quota with RepairSuggested=false, got state=%s ev=%+v", st2, ev2)
		}
		exitCode := 1
		st3, ev3 := evaluateChildCompletion("Fix ttlcache.go", &agent.Plan{
			CompletionContract: &agent.CompletionContract{GateCommand: "go test ./..."},
			ToolCalls: []agent.ToolCall{{Name: "run_command", Arguments: map[string]any{"command": "go test ./..."}, IsError: true, Result: "FAIL: TestTTL", Receipt: &agent.ExecutionReceipt{
				CanonicalID: "run_command", Evidence: []capabilities.EvidenceRecord{{Kind: capabilities.EvidenceProcess, VerifierID: "terminal/managed-process", ExitCode: &exitCode}},
			}}},
		}, nil, "tried")
		if st3 != "FAILED" || ev3.ErrorClass != "test_failure" || !ev3.RepairSuggested {
			t.Fatalf("expected test_failure classification, got state=%s ev=%+v", st3, ev3)
		}
	})

	t.Run("IDEControlStatusExcludesOfflineBridgeDefaultsAndProvidesGuidance", func(t *testing.T) {
		ws := t.TempDir()
		var turn int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch atomic.AddInt32(&turn, 1) {
			case 1:
				writeSSENativeToolCall(w, "s1", "ide_control", map[string]any{"action": "status"})
			default:
				writeSSEChunks(w, []string{"STATUS_CHECKED_OK"})
			}
		}))
		defer srv.Close()

		app := bootScriptedHardeningApp(t, ws, srv.URL+"/v1", "native", "full")
		defer app.shutdown(context.Background())

		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		plan, err := app.assistant().execute(ctx, "asst_task4_status", "Check IDE status.", nil)
		if err != nil || plan == nil {
			t.Fatalf("status check failed: err=%v", err)
		}
		for _, tc := range plan.ToolCalls {
			if tc.Name == "ide_control" {
				if strings.Contains(tc.Result, "nemotron-3.5-lightning-free") {
					t.Fatalf("status MUST NOT advertise offline OpenCode Bridge models when not active: %s", tc.Result)
				}
				if !strings.Contains(tc.Result, "model_guidance") {
					t.Fatalf("status must include model_guidance, got: %s", tc.Result)
				}
			}
		}
	})
}

// =============================================================================
// TASK 6 REGRESSION: Outgoing HTTP Payload Deduplication & Pruned Recall via session_search
// =============================================================================
func TestReliability_Task6_OutgoingHTTPPayloadDedupAndPrunedRecall(t *testing.T) {
	t.Run("DeduplicationVerifiedOnActualOutgoingHTTPRequestBody", func(t *testing.T) {
		ws := t.TempDir()
		// Create a 1KB project file with a distinctive repeated body
		bigBody := strings.Repeat("UNIQUE_PROJECT_LINE_ALPHA_9876543210\n", 30)
		_ = os.WriteFile(filepath.Join(ws, "big.txt"), []byte(bigBody), 0644)

		var mu sync.Mutex
		var capturedBodies []string
		var turn int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			mu.Lock()
			capturedBodies = append(capturedBodies, string(raw))
			mu.Unlock()
			switch atomic.AddInt32(&turn, 1) {
			case 1:
				writeSSENativeToolCallWithContract(w, `{"expectation":"deliverable_artifact","capabilities":["project_read","scratch_write"]}`, "td_e1", "tool_describe", map[string]any{"names": []string{"edit_file"}})
			case 2:
				writeSSENativeToolCall(w, "r1", "read_file", map[string]any{"path": "big.txt"})
			case 3:
				// Failed edit_file on project file MUST NOT clear read dedup cache!
				writeSSENativeToolCall(w, "e1", "edit_file", map[string]any{"path": "big.txt", "target": "A", "replacement": "B"})
			case 4:
				// Re-reading big.txt unchanged MUST be deduplicated in outgoing HTTP request on turn 5!
				writeSSENativeToolCall(w, "r2", "read_file", map[string]any{"path": "big.txt"})
			default:
				writeSSEChunks(w, []string{"DEDUP_HTTP_VERIFIED"})
			}
		}))
		defer srv.Close()

		app := bootScriptedHardeningApp(t, ws, srv.URL+"/v1", "native", "full")
		defer app.shutdown(context.Background())

		ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		defer cancel()
		plan, _ := app.assistant().execute(ctx, "asst_task6_http_dedup", "Read big.txt and check dedup.", nil)
		if plan == nil {
			t.Fatalf("expected non-nil plan")
		}
		mu.Lock()
		defer mu.Unlock()
		if len(capturedBodies) < 5 {
			t.Fatalf("expected at least 5 outgoing HTTP requests, got %d", len(capturedBodies))
		}
		turn4Req := capturedBodies[4]
		if !strings.Contains(turn4Req, "[UNCHANGED_TOOL_RESULT") {
			t.Fatalf("outgoing HTTP request on turn 4 MUST contain [UNCHANGED_TOOL_RESULT] compact pointer!")
		}
		// Count occurrences of bigBody marker: should be ~30 (from first read), NOT ~60 (duplicated)!
		count := strings.Count(turn4Req, "UNIQUE_PROJECT_LINE_ALPHA_9876543210")
		if count > 35 {
			t.Fatalf("outgoing HTTP request duplicated unchanged file content! marker count=%d (expected <=35)", count)
		}
	})

	t.Run("LongSessionPrunedFactRetrievedViaSessionSearch", func(t *testing.T) {
		ws := t.TempDir()
		var turn int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			body := string(raw)
			switch atomic.AddInt32(&turn, 1) {
			case 1:
				// Confirm pruned canary is NOT in the prompt window before searching
				if strings.Contains(body, "CANARY_SECRET_778899") {
					writeSSEChunks(w, []string{"FAILED_CANARY_WAS_NOT_PRUNED"})
					return
				}
				writeSSENativeToolCallWithContract(w, `{"expectation":"inspection_report","capabilities":["project_read"]}`, "td_ss1", "tool_describe", map[string]any{"names": []string{"session_search"}})
			case 2:
				writeSSENativeToolCall(w, "ss1", "session_search", map[string]any{"query": "CANARY_SECRET"})
			default:
				if strings.Contains(body, "CANARY_SECRET_778899") {
					writeSSEChunks(w, []string{"PRUNED_FACT_RECALLED: CANARY_SECRET_778899"})
				} else {
					writeSSEChunks(w, []string{"PRUNED_FACT_NOT_FOUND"})
				}
			}
		}))
		defer srv.Close()

		app := bootScriptedHardeningApp(t, ws, srv.URL+"/v1", "native", "full")
		defer app.shutdown(context.Background())

		// Persist an earlier session containing CANARY_SECRET_778899 into Assistant's SQLite DB
		// (NOT in the new session's working history!).
		if db, release, err := app.database(); err == nil {
			_ = db.SaveSession("old_pruned_session", "Prior architecture decision", ws)
			_ = db.SaveMessage("m1", "old_pruned_session", "user", "Remember our deployment canary code is CANARY_SECRET_778899.", "")
			_ = db.SaveMessage("m2", "old_pruned_session", "assistant", "Recorded deployment canary CANARY_SECRET_778899.", "")
			release()
		}

		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		plan, err := app.assistant().execute(ctx, "asst_fresh_session_recall", "Search previous sessions for the deployment canary code.", nil)
		if err != nil || plan == nil || !strings.Contains(plan.Answer, "PRUNED_FACT_RECALLED: CANARY_SECRET_778899") {
			t.Fatalf("expected pruned fact retrieved via session_search, got err=%v plan=%#v", err, plan)
		}
	})
}
