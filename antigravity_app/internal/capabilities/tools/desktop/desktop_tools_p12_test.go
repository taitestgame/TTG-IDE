package desktop

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"ttgide/internal/capabilities"
)

func TestDesktopControlOnlyAllowsOpeningApps(t *testing.T) {
	manager := capabilities.NewManager()
	RegisterDesktopTools(manager, t.TempDir())
	for _, action := range []string{"close_app", "run_desktop_command", "screenshot", "list_apps"} {
		t.Run(action, func(t *testing.T) {
			ctx, evidence := capabilities.WithToolEvidenceSink(t.Context())
			_, err := manager.Execute(ctx, "desktop_control", map[string]any{"action": action, "app_name": "fixture"})
			if err == nil || evidence.Snapshot().Process != nil {
				t.Fatalf("unavailable action reached execution: %s, %v", action, err)
			}
		})
	}
}

func TestDesktopLaunchTargetUsesCurrentAbsolutePath(t *testing.T) {
	name := "ttg-desktop-resolver-fixture"
	directory := t.TempDir()
	t.Chdir(directory)
	executable := filepath.Join(directory, name+".exe")
	if err := os.WriteFile(executable, nil, 0700); err != nil {
		t.Fatal(err)
	}

	t.Setenv("PATH", ".")
	if target, err := ResolveDesktopLaunchTarget(name); err == nil || target != "" {
		t.Fatalf("resolved an executable from an implicit current directory: %q, %v", target, err)
	}

	t.Setenv("PATH", directory)
	want, err := filepath.EvalSymlinks(executable)
	if err != nil {
		t.Fatal(err)
	}
	if target, err := ResolveDesktopLaunchTarget(name); err != nil || target != want {
		t.Fatalf("resolve %q = %q, %v; want %q", name, target, err, want)
	}

	secondDirectory := t.TempDir()
	if err := os.WriteFile(filepath.Join(secondDirectory, name+".exe"), nil, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", directory+string(os.PathListSeparator)+secondDirectory)
	if target, err := ResolveDesktopLaunchTarget(name); err == nil || target != "" || !strings.Contains(err.Error(), "APPLICATION_AMBIGUOUS") {
		t.Fatalf("resolved an ambiguous executable: %q, %v", target, err)
	}
}

// TestP1201_InFlightCancelPreventsLateChildEffects proves that in-flight cancellation
// terminates the entire Windows Job Object process tree BEFORE returning so no orphaned
// child process can write late side effects to disk after cancellation.
func TestP1201_InFlightCancelPreventsLateChildEffects(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows Job Object test")
	}
	dir := t.TempDir()
	startedFile := filepath.Join(dir, "started.txt")
	releaseFile := filepath.Join(dir, "release.txt")
	lateFile := filepath.Join(dir, "late_effect.txt")

	// Keep the process in flight until the test explicitly releases the write.
	psScript := `$ErrorActionPreference='Stop'; ` +
		`Set-Content -Path '` + strings.ReplaceAll(startedFile, "'", "''") + `' -Value $PID; ` +
		`while (-not (Test-Path -LiteralPath '` + strings.ReplaceAll(releaseFile, "'", "''") + `')) { Start-Sleep -Milliseconds 30 }; ` +
		`Set-Content -Path '` + strings.ReplaceAll(lateFile, "'", "''") + `' -Value 'LATE_EFFECT_OCCURRED'`

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	type res struct {
		ev       capabilities.ProcessEvidence
		boundary capabilities.ExecutionBoundaryEvidence
		err      error
	}
	doneCh := make(chan res, 1)
	go func() {
		_, ev, bnd, err := runManagedDesktopProcess(ctx, dir, "test_inflight_cancel", "powershell", "-NoProfile", "-NonInteractive", "-Command", psScript)
		doneCh <- res{ev: ev, boundary: bnd, err: err}
	}()

	// Wait until the process has genuinely started in-flight (NOT pre-canceled!).
	startDeadline := time.NewTimer(30 * time.Second)
	defer startDeadline.Stop()
	poll := time.NewTicker(30 * time.Millisecond)
	defer poll.Stop()
	for {
		if _, err := os.Stat(startedFile); err == nil {
			break
		}
		select {
		case r := <-doneCh:
			t.Fatalf("managed desktop process exited before the start marker: evidence=%+v, err=%v", r.ev, r.err)
		case <-startDeadline.C:
			t.Fatal("managed desktop process never wrote its start marker")
		case <-poll.C:
		}
	}

	// Cancel in-flight!
	cancel()
	select {
	case r := <-doneCh:
		if r.err == nil {
			t.Fatalf("expected cancellation error")
		}
		if r.ev.PID <= 0 {
			t.Fatalf("expected real PID > 0 for in-flight process, got %+v", r.ev)
		}
		if !r.ev.Canceled || r.ev.Done || r.ev.ExitCode != nil || r.ev.LifecycleState != capabilities.ProcessLifecycleUnknown {
			t.Fatalf("in-flight canceled ProcessEvidence must be Canceled=true, Done=false, ExitCode=nil, LifecycleState=UNKNOWN; got %+v", r.ev)
		}
		if !r.boundary.JobObjectIsolated || !r.boundary.Enforced {
			t.Fatalf("expected Windows Job Object isolation enforced, got %+v", r.boundary)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("in-flight canceled process did not terminate promptly")
	}

	// A surviving process could now perform its pending write.
	if err := os.WriteFile(releaseFile, nil, 0600); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Second)
	if _, err := os.Stat(lateFile); err == nil {
		t.Fatalf("SECURITY_VIOLATION: canceled desktop process wrote late effect file %s after cancellation!", lateFile)
	}
}

// TestP1201_LaunchDesktopAppObservedLifecycle verifies truthful STARTED/RUNNING/EXITED states
// using real headless helper binaries (zero GUI windows opened).
func TestP1201_LaunchDesktopAppObservedLifecycle(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows launch lifecycle test")
	}
	dir := t.TempDir()

	// 1. Build a headless long-running helper binary (sleeps 10s, exits 0)
	longSrc := filepath.Join(dir, "long_helper.go")
	longExe := filepath.Join(dir, "long_helper.exe")
	_ = os.WriteFile(longSrc, []byte("package main\nimport \"time\"\nfunc main(){ time.Sleep(10*time.Second) }\n"), 0644)
	if out, err := exec.Command("go", "build", "-o", longExe, longSrc).CombinedOutput(); err != nil {
		t.Fatalf("build long_helper.exe: %v (%s)", err, string(out))
	}

	// Launch it via launchDesktopAppObserved -> MUST report RUNNING, PID>0, Done=false, ExitCode=nil!
	_, evRun, _, err := launchDesktopAppObserved(context.Background(), dir, longExe)
	if err != nil {
		t.Fatalf("launchDesktopAppObserved(long): %v", err)
	}
	defer func() {
		if evRun.PID > 0 {
			if p, pErr := os.FindProcess(evRun.PID); pErr == nil {
				_ = p.Kill()
			}
		}
	}()
	if evRun.PID <= 0 {
		t.Fatalf("expected real PID > 0, got %+v", evRun)
	}
	if evRun.LifecycleState != capabilities.ProcessLifecycleRunning {
		t.Fatalf("expected RUNNING lifecycle for active process, got %+v", evRun)
	}
	if evRun.Done || evRun.ExitCode != nil {
		t.Fatalf("SECURITY_VIOLATION: fabricated Done=true or ExitCode on still-running app: %+v", evRun)
	}

	// 2. Build a headless crash helper binary (exits immediately with exit code 7)
	crashSrc := filepath.Join(dir, "crash_helper.go")
	crashExe := filepath.Join(dir, "crash_helper.exe")
	_ = os.WriteFile(crashSrc, []byte("package main\nimport \"os\"\nfunc main(){ os.Exit(7) }\n"), 0644)
	if out, err := exec.Command("go", "build", "-o", crashExe, crashSrc).CombinedOutput(); err != nil {
		t.Fatalf("build crash_helper.exe: %v (%s)", err, string(out))
	}
	// Confirm the real process exited before asking the same production observer
	// to sample it. On a loaded host the process may still be starting at 150 ms.
	cmd := exec.Command(crashExe)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done, err := desktopProcessSignaled(cmd.Process, 5000)
	if err != nil || !done {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		t.Fatalf("crash fixture did not exit: signaled=%v err=%v", done, err)
	}
	started := capabilities.ProcessEvidence{PID: cmd.Process.Pid, LifecycleState: capabilities.ProcessLifecycleStarted}
	_, evCrash, _, crashErr := observeStartedDesktopApp(context.Background(), cmd, crashExe, crashExe, started, capabilities.ExecutionBoundaryEvidence{})
	if crashErr == nil {
		t.Fatalf("expected error when launched process crashes immediately")
	}
	if evCrash.PID <= 0 || !evCrash.Done || evCrash.LifecycleState != capabilities.ProcessLifecycleExited || evCrash.ExitCode == nil || *evCrash.ExitCode != 7 {
		t.Fatalf("expected EXITED with real PID and ExitCode=7, got %+v", evCrash)
	}
}
