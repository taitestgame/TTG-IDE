package skilltools

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"ttgide/internal/capabilities"
)

func TestForgeLifecycle(t *testing.T) {
	root := t.TempDir()
	t.Setenv("TTG_ALLOW_UNSANDBOXED_FORGED_TOOLS", "")
	open := func() *capabilities.Manager {
		m := capabilities.NewManager()
		RegisterSkillsTools(m, filepath.Join(root, ".ttgide", "skills"))
		m.Register(capabilities.Tool{Definition: capabilities.ToolDefinition{Name: "execute_code"}, Handler: func(_ context.Context, args map[string]any) (string, error) {
			if args["reset"] != true || args["max_tool_calls"] != 0 || !strings.Contains(args["code"].(string), "fresh") {
				t.Fatal("lost input or kernel isolation")
			}
			return "observed", nil
		}})
		return m
	}
	m := open()
	ctx := t.Context()
	args := map[string]any{"action": "create", "runtime": "go", "name": "adaptive_demo", "description": "test", "script": `import "fmt"
func main(){fmt.Println({{TTG_TOOL_ARGS}})}`}
	if out, err := m.Execute(ctx, "tool_forge", args); err != nil || !strings.Contains(out, "Not executed yet") {
		t.Fatal(out, err)
	}
	path := filepath.Join(root, ".ttgide", "custom_tools", "custom_adaptive_demo.json")
	orig, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"broken :=", `import "os"
func main(){os.Exit(0)}`, `println("{{TTG_TOOL_ARGS}}")`} {
		args["script"] = bad
		if _, err = m.Execute(ctx, "tool_forge", args); err == nil {
			t.Fatalf("invalid replacement accepted: %s", bad)
		}
		if saved, e := os.ReadFile(path); e != nil || !bytes.Equal(saved, orig) {
			t.Fatal("damaged prior tool")
		}
	}
	args["script"] = `import "fmt"
fmt.Println("changed",{{TTG_TOOL_ARGS}})`
	if _, err = m.Execute(ctx, "tool_forge", args); err != nil {
		t.Fatal(err)
	}
	m = open()
	if out, err := m.Execute(ctx, "custom_adaptive_demo", map[string]any{"input": "fresh", "_session_id": "other"}); err != nil || out != "observed" {
		t.Fatal(out, err)
	}
	if _, err = m.Execute(ctx, "tool_forge", map[string]any{"action": "delete", "name": "adaptive_demo"}); err != nil {
		t.Fatal(err)
	}
	if m.ToolEnabled("custom_adaptive_demo") || open().ToolEnabled("custom_adaptive_demo") {
		t.Fatal("deleted tool survived restart")
	}
	args["runtime"] = "python"
	args["script"] = "print(1)"
	if out, err := m.Execute(ctx, "tool_forge", args); err != nil || !strings.Contains(out, "Execution unavailable") {
		t.Fatal(out, err)
	}
	if _, err = m.Execute(ctx, "custom_adaptive_demo", nil); err == nil || !strings.Contains(err.Error(), "BOUNDARY_REQUIRED") {
		t.Fatal(err)
	}
}
