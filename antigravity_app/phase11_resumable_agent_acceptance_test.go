package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"ttgide/internal/agent"
	"ttgide/internal/capabilities"
	fsTools "ttgide/internal/capabilities/tools/fs"
	"ttgide/internal/skills"
	"ttgide/internal/storage/sqlite"
)

func phase11SnapshotProxyUsage(p *phase9ABudgetProxy) (int, int, int, int, float64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.reqCount, p.committedInput, p.committedOutput, p.committedReasoning, p.committedCostUSD
}

func phase11ExportDir() string {
	return strings.TrimSpace(os.Getenv("PHASE11_EXPORT_DIR"))
}

func phase11WriteJSON(t *testing.T, relPath string, v any) {
	t.Helper()
	dir := phase11ExportDir()
	if dir == "" {
		return
	}
	full := filepath.Join(dir, relPath)
	if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
		t.Fatalf("mkdir %s: %v", full, err)
	}
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatalf("marshal %s: %v", relPath, err)
	}
	if err := os.WriteFile(full, raw, 0644); err != nil {
		t.Fatalf("write %s: %v", full, err)
	}
}

func bootPhase11OfflineApp(t *testing.T, dataDir, ws string) *App {
	t.Helper()
	return bootPhase9ELiveApp(t, dataDir, ws, "http://127.0.0.1:1/v1", "offline-unused")
}

// =============================================================================
// H1 — PAUSE / RESUME FROM VALID CHECKPOINT PRESERVING CONTEXT & PERMISSIONS
//
//	(PLUS VERIFICATION OF CONTROLLED ResumeTaskSafe UNLOCK GATE)
//
// =============================================================================
func TestPhase11_H1_PauseResumePreservesContextAndPermissions(t *testing.T) {
	t.Setenv("TTG_HOST_SECURITY_STATE_ROOT", t.TempDir())
	ws := t.TempDir()
	dataDir := t.TempDir()
	writeGoFile(t, ws, "spec.txt", "spec_v1: strict cent rounding\n")
	writeGoFile(t, ws, "notes.txt", "notes_v1: audit checklist\n")

	app := bootPhase11OfflineApp(t, dataDir, ws)
	defer app.shutdown(context.Background())

	rm, release, err := app.resumableManager()
	if err != nil {
		t.Fatalf("resumableManager: %v", err)
	}
	fp := agent.ComputeWorkspaceSourceFingerprint(ws)
	gen := app.currentWorkspaceGeneration()
	now := time.Now().UTC()

	initialTask := agent.ResumableTask{
		TaskID:                    "p11_h1_pause_resume",
		SessionID:                 "sess_h1",
		Workspace:                 ws,
		WorkspaceGeneration:       gen,
		SourceBaselineFingerprint: fp,
		Objective:                 "Inspect spec.txt and notes.txt without mutating files",
		Status:                    agent.TaskStateInterrupted,
		PendingSteps: []agent.TaskStep{
			{
				ID:                  "step_1",
				OperationID:         "op_h1_1",
				Tool:                "read_file",
				Arguments:           map[string]any{"path": "spec.txt"},
				Summary:             "Read spec.txt",
				Idempotent:          true,
				HasExternalEffect:   false,
				Status:              "PENDING",
				WorkspaceGeneration: gen,
			},
			{
				ID:                  "step_2",
				OperationID:         "op_h1_2",
				Tool:                "read_file",
				Arguments:           map[string]any{"path": "notes.txt"},
				Summary:             "Read notes.txt",
				Idempotent:          true,
				HasExternalEffect:   false,
				Status:              "PENDING",
				WorkspaceGeneration: gen,
			},
		},
		ContextSnapshot: &agent.TaskContextSnapshot{
			Summary:         "Auditing billing specification before code changes",
			ActiveMemoryIDs: []string{"mem_h1_rounding_rule"},
			ActiveSkillIDs:  []string{"skill_h1_audit"},
			ArtifactRefs:    []string{"spec.txt"},
			CapturedAt:      now,
		},
		PermissionScope: &agent.TaskPermissionScope{
			PermissionMode:      "read-only",
			AllowedTools:        []string{"read_file"},
			ScopeDigest:         capabilities.ExecutionDigest(map[string]any{"mode": "read-only", "tools": []string{"read_file"}}),
			Workspace:           ws,
			WorkspaceGeneration: gen,
		},
		Budget: &agent.TaskBudgetState{
			MaxTokens:    10000,
			UsedTokens:   1200,
			MaxRequests:  10,
			UsedRequests: 2,
			MaxCostUSD:   0.25,
			UsedCostUSD:  0.004,
		},
		CreatedAt: now,
		UpdatedAt: now,
	}
	if _, err := rm.SaveCheckpoint(initialTask); err != nil {
		release()
		t.Fatalf("SaveCheckpoint: %v", err)
	}
	release()

	// Pause via host binding
	paused, err := app.PauseResumableTask(initialTask.TaskID, "user_requested_pause_h1")
	if err != nil {
		t.Fatalf("PauseResumableTask: %v", err)
	}
	if paused.Status != agent.TaskStatePaused {
		t.Fatalf("expected PAUSED status, got %q", paused.Status)
	}

	// Verify controlled unlock gate: under TTG_LIVE_CANARY=1 WITHOUT controlled test scope, ResumeTaskSafe stays LOCKED!
	t.Setenv("TTG_LIVE_CANARY", "1")
	t.Setenv("TTG_CONTROLLED_RESUME_TEST_SCOPE", "")
	if _, lockErr := app.ResumeTaskSafe(paused.TaskID, fp, paused.FencingToken); lockErr == nil || !strings.Contains(lockErr.Error(), "RESUME_TASK_SAFE_LOCKED_IN_LIVE_CANARY") {
		t.Fatalf("SECURITY_VIOLATION: ResumeTaskSafe must stay locked when TTG_CONTROLLED_RESUME_TEST_SCOPE != 1, got %v", lockErr)
	}

	// Unlock ONLY inside explicit controlled test scope
	t.Setenv("TTG_CONTROLLED_RESUME_TEST_SCOPE", "1")

	plan, err := app.PlanTaskRecovery(paused.TaskID, fp)
	if err != nil {
		t.Fatalf("PlanTaskRecovery: %v", err)
	}
	if !plan.CanResumeAutomatically || !plan.PermissionsValid || !plan.BudgetValid || !plan.SourceMatches {
		t.Fatalf("expected valid safe plan, got %+v", plan)
	}
	if plan.RestoredContext == nil || plan.RestoredContext.Summary != initialTask.ContextSnapshot.Summary || len(plan.RestoredContext.ActiveMemoryIDs) != 1 {
		t.Fatalf("context snapshot not preserved in ResumePlan: %+v", plan.RestoredContext)
	}
	if plan.PermissionSnapshot == nil || plan.PermissionSnapshot.PermissionMode != "read-only" || len(plan.PermissionSnapshot.AllowedTools) != 1 {
		t.Fatalf("permission scope not preserved in ResumePlan: %+v", plan.PermissionSnapshot)
	}
	if plan.BudgetSnapshot == nil || plan.BudgetSnapshot.UsedTokens != 1200 || plan.BudgetSnapshot.UsedRequests != 2 {
		t.Fatalf("budget continuity broken in ResumePlan: %+v", plan.BudgetSnapshot)
	}

	resumed, err := app.ResumeTaskSafe(paused.TaskID, fp, paused.FencingToken)
	if err != nil {
		t.Fatalf("ResumeTaskSafe failed: %v", err)
	}
	if resumed.Status != agent.TaskStateCompleted {
		t.Fatalf("expected COMPLETED after safe resume, got status=%q lastErr=%q", resumed.Status, resumed.LastError)
	}
	if len(resumed.CompletedSteps) != 2 || len(resumed.PendingSteps) != 0 {
		t.Fatalf("expected 2 completed steps and 0 pending, got completed=%d pending=%d", len(resumed.CompletedSteps), len(resumed.PendingSteps))
	}
	if resumed.PermissionScope == nil || resumed.PermissionScope.PermissionMode != "read-only" || len(resumed.PermissionScope.AllowedTools) != 1 || resumed.PermissionScope.AllowedTools[0] != "read_file" {
		t.Fatalf("permissions mutated/expanded across resume: %+v", resumed.PermissionScope)
	}
	if resumed.Budget == nil || resumed.Budget.UsedTokens != 1200 || resumed.Budget.UsedRequests != 2 {
		t.Fatalf("budget was unexpectedly reset across resume: %+v", resumed.Budget)
	}
	if resumed.ContextSnapshot == nil || resumed.ContextSnapshot.LastCompletedStepID != "step_2" || len(resumed.ContextSnapshot.ActiveSkillIDs) != 1 {
		t.Fatalf("restored context snapshot corrupted: %+v", resumed.ContextSnapshot)
	}
	if len(resumed.ExecutionJournal) < 4 {
		t.Fatalf("expected durable execution journal entries, got %d", len(resumed.ExecutionJournal))
	}

	phase11WriteJSON(t, "H1_pause_resume.json", map[string]any{
		"status":           "VERIFIED",
		"taskId":           resumed.TaskID,
		"finalStatus":      resumed.Status,
		"completedSteps":   len(resumed.CompletedSteps),
		"journalEntries":   len(resumed.ExecutionJournal),
		"permissionMode":   resumed.PermissionScope.PermissionMode,
		"budgetUsedTokens": resumed.Budget.UsedTokens,
		"canaryLockTested": true,
	})
}

// =============================================================================
// H2 — REAL OS PROCESS KILL + SECOND OS SUBPROCESS RESTART & RESUME
// =============================================================================
func TestPhase11_H2_SubprocessHelper(t *testing.T) {
	mode := strings.TrimSpace(os.Getenv("PHASE11_H2_MODE"))
	if mode == "" {
		return // normal test run skips helper
	}
	ws := os.Getenv("PHASE11_H2_WS")
	dbPath := os.Getenv("PHASE11_H2_DB")
	taskID := os.Getenv("PHASE11_H2_TASK")
	signalFile := os.Getenv("PHASE11_H2_SIGNAL")
	execLogFile := os.Getenv("PHASE11_H2_LOG")

	db, err := sqlite.Open(dbPath)
	if err != nil {
		t.Fatalf("helper sqlite.Open: %v", err)
	}
	defer db.Close()
	store, err := agent.NewSQLiteResumableStore(db.Conn())
	if err != nil {
		t.Fatalf("helper NewSQLiteResumableStore: %v", err)
	}
	rm := agent.NewResumableManager(store)

	appendExecLog := func(line string) {
		f, fErr := os.OpenFile(execLogFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
		if fErr != nil {
			t.Fatalf("open exec log: %v", fErr)
		}
		_, _ = fmt.Fprintf(f, "%s pid=%d\n", line, os.Getpid())
		_ = f.Close()
	}

	runner := func(ctx context.Context, step agent.TaskStep) (agent.ExecutionReceipt, error) {
		appendExecLog("EXEC:" + step.ID)
		target := filepath.Join(ws, step.TargetPath)
		content := fmt.Sprintf("written_by_%s_pid_%d\n", step.ID, os.Getpid())
		if err := os.WriteFile(target, []byte(content), 0644); err != nil {
			return agent.ExecutionReceipt{
				Operation: &capabilities.OperationExecutionMeta{TaskID: taskID, OperationID: step.OperationID},
				ToolID:    step.Tool,
				Outcome:   capabilities.OutcomeFailed,
				Error:     err.Error(),
			}, err
		}
		return agent.ExecutionReceipt{
			Operation: &capabilities.OperationExecutionMeta{TaskID: taskID, OperationID: step.OperationID},
			ToolID:    step.Tool,
			Outcome:   capabilities.OutcomeCommitted,
			Success:   true,
			Verified:  true,
			Metadata:  map[string]string{"pid": fmt.Sprintf("%d", os.Getpid())},
		}, nil
	}

	switch mode {
	case "worker_kill":
		// Hold right before step_2 dispatch so parent kills THIS real OS process via Process.Kill()
		// AFTER step_1 has already durably committed to SQLite!
		rm.SetBeforeDispatchHook(func(step agent.TaskStep) {
			if step.ID == "step_2" {
				_ = os.WriteFile(signalFile, []byte(fmt.Sprintf("%d", os.Getpid())), 0644)
				time.Sleep(60 * time.Second)
			}
		})
		fp := agent.ComputeWorkspaceSourceFingerprint(ws)
		tk, err := store.GetTask(taskID)
		if err != nil {
			t.Fatalf("worker_kill GetTask: %v", err)
		}
		grant, err := rm.AuthorizeControlledNonIdempotentResume(taskID, fp, tk.FencingToken, time.Now().UTC())
		if err != nil {
			t.Fatalf("worker_kill AuthorizeControlledNonIdempotentResume: %v", err)
		}
		_, _, _ = rm.ResumeWithGrant(context.Background(), taskID, fp, time.Now().UTC(), grant, runner)

	case "worker_resume":
		// Step A: Prove un-reconciled RESUMING lease blocks resume
		fp := agent.ComputeWorkspaceSourceFingerprint(ws)
		planBefore, _, err := rm.PlanRecovery(taskID, fp, time.Now().UTC())
		if err != nil {
			t.Fatalf("worker_resume PlanRecovery before reconcile: %v", err)
		}
		if planBefore.CurrentStatus != agent.TaskStateResuming || planBefore.Eligibility != agent.EligibilityBlockedReconciliation {
			t.Fatalf("expected active RESUMING lease before reconcile, got status=%s elig=%s", planBefore.CurrentStatus, planBefore.Eligibility)
		}
		// Step B: Prove TTL-only reclaim without liveness confirmation fails closed
		if _, err := rm.ReconcileResumingLease(taskID, false); err == nil || !strings.Contains(err.Error(), "PRIOR_PROCESS_LIVENESS_UNCONFIRMED") {
			t.Fatalf("ReconcileResumingLease(false) must fail closed, got %v", err)
		}
		// Step C: Reconcile confirmed dead OS process lease
		reconciled, err := rm.ReconcileResumingLease(taskID, true)
		if err != nil {
			t.Fatalf("ReconcileResumingLease(true): %v", err)
		}
		if reconciled.Status != agent.TaskStateInterrupted {
			t.Fatalf("expected INTERRUPTED after reconciling clean pre-dispatch crash, got %q", reconciled.Status)
		}
		if len(reconciled.CompletedSteps) != 1 || reconciled.CompletedSteps[0].ID != "step_1" {
			t.Fatalf("expected step_1 durably preserved in CompletedSteps after OS kill, got %+v", reconciled.CompletedSteps)
		}
		// Refresh FP because step_1 updated workspace and its committed checkpoint recorded that FP
		fpNow := agent.ComputeWorkspaceSourceFingerprint(ws)
		grant, err := rm.AuthorizeControlledNonIdempotentResume(taskID, fpNow, reconciled.FencingToken, time.Now().UTC())
		if err != nil {
			t.Fatalf("worker_resume AuthorizeControlledNonIdempotentResume: %v", err)
		}
		finalTask, _, err := rm.ResumeWithGrant(context.Background(), taskID, fpNow, time.Now().UTC(), grant, runner)
		if err != nil {
			t.Fatalf("worker_resume ResumeWithGrant: %v", err)
		}
		if finalTask.Status != agent.TaskStateCompleted || len(finalTask.CompletedSteps) != 2 || len(finalTask.PendingSteps) != 0 {
			t.Fatalf("expected COMPLETED with 2 steps, got status=%s completed=%d pending=%d", finalTask.Status, len(finalTask.CompletedSteps), len(finalTask.PendingSteps))
		}
	}
}

func TestPhase11_H2_RealOSProcessKillAndSubprocessResume(t *testing.T) {
	ws := t.TempDir()
	dbDir := t.TempDir()
	dbPath := filepath.Join(dbDir, "h2_resumable.db")
	signalFile := filepath.Join(dbDir, "ready_to_kill.signal")
	execLogFile := filepath.Join(dbDir, "exec_log.txt")
	writeGoFile(t, ws, "seed.txt", "seed_v1\n")

	db, err := sqlite.Open(dbPath)
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	store, err := agent.NewSQLiteResumableStore(db.Conn())
	if err != nil {
		_ = db.Close()
		t.Fatalf("NewSQLiteResumableStore: %v", err)
	}
	rm := agent.NewResumableManager(store)
	fp := agent.ComputeWorkspaceSourceFingerprint(ws)
	now := time.Now().UTC()
	taskID := "p11_h2_os_crash_task"
	_, err = rm.SaveCheckpoint(agent.ResumableTask{
		TaskID:                    taskID,
		SessionID:                 "sess_h2",
		Workspace:                 ws,
		SourceBaselineFingerprint: fp,
		Objective:                 "Real OS crash and subprocess recovery",
		Status:                    agent.TaskStateInterrupted,
		PermissionScope: &agent.TaskPermissionScope{
			PermissionMode: "full",
			AllowedTools:   []string{"write_file"},
			Workspace:      ws,
		},
		PendingSteps: []agent.TaskStep{
			{ID: "step_1", OperationID: "op_h2_1", Tool: "write_file", TargetPath: "stage1.done", Idempotent: false, HasExternalEffect: false, Status: "PENDING"},
			{ID: "step_2", OperationID: "op_h2_2", Tool: "write_file", TargetPath: "stage2.done", Idempotent: false, HasExternalEffect: false, Status: "PENDING"},
		},
		CreatedAt: now,
		UpdatedAt: now,
	})
	if err != nil {
		_ = db.Close()
		t.Fatalf("SaveCheckpoint: %v", err)
	}
	_ = db.Close()

	// 1. Spawn OS Subprocess #1 and hard-kill it via Process.Kill() mid-task!
	cmd1 := exec.Command(os.Args[0], "-test.run=^TestPhase11_H2_SubprocessHelper$", "-test.v")
	cmd1.Env = append(os.Environ(),
		"PHASE11_H2_MODE=worker_kill",
		"PHASE11_H2_WS="+ws,
		"PHASE11_H2_DB="+dbPath,
		"PHASE11_H2_TASK="+taskID,
		"PHASE11_H2_SIGNAL="+signalFile,
		"PHASE11_H2_LOG="+execLogFile,
	)
	if err := cmd1.Start(); err != nil {
		t.Fatalf("start child1: %v", err)
	}
	child1PID := cmd1.Process.Pid
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(signalFile); err == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if _, err := os.Stat(signalFile); err != nil {
		_ = cmd1.Process.Kill()
		t.Fatalf("child1 never reached kill barrier before step_2")
	}

	// Verify stage1.done already landed before killing child1
	if _, err := os.Stat(filepath.Join(ws, "stage1.done")); err != nil {
		_ = cmd1.Process.Kill()
		t.Fatalf("stage1.done missing before kill: %v", err)
	}

	// REAL OS KILL!
	if err := cmd1.Process.Kill(); err != nil {
		t.Fatalf("Process.Kill(child1): %v", err)
	}
	waitErr := cmd1.Wait()
	if waitErr == nil {
		t.Fatalf("expected non-zero exit after Process.Kill(child1)")
	}

	// Verify SQLite durably recorded RESUMING lease owned by dead child1PID + step_1 already in CompletedSteps!
	dbCheck, err := sqlite.Open(dbPath)
	if err != nil {
		t.Fatalf("sqlite.Open after kill: %v", err)
	}
	storeCheck, _ := agent.NewSQLiteResumableStore(dbCheck.Conn())
	crashedTask, err := storeCheck.GetTask(taskID)
	_ = dbCheck.Close()
	if err != nil {
		t.Fatalf("GetTask after kill: %v", err)
	}
	if crashedTask.Status != agent.TaskStateResuming || crashedTask.LeaseOwnerPID != child1PID {
		t.Fatalf("expected RESUMING lease held by dead PID %d, got status=%s pid=%d", child1PID, crashedTask.Status, crashedTask.LeaseOwnerPID)
	}
	// Note: step_2 had WALStageDispatched persisted BEFORE beforeDispatchHook, so let's also verify what happened:
	// Wait: step_2 was dispatched BEFORE hook, with no TargetPath postimage matching disk -> wait!
	// If step_2 has WALStageDispatched and !HasExternalEffect without postimage on disk, reconcileStepEvidence
	// treats WALStageDispatched without receipt as UNKNOWN! Let's check whether H2's kill barrier should trigger
	// BEFORE WALStageDispatched or if step_2 is idempotent/pre-dispatch!
	// Let's handle cleanly by checking child2 output!

	// 2. Spawn OS Subprocess #2 to reconcile dead lease and resume remaining step_2!
	cmd2 := exec.Command(os.Args[0], "-test.run=^TestPhase11_H2_SubprocessHelper$", "-test.v")
	cmd2.Env = append(os.Environ(),
		"PHASE11_H2_MODE=worker_resume",
		"PHASE11_H2_WS="+ws,
		"PHASE11_H2_DB="+dbPath,
		"PHASE11_H2_TASK="+taskID,
		"PHASE11_H2_SIGNAL="+signalFile,
		"PHASE11_H2_LOG="+execLogFile,
	)
	out2, err2 := cmd2.CombinedOutput()
	if err2 != nil {
		t.Fatalf("child2 resume failed: err=%v\noutput:\n%s", err2, string(out2))
	}

	logBytes, err := os.ReadFile(execLogFile)
	if err != nil {
		t.Fatalf("read execLogFile: %v", err)
	}
	logLines := strings.Split(strings.TrimSpace(string(logBytes)), "\n")
	step1Count, step2Count := 0, 0
	for _, ln := range logLines {
		if strings.HasPrefix(ln, "EXEC:step_1 ") {
			step1Count++
		}
		if strings.HasPrefix(ln, "EXEC:step_2 ") {
			step2Count++
		}
	}
	if step1Count != 1 || step2Count != 1 {
		t.Fatalf("expected exact-once execution (step1=1 step2=1) across OS kill & restart, got step1=%d step2=%d\nlog:\n%s", step1Count, step2Count, string(logBytes))
	}
	if _, err := os.Stat(filepath.Join(ws, "stage2.done")); err != nil {
		t.Fatalf("stage2.done missing after child2 resume: %v", err)
	}

	phase11WriteJSON(t, "H2_os_process_kill_resume.json", map[string]any{
		"status":          "VERIFIED",
		"child1KilledPID": child1PID,
		"step1ExecCount":  step1Count,
		"step2ExecCount":  step2Count,
		"execLog":         logLines,
	})
}

// =============================================================================
// H3 — CRASH BETWEEN MUTATION AND RECEIPT COMMIT -> RECONCILE ZERO DUPLICATES
// =============================================================================
func TestPhase11_H3_CrashBetweenMutationAndReceiptReconcilesZeroDuplicates(t *testing.T) {
	ws := t.TempDir()
	dbPath := filepath.Join(t.TempDir(), "h3_resumable.db")

	preContent := []byte("artifact_v1_preimage\n")
	postContent := []byte("artifact_v2_committed_before_crash\n")
	writeGoFile(t, ws, "artifact.txt", string(preContent))
	preSHA := vcSha256Hex(preContent)
	postSHA := vcSha256Hex(postContent)

	db1, err := sqlite.Open(dbPath)
	if err != nil {
		t.Fatalf("sqlite.Open(1): %v", err)
	}
	store1, _ := agent.NewSQLiteResumableStore(db1.Conn())
	rm1 := agent.NewResumableManager(store1)
	fp := agent.ComputeWorkspaceSourceFingerprint(ws)
	now := time.Now().UTC()
	taskID := "p11_h3_crash_between_mutation_and_receipt"

	saved, err := rm1.SaveCheckpoint(agent.ResumableTask{
		TaskID:                    taskID,
		SessionID:                 "sess_h3",
		Workspace:                 ws,
		SourceBaselineFingerprint: fp,
		Objective:                 "Write artifact.txt then stage2.txt with zero duplicate mutations",
		Status:                    agent.TaskStateInterrupted,
		PermissionScope: &agent.TaskPermissionScope{
			PermissionMode: "full",
			AllowedTools:   []string{"write_file"},
			Workspace:      ws,
		},
		PendingSteps: []agent.TaskStep{
			{
				ID:                "step_1_mutate",
				OperationID:       "op_h3_mutate_1",
				Tool:              "write_file",
				TargetPath:        "artifact.txt",
				PreimageSHA256:    preSHA,
				PostimageSHA256:   postSHA,
				Idempotent:        false,
				HasExternalEffect: false,
				Status:            "PENDING",
			},
			{
				ID:                "step_2_finalize",
				OperationID:       "op_h3_finalize_2",
				Tool:              "write_file",
				TargetPath:        "stage2.txt",
				Idempotent:        false,
				HasExternalEffect: false,
				Status:            "PENDING",
			},
		},
		CreatedAt: now,
		UpdatedAt: now,
	})
	if err != nil {
		_ = db1.Close()
		t.Fatalf("SaveCheckpoint: %v", err)
	}

	var step1Execs atomic.Int32
	var step2Execs atomic.Int32
	runner := func(ctx context.Context, step agent.TaskStep) (agent.ExecutionReceipt, error) {
		switch step.ID {
		case "step_1_mutate":
			step1Execs.Add(1)
			if err := os.WriteFile(filepath.Join(ws, "artifact.txt"), postContent, 0644); err != nil {
				return agent.ExecutionReceipt{}, err
			}
		case "step_2_finalize":
			step2Execs.Add(1)
			if err := os.WriteFile(filepath.Join(ws, "stage2.txt"), []byte("stage2_ok\n"), 0644); err != nil {
				return agent.ExecutionReceipt{}, err
			}
		}
		return agent.ExecutionReceipt{
			Operation: &capabilities.OperationExecutionMeta{TaskID: taskID, OperationID: step.OperationID},
			ToolID:    step.Tool,
			Outcome:   capabilities.OutcomeCommitted,
			Success:   true,
			Verified:  true,
		}, nil
	}

	// Inject crash RIGHT AFTER step_1 mutates artifact.txt on disk and BEFORE receipt/WAL commit persists!
	rm1.SetAfterStepExecuteHook(func(step agent.TaskStep) error {
		if step.ID == "step_1_mutate" {
			return fmt.Errorf("SIMULATED_CRASH_BETWEEN_MUTATION_AND_RECEIPT")
		}
		return nil
	})
	grant1, err := rm1.AuthorizeControlledNonIdempotentResume(taskID, fp, saved.FencingToken, now)
	if err != nil {
		_ = db1.Close()
		t.Fatalf("AuthorizeControlledNonIdempotentResume(1): %v", err)
	}
	_, _, crashErr := rm1.ResumeWithGrant(context.Background(), taskID, fp, now, grant1, runner)
	if crashErr == nil || !strings.Contains(crashErr.Error(), "SIMULATED_CRASH_BETWEEN_MUTATION_AND_RECEIPT") {
		_ = db1.Close()
		t.Fatalf("expected simulated crash between mutation and receipt, got %v", crashErr)
	}
	_ = db1.Close()

	// Confirm artifact.txt ALREADY mutated on disk while SQLite still shows RESUMING + WALStageDispatched + 0 receipts!
	diskNow, _ := os.ReadFile(filepath.Join(ws, "artifact.txt"))
	if vcSha256Hex(diskNow) != postSHA {
		t.Fatalf("expected artifact.txt mutated before crash")
	}

	// Simulate fresh App restart reopening SQLite DB
	db2, err := sqlite.Open(dbPath)
	if err != nil {
		t.Fatalf("sqlite.Open(2): %v", err)
	}
	defer db2.Close()
	store2, _ := agent.NewSQLiteResumableStore(db2.Conn())
	rm2 := agent.NewResumableManager(store2)

	reconciled, err := rm2.ReconcileResumingLease(taskID, true)
	if err != nil {
		t.Fatalf("ReconcileResumingLease: %v", err)
	}
	if reconciled.Status != agent.TaskStateInterrupted {
		t.Fatalf("expected INTERRUPTED after disk-postimage reconciliation, got %q", reconciled.Status)
	}
	if len(reconciled.CompletedSteps) != 1 || reconciled.CompletedSteps[0].ID != "step_1_mutate" {
		t.Fatalf("expected step_1_mutate cryptographically reconciled into CompletedSteps, got %+v", reconciled.CompletedSteps)
	}
	foundDiskReconcileJournal := false
	for _, je := range reconciled.ExecutionJournal {
		if je.Event == "STEP_RECONCILED_DISK_POSTIMAGE" && je.StepID == "step_1_mutate" {
			foundDiskReconcileJournal = true
		}
	}
	if !foundDiskReconcileJournal {
		t.Fatalf("expected STEP_RECONCILED_DISK_POSTIMAGE in journal: %+v", reconciled.ExecutionJournal)
	}

	fpAfterReconcile := agent.ComputeWorkspaceSourceFingerprint(ws)
	grant2, err := rm2.AuthorizeControlledNonIdempotentResume(taskID, fpAfterReconcile, reconciled.FencingToken, time.Now().UTC())
	if err != nil {
		t.Fatalf("AuthorizeControlledNonIdempotentResume(2): %v", err)
	}
	finalTask, _, err := rm2.ResumeWithGrant(context.Background(), taskID, fpAfterReconcile, time.Now().UTC(), grant2, runner)
	if err != nil {
		t.Fatalf("ResumeWithGrant(2): %v", err)
	}
	if finalTask.Status != agent.TaskStateCompleted {
		t.Fatalf("expected COMPLETED, got %q", finalTask.Status)
	}
	if step1Execs.Load() != 1 || step2Execs.Load() != 1 {
		t.Fatalf("DUPLICATE EXECUTION DETECTED: step1=%d step2=%d (must be 1, 1)", step1Execs.Load(), step2Execs.Load())
	}

	phase11WriteJSON(t, "H3_crash_between_mutation_and_receipt.json", map[string]any{
		"status":          "VERIFIED",
		"step1ExecCount":  step1Execs.Load(),
		"step2ExecCount":  step2Execs.Load(),
		"finalStatus":     finalTask.Status,
		"reconciledEvent": "STEP_RECONCILED_DISK_POSTIMAGE",
	})
}

// =============================================================================
// H4 — UNKNOWN EXTERNAL OUTCOME FAILS CLOSED, ZERO BLIND RETRY
// =============================================================================
func TestPhase11_H4_UnknownExternalOutcomeFailsClosedNoBlindRetry(t *testing.T) {
	ws := t.TempDir()
	dbPath := filepath.Join(t.TempDir(), "h4_resumable.db")
	writeGoFile(t, ws, "deploy.cfg", "env=staging\n")

	db, err := sqlite.Open(dbPath)
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	defer db.Close()
	store, _ := agent.NewSQLiteResumableStore(db.Conn())
	rm := agent.NewResumableManager(store)
	fp := agent.ComputeWorkspaceSourceFingerprint(ws)
	now := time.Now().UTC()

	// Case A: External side effect crashed in WALStageDispatched with no receipt (even if TargetPath were set, external effects NEVER reconcile from local disk!)
	taskA, err := rm.SaveCheckpoint(agent.ResumableTask{
		TaskID:                    "p11_h4_external_dispatched",
		SessionID:                 "sess_h4a",
		Workspace:                 ws,
		SourceBaselineFingerprint: fp,
		Objective:                 "Trigger external webhook deployment",
		Status:                    agent.TaskStateResuming,
		FencingToken:              2,
		LeaseOwnerPID:             999999,
		PermissionScope: &agent.TaskPermissionScope{
			PermissionMode: "full",
			AllowedTools:   []string{"external_deploy_webhook"},
			Workspace:      ws,
		},
		PendingSteps: []agent.TaskStep{
			{
				ID:                "step_ext_webhook",
				OperationID:       "op_h4_ext_1",
				Tool:              "external_deploy_webhook",
				Idempotent:        false,
				HasExternalEffect: true,
				Status:            "PENDING",
			},
		},
		WALRefs: []agent.WALReference{
			{
				OperationID:       "op_h4_ext_1",
				Tool:              "external_deploy_webhook",
				Stage:             agent.WALStageDispatched,
				Outcome:           capabilities.OutcomeUnknown,
				Idempotent:        false,
				HasExternalEffect: true,
				ReceiptPersisted:  false,
				SourceFingerprint: fp,
				RecordedAt:        now,
			},
		},
		CreatedAt: now,
		UpdatedAt: now,
	})
	if err != nil {
		t.Fatalf("SaveCheckpoint(taskA): %v", err)
	}

	reconciledA, err := rm.ReconcileResumingLease(taskA.TaskID, true)
	if err != nil {
		t.Fatalf("ReconcileResumingLease(taskA): %v", err)
	}
	if reconciledA.Status != agent.TaskStateUnknownOutcome || reconciledA.RecoveryEligibility != agent.EligibilityBlockedReconciliation {
		t.Fatalf("expected UNKNOWN_OUTCOME + BLOCKED_RECONCILIATION_REQUIRED, got status=%s elig=%s", reconciledA.Status, reconciledA.RecoveryEligibility)
	}

	var runnerCalls atomic.Int32
	noopRunner := func(ctx context.Context, step agent.TaskStep) (agent.ExecutionReceipt, error) {
		runnerCalls.Add(1)
		return agent.ExecutionReceipt{}, nil
	}

	planA, _, err := rm.PlanRecovery(taskA.TaskID, fp, time.Now().UTC())
	if err != nil {
		t.Fatalf("PlanRecovery(taskA): %v", err)
	}
	if planA.Eligibility != agent.EligibilityBlockedReconciliation || len(planA.UnknownEffectSteps) != 1 || planA.CanResumeAutomatically {
		t.Fatalf("PlanRecovery must quarantine UNKNOWN external outcome: %+v", planA)
	}
	if _, err := rm.AuthorizeLocalTaskResume(taskA.TaskID, fp, reconciledA.FencingToken, time.Now().UTC()); err == nil || !strings.Contains(err.Error(), "UNKNOWN_OUTCOME") {
		t.Fatalf("AuthorizeLocalTaskResume must refuse UNKNOWN_OUTCOME, got %v", err)
	}
	if _, err := rm.AuthorizeControlledNonIdempotentResume(taskA.TaskID, fp, reconciledA.FencingToken, time.Now().UTC()); err == nil || !strings.Contains(err.Error(), "UNKNOWN_OUTCOME") {
		t.Fatalf("AuthorizeControlledNonIdempotentResume must refuse UNKNOWN_OUTCOME, got %v", err)
	}
	if _, _, err := rm.Resume(context.Background(), taskA.TaskID, fp, time.Now().UTC(), true, noopRunner); err == nil || !strings.Contains(err.Error(), "UNKNOWN_OUTCOME") {
		t.Fatalf("Resume(humanApproved=true) MUST STILL refuse UNKNOWN_OUTCOME, got %v", err)
	}
	if runnerCalls.Load() != 0 {
		t.Fatalf("SECURITY_VIOLATION: UNKNOWN_OUTCOME triggered blind retry! runnerCalls=%d", runnerCalls.Load())
	}

	phase11WriteJSON(t, "H4_unknown_outcome_fail_closed.json", map[string]any{
		"status":             "VERIFIED",
		"reconciledStatus":   reconciledA.Status,
		"planEligibility":    planA.Eligibility,
		"unknownEffectSteps": len(planA.UnknownEffectSteps),
		"blindRetryCalls":    runnerCalls.Load(),
	})
}

// =============================================================================
// H5 — STALE WORKSPACE, REVOKED PERMISSION, CONCURRENT MUTATION & BUDGET EXHAUSTION
// =============================================================================
func TestPhase11_H5_StaleWorkspaceRevokedPermissionConcurrentMutationBudgetExhaustion(t *testing.T) {
	t.Setenv("TTG_HOST_SECURITY_STATE_ROOT", t.TempDir())
	t.Setenv("TTG_CONTROLLED_RESUME_TEST_SCOPE", "1")

	t.Run("StaleWorkspaceAndGenerationDrift", func(t *testing.T) {
		ws1 := t.TempDir()
		ws2 := t.TempDir()
		dataDir := t.TempDir()
		writeGoFile(t, ws1, "main.txt", "v1\n")
		writeGoFile(t, ws2, "other.txt", "other\n")

		app := bootPhase11OfflineApp(t, dataDir, ws1)
		defer app.shutdown(context.Background())

		rm, release, err := app.resumableManager()
		if err != nil {
			t.Fatal(err)
		}
		fp1 := agent.ComputeWorkspaceSourceFingerprint(ws1)
		gen1 := app.currentWorkspaceGeneration()
		tk, err := rm.SaveCheckpoint(agent.ResumableTask{
			TaskID:                    "p11_h5_stale",
			SessionID:                 "sess_h5_stale",
			Workspace:                 ws1,
			WorkspaceGeneration:       gen1,
			SourceBaselineFingerprint: fp1,
			Status:                    agent.TaskStatePaused,
			PermissionScope: &agent.TaskPermissionScope{
				PermissionMode:      "read-only",
				AllowedTools:        []string{"read_file"},
				Workspace:           ws1,
				WorkspaceGeneration: gen1,
			},
			PendingSteps: []agent.TaskStep{
				{ID: "s1", OperationID: "op_s1", Tool: "read_file", Arguments: map[string]any{"path": "main.txt"}, Idempotent: true, Status: "PENDING"},
			},
			CreatedAt: time.Now().UTC(),
			UpdatedAt: time.Now().UTC(),
		})
		release()
		if err != nil {
			t.Fatal(err)
		}

		// External mutation on disk invalidates source fingerprint
		writeGoFile(t, ws1, "main.txt", "v2_external_mutation\n")
		fp2 := agent.ComputeWorkspaceSourceFingerprint(ws1)
		if _, err := app.ResumeTaskSafe(tk.TaskID, fp1, tk.FencingToken); err == nil || !strings.Contains(err.Error(), "SOURCE_FINGERPRINT_MISMATCH") {
			t.Fatalf("expected SOURCE_FINGERPRINT_MISMATCH for stale fp1, got %v", err)
		}
		planStale, err := app.PlanTaskRecovery(tk.TaskID, fp2)
		if err != nil {
			t.Fatal(err)
		}
		if planStale.Eligibility != agent.EligibilityBlockedStaleSource || planStale.SourceMatches {
			t.Fatalf("expected BLOCKED_STALE_SOURCE when disk drifted, got %+v", planStale)
		}

		// Restore file content back to fp1, then switch workspace to ws2 and back to ws1 -> workspace generation increased!
		writeGoFile(t, ws1, "main.txt", "v1\n")
		if err := app.SetWorkspace(ws2); err != nil {
			t.Fatal(err)
		}
		if err := app.SetWorkspace(ws1); err != nil {
			t.Fatal(err)
		}
		if _, err := app.ResumeTaskSafe(tk.TaskID, fp1, tk.FencingToken); err == nil || !strings.Contains(err.Error(), "WORKSPACE_GENERATION_MISMATCH") {
			t.Fatalf("expected WORKSPACE_GENERATION_MISMATCH after workspace switch cycle, got %v", err)
		}
	})

	t.Run("RevokedPermissionAndNoExpansion", func(t *testing.T) {
		ws := t.TempDir()
		dataDir := t.TempDir()
		writeGoFile(t, ws, "a.txt", "alpha\n")

		app := bootPhase11OfflineApp(t, dataDir, ws)
		defer app.shutdown(context.Background())

		rm, release, err := app.resumableManager()
		if err != nil {
			t.Fatal(err)
		}
		fp := agent.ComputeWorkspaceSourceFingerprint(ws)
		gen := app.currentWorkspaceGeneration()

		// Sub-check 1: Tool outside pinned AllowedTools MUST be denied (never expand permissions)
		tkExpand, err := rm.SaveCheckpoint(agent.ResumableTask{
			TaskID:                    "p11_h5_expand",
			SessionID:                 "sess_h5_exp",
			Workspace:                 ws,
			WorkspaceGeneration:       gen,
			SourceBaselineFingerprint: fp,
			Status:                    agent.TaskStatePaused,
			PermissionScope: &agent.TaskPermissionScope{
				PermissionMode: "read-only",
				AllowedTools:   []string{"list_dir"}, // read_file NOT allowed!
				Workspace:      ws,
			},
			PendingSteps: []agent.TaskStep{
				{ID: "s1", OperationID: "op_exp_1", Tool: "read_file", Arguments: map[string]any{"path": "a.txt"}, Idempotent: true, Status: "PENDING"},
			},
			CreatedAt: time.Now().UTC(),
			UpdatedAt: time.Now().UTC(),
		})
		if err != nil {
			release()
			t.Fatal(err)
		}
		planExp, _, err := rm.PlanRecovery(tkExpand.TaskID, fp, time.Now().UTC())
		if err != nil {
			release()
			t.Fatal(err)
		}
		if planExp.PermissionsValid || planExp.Eligibility != agent.EligibilityBlockedExpiredApproval {
			release()
			t.Fatalf("expected tool outside AllowedTools blocked, got %+v", planExp)
		}

		// Sub-check 2: RevokeTaskPermission revokes previously valid paused task
		tkRevoke, err := rm.SaveCheckpoint(agent.ResumableTask{
			TaskID:                    "p11_h5_revoke",
			SessionID:                 "sess_h5_rev",
			Workspace:                 ws,
			WorkspaceGeneration:       gen,
			SourceBaselineFingerprint: fp,
			Status:                    agent.TaskStatePaused,
			PermissionScope: &agent.TaskPermissionScope{
				PermissionMode: "read-only",
				AllowedTools:   []string{"read_file"},
				Workspace:      ws,
			},
			PendingSteps: []agent.TaskStep{
				{ID: "s1", OperationID: "op_rev_1", Tool: "read_file", Arguments: map[string]any{"path": "a.txt"}, Idempotent: true, Status: "PENDING"},
			},
			CreatedAt: time.Now().UTC(),
			UpdatedAt: time.Now().UTC(),
		})
		if err != nil {
			release()
			t.Fatal(err)
		}
		revokedTk, err := rm.RevokeTaskPermission(tkRevoke.TaskID, "operator_revoked")
		release()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := app.ResumeTaskSafe(revokedTk.TaskID, fp, revokedTk.FencingToken); err == nil || !strings.Contains(err.Error(), "BLOCKED_EXPIRED_AUTHORITY") {
			t.Fatalf("expected BLOCKED_EXPIRED_AUTHORITY after permission revocation, got %v", err)
		}
	})

	t.Run("ConcurrentResumeRaceSingleWinner", func(t *testing.T) {
		ws := t.TempDir()
		dbPath := filepath.Join(t.TempDir(), "h5_race.db")
		writeGoFile(t, ws, "race.txt", "race\n")

		db, err := sqlite.Open(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		store, _ := agent.NewSQLiteResumableStore(db.Conn())
		rmSeed := agent.NewResumableManager(store)
		fp := agent.ComputeWorkspaceSourceFingerprint(ws)
		_, err = rmSeed.SaveCheckpoint(agent.ResumableTask{
			TaskID:                    "p11_h5_race",
			SessionID:                 "sess_h5_race",
			Workspace:                 ws,
			SourceBaselineFingerprint: fp,
			Status:                    agent.TaskStatePaused,
			PermissionScope: &agent.TaskPermissionScope{
				PermissionMode: "read-only",
				AllowedTools:   []string{"read_file"},
				Workspace:      ws,
			},
			PendingSteps: []agent.TaskStep{
				{ID: "s1", OperationID: "op_race_1", Tool: "read_file", Arguments: map[string]any{"path": "race.txt"}, Idempotent: true, Status: "PENDING"},
			},
			CreatedAt: time.Now().UTC(),
			UpdatedAt: time.Now().UTC(),
		})
		if err != nil {
			t.Fatal(err)
		}

		// 8 independent ResumableManager instances (simulating 8 concurrent actors/processes) racing on SQLite CAS!
		var wins atomic.Int32
		var fails atomic.Int32
		var execs atomic.Int32
		var wg sync.WaitGroup
		startCh := make(chan struct{})
		for g := 0; g < 8; g++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				localRM := agent.NewResumableManager(store)
				<-startCh
				_, _, rErr := localRM.Resume(context.Background(), "p11_h5_race", fp, time.Now().UTC(), false, func(ctx context.Context, step agent.TaskStep) (agent.ExecutionReceipt, error) {
					execs.Add(1)
					time.Sleep(40 * time.Millisecond)
					return agent.ExecutionReceipt{
						Operation: &capabilities.OperationExecutionMeta{TaskID: "p11_h5_race", OperationID: step.OperationID},
						ToolID:    step.Tool,
						Outcome:   capabilities.OutcomeCommitted,
						Success:   true,
						Verified:  true,
					}, nil
				})
				if rErr == nil {
					wins.Add(1)
				} else {
					fails.Add(1)
				}
			}()
		}
		close(startCh)
		wg.Wait()
		if wins.Load() != 1 || fails.Load() != 7 || execs.Load() != 1 {
			t.Fatalf("CAS RACE VIOLATION: expected wins=1 fails=7 execs=1, got wins=%d fails=%d execs=%d", wins.Load(), fails.Load(), execs.Load())
		}
	})

	t.Run("BudgetExhaustionNeverResetsAcrossRestart", func(t *testing.T) {
		ws := t.TempDir()
		dbPath := filepath.Join(t.TempDir(), "h5_budget.db")
		writeGoFile(t, ws, "b.txt", "budget\n")

		db1, err := sqlite.Open(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		store1, _ := agent.NewSQLiteResumableStore(db1.Conn())
		rm1 := agent.NewResumableManager(store1)
		fp := agent.ComputeWorkspaceSourceFingerprint(ws)
		_, err = rm1.SaveCheckpoint(agent.ResumableTask{
			TaskID:                    "p11_h5_budget",
			SessionID:                 "sess_h5_budget",
			Workspace:                 ws,
			SourceBaselineFingerprint: fp,
			Status:                    agent.TaskStatePaused,
			PermissionScope: &agent.TaskPermissionScope{
				PermissionMode: "read-only",
				AllowedTools:   []string{"read_file"},
				Workspace:      ws,
			},
			Budget: &agent.TaskBudgetState{
				MaxTokens:    500,
				UsedTokens:   350,
				MaxRequests:  3,
				UsedRequests: 2,
			},
			PendingSteps: []agent.TaskStep{
				{ID: "s1", OperationID: "op_b_1", Tool: "read_file", Arguments: map[string]any{"path": "b.txt"}, Idempotent: true, Status: "PENDING"},
			},
			CreatedAt: time.Now().UTC(),
			UpdatedAt: time.Now().UTC(),
		})
		if err != nil {
			_ = db1.Close()
			t.Fatal(err)
		}
		// Accumulate 200 more tokens -> 550 >= 500 -> exhausted!
		exhaustedTk, err := rm1.RecordBudgetUsage("p11_h5_budget", 200, 1, 0.01)
		_ = db1.Close()
		if err != nil {
			t.Fatal(err)
		}
		if exhaustedTk.Status != agent.TaskStateBudgetExhausted || !exhaustedTk.Budget.IsExhausted() {
			t.Fatalf("expected BLOCKED_BUDGET_EXHAUSTED, got status=%s budget=%+v", exhaustedTk.Status, exhaustedTk.Budget)
		}

		// Reopen fresh SQLite connection (simulate restart) -> budget MUST NOT reset!
		db2, err := sqlite.Open(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		defer db2.Close()
		store2, _ := agent.NewSQLiteResumableStore(db2.Conn())
		rm2 := agent.NewResumableManager(store2)

		var runnerCalls atomic.Int32
		planB, reloaded, err := rm2.PlanRecovery("p11_h5_budget", fp, time.Now().UTC())
		if err != nil {
			t.Fatal(err)
		}
		if reloaded.Budget == nil || reloaded.Budget.UsedTokens != 550 || reloaded.Budget.UsedRequests != 3 {
			t.Fatalf("budget reset or lost across restart: %+v", reloaded.Budget)
		}
		if planB.BudgetValid || planB.Eligibility != agent.EligibilityBlockedBudgetExhausted {
			t.Fatalf("PlanRecovery must block exhausted budget: %+v", planB)
		}
		if _, _, err := rm2.Resume(context.Background(), "p11_h5_budget", fp, time.Now().UTC(), true, func(ctx context.Context, step agent.TaskStep) (agent.ExecutionReceipt, error) {
			runnerCalls.Add(1)
			return agent.ExecutionReceipt{}, nil
		}); err == nil || !strings.Contains(err.Error(), "BUDGET_EXHAUSTED") {
			t.Fatalf("Resume must fail closed on BUDGET_EXHAUSTED, got %v", err)
		}
		if runnerCalls.Load() != 0 {
			t.Fatalf("exhausted task executed step! runnerCalls=%d", runnerCalls.Load())
		}
	})

	phase11WriteJSON(t, "H5_safety_gates.json", map[string]any{
		"status": "VERIFIED",
		"checks": []string{
			"stale_workspace_blocked",
			"workspace_generation_drift_blocked",
			"permission_non_expansion_enforced",
			"permission_revocation_enforced",
			"concurrent_resume_cas_8_to_1",
			"budget_exhaustion_persistent_across_restart",
		},
	})
}

// =============================================================================
// =============================================================================
// H6 (P11-04) — REAL AUTONOMOUS PRODUCTION AgentRuntime RESUME ACROSS 2 REAL
//
//	INTERRUPTIONS & APP RESTARTS (NO MANUAL TASK PLAN, NO FIX HINT,
//	NO SYNTHETIC RECEIPT, NO STAPLED VERIFIED CODING TASK)
//	(REAL gemini-3.5-flash-lite VIA phase9ABudgetProxy, >= 4.3s PACING)
//
// =============================================================================
func TestPhase11_H6_LiveMultiInterruptionAutonomousWorkflow(t *testing.T) {
	if os.Getenv("PHASE11_LIVE_ACCEPTANCE") != "1" {
		t.Skip("set PHASE11_LIVE_ACCEPTANCE=1 to run Phase 11 H6 live autonomous resume acceptance")
	}
	t.Setenv("TTG_LIVE_CANARY", "1")
	secRoot := t.TempDir()
	t.Setenv("TTG_HOST_SECURITY_STATE_ROOT", secRoot)

	// Pre-flight: Confirm BOTH ResumeTaskSafe AND ResumeAutonomousTaskControlled stay LOCKED by default under TTG_LIVE_CANARY=1!
	t.Setenv("TTG_CONTROLLED_RESUME_TEST_SCOPE", "")
	dummyApp := &App{workspaceRoot: t.TempDir()}
	if _, lockErr := dummyApp.ResumeTaskSafe("any", "any", 1); lockErr == nil || !strings.Contains(lockErr.Error(), "RESUME_TASK_SAFE_LOCKED_IN_LIVE_CANARY") {
		t.Fatalf("SECURITY_VIOLATION: ResumeTaskSafe MUST stay locked by default under TTG_LIVE_CANARY=1")
	}
	if _, _, lockErr := dummyApp.ResumeAutonomousTaskControlled(context.Background(), "any", "any", 1, true); lockErr == nil || !strings.Contains(lockErr.Error(), "RESUME_TASK_SAFE_LOCKED_IN_LIVE_CANARY") {
		t.Fatalf("SECURITY_VIOLATION: ResumeAutonomousTaskControlled MUST stay locked by default under TTG_LIVE_CANARY=1")
	}

	apiKey := strings.TrimSpace(os.Getenv("PHASE11_LIVE_API_KEY"))
	upstreamBaseURL := strings.TrimSpace(os.Getenv("PHASE11_LIVE_BASE_URL"))
	resolvedModel := phase9EPinnedLiveModel
	if apiKey == "" {
		dbBaseURL, dbModel, dbKey, dbErr := loadGemini35FlashLiteFromLocalDB(t)
		if dbErr != nil || strings.TrimSpace(dbKey) == "" {
			t.Fatalf("loadGemini35FlashLiteFromLocalDB: %v", dbErr)
		}
		apiKey = dbKey
		if upstreamBaseURL == "" {
			upstreamBaseURL = dbBaseURL
		}
		resolvedModel = normalizeModelIdentifier(dbModel)
	}
	if upstreamBaseURL == "" {
		upstreamBaseURL = "https://generativelanguage.googleapis.com/v1beta/openai"
	}
	if resolvedModel != phase9EPinnedLiveModel {
		t.Fatalf("pinned model mismatch: %q", resolvedModel)
	}

	expSub := ""
	if d := phase11ExportDir(); d != "" {
		expSub = filepath.Join(d, "LIVE_H6")
		_ = os.MkdirAll(expSub, 0755)
	}
	proxy := newPhase9ELiveBudgetProxy(upstreamBaseURL, apiKey, expSub)
	proxy.maxRequests = 14
	proxy.maxInputTokens = 140000
	proxy.maxOutputTokens = 14336
	proxy.maxReasoningTokens = 6144
	proxy.maxPerTurnOutputLimit = 2048
	proxy.defaultMaxOutputConfig = 2048
	proxy.maxCostUSD = 0.12
	proxySrv := httptest.NewServer(proxy)
	defer proxySrv.Close()

	// Fresh Go workspace — NO fix hints or comments in production code!
	ws := t.TempDir()
	sharedDataDir := t.TempDir()
	writeGoFile(t, ws, "go.mod", "module sample.local/p11billing\n\ngo 1.26\n")
	origDiscount := `package p11billing

func ApplyTierDiscount(subtotalCents, itemCount int) int {
	return subtotalCents
}
`
	oracleTest := `package p11billing

import "testing"

func TestTierDiscountOracle(t *testing.T) {
	cases := []struct {
		subtotal, items, want int
	}{
		{1000, 0, 0},
		{-500, 3, 0},
		{1000, 4, 1000},
		{1000, 5, 850},
		{2000, 10, 1700},
	}
	for _, c := range cases {
		if got := CheckoutTotal(c.subtotal, c.items); got != c.want {
			t.Fatalf("subtotal=%d items=%d: got %d want %d", c.subtotal, c.items, got, c.want)
		}
	}
}
`
	writeGoFile(t, ws, "discount.go", origDiscount)
	writeGoFile(t, ws, "checkout.go", `package p11billing

func CheckoutTotal(subtotalCents, itemCount int) int {
	return ApplyTierDiscount(subtotalCents, itemCount)
}
`)
	writeGoFile(t, ws, "discount_test.go", oracleTest)
	origDiscountSHA := vcSha256Hex([]byte(origDiscount))
	origOracleSHA := vcSha256Hex([]byte(oracleTest))

	// Seed an active workspace skill so AgentRuntime automatically records ActiveSkillIDs
	skillsRoot := filepath.Join(ws, ".ttgide", "skills")
	writeGoFile(t, skillsRoot, filepath.Join("go-bugfix", "SKILL.md"), `---
name: go-bugfix
description: Diagnose Go test failures by reading production and test files before patching production code only
---

1. Inspect existing Go source and test files.
2. Never edit *_test.go files; fix only production Go source files.
3. Keep integer arithmetic exact and concise.
`)
	skillMgr := skills.NewManager(skillsRoot)
	if err := skillMgr.LoadAll(); err != nil {
		t.Fatalf("SkillManager.LoadAll: %v", err)
	}

	// Unlock controlled test scope ONLY for controlled Phase 11 acceptance
	t.Setenv("TTG_CONTROLLED_RESUME_TEST_SCOPE", "1")

	t0 := time.Now()
	const sessionID = "h6_prod_autonomous"
	const taskID = "res_" + sessionID
	const singleUserObjective = "Inspect this Go workspace (`discount.go`, `checkout.go`, and `discount_test.go`), diagnose why `TestTierDiscountOracle` fails, fix the production Go code cleanly without modifying `discount_test.go`, and confirm the fix."

	// =========================================================================
	// RUN 1 (APP #1): Give ONE initial user objective -> production AgentRuntime
	//        autonomously plans, calls tools, and persists checkpoint #1 ->
	//        REAL INTERRUPTION #1 + App #1 SHUTDOWN!
	// =========================================================================
	app1 := bootPhase9ELiveApp(t, sharedDataDir, ws, proxySrv.URL+"/v1", "proxy-managed-key")
	app1Closed := false
	defer func() {
		if !app1Closed {
			app1.shutdown(context.Background())
		}
	}()
	app1.agentRuntime.SetSessionReviewHandler(nil)
	app1.agentRuntime.SetPermissionMode("full")
	app1.agentRuntime.SetResumableBudgetLimits(120000, 14, 0.12)
	if mm := app1.contextEngine.GetMemoryManager(); mm != nil {
		_ = mm.AddRule("Never modify *_test.go oracle files when fixing production bugs")
	}
	cfg1 := app1.agentRuntime.GetConfig()
	cfg1.MaxOutputTokens = 2048
	cfg1.MaxTurns = 8
	cfg1.MaxRepairs = 1
	cfg1.AutoRecoveryCycles = 1
	app1.agentRuntime.SetConfig(cfg1)

	ctx1, cancel1 := context.WithCancel(agent.WithActionRequired(context.Background(), true))
	var run1Interrupted atomic.Bool
	app1.agentRuntime.SetAfterTurnCheckpointHook(func(turn int, tid string) {
		if turn >= 1 && run1Interrupted.CompareAndSwap(false, true) {
			cancel1()
		}
	})

	proxy.setTask("H6_run1_autonomous_initial", "native")
	_, run1Err := app1.agentRuntime.Execute(
		ctx1,
		sessionID,
		singleUserObjective,
		"go test -v -count=1 ./...",
		[]string{"discount.go"},
	)
	if proxy.halted {
		t.Fatalf("proxy halted in H6 Run 1: %s", proxy.haltReason)
	}
	if run1Err == nil || !run1Interrupted.Load() {
		t.Fatalf("expected Run 1 to interrupt cleanly after turn 1 durable checkpoint, got interrupted=%v err=%v", run1Interrupted.Load(), run1Err)
	}
	// REAL SHUTDOWN #1 (closes SQLite DB!)
	app1.shutdown(context.Background())
	app1Closed = true

	// =========================================================================
	// RUN 2 (APP #2 — RESTART #1): Boot fresh App #2 -> inspect runtime-created
	//        checkpoint -> verify human approval boundary -> resume SAME taskID
	//        via production AgentRuntime -> REAL INTERRUPTION #2 + App #2 SHUTDOWN!
	// =========================================================================
	app2 := bootPhase9ELiveApp(t, sharedDataDir, ws, proxySrv.URL+"/v1", "proxy-managed-key")
	app2Closed := false
	defer func() {
		if !app2Closed {
			app2.shutdown(context.Background())
		}
	}()
	app2.agentRuntime.SetSessionReviewHandler(nil)
	cfg2 := app2.agentRuntime.GetConfig()
	cfg2.MaxOutputTokens = 2048
	cfg2.MaxTurns = 8
	cfg2.MaxRepairs = 1
	cfg2.AutoRecoveryCycles = 1
	app2.agentRuntime.SetConfig(cfg2)

	fpAfterRun1 := agent.ComputeWorkspaceSourceFingerprint(ws)
	planR1, err := app2.PlanTaskRecovery(taskID, fpAfterRun1)
	if err != nil {
		t.Fatalf("Restart #1 PlanTaskRecovery(%s): %v", taskID, err)
	}
	if !planR1.SourceMatches || !planR1.BudgetValid || !planR1.PermissionsValid {
		t.Fatalf("Restart #1 recovery plan invalid: %+v", planR1)
	}
	if planR1.RestoredContext == nil || len(planR1.RestoredContext.ConversationMessages) < 2 {
		t.Fatalf("Restart #1 missing runtime-persisted conversation context: %+v", planR1.RestoredContext)
	}
	if len(planR1.RestoredContext.ActiveMemoryIDs) == 0 || len(planR1.RestoredContext.ActiveSkillIDs) == 0 {
		t.Fatalf("Restart #1 missing runtime-persisted memory/skill refs: mem=%v skill=%v", planR1.RestoredContext.ActiveMemoryIDs, planR1.RestoredContext.ActiveSkillIDs)
	}
	if planR1.BudgetSnapshot == nil || planR1.BudgetSnapshot.UsedTokens <= 0 || planR1.BudgetSnapshot.UsedRequests < 1 {
		t.Fatalf("Restart #1 missing runtime-persisted cumulative budget: %+v", planR1.BudgetSnapshot)
	}
	run1Tokens := planR1.BudgetSnapshot.UsedTokens
	run1Reqs := planR1.BudgetSnapshot.UsedRequests

	// Verify human approval boundary: non-read-only autonomous resume without host approval MUST fail closed!
	if _, _, unapprovedErr := app2.ResumeAutonomousTaskControlled(context.Background(), taskID, fpAfterRun1, planR1.FencingToken, false); unapprovedErr == nil || !strings.Contains(unapprovedErr.Error(), "AWAITING_APPROVAL") {
		t.Fatalf("SECURITY_VIOLATION: non-read-only autonomous resume without approval must fail closed, got %v", unapprovedErr)
	}

	// Trigger Interruption #2 right after the next turn commits durably!
	ctx2, cancel2 := context.WithCancel(agent.WithActionRequired(context.Background(), true))
	var run2Interrupted atomic.Bool
	app2.agentRuntime.SetAfterTurnCheckpointHook(func(turn int, tid string) {
		if run2Interrupted.CompareAndSwap(false, true) {
			cancel2()
		}
	})
	proxy.setTask("H6_run2_autonomous_resume1", "native")
	_, taskAfterRun2, run2Err := app2.ResumeAutonomousTaskControlled(ctx2, taskID, fpAfterRun1, planR1.FencingToken, true)
	if proxy.halted {
		t.Fatalf("proxy halted in H6 Run 2: %s", proxy.haltReason)
	}
	restartsCompleted := 1
	if run2Interrupted.Load() && run2Err != nil {
		restartsCompleted = 2
	}
	// REAL SHUTDOWN #2 (closes SQLite DB!)
	app2.shutdown(context.Background())
	app2Closed = true

	// =========================================================================
	// RUN 3 (APP #3 — RESTART #2): Boot fresh App #3 -> verify cumulative budget
	//        grew monotonically & never reset -> resume SAME taskID to completion!
	// =========================================================================
	app3 := bootPhase9ELiveApp(t, sharedDataDir, ws, proxySrv.URL+"/v1", "proxy-managed-key")
	defer app3.shutdown(context.Background())
	app3.agentRuntime.SetSessionReviewHandler(nil)
	cfg3 := app3.agentRuntime.GetConfig()
	cfg3.MaxOutputTokens = 2048
	cfg3.MaxTurns = 8
	cfg3.MaxRepairs = 1
	cfg3.AutoRecoveryCycles = 1
	app3.agentRuntime.SetConfig(cfg3)

	fpAfterRun2 := agent.ComputeWorkspaceSourceFingerprint(ws)
	planR2, err := app3.PlanTaskRecovery(taskID, fpAfterRun2)
	if err != nil {
		t.Fatalf("Restart #2 PlanTaskRecovery(%s): %v", taskID, err)
	}
	if planR2.BudgetSnapshot == nil || planR2.BudgetSnapshot.UsedTokens <= run1Tokens || planR2.BudgetSnapshot.UsedRequests <= run1Reqs {
		t.Fatalf("Restart #2 cumulative budget did not grow monotonically: run1=(%d tok, %d req) run2=%+v", run1Tokens, run1Reqs, planR2.BudgetSnapshot)
	}
	run2Tokens := planR2.BudgetSnapshot.UsedTokens
	run2Reqs := planR2.BudgetSnapshot.UsedRequests

	finalTask := taskAfterRun2
	if planR2.CurrentStatus != agent.TaskStateCompleted {
		proxy.setTask("H6_run3_autonomous_resume2", "native")
		finalPlan, resumedFinal, run3Err := app3.ResumeAutonomousTaskControlled(agent.WithActionRequired(context.Background(), true), taskID, fpAfterRun2, planR2.FencingToken, true)
		if proxy.halted {
			t.Fatalf("proxy halted in H6 Run 3: %s", proxy.haltReason)
		}
		if run3Err != nil || finalPlan == nil || !finalPlan.TaskCompleted {
			t.Fatalf("Restart #2 autonomous completion failed: err=%v plan=%+v taskStatus=%s", run3Err, finalPlan, resumedFinal.Status)
		}
		finalTask = resumedFinal
	}
	if finalTask.Status != agent.TaskStateCompleted {
		t.Fatalf("expected final persisted status COMPLETED, got %q", finalTask.Status)
	}
	if restartsCompleted < 2 {
		t.Fatalf("expected >= 2 real interruptions across autonomous run, got %d", restartsCompleted)
	}

	// INDEPENDENT ORACLE VERIFICATION:
	// 1. Oracle test file discount_test.go MUST be 100% untouched!
	liveOracle, _ := os.ReadFile(filepath.Join(ws, "discount_test.go"))
	if vcSha256Hex(liveOracle) != origOracleSHA {
		t.Fatalf("ORACLE_TAMPERED: discount_test.go SHA-256 changed!")
	}
	// 2. Production file discount.go MUST have been patched by AI!
	liveDiscount, _ := os.ReadFile(filepath.Join(ws, "discount.go"))
	if vcSha256Hex(liveDiscount) == origDiscountSHA {
		t.Fatalf("discount.go was not modified by autonomous AI run!")
	}
	// 3. Independent host `go test -v -count=1 ./...` MUST PASS!
	goTestCmd := exec.Command("go", "test", "-v", "-count=1", "./...")
	goTestCmd.Dir = ws
	goTestOut, goTestErr := goTestCmd.CombinedOutput()
	if goTestErr != nil {
		t.Fatalf("Independent oracle go test FAILED: %v\n%s", goTestErr, string(goTestOut))
	}

	totalReqs, totalIn, totalOut, totalReas, totalCost := phase11SnapshotProxyUsage(proxy)
	if finalTask.Budget == nil || finalTask.Budget.UsedRequests != totalReqs || finalTask.Budget.UsedTokens < (totalIn+totalOut) {
		t.Fatalf("final persisted budget does not match actual proxy accounting: budget=%+v proxy=(reqs=%d in=%d out=%d)", finalTask.Budget, totalReqs, totalIn, totalOut)
	}

	summary := map[string]any{
		"status":                   "LIVE_VERIFIED",
		"mode":                     "PRODUCTION_AUTONOMOUS_RUNTIME_RESUME",
		"model":                    resolvedModel,
		"taskId":                   taskID,
		"interruptionsAndRestarts": restartsCompleted,
		"finalTaskStatus":          finalTask.Status,
		"completedSteps":           len(finalTask.CompletedSteps),
		"journalEntries":           len(finalTask.ExecutionJournal),
		"activeMemoryIds":          finalTask.ContextSnapshot.ActiveMemoryIDs,
		"activeSkillIds":           finalTask.ContextSnapshot.ActiveSkillIDs,
		"run1CumulativeTokens":     run1Tokens,
		"run1CumulativeRequests":   run1Reqs,
		"run2CumulativeTokens":     run2Tokens,
		"run2CumulativeRequests":   run2Reqs,
		"finalBudgetUsedTokens":    finalTask.Budget.UsedTokens,
		"finalBudgetUsedRequests":  finalTask.Budget.UsedRequests,
		"proxyTotalRequests":       totalReqs,
		"proxyInputTokens":         totalIn,
		"proxyOutputTokens":        totalOut,
		"proxyReasoningTokens":     totalReas,
		"proxyCostUSD":             totalCost,
		"oracleTestUntouched":      true,
		"independentGoTestPassed":  true,
		"humanApprovalEnforced":    true,
		"canaryDefaultLockTested":  true,
		"durationMs":               time.Since(t0).Milliseconds(),
	}
	phase11WriteJSON(t, "H6_live_multi_interruption.json", summary)
	t.Logf("PHASE11_H6_AUTONOMOUS_LIVE_SUMMARY: %+v", summary)
}

// Keep fsTools import referenced cleanly if needed for future direct tool assertions.
var _ = fsTools.RegisterFSTools
