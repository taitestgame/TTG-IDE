//go:build !windows

// ============================================================================
// TỆP: internal/agent/kernel_job_other.go
// MỤC ĐÍCH: Stub cho nền tảng không phải Windows: attachGoCodeKernelJob không làm gì và trả về nil.
// LIÊN KẾT: Được gói agent gọi khi chạy tiến trình kernel Go code; bản Windows nằm ở kernel_job_windows.go.
// ============================================================================

// ============================================================================
// TỆP: internal/agent/kernel_job_other.go
// MỤC ĐÍCH: Bản thay thế (stub) quản lý tiến trình con trên hệ điều hành khác.
// ============================================================================

package agent

import (
	"io"
	"os/exec"
)

// [attachGoCodeKernelJob] Tác dụng: Xử lý nghiệp vụ attach go code kernel job | Tệp: internal/agent/kernel_job_other.go.
func attachGoCodeKernelJob(*exec.Cmd) (io.Closer, goCodeKernelJobLimits, error) {
	return nil, goCodeKernelJobLimits{JobObjectIsolated: false}, nil
}
