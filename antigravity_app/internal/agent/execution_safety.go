package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"ttgide/internal/capabilities"
)

var errOperationReconciliation = errors.New("UNKNOWN_OUTCOME: unresolved mutation blocks execution")

type workerDepthKey struct{}

// Only runAgent supplies a resolved operation slot. It no longer pre-persists
// the intent: all dispatch families claim live ownership before reconciliation.
type preparedToolKey struct{}
type preparedTool struct{ session, request, operation, attempt, name string }
type journaledTool struct {
	unlock                                                func()
	root, dir, session, request, operation, attempt, name string
	replayed                                              bool
	outcome                                               capabilities.EffectOutcome
	reconciled                                            bool
	observedCommand                                       *bool
}

func (h *AgentRuntime) beginToolIntent(ctx context.Context, session string, tc ToolCall, manager *capabilities.Manager) (context.Context, *journaledTool, string, error) {
	name := manager.CanonicalToolName(tc.Name)
	effects := capabilities.ResolveToolCallEffects(manager, name, tc.Arguments)
	mutating := false
	for _, e := range effects {
		if e != EffectRead {
			mutating = true
		}
	}
	prepared, _ := ctx.Value(preparedToolKey{}).(preparedTool)
	ctx = context.WithValue(ctx, preparedToolKey{}, preparedTool{})
	if !mutating {
		return ctx, nil, "", nil
	}
	cfg := h.GetConfig()
	if pinned, ok := ctx.Value(cronRuntimeConfigContextKey{}).(AgentRuntimeConfig); ok {
		cfg = pinned
	}
	root := cfg.WorkspaceRoot
	var activeScope ActionScope
	if scope, ok := ctx.Value(actionScopeContextKey{}).(ActionScope); ok {
		activeScope = scope
		if scope.WorkspaceRoot != "" {
			root = scope.WorkspaceRoot
		}
	}
	request := ResolveRequestID(ctx, session)
	operation := CanonicalOperationKey(request, name, tc.Arguments)
	if prepared.session == session && prepared.name == name && prepared.operation != "" {
		operation, request = prepared.operation, prepared.request
	}
	if activeScope.Enforced && !activeScope.ClaimSlotBudget(name, effects, operation) {
		return ctx, nil, "", fmt.Errorf("ACTION_OUT_OF_SCOPE: ACTION_SLOT_BUDGET_EXCEEDED for tool %q (source=%s)", name, activeScope.Source)
	}
	if err := checkDomainAttemptScope(ctx, root, session, request); err != nil {
		return ctx, nil, "", err
	}
	unlock, err := lockLiveOperation(root, cfg.SessionDir, session, operation)
	if err != nil {
		return ctx, nil, "", err
	}
	if receiptHasEffect(effects, EffectFileWrite) {
		unlockTargets, targetErr := waitForWorkspaceTargets(ctx, root, toolMutationTargets(tc))
		if targetErr != nil {
			unlock()
			return ctx, nil, "", targetErr
		}
		unlockOperation := unlock
		unlock = func() { unlockTargets(); unlockOperation() }
	}
	retained := false
	defer func() {
		if !retained {
			unlock()
		}
	}()
	if receiptHasEffect(effects, EffectFileWrite) {
		versions := map[string]string{}
		for _, path := range toolMutationTargets(tc) {
			if path == "" {
				continue
			}
			if !filepath.IsAbs(path) {
				path = filepath.Join(root, path)
			}
			if info, err := os.Stat(path); err == nil && info.IsDir() {
				continue
			}
			version, err := capabilities.FileVersion(path)
			if err != nil {
				return ctx, nil, "", err
			}
			versions[path] = version
		}
		ctx = capabilities.WithFilePreconditions(ctx, versions)
	}
	ctx = context.WithValue(ctx, liveOperationContextKey{}, liveOperationOwner{session, operation})
	keys, results := ReconcileAndLoadPersistedOps(ctx, manager, root, cfg.SessionDir, session, request)
	for _, result := range results {
		if strings.Contains(result, "[RECOVERY_HALT:UNKNOWN_OUTCOME]") {
			return ctx, nil, "", fmt.Errorf("%w: %s", errOperationReconciliation, result)
		}
	}
	if keys[operation] {
		unlockLedger, err := lockOperationLedger(root, cfg.SessionDir, session)
		if err != nil {
			return ctx, nil, "", err
		}
		ledger := readPersistedOpLedger(root, cfg.SessionDir, session)
		unlockLedger()
		if ledger.ReadError != nil {
			return ctx, nil, "", fmt.Errorf("UNKNOWN_OUTCOME: replay journal unreadable: %w", ledger.ReadError)
		}
		rec := ledger.Records[operation]
		if rec.Status != OpStatusCommitted {
			return ctx, nil, "", fmt.Errorf("UNKNOWN_OUTCOME: replay lacks committed operation record")
		}
		return ctx, &journaledTool{replayed: true, operation: operation, attempt: rec.AttemptID, observedCommand: rec.ObservedCommand}, results[operation], nil
	}
	attempt, err := recordPreExecutionIntentContext(ctx, root, cfg.SessionDir, session, request, operation, name, tc.Arguments)
	if err != nil {
		return ctx, nil, "", fmt.Errorf("execution stopped before side effect: %w", err)
	}
	meta := capabilities.ExecutionProfile(ctx, session, "agent")
	meta.RequestID, meta.OperationID, meta.AttemptID = request, operation, attempt
	ctx = capabilities.WithOperationExecutionMeta(ctx, meta)
	retained = true
	return ctx, &journaledTool{unlock: unlock, root: root, dir: cfg.SessionDir, session: session, request: request, operation: operation, attempt: attempt, name: name}, "", nil
}

func finishToolIntent(ctx context.Context, j *journaledTool, manager *capabilities.Manager, tc *ToolCall, executionErr error, evidence capabilities.ToolEvidence, dispatchArgs ...map[string]any) error {
	if j == nil {
		return executionErr
	}
	reconciledHint := tc.hostOutcome
	j.outcome = capabilities.OutcomeUnknown
	if executionErr == nil && ctx.Err() == nil && !tc.IsError && j.name == "desktop_control" &&
		terminalAction(tc.Arguments) == "launch_app" && evidence.Boundary != nil && evidence.Boundary.Kind == "desktop_launch_app" &&
		evidence.Process != nil && evidence.Process.PID > 0 && !evidence.Process.Canceled && !evidence.Process.Done &&
		evidence.Process.LifecycleState == capabilities.ProcessLifecycleVerified {
		if err := savePersistedExecutedKey(j.root, j.dir, j.session, j.request, j.operation, j.name, tc.Result); err != nil {
			return fmt.Errorf("UNKNOWN_OUTCOME: desktop window receipt could not persist: %w", err)
		}
		j.outcome, j.reconciled = capabilities.OutcomeCommitted, true
		return nil
	}
	if executionErr == nil && !tc.IsError && j.name == "manage_task" && terminalAction(tc.Arguments) == "kill" && trustedJobStopped(&evidence) {
		if err := savePersistedExecutedKey(j.root, j.dir, j.session, j.request, j.operation, j.name, tc.Result); err != nil {
			return fmt.Errorf("UNKNOWN_OUTCOME: job stop journal could not persist: %w", err)
		}
		j.outcome, j.reconciled = capabilities.OutcomeCommitted, true
		return ctx.Err()
	}
	if reconciledHint == capabilities.OutcomeObserved && (j.name == "run_command" ||
		j.name == "manage_task" && (terminalAction(tc.Arguments) == "pty_input" || stdinDelivered(tc.Arguments, evidence.Process))) {
		if err := savePersistedExecutedKey(j.root, j.dir, j.session, j.request, j.operation, j.name, tc.Result, executionErr != nil || ctx.Err() != nil); err != nil {
			return fmt.Errorf("UNKNOWN_OUTCOME: trusted command execution journal could not persist: %w", err)
		}
		j.outcome = capabilities.OutcomeObserved
		return executionErr
	}
	if tc.IsError {
		localObservationFailed := evidence.ExternalCall != nil &&
			evidence.ExternalCall.Protocol == capabilities.AgentDesktopLocalProtocol && evidence.ExternalCall.ReadOnlyTool &&
			!evidence.ExternalCall.IdentityMismatch && evidence.ExternalCall.EffectState == capabilities.ExternalEffectReadOnly &&
			evidence.ExternalCall.RemoteState == capabilities.ExternalRemoteFailed
		readOnlyWorkerFailed := j.name == "spawn_subagent" && evidence.TaskID != "" &&
			evidence.AttemptID == evidence.TaskID && evidence.TaskState == "failed_no_effect" && len(evidence.Files) == 0
		forgeValidationFailed := j.name == "tool_forge" && terminalAction(tc.Arguments) == "create" &&
			evidence.Boundary != nil && evidence.Boundary.Kind == capabilities.ToolForgeValidationBoundary &&
			evidence.Boundary.Enforced && evidence.Boundary.PreLaunchBlocked && evidence.Process == nil && len(evidence.Files) == 0
		if reconciledHint == capabilities.OutcomeNoEffect || readOnlyWorkerFailed || localObservationFailed || forgeValidationFailed {
			if clearErr := clearProvenNoEffectIntent(j.root, j.dir, j.session, j.operation); clearErr != nil {
				return fmt.Errorf("UNKNOWN_OUTCOME: failed intent could not persist: %w", clearErr)
			}
			j.outcome = capabilities.OutcomeNoEffect
			j.reconciled = j.reconciled || readOnlyWorkerFailed || localObservationFailed || forgeValidationFailed
			return executionErr
		}
		if reconciledHint == capabilities.OutcomeUnknown {
			_ = savePersistedUnknownOutcome(j.root, j.dir, j.session, j.request, j.operation, j.name, tc.Result)
			j.outcome = capabilities.OutcomeUnknown
			if executionErr != nil && strings.Contains(executionErr.Error(), "UNKNOWN_OUTCOME") {
				return executionErr
			}
			if executionErr != nil {
				return fmt.Errorf("UNKNOWN_OUTCOME: mutating tool %q side effects unverified: %w", j.name, executionErr)
			}
			return fmt.Errorf("UNKNOWN_OUTCOME: mutating tool %q side effects unverified", j.name)
		}
		args := tc.Arguments
		if len(dispatchArgs) > 0 {
			args = dispatchArgs[0]
		}
		committed, summary, supported, err := manager.ReconcileOperation(ctx, j.name, j.operation, args)
		if !supported || err != nil {
			// LIVE-BUG-02: Distinguish a deterministic non-zero process exit (process ran to
			// normal completion with a verified exit code, complete snapshot coverage, and no
			// context cancellation or timeout) from genuinely uncertain outcomes.
			if j.name == "run_command" && ctx.Err() == nil && reconciledHint != capabilities.OutcomeUnknown &&
				evidence.Process != nil && evidence.Process.Done && !evidence.Process.Canceled && evidence.Process.ExitCode != nil && *evidence.Process.ExitCode != 0 {
				if clearErr := clearPreExecutionIntent(j.root, j.dir, j.session, j.operation); clearErr != nil {
					return fmt.Errorf("UNKNOWN_OUTCOME: failed intent could not persist: %w", clearErr)
				}
				j.outcome = capabilities.OutcomeFailed
				return executionErr
			}
			_ = savePersistedUnknownOutcome(j.root, j.dir, j.session, j.request, j.operation, j.name, tc.Result)
			if executionErr != nil {
				return fmt.Errorf("UNKNOWN_OUTCOME: mutating tool %q started; reconciliation required before retry: %w", j.name, executionErr)
			}
			return fmt.Errorf("UNKNOWN_OUTCOME: mutating tool %q started; reconciliation required before retry", j.name)
		}
		if !committed {
			if err := clearPreExecutionIntent(j.root, j.dir, j.session, j.operation); err != nil {
				return fmt.Errorf("UNKNOWN_OUTCOME: failed intent could not persist: %w", err)
			}
			j.outcome = capabilities.OutcomeNoEffect
			j.reconciled = true
			return executionErr
		}
		tc.IsError, tc.Result = false, summary
		j.reconciled = true
	}
	if reconciledHint == capabilities.OutcomeUnknown {
		if err := savePersistedUnknownOutcome(j.root, j.dir, j.session, j.request, j.operation, j.name, tc.Result); err != nil {
			return fmt.Errorf("UNKNOWN_OUTCOME: unknown-outcome journal could not persist: %w", err)
		}
		j.outcome = capabilities.OutcomeUnknown
		return ctx.Err()
	}
	// Desktop process lifecycle fail-closed: launched detached apps (STARTED/RUNNING) or
	// canceled/UNKNOWN desktop operations MUST NOT be marked committed in the WAL.
	if evidence.Process != nil {
		ls := strings.TrimSpace(evidence.Process.LifecycleState)
		if evidence.Process.Canceled || ls == capabilities.ProcessLifecycleUnknown || ls == capabilities.ProcessLifecycleStarted || ls == capabilities.ProcessLifecycleRunning {
			if err := savePersistedUnknownOutcome(j.root, j.dir, j.session, j.request, j.operation, j.name, tc.Result); err != nil {
				return fmt.Errorf("UNKNOWN_OUTCOME: desktop lifecycle journal could not persist: %w", err)
			}
			j.outcome = capabilities.OutcomeUnknown
			return ctx.Err()
		}
	}
	// External RPC (MCP) fail-closed: NEVER persist OpStatusCommitted from an RPC response digest
	// alone! Only host-verified read-only queries clear as OutcomeNoEffect, and only independent
	// readback-verified mutations commit; unverified/accepted/pending/mismatched calls halt as UNKNOWN_OUTCOME.
	if evidence.ExternalCall != nil {
		ec := evidence.ExternalCall
		if ec.IdentityMismatch ||
			ec.RemoteState == capabilities.ExternalRemoteAccepted ||
			ec.RemoteState == capabilities.ExternalRemotePending ||
			ec.EffectState == capabilities.ExternalEffectUnknown ||
			ec.EffectState == capabilities.ExternalEffectUnverified ||
			ec.EffectState == capabilities.ExternalEffectAcceptedPending {
			if err := savePersistedUnknownOutcome(j.root, j.dir, j.session, j.request, j.operation, j.name, tc.Result); err != nil {
				return fmt.Errorf("UNKNOWN_OUTCOME: external call journal could not persist: %w", err)
			}
			j.outcome = capabilities.OutcomeUnknown
			return ctx.Err()
		}
		if ec.ReadOnlyTool &&
			ec.TransportAck &&
			ec.ProtocolStatus == capabilities.ExternalProtocolSuccess &&
			ec.RemoteState == capabilities.ExternalRemoteCompleted &&
			ec.EffectState == capabilities.ExternalEffectReadOnly {
			if err := clearProvenNoEffectIntent(j.root, j.dir, j.session, j.operation); err != nil {
				return fmt.Errorf("UNKNOWN_OUTCOME: read-only external call journal could not persist: %w", err)
			}
			j.outcome = capabilities.OutcomeNoEffect
			return ctx.Err()
		}
	}
	if reconciledHint == capabilities.OutcomeNoEffect {
		if err := clearProvenNoEffectIntent(j.root, j.dir, j.session, j.operation); err != nil {
			return fmt.Errorf("UNKNOWN_OUTCOME: no-effect completion journal could not persist: %w", err)
		}
		j.outcome = capabilities.OutcomeNoEffect
		return ctx.Err()
	}
	if err := savePersistedExecutedKey(j.root, j.dir, j.session, j.request, j.operation, j.name, tc.Result); err != nil {
		return fmt.Errorf("UNKNOWN_OUTCOME: completion journal could not persist: %w", err)
	}
	j.outcome = capabilities.OutcomeCommitted
	return ctx.Err() // A committed effect does not turn canceled task into success.
}

// Every host-dispatched call uses the same registry/schema/scope preflight as
// runAgent. Context authority is supplied by the host, never by model args.
func (h *AgentRuntime) preflightExecution(ctx context.Context, session string, tc ToolCall, manager *capabilities.Manager) error {
	return h.preflightExecutionWithApprovalGate(ctx, session, tc, manager, h.GetPermissionMode() == "ask", "")
}

func (h *AgentRuntime) preflightExecutionWithApprovalGate(ctx context.Context, session string, tc ToolCall, manager *capabilities.Manager, allowDeferredApproval bool, operationID string) error {
	profile := profileFromContext(ctx)
	if profile == HarnessMinimal {
		name := tc.Name
		if manager != nil {
			name = manager.CanonicalToolName(name)
		}
		if !profile.allowsTool(name) {
			return fmt.Errorf("HARNESS_PROFILE_TOOL_DISABLED: %s is unavailable in the Minimal profile", name)
		}
	}
	if err := checkDomainAttempt(ctx); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if manager == nil {
		return fmt.Errorf("capability manager unavailable")
	}
	name := manager.CanonicalToolName(tc.Name)
	if _, controlled := ctx.Value(domainAttemptContextKey{}).(*DomainAttempt); controlled && name != "write_file" {
		for _, effect := range capabilities.ResolveToolCallEffects(manager, name, tc.Arguments) {
			if effect != EffectRead {
				return fmt.Errorf("UNSUPPORTED_DOMAIN_EFFECT: %s", name)
			}
		}
	}
	depth, _ := ctx.Value(workerDepthKey{}).(int)
	if depth > 0 && (name == "spawn_subagent" || name == "delegate_task") {
		return fmt.Errorf("WORKER_DEPTH_EXCEEDED: recursive worker dispatch is not allowed")
	}
	scope := ResolveTrustedActionScope(ctx, h.GetPermissionMode(), false, nil, h.effectiveWorkspaceRoot())
	if pe := h.validateToolBatchWithManager(session, scope, []ToolCall{tc}, manager, operationID); pe != nil {
		if !(pe.Code == "APPROVAL_REQUIRED" && allowDeferredApproval) {
			return fmt.Errorf("%s", pe.FormattedMessage)
		}
	}
	return nil
}

// Rebase only a host-created isolated worktree; effects/expiry/target limits
// remain inherited. No caller-supplied path can widen the parent authority.
func rebaseWorkerScope(ctx context.Context, root string) context.Context {
	scope, ok := ctx.Value(actionScopeContextKey{}).(ActionScope)
	if !ok {
		return ctx
	}
	old := scope.WorkspaceRoot
	scope.AllowedTargets = append([]string(nil), scope.AllowedTargets...)
	for i, target := range scope.AllowedTargets {
		if filepath.IsAbs(target) {
			rel, err := filepath.Rel(old, target)
			if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				scope.AllowedTargets[i] = filepath.Join(root, rel)
			}
		}
	}
	scope.WorkspaceRoot = root
	return WithActionScope(ctx, scope)
}
