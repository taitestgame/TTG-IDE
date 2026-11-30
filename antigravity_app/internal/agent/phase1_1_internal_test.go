package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"ttgide/internal/agent/billing"
	"ttgide/internal/capabilities"
)

// TestPhase1_1_P101_HTTPSDowngradeBlockedEvenWhenHostExplicitlyAllowed verifies over a real
// TLS server -> plain HTTP server redirect that HTTPS->HTTP downgrades are rejected before
// contacting the plain HTTP server even when the destination host is in AllowedRedirectHosts.
func TestPhase1_1_P101_HTTPSDowngradeBlockedEvenWhenHostExplicitlyAllowed(t *testing.T) {
	var insecureHits atomic.Int32
	insecureDest := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		insecureHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"dg","choices":[{"index":0,"message":{"role":"assistant","content":"INSECURE"}}],"usage":{"prompt_tokens":5,"completion_tokens":2,"total_tokens":7}}`))
	}))
	defer insecureDest.Close()

	tlsOrigin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, insecureDest.URL+"/v1/chat/completions", http.StatusTemporaryRedirect)
	}))
	defer tlsOrigin.Close()

	if tlsTr, ok := tlsOrigin.Client().Transport.(*http.Transport); ok {
		transportPoolMu.Lock()
		prevDirect, hadPrev := transportCache["direct"]
		transportCache["direct"] = tlsTr.Clone()
		transportPoolMu.Unlock()
		defer func() {
			transportPoolMu.Lock()
			if hadPrev {
				transportCache["direct"] = prevDirect
			} else {
				delete(transportCache, "direct")
			}
			transportPoolMu.Unlock()
		}()
	}

	rt := NewAgentRuntime(nil, capabilities.NewManager(), nil, nil)
	cfg := DefaultAgentRuntimeConfig()
	cfg.BaseURL = tlsOrigin.URL + "/v1"
	cfg.APIKey = "sk-tls-secret"
	cfg.Model = "tls-model"
	cfg.AllowedRedirectHosts = []string{strings.TrimPrefix(insecureDest.URL, "http://")}

	_, err := rt.CompleteText(context.Background(), "sess_https_downgrade", cfg, "sys", "secret prompt")
	if err == nil || !strings.Contains(err.Error(), "MODEL_REDIRECT_SCHEME_DOWNGRADE_BLOCKED") {
		t.Fatalf("expected MODEL_REDIRECT_SCHEME_DOWNGRADE_BLOCKED on HTTPS->HTTP redirect, got %v", err)
	}
	if insecureHits.Load() != 0 {
		t.Fatalf("HTTPS->HTTP downgrade reached plain HTTP server (%d hits)!", insecureHits.Load())
	}
}

// TestPhase1_1_P102_PayloadTokenEstimationJSONMediaAndDataFields verifies structural JSON
// media exclusion in nonImageWireTextBytes without double-subtracting images or stripping
// ordinary JSON/tool-argument fields named "data", plus schema/protocol admission overhead.
func TestPhase1_1_P102_PayloadTokenEstimationJSONMediaAndDataFields(t *testing.T) {
	t.Run("GeminiInlineDataExact1590BytesWith1024ByteImage", func(t *testing.T) {
		imgData := strings.Repeat("A", 1024)
		prefix := `{"contents":[{"role":"user","parts":[{"text":"`
		suffix := `"},{"inlineData":{"data":"` + imgData + `","mimeType":"image/png"}}]}]}`
		padLen := 1590 - len(prefix) - len(suffix)
		if padLen <= 0 {
			t.Fatalf("unexpected template length: prefix=%d suffix=%d", len(prefix), len(suffix))
		}
		payload := []byte(prefix + strings.Repeat("x", padLen) + suffix)
		if len(payload) != 1590 {
			t.Fatalf("expected 1590-byte fixture, got %d", len(payload))
		}
		got := nonImageWireTextBytes(payload)
		const want = 1590 - 1024 // 566 bytes
		if got != want {
			t.Fatalf("Gemini inlineData double-subtracted: len(payload)=%d image=1024 got=%d want=%d", len(payload), got, want)
		}
	})

	t.Run("GeminiMultiImageInlineDataAndSnakeCaseInlineData", func(t *testing.T) {
		img1 := strings.Repeat("G", 1024)
		img2 := strings.Repeat("H", 512)
		body := map[string]any{
			"contents": []any{
				map[string]any{
					"role": "user",
					"parts": []any{
						map[string]any{"text": "Analyze both charts"},
						map[string]any{"inlineData": map[string]any{"mimeType": "image/png", "data": img1}},
						map[string]any{"inline_data": map[string]any{"mime_type": "image/jpeg", "data": img2}},
					},
				},
			},
		}
		payload, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal gemini multi-image: %v", err)
		}
		got := nonImageWireTextBytes(payload)
		want := len(payload) - len(img1) - len(img2)
		if got != want {
			t.Fatalf("Gemini multi-image mismatch: total=%d got=%d want=%d", len(payload), got, want)
		}
	})

	t.Run("AnthropicBase64ImageSourceSingleAndMultiImage", func(t *testing.T) {
		img1 := strings.Repeat("B", 800)
		img2 := strings.Repeat("C", 600)
		body := map[string]any{
			"model":      "claude-sonnet-4-0",
			"max_tokens": 512,
			"messages": []any{
				map[string]any{
					"role": "user",
					"content": []any{
						map[string]any{"type": "text", "text": "Compare these two diagrams carefully."},
						map[string]any{
							"type": "image",
							"source": map[string]any{
								"type":       "base64",
								"media_type": "image/png",
								"data":       img1,
							},
						},
						map[string]any{
							"type": "image",
							"source": map[string]any{
								"type":       "base64",
								"media_type": "image/jpeg",
								"data":       img2,
							},
						},
					},
				},
			},
		}
		payload, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal anthropic payload: %v", err)
		}
		got := nonImageWireTextBytes(payload)
		want := len(payload) - len(img1) - len(img2)
		if got != want {
			t.Fatalf("Anthropic multi-image text byte mismatch: total=%d got=%d want=%d", len(payload), got, want)
		}
	})

	t.Run("OpenAIImageURLAndResponsesInputImageDataURI", func(t *testing.T) {
		b64Chat := strings.Repeat("D", 900)
		b64Resp := strings.Repeat("E", 700)
		body := map[string]any{
			"model": "gpt-4o",
			"messages": []any{
				map[string]any{
					"role": "user",
					"content": []any{
						map[string]any{"type": "text", "text": "Inspect screenshot"},
						map[string]any{
							"type":      "image_url",
							"image_url": map[string]any{"url": "data:image/png;base64," + b64Chat},
						},
						map[string]any{
							"type":      "input_image",
							"image_url": "data:image/webp;base64," + b64Resp,
						},
					},
				},
			},
		}
		payload, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal openai payload: %v", err)
		}
		got := nonImageWireTextBytes(payload)
		want := len(payload) - len(b64Chat) - len(b64Resp)
		if got != want {
			t.Fatalf("OpenAI data-URI text byte mismatch: total=%d got=%d want=%d", len(payload), got, want)
		}
	})

	t.Run("OrdinaryToolArgumentsWithLongDataFieldPreservedInFull", func(t *testing.T) {
		longDataArg := strings.Repeat("structured_json_payload_", 30) // 720 bytes (>256B)
		toolArgsJSON, _ := json.Marshal(map[string]any{
			"endpoint": "/api/v1/import",
			"data":     longDataArg,
		})
		body := map[string]any{
			"model": "gpt-4o",
			"messages": []any{
				map[string]any{"role": "user", "content": "Send payload"},
				map[string]any{
					"role": "assistant",
					"tool_calls": []any{
						map[string]any{
							"id":   "call_data_1",
							"type": "function",
							"function": map[string]any{
								"name":      "post_json",
								"arguments": string(toolArgsJSON),
							},
						},
					},
				},
				map[string]any{
					"role": "assistant",
					"content": []any{
						map[string]any{
							"type": "tool_use",
							"id":   "toolu_1",
							"name": "write_fixture",
							"input": map[string]any{
								"path": "fixture.txt",
								"data": longDataArg,
							},
						},
					},
				},
			},
		}
		payload, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal tool payload: %v", err)
		}
		got := nonImageWireTextBytes(payload)
		if got != len(payload) {
			t.Fatalf("ordinary non-image 'data' field was wrongly stripped! got=%d want=%d", got, len(payload))
		}
	})

	t.Run("PlainTextContainingBase64LikeMarkersPreservedInFull", func(t *testing.T) {
		trickyPrompt := `Explain how data:image/png;base64,` + strings.Repeat("Z", 500) + ` and "inlineData":{"data":"` + strings.Repeat("Y", 500) + `"} are parsed in code.`
		body := map[string]any{
			"model": "gpt-4o",
			"messages": []any{
				map[string]any{"role": "user", "content": trickyPrompt},
			},
		}
		payload, _ := json.Marshal(body)
		got := nonImageWireTextBytes(payload)
		if got != len(payload) {
			t.Fatalf("plain user prompt containing base64-like text was wrongly stripped! got=%d want=%d", got, len(payload))
		}
	})

	t.Run("MalformedJSONFallsBackSafelyToFullPayloadBytes", func(t *testing.T) {
		malformed := bytes.Repeat([]byte(`{"broken": "data:image/png;base64,AAAA`), 20)
		got := nonImageWireTextBytes(malformed)
		if got != len(malformed) {
			t.Fatalf("malformed JSON must conservatively fall back to len(payload)=%d, got %d", len(malformed), got)
		}
	})

	t.Run("SchemaAndProtocolOverheadIncludedInAdmissionEstimate", func(t *testing.T) {
		minimalPayload, _ := json.Marshal(map[string]any{
			"model":    "gpt-4o",
			"messages": []any{map[string]any{"role": "user", "content": "hi"}},
		})
		schemaRichPayload, _ := json.Marshal(map[string]any{
			"model": "gpt-4o",
			"messages": []any{
				map[string]any{"role": "system", "content": strings.Repeat("ERTB protocol contract rule. ", 80)},
				map[string]any{"role": "user", "content": "hi"},
			},
			"tools": []any{
				map[string]any{
					"type": "function",
					"function": map[string]any{
						"name":        "analyze_repository",
						"description": strings.Repeat("Detailed tool schema description. ", 40),
						"parameters":  map[string]any{"type": "object", "properties": map[string]any{"path": map[string]any{"type": "string"}}},
					},
				},
			},
		})
		cfg := DefaultAgentRuntimeConfig()
		cfg.MaxOutputTokens = 256
		minIn, minOut, _, _ := estimateWireAttemptBudget(cfg, minimalPayload, 0, cfg.MaxOutputTokens)
		richIn, richOut, _, _ := estimateWireAttemptBudget(cfg, schemaRichPayload, 0, cfg.MaxOutputTokens)
		if minOut != richOut {
			t.Fatalf("expected identical output allowance, got %d vs %d", minOut, richOut)
		}
		if richIn <= minIn+500 {
			t.Fatalf("expected schema + ERTB protocol payload to increase input admission estimate substantially: minIn=%d richIn=%d", minIn, richIn)
		}
	})
}

// TestPhase1_1_P103_InternalDispatchStateNeverOverriddenByErrorSubstring verifies that
// once a physical network hop has been dispatched, an error containing LOCAL_ONLY_BLOCKED
// never flips pre-dispatch state back to true.
func TestPhase1_1_P103_InternalDispatchStateNeverOverriddenByErrorSubstring(t *testing.T) {
	errRedirectBlocked := errors.New(`Post "https://evil.example.invalid/v1/chat/completions": LOCAL_ONLY_BLOCKED: redirect to non-local host "evil.example.invalid" is forbidden`)
	if isPreDispatchAttemptBlock(true, errRedirectBlocked) {
		t.Fatalf("isPreDispatchAttemptBlock(dispatched=true, LOCAL_ONLY_BLOCKED) returned true; error substring must NEVER erase dispatched=true state!")
	}
	if !isPreDispatchAttemptBlock(false, errRedirectBlocked) {
		t.Fatalf("isPreDispatchAttemptBlock(dispatched=false, err) must return true when zero network hops occurred")
	}
}

// TestPhase1_1_P104_AbandonedResponseBodyReconcilesAsUnknownUsage verifies that if a caller
// closes or abandons an HTTP response body without calling FinishResponse(), ensureFinalizedOnAbandonedBody
// reconciles the reservation as UNKNOWN_USAGE rather than leaking or refunding to zero.
func TestPhase1_1_P104_AbandonedResponseBodyReconcilesAsUnknownUsage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("x-request-id", "abandoned-stream-1")
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`data: {"id":"ab-1","choices":[{"index":0,"delta":{"content":"started"}}]}` + "\n\n"))
	}))
	defer srv.Close()

	acc := billing.NewUsageAccumulator(billing.DefaultCostTable())
	const rootID = "p104_abandoned_root"
	acc.SetTaskBudget(rootID, 5000)

	rt := NewAgentRuntime(nil, capabilities.NewManager(), nil, nil)
	rt.SetUsageAccumulator(acc)

	cfg := DefaultAgentRuntimeConfig()
	cfg.BaseURL = srv.URL + "/v1"
	cfg.APIKey = "k"
	cfg.Model = "m-abandoned"
	cfg.MaxOutputTokens = 300

	ctx := WithUsageAttribution(context.Background(), rootID, rootID, "", "assistant")
	payload := []byte(`{"model":"m-abandoned","messages":[{"role":"user","content":"hello"}],"stream":true}`)
	cb := &modelCallbacks{
		ActiveSessionID: rootID,
		Logical:         newModelLogicalCallState(ctx, rootID, cfg, acc, nil),
	}
	attempt, resp, err := doTrackedModelAttempt(ctx, cfg, rootID, "openai", cb, cfg.BaseURL, payload, 0, cfg.MaxOutputTokens, func(reqCtx context.Context) (*http.Request, error) {
		return http.NewRequestWithContext(reqCtx, http.MethodPost, srv.URL+"/v1/chat/completions", bytes.NewReader(payload))
	})
	_ = rt
	if err != nil {
		t.Fatalf("doTrackedModelAttempt: %v", err)
	}
	_, _ = io.ReadAll(io.LimitReader(resp.Body, 16))
	// Deliberately close resp.Body WITHOUT calling attempt.FinishResponse(...)!
	_ = resp.Body.Close()

	if got := acc.ReservedByRootTask(rootID); got != 0 {
		t.Fatalf("abandoned response body leaked active reservation: ReservedByRootTask=%d", got)
	}
	events := acc.Events()
	if len(events) != 1 {
		t.Fatalf("expected 1 reconciled attempt event on abandoned body, got %d", len(events))
	}
	if events[0].UsageState != billing.UsageStateUnknownUsage || events[0].UncertainTokens < 300 {
		t.Fatalf("expected UsageState=UNKNOWN_USAGE and UncertainTokens>=300 on abandoned body, got %+v", events[0])
	}
	_ = attempt
}
