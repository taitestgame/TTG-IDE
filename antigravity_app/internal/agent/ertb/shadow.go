// ============================================================================
// TỆP: internal/agent/ertb/shadow.go
// MỤC ĐÍCH: ERTB Hybrid Shadow Mode Engine (Giai đoạn 1 — Passive Observation).
//           - Ba nguyên tắc bất biến của Giai đoạn 1:
//             1. KHÔNG thay đổi hành vi hiện tại của IDE (Native Tool Calling
//                vẫn xử lý 100% yêu cầu).
//             2. ERTB chỉ quan sát, phân tích và so sánh trên bản sao bộ nhớ
//                cô lập (In-Memory Staging). Tuyệt đối không ghi workspace thật,
//                không chạy terminal, không gọi thêm API tới provider.
//             3. Bật/tắt tức thì bằng Feature Flag (`ERTB_SHADOW_ENABLED=false`
//                mặc định hoặc ghi đè nguyên tử trong bộ nhớ), giới hạn nghiêm
//                ngặt CPU/RAM/Timeout/Concurrency và bọc `recover()` để mọi lỗi
//                hoặc panic của Shadow không bao giờ ảnh hưởng luồng Native.
// ============================================================================

package ertb

import (
	"context"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	DefaultMaxConcurrentShadowTasks = 4
	DefaultShadowAnalysisTimeout    = 250 * time.Millisecond
	DefaultMaxStagingFileBytes      = 128 * 1024 // Tối đa 128KB mỗi file đọc vào bộ nhớ staging
	DefaultMaxStagingTotalBytes     = 512 * 1024 // Tối đa 512KB tổng bộ nhớ staging cho 1 lượt Shadow
)

// Feature Flag nguyên tử:
//   - `shadowFlagOverride`: 0 = đọc biến môi trường `ERTB_SHADOW_ENABLED` (mặc định false),
//     1 = cưỡng bức BẬT (`true`), -1 = cưỡng bức TẮT (`false`).
var shadowFlagOverride int32

// SetShadowEnabled cho phép bật/tắt tức thì ERTB Shadow Mode tại runtime mà không cần khởi động lại IDE.
func SetShadowEnabled(enabled bool) {
	if enabled {
		atomic.StoreInt32(&shadowFlagOverride, 1)
	} else {
		atomic.StoreInt32(&shadowFlagOverride, -1)
	}
}

// ResetShadowFlagToEnv đưa Feature Flag về chế độ đọc trực tiếp từ biến môi trường `ERTB_SHADOW_ENABLED`.
func ResetShadowFlagToEnv() {
	atomic.StoreInt32(&shadowFlagOverride, 0)
}

// IsShadowEnabled kiểm tra trạng thái Feature Flag `ERTB_SHADOW_ENABLED` (mặc định `false`).
func IsShadowEnabled() bool {
	return shadowAllowed(false)
}

// ShadowAllowed cho biết Shadow có được chạy cho một lượt có cấu hình phiên `force` hay không.
func ShadowAllowed(force bool) bool {
	return shadowAllowed(force)
}

// shadowAllowed: kill switch `SetShadowEnabled(false)` luôn thắng; `force` (cấu hình từng phiên)
// chỉ bật cho chính lượt đó và KHÔNG thay đổi cờ toàn cục.
func shadowAllowed(force bool) bool {
	switch atomic.LoadInt32(&shadowFlagOverride) {
	case 1:
		return true
	case -1:
		return false
	default:
		v := strings.ToLower(strings.TrimSpace(os.Getenv("ERTB_SHADOW_ENABLED")))
		return force || v == "true" || v == "1" || v == "yes" || v == "on"
	}
}

// NativeToolCallView là bản sao chỉ đọc của `agent.ToolCall` truyền sang bộ quan sát Shadow.
type NativeToolCallView struct {
	ID        string         `json:"id"`
	Name      string         `json:"name"`
	Arguments map[string]any `json:"arguments"`
}

// ShadowObservationInput chứa dữ liệu đầu vào đã sao chép độc lập cho 1 lượt quan sát Shadow.
type ShadowObservationInput struct {
	SessionID        string
	Turn             int
	Provider         string
	Model            string
	Endpoint         string
	WorkspaceRoot    string
	RawAssistantText string
	NativeToolCalls  []NativeToolCallView
	PromptTokens     int
	CompletionTokens int
	CachedTokens     int
	ReasoningTokens  int
	TotalTokens      int
	// ForceEnabled bật Shadow cho riêng lượt này (cấu hình phiên); kill switch toàn cục vẫn thắng.
	ForceEnabled bool
	// StagingFiles là ảnh chụp nội dung file TRƯỚC khi Native thực thi (key = đường dẫn tương đối).
	// Nếu nil, observer tự đọc đĩa (có thể đã bị Native sửa — chỉ dùng trong test).
	StagingFiles map[string]string
	// TestSimulatePanic chỉ dùng trong kiểm thử nghiệm thu để chứng minh khi Shadow panic,
	// luồng Native vẫn hoạt động bình thường 100%.
	TestSimulatePanic bool
}

// ShadowTelemetryRecord là cấu trúc log kiểm toán đã ẩn toàn bộ dữ liệu nhạy cảm
// (KHÔNG chứa API key, token bí mật, hay mã nguồn nguyên văn).
type ShadowTelemetryRecord struct {
	Timestamp            string                  `json:"timestamp"`
	SessionID            string                  `json:"sessionId"`
	Turn                 int                     `json:"turn"`
	Provider             string                  `json:"provider"`
	Model                string                  `json:"model"`
	RedactedEndpoint     string                  `json:"redactedEndpoint"`
	NativeActualProtocol ProtocolMode            `json:"nativeActualProtocol"`
	RecommendedProtocol  ProtocolMode            `json:"recommendedProtocol"`
	RouterEvaluation     AdaptiveRouteEvaluation `json:"routerEvaluation"`
	NativeCallCount      int                     `json:"nativeCallCount"`
	ShadowParseSuccess   bool                    `json:"shadowParseSuccess"`
	ShadowParseReason    string                  `json:"shadowParseReason"`
	IREquivalent         bool                    `json:"irEquivalent"`
	SnapshotEquivalent   bool                    `json:"snapshotEquivalent"`
	NativeStateSHA256    string                  `json:"nativeStateSha256"`
	ERTBV4StateSHA256    string                  `json:"ertbV4StateSha256,omitempty"`
	ERTBNextStateSHA256  string                  `json:"ertbNextStateSha256,omitempty"`
	PromptTokens         int                     `json:"promptTokens"`
	CompletionTokens     int                     `json:"completionTokens"`
	CachedTokens         int                     `json:"cachedTokens"`
	ReasoningTokens      int                     `json:"reasoningTokens"`
	TotalTokens          int                     `json:"totalTokens"`
	AnalysisDurationUs   int64                   `json:"analysisDurationUs"`
	ShadowError          string                  `json:"shadowError,omitempty"`
	RecoveredFromPanic   bool                    `json:"recoveredFromPanic,omitempty"`
}

// ShadowObserver quản lý hàng đợi giới hạn tài nguyên và lịch sử Telemetry trong bộ nhớ.
type ShadowObserver struct {
	sem        chan struct{}
	timeout    time.Duration
	mu         sync.RWMutex
	records    []ShadowTelemetryRecord
	maxRecords int
	logSink    func(record ShadowTelemetryRecord, compactJSON string)
}

var defaultObserver = NewShadowObserver(DefaultMaxConcurrentShadowTasks, DefaultShadowAnalysisTimeout, nil)

// DefaultShadowObserver trả về singleton observer mặc định của tiến trình.
func DefaultShadowObserver() *ShadowObserver {
	return defaultObserver
}

// NewShadowObserver khởi tạo bộ quan sát Shadow có giới hạn số tác vụ đồng thời (`maxConcurrent`) và `timeout`.
func NewShadowObserver(maxConcurrent int, timeout time.Duration, sink func(ShadowTelemetryRecord, string)) *ShadowObserver {
	if maxConcurrent <= 0 {
		maxConcurrent = DefaultMaxConcurrentShadowTasks
	}
	if timeout <= 0 {
		timeout = DefaultShadowAnalysisTimeout
	}
	return &ShadowObserver{
		sem:        make(chan struct{}, maxConcurrent),
		timeout:    timeout,
		maxRecords: 256,
		logSink:    sink,
	}
}

// SetLogSink thiết lập hàm ghi log tùy chỉnh (ví dụ nối vào `logger.Log` của IDE).
func (o *ShadowObserver) SetLogSink(sink func(ShadowTelemetryRecord, string)) {
	o.mu.Lock()
	o.logSink = sink
	o.mu.Unlock()
}

// RecentRecords trả về bản sao danh sách các bản ghi Telemetry gần nhất để phục vụ kiểm định.
func (o *ShadowObserver) RecentRecords() []ShadowTelemetryRecord {
	o.mu.RLock()
	defer o.mu.RUnlock()
	out := make([]ShadowTelemetryRecord, len(o.records))
	copy(out, o.records)
	return out
}

// ClearRecords xóa lịch sử Telemetry trong bộ nhớ (dùng trong unit test).
func (o *ShadowObserver) ClearRecords() {
	o.mu.Lock()
	o.records = nil
	o.mu.Unlock()
}

func (o *ShadowObserver) recordTelemetry(rec ShadowTelemetryRecord) {
	b, _ := json.Marshal(rec)
	compact := string(b)

	o.mu.Lock()
	if len(o.records) >= o.maxRecords {
		o.records = o.records[1:]
	}
	o.records = append(o.records, rec)
	sink := o.logSink
	o.mu.Unlock()

	if sink != nil {
		sink(rec, compact)
	}
}

// RedactEndpoint ẩn mọi query string, userinfo, token hoặc key trên URL trước khi đưa vào Telemetry.
func RedactEndpoint(rawURL string) string {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return "[redacted_invalid_url]"
	}
	u.User = nil
	u.RawQuery = ""
	u.Fragment = ""
	return u.String()
}

// RedactPath chỉ giữ lại đường dẫn tương đối bên trong Workspace (không lộ thư mục người dùng trên máy chủ).
func RedactPath(workspaceRoot, targetPath string) string {
	t := strings.TrimSpace(targetPath)
	if t == "" {
		return ""
	}
	if workspaceRoot != "" && filepath.IsAbs(t) {
		if rel, err := filepath.Rel(workspaceRoot, t); err == nil && !HasDotDotPathComponent(rel) {
			return filepath.ToSlash(rel)
		}
	}
	return filepath.ToSlash(filepath.Base(t))
}

// ObserveTurnAsync chạy phân tích Shadow bất đồng bộ (non-blocking) nếu `IsShadowEnabled() == true`.
// Nếu semaphore đầy, hàm bỏ qua ngay lập tức (`SHADOW_SKIPPED_BACKPRESSURE`) để không bao giờ
// làm chậm luồng Native.
func (o *ShadowObserver) ObserveTurnAsync(in ShadowObservationInput) {
	if !shadowAllowed(in.ForceEnabled) {
		return
	}
	cloned := cloneObservationInput(in)
	select {
	case o.sem <- struct{}{}:
		go func() {
			defer func() { <-o.sem }()
			_ = o.ObserveTurnSync(cloned)
		}()
	default:
		// Hàng đợi Shadow đang đầy -> Bỏ qua không chặn luồng chính!
	}
}

// SnapshotTargetFiles đọc (chỉ đọc) các file mà tool call nhắm tới, giới hạn 128KB/file và 512KB tổng.
// Phải được gọi đồng bộ TRƯỚC khi Native thực thi để ảnh chụp phản ánh đúng trạng thái model đã thấy.
func SnapshotTargetFiles(workspaceRoot string, calls []NativeToolCallView) map[string]string {
	out := make(map[string]string)
	total := 0
	for _, tc := range calls {
		rawPath := extractStringArg(tc.Arguments, "path", "file_path", "TargetFile")
		if rawPath == "" || HasDotDotPathComponent(rawPath) {
			continue
		}
		relKey := RedactPath(workspaceRoot, rawPath)
		if _, exists := out[relKey]; exists {
			continue
		}
		absPath := rawPath
		if !filepath.IsAbs(absPath) && workspaceRoot != "" {
			absPath = filepath.Join(workspaceRoot, rawPath)
		}
		fi, errSt := os.Stat(absPath)
		if errSt != nil || fi.IsDir() || fi.Size() > DefaultMaxStagingFileBytes {
			continue
		}
		if total+int(fi.Size()) > DefaultMaxStagingTotalBytes {
			break
		}
		b, errR := os.ReadFile(absPath)
		if errR != nil {
			continue
		}
		out[relKey] = string(b)
		total += len(b)
	}
	return out
}

// ObserveTurnSync thực thi phân tích Shadow đồng bộ với đầy đủ chốt chặn `recover()`, `timeout` và giới hạn bộ nhớ.
// Nếu Shadow không được phép (cờ toàn cục tắt và lượt này không ForceEnabled), trả về `nil` ngay (No-Op 100%).
func (o *ShadowObserver) ObserveTurnSync(in ShadowObservationInput) (outRec *ShadowTelemetryRecord) {
	if !shadowAllowed(in.ForceEnabled) {
		return nil
	}
	start := time.Now()
	rec := ShadowTelemetryRecord{
		Timestamp:            start.UTC().Format(time.RFC3339Nano),
		SessionID:            in.SessionID,
		Turn:                 in.Turn,
		Provider:             strings.TrimSpace(in.Provider),
		Model:                strings.TrimSpace(in.Model),
		RedactedEndpoint:     RedactEndpoint(in.Endpoint),
		NativeActualProtocol: ProtocolNativeJSON,
		NativeCallCount:      len(in.NativeToolCalls),
		PromptTokens:         in.PromptTokens,
		CompletionTokens:     in.CompletionTokens,
		CachedTokens:         in.CachedTokens,
		ReasoningTokens:      in.ReasoningTokens,
		TotalTokens:          in.TotalTokens,
	}

	defer func() {
		if r := recover(); r != nil {
			rec.RecoveredFromPanic = true
			rec.ShadowParseSuccess = false
			rec.ShadowParseReason = "SHADOW_PANIC_RECOVERED"
			rec.ShadowError = fmt.Sprintf("recovered shadow panic: %v", r)
		}
		rec.AnalysisDurationUs = time.Since(start).Microseconds()
		o.recordTelemetry(rec)
		outRec = &rec
	}()

	ctx, cancel := context.WithTimeout(context.Background(), o.timeout)
	defer cancel()

	if in.TestSimulatePanic {
		panic("simulated shadow analyzer fault")
	}

	// Thu thập danh sách file mục tiêu và phân loại công cụ từ bản sao NativeToolCalls:
	var targetFiles []string
	seenFiles := make(map[string]bool)
	editSteps := 0
	isExternalOrMCP := false

	for _, tc := range in.NativeToolCalls {
		name := strings.ToLower(strings.TrimSpace(tc.Name))
		if strings.HasPrefix(name, "mcp__") || name == "call_mcp_tool" || name == "web_search" || name == "fetch_web_request" || name == "run_command" {
			isExternalOrMCP = true
		}
		if name == "edit_file" || name == "replace_file_content" || name == "multi_replace_file_content" || name == "write_file" || name == "write_to_file" {
			editSteps++
		}
		if p := extractStringArg(tc.Arguments, "path", "file_path", "TargetFile"); p != "" {
			redacted := RedactPath(in.WorkspaceRoot, p)
			if !seenFiles[redacted] {
				seenFiles[redacted] = true
				targetFiles = append(targetFiles, redacted)
			}
		}
	}

	// Ảnh chụp staging: ưu tiên bản chụp đồng bộ TRƯỚC khi Native thực thi (tránh đọc file đã bị Native sửa).
	stagingBase := in.StagingFiles
	if stagingBase == nil {
		stagingBase = SnapshotTargetFiles(in.WorkspaceRoot, in.NativeToolCalls)
	}
	hasDupReceivers := false
	for relKey, content := range stagingBase {
		if strings.HasSuffix(strings.ToLower(relKey), ".go") && detectDuplicateReceiverMethodNames(content) {
			hasDupReceivers = true
			break
		}
	}
	if ctx.Err() != nil {
		rec.ShadowError = "SHADOW_TIMEOUT_EXCEEDED"
		rec.ShadowParseReason = "TIMEOUT"
		return &rec
	}

	// Chạy Adaptive Router để lấy lựa chọn đề xuất độc lập:
	routeEval := EvaluateAdaptiveProtocol(AdaptiveRouteInput{
		Provider:                    in.Provider,
		Model:                       in.Model,
		Endpoint:                    rec.RedactedEndpoint,
		TargetFiles:                 targetFiles,
		EditStepCount:               editSteps,
		HasDuplicateReceiverMethods: hasDupReceivers,
		IsExternalOrMCPTool:         isExternalOrMCP,
		RawReliabilityScore:         0.98,
		PromptTokensActual:          in.PromptTokens,
		CachedTokensActual:          in.CachedTokens,
		CompletionTokensActual:      in.CompletionTokens,
		ReasoningTokensActual:       in.ReasoningTokens,
	})
	rec.RouterEvaluation = routeEval
	rec.RecommendedProtocol = routeEval.RecommendedMode

	// Nếu không có thao tác sửa file nào (ví dụ chỉ `read_file` / `grep_search` hoặc trả lời văn bản):
	if editSteps == 0 || len(stagingBase) == 0 {
		rec.ShadowParseSuccess = true
		rec.ShadowParseReason = "NON_EDIT_OR_INSPECTION_TURN"
		rec.IREquivalent = true
		rec.SnapshotEquivalent = true
		baseHash := ComputeWorkspaceStateSHA256(stagingBase)
		rec.NativeStateSHA256 = baseHash
		return &rec
	}

	// Mô phỏng áp dụng Native Tool Calls trên bản sao bộ nhớ `stagingNative` và tổng hợp lệnh tương đương của ERTB v4 & ERTB Next:
	stagingNative := cloneStringMap(stagingBase)
	stagingV4 := cloneStringMap(stagingBase)
	stagingNext := cloneStringMap(stagingBase)

	var nativeIR CanonicalToolIR
	nativeIR.ProtocolFamily = string(ProtocolNativeJSON)
	var v4IR CanonicalToolIR
	v4IR.ProtocolFamily = string(ProtocolERTBV4Patch)
	var nextIR CanonicalToolIR
	nextIR.ProtocolFamily = string(ProtocolSemanticDelta)

	allV4Succeeded := true
	allNextSucceeded := true
	var parseReasons []string

	for _, tc := range in.NativeToolCalls {
		if ctx.Err() != nil {
			rec.ShadowError = "SHADOW_TIMEOUT_EXCEEDED"
			rec.ShadowParseReason = "TIMEOUT"
			return &rec
		}
		name := strings.ToLower(strings.TrimSpace(tc.Name))
		if name != "edit_file" && name != "replace_file_content" {
			continue
		}
		rawPath := extractStringArg(tc.Arguments, "path", "file_path", "TargetFile")
		relKey := RedactPath(in.WorkspaceRoot, rawPath)
		src, ok := stagingNative[relKey]
		if !ok {
			continue
		}
		oldStr := extractStringArg(tc.Arguments, "old_string", "target", "TargetContent")
		newStr := extractStringArg(tc.Arguments, "new_string", "replacement", "ReplacementContent")
		if oldStr == "" || !strings.Contains(src, oldStr) {
			allV4Succeeded = false
			allNextSucceeded = false
			parseReasons = append(parseReasons, "NATIVE_OLD_STRING_NOT_FOUND_IN_STAGING")
			continue
		}

		// 1. Áp dụng Native trên bộ nhớ `stagingNative`:
		natUpdated := strings.Replace(src, oldStr, newStr, 1)
		stagingNative[relKey] = natUpdated
		nativeIR.Operations = append(nativeIR.Operations, CanonicalOperation{
			ToolName:          "edit_file",
			TargetFile:        relKey,
			PreconditionHash:  ShortHash(oldStr),
			MutatedResultHash: ShortHash(natUpdated),
			IsMutating:        true,
		})

		// 2. Biên dịch sang ERTB-Ultra v4 (`!patch <file> @L<a>..L<b>#<hash>`) và kiểm chứng parser + in-memory apply:
		sLine, eLine := locateLineSpan(src, oldStr)
		if sLine > 0 && eLine >= sLine {
			aHash := ComputeAnchorHash(src, sLine, eLine)
			rawV4Block := fmt.Sprintf("!patch %s @L%02d..L%02d#%s len=%d\n<<<\n%s\n>>>", relKey, sLine, eLine, aHash, len(newStr), newStr)
			parsedV4, errPV4 := ParseV4PatchBlock(rawV4Block)
			if errPV4 != nil {
				allV4Succeeded = false
				parseReasons = append(parseReasons, "V4_PARSE_ERR:"+errPV4.Error())
			} else {
				v4Updated, spanStr, errAV4 := ApplyV4PatchInMemory(stagingV4[relKey], parsedV4)
				if errAV4 != nil {
					allV4Succeeded = false
					parseReasons = append(parseReasons, "V4_APPLY_ERR:"+errAV4.Error())
				} else {
					stagingV4[relKey] = v4Updated
					v4IR.Operations = append(v4IR.Operations, CanonicalOperation{
						ToolName:          "edit_file",
						TargetFile:        relKey,
						SymbolOrSpan:      spanStr,
						PreconditionHash:  aHash,
						MutatedResultHash: ShortHash(v4Updated),
						IsMutating:        true,
					})
				}
			}
		} else {
			allV4Succeeded = false
		}

		// 3. Nếu là file `.go`, biên dịch sang ERTB-Ultra Next (`!delta <file>::<symbol>` có `EXPECT` khi là phép gán):
		if strings.HasSuffix(strings.ToLower(relKey), ".go") {
			symName := locateEnclosingGoSymbol(stagingNext[relKey], sLine)
			if symName != "" {
				var parsedDelta *SemanticDeltaDirective
				var errPD error
				if lhs, expRHS, setRHS, okAssign := inferExpectedLHSAssignment(oldStr, newStr); okAssign {
					rawDelta := fmt.Sprintf("!delta %s::%s\nEXPECT `%s` = `%s`\nSET `%s` = `%s`\n>>>", relKey, symName, lhs, expRHS, lhs, setRHS)
					parsedDelta, errPD = ParseSemanticDeltaWire(rawDelta)
				} else if !strings.Contains(strings.TrimSpace(oldStr), "\n") && !strings.Contains(strings.TrimSpace(newStr), "\n") {
					rawDelta := fmt.Sprintf("!delta %s::%s\nREPLACE `%s` -> `%s`\n>>>", relKey, symName, strings.TrimSpace(oldStr), strings.TrimSpace(newStr))
					parsedDelta, errPD = ParseSemanticDeltaWire(rawDelta)
				} else {
					// Khối sửa nhiều dòng: kiểm tra header qua ParseSemanticDeltaWire và truyền nguyên vẹn `oldStr` / `newStr`
					rawDelta := fmt.Sprintf("!delta %s::%s\nREPLACE `<multiline>` -> `<multiline>`\n>>>", relKey, symName)
					parsedDelta, errPD = ParseSemanticDeltaWire(rawDelta)
					if parsedDelta != nil {
						parsedDelta.OldExpr = oldStr
						parsedDelta.NewExpr = newStr
					}
				}
				if errPD != nil {
					allNextSucceeded = false
					parseReasons = append(parseReasons, "NEXT_PARSE_ERR:"+errPD.Error())
				} else {
					nextUpdated, spanStr, errAD := ApplySemanticDeltaAST(stagingNext[relKey], parsedDelta)
					if errAD != nil {
						allNextSucceeded = false
						parseReasons = append(parseReasons, "NEXT_AST_ERR:"+errAD.Error())
					} else {
						stagingNext[relKey] = nextUpdated
						nextIR.Operations = append(nextIR.Operations, CanonicalOperation{
							ToolName:          "edit_file",
							TargetFile:        relKey,
							SymbolOrSpan:      symName + "@" + spanStr,
							PreconditionHash:  ShortHash(oldStr),
							MutatedResultHash: ShortHash(nextUpdated),
							IsMutating:        true,
						})
					}
				}
			} else {
				allNextSucceeded = false
				parseReasons = append(parseReasons, "NEXT_TOPLEVEL_NON_FUNC_EDIT")
			}
		} else {
			allNextSucceeded = false
		}
	}

	nativeIR.StateSHA256 = ComputeWorkspaceStateSHA256(stagingNative)
	v4IR.StateSHA256 = ComputeWorkspaceStateSHA256(stagingV4)
	nextIR.StateSHA256 = ComputeWorkspaceStateSHA256(stagingNext)

	rec.NativeStateSHA256 = nativeIR.StateSHA256
	rec.ERTBV4StateSHA256 = v4IR.StateSHA256
	rec.ERTBNextStateSHA256 = nextIR.StateSHA256

	rec.ShadowParseSuccess = allV4Succeeded || allNextSucceeded
	if len(parseReasons) == 0 {
		rec.ShadowParseReason = "OK_ALL_SHADOW_CANDIDATES_VERIFIED"
	} else {
		rec.ShadowParseReason = strings.Join(parseReasons, "; ")
	}

	// Đối chiếu tính tương đương của IR và Snapshot SHA-256:
	rec.SnapshotEquivalent = (allV4Succeeded && v4IR.StateSHA256 == nativeIR.StateSHA256) ||
		(allNextSucceeded && nextIR.StateSHA256 == nativeIR.StateSHA256)
	rec.IREquivalent = rec.SnapshotEquivalent && len(nativeIR.Operations) > 0 &&
		(len(v4IR.Operations) == len(nativeIR.Operations) || len(nextIR.Operations) == len(nativeIR.Operations))

	return &rec
}

func cloneObservationInput(in ShadowObservationInput) ShadowObservationInput {
	out := in
	if len(in.NativeToolCalls) > 0 {
		out.NativeToolCalls = make([]NativeToolCallView, len(in.NativeToolCalls))
		for i, tc := range in.NativeToolCalls {
			clonedArgs := make(map[string]any, len(tc.Arguments))
			for k, v := range tc.Arguments {
				clonedArgs[k] = v
			}
			out.NativeToolCalls[i] = NativeToolCallView{
				ID:        tc.ID,
				Name:      tc.Name,
				Arguments: clonedArgs,
			}
		}
	}
	if in.StagingFiles != nil {
		out.StagingFiles = cloneStringMap(in.StagingFiles)
	}
	return out
}

// inferExpectedLHSAssignment kiểm tra xem `oldStr` và `newStr` có phải phép gán 1 dòng cùng biến LHS
// (ví dụ `\tfeeBps := 250` -> `\tfeeBps := 150`) hay không, để sinh đúng lệnh `EXPECT <lhs> = <oldRHS> | SET <lhs> = <newRHS>`.
func inferExpectedLHSAssignment(oldStr, newStr string) (lhs, oldRHS, newRHS string, ok bool) {
	o := strings.TrimSpace(oldStr)
	n := strings.TrimSpace(newStr)
	if strings.Contains(o, "\n") || strings.Contains(n, "\n") {
		return "", "", "", false
	}
	parseAssign := func(s string) (string, string, bool) {
		if idx := strings.Index(s, ":="); idx > 0 {
			l := strings.TrimSpace(s[:idx])
			r := strings.TrimSpace(s[idx+2:])
			return l, r, l != "" && r != "" && !strings.ContainsAny(l, " \t()")
		}
		if idx := strings.Index(s, "="); idx > 0 && (idx == 0 || s[idx-1] != '!' && s[idx-1] != '=' && s[idx-1] != '<' && s[idx-1] != '>') {
			l := strings.TrimSpace(s[:idx])
			r := strings.TrimSpace(s[idx+1:])
			return l, r, l != "" && r != "" && !strings.ContainsAny(l, " \t()")
		}
		return "", "", false
	}
	l1, r1, ok1 := parseAssign(o)
	l2, r2, ok2 := parseAssign(n)
	if ok1 && ok2 && l1 == l2 {
		return l1, r1, r2, true
	}
	return "", "", "", false
}

func cloneStringMap(m map[string]string) map[string]string {
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func extractStringArg(args map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := args[k].(string); ok && strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func locateLineSpan(content, snippet string) (int, int) {
	normContent := strings.ReplaceAll(content, "\r\n", "\n")
	normSnippet := strings.ReplaceAll(snippet, "\r\n", "\n")
	idx := strings.Index(normContent, normSnippet)
	if idx < 0 {
		return 0, 0
	}
	startLine := 1 + strings.Count(normContent[:idx], "\n")
	endLine := startLine + strings.Count(normSnippet, "\n")
	return startLine, endLine
}

func locateEnclosingGoSymbol(src string, targetLine int) string {
	if targetLine <= 0 {
		return ""
	}
	fset := token.NewFileSet()
	fAST, err := parser.ParseFile(fset, "staging.go", src, 0)
	if err != nil {
		return ""
	}
	for _, decl := range fAST.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name == nil {
			continue
		}
		sL := fset.Position(fn.Pos()).Line
		eL := fset.Position(fn.End()).Line
		if targetLine >= sL && targetLine <= eL {
			if fn.Recv != nil && len(fn.Recv.List) > 0 {
				if recv := extractReceiverTypeName(fn.Recv.List[0].Type); recv != "" {
					return recv + "." + fn.Name.Name
				}
			}
			return fn.Name.Name
		}
	}
	return ""
}

func detectDuplicateReceiverMethodNames(src string) bool {
	fset := token.NewFileSet()
	fAST, err := parser.ParseFile(fset, "staging.go", src, 0)
	if err != nil {
		return false
	}
	methodCount := make(map[string]int)
	for _, decl := range fAST.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name == nil || fn.Recv == nil || len(fn.Recv.List) == 0 {
			continue
		}
		methodCount[fn.Name.Name]++
		if methodCount[fn.Name.Name] > 1 {
			return true
		}
	}
	return false
}
