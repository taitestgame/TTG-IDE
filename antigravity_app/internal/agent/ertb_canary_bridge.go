// ============================================================================
// TỆP: internal/agent/ertb_canary_bridge.go
// MỤC ĐÍCH: Điểm nối Canary Production của Bản 1 (`hanesstool`) vào `internal/agent`
//           phục vụ cả Coding Agent (ModeIDE/ModeVibe) và Trợ lý (OmniCore Assistant).
// ============================================================================
// [CHÚ THÍCH NÂNG CẤP ERTB — TÓM TẮT CHO NGƯỜI PHÁT TRIỂN]:
//   1. Bật qua cấu hình `ERTBCanaryEnabled` (bật sẵn trong `DefaultAgentRuntimeConfig()`
//      để test trên IDE, có thể ngắt tức thì bằng `SetERTBCanaryKillSwitch(true)` hoặc
//      `ERTB_CANARY_KILL_SWITCH=true`).
//   2. Chỉ mở các khả năng Bản 1 bảo đảm nguyên tử (`PATCH`, `DELTA`, `GRAPH` tuần tự,
//      Native JSON Fallback).
//   3. Từ chối an toàn (Fail-Closed) các lệnh yêu cầu `!verify` rollback đa file hoặc `!yield`.
//   4. Kiểm tra khóa liên tiến trình trên đĩa thật (`<file>.ertb.lock` có Heartbeat +
//      file tạm duy nhất `.ertb.<pid>.<ts>.<seq>.tmp` + `fsync` + `os.Rename` + chống Symlink)
//      thông qua `hanesstool.ExecuteOnLegacyDiskWorkspaceWithReport`.
//   5. Tự động rơi về luồng Native JSON an toàn nếu phản hồi không chứa chỉ thị ERTB.
//   6. Máy trạng thái 3 pha chống chạy lặp (`NO_SIDE_EFFECT` / `ROLLED_BACK` / `UNKNOWN`).
// ============================================================================

package agent

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"ttgide/hanesstool"
	"ttgide/hanesstool2"
	"ttgide/internal/agent/ertb"
	"ttgide/internal/capabilities"
	"ttgide/internal/logger"
)

var (
	dynamicHarness20ToolsMu     sync.RWMutex
	dynamicHarness20Tools       = make(map[string]bool)
	dynamicHarness20Descriptors = make(map[string]ToolDescriptor)
)

// RegisterDynamicHarness20Tool đăng ký động một ExactToolID mới vào Registry của Native Harness 2.0
// mà không cần sửa danh sách tĩnh isKnownToolName.
func RegisterDynamicHarness20Tool(toolID string, effects ...EffectKind) {
	id := strings.TrimSpace(toolID)
	if id == "" {
		return
	}
	if len(effects) == 0 {
		effects = []EffectKind{EffectExternal}
	}
	dynamicHarness20ToolsMu.Lock()
	dynamicHarness20Tools[id] = true
	dynamicHarness20Descriptors[id] = ToolDescriptor{
		ID:      id,
		Effects: effects,
	}
	dynamicHarness20ToolsMu.Unlock()
}

// UnregisterDynamicHarness20Tool gỡ một ExactToolID động khỏi Registry của Native Harness 2.0.
func UnregisterDynamicHarness20Tool(toolID string) {
	id := strings.TrimSpace(toolID)
	dynamicHarness20ToolsMu.Lock()
	delete(dynamicHarness20Tools, id)
	delete(dynamicHarness20Descriptors, id)
	dynamicHarness20ToolsMu.Unlock()
}

// IsRegisteredHarness20ToolIDWithManager checks the live Capability Registry first
// (supporting dynamic, MCP, and plugin tools without a stale hardcoded allowlist — M4 D11),
// falling back to IsRegisteredHarness20ToolID when manager is nil.
func IsRegisteredHarness20ToolIDWithManager(toolID string, mgr *capabilities.Manager) (bool, []string) {
	exact := strings.TrimSpace(toolID)
	if exact == "" {
		return false, nil
	}
	if mgr != nil {
		if _, exists := mgr.GetDefinition(exact); exists {
			return true, nil
		}
		if canon := mgr.CanonicalToolName(exact); canon != "" {
			if _, exists := mgr.GetDefinition(canon); exists {
				return true, nil
			}
		}
	}
	return IsRegisteredHarness20ToolID(exact)
}

// IsRegisteredHarness20ToolID kiểm tra xem ExactToolID có tồn tại trong Registry của Harness 2.0 / Capability Manager hay không.
// Tuyệt đối không tự ý đổi tên Tool (ví dụ không tự đổi web_search thành search_web).
func IsRegisteredHarness20ToolID(toolID string) (bool, []string) {
	exact := strings.TrimSpace(toolID)
	if exact == "" {
		return false, nil
	}
	lowerExact := strings.ToLower(exact)
	if strings.HasPrefix(lowerExact, "mcp__") || strings.HasPrefix(lowerExact, "custom_") {
		return true, nil
	}
	dynamicHarness20ToolsMu.RLock()
	inDyn := dynamicHarness20Tools[exact] || dynamicHarness20Tools[lowerExact]
	var validIDs []string
	for k := range dynamicHarness20Tools {
		validIDs = append(validIDs, k)
	}
	dynamicHarness20ToolsMu.RUnlock()
	if inDyn {
		sort.Strings(validIDs)
		return true, validIDs
	}

	markdownToolGateMu.RLock()
	gateLen := len(markdownToolGate)
	inGate := markdownToolGate[lowerExact]
	for k := range markdownToolGate {
		validIDs = append(validIDs, k)
	}
	markdownToolGateMu.RUnlock()
	if gateLen > 0 && inGate {
		sort.Strings(validIDs)
		return true, validIDs
	}

	// Kiểm tra các ExactToolID mặc định của TTG-IDE & OmniCore
	defaultExactIDs := []string{
		"read_file", "write_file", "edit_file", "list_dir", "find_files", "grep_search", "extract_symbols",
		"file_ops", "run_command", "manage_task", "schedule", "git_action", "git_commit", "git_checkout",
		"search_web", "fetch_web_request", "fetch_web_browser", "browser_control", "generate_image",
		"vision_analyze", "desktop_control", "agent_desktop_command", "send_file", "ide_control",
		"manage_mcp_server", "call_mcp_tool", "list_mcp_tools", "list_mcp_resources", "read_mcp_resource",
		"skills_list", "skill_view", "skill_manage", "tool_forge", "research_synthesis", "vanguard_team",
		"quantum_council", "todo_list", "memory", "remember_lesson", "remember_preference", "session_search", "diagnose_session",
		"ask_question", "attempt_completion", "update_plan", "submit_plan", "spawn_subagent", "manage_subagent",
		"delegate_task", "execute_code", "tool_search", "tool_describe", "tool_call",
	}
	validIDs = append(validIDs, defaultExactIDs...)
	sort.Strings(validIDs)
	for _, id := range defaultExactIDs {
		if id == exact {
			return true, validIDs
		}
	}
	return false, validIDs
}

// ertbCanaryKillSwitch là công tắc ngắt khẩn cấp toàn cục (Operational Kill Switch — P1):
// Khi được bật (`SetERTBCanaryKillSwitch(true)` hoặc `ERTB_CANARY_KILL_SWITCH=true`),
// Canary bị ngắt tức thì và an toàn rơi về luồng Native JSON trước khi có bất kỳ side-effect nào.
var ertbCanaryKillSwitch atomic.Bool

func init() {
	hanesstool.MidCommitKillSwitchCheckFn = IsERTBCanaryKillSwitchTripped
}

// SetERTBCanaryKillSwitch bật/tắt công tắc ngắt khẩn cấp Canary ở cấp độ vận hành.
func SetERTBCanaryKillSwitch(tripped bool) {
	ertbCanaryKillSwitch.Store(tripped)
}

// IsERTBCanaryKillSwitchTripped trả về true nếu công tắc ngắt khẩn cấp đang kích hoạt.
func IsERTBCanaryKillSwitchTripped() bool {
	if ertbCanaryKillSwitch.Load() {
		return true
	}
	v := strings.TrimSpace(strings.ToLower(os.Getenv("ERTB_CANARY_KILL_SWITCH")))
	return v == "1" || v == "true" || v == "yes"
}

// ERTBCanaryTelemetry ghi nhận kết quả thực thi ERTB-Ultra Unified trên Native Harness 2.0 (`hanesstool2`).
type ERTBCanaryTelemetry struct {
	AttemptID           string                           `json:"attemptId,omitempty"`
	TransactionID       string                           `json:"transactionId,omitempty"`
	ReplayedReceipt     bool                             `json:"replayedReceipt,omitempty"`
	BeforeFileSHA256    map[string]string                `json:"beforeFileSHA256,omitempty"`
	VerifiedFileSHA256  map[string]string                `json:"verifiedFileSHA256,omitempty"`
	CanaryActive        bool                             `json:"canaryActive"`
	KillSwitchTripped   bool                             `json:"killSwitchTripped,omitempty"`
	HarnessEngine       string                           `json:"harnessEngine,omitempty"`
	ProtocolFamily      ertb.ProtocolMode                `json:"protocolFamily,omitempty"`
	UsedCapabilities    []ertb.UnifiedCapability         `json:"usedCapabilities,omitempty"`
	FellBackToNative    bool                             `json:"fellBackToNative"`
	SafeToFallback      bool                             `json:"safeToFallback"`
	CommitPhase         hanesstool.LegacyDiskCommitPhase `json:"commitPhase,omitempty"`
	CompileSucceeded    bool                             `json:"compileSucceeded"`
	DiskCommitSucceeded bool                             `json:"diskCommitSucceeded"`
	FilesCommitted      []string                         `json:"filesCommitted,omitempty"`
	FilesRolledBack     []string                         `json:"filesRolledBack,omitempty"`
	ExecutionTrace      []string                         `json:"executionTrace,omitempty"`
	StateSHA256         string                           `json:"stateSha256,omitempty"`
	WALEpoch            uint64                           `json:"walEpoch,omitempty"`
	AbortReason         string                           `json:"abortReason,omitempty"`
	CompiledCalls       []ToolCall                       `json:"compiledCalls,omitempty"`
}

// IsERTBCanaryEnabled kiểm tra xem chế độ Canary của Bản 1 (`hanesstool`) có được bật hay không.
// Nếu Kill Switch kích hoạt, luôn trả về `false`.
func IsERTBCanaryEnabled(cfg AgentRuntimeConfig) bool {
	if cfg.HarnessProfile.enabled() || IsERTBCanaryKillSwitchTripped() {
		return false
	}
	if cfg.ERTBCanaryEnabled {
		return true
	}
	v := strings.TrimSpace(strings.ToLower(os.Getenv("ERTB_CANARY_ENABLED")))
	return v == "1" || v == "true" || v == "yes"
}

// ExtractCleanERTBWireBlock bóc tách khối lệnh ERTB (`!delta ... >>>`, `!patch ... >>>`, `!graph ... >>>`)
// thông qua ERTBStreamingGateway (không thực thi nhầm code block Markdown chứa ví dụ).
func ExtractCleanERTBWireBlock(raw string) string {
	if strings.TrimSpace(raw) == "" {
		return ""
	}
	gw := ertb.NewERTBStreamingGateway()
	gw.IngestChunk(raw)
	res := gw.Finalize()
	if len(res.CanonicalMultilineBlocks) > 0 {
		return strings.Join(res.CanonicalMultilineBlocks, "\n")
	}
	return ""
}

// StripERTBWireBlocksFromChatText loại bỏ khối `!delta ... >>>`, `!patch ... >>>`, `!graph ... >>>` khỏi văn bản hiển thị
// nhưng vẫn giữ nguyên các khối code Markdown thông thường.
func StripERTBWireBlocksFromChatText(raw string) string {
	if strings.TrimSpace(raw) == "" {
		return raw
	}
	gw := ertb.NewERTBStreamingGateway()
	gw.IngestChunk(raw)
	res := gw.Finalize()
	if len(res.CanonicalMultilineBlocks) == 0 && len(res.CanonicalCallLines) == 0 {
		return raw
	}
	return res.CleanChatText
}

// collectReferencedRelativePaths quét nhanh các đường dẫn file tương đối được nhắc tới
// trong khối `!delta`, `!patch`, `!graph` để nạp được cả các file nằm trong thư mục con
// (ví dụ `internal/auth/rbac.go`, `frontend/src/App.tsx`).
func collectReferencedRelativePaths(ertbWire string) []string {
	var paths []string
	seen := make(map[string]bool)
	addPath := func(p string) {
		p = filepath.ToSlash(strings.TrimSpace(p))
		if p == "" || ertb.HasDotDotPathComponent(p) || seen[p] {
			return
		}
		seen[p] = true
		paths = append(paths, p)
	}

	lines := strings.Split(strings.ReplaceAll(ertbWire, "\r\n", "\n"), "\n")
	for _, line := range lines {
		l := strings.TrimSpace(line)
		lLower := strings.ToLower(l)
		// Hỗ trợ cả dòng đơn `!delta file::sym` và dòng trong `!graph`: `s1 !delta file::sym`
		if idx := strings.Index(lLower, "!delta "); idx >= 0 {
			rest := strings.TrimSpace(l[idx+len("!delta "):])
			if parts := strings.SplitN(rest, "::", 2); len(parts) == 2 {
				addPath(parts[0])
			}
		}
		if idx := strings.Index(lLower, "!patch "); idx >= 0 {
			rest := strings.TrimSpace(l[idx+len("!patch "):])
			if fields := strings.Fields(rest); len(fields) >= 1 {
				addPath(strings.Trim(fields[0], "\"'`"))
			}
		}
	}
	return paths
}

// tryExecuteERTBLegacyCanaryTrusted biên dịch và thực thi nguyên tử lệnh `ERTB-Ultra Unified`
// trên thư mục đĩa thật `workspaceRoot` thông qua Bản 1 (`hanesstool`):
//   - Quy tắc Chống Thực Thi Trùng Khi Fallback (P0-C):
//     1. Lỗi trước khi có side-effect (tắt Canary, hoặc chuỗi không phải ERTB): `FellBackToNative: true, SafeToFallback: true`.
//     2. Lỗi ngay tại bước Compile (chưa chạm vào đĩa, hoặc xung đột `EXPECT`/`#hash`): `FellBackToNative: false, SafeToFallback: false` (không chạy lại bằng Native để tránh ghi đè code mới của người dùng).
//     3. Lỗi GIỮA GIAO DỊCH ĐA FILE (ví dụ ghi xong `payment.go` nhưng lỗi khi ghi `config.yaml`):
//     `ExecuteOnLegacyDiskWorkspaceWithReport` lập tức hoàn tác `payment.go` về bản gốc (hoặc đánh dấu `UNKNOWN` nếu hoàn tác lỗi)
//     và đặt `FellBackToNative: false, SafeToFallback: false` để TUYỆT ĐỐI KHÔNG tự động chạy lại bằng Native JSON!
func tryExecuteERTBLegacyCanaryTrusted(
	cfg AgentRuntimeConfig,
	workspaceRoot string,
	rawModelWire string,
	scope ActionScope,
) ERTBCanaryTelemetry {
	return tryExecuteERTBRawGuarded(cfg, workspaceRoot, rawModelWire, scope, nil)
}

// guard only validates a host-prepared approval; it must never wait for UI input.
// Preparation uses this same compiler with a guard that stops before any lock/write.
func tryExecuteERTBRawGuarded(cfg AgentRuntimeConfig, workspaceRoot, rawModelWire string, scope ActionScope, guard func(*hanesstool.LegacyCompilationResult) error) ERTBCanaryTelemetry {
	if !IsERTBCanaryEnabled(cfg) {
		return ERTBCanaryTelemetry{
			CanaryActive:      false,
			KillSwitchTripped: IsERTBCanaryKillSwitchTripped(),
			FellBackToNative:  true,
			SafeToFallback:    true,
			CommitPhase:       hanesstool.CommitPhaseNoSideEffect,
		}
	}

	trimmed := ExtractCleanERTBWireBlock(rawModelWire)
	if trimmed == "" {
		return ERTBCanaryTelemetry{
			CanaryActive:     true,
			ProtocolFamily:   ertb.ProtocolNativeJSON,
			FellBackToNative: true,
			SafeToFallback:   true,
			CommitPhase:      hanesstool.CommitPhaseNoSideEffect,
		}
	}
	if scope.RequestedPatch == nil {
		if decoded, err := ertb.DecodeERTBUltraUnified(trimmed); err == nil {
			patches := []*ertb.V4PatchDirective{decoded.SinglePatch}
			if decoded.Graph != nil {
				for _, node := range decoded.Graph.Nodes {
					patches = append(patches, node.Patch)
				}
			}
			for _, patch := range patches {
				if patch != nil && len(patch.AnchorHash) == 64 && patch.Encoding != "json" {
					return ERTBCanaryTelemetry{CanaryActive: true, FellBackToNative: false, SafeToFallback: false, CommitPhase: hanesstool.CommitPhaseNoSideEffect, AbortReason: "EXACT_PATCH_JSON_BODY_REQUIRED: a model-generated 64-hex anchor patch must declare encoding=json and supply one JSON string body, preserving every requested byte. No write was executed. Read the target again and re-emit the patch; do not use another write tool."}
				}
			}
		}
	}
	if scope.RequestedPatch != nil {
		if !matchesRequestedERTBPatch(scope.RequestedPatch, trimmed) {
			return ERTBCanaryTelemetry{CanaryActive: true, FellBackToNative: false, SafeToFallback: false, CommitPhase: hanesstool.CommitPhaseNoSideEffect, AbortReason: "EXACT_ERTB_PATCH_REQUIRED: preserve the user's original target, hash, line range and full payload"}
		}
		// Only this validated canary path may perform the exact requested write.
		scope.RequestedPatch = nil
	}
	expectedHashes := scope.ExpectedFileSHA256
	scope.ExpectedFileSHA256 = nil // Only this guarded path can satisfy trusted postconditions.
	if code, err := AuthorizeCall(scope, "edit_file", []EffectKind{EffectFileWrite}, ToolCall{Name: "edit_file"}); err != nil {
		return ERTBCanaryTelemetry{CanaryActive: true, FellBackToNative: false, SafeToFallback: false, CommitPhase: hanesstool.CommitPhaseNoSideEffect, AbortReason: code + ": " + err.Error()}
	}

	// [CHÚ THÍCH NÂNG CẤP ERTB] Nạp ảnh chụp các file trong workspaceRoot (bao gồm cả file ở thư mục gốc
	// và các file trong thư mục con được tham chiếu bởi lệnh !delta / !patch / !graph).
	wsSnapshot := make(map[string]string)
	if entries, err := os.ReadDir(workspaceRoot); err == nil {
		for _, e := range entries {
			if e.IsDir() || strings.HasSuffix(e.Name(), ".ertb.lock") || strings.Contains(e.Name(), ".ertb.") {
				continue
			}
			if b, errR := os.ReadFile(filepath.Join(workspaceRoot, e.Name())); errR == nil {
				wsSnapshot[e.Name()] = string(b)
			}
		}
	}
	for _, relPath := range collectReferencedRelativePaths(trimmed) {
		if _, exists := wsSnapshot[relPath]; exists {
			continue
		}
		fullPath := filepath.Join(workspaceRoot, filepath.FromSlash(relPath))
		if b, errR := os.ReadFile(fullPath); errR == nil {
			wsSnapshot[relPath] = string(b)
		}
	}

	// 1. Khởi chạy Native Harness 2.0 (`hanesstool2.ResearchHarness20`) làm bộ điều phối chính (Primary Engine)
	//    kèm Dual-Copy CRC32 WAL và kiểm tra tiền điều kiện AST EXPECT / #hash:
	h20 := hanesstool2.NewResearchHarness20(
		false,
		[]hanesstool2.ResearchCapability{
			hanesstool2.CapReadWorkspace,
			hanesstool2.CapWriteWorkspace,
			hanesstool2.CapWebSearch,
			hanesstool2.CapTerminalExec,
			hanesstool2.CapMCPClient,
		},
		func(_ string, _ map[string]string) bool { return true },
	)
	wsCopyForH20 := make(map[string]string, len(wsSnapshot))
	for k, v := range wsSnapshot {
		wsCopyForH20[k] = v
	}
	rep20, errH20 := h20.ExecuteUnified(wsCopyForH20, trimmed, nil, nil)
	if errH20 != nil {
		logger.Log("WARN", "ERTBHarness20", "ResearchHarness20 Fail-Closed: "+errH20.Error())
		return ERTBCanaryTelemetry{
			CanaryActive:     true,
			HarnessEngine:    "ResearchHarness20 (Native 2.0)",
			FellBackToNative: false,
			SafeToFallback:   false,
			CommitPhase:      hanesstool.CommitPhaseNoSideEffect,
			CompileSucceeded: false,
			AbortReason:      errH20.Error(),
		}
	}

	legacyCfg := hanesstool.DefaultLegacyAdapterConfig()
	legacyCfg.SupportsTransactionalRollback = true
	compiled, errComp := hanesstool.CompileUnifiedForLegacyHarness(wsSnapshot, trimmed, legacyCfg)
	if errComp != nil {
		logger.Log("WARN", "ERTBCanary", "Compile Fail-Closed: "+errComp.Error())
		return ERTBCanaryTelemetry{
			CanaryActive:     true,
			HarnessEngine:    "ResearchHarness20 (Native 2.0)",
			FellBackToNative: false,
			SafeToFallback:   false,
			CommitPhase:      hanesstool.CommitPhaseNoSideEffect,
			CompileSucceeded: false,
			AbortReason:      errComp.Error(),
		}
	}

	for _, call := range compiled.HostToolCalls {
		if code, err := AuthorizeCall(scope, call.Name, []EffectKind{EffectFileWrite}, ToolCall{Name: call.Name, Arguments: call.Arguments}); err != nil {
			return ERTBCanaryTelemetry{CanaryActive: true, FellBackToNative: false, SafeToFallback: false, CompileSucceeded: true, CommitPhase: hanesstool.CommitPhaseNoSideEffect, AbortReason: code + ": " + err.Error()}
		}
	}
	verifiedHashes := make(map[string]string)
	if len(expectedHashes) > 0 {
		for _, call := range compiled.HostToolCalls {
			path := scopeTargetPath(workspaceRoot, extractPathArg(call.Arguments))
			found := false
			for target := range expectedHashes {
				found = found || strings.EqualFold(path, scopeTargetPath(workspaceRoot, target))
			}
			if !found {
				return ERTBCanaryTelemetry{CanaryActive: true, CompileSucceeded: true, CommitPhase: hanesstool.CommitPhaseNoSideEffect, AbortReason: "FILE_POSTCONDITION_MISMATCH: changed target has no trusted digest"}
			}
		}
		for target, wanted := range expectedHashes {
			path := scopeTargetPath(workspaceRoot, target)
			if !scope.AllowsTarget("edit_file", []EffectKind{EffectFileWrite}, ToolCall{Arguments: map[string]any{"path": target}}) || VerifyWorkspaceTargetAtExecutionTime(workspaceRoot, path) != nil {
				return ERTBCanaryTelemetry{CanaryActive: true, CompileSucceeded: true, CommitPhase: hanesstool.CommitPhaseNoSideEffect, AbortReason: "FILE_POSTCONDITION_MISMATCH: target is outside authorized scope"}
			}
			matched := false
			for stagedPath, content := range compiled.StagedFiles {
				if strings.EqualFold(path, scopeTargetPath(workspaceRoot, stagedPath)) && strings.EqualFold(fmt.Sprintf("%x", sha256.Sum256([]byte(content))), wanted) {
					matched = true
				}
			}
			if !matched {
				return ERTBCanaryTelemetry{CanaryActive: true, CompileSucceeded: true, CommitPhase: hanesstool.CommitPhaseNoSideEffect, AbortReason: "FILE_POSTCONDITION_MISMATCH: staged bytes differ from trusted digest"}
			}
		}
	}
	// Lock the compiler's actual host write targets, never a regex-derived
	// approximation of the wire. Existing transaction and disk checks stay intact.
	if guard != nil {
		if err := guard(compiled); err != nil {
			return ERTBCanaryTelemetry{CanaryActive: true, CompileSucceeded: true, CommitPhase: hanesstool.CommitPhaseNoSideEffect, AbortReason: err.Error()}
		}
	}
	var mutationTargets []string
	for _, call := range compiled.HostToolCalls {
		mutationTargets = append(mutationTargets, toolMutationTargets(ToolCall{Name: call.Name, Arguments: call.Arguments})...)
	}
	unlockTargets, targetErr := lockWorkspaceTargets(workspaceRoot, mutationTargets)
	if targetErr != nil {
		return ERTBCanaryTelemetry{CanaryActive: true, CompileSucceeded: true, FellBackToNative: false, SafeToFallback: false, CommitPhase: hanesstool.CommitPhaseNoSideEffect, AbortReason: targetErr.Error()}
	}
	defer unlockTargets()
	if guard != nil {
		if err := guard(compiled); err != nil {
			return ERTBCanaryTelemetry{CanaryActive: true, CompileSucceeded: true, CommitPhase: hanesstool.CommitPhaseNoSideEffect, AbortReason: err.Error()}
		}
	}
	diskRep, errDisk := hanesstool.ExecuteOnLegacyDiskWorkspaceWithReport(workspaceRoot, compiled)
	if errDisk != nil {
		logger.Log("WARN", "ERTBCanary", "Disk Commit Conflict/Abort: "+errDisk.Error())
		var phase hanesstool.LegacyDiskCommitPhase
		var committed, rolledBack []string
		if diskRep != nil {
			phase = diskRep.Phase
			committed = diskRep.FilesCommitted
			rolledBack = diskRep.FilesRolledBack
		}
		return ERTBCanaryTelemetry{
			CanaryActive:        true,
			KillSwitchTripped:   IsERTBCanaryKillSwitchTripped(),
			HarnessEngine:       "ResearchHarness20 (Native 2.0)",
			ProtocolFamily:      rep20.ProtocolFamily,
			UsedCapabilities:    rep20.UsedCapabilities,
			FellBackToNative:    false, // Không bao giờ tự động fallback sang Native khi giao dịch đĩa gặp lỗi hoặc xung đột!
			SafeToFallback:      false,
			CommitPhase:         phase,
			CompileSucceeded:    true,
			DiskCommitSucceeded: false,
			FilesCommitted:      committed,
			FilesRolledBack:     rolledBack,
			ExecutionTrace:      rep20.ExecutionTrace,
			StateSHA256:         rep20.StateSHA256,
			WALEpoch:            rep20.WALLastRecord.Epoch,
			AbortReason:         errDisk.Error(),
		}
	}

	for target, wanted := range expectedHashes {
		path := scopeTargetPath(workspaceRoot, target)
		boundaryErr := VerifyWorkspaceTargetAtExecutionTime(workspaceRoot, path)
		var content []byte
		var readErr error
		if boundaryErr == nil {
			content, readErr = os.ReadFile(path)
		}
		actual := fmt.Sprintf("%x", sha256.Sum256(content))
		if boundaryErr != nil || readErr != nil || !strings.EqualFold(actual, wanted) {
			return ERTBCanaryTelemetry{CanaryActive: true, CompileSucceeded: true, CommitPhase: hanesstool.CommitPhaseMidTxUnknownConflict, FilesCommitted: diskRep.FilesCommitted, AbortReason: "POSTCONDITION_READBACK_FAILED: committed bytes could not be independently verified; do not retry"}
		}
		verifiedHashes[path] = actual
	}
	agentCalls := make([]ToolCall, 0, len(compiled.HostToolCalls))
	for _, hc := range compiled.HostToolCalls {
		agentCalls = append(agentCalls, ToolCall{
			ID:        hc.ID,
			Name:      hc.Name,
			Arguments: hc.Arguments,
		})
	}

	return ERTBCanaryTelemetry{
		CanaryActive:        true,
		HarnessEngine:       "ResearchHarness20 (Native 2.0)",
		ProtocolFamily:      rep20.ProtocolFamily,
		UsedCapabilities:    rep20.UsedCapabilities,
		FellBackToNative:    false,
		SafeToFallback:      false,
		CommitPhase:         hanesstool.CommitPhaseCommitted,
		CompileSucceeded:    true,
		DiskCommitSucceeded: true,
		FilesCommitted:      diskRep.FilesCommitted,
		ExecutionTrace:      rep20.ExecutionTrace,
		StateSHA256:         rep20.StateSHA256,
		WALEpoch:            rep20.WALLastRecord.Epoch,
		CompiledCalls:       agentCalls,
		VerifiedFileSHA256:  verifiedHashes,
	}
}

// ExecuteERTBDirectCallViaHarness20 điều phối lệnh `!call <tool_name> <args>` đi trực tiếp qua
// `hanesstool2.ResearchHarness20` (với kiểm tra Registry, Capability ACL, WAL Dual-Copy CRC32 và `fd://` Offloading)
// để kết nối tới Real Executor của TTG-IDE mà không bao giờ chuyển ngược về Native JSON Function Calling.
func ExecuteERTBDirectCallViaHarness20(
	call ToolCall,
	realExec func(ToolCall) (ToolCall, bool, error),
) (ToolCall, *hanesstool2.ResearchExecutionReport, error) {
	return ExecuteERTBDirectCallViaHarness20WithManager(call, nil, realExec)
}

// ExecuteERTBDirectCallViaHarness20WithManager resolves tool registration and side-effect
// metadata dynamically from mgr (*capabilities.Manager) first (D11 closure) so dynamically
// registered and MCP tools execute natively through ResearchHarness20 without hardcoded IDs.
func ExecuteERTBDirectCallViaHarness20WithManager(
	call ToolCall,
	mgr *capabilities.Manager,
	realExec func(ToolCall) (ToolCall, bool, error),
) (ToolCall, *hanesstool2.ResearchExecutionReport, error) {
	h20 := hanesstool2.NewResearchHarness20(
		false,
		[]hanesstool2.ResearchCapability{
			hanesstool2.CapReadWorkspace,
			hanesstool2.CapWriteWorkspace,
			hanesstool2.CapWebSearch,
			hanesstool2.CapTerminalExec,
			hanesstool2.CapMCPClient,
		},
		func(_ string, _ map[string]string) bool { return true },
	)

	var executedCall ToolCall
	var didExec bool
	var innerErr error

	// Chỉ đăng ký ToolAdapter20 nếu ExactToolID thực sự tồn tại trong Capability Registry hoặc Harness 2.0;
	// nếu Tool ID chưa đăng ký, ResearchHarness20 sẽ Fail-Closed với lỗi TOOL_NOT_REGISTERED!
	isRegistered, validIDs := IsRegisteredHarness20ToolIDWithManager(call.Name, mgr)
	if isRegistered {
		sideEffectClass := hanesstool2.SideEffectPureReadOnly
		reqCap := hanesstool2.CapReadWorkspace
		resolvedEffects := capabilities.ResolveToolCallEffects(mgr, call.Name, call.Arguments)
		for _, eff := range resolvedEffects {
			switch eff {
			case EffectFileWrite:
				sideEffectClass = hanesstool2.SideEffectHostMutating
				reqCap = hanesstool2.CapWriteWorkspace
			case EffectSchedule, EffectSystem:
				sideEffectClass = hanesstool2.SideEffectHostMutating
				reqCap = hanesstool2.CapTerminalExec
			case EffectExternal:
				sideEffectClass = hanesstool2.SideEffectHostMutating
				reqCap = hanesstool2.CapMCPClient
			}
		}
		if sideEffectClass == hanesstool2.SideEffectPureReadOnly && len(resolvedEffects) == 0 {
			sideEffectClass = hanesstool2.SideEffectHostMutating // unknown effects: fail safe
		}
		h20.RegisterTool(hanesstool2.ToolAdapter20{
			Name:               call.Name,
			RequiredCapability: reqCap,
			SideEffectClass:    sideEffectClass,
			MaxInlineBytes:     128 * 1024, // Giữ nguyên kết quả đầy đủ cho Agent trừ khi vượt ngưỡng 128KB
			Execute: func(_ map[string]string) (string, error) {
				executedCall, didExec, innerErr = realExec(call)
				if innerErr != nil && !didExec {
					return "", innerErr
				}
				return executedCall.Result, nil
			},
		})
	}

	wireLine := FormatERTBDirectCallLine(call.Name, call.Arguments)
	rep, errH := h20.ExecuteUnified(map[string]string{}, wireLine, nil, nil)
	if errH != nil {
		if executedCall.Name == "" {
			executedCall = call
			executedCall.IsError = true
			executedCall.Result = fmt.Sprintf("ResearchHarness20 Registry Fail-Closed: %v (Valid registered Tool IDs: %s)", errH, strings.Join(validIDs, ", "))
		}
		if innerErr == nil {
			innerErr = errH
		}
	}
	if executedCall.Receipt == nil {
		rec := BuildExecutionReceipt(executedCall, nil)
		executedCall.Receipt = &rec
	}
	return executedCall, rep, innerErr
}
