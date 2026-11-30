package capabilities

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
)

// Cooperative file/process admission, not authorization or task state. Read
// leases on target ancestors exclude an opaque command in any overlapping root.
func FileCoordinationDirectory() string {
	return filepath.Join(os.TempDir(), "ttg-owned-target-fences-v1")
}
func CanonicalFileTarget(path string) string {
	path, _ = filepath.Abs(path)
	path = filepath.Clean(path)
	parent := path
	var tail []string
	for {
		if resolved, err := filepath.EvalSymlinks(parent); err == nil {
			path = resolved
			for i := len(tail) - 1; i >= 0; i-- {
				path = filepath.Join(path, tail[i])
			}
			break
		}
		next := filepath.Dir(parent)
		if next == parent {
			break
		}
		tail = append(tail, filepath.Base(parent))
		parent = next
	}
	if runtime.GOOS == "windows" {
		if strings.HasPrefix(strings.ToLower(path), `\\?\unc\`) {
			path = `\\` + path[8:]
		} else if len(path) >= 6 && strings.HasPrefix(path, `\\?\`) && path[5] == ':' {
			path = path[4:]
		}
		path = filepath.Clean(path)
		path = strings.ToLower(path)
	}
	return path
}
func ancestorDirectories(path string) []string {
	dirs := []string{}
	for {
		dirs = append(dirs, path)
		next := filepath.Dir(path)
		if next == path {
			return dirs
		}
		path = next
	}
}
func lockDirectoryModes(modes map[string]bool) (func(), error) {
	dir := FileCoordinationDirectory()
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	keys := make([]string, 0, len(modes))
	for k := range modes {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var files []*os.File
	release := func() {
		for i := len(files) - 1; i >= 0; i-- {
			_ = files[i].Close()
		}
	}
	for _, key := range keys {
		f, err := os.OpenFile(filepath.Join(dir, TaskDigest(key)+".directory.lock"), os.O_CREATE|os.O_RDWR, 0600)
		if err != nil {
			release()
			return nil, err
		}
		if err := lockCoordinationFile(f, modes[key]); err != nil {
			_ = f.Close()
			release()
			return nil, fmt.Errorf("WORKSPACE_WRITER_CONFLICT: %w", err)
		}
		files = append(files, f)
	}
	return release, nil
}
func LockFileTargetAccess(paths []string) (func(), error) {
	modes := map[string]bool{}
	for _, path := range paths {
		for _, dir := range ancestorDirectories(filepath.Dir(CanonicalFileTarget(path))) {
			modes[dir] = false
		}
	}
	return lockDirectoryModes(modes)
}
func LockWorkspaceExecution(root string) (func(), error) {
	if strings.TrimSpace(root) == "" {
		return nil, fmt.Errorf("workspace identity required")
	}
	root = CanonicalFileTarget(root)
	modes := map[string]bool{root: true}
	for _, dir := range ancestorDirectories(filepath.Dir(root)) {
		if dir != root {
			modes[dir] = false
		}
	}
	unlock, err := lockDirectoryModes(modes)
	if err != nil {
		return nil, err
	}
	markers, err := filepath.Glob(filepath.Join(FileCoordinationDirectory(), "*.editor.json"))
	if err != nil {
		unlock()
		return nil, err
	}
	for _, path := range markers {
		raw, err := os.ReadFile(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			unlock()
			return nil, err
		}
		var marker struct{ Path string }
		if json.Unmarshal(raw, &marker) != nil || marker.Path == "" {
			unlock()
			return nil, fmt.Errorf("EDITOR_RECOVERY_REQUIRED: invalid buffer checkpoint")
		}
		rel, err := filepath.Rel(root, CanonicalFileTarget(marker.Path))
		if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel) {
			unlock()
			return nil, fmt.Errorf("EDITOR_BUFFER_RESERVED: %s", marker.Path)
		}
	}
	return unlock, nil
}
