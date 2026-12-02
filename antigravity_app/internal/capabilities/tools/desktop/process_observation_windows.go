package desktop

import (
	"fmt"
	"os"

	"golang.org/x/sys/windows"
)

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
