//go:build !windows

package capabilities

import (
	"fmt"
	"os"
	"syscall"
)

func storageReparsePoint(path string) (bool, error) { return false, nil }

func storageFileHardlinkCount(path string) (uint32, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return 0, err
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return uint32(st.Nlink), nil
	}
	return 1, nil
}

// verifyOpenFileHandleContained inspects the open file descriptor via fstat BEFORE
// writing bytes; os.Root enforces openat2/RESOLVE_BENEATH containment at open time.
func verifyOpenFileHandleContained(f *os.File, _ string) error {
	if f == nil {
		return fmt.Errorf("nil file handle")
	}
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("open handle is not a regular file")
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok && st.Nlink != 1 {
		return fmt.Errorf("open handle hardlink count rejected (nlink=%d)", st.Nlink)
	}
	return nil
}
