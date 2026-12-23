package agenttools

import (
	"encoding/json"
	"strings"
	"testing"
	"ttgide/internal/capabilities"
)

func TestCatalogUsesInstalledSchemas(t *testing.T) {
	m := capabilities.NewManager()
	register := func(name, desc string, params map[string]any) {
		m.Register(capabilities.Tool{Definition: capabilities.ToolDefinition{Name: name, Description: desc, Parameters: params}})
	}
	register("git", "version control", nil)
	register("mcp__arbitrary", "external integration", nil)
	check := func(query, want string) {
		t.Helper()
		raw := searchTools(m, query, 1)
		var result struct{ Tools []toolSearchMatch }
		if err := json.Unmarshal([]byte(raw), &result); err != nil || result.Tools == nil || (query != "secretMarker" && strings.Contains(raw, "secretMarker")) {
			t.Fatal(raw)
		}
		got := ""
		if len(result.Tools) > 0 {
			got = result.Tools[0].Name
		}
		if got != want {
			t.Errorf("%s: want %q got %s", query, want, raw)
		}
	}
	check("digital", "")
	check("ticket", "")
	check("denoise", "")
	var schema map[string]any
	if err := json.Unmarshal([]byte(`{"properties":{"steps":{"items":{"oneOf":[{"properties":{"action":{"enum":["denoise","screenshot"],"default":"secretMarker"}}}]}}}}`), &schema); err != nil {
		t.Fatal(err)
	}
	register("add_on_42", "digital processing", schema)
	check("digital", "add_on_42")
	check("denoise", "add_on_42")
	check("chụp màn hình", "add_on_42")
	check("secretMarker", "")
	check("use ADD_ON_42.", "add_on_42")
	m.SetDisabledTools([]string{"add_on_42"})
	check("denoise", "")
}
