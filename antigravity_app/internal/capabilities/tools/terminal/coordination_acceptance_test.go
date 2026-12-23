package terminal

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
	"ttgide/internal/capabilities"
)

func exerciseTerminal(t *testing.T) (string, *capabilities.Manager, context.Context) {
	t.Helper()
	if runtime.GOOS != "windows" {
		t.Skip("Windows terminal jobs")
	}
	root := t.TempDir()
	m := capabilities.NewManager()
	RegisterRunCommandTool(m, root)
	RegisterManageTaskTool(m)
	life, revoke := context.WithCancel(t.Context())
	t.Cleanup(revoke)
	return root, m, capabilities.WithDeveloperCommandAdmission(capabilities.WithDeveloperExecution(t.Context(), capabilities.DeveloperExecutionGrant{Workspace: root, Life: life}))
}
func TestCrossFileRealNavigation(t *testing.T) {
	dir := os.Getenv("TTG_LANGUAGE_SERVER_DIR")
	if dir == "" {
		t.Skip("Set TTG_LANGUAGE_SERVER_DIR to the installed language servers")
	}
	for _, lang := range []string{"go", "py", "ts", "js", "tsx", "jsx"} {
		t.Run(lang, func(t *testing.T) {
			root, m, ctx := exerciseTerminal(t)
			write := func(name, text string) {
				if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0600); err != nil {
					t.Fatal(err)
				}
			}
			source := "import { Shared } from './active';\nShared();\n"
			def := "export function Shared(){return 42}\n"
			line, col := 2, 2
			switch lang {
			case "go":
				write("go.mod", "module acceptance.test/probe\n\ngo 1.23\n")
				source = "package main\nfunc main(){Shared()}\n"
				def = "package main\nfunc Shared() int {return 42}\n"
				col = 14
			case "py":
				source = "from active import Shared\nShared()\n"
				def = "def Shared():\n    return 42\n"
			default:
				write("tsconfig.json", `{"compilerOptions":{"jsx":"preserve","allowJs":true,"checkJs":true,"noEmit":true}}`)
			}
			write("main."+lang, source)
			write("active."+lang, def)
			if lang == "go" {
				write("decoy.go", "package main\ntype Decoy struct{}\nfunc(Decoy) Shared() int{return -1}\n")
			} else {
				write("decoy."+lang, def)
			}
			args := map[string]any{"action": "inspect", "path": "main." + lang, "line": float64(line), "column": float64(col)}
			out, err := m.Execute(ctx, "run_command", map[string]any{"_session_id": "nav-" + lang, "code_navigation": args, "wait_ms": float64(45000)})
			if err != nil || !strings.Contains(out, "semantic") || !strings.Contains(out, "active."+lang) || strings.Contains(out, "decoy."+lang) || !strings.Contains(out, "main."+lang) {
				t.Fatalf("%v %.600s", err, out)
			}
		})
	}
}
func TestConcurrentManagedPTY(t *testing.T) {
	root, m, ctx := exerciseTerminal(t)
	ids := map[string]string{}
	for _, s := range []string{"alpha", "beta"} {
		defer func() { CancelSessionTasks(s); WaitForSessionTasksWithPrefix(s, 6*time.Second) }()
		out, err := m.Execute(ctx, "run_command", map[string]any{"_session_id": s, "command": "powershell", "interactive_pty": true})
		a := ActiveSessionJobIDs(root, s)
		if err != nil || len(a) != 1 {
			t.Fatalf("start %s %s %v", s, out, err)
		}
		ids[s] = a[0]
	}
	send := func(owner, session, cmd string) error {
		_, err := m.Execute(ctx, "manage_task", map[string]any{"_session_id": owner, "task_id": ids[session], "action": "pty_input", "input": cmd})
		return err
	}
	if send("alpha", "alpha", "Write-Output x\rWrite-Output y") == nil {
		t.Fatal("multiple PTY commands accepted")
	}
	if send("alpha", "beta", "Write-Output wrong") == nil {
		t.Fatal("cross session PTY accepted")
	}
	for i, s := range []string{"alpha", "beta"} {
		if err := send(s, s, fmt.Sprintf("Write-Output ('RESULT-' + (71 + %d))", i)); err != nil {
			t.Fatal(err)
		}
	}
	for i, s := range []string{"alpha", "beta"} {
		var output string
		for end := time.Now().Add(15 * time.Second); time.Now().Before(end); {
			logs, err := m.Execute(ctx, "manage_task", map[string]any{"_session_id": s, "task_id": ids[s], "action": "logs"})
			if err != nil {
				t.Fatal(err)
			}
			output = logs
			if strings.Contains(output, fmt.Sprintf("RESULT-%d", 71+i)) {
				break
			}
			time.Sleep(150 * time.Millisecond)
		}
		if !strings.Contains(output, fmt.Sprintf("RESULT-%d", 71+i)) || strings.Contains(output, fmt.Sprintf("RESULT-%d", 72-i)) || strings.Contains(output, "wrong") {
			t.Fatalf("session %s invalid output %.240s", s, output)
		}
	}
}
