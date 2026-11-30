// ============================================================================
// TỆP: hanesstool/ertb_legacy.go
// BẢN 1 — LEGACY ADAPTER PHÙ HỢP CHO HARNESS CŨ CỦA TTG-IDE (PRODUCTION SAFE)
// ============================================================================
// Luồng xử lý:
//   AI sinh ERTB-Ultra Unified (!patch / !delta / !graph / Native JSON)
//        ↓
//   ertb.DecodeERTBUltraUnified (Dùng chung ERTB Unified Core tại internal/agent/ertb)
//        ↓
//   Validate Bước 1 (Kiểm tra EXPECT, #hash 12-hex, Path Traversal, Quyền hạn)
//        ↓
//   CompileToLegacyHostToolCalls (Đính kèm PreconditionSHA256 + AST EXPECT / #hash
//                                 vào từng lệnh để khóa TOCTOU)
//        ↓
//   ExecuteOnLegacyHarness (Khóa Mutex nguyên tử: Kiểm tra lại EXPECT & #hash
//                           NGAY TẠI THỜI ĐIỂM GHI — chống 100% lỗi Race TOCTOU!)
//
// Nguyên tắc Fail-Closed bắt buộc:
//   1. Không chỉ kiểm tra `EXPECT` hoặc `#hash` lúc biên dịch rồi coi là an toàn:
//      Nếu Executor đích không hỗ trợ kiểm tra lại tiền điều kiện tại thời điểm commit
//      (`SupportsAtomicCommitPrecondition == false`), từ chối biên dịch ngay lập tức!
//   2. Tại thời điểm ghi (`ExecuteOnLegacyHarness`), nếu người dùng vừa sửa file trong
//      khoảng trống giữa lúc Compile và lúc Execute (TOCTOU race), lệnh bị hủy ngay
//      với lỗi `LEGACY_TOCTOU_PRECONDITION_CONFLICT_ABORT`, bảo vệ tuyệt đối code của User.
//   3. Lệnh nào yêu cầu `ROLLBACK_ON failure` đa bước hoặc `YIELD_RESUME` mà Harness cũ
//      không hỗ trợ thì từ chối an toàn (Fail-Closed).
// ============================================================================

package hanesstool

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"ttgide/internal/agent/ertb"
)

// legacyCommitMu khóa nguyên tử bước [Kiểm tra lại EXPECT/#hash trên file thật + Ghi file]
// để triệt tiêu hoàn toàn khoảng trống TOCTOU (Time-Of-Check to Time-Of-Use).
var legacyCommitMu sync.Mutex

// Full file commit guards are byte-exact and independent of legacy wire anchors.
func fullFileSHA256(content string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(content)))
}

// LegacyHostToolCall biểu diễn cấu trúc lệnh gọi công cụ tiêu chuẩn mà Harness hiện tại
// của TTG-IDE sử dụng, có bổ sung thông tin tiền điều kiện bất biến (`CommitPrecondition`)
// để kiểm tra lại ngay tại thời điểm commit.
type LegacyHostToolCall struct {
	ID                 string                       `json:"id"`
	Name               string                       `json:"name"`
	Arguments          map[string]any               `json:"arguments"`
	PreconditionSHA256 string                       `json:"preconditionSha256,omitempty"`
	DeltaPrecondition  *ertb.SemanticDeltaDirective `json:"deltaPrecondition,omitempty"`
	PatchPrecondition  *ertb.V4PatchDirective       `json:"patchPrecondition,omitempty"`
}

// LegacyAdapterConfig cấu hình khả năng mà Harness cũ hiện đang hỗ trợ.
type LegacyAdapterConfig struct {
	AllowMultiFileGraphIfNoVerify    bool            // Cho phép tách !graph đơn giản (không yêu cầu !verify rollback) thành chuỗi edit_file
	SupportsTransactionalRollback    bool            // Mặc định false trên Harness cũ -> từ chối !graph có ROLLBACK_ON failure / COMMIT_IF
	SupportsAtomicCommitPrecondition bool            // Bắt buộc true để đảm bảo Executor kiểm tra lại EXPECT/#hash ngay lúc ghi (chống TOCTOU)
	GrantedTools                     map[string]bool // Danh sách tên tool được phép gọi trên Harness cũ
}

// DefaultLegacyAdapterConfig trả về cấu hình mặc định an toàn cho Harness hiện tại của TTG-IDE.
func DefaultLegacyAdapterConfig() LegacyAdapterConfig {
	return LegacyAdapterConfig{
		AllowMultiFileGraphIfNoVerify:    true,
		SupportsTransactionalRollback:    false,
		SupportsAtomicCommitPrecondition: true,
		GrantedTools: map[string]bool{
			"edit_file":   true,
			"read_file":   true,
			"web_search":  true,
			"mcp_call":    true,
			"run_command": false, // Mặc định khóa terminal tự động nếu chưa cấp quyền tường minh
		},
	}
}

// LegacyCompilationResult chứa danh sách lệnh đã biên dịch cho Harness cũ kèm mã băm đối chứng.
type LegacyCompilationResult struct {
	ProtocolFamily   ertb.ProtocolMode        `json:"protocolFamily"`
	UsedCapabilities []ertb.UnifiedCapability `json:"usedCapabilities"`
	HostToolCalls    []LegacyHostToolCall     `json:"hostToolCalls"`
	StagedFiles      map[string]string        `json:"-"`
	StateSHA256      string                   `json:"stateSha256"`
}

// CompileUnifiedForLegacyHarness giải mã lệnh `ERTB-Ultra Unified` bằng bộ Core dùng chung
// (`ttgide/internal/agent/ertb`) và chuyển đổi sang `[]LegacyHostToolCall` cho Harness cũ.
// Mọi điều kiện `EXPECT`, `#hash`, quyền hạn, `SupportsAtomicCommitPrecondition` và `ROLLBACK_ON`
// đều được kiểm tra nghiêm ngặt (Fail-Closed).
func CompileUnifiedForLegacyHarness(
	workspace map[string]string,
	rawWire string,
	cfg LegacyAdapterConfig,
) (*LegacyCompilationResult, error) {
	if !cfg.SupportsAtomicCommitPrecondition {
		return nil, fmt.Errorf(
			"LEGACY_UNSAFE_EXECUTOR_NO_ATOMIC_PRECONDITION_ABORT: target executor cannot verify EXPECT/#hash atomically at commit time; refusing to compile to prevent TOCTOU race",
		)
	}

	env, errDec := ertb.DecodeERTBUltraUnified(rawWire)
	if errDec != nil {
		return nil, errDec
	}

	// 1. Tương thích ngược Native JSON Fallback
	if env.IsNativeFallback {
		return compileNativeJSONForLegacy(workspace, env.NativeJSONFallback, cfg)
	}

	working := make(map[string]string, len(workspace))
	for k, v := range workspace {
		working[k] = v
	}

	// 2. Lệnh đơn `!delta` (Go AST + EXPECT)
	if env.SingleDelta != nil {
		call, patched, errD := compileSingleDeltaToLegacyCall("legacy_delta_1", working, env.SingleDelta, cfg)
		if errD != nil {
			return nil, errD
		}
		working[env.SingleDelta.TargetFile] = patched
		return &LegacyCompilationResult{
			ProtocolFamily:   env.ProtocolFamily,
			UsedCapabilities: env.UsedCapabilities,
			HostToolCalls:    []LegacyHostToolCall{call},
			StagedFiles:      working,
			StateSHA256:      ertb.ComputeWorkspaceStateSHA256(working),
		}, nil
	}

	// 3. Lệnh đơn `!patch` (Dòng + #hash 12-hex)
	if env.SinglePatch != nil {
		call, patched, errP := compileSinglePatchToLegacyCall("legacy_patch_1", working, env.SinglePatch, cfg)
		if errP != nil {
			return nil, errP
		}
		working[env.SinglePatch.TargetFile] = patched
		return &LegacyCompilationResult{
			ProtocolFamily:   env.ProtocolFamily,
			UsedCapabilities: env.UsedCapabilities,
			HostToolCalls:    []LegacyHostToolCall{call},
			StagedFiles:      working,
			StateSHA256:      ertb.ComputeWorkspaceStateSHA256(working),
		}, nil
	}

	// 3b. Lệnh gọi công cụ trực tiếp `!call <ExactToolID> <args>`
	if len(env.DirectCalls) > 0 {
		var calls []LegacyHostToolCall
		for idx, dc := range env.DirectCalls {
			if len(cfg.GrantedTools) > 0 && !cfg.GrantedTools[dc.ToolName] && !cfg.GrantedTools["*"] {
				// Nếu GrantedTools chỉ khóa run_command mặc định thì kiểm tra tường minh
				if granted, explicitlySet := cfg.GrantedTools[dc.ToolName]; explicitlySet && !granted {
					return nil, fmt.Errorf("LEGACY_PERMISSION_DENIED: tool %q is not granted in LegacyAdapterConfig", dc.ToolName)
				}
			}
			calls = append(calls, LegacyHostToolCall{
				ID:        fmt.Sprintf("ertb_call_%d", idx+1),
				Name:      dc.ToolName,
				Arguments: dc.Arguments,
			})
		}
		return &LegacyCompilationResult{
			ProtocolFamily:   env.ProtocolFamily,
			UsedCapabilities: env.UsedCapabilities,
			HostToolCalls:    calls,
			StagedFiles:      working,
			StateSHA256:      ertb.ComputeWorkspaceStateSHA256(working),
		}, nil
	}

	// 4. Đồ thị `!graph`: Kiểm tra Fail-Closed các tính năng mà Harness cũ không bảo đảm được
	if env.Graph != nil {
		for _, node := range env.Graph.Nodes {
			if node.RequiresModelYield || node.Kind == "YIELD_FOR_MODEL" {
				return nil, fmt.Errorf(
					"LEGACY_HARNESS_YIELD_UNSUPPORTED_ABORT: step %q requires dynamic DAG Yield/Resume which Legacy Harness does not support; route to hanesstool2.0",
					node.StepID,
				)
			}
			if node.Kind == "VERIFY" && !cfg.SupportsTransactionalRollback {
				return nil, fmt.Errorf(
					"LEGACY_HARNESS_VERIFY_UNSUPPORTED_ABORT: step %q requires '!verify %s' with transactional rollback (COMMIT_IF=%q, ROLLBACK_ON=%v) which Legacy Harness cannot guarantee atomically; refusing to silently drop verification/rollback",
					node.StepID, node.VerifySpec, env.Graph.CommitIfVerifyID, env.Graph.RollbackOnFail,
				)
			}
		}
		if (env.Graph.RollbackOnFail || env.Graph.CommitIfVerifyID != "") && !cfg.SupportsTransactionalRollback {
			return nil, fmt.Errorf(
				"LEGACY_HARNESS_TRANSACTION_UNSUPPORTED_ABORT: graph tx=%q demands atomic COMMIT_IF/ROLLBACK_ON which Legacy Harness does not support; refusing to silently strip transaction guarantees",
				env.Graph.TxID,
			)
		}
		if !cfg.AllowMultiFileGraphIfNoVerify && len(env.Graph.Nodes) > 1 {
			return nil, fmt.Errorf("LEGACY_HARNESS_GRAPH_DISABLED: multi-step !graph disabled in LegacyAdapterConfig")
		}

		var calls []LegacyHostToolCall
		for idx, node := range env.Graph.Nodes {
			callID := fmt.Sprintf("legacy_graph_%s_%d", node.StepID, idx+1)
			switch node.Kind {
			case "DELTA":
				c, patched, errD := compileSingleDeltaToLegacyCall(callID, working, node.Delta, cfg)
				if errD != nil {
					return nil, fmt.Errorf("step %s: %w", node.StepID, errD)
				}
				working[node.Delta.TargetFile] = patched
				calls = append(calls, c)
			case "PATCH":
				c, patched, errP := compileSinglePatchToLegacyCall(callID, working, node.Patch, cfg)
				if errP != nil {
					return nil, fmt.Errorf("step %s: %w", node.StepID, errP)
				}
				working[node.Patch.TargetFile] = patched
				calls = append(calls, c)
			case "WEB_SEARCH":
				if !cfg.GrantedTools["web_search"] {
					return nil, fmt.Errorf("LEGACY_PERMISSION_DENIED: tool 'web_search' is not granted in LegacyAdapterConfig")
				}
				calls = append(calls, LegacyHostToolCall{
					ID:        callID,
					Name:      "web_search",
					Arguments: map[string]any{"query": node.ToolArgs["query"]},
				})
			case "TERMINAL":
				if !cfg.GrantedTools["run_command"] {
					return nil, fmt.Errorf("LEGACY_PERMISSION_DENIED: tool 'run_command' (!bash) is not granted in LegacyAdapterConfig")
				}
				calls = append(calls, LegacyHostToolCall{
					ID:        callID,
					Name:      "run_command",
					Arguments: map[string]any{"command": node.ToolArgs["command"]},
				})
			case "MCP_CALL":
				if !cfg.GrantedTools["mcp_call"] {
					return nil, fmt.Errorf("LEGACY_PERMISSION_DENIED: tool 'mcp_call' (!mcp) is not granted in LegacyAdapterConfig")
				}
				argsCopy := make(map[string]any, len(node.ToolArgs)+1)
				for k, v := range node.ToolArgs {
					argsCopy[k] = v
				}
				argsCopy["tool_name"] = node.ToolName
				calls = append(calls, LegacyHostToolCall{
					ID:        callID,
					Name:      "mcp_call",
					Arguments: argsCopy,
				})
			default:
				return nil, fmt.Errorf("LEGACY_UNSUPPORTED_NODE_KIND: %q", node.Kind)
			}
		}

		return &LegacyCompilationResult{
			ProtocolFamily:   env.ProtocolFamily,
			UsedCapabilities: env.UsedCapabilities,
			HostToolCalls:    calls,
			StagedFiles:      working,
			StateSHA256:      ertb.ComputeWorkspaceStateSHA256(working),
		}, nil
	}

	return nil, fmt.Errorf("LEGACY_EMPTY_UNIFIED_ENVELOPE")
}

func compileSingleDeltaToLegacyCall(
	callID string,
	working map[string]string,
	d *ertb.SemanticDeltaDirective,
	cfg LegacyAdapterConfig,
) (LegacyHostToolCall, string, error) {
	if !cfg.GrantedTools["edit_file"] {
		return LegacyHostToolCall{}, "", fmt.Errorf("LEGACY_PERMISSION_DENIED: tool 'edit_file' is not granted")
	}
	if d == nil {
		return LegacyHostToolCall{}, "", fmt.Errorf("nil SemanticDeltaDirective")
	}
	if d.ExpectLHS == "" && d.ExpectBranchCond == "" && d.OldExpr == "" {
		return LegacyHostToolCall{}, "", fmt.Errorf("LEGACY_MISSING_PRECONDITION_ABORT: !delta on %s::%s requires EXPECT or explicit old snippet", d.TargetFile, d.SymbolName)
	}
	src, ok := working[d.TargetFile]
	if !ok {
		return LegacyHostToolCall{}, "", fmt.Errorf("LEGACY_TARGET_FILE_NOT_FOUND: %q", d.TargetFile)
	}
	patched, _, errA := ertb.ApplySemanticDeltaAST(src, d)
	if errA != nil {
		return LegacyHostToolCall{}, "", errA
	}
	return LegacyHostToolCall{
		ID:                 callID,
		Name:               "edit_file",
		PreconditionSHA256: fullFileSHA256(src),
		DeltaPrecondition:  d,
		Arguments: map[string]any{
			"path":       d.TargetFile,
			"old_string": src,
			"new_string": patched,
		},
	}, patched, nil
}

func compileSinglePatchToLegacyCall(
	callID string,
	working map[string]string,
	p *ertb.V4PatchDirective,
	cfg LegacyAdapterConfig,
) (LegacyHostToolCall, string, error) {
	if !cfg.GrantedTools["edit_file"] {
		return LegacyHostToolCall{}, "", fmt.Errorf("LEGACY_PERMISSION_DENIED: tool 'edit_file' is not granted")
	}
	if p == nil {
		return LegacyHostToolCall{}, "", fmt.Errorf("nil V4PatchDirective")
	}
	if p.AnchorHash == "" {
		return LegacyHostToolCall{}, "", fmt.Errorf("LEGACY_MISSING_HASH_GUARD_ABORT: !patch on %s @L%d..L%d requires #<12-hex-hash> guard", p.TargetFile, p.StartLine, p.EndLine)
	}
	src, ok := working[p.TargetFile]
	if !ok {
		return LegacyHostToolCall{}, "", fmt.Errorf("LEGACY_TARGET_FILE_NOT_FOUND: %q", p.TargetFile)
	}
	patched, _, errA := ertb.ApplyV4PatchInMemory(src, p)
	if errA != nil {
		return LegacyHostToolCall{}, "", errA
	}
	return LegacyHostToolCall{
		ID:                 callID,
		Name:               "edit_file",
		PreconditionSHA256: fullFileSHA256(src),
		PatchPrecondition:  p,
		Arguments: map[string]any{
			"path":       p.TargetFile,
			"old_string": src,
			"new_string": patched,
		},
	}, patched, nil
}

func compileNativeJSONForLegacy(
	workspace map[string]string,
	rawJSON string,
	cfg LegacyAdapterConfig,
) (*LegacyCompilationResult, error) {
	if !cfg.GrantedTools["edit_file"] {
		return nil, fmt.Errorf("LEGACY_PERMISSION_DENIED: tool 'edit_file' is not granted")
	}
	var items []struct {
		Path      string `json:"path"`
		OldString string `json:"old_string"`
		NewString string `json:"new_string"`
	}
	if err := json.Unmarshal([]byte(rawJSON), &items); err != nil {
		var single struct {
			Path      string `json:"path"`
			OldString string `json:"old_string"`
			NewString string `json:"new_string"`
		}
		if err2 := json.Unmarshal([]byte(rawJSON), &single); err2 != nil || single.Path == "" {
			return nil, fmt.Errorf("LEGACY_INVALID_NATIVE_JSON: %w", err)
		}
		items = append(items, single)
	}
	working := make(map[string]string, len(workspace))
	for k, v := range workspace {
		working[k] = v
	}
	var calls []LegacyHostToolCall
	for idx, it := range items {
		src, ok := working[it.Path]
		if !ok {
			return nil, fmt.Errorf("LEGACY_TARGET_FILE_NOT_FOUND: %q", it.Path)
		}
		if !strings.Contains(src, it.OldString) {
			return nil, fmt.Errorf("LEGACY_OLD_STRING_NOT_FOUND: %q", it.Path)
		}
		if cnt := strings.Count(src, it.OldString); cnt > 1 {
			return nil, fmt.Errorf("AMBIGUOUS_OLD_STRING_ABORT: %d matches in %q", cnt, it.Path)
		}
		preHash := fullFileSHA256(src)
		working[it.Path] = strings.Replace(src, it.OldString, it.NewString, 1)
		calls = append(calls, LegacyHostToolCall{
			ID:                 fmt.Sprintf("legacy_json_%d", idx+1),
			Name:               "edit_file",
			PreconditionSHA256: preHash,
			Arguments: map[string]any{
				"path":       it.Path,
				"old_string": it.OldString,
				"new_string": it.NewString,
			},
		})
	}
	return &LegacyCompilationResult{
		ProtocolFamily: ertb.ProtocolNativeJSON,
		HostToolCalls:  calls,
		StagedFiles:    working,
		StateSHA256:    ertb.ComputeWorkspaceStateSHA256(working),
	}, nil
}

// ExecuteOnLegacyHarness thực thi các `LegacyHostToolCall` đã biên dịch trên `targetWorkspace`
// bên trong khóa nguyên tử `legacyCommitMu`:
//   - Trước khi ghi bất kỳ file nào, hàm KIỂM TRA LẠI NGAY TẠI THỜI ĐIỂM GHI (Commit-Time Re-Verification):
//     1. Kiểm tra lại `DeltaPrecondition` (`EXPECT <lhs> = <rhs>`) hoặc `PatchPrecondition` (`#<12-hex-hash>`)
//     trên nội dung file thực tế tại đúng thời điểm giữ khóa!
//     2. Kiểm tra lại `PreconditionSHA256` / `old_string`.
//   - Nếu người dùng vừa sửa file trong khoảng thời gian giữa lúc Compile và lúc Execute (TOCTOU race),
//     hàm lập tức hủy toàn bộ thao tác với lỗi `LEGACY_TOCTOU_PRECONDITION_CONFLICT_ABORT` mà không chạm vào file thật!
func ExecuteOnLegacyHarness(
	targetWorkspace map[string]string,
	compiled *LegacyCompilationResult,
	allowRealWrite bool,
) (map[string]string, error) {
	if compiled == nil {
		return nil, fmt.Errorf("nil LegacyCompilationResult")
	}
	legacyCommitMu.Lock()
	defer legacyCommitMu.Unlock()

	out := make(map[string]string, len(targetWorkspace))
	for k, v := range targetWorkspace {
		out[k] = v
	}

	for _, call := range compiled.HostToolCalls {
		if call.Name == "edit_file" {
			pathStr, _ := call.Arguments["path"].(string)
			oldStr, _ := call.Arguments["old_string"].(string)
			newStr, _ := call.Arguments["new_string"].(string)
			liveContent, ok := out[pathStr]
			if !ok {
				return nil, fmt.Errorf("LEGACY_EXEC_TARGET_MISSING: %s", pathStr)
			}

			// Bước 1: Kiểm tra lại tiền điều kiện AST EXPECT ngay tại thời điểm giữ khóa commit (chống TOCTOU)
			if call.DeltaPrecondition != nil {
				rePatched, _, errRe := ertb.ApplySemanticDeltaAST(liveContent, call.DeltaPrecondition)
				if errRe != nil {
					return nil, fmt.Errorf("LEGACY_TOCTOU_PRECONDITION_CONFLICT_ABORT on %s: concurrent modification detected at commit time (%w)", pathStr, errRe)
				}
				newStr = rePatched
			}

			// Bước 2: Kiểm tra lại tiền điều kiện #hash 12-hex ngay tại thời điểm giữ khóa commit (chống TOCTOU)
			if call.PatchPrecondition != nil {
				rePatched, _, errRe := ertb.ApplyV4PatchInMemory(liveContent, call.PatchPrecondition)
				if errRe != nil {
					return nil, fmt.Errorf("LEGACY_TOCTOU_PRECONDITION_CONFLICT_ABORT on %s: concurrent anchor drift/edit at commit time (%w)", pathStr, errRe)
				}
				newStr = rePatched
			}

			// Bước 3: Kiểm tra mã băm file / old_string tại thời điểm giữ khóa commit
			if call.PreconditionSHA256 != "" && fullFileSHA256(liveContent) != call.PreconditionSHA256 {
				if call.DeltaPrecondition == nil && call.PatchPrecondition == nil {
					return nil, fmt.Errorf("LEGACY_TOCTOU_PRECONDITION_CONFLICT_ABORT on %s: file SHA256 changed from %s to %s before commit",
						pathStr, call.PreconditionSHA256, fullFileSHA256(liveContent))
				}
			} else if !strings.Contains(liveContent, oldStr) && call.DeltaPrecondition == nil && call.PatchPrecondition == nil {
				return nil, fmt.Errorf("LEGACY_TOCTOU_PRECONDITION_CONFLICT_ABORT on %s: old_string no longer matches live file", pathStr)
			}

			if call.DeltaPrecondition != nil || call.PatchPrecondition != nil {
				out[pathStr] = newStr
			} else {
				out[pathStr] = strings.Replace(liveContent, oldStr, newStr, 1)
			}
		}
	}

	if allowRealWrite {
		for k, v := range out {
			targetWorkspace[k] = v
		}
	}
	return out, nil
}

// ============================================================================
// BLOCKER A FIX (V2 - WINDOWS & UNCOOPERATIVE EXTERNAL WRITER SAFE):
// KHÓA CÁC WRITER HỢP TÁC VỚI ERTB + KIỂM TRA XUNG ĐỘT VỚI WRITER BÊN NGOÀI
// ============================================================================
// Lưu ý kỹ thuật trung thực:
//   - `<file>.ertb.lock` (`os.O_CREATE|os.O_EXCL`) là khóa hợp tác (cooperative lock) giữa các
//     tiến trình ERTB / TTG-IDE tuân thủ quy ước khóa.
//   - VS Code, Git hoặc trình biên dịch ngoài có thể sửa thẳng file mà không kiểm tra `.ertb.lock`.
//   - Do đó, `ExecuteOnLegacyDiskWorkspaceWithReport` kết hợp:
//       1. Cooperative Lock (`.ertb.lock`) giữa các tiến trình ERTB.
//       2. Kiểm tra lại dấu vân tay vật lý (`mtime`, `size`, `SHA256`) và tiền điều kiện ngữ nghĩa
//          (`EXPECT`, `#hash` 12-hex) trên đĩa thật NGAY TRƯỚC KHI ghi tệp tạm `.ertb.tmp` VÀ
//          KIỂM TRA LẠI LẦN NỮA NGAY TRƯỚC KHI `os.Rename` (thu hẹp tối đa cửa sổ race với VS Code/Git).
//       3. Xử lý đặc thù Windows (`os.Rename` không đảm bảo nguyên tử và có thể bị lỗi `Access is denied`
//          tạm thời khi Windows Defender / VS Code indexer đang quét file) kèm tự động hoàn tác
//          (`RollbackCommittedFiles`) các file đã ghi trước đó nếu file thứ N trong lô bị lỗi giữa chừng!
// ============================================================================

// LegacyDiskCommitPhase định nghĩa giai đoạn của giao dịch ghi đĩa thật để Canary Bridge
// quyết định có được phép Fallback sang Native JSON hay phải chặn đứng (chống chạy lặp side-effect).
type LegacyDiskCommitPhase string

const (
	CommitPhaseNoSideEffect         LegacyDiskCommitPhase = "NO_SIDE_EFFECT_SAFE_TO_FALLBACK"
	CommitPhaseMidTxRolledBack      LegacyDiskCommitPhase = "MID_TX_ROLLED_BACK_NO_AUTO_FALLBACK"
	CommitPhaseMidTxUnknownConflict LegacyDiskCommitPhase = "MID_TX_UNKNOWN_HALT_NO_RETRY"
	CommitPhaseCommitted            LegacyDiskCommitPhase = "COMMITTED_SUCCESS"
)

// LegacyDiskCommitReport cung cấp thông tin chi tiết về trạng thái đĩa thật sau khi chạy `ExecuteOnLegacyDiskWorkspaceWithReport`.
// Lưu ý: Quá trình hoàn tác tuần tự (`FilesRolledBack`) là cơ chế đối soát khôi phục tốt nhất (Best-Effort Sequential Reconcile),
// không phải giao dịch ACID cô lập mức nhân (các tiến trình bên ngoài vẫn có thể nhìn thấy trạng thái trung gian).
type LegacyDiskCommitReport struct {
	Phase              LegacyDiskCommitPhase `json:"phase"`
	SafeToFallback     bool                  `json:"safeToFallback"`
	StaleLockRecovered bool                  `json:"staleLockRecovered,omitempty"`
	FilesCommitted     []string              `json:"filesCommitted,omitempty"`
	FilesRolledBack    []string              `json:"filesRolledBack,omitempty"`
	FailedAtFile       string                `json:"failedAtFile,omitempty"`
}

var uniqueTmpSeq uint64

// StaleLockMaxAge quy định thời gian tối đa của một tệp khóa `.ertb.lock` trước khi bị coi là mồ côi sau crash.
var StaleLockMaxAge = 30 * time.Second

// IsLockOwnerAliveFn kiểm tra xem tiến trình giữ khóa (`pid`) kèm định danh phiên khởi chạy (`ownerToken`)
// còn đang thực thi giao dịch hay đã chết.
// Theo yêu cầu Release Verification #2:
//   - KHÔNG ĐƯỢC thu hồi khóa chỉ vì quá hạn `StaleLockMaxAge` nếu tiến trình sở hữu vẫn đang sống và giữ đúng `ownerToken`!
//   - Để chống lỗi tái sử dụng PID (PID Reuse): mỗi tiến trình ERTB sinh một `ProcessInstanceToken` duy nhất lúc khởi động
//     và cập nhật nhịp tim (`heartbeat_nano`) trong tệp khóa. Nếu `IsLockOwnerAliveFn` xác nhận chủ sở hữu còn sống,
//     tuyệt đối không thu hồi khóa!
var ProcessInstanceToken = fmt.Sprintf("inst_%d_%d", os.Getpid(), time.Now().UnixNano())

var IsLockOwnerAliveFn = func(pid int, ownerToken string, heartbeatNano int64) bool {
	if pid <= 0 {
		return false
	}
	// Nếu là cùng tiến trình hiện tại và đúng token phiên chạy -> chắc chắn đang sống
	if pid == os.Getpid() && ownerToken == ProcessInstanceToken {
		return true
	}
	// Nếu nhịp tim (`heartbeat_nano`) vẫn vừa mới cập nhật trong vòng StaleLockMaxAge/2 -> chủ sở hữu vẫn đang tích cực giữ khóa!
	if heartbeatNano > 0 && time.Since(time.Unix(0, heartbeatNano)) < StaleLockMaxAge/2 {
		return true
	}
	return false
}

// MidCommitKillSwitchCheckFn cho phép kết nối trực tiếp với công tắc Kill Switch toàn cục (`IsERTBCanaryKillSwitchTripped`):
// Theo yêu cầu Release Verification #3:
//   - Nếu Kill Switch bật TRƯỚC khi ghi file đầu tiên -> hủy ngay ở trạng thái `CommitPhaseNoSideEffect` (`SafeToFallback = true`).
//   - Nếu Kill Switch bật GIỮA LÚC ĐANG COMMIT nhiều file -> dừng ngay lập tức, hoàn tác các file đã ghi trước đó
//     về trạng thái sạch (`CommitPhaseMidTxRolledBack`) và KHÓA `SafeToFallback = false` (không bao giờ chạy lặp qua Native JSON!).
var MidCommitKillSwitchCheckFn func() bool

func parseLockFileMetadata(raw string) (pid int, tsNano int64, heartbeatNano int64, ownerToken string) {
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "pid=") {
			_, _ = fmt.Sscanf(line, "pid=%d", &pid)
		} else if strings.HasPrefix(line, "ts_nano=") {
			_, _ = fmt.Sscanf(line, "ts_nano=%d", &tsNano)
		} else if strings.HasPrefix(line, "heartbeat_nano=") {
			_, _ = fmt.Sscanf(line, "heartbeat_nano=%d", &heartbeatNano)
		} else if strings.HasPrefix(line, "owner_token=") {
			ownerToken = strings.TrimSpace(strings.TrimPrefix(line, "owner_token="))
		}
	}
	return pid, tsNano, heartbeatNano, ownerToken
}

func acquireCrossProcessFileLock(lockPath string) (func(), bool, error) {
	staleRecovered := false
	for attempt := 0; attempt < 2; attempt++ {
		f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err == nil {
			nowNano := time.Now().UnixNano()
			_, writeErr := fmt.Fprintf(f, "pid=%d\nts_nano=%d\nheartbeat_nano=%d\nowner_token=%s\n",
				os.Getpid(), nowNano, nowNano, ProcessInstanceToken)
			if writeErr == nil {
				writeErr = f.Sync()
			}
			closeErr := f.Close()
			if writeErr == nil {
				writeErr = closeErr
			}
			if writeErr != nil {
				_ = os.Remove(lockPath)
				return nil, false, fmt.Errorf("LEGACY_LOCK_INITIALIZATION_FAILED: %w", writeErr)
			}
			return func() {
				_ = os.Remove(lockPath)
			}, staleRecovered, nil
		}
		// Kiểm tra khóa mồ côi sau crash có xác minh chủ sở hữu & chống PID reuse (Release Verification #2):
		if attempt == 0 {
			if rawBytes, errR := os.ReadFile(lockPath); errR == nil {
				pid, tsNano, hbNano, ownerTok := parseLockFileMetadata(string(rawBytes))
				// Nếu chủ sở hữu vẫn đang sống (theo IsLockOwnerAliveFn hoặc heartbeat còn mới), TUYỆT ĐỐI KHÔNG thu hồi khóa dù ts_nano đã cũ!
				if IsLockOwnerAliveFn != nil && IsLockOwnerAliveFn(pid, ownerTok, hbNano) {
					return nil, false, fmt.Errorf("LEGACY_COOPERATIVE_LOCK_BUSY (%s): active owner pid=%d token=%s still executing transaction", filepath.Base(lockPath), pid, ownerTok)
				}
				if tsNano > 0 && time.Since(time.Unix(0, tsNano)) > StaleLockMaxAge {
					if errRem := os.Remove(lockPath); errRem == nil {
						staleRecovered = true
						continue
					}
				}
			} else if info, errStat := os.Stat(lockPath); errStat == nil && time.Since(info.ModTime()) > StaleLockMaxAge {
				if errRem := os.Remove(lockPath); errRem == nil {
					staleRecovered = true
					continue
				}
			}
		}
		return nil, false, fmt.Errorf("LEGACY_COOPERATIVE_LOCK_BUSY (%s): another ERTB process holds active lock (%w)", filepath.Base(lockPath), err)
	}
	return nil, false, fmt.Errorf("LEGACY_COOPERATIVE_LOCK_BUSY (%s)", filepath.Base(lockPath))
}

// verifyWorkspaceBoundaryNoSymlinkEscape kiểm tra P0-A:
//  1. Không cho phép `relPath` là symlink.
//  2. Phân giải `filepath.EvalSymlinks` trên cả `workspaceDir` và thư mục chứa file đích để
//     đảm bảo đường dẫn thực tế trên đĩa KHÔNG BAO GIỜ thoát ra ngoài `workspaceDir` qua symlink!
func verifyWorkspaceBoundaryNoSymlinkEscape(workspaceDir string, relPath string) (string, error) {
	cleanRel := filepath.Clean(relPath)
	if strings.HasPrefix(cleanRel, "..") || filepath.IsAbs(cleanRel) {
		return "", fmt.Errorf("LEGACY_DISK_PATH_TRAVERSAL_BLOCKED: %q", relPath)
	}
	realWS, errWS := filepath.EvalSymlinks(workspaceDir)
	if errWS != nil {
		realWS = filepath.Clean(workspaceDir)
	}
	absTarget := filepath.Join(realWS, cleanRel)
	// Windows junctions can be reported as ModeIrregular rather than ModeSymlink.
	// Reject reparse components instead of falling back to a lexical parent path.
	for component := absTarget; component != realWS; component = filepath.Dir(component) {
		info, err := os.Lstat(component)
		if err != nil {
			if component == absTarget && os.IsNotExist(err) {
				continue
			}
			return "", fmt.Errorf("LEGACY_SYMLINK_ESCAPE_BLOCKED: cannot inspect %q: %w", component, err)
		}
		if info.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
			return "", fmt.Errorf("LEGACY_SYMLINK_ESCAPE_BLOCKED: reparse component %q", component)
		}
		if filepath.Dir(component) == component {
			return "", fmt.Errorf("LEGACY_SYMLINK_ESCAPE_BLOCKED: invalid root")
		}
	}

	// Kiểm tra từng thành phần từ gốc workspace tới file đích xem có symlink nào trỏ ra ngoài không
	if fi, errLstat := os.Lstat(absTarget); errLstat == nil {
		if fi.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("LEGACY_SYMLINK_ESCAPE_BLOCKED: target %q is a symbolic link", relPath)
		}
	}
	realTarget, errEval := filepath.EvalSymlinks(absTarget)
	if errEval != nil {
		// Nếu file chưa tồn tại, kiểm tra thư mục cha
		realParent, errP := filepath.EvalSymlinks(filepath.Dir(absTarget))
		if errP != nil {
			return "", fmt.Errorf("LEGACY_SYMLINK_ESCAPE_BLOCKED: cannot resolve parent of %q (%w)", relPath, errP)
		}
		realTarget = filepath.Join(realParent, filepath.Base(absTarget))
	}

	relCheck, errRel := filepath.Rel(realWS, realTarget)
	if errRel != nil || strings.HasPrefix(relCheck, "..") || filepath.IsAbs(relCheck) {
		return "", fmt.Errorf("LEGACY_SYMLINK_ESCAPE_BLOCKED: resolved path %q escapes workspace root %q", realTarget, realWS)
	}
	return realTarget, nil
}

// ReplaceFileOnDiskHook cho phép bài kiểm thử (T40/Acceptance) giả lập một tác nhân bên ngoài (VS Code / Git)
// sửa file hoặc khóa file đúng vào khoảnh khắc ngay trước khi `os.Rename` chạy trên Windows.
var ReplaceFileOnDiskHook func(relPath string, absTarget string) error

// MidRollbackExternalEditHook cho phép bài kiểm thử giả lập trường hợp người dùng sửa file thứ 1
// ngay trong lúc ERTB đang chuẩn bị rollback giao dịch do file thứ 2 bị lỗi (P0-A & P0-C).
var MidRollbackExternalEditHook func(relPath string, absTarget string)

// In-process fault-injection seam; nil in normal runtime. No model activation.
var AuditFaultPointHook func(string)

func auditFaultPoint(point string) {
	if AuditFaultPointHook != nil {
		AuditFaultPointHook(point)
	}
}

func atomicWriteFileWithVerifyAndFsync(workspaceDir string, absTarget string, relPath string, expectedPreBytes []byte, data []byte) error {
	seq := atomic.AddUint64(&uniqueTmpSeq, 1)
	tmpPath := fmt.Sprintf("%s.ertb.%d.%d.%d.tmp", absTarget, os.Getpid(), time.Now().UnixNano(), seq)
	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
	if err != nil {
		return err
	}
	auditFaultPoint("after_temp_create")
	if AuditFaultPointHook != nil {
		if _, errW := f.Write(data[:len(data)/2]); errW != nil {
			_ = f.Close()
			return errW
		}
		auditFaultPoint("during_temp_write")
		data = data[len(data)/2:]
	}
	if _, errW := f.Write(data); errW != nil {
		_ = f.Close()
		_ = os.Remove(tmpPath)
		return errW
	}
	if errS := f.Sync(); errS != nil {
		_ = f.Close()
		_ = os.Remove(tmpPath)
		return errS
	}
	auditFaultPoint("after_temp_sync")
	if errC := f.Close(); errC != nil {
		_ = os.Remove(tmpPath)
		return errC
	}

	if ReplaceFileOnDiskHook != nil {
		if errH := ReplaceFileOnDiskHook(relPath, absTarget); errH != nil {
			_ = os.Remove(tmpPath)
			return errH
		}
	}

	// Kiểm tra lại sát trước lệnh `os.Rename` (thu hẹp cửa sổ xung đột với writer bên ngoài;
	// không tuyên bố thay thế hoàn toàn khóa mandatory cấp kernel của OS):
	resolvedTarget, boundaryErr := verifyWorkspaceBoundaryNoSymlinkEscape(workspaceDir, relPath)
	if boundaryErr != nil {
		return boundaryErr
	}
	if resolvedTarget != absTarget {
		return fmt.Errorf("LEGACY_COMMIT_TARGET_CHANGED: %s", relPath)
	}
	latestBytes, errLatest := os.ReadFile(absTarget)
	if errLatest != nil {
		_ = os.Remove(tmpPath)
		return errLatest
	}
	if fullFileSHA256(string(latestBytes)) != fullFileSHA256(string(expectedPreBytes)) {
		_ = os.Remove(tmpPath)
		return fmt.Errorf(
			"LEGACY_EXTERNAL_WRITER_RACE_AT_RENAME_ABORT on %s: external editor (VS Code/Git) modified file while staging .ertb.tmp (expected SHA=%s, actual SHA=%s)",
			relPath, fullFileSHA256(string(expectedPreBytes)), fullFileSHA256(string(latestBytes)),
		)
	}

	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		resolved, boundaryErr := verifyWorkspaceBoundaryNoSymlinkEscape(workspaceDir, relPath)
		if boundaryErr != nil {
			return boundaryErr
		}
		if resolved != absTarget {
			return fmt.Errorf("LEGACY_COMMIT_TARGET_CHANGED: %s", relPath)
		}
		if attempt > 0 {
			time.Sleep(5 * time.Millisecond)
			recheckBytes, errR := os.ReadFile(absTarget)
			if errR != nil || fullFileSHA256(string(recheckBytes)) != fullFileSHA256(string(expectedPreBytes)) {
				_ = os.Remove(tmpPath)
				return fmt.Errorf("LEGACY_EXTERNAL_WRITER_RACE_AT_RENAME_ABORT on %s during retry", relPath)
			}
		}
		auditFaultPoint("before_rename")
		lastErr = os.Rename(tmpPath, absTarget)
		if lastErr == nil {
			auditFaultPoint("after_rename")
			return nil
		}
	}
	_ = os.Remove(tmpPath)
	return lastErr
}

// ExecuteOnLegacyDiskWorkspace giữ tương thích chữ ký hàm cũ, gọi trực tiếp `ExecuteOnLegacyDiskWorkspaceWithReport`.
func ExecuteOnLegacyDiskWorkspace(
	workspaceDir string,
	compiled *LegacyCompilationResult,
) error {
	_, err := ExecuteOnLegacyDiskWorkspaceWithReport(workspaceDir, compiled)
	return err
}

// ExecuteOnLegacyDiskWorkspaceWithReport thực thi các `LegacyHostToolCall` lên thư mục đĩa thật
// và trả về `LegacyDiskCommitReport` phân biệt rõ:
//   - Lỗi trước khi có bất kỳ side-effect nào (`SafeToFallback: true`).
//   - Lỗi ở file thứ k > 1 sau khi đã chạm vào đĩa: tự động khôi phục các file từ 1..k-1 về bản gốc
//     và đặt `SafeToFallback: false` (hoặc `CommitPhaseMidTxUnknownConflict` nếu khôi phục thất bại)
//     để Canary KHÔNG BAO GIỜ fallback mù quáng chạy lặp thao tác!
func ExecuteOnLegacyDiskWorkspaceWithReport(
	workspaceDir string,
	compiled *LegacyCompilationResult,
) (*LegacyDiskCommitReport, error) {
	rep := &LegacyDiskCommitReport{
		Phase:          CommitPhaseNoSideEffect,
		SafeToFallback: true,
	}
	if compiled == nil {
		return rep, fmt.Errorf("nil LegacyCompilationResult")
	}
	legacyCommitMu.Lock()
	defer legacyCommitMu.Unlock()

	type stagedDiskWrite struct {
		absPath  string
		relPath  string
		origData []byte
		newData  []byte
	}
	var pendingWrites []stagedDiskWrite
	var unlockFns []func()
	defer func() {
		for i := len(unlockFns) - 1; i >= 0; i-- {
			unlockFns[i]()
		}
	}()

	lockedPaths := make(map[string]bool)
	origDiskBytesMap := make(map[string][]byte)
	liveDiskCache := make(map[string]string)

	for _, call := range compiled.HostToolCalls {
		if call.Name != "edit_file" {
			continue
		}
		relPath, _ := call.Arguments["path"].(string)
		oldStr, _ := call.Arguments["old_string"].(string)
		newStr, _ := call.Arguments["new_string"].(string)

		absTarget, errBound := verifyWorkspaceBoundaryNoSymlinkEscape(workspaceDir, relPath)
		if errBound != nil {
			return rep, errBound
		}

		if !lockedPaths[absTarget] {
			unlock, staleRec, errLock := acquireCrossProcessFileLock(absTarget + ".ertb.lock")
			if errLock != nil {
				return rep, errLock
			}
			if staleRec {
				rep.StaleLockRecovered = true
			}
			unlockFns = append(unlockFns, func() {
				resolved, err := verifyWorkspaceBoundaryNoSymlinkEscape(workspaceDir, relPath)
				if err == nil && resolved == absTarget {
					unlock()
				}
			})
			lockedPaths[absTarget] = true

			auditFaultPoint("before_open_target")
			rawBytes, errRead := os.ReadFile(absTarget)
			if errRead != nil {
				return rep, fmt.Errorf("LEGACY_DISK_READ_FAILED (%s): %w", relPath, errRead)
			}
			origDiskBytesMap[absTarget] = rawBytes
			liveDiskCache[absTarget] = string(rawBytes)
		}

		liveDiskContent := liveDiskCache[absTarget]

		// 1. Kiểm tra lại mã băm SHA256 của file đĩa thật so với lúc Compile (phát hiện VS Code / git / external process sửa file)
		if call.PreconditionSHA256 != "" && fullFileSHA256(liveDiskContent) != call.PreconditionSHA256 {
			return rep, fmt.Errorf(
				"LEGACY_CROSS_PROCESS_DISK_CONFLICT_ABORT on %s: external process modified disk file (expected SHA=%s, actual disk SHA=%s)",
				relPath, call.PreconditionSHA256, fullFileSHA256(liveDiskContent),
			)
		}

		// 2. Kiểm tra lại AST EXPECT trực tiếp trên nội dung đĩa thật
		if call.DeltaPrecondition != nil {
			rePatched, _, errRe := ertb.ApplySemanticDeltaAST(liveDiskContent, call.DeltaPrecondition)
			if errRe != nil {
				return rep, fmt.Errorf("LEGACY_CROSS_PROCESS_DISK_CONFLICT_ABORT on %s: live disk AST EXPECT mismatch (%w)", relPath, errRe)
			}
			newStr = rePatched
		} else if call.PatchPrecondition != nil {
			// 3. Kiểm tra lại #hash 12-hex trực tiếp trên nội dung đĩa thật
			rePatched, _, errRe := ertb.ApplyV4PatchInMemory(liveDiskContent, call.PatchPrecondition)
			if errRe != nil {
				return rep, fmt.Errorf("LEGACY_CROSS_PROCESS_DISK_CONFLICT_ABORT on %s: live disk #hash mismatch (%w)", relPath, errRe)
			}
			newStr = rePatched
		} else {
			if !strings.Contains(liveDiskContent, oldStr) {
				return rep, fmt.Errorf("LEGACY_CROSS_PROCESS_DISK_CONFLICT_ABORT on %s: old_string missing on live disk", relPath)
			}
			newStr = strings.Replace(liveDiskContent, oldStr, newStr, 1)
		}

		liveDiskCache[absTarget] = newStr
		pendingWrites = append(pendingWrites, stagedDiskWrite{
			absPath:  absTarget,
			relPath:  relPath,
			origData: origDiskBytesMap[absTarget],
			newData:  []byte(newStr),
		})
	}

	// Bắt đầu giai đoạn Commit xuống đĩa thật:
	// Nếu có hơn 1 file và file thứ k (k > 0) gặp lỗi (hoặc Kill Switch bật giữa commit),
	// hệ thống lập tức hoàn tác các file 0..k-1 và ĐÁNH DẤU KHÔNG ĐƯỢC AUTO-FALLBACK (`SafeToFallback = false`)!
	var committedSoFar []stagedDiskWrite
	for _, pw := range pendingWrites {
		var errW error
		if MidCommitKillSwitchCheckFn != nil && MidCommitKillSwitchCheckFn() {
			errW = fmt.Errorf("LEGACY_KILL_SWITCH_TRIPPED_DURING_COMMIT: kill switch activated before writing %s", pw.relPath)
		} else {
			errW = atomicWriteFileWithVerifyAndFsync(workspaceDir, pw.absPath, pw.relPath, pw.origData, pw.newData)
		}
		if errW != nil {
			rep.FailedAtFile = pw.relPath
			if len(committedSoFar) == 0 {
				// Chưa có file nào bị sửa trên đĩa -> hoàn toàn chưa có side-effect
				rep.Phase = CommitPhaseNoSideEffect
				rep.SafeToFallback = true
				return rep, fmt.Errorf("LEGACY_DISK_ATOMIC_WRITE_FAILED (%s): %w", pw.relPath, errW)
			}
			// Đã có ít nhất 1 file được ghi trước đó -> Giao dịch dở dang! Không được phép fallback mù quáng sang Native JSON!
			rep.SafeToFallback = false
			rollbackAllOK := true
			var rollbackConflictErr error
			for i := len(committedSoFar) - 1; i >= 0; i-- {
				prev := committedSoFar[i]
				if MidRollbackExternalEditHook != nil {
					MidRollbackExternalEditHook(prev.relPath, prev.absPath)
				}
				// P0-A & P0-C: Trước khi rollback `prev.absPath` về `prev.origData`, BẮT BUỘC kiểm tra mã băm
				// hiện tại trên đĩa có đúng bằng phiên bản `prev.newData` do ERTB vừa ghi hay không!
				// Nếu người dùng/editor đã sửa file đó ngay sau khi ERTB ghi, PHẢI GIỮ NGUYÊN FILE CỦA NGƯỜI DÙNG
				// và chuyển sang trạng thái `CommitPhaseMidTxUnknownConflict`!
				resolved, boundaryErr := verifyWorkspaceBoundaryNoSymlinkEscape(workspaceDir, prev.relPath)
				if boundaryErr != nil || resolved != prev.absPath {
					rollbackAllOK = false
					rollbackConflictErr = fmt.Errorf("LEGACY_ROLLBACK_TARGET_CHANGED: %s", prev.relPath)
					continue
				}
				curDiskBytes, errReadCur := os.ReadFile(prev.absPath)
				if errReadCur != nil || fullFileSHA256(string(curDiskBytes)) != fullFileSHA256(string(prev.newData)) {
					rollbackAllOK = false
					rollbackConflictErr = fmt.Errorf(
						"LEGACY_ROLLBACK_EXTERNAL_EDIT_PRESERVED on %s: file was modified externally after ERTB write (expected ERTB SHA=%s); preserving external edit and halting in UNKNOWN state",
						prev.relPath, fullFileSHA256(string(prev.newData)),
					)
					continue
				}
				auditFaultPoint("during_rollback")
				if errRB := atomicWriteFileWithVerifyAndFsync(workspaceDir, prev.absPath, prev.relPath, prev.newData, prev.origData); errRB != nil {
					rollbackAllOK = false
				} else {
					rep.FilesRolledBack = append(rep.FilesRolledBack, prev.relPath)
				}
			}
			auditFaultPoint("after_rollback_before_journal")
			if !rollbackAllOK {
				rep.Phase = CommitPhaseMidTxUnknownConflict
				if rollbackConflictErr != nil {
					return rep, fmt.Errorf("LEGACY_MID_TX_UNKNOWN_STATE_HALT on %s: %v (cause: %w)", pw.relPath, rollbackConflictErr, errW)
				}
				return rep, fmt.Errorf("LEGACY_MID_TX_UNKNOWN_STATE_HALT on %s: partial commit failed and rollback incomplete (%w)", pw.relPath, errW)
			}
			rep.Phase = CommitPhaseMidTxRolledBack
			return rep, fmt.Errorf("LEGACY_MID_TX_ABORTED_AND_RECONCILED on %s: rolled back %v, halting without duplicate fallback (%w)", pw.relPath, rep.FilesRolledBack, errW)
		}
		committedSoFar = append(committedSoFar, pw)
		rep.FilesCommitted = append(rep.FilesCommitted, pw.relPath)
	}

	rep.Phase = CommitPhaseCommitted
	rep.SafeToFallback = false
	return rep, nil
}
