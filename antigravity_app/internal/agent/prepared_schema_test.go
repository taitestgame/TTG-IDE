package agent

import (
	"context"
	"strings"
	"testing"
	"ttgide/internal/capabilities"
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
