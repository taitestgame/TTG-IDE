package desktop

import (
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	desktopUser32          = windows.NewLazySystemDLL("user32.dll")
	enumDesktopWindows     = desktopUser32.NewProc("EnumWindows")
	isDesktopWindowVisible = desktopUser32.NewProc("IsWindowVisible")
	desktopWindowProcessID = desktopUser32.NewProc("GetWindowThreadProcessId")
	desktopForeground      = desktopUser32.NewProc("GetForegroundWindow")
	desktopWindowIconic    = desktopUser32.NewProc("IsIconic")
	desktopWindowCallback  = windows.NewCallback(findDesktopWindowForPID)
	desktopWindowSearchID  atomic.Uint32
	desktopWindowSearches  sync.Map
)

// ObserveWindow reads OS state without activating or modifying the window.
func ObserveWindow(handle uintptr) (pid uint32, minimized, focused bool) {
	if handle == 0 {
		return 0, false, false
	}
	thread, _, _ := desktopWindowProcessID.Call(handle, uintptr(unsafe.Pointer(&pid)))
	if thread == 0 || pid == 0 {
		return 0, false, false
	}
	iconic, _, _ := desktopWindowIconic.Call(handle)
	foreground, _, _ := desktopForeground.Call()
	return pid, iconic != 0, foreground == handle
}

type desktopWindowSearch struct {
	pid   uint32
	found bool
}

func findDesktopWindowForPID(hwnd, param uintptr) uintptr {
	value, ok := desktopWindowSearches.Load(param)
	if !ok {
		return 0
	}
	search := value.(*desktopWindowSearch)
	var pid uint32
	desktopWindowProcessID.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	if pid == search.pid {
		visible, _, _ := isDesktopWindowVisible.Call(hwnd)
		if visible != 0 {
			search.found = true
			return 0
		}
	}
	return 1
}

func desktopProcessHasVisibleWindow(pid int) bool {
	if pid <= 0 {
		return false
	}
	search := &desktopWindowSearch{pid: uint32(pid)}
	id := uintptr(desktopWindowSearchID.Add(1))
	desktopWindowSearches.Store(id, search)
	defer desktopWindowSearches.Delete(id)
	enumDesktopWindows.Call(desktopWindowCallback, id)
	return search.found
}

func desktopProcessSignaled(process *os.Process, timeoutMS uint32) (bool, error) {
	var state uint32
	var waitErr error
	err := process.WithHandle(func(handle uintptr) {
		state, waitErr = windows.WaitForSingleObject(windows.Handle(handle), timeoutMS)
	})
	if err != nil {
		return false, err
	}
	if waitErr != nil {
		return false, waitErr
	}
	switch state {
	case windows.WAIT_OBJECT_0:
		return true, nil
	case uint32(windows.WAIT_TIMEOUT):
		return false, nil
	default:
		return false, fmt.Errorf("unexpected Windows process observation status %d", state)
	}
}
