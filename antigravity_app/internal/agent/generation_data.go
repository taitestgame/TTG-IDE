package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
	"ttgide/internal/agent/billing"
)

type contextUsageAccumulatorKey struct{}

// WithUsageAccumulator attaches a UsageAccumulator to ctx for bounded non-runtime inference helpers
// (such as Controlled Research CallGenerationData) without introducing a second runtime or billing store.
func WithUsageAccumulator(ctx context.Context, acc *UsageAccumulator) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, contextUsageAccumulatorKey{}, acc)
}

func usageAccumulatorFromContext(ctx context.Context) *UsageAccumulator {
	if ctx == nil {
		return nil
	}
	acc, _ := ctx.Value(contextUsageAccumulatorKey{}).(*UsageAccumulator)
	return acc
}

// GenerationDataResult contains untrusted provider data, never executable calls.
type GenerationDataResult struct {
	Raw                            []byte
	Content                        string
	Model                          string
	HTTPStatus                     int
	HTTPDurationMS                 int64
	RequestBytes                   int
	ResponseValid                  bool
	PromptTokens, CompletionTokens *int64
}

// CallGenerationData reuses the model endpoint/authentication/transport/rate-limiter helpers,
// without AgentRuntime, tool parsing, environment defaults, retries or fallbacks.
// The caller must supply a host-authorized exact route and a durable request guard.
func CallGenerationData(ctx context.Context, cfg AgentRuntimeConfig, system, prompt string, guard ModelRequestGuard) (out GenerationDataResult, err error) {
	if guard == nil || cfg.Model == "" || cfg.MaxOutputTokens < 1 || cfg.MaxOutputTokens > 16384 || len(cfg.FallbackModels) > 0 || cfg.SubagentModel != nil {
		return out, fmt.Errorf("generation requires exact bounded route and guard")
	}
	endpoint, err := GenerationEndpoint(cfg)
	if err != nil {
		return out, fmt.Errorf("generation route invalid")
	}
	body, err := json.Marshal(map[string]any{"model": cfg.Model, "stream": false, "max_tokens": cfg.MaxOutputTokens, "messages": []map[string]string{{"role": "system", "content": system}, {"role": "user", "content": prompt}}})
	if err != nil || len(body) > 256<<10 {
		return out, fmt.Errorf("generation request too large")
	}
	out.RequestBytes = len(body)
	if cfg.APIKey != "" && bytes.Contains(body, []byte(cfg.APIKey)) {
		return out, fmt.Errorf("generation prompt contains credential material")
	}
	estInput, estOutput, estReasoning, reserveTokens := estimateWireAttemptBudget(cfg, body, 0, cfg.MaxOutputTokens)
	acc := usageAccumulatorFromContext(ctx)
	attr := UsageAttributionFromContext(ctx)
	rootTaskID := attr.RootTaskID
	var resID string
	if acc != nil && rootTaskID != "" {
		resID, _, _, _, err = acc.ReserveTaskBudget(rootTaskID, reserveTokens)
		if err != nil {
			return out, err
		}
	}
	scope := quotaScopeFromConfig(cfg)
	lease, limErr := globalProviderLimiter.AcquireAttempt(ctx, scope, reserveTokens)
	if limErr != nil {
		if acc != nil && resID != "" {
			acc.ReleaseReservation(resID)
		}
		return out, limErr
	}

	attemptCtx, dispatchState := withModelAttemptDispatchState(ctx)
	req, err := http.NewRequestWithContext(attemptCtx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		if acc != nil && resID != "" {
			acc.ReleaseReservation(resID)
		}
		lease.Release(0, false)
		return out, fmt.Errorf("generation request invalid")
	}
	req.Header.Set("Content-Type", "application/json")
	setOpenAICompatibleAuth(req, cfg, cfg.APIKey)
	// Existing guard is invoked immediately before the sole outbound effect.
	if err = guard.BeforeModelHTTP(attemptCtx, req); err != nil {
		if acc != nil && resID != "" {
			acc.ReleaseReservation(resID)
		}
		lease.Release(0, false)
		return out, err
	}
	client := &http.Client{Timeout: 30 * time.Second, Transport: modelHTTPTransport(cfg, endpoint), CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	started := time.Now()
	corrID := nextUsageCorrelationID()
	resp, err := client.Do(req)
	defer func() { out.HTTPDurationMS = time.Since(started).Milliseconds() }()
	if err != nil {
		dispatched := dispatchState.dispatched.Load()
		if !dispatched && !dispatchState.dialAttempted.Load() {
			if acc != nil && resID != "" {
				acc.ReleaseReservation(resID)
			}
			lease.Release(0, false)
			return out, fmt.Errorf("generation transport outcome unknown")
		}
		if acc != nil {
			rec := billing.UsageRecord{
				CorrelationID:            corrID,
				RootTaskID:               rootTaskID,
				SessionID:                firstNonEmptyAgentStr(attr.ChildTaskID, attr.ParentSessionID, rootTaskID, "generation_data"),
				CallerRole:               firstNonEmptyAgentStr(attr.CallerRole, "research_lab"),
				Model:                    cfg.Model,
				Provider:                 "openai-compatible",
				Attempt:                  1,
				TransportError:           boundedTransportError(err),
				LatencyMs:                time.Since(started).Milliseconds(),
				EstimatedInputTokens:     int(estInput),
				ReservedTokens:           int(reserveTokens),
				ReservedOutputTokens:     int(estOutput),
				ReasoningAllowanceTokens: int(estReasoning),
			}
			if !dispatched && isPureTCPConnectFailure(err) {
				rec.UsageState = billing.UsageStateProvenNoInference
				rec.ReconciliationStatus = billing.ReconcileConnectFailedReleased
				acc.RecordEventWithReservation(rec, resID)
				lease.Release(0, false)
			} else {
				rec.UsageState = billing.UsageStateUnknownUsage
				rec.UncertainTokens = reserveTokens
				rec.UncertaintyReason = "generation_transport_error_after_dispatch"
				rec.ReconciliationStatus = billing.ReconcileDispatchedTransportUnc
				acc.RecordEventWithReservation(rec, resID)
				lease.Release(reserveTokens, true)
			}
		} else {
			lease.Release(estInput, dispatched)
		}
		return out, fmt.Errorf("generation transport outcome unknown")
	}
	defer resp.Body.Close()
	out.HTTPStatus = resp.StatusCode
	out.Raw, err = io.ReadAll(io.LimitReader(resp.Body, 128<<10+1))
	// A provider echo must never turn an authorization header into persisted
	// response evidence. Reject and discard it without returning the secret.
	if cfg.APIKey != "" && bytes.Contains(out.Raw, []byte(cfg.APIKey)) {
		out.Raw = nil
		if acc != nil {
			acc.RecordEventWithReservation(billing.UsageRecord{
				CorrelationID:            corrID,
				RootTaskID:               rootTaskID,
				SessionID:                firstNonEmptyAgentStr(attr.ChildTaskID, attr.ParentSessionID, rootTaskID, "generation_data"),
				CallerRole:               firstNonEmptyAgentStr(attr.CallerRole, "research_lab"),
				Model:                    cfg.Model,
				Provider:                 "openai-compatible",
				Attempt:                  1,
				HTTPStatus:               resp.StatusCode,
				LatencyMs:                time.Since(started).Milliseconds(),
				EstimatedInputTokens:     int(estInput),
				ReservedTokens:           int(reserveTokens),
				ReservedOutputTokens:     int(estOutput),
				ReasoningAllowanceTokens: int(estReasoning),
				UncertainTokens:          reserveTokens,
				UsageState:               billing.UsageStateUnknownUsage,
				UncertaintyReason:        "sensitive_response_discarded",
				ReconciliationStatus:     billing.ReconcileUnknownUsage,
			}, resID)
		}
		lease.Release(reserveTokens, true)
		return out, fmt.Errorf("generation sensitive response discarded")
	}
	if err != nil || len(out.Raw) > 128<<10 {
		out.Raw = nil
		if acc != nil {
			acc.RecordEventWithReservation(billing.UsageRecord{
				CorrelationID:            corrID,
				RootTaskID:               rootTaskID,
				SessionID:                firstNonEmptyAgentStr(attr.ChildTaskID, attr.ParentSessionID, rootTaskID, "generation_data"),
				CallerRole:               firstNonEmptyAgentStr(attr.CallerRole, "research_lab"),
				Model:                    cfg.Model,
				Provider:                 "openai-compatible",
				Attempt:                  1,
				HTTPStatus:               resp.StatusCode,
				LatencyMs:                time.Since(started).Milliseconds(),
				EstimatedInputTokens:     int(estInput),
				ReservedTokens:           int(reserveTokens),
				ReservedOutputTokens:     int(estOutput),
				ReasoningAllowanceTokens: int(estReasoning),
				UncertainTokens:          reserveTokens,
				UsageState:               billing.UsageStateUnknownUsage,
				UncertaintyReason:        "generation_response_incomplete_or_over_limit",
				ReconciliationStatus:     billing.ReconcileStreamInterruptedUnc,
			}, resID)
		}
		lease.Release(reserveTokens, true)
		return out, fmt.Errorf("generation response incomplete or over limit")
	}
	var packet struct {
		Model   string `json:"model"`
		Choices []struct {
			Message struct {
				Content      string          `json:"content"`
				ToolCalls    json.RawMessage `json:"tool_calls"`
				FunctionCall json.RawMessage `json:"function_call"`
			} `json:"message"`
			Finish string `json:"finish_reason"`
		} `json:"choices"`
		Usage json.RawMessage `json:"usage"`
	}
	decodeErr := json.Unmarshal(out.Raw, &packet)
	parsedUsage, usageOK, usageMalformed := inspectBodyUsagePayload(out.Raw)
	if decodeErr == nil {
		out.Model = packet.Model
		if usageOK && !parsedUsage.Partial && parsedUsage.HasConfirmedInput && parsedUsage.HasConfirmedOutput {
			pt64 := int64(parsedUsage.PromptTokens)
			ct64 := int64(parsedUsage.CompletionTokens)
			out.PromptTokens = &pt64
			out.CompletionTokens = &ct64
		}
	}
	reconcileGenerationAttempt := func() {
		baseRec := billing.UsageRecord{
			CorrelationID:            corrID,
			ProviderResponseID:       extractProviderResponseID(resp),
			RootTaskID:               rootTaskID,
			SessionID:                firstNonEmptyAgentStr(attr.ChildTaskID, attr.ParentSessionID, rootTaskID, "generation_data"),
			CallerRole:               firstNonEmptyAgentStr(attr.CallerRole, "research_lab"),
			Model:                    cfg.Model,
			Provider:                 "openai-compatible",
			Attempt:                  1,
			HTTPStatus:               resp.StatusCode,
			RedirectCount:            int(dispatchState.redirectCount.Load()),
			PhysicalHops:             dispatchState.physicalHopsCount(),
			AdmittedHops:             dispatchState.admittedHopsCount(),
			LatencyMs:                time.Since(started).Milliseconds(),
			EstimatedInputTokens:     int(estInput),
			ReservedTokens:           int(reserveTokens),
			ReservedOutputTokens:     int(estOutput),
			ReasoningAllowanceTokens: int(estReasoning),
		}
		rec, limiterTokens, countTok := classifyAttemptBodyUsage(baseRec, resp.StatusCode, out.Raw, estInput, estOutput, estReasoning, reserveTokens)
		if acc != nil {
			acc.RecordEventWithReservation(rec, resID)
		}
		lease.Release(limiterTokens, countTok)
	}

	if resp.StatusCode != http.StatusOK {
		reconcileGenerationAttempt()
		return out, fmt.Errorf("generation provider HTTP %d; no retry", resp.StatusCode)
	}
	if decodeErr != nil {
		reconcileGenerationAttempt()
		return out, fmt.Errorf("generation response identity/schema rejected")
	}
	if packet.Model != cfg.Model || len(packet.Choices) != 1 {
		reconcileGenerationAttempt()
		return out, fmt.Errorf("generation response identity/schema rejected")
	}
	c := packet.Choices[0]
	if c.Finish != "stop" || len(c.Message.ToolCalls) > 0 && string(c.Message.ToolCalls) != "null" || len(c.Message.FunctionCall) > 0 && string(c.Message.FunctionCall) != "null" {
		reconcileGenerationAttempt()
		return out, fmt.Errorf("generation tool call or incomplete output rejected")
	}
	out.Content = c.Message.Content
	if usageMalformed || (usageOK && parsedUsage.Partial) || (out.CompletionTokens != nil && *out.CompletionTokens > int64(cfg.MaxOutputTokens)) || (usageOK && parsedUsage.CompletionTokens > cfg.MaxOutputTokens) {
		out.PromptTokens, out.CompletionTokens = nil, nil
		reconcileGenerationAttempt()
		return out, fmt.Errorf("generation usage invalid")
	}
	reconcileGenerationAttempt()
	out.ResponseValid = true
	return out, nil
}

func firstNonEmptyAgentStr(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}
