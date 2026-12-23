//go:build !windows

package agent

import (
	"errors"
	"golang.org/x/sys/unix"
	"os"
)

func isOperationLockBusy(err error) bool {
	return errors.Is(err, unix.EWOULDBLOCK) || errors.Is(err, unix.EAGAIN)
}

func lockOperationFile(f *os.File) error {
	return unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
}
