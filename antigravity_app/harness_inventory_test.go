package main

import (
	"encoding/json"
	"strings"
	"testing"
	"ttgide/internal/agent"
	"ttgide/internal/capabilities"
)

func TestHarnessInventoryMetadataOnly(t *testing.T) {
	a := &App{workspaceRoot: t.TempDir(), capManager: capabilities.NewManager(), configuredModels: []agent.MultiAIConfig{{Model: "fixture-model", APIKey: "do-not-display", BaseURL: "https://do-not-display.invalid"}}}
	a.capManager.Register(capabilities.Tool{Definition: capabilities.ToolDefinition{Name: "example_tool", Category: "testing", Parameters: map[string]any{"key": "do-not-display"}}})
	a.capManager.SetDisabledTools([]string{"example_tool"})
	snapshot := a.GetHarnessInventory()
	b, err := json.Marshal(snapshot)
	if err != nil || strings.Contains(string(b), "do-not-display") {
		t.Fatal("unsafe display projection")
	}
	var count int
	for _, r := range snapshot {
		if r["kind"] == "tools" && r["name"] == "example_tool" && r["state"] == "Đã tắt" {
			count++
		}
		if r["kind"] == "models" && r["name"] == "fixture-model" {
			count++
		}
	}
	if count != 2 {
		t.Fatal("missing disabled tool or configured model", count)
	}
}
