package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"ttgide/internal/capabilities"
)

func validateWorkspaceRuntimePaths(root string) error {
	if strings.TrimSpace(root) == "" {
		return errors.New("no writable TTG IDE workspace available")
	}
	for _, path := range []string{root, filepath.Join(root, ".ttgide"), filepath.Join(root, ".ttgide", "ttgide.db"), filepath.Join(root, ".ttgide", "ttgide.db-wal"), filepath.Join(root, ".ttgide", "ttgide.db-shm")} {
		if err := capabilities.ValidateLocalStoragePath(path); err != nil {
			return err
		}
	}
	return nil
}

// writableWorkspace checks whether local runtime state can be written.
func writableWorkspace(path string) (string, bool) {
	root := strings.TrimSpace(path)
	if !filepath.IsAbs(root) || validateWorkspaceRuntimePaths(root) != nil {
		return "", false
	}
	root = filepath.Clean(root)
	state := filepath.Join(root, ".ttgide")
	dir := root
	if info, err := os.Stat(state); err == nil {
		if !info.IsDir() {
			return "", false
		}
		dir = state
	} else if !os.IsNotExist(err) {
		return "", false
	}
	f, err := os.CreateTemp(dir, ".ttg-write-check-*")
	if err != nil {
		return "", false
	}
	closeErr := f.Close()
	removeErr := os.Remove(f.Name())
	return root, closeErr == nil && removeErr == nil
}
