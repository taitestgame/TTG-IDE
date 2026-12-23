//go:build !windows

package desktop

import "os"

func desktopProcessSignaled(_ *os.Process, _ uint32) (bool, error) {
	return false, os.ErrNoHandle
}

func desktopProcessHasVisibleWindow(_ int) bool { return false }

func ObserveWindow(_ uintptr) (uint32, bool, bool) { return 0, false, false }
