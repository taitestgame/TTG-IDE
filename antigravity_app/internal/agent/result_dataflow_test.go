package agent

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"ttgide/internal/capabilities"
)

func setupDataflow(t testing.TB) (*AgentRuntime, *capabilities.Manager, context.Context) {
	t.Helper()
	manager := capabilities.NewManager()
	rt := NewAgentRuntime(nil, manager, nil, nil)
	rt.SetPermissionMode("full")
	cfg := rt.GetConfig()
	cfg.WorkspaceRoot = t.TempDir()
	rt.SetConfig(cfg)
	ctx := WithRequestID(WithHostTaskGrant(context.Background(), NewHostTaskGrant("typed-dataflow-test", []ActionCapability{CapProjectRead}, nil)), "typed-dataflow-request")
	return rt, manager, ctx
}

func dataflowTool(name, input, kind string, fields map[string]string, run capabilities.ToolHandler) capabilities.Tool {
	return capabilities.Tool{
		Definition: capabilities.ToolDefinition{
			Name: name, Effects: []capabilities.EffectKind{capabilities.EffectRead},
			Parameters:   map[string]any{"type": "object", "properties": map[string]any{input: map[string]any{"type": kind}}, "required": []string{input}},
			ResultFields: fields,
		},
		Handler: run,
	}
}

func TestCanonicalDataflowRevocationAndIsolation(t *testing.T) {
	rt, manager, ctx := setupDataflow(t)
	const session = "dataflow"
	source := dataflowTool("read_file", "path", "string", map[string]string{"object": "object"}, func(context.Context, map[string]any) (string, error) {
		return `{"object":{"$ref":"plain","nested":[42,"a\rb"]}}`, nil
	})
	count := 0
	consumer := dataflowTool("inspect_data", "data", "object", map[string]string{"size": "integer"}, func(_ context.Context, args map[string]any) (string, error) {
		m := args["data"].(map[string]any)
		if m["$ref"] != "plain" {
			return "", fmt.Errorf("literal result lost")
		}
		m["$ref"] = "handler mutation"
		count++
		return `{"size":2}`, nil
	})
	final := dataflowTool("summarize_data", "size", "integer", map[string]string{"ok": "boolean"}, func(context.Context, map[string]any) (string, error) {
		return `{"ok":true}`, nil
	})
	for _, tool := range []capabilities.Tool{source, consumer, final} {
		manager.Register(tool)
	}
	prepare := func(name string, args map[string]any, bindings map[string]ResultBinding) *PreparedOperation {
		t.Helper()
		p, err := rt.PrepareOperationWithBindings(ctx, session, ToolCall{Name: name, Arguments: args}, manager, bindings)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	execute := func(p *PreparedOperation) ToolCall {
		t.Helper()
		out, executed, err := rt.ExecutePrepared(ctx, p)
		if err != nil || !executed || out.ResultHandle() == nil {
			t.Fatalf("execution failed: executed=%t err=%v result=%q", executed, err, out.Result)
		}
		return out
	}
	a := execute(prepare("read_file", map[string]any{"path": "data.txt"}, nil))
	aRef := map[string]ResultBinding{"data": {a.ResultHandle(), "object"}}
	b := execute(prepare("inspect_data", nil, aRef))
	fanout := prepare("inspect_data", nil, aRef)
	c := execute(prepare("summarize_data", nil, map[string]ResultBinding{"size": {b.ResultHandle(), "size"}}))
	independent := execute(prepare("summarize_data", map[string]any{"size": float64(42)}, nil))
	if c.Receipt.Metadata["dataflow_dependencies_sha256"] == "" || b.Receipt.Metadata["dataflow_result_sha256"] == "" || b.Arguments != nil {
		t.Fatal("expected provenance in canonical receipt and detached argument view")
	}
	copied, err := rt.MaterializeResult(ctx, session, a.ResultHandle())
	if err != nil || copied["object"].(map[string]any)["$ref"] != "plain" {
		t.Fatal("handler mutated owned result", err)
	}
	copied["object"].(map[string]any)["$ref"] = "caller mutation"
	other, err := rt.MaterializeResult(ctx, session, a.ResultHandle())
	if err != nil || other["object"].(map[string]any)["$ref"] != "plain" {
		t.Fatal("materialization shared mutable storage", err)
	}
	stale := WithRequestID(ctx, "different-generation")
	if _, err := rt.MaterializeResult(stale, session, c.ResultHandle()); err == nil {
		t.Fatal("cross-request materialization")
	}
	manager.SetDisabledTools([]string{"read_file"})
	if _, err := rt.MaterializeResult(ctx, session, c.ResultHandle()); err == nil {
		t.Fatal("transitive revocation failed")
	}
	if _, executed, err := rt.ExecutePrepared(ctx, fanout); err == nil || executed || count != 1 {
		t.Fatalf("prepared fanout ran after revocation: %v, %t, %d", err, executed, count)
	}
	if _, err := rt.MaterializeResult(ctx, session, independent.ResultHandle()); err != nil {
		t.Fatal("independent branch invalidated", err)
	}
}

func TestCanonicalDataflowRejectsInvalidOutput(t *testing.T) {
	for _, raw := range []string{`{"amount":"1"}`, `{"amount":1,"amount":2}`, `{"amount":9007199254740993}`, `{"amount":1,"private":"raw text"}`} {
		t.Run(raw, func(t *testing.T) {
			rt, manager, ctx := setupDataflow(t)
			manager.Register(dataflowTool("read_file", "path", "string", map[string]string{"amount": "integer"}, func(context.Context, map[string]any) (string, error) { return raw, nil }))
			p, err := rt.PrepareOperation(ctx, "s", ToolCall{Name: "read_file", Arguments: map[string]any{"path": "input.txt"}}, manager)
			if err != nil {
				t.Fatal(err)
			}
			out, executed, err := rt.ExecutePrepared(ctx, p)
			if !executed || err == nil || out.ResultHandle() != nil || out.Result != "\nDATAFLOW_RESULT_SCHEMA_MISMATCH" || (out.Receipt != nil && out.Receipt.Success) || strings.Contains(out.Result, raw) {
				t.Fatalf("malformed result exposed: %+v, %v", out, err)
			}
		})
	}
}

func BenchmarkCanonicalResultShipping(b *testing.B) {
	for _, size := range []int{8, 64 << 10, 1 << 20, 4 << 20} {
		wire := `{"n":1} `
		if size >= len(`{"text":""}`) {
			wire = `{"text":"` + strings.Repeat("x", size-len(`{"text":""}`)) + `"}`
		}
		for _, sealed := range []bool{false, true} {
			b.Run(fmt.Sprintf("bytes=%d/sealed=%t", len(wire), sealed), func(b *testing.B) {
				rt, manager, ctx := setupDataflow(b)
				var fields map[string]string
				if sealed {
					fields = map[string]string{"text": "string"}
					if size == 8 {
						fields = map[string]string{"n": "integer"}
					}
				}
				manager.Register(dataflowTool("read_file", "path", "string", fields, func(context.Context, map[string]any) (string, error) { return wire, nil }))
				b.ReportAllocs()
				b.ResetTimer()
				for i := 0; i < b.N; i++ {
					p, err := rt.PrepareOperation(ctx, "bench", ToolCall{Name: "read_file", Arguments: map[string]any{"path": "payload.txt"}}, manager)
					if err != nil {
						b.Fatal(err)
					}
					out, executed, err := rt.ExecutePrepared(ctx, p)
					if err != nil || !executed || (out.ResultHandle() != nil) != sealed {
						b.Fatal(executed, err)
					}
				}
			})
		}
	}
}
