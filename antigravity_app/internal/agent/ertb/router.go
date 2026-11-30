// ============================================================================
// TỆP: internal/agent/ertb/router.go
// MỤC ĐÍCH: Adaptive Tool Protocol Router (Giai đoạn 1 — Shadow Mode).
//           Tính toán chi phí độc lập của từng ứng viên (Native JSON, ERTB v4,
//           ERTB Next) dựa trên số liệu thực nghiệm T36:
//             - ERTB Next tiết kiệm ~26 output tokens cho 3 bước sửa (~9 output
//               tokens/bước) so với ERTB v4 `#hash` (171 -> 145 tokens), nhưng
//               tốn thêm ~152 prompt tokens khi chưa được Context Cache.
//             - So với Native JSON AST Delta, ERTB Next tiết kiệm ~127 output
//               tokens (272 -> 145 tokens).
//             - Router tính toán điểm chi phí có trọng số (Weighted Token Cost)
//               cho từng ứng viên độc lập theo tỷ lệ `CachedPromptRatio`,
//               `OutputTokenWeight` và `HasDuplicateReceiverMethods`, ghi nhận
//               lựa chọn dự kiến vào Telemetry để hiệu chỉnh thực tế.
// ============================================================================

package ertb

import (
	"fmt"
	"strings"
)

// CandidateCostEstimate lưu chi phí ước tính của một ứng viên giao thức.
type CandidateCostEstimate struct {
	Mode                ProtocolMode `json:"mode"`
	EstPromptOverhead   int          `json:"estPromptOverhead"`
	EstEffectivePrompt  float64      `json:"estEffectivePrompt"`
	EstOutputTokens     int          `json:"estOutputTokens"`
	EstTotalWeighted    float64      `json:"estTotalWeighted"`
	SupportsASTReceiver bool         `json:"supportsAstReceiver"`
}

// AdaptiveRouteInput chứa thông tin ngữ cảnh của lượt gọi để Router đánh giá.
type AdaptiveRouteInput struct {
	Provider                    string   `json:"provider"`
	Model                       string   `json:"model"`
	Endpoint                    string   `json:"endpoint"`
	TargetFiles                 []string `json:"targetFiles"`
	EditStepCount               int      `json:"editStepCount"`
	HasDuplicateReceiverMethods bool     `json:"hasDuplicateReceiverMethods"`
	IsExternalOrMCPTool         bool     `json:"isExternalOrMcpTool"`
	RawReliabilityScore         float64  `json:"rawReliabilityScore"` // Mặc định 1.0 nếu chưa có lịch sử lỗi
	PromptTokensActual          int      `json:"promptTokensActual"`
	CachedTokensActual          int      `json:"cachedTokensActual"`
	CompletionTokensActual      int      `json:"completionTokensActual"`
	ReasoningTokensActual       int      `json:"reasoningTokensActual"`
	OutputTokenCostMultiplier   float64  `json:"outputTokenCostMultiplier"` // Mặc định 1.0 khi tính tổng token; có thể đặt 3.0–4.0 khi tính giá tiền API
	CachedTokenDiscountFactor   float64  `json:"cachedTokenDiscountFactor"` // Tỷ lệ tính phí của cached token (VD: 0.25 trên Gemini, 1.0 khi tính thuần số lượng token)
}

// AdaptiveRouteEvaluation chứa kết quả đánh giá độc lập của tất cả các ứng viên
// và giao thức được Router đề xuất (không ép ERTB Next thắng khi tổng chi phí cao hơn).
type AdaptiveRouteEvaluation struct {
	RecommendedMode ProtocolMode            `json:"recommendedMode"`
	NativeActual    ProtocolMode            `json:"nativeActual"`
	Candidates      []CandidateCostEstimate `json:"candidates"`
	NetAdvantageVsV4 float64                `json:"netAdvantageVsV4"` // Chênh lệch chi phí giữa ERTB v4 và ERTB Next (dương = Next rẻ hơn)
	Rationale       string                  `json:"rationale"`
}

// EvaluateAdaptiveProtocol tính toán độc lập chi phí của 3 ứng viên chính:
//   1. `NATIVE_JSON`
//   2. `ERTB_V4_PATCH` (`!patch @La..Lb#<hash>`)
//   3. `ERTB_SEMANTIC_DELTA` / `ERTB_EXECUTABLE_GRAPH` (ERTB Next)
// Quy tắc nghiêm ngặt từ Kiểm toán T36:
//   - Khi so sánh ERTB Next với ERTB v4, chỉ dùng mức tiết kiệm thực tế giữa Next và v4
//     (~8.67 output tokens / bước sửa, tương ứng 26 output tokens cho 3 bước sửa: 171 -> 145),
//     TUYỆT ĐỐI KHÔNG lấy con số 87–127 tokens của nhánh đối chứng JSON AST Delta!
//   - Không tự động chọn ERTB Next chỉ vì `CachedTokensActual > 0`; phải nhân đúng tỷ lệ
//     `cachedRatio` và `CachedTokenDiscountFactor` để xem phần tiết kiệm output có vượt qua
//     phần `EstEffectivePrompt` còn lại hay không.
func EvaluateAdaptiveProtocol(in AdaptiveRouteInput) AdaptiveRouteEvaluation {
	steps := in.EditStepCount
	if steps <= 0 {
		steps = 1
	}
	outWeight := in.OutputTokenCostMultiplier
	if outWeight <= 0 {
		outWeight = 1.0
	}
	cacheDiscount := in.CachedTokenDiscountFactor
	if cacheDiscount <= 0 {
		// Nếu tính theo tổng token vật lý trên hóa đơn usage count, cached token vẫn nằm trong prompt_tokens (factor = 1.0);
		// nếu người gọi truyền hệ số chiết khấu giá (VD 0.25), dùng hệ số đó.
		cacheDiscount = 1.0
	}

	var cachedRatio float64
	if in.PromptTokensActual > 0 && in.CachedTokensActual > 0 {
		cachedRatio = float64(in.CachedTokensActual) / float64(in.PromptTokensActual)
		if cachedRatio > 1.0 {
			cachedRatio = 1.0
		}
	}

	effectiveOverhead := func(rawPromptOverhead int) float64 {
		uncachedPart := float64(rawPromptOverhead) * (1.0 - cachedRatio)
		cachedPart := float64(rawPromptOverhead) * cachedRatio * cacheDiscount
		return uncachedPart + cachedPart
	}

	// Số liệu chuẩn hóa trên mỗi bước sửa từ Benchmark T36 (3 bước sửa):
	//   - Native Function Calling: Prompt overhead ~70 tokens (tools schema), Output ~56 tokens/bước (167 / 3)
	//   - ERTB v4 #hash:           Prompt overhead ~0 tokens (cơ sở),         Output ~57 tokens/bước (171 / 3)
	//   - ERTB Next (!delta/DAG):  Prompt overhead ~152 tokens (507 - 355),   Output ~48.3 tokens/bước (145 / 3) -> tiết kiệm ~8.67 output tokens/bước (26 tokens / 3 bước) so với v4!
	natPromptOH := 70
	natOut := steps * 56
	natEffPrompt := effectiveOverhead(natPromptOH)
	candNative := CandidateCostEstimate{
		Mode:                ProtocolNativeJSON,
		EstPromptOverhead:   natPromptOH,
		EstEffectivePrompt:  natEffPrompt,
		EstOutputTokens:     natOut,
		EstTotalWeighted:    natEffPrompt + float64(natOut)*outWeight,
		SupportsASTReceiver: false,
	}

	v4PromptOH := 0
	v4Out := steps * 57
	v4EffPrompt := effectiveOverhead(v4PromptOH)
	candV4 := CandidateCostEstimate{
		Mode:                ProtocolERTBV4Patch,
		EstPromptOverhead:   v4PromptOH,
		EstEffectivePrompt:  v4EffPrompt,
		EstOutputTokens:     v4Out,
		EstTotalWeighted:    v4EffPrompt + float64(v4Out)*outWeight,
		SupportsASTReceiver: false,
	}

	nextMode := ProtocolSemanticDelta
	if steps > 1 {
		nextMode = ProtocolExecutableDAG
	}
	nextPromptOH := 152
	// Chênh lệch output thực tế giữa v4 và Next trong T36 là ~26 tokens cho 3 bước (~8.67 tokens/bước):
	nextOut := v4Out - int(float64(steps)*26.0/3.0+0.5)
	if nextOut < steps*20 {
		nextOut = steps * 20
	}
	nextEffPrompt := effectiveOverhead(nextPromptOH)
	candNext := CandidateCostEstimate{
		Mode:                nextMode,
		EstPromptOverhead:   nextPromptOH,
		EstEffectivePrompt:  nextEffPrompt,
		EstOutputTokens:     nextOut,
		EstTotalWeighted:    nextEffPrompt + float64(nextOut)*outWeight,
		SupportsASTReceiver: true,
	}

	candidates := []CandidateCostEstimate{candNative, candV4, candNext}
	netAdvNextVsV4 := candV4.EstTotalWeighted - candNext.EstTotalWeighted

	// 1. Nếu là công cụ ngoài (MCP, Web, Terminal...) hoặc độ tin cậy Raw thấp -> Luôn chọn Native JSON:
	if in.IsExternalOrMCPTool || (in.RawReliabilityScore > 0 && in.RawReliabilityScore < 0.75) {
		return AdaptiveRouteEvaluation{
			RecommendedMode:  ProtocolNativeJSON,
			NativeActual:     ProtocolNativeJSON,
			Candidates:       candidates,
			NetAdvantageVsV4: netAdvNextVsV4,
			Rationale:        "external/MCP tool or raw reliability < 0.75 -> Native JSON Function Calling",
		}
	}

	// 2. Kiểm tra xem tất cả file đích có phải là file `.go` không:
	allGo := len(in.TargetFiles) > 0
	for _, f := range in.TargetFiles {
		if !strings.HasSuffix(strings.ToLower(strings.TrimSpace(f)), ".go") {
			allGo = false
			break
		}
	}
	if !allGo {
		return AdaptiveRouteEvaluation{
			RecommendedMode:  ProtocolERTBV4Patch,
			NativeActual:     ProtocolNativeJSON,
			Candidates:       candidates,
			NetAdvantageVsV4: netAdvNextVsV4,
			Rationale:        "non-Go target files -> ERTB-Ultra v4 (!patch @La..Lb#<hash> with drift relocation)",
		}
	}

	// 3. Nếu file Go có nhiều struct cài đặt trùng tên phương thức (`HasDuplicateReceiverMethods`):
	//    Ưu tiên ERTB Next vì định vị chính xác theo AST Receiver (`StripeGateway.Charge` + `EXPECT`),
	//    tránh lỗi `AMBIGUOUS_ANCHOR_ABORT` của v4 hoặc `AMBIGUOUS_OLD_STRING_ABORT` của Native.
	if in.HasDuplicateReceiverMethods {
		return AdaptiveRouteEvaluation{
			RecommendedMode:  nextMode,
			NativeActual:     ProtocolNativeJSON,
			Candidates:       candidates,
			NetAdvantageVsV4: netAdvNextVsV4,
			Rationale:        fmt.Sprintf("Go file with duplicate receiver methods -> %s (AST Receiver-Scoped + EXPECT avoids ambiguous anchor)", nextMode),
		}
	}

	// 4. Ngược lại, chọn ứng viên có tổng chi phí có trọng số (`EstTotalWeighted`) THẤP NHẤT
	//    dựa trên phép so sánh thực tế `candNext.EstTotalWeighted` vs `candV4.EstTotalWeighted`:
	if candNext.EstTotalWeighted < candV4.EstTotalWeighted {
		return AdaptiveRouteEvaluation{
			RecommendedMode:  nextMode,
			NativeActual:     ProtocolNativeJSON,
			Candidates:       candidates,
			NetAdvantageVsV4: netAdvNextVsV4,
			Rationale: fmt.Sprintf(
				"Go edit (steps=%d, cachedRatio=%.2f): %s weighted cost (%.1f) < ERTB v4 (%.1f) by %.1f tokens",
				steps, cachedRatio, nextMode, candNext.EstTotalWeighted, candV4.EstTotalWeighted, netAdvNextVsV4,
			),
		}
	}

	return AdaptiveRouteEvaluation{
		RecommendedMode:  ProtocolERTBV4Patch,
		NativeActual:     ProtocolNativeJSON,
		Candidates:       candidates,
		NetAdvantageVsV4: netAdvNextVsV4,
		Rationale: fmt.Sprintf(
			"Go edit (steps=%d, cachedRatio=%.2f): ERTB v4 #hash weighted cost (%.1f) < %s (%.1f); saving26Per3Steps=%d output tokens does not yet offset %.1f effective prompt overhead",
			steps, cachedRatio, candV4.EstTotalWeighted, nextMode, candNext.EstTotalWeighted, v4Out-nextOut, nextEffPrompt,
		),
	}
}

