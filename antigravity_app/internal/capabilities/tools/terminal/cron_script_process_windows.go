//go:build windows
// TỆP: internal/capabilities/tools/terminal/cron_script_process_windows.go
// MỤC ĐÍCH: Quản lý tiến trình con của cron script bằng Windows Job Object.

package terminal

import (
	"context"
	"fmt"
	"io"
	"os/exec"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

func buildWindowsCmdExeCommand(ctx context.Context, cmdExePath, rawCmd string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, cmdExePath)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CmdLine: fmt.Sprintf(`"%s" /d /s /c "%s"`, cmdExePath, rawCmd),
	}
	return cmd
}

// [configureCronScriptCommand] Tác dụng: Cấu hình thông số cho lịch hẹn tự động (Cron) script lệnh thực thi | Tệp: internal/capabilities/tools/terminal/cron_script_process_windows.go.
func configureCronScriptCommand(*exec.Cmd) {}

// [attachCronScriptProcess] Tác dụng: Xử lý nghiệp vụ attach lịch hẹn tự động (Cron) script process | Gọi tới: windows.CreateJobObject, windows.SetInformationJobObject, uintptr, unsafe.Pointer, uint32, windows.CloseHandle, windows.OpenProcess, windows.AssignProcessToJobObject.
func attachCronScriptProcess(cmd *exec.Cmd) (io.Closer, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, err
	}
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		_ = windows.CloseHandle(job)
		return nil, err
	}
	process, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE|windows.PROCESS_QUERY_INFORMATION, false, uint32(cmd.Process.Pid))
	if err != nil {
		_ = windows.CloseHandle(job)
		return nil, err
	}
	err = windows.AssignProcessToJobObject(job, process)
	_ = windows.CloseHandle(process)
	if err != nil {
		_ = windows.CloseHandle(job)
		return nil, fmt.Errorf("assign process to Windows Job Object: %w", err)
	}
	return &cronScriptJob{handle: job}, nil
}

// [terminateCronScriptProcessTree] Tác dụng: Xử lý nghiệp vụ terminate lịch hẹn tự động (Cron) script process tree | Gọi tới: Kill.
func terminateCronScriptProcessTree(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}

// [cronScriptJob] Cấu trúc dữ liệu (struct) biểu diễn lịch hẹn tự động (Cron) script job (internal/capabilities/tools/terminal/cron_script_process_windows.go).
type cronScriptJob struct{ handle windows.Handle }

// [cronScriptJob.Close] Tác dụng: Đóng kết nối / giải phóng tài nguyên close | Gọi tới: windows.CloseHandle.
func (job *cronScriptJob) Close() error { return windows.CloseHandle(job.handle) }
