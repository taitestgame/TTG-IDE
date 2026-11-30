package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"ttgide/internal/agent/billing"
)

// TestPhase1_2_ArchitectRepro_Task1_RPD1_RedirectHopBypass verifies Task 1:
// Under RPD=1, a server returning HTTP 307 NEVER causes more than 1 physical HTTP request,
// both under the default redirect-blocked policy and when AllowedRedirectHosts explicitly authorizes
// the redirect destination (where Hop 2 must pass per-hop limiter admission).
func TestPhase1_2_ArchitectRepro_Task1_RPD1_RedirectHopBypass(t *testing.T) {
	t.Run("DefaultPolicyBlocksRedirectAndEnforcesRPD1", func(t *testing.T) {
		ResetProviderRateLimiterForTest()
		defer ResetProviderRateLimiterForTest()
		t.Setenv("TTG_RATE_LIMIT_LOCALHOST", "1")
		t.Setenv("TTG_PROVIDER_RPD", "1")
		t.Setenv("TTG_PROVIDER_CONCURRENCY", "1")

		var physicalHits atomic.Int32
		mux := http.NewServeMux()
		mux.HandleFunc("/v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
			physicalHits.Add(1)
			http.Redirect(w, r, "/v1/redirected-completions", http.StatusTemporaryRedirect)
		})
		mux.HandleFunc("/v1/redirected-completions", func(w http.ResponseWriter, r *http.Request) {
			physicalHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"rpd-bypass","choices":[{"index":0,"message":{"role":"assistant","content":"BYPASSED"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`))
		})
		srv := httptest.NewServer(mux)
		defer srv.Close()

		acc := billing.NewUsageAccumulator(billing.DefaultCostTable())
		const rootID = "repro_task1_rpd1_default"
		acc.SetTaskBudget(rootID, 5000)

		cfg := DefaultAgentRuntimeConfig()
		cfg.BaseURL = srv.URL + "/v1"
		cfg.APIKey = "sk-test"
		cfg.Model = "rpd1-model"
		cfg.MaxOutputTokens = 64

		ctx := WithUsageAttribution(context.Background(), rootID, rootID, "", "assistant")
		cbs := modelCallbacks{
			ActiveSessionID: rootID,
			Logical:         newModelLogicalCallState(ctx, rootID, cfg, acc, nil),
		}
		payload := []byte(`{"model":"rpd1-model","messages":[{"role":"user","content":"hi"}],"max_tokens":64}`)
		endpoint := srv.URL + "/v1/chat/completions"

		_, resp1, err1 := doTrackedModelAttempt(ctx, cfg, "openai-compatible", rootID, &cbs, endpoint, payload, 0, 64, func(reqCtx context.Context) (*http.Request, error) {
			return http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, bytes.NewReader(payload))
		})
		if resp1 != nil {
			_ = resp1.Body.Close()
		}
		if err1 == nil || !strings.Contains(err1.Error(), "MODEL_INFERENCE_REDIRECT_BLOCKED") {
			t.Fatalf("expected MODEL_INFERENCE_REDIRECT_BLOCKED by default, got %v", err1)
		}
		if got := physicalHits.Load(); got != 1 {
			t.Fatalf("RPD=1 violated: physicalHits=%d (want 1)", got)
		}
		if acc.ReservedByRootTask(rootID) != 0 {
			t.Fatalf("reservation leaked after redirect block: %d", acc.ReservedByRootTask(rootID))
		}
		events := acc.Events()
		if len(events) != 1 || events[0].PhysicalHops != 1 || events[0].AdmittedHops != 1 || events[0].RedirectCount != 1 || events[0].UncertainTokens <= 0 {
			t.Fatalf("expected Hop 1 usage uncertainty preserved with PhysicalHops=1, AdmittedHops=1, RedirectCount=1, got %+v", events)
		}

		// Subsequent request MUST fail pre-dispatch with PROVIDER_DAILY_QUOTA_EXHAUSTED (0 extra hits).
		cbs2 := modelCallbacks{
			ActiveSessionID: rootID,
			Logical:         newModelLogicalCallState(ctx, rootID, cfg, acc, nil),
		}
		_, resp2, err2 := doTrackedModelAttempt(ctx, cfg, "openai-compatible", rootID, &cbs2, endpoint, payload, 0, 64, func(reqCtx context.Context) (*http.Request, error) {
			return http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, bytes.NewReader(payload))
		})
		if resp2 != nil {
			_ = resp2.Body.Close()
		}
		if !errors.Is(err2, ErrProviderDailyQuotaExhausted) {
			t.Fatalf("expected ErrProviderDailyQuotaExhausted on Request 2, got %v", err2)
		}
		if got := physicalHits.Load(); got != 1 {
			t.Fatalf("expected total physicalHits=1 across both requests under RPD=1, got %d", got)
		}
	})

	t.Run("ExplicitlyAuthorizedRedirectStillEnforcesPerHopRPD1AndNoSemaphoreLeak", func(t *testing.T) {
		ResetProviderRateLimiterForTest()
		defer ResetProviderRateLimiterForTest()
		t.Setenv("TTG_RATE_LIMIT_LOCALHOST", "1")
		t.Setenv("TTG_PROVIDER_RPD", "1")
		t.Setenv("TTG_PROVIDER_CONCURRENCY", "1")

		var hop1Hits, hop2Hits atomic.Int32
		mux := http.NewServeMux()
		mux.HandleFunc("/v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
			hop1Hits.Add(1)
			http.Redirect(w, r, "/v1/redirected-completions", http.StatusTemporaryRedirect)
		})
		mux.HandleFunc("/v1/redirected-completions", func(w http.ResponseWriter, r *http.Request) {
			hop2Hits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"hop2","choices":[{"index":0,"message":{"role":"assistant","content":"HOP2"},"finish_reason":"stop"}]}`))
		})
		srv := httptest.NewServer(mux)
		defer srv.Close()

		acc := billing.NewUsageAccumulator(billing.DefaultCostTable())
		const rootID = "repro_task1_rpd1_authorized"
		acc.SetTaskBudget(rootID, 5000)

		cfg := DefaultAgentRuntimeConfig()
		cfg.BaseURL = srv.URL + "/v1"
		cfg.APIKey = "sk-test"
		cfg.Model = "rpd1-auth-model"
		cfg.MaxOutputTokens = 64
		cfg.AllowedRedirectHosts = []string{strings.TrimPrefix(srv.URL, "http://")}

		ctx := WithUsageAttribution(context.Background(), rootID, rootID, "", "assistant")
		cbs := modelCallbacks{
			ActiveSessionID: rootID,
			Logical:         newModelLogicalCallState(ctx, rootID, cfg, acc, nil),
		}
		payload := []byte(`{"model":"rpd1-auth-model","messages":[{"role":"user","content":"hi"}],"max_tokens":64}`)
		endpoint := srv.URL + "/v1/chat/completions"

		// Even though AllowedRedirectHosts authorizes the redirect, Hop 2 MUST fail per-hop RPD=1 admission BEFORE touching Hop 2!
		_, resp1, err1 := doTrackedModelAttempt(ctx, cfg, "openai-compatible", rootID, &cbs, endpoint, payload, 0, 64, func(reqCtx context.Context) (*http.Request, error) {
			return http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, bytes.NewReader(payload))
		})
		if resp1 != nil {
			_ = resp1.Body.Close()
		}
		if !errors.Is(err1, ErrProviderDailyQuotaExhausted) {
			t.Fatalf("expected Hop 2 blocked by per-hop RPD=1 admission (ErrProviderDailyQuotaExhausted), got %v", err1)
		}
		if hop1Hits.Load() != 1 || hop2Hits.Load() != 0 {
			t.Fatalf("expected hop1Hits=1 and hop2Hits=0 under RPD=1, got hop1=%d hop2=%d", hop1Hits.Load(), hop2Hits.Load())
		}
		if acc.ReservedByRootTask(rootID) != 0 {
			t.Fatalf("reservation leaked: %d", acc.ReservedByRootTask(rootID))
		}

		// Raise RPD to 3 (same bucket, maxConcurrent=1): proves Hop 1 semaphore (inFlight) was NOT leaked!
		t.Setenv("TTG_PROVIDER_RPD", "3")
		cbs2 := modelCallbacks{
			ActiveSessionID: rootID,
			Logical:         newModelLogicalCallState(ctx, rootID, cfg, acc, nil),
		}
		att2, resp2, err2 := doTrackedModelAttempt(ctx, cfg, "openai-compatible", rootID, &cbs2, endpoint, payload, 0, 64, func(reqCtx context.Context) (*http.Request, error) {
			return http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, bytes.NewReader(payload))
		})
		if err2 != nil {
			t.Fatalf("expected 2-hop attempt to succeed once RPD=3 (proving 0 semaphore leak under maxConcurrent=1), got %v", err2)
		}
		att2.FinishResponse(&streamAttemptCapture{
			Usage: ModelUsage{UsageProvided: true, PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15},
		}, nil, nil)
		_ = resp2.Body.Close()

		// Hop 1 of req1 (1) + Hop 1 & Hop 2 of req2 (2) = 3 total physical hops == RPD=3!
		// Therefore a 3rd logical call MUST now hit RPD=3!
		cbs3 := modelCallbacks{
			ActiveSessionID: rootID,
			Logical:         newModelLogicalCallState(ctx, rootID, cfg, acc, nil),
		}
		_, _, err3 := doTrackedModelAttempt(ctx, cfg, "openai-compatible", rootID, &cbs3, endpoint, payload, 0, 64, func(reqCtx context.Context) (*http.Request, error) {
			return http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, bytes.NewReader(payload))
		})
		if !errors.Is(err3, ErrProviderDailyQuotaExhausted) {
			t.Fatalf("expected RPD=3 exhausted after 1 + 2 = 3 physical HTTP hops, got %v", err3)
		}
	})
}

// TestPhase1_2_ArchitectRepro_Task2_ToolSchemaInlineDataExample verifies Task 2:
// Media exclusion recognizes ONLY genuine multimodal user message envelope blocks across the 4 supported
// protocols, and NEVER strips tool schemas, JSON Schema examples, tool arguments, tool outputs,
// structured output schemas, or arbitrary non-envelope JSON fields.
func TestPhase1_2_ArchitectRepro_Task2_ToolSchemaInlineDataExample(t *testing.T) {
	t.Run("Exact8319ByteToolSchemaExampleInlineDataReturns8319And0Images", func(t *testing.T) {
		prefix := `{"messages":[{"role":"user","content":"hello!!"}],"tools":[{"function":{"parameters":{"example":{"inlineData":{"data":"`
		suffix := `"}}}}}]}`
		exampleData := strings.Repeat("A", 8192)
		payload := []byte(prefix + exampleData + suffix)
		if len(payload) != 8319 {
			t.Fatalf("fixture sanity check failed: expected 8319 bytes, got %d", len(payload))
		}

		textBytes, detectedImages := measureWirePayloadMedia(payload)
		if textBytes != 8319 || detectedImages != 0 {
			t.Fatalf("payload=%d textBytes=%d (want 8319) detectedImages=%d (want 0)",
				len(payload), textBytes, detectedImages)
		}
	})

	t.Run("AllNonMediaLocationsPreservedWhile4ProtocolEnvelopesDetected", func(t *testing.T) {
		fakeB64 := strings.Repeat("Q", 4096)
		fakeDataURI := "data:image/png;base64," + fakeB64

		// 1. Non-media traps: Gemini tool schema, Anthropic tool_result inside user role, OpenAI structured output schema,
		//    OpenAI Responses function_call_output, and arbitrary JSON object without message envelope.
		nonMediaFixtures := map[string]map[string]any{
			"gemini_tool_declaration_and_function_response": {
				"contents": []any{
					map[string]any{
						"role": "user",
						"parts": []any{
							map[string]any{
								"functionResponse": map[string]any{
									"name": "read_screenshot_meta",
									"response": map[string]any{
										"inlineData": map[string]any{"mimeType": "image/png", "data": fakeB64},
									},
								},
							},
						},
					},
				},
				"tools": []any{
					map[string]any{
						"functionDeclarations": []any{
							map[string]any{
								"name": "upload_asset",
								"parameters": map[string]any{
									"type": "OBJECT",
									"example": map[string]any{
										"inlineData": map[string]any{"mimeType": "image/png", "data": fakeB64},
									},
								},
							},
						},
					},
				},
			},
			"anthropic_tool_result_inside_user_turn_and_tool_use": {
				"model": "claude-sonnet-4-0",
				"messages": []any{
					map[string]any{
						"role": "assistant",
						"content": []any{
							map[string]any{
								"type": "tool_use",
								"id":   "toolu_01",
								"name": "inspect_blob",
								"input": map[string]any{
									"type":   "image",
									"source": map[string]any{"type": "base64", "media_type": "image/png", "data": fakeB64},
								},
							},
						},
					},
					map[string]any{
						"role": "user",
						"content": []any{
							map[string]any{
								"type":        "tool_result",
								"tool_use_id": "toolu_01",
								"content": []any{
									map[string]any{
										"type":   "image",
										"source": map[string]any{"type": "base64", "media_type": "image/png", "data": fakeB64},
									},
								},
							},
						},
					},
				},
			},
			"openai_structured_output_schema_and_tool_role": {
				"model": "gpt-4o",
				"messages": []any{
					map[string]any{"role": "user", "content": "Format JSON"},
					map[string]any{
						"role":         "tool",
						"tool_call_id": "call_1",
						"content": []any{
							map[string]any{"type": "image_url", "image_url": map[string]any{"url": fakeDataURI}},
						},
					},
				},
				"response_format": map[string]any{
					"type": "json_schema",
					"json_schema": map[string]any{
						"name": "vision_example",
						"schema": map[string]any{
							"type": "object",
							"example": map[string]any{
								"type":      "image_url",
								"image_url": map[string]any{"url": fakeDataURI},
							},
						},
					},
				},
			},
			"openai_responses_function_call_output_and_text_format": {
				"model": "gpt-4.1",
				"input": []any{
					map[string]any{
						"type":    "function_call_output",
						"call_id": "call_r1",
						"output":  fakeDataURI,
						"content": []any{
							map[string]any{"type": "input_image", "image_url": fakeDataURI},
						},
					},
				},
				"text": map[string]any{
					"format": map[string]any{
						"type": "json_schema",
						"schema": map[string]any{
							"example": map[string]any{"type": "input_image", "image_url": fakeDataURI},
						},
					},
				},
			},
			"arbitrary_non_envelope_json": {
				"inlineData": map[string]any{"mimeType": "image/png", "data": fakeB64},
				"type":       "image",
				"source":     map[string]any{"type": "base64", "media_type": "image/png", "data": fakeB64},
			},
		}

		for name, obj := range nonMediaFixtures {
			raw, err := json.Marshal(obj)
			if err != nil {
				t.Fatalf("marshal %s: %v", name, err)
			}
			tb, imgs := measureWirePayloadMedia(raw)
			if tb != len(raw) || imgs != 0 {
				t.Fatalf("fixture %s falsely matched media! len=%d textBytes=%d imgs=%d", name, len(raw), tb, imgs)
			}
		}

		// 2. Mixed payload: 1 genuine OpenAI Responses input_image (1024B) + 8192B tool schema example -> subtracts ONLY 1024B!
		realImg := strings.Repeat("R", 1024)
		mixedResponses, _ := json.Marshal(map[string]any{
			"model": "gpt-4.1",
			"input": []any{
				map[string]any{
					"type": "message",
					"role": "user",
					"content": []any{
						map[string]any{"type": "input_text", "text": "Inspect this UI"},
						map[string]any{"type": "input_image", "image_url": "data:image/png;base64," + realImg},
					},
				},
			},
			"tools": []any{
				map[string]any{
					"type": "function",
					"name": "mock_tool",
					"parameters": map[string]any{
						"type": "object",
						"example": map[string]any{
							"inlineData": map[string]any{"mimeType": "image/png", "data": strings.Repeat("S", 8192)},
						},
					},
				},
			},
		})
		gotText, gotImgs := measureWirePayloadMedia(mixedResponses)
		wantText := len(mixedResponses) - len(realImg)
		if gotText != wantText || gotImgs != 1 {
			t.Fatalf("mixed Responses payload mismatch: total=%d gotText=%d (want %d) gotImgs=%d (want 1)",
				len(mixedResponses), gotText, wantText, gotImgs)
		}
	})
}

// TestPhase1_2_ArchitectRepro_Task3_PartialErrorUsageAndHTTP503Allowance verifies Task 3:
// Partial usage (input-only & output-only), explicit zero, total-only, negative/malformed usage,
// HTTP 503 allowance preservation, and gateway HTML error safety.
func TestPhase1_2_ArchitectRepro_Task3_PartialErrorUsageAndHTTP503Allowance(t *testing.T) {
	prevReasoning := CurrentReasoningSettings()
	SetReasoningSettings(ReasoningSettings{Global: "low"}) // +512 reasoning allowance
	defer SetReasoningSettings(prevReasoning)

	runHTTPErrorCase := func(t *testing.T, status int, rawBody string, maxOut int) billing.UsageRecord {
		t.Helper()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(rawBody))
		}))
		defer srv.Close()

		acc := billing.NewUsageAccumulator(billing.DefaultCostTable())
		const rootID = "task3_case"
		acc.SetTaskBudget(rootID, 20000)

		cfg := DefaultAgentRuntimeConfig()
		cfg.BaseURL = srv.URL + "/v1"
		cfg.APIKey = "sk-test"
		cfg.Model = "m-task3"
		cfg.MaxOutputTokens = maxOut

		ctx := WithUsageAttribution(context.Background(), rootID, rootID, "", "assistant")
		cbs := modelCallbacks{
			ActiveSessionID: rootID,
			Logical:         newModelLogicalCallState(ctx, rootID, cfg, acc, nil),
		}
		payload := []byte(`{"model":"m-task3","messages":[{"role":"user","content":"compute"}],"max_tokens":256}`)
		endpoint := srv.URL + "/v1/chat/completions"

		att, _, err := doTrackedModelAttempt(ctx, cfg, "openai-compatible", rootID, &cbs, endpoint, payload, 0, maxOut, func(reqCtx context.Context) (*http.Request, error) {
			return http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, bytes.NewReader(payload))
		})
		if err != nil {
			t.Fatalf("unexpected doTrackedModelAttempt error: %v", err)
		}
		att.FinishHTTPError(status, []byte(rawBody), 0, false, false)
		events := acc.Events()
		if len(events) != 1 {
			t.Fatalf("expected 1 UsageRecord, got %d", len(events))
		}
		return events[0]
	}

	t.Run("1_InputOnlyErrorUsageIsConfirmedPartialWithoutDoubleCountingInput", func(t *testing.T) {
		ev := runHTTPErrorCase(t, http.StatusServiceUnavailable, `{"error":{"message":"upstream failed"},"usage":{"prompt_tokens":80}}`, 256)
		wantUncertain := int64(256 + 512) // estOutput + estReasoning ONLY (80 confirmed input NOT added!)
		if ev.UsageState != billing.UsageStateConfirmedPartial || !ev.PartialUsage || ev.InputTokens != 80 || ev.OutputTokens != 0 || ev.TotalTokens != 80 || ev.UncertainTokens != wantUncertain {
			t.Fatalf("input-only partial mismatch: state=%q partial=%v in=%d out=%d tot=%d uncertain=%d (want %d)",
				ev.UsageState, ev.PartialUsage, ev.InputTokens, ev.OutputTokens, ev.TotalTokens, ev.UncertainTokens, wantUncertain)
		}
	})

	t.Run("2_OutputOnlyErrorUsageIsConfirmedPartialWithoutDoubleCountingOutput", func(t *testing.T) {
		ev := runHTTPErrorCase(t, http.StatusServiceUnavailable, `{"error":{"message":"partial"},"usage":{"completion_tokens":35}}`, 256)
		wantUncertain := int64(ev.EstimatedInputTokens + 512) // estInput + estReasoning ONLY!
		if ev.UsageState != billing.UsageStateConfirmedPartial || !ev.PartialUsage || ev.InputTokens != 0 || ev.OutputTokens != 35 || ev.TotalTokens != 35 || ev.UncertainTokens != wantUncertain {
			t.Fatalf("output-only partial mismatch: state=%q partial=%v in=%d out=%d tot=%d uncertain=%d (want %d)",
				ev.UsageState, ev.PartialUsage, ev.InputTokens, ev.OutputTokens, ev.TotalTokens, ev.UncertainTokens, wantUncertain)
		}
	})

	t.Run("3_ExplicitFullZeroUsageIsConfirmedCompleteWithZeroUncertainty", func(t *testing.T) {
		ev := runHTTPErrorCase(t, http.StatusBadRequest, `{"error":{"message":"validation rejected"},"usage":{"prompt_tokens":0,"completion_tokens":0,"total_tokens":0}}`, 256)
		if ev.UsageState != billing.UsageStateConfirmedComplete || ev.PartialUsage || ev.TotalTokens != 0 || ev.UncertainTokens != 0 {
			t.Fatalf("explicit zero usage mismatch: %+v", ev)
		}
	})

	t.Run("4_TotalOnlyUsageIsConfirmedComplete", func(t *testing.T) {
		ev := runHTTPErrorCase(t, http.StatusServiceUnavailable, `{"error":{"message":"aborted"},"usage":{"total_tokens":120}}`, 256)
		if ev.UsageState != billing.UsageStateConfirmedComplete || ev.PartialUsage || ev.TotalTokens != 120 || ev.UncertainTokens != 0 {
			t.Fatalf("total-only usage mismatch: %+v", ev)
		}
	})

	t.Run("5_HTTP503WithoutUsageRetainsFullInputOutputAndReasoningAllowance", func(t *testing.T) {
		ev := runHTTPErrorCase(t, http.StatusServiceUnavailable, `{"error":{"message":"upstream overloaded"}}`, 300)
		wantMinUncertain := int64(ev.EstimatedInputTokens + 300 + 512)
		if ev.UsageState != billing.UsageStateUnknownUsage || ev.TotalTokens != 0 || ev.UncertainTokens < wantMinUncertain {
			t.Fatalf("HTTP 503 dropped output/reasoning allowance! state=%q tot=%d uncertain=%d want>=%d",
				ev.UsageState, ev.TotalTokens, ev.UncertainTokens, wantMinUncertain)
		}
	})

	t.Run("6_NegativeAndInconsistentUsageRejectedAsUnknownUsage", func(t *testing.T) {
		malformedBodies := []string{
			`{"error":{"message":"bad"},"usage":{"prompt_tokens":-5,"completion_tokens":10}}`,
			`{"error":{"message":"bad"},"usage":{"prompt_tokens":10,"completion_tokens":-1}}`,
			`{"error":{"message":"bad"},"usage":{"total_tokens":-20}}`,
			`{"error":{"message":"bad"},"usage":{"prompt_tokens":80,"completion_tokens":40,"total_tokens":50}}`,
			`{"error":{"message":"bad"},"usage":"not-an-object"}`,
		}
		for _, body := range malformedBodies {
			ev := runHTTPErrorCase(t, http.StatusServiceUnavailable, body, 200)
			if ev.UsageProvided || ev.UsageState != billing.UsageStateUnknownUsage || ev.InputTokens != 0 || ev.OutputTokens != 0 || ev.TotalTokens != 0 || ev.UncertainTokens < int64(ev.EstimatedInputTokens+200+512) {
				t.Fatalf("malformed usage body %s was not rejected cleanly: %+v", body, ev)
			}
		}
	})

	t.Run("7_ReverseProxyHTML400NotTrustedAsProvenNoInference", func(t *testing.T) {
		ev := runHTTPErrorCase(t, http.StatusBadRequest, `<html><head><title>400 Upstream Proxy Error</title></head><body>Proxy failed after dispatch</body></html>`, 200)
		if ev.UsageState != billing.UsageStateUnknownUsage || ev.UncertainTokens <= 0 {
			t.Fatalf("HTML reverse-proxy 400 must be UNKNOWN_USAGE (not PROVEN_NO_INFERENCE), got %+v", ev)
		}
	})
}

// TestPhase1_2_Task4_FiveQuotaScopeModesDistinctAndValidated verifies that all 5 canonical
// QuotaScopeMode values resolve to distinct, documented bucket topologies without silent aliasing,
// and that unrecognized mode strings are rejected explicitly.
func TestPhase1_2_Task4_FiveQuotaScopeModesDistinctAndValidated(t *testing.T) {
	baseCfg := DefaultAgentRuntimeConfig()
	baseCfg.BaseURL = "https://api.example.com/v1"
	baseCfg.ProviderID = "openai"
	baseCfg.QuotaGroup = "proj-alpha"
	baseCfg.Model = "gpt-4.1"

	seenPrimary := map[string]string{}
	modes := []struct {
		mode     string
		wantKeys []string
	}{
		{
			mode:     QuotaScopeModelScoped,
			wantKeys: []string{"api.example.com|group:proj-alpha|gpt-4.1"},
		},
		{
			mode:     QuotaScopeAccountProject,
			wantKeys: []string{"api.example.com|account_project:proj-alpha|*"},
		},
		{
			mode:     QuotaScopeSharedGroup,
			wantKeys: []string{"shared_group|proj-alpha|*"},
		},
		{
			mode:     QuotaScopeProviderWide,
			wantKeys: []string{"api.example.com|provider_wide|*"},
		},
		{
			mode:     QuotaScopeHierarchical,
			wantKeys: []string{"api.example.com|group:proj-alpha|*", "api.example.com|group:proj-alpha|gpt-4.1"},
		},
	}

	for _, tc := range modes {
		cfg := baseCfg
		cfg.QuotaScopeMode = tc.mode
		keys, canon, _, err := DescribeQuotaScopeBuckets(cfg)
		if err != nil {
			t.Fatalf("DescribeQuotaScopeBuckets(%q) unexpected error: %v", tc.mode, err)
		}
		if canon != tc.mode {
			t.Fatalf("expected canonical mode %q, got %q", tc.mode, canon)
		}
		sig := strings.Join(keys, " -> ")
		wantSig := strings.Join(tc.wantKeys, " -> ")
		if sig != wantSig {
			t.Fatalf("mode %q bucket signature=%q, want %q", tc.mode, sig, wantSig)
		}
		if prev, dup := seenPrimary[sig]; dup {
			t.Fatalf("mode %q silently aliased bucket topology of %q (%s)", tc.mode, prev, sig)
		}
		seenPrimary[sig] = tc.mode
	}

	// Verify unknown QuotaScopeMode is rejected explicitly by both DescribeQuotaScopeBuckets and AcquireAttempt.
	badCfg := baseCfg
	badCfg.QuotaScopeMode = "undocumented_alias_mode"
	if _, _, _, err := DescribeQuotaScopeBuckets(badCfg); err == nil || !strings.Contains(err.Error(), "INVALID_QUOTA_SCOPE_MODE") {
		t.Fatalf("expected INVALID_QUOTA_SCOPE_MODE from DescribeQuotaScopeBuckets, got %v", err)
	}
	if _, err := globalProviderLimiter.AcquireAttempt(context.Background(), quotaScopeFromConfig(badCfg), 100); err == nil || !strings.Contains(err.Error(), "INVALID_QUOTA_SCOPE_MODE") {
		t.Fatalf("expected INVALID_QUOTA_SCOPE_MODE from AcquireAttempt, got %v", err)
	}
}
