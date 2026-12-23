// TỆP: internal/capabilities/tools/desktop/desktop_tools.go
// MỤC ĐÍCH: Đăng ký công cụ mở ứng dụng Windows và xác minh cửa sổ của tiến trình đã mở.

package desktop

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"ttgide/internal/capabilities"
)

// [ControlHealth] Cấu trúc dữ liệu (struct) biểu diễn control health (internal/capabilities/tools/desktop/desktop_tools.go).
type ControlHealth struct {
	Installed     bool   `json:"installed"`
	Ready         bool   `json:"ready"`
	Version       string `json:"version"`
	Platform      string `json:"platform"`
	Accessibility string `json:"accessibility"`
	Error         string `json:"error,omitempty"`
}

// InspectControl checks actual host OS and binary availability for desktop control.
// Never unconditionally reports Installed/Ready/Accessibility without verifying binaries.
func InspectControl(_ context.Context) ControlHealth {
	health := ControlHealth{
		Platform:      runtime.GOOS,
		Accessibility: "unavailable",
	}
	if runtime.GOOS != "windows" {
		health.Version = "unsupported-os"
		health.Error = "desktop_control is currently supported on Windows only"
		return health
	}
	_, psErr := exec.LookPath("powershell")
	_, agentDesktopErr := exec.LookPath("agent-desktop")
	if psErr == nil {
		health.Ready = true
		health.Version = "windows-powershell"
	} else {
		health.Error = "powershell executable not found in PATH"
	}
	if agentDesktopErr == nil {
		health.Installed = true
		health.Accessibility = "agent-desktop"
	}
	return health
}

// sanitizedDesktopEnv strips host security/secret environment variables before spawning
// any desktop helper process so child processes cannot read host keys or API credentials.
func sanitizedDesktopEnv() []string {
	raw := os.Environ()
	out := make([]string, 0, len(raw))
	for _, kv := range raw {
		eq := strings.IndexByte(kv, '=')
		if eq <= 0 {
			continue
		}
		kUpper := strings.ToUpper(kv[:eq])
		if kUpper == "TTG_HOST_SECURITY_STATE_ROOT" ||
			strings.Contains(kUpper, "API_KEY") ||
			strings.Contains(kUpper, "SECRET") ||
			strings.Contains(kUpper, "TOKEN") ||
			strings.Contains(kUpper, "PASSWORD") ||
			strings.Contains(kUpper, "CREDENTIAL") ||
			strings.Contains(kUpper, "HMAC") ||
			strings.Contains(kUpper, "PRIVATE_KEY") {
			continue
		}
		out = append(out, kv)
	}
	return out
}

// runManagedDesktopProcess runs a desktop helper process inside a Windows Job Object
// (when supported) with a sanitized environment, recording real PID, real lifecycle state,
// real exit code (never fabricated), and guaranteed process-tree termination on in-flight cancellation.
func runManagedDesktopProcess(
	ctx context.Context,
	workDir string,
	cmdLabel string,
	exe string,
	args ...string,
) (string, capabilities.ProcessEvidence, capabilities.ExecutionBoundaryEvidence, error) {
	ev := capabilities.ProcessEvidence{
		LifecycleState: capabilities.ProcessLifecycleUnknown,
		Done:           false,
		Canceled:       false,
		WorkDir:        workDir,
		Command:        cmdLabel,
	}
	boundary := capabilities.ExecutionBoundaryEvidence{
		Kind:         "desktop_managed_process",
		SanitizedEnv: true,
	}
	if err := ctx.Err(); err != nil {
		ev.Canceled = true
		ev.LifecycleState = capabilities.ProcessLifecycleUnknown
		boundary.PreLaunchBlocked = true
		boundary.Enforced = true
		return "", ev, boundary, err
	}

	cmd := exec.Command(exe, args...)
	capabilities.HideWindow(cmd)
	if strings.TrimSpace(workDir) != "" {
		cmd.Dir = workDir
	}
	cmd.Env = sanitizedDesktopEnv()
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf

	if err := cmd.Start(); err != nil {
		ev.LifecycleState = capabilities.ProcessLifecycleUnknown
		return "", ev, boundary, err
	}
	pid := 0
	if cmd.Process != nil {
		pid = cmd.Process.Pid
	}
	ev.PID = pid
	ev.LifecycleState = capabilities.ProcessLifecycleStarted

	job, jobErr := capabilities.AttachProcessJob(pid)
	if jobErr == nil && job != nil {
		boundary.JobObjectIsolated = true
		boundary.Enforced = true
	}

	waitDone := make(chan error, 1)
	go func() {
		waitDone <- cmd.Wait()
	}()

	select {
	case waitErr := <-waitDone:
		if job != nil {
			_ = job.Close()
		}
		ev.Done = true
		ev.LifecycleState = capabilities.ProcessLifecycleExited
		if cmd.ProcessState != nil {
			code := cmd.ProcessState.ExitCode()
			ev.ExitCode = &code
		}
		if ctx.Err() != nil {
			ev.Canceled = true
			ev.LifecycleState = capabilities.ProcessLifecycleUnknown
			ev.Done = false
			ev.ExitCode = nil
			return buf.String(), ev, boundary, ctx.Err()
		}
		return buf.String(), ev, boundary, waitErr

	case <-ctx.Done():
		// In-flight cancellation: kill the entire OS Job Object tree BEFORE returning so
		// no orphaned child process can produce late side effects!
		if job != nil {
			_ = job.TerminateAndClose()
		}
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		select {
		case <-waitDone:
		case <-time.After(3 * time.Second):
		}
		ev.Canceled = true
		ev.Done = false
		ev.ExitCode = nil
		ev.LifecycleState = capabilities.ProcessLifecycleUnknown
		return buf.String(), ev, boundary, ctx.Err()
	}
}

// RegisterDesktopTools exposes one desktop action to the model: opening a
// local executable discovered on this Windows installation.
func RegisterDesktopTools(m *capabilities.Manager, workspaceRoot string) {
	m.Register(capabilities.Tool{
		Definition: capabilities.ToolDefinition{
			Name:        "desktop_control",
			Description: "Open an installed Windows application after approval. Supply its display name or the exact local EXE path. The IDE resolves its installed path and shows it for confirmation.",
			Category:    "desktop",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"action":   map[string]any{"type": "string", "enum": []string{"launch_app"}},
					"app_name": map[string]any{"type": "string", "description": "Installed application's display name or an exact local EXE path supplied by the user."},
				},
				"required":             []string{"action", "app_name"},
				"additionalProperties": false,
			},
		},
		Handler: func(ctx context.Context, args map[string]any) (string, error) {
			action, _ := args["action"].(string)
			appName, _ := args["app_name"].(string)
			if !strings.EqualFold(strings.TrimSpace(action), "launch_app") || strings.TrimSpace(appName) == "" {
				capabilities.RecordToolEvidence(ctx, capabilities.ToolEvidence{
					Boundary: &capabilities.ExecutionBoundaryEvidence{
						Kind: "desktop_launch_app", Enforced: true, PreLaunchBlocked: true,
					},
				})
				return "", fmt.Errorf("desktop_control chỉ hỗ trợ launch_app với tên ứng dụng hoặc đường dẫn EXE")
			}
			out, process, boundary, err := launchDesktopAppObserved(ctx, workspaceRoot, appName)
			capabilities.RecordToolEvidence(ctx, capabilities.ToolEvidence{
				WorkspaceRoot: workspaceRoot,
				Process:       &process,
				Boundary:      &boundary,
			})
			return out, err
		},
	})
}

// launchDesktopAppObserved launches a desktop executable and records its truthful OS lifecycle:
// - NEVER sets Done=true / ExitCode=0 on a still-running launched process.
// - Collects actual PID, checks immediate exit vs RUNNING/STARTED state, and kills on in-flight cancel.
func launchDesktopAppObserved(ctx context.Context, workDir, appName string) (string, capabilities.ProcessEvidence, capabilities.ExecutionBoundaryEvidence, error) {
	ev := capabilities.ProcessEvidence{
		LifecycleState: capabilities.ProcessLifecycleUnknown,
		Done:           false,
		Canceled:       false,
		ExitCode:       nil,
		WorkDir:        workDir,
		Command:        "desktop_control:launch_app",
	}
	boundary := capabilities.ExecutionBoundaryEvidence{
		Kind:         "desktop_launch_app",
		SanitizedEnv: true,
	}
	if err := ctx.Err(); err != nil {
		ev.Canceled = true
		boundary.PreLaunchBlocked = true
		boundary.Enforced = true
		return "", ev, boundary, err
	}
	if runtime.GOOS != "windows" {
		boundary.PreLaunchBlocked = true
		boundary.Enforced = true
		return "", ev, boundary, fmt.Errorf("desktop application launching is currently supported on Windows only")
	}
	if path := strings.TrimSpace(appName); filepath.IsAbs(path) {
		if err := capabilities.ValidateLocalStoragePath(filepath.Clean(path)); err != nil {
			boundary.PreLaunchBlocked = true
			boundary.Enforced = true
			return "", ev, boundary, fmt.Errorf("không thể mở đường dẫn EXE đã xác nhận: %w", err)
		}
	}
	targetExe, err := ResolveDesktopLaunchTarget(appName)
	if err != nil {
		boundary.PreLaunchBlocked = true
		boundary.Enforced = true
		return "", ev, boundary, err
	}
	ev.Command = "desktop_control:launch_app:" + filepath.Base(targetExe)

	// An explicitly requested application must be visible. Only discovery helpers run hidden.
	cmd := exec.Command(targetExe)
	cmd.Env = sanitizedDesktopEnv()
	if err := cmd.Start(); err != nil {
		ev.LifecycleState = capabilities.ProcessLifecycleUnknown
		return "", ev, boundary, fmt.Errorf("failed to launch %q (%s): %w", appName, targetExe, err)
	}
	pid := 0
	if cmd.Process != nil {
		pid = cmd.Process.Pid
	}
	ev.PID = pid
	ev.LifecycleState = capabilities.ProcessLifecycleStarted

	return observeStartedDesktopApp(ctx, cmd, appName, targetExe, ev, boundary)
}

func observeStartedDesktopApp(ctx context.Context, cmd *exec.Cmd, appName, targetExe string, ev capabilities.ProcessEvidence, boundary capabilities.ExecutionBoundaryEvidence) (string, capabilities.ProcessEvidence, capabilities.ExecutionBoundaryEvidence, error) {
	waitCh := make(chan error, 1)
	go func() { waitCh <- cmd.Wait() }()

	observeExit := func(waitErr error) (string, capabilities.ProcessEvidence, capabilities.ExecutionBoundaryEvidence, error) {
		if cmd.ProcessState == nil {
			ev.LifecycleState = capabilities.ProcessLifecycleUnknown
			return "", ev, boundary, fmt.Errorf("could not observe the exit of %q: %v", appName, waitErr)
		}
		code := cmd.ProcessState.ExitCode()
		ev.Done = true
		ev.ExitCode = &code
		ev.LifecycleState = capabilities.ProcessLifecycleExited
		if waitErr != nil {
			return "", ev, boundary, fmt.Errorf("launched %q (pid=%d) exited during observation: %w", appName, ev.PID, waitErr)
		}
		return fmt.Sprintf("Launched %q (%s, pid=%d), launcher process exited (exit=%d). Verify target window state before confirming completion.", appName, targetExe, ev.PID, code), ev, boundary, nil
	}
	cancelObservation := func() (string, capabilities.ProcessEvidence, capabilities.ExecutionBoundaryEvidence, error) {
		_ = cmd.Process.Kill()
		select {
		case <-waitCh:
		case <-time.After(2 * time.Second):
		}
		ev.Canceled = true
		ev.LifecycleState = capabilities.ProcessLifecycleUnknown
		return "", ev, boundary, ctx.Err()
	}

	probeTimer := time.NewTimer(150 * time.Millisecond)
	defer probeTimer.Stop()
	select {
	case <-ctx.Done():
		return cancelObservation()
	case waitErr := <-waitCh:
		return observeExit(waitErr)
	case <-probeTimer.C:
	}

	// The timer and cmd.Wait may become ready together. Query the original process
	// handle so a signaled process cannot be reported as running, even if the
	// waiter has not yet published its result. A process can exit after this snapshot.
	exited, probeErr := desktopProcessSignaled(cmd.Process, 0)
	if exited || errors.Is(probeErr, os.ErrProcessDone) {
		select {
		case waitErr := <-waitCh:
			return observeExit(waitErr)
		case <-ctx.Done():
			return cancelObservation()
		}
	}
	if ctx.Err() != nil {
		return cancelObservation()
	}
	if probeErr == nil {
		ev.LifecycleState = capabilities.ProcessLifecycleRunning
		windowDeadline := time.NewTimer(2 * time.Second)
		defer windowDeadline.Stop()
		windowPoll := time.NewTicker(80 * time.Millisecond)
		defer windowPoll.Stop()
		for {
			if ctx.Err() != nil {
				return cancelObservation()
			}
			if desktopProcessHasVisibleWindow(ev.PID) {
				if exited, err := desktopProcessSignaled(cmd.Process, 0); err == nil && !exited {
					ev.LifecycleState = capabilities.ProcessLifecycleVerified
					return fmt.Sprintf("Đã mở %q và xác nhận cửa sổ của tiến trình PID %d.", appName, ev.PID), ev, boundary, nil
				}
			}
			select {
			case <-ctx.Done():
				return cancelObservation()
			case waitErr := <-waitCh:
				return observeExit(waitErr)
			case <-windowDeadline.C:
				return fmt.Sprintf("Launched %q (%s, pid=%d), but its window was not verified.", appName, targetExe, ev.PID), ev, boundary, nil
			case <-windowPoll.C:
			}
		}
	}
	return fmt.Sprintf("Launched %q (%s, pid=%d, observation=%s). Verify target window state before confirming completion.", appName, targetExe, ev.PID, ev.LifecycleState), ev, boundary, nil
}

// [TakeDesktopScreenshot] Tác dụng: Xử lý nghiệp vụ take desktop screenshot.
func TakeDesktopScreenshot(destDir string) (string, error) {
	return TakeDesktopScreenshotContext(context.Background(), destDir)
}

// [TakeDesktopScreenshotContext] Tác dụng: Xử lý nghiệp vụ take desktop screenshot ngữ cảnh hội thoại.
func TakeDesktopScreenshotContext(ctx context.Context, destDir string) (string, error) {
	path, _, _, err := takeDesktopScreenshotObserved(ctx, "", destDir)
	return path, err
}

func takeDesktopScreenshotObserved(ctx context.Context, workDir, destDir string) (string, capabilities.ProcessEvidence, capabilities.ExecutionBoundaryEvidence, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	ev := capabilities.ProcessEvidence{
		LifecycleState: capabilities.ProcessLifecycleUnknown,
		WorkDir:        workDir,
		Command:        "desktop_control:screenshot",
	}
	boundary := capabilities.ExecutionBoundaryEvidence{Kind: "desktop_screenshot", Enforced: true}
	if err := os.MkdirAll(destDir, 0755); err != nil {
		return "", ev, boundary, err
	}
	destPath := filepath.Join(destDir, fmt.Sprintf("screenshot_%d.png", time.Now().UnixNano()))

	psScript := fmt.Sprintf(`
$ErrorActionPreference = 'Stop'
Add-Type -TypeDefinition 'using System; using System.Runtime.InteropServices; public class CaptureDpi { [DllImport("user32.dll")] public static extern bool SetProcessDpiAwarenessContext(IntPtr value); }'
if (-not [CaptureDpi]::SetProcessDpiAwarenessContext([IntPtr](-4))) { throw 'Cannot enable per-monitor DPI awareness' }
Add-Type -AssemblyName System.Windows.Forms,System.Drawing
$b = [System.Windows.Forms.SystemInformation]::VirtualScreen
$bmp = New-Object System.Drawing.Bitmap($b.Width, $b.Height)
$g = [System.Drawing.Graphics]::FromImage($bmp)
try {
$g.CopyFromScreen($b.Location, [System.Drawing.Point]::Empty, $b.Size)
$bmp.Save('%s', [System.Drawing.Imaging.ImageFormat]::Png)
} finally {
$g.Dispose()
$bmp.Dispose()
}
`, strings.ReplaceAll(destPath, "'", "''"))

	out, procEv, bnd, err := runManagedDesktopProcess(ctx, workDir, "desktop_control:screenshot", "powershell", "-NoProfile", "-NonInteractive", "-Command", psScript)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return "", procEv, bnd, err
		}
		return "", procEv, bnd, fmt.Errorf("lỗi chụp ảnh màn hình: %v (chi tiết: %s)", err, out)
	}

	if info, err := os.Stat(destPath); err != nil || info.IsDir() || info.Size() == 0 {
		procEv.LifecycleState = capabilities.ProcessLifecycleUnknown
		return "", procEv, bnd, fmt.Errorf("screenshot did not create a valid image file")
	}
	procEv.LifecycleState = capabilities.ProcessLifecycleVerified
	return destPath, procEv, bnd, nil
}
