// TỆP: internal/capabilities/tools/desktop/desktop_tools.go
// MỤC ĐÍCH: Đăng ký công cụ điều khiển máy tính cơ bản (launch_app, close_app, screenshot, list_apps, run_desktop_command).
// Ghi chú: Điều khiển cây UI nâng cao (https://github.com/vercel-labs/agent-desktop) được kết nối qua MCP server (agent_desktop), không nhúng cứng vào tool này.

package desktop

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"ttgide/internal/capabilities"
	"ttgide/internal/capabilities/tools/web"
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

// desktopForbiddenCommandRules enforces a fail-closed boundary against arbitrary destructive,
// obfuscated, shell-escaping, file-mutating, or host-secret-reading PowerShell commands.
var desktopForbiddenCommandRules = []struct {
	reason  string
	pattern *regexp.Regexp
}{
	{"obfuscated_or_encoded_exec", regexp.MustCompile(`(?i)(?:^|\s)-(?:e|ec|enc|encodedcommand)\b|frombase64string|invoke-expression|\biex\b`)},
	{"remote_download_or_network_exec", regexp.MustCompile(`(?i)downloadstring|downloadfile|invoke-webrequest|invoke-restmethod|\biwr\b|\birm\b|\bcurl\b|\bwget\b|net\.webclient|bitsadmin`)},
	{"host_secret_or_env_access", regexp.MustCompile(`(?i)ttg_host_security_state_root|host_security|\bhmac\b|\$env:|env:|get-childitem\s+env|gci\s+env|ls\s+env|get-item\s+env`)},
	{"shell_escape_or_nested_interpreter", regexp.MustCompile(`(?i)\bcmd(?:\.exe)?\b|\bpowershell(?:\.exe)?\b|\bpwsh(?:\.exe)?\b|\bwmic(?:\.exe)?\b|\bschtasks(?:\.exe)?\b|\brundll32\b|\bmshta\b|\bcscript\b|\bwscript\b`)},
	{"destructive_or_privilege_tampering", regexp.MustCompile(`(?i)remove-item|\brm\b|\bdel\b|\berase\b|clear-content|set-executionpolicy|new-service|stop-computer|restart-computer|format-volume|\breg(?:\.exe)?\s+(?:add|delete|save|export|import)|net\s+(?:user|localgroup)`)},
	{"direct_filesystem_mutation_or_redirection", regexp.MustCompile(`(?i)set-content|add-content|out-file|new-item|copy-item|move-item|rename-item|\[system\.io\.file\]|>>?|\|\s*tee\b`)},
}

// validateDesktopCommandBoundary rejects arbitrary unsafe PowerShell execution before launch.
func validateDesktopCommandBoundary(cmdStr string) error {
	trimmed := strings.TrimSpace(cmdStr)
	if trimmed == "" {
		return fmt.Errorf("DESKTOP_COMMAND_BOUNDARY_BLOCKED: empty command")
	}
	for _, rule := range desktopForbiddenCommandRules {
		if rule.pattern.MatchString(trimmed) {
			return fmt.Errorf("DESKTOP_COMMAND_BOUNDARY_BLOCKED (%s): arbitrary or unsafe PowerShell execution is prohibited by desktop execution boundary", rule.reason)
		}
	}
	return nil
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

// RegisterDesktopTools đăng ký công cụ điều khiển máy tính cơ bản (không nhúng cứng agent-desktop)
// [RegisterDesktopTools] Tác dụng: Đăng ký năng lực / công cụ desktop danh sách công cụ (Tools) | Gọi tới: m.Register, launchDesktopApp, closeDesktopApp, TakeDesktopScreenshotContext, listDesktopApps, runDesktopCommand, m.RegisterAlias.
func RegisterDesktopTools(m *capabilities.Manager, workspaceRoot string) {
	m.Register(capabilities.Tool{
		Definition: capabilities.ToolDefinition{
			Name:        "desktop_control",
			Description: "Basic local desktop control: launch or close applications (launch_app, close_app), list open windows (list_apps), capture screenshots (screenshot), or run a bounded desktop PowerShell inspection command (run_desktop_command). Native OS volume/audio controls and UI Automation element trees are not built into desktop_control; UI element automation requires a connected 'agent_desktop' MCP server.",
			Category:    "desktop",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"action": map[string]any{
						"type":        "string",
						"enum":        []string{"launch_app", "close_app", "screenshot", "list_apps", "run_desktop_command"},
						"description": "Desktop action: launch_app, close_app, screenshot, list_apps, or run_desktop_command.",
					},
					"app_name": map[string]any{
						"type":        "string",
						"description": "Application name to launch or close (for example Chrome, Edge, Notepad, Calculator).",
					},
					"command": map[string]any{
						"type":        "string",
						"description": "Bounded PowerShell desktop command to run when action='run_desktop_command'.",
					},
				},
				"required": []string{"action"},
			},
		},
		Handler: func(ctx context.Context, args map[string]any) (string, error) {
			if err := ctx.Err(); err != nil {
				capabilities.RecordToolEvidence(ctx, capabilities.ToolEvidence{
					WorkspaceRoot: workspaceRoot,
					Process: &capabilities.ProcessEvidence{
						LifecycleState: capabilities.ProcessLifecycleUnknown,
						Done:           false,
						Canceled:       true,
						ExitCode:       nil,
						WorkDir:        workspaceRoot,
						Command:        "desktop_control:canceled_before_exec",
					},
					Boundary: &capabilities.ExecutionBoundaryEvidence{
						Enforced:         true,
						PreLaunchBlocked: true,
						Kind:             "desktop_pre_cancel",
					},
				})
				return "", err
			}
			action, _ := args["action"].(string)
			if action == "" {
				return "", fmt.Errorf("thiếu tham số 'action'")
			}

			switch strings.ToLower(action) {
			case "launch_app":
				appName, _ := args["app_name"].(string)
				if strings.TrimSpace(appName) == "" {
					return "", fmt.Errorf("vui lòng cung cấp 'app_name' (tên phần mềm cần mở)")
				}
				out, procEv, boundary, err := launchDesktopAppObserved(ctx, workspaceRoot, appName)
				capabilities.RecordToolEvidence(ctx, capabilities.ToolEvidence{
					WorkspaceRoot: workspaceRoot,
					Process:       &procEv,
					Boundary:      &boundary,
				})
				return out, err

			case "close_app":
				appName, _ := args["app_name"].(string)
				if strings.TrimSpace(appName) == "" {
					return "", fmt.Errorf("vui lòng cung cấp 'app_name' (phần mềm cần đóng)")
				}
				out, procEv, boundary, err := closeDesktopAppObserved(ctx, workspaceRoot, appName)
				capabilities.RecordToolEvidence(ctx, capabilities.ToolEvidence{
					WorkspaceRoot: workspaceRoot,
					Process:       &procEv,
					Boundary:      &boundary,
				})
				return out, err

			case "screenshot":
				destDir := filepath.Join(workspaceRoot, "telegram")
				if dir, ok := args["_working_dir"].(string); ok && strings.TrimSpace(dir) != "" {
					destDir = dir
				}
				path, procEv, boundary, err := takeDesktopScreenshotObserved(ctx, workspaceRoot, destDir)
				ev := capabilities.ToolEvidence{
					WorkspaceRoot: workspaceRoot,
					Process:       &procEv,
					Boundary:      &boundary,
				}
				if err != nil {
					capabilities.RecordToolEvidence(ctx, ev)
					return "", err
				}
				if ver, vErr := capabilities.FileVersion(path); vErr == nil && ver != "" && ver != "MISSING" {
					ev.Files = map[string]string{path: ver}
					procEv.LifecycleState = capabilities.ProcessLifecycleVerified
				}
				capabilities.RecordToolEvidence(ctx, ev)
				return fmt.Sprintf("Đã chụp màn hình và lưu tại: %s", path), nil

			case "list_apps":
				out, procEv, boundary, err := listDesktopAppsObserved(ctx, workspaceRoot)
				capabilities.RecordToolEvidence(ctx, capabilities.ToolEvidence{
					WorkspaceRoot: workspaceRoot,
					Process:       &procEv,
					Boundary:      &boundary,
				})
				return out, err

			case "run_desktop_command":
				cmdStr, _ := args["command"].(string)
				if strings.TrimSpace(cmdStr) == "" {
					return "", fmt.Errorf("vui lòng cung cấp 'command'")
				}
				out, procEv, boundary, err := runDesktopCommandObserved(ctx, workspaceRoot, cmdStr)
				capabilities.RecordToolEvidence(ctx, capabilities.ToolEvidence{
					WorkspaceRoot: workspaceRoot,
					Process:       &procEv,
					Boundary:      &boundary,
				})
				return out, err

			default:
				return "", fmt.Errorf("hành động desktop không hợp lệ: %s (để điều khiển UI nâng cao qua agent-desktop, hãy dùng công cụ MCP 'call_mcp_tool' với server 'agent_desktop')", action)
			}
		},
	})

	m.RegisterAlias("computer_use", "desktop_control")
	m.RegisterAlias("launch_application", "desktop_control")
}

// [closeDesktopApp] Tác dụng: Đóng kết nối / giải phóng tài nguyên desktop app.
func closeDesktopApp(ctx context.Context, appName string) (string, error) {
	out, _, _, err := closeDesktopAppObserved(ctx, "", appName)
	return out, err
}

func closeDesktopAppObserved(ctx context.Context, workDir, appName string) (string, capabilities.ProcessEvidence, capabilities.ExecutionBoundaryEvidence, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	ev := capabilities.ProcessEvidence{
		LifecycleState: capabilities.ProcessLifecycleUnknown,
		WorkDir:        workDir,
		Command:        "desktop_control:close_app",
	}
	boundary := capabilities.ExecutionBoundaryEvidence{Kind: "desktop_close_app", Enforced: true}
	if runtime.GOOS != "windows" {
		boundary.PreLaunchBlocked = true
		return "", ev, boundary, fmt.Errorf("đóng ứng dụng hiện chỉ hỗ trợ trên Windows")
	}
	name, ok := desktopProcessName(appName)
	if !ok {
		boundary.PreLaunchBlocked = true
		return "", ev, boundary, fmt.Errorf("chưa hỗ trợ đóng ứng dụng %q; thử Chrome, Edge, Firefox, VS Code, Notepad hoặc Calculator", appName)
	}
	script := fmt.Sprintf(`$p=Get-Process -Name '%s' -ErrorAction SilentlyContinue; if(-not $p){Write-Output 'PROCESS_NOT_RUNNING'; exit 0}; $p | Where-Object {$_.MainWindowHandle -ne 0} | ForEach-Object {$_.CloseMainWindow() | Out-Null}; $p | Wait-Process -Timeout 3 -ErrorAction SilentlyContinue; if(Get-Process -Name '%s' -ErrorAction SilentlyContinue){Stop-Process -Name '%s' -Force -ErrorAction SilentlyContinue; Start-Sleep -Milliseconds 300}; if(Get-Process -Name '%s' -ErrorAction SilentlyContinue){Write-Error 'PROCESS_STILL_RUNNING'; exit 1}; Write-Output 'PROCESS_CLOSED_VERIFIED'`, name, name, name, name)
	out, procEv, bnd, err := runManagedDesktopProcess(ctx, workDir, "desktop_control:close_app", "powershell", "-NoProfile", "-NonInteractive", "-Command", script)
	trimmed := strings.TrimSpace(out)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return trimmed, procEv, bnd, err
		}
		return trimmed, procEv, bnd, fmt.Errorf("failed to close %s: %w (%s)", appName, err, trimmed)
	}
	if strings.Contains(trimmed, "PROCESS_NOT_RUNNING") {
		procEv.LifecycleState = capabilities.ProcessLifecycleVerified
		return fmt.Sprintf("Application %q (%s) was not running.", appName, name), procEv, bnd, nil
	}
	if strings.Contains(trimmed, "PROCESS_CLOSED_VERIFIED") {
		procEv.LifecycleState = capabilities.ProcessLifecycleVerified
		return fmt.Sprintf("Closed and verified application %q (%s).", appName, name), procEv, bnd, nil
	}
	procEv.LifecycleState = capabilities.ProcessLifecycleUnknown
	return trimmed, procEv, bnd, fmt.Errorf("close_app %q exited without verification marker", appName)
}

// desktopProcessName resolves an exact normalized application alias to its Windows process name.
func desktopProcessName(appName string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(appName)) {
	case "chrome", "google chrome", "chrome.exe":
		return "chrome", true
	case "edge", "microsoft edge", "msedge", "msedge.exe":
		return "msedge", true
	case "firefox", "mozilla firefox", "firefox.exe":
		return "firefox", true
	case "vscode", "vs code", "visual studio code", "code", "code.exe":
		return "Code", true
	case "notepad", "notepad.exe":
		return "notepad", true
	case "notepad++", "notepad++.exe":
		return "notepad++", true
	case "calculator", "calc", "calc.exe":
		return "Calculator", true
	default:
		return "", false
	}
}

func firstExistingFile(paths []string) string {
	for _, c := range paths {
		if strings.TrimSpace(c) == "" {
			continue
		}
		if info, err := os.Stat(c); err == nil && !info.IsDir() {
			return c
		}
	}
	return ""
}

// resolveDesktopLaunchTarget resolves an application by:
// 1. Validated absolute executable path,
// 2. Exact normalized alias table (never arbitrary substring matching),
// 3. Exact executable lookup via exec.LookPath.
func resolveDesktopLaunchTarget(appName string) (string, error) {
	trimmed := strings.TrimSpace(appName)
	if trimmed == "" {
		return "", fmt.Errorf("APPLICATION_NOT_FOUND: empty application name")
	}
	if filepath.IsAbs(trimmed) {
		info, err := os.Stat(trimmed)
		if err != nil || info.IsDir() {
			return "", fmt.Errorf("APPLICATION_NOT_FOUND: executable path %q does not exist", trimmed)
		}
		return trimmed, nil
	}
	lower := strings.ToLower(trimmed)
	type aliasSpec struct {
		paths    []string
		fallback string
	}
	exactAliases := map[string]aliasSpec{
		"ultraviewer":        {paths: []string{`C:\Program Files (x86)\UltraViewer\UltraViewer_Desktop.exe`, `C:\Program Files\UltraViewer\UltraViewer_Desktop.exe`}, fallback: "UltraViewer_Desktop.exe"},
		"ultra viewer":       {paths: []string{`C:\Program Files (x86)\UltraViewer\UltraViewer_Desktop.exe`, `C:\Program Files\UltraViewer\UltraViewer_Desktop.exe`}, fallback: "UltraViewer_Desktop.exe"},
		"teamviewer":         {paths: []string{`C:\Program Files\TeamViewer\TeamViewer.exe`, `C:\Program Files (x86)\TeamViewer\TeamViewer.exe`}, fallback: "TeamViewer.exe"},
		"team viewer":        {paths: []string{`C:\Program Files\TeamViewer\TeamViewer.exe`, `C:\Program Files (x86)\TeamViewer\TeamViewer.exe`}, fallback: "TeamViewer.exe"},
		"chrome":             {paths: []string{`C:\Program Files\Google\Chrome\Application\chrome.exe`, `C:\Program Files (x86)\Google\Chrome\Application\chrome.exe`, filepath.Join(os.Getenv("LOCALAPPDATA"), "Google", "Chrome", "Application", "chrome.exe")}, fallback: "chrome.exe"},
		"google chrome":      {paths: []string{`C:\Program Files\Google\Chrome\Application\chrome.exe`, `C:\Program Files (x86)\Google\Chrome\Application\chrome.exe`, filepath.Join(os.Getenv("LOCALAPPDATA"), "Google", "Chrome", "Application", "chrome.exe")}, fallback: "chrome.exe"},
		"chrome.exe":         {paths: []string{`C:\Program Files\Google\Chrome\Application\chrome.exe`, `C:\Program Files (x86)\Google\Chrome\Application\chrome.exe`, filepath.Join(os.Getenv("LOCALAPPDATA"), "Google", "Chrome", "Application", "chrome.exe")}, fallback: "chrome.exe"},
		"edge":               {paths: []string{`C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe`, `C:\Program Files\Microsoft\Edge\Application\msedge.exe`}, fallback: "msedge.exe"},
		"microsoft edge":     {paths: []string{`C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe`, `C:\Program Files\Microsoft\Edge\Application\msedge.exe`}, fallback: "msedge.exe"},
		"msedge.exe":         {paths: []string{`C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe`, `C:\Program Files\Microsoft\Edge\Application\msedge.exe`}, fallback: "msedge.exe"},
		"firefox":            {paths: []string{`C:\Program Files\Mozilla Firefox\firefox.exe`, `C:\Program Files (x86)\Mozilla Firefox\firefox.exe`}, fallback: "firefox.exe"},
		"mozilla firefox":    {paths: []string{`C:\Program Files\Mozilla Firefox\firefox.exe`, `C:\Program Files (x86)\Mozilla Firefox\firefox.exe`}, fallback: "firefox.exe"},
		"notepad":            {fallback: "notepad.exe"},
		"notepad.exe":        {fallback: "notepad.exe"},
		"notepad++":          {paths: []string{`C:\Program Files\Notepad++\notepad++.exe`, `C:\Program Files (x86)\Notepad++\notepad++.exe`}, fallback: "notepad++.exe"},
		"calc":               {fallback: "calc.exe"},
		"calculator":         {fallback: "calc.exe"},
		"calc.exe":           {fallback: "calc.exe"},
		"code":               {fallback: "code"},
		"vscode":             {fallback: "code"},
		"vs code":            {fallback: "code"},
		"visual studio code": {fallback: "code"},
		"explorer":           {fallback: "explorer.exe"},
		"file explorer":      {fallback: "explorer.exe"},
		"explorer.exe":       {fallback: "explorer.exe"},
	}
	if spec, ok := exactAliases[lower]; ok {
		if existing := firstExistingFile(spec.paths); existing != "" {
			return existing, nil
		}
		if resolved, err := exec.LookPath(spec.fallback); err == nil {
			return resolved, nil
		}
		return "", fmt.Errorf("APPLICATION_NOT_FOUND: %q (%s) is not installed or not in PATH", trimmed, spec.fallback)
	}
	// Reject ambiguous or unknown names unless an exact executable exists on PATH.
	if resolved, err := exec.LookPath(trimmed); err == nil {
		return resolved, nil
	}
	return "", fmt.Errorf("APPLICATION_NOT_FOUND: no exact installed application matches %q (provide an exact executable path or known application alias)", trimmed)
}

func launchDesktopApp(ctx context.Context, appName string) (string, error) {
	out, _, _, err := launchDesktopAppObserved(ctx, "", appName)
	return out, err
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
	targetExe, err := resolveDesktopLaunchTarget(appName)
	if err != nil {
		boundary.PreLaunchBlocked = true
		boundary.Enforced = true
		return "", ev, boundary, err
	}
	ev.Command = "desktop_control:launch_app:" + filepath.Base(targetExe)

	cmd := exec.Command(targetExe)
	capabilities.HideWindow(cmd)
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

// [listDesktopApps] Tác dụng: Liệt kê danh sách desktop apps.
func listDesktopApps(ctx context.Context) (string, error) {
	out, _, _, err := listDesktopAppsObserved(ctx, "")
	return out, err
}

func listDesktopAppsObserved(ctx context.Context, workDir string) (string, capabilities.ProcessEvidence, capabilities.ExecutionBoundaryEvidence, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	psScript := `Get-Process | Where-Object { $_.MainWindowTitle -ne "" } | Select-Object ProcessName, Id, MainWindowTitle | Format-Table -AutoSize | Out-String`
	out, procEv, bnd, err := runManagedDesktopProcess(ctx, workDir, "desktop_control:list_apps", "powershell", "-NoProfile", "-NonInteractive", "-Command", psScript)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return "", procEv, bnd, err
		}
		return "", procEv, bnd, fmt.Errorf("không thể lấy danh sách ứng dụng: %w", err)
	}
	procEv.LifecycleState = capabilities.ProcessLifecycleVerified
	res := strings.TrimSpace(out)
	if res == "" {
		return "Không tìm thấy cửa sổ ứng dụng người dùng nào đang mở.", procEv, bnd, nil
	}
	return fmt.Sprintf("Các ứng dụng đang mở trên màn hình:\n%s", res), procEv, bnd, nil
}

var youtubeURLPattern = regexp.MustCompile(`https?://(?:www\.|m\.)?(?:youtube\.com/[^\s"'` + "`" + `)]+|youtu\.be/[^\s"'` + "`" + `)]+)`)

// [runDesktopCommand] Tác dụng: Chạy luồng xử lý desktop lệnh thực thi có ranh giới an toàn.
func runDesktopCommand(ctx context.Context, cmdStr string) (string, error) {
	out, _, _, err := runDesktopCommandObserved(ctx, "", cmdStr)
	return out, err
}

func runDesktopCommandObserved(ctx context.Context, workDir, cmdStr string) (string, capabilities.ProcessEvidence, capabilities.ExecutionBoundaryEvidence, error) {
	if err := validateDesktopCommandBoundary(cmdStr); err != nil {
		return "", capabilities.ProcessEvidence{
			LifecycleState: capabilities.ProcessLifecycleUnknown,
			Done:           false,
			Canceled:       false,
			ExitCode:       nil,
			WorkDir:        workDir,
			Command:        "desktop_control:run_desktop_command:blocked",
		}, capabilities.ExecutionBoundaryEvidence{
			Enforced:         true,
			PreLaunchBlocked: true,
			Kind:             "desktop_powershell_boundary",
		}, err
	}

	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	var notes []string
	for _, match := range youtubeURLPattern.FindAllString(cmdStr, -1) {
		resolved, title, err := web.ResolveYouTubeURL(ctx, match)
		if err != nil {
			return "", capabilities.ProcessEvidence{
				LifecycleState: capabilities.ProcessLifecycleUnknown,
				WorkDir:        workDir,
				Command:        "desktop_control:run_desktop_command",
			}, capabilities.ExecutionBoundaryEvidence{Enforced: true, PreLaunchBlocked: true, Kind: "desktop_youtube_resolve"}, err
		}
		if resolved != "" && resolved != match {
			cmdStr = strings.ReplaceAll(cmdStr, match, resolved)
		}
		if title != "" {
			notes = append(notes, fmt.Sprintf("Đã mở video YouTube hợp lệ: %q (%s)", title, resolved))
		}
	}

	out, procEv, bnd, err := runManagedDesktopProcess(ctx, workDir, "desktop_control:run_desktop_command", "powershell", "-NoProfile", "-NonInteractive", "-Command", "$ErrorActionPreference='Stop'; "+cmdStr)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return out, procEv, bnd, err
		}
		return out, procEv, bnd, fmt.Errorf("lệnh desktop thất bại: %w (%s)", err, strings.TrimSpace(out))
	}
	if len(notes) > 0 {
		return strings.TrimSpace(out + "\n" + strings.Join(notes, "\n")), procEv, bnd, nil
	}
	return out, procEv, bnd, nil
}
