package capabilities

import (
	"context"
	"errors"
	"testing"
)

func TestBoundDispatchRejectsConcurrentHandlerReplacement(t *testing.T) {
	m := NewManager()
	parameters := map[string]any{"required": []string{"path"}}
	runs := 0
	tool := Tool{Definition: ToolDefinition{Name: "read_file", Parameters: parameters, ResultFields: map[string]string{"text": "string"}}, Handler: func(context.Context, map[string]any) (string, error) {
		runs++
		return "", nil
	}}
	m.Register(tool)
	parameters["required"].([]string)[0] = "changed"
	b, def, ok := m.BindTool("read_file")
	if !ok || def.Parameters["required"].([]string)[0] != "path" || !m.RegistryBindingCurrent(b) {
		t.Fatal("registration did not own its schema")
	}
	def.ResultFields["text"] = "number"
	before, _ := m.GetDefinition("read_file")
	if before.ResultFields["text"] != "string" {
		t.Fatal("registry snapshot was mutable")
	}
	replaced := make(chan struct{})
	go func() {
		tool.Definition = before
		tool.Handler = func(context.Context, map[string]any) (string, error) { runs++; return "replacement", nil }
		m.Register(tool)
		close(replaced)
	}()
	<-replaced
	_, admitted, err := m.ExecuteBound(context.Background(), "read_file", nil, b)
	if !errors.Is(err, ErrStaleRegistryBinding) || admitted || runs != 0 {
		t.Fatalf("stale operation dispatched: %t, %d, %v", admitted, runs, err)
	}
}
