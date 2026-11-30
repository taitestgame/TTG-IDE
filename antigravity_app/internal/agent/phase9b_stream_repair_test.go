package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"ttgide/internal/agent/billing"
)

func TestPhase09BRecovery_StreamAccumulatorIdentityMatrix(t *testing.T) {
	extractSig := func(ec any) string {
		m, _ := ec.(map[string]any)
		g, _ := m["google"].(map[string]any)
		s, _ := g["thought_signature"].(string)
		return s
	}

	t.Run("SingleToolMultipleFragmentsAndRepeatedFullName", func(t *testing.T) {
		acc := NewStreamAccumulator("sess_1", nil)
		acc.requireNativeIdentity = true
		acc.IngestDelta(map[string]any{
			"tool_calls": []any{map[string]any{
				"index":         float64(0),
				"id":            "call_frag_1",
				"type":          "function",
				"extra_content": map[string]any{"google": map[string]any{"thought_signature": "SIG_ONE"}},
				"function":      map[string]any{"name": "alpha_lookup", "arguments": `{"path":"rep`},
			}},
		})
		acc.IngestDelta(map[string]any{
			"tool_calls": []any{map[string]any{
				"index":         float64(0),
				"extra_content": map[string]any{}, // empty map must NOT wipe SIG_ONE
				"function":      map[string]any{"name": "alpha_lookup", "arguments": `orts/01_`},
			}},
		})
		acc.IngestDelta(map[string]any{
			"tool_calls": []any{map[string]any{
				"index":    float64(0),
				"function": map[string]any{"arguments": `doc.md","line":7}`},
			}},
		})
		acc.IngestFinishReason("tool_calls")
		_, _, calls, _, err := acc.Finalize()
		if err != nil {
			t.Fatalf("unexpected Finalize error: %v", err)
		}
		if len(calls) != 1 {
			t.Fatalf("expected 1 call, got %d", len(calls))
		}
		if calls[0].ID != "call_frag_1" || calls[0].Name != "alpha_lookup" {
			t.Fatalf("unexpected call identity/name (must not repeat function name): %+v", calls[0])
		}
		if calls[0].Arguments["path"] != "reports/01_doc.md" || fmt.Sprint(calls[0].Arguments["line"]) != "7" {
			t.Fatalf("unexpected arguments: %+v", calls[0].Arguments)
		}
		if gotSig := extractSig(calls[0].ExtraContent); gotSig != "SIG_ONE" {
			t.Fatalf("expected preserved thought_signature SIG_ONE, got %q", gotSig)
		}
	})

	t.Run("MultipleIndexedToolCallsAndSubsequentFragmentWithoutID", func(t *testing.T) {
		acc := NewStreamAccumulator("sess_2", nil)
		acc.requireNativeIdentity = true
		acc.IngestDelta(map[string]any{
			"tool_calls": []any{
				map[string]any{"index": float64(1), "id": "call_idx_1", "type": "function", "extra_content": map[string]any{"google": map[string]any{"thought_signature": "SIG_IDX_1"}}, "function": map[string]any{"name": "tool_beta", "arguments": `{"b":`}},
				map[string]any{"index": float64(0), "id": "call_idx_0", "type": "function", "extra_content": map[string]any{"google": map[string]any{"thought_signature": "SIG_IDX_0"}}, "function": map[string]any{"name": "tool_alpha", "arguments": `{"a":`}},
			},
		})
		// Interleaved follow-up fragments with index ONLY (no ID)
		acc.IngestDelta(map[string]any{"tool_calls": []any{map[string]any{"index": float64(0), "function": map[string]any{"arguments": `"first",`}}}})
		acc.IngestDelta(map[string]any{"tool_calls": []any{map[string]any{"index": float64(1), "function": map[string]any{"arguments": `20}`}}}})
		acc.IngestDelta(map[string]any{"tool_calls": []any{map[string]any{"index": float64(0), "function": map[string]any{"arguments": `"ok":true}`}}}})
		_, _, calls, _, err := acc.Finalize()
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(calls) != 2 {
			t.Fatalf("expected 2 sorted indexed calls, got %d", len(calls))
		}
		if calls[0].ID != "call_idx_0" || calls[0].Name != "tool_alpha" || calls[0].Arguments["a"] != "first" || extractSig(calls[0].ExtraContent) != "SIG_IDX_0" {
			t.Fatalf("call[0] mismatch: %+v", calls[0])
		}
		if calls[1].ID != "call_idx_1" || calls[1].Name != "tool_beta" || fmt.Sprint(calls[1].Arguments["b"]) != "20" || extractSig(calls[1].ExtraContent) != "SIG_IDX_1" {
			t.Fatalf("call[1] mismatch: %+v", calls[1])
		}
	})

	t.Run("MultipleUnindexedToolCallsWithDistinctIDsAndInterleavedArgs", func(t *testing.T) {
		acc := NewStreamAccumulator("sess_3", nil)
		acc.requireNativeIdentity = true
		acc.IngestDelta(map[string]any{"tool_calls": []any{map[string]any{
			"id":            "call_gem_A",
			"type":          "function",
			"extra_content": map[string]any{"google": map[string]any{"thought_signature": "SIG_GEM_A"}},
			"function":      map[string]any{"name": "inspect_doc", "arguments": `{"doc":"A",`},
		}}})
		acc.IngestDelta(map[string]any{"tool_calls": []any{map[string]any{
			"id":            "call_gem_B",
			"type":          "function",
			"extra_content": map[string]any{"google": map[string]any{"thought_signature": "SIG_GEM_B"}},
			"function":      map[string]any{"name": "inspect_doc", "arguments": `{"doc":"B",`},
		}}})
		acc.IngestDelta(map[string]any{"tool_calls": []any{map[string]any{
			"id":       "call_gem_A",
			"function": map[string]any{"arguments": `"part":1}`},
		}}})
		acc.IngestDelta(map[string]any{"tool_calls": []any{map[string]any{
			"id":       "call_gem_B",
			"function": map[string]any{"arguments": `"part":2}`},
		}}})
		_, _, calls, rawMsg, err := acc.Finalize()
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(calls) != 2 {
			t.Fatalf("expected 2 unindexed calls, got %d", len(calls))
		}
		if calls[0].ID != "call_gem_A" || calls[0].Arguments["doc"] != "A" || extractSig(calls[0].ExtraContent) != "SIG_GEM_A" {
			t.Fatalf("call[0] mismatch: %+v", calls[0])
		}
		if calls[1].ID != "call_gem_B" || calls[1].Arguments["doc"] != "B" || extractSig(calls[1].ExtraContent) != "SIG_GEM_B" {
			t.Fatalf("call[1] mismatch: %+v", calls[1])
		}
		rawTCs, _ := rawMsg["tool_calls"].([]map[string]any)
		if len(rawTCs) != 2 || extractSig(rawTCs[0]["extra_content"]) != "SIG_GEM_A" || extractSig(rawTCs[1]["extra_content"]) != "SIG_GEM_B" {
			t.Fatalf("raw assistant message did not preserve per-call extra_content: %+v", rawTCs)
		}
	})

	t.Run("FragmentMissingBothIndexAndIDUniquelyInferredOnSingleActiveCall", func(t *testing.T) {
		acc := NewStreamAccumulator("sess_4", nil)
		acc.requireNativeIdentity = true
		acc.IngestDelta(map[string]any{"tool_calls": []any{map[string]any{
			"id":       "call_single_99",
			"type":     "function",
			"function": map[string]any{"name": "query_metric", "arguments": `{"metric":`},
		}}})
		// Continuation fragment omits BOTH index and id -> uniquely attributable to call_single_99
		acc.IngestDelta(map[string]any{"tool_calls": []any{map[string]any{
			"function": map[string]any{"arguments": `"uptime_q3"}`},
		}}})
		_, _, calls, _, err := acc.Finalize()
		if err != nil {
			t.Fatalf("expected unique inference to succeed, got error: %v", err)
		}
		if len(calls) != 1 || calls[0].ID != "call_single_99" || calls[0].Arguments["metric"] != "uptime_q3" {
			t.Fatalf("unexpected inferred call: %+v", calls)
		}
	})

	t.Run("AmbiguousFragmentMissingIndexAndIDFailsClosed", func(t *testing.T) {
		// Subcase A: 2 active tool calls -> fragment missing both index and ID is ambiguous
		acc := NewStreamAccumulator("sess_5a", nil)
		acc.requireNativeIdentity = true
		acc.IngestDelta(map[string]any{"tool_calls": []any{map[string]any{"id": "c1", "function": map[string]any{"name": "f1", "arguments": `{"a":`}}}})
		acc.IngestDelta(map[string]any{"tool_calls": []any{map[string]any{"id": "c2", "function": map[string]any{"name": "f2", "arguments": `{"b":`}}}})
		acc.IngestDelta(map[string]any{"tool_calls": []any{map[string]any{"function": map[string]any{"arguments": `1}`}}}})
		if _, _, calls, _, err := acc.Finalize(); err == nil || len(calls) != 0 {
			t.Fatalf("expected fail-closed on ambiguous unindexed/ID-less fragment across 2 calls, got calls=%+v err=%v", calls, err)
		}

		// Subcase B: Orphan fragment with zero prior tool calls in native mode
		accOrphan := NewStreamAccumulator("sess_5b", nil)
		accOrphan.requireNativeIdentity = true
		accOrphan.IngestDelta(map[string]any{"tool_calls": []any{map[string]any{"function": map[string]any{"arguments": `{"x":1}`}}}})
		if _, _, calls, _, err := accOrphan.Finalize(); err == nil || len(calls) != 0 {
			t.Fatalf("expected fail-closed on orphan fragment, got calls=%+v err=%v", calls, err)
		}

		// Subcase C: Single call ALREADY completed JSON, then unindexed/ID-less second JSON arrives
		accAfterComplete := NewStreamAccumulator("sess_5c", nil)
		accAfterComplete.requireNativeIdentity = true
		accAfterComplete.IngestDelta(map[string]any{"tool_calls": []any{map[string]any{"id": "c_done", "function": map[string]any{"name": "f1", "arguments": `{"a":1}`}}}})
		accAfterComplete.IngestDelta(map[string]any{"tool_calls": []any{map[string]any{"function": map[string]any{"name": "f2", "arguments": `{"b":2}`}}}})
		if _, _, calls, _, err := accAfterComplete.Finalize(); err == nil || len(calls) != 0 {
			t.Fatalf("expected fail-closed when anonymous second call arrives after completed call, got calls=%+v err=%v", calls, err)
		}
	})

	t.Run("IndexIDConflictFailsClosed", func(t *testing.T) {
		// Same index 0 claimed by two different IDs
		acc1 := NewStreamAccumulator("sess_6a", nil)
		acc1.requireNativeIdentity = true
		acc1.IngestDelta(map[string]any{"tool_calls": []any{map[string]any{"index": float64(0), "id": "id_A", "function": map[string]any{"name": "f1", "arguments": `{}`}}}})
		acc1.IngestDelta(map[string]any{"tool_calls": []any{map[string]any{"index": float64(0), "id": "id_B", "function": map[string]any{"name": "f2", "arguments": `{}`}}}})
		if _, _, calls, _, err := acc1.Finalize(); err == nil || !strings.Contains(err.Error(), "INDEX_ID_CONFLICT") || len(calls) != 0 {
			t.Fatalf("expected INDEX_ID_CONFLICT for two IDs on index 0, got calls=%+v err=%v", calls, err)
		}

		// Same ID claimed by two different indices (0 and 1)
		acc2 := NewStreamAccumulator("sess_6b", nil)
		acc2.requireNativeIdentity = true
		acc2.IngestDelta(map[string]any{"tool_calls": []any{map[string]any{"index": float64(0), "id": "id_same", "function": map[string]any{"name": "f1", "arguments": `{}`}}}})
		acc2.IngestDelta(map[string]any{"tool_calls": []any{map[string]any{"index": float64(1), "id": "id_same", "function": map[string]any{"name": "f2", "arguments": `{}`}}}})
		if _, _, calls, _, err := acc2.Finalize(); err == nil || !strings.Contains(err.Error(), "INDEX_ID_CONFLICT") || len(calls) != 0 {
			t.Fatalf("expected INDEX_ID_CONFLICT for same ID across indices 0 and 1, got calls=%+v err=%v", calls, err)
		}
	})

	t.Run("DuplicateIDsFailClosed", func(t *testing.T) {
		// Unindexed duplicate IDs across consecutive chunks
		acc1 := NewStreamAccumulator("sess_7a", nil)
		acc1.requireNativeIdentity = true
		acc1.IngestDelta(map[string]any{"tool_calls": []any{map[string]any{"id": "dup_call", "type": "function", "function": map[string]any{"name": "f1", "arguments": `{"k":1}`}}}})
		acc1.IngestDelta(map[string]any{"tool_calls": []any{map[string]any{"id": "dup_call", "type": "function", "function": map[string]any{"name": "f1", "arguments": `{"k":2}`}}}})
		if _, _, calls, _, err := acc1.Finalize(); err == nil || !strings.Contains(err.Error(), "DUPLICATE_TOOL_CALL_ID") || len(calls) != 0 {
			t.Fatalf("expected DUPLICATE_TOOL_CALL_ID across chunks, got calls=%+v err=%v", calls, err)
		}

		// Duplicate IDs inside the same delta.tool_calls batch
		acc2 := NewStreamAccumulator("sess_7b", nil)
		acc2.requireNativeIdentity = true
		acc2.IngestDelta(map[string]any{"tool_calls": []any{
			map[string]any{"id": "dup_batch", "type": "function", "function": map[string]any{"name": "f1", "arguments": `{}`}},
			map[string]any{"id": "dup_batch", "type": "function", "function": map[string]any{"name": "f2", "arguments": `{}`}},
		}})
		if _, _, calls, _, err := acc2.Finalize(); err == nil || !strings.Contains(err.Error(), "DUPLICATE_TOOL_CALL_ID") || len(calls) != 0 {
			t.Fatalf("expected DUPLICATE_TOOL_CALL_ID within same batch, got calls=%+v err=%v", calls, err)
		}
	})

	t.Run("MalformedOrIncompleteJSONRejectsEntireBatch", func(t *testing.T) {
		acc := NewStreamAccumulator("sess_8", nil)
		acc.requireNativeIdentity = true
		// Call 1 is completely valid; Call 2 has truncated JSON -> ZERO calls may be returned!
		acc.IngestDelta(map[string]any{"tool_calls": []any{map[string]any{"id": "ok_1", "function": map[string]any{"name": "f_valid", "arguments": `{"ok":true}`}}}})
		acc.IngestDelta(map[string]any{"tool_calls": []any{map[string]any{"id": "bad_2", "function": map[string]any{"name": "f_broken", "arguments": `{"broken":`}}}})
		if _, _, calls, _, err := acc.Finalize(); err == nil || len(calls) != 0 {
			t.Fatalf("CRITICAL: malformed batch must return 0 calls, got calls=%+v err=%v", calls, err)
		}
	})
}

func TestPhase09BRecovery_RepairStreamRequestBudgetCompliance(t *testing.T) {
	t.Run("NoHardcoded4096BumpOnDirectHelper", func(t *testing.T) {
		orig := map[string]any{
			"model":      "gemini-3.5-flash-lite",
			"max_tokens": 1280,
			"messages":   []map[string]any{{"role": "user", "content": "Hello"}},
		}
		repaired := repairStreamRequest(orig, "stop", fmt.Errorf("invalid JSON"))
		var decoded map[string]any
		if err := json.Unmarshal(repaired, &decoded); err != nil {
			t.Fatal(err)
		}
		if got := int(decoded["max_tokens"].(float64)); got != 1280 {
			t.Fatalf("repairStreamRequest MUST preserve configured max_tokens=1280 (no 4096 bump), got %d", got)
		}
		if len(orig["messages"].([]map[string]any)) != 1 {
			t.Fatalf("repairStreamRequest mutated caller's original messages slice")
		}
	})

	t.Run("RespectsConfiguredOutputLimitAndPreservesAttemptAccounting", func(t *testing.T) {
		var reqNum atomic.Int32
		var observedMaxTokens []int
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			var body map[string]any
			_ = json.Unmarshal(raw, &body)
			observedMaxTokens = append(observedMaxTokens, int(body["max_tokens"].(float64)))
			w.Header().Set("Content-Type", "text/event-stream")
			if reqNum.Add(1) == 1 {
				// Attempt 1 emits malformed tool arguments -> triggers bounded repair
				_, _ = fmt.Fprintf(w, "data: {\"id\":\"r1\",\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"id\":\"c1\",\"type\":\"function\",\"function\":{\"name\":\"ping\",\"arguments\":\"{\\\"x\\\":\"}}]},\"finish_reason\":\"tool_calls\"}],\"usage\":{\"prompt_tokens\":120,\"completion_tokens\":25,\"total_tokens\":145}}\n\ndata: [DONE]\n\n")
				return
			}
			_, _ = fmt.Fprintf(w, "data: {\"id\":\"r2\",\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"id\":\"c2\",\"type\":\"function\",\"function\":{\"name\":\"ping\",\"arguments\":\"{\\\"x\\\":1}\"}}]},\"finish_reason\":\"tool_calls\"}],\"usage\":{\"prompt_tokens\":160,\"completion_tokens\":20,\"total_tokens\":180}}\n\ndata: [DONE]\n\n")
		}))
		defer srv.Close()

		acc := billing.NewUsageAccumulator(billing.DefaultCostTable())
		acc.SetTaskBudget("root_repair_ok", 2000)
		cfg := DefaultAgentRuntimeConfig()
		cfg.BaseURL = srv.URL
		cfg.Model = "gemini-3.5-flash-lite"
		cfg.APIKey = "test-key"
		cfg.LocalOnly = true
		cfg.ERTBCanaryEnabled = true
		cfg.ERTBToolTransport = "native"
		cfg.MaxOutputTokens = 640

		ctx := WithUsageAttribution(context.Background(), "root_repair_ok", "sess_r", "", "assistant")
		cb := modelCallbacks{
			ActiveSessionID: "sess_r",
			Logical:         newModelLogicalCallState(ctx, "sess_r", cfg, acc, nil),
		}
		out, err := callOpenAICompatible(ctx, "sess_r", cfg, []map[string]any{{"role": "user", "content": "Run ping"}}, []map[string]any{{
			"type":     "function",
			"function": map[string]any{"name": "ping", "parameters": map[string]any{"type": "object"}},
		}}, cb)
		if err != nil {
			t.Fatalf("expected bounded repair to succeed within budget, got: %v", err)
		}
		if len(observedMaxTokens) != 2 || observedMaxTokens[0] != 640 || observedMaxTokens[1] != 640 {
			t.Fatalf("expected both attempt 1 and repair attempt 2 to honor MaxOutputTokens=640, got %v", observedMaxTokens)
		}
		if len(out.ToolCalls) != 1 || out.ToolCalls[0].ID != "c2" {
			t.Fatalf("unexpected repaired tool calls: %+v", out.ToolCalls)
		}
		st := acc.TaskBudgetStatus("root_repair_ok")
		if st.Requests != 2 || st.ConfirmedTokens != 145+180 {
			t.Fatalf("expected cumulative accounting for BOTH attempts (2 reqs, 325 tokens, never reset), got %+v", st)
		}
	})

	t.Run("BlocksRepairWhenRemainingRequestBudgetExhausted", func(t *testing.T) {
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprintf(w, "data: {\"id\":\"r1\",\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"id\":\"c1\",\"type\":\"function\",\"function\":{\"name\":\"ping\",\"arguments\":\"{bad\"}}]},\"finish_reason\":\"tool_calls\"}],\"usage\":{\"prompt_tokens\":100,\"completion_tokens\":15,\"total_tokens\":115}}\n\ndata: [DONE]\n\n")
		}))
		defer srv.Close()

		callBudget := NewModelCallBudget(1, 5000) // Only 1 physical request permitted!
		ctx := WithModelCallBudget(context.Background(), callBudget)
		cfg := DefaultAgentRuntimeConfig()
		cfg.BaseURL = srv.URL
		cfg.Model = "gemini-3.5-flash-lite"
		cfg.APIKey = "test-key"
		cfg.LocalOnly = true
		cfg.ERTBCanaryEnabled = true
		cfg.ERTBToolTransport = "native"
		cfg.MaxOutputTokens = 512

		_, err := callOpenAICompatible(ctx, "sess_req_cap", cfg, []map[string]any{{"role": "user", "content": "test"}}, nil, modelCallbacks{ActiveSessionID: "sess_req_cap"})
		if err == nil || !strings.Contains(err.Error(), "REQUEST_BUDGET_EXCEEDED") {
			t.Fatalf("expected REQUEST_BUDGET_EXCEEDED on repair when maxRequests=1, got: %v", err)
		}
		if hits.Load() != 1 {
			t.Fatalf("expected exactly 1 HTTP call (repair blocked pre-dispatch), got %d", hits.Load())
		}
		usedReq, usedTok := callBudget.Snapshot()
		if usedReq != 1 || usedTok != 115 {
			t.Fatalf("expected Attempt 1 accounting preserved (1 req, 115 tokens), got req=%d tok=%d", usedReq, usedTok)
		}
	})

	t.Run("BlocksRepairWhenRemainingTokenBudgetInsufficientWithoutResetting", func(t *testing.T) {
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprintf(w, "data: {\"id\":\"r1\",\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"id\":\"c1\",\"type\":\"function\",\"function\":{\"name\":\"ping\",\"arguments\":\"{bad\"}}]},\"finish_reason\":\"tool_calls\"}],\"usage\":{\"prompt_tokens\":450,\"completion_tokens\":40,\"total_tokens\":490}}\n\ndata: [DONE]\n\n")
		}))
		defer srv.Close()

		acc := billing.NewUsageAccumulator(billing.DefaultCostTable())
		acc.SetTaskBudget("root_tok_cap", 520) // Attempt 1 uses 490 -> only 30 tokens left (< input+min_output)
		cfg := DefaultAgentRuntimeConfig()
		cfg.BaseURL = srv.URL
		cfg.Model = "gemini-3.5-flash-lite"
		cfg.APIKey = "test-key"
		cfg.LocalOnly = true
		cfg.ERTBCanaryEnabled = true
		cfg.ERTBToolTransport = "native"
		cfg.MaxOutputTokens = 256

		ctx := WithUsageAttribution(context.Background(), "root_tok_cap", "sess_tok_cap", "", "assistant")
		cb := modelCallbacks{
			ActiveSessionID: "sess_tok_cap",
			Logical:         newModelLogicalCallState(ctx, "sess_tok_cap", cfg, acc, nil),
		}
		_, err := callOpenAICompatible(ctx, "sess_tok_cap", cfg, []map[string]any{{"role": "user", "content": "test"}}, nil, cb)
		if err == nil || !strings.Contains(err.Error(), "GLOBAL_TOKEN_BUDGET_EXCEEDED") {
			t.Fatalf("expected GLOBAL_TOKEN_BUDGET_EXCEEDED on repair when token budget insufficient, got: %v", err)
		}
		if hits.Load() != 1 {
			t.Fatalf("expected repair blocked pre-dispatch (1 HTTP hit), got %d", hits.Load())
		}
		st := acc.TaskBudgetStatus("root_tok_cap")
		if st.ConfirmedTokens != 490 || st.Requests != 1 {
			t.Fatalf("expected Attempt 1 usage (490 tokens, 1 request) preserved without reset, got %+v", st)
		}
	})

	t.Run("HonorsCancellationBeforeRepairDispatch", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprintf(w, "data: {\"id\":\"r1\",\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"id\":\"c1\",\"type\":\"function\",\"function\":{\"name\":\"ping\",\"arguments\":\"{bad\"}}]},\"finish_reason\":\"tool_calls\"}],\"usage\":{\"prompt_tokens\":50,\"completion_tokens\":10,\"total_tokens\":60}}\n\ndata: [DONE]\n\n")
			cancel()
		}))
		defer srv.Close()

		cfg := DefaultAgentRuntimeConfig()
		cfg.BaseURL = srv.URL
		cfg.Model = "gemini-3.5-flash-lite"
		cfg.APIKey = "test-key"
		cfg.LocalOnly = true
		cfg.ERTBCanaryEnabled = true
		cfg.ERTBToolTransport = "native"
		cfg.MaxOutputTokens = 256

		_, err := callOpenAICompatible(ctx, "sess_cancel", cfg, []map[string]any{{"role": "user", "content": "test"}}, nil, modelCallbacks{ActiveSessionID: "sess_cancel"})
		if err == nil {
			t.Fatal("expected cancellation error")
		}
		if hits.Load() != 1 {
			t.Fatalf("expected canceled context to prevent repair HTTP dispatch, got %d hits", hits.Load())
		}
	})
}
