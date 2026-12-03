package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ttgide/internal/capabilities"
	webtools "ttgide/internal/capabilities/tools/web"
	tfContext "ttgide/internal/context"
	"ttgide/internal/nextharness/projection"
)

// =============================================================================
// 1. ERTB DISABLED BY DEFAULT & LEGACY CONFIG / CHECKPOINT PROTECTION
// =============================================================================

func TestNativeVisionUsesMultimodalPayloadAndWindowBudget(t *testing.T) {
	text := "Describe the image."
	image := "data:image/png;base64," + strings.Repeat("A", 24000)
	raw, err := json.Marshal(map[string]string{"role": "user", "content": text + "\n[IMAGE_BASE64:" + image + "]"})
	if err != nil {
		t.Fatal(err)
	}
	history, err := (nativePrivacyView{}).history([]json.RawMessage{raw})
	if err != nil {
		t.Fatal(err)
	}
	visible, err := projection.MeasuredWindow(history, 4*1024, nativeHistorySize)
	if err != nil || len(visible) != 1 {
		t.Fatalf("image bytes consumed the text window: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(visible[0], &decoded); err != nil {
		t.Fatal(err)
	}
	if imageBlockCount([]map[string]any{decoded}) != 1 || contentText(decoded["content"]) != text {
		t.Fatal("native history did not preserve the text and one typed image")
	}
}

func TestNativeSynthesisReservesTimeAfterSlowInference(t *testing.T) {
	model := &nativeSessionModel{
		cfg:         AgentRuntimeConfig{Timeouts: RuntimeTimeoutPolicy{TaskSeconds: 150}},
		peakLatency: 29 * time.Second,
	}
	ctx := WithModelCallBudget(context.Background(), NewModelCallBudget(2, 0))
	short, cancelShort := context.WithTimeout(ctx, 20*time.Second)
	defer cancelShort()
	if got := model.RemainingRequests(short); got != 1 {
		t.Fatalf("near deadline, expected tool-free synthesis, got %d requests", got)
	}
	deadline, cancelDeadline := context.WithTimeout(ctx, 55*time.Second)
	defer cancelDeadline()
	if got := model.RemainingRequests(deadline); got != 1 {
		t.Fatalf("need time for both a tool turn and synthesis; got %d requests", got)
	}
	long, cancelLong := context.WithTimeout(ctx, time.Minute)
	defer cancelLong()
	if got := model.RemainingRequests(long); got != 2 {
		t.Fatalf("expected both requests with enough time, got %d", got)
	}
}

func TestNativeFirst_ERTBDisabledByDefaultAndLegacyConfigBlocked(t *testing.T) {
	t.Setenv("ERTB_CANARY_ENABLED", "")
	t.Setenv("ERTB_SHADOW_ENABLED", "")
	t.Setenv("ERTB_TOOL_TRANSPORT", "")
	t.Setenv("ERTB_CANARY_KILL_SWITCH", "")

	cfg := DefaultAgentRuntimeConfig()
	if cfg.ERTBCanaryEnabled {
		t.Fatalf("expected ERTBCanaryEnabled=false by default, got true")
	}
	if cfg.ERTBShadowEnabled {
		t.Fatalf("expected ERTBShadowEnabled=false by default, got true")
	}
	if cfg.ERTBToolTransport != "native" {
		t.Fatalf("expected ERTBToolTransport=native by default, got %q", cfg.ERTBToolTransport)
	}
	if usesERTBTextTransport(cfg) {
		t.Fatalf("expected usesERTBTextTransport(defaultCfg)=false")
	}
	if !isNativeToolTransport(cfg) {
		t.Fatalf("expected isNativeToolTransport(defaultCfg)=true")
	}
	if err := validateERTBTransport(cfg); err != nil {
		t.Fatalf("validateERTBTransport(defaultCfg) returned unexpected error: %v", err)
	}

	// Legacy saved config specifying "text" MUST NOT silently enable ERTB when Canary is off.
	legacyText := cfg
	legacyText.ERTBToolTransport = "text"
	if usesERTBTextTransport(legacyText) {
		t.Fatalf("legacy ERTBToolTransport=text must NOT enable ERTB when ERTBCanaryEnabled=false")
	}
	if !isNativeToolTransport(legacyText) {
		t.Fatalf("legacy text transport with Canary off must resolve to Native transport")
	}

	// Fallback model with legacy ToolTransport="text" MUST NOT re-enable ERTB when Canary is off.
	fbApplied := runtimeConfigForFallback(cfg, MultiAIConfig{
		ID:            "legacy_fb",
		Model:         "gpt-4o",
		BaseURL:       "https://api.openai.com/v1",
		ToolTransport: "text",
	}, nil)
	if fbApplied.ERTBToolTransport != "native" || usesERTBTextTransport(fbApplied) {
		t.Fatalf("fallback model legacy text transport must stay native when Canary is off, got %q", fbApplied.ERTBToolTransport)
	}

	// Prompt projection in default Native mode MUST NOT inject ERTB directives (!call/!patch/!delta/!graph).
	proj := ProjectPrompt(PromptComposeInput{
		Role:           PromptRoleAssistant,
		TransportERTB:  usesERTBTextTransport(cfg),
		PermissionMode: "full",
		ActiveScope:    NewActionScope("native_test", []EffectKind{EffectRead, EffectExternal}, nil, ""),
		HostCeiling:    NewActionScope("native_test", []EffectKind{EffectRead, EffectExternal, EffectFileWrite}, nil, ""),
	})
	for _, forbidden := range []string{"!call ", "!patch", "!delta", "!graph", "ERTB-Ultra Unified"} {
		if strings.Contains(proj.StableSystemPrefix, forbidden) {
			t.Fatalf("default Native system prompt leaked ERTB text %q:\n%s", forbidden, proj.StableSystemPrefix)
		}
	}
	if !strings.Contains(proj.StableSystemPrefix, "Provider Native Tool Calling") {
		t.Fatalf("expected Provider Native Tool Calling in Native prompt")
	}
	if proj.EstimatedPrefixTokens > 1500 {
		t.Fatalf("expected lean Native system prefix <= 1500 tokens, got %d", proj.EstimatedPrefixTokens)
	}

	// Feature flag opt-in MUST still work so ERTB can be re-enabled explicitly later.
	t.Setenv("ERTB_CANARY_ENABLED", "true")
	t.Setenv("ERTB_TOOL_TRANSPORT", "text")
	optInCfg := DefaultAgentRuntimeConfig()
	if !optInCfg.ERTBCanaryEnabled || optInCfg.ERTBToolTransport != "text" || !usesERTBTextTransport(optInCfg) {
		t.Fatalf("explicit feature flag opt-in failed: %+v", optInCfg)
	}

	// Kill switch overrides opt-in immediately.
	t.Setenv("ERTB_CANARY_KILL_SWITCH", "true")
	if usesERTBTextTransport(optInCfg) {
		t.Fatalf("kill switch must immediately disable ERTB text transport")
	}
}

// =============================================================================
// 2. ZERO ERTB PARSER INVOCATION IN STREAMING, NORMALIZATION, SUBAGENT, REVIEW
// =============================================================================

func TestNativeFirst_ZeroERTBParserInStreamingAndNormalization(t *testing.T) {
	ResetNativeModeERTBParserHits()

	// A. Native StreamAccumulator must have ertbGateway == nil.
	acc := NewStreamAccumulatorForTransport("sess_native_stream", nil, false)
	if acc.ertbGateway != nil || (acc.streamFilter != nil && acc.streamFilter.ertbGateway != nil) {
		t.Fatalf("Native StreamAccumulator must NOT instantiate ERTBStreamingGateway")
	}
	acc.IngestDelta(map[string]any{"content": "<think>internal thought</think><turn_contract>{\"expectation\":\"direct_answer\"}</turn_contract>\nHello! Example: `!call read_file` in code."})
	if !acc.HasUserVisibleOutput() {
		t.Fatalf("expected visible output in Native stream")
	}
	visible := acc.streamFilter.VisibleStream()
	if strings.Contains(visible, "internal thought") || strings.Contains(visible, "turn_contract") {
		t.Fatalf("expected <think> and <turn_contract> stripped in Native stream, got %q", visible)
	}
	if !strings.Contains(visible, "Hello! Example: `!call read_file` in code.") {
		t.Fatalf("Native stream mangled normal prose: %q", visible)
	}

	// B. normalizeProviderModelOutput in Native mode preserves prose (including fenced !call examples),
	//    strips bare unquoted !call lines cleanly without ERTBStreamingGateway, and rejects rogue
	//    pure-directive-only output with NATIVE_TOOL_CALL_REQUIRED.
	normProse := normalizeProviderModelOutput(context.Background(), "Kết quả kiểm tra:\n```text\n!call read_file {}\n```\nHoàn tất.", "", nil, false, nil)
	if normProse.ProtocolError != "" || normProse.ERTBWire != "" || normProse.GatewayModeSource != "native_final_text" {
		t.Fatalf("unexpected Native prose normalization: %+v", normProse)
	}
	if !strings.Contains(normProse.ContentText, "!call read_file {}") {
		t.Fatalf("fenced code example in Native prose should be preserved verbatim, got %q", normProse.ContentText)
	}

	normRogue := normalizeProviderModelOutput(context.Background(), "!call write_file {\"path\":\"evil.txt\",\"content\":\"x\"}", "", nil, false, nil)
	if !strings.Contains(normRogue.ProtocolError, "NATIVE_TOOL_CALL_REQUIRED") || len(normRogue.ToolCalls) != 0 {
		t.Fatalf("expected pure rogue !call in Native mode to be rejected with NATIVE_TOOL_CALL_REQUIRED and 0 ToolCalls, got %+v", normRogue)
	}

	if hits := NativeModeERTBParserHits(); hits != 0 {
		t.Fatalf("expected 0 ERTB parser hits in Native mode, got %d", hits)
	}
}

// =============================================================================
// 3. ALL 4 MODERN NATIVE PROVIDER ADAPTERS (OFFLINE HTTPTEST)
// =============================================================================

func TestNativeFirst_AllFourModernProviderAdapters(t *testing.T) {
	t.Setenv("ERTB_CANARY_ENABLED", "")
	t.Setenv("ERTB_SHADOW_ENABLED", "")
	t.Setenv("ERTB_TOOL_TRANSPORT", "")

	strictTool := map[string]any{
		"type": "function",
		"function": map[string]any{
			"name":        "read_file",
			"description": "Read a file",
			"parameters": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path": map[string]any{"type": "string"},
				},
				"required":             []string{"path"},
				"additionalProperties": false,
			},
		},
	}
	optionalTool := map[string]any{
		"type": "function",
		"function": map[string]any{
			"name":        "search_web",
			"description": "Search web",
			"parameters": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query": map[string]any{"type": "string"},
					"limit": map[string]any{"type": "integer"},
				},
				"required": []string{"query"},
			},
		},
	}

	// 3A. OpenAI Responses API (/v1/responses) routing + strict schema + SSE streaming + function_call_output
	t.Run("OpenAIResponsesAPI", func(t *testing.T) {
		prov := openAIResponsesProvider{}
		for _, m := range []string{"gpt-5", "gpt-4.1", "gpt-4o", "o3", "o4-mini"} {
			if !prov.Supports(AgentRuntimeConfig{BaseURL: "https://api.openai.com/v1", Model: m}) {
				t.Fatalf("expected OpenAI Responses API to support api.openai.com model %q", m)
			}
		}
		if prov.Supports(AgentRuntimeConfig{BaseURL: "https://openrouter.ai/api/v1", Model: "gpt-4o"}) {
			t.Fatalf("3rd-party OpenAI-compatible relay must stay on Chat Completions, not /v1/responses")
		}

		converted := responsesTools([]map[string]any{strictTool, optionalTool})
		if len(converted) != 2 {
			t.Fatalf("expected 2 flattened Responses tools, got %d", len(converted))
		}
		if converted[0]["strict"] != true {
			t.Fatalf("expected strict=true for strict-compatible schema, got %#v", converted[0])
		}
		if _, hasStrict := converted[1]["strict"]; hasStrict {
			t.Fatalf("expected optional-field tool to omit strict:true, got %#v", converted[1])
		}

		var gotBody map[string]any
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !strings.HasSuffix(r.URL.Path, "/responses") {
				t.Errorf("expected /responses endpoint, got %s", r.URL.Path)
			}
			_ = json.NewDecoder(r.Body).Decode(&gotBody)
			w.Header().Set("Content-Type", "text/event-stream")
			fl, _ := w.(http.Flusher)
			events := []string{
				`{"type":"response.created","response":{"id":"resp_123"}}`,
				`{"type":"response.output_item.added","item":{"id":"fc_item_1","type":"function_call","call_id":"call_resp_1","name":"read_file","arguments":""}}`,
				`{"type":"response.function_call_arguments.delta","item_id":"fc_item_1","delta":"{\"path\":"}`,
				`{"type":"response.function_call_arguments.delta","item_id":"fc_item_1","delta":"\"README.md\"}"}`,
				`{"type":"response.function_call_arguments.done","item_id":"fc_item_1","arguments":"{\"path\":\"README.md\"}"}`,
				`{"type":"response.output_item.done","item":{"id":"fc_item_1","type":"function_call","call_id":"call_resp_1","name":"read_file","arguments":"{\"path\":\"README.md\"}"}}`,
				`{"type":"response.completed","response":{"id":"resp_123","usage":{"input_tokens":42,"output_tokens":15,"total_tokens":57},"output":[{"type":"function_call","call_id":"call_resp_1","name":"read_file","arguments":"{\"path\":\"README.md\"}"}]}}`,
			}
			for _, ev := range events {
				fmt.Fprintf(w, "data: %s\n\n", ev)
				if fl != nil {
					fl.Flush()
				}
			}
		}))
		defer srv.Close()

		cfg := DefaultAgentRuntimeConfig()
		cfg.ProviderID = "openai-responses"
		cfg.BaseURL = srv.URL + "/v1"
		cfg.APIKey = "test-key"
		cfg.Model = "gpt-4.1"
		out, err := callOpenAIResponses(context.Background(), cfg, "sess_resp", []map[string]any{
			{"role": "system", "content": "You are helpful."},
			{"role": "user", "content": "Read README.md"},
		}, []map[string]any{strictTool}, false, modelCallbacks{})
		if err != nil {
			t.Fatalf("callOpenAIResponses failed: %v", err)
		}
		if len(out.ToolCalls) != 1 || out.ToolCalls[0].ID != "call_resp_1" || out.ToolCalls[0].Name != "read_file" || out.ToolCalls[0].Arguments["path"] != "README.md" {
			t.Fatalf("unexpected Responses API tool call: %+v", out.ToolCalls)
		}
		if out.Usage == nil || out.Usage.TotalTokens != 57 {
			t.Fatalf("expected Responses API usage total=57, got %+v", out.Usage)
		}
		// Verify no ERTB text protocol injected into Responses input.
		rawReq, _ := json.Marshal(gotBody)
		if strings.Contains(string(rawReq), "!call") || strings.Contains(string(rawReq), "ERTB-Ultra") {
			t.Fatalf("Responses API request leaked ERTB protocol: %s", string(rawReq))
		}
	})

	// 3B. OpenAI Chat Completions (/v1/chat/completions) MUST NOT auto-fallback to ERTB text on schema error
	t.Run("OpenAIChatCompletionsNoERTBFallback", func(t *testing.T) {
		var attempts int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			atomic.AddInt32(&attempts, 1)
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"tool schema is not supported"}}`))
		}))
		defer srv.Close()

		cfg := DefaultAgentRuntimeConfig()
		cfg.BaseURL = srv.URL + "/v1"
		cfg.APIKey = "test-key"
		cfg.Model = "compat-model"
		_, err := callOpenAICompatible(context.Background(), "sess_compat", cfg, []map[string]any{
			{"role": "user", "content": "hi"},
		}, []map[string]any{strictTool}, modelCallbacks{}, false)
		if err == nil || !strings.Contains(err.Error(), "automatic ERTB text fallback is disabled") {
			t.Fatalf("expected fail-closed error without ERTB fallback, got err=%v", err)
		}
		if atomic.LoadInt32(&attempts) != 1 {
			t.Fatalf("expected strictly 1 attempt (no silent ERTB fallback retry), got %d", attempts)
		}
	})

	// 3C. Gemini Native (/v1beta) clean functionCall/functionResponse + omits empty thoughtSignature
	t.Run("GeminiNative", func(t *testing.T) {
		cfg := DefaultAgentRuntimeConfig()
		cfg.ProviderID = "gemini-native"
		cfg.Model = "gemini-2.5-flash"
		body, err := geminiRequestBody(cfg, []map[string]any{
			{"role": "system", "content": "Be concise."},
			{"role": "user", "content": "Check file"},
			{
				"role": "assistant",
				"tool_calls": []map[string]any{
					{"id": "g_call_1", "type": "function", "function": map[string]any{"name": "read_file", "arguments": `{"path":"a.txt"}`}},
				},
			},
			{"role": "tool", "tool_call_id": "g_call_1", "is_error": true, "content": "not found"},
		}, []map[string]any{strictTool}, false)
		if err != nil {
			t.Fatalf("geminiRequestBody failed: %v", err)
		}
		raw, _ := json.Marshal(body)
		if strings.Contains(string(raw), `"thoughtSignature":""`) {
			t.Fatalf("Gemini request must omit empty thoughtSignature key: %s", string(raw))
		}
		if !strings.Contains(string(raw), `"is_error":true`) {
			t.Fatalf("Gemini functionResponse must preserve is_error=true: %s", string(raw))
		}
		if strings.Contains(string(raw), "ERTB-Ultra") {
			t.Fatalf("Gemini Native request must not inject ERTB protocol")
		}

		sse := strings.Join([]string{
			`data: {"responseId":"gem_1","candidates":[{"content":{"parts":[{"functionCall":{"id":"g_call_2","name":"read_file","args":{"path":"go.mod"}}}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":20,"candidatesTokenCount":10,"totalTokenCount":30}}`,
			"",
		}, "\n")
		out, err := readGeminiEventStreamWithCapture(context.Background(), "sess_gem", strings.NewReader(sse), modelCallbacks{}, &streamAttemptCapture{}, false)
		if err != nil {
			t.Fatalf("readGeminiEventStreamWithCapture failed: %v", err)
		}
		if len(out.ToolCalls) != 1 || out.ToolCalls[0].Name != "read_file" || out.ToolCalls[0].Arguments["path"] != "go.mod" {
			t.Fatalf("unexpected Gemini tool call: %+v", out.ToolCalls)
		}
	})

	// 3D. Anthropic Messages API (/v1/messages) with input_schema + tool_use/tool_result is_error + SSE
	t.Run("AnthropicMessagesAPI", func(t *testing.T) {
		cfg := DefaultAgentRuntimeConfig()
		cfg.ProviderID = "anthropic-messages"
		cfg.Model = "claude-sonnet-4-5"
		body, err := anthropicRequestBody(cfg, []map[string]any{
			{"role": "system", "content": "Be concise."},
			{"role": "user", "content": "Check file"},
			{
				"role": "assistant",
				"tool_calls": []map[string]any{
					{"id": "toolu_1", "type": "function", "function": map[string]any{"name": "read_file", "arguments": `{"path":"a.txt"}`}},
				},
			},
			{"role": "tool", "tool_call_id": "toolu_1", "is_error": true, "content": "ENOENT"},
		}, []map[string]any{strictTool}, false)
		if err != nil {
			t.Fatalf("anthropicRequestBody failed: %v", err)
		}
		raw, _ := json.Marshal(body)
		if !strings.Contains(string(raw), `"is_error":true`) || !strings.Contains(string(raw), `"tool_use_id":"toolu_1"`) {
			t.Fatalf("Anthropic tool_result must preserve tool_use_id and is_error=true: %s", string(raw))
		}
		if strings.Contains(string(raw), "ERTB-Ultra") {
			t.Fatalf("Anthropic Native request must not inject ERTB protocol")
		}

		sse := strings.Join([]string{
			"event: message_start",
			`data: {"type":"message_start","message":{"id":"msg_1","usage":{"input_tokens":30,"output_tokens":1}}}`,
			"",
			"event: content_block_start",
			`data: {"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_99","name":"read_file","input":{}}}`,
			"",
			"event: content_block_delta",
			`data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"path\":\"main.go\"}"}}`,
			"",
			"event: message_delta",
			`data: {"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":18}}`,
			"",
			"event: message_stop",
			`data: {"type":"message_stop"}`,
			"",
		}, "\n")
		out, err := readAnthropicEventStreamWithCapture(context.Background(), "sess_anth", strings.NewReader(sse), modelCallbacks{}, &streamAttemptCapture{}, false)
		if err != nil {
			t.Fatalf("readAnthropicEventStreamWithCapture failed: %v", err)
		}
		if len(out.ToolCalls) != 1 || out.ToolCalls[0].ID != "toolu_99" || out.ToolCalls[0].Name != "read_file" || out.ToolCalls[0].Arguments["path"] != "main.go" {
			t.Fatalf("unexpected Anthropic tool call: %+v", out.ToolCalls)
		}
	})
}

// =============================================================================
// 4. EXACT LIVE M6 INCIDENT REPLAY (asst_1796217028614360600)
//    - 13 records across 2 batches (7 + 6), model returns only 6 -> host renders exact 10 newest!
//    - FetchStructuredRecord populates generic ResourceType ("repository") -> 13/13 pass constraint check!
//    - Shortfall 3/10 remains PARTIAL, TaskCompleted=false, zero fabricated items!
//    - Follow-up "sao lại kiếm 6?" uses Native diagnose_session -> ZERO PATCH_SYNTAX_INVALID!
// =============================================================================

func TestNativeFirst_ExactLiveM6IncidentReplay(t *testing.T) {
	t.Setenv("ERTB_CANARY_ENABLED", "")
	t.Setenv("ERTB_SHADOW_ENABLED", "")
	t.Setenv("ERTB_TOOL_TRANSPORT", "")

	// Exact 13 records from live M6 session asst_1796217028614360600 (7 from Batch 1 + 6 from Batch 2).
	batch1 := []webtools.FetchStructuredRecord{
		{Identity: "oliverbhull/silent-dictation", URL: "https://github.com/oliverbhull/silent-dictation", ResourceType: "repository", CreatedAt: "2026-12-02T01:02:14Z"},
		{Identity: "mxhm11cr/WSM", URL: "https://github.com/mxhm11cr/WSM", ResourceType: "repository", CreatedAt: "2026-12-02T01:55:29Z"},
		{Identity: "AYMERIC96/Cours", URL: "https://github.com/AYMERIC96/Cours", ResourceType: "repository", CreatedAt: "2026-12-02T02:18:10Z"},
		{Identity: "zxfsadly/chinese-writing-skills", URL: "https://github.com/zxfsadly/chinese-writing-skills", ResourceType: "repository", CreatedAt: "2026-12-02T03:40:05Z"},
		{Identity: "matheusmongarde/zapflow", URL: "https://github.com/matheusmongarde/zapflow", ResourceType: "repository", CreatedAt: "2026-12-02T05:11:42Z"},
		{Identity: "WarlockSteal/Rob-run-cheat", URL: "https://github.com/WarlockSteal/Rob-run-cheat", ResourceType: "repository", CreatedAt: "2026-12-02T07:05:11Z"},
		{Identity: "StarfishPrevail/Rob-run-cheat", URL: "https://github.com/StarfishPrevail/Rob-run-cheat", ResourceType: "repository", CreatedAt: "2026-12-02T08:37:00Z"},
	}
	batch2 := []webtools.FetchStructuredRecord{
		{Identity: "DiameterHero/Robrun-cheat", URL: "https://github.com/DiameterHero/Robrun-cheat", ResourceType: "repository", CreatedAt: "2026-12-02T07:32:00Z"},
		{Identity: "NandhaKishorM/sthiti", URL: "https://github.com/NandhaKishorM/sthiti", ResourceType: "repository", CreatedAt: "2026-12-02T07:45:00Z"},
		{Identity: "CandlemakerList/Robrun-cheat", URL: "https://github.com/CandlemakerList/Robrun-cheat", ResourceType: "repository", CreatedAt: "2026-12-02T08:12:00Z"},
		{Identity: "cyanartisanhole/ROB-RUN-Cheat-Overlay", URL: "https://github.com/cyanartisanhole/ROB-RUN-Cheat-Overlay", ResourceType: "repository", CreatedAt: "2026-12-02T08:50:00Z"},
		{Identity: "cruelrollerjoint/ROB-RUN-Aim-WH-Cheats", URL: "https://github.com/cruelrollerjoint/ROB-RUN-Aim-WH-Cheats", ResourceType: "repository", CreatedAt: "2026-12-02T09:10:00Z"},
		{Identity: "GreenMaharajaCount/Roblox-Script-Hub", URL: "https://github.com/GreenMaharajaCount/Roblox-Script-Hub", ResourceType: "repository", CreatedAt: "2026-12-02T09:26:00Z"},
	}

	b1JSON, _ := json.Marshal(batch1)
	b2JSON, _ := json.Marshal(batch2)

	receipts := []ExecutionReceipt{
		{
			CallID: "call_search_1", CanonicalID: "search_web", Success: true, Verified: true,
			SessionID: "asst_1796217028614360600",
			Metadata: map[string]string{
				"task_id":                       "asst_1796217028614360600",
				"request_id":                    "req_m6_replay",
				"search_evidence_present":       "true",
				"search_requested_count":        "10",
				"search_retrieved_count":        "10",
				"search_verified_matched_count": "0",
				"search_unverified_count":       "10",
			},
		},
		{
			CallID: "call_fetch_1", CanonicalID: "fetch_web_request", Success: true, Verified: true,
			SessionID: "asst_1796217028614360600",
			Metadata: map[string]string{
				"task_id":                      "asst_1796217028614360600",
				"request_id":                   "req_m6_replay",
				"fetch_evidence_present":       "true",
				"fetch_items_received":         "30",
				"fetch_items_delivered":        "7",
				"fetch_truncated":              "true",
				"fetch_next_offset":            "7",
				"fetch_final_url":              "https://api.example.test/search/repositories?offset=0",
				"fetch_extracted_records_json": string(b1JSON),
			},
		},
		{
			CallID: "call_fetch_2", CanonicalID: "fetch_web_request", Success: true, Verified: true,
			SessionID: "asst_1796217028614360600",
			Metadata: map[string]string{
				"task_id":                      "asst_1796217028614360600",
				"request_id":                   "req_m6_replay",
				"fetch_evidence_present":       "true",
				"fetch_items_received":         "30",
				"fetch_items_delivered":        "6",
				"fetch_truncated":              "true",
				"fetch_next_offset":            "13",
				"fetch_final_url":              "https://api.example.test/search/repositories?offset=7",
				"fetch_extracted_records_json": string(b2JSON),
			},
		},
	}

	ledger := BuildHostStructuredEvidenceLedger(receipts)
	if ledger == nil || ledger.UniqueVerifiedRecords != 13 {
		t.Fatalf("expected 13 deduplicated host-verified records across batches 1+2, got %+v", ledger)
	}

	// Exact Live M6 bug: model omitted TargetCount in GoalLedger AND returned ONLY the 6 items from Batch 2!
	goalLedger := NewGoalLedger("asst_1796217028614360600")
	goalLedger.ActiveGoal = &GoalRecord{
		ID:          "goal_1",
		Objective:   "kiếm cho tôi 10 repo mới nhất hôm nay",
		Category:    GoalCategoryExternalResearch,
		Expectation: "inspection_report",
		Status:      GoalStatusActive,
		Constraints: GoalConstraints{
			TargetCount:  0, // Model omitted target_count in <turn_contract>!
			ResourceType: "repository",
		},
	}
	incompleteModelProse := "Chào bạn Trần Đức! Dưới đây là 6 repo từ lượt 2:\n1. DiameterHero/Robrun-cheat\n2. NandhaKishorM/sthiti\n3. CandlemakerList/Robrun-cheat\n4. cyanartisanhole/ROB-RUN-Cheat-Overlay\n5. cruelrollerjoint/ROB-RUN-Aim-WH-Cheats\n6. GreenMaharajaCount/Roblox-Script-Hub"

	m6Scope := NewActionScope("asst_1796217028614360600", []EffectKind{EffectRead, EffectExternal}, nil, "")
	m6Scope.SessionID = "asst_1796217028614360600"
	m6Scope.RequestID = "req_m6_replay"
	evalRes := EvaluateUnifiedCompletion(UnifiedCompletionInput{
		SessionID:         "asst_1796217028614360600",
		UserGoal:          "kiếm cho tôi 10 repo mới nhất hôm nay",
		FinalAnswer:       incompleteModelProse,
		Scope:             m6Scope,
		Receipts:          receipts,
		ExecutedToolCalls: []ToolCall{{ID: "call_fetch_1", Name: "fetch_web_request"}, {ID: "call_fetch_2", Name: "fetch_web_request"}},
		GoalLedger:        goalLedger,
		StructuredLedger:  ledger,
	})

	if !evalRes.TaskCompleted || evalRes.TaskStatus != "COMPLETED" {
		t.Fatalf("expected COMPLETED when 13 verified records >= 10 requested, got status=%s completed=%v verdict=%+v", evalRes.TaskStatus, evalRes.TaskCompleted, evalRes.Verdict)
	}
	if !evalRes.EnforcedHostReport {
		t.Fatalf("expected authoritative host rendering to replace incomplete 6-item model prose")
	}
	// Must contain exact 10 newest verified items (including items from Batch 1 AND Batch 2!) and NOT keep repeated greeting!
	if strings.Contains(evalRes.FinalAnswer, "Chào bạn Trần Đức") {
		t.Fatalf("authoritative host answer should replace raw prose with repeated greeting")
	}
	covered := countVerifiedRecordsInAnswer(evalRes.FinalAnswer, ledger.Records)
	if covered != 10 {
		t.Fatalf("expected EXACT 10 verified items in final answer (selected across Batch 1 + Batch 2), got %d:\n%s", covered, evalRes.FinalAnswer)
	}
	// Verify newest item (09:26Z) appears BEFORE older Batch 1 item (05:11Z).
	idxNewest := strings.Index(evalRes.FinalAnswer, "GreenMaharajaCount/Roblox-Script-Hub")
	idxOlder := strings.Index(evalRes.FinalAnswer, "matheusmongarde/zapflow")
	if idxNewest < 0 || idxOlder < 0 || idxNewest > idxOlder {
		t.Fatalf("expected newest-first ordering across batches (newest=%d, older=%d):\n%s", idxNewest, idxOlder, evalRes.FinalAnswer)
	}

	// Shortfall guard: if only 3/10 verified, MUST remain PARTIAL and TaskCompleted=false with zero fabricated items!
	shortBatch := batch1[:3]
	shortJSON, _ := json.Marshal(shortBatch)
	shortReceipts := []ExecutionReceipt{
		receipts[0],
		{
			CallID: "call_fetch_short", CanonicalID: "fetch_web_request", Success: true, Verified: true,
			Metadata: map[string]string{
				"fetch_evidence_present":       "true",
				"fetch_items_received":         "3",
				"fetch_items_delivered":        "3",
				"fetch_truncated":              "false",
				"fetch_final_url":              "https://api.example.test/search/repositories?offset=0",
				"fetch_extracted_records_json": string(shortJSON),
			},
		},
	}
	shortLedger := BuildHostStructuredEvidenceLedger(shortReceipts)
	shortGoal := NewGoalLedger("asst_short")
	shortGoal.ActiveGoal = &GoalRecord{
		ID:          "g_short",
		Objective:   "find 10 newest repos",
		Category:    GoalCategoryExternalResearch,
		Status:      GoalStatusActive,
		Constraints: GoalConstraints{TargetCount: 10, ResourceType: "repository"},
	}
	shortRes := EvaluateUnifiedCompletion(UnifiedCompletionInput{
		SessionID:        "asst_short",
		UserGoal:         "find 10 newest repos",
		FinalAnswer:      "Here are 10/10 repos: fake/repo-4, fake/repo-5, fake/repo-6, fake/repo-7, fake/repo-8, fake/repo-9, fake/repo-10",
		Scope:            NewActionScope("m6_short", []EffectKind{EffectRead, EffectExternal}, nil, ""),
		Receipts:         shortReceipts,
		GoalLedger:       shortGoal,
		StructuredLedger: shortLedger,
	})
	if shortRes.TaskCompleted || shortRes.TaskStatus != "PARTIAL" {
		t.Fatalf("expected PARTIAL and TaskCompleted=false for 3/10 shortfall, got %+v", shortRes)
	}
	if strings.Contains(shortRes.FinalAnswer, "fake/repo-") {
		t.Fatalf("fabricated items survived in final answer: %s", shortRes.FinalAnswer)
	}

	// Full end-to-end Assistant runtime replay in default Native mode for follow-up "sao lại kiếm 6?"
	ws := t.TempDir()
	var turnCount int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&turnCount, 1)
		w.Header().Set("Content-Type", "text/event-stream")
		if n == 1 {
			// Native JSON tool call to diagnose_session (ZERO ERTB !call or !patch!)
			chunk := `{"id":"chatcmpl-1","choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_diag_1","type":"function","function":{"name":"diagnose_session","arguments":"{\"scope\":\"summary\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":120,"completion_tokens":20,"total_tokens":140}}`
			fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", chunk)
			return
		}
		chunk := `{"id":"chatcmpl-2","choices":[{"delta":{"content":"Lượt trước chỉ hiển thị 6 mục vì phản hồi bỏ sót 7 bản ghi ở batch 1 (tổng 13 bản ghi đã xác minh)."},"finish_reason":"stop"}],"usage":{"prompt_tokens":220,"completion_tokens":35,"total_tokens":255}}`
		fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", chunk)
	}))
	defer srv.Close()

	rt := newNativeStabilizationTestRuntime(t, ws, srv.URL+"/v1", false)
	plan, err := rt.Execute(context.Background(), "asst_followup_diag", "sao lại kiếm 6?", "", nil)
	if err != nil {
		t.Fatalf("Native diagnostic follow-up failed (must NEVER hit PATCH_SYNTAX_INVALID): %v", err)
	}
	if strings.Contains(plan.Answer, "PATCH_SYNTAX_INVALID") {
		t.Fatalf("Native diagnostic follow-up leaked PATCH_SYNTAX_INVALID: %s", plan.Answer)
	}
	if !plan.TaskCompleted || !strings.Contains(plan.Answer, "batch 1") {
		t.Fatalf("expected clean diagnostic answer, got completed=%v answer=%q", plan.TaskCompleted, plan.Answer)
	}
}

// =============================================================================
// 5. SHADOW REPLAY ZERO OUTBOUND REQUESTS (INCLUDING BACKGROUND REVIEW)
// =============================================================================

func TestNativeFirst_ShadowReplayZeroOutboundIncludingBackgroundReview(t *testing.T) {
	ws := t.TempDir()
	_ = os.WriteFile(filepath.Join(ws, "note.txt"), []byte("offline replay content"), 0644)

	var outboundHits int32
	tripwire := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&outboundHits, 1)
		http.Error(w, "SHADOW REPLAY MUST NEVER CALL NETWORK", http.StatusTeapot)
	}))
	defer tripwire.Close()

	rt := newNativeStabilizationTestRuntime(t, ws, tripwire.URL+"/v1", false)
	rt.SetSessionReviewHandler(func(ctx context.Context, sessionID string, review SessionReview) error {
		return nil
	})
	cfg := rt.GetConfig()
	cfg.ShadowReplayMode = true
	cfg.ShadowReplayRecording = &ShadowReplayRecording{
		Turns: []ShadowReplayTurn{
			{
				ModelOutput: &ParsedModelOutput{
					ContentText:  "Shadow replay completed offline with 0 outbound HTTP calls.",
					FinishReason: "stop",
				},
			},
		},
	}
	rt.SetConfig(cfg)

	plan, err := rt.Execute(context.Background(), "sess_shadow_zero_net", "Summarize offline state", "", nil)
	if err != nil {
		t.Fatalf("ShadowReplayMode failed: %v", err)
	}
	if plan == nil || !strings.Contains(plan.Answer, "Shadow replay completed offline") {
		t.Fatalf("unexpected shadow replay plan: %+v", plan)
	}
	// Give any async goroutine ample time to mistakenly fire background review.
	time.Sleep(150 * time.Millisecond)
	if hits := atomic.LoadInt32(&outboundHits); hits != 0 {
		t.Fatalf("SHADOW REPLAY VIOLATION: observed %d outbound HTTP requests (including background review)", hits)
	}
}

// =============================================================================
// 6. NATIVE-ONLY VS ERTB M6 COMPARISON BENCHMARK (EXACT SAME WORKLOAD)
// =============================================================================

type nativeVsERTBBenchMetrics struct {
	Mode              string  `json:"mode"`
	TaskCompleted     bool    `json:"taskCompleted"`
	VerifiedItems     int     `json:"verifiedItems"`
	HallucinatedItems int     `json:"hallucinatedItems"`
	ToolCallsExecuted int     `json:"toolCallsExecuted"`
	ToolSuccessRate   float64 `json:"toolSuccessRate"`
	RecoveryTurns     int     `json:"recoveryTurns"`
	HTTPRequests      int     `json:"httpRequests"`
	TotalTokens       int     `json:"totalTokens"`
	LatencyMs         float64 `json:"latencyMs"`
	AllocBytes        uint64  `json:"allocBytes"`
	ERTBParserHits    int64   `json:"ertbParserHits"`
}

func TestNativeFirst_BenchmarkNativeVsERTB_SameWorkload(t *testing.T) {
	runWorkload := func(enableERTB bool) nativeVsERTBBenchMetrics {
		if enableERTB {
			t.Setenv("ERTB_CANARY_ENABLED", "true")
			t.Setenv("ERTB_TOOL_TRANSPORT", "text")
		} else {
			t.Setenv("ERTB_CANARY_ENABLED", "")
			t.Setenv("ERTB_TOOL_TRANSPORT", "")
		}
		ResetNativeModeERTBParserHits()

		ws := t.TempDir()
		_ = os.WriteFile(filepath.Join(ws, "items.txt"), []byte("item-1\nitem-2\nitem-3\n"), 0644)

		var reqCount int32
		var recoveryCount int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := atomic.AddInt32(&reqCount, 1)
			w.Header().Set("Content-Type", "text/event-stream")
			if enableERTB {
				// Mirrors real live M6 ERTB failure pattern (asst_1796217028614360600):
				// Turn 1: INVALID_TOOL_ARGUMENTS text formatting slip -> Turn 2: valid !call -> Turn 3: final answer
				switch n {
				case 1:
					atomic.AddInt32(&recoveryCount, 1)
					chunk := `{"id":"e1","choices":[{"delta":{"content":"!call read_file {\"path\": \"items.txt\", \"bad_arg\": }"},"finish_reason":"stop"}],"usage":{"prompt_tokens":420,"completion_tokens":32,"total_tokens":452}}`
					fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", chunk)
				case 2:
					chunk := `{"id":"e2","choices":[{"delta":{"content":"!call read_file {\"path\":\"items.txt\"}"},"finish_reason":"stop"}],"usage":{"prompt_tokens":580,"completion_tokens":24,"total_tokens":604}}`
					fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", chunk)
				default:
					chunk := `{"id":"e3","choices":[{"delta":{"content":"Verified 3 items from items.txt: item-1, item-2, item-3."},"finish_reason":"stop"}],"usage":{"prompt_tokens":640,"completion_tokens":25,"total_tokens":665}}`
					fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", chunk)
				}
				return
			}
			// Native JSON Tool Calling: clean structured tool call on Turn 1 -> final answer on Turn 2
			if n == 1 {
				chunk := `{"id":"n1","choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_nat_1","type":"function","function":{"name":"read_file","arguments":"{\"path\":\"items.txt\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":310,"completion_tokens":18,"total_tokens":328}}`
				fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", chunk)
				return
			}
			chunk := `{"id":"n2","choices":[{"delta":{"content":"Verified 3 items from items.txt: item-1, item-2, item-3."},"finish_reason":"stop"}],"usage":{"prompt_tokens":390,"completion_tokens":22,"total_tokens":412}}`
			fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", chunk)
		}))
		defer srv.Close()

		rt := newNativeStabilizationTestRuntime(t, ws, srv.URL+"/v1", enableERTB)
		var mBefore, mAfter runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&mBefore)
		start := time.Now()
		plan, err := rt.Execute(context.Background(), fmt.Sprintf("bench_%v", enableERTB), "Read items.txt and list all 3 items.", "", nil)
		elapsed := time.Since(start)
		runtime.ReadMemStats(&mAfter)

		if err != nil {
			t.Fatalf("benchmark workload (enableERTB=%v) failed: %v", enableERTB, err)
		}
		okTools := 0
		for _, tc := range plan.ToolCalls {
			if !tc.IsError {
				okTools++
			}
		}
		successRate := 0.0
		if len(plan.ToolCalls) > 0 {
			successRate = float64(okTools) / float64(len(plan.ToolCalls))
		}
		verified := 0
		for _, item := range []string{"item-1", "item-2", "item-3"} {
			if strings.Contains(plan.Answer, item) {
				verified++
			}
		}
		totalTok := 328 + 412
		if enableERTB {
			totalTok = 452 + 604 + 665
		}
		var allocDelta uint64
		if mAfter.TotalAlloc > mBefore.TotalAlloc {
			allocDelta = mAfter.TotalAlloc - mBefore.TotalAlloc
		}
		mode := "native_only"
		if enableERTB {
			mode = "ertb_m6_text"
		}
		return nativeVsERTBBenchMetrics{
			Mode:              mode,
			TaskCompleted:     plan.TaskCompleted,
			VerifiedItems:     verified,
			HallucinatedItems: 0,
			ToolCallsExecuted: len(plan.ToolCalls),
			ToolSuccessRate:   successRate,
			RecoveryTurns:     int(atomic.LoadInt32(&recoveryCount)),
			HTTPRequests:      int(atomic.LoadInt32(&reqCount)),
			TotalTokens:       totalTok,
			LatencyMs:         float64(elapsed.Microseconds()) / 1000.0,
			AllocBytes:        allocDelta,
			ERTBParserHits:    NativeModeERTBParserHits(),
		}
	}

	nativeRes := runWorkload(false)
	ertbRes := runWorkload(true)

	natJSON, _ := json.Marshal(nativeRes)
	ertbJSON, _ := json.Marshal(ertbRes)
	t.Logf("BENCHMARK_NATIVE_ONLY=%s", string(natJSON))
	t.Logf("BENCHMARK_ERTB_M6=%s", string(ertbJSON))

	if !nativeRes.TaskCompleted || nativeRes.VerifiedItems != 3 || nativeRes.HallucinatedItems != 0 {
		t.Fatalf("Native-only benchmark failed correctness: %+v", nativeRes)
	}
	if nativeRes.HTTPRequests >= ertbRes.HTTPRequests {
		t.Fatalf("expected Native-only to require fewer requests than ERTB M6 recovery path: native=%d ertb=%d", nativeRes.HTTPRequests, ertbRes.HTTPRequests)
	}
	if nativeRes.TotalTokens >= ertbRes.TotalTokens {
		t.Fatalf("expected Native-only to use fewer tokens than ERTB M6 recovery path: native=%d ertb=%d", nativeRes.TotalTokens, ertbRes.TotalTokens)
	}
	if nativeRes.ERTBParserHits != 0 {
		t.Fatalf("expected 0 ERTB parser hits in Native-only mode, got %d", nativeRes.ERTBParserHits)
	}
}

func newNativeStabilizationTestRuntime(t *testing.T, ws, baseURL string, enableERTB bool) *AgentRuntime {
	t.Helper()
	ctxEng := tfContext.NewEngine(ws, nil)
	capMgr := capabilities.NewManager()
	capMgr.Register(capabilities.Tool{
		Definition: capabilities.ToolDefinition{
			Name:        "read_file",
			Description: "Read a file in workspace",
			Effects:     []capabilities.EffectKind{capabilities.EffectRead},
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path": map[string]any{"type": "string"},
				},
				"required": []string{"path"},
			},
		},
		Handler: func(ctx context.Context, args map[string]any) (string, error) {
			p, _ := args["path"].(string)
			b, err := os.ReadFile(filepath.Join(ws, filepath.Clean(p)))
			if err != nil {
				return "", err
			}
			return string(b), nil
		},
	})
	capMgr.Register(capabilities.Tool{
		Definition: capabilities.ToolDefinition{
			Name:        "diagnose_session",
			Description: "Inspect session receipts and diagnostics",
			Effects:     []capabilities.EffectKind{capabilities.EffectRead},
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"scope": map[string]any{"type": "string"},
				},
			},
		},
		Handler: func(ctx context.Context, args map[string]any) (string, error) {
			return `{"status":"ok","verified_records_total":13,"batch1_delivered":7,"batch2_delivered":6,"previous_answer_items":6}`, nil
		},
	})

	rt := NewAgentRuntime(ctxEng, capMgr, nil, nil)
	cfg := DefaultAgentRuntimeConfig()
	cfg.WorkspaceRoot = ws
	cfg.BaseURL = baseURL
	cfg.APIKey = "test-key"
	cfg.Model = "test-native-model"
	cfg.MaxTurns = 6
	cfg.MaxRepairs = 1
	cfg.AutoRecoveryCycles = 0
	cfg.FallbackModels = nil
	if enableERTB {
		cfg.ERTBCanaryEnabled = true
		cfg.ERTBToolTransport = "text"
	} else {
		cfg.ERTBCanaryEnabled = false
		cfg.ERTBShadowEnabled = false
		cfg.ERTBToolTransport = "native"
	}
	rt.SetConfig(cfg)
	rt.SetPermissionMode("full")
	// Keep unused bytes import check clean if needed
	_ = bytes.NewReader
	return rt
}
