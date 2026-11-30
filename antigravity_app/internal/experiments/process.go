package experiments

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"ttgide/internal/capabilities"
	terminal "ttgide/internal/capabilities/tools/terminal"
)

func envList(values map[string]string) []string {
	keys := []string{}
	for k := range values {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := []string{}
	for _, k := range keys {
		out = append(out, k+"="+values[k])
	}
	return out
}
func digestFile(path string) (string, error) { return capabilities.FileVersion(path) }

// Reuse terminal's task/cancellation/output/admission owner. No second executor.
func managed(ctx context.Context, workspace, cwd string, argv []string, environment map[string]string, limit int64, started ...func(string)) (ProcessReceipt, string, error) {
	r := ProcessReceipt{Argv: append([]string(nil), argv...), Directory: cwd, EnvironmentDigest: capabilities.ExecutionDigest(environment)}
	ctx, err := capabilities.WithManagedProcess(ctx, argv, envList(environment), cwd)
	if err != nil {
		return r, "", err
	}
	ctx, capture := terminal.CaptureManagedTask(ctx)
	observerDone := make(chan struct{})
	observerStopped := make(chan struct{})
	if len(started) > 0 && started[0] != nil {
		go func() {
			defer close(observerStopped)
			select {
			case <-capture.Started():
				task := capture.Task()
				id, _, _, _, _, _ := task.GetSummary(0)
				started[0](id)
			case <-observerDone:
			}
		}()
	} else {
		close(observerStopped)
	}
	ctx = capabilities.WithExecutionProfile(ctx, "experiment-process", "experiment")
	ctx, evSink := capabilities.WithToolEvidenceSink(ctx)
	m := capabilities.NewManager()
	terminal.RegisterRunCommandTool(m, workspace)
	_, runErr := m.ExecuteUserAction(ctx, "run_command", map[string]any{"command": fmt.Sprintf("%q", argv), "cwd": cwd, "wait_ms": float64(120000), "_session_id": "experiment"})
	close(observerDone)
	<-observerStopped
	if ev := evSink.Snapshot(); ev.Boundary != nil {
		cp := *ev.Boundary
		r.Boundary = &cp
	}
	if runErr != nil {
		r.Error = runErr.Error()
	}
	task := capture.Task()
	if task == nil {
		return r, "", runErr
	}
	id, _, exit, done, _, out := task.GetSummary(int(limit + 1))
	r.TaskID = id
	r.Done = done
	r.Canceled = task.WasCanceled()
	_, truncated, size := task.OutputSpill()
	r.OutputBytes = size
	r.Truncated = truncated || size > limit
	if done {
		r.ExitCode = &exit
	}
	// Inspect the actual cmd owned by the managed task, not echoed tool text.
	r.Argv = append([]string(nil), task.Cmd.Args...)
	r.Directory = task.Cmd.Dir
	actualEnv := map[string]string{}
	for _, v := range task.Cmd.Env {
		if at := strings.IndexByte(v, '='); at > 0 {
			actualEnv[v[:at]] = v[at+1:]
		}
	}
	r.EnvironmentDigest = capabilities.ExecutionDigest(actualEnv)
	return r, out, runErr
}
func bootstrapEnvironment() map[string]string {
	values := map[string]string{}
	for _, key := range []string{"PATH", "SystemRoot", "WINDIR", "TEMP", "TMP", "USERPROFILE", "HOME", "APPDATA", "LOCALAPPDATA", "GOPATH", "GOCACHE", "GOMODCACHE"} {
		if v := os.Getenv(key); v != "" {
			values[key] = v
		}
	}
	values["GOPROXY"] = "off"
	values["GOSUMDB"] = "off"
	values["GOWORK"] = "off"
	values["GOTOOLCHAIN"] = "local"
	values["GOENV"] = "off"
	values["GOFLAGS"] = ""
	values["GOMAXPROCS"] = "2"
	values["CGO_ENABLED"] = "0"
	return values
}

var toolchainProbeLocks sync.Map

type cachedToolchainMeta struct {
	goPath    string
	size      int64
	modTime   int64
	goHash    string
	goVersion string
	goEnv     map[string]string
}

var (
	hostToolchainMu    sync.Mutex
	hostToolchainCache *cachedToolchainMeta
)

func (m *Manager) initializeToolchain(ctx context.Context) error {
	value, _ := toolchainProbeLocks.LoadOrStore(capabilities.CanonicalFileTarget(m.root), &sync.Mutex{})
	probeLock := value.(*sync.Mutex)
	probeLock.Lock()
	defer probeLock.Unlock()
	goPath, err := exec.LookPath("go")
	if err != nil {
		return err
	}
	goPath, err = filepath.Abs(goPath)
	if err != nil {
		return err
	}
	st, statErr := os.Stat(goPath)
	m.goPath = goPath
	m.env = bootstrapEnvironment()

	hostToolchainMu.Lock()
	cached := hostToolchainCache
	hostToolchainMu.Unlock()

	if statErr == nil && cached != nil && cached.goPath == goPath && cached.size == st.Size() && cached.modTime == st.ModTime().UnixNano() {
		m.goHash = cached.goHash
		m.goVersion = cached.goVersion
		for key, v := range cached.goEnv {
			m.env[key] = v
		}
	} else {
		m.goHash, err = digestFile(goPath)
		if err != nil {
			return err
		}
		r, out, err := managed(ctx, m.root, m.root, []string{goPath, "version"}, m.env, 64<<10)
		if err != nil || r.ExitCode == nil || *r.ExitCode != 0 {
			return fmt.Errorf("toolchain probe failed: %v", err)
		}
		m.goVersion = strings.TrimSpace(out)
		r, out, err = managed(ctx, m.root, m.root, []string{goPath, "env", "-json", "GOPATH", "GOCACHE", "GOMODCACHE"}, m.env, 64<<10)
		if err != nil || r.ExitCode == nil || *r.ExitCode != 0 {
			return fmt.Errorf("toolchain cache probe failed: %v", err)
		}
		var cache map[string]string
		if err = json.Unmarshal([]byte(out), &cache); err != nil {
			return err
		}
		for key, v := range cache {
			m.env[key] = v
		}
		if statErr == nil {
			envCopy := map[string]string{}
			for k, v := range cache {
				envCopy[k] = v
			}
			hostToolchainMu.Lock()
			hostToolchainCache = &cachedToolchainMeta{
				goPath:    goPath,
				size:      st.Size(),
				modTime:   st.ModTime().UnixNano(),
				goHash:    m.goHash,
				goVersion: m.goVersion,
				goEnv:     envCopy,
			}
			hostToolchainMu.Unlock()
		}
	}
	profile := filepath.Join(m.root, "profile")
	for _, dir := range []string{"roaming", "local", "tmp"} {
		if err = os.MkdirAll(filepath.Join(profile, dir), 0700); err != nil {
			return err
		}
	}
	m.env["USERPROFILE"] = profile
	m.env["HOME"] = profile
	m.env["APPDATA"] = filepath.Join(profile, "roaming")
	m.env["LOCALAPPDATA"] = filepath.Join(profile, "local")
	m.env["TEMP"] = filepath.Join(profile, "tmp")
	m.env["TMP"] = filepath.Join(profile, "tmp")
	return nil
}
