package terminal

import (
	"testing"
	"time"
	"ttgide/internal/capabilities"
)

func TestManagedIdentity(t *testing.T) {
	root, m, ctx := exerciseTerminal(t)
	const session = "identity-check"
	defer func() { CancelSessionTasks(session); WaitForSessionTasksWithPrefix(session, 6*time.Second) }()
	ctx, sink := capabilities.WithToolEvidenceSink(ctx)
	_, err := m.Execute(ctx, "run_command", map[string]any{"command": "Start-Sleep -Seconds 30", "wait_ms": float64(1000), "_session_id": session})
	if err != nil {
		t.Fatal(err)
	}
	p := sink.Snapshot().Process
	if !MatchesRunningJob(root, session, p) || MatchesRunningJob(root, "other", p) || MatchesRunningJob(t.TempDir(), session, p) {
		t.Fatalf("incorrect ownership: %+v", p)
	}
	wrong := *p
	wrong.PID++
	if MatchesRunningJob(root, session, &wrong) {
		t.Fatal("wrong PID")
	}
	CancelSessionTasks(session)
	WaitForSessionTasksWithPrefix(session, 6*time.Second)
	if MatchesRunningJob(root, session, p) {
		t.Fatal("stale task")
	}
}
