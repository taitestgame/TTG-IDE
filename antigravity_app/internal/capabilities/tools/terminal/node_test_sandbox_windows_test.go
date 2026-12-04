//go:build windows

package terminal

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"ttgide/internal/capabilities"
)

func TestNodeTestUsesReadOnlyOfflineAppContainer(t *testing.T) {
	if _, err := exec.LookPath("node.exe"); err != nil {
		t.Skip("Node.js is required for the Windows sandbox test")
	}
	workspace := t.TempDir()
	private := filepath.Join(t.TempDir(), "host-only.txt")
	if err := os.WriteFile(private, []byte("host-only"), 0600); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	privateJSON, err := json.Marshal(private)
	if err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf(`
import assert from 'node:assert/strict';
import fs from 'node:fs';
import net from 'node:net';
import test from 'node:test';

test('verified terminal containment', async () => {
  assert.equal(fs.readFileSync('input.txt', 'utf8'), 'fixture');
  assert.throws(() => fs.writeFileSync('input.txt', 'changed'), { code: /EPERM|EACCES/ });
  assert.throws(() => fs.readFileSync(%s), { code: /EPERM|EACCES/ });
  assert.equal(process.env.NODE_OPTIONS, undefined);
  await assert.rejects(() => new Promise((resolve, reject) => {
    const socket = net.connect(%d, '127.0.0.1');
    socket.on('connect', () => { socket.destroy(); resolve(); });
    socket.on('error', reject);
    socket.setTimeout(1500, () => { socket.destroy(); reject(new Error('connection timed out')); });
  }));
});
`, privateJSON, listener.Addr().(*net.TCPAddr).Port)
	for file, content := range map[string]string{"isolation.test.mjs": body, "input.txt": "fixture"} {
		if err := os.WriteFile(filepath.Join(workspace, file), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("NODE_OPTIONS", "--parent-env-must-not-be-inherited")
	m := capabilities.NewManager()
	RegisterRunCommandTool(m, workspace)
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	ctx, evidence := capabilities.WithToolEvidenceSink(capabilities.WithStrictExecutionBoundary(ctx, true))
	result, err := m.Execute(ctx, "run_command", map[string]any{"command": "node --test"})
	if err != nil || !strings.Contains(result, "verified terminal containment") {
		globalTaskManager.mu.RLock()
		for _, task := range globalTaskManager.tasks {
			if task.Command == "node --test" && task.Cmd.Dir == workspace {
				t.Logf("managed Node output: %s", task.Buffer.String())
			}
		}
		globalTaskManager.mu.RUnlock()
		t.Fatalf("Node sandbox did not complete the fixture: %v\n%s", err, result)
	}
	receipt := evidence.Snapshot()
	if receipt.Boundary == nil || receipt.Boundary.Kind != capabilities.NodeTestBoundary || !receipt.Boundary.ExternalEffectsBlocked ||
		receipt.Process == nil || receipt.Process.ExitCode == nil || *receipt.Process.ExitCode != 0 {
		t.Fatalf("missing sandbox or process evidence: %+v", receipt)
	}
	current, err := os.ReadFile(filepath.Join(workspace, "input.txt"))
	if err != nil || string(current) != "fixture" {
		t.Fatalf("workspace input changed: %q, %v", current, err)
	}
}
