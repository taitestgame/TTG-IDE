package terminal

import (
	"os"
	"strings"
	"testing"
	"ttgide/internal/capabilities"
)

func TestStdinWriteEvidence(t *testing.T) {
	_, m, ctx := exerciseTerminal(t)
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	const id = "test-input-receipt"
	globalTaskManager.mu.Lock()
	globalTaskManager.tasks[id] = &BackgroundTask{ID: id, SessionID: "owner", Stdin: w}
	globalTaskManager.mu.Unlock()
	defer func() {
		globalTaskManager.mu.Lock()
		delete(globalTaskManager.tasks, id)
		globalTaskManager.mu.Unlock()
	}()
	ctx, sink := capabilities.WithToolEvidenceSink(ctx)
	args := map[string]any{"_session_id": "other", "task_id": id, "action": "send_input", "input": "sample-line"}
	if _, err = m.Execute(ctx, "manage_task", args); err == nil || sink.Snapshot().Process != nil {
		t.Fatal("wrong owner")
	}
	args["_session_id"] = "owner"
	out, err := m.Execute(ctx, "manage_task", args)
	p := sink.Snapshot().Process
	if err != nil || p == nil || !p.StdinWritten || p.TaskID != id || strings.Contains(out, "sample-line") {
		t.Fatalf("%v %v %s", err, p, out)
	}
	w.Close()
	buf := make([]byte, 50)
	n, _ := r.Read(buf)
	if string(buf[:n]) != "sample-line\n" {
		t.Fatal("wrong bytes")
	}
}
