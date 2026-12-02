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
	"sync/atomic"
	"testing"
	"time"

	asstDisclosure "ttgide/internal/assistant/disclosure"
	asstPrompt "ttgide/internal/assistant/prompt"
	"ttgide/internal/capabilities"
	webTool "ttgide/internal/capabilities/tools/web"
	tfContext "ttgide/internal/context"
)

func buildIncidentJSONItems(count int, startIdx int, bloated bool) string {
	items := make([]map[string]any, 0, count)
	for i := 0; i < count; i++ {
		n := startIdx + i
		name := fmt.Sprintf("team%d/repo-%02d", n, n)
		obj := map[string]any{
			"id":          2000 + n,
			"full_name":   name,
			"html_url":    fmt.Sprintf("https://example.org/%s", name),
			"created_at":  fmt.Sprintf("2026-12-01T%02d:10:00Z", (n%12)+1),
			"updated_at":  fmt.Sprintf("2026-12-01T%02d:20:00Z", (n%12)+1),
			"description": fmt.Sprintf("Repository %02d verified payload", n),
		}
		if bloated {
			for k := 1; k <= 30; k++ {
				obj[fmt.Sprintf("aux_%02d_url", k)] = fmt.Sprintf("https://api.example.org/repos/%s/aux%02d{/id}", name, k)
			}
			obj["owner"] = map[string]any{
				"login":               fmt.Sprintf("team%d", n),
				"events_url":          fmt.Sprintf("https://api.example.org/users/team%d/events{/privacy}", n),
				"received_events_url": fmt.Sprintf("https://api.example.org/users/team%d/received_events", n),
			}
		}
		items = append(items, obj)
	}
	b, _ := json.Marshal(map[string]any{"total_count": 227896, "items": items})
	return string(b)
}

func newAutonomousTestRuntime(t *testing.T, baseURL, providerID, transport string, workspace string) (*AgentRuntime, *capabilities.Manager) {
	t.Helper()
	if workspace == "" {
		workspace = t.TempDir()
	}
	cm := capabilities.NewManager()
	webTool.RegisterHTTPRequestTool(cm)
	cm.Register(capabilities.Tool{
		Definition: capabilities.ToolDefinition{
			Name:        "search_web",
			Description: "Mock search_web returning structured search_web_metadata_json.",
			Category:    "web",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query":       map[string]any{"type": "string"},
					"num_results": map[string]any{"type": "integer"},
					"time_range":  map[string]any{"type": "string"},
				},
				"required": []string{"query"},
			},
		},
		Handler: func(ctx context.Context, args map[string]any) (string, error) {
			reqCount := 10
			if n, ok := args["num_results"].(float64); ok && n > 0 {
				reqCount = int(n)
			}
			return fmt.Sprintf(
				"### Web Search Results\n<search_web_metadata_json>\n{\"requested_count\":%d,\"retrieved_count\":3,\"verified_matched_count\":0,\"unverified_count\":3,\"partial_result\":true,\"freshness_verification_status\":\"unverified_timestamps\",\"time_range\":\"today\",\"date_field\":\"created\"}\n</search_web_metadata_json>\n1. Example snippet (timestamp_unknown)",
				reqCount,
			), nil
		},
	})
	cm.Register(capabilities.Tool{
		Definition: capabilities.ToolDefinition{
			Name:        "read_file",
			Description: "Read a workspace file.",
			Category:    "filesystem",
			Parameters: map[string]any{
				"type":       "object",
				"properties": map[string]any{"path": map[string]any{"type": "string"}},
				"required":   []string{"path"},
			},
		},
		Handler: func(ctx context.Context, args map[string]any) (string, error) {
			p, _ := args["path"].(string)
			full := filepath.Join(workspace, p)
			data, err := os.ReadFile(full)
			if err != nil {
				return "", err
			}
			return string(data), nil
		},
	})
	ce := tfContext.NewEngine(workspace, tfContext.NewMemoryManager(workspace))
	rt := NewAgentRuntime(ce, cm, nil, nil)
	rt.SetPermissionMode("full")
	cfg := DefaultAgentRuntimeConfig()
	cfg.ProviderID = providerID
	cfg.Model = "mock-autonomous-model"
	cfg.BaseURL = baseURL
	cfg.APIKey = "test-key"
	cfg.ProxyURL = ""
	cfg.WorkspaceRoot = workspace
	cfg.SessionDir = filepath.Join(workspace, ".ttgide", "sessions")
	cfg.MaxTurns = 10
	cfg.ERTBToolTransport = transport
	cfg.ERTBCanaryEnabled = true
	regNames := make([]string, 0)
	for _, d := range cm.GetDefinitions() {
		regNames = append(regNames, d.Name)
	}
	cfg.ToolSearchDefer = asstDisclosure.DeferredToolsForProfile("full", "", regNames)
	rt.SetConfig(cfg)
	return rt, cm
}

// Test 1: HTTP fixture derived from incident asst_1796131800404731200. The fixture verifies ten records; it does not establish global ranking.
func TestAutonomous_01_IncidentReplay_55KBJSONDeliversAll10VerifiedRecords(t *testing.T) {
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_, _ = io.WriteString(w, buildIncidentJSONItems(10, 1, true))
	}))
	defer apiSrv.Close()

	var turns atomic.Int32
	modelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := turns.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		switch n {
		case 1:
			_, _ = io.WriteString(w, makeGeminiSSEChunks([]string{
				`<turn_contract>{"expectation":"inspection_report","capabilities":["project_read"],"target_files":[],"expected_deliverables":[]}</turn_contract>`,
			}, map[string]any{"name": "search_web", "args": map[string]any{"query": "created:2026-12-01", "num_results": 10, "time_range": "today"}}, 4000, 80))
		case 2:
			_, _ = io.WriteString(w, makeGeminiSSEChunks(nil, map[string]any{
				"name": "fetch_web_request",
				"args": map[string]any{"url": apiSrv.URL + "/search?q=created:2026-12-01&per_page=10"},
			}, 4500, 60))
		default:
			_, _ = io.WriteString(w, makeGeminiSSEChunks([]string{
				"Đã xác minh đủ 10/10 repository tạo ngày 2026-12-01 từ API có cấu trúc.",
			}, nil, 5100, 120))
		}
	}))
	defer modelSrv.Close()

	rt, _ := newAutonomousTestRuntime(t, modelSrv.URL, "gemini-native", "native", "")
	incidentClock := time.Date(2026, 12, 1, 20, 30, 0, 0, time.FixedZone("+07", 7*3600))
	seed := NewGoalLedger("asst_incident_replay")
	seed.ReferenceTime = &incidentClock
	rt.sessions.setGoalLedger(seed.SessionID, seed)
	sys := asstPrompt.BuildTurnSystemPromptForProfile("full", "", "", incidentClock)
	plan, err := rt.ExecuteWithSystemAndConfig(context.Background(), seed.SessionID, sys, "Tìm cho tôi 10 repository mới nhất hôm nay", nil, rt.GetConfig())
	if err != nil {
		t.Fatalf("incident replay failed: %v", err)
	}
	if plan.StructuredEvidence == nil || plan.StructuredEvidence.UniqueVerifiedRecords != 10 {
		t.Fatalf("expected 10 unique host-verified records, got %+v", plan.StructuredEvidence)
	}
	if plan.StructuredEvidence.AnyTruncatedShortfall {
		t.Fatalf("expected AnyTruncatedShortfall=false after smart compaction")
	}
	if plan.GoalLedger == nil || plan.GoalLedger.ActiveGoal == nil || plan.GoalLedger.ActiveGoal.VerifiedCount != 10 ||
		plan.TaskCompleted || plan.StopReason != StopResearchRanking || plan.CompletionVerdict == nil ||
		plan.CompletionVerdict.ConstraintSatisfaction != ConstraintSatisfactionPartialUnverified {
		t.Fatalf("count or ranking gate failed: status=%s reason=%s verdict=%+v", plan.TaskStatus, plan.StopReason, plan.CompletionVerdict)
	}
}

// Test 2: Autonomous continuation when fetch_web_request is truncated (paginates automatically without stopping early).
func TestAutonomous_02_TruncatedFetchTriggersBoundedAutonomousContinuation(t *testing.T) {
	// Serve 10 huge items so budget forces truncation on page 1 (items_delivered < 10, next_offset > 0).
	items := make([]map[string]any, 0, 10)
	for i := 1; i <= 10; i++ {
		items = append(items, map[string]any{
			"name":       fmt.Sprintf("service-%02d", i),
			"url":        fmt.Sprintf("https://catalog.example.org/s/%02d", i),
			"created_at": "2026-12-01T11:00:00Z",
			"summary":    strings.Repeat("A", 380),
			"details":    strings.Repeat("B", 380),
			"notes":      strings.Repeat("C", 380),
			"extra":      strings.Repeat("D", 380),
		})
	}
	raw, _ := json.Marshal(map[string]any{"items": items, "total": 10})
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(raw)
	}))
	defer apiSrv.Close()

	var turns atomic.Int32
	var sawContinuationNudge atomic.Bool
	modelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), "[AUTONOMOUS EVIDENCE CONTINUATION") {
			sawContinuationNudge.Store(true)
		}
		n := turns.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		switch n {
		case 1:
			_, _ = io.WriteString(w, makeGeminiSSEChunks(nil, map[string]any{
				"name": "fetch_web_request",
				"args": map[string]any{"url": apiSrv.URL + "/catalog", "max_items": 10},
			}, 2000, 40))
		case 2:
			// Model tries to stop prematurely after truncated fetch!
			_, _ = io.WriteString(w, makeGeminiSSEChunks([]string{"Here are the items I saw so far."}, nil, 2500, 30))
		case 3:
			// After autonomous continuation nudge, model fetches remaining items with json_fields!
			_, _ = io.WriteString(w, makeGeminiSSEChunks(nil, map[string]any{
				"name": "fetch_web_request",
				"args": map[string]any{"url": apiSrv.URL + "/catalog", "offset": 5, "max_items": 10, "json_fields": []string{"name", "url", "created_at"}},
			}, 3000, 50))
		default:
			_, _ = io.WriteString(w, makeGeminiSSEChunks([]string{"All 10 verified catalog services collected cleanly."}, nil, 3500, 60))
		}
	}))
	defer modelSrv.Close()

	rt, _ := newAutonomousTestRuntime(t, modelSrv.URL, "gemini-native", "native", "")
	plan, err := rt.ExecuteWithSystemAndConfig(context.Background(), "asst_auto_cont", "", "Collect all 10 catalog services", nil, rt.GetConfig())
	if err != nil {
		t.Fatalf("autonomous continuation run failed: %v", err)
	}
	if !sawContinuationNudge.Load() {
		t.Fatalf("expected runtime to inject [AUTONOMOUS EVIDENCE CONTINUATION] nudge after truncated fetch (turns=%d, tools=%d, ledger=%+v)", turns.Load(), len(plan.ToolCalls), plan.StructuredEvidence)
	}
	if plan.StructuredEvidence == nil || plan.StructuredEvidence.UniqueVerifiedRecords < 10 {
		t.Fatalf("expected >=10 unique verified records after autonomous pagination, got %+v", plan.StructuredEvidence)
	}
}

// Test 3: Unrecoverable truncation/shortfall stops cleanly (no infinite loop), marks partial verdict, and attaches Host Evidence Ledger.
func TestAutonomous_03_UnrecoverableShortfallHaltsCleanlyAndAttachesHostLedger(t *testing.T) {
	items := make([]map[string]any, 0, 10)
	for i := 1; i <= 10; i++ {
		items = append(items, map[string]any{
			"name":       fmt.Sprintf("item-%02d", i),
			"url":        fmt.Sprintf("https://items.example.org/%02d", i),
			"created_at": "2026-12-01T08:00:00Z",
			"blob1":      strings.Repeat("X", 390),
			"blob2":      strings.Repeat("Y", 390),
			"blob3":      strings.Repeat("Z", 390),
			"blob4":      strings.Repeat("W", 390),
		})
	}
	raw, _ := json.Marshal(map[string]any{"items": items})
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(raw)
	}))
	defer apiSrv.Close()

	var turns atomic.Int32
	modelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := turns.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		if n == 1 {
			_, _ = io.WriteString(w, makeGeminiSSEChunks(nil, map[string]any{
				"name": "fetch_web_request",
				"args": map[string]any{"url": apiSrv.URL + "/items", "max_items": 10},
			}, 1500, 40))
			return
		}
		// Model keeps refusing to paginate (no progress) — runtime MUST halt cleanly without infinite loop!
		_, _ = io.WriteString(w, makeGeminiSSEChunks([]string{"PARTIAL: Chỉ lấy được một phần dữ liệu do phản hồi bị cắt bớt."}, nil, 1800, 40))
	}))
	defer modelSrv.Close()

	rt, _ := newAutonomousTestRuntime(t, modelSrv.URL, "gemini-native", "native", "")
	plan, err := rt.ExecuteWithSystemAndConfig(context.Background(), "asst_partial_halt", "", "Tìm 10 mục mới hôm nay", nil, rt.GetConfig())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if turns.Load() > 4 {
		t.Fatalf("autonomous nudge must be strictly bounded (no infinite loop), got %d turns", turns.Load())
	}
	if plan.CompletionVerdict == nil || plan.CompletionVerdict.ConstraintSatisfaction != ConstraintSatisfactionPartialUnverified {
		t.Fatalf("expected ConstraintSatisfactionPartialUnverified on truncated shortfall, got %+v", plan.CompletionVerdict)
	}
	if !strings.Contains(plan.Answer, "PARTIAL_TRUNCATED") || !strings.Contains(plan.Answer, "item-01") {
		t.Fatalf("expected Host-Verified Structured Evidence Disclosure attached to final answer, got:\n%s", plan.Answer)
	}
}

// Test 4: Loophole closure — a truncated fetch_web_request NEVER clears unmet search_web constraints.
func TestAutonomous_04_TruncatedFetchNeverClearsUnmetSearchConstraints(t *testing.T) {
	mgr := capabilities.NewManager()
	scope := ActionScope{
		Source:         "test",
		SessionID:      "sess_trunc_test",
		RequestID:      "req_trunc_test",
		Capabilities:   map[ActionCapability]bool{CapProjectRead: true},
		AllowedEffects: map[EffectKind]bool{EffectRead: true},
	}
	contract := BuildCompletionContract("find 10 items from today", "", nil, "")
	searchOut := "### Search\n<search_web_metadata_json>\n{\"requested_count\":10,\"retrieved_count\":10,\"verified_matched_count\":0,\"unverified_count\":10,\"partial_result\":true,\"time_range\":\"today\"}\n</search_web_metadata_json>"
	truncFetchOut := "=== HTTP FETCH ===\n<fetch_web_metadata_json>\n{\"final_url\":\"https://api.example.org/search\",\"status_code\":200,\"truncated\":true,\"items_received\":10,\"items_delivered\":2,\"next_offset\":2,\"extracted_records\":[{\"identity\":\"a/1\",\"url\":\"https://example.org/a/1\",\"created_at\":\"2026-12-01T01:00:00Z\"},{\"identity\":\"b/2\",\"url\":\"https://example.org/b/2\",\"created_at\":\"2026-12-01T02:00:00Z\"}]}\n</fetch_web_metadata_json>"

	receipts := []ExecutionReceipt{
		BuildExecutionReceipt(ToolCall{ID: "c1", Name: "search_web", Result: searchOut, hostHandlerSuccess: true, hostOutcome: capabilities.OutcomeCommitted, hostExecution: &capabilities.OperationExecutionMeta{TaskID: scope.SessionID, RequestID: scope.RequestID, OperationID: "op1"}}, mgr),
		BuildExecutionReceipt(ToolCall{ID: "c2", Name: "fetch_web_request", Result: truncFetchOut, hostHandlerSuccess: true, hostOutcome: capabilities.OutcomeCommitted, hostExecution: &capabilities.OperationExecutionMeta{TaskID: scope.SessionID, RequestID: scope.RequestID, OperationID: "op2"}}, mgr),
	}
	v := EvaluateCompletionVerdict(contract, scope, receipts, "Here are 10 items.")
	if v.ConstraintSatisfaction != ConstraintSatisfactionPartialUnverified || v.VerificationCoverage != VerificationCoveragePartialUnverifiedEvidence {
		t.Fatalf("truncated fetch_web_request must NEVER clear unmet search constraints; got sat=%s cov=%s reason=%s", v.ConstraintSatisfaction, v.VerificationCoverage, v.Reason)
	}
}

// Test 5: Self-Diagnostics tool (diagnose_session) — read-only, session-scoped, secret/PII redacted, VERIFIED classification.
func TestAutonomous_05_SelfDiagnosticsTool_SecurityRedactionAndVerification(t *testing.T) {
	ws := t.TempDir()
	sessID := "asst_diag_12345"
	sessDir := filepath.Join(ws, ".ttgide", "sessions", sessID)
	if err := os.MkdirAll(sessDir, 0755); err != nil {
		t.Fatal(err)
	}
	// Seed a realistic transcript.jsonl containing a truncated fetch AND a secret/email in an error line.
	transcript := strings.Join([]string{
		`{"type":"tool_start","data":{"tool":"fetch_web_request","args":{"url":"https://api.example.org/items"}}}`,
		`{"type":"tool_end","data":{"id":"call_1","tool":"fetch_web_request","output":"=== HTTP FETCH ===\ntruncated=true\n<fetch_web_metadata_json>\n{\"truncated\":true,\"items_received\":10,\"items_delivered\":2}\n</fetch_web_metadata_json>","error":""}}`,
		`{"type":"tool_start","data":{"tool":"fetch_web_request","args":{"url":"https://api.example.org/fail"}}}`,
		`{"type":"tool_end","data":{"id":"call_2","tool":"fetch_web_request","output":"","error":"Authorization: Bearer secret_token_999999999999 key=AIzaSyD12345678901234567890123456789012345 contact alice@example.com phone 555-123-4567"}}`,
	}, "\n")
	if err := os.WriteFile(filepath.Join(sessDir, "transcript.jsonl"), []byte(transcript), 0644); err != nil {
		t.Fatal(err)
	}

	rt, cm := newAutonomousTestRuntime(t, "http://127.0.0.1:1", "gemini-native", "native", ws)
	rt.SetSessionDiagnosticsProvider(func(ctx context.Context, sid string) (*HostSessionDiagnosticsSnapshot, error) {
		return &HostSessionDiagnosticsSnapshot{
			SessionID:     sid,
			TotalRequests: 17,
			TotalTokens:   153429,
			UsageByRole: []DiagnosticUsageSummary{
				{CallerRole: "assistant", Requests: 14, PromptTokens: 120000, CompletionTokens: 4000, TotalTokens: 124000, Models: []string{"gemini-3.5-flash-lite"}, Providers: []string{"gemini-native"}},
				{CallerRole: "background_review", Requests: 3, PromptTokens: 28804, CompletionTokens: 625, TotalTokens: 29429, Models: []string{"gemini-3.5-flash-lite"}, Providers: []string{"gemini-native"}},
			},
		}, nil
	})

	// 1. Verify read-only classification & Assistant core disclosure.
	if !asstDisclosure.CoreToolsForRole("assistant", "full")["diagnose_session"] {
		t.Fatalf("diagnose_session must be exposed in assistantFullCoreTools")
	}
	roScope := ReadOnlyActionScope("test_readonly")
	if !roScope.AllowsEffects(capabilities.ResolveToolCallEffects(cm, "diagnose_session", nil)) {
		t.Fatalf("diagnose_session must be permitted under read-only CapProjectRead scope")
	}

	// 2. Verify cross-session inspection is strictly denied.
	ctx := context.WithValue(context.Background(), sessionIDContextKey{}, sessID)
	if _, err := cm.Execute(ctx, "diagnose_session", map[string]any{"session_id": "other_user_session"}); err == nil || !strings.Contains(err.Error(), "DIAGNOSE_SESSION_CROSS_SESSION_DENIED") {
		t.Fatalf("expected cross-session denial, got %v", err)
	}

	// 3. Verify active session diagnostics returns VERIFIED findings & redacts secrets/PII.
	out, err := cm.Execute(ctx, "diagnose_session", map[string]any{"focus": "overview"})
	if err != nil {
		t.Fatalf("diagnose_session failed: %v", err)
	}
	for _, leaked := range []string{"secret_token_999999999999", "AIzaSyD12345678901234567890123456789012345", "alice@example.com", "555-123-4567"} {
		if strings.Contains(out, leaked) {
			t.Fatalf("secret/PII leaked in diagnose_session output: %q", leaked)
		}
	}
	var report SessionDiagnosticReport
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatalf("invalid diagnostic JSON: %v", err)
	}
	if !report.ReadOnly || !report.Redacted || report.TruncationCount != 1 || report.ErrorCount != 1 || report.TotalTokens != 153429 {
		t.Fatalf("unexpected diagnostic report metrics: %+v", report)
	}
	foundVerifiedTrunc := false
	for _, f := range report.Findings {
		if f.Category == "truncation" && f.Status == DiagnosticStatusVerified {
			foundVerifiedTrunc = true
		}
	}
	if !foundVerifiedTrunc {
		t.Fatalf("expected VERIFIED truncation finding, got %+v", report.Findings)
	}
}

// Test 6: 8 General Non-GitHub Domain Holdouts + Personality/EQ + Assistant/Vibe x Native/ERTB Matrix.
func TestAutonomous_06_PersonalityConfigCasualChatAndMatrix(t *testing.T) {
	// 1. Personality config validation & prompt composition.
	def := DefaultAssistantPersonalityConfig()
	if err := def.Validate(); err != nil {
		t.Fatalf("default personality invalid: %v", err)
	}
	bad := AssistantPersonalityConfig{Tone: "robotic_spam"}
	if err := bad.Validate(); err == nil {
		t.Fatalf("expected invalid tone to fail validation")
	}
	custom := AssistantPersonalityConfig{
		Personality:     "witty",
		Proactivity:     "high",
		Tone:            "casual",
		Verbosity:       "concise",
		AddressingStyle: "ban_minh",
		Humor:           "subtle",
	}
	prompt := ComposeUnifiedSystemPrompt(PromptComposeInput{
		Role:                 PromptRoleAssistant,
		Profile:              "full",
		TransportERTB:        false,
		ActiveScope:          ReadOnlyActionScope("test"),
		AssistantPersonality: &custom,
	})
	for _, want := range []string{"diagnose_session", "personality=witty", "addressing=ban_minh", "Never pretend to have real human feelings", "README/source"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("expected Assistant system prompt to contain %q", want)
		}
	}

	// 2. Casual chat multi-turn executes directly in 1 turn with 0 tools (zero robotic overhead).
	var calls atomic.Int32
	casualSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		if n == 1 {
			_, _ = io.WriteString(w, makeGeminiSSEChunks([]string{"Chào bạn, có chuyện gì cần xử lý nào?"}, nil, 900, 18))
			return
		}
		_, _ = io.WriteString(w, makeGeminiSSEChunks([]string{"Nghe căng đấy — nghỉ 5 phút uống nước rồi gửi mình xem phần nào đang kẹt, mình gỡ cùng cho."}, nil, 950, 30))
	}))
	defer casualSrv.Close()

	rt, _ := newAutonomousTestRuntime(t, casualSrv.URL, "gemini-native", "native", "")
	p1, err := rt.ExecuteWithSystemAndConfig(context.Background(), "asst_casual_eq", "", "hi", nil, rt.GetConfig())
	if err != nil || len(p1.ToolCalls) != 0 || calls.Load() != 1 {
		t.Fatalf("casual greeting must finish in 1 turn with 0 tools: err=%v tools=%d calls=%d", err, len(p1.ToolCalls), calls.Load())
	}
	p2, err := rt.ExecuteWithSystemAndConfig(context.Background(), "asst_casual_eq", "", "nay debug mệt quá", nil, rt.GetConfig())
	if err != nil || len(p2.ToolCalls) != 0 || calls.Load() != 2 {
		t.Fatalf("casual emotional chat must finish in 1 turn with 0 tools: err=%v tools=%d calls=%d", err, len(p2.ToolCalls), calls.Load())
	}

	// 3. Matrix: Assistant & Vibe x Native & ERTB + General README inspection holdout.
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "README.md"), []byte("# NovaCache\nVerified description: an embedded lock-free LRU cache written in Go.\n"), 0644); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name      string
		sessionID string
		transport string
	}{
		{"Assistant_Native", "asst_matrix_native", "native"},
		{"Assistant_ERTB", "asst_matrix_ertb", "text"},
		{"Vibe_Native", "vibe_matrix_native", "native"},
		{"Vibe_ERTB", "vibe_matrix_ertb", "text"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var step atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := step.Add(1)
				w.Header().Set("Content-Type", "text/event-stream")
				if n == 1 {
					if tc.transport == "text" {
						_, _ = io.WriteString(w, makeGeminiSSEChunks([]string{
							"<turn_contract>{\"expectation\":\"inspection_report\",\"capabilities\":[\"project_read\"],\"target_files\":[\"README.md\"],\"expected_deliverables\":[]}</turn_contract>\n!call read_file {\"path\":\"README.md\"}",
						}, nil, 1200, 40))
					} else {
						_, _ = io.WriteString(w, makeGeminiSSEChunks([]string{
							`<turn_contract>{"expectation":"inspection_report","capabilities":["project_read"],"target_files":["README.md"],"expected_deliverables":[]}</turn_contract>`,
						}, map[string]any{"name": "read_file", "args": map[string]any{"path": "README.md"}}, 1200, 40))
					}
					return
				}
				_, _ = io.WriteString(w, makeGeminiSSEChunks([]string{
					"Verified from README.md: NovaCache is an embedded lock-free LRU cache written in Go.",
				}, nil, 1300, 35))
			}))
			defer srv.Close()

			mRT, _ := newAutonomousTestRuntime(t, srv.URL, "gemini-native", tc.transport, ws)
			plan, err := mRT.ExecuteWithSystemAndConfig(context.Background(), tc.sessionID, "", "Explain what this project is based on README.md", nil, mRT.GetConfig())
			if err != nil {
				t.Fatalf("%s failed: %v", tc.name, err)
			}
			if len(plan.ToolCalls) != 1 || plan.ToolCalls[0].Name != "read_file" {
				t.Fatalf("%s expected 1 read_file call, got %+v", tc.name, plan.ToolCalls)
			}
			if !strings.Contains(plan.Answer, "lock-free LRU cache") {
				t.Fatalf("%s unexpected answer: %q", tc.name, plan.Answer)
			}
		})
	}
}

func TestAutonomous_07_EightGeneralDomainHoldouts(t *testing.T) {
	ws := t.TempDir()
	// Seed non-GitHub workspace artifacts for document analysis, repo README, bug analysis, and multi-step holdouts.
	if err := os.WriteFile(filepath.Join(ws, "Q4_report.md"), []byte("# Q4 Reliability Report\nLatency P99: 42ms\nError rate: 0.08%\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "README.md"), []byte("# PulseQueue\nLock-free ring buffer message broker in Go.\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "calc.go"), []byte("package calc\nfunc Avg(xs []int) int { sum := 0; for _, x := range xs { sum += x }; return sum / len(xs) }\n"), 0644); err != nil {
		t.Fatal(err)
	}

	// Domain 1: Structured non-GitHub web data collection (PyPI-style JSON API).
	t.Run("01_WebDataCollection", func(t *testing.T) {
		apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"results":[{"title":"pkg-alpha","url":"https://packages.example.net/alpha","published_at":"2026-12-01T09:00:00Z"},{"title":"pkg-beta","url":"https://packages.example.net/beta","published_at":"2026-12-01T10:00:00Z"}]}`)
		}))
		defer apiSrv.Close()
		var n atomic.Int32
		ms := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			if n.Add(1) == 1 {
				_, _ = io.WriteString(w, makeGeminiSSEChunks(nil, map[string]any{"name": "fetch_web_request", "args": map[string]any{"url": apiSrv.URL + "/packages"}}, 1000, 30))
				return
			}
			_, _ = io.WriteString(w, makeGeminiSSEChunks([]string{"Verified 2 packages: pkg-alpha and pkg-beta."}, nil, 1200, 25))
		}))
		defer ms.Close()
		rt, _ := newAutonomousTestRuntime(t, ms.URL, "gemini-native", "native", ws)
		plan, err := rt.ExecuteWithSystemAndConfig(context.Background(), "asst_h1", "", "Collect 2 newest packages", nil, rt.GetConfig())
		if err != nil || plan.StructuredEvidence == nil || plan.StructuredEvidence.UniqueVerifiedRecords != 2 {
			t.Fatalf("expected 2 verified records, err=%v ledger=%+v", err, plan.StructuredEvidence)
		}
	})

	// Domain 2: Document reading & analysis.
	t.Run("02_DocumentReadingAnalysis", func(t *testing.T) {
		var n atomic.Int32
		ms := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			if n.Add(1) == 1 {
				_, _ = io.WriteString(w, makeGeminiSSEChunks(nil, map[string]any{"name": "read_file", "args": map[string]any{"path": "Q4_report.md"}}, 900, 25))
				return
			}
			_, _ = io.WriteString(w, makeGeminiSSEChunks([]string{"From Q4_report.md: P99 latency is 42ms and error rate is 0.08%."}, nil, 1000, 30))
		}))
		defer ms.Close()
		rt, _ := newAutonomousTestRuntime(t, ms.URL, "gemini-native", "native", ws)
		plan, err := rt.ExecuteWithSystemAndConfig(context.Background(), "asst_h2", "", "Summarize Q4_report.md metrics", nil, rt.GetConfig())
		if err != nil || len(plan.ToolCalls) != 1 || !strings.Contains(plan.Answer, "42ms") {
			t.Fatalf("doc analysis failed: err=%v tools=%d ans=%q", err, len(plan.ToolCalls), plan.Answer)
		}
	})

	// Domain 3: Repository research (reads README before explaining, separating verified facts vs inference).
	t.Run("03_RepoResearchReadsREADME", func(t *testing.T) {
		var n atomic.Int32
		ms := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			if n.Add(1) == 1 {
				_, _ = io.WriteString(w, makeGeminiSSEChunks(nil, map[string]any{"name": "read_file", "args": map[string]any{"path": "README.md"}}, 900, 25))
				return
			}
			_, _ = io.WriteString(w, makeGeminiSSEChunks([]string{"Verified from README.md: PulseQueue is a lock-free ring buffer message broker in Go."}, nil, 1000, 30))
		}))
		defer ms.Close()
		rt, _ := newAutonomousTestRuntime(t, ms.URL, "gemini-native", "native", ws)
		plan, err := rt.ExecuteWithSystemAndConfig(context.Background(), "asst_h3", "", "Explain PulseQueue repository", nil, rt.GetConfig())
		if err != nil || len(plan.ToolCalls) != 1 || !strings.Contains(plan.Answer, "ring buffer") {
			t.Fatalf("repo research failed: err=%v tools=%d ans=%q", err, len(plan.ToolCalls), plan.Answer)
		}
	})

	// Domain 4: Software bug analysis.
	t.Run("04_SoftwareBugAnalysis", func(t *testing.T) {
		var n atomic.Int32
		ms := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			if n.Add(1) == 1 {
				_, _ = io.WriteString(w, makeGeminiSSEChunks(nil, map[string]any{"name": "read_file", "args": map[string]any{"path": "calc.go"}}, 900, 25))
				return
			}
			_, _ = io.WriteString(w, makeGeminiSSEChunks([]string{"Verified bug in calc.go: Avg divides by len(xs) without checking len(xs)==0 (division by zero panic)."}, nil, 1050, 35))
		}))
		defer ms.Close()
		rt, _ := newAutonomousTestRuntime(t, ms.URL, "gemini-native", "native", ws)
		plan, err := rt.ExecuteWithSystemAndConfig(context.Background(), "asst_h4", "", "Find the bug in calc.go", nil, rt.GetConfig())
		if err != nil || !strings.Contains(plan.Answer, "division by zero") {
			t.Fatalf("bug analysis failed: err=%v ans=%q", err, plan.Answer)
		}
	})

	// Domain 5: Terminal/runtime error investigation via diagnose_session.
	t.Run("05_TerminalErrorSelfDiagnosis", func(t *testing.T) {
		sessID := "asst_h5_diag"
		sDir := filepath.Join(ws, ".ttgide", "sessions", sessID)
		_ = os.MkdirAll(sDir, 0755)
		_ = os.WriteFile(filepath.Join(sDir, "transcript.jsonl"), []byte(`{"type":"tool_end","data":{"id":"c9","tool":"run_command","output":"","error":"exit status 2: undefined symbol Foo"}}`+"\n"), 0644)
		var n atomic.Int32
		ms := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			if n.Add(1) == 1 {
				_, _ = io.WriteString(w, makeGeminiSSEChunks(nil, map[string]any{"name": "diagnose_session", "args": map[string]any{"focus": "errors"}}, 900, 25))
				return
			}
			_, _ = io.WriteString(w, makeGeminiSSEChunks([]string{"VERIFIED from diagnose_session: run_command failed with exit status 2 (undefined symbol Foo)."}, nil, 1100, 35))
		}))
		defer ms.Close()
		rt, _ := newAutonomousTestRuntime(t, ms.URL, "gemini-native", "native", ws)
		plan, err := rt.ExecuteWithSystemAndConfig(context.Background(), sessID, "", "Why did my previous command fail?", nil, rt.GetConfig())
		if err != nil || len(plan.ToolCalls) != 1 || plan.ToolCalls[0].Name != "diagnose_session" {
			t.Fatalf("self diagnosis failed: err=%v tools=%+v", err, plan.ToolCalls)
		}
	})

	// Domain 6: Multi-step task (read two sources in sequence and synthesize).
	t.Run("06_MultiStepSynthesis", func(t *testing.T) {
		var n atomic.Int32
		ms := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			switch n.Add(1) {
			case 1:
				_, _ = io.WriteString(w, makeGeminiSSEChunks(nil, map[string]any{"name": "read_file", "args": map[string]any{"path": "README.md"}}, 900, 25))
			case 2:
				_, _ = io.WriteString(w, makeGeminiSSEChunks(nil, map[string]any{"name": "read_file", "args": map[string]any{"path": "Q4_report.md"}}, 1050, 25))
			default:
				_, _ = io.WriteString(w, makeGeminiSSEChunks([]string{"Combined summary: PulseQueue achieved 42ms P99 latency in Q4."}, nil, 1200, 30))
			}
		}))
		defer ms.Close()
		rt, _ := newAutonomousTestRuntime(t, ms.URL, "gemini-native", "native", ws)
		plan, err := rt.ExecuteWithSystemAndConfig(context.Background(), "asst_h6", "", "Read README.md and Q4_report.md then summarize", nil, rt.GetConfig())
		if err != nil || len(plan.ToolCalls) != 2 {
			t.Fatalf("multi-step task failed: err=%v tools=%d", err, len(plan.ToolCalls))
		}
	})

	// Domain 7: Tool failure self-recovery (missing file -> model retries with real file -> succeeds).
	t.Run("07_ToolFailureSelfRecovery", func(t *testing.T) {
		var n atomic.Int32
		ms := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			switch n.Add(1) {
			case 1:
				_, _ = io.WriteString(w, makeGeminiSSEChunks(nil, map[string]any{"name": "read_file", "args": map[string]any{"path": "missing_report.md"}}, 900, 25))
			case 2:
				_, _ = io.WriteString(w, makeGeminiSSEChunks(nil, map[string]any{"name": "read_file", "args": map[string]any{"path": "Q4_report.md"}}, 1050, 25))
			default:
				_, _ = io.WriteString(w, makeGeminiSSEChunks([]string{"Recovered by reading Q4_report.md: error rate is 0.08%."}, nil, 1200, 30))
			}
		}))
		defer ms.Close()
		rt, _ := newAutonomousTestRuntime(t, ms.URL, "gemini-native", "native", ws)
		plan, err := rt.ExecuteWithSystemAndConfig(context.Background(), "asst_h7", "", "Check report error rate", nil, rt.GetConfig())
		if err != nil || len(plan.ToolCalls) != 2 || !plan.ToolCalls[0].IsError || plan.ToolCalls[1].IsError {
			t.Fatalf("tool recovery failed: err=%v calls=%+v", err, plan.ToolCalls)
		}
	})

	// Domain 8: Follow-up requirement refinement preserving prior context across turns.
	t.Run("08_FollowUpRefinement", func(t *testing.T) {
		var n atomic.Int32
		ms := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			if n.Add(1) == 1 {
				_, _ = io.WriteString(w, makeGeminiSSEChunks([]string{"Initial list: 2 items."}, nil, 800, 20))
				return
			}
			body, _ := io.ReadAll(r.Body)
			if !strings.Contains(string(body), "Initial list: 2 items.") {
				t.Errorf("expected follow-up request to preserve prior session turn history")
			}
			_, _ = io.WriteString(w, makeGeminiSSEChunks([]string{"Updated to include exact timestamps for both items."}, nil, 950, 25))
		}))
		defer ms.Close()
		rt, _ := newAutonomousTestRuntime(t, ms.URL, "gemini-native", "native", ws)
		if _, err := rt.ExecuteWithSystemAndConfig(context.Background(), "asst_h8", "", "List 2 datasets", nil, rt.GetConfig()); err != nil {
			t.Fatal(err)
		}
		plan2, err := rt.ExecuteWithSystemAndConfig(context.Background(), "asst_h8", "", "Now add their exact timestamps", nil, rt.GetConfig())
		if err != nil || !strings.Contains(plan2.Answer, "timestamps") {
			t.Fatalf("follow-up refinement failed: err=%v ans=%q", err, plan2.Answer)
		}
	})
}

func BenchmarkHostStructuredEvidenceLedgerAndDiagnoseSession(b *testing.B) {
	ws := b.TempDir()
	rt, cm := newAutonomousTestRuntime(&testing.T{}, "http://127.0.0.1:1", "gemini-native", "native", ws)
	_ = rt
	ctx := context.WithValue(context.Background(), sessionIDContextKey{}, "asst_bench")
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := cm.Execute(ctx, "diagnose_session", map[string]any{"focus": "overview"}); err != nil {
			b.Fatalf("diagnose_session bench error: %v", err)
		}
	}
}
