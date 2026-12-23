//go:build windows

package terminal

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Run the installed interpreter against private read-only inputs. The base
// runtime is resolved by the host, never from a workspace's pyvenv.cfg.
func startPythonSandbox(ctx, taskCtx context.Context, cmd *exec.Cmd, output io.Writer, workspaceRoot, venv string) (io.WriteCloser, func() (int, error), func(), error) {
	return startTerminalAppContainer(ctx, taskCtx, cmd, output, func(stage, work string) ([]string, error) {
		f, err := os.Open(cmd.Path)
		if err != nil {
			return nil, err
		}
		resolved, err := terminalFilePath(f)
		_ = f.Close()
		if err != nil {
			return nil, err
		}
		install := filepath.Dir(resolved)
		if err := verifyNoReparsePointOnPath(install); err != nil {
			return nil, err
		}
		program := filepath.Join(stage, "python.exe")
		if err := stageNodeInterpreter(resolved, program, workspaceRoot); err != nil {
			return nil, err
		}
		files, err := os.ReadDir(install)
		if err != nil {
			return nil, err
		}
		for _, file := range files {
			name := strings.ToLower(file.Name())
			if file.Type().IsRegular() && strings.HasSuffix(name, ".dll") &&
				(strings.HasPrefix(name, "python") || strings.HasPrefix(name, "vcruntime")) {
				if err := stageNodeInterpreter(filepath.Join(install, file.Name()), filepath.Join(stage, file.Name()), workspaceRoot); err != nil {
					return nil, err
				}
			}
		}
		for _, dir := range []string{"Lib", "DLLs"} {
			target := filepath.Join(stage, dir)
			if err := os.Mkdir(target, 0700); err != nil {
				return nil, err
			}
			if err := stageOfflineTree(ctx, filepath.Join(install, dir), target, func(rel string, _ fs.DirEntry) bool {
				return dir == "Lib" && strings.EqualFold(rel, "site-packages")
			}); err != nil {
				return nil, err
			}
		}
		if err := stageOfflineTree(ctx, cmd.Dir, work, func(rel string, entry fs.DirEntry) bool {
			name := strings.ToLower(entry.Name())
			if name == ".git" || name == ".ttgide" {
				return true
			}
			// Virtualenv metadata and launcher binaries are not staged as
			// workspace inputs. Only the selected dependency directory is used.
			return name == ".venv" || name == "venv" || (venv != "" && strings.EqualFold(filepath.Join(cmd.Dir, filepath.FromSlash(rel)), venv))
		}); err != nil {
			return nil, err
		}
		deps := filepath.Join(stage, "dependencies")
		if err := os.Mkdir(deps, 0700); err != nil {
			return nil, err
		}
		if venv != "" {
			packages := filepath.Join(venv, "Lib", "site-packages")
			if err := stageOfflineTree(ctx, packages, deps, nil); err != nil {
				return nil, fmt.Errorf("stage Python dependencies: %w", err)
			}
		}
		// Isolate imports from host PYTHONPATH, registry configuration, user
		// site-packages and startup hooks. Explicit dependency imports still work.
		if err := os.WriteFile(filepath.Join(stage, "python._pth"), []byte("Lib\nDLLs\nworkspace\ndependencies\n"), 0600); err != nil {
			return nil, err
		}
		argv := append([]string{program, "-B"}, cmd.Args[1:]...)
		for i, arg := range argv[2:] {
			if filepath.IsAbs(arg) {
				if rel, err := filepath.Rel(cmd.Dir, arg); err == nil && filepath.IsLocal(rel) {
					argv[i+2] = filepath.Join(work, rel)
				}
			}
		}
		return argv, nil
	})
}
