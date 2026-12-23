package agent

import (
	"errors"
	"testing"
	"ttgide/internal/capabilities"
)

func TestInputProofAndFolder(t *testing.T) {
	args := map[string]any{"task_id": "x", "action": "send_input"}
	p := &capabilities.ProcessEvidence{TaskID: "x", StdinWritten: true}
	if !stdinDelivered(args, p) || stdinDelivered(args, nil) {
		t.Fatal("bad evidence")
	}
	p.TaskID = "y"
	if stdinDelivered(args, p) {
		t.Fatal("wrong job")
	}
	root := t.TempDir()
	_, err := NewEditorBuffers().Open(root, root)
	var c *FileConflict
	if !errors.As(err, &c) || c.Code != "BUFFER_IS_DIRECTORY" {
		t.Fatalf("folder: %v", err)
	}
}
