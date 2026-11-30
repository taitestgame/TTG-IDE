//go:build windows

// ============================================================================
// TỆP: internal/assistant/hotkey/hotkey_windows.go
// MỤC ĐÍCH: Đăng ký phím tắt toàn cục trên Windows và kiểm tra tiến trình còn sống theo PID.
// LIÊN KẾT: Register được quickbar/window_windows.go gọi; dùng Win32 API qua x/sys/windows.
// ============================================================================

// ============================================================================
// TỆP: internal/assistant/hotkey/hotkey_windows.go
// MỤC ĐÍCH: Đăng ký phím tắt toàn hệ thống (Ctrl+Space) mở thanh lệnh nhanh
//           Dynamic Island và kiểm tra tiến trình hoạt động trên Windows.
// ============================================================================

package hotkey

import (
	"fmt"
	"runtime"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var User32 = windows.NewLazySystemDLL("user32.dll")

// [Register] Tác dụng: Đăng ký năng lực / công cụ register | Gọi tới: runtime.LockOSThread, runtime.UnlockOSThread, windows.GetCurrentThreadId, Call, User32.NewProc, uintptr, int32, callback.
func Register(callback func()) (func(), error) {
	type msg struct {
		Hwnd    uintptr
		Message uint32
		WParam  uintptr
		LParam  uintptr
		Time    uint32
		X, Y    int32
		Private uint32
	}
	started := make(chan error, 1)
	var thread uint32
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		thread = windows.GetCurrentThreadId()
		var m msg
		User32.NewProc("PeekMessageW").Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0, 0)
		ok, _, err := User32.NewProc("RegisterHotKey").Call(0, 0x5454, 0x4000|0x0002, 0x20)
		if ok == 0 {
			started <- fmt.Errorf("không đăng ký được Ctrl+Space: %v", err)
			return
		}
		started <- nil
		defer User32.NewProc("UnregisterHotKey").Call(0, 0x5454)
		for {
			result, _, _ := User32.NewProc("GetMessageW").Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
			if int32(result) <= 0 {
				return
			}
			if m.Message == 0x0312 && m.WParam == 0x5454 {
				go callback()
			}
		}
	}()
	if err := <-started; err != nil {
		return func() {}, err
	}
	return func() { User32.NewProc("PostThreadMessageW").Call(uintptr(thread), 0x0012, 0, 0) }, nil
}

const (
	stillActive                    = 259
	processQueryLimitedInformation = 0x1000
)

// [IsProcessAlive] Tác dụng: Kiểm tra điều kiện process alive | Gọi tới: syscall.OpenProcess, uint32, syscall.CloseHandle, syscall.GetExitCodeProcess.
func IsProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	handle, err := syscall.OpenProcess(processQueryLimitedInformation, false, uint32(pid))
	if err != nil {
		handle, err = syscall.OpenProcess(syscall.PROCESS_QUERY_INFORMATION, false, uint32(pid))
		if err != nil {
			return false
		}
	}
	defer syscall.CloseHandle(handle)
	var exitCode uint32
	if err := syscall.GetExitCodeProcess(handle, &exitCode); err != nil {
		return false
	}
	return exitCode == stillActive
}

