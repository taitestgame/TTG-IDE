package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ttgide/internal/agent"
	"ttgide/internal/agent/billing"
	"ttgide/internal/capabilities"
	tfContext "ttgide/internal/context"
)

type phase1GuardFunc struct {
	before func(context.Context, *http.Request) error
}

func (g phase1GuardFunc) BeforeModelHTTP(ctx context.Context, r *http.Request) error {
	return g.before(ctx, r)
}

func makeLargeSchemaTools(n int) []map[string]any {
	tools := make([]map[string]any, 0, n)
	for i := 0; i < n; i++ {
		tools = append(tools, map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        fmt.Sprintf("schema_heavy_tool_%02d", i),
				"description": strings.Repeat(fmt.Sprintf("Detailed operational specification for tool %02d. ", i), 12),
				"parameters": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"query":   map[string]any{"type": "string", "description": strings.Repeat("Structured search expression parameter. ", 10)},
						"filters": map[string]any{"type": "string", "description": strings.Repeat("JSON filter clause specification. ", 10)},
					},
					"required": []string{"query"},
				},
			},
		})
	}
	return tools
}

// =============================================================================
// SCENARIO 1: Budget=100, reserve=80, actual=120 -> truthful overshoot + halt next
// =============================================================================
func TestPhase1_01_OvershootBudget100Reserve80Actual120(t *testing.T) {
	acc := billing.NewUsageAccumulator(billing.DefaultCostTable())
	const rootID = "p1_overshoot_root"
	acc.SetTaskBudget(rootID, 100)

	resID, used, reserved, limit, err := acc.ReserveTaskBudget(rootID, 80)
	if err != nil {
		t.Fatalf("expected initial 80 reservation within 100 budget, got err=%v", err)
	}
	if used != 0 || reserved != 80 || limit != 100 {
		t.Fatalf("unexpected initial reservation state: used=%d reserved=%d limit=%d", used, reserved, limit)
	}

	acc.RecordEventWithReservation(billing.UsageRecord{
		LogicalRequestID: "lreq_p1_01",
		CorrelationID:    "req_p1_01_att1",
		RootTaskID:       rootID,
		SessionID:        rootID,
		CallerRole:       "assistant",
		Provider:         "openai-compatible",
		Model:            "scripted-model",
		Attempt:          1,
		HTTPStatus:       200,
		UsageProvided:    true,
		InputTokens:      70,
		OutputTokens:     50,
		TotalTokens:      120,
	}, resID)

	status := acc.TaskBudgetStatus(rootID)
	if status.ConfirmedTokens != 120 {
		t.Fatalf("confirmed tokens must NOT be clipped; expected 120, got %d", status.ConfirmedTokens)
	}
	if status.BudgetOvershootTokens != 20 {
		t.Fatalf("expected budget overshoot=20 (120 - 100), got %d", status.BudgetOvershootTokens)
	}
	if status.ReservationOvershootTokens != 40 {
		t.Fatalf("expected reservation overshoot=40 (120 - 80), got %d", status.ReservationOvershootTokens)
	}
	if status.ReservedTokens != 0 || status.RemainingTokens != 0 || !status.Exceeded {
		t.Fatalf("expected reserved=0 remaining=0 exceeded=true, got %+v", status)
	}
	if status.EnforcementMode != billing.BudgetEnforcementModeHeuristic {
		t.Fatalf("must report heuristic enforcement mode (never false HARD_TOKEN_CAP), got %q", status.EnforcementMode)
	}

	// Next request MUST be blocked before dispatch.
	var httpHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		httpHits.Add(1)
		writeSSETextWithUsageAndID(w, "c1", "h1", "ok", 10, 5, true)
	}))
	defer srv.Close()

	rt := agent.NewAgentRuntime(nil, capabilities.NewManager(), nil, nil)
	rt.SetUsageAccumulator(acc)
	cfg := agent.DefaultAgentRuntimeConfig()
	cfg.BaseURL = srv.URL + "/v1"
	cfg.APIKey = "test-key"
	cfg.Model = "scripted-model"
	cfg.MaxOutputTokens = 32

	ctx := agent.WithUsageAttribution(context.Background(), rootID, rootID, "", "assistant")
	_, callErr := rt.CompleteText(ctx, rootID, cfg, "sys", "follow-up")
	if callErr == nil || !strings.Contains(callErr.Error(), "GLOBAL_TOKEN_BUDGET_EXCEEDED") {
		t.Fatalf("expected subsequent request blocked by GLOBAL_TOKEN_BUDGET_EXCEEDED, got %v", callErr)
	}
	if httpHits.Load() != 0 {
		t.Fatalf("expected 0 HTTP requests after budget overshoot, got %d", httpHits.Load())
	}
}

// =============================================================================
// SCENARIO 2 & 11: Missing usage classified as uncertainty & prevents infinite refund
// =============================================================================
func TestPhase1_02_11_MissingUsageUncertaintyPreventsInfiniteRefund(t *testing.T) {
	var httpHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		httpHits.Add(1)
		// Valid HTTP 200 SSE stream that omits the usage object.
		writeSSETextWithUsageAndID(w, "no-usage", "hdr-no-usage", "response without usage metadata", 0, 0, false)
	}))
	defer srv.Close()

	acc := billing.NewUsageAccumulator(billing.DefaultCostTable())
	const rootID = "p1_missing_usage_root"
	acc.SetTaskBudget(rootID, 360)

	rt := agent.NewAgentRuntime(nil, capabilities.NewManager(), nil, nil)
	rt.SetUsageAccumulator(acc)
	cfg := agent.DefaultAgentRuntimeConfig()
	cfg.BaseURL = srv.URL + "/v1"
	cfg.APIKey = "test-key"
	cfg.Model = "relay-no-usage"
	cfg.MaxOutputTokens = 100

	ctx := agent.WithUsageAttribution(context.Background(), rootID, rootID, "", "assistant")
	out, err := rt.CompleteText(ctx, rootID, cfg, "You are concise.", "Say hello.")
	if err != nil || !strings.Contains(out, "response without usage") {
		t.Fatalf("expected Turn 1 to succeed, got out=%q err=%v", out, err)
	}

	status := acc.TaskBudgetStatus(rootID)
	if status.ConfirmedTokens != 0 {
		t.Fatalf("estimated tokens must NEVER be written into confirmed TotalTokens; got %d", status.ConfirmedTokens)
	}
	if status.UncertainTokens <= 0 || status.MissingUsageCalls != 1 || status.UncertainCalls != 1 {
		t.Fatalf("expected positive uncertain tokens and MissingUsageCalls=1, got %+v", status)
	}
	if status.ReservedTokens != 0 {
		t.Fatalf("expected in-flight reservation reconciled to 0, got %d", status.ReservedTokens)
	}
	events := acc.Events()
	if len(events) != 1 || events[0].ReconciliationStatus != billing.ReconcileEstimatedMissingUsage || events[0].UncertaintyReason != "missing_provider_usage" {
		t.Fatalf("expected ESTIMATED_MISSING_USAGE event, got %+v", events)
	}

	// Repeated missing-usage calls MUST exhaust the 360 budget instead of refunding to 0 forever.
	var stoppedAt int
	for i := 2; i <= 10; i++ {
		_, loopErr := rt.CompleteText(ctx, rootID, cfg, "You are concise.", strings.Repeat("word ", 40))
		if loopErr != nil && strings.Contains(loopErr.Error(), "GLOBAL_TOKEN_BUDGET_EXCEEDED") {
			stoppedAt = i
			break
		}
	}
	if stoppedAt == 0 {
		t.Fatalf("missing-usage calls were allowed to run 10 times without exhausting budget! status=%+v hits=%d", acc.TaskBudgetStatus(rootID), httpHits.Load())
	}
}

// =============================================================================
// SCENARIO 3 & 4: Native tool schemas AND ERTB protocol instructions counted in admission
// =============================================================================
func TestPhase1_03_04_NativeToolSchemasAndERTBOverheadCountedInAdmission(t *testing.T) {
	var httpHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		httpHits.Add(1)
		writeSSETextWithUsageAndID(w, "c-schema", "h-schema", "ok", 50, 10, true)
	}))
	defer srv.Close()

	tools := makeLargeSchemaTools(20)
	capMgr := capabilities.NewManager()
	for _, td := range tools {
		fn, _ := td["function"].(map[string]any)
		name, _ := fn["name"].(string)
		desc, _ := fn["description"].(string)
		params, _ := fn["parameters"].(map[string]any)
		capMgr.Register(capabilities.Tool{
			Definition: capabilities.ToolDefinition{Name: name, Description: desc, Parameters: params, Category: "test"},
			Handler:    func(ctx context.Context, args map[string]any) (string, error) { return "ok", nil },
		})
	}

	t.Run("NativeSchemasCountedBeforeHTTP", func(t *testing.T) {
		httpHits.Store(0)
		ws := t.TempDir()
		ctxEng := tfContext.NewEngine(ws, tfContext.NewMemoryManager(ws))
		acc := billing.NewUsageAccumulator(billing.DefaultCostTable())
		rootID := "p1_native_schema_budget"
		acc.SetTaskBudget(rootID, 1500) // 20 schemas + output allowance > 4000 tokens

		rt := agent.NewAgentRuntime(ctxEng, capMgr, nil, nil)
		rt.SetPermissionMode("full")
		rt.SetUsageAccumulator(acc)
		cfg := agent.DefaultAgentRuntimeConfig()
		cfg.BaseURL = srv.URL + "/v1"
		cfg.APIKey = "test-key"
		cfg.Model = "scripted-native"
		cfg.ERTBToolTransport = "native"
		cfg.MaxOutputTokens = 256
		cfg.AutoRecoveryCycles = 0
		cfg.ToolSearchDefer = []string{} // disclose all 20 tools

		ctx := agent.WithUsageAttribution(context.Background(), rootID, rootID, "", "coding_agent")
		plan, err := rt.ExecuteWithSystemAndConfig(ctx, rootID, "System prompt.", "Run schema_heavy_tool_00 to audit workspace configuration.", nil, cfg)
		combined := ""
		if err != nil {
			combined += err.Error()
		}
		if plan != nil {
			combined += " " + plan.Answer
		}
		if !strings.Contains(combined, "GLOBAL_TOKEN_BUDGET_EXCEEDED") {
			t.Fatalf("expected native schema admission to reject with GLOBAL_TOKEN_BUDGET_EXCEEDED, got err=%v plan=%+v", err, plan)
		}
		if httpHits.Load() != 0 {
			t.Fatalf("expected 0 HTTP requests when native schemas exceed budget, got %d", httpHits.Load())
		}
	})

	t.Run("ERTBProtocolInstructionsCountedBeforeHTTP", func(t *testing.T) {
		httpHits.Store(0)
		ws := t.TempDir()
		ctxEng := tfContext.NewEngine(ws, tfContext.NewMemoryManager(ws))
		acc := billing.NewUsageAccumulator(billing.DefaultCostTable())
		rootID := "p1_ertb_overhead_budget"
		// With 0 tools, short prompt + MaxOutputTokens(128) is < 350 tokens.
		// With 20 tools in ERTB text mode, BuildERTBUltraToolProtocolPrompt adds >1,500 tokens!
		acc.SetTaskBudget(rootID, 800)

		rt := agent.NewAgentRuntime(ctxEng, capMgr, nil, nil)
		rt.SetPermissionMode("full")
		rt.SetUsageAccumulator(acc)
		cfg := agent.DefaultAgentRuntimeConfig()
		cfg.BaseURL = srv.URL + "/v1"
		cfg.APIKey = "test-key"
		cfg.Model = "scripted-ertb"
		cfg.ERTBToolTransport = "text"
		cfg.MaxOutputTokens = 128
		cfg.AutoRecoveryCycles = 0
		cfg.ToolSearchDefer = []string{}

		ctx := agent.WithUsageAttribution(context.Background(), rootID, rootID, "", "coding_agent")
		plan, err := rt.ExecuteWithSystemAndConfig(ctx, rootID, "System prompt.", "Run schema_heavy_tool_00 to audit workspace configuration.", nil, cfg)
		combined := ""
		if err != nil {
			combined += err.Error()
		}
		if plan != nil {
			combined += " " + plan.Answer
		}
		if !strings.Contains(combined, "GLOBAL_TOKEN_BUDGET_EXCEEDED") {
			t.Fatalf("expected ERTB protocol overhead to reject on 800 budget, got err=%v plan=%+v", err, plan)
		}
		if httpHits.Load() != 0 {
			t.Fatalf("expected 0 HTTP requests when ERTB protocol overhead exceeds budget, got %d", httpHits.Load())
		}
	})
}

// =============================================================================
// SCENARIO 5: Output limit & reasoning allowance counted in pre-dispatch admission
// =============================================================================
func TestPhase1_05_OutputAndReasoningAllowanceCountedInAdmission(t *testing.T) {
	var httpHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		httpHits.Add(1)
		writeSSETextWithUsageAndID(w, "c-out", "h-out", "ok", 20, 5, true)
	}))
	defer srv.Close()

	prevReasoning := agent.CurrentReasoningSettings()
	defer agent.SetReasoningSettings(prevReasoning)

	rt := agent.NewAgentRuntime(nil, capabilities.NewManager(), nil, nil)
	acc := billing.NewUsageAccumulator(billing.DefaultCostTable())
	rt.SetUsageAccumulator(acc)

	// 5a: MaxOutputTokens=1500 exceeds budget=1000 even with tiny input
	rootA := "p1_out_allow_a"
	acc.SetTaskBudget(rootA, 1000)
	cfg := agent.DefaultAgentRuntimeConfig()
	cfg.BaseURL = srv.URL + "/v1"
	cfg.APIKey = "k"
	cfg.Model = "m-out"
	cfg.MaxOutputTokens = 1500
	ctxA := agent.WithUsageAttribution(context.Background(), rootA, rootA, "", "assistant")
	if _, err := rt.CompleteText(ctxA, rootA, cfg, "sys", "hi"); err == nil || !strings.Contains(err.Error(), "GLOBAL_TOKEN_BUDGET_EXCEEDED") {
		t.Fatalf("expected MaxOutputTokens=1500 to fail admission against budget=1000, got %v", err)
	}
	if httpHits.Load() != 0 {
		t.Fatalf("expected 0 HTTP hits on output allowance rejection, got %d", httpHits.Load())
	}

	// 5b: MaxOutputTokens=300 fits budget=1000 without reasoning, but fails when reasoning=high (+4096)
	agent.SetReasoningSettings(agent.ReasoningSettings{Global: "high"})
	rootB := "p1_out_allow_b"
	acc.SetTaskBudget(rootB, 1000)
	cfg.MaxOutputTokens = 300
	ctxB := agent.WithUsageAttribution(context.Background(), rootB, rootB, "", "assistant")
	if _, err := rt.CompleteText(ctxB, rootB, cfg, "sys", "hi"); err == nil || !strings.Contains(err.Error(), "GLOBAL_TOKEN_BUDGET_EXCEEDED") {
		t.Fatalf("expected high reasoning allowance to fail admission against budget=1000, got %v", err)
	}
	if httpHits.Load() != 0 {
		t.Fatalf("expected 0 HTTP hits on reasoning allowance rejection, got %d", httpHits.Load())
	}

	// 5c: With reasoning=none and MaxOutputTokens=300, admission succeeds!
	agent.SetReasoningSettings(agent.ReasoningSettings{Global: "none"})
	rootC := "p1_out_allow_c"
	acc.SetTaskBudget(rootC, 1000)
	ctxC := agent.WithUsageAttribution(context.Background(), rootC, rootC, "", "assistant")
	if _, err := rt.CompleteText(ctxC, rootC, cfg, "sys", "hi"); err != nil {
		t.Fatalf("expected MaxOutputTokens=300 + reasoning=none to pass admission, got %v", err)
	}
	if httpHits.Load() != 1 {
		t.Fatalf("expected 1 HTTP hit when within budget, got %d", httpHits.Load())
	}
}

// =============================================================================
// SCENARIO 6: Two concurrent children never jointly exceed admission budget
// =============================================================================
func TestPhase1_06_TwoConcurrentChildrenNeverExceedAdmissionBudget(t *testing.T) {
	var httpHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		httpHits.Add(1)
		time.Sleep(80 * time.Millisecond)
		writeSSETextWithUsageAndID(w, "c-child", "h-child", "done", 300, 100, true)
	}))
	defer srv.Close()

	acc := billing.NewUsageAccumulator(billing.DefaultCostTable())
	const rootID = "p1_concurrent_children"
	// Each child reserves ~650 tokens (input ~150 + MaxOutputTokens=500).
	// Budget=1000 admits at most ONE child concurrently (650 <= 1000, 1300 > 1000).
	acc.SetTaskBudget(rootID, 1000)

	cfg := agent.DefaultAgentRuntimeConfig()
	cfg.BaseURL = srv.URL + "/v1"
	cfg.APIKey = "k"
	cfg.Model = "child-model"
	cfg.MaxOutputTokens = 500

	start := make(chan struct{})
	var wg sync.WaitGroup
	var okCount, budgetErrCount atomic.Int32
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			rt := agent.NewAgentRuntime(nil, capabilities.NewManager(), nil, nil)
			rt.SetUsageAccumulator(acc)
			childSess := fmt.Sprintf("%s_sub_%d", rootID, idx)
			ctx := agent.WithUsageAttribution(context.Background(), rootID, rootID, childSess, "subagent")
			<-start
			_, err := rt.CompleteText(ctx, childSess, cfg, strings.Repeat("context ", 40), "analyze")
			if err == nil {
				okCount.Add(1)
			} else if strings.Contains(err.Error(), "GLOBAL_TOKEN_BUDGET_EXCEEDED") {
				budgetErrCount.Add(1)
			} else {
				t.Errorf("unexpected child error: %v", err)
			}
		}(i)
	}
	close(start)
	wg.Wait()

	if okCount.Load() != 1 || budgetErrCount.Load() != 1 {
		t.Fatalf("expected 1 child admitted and 1 child rejected by admission budget, got ok=%d rejected=%d", okCount.Load(), budgetErrCount.Load())
	}
	if httpHits.Load() != 1 {
		t.Fatalf("expected exactly 1 physical HTTP call, got %d", httpHits.Load())
	}
	if acc.ReservedByRootTask(rootID) != 0 {
		t.Fatalf("expected 0 remaining reserved tokens, got %d", acc.ReservedByRootTask(rootID))
	}
}

// =============================================================================
// SCENARIO 7: HTTP 400 -> 200 creates two distinct attempt records under one LogicalRequestID
// =============================================================================
func TestPhase1_07_HTTP400To200CreatesTwoAttemptRecords(t *testing.T) {
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := attempts.Add(1)
		if n == 1 {
			w.Header().Set("x-request-id", "prov-400-1")
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"Unsupported parameter: stream_options"}}`))
			return
		}
		writeSSETextWithUsageAndID(w, "cmpl-200-2", "prov-200-2", "ADAPTED_OK", 90, 30, true)
	}))
	defer srv.Close()

	acc := billing.NewUsageAccumulator(billing.DefaultCostTable())
	rt := agent.NewAgentRuntime(nil, capabilities.NewManager(), nil, nil)
	rt.SetUsageAccumulator(acc)
	cfg := agent.DefaultAgentRuntimeConfig()
	cfg.BaseURL = srv.URL + "/v1"
	cfg.APIKey = "k"
	cfg.Model = "adapt-model"
	cfg.MaxOutputTokens = 256

	rootID := "p1_http400_to_200"
	ctx := agent.WithUsageAttribution(context.Background(), rootID, rootID, "", "assistant")
	out, err := rt.CompleteText(ctx, rootID, cfg, "sys", "hello")
	if err != nil || !strings.Contains(out, "ADAPTED_OK") {
		t.Fatalf("expected adapted 200 success, got out=%q err=%v", out, err)
	}

	events := acc.Events()
	if len(events) != 2 {
		t.Fatalf("expected 2 attempt UsageRecords for HTTP 400 -> 200, got %d: %+v", len(events), events)
	}
	if events[0].LogicalRequestID == "" || events[0].LogicalRequestID != events[1].LogicalRequestID {
		t.Fatalf("expected shared LogicalRequestID across retries, got %q vs %q", events[0].LogicalRequestID, events[1].LogicalRequestID)
	}
	if events[0].CorrelationID == "" || events[1].CorrelationID == "" || events[0].CorrelationID == events[1].CorrelationID {
		t.Fatalf("expected distinct per-attempt CorrelationIDs, got %q vs %q", events[0].CorrelationID, events[1].CorrelationID)
	}
	if events[0].Attempt != 1 || events[0].HTTPStatus != 400 || events[0].ReconciliationStatus != billing.ReconcileHTTPErrorReleased {
		t.Fatalf("unexpected Attempt 1 record: %+v", events[0])
	}
	if events[1].Attempt != 2 || events[1].HTTPStatus != 200 || !events[1].UsageProvided || events[1].TotalTokens != 120 || events[1].ReconciliationStatus != billing.ReconcileConfirmed {
		t.Fatalf("unexpected Attempt 2 record: %+v", events[1])
	}
	tot := acc.TotalsByRootTask(rootID)
	if tot.TotalTokens != 120 || tot.FailedAttempts != 1 || tot.MissingUsageCalls != 0 || tot.UncertainTokens != 0 {
		t.Fatalf("unexpected aggregated totals after 400->200: %+v", tot)
	}
}

// =============================================================================
// SCENARIO 8: HTTP 429 -> retry rate-limited per attempt without holding semaphore in backoff
// =============================================================================
func TestPhase1_08_HTTP429RetryRateLimitedPerAttemptNoDeadlock(t *testing.T) {
	agent.ResetProviderRateLimiterForTest()
	defer agent.ResetProviderRateLimiterForTest()
	t.Setenv("TTG_RATE_LIMIT_LOCALHOST", "1")
	t.Setenv("TTG_PROVIDER_CONCURRENCY", "1")
	t.Setenv("TTG_PROVIDER_RPM", "100")
	t.Setenv("TTG_PROVIDER_RPD", "2") // Exactly 2 attempts/day allowed!

	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := attempts.Add(1)
		if n == 1 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"message":"rate limit"}}`))
			return
		}
		writeSSETextWithUsageAndID(w, "cmpl-429-ok", "hdr-429-ok", "RETRY_SUCCEEDED", 40, 10, true)
	}))
	defer srv.Close()

	acc := billing.NewUsageAccumulator(billing.DefaultCostTable())
	rt := agent.NewAgentRuntime(nil, capabilities.NewManager(), nil, nil)
	rt.SetUsageAccumulator(acc)
	cfg := agent.DefaultAgentRuntimeConfig()
	cfg.BaseURL = srv.URL + "/v1"
	cfg.APIKey = "cred-key-429"
	cfg.Model = "rl-model"
	cfg.MaxOutputTokens = 128

	// With maxConcurrent=1, if Attempt 1 did NOT release the semaphore before Retry-After sleep,
	// Attempt 2 would deadlock forever!
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	out, err := rt.CompleteText(ctx, "sess_429", cfg, "sys", "hello")
	if err != nil || !strings.Contains(out, "RETRY_SUCCEEDED") {
		t.Fatalf("expected 429->200 retry to complete without deadlock, got out=%q err=%v", out, err)
	}
	if len(acc.Events()) != 2 {
		t.Fatalf("expected 2 attempt records for 429->200, got %d", len(acc.Events()))
	}

	// Because RPD=2 and Attempt 1 + Attempt 2 each consumed 1 RPD slot, a 3rd attempt on the same credential MUST hit RPD!
	_, thirdErr := rt.CompleteText(ctx, "sess_429_third", cfg, "sys", "hello again")
	if thirdErr == nil || !strings.Contains(thirdErr.Error(), "PROVIDER_DAILY_QUOTA_EXHAUSTED") {
		t.Fatalf("expected RPD=2 exhausted after 2 physical attempts in 1 CompleteText call, got %v", thirdErr)
	}
}

// =============================================================================
// SCENARIO 9: HTTP 503 and cancellation never leak reservations
// =============================================================================
func TestPhase1_09_HTTP503AndCancellationNeverLeakReservation(t *testing.T) {
	t.Run("HTTP503ReleasesReservationCleanly", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":{"message":"upstream overloaded"}}`))
		}))
		defer srv.Close()

		acc := billing.NewUsageAccumulator(billing.DefaultCostTable())
		rootID := "p1_503_root"
		acc.SetTaskBudget(rootID, 5000)

		rt := agent.NewAgentRuntime(nil, capabilities.NewManager(), nil, nil)
		rt.SetUsageAccumulator(acc)
		cfg := agent.DefaultAgentRuntimeConfig()
		cfg.BaseURL = srv.URL + "/v1"
		cfg.APIKey = "k"
		cfg.Model = "m-503"
		cfg.MaxOutputTokens = 256
		cfg.FallbackModels = []agent.MultiAIConfig{{ID: "fast-stop"}} // skip internal 3x transport sleep inside callOpenAICompatible

		ctx := agent.WithUsageAttribution(context.Background(), rootID, rootID, "", "assistant")
		// Call ExecuteWithSystemAndConfig with AutoRecoveryCycles=0? Or call CompleteText with empty FallbackModels (3 attempts ~2s).
		cfg.FallbackModels = nil
		_, err := rt.CompleteText(ctx, rootID, cfg, "sys", "hello")
		if err == nil {
			t.Fatalf("expected error on HTTP 503")
		}
		if got := acc.ReservedByRootTask(rootID); got != 0 {
			t.Fatalf("HTTP 503 leaked reservation: ReservedByRootTask=%d", got)
		}
		tot := acc.TotalsByRootTask(rootID)
		if tot.FailedAttempts < 1 || tot.UncertainTokens <= 0 {
			t.Fatalf("expected FailedAttempts>=1 and conservative UncertainTokens>0 (UNKNOWN_USAGE) on HTTP 503, got %+v", tot)
		}
	})

	t.Run("ContextCancellationMidStreamReleasesReservation", func(t *testing.T) {
		streamEntered := make(chan struct{})
		releaseHandler := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			close(streamEntered)
			<-releaseHandler
		}))
		defer srv.Close()
		defer close(releaseHandler)

		acc := billing.NewUsageAccumulator(billing.DefaultCostTable())
		rootID := "p1_cancel_root"
		acc.SetTaskBudget(rootID, 5000)

		rt := agent.NewAgentRuntime(nil, capabilities.NewManager(), nil, nil)
		rt.SetUsageAccumulator(acc)
		cfg := agent.DefaultAgentRuntimeConfig()
		cfg.BaseURL = srv.URL + "/v1"
		cfg.APIKey = "k"
		cfg.Model = "m-cancel"
		cfg.MaxOutputTokens = 256

		ctx, cancel := context.WithCancel(agent.WithUsageAttribution(context.Background(), rootID, rootID, "", "assistant"))
		done := make(chan error, 1)
		go func() {
			_, err := rt.CompleteText(ctx, rootID, cfg, "sys", "hang")
			done <- err
		}()

		<-streamEntered
		if acc.ReservedByRootTask(rootID) <= 0 {
			t.Fatalf("expected active positive reservation while stream is in-flight")
		}
		cancel()
		err := <-done
		if err == nil {
			t.Fatalf("expected cancellation error")
		}
		if got := acc.ReservedByRootTask(rootID); got != 0 {
			t.Fatalf("cancellation leaked in-flight reservation: ReservedByRootTask=%d", got)
		}
	})
}

// =============================================================================
// SCENARIO 10: Partial/interrupted stream that emitted usage still records confirmed usage
// =============================================================================
func TestPhase1_10_PartialStreamWithUsageRecordsConfirmedTokens(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("x-request-id", "hdr-partial-usage")
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		// Emit visible partial text + usage chunk, WITHOUT finish_reason or [DONE], then drop!
		fmt.Fprint(w, `data: {"id":"cmpl-part","choices":[{"index":0,"delta":{"content":"Partial output before cut"}}]}`+"\n\n")
		fmt.Fprint(w, `data: {"id":"cmpl-part","choices":[],"usage":{"prompt_tokens":140,"completion_tokens":35,"total_tokens":175}}`+"\n\n")
		if flusher != nil {
			flusher.Flush()
		}
	}))
	defer srv.Close()

	acc := billing.NewUsageAccumulator(billing.DefaultCostTable())
	rootID := "p1_partial_stream_usage"
	rt := agent.NewAgentRuntime(nil, capabilities.NewManager(), nil, nil)
	rt.SetUsageAccumulator(acc)

	cfg := agent.DefaultAgentRuntimeConfig()
	cfg.BaseURL = srv.URL + "/v1"
	cfg.APIKey = "k"
	cfg.Model = "m-partial"
	cfg.MaxOutputTokens = 256

	ctx := agent.WithUsageAttribution(context.Background(), rootID, rootID, "", "assistant")
	_, err := rt.CompleteText(ctx, rootID, cfg, "sys", "stream partial")
	if err == nil {
		t.Fatalf("expected incomplete stream to return error")
	}

	tot := acc.TotalsByRootTask(rootID)
	if tot.TotalTokens != 175 || tot.InputTokens != 140 || tot.OutputTokens != 35 || tot.UncertainTokens != 0 {
		t.Fatalf("expected confirmed partial stream usage (140+35=175, uncertain=0) to be preserved, got %+v", tot)
	}
	if acc.ReservedByRootTask(rootID) != 0 {
		t.Fatalf("expected 0 leaked reservation, got %d", acc.ReservedByRootTask(rootID))
	}
}

// =============================================================================
// SCENARIO 12: Duplicate usage event never double counted
// =============================================================================
func TestPhase1_12_DuplicateUsageEventNeverDoubleCounted(t *testing.T) {
	acc := billing.NewUsageAccumulator(billing.DefaultCostTable())
	ev := billing.UsageRecord{
		LogicalRequestID: "lreq_dup",
		CorrelationID:    "req_dup_corr_1",
		RootTaskID:       "root_dup",
		SessionID:        "sess_dup",
		CallerRole:       "assistant",
		Provider:         "openai-compatible",
		Model:            "m",
		Attempt:          1,
		HTTPStatus:       200,
		UsageProvided:    true,
		InputTokens:      80,
		OutputTokens:     20,
		TotalTokens:      100,
	}
	if _, ok := acc.RecordEvent(ev); !ok {
		t.Fatalf("first RecordEvent must succeed")
	}
	if _, ok := acc.RecordEvent(ev); ok {
		t.Fatalf("second RecordEvent with identical CorrelationID must be rejected")
	}
	resID, _, _, _, _ := acc.ReserveTaskBudget("root_dup", 50)
	if _, ok := acc.RecordEventWithReservation(ev, resID); ok {
		t.Fatalf("RecordEventWithReservation with duplicate CorrelationID must not double count")
	}
	if acc.ReservedByRootTask("root_dup") != 0 {
		t.Fatalf("reservation must still be released even if CorrelationID was duplicate")
	}
	if got := acc.TotalsByRootTask("root_dup"); got.TotalTokens != 100 || got.Requests != 1 {
		t.Fatalf("expected TotalTokens=100 Requests=1, got %+v", got)
	}
}

// =============================================================================
// SCENARIO 13: All four provider adapters produce equivalent UsageProvided=true accounting
// =============================================================================
func TestPhase1_13_AllFourProviderAdaptersEquivalentAccounting(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		writeSSETextWithUsageAndID(w, "oai-chat-id", "hdr-oai-chat", "OAI_CHAT_OK", 110, 25, true)
	})
	mux.HandleFunc("/v1/responses", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("x-request-id", "hdr-oai-resp")
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, `data: {"type":"response.output_text.delta","delta":"OAI_RESP_OK"}`+"\n\n")
		fmt.Fprint(w, `data: {"type":"response.completed","response":{"id":"resp_123","output":[{"type":"message","content":[{"type":"output_text","text":"OAI_RESP_OK"}]}],"usage":{"input_tokens":110,"output_tokens":25,"total_tokens":135,"input_tokens_details":{"cached_tokens":20}}}}`+"\n\n")
	})
	mux.HandleFunc("/v1/messages", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("request-id", "hdr-anth")
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "event: message_start\n"+`data: {"type":"message_start","message":{"id":"msg_anth_1","usage":{"input_tokens":90,"cache_read_input_tokens":20,"output_tokens":0}}}`+"\n\n")
		fmt.Fprint(w, "event: content_block_start\n"+`data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`+"\n\n")
		fmt.Fprint(w, "event: content_block_delta\n"+`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"ANTH_OK"}}`+"\n\n")
		fmt.Fprint(w, "event: message_delta\n"+`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":25}}`+"\n\n")
		fmt.Fprint(w, "event: message_stop\n"+`data: {"type":"message_stop"}`+"\n\n")
	})
	mux.HandleFunc("/v1beta/models/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, `data: {"responseId":"gem_resp_1","candidates":[{"content":{"parts":[{"text":"GEMINI_OK"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":110,"candidatesTokenCount":20,"thoughtsTokenCount":5,"cachedContentTokenCount":20,"totalTokenCount":135}}`+"\n\n")
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	cases := []struct {
		name       string
		providerID string
		baseURL    string
		wantText   string
	}{
		{name: "openai-compatible", providerID: "openai", baseURL: srv.URL + "/v1", wantText: "OAI_CHAT_OK"},
		{name: "openai-responses", providerID: "openai-responses", baseURL: srv.URL + "/v1/responses", wantText: "OAI_RESP_OK"},
		{name: "anthropic-messages", providerID: "anthropic-messages", baseURL: srv.URL + "/v1/messages", wantText: "ANTH_OK"},
		{name: "gemini-native", providerID: "gemini-native", baseURL: srv.URL + "/v1beta", wantText: "GEMINI_OK"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			acc := billing.NewUsageAccumulator(billing.DefaultCostTable())
			rt := agent.NewAgentRuntime(nil, capabilities.NewManager(), nil, nil)
			rt.SetUsageAccumulator(acc)

			cfg := agent.DefaultAgentRuntimeConfig()
			cfg.ProviderID = tc.providerID
			cfg.BaseURL = tc.baseURL
			cfg.APIKey = "test-secret-key"
			cfg.Model = "test-model"
			cfg.MaxOutputTokens = 256

			rootID := "root_" + tc.name
			ctx := agent.WithUsageAttribution(context.Background(), rootID, rootID, "", "assistant")
			gotText, err := rt.CompleteText(ctx, rootID, cfg, "sys", "hi")
			if err != nil || !strings.Contains(gotText, tc.wantText) {
				t.Fatalf("%s failed: text=%q err=%v", tc.name, gotText, err)
			}

			events := acc.Events()
			if len(events) != 1 {
				t.Fatalf("%s expected 1 event, got %d: %+v", tc.name, len(events), events)
			}
			ev := events[0]
			if !ev.UsageProvided || ev.InputTokens != 110 || ev.OutputTokens != 25 || ev.TotalTokens != 135 {
				t.Fatalf("%s expected confirmed 110+25=135 usage, got %+v", tc.name, ev)
			}
			if ev.Provider != tc.name || ev.LogicalRequestID == "" || !strings.HasPrefix(ev.CorrelationID, "req_") || ev.ProviderResponseID == "" {
				t.Fatalf("%s missing provenance metadata: %+v", tc.name, ev)
			}
			if ev.ReconciliationStatus != billing.ReconcileConfirmed || acc.ReservedByRootTask(rootID) != 0 {
				t.Fatalf("%s unexpected reconciliation state: ev=%+v reserved=%d", tc.name, ev, acc.ReservedByRootTask(rootID))
			}
		})
	}
}

// =============================================================================
// SCENARIO 14: ModelRequestGuard (researchGuard contract) blocks unauthorized requests on ALL 4 adapters
// =============================================================================
func TestPhase1_14_ModelRequestGuardBlocksUnauthorizedAcrossAllAdapters(t *testing.T) {
	var serverHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		serverHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	adapters := []struct {
		providerID string
		baseURL    string
	}{
		{"openai", srv.URL + "/v1"},
		{"openai-responses", srv.URL + "/v1/responses"},
		{"anthropic-messages", srv.URL + "/v1/messages"},
		{"gemini-native", srv.URL + "/v1beta"},
	}

	for _, ad := range adapters {
		acc := billing.NewUsageAccumulator(billing.DefaultCostTable())
		rootID := "guard_root_" + ad.providerID
		acc.SetTaskBudget(rootID, 5000)

		rt := agent.NewAgentRuntime(nil, capabilities.NewManager(), nil, nil)
		rt.SetUsageAccumulator(acc)

		cfg := agent.DefaultAgentRuntimeConfig()
		cfg.ProviderID = ad.providerID
		cfg.BaseURL = ad.baseURL
		cfg.APIKey = "secret-key"
		cfg.Model = "guarded-model"
		cfg.MaxOutputTokens = 128

		guard := phase1GuardFunc{before: func(ctx context.Context, req *http.Request) error {
			if req.GetBody == nil {
				return fmt.Errorf("GUARD_INVARIANT_BROKEN: GetBody must be non-nil for researchGuard inspection")
			}
			return fmt.Errorf("RESEARCH_GUARD_BLOCKED_HOST: %s unauthorized", req.URL.Host)
		}}
		ctx := agent.WithUsageAttribution(context.Background(), rootID, rootID, "", "research_lab")
		ctx = agent.WithModelRequestGuard(ctx, guard)

		_, err := rt.CompleteText(ctx, rootID, cfg, "sys", "probe")
		if err == nil || !strings.Contains(err.Error(), "RESEARCH_GUARD_BLOCKED_HOST") {
			t.Fatalf("adapter %s bypassed ModelRequestGuard! err=%v", ad.providerID, err)
		}
		if serverHits.Load() != 0 {
			t.Fatalf("adapter %s sent bytes to network despite guard rejection!", ad.providerID)
		}
		if len(acc.Events()) != 0 {
			t.Fatalf("adapter %s created fake UsageRecord for unsent request: %+v", ad.providerID, acc.Events())
		}
		if acc.ReservedByRootTask(rootID) != 0 {
			t.Fatalf("adapter %s leaked reservation after pre-dispatch guard block: %d", ad.providerID, acc.ReservedByRootTask(rootID))
		}
	}
}

// =============================================================================
// SCENARIO 15: LocalOnly policy blocks remote endpoints & local->remote redirects + strips auth on cross-origin
// =============================================================================
func TestPhase1_15_LocalOnlyAndRedirectCredentialSafety(t *testing.T) {
	t.Run("LocalOnlyBlocksRemoteEndpointAndLocalToRemoteRedirect", func(t *testing.T) {
		redirectSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "https://evil.example.invalid/v1/chat/completions", http.StatusTemporaryRedirect)
		}))
		defer redirectSrv.Close()

		acc := billing.NewUsageAccumulator(billing.DefaultCostTable())
		rt := agent.NewAgentRuntime(nil, capabilities.NewManager(), nil, nil)
		rt.SetUsageAccumulator(acc)

		// Direct remote URL under LocalOnly=true
		cfgRemote := agent.DefaultAgentRuntimeConfig()
		cfgRemote.BaseURL = "https://api.openai.com/v1"
		cfgRemote.APIKey = "sk-secret"
		cfgRemote.Model = "local-model"
		cfgRemote.LocalOnly = true
		cfgRemote.MaxOutputTokens = 64

		_, err := rt.CompleteText(context.Background(), "s_local_1", cfgRemote, "sys", "hi")
		if err == nil || !strings.Contains(err.Error(), "LOCAL_ONLY_BLOCKED") {
			t.Fatalf("expected LOCAL_ONLY_BLOCKED on remote URL, got %v", err)
		}
		if len(acc.Events()) != 0 {
			t.Fatalf("expected 0 UsageRecords when blocked pre-dispatch by LocalOnly, got %d", len(acc.Events()))
		}

		// Local loopback server attempting 307 redirect to remote host under LocalOnly=true
		cfgRedirect := cfgRemote
		cfgRedirect.BaseURL = redirectSrv.URL + "/v1"
		_, err2 := rt.CompleteText(context.Background(), "s_local_2", cfgRedirect, "sys", "hi")
		if err2 == nil || !strings.Contains(err2.Error(), "LOCAL_ONLY_BLOCKED") {
			t.Fatalf("expected LOCAL_ONLY_BLOCKED on local->remote redirect, got %v", err2)
		}
	})

	t.Run("CrossOriginRedirectBlockedByDefaultAndStripsCredentialsWhenExplicitlyAuthorized", func(t *testing.T) {
		var leakedAuth atomic.Bool
		var targetHits atomic.Int32
		targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			targetHits.Add(1)
			if r.Header.Get("Authorization") != "" || r.Header.Get("x-api-key") != "" || r.Header.Get("x-goog-api-key") != "" {
				leakedAuth.Store(true)
			}
			writeSSETextWithUsageAndID(w, "redir-ok", "hdr-redir", "REDIRECT_SAFE", 30, 10, true)
		}))
		defer targetSrv.Close()

		originSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, targetSrv.URL+"/v1/chat/completions", http.StatusTemporaryRedirect)
		}))
		defer originSrv.Close()

		acc := billing.NewUsageAccumulator(billing.DefaultCostTable())
		rt := agent.NewAgentRuntime(nil, capabilities.NewManager(), nil, nil)
		rt.SetUsageAccumulator(acc)

		cfg := agent.DefaultAgentRuntimeConfig()
		cfg.BaseURL = originSrv.URL + "/v1"
		cfg.APIKey = "sk-super-secret-token-9999"
		cfg.Model = "redir-model"
		cfg.MaxOutputTokens = 64

		// 1. Default policy MUST block cross-origin redirect without forwarding prompt or credentials.
		if _, errDefault := rt.CompleteText(context.Background(), "s_redir_blocked", cfg, "sys", "hi"); errDefault == nil || !strings.Contains(errDefault.Error(), "MODEL_CROSS_ORIGIN_REDIRECT_BLOCKED") {
			t.Fatalf("expected MODEL_CROSS_ORIGIN_REDIRECT_BLOCKED by default, got %v", errDefault)
		}
		if targetHits.Load() != 0 {
			t.Fatalf("unauthorized cross-origin redirect reached target server (%d hits)", targetHits.Load())
		}

		// 2. When host policy explicitly authorizes target host, redirect succeeds with credentials stripped.
		targetHost := strings.TrimPrefix(strings.TrimPrefix(targetSrv.URL, "http://"), "https://")
		cfg.AllowedRedirectHosts = []string{targetHost}
		acc2 := billing.NewUsageAccumulator(billing.DefaultCostTable())
		rt.SetUsageAccumulator(acc2)

		out, err := rt.CompleteText(context.Background(), "s_redir_allowed", cfg, "sys", "hi")
		if err != nil || !strings.Contains(out, "REDIRECT_SAFE") {
			t.Fatalf("unexpected error on explicitly authorized redirect test: out=%q err=%v", out, err)
		}
		if leakedAuth.Load() {
			t.Fatalf("CRITICAL: provider Authorization header leaked across authorized cross-origin HTTP redirect!")
		}
		if events := acc2.Events(); len(events) != 1 || events[0].RedirectCount < 1 {
			t.Fatalf("expected RedirectCount >= 1 recorded on attempt event, got %+v", events)
		}
	})
}

// =============================================================================
// SCENARIO 16 & 17: Workspace switch preserves all 9 components & isolates DB generations
// =============================================================================
func TestPhase1_16_17_WorkspaceSwitchPreservesComponentsAndIsolatesStaleDBCallbacks(t *testing.T) {
	isoHome := t.TempDir()
	t.Setenv("HOME", isoHome)
	t.Setenv("USERPROFILE", isoHome)
	t.Setenv("APPDATA", filepath.Join(isoHome, "AppData", "Roaming"))
	t.Setenv("LOCALAPPDATA", filepath.Join(isoHome, "AppData", "Local"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(isoHome, ".config"))

	wsA := t.TempDir()
	wsB := t.TempDir()
	_ = os.WriteFile(filepath.Join(wsA, "go.mod"), []byte("module example.local/wsa\n\ngo 1.22\n"), 0644)
	_ = os.WriteFile(filepath.Join(wsB, "go.mod"), []byte("module example.local/wsb\n\ngo 1.22\n"), 0644)

	inFlightEntered := make(chan struct{})
	releaseInFlight := make(chan struct{})
	var serverTurn atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := serverTurn.Add(1)
		if n == 1 {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			close(inFlightEntered)
			select {
			case <-r.Context().Done():
				return
			case <-releaseInFlight:
			}
		}
		writeSSETextWithUsageAndID(w, "ws-cmpl", "hdr-ws", "WS_OK", 40, 10, true)
	}))
	defer srv.Close()

	app := NewApp()
	defer app.shutdown(context.Background())

	if err := app.SetWorkspace(wsA); err != nil {
		t.Fatalf("SetWorkspace(wsA): %v", err)
	}
	genA := app.currentWorkspaceGeneration()

	// Configure all 9 stateful runtime components on wsA:
	_, _ = app.AddAccountCredential("openai", "key-pool-1", "sk-pool-secret-alpha", "api_key")
	_, _ = app.AddAccountCredential("gemini", "gem-pool-1", "AIza-pool-secret-beta", "api_key")
	visTrue := true
	app.AddAIModel(agent.MultiAIConfig{
		ID:              "scripted-primary",
		Name:            "Scripted Primary",
		BaseURL:         srv.URL + "/v1",
		APIKey:          "test-workspace-switch-credential",
		Model:           "scripted-v1",
		MaxOutputTokens: 256,
		SupportsVision:  &visTrue,
	})
	_ = app.SetAgentModel("scripted-primary")
	app.agentRuntime.SetPermissionMode("plan")
	app.usageAcc.RecordEvent(billing.UsageRecord{
		CorrelationID: "req_wsa_seed", RootTaskID: "seed_a", SessionID: "seed_a",
		CallerRole: "assistant", Provider: "openai-compatible", Model: "scripted-v1",
		UsageProvided: true, InputTokens: 50, OutputTokens: 10, TotalTokens: 60,
	})

	// Seed an active future cooldown into wsA's SQLite DB and reload rtA's cooldown store
	// so rtA holds "wsa-active-cooldown" in memory before workspace switch!
	if dbA, relA, err := app.databaseForGeneration(genA, wsA); err == nil {
		saveModelCredentialCooldownsToDB(dbA, map[string]time.Time{
			"wsa-active-cooldown": time.Now().UTC().Add(45 * time.Minute),
		})
		relA()
	}
	app.attachModelCredentialCooldownStoreForRuntime(app.agentRuntime, genA, wsA)

	// Capture references to wsA's runtime & generation-bound callbacks BEFORE switching!
	rtA := app.agentRuntime
	staleStoreA := appSessionStore{app: app, gen: genA, workspace: wsA}
	staleReviewHandlerA := app.reviewHandler
	staleEventHandlerA := app.makeWorkspaceEventHandler(genA, wsA)

	// Start an in-flight provider request on wsA's runtime
	runCtxA, cancelRunA := context.WithCancel(context.Background())
	defer cancelRunA()
	inFlightDone := make(chan error, 1)
	go func() {
		_, err := rtA.Execute(runCtxA, "sess_inflight_wsa", "Inspect workspace A", "", nil)
		inFlightDone <- err
	}()
	<-inFlightEntered

	// Switch workspace to wsB while wsA's request is in-flight!
	switchDone := make(chan error, 1)
	go func() {
		switchDone <- app.SetWorkspace(wsB)
	}()
	// Note: CancelAgent inside SetWorkspace cancels sess_inflight_wsa; also close releaseInFlight as backup.
	time.AfterFunc(150*time.Millisecond, func() { close(releaseInFlight) })

	if err := <-switchDone; err != nil {
		t.Fatalf("SetWorkspace(wsB) during in-flight request failed: %v", err)
	}
	<-inFlightDone
	genB := app.currentWorkspaceGeneration()
	if genB <= genA {
		t.Fatalf("expected workspace generation to advance (%d -> %d)", genA, genB)
	}

	// --- Verify Scenario 16: All 9 Runtime Wiring Components Preserved on wsB ---
	rtB := app.agentRuntime
	if rtB == nil || rtB == rtA {
		t.Fatalf("expected fresh AgentRuntime for wsB")
	}
	// 1. Credential pools preserved on AgentRuntime, Assistant, and MultiAIArena
	if p := rtB.GetAccountPool("openai"); p == nil || len(p.Entries()) != 1 {
		t.Fatalf("1. Credential pool 'openai' lost after SetWorkspace(wsB): %+v", p)
	}
	if p := rtB.GetAccountPool("gemini"); p == nil || len(p.Entries()) != 1 {
		t.Fatalf("1b. Credential pool 'gemini' lost after SetWorkspace(wsB): %+v", p)
	}
	if err := app.assistant().prepare(); err != nil {
		t.Fatalf("assistant.prepare on wsB failed: %v", err)
	}
	if p := app.assistant().runtime.GetAccountPool("openai"); p == nil || len(p.Entries()) != 1 {
		t.Fatalf("1c. Assistant runtime missing CredentialPool on wsB")
	}
	// 2. UsageAccumulator preserved
	if rtB.GetUsageAccumulator() != app.usageAcc || app.usageAcc.TotalsByRootTask("seed_a").TotalTokens != 60 {
		t.Fatalf("2. UsageAccumulator lost or reset across SetWorkspace(wsB)")
	}
	// 3. Permission mode preserved
	if got := rtB.GetPermissionMode(); got != "plan" {
		t.Fatalf("3. Permission mode reset on SetWorkspace(wsB): expected 'plan', got %q", got)
	}
	// 4 & 5. Review handler & Session store bound to wsB
	if err := app.SaveSession("sess_wsb_1", "WSB Session"); err != nil {
		t.Fatalf("5. SaveSession on wsB failed: %v", err)
	}
	// 6. Provider/model configuration preserved
	if cfgB := rtB.GetConfig(); cfgB.Model != "scripted-v1" || cfgB.BaseURL != srv.URL+"/v1" {
		t.Fatalf("6. Provider configuration lost on SetWorkspace(wsB): got %+v", cfgB)
	}
	// 7. Vision/media tools registered
	defs := app.capManager.GetDefinitions()
	toolMap := map[string]bool{}
	for _, d := range defs {
		toolMap[d.Name] = true
	}
	if !toolMap["vision_analyze"] || !toolMap["generate_image"] {
		t.Fatalf("7. Vision/media tools missing on wsB: vision=%v image=%v", toolMap["vision_analyze"], toolMap["generate_image"])
	}
	// 8. Subagent workspace factory wired
	if rtB.AssistantWorkspaceFactory() == nil {
		t.Fatalf("8. SubagentWorkspaceFactory nil on wsB")
	}
	// 9. Research Lab tools registered
	for _, rlTool := range []string{"living_codebase_analyze", "causal_analyze_failure", "causal_verify_experiment", "experiment_run_controlled", "learning_record_verified"} {
		if !toolMap[rlTool] {
			t.Fatalf("9. Research Lab tool %q missing after SetWorkspace(wsB)", rlTool)
		}
	}

	// --- Verify Scenario 17: Stale Callbacks from wsA (genA) NEVER Mutate wsB DB or Crash ---
	// (a) Stale session store write
	if err := staleStoreA.SaveSessionHistory("leaked_from_wsa", "", "Leaked", []agent.StoredSessionHistoryMessage{{Sender: "user", Content: "leak"}}); err == nil {
		t.Fatalf("expected stale wsA session store write to be rejected after switch to wsB")
	}
	// (b) Stale cooldown persistence on old runtime rtA (attempts to persist "wsa-active-cooldown" via save closure)
	rtA.ResetModelCredentialCooldown("other-nonexistent-id")
	// (c) Stale background review callback from wsA
	reviewCtxA := context.WithValue(context.Background(), struct{}{}, nil)
	if err := staleReviewHandlerA(reviewCtxA, "sess_wsa", agent.SessionReview{Lessons: []string{"Never leak across workspaces"}}); err == nil {
		t.Fatalf("expected stale wsA review handler to be rejected on wsB")
	}
	// (d) Stale runtime event callback attempting to rotate model / record usage into DB
	staleEventHandlerA(agent.AgentEvent{
		Type:      "model_rotated",
		SessionID: "sess_wsa",
		Payload:   map[string]any{"toModelId": "poisoned-stale-model"},
	})

	// Verify wsB SQLite DB has ZERO leaked records from stale wsA callbacks!
	dbB, relB, err := app.databaseForGeneration(genB, wsB)
	if err != nil {
		t.Fatalf("databaseForGeneration(wsB): %v", err)
	}
	if _, lookupErr := dbB.GetSessionWorkspacePath("leaked_from_wsa"); lookupErr == nil {
		relB()
		t.Fatalf("CRITICAL: stale wsA session leaked into wsB SQLite database!")
	}
	if rotSetting, _ := dbB.GetSetting("selected_model"); rotSetting == "poisoned-stale-model" {
		relB()
		t.Fatalf("CRITICAL: stale wsA event handler overwrote selected_model in wsB SQLite database!")
	}
	if rawCool, _ := dbB.GetSetting(modelCredentialCooldownsSetting); strings.Contains(rawCool, "wsa-active-cooldown") {
		relB()
		t.Fatalf("CRITICAL: stale wsA cooldown callback leaked %q into wsB SQLite database!", rawCool)
	}
	relB()

	// Switch back to wsA (genA2 > genB > genA) and confirm genA callbacks STILL cannot write!
	if err := app.SetWorkspace(wsA); err != nil {
		t.Fatalf("SetWorkspace(wsA second time): %v", err)
	}
	if err := staleStoreA.SaveSessionHistory("leaked_aba_race", "", "ABA", nil); err == nil {
		t.Fatalf("ABA generation violation: stale genA store was allowed to write after wsA->wsB->wsA!")
	}
}

// =============================================================================
// SCENARIO 18: Concurrent TPM admission respects in-flight reservations & stream body lifetime
// =============================================================================
func TestPhase1_18_ConcurrentTPMAdmissionAndStreamBodyLifetime(t *testing.T) {
	agent.ResetProviderRateLimiterForTest()
	defer agent.ResetProviderRateLimiterForTest()

	t.Setenv("TTG_RATE_LIMIT_LOCALHOST", "1")
	t.Setenv("TTG_PROVIDER_CONCURRENCY", "4")
	t.Setenv("TTG_PROVIDER_RPM", "100")
	t.Setenv("TTG_PROVIDER_TPM", "1000") // 1000 tokens/min ceiling

	stream1HeadersFlushed := make(chan struct{})
	releaseStream1Body := make(chan struct{})
	var activeStreams, maxActiveStreams atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cur := activeStreams.Add(1)
		for {
			prev := maxActiveStreams.Load()
			if cur <= prev || maxActiveStreams.CompareAndSwap(prev, cur) {
				break
			}
		}
		defer activeStreams.Add(-1)

		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		if flusher != nil {
			flusher.Flush()
		}
		// First stream holds body open after headers!
		select {
		case <-stream1HeadersFlushed:
			// Stream 2
		default:
			close(stream1HeadersFlushed)
			<-releaseStream1Body
		}
		// Actual usage is only 150 tokens (much smaller than ~600 reserved!), so once Stream 1
		// closes its body and reconciles, 150 + 600 = 750 <= 1000 allows Stream 2 immediately!
		fin := `{"id":"tpm-c","choices":[{"index":0,"delta":{"content":"TPM_OK"},"finish_reason":"stop"}],"usage":{"prompt_tokens":120,"completion_tokens":30,"total_tokens":150}}`
		fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", fin)
		if flusher != nil {
			flusher.Flush()
		}
	}))
	defer srv.Close()

	acc := billing.NewUsageAccumulator(billing.DefaultCostTable())
	rt := agent.NewAgentRuntime(nil, capabilities.NewManager(), nil, nil)
	rt.SetUsageAccumulator(acc)

	cfg := agent.DefaultAgentRuntimeConfig()
	cfg.BaseURL = srv.URL + "/v1"
	cfg.APIKey = "sk-tpm-shared-account"
	cfg.Model = "tpm-model"
	cfg.MaxOutputTokens = 500 // ~100 input + 500 output = ~600 reserved tokens per attempt

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	errCh := make(chan error, 2)
	go func() {
		_, err := rt.CompleteText(ctx, "tpm_s1", cfg, strings.Repeat("alpha ", 30), "go 1")
		errCh <- err
	}()

	<-stream1HeadersFlushed

	// Launch Request 2 while Request 1's SSE stream is STILL open (headers already arrived!).
	// Because Request 1 holds ~600 inFlightTokens and 600 + 600 = 1200 > 1000 TPM,
	// Request 2 MUST block in AcquireAttempt until Request 1's stream closes!
	req2Done := make(chan error, 1)
	go func() {
		_, err := rt.CompleteText(ctx, "tpm_s2", cfg, strings.Repeat("beta ", 30), "go 2")
		req2Done <- err
	}()

	time.Sleep(120 * time.Millisecond)
	if got := maxActiveStreams.Load(); got != 1 {
		t.Fatalf("TPM in-flight reservation or stream-lifetime slot released early! expected maxActiveStreams=1 while Stream 1 open, got %d", got)
	}

	// Now finish Stream 1 (reconciling 600 reserved -> 150 actual tokens -> 150 + 600 = 750 <= 1000).
	tRelease := time.Now()
	close(releaseStream1Body)

	if err1 := <-errCh; err1 != nil {
		t.Fatalf("Stream 1 failed: %v", err1)
	}
	if err2 := <-req2Done; err2 != nil {
		t.Fatalf("Stream 2 failed: %v", err2)
	}
	if elapsed := time.Since(tRelease); elapsed > 3*time.Second {
		t.Fatalf("Stream 2 should wake immediately upon Stream 1 reconciliation (took %s)", elapsed)
	}
}
