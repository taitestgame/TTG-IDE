package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"ttgide/internal/capabilities"
)

var errWorkspaceTargetBusy = errors.New("TARGET_IN_PROGRESS: cooperative workspace mutation is active")

func waitForWorkspaceTargets(ctx context.Context, root string, paths []string) (func(), error) {
	deadline := time.NewTimer(750 * time.Millisecond)
	defer deadline.Stop()
	retry := time.NewTicker(50 * time.Millisecond)
	defer retry.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		release, err := lockWorkspaceTargets(root, paths)
		if !errors.Is(err, errWorkspaceTargetBusy) {
			return release, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-deadline.C:
			return nil, err
		case <-retry.C:
		}
	}
}

type liveOperationContextKey struct{}
type liveOperationOwner struct{ session, operation string }

// Explicit native UI writes share the agent file fence; this grants no policy
// bypass and is not exposed as a model tool.
func LockWorkspaceFileTargets(root string, paths []string) (func(), error) {
	return lockWorkspaceTargets(root, paths)
}

// An OS-released live-operation fence, not a new task owner/database. Journal
// reconciliation must not interpret a live handler's temporarily absent effect
// as proof of failure and authorize another dispatch.
func lockLiveOperation(root, dir, session, operation string) (func(), error) {
	base := executedOpsLedgerPath(root, dir, session)
	if base == "" || operation == "" {
		return nil, fmt.Errorf("missing live operation identity")
	}
	path := base + ".attempts" + string(filepath.Separator) + capabilities.TaskDigest(operation) + ".lock"
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = lockOperationFile(file); err != nil {
		file.Close()
		return nil, fmt.Errorf("OPERATION_IN_PROGRESS: execution ownership is held: %w", err)
	}
	return func() { file.Close() }, nil
}

// Native file tools and the raw ERTB host bridge share this cooperative fence.
// It does not authorize writes, protect unsaved editor buffers, or fence an
// arbitrary external command. Existing scope and disk preconditions still apply.
func lockWorkspaceTargets(root string, paths []string) (func(), error) {
	unlock, err := lockWorkspaceTargetsCore(root, paths)
	if err != nil {
		return nil, err
	}
	for _, path := range paths {
		if strings.TrimSpace(path) == "" {
			continue
		}
		if !filepath.IsAbs(path) {
			path = filepath.Join(root, path)
		}
		if _, err := os.Stat(editorMarkerPath(path)); err == nil {
			unlock()
			return nil, &FileConflict{Code: "EDITOR_BUFFER_RESERVED", Path: path}
		} else if !os.IsNotExist(err) {
			unlock()
			return nil, err
		}
	}
	return unlock, nil
}

func canonicalTarget(path string) string { return capabilities.CanonicalFileTarget(path) }
func targetFenceDirectory() string       { return capabilities.FileCoordinationDirectory() }
func editorMarkerPath(path string) string {
	return filepath.Join(targetFenceDirectory(), capabilities.TaskDigest(canonicalTarget(path))+".editor.json")
}

func lockWorkspaceTargetsCore(root string, paths []string) (func(), error) {
	if len(paths) == 0 {
		return func() {}, nil
	}
	absRoot, err := filepath.Abs(root)
	if err != nil || strings.TrimSpace(root) == "" {
		return nil, fmt.Errorf("missing target workspace identity")
	}
	if canonical, err := filepath.EvalSymlinks(absRoot); err == nil {
		absRoot = canonical
	}
	unique := map[string]bool{}
	for _, path := range paths {
		if strings.TrimSpace(path) == "" {
			continue
		}
		if !filepath.IsAbs(path) {
			path = filepath.Join(absRoot, path)
		}
		path = canonicalTarget(path)
		unique[path] = true
	}
	keys := make([]string, 0, len(unique))
	for path := range unique {
		keys = append(keys, path)
	}
	sort.Strings(keys)
	accessUnlock, err := capabilities.LockFileTargetAccess(keys)
	if err != nil {
		if isOperationLockBusy(err) {
			return nil, fmt.Errorf("%w: %w", errWorkspaceTargetBusy, err)
		}
		return nil, err
	}
	var directoryUnlocks []func()
	retainedAccess := false
	defer func() {
		if !retainedAccess {
			for _, release := range directoryUnlocks {
				release()
			}
			accessUnlock()
		}
	}()
	for _, path := range keys {
		if info, err := os.Stat(path); err == nil && info.IsDir() {
			release, err := capabilities.LockWorkspaceExecution(path)
			if err != nil {
				if isOperationLockBusy(err) {
					return nil, fmt.Errorf("%w: %w", errWorkspaceTargetBusy, err)
				}
				return nil, err
			}
			directoryUnlocks = append(directoryUnlocks, release)
		}
	}
	dir := filepath.Join(absRoot, ".ttgide", "operation_target_locks")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(targetFenceDirectory(), 0700); err != nil {
		return nil, err
	}
	var files []*os.File
	release := func() {
		for i := len(files) - 1; i >= 0; i-- {
			_ = files[i].Close()
		}
	}
	for _, path := range keys {
		for _, lockDir := range []string{targetFenceDirectory(), dir} {
			file, err := os.OpenFile(filepath.Join(lockDir, capabilities.TaskDigest(path)+".lock"), os.O_CREATE|os.O_RDWR, 0600)
			if err != nil {
				release()
				return nil, err
			}
			if err := lockOperationFile(file); err != nil {
				_ = file.Close()
				release()
				if isOperationLockBusy(err) {
					return nil, fmt.Errorf("%w: %w", errWorkspaceTargetBusy, err)
				}
				return nil, err
			}
			files = append(files, file)
		}
	}
	retainedAccess = true
	return func() {
		release()
		for _, closeDirectory := range directoryUnlocks {
			closeDirectory()
		}
		accessUnlock()
	}, nil
}

func toolMutationTargets(tc ToolCall) []string {
	paths := []string{extractPathArg(tc.Arguments)}
	// Match ActionScope's secondary source/destination aliases; normalized path
	// alone is insufficient for move/copy/delete families.
	for _, key := range []string{"source", "src", "from", "target_path", "destination", "dest", "to", "new_path"} {
		if path, ok := tc.Arguments[key].(string); ok && strings.TrimSpace(path) != "" {
			paths = append(paths, CleanFilePath(path))
		}
	}
	return paths
}

// LockCheckpointTargets lets the existing checkpoint adapter participate in the
// same cooperative target fences as raw/native writes; it is not a new lock store.
func LockCheckpointTargets(root string, targets []string) (func(), error) {
	return lockWorkspaceTargets(root, targets)
}
