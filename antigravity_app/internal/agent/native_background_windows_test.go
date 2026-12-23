package agent

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
	"ttgide/internal/capabilities"
	"ttgide/internal/capabilities/tools/terminal"
	project "ttgide/internal/context"
)

func TestManagedBackgroundReceipt(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("requires Node")
	}
	const session, request = "check-managed-session", "check-request"
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "wait.js"), []byte("setTimeout(()=>{},30000)"), 0600); err != nil {
		t.Fatal(err)
	}
	manager := capabilities.NewManager()
	terminal.RegisterRunCommandTool(manager, root)
	h := NewAgentRuntime(project.NewEngine(root, nil), manager, nil, nil)
	h.SetPermissionMode("full")
	cfg := h.GetConfig()
	cfg.WorkspaceRoot = root
	cfg.SessionDir = t.TempDir()
	h.SetConfig(cfg)
	h.sessions.lifecycle.setWorkingDir(session, root)
	h.discloseToolForSession(session, "run_command")
	defer func() {
		terminal.CancelSessionTasks(session)
		terminal.WaitForSessionTasksWithPrefix(session, 6*time.Second)
	}()
	scope := NewActionScope("managed-check", []EffectKind{EffectRead, EffectSystem}, nil, root)
	scope.SessionID, scope.RequestID = session, request
	scope.AuthorizedSlotsByTool = map[string]int{"run_command": 1}
	ctx := WithActionScope(WithRequestID(t.Context(), request), scope)
	op, err := h.PrepareOperation(ctx, session, ToolCall{ID: "background", Name: "run_command", Arguments: map[string]any{"command": "node wait.js", "wait_ms": float64(1000)}}, manager)
	if err != nil {
		t.Fatal(err)
	}
	c, _, err := h.ExecutePrepared(ctx, op)
	if err != nil || c.Receipt == nil || c.Receipt.Outcome != capabilities.OutcomeObserved || c.Receipt.Verified || c.Receipt.Metadata["unverified_reason"] != "MANAGED_JOB_RUNNING" {
		t.Fatalf("launch: %v %.180s %+v", err, c.Result, c.Receipt)
	}
}
