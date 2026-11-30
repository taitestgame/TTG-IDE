package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"ttgide/internal/agent"
	"ttgide/internal/capabilities"
	"ttgide/internal/storage/sqlite"
)

// =============================================================================
// P11-01 — ACTUAL PRODUCTION AgentRuntime CHECKPOINT INTEGRITY:
//   - Persists cumulative provider usage, budget, permission scope, allowed tools,
//     workspace generation, model ID, conversation messages, memory/skill refs,
//     receipts, and WAL refs automatically (NOT handcrafted by test harness).
//   - CAS-safe updates NEVER overwrite authority revocation or reset budget.
//   - Checkpoint save failure mid-execution fails closed (never swallowed).
//
// =============================================================================
func TestPhase11_Closure_P1101_ActualRuntimeCheckpointAndFailClosedFault(t *testing.T) {
	t.Setenv("TTG_HOST_SECURITY_STATE_ROOT", t.TempDir())
	ws := t.TempDir()
	dataDir := t.TempDir()
	writeGoFile(t, ws, "notes.txt", "alpha_beta_gamma\n")
	writeGoFile(t, filepath.Join(ws, ".ttgide", "skills"), filepath.Join("p11-audit-skill", "SKILL.md"), "---\nname: p11-audit-skill\ndescription: P11 runtime checkpoint skill\n---\nCheck notes.\n")

	var turn atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := turn.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if n == 1 {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "p1101_t1", "object": "chat.completion", "model": "mock-p1101-model",
				"choices": []map[string]any{{
					"index": 0, "finish_reason": "tool_calls",
					"message": map[string]any{
						"role":    "assistant",
						"content": "",
						"tool_calls": []map[string]any{
							{"id": "call_read_notes", "type": "function", "function": map[string]any{"name": "read_file", "arguments": `{"path":"notes.txt"}`}},
						},
					},
				}},
				"usage": map[string]any{"prompt_tokens": 310, "completion_tokens": 45, "total_tokens": 355},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "p1101_t2", "object": "chat.completion", "model": "mock-p1101-model",
			"choices": []map[string]any{{
				"index": 0, "finish_reason": "stop",
				"message": map[string]any{"role": "assistant", "content": "Read notes.txt containing alpha_beta_gamma."},
			}},
			"usage": map[string]any{"prompt_tokens": 420, "completion_tokens": 30, "total_tokens": 450},
		})
	}))
	defer srv.Close()

	app := bootPhase9ELiveApp(t, dataDir, ws, srv.URL+"/v1", "mock-key")
	defer app.shutdown(context.Background())
	app.agentRuntime.SetSessionReviewHandler(nil)
	app.agentRuntime.SetPermissionMode("ask")
	app.agentRuntime.SetResumableBudgetLimits(10000, 10, 1.0)
	if mm := app.contextEngine.GetMemoryManager(); mm != nil {
		_ = mm.AddRule("Never drop audit records")
	}

	cfg := app.agentRuntime.GetConfig()
	cfg.Model = "mock-p1101-model"
	cfg.MaxTurns = 6
	cfg.MaxOutputTokens = 512
	plan, err := app.agentRuntime.ExecuteWithSystemAndConfig(context.Background(), "p1101_sess", "System P1101", "Read notes.txt", nil, cfg)
	if err != nil || plan == nil || !plan.TaskCompleted {
		t.Fatalf("ExecuteWithSystemAndConfig failed: plan=%+v err=%v", plan, err)
	}

	tasks, err := app.ListResumableTasks()
	if err != nil {
		t.Fatalf("ListResumableTasks: %v", err)
	}
	var tk *agent.ResumableTask
	for i := range tasks {
		if tasks[i].TaskID == "res_p1101_sess" {
			tk = &tasks[i]
			break
		}
	}
	if tk == nil {
		t.Fatalf("production runtime did not persist res_p1101_sess")
	}
	if tk.ModelID != "mock-p1101-model" {
		t.Fatalf("expected ModelID=mock-p1101-model, got %q", tk.ModelID)
	}
	if tk.WorkspaceGeneration == 0 {
		t.Fatalf("expected non-zero WorkspaceGeneration persisted automatically")
	}
	if tk.Budget == nil || tk.Budget.UsedTokens != 805 || tk.Budget.UsedRequests != 2 || tk.Budget.MaxTokens != 10000 || tk.Budget.MaxRequests != 10 {
		t.Fatalf("actual cumulative provider usage/budget not persisted accurately: %+v", tk.Budget)
	}
	if tk.PermissionScope == nil || len(tk.PermissionScope.AllowedTools) == 0 || tk.PermissionScope.Workspace != ws {
		t.Fatalf("effective PermissionScope/AllowedTools not persisted: %+v", tk.PermissionScope)
	}
	if tk.ContextSnapshot == nil || len(tk.ContextSnapshot.ConversationMessages) < 3 || strings.TrimSpace(tk.ContextSnapshot.SystemPrompt) == "" {
		t.Fatalf("conversation/context state not persisted: %+v", tk.ContextSnapshot)
	}
	if len(tk.ContextSnapshot.ActiveMemoryIDs) == 0 || len(tk.ContextSnapshot.ActiveSkillIDs) == 0 {
		t.Fatalf("active memory/skill refs not persisted: mem=%v skill=%v", tk.ContextSnapshot.ActiveMemoryIDs, tk.ContextSnapshot.ActiveSkillIDs)
	}
	if len(tk.Receipts) == 0 || len(tk.WALRefs) == 0 {
		t.Fatalf("receipts/WAL refs missing: receipts=%d wal=%d", len(tk.Receipts), len(tk.WALRefs))
	}

	// Sub-check A: Authority revocation MUST NOT be overwritten by a subsequent runtime checkpoint update!
	rm, release, err := app.resumableManager()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rm.RevokeTaskPermission(tk.TaskID, "operator_revoked_p1101"); err != nil {
		release()
		t.Fatal(err)
	}
	release()
	turn.Store(0)
	if _, revErr := app.agentRuntime.ExecuteWithSystemAndConfig(context.Background(), "p1101_sess", "System P1101", "Read notes.txt again", nil, cfg); revErr == nil || !strings.Contains(revErr.Error(), "AUTHORITY_REVOKED_CHECKPOINT_WRITE_DENIED") {
		t.Fatalf("runtime checkpoint update MUST refuse to overwrite revoked authority, got %v", revErr)
	}

	// Sub-check B: Checkpoint persistence failure mid-execution MUST fail closed (never swallowed!)
	rmFault, releaseFault, err := app.resumableManager()
	if err != nil {
		t.Fatal(err)
	}
	defer releaseFault()
	rmFault.SetPersistFault(func() error { return fmt.Errorf("DISK_IO_FAIL_INJECTED") })
	app.agentRuntime.SetResumableManager(rmFault)
	turn.Store(0)
	if _, fErr := app.agentRuntime.ExecuteWithSystemAndConfig(context.Background(), "p1101_fault_sess", "System P1101", "Read notes.txt", nil, cfg); fErr == nil || !strings.Contains(fErr.Error(), "CHECKPOINT_PERSIST_FAILED") {
		t.Fatalf("mid-execution checkpoint persist fault MUST fail closed, got %v", fErr)
	}
}

// =============================================================================
// P11-02 — STRICT RECEIPT VALIDATION BEFORE WALStageCommitted (ALL 9 CASES)
// =============================================================================
func TestPhase11_Closure_P1102_StrictReceiptValidationAllCases(t *testing.T) {
	ws := t.TempDir()
	writeGoFile(t, ws, "data.txt", "hello\n")
	fp := agent.ComputeWorkspaceSourceFingerprint(ws)

	cases := []struct {
		name           string
		idempotent     bool
		external       bool
		rec            agent.ExecutionReceipt
		wantStatus     string
		wantErrContain string
	}{
		{
			name:           "EmptyReceiptWithNilErr",
			idempotent:     false,
			rec:            agent.ExecutionReceipt{},
			wantStatus:     agent.TaskStateUnknownOutcome,
			wantErrContain: "EMPTY_OR_MISSING_RECEIPT",
		},
		{
			name:       "EmptyOutcome",
			idempotent: false,
			rec: agent.ExecutionReceipt{
				Operation: &capabilities.OperationExecutionMeta{TaskID: "t_case", OperationID: "op_1"},
				ToolID:    "write_file",
				Success:   true,
				Verified:  true,
			},
			wantStatus:     agent.TaskStateUnknownOutcome,
			wantErrContain: "RECEIPT_EMPTY_OUTCOME",
		},
		{
			name:       "SuccessFalse",
			idempotent: false,
			rec: agent.ExecutionReceipt{
				Operation: &capabilities.OperationExecutionMeta{TaskID: "t_case", OperationID: "op_1"},
				ToolID:    "write_file",
				Outcome:   capabilities.OutcomeCommitted,
				Success:   false,
				Verified:  true,
			},
			wantStatus:     agent.TaskStateUnknownOutcome,
			wantErrContain: "RECEIPT_NOT_SUCCESSFUL",
		},
		{
			name:       "VerifiedFalseForMutatingStep",
			idempotent: false,
			rec: agent.ExecutionReceipt{
				Operation: &capabilities.OperationExecutionMeta{TaskID: "t_case", OperationID: "op_1"},
				ToolID:    "write_file",
				Outcome:   capabilities.OutcomeCommitted,
				Success:   true,
				Verified:  false,
			},
			wantStatus:     agent.TaskStateUnknownOutcome,
			wantErrContain: "RECEIPT_UNVERIFIED",
		},
		{
			name:       "WrongTaskID",
			idempotent: true,
			rec: agent.ExecutionReceipt{
				Operation: &capabilities.OperationExecutionMeta{TaskID: "WRONG_TASK", OperationID: "op_1"},
				ToolID:    "read_file",
				Outcome:   capabilities.OutcomeCommitted,
				Success:   true,
				Verified:  true,
			},
			wantStatus:     agent.TaskStateUnknownOutcome,
			wantErrContain: "RECEIPT_TASK_ID_MISMATCH",
		},
		{
			name:       "WrongOperationID",
			idempotent: true,
			rec: agent.ExecutionReceipt{
				Operation: &capabilities.OperationExecutionMeta{TaskID: "t_case", OperationID: "WRONG_OP"},
				ToolID:    "read_file",
				Outcome:   capabilities.OutcomeCommitted,
				Success:   true,
				Verified:  true,
			},
			wantStatus:     agent.TaskStateUnknownOutcome,
			wantErrContain: "RECEIPT_OPERATION_ID_MISMATCH",
		},
		{
			name:       "WrongToolID",
			idempotent: true,
			rec: agent.ExecutionReceipt{
				Operation: &capabilities.OperationExecutionMeta{TaskID: "t_case", OperationID: "op_1"},
				ToolID:    "delete_file",
				Outcome:   capabilities.OutcomeCommitted,
				Success:   true,
				Verified:  true,
			},
			wantStatus:     agent.TaskStateUnknownOutcome,
			wantErrContain: "RECEIPT_TOOL_MISMATCH",
		},
		{
			name:       "ReceiptDigestMismatch",
			idempotent: true,
			rec: agent.ExecutionReceipt{
				Operation: &capabilities.OperationExecutionMeta{TaskID: "t_case", OperationID: "op_1"},
				ToolID:    "read_file",
				Outcome:   capabilities.OutcomeCommitted,
				Success:   true,
				Verified:  true,
				Metadata:  map[string]string{"receiptDigest": "sha256:tampered_digest_0000"},
			},
			wantStatus:     agent.TaskStateUnknownOutcome,
			wantErrContain: "RECEIPT_DIGEST_MISMATCH",
		},
		{
			name:       "UnknownAndPartialSideEffect",
			idempotent: false,
			external:   true,
			rec: agent.ExecutionReceipt{
				Operation: &capabilities.OperationExecutionMeta{TaskID: "t_case", OperationID: "op_1"},
				ToolID:    "external_push",
				Outcome:   capabilities.OutcomeCommitted,
				Success:   true,
				Verified:  true,
				Metadata:  map[string]string{"partial_side_effect": "true"},
			},
			wantStatus:     agent.TaskStateUnknownOutcome,
			wantErrContain: "PARTIAL_SIDE_EFFECT_QUARANTINED",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db, err := sqlite.Open(filepath.Join(t.TempDir(), "p1102.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			store, _ := agent.NewSQLiteResumableStore(db.Conn())
			rm := agent.NewResumableManager(store)

			toolName := "write_file"
			if tc.idempotent {
				toolName = "read_file"
			}
			if tc.external {
				toolName = "external_push"
			}
			_, err = rm.SaveCheckpoint(agent.ResumableTask{
				TaskID:                    "t_case",
				SessionID:                 "s_case",
				Workspace:                 ws,
				SourceBaselineFingerprint: fp,
				Status:                    agent.TaskStatePaused,
				PermissionScope: &agent.TaskPermissionScope{
					PermissionMode: "full",
					AllowedTools:   []string{toolName},
					Workspace:      ws,
				},
				PendingSteps: []agent.TaskStep{
					{ID: "step_1", OperationID: "op_1", Tool: toolName, Idempotent: tc.idempotent, HasExternalEffect: tc.external, Status: "PENDING"},
				},
				CreatedAt: time.Now().UTC(),
				UpdatedAt: time.Now().UTC(),
			})
			if err != nil {
				t.Fatal(err)
			}

			var calls atomic.Int32
			resTask, _, resErr := rm.Resume(context.Background(), "t_case", fp, time.Now().UTC(), true, func(ctx context.Context, step agent.TaskStep) (agent.ExecutionReceipt, error) {
				calls.Add(1)
				return tc.rec, nil // nil error MUST NEVER be inferred as success!
			})
			if resErr == nil || !strings.Contains(resErr.Error(), tc.wantErrContain) {
				t.Fatalf("case %s: expected error containing %q, got err=%v status=%s", tc.name, tc.wantErrContain, resErr, resTask.Status)
			}
			if resTask.Status == agent.TaskStateCompleted {
				t.Fatalf("SECURITY_VIOLATION: invalid receipt marked task COMPLETED in case %s!", tc.name)
			}
			if resTask.Status != tc.wantStatus {
				t.Fatalf("case %s: got status=%s want %s", tc.name, resTask.Status, tc.wantStatus)
			}
			// Subsequent retry MUST be blocked when quarantined as UNKNOWN_OUTCOME!
			if tc.wantStatus == agent.TaskStateUnknownOutcome {
				if _, _, retryErr := rm.Resume(context.Background(), "t_case", fp, time.Now().UTC(), true, func(ctx context.Context, step agent.TaskStep) (agent.ExecutionReceipt, error) {
					calls.Add(1)
					return tc.rec, nil
				}); retryErr == nil || !strings.Contains(retryErr.Error(), "UNKNOWN_OUTCOME") {
					t.Fatalf("case %s: quarantined task must block automatic retry, got %v", tc.name, retryErr)
				}
				if calls.Load() != 1 {
					t.Fatalf("case %s: quarantined step was retried! calls=%d", tc.name, calls.Load())
				}
			}
		})
	}
}

// =============================================================================
// P11-03 — AUTHORITY FAIL-CLOSED (NIL/EMPTY SCOPE, ARGS/TARGET/EFFECTS) &
//
//	PRE-DISPATCH BUDGET RESERVATION + CRASH UNKNOWN USAGE RECONCILIATION
//
// =============================================================================
func TestPhase11_Closure_P1103_AuthorityFailClosedAndBudgetReservationCrash(t *testing.T) {
	ws := t.TempDir()
	writeGoFile(t, ws, "safe.txt", "safe\n")
	fp := agent.ComputeWorkspaceSourceFingerprint(ws)

	t.Run("NilAndEmptyScopeFailClosed", func(t *testing.T) {
		var nilScope *agent.TaskPermissionScope
		if nilScope.AllowsTool("read_file") {
			t.Fatalf("nil TaskPermissionScope MUST return false")
		}
		emptyNonUnrestricted := &agent.TaskPermissionScope{PermissionMode: "ask", Workspace: ws}
		if emptyNonUnrestricted.AllowsTool("read_file") {
			t.Fatalf("empty AllowedTools without ExplicitUnrestricted=true MUST return false")
		}
		explicitUnrestricted := &agent.TaskPermissionScope{PermissionMode: "full", ExplicitUnrestricted: true, Workspace: ws}
		if !explicitUnrestricted.AllowsTool("read_file") {
			t.Fatalf("ExplicitUnrestricted=true must allow tool")
		}

		// Legacy checkpoint missing PermissionScope MUST fail closed on PlanRecovery & Resume!
		db, _ := sqlite.Open(filepath.Join(t.TempDir(), "legacy.db"))
		defer db.Close()
		store, _ := agent.NewSQLiteResumableStore(db.Conn())
		rm := agent.NewResumableManager(store)
		_, _ = rm.SaveCheckpoint(agent.ResumableTask{
			TaskID:                    "legacy_no_scope",
			SessionID:                 "s_legacy",
			Workspace:                 ws,
			SourceBaselineFingerprint: fp,
			Status:                    agent.TaskStatePaused,
			PermissionScope:           nil, // legacy missing authority!
			PendingSteps:              []agent.TaskStep{{ID: "s1", OperationID: "op1", Tool: "read_file", Idempotent: true, Status: "PENDING"}},
			CreatedAt:                 time.Now().UTC(),
			UpdatedAt:                 time.Now().UTC(),
		})
		plan, _, err := rm.PlanRecovery("legacy_no_scope", fp, time.Now().UTC())
		if err != nil {
			t.Fatal(err)
		}
		if plan.PermissionsValid || plan.AuthorityValid || plan.Eligibility != agent.EligibilityBlockedExpiredApproval {
			t.Fatalf("legacy nil-scope checkpoint must fail closed, got %+v", plan)
		}
	})

	t.Run("CanonicalArgsTargetAndEffectAuthorization", func(t *testing.T) {
		cm := capabilities.NewManager()
		readOnlyScope := &agent.TaskPermissionScope{
			PermissionMode: "read-only",
			AllowedTools:   []string{"read_file", "write_file"},
			Workspace:      ws,
		}
		// Path traversal argument rejected even for allowed read_file tool!
		if err := readOnlyScope.AuthorizeStep(cm, ws, agent.TaskStep{
			ID: "s_escape", Tool: "read_file", Arguments: map[string]any{"path": "../../etc/passwd"}, Idempotent: true,
		}); err == nil || !strings.Contains(err.Error(), "PERMISSION_TARGET_OUT_OF_WORKSPACE") {
			t.Fatalf("expected path escape denied, got %v", err)
		}
		// Write effect denied under read-only mode even if tool name was listed!
		if err := readOnlyScope.AuthorizeStep(cm, ws, agent.TaskStep{
			ID: "s_write", Tool: "write_file", Arguments: map[string]any{"path": "safe.txt", "content": "x"}, Idempotent: false,
		}); err == nil || !strings.Contains(err.Error(), "PERMISSION_EFFECT_DENIED") {
			t.Fatalf("expected write effect denied in read-only mode, got %v", err)
		}
		// Valid in-workspace read passes!
		if err := readOnlyScope.AuthorizeStep(cm, ws, agent.TaskStep{
			ID: "s_ok", Tool: "read_file", Arguments: map[string]any{"path": "safe.txt"}, Idempotent: true,
		}); err != nil {
			t.Fatalf("expected valid read authorized, got %v", err)
		}
	})

	t.Run("BudgetReservationAndCrashUnknownUsageReconciliation", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "budget_crash.db")
		db1, _ := sqlite.Open(dbPath)
		store1, _ := agent.NewSQLiteResumableStore(db1.Conn())
		rm1 := agent.NewResumableManager(store1)
		_, _ = rm1.SaveCheckpoint(agent.ResumableTask{
			TaskID:                    "t_budget_crash",
			SessionID:                 "s_bc",
			Workspace:                 ws,
			SourceBaselineFingerprint: fp,
			Status:                    agent.TaskStatePaused,
			PermissionScope: &agent.TaskPermissionScope{
				PermissionMode: "read-only",
				AllowedTools:   []string{"read_file"},
				Workspace:      ws,
			},
			Budget: &agent.TaskBudgetState{
				MaxTokens:    1000,
				UsedTokens:   200,
				MaxRequests:  3,
				UsedRequests: 1,
			},
			PendingSteps: []agent.TaskStep{
				{ID: "s1", OperationID: "op_bc_1", Tool: "read_file", Arguments: map[string]any{"path": "safe.txt"}, Idempotent: true, Status: "PENDING"},
			},
			CreatedAt: time.Now().UTC(),
			UpdatedAt: time.Now().UTC(),
		})
		// Crash right AFTER pre-dispatch reservation & runner execution, BEFORE receipt/budget commit!
		rm1.SetAfterStepExecuteHook(func(step agent.TaskStep) error {
			return fmt.Errorf("CRASH_WHILE_RESERVATION_UNSETTLED")
		})
		_, _, err := rm1.Resume(context.Background(), "t_budget_crash", fp, time.Now().UTC(), false, func(ctx context.Context, step agent.TaskStep) (agent.ExecutionReceipt, error) {
			return agent.ExecutionReceipt{
				Operation: &capabilities.OperationExecutionMeta{TaskID: "t_budget_crash", OperationID: step.OperationID},
				ToolID:    step.Tool,
				Outcome:   capabilities.OutcomeCommitted,
				Success:   true,
				Verified:  true,
			}, nil
		})
		if err == nil || !strings.Contains(err.Error(), "CRASH_WHILE_RESERVATION_UNSETTLED") {
			_ = db1.Close()
			t.Fatalf("expected crash during unsettled reservation, got %v", err)
		}
		// Verify SQLite durably persisted ReservedRequests == 1 BEFORE crash!
		crashedTk, _ := store1.GetTask("t_budget_crash")
		_ = db1.Close()
		if crashedTk.Budget == nil || crashedTk.Budget.ReservedRequests != 1 {
			t.Fatalf("expected durable ReservedRequests=1 before crash, got %+v", crashedTk.Budget)
		}

		// Reopen fresh DB -> ReconcileResumingLease MUST debit unsettled reservation conservatively & flag UnknownUsagePending!
		db2, _ := sqlite.Open(dbPath)
		defer db2.Close()
		store2, _ := agent.NewSQLiteResumableStore(db2.Conn())
		rm2 := agent.NewResumableManager(store2)
		reconciled, err := rm2.ReconcileResumingLease("t_budget_crash", true)
		if err != nil {
			t.Fatalf("ReconcileResumingLease: %v", err)
		}
		if reconciled.Budget == nil || !reconciled.Budget.UnknownUsagePending || reconciled.Budget.UsedRequests != 2 || reconciled.Budget.ReservedRequests != 0 {
			t.Fatalf("expected conservative debit + UnknownUsagePending=true after crash, got %+v", reconciled.Budget)
		}
		if _, _, blockErr := rm2.Resume(context.Background(), "t_budget_crash", fp, time.Now().UTC(), false, nil); blockErr == nil || !strings.Contains(blockErr.Error(), "BUDGET_UNKNOWN_USAGE_PENDING") {
			t.Fatalf("Resume MUST fail closed while UnknownUsagePending=true, got %v", blockErr)
		}
		// Explicit reconciliation clears UnknownUsagePending without ever decreasing UsedRequests!
		acked, err := rm2.AcknowledgeUnknownBudgetUsage("t_budget_crash", 150, 0, 0)
		if err != nil {
			t.Fatalf("AcknowledgeUnknownBudgetUsage: %v", err)
		}
		if acked.Budget.UnknownUsagePending || acked.Budget.UsedTokens != 350 || acked.Budget.UsedRequests != 2 {
			t.Fatalf("unexpected reconciled budget state: %+v", acked.Budget)
		}
	})
}
