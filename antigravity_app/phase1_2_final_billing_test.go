package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"ttgide/internal/agent"
	"ttgide/internal/agent/billing"
	"ttgide/internal/capabilities"
)

// =============================================================================
// PHASE 01.2 END-TO-END INTEGRATION SUITE (TASKS 1, 2, 3, 4)
// =============================================================================

func TestPhase1_2_EndToEnd_RedirectHopAccountingAndEntityDistinction(t *testing.T) {
	t.Run("LogicalRequestVsApplicationAttemptVsPhysicalHopDistinction", func(t *testing.T) {
		agent.ResetProviderRateLimiterForTest()
		defer agent.ResetProviderRateLimiterForTest()
		t.Setenv("TTG_RATE_LIMIT_LOCALHOST", "1")
		t.Setenv("TTG_PROVIDER_RPD", "3") // Attempt 1 (1 hop: 503) + Attempt 2 (2 hops via 307 -> 200) = 3 physical hops!

		var callSeq atomic.Int32
		var physicalHits atomic.Int32
		mux := http.NewServeMux()
		mux.HandleFunc("/v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
			physicalHits.Add(1)
			n := callSeq.Add(1)
			if n == 1 {
				// Application Attempt 1, Physical Hop 1 -> HTTP 503 (triggers internal retry Attempt 2)
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"error":{"message":"temporary upstream glitch"}}`))
				return
			}
			// Application Attempt 2, Physical Hop 1 -> HTTP 307 redirect to Hop 2
			http.Redirect(w, r, "/v1/final-completions", http.StatusTemporaryRedirect)
		})
		mux.HandleFunc("/v1/final-completions", func(w http.ResponseWriter, r *http.Request) {
			physicalHits.Add(1)
			writeSSETextWithUsageAndID(w, "hop2-cmpl", "hdr-hop2-ok", "MULTI_HOP_OK", 40, 12, true)
		})
		srv := httptest.NewServer(mux)
		defer srv.Close()

		acc := billing.NewUsageAccumulator(billing.DefaultCostTable())
		const rootID = "p12_entity_distinction"
		acc.SetTaskBudget(rootID, 10000)

		rt := agent.NewAgentRuntime(nil, capabilities.NewManager(), nil, nil)
		rt.SetUsageAccumulator(acc)

		cfg := agent.DefaultAgentRuntimeConfig()
		cfg.BaseURL = srv.URL + "/v1"
		cfg.APIKey = "sk-hop"
		cfg.Model = "hop-model"
		cfg.MaxOutputTokens = 64
		cfg.AllowedRedirectHosts = []string{strings.TrimPrefix(srv.URL, "http://")}

		ctx := agent.WithUsageAttribution(context.Background(), rootID, rootID, "", "assistant")
		out, err := rt.CompleteText(ctx, rootID, cfg, "sys", "hello")
		if err != nil || !strings.Contains(out, "MULTI_HOP_OK") {
			t.Fatalf("expected CompleteText to succeed on Attempt 2 Hop 2, got out=%q err=%v", out, err)
		}
		if physicalHits.Load() != 3 {
			t.Fatalf("expected 3 physical HTTP hits (Attempt1:Hop1 + Attempt2:Hop1 + Attempt2:Hop2), got %d", physicalHits.Load())
		}

		events := acc.Events()
		if len(events) != 2 {
			t.Fatalf("expected 2 application attempt events under 1 logical request, got %d: %+v", len(events), events)
		}
		// Both attempts share the SAME LogicalRequestID, distinct Attempt numbers (1 vs 2),
		// and distinct PhysicalHops / AdmittedHops (1 vs 2)!
		if events[0].LogicalRequestID == "" || events[0].LogicalRequestID != events[1].LogicalRequestID {
			t.Fatalf("expected identical LogicalRequestID across retries of 1 logical request: %q vs %q",
				events[0].LogicalRequestID, events[1].LogicalRequestID)
		}
		if events[0].Attempt != 1 || events[0].PhysicalHops != 1 || events[0].AdmittedHops != 1 || events[0].RedirectCount != 0 {
			t.Fatalf("unexpected Attempt 1 hop accounting: %+v", events[0])
		}
		if events[1].Attempt != 2 || events[1].PhysicalHops != 2 || events[1].AdmittedHops != 2 || events[1].RedirectCount != 1 {
			t.Fatalf("unexpected Attempt 2 hop accounting: %+v", events[1])
		}

		// Because 3 physical HTTP hops consumed all RPD=3 slots, a second logical request MUST fail pre-dispatch!
		_, errNext := rt.CompleteText(ctx, rootID, cfg, "sys", "second logical call")
		if !errors.Is(errNext, agent.ErrProviderDailyQuotaExhausted) {
			t.Fatalf("expected RPD=3 exhausted after 3 physical hops, got %v", errNext)
		}
		if physicalHits.Load() != 3 {
			t.Fatalf("expected 0 extra network hits after RPD=3 exhausted, got %d", physicalHits.Load())
		}
	})
}

func TestPhase1_2_EndToEnd_PartialUsageStreamAndPostErrorBudgetAdmission(t *testing.T) {
	prevReasoning := agent.CurrentReasoningSettings()
	agent.SetReasoningSettings(agent.ReasoningSettings{Global: "low"}) // +512 reasoning
	defer agent.SetReasoningSettings(prevReasoning)

	t.Run("7_OpenAISSEStreamInterruptedWithInputOnlyUsageAndSubsequentBudgetStop", func(t *testing.T) {
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			// Emit partial text + input-only usage chunk, then drop TCP stream without finish_reason or [DONE]!
			fmt.Fprint(w, `data: {"id":"sse-part-1","choices":[{"index":0,"delta":{"content":"Partial output before cut"}}]}`+"\n\n")
			fmt.Fprint(w, `data: {"id":"sse-part-1","choices":[],"usage":{"prompt_tokens":80}}`+"\n\n")
			if flusher != nil {
				flusher.Flush()
			}
		}))
		defer srv.Close()

		acc := billing.NewUsageAccumulator(billing.DefaultCostTable())
		const rootID = "p12_sse_partial_budget"
		// Budget = 900: Call 1 incurs 80 confirmed input + (300 output + 512 reasoning = 812 uncertain) = 892 effective tokens.
		// Remaining budget = 8 tokens -> Call 2 MUST be rejected pre-dispatch by GLOBAL_TOKEN_BUDGET_EXCEEDED!
		acc.SetTaskBudget(rootID, 900)

		rt := agent.NewAgentRuntime(nil, capabilities.NewManager(), nil, nil)
		rt.SetUsageAccumulator(acc)

		cfg := agent.DefaultAgentRuntimeConfig()
		cfg.BaseURL = srv.URL + "/v1"
		cfg.APIKey = "sk-sse"
		cfg.Model = "sse-partial-model"
		cfg.MaxOutputTokens = 300
		cfg.AutoRecoveryCycles = 0

		ctx := agent.WithUsageAttribution(context.Background(), rootID, rootID, "", "assistant")
		_, err1 := rt.CompleteText(ctx, rootID, cfg, "sys", "start")
		if err1 == nil {
			t.Fatalf("expected interrupted SSE stream error")
		}
		if hits.Load() != 1 {
			t.Fatalf("expected 1 hit (partial visible output prevents replay), got %d", hits.Load())
		}

		st := acc.TaskBudgetStatus(rootID)
		if st.ConfirmedTokens != 80 || st.UncertainTokens != 812 || st.EffectiveUsedTokens != 892 || st.ReservedTokens != 0 {
			t.Fatalf("expected Confirmed=80, Uncertain=812, Effective=892, Reserved=0, got %+v", st)
		}

		// 8. Budget admission after partial error MUST block Call 2 before touching network!
		_, err2 := rt.CompleteText(ctx, rootID, cfg, "sys", "second call must not dispatch")
		if err2 == nil || !strings.Contains(err2.Error(), "GLOBAL_TOKEN_BUDGET_EXCEEDED") {
			t.Fatalf("expected GLOBAL_TOKEN_BUDGET_EXCEEDED on Call 2 after partial usage + uncertainty, got %v", err2)
		}
		if hits.Load() != 1 {
			t.Fatalf("Call 2 bypassed budget admission and hit server (%d hits)!", hits.Load())
		}
	})

	t.Run("8_HTTP503WithAndWithoutPartialUsageEnforcesSubsequentBudgetAdmission", func(t *testing.T) {
		var mode atomic.Int32
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.WriteHeader(http.StatusServiceUnavailable)
			if mode.Load() == 1 {
				_, _ = w.Write([]byte(`{"error":{"message":"upstream failed"},"usage":{"prompt_tokens":80}}`))
				return
			}
			_, _ = w.Write([]byte(`{"error":{"message":"service unavailable"}}`))
		}))
		defer srv.Close()

		acc := billing.NewUsageAccumulator(billing.DefaultCostTable())
		const rootID = "p12_503_budget_gate"
		acc.SetTaskBudget(rootID, 1500)

		rt := agent.NewAgentRuntime(nil, capabilities.NewManager(), nil, nil)
		rt.SetUsageAccumulator(acc)

		cfg := agent.DefaultAgentRuntimeConfig()
		cfg.BaseURL = srv.URL + "/v1"
		cfg.APIKey = "sk-503"
		cfg.Model = "m-503-budget"
		cfg.MaxOutputTokens = 250
		cfg.FallbackModels = []agent.MultiAIConfig{{ID: "noop"}} // disables internal 3x transport retry so we inspect exact single attempt
		cfg.AutoRecoveryCycles = 0

		ctx := agent.WithUsageAttribution(context.Background(), rootID, rootID, "", "assistant")

		// Attempt A: HTTP 503 with partial usage (prompt_tokens=80) -> Confirmed=80, Uncertain=250+512=762 (Effective=842)
		mode.Store(1)
		_, _ = rt.CompleteText(ctx, rootID, cfg, "sys", "attempt A")
		stA := acc.TaskBudgetStatus(rootID)
		if stA.ConfirmedTokens != 80 || stA.UncertainTokens != 762 || stA.EffectiveUsedTokens != 842 {
			t.Fatalf("unexpected status after 503 with partial usage: %+v", stA)
		}

		// Attempt B: remaining budget = 1500 - 842 = 658 < reserve (~53 + 250 + 512 = 815) -> blocked pre-dispatch!
		hitsBeforeB := hits.Load()
		_, errB := rt.CompleteText(ctx, rootID, cfg, "sys", "attempt B")
		if errB == nil || !strings.Contains(errB.Error(), "GLOBAL_TOKEN_BUDGET_EXCEEDED") {
			t.Fatalf("expected GLOBAL_TOKEN_BUDGET_EXCEEDED after 503 partial usage, got %v", errB)
		}
		if hits.Load() != hitsBeforeB {
			t.Fatalf("Attempt B hit network despite insufficient remaining budget!")
		}
	})
}

func TestPhase1_2_Task4_CallGenerationDataConsistentPartialAndErrorAccounting(t *testing.T) {
	prevReasoning := agent.CurrentReasoningSettings()
	agent.SetReasoningSettings(agent.ReasoningSettings{Global: "low"}) // +512 reasoning
	defer agent.SetReasoningSettings(prevReasoning)

	var respStatus atomic.Int32
	var respBody atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(int(respStatus.Load()))
		_, _ = w.Write([]byte(respBody.Load().(string)))
	}))
	defer srv.Close()

	guard := phase1GuardFunc{before: func(_ context.Context, _ *http.Request) error { return nil }}

	runGen := func(status int, body string) (*billing.UsageAccumulator, agent.GenerationDataResult, error) {
		respStatus.Store(int32(status))
		respBody.Store(body)
		acc := billing.NewUsageAccumulator(billing.DefaultCostTable())
		acc.SetTaskBudget("gen_root", 20000)
		ctx := agent.WithUsageAccumulator(context.Background(), acc)
		ctx = agent.WithUsageAttribution(ctx, "gen_root", "gen_root", "exp_consistency", "research_lab")

		cfg := agent.DefaultAgentRuntimeConfig()
		cfg.BaseURL = srv.URL + "/v1"
		cfg.APIKey = "sk-gen"
		cfg.Model = "gen-v1"
		cfg.MaxOutputTokens = 200
		cfg.FallbackModels = nil
		cfg.SubagentModel = nil
		out, err := agent.CallGenerationData(ctx, cfg, "sys", "prompt", guard)
		return acc, out, err
	}

	// 1. HTTP 503 with input-only partial usage -> CONFIRMED_PARTIAL (Input=80, Uncertain=200+512=712)
	acc1, _, err1 := runGen(http.StatusServiceUnavailable, `{"error":{"message":"upstream failed"},"usage":{"prompt_tokens":80}}`)
	if err1 == nil {
		t.Fatalf("expected error on HTTP 503")
	}
	ev1 := acc1.Events()[0]
	if ev1.UsageState != billing.UsageStateConfirmedPartial || ev1.InputTokens != 80 || ev1.UncertainTokens != 712 {
		t.Fatalf("CallGenerationData 503 partial usage mismatch: %+v", ev1)
	}

	// 2. HTTP 503 without usage -> UNKNOWN_USAGE retaining full reserveTokens (estInput + 200 + 512)
	acc2, _, _ := runGen(http.StatusServiceUnavailable, `{"error":{"message":"overloaded"}}`)
	ev2 := acc2.Events()[0]
	if ev2.UsageState != billing.UsageStateUnknownUsage || ev2.UncertainTokens < int64(ev2.EstimatedInputTokens+200+512) {
		t.Fatalf("CallGenerationData 503 without usage dropped allowance: %+v", ev2)
	}

	// 3. HTTP 200 with negative prompt_tokens -> rejected for Research Lab AND recorded as UNKNOWN_USAGE (0 confirmed tokens)
	acc3, out3, err3 := runGen(http.StatusOK, `{"model":"gen-v1","choices":[{"message":{"content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":-10,"completion_tokens":5}}`)
	if err3 == nil || out3.ResponseValid {
		t.Fatalf("expected negative usage rejected in CallGenerationData, got out=%+v err=%v", out3, err3)
	}
	ev3 := acc3.Events()[0]
	if ev3.UsageProvided || ev3.UsageState != billing.UsageStateUnknownUsage || ev3.TotalTokens != 0 {
		t.Fatalf("negative usage in CallGenerationData must NOT record confirmed tokens: %+v", ev3)
	}

	// 4. HTTP 200 with completion_tokens > MaxOutputTokens -> rejected for Research Lab while truthfully recording overshoot in UsageAccumulator!
	acc4, out4, err4 := runGen(http.StatusOK, `{"model":"gen-v1","choices":[{"message":{"content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":50,"completion_tokens":260,"total_tokens":310}}`)
	if err4 == nil || out4.ResponseValid {
		t.Fatalf("expected completion_tokens > MaxOutputTokens rejected for Research Lab, got out=%+v err=%v", out4, err4)
	}
	ev4 := acc4.Events()[0]
	if ev4.UsageState != billing.UsageStateConfirmedComplete || ev4.TotalTokens != 310 {
		t.Fatalf("expected true positive provider overshoot (310 tokens) preserved in UsageAccumulator, got %+v", ev4)
	}

	// 5. Cross-endpoint shared_group QuotaScopeMode enforced across two distinct servers!
	agent.ResetProviderRateLimiterForTest()
	defer agent.ResetProviderRateLimiterForTest()
	t.Setenv("TTG_RATE_LIMIT_LOCALHOST", "1")
	t.Setenv("TTG_PROVIDER_RPD", "1")

	srvRegionB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"model":"gen-v2","choices":[{"message":{"content":"regionB"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`))
	}))
	defer srvRegionB.Close()

	respStatus.Store(http.StatusOK)
	respBody.Store(`{"model":"gen-v1","choices":[{"message":{"content":"regionA"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`)

	cfgA := agent.DefaultAgentRuntimeConfig()
	cfgA.BaseURL = srv.URL + "/v1"
	cfgA.APIKey = "sk-reg-a"
	cfgA.Model = "gen-v1"
	cfgA.MaxOutputTokens = 64
	cfgA.QuotaGroup = "multi-region-pool-1"
	cfgA.QuotaScopeMode = agent.QuotaScopeSharedGroup
	cfgA.FallbackModels = nil
	cfgA.SubagentModel = nil

	cfgB := cfgA
	cfgB.BaseURL = srvRegionB.URL + "/v1"
	cfgB.Model = "gen-v2"

	if _, errA := agent.CallGenerationData(context.Background(), cfgA, "sys", "p1", guard); errA != nil {
		t.Fatalf("region A call failed: %v", errA)
	}
	if _, errB := agent.CallGenerationData(context.Background(), cfgB, "sys", "p2", guard); !errors.Is(errB, agent.ErrProviderDailyQuotaExhausted) {
		t.Fatalf("expected shared_group RPD=1 shared across distinct endpoints/models, got %v", errB)
	}
}
