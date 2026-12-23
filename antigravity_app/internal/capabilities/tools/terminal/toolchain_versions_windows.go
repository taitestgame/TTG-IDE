package terminal

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"ttgide/internal/capabilities"
)

func runToolchainVersions(ctx context.Context, workspace, command string, probes []string, timeout time.Duration, started func()) (string, error) {
	boundary := &capabilities.ExecutionBoundaryEvidence{Kind: capabilities.ToolchainVersionBoundary, Enforced: true, ExternalEffectsBlocked: true, PreLaunchBlocked: true}
	var process *capabilities.ProcessEvidence
	defer func() {
		capabilities.RecordToolEvidence(ctx, capabilities.ToolEvidence{WorkspaceRoot: workspace, Process: process, Boundary: boundary})
	}()
	if !capabilities.IsNativeUserAction(ctx) {
		release, err := capabilities.LockWorkspaceExecution(workspace)
		if err != nil {
			return "", err
		}
		defer release()
	}
	release, err := reserveTaskSlot()
	if err != nil {
		return "", err
	}
	defer release()
	probeCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var output boundedBuffer
	var firstErr error
	installBoundary := workspace
	if ro, active := capabilities.ReadOnlyProjectBoundaryFromContext(ctx); active {
		installBoundary = ro.ProjectRoot
	}
	for _, name := range probes {
		if err := probeCtx.Err(); err != nil {
			if process != nil {
				process.Canceled = true
			}
			return output.String(), err
		}
		cmd := &exec.Cmd{}
		var workDir string
		stdin, wait, _, err := startTerminalAppContainer(probeCtx, probeCtx, cmd, &output, func(stage, work string) ([]string, error) {
			workDir = work
			return stageToolchainVersion(name, stage, installBoundary)
		})
		if err != nil {
			if probeCtx.Err() != nil {
				if process != nil {
					process.Canceled = true
				}
				return output.String(), probeCtx.Err()
			}
			fmt.Fprintf(&output, "%s: %v\n", name, err)
			if firstErr == nil {
				firstErr = fmt.Errorf("%s version probe could not start: %w", name, err)
			}
			continue
		}
		started()
		boundary.PreLaunchBlocked = false
		boundary.WorkspaceWritesBlocked = true
		boundary.DirectArgv = true
		boundary.LowIntegrityToken = true
		boundary.JobObjectIsolated = true
		boundary.SanitizedEnv = true
		_ = stdin.Close()
		code, waitErr := wait()
		if cmd.Process != nil {
			_ = cmd.Process.Release()
		}
		process = &capabilities.ProcessEvidence{Command: command, WorkDir: workDir, Canceled: probeCtx.Err() != nil}
		if code < 0 {
			return output.String(), fmt.Errorf("%s version probe exit unobserved: %w", name, waitErr)
		}
		process.Done, process.ExitCode = true, &code
		if process.Canceled {
			return output.String(), probeCtx.Err()
		}
		if waitErr != nil && firstErr == nil {
			firstErr = fmt.Errorf("%s version probe failed: %w", name, waitErr)
		}
	}
	return output.String(), firstErr
}

func stageToolchainVersion(name, stage, workspace string) ([]string, error) {
	program := name + ".exe"
	if name == "npm" {
		program = "npm.cmd"
	}
	source, err := exec.LookPath(program)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(source)
	if err != nil {
		return nil, err
	}
	source, err = terminalFilePath(f)
	_ = f.Close()
	if err != nil {
		return nil, err
	}
	installDir := filepath.Dir(source)
	if name == "npm" {
		program, source = "node.exe", filepath.Join(installDir, "node.exe")
	}
	exe := filepath.Join(stage, program)
	if err := stageNodeInterpreter(source, exe, workspace); err != nil {
		return nil, fmt.Errorf("stage %s: %w", program, err)
	}
	switch name {
	case "python":
		files, err := os.ReadDir(installDir)
		if err != nil {
			return nil, err
		}
		for _, file := range files {
			base := strings.ToLower(file.Name())
			if !file.Type().IsRegular() || !strings.HasSuffix(base, ".dll") || (!strings.HasPrefix(base, "python") && !strings.HasPrefix(base, "vcruntime")) {
				continue
			}
			if err := stageNodeInterpreter(filepath.Join(installDir, file.Name()), filepath.Join(stage, file.Name()), workspace); err != nil {
				return nil, err
			}
		}
	case "npm":
		pkg := filepath.Join(installDir, "node_modules", "npm")
		if err := verifyNoReparsePointOnPath(pkg); err != nil {
			return nil, err
		}
		manifest := filepath.Join(stage, "npm-package.json")
		if err := stageNodeInterpreter(filepath.Join(pkg, "package.json"), manifest, workspace); err != nil {
			return nil, err
		}
		// npm --version prints the version from its own package manifest. Read
		// that metadata in the sandbox without loading the npm dependency tree.
		const printVersion = `const p = JSON.parse(require('node:fs').readFileSync(process.argv[1], 'utf8')); if (p.name !== 'npm' || typeof p.version !== 'string' || !/^\d+\.\d+\.\d+(?:[-+][\w.+-]+)?$/.test(p.version)) process.exit(1); console.log(p.version)`
		return []string{exe, "-e", printVersion, manifest}, nil
	}
	return []string{exe, "--version"}, nil
}
