package terminal

import (
	"context"
	"sync"
	"ttgide/internal/capabilities"
)

// TaskCapture exposes the existing managed process receipt to native callers.
// It starts no process and adds no task registry or completion authority.
type TaskCapture struct {
	mu      sync.Mutex
	task    *BackgroundTask
	started chan struct{}
}
type taskCaptureKey struct{}

func CaptureManagedTask(ctx context.Context) (context.Context, *TaskCapture) {
	c := &TaskCapture{started: make(chan struct{})}
	return context.WithValue(ctx, taskCaptureKey{}, c), c
}
func captureManagedTask(ctx context.Context, task *BackgroundTask) {
	if c, ok := ctx.Value(taskCaptureKey{}).(*TaskCapture); ok {
		c.mu.Lock()
		if c.task == nil {
			c.task = task
			close(c.started)
		}
		c.mu.Unlock()
	}
}
func (c *TaskCapture) Task() *BackgroundTask    { c.mu.Lock(); defer c.mu.Unlock(); return c.task }
func (c *TaskCapture) Started() <-chan struct{} { return c.started }

func recordManagedEvidence(ctx context.Context, t *BackgroundTask) {
	recordManagedEvidenceWithSideEffects(ctx, t, "", nil)
}

func recordManagedEvidenceWithSideEffects(ctx context.Context, t *BackgroundTask, workDir string, changedFiles map[string]string) {
	recordManagedEvidenceWithBoundary(ctx, t, workDir, changedFiles, nil)
}

func recordManagedEvidenceWithBoundary(ctx context.Context, t *BackgroundTask, workDir string, changedFiles map[string]string, boundary *capabilities.ExecutionBoundaryEvidence) {
	id, _, exit, done, _, _ := t.GetSummary(0)
	canonWorkDir := ""
	if workDir != "" {
		canonWorkDir = capabilities.CanonicalFileTarget(workDir)
	}
	p := &capabilities.ProcessEvidence{
		TaskID:   id,
		Done:     done,
		Canceled: t.WasCanceled(),
		WorkDir:  canonWorkDir,
		Command:  t.Command,
	}
	if done {
		p.ExitCode = &exit
	}
	ev := capabilities.ToolEvidence{
		WorkspaceRoot: workDir,
		Process:       p,
		Boundary:      boundary,
	}
	if len(changedFiles) > 0 {
		ev.Files = changedFiles
	}
	capabilities.RecordToolEvidence(ctx, ev)
}
