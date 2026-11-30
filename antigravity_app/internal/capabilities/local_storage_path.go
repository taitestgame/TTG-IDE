package capabilities

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

var unexpandedWindowsVariable = regexp.MustCompile(`%[A-Za-z_][A-Za-z0-9_]*%`)

// ValidateLocalStoragePath checks an explicit storage path without creating,
// moving or deleting data. Existing links (including Windows junction aliases)
// are rejected rather than silently redirecting a workspace's private state.
func ValidateLocalStoragePath(path string) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || unexpandedWindowsVariable.MatchString(path) {
		return fmt.Errorf("storage path must be absolute, normalized and expanded")
	}
	for p := path; ; p = filepath.Dir(p) {
		info, err := os.Lstat(p)
		if err == nil && info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("storage path link rejected")
		}
		if err == nil {
			linked, e := storageReparsePoint(p)
			if e != nil {
				return e
			}
			if linked {
				return fmt.Errorf("storage reparse point rejected")
			}
		}
		if err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("storage path inspection failed: %w", err)
		}
		if filepath.Dir(p) == p {
			break
		}
	}
	want := path
	if runtime.GOOS == "windows" {
		want = strings.ToLower(want)
	}
	if CanonicalFileTarget(path) != want {
		return fmt.Errorf("storage path alias/junction rejected")
	}
	return nil
}
