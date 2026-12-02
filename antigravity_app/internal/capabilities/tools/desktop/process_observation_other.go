//go:build !windows

package desktop

import "os"

func desktopProcessSignaled(_ *os.Process, _ uint32) (bool, error) {
	return false, os.ErrNoHandle
}
