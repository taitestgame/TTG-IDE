//go:build windows

// ============================================================================
// TỆP: internal/capabilities/sysproc_windows.go
// MỤC ĐÍCH: HideWindow, Windows Job Object (kill-on-close/terminate tree), và
// kiểm tra trạng thái tiến trình thực tế trên Windows.
// ============================================================================

package capabilities

import (
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// HideWindow an toan bo cua so command prompt / console tren Windows
// [HideWindow] Tác dụng: Xử lý nghiệp vụ hide cửa sổ giao diện | Tệp: internal/capabilities/sysproc_windows.go.
func HideWindow(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.HideWindow = true
	cmd.SysProcAttr.CreationFlags |= 0x08000000 // CREATE_NO_WINDOW
}

// ProcessJobHandle wraps an OS-enforced Windows Job Object for clean process-tree containment.
type ProcessJobHandle struct {
	handle windows.Handle
}

// AttachProcessJob attaches pid to a newly created Windows Job Object configured with
// JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE so the entire descendant tree terminates cleanly on cancel.
func AttachProcessJob(pid int) (*ProcessJobHandle, error) {
	if pid <= 0 {
		return nil, fmt.Errorf("invalid pid %d", pid)
	}
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, fmt.Errorf("CreateJobObject: %w", err)
	}
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(
		job,
		windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)),
		uint32(unsafe.Sizeof(info)),
	); err != nil {
		_ = windows.CloseHandle(job)
		return nil, fmt.Errorf("SetInformationJobObject: %w", err)
	}
	proc, err := windows.OpenProcess(
		windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE|windows.PROCESS_QUERY_LIMITED_INFORMATION,
		false,
		uint32(pid),
	)
	if err != nil {
		_ = windows.CloseHandle(job)
		return nil, fmt.Errorf("OpenProcess(%d): %w", pid, err)
	}
	assignErr := windows.AssignProcessToJobObject(job, proc)
	_ = windows.CloseHandle(proc)
	if assignErr != nil {
		_ = windows.CloseHandle(job)
		return nil, fmt.Errorf("AssignProcessToJobObject(%d): %w", pid, assignErr)
	}
	return &ProcessJobHandle{handle: job}, nil
}

// ProbeOwnedProcessExit checks the original process handle without waiting
// for Cmd.Wait to finish collecting process accounting.
func ProbeOwnedProcessExit(process *os.Process) (bool, int, error) {
	var code uint32
	var signaled bool
	var probeErr error
	err := process.WithHandle(func(value uintptr) {
		handle := windows.Handle(value)
		waitResult, err := windows.WaitForSingleObject(handle, 0)
		if err != nil {
			probeErr = err
			return
		}
		signaled = waitResult == windows.WAIT_OBJECT_0
		if signaled {
			probeErr = windows.GetExitCodeProcess(handle, &code)
		}
	})
	if err != nil {
		return false, -1, err
	}
	if !signaled || probeErr != nil {
		return false, -1, probeErr
	}
	return true, int(code), nil
}

// ActiveProcessCount reports how many processes are still assigned to this job.
func (j *ProcessJobHandle) ActiveProcessCount() (uint32, error) {
	if j == nil || j.handle == 0 {
		return 0, fmt.Errorf("process job unavailable")
	}
	var accounting struct {
		TotalUserTime, TotalKernelTime                int64
		ThisPeriodTotalUserTime, ThisPeriodKernelTime int64
		TotalPageFaultCount, TotalProcesses           uint32
		ActiveProcesses, TotalTerminatedProcesses     uint32
	}
	err := windows.QueryInformationJobObject(j.handle, windows.JobObjectBasicAccountingInformation,
		uintptr(unsafe.Pointer(&accounting)), uint32(unsafe.Sizeof(accounting)), nil)
	return accounting.ActiveProcesses, err
}

// Terminate stops every process in the job while keeping the ownership handle open.
func (j *ProcessJobHandle) Terminate() error {
	if j == nil || j.handle == 0 {
		return nil
	}
	return windows.TerminateJobObject(j.handle, 1)
}

// TerminateAndClose forcefully terminates every process in the job tree and closes the job handle.
func (j *ProcessJobHandle) TerminateAndClose() error {
	if j == nil || j.handle == 0 {
		return nil
	}
	h := j.handle
	j.handle = 0
	termErr := windows.TerminateJobObject(h, 1)
	closeErr := windows.CloseHandle(h)
	if termErr != nil {
		return termErr
	}
	return closeErr
}

// Close closes the job handle (which also kills remaining descendants due to KILL_ON_JOB_CLOSE).
func (j *ProcessJobHandle) Close() error {
	if j == nil || j.handle == 0 {
		return nil
	}
	h := j.handle
	j.handle = 0
	return windows.CloseHandle(h)
}

// IsProcessRunning queries the OS kernel for whether pid is currently still active (STILL_ACTIVE=259).
func IsProcessRunning(pid int) bool {
	if pid <= 0 {
		return false
	}
	proc, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return false
	}
	defer windows.CloseHandle(proc)
	var code uint32
	if err := windows.GetExitCodeProcess(proc, &code); err != nil {
		return false
	}
	const stillActive = 259
	return code == stillActive
}
