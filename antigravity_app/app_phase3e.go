package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"ttgide/internal/agent"
	"ttgide/internal/capabilities"
	fsTool "ttgide/internal/capabilities/tools/fs"
	"ttgide/internal/checkpoint"
	tfContext "ttgide/internal/context"
	"ttgide/internal/experiments"
	"ttgide/internal/skills"
)

// appResumableStore delegates CASResumableStore operations through App.databaseForGeneration
// so no AgentRuntime ever retains a pointer to a closed SQLite DB after workspace switches.
type appResumableStore struct {
	app       *App
	gen       uint64
	workspace string
}

func (s appResumableStore) withStore(fn func(st *agent.SQLiteResumableStore) error) error {
	db, release, err := s.app.databaseForGeneration(s.gen, s.workspace)
	if err != nil {
		return err
	}
	defer release()
	st, err := agent.NewSQLiteResumableStore(db.Conn())
	if err != nil {
		return err
	}
	return fn(st)
}

func (s appResumableStore) SaveTask(task agent.ResumableTask) error {
	return s.withStore(func(st *agent.SQLiteResumableStore) error { return st.SaveTask(task) })
}

func (s appResumableStore) GetTask(taskID string) (agent.ResumableTask, error) {
	var out agent.ResumableTask
	err := s.withStore(func(st *agent.SQLiteResumableStore) error {
		var gErr error
		out, gErr = st.GetTask(taskID)
		return gErr
	})
	return out, err
}

func (s appResumableStore) ListTasks() ([]agent.ResumableTask, error) {
	var out []agent.ResumableTask
	err := s.withStore(func(st *agent.SQLiteResumableStore) error {
		var lErr error
		out, lErr = st.ListTasks()
		return lErr
	})
	return out, err
}

func (s appResumableStore) SaveTaskCAS(task agent.ResumableTask, expectedFencingToken uint64) error {
	return s.withStore(func(st *agent.SQLiteResumableStore) error { return st.SaveTaskCAS(task, expectedFencingToken) })
}

func (s appResumableStore) VerifyLeaseOwner(taskID string, expectedFencingToken uint64, expectedPID int, expectedInstanceID string) error {
	return s.withStore(func(st *agent.SQLiteResumableStore) error {
		return st.VerifyLeaseOwner(taskID, expectedFencingToken, expectedPID, expectedInstanceID)
	})
}

// appLearningStore delegates LearningStore operations through App.databaseForGeneration
// so ContextEngine never retains a pointer to a closed SQLite DB after workspace switches.
type appLearningStore struct {
	app       *App
	gen       uint64
	workspace string
}

func (s appLearningStore) withStore(fn func(st *tfContext.SQLiteLearningStore) error) error {
	db, release, err := s.app.databaseForGeneration(s.gen, s.workspace)
	if err != nil {
		return err
	}
	defer release()
	st, err := tfContext.NewSQLiteLearningStore(db.Conn())
	if err != nil {
		return err
	}
	return fn(st)
}

func (s appLearningStore) SaveLearning(rec tfContext.LearningRecord) error {
	return s.withStore(func(st *tfContext.SQLiteLearningStore) error { return st.SaveLearning(rec) })
}

func (s appLearningStore) GetLearning(id string) (tfContext.LearningRecord, error) {
	var out tfContext.LearningRecord
	err := s.withStore(func(st *tfContext.SQLiteLearningStore) error {
		var gErr error
		out, gErr = st.GetLearning(id)
		return gErr
	})
	return out, err
}

func (s appLearningStore) ListLearnings(workspace string) ([]tfContext.LearningRecord, error) {
	var out []tfContext.LearningRecord
	err := s.withStore(func(st *tfContext.SQLiteLearningStore) error {
		var lErr error
		out, lErr = st.ListLearnings(workspace)
		return lErr
	})
	return out, err
}

// attachWorkspaceLearningAndResumable wires generation-bound LearningManager and ResumableManager
// into production ContextEngine and AgentRuntime instances (IDE, Vibe, Assistant, delegated runs).
func (a *App) attachWorkspaceLearningAndResumable(ctxEng *tfContext.Engine, rt *agent.AgentRuntime, memMgr *tfContext.MemoryManager, gen uint64, ws string) {
	if a == nil || strings.TrimSpace(ws) == "" {
		return
	}
	if ctxEng != nil {
		if memMgr == nil {
			memMgr = a.memManager
		}
		lm := tfContext.NewLearningManager(appLearningStore{app: a, gen: gen, workspace: ws}, memMgr)
		ctxEng.SetLearningManager(lm)
	}
	if rt != nil {
		rm := agent.NewResumableManager(appResumableStore{app: a, gen: gen, workspace: ws})
		rt.SetResumableManager(rm)
	}
}

func (a *App) resumableManager() (*agent.ResumableManager, func(), error) {
	db, release, err := a.database()
	if err != nil {
		return nil, nil, err
	}
	store, err := agent.NewSQLiteResumableStore(db.Conn())
	if err != nil {
		release()
		return nil, nil, err
	}
	return agent.NewResumableManager(store), release, nil
}

func (a *App) learningManagerForGeneration(expectedGen uint64, expectedWorkspace string) (*tfContext.LearningManager, func(), error) {
	db, release, err := a.databaseForGeneration(expectedGen, expectedWorkspace)
	if err != nil {
		return nil, nil, err
	}
	store, err := tfContext.NewSQLiteLearningStore(db.Conn())
	if err != nil {
		release()
		return nil, nil, err
	}
	return tfContext.NewLearningManager(store, a.memManager), release, nil
}

func (a *App) learningManager() (*tfContext.LearningManager, func(), error) {
	return a.learningManagerForGeneration(0, "")
}

// ListResumableTasks returns persisted checkpointed tasks for the active workspace.
func (a *App) ListResumableTasks() ([]agent.ResumableTask, error) {
	db, release, err := a.database()
	if err != nil {
		return nil, err
	}
	defer release()
	store, err := agent.NewSQLiteResumableStore(db.Conn())
	if err != nil {
		return nil, err
	}
	return store.ListTasks()
}

// PlanTaskRecovery reconciles a persisted task against WAL/receipts and returns a reviewable plan.
func (a *App) PlanTaskRecovery(taskID, currentSourceFingerprint string) (agent.ResumePlan, error) {
	rm, release, err := a.resumableManager()
	if err != nil {
		return agent.ResumePlan{}, err
	}
	defer release()
	plan, _, err := rm.PlanRecovery(taskID, currentSourceFingerprint, time.Now().UTC())
	return plan, err
}

// CancelResumableTask cancels a persisted task so future resume attempts fail closed.
// Note: Cancellation stops future dispatches and blocks resume, but does not guarantee an
// already-dispatched un-fenced external side effect did not occur.
func (a *App) CancelResumableTask(taskID string) (agent.ResumableTask, error) {
	rm, release, err := a.resumableManager()
	if err != nil {
		return agent.ResumableTask{}, err
	}
	defer release()
	return rm.CancelTask(taskID)
}

// PauseResumableTask transitions a persisted task to PAUSED via atomic CAS fencing while
// preserving ContextSnapshot, PermissionScope, and cumulative Budget untouched.
func (a *App) PauseResumableTask(taskID, reason string) (agent.ResumableTask, error) {
	rm, release, err := a.resumableManager()
	if err != nil {
		return agent.ResumableTask{}, err
	}
	defer release()
	return rm.PauseTask(taskID, reason)
}

// ReconcileCrashedResumableLease performs explicit host-driven reconciliation of a crashed
// RESUMING lease after verifying the prior OS process is dead. Never runs on TTL alone.
func (a *App) ReconcileCrashedResumableLease(taskID string, confirmPriorProcessDead bool) (agent.ResumableTask, error) {
	rm, release, err := a.resumableManager()
	if err != nil {
		return agent.ResumableTask{}, err
	}
	defer release()
	return rm.ReconcileResumingLease(taskID, confirmPriorProcessDead)
}

// ResumeTaskSafe executes only proven-safe idempotent/reconciled resume steps via a host-minted
// single-use ResumeApprovalGrant. Frontend callers cannot pass a boolean approval flag and
// cannot bypass UNKNOWN_OUTCOME, stale source, workspace generation drift, expired/revoked
// permissions, exhausted budget, or active cross-process leases.
func (a *App) ResumeTaskSafe(taskID, expectedSourceFingerprint string, expectedFencingToken uint64) (agent.ResumableTask, error) {
	// Phase 11 Controlled Gate: ResumeTaskSafe remains LOCKED under TTG_LIVE_CANARY=1 by default
	// (never unrestricted production resume), and unlocks ONLY inside explicit controlled test scope.
	if strings.TrimSpace(os.Getenv("TTG_LIVE_CANARY")) == "1" && strings.TrimSpace(os.Getenv("TTG_CONTROLLED_RESUME_TEST_SCOPE")) != "1" {
		return agent.ResumableTask{}, fmt.Errorf("RESUME_TASK_SAFE_LOCKED_IN_LIVE_CANARY: ResumeTaskSafe is disabled during live canary acceptance")
	}
	ws := a.activeWorkspace()
	gen := a.currentWorkspaceGeneration()
	// Task 2: Never trust a frontend-supplied source fingerprint alone; compute actual workspace source identity on host!
	actualSourceFP := agent.ComputeWorkspaceSourceFingerprint(ws)
	if strings.TrimSpace(expectedSourceFingerprint) == "" || (actualSourceFP != "" && expectedSourceFingerprint != actualSourceFP) {
		return agent.ResumableTask{}, fmt.Errorf("SOURCE_FINGERPRINT_MISMATCH: host workspace source (%s) does not match requested fingerprint (%s)", actualSourceFP, expectedSourceFingerprint)
	}
	rm, release, err := a.resumableManager()
	if err != nil {
		return agent.ResumableTask{}, err
	}
	release = sync.OnceFunc(release)
	defer release()
	now := time.Now().UTC()
	plan, existingTask, err := rm.PlanRecovery(taskID, actualSourceFP, now)
	if err != nil {
		return agent.ResumableTask{}, err
	}
	if existingTask.WorkspaceGeneration > 0 && gen > 0 && existingTask.WorkspaceGeneration != gen {
		return existingTask, fmt.Errorf("WORKSPACE_GENERATION_MISMATCH: task bound to generation %d, current workspace generation is %d", existingTask.WorkspaceGeneration, gen)
	}
	if !plan.BudgetValid {
		return existingTask, fmt.Errorf("BUDGET_EXHAUSTED: cumulative task budget exhausted; budget is never reset on resume")
	}
	if !plan.PermissionsValid || !plan.AuthorityValid {
		return existingTask, fmt.Errorf("BLOCKED_EXPIRED_AUTHORITY: task permission scope or approval revoked/expired")
	}
	grant, err := rm.AuthorizeLocalTaskResume(taskID, actualSourceFP, expectedFencingToken, now)
	if err != nil {
		return agent.ResumableTask{}, err
	}
	pinnedScope := existingTask.PermissionScope
	ctx := a.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	if existingTask.ContextSnapshot != nil && existingTask.ContextSnapshot.NativeSeq > 0 {
		if pinnedScope == nil || pinnedScope.PermissionMode != "read-only" {
			return existingTask, fmt.Errorf("native safe resume requires a read-only checkpoint")
		}
		rt := a.currentAgentRuntime()
		if rt == nil || a.currentWorkspaceGeneration() != gen {
			return existingTask, fmt.Errorf("workspace runtime unavailable for native resume")
		}
		release()
		a.beginAgentRun(existingTask.SessionID)
		defer a.endAgentRun(existingTask.SessionID)
		_, resumed, err := rt.ResumeGrantedCheckpoint(ctx, taskID, actualSourceFP, grant, rt.GetConfig())
		return resumed, err
	}
	safeRunner := func(runCtx context.Context, step agent.TaskStep) (agent.ExecutionReceipt, error) {
		if a.currentWorkspaceGeneration() != gen {
			return agent.ExecutionReceipt{
				Operation: &capabilities.OperationExecutionMeta{TaskID: taskID, OperationID: step.OperationID},
				ToolID:    step.Tool,
				Outcome:   capabilities.OutcomeFailed,
				Error:     "WORKSPACE_GENERATION_CHANGED",
			}, fmt.Errorf("WORKSPACE_GENERATION_CHANGED: workspace switched during resume of %s", step.ID)
		}
		if authErr := pinnedScope.AuthorizeStep(a.capManager, ws, step); authErr != nil {
			return agent.ExecutionReceipt{
				Operation: &capabilities.OperationExecutionMeta{TaskID: taskID, OperationID: step.OperationID},
				ToolID:    step.Tool,
				Outcome:   capabilities.OutcomeFailed,
				Error:     authErr.Error(),
			}, authErr
		}
		if !step.Idempotent || step.HasExternalEffect {
			return agent.ExecutionReceipt{
				Operation: &capabilities.OperationExecutionMeta{TaskID: taskID, OperationID: step.OperationID},
				ToolID:    step.Tool,
				Outcome:   capabilities.OutcomeFailed,
				Error:     "NON_IDEMPOTENT_STEP_BLOCKED_IN_SAFE_RESUME",
			}, fmt.Errorf("NON_IDEMPOTENT_STEP_BLOCKED_IN_SAFE_RESUME: %s", step.ID)
		}
		if a.capManager == nil || strings.TrimSpace(step.Tool) == "" {
			return agent.ExecutionReceipt{
				Operation: &capabilities.OperationExecutionMeta{TaskID: taskID, OperationID: step.OperationID},
				ToolID:    step.Tool,
				Outcome:   capabilities.OutcomeFailed,
				Error:     "RESUME_TOOL_EXECUTION_UNAVAILABLE",
			}, fmt.Errorf("RESUME_TOOL_EXECUTION_UNAVAILABLE: %s", step.ID)
		}
		// BLK-03: Never pass fabricated empty map[string]any{} when validated step arguments are absent.
		if step.Arguments == nil {
			return agent.ExecutionReceipt{
				Operation: &capabilities.OperationExecutionMeta{TaskID: taskID, OperationID: step.OperationID},
				ToolID:    step.Tool,
				Outcome:   capabilities.OutcomeFailed,
				Error:     "MISSING_VALIDATED_STEP_ARGUMENTS",
			}, fmt.Errorf("MISSING_VALIDATED_STEP_ARGUMENTS: step %s (%s) lacks persisted validated arguments", step.ID, step.Tool)
		}
		evCtx, evSink := capabilities.WithToolEvidenceSink(runCtx)
		_, execErr := a.capManager.Execute(evCtx, step.Tool, step.Arguments)
		if execErr != nil {
			return agent.ExecutionReceipt{
				Operation: &capabilities.OperationExecutionMeta{TaskID: taskID, OperationID: step.OperationID},
				ToolID:    step.Tool,
				Outcome:   capabilities.OutcomeFailed,
				Error:     execErr.Error(),
			}, execErr
		}
		// Task 2: Derive Verified strictly from real host ToolEvidence (or host-verified read target on disk for pure EffectRead tools) — NEVER from non-empty string output alone!
		ev := evSink.Snapshot()
		verified := len(ev.Files) > 0 ||
			(ev.Process != nil && ev.Process.Done && ev.Process.ExitCode != nil && *ev.Process.ExitCode == 0) ||
			ev.Schedule != nil ||
			ev.MemoryCandidate != nil
		if !verified {
			effects := capabilities.ResolveToolCallEffects(a.capManager, step.Tool, step.Arguments)
			pureRead := len(effects) > 0
			for _, eff := range effects {
				if eff != capabilities.EffectRead {
					pureRead = false
					break
				}
			}
			if pureRead {
				if rawPath, ok := step.Arguments["path"].(string); ok && strings.TrimSpace(rawPath) != "" {
					target := rawPath
					if !filepath.IsAbs(target) && ws != "" {
						target = filepath.Join(ws, target)
					}
					if _, statErr := os.Stat(target); statErr == nil {
						verified = true
					}
				} else {
					verified = true
				}
			}
		}
		if !verified {
			return agent.ExecutionReceipt{
				Operation: &capabilities.OperationExecutionMeta{TaskID: taskID, OperationID: step.OperationID},
				ToolID:    step.Tool,
				Outcome:   capabilities.OutcomeUnknown,
				Success:   false,
				Verified:  false,
				Error:     "RESUME_STEP_UNVERIFIED_NO_HOST_EVIDENCE",
			}, fmt.Errorf("RESUME_STEP_UNVERIFIED_NO_HOST_EVIDENCE: step %s produced no verifiable host ToolEvidence", step.ID)
		}
		return agent.ExecutionReceipt{
			Operation: &capabilities.OperationExecutionMeta{TaskID: taskID, OperationID: step.OperationID},
			ToolID:    step.Tool,
			Outcome:   capabilities.OutcomeCommitted,
			Success:   true,
			Verified:  true,
			Metadata:  map[string]string{"sourceFingerprint": actualSourceFP, "mode": "safe_idempotent_resume"},
		}, nil
	}
	resumed, _, err := rm.ResumeWithGrant(ctx, taskID, actualSourceFP, now, grant, safeRunner)
	return resumed, err
}

// ResumeAutonomousTaskControlled resumes an interrupted/paused AgentRuntime task through the
// canonical AgentRuntime recovery path (P11-04). Locked by default across BOTH production and
// TTG_LIVE_CANARY=1 (never unrestricted production resume); unlocks ONLY inside explicit
// controlled scope (TTG_CONTROLLED_RESUME_TEST_SCOPE=1) with host-verified source fingerprint,
// workspace generation, permission scope, cumulative budget continuity, and single-use host
// ResumeApprovalGrant.
func (a *App) ResumeAutonomousTaskControlled(ctx context.Context, taskID, expectedSourceFingerprint string, expectedFencingToken uint64, allowNonIdempotent bool) (*agent.Plan, agent.ResumableTask, error) {
	if strings.TrimSpace(os.Getenv("TTG_CONTROLLED_RESUME_TEST_SCOPE")) != "1" {
		if strings.TrimSpace(os.Getenv("TTG_LIVE_CANARY")) == "1" {
			return nil, agent.ResumableTask{}, fmt.Errorf("RESUME_TASK_SAFE_LOCKED_IN_LIVE_CANARY: autonomous resume is disabled outside controlled test scope")
		}
		return nil, agent.ResumableTask{}, fmt.Errorf("RESUME_AUTONOMOUS_LOCKED_OUTSIDE_CONTROLLED_SCOPE: unrestricted production autonomous resume is disabled")
	}
	ws := a.activeWorkspace()
	gen := a.currentWorkspaceGeneration()
	actualSourceFP := agent.ComputeWorkspaceSourceFingerprint(ws)
	if strings.TrimSpace(expectedSourceFingerprint) == "" || (actualSourceFP != "" && expectedSourceFingerprint != actualSourceFP) {
		return nil, agent.ResumableTask{}, fmt.Errorf("SOURCE_FINGERPRINT_MISMATCH: host workspace source (%s) does not match requested fingerprint (%s)", actualSourceFP, expectedSourceFingerprint)
	}
	rm, release, err := a.resumableManager()
	if err != nil {
		return nil, agent.ResumableTask{}, err
	}
	release = sync.OnceFunc(release)
	defer release()
	now := time.Now().UTC()
	plan, existingTask, err := rm.PlanRecovery(taskID, actualSourceFP, now)
	if err != nil {
		return nil, agent.ResumableTask{}, err
	}
	if existingTask.WorkspaceGeneration > 0 && gen > 0 && existingTask.WorkspaceGeneration != gen {
		return nil, existingTask, fmt.Errorf("WORKSPACE_GENERATION_MISMATCH: task bound to generation %d, current workspace generation is %d", existingTask.WorkspaceGeneration, gen)
	}
	if !plan.BudgetValid {
		return nil, existingTask, fmt.Errorf("BUDGET_EXHAUSTED: cumulative task budget exhausted; budget is never reset on resume")
	}
	if !plan.PermissionsValid || !plan.AuthorityValid {
		return nil, existingTask, fmt.Errorf("BLOCKED_EXPIRED_AUTHORITY: task permission scope or approval missing/revoked/expired")
	}
	var grant *agent.ResumeApprovalGrant
	if allowNonIdempotent {
		grant, err = rm.AuthorizeControlledNonIdempotentResume(taskID, actualSourceFP, expectedFencingToken, now)
	} else {
		grant, err = rm.AuthorizeLocalTaskResume(taskID, actualSourceFP, expectedFencingToken, now)
	}
	if err != nil {
		return nil, existingTask, err
	}
	rt := a.currentAgentRuntime()
	if rt == nil {
		return nil, existingTask, fmt.Errorf("AGENT_RUNTIME_UNAVAILABLE")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	release()
	a.beginAgentRun(existingTask.SessionID)
	defer a.endAgentRun(existingTask.SessionID)
	return rt.ResumeGrantedCheckpoint(ctx, taskID, actualSourceFP, grant, rt.GetConfig())
}

// ListVerifiedLearnings returns persisted learning records for the active workspace.
func (a *App) ListVerifiedLearnings() ([]tfContext.LearningRecord, error) {
	ws := a.activeWorkspace()
	db, release, err := a.databaseForGeneration(0, ws)
	if err != nil {
		return nil, err
	}
	defer release()
	store, err := tfContext.NewSQLiteLearningStore(db.Conn())
	if err != nil {
		return nil, err
	}
	return store.ListLearnings(ws)
}

// ReviewVerifiedLearning is a trusted desktop-host-only review binding (approve/revoke).
// It mints a single-use, content-hash-bound MemoryReviewGrant on the Go host; frontend callers
// cannot bypass grant verification or substitute candidate content.
func (a *App) ReviewVerifiedLearning(id, expectedContentHash, decision string) (tfContext.LearningRecord, error) {
	if decision != "approve" && decision != "revoke" {
		return tfContext.LearningRecord{}, fmt.Errorf("invalid decision")
	}
	lm, release, err := a.learningManager()
	if err != nil {
		return tfContext.LearningRecord{}, err
	}
	defer release()
	grant, err := lm.AuthorizeLocalLearningReview(id, expectedContentHash, decision)
	if err != nil {
		return tfContext.LearningRecord{}, err
	}
	return lm.ReviewLearning(id, expectedContentHash, decision, grant)
}

// RetrieveVerifiedLearnings retrieves bounded, provenance-labeled learnings for a query.
func (a *App) RetrieveVerifiedLearnings(query, currentSourceFingerprint string, maxTokens int) (tfContext.RetrievalResult, error) {
	ws := a.activeWorkspace()
	lm, release, err := a.learningManagerForGeneration(0, ws)
	if err != nil {
		return tfContext.RetrievalResult{}, err
	}
	defer release()
	return lm.RetrieveForTask(ws, query, currentSourceFingerprint, maxTokens)
}

var skillBindingTokenRe = regexp.MustCompile(`skill:([A-Za-z0-9][A-Za-z0-9_-]{0,63}):v([0-9]+):([a-f0-9]{64})`)

func (a *App) buildSkillEvidenceResolver(ws string) skills.SkillEvidenceResolver {
	// Optional Experiment Lab manager for resolving real persisted exp_... experiments.
	expMgr, expErr := a.controlledExperimentsForGeneration(0, ws)

	// Helper that acquires dbMu.RLock() ONLY for the SQLite lookup, never across disk/experiment I/O.
	lookupLearning := func(ref string) (tfContext.LearningRecord, error) {
		db, release, dbErr := a.databaseForGeneration(0, ws)
		if dbErr != nil || db == nil {
			return tfContext.LearningRecord{}, fmt.Errorf("learning store unavailable for ref %q: %v", ref, dbErr)
		}
		defer release()
		store, sErr := tfContext.NewSQLiteLearningStore(db.Conn())
		if sErr != nil {
			return tfContext.LearningRecord{}, sErr
		}
		return store.GetLearning(ref)
	}

	resolveExperiment := func(expID string) (skills.ResolvedSkillEvidence, error) {
		if expErr != nil || expMgr == nil {
			return skills.ResolvedSkillEvidence{}, fmt.Errorf("experiment manager unavailable: %v", expErr)
		}
		// Task 3: Always verify on-disk Checksum, Host HMAC Seal, RawLog SHA-256,
		// re-parsed go test -json events, and Decision consistency — checksum alone is NEVER proof of authenticity!
		exp, err := expMgr.VerifyExperimentAuthenticity(expID)
		if err != nil {
			return skills.ResolvedSkillEvidence{}, fmt.Errorf("experiment %q failed authenticity verification: %w", expID, err)
		}
		if exp.Canceled || exp.Status == "BLOCKED" {
			return skills.ResolvedSkillEvidence{}, fmt.Errorf("experiment %q status=%q canceled=%v", expID, exp.Status, exp.Canceled)
		}
		if strings.TrimSpace(exp.OracleDigest) == "" || strings.TrimSpace(exp.Checksum) == "" || strings.TrimSpace(exp.HostSeal) == "" {
			return skills.ResolvedSkillEvidence{}, fmt.Errorf("experiment %q lacks oracle_digest, checksum, or host_seal", expID)
		}
		// Parse host-persisted skill binding from checksummed experiment hypothesis: skill:<name>:v<N>:<sha256>
		m := skillBindingTokenRe.FindStringSubmatch(exp.Hypothesis)
		if len(m) != 4 {
			return skills.ResolvedSkillEvidence{}, fmt.Errorf("experiment %q hypothesis lacks structured skill:<name>:v<N>:<sha256> binding", expID)
		}
		verNum, pErr := strconv.Atoi(m[2])
		if pErr != nil || verNum <= 0 {
			return skills.ResolvedSkillEvidence{}, fmt.Errorf("experiment %q has invalid skill version %q", expID, m[2])
		}
		// Require a valid winning experiment decision before accepting experimental evidence.
		if (exp.Decision.Outcome != experiments.Better && exp.Decision.Outcome != experiments.Equivalent) || strings.TrimSpace(exp.Decision.Winner) == "" {
			return skills.ResolvedSkillEvidence{}, fmt.Errorf("experiment %q has no verified winning decision (outcome=%q winner=%q)", expID, exp.Decision.Outcome, exp.Decision.Winner)
		}
		winningArm := strings.TrimSpace(exp.Decision.Winner)
		winningCandidateMode := ""
		for _, v := range exp.Variants {
			if v.ID == winningArm {
				winningCandidateMode = v.CandidateMode
				break
			}
		}
		if winningCandidateMode == "" {
			return skills.ResolvedSkillEvidence{}, fmt.Errorf("experiment %q winning arm %q not found in variants", expID, winningArm)
		}

		// For non-fixture skill execution experiments, require pre-execution SkillVerification binding
		// matching workspace, skill identity, version, content SHA-256, and oracle identity!
		resolvedWorkspace := ws
		resolvedTaskID := ""
		if winningCandidateMode != experiments.DeterministicFixture {
			if exp.SkillVerification == nil {
				return skills.ResolvedSkillEvidence{}, fmt.Errorf("MISSING_SKILL_EXECUTION_BINDING: experiment %q lacks pre-execution skill_verification binding", expID)
			}
			sb := exp.SkillVerification
			if sb.SkillName != m[1] || sb.SkillVersion != verNum || sb.ContentSHA256 != m[3] {
				return skills.ResolvedSkillEvidence{}, fmt.Errorf("SKILL_EXECUTION_BINDING_MISMATCH: binding=(%s v%d %s) hypothesis=(%s v%d %s)", sb.SkillName, sb.SkillVersion, sb.ContentSHA256, m[1], verNum, m[3])
			}
			if sb.OracleIdentity != "" && sb.OracleIdentity != exp.OracleDigest {
				return skills.ResolvedSkillEvidence{}, fmt.Errorf("SKILL_ORACLE_BINDING_MISMATCH: binding=%q actual=%q", sb.OracleIdentity, exp.OracleDigest)
			}
			if !sameWorkspace(sb.WorkspaceRoot, ws) {
				return skills.ResolvedSkillEvidence{}, fmt.Errorf("EVIDENCE_WORKSPACE_MISMATCH: experiment %q bound to workspace %q, active workspace is %q", expID, sb.WorkspaceRoot, ws)
			}
			resolvedWorkspace = sb.WorkspaceRoot
			resolvedTaskID = sb.TaskID
		}

		// Inspect real executed Common Oracle trials strictly on the winning arm,
		// requiring ALL Oracle repetitions and ALL RequiredTests (including regression) to pass.
		requiredReps := exp.Oracle.Repetitions
		if requiredReps <= 0 {
			requiredReps = 1
		}
		passingWinningTrials := 0
		regressionPassedTrials := 0
		for _, tr := range exp.Trials {
			if tr.Arm != winningArm || tr.Outcome != experiments.ValidTrial {
				continue
			}
			if tr.CommonOracle != exp.OracleDigest || !tr.Receipt.Done || tr.Receipt.ExitCode == nil || *tr.Receipt.ExitCode != 0 {
				continue
			}
			if len(tr.Evidence) == 0 {
				continue
			}
			allReqPassed := len(exp.Oracle.RequiredTests) > 0
			hasRegressionPass := false
			for _, reqTest := range exp.Oracle.RequiredTests {
				res, exists := tr.Tests[reqTest]
				if !exists || !strings.EqualFold(strings.TrimSpace(res), "pass") {
					allReqPassed = false
					break
				}
				if strings.EqualFold(reqTest, "TestRegression") || strings.Contains(strings.ToLower(reqTest), "regression") {
					hasRegressionPass = true
				}
			}
			if !allReqPassed {
				continue
			}
			if tr.Receipt.Boundary == nil || !tr.Receipt.Boundary.Enforced || !tr.Receipt.Boundary.ExternalEffectsBlocked ||
				strings.TrimSpace(tr.Receipt.Boundary.Kind) == "" || tr.Receipt.Boundary.Kind == "unconstrained_host_process" {
				continue
			}
			passingWinningTrials++
			if hasRegressionPass {
				regressionPassedTrials++
			}
		}
		regStatus := "NOT_RUN"
		if regressionPassedTrials >= requiredReps {
			regStatus = "PASSED"
		}
		// Phase 08.1 Task 1: Never infer SkillUsageVerified=true merely because CandidateMode != DeterministicFixture.
		// Verify explicit skill usage evidence bound to the exact skill name, version, and content SHA-256
		// in the winning arm's trial evidence or mutation receipts.
		expectedSkillToken := fmt.Sprintf("skill:%s:v%d:%s", m[1], verNum, m[3])
		skillUsageVerified := false
		if winningCandidateMode != experiments.DeterministicFixture {
			for _, tr := range exp.Trials {
				if tr.Arm != winningArm || tr.Outcome != experiments.ValidTrial {
					continue
				}
				for _, evRec := range tr.Evidence {
					if evRec.ArtifactHashes[expectedSkillToken] == m[3] ||
						evRec.ArtifactHashes["skill:"+m[1]] == m[3] {
						skillUsageVerified = true
						break
					}
				}
				if skillUsageVerified {
					break
				}
			}
			if !skillUsageVerified {
				for _, mr := range exp.MutationReceipts {
					if mr.Success && mr.Verified &&
						mr.Metadata["skill_name"] == m[1] &&
						mr.Metadata["skill_version"] == strconv.Itoa(verNum) &&
						mr.Metadata["skill_sha256"] == m[3] {
						skillUsageVerified = true
						break
					}
				}
			}
		}
		verTier := skills.VerificationTierFixturePipeline
		realSkillVerified := winningCandidateMode == experiments.RealSkillExecutionMode &&
			exp.SkillVerification != nil &&
			exp.SkillVerification.ExecutionMode == experiments.RealSkillExecutionMode &&
			strings.TrimSpace(exp.SkillVerification.RuntimeModel) != "" &&
			strings.TrimSpace(exp.SkillVerification.RuntimeSessionID) != "" &&
			len(exp.SkillVerification.RuntimeReceiptRefs) > 0
		if realSkillVerified && skillUsageVerified {
			verTier = skills.VerificationTierExperimentallyVerified
		} else if winningCandidateMode == experiments.ScriptedFixtureMode || winningCandidateMode == experiments.DeterministicFixture {
			verTier = skills.VerificationTierFixturePipeline
		} else {
			verTier = ""
		}
		return skills.ResolvedSkillEvidence{
			EvidenceRef:            exp.ID,
			ExperimentID:           exp.ID,
			TaskID:                 resolvedTaskID,
			Workspace:              resolvedWorkspace,
			SkillName:              m[1],
			SkillVersion:           verNum,
			ContentSHA256:          m[3],
			OracleDigest:           exp.OracleDigest,
			OraclePassed:           passingWinningTrials >= requiredReps,
			RegressionChecked:      regStatus == "PASSED",
			RegressionStatus:       regStatus,
			VerificationTier:       verTier,
			SkillEffectiveness:     skills.SkillEffectivenessUnmeasured,
			CandidateExecutionPath: winningCandidateMode,
			SkillUsageVerified:     skillUsageVerified,
			RequiredRepetitions:    requiredReps,
			PassingRepetitions:     passingWinningTrials,
			VerifierSource:         "experiment_lab_common_oracle",
		}, nil
	}

	return func(ref string) (skills.ResolvedSkillEvidence, error) {
		if strings.HasPrefix(ref, "exp_") {
			return resolveExperiment(ref)
		}
		rec, gErr := lookupLearning(ref)
		if gErr != nil {
			return skills.ResolvedSkillEvidence{}, gErr
		}
		if rec.Status != tfContext.LearningVerifiedScoped && rec.Status != tfContext.LearningActiveReference {
			return skills.ResolvedSkillEvidence{}, fmt.Errorf("learning record %q status %q is not oracle-verified", ref, rec.Status)
		}
		if rec.ConfidenceCategory != tfContext.ConfidenceOracleVerified || rec.ReviewAuthority != "COMMON_ORACLE" {
			return skills.ResolvedSkillEvidence{}, fmt.Errorf("learning record %q lacks INDEPENDENT_ORACLE_VERIFIED authority", ref)
		}
		// Parse structured ApplicabilityScope binding: "skill:<name>:v<N>:<sha256>"
		parts := strings.Split(rec.ApplicabilityScope, ":")
		if len(parts) != 4 || parts[0] != "skill" || !strings.HasPrefix(parts[2], "v") {
			return skills.ResolvedSkillEvidence{}, fmt.Errorf("learning record %q scope %q is not bound to skill version/hash", ref, rec.ApplicabilityScope)
		}
		verNum, pErr := strconv.Atoi(strings.TrimPrefix(parts[2], "v"))
		if pErr != nil || verNum <= 0 {
			return skills.ResolvedSkillEvidence{}, fmt.Errorf("invalid skill version in scope %q", rec.ApplicabilityScope)
		}
		// Prerequisite B (Phase 8): NEVER accept literal string tokens (e.g. "regression:passed").
		// Resolve regression, repetitions, and verification tier strictly from a linked persisted experiment!
		regStatus := "NOT_RUN"
		linkedExpID := ""
		verTier := ""
		candPath := ""
		skillUsageVerified := false
		reqReps := 0
		passReps := 0
		for _, evRef := range rec.EvidenceRefs {
			trimmed := strings.TrimSpace(evRef)
			if strings.HasPrefix(trimmed, "exp_") && !strings.Contains(trimmed, "@") {
				expEv, eErr := resolveExperiment(trimmed)
				if eErr != nil {
					continue
				}
				// Verify Learning Record is bound to the exact same experiment, oracle digest, skill, version, and hash!
				if expEv.OracleDigest == rec.OracleDigest &&
					expEv.SkillName == parts[1] &&
					expEv.SkillVersion == verNum &&
					expEv.ContentSHA256 == parts[3] {
					linkedExpID = expEv.ExperimentID
					regStatus = expEv.RegressionStatus
					verTier = expEv.VerificationTier
					candPath = expEv.CandidateExecutionPath
					skillUsageVerified = expEv.SkillUsageVerified
					reqReps = expEv.RequiredRepetitions
					passReps = expEv.PassingRepetitions
					break
				}
			}
		}
		return skills.ResolvedSkillEvidence{
			EvidenceRef:            rec.ID,
			ExperimentID:           linkedExpID,
			Workspace:              rec.Workspace,
			TaskID:                 rec.TaskID,
			SkillName:              parts[1],
			SkillVersion:           verNum,
			ContentSHA256:          parts[3],
			OracleDigest:           rec.OracleDigest,
			OraclePassed:           !rec.NegativeResult && rec.OracleDigest != "" && linkedExpID != "" && passReps >= reqReps && reqReps > 0,
			RegressionChecked:      regStatus == "PASSED",
			RegressionStatus:       regStatus,
			VerificationTier:       verTier,
			SkillEffectiveness:     skills.SkillEffectivenessUnmeasured,
			CandidateExecutionPath: candPath,
			SkillUsageVerified:     skillUsageVerified,
			RequiredRepetitions:    reqReps,
			PassingRepetitions:     passReps,
			VerifierSource:         "verified_learning_common_oracle",
		}, nil
	}
}

// VerifyAndActivateSkill is the trusted Go host binding that resolves real experimental/oracle
// evidence from TTG's Experiment Lab (internal/experiments persisted experiment.json + Common Oracle
// trials) and/or SQLiteLearningStore, strictly bound to workspace, skill name, version, SKILL.md
// SHA-256, and actual regression verification status before activating a staged skill candidate.
func (a *App) VerifyAndActivateSkill(skillName, oracleDigest string, evidenceRefs []string) error {
	ws := a.activeWorkspace()
	curator := skills.NewCurator(filepath.Join(ws, ".ttgide", "skills"))
	resolver := a.buildSkillEvidenceResolver(ws)
	return curator.VerifyAndActivate(skillName, skills.SkillVerificationReport{
		Passed:       true,
		OracleDigest: oracleDigest,
		EvidenceRefs: evidenceRefs,
	}, resolver)
}

// ApproveAndActivateSkill is the trusted Go host binding that combines explicit single-use
// MemoryReviewGrant approval, SKILL.md content-hash binding, optimistic CAS revision checking,
// and independent Common Oracle verification before activating a staged skill candidate.
func (a *App) ApproveAndActivateSkill(skillName, expectedContentSHA256, oracleDigest string, evidenceRefs []string, expectedRevision int64) error {
	ws := a.activeWorkspace()
	skillName = strings.TrimSpace(skillName)
	expectedContentSHA256 = strings.TrimSpace(expectedContentSHA256)
	if skillName == "" || expectedContentSHA256 == "" {
		return fmt.Errorf("INVALID_SKILL_APPROVAL_INPUT: skill_name and expected_content_sha256 are required")
	}
	if a.memManager == nil {
		return fmt.Errorf("MEMORY_MANAGER_UNAVAILABLE")
	}
	curator := skills.NewCurator(filepath.Join(ws, ".ttgide", "skills"))
	_, currentRev, currentHash, currentState, exists := curator.SkillMetadataWithRevision(skillName)
	if !exists {
		return fmt.Errorf("skill %q not found in curator state", skillName)
	}
	if currentState == skills.SkillStateActive {
		return fmt.Errorf("SKILL_ALREADY_ACTIVE: skill %q is already active at revision %d", skillName, currentRev)
	}
	if expectedRevision <= 0 || currentRev != expectedRevision {
		return fmt.Errorf("SKILL_CAS_CONFLICT: skill %q revision mismatch (expected=%d actual=%d)", skillName, expectedRevision, currentRev)
	}
	if currentHash == "" || currentHash != expectedContentSHA256 {
		return fmt.Errorf("SKILL_CONTENT_HASH_MISMATCH: expected=%s staged=%s", expectedContentSHA256, currentHash)
	}
	grant, err := a.memManager.AuthorizeLocalSkillActivation(skillName, expectedContentSHA256)
	if err != nil {
		return err
	}
	resolver := a.buildSkillEvidenceResolver(ws)
	if err := curator.VerifyAndActivateCAS(skillName, expectedRevision, skills.SkillVerificationReport{
		Passed:       true,
		OracleDigest: oracleDigest,
		EvidenceRefs: evidenceRefs,
	}, resolver); err != nil {
		grant.Revoke()
		return err
	}
	if err := a.memManager.ConsumeSkillActivationGrant(skillName, expectedContentSHA256, grant); err != nil {
		return err
	}
	return nil
}

// RunRealSkillVerification executes a staged skill candidate inside an isolated Experiment Lab
// worktree using the canonical production AgentRuntime (no hardcoded keyword-matching executor),
// strictly bounded by HostTaskGrant and isolated filesystem tools, then evaluates the resulting
// code against the independent Common Oracle (`go test -json`) and seals experiment.json with HostSeal.
func (a *App) RunRealSkillVerification(ctx context.Context, fixtureKind, skillName, taskID string) (experiments.Experiment, error) {
	ws := a.activeWorkspace()
	if strings.TrimSpace(ws) == "" {
		return experiments.Experiment{}, fmt.Errorf("NO_ACTIVE_WORKSPACE")
	}
	if a.agentRuntime == nil {
		return experiments.Experiment{}, fmt.Errorf("AGENT_RUNTIME_UNAVAILABLE")
	}
	skillName = strings.TrimSpace(skillName)
	taskID = strings.TrimSpace(taskID)
	skillsDir := filepath.Join(ws, ".ttgide", "skills")
	cur := skills.NewCurator(skillsDir)
	ver, _, contentSHA, _, exists := cur.SkillMetadataWithRevision(skillName)
	if !exists || ver <= 0 || contentSHA == "" {
		return experiments.Experiment{}, fmt.Errorf("SKILL_CANDIDATE_NOT_FOUND: %q", skillName)
	}
	expMgr, err := a.controlledExperimentsForGeneration(0, ws)
	if err != nil {
		return experiments.Experiment{}, err
	}
	baseCfg := a.agentRuntime.GetConfig()
	if strings.TrimSpace(baseCfg.Model) == "" {
		return experiments.Experiment{}, fmt.Errorf("AGENT_MODEL_UNCONFIGURED")
	}

	binding := experiments.SkillExecutionBinding{
		SkillName:           skillName,
		SkillVersion:        ver,
		ContentSHA256:       contentSHA,
		WorkspaceRoot:       ws,
		WorkspaceGeneration: a.currentWorkspaceGeneration(),
		TaskID:              taskID,
		ExecutionBoundary:   "isolated_experiment_worktree_agent_runtime",
		SkillFilePath:       filepath.Join(skillsDir, skillName, "SKILL.md"),
	}

	executor := func(runCtx context.Context, armRoot, loadedSkillContent string) (experiments.SkillCandidateResult, error) {
		targetPath := filepath.Join(armRoot, "impl.go")
		origBytes, rErr := os.ReadFile(targetPath)
		if rErr != nil {
			return experiments.SkillCandidateResult{}, fmt.Errorf("read baseline impl.go: %w", rErr)
		}

		// Reuse canonical AgentRuntime & capabilities.Manager strictly sandboxed to isolated armRoot.
		cm := capabilities.NewManager()
		fsTool.RegisterFSTools(cm, armRoot)
		ce := tfContext.NewEngine(armRoot, nil)
		rt := agent.NewAgentRuntime(ce, cm, checkpoint.NewManager(armRoot), nil)
		rt.SetSessionReviewHandler(nil)

		tmpSessDir, tmpErr := os.MkdirTemp("", "ttg_skill_verify_sess_")
		if tmpErr != nil {
			return experiments.SkillCandidateResult{}, fmt.Errorf("create isolated verify session dir: %w", tmpErr)
		}
		defer os.RemoveAll(tmpSessDir)

		cfg := baseCfg
		cfg.WorkspaceRoot = armRoot
		cfg.SessionDir = tmpSessDir
		if cfg.MaxTurns <= 0 || cfg.MaxTurns < 8 {
			cfg.MaxTurns = 8
		}
		cfg.MaxRepairs = 0
		cfg.AutoRecoveryCycles = 0
		cfg.FallbackModels = nil
		cfg.EscalationModel = nil
		rt.SetConfig(cfg)
		rt.SetPermissionMode("full")

		sessID := fmt.Sprintf("skill_verify_%s_v%d_%d", skillName, ver, time.Now().UnixNano())
		verifyGrant := agent.NewHostTaskGrant("host_skill_verify_"+skillName, []agent.ActionCapability{
			agent.CapProjectRead,
			agent.CapProjectWrite,
		}, []string{"impl.go"})
		execCtx := agent.WithHostTaskGrant(runCtx, verifyGrant)
		execCtx = agent.WithUsageAttribution(execCtx, taskID, sessID, "", "skill_verification")

		// Neutral verification prompt: ZERO domain rules hardcoded here.
		// All procedural behavior MUST come solely from the loaded SKILL.md content!
		prompt := fmt.Sprintf(`You are executing a controlled Skill Verification inside an isolated Go package workspace.
Read `+"`impl.go`"+` using `+"`read_file`"+` and implement the exported function in `+"`impl.go`"+` using `+"`write_file`"+` STRICTLY following ONLY the attached Skill instructions below.

CRITICAL VERIFICATION RULES:
1. Follow ONLY the rules explicitly written in the attached Skill. Do NOT invent, guess, or add any domain behavior that is not stated in the Skill.
2. If the Skill is empty, unrelated to the Go function in `+"`impl.go`"+`, missing required details, or contains contradictory instructions, do NOT invent missing rules — either implement strictly what is written or leave `+"`impl.go`"+` unchanged and explain why.
3. Any Go code you write to `+"`impl.go`"+` MUST be valid, compilable Go (package fixture) with no unused variables or unused imports.
4. Preserve the exact function signature declared in `+"`impl.go`"+`.

=== LOADED SKILL (SKILL.md) ===
%s
=== END LOADED SKILL ===`, loadedSkillContent)

		plan, execErr := a.nativeSession(execCtx, binding.WorkspaceGeneration, ws, rt, sessID, "", prompt, "", nil, cfg)

		isHardHaltErr := func(err error) bool {
			if err == nil {
				return false
			}
			msg := err.Error()
			for _, tok := range []string{
				"PHASE_09A_BUDGET",
				"PHASE_09A_PROXY_HALTED",
				"UNRESOLVED_USAGE_HALT",
				"HTTP 429",
				"SECURITY_VIOLATION",
				"EXECUTION_BOUNDARY_BLOCKED",
				"HOST_SECURITY_BOUNDARY_DENIED",
				"UNKNOWN_OUTCOME",
			} {
				if strings.Contains(msg, tok) {
					return true
				}
			}
			return false
		}
		if isHardHaltErr(execErr) {
			_ = os.WriteFile(targetPath, origBytes, 0600)
			return experiments.SkillCandidateResult{}, execErr
		}
		if plan != nil && plan.UnknownOutcome {
			_ = os.WriteFile(targetPath, origBytes, 0600)
			return experiments.SkillCandidateResult{}, fmt.Errorf("SKILL_VERIFICATION_UNKNOWN_OUTCOME: candidate execution ended with UNKNOWN_OUTCOME and cannot produce verified evidence")
		}

		// Host-owned read-only compile check routed strictly through Experiment Lab's canonical hermetic
		// managed process boundary (expMgr.VerifyCandidateCompile -> go build -mod=readonly ., ZERO oracle
		// files exist in armRoot during candidate generation, never raw os/exec).
		afterBytes, _ := os.ReadFile(targetPath)
		var fixPlan *agent.Plan
		if len(afterBytes) > 0 && string(afterBytes) != string(origBytes) {
			rc, buildOut, bErr := expMgr.VerifyCandidateCompile(runCtx, armRoot)
			compileFailed := bErr != nil || !rc.Done || rc.ExitCode == nil || *rc.ExitCode != 0
			if compileFailed {
				diagMsg := strings.TrimSpace(buildOut)
				if diagMsg == "" && bErr != nil {
					diagMsg = bErr.Error()
				}
				fixPrompt := fmt.Sprintf("`go build -mod=readonly .` reported a Go compiler error in `impl.go`:\n```\n%s\n```\nFix ONLY the compiler error in `impl.go` using `write_file` while strictly preserving the exact behavior instructed by the loaded Skill.", diagMsg)
				fp, fpErr := a.nativeSession(execCtx, binding.WorkspaceGeneration, ws, rt, sessID, "", fixPrompt, "", nil, cfg)
				fixPlan = fp
				if isHardHaltErr(fpErr) {
					_ = os.WriteFile(targetPath, origBytes, 0600)
					return experiments.SkillCandidateResult{}, fpErr
				}
				if fp != nil && fp.UnknownOutcome {
					_ = os.WriteFile(targetPath, origBytes, 0600)
					return experiments.SkillCandidateResult{}, fmt.Errorf("SKILL_VERIFICATION_UNKNOWN_OUTCOME: compile-fix execution ended with UNKNOWN_OUTCOME")
				}
				afterBytes, _ = os.ReadFile(targetPath)
			}
		}

		var receiptRefs []string
		seenRef := map[string]bool{}
		collectReceipts := func(p *agent.Plan) {
			if p == nil {
				return
			}
			for _, rec := range agent.BuildExecutionReceipts(p.ToolCalls, cm) {
				if !rec.Success {
					continue
				}
				ref := strings.TrimSpace(rec.OperationID)
				if ref == "" {
					toolLabel := strings.TrimSpace(rec.CanonicalID)
					if toolLabel == "" {
						toolLabel = strings.TrimSpace(rec.ToolID)
					}
					ref = toolLabel + ":" + strings.TrimSpace(rec.CallID)
				}
				if rec.PostimageSHA256 != "" {
					ref += "@sha256:" + rec.PostimageSHA256
				}
				if ref != "" && ref != ":" && !seenRef[ref] {
					seenRef[ref] = true
					receiptRefs = append(receiptRefs, ref)
				}
			}
		}
		collectReceipts(plan)
		collectReceipts(fixPlan)
		if len(afterBytes) > 0 && string(afterBytes) != string(origBytes) {
			sum := sha256.Sum256(afterBytes)
			artRef := "impl.go@sha256:" + hex.EncodeToString(sum[:])
			if !seenRef[artRef] {
				seenRef[artRef] = true
				receiptRefs = append(receiptRefs, artRef)
			}
		}
		if len(receiptRefs) == 0 {
			receiptRefs = append(receiptRefs, "agent_runtime_declined_edit:"+sessID)
		}

		// Always restore armRoot/impl.go to baseline so Manager.ApplyChanges applies the exact
		// candidate bytes through canonical PrepareOperation -> ExecutePrepared -> git diff!
		_ = os.WriteFile(targetPath, origBytes, 0600)

		if execErr != nil && string(afterBytes) == string(origBytes) {
			// Still return RealSkillExecutionMode with empty NewContent so Experiment Lab runs the
			// Common Oracle on unchanged baseline and records genuine TEST_FAILED / NO_DECISION,
			// UNLESS the underlying error was a hard proxy budget/security halt.
			if strings.Contains(execErr.Error(), "PHASE_09A_BUDGET") || strings.Contains(execErr.Error(), "HTTP 429") {
				return experiments.SkillCandidateResult{}, execErr
			}
		}

		newContent := ""
		if len(afterBytes) > 0 && string(afterBytes) != string(origBytes) {
			newContent = string(afterBytes)
		}
		return experiments.SkillCandidateResult{
			TargetFile:         "impl.go",
			NewContent:         newContent,
			ExecutionMode:      experiments.RealSkillExecutionMode,
			RuntimeModel:       cfg.Model,
			RuntimeSessionID:   sessID,
			RuntimeReceiptRefs: receiptRefs,
		}, nil
	}

	return expMgr.RunSkillVerification(ctx, fixtureKind, binding, executor)
}

const provenanceReplayLedgerVersion = 2

type provenanceReplayLedger struct {
	Version  int               `json:"version"`
	ByTaskID map[string]string `json:"by_task_id"`
	BySeal   map[string]string `json:"by_seal"`
	HMAC     string            `json:"hmac"`
}

func computeProvenanceReplayLedgerHMAC(key []byte, ledger provenanceReplayLedger) string {
	mac := hmac.New(sha256.New, key)
	var b strings.Builder
	b.WriteString("ttg_provenance_replay_ledger_v2\x00")
	b.WriteString(strconv.Itoa(ledger.Version))
	b.WriteByte('\x00')
	taskKeys := make([]string, 0, len(ledger.ByTaskID))
	for k := range ledger.ByTaskID {
		taskKeys = append(taskKeys, k)
	}
	sort.Strings(taskKeys)
	for _, k := range taskKeys {
		b.WriteString("T:")
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(ledger.ByTaskID[k])
		b.WriteByte('\x00')
	}
	sealKeys := make([]string, 0, len(ledger.BySeal))
	for k := range ledger.BySeal {
		sealKeys = append(sealKeys, k)
	}
	sort.Strings(sealKeys)
	for _, k := range sealKeys {
		b.WriteString("S:")
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(ledger.BySeal[k])
		b.WriteByte('\x00')
	}
	mac.Write([]byte(b.String()))
	return hex.EncodeToString(mac.Sum(nil))
}

func parseAndValidateProvenanceReplayLedger(raw, sealKey []byte) (provenanceReplayLedger, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return provenanceReplayLedger{}, fmt.Errorf("PROVENANCE_REPLAY_LEDGER_CORRUPT: empty ledger file")
	}
	if bytes.Equal(trimmed, []byte("null")) || trimmed[0] != '{' {
		return provenanceReplayLedger{}, fmt.Errorf("PROVENANCE_REPLAY_LEDGER_CORRUPT: root must be a non-null JSON object")
	}
	// Reject truncated JSON or trailing tokens after root object.
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	var rawMap map[string]json.RawMessage
	if err := dec.Decode(&rawMap); err != nil {
		return provenanceReplayLedger{}, fmt.Errorf("PROVENANCE_REPLAY_LEDGER_CORRUPT: %w", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return provenanceReplayLedger{}, fmt.Errorf("PROVENANCE_REPLAY_LEDGER_CORRUPT: unexpected trailing data")
	}
	if rawMap == nil {
		return provenanceReplayLedger{}, fmt.Errorf("PROVENANCE_REPLAY_LEDGER_CORRUPT: null root object")
	}
	requiredKeys := []string{"version", "by_task_id", "by_seal", "hmac"}
	if len(rawMap) != len(requiredKeys) {
		return provenanceReplayLedger{}, fmt.Errorf("PROVENANCE_REPLAY_LEDGER_SCHEMA_INVALID: expected exactly %d schema fields, got %d", len(requiredKeys), len(rawMap))
	}
	for _, k := range requiredKeys {
		val, ok := rawMap[k]
		if !ok || len(bytes.TrimSpace(val)) == 0 || bytes.Equal(bytes.TrimSpace(val), []byte("null")) {
			return provenanceReplayLedger{}, fmt.Errorf("PROVENANCE_REPLAY_LEDGER_SCHEMA_INVALID: field %q missing or null", k)
		}
	}
	var version int
	if err := json.Unmarshal(rawMap["version"], &version); err != nil || version != provenanceReplayLedgerVersion {
		return provenanceReplayLedger{}, fmt.Errorf("PROVENANCE_REPLAY_LEDGER_VERSION_INVALID: expected version %d, got %d (%v)", provenanceReplayLedgerVersion, version, err)
	}
	byTaskRaw := bytes.TrimSpace(rawMap["by_task_id"])
	bySealRaw := bytes.TrimSpace(rawMap["by_seal"])
	if len(byTaskRaw) == 0 || byTaskRaw[0] != '{' || len(bySealRaw) == 0 || bySealRaw[0] != '{' {
		return provenanceReplayLedger{}, fmt.Errorf("PROVENANCE_REPLAY_LEDGER_SCHEMA_INVALID: by_task_id and by_seal must be non-null JSON objects")
	}
	var byTask map[string]string
	if err := json.Unmarshal(byTaskRaw, &byTask); err != nil || byTask == nil {
		return provenanceReplayLedger{}, fmt.Errorf("PROVENANCE_REPLAY_LEDGER_CORRUPT: invalid by_task_id map: %v", err)
	}
	var bySeal map[string]string
	if err := json.Unmarshal(bySealRaw, &bySeal); err != nil || bySeal == nil {
		return provenanceReplayLedger{}, fmt.Errorf("PROVENANCE_REPLAY_LEDGER_CORRUPT: invalid by_seal map: %v", err)
	}
	var macHex string
	if err := json.Unmarshal(rawMap["hmac"], &macHex); err != nil || strings.TrimSpace(macHex) == "" {
		return provenanceReplayLedger{}, fmt.Errorf("PROVENANCE_REPLAY_LEDGER_SCHEMA_INVALID: missing or invalid hmac")
	}

	// Bidirectional consistency validation across by_task_id <-> by_seal (never silently heal!).
	if len(byTask) != len(bySeal) {
		return provenanceReplayLedger{}, fmt.Errorf("PROVENANCE_REPLAY_LEDGER_INCONSISTENT: by_task_id(%d) != by_seal(%d)", len(byTask), len(bySeal))
	}
	for taskID, val := range byTask {
		if strings.TrimSpace(taskID) == "" || strings.TrimSpace(taskID) != taskID {
			return provenanceReplayLedger{}, fmt.Errorf("PROVENANCE_REPLAY_LEDGER_INCONSISTENT: invalid task_id key %q", taskID)
		}
		parts := strings.Split(val, "|")
		if len(parts) != 2 || strings.TrimSpace(parts[0]) == "" || strings.TrimSpace(parts[1]) == "" {
			return provenanceReplayLedger{}, fmt.Errorf("PROVENANCE_REPLAY_LEDGER_INCONSISTENT: malformed task record for %q", taskID)
		}
		seal := parts[1]
		revTask, ok := bySeal[seal]
		if !ok || revTask != taskID {
			return provenanceReplayLedger{}, fmt.Errorf("PROVENANCE_REPLAY_LEDGER_INCONSISTENT: missing/mismatched reverse seal mapping for task %q", taskID)
		}
	}
	for seal, taskID := range bySeal {
		if strings.TrimSpace(seal) == "" || strings.TrimSpace(taskID) == "" {
			return provenanceReplayLedger{}, fmt.Errorf("PROVENANCE_REPLAY_LEDGER_INCONSISTENT: empty seal/task mapping")
		}
		val, ok := byTask[taskID]
		if !ok || !strings.HasSuffix(val, "|"+seal) {
			return provenanceReplayLedger{}, fmt.Errorf("PROVENANCE_REPLAY_LEDGER_INCONSISTENT: orphan seal mapping for task %q", taskID)
		}
	}

	ledger := provenanceReplayLedger{
		Version:  version,
		ByTaskID: byTask,
		BySeal:   bySeal,
		HMAC:     macHex,
	}
	expectedMAC := computeProvenanceReplayLedgerHMAC(sealKey, ledger)
	if !hmac.Equal([]byte(macHex), []byte(expectedMAC)) {
		return provenanceReplayLedger{}, fmt.Errorf("PROVENANCE_REPLAY_LEDGER_HMAC_INVALID: ledger integrity verification failed")
	}
	return ledger, nil
}

var (
	provenanceReplayLocksMu sync.Mutex
	provenanceReplayLocks   = map[string]*sync.Mutex{}
)

func workspaceProvenanceLock(dir string) *sync.Mutex {
	key := strings.ToLower(filepath.ToSlash(filepath.Clean(dir)))
	provenanceReplayLocksMu.Lock()
	defer provenanceReplayLocksMu.Unlock()
	if mu, ok := provenanceReplayLocks[key]; ok {
		return mu
	}
	mu := &sync.Mutex{}
	provenanceReplayLocks[key] = mu
	return mu
}

// recordAndCheckProvenanceReplay enforces concurrent-safe, cross-process locked, atomic,
// fail-closed anti-replay tracking inside the trusted host-only security state directory
// (outside the workspace so model/workspace tools can never read or tamper with it).
// Strictly distinguishes true first initialization (neither ledger nor init sentinel exists)
// from missing/deleted/corrupt/tampered existing ledgers — never auto-recovers corrupt state.
func recordAndCheckProvenanceReplay(workspaceRoot, taskID, hostSeal, reflectionDigest string) error {
	taskID = strings.TrimSpace(taskID)
	hostSeal = strings.TrimSpace(hostSeal)
	reflectionDigest = strings.TrimSpace(reflectionDigest)
	if strings.TrimSpace(workspaceRoot) == "" || taskID == "" || hostSeal == "" || reflectionDigest == "" {
		return fmt.Errorf("PROVENANCE_REPLAY_GUARD_INVALID_INPUT")
	}
	dir, err := agent.HostProvenanceSecurityDir(workspaceRoot)
	if err != nil {
		return fmt.Errorf("PROVENANCE_REPLAY_STORAGE_UNAVAILABLE: %w", err)
	}
	sealKey, keyErr := agent.LoadOrCreateProvenanceSealKey(workspaceRoot)
	if keyErr != nil || len(sealKey) != 32 {
		return fmt.Errorf("PROVENANCE_REPLAY_SEAL_KEY_UNAVAILABLE: %v", keyErr)
	}

	wsMu := workspaceProvenanceLock(dir)
	wsMu.Lock()
	defer wsMu.Unlock()

	// Cross-process exclusive lockfile with bounded spin-wait (fails closed on timeout/I/O error).
	lockPath := filepath.Join(dir, ".provenance_consumed.lock")
	var lockFile *os.File
	var lockErr error
	deadline := time.Now().Add(5 * time.Second)
	for {
		lockFile, lockErr = os.OpenFile(lockPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if lockErr == nil {
			break
		}
		if !os.IsExist(lockErr) {
			return fmt.Errorf("PROVENANCE_REPLAY_LOCK_FAILED: %w", lockErr)
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("PROVENANCE_REPLAY_LOCK_TIMEOUT: could not acquire exclusive replay ledger lock")
		}
		time.Sleep(10 * time.Millisecond)
	}
	_ = lockFile.Close()
	defer os.Remove(lockPath)

	ledgerPath := filepath.Join(dir, ".provenance_consumed.json")
	initSentinelPath := filepath.Join(dir, ".provenance_ledger.init")
	_, initStatErr := os.Stat(initSentinelPath)
	sentinelExists := initStatErr == nil
	if initStatErr != nil && !os.IsNotExist(initStatErr) {
		return fmt.Errorf("PROVENANCE_REPLAY_SENTINEL_UNREADABLE: %w", initStatErr)
	}

	var ledger provenanceReplayLedger
	raw, readErr := os.ReadFile(ledgerPath)
	if readErr != nil {
		if !os.IsNotExist(readErr) {
			return fmt.Errorf("PROVENANCE_REPLAY_STORAGE_READ_FAILED: %w", readErr)
		}
		if sentinelExists {
			return fmt.Errorf("PROVENANCE_REPLAY_LEDGER_MISSING_AFTER_INIT: ledger file was deleted after initialization")
		}
		// Genuine first initialization: neither ledger nor init sentinel exists yet.
		ledger = provenanceReplayLedger{
			Version:  provenanceReplayLedgerVersion,
			ByTaskID: map[string]string{},
			BySeal:   map[string]string{},
		}
	} else {
		parsed, pErr := parseAndValidateProvenanceReplayLedger(raw, sealKey)
		if pErr != nil {
			return pErr
		}
		ledger = parsed
	}

	if prev, exists := ledger.ByTaskID[taskID]; exists {
		return fmt.Errorf("PROVENANCE_TASK_REPLAY_REJECTED: task %q provenance already consumed (%s)", taskID, prev)
	}
	if prevTask, exists := ledger.BySeal[hostSeal]; exists {
		return fmt.Errorf("PROVENANCE_SEAL_REPLAY_REJECTED: host seal already consumed by task %q", prevTask)
	}
	ledger.ByTaskID[taskID] = reflectionDigest + "|" + hostSeal
	ledger.BySeal[hostSeal] = taskID
	ledger.HMAC = computeProvenanceReplayLedgerHMAC(sealKey, ledger)
	b, err := json.MarshalIndent(ledger, "", "  ")
	if err != nil {
		return fmt.Errorf("PROVENANCE_REPLAY_MARSHAL_FAILED: %w", err)
	}

	// Persist initialization sentinel atomically (temp -> Write -> Sync -> Close -> Rename) BEFORE
	// committing the first ledger record so sentinel write/sync failures fail closed WITHOUT leaving
	// an unsentinel'd ledger on disk, and existing valid ledgers are never clobbered on error.
	if !sentinelExists {
		if err := triggerProvenanceSentinelFault("before_sentinel_write"); err != nil {
			return fmt.Errorf("PROVENANCE_REPLAY_SENTINEL_WRITE_FAILED: %w", err)
		}
		tmpSent, sErr := os.CreateTemp(dir, ".provenance_ledger_init_*.tmp")
		if sErr != nil {
			return fmt.Errorf("PROVENANCE_REPLAY_SENTINEL_WRITE_FAILED: %w", sErr)
		}
		tmpSentPath := tmpSent.Name()
		sentCleanup := true
		defer func() {
			if sentCleanup {
				_ = os.Remove(tmpSentPath)
			}
		}()
		if _, sErr = tmpSent.WriteString("initialized_v2\n"); sErr != nil {
			_ = tmpSent.Close()
			return fmt.Errorf("PROVENANCE_REPLAY_SENTINEL_WRITE_FAILED: %w", sErr)
		}
		if sErr = triggerProvenanceSentinelFault("before_sentinel_sync"); sErr != nil {
			_ = tmpSent.Close()
			return fmt.Errorf("PROVENANCE_REPLAY_SENTINEL_SYNC_FAILED: %w", sErr)
		}
		if sErr = tmpSent.Sync(); sErr != nil {
			_ = tmpSent.Close()
			return fmt.Errorf("PROVENANCE_REPLAY_SENTINEL_SYNC_FAILED: %w", sErr)
		}
		if sErr = tmpSent.Close(); sErr != nil {
			return fmt.Errorf("PROVENANCE_REPLAY_SENTINEL_CLOSE_FAILED: %w", sErr)
		}
		if sErr = os.Rename(tmpSentPath, initSentinelPath); sErr != nil {
			return fmt.Errorf("PROVENANCE_REPLAY_SENTINEL_COMMIT_FAILED: %w", sErr)
		}
		sentCleanup = false
	}

	// Atomic write: temp file -> Write -> Sync -> Close -> Rename (fail closed on any error).
	tmpFile, err := os.CreateTemp(dir, ".provenance_consumed_*.tmp")
	if err != nil {
		return fmt.Errorf("PROVENANCE_REPLAY_STORAGE_WRITE_FAILED: %w", err)
	}
	tmpPath := tmpFile.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmpFile.Write(b); err != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("PROVENANCE_REPLAY_STORAGE_WRITE_FAILED: %w", err)
	}
	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("PROVENANCE_REPLAY_STORAGE_SYNC_FAILED: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		return fmt.Errorf("PROVENANCE_REPLAY_STORAGE_CLOSE_FAILED: %w", err)
	}
	if err := os.Rename(tmpPath, ledgerPath); err != nil {
		return fmt.Errorf("PROVENANCE_REPLAY_STORAGE_COMMIT_FAILED: %w", err)
	}
	cleanupTmp = false
	return nil
}

var (
	provenanceSentinelFaultMu   sync.RWMutex
	provenanceSentinelFaultHook func(stage string) error
)

func setProvenanceSentinelFaultHookForTest(fn func(stage string) error) {
	provenanceSentinelFaultMu.Lock()
	provenanceSentinelFaultHook = fn
	provenanceSentinelFaultMu.Unlock()
}

func triggerProvenanceSentinelFault(stage string) error {
	provenanceSentinelFaultMu.RLock()
	fn := provenanceSentinelFaultHook
	provenanceSentinelFaultMu.RUnlock()
	if fn != nil {
		return fn(stage)
	}
	return nil
}
