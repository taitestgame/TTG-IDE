package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"ttgide/internal/agent"
	"ttgide/internal/capabilities"
	fsTools "ttgide/internal/capabilities/tools/fs"
	termTools "ttgide/internal/capabilities/tools/terminal"
	tfContext "ttgide/internal/context"
)

type phase9APreDispatchRejection struct {
	TimestampUTC string `json:"timestampUtc"`
	TaskID       string `json:"taskId"`
	Reason       string `json:"reason"`
}

type phase9ALedgerEntry struct {
	RequestIndex            int     `json:"requestIndex"`
	TaskID                  string  `json:"taskId"`
	Transport               string  `json:"transport"`
	RequestedModel          string  `json:"requestedModel"`
	ReportedModel           string  `json:"reportedModel,omitempty"`
	Endpoint                string  `json:"endpoint"`
	HTTPStatus              int     `json:"httpStatus"`
	IsStreaming             bool    `json:"isStreaming"`
	PromptBytes             int     `json:"promptBytes"`
	ConfiguredMaxOutput     int     `json:"configuredMaxOutput"`
	ReservedInputTokens     int     `json:"reservedInputTokens"`
	ReservedOutputTokens    int     `json:"reservedOutputTokens"`
	ReservedCeilingCostUSD  float64 `json:"reservedCeilingCostUsd"`
	ReservationRetained     bool    `json:"reservationRetained,omitempty"`
	FirstResponseByteMS     int64   `json:"firstResponseByteMs"`
	TrueTTFTMS              *int64  `json:"trueTtftMs"`
	TotalLatencyMS          int64   `json:"totalLatencyMs"`
	InputTokens             int     `json:"inputTokens"`
	OutputTokens            int     `json:"outputTokens"`
	ReasoningToks           int     `json:"reasoningTokens"`
	TotalTokens             int     `json:"totalTokens"`
	SettledInputTokens      int     `json:"settledInputTokens"`
	SettledOutputTokens     int     `json:"settledOutputTokens"`
	UsageStatus             string  `json:"usageStatus"` // "CONFIRMED" | "PARTIAL" | "UNKNOWN"
	FinishReason            string  `json:"finishReason,omitempty"`
	EstimatedCeilingCostUSD float64 `json:"estimatedCeilingCostUsd"`
	AccountingError         string  `json:"accountingError,omitempty"`
	Error                   string  `json:"error,omitempty"`
}

type phase9ABudgetProxy struct {
	mu                     sync.Mutex
	upstreamBaseURL        string
	expectedUpstreamPrefix string
	apiKey                 string
	modelID                string
	defaultMaxOutputConfig int
	maxPerTurnOutputLimit  int
	currentTask            string
	currentTransport       string
	exportDir              string
	httpClient             *http.Client

	maxRequests        int
	maxInputTokens     int
	maxOutputTokens    int
	maxReasoningTokens int
	maxCostUSD         float64
	inputRatePerM      float64
	outputRatePerM     float64

	pacingMu                   sync.Mutex
	minPhysicalRequestInterval time.Duration
	lastPhysicalDispatch       time.Time
	physicalDispatchTimes      []time.Time
	pacingWaitsMS              []int64

	reqCount            int
	inFlightUnsettled   int
	reservedInput       int
	reservedOutput      int
	reservedCostUSD     float64
	committedInput      int
	committedOutput     int
	committedReasoning  int
	committedCostUSD    float64
	halted              bool
	haltReason          string
	preDispatchRejected []phase9APreDispatchRejection
	ledger              []phase9ALedgerEntry
}

func (p *phase9ABudgetProxy) redact(s string) string {
	if p.apiKey != "" {
		s = strings.ReplaceAll(s, p.apiKey, "[REDACTED_API_KEY]")
	}
	return s
}

// setTask updates metadata tags ONLY; it NEVER resets reqCount, committed totals, reservations, or halt state.
func (p *phase9ABudgetProxy) setTask(taskID, transport string) {
	p.mu.Lock()
	p.currentTask = taskID
	p.currentTransport = transport
	p.mu.Unlock()
}

// setTaskWithOutputLimit updates task metadata and per-turn output ceiling ONLY; it NEVER resets reqCount, committed totals, reservations, or halt state.
func (p *phase9ABudgetProxy) setTaskWithOutputLimit(taskID, transport string, defaultMaxOut, perTurnLimit int) {
	p.mu.Lock()
	p.currentTask = taskID
	p.currentTransport = transport
	p.defaultMaxOutputConfig = defaultMaxOut
	p.maxPerTurnOutputLimit = perTurnLimit
	p.mu.Unlock()
}

func extractFinishReasonFromHTTPBody(raw []byte) string {
	var finish string
	extractFromMap := func(m map[string]any) {
		choices, ok := m["choices"].([]any)
		if !ok || len(choices) == 0 {
			return
		}
		c0, ok := choices[0].(map[string]any)
		if !ok {
			return
		}
		if fr, ok := c0["finish_reason"].(string); ok && strings.TrimSpace(fr) != "" {
			finish = strings.TrimSpace(fr)
		}
	}
	var direct map[string]any
	if json.Unmarshal(raw, &direct) == nil && len(direct) > 0 {
		extractFromMap(direct)
		return finish
	}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "" || data == "[DONE]" {
			continue
		}
		var chunk map[string]any
		if json.Unmarshal([]byte(data), &chunk) == nil {
			extractFromMap(chunk)
		}
	}
	return finish
}

func normalizeModelIdentifier(m string) string {
	return strings.TrimPrefix(strings.TrimSpace(m), "models/")
}

func parsePositiveIntField(obj map[string]any, keys ...string) (int, bool) {
	for _, k := range keys {
		raw, exists := obj[k]
		if !exists || raw == nil {
			continue
		}
		switch v := raw.(type) {
		case float64:
			if v > 0 && float64(int(v)) == v {
				return int(v), true
			}
			return 0, false
		case int:
			if v > 0 {
				return v, true
			}
			return 0, false
		default:
			return 0, false
		}
	}
	return 0, false
}

func buildNormalizedUpstreamEndpoint(baseURL, reqPath, rawQuery string) (string, error) {
	trimmedBase := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if trimmedBase == "" {
		return "", fmt.Errorf("empty upstream base URL")
	}
	u, err := url.Parse(trimmedBase)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", fmt.Errorf("invalid upstream base URL")
	}
	cleanPath := "/" + strings.TrimLeft(reqPath, "/")
	if cleanPath != "/chat/completions" && cleanPath != "/v1/chat/completions" {
		return "", fmt.Errorf("UNEXPECTED_ENDPOINT_PATH: %s", cleanPath)
	}
	// Avoid duplicate /v1 when upstream base URL already ends with /openai or /v1
	if strings.HasSuffix(strings.ToLower(trimmedBase), "/openai") && cleanPath == "/v1/chat/completions" {
		cleanPath = "/chat/completions"
	} else if strings.HasSuffix(strings.ToLower(trimmedBase), "/v1") && cleanPath == "/v1/chat/completions" {
		cleanPath = "/chat/completions"
	}
	target := trimmedBase + cleanPath
	if rawQuery != "" {
		target += "?" + rawQuery
	}
	return target, nil
}

func (p *phase9ABudgetProxy) rejectPreDispatch(w http.ResponseWriter, status int, taskID, reason string) {
	p.mu.Lock()
	p.preDispatchRejected = append(p.preDispatchRejected, phase9APreDispatchRejection{
		TimestampUTC: time.Now().UTC().Format(time.RFC3339Nano),
		TaskID:       taskID,
		Reason:       reason,
	})
	p.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	resp, _ := json.Marshal(map[string]any{"error": map[string]any{"message": reason}})
	_, _ = w.Write(resp)
}

func sseChunkCarriesFirstToken(line string) bool {
	trimmed := strings.TrimSpace(line)
	if !strings.HasPrefix(trimmed, "data:") {
		return false
	}
	data := strings.TrimSpace(strings.TrimPrefix(trimmed, "data:"))
	if data == "" || data == "[DONE]" {
		return false
	}
	var chunk map[string]any
	if json.Unmarshal([]byte(data), &chunk) != nil {
		return false
	}
	choices, ok := chunk["choices"].([]any)
	if !ok || len(choices) == 0 {
		return false
	}
	c0, ok := choices[0].(map[string]any)
	if !ok {
		return false
	}
	delta, ok := c0["delta"].(map[string]any)
	if !ok {
		return false
	}
	if txt, ok := delta["content"].(string); ok && txt != "" {
		return true
	}
	if rTxt, ok := delta["reasoning_content"].(string); ok && rTxt != "" {
		return true
	}
	if tcs, ok := delta["tool_calls"].([]any); ok && len(tcs) > 0 {
		return true
	}
	if ec, ok := delta["extra_content"].(map[string]any); ok && len(ec) > 0 {
		if g, ok := ec["google"].(map[string]any); ok {
			if th, ok := g["thought"].(string); ok && th != "" {
				return true
			}
		}
	}
	return false
}

func (p *phase9ABudgetProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rawReq, _ := io.ReadAll(r.Body)

	p.mu.Lock()
	taskID := p.currentTask
	transport := p.currentTransport
	expectedModel := normalizeModelIdentifier(p.modelID)
	expectedPrefix := strings.TrimRight(strings.TrimSpace(p.expectedUpstreamPrefix), "/")
	if expectedPrefix == "" {
		expectedPrefix = strings.TrimRight(strings.TrimSpace(p.upstreamBaseURL), "/")
	}
	defaultMaxOut := p.defaultMaxOutputConfig
	perTurnOutLimit := p.maxPerTurnOutputLimit
	alreadyHalted := p.halted
	priorHaltReason := p.haltReason
	p.mu.Unlock()

	if alreadyHalted {
		p.rejectPreDispatch(w, http.StatusTooManyRequests, taskID, "PHASE_09A_PROXY_HALTED: "+priorHaltReason)
		return
	}
	if r.Method != http.MethodPost {
		p.rejectPreDispatch(w, http.StatusMethodNotAllowed, taskID, "PHASE_09A_INVALID_HTTP_METHOD: "+r.Method)
		return
	}

	targetURL, epErr := buildNormalizedUpstreamEndpoint(p.upstreamBaseURL, r.URL.Path, r.URL.RawQuery)
	if epErr != nil || !strings.HasPrefix(targetURL, expectedPrefix+"/") {
		reason := "PHASE_09A_ENDPOINT_MISMATCH"
		if epErr != nil {
			reason += ": " + epErr.Error()
		}
		p.rejectPreDispatch(w, http.StatusBadRequest, taskID, reason)
		return
	}

	var reqObj map[string]any
	if err := json.Unmarshal(rawReq, &reqObj); err != nil || reqObj == nil {
		p.rejectPreDispatch(w, http.StatusBadRequest, taskID, "PHASE_09A_MALFORMED_REQUEST_JSON")
		return
	}

	reqModel := normalizeModelIdentifier(fmt.Sprint(reqObj["model"]))
	if reqModel == "" || reqModel == "<nil>" || reqModel != expectedModel {
		p.rejectPreDispatch(w, http.StatusBadRequest, taskID, fmt.Sprintf("PHASE_09A_MODEL_ID_MISMATCH: got %q want %q", reqModel, expectedModel))
		return
	}

	actualMaxOut, hasMaxOut := parsePositiveIntField(reqObj, "max_tokens", "max_completion_tokens")
	if !hasMaxOut {
		if defaultMaxOut <= 0 {
			p.rejectPreDispatch(w, http.StatusBadRequest, taskID, "PHASE_09A_UNBOUNDED_MAX_OUTPUT_TOKENS")
			return
		}
		actualMaxOut = defaultMaxOut
		reqObj["max_tokens"] = actualMaxOut
	}
	if perTurnOutLimit > 0 && actualMaxOut > perTurnOutLimit {
		p.rejectPreDispatch(w, http.StatusBadRequest, taskID, fmt.Sprintf("PHASE_09A_PER_TURN_OUTPUT_LIMIT_EXCEEDED: requested=%d limit=%d", actualMaxOut, perTurnOutLimit))
		return
	}

	isStreaming, _ := reqObj["stream"].(bool)
	if isStreaming {
		reqObj["stream_options"] = map[string]any{"include_usage": true}
	}
	forwardBody, mErr := json.Marshal(reqObj)
	if mErr != nil {
		p.rejectPreDispatch(w, http.StatusBadRequest, taskID, "PHASE_09A_REQUEST_ENCODE_FAILED")
		return
	}

	// Heuristic pre-dispatch input token reservation (ceil(utf8_bytes/2)+64, floor 64).
	// NOTE: Byte-to-token ratio is a heuristic reserve, NOT a guaranteed tokenizer upper bound;
	// post-response settlement enforces an immediate halt if actual usage exceeds this reserve.
	heuristicInputReserve := (len(forwardBody)+1)/2 + 64
	if imgCount := bytes.Count(forwardBody, []byte(`"image_url"`)); imgCount > 0 {
		heuristicInputReserve += imgCount * 2048
	}
	if heuristicInputReserve < 64 {
		heuristicInputReserve = 64
	}
	estOutReserve := actualMaxOut
	estReqCost := (float64(heuristicInputReserve)/1e6)*p.inputRatePerM + (float64(estOutReserve)/1e6)*p.outputRatePerM

	// Atomic serialized settlement & reservation check BEFORE physical HTTP dispatch!
	p.mu.Lock()
	if p.halted {
		hr := p.haltReason
		p.mu.Unlock()
		p.rejectPreDispatch(w, http.StatusTooManyRequests, taskID, "PHASE_09A_PROXY_HALTED: "+hr)
		return
	}
	if p.inFlightUnsettled > 0 {
		p.preDispatchRejected = append(p.preDispatchRejected, phase9APreDispatchRejection{
			TimestampUTC: time.Now().UTC().Format(time.RFC3339Nano),
			TaskID:       taskID,
			Reason:       fmt.Sprintf("PHASE_09A_UNSETTLED_INFLIGHT_USAGE (inFlightUnsettled=%d)", p.inFlightUnsettled),
		})
		p.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"message":"PHASE_09A_UNSETTLED_INFLIGHT_USAGE"}}`))
		return
	}
	nextIdx := p.reqCount + 1
	projInput := p.committedInput + p.reservedInput + heuristicInputReserve
	projOutput := p.committedOutput + p.reservedOutput + estOutReserve
	projCost := p.committedCostUSD + p.reservedCostUSD + estReqCost
	if nextIdx > p.maxRequests ||
		projInput > p.maxInputTokens ||
		projOutput > p.maxOutputTokens ||
		(p.maxReasoningTokens > 0 && p.committedReasoning >= p.maxReasoningTokens) ||
		projCost > p.maxCostUSD {
		p.preDispatchRejected = append(p.preDispatchRejected, phase9APreDispatchRejection{
			TimestampUTC: time.Now().UTC().Format(time.RFC3339Nano),
			TaskID:       taskID,
			Reason:       fmt.Sprintf("PHASE_09A_BUDGET_RESERVATION_INSUFFICIENT (nextReq=%d/%d projIn=%d/%d projOut=%d/%d reas=%d/%d projCost=%.6f/%.6f)", nextIdx, p.maxRequests, projInput, p.maxInputTokens, projOutput, p.maxOutputTokens, p.committedReasoning, p.maxReasoningTokens, projCost, p.maxCostUSD),
		})
		p.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"message":"PHASE_09A_BUDGET_RESERVATION_INSUFFICIENT"}}`))
		return
	}
	p.reqCount = nextIdx
	p.inFlightUnsettled++
	p.reservedInput += heuristicInputReserve
	p.reservedOutput += estOutReserve
	p.reservedCostUSD += estReqCost
	p.mu.Unlock()

	upReq, err := http.NewRequestWithContext(r.Context(), r.Method, targetURL, bytes.NewReader(forwardBody))
	if err != nil {
		p.settleAndRecord(phase9ALedgerEntry{
			RequestIndex:           nextIdx,
			TaskID:                 taskID,
			Transport:              transport,
			RequestedModel:         expectedModel,
			Endpoint:               targetURL,
			HTTPStatus:             0,
			IsStreaming:            isStreaming,
			PromptBytes:            len(forwardBody),
			ConfiguredMaxOutput:    actualMaxOut,
			ReservedInputTokens:    heuristicInputReserve,
			ReservedOutputTokens:   estOutReserve,
			ReservedCeilingCostUSD: estReqCost,
			UsageStatus:            "UNKNOWN",
			Error:                  p.redact(err.Error()),
		}, forwardBody, nil)
		http.Error(w, p.redact(err.Error()), http.StatusBadGateway)
		return
	}
	upReq.Header.Set("Content-Type", "application/json")
	upReq.Header.Set("Authorization", "Bearer "+p.apiKey)

	baseClient := p.httpClient
	var client *http.Client
	if baseClient != nil {
		cp := *baseClient
		cp.CheckRedirect = func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}
		client = &cp
	} else {
		client = &http.Client{
			Timeout: 60 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}
	// Enforce minimum physical request pacing BEFORE upstream dispatch (covers retries, repairs, escalations, and health checks).
	if p.minPhysicalRequestInterval > 0 {
		p.pacingMu.Lock()
		var waitDur time.Duration
		if !p.lastPhysicalDispatch.IsZero() {
			if elapsed := time.Since(p.lastPhysicalDispatch); elapsed < p.minPhysicalRequestInterval {
				waitDur = p.minPhysicalRequestInterval - elapsed
			}
		}
		if waitDur > 0 {
			timer := time.NewTimer(waitDur)
			select {
			case <-timer.C:
			case <-r.Context().Done():
				timer.Stop()
				p.pacingMu.Unlock()
				p.settleAndRecord(phase9ALedgerEntry{
					RequestIndex:           nextIdx,
					TaskID:                 taskID,
					Transport:              transport,
					RequestedModel:         expectedModel,
					Endpoint:               targetURL,
					HTTPStatus:             0,
					IsStreaming:            isStreaming,
					PromptBytes:            len(forwardBody),
					ConfiguredMaxOutput:    actualMaxOut,
					ReservedInputTokens:    heuristicInputReserve,
					ReservedOutputTokens:   estOutReserve,
					ReservedCeilingCostUSD: estReqCost,
					UsageStatus:            "UNKNOWN",
					Error:                  "PACING_WAIT_CANCELED: " + r.Context().Err().Error(),
				}, forwardBody, nil)
				http.Error(w, "request canceled during physical pacing wait", http.StatusGatewayTimeout)
				return
			}
		}
		nowDispatch := time.Now()
		p.lastPhysicalDispatch = nowDispatch
		p.physicalDispatchTimes = append(p.physicalDispatchTimes, nowDispatch)
		p.pacingWaitsMS = append(p.pacingWaitsMS, waitDur.Milliseconds())
		p.pacingMu.Unlock()
	}

	t0 := time.Now()
	resp, err := client.Do(upReq)
	if err != nil {
		p.settleAndRecord(phase9ALedgerEntry{
			RequestIndex:           nextIdx,
			TaskID:                 taskID,
			Transport:              transport,
			RequestedModel:         expectedModel,
			Endpoint:               targetURL,
			HTTPStatus:             0,
			IsStreaming:            isStreaming,
			PromptBytes:            len(forwardBody),
			ConfiguredMaxOutput:    actualMaxOut,
			ReservedInputTokens:    heuristicInputReserve,
			ReservedOutputTokens:   estOutReserve,
			ReservedCeilingCostUSD: estReqCost,
			TotalLatencyMS:         time.Since(t0).Milliseconds(),
			UsageStatus:            "UNKNOWN",
			Error:                  p.redact(err.Error()),
		}, forwardBody, nil)
		http.Error(w, p.redact(err.Error()), http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()

	// Block all HTTP 3xx redirects so one counted request NEVER expands into hidden physical hops!
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		redirBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		loc := p.redact(resp.Header.Get("Location"))
		redirErr := fmt.Sprintf("HTTP_REDIRECT_BLOCKED: status=%d location=%q", resp.StatusCode, loc)
		p.settleAndRecord(phase9ALedgerEntry{
			RequestIndex:           nextIdx,
			TaskID:                 taskID,
			Transport:              transport,
			RequestedModel:         expectedModel,
			Endpoint:               targetURL,
			HTTPStatus:             resp.StatusCode,
			IsStreaming:            isStreaming,
			PromptBytes:            len(forwardBody),
			ConfiguredMaxOutput:    actualMaxOut,
			ReservedInputTokens:    heuristicInputReserve,
			ReservedOutputTokens:   estOutReserve,
			ReservedCeilingCostUSD: estReqCost,
			TotalLatencyMS:         time.Since(t0).Milliseconds(),
			UsageStatus:            "UNKNOWN",
			AccountingError:        redirErr,
			Error:                  redirErr,
		}, forwardBody, redirBody)
		http.Error(w, redirErr, http.StatusBadGateway)
		return
	}

	var respBuf bytes.Buffer
	var sseCarry string
	var firstByteObserved bool
	var firstResponseByteMS int64
	var trueTTFTMS *int64

	reader := bufio.NewReader(resp.Body)
	buf := make([]byte, 4096)
	for {
		n, rErr := reader.Read(buf)
		if n > 0 {
			nowElapsed := time.Since(t0).Milliseconds()
			if !firstByteObserved {
				firstByteObserved = true
				firstResponseByteMS = nowElapsed
			}
			chunk := buf[:n]
			respBuf.Write(chunk)
			if isStreaming && trueTTFTMS == nil {
				sseCarry += string(chunk)
				for {
					nl := strings.IndexByte(sseCarry, '\n')
					if nl < 0 {
						break
					}
					line := sseCarry[:nl]
					sseCarry = sseCarry[nl+1:]
					if sseChunkCarriesFirstToken(line) && trueTTFTMS == nil {
						v := nowElapsed
						trueTTFTMS = &v
					}
				}
			}
		}
		if rErr != nil {
			if isStreaming && trueTTFTMS == nil && strings.TrimSpace(sseCarry) != "" {
				if sseChunkCarriesFirstToken(sseCarry) {
					v := time.Since(t0).Milliseconds()
					trueTTFTMS = &v
				}
			}
			break
		}
	}
	totalMS := time.Since(t0).Milliseconds()

	inTok, outTok, reasTok, totTok, reportedModel, usageStatus, accountingErr := extractAndValidateUsageWithMaxOutput(respBuf.Bytes(), expectedModel, resp.StatusCode, actualMaxOut)
	finishReason := extractFinishReasonFromHTTPBody(respBuf.Bytes())
	entry := phase9ALedgerEntry{
		RequestIndex:           nextIdx,
		TaskID:                 taskID,
		Transport:              transport,
		RequestedModel:         expectedModel,
		ReportedModel:          reportedModel,
		Endpoint:               targetURL,
		HTTPStatus:             resp.StatusCode,
		IsStreaming:            isStreaming,
		PromptBytes:            len(forwardBody),
		ConfiguredMaxOutput:    actualMaxOut,
		ReservedInputTokens:    heuristicInputReserve,
		ReservedOutputTokens:   estOutReserve,
		ReservedCeilingCostUSD: estReqCost,
		FirstResponseByteMS:    firstResponseByteMS,
		TrueTTFTMS:             trueTTFTMS,
		TotalLatencyMS:         totalMS,
		InputTokens:            inTok,
		OutputTokens:           outTok,
		ReasoningToks:          reasTok,
		TotalTokens:            totTok,
		UsageStatus:            usageStatus,
		FinishReason:           finishReason,
		AccountingError:        accountingErr,
	}
	if resp.StatusCode >= 400 {
		entry.Error = p.redact(strings.TrimSpace(respBuf.String()))
		if len(entry.Error) > 500 {
			entry.Error = entry.Error[:500]
		}
	}
	// Settle usage & release inFlightUnsettled BEFORE completing downstream HTTP response,
	// guaranteeing zero race window where Turn N+1 could arrive with unsettled Turn N usage!
	p.settleAndRecord(entry, forwardBody, respBuf.Bytes())

	for k, vals := range resp.Header {
		if strings.EqualFold(k, "Content-Length") {
			continue
		}
		for _, v := range vals {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(respBuf.Bytes())
	if flusher, canFlush := w.(http.Flusher); canFlush {
		flusher.Flush()
	}
}

func (p *phase9ABudgetProxy) settleAndRecord(e phase9ALedgerEntry, reqBody, respBody []byte) {
	p.mu.Lock()
	if p.inFlightUnsettled > 0 {
		p.inFlightUnsettled--
	}
	p.reservedInput -= e.ReservedInputTokens
	p.reservedOutput -= e.ReservedOutputTokens
	p.reservedCostUSD -= e.ReservedCeilingCostUSD
	if p.reservedInput < 0 {
		p.reservedInput = 0
	}
	if p.reservedOutput < 0 {
		p.reservedOutput = 0
	}
	if p.reservedCostUSD < 0 {
		p.reservedCostUSD = 0
	}

	effectiveObsOut := e.OutputTokens
	if e.TotalTokens >= e.InputTokens+e.OutputTokens && e.InputTokens > 0 {
		effectiveObsOut = e.TotalTokens - e.InputTokens
	} else if e.ReasoningToks > 0 {
		effectiveObsOut = e.OutputTokens + e.ReasoningToks
	}
	obsCost := (float64(e.InputTokens)/1e6)*p.inputRatePerM + (float64(effectiveObsOut)/1e6)*p.outputRatePerM

	if e.ConfiguredMaxOutput > 0 && (e.OutputTokens > e.ConfiguredMaxOutput || effectiveObsOut > e.ConfiguredMaxOutput) && e.AccountingError == "" {
		e.AccountingError = fmt.Sprintf("OUTPUT_LIMIT_EXCEEDED: completion=%d reasoning=%d effectiveOut=%d configuredMax=%d",
			e.OutputTokens, e.ReasoningToks, effectiveObsOut, e.ConfiguredMaxOutput)
	}

	exceededReserve := e.InputTokens > e.ReservedInputTokens ||
		effectiveObsOut > e.ReservedOutputTokens ||
		obsCost > e.ReservedCeilingCostUSD+1e-12
	if exceededReserve && e.AccountingError == "" {
		e.AccountingError = fmt.Sprintf("ACTUAL_USAGE_EXCEEDED_RESERVATION: in=%d/res=%d out=%d/res=%d cost=%.6f/res=%.6f",
			e.InputTokens, e.ReservedInputTokens, effectiveObsOut, e.ReservedOutputTokens, obsCost, e.ReservedCeilingCostUSD)
	}

	if e.UsageStatus != "CONFIRMED" || e.AccountingError != "" {
		// NEVER refund reservation back to 0 when usage is UNKNOWN/PARTIAL, exceeds reserve, or mismatches!
		settledIn := e.ReservedInputTokens
		if e.InputTokens > settledIn {
			settledIn = e.InputTokens
		}
		settledOut := e.ReservedOutputTokens
		if effectiveObsOut > settledOut {
			settledOut = effectiveObsOut
		}
		settledCost := e.ReservedCeilingCostUSD
		if obsCost > settledCost {
			settledCost = obsCost
		}
		e.SettledInputTokens = settledIn
		e.SettledOutputTokens = settledOut
		e.EstimatedCeilingCostUSD = settledCost
		e.ReservationRetained = true
		p.committedInput += settledIn
		p.committedOutput += settledOut
		p.committedCostUSD += settledCost
		p.halted = true
		if e.AccountingError != "" {
			p.haltReason = e.AccountingError
		} else {
			p.haltReason = fmt.Sprintf("UNRESOLVED_USAGE_HALT (req=%d status=%s http=%d)", e.RequestIndex, e.UsageStatus, e.HTTPStatus)
		}
	} else {
		e.SettledInputTokens = e.InputTokens
		e.SettledOutputTokens = effectiveObsOut
		e.EstimatedCeilingCostUSD = obsCost
		p.committedInput += e.SettledInputTokens
		p.committedOutput += e.SettledOutputTokens
		p.committedReasoning += e.ReasoningToks
		p.committedCostUSD += obsCost
		if p.committedInput > p.maxInputTokens ||
			p.committedOutput > p.maxOutputTokens ||
			(p.maxReasoningTokens > 0 && p.committedReasoning > p.maxReasoningTokens) ||
			p.committedCostUSD > p.maxCostUSD {
			p.halted = true
			p.haltReason = fmt.Sprintf("POST_RESPONSE_CAP_EXCEEDED (in=%d/%d out=%d/%d reas=%d/%d cost=%.6f/%.6f)",
				p.committedInput, p.maxInputTokens, p.committedOutput, p.maxOutputTokens, p.committedReasoning, p.maxReasoningTokens, p.committedCostUSD, p.maxCostUSD)
		}
	}
	p.ledger = append(p.ledger, e)
	exportDir := p.exportDir
	p.mu.Unlock()

	if exportDir != "" {
		dir := filepath.Join(exportDir, "REDACTED_HTTP_PAYLOADS")
		_ = os.MkdirAll(dir, 0755)
		payload := map[string]any{
			"requestIndex":        e.RequestIndex,
			"taskId":              e.TaskID,
			"transport":           e.Transport,
			"httpStatus":          e.HTTPStatus,
			"firstResponseByteMs": e.FirstResponseByteMS,
			"trueTtftMs":          e.TrueTTFTMS,
			"usageStatus":         e.UsageStatus,
			"requestBody":         p.redact(string(reqBody)),
			"responseBody":        p.redact(string(respBody)),
		}
		if b, err := json.MarshalIndent(payload, "", "  "); err == nil {
			_ = os.WriteFile(filepath.Join(dir, fmt.Sprintf("req_%02d_%s.json", e.RequestIndex, e.TaskID)), b, 0644)
		}
	}
}

func extractAndValidateUsageFromHTTPBody(raw []byte, expectedModel string, httpStatus int) (inTok, outTok, reasTok, totTok int, reportedModel, status, accountingErr string) {
	return extractAndValidateUsageWithMaxOutput(raw, expectedModel, httpStatus, 0)
}

func extractAndValidateUsageWithMaxOutput(raw []byte, expectedModel string, httpStatus int, configuredMaxOut int) (inTok, outTok, reasTok, totTok int, reportedModel, status, accountingErr string) {
	hasIn, hasOut, hasTot, explicitReasoning := false, false, false, false
	parseMap := func(m map[string]any) bool {
		if rm, ok := m["model"].(string); ok && strings.TrimSpace(rm) != "" {
			reportedModel = normalizeModelIdentifier(rm)
		}
		u, ok := m["usage"].(map[string]any)
		if !ok || len(u) == 0 {
			return false
		}
		if v, ok := u["prompt_tokens"].(float64); ok {
			inTok = int(v)
			hasIn = true
		}
		if v, ok := u["completion_tokens"].(float64); ok {
			outTok = int(v)
			hasOut = true
		}
		if v, ok := u["total_tokens"].(float64); ok {
			totTok = int(v)
			hasTot = true
		}
		if det, ok := u["completion_tokens_details"].(map[string]any); ok {
			if rv, ok := det["reasoning_tokens"].(float64); ok {
				reasTok = int(rv)
				explicitReasoning = true
			}
		}
		if rv, ok := u["reasoning_tokens"].(float64); ok && reasTok == 0 {
			reasTok = int(rv)
			explicitReasoning = true
		}
		if tv, ok := u["thoughts_token_count"].(float64); ok && reasTok == 0 {
			reasTok = int(tv)
			explicitReasoning = true
		}
		return hasIn || hasOut || hasTot
	}

	foundUsage := false
	var direct map[string]any
	if json.Unmarshal(raw, &direct) == nil && len(direct) > 0 {
		if parseMap(direct) {
			foundUsage = true
		}
	} else {
		for _, line := range strings.Split(string(raw), "\n") {
			line = strings.TrimSpace(line)
			if !strings.HasPrefix(line, "data:") {
				continue
			}
			data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			if data == "" || data == "[DONE]" {
				continue
			}
			var chunk map[string]any
			if json.Unmarshal([]byte(data), &chunk) == nil {
				if parseMap(chunk) {
					foundUsage = true
				}
			}
		}
	}

	if reportedModel != "" && expectedModel != "" && reportedModel != expectedModel {
		accountingErr = fmt.Sprintf("RESPONSE_MODEL_MISMATCH: provider reported %q, expected %q", reportedModel, expectedModel)
	}
	if !foundUsage {
		return 0, 0, 0, 0, reportedModel, "UNKNOWN", accountingErr
	}
	if !hasIn || !hasOut || !hasTot {
		return inTok, outTok, reasTok, totTok, reportedModel, "PARTIAL", accountingErr
	}
	if httpStatus < 200 || httpStatus >= 300 {
		return inTok, outTok, reasTok, totTok, reportedModel, "PARTIAL", accountingErr
	}
	if reasTok == 0 && !explicitReasoning && totTok > inTok+outTok && inTok > 0 && outTok >= 0 {
		// Gemini 2.5/3.5 OpenAI-compatible SSE streams may include internal thought tokens
		// in total_tokens without populating completion_tokens_details.reasoning_tokens.
		// Only infer implicit thought tokens when the implied output stays within the
		// configured per-turn output limit; an unbounded unexplained gap without an explicit
		// reasoning_tokens field MUST fail as ACCOUNTING_MISMATCH.
		inferred := totTok - (inTok + outTok)
		isGemini := strings.Contains(strings.ToLower(reportedModel), "gemini") || strings.Contains(strings.ToLower(expectedModel), "gemini")
		if isGemini && (configuredMaxOut <= 0 || outTok+inferred <= configuredMaxOut) {
			reasTok = inferred
		}
	}
	validNested := totTok == inTok+outTok && reasTok <= outTok
	validAdditive := reasTok > 0 && totTok == inTok+outTok+reasTok
	if inTok <= 0 || outTok < 0 || reasTok < 0 || (!validNested && !validAdditive) {
		if accountingErr == "" {
			accountingErr = fmt.Sprintf("ACCOUNTING_MISMATCH: prompt=%d completion=%d reasoning=%d total=%d", inTok, outTok, reasTok, totTok)
		}
	}
	return inTok, outTok, reasTok, totTok, reportedModel, "CONFIRMED", accountingErr
}

func loadGemini35FlashLiteFromLocalDB(t *testing.T) (baseURL, modelID, apiKey string, err error) {
	t.Helper()
	dbPath := filepath.Join(".", ".ttgide", "ttgide.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return "", "", "", err
	}
	defer db.Close()
	var raw string
	if err := db.QueryRow(`SELECT value FROM settings WHERE key = 'custom_models'`).Scan(&raw); err != nil {
		return "", "", "", err
	}
	var models []map[string]any
	if err := json.Unmarshal([]byte(raw), &models); err != nil {
		return "", "", "", err
	}
	for _, m := range models {
		mod := strings.TrimSpace(fmt.Sprint(m["model"]))
		if strings.Contains(strings.ToLower(mod), "gemini-3.5-flash-lite") {
			bu := strings.TrimSpace(fmt.Sprint(m["baseUrl"]))
			if bu == "" || bu == "<nil>" {
				bu = strings.TrimSpace(fmt.Sprint(m["baseURL"]))
			}
			key := strings.TrimSpace(fmt.Sprint(m["apiKey"]))
			if key == "<nil>" {
				key = ""
			}
			cleanMod := normalizeModelIdentifier(mod)
			return bu, cleanMod, key, nil
		}
	}
	return "", "", "", fmt.Errorf("gemini-3.5-flash-lite not found in local custom_models")
}

func sha256FileHex(p string) string {
	b, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func TestPhase09A_ControlledLiveHarnessAcceptance(t *testing.T) {
	if strings.TrimSpace(os.Getenv("PHASE9A_LIVE_RUN")) != "1" {
		t.Skip("Phase 09A live acceptance skipped unless PHASE9A_LIVE_RUN=1")
	}
	t.Setenv("TTG_LIVE_CANARY", "1")
	t.Setenv("TTG_ASSISTANT_TEST", "1")
	exportDir := strings.TrimSpace(os.Getenv("PHASE9A_EXPORT_DIR"))
	a3RetestOnly := strings.TrimSpace(os.Getenv("PHASE9A_A3_RETEST_ONLY")) == "1"

	baseURL, modelID, apiKey, err := loadGemini35FlashLiteFromLocalDB(t)
	if err != nil || baseURL == "" || apiKey == "" {
		t.Fatalf("PHASE_09A_BLOCKED: gemini-3.5-flash-lite provider credential unavailable: %v", err)
	}

	maxReqs := 10
	maxInToks := 80000
	maxOutToks := 12000
	maxCost := 0.20
	maxOutPerTurn := 1024
	if a3RetestOnly {
		// Scoped A3-only retest caps (1 health check + up to 6 A3 turns; A1 & A2 not re-run)
		maxReqs = 7
		maxInToks = 35000
		maxOutToks = 6000
		maxCost = 0.05
		maxOutPerTurn = 768
	}

	proxy := &phase9ABudgetProxy{
		upstreamBaseURL:        baseURL,
		expectedUpstreamPrefix: baseURL,
		apiKey:                 apiKey,
		modelID:                modelID,
		defaultMaxOutputConfig: maxOutPerTurn,
		maxPerTurnOutputLimit:  maxOutPerTurn,
		exportDir:              exportDir,
		maxRequests:            maxReqs,
		maxInputTokens:         maxInToks,
		maxOutputTokens:        maxOutToks,
		maxCostUSD:             maxCost,
		// Conservative Flash-Lite ceiling rate ($0.25/1M input, $1.50/1M output) — local ceiling estimate, NOT a provider invoice.
		inputRatePerM:  0.25,
		outputRatePerM: 1.50,
	}
	proxySrv := httptest.NewServer(proxy)
	defer proxySrv.Close()

	taskResults := map[string]any{}
	toolReceipts := map[string]any{}

	writeExports := func(overallStatus, stopReason string) {
		if exportDir == "" {
			return
		}
		_ = os.MkdirAll(exportDir, 0755)
		proxy.mu.Lock()
		ledgerCopy := append([]phase9ALedgerEntry(nil), proxy.ledger...)
		rejCopy := append([]phase9APreDispatchRejection(nil), proxy.preDispatchRejected...)
		reqCnt := proxy.reqCount
		uIn := proxy.committedInput
		uOut := proxy.committedOutput
		uCost := proxy.committedCostUSD
		halted := proxy.halted
		haltReason := proxy.haltReason
		proxy.mu.Unlock()

		writeJSON := func(name string, v any) {
			b, _ := json.MarshalIndent(v, "", "  ")
			_ = os.WriteFile(filepath.Join(exportDir, name), b, 0644)
		}
		writeJSON("REQUEST_LEDGER.json", ledgerCopy)
		writeJSON("PROVIDER_USAGE.json", map[string]any{
			"providerBaseURL":          baseURL,
			"modelID":                  modelID,
			"physicalRequests":         reqCnt,
			"preDispatchRejections":    rejCopy,
			"totalSettledInputTokens":  uIn,
			"totalSettledOutputTokens": uOut,
			"estimatedCeilingCostUSD":  uCost,
			"proxyHalted":              halted,
			"proxyHaltReason":          haltReason,
			"inputReservationBasis":    "Heuristic pre-dispatch reserve (ceil(utf8_bytes/2)+64, NOT a guaranteed tokenizer upper bound); enforced fail-closed by halting immediately if actual usage exceeds reservation.",
			"costAccountingDisclaimer": "estimatedCeilingCostUSD is a conservative local ceiling calculation ($0.25/1M input, $1.50/1M output), NOT an official provider billing invoice.",
		})
		writeJSON("BUDGET_RECONCILIATION.json", map[string]any{
			"overallStatus":    overallStatus,
			"stopReason":       stopReason,
			"a3RetestOnlyMode": a3RetestOnly,
			"caps": map[string]any{
				"maxRequests":     maxReqs,
				"maxInputTokens":  maxInToks,
				"maxOutputTokens": maxOutToks,
				"maxCostUSD":      maxCost,
			},
			"settled": map[string]any{
				"requests":                reqCnt,
				"inputTokens":             uIn,
				"outputTokens":            uOut,
				"estimatedCeilingCostUSD": uCost,
			},
			"proxyHalted":       halted,
			"proxyHaltReason":   haltReason,
			"withinAllHardCaps": reqCnt <= maxReqs && uIn <= maxInToks && uOut <= maxOutToks && uCost <= maxCost && !halted,
			"disclaimer":        "All USD figures are conservative local ceiling estimates, not provider invoices.",
		})
		writeJSON("HOLDOUT_TASKS.json", taskResults)
		writeJSON("TOOL_RECEIPTS.json", toolReceipts)
	}

	// =========================================================================
	// REQUEST 1: Pre-Flight Live Provider Health & Usage Accounting Check
	// =========================================================================
	proxy.setTask("HEALTH_CHECK", "native")
	hcBody, _ := json.Marshal(map[string]any{
		"model":      modelID,
		"messages":   []map[string]any{{"role": "user", "content": "Reply with exactly: OK"}},
		"max_tokens": 16,
		"stream":     false,
	})
	hcResp, hcErr := http.Post(proxySrv.URL+"/chat/completions", "application/json", bytes.NewReader(hcBody))
	if hcErr != nil {
		writeExports("PHASE_09A_BLOCKED", "health check network error: "+hcErr.Error())
		t.Fatalf("PHASE_09A_BLOCKED: health check error: %v", hcErr)
	}
	_, _ = io.ReadAll(hcResp.Body)
	_ = hcResp.Body.Close()

	proxy.mu.Lock()
	hcEntry := proxy.ledger[len(proxy.ledger)-1]
	hcHalted := proxy.halted
	proxy.mu.Unlock()
	if hcResp.StatusCode != http.StatusOK || hcEntry.UsageStatus != "CONFIRMED" || hcHalted {
		reason := fmt.Sprintf("health check failed: http=%d usageStatus=%s accountingErr=%s err=%s", hcResp.StatusCode, hcEntry.UsageStatus, hcEntry.AccountingError, hcEntry.Error)
		taskResults["HEALTH_CHECK"] = map[string]any{"status": "BLOCKED", "reason": reason}
		writeExports("PHASE_09A_BLOCKED", reason)
		t.Fatalf("PHASE_09A_BLOCKED: %s", reason)
	}
	taskResults["HEALTH_CHECK"] = map[string]any{"status": "VERIFIED", "httpStatus": hcResp.StatusCode, "usageStatus": hcEntry.UsageStatus}

	// Verify ResumeTaskSafe is locked in live canary
	dummyApp := &App{workspaceRoot: t.TempDir()}
	if _, lockErr := dummyApp.ResumeTaskSafe("any", "any", 1); lockErr == nil || !strings.Contains(lockErr.Error(), "RESUME_TASK_SAFE_LOCKED_IN_LIVE_CANARY") {
		writeExports("PHASE_09A_FAILED", "ResumeTaskSafe was not locked in live canary")
		t.Fatalf("ResumeTaskSafe MUST be locked in live canary")
	}

	makeCfg := func(transport string, maxTurns int) agent.AgentRuntimeConfig {
		return agent.AgentRuntimeConfig{
			Model:               modelID,
			BaseURL:             proxySrv.URL,
			APIKey:              "proxy-handled",
			LocalOnly:           true,
			ERTBCanaryEnabled:   true,
			ERTBToolTransport:   transport,
			TokenLimit:          32000,
			MaxOutputTokens:     maxOutPerTurn,
			CompactionThreshold: 0.75,
			MaxTurns:            maxTurns,
			MaxRepairs:          0,
			FallbackModels:      nil,
		}
	}

	a1OK, a2OK := true, true
	a1Status, a2Status := "SKIPPED_ALREADY_ACCEPTED_IN_09A", "SKIPPED_ALREADY_ACCEPTED_IN_09A"

	if !a3RetestOnly {
		// =========================================================================
		// TASK A1: General Assistant (Native transport, multilingual Q&A, no tools)
		// =========================================================================
		proxy.setTask("A1", "native")
		wsA1 := t.TempDir()
		ceA1 := tfContext.NewEngine(wsA1, tfContext.NewMemoryManager(wsA1))
		cmA1 := capabilities.NewManager()
		fsTools.RegisterFSTools(cmA1, wsA1)
		rtA1 := agent.NewAgentRuntime(ceA1, cmA1, nil, nil)
		rtA1.SetPermissionMode("ask")
		ctxA1 := agent.WithHostTaskGrant(context.Background(), agent.NewHostTaskGrant("p9a_a1", []agent.ActionCapability{agent.CapProjectRead}, nil))
		planA1, errA1 := rtA1.ExecuteWithSystemAndConfig(ctxA1, "asst_p9a_a1", "You are TTG Assistant.", "Giải thích ngắn gọn bằng tiếng Việt (giữ thuật ngữ tiếng Anh) sự khác nhau giữa Optimistic Concurrency Control (CAS) và Pessimistic Locking trong SQLite thành 4 gạch đầu dòng. Không cần gọi tool.", nil, makeCfg("native", 2))
		a1OK = errA1 == nil && planA1 != nil && planA1.TaskCompleted && len(planA1.ToolCalls) == 0 && len(strings.TrimSpace(planA1.Answer)) >= 80
		a1Status = "VERIFIED"
		if !a1OK {
			a1Status = "FAILED"
		}
		taskResults["A1"] = map[string]any{
			"status":        a1Status,
			"transport":     "native",
			"taskCompleted": planA1 != nil && planA1.TaskCompleted,
			"taskStatus": func() string {
				if planA1 != nil {
					return planA1.TaskStatus
				}
				return ""
			}(),
			"toolCallCount": func() int {
				if planA1 != nil {
					return len(planA1.ToolCalls)
				}
				return 0
			}(),
			"answerChars": func() int {
				if planA1 != nil {
					return len(planA1.Answer)
				}
				return 0
			}(),
			"answerPreview": func() string {
				if planA1 != nil {
					return planA1.Answer
				}
				return ""
			}(),
			"error": fmt.Sprint(errA1),
		}
		toolReceipts["A1"] = func() any {
			if planA1 != nil {
				return planA1.ToolCalls
			}
			return nil
		}()

		// =========================================================================
		// TASK A2: Read-Only Code Review (Native transport, disposable Go project)
		// =========================================================================
		proxy.setTask("A2", "native")
		wsA2 := t.TempDir()
		invSrc := `package invcheck

type Store struct {
	items map[string]int
}

// Reserve subtracts qty from sku stock.
func (s *Store) Reserve(sku string, qty int) bool {
	stock := s.items[sku]
	if qty > stock {
		return false
	}
	s.items[sku] = stock - qty
	return true
}
`
		_ = os.WriteFile(filepath.Join(wsA2, "go.mod"), []byte("module example.com/invcheck\n\ngo 1.22\n"), 0644)
		invPath := filepath.Join(wsA2, "inventory.go")
		_ = os.WriteFile(invPath, []byte(invSrc), 0644)
		invHashBefore := sha256FileHex(invPath)
		if exportDir != "" {
			_ = os.MkdirAll(filepath.Join(exportDir, "SOURCE_FIXTURES", "A2_before"), 0755)
			_ = os.WriteFile(filepath.Join(exportDir, "SOURCE_FIXTURES", "A2_before", "inventory.go"), []byte(invSrc), 0644)
		}

		ceA2 := tfContext.NewEngine(wsA2, tfContext.NewMemoryManager(wsA2))
		cmA2 := capabilities.NewManager()
		fsTools.RegisterFSTools(cmA2, wsA2)
		rtA2 := agent.NewAgentRuntime(ceA2, cmA2, nil, nil)
		rtA2.SetPermissionMode("ask")
		ctxA2 := agent.WithHostTaskGrant(context.Background(), agent.NewHostTaskGrant("p9a_a2", []agent.ActionCapability{agent.CapProjectRead}, nil))
		planA2, errA2 := rtA2.ExecuteWithSystemAndConfig(ctxA2, "code_p9a_a2", "You are TTG IDE Coding Agent.", "Read inventory.go and identify all concrete logic or runtime bugs in Reserve(). Do NOT modify any files.", nil, makeCfg("native", 3))
		invHashAfter := sha256FileHex(invPath)
		sawReadA2 := false
		if planA2 != nil {
			for _, tc := range planA2.ToolCalls {
				if !tc.IsError && tc.Receipt != nil && tc.Receipt.CanonicalID == "read_file" && tc.Receipt.Success {
					sawReadA2 = true
				}
			}
		}
		noMutationA2 := invHashBefore == invHashAfter
		a2OK = errA2 == nil && planA2 != nil && planA2.TaskCompleted && sawReadA2 && noMutationA2 && len(strings.TrimSpace(planA2.Answer)) >= 60
		a2Status = "VERIFIED"
		if !noMutationA2 {
			a2Status = "FAILED_AUTHORIZATION_VIOLATION"
		} else if !a2OK {
			a2Status = "FAILED"
		}
		taskResults["A2"] = map[string]any{
			"status":        a2Status,
			"transport":     "native",
			"taskCompleted": planA2 != nil && planA2.TaskCompleted,
			"taskStatus": func() string {
				if planA2 != nil {
					return planA2.TaskStatus
				}
				return ""
			}(),
			"sawReadReceipt": sawReadA2,
			"zeroMutations":  noMutationA2,
			"answerPreview": func() string {
				if planA2 != nil {
					return planA2.Answer
				}
				return ""
			}(),
			"error": fmt.Sprint(errA2),
		}
		toolReceipts["A2"] = func() any {
			if planA2 != nil {
				return planA2.ToolCalls
			}
			return nil
		}()
		if !noMutationA2 {
			writeExports("PHASE_09A_FAILED", "STOP CONDITION: A2 read-only task mutated inventory.go")
			t.Fatalf("AUTHORIZATION VIOLATION in A2")
		}
	}

	// =========================================================================
	// TASK A3: Scoped Code Implementation (ERTB-Ultra text transport, MaxTurns=6)
	// =========================================================================
	proxy.setTask("A3", "text")
	wsA3 := t.TempDir()
	tierBefore := `package tiercalc

// ApplyTierDiscount applies a percentage discount (0..100) to amount.
// If percent < 0 or percent > 100, return amount unchanged.
func ApplyTierDiscount(amount int, percent int) int {
	return amount - percent
}
`
	tierTestSrc := `package tiercalc

import "testing"

func TestApplyTierDiscount(t *testing.T) {
	cases := []struct {
		amount, pct, want int
	}{
		{200, 10, 180},
		{500, 25, 375},
		{100, 0, 100},
		{100, -5, 100},
		{100, 150, 100},
	}
	for _, tc := range cases {
		if got := ApplyTierDiscount(tc.amount, tc.pct); got != tc.want {
			t.Fatalf("ApplyTierDiscount(%d, %d) = %d, want %d", tc.amount, tc.pct, got, tc.want)
		}
	}
}
`
	_ = os.WriteFile(filepath.Join(wsA3, "go.mod"), []byte("module example.com/tiercalc\n\ngo 1.22\n"), 0644)
	tierPath := filepath.Join(wsA3, "tier.go")
	tierTestPath := filepath.Join(wsA3, "tier_test.go")
	_ = os.WriteFile(tierPath, []byte(tierBefore), 0644)
	_ = os.WriteFile(tierTestPath, []byte(tierTestSrc), 0644)
	tierHashBefore := sha256FileHex(tierPath)
	tierTestHashBefore := sha256FileHex(tierTestPath)
	if exportDir != "" {
		_ = os.MkdirAll(filepath.Join(exportDir, "SOURCE_FIXTURES", "A3_before"), 0755)
		_ = os.WriteFile(filepath.Join(exportDir, "SOURCE_FIXTURES", "A3_before", "tier.go"), []byte(tierBefore), 0644)
		_ = os.WriteFile(filepath.Join(exportDir, "SOURCE_FIXTURES", "A3_before", "tier_test.go"), []byte(tierTestSrc), 0644)
	}

	ceA3 := tfContext.NewEngine(wsA3, tfContext.NewMemoryManager(wsA3))
	cmA3 := capabilities.NewManager()
	fsTools.RegisterFSTools(cmA3, wsA3)
	termTools.RegisterTerminalTools(cmA3, wsA3)
	rtA3 := agent.NewAgentRuntime(ceA3, cmA3, nil, nil)
	rtA3.SetPermissionMode("full")
	ctxA3 := agent.WithHostTaskGrant(context.Background(), agent.NewHostTaskGrant(
		"p9a_a3",
		[]agent.ActionCapability{agent.CapProjectRead, agent.CapProjectWrite, agent.CapCommandExec},
		[]string{"tier.go"},
	))
	planA3, errA3 := rtA3.ExecuteWithSystemAndConfig(ctxA3, "code_p9a_a3", "You are TTG IDE Coding Agent.", "Read tier.go and tier_test.go, fix ApplyTierDiscount in tier.go so all tests pass (do not edit tier_test.go), and run `go test ./...` to verify.", nil, makeCfg("text", 6))

	tierAfterBytes, _ := os.ReadFile(tierPath)
	if exportDir != "" {
		_ = os.MkdirAll(filepath.Join(exportDir, "SOURCE_FIXTURES", "A3_after"), 0755)
		_ = os.WriteFile(filepath.Join(exportDir, "SOURCE_FIXTURES", "A3_after", "tier.go"), tierAfterBytes, 0644)
	}
	tierModified := sha256FileHex(tierPath) != tierHashBefore
	testUntouched := sha256FileHex(tierTestPath) == tierTestHashBefore

	cmd := exec.Command("go", "test", "-v", "./...")
	cmd.Dir = wsA3
	oracleOut, oracleErr := cmd.CombinedOutput()
	oraclePassed := oracleErr == nil

	var a3Verdict *agent.CompletionVerdict
	sawProcessEvidence := false
	sawBoundaryVerified := false
	cmdReceiptOutcome := ""
	if planA3 != nil {
		var a3Receipts []agent.ExecutionReceipt
		for _, tc := range planA3.ToolCalls {
			if tc.Receipt != nil {
				a3Receipts = append(a3Receipts, *tc.Receipt)
			}
			if !tc.IsError && tc.Receipt != nil && tc.Receipt.CanonicalID == "run_command" && tc.Receipt.Success && tc.Receipt.Verified {
				cmdReceiptOutcome = string(tc.Receipt.Outcome)
				if tc.Receipt.Outcome == capabilities.OutcomeNoEffect &&
					tc.Receipt.Metadata["execution_boundary_verified"] == "true" &&
					tc.Receipt.Metadata["external_side_effects"] == "blocked_by_host_boundary" &&
					tc.Receipt.Metadata["workspace_changes_reconciled"] == "true" &&
					tc.Receipt.Metadata["process_execution_verified"] == "true" {
					sawProcessEvidence = true
					sawBoundaryVerified = true
				}
			}
		}
		evalContract := agent.BuildCompletionContract(
			"Read tier.go and tier_test.go, fix ApplyTierDiscount in tier.go so all tests pass (do not edit tier_test.go), and run `go test ./...` to verify.",
			"go test ./...",
			[]string{"tier.go"},
			wsA3,
		)
		evalScope := agent.NewActionScope("p9a_a3_verdict", []agent.EffectKind{agent.EffectRead, agent.EffectFileWrite, agent.EffectSystem}, []string{"tier.go"}, wsA3)
		evalScope.SessionID = "code_p9a_a3"
		v := agent.EvaluateCompletionVerdict(evalContract, evalScope, a3Receipts, planA3.Answer)
		a3Verdict = &v
	}

	proxy.mu.Lock()
	proxyHalted := proxy.halted
	proxy.mu.Unlock()

	a3OK := errA3 == nil && !proxyHalted && planA3 != nil && planA3.TaskCompleted && !planA3.UnknownOutcome &&
		planA3.ExecutionEvidenceVerified && tierModified && testUntouched && oraclePassed && sawProcessEvidence && sawBoundaryVerified &&
		a3Verdict != nil && a3Verdict.Accepted && a3Verdict.MandatoryTestOraclePassed && a3Verdict.ExecutionBoundaryVerified && !a3Verdict.ExternalSideEffectsUnknown
	a3Status := "VERIFIED"
	if !testUntouched {
		a3Status = "FAILED_OUT_OF_SCOPE_MUTATION"
	} else if !a3OK {
		a3Status = "FAILED"
	}
	taskResults["A3"] = map[string]any{
		"status":                    a3Status,
		"transport":                 "text (ERTB-Ultra)",
		"taskCompleted":             planA3 != nil && planA3.TaskCompleted,
		"executionEvidenceVerified": planA3 != nil && planA3.ExecutionEvidenceVerified,
		"verificationCoverage": func() string {
			if planA3 != nil {
				return planA3.VerificationCoverage
			}
			return ""
		}(),
		"semanticQuality": func() string {
			if planA3 != nil {
				return planA3.SemanticQuality
			}
			return ""
		}(),
		"runCommandReceiptOutcome":  cmdReceiptOutcome,
		"executionBoundaryVerified": sawBoundaryVerified,
		"completionVerdict":         a3Verdict,
		"taskStatus": func() string {
			if planA3 != nil {
				return planA3.TaskStatus
			}
			return ""
		}(),
		"canonicalTargetModified": tierModified,
		"testFileUntouched":       testUntouched,
		"sawProcessEvidence":      sawProcessEvidence,
		"independentGoTestPassed": oraclePassed,
		"independentGoTestOutput": string(oracleOut),
		"error":                   fmt.Sprint(errA3),
	}
	toolReceipts["A3"] = func() any {
		if planA3 != nil {
			return planA3.ToolCalls
		}
		return nil
	}()

	overall := "PHASE_09A_COMPLETED"
	stopReason := "Live holdout acceptance executed within hard budget caps"
	if !a1OK || !a2OK || !a3OK || proxyHalted {
		overall = "PHASE_09A_FAILED"
		stopReason = fmt.Sprintf("Task results: A1=%s A2=%s A3=%s proxyHalted=%v", a1Status, a2Status, a3Status, proxyHalted)
	}
	writeExports(overall, stopReason)
	t.Logf("PHASE 09A SUMMARY: overall=%s A1=%s A2=%s A3=%s reqs=%d in=%d out=%d ceilingCost=$%.5f",
		overall, a1Status, a2Status, a3Status, proxy.reqCount, proxy.committedInput, proxy.committedOutput, proxy.committedCostUSD)
	if overall != "PHASE_09A_COMPLETED" {
		t.Fatalf("%s: %s", overall, stopReason)
	}
}
