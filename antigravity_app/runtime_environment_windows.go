//go:build windows

package main

import (
	"fmt"
	"golang.org/x/sys/windows"
	"os"
	"path/filepath"
	"strings"
	"ttgide/internal/capabilities"
)

// Repair only missing process environment needed by Windows native runtime.
// Do not move private data or change machine/user environment settings.
func prepareRuntimeEnvironment() error {
	win, err := windows.GetWindowsDirectory()
	if err != nil {
		return err
	}
	if os.Getenv("SystemDrive") == "" {
		if err = os.Setenv("SystemDrive", filepath.VolumeName(win)); err != nil {
			return err
		}
	}
	drive := os.Getenv("SystemDrive")
	if strings.Contains(drive, "%") || filepath.VolumeName(drive+`\`) != drive || !filepath.IsAbs(drive+`\`) {
		return fmt.Errorf("invalid SystemDrive")
	}
	for _, key := range []string{"ProgramData", "ALLUSERSPROFILE"} {
		if os.Getenv(key) == "" {
			path, e := windows.KnownFolderPath(windows.FOLDERID_ProgramData, windows.KF_FLAG_DONT_VERIFY)
			if e != nil {
				return e
			}
			if e = os.Setenv(key, path); e != nil {
				return e
			}
		}
	}
	for _, key := range []string{"APPDATA", "USERPROFILE", "LOCALAPPDATA", "ProgramData", "ALLUSERSPROFILE"} {
		value := os.Getenv(key)
		if value == "" {
			continue
		}
		p, e := windows.UTF16PtrFromString(value)
		if e != nil {
			return e
		}
		n, e := windows.ExpandEnvironmentStrings(p, nil, 0)
		if e != nil || n == 0 {
			return fmt.Errorf("cannot expand runtime environment %s", key)
		}
		buf := make([]uint16, n)
		if _, e = windows.ExpandEnvironmentStrings(p, &buf[0], n); e != nil {
			return e
		}
		expanded := windows.UTF16ToString(buf)
		if err := capabilities.ValidateLocalStoragePath(filepath.Clean(expanded)); err != nil {
			return fmt.Errorf("unresolved/relative runtime environment %s", key)
		}
		if e = os.Setenv(key, filepath.Clean(expanded)); e != nil {
			return e
		}
	}
	return nil
}
