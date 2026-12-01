//go:build !windows

package capabilities

import (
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
