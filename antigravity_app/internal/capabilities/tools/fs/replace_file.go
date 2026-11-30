package fs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"ttgide/internal/capabilities"
)

// Replace the directory entry, never truncate an existing inode: that inode can
// have a hardlink outside the authorized workspace. A failed rename preserves it.
// This does not provide a multi-file transaction or power-loss durability.
func replaceFileBytes(path string, data []byte) error {
	return replaceFileFromReader(path, bytes.NewReader(data))
}

func replaceFileFromReader(path string, src io.Reader) error {
	return replaceFileFromReaderChecked(context.Background(), path, src)
}
func replaceFileBytesChecked(ctx context.Context, path string, data []byte) error {
	return replaceFileFromReaderChecked(ctx, path, bytes.NewReader(data))
}

// RestoreCheckpointBytes reuses the filesystem writer's staging, precondition,
// inode protection and readback. The checkpoint owner supplies the proven
// postimage, holds target fences and reports any partial rollback.
func RestoreCheckpointBytes(ctx context.Context, path string, data []byte, expected string) error {
	if expected == "" {
		return fmt.Errorf("checkpoint restore requires a known postimage")
	}
	ctx = capabilities.WithFilePreconditions(ctx, map[string]string{path: expected})
	return replaceFileBytesChecked(ctx, path, data)
}
func replaceFileFromReaderChecked(ctx context.Context, path string, src io.Reader) error {
	if err := capabilities.CheckFilePrecondition(ctx, path); err != nil {
		return err
	}
	before, err := capabilities.FileVersion(path)
	if err != nil {
		return err
	}
	mode := os.FileMode(0644)
	if info, err := os.Lstat(path); err == nil {
		if !info.Mode().IsRegular() {
			return &os.PathError{Op: "replace", Path: path, Err: os.ErrPermission}
		}
		mode = info.Mode().Perm()
	} else if !os.IsNotExist(err) {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".ttg-native-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if err := f.Chmod(mode); err != nil {
		return err
	}
	if _, err := io.Copy(f, src); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := capabilities.CheckFilePrecondition(ctx, path); err != nil {
		return err
	}
	after, err := capabilities.FileVersion(path)
	if err != nil {
		return err
	}
	if after != before {
		return fmt.Errorf("FILE_VERSION_CONFLICT: %s changed while staged", path)
	}
	staged, err := os.ReadFile(f.Name())
	if err != nil {
		return err
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return err
	}
	want := fmt.Sprintf("%x", sha256.Sum256(staged))
	actual, err := capabilities.FileVersion(path)
	if err != nil {
		return err
	}
	if actual != want {
		return fmt.Errorf("FILE_READBACK_CONFLICT: committed bytes changed")
	}
	capabilities.RecordToolEvidence(ctx, capabilities.ToolEvidence{Files: map[string]string{path: want}})
	return nil
}
