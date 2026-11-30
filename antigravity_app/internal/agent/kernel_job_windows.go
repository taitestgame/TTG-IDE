//go:build windows

// ============================================================================
// TỆP: internal/agent/kernel_job_windows.go
// MỤC ĐÍCH: Gắn tiến trình kernel Go code vào Windows Job Object để tiến trình con bị dọn khi IDE thoát.
// LIÊN KẾT: attachGoCodeKernelJob được gói agent gọi với *exec.Cmd; dùng golang.org/x/sys/windows và goCodeKernelJob.Close.
// ============================================================================

// ============================================================================
// TỆP: internal/agent/kernel_job_windows.go
// MỤC ĐÍCH: Giới hạn bộ nhớ và quản lý tiến trình con bằng Windows Job Object.
// ============================================================================

package agent

import (
	"fmt"
	"io"
	"os/exec"
	"unsafe"

	"golang.org/x/sys/windows"
)

const goCodeKernelMemoryLimit = 1024 * 1024 * 1024

// [attachGoCodeKernelJob] Tác dụng: Xử lý nghiệp vụ attach go code kernel job | Gọi tới: windows.CreateJobObject, windows.SetInformationJobObject, uintptr, unsafe.Pointer, uint32, windows.CloseHandle, windows.OpenProcess, windows.AssignProcessToJobObject.
func attachGoCodeKernelJob(cmd *exec.Cmd) (io.Closer, goCodeKernelJobLimits, error) {
	if isKernelJobAttachmentForcedUnavailableForTest() {
		return nil, goCodeKernelJobLimits{JobObjectIsolated: false}, nil
	}
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, goCodeKernelJobLimits{}, err
	}
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE | windows.JOB_OBJECT_LIMIT_PROCESS_MEMORY | windows.JOB_OBJECT_LIMIT_ACTIVE_PROCESS
	info.BasicLimitInformation.ActiveProcessLimit = 1
	info.ProcessMemoryLimit = goCodeKernelMemoryLimit
	_, err = windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)))
	if err != nil {
		_ = windows.CloseHandle(job)
		return nil, goCodeKernelJobLimits{}, err
	}
	process, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE|windows.PROCESS_QUERY_INFORMATION, false, uint32(cmd.Process.Pid))
	if err != nil {
		_ = windows.CloseHandle(job)
		return nil, goCodeKernelJobLimits{}, err
	}
	err = windows.AssignProcessToJobObject(job, process)
	_ = windows.CloseHandle(process)
	if err != nil {
		_ = windows.CloseHandle(job)
		return nil, goCodeKernelJobLimits{}, fmt.Errorf("assign kernel process to Windows Job Object: %w", err)
	}
	return &goCodeKernelJob{handle: job}, goCodeKernelJobLimits{
		JobObjectIsolated:  true,
		ProcessMemoryLimit: goCodeKernelMemoryLimit,
		ActiveProcessLimit: 1,
	}, nil
}

// [goCodeKernelJob] Cấu trúc dữ liệu (struct) biểu diễn go code kernel job (internal/agent/kernel_job_windows.go).
type goCodeKernelJob struct{ handle windows.Handle }

// [goCodeKernelJob.Close] Tác dụng: Đóng kết nối / giải phóng tài nguyên close | Gọi tới: windows.CloseHandle.
func (job *goCodeKernelJob) Close() error { return windows.CloseHandle(job.handle) }
