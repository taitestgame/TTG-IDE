package agent

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"ttgide/internal/capabilities"
	"ttgide/internal/logger"
	nh "ttgide/internal/nextharness"
)

// ResumeApprovalGrant is minted ONLY by the trusted Go host binding after validating
// task identity, source fingerprint, fencing token, and safe recovery eligibility.
// It has unexported fields so frontend/model JSON cannot forge or reuse it.
type ResumeApprovalGrant struct {
	owner                *ResumableManager
	taskID               string
	sourceFingerprint    string
	expectedFencingToken uint64
	allowNonIdempotent   bool
	expires              time.Time
	used                 atomic.Bool
}

// SetResumableManager attaches a SQLite-backed ResumableManager to AgentRuntime so safe execution
// boundaries persist resumable task checkpoints with validated step arguments and receipts (BLK-03).
func (h *AgentRuntime) SetResumableManager(rm *ResumableManager) {
	if h == nil {
		return
	}
	h.resumableMu.Lock()
	h.resumableMgr = rm
	h.resumableMu.Unlock()
}

// SetResumableBudgetLimits configures cumulative token/request/cost ceilings persisted on
// production AgentRuntime checkpoints and enforced across restarts without ever resetting (P11-01/P11-03).
func (h *AgentRuntime) SetResumableBudgetLimits(maxTokens, maxRequests int, maxCostUSD float64) {
	if h == nil {
		return
	}
	h.resumableMu.Lock()
	h.resumableBudgetMaxTokens = maxTokens
	h.resumableBudgetMaxRequests = maxRequests
	h.resumableBudgetMaxCostUSD = maxCostUSD
	h.resumableMu.Unlock()
}

// SetAfterTurnCheckpointHook registers a host/test hook invoked immediately after each
// turn's durable checkpoint commits cleanly to SQLite.
func (h *AgentRuntime) SetAfterTurnCheckpointHook(fn func(turn int, taskID string)) {
	if h == nil {
		return
	}
	h.resumableMu.Lock()
	h.afterTurnCheckpointHook = fn
	h.resumableMu.Unlock()
}

type resumedTaskContextKey struct{}

// ResumeTaskWithGrant resumes a persisted ResumableTask directly through the canonical
// AgentRuntime ReAct loop after atomically acquiring the SQLite CAS RESUMING lease via a
// host-minted single-use ResumeApprovalGrant (P11-04).
// Restores conversation context, permission scope (never expanded), and cumulative budget
// (never reset), continuing inference and tool execution under the exact same TaskID/SessionID.
func (h *AgentRuntime) ResumeTaskWithGrant(ctx context.Context, taskID, currentSourceFingerprint string, grant *ResumeApprovalGrant, cfg AgentRuntimeConfig) (*Plan, ResumableTask, error) {
	if h == nil {
		return nil, ResumableTask{}, fmt.Errorf("AGENT_RUNTIME_UNAVAILABLE")
	}
	h.resumableMu.RLock()
	rm := h.resumableMgr
	h.resumableMu.RUnlock()
	return h.resumeNativeCheckpoint(ctx, rm, taskID, currentSourceFingerprint, grant, cfg)
}

// ResumeGrantedCheckpoint uses the same SQLite manager that minted the one-time host grant.
// This keeps simultaneous IDE sessions bound to their original workspace stores.
func (h *AgentRuntime) ResumeGrantedCheckpoint(ctx context.Context, taskID, fingerprint string, grant *ResumeApprovalGrant, cfg AgentRuntimeConfig) (*Plan, ResumableTask, error) {
	if h == nil || grant == nil {
		return nil, ResumableTask{}, errors.New("host resume grant required")
	}
	return h.resumeNativeCheckpoint(ctx, grant.owner, taskID, fingerprint, grant, cfg)
}

// ResumeLegacyReads imports the finite queue of validated local reads in an
// older checkpoint. The existing journal owns the lease and records receipts.
func (h *AgentRuntime) ResumeLegacyReads(ctx context.Context, taskID, fingerprint string, grant *ResumeApprovalGrant, workspaceCurrent func() bool) (ResumableTask, error) {
	if grant == nil || grant.owner == nil || grant.allowNonIdempotent {
		return ResumableTask{}, errors.New("read-only resume grant required")
	}
	rm := grant.owner
	now := time.Now().UTC()
	plan, task, err := rm.PlanRecovery(taskID, fingerprint, now)
	if err != nil {
		return task, err
	}
	if task.PermissionScope == nil || task.PermissionScope.PermissionMode != "read-only" ||
		task.ContextSnapshot != nil && task.ContextSnapshot.NativeSeq > 0 || !plan.CanResumeAutomatically {
		return task, errors.New("legacy checkpoint is not eligible for local read continuation")
	}
	manager := h.capManager
	if manager == nil || workspaceCurrent == nil {
		return task, errors.New("local read boundary unavailable")
	}
	bindings := make(map[string]capabilities.RegistryBinding)
	for _, step := range plan.SafePendingSteps {
		binding, def, ok := manager.BindTool(step.Tool)
		effects := capabilities.ResolveToolCallEffects(manager, step.Tool, step.Arguments)
		if !ok || def.Category != "fs" || step.Arguments == nil || len(effects) != 1 || effects[0] != capabilities.EffectRead {
			return task, fmt.Errorf("legacy checkpoint step %s requires reconciliation outside local read continuation", step.ID)
		}
		bindings[step.OperationID] = binding
	}
	scope := NewActionScope("pinned legacy local reads", []EffectKind{EffectRead}, task.PermissionScope.TargetFiles, task.Workspace)
	ctx = WithActionScope(WithRequestID(ctx, "resume_"+taskID), scope)
	resumed, _, err := rm.ResumeWithGrant(ctx, taskID, fingerprint, now, grant, func(ctx context.Context, step TaskStep) (ExecutionReceipt, error) {
		if !workspaceCurrent() {
			return ExecutionReceipt{}, errors.New("WORKSPACE_GENERATION_CHANGED")
		}
		if err := task.PermissionScope.AuthorizeStep(manager, task.Workspace, step); err != nil {
			return ExecutionReceipt{}, err
		}
		op, err := h.PrepareOperation(ctx, task.SessionID, ToolCall{ID: step.ID, Name: step.Tool, Arguments: step.Arguments}, manager)
		if err != nil {
			return ExecutionReceipt{}, err
		}
		if op.registry != bindings[step.OperationID] || len(op.contract.Effects) != 1 || op.contract.Effects[0] != capabilities.EffectRead {
			return ExecutionReceipt{}, errors.New("legacy resume tool binding is not a local read")
		}
		result, _, err := h.ExecutePrepared(ctx, op)
		if err != nil {
			return ExecutionReceipt{}, err
		}
		receipts := BuildExecutionReceipts([]ToolCall{result}, manager)
		if len(receipts) != 1 || !receipts[0].Success || !receipts[0].Verified || receipts[0].Outcome != capabilities.OutcomeNoEffect {
			return ExecutionReceipt{}, errors.New("legacy read did not produce a verified receipt")
		}
		receipt := receipts[0]
		receipt.Operation = &capabilities.OperationExecutionMeta{TaskID: taskID, OperationID: step.OperationID}
		receipt.OperationID = step.OperationID
		return receipt, nil
	})
	return resumed, err
}

func (h *AgentRuntime) resumeNativeCheckpoint(ctx context.Context, rm *ResumableManager, taskID, currentSourceFingerprint string, grant *ResumeApprovalGrant, cfg AgentRuntimeConfig) (*Plan, ResumableTask, error) {
	if rm == nil {
		return nil, ResumableTask{}, fmt.Errorf("RESUMABLE_MANAGER_UNAVAILABLE")
	}
	store, ok := rm.store.(*SQLiteResumableStore)
	if !ok {
		return nil, ResumableTask{}, errors.New("native resume requires workspace SQLite")
	}
	prior, err := store.GetTask(taskID)
	if err != nil {
		return nil, prior, err
	}
	if prior.ContextSnapshot == nil || prior.ContextSnapshot.NativeSeq < 1 {
		return nil, prior, errors.New("checkpoint has no native sequence; reconcile before migration")
	}
	if prior.PermissionScope == nil || prior.PermissionScope.PermissionMode != "read-only" && (grant == nil || !grant.allowNonIdempotent) {
		return nil, prior, errors.New("AWAITING_APPROVAL: native continuation requires explicit approval for a mutating scope")
	}
	requestID := prior.ContextSnapshot.RequestID
	if requestID == "" {
		// The first native checkpoints encoded the request in the task identity.
		requestID, _ = strings.CutPrefix(prior.TaskID, "res_"+prior.SessionID+"_")
		if requestID == prior.TaskID || requestID == "" {
			return nil, prior, errors.New("native checkpoint has no durable request identity")
		}
	}
	if prior.ModelID != "" && cfg.Model != prior.ModelID {
		return nil, prior, errors.New("resume model differs from checkpoint")
	}
	if prior.ProviderID != "" && cfg.ProviderID != prior.ProviderID {
		return nil, prior, errors.New("resume provider differs from checkpoint")
	}
	if prior.Budget == nil || prior.Budget.MaxCostUSD > 0 {
		return nil, prior, errors.New("unable to establish native resume billing limits")
	}
	leasedTask, _, err := rm.AcquireAutonomousRuntimeLease(taskID, currentSourceFingerprint, time.Now().UTC(), grant)
	if err != nil {
		return nil, leasedTask, err
	}
	// Restore exact pinned permission mode & host-granted targets/verify command (NEVER expand!)
	var targetFiles []string
	var verifyCmd string
	if leasedTask.PermissionScope != nil {

		targetFiles = append([]string(nil), leasedTask.PermissionScope.TargetFiles...)
		verifyCmd = leasedTask.PermissionScope.VerifyCmd
	}
	sysPrompt := ""
	if leasedTask.ContextSnapshot != nil {
		sysPrompt = leasedTask.ContextSnapshot.SystemPrompt
	}
	if leasedTask.ModelID != "" && strings.TrimSpace(cfg.Model) == "" {
		cfg.Model = leasedTask.ModelID
	}
	resumeCtx := context.WithValue(WithRequestID(ctx, requestID), resumedTaskContextKey{}, &leasedTask)
	if strings.TrimSpace(sysPrompt) != "" {
		resumeCtx = context.WithValue(resumeCtx, systemPromptContextKey{}, sysPrompt)
	}
	resumeCtx = context.WithValue(resumeCtx, cronRuntimeConfigContextKey{}, cloneRuntimeConfig(cfg))
	plan, execErr := RunNativeSession(resumeCtx, store.conn, h, leasedTask.SessionID, sysPrompt, leasedTask.Objective, verifyCmd, targetFiles, cfg)
	latestTask, loadErr := store.GetTask(taskID)
	if loadErr != nil {
		return plan, leasedTask, errors.Join(execErr, loadErr)
	}
	// A startup failure can happen before Native installs its finalizer.
	// Only release the exact acquired lease when no checkpoint has advanced it.
	if execErr != nil && latestTask.Status == TaskStateResuming &&
		latestTask.FencingToken == leasedTask.FencingToken && latestTask.LeaseInstanceID == leasedTask.LeaseInstanceID {
		latestTask.Status = TaskStateFailed
		switch {
		case errors.Is(execErr, nh.ErrBudget):
			latestTask.Status = TaskStateBudgetExhausted
		case errors.Is(execErr, context.Canceled), errors.Is(execErr, context.DeadlineExceeded):
			latestTask.Status = TaskStateInterrupted
		}
		latestTask.LastError = latestTask.Status
		latestTask.LeaseOwnerPID = 0
		latestTask.LeaseInstanceID = ""
		latestTask.LeaseAcquiredAt = time.Time{}
		latestTask.FencingToken++
		latestTask.UpdatedAt = time.Now().UTC()
		latestTask.AppendJournal("LEASE_RELEASED_STARTUP_FAILURE", "", "", latestTask.Status)
		latestTask.Checksum = computeTaskChecksum(latestTask)
		if saveErr := store.SaveTaskCAS(latestTask, leasedTask.FencingToken); saveErr != nil {
			return plan, leasedTask, errors.Join(execErr, saveErr)
		}
	}
	return plan, latestTask, execErr
}

// ComputeWorkspaceSourceFingerprint computes a deterministic content-based digest of the
// actual workspace files (excluding .git, .ttgide, node_modules, build, dist) so any real
// source mutation invalidates stale checkpoints.
func ComputeWorkspaceSourceFingerprint(workspaceRoot string) string {
	root := strings.TrimSpace(workspaceRoot)
	if root == "" {
		return ""
	}
	skipDirs := map[string]bool{
		".git": true, ".ttgide": true, "node_modules": true, "build": true, "dist": true, "bin": true, "tmp": true,
	}
	var entries []string
	const maxFiles = 500
	const maxFileBytes = 1 << 20
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if skipDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		if len(entries) >= maxFiles {
			return fs.SkipAll
		}
		rel, rErr := filepath.Rel(root, p)
		if rErr != nil {
			return nil
		}
		info, iErr := d.Info()
		if iErr != nil {
			return nil
		}
		if info.Size() <= maxFileBytes {
			if raw, readErr := os.ReadFile(p); readErr == nil {
				sum := sha256.Sum256(raw)
				entries = append(entries, fmt.Sprintf("%s:%d:%x", filepath.ToSlash(rel), info.Size(), sum[:]))
				return nil
			}
		}
		entries = append(entries, fmt.Sprintf("%s:%d:%d", filepath.ToSlash(rel), info.Size(), info.ModTime().UnixNano()))
		return nil
	})
	sort.Strings(entries)
	h := sha256.New()
	_, _ = h.Write([]byte("ws_source_v1\n"))
	for _, e := range entries {
		_, _ = h.Write([]byte(e + "\n"))
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}

// runtimeCheckpointSnapshot carries complete production AgentRuntime execution state
// persisted durably by saveResumableCheckpointWithSnapshot (P11-01).
type runtimeCheckpointSnapshot struct {
	ExactToolScope       bool
	LeaseInstanceID      string
	NativeSeq            int
	RequestID            string
	SessionID            string
	TaskID               string
	WorkspaceRoot        string
	WorkspaceGeneration  uint64
	UserGoal             string
	SystemPrompt         string
	ModelID              string
	ProviderID           string
	PermissionMode       string
	AllowedTools         []string
	ExplicitUnrestricted bool
	AllowedEffects       []capabilities.EffectKind
	TargetFiles          []string
	VerifyCmd            string
	ConversationMessages []map[string]any
	ActiveMemoryIDs      []string
	ActiveSkillIDs       []string
	ArtifactRefs         []string
	ExecutedToolCalls    []ToolCall
	ExtraPendingSteps    []TaskStep
	Turn                 int
	MaxTurns             int
	MaxTokens            int
	UsedTokens           int
	MaxRequests          int
	UsedRequests         int
	MaxCostUSD           float64
	UsedCostUSD          float64
	ReservedTokens       int
	ReservedRequests     int
	ReservedCostUSD      float64
	UnknownUsagePending  bool
	Status               string
	LastError            string
	GoalLedger           *GoalLedger
}

func cloneBoundedConversationMessages(msgs []map[string]any) []map[string]any {
	if len(msgs) == 0 {
		return nil
	}
	const maxMsgs = 64
	const maxContentLen = 12000
	start := 0
	if len(msgs) > maxMsgs {
		start = len(msgs) - maxMsgs
	}
	out := make([]map[string]any, 0, len(msgs)-start)
	for _, m := range msgs[start:] {
		if m == nil {
			continue
		}
		cp := make(map[string]any, len(m))
		for k, v := range m {
			if k == "_transient_nudge" || k == ephemeralTurnEnvelopeMsgKey {
				continue
			}
			if s, ok := v.(string); ok && len(s) > maxContentLen {
				cp[k] = truncateUTF8BytesSafe(s, maxContentLen) + "\n...[truncated]"
			} else {
				cp[k] = v
			}
		}
		out = append(out, cp)
	}
	return out
}

func (h *AgentRuntime) saveResumableCheckpoint(sessionID, workspaceRoot, userGoal string, executed []ToolCall, state string) error {
	return h.saveResumableCheckpointWithSnapshot(runtimeCheckpointSnapshot{
		SessionID:         sessionID,
		WorkspaceRoot:     workspaceRoot,
		UserGoal:          userGoal,
		ExecutedToolCalls: executed,
		Status:            state,
	})
}

func (h *AgentRuntime) saveResumableCheckpointWithSnapshot(snap runtimeCheckpointSnapshot) error {
	if h == nil || strings.TrimSpace(snap.SessionID) == "" {
		return nil
	}
	h.resumableMu.RLock()
	rm := h.resumableMgr
	wsGen := h.workspaceGeneration
	h.resumableMu.RUnlock()
	if rm == nil {
		return nil
	}
	if snap.WorkspaceGeneration > 0 {
		wsGen = snap.WorkspaceGeneration
	}
	taskID := strings.TrimSpace(snap.TaskID)
	if taskID == "" {
		taskID = "res_" + snap.SessionID
	}
	now := time.Now().UTC()
	sourceFP := ComputeWorkspaceSourceFingerprint(snap.WorkspaceRoot)

	// Load existing checkpoint first so updates are CAS-safe and NEVER overwrite
	// authority revocation or reset cumulative budget (P11-01).
	var existing *ResumableTask
	if rm.store != nil {
		if ex, gErr := rm.store.GetTask(taskID); gErr == nil {
			existing = &ex
			if snap.LeaseInstanceID != "" && (ex.LeaseInstanceID != snap.LeaseInstanceID || ex.Status != TaskStateResuming) {
				return errors.New("native checkpoint lease no longer owns task")
			}
			if ex.Approval.Revoked || (ex.PermissionScope != nil && ex.PermissionScope.Revoked) {
				err := fmt.Errorf("AUTHORITY_REVOKED_CHECKPOINT_WRITE_DENIED: task %s authority was revoked", taskID)
				h.emit("error", snap.SessionID, err.Error())
				return err
			}
			if ex.Status == TaskStateCanceled && snap.Status != TaskStateCanceled {
				err := fmt.Errorf("TASK_CANCELED_CHECKPOINT_WRITE_DENIED: task %s was canceled", taskID)
				h.emit("error", snap.SessionID, err.Error())
				return err
			}
		}
	}

	completedSteps := make([]TaskStep, 0, len(snap.ExecutedToolCalls))
	pendingSteps := make([]TaskStep, 0, len(snap.ExtraPendingSteps))
	opIDs := make([]string, 0, len(snap.ExecutedToolCalls))
	walRefs := make([]WALReference, 0, len(snap.ExecutedToolCalls))
	receipts := make([]ExecutionReceipt, 0, len(snap.ExecutedToolCalls))
	hasUnknownOutcome := false

	for i, tc := range snap.ExecutedToolCalls {
		canonical := tc.Name
		if h.capManager != nil {
			canonical = h.capManager.CanonicalToolName(tc.Name)
		}
		opID := tc.ID
		if snap.NativeSeq > 0 && tc.Receipt != nil && tc.Receipt.OperationID != "" {
			opID = tc.Receipt.OperationID
		}
		if opID == "" {
			opID = fmt.Sprintf("%s_op_%d", snap.SessionID, i+1)
		}
		opIDs = append(opIDs, opID)
		effects := capabilities.ResolveToolCallEffects(h.capManager, canonical, tc.Arguments)
		isReadOnly := len(effects) > 0
		hasExternal := false
		for _, eff := range effects {
			if eff != capabilities.EffectRead {
				isReadOnly = false
			}
			if eff == capabilities.EffectExternal || eff == capabilities.EffectSystem {
				hasExternal = true
			}
		}
		outcome := capabilities.OutcomeFailed
		stage := WALStageFailed
		stepStatus := "FAILED"
		if tc.Receipt != nil {
			if tc.Receipt.Metadata["recovery_state"] == string(OpStatusUnknownOutcome) || tc.Receipt.Outcome == capabilities.OutcomeUnknown {
				outcome = capabilities.OutcomeUnknown
				stage = WALStageUnknown
				stepStatus = "UNKNOWN"
				hasUnknownOutcome = true
			} else if tc.Receipt.Outcome == capabilities.OutcomeObserved {
				// A journaled invocation must not be replayed even when its
				// side effects have not been verified.
				outcome = capabilities.OutcomeObserved
				stage = WALStageCommitted
				stepStatus = "COMPLETED"
			} else if tc.Receipt.Success && tc.Receipt.Outcome != capabilities.OutcomeFailed {
				if tc.Receipt.Outcome == capabilities.OutcomeNoEffect {
					outcome = capabilities.OutcomeNoEffect
				} else {
					outcome = capabilities.OutcomeCommitted
				}
				stage = WALStageCommitted
				stepStatus = "COMPLETED"
			} else {
				if tc.Receipt.Outcome == capabilities.OutcomeNoEffect {
					outcome = capabilities.OutcomeNoEffect
				}
				stage = WALStageFailed
				stepStatus = "FAILED"
			}
		} else if !tc.IsError {
			outcome = capabilities.OutcomeUnknown
			stage = WALStageUnknown
			stepStatus = "UNKNOWN"
			hasUnknownOutcome = true
		}

		var validatedArgs map[string]any
		if tc.Receipt != nil && (tc.Receipt.Success || tc.hostExecution != nil) {
			validatedArgs = make(map[string]any, len(tc.Arguments))
			for k, v := range tc.Arguments {
				validatedArgs[k] = v
			}
		}
		targetPath := ""
		if p, ok := tc.Arguments["path"].(string); ok {
			targetPath = strings.TrimSpace(p)
		}
		st := TaskStep{
			ID:                  fmt.Sprintf("step_%d", i+1),
			OperationID:         opID,
			Tool:                canonical,
			Arguments:           validatedArgs,
			Summary:             tc.ToolSummary,
			Idempotent:          isReadOnly,
			HasExternalEffect:   hasExternal,
			Status:              stepStatus,
			TargetPath:          targetPath,
			WorkspaceGeneration: wsGen,
		}
		if tc.Receipt != nil {
			st.ReceiptDigest = capabilities.ExecutionDigest(*tc.Receipt)
			receipts = append(receipts, *tc.Receipt)
		}
		if stepStatus == "COMPLETED" {
			completedSteps = append(completedSteps, st)
		} else if snap.NativeSeq == 0 || stepStatus == "UNKNOWN" {
			// A native checkpoint already contains the complete model/tool batch.
			// A known failure belongs in its receipts, not in the pending replay set.
			pendingSteps = append(pendingSteps, st)
		}
		walRefs = append(walRefs, WALReference{
			OperationID:       opID,
			Tool:              canonical,
			Stage:             stage,
			Outcome:           outcome,
			Idempotent:        isReadOnly,
			HasExternalEffect: hasExternal,
			ReceiptPersisted:  tc.Receipt != nil,
			SourceFingerprint: sourceFP,
			RecordedAt:        now,
		})
	}
	pendingSteps = append(pendingSteps, snap.ExtraPendingSteps...)

	state := snap.Status
	if hasUnknownOutcome && state != TaskStateCanceled {
		state = TaskStateUnknownOutcome
	}

	permMode := strings.TrimSpace(snap.PermissionMode)
	if permMode == "" {
		permMode = strings.TrimSpace(h.permissionMode)
	}
	if permMode == "" {
		permMode = "ask"
	}
	allowedTools := append([]string(nil), snap.AllowedTools...)
	if !snap.ExactToolScope && len(allowedTools) == 0 && h.capManager != nil {
		for _, def := range h.capManager.GetDefinitions() {
			if strings.TrimSpace(def.Name) != "" {
				allowedTools = append(allowedTools, def.Name)
			}
		}
		sort.Strings(allowedTools)
	}
	explicitUnrestricted := snap.ExplicitUnrestricted || (!snap.ExactToolScope && permMode == "full" && len(allowedTools) == 0)
	permScope := &TaskPermissionScope{
		PermissionMode:       permMode,
		AllowedTools:         allowedTools,
		ExplicitUnrestricted: explicitUnrestricted,
		AllowedEffects:       append([]capabilities.EffectKind(nil), snap.AllowedEffects...),
		TargetFiles:          append([]string(nil), snap.TargetFiles...),
		VerifyCmd:            strings.TrimSpace(snap.VerifyCmd),
		ScopeDigest:          capabilities.ExecutionDigest(map[string]any{"mode": permMode, "tools": allowedTools, "unrestricted": explicitUnrestricted, "targets": snap.TargetFiles, "verifyCmd": snap.VerifyCmd, "workspace": snap.WorkspaceRoot, "gen": wsGen}),
		Workspace:            snap.WorkspaceRoot,
		WorkspaceGeneration:  wsGen,
	}

	// Preserve tighter existing permission scope if already pinned (NEVER expand permissions on checkpoint update!)
	if existing != nil && existing.PermissionScope != nil {
		permScope = existing.PermissionScope
	}

	budget := &TaskBudgetState{
		MaxTokens:           snap.MaxTokens,
		UsedTokens:          snap.UsedTokens,
		MaxRequests:         snap.MaxRequests,
		UsedRequests:        snap.UsedRequests,
		MaxCostUSD:          snap.MaxCostUSD,
		UsedCostUSD:         snap.UsedCostUSD,
		ReservedTokens:      snap.ReservedTokens,
		ReservedRequests:    snap.ReservedRequests,
		ReservedCostUSD:     snap.ReservedCostUSD,
		UnknownUsagePending: snap.UnknownUsagePending,
	}
	if existing != nil && existing.Budget != nil {
		// Monotonic budget preservation: NEVER reset usage or loosen limits!
		if existing.Budget.MaxTokens > 0 && (budget.MaxTokens == 0 || existing.Budget.MaxTokens < budget.MaxTokens) {
			budget.MaxTokens = existing.Budget.MaxTokens
		}
		if existing.Budget.MaxRequests > 0 && (budget.MaxRequests == 0 || existing.Budget.MaxRequests < budget.MaxRequests) {
			budget.MaxRequests = existing.Budget.MaxRequests
		}
		if existing.Budget.MaxCostUSD > 0 && (budget.MaxCostUSD == 0 || existing.Budget.MaxCostUSD < budget.MaxCostUSD) {
			budget.MaxCostUSD = existing.Budget.MaxCostUSD
		}
		if existing.Budget.UsedTokens > budget.UsedTokens {
			budget.UsedTokens = existing.Budget.UsedTokens
		}
		if existing.Budget.UsedRequests > budget.UsedRequests {
			budget.UsedRequests = existing.Budget.UsedRequests
		}
		if existing.Budget.UsedCostUSD > budget.UsedCostUSD {
			budget.UsedCostUSD = existing.Budget.UsedCostUSD
		}
		if existing.Budget.Exhausted || budget.IsExhausted() {
			budget.Exhausted = true
		}
		if existing.Budget.UnknownUsagePending {
			budget.UnknownUsagePending = true
		}
	}
	if budget.IsExhausted() {
		budget.Exhausted = true
	}

	lastStepID := ""
	if len(completedSteps) > 0 {
		lastStepID = completedSteps[len(completedSteps)-1].ID
	}
	ctxSnap := &TaskContextSnapshot{NativeSeq: snap.NativeSeq, RequestID: snap.RequestID,
		Summary:              fmt.Sprintf("Objective=%q turn=%d/%d completed=%d pending=%d used_tokens=%d used_reqs=%d", snap.UserGoal, snap.Turn, snap.MaxTurns, len(completedSteps), len(pendingSteps), budget.UsedTokens, budget.UsedRequests),
		SystemPrompt:         snap.SystemPrompt,
		ConversationMessages: cloneBoundedConversationMessages(snap.ConversationMessages),
		ActiveMemoryIDs:      append([]string(nil), snap.ActiveMemoryIDs...),
		ActiveSkillIDs:       append([]string(nil), snap.ActiveSkillIDs...),
		ArtifactRefs:         append([]string(nil), snap.ArtifactRefs...),
		GoalLedger:           CloneGoalLedger(snap.GoalLedger),
		LastCompletedStepID:  lastStepID,
		LastTurn:             snap.Turn,
		MaxTurns:             snap.MaxTurns,
		CapturedAt:           now,
	}

	task := ResumableTask{
		TaskID:                    taskID,
		SessionID:                 snap.SessionID,
		Workspace:                 snap.WorkspaceRoot,
		WorkspaceGeneration:       wsGen,
		SourceBaselineFingerprint: sourceFP,
		ModelID:                   strings.TrimSpace(snap.ModelID),
		ProviderID:                strings.TrimSpace(snap.ProviderID),
		Objective:                 snap.UserGoal,
		CompletedSteps:            completedSteps,
		PendingSteps:              pendingSteps,
		OperationIDs:              opIDs,
		WALRefs:                   walRefs,
		Receipts:                  receipts,
		ContextSnapshot:           ctxSnap,
		PermissionScope:           permScope,
		Budget:                    budget,
		Status:                    state,
		LastError:                 snap.LastError,
		CreatedAt:                 now,
		UpdatedAt:                 now,
	}

	if existing != nil {
		task.CreatedAt = existing.CreatedAt
		if existing.ContextSnapshot != nil && existing.ContextSnapshot.NativeSeq > 0 && existing.LeaseInstanceID != "" {
			// Carry the fenced worker's pre-resume receipts into later checkpoints.
			seen := map[string]bool{}
			for _, op := range task.OperationIDs {
				seen[op] = true
			}
			for _, step := range existing.CompletedSteps {
				if !seen[step.OperationID] {
					task.CompletedSteps = append(task.CompletedSteps, step)
				}
			}
			for _, ref := range existing.WALRefs {
				if !seen[ref.OperationID] {
					task.WALRefs = append(task.WALRefs, ref)
				}
			}
			callIDs := make(map[string]bool, len(task.Receipts))
			for _, r := range task.Receipts {
				callIDs[r.CallID] = true
			}
			for _, r := range existing.Receipts {
				if !callIDs[r.CallID] {
					task.Receipts = append(task.Receipts, r)
				}
			}
			for _, op := range existing.OperationIDs {
				if !seen[op] {
					task.OperationIDs = append(task.OperationIDs, op)
				}
			}
		}
		task.Approval = existing.Approval
		task.ExecutionJournal = append([]TaskJournalEntry(nil), existing.ExecutionJournal...)
		task.FencingToken = existing.FencingToken + 1
		if task.Status == TaskStateResuming {
			task.LeaseOwnerPID = existing.LeaseOwnerPID
			task.LeaseInstanceID = existing.LeaseInstanceID
			task.LeaseAcquiredAt = existing.LeaseAcquiredAt
		}
		if task.ModelID == "" {
			task.ModelID = existing.ModelID
		}
		if task.ProviderID == "" {
			task.ProviderID = existing.ProviderID
		}
		if len(task.ContextSnapshot.ActiveMemoryIDs) == 0 && existing.ContextSnapshot != nil {
			task.ContextSnapshot.ActiveMemoryIDs = append([]string(nil), existing.ContextSnapshot.ActiveMemoryIDs...)
		}
		if len(task.ContextSnapshot.ActiveSkillIDs) == 0 && existing.ContextSnapshot != nil {
			task.ContextSnapshot.ActiveSkillIDs = append([]string(nil), existing.ContextSnapshot.ActiveSkillIDs...)
		}
	} else {
		task.FencingToken = 1
		if task.Status == TaskStateResuming && snap.LeaseInstanceID != "" {
			task.LeaseOwnerPID = osGetpid()
			task.LeaseInstanceID = snap.LeaseInstanceID
			task.LeaseAcquiredAt = now
		}
	}

	task.AppendJournal("CHECKPOINT_SAVED", "", lastStepID, fmt.Sprintf("runtime_checkpoint status=%s turn=%d completed=%d pending=%d tokens=%d reqs=%d", state, snap.Turn, len(completedSteps), len(pendingSteps), budget.UsedTokens, budget.UsedRequests))

	// Check test persistFault seam and use atomic CAS whenever available!
	rm.mu.Lock()
	fault := rm.persistFault
	rm.mu.Unlock()
	if fault != nil {
		if err := fault(); err != nil {
			wrapped := fmt.Errorf("CHECKPOINT_PERSIST_FAILED: %w", err)
			logger.Log("WARN", "Resumable", fmt.Sprintf("SaveCheckpoint fault for %s: %v", task.TaskID, wrapped))
			h.emit("error", snap.SessionID, fmt.Sprintf("RESUMABLE_CHECKPOINT_SAVE_FAILED: %v", wrapped))
			return wrapped
		}
	}
	if casStore, ok := rm.store.(CASResumableStore); ok {
		expectedToken := uint64(0)
		if existing != nil {
			expectedToken = existing.FencingToken
		}
		task.UpdatedAt = time.Now().UTC()
		task.Checksum = computeTaskChecksum(task)
		if err := casStore.SaveTaskCAS(task, expectedToken); err != nil {
			logger.Log("WARN", "Resumable", fmt.Sprintf("SaveTaskCAS failed for %s: %v", task.TaskID, err))
			h.emit("error", snap.SessionID, fmt.Sprintf("RESUMABLE_CHECKPOINT_SAVE_FAILED: %v", err))
			return err
		}
		return nil
	}
	if _, err := rm.SaveCheckpoint(task); err != nil {
		logger.Log("WARN", "Resumable", fmt.Sprintf("SaveCheckpoint failed for %s: %v", task.TaskID, err))
		h.emit("error", snap.SessionID, fmt.Sprintf("RESUMABLE_CHECKPOINT_SAVE_FAILED: %v", err))
		return err
	}
	return nil
}

var osGetpid = os.Getpid

func newLeaseInstanceID(pid int) string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("pid%d-%s", pid, hex.EncodeToString(b[:]))
}

// Resumable task lifecycle states (mapped conservatively to existing TTG outcomes).
const (
	TaskStateCompleted               = "COMPLETED"
	TaskStateAnswered                = "ANSWERED"
	TaskStatePartial                 = "PARTIAL"
	TaskStateProviderRateLimited     = "PROVIDER_RATE_LIMITED"
	TaskStatePaused                  = "PAUSED"
	TaskStateInterrupted             = "INTERRUPTED"
	TaskStateResuming                = "RESUMING"
	TaskStateAwaitingApproval        = "AWAITING_APPROVAL"
	TaskStateUnknownOutcome          = "UNKNOWN_OUTCOME"
	TaskStateBlockedStaleSource      = "BLOCKED_STALE_SOURCE"
	TaskStateBlockedExpiredAuthority = "BLOCKED_EXPIRED_AUTHORITY"
	TaskStateBudgetExhausted         = "BLOCKED_BUDGET_EXHAUSTED"
	TaskStateFailed                  = "FAILED"
	TaskStateCanceled                = "CANCELED"
)

// Recovery eligibility classifications.
const (
	EligibilitySafe                   = "ELIGIBLE_SAFE"
	EligibilityIdempotentOnly         = "ELIGIBLE_IDEMPOTENT_ONLY"
	EligibilityBlockedReconciliation  = "BLOCKED_RECONCILIATION_REQUIRED"
	EligibilityBlockedStaleSource     = "BLOCKED_STALE_SOURCE"
	EligibilityBlockedExpiredApproval = "BLOCKED_EXPIRED_AUTHORITY"
	EligibilityBlockedBudgetExhausted = "BLOCKED_BUDGET_EXHAUSTED"
	EligibilityNotResumable           = "NOT_RESUMABLE"
)

// WAL stage constants aligned with existing PreparedOperation / operation journal lifecycle.
const (
	WALStageBeforeIntent   = "BEFORE_INTENT"
	WALStageIntentRecorded = "INTENT_RECORDED"
	WALStageDispatched     = "DISPATCHED"
	WALStageCommitted      = "COMMITTED"
	WALStageFailed         = "FAILED"
	WALStageUnknown        = "UNKNOWN"
)

// WALReference links a resumable step to an entry in TTG's existing operation WAL/journal.
type WALReference struct {
	OperationID       string                     `json:"operationId"`
	Tool              string                     `json:"tool"`
	Stage             string                     `json:"stage"`
	Outcome           capabilities.EffectOutcome `json:"outcome"`
	Idempotent        bool                       `json:"idempotent"`
	HasExternalEffect bool                       `json:"hasExternalEffect"`
	HTTPModelPending  bool                       `json:"httpModelPending,omitempty"`
	SubprocessExited  bool                       `json:"subprocessExited,omitempty"`
	ReceiptPersisted  bool                       `json:"receiptPersisted,omitempty"`
	SourceFingerprint string                     `json:"sourceFingerprint,omitempty"`
	PreimageDigest    string                     `json:"preimageDigest,omitempty"`
	PostimageDigest   string                     `json:"postimageDigest,omitempty"`
	AuthorityGrantID  string                     `json:"authorityGrantId,omitempty"`
	CheckpointGen     uint64                     `json:"checkpointGen,omitempty"`
	RecordedAt        time.Time                  `json:"recordedAt"`
}

// TaskStep represents a single bounded step inside a resumable task with provenance bindings.
type TaskStep struct {
	ID                  string         `json:"id"`
	OperationID         string         `json:"operationId"`
	Tool                string         `json:"tool"`
	Arguments           map[string]any `json:"arguments,omitempty"`
	Summary             string         `json:"summary"`
	Idempotent          bool           `json:"idempotent"`
	HasExternalEffect   bool           `json:"hasExternalEffect"`
	Status              string         `json:"status"` // PENDING, COMPLETED, COMMITTED, UNKNOWN, FAILED, CANCELED
	ResultRef           string         `json:"resultRef,omitempty"`
	TargetPath          string         `json:"targetPath,omitempty"`
	PreimageSHA256      string         `json:"preimageSha256,omitempty"`
	PostimageSHA256     string         `json:"postimageSha256,omitempty"`
	WorkspaceGeneration uint64         `json:"workspaceGeneration,omitempty"`
	ReceiptDigest       string         `json:"receiptDigest,omitempty"`
}

// ApprovalBinding records the human authorization scope bound to a task.
// Persisted approval state is NEVER auto-extended or treated as live execution authority after expiry.
type ApprovalBinding struct {
	GrantID     string    `json:"grantId,omitempty"`
	ScopeDigest string    `json:"scopeDigest,omitempty"`
	ExpiresAt   time.Time `json:"expiresAt,omitempty"`
	Revoked     bool      `json:"revoked,omitempty"`
}

// TaskContextSnapshot persists bounded task context restored across pause/crash/restart boundaries.
type TaskContextSnapshot struct {
	NativeSeq            int              `json:"nativeSeq,omitempty"`
	RequestID            string           `json:"requestId,omitempty"`
	Summary              string           `json:"summary"`
	SystemPrompt         string           `json:"systemPrompt,omitempty"`
	ConversationMessages []map[string]any `json:"conversationMessages,omitempty"`
	ActiveMemoryIDs      []string         `json:"activeMemoryIds,omitempty"`
	ActiveSkillIDs       []string         `json:"activeSkillIds,omitempty"`
	ArtifactRefs         []string         `json:"artifactRefs,omitempty"`
	GoalLedger           *GoalLedger      `json:"goalLedger,omitempty"`
	LastCompletedStepID  string           `json:"lastCompletedStepId,omitempty"`
	LastTurn             int              `json:"lastTurn,omitempty"`
	MaxTurns             int              `json:"maxTurns,omitempty"`
	CapturedAt           time.Time        `json:"capturedAt,omitempty"`
}

// TaskPermissionScope pins the exact permission boundary granted when the task started.
// Permissions are preserved on resume, NEVER expanded, and fail closed when nil, empty (unless
// ExplicitUnrestricted=true), or revoked (P11-03).
type TaskPermissionScope struct {
	PermissionMode       string                    `json:"permissionMode"`
	AllowedTools         []string                  `json:"allowedTools,omitempty"`
	ExplicitUnrestricted bool                      `json:"explicitUnrestricted,omitempty"`
	AllowedEffects       []capabilities.EffectKind `json:"allowedEffects,omitempty"`
	TargetFiles          []string                  `json:"targetFiles,omitempty"`
	VerifyCmd            string                    `json:"verifyCmd,omitempty"`
	ScopeDigest          string                    `json:"scopeDigest,omitempty"`
	Workspace            string                    `json:"workspace,omitempty"`
	WorkspaceGeneration  uint64                    `json:"workspaceGeneration,omitempty"`
	Revoked              bool                      `json:"revoked,omitempty"`
	RevokedReason        string                    `json:"revokedReason,omitempty"`
}

// AllowsTool checks whether a canonical tool name is allowed by this pinned permission scope.
// Fails closed when scope is nil, revoked, or lacks an explicit tool allowlist / ExplicitUnrestricted grant.
func (p *TaskPermissionScope) AllowsTool(tool string) bool {
	if p == nil || p.Revoked {
		return false
	}
	want := strings.TrimSpace(tool)
	if want == "" {
		return false
	}
	if len(p.AllowedTools) == 0 {
		return p.ExplicitUnrestricted
	}
	for _, allowed := range p.AllowedTools {
		if strings.TrimSpace(allowed) == want {
			return true
		}
	}
	return false
}

// AuthorizeStep validates a step's tool, arguments, target path containment, workspace binding,
// and actual resolved capability effects against this pinned permission scope (P11-03).
func (p *TaskPermissionScope) AuthorizeStep(capMgr *capabilities.Manager, workspace string, step TaskStep) error {
	if p == nil {
		return fmt.Errorf("MISSING_PERMISSION_SCOPE: checkpoint lacks authoritative permission scope")
	}
	if p.Revoked {
		return fmt.Errorf("BLOCKED_EXPIRED_AUTHORITY: permission scope revoked (%s)", p.RevokedReason)
	}
	if !p.AllowsTool(step.Tool) {
		return fmt.Errorf("PERMISSION_SCOPE_DENIED: tool %q not permitted by pinned scope", step.Tool)
	}
	if p.Workspace != "" && workspace != "" && filepath.Clean(p.Workspace) != filepath.Clean(workspace) {
		return fmt.Errorf("PERMISSION_WORKSPACE_MISMATCH: scope=%s active=%s", p.Workspace, workspace)
	}
	// Resolve actual capability effects for tool + arguments
	effects := capabilities.ResolveToolCallEffects(capMgr, step.Tool, step.Arguments)
	if strings.EqualFold(strings.TrimSpace(p.PermissionMode), "read-only") {
		if !step.Idempotent || step.HasExternalEffect {
			return fmt.Errorf("PERMISSION_EFFECT_DENIED: read-only scope rejects non-idempotent/external step %s", step.ID)
		}
		for _, eff := range effects {
			if eff != capabilities.EffectRead {
				return fmt.Errorf("PERMISSION_EFFECT_DENIED: read-only scope rejects effect %q for tool %q", eff, step.Tool)
			}
		}
	}
	if len(p.AllowedEffects) > 0 {
		allowedSet := map[capabilities.EffectKind]bool{}
		for _, ae := range p.AllowedEffects {
			allowedSet[ae] = true
		}
		for _, eff := range effects {
			if !allowedSet[eff] {
				return fmt.Errorf("PERMISSION_EFFECT_DENIED: effect %q not allowed for tool %q", eff, step.Tool)
			}
		}
	}
	// Validate target paths in arguments / TargetPath stay inside workspace (no .. or absolute escape)
	ws := strings.TrimSpace(workspace)
	if ws == "" {
		ws = strings.TrimSpace(p.Workspace)
	}
	if ws != "" {
		checkPath := func(raw string) error {
			cand := strings.TrimSpace(raw)
			if cand == "" {
				return nil
			}
			absWS, err := filepath.Abs(ws)
			if err != nil {
				return fmt.Errorf("PERMISSION_WORKSPACE_INVALID: %w", err)
			}
			var target string
			if filepath.IsAbs(cand) {
				target = filepath.Clean(cand)
			} else {
				target = filepath.Join(absWS, filepath.Clean(cand))
			}
			absTarget, err := filepath.Abs(target)
			if err != nil {
				return fmt.Errorf("PERMISSION_TARGET_INVALID: %w", err)
			}
			rel, err := filepath.Rel(absWS, absTarget)
			if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				return fmt.Errorf("PERMISSION_TARGET_OUT_OF_WORKSPACE: %q escapes %s", cand, absWS)
			}
			// If target or parent exists on disk, also resolve symlinks to block symlink escape
			realWS, wErr := filepath.EvalSymlinks(absWS)
			if wErr != nil {
				realWS = absWS
			}
			if realTarget, tErr := filepath.EvalSymlinks(absTarget); tErr == nil {
				rRel, rErr := filepath.Rel(realWS, realTarget)
				if rErr != nil || rRel == ".." || strings.HasPrefix(rRel, ".."+string(filepath.Separator)) {
					return fmt.Errorf("PERMISSION_SYMLINK_ESCAPE_DENIED: %q resolves outside workspace", cand)
				}
			}
			return nil
		}
		if err := checkPath(step.TargetPath); err != nil {
			return err
		}
		for _, key := range []string{"path", "file_path", "target_path", "directory", "dir", "source", "destination", "dest"} {
			if v, ok := step.Arguments[key].(string); ok {
				if err := checkPath(v); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// TaskBudgetState enforces cumulative token/request/cost budget continuity with pre-dispatch
// reservation, durable post-response commit, and crash UNKNOWN usage reconciliation (P11-03).
// Budget counters are strictly monotonic and NEVER reset on resume or restart.
type TaskBudgetState struct {
	MaxTokens           int     `json:"maxTokens,omitempty"`
	UsedTokens          int     `json:"usedTokens,omitempty"`
	ReservedTokens      int     `json:"reservedTokens,omitempty"`
	MaxRequests         int     `json:"maxRequests,omitempty"`
	UsedRequests        int     `json:"usedRequests,omitempty"`
	ReservedRequests    int     `json:"reservedRequests,omitempty"`
	MaxCostUSD          float64 `json:"maxCostUsd,omitempty"`
	UsedCostUSD         float64 `json:"usedCostUsd,omitempty"`
	ReservedCostUSD     float64 `json:"reservedCostUsd,omitempty"`
	UnknownUsagePending bool    `json:"unknownUsagePending,omitempty"`
	Exhausted           bool    `json:"exhausted,omitempty"`
}

// IsExhausted reports whether any cumulative budget limit has been reached or exceeded.
func (b *TaskBudgetState) IsExhausted() bool {
	if b == nil {
		return false
	}
	if b.Exhausted {
		return true
	}
	if b.MaxTokens > 0 && (b.UsedTokens+b.ReservedTokens) >= b.MaxTokens {
		return true
	}
	if b.MaxRequests > 0 && (b.UsedRequests+b.ReservedRequests) >= b.MaxRequests {
		return true
	}
	if b.MaxCostUSD > 0 && (b.UsedCostUSD+b.ReservedCostUSD) >= b.MaxCostUSD {
		return true
	}
	return false
}

// Reserve holds budget capacity BEFORE dispatching a step or model request.
func (b *TaskBudgetState) Reserve(estTokens, estRequests int, estCostUSD float64) error {
	if b == nil {
		return nil
	}
	if b.UnknownUsagePending {
		return fmt.Errorf("BUDGET_UNKNOWN_USAGE_PENDING: prior crashed request usage requires reconciliation")
	}
	if b.IsExhausted() {
		b.Exhausted = true
		return fmt.Errorf("BUDGET_EXHAUSTED: cumulative task budget exhausted")
	}
	if b.MaxTokens > 0 && estTokens > 0 && (b.UsedTokens+b.ReservedTokens+estTokens) > b.MaxTokens {
		b.Exhausted = true
		return fmt.Errorf("BUDGET_EXHAUSTED: token reservation %d exceeds remaining (%d/%d)", estTokens, b.UsedTokens+b.ReservedTokens, b.MaxTokens)
	}
	if b.MaxRequests > 0 && estRequests > 0 && (b.UsedRequests+b.ReservedRequests+estRequests) > b.MaxRequests {
		b.Exhausted = true
		return fmt.Errorf("BUDGET_EXHAUSTED: request reservation %d exceeds remaining (%d/%d)", estRequests, b.UsedRequests+b.ReservedRequests, b.MaxRequests)
	}
	if b.MaxCostUSD > 0 && estCostUSD > 0 && (b.UsedCostUSD+b.ReservedCostUSD+estCostUSD) > b.MaxCostUSD {
		b.Exhausted = true
		return fmt.Errorf("BUDGET_EXHAUSTED: cost reservation %.6f exceeds remaining", estCostUSD)
	}
	if estTokens > 0 {
		b.ReservedTokens += estTokens
	}
	if estRequests > 0 {
		b.ReservedRequests += estRequests
	}
	if estCostUSD > 0 {
		b.ReservedCostUSD += estCostUSD
	}
	return nil
}

// CommitReservation releases a pre-dispatch reservation and commits actual usage monotonically.
func (b *TaskBudgetState) CommitReservation(resTokens, resRequests int, resCostUSD float64, actualTokens, actualRequests int, actualCostUSD float64) {
	if b == nil {
		return
	}
	if resTokens > 0 {
		b.ReservedTokens -= resTokens
		if b.ReservedTokens < 0 {
			b.ReservedTokens = 0
		}
	}
	if resRequests > 0 {
		b.ReservedRequests -= resRequests
		if b.ReservedRequests < 0 {
			b.ReservedRequests = 0
		}
	}
	if resCostUSD > 0 {
		b.ReservedCostUSD -= resCostUSD
		if b.ReservedCostUSD < 0 {
			b.ReservedCostUSD = 0
		}
	}
	b.Accumulate(actualTokens, actualRequests, actualCostUSD)
}

// ReconcileUnknownCrashUsage handles unsettled budget reservations left by an abrupt crash.
// Conservatively debits reserved budget into Used* and flags UnknownUsagePending so crashed
// in-flight requests can never bypass hard caps via repeated crash-and-retry loops.
func (b *TaskBudgetState) ReconcileUnknownCrashUsage() bool {
	if b == nil {
		return false
	}
	if b.ReservedTokens == 0 && b.ReservedRequests == 0 && b.ReservedCostUSD == 0 {
		return false
	}
	resTok, resReq, resCost := b.ReservedTokens, b.ReservedRequests, b.ReservedCostUSD
	b.ReservedTokens = 0
	b.ReservedRequests = 0
	b.ReservedCostUSD = 0
	b.Accumulate(resTok, resReq, resCost)
	b.UnknownUsagePending = true
	return true
}

// Accumulate monotonically adds usage without ever decrementing or resetting counters.
func (b *TaskBudgetState) Accumulate(addTokens, addRequests int, addCostUSD float64) {
	if b == nil {
		return
	}
	if addTokens > 0 {
		b.UsedTokens += addTokens
	}
	if addRequests > 0 {
		b.UsedRequests += addRequests
	}
	if addCostUSD > 0 {
		b.UsedCostUSD += addCostUSD
	}
	if b.IsExhausted() {
		b.Exhausted = true
	}
}

// TaskJournalEntry records an immutable execution lifecycle event inside the durable task journal.
type TaskJournalEntry struct {
	Seq          int       `json:"seq"`
	Timestamp    time.Time `json:"timestamp"`
	Event        string    `json:"event"`
	FencingToken uint64    `json:"fencingToken"`
	OperationID  string    `json:"operationId,omitempty"`
	StepID       string    `json:"stepId,omitempty"`
	PID          int       `json:"pid,omitempty"`
	Detail       string    `json:"detail,omitempty"`
}

// ResumableTask is the durable checkpointed record of an agent task.
// Deserializing this struct NEVER grants execution authority.
type ResumableTask struct {
	TaskID                    string               `json:"taskId"`
	SessionID                 string               `json:"sessionId"`
	Workspace                 string               `json:"workspace"`
	WorkspaceGeneration       uint64               `json:"workspaceGeneration,omitempty"`
	SourceBaselineFingerprint string               `json:"sourceBaselineFingerprint"`
	ModelID                   string               `json:"modelId,omitempty"`
	ProviderID                string               `json:"providerId,omitempty"`
	Objective                 string               `json:"objective"`
	CompletedSteps            []TaskStep           `json:"completedSteps"`
	PendingSteps              []TaskStep           `json:"pendingSteps"`
	OperationIDs              []string             `json:"operationIds"`
	WALRefs                   []WALReference       `json:"walRefs"`
	CheckpointID              string               `json:"checkpointId,omitempty"`
	Receipts                  []ExecutionReceipt   `json:"receipts"`
	Approval                  ApprovalBinding      `json:"approval"`
	ContextSnapshot           *TaskContextSnapshot `json:"contextSnapshot,omitempty"`
	PermissionScope           *TaskPermissionScope `json:"permissionScope,omitempty"`
	Budget                    *TaskBudgetState     `json:"budget,omitempty"`
	ExecutionJournal          []TaskJournalEntry   `json:"executionJournal,omitempty"`
	ToolResultRefs            []string             `json:"toolResultRefs"`
	RecoveryEligibility       string               `json:"recoveryEligibility"`
	Status                    string               `json:"status"`
	FencingToken              uint64               `json:"fencingToken"`
	LeaseOwnerPID             int                  `json:"leaseOwnerPid,omitempty"`
	LeaseInstanceID           string               `json:"leaseInstanceId,omitempty"`
	LeaseAcquiredAt           time.Time            `json:"leaseAcquiredAt,omitempty"`
	LastError                 string               `json:"lastError,omitempty"`
	Checksum                  string               `json:"checksum"`
	CreatedAt                 time.Time            `json:"createdAt"`
	UpdatedAt                 time.Time            `json:"updatedAt"`
}

// AppendJournal appends a timestamped lifecycle event to the task's durable execution journal.
func (t *ResumableTask) AppendJournal(event, opID, stepID, detail string) {
	if t == nil {
		return
	}
	t.ExecutionJournal = append(t.ExecutionJournal, TaskJournalEntry{
		Seq:          len(t.ExecutionJournal) + 1,
		Timestamp:    time.Now().UTC(),
		Event:        event,
		FencingToken: t.FencingToken,
		OperationID:  opID,
		StepID:       stepID,
		PID:          osGetpid(),
		Detail:       detail,
	})
}

// ResumePlan is the reviewable reconciliation plan shown to the user before resuming.
type ResumePlan struct {
	TaskID                    string               `json:"taskId"`
	CurrentStatus             string               `json:"currentStatus"`
	Eligibility               string               `json:"eligibility"`
	CanResumeAutomatically    bool                 `json:"canResumeAutomatically"`
	RequiresHumanApproval     bool                 `json:"requiresHumanApproval"`
	RequiresReconciliation    bool                 `json:"requiresReconciliation"`
	SourceMatches             bool                 `json:"sourceMatches"`
	AuthorityValid            bool                 `json:"authorityValid"`
	PermissionsValid          bool                 `json:"permissionsValid"`
	BudgetValid               bool                 `json:"budgetValid"`
	RestoredContext           *TaskContextSnapshot `json:"restoredContext,omitempty"`
	PermissionSnapshot        *TaskPermissionScope `json:"permissionSnapshot,omitempty"`
	BudgetSnapshot            *TaskBudgetState     `json:"budgetSnapshot,omitempty"`
	AlreadyCommittedSteps     []TaskStep           `json:"alreadyCommittedSteps"`
	SafePendingSteps          []TaskStep           `json:"safePendingSteps"`
	NonIdempotentPendingSteps []TaskStep           `json:"nonIdempotentPendingSteps"`
	UnknownEffectSteps        []TaskStep           `json:"unknownEffectSteps"`
	Warnings                  []string             `json:"warnings"`
	CheckpointID              string               `json:"checkpointId,omitempty"`
	FencingToken              uint64               `json:"fencingToken"`
	ReconcileDurationMS       int64                `json:"reconcileDurationMs"`
}

// ResumableStore persists and reloads ResumableTask records with integrity checks.
type ResumableStore interface {
	SaveTask(task ResumableTask) error
	GetTask(taskID string) (ResumableTask, error)
	ListTasks() ([]ResumableTask, error)
}

// CASResumableStore provides atomic cross-process compare-and-swap fencing backed by SQLite transactions.
type CASResumableStore interface {
	ResumableStore
	SaveTaskCAS(task ResumableTask, expectedFencingToken uint64) error
	VerifyLeaseOwner(taskID string, expectedFencingToken uint64, expectedPID int, expectedInstanceID string) error
}

// StepRunner executes a single step during controlled resume.
type StepRunner func(ctx context.Context, step TaskStep) (ExecutionReceipt, error)

// ResumableManager reconciles persisted tasks against existing WAL refs, checkpoints,
// and receipts, enforcing strict crash consistency and fencing.
type ResumableManager struct {
	store                ResumableStore
	mu                   sync.Mutex
	activeResume         map[string]bool
	persistFault         func() error              // test fault-injection seam
	beforeDispatchHook   func(step TaskStep)       // test-only barrier seam between VerifyLeaseOwner and runner()
	afterStepExecuteHook func(step TaskStep) error // test-only crash seam between runner() mutation and durable receipt commit
}

// NewResumableManager creates a ResumableManager over an existing SQLite or file store.
func NewResumableManager(store ResumableStore) *ResumableManager {
	return &ResumableManager{
		store:        store,
		activeResume: map[string]bool{},
	}
}

// SetPersistFault injects a storage fault for crash-consistency testing.
func (rm *ResumableManager) SetPersistFault(fn func() error) {
	rm.mu.Lock()
	defer rm.mu.Unlock()
	rm.persistFault = fn
}

// SetBeforeDispatchHook sets a test-only barrier invoked right before runner() executes a step.
func (rm *ResumableManager) SetBeforeDispatchHook(fn func(step TaskStep)) {
	rm.mu.Lock()
	defer rm.mu.Unlock()
	rm.beforeDispatchHook = fn
}

// SetAfterStepExecuteHook sets a test-only fault hook invoked AFTER runner() completes a step
// and BEFORE the durable receipt/commit checkpoint is persisted (for H3 crash-between-mutation-and-receipt testing).
func (rm *ResumableManager) SetAfterStepExecuteHook(fn func(step TaskStep) error) {
	rm.mu.Lock()
	defer rm.mu.Unlock()
	rm.afterStepExecuteHook = fn
}

func computeTaskChecksum(t ResumableTask) string {
	copyT := t
	copyT.Checksum = ""
	return capabilities.ExecutionDigest(copyT)
}

// VerifyTaskIntegrity checks whether a persisted ResumableTask matches its SHA-256 checksum.
func VerifyTaskIntegrity(t ResumableTask) bool {
	if t.Checksum == "" {
		return false
	}
	return computeTaskChecksum(t) == t.Checksum
}

// SaveCheckpoint persists a task snapshot atomically with monotonic fencing and checksum.
func (rm *ResumableManager) SaveCheckpoint(task ResumableTask) (ResumableTask, error) {
	rm.mu.Lock()
	fault := rm.persistFault
	rm.mu.Unlock()
	if fault != nil {
		if err := fault(); err != nil {
			return task, fmt.Errorf("CHECKPOINT_PERSIST_FAILED: %w", err)
		}
	}
	task.UpdatedAt = time.Now().UTC()
	if task.CreatedAt.IsZero() {
		task.CreatedAt = task.UpdatedAt
	}
	task.Checksum = computeTaskChecksum(task)
	if rm.store != nil {
		if err := rm.store.SaveTask(task); err != nil {
			return task, err
		}
	}
	return task, nil
}

// PlanRecovery inspects a persisted task after restart, reconciles WAL references and receipts,
// checks source baseline and authorization expiry, and produces a reviewable ResumePlan.
// It NEVER replays effects or mutates external state.
func (rm *ResumableManager) PlanRecovery(taskID, currentSourceFingerprint string, now time.Time) (ResumePlan, ResumableTask, error) {
	start := time.Now()
	if rm.store == nil {
		return ResumePlan{}, ResumableTask{}, fmt.Errorf("RESUMABLE_STORE_UNAVAILABLE")
	}
	task, err := rm.store.GetTask(taskID)
	if err != nil {
		return ResumePlan{
			TaskID:                 taskID,
			CurrentStatus:          TaskStateUnknownOutcome,
			Eligibility:            EligibilityBlockedReconciliation,
			RequiresReconciliation: true,
			Warnings:               []string{"CORRUPT_OR_MISSING_CHECKPOINT: " + err.Error()},
		}, ResumableTask{}, err
	}

	hasExplicitScope := task.PermissionScope != nil &&
		!task.PermissionScope.Revoked &&
		(len(task.PermissionScope.AllowedTools) > 0 || task.PermissionScope.ExplicitUnrestricted)
	budgetValid := task.Budget == nil || (!task.Budget.IsExhausted() && !task.Budget.UnknownUsagePending)
	plan := ResumePlan{
		TaskID:                    task.TaskID,
		CurrentStatus:             task.Status,
		CheckpointID:              task.CheckpointID,
		FencingToken:              task.FencingToken,
		BudgetValid:               budgetValid,
		PermissionsValid:          hasExplicitScope,
		RestoredContext:           task.ContextSnapshot,
		PermissionSnapshot:        task.PermissionScope,
		BudgetSnapshot:            task.Budget,
		AlreadyCommittedSteps:     []TaskStep{},
		SafePendingSteps:          []TaskStep{},
		NonIdempotentPendingSteps: []TaskStep{},
		UnknownEffectSteps:        []TaskStep{},
		Warnings:                  []string{},
	}

	// Terminal states or an active cross-process RESUMING lease cannot be resumed concurrently
	if task.Status == TaskStateCompleted || task.Status == TaskStateAnswered || task.Status == TaskStateCanceled {
		plan.Eligibility = EligibilityNotResumable
		plan.Warnings = append(plan.Warnings, fmt.Sprintf("TASK_TERMINAL_%s: resume disabled", task.Status))
		plan.ReconcileDurationMS = time.Since(start).Milliseconds()
		return plan, task, nil
	}
	if task.Status == TaskStateResuming {
		plan.CurrentStatus = TaskStateResuming
		plan.Eligibility = EligibilityBlockedReconciliation
		plan.RequiresReconciliation = true
		plan.Warnings = append(plan.Warnings, "CONCURRENT_RESUME_LEASE_ACTIVE: another OS process holds the active resume lease")
		plan.ReconcileDurationMS = time.Since(start).Milliseconds()
		return plan, task, nil
	}

	// Check cumulative budget continuity & crash UNKNOWN usage — NEVER reset budget on resume (P11-03)
	if task.Budget != nil && task.Budget.UnknownUsagePending {
		plan.CurrentStatus = TaskStateUnknownOutcome
		plan.Eligibility = EligibilityBlockedReconciliation
		plan.RequiresReconciliation = true
		plan.Warnings = append(plan.Warnings, "BUDGET_UNKNOWN_USAGE_PENDING: prior crashed request usage requires explicit reconciliation")
	} else if !plan.BudgetValid {
		plan.CurrentStatus = TaskStateBudgetExhausted
		plan.Eligibility = EligibilityBlockedBudgetExhausted
		plan.Warnings = append(plan.Warnings, "BUDGET_EXHAUSTED: cumulative token/request/cost budget exhausted; budget is never reset on resume")
	}

	// Check source baseline identity (R06)
	plan.SourceMatches = task.SourceBaselineFingerprint != "" && currentSourceFingerprint != "" && task.SourceBaselineFingerprint == currentSourceFingerprint
	if !plan.SourceMatches {
		if plan.Eligibility == "" {
			plan.CurrentStatus = TaskStateBlockedStaleSource
			plan.Eligibility = EligibilityBlockedStaleSource
		}
		plan.RequiresReconciliation = true
		plan.Warnings = append(plan.Warnings, fmt.Sprintf("BLOCKED_STALE_SOURCE: baseline %s differs from current workspace %s; stale baseline cannot be resumed", task.SourceBaselineFingerprint, currentSourceFingerprint))
	}

	// Check authorization scope expiry & permission revocation/completeness (P11-03) — fail closed on missing/empty legacy scope!
	if task.PermissionScope == nil {
		plan.Warnings = append(plan.Warnings, "MISSING_PERMISSION_SCOPE: legacy or unpinned checkpoint lacks authoritative permission scope; fail closed")
	} else if !task.PermissionScope.Revoked && len(task.PermissionScope.AllowedTools) == 0 && !task.PermissionScope.ExplicitUnrestricted {
		plan.Warnings = append(plan.Warnings, "EMPTY_PERMISSION_SCOPE: empty AllowedTools without ExplicitUnrestricted grant; fail closed")
	}
	plan.AuthorityValid = !task.Approval.Revoked &&
		(task.Approval.ExpiresAt.IsZero() || now.Before(task.Approval.ExpiresAt)) &&
		plan.PermissionsValid
	if !plan.AuthorityValid {
		if plan.Eligibility == "" {
			plan.CurrentStatus = TaskStateBlockedExpiredAuthority
			plan.Eligibility = EligibilityBlockedExpiredApproval
		}
		plan.RequiresHumanApproval = true
		plan.Warnings = append(plan.Warnings, "BLOCKED_EXPIRED_AUTHORITY: prior approval or permission scope missing, expired, or revoked; explicit new approval required")
	}

	// Index existing WAL references and receipts by OperationID
	walByOp := map[string]WALReference{}
	for _, w := range task.WALRefs {
		walByOp[w.OperationID] = w
	}
	receiptByOp := map[string]ExecutionReceipt{}
	for _, r := range task.Receipts {
		if r.Operation != nil && r.Operation.OperationID != "" {
			receiptByOp[r.Operation.OperationID] = r
		}
	}

	// Reconcile each pending step against WAL & Receipts with strict integrity/provenance validation.
	// Never skip a step merely because a receipt shares OperationID; FAILED/UNKNOWN/forged/mismatched
	// evidence must NEVER be promoted to COMMITTED.
	for _, step := range task.PendingSteps {
		wal, hasWAL := walByOp[step.OperationID]
		rec, hasRec := receiptByOp[step.OperationID]

		classification, reason := reconcileStepEvidence(task, step, wal, hasWAL, rec, hasRec)
		switch classification {
		case "COMMITTED":
			step.Status = "COMMITTED"
			plan.AlreadyCommittedSteps = append(plan.AlreadyCommittedSteps, step)
			plan.Warnings = append(plan.Warnings, fmt.Sprintf("RECONCILED_ALREADY_COMMITTED: step %s (%s) verified committed (%s); skipping replay", step.ID, step.OperationID, reason))
		case "UNKNOWN":
			step.Status = "UNKNOWN"
			plan.UnknownEffectSteps = append(plan.UnknownEffectSteps, step)
			plan.RequiresReconciliation = true
			plan.Warnings = append(plan.Warnings, fmt.Sprintf("UNKNOWN_OUTCOME: step %s (%s) quarantined (%s); automatic replay forbidden", step.ID, step.OperationID, reason))
		default:
			// Enforce pinned permission scope including tool, arguments, target containment, and effects (P11-03)
			if authErr := task.PermissionScope.AuthorizeStep(nil, task.Workspace, step); authErr != nil {
				plan.PermissionsValid = false
				plan.AuthorityValid = false
				plan.RequiresHumanApproval = true
				plan.Warnings = append(plan.Warnings, authErr.Error())
			}
			if step.Idempotent && !step.HasExternalEffect {
				plan.SafePendingSteps = append(plan.SafePendingSteps, step)
			} else {
				plan.NonIdempotentPendingSteps = append(plan.NonIdempotentPendingSteps, step)
				plan.RequiresHumanApproval = true
			}
		}
	}

	hasAutonomousContinuation := task.ContextSnapshot != nil && (task.ContextSnapshot.NativeSeq > 0 || len(task.ContextSnapshot.ConversationMessages) > 0) &&
		(task.Status == TaskStatePaused || task.Status == TaskStateInterrupted || task.Status == TaskStateAwaitingApproval)

	// Finalize eligibility & status conservatively
	switch {
	case len(plan.UnknownEffectSteps) > 0 || (task.Budget != nil && task.Budget.UnknownUsagePending):
		plan.CurrentStatus = TaskStateUnknownOutcome
		plan.Eligibility = EligibilityBlockedReconciliation
		plan.CanResumeAutomatically = false
	case !plan.BudgetValid:
		plan.CurrentStatus = TaskStateBudgetExhausted
		plan.Eligibility = EligibilityBlockedBudgetExhausted
		plan.CanResumeAutomatically = false
	case !plan.SourceMatches:
		plan.CurrentStatus = TaskStateBlockedStaleSource
		plan.Eligibility = EligibilityBlockedStaleSource
		plan.CanResumeAutomatically = false
	case !plan.AuthorityValid || !plan.PermissionsValid:
		plan.CurrentStatus = TaskStateBlockedExpiredAuthority
		plan.Eligibility = EligibilityBlockedExpiredApproval
		plan.CanResumeAutomatically = false
	case len(plan.NonIdempotentPendingSteps) > 0:
		plan.Eligibility = EligibilitySafe
		plan.CanResumeAutomatically = false
		plan.RequiresHumanApproval = true
	case hasAutonomousContinuation && task.ContextSnapshot.NativeSeq > 0 && task.PermissionScope.PermissionMode != "read-only":
		// A prior committed receipt cannot authorize future native model calls.
		plan.Eligibility = EligibilitySafe
		plan.CanResumeAutomatically = false
		plan.RequiresHumanApproval = true
	case len(plan.SafePendingSteps) > 0 || len(plan.AlreadyCommittedSteps) > 0:
		plan.Eligibility = EligibilityIdempotentOnly
		plan.CanResumeAutomatically = true
	case hasAutonomousContinuation:
		if task.PermissionScope != nil && strings.EqualFold(task.PermissionScope.PermissionMode, "read-only") {
			plan.Eligibility = EligibilityIdempotentOnly
			plan.CanResumeAutomatically = true
		} else {
			plan.Eligibility = EligibilitySafe
			plan.CanResumeAutomatically = false
			plan.RequiresHumanApproval = true
		}
	default:
		plan.Eligibility = EligibilityNotResumable
	}

	plan.ReconcileDurationMS = time.Since(start).Milliseconds()
	return plan, task, nil
}

func upsertWALRef(task *ResumableTask, ref WALReference) {
	if task == nil {
		return
	}
	for i := range task.WALRefs {
		if task.WALRefs[i].OperationID == ref.OperationID {
			task.WALRefs[i] = ref
			return
		}
	}
	task.WALRefs = append(task.WALRefs, ref)
}

func sha256HexBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// verifyLocalStepPostimageOnDisk checks whether a non-external workspace file step
// already landed its exact expected postimage on disk before a crash between mutation
// and durable receipt commit. Enforces strict workspace containment (no symlink/path escape).
func verifyLocalStepPostimageOnDisk(workspace, relTarget, expectedPostSHA string) bool {
	ws := strings.TrimSpace(workspace)
	rel := strings.TrimSpace(relTarget)
	exp := strings.TrimSpace(strings.TrimPrefix(strings.ToLower(expectedPostSHA), "sha256:"))
	if ws == "" || rel == "" || exp == "" || filepath.IsAbs(rel) {
		return false
	}
	absWS, err := filepath.Abs(ws)
	if err != nil {
		return false
	}
	cleanRel := filepath.Clean(rel)
	if cleanRel == "." || cleanRel == ".." || strings.HasPrefix(cleanRel, ".."+string(filepath.Separator)) {
		return false
	}
	target := filepath.Join(absWS, cleanRel)
	absTarget, err := filepath.Abs(target)
	if err != nil {
		return false
	}
	realWS, err := filepath.EvalSymlinks(absWS)
	if err != nil {
		realWS = absWS
	}
	realTarget, err := filepath.EvalSymlinks(absTarget)
	if err != nil {
		return false
	}
	relCheck, err := filepath.Rel(realWS, realTarget)
	if err != nil || relCheck == ".." || strings.HasPrefix(relCheck, ".."+string(filepath.Separator)) {
		return false
	}
	raw, err := os.ReadFile(realTarget)
	if err != nil {
		return false
	}
	return sha256HexBytes(raw) == exp
}

func parseReceiptIntMeta(rec ExecutionReceipt, key string) int {
	if rec.Metadata == nil {
		return 0
	}
	v, err := strconv.Atoi(strings.TrimSpace(rec.Metadata[key]))
	if err != nil || v < 0 {
		return 0
	}
	return v
}

func parseReceiptFloatMeta(rec ExecutionReceipt, key string) float64 {
	if rec.Metadata == nil {
		return 0
	}
	v, err := strconv.ParseFloat(strings.TrimSpace(rec.Metadata[key]), 64)
	if err != nil || v < 0 {
		return 0
	}
	return v
}

// ValidateExecutionReceiptForCommit strictly validates a step execution receipt BEFORE
// transitioning WAL to WALStageCommitted (P11-02). Never infers nil error == success.
// Returns ("UNKNOWN", err) when the step outcome is ambiguous/partial/mutating-invalid and
// must be quarantined to UNKNOWN_OUTCOME (no automatic retry), ("FAILED", err) for definite
// non-committed failures, or ("", nil) when proven valid.
func ValidateExecutionReceiptForCommit(task ResumableTask, step TaskStep, rec ExecutionReceipt) (string, error) {
	ambiguousClass := "FAILED"
	if !step.Idempotent || step.HasExternalEffect {
		ambiguousClass = "UNKNOWN"
	}
	if rec.Operation == nil || strings.TrimSpace(rec.Operation.OperationID) == "" {
		return ambiguousClass, fmt.Errorf("EMPTY_OR_MISSING_RECEIPT: step %s returned empty receipt without operation metadata", step.ID)
	}
	if strings.TrimSpace(rec.Operation.TaskID) == "" || (task.TaskID != "" && rec.Operation.TaskID != task.TaskID) {
		return "UNKNOWN", fmt.Errorf("RECEIPT_TASK_ID_MISMATCH: got %q want %q", rec.Operation.TaskID, task.TaskID)
	}
	if rec.Operation.OperationID != step.OperationID {
		return "UNKNOWN", fmt.Errorf("RECEIPT_OPERATION_ID_MISMATCH: got %q want %q", rec.Operation.OperationID, step.OperationID)
	}
	if strings.TrimSpace(rec.ToolID) == "" || (step.Tool != "" && rec.ToolID != step.Tool) {
		return "UNKNOWN", fmt.Errorf("RECEIPT_TOOL_MISMATCH: got %q want %q", rec.ToolID, step.Tool)
	}
	if rec.Metadata != nil && strings.EqualFold(strings.TrimSpace(rec.Metadata["partial_side_effect"]), "true") {
		return "UNKNOWN", fmt.Errorf("PARTIAL_SIDE_EFFECT_QUARANTINED: step %s reported partial side effect", step.ID)
	}
	if rec.Outcome == capabilities.OutcomeUnknown {
		return "UNKNOWN", fmt.Errorf("RECEIPT_OUTCOME_UNKNOWN: step %s outcome unknown", step.ID)
	}
	if strings.TrimSpace(string(rec.Outcome)) == "" {
		return ambiguousClass, fmt.Errorf("RECEIPT_EMPTY_OUTCOME: step %s returned empty outcome", step.ID)
	}
	if rec.Outcome == capabilities.OutcomeFailed {
		if step.HasExternalEffect {
			return "UNKNOWN", fmt.Errorf("EXTERNAL_EFFECT_FAILED_REQUIRES_RECONCILIATION: step %s", step.ID)
		}
		return "FAILED", fmt.Errorf("RECEIPT_OUTCOME_FAILED: %s", rec.Error)
	}
	if rec.Outcome != capabilities.OutcomeCommitted && rec.Outcome != capabilities.OutcomeNoEffect {
		return ambiguousClass, fmt.Errorf("RECEIPT_INVALID_OUTCOME: %q", rec.Outcome)
	}
	if strings.TrimSpace(rec.Error) != "" || !rec.Success {
		return ambiguousClass, fmt.Errorf("RECEIPT_NOT_SUCCESSFUL: success=%v err=%q", rec.Success, rec.Error)
	}
	requiresVerification := !step.Idempotent || step.HasExternalEffect || rec.Outcome == capabilities.OutcomeCommitted
	if requiresVerification && !rec.Verified {
		return ambiguousClass, fmt.Errorf("RECEIPT_UNVERIFIED: step %s requires verified execution receipt", step.ID)
	}
	if rec.Metadata != nil {
		if wantDigest := strings.TrimSpace(rec.Metadata["expectedReceiptDigest"]); wantDigest != "" {
			gotDigest := strings.TrimSpace(rec.Metadata["receiptDigest"])
			if gotDigest == "" || gotDigest != wantDigest {
				return "UNKNOWN", fmt.Errorf("RECEIPT_DIGEST_MISMATCH: got %q want %q", gotDigest, wantDigest)
			}
		}
		if recDigest := strings.TrimSpace(rec.Metadata["receiptDigest"]); recDigest != "" && strings.TrimSpace(rec.Metadata["expectedReceiptDigest"]) == "" {
			// Verify deterministic binding digest when caller supplied receiptDigest against canonical fields
			expected := capabilities.ExecutionDigest(map[string]any{
				"taskId":      task.TaskID,
				"operationId": step.OperationID,
				"toolId":      step.Tool,
				"outcome":     string(rec.Outcome),
			})
			if recDigest != expected && !strings.HasPrefix(recDigest, "sha256:") {
				return "UNKNOWN", fmt.Errorf("RECEIPT_DIGEST_MISMATCH: invalid digest %q", recDigest)
			}
			if recDigest != expected {
				return "UNKNOWN", fmt.Errorf("RECEIPT_DIGEST_MISMATCH: got %q want %q", recDigest, expected)
			}
		}
		if step.PostimageSHA256 != "" {
			if recPost := strings.TrimSpace(rec.Metadata["postimageSha256"]); recPost != "" && !strings.EqualFold(recPost, step.PostimageSHA256) {
				return "UNKNOWN", fmt.Errorf("RECEIPT_POSTIMAGE_DIGEST_MISMATCH: got %q want %q", recPost, step.PostimageSHA256)
			}
		}
	}
	return "", nil
}

// Resume executes only proven-safe pending steps with strict fencing (no concurrent resume, R08),
// skipping already-committed steps (R04), enforcing budget reservation & permission continuity (P11-03),
// strict receipt validation before WALStageCommitted (P11-02), persisting step-by-step durable WAL +
// checkpoints, and refusing UNKNOWN_OUTCOME / stale / expired tasks.
func (rm *ResumableManager) Resume(ctx context.Context, taskID, currentSourceFingerprint string, now time.Time, humanApproved bool, runner StepRunner) (ResumableTask, ResumePlan, error) {
	rm.mu.Lock()
	if rm.activeResume[taskID] {
		rm.mu.Unlock()
		return ResumableTask{}, ResumePlan{}, fmt.Errorf("CONCURRENT_RESUME_REJECTED: task %s is already resuming", taskID)
	}
	rm.activeResume[taskID] = true
	rm.mu.Unlock()
	defer func() {
		rm.mu.Lock()
		delete(rm.activeResume, taskID)
		rm.mu.Unlock()
	}()

	plan, task, err := rm.PlanRecovery(taskID, currentSourceFingerprint, now)
	if err != nil {
		return task, plan, err
	}
	if plan.Eligibility == EligibilityNotResumable {
		return task, plan, fmt.Errorf("TASK_NOT_RESUMABLE: %s", plan.CurrentStatus)
	}
	if task.Budget != nil && task.Budget.UnknownUsagePending {
		task.Status = TaskStateUnknownOutcome
		task.RecoveryEligibility = EligibilityBlockedReconciliation
		_, _ = rm.SaveCheckpoint(task)
		return task, plan, fmt.Errorf("BUDGET_UNKNOWN_USAGE_PENDING: prior crashed request usage requires reconciliation")
	}
	if plan.Eligibility == EligibilityBlockedBudgetExhausted || !plan.BudgetValid {
		task.Status = TaskStateBudgetExhausted
		task.RecoveryEligibility = EligibilityBlockedBudgetExhausted
		task.AppendJournal("BUDGET_EXHAUSTED", "", "", "resume blocked: cumulative budget exhausted")
		_, _ = rm.SaveCheckpoint(task)
		return task, plan, fmt.Errorf("BUDGET_EXHAUSTED: cumulative task budget exhausted; budget is never reset on resume")
	}
	if plan.Eligibility == EligibilityBlockedStaleSource {
		task.Status = TaskStateBlockedStaleSource
		task.RecoveryEligibility = EligibilityBlockedStaleSource
		_, _ = rm.SaveCheckpoint(task)
		return task, plan, fmt.Errorf("BLOCKED_STALE_SOURCE")
	}
	if plan.Eligibility == EligibilityBlockedExpiredApproval {
		task.Status = TaskStateBlockedExpiredAuthority
		task.RecoveryEligibility = EligibilityBlockedExpiredApproval
		task.AppendJournal("PERMISSION_REVOKED", "", "", "resume blocked: approval or permission scope missing/expired/revoked")
		_, _ = rm.SaveCheckpoint(task)
		return task, plan, fmt.Errorf("BLOCKED_EXPIRED_AUTHORITY")
	}
	if plan.Eligibility == EligibilityBlockedReconciliation || len(plan.UnknownEffectSteps) > 0 {
		if plan.CurrentStatus == TaskStateResuming {
			return task, plan, fmt.Errorf("CONCURRENT_RESUME_LEASE_ACTIVE: task %s is actively resuming in another process", taskID)
		}
		task.Status = TaskStateUnknownOutcome
		task.RecoveryEligibility = EligibilityBlockedReconciliation
		_, _ = rm.SaveCheckpoint(task)
		return task, plan, fmt.Errorf("UNKNOWN_OUTCOME: external effect reconciliation required before resume")
	}
	if plan.RequiresHumanApproval && !humanApproved {
		task.Status = TaskStateAwaitingApproval
		_, _ = rm.SaveCheckpoint(task)
		return task, plan, fmt.Errorf("AWAITING_APPROVAL: non-idempotent steps require explicit human approval")
	}

	// Acquire atomic cross-process CAS fence BEFORE executing any step (prevents split-brain across OS processes).
	expectedToken := task.FencingToken
	task.FencingToken++
	committedSet := map[string]bool{}
	for _, cs := range plan.AlreadyCommittedSteps {
		committedSet[cs.ID] = true
		task.CompletedSteps = append(task.CompletedSteps, cs)
		task.AppendJournal("STEP_RECONCILED_ALREADY_COMMITTED", cs.OperationID, cs.ID, "skipped already-committed step")
	}
	remaining := []TaskStep{}
	for _, ps := range task.PendingSteps {
		if !committedSet[ps.ID] {
			remaining = append(remaining, ps)
		}
	}
	task.PendingSteps = remaining
	task.AppendJournal("RESUMING_LEASE_ACQUIRED", "", "", fmt.Sprintf("pending=%d completed=%d", len(task.PendingSteps), len(task.CompletedSteps)))

	persistCAS := func() error {
		if casStore, ok := rm.store.(CASResumableStore); ok {
			rm.mu.Lock()
			fault := rm.persistFault
			rm.mu.Unlock()
			if fault != nil {
				if fErr := fault(); fErr != nil {
					return fmt.Errorf("CHECKPOINT_PERSIST_FAILED: %w", fErr)
				}
			}
			task.FencingToken++
			task.UpdatedAt = time.Now().UTC()
			if task.CreatedAt.IsZero() {
				task.CreatedAt = task.UpdatedAt
			}
			task.Checksum = computeTaskChecksum(task)
			if err := casStore.SaveTaskCAS(task, expectedToken); err != nil {
				return err
			}
			expectedToken = task.FencingToken
			return nil
		}
		saved, sErr := rm.SaveCheckpoint(task)
		if sErr != nil {
			return sErr
		}
		task = saved
		return nil
	}

	if casStore, ok := rm.store.(CASResumableStore); ok {
		task.Status = TaskStateResuming
		task.LeaseOwnerPID = osGetpid()
		task.LeaseInstanceID = newLeaseInstanceID(task.LeaseOwnerPID)
		task.LeaseAcquiredAt = time.Now().UTC()
		task.UpdatedAt = task.LeaseAcquiredAt
		if task.CreatedAt.IsZero() {
			task.CreatedAt = task.UpdatedAt
		}
		task.Checksum = computeTaskChecksum(task)
		if err := casStore.SaveTaskCAS(task, expectedToken); err != nil {
			return task, plan, err
		}
		expectedToken = task.FencingToken
	}

	pendingQueue := append([]TaskStep(nil), task.PendingSteps...)
	interruptedDuringRun := false
	failedOrUnknown := false
	var stepFailureErr error
	for i := 0; i < len(pendingQueue); i++ {
		step := pendingQueue[i]
		if ctx != nil && ctx.Err() != nil {
			task.Status = TaskStateInterrupted
			task.LastError = ctx.Err().Error()
			task.PendingSteps = append([]TaskStep(nil), pendingQueue[i:]...)
			task.AppendJournal("INTERRUPTED", step.OperationID, step.ID, ctx.Err().Error())
			interruptedDuringRun = true
			break
		}
		if runner == nil {
			task.PendingSteps = append([]TaskStep(nil), pendingQueue[i:]...)
			break
		}
		if casStore, ok := rm.store.(CASResumableStore); ok {
			if leaseErr := casStore.VerifyLeaseOwner(task.TaskID, expectedToken, task.LeaseOwnerPID, task.LeaseInstanceID); leaseErr != nil {
				return task, plan, fmt.Errorf("STALE_LEASE_GENERATION_ABORTED: %w", leaseErr)
			}
		}
		// Full canonical permission scope validation BEFORE dispatch (P11-03)
		if authErr := task.PermissionScope.AuthorizeStep(nil, task.Workspace, step); authErr != nil {
			task.Status = TaskStateBlockedExpiredAuthority
			task.RecoveryEligibility = EligibilityBlockedExpiredApproval
			task.LastError = authErr.Error()
			task.PendingSteps = append([]TaskStep(nil), pendingQueue[i:]...)
			task.AppendJournal("PERMISSION_REVOKED", step.OperationID, step.ID, authErr.Error())
			_ = persistCAS()
			return task, plan, authErr
		}
		// Pre-dispatch budget reservation persisted durably BEFORE runner() (P11-03)
		reservedReq := 0
		if task.Budget != nil {
			if task.Budget.MaxRequests > 0 {
				reservedReq = 1
			}
			if resErr := task.Budget.Reserve(0, reservedReq, 0); resErr != nil {
				task.Status = TaskStateBudgetExhausted
				task.RecoveryEligibility = EligibilityBlockedBudgetExhausted
				task.LastError = resErr.Error()
				task.PendingSteps = append([]TaskStep(nil), pendingQueue[i:]...)
				task.AppendJournal("BUDGET_EXHAUSTED", step.OperationID, step.ID, resErr.Error())
				_ = persistCAS()
				return task, plan, resErr
			}
		}

		rm.mu.Lock()
		hook := rm.beforeDispatchHook
		afterHook := rm.afterStepExecuteHook
		rm.mu.Unlock()
		if hook != nil {
			hook(step)
		}

		// Persist durable WALStageDispatched + budget reservation BEFORE invoking runner()
		upsertWALRef(&task, WALReference{
			OperationID:       step.OperationID,
			Tool:              step.Tool,
			Stage:             WALStageDispatched,
			Outcome:           capabilities.OutcomeUnknown,
			Idempotent:        step.Idempotent,
			HasExternalEffect: step.HasExternalEffect,
			ReceiptPersisted:  false,
			SourceFingerprint: task.SourceBaselineFingerprint,
			PreimageDigest:    step.PreimageSHA256,
			PostimageDigest:   step.PostimageSHA256,
			AuthorityGrantID:  task.Approval.GrantID,
			CheckpointGen:     task.FencingToken + 1,
			RecordedAt:        time.Now().UTC(),
		})
		task.PendingSteps = append([]TaskStep(nil), pendingQueue[i:]...)
		task.AppendJournal("STEP_DISPATCHED", step.OperationID, step.ID, step.Tool)
		if err := persistCAS(); err != nil {
			return task, plan, err
		}

		rec, runErr := runner(ctx, step)
		if afterHook != nil {
			if crashErr := afterHook(step); crashErr != nil {
				return task, plan, crashErr
			}
		}

		if rec.Operation != nil && rec.Operation.OperationID != "" {
			task.Receipts = append(task.Receipts, rec)
		}
		if task.Budget != nil {
			addTok := parseReceiptIntMeta(rec, "tokens_used")
			addReq := parseReceiptIntMeta(rec, "requests_used")
			addCost := parseReceiptFloatMeta(rec, "cost_usd")
			task.Budget.CommitReservation(0, reservedReq, 0, addTok, addReq, addCost)
		}

		// Strict receipt validation BEFORE WALStageCommitted (P11-02):
		// NEVER infer nil error == execution success!
		valClass, valErr := "", error(nil)
		if runErr == nil {
			valClass, valErr = ValidateExecutionReceiptForCommit(task, step, rec)
		} else {
			if rec.Outcome == capabilities.OutcomeUnknown || step.HasExternalEffect {
				valClass = "UNKNOWN"
			} else {
				valClass = "FAILED"
			}
			valErr = runErr
		}

		if valErr != nil {
			failedOrUnknown = true
			stepFailureErr = valErr
			walStage := WALStageFailed
			walOutcome := capabilities.OutcomeFailed
			if valClass == "UNKNOWN" {
				task.Status = TaskStateUnknownOutcome
				task.RecoveryEligibility = EligibilityBlockedReconciliation
				walStage = WALStageUnknown
				walOutcome = capabilities.OutcomeUnknown
				task.AppendJournal("STEP_UNKNOWN_QUARANTINED", step.OperationID, step.ID, valErr.Error())
			} else {
				task.Status = TaskStateFailed
				task.AppendJournal("STEP_FAILED", step.OperationID, step.ID, valErr.Error())
			}
			upsertWALRef(&task, WALReference{
				OperationID:       step.OperationID,
				Tool:              step.Tool,
				Stage:             walStage,
				Outcome:           walOutcome,
				Idempotent:        step.Idempotent,
				HasExternalEffect: step.HasExternalEffect,
				ReceiptPersisted:  rec.Operation != nil && rec.Operation.OperationID != "",
				SourceFingerprint: task.SourceBaselineFingerprint,
				PreimageDigest:    step.PreimageSHA256,
				PostimageDigest:   step.PostimageSHA256,
				AuthorityGrantID:  task.Approval.GrantID,
				CheckpointGen:     task.FencingToken + 1,
				RecordedAt:        time.Now().UTC(),
			})
			task.LastError = valErr.Error()
			task.PendingSteps = append([]TaskStep(nil), pendingQueue[i:]...)
			break
		}

		// Receipt passed strict validation: record WALStageCommitted + refresh workspace fingerprint if local write mutated workspace
		step.Status = "COMPLETED"
		step.ReceiptDigest = capabilities.ExecutionDigest(rec)
		task.CompletedSteps = append(task.CompletedSteps, step)
		task.PendingSteps = append([]TaskStep(nil), pendingQueue[i+1:]...)
		if !step.Idempotent && task.Workspace != "" {
			if updatedFP := ComputeWorkspaceSourceFingerprint(task.Workspace); updatedFP != "" {
				task.SourceBaselineFingerprint = updatedFP
			}
		}
		if task.ContextSnapshot == nil {
			task.ContextSnapshot = &TaskContextSnapshot{}
		}
		task.ContextSnapshot.LastCompletedStepID = step.ID
		task.ContextSnapshot.CapturedAt = time.Now().UTC()
		upsertWALRef(&task, WALReference{
			OperationID:       step.OperationID,
			Tool:              step.Tool,
			Stage:             WALStageCommitted,
			Outcome:           rec.Outcome,
			Idempotent:        step.Idempotent,
			HasExternalEffect: step.HasExternalEffect,
			ReceiptPersisted:  true,
			SourceFingerprint: task.SourceBaselineFingerprint,
			PreimageDigest:    step.PreimageSHA256,
			PostimageDigest:   step.PostimageSHA256,
			AuthorityGrantID:  task.Approval.GrantID,
			CheckpointGen:     task.FencingToken + 1,
			RecordedAt:        time.Now().UTC(),
		})
		task.AppendJournal("STEP_COMMITTED", step.OperationID, step.ID, step.Tool)

		if len(task.PendingSteps) > 0 {
			if err := persistCAS(); err != nil {
				return task, plan, err
			}
		}
	}

	if len(task.PendingSteps) == 0 && !failedOrUnknown && !interruptedDuringRun {
		task.Status = TaskStateCompleted
		task.RecoveryEligibility = EligibilityNotResumable
		task.LeaseOwnerPID = 0
		task.LeaseInstanceID = ""
		task.LeaseAcquiredAt = time.Time{}
		task.AppendJournal("COMPLETED", "", "", fmt.Sprintf("completed=%d", len(task.CompletedSteps)))
	}
	if err := persistCAS(); err != nil {
		return task, plan, err
	}
	if stepFailureErr != nil {
		return task, plan, stepFailureErr
	}
	return task, plan, nil
}

// reconcileStepEvidence performs strict WAL + Receipt provenance and consistency checks.
// Returns ("COMMITTED", reason), ("UNKNOWN", reason), or ("PENDING", reason).
func reconcileStepEvidence(task ResumableTask, step TaskStep, wal WALReference, hasWAL bool, rec ExecutionReceipt, hasRec bool) (string, string) {
	// 1. Validate receipt provenance & detect forged/conflicting receipts first
	if hasRec {
		if rec.Operation == nil || rec.Operation.OperationID != step.OperationID {
			return "UNKNOWN", "RECEIPT_OPERATION_ID_MISMATCH"
		}
		if rec.Operation.TaskID != "" && task.TaskID != "" && rec.Operation.TaskID != task.TaskID {
			return "UNKNOWN", "FORGED_RECEIPT_TASK_MISMATCH"
		}
		if rec.ToolID != "" && step.Tool != "" && rec.ToolID != step.Tool {
			return "UNKNOWN", "FORGED_RECEIPT_TOOL_MISMATCH"
		}
		if rec.Metadata != nil {
			if fp := rec.Metadata["sourceFingerprint"]; fp != "" && task.SourceBaselineFingerprint != "" && fp != task.SourceBaselineFingerprint {
				return "UNKNOWN", "RECEIPT_SOURCE_BINDING_MISMATCH"
			}
			if g := rec.Metadata["authorityGrantId"]; g != "" && task.Approval.GrantID != "" && g != task.Approval.GrantID {
				return "UNKNOWN", "RECEIPT_AUTHORITY_MISMATCH"
			}
		}
		if rec.Outcome == capabilities.OutcomeUnknown {
			return "UNKNOWN", "RECEIPT_OUTCOME_UNKNOWN"
		}
		if rec.Outcome == capabilities.OutcomeFailed {
			// A FAILED receipt must NEVER be promoted to COMMITTED, even if WAL claims COMMITTED.
			if hasWAL && (wal.Stage == WALStageCommitted || wal.Outcome == capabilities.OutcomeCommitted) {
				return "UNKNOWN", "WAL_RECEIPT_CONFLICT_FAILED_VS_COMMITTED"
			}
			if step.HasExternalEffect {
				return "UNKNOWN", "FAILED_EXTERNAL_EFFECT_REQUIRES_RECONCILIATION"
			}
			return "PENDING", "RECEIPT_FAILED_NO_EXTERNAL_EFFECT"
		}
		if rec.Outcome == capabilities.OutcomeCommitted {
			// Require explicit Success=true (unless legacy receipt had no error and no failure flag)
			if rec.Error != "" {
				return "UNKNOWN", "INVALID_COMMITTED_RECEIPT_WITH_ERROR"
			}
			if !rec.Success && len(rec.Evidence) == 0 && !(hasWAL && (wal.Stage == WALStageCommitted || wal.Outcome == capabilities.OutcomeCommitted)) {
				return "UNKNOWN", "UNVERIFIED_COMMITTED_RECEIPT_NOT_SUCCESS"
			}
			// If WAL exists and disagrees (e.g. FAILED/UNKNOWN/DISPATCHED without commit), quarantine!
			if hasWAL && wal.Stage != WALStageCommitted && wal.Outcome != capabilities.OutcomeCommitted && wal.Stage != "" {
				return "UNKNOWN", "RECEIPT_COMMITTED_CONFLICTS_WITH_WAL_STAGE_" + wal.Stage
			}
		}
	}

	// 2. Validate WAL provenance & preimage/authority/checkpoint generation bindings
	if hasWAL {
		if wal.Tool != "" && step.Tool != "" && wal.Tool != step.Tool {
			return "UNKNOWN", "WAL_TOOL_MISMATCH"
		}
		if wal.SourceFingerprint != "" && task.SourceBaselineFingerprint != "" && wal.SourceFingerprint != task.SourceBaselineFingerprint {
			return "UNKNOWN", "WAL_SOURCE_PREIMAGE_MISMATCH"
		}
		if wal.AuthorityGrantID != "" && task.Approval.GrantID != "" && wal.AuthorityGrantID != task.Approval.GrantID {
			return "UNKNOWN", "WAL_AUTHORITY_MISMATCH"
		}
		if wal.CheckpointGen > 0 && task.FencingToken > 0 && wal.CheckpointGen > task.FencingToken+1 {
			return "UNKNOWN", "WAL_CHECKPOINT_GENERATION_SKEW"
		}
		if wal.Stage == WALStageFailed || wal.Outcome == capabilities.OutcomeFailed {
			if hasRec && rec.Outcome == capabilities.OutcomeCommitted {
				return "UNKNOWN", "WAL_FAILED_VS_RECEIPT_COMMITTED_CONFLICT"
			}
			if step.HasExternalEffect {
				return "UNKNOWN", "WAL_FAILED_EXTERNAL_EFFECT"
			}
			return "PENDING", "WAL_FAILED_NO_EXTERNAL_EFFECT"
		}
		if wal.Stage == WALStageDispatched && !hasRec && !wal.ReceiptPersisted {
			// Crash between local file mutation and durable receipt commit:
			// ONLY for non-external workspace file mutations with explicit TargetPath + PostimageSHA256,
			// cryptographically verify whether the exact postimage already landed on disk!
			// External effects are NEVER reconciled from local disk and ALWAYS fail closed to UNKNOWN.
			if !step.HasExternalEffect && step.TargetPath != "" && step.PostimageSHA256 != "" &&
				verifyLocalStepPostimageOnDisk(task.Workspace, step.TargetPath, step.PostimageSHA256) {
				return "COMMITTED", "PROVEN_DISK_POSTIMAGE_MATCH_AFTER_CRASH"
			}
			return "UNKNOWN", "WAL_DISPATCHED_WITHOUT_RECEIPT"
		}
		if wal.Stage == WALStageUnknown || wal.Outcome == capabilities.OutcomeUnknown || wal.HTTPModelPending || (wal.SubprocessExited && !wal.ReceiptPersisted) {
			return "UNKNOWN", "WAL_UNKNOWN_OR_UNPERSISTED_SUBPROCESS"
		}
	}

	// 3. Proven COMMITTED / NO_EFFECT only when validated WAL or validated Receipt establishes completion without conflict
	walCommitted := hasWAL && (wal.Stage == WALStageCommitted || wal.Outcome == capabilities.OutcomeCommitted || wal.Outcome == capabilities.OutcomeNoEffect)
	recCommitted := hasRec && (rec.Outcome == capabilities.OutcomeCommitted || rec.Outcome == capabilities.OutcomeNoEffect) && rec.Error == "" && (rec.Success || walCommitted)
	if walCommitted || recCommitted {
		return "COMMITTED", "PROVEN_WAL_OR_VERIFIED_RECEIPT"
	}

	return "PENDING", "NEVER_DISPATCHED"
}

// PauseTask transitions a resumable task to TaskStatePaused via atomic CAS fencing while
// preserving ContextSnapshot, PermissionScope, and cumulative Budget untouched.
func (rm *ResumableManager) PauseTask(taskID, reason string) (ResumableTask, error) {
	if rm.store == nil {
		return ResumableTask{}, fmt.Errorf("RESUMABLE_STORE_UNAVAILABLE")
	}
	task, err := rm.store.GetTask(taskID)
	if err != nil {
		return ResumableTask{}, err
	}
	if task.Status == TaskStateCompleted || task.Status == TaskStateAnswered || task.Status == TaskStateCanceled {
		return task, fmt.Errorf("TASK_TERMINAL_%s: cannot pause", task.Status)
	}
	if task.Status == TaskStateResuming {
		return task, fmt.Errorf("CONCURRENT_RESUME_LEASE_ACTIVE: task %s is actively resuming", taskID)
	}
	expected := task.FencingToken
	task.FencingToken++
	task.Status = TaskStatePaused
	task.LeaseOwnerPID = 0
	task.LeaseInstanceID = ""
	task.LeaseAcquiredAt = time.Time{}
	task.AppendJournal("PAUSED", "", "", strings.TrimSpace(reason))
	if casStore, ok := rm.store.(CASResumableStore); ok {
		task.UpdatedAt = time.Now().UTC()
		task.Checksum = computeTaskChecksum(task)
		if err := casStore.SaveTaskCAS(task, expected); err != nil {
			return task, err
		}
		return task, nil
	}
	return rm.SaveCheckpoint(task)
}

// RevokeTaskPermission revokes the persisted approval & permission scope of a task via CAS
// so future resume attempts fail closed without executing pending steps.
func (rm *ResumableManager) RevokeTaskPermission(taskID, reason string) (ResumableTask, error) {
	if rm.store == nil {
		return ResumableTask{}, fmt.Errorf("RESUMABLE_STORE_UNAVAILABLE")
	}
	task, err := rm.store.GetTask(taskID)
	if err != nil {
		return ResumableTask{}, err
	}
	expected := task.FencingToken
	task.FencingToken++
	task.Approval.Revoked = true
	if task.PermissionScope == nil {
		task.PermissionScope = &TaskPermissionScope{Workspace: task.Workspace}
	}
	task.PermissionScope.Revoked = true
	task.PermissionScope.RevokedReason = strings.TrimSpace(reason)
	task.Status = TaskStateBlockedExpiredAuthority
	task.RecoveryEligibility = EligibilityBlockedExpiredApproval
	task.AppendJournal("PERMISSION_REVOKED", "", "", strings.TrimSpace(reason))
	if casStore, ok := rm.store.(CASResumableStore); ok {
		task.UpdatedAt = time.Now().UTC()
		task.Checksum = computeTaskChecksum(task)
		if err := casStore.SaveTaskCAS(task, expected); err != nil {
			return task, err
		}
		return task, nil
	}
	return rm.SaveCheckpoint(task)
}

// RecordBudgetUsage monotonically accumulates token/request/cost usage on a persisted task via CAS.
// Budget counters NEVER decrease or reset across pause/resume/restart boundaries.
func (rm *ResumableManager) RecordBudgetUsage(taskID string, addTokens, addRequests int, addCostUSD float64) (ResumableTask, error) {
	if rm.store == nil {
		return ResumableTask{}, fmt.Errorf("RESUMABLE_STORE_UNAVAILABLE")
	}
	task, err := rm.store.GetTask(taskID)
	if err != nil {
		return ResumableTask{}, err
	}
	expected := task.FencingToken
	task.FencingToken++
	if task.Budget == nil {
		task.Budget = &TaskBudgetState{}
	}
	task.Budget.Accumulate(addTokens, addRequests, addCostUSD)
	if task.Budget.IsExhausted() && task.Status != TaskStateCompleted && task.Status != TaskStateAnswered && task.Status != TaskStateCanceled {
		task.Status = TaskStateBudgetExhausted
		task.RecoveryEligibility = EligibilityBlockedBudgetExhausted
		task.AppendJournal("BUDGET_EXHAUSTED", "", "", fmt.Sprintf("used_tokens=%d/%d used_req=%d/%d", task.Budget.UsedTokens, task.Budget.MaxTokens, task.Budget.UsedRequests, task.Budget.MaxRequests))
	}
	if casStore, ok := rm.store.(CASResumableStore); ok {
		task.UpdatedAt = time.Now().UTC()
		task.Checksum = computeTaskChecksum(task)
		if err := casStore.SaveTaskCAS(task, expected); err != nil {
			return task, err
		}
		return task, nil
	}
	return rm.SaveCheckpoint(task)
}

// CancelTask marks a resumable task as CANCELED so future resume attempts fail closed (R09).
func (rm *ResumableManager) CancelTask(taskID string) (ResumableTask, error) {
	if rm.store == nil {
		return ResumableTask{}, fmt.Errorf("RESUMABLE_STORE_UNAVAILABLE")
	}
	task, err := rm.store.GetTask(taskID)
	if err != nil {
		return ResumableTask{}, err
	}
	if task.Status == TaskStateAnswered || task.Status == TaskStateCompleted {
		return task, fmt.Errorf("TASK_TERMINAL_%s: cannot cancel", task.Status)
	}
	expected := task.FencingToken
	task.FencingToken++
	task.Status = TaskStateCanceled
	task.RecoveryEligibility = EligibilityNotResumable
	task.LeaseOwnerPID = 0
	task.LeaseInstanceID = ""
	task.LeaseAcquiredAt = time.Time{}
	task.AppendJournal("CANCELED", "", "", "canceled by host")
	if casStore, ok := rm.store.(CASResumableStore); ok {
		task.UpdatedAt = time.Now().UTC()
		task.Checksum = computeTaskChecksum(task)
		if err := casStore.SaveTaskCAS(task, expected); err != nil {
			return task, err
		}
		return task, nil
	}
	return rm.SaveCheckpoint(task)
}

// ReconcileResumingLease performs explicit host-driven reconciliation of a crashed RESUMING lease.
// It NEVER runs automatically on a TTL. It fences out the prior generation via atomic SQLite CAS,
// promotes any local step cryptographically proven on disk via PostimageSHA256 to CompletedSteps
// (preventing duplicate execution after crash between mutation and receipt commit), transitions to
// UNKNOWN_OUTCOME if any step had unverified/dispatched external effects, or INTERRUPTED otherwise.
func (rm *ResumableManager) ReconcileResumingLease(taskID string, confirmPriorProcessDead bool) (ResumableTask, error) {
	if !confirmPriorProcessDead {
		return ResumableTask{}, fmt.Errorf("PRIOR_PROCESS_LIVENESS_UNCONFIRMED: cannot reclaim RESUMING lease on TTL alone")
	}
	if rm.store == nil {
		return ResumableTask{}, fmt.Errorf("RESUMABLE_STORE_UNAVAILABLE")
	}
	task, err := rm.store.GetTask(taskID)
	if err != nil {
		return ResumableTask{}, err
	}
	if task.Status != TaskStateResuming {
		return task, fmt.Errorf("TASK_NOT_RESUMING: status=%s", task.Status)
	}
	expected := task.FencingToken
	task.FencingToken++
	task.LeaseOwnerPID = 0
	task.LeaseInstanceID = ""
	task.LeaseAcquiredAt = time.Time{}

	// Inspect WAL & Receipts: reconcile proven disk postimage commits, quarantine UNKNOWN outcomes.
	walByOp := map[string]WALReference{}
	for _, w := range task.WALRefs {
		walByOp[w.OperationID] = w
	}
	recByOp := map[string]ExecutionReceipt{}
	for _, r := range task.Receipts {
		if r.Operation != nil && r.Operation.OperationID != "" {
			recByOp[r.Operation.OperationID] = r
		}
	}
	hasUnknown := false
	reconciledDiskMutation := false
	stillPending := make([]TaskStep, 0, len(task.PendingSteps))
	for _, step := range task.PendingSteps {
		w, hasW := walByOp[step.OperationID]
		r, hasR := recByOp[step.OperationID]
		cls, reason := reconcileStepEvidence(task, step, w, hasW, r, hasR)
		if cls == "COMMITTED" && reason == "PROVEN_DISK_POSTIMAGE_MATCH_AFTER_CRASH" {
			step.Status = "COMMITTED"
			task.CompletedSteps = append(task.CompletedSteps, step)
			reconciledDiskMutation = true
			upsertWALRef(&task, WALReference{
				OperationID:       step.OperationID,
				Tool:              step.Tool,
				Stage:             WALStageCommitted,
				Outcome:           capabilities.OutcomeCommitted,
				Idempotent:        step.Idempotent,
				HasExternalEffect: step.HasExternalEffect,
				ReceiptPersisted:  true,
				SourceFingerprint: task.SourceBaselineFingerprint,
				PreimageDigest:    step.PreimageSHA256,
				PostimageDigest:   step.PostimageSHA256,
				AuthorityGrantID:  task.Approval.GrantID,
				CheckpointGen:     task.FencingToken,
				RecordedAt:        time.Now().UTC(),
			})
			task.Receipts = append(task.Receipts, ExecutionReceipt{
				Operation: &capabilities.OperationExecutionMeta{TaskID: task.TaskID, OperationID: step.OperationID},
				ToolID:    step.Tool,
				Outcome:   capabilities.OutcomeCommitted,
				Success:   true,
				Verified:  true,
				Metadata: map[string]string{
					"reconciled":      "disk_postimage_match",
					"postimageSha256": step.PostimageSHA256,
				},
			})
			task.AppendJournal("STEP_RECONCILED_DISK_POSTIMAGE", step.OperationID, step.ID, "proven committed on disk before receipt persist; skipping duplicate replay")
			continue
		}
		if cls == "UNKNOWN" {
			hasUnknown = true
		}
		stillPending = append(stillPending, step)
	}
	task.PendingSteps = stillPending
	if reconciledDiskMutation && task.Workspace != "" {
		if updatedFP := ComputeWorkspaceSourceFingerprint(task.Workspace); updatedFP != "" {
			task.SourceBaselineFingerprint = updatedFP
		}
	}
	if task.Budget != nil && task.Budget.ReconcileUnknownCrashUsage() {
		hasUnknown = true
		task.AppendJournal("BUDGET_UNKNOWN_USAGE_QUARANTINED", "", "", fmt.Sprintf("unsettled pre-dispatch reservation debited conservatively: used_tokens=%d used_reqs=%d", task.Budget.UsedTokens, task.Budget.UsedRequests))
	}
	if hasUnknown {
		task.Status = TaskStateUnknownOutcome
		task.RecoveryEligibility = EligibilityBlockedReconciliation
		task.AppendJournal("LEASE_RECONCILED", "", "", "quarantined to UNKNOWN_OUTCOME")
	} else {
		task.Status = TaskStateInterrupted
		task.AppendJournal("LEASE_RECONCILED", "", "", fmt.Sprintf("transitioned to INTERRUPTED remaining_pending=%d", len(task.PendingSteps)))
	}
	if casStore, ok := rm.store.(CASResumableStore); ok {
		task.UpdatedAt = time.Now().UTC()
		task.Checksum = computeTaskChecksum(task)
		if err := casStore.SaveTaskCAS(task, expected); err != nil {
			return task, err
		}
		return task, nil
	}
	return rm.SaveCheckpoint(task)
}

// AcknowledgeUnknownBudgetUsage explicitly reconciles crashed unsettled budget usage
// after operator/host audit without ever decrementing cumulative counters.
func (rm *ResumableManager) AcknowledgeUnknownBudgetUsage(taskID string, extraTokens, extraRequests int, extraCostUSD float64) (ResumableTask, error) {
	if rm.store == nil {
		return ResumableTask{}, fmt.Errorf("RESUMABLE_STORE_UNAVAILABLE")
	}
	task, err := rm.store.GetTask(taskID)
	if err != nil {
		return ResumableTask{}, err
	}
	expected := task.FencingToken
	task.FencingToken++
	if task.Budget != nil {
		task.Budget.UnknownUsagePending = false
		task.Budget.Accumulate(extraTokens, extraRequests, extraCostUSD)
		if task.Budget.IsExhausted() {
			task.Status = TaskStateBudgetExhausted
			task.RecoveryEligibility = EligibilityBlockedBudgetExhausted
		} else if task.Status == TaskStateUnknownOutcome {
			task.Status = TaskStateInterrupted
		}
	}
	task.AppendJournal("BUDGET_UNKNOWN_USAGE_RECONCILED", "", "", fmt.Sprintf("extra_tokens=%d extra_reqs=%d", extraTokens, extraRequests))
	if casStore, ok := rm.store.(CASResumableStore); ok {
		task.UpdatedAt = time.Now().UTC()
		task.Checksum = computeTaskChecksum(task)
		if err := casStore.SaveTaskCAS(task, expected); err != nil {
			return task, err
		}
		return task, nil
	}
	return rm.SaveCheckpoint(task)
}

// AcquireAutonomousRuntimeLease validates and consumes a single-use host-minted ResumeApprovalGrant,
// atomically acquiring the SQLite CAS RESUMING lease so AgentRuntime can continue the exact same
// task identity with restored context, permissions, and cumulative budget (P11-04).
func (rm *ResumableManager) AcquireAutonomousRuntimeLease(taskID, currentSourceFingerprint string, now time.Time, grant *ResumeApprovalGrant) (ResumableTask, ResumePlan, error) {
	if rm == nil || rm.store == nil {
		return ResumableTask{}, ResumePlan{}, fmt.Errorf("RESUMABLE_STORE_UNAVAILABLE")
	}
	if grant == nil || grant.owner != rm || grant.taskID != taskID || grant.sourceFingerprint == "" || grant.sourceFingerprint != currentSourceFingerprint || !time.Now().Before(grant.expires) || !grant.used.CompareAndSwap(false, true) {
		return ResumableTask{}, ResumePlan{}, fmt.Errorf("INVALID_HOST_RESUME_GRANT: forged, expired, reused, or mismatched grant")
	}
	plan, task, err := rm.PlanRecovery(taskID, currentSourceFingerprint, now)
	if err != nil {
		return task, plan, err
	}
	if task.FencingToken != grant.expectedFencingToken {
		return task, plan, fmt.Errorf("STALE_RESUME_PLAN_FENCING: current=%d expected=%d", task.FencingToken, grant.expectedFencingToken)
	}
	if plan.CurrentStatus == TaskStateResuming {
		return task, plan, fmt.Errorf("CONCURRENT_RESUME_LEASE_ACTIVE: task %s is actively resuming", taskID)
	}
	if plan.Eligibility == EligibilityNotResumable {
		return task, plan, fmt.Errorf("TASK_NOT_RESUMABLE: %s", plan.CurrentStatus)
	}
	if task.Budget != nil && task.Budget.UnknownUsagePending {
		return task, plan, fmt.Errorf("BUDGET_UNKNOWN_USAGE_PENDING: crashed request usage requires reconciliation")
	}
	if plan.Eligibility == EligibilityBlockedBudgetExhausted || !plan.BudgetValid {
		return task, plan, fmt.Errorf("BUDGET_EXHAUSTED: cumulative task budget exhausted; budget is never reset on resume")
	}
	if plan.Eligibility == EligibilityBlockedStaleSource {
		return task, plan, fmt.Errorf("BLOCKED_STALE_SOURCE")
	}
	if plan.Eligibility == EligibilityBlockedExpiredApproval || !plan.AuthorityValid || !plan.PermissionsValid {
		return task, plan, fmt.Errorf("BLOCKED_EXPIRED_AUTHORITY")
	}
	if plan.Eligibility == EligibilityBlockedReconciliation || len(plan.UnknownEffectSteps) > 0 {
		return task, plan, fmt.Errorf("UNKNOWN_OUTCOME: external effect reconciliation required before resume")
	}
	if plan.RequiresHumanApproval && !grant.allowNonIdempotent {
		return task, plan, fmt.Errorf("AWAITING_APPROVAL: non-idempotent autonomous resume requires explicit host authorization")
	}
	expected := task.FencingToken
	task.FencingToken++
	task.Status = TaskStateResuming
	task.LeaseOwnerPID = osGetpid()
	task.LeaseInstanceID = newLeaseInstanceID(task.LeaseOwnerPID)
	task.LeaseAcquiredAt = time.Now().UTC()
	task.UpdatedAt = task.LeaseAcquiredAt
	task.AppendJournal("RESUMING_LEASE_ACQUIRED", "", "", fmt.Sprintf("autonomous_runtime_resume turn=%d tokens=%d", func() int {
		if task.ContextSnapshot != nil {
			return task.ContextSnapshot.LastTurn
		}
		return 0
	}(), func() int {
		if task.Budget != nil {
			return task.Budget.UsedTokens
		}
		return 0
	}()))
	if casStore, ok := rm.store.(CASResumableStore); ok {
		task.Checksum = computeTaskChecksum(task)
		if err := casStore.SaveTaskCAS(task, expected); err != nil {
			return task, plan, err
		}
		return task, plan, nil
	}
	saved, sErr := rm.SaveCheckpoint(task)
	return saved, plan, sErr
}

// AuthorizeLocalTaskResume mints a single-use, expiring, fencing-token-bound ResumeApprovalGrant
// on the trusted Go host ONLY when PlanRecovery confirms safe idempotent/reconciliation resume.
// Frontend callers cannot pass a boolean to bypass approval or execute non-idempotent mutations.
func (rm *ResumableManager) AuthorizeLocalTaskResume(taskID, expectedSourceFingerprint string, expectedFencingToken uint64, now time.Time) (*ResumeApprovalGrant, error) {
	if rm == nil || rm.store == nil {
		return nil, fmt.Errorf("RESUMABLE_STORE_UNAVAILABLE")
	}
	plan, task, err := rm.PlanRecovery(taskID, expectedSourceFingerprint, now)
	if err != nil {
		return nil, err
	}
	if plan.CurrentStatus == TaskStateResuming {
		return nil, fmt.Errorf("CONCURRENT_RESUME_LEASE_ACTIVE: task %s is actively resuming in another process", taskID)
	}
	if plan.Eligibility == EligibilityNotResumable {
		return nil, fmt.Errorf("TASK_NOT_RESUMABLE: %s", plan.CurrentStatus)
	}
	if plan.Eligibility == EligibilityBlockedReconciliation || len(plan.UnknownEffectSteps) > 0 {
		return nil, fmt.Errorf("UNKNOWN_OUTCOME: prior execution or usage requires reconciliation before resume")
	}
	if plan.Eligibility == EligibilityBlockedBudgetExhausted {
		return nil, fmt.Errorf("BUDGET_EXHAUSTED: cumulative task budget exhausted; budget is never reset on resume")
	}
	if plan.Eligibility == EligibilityBlockedStaleSource {
		return nil, fmt.Errorf("BLOCKED_STALE_SOURCE")
	}
	if plan.Eligibility == EligibilityBlockedExpiredApproval {
		return nil, fmt.Errorf("BLOCKED_EXPIRED_AUTHORITY")
	}
	if task.FencingToken != expectedFencingToken {
		return nil, fmt.Errorf("STALE_RESUME_PLAN_FENCING: current=%d expected=%d", task.FencingToken, expectedFencingToken)
	}
	if !plan.CanResumeAutomatically || plan.RequiresHumanApproval || len(plan.NonIdempotentPendingSteps) > 0 {
		return nil, fmt.Errorf("AWAITING_APPROVAL: non-idempotent steps require explicit host authorization")
	}
	return &ResumeApprovalGrant{
		owner:                rm,
		taskID:               taskID,
		sourceFingerprint:    expectedSourceFingerprint,
		expectedFencingToken: expectedFencingToken,
		allowNonIdempotent:   false,
		expires:              time.Now().Add(2 * time.Minute),
	}, nil
}

// AuthorizeControlledNonIdempotentResume mints a trusted-host-only grant for explicitly approved
// non-idempotent pending steps after verifying source fingerprint, fencing token, budget continuity,
// permission validity, and absence of UNKNOWN_OUTCOME or active leases.
func (rm *ResumableManager) AuthorizeControlledNonIdempotentResume(taskID, expectedSourceFingerprint string, expectedFencingToken uint64, now time.Time) (*ResumeApprovalGrant, error) {
	if rm == nil || rm.store == nil {
		return nil, fmt.Errorf("RESUMABLE_STORE_UNAVAILABLE")
	}
	plan, task, err := rm.PlanRecovery(taskID, expectedSourceFingerprint, now)
	if err != nil {
		return nil, err
	}
	if plan.CurrentStatus == TaskStateResuming {
		return nil, fmt.Errorf("CONCURRENT_RESUME_LEASE_ACTIVE: task %s is actively resuming in another process", taskID)
	}
	if plan.Eligibility == EligibilityNotResumable {
		return nil, fmt.Errorf("TASK_NOT_RESUMABLE: %s", plan.CurrentStatus)
	}
	if plan.Eligibility == EligibilityBlockedReconciliation || len(plan.UnknownEffectSteps) > 0 {
		return nil, fmt.Errorf("UNKNOWN_OUTCOME: prior execution or usage requires reconciliation before resume")
	}
	if plan.Eligibility == EligibilityBlockedBudgetExhausted {
		return nil, fmt.Errorf("BUDGET_EXHAUSTED: cumulative task budget exhausted; budget is never reset on resume")
	}
	if plan.Eligibility == EligibilityBlockedStaleSource {
		return nil, fmt.Errorf("BLOCKED_STALE_SOURCE")
	}
	if plan.Eligibility == EligibilityBlockedExpiredApproval || !plan.AuthorityValid || !plan.PermissionsValid {
		return nil, fmt.Errorf("BLOCKED_EXPIRED_AUTHORITY")
	}
	if task.FencingToken != expectedFencingToken {
		return nil, fmt.Errorf("STALE_RESUME_PLAN_FENCING: current=%d expected=%d", task.FencingToken, expectedFencingToken)
	}
	return &ResumeApprovalGrant{
		owner:                rm,
		taskID:               taskID,
		sourceFingerprint:    expectedSourceFingerprint,
		expectedFencingToken: expectedFencingToken,
		allowNonIdempotent:   true,
		expires:              time.Now().Add(2 * time.Minute),
	}, nil
}

// ResumeWithGrant consumes a single-use host-minted ResumeApprovalGrant and executes safe resume.
// Rejects nil, JSON-forged, expired, reused, wrong-task, or stale-fencing grants.
func (rm *ResumableManager) ResumeWithGrant(ctx context.Context, taskID, currentSourceFingerprint string, now time.Time, grant *ResumeApprovalGrant, runner StepRunner) (ResumableTask, ResumePlan, error) {
	if grant == nil || grant.owner != rm || grant.taskID != taskID || grant.sourceFingerprint == "" || grant.sourceFingerprint != currentSourceFingerprint || !time.Now().Before(grant.expires) || !grant.used.CompareAndSwap(false, true) {
		return ResumableTask{}, ResumePlan{}, fmt.Errorf("INVALID_HOST_RESUME_GRANT: forged, expired, reused, or mismatched grant")
	}
	plan, task, err := rm.PlanRecovery(taskID, currentSourceFingerprint, now)
	if err != nil {
		return task, plan, err
	}
	if task.FencingToken != grant.expectedFencingToken {
		return task, plan, fmt.Errorf("STALE_RESUME_PLAN_FENCING: current=%d expected=%d", task.FencingToken, grant.expectedFencingToken)
	}
	return rm.Resume(ctx, taskID, currentSourceFingerprint, now, grant.allowNonIdempotent, runner)
}
