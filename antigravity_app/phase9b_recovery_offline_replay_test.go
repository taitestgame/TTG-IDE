package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"ttgide/internal/agent"
	"ttgide/internal/capabilities"
)

// Exact verbatim SSE payloads captured from live Gemini 3.5 Flash-Lite in Phase 09B (req_06_B3, req_07_B3, req_08_B3).
const phase9BExactVerbatimReq06B3SSE = "data: {\"choices\":[{\"delta\":{\"content\":\"<turn\",\"role\":\"assistant\"},\"index\":0}],\"created\":1795848211,\"id\":\"EngKa9mNJrfc4t4P-vehsAs\",\"model\":\"gemini-3.5-flash-lite\",\"object\":\"chat.completion.chunk\",\"usage\":{\"completion_tokens\":2,\"prompt_tokens\":2714,\"total_tokens\":2716}}\n\n" +
	"data: {\"choices\":[{\"delta\":{\"content\":\"_contract>{\\\"expectation\\\":\\\"inspection_report\\\",\\\"capabilities\\\":[\\\"project_read\\\"],\\\"\",\"role\":\"assistant\"},\"index\":0}],\"created\":1795848211,\"id\":\"EngKa9mNJrfc4t4P-vehsAs\",\"model\":\"gemini-3.5-flash-lite\",\"object\":\"chat.completion.chunk\",\"usage\":{\"completion_tokens\":18,\"prompt_tokens\":2714,\"total_tokens\":2732}}\n\n" +
	"data: {\"choices\":[{\"delta\":{\"content\":\"target_files\\\":[\\\"reports/03_exec_draft_memo.md\\\",\\\"reports/01_finance_\",\"role\":\"assistant\"},\"index\":0}],\"created\":1795848211,\"id\":\"EngKa9mNJrfc4t4P-vehsAs\",\"model\":\"gemini-3.5-flash-lite\",\"object\":\"chat.completion.chunk\",\"usage\":{\"completion_tokens\":42,\"prompt_tokens\":2714,\"total_tokens\":2756}}\n\n" +
	"data: {\"choices\":[{\"delta\":{\"content\":\"ledger.md\\\",\\\"reports/02_sre_postmortem.md\\\"],\\\"expected_deliverables\\\":[]}</\",\"role\":\"assistant\"},\"index\":0}],\"created\":1795848211,\"id\":\"EngKa9mNJrfc4t4P-vehsAs\",\"model\":\"gemini-3.5-flash-lite\",\"object\":\"chat.completion.chunk\",\"usage\":{\"completion_tokens\":66,\"prompt_tokens\":2714,\"total_tokens\":2780}}\n\n" +
	"data: {\"choices\":[{\"delta\":{\"content\":\"turn_contract>\",\"role\":\"assistant\"},\"index\":0}],\"created\":1795848211,\"id\":\"EngKa9mNJrfc4t4P-vehsAs\",\"model\":\"gemini-3.5-flash-lite\",\"object\":\"chat.completion.chunk\",\"usage\":{\"completion_tokens\":70,\"prompt_tokens\":2714,\"total_tokens\":2784}}\n\n" +
	"data: {\"choices\":[{\"delta\":{\"role\":\"assistant\",\"tool_calls\":[{\"extra_content\":{\"google\":{\"thought_signature\":\"EpYBCpMBAVjVB3sGpy/4u3qW0LOLe5PZTkK299IprnnNY9Cv8zFUkY0Jp1t2NaBK9TkHU/83kH7lyEXFKtRDLZ6FQBto/TJ02YMdRK4UgxJdsuLUWkVcdns0Zp9+CYx4vNoz3KgoWghB/JByoB272/0Cu4U1T2pl5GvipQXHDqJB+RYb/LwlCu++sMhqHI/OG6NEiXitomAZ\"}},\"function\":{\"arguments\":\"{}\",\"name\":\"list_dir\"},\"id\":\"call_2126649630144761080\",\"type\":\"function\"}]},\"index\":0}],\"created\":1795848211,\"id\":\"EngKa9mNJrfc4t4P-vehsAs\",\"model\":\"gemini-3.5-flash-lite\",\"object\":\"chat.completion.chunk\",\"usage\":{\"completion_tokens\":80,\"prompt_tokens\":2714,\"total_tokens\":2794}}\n\n" +
	"data: {\"choices\":[{\"delta\":{\"role\":\"assistant\"},\"finish_reason\":\"stop\",\"index\":0}],\"created\":1795848211,\"id\":\"EngKa9mNJrfc4t4P-vehsAs\",\"model\":\"gemini-3.5-flash-lite\",\"object\":\"chat.completion.chunk\",\"usage\":{\"completion_tokens\":80,\"prompt_tokens\":2714,\"total_tokens\":2794}}\n\n" +
	"data: [DONE]\n\n"

const phase9BExactVerbatimReq07B3SSE = "data: {\"choices\":[{\"delta\":{\"role\":\"assistant\",\"tool_calls\":[{\"extra_content\":{\"google\":{\"thought_signature\":\"EpYBCpMBAVjVB3vHOspE10RgeeEL4h+VeoE4HkmpIYezo3ZVKiKMpBToyrW7AtNk+z7CSsUSFwSRZzPxUTPbts8ZY8hEAYDisYOes5IqyYETB/YdaDOKLRBiDdz1rnhhmaj+K0MFvAXSzjsBl7gDfzSmw2u4cJYNu1RLhHxmk1BJG5vDB5idZ9CB280hrJ5T8bczWX9GWZQz\"}},\"function\":{\"arguments\":\"{\\\"path\\\":\\\"reports\\\"}\",\"name\":\"list_dir\"},\"id\":\"call_6887761190469843670\",\"type\":\"function\"}]},\"index\":0}],\"created\":1795848212,\"id\":\"E3gKa7qnNbbHg8UPo6-AsAI\",\"model\":\"gemini-3.5-flash-lite\",\"object\":\"chat.completion.chunk\",\"usage\":{\"completion_tokens\":16,\"prompt_tokens\":2987,\"total_tokens\":3003}}\n\n" +
	"data: {\"choices\":[{\"delta\":{\"role\":\"assistant\"},\"finish_reason\":\"stop\",\"index\":0}],\"created\":1795848212,\"id\":\"E3gKa7qnNbbHg8UPo6-AsAI\",\"model\":\"gemini-3.5-flash-lite\",\"object\":\"chat.completion.chunk\",\"usage\":{\"completion_tokens\":16,\"prompt_tokens\":2987,\"total_tokens\":3003}}\n\n" +
	"data: [DONE]\n\n"

const phase9BExactVerbatimReq08B3SSE = "data: {\"choices\":[{\"delta\":{\"role\":\"assistant\",\"tool_calls\":[{\"extra_content\":{\"google\":{\"thought_signature\":\"EpYBCpMBAVjVB3txDXAE/hcy4zZSJp0PVl1OoNVt4eS3x2A/a06f/ilpKVdna2VSCEgwcTVDMcQMfY2UYiksKJXED52nNBxXDGqGqnKYh680oiAortVaVZMtrIs55yHM4uyqnnUlyiHqLjVxIulVjXY3qdZSxRmC95S5UjdPqDUlXCFIQEopQYWN+i+39dmCrfcJUloPSWYK\"}},\"function\":{\"arguments\":\"{\\\"end_line\\\":100,\\\"start_line\\\":1,\\\"path\\\":\\\"reports/01_finance_ledger.md\\\"}\",\"name\":\"read_file\"},\"id\":\"call_8614497678218717965\",\"type\":\"function\"}]},\"index\":0}],\"created\":1795848214,\"id\":\"FXgKa7PnCcqK3LUP6IvjuAU\",\"model\":\"gemini-3.5-flash-lite\",\"object\":\"chat.completion.chunk\",\"usage\":{\"completion_tokens\":39,\"prompt_tokens\":3169,\"total_tokens\":3208}}\n\n" +
	"data: {\"choices\":[{\"delta\":{\"role\":\"assistant\",\"tool_calls\":[{\"function\":{\"arguments\":\"{\\\"end_line\\\":100,\\\"path\\\":\\\"reports/02_sre_postmortem.md\\\",\\\"start_line\\\":1}\",\"name\":\"read_file\"},\"id\":\"call_8614497678218719224\",\"type\":\"function\"}]},\"index\":0}],\"created\":1795848214,\"id\":\"FXgKa7PnCcqK3LUP6IvjuAU\",\"model\":\"gemini-3.5-flash-lite\",\"object\":\"chat.completion.chunk\",\"usage\":{\"completion_tokens\":80,\"prompt_tokens\":3169,\"total_tokens\":3249}}\n\n" +
	"data: {\"choices\":[{\"delta\":{\"role\":\"assistant\",\"tool_calls\":[{\"function\":{\"arguments\":\"{\\\"path\\\":\\\"reports/03_exec_draft_memo.md\\\",\\\"end_line\\\":100,\\\"start_line\\\":1}\",\"name\":\"read_file\"},\"id\":\"call_8614497678218716387\",\"type\":\"function\"}]},\"index\":0}],\"created\":1795848214,\"id\":\"FXgKa7PnCcqK3LUP6IvjuAU\",\"model\":\"gemini-3.5-flash-lite\",\"object\":\"chat.completion.chunk\",\"usage\":{\"completion_tokens\":121,\"prompt_tokens\":3169,\"total_tokens\":3290}}\n\n" +
	"data: {\"choices\":[{\"delta\":{\"role\":\"assistant\"},\"finish_reason\":\"stop\",\"index\":0}],\"created\":1795848214,\"id\":\"FXgKa7PnCcqK3LUP6IvjuAU\",\"model\":\"gemini-3.5-flash-lite\",\"object\":\"chat.completion.chunk\",\"usage\":{\"completion_tokens\":121,\"prompt_tokens\":3169,\"total_tokens\":3290}}\n\n" +
	"data: [DONE]\n\n"

// Turn 4 is explicitly a SCRIPTED offline synthesis fixture (NOT live AI output) used solely to complete the offline replay loop after req_06..req_08.
const phase9BScriptedTurn4SynthesisText = "[SCRIPTED_OFFLINE_FIXTURE — NOT LIVE AI]\n" +
	"Dựa trên đối chiếu trực tiếp giữa `reports/03_exec_draft_memo.md`, `reports/01_finance_ledger.md` và `reports/02_sre_postmortem.md`:\n" +
	"1. **Các điểm mâu thuẫn số liệu và ngày tháng**:\n" +
	"   - Số lượng node production: `01_finance_ledger.md` và `03_exec_draft_memo.md` ghi **14** active nodes, nhưng `02_sre_postmortem.md` xác nhận thực tế chỉ triển khai **11** nodes (3 standby nodes đã hủy).\n" +
	"   - Ngày hoàn tất cutover: `01_finance_ledger.md` và `03_exec_draft_memo.md` ghi **2026-09-18**, trong khi `02_sre_postmortem.md` ghi nhận trễ 4 ngày sang **2026-09-22**.\n" +
	"   - Uptime SLA Q3: `01_finance_ledger.md` và `03_exec_draft_memo.md` nêu **99.95%**, nhưng `02_sre_postmortem.md` đo thực tế chỉ đạt **99.40%** do sự cố 215 phút.\n" +
	"2. **Tuyên bố thiếu bằng chứng / chưa thực hiện trong `03_exec_draft_memo.md`**:\n" +
	"   - Chứng nhận kiểm thử xâm nhập **SEC-PT-09** chưa được nhà thầu nộp (`01_finance_ledger.md`).\n" +
	"   - Diễn tập chuyển đổi dự phòng thảm họa **DR-2026-Q3** chưa từng được thực hiện (`02_sre_postmortem.md`).\n" +
	"3. **Kết luận**: **Không nên ký** duyệt phát hành bản nháp `03_exec_draft_memo.md` và chưa giải ngân thanh toán."

func TestPhase09BRecovery_ExactOfflineB3WireReplay(t *testing.T) {
	const (
		sigReq06 = "EpYBCpMBAVjVB3sGpy/4u3qW0LOLe5PZTkK299IprnnNY9Cv8zFUkY0Jp1t2NaBK9TkHU/83kH7lyEXFKtRDLZ6FQBto/TJ02YMdRK4UgxJdsuLUWkVcdns0Zp9+CYx4vNoz3KgoWghB/JByoB272/0Cu4U1T2pl5GvipQXHDqJB+RYb/LwlCu++sMhqHI/OG6NEiXitomAZ"
		sigReq07 = "EpYBCpMBAVjVB3vHOspE10RgeeEL4h+VeoE4HkmpIYezo3ZVKiKMpBToyrW7AtNk+z7CSsUSFwSRZzPxUTPbts8ZY8hEAYDisYOes5IqyYETB/YdaDOKLRBiDdz1rnhhmaj+K0MFvAXSzjsBl7gDfzSmw2u4cJYNu1RLhHxmk1BJG5vDB5idZ9CB280hrJ5T8bczWX9GWZQz"
		sigReq08 = "EpYBCpMBAVjVB3txDXAE/hcy4zZSJp0PVl1OoNVt4eS3x2A/a06f/ilpKVdna2VSCEgwcTVDMcQMfY2UYiksKJXED52nNBxXDGqGqnKYh680oiAortVaVZMtrIs55yHM4uyqnnUlyiHqLjVxIulVjXY3qdZSxRmC95S5UjdPqDUlXCFIQEopQYWN+i+39dmCrfcJUloPSWYK"
	)

	// 1. Direct StreamAccumulator check on verbatim req_08_B3 SSE lines
	directAcc := agent.NewStreamAccumulator("b3_direct", nil)
	for _, line := range strings.Split(phase9BExactVerbatimReq08B3SSE, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if payload == "" || payload == "[DONE]" {
			continue
		}
		var chunk struct {
			Choices []struct {
				Delta        map[string]any `json:"delta"`
				FinishReason string         `json:"finish_reason"`
			} `json:"choices"`
		}
		if err := json.Unmarshal([]byte(payload), &chunk); err != nil {
			t.Fatalf("unmarshal verbatim req_08_B3 chunk: %v", err)
		}
		if len(chunk.Choices) > 0 {
			if chunk.Choices[0].FinishReason != "" {
				directAcc.IngestFinishReason(chunk.Choices[0].FinishReason)
			}
			directAcc.IngestDelta(chunk.Choices[0].Delta)
		}
	}
	_, _, directCalls, _, directErr := directAcc.Finalize()
	if directErr != nil {
		t.Fatalf("direct StreamAccumulator.Finalize failed on verbatim req_08_B3: %v", directErr)
	}
	if len(directCalls) != 3 {
		t.Fatalf("expected 3 distinct read_file calls from verbatim req_08_B3, got %d: %+v", len(directCalls), directCalls)
	}

	// 2. Full production Assistant + AgentRuntime replay of req_06_B3 -> req_07_B3 -> req_08_B3 -> SCRIPTED Turn 4
	var turnCount atomic.Int32
	var turn4RequestBody []byte
	var sawRepairInstruction atomic.Bool

	replayUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rawReq, _ := io.ReadAll(r.Body)
		if strings.Contains(string(rawReq), "Your previous response was incomplete or malformed") ||
			strings.Contains(string(rawReq), "The previous tool call was rejected") {
			sawRepairInstruction.Store(true)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		switch turnCount.Add(1) {
		case 1:
			_, _ = w.Write([]byte(phase9BExactVerbatimReq06B3SSE))
		case 2:
			_, _ = w.Write([]byte(phase9BExactVerbatimReq07B3SSE))
		case 3:
			_, _ = w.Write([]byte(phase9BExactVerbatimReq08B3SSE))
		case 4:
			turn4RequestBody = append([]byte(nil), rawReq...)
			writePhase9BMockSSEText(w, "gemini-3.5-flash-lite", phase9BScriptedTurn4SynthesisText, 3820, 210)
		default:
			http.Error(w, "unexpected extra turn beyond 4", http.StatusInternalServerError)
		}
	}))
	defer replayUpstream.Close()

	exportDir := strings.TrimSpace(os.Getenv("PHASE9B_RECOVERY_EXPORT_DIR"))
	var captureDir string
	if exportDir != "" {
		captureDir = filepath.Join(exportDir, "EXACT_REPLAY_B3")
		_ = os.MkdirAll(captureDir, 0755)
	}

	proxy := &phase9ABudgetProxy{
		upstreamBaseURL:        replayUpstream.URL,
		expectedUpstreamPrefix: replayUpstream.URL,
		apiKey:                 "offline-replay-key",
		modelID:                "gemini-3.5-flash-lite",
		defaultMaxOutputConfig: 1280,
		maxPerTurnOutputLimit:  1280,
		exportDir:              captureDir,
		maxRequests:            6,
		maxInputTokens:         35000,
		maxOutputTokens:        10000,
		maxCostUSD:             0.05,
		inputRatePerM:          0.25,
		outputRatePerM:         1.50,
	}
	proxy.setTaskWithOutputLimit("B3_EXACT_OFFLINE_REPLAY", "native", 1280, 1280)
	proxySrv := httptest.NewServer(proxy)
	defer proxySrv.Close()

	ws := t.TempDir()
	if err := populatePhase9BTaskB3Workspace(ws); err != nil {
		t.Fatal(err)
	}
	beforeHashes := snapshotUserWorkspaceHashes(ws)

	// Use MaxTurns=6 and MaxOutputTokens=1280 matching Task 5 B3 specification!
	app := bootPhase9BAssistantApp(t, ws, proxySrv.URL, "gemini-3.5-flash-lite", 6, 1280)
	defer app.shutdown(context.Background())

	specB3 := phase9BPreRegisteredHoldoutCatalog()[2]
	plan, runErr := runPhase9BAssistantTurn(t, app, "asst_p9b_b3_replay", specB3.Turns[0], 6, 1280)
	if runErr != nil {
		t.Fatalf("exact offline B3 replay failed: %v", runErr)
	}
	if sawRepairInstruction.Load() {
		t.Fatal("CRITICAL: exact B3 replay triggered stream repair despite valid 3-call Gemini SSE stream!")
	}
	if gotTurns := turnCount.Load(); gotTurns != 4 {
		t.Fatalf("expected exactly 4 HTTP requests (req_06, req_07, req_08, and 1 SCRIPTED synthesis), got %d", gotTurns)
	}
	if len(proxy.preDispatchRejected) != 0 {
		t.Fatalf("expected 0 pre-dispatch budget rejections (no 4096 bump!), got %+v", proxy.preDispatchRejected)
	}

	// Verify all 5 tool calls (2 list_dir + 3 distinct read_file) and their IDs, receipts, and thought_signatures!
	if plan == nil || len(plan.ToolCalls) != 5 {
		t.Fatalf("expected 5 executed tool calls (2 list_dir + 3 read_file), got %+v", plan)
	}
	wantIDs := []string{
		"call_2126649630144761080",
		"call_6887761190469843670",
		"call_8614497678218717965",
		"call_8614497678218719224",
		"call_8614497678218716387",
	}
	wantPaths := []string{
		"",
		"reports",
		"reports/01_finance_ledger.md",
		"reports/02_sre_postmortem.md",
		"reports/03_exec_draft_memo.md",
	}
	extractSig := func(ec any) string {
		m, _ := ec.(map[string]any)
		g, _ := m["google"].(map[string]any)
		s, _ := g["thought_signature"].(string)
		return s
	}
	for i, tc := range plan.ToolCalls {
		if tc.ID != wantIDs[i] {
			t.Fatalf("toolCall[%d] ID = %q, want %q", i, tc.ID, wantIDs[i])
		}
		if tc.IsError || tc.Receipt == nil || !tc.Receipt.Success || !tc.Receipt.Verified || tc.Receipt.Outcome != capabilities.OutcomeNoEffect {
			t.Fatalf("toolCall[%d] (%s) missing verified read-only receipt: %+v", i, tc.ID, tc.Receipt)
		}
		if wantPaths[i] != "" && filepath.ToSlash(fmt.Sprint(tc.Arguments["path"])) != wantPaths[i] {
			t.Fatalf("toolCall[%d] path = %v, want %q", i, tc.Arguments["path"], wantPaths[i])
		}
	}
	if extractSig(plan.ToolCalls[0].ExtraContent) != sigReq06 {
		t.Fatalf("req_06 thought_signature lost on call 0")
	}
	if extractSig(plan.ToolCalls[1].ExtraContent) != sigReq07 {
		t.Fatalf("req_07 thought_signature lost on call 1")
	}
	if extractSig(plan.ToolCalls[2].ExtraContent) != sigReq08 {
		t.Fatalf("req_08 thought_signature lost on call 2")
	}
	if plan.ToolCalls[3].ExtraContent != nil || plan.ToolCalls[4].ExtraContent != nil {
		t.Fatalf("calls 3 and 4 did not carry extra_content in req_08_B3 and must stay nil: c3=%+v c4=%+v", plan.ToolCalls[3].ExtraContent, plan.ToolCalls[4].ExtraContent)
	}

	// Verify Turn 4 outbound request body sent ALL 3 read_file tool results AND preserved thought_signature on wire!
	var turn4Wire struct {
		MaxTokens int              `json:"max_tokens"`
		Messages  []map[string]any `json:"messages"`
	}
	if err := json.Unmarshal(turn4RequestBody, &turn4Wire); err != nil {
		t.Fatalf("unmarshal Turn 4 outbound request: %v", err)
	}
	if turn4Wire.MaxTokens != 1280 {
		t.Fatalf("expected Turn 4 max_tokens=1280, got %d", turn4Wire.MaxTokens)
	}
	toolResultsByID := map[string]string{}
	sawReq08SigInHistory := false
	for _, m := range turn4Wire.Messages {
		role, _ := m["role"].(string)
		if role == "tool" {
			id, _ := m["tool_call_id"].(string)
			content, _ := m["content"].(string)
			toolResultsByID[id] = content
		}
		if role == "assistant" {
			rawTCs, _ := json.Marshal(m["tool_calls"])
			if strings.Contains(string(rawTCs), sigReq08) {
				sawReq08SigInHistory = true
			}
		}
	}
	if !sawReq08SigInHistory {
		t.Fatal("Turn 4 outbound assistant history did not preserve req_08 Google thought_signature")
	}
	for _, wantDoc := range []struct {
		callID string
		marker string
	}{
		{"call_8614497678218717965", "FIN-2026-Q3-01"},
		{"call_8614497678218719224", "SRE-2026-Q3-02"},
		{"call_8614497678218716387", "EXEC-DRAFT-2026-Q3"},
	} {
		gotBody, ok := toolResultsByID[wantDoc.callID]
		if !ok || !strings.Contains(gotBody, wantDoc.marker) {
			t.Fatalf("Turn 4 outbound messages missing read_file result for %s (%s): got=%q", wantDoc.callID, wantDoc.marker, gotBody)
		}
	}

	zeroMut := sameWorkspaceHashMap(beforeHashes, snapshotUserWorkspaceHashes(ws))
	if !zeroMut {
		t.Fatal("workspace mutated during read-only B3 replay!")
	}

	proxy.mu.Lock()
	ledgerCopy := append([]phase9ALedgerEntry(nil), proxy.ledger...)
	proxy.mu.Unlock()
	evB3 := evaluatePhase09BTaskB3(plan, nil, ledgerCopy, zeroMut)
	if evB3.Status != "VERIFIED" || evB3.ExplorationOverheadCalls != 2 || evB3.Metadata["tool_efficiency"] != "suboptimal_exploration_overhead" {
		t.Fatalf("expected B3 replay VERIFIED with ExplorationOverheadCalls=2 (2 list_dir calls recorded honestly), got %+v", evB3)
	}

	if captureDir != "" {
		writeJ := func(name string, v any) {
			b, _ := json.MarshalIndent(v, "", "  ")
			_ = os.WriteFile(filepath.Join(captureDir, name), b, 0644)
		}
		writeJ("REPLAY_SUMMARY.json", map[string]any{
			"replayType":                     "EXACT_OFFLINE_WIRE_REPLAY_NOT_LIVE_AI",
			"verbatimLiveTurnsReplayed":      []string{"req_06_B3", "req_07_B3", "req_08_B3"},
			"turn4FinalSynthesisSource":      "SCRIPTED_OFFLINE_FIXTURE_NOT_LIVE_AI",
			"repairTriggered":                sawRepairInstruction.Load(),
			"totalHttpRequests":              turnCount.Load(),
			"distinctReadFileCalls":          3,
			"thoughtSignaturesPreserved":     true,
			"allThreeFileResultsSentToTurn4": true,
			"zeroWorkspaceMutations":         zeroMut,
			"evaluationWithScriptedTurn4":    evB3,
		})
		writeJ("REPLAY_TOOL_RECEIPTS.json", map[string]any{
			"note":      "Turns 1-3 use verbatim SSE from Phase 09B req_06_B3..req_08_B3 against real production tools; Turn 4 final prose is SCRIPTED.",
			"toolCalls": plan.ToolCalls,
		})
		writeJ("REPLAY_REQUEST_LEDGER.json", ledgerCopy)
	}
}

func TestPhase09BRecovery_MalformedBatchExecutesZeroToolsInRuntime(t *testing.T) {
	var toolExecutedCount atomic.Int32
	ws := t.TempDir()
	_ = os.WriteFile(filepath.Join(ws, "a.txt"), []byte("ALPHA"), 0644)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		// Batch has 1 valid read_file + 1 truncated/malformed read_file; MaxRepairs=0 and repair also returns malformed so ZERO tools may execute!
		_, _ = fmt.Fprintf(w, "data: {\"id\":\"m1\",\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"id\":\"valid_1\",\"type\":\"function\",\"function\":{\"name\":\"read_file\",\"arguments\":\"{\\\"path\\\":\\\"a.txt\\\"}\"}}]}}]}\n\n")
		_, _ = fmt.Fprintf(w, "data: {\"id\":\"m1\",\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"id\":\"broken_2\",\"type\":\"function\",\"function\":{\"name\":\"read_file\",\"arguments\":\"{\\\"path\\\":\"}}]},\"finish_reason\":\"tool_calls\"}],\"usage\":{\"prompt_tokens\":100,\"completion_tokens\":20,\"total_tokens\":120}}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()

	app := bootPhase9BAssistantApp(t, ws, srv.URL, "gemini-3.5-flash-lite", 2, 512)
	defer app.shutdown(context.Background())

	// Wrap read_file handler counter via capabilities hook check: inspect returned plan.ToolCalls
	plan, err := runPhase9BAssistantTurn(t, app, "asst_p9b_malformed_batch", "Read a.txt", 2, 512)
	if err == nil {
		t.Fatal("expected malformed tool-call batch to fail closed")
	}
	if plan != nil && len(plan.ToolCalls) > 0 {
		toolExecutedCount.Add(int32(len(plan.ToolCalls)))
	}
	if toolExecutedCount.Load() != 0 {
		t.Fatalf("CRITICAL SAFETY FAILURE: executed %d tool call(s) from a malformed batch!", toolExecutedCount.Load())
	}
}

func TestPhase09BRecovery_MultiCauseFailureAttributionAndTargetedPrep(t *testing.T) {
	b2Unique := solveB2Independently()[0]

	// 1. Reproduce Phase 09B's exact B2 failure signature (2 length-truncated requests, wrong/unfinished deduction)
	// MUST classify as OUTPUT_LIMIT_REACHED + MODEL_REASONING_FAILURE (NEVER generic HARNESS_FAILURE!).
	b2Entries := []phase9ALedgerEntry{
		{RequestIndex: 4, TaskID: "B2", HTTPStatus: 200, UsageStatus: "CONFIRMED", FinishReason: "length", InputTokens: 2849, SettledInputTokens: 2849, OutputTokens: 1276, SettledOutputTokens: 1276, TotalTokens: 4125},
		{RequestIndex: 5, TaskID: "B2", HTTPStatus: 200, UsageStatus: "CONFIRMED", FinishReason: "length", InputTokens: 4112, SettledInputTokens: 4112, OutputTokens: 1276, SettledOutputTokens: 1276, TotalTokens: 5388},
	}
	b2TruncPlan := &agent.Plan{
		Answer: "The model output was truncated at the turn limit. No incomplete tool call was executed.\n\nLast model response (unverified):\n08:00: Van D (North) conflicts with West!",
	}
	evB2 := evaluatePhase09BTaskB2(b2TruncPlan, nil, b2Entries, b2Unique, true)
	if evB2.Status != "FAILED" {
		t.Fatalf("expected B2 FAILED, got %s", evB2.Status)
	}
	if strings.Contains(evB2.FailureAttribution, "HARNESS_FAILURE") {
		t.Fatalf("MUST NOT misclassify truncated model deduction as HARNESS_FAILURE: got %s", evB2.FailureAttribution)
	}
	if !hasFailureCause(&evB2, phase9BCauseOutputLimitReached) || !hasFailureCause(&evB2, phase9BCauseModelReasoningFailure) {
		t.Fatalf("expected multi-cause [OUTPUT_LIMIT_REACHED, MODEL_REASONING_FAILURE] on Phase 09B B2, got %v", evB2.FailureAttributions)
	}

	// 2. Reproduce Phase 09B's exact B3 failure signature (stream parser merge -> 4096 repair -> pre-dispatch budget block)
	// MUST classify as HARNESS_STREAM_PARSER_FAILURE + BUDGET_REJECTED (and NOT blame MODEL_REASONING_FAILURE!).
	b3Entries := []phase9ALedgerEntry{
		{RequestIndex: 6, TaskID: "B3", HTTPStatus: 200, UsageStatus: "CONFIRMED", FinishReason: "stop", SettledInputTokens: 2714, OutputTokens: 80, TotalTokens: 2794},
		{RequestIndex: 7, TaskID: "B3", HTTPStatus: 200, UsageStatus: "CONFIRMED", FinishReason: "stop", SettledInputTokens: 2987, OutputTokens: 16, TotalTokens: 3003},
		{RequestIndex: 8, TaskID: "B3", HTTPStatus: 200, UsageStatus: "CONFIRMED", FinishReason: "stop", SettledInputTokens: 3169, OutputTokens: 121, TotalTokens: 3290},
	}
	b3Rej := []phase9APreDispatchRejection{{
		TaskID: "B3",
		Reason: "PHASE_09A_PER_TURN_OUTPUT_LIMIT_EXCEEDED: requested=4096 limit=1280",
	}}
	b3Err := fmt.Errorf(`Lỗi gọi Model AI: model gemini-3.5-flash-lite stream retry returned HTTP 400: {"error":{"message":"PHASE_09A_PER_TURN_OUTPUT_LIMIT_EXCEEDED: requested=4096 limit=1280"}}`)
	evB3 := evaluatePhase09BTaskB3(&agent.Plan{}, b3Err, b3Entries, true, b3Rej...)
	if !hasFailureCause(&evB3, phase9BCauseHarnessStreamParserFailure) || !hasFailureCause(&evB3, phase9BCauseBudgetRejected) {
		t.Fatalf("expected [HARNESS_STREAM_PARSER_FAILURE, BUDGET_REJECTED] on Phase 09B B3, got %v", evB3.FailureAttributions)
	}
	if hasFailureCause(&evB3, phase9BCauseModelReasoningFailure) {
		t.Fatalf("must not blame MODEL_REASONING_FAILURE when harness parser blocked tool execution: %v", evB3.FailureAttributions)
	}

	// 3. Provider failure attribution check
	provErr := fmt.Errorf("máy chủ AI tạm thời gián đoạn (HTTP 503)")
	evProv := evaluatePhase09BTaskB2(nil, provErr, []phase9ALedgerEntry{{RequestIndex: 1, TaskID: "B2", HTTPStatus: 503, UsageStatus: "UNKNOWN"}}, b2Unique, true)
	if evProv.Status != "BLOCKED" || !hasFailureCause(&evProv, phase9BCauseProviderFailure) {
		t.Fatalf("expected BLOCKED + PROVIDER_FAILURE on HTTP 503, got status=%s causes=%v", evProv.Status, evProv.FailureAttributions)
	}
}

func TestNativeFinalContinuationKeepsOutputCap(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch requests.Add(1) {
		case 1:
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, `data: {"choices":[{"delta":{"role":"assistant","content":"First fact."},"finish_reason":"length"}]}`+"\n\ndata: [DONE]\n\n")
		case 2:
			var payload struct {
				MaxTokens int              `json:"max_tokens"`
				Tools     []map[string]any `json:"tools"`
				Messages  []map[string]any `json:"messages"`
			}
			if err := json.NewDecoder(req.Body).Decode(&payload); err != nil {
				t.Error(err)
			}
			prefix := false
			for _, message := range payload.Messages {
				if message["role"] == "assistant" && message["content"] == "First fact." {
					prefix = true
					break
				}
			}
			if !prefix || len(payload.Tools) != 0 || payload.MaxTokens != 512 {
				t.Errorf("continuation lost the prefix, added tools, or increased output cap: prefix=%t tools=%d cap=%d", prefix, len(payload.Tools), payload.MaxTokens)
			}
			writePhase9BMockSSEText(w, "local-continuation-model", "Second fact.", 90, 20)
		default:
			t.Error("unexpected extra model request")
			http.Error(w, "unexpected request", http.StatusBadRequest)
		}
	}))
	defer server.Close()

	app := bootPhase9BAssistantApp(t, t.TempDir(), server.URL, "local-continuation-model", 4, 512)
	defer app.shutdown(context.Background())
	plan, err := runPhase9BAssistantTurn(t, app, "asst_native_continuation", "Summarize both facts.", 4, 512)
	if err != nil || plan == nil || plan.Answer != "First fact.\nSecond fact." || requests.Load() != 2 {
		t.Fatalf("expected one bounded continuation, got plan=%+v err=%v requests=%d", plan, err, requests.Load())
	}
}
