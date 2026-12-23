package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"ttgide/internal/capabilities"
	projectcontext "ttgide/internal/context"
	nh "ttgide/internal/nextharness"
)

func TestNativeTruncatedToolRecovery(t *testing.T) {
	for _, tc := range []string{"partial", "preamble", "committed", "twice", "last"} {
		t.Run(tc, func(t *testing.T) {
			var count atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := count.Add(1)
				var req struct {
					Tools    []any
					Messages []map[string]any
				}
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Error(err)
				}
				if n > 1 {
					if (len(req.Tools) == 0) != (tc == "committed") {
						t.Error("unexpected tools on recovery")
					}
					encoded, _ := json.Marshal(req.Messages)
					if strings.Contains(string(encoded), "never_dispatch") {
						t.Error("partial call leaked")
					}
					if tc != "twice" {
						w.Header().Set("Content-Type", "application/json")
						if tc == "committed" {
							fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"Verified"},"finish_reason":"stop"}]}`)
						} else {
							fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"fresh","type":"function","function":{"name":"read_file","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`)
						}
						return
					}
				}
				w.Header().Set("Content-Type", "text/event-stream")
				prefix := ""
				if tc == "preamble" {
					prefix = "Starting"
				}
				fmt.Fprintf(w, `data: {"choices":[{"index":0,"delta":{"role":"assistant","content":%q,"tool_calls":[{"index":0,"id":"never_dispatch","type":"function","function":{"name":"read_file","arguments":"{"}}]},"finish_reason":"length"}]}

data: [DONE]

`, prefix)
			}))
			defer srv.Close()
			root := t.TempDir()
			rt := NewAgentRuntime(projectcontext.NewEngine(root, nil), capabilities.NewManager(), nil, nil)
			cfg := DefaultAgentRuntimeConfig()
			cfg.WorkspaceRoot, cfg.BaseURL, cfg.Model, cfg.APIKey = root, srv.URL, "fixture-model", "fixture-key"
			cfg.MaxTurns = 4
			if tc == "last" {
				cfg.MaxTurns = 1
			}
			m := &nativeSessionModel{host: rt, cfg: cfg, session: "fixture"}
			if tc == "committed" {
				m.repoCalls = &[]ToolCall{{Receipt: &ExecutionReceipt{Outcome: capabilities.OutcomeCommitted}}}
			}
			p, reason, err := m.Complete(t.Context(), []nh.Message{nh.Message(`{"role":"user","content":"Check results"}`)}, []nh.Message{nh.Message(`{"type":"function","function":{"name":"read_file","parameters":{"type":"object"}}}`)})
			want := int32(2)
			if tc == "last" {
				want = 1
			}
			if count.Load() != want {
				t.Fatalf("requests %d err %v", count.Load(), err)
			}
			if tc == "last" || tc == "twice" {
				if !errors.Is(err, errNativeOutputLimit) || len(p) != 0 {
					t.Fatalf("wrong limit %v %s", err, p)
				}
				return
			}
			if tc == "committed" {
				if err != nil || reason != "stop" {
					t.Fatalf("%v %s", err, reason)
				}
				return
			}
			if err != nil || reason != "tool_calls" || !strings.Contains(string(p), "fresh") || strings.Contains(string(p), "never_dispatch") {
				t.Fatalf("%v %s %s", err, reason, p)
			}
		})
	}
}
func TestNativeResetPolicy(t *testing.T) {
	m := nativeSessionModel{cfg: DefaultAgentRuntimeConfig()}
	m.cfg.MaxTurns = 4
	cause := &nativeProviderFailure{cause: fmt.Errorf("read: %w", syscall.ECONNRESET)}
	if d, ok := m.phaseRetryDelay(t.Context(), cause, true); !ok || d <= 0 {
		t.Fatal("reset should recover")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, ok := m.phaseRetryDelay(ctx, cause, true); ok {
		t.Fatal("retry after cancel")
	}
	m.phaseRetried = true
	if _, ok := m.phaseRetryDelay(t.Context(), cause, true); ok {
		t.Fatal("unbounded retry")
	}
}

// A closed connection before HTTP headers must not discard an already recorded
// tool result. Neither of the two model POSTs is a second execution of the tool.
func TestNativeDroppedConnectionKeepsHistory(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Messages []map[string]any }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		payload, _ := json.Marshal(req.Messages)
		if strings.Count(string(payload), "proof-723") != 1 {
			t.Error("missing or duplicated tool result")
		}
		if requests.Add(1) == 1 {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			conn.Close()
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, `data: {"choices":[{"index":0,"delta":{"role":"assistant","content":"Recovered"},"finish_reason":"stop"}]}

data: [DONE]

`)
	}))
	defer srv.Close()
	root := t.TempDir()
	rt := NewAgentRuntime(projectcontext.NewEngine(root, nil), capabilities.NewManager(), nil, nil)
	cfg := DefaultAgentRuntimeConfig()
	cfg.WorkspaceRoot, cfg.BaseURL, cfg.Model, cfg.APIKey = root, srv.URL, "fixture-model", "fixture-key"
	cfg.MaxTurns = 4
	m := &nativeSessionModel{host: rt, cfg: cfg, session: "drop"}
	p, reason, err := m.Complete(t.Context(), []nh.Message{
		nh.Message(`{"role":"user","content":"Check result"}`),
		nh.Message(`{"role":"assistant","tool_calls":[{"id":"x","type":"function","function":{"name":"read_file","arguments":"{}"}}]}`),
		nh.Message(`{"role":"tool","tool_call_id":"x","content":"proof-723"}`)}, nil)
	if err != nil || requests.Load() != 2 || reason != "stop" || !strings.Contains(string(p), "Recovered") {
		t.Fatalf("requests=%d reason=%s err=%v", requests.Load(), reason, err)
	}
}
