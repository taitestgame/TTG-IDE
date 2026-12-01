//go:build windows

package capabilities

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

func storageReparsePoint(path string) (bool, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return false, err
	}
	attrs, err := windows.GetFileAttributes(p)
	if err != nil {
		return false, err
	}
	return attrs&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0, nil
}

// storageFileHardlinkCount returns the NTFS hardlink count of path without following
// symlinks or reparse points (FILE_FLAG_OPEN_REPARSE_POINT).
func storageFileHardlinkCount(path string) (uint32, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, err
	}
	h, err := windows.CreateFile(
		p,
		0, // metadata-only query (requires no read/write data access)
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS,
		0,
	)
	if err != nil {
		return 0, err
	}
	defer windows.CloseHandle(h)
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return 0, err
	}
	return info.NumberOfLinks, nil
}

// verifyOpenFileHandleContained inspects the LIVE open OS file handle BEFORE any bytes
// are written, verifying via GetFileInformationByHandle (nlink == 1, not reparse point)
// and GetFinalPathNameByHandle (kernel final path strictly inside canonical absRoot).
func verifyOpenFileHandleContained(f *os.File, absRoot string) error {
	if f == nil {
		return fmt.Errorf("nil file handle")
	}
	h := windows.Handle(f.Fd())
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return fmt.Errorf("handle info failed: %w", err)
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return fmt.Errorf("open handle is a reparse point")
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0 {
		return fmt.Errorf("open handle is a directory")
	}
	if info.NumberOfLinks != 1 {
		return fmt.Errorf("open handle hardlink count rejected (nlink=%d)", info.NumberOfLinks)
	}

	const fileNameNormalized uint32 = 0x0 // Win32 FILE_NAME_NORMALIZED | VOLUME_NAME_DOS
	buf := make([]uint16, 1024)
	n, err := windows.GetFinalPathNameByHandle(h, &buf[0], uint32(len(buf)), fileNameNormalized)
	if err != nil {
		return fmt.Errorf("GetFinalPathNameByHandle failed: %w", err)
	}
	if int(n) > len(buf) {
		buf = make([]uint16, n+1)
		n, err = windows.GetFinalPathNameByHandle(h, &buf[0], uint32(len(buf)), fileNameNormalized)
		if err != nil {
			return fmt.Errorf("GetFinalPathNameByHandle resize failed: %w", err)
		}
	}
	finalPath := windows.UTF16ToString(buf[:n])
	finalPath = strings.TrimPrefix(finalPath, `\\?\UNC\`)
	if strings.HasPrefix(finalPath, `\\?\`) {
		finalPath = strings.TrimPrefix(finalPath, `\\?\`)
	}
	finalCanon := strings.ToLower(filepath.Clean(finalPath))
	rootCanon := strings.ToLower(filepath.Clean(CanonicalFileTarget(absRoot)))
	rel, rErr := filepath.Rel(rootCanon, finalCanon)
	if rErr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return fmt.Errorf("open handle final path %q escaped root %q", finalCanon, rootCanon)
	}
	return nil
}
