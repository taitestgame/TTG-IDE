//go:build !windows
// TỆP: internal/capabilities/tools/terminal/cron_script_process_other.go
// MỤC ĐÍCH: Quản lý nhóm tiến trình con của cron script trên các hệ điều hành POSIX.

package terminal

import (
	"context"
	"io"
	"os/exec"
	"syscall"
)

func buildWindowsCmdExeCommand(ctx context.Context, cmdExePath, rawCmd string) *exec.Cmd {
	return exec.CommandContext(ctx, cmdExePath, "/C", rawCmd)
}

// [emptyProcessCloser] Cấu trúc dữ liệu (struct) biểu diễn empty process closer (internal/capabilities/tools/terminal/cron_script_process_other.go).
type emptyProcessCloser struct{}

// [emptyProcessCloser.Close] Tác dụng: Đóng kết nối / giải phóng tài nguyên close | Tệp: internal/capabilities/tools/terminal/cron_script_process_other.go.
func (emptyProcessCloser) Close() error { return nil }

// [configureCronScriptCommand] Tác dụng: Cấu hình thông số cho lịch hẹn tự động (Cron) script lệnh thực thi | Tệp: internal/capabilities/tools/terminal/cron_script_process_other.go.
func configureCronScriptCommand(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// [attachCronScriptProcess] Tác dụng: Xử lý nghiệp vụ attach lịch hẹn tự động (Cron) script process | Tệp: internal/capabilities/tools/terminal/cron_script_process_other.go.
func attachCronScriptProcess(*exec.Cmd) (io.Closer, error) { return emptyProcessCloser{}, nil }

// [terminateCronScriptProcessTree] Tác dụng: Xử lý nghiệp vụ terminate lịch hẹn tự động (Cron) script process tree | Gọi tới: syscall.Kill.
func terminateCronScriptProcessTree(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}
