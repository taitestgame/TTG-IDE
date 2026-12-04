//go:build !windows

// ============================================================================
// TỆP: internal/capabilities/sysproc_other.go
// MỤC ĐÍCH: Stub HideWindow và ProcessJobHandle cho nền tảng không phải Windows.
// ============================================================================

package capabilities

import (
	"fmt"
	"os"
	"os/exec"
	"syscall"
)

// HideWindow khong can thuc hien gi tren Unix/Linux/macOS
// [HideWindow] Tác dụng: Xử lý nghiệp vụ hide cửa sổ giao diện | Tệp: internal/capabilities/sysproc_other.go.
func HideWindow(cmd *exec.Cmd) {}

type ProcessJobHandle struct {
	pid int
}

func ProbeOwnedProcessExit(*os.Process) (bool, int, error) {
	return false, -1, nil
}

func (j *ProcessJobHandle) ActiveProcessCount() (uint32, error) {
	return 0, fmt.Errorf("process jobs are unavailable")
}

func (j *ProcessJobHandle) Terminate() error {
	if j == nil || j.pid <= 0 {
		return nil
	}
	return syscall.Kill(j.pid, syscall.SIGKILL)
}

func AttachProcessJob(pid int) (*ProcessJobHandle, error) {
	if pid <= 0 {
		return nil, fmt.Errorf("invalid pid %d", pid)
	}
	return &ProcessJobHandle{pid: pid}, nil
}

func (j *ProcessJobHandle) TerminateAndClose() error {
	if j == nil || j.pid <= 0 {
		return nil
	}
	_ = syscall.Kill(j.pid, syscall.SIGKILL)
	j.pid = 0
	return nil
}

func (j *ProcessJobHandle) Close() error {
	if j != nil {
		j.pid = 0
	}
	return nil
}

func IsProcessRunning(pid int) bool {
	if pid <= 0 {
		return false
	}
	return syscall.Kill(pid, 0) == nil
}
