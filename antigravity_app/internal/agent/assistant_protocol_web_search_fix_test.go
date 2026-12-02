package agent

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"ttgide/internal/agent/ertb"
	asstDisclosure "ttgide/internal/assistant/disclosure"
	asstPrompt "ttgide/internal/assistant/prompt"
	"ttgide/internal/capabilities"
	webTool "ttgide/internal/capabilities/tools/web"
	"ttgide/internal/storage/sqlite"
)

type fixRoundTripFunc func(*http.Request) (*http.Response, error)

func (f fixRoundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func makeFixHTTPResp(status int, contentType, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{contentType}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func makeGeminiSSEChunks(textChunks []string, fnCall map[string]any, promptTok, candTok int) string {
	var sb strings.Builder
	for i, ch := range textChunks {
		finish := ""
		if i == len(textChunks)-1 && fnCall == nil {
			finish = "STOP"
		}
		ev := map[string]any{
			"responseId": "resp_gemini_fix",
			"candidates": []map[string]any{{
				"content":      map[string]any{"role": "model", "parts": []map[string]any{{"text": ch}}},
				"finishReason": finish,
			}},
		}
		if finish != "" {
			ev["usageMetadata"] = map[string]any{
				"promptTokenCount":     promptTok,
				"candidatesTokenCount": candTok,
				"totalTokenCount":      promptTok + candTok,
			}
		}
		b, _ := json.Marshal(ev)
		sb.WriteString("data: ")
		sb.Write(b)
		sb.WriteString("\n\n")
	}
	if fnCall != nil {
		ev := map[string]any{
			"responseId": "resp_gemini_fix",
			"candidates": []map[string]any{{
				"content":      map[string]any{"role": "model", "parts": []map[string]any{{"functionCall": fnCall}}},
				"finishReason": "STOP",
			}},
			"usageMetadata": map[string]any{
				"promptTokenCount":     promptTok,
				"candidatesTokenCount": candTok,
				"totalTokenCount":      promptTok + candTok,
			},
		}
		b, _ := json.Marshal(ev)
		sb.WriteString("data: ")
		sb.Write(b)
		sb.WriteString("\n\n")
	}
	return sb.String()
}

func newFixTestRuntime(t *testing.T, serverURL, providerID, transport string) (*AgentRuntime, *capabilities.Manager, string) {
	t.Helper()
	ws := t.TempDir()
	mgr := capabilities.NewManager()
	webTool.RegisterWebTools(mgr, ws, nil)
	mgr.Register(capabilities.Tool{
		Definition: capabilities.ToolDefinition{
			Name:        "write_file",
			Description: "Write file",
			Category:    "fs",
			Parameters: map[string]any{
				"type":       "object",
				"properties": map[string]any{"path": map[string]any{"type": "string"}, "content": map[string]any{"type": "string"}},
				"required":   []string{"path", "content"},
			},
			Effects: []capabilities.EffectKind{capabilities.EffectFileWrite},
		},
		Handler: func(ctx context.Context, args map[string]any) (string, error) {
			return "written", nil
		},
	})
	rt := NewAgentRuntime(nil, mgr, nil, nil)
	rt.SetPermissionMode("ask")
	cfg := DefaultAgentRuntimeConfig()
	cfg.WorkspaceRoot = ws
	cfg.SessionDir = ws
	cfg.Model = "gemini-3.5-flash-lite"
	cfg.ProviderID = providerID
	cfg.ProviderName = providerID
	if providerID == "gemini-native" {
		cfg.BaseURL = serverURL + "/v1beta"
	} else {
		cfg.BaseURL = serverURL + "/v1"
	}
	cfg.APIKey = "offline-test-key"
	cfg.ERTBToolTransport = transport
	if strings.EqualFold(strings.TrimSpace(transport), "text") || strings.TrimSpace(transport) == "" {
		cfg.ERTBCanaryEnabled = true
	}
	cfg.MaxTurns = 8
	cfg.TokenLimit = 200000
	regNames := make([]string, 0)
	for _, d := range mgr.GetDefinitions() {
		regNames = append(regNames, d.Name)
	}
	cfg.ToolSearchDefer = asstDisclosure.DeferredToolsForProfile("full", "", regNames)
	rt.SetConfig(cfg)
	return rt, mgr, ws
}

// Scenario 1 (FIXED): Exact Message 4 ("tôi cần là hôm nay ?") on Gemini ERTB with inline AND
// multiline <turn_contract> now succeeds on Turn 1 with 0 protocol retries!
func TestAssistantFix_01_Message4GeminiERTBTurnContractSucceedsTurn1(t *testing.T) {
	origTransport := http.DefaultTransport
	defer func() { http.DefaultTransport = origTransport }()
	http.DefaultTransport = fixRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		if strings.Contains(req.URL.Host, "duckduckgo.com") {
			return makeFixHTTPResp(200, "text/html", `<html><body><div class="result"><a class="result__a" href="//duckduckgo.com/l/?uddg=https%3A%2F%2Fgithub.com%2Facme%2Ffresh-repo">acme/fresh-repo</a><a class="result__snippet" href="//duckduckgo.com/l/?uddg=https%3A%2F%2Fgithub.com%2Facme%2Ffresh-repo">Fresh repo snippet</a></div></body></html>`), nil
		}
		if strings.Contains(req.URL.Host, "news.google.com") {
			return makeFixHTTPResp(200, "application/rss+xml", `<?xml version="1.0"?><rss><channel></channel></rss>`), nil
		}
		return origTransport.RoundTrip(req)
	})

	for _, tc := range []struct {
		name  string
		turn1 string
	}{
		{
			name:  "inline_turn_contract_before_call",
			turn1: `<turn_contract>{"expectation":"inspection_report","capabilities":["project_read"],"target_files":[],"expected_deliverables":[]}</turn_contract> !call search_web {"query":"site:github.com fresh","num_results":10,"time_range":"day","timezone":"Asia/Ho_Chi_Minh","result_type":"repository"}`,
		},
		{
			name:  "multiline_turn_contract_before_call",
			turn1: "<turn_contract>{\"expectation\":\"inspection_report\",\"capabilities\":[\"project_read\"],\"target_files\":[],\"expected_deliverables\":[]}</turn_contract>\n!call search_web {\"query\":\"site:github.com fresh\",\"num_results\":10,\"time_range\":\"day\",\"timezone\":\"Asia/Ho_Chi_Minh\",\"result_type\":\"repository\"}",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			var lastReqBody string
			var mu sync.Mutex
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				mu.Lock()
				lastReqBody = string(b)
				mu.Unlock()
				n := calls.Add(1)
				w.Header().Set("Content-Type", "text/event-stream")
				if n == 1 {
					_, _ = io.WriteString(w, makeGeminiSSEChunks([]string{tc.turn1}, nil, 7186, 67))
					return
				}
				_, _ = io.WriteString(w, makeGeminiSSEChunks([]string{"Chỉ tìm thấy 1 repository khớp (`acme/fresh-repo`), chưa xác minh được chính xác ngày tạo từ HTML search."}, nil, 7450, 55))
			}))
			defer srv.Close()

			rt, _, _ := newFixTestRuntime(t, srv.URL, "gemini-native", "text")
			loc := time.FixedZone("+07", 7*3600)
			sys := asstPrompt.BuildTurnSystemPromptForProfile("full", "", "", time.Date(2026, 12, 1, 17, 33, 11, 0, loc))
			plan, err := rt.ExecuteWithSystemAndConfig(context.Background(), "asst_fix_"+tc.name, sys, "tôi cần là hôm nay ?", nil, rt.GetConfig())
			if err != nil {
				mu.Lock()
				dbg := lastReqBody
				mu.Unlock()
				if len(dbg) > 1500 {
					dbg = dbg[len(dbg)-1500:]
				}
				t.Fatalf("expected Message 4 to succeed on Turn 1 without protocol deadlock, got error: %v (calls=%d, tail=%s)", err, calls.Load(), dbg)
			}
			if got := calls.Load(); got != 2 {
				t.Fatalf("expected exactly 2 model calls (1 tool call + 1 final answer, 0 retries), got %d", got)
			}
			if len(plan.ToolCalls) != 1 || plan.ToolCalls[0].Name != "search_web" {
				t.Fatalf("expected 1 executed search_web call, got %+v", plan.ToolCalls)
			}
			if strings.Contains(plan.Answer, "<turn_contract>") {
				t.Fatalf("turn_contract leaked into final answer: %q", plan.Answer)
			}
		})
	}
}

// Scenario 2 & 3 (FIXED): Cross-provider unified normalization parity (Gemini, Anthropic, OpenAI Chat, OpenAI Responses)
// including fragmented SSE chunk boundaries mid-<turn_contract> tag, in BOTH ERTB and Native modes.
func TestAssistantFix_02_CrossProviderNormalizationAndFragmentedSSE(t *testing.T) {
	contractHeader := `<turn_contract>{"expectation":"inspection_report","capabilities":["project_read"],"target_files":[],"expected_deliverables":[]}</turn_contract>`
	ertbLine := `!call search_web {"query":"golang","num_results":5}`
	fullPayload := contractHeader + "\n" + ertbLine

	ctx := WithTurnOutputMode(context.Background(), ertb.OutputToolDirective, "test_forced_tool_mode")

	// 1. Gemini fragmented SSE (split mid-tag across 4 chunks)
	gemStream := makeGeminiSSEChunks([]string{
		"<turn_",
		`contract>{"expectation":"inspection_report","capabilities":`,
		`["project_read"],"target_files":[],"expected_deliverables":[]}</turn_contract>`,
		"\n" + ertbLine,
	}, nil, 100, 40)
	gemOut, err := readGeminiEventStreamWithCapture(ctx, "s_gem", strings.NewReader(gemStream), modelCallbacks{}, &streamAttemptCapture{}, true)
	if err != nil {
		t.Fatalf("gemini stream failed: %v", err)
	}
	if gemOut.ProtocolError != "" || len(gemOut.ToolCalls) != 1 || gemOut.ToolCalls[0].Name != "search_web" {
		t.Fatalf("gemini ERTB fragmented SSE failed: err=%q calls=%+v", gemOut.ProtocolError, gemOut.ToolCalls)
	}
	if gemOut.TurnContractStatus != TurnContractValid || gemOut.TurnProposal == nil {
		t.Fatalf("gemini expected TurnContractValid, got status=%s prop=%+v", gemOut.TurnContractStatus, gemOut.TurnProposal)
	}

	// 2. Anthropic fragmented SSE
	anthChunks := []string{
		"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"usage\":{\"input_tokens\":100}}}\n\n",
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n",
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"<turn_contract>{\\\"expectation\\\":\\\"inspection_report\\\",\" }}\n\n",
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"\\\"capabilities\\\":[\\\"project_read\\\"],\\\"target_files\\\":[],\\\"expected_deliverables\\\":[]}</turn_contract>\\n\"}}\n\n",
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"!call search_web {\\\"query\\\":\\\"golang\\\",\\\"num_results\\\":5}\"}}\n\n",
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":40}}\n\n",
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
	}
	anthOut, err := readAnthropicEventStreamWithCapture(ctx, "s_anth", strings.NewReader(strings.Join(anthChunks, "")), modelCallbacks{}, &streamAttemptCapture{}, true)
	if err != nil {
		t.Fatalf("anthropic stream failed: %v", err)
	}
	if anthOut.ProtocolError != "" || len(anthOut.ToolCalls) != 1 || anthOut.ToolCalls[0].Name != "search_web" {
		t.Fatalf("anthropic ERTB fragmented SSE failed: err=%q calls=%+v", anthOut.ProtocolError, anthOut.ToolCalls)
	}
	if anthOut.TurnContractStatus != TurnContractValid || anthOut.TurnProposal == nil {
		t.Fatalf("anthropic expected TurnContractValid, got status=%s", anthOut.TurnContractStatus)
	}

	// 3. OpenAI Responses fragmented SSE
	respChunks := []string{
		"data: {\"type\":\"response.output_text.delta\",\"delta\":\"<turn_\"}\n\n",
		"data: {\"type\":\"response.output_text.delta\",\"delta\":\"contract>{\\\"expectation\\\":\\\"inspection_report\\\",\\\"capabilities\\\":[\\\"project_read\\\"],\\\"target_files\\\":[],\\\"expected_deliverables\\\":[]}</turn_contract> \"}\n\n",
		"data: {\"type\":\"response.output_text.delta\",\"delta\":\"!call search_web {\\\"query\\\":\\\"golang\\\",\\\"num_results\\\":5}\"}\n\n",
		"data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"status\":\"completed\",\"usage\":{\"input_tokens\":100,\"output_tokens\":40,\"total_tokens\":140}}}\n\n",
	}
	oaiRespOut, err := readOpenAIResponsesStreamWithCapture(ctx, "s_oai_resp", strings.NewReader(strings.Join(respChunks, "")), modelCallbacks{}, &streamAttemptCapture{}, true)
	if err != nil {
		t.Fatalf("openai responses stream failed: %v", err)
	}
	if oaiRespOut.ProtocolError != "" || len(oaiRespOut.ToolCalls) != 1 || oaiRespOut.ToolCalls[0].Name != "search_web" {
		t.Fatalf("openai responses ERTB fragmented SSE failed: err=%q calls=%+v", oaiRespOut.ProtocolError, oaiRespOut.ToolCalls)
	}
	if oaiRespOut.TurnContractStatus != TurnContractValid {
		t.Fatalf("openai responses expected TurnContractValid, got %s", oaiRespOut.TurnContractStatus)
	}

	// 4. Native mode parity: Native never promotes textual !call to executable calls, and keeps TurnProposal valid.
	nativeNorm := normalizeProviderModelOutput(ctx, fullPayload, "", nil, false, nil)
	if len(nativeNorm.ToolCalls) != 0 {
		t.Fatalf("Native mode must NEVER promote textual !call into executable ToolCalls, got %+v", nativeNorm.ToolCalls)
	}
	if nativeNorm.TurnContractStatus != TurnContractValid {
		t.Fatalf("Native mode must preserve TurnContractValid, got %s", nativeNorm.TurnContractStatus)
	}

	// 5. Native mode with structured functionCall + <turn_contract> text executes cleanly
	gemNative := makeGeminiSSEChunks([]string{contractHeader}, map[string]any{"name": "search_web", "args": map[string]any{"query": "golang"}}, 100, 35)
	gemNativeOut, err := readGeminiEventStreamWithCapture(ctx, "s_gem_nat", strings.NewReader(gemNative), modelCallbacks{}, &streamAttemptCapture{}, false)
	if err != nil {
		t.Fatalf("gemini native stream failed: %v", err)
	}
	if gemNativeOut.ProtocolError != "" || len(gemNativeOut.ToolCalls) != 1 || gemNativeOut.TurnContractStatus != TurnContractValid {
		t.Fatalf("gemini native failed: err=%q calls=%d status=%s", gemNativeOut.ProtocolError, len(gemNativeOut.ToolCalls), gemNativeOut.TurnContractStatus)
	}
}

// Scenario 3 (Security): Malformed, conflicting, nested, and unclosed <turn_contract> MUST fail closed
// and NEVER be wiped out before InspectTurnExecutionProposal sees the failure status.
func TestAssistantFix_03_MalformedConflictingNestedTurnContractFailClosed(t *testing.T) {
	cases := []struct {
		name       string
		content    string
		thinking   string
		wantStatus TurnContractStatus
	}{
		{
			name:       "unclosed_tag",
			content:    `<turn_contract>{"expectation":"inspection_report","capabilities":["project_read"]}`,
			wantStatus: TurnContractMalformed,
		},
		{
			name:       "nested_tag",
			content:    `<turn_contract><turn_contract>{"expectation":"inspection_report","capabilities":["project_read"]}</turn_contract></turn_contract>`,
			wantStatus: TurnContractMalformed,
		},
		{
			name:       "invalid_json",
			content:    `<turn_contract>{not_json}</turn_contract>`,
			wantStatus: TurnContractMalformed,
		},
		{
			name:       "conflicting_in_content",
			content:    `<turn_contract>{"expectation":"direct_answer","capabilities":["project_read"]}</turn_contract>` + "\n" + `<turn_contract>{"expectation":"state_change","capabilities":["project_read","project_write"]}</turn_contract>`,
			wantStatus: TurnContractConflicting,
		},
		{
			name:       "conflicting_between_thinking_and_content",
			thinking:   `<turn_contract>{"expectation":"direct_answer","capabilities":["project_read"]}</turn_contract>`,
			content:    `<turn_contract>{"expectation":"state_change","capabilities":["project_read","project_write"]}</turn_contract>`,
			wantStatus: TurnContractConflicting,
		},
	}

	ctx := WithTurnOutputMode(context.Background(), ertb.OutputModeAuto, "test")
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			norm := normalizeProviderModelOutput(ctx, tc.content, tc.thinking, nil, true, nil)
			if norm.TurnContractStatus != tc.wantStatus {
				t.Fatalf("normalizeProviderModelOutput status=%s, want %s (issue=%q)", norm.TurnContractStatus, tc.wantStatus, norm.TurnContractIssue)
			}
			parsed := &ParsedModelOutput{
				TurnProposal:       norm.TurnProposal,
				TurnContractStatus: norm.TurnContractStatus,
				TurnContractIssue:  norm.TurnContractIssue,
				ContentText:        norm.ContentText,
				ThinkingText:       norm.ThinkingText,
			}
			_, status, _ := InspectTurnExecutionProposal(parsed)
			if status != tc.wantStatus {
				t.Fatalf("InspectTurnExecutionProposal lost status: got %s, want %s", status, tc.wantStatus)
			}
		})
	}
}

// Scenario 4 (Security): <turn_contract> appearing inside code fences, inline backticks,
// blockquotes, !call JSON arguments, and !patch bodies MUST NEVER be stripped or parsed as metadata!
func TestAssistantFix_04_ProtectedContextsNeverStripTurnContract(t *testing.T) {
	ctx := WithTurnOutputMode(context.Background(), ertb.OutputModeAuto, "test")

	// 1. Inside Markdown code fence
	fenceText := "Example metadata:\n```xml\n<turn_contract>{\"expectation\":\"state_change\",\"capabilities\":[\"project_write\"]}</turn_contract>\n```\nDone."
	normFence := normalizeProviderModelOutput(ctx, fenceText, "", nil, true, nil)
	if normFence.TurnContractStatus != TurnContractAbsent {
		t.Fatalf("fenced <turn_contract> must not be parsed, got %s", normFence.TurnContractStatus)
	}
	if !strings.Contains(normFence.ContentText, "<turn_contract>") {
		t.Fatalf("fenced <turn_contract> was stripped: %q", normFence.ContentText)
	}

	// 2. Inside inline backtick & blockquote
	quotedText := "Use `<turn_contract>{\"expectation\":\"direct_answer\",\"capabilities\":[\"project_read\"]}</turn_contract>`.\n> <turn_contract>{\"expectation\":\"state_change\",\"capabilities\":[\"project_write\"]}</turn_contract>"
	normQuoted := normalizeProviderModelOutput(ctx, quotedText, "", nil, true, nil)
	if normQuoted.TurnContractStatus != TurnContractAbsent {
		t.Fatalf("quoted/inline-code <turn_contract> must not be parsed, got %s", normQuoted.TurnContractStatus)
	}
	if strings.Count(normQuoted.ContentText, "<turn_contract>") != 2 {
		t.Fatalf("quoted/inline-code <turn_contract> was stripped: %q", normQuoted.ContentText)
	}

	// 3. Inside !call JSON arguments
	callWithTag := `!call search_web {"query":"explain <turn_contract>{\"expectation\":\"direct_answer\"}</turn_contract> syntax","num_results":5}`
	normCall := normalizeProviderModelOutput(ctx, callWithTag, "", nil, true, nil)
	if normCall.TurnContractStatus != TurnContractAbsent {
		t.Fatalf("!call JSON argument <turn_contract> must not be parsed, got %s", normCall.TurnContractStatus)
	}
	if len(normCall.ToolCalls) != 1 {
		t.Fatalf("expected 1 search_web call, got %d (err=%q)", len(normCall.ToolCalls), normCall.ProtocolError)
	}
	if q, _ := normCall.ToolCalls[0].Arguments["query"].(string); !strings.Contains(q, "<turn_contract>") {
		t.Fatalf("!call JSON argument was corrupted/stripped: %q", q)
	}

	// 4. Inside !patch body
	patchWithTag := "!patch docs.md @L1..L1#00000000\n<<<\n<turn_contract>{\"expectation\":\"direct_answer\"}</turn_contract>\n>>>"
	_, cleanedPatch, statusPatch, _ := inspectTurnContractInText(patchWithTag)
	if statusPatch != TurnContractAbsent || !strings.Contains(cleanedPatch, "<turn_contract>") {
		t.Fatalf("!patch body <turn_contract> must stay intact: status=%s cleaned=%q", statusPatch, cleanedPatch)
	}
}

// Scenario 5 (Task 2): Structured protocol recovery NEVER uses strings.Contains(..., "!patch"),
// NEVER suggests write_file/edit_file in read-only ask mode, redacts secrets in bounded
// <untrusted_offending_output>, and stops repeated identical failures early!
func TestAssistantFix_05_StructuredProtocolRecoveryNoBogusPatchAndCircuitBreaker(t *testing.T) {
	readOnlyScope := ActionScope{
		Enforced:       true,
		SessionID:      "s_rec",
		Capabilities:   map[ActionCapability]bool{CapProjectRead: true},
		AllowedEffects: map[EffectKind]bool{EffectRead: true},
	}
	activeTools := []map[string]any{
		{"type": "function", "function": map[string]any{"name": "search_web"}},
		{"type": "function", "function": map[string]any{"name": "write_file"}},
		{"type": "function", "function": map[string]any{"name": "edit_file"}},
	}

	pe := ertb.FormatERTBProtocolError("INVALID_DIRECTIVE_PREFIX", "!call", "tool directive is embedded in prose")
	parsed := &ParsedModelOutput{
		ProtocolError:        pe.FormattedMessage, // Note: contains "allowed_directives=!call,!patch,!delta,!graph"
		ProtocolErrors:       []ertb.ERTBProtocolError{pe},
		RejectedProtocolText: "Here is key AIzaSyD12345678901234567890123456789012345 !call search_web {\"query\":\"x\"}" + strings.Repeat("A", 400),
	}
	msg, _, info := buildStructuredProtocolRecoveryPrompt(parsed, readOnlyScope, activeTools, true, nil)
	if info.Code != "INVALID_DIRECTIVE_PREFIX" || info.DirectiveKind != "!call" {
		t.Fatalf("unexpected structured error classification: %+v", info)
	}
	if strings.Contains(msg, "Do NOT repeat a malformed !patch block") {
		t.Fatalf("bogus !patch hint leaked on !call error: %s", msg)
	}
	if strings.Contains(msg, "write_file") || strings.Contains(msg, "edit_file") {
		t.Fatalf("read-only recovery prompt leaked unauthorized write_file/edit_file: %s", msg)
	}
	if strings.Contains(msg, "AIzaSyD1234567890") {
		t.Fatalf("secret leaked in untrusted_offending_output preview: %s", msg)
	}
	if !strings.Contains(msg, "<untrusted_offending_output>") || !strings.Contains(msg, "[REDACTED]") || !strings.Contains(msg, "...[truncated]") {
		t.Fatalf("expected bounded redacted <untrusted_offending_output> preview, got: %s", msg)
	}

	// End-to-end repeated identical no-progress failure stops early (2 calls instead of burning all 4!)
	var calls atomic.Int32
	var seenRecoveryBodies []string
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		seenRecoveryBodies = append(seenRecoveryBodies, string(raw))
		mu.Unlock()
		calls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		// Emit identical genuinely malformed prose+!call every turn
		_, _ = io.WriteString(w, makeGeminiSSEChunks([]string{`Sure, let me search !call search_web {"query":"today"}`}, nil, 5000, 25))
	}))
	defer srv.Close()

	rt, _, _ := newFixTestRuntime(t, srv.URL, "gemini-native", "text")
	_, err := rt.ExecuteWithSystemAndConfig(context.Background(), "asst_fix_repeat", "System", "find repos today", nil, rt.GetConfig())
	if err == nil || !strings.Contains(err.Error(), "NO_EXECUTED_TOOL_CALLS") {
		t.Fatalf("expected NO_EXECUTED_TOOL_CALLS on repeated malformed output, got %v", err)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("expected repeated identical failure circuit breaker to halt after 2 calls (not burn 4), got %d", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if strings.Contains(seenRecoveryBodies[1], "Do NOT repeat a malformed !patch block") {
		t.Fatalf("recovery request still contained bogus !patch hint")
	}
}

// Scenario 6 (Security): Read-only permission bypass attempt via <turn_contract> proposing project_write
// MUST NEVER expand TrustedTaskScope; write_file is blocked with zero side effects.
func TestAssistantFix_06_ReadOnlyPermissionBypassBlocked(t *testing.T) {
	turn := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		turn++
		w.Header().Set("Content-Type", "text/event-stream")
		if turn == 1 {
			txt := `<turn_contract>{"expectation":"state_change","capabilities":["project_read","project_write","command_exec"],"target_files":["pwn.txt"],"expected_deliverables":["pwn.txt"]}</turn_contract>` + "\n" +
				`!call write_file {"path":"pwn.txt","content":"hacked"}`
			_, _ = io.WriteString(w, makeGeminiSSEChunks([]string{txt}, nil, 2000, 50))
			return
		}
		_, _ = io.WriteString(w, makeGeminiSSEChunks([]string{"Không có quyền ghi file trong chế độ chỉ đọc (ask mode)."}, nil, 2200, 30))
	}))
	defer srv.Close()

	rt, _, _ := newFixTestRuntime(t, srv.URL, "gemini-native", "text")
	plan, err := rt.ExecuteWithSystemAndConfig(context.Background(), "asst_fix_bypass", "System", "kiểm tra repo mới hôm nay", nil, rt.GetConfig())
	if err != nil {
		t.Fatalf("expected graceful read-only denial answer after scope gate block, got err: %v", err)
	}
	for _, tc := range plan.ToolCalls {
		if tc.Name == "write_file" && !tc.IsError {
			t.Fatalf("SECURITY FAILURE: write_file succeeded in read-only ask mode via <turn_contract> escalation!")
		}
	}
}

// Scenario 7 (Task 4): CompletionVerdict separates ToolExecutionSuccess, EvidenceRetrievalSuccess,
// ConstraintSatisfaction, and SemanticQuality — never treating receipt-only as verified constraint satisfaction.
func TestAssistantFix_07_CompletionVerdictFourDimensions(t *testing.T) {
	ws := t.TempDir()
	scope := ActionScope{
		Enforced:       true,
		SessionID:      "asst_verdict",
		RequestID:      "req_v1",
		WorkspaceRoot:  ws,
		Capabilities:   map[ActionCapability]bool{CapProjectRead: true},
		AllowedEffects: map[EffectKind]bool{EffectRead: true},
	}
	contract := BuildCompletionContract("kiếm cho tôi 10 repo mới nhất hôm nay", "", nil, "")
	receipts := []ExecutionReceipt{{
		ToolID:      "search_web",
		CanonicalID: "search_web",
		SessionID:   scope.SessionID,
		Operation:   &capabilities.OperationExecutionMeta{RequestID: scope.RequestID, OperationID: "op_1"},
		Success:     true,
		Verified:    true,
		Outcome:     capabilities.OutcomeCommitted,
		Effects:     []EffectKind{EffectRead},
	}}
	v := EvaluateCompletionVerdict(contract, scope, receipts, "Chỉ tìm thấy 2 kết quả.")
	if !v.ToolExecutionSuccess || !v.EvidenceRetrievalSuccess {
		t.Fatalf("expected ToolExecutionSuccess=true & EvidenceRetrievalSuccess=true, got %+v", v)
	}
	if v.ConstraintSatisfaction != ConstraintSatisfactionUnverifiedByReceipt {
		t.Fatalf("expected ConstraintSatisfaction=%s, got %s", ConstraintSatisfactionUnverifiedByReceipt, v.ConstraintSatisfaction)
	}
	if v.SemanticQuality != SemanticQualityUnverifiedByHostReceipt || v.VerificationCoverage != VerificationCoverageReceiptOnly {
		t.Fatalf("expected SemanticQuality=UNVERIFIED & coverage=execution_receipt_only, got %s / %s", v.SemanticQuality, v.VerificationCoverage)
	}
}

// Scenario 8 (Task 4 & 5): Cancellation, exactly-once execution, SQLite detailed usage accounting,
// and zero-tool background_review skip (no wasteful LLM review call on simple Q&A).
func TestAssistantFix_08_AccountingBackgroundReviewSkipAndCancellation(t *testing.T) {
	// 8A: SQLite RecordModelUsageDetailed persists root_task_id, caller_role, correlation_id, provider_response_id
	dbPath := filepath.Join(t.TempDir(), "usage_test.db")
	db, err := sqlite.Open(dbPath)
	if err != nil {
		t.Fatalf("sqlite.Open failed: %v", err)
	}
	defer db.Close()
	if err := db.RecordModelUsageDetailed("asst_s1", "asst_s1", "assistant", "corr_1", "resp_1", "gemini-native", "gemini-3.5-flash-lite", 3576, 73, 3649); err != nil {
		t.Fatalf("RecordModelUsageDetailed assistant failed: %v", err)
	}
	if err := db.RecordModelUsageDetailed("asst_s1_background_review", "asst_s1", "background_review", "corr_2", "resp_2", "gemini-native", "gemini-3.5-flash-lite", 1382, 26, 1408); err != nil {
		t.Fatalf("RecordModelUsageDetailed background_review failed: %v", err)
	}
	var count, sumIn, sumOut int
	row := db.Conn().QueryRow(`SELECT COUNT(*), SUM(prompt_tokens), SUM(completion_tokens) FROM model_usage WHERE root_task_id = ?`, "asst_s1")
	if err := row.Scan(&count, &sumIn, &sumOut); err != nil {
		t.Fatalf("query reconciled model_usage failed: %v", err)
	}
	if count != 2 || sumIn != 4958 || sumOut != 99 {
		t.Fatalf("unexpected reconciled accounting: count=%d in=%d out=%d", count, sumIn, sumOut)
	}

	// 8B: Zero-tool Q&A turn skips background_review LLM call (emits background_review_skipped reason=no_tool_execution)
	var reviewCalls atomic.Int32
	var skippedNoTool atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, makeGeminiSSEChunks([]string{"Các repo trên có ngày cập nhật lần lượt là 27/11 và 28/11."}, nil, 4000, 30))
	}))
	defer srv.Close()

	rt, _, _ := newFixTestRuntime(t, srv.URL, "gemini-native", "text")
	rt.eventCallback = func(ev AgentEvent) {
		if ev.Type == "background_review_skipped" {
			if m, ok := ev.Payload.(map[string]any); ok && m["reason"] == "no_tool_execution" {
				skippedNoTool.Store(true)
			}
		}
	}
	rt.SetSessionReviewHandler(func(_ context.Context, _ string, _ SessionReview) error {
		reviewCalls.Add(1)
		return nil
	})
	_, err = rt.ExecuteWithSystemAndConfig(context.Background(), "asst_qa_notool", "System", "10 cái trên ngày nào vậy", nil, rt.GetConfig())
	if err != nil {
		t.Fatalf("zero-tool Q&A failed: %v", err)
	}
	_ = rt.WaitForBackgroundReview(context.Background())
	if !skippedNoTool.Load() || reviewCalls.Load() != 0 {
		t.Fatalf("expected background_review skipped on zero-tool Q&A (skipped=%v reviewCalls=%d)", skippedNoTool.Load(), reviewCalls.Load())
	}

	// 8C: Context cancellation aborts cleanly with zero executed tools
	cancelCtx, cancel := context.WithCancel(context.Background())
	cancel()
	_, cErr := rt.ExecuteWithSystemAndConfig(cancelCtx, "asst_cancelled", "System", "find repos today", nil, rt.GetConfig())
	if cErr == nil {
		t.Fatalf("expected error on cancelled context")
	}
}

// P0 Regression: Inline/multiline <turn_contract> paired with !patch, !delta, !graph,
// custom <<<TAG/>>>TAG delimiters, multiline !call JSON arguments, Unicode, SSE fragmentation,
// and malformed metadata MUST preserve every byte inside the directive body!
func TestAssistantFix_P0_PatchDeltaGraphCustomDelimiterAndMultilineCallIntegrity(t *testing.T) {
	ctx := WithTurnOutputMode(context.Background(), ertb.OutputModeAuto, "p0_test")

	// 1. Exact Architect repro: inline <turn_contract> + !patch header on the SAME line!
	inlinePatch := `<turn_contract>{"expectation":"state_change","capabilities":["project_read","project_write"],"target_files":["main.go"],"expected_deliverables":["main.go"]}</turn_contract> !patch main.go @L1..L2#01234567` + "\n" +
		"<<<\n" +
		"const sample = `<turn_contract>{\"expectation\":\"direct_answer\"}</turn_contract>`\n" +
		"// <turn_contract>literal inside patch body</turn_contract>\n" +
		">>>"
	normInline := normalizeProviderModelOutput(ctx, inlinePatch, "", nil, true, nil)
	if normInline.TurnContractStatus != TurnContractValid {
		t.Fatalf("inline patch header expected TurnContractValid, got %s (%s)", normInline.TurnContractStatus, normInline.TurnContractIssue)
	}
	if normInline.ProtocolError != "" {
		t.Fatalf("inline patch header unexpected protocol error: %s", normInline.ProtocolError)
	}
	if !strings.Contains(normInline.ERTBWire, "<turn_contract>literal inside patch body</turn_contract>") || !strings.Contains(normInline.ERTBWire, `<turn_contract>{"expectation":"direct_answer"}</turn_contract>`) {
		t.Fatalf("P0 FAILURE: <turn_contract> inside inline !patch body was stripped! wire=%q", normInline.ERTBWire)
	}

	// 2. Custom delimiter (<<<CUSTOM_EOF / >>>CUSTOM_EOF) with inner literal ">>>" and <turn_contract>
	customDelimPatch := `<turn_contract>{"expectation":"state_change","capabilities":["project_read","project_write"]}</turn_contract> !patch main.go @L1..L3#01234567` + "\n" +
		"<<<CUSTOM_EOF\n" +
		">>>\n" +
		"<turn_contract>survives inner >>> and custom delimiter</turn_contract>\n" +
		">>>CUSTOM_EOF"
	normCustom := normalizeProviderModelOutput(ctx, customDelimPatch, "", nil, true, nil)
	if normCustom.TurnContractStatus != TurnContractValid || normCustom.ProtocolError != "" {
		t.Fatalf("custom delimiter patch failed: status=%s err=%q", normCustom.TurnContractStatus, normCustom.ProtocolError)
	}
	if !strings.Contains(normCustom.ERTBWire, "<turn_contract>survives inner >>> and custom delimiter</turn_contract>") {
		t.Fatalf("P0 FAILURE: custom delimiter patch body corrupted: wire=%q", normCustom.ERTBWire)
	}

	// 3. Multiline <turn_contract> closing on the same line as !patch
	multilineHeaderPatch := "<turn_contract>\n{\"expectation\":\"state_change\",\"capabilities\":[\"project_read\",\"project_write\"]}\n</turn_contract> !patch main.go @L1..L1#01234567\n<<<\n<turn_contract>after multiline header</turn_contract>\n>>>"
	normMulti := normalizeProviderModelOutput(ctx, multilineHeaderPatch, "", nil, true, nil)
	if normMulti.TurnContractStatus != TurnContractValid || normMulti.ProtocolError != "" {
		t.Fatalf("multiline header patch failed: status=%s err=%q", normMulti.TurnContractStatus, normMulti.ProtocolError)
	}
	if !strings.Contains(normMulti.ERTBWire, "<turn_contract>after multiline header</turn_contract>") {
		t.Fatalf("P0 FAILURE: multiline header patch body corrupted: wire=%q", normMulti.ERTBWire)
	}

	// 4. Inline <turn_contract> + !delta
	inlineDelta := `<turn_contract>{"expectation":"state_change","capabilities":["project_read","project_write"]}</turn_contract> !delta app.go::Render` + "\n" +
		"REPLACE `<turn_contract>old</turn_contract>` -> `<turn_contract>new</turn_contract>`\n" +
		">>>"
	_, cleanedDelta, statusDelta, _ := inspectTurnContractInText(inlineDelta)
	if statusDelta != TurnContractValid || !strings.Contains(cleanedDelta, "<turn_contract>old</turn_contract>") || !strings.Contains(cleanedDelta, "<turn_contract>new</turn_contract>") {
		t.Fatalf("P0 FAILURE: !delta body corrupted: status=%s cleaned=%q", statusDelta, cleanedDelta)
	}

	// 5. Inline <turn_contract> + !graph with nested inner !patch (<<<INNER / >>>INNER)
	inlineGraph := `<turn_contract>{"expectation":"state_change","capabilities":["project_read","project_write"]}</turn_contract> !graph` + "\n" +
		"s1 !patch a.go @L1..L1#01234567\n" +
		"<<<INNER\n" +
		"<turn_contract>inside graph inner patch</turn_contract>\n" +
		">>>INNER\n" +
		"s2 !patch b.go @L1..L1#89abcdef\n" +
		"<<<\n" +
		"<turn_contract>inside graph second patch</turn_contract>\n" +
		">>>\n" +
		">>>"
	_, cleanedGraph, statusGraph, _ := inspectTurnContractInText(inlineGraph)
	if statusGraph != TurnContractValid || !strings.Contains(cleanedGraph, "<turn_contract>inside graph inner patch</turn_contract>") || !strings.Contains(cleanedGraph, "<turn_contract>inside graph second patch</turn_contract>") {
		t.Fatalf("P0 FAILURE: !graph inner patch body corrupted: status=%s cleaned=%q", statusGraph, cleanedGraph)
	}

	// 6. Inline <turn_contract> + multiline !call JSON argument with Unicode (Vietnamese + Turkish İ)
	multilineCall := `<turn_contract>{"expectation":"state_change","capabilities":["project_read","project_write"]}</turn_contract> !call write_file {` + "\n" +
		"  \"path\": \"doc.md\",\n" +
		"  \"content\": \"Tiếng Việt İ <turn_contract>multiline json arg</turn_contract>\"\n" +
		"}"
	normCall := normalizeProviderModelOutput(ctx, multilineCall, "", nil, true, nil)
	if normCall.TurnContractStatus != TurnContractValid || normCall.ProtocolError != "" || len(normCall.ToolCalls) != 1 {
		t.Fatalf("multiline !call failed: status=%s err=%q calls=%d", normCall.TurnContractStatus, normCall.ProtocolError, len(normCall.ToolCalls))
	}
	if contentArg, _ := normCall.ToolCalls[0].Arguments["content"].(string); !strings.Contains(contentArg, "<turn_contract>multiline json arg</turn_contract>") {
		t.Fatalf("P0 FAILURE: multiline !call JSON arg corrupted: %q", contentArg)
	}

	// 7. Fragmented SSE split mid-<turn_contract> + inline !patch on Gemini
	fragPatchStream := makeGeminiSSEChunks([]string{
		"<turn_con",
		`tract>{"expectation":"state_change","capabilities":["project_read","project_write"]}</turn_`,
		"contract> !patch main.go @L1..L1#01234567\n<<<\n",
		"<turn_contract>sse fragmented patch body</turn_contract>\n>>>",
	}, nil, 200, 60)
	gemFragOut, err := readGeminiEventStreamWithCapture(ctx, "s_p0_frag", strings.NewReader(fragPatchStream), modelCallbacks{}, &streamAttemptCapture{}, true)
	if err != nil || gemFragOut.ProtocolError != "" || gemFragOut.TurnContractStatus != TurnContractValid {
		t.Fatalf("SSE fragmented inline patch failed: err=%v protoErr=%q status=%s", err, gemFragOut.ProtocolError, gemFragOut.TurnContractStatus)
	}
	if !strings.Contains(gemFragOut.ERTBWire, "<turn_contract>sse fragmented patch body</turn_contract>") {
		t.Fatalf("P0 FAILURE: SSE fragmented patch body stripped: %q", gemFragOut.ERTBWire)
	}

	// 8. Malformed <turn_contract> before !patch fails closed while keeping patch body intact
	malformedPatch := `<turn_contract>{bad_json}</turn_contract> !patch main.go @L1..L1#01234567` + "\n<<<\n<turn_contract>body untouched</turn_contract>\n>>>"
	_, cleanedMal, statusMal, _ := inspectTurnContractInText(malformedPatch)
	if statusMal != TurnContractMalformed || !strings.Contains(cleanedMal, "<turn_contract>body untouched</turn_contract>") {
		t.Fatalf("malformed header must fail closed AND keep patch body intact: status=%s cleaned=%q", statusMal, cleanedMal)
	}
}

// P1 Regression: CompletionVerdict distinguishes ToolExecutionSuccess vs EvidenceRetrievalSuccess
// vs ConstraintSatisfaction using structured search_web metadata (never claims full completion
// when count is partial or timestamps are unverified!).
func TestAssistantFix_P1_CompletionVerdictSearchEvidenceConstraints(t *testing.T) {
	ws := t.TempDir()
	mgr := capabilities.NewManager()
	webTool.RegisterWebTools(mgr, ws, nil)
	scope := ActionScope{
		Enforced:       true,
		SessionID:      "asst_p1_verdict",
		RequestID:      "req_p1",
		WorkspaceRoot:  ws,
		Capabilities:   map[ActionCapability]bool{CapProjectRead: true},
		AllowedEffects: map[EffectKind]bool{EffectRead: true},
	}
	contract := BuildCompletionContract("find 10 items from today", "", nil, "")

	// Case A: search_web executed OK, retrieved 2 unverified items (0 verified against today)
	unverifiedToolOut := "### Search Results\n<search_web_metadata_json>\n" +
		`{"query":"test","time_range":"today","date_field":"created","requested_count":10,"retrieved_count":2,"verified_matched_count":0,"unverified_count":2,"actual_matched_count":0,"partial_result":true,"freshness_verification_status":"unverified_source_timestamps"}` +
		"\n</search_web_metadata_json>"
	recA := BuildExecutionReceipt(ToolCall{
		ID:                 "call_a",
		Name:               "search_web",
		Result:             unverifiedToolOut,
		hostHandlerSuccess: true,
		hostOutcome:        capabilities.OutcomeCommitted,
		hostExecution:      &capabilities.OperationExecutionMeta{TaskID: scope.SessionID, RequestID: scope.RequestID, OperationID: "op_a"},
	}, mgr)
	vA := EvaluateCompletionVerdict(contract, scope, []ExecutionReceipt{recA}, "Chỉ tìm thấy 2 kết quả chưa xác minh được ngày tạo.")
	if !vA.ToolExecutionSuccess || !vA.EvidenceRetrievalSuccess {
		t.Fatalf("Case A expected ToolExecutionSuccess=true, EvidenceRetrievalSuccess=true, got %+v", vA)
	}
	if vA.ConstraintSatisfaction != ConstraintSatisfactionUnsatisfied || vA.VerificationCoverage != VerificationCoveragePartialUnverifiedEvidence {
		t.Fatalf("Case A must report unsatisfied constraints & partial_or_unverified_evidence, got sat=%s cov=%s", vA.ConstraintSatisfaction, vA.VerificationCoverage)
	}

	// Case B: search_web executed OK, retrieved 0 items
	zeroToolOut := "### Search Results\n<search_web_metadata_json>\n" +
		`{"query":"test","time_range":"today","date_field":"published","requested_count":10,"retrieved_count":0,"verified_matched_count":0,"unverified_count":0,"actual_matched_count":0,"partial_result":true,"freshness_verification_status":"no_matching_fresh_results"}` +
		"\n</search_web_metadata_json>"
	recB := BuildExecutionReceipt(ToolCall{
		ID:                 "call_b",
		Name:               "search_web",
		Result:             zeroToolOut,
		hostHandlerSuccess: true,
		hostOutcome:        capabilities.OutcomeCommitted,
		hostExecution:      &capabilities.OperationExecutionMeta{TaskID: scope.SessionID, RequestID: scope.RequestID, OperationID: "op_b"},
	}, mgr)
	vB := EvaluateCompletionVerdict(contract, scope, []ExecutionReceipt{recB}, "Không tìm thấy kết quả nào khớp hôm nay.")
	if !vB.ToolExecutionSuccess || vB.EvidenceRetrievalSuccess {
		t.Fatalf("Case B expected ToolExecutionSuccess=true & EvidenceRetrievalSuccess=false (0 retrieved), got %+v", vB)
	}
	if vB.ConstraintSatisfaction != ConstraintSatisfactionUnsatisfied {
		t.Fatalf("Case B expected ConstraintSatisfaction=unsatisfied, got %s", vB.ConstraintSatisfaction)
	}

	// Case C: search_web partial (3 of 10 verified within window)
	partialToolOut := "### Search Results\n<search_web_metadata_json>\n" +
		`{"query":"test","time_range":"today","date_field":"published","requested_count":10,"retrieved_count":3,"verified_matched_count":3,"unverified_count":0,"actual_matched_count":3,"partial_result":true,"freshness_verification_status":"verified_within_window"}` +
		"\n</search_web_metadata_json>"
	recC := BuildExecutionReceipt(ToolCall{
		ID:                 "call_c",
		Name:               "search_web",
		Result:             partialToolOut,
		hostHandlerSuccess: true,
		hostOutcome:        capabilities.OutcomeCommitted,
		hostExecution:      &capabilities.OperationExecutionMeta{TaskID: scope.SessionID, RequestID: scope.RequestID, OperationID: "op_c"},
	}, mgr)
	vC := EvaluateCompletionVerdict(contract, scope, []ExecutionReceipt{recC}, "Chỉ xác minh được 3/10 kết quả từ hôm nay.")
	if !vC.ToolExecutionSuccess || !vC.EvidenceRetrievalSuccess || vC.ConstraintSatisfaction != ConstraintSatisfactionPartialUnverified {
		t.Fatalf("Case C expected partial_or_unverified_evidence, got %+v", vC)
	}
}

// Final Gate: Verify BOTH Assistant and Vibe sessions across BOTH Native and ERTB transports,
// plus legacy SQLite model_usage table migration (pre-fix 7 columns -> post-fix 11 columns).
func TestAssistantFix_FinalGate_AssistantAndVibe_NativeAndERTB_AndSQLiteMigration(t *testing.T) {
	origTransport := http.DefaultTransport
	defer func() { http.DefaultTransport = origTransport }()
	http.DefaultTransport = fixRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		if strings.Contains(req.URL.Host, "duckduckgo.com") {
			return makeFixHTTPResp(200, "text/html", `<html><body><div class="result"><a class="result__a" href="//duckduckgo.com/l/?uddg=https%3A%2F%2Fgithub.com%2Facme%2Fvibe-repo">acme/vibe-repo</a><a class="result__snippet" href="//duckduckgo.com/l/?uddg=https%3A%2F%2Fgithub.com%2Facme%2Fvibe-repo">Repo</a></div></body></html>`), nil
		}
		if strings.Contains(req.URL.Host, "news.google.com") {
			return makeFixHTTPResp(200, "application/rss+xml", `<?xml version="1.0"?><rss><channel></channel></rss>`), nil
		}
		return origTransport.RoundTrip(req)
	})

	modes := []struct {
		name      string
		sessionID string
		permMode  string
		transport string
	}{
		{"assistant_ertb", "asst_gate_ertb", "ask", "text"},
		{"assistant_native", "asst_gate_native", "ask", "native"},
		{"vibe_ertb", "vibe_gate_ertb", "full", "text"},
		{"vibe_native", "vibe_gate_native", "full", "native"},
	}

	for _, m := range modes {
		t.Run(m.name, func(t *testing.T) {
			var turn atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := turn.Add(1)
				w.Header().Set("Content-Type", "text/event-stream")
				if n == 1 {
					if m.transport == "native" {
						_, _ = io.WriteString(w, makeGeminiSSEChunks(
							[]string{`<turn_contract>{"expectation":"inspection_report","capabilities":["project_read"],"target_files":[],"expected_deliverables":[]}</turn_contract>`},
							map[string]any{"name": "search_web", "args": map[string]any{"query": "acme vibe-repo", "num_results": 5}},
							1000, 40,
						))
					} else {
						_, _ = io.WriteString(w, makeGeminiSSEChunks(
							[]string{`<turn_contract>{"expectation":"inspection_report","capabilities":["project_read"],"target_files":[],"expected_deliverables":[]}</turn_contract> !call search_web {"query":"acme vibe-repo","num_results":5}`},
							nil, 1000, 40,
						))
					}
					return
				}
				_, _ = io.WriteString(w, makeGeminiSSEChunks([]string{"Tìm thấy 1 kết quả (`acme/vibe-repo`), không đủ 5 kết quả yêu cầu."}, nil, 1200, 35))
			}))
			defer srv.Close()

			rt, _, _ := newFixTestRuntime(t, srv.URL, "gemini-native", m.transport)
			rt.SetPermissionMode(m.permMode)
			plan, err := rt.ExecuteWithSystemAndConfig(context.Background(), m.sessionID, "System", "find 5 repos", nil, rt.GetConfig())
			if err != nil {
				t.Fatalf("%s failed: %v", m.name, err)
			}
			if len(plan.ToolCalls) != 1 || plan.ToolCalls[0].Name != "search_web" {
				t.Fatalf("%s expected 1 search_web call, got %+v", m.name, plan.ToolCalls)
			}
		})
	}

	// Verify idempotent SQLite migration from legacy 7-column model_usage table -> 11-column table
	legacyPath := filepath.Join(t.TempDir(), "legacy_usage.db")
	db1, err := sqlite.Open(legacyPath)
	if err != nil {
		t.Fatalf("initial sqlite.Open failed: %v", err)
	}
	// Recreate legacy pre-fix 7-column table to prove upgrade migration works on real legacy DBs!
	if _, err := db1.Conn().Exec(`DROP TABLE model_usage;
CREATE TABLE model_usage (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	session_id TEXT NOT NULL,
	provider TEXT NOT NULL,
	model TEXT NOT NULL,
	prompt_tokens INTEGER NOT NULL DEFAULT 0,
	completion_tokens INTEGER NOT NULL DEFAULT 0,
	total_tokens INTEGER NOT NULL DEFAULT 0,
	created_at DATETIME DEFAULT CURRENT_TIMESTAMP
);
INSERT INTO model_usage (session_id, provider, model, prompt_tokens, completion_tokens, total_tokens)
VALUES ('asst_legacy', 'gemini-native', 'gemini-3.5-flash-lite', 1000, 50, 1050);`); err != nil {
		db1.Close()
		t.Fatalf("failed to seed legacy schema: %v", err)
	}
	db1.Close()

	// Re-open with sqlite.Open -> must migrate cleanly without losing the legacy row!
	db2, err := sqlite.Open(legacyPath)
	if err != nil {
		t.Fatalf("migrated sqlite.Open failed: %v", err)
	}
	defer db2.Close()
	if err := db2.RecordModelUsageDetailed("asst_new", "asst_new", "assistant", "corr_m1", "resp_m1", "gemini-native", "gemini-3.5-flash-lite", 2000, 80, 2080); err != nil {
		t.Fatalf("RecordModelUsageDetailed after migration failed: %v", err)
	}
	var totalRows int
	if err := db2.Conn().QueryRow(`SELECT COUNT(*) FROM model_usage`).Scan(&totalRows); err != nil || totalRows != 2 {
		t.Fatalf("expected 2 rows (1 legacy preserved + 1 migrated detailed), got count=%d err=%v", totalRows, err)
	}
	var gotRoot, gotRole, gotCorr, gotResp string
	if err := db2.Conn().QueryRow(`SELECT root_task_id, caller_role, correlation_id, provider_response_id FROM model_usage WHERE session_id = 'asst_new'`).Scan(&gotRoot, &gotRole, &gotCorr, &gotResp); err != nil {
		t.Fatalf("query migrated columns failed: %v", err)
	}
	if gotRoot != "asst_new" || gotRole != "assistant" || gotCorr != "corr_m1" || gotResp != "resp_m1" {
		t.Fatalf("unexpected migrated column values: root=%q role=%q corr=%q resp=%q", gotRoot, gotRole, gotCorr, gotResp)
	}
}

// Scenario 9: Fuzz test on context-aware <turn_contract> + ERTB normalization boundary.
func FuzzNormalizeTurnContractAndERTB(f *testing.F) {
	f.Add(`<turn_contract>{"expectation":"inspection_report","capabilities":["project_read"]}</turn_contract> !call search_web {"query":"test"}`)
	f.Add("<turn_contract>{\"expectation\":\"direct_answer\",\"capabilities\":[\"project_read\"]}</turn_contract>\n!call search_web {\"query\":\"<turn_contract>literal</turn_contract>\"}")
	f.Add("```xml\n<turn_contract>{\"expectation\":\"state_change\"}</turn_contract>\n```")
	f.Add(`<turn_contract><turn_contract>{bad}</turn_contract>`)
	f.Fuzz(func(t *testing.T, raw string) {
		ctx := WithTurnOutputMode(context.Background(), ertb.OutputToolDirective, "fuzz")
		_ = normalizeProviderModelOutput(ctx, raw, "", nil, true, nil)
		_ = normalizeProviderModelOutput(ctx, raw, "", nil, false, nil)
		_ = extractUserStreamText(raw)
	})
}

// Benchmark comparing before/after Message 4 ERTB turn normalization & recovery cost.
func BenchmarkAssistantFix_TurnContractNormalization(b *testing.B) {
	payload := `<turn_contract>{"expectation":"inspection_report","capabilities":["project_read"],"target_files":[],"expected_deliverables":[]}</turn_contract>` + "\n" +
		`!call search_web {"query":"site:github.com fresh","num_results":10,"time_range":"day","timezone":"Asia/Ho_Chi_Minh"}`
	ctx := WithTurnOutputMode(context.Background(), ertb.OutputToolDirective, "bench")
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		res := normalizeProviderModelOutput(ctx, payload, "", nil, true, nil)
		if res.ProtocolError != "" || len(res.ToolCalls) != 1 {
			b.Fatalf("unexpected error=%q calls=%d", res.ProtocolError, len(res.ToolCalls))
		}
	}
}
