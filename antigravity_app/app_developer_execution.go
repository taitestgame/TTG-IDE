package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"ttgide/internal/capabilities"
)

func (a *App) currentDeveloperExecution(workspace string) (capabilities.DeveloperExecutionGrant, bool) {
	a.developerExecutionMu.Lock()
	defer a.developerExecutionMu.Unlock()
	if runtime.GOOS != "windows" || a.ideQuitting.Load() {
		return capabilities.DeveloperExecutionGrant{}, false
	}
	g := a.developerExecution
	if g.Life == nil {
		path, err := developerExecutionPreferencePath(workspace)
		if err != nil {
			return g, false
		}
		mode, err := os.ReadFile(path)
		if err != nil || string(mode) != "trusted_developer" {
			return g, false
		}
		g = a.enableDeveloperExecutionLocked(workspace)
	}
	return g, g.Life != nil && g.Life.Err() == nil && sameWorkspace(g.Workspace, workspace)
}

func (a *App) delegatedWorkspaceExecution(ctx context.Context, generation uint64, workspace string, desktop bool) (context.Context, func()) {
	if desktop && a.currentWorkspaceGeneration() == generation && sameWorkspace(a.activeWorkspace(), workspace) {
		if grant, ok := a.currentDeveloperExecution(workspace); ok {
			turn, cancel := context.WithCancel(ctx)
			stopRevocation := context.AfterFunc(grant.Life, cancel)
			return capabilities.WithDeveloperExecution(turn, grant), func() {
				stopRevocation()
				cancel()
			}
		}
	}
	return capabilities.WithStrictExecutionBoundary(ctx, true), func() {}
}

func (a *App) GetVibeExecutionMode(workspace string) string {
	a.impactWorkspaceMu.RLock()
	defer a.impactWorkspaceMu.RUnlock()
	if sameWorkspace(a.activeWorkspace(), workspace) {
		if _, ok := a.currentDeveloperExecution(workspace); ok {
			return "trusted_developer"
		}
	}
	return "sandbox"
}

func (a *App) SetVibeExecutionMode(workspace, mode string) error {
	a.impactWorkspaceMu.RLock()
	defer a.impactWorkspaceMu.RUnlock()
	if !sameWorkspace(a.activeWorkspace(), workspace) {
		return fmt.Errorf("workspace changed before execution mode selection")
	}
	switch mode {
	case "sandbox", "trusted_developer":
	default:
		return fmt.Errorf("invalid Vibe execution mode")
	}
	if runtime.GOOS != "windows" || a.ideQuitting.Load() {
		return fmt.Errorf("Vibe execution mode cannot be changed on this host")
	}
	path, err := developerExecutionPreferencePath(workspace)
	if err != nil {
		return err
	}
	a.developerExecutionMu.Lock()
	defer a.developerExecutionMu.Unlock()
	if err := atomicWriteFileDurable(path, []byte(mode), 0600); err != nil {
		return fmt.Errorf("save Vibe execution mode: %w", err)
	}
	if mode == "sandbox" {
		a.clearDeveloperExecutionLocked()
	} else if g := a.developerExecution; g.Life == nil || g.Life.Err() != nil || !sameWorkspace(g.Workspace, workspace) {
		a.enableDeveloperExecutionLocked(workspace)
	}
	return nil
}

func developerExecutionPreferencePath(workspace string) (string, error) {
	if strings.TrimSpace(workspace) == "" {
		return "", fmt.Errorf("no workspace for Vibe execution settings")
	}
	config, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	identity := sha256.Sum256([]byte(strings.ToLower(capabilities.CanonicalFileTarget(workspace))))
	return filepath.Join(config, "TaitestgameIDE", "vibe-execution", fmt.Sprintf("%x", identity)), nil
}

func (a *App) enableDeveloperExecutionLocked(workspace string) capabilities.DeveloperExecutionGrant {
	a.clearDeveloperExecutionLocked()
	life, revoke := context.WithCancel(context.Background())
	a.developerExecution = capabilities.DeveloperExecutionGrant{Workspace: workspace, Life: life}
	a.revokeDeveloper = revoke
	return a.developerExecution
}

func (a *App) clearDeveloperExecution() {
	a.developerExecutionMu.Lock()
	defer a.developerExecutionMu.Unlock()
	a.clearDeveloperExecutionLocked()
}

func (a *App) clearDeveloperExecutionLocked() {
	if a.revokeDeveloper != nil {
		a.revokeDeveloper()
	}
	a.developerExecution = capabilities.DeveloperExecutionGrant{}
	a.revokeDeveloper = nil
}
