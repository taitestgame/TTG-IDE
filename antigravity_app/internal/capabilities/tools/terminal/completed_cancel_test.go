package terminal

import "testing"

func TestCancelRetainedCompletedTaskDoesNotSignalOldProcess(t *testing.T) {
	canceled := 0
	completed := &BackgroundTask{Done: true, cancel: func() { canceled++ }}
	cancelTask(completed)
	if canceled != 0 {
		t.Fatal("completed task cancellation callback invoked")
	}
	active := &BackgroundTask{cancel: func() { canceled++ }}
	cancelTask(active)
	if canceled != 1 {
		t.Fatal("active task no longer canceled")
	}
	cancelTask(nil)
}
