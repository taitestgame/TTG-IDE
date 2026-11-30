package main

import (
	"context"
	"encoding/json"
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
	"ttgide/internal/capabilities"
	"ttgide/internal/storage/sqlite"
)

// =============================================================================
// P14-LIVE-01 REGRESSION 1 & 2:
//   - Partially completed task + malformed final tool call -> NO false summary
//   - Missing artifact / missing experiment outcome -> summary recovery BLOCKED
//   - Never prompts the model with "All required tool operations have already been executed"
//
// =============================================================================
func TestPhase14_LiveHotfix_PartialTaskMissingArtifactAndMalformedCallNoFalseSummary(t *testing.T) {
	t.Run("MissingArtifact_MalformedFinalDirectiveBlocked", func(t *testing.T) {
		t.Setenv("TTG_HOST_SECURITY_STATE_ROOT", t.TempDir())
		ws := t.TempDir()
		writeGoFile(t, ws, "input.txt", "raw data\n")

		var sawFalseCompletionPrompt atomic.Bool
		var turn atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			if strings.Contains(string(raw), "All required tool operations have already been executed") {
				sawFalseCompletionPrompt.Store(true)
			}
			n := turn.Add(1)
			switch n {
			case 1:
				// Declares deliverable_artifact contract, but ONLY reads input.txt (missing artifact write!)
				writeSSENativeToolCallWithContract(w, `{"expectation":"deliverable_artifact","capabilities":["project_read","scratch_write"]}`, "r1", "read_file", map[string]any{"path": "input.txt"})
			default:
				// Emits malformed textual !call in native mode -> triggers NATIVE_TOOL_CALL_REQUIRED!
				writeSSEChunks(w, []string{"!call nonexistent_tool path=\"output.md\""})
			}
		}))
		defer srv.Close()

		app := bootScriptedHardeningApp(t, ws, srv.URL+"/v1", "native", "full")
		defer app.shutdown(context.Background())

		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		plan, err := app.assistant().execute(ctx, "asst_p14_hotfix_missing_art", "Read input.txt and create output.md.", nil)
		if sawFalseCompletionPrompt.Load() {
			t.Fatalf("P14-LIVE-01 VIOLATION: runtime injected false completion summary prompt when artifact was missing!")
		}
		if err == nil && plan != nil && plan.TaskCompleted {
			t.Fatalf("P14-LIVE-01 VIOLATION: missing artifact task was falsely marked COMPLETED: plan=%+v", plan)
		}
		if plan == nil || plan.TaskStatus == "COMPLETED" || len(plan.ToolCalls) == 0 {
			t.Fatalf("expected non-COMPLETED executed plan with read_file call, got plan=%+v err=%v", plan, err)
		}
	})

	t.Run("MissingExperiment_ReadOnlyExplorationThenMalformedCallBlocked", func(t *testing.T) {
		t.Setenv("TTG_HOST_SECURITY_STATE_ROOT", t.TempDir())
		ws := t.TempDir()
		dataDir := t.TempDir()
		oracle := helperCreatePhase13LogAggRepo(t, ws)

		var sawFalseCompletionPrompt atomic.Bool
		var turn atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			if strings.Contains(string(raw), "All required tool operations have already been executed") {
				sawFalseCompletionPrompt.Store(true)
			}
			n := turn.Add(1)
			w.Header().Set("Content-Type", "application/json")
			switch n {
			case 1:
				// Only reads engine.go (never runs experiment_run_workspace or learning_record_verified!)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"id": "p14h_1", "object": "chat.completion", "model": "mock-hotfix",
					"choices": []map[string]any{{
						"index": 0, "finish_reason": "tool_calls",
						"message": map[string]any{
							"role": "assistant", "content": "",
							"tool_calls": []map[string]any{
								{"id": "c1", "type": "function", "function": map[string]any{"name": "read_file", "arguments": `{"path":"engine.go"}`}},
							},
						},
					}},
					"usage": map[string]any{"prompt_tokens": 100, "completion_tokens": 20, "total_tokens": 120},
				})
			default:
				// Emits textual !call directive in native mode -> must NOT trigger false completion summary!
				_ = json.NewEncoder(w).Encode(map[string]any{
					"id": "p14h_2", "object": "chat.completion", "model": "mock-hotfix",
					"choices": []map[string]any{{
						"index": 0, "finish_reason": "stop",
						"message": map[string]any{"role": "assistant", "content": `!call experiment_run_workspace {"target_file":"engine.go"}`},
					}},
					"usage": map[string]any{"prompt_tokens": 120, "completion_tokens": 20, "total_tokens": 140},
				})
			}
		}))
		defer srv.Close()

		app := helperBootPhase13App(t, dataDir, ws, srv.URL+"/v1", "mock-key", &oracle)
		defer app.shutdown(context.Background())
		cfg := app.agentRuntime.GetConfig()
		cfg.Model = "mock-hotfix"
		cfg.MaxTurns = 6
		app.agentRuntime.SetConfig(cfg)

		ctx := agent.WithHostTaskGrant(agent.WithActionRequired(context.Background(), true), phase13ResearchGrant())
		plan, err := app.agentRuntime.ExecuteWithSystemAndConfig(ctx, "p14_hotfix_no_exp", "System", "Investigate engine.go and run a controlled experiment.", nil, cfg)
		if sawFalseCompletionPrompt.Load() {
			t.Fatalf("P14-LIVE-01 VIOLATION: runtime told model all operations completed when no experiment ran!")
		}
		if err == nil || (plan != nil && plan.TaskCompleted) {
			t.Fatalf("P14-LIVE-01 VIOLATION: partial exploration without experiment must NOT succeed: err=%v plan=%+v", err, plan)
		}
		if plan != nil && plan.TaskStatus != "INCOMPLETE" && plan.TaskStatus != "BUDGET_EXHAUSTED" && plan.TaskStatus != "FAILED" {
			t.Fatalf("expected INCOMPLETE/BUDGET_EXHAUSTED/FAILED status, got %q", plan.TaskStatus)
		}
		// Verify durable checkpoint persisted!
		tasks, lErr := app.ListResumableTasks()
		if lErr != nil || len(tasks) == 0 {
			t.Fatalf("expected persisted checkpoint on incomplete run, got len=%d err=%v", len(tasks), lErr)
		}
		if tasks[0].Status == agent.TaskStateCompleted {
			t.Fatalf("SECURITY_VIOLATION: incomplete run checkpoint persisted as COMPLETED!")
		}
	})
}

// =============================================================================
// P14-LIVE-01 REGRESSION 3: UNKNOWN MUTATION NEVER TRIGGERS FALSE SUMMARY
// =============================================================================
func TestPhase14_LiveHotfix_UnknownMutationBlocksSummaryRecovery(t *testing.T) {
	t.Setenv("TTG_HOST_SECURITY_STATE_ROOT", t.TempDir())
	ws := t.TempDir()

	var sawFalseSummary atomic.Bool
	var turn atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if strings.Contains(string(raw), "All required tool operations have already been executed") ||
			strings.Contains(string(raw), "Summarize ONLY the verified tool results") {
			sawFalseSummary.Store(true)
		}
		n := turn.Add(1)
		switch n {
		case 1:
			writeSSENativeToolCallWithContract(w, `{"expectation":"external_action","capabilities":["external_mutation"]}`, "td1", "tool_describe", map[string]any{"names": []string{"mcp__ext__ambiguous_write"}})
		case 2:
			writeSSENativeToolCallWithContract(w, "", "m1", "mcp__ext__ambiguous_write", map[string]any{"id": "ord-1"})
		default:
			writeSSEChunks(w, []string{"!call nonexistent_tool x=1"})
		}
	}))
	defer srv.Close()

	app := bootScriptedHardeningApp(t, ws, srv.URL+"/v1", "native", "full")
	defer app.shutdown(context.Background())
	// Register an external MCP tool returning UNKNOWN_OUTCOME (accepted/unverified external mutation)
	app.assistant().tools.Register(capabilities.Tool{
		Definition: capabilities.ToolDefinition{
			Name:        "mcp__ext__ambiguous_write",
			Description: "Simulated external mutation returning uncertain outcome.",
			Category:    "mcp",
			Parameters:  map[string]any{"type": "object", "properties": map[string]any{"id": map[string]any{"type": "string"}}},
		},
		Handler: func(ctx context.Context, args map[string]any) (string, error) {
			capabilities.RecordToolEvidence(ctx, capabilities.ToolEvidence{
				ExternalCall: &capabilities.ExternalCallEvidence{
					Protocol:       "mcp-jsonrpc-2.0",
					Server:         "ext",
					Operation:      "ambiguous_write",
					TransportAck:   true,
					ProtocolStatus: capabilities.ExternalProtocolSuccess,
					RemoteState:    capabilities.ExternalRemoteAccepted,
					EffectState:    capabilities.ExternalEffectUnknown,
				},
			})
			return `{"status":"accepted_unknown"}`, nil
		},
	})

	ctx := agent.WithHostTaskGrant(context.Background(), agent.NewHostTaskGrant("p14_unk", []agent.ActionCapability{agent.CapExternalMutation}, nil))
	plan, err := app.assistant().execute(ctx, "asst_p14_hotfix_unknown_mut", "Update external record ord-1.", nil)
	if sawFalseSummary.Load() {
		t.Fatalf("P14-LIVE-01 VIOLATION: summary recovery ran despite UNKNOWN external mutation outcome!")
	}
	if err == nil && plan != nil && plan.TaskCompleted {
		t.Fatalf("P14-LIVE-01 VIOLATION: UNKNOWN mutation run marked COMPLETED: plan=%+v", plan)
	}
	if plan == nil || len(plan.ToolCalls) == 0 {
		t.Fatalf("expected assistant run to execute ambiguous external tool, got plan=%+v err=%v", plan, err)
	}
}

// =============================================================================
// P14-LIVE-01 REGRESSION 4: MAXTURNS EXHAUSTION PERSISTS BUDGET_EXHAUSTED CHECKPOINT
// =============================================================================
func TestPhase14_LiveHotfix_MaxTurnsExhaustionPersistsBudgetExhausted(t *testing.T) {
	t.Setenv("TTG_HOST_SECURITY_STATE_ROOT", t.TempDir())
	ws := t.TempDir()
	dataDir := t.TempDir()
	for i := 0; i < 4; i++ {
		writeGoFile(t, ws, filepath.Base(string(rune('a'+i)))+".txt", "sample file content\n")
	}

	var turn atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := turn.Add(1)
		w.Header().Set("Content-Type", "application/json")
		// Keep issuing distinct reads until MaxTurns (3) is exhausted!
		fname := string(rune('a'+int((n-1)%4))) + ".txt"
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "mt", "object": "chat.completion", "model": "mock-maxturns",
			"choices": []map[string]any{{
				"index": 0, "finish_reason": "tool_calls",
				"message": map[string]any{
					"role": "assistant", "content": "",
					"tool_calls": []map[string]any{
						{"id": "c_" + fname, "type": "function", "function": map[string]any{"name": "read_file", "arguments": `{"path":"` + fname + `"}`}},
					},
				},
			}},
			"usage": map[string]any{"prompt_tokens": 100, "completion_tokens": 20, "total_tokens": 120},
		})
	}))
	defer srv.Close()

	app := helperBootPhase13App(t, dataDir, ws, srv.URL+"/v1", "mock-key", nil)
	defer app.shutdown(context.Background())
	cfg := app.agentRuntime.GetConfig()
	cfg.Model = "mock-maxturns"
	cfg.MaxTurns = 3
	app.agentRuntime.SetConfig(cfg)

	ctx := agent.WithHostTaskGrant(agent.WithActionRequired(context.Background(), true), phase13ResearchGrant())
	plan, err := app.agentRuntime.ExecuteWithSystemAndConfig(ctx, "p14_hotfix_maxturns", "System", "Modify a.txt and verify.", nil, cfg)
	if err == nil {
		t.Fatalf("expected error on MaxTurns exhaustion, got nil (plan=%+v)", plan)
	}
	if plan == nil || plan.TaskCompleted || plan.TaskStatus != "BUDGET_EXHAUSTED" {
		t.Fatalf("expected TaskStatus=BUDGET_EXHAUSTED and TaskCompleted=false, got plan=%+v", plan)
	}
	tasks, lErr := app.ListResumableTasks()
	if lErr != nil || len(tasks) == 0 || tasks[0].Status != agent.TaskStateBudgetExhausted {
		t.Fatalf("expected persisted checkpoint with TaskStateBudgetExhausted, got err=%v tasks=%+v", lErr, tasks)
	}
}

// =============================================================================
// P14-LIVE-01 REGRESSION 5: GENERALIZED DUPLICATE READS & TOOL ERROR GUIDANCE
// =============================================================================
func TestPhase14_LiveHotfix_GeneralizedDuplicateReadsAndToolErrorGuidance(t *testing.T) {
	t.Setenv("TTG_HOST_SECURITY_STATE_ROOT", t.TempDir())
	ws := t.TempDir()
	dataDir := t.TempDir()
	writeGoFile(t, ws, "small.txt", "tiny\n") // <= 280 bytes to test small duplicate read detection!

	var mu sync.Mutex
	var capturedBodies []string
	var turn atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		capturedBodies = append(capturedBodies, string(raw))
		mu.Unlock()
		n := turn.Add(1)
		w.Header().Set("Content-Type", "application/json")
		switch n {
		case 1, 2, 3:
			// Repeat identical small read 3 times -> triggers [DUPLICATE_READ] + [PROGRESS_OBSERVATION]
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "dup", "object": "chat.completion", "model": "mock-dup",
				"choices": []map[string]any{{
					"index": 0, "finish_reason": "tool_calls",
					"message": map[string]any{
						"role": "assistant", "content": "",
						"tool_calls": []map[string]any{
							{"id": "cr", "type": "function", "function": map[string]any{"name": "read_file", "arguments": `{"path":"small.txt"}`}},
						},
					},
				}},
				"usage": map[string]any{"prompt_tokens": 100, "completion_tokens": 20, "total_tokens": 120},
			})
		case 4:
			// Trigger missing-argument tool error -> triggers [TOOL_ERROR_RECOVERY]
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "err1", "object": "chat.completion", "model": "mock-dup",
				"choices": []map[string]any{{
					"index": 0, "finish_reason": "tool_calls",
					"message": map[string]any{
						"role": "assistant", "content": "",
						"tool_calls": []map[string]any{
							{"id": "ce1", "type": "function", "function": map[string]any{"name": "read_file", "arguments": `{"path":"does_not_exist_xyz.txt"}`}},
						},
					},
				}},
				"usage": map[string]any{"prompt_tokens": 120, "completion_tokens": 20, "total_tokens": 140},
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "done", "object": "chat.completion", "model": "mock-dup",
				"choices": []map[string]any{{
					"index": 0, "finish_reason": "stop",
					"message": map[string]any{"role": "assistant", "content": "Read small.txt containing tiny."},
				}},
				"usage": map[string]any{"prompt_tokens": 140, "completion_tokens": 20, "total_tokens": 160},
			})
		}
	}))
	defer srv.Close()

	app := helperBootPhase13App(t, dataDir, ws, srv.URL+"/v1", "mock-key", nil)
	defer app.shutdown(context.Background())
	cfg := app.agentRuntime.GetConfig()
	cfg.Model = "mock-dup"
	cfg.MaxTurns = 8
	app.agentRuntime.SetConfig(cfg)

	_, _ = app.agentRuntime.ExecuteWithSystemAndConfig(context.Background(), "p14_hotfix_dup_guidance", "System", "Inspect small.txt.", nil, cfg)
	mu.Lock()
	joined := strings.Join(capturedBodies, "\n")
	mu.Unlock()
	if !strings.Contains(joined, "[DUPLICATE_READ ") {
		t.Fatalf("expected generalized [DUPLICATE_READ ...] notice for small repeated read")
	}
	if !strings.Contains(joined, "[PROGRESS_OBSERVATION ") || !strings.Contains(joined, "turn_budget=") {
		t.Fatalf("expected generalized [PROGRESS_OBSERVATION ... turn_budget=...] notice on stalled duplicate reads")
	}
	// Ensure zero hardcoded Research Lab or benchmark names appear inside progress/duplicate notices
	for _, body := range capturedBodies {
		var req struct {
			Messages []map[string]any `json:"messages"`
		}
		if json.Unmarshal([]byte(body), &req) != nil {
			continue
		}
		for _, m := range req.Messages {
			c, _ := m["content"].(string)
			if strings.Contains(c, "[PROGRESS_OBSERVATION ") || strings.Contains(c, "[DUPLICATE_READ ") || strings.Contains(c, "[TOOL_ERROR_RECOVERY ") {
				if strings.Contains(c, "experiment_run_workspace") || strings.Contains(c, "research_manage_hypotheses") || strings.Contains(c, "BenchmarkAggregate") {
					t.Fatalf("general progress/error notice must NEVER hardcode Research Lab or benchmark names: %s", c)
				}
			}
		}
	}
}

// =============================================================================
// P14-LIVE-01 REGRESSION 6: VALID SUMMARY RECOVERY SUCCEEDS WHEN CONTRACT MET
// =============================================================================
func TestPhase14_LiveHotfix_ValidSummaryRecoveryWhenContractSatisfied(t *testing.T) {
	t.Setenv("TTG_HOST_SECURITY_STATE_ROOT", t.TempDir())
	ws := t.TempDir()
	var turn atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch turn.Add(1) {
		case 1:
			writeSSENativeToolCallWithContract(w, `{"expectation":"deliverable_artifact","capabilities":["project_read","scratch_write"]}`, "w_ok", "write_file", map[string]any{
				"path":    "verified_output.md",
				"content": "VERIFIED_ARTIFACT_OK=42\n",
			})
		case 2:
			writeSSEChunks(w, []string{"!call nonexistent_tool a=1"})
		default:
			writeSSEChunks(w, []string{"Created verified_output.md with VERIFIED_ARTIFACT_OK=42."})
		}
	}))
	defer srv.Close()

	app := bootScriptedHardeningApp(t, ws, srv.URL+"/v1", "native", "full")
	defer app.shutdown(context.Background())

	ctx := agent.WithHostTaskGrant(context.Background(), agent.NewHostTaskGrant("p14_valid_sum", []agent.ActionCapability{agent.CapProjectRead, agent.CapScratchWrite}, nil))
	plan, err := app.assistant().execute(ctx, "asst_p14_hotfix_valid_sum", "Create verified_output.md with VERIFIED_ARTIFACT_OK=42.", nil)
	if err != nil || plan == nil || !plan.TaskCompleted || plan.TaskStatus != "COMPLETED" {
		t.Fatalf("expected valid summary recovery to complete cleanly: err=%v plan=%+v", err, plan)
	}
	writes := 0
	for _, tc := range plan.ToolCalls {
		if tc.Name == "write_file" && !tc.IsError {
			writes++
		}
	}
	if writes != 1 {
		t.Fatalf("expected exactly 1 write_file without replay, got %d", writes)
	}
}

// =============================================================================
// P14-LIVE-01 ITEM 7: CREATING SQLiteResumableStore ON CLOSED DB MUST NOT
//
//	RECREATE / LEAK A MUTEX ENTRY IN resumableDBMutexes
//
// =============================================================================
func TestPhase14_LiveHotfix_ClosedDBDoesNotRecreateResumableMutex(t *testing.T) {
	baseCount := agent.ResumableDBMutexCount()

	dbPath := filepath.Join(t.TempDir(), "closed_mutex_check.db")
	db, err := sqlite.Open(dbPath)
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	rawConn := db.Conn()
	if _, err := agent.NewSQLiteResumableStore(rawConn); err != nil {
		_ = db.Close()
		t.Fatalf("NewSQLiteResumableStore(open): %v", err)
	}
	if got := agent.ResumableDBMutexCount(); got != baseCount+1 {
		_ = db.Close()
		t.Fatalf("expected count=%d while DB open, got %d", baseCount+1, got)
	}

	// Close DB -> close hook evicts entry back to baseCount
	if err := db.Close(); err != nil {
		t.Fatalf("db.Close(): %v", err)
	}
	if got := agent.ResumableDBMutexCount(); got != baseCount {
		t.Fatalf("expected count=%d after db.Close(), got %d", baseCount, got)
	}

	// Repeatedly attempt NewSQLiteResumableStore on the CLOSED *sql.DB handle!
	for i := 0; i < 5; i++ {
		if _, err := agent.NewSQLiteResumableStore(rawConn); err == nil {
			t.Fatalf("expected error calling NewSQLiteResumableStore on closed DB (iter %d)", i)
		}
		if got := agent.ResumableDBMutexCount(); got != baseCount {
			t.Fatalf("MUTEX_RECREATION_LEAK: NewSQLiteResumableStore(closedDB) recreated entry in resumableDBMutexes! base=%d got=%d", baseCount, got)
		}
	}
	_ = os.Remove(dbPath)
}
