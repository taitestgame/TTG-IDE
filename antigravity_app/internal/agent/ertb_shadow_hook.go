// ============================================================================
// TỆP: internal/agent/ertb_shadow_hook.go
// MỤC ĐÍCH: Điểm nối quan sát thụ động (Passive Shadow Hook) của Giai đoạn 1
//           tại ranh giới điều phối Tool Call của `AgentRuntime` mà KHÔNG sửa
//           `model_client.go` và KHÔNG thay đổi hành vi của luồng Native.
// ============================================================================

package agent

import (
	"ttgide/internal/agent/ertb"
	"ttgide/internal/logger"
)

func init() {
	ertb.DefaultShadowObserver().SetLogSink(func(_ ertb.ShadowTelemetryRecord, compactJSON string) {
		logger.Log("INFO", "ERTBShadow", compactJSON)
	})
}

// observeERTBShadowTurn được gọi tại ranh giới ngay sau khi `parsedOutput.ToolCalls`
// đã được chuẩn hóa nhưng trước khi `PlanToolBatchSegments` thực thi công cụ.
//   - Nếu `ERTBShadowEnabled == false` VÀ biến môi trường `ERTB_SHADOW_ENABLED` tắt:
//     hàm thoát ngay lập tức (0 cấp phát bộ nhớ, 0 goroutine).
//   - Khi bật: sao chép dữ liệu sang `ertb.ShadowObservationInput` và chạy bất đồng bộ
//     trong vùng staging bộ nhớ cô lập.
func (h *AgentRuntime) observeERTBShadowTurn(
	sessionID string,
	turn int,
	cfg AgentRuntimeConfig,
	workspaceRoot string,
	parsedOutput *ParsedModelOutput,
) {
	if parsedOutput == nil || len(parsedOutput.ToolCalls) == 0 {
		return
	}
	if !ertb.ShadowAllowed(cfg.ERTBShadowEnabled) {
		return
	}

	views := make([]ertb.NativeToolCallView, len(parsedOutput.ToolCalls))
	for i, tc := range parsedOutput.ToolCalls {
		clonedArgs := make(map[string]any, len(tc.Arguments))
		for k, v := range tc.Arguments {
			clonedArgs[k] = v
		}
		views[i] = ertb.NativeToolCallView{
			ID:        tc.ID,
			Name:      tc.Name,
			Arguments: clonedArgs,
		}
	}

	var pTok, cTok, totTok, cachedTok, reasonTok int
	provider := cfg.ProviderName
	if provider == "" {
		provider = cfg.ProviderID
	}
	if parsedOutput.Usage != nil {
		pTok = parsedOutput.Usage.PromptTokens
		cTok = parsedOutput.Usage.CompletionTokens
		totTok = parsedOutput.Usage.TotalTokens
		cachedTok = parsedOutput.Usage.CachedTokens
		reasonTok = parsedOutput.Usage.ReasoningTokens
		if provider == "" {
			provider = parsedOutput.Usage.Provider
		}
	}

	ertb.DefaultShadowObserver().ObserveTurnAsync(ertb.ShadowObservationInput{
		SessionID:        sessionID,
		Turn:             turn,
		Provider:         provider,
		Model:            cfg.Model,
		Endpoint:         cfg.BaseURL,
		WorkspaceRoot:    workspaceRoot,
		RawAssistantText: parsedOutput.ContentText,
		NativeToolCalls:  views,
		PromptTokens:     pTok,
		CompletionTokens: cTok,
		CachedTokens:     cachedTok,
		ReasoningTokens:  reasonTok,
		TotalTokens:      totTok,
		ForceEnabled:     cfg.ERTBShadowEnabled, // chỉ bật cho lượt này, không đụng cờ toàn cục
		// Chụp đồng bộ TRƯỚC khi Native thực thi (giới hạn 512KB), tránh đọc nhầm file đã bị sửa.
		StagingFiles: ertb.SnapshotTargetFiles(workspaceRoot, views),
	})
}

