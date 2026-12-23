package agent

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"ttgide/internal/capabilities"
	skilltools "ttgide/internal/capabilities/tools/skills"
	"ttgide/internal/storage/sqlite"
)

func TestNativeResumeFencingAndBudgetAfterRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "resumable.db")
	db, e := sqlite.Open(path)
	if e != nil {
		t.Fatal(e)
	}
	defer func() { _ = db.Close() }()
	store, e := NewSQLiteResumableStore(db.Conn())
	if e != nil {
		t.Fatal(e)
	}
	rm := NewResumableManager(store)
	now := time.Now().UTC()
	task := ResumableTask{TaskID: "qa-resume", SessionID: "qa-session", SourceBaselineFingerprint: "local-fingerprint", Status: TaskStateInterrupted, FencingToken: 1, Workspace: filepath.Dir(path), Objective: "continue a read-only task",
		ContextSnapshot: &TaskContextSnapshot{NativeSeq: 2, RequestID: "request-qa", MaxTurns: 8, LastTurn: 2},
		PermissionScope: &TaskPermissionScope{PermissionMode: "read-only", AllowedTools: []string{"read_file"}, AllowedEffects: []capabilities.EffectKind{capabilities.EffectRead}},
		Budget:          &TaskBudgetState{MaxRequests: 8, UsedRequests: 2, MaxTokens: 12000, UsedTokens: 120}, Approval: ApprovalBinding{ExpiresAt: now.Add(time.Hour)}}
	task, e = rm.SaveCheckpoint(task)
	if e != nil {
		t.Fatal(e)
	}
	if e = db.Close(); e != nil {
		t.Fatal(e)
	}
	db, e = sqlite.Open(path)
	if e != nil {
		t.Fatal(e)
	}
	store, e = NewSQLiteResumableStore(db.Conn())
	if e != nil {
		t.Fatal(e)
	}
	rm = NewResumableManager(store)
	plan, restored, e := rm.PlanRecovery(task.TaskID, task.SourceBaselineFingerprint, now)
	if e != nil || !VerifyTaskIntegrity(restored) || !plan.CanResumeAutomatically || restored.Budget.UsedRequests != 2 || restored.ContextSnapshot.NativeSeq != 2 {
		t.Fatalf("persisted continuation not recoverable: %+v %v", plan, e)
	}
	if _, e := rm.AuthorizeLocalTaskResume(task.TaskID, "wrong-baseline", 1, now); e == nil || !strings.Contains(e.Error(), "STALE_SOURCE") {
		t.Fatalf("stale baseline accepted: %v", e)
	}
	var grants []*ResumeApprovalGrant
	for i := 0; i < 5; i++ {
		g, e := rm.AuthorizeLocalTaskResume(task.TaskID, task.SourceBaselineFingerprint, 1, now)
		if e != nil {
			t.Fatal(e)
		}
		grants = append(grants, g)
	}
	replies := make(chan error, 5)
	var wg sync.WaitGroup
	for _, g := range grants {
		wg.Add(1)
		go func(g *ResumeApprovalGrant) {
			defer wg.Done()
			_, _, e := rm.AcquireAutonomousRuntimeLease(task.TaskID, task.SourceBaselineFingerprint, now, g)
			replies <- e
		}(g)
	}
	wg.Wait()
	close(replies)
	count := 0
	for e := range replies {
		if e == nil {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("expected one winning fencing token, got %d", count)
	}
	actual, e := store.GetTask(task.TaskID)
	if e != nil || actual.Status != TaskStateResuming || actual.FencingToken != 2 || actual.Budget.UsedRequests != 2 {
		t.Fatalf("lease state: %+v %v", actual, e)
	}
	if _, e := rm.AuthorizeLocalTaskResume(task.TaskID, task.SourceBaselineFingerprint, 2, now); e == nil {
		t.Fatal("active lease ignored")
	}
	task.TaskID = "qa-unknown"
	task.Budget.UnknownUsagePending = true
	if _, e = rm.SaveCheckpoint(task); e != nil {
		t.Fatal(e)
	}
	for _, authorize := range []func(string, string, uint64, time.Time) (*ResumeApprovalGrant, error){rm.AuthorizeLocalTaskResume, rm.AuthorizeControlledNonIdempotentResume} {
		if grant, err := authorize(task.TaskID, task.SourceBaselineFingerprint, 1, now); grant != nil || err == nil || !strings.Contains(err.Error(), "UNKNOWN_OUTCOME") {
			t.Errorf("uncertain usage must block for reconciliation: %v", err)
		}
	}
	task.TaskID = "qa-budget"
	task.Budget.UnknownUsagePending = false
	task.Budget.UsedRequests = 8
	if _, e = rm.SaveCheckpoint(task); e != nil {
		t.Fatal(e)
	}
	if _, e = rm.AuthorizeLocalTaskResume(task.TaskID, task.SourceBaselineFingerprint, 1, now); e == nil || !strings.Contains(e.Error(), "BUDGET_EXHAUSTED") {
		t.Fatalf("budget reset: %v", e)
	}
}

func TestForgeValidationDoesNotLeaveUnresolvedOperation(t *testing.T) {
	root := t.TempDir()
	manager := capabilities.NewManager()
	skilltools.RegisterSkillsTools(manager, filepath.Join(root, ".ttgide", "skills"))
	const session, request, operation = "asst_forge_validation", "request", "tool_forge:fixture"
	args := map[string]any{
		"action": "create", "name": "fixture_filter", "description": "Fixture", "runtime": "go",
		"script": `import "os"
func main() { _ = os.Args }`,
	}
	if _, err := recordPreExecutionIntent(root, "", session, request, operation, "tool_forge", args); err != nil {
		t.Fatal(err)
	}
	ctx, sink := capabilities.WithToolEvidenceSink(t.Context())
	_, execErr := manager.Execute(ctx, "tool_forge", args)
	if execErr == nil {
		t.Fatal("restricted script was accepted")
	}
	j := &journaledTool{root: root, session: session, request: request, operation: operation, name: "tool_forge"}
	call := ToolCall{Name: "tool_forge", Arguments: args, IsError: true}
	if err := finishToolIntent(ctx, j, manager, &call, execErr, sink.Snapshot()); !errors.Is(err, execErr) || j.outcome != capabilities.OutcomeNoEffect {
		t.Fatalf("validation failure became %v, %v", j.outcome, err)
	}
	if _, err := recordPreExecutionIntent(root, "", session, request, operation, "tool_forge", args); err != nil {
		t.Fatal(err)
	}
	if err := savePersistedUnknownOutcome(root, "", session, request, operation, "tool_forge", execErr.Error()); err != nil {
		t.Fatal(err)
	}
	ReconcileAndLoadPersistedOps(t.Context(), manager, root, "", session, "next")
	if record := readPersistedOpLedger(root, "", session).Records[operation]; record.Status != OpStatusFailed {
		t.Fatalf("previous rejection did not reconcile: %s", record.Status)
	}
	valid := map[string]any{"action": "create", "name": "fixture_filter", "description": "Fixture", "runtime": "go", "script": "var _ = 0"}
	if _, err := manager.Execute(ctx, "tool_forge", valid); err != nil {
		t.Fatalf("corrected create failed: %v", err)
	}
}

func TestNativeDescribedForgeKeepsNegotiableCreateAction(t *testing.T) {
	manager := capabilities.NewManager()
	manager.Register(capabilities.Tool{Definition: capabilities.ToolDefinition{
		Name: "tool_forge", Deferred: true,
		Parameters: map[string]any{"type": "object", "properties": map[string]any{
			"action": map[string]any{"type": "string", "enum": []string{"create", "list", "delete"}},
		}},
	}})
	h := &AgentRuntime{capManager: manager}
	ceiling := ResolveHostCeilingScope("full", false, nil, t.TempDir())
	active := ReadOnlyActionScope("test")
	h.discloseToolForSession("asst_test", "tool_forge")
	base := h.appendSessionDescribedTools("asst_test", nil)
	for _, example := range []struct {
		negotiate bool
		want      []string
	}{{false, []string{"list"}}, {true, []string{"create", "list", "delete"}}} {
		schemas := h.filterToolSchemasForActiveTurn("asst_test", base, active, ceiling, example.negotiate)
		if len(schemas) != 1 {
			t.Fatalf("expected one forge schema, got %v", schemas)
		}
		fn := schemas[0]["function"].(map[string]any)
		params := fn["parameters"].(map[string]any)
		props := params["properties"].(map[string]any)
		got := props["action"].(map[string]any)["enum"].([]string)
		if !slices.Equal(got, example.want) {
			t.Fatalf("negotiate=%t, actions=%v, want %v", example.negotiate, got, example.want)
		}
	}
}

func TestNativeApprovalsUseActualToolArguments(t *testing.T) {
	manager := capabilities.NewManager()
	manager.Register(capabilities.Tool{Definition: capabilities.ToolDefinition{Name: "execute_code"}})
	manager.Register(capabilities.Tool{Definition: capabilities.ToolDefinition{Name: "browser_control"}})
	manager.Register(capabilities.Tool{Definition: capabilities.ToolDefinition{Name: "tool_forge"}})
	h := &AgentRuntime{capManager: manager}
	ceiling := ResolveHostCeilingScope("full", false, nil, t.TempDir())
	read := ReadOnlyActionScope("test")
	for _, tc := range []ToolCall{
		{Name: "execute_code", Arguments: map[string]any{"max_tool_calls": float64(0), "code": "func main() { fmt.Println(7) }"}},
		{Name: "browser_control", Arguments: map[string]any{"action": "tabs"}},
		{Name: "tool_forge", Arguments: map[string]any{"action": "list"}},
	} {
		if missing, _ := h.MissingCapabilitiesForToolBatch("test", []ToolCall{tc}, read, ceiling); len(missing) != 0 {
			t.Fatalf("%s unexpectedly requests approval for %v", tc.Name, missing)
		}
	}
	call := ToolCall{Name: "execute_code", Arguments: map[string]any{"max_tool_calls": float64(1), "code": "fmt.Println(7)"}}
	if missing, _ := h.MissingCapabilitiesForToolBatch("test", []ToolCall{call}, read, ceiling); len(missing) != 1 || missing[0] != CapCommandExec {
		t.Fatalf("code with tool RPC must still need command authorization: %v", missing)
	}
}

func TestInteractiveQuestionBudgetAndTerminalArguments(t *testing.T) {
	ctx := context.WithValue(t.Context(), nativeApprovalTimeKey{}, &nativeApprovalTime{executionDeadline: time.Now().Add(time.Minute)})
	if !waitsForInteractiveClarification(ctx, "ask_question") || waitsForInteractiveClarification(t.Context(), "ask_question") || waitsForInteractiveClarification(ctx, "run_command") {
		t.Fatal("wrong interactive timeout exemption")
	}
	raw := map[string]any{"command": "node --version", "code_navigation": map[string]any{}, "go_lsp": nil, "script_path": nil, "shell": nil, "interactive_pty": false, "wait_ms": float64(500)}
	clean := terminalArgs(raw)
	if len(raw) != 7 || len(clean) != 3 || clean["command"] != raw["command"] || clean["interactive_pty"] != false || clean["wait_ms"] != float64(500) {
		t.Fatal(clean)
	}
	for _, v := range []any{map[string]any{"path": "x"}, "wrong", false} {
		raw["go_lsp"] = v
		if terminalArgs(raw)["go_lsp"] == nil {
			t.Fatal("conflicting navigation silently removed")
		}
	}
}

func TestNativeApprovalPreservesExecutionTime(t *testing.T) {
	initial := time.Now().Add(200 * time.Millisecond)
	clock := &nativeApprovalTime{executionDeadline: initial}
	ctx := context.WithValue(context.Background(), nativeApprovalTimeKey{}, clock)
	granted, err := waitForNativeApproval(ctx, func(ctx context.Context) (bool, error) {
		if _, hasDeadline := ctx.Deadline(); hasDeadline {
			t.Fatal("the execution deadline must not limit the approval prompt")
		}
		time.Sleep(250 * time.Millisecond)
		return ctx.Err() == nil, ctx.Err()
	})
	if !granted || err != nil || time.Now().Before(initial) {
		t.Fatalf("approval failed after the original execution deadline: granted=%t err=%v", granted, err)
	}
	exec, finish := limitNativeExecution(ctx)
	defer finish()
	if d, _ := exec.Deadline(); d != clock.executionDeadline || exec.Err() != nil {
		t.Fatalf("execution time was not preserved: deadline=%v err=%v", d, exec.Err())
	}
}

func TestNativeApprovalRejectsExpiredOrCanceledGrant(t *testing.T) {
	for _, name := range []string{"parent deadline", "canceled"} {
		t.Run(name, func(t *testing.T) {
			parent, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
			defer cancel()
			clock := &nativeApprovalTime{executionDeadline: time.Now().Add(time.Second)}
			ctx := context.WithValue(parent, nativeApprovalTimeKey{}, clock)
			want := context.DeadlineExceeded
			if name == "canceled" {
				want = context.Canceled
			}
			granted, err := waitForNativeApproval(ctx, func(ctx context.Context) (bool, error) {
				if name == "canceled" {
					cancel()
				}
				<-ctx.Done()
				return true, nil
			})
			if granted || !errors.Is(err, want) {
				t.Fatalf("granted=%t err=%v, want denial with %v", granted, err, want)
			}
		})
	}
}

func TestNativeApprovalOnlyAcceptsItsOwnPrompt(t *testing.T) {
	t.Setenv("TTG_ASSISTANT_TEST", "")
	t.Setenv("TTG_LIVE_CANARY", "")
	h := &AgentRuntime{sessions: newSessionService()}
	var id string
	h.eventCallback = func(event AgentEvent) {
		if event.Type != "ask_question" {
			return
		}
		id, _ = event.Payload.(map[string]any)["approvalId"].(string)
		if id == "" || h.ResolveToolApproval("old-prompt", true) || !h.ResolveToolApproval(id, true) {
			t.Fatal("approval was not tied to the active prompt")
		}
	}
	ctx := context.WithValue(context.Background(), sessionIDContextKey{}, "vibe-test")
	answer, err := h.AskSingleChoiceQuestion(ctx, "Authorize command?", []string{"Approve", "Keep read-only"})
	if err != nil || answer != "Approve" || h.ResolveToolApproval(id, true) {
		t.Fatalf("unexpected approval answer %q, error %v", answer, err)
	}
}

func TestNativeApprovalRefreshesOnlyAnUngrantedScope(t *testing.T) {
	for _, explicit := range []bool{false, true} {
		h := &AgentRuntime{}
		workspace := t.TempDir()
		ctx := context.WithValue(context.Background(), nativeApprovalTimeKey{}, &nativeApprovalTime{executionDeadline: time.Now().Add(time.Second)})
		ceiling := ResolveHostCeilingScope("ask", false, nil, workspace)
		auth := ResolveTaskAuthorization(ctx, "ask", ceiling, false, false, nil, "", nil, workspace)
		auth.HasExplicitTaskGrant = explicit
		h.SetTaskAuthorizationHandler(func(context.Context, TaskAuthorizationRequest) (HostTaskGrant, bool, error) {
			auth.HostCeiling.ExpiresAt = time.Now().Add(-time.Second)
			auth.TrustedTaskScope.ExpiresAt = auth.HostCeiling.ExpiresAt
			return NewHostTaskGrant("test", []ActionCapability{CapCommandExec}, nil), true, nil
		})
		approved, _, err := newPermissionNegotiator().NegotiateCapabilities(ctx, h, &auth, TaskAuthorizationRequest{
			PermissionMode: "ask", WorkspaceRoot: workspace, RequestedCapabilities: []ActionCapability{CapCommandExec},
		})
		if approved == explicit || (err != nil) != explicit || (!explicit && !auth.TrustedTaskScope.HasCapability(CapCommandExec)) {
			t.Fatalf("explicit=%t: approved=%t, err=%v", explicit, approved, err)
		}
	}
}
