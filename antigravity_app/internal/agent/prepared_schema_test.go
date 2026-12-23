package agent

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"ttgide/internal/capabilities"
	"ttgide/internal/capabilities/tools/terminal"
	tfContext "ttgide/internal/context"
)

func TestTerminalPreparationOptionalFields(t *testing.T) {
	const session, request = "setup-session", "setup-request"
	root := t.TempDir()
	manager := capabilities.NewManager()
	terminal.RegisterRunCommandTool(manager, root)
	h := NewAgentRuntime(tfContext.NewEngine(root, nil), manager, nil, nil)
	h.SetPermissionMode("full")
	cfg := h.GetConfig()
	cfg.WorkspaceRoot = root
	h.SetConfig(cfg)
	h.sessions.lifecycle.setWorkingDir(session, root)
	h.discloseToolForSession(session, "run_command")
	prepare := func(effects []EffectKind, args map[string]any) (*PreparedOperation, error) {
		scope := NewActionScope("setup", effects, nil, root)
		scope.SessionID, scope.RequestID = session, request
		scope.AuthorizedSlotsByTool = map[string]int{"run_command": 1}
		return h.PrepareOperation(WithActionScope(WithRequestID(t.Context(), request), scope), session, ToolCall{ID: "check", Name: "run_command", Arguments: args}, manager)
	}
	args := map[string]any{"command": "node --version", "go_lsp": map[string]any{}, "code_navigation": nil, "script_path": nil, "interpreter": nil, "script_args": nil, "shell": nil, "venv": nil, "cwd": "project", "wait_ms": float64(35000)}
	effects := []EffectKind{EffectRead, EffectSystem, EffectFileWrite}
	op, err := prepare(effects, args)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := op.call.Arguments["go_lsp"]; ok {
		t.Fatal("navigation placeholder survived")
	}
	if _, err := prepare([]EffectKind{EffectRead}, args); err == nil {
		t.Fatal("read-only command admitted")
	}
	args["code_navigation"] = map[string]any{"line": 1}
	if _, err := prepare(effects, args); err == nil {
		t.Fatal("accepted malformed navigation")
	}
}

func TestAgentDesktopCaptureReceiptDoesNotHaltAfterRejectedCapture(t *testing.T) {
	const session, request, tool = "capture-session", "capture-request", "mcp__agent-desktop__agent_desktop_command"
	root := t.TempDir()
	manager := capabilities.NewManager()
	badCapture := errors.New("invalid capture options")
	manager.Register(capabilities.Tool{
		Definition: capabilities.ToolDefinition{Name: tool, Category: "mcp", Effects: []EffectKind{EffectExternal}},
		Handler: func(ctx context.Context, args map[string]any) (string, error) {
			evidence := capabilities.ToolEvidence{ExternalCall: &capabilities.ExternalCallEvidence{
				Protocol: capabilities.AgentDesktopLocalProtocol, EffectState: capabilities.ExternalEffectReadOnly, ReadOnlyTool: true,
			}}
			if args["args"] != nil {
				evidence.ExternalCall.RemoteState = capabilities.ExternalRemoteFailed
				evidence.ExternalCall.ProtocolStatus = capabilities.ExternalProtocolError
				capabilities.RecordToolEvidence(ctx, evidence)
				return "", badCapture
			}
			path, _, hash, err := capabilities.WriteContainedAtomicFile(root, []string{".ttgide", "mcp-media"}, "desktop-capture", ".png", []byte("synthetic hash input"), 128)
			if err != nil {
				return "", err
			}
			evidence.ExternalCall.TransportAck = true
			evidence.ExternalCall.ProtocolStatus = capabilities.ExternalProtocolSuccess
			evidence.ExternalCall.RemoteState = capabilities.ExternalRemoteCompleted
			evidence.Boundary = &capabilities.ExecutionBoundaryEvidence{Kind: capabilities.AgentDesktopCaptureBoundary, Enforced: true}
			evidence.Files = map[string]string{path: hash}
			capabilities.RecordToolEvidence(ctx, evidence)
			return "verified capture", nil
		},
	})
	h := NewAgentRuntime(tfContext.NewEngine(root, nil), manager, nil, nil)
	h.SetPermissionMode("full")
	cfg := h.GetConfig()
	cfg.WorkspaceRoot = root
	h.SetConfig(cfg)
	h.sessions.lifecycle.setWorkingDir(session, root)
	h.discloseToolForSession(session, tool)
	scope := NewActionScope("capture fixture", []EffectKind{EffectRead, EffectExternal}, nil, root)
	scope.SessionID, scope.RequestID = session, request
	scope.AuthorizedSlotsByTool = map[string]int{tool: 2}
	ctx := WithActionScope(WithRequestID(t.Context(), request), scope)
	run := func(id string, args map[string]any) (ToolCall, error) {
		t.Helper()
		op, err := h.PrepareOperation(ctx, session, ToolCall{ID: id, Name: tool, Arguments: args}, manager)
		if err != nil {
			t.Fatal(err)
		}
		call, executed, err := h.ExecutePrepared(ctx, op)
		if !executed || call.Receipt == nil {
			t.Fatalf("capture never reached the handler: %v", err)
		}
		return call, err
	}
	refused, err := run("reject-capture", map[string]any{"command": "screenshot", "args": []any{"--trace", "fixture.json"}})
	if !errors.Is(err, badCapture) || refused.Receipt.Outcome != capabilities.OutcomeNoEffect {
		t.Fatalf("rejected capture left an unresolved operation: %v, %+v", err, refused.Receipt)
	}
	captured, err := run("verified-capture", map[string]any{"command": "screenshot"})
	receipt := captured.Receipt
	if err != nil || !receipt.Verified || receipt.Outcome != capabilities.OutcomeNoEffect ||
		receipt.Metadata["verified_desktop_capture"] != "true" || !filepath.IsAbs(receipt.CanonicalTarget) || len(receipt.PostimageSHA256) != 64 {
		t.Fatalf("verified screenshot lost its artifact receipt: %v, %+v", err, receipt)
	}
}

func TestReadOnlyWorkerFailureDoesNotRequireMutationReconciliation(t *testing.T) {
	workspace := t.TempDir()
	manager := capabilities.NewManager()
	runtime := NewAgentRuntime(tfContext.NewEngine(workspace, nil), manager, nil, nil)
	workerErr := errors.New("worker did not supply a verified answer")
	manager.Register(capabilities.Tool{
		Definition: capabilities.ToolDefinition{Name: "spawn_subagent", Category: "agent", Effects: []capabilities.EffectKind{capabilities.EffectSystem}},
		Handler: func(ctx context.Context, _ map[string]any) (string, error) {
			capabilities.RecordToolEvidence(ctx, capabilities.ToolEvidence{
				TaskID: "owned-worker", AttemptID: "owned-worker", TaskState: "failed_no_effect",
			})
			return "", workerErr
		},
	})
	runtime.SetPermissionMode("full")
	cfg := runtime.GetConfig()
	cfg.WorkspaceRoot = workspace
	runtime.SetConfig(cfg)
	scope := NewActionScope("read-only delegation", []EffectKind{EffectRead}, nil, workspace)
	scope.AllowReadOnlySubagent = true
	ctx := WithActionScope(t.Context(), scope)
	op, err := runtime.PrepareOperation(ctx, "parent-session", ToolCall{
		ID: "read-only-worker-call", Name: "spawn_subagent", Arguments: map[string]any{"task": "inspect memo.txt"},
	}, manager)
	if err != nil {
		t.Fatal(err)
	}
	result, ran, err := runtime.ExecutePrepared(ctx, op)
	if !ran || !errors.Is(err, workerErr) || result.Receipt == nil || result.Receipt.Outcome != capabilities.OutcomeNoEffect ||
		result.Receipt.Success || result.Receipt.Verified {
		t.Fatalf("worker failure lost its no-effect proof: ran=%t, receipt=%+v, error=%v", ran, result.Receipt, err)
	}
}

func TestWorkerHookVetoKeepsReceiptInWorkerScope(t *testing.T) {
	const worker = "worker-session"
	workspace := t.TempDir()
	manager := capabilities.NewManager()
	manager.Register(capabilities.Tool{
		Definition: capabilities.ToolDefinition{Name: "find_files", Category: "search", Effects: []capabilities.EffectKind{capabilities.EffectRead}},
		Handler: func(context.Context, map[string]any) (string, error) {
			t.Fatal("vetoed tool was dispatched")
			return "", nil
		},
	})
	manager.Register(capabilities.Tool{
		Definition: capabilities.ToolDefinition{Name: "read_file", Category: "fs", Effects: []capabilities.EffectKind{capabilities.EffectRead}},
		Handler:    func(context.Context, map[string]any) (string, error) { return "confirmed content", nil },
	})
	runtime := NewAgentRuntime(tfContext.NewEngine(workspace, nil), manager, nil, nil)
	runtime.SetPermissionMode("full")
	runtime.SetRuntimeHooks(RuntimeHooks{BeforeTool: func(_ context.Context, _ string, call ToolCall) (bool, string, error) {
		return call.Name != "find_files", "Read this file directly under the workspace policy.", nil
	}})
	scope := NewActionScope("worker-read-only", []EffectKind{EffectRead}, nil, workspace)
	scope.SessionID = worker
	ctx := capabilities.WithExecutionProfile(WithActionScope(t.Context(), scope), worker, "worker")
	run := func(name string, args map[string]any) ToolCall {
		t.Helper()
		op, err := runtime.PrepareOperation(ctx, worker, ToolCall{ID: name, Name: name, Arguments: args}, manager)
		if err != nil {
			t.Fatal(err)
		}
		var checkpoint *Checkpoint
		result, ran, err := runtime.executeToolCallWithManager(context.WithValue(ctx, preparedOperationKey{}, op),
			worker, worker, "worker operation", op.displayCall(), &checkpoint, manager, nil, true)
		if err != nil || ran != (name == "read_file") {
			t.Fatalf("unexpected dispatch for %s: ran=%t error=%v", name, ran, err)
		}
		return result
	}
	blocked := run("find_files", map[string]any{"pattern": "memo.txt"})
	if r := blocked.Receipt; r == nil || r.SessionID != worker || r.Outcome != capabilities.OutcomeNoEffect ||
		r.Verified || r.Success || r.Metadata["policy_blocked"] != "runtime_hook" {
		t.Fatalf("missing scoped pre-dispatch rejection: %+v", r)
	}
	read := run("read_file", map[string]any{"path": "memo.txt"})
	receipts := BuildExecutionReceipts([]ToolCall{blocked, read}, manager)
	if ok, reason := VerifyCompletionAgainstContract(CompletionContract{RequiresAction: true}, scope, receipts, "confirmed content"); !ok {
		t.Fatalf("authorized read could not recover from a veto: %s", reason)
	}
}

func TestPreparedOperationSchemaDriftRejectsBeforeHandler(t *testing.T) {
	manager := capabilities.NewManager()
	calls := 0
	tool := capabilities.Tool{Definition: capabilities.ToolDefinition{Name: "read_file", Effects: []capabilities.EffectKind{capabilities.EffectRead}, Parameters: map[string]any{"type": "object", "properties": map[string]any{"path": map[string]any{"type": "string"}}, "required": []string{"path"}}}, Handler: func(context.Context, map[string]any) (string, error) { calls++; return "read", nil }}
	manager.Register(tool)
	h := NewAgentRuntime(nil, manager, nil, nil)
	h.SetPermissionMode("full")
	cfg := h.GetConfig()
	cfg.WorkspaceRoot = t.TempDir()
	h.SetConfig(cfg)
	ctx := WithHostTaskGrant(context.Background(), NewHostTaskGrant("schema-drift-test", []ActionCapability{CapProjectRead}, nil))
	p, e := h.PrepareOperation(ctx, "schema-drift", ToolCall{ID: "provider-call", Name: "read_file", Arguments: map[string]any{"path": "memo.txt"}}, manager)
	if e != nil {
		t.Fatal(e)
	}
	if p.Contract().SchemaSHA256 == "" {
		t.Fatal("missing schema observation")
	}
	// Re-registration through the existing registry, not a second registry.
	// Keep the original arguments valid: rejection must come from the pinned
	// schema seal, not merely the ordinary type checker catching a bad value.
	tool.Definition.Parameters = map[string]any{"type": "object", "properties": map[string]any{"path": map[string]any{"type": "string"}, "limit": map[string]any{"type": "number"}}, "required": []string{"path"}}
	manager.Register(tool)
	_, _, e = h.ExecutePrepared(ctx, p)
	if e == nil || !strings.Contains(e.Error(), "registered schema changed") || calls != 0 {
		t.Fatalf("schema drift dispatched: calls=%d err=%v", calls, e)
	}
}

func TestPreparedOperationSingleSlotSurvivesRevalidation(t *testing.T) {
	const session, request, tool = "one-slot-session", "one-slot-request", "mcp__fixture__search"
	workspace := t.TempDir()
	manager := capabilities.NewManager()
	calls := 0
	manager.Register(capabilities.Tool{
		Definition: capabilities.ToolDefinition{Name: tool, Effects: []capabilities.EffectKind{capabilities.EffectExternal}},
		Handler: func(ctx context.Context, args map[string]any) (string, error) {
			calls++
			if args["_project_root"] != workspace {
				t.Fatalf("dispatch did not receive the bound workspace: %v", args["_project_root"])
			}
			const reply = "empty synthetic search result"
			capabilities.RecordToolEvidence(ctx, capabilities.ToolEvidence{
				ExternalCall: &capabilities.ExternalCallEvidence{
					Protocol: "mcp-jsonrpc-2.0", Server: "fixture", Operation: "search",
					RequestDigest: capabilities.ExecutionDigest(args), ResponseDigest: capabilities.ExecutionDigest(reply),
					TransportAck: true, ProtocolStatus: capabilities.ExternalProtocolSuccess,
					RemoteState: capabilities.ExternalRemoteCompleted, EffectState: capabilities.ExternalEffectReadOnly,
					ReadOnlyTool: true,
				},
			})
			return reply, nil
		},
	})
	h := NewAgentRuntime(tfContext.NewEngine(workspace, nil), manager, nil, nil)
	h.SetPermissionMode("full")
	cfg := h.GetConfig()
	cfg.WorkspaceRoot = workspace
	h.SetConfig(cfg)
	h.sessions.lifecycle.setWorkingDir(session, workspace)
	scope := NewActionScope("one-slot-fixture", []EffectKind{EffectRead, EffectExternal}, nil, workspace)
	scope.SessionID, scope.RequestID = session, request
	scope.AuthorizedSlotsByTool = map[string]int{tool: 1}
	ctx := WithActionScope(WithRequestID(context.Background(), request), scope)

	call := ToolCall{ID: "read-one", Name: tool, Arguments: map[string]any{"query": "one"}}
	prepared, err := h.PrepareOperation(ctx, session, call, manager)
	if err != nil {
		t.Fatal(err)
	}
	if id := prepared.Contract().Identity.OperationID; id != CanonicalOperationKey(request, tool, call.Arguments) {
		t.Fatalf("prepared operation changed its durable identity: %s", id)
	}
	result, executed, err := h.ExecutePrepared(ctx, prepared)
	if err != nil || !executed || calls != 1 || result.Receipt == nil || !result.Receipt.Verified ||
		result.Receipt.Outcome != capabilities.OutcomeNoEffect {
		t.Fatalf("the only authorized invocation did not complete: executed=%t calls=%d receipt=%+v err=%v", executed, calls, result.Receipt, err)
	}

	distinct := ToolCall{ID: "read-two", Name: tool, Arguments: map[string]any{
		"query": "two", "_idempotency_key": prepared.Contract().Identity.OperationID,
	}}
	if _, err := h.PrepareOperation(ctx, session, distinct, manager); err == nil ||
		!strings.Contains(err.Error(), "ACTION_SLOT_BUDGET_EXCEEDED") || calls != 1 {
		t.Fatalf("distinct invocation escaped the one-slot limit: calls=%d err=%v", calls, err)
	}
}
