package terminal

import (
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
	"ttgide/internal/capabilities"
)

func TestManagedServiceAcrossTurns(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows job objects")
	}
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("Node required for service fixture")
	}
	for _, stop := range []string{"kill", "revoke", "shutdown"} {
		t.Run(stop, func(t *testing.T) {
			root := t.TempDir()
			const js = `const http=require("http");const s=http.createServer((req,res)=>res.end("running"));s.listen(0,"127.0.0.1",()=>require("fs").writeFileSync("port",String(s.address().port)))`
			if err := os.WriteFile(filepath.Join(root, "service.js"), []byte(js), 0600); err != nil {
				t.Fatal(err)
			}
			m := capabilities.NewManager()
			RegisterRunCommandTool(m, root)
			RegisterManageTaskTool(m)
			life, revoke := context.WithCancel(t.Context())
			defer revoke()
			ctx := capabilities.WithDeveloperCommandAdmission(capabilities.WithDeveloperExecution(t.Context(), capabilities.DeveloperExecutionGrant{Workspace: root, Life: life}))
			turn, end := context.WithCancel(ctx)
			session := "managed-" + stop
			defer CancelSessionTasks(session)
			out, err := m.Execute(turn, "run_command", map[string]any{"command": "node service.js", "wait_ms": float64(150), "_session_id": session})
			end()
			if err != nil {
				t.Fatalf("start %s %v", out, err)
			}
			ids := ActiveSessionJobIDs(root, session)
			if len(ids) != 1 || !strings.Contains(out, ids[0]) || len(ActiveSessionJobIDs(root, session+"x")) != 0 || len(ActiveSessionJobIDs(root+"x", session)) != 0 {
				t.Fatalf("job ownership %v %s", ids, out)
			}
			id := ids[0]
			var port []byte
			for until := time.Now().Add(15 * time.Second); time.Now().Before(until); {
				port, _ = os.ReadFile(filepath.Join(root, "port"))
				if len(port) > 0 {
					break
				}
				time.Sleep(100 * time.Millisecond)
			}
			manage := func(action, owner string) (string, error) {
				return m.Execute(ctx, "manage_task", map[string]any{"action": action, "task_id": id, "_session_id": owner})
			}
			if len(port) == 0 {
				out, _ := manage("logs", session)
				t.Fatalf("server unavailable %s", out)
			}
			if _, err := manage("kill", session+"x"); err == nil {
				t.Fatal("cross-session kill allowed")
			}
			if _, err := manage("status", session); err != nil {
				t.Fatal(err)
			}
			addr := "127.0.0.1:" + string(port)
			client := http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
			res, err := client.Get("http://" + addr + "/health")
			if err != nil {
				t.Fatal(err)
			}
			data, err := io.ReadAll(res.Body)
			res.Body.Close()
			if err != nil || res.StatusCode != 200 || string(data) != "running" {
				t.Fatal("readiness failed")
			}
			switch stop {
			case "kill":
				if _, err := manage("kill", session); err != nil {
					t.Fatal(err)
				}
			case "revoke":
				revoke()
			case "shutdown":
				CancelAllTasks()
			}
			WaitForSessionTasksWithPrefix(session, 6*time.Second)
			if IsTaskRunning(id) || len(ActiveSessionJobIDs(root, session)) > 0 {
				t.Fatal("job still running")
			}
			ln, err := net.Listen("tcp", addr)
			if err != nil {
				t.Fatal(err)
			}
			ln.Close()
		})
	}
}
