package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"ttgide/internal/capabilities"
	projectcontext "ttgide/internal/context"
	"ttgide/internal/storage/sqlite"
)

func TestNativeProviderTimeoutRecoversAfterCommittedToolResult(t *testing.T) {
	var attempts, reads, retractions atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Model    string           `json:"model"`
			Messages []map[string]any `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Model != "fixture-model" {
			t.Errorf("unexpected model request: %v, model=%q", err, req.Model)
		}
		attempt := attempts.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		writeChunk := func(delta any, finish any) {
			p, _ := json.Marshal(map[string]any{"id": fmt.Sprintf("reply-%d", attempt), "object": "chat.completion.chunk", "choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finish}}})
			fmt.Fprintf(w, "data: %s\n\n", p)
		}
		toolCall := func(id string) map[string]any {
			return map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"index": 0, "id": id, "type": "function", "function": map[string]any{"name": "list_dir", "arguments": `{"path":"."}`}}}}
		}
		switch attempt {
		case 1:
			writeChunk(toolCall("list-first"), nil)
			writeChunk(map[string]any{}, "tool_calls")
		case 2:
			writeChunk(map[string]any{"role": "assistant", "content": "uncommitted attempt"}, nil)
			writeChunk(toolCall("never-dispatch"), nil)
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			return
		case 3:
			count := 0
			for _, msg := range req.Messages {
				if msg["role"] == "tool" && msg["tool_call_id"] == "list-first" && strings.Contains(fmt.Sprint(msg["content"]), "inventory-marker") {
					count++
				}
				if strings.Contains(fmt.Sprint(msg), "uncommitted attempt") || strings.Contains(fmt.Sprint(msg), "never-dispatch") {
					t.Error("failed response was included in replay history")
				}
			}
			if count != 1 {
				t.Errorf("verified tool result replayed %d times", count)
			}
			writeChunk(map[string]any{"role": "assistant", "content": "Found inventory-marker."}, nil)
			writeChunk(map[string]any{}, "stop")
		default:
			t.Errorf("unexpected attempt %d", attempt)
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer server.Close()
	root := t.TempDir()
	db, err := sqlite.Open(filepath.Join(root, "ttgide.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	manager := capabilities.NewManager()
	manager.Register(capabilities.Tool{Definition: capabilities.ToolDefinition{
		Name: "list_dir", Category: "file", Description: "List directory contents", Effects: []capabilities.EffectKind{capabilities.EffectRead},
		Parameters: map[string]any{"type": "object", "properties": map[string]any{"path": map[string]any{"type": "string"}}},
	}, Handler: func(context.Context, map[string]any) (string, error) {
		reads.Add(1)
		return "inventory-marker", nil
	}})
	rt := NewAgentRuntime(projectcontext.NewEngine(root, nil), manager, nil, func(event AgentEvent) {
		if event.Type == "response_retracted" {
			retractions.Add(1)
		}
	})
	cfg := DefaultAgentRuntimeConfig()
	cfg.WorkspaceRoot, cfg.BaseURL, cfg.Model, cfg.APIKey = root, server.URL, "fixture-model", "fixture-key"
	cfg.Timeouts = RuntimeTimeoutPolicy{RequestSeconds: 1, TaskSeconds: 60}
	cfg.MaxTurns = 5
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	plan, err := RunNativeSession(WithNativeCodingEntry(ctx), db.Conn(), rt, "recovery-test", "", "List the workspace.", "", nil, cfg)
	if err != nil || plan == nil || plan.ProviderFailure != nil || plan.UnknownOutcome || !strings.Contains(plan.Answer, "inventory-marker") {
		t.Fatalf("recovery failed: %#v, err=%v", plan, err)
	}
	if attempts.Load() != 3 || reads.Load() != 1 || retractions.Load() != 1 {
		t.Fatalf("attempts=%d, reads=%d, retractions=%d", attempts.Load(), reads.Load(), retractions.Load())
	}
}
