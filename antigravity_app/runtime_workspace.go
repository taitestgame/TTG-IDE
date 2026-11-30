package main

import (
	"path/filepath"
	"ttgide/internal/capabilities"
)

func validateWorkspaceRuntimePaths(root string) error {
	for _, path := range []string{root, filepath.Join(root, ".ttgide"), filepath.Join(root, ".ttgide", "ttgide.db"), filepath.Join(root, ".ttgide", "ttgide.db-wal"), filepath.Join(root, ".ttgide", "ttgide.db-shm")} {
		if err := capabilities.ValidateLocalStoragePath(path); err != nil {
			return err
		}
	}
	return nil
}
