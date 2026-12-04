package agent

import (
	"context"
	"strings"
	"testing"
	"ttgide/internal/capabilities"
	tfContext "ttgide/internal/context"
)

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
