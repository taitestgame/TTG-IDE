// ============================================================================
// TỆP: internal/agent/kernel.go
// MỤC ĐÍCH: Hộp cát thực thi mã Go/Python (Code Execution Kernel) kết nối trực
//           tiếp với hệ thống công cụ của TTG OmniCore qua giao thức RPC.
// ============================================================================

package agent

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/traefik/yaegi/interp"
	"github.com/traefik/yaegi/stdlib"
	"ttgide/internal/capabilities"
)

// =============================================================================
// GO CODE KERNEL & SANDBOX EXECUTION
// =============================================================================

// -----------------------------------------------------------------------------
// Section: go_code_execution.go
// -----------------------------------------------------------------------------

const (
	maxGoCodeBytes   = 200 * 1024
	maxGoCodeOutput  = 50 * 1024
	maxGoCodeCapture = 2 * 1024 * 1024
	maxGoCodeRPCBody = 1024 * 1024

	goKernelModePure = "pure"
	goKernelModeRPC  = "rpc"
)

// goCodeKernelJobLimits reports host-verified OS process/resource limits applied to a Go kernel child.
type goCodeKernelJobLimits struct {
	JobObjectIsolated  bool
	ProcessMemoryLimit uint64
	ActiveProcessLimit uint32
}

// goCodeKernelBoundaryInfo captures the actual verified boundary state of a running Go kernel process.
type goCodeKernelBoundaryInfo struct {
	Mode                string
	JobObjectIsolated   bool
	ProcessMemoryLimit  uint64
	ActiveProcessLimit  uint32
	SanitizedEnv        bool
	PureStdlibAllowlist bool
	ToolBridgeDisabled  bool
	WorkspaceCanon      string
	WorkspaceGen        uint64
}

var (
	forceKernelJobUnavailableMu sync.RWMutex
	forceKernelJobUnavailable   bool
)

func setForceKernelJobUnavailableForTest(disabled bool) {
	forceKernelJobUnavailableMu.Lock()
	forceKernelJobUnavailable = disabled
	forceKernelJobUnavailableMu.Unlock()
}

func isKernelJobAttachmentForcedUnavailableForTest() bool {
	forceKernelJobUnavailableMu.RLock()
	v := forceKernelJobUnavailable
	forceKernelJobUnavailableMu.RUnlock()
	return v
}

// SetWorkspaceGeneration updates the runtime's workspace generation counter and stops any
// cached Go code kernels bound to an older workspace generation.
func (h *AgentRuntime) SetWorkspaceGeneration(gen uint64) {
	if h == nil {
		return
	}
	h.goKernelsMu.Lock()
	changed := h.workspaceGeneration != gen
	h.workspaceGeneration = gen
	var stale []goCodeKernelEntry
	if changed && len(h.goKernels) > 0 {
		for key, entry := range h.goKernels {
			if entry.workspaceGen != gen {
				stale = append(stale, entry)
				delete(h.goKernels, key)
			}
		}
	}
	h.goKernelsMu.Unlock()
	for _, entry := range stale {
		entry.process.stop()
	}
}

func (h *AgentRuntime) currentWorkspaceGeneration() uint64 {
	if h == nil {
		return 0
	}
	h.goKernelsMu.Lock()
	gen := h.workspaceGeneration
	h.goKernelsMu.Unlock()
	return gen
}

func goCodeKernelPoolKey(sessionID, mode string) string {
	return mode + ":" + strings.TrimSpace(sessionID)
}

var goCodeAllowedTools = map[string]bool{
	"read_file": true, "write_file": true, "edit_file": true,
	"grep_search": true, "search_code": true, "find_files": true,
	"fetch_web_request": true, "search_web": true, "run_command": true,
}

// [goCodeRPCRequest] Cấu trúc dữ liệu (struct) biểu diễn go code rpc request (internal/agent/kernel.go).
type goCodeRPCRequest struct {
	Tool string                 `json:"tool"`
	Args map[string]interface{} `json:"args"`
}

// [goCodeRPCResponse] Cấu trúc dữ liệu (struct) biểu diễn go code rpc response (internal/agent/kernel.go).
type goCodeRPCResponse struct {
	Result  string `json:"result"`
	IsError bool   `json:"isError,omitempty"`
}

// [goCodeRPCResult] Cấu trúc dữ liệu (struct) biểu diễn go code rpc result (internal/agent/kernel.go).
type goCodeRPCResult struct {
	Name    string `json:"name"`
	Result  string `json:"result,omitempty"`
	IsError bool   `json:"isError,omitempty"`
}

// [goCodeExecutionSummary] Cấu trúc dữ liệu (struct) biểu diễn go code execution summary (internal/agent/kernel.go).
type goCodeExecutionSummary struct {
	Output               string            `json:"output"`
	OutputSpillPath      string            `json:"output_spill_path,omitempty"`
	OutputSpillTruncated bool              `json:"output_spill_truncated,omitempty"`
	StateReset           bool              `json:"state_reset"`
	ToolCalls            []goCodeRPCResult `json:"tool_calls,omitempty"`
	CallCount            int               `json:"call_count"`
	CallLimit            int               `json:"call_limit"`
}

// [goCodeCappedBuffer] Cấu trúc dữ liệu (struct) biểu diễn go code capped buffer (internal/agent/kernel.go).
type goCodeCappedBuffer struct {
	mu    sync.Mutex
	data  strings.Builder
	limit int
	total int64
}

// [goCodeCappedBuffer.Write] Tác dụng: Ghi dữ liệu write | Gọi tới: Len, Write.
func (b *goCodeCappedBuffer) Write(data []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	written := len(data)
	b.total += int64(len(data))
	remaining := b.limit - b.data.Len()
	if remaining > 0 {
		if len(data) > remaining {
			data = data[:remaining]
		}
		_, _ = b.data.Write(data)
	}
	return written, nil
}

// [goCodeCappedBuffer.snapshot] Tác dụng: Xử lý nghiệp vụ snapshot | Gọi tới: String.
func (b *goCodeCappedBuffer) snapshot() (string, int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.data.String(), b.total
}

// [goCodeCappedBuffer.snapshotText] Tác dụng: Xử lý nghiệp vụ snapshot text | Gọi tới: b.snapshot.
func (b *goCodeCappedBuffer) snapshotText() string {
	text, _ := b.snapshot()
	return text
}

// ExecuteGoCode evaluates a Go cell in a persistent per-session child process.
// Nested tool RPCs use a fresh per-cell credential and the regular runtime path.
// [AgentRuntime.ExecuteGoCode] Tác dụng: Thực thi tác vụ go code | Gọi tới: h.executeGoCode.
func (h *AgentRuntime) ExecuteGoCode(parent context.Context, sessionID, code string, timeoutSeconds, maxToolCalls int) (string, error) {
	return h.executeGoCode(parent, sessionID, code, timeoutSeconds, maxToolCalls, false)
}

// ExecuteGoCodeWithReset discards the session kernel before running this cell when reset is true.
// [AgentRuntime.ExecuteGoCodeWithReset] Tác dụng: Thực thi tác vụ go code with reset | Gọi tới: h.executeGoCode.
func (h *AgentRuntime) ExecuteGoCodeWithReset(parent context.Context, sessionID, code string, timeoutSeconds, maxToolCalls int, reset bool) (string, error) {
	return h.executeGoCode(parent, sessionID, code, timeoutSeconds, maxToolCalls, reset)
}

// [AgentRuntime.executeGoCode] Tác dụng: Thực thi tác vụ go code | Gọi tới: h.GetPermissionMode, parent.Value, GetWorkspaceRoot, context.WithTimeout, cancel, h.getGoCodeKernel, h.touchGoCodeKernel, net.Listen, rand.Read, listener.Close, hex.EncodeToString, clear, http.HandlerFunc, kernel.eval, h.discardGoCodeKernel, ctx.Err, spillGoCodeOutput, truncateGoCodeOutput, spillErr.Error, json.Marshal.
func (h *AgentRuntime) executeGoCode(parent context.Context, sessionID, code string, timeoutSeconds, maxToolCalls int, reset bool) (string, error) {
	if h.GetPermissionMode() == "plan" {
		return "", fmt.Errorf("Plan Only is active; Go code execution is not permitted")
	}
	if requestedPlanOnly, ok := parent.Value(planOnlyContextKey{}).(bool); ok && requestedPlanOnly {
		return "", fmt.Errorf("Plan Only is active; Go code execution is not permitted")
	}
	if strings.TrimSpace(sessionID) == "" {
		return "", fmt.Errorf("execute_code requires a session ID")
	}
	if h.contextEngine == nil || strings.TrimSpace(h.contextEngine.GetWorkspaceRoot()) == "" {
		return "", fmt.Errorf("execute_code requires an open workspace")
	}
	if h.capManager == nil || h.executor == nil {
		return "", fmt.Errorf("tool execution is unavailable")
	}
	if strings.TrimSpace(code) == "" || len(code) > maxGoCodeBytes {
		return "", fmt.Errorf("code must contain between 1 and %d bytes", maxGoCodeBytes)
	}
	if timeoutSeconds <= 0 || timeoutSeconds > 300 {
		timeoutSeconds = 300
	}
	if maxToolCalls < 0 {
		if activeSc, hasSc := parent.Value(actionScopeContextKey{}).(ActionScope); hasSc && activeSc.Enforced && !activeSc.HasCapability(CapProjectWrite) && !activeSc.HasCapability(CapCommandExec) {
			maxToolCalls = 0
		} else {
			maxToolCalls = 50
		}
	} else if maxToolCalls > 50 {
		maxToolCalls = 50
	}
	pureComputation := maxToolCalls == 0
	if pureComputation && capabilities.HasDisallowedPureGoConstruct(code) {
		return "", fmt.Errorf("ACTION_OUT_OF_SCOPE: pure-computation execute_code (max_tool_calls=0) prohibits Tool(...) RPC, background goroutines, and non-allowlisted imports")
	}
	if pureComputation && capabilities.StripLeadingGoPackageClause(code) != code {
		reset = true
	}
	mode := goKernelModeRPC
	if pureComputation {
		mode = goKernelModePure
	}
	workspace := h.contextEngine.GetWorkspaceRoot()
	workspaceCanon := capabilities.CanonicalFileTarget(workspace)
	workspaceGen := h.currentWorkspaceGeneration()
	poolKey := goCodeKernelPoolKey(sessionID, mode)
	ctx, cancel := context.WithTimeout(parent, time.Duration(timeoutSeconds)*time.Second)
	defer cancel()

	kernel, err := h.getGoCodeKernel(sessionID, workspace, workspaceGen, mode, reset)
	if err != nil {
		return "", err
	}
	defer h.touchGoCodeKernel(poolKey, kernel)

	recordKernelEvidence := func(exitCode *int, done, canceled, childPureVerified bool, cellRPCURL, cellToken string) {
		procCmd := "yaegi_go_kernel_rpc_cell"
		if pureComputation {
			procCmd = "yaegi_go_kernel_pure_cell"
		}
		bInfo := kernel.boundarySnapshot()
		jobIsolated := bInfo.JobObjectIsolated && kernel.hasActiveJob()
		sanitizedEnv := bInfo.SanitizedEnv
		workspaceMatched := bInfo.WorkspaceCanon != "" && bInfo.WorkspaceCanon == workspaceCanon && bInfo.WorkspaceGen == workspaceGen
		pureClosure := pureComputation &&
			bInfo.Mode == goKernelModePure &&
			bInfo.PureStdlibAllowlist &&
			bInfo.ToolBridgeDisabled &&
			cellRPCURL == "" &&
			cellToken == "" &&
			childPureVerified
		enforced := pureClosure && jobIsolated && sanitizedEnv && workspaceMatched
		externalBlocked := enforced
		kind := "yaegi_rpc_kernel_unbounded"
		switch {
		case enforced:
			kind = "yaegi_pure_computation_job_sandbox"
		case pureClosure && !jobIsolated:
			kind = "yaegi_pure_computation_partial_no_os_job_object"
		case pureComputation:
			kind = "yaegi_pure_computation_unverified"
		case jobIsolated:
			kind = "yaegi_rpc_kernel_partial"
		}
		boundary := &capabilities.ExecutionBoundaryEvidence{
			Enforced:               enforced,
			Kind:                   kind,
			LowIntegrityToken:      false,
			JobObjectIsolated:      jobIsolated,
			SanitizedEnv:           sanitizedEnv,
			PureGoImportClosure:    pureClosure,
			ExternalEffectsBlocked: externalBlocked,
		}
		capabilities.RecordToolEvidence(parent, capabilities.ToolEvidence{
			WorkspaceRoot: workspace,
			Process: &capabilities.ProcessEvidence{
				Command:  procCmd,
				WorkDir:  workspace,
				ExitCode: exitCode,
				Done:     done,
				Canceled: canceled,
			},
			Boundary: boundary,
		})
	}

	cellBytes := make([]byte, 16)
	if _, err := rand.Read(cellBytes); err != nil {
		return "", fmt.Errorf("create Go code cell ID: %w", err)
	}
	cellID := hex.EncodeToString(cellBytes)
	defer clear(cellBytes)

	var callsMu sync.Mutex
	var dispatchMu sync.Mutex
	calls := 0
	var failures []string
	var toolCalls []goCodeRPCResult
	rpcURL := ""
	token := ""
	if !pureComputation {
		listener, listenErr := net.Listen("tcp", "127.0.0.1:0")
		if listenErr != nil {
			return "", fmt.Errorf("start local tool RPC: %w", listenErr)
		}
		tokenBytes := make([]byte, 32)
		if _, randErr := rand.Read(tokenBytes); randErr != nil {
			_ = listener.Close()
			return "", fmt.Errorf("create local RPC credential: %w", randErr)
		}
		token = hex.EncodeToString(tokenBytes)
		defer clear(tokenBytes)

		handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/call" || r.Method != http.MethodPost {
				http.Error(w, "not found", http.StatusNotFound)
				return
			}
			provided := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			if len(provided) != len(token) || subtle.ConstantTimeCompare([]byte(provided), []byte(token)) != 1 {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, maxGoCodeRPCBody)
			var request goCodeRPCRequest
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				http.Error(w, "invalid tool request", http.StatusBadRequest)
				return
			}
			canonical := h.capManager.CanonicalToolName(request.Tool)
			if !goCodeAllowedTools[canonical] {
				http.Error(w, "tool is not available inside execute_code", http.StatusForbidden)
				return
			}
			if request.Args == nil {
				request.Args = make(map[string]interface{})
			}
			if canonical == "run_command" {
				for _, key := range []string{"background", "pty", "notify", "notify_on_complete", "watch_patterns", "heartbeat", "persist_on_release"} {
					delete(request.Args, key)
				}
			}
			dispatchMu.Lock()
			defer dispatchMu.Unlock()
			callsMu.Lock()
			if calls >= maxToolCalls {
				callsMu.Unlock()
				http.Error(w, fmt.Sprintf("execute_code tool-call limit reached (%d)", maxToolCalls), http.StatusTooManyRequests)
				return
			}
			calls++
			callsMu.Unlock()

			encoded, callErr := h.CallTools(ctx, sessionID, []map[string]interface{}{{"name": canonical, "arguments": request.Args}})
			response := goCodeRPCResponse{}
			if callErr != nil {
				response.Result, response.IsError = callErr.Error(), true
			} else {
				var results []goCodeRPCResult
				if err := json.Unmarshal([]byte(encoded), &results); err != nil || len(results) == 0 {
					response.Result, response.IsError = "tool runtime returned an invalid response", true
				} else {
					response.Result, response.IsError = results[0].Result, results[0].IsError
				}
			}
			callsMu.Lock()
			if response.IsError && len(failures) < 8 {
				failures = append(failures, canonical+": "+compactText(response.Result, 300))
			}
			recorded := goCodeRPCResult{Name: canonical, IsError: response.IsError}
			if response.IsError {
				recorded.Result = compactText(response.Result, 300)
			}
			toolCalls = append(toolCalls, recorded)
			callsMu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(response)
		})
		server := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second}
		go func() { _ = server.Serve(listener) }()
		defer func() {
			shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), time.Second)
			defer shutdownCancel()
			_ = server.Shutdown(shutdownCtx)
		}()
		rpcURL = "http://" + listener.Addr().String()
	}

	response, err := kernel.eval(ctx, goKernelRequest{
		ID: cellID, Code: code, RPCURL: rpcURL, RPCToken: token, TimeoutSeconds: timeoutSeconds,
	})
	if err != nil {
		h.discardGoCodeKernel(poolKey, kernel)
		failCode := 1
		recordKernelEvidence(&failCode, ctx.Err() == nil, ctx.Err() != nil, false, rpcURL, token)
		if ctx.Err() != nil {
			return "", fmt.Errorf("execute_code timed out or was cancelled after %d seconds: %w", timeoutSeconds, ctx.Err())
		}
		return "", err
	}
	if response.Error != "" && ctx.Err() != nil {
		h.discardGoCodeKernel(poolKey, kernel)
		failCode := 1
		recordKernelEvidence(&failCode, false, true, response.PureModeVerified, rpcURL, token)
		return "", fmt.Errorf("execute_code timed out or was cancelled after %d seconds: %w", timeoutSeconds, ctx.Err())
	}
	output := response.Output
	spillPath := ""
	if len(output) > maxGoCodeOutput || response.OutputTruncated {
		if pureComputation {
			output = truncateGoCodeOutput(output, maxGoCodeOutput) + fmt.Sprintf("\n[Output shortened to %d bytes in memory under pure-computation sandbox]", maxGoCodeOutput)
		} else {
			var spillErr error
			spillPath, spillErr = spillGoCodeOutput(workspace, output, response.OutputTruncated)
			if spillErr != nil {
				output = truncateGoCodeOutput(output, maxGoCodeOutput) + "\n[Could not save full output for paging: " + spillErr.Error() + "]"
			} else {
				output = truncateGoCodeOutput(output, maxGoCodeOutput)
				output += fmt.Sprintf("\n[Output shortened to %d bytes; captured output is at %s. Read it with read_file using offset/limit instead of rerunning the cell.", maxGoCodeOutput, spillPath)
				if response.OutputTruncated {
					output += " Spill capped at 2 MiB."
				}
				output += "]"
			}
		}
	}
	if len(failures) > 0 {
		output += "\nTool call errors (the script must check returned errors):\n- " + strings.Join(failures, "\n- ")
	}
	summary := goCodeExecutionSummary{Output: output, OutputSpillPath: spillPath, OutputSpillTruncated: response.OutputTruncated, StateReset: reset, ToolCalls: toolCalls, CallCount: calls, CallLimit: maxToolCalls}
	encodedSummary, _ := json.Marshal(summary)
	if response.Error != "" {
		failCode := 1
		recordKernelEvidence(&failCode, true, false, response.PureModeVerified, rpcURL, token)
		return string(encodedSummary), fmt.Errorf("execute_code Go cell failed: %s", response.Error)
	}
	okCode := 0
	recordKernelEvidence(&okCode, true, false, response.PureModeVerified, rpcURL, token)
	return string(encodedSummary), nil
}

// [truncateGoCodeOutput] Tác dụng: Xử lý nghiệp vụ truncate go code output | Gọi tới: utf8.RuneStart.
func truncateGoCodeOutput(output string, maxBytes int) string {
	if len(output) <= maxBytes {
		return output
	}
	head := maxBytes * 2 / 5
	for head > 0 && !utf8.RuneStart(output[head]) {
		head--
	}
	start := len(output) - (maxBytes - head)
	for start < len(output) && !utf8.RuneStart(output[start]) {
		start++
	}
	return output[:head] + "\n[… middle omitted …]\n" + output[start:]
}

// [spillGoCodeOutput] Tác dụng: Xử lý nghiệp vụ spill go code output | Gọi tới: filepath.Abs, os.MkdirAll, filepath.EvalSymlinks, filepath.Rel, os.CreateTemp, file.Name, file.Chmod, file.Close, os.Remove, file.WriteString, filepath.ToSlash.
func spillGoCodeOutput(workspace, output string, capped bool) (string, error) {
	root, err := filepath.Abs(workspace)
	if err != nil {
		return "", err
	}
	dir := filepath.Join(root, ".ttgide", "execute-output")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(root, resolved)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("output directory resolves outside the workspace")
	}
	file, err := os.CreateTemp(resolved, "cell-*.txt")
	if err != nil {
		return "", err
	}
	path := file.Name()
	if err := file.Chmod(0600); err != nil {
		_ = file.Close()
		_ = os.Remove(path)
		return "", err
	}
	_, writeErr := file.WriteString(output)
	if writeErr == nil && capped {
		_, writeErr = file.WriteString("\n[… output capture capped at 2 MiB …]\n")
	}
	closeErr := file.Close()
	if writeErr != nil {
		_ = os.Remove(path)
		return "", writeErr
	}
	if closeErr != nil {
		_ = os.Remove(path)
		return "", closeErr
	}
	relPath, err := filepath.Rel(root, path)
	if err != nil {
		return "", err
	}
	return filepath.ToSlash(relPath), nil
}

// [goCodeEnvironment] Tác dụng: Xử lý nghiệp vụ go code environment | Gọi tới: os.Environ.
func goCodeEnvironment(rpcURL, token string) []string {
	allowed := map[string]bool{
		"PATH": true, "PATHEXT": true, "SYSTEMROOT": true, "WINDIR": true,
		"TEMP": true, "TMP": true, "USERPROFILE": true, "HOME": true,
		"APPDATA": true, "LOCALAPPDATA": true,
		"GOPATH": true, "GOMODCACHE": true, "GOCACHE": true,
		"GOTOOLCHAIN": true, "GOFLAGS": true, "CGO_ENABLED": true,
		"GOOS": true, "GOARCH": true, "GOEXPERIMENT": true,
	}
	var env []string
	for _, entry := range os.Environ() {
		key, _, ok := strings.Cut(entry, "=")
		if ok && allowed[strings.ToUpper(key)] {
			env = append(env, entry)
		}
	}
	if rpcURL != "" {
		env = append(env, "TTGIDE_CODE_RPC_URL="+rpcURL)
	}
	if token != "" {
		env = append(env, "TTGIDE_CODE_RPC_TOKEN="+token)
	}
	return env
}

// -----------------------------------------------------------------------------
// Section: go_code_kernel.go
// -----------------------------------------------------------------------------

// [goKernelRequest] Cấu trúc dữ liệu (struct) biểu diễn go kernel request (internal/agent/kernel.go).
type goKernelRequest struct {
	ID             string `json:"id"`
	Code           string `json:"code"`
	RPCURL         string `json:"rpc_url"`
	RPCToken       string `json:"rpc_token"`
	TimeoutSeconds int    `json:"timeout_seconds,omitempty"`
}

// [goKernelResponse] Cấu trúc dữ liệu (struct) biểu diễn go kernel response (internal/agent/kernel.go).
type goKernelResponse struct {
	ID               string `json:"id"`
	Output           string `json:"output"`
	OutputTruncated  bool   `json:"output_truncated,omitempty"`
	Error            string `json:"error,omitempty"`
	PureModeVerified bool   `json:"pure_mode_verified,omitempty"`
}

// RunGoCodeKernelChild is the entry point used by the private helper mode of
// the TTG executable. One helper process owns one Yaegi interpreter/session.
// [RunGoCodeKernelChild] Tác dụng: Chạy luồng xử lý go code kernel child | Gọi tới: runGoCodeKernelWithMode.
func RunGoCodeKernelChild() int {
	pureMode := strings.EqualFold(strings.TrimSpace(os.Getenv("TTGIDE_GO_CODE_KERNEL_MODE")), goKernelModePure)
	if err := runGoCodeKernelWithMode(os.Stdin, os.Stdout, pureMode); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

// runGoCodeKernel is split from the executable entry point so the line protocol
// and persistent scope can be exercised without a desktop window.
func runGoCodeKernel(input io.Reader, output io.Writer) error {
	return runGoCodeKernelWithMode(input, output, false)
}

func runGoCodeKernelWithMode(input io.Reader, output io.Writer, pureMode bool) error {
	var cellOutput goKernelOutput
	interpreter := interp.New(interp.Options{Stdout: &cellOutput, Stderr: &cellOutput})
	if pureMode {
		if err := interpreter.Use(pureComputationKernelSymbols()); err != nil {
			return fmt.Errorf("initialize pure Go standard library allowlist: %w", err)
		}
		if _, err := interpreter.Eval(`var __ttgide_cell func()`); err != nil {
			return fmt.Errorf("initialize pure Go cell harness: %w", err)
		}
	} else {
		if err := interpreter.Use(restrictedKernelSymbols()); err != nil {
			return fmt.Errorf("initialize Go standard library: %w", err)
		}
	}
	encoder := json.NewEncoder(output)
	scanner := bufio.NewScanner(input)
	scanner.Buffer(make([]byte, 64*1024), maxGoCodeBytes+16*1024)
	var toolBridge *goKernelToolBridge
	imports := make(map[string]string)
	if !pureMode {
		toolBridge = &goKernelToolBridge{}
		if err := installKernelTool(interpreter, toolBridge); err != nil {
			return fmt.Errorf("initialize tool bridge: %w", err)
		}
	}
	for scanner.Scan() {
		var request goKernelRequest
		if err := json.Unmarshal(scanner.Bytes(), &request); err != nil {
			if err := encoder.Encode(goKernelResponse{Error: "invalid kernel request: " + err.Error(), PureModeVerified: pureMode}); err != nil {
				return err
			}
			continue
		}
		cellOutput.Reset()
		response := goKernelResponse{ID: request.ID, PureModeVerified: pureMode}
		if request.ID == "" || len(request.ID) > 128 || strings.TrimSpace(request.Code) == "" || len(request.Code) > maxGoCodeBytes {
			response.Error = "invalid Go code cell"
		} else if pureMode && (strings.TrimSpace(request.RPCURL) != "" || strings.TrimSpace(request.RPCToken) != "") {
			response.Error = "PURE_MODE_VIOLATION: RPC credentials are prohibited in pure-computation kernel"
		} else if pureMode && capabilities.HasDisallowedPureGoConstruct(request.Code) {
			response.Error = "PURE_MODE_VIOLATION: disallowed import, goroutine, or Tool bridge reference in pure-computation kernel"
		} else {
			cellTimeout := 5 * time.Minute
			if request.TimeoutSeconds > 0 && request.TimeoutSeconds <= 300 {
				cellTimeout = time.Duration(request.TimeoutSeconds) * time.Second
			}
			ctx, cancel := context.WithTimeout(context.Background(), cellTimeout)
			if !pureMode && toolBridge != nil {
				toolBridge.Set(ctx, request)
				if err := bindKernelToolToCell(ctx, interpreter, request.ID); err != nil {
					response.Error = fmt.Sprintf("bind tool bridge to Go code cell: %v", err)
					toolBridge.Clear(request.ID)
					cancel()
					response.Output, response.OutputTruncated = cellOutput.Snapshot()
					if err := encoder.Encode(response); err != nil {
						return err
					}
					continue
				}
			}
			err := evalGoCodeCell(ctx, interpreter, request.ID, request.Code, imports)
			if err != nil {
				response.Error = err.Error()
			}
			if !pureMode && toolBridge != nil {
				toolBridge.Clear(request.ID)
			}
			cancel()
		}
		response.Output, response.OutputTruncated = cellOutput.Snapshot()
		if err := encoder.Encode(response); err != nil {
			return err
		}
	}
	return scanner.Err()
}

// pureComputationKernelSymbols loads strictly the explicit pure-computation Go standard
// library allowlist (capabilities.IsAllowedPureGoImport) with zero host I/O, network,
// env, reflection, runtime, flag, log, unsafe, plugin, or RPC packages.
func pureComputationKernelSymbols() interp.Exports {
	symbols := make(interp.Exports)
	for packageKey, exports := range stdlib.Symbols {
		importPath := packageKey
		if index := strings.LastIndex(packageKey, "/"); index >= 0 {
			importPath = packageKey[:index]
		}
		if !capabilities.IsAllowedPureGoImport(importPath) {
			continue
		}
		symbols[packageKey] = exports
	}
	return symbols
}

// [restrictedKernelSymbols] Tác dụng: Xử lý nghiệp vụ restricted kernel symbols | Gọi tới: restrictedKernelPackage.
func restrictedKernelSymbols() interp.Exports {
	symbols := make(interp.Exports, len(stdlib.Symbols))
	for packageKey, exports := range stdlib.Symbols {
		importPath := packageKey
		if index := strings.LastIndex(packageKey, "/"); index >= 0 {
			importPath = packageKey[:index]
		}
		if restrictedKernelPackage(importPath) {
			continue
		}
		symbols[packageKey] = exports
	}
	return symbols
}

// [restrictedKernelPackage] Tác dụng: Xử lý nghiệp vụ restricted kernel package | Tệp: internal/agent/kernel.go.
func restrictedKernelPackage(importPath string) bool {
	// The helper runs with the desktop user's account; hide packages that can
	// reach host I/O or expose process internals without importing os or net directly.
	if strings.HasPrefix(importPath, "github.com/traefik/yaegi/") ||
		strings.HasPrefix(importPath, "net/") || strings.HasPrefix(importPath, "os/") ||
		strings.HasPrefix(importPath, "syscall/") || strings.HasPrefix(importPath, "archive/") ||
		strings.HasPrefix(importPath, "debug/") || strings.HasPrefix(importPath, "testing/") ||
		strings.HasPrefix(importPath, "database/sql") {
		return true
	}
	switch importPath {
	case "os", "os/exec", "io/ioutil", "net", "syscall", "unsafe", "plugin",
		"path/filepath", "go/parser", "go/importer", "go/build", "text/template",
		"html/template", "log/syslog", "crypto/tls", "crypto/x509", "mime/multipart",
		"runtime/debug", "testing":
		return true
	default:
		return false
	}
}

// [evalGoCodeCell] Tác dụng: Xử lý nghiệp vụ eval go code cell | Gọi tới: goCellImportPattern.FindAllIndex, parseGoCellImports, interpreter.EvalWithContext, token.NewFileSet, parser.ParseFile, validateGoKernelAST, evalGoStatementCell, cellFset.Position, evalGoTopLevelStatement, gen.Pos, gen.End, fn.Pos, fn.End, fset.Position, interpreter.Eval.
func evalGoCodeCell(ctx context.Context, interpreter *interp.Interpreter, cellID, code string, imports map[string]string) error {
	const prefix = "package main\n"
	code = capabilities.StripLeadingGoPackageClause(code)
	cleanImports := []byte(code)
	for _, location := range goCellImportPattern.FindAllIndex(cleanImports, -1) {
		if location[0] >= location[1] || location[1] > len(cleanImports) {
			continue
		}
		declaration := string(cleanImports[location[0]:location[1]])
		specs, err := parseGoCellImports(declaration)
		if err != nil {
			return err
		}
		shouldLoad := false
		for _, spec := range specs {
			if previous, exists := imports[spec.name]; exists {
				if previous != spec.path {
					return fmt.Errorf("name %q is already used for %q; alias the new import", spec.name, previous)
				}
				continue
			}
			shouldLoad = true
		}
		if shouldLoad {
			if _, err := interpreter.EvalWithContext(ctx, declaration); err != nil {
				return err
			}
			for _, spec := range specs {
				imports[spec.name] = spec.path
			}
		}
		for i := location[0]; i < location[1]; i++ {
			if cleanImports[i] != '\r' && cleanImports[i] != '\n' {
				cleanImports[i] = ' '
			}
		}
	}
	code = string(cleanImports)
	source := prefix + code
	fset := token.NewFileSet()
	file, parseErr := parser.ParseFile(fset, "<cell>", source, parser.ParseComments|parser.AllErrors)
	if parseErr != nil || file == nil {
		wrapped := "package main\nfunc __ttgide_parse_cell() {\n" + code + "\n}"
		cellFset := token.NewFileSet()
		cellFile, err := parser.ParseFile(cellFset, "<cell>", wrapped, parser.ParseComments|parser.AllErrors)
		if err != nil || cellFile == nil || len(cellFile.Decls) == 0 {
			if err == nil {
				err = fmt.Errorf("empty Go statement cell")
			}
			return fmt.Errorf("parse Go statement cell: %w", err)
		}
		if err := validateGoKernelAST(cellFile); err != nil {
			return err
		}
		fn := cellFile.Decls[0].(*ast.FuncDecl)
		for _, statement := range fn.Body.List {
			assignment, ok := statement.(*ast.AssignStmt)
			if !ok || assignment.Tok != token.DEFINE || len(assignment.Lhs) < 2 || len(assignment.Rhs) != 1 {
				continue
			}
			if _, isCall := assignment.Rhs[0].(*ast.CallExpr); isCall {
				return evalGoStatementCell(ctx, interpreter, string(cleanImports))
			}
		}
		for _, statement := range fn.Body.List {
			start, end := cellFset.Position(statement.Pos()).Offset, cellFset.Position(statement.End()).Offset
			if start < 0 || end > len(wrapped) || start >= end {
				continue
			}
			statementSource := wrapped[start:end]
			switch statement.(type) {
			case *ast.IfStmt, *ast.ForStmt, *ast.RangeStmt, *ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.SelectStmt, *ast.BlockStmt, *ast.LabeledStmt:
				if err := evalGoStatementCell(ctx, interpreter, statementSource); err != nil {
					return fmt.Errorf("execute block %q: %w", statementSource, err)
				}
			default:
				if err := evalGoTopLevelStatement(ctx, interpreter, cellID, statement, statementSource); err != nil {
					return fmt.Errorf("execute statement %q: %w", statementSource, err)
				}
			}
		}
		return nil
	}
	if err := validateGoKernelAST(file); err != nil {
		return err
	}
	clean := []byte(code)
	hasZeroArgMain := false
	for _, declaration := range file.Decls {
		var startPos, endPos token.Pos
		isMainFunc := false
		var mainNamePos token.Pos
		if gen, ok := declaration.(*ast.GenDecl); ok {
			startPos, endPos = gen.Pos(), gen.End()
		} else if fn, ok := declaration.(*ast.FuncDecl); ok {
			startPos, endPos = fn.Pos(), fn.End()
			if fn.Recv == nil && fn.Name != nil && fn.Name.Name == "main" &&
				(fn.Type.Params == nil || len(fn.Type.Params.List) == 0) &&
				(fn.Type.Results == nil || len(fn.Type.Results.List) == 0) {
				hasZeroArgMain = true
				isMainFunc = true
				mainNamePos = fn.Name.Pos()
			}
		} else {
			continue
		}
		start := fset.Position(startPos).Offset - len(prefix)
		end := fset.Position(endPos).Offset - len(prefix)
		if start < 0 || end > len(clean) || start >= end {
			continue
		}
		rawSlice := code[start:end]
		if isMainFunc {
			nameOff := fset.Position(mainNamePos).Offset - len(prefix) - start
			if nameOff >= 0 && nameOff+len("main") <= len(rawSlice) && rawSlice[nameOff:nameOff+len("main")] == "main" {
				rawSlice = rawSlice[:nameOff] + "__ttgide_cell_main" + rawSlice[nameOff+len("main"):]
			}
		}
		declarationSource := strings.TrimSpace(rawSlice)
		if declarationSource != "" {
			if _, err := interpreter.Eval(declarationSource); err != nil {
				return err
			}
		}
		for i := start; i < end; i++ {
			if clean[i] != '\r' && clean[i] != '\n' {
				clean[i] = ' '
			}
		}
	}
	if strings.TrimSpace(string(clean)) == "" {
		if hasZeroArgMain {
			return evalGoStatementCell(ctx, interpreter, "__ttgide_cell_main()")
		}
		return nil
	}
	return evalGoStatementCell(ctx, interpreter, string(clean))
}

var goCellImportPattern = regexp.MustCompile(`(?ms)^[\t ]*import[\t ]*(?:\([^)]*\)|(?:[[:alpha:]_][[:alnum:]_]*[\t ]+)?"[^"\n]+")`)

// [goCellImport] Cấu trúc dữ liệu (struct) biểu diễn go cell import (internal/agent/kernel.go).
type goCellImport struct{ name, path string }

// [validateGoKernelAST] Tác dụng: Xác thực dữ liệu go kernel ast | Gọi tới: ast.Inspect.
func validateGoKernelAST(node ast.Node) error {
	var validationErr error
	ast.Inspect(node, func(node ast.Node) bool {
		if _, ok := node.(*ast.GoStmt); ok {
			validationErr = fmt.Errorf("background goroutines are not supported in execute_code; keep work inside the bounded cell")
			return false
		}
		return validationErr == nil
	})
	return validationErr
}

// [parseGoCellImports] Tác dụng: Phân tích cú pháp (parse) dữ liệu go cell imports | Gọi tới: parser.ParseFile, token.NewFileSet, path.Base.
func parseGoCellImports(declaration string) ([]goCellImport, error) {
	file, err := parser.ParseFile(token.NewFileSet(), "<imports>", "package imports\n"+declaration, parser.AllErrors)
	if err != nil {
		return nil, err
	}
	var imports []goCellImport
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.IMPORT {
			continue
		}
		for _, raw := range gen.Specs {
			spec := raw.(*ast.ImportSpec)
			importPath, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				return nil, err
			}
			name := path.Base(importPath)
			if spec.Name != nil {
				name = spec.Name.Name
			}
			imports = append(imports, goCellImport{name: name, path: importPath})
		}
	}
	return imports, nil
}

// [evalGoTopLevelStatement] Tác dụng: Xử lý nghiệp vụ eval go top level statement | Gọi tới: interpreter.EvalWithContext, interpreter.Symbols.
func evalGoTopLevelStatement(ctx context.Context, interpreter *interp.Interpreter, cellID string, statement ast.Stmt, source string) error {
	assignment, ok := statement.(*ast.AssignStmt)
	if !ok || assignment.Tok != token.DEFINE {
		_, err := interpreter.EvalWithContext(ctx, source)
		return err
	}

	current := interpreter.Symbols("main")["main"]
	newNames := make([]string, len(assignment.Lhs))
	existingNames := make([]string, len(assignment.Lhs))
	newCount := 0
	for index, left := range assignment.Lhs {
		ident, ok := left.(*ast.Ident)
		if !ok || ident.Name == "_" {
			continue
		}
		if _, exists := current[ident.Name]; exists {
			existingNames[index] = ident.Name
		} else {
			newNames[index] = ident.Name
			newCount++
		}
	}
	if newCount == 0 {
		_, err := interpreter.EvalWithContext(ctx, strings.Replace(source, ":=", "=", 1))
		return err
	}
	if newCount == len(assignment.Lhs) {
		declaration := "var " + strings.TrimSpace(strings.SplitN(source, ":=", 2)[0]) + " = " + strings.TrimSpace(strings.SplitN(source, ":=", 2)[1])
		_, err := interpreter.EvalWithContext(ctx, declaration)
		return err
	}

	rhs := strings.TrimSpace(strings.SplitN(source, ":=", 2)[1])
	tmpNames := make([]string, len(assignment.Lhs))
	for index := range tmpNames {
		tmpNames[index] = fmt.Sprintf("__ttgide_%s_%d", cellID, index)
	}
	if _, err := interpreter.EvalWithContext(ctx, "var "+strings.Join(tmpNames, ", ")+" = "+rhs); err != nil {
		return err
	}
	for index, name := range newNames {
		if name != "" {
			if _, err := interpreter.EvalWithContext(ctx, "var "+name+" = "+tmpNames[index]); err != nil {
				return err
			}
		}
	}
	for index, name := range existingNames {
		if name != "" {
			if _, err := interpreter.EvalWithContext(ctx, name+" = "+tmpNames[index]); err != nil {
				return err
			}
		}
	}
	return nil
}

// [evalGoStatementCell] Tác dụng: Xử lý nghiệp vụ eval go statement cell | Gọi tới: interpreter.Eval, interpreter.EvalWithContext.
func evalGoStatementCell(ctx context.Context, interpreter *interp.Interpreter, code string) error {
	if _, err := interpreter.Eval("__ttgide_cell = func() {\n" + code + "\n}"); err != nil {
		return err
	}
	_, err := interpreter.EvalWithContext(ctx, "__ttgide_cell()")
	return err
}

// [installKernelTool] Tác dụng: Xử lý nghiệp vụ install kernel công cụ (Tool Call) | Gọi tới: interpreter.Use, reflect.ValueOf, interpreter.Eval.
func installKernelTool(interpreter *interp.Interpreter, bridge *goKernelToolBridge) error {
	if err := interpreter.Use(interp.Exports{"ttgide/toolbridge/toolbridge": {"Call": reflect.ValueOf(bridge.Call)}}); err != nil {
		return err
	}
	if _, err := interpreter.Eval(`import "ttgide/toolbridge"`); err != nil {
		return err
	}
	if _, err := interpreter.Eval(`var Tool = func(name string, args map[string]interface{}) (string, error) { return toolbridge.Call("", name, args) }`); err != nil {
		return err
	}
	if _, err := interpreter.Eval(`var __ttgide_cell func()`); err != nil {
		return err
	}
	return nil
}

// [bindKernelToolToCell] Tác dụng: Xử lý nghiệp vụ bind kernel công cụ (Tool Call) to cell | Gọi tới: interpreter.EvalWithContext.
func bindKernelToolToCell(ctx context.Context, interpreter *interp.Interpreter, cellID string) error {
	_, err := interpreter.EvalWithContext(ctx, fmt.Sprintf(`Tool = func(name string, args map[string]interface{}) (string, error) { return toolbridge.Call(%s, name, args) }`, strconv.Quote(cellID)))
	return err
}

// [goKernelToolBridge] Cấu trúc dữ liệu (struct) biểu diễn go kernel công cụ (Tool Call) bridge (internal/agent/kernel.go).
type goKernelToolBridge struct {
	mu          sync.RWMutex
	authorities map[string]goKernelCellAuthority
}

// [goKernelCellAuthority] Cấu trúc dữ liệu (struct) biểu diễn go kernel cell authority (internal/agent/kernel.go).
type goKernelCellAuthority struct {
	ctx     context.Context
	request goKernelRequest
}

// [goKernelToolBridge.Set] Tác dụng: Thiết lập cấu hình / giá trị cho set | Tệp: internal/agent/kernel.go.
func (b *goKernelToolBridge) Set(ctx context.Context, request goKernelRequest) {
	b.mu.Lock()
	if b.authorities == nil {
		b.authorities = make(map[string]goKernelCellAuthority)
	}
	b.authorities[request.ID] = goKernelCellAuthority{ctx: ctx, request: request}
	b.mu.Unlock()
}

// [goKernelToolBridge.Clear] Tác dụng: Xử lý nghiệp vụ clear | Tệp: internal/agent/kernel.go.
func (b *goKernelToolBridge) Clear(cellID string) {
	b.mu.Lock()
	delete(b.authorities, cellID)
	b.mu.Unlock()
}

// [goKernelToolBridge.Call] Tác dụng: Gọi kết nối tới call | Gọi tới: callGoCodeRPC.
func (b *goKernelToolBridge) Call(cellID, name string, args map[string]interface{}) (string, error) {
	b.mu.RLock()
	authority, active := b.authorities[cellID]
	b.mu.RUnlock()
	if !active || authority.ctx == nil {
		return "", fmt.Errorf("no active execute_code cell; this cell's tool authority has been retired")
	}
	return callGoCodeRPC(authority.ctx, authority.request.RPCURL, authority.request.RPCToken, name, args)
}

// [callGoCodeRPC] Tác dụng: Gọi kết nối tới go code rpc | Gọi tới: json.Marshal, context.WithTimeout, cancel, http.NewRequestWithContext, Set, Do, Close, io.ReadAll, Decode.
func callGoCodeRPC(parent context.Context, rpcURL, token, name string, args map[string]interface{}) (string, error) {
	if rpcURL == "" || token == "" {
		return "", fmt.Errorf("tool bridge is not active for this code cell")
	}
	payload, err := json.Marshal(goCodeRPCRequest{Tool: name, Args: args})
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(parent, 5*time.Minute)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, rpcURL+"/call", bytes.NewReader(payload))
	if err != nil {
		return "", err
	}
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Content-Type", "application/json")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
		return "", fmt.Errorf("tool RPC %s: %s", response.Status, strings.TrimSpace(string(body)))
	}
	var result goCodeRPCResponse
	if err := json.NewDecoder(response.Body).Decode(&result); err != nil {
		return "", err
	}
	if result.IsError {
		return result.Result, fmt.Errorf("tool %s failed", name)
	}
	return result.Result, nil
}

// [goKernelOutput] Cấu trúc dữ liệu (struct) biểu diễn go kernel output (internal/agent/kernel.go).
type goKernelOutput struct {
	mu    sync.Mutex
	data  bytes.Buffer
	total int64
}

// [goKernelOutput.Write] Tác dụng: Ghi dữ liệu write | Gọi tới: Len, Write.
func (b *goKernelOutput) Write(data []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	written := len(data)
	b.total += int64(len(data))
	remaining := maxGoCodeCapture - b.data.Len()
	if remaining > 0 {
		if len(data) > remaining {
			data = data[:remaining]
		}
		_, _ = b.data.Write(data)
	}
	return written, nil
}

// [goKernelOutput.Snapshot] Tác dụng: Xử lý nghiệp vụ snapshot | Gọi tới: String, Len.
func (b *goKernelOutput) Snapshot() (string, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.data.String(), b.total > int64(b.data.Len())
}

// [goKernelOutput.Reset] Tác dụng: Đặt lại trạng thái reset | Gọi tới: Reset.
func (b *goKernelOutput) Reset() {
	b.mu.Lock()
	b.data.Reset()
	b.total = 0
	b.mu.Unlock()
}

// -----------------------------------------------------------------------------
// Section: go_code_kernel_process.go
// -----------------------------------------------------------------------------

const (
	maxGoCodeKernels = 4
	goCodeKernelIdle = 30 * time.Minute
)

// [goKernelRead] Cấu trúc dữ liệu (struct) biểu diễn go kernel read (internal/agent/kernel.go).
type goKernelRead struct {
	response goKernelResponse
	err      error
}

// [goCodeKernelProcess] Cấu trúc dữ liệu (struct) biểu diễn go code kernel process (internal/agent/kernel.go).
type goCodeKernelProcess struct {
	mu        sync.Mutex
	cmd       *exec.Cmd
	stdin     io.WriteCloser
	responses chan goKernelRead
	done      chan error
	stderr    *goCodeCappedBuffer
	job       io.Closer
	boundary  goCodeKernelBoundaryInfo
	closed    bool
}

func (k *goCodeKernelProcess) hasActiveJob() bool {
	if k == nil {
		return false
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.job != nil && !k.closed
}

func (k *goCodeKernelProcess) isClosed() bool {
	if k == nil {
		return true
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.closed
}

func (k *goCodeKernelProcess) boundarySnapshot() goCodeKernelBoundaryInfo {
	if k == nil {
		return goCodeKernelBoundaryInfo{}
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.boundary
}

// [startGoCodeKernelProcess] Tác dụng: Khởi chạy tiến trình go code kernel process | Gọi tới: os.Executable, filepath.Base, exec.Command, goCodeEnvironment, cmd.StdinPipe, cmd.StdoutPipe, cmd.StderrPipe, cmd.Start, attachGoCodeKernelJob, Kill, cmd.Wait.
func startGoCodeKernelProcess(workspace string, workspaceGen uint64, mode string) (*goCodeKernelProcess, error) {
	if mode != goKernelModePure {
		mode = goKernelModeRPC
	}
	executable, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("locate TTG executable: %w", err)
	}
	var cmd *exec.Cmd
	if strings.Contains(strings.ToLower(filepath.Base(executable)), ".test") {
		cmd = exec.Command(executable, "-test.run=^TestGoCodeKernelHelperProcess$")
	} else {
		cmd = exec.Command(executable, "--ttgide-go-code-kernel")
	}
	cmd.Dir = workspace
	cmd.Env = append(goCodeEnvironment("", ""), "TTGIDE_GO_CODE_KERNEL_MODE="+mode)
	if strings.Contains(strings.ToLower(filepath.Base(executable)), ".test") {
		cmd.Env = append(cmd.Env, "TTGIDE_TEST_GO_CODE_KERNEL=1")
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("open code kernel input: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("open code kernel output: %w", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, fmt.Errorf("open code kernel diagnostics: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start Go code kernel: %w", err)
	}
	job, jobLimits, err := attachGoCodeKernelJob(cmd)
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return nil, fmt.Errorf("apply Go code kernel process limits: %w", err)
	}
	kernel := &goCodeKernelProcess{
		cmd: cmd, stdin: stdin, responses: make(chan goKernelRead, 1), done: make(chan error, 1),
		stderr: &goCodeCappedBuffer{limit: 10 * 1024}, job: job,
		boundary: goCodeKernelBoundaryInfo{
			Mode:                mode,
			JobObjectIsolated:   jobLimits.JobObjectIsolated && job != nil,
			ProcessMemoryLimit:  jobLimits.ProcessMemoryLimit,
			ActiveProcessLimit:  jobLimits.ActiveProcessLimit,
			SanitizedEnv:        true,
			PureStdlibAllowlist: mode == goKernelModePure,
			ToolBridgeDisabled:  mode == goKernelModePure,
			WorkspaceCanon:      capabilities.CanonicalFileTarget(workspace),
			WorkspaceGen:        workspaceGen,
		},
	}
	go func() {
		_, _ = io.Copy(kernel.stderr, stderr)
	}()
	go func() {
		scanner := bufio.NewScanner(stdout)
		scanner.Buffer(make([]byte, 64*1024), maxGoCodeCapture+64*1024)
		for scanner.Scan() {
			var response goKernelResponse
			if err := json.Unmarshal(scanner.Bytes(), &response); err != nil {
				kernel.responses <- goKernelRead{err: fmt.Errorf("invalid Go kernel response: %w", err)}
				continue
			}
			kernel.responses <- goKernelRead{response: response}
		}
		if err := scanner.Err(); err != nil {
			kernel.responses <- goKernelRead{err: fmt.Errorf("read Go kernel response: %w", err)}
		}
		close(kernel.responses)
	}()
	go func() { kernel.done <- cmd.Wait() }()
	return kernel, nil
}

// [goCodeKernelProcess.eval] Tác dụng: Xử lý nghiệp vụ eval | Gọi tới: json.Marshal, Write, snapshotText, k.stopLocked, ctx.Err.
func (k *goCodeKernelProcess) eval(ctx context.Context, request goKernelRequest) (goKernelResponse, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.closed {
		return goKernelResponse{}, fmt.Errorf("Go code kernel is closed")
	}
	encoded, err := json.Marshal(request)
	if err != nil {
		return goKernelResponse{}, err
	}
	if _, err := k.stdin.Write(append(encoded, '\n')); err != nil {
		return goKernelResponse{}, fmt.Errorf("send code cell to Go kernel: %w", err)
	}
	select {
	case result, ok := <-k.responses:
		if !ok {
			return goKernelResponse{}, fmt.Errorf("Go code kernel exited: %s", k.stderr.snapshotText())
		}
		if result.err != nil {
			return goKernelResponse{}, result.err
		}
		if result.response.ID != request.ID {
			return goKernelResponse{}, fmt.Errorf("Go code kernel response ID mismatch")
		}
		return result.response, nil
	case <-ctx.Done():
		k.stopLocked()
		return goKernelResponse{}, fmt.Errorf("Go code kernel stopped after cell timeout or cancellation: %w", ctx.Err())
	}
}

// [goCodeKernelProcess.stop] Tác dụng: Dừng tiến trình stop | Gọi tới: k.stopLocked.
func (k *goCodeKernelProcess) stop() {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.stopLocked()
}

// [goCodeKernelProcess.stopLocked] Tác dụng: Dừng tiến trình locked | Gọi tới: Close, Kill.
func (k *goCodeKernelProcess) stopLocked() {
	if k.closed {
		return
	}
	k.closed = true
	_ = k.stdin.Close()
	if k.cmd.Process != nil {
		_ = k.cmd.Process.Kill()
	}
	if k.job != nil {
		_ = k.job.Close()
		k.job = nil
	}
	select {
	case <-k.done:
	case <-time.After(2 * time.Second):
	}
}

// [goCodeKernelEntry] Cấu trúc dữ liệu (struct) biểu diễn go code kernel entry (internal/agent/kernel.go).
type goCodeKernelEntry struct {
	process        *goCodeKernelProcess
	mode           string
	workspaceCanon string
	workspaceGen   uint64
	lastUsed       time.Time
}

// [AgentRuntime.getGoCodeKernel] Tác dụng: Lấy thông tin / trạng thái của go code kernel | Gọi tới: stop, now.Sub, TryLock, stopLocked, Before, startGoCodeKernelProcess.
func (h *AgentRuntime) getGoCodeKernel(sessionID, workspace string, workspaceGen uint64, mode string, reset bool) (*goCodeKernelProcess, error) {
	if mode != goKernelModePure {
		mode = goKernelModeRPC
	}
	poolKey := goCodeKernelPoolKey(sessionID, mode)
	wantWorkspaceCanon := capabilities.CanonicalFileTarget(workspace)

	h.goKernelsMu.Lock()
	defer h.goKernelsMu.Unlock()
	if h.goKernels == nil {
		h.goKernels = make(map[string]goCodeKernelEntry)
	}
	if entry, ok := h.goKernels[poolKey]; ok {
		stale := reset ||
			entry.mode != mode ||
			entry.workspaceCanon != wantWorkspaceCanon ||
			entry.workspaceGen != workspaceGen ||
			entry.process.isClosed()
		if stale {
			delete(h.goKernels, poolKey)
			entry.process.stop()
		}
	}
	now := time.Now()
	for id, entry := range h.goKernels {
		if now.Sub(entry.lastUsed) <= goCodeKernelIdle || !entry.process.mu.TryLock() {
			continue
		}
		entry.process.stopLocked()
		entry.process.mu.Unlock()
		delete(h.goKernels, id)
	}
	if entry, ok := h.goKernels[poolKey]; ok {
		entry.lastUsed = now
		h.goKernels[poolKey] = entry
		return entry.process, nil
	}
	if len(h.goKernels) >= maxGoCodeKernels {
		oldestID := ""
		var oldest time.Time
		for id, entry := range h.goKernels {
			if entry.process.mu.TryLock() {
				entry.process.mu.Unlock()
				if oldestID == "" || entry.lastUsed.Before(oldest) {
					oldestID, oldest = id, entry.lastUsed
				}
			}
		}
		if oldestID == "" {
			return nil, fmt.Errorf("all %d Go code kernels are busy", maxGoCodeKernels)
		}
		entry := h.goKernels[oldestID]
		entry.process.stop()
		delete(h.goKernels, oldestID)
	}
	process, err := startGoCodeKernelProcess(workspace, workspaceGen, mode)
	if err != nil {
		return nil, err
	}
	h.goKernels[poolKey] = goCodeKernelEntry{
		process:        process,
		mode:           mode,
		workspaceCanon: wantWorkspaceCanon,
		workspaceGen:   workspaceGen,
		lastUsed:       now,
	}
	return process, nil
}

// [AgentRuntime.touchGoCodeKernel] Tác dụng: Xử lý nghiệp vụ touch go code kernel | Tệp: internal/agent/kernel.go.
func (h *AgentRuntime) touchGoCodeKernel(poolKey string, process *goCodeKernelProcess) {
	h.goKernelsMu.Lock()
	if entry, ok := h.goKernels[poolKey]; ok && entry.process == process {
		entry.lastUsed = time.Now()
		h.goKernels[poolKey] = entry
	}
	h.goKernelsMu.Unlock()
}

// [AgentRuntime.discardGoCodeKernel] Tác dụng: Xử lý nghiệp vụ discard go code kernel | Gọi tới: process.stop.
func (h *AgentRuntime) discardGoCodeKernel(poolKey string, process *goCodeKernelProcess) {
	h.goKernelsMu.Lock()
	if entry, ok := h.goKernels[poolKey]; ok && entry.process == process {
		delete(h.goKernels, poolKey)
	}
	h.goKernelsMu.Unlock()
	process.stop()
}

// CloseGoCodeKernels releases every persistent helper process during app shutdown.
// [AgentRuntime.CloseGoCodeKernels] Tác dụng: Đóng kết nối / giải phóng tài nguyên go code kernels | Gọi tới: stop.
func (h *AgentRuntime) CloseGoCodeKernels() {
	h.goKernelsMu.Lock()
	entries := h.goKernels
	h.goKernels = nil
	h.goKernelsMu.Unlock()
	for _, entry := range entries {
		entry.process.stop()
	}
}
