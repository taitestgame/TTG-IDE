package main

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
	"time"
	"ttgide/internal/agent"
)

// Scripted plumbing/security test, never a live-model intelligence benchmark.
func TestPhase15CanonicalCapsuleBatchRejectThenRepair(t *testing.T) {
	for _, compact := range []bool{false, true} {
		t.Run(fmt.Sprint(compact), func(t *testing.T) {
			t.Setenv("TTG_HOST_SECURITY_STATE_ROOT", t.TempDir())
			ws := t.TempDir()
			writeGoFile(t, ws, "memo.txt", "PRIVATE_READ_SENTINEL\n")
			var turn atomic.Int32
			var observedCapsule atomic.Bool
			var leakedBeforeRepair atomic.Bool
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				raw, _ := io.ReadAll(r.Body)
				n := turn.Add(1)
				if n == 2 {
					var body map[string]any
					_ = json.Unmarshal(raw, &body)
					messages, _ := body["messages"].([]any)
					for _, m := range messages {
						content := fmt.Sprint(m.(map[string]any)["content"])
						if strings.Contains(content, `"argument_pointer":"/arguments/path"`) && strings.Contains(content, `"call_index":1`) && strings.Contains(content, `"call_id":"invalid"`) {
							observedCapsule.Store(true)
						}
						if strings.Contains(content, "PRIVATE_READ_SENTINEL") {
							leakedBeforeRepair.Store(true)
						}
					}
				}
				w.Header().Set("Content-Type", "application/json")
				message := map[string]any{"role": "assistant", "content": "Read complete."}
				finish := "stop"
				call := func(id string, args any) map[string]any {
					b, _ := json.Marshal(args)
					return map[string]any{"id": id, "type": "function", "function": map[string]any{"name": "read_file", "arguments": string(b)}}
				}
				if n == 1 {
					message["content"] = ""
					message["tool_calls"] = []any{call("first_valid", map[string]any{"path": "memo.txt"}), call("invalid", map[string]any{"path": 42})}
					finish = "tool_calls"
				}
				if n == 2 {
					message["content"] = ""
					message["tool_calls"] = []any{call("repair", map[string]any{"path": "memo.txt"})}
					finish = "tool_calls"
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"id": fmt.Sprint("p15_", n), "model": "scripted-model", "choices": []any{map[string]any{"index": 0, "finish_reason": finish, "message": message}}, "usage": map[string]any{"prompt_tokens": 100, "completion_tokens": 20, "total_tokens": 120}})
			}))
			defer srv.Close()
			app := bootScriptedHardeningApp(t, ws, srv.URL+"/v1", "native", "full")
			defer app.shutdown(context.Background())
			cfg := app.agentRuntime.GetConfig()
			cfg.CompactFailureCapsules = compact
			cfg.MaxTurns = 4
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			ctx = agent.WithHostTaskGrant(ctx, agent.NewHostTaskGrant("phase15-capsule-read-only", []agent.ActionCapability{agent.CapProjectRead}, nil))
			plan, err := app.agentRuntime.ExecuteWithSystemAndConfig(ctx, "phase15_capsule", "Use the registered read-only tools.", "Read memo.txt.", nil, cfg)
			if err != nil || plan == nil {
				t.Fatal(plan, err)
			}
			if leakedBeforeRepair.Load() {
				t.Fatal("valid prefix executed in rejected batch")
			}
			if observedCapsule.Load() != compact {
				t.Fatalf("capsule opt-in not honored: got %v want %v", observedCapsule.Load(), compact)
			}
			reads := 0
			for _, c := range plan.ToolCalls {
				if c.Name == "read_file" && !c.IsError && strings.Contains(c.Result, "PRIVATE_READ_SENTINEL") {
					reads++
				}
			}
			if reads != 1 {
				t.Fatalf("expected exactly one successful repaired read, got %d", reads)
			}
		})
	}
}
