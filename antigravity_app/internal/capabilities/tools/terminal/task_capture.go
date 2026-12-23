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
	recordManagedEvidenceWithBoundary(ctx, t, nil)
}

func recordManagedEvidenceWithBoundary(ctx context.Context, t *BackgroundTask, changedFiles map[string]string) {
	recordManagedProcessEvidence(ctx, t, changedFiles, false)
}

// MatchesRunningJob binds a launch receipt to a live job owned by this workspace and session.
func MatchesRunningJob(root, session string, p *capabilities.ProcessEvidence) bool {
	if p == nil || p.TaskID == "" || p.PID <= 0 || p.Done || p.Canceled || p.ExitCode != nil || p.LifecycleState != capabilities.ProcessLifecycleRunning || root == "" || session == "" {
		return false
	}
	globalTaskManager.mu.RLock()
	t := globalTaskManager.tasks[p.TaskID]
	globalTaskManager.mu.RUnlock()
	if t == nil {
		return false
	}
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.SessionID == session && capabilities.CanonicalFileTarget(t.workspace) == capabilities.CanonicalFileTarget(root) &&
		t.IsBackgrounded && !t.Done && !t.Canceled && t.Cmd != nil && t.Cmd.Process != nil && t.Cmd.Process.Pid == p.PID &&
		t.Command == p.Command && capabilities.CanonicalFileTarget(t.workDir) == p.WorkDir && (t.grantLife == nil || t.grantLife.Err() == nil)
}

func recordManagedProcessEvidence(ctx context.Context, t *BackgroundTask, changedFiles map[string]string, inputQueued bool) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	canonWorkDir := ""
	if t.workDir != "" {
		canonWorkDir = capabilities.CanonicalFileTarget(t.workDir)
	}
	p := &capabilities.ProcessEvidence{
		TaskID:         t.ID,
		Done:           t.Done,
		Canceled:       t.Canceled,
		WorkDir:        canonWorkDir,
		Command:        t.Command,
		PTYInputQueued: inputQueued,
	}
	if t.Cmd != nil && t.Cmd.Process != nil {
		p.PID = t.Cmd.Process.Pid
	} else if t.pty != nil {
		p.PID = t.pty.pid
	}
	if t.Done && t.ExitCode >= 0 {
		exit := t.ExitCode
		p.ExitCode = &exit
		p.LifecycleState = capabilities.ProcessLifecycleExited
	} else if !t.Done && !t.Canceled && p.PID > 0 {
		p.LifecycleState = capabilities.ProcessLifecycleRunning
	}
	ev := capabilities.ToolEvidence{
		WorkspaceRoot: t.workDir,
		Process:       p,
		Boundary:      t.boundary,
	}
	if len(changedFiles) > 0 {
		ev.Files = changedFiles
	}
	capabilities.RecordToolEvidence(ctx, ev)
}
