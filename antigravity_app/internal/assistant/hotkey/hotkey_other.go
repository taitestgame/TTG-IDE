//go:build !windows

// ============================================================================
// TỆP: internal/assistant/hotkey/hotkey_other.go
// MỤC ĐÍCH: Stub phím tắt toàn cục cho nền tảng không phải Windows (Register, IsProcessAlive).
// LIÊN KẾT: Được quickbar và assistant gọi; bản Windows ở hotkey_windows.go.
// ============================================================================

// ============================================================================
// TỆP: internal/assistant/hotkey/hotkey_other.go
// MỤC ĐÍCH: Bản thay thế (stub) cho phím tắt toàn hệ thống và kiểm tra tiến
//           trình trên các hệ điều hành không phải Windows.
// ============================================================================

package hotkey

import (
	"fmt"
	"os"
	"syscall"
)

// [Register] Tác dụng: Đăng ký năng lực / công cụ register | Tệp: internal/assistant/hotkey/hotkey_other.go.
func Register(func()) (func(), error) {
	return func() {}, fmt.Errorf("phím tắt toàn hệ thống hiện hỗ trợ Windows")
}

// [IsProcessAlive] Tác dụng: Kiểm tra điều kiện process alive | Gọi tới: os.FindProcess, proc.Signal, syscall.Signal.
func IsProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	return proc.Signal(syscall.Signal(0)) == nil
}

