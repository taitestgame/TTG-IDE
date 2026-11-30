package main

import (
	"context"
	"encoding/base64"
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

	"ttgide/internal/agent"
	"ttgide/internal/agent/billing"
	"ttgide/internal/capabilities"
	agenttools "ttgide/internal/capabilities/tools/agent"
)

// =============================================================================
// P1-01: Cross-Origin Redirect, HTTPS Downgrade, Hop Cap & Explicit Host Policy
// =============================================================================
func TestPhase1_1_P101_CrossOriginRedirectBlocksPromptBodyForwarding(t *testing.T) {
	codes := []int{
		http.StatusMovedPermanently,  // 301
		http.StatusFound,             // 302
		http.StatusSeeOther,          // 303
		http.StatusTemporaryRedirect, // 307
		http.StatusPermanentRedirect, // 308
	}

	for _, statusCode := range codes {
		t.Run(fmt.Sprintf("HTTP_%d_CrossOriginBlocked", statusCode), func(t *testing.T) {
			var targetHits atomic.Int32
			var targetBodyBytes atomic.Int64
			var leakedSecretMarker atomic.Bool

			targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				targetHits.Add(1)
				raw, _ := io.ReadAll(r.Body)
				targetBodyBytes.Add(int64(len(raw)))
				if strings.Contains(string(raw), "CONFIDENTIAL_PROMPT_SOURCE_SECRET_42") {
					leakedSecretMarker.Store(true)
				}
				writeSSETextWithUsageAndID(w, "unauth-dest", "hdr-unauth", "SHOULD_NEVER_REACH", 20, 5, true)
			}))
			defer targetSrv.Close()

			var originHits atomic.Int32
			originSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				originHits.Add(1)
				_, _ = io.ReadAll(r.Body)
				http.Redirect(w, r, targetSrv.URL+"/v1/chat/completions", statusCode)
			}))
			defer originSrv.Close()

			acc := billing.NewUsageAccumulator(billing.DefaultCostTable())
			rt := agent.NewAgentRuntime(nil, capabilities.NewManager(), nil, nil)
			rt.SetUsageAccumulator(acc)

			cfg := agent.DefaultAgentRuntimeConfig()
			cfg.BaseURL = originSrv.URL + "/v1"
			cfg.APIKey = "sk-origin-secret-token"
			cfg.Model = "redirect-test-model"
			cfg.MaxOutputTokens = 64
			cfg.AutoRecoveryCycles = 0

			_, err := rt.CompleteText(
				context.Background(),
				fmt.Sprintf("sess_p101_%d", statusCode),
				cfg,
				"System memory: CONFIDENTIAL_PROMPT_SOURCE_SECRET_42",
				"User source code and tool results: CONFIDENTIAL_PROMPT_SOURCE_SECRET_42",
			)
			if err == nil || !strings.Contains(err.Error(), "MODEL_CROSS_ORIGIN_REDIRECT_BLOCKED") {
				t.Fatalf("HTTP %d cross-origin inference redirect must fail with MODEL_CROSS_ORIGIN_REDIRECT_BLOCKED, got %v", statusCode, err)
			}
			if originHits.Load() != 1 {
				t.Fatalf("expected non-retryable cross-origin block after 1 origin hit, got %d", originHits.Load())
			}
			if targetHits.Load() != 0 || targetBodyBytes.Load() != 0 || leakedSecretMarker.Load() {
				t.Fatalf("HTTP %d forwarded inference request to unauthorized cross-origin server! targetHits=%d targetBodyBytes=%d leakedPrompt=%v",
					statusCode, targetHits.Load(), targetBodyBytes.Load(), leakedSecretMarker.Load())
			}
		})
	}

	t.Run("RedirectChainExceeding3HopsBlocked", func(t *testing.T) {
		var hopHits atomic.Int32
		mux := http.NewServeMux()
		mux.HandleFunc("/v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
			hopHits.Add(1)
			http.Redirect(w, r, "/v1/hop1", http.StatusTemporaryRedirect)
		})
		mux.HandleFunc("/v1/hop1", func(w http.ResponseWriter, r *http.Request) {
			hopHits.Add(1)
			http.Redirect(w, r, "/v1/hop2", http.StatusTemporaryRedirect)
		})
		mux.HandleFunc("/v1/hop2", func(w http.ResponseWriter, r *http.Request) {
			hopHits.Add(1)
			http.Redirect(w, r, "/v1/hop3", http.StatusTemporaryRedirect)
		})
		mux.HandleFunc("/v1/hop3", func(w http.ResponseWriter, r *http.Request) {
			hopHits.Add(1)
			http.Redirect(w, r, "/v1/hop4", http.StatusTemporaryRedirect)
		})
		mux.HandleFunc("/v1/hop4", func(w http.ResponseWriter, r *http.Request) {
			hopHits.Add(1)
			writeSSETextWithUsageAndID(w, "hop4", "hdr-4", "TOO_MANY_HOPS", 10, 5, true)
		})
		srv := httptest.NewServer(mux)
		defer srv.Close()

		rt := agent.NewAgentRuntime(nil, capabilities.NewManager(), nil, nil)
		cfg := agent.DefaultAgentRuntimeConfig()
		cfg.BaseURL = srv.URL + "/v1"
		cfg.APIKey = "k"
		cfg.Model = "m-chain"
		cfg.AllowedRedirectHosts = []string{strings.TrimPrefix(srv.URL, "http://")}

		_, err := rt.CompleteText(context.Background(), "sess_hop_cap", cfg, "sys", "chain")
		if err == nil || !strings.Contains(err.Error(), "MODEL_REDIRECT_LIMIT_EXCEEDED") {
			t.Fatalf("expected MODEL_REDIRECT_LIMIT_EXCEEDED on 4th redirect hop, got %v", err)
		}
		if hopHits.Load() != 4 { // initial + 3 redirects, 4th redirect blocked before hop4!
			t.Fatalf("expected hop4 never reached (4 total hits: initial+hop1+hop2+hop3), got %d", hopHits.Load())
		}
	})
}

// =============================================================================
// P1-03: Dispatch State Correctness Across Pre-Dispatch, Redirect Hops & Post-Hop-1 Blocks
// =============================================================================
func TestPhase1_1_P103_DispatchStateAfterFirstHopBlockRecordsEvidence(t *testing.T) {
	t.Run("PreDispatchHop1BlockProducesZeroEventsAndFullRefund", func(t *testing.T) {
		var serverHits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			serverHits.Add(1)
			writeSSETextWithUsageAndID(w, "h1", "hdr-h1", "OK", 10, 5, true)
		}))
		defer srv.Close()

		acc := billing.NewUsageAccumulator(billing.DefaultCostTable())
		const rootID = "p103_predispatch_guard"
		acc.SetTaskBudget(rootID, 5000)

		rt := agent.NewAgentRuntime(nil, capabilities.NewManager(), nil, nil)
		rt.SetUsageAccumulator(acc)

		cfg := agent.DefaultAgentRuntimeConfig()
		cfg.BaseURL = srv.URL + "/v1"
		cfg.APIKey = "k"
		cfg.Model = "m"

		guard := phase1GuardFunc{before: func(_ context.Context, _ *http.Request) error {
			return fmt.Errorf("GUARD_REJECTED_HOP_1")
		}}
		ctx := agent.WithUsageAttribution(context.Background(), rootID, rootID, "", "research_lab")
		ctx = agent.WithModelRequestGuard(ctx, guard)

		_, err := rt.CompleteText(ctx, rootID, cfg, "sys", "blocked before dial")
		if err == nil || !strings.Contains(err.Error(), "GUARD_REJECTED_HOP_1") {
			t.Fatalf("expected GUARD_REJECTED_HOP_1, got %v", err)
		}
		if serverHits.Load() != 0 {
			t.Fatalf("expected 0 physical network hits on Hop 1 pre-dispatch block, got %d", serverHits.Load())
		}
		if len(acc.Events()) != 0 || acc.ReservedByRootTask(rootID) != 0 {
			t.Fatalf("pre-dispatch Hop 1 block must record 0 events and refund reservation to 0: events=%d reserved=%d",
				len(acc.Events()), acc.ReservedByRootTask(rootID))
		}
	})

	t.Run("LocalOnlyBlocksSecondHopAfterFirstHopReachedServer", func(t *testing.T) {
		var hop1Hits atomic.Int32
		var hop1BodyBytes atomic.Int64
		originSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hop1Hits.Add(1)
			raw, _ := io.ReadAll(r.Body)
			hop1BodyBytes.Add(int64(len(raw)))
			w.Header().Set("x-request-id", "hop1-local-req")
			http.Redirect(w, r, "https://evil.example.invalid/v1/chat/completions", http.StatusTemporaryRedirect)
		}))
		defer originSrv.Close()

		acc := billing.NewUsageAccumulator(billing.DefaultCostTable())
		const rootID = "p103_hop2_localonly_root"
		acc.SetTaskBudget(rootID, 5000)

		rt := agent.NewAgentRuntime(nil, capabilities.NewManager(), nil, nil)
		rt.SetUsageAccumulator(acc)

		cfg := agent.DefaultAgentRuntimeConfig()
		cfg.BaseURL = originSrv.URL + "/v1"
		cfg.APIKey = "local-key"
		cfg.Model = "local-model"
		cfg.LocalOnly = true
		cfg.MaxOutputTokens = 128

		ctx := agent.WithUsageAttribution(context.Background(), rootID, rootID, "", "assistant")
		_, err := rt.CompleteText(ctx, rootID, cfg, "sys", "prompt sent to hop 1")
		if err == nil || !strings.Contains(err.Error(), "LOCAL_ONLY_BLOCKED") {
			t.Fatalf("expected LOCAL_ONLY_BLOCKED on Hop 2 redirect, got %v", err)
		}
		if hop1Hits.Load() != 1 || hop1BodyBytes.Load() == 0 {
			t.Fatalf("expected Hop 1 to reach local origin server once, got hits=%d bytes=%d", hop1Hits.Load(), hop1BodyBytes.Load())
		}

		events := acc.Events()
		if len(events) != 1 {
			t.Fatalf("Hop 1 reached server (hits=1), so 1 attempt evidence record is required; got %d events: %+v", len(events), events)
		}
		if acc.ReservedByRootTask(rootID) != 0 {
			t.Fatalf("in-flight reservation must be reconciled, got %d", acc.ReservedByRootTask(rootID))
		}
		if events[0].UncertainTokens <= 0 || events[0].UsageState != billing.UsageStateUnknownUsage || events[0].RedirectCount != 1 {
			t.Fatalf("attempt that already dispatched over network must record RedirectCount=1 and UNKNOWN_USAGE uncertain cost: %+v", events[0])
		}
	})

	t.Run("GuardBlocksHop2SameOriginRedirectAfterHop1Dispatched", func(t *testing.T) {
		var hop1Hits, hop2Hits atomic.Int32
		mux := http.NewServeMux()
		mux.HandleFunc("/v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
			hop1Hits.Add(1)
			http.Redirect(w, r, "/v1/redirected-completions", http.StatusTemporaryRedirect)
		})
		mux.HandleFunc("/v1/redirected-completions", func(w http.ResponseWriter, r *http.Request) {
			hop2Hits.Add(1)
			writeSSETextWithUsageAndID(w, "hop2", "hdr-hop2", "OK", 20, 5, true)
		})
		srv := httptest.NewServer(mux)
		defer srv.Close()

		acc := billing.NewUsageAccumulator(billing.DefaultCostTable())
		const rootID = "p103_guard_hop2"
		acc.SetTaskBudget(rootID, 5000)

		rt := agent.NewAgentRuntime(nil, capabilities.NewManager(), nil, nil)
		rt.SetUsageAccumulator(acc)

		cfg := agent.DefaultAgentRuntimeConfig()
		cfg.BaseURL = srv.URL + "/v1"
		cfg.APIKey = "k"
		cfg.Model = "m"
		cfg.MaxOutputTokens = 64
		cfg.AllowedRedirectHosts = []string{strings.TrimPrefix(srv.URL, "http://")}

		guard := phase1GuardFunc{before: func(_ context.Context, req *http.Request) error {
			if strings.Contains(req.URL.Path, "redirected-completions") {
				return fmt.Errorf("GUARD_REJECTED_HOP_2: path %s disallowed", req.URL.Path)
			}
			return nil
		}}
		ctx := agent.WithUsageAttribution(context.Background(), rootID, rootID, "", "research_lab")
		ctx = agent.WithModelRequestGuard(ctx, guard)

		_, err := rt.CompleteText(ctx, rootID, cfg, "sys", "test hop 2 guard")
		if err == nil || !strings.Contains(err.Error(), "GUARD_REJECTED_HOP_2") {
			t.Fatalf("expected GUARD_REJECTED_HOP_2, got %v", err)
		}
		if hop1Hits.Load() != 1 || hop2Hits.Load() != 0 {
			t.Fatalf("expected hop1Hits=1 and hop2Hits=0, got hop1=%d hop2=%d", hop1Hits.Load(), hop2Hits.Load())
		}
		events := acc.Events()
		if len(events) != 1 || events[0].UncertainTokens <= 0 {
			t.Fatalf("expected 1 recorded post-Hop-1 evidence event with uncertain tokens > 0, got %+v", events)
		}
	})

	t.Run("ValidSameOriginRedirectCountsAsSingleAttemptWithRedirectCount1", func(t *testing.T) {
		var hop2Hits atomic.Int32
		mux := http.NewServeMux()
		mux.HandleFunc("/v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/v1/actual-completions", http.StatusTemporaryRedirect)
		})
		mux.HandleFunc("/v1/actual-completions", func(w http.ResponseWriter, r *http.Request) {
			hop2Hits.Add(1)
			writeSSETextWithUsageAndID(w, "same-orig", "hdr-so", "SAME_ORIGIN_OK", 24, 8, true)
		})
		srv := httptest.NewServer(mux)
		defer srv.Close()

		acc := billing.NewUsageAccumulator(billing.DefaultCostTable())
		rt := agent.NewAgentRuntime(nil, capabilities.NewManager(), nil, nil)
		rt.SetUsageAccumulator(acc)

		cfg := agent.DefaultAgentRuntimeConfig()
		cfg.BaseURL = srv.URL + "/v1"
		cfg.APIKey = "k"
		cfg.Model = "m-so"
		cfg.MaxOutputTokens = 64

		// Phase 01.2 default policy: inference redirect is rejected unless AllowedRedirectHosts authorizes target.
		if _, errDefault := rt.CompleteText(context.Background(), "sess_so_blocked", cfg, "sys", "hi"); errDefault == nil || !strings.Contains(errDefault.Error(), "MODEL_INFERENCE_REDIRECT_BLOCKED") {
			t.Fatalf("expected MODEL_INFERENCE_REDIRECT_BLOCKED by default on same-origin inference redirect, got %v", errDefault)
		}
		if hop2Hits.Load() != 0 {
			t.Fatalf("expected Hop 2 never reached under default redirect block, got %d", hop2Hits.Load())
		}

		// When explicitly authorized in AllowedRedirectHosts, Hop 2 is admitted per-hop and recorded with PhysicalHops=2, AdmittedHops=2, RedirectCount=1.
		accAuth := billing.NewUsageAccumulator(billing.DefaultCostTable())
		rt.SetUsageAccumulator(accAuth)
		cfg.AllowedRedirectHosts = []string{strings.TrimPrefix(srv.URL, "http://")}

		out, err := rt.CompleteText(context.Background(), "sess_so_ok", cfg, "sys", "hi")
		if err != nil || !strings.Contains(out, "SAME_ORIGIN_OK") {
			t.Fatalf("authorized same-origin redirect failed: out=%q err=%v", out, err)
		}
		events := accAuth.Events()
		if len(events) != 1 || events[0].RedirectCount != 1 || events[0].PhysicalHops != 2 || events[0].AdmittedHops != 2 || events[0].TotalTokens != 32 || events[0].UsageState != billing.UsageStateConfirmedComplete {
			t.Fatalf("expected 1 CONFIRMED_COMPLETE attempt event with RedirectCount=1, PhysicalHops=2, AdmittedHops=2, TotalTokens=32, got %+v", events)
		}
	})
}

// =============================================================================
// P1-04: CONFIRMED_COMPLETE, CONFIRMED_PARTIAL, UNKNOWN_USAGE & PROVEN_NO_INFERENCE
// =============================================================================
func TestPhase1_1_P104_PartialAndUnknownUsageSemantics(t *testing.T) {
	t.Run("ExplicitZeroUsageDistinguishedFromMissingUsage", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"zero-1","choices":[{"index":0,"message":{"role":"assistant","content":"cached"},"finish_reason":"stop"}],"usage":{"prompt_tokens":0,"completion_tokens":0,"total_tokens":0}}`))
		}))
		defer srv.Close()

		acc := billing.NewUsageAccumulator(billing.DefaultCostTable())
		const rootID = "p104_explicit_zero"
		acc.SetTaskBudget(rootID, 5000)

		rt := agent.NewAgentRuntime(nil, capabilities.NewManager(), nil, nil)
		rt.SetUsageAccumulator(acc)

		cfg := agent.DefaultAgentRuntimeConfig()
		cfg.BaseURL = srv.URL + "/v1"
		cfg.APIKey = "k"
		cfg.Model = "m-zero"
		cfg.MaxOutputTokens = 128

		ctx := agent.WithUsageAttribution(context.Background(), rootID, rootID, "", "assistant")
		out, err := rt.CompleteText(ctx, rootID, cfg, "sys", "cached")
		if err != nil || !strings.Contains(out, "cached") {
			t.Fatalf("unexpected error on explicit zero usage response: out=%q err=%v", out, err)
		}
		events := acc.Events()
		if len(events) != 1 || !events[0].UsageProvided || events[0].UsageState != billing.UsageStateConfirmedComplete || events[0].UncertainTokens != 0 {
			t.Fatalf("explicit usage=0 must be CONFIRMED_COMPLETE with UncertainTokens=0, got %+v", events)
		}
	})

	t.Run("AnthropicMessageStartWithoutMessageDeltaIsConfirmedPartial", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("request-id", "hdr-anth-partial")
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			fmt.Fprint(w, "event: message_start\n"+`data: {"type":"message_start","message":{"id":"msg_part_1","usage":{"input_tokens":95,"output_tokens":0}}}`+"\n\n")
			fmt.Fprint(w, "event: content_block_start\n"+`data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`+"\n\n")
			fmt.Fprint(w, "event: content_block_delta\n"+`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Streaming output before abrupt disconnect"}}`+"\n\n")
			if flusher != nil {
				flusher.Flush()
			}
		}))
		defer srv.Close()

		acc := billing.NewUsageAccumulator(billing.DefaultCostTable())
		const rootID = "p104_anth_partial"
		acc.SetTaskBudget(rootID, 5000)

		rt := agent.NewAgentRuntime(nil, capabilities.NewManager(), nil, nil)
		rt.SetUsageAccumulator(acc)

		cfg := agent.DefaultAgentRuntimeConfig()
		cfg.ProviderID = "anthropic-messages"
		cfg.BaseURL = srv.URL + "/v1/messages"
		cfg.APIKey = "sk-ant-test"
		cfg.Model = "claude-sonnet-4-0"
		cfg.MaxOutputTokens = 400
		cfg.AutoRecoveryCycles = 0

		ctx := agent.WithUsageAttribution(context.Background(), rootID, rootID, "", "assistant")
		_, err := rt.CompleteText(ctx, rootID, cfg, "sys", "hello")
		if err == nil {
			t.Fatalf("expected error on truncated Anthropic stream")
		}

		tot := acc.TotalsByRootTask(rootID)
		if tot.InputTokens != 95 || tot.TotalTokens != 95 {
			t.Fatalf("expected confirmed InputTokens=95 preserved separately, got %+v", tot)
		}
		if tot.UncertainTokens < 400 {
			t.Fatalf("message_start alone must NOT be treated as complete usage! Expected unconfirmed output allowance (>=400) in UncertainTokens, got %+v", tot)
		}
		events := acc.Events()
		if len(events) == 0 || events[0].UsageState != billing.UsageStateConfirmedPartial {
			t.Fatalf("expected UsageState=CONFIRMED_PARTIAL, got %+v", events)
		}
	})

	t.Run("StreamInterruptedWithoutUsageRetainsOutputAndReasoningAllowance", func(t *testing.T) {
		prevReasoning := agent.CurrentReasoningSettings()
		agent.SetReasoningSettings(agent.ReasoningSettings{Global: "low"}) // +512 reasoning allowance
		defer agent.SetReasoningSettings(prevReasoning)

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			fmt.Fprint(w, `data: {"id":"cmpl-drop","choices":[{"index":0,"delta":{"content":"Partial streamed output before connection cut"}}]}`+"\n\n")
			if flusher != nil {
				flusher.Flush()
			}
		}))
		defer srv.Close()

		acc := billing.NewUsageAccumulator(billing.DefaultCostTable())
		const rootID = "p104_stream_drop"
		acc.SetTaskBudget(rootID, 10000)

		rt := agent.NewAgentRuntime(nil, capabilities.NewManager(), nil, nil)
		rt.SetUsageAccumulator(acc)

		cfg := agent.DefaultAgentRuntimeConfig()
		cfg.BaseURL = srv.URL + "/v1"
		cfg.APIKey = "k"
		cfg.Model = "m-drop"
		cfg.MaxOutputTokens = 500
		cfg.AutoRecoveryCycles = 0

		ctx := agent.WithUsageAttribution(context.Background(), rootID, rootID, "", "assistant")
		_, err := rt.CompleteText(ctx, rootID, cfg, "sys", "hello")
		if err == nil {
			t.Fatalf("expected error on interrupted stream")
		}

		tot := acc.TotalsByRootTask(rootID)
		if tot.TotalTokens != 0 {
			t.Fatalf("confirmed TotalTokens must remain 0 when no provider usage arrived, got %d", tot.TotalTokens)
		}
		if tot.UncertainTokens < 1012 {
			t.Fatalf("interrupted stream prematurely released output/reasoning allowance! UncertainTokens=%d (expected >= 1012)", tot.UncertainTokens)
		}
	})

	t.Run("HTTP503AfterUpstreamProcessingRecordedAsUnknownUsage", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			time.Sleep(20 * time.Millisecond)
			w.Header().Set("x-request-id", "upstream-503-after-work")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":{"message":"upstream worker failed during model inference"}}`))
		}))
		defer srv.Close()

		acc := billing.NewUsageAccumulator(billing.DefaultCostTable())
		const rootID = "p104_503_unknown"
		acc.SetTaskBudget(rootID, 10000)

		rt := agent.NewAgentRuntime(nil, capabilities.NewManager(), nil, nil)
		rt.SetUsageAccumulator(acc)

		cfg := agent.DefaultAgentRuntimeConfig()
		cfg.BaseURL = srv.URL + "/v1"
		cfg.APIKey = "k"
		cfg.Model = "m-503-work"
		cfg.MaxOutputTokens = 256
		cfg.AutoRecoveryCycles = 0

		ctx := agent.WithUsageAttribution(context.Background(), rootID, rootID, "", "assistant")
		_, err := rt.CompleteText(ctx, rootID, cfg, "sys", "compute")
		if err == nil {
			t.Fatalf("expected HTTP 503 error")
		}
		if acc.ReservedByRootTask(rootID) != 0 {
			t.Fatalf("expected active reservation=0 after HTTP 503, got %d", acc.ReservedByRootTask(rootID))
		}
		tot := acc.TotalsByRootTask(rootID)
		if tot.UncertainTokens <= 0 {
			t.Fatalf("HTTP 503 after upstream processing must NOT be treated as proven zero-inference! got %+v", tot)
		}
	})

	t.Run("HTTP401And400GateRejectionsRecordedAsProvenNoInference", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"message":"invalid api key"}}`))
		}))
		defer srv.Close()

		acc := billing.NewUsageAccumulator(billing.DefaultCostTable())
		const rootID = "p104_401_no_inference"
		acc.SetTaskBudget(rootID, 5000)

		rt := agent.NewAgentRuntime(nil, capabilities.NewManager(), nil, nil)
		rt.SetUsageAccumulator(acc)

		cfg := agent.DefaultAgentRuntimeConfig()
		cfg.BaseURL = srv.URL + "/v1"
		cfg.APIKey = "bad-key"
		cfg.Model = "m-401"
		cfg.MaxOutputTokens = 256
		cfg.AutoRecoveryCycles = 0

		ctx := agent.WithUsageAttribution(context.Background(), rootID, rootID, "", "assistant")
		_, err := rt.CompleteText(ctx, rootID, cfg, "sys", "auth fail")
		if err == nil {
			t.Fatalf("expected HTTP 401 error")
		}
		events := acc.Events()
		if len(events) != 1 || events[0].UsageState != billing.UsageStateProvenNoInference || events[0].UncertainTokens != 0 || events[0].TotalTokens != 0 {
			t.Fatalf("HTTP 401 auth gate rejection must be PROVEN_NO_INFERENCE with UncertainTokens=0, got %+v", events)
		}
	})
}

// =============================================================================
// P1-05: Provider Quota Scope (Conservative Default, Explicit Groups, Modes & Pool Rotation)
// =============================================================================
func TestPhase1_1_P105_QuotaScopePoliciesAndCredentialPoolRotation(t *testing.T) {
	t.Run("ConservativeSharedQuotaWhenScopeUnknown", func(t *testing.T) {
		agent.ResetProviderRateLimiterForTest()
		defer agent.ResetProviderRateLimiterForTest()
		t.Setenv("TTG_RATE_LIMIT_LOCALHOST", "1")
		t.Setenv("TTG_PROVIDER_RPD", "2")

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			writeSSETextWithUsageAndID(w, "q1", "hq1", "OK", 20, 5, true)
		}))
		defer srv.Close()

		rt := agent.NewAgentRuntime(nil, capabilities.NewManager(), nil, nil)
		cfg1 := agent.DefaultAgentRuntimeConfig()
		cfg1.BaseURL = srv.URL + "/v1"
		cfg1.APIKey = "sk-unscoped-org-key-alpha"
		cfg1.Model = "shared-org-model"
		cfg1.MaxOutputTokens = 64

		cfg2 := cfg1
		cfg2.APIKey = "sk-unscoped-org-key-beta"

		for i := 0; i < 2; i++ {
			if _, err := rt.CompleteText(context.Background(), fmt.Sprintf("s_q_%d", i), cfg1, "sys", "hi"); err != nil {
				t.Fatalf("call %d failed unexpectedly: %v", i+1, err)
			}
		}
		_, err3 := rt.CompleteText(context.Background(), "s_q_3", cfg2, "sys", "hi")
		if err3 == nil || !strings.Contains(err3.Error(), "PROVIDER_DAILY_QUOTA_EXHAUSTED") {
			t.Fatalf("second API key without explicit distinct project/account scope bypassed RPD=2! err=%v", err3)
		}
	})

	t.Run("ExplicitSameQuotaGroupSharesQuotaWhileDistinctProjectsAreIndependent", func(t *testing.T) {
		agent.ResetProviderRateLimiterForTest()
		defer agent.ResetProviderRateLimiterForTest()
		t.Setenv("TTG_RATE_LIMIT_LOCALHOST", "1")
		t.Setenv("TTG_PROVIDER_RPD", "2")

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			writeSSETextWithUsageAndID(w, "q2", "hq2", "OK", 15, 5, true)
		}))
		defer srv.Close()

		rt := agent.NewAgentRuntime(nil, capabilities.NewManager(), nil, nil)
		projAKey1 := agent.DefaultAgentRuntimeConfig()
		projAKey1.BaseURL = srv.URL + "/v1"
		projAKey1.APIKey = "sk-projA-k1"
		projAKey1.Model = "gpt-4o-mini"
		projAKey1.QuotaGroup = "project-alpha"
		projAKey1.MaxOutputTokens = 64

		projAKey2 := projAKey1
		projAKey2.APIKey = "sk-projA-k2" // same QuotaGroup="project-alpha"

		projBKey1 := projAKey1
		projBKey1.APIKey = "sk-projB-k1"
		projBKey1.QuotaGroup = "project-beta" // distinct project!

		if _, err := rt.CompleteText(context.Background(), "pa_1", projAKey1, "sys", "1"); err != nil {
			t.Fatalf("projA key1 #1 failed: %v", err)
		}
		if _, err := rt.CompleteText(context.Background(), "pa_2", projAKey2, "sys", "2"); err != nil {
			t.Fatalf("projA key2 #2 failed: %v", err)
		}
		// 3rd call in project-alpha MUST hit RPD=2
		if _, err := rt.CompleteText(context.Background(), "pa_3", projAKey2, "sys", "3"); err == nil || !strings.Contains(err.Error(), "PROVIDER_DAILY_QUOTA_EXHAUSTED") {
			t.Fatalf("expected RPD=2 exhausted for shared QuotaGroup project-alpha, got %v", err)
		}
		// Independent QuotaGroup project-beta MUST still have its own RPD=2 quota!
		if _, err := rt.CompleteText(context.Background(), "pb_1", projBKey1, "sys", "1"); err != nil {
			t.Fatalf("distinct QuotaGroup project-beta was wrongly blocked by project-alpha exhaustion: %v", err)
		}
	})

	t.Run("ProviderWideAndHierarchicalQuotaModesShareAcrossModels", func(t *testing.T) {
		agent.ResetProviderRateLimiterForTest()
		defer agent.ResetProviderRateLimiterForTest()
		t.Setenv("TTG_RATE_LIMIT_LOCALHOST", "1")
		t.Setenv("TTG_PROVIDER_RPD", "2")

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			writeSSETextWithUsageAndID(w, "q3", "hq3", "OK", 15, 5, true)
		}))
		defer srv.Close()

		rt := agent.NewAgentRuntime(nil, capabilities.NewManager(), nil, nil)
		m1 := agent.DefaultAgentRuntimeConfig()
		m1.BaseURL = srv.URL + "/v1"
		m1.APIKey = "sk-shared"
		m1.Model = "tier-model-a"
		m1.QuotaGroup = "org-tier-1"
		m1.QuotaScopeMode = "hierarchical"
		m1.MaxOutputTokens = 64

		m2 := m1
		m2.Model = "tier-model-b" // different model, same org-tier-1 hierarchical group!

		if _, err := rt.CompleteText(context.Background(), "hm_1", m1, "sys", "1"); err != nil {
			t.Fatalf("model A call failed: %v", err)
		}
		if _, err := rt.CompleteText(context.Background(), "hm_2", m2, "sys", "2"); err != nil {
			t.Fatalf("model B call failed: %v", err)
		}
		if _, err := rt.CompleteText(context.Background(), "hm_3", m2, "sys", "3"); err == nil || !strings.Contains(err.Error(), "PROVIDER_DAILY_QUOTA_EXHAUSTED") {
			t.Fatalf("expected hierarchical group RPD=2 shared across models A & B, got %v", err)
		}
	})

	t.Run("CredentialPoolRotatesAcrossIndependentProjectQuotaGroups", func(t *testing.T) {
		agent.ResetProviderRateLimiterForTest()
		defer agent.ResetProviderRateLimiterForTest()
		t.Setenv("TTG_RATE_LIMIT_LOCALHOST", "1")
		t.Setenv("TTG_PROVIDER_RPD", "1")

		var seenAuth []string
		var mu sync.Mutex
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			seenAuth = append(seenAuth, r.Header.Get("Authorization"))
			mu.Unlock()
			writeSSETextWithUsageAndID(w, "pool-ok", "hpool", "POOL_ROTATED", 15, 5, true)
		}))
		defer srv.Close()

		pool := agent.NewCredentialPool("openai", agent.StrategyFillFirst, nil)
		pool.Add(agent.PooledCredential{
			ID:          "cred-p1",
			Label:       "Project 1",
			AccessToken: "sk-pool-proj1",
			QuotaGroup:  "pool-project-1",
		})
		pool.Add(agent.PooledCredential{
			ID:          "cred-p2",
			Label:       "Project 2",
			AccessToken: "sk-pool-proj2",
			QuotaGroup:  "pool-project-2",
		})

		rt := agent.NewAgentRuntime(nil, capabilities.NewManager(), nil, nil)
		rt.SetAccountPool("openai", pool)

		cfg := agent.DefaultAgentRuntimeConfig()
		cfg.ProviderID = "openai"
		cfg.BaseURL = srv.URL + "/v1"
		cfg.Model = "gpt-4o-mini"
		cfg.MaxOutputTokens = 64
		cfg.AutoRecoveryCycles = 0

		// Call 1 uses pool-project-1 (exhausting its RPD=1).
		if _, err := rt.CompleteText(context.Background(), "pool_1", cfg, "sys", "1"); err != nil {
			t.Fatalf("pool call 1 failed: %v", err)
		}
		// Call 2 hits RPD=1 on pool-project-1, marks pool-project-1 rate-limited, and fails over to pool-project-2!
		if _, err := rt.CompleteText(context.Background(), "pool_2", cfg, "sys", "2"); err != nil {
			t.Fatalf("pool call 2 failed to rotate to independent QuotaGroup pool-project-2: %v", err)
		}
		mu.Lock()
		gotAuth := append([]string(nil), seenAuth...)
		mu.Unlock()
		if len(gotAuth) != 2 || gotAuth[0] == gotAuth[1] {
			t.Fatalf("expected 2 calls across 2 distinct pooled credentials, got %v", gotAuth)
		}
	})
}

// =============================================================================
// P1-06: Workspace Generation Completeness (A->B, ABA A->B->A, Research Lab, Concurrent & Shutdown)
// =============================================================================
func TestPhase1_1_P106_WorkspaceGenerationCompletenessAndABAIsolation(t *testing.T) {
	isoHome := t.TempDir()
	t.Setenv("HOME", isoHome)
	t.Setenv("USERPROFILE", isoHome)
	t.Setenv("APPDATA", filepath.Join(isoHome, "AppData", "Roaming"))
	t.Setenv("LOCALAPPDATA", filepath.Join(isoHome, "AppData", "Local"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(isoHome, ".config"))

	wsA := t.TempDir()
	wsB := t.TempDir()
	_ = os.WriteFile(filepath.Join(wsA, "go.mod"), []byte("module example.local/wsa\n\ngo 1.22\n"), 0644)
	_ = os.WriteFile(filepath.Join(wsA, "main.go"), []byte("package main\nfunc main() {}\n"), 0644)
	_ = os.WriteFile(filepath.Join(wsB, "go.mod"), []byte("module example.local/wsb\n\ngo 1.22\n"), 0644)
	_ = os.WriteFile(filepath.Join(wsB, "main.go"), []byte("package main\nfunc main() {}\n"), 0644)

	app := NewApp()
	defer app.shutdown(context.Background())

	// Generation 1: Workspace A
	if err := app.SetWorkspace(wsA); err != nil {
		t.Fatalf("SetWorkspace(wsA): %v", err)
	}
	genA1 := app.currentWorkspaceGeneration()
	if err := app.SaveSession("sess_wsa_hist", "WSA Session"); err != nil {
		t.Fatalf("SaveSession wsA: %v", err)
	}
	_ = app.SaveMessage("msg_wsa_1", "sess_wsa_hist", "user", "WSA_UNIQUE_HISTORY_TOKEN", "{}")
	rtA1 := app.currentAgentRuntime()
	capA1 := app.capManager
	asstA1 := app.assistant()
	if err := asstA1.prepare(); err != nil {
		t.Fatalf("asstA1.prepare: %v", err)
	}

	// Generation 2: Switch A -> B
	if err := app.SetWorkspace(wsB); err != nil {
		t.Fatalf("SetWorkspace(wsB): %v", err)
	}
	genB2 := app.currentWorkspaceGeneration()
	if genB2 <= genA1 {
		t.Fatalf("expected generation to advance on A->B: genA1=%d genB2=%d", genA1, genB2)
	}
	if err := app.SaveSession("sess_wsb_secret", "WSB Secret Session"); err != nil {
		t.Fatalf("SaveSession wsB: %v", err)
	}
	_ = app.SaveMessage("msg_wsb_1", "sess_wsb_secret", "assistant", "WSB_CONFIDENTIAL_CROSS_WORKSPACE_TOKEN", "{}")

	// 1. Stale rtA1 SearchSessionHistory & SearchSessions MUST NOT read Workspace B!
	advRes, advErr := rtA1.SearchSessionHistory(context.Background(), agenttools.SessionSearchArgs{
		Query: "WSB_CONFIDENTIAL_CROSS_WORKSPACE_TOKEN",
		Limit: 5,
	})
	if advErr == nil || strings.Contains(advRes, "WSB_CONFIDENTIAL_CROSS_WORKSPACE_TOKEN") {
		t.Fatalf("CRITICAL P1-06 LEAK: stale runtime A1 retrieved Workspace B session data via SearchSessionHistory! res=%q err=%v", advRes, advErr)
	}
	legRes, legErr := rtA1.SearchSessions(context.Background(), "WSB_CONFIDENTIAL_CROSS_WORKSPACE_TOKEN", 5)
	if legErr == nil || strings.Contains(legRes, "WSB_CONFIDENTIAL_CROSS_WORKSPACE_TOKEN") {
		t.Fatalf("CRITICAL P1-06 LEAK: stale runtime A1 retrieved Workspace B session data via SearchSessions! res=%q err=%v", legRes, legErr)
	}

	// 2. Stale Research Lab tool from capA1 MUST be rejected while wsB is active!
	resCtx := capabilities.WithExecutionProfile(context.Background(), "sess_wsa_hist", "ide")
	if _, resErr := capA1.Execute(resCtx, "living_codebase_analyze", map[string]any{"target": "main.go"}); resErr == nil {
		t.Fatalf("expected stale capA1 living_codebase_analyze to be rejected after switch to wsB")
	}

	// 3. Stale assistantService A1 MUST be rejected while wsB is active!
	if _, snapErr := asstA1.snapshot("asst_stale_check"); snapErr == nil {
		t.Fatalf("expected closed/stale assistantService A1 snapshot to fail after switch to wsB")
	}

	// 4. Stale publishAgentEventForGeneration(genA1, wsA, ...) MUST NOT write into wsB!
	app.publishAgentEventForGeneration(genA1, wsA, agent.AgentEvent{
		Type:      "run_started",
		SessionID: "stale_genA1_run",
		Payload:   map[string]any{"model": "stale-model-a"},
	})
	dbB, relB, err := app.databaseForGeneration(genB2, wsB)
	if err != nil {
		t.Fatalf("databaseForGeneration(wsB): %v", err)
	}
	var leakedInB int
	_ = dbB.Conn().QueryRow(`SELECT COUNT(*) FROM harness_activity WHERE session_id = ?`, "stale_genA1_run").Scan(&leakedInB)
	relB()
	if leakedInB > 0 {
		t.Fatalf("CRITICAL P1-06 LEAK: stale genA1 event wrote %d row(s) into wsB harness_activity!", leakedInB)
	}

	// 5. ABA Transition: Switch B -> A (Generation 3)!
	if err := app.SetWorkspace(wsA); err != nil {
		t.Fatalf("SetWorkspace(wsA second time): %v", err)
	}
	genA3 := app.currentWorkspaceGeneration()
	if genA3 <= genB2 {
		t.Fatalf("expected ABA switch A->B->A to advance generation monotonically: genB2=%d genA3=%d", genB2, genA3)
	}
	// Even though activeWorkspace() is wsA again, genA1 callbacks/runtimes MUST STILL BE REJECTED!
	if _, abaSearchErr := rtA1.SearchSessions(context.Background(), "WSA_UNIQUE_HISTORY_TOKEN", 5); abaSearchErr == nil {
		t.Fatalf("ABA VIOLATION: stale genA1 runtime was allowed to query DB at genA3 after A->B->A!")
	}
	if _, abaResErr := capA1.Execute(resCtx, "living_codebase_analyze", map[string]any{"target": "main.go"}); abaResErr == nil {
		t.Fatalf("ABA VIOLATION: stale genA1 Research Lab tool was allowed to execute at genA3 after A->B->A!")
	}
	app.publishAgentEventForGeneration(genA1, wsA, agent.AgentEvent{
		Type:      "run_started",
		SessionID: "aba_stale_genA1_event",
		Payload:   map[string]any{"model": "aba-stale"},
	})
	dbA3, relA3, err := app.databaseForGeneration(genA3, wsA)
	if err != nil {
		t.Fatalf("databaseForGeneration(genA3, wsA): %v", err)
	}
	var leakedABA int
	_ = dbA3.Conn().QueryRow(`SELECT COUNT(*) FROM harness_activity WHERE session_id = ?`, "aba_stale_genA1_event").Scan(&leakedABA)
	relA3()
	if leakedABA > 0 {
		t.Fatalf("ABA VIOLATION: stale genA1 event wrote into genA3 wsA DB!")
	}

	// Current genA3 runtime MUST succeed cleanly on wsA!
	curRes, curErr := app.currentAgentRuntime().SearchSessions(context.Background(), "WSA_UNIQUE_HISTORY_TOKEN", 5)
	if curErr != nil || !strings.Contains(curRes, "WSA_UNIQUE_HISTORY_TOKEN") {
		t.Fatalf("expected active genA3 runtime to read wsA session history, got res=%q err=%v", curRes, curErr)
	}

	// 6. Concurrent SetWorkspace + callbacks + snapshot stress without deadlock, followed by shutdown!
	var wg sync.WaitGroup
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < 4; i++ {
				target := wsA
				if (worker+i)%2 == 1 {
					target = wsB
				}
				_ = app.SetWorkspace(target)
				gen := app.currentWorkspaceGeneration()
				app.publishAgentEventForGeneration(gen, target, agent.AgentEvent{
					Type:      "run_started",
					SessionID: fmt.Sprintf("conc_%d_%d", worker, i),
					Payload:   map[string]any{"model": "conc-m"},
				})
				if asst := app.assistant(); asst != nil {
					_, _ = asst.snapshot("asst_conc_probe")
				}
			}
		}(w)
	}
	wg.Wait()

	app.shutdown(context.Background())
	if _, _, postShutdownErr := app.database(); postShutdownErr == nil {
		t.Fatalf("expected database() to reject access after shutdown")
	}
	if setAfterShutErr := app.SetWorkspace(wsA); setAfterShutErr == nil {
		t.Fatalf("expected SetWorkspace after shutdown to reject cleanly")
	}
}

// =============================================================================
// P1-07: Complete Inference Call-Site Coverage (Probe, CallGenerationData, Media Image & Non-Inference)
// =============================================================================
func TestPhase1_1_P107_CompleteCallSiteCoverageAndMediaAccounting(t *testing.T) {
	t.Run("ModelProbeRoutedThroughPerAttemptAccountingAndLimiter", func(t *testing.T) {
		agent.ResetProviderRateLimiterForTest()
		defer agent.ResetProviderRateLimiterForTest()
		t.Setenv("TTG_RATE_LIMIT_LOCALHOST", "1")
		t.Setenv("TTG_PROVIDER_RPD", "1")

		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"probe-1","choices":[{"index":0,"message":{"role":"assistant","tool_calls":[{"id":"call_p1","type":"function","function":{"name":"ping_check","arguments":"{\"value\":\"ok\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":35,"completion_tokens":12,"total_tokens":47}}`))
		}))
		defer srv.Close()

		cand := liveModelCandidate{
			ID:      "probe-local-cand",
			Name:    "Probe Local",
			Model:   "probe-v1",
			BaseURL: srv.URL + "/v1",
			APIKey:  "sk-probe-key",
		}

		pr1 := probeLiveCandidate(cand)
		if !pr1.Reachable || !pr1.SupportsTools || pr1.TotalTokens != 47 {
			t.Fatalf("expected probe 1 to succeed with 47 tokens, got %+v", pr1)
		}

		pr2 := probeLiveCandidate(cand)
		if pr2.Reachable || !strings.Contains(pr2.Error, "PROVIDER_DAILY_QUOTA_EXHAUSTED") {
			t.Fatalf("probeLiveCandidate bypassed sharedProviderRateLimiter RPD=1! pr2=%+v hits=%d", pr2, hits.Load())
		}
		if hits.Load() != 1 {
			t.Fatalf("expected 1 physical HTTP hit under RPD=1, got %d", hits.Load())
		}
	})

	t.Run("CallGenerationDataTrackedInUsageAccumulatorAndLimiter", func(t *testing.T) {
		agent.ResetProviderRateLimiterForTest()
		defer agent.ResetProviderRateLimiterForTest()
		t.Setenv("TTG_RATE_LIMIT_LOCALHOST", "1")
		t.Setenv("TTG_PROVIDER_RPD", "1")

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("x-request-id", "gen-data-req-1")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"gen-1","object":"chat.completion","model":"gen-model-v1","choices":[{"index":0,"message":{"role":"assistant","content":"{\"patch\":\"ok\"}"},"finish_reason":"stop"}],"usage":{"prompt_tokens":40,"completion_tokens":15,"total_tokens":55}}`))
		}))
		defer srv.Close()

		acc := billing.NewUsageAccumulator(billing.DefaultCostTable())
		const rootID = "p107_gendata_root"
		acc.SetTaskBudget(rootID, 5000)

		cfg := agent.DefaultAgentRuntimeConfig()
		cfg.BaseURL = srv.URL + "/v1"
		cfg.APIKey = "sk-gen-key"
		cfg.Model = "gen-model-v1"
		cfg.MaxOutputTokens = 128

		ctx := agent.WithUsageAccumulator(context.Background(), acc)
		ctx = agent.WithUsageAttribution(ctx, rootID, rootID, "exp_1", "controlled_experiment")

		cfg.FallbackModels = nil
		cfg.SubagentModel = nil
		guard := phase1GuardFunc{before: func(_ context.Context, _ *http.Request) error { return nil }}
		res, err := agent.CallGenerationData(ctx, cfg, "system rules", "data payload", guard)
		if err != nil || res.PromptTokens == nil || *res.PromptTokens != 40 || res.CompletionTokens == nil || *res.CompletionTokens != 15 {
			t.Fatalf("CallGenerationData #1 failed: res=%+v err=%v", res, err)
		}
		events := acc.Events()
		if len(events) != 1 || events[0].TotalTokens != 55 || events[0].UsageState != billing.UsageStateConfirmedComplete {
			t.Fatalf("expected CallGenerationData to record 1 CONFIRMED_COMPLETE UsageRecord with 55 tokens, got %+v", events)
		}

		// 2nd call MUST hit RPD=1 on sharedProviderRateLimiter!
		if _, err2 := agent.CallGenerationData(ctx, cfg, "system rules", "data payload 2", guard); err2 == nil || !strings.Contains(err2.Error(), "PROVIDER_DAILY_QUOTA_EXHAUSTED") {
			t.Fatalf("expected CallGenerationData #2 blocked by RPD=1, got %v", err2)
		}
	})

	t.Run("GenerateImageRecordsTruthfulNonTokenMediaAttemptWithoutFakeTokens", func(t *testing.T) {
		agent.ResetProviderRateLimiterForTest()
		defer agent.ResetProviderRateLimiterForTest()

		isoHome := t.TempDir()
		t.Setenv("HOME", isoHome)
		t.Setenv("USERPROFILE", isoHome)
		t.Setenv("APPDATA", filepath.Join(isoHome, "AppData", "Roaming"))
		t.Setenv("LOCALAPPDATA", filepath.Join(isoHome, "AppData", "Local"))
		t.Setenv("XDG_CONFIG_HOME", filepath.Join(isoHome, ".config"))
		ws := t.TempDir()
		_ = os.WriteFile(filepath.Join(ws, "go.mod"), []byte("module example.local/img\n\ngo 1.22\n"), 0644)

		tinyPNG, _ := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII=")
		imgSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"b64_json":"` + base64.StdEncoding.EncodeToString(tinyPNG) + `"}]}`))
		}))
		defer imgSrv.Close()

		app := NewApp()
		defer app.shutdown(context.Background())
		if err := app.SetWorkspace(ws); err != nil {
			t.Fatalf("SetWorkspace: %v", err)
		}
		app.AddAIModel(agent.MultiAIConfig{
			ID:         "img-route-1",
			Name:       "Local Image Gen",
			Model:      "gpt-image-1",
			ProviderID: "openai",
			BaseURL:    imgSrv.URL + "/v1",
			APIKey:     "sk-img-test",
			QuotaGroup: "media-proj-1",
		})
		if err := app.SaveSetting("assistant_image_model", "img-route-1"); err != nil {
			t.Fatalf("SaveSetting: %v", err)
		}

		ctx := agent.WithUsageAttribution(context.Background(), "root_img_1", "root_img_1", "", "assistant")
		out, err := app.capManager.ExecuteUserAction(ctx, "generate_image", map[string]any{
			"prompt":      "minimal architecture icon",
			"output_path": "out_icon.png",
		})
		if err != nil || !strings.Contains(out, "succeeded") {
			t.Fatalf("generate_image failed: out=%q err=%v", out, err)
		}

		events := app.usageAcc.Events()
		if len(events) != 1 {
			t.Fatalf("expected 1 media UsageRecord in usageAcc, got %d: %+v", len(events), events)
		}
		ev := events[0]
		if ev.UsageUnit != "image" || ev.MediaCount != 1 || ev.UsageState != billing.UsageStateNonTokenMedia || ev.TotalTokens != 0 || ev.UncertainTokens != 0 {
			t.Fatalf("expected truthful non-token media accounting (unit=image, count=1, tokens=0), got %+v", ev)
		}

		// Also verify non-inference provider metadata call (FetchAvailableModels) creates ZERO token billing events!
		metaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"id":"m1"},{"id":"m2"}]}`))
		}))
		defer metaSrv.Close()
		models, metaErr := app.FetchAvailableModels(metaSrv.URL+"/v1", "sk-meta")
		if metaErr != nil || len(models) != 2 {
			t.Fatalf("FetchAvailableModels failed: models=%v err=%v", models, metaErr)
		}
		if len(app.usageAcc.Events()) != 1 {
			t.Fatalf("non-inference FetchAvailableModels must NOT record fake token billing events! events=%+v", app.usageAcc.Events())
		}
	})
}
