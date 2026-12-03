package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"
	"ttgide/internal/agent"
	"ttgide/internal/capabilities"
	"ttgide/internal/storage/sqlite"
)

type assistantParentSessionKey struct{}
type supervisedCodeContextKey struct{}

func (s *assistantService) checkSupervisedChildAccess(ctx context.Context, child string) error {
	parent, _ := ctx.Value(assistantParentSessionKey{}).(string)
	if parent == "" {
		return nil
	}
	ws := s.workspace()
	db, release, err := s.database()
	if err != nil {
		return err
	}
	defer release()
	r, err := db.GetIDEDelegationByChild(ws, child)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if r.Parent != parent {
		return fmt.Errorf("supervised task belongs to another parent conversation")
	}
	return nil
}

func keepAssistantActivityEvent(kind string) bool {
	switch kind {
	case "thought", "thinking", "thought_stream", "thinking_stream":
		return false
	}
	return true
}

func (s *assistantService) snapshotKnownCodeTasks() map[string]bool {
	s.mu.Lock()
	out := make(map[string]bool, len(s.codeTasks)+4)
	for k := range s.codeTasks {
		out[k] = true
	}
	s.mu.Unlock()
	if s.app != nil {
		if rt := s.app.currentAgentRuntime(); rt != nil {
			for _, active := range rt.ActiveRunIDs() {
				out[active] = true
			}
		}
	}
	return out
}

// Recovery reads durable child results only; it never dispatches or retries work.
func (s *assistantService) refreshSupervisionRowsWithKnown(db *sqlite.DB, rows []sqlite.IDEDelegation, known map[string]bool) []sqlite.IDEDelegation {
	for i, rec := range rows {
		if rec.State != "RUNNING" && rec.State != "DISPATCHING" {
			continue
		}
		if known[rec.Child] {
			continue
		}
		rows[i].State = "INTERRUPTED_UNKNOWN"
		if rec.State == "DISPATCHING" {
			continue
		}
		root, err := db.GetSessionWorkspacePath(rec.Child)
		if err != nil || !sameWorkspace(root, rec.Workspace) {
			continue
		}
		messages, err := db.GetMessages(rec.Child)
		if err != nil {
			continue
		}
		for j := len(messages) - 1; j >= 0; j-- {
			m := messages[j]
			if !strings.HasPrefix(m.ID, rec.Child+"_result_") {
				continue
			}
			state := "UNVERIFIED"
			var plan agent.Plan
			if m.Sender == "error" {
				state = "FAILED"
			} else if m.Sender == "assistant" && strings.TrimSpace(m.Content) != "" && json.Unmarshal([]byte(m.ToolCallsJSON), &plan) == nil && plan.TaskCompleted {
				state = "SUCCEEDED"
			}
			if db.FinishIDEDelegation(rec.Child, state, m.Content) == nil {
				rows[i].State, rows[i].Result = state, m.Content
			}
			break
		}
	}
	return rows
}

func (s *assistantService) refreshSupervisionRows(db *sqlite.DB, rows []sqlite.IDEDelegation) []sqlite.IDEDelegation {
	return s.refreshSupervisionRowsWithKnown(db, rows, s.snapshotKnownCodeTasks())
}

func (s *assistantService) latestCodeTaskForParent(ctx context.Context) string {
	parent, _ := ctx.Value(assistantParentSessionKey{}).(string)
	if parent == "" {
		return s.latestDelegatedCodeSession()
	}
	ws := s.workspace()
	db, release, err := s.database()
	if err != nil {
		return ""
	}
	defer release()
	rows, err := db.ListIDEDelegations(ws, parent)
	if err != nil || len(rows) == 0 {
		return ""
	}
	return rows[0].Child
}

func (s *assistantService) cancelSupervisedChildren(parent string) {
	ws := s.workspace()
	db, release, err := s.database()
	if err != nil {
		return
	}
	rows, err := db.ListRunningIDEDelegations(ws, parent)
	release()
	if err != nil {
		return
	}
	var cancels []context.CancelFunc
	s.mu.Lock()
	for _, r := range rows {
		if r.State == "RUNNING" {
			if cancel := s.codeTasks[r.Child]; cancel != nil {
				cancels = append(cancels, cancel)
			}
		}
	}
	s.mu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
}

func delegationArgs(args map[string]any) map[string]any {
	out := map[string]any{}
	for _, key := range []string{"action", "task_id", "previous_task_id", "goal", "files", "model", "target", "mode", "wait", "open_in_ide"} {
		if v, ok := args[key]; ok {
			out[key] = v
		}
	}
	return out
}

// childCompletionEvidence separates model answer, execution finish, requested work,
// artifact changes, and test oracle verification (Task 2 — prevents false SUCCEEDED).
type childCompletionEvidence struct {
	ModelReturnedAnswer    bool     `json:"model_returned_answer"`
	ChildExecutionFinished bool     `json:"child_execution_finished"`
	RequestedWorkCompleted bool     `json:"requested_work_completed"`
	ArtifactsVerified      bool     `json:"artifacts_verified"`
	TestsVerified          bool     `json:"tests_verified"`
	TestsFailed            bool     `json:"tests_failed"`
	GoalRequiresEdit       bool     `json:"goal_requires_edit"`
	FilesChanged           []string `json:"files_changed,omitempty"`
	TestSummary            string   `json:"test_summary,omitempty"`
	FailureReason          string   `json:"failure_reason,omitempty"`
	ErrorClass             string   `json:"error_class,omitempty"`
	RepairGuidance         string   `json:"repair_guidance,omitempty"`
	RepairSuggested        bool     `json:"repair_suggested,omitempty"`
}

func truncateUTF8BytesSupervision(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && (s[cut]&0xC0) == 0x80 {
		cut--
	}
	return s[:cut]
}

func contractHasCap(contract *agent.CompletionContract, want agent.ActionCapability) bool {
	if contract == nil {
		return false
	}
	for _, c := range contract.RequiredCapabilities {
		if c == want {
			return true
		}
	}
	return false
}

func contractRequiresProjectEdit(contract *agent.CompletionContract) bool {
	if contract == nil {
		return false
	}
	if contract.RequestedPatch != nil || contractHasCap(contract, agent.CapProjectWrite) {
		return true
	}
	if len(contract.TargetFiles) > 0 && contract.RequiresAction && (contract.RequiresStateMutation || contract.Expectation == agent.ExpectationStateChange) {
		return true
	}
	// Non-project state changes (desktop control, schedule, scratch deliverable, delegation-only, external)
	// do not require project source edits unless CapProjectWrite or TargetFiles were also requested.
	if contractHasCap(contract, agent.CapDesktopControl) ||
		contractHasCap(contract, agent.CapScheduleWrite) ||
		contractHasCap(contract, agent.CapScratchWrite) ||
		contractHasCap(contract, agent.CapAgentDelegation) ||
		contractHasCap(contract, agent.CapExternalMutation) {
		return false
	}
	if contract.Expectation == agent.ExpectationStateChange && contract.RequiresStateMutation && !contract.RequiresDeliverableArtifact {
		return true
	}
	return false
}

func receiptHasFileWriteEffect(effects []agent.EffectKind) bool {
	for _, e := range effects {
		if e == agent.EffectFileWrite {
			return true
		}
	}
	return false
}

// nilContractGoalRequiresEdit is used ONLY when a legacy direct caller invokes
// evaluateChildCompletion with plan.CompletionContract == nil. Runtime executions
// ALWAYS propagate a structured CompletionContract (see contractRequiresProjectEdit).
func nilContractGoalRequiresEdit(goal string) bool {
	low := strings.ToLower(strings.TrimSpace(goal))
	if low == "" {
		return false
	}
	for _, ro := range []string{"only analyze", "analyze only", "read-only", "read only", "explain only", "inspect only", "just explain"} {
		if strings.Contains(low, ro) {
			return false
		}
	}
	if strings.HasPrefix(low, "analyze ") || strings.HasPrefix(low, "explain ") || strings.HasPrefix(low, "inspect ") || strings.HasPrefix(low, "review ") {
		return false
	}
	for _, mut := range []string{"fix ", "edit ", "modify ", "update ", "patch ", "implement ", "refactor ", "repair ", "sửa ", "chỉnh sửa "} {
		if strings.Contains(low, mut) {
			return true
		}
	}
	return false
}

func evaluateChildCompletion(goal string, plan *agent.Plan, runErr error, text string) (string, childCompletionEvidence) {
	var contract *agent.CompletionContract
	if plan != nil {
		contract = plan.CompletionContract
	}
	requiresEdit := contractRequiresProjectEdit(contract)
	if contract == nil {
		effGoal := strings.TrimSpace(goal)
		if effGoal == "" && plan != nil {
			effGoal = strings.TrimSpace(plan.Goal)
		}
		requiresEdit = nilContractGoalRequiresEdit(effGoal)
	}
	gateCmd := ""
	if contract != nil {
		gateCmd = strings.TrimSpace(contract.GateCommand)
	}
	ev := childCompletionEvidence{
		ModelReturnedAnswer:    strings.TrimSpace(text) != "",
		ChildExecutionFinished: runErr == nil,
		GoalRequiresEdit:       requiresEdit,
	}
	seenFiles := map[string]bool{}
	if plan != nil {
		for _, tc := range plan.ToolCalls {
			rec := tc.Receipt
			if rec == nil {
				continue
			}
			// Artifact verification requires verified operation receipt, canonical absolute target,
			// postimage SHA-256 hash, and session/task ownership lineage (never bare tool success or path strings).
			if rec.Success && rec.Verified && receiptHasFileWriteEffect(rec.Effects) {
				target := strings.TrimSpace(rec.CanonicalTarget)
				postHash := strings.TrimSpace(rec.PostimageSHA256)
				hasLineage := strings.TrimSpace(rec.SessionID) != "" || strings.TrimSpace(rec.RootTaskID) != ""
				if target != "" && filepath.IsAbs(target) && postHash != "" && !strings.EqualFold(postHash, "MISSING") && hasLineage {
					normKey := capabilities.CanonicalFileTarget(target)
					if !seenFiles[normKey] {
						seenFiles[normKey] = true
						ev.FilesChanged = append(ev.FilesChanged, filepath.ToSlash(filepath.Clean(target)))
					}
					ev.ArtifactsVerified = len(ev.FilesChanged) > 0
				}
			}
			// Test/oracle verification requires structured ProcessEvidence matching a registered GateCommand
			// (never substring-matching "test"/"build" or accepting echo "test passed").
			if rec.CanonicalID == "run_command" && gateCmd != "" {
				cmdStr, _ := tc.Arguments["command"].(string)
				if strings.TrimSpace(cmdStr) == "" {
					cmdStr, _ = tc.Arguments["CommandLine"].(string)
				}
				if strings.TrimSpace(cmdStr) == gateCmd {
					snippet := strings.TrimSpace(tc.Result)
					if len(snippet) > 360 {
						snippet = truncateUTF8BytesSupervision(snippet, 360) + "..."
					}
					ev.TestSummary = snippet
					for _, e := range rec.Evidence {
						if e.Kind == capabilities.EvidenceProcess && e.ExitCode != nil {
							if *e.ExitCode == 0 {
								ev.TestsVerified = rec.Success && rec.Verified
								ev.TestsFailed = false
							} else {
								ev.TestsVerified = false
								ev.TestsFailed = true
							}
							break
						}
					}
				}
			}
		}
	}
	if runErr != nil {
		if errors.Is(runErr, context.Canceled) {
			ev.FailureReason = "child task canceled"
			ev.ErrorClass = "canceled"
			return "CANCELLED", ev
		}
		ev.FailureReason = runErr.Error()
		errLower := strings.ToLower(ev.FailureReason)
		switch {
		case strings.Contains(errLower, "opencode bridge") || strings.Contains(errLower, ":5050") || strings.Contains(errLower, "không thể kết nối") || strings.Contains(errLower, "connection refused"):
			ev.ErrorClass = "provider_connection"
			ev.RepairGuidance = "Child failed connecting to the specified model endpoint. Retry ide_control(action='run_task', wait=true) OMITTING the 'model' parameter so the active IDE code_model is used. Do NOT call edit_file directly on project files."
		case strings.Contains(errLower, "429") || strings.Contains(errLower, "quota") || strings.Contains(errLower, "resource_exhausted") || strings.Contains(errLower, "503"):
			ev.ErrorClass = "provider_quota"
			ev.RepairGuidance = "Provider rate-limit or quota error. Do not spam retries; report the exact provider error to the user."
		default:
			ev.ErrorClass = "runtime_error"
			ev.RepairGuidance = "Inspect failure_reason and dispatch ONE targeted repair task via ide_control(action='run_task', wait=true) omitting 'model' (never call edit_file directly on project files)."
		}
		ev.RepairSuggested = ev.ErrorClass != "provider_quota"
		return "FAILED", ev
	}
	if ev.TestsFailed {
		ev.FailureReason = "child test/build command failed: " + ev.TestSummary
		ev.ErrorClass = "test_failure"
		ev.RepairGuidance = "Dispatch ONE targeted repair task via ide_control(action='run_task', wait=true) quoting the exact failing test output and omitting 'model'. Never call edit_file directly on project files."
		ev.RepairSuggested = true
		return "FAILED", ev
	}
	if ev.GoalRequiresEdit && len(ev.FilesChanged) == 0 {
		ev.FailureReason = "coding task requested modifications but no project files were changed"
		ev.ErrorClass = "no_changes"
		ev.RepairGuidance = "Dispatch ONE targeted repair task via ide_control(action='run_task', wait=true) instructing the Coding Agent to apply the required code edits and run the test suite. Never call edit_file directly on project files."
		ev.RepairSuggested = true
		return "UNVERIFIED", ev
	}
	if plan != nil && plan.TaskCompleted && ev.ModelReturnedAnswer {
		ev.RequestedWorkCompleted = true
		return "SUCCEEDED", ev
	}
	ev.FailureReason = "child finished without verified task completion"
	ev.ErrorClass = "unverified"
	ev.RepairGuidance = "Dispatch ONE targeted repair task via ide_control(action='run_task', wait=true) omitting 'model' or report the exact blocker."
	ev.RepairSuggested = true
	return "UNVERIFIED", ev
}

func delegationPhaseForState(state string) (phase, nextStep string) {
	switch state {
	case "DISPATCHING":
		return "DISPATCHED", "Child task claim recorded. Wait for RUNNING transition."
	case "RUNNING":
		return "WAITING_CHILD", "Child is actively executing. Call ide_control(action='task_status', task_id=..., wait=true) to await completion event; do NOT repeatedly run_command or read_file on files being edited."
	case "SUCCEEDED":
		return "CHILD_RESULT_RECEIVED", "Child finished with verified changes. Proceed to VERIFYING: run independent oracle test (e.g. run_command) and report verified results to the user."
	case "FAILED", "UNVERIFIED":
		return "REPAIRING_IF_NEEDED", "Child did not complete requested work cleanly. Inspect child_evidence (error_class, failure_reason, repair_guidance) and dispatch ONE targeted repair task via ide_control(action='run_task', wait=true) omitting 'model' (NEVER call edit_file/write_file directly on project files), or report the exact blocker if repair budget is exhausted."
	case "CANCELLED":
		return "FAILED", "Child task was canceled. Report cancellation status to the user."
	default:
		return "WAITING_CHILD", "Inspect task_status before continuing."
	}
}

func delegationAcknowledgement(rec sqlite.IDEDelegation) string {
	phase, nextStep := delegationPhaseForState(rec.State)
	compactResult := rec.Result
	var parsedEv *childCompletionEvidence
	if strings.HasPrefix(rec.Result, "{") {
		var env struct {
			Summary  string                   `json:"summary"`
			Evidence *childCompletionEvidence `json:"evidence"`
		}
		if json.Unmarshal([]byte(rec.Result), &env) == nil && env.Evidence != nil {
			parsedEv = env.Evidence
			compactResult = env.Summary
		}
	}
	if len(compactResult) > 1500 {
		compactResult = compactResult[:1500] + "... [truncated]"
	}
	payload := map[string]any{
		"task_id":                    rec.Child,
		"parent_session_id":          rec.Parent,
		"state":                      rec.State,
		"phase":                      phase,
		"handoff_acknowledged":       true,
		"worker_completion_verified": rec.State == "SUCCEEDED",
		"result":                     compactResult,
		"next_actionable_step":       nextStep,
		"notice":                     "Known delegation; never resubmit identical run_task. Use task_status(wait=true) if state is RUNNING.",
	}
	if parsedEv != nil {
		payload["child_evidence"] = parsedEv
	}
	if capabilities.TaskContractEnabled() {
		view := delegationTaskContract(rec)
		payload["task_contract"] = view
	}
	data, _ := json.Marshal(payload)
	return string(data)
}

func (s *assistantService) AwaitChildCompletion(ctx context.Context, childID string, limit time.Duration) error {
	s.mu.Lock()
	done := s.codeDone[childID]
	s.mu.Unlock()
	if done == nil {
		return nil
	}
	return waitForDelegatedTask(ctx, done, limit)
}

func (s *assistantService) RegisterChildWakeup(childID string, cb func(sqlite.IDEDelegation)) {
	if childID == "" || cb == nil {
		return
	}
	s.mu.Lock()
	if s.childWaiters == nil {
		s.childWaiters = map[string][]func(sqlite.IDEDelegation){}
	}
	s.childWaiters[childID] = append(s.childWaiters[childID], cb)
	s.mu.Unlock()
}

func (s *assistantService) RecoverParentDelegations(parentSession string) ([]sqlite.IDEDelegation, error) {
	known := s.snapshotKnownCodeTasks()
	ws := s.workspace()
	db, release, err := s.database()
	if err != nil {
		return nil, err
	}
	defer release()
	rows, err := db.ListIDEDelegations(ws, parentSession)
	if err != nil {
		return nil, err
	}
	return s.refreshSupervisionRowsWithKnown(db, rows, known), nil
}

func delegationTaskLink(rec sqlite.IDEDelegation) capabilities.TaskLink {
	return capabilities.TaskLink{
		Identity:      capabilities.TaskIdentity{Source: "ide", Namespace: rec.Workspace, SessionID: rec.Child, NativeID: rec.Child},
		Parent:        capabilities.TaskIdentity{Source: "runtime", Namespace: rec.Workspace, SessionID: rec.Parent, NativeID: rec.Request},
		CorrelationID: rec.Request, OperationID: rec.Operation, AttemptID: rec.Child,
	}
}

func delegationTaskContract(rec sqlite.IDEDelegation) capabilities.TaskContractV1 {
	return capabilities.ObserveTask(delegationTaskLink(rec), "ide", rec.State, rec.Result, nil, rec.State == "SUCCEEDED", []capabilities.TaskReceipt{{ID: rec.Operation, Tool: "ide_control", Outcome: delegationReceiptOutcome(rec.State), Verified: rec.State != "DISPATCHING" && rec.State != "INTERRUPTED_UNKNOWN"}})
}

func delegationReceiptOutcome(state string) string {
	if state == "DISPATCHING" || state == "INTERRUPTED_UNKNOWN" {
		return "UNKNOWN_OUTCOME"
	}
	return "COMMITTED"
}

func waitForDelegatedTask(ctx context.Context, done <-chan struct{}, limit time.Duration) error {
	if deadline, ok := ctx.Deadline(); ok {
		until := time.Until(deadline)
		margin := until - 10*time.Second
		if margin < 5*time.Second {
			margin = until / 2
		}
		if margin < limit {
			limit = margin
		}
	}
	if limit <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(limit)
	defer timer.Stop()
	select {
	case <-done:
		return nil
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *assistantService) supervisedRunTask(ctx context.Context, id, goal, model string, files []string, open, wait bool, args map[string]any) (string, error) {
	parent, _ := ctx.Value(assistantParentSessionKey{}).(string)
	meta, ok := capabilities.OperationMetaFromContext(ctx)
	if !ok || parent == "" {
		return "", fmt.Errorf("missing trusted parent/operation identity for IDE delegation")
	}
	if strings.TrimSpace(id) != "" {
		return "", fmt.Errorf("run_task creates a supervised child; use steer_task for an existing task_id")
	}
	if strings.TrimSpace(goal) == "" {
		return "", fmt.Errorf("thiếu mục tiêu code")
	}
	if s.app != nil && s.app.usageAcc != nil {
		if used, limit, exceeded := s.app.usageAcc.CheckTaskBudget(parent); exceeded {
			return "", fmt.Errorf("GLOBAL_TOKEN_BUDGET_EXCEEDED: root_task=%s used=%d limit=%d; refusing to launch child coding task", parent, used, limit)
		}
	}
	if strings.TrimSpace(model) != "" {
		if _, mErr := s.app.resolveConfiguredModel(model); mErr != nil {
			models := s.app.GetAIModels()
			ids := make([]string, 0, len(models))
			for _, m := range models {
				ids = append(ids, m.ID)
			}
			return "", fmt.Errorf("%w (configured models: %v; omit 'model' to use the IDE's active model)", mErr, ids)
		}
	}
	ws := s.workspace()
	db, release, err := s.database()
	if err != nil {
		return "", err
	}
	rec, fresh, err := db.ClaimIDEDelegation(ws, parent, meta.RequestID, meta.OperationID, delegationArgs(args), goal)
	release()
	if err != nil {
		return "", err
	}
	if !fresh {
		if rec.State == "DISPATCHING" {
			return "", fmt.Errorf("UNKNOWN_OUTCOME: interrupted dispatch claim; do not relaunch")
		}
		s.recordDelegationEvidence(ctx, rec)
		return delegationAcknowledgement(rec), nil
	}
	launchCtx := context.WithValue(ctx, supervisedCodeContextKey{}, rec)
	launchCtx = agent.WithUsageAttribution(launchCtx, parent, parent, rec.Child, "coding_agent")
	_, done, err := s.launchCodeTurnWithContext(launchCtx, rec.Child, goal, model, files, open)
	if err != nil {
		return "", err
	}
	if wait {
		if err = waitForDelegatedTask(ctx, done, 90*time.Second); err != nil {
			return "", err
		}
	}
	db, release, err = s.database()
	if err != nil {
		return "", err
	}
	defer release()
	rec, err = db.GetIDEDelegation(rec.Workspace, rec.Parent, rec.Request, rec.Operation)
	if err != nil {
		return "", err
	}
	s.recordDelegationEvidence(ctx, rec)
	return delegationAcknowledgement(rec), nil
}

func (s *assistantService) reconcileIDEDelegation(ctx context.Context, op string, args map[string]any) (bool, string, error) {
	if args["action"] != "run_task" {
		return false, "", fmt.Errorf("no reconciler for this IDE side effect")
	}
	parent, _ := ctx.Value(assistantParentSessionKey{}).(string)
	meta, ok := capabilities.OperationMetaFromContext(ctx)
	if !ok || parent == "" || meta.OperationID != op {
		return false, "", fmt.Errorf("delegation identity mismatch")
	}
	ws := s.workspace()
	db, release, err := s.database()
	if err != nil {
		return false, "", err
	}
	defer release()
	rec, err := db.GetIDEDelegation(ws, parent, meta.RequestID, op)
	if errors.Is(err, sql.ErrNoRows) {
		return false, "", nil
	}
	if err != nil {
		return false, "", err
	}
	raw, err := json.Marshal(delegationArgs(args))
	if err != nil {
		return false, "", err
	}
	fp := sha256.Sum256(raw)
	if rec.Fingerprint != hex.EncodeToString(fp[:]) || rec.State == "DISPATCHING" {
		return false, "", fmt.Errorf("UNKNOWN_OUTCOME: delegation binding not independently confirmed")
	}
	s.recordDelegationEvidence(ctx, rec)
	return true, delegationAcknowledgement(rec), nil
}

func (s *assistantService) finishSupervisedCode(rec sqlite.IDEDelegation, plan *agent.Plan, runErr error, text string) {
	goal := ""
	if plan != nil {
		goal = plan.Goal
	}
	if strings.TrimSpace(goal) == "" {
		if db, rel, err := s.database(); err == nil {
			if msgs, mErr := db.GetMessages(rec.Child); mErr == nil && len(msgs) > 0 {
				goal = msgs[0].Content
			}
			rel()
		}
	}
	state, ev := evaluateChildCompletion(goal, plan, runErr, text)
	summary := strings.TrimSpace(text)
	if len(summary) > 1200 {
		summary = truncateUTF8BytesSupervision(summary, 1200) + "... [truncated]"
	}
	storedEnvelope, _ := json.Marshal(map[string]any{
		"summary":  summary,
		"evidence": ev,
	})
	storedText := string(storedEnvelope)

	db, release, err := s.database()
	if err != nil {
		return
	}
	fresh, err := db.FinishIDEDelegationObserved(rec.Child, state, storedText)
	release()
	if err != nil || !fresh {
		return
	}
	rec.State, rec.Result = state, storedText
	s.mu.Lock()
	waiters := s.childWaiters[rec.Child]
	delete(s.childWaiters, rec.Child)
	s.mu.Unlock()
	for _, cb := range waiters {
		cb(rec)
	}
	payload := map[string]any{"task_id": rec.Child, "state": state, "evidence": ev}
	if capabilities.TaskContractEnabled() {
		payload["task_contract"] = delegationTaskContract(rec)
	}
	e := agent.AgentEvent{SessionID: rec.Parent, WorkspaceRoot: s.workspace(), Type: "delegated_task_finished", Payload: payload}
	s.mu.Lock()
	s.events[rec.Parent] = append(s.events[rec.Parent], e)
	if len(s.events[rec.Parent]) > 240 {
		s.events[rec.Parent] = s.events[rec.Parent][len(s.events[rec.Parent])-240:]
	}
	s.mu.Unlock()
	s.app.handleAgentEventForGeneration(s.ownerGen, s.workspace(), e)
}
