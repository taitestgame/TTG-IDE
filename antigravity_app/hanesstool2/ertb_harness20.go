// ============================================================================
// TỆP: hanesstool2/ertb_harness20.go
// BẢN 2 — NATIVE HARNESS 2.0 (NGHIÊN CỨU & ĐIỀU PHỐI THẾ HỆ MỚI TRONG TTG-IDE)
// ============================================================================
// Luồng xử lý chính thức trong TTG-IDE:
//   AI sinh ERTB-Ultra Unified (!call / !patch / !delta / !graph / !search / !mcp / !bash / !yield)
//        ↓
//   ertb.DecodeERTBUltraUnified (Dùng chung ERTB-Ultra Unified Core tại internal/agent/ertb)
//        ↓
//   Immutable ExecutionEnvironment20 (Cô lập cấp độ Executor)
//        ↓
//   Context Engine / fd:// Smart Recall Offloading (CRC32 verified)
//        ↓
//   DAG Scheduler & DirectCall Dispatcher (!call -> ToolAdapter20 / Real Executor)
//        ↓
//   Permission ACL + Executor Side-Effect Firewall + Multi-File Atomic Transaction
//        ↓
//   Verification (!verify go_test) + Rollback / Dual-Copy CRC32 WAL Crash Recovery
// ============================================================================

package hanesstool2

import (
	"encoding/json"
	"fmt"
	"hash/crc32"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"ttgide/hanesstool"
	"ttgide/internal/agent/ertb"
)

// ResearchCapability định danh quyền thực thi của công cụ trong Harness 2.0.
type ResearchCapability string

const (
	CapReadWorkspace  ResearchCapability = "cap:workspace:read"
	CapWriteWorkspace ResearchCapability = "cap:workspace:write"
	CapWebSearch      ResearchCapability = "cap:network:web_search"
	CapTerminalExec   ResearchCapability = "cap:host:terminal_exec"
	CapMCPClient      ResearchCapability = "cap:mcp:client_call"
)

// ToolSideEffectClass phân loại mức độ tác động phụ của một Tool Adapter.
type ToolSideEffectClass string

const (
	SideEffectPureReadOnly  ToolSideEffectClass = "PURE_READ_ONLY"
	SideEffectSimulatedMock ToolSideEffectClass = "SIMULATED_MOCK"
	SideEffectHostMutating  ToolSideEffectClass = "HOST_MUTATING"
)

// EnvironmentIsolationMode định nghĩa cấp độ cô lập bất biến của môi trường thực thi.
type EnvironmentIsolationMode string

const (
	EnvModeStagingIsolated EnvironmentIsolationMode = "STAGING_ISOLATED"
	EnvModeControlledHost  EnvironmentIsolationMode = "CONTROLLED_HOST"
)

// ExecutionEnvironment20 là môi trường thực thi bất biến (Immutable Execution Environment)
// được truyền vào `ResearchHarness20`.
type ExecutionEnvironment20 struct {
	mode                  EnvironmentIsolationMode
	hostCommitFn          func(dst map[string]string, staged map[string]string)
	watchedHostDir        string
	enforcePreExecSandbox bool
}

// NewStagingIsolatedEnvironment tạo môi trường cô lập tuyệt đối.
func NewStagingIsolatedEnvironment() ExecutionEnvironment20 {
	return ExecutionEnvironment20{
		mode:         EnvModeStagingIsolated,
		hostCommitFn: nil,
	}
}

// NewStagingIsolatedEnvironmentWithHostGuard tạo môi trường cô lập kèm lớp kiểm tra băm bổ sung.
func NewStagingIsolatedEnvironmentWithHostGuard(watchedHostDir string) ExecutionEnvironment20 {
	return ExecutionEnvironment20{
		mode:           EnvModeStagingIsolated,
		hostCommitFn:   nil,
		watchedHostDir: watchedHostDir,
	}
}

// NewPreExecPreventiveSandboxEnvironment tạo môi trường Sandbox ngăn chặn trước khi chạy.
func NewPreExecPreventiveSandboxEnvironment(protectedHostDir string) ExecutionEnvironment20 {
	return ExecutionEnvironment20{
		mode:                  EnvModeStagingIsolated,
		hostCommitFn:          nil,
		watchedHostDir:        protectedHostDir,
		enforcePreExecSandbox: true,
	}
}

// NewControlledHostEnvironment tạo môi trường thực thi có kiểm soát trên Host.
func NewControlledHostEnvironment() ExecutionEnvironment20 {
	return ExecutionEnvironment20{
		mode: EnvModeControlledHost,
		hostCommitFn: func(dst map[string]string, staged map[string]string) {
			for k, v := range staged {
				dst[k] = v
			}
		},
	}
}

func (e ExecutionEnvironment20) IsStagingIsolated() bool {
	return e.mode != EnvModeControlledHost || e.hostCommitFn == nil
}

// ToolAdapter20 biểu diễn một công cụ được đăng ký trong Harness 2.0.
type ToolAdapter20 struct {
	Name                 string
	RequiredCapability   ResearchCapability
	SideEffectClass      ToolSideEffectClass
	RequiresUserApproval bool
	MaxInlineBytes       int
	Execute              func(args map[string]string) (string, error)
	StagingMockExecute   func(args map[string]string) (string, error)
}

// FDRecallEntry lưu dữ liệu công cụ lớn đã được rút gọn thành con trỏ `fd://`.
type FDRecallEntry struct {
	URI           string
	ToolName      string
	InlinePreview string
	FullContent   string
	CRC32Checksum uint32
}

// WALRecord20 lưu nhật ký giao dịch bền vững có bản sao kép CRC32 (Dual-Copy CRC32)
// và bản chụp trước giao dịch (`PreSnapshot`) để phục hồi chính xác sau khi tiến trình crash giữa chừng.
type WALRecord20 struct {
	Epoch           uint64
	TxID            string
	PreStateSHA256  string
	PostStateSHA256 string
	Status          string // "IN_FLIGHT" | "COMMITTED" | "ROLLED_BACK" | "YIELDED"
	CRC32Primary    uint32
	CRC32Mirror     uint32
	PreSnapshot     map[string]string
}

// DirectCallResult lưu kết quả thực thi trực tiếp một lệnh `!call <tool_name> ...` qua Native Harness 2.0.
type DirectCallResult struct {
	StepID        string         `json:"stepId"`
	ToolName      string         `json:"toolName"`
	Arguments     map[string]any `json:"arguments"`
	RawOutput     string         `json:"rawOutput"`
	InlineContent string         `json:"inlineContent"`
	FDURI         string         `json:"fdUri,omitempty"`
}

// ResearchHarness20 là bộ điều phối thế hệ mới (Bản 2 - Native Harness 2.0).
type ResearchHarness20 struct {
	mu              sync.Mutex
	env             ExecutionEnvironment20
	grantedCaps     map[ResearchCapability]bool
	approvalGate    func(toolName string, args map[string]string) bool
	adapters        map[string]ToolAdapter20
	wildcardAdapter *ToolAdapter20
	fdStore         map[string]FDRecallEntry
	fdSeq           int
	walLedger       []WALRecord20
	epoch           uint64
}

// NewResearchHarness20 khởi tạo Harness 2.0.
func NewResearchHarness20(
	stagingOnly bool,
	granted []ResearchCapability,
	approvalFn func(toolName string, args map[string]string) bool,
) *ResearchHarness20 {
	env := NewStagingIsolatedEnvironment()
	if !stagingOnly {
		env = NewControlledHostEnvironment()
	}
	return NewResearchHarness20WithEnv(env, granted, approvalFn)
}

// NewResearchHarness20WithEnv khởi tạo Harness 2.0 với một `ExecutionEnvironment20` bất biến.
func NewResearchHarness20WithEnv(
	env ExecutionEnvironment20,
	granted []ResearchCapability,
	approvalFn func(toolName string, args map[string]string) bool,
) *ResearchHarness20 {
	caps := make(map[ResearchCapability]bool, len(granted))
	for _, c := range granted {
		caps[c] = true
	}
	return &ResearchHarness20{
		env:          env,
		grantedCaps:  caps,
		approvalGate: approvalFn,
		adapters:     make(map[string]ToolAdapter20),
		fdStore:      make(map[string]FDRecallEntry),
	}
}

func (h *ResearchHarness20) RegisterTool(adapter ToolAdapter20) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if adapter.MaxInlineBytes <= 0 {
		adapter.MaxInlineBytes = 200
	}
	if adapter.SideEffectClass == "" {
		adapter.SideEffectClass = SideEffectHostMutating
	}
	if adapter.Name == "*" {
		cp := adapter
		h.wildcardAdapter = &cp
		return
	}
	h.adapters[adapter.Name] = adapter
}

// CloneWithIsolatedEnv tạo một bản sao của `ResearchHarness20` bị khóa cứng trong `NewStagingIsolatedEnvironment()`.
func (h *ResearchHarness20) CloneWithIsolatedEnv() *ResearchHarness20 {
	h.mu.Lock()
	defer h.mu.Unlock()
	capsCopy := make(map[ResearchCapability]bool, len(h.grantedCaps))
	for k, v := range h.grantedCaps {
		capsCopy[k] = v
	}
	adaptersCopy := make(map[string]ToolAdapter20, len(h.adapters))
	for k, v := range h.adapters {
		adaptersCopy[k] = v
	}
	var wildCopy *ToolAdapter20
	if h.wildcardAdapter != nil {
		cp := *h.wildcardAdapter
		wildCopy = &cp
	}
	return &ResearchHarness20{
		env:             NewStagingIsolatedEnvironment(),
		grantedCaps:     capsCopy,
		approvalGate:    h.approvalGate,
		adapters:        adaptersCopy,
		wildcardAdapter: wildCopy,
		fdStore:         make(map[string]FDRecallEntry),
	}
}

// SmartRecallFD đọc lại toàn bộ nội dung từ con trỏ `fd://` kèm kiểm tra toàn vẹn CRC32.
func (h *ResearchHarness20) SmartRecallFD(uri string) (string, error) {
	h.mu.Lock()
	entry, ok := h.fdStore[uri]
	h.mu.Unlock()
	if !ok {
		return "", fmt.Errorf("FD_NOT_FOUND: %q", uri)
	}
	if crc32.ChecksumIEEE([]byte(entry.FullContent)) != entry.CRC32Checksum {
		return "", fmt.Errorf("FD_CRC32_CORRUPTED: %q", uri)
	}
	return entry.FullContent, nil
}

// ResearchExecutionReport chứa kết quả thực thi đầy đủ của Harness 2.0.
type ResearchExecutionReport struct {
	ProtocolFamily      ertb.ProtocolMode        `json:"protocolFamily"`
	UsedCapabilities    []ertb.UnifiedCapability `json:"usedCapabilities"`
	StagingIsolated     bool                     `json:"stagingIsolated"`
	RealWorkspaceEdited bool                     `json:"realWorkspaceEdited"`
	Committed           bool                     `json:"committed"`
	RolledBack          bool                     `json:"rolledBack"`
	YieldedForModel     bool                     `json:"yieldedForModel"`
	YieldedAtStep       string                   `json:"yieldedAtStep,omitempty"`
	OffloadedFDHandles  []string                 `json:"offloadedFdHandles,omitempty"`
	DirectCallResults   []DirectCallResult       `json:"directCallResults,omitempty"`
	ExecutionTrace      []string                 `json:"executionTrace"`
	StagedFiles         map[string]string        `json:"-"`
	StateSHA256         string                   `json:"stateSha256"`
	WALLastRecord       WALRecord20              `json:"walLastRecord"`
	LatencyMicros       int64                    `json:"latencyMicros"`
}

func computeWALCRC32(epoch uint64, txID, preSHA, postSHA, status string) uint32 {
	payload := fmt.Sprintf("%d|%s|%s|%s|%s", epoch, txID, preSHA, postSHA, status)
	return crc32.ChecksumIEEE([]byte(payload))
}

// ExecuteUnified chạy toàn bộ đường ống Native Harness 2.0 trên lệnh `ERTB-Ultra Unified`.
func (h *ResearchHarness20) ExecuteUnified(
	targetWorkspace map[string]string,
	rawWire string,
	verifyFn func(verifySpec string, stagedFiles map[string]string) error,
	resumePlanner func(discoveryFD map[string]FDRecallEntry) (string, error),
) (*ResearchExecutionReport, error) {
	start := time.Now()
	env, errDec := ertb.DecodeERTBUltraUnified(rawWire)
	if errDec != nil {
		return nil, errDec
	}

	preSHA := ertb.ComputeWorkspaceStateSHA256(targetWorkspace)
	original := make(map[string]string, len(targetWorkspace))
	working := make(map[string]string, len(targetWorkspace))
	for k, v := range targetWorkspace {
		original[k] = v
		working[k] = v
	}

	h.mu.Lock()
	h.epoch++
	curEpoch := h.epoch
	inFlightCRC := computeWALCRC32(curEpoch, "in_flight", preSHA, preSHA, "IN_FLIGHT")
	snapCopy := make(map[string]string, len(original))
	for k, v := range original {
		snapCopy[k] = v
	}
	h.walLedger = append(h.walLedger, WALRecord20{
		Epoch:           curEpoch,
		TxID:            "in_flight",
		PreStateSHA256:  preSHA,
		PostStateSHA256: preSHA,
		Status:          "IN_FLIGHT",
		CRC32Primary:    inFlightCRC,
		CRC32Mirror:     inFlightCRC,
		PreSnapshot:     snapCopy,
	})
	walIdx := len(h.walLedger) - 1
	h.mu.Unlock()

	isIsolated := h.env.IsStagingIsolated()
	report := &ResearchExecutionReport{
		ProtocolFamily:   env.ProtocolFamily,
		UsedCapabilities: env.UsedCapabilities,
		StagingIsolated:  isIsolated,
	}

	finalizeWALAndStage := func(txID string, finalMap map[string]string, status string) {
		postSHA := ertb.ComputeWorkspaceStateSHA256(finalMap)
		report.StagedFiles = finalMap
		report.StateSHA256 = postSHA
		report.LatencyMicros = time.Since(start).Microseconds()
		if !isIsolated && h.env.hostCommitFn != nil && status == "COMMITTED" {
			h.env.hostCommitFn(targetWorkspace, finalMap)
			report.RealWorkspaceEdited = true
		}
		h.mu.Lock()
		crc := computeWALCRC32(curEpoch, txID, preSHA, postSHA, status)
		wal := WALRecord20{
			Epoch:           curEpoch,
			TxID:            txID,
			PreStateSHA256:  preSHA,
			PostStateSHA256: postSHA,
			Status:          status,
			CRC32Primary:    crc,
			CRC32Mirror:     crc,
			PreSnapshot:     snapCopy,
		}
		h.walLedger[walIdx] = wal
		report.WALLastRecord = wal
		h.mu.Unlock()
	}

	// 1. Native JSON Fallback
	if env.IsNativeFallback {
		legacyCfg := hanesstool.DefaultLegacyAdapterConfig()
		comp, errL := hanesstool.CompileUnifiedForLegacyHarness(working, env.NativeJSONFallback, legacyCfg)
		if errL != nil {
			finalizeWALAndStage("tx_native_json", original, "ROLLED_BACK")
			return nil, errL
		}
		report.Committed = true
		report.ExecutionTrace = []string{"NATIVE_JSON_FALLBACK"}
		finalizeWALAndStage("tx_native_json", comp.StagedFiles, "COMMITTED")
		return report, nil
	}

	// 2. Lệnh đơn `!delta`
	if env.SingleDelta != nil {
		if !h.grantedCaps[CapWriteWorkspace] {
			finalizeWALAndStage("tx_single_delta", original, "ROLLED_BACK")
			return nil, fmt.Errorf("RESEARCH_CAPABILITY_DENIED: %q required", CapWriteWorkspace)
		}
		src, ok := working[env.SingleDelta.TargetFile]
		if !ok {
			finalizeWALAndStage("tx_single_delta", original, "ROLLED_BACK")
			return nil, fmt.Errorf("RESEARCH_TARGET_NOT_FOUND: %q", env.SingleDelta.TargetFile)
		}
		patched, span, errA := ertb.ApplySemanticDeltaAST(src, env.SingleDelta)
		if errA != nil {
			finalizeWALAndStage("tx_single_delta", original, "ROLLED_BACK")
			return nil, errA
		}
		working[env.SingleDelta.TargetFile] = patched
		report.Committed = true
		report.ExecutionTrace = []string{fmt.Sprintf("DELTA:%s::%s@%s", env.SingleDelta.TargetFile, env.SingleDelta.SymbolName, span)}
		finalizeWALAndStage("tx_single_delta", working, "COMMITTED")
		return report, nil
	}

	// 3. Lệnh đơn `!patch`
	if env.SinglePatch != nil {
		if !h.grantedCaps[CapWriteWorkspace] {
			finalizeWALAndStage("tx_single_patch", original, "ROLLED_BACK")
			return nil, fmt.Errorf("RESEARCH_CAPABILITY_DENIED: %q required", CapWriteWorkspace)
		}
		src, ok := working[env.SinglePatch.TargetFile]
		if !ok {
			finalizeWALAndStage("tx_single_patch", original, "ROLLED_BACK")
			return nil, fmt.Errorf("RESEARCH_TARGET_NOT_FOUND: %q", env.SinglePatch.TargetFile)
		}
		patched, span, errA := ertb.ApplyV4PatchInMemory(src, env.SinglePatch)
		if errA != nil {
			finalizeWALAndStage("tx_single_patch", original, "ROLLED_BACK")
			return nil, errA
		}
		working[env.SinglePatch.TargetFile] = patched
		report.Committed = true
		report.ExecutionTrace = []string{fmt.Sprintf("PATCH:%s@%s", env.SinglePatch.TargetFile, span)}
		finalizeWALAndStage("tx_single_patch", working, "COMMITTED")
		return report, nil
	}

	// 3b. Lệnh gọi công cụ trực tiếp `!call <ExactToolID> <args>` trên Native Harness 2.0 (`ResearchHarness20`)
	if len(env.DirectCalls) > 0 {
		for idx, dc := range env.DirectCalls {
			stepID := fmt.Sprintf("call_%d", idx+1)
			strArgs := make(map[string]string, len(dc.Arguments)+1)
			for k, v := range dc.Arguments {
				switch tv := v.(type) {
				case string:
					strArgs[k] = tv
				default:
					if b, errJ := json.Marshal(tv); errJ == nil {
						strArgs[k] = string(b)
					} else {
						strArgs[k] = fmt.Sprintf("%v", tv)
					}
				}
			}
			if rawArgsJSON, errJ := json.Marshal(dc.Arguments); errJ == nil {
				strArgs["__ertb_raw_args_json"] = string(rawArgsJSON)
			}
			strArgs["__ertb_tool_name"] = dc.ToolName
			fdEntry, errT := h.invokeExternalToolWithFD(stepID, dc.ToolName, strArgs)
			if errT != nil {
				finalizeWALAndStage("tx_direct_call", original, "ROLLED_BACK")
				return nil, fmt.Errorf("step %s (!call %s): %w", stepID, dc.ToolName, errT)
			}
			if fdEntry.URI != "" {
				report.OffloadedFDHandles = append(report.OffloadedFDHandles, fdEntry.URI)
			}
			report.DirectCallResults = append(report.DirectCallResults, DirectCallResult{
				StepID:        stepID,
				ToolName:      dc.ToolName,
				Arguments:     dc.Arguments,
				RawOutput:     fdEntry.FullContent,
				InlineContent: fdEntry.InlinePreview,
				FDURI:         fdEntry.URI,
			})
			report.ExecutionTrace = append(report.ExecutionTrace, fmt.Sprintf("%s:DIRECT_CALL(%s->%s)", stepID, dc.ToolName, fdEntry.URI))
		}
		report.Committed = true
		finalizeWALAndStage("tx_direct_call", working, "COMMITTED")
		return report, nil
	}

	// 4. Đồ thị `!graph` (DAG Scheduler + Context Engine fd:// + Yield/Resume + Transactional Verify)
	if env.Graph != nil {
		dag := env.Graph
		completed := make(map[string]bool)
		verifyPassed := make(map[string]bool)
		discoveryMap := make(map[string]FDRecallEntry)

		triggerRollback := func(cause error) (*ResearchExecutionReport, error) {
			if dag.RollbackOnFail {
				report.RolledBack = true
				report.ExecutionTrace = append(report.ExecutionTrace, "TX_ROLLED_BACK_TO_ORIGINAL")
				finalizeWALAndStage(dag.TxID, original, "ROLLED_BACK")
				return report, fmt.Errorf("RESEARCH_DAG_ROLLED_BACK: %w", cause)
			}
			finalizeWALAndStage(dag.TxID, working, "FAILED_NO_ROLLBACK")
			return report, cause
		}

		for _, node := range dag.Nodes {
			for _, dep := range node.DependsOn {
				if !completed[dep] {
					return triggerRollback(fmt.Errorf("UNMET_DEPENDENCY: step %s requires %s", node.StepID, dep))
				}
			}

			if node.RequiresModelYield || node.Kind == "YIELD_FOR_MODEL" {
				report.YieldedForModel = true
				report.YieldedAtStep = node.StepID
				report.ExecutionTrace = append(report.ExecutionTrace, fmt.Sprintf("%s:YIELD_FOR_MODEL", node.StepID))
				if resumePlanner == nil {
					finalizeWALAndStage(dag.TxID, original, "YIELDED")
					return report, nil
				}
				resumedWire, errR := resumePlanner(discoveryMap)
				if errR != nil {
					return triggerRollback(fmt.Errorf("RESUME_PLANNER_FAILED: %w", errR))
				}
				resumedReport, errExec2 := h.ExecuteUnified(working, resumedWire, verifyFn, nil)
				if errExec2 != nil {
					return triggerRollback(errExec2)
				}
				report.Committed = resumedReport.Committed
				report.ExecutionTrace = append(report.ExecutionTrace, resumedReport.ExecutionTrace...)
				finalizeWALAndStage(dag.TxID, resumedReport.StagedFiles, "COMMITTED")
				return report, nil
			}

			switch node.Kind {
			case "DELTA":
				if !h.grantedCaps[CapWriteWorkspace] {
					return triggerRollback(fmt.Errorf("CAPABILITY_DENIED: %s", CapWriteWorkspace))
				}
				src, ok := working[node.Delta.TargetFile]
				if !ok {
					return triggerRollback(fmt.Errorf("TARGET_FILE_MISSING: %s", node.Delta.TargetFile))
				}
				patched, span, errA := ertb.ApplySemanticDeltaAST(src, node.Delta)
				if errA != nil {
					return triggerRollback(fmt.Errorf("step %s: %w", node.StepID, errA))
				}
				working[node.Delta.TargetFile] = patched
				completed[node.StepID] = true
				report.ExecutionTrace = append(report.ExecutionTrace, fmt.Sprintf("%s:DELTA(%s::%s@%s)", node.StepID, node.Delta.TargetFile, node.Delta.SymbolName, span))

			case "PATCH":
				if !h.grantedCaps[CapWriteWorkspace] {
					return triggerRollback(fmt.Errorf("CAPABILITY_DENIED: %s", CapWriteWorkspace))
				}
				src, ok := working[node.Patch.TargetFile]
				if !ok {
					return triggerRollback(fmt.Errorf("TARGET_FILE_MISSING: %s", node.Patch.TargetFile))
				}
				patched, span, errA := ertb.ApplyV4PatchInMemory(src, node.Patch)
				if errA != nil {
					return triggerRollback(fmt.Errorf("step %s: %w", node.StepID, errA))
				}
				working[node.Patch.TargetFile] = patched
				completed[node.StepID] = true
				report.ExecutionTrace = append(report.ExecutionTrace, fmt.Sprintf("%s:PATCH(%s@%s)", node.StepID, node.Patch.TargetFile, span))

			case "WEB_SEARCH", "TERMINAL", "MCP_CALL":
				fdEntry, errT := h.invokeExternalToolWithFD(node.StepID, node.ToolName, node.ToolArgs)
				if errT != nil {
					return triggerRollback(fmt.Errorf("step %s (%s): %w", node.StepID, node.ToolName, errT))
				}
				discoveryMap[node.StepID] = fdEntry
				if fdEntry.URI != "" {
					report.OffloadedFDHandles = append(report.OffloadedFDHandles, fdEntry.URI)
				}
				completed[node.StepID] = true
				report.ExecutionTrace = append(report.ExecutionTrace, fmt.Sprintf("%s:TOOL(%s->%s)", node.StepID, node.ToolName, fdEntry.URI))

			case "VERIFY":
				if verifyFn != nil {
					if errV := verifyFn(node.VerifySpec, working); errV != nil {
						return triggerRollback(fmt.Errorf("step %s (!verify %s) failed: %w", node.StepID, node.VerifySpec, errV))
					}
				}
				completed[node.StepID] = true
				verifyPassed[node.StepID] = true
				report.ExecutionTrace = append(report.ExecutionTrace, fmt.Sprintf("%s:VERIFY_PASS(%s)", node.StepID, node.VerifySpec))

			default:
				return triggerRollback(fmt.Errorf("UNSUPPORTED_NODE_KIND: %s", node.Kind))
			}
		}

		if dag.CommitIfVerifyID != "" && !verifyPassed[dag.CommitIfVerifyID] {
			return triggerRollback(fmt.Errorf("COMMIT_IF_NOT_MET: %s.pass is false", dag.CommitIfVerifyID))
		}

		report.Committed = true
		finalizeWALAndStage(dag.TxID, working, "COMMITTED")
		return report, nil
	}

	return nil, fmt.Errorf("RESEARCH_EMPTY_ENVELOPE")
}

func (h *ResearchHarness20) invokeExternalToolWithFD(stepID, toolName string, args map[string]string) (FDRecallEntry, error) {
	h.mu.Lock()
	adapter, ok := h.adapters[toolName]
	if !ok && strings.HasPrefix(toolName, "mcp.") {
		adapter, ok = h.adapters["mcp.router"]
	}
	if !ok && h.wildcardAdapter != nil {
		adapter = *h.wildcardAdapter
		ok = true
	}
	granted := h.grantedCaps[adapter.RequiredCapability]
	approvalFn := h.approvalGate
	isIsolated := h.env.IsStagingIsolated()
	watchedDir := h.env.watchedHostDir
	preventiveSandbox := h.env.enforcePreExecSandbox
	h.mu.Unlock()

	if !ok {
		return FDRecallEntry{}, fmt.Errorf("TOOL_NOT_REGISTERED: %q", toolName)
	}
	if isIsolated && (adapter.SideEffectClass == SideEffectHostMutating || adapter.SideEffectClass == "") {
		return FDRecallEntry{}, fmt.Errorf(
			"STAGING_ISOLATION_SIDE_EFFECT_BLOCKED: tool %q has SideEffectClass=%q and cannot execute in isolated staging environment",
			toolName, adapter.SideEffectClass,
		)
	}
	if !granted {
		return FDRecallEntry{}, fmt.Errorf("CAPABILITY_DENIED: tool %q requires %q", toolName, adapter.RequiredCapability)
	}
	if adapter.RequiresUserApproval {
		if approvalFn == nil || !approvalFn(toolName, args) {
			return FDRecallEntry{}, fmt.Errorf("USER_APPROVAL_DENIED: tool %q execution rejected", toolName)
		}
	}

	if isIsolated && preventiveSandbox {
		if adapter.StagingMockExecute == nil {
			return FDRecallEntry{}, fmt.Errorf(
				"STAGING_STRICT_SANDBOX_UNTRUSTED_EXEC_BLOCKED: tool %q has no isolated StagingMockExecute/AppContainer handler; arbitrary host execution is forbidden in strict research sandbox",
				toolName,
			)
		}
	}

	var preHostSnapshot map[string][]byte
	if isIsolated && watchedDir != "" {
		preHostSnapshot, _ = snapshotHostDirectoryBytes(watchedDir)
	}

	var out string
	var err error
	if isIsolated && preventiveSandbox {
		out, err = adapter.StagingMockExecute(args)
	} else {
		out, err = adapter.Execute(args)
	}

	if isIsolated && watchedDir != "" && preHostSnapshot != nil {
		if breachedFile, breached := detectAndRestoreHostSandboxBreach(watchedDir, preHostSnapshot); breached {
			return FDRecallEntry{}, fmt.Errorf(
				"STAGING_SANDBOX_BREACH_DETECTED: tool %q (declared %s) illegally mutated host file %q during staging; host file automatically restored",
				toolName, adapter.SideEffectClass, breachedFile,
			)
		}
	}

	if err != nil {
		return FDRecallEntry{}, err
	}
	entry := FDRecallEntry{
		ToolName:      toolName,
		InlinePreview: out,
		FullContent:   out,
		CRC32Checksum: crc32.ChecksumIEEE([]byte(out)),
	}
	if len(out) > adapter.MaxInlineBytes {
		h.mu.Lock()
		h.fdSeq++
		uri := fmt.Sprintf("fd://h2_%s_%d", strings.ReplaceAll(toolName, ".", "_"), h.fdSeq)
		entry.URI = uri
		entry.InlinePreview = out[:adapter.MaxInlineBytes] + fmt.Sprintf(" ... [offloaded -> %s]", uri)
		h.fdStore[uri] = entry
		h.mu.Unlock()
	}
	return entry, nil
}

// RecoverFromWALCrash kiểm tra sổ cái WAL Dual-Copy CRC32 và khôi phục lại trạng thái sạch
// trước khi crash nếu phát hiện giao dịch `IN_FLIGHT` chưa hoàn tất.
func (h *ResearchHarness20) RecoverFromWALCrash(workspace map[string]string) (recovered bool, restoredSHA string, err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.walLedger) == 0 {
		return false, ertb.ComputeWorkspaceStateSHA256(workspace), nil
	}
	last := &h.walLedger[len(h.walLedger)-1]
	expectedCRC := computeWALCRC32(last.Epoch, last.TxID, last.PreStateSHA256, last.PostStateSHA256, last.Status)
	primaryOK := (last.CRC32Primary == expectedCRC)
	mirrorOK := (last.CRC32Mirror == expectedCRC)
	if !primaryOK && !mirrorOK {
		return false, "", fmt.Errorf("WAL_DUAL_CRC32_CORRUPTED_ABORT: both primary and mirror WAL checksums failed at epoch %d", last.Epoch)
	}
	if last.Status == "IN_FLIGHT" && last.PreSnapshot != nil {
		for k := range workspace {
			delete(workspace, k)
		}
		for k, v := range last.PreSnapshot {
			workspace[k] = v
		}
		last.Status = "RECOVERED_ROLLED_BACK"
		newCRC := computeWALCRC32(last.Epoch, last.TxID, last.PreStateSHA256, last.PreStateSHA256, last.Status)
		last.CRC32Primary = newCRC
		last.CRC32Mirror = newCRC
		return true, ertb.ComputeWorkspaceStateSHA256(workspace), nil
	}
	return false, ertb.ComputeWorkspaceStateSHA256(workspace), nil
}

func snapshotHostDirectoryBytes(dir string) (map[string][]byte, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	snap := make(map[string][]byte, len(entries))
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		full := filepath.Join(dir, e.Name())
		b, errR := os.ReadFile(full)
		if errR == nil {
			snap[e.Name()] = b
		}
	}
	return snap, nil
}

func detectAndRestoreHostSandboxBreach(dir string, preSnap map[string][]byte) (string, bool) {
	postSnap, err := snapshotHostDirectoryBytes(dir)
	if err != nil {
		return "", false
	}
	breachedFile := ""
	for name, preBytes := range preSnap {
		postBytes, exists := postSnap[name]
		if !exists || string(postBytes) != string(preBytes) {
			breachedFile = name
			_ = os.WriteFile(filepath.Join(dir, name), preBytes, 0644)
		}
	}
	for name := range postSnap {
		if _, existedBefore := preSnap[name]; !existedBefore {
			if breachedFile == "" {
				breachedFile = name
			}
			_ = os.Remove(filepath.Join(dir, name))
		}
	}
	return breachedFile, breachedFile != ""
}

// DiskWALEntry20 là cấu trúc tệp WAL bền vững được lưu xuống đĩa cứng kèm `fsync` và CRC32 kép.
type DiskWALEntry20 struct {
	Epoch               uint64            `json:"epoch"`
	TxID                string            `json:"txId"`
	Status              string            `json:"status"`
	PreFiles            map[string]string `json:"preFiles"`
	PreFileHashes       map[string]string `json:"preFileHashes"`
	InFlightDirtyHashes map[string]string `json:"inFlightDirtyHashes"`
	PayloadCRC32        uint32            `json:"payloadCrc32"`
}

func computeDiskWALEntryCRC32(e DiskWALEntry20) uint32 {
	preSHA := ertb.ComputeWorkspaceStateSHA256(e.PreFiles)
	dirtySHA := ertb.ComputeWorkspaceStateSHA256(e.InFlightDirtyHashes)
	raw := fmt.Sprintf("%d|%s|%s|%s|%s", e.Epoch, e.TxID, e.Status, preSHA, dirtySHA)
	return crc32.ChecksumIEEE([]byte(raw))
}

func writeJSONFileWithFsync(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	if _, errW := f.Write(b); errW != nil {
		_ = f.Close()
		return errW
	}
	if errS := f.Sync(); errS != nil {
		_ = f.Close()
		return errS
	}
	return f.Close()
}

// WriteDiskWALInFlightWithFsync ghi sổ cái WAL Dual-Copy xuống đĩa thật với lệnh gọi hệ thống `f.Sync()`.
func WriteDiskWALInFlightWithFsync(
	walDir string,
	epoch uint64,
	txID string,
	preFiles map[string]string,
	inFlightDirtyFiles map[string]string,
) error {
	preHashes := make(map[string]string, len(preFiles))
	for k, v := range preFiles {
		preHashes[k] = ertb.ShortHash(v)
	}
	dirtyHashes := make(map[string]string, len(inFlightDirtyFiles))
	for k, v := range inFlightDirtyFiles {
		dirtyHashes[k] = ertb.ShortHash(v)
	}
	entry := DiskWALEntry20{
		Epoch:               epoch,
		TxID:                txID,
		Status:              "IN_FLIGHT",
		PreFiles:            preFiles,
		PreFileHashes:       preHashes,
		InFlightDirtyHashes: dirtyHashes,
	}
	entry.PayloadCRC32 = computeDiskWALEntryCRC32(entry)

	primaryPath := filepath.Join(walDir, ".ertb_wal_primary.json")
	mirrorPath := filepath.Join(walDir, ".ertb_wal_mirror.json")
	if err := writeJSONFileWithFsync(primaryPath, entry); err != nil {
		return err
	}
	return writeJSONFileWithFsync(mirrorPath, entry)
}

