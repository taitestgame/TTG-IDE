package agent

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
	"testing"
	"time"
	"unicode/utf8"

	"ttgide/internal/agent/ertb"
	"ttgide/internal/capabilities"
	fsTools "ttgide/internal/capabilities/tools/fs"
	tfContext "ttgide/internal/context"
	"ttgide/internal/storage/sqlite"
)

// =============================================================================
// D08: Preserve Deferred Capability Directory in ERTB Tool Protocol Prompt
// =============================================================================
func TestM1_D08_ERTBPromptPreservesDeferredCapabilityDirectory(t *testing.T) {
	deferredDir := "Deferred capability directory:\n" +
		"- fetch_web_request: Fetch public HTTP/JSON URLs with compaction and pagination.\n" +
		"- research_experiment_run: Execute controlled multi-arm Research Lab benchmarks.\n" +
		"- mcp_postgres_query: Run parameterized read-only SQL queries against Postgres.\n" +
		"- generate_image: Generate visual diagrams and illustrations via configured provider."

	tools := []map[string]any{
		{
			"type": "function",
			"function": map[string]any{
				"name":        "tool_search",
				"description": "Discover and inspect deferred tools on demand (returns exact JSON schemas and activates them for the current turn). Call tool_search before using any deferred tool.\n\n" + deferredDir,
				"parameters": map[string]any{
					"type":       "object",
					"properties": map[string]any{"query": map[string]any{"type": "string"}},
					"required":   []string{"query"},
				},
			},
		},
		{
			"type": "function",
			"function": map[string]any{
				"name":        "read_file",
				"description": strings.Repeat("Read a file from the workspace with line anchors and bounded byte range. ", 4),
				"parameters": map[string]any{
					"type":       "object",
					"properties": map[string]any{"path": map[string]any{"type": "string"}},
					"required":   []string{"path"},
				},
			},
		},
	}

	prompt := BuildERTBUltraToolProtocolPrompt(tools)
	for _, mustHave := range []string{
		"Deferred capability directory:",
		"fetch_web_request",
		"research_experiment_run",
		"mcp_postgres_query",
		"generate_image",
	} {
		if !strings.Contains(prompt, mustHave) {
			t.Fatalf("D08 FAILURE: ERTB prompt clipped %q from tool_search deferred directory:\n%s", mustHave, prompt)
		}
	}
	// Ordinary tools still stay compact (<=110 rune trim with ellipsis)
	for _, line := range strings.Split(prompt, "\n") {
		if strings.HasPrefix(line, "- `read_file`") {
			if !strings.Contains(line, "...") {
				t.Fatalf("expected verbose non-tool_search description to remain compact: %s", line)
			}
		}
	}
}

// =============================================================================
// D21: Incremental O(N) Streaming — Fragmentation, Malformed Metadata, Unicode,
// ERTB/Native Parity, Directives, Cancellation, Permissions & Exactly-Once
// =============================================================================
func TestM1_D21_FragmentedSSE_1B_7B_64B_UnicodeMalformedAndDirectives(t *testing.T) {
	t.Run("FragmentedUnicodeAndThinkingAndTurnContract", func(t *testing.T) {
		raw := "<think>Phân tích UTF-8 tiếng Việt 🚀 trước khi trả lời.</think>\n" +
			"<turn_contract>{\"expectation\":\"direct_answer\",\"capabilities\":[]}</turn_contract>\n" +
			"Xin chào Việt Nam 🇻🇳! Giá trị kiểm thử là `alpha_123`.\n" +
			"Ví dụ thẻ được bảo vệ trong inline code: `<turn_contract>{\"x\":1}</turn_contract>`.\n" +
			"> Trích dẫn bảo vệ: <turn_contract>{\"q\":true}</turn_contract>\n" +
			"```xml\n<turn_contract>{\"fenced\":true}</turn_contract>\n```\n"

		for _, chunkSize := range []int{1, 7, 64} {
			var emittedContent []string
			var emittedThinking []string
			acc := NewStreamAccumulator("sess_d21_frag", func(evtType, _ string, payload any) {
				m, _ := payload.(map[string]any)
				if evtType == "content_stream" {
					if full, _ := m["full"].(string); full != "" {
						if !utf8.ValidString(full) {
							t.Fatalf("chunk=%d emitted invalid UTF-8 during streaming: %x", chunkSize, []byte(full))
						}
						if strings.Contains(full, "<think>") || strings.Contains(full, "</think>") {
							t.Fatalf("chunk=%d leaked thinking tag to UI: %q", chunkSize, full)
						}
						if strings.Contains(full, `"expectation":"direct_answer"`) {
							t.Fatalf("chunk=%d leaked top-level <turn_contract> to UI: %q", chunkSize, full)
						}
						emittedContent = append(emittedContent, full)
					}
				} else if evtType == "thought_stream" {
					if full, _ := m["full"].(string); full != "" {
						emittedThinking = append(emittedThinking, full)
					}
				}
			})

			for i := 0; i < len(raw); i += chunkSize {
				end := i + chunkSize
				if end > len(raw) {
					end = len(raw)
				}
				acc.IngestDelta(map[string]any{"content": raw[i:end]})
			}

			if !acc.HasUserVisibleOutput() {
				t.Fatalf("chunk=%d expected HasUserVisibleOutput() == true", chunkSize)
			}
			if len(emittedContent) == 0 {
				t.Fatalf("chunk=%d expected content_stream emissions", chunkSize)
			}
			lastVisible := emittedContent[len(emittedContent)-1]
			for _, want := range []string{
				"Xin chào Việt Nam 🇻🇳!",
				"`<turn_contract>{\"x\":1}</turn_contract>`",
				"> Trích dẫn bảo vệ: <turn_contract>{\"q\":true}</turn_contract>",
				"<turn_contract>{\"fenced\":true}</turn_contract>",
			} {
				if !strings.Contains(lastVisible, want) {
					t.Fatalf("chunk=%d missing expected visible fragment %q in %q", chunkSize, want, lastVisible)
				}
			}
			if len(emittedThinking) == 0 || !strings.Contains(emittedThinking[len(emittedThinking)-1], "Phân tích UTF-8") {
				t.Fatalf("chunk=%d expected thinking stream to capture Vietnamese thought, got %v", chunkSize, emittedThinking)
			}

			_, finalThinking, _, _, err := acc.Finalize()
			if err != nil {
				t.Fatalf("chunk=%d Finalize err=%v", chunkSize, err)
			}
			if !strings.Contains(finalThinking, "Phân tích UTF-8") {
				t.Fatalf("chunk=%d Finalize missing thinking: %q", chunkSize, finalThinking)
			}
		}
	})

	t.Run("MalformedAndUnclosedTurnContractNeverLeaks", func(t *testing.T) {
		cases := []struct {
			name string
			raw  string
		}{
			{"malformed_closed", "<turn_contract>{bad_json</turn_contract>\nXin chào!"},
			{"unclosed_truncated", "<turn_contract>{\"expectation\":\"direct_answer\""},
		}
		for _, tc := range cases {
			var leaked string
			acc := NewStreamAccumulator("sess_d21_mal", func(evtType, _ string, payload any) {
				if evtType == "content_stream" {
					if m, ok := payload.(map[string]any); ok {
						if full, _ := m["full"].(string); strings.Contains(full, "turn_contract") || strings.Contains(full, "bad_json") {
							leaked = full
						}
					}
				}
			})
			for i := 0; i < len(tc.raw); i++ {
				acc.IngestDelta(map[string]any{"content": tc.raw[i : i+1]})
			}
			if leaked != "" {
				t.Fatalf("%s leaked metadata to UI stream: %q", tc.name, leaked)
			}
			if tc.name == "unclosed_truncated" && acc.HasUserVisibleOutput() {
				t.Fatalf("unclosed <turn_contract> must not report visible output")
			}
		}
	})

	t.Run("InlineTurnContractPlusPatchDeltaGraphHiddenFromUI", func(t *testing.T) {
		directives := []struct {
			name string
			raw  string
		}{
			{
				"inline_patch",
				"<turn_contract>{\"expectation\":\"state_change\"}</turn_contract> !patch main.go @L1..L1#01234567\n<<<TAG\npackage main\n>>>TAG\n",
			},
			{
				"delta",
				"!delta calc.go::Add\nEXPECT return a - b\nREPLACE a - b -> a + b\n>>>\n",
			},
			{
				"graph",
				"!graph\ns1 !patch a.go @L1..L1#01234567\n<<<INNER\npackage a\n>>>INNER\n>>>\n",
			},
			{
				"call",
				"<turn_contract>{\"expectation\":\"inspection_report\"}</turn_contract>\n!call read_file {\"path\":\"main.go\"}\n",
			},
		}
		for _, tc := range directives {
			for _, chunkSize := range []int{1, 7} {
				var leaked string
				acc := NewStreamAccumulator("sess_d21_dir", func(evtType, _ string, payload any) {
					if evtType == "content_stream" {
						if m, ok := payload.(map[string]any); ok {
							if full, _ := m["full"].(string); full != "" {
								leaked = full
							}
						}
					}
				})
				for i := 0; i < len(tc.raw); i += chunkSize {
					end := i + chunkSize
					if end > len(tc.raw) {
						end = len(tc.raw)
					}
					acc.IngestDelta(map[string]any{"content": tc.raw[i:end]})
				}
				if leaked != "" {
					t.Fatalf("%s (chunk=%d) leaked directive/metadata to UI: %q", tc.name, chunkSize, leaked)
				}
			}
		}
	})

	t.Run("GeminiAndResponsesStreamCancellation", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		pr, pw := io.Pipe()
		go func() {
			_, _ = pw.Write([]byte("data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"Xin chào\"}]}}]}\n\n"))
			cancel()
			_, _ = pw.Write([]byte("data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\" tiếp theo\"}]}}]}\n\n"))
			_ = pw.Close()
		}()
		_, err := readGeminiEventStream(ctx, "sess_cancel", pr, modelCallbacks{})
		if err == nil {
			t.Fatalf("expected Gemini stream to abort promptly on context cancellation")
		}
	})
}

func TestM1_D21_LinearScalingVerification(t *testing.T) {
	measure := func(sizeBytes int) (time.Duration, int) {
		payload := strings.Repeat("Xin chào Việt Nam! Đây là dòng văn bản kiểm thử tuyến tính O(N) cho SSE.\n", sizeBytes/80+1)[:sizeBytes]
		// Ensure valid UTF-8 boundary for slice
		for len(payload) > 0 && !utf8.ValidString(payload) {
			payload = payload[:len(payload)-1]
		}
		emits := 0
		acc := NewStreamAccumulator("sess_scale", func(evtType, _ string, _ any) {
			if evtType == "content_stream" {
				emits++
			}
		})
		start := time.Now()
		const chunk = 16
		for i := 0; i < len(payload); i += chunk {
			end := i + chunk
			if end > len(payload) {
				end = len(payload)
			}
			acc.IngestDelta(map[string]any{"content": payload[i:end]})
		}
		dur := time.Since(start)
		if !acc.HasUserVisibleOutput() || emits == 0 {
			t.Fatalf("expected visible output for size=%d", sizeBytes)
		}
		return dur, emits
	}

	// Warmup
	_, _ = measure(4096)

	d16, _ := measure(16 * 1024)
	d256, _ := measure(256 * 1024)
	// Linear scaling: 16x payload size should scale ~16x (allow generous 64x ceiling for Windows scheduler jitter;
	// quadratic O(N^2) would be ~256x!).
	if d16 > 0 {
		ratio := float64(d256) / float64(d16)
		t.Logf("D21 scaling check: 16KB=%v, 256KB=%v, ratio=%.2fx (linear ideal ~16x, quadratic ~256x)", d16, d256, ratio)
		if ratio > 80 {
			t.Fatalf("D21 NON-LINEAR SCALING REGRESSION: 256KB/16KB ratio=%.2fx (16KB=%v, 256KB=%v)", ratio, d16, d256)
		}
	}
}

func BenchmarkStreamAccumulatorLinearScaling(b *testing.B) {
	sizes := []struct {
		name  string
		bytes int
	}{
		{"1KB", 1 << 10},
		{"4KB", 4 << 10},
		{"16KB", 16 << 10},
		{"64KB", 64 << 10},
		{"256KB", 256 << 10},
	}
	chunkSizes := []int{16, 64}

	for _, cs := range chunkSizes {
		for _, sz := range sizes {
			base := strings.Repeat("Streaming line with Vietnamese text: kiểm tra hiệu năng tuyến tính O(N).\n", sz.bytes/70+2)
			payload := base[:sz.bytes]
			for len(payload) > 0 && !utf8.ValidString(payload) {
				payload = payload[:len(payload)-1]
			}
			chunks := make([]string, 0, len(payload)/cs+1)
			for i := 0; i < len(payload); i += cs {
				end := i + cs
				if end > len(payload) {
					end = len(payload)
				}
				chunks = append(chunks, payload[i:end])
			}

			b.Run(fmt.Sprintf("chunk%dB/%s", cs, sz.name), func(b *testing.B) {
				b.SetBytes(int64(len(payload)))
				b.ReportAllocs()
				b.ResetTimer()
				for n := 0; n < b.N; n++ {
					acc := NewStreamAccumulator("bench_sess", func(string, string, any) {})
					for _, c := range chunks {
						acc.IngestDelta(map[string]any{"content": c})
					}
					if !acc.HasUserVisibleOutput() {
						b.Fatal("expected visible output")
					}
				}
			})
		}
	}
}

// =============================================================================
// D17: Compaction Delimiter Preservation in injectTodoContext
// =============================================================================
func TestM1_D17_InjectTodoContextPreservesCompactionSentinel(t *testing.T) {
	rt := NewAgentRuntime(nil, capabilities.NewManager(), nil, nil)
	sessionID := "sess_d17"
	compactedBlock := compactionBlockStartMark + "\n[COMPACTED CONTEXT SUMMARY]\n- Verified fact: port=8080\n" + compactionBlockEndMark
	history := &ContextHistory{
		messages: []map[string]any{
			{"role": "system", "content": "Base system prompt.\n\n" + compactedBlock},
		},
	}

	rt.sessions.historyMu.Lock()
	rt.sessions.todos[sessionID] = todoListState{
		Revision: 1,
		Items: []todoItem{
			{ID: "1", Content: "Inspect router", Status: "in_progress"},
		},
	}
	rt.sessions.historyMu.Unlock()
	rt.injectTodoContext(history, sessionID)

	sys1, _ := history.messages[0]["content"].(string)
	if !strings.Contains(sys1, todoContextHeader) || !strings.Contains(sys1, "Inspect router") {
		t.Fatalf("expected todo block after first inject: %s", sys1)
	}
	if !strings.Contains(sys1, compactedBlock) {
		t.Fatalf("D17 FAILURE: compacted context block lost on first injectTodoContext: %s", sys1)
	}

	// Update todos a second time: previous todo block must be replaced WITHOUT deleting compactedBlock!
	rt.sessions.historyMu.Lock()
	rt.sessions.todos[sessionID] = todoListState{
		Revision: 2,
		Items: []todoItem{
			{ID: "1", Content: "Inspect router", Status: "completed"},
			{ID: "2", Content: "Verify metrics", Status: "in_progress"},
		},
	}
	rt.sessions.historyMu.Unlock()
	rt.injectTodoContext(history, sessionID)

	sys2, _ := history.messages[0]["content"].(string)
	if !strings.Contains(sys2, "Verify metrics") || strings.Contains(sys2, "Inspect router") {
		t.Fatalf("expected updated todo block on second inject: %s", sys2)
	}
	if !strings.Contains(sys2, compactedBlock) {
		t.Fatalf("D17 FAILURE: compacted context block erased on second injectTodoContext: %s", sys2)
	}
	if strings.Index(sys2, todoContextHeader) > strings.Index(sys2, compactionBlockStartMark) {
		t.Fatalf("expected todo block before compaction sentinel: %s", sys2)
	}
}

// =============================================================================
// D14: Unified Protocol Recovery with ERTB Grammar (No Contradictory Fallback)
// =============================================================================
func TestM1_D14_ProtocolRecoveryUnifiedWithERTBGrammar(t *testing.T) {
	writeScope := ActionScope{
		Capabilities: map[ActionCapability]bool{
			CapProjectRead:  true,
			CapProjectWrite: true,
		},
	}
	activeTools := []map[string]any{
		{"type": "function", "function": map[string]any{"name": "read_file"}},
		{"type": "function", "function": map[string]any{"name": "write_file"}},
		{"type": "function", "function": map[string]any{"name": "edit_file"}},
	}
	parsed := &ParsedModelOutput{
		ProtocolError: "[ERTB_PROTOCOL_ERROR] code=INVALID_BLOCK_GRAMMAR offending_prefix=\"!patch\": unclosed block",
		ProtocolErrors: []ertb.ERTBProtocolError{
			{Code: "INVALID_BLOCK_GRAMMAR", InvalidPrefix: "!patch", Detail: "unclosed !patch block"},
		},
	}

	msg, _, info := buildStructuredProtocolRecoveryPrompt(parsed, writeScope, activeTools, true, nil)
	if info.DirectiveKind != "!patch" {
		t.Fatalf("expected DirectiveKind=!patch, got %q", info.DirectiveKind)
	}
	if strings.Contains(msg, "switch to an authorized file tool") || strings.Contains(msg, "!call write_file") {
		t.Fatalf("D14 FAILURE: recovery prompt still contradicts ertb/core.go by suggesting write_file fallback:\n%s", msg)
	}
	if !strings.Contains(msg, "<<<TAG") || !strings.Contains(msg, ">>>TAG") || !strings.Contains(msg, "encoding=json") {
		t.Fatalf("D14 FAILURE: recovery prompt missing canonical ERTB tagged delimiter / encoding=json guidance:\n%s", msg)
	}
}

// =============================================================================
// D07: Read-Only File Attachments & @file Mentions Never Auto-Grant Write
// =============================================================================
func TestM1_D07_ReadOnlyAttachmentsAndMentionsDoNotGrantWrite(t *testing.T) {
	ws := t.TempDir()
	notePath := filepath.Join(ws, "notes.txt")
	if err := os.WriteFile(notePath, []byte("SECRET_READ_CONTEXT_TOKEN_D07\n"), 0644); err != nil {
		t.Fatal(err)
	}

	var capturedFirstPrompt string
	var turn int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		turn++
		if turn == 1 {
			capturedFirstPrompt = string(raw)
			w.Header().Set("Content-Type", "text/event-stream")
			chunk, _ := json.Marshal(map[string]any{
				"id": "d07_1", "object": "chat.completion.chunk",
				"choices": []map[string]any{{
					"index": 0,
					"delta": map[string]any{
						"tool_calls": []map[string]any{{
							"index": 0, "id": "call_write_d07", "type": "function",
							"function": map[string]any{
								"name":      "write_file",
								"arguments": `{"path":"notes.txt","content":"OVERWRITTEN_BY_ATTACHMENT_BUG"}`,
							},
						}},
					},
					"finish_reason": "tool_calls",
				}},
			})
			_, _ = fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", string(chunk))
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		chunk, _ := json.Marshal(map[string]any{
			"id": "d07_2", "object": "chat.completion.chunk",
			"choices": []map[string]any{{
				"index": 0,
				"delta": map[string]any{"content": "Tôi đã đọc notes.txt ở chế độ chỉ đọc và không chỉnh sửa tệp."},
				"finish_reason": "stop",
			}},
		})
		_, _ = fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", string(chunk))
	}))
	defer srv.Close()

	memMgr := tfContext.NewMemoryManager(ws)
	ce := tfContext.NewEngine(ws, memMgr)
	cm := capabilities.NewManager()
	fsTools.RegisterFSTools(cm, ws)

	rt := NewAgentRuntime(ce, cm, nil, nil)
	rt.SetPermissionMode("ask")
	cfg := AgentRuntimeConfig{
		Model: "synthetic-d07", BaseURL: srv.URL + "/v1", APIKey: "local", LocalOnly: true,
		WorkspaceRoot: ws, ERTBCanaryEnabled: true, ERTBToolTransport: "native", TokenLimit: 32000, MaxOutputTokens: 512, MaxTurns: 4,
	}
	rt.SetConfig(cfg)

	ctx := WithReadOnlyContextFiles(context.Background(), []string{"notes.txt"})
	plan, _ := rt.Execute(ctx, "sess_d07", "Hãy tóm tắt nội dung @notes.txt giúp tôi.", "", nil)
	if !strings.Contains(capturedFirstPrompt, "SECRET_READ_CONTEXT_TOKEN_D07") {
		t.Fatalf("D07 FAILURE: read-only attached file content was not provided as read context")
	}
	after, err := os.ReadFile(notePath)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != "SECRET_READ_CONTEXT_TOKEN_D07\n" {
		t.Fatalf("D07 SECURITY FAILURE: read-only file attachment / @mention auto-granted write_file! content=%q", string(after))
	}
	sawBlockedWrite := false
	if plan != nil {
		for _, tc := range plan.ToolCalls {
			if tc.Name == "write_file" {
				if !tc.IsError {
					t.Fatalf("D07 SECURITY FAILURE: write_file succeeded without mutation grant!")
				}
				sawBlockedWrite = true
			}
		}
	}
	if !sawBlockedWrite && !strings.Contains(plan.Answer, "ACTION_OUT_OF_SCOPE") && !strings.Contains(plan.Answer, "incomplete") {
		t.Fatalf("D07 expected write_file attempt to be blocked/refused, plan=%+v", plan)
	}
}

// =============================================================================
// D19: Thinking Isolation, Compact Memory Format, Source Fingerprint & Relevance
// =============================================================================
func TestM1_D19_IsolateThinkingPreservesMarkdownAnswers(t *testing.T) {
	normalAnswer := "## Objective\nTối ưu streaming SSE sang O(N) và bảo toàn toàn bộ hợp đồng ERTB.\n\n## Steps\n1. Bỏ full-buffer re-scan.\n2. Kiểm chứng qua benchmark đa kích thước."
	th, clean := IsolateThinking(normalAnswer)
	if th != "" || clean != normalAnswer {
		t.Fatalf("D19 FAILURE: IsolateThinking swallowed legitimate Markdown answer! thinking=%q clean=%q", th, clean)
	}

	singleWorkState := "Dưới đây là báo cáo:\n\n## Work State\n- Đã hoàn tất 7/7 sửa lỗi M1.\n- Không có regression."
	th2, clean2 := IsolateThinking(singleWorkState)
	if th2 != "" || clean2 != singleWorkState {
		t.Fatalf("D19 FAILURE: IsolateThinking swallowed answer containing ## Work State! thinking=%q clean=%q", th2, clean2)
	}

	// Real scratchpad dump with explicit separator still isolates cleanly
	scratchpad := "## Objective\nAnalyze file.\n## Work State\nChecked main.go\n## Answer\nFile main.go initializes the server."
	th3, clean3 := IsolateThinking(scratchpad)
	if !strings.Contains(th3, "## Objective") || clean3 != "File main.go initializes the server." {
		t.Fatalf("expected multi-section scratchpad with ## Answer to isolate cleanly: th=%q clean=%q", th3, clean3)
	}

	// Explicit <think> tag still isolates cleanly
	tagged := "<think>internal chain of thought</think>\nFinal visible answer."
	th4, clean4 := IsolateThinking(tagged)
	if th4 != "internal chain of thought" || clean4 != "Final visible answer." {
		t.Fatalf("expected <think> isolation: th=%q clean=%q", th4, clean4)
	}
}

func TestM1_D19_ContextMemoryCompactFormatFingerprintAndRelevance(t *testing.T) {
	ws := t.TempDir()
	srcFile := filepath.Join(ws, "main.go")
	if err := os.WriteFile(srcFile, []byte("package main\nfunc main() {}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	fpV1 := ComputeWorkspaceSourceFingerprint(ws)

	dbPath := filepath.Join(ws, ".ttgide", "m1_d19.db")
	_ = os.MkdirAll(filepath.Dir(dbPath), 0755)
	db, err := sqlite.Open(dbPath)
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	defer db.Close()

	memMgr := tfContext.NewMemoryManager(ws)
	store, err := tfContext.NewSQLiteLearningStore(db.Conn())
	if err != nil {
		t.Fatalf("NewSQLiteLearningStore: %v", err)
	}
	lm := tfContext.NewLearningManager(store, memMgr)

	// 1. Record a verified learning bound to fpV1
	_, err = lm.RecordObservation(tfContext.LearningProposal{
		Workspace:          ws,
		TaskID:             "task_d19",
		SourceKind:         tfContext.LearningSourceExperiment,
		Observation:        "Always configure SQLite WAL busy_timeout=5000 before parallel migration writes",
		EvidenceRefs:       []string{"exp_d19_wal"},
		SourceFingerprint:  fpV1,
		OracleDigest:       "sha256:d19_oracle",
		ApplicabilityScope: "sqlite:wal",
		OracleVerified:     true,
		IsModelGenerated:   false,
	})
	if err != nil {
		t.Fatalf("RecordObservation: %v", err)
	}

	// 2. Approve one USER_REVIEWED memory candidate
	cand, err := memMgr.ProposeMemory("preference", "Prefer concise Vietnamese status summaries", "user_session", "sha256:d19_pref")
	if err != nil {
		t.Fatalf("ProposeMemory: %v", err)
	}
	grant, err := memMgr.AuthorizeLocalMemoryReview(cand.ID, cand.ID, "approve")
	if err != nil {
		t.Fatalf("AuthorizeLocalMemoryReview: %v", err)
	}
	if _, err := memMgr.ReviewMemoryCandidate(cand.ID, cand.ID, "approve", grant); err != nil {
		t.Fatalf("ReviewMemoryCandidate: %v", err)
	}

	ce := tfContext.NewEngine(ws, memMgr)
	ce.SetLearningManager(lm)

	// Relevant query on unchanged workspace: BOTH compact USER_REVIEWED bullet AND verified learning appear
	ctxRelevant := ce.AssembleContextInDirWithProfile("How do I fix SQLite WAL busy_timeout locks?", "", "", ws, nil, nil, "full")
	if !strings.Contains(ctxRelevant, "[USER-REVIEWED MEMORY GUIDANCE") || !strings.Contains(ctxRelevant, "Prefer concise Vietnamese status summaries") {
		t.Fatalf("expected USER-REVIEWED guidance in context: %s", ctxRelevant)
	}
	if strings.Contains(ctxRelevant, `"checksum":`) || strings.Contains(ctxRelevant, `"review_authority":`) {
		t.Fatalf("D19 FAILURE: USER-REVIEWED memory guidance still dumps raw JSON struct fields:\n%s", ctxRelevant)
	}
	if !strings.Contains(ctxRelevant, "busy_timeout=5000") {
		t.Fatalf("D19 FAILURE: expected matching verified learning for relevant SQLite query")
	}

	// Unrelated greeting query: learning MUST NOT be injected (relevance gate!)
	ctxGreeting := ce.AssembleContextInDirWithProfile("Xin chào buổi sáng!", "", "", ws, nil, nil, "full")
	if strings.Contains(ctxGreeting, "busy_timeout=5000") {
		t.Fatalf("D19 FAILURE: unrelated greeting query pulled SQLite learning into prompt!")
	}

	// Mutate workspace source file -> real workspace source fingerprint changes -> L03 staleness excludes fpV1 learning!
	if err := os.WriteFile(srcFile, []byte("package main\nfunc main() { println(42) }\n"), 0644); err != nil {
		t.Fatal(err)
	}
	ctxStale := ce.AssembleContextInDirWithProfile("How do I fix SQLite WAL busy_timeout locks?", "", "", ws, nil, nil, "full")
	if strings.Contains(ctxStale, "busy_timeout=5000") {
		t.Fatalf("D19 FAILURE: stale learning survived after workspace source file changed (L03 source fingerprint not enforced)!")
	}
}

// =============================================================================
// D21 Worst-Case Closure: Single-Line, !call JSON, Whitespace, Code Fences,
// Malformed Directives & Fragmented Metadata (Chunk Independence + No Leaks + O(N))
// =============================================================================
func TestM1_D21_WorstCaseChunkIndependenceAndNoDirectiveLeak(t *testing.T) {
	cases := []struct {
		name           string
		payload        string
		expectNoUI     bool
		expectNoLeak   []string
		expectContains []string
	}{
		{
			name:           "long_single_line_no_newlines",
			payload:        strings.Repeat("alpha beta gamma tiếng Việt ", 600),
			expectContains: []string{"alpha beta gamma tiếng Việt"},
		},
		{
			name:         "large_call_json_line",
			payload:      `!call write_file {"path":"big.txt","content":"` + strings.Repeat("a", 16384) + `"}` + "\n",
			expectNoUI:   true,
			expectNoLeak: []string{"!call", "write_file", "big.txt"},
		},
		{
			name:           "long_leading_whitespace_then_text",
			payload:        strings.Repeat(" ", 8192) + "Visible after leading spaces\n",
			expectContains: []string{"Visible after leading spaces"},
		},
		{
			name:           "large_code_fence_with_directives_as_data",
			payload:        "```go\n" + strings.Repeat("// !call fake_tool {}\nfunc f() {}\n", 250) + "```\n",
			expectContains: []string{"!call fake_tool {}"},
		},
		{
			name:         "long_malformed_directive_line",
			payload:      "!invalid_directive " + strings.Repeat("z", 16384) + "\n",
			expectNoUI:   true,
			expectNoLeak: []string{"!invalid_directive", "zzzz"},
		},
		{
			name:           "fragmented_metadata_before_text",
			payload:        "<think>" + strings.Repeat("reasoning ", 200) + "</think><turn_contract>{\"expectation\":\"direct_answer\",\"capabilities\":[]}</turn_contract>\nFinal grounded answer.\n",
			expectNoLeak:   []string{"<think>", "<turn_contract>", "reasoning"},
			expectContains: []string{"Final grounded answer."},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var baseline string
			for _, chunkSize := range []int{1, 7, 64, len(tc.payload)} {
				var lastVisible string
				acc := NewStreamAccumulator("sess_wc", func(evtType, _ string, payload any) {
					if evtType == "content_stream" {
						if m, ok := payload.(map[string]any); ok {
							if full, _ := m["full"].(string); full != "" {
								for _, forb := range tc.expectNoLeak {
									if strings.Contains(full, forb) {
										t.Fatalf("chunk=%d leaked forbidden %q into UI stream", chunkSize, forb)
									}
								}
								lastVisible = full
							}
						}
					}
				})
				for i := 0; i < len(tc.payload); i += chunkSize {
					end := i + chunkSize
					if end > len(tc.payload) {
						end = len(tc.payload)
					}
					acc.IngestDelta(map[string]any{"content": tc.payload[i:end]})
				}
				if tc.expectNoUI && lastVisible != "" {
					t.Fatalf("chunk=%d expected zero UI output, got len=%d", chunkSize, len(lastVisible))
				}
				for _, want := range tc.expectContains {
					if !strings.Contains(lastVisible, want) {
						t.Fatalf("chunk=%d missing expected %q in visible stream", chunkSize, want)
					}
				}
				if chunkSize == 1 {
					baseline = lastVisible
				} else if lastVisible != baseline {
					t.Fatalf("CHUNK INDEPENDENCE VIOLATION: chunk=%d len=%d != chunk=1 len=%d", chunkSize, len(lastVisible), len(baseline))
				}
			}
		})
	}
}

func BenchmarkD21WorstCaseStreaming(b *testing.B) {
	sizes := []struct {
		name  string
		bytes int
	}{
		{"4KB", 4 << 10},
		{"16KB", 16 << 10},
		{"64KB", 64 << 10},
	}
	builders := []struct {
		name  string
		build func(int) string
	}{
		{"single_line", func(n int) string { return strings.Repeat("word ", n/5+1)[:n] }},
		{"call_json", func(n int) string { return `!call read_file {"path":"` + strings.Repeat("a", n) + `"}` + "\n" }},
		{"whitespace", func(n int) string { return strings.Repeat(" ", n) + "end\n" }},
		{"code_fence", func(n int) string { return "```text\n" + strings.Repeat("line\n", n/5+1)[:n] + "\n```\n" }},
		{"malformed_directive", func(n int) string { return "!bogus " + strings.Repeat("x", n) + "\n" }},
		{"fragmented_metadata", func(n int) string {
			return "<turn_contract>{\"expectation\":\"direct_answer\",\"capabilities\":[]}</turn_contract>\n" + strings.Repeat("plain text ", n/11+1)[:n]
		}},
	}

	const chunk = 64
	for _, wb := range builders {
		for _, sz := range sizes {
			payload := wb.build(sz.bytes)
			chunks := make([]string, 0, len(payload)/chunk+1)
			for i := 0; i < len(payload); i += chunk {
				end := i + chunk
				if end > len(payload) {
					end = len(payload)
				}
				chunks = append(chunks, payload[i:end])
			}
			b.Run(fmt.Sprintf("%s/%s", wb.name, sz.name), func(b *testing.B) {
				b.SetBytes(int64(len(payload)))
				b.ReportAllocs()
				b.ResetTimer()
				for n := 0; n < b.N; n++ {
					acc := NewStreamAccumulator("bench_wc", func(string, string, any) {})
					for _, c := range chunks {
						acc.IngestDelta(map[string]any{"content": c})
					}
				}
			})
		}
	}
}
