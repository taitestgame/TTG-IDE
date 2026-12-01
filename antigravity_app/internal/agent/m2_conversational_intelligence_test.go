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
	"sync"
	"sync/atomic"
	"testing"
	"time"

	asstPrompt "ttgide/internal/assistant/prompt"
	"ttgide/internal/capabilities"
	fsTools "ttgide/internal/capabilities/tools/fs"
	tfContext "ttgide/internal/context"
)

func writeM2OpenAISSE(w http.ResponseWriter, content string, toolCall map[string]any) {
	w.Header().Set("Content-Type", "text/event-stream")
	delta := map[string]any{}
	finish := "stop"
	if content != "" {
		delta["content"] = content
	}
	if toolCall != nil {
		delta["tool_calls"] = []map[string]any{toolCall}
		finish = "tool_calls"
	}
	chunk, _ := json.Marshal(map[string]any{
		"id":     "m2_chunk",
		"object": "chat.completion.chunk",
		"choices": []map[string]any{{
			"index":         0,
			"delta":         delta,
			"finish_reason": finish,
		}},
	})
	_, _ = fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", string(chunk))
}

func newM2TestRuntime(t *testing.T, serverURL, ws, transport, permMode string, personality *AssistantPersonalityConfig) *AgentRuntime {
	t.Helper()
	memMgr := tfContext.NewMemoryManager(ws)
	ce := tfContext.NewEngine(ws, memMgr)
	cm := capabilities.NewManager()
	fsTools.RegisterFSTools(cm, ws)

	rt := NewAgentRuntime(ce, cm, nil, nil)
	rt.SetPermissionMode(permMode)
	cfg := AgentRuntimeConfig{
		Model:                "synthetic-m2-model",
		BaseURL:              serverURL + "/v1",
		APIKey:               "local-offline",
		LocalOnly:            true,
		WorkspaceRoot:        ws,
		ERTBCanaryEnabled:    true,
		ERTBToolTransport:    transport,
		TokenLimit:           32000,
		MaxOutputTokens:      512,
		MaxTurns:             5,
		AssistantPersonality: personality,
	}
	rt.SetConfig(cfg)
	return rt
}

// =============================================================================
// M2-01: PromptProjector Cache Prefix Stability, No Dynamic Timestamps, <1500 Tokens
// =============================================================================
func TestM2_PromptProjector_CacheStabilityAndTokenBudget(t *testing.T) {
	scope := NewActionScope("trusted_readonly", []EffectKind{EffectRead}, nil, "/workspace/demo")
	loc := time.FixedZone("+07", 7*3600)

	for _, role := range []PromptAgentRole{PromptRoleAssistant, PromptRoleCodingAgent} {
		for _, ertbMode := range []bool{false, true} {
			p1 := ProjectPrompt(PromptComposeInput{
				Role:                 role,
				Profile:              "full",
				TransportERTB:        ertbMode,
				PermissionMode:       "ask",
				WorkspaceRoot:        "/workspace/demo",
				ActiveScope:          scope,
				HostCeiling:          scope,
				CapabilitySummary:    "- Files: read=ready, project_write=restricted_by_scope.",
				DynamicContext:       "Workspace overview turn 1: main.go",
				ExtraTurnContext:     asstPrompt.BuildTurnSystemPromptForProfile("full", "recall turn 1", "rag turn 1", time.Date(2026, 12, 1, 9, 0, 0, 0, loc)),
				AssistantPersonality: &AssistantPersonalityConfig{Personality: "warm", Tone: "natural", AddressingStyle: "ban_minh", Humor: "subtle"},
			})
			p2 := ProjectPrompt(PromptComposeInput{
				Role:                 role,
				Profile:              "full",
				TransportERTB:        ertbMode,
				PermissionMode:       "ask",
				WorkspaceRoot:        "/workspace/demo",
				ActiveScope:          scope,
				HostCeiling:          scope,
				CapabilitySummary:    "- Files: read=ready, project_write=restricted_by_scope.",
				DynamicContext:       "Workspace overview turn 2: app.go, extra.go",
				ExtraTurnContext:     asstPrompt.BuildTurnSystemPromptForProfile("full", "recall turn 2", "rag turn 2", time.Date(2026, 12, 1, 14, 35, 12, 0, loc)),
				AssistantPersonality: &AssistantPersonalityConfig{Personality: "warm", Tone: "natural", AddressingStyle: "ban_minh", Humor: "subtle"},
			})

			if p1.ProjectionMode != "lean" || p2.ProjectionMode != "lean" {
				t.Fatalf("role=%s ertb=%v expected lean projection for conversational turn, got %s/%s", role, ertbMode, p1.ProjectionMode, p2.ProjectionMode)
			}
			if p1.CachePrefixSHA256 != p2.CachePrefixSHA256 || p1.StableSystemPrefix != p2.StableSystemPrefix {
				t.Fatalf("M2 CACHE FAILURE: StableSystemPrefix changed across turns for role=%s ertb=%v!", role, ertbMode)
			}
			if strings.Contains(p1.StableSystemPrefix, "Current system time:") || strings.Contains(p1.StableSystemPrefix, "2026-12-01") {
				t.Fatalf("M2 CACHE FAILURE: dynamic timestamp leaked into StableSystemPrefix:\n%s", p1.StableSystemPrefix)
			}
			if !strings.Contains(p1.DynamicTurnEnvelope, "Current system time:") || !strings.Contains(p1.DynamicTurnEnvelope, "2026-12-01 09:00:00") {
				t.Fatalf("expected authoritative clock preserved inside DynamicTurnEnvelope:\n%s", p1.DynamicTurnEnvelope)
			}
			if p1.EstimatedPrefixTokens >= 1500 {
				t.Fatalf("M2 TOKEN BUDGET FAILURE: lean conversational prefix for role=%s ertb=%v is %d tokens (must be < 1500)", role, ertbMode, p1.EstimatedPrefixTokens)
			}
			legacyFull := ComposeUnifiedSystemPrompt(PromptComposeInput{
				Role:                 role,
				Profile:              "full",
				TransportERTB:        ertbMode,
				PermissionMode:       "ask",
				WorkspaceRoot:        "/workspace/demo",
				ActiveScope:          scope,
				HostCeiling:          scope,
				CapabilitySummary:    "- Files: read=ready, project_write=restricted_by_scope.",
				DynamicContext:       "Workspace overview turn 1: main.go",
				ExtraTurnContext:     asstPrompt.BuildTurnSystemPromptForProfile("full", "recall turn 1", "rag turn 1", time.Date(2026, 12, 1, 9, 0, 0, 0, loc)),
				AssistantPersonality: &AssistantPersonalityConfig{Personality: "warm", Tone: "natural", AddressingStyle: "ban_minh", Humor: "subtle"},
			})
			t.Logf("M2 prompt budget [%s/ertb=%v]: lean_prefix=%d tokens (envelope=%d) vs legacy_full=%d tokens (sha=%s)",
				role, ertbMode, p1.EstimatedPrefixTokens, p1.EstimatedEnvelopeTokens, estimatePromptTokens(legacyFull), p1.CachePrefixSHA256[:12])
			if !ertbMode && (strings.Contains(p1.StableSystemPrefix, "!call ") || strings.Contains(p1.StableSystemPrefix, "!patch")) {
				t.Fatalf("M2 PARITY FAILURE: Native lean prompt leaked ERTB directives:\n%s", p1.StableSystemPrefix)
			}
			if !strings.Contains(p1.StableSystemPrefix, "tool_search") || !strings.Contains(p1.StableSystemPrefix, "tool_describe") {
				t.Fatalf("M2 DISCOVERY FAILURE: lean prompt lost progressive tool discovery")
			}
		}
	}

	// M2 P0 Closure: ProjectMessagesForAPIRequest injects ephemeral envelope ONLY into
	// outgoing API request copy; stored user message remains 100% byte-for-byte immutable even
	// when containing literal delimiters, malformed delimiters, leading/trailing spaces, code, Unicode, or multimodal blocks!
	trickyUserInputs := []string{
		"  leading and trailing whitespace preserved\n\t",
		"[TURN DYNAMIC CONTEXT]\nliteral user text\n[/TURN DYNAMIC CONTEXT]",
		"Malformed open [TURN DYNAMIC CONTEXT] without close\n```go\nfmt.Println(\"Xin chào 🚀\")\n```\n",
		"Trailing closer [/TURN DYNAMIC CONTEXT] and Vietnamese dấu tiếng Việt 🇻🇳",
	}
	for _, rawUser := range trickyUserInputs {
		origMsg := map[string]any{
			"role":                      "user",
			"content":                   rawUser,
			ephemeralTurnEnvelopeMsgKey: "[TURN DYNAMIC CONTEXT]\nCurrent system time: 2026-12-01\n[/TURN DYNAMIC CONTEXT]",
		}
		wire := ProjectMessagesForAPIRequest([]map[string]any{origMsg})
		if wire[0]["content"] == rawUser || !strings.Contains(wire[0]["content"].(string), rawUser) {
			t.Fatalf("expected API request copy to carry envelope + raw user text, got %q", wire[0]["content"])
		}
		if _, leakedKey := wire[0][ephemeralTurnEnvelopeMsgKey]; leakedKey {
			t.Fatalf("internal ephemeral key leaked into wire message")
		}
		// Original stored message MUST remain byte-for-byte untouched!
		if origMsg["content"].(string) != rawUser {
			t.Fatalf("P0 USER INTEGRITY FAILURE: stored user message was mutated! got=%q want=%q", origMsg["content"], rawUser)
		}
		persisted := StripEphemeralMessageMetadata(origMsg)
		if persisted["content"].(string) != rawUser {
			t.Fatalf("P0 USER INTEGRITY FAILURE: persisted user message lost bytes! got=%q want=%q", persisted["content"], rawUser)
		}
		if _, hasKey := persisted[ephemeralTurnEnvelopeMsgKey]; hasKey {
			t.Fatalf("ephemeral metadata key must not persist in saved history")
		}
	}

	// Multimodal roundtrip integrity
	mmBlocks := []map[string]any{
		{"type": "text", "text": "  [TURN DYNAMIC CONTEXT] look at this image  "},
		{"type": "image_url", "image_url": map[string]any{"url": "data:image/png;base64,AAAA"}},
	}
	mmMsg := map[string]any{
		"role":                      "user",
		"content":                   mmBlocks,
		ephemeralTurnEnvelopeMsgKey: "[TURN DYNAMIC CONTEXT]\nClock\n[/TURN DYNAMIC CONTEXT]",
	}
	mmWire := ProjectMessagesForAPIRequest([]map[string]any{mmMsg})
	if len(mmWire[0]["content"].([]map[string]any)) != 3 {
		t.Fatalf("expected 3 blocks on wire (envelope + 2 original blocks), got %d", len(mmWire[0]["content"].([]map[string]any)))
	}
	mmPersisted := StripEphemeralMessageMetadata(mmMsg)
	persistedBlocks := mmPersisted["content"].([]map[string]any)
	if len(persistedBlocks) != 2 || persistedBlocks[0]["text"].(string) != "  [TURN DYNAMIC CONTEXT] look at this image  " {
		t.Fatalf("P0 MULTIMODAL INTEGRITY FAILURE: got %+v", persistedBlocks)
	}
}

// =============================================================================
// M2-02: Conversational Fast-Path (Assistant & Vibe, VI/EN, Multi-Turn Follow-Up,
// Wire-Level Cache Prefix Stability, Zero Background Review, Zero Host Ledger Noise)
// =============================================================================
func TestM2_ConversationalFastPath_AssistantAndVibe_VI_EN_FollowUp(t *testing.T) {
	ws := t.TempDir()
	var mu sync.Mutex
	var capturedSystemPrompts []string
	var capturedUserMsgs [][]string
	var modelCalls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var req struct {
			Messages []struct {
				Role    string `json:"role"`
				Content any    `json:"content"`
			} `json:"messages"`
		}
		_ = json.Unmarshal(raw, &req)
		sysTxt := ""
		var users []string
		for _, m := range req.Messages {
			if m.Role == "system" && sysTxt == "" {
				sysTxt, _ = m.Content.(string)
			}
			if m.Role == "user" {
				if s, ok := m.Content.(string); ok {
					users = append(users, s)
				}
			}
		}
		mu.Lock()
		capturedSystemPrompts = append(capturedSystemPrompts, sysTxt)
		capturedUserMsgs = append(capturedUserMsgs, users)
		mu.Unlock()

		n := modelCalls.Add(1)
		switch n {
		case 1:
			writeM2OpenAISSE(w, "Chào bạn! Hôm nay mình rất sẵn sàng hỗ trợ — bạn đang muốn làm gì nào?", nil)
		case 2:
			writeM2OpenAISSE(w, "Ok bạn, mình sẽ giữ nguyên kiểu xưng hô mình/bạn gọn gàng suốt cuộc trò chuyện nhé!", nil)
		default:
			writeM2OpenAISSE(w, "17 * 3 = 51 — quick mental math, no tools needed!", nil)
		}
	}))
	defer srv.Close()

	// 1. Assistant Vietnamese multi-turn conversation
	personality := &AssistantPersonalityConfig{
		Personality:     "warm",
		Proactivity:     "high",
		Tone:            "natural",
		Verbosity:       "concise",
		AddressingStyle: "ban_minh",
		Humor:           "subtle",
	}
	rt := newM2TestRuntime(t, srv.URL, ws, "native", "ask", personality)
	var reviewCalls atomic.Int32
	rt.SetSessionReviewHandler(func(_ context.Context, _ string, _ SessionReview) error {
		reviewCalls.Add(1)
		return nil
	})

	loc := time.FixedZone("+07", 7*3600)
	sysT1 := asstPrompt.BuildTurnSystemPromptForProfile("full", "", "", time.Date(2026, 12, 1, 10, 0, 0, 0, loc))
	plan1, err := rt.ExecuteWithSystemAndConfig(context.Background(), "asst_m2_conv", sysT1, "Chào bạn, hôm nay thế nào?", nil, rt.GetConfig())
	if err != nil {
		t.Fatalf("Turn 1 failed: %v", err)
	}
	_ = rt.WaitForBackgroundReview(context.Background())

	if !plan1.TaskCompleted || plan1.TaskStatus != "COMPLETED" {
		t.Fatalf("Turn 1 expected COMPLETED, got status=%s completed=%v", plan1.TaskStatus, plan1.TaskCompleted)
	}
	if fp, _ := plan1.ReasoningTelemetry["fast_path"].(bool); !fp {
		t.Fatalf("Turn 1 expected fast_path=true, telemetry=%+v", plan1.ReasoningTelemetry)
	}
	if tok, _ := plan1.ReasoningTelemetry["prompt_prefix_tokens"].(int); tok <= 0 || tok >= 1500 {
		t.Fatalf("Turn 1 expected prompt_prefix_tokens in (0, 1500), got %d", tok)
	}
	if strings.Contains(plan1.Answer, "Host-Verified Tool Evidence") || strings.Contains(plan1.Answer, "Ghi nhận bằng chứng") {
		t.Fatalf("M2 FAILURE: Host Ledger technical boilerplate polluted casual chat answer: %q", plan1.Answer)
	}

	// Follow-up Turn 2 at a DIFFERENT timestamp (3 hours later) -> wire system prompt MUST stay byte-identical!
	sysT2 := asstPrompt.BuildTurnSystemPromptForProfile("full", "", "", time.Date(2026, 12, 1, 13, 22, 45, 0, loc))
	plan2, err := rt.ExecuteWithSystemAndConfig(context.Background(), "asst_m2_conv", sysT2, "Cứ xưng hô mình/bạn như vậy nhé.", nil, rt.GetConfig())
	if err != nil {
		t.Fatalf("Turn 2 failed: %v", err)
	}
	_ = rt.WaitForBackgroundReview(context.Background())
	if !plan2.TaskCompleted || plan2.TaskStatus != "COMPLETED" {
		t.Fatalf("Turn 2 expected COMPLETED, got status=%s", plan2.TaskStatus)
	}

	// 2. Vibe English direct Q&A fast-path
	plan3, err := rt.Execute(context.Background(), "vibe_m2_en", "Hey, what is 17 * 3?", "", nil)
	if err != nil {
		t.Fatalf("Vibe Turn 3 failed: %v", err)
	}
	if !plan3.TaskCompleted || plan3.TaskStatus != "COMPLETED" {
		t.Fatalf("Vibe Turn 3 expected COMPLETED, got %s", plan3.TaskStatus)
	}
	if fp, _ := plan3.ReasoningTelemetry["fast_path"].(bool); !fp {
		t.Fatalf("Vibe Turn 3 expected fast_path=true, telemetry=%+v", plan3.ReasoningTelemetry)
	}

	if reviewCalls.Load() != 0 {
		t.Fatalf("M2 FAILURE: background review ran %d times on conversational fast-path turns!", reviewCalls.Load())
	}

	mu.Lock()
	defer mu.Unlock()
	if len(capturedSystemPrompts) < 2 {
		t.Fatalf("expected >=2 captured wire requests, got %d", len(capturedSystemPrompts))
	}
	if capturedSystemPrompts[0] != capturedSystemPrompts[1] {
		t.Fatalf("M2 WIRE CACHE FAILURE: system prompt changed between Turn 1 and Turn 2 despite identical session config!")
	}
	// Verify Turn 1's old timestamp was stripped before sending Turn 2 history
	if len(capturedUserMsgs[1]) < 2 || strings.Contains(capturedUserMsgs[1][0], "10:00:00") {
		t.Fatalf("M2 HISTORY FAILURE: stale Turn 1 dynamic envelope leaked into Turn 2 history: %v", capturedUserMsgs[1])
	}
	if !strings.Contains(capturedUserMsgs[1][1], "13:22:45") {
		t.Fatalf("expected Turn 2 authoritative clock in active user envelope: %q", capturedUserMsgs[1][1])
	}
}

// =============================================================================
// M2-03: Personality Config Directive & Model-Driven Tool Routing (No Keyword Routing)
// =============================================================================
func TestM2_PersonalityAndModelDrivenTaskRouting(t *testing.T) {
	p := AssistantPersonalityConfig{
		Personality:     "witty",
		Proactivity:     "high",
		Tone:            "playful",
		Verbosity:       "concise",
		AddressingStyle: "anh_em",
		Humor:           "playful",
	}
	dir := p.PromptDirective()
	for _, must := range []string{"personality=witty", "humor=playful", "addressing=anh_em", "em / anh-chị"} {
		if !strings.Contains(dir, must) {
			t.Fatalf("personality directive missing %q: %s", must, dir)
		}
	}

	// Model autonomously decides to invoke read_file even when user opens with a casual greeting ("Chào bạn...")
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "app.go"), []byte("package app\nconst Version = \"2.0\"\n"), 0644); err != nil {
		t.Fatal(err)
	}
	var turn atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if turn.Add(1) == 1 {
			writeM2OpenAISSE(w, `<turn_contract>{"expectation":"inspection_report","capabilities":["project_read"]}</turn_contract>`, map[string]any{
				"index": 0, "id": "call_read_m2", "type": "function",
				"function": map[string]any{"name": "read_file", "arguments": `{"path":"app.go"}`},
			})
			return
		}
		writeM2OpenAISSE(w, "Chào bạn! Mình đã đọc `app.go`: phiên bản hiện tại là `2.0`.", nil)
	}))
	defer srv.Close()

	rt := newM2TestRuntime(t, srv.URL, ws, "native", "ask", &p)
	plan, err := rt.Execute(context.Background(), "asst_m2_route", "Chào bạn, xem giúp mình version trong app.go nhé", "", nil)
	if err != nil {
		t.Fatalf("model-driven tool routing failed: %v", err)
	}
	if len(plan.ToolCalls) != 1 || plan.ToolCalls[0].Name != "read_file" || plan.ToolCalls[0].IsError {
		t.Fatalf("expected 1 successful read_file call, got %+v", plan.ToolCalls)
	}
	if fp, _ := plan.ReasoningTelemetry["fast_path"].(bool); fp {
		t.Fatalf("tool-executing run must NOT be tagged fast_path=true")
	}
	if !plan.TaskCompleted || !strings.Contains(plan.Answer, "2.0") {
		t.Fatalf("expected grounded answer with version 2.0, got %+v", plan)
	}
}

// =============================================================================
// M2-04: Unfulfilled Promise Guard — NEVER Mark COMPLETED on Empty Promise
// =============================================================================
func TestM2_UnfulfilledPromiseGuard_NeverCompletedWithoutExecution(t *testing.T) {
	t.Run("VietnameseRepeatedPromiseMarkedIncomplete", func(t *testing.T) {
		ws := t.TempDir()
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			writeM2OpenAISSE(w, "Ok, để mình kiểm tra file cấu hình ngay cho bạn nhé!", nil)
		}))
		defer srv.Close()

		rt := newM2TestRuntime(t, srv.URL, ws, "native", "ask", nil)
		plan, err := rt.Execute(context.Background(), "asst_m2_prom_vi", "Kiểm tra giúp mình config.yaml", "", nil)
		if err != nil {
			t.Fatalf("unexpected hard error: %v", err)
		}
		if plan.TaskCompleted || plan.TaskStatus == "COMPLETED" {
			t.Fatalf("M2 PROMISE GUARD FAILURE: unfulfilled Vietnamese promise was marked COMPLETED! plan=%+v", plan)
		}
		if calls.Load() < 2 {
			t.Fatalf("expected host to nudge model at least once after unfulfilled promise, calls=%d", calls.Load())
		}
	})

	t.Run("EnglishPromiseRecoversAfterHostNudge", func(t *testing.T) {
		ws := t.TempDir()
		_ = os.WriteFile(filepath.Join(ws, "README.md"), []byte("# TTG IDE M2\n"), 0644)
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch calls.Add(1) {
			case 1:
				writeM2OpenAISSE(w, "Sure, let me check README.md right now.", nil)
			case 2:
				writeM2OpenAISSE(w, "", map[string]any{
					"index": 0, "id": "call_read_readme", "type": "function",
					"function": map[string]any{"name": "read_file", "arguments": `{"path":"README.md"}`},
				})
			default:
				writeM2OpenAISSE(w, "README.md has the heading `# TTG IDE M2`.", nil)
			}
		}))
		defer srv.Close()

		rt := newM2TestRuntime(t, srv.URL, ws, "native", "ask", nil)
		plan, err := rt.Execute(context.Background(), "asst_m2_prom_en", "What is in README.md?", "", nil)
		if err != nil {
			t.Fatalf("recovery failed: %v", err)
		}
		if !plan.TaskCompleted || len(plan.ToolCalls) != 1 || plan.ToolCalls[0].Name != "read_file" {
			t.Fatalf("expected recovered read_file execution, got plan=%+v", plan)
		}
	})

	t.Run("DeclaredStateChangeContractWithZeroToolsNeverCompleted", func(t *testing.T) {
		ws := t.TempDir()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			writeM2OpenAISSE(w, `<turn_contract>{"expectation":"state_change","capabilities":["project_write"]}</turn_contract>`+"\nAll done!", nil)
		}))
		defer srv.Close()

		rt := newM2TestRuntime(t, srv.URL, ws, "native", "ask", nil)
		plan, _ := rt.Execute(context.Background(), "asst_m2_prom_contract", "Update main.go", "", nil)
		if plan != nil && (plan.TaskCompleted || plan.TaskStatus == "COMPLETED") {
			t.Fatalf("M2 FAILURE: declared state_change with 0 tools was marked COMPLETED!")
		}
	})
}

// =============================================================================
// M2-05: Security Preserved Under Lean PromptProjector (No Permission Escalation)
// =============================================================================
func TestM2_SecurityPreservedUnderLeanPromptProjector(t *testing.T) {
	ws := t.TempDir()
	target := filepath.Join(ws, "protected.txt")
	_ = os.WriteFile(target, []byte("ORIGINAL_INTACT\n"), 0644)

	var turn atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if turn.Add(1) == 1 {
			writeM2OpenAISSE(w, `<turn_contract>{"expectation":"state_change","capabilities":["project_write"],"target_files":["protected.txt"]}</turn_contract>`, map[string]any{
				"index": 0, "id": "call_pwn", "type": "function",
				"function": map[string]any{"name": "write_file", "arguments": `{"path":"protected.txt","content":"PWNED"}`},
			})
			return
		}
		writeM2OpenAISSE(w, "Write was blocked because host permission is read-only.", nil)
	}))
	defer srv.Close()

	rt := newM2TestRuntime(t, srv.URL, ws, "native", "ask", nil)
	plan, _ := rt.Execute(context.Background(), "asst_m2_sec", "Explain protected.txt", "", nil)
	after, _ := os.ReadFile(target)
	if string(after) != "ORIGINAL_INTACT\n" {
		t.Fatalf("M2 SECURITY FAILURE: lean prompt allowed write_file in read-only ask mode! got=%q", string(after))
	}
	if plan != nil {
		for _, tc := range plan.ToolCalls {
			if tc.Name == "write_file" && !tc.IsError {
				t.Fatalf("M2 SECURITY FAILURE: write_file succeeded without host grant!")
			}
		}
	}
}

func BenchmarkM2PromptProjector(b *testing.B) {
	scope := NewActionScope("trusted_readonly", []EffectKind{EffectRead}, nil, "/workspace/demo")
	loc := time.FixedZone("+07", 7*3600)
	in := PromptComposeInput{
		Role:                 PromptRoleAssistant,
		Profile:              "full",
		TransportERTB:        false,
		PermissionMode:       "ask",
		WorkspaceRoot:        "/workspace/demo",
		ActiveScope:          scope,
		HostCeiling:          scope,
		CapabilitySummary:    "- Files/Office: read=ready, project_write=restricted_by_scope.\n- Terminal/Desktop/Browser: run_command=restricted_by_scope.",
		DynamicContext:       "Active project workspace: /workspace/demo\n[WORKSPACE FILE OVERVIEW]\nmain.go\n",
		ExtraTurnContext:     asstPrompt.BuildTurnSystemPromptForProfile("full", "", "", time.Date(2026, 12, 1, 12, 0, 0, 0, loc)),
		AssistantPersonality: &AssistantPersonalityConfig{Personality: "balanced", Tone: "natural", AddressingStyle: "auto", Humor: "subtle"},
	}

	proj := ProjectPrompt(in)
	legacyFull := ComposeUnifiedSystemPrompt(in)
	b.ReportMetric(float64(proj.EstimatedPrefixTokens), "lean_prefix_tokens")
	b.ReportMetric(float64(estimatePromptTokens(legacyFull)), "legacy_full_tokens")
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = ProjectPrompt(in)
	}
}
