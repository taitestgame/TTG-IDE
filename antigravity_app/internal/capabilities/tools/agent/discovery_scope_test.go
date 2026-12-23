package agenttools

import (
	"strings"
	"testing"
	"ttgide/internal/capabilities"
)

func TestDiscoveryScopeIsPerTurn(t *testing.T) {
	m := capabilities.NewManager()
	RegisterToolBridge(m, nil)
	for _, name := range []string{"first", "second"} {
		m.Register(capabilities.Tool{Definition: capabilities.ToolDefinition{Name: name, Description: "transform records"}})
	}
	for _, which := range []string{"first", "second"} {
		t.Run(which, func(t *testing.T) {
			t.Parallel()
			ctx := WithDiscoveryScope(t.Context(), func(n string) bool { return n == which })
			other := "first"
			if which == other {
				other = "second"
			}
			for _, limit := range []float64{1, 10} {
				result, err := m.Execute(ctx, "tool_search", map[string]any{"query": "transform records", "limit": limit})
				if err != nil || !strings.Contains(result, which) || strings.Contains(result, other) {
					t.Fatalf("wrong search scope %v %s", err, result)
				}
			}
		})
	}
}
