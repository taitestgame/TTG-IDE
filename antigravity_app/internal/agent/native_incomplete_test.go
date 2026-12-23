package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"ttgide/internal/capabilities"
	projectcontext "ttgide/internal/context"
	nh "ttgide/internal/nextharness"
	"ttgide/internal/storage/sqlite"
)

func TestIncompleteNativeReplyRecovery(t *testing.T) {
	for _, tc := range []struct {
		name, reason       string
		persist, committed bool
	}{
		{"text_directive", "stop", false, false}, {"bad_batch", "tool_calls", false, false}, {"bad_after_commit", "tool_calls", false, true}, {"bad_twice", "tool_calls", true, false},
		{"ignored_tool_ban", "tool_calls", false, true}, {"missing_finish", "", false, false}, {"missing_batch", "tool_calls", false, false}, {"after_commit", "tool_calls", false, true}, {"persistent", "", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := requests.Add(1)
				var req struct {
					Stream        bool
					StreamOptions any
					Tools         []any
					Messages      []map[string]any
				}
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Error(err)
				}
				if req.Stream != (n == 1) || n > 1 && req.StreamOptions != nil {
					t.Error("expected one streaming attempt then one whole reply")
				}
				if n == 2 && tc.name == "missing_finish" {
					w.Header().Set("Content-Type", "application/json")
					fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"Recovered"},"finish_reason":"stop"}]}`)
					return
				}
				if n > 1 && tc.committed && len(req.Tools) != 0 {
					t.Error("recovery may repeat mutation")
				}
				w.Header().Set("Content-Type", "text/event-stream")
				if n == 1 && tc.name == "text_directive" {
					fmt.Fprint(w, `data: {"choices":[{"index":0,"delta":{"role":"assistant","content":"<｜DSML｜ calls>\n<｜DSML｜ invoke name=\"read_file\">"},"finish_reason":"stop"}]}

data: [DONE]

`)
					return
				}
				if strings.HasPrefix(tc.name, "bad_") && (n == 1 || tc.persist) {
					fmt.Fprint(w, `data: {"choices":[{"index":0,"delta":{"role":"assistant","content":"Starting","tool_calls":[{"index":0,"id":"a","type":"function","function":{"name":"read_file","arguments":"{}"}},{"index":1,"id":"b","type":"function","function":{"name":"read_file","arguments":"{"}}]},"finish_reason":"tool_calls"}]}

data: [DONE]

`)
					return
				}
				if n == 2 && tc.name == "ignored_tool_ban" {
					fmt.Fprint(w, `data: {"choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"repeat","type":"function","function":{"name":"read_file","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}

data: [DONE]

`)
					return
				}
				if n == 1 || tc.persist {
					fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\"},\"finish_reason\":%q}]}\n\ndata: [DONE]\n\n", tc.reason)
				} else {
					fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"Recovered\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
				}
			}))
			defer server.Close()
			root := t.TempDir()
			rt := NewAgentRuntime(projectcontext.NewEngine(root, nil), capabilities.NewManager(), nil, nil)
			cfg := DefaultAgentRuntimeConfig()
			cfg.WorkspaceRoot, cfg.BaseURL, cfg.Model, cfg.APIKey = root, server.URL, "fixture-model", "fixture-key"
			cfg.MaxTurns = 4
			model := &nativeSessionModel{host: rt, cfg: cfg, session: "fixture"}
			if tc.committed {
				calls := []ToolCall{{Receipt: &ExecutionReceipt{Outcome: capabilities.OutcomeCommitted}}}
				model.repoCalls = &calls
			}
			tools := []nh.Message{nh.Message(`{"type":"function","function":{"name":"read_file","parameters":{"type":"object"}}}`)}
			p, reason, err := model.Complete(t.Context(), []nh.Message{nh.Message(`{"role":"user","content":"Check results"}`)}, tools)
			if requests.Load() != 2 {
				t.Fatalf("requests=%d err=%v", requests.Load(), err)
			}
			if tc.name == "ignored_tool_ban" {
				if err == nil || len(p) > 0 {
					t.Fatalf("unexpected replay %s %v", p, err)
				}
				return
			}
			if tc.name == "bad_twice" {
				if !errors.Is(err, errNativeInvalidBatch) || len(p) > 0 {
					t.Fatalf("invalid batch leaked: %s %v", p, err)
				}
				return
			}
			if tc.persist {
				if !errors.Is(err, errNativeMissingFinish) {
					t.Fatal(err)
				}
				return
			}
			if err != nil || reason != "stop" || !strings.Contains(string(p), "Recovered") {
				t.Fatalf("%s %s %v", p, reason, err)
			}
		})
	}
}

func TestBrowserTabReceiptRequiresHostReadback(t *testing.T) {
	manager := capabilities.NewManager()
	manager.Register(capabilities.Tool{Definition: capabilities.ToolDefinition{Name: "browser_control"}})
	for _, action := range []string{"new_tab", "close_tab"} {
		call := ToolCall{ID: "tab-op", Name: "browser_control", Arguments: map[string]any{"action": action, "url": "https://example.test"}, Result: "Opened a new Chrome tab: target", hostExecution: &capabilities.OperationExecutionMeta{TaskID: "s", RequestID: "req", OperationID: "op", AttemptID: "att"}, hostHandlerSuccess: true, hostOutcome: capabilities.OutcomeCommitted}
		if rec := BuildExecutionReceipt(call, manager); rec.Outcome != capabilities.OutcomeUnknown {
			t.Fatalf("unverified %s: %v", action, rec.Outcome)
		}
		call.hostEvidence = &capabilities.ToolEvidence{StateReadbackSHA256: strings.Repeat("1", 64)}
		if rec := BuildExecutionReceipt(call, manager); rec.Outcome != capabilities.OutcomeCommitted || !rec.Verified {
			t.Fatalf("verified %s: %+v", action, rec)
		}
	}
}

func TestIncompleteReplyKeepsSearch(t *testing.T) {
	root := t.TempDir()
	var requests, runs atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		if requests.Add(1) == 1 {
			fmt.Fprint(w, `data: {"choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"abc","type":"function","function":{"name":"search_web","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}

data: [DONE]

`)
		} else {
			fmt.Fprint(w, `data: {"choices":[{"index":0,"delta":{"role":"assistant"},"finish_reason":"tool_calls"}]}

data: [DONE]

`)
		}
	}))
	defer s.Close()
	db, err := sqlite.Open(filepath.Join(root, "ttgide.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	m := capabilities.NewManager()
	m.Register(capabilities.Tool{Definition: capabilities.ToolDefinition{Name: "search_web", Effects: []capabilities.EffectKind{capabilities.EffectRead}}, Handler: func(context.Context, map[string]any) (string, error) {
		runs.Add(1)
		return `### Search Results for: sample

1. [Example](https://example.test/one)
<search_web_metadata_json>
{"time_range":"any","retrieved_count":2,"requested_count":2,"results":[{"title":"Example","url":"https://example.test/one"},{"title":"bad","url":"javascript:alert(1)"}]}
</search_web_metadata_json>`, nil
	}})
	rt := NewAgentRuntime(projectcontext.NewEngine(root, nil), m, nil, nil)
	cfg := DefaultAgentRuntimeConfig()
	cfg.WorkspaceRoot, cfg.BaseURL, cfg.Model, cfg.APIKey = root, s.URL, "fixture-model", "fixture-key"
	cfg.MaxTurns = 5
	plan, err := RunNativeSession(t.Context(), db.Conn(), rt, "asst_partial_links", "", "Tìm thông tin giúp tôi", "", nil, cfg)
	if err != nil || plan == nil {
		t.Fatal(err)
	}
	if requests.Load() != 3 || runs.Load() != 1 || plan.TaskCompleted || plan.TaskStatus != TaskStatePartial || !strings.Contains(plan.Answer, "https://example.test/one") || strings.Contains(plan.Answer, "javascript:") {
		t.Fatalf("requests=%d runs=%d status=%v answer=%s", requests.Load(), runs.Load(), plan.TaskStatus, plan.Answer)
	}
}
