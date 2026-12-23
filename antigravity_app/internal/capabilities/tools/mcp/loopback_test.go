package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestConcurrentLocalMCPCatalog(t *testing.T) {
	var starts, calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" {
			w.WriteHeader(405)
			return
		}
		var req struct {
			ID     any
			Method string
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid fixture", 400)
			return
		}
		if req.ID == nil {
			w.WriteHeader(202)
			return
		}
		var data string
		switch req.Method {
		case "initialize":
			starts.Add(1)
			data = `{"protocolVersion":"2024-11-05","capabilities":{"tools":{"listChanged":false}},"serverInfo":{"name":"fixture","version":"1"}}`
		case "tools/list":
			data = `{"tools":[{"name":"inspect","description":"read","inputSchema":{"type":"object"},"annotations":{"readOnlyHint":true}}]}`
		case "tools/call":
			calls.Add(1)
			data = `{"content":[{"type":"text","text":"host-confirmed"}]}`
		default:
			data = "{}"
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": json.RawMessage(data)})
	}))
	defer srv.Close()
	m := &Manager{workspaceRoot: t.TempDir(), servers: map[string]MCPServerConfig{"fixture": {Name: "fixture", Transport: "streamable-http", URL: srv.URL}}, clients: map[string]*Client{}, connecting: map[string]*mcpConnectCall{}, connectErrors: map[string]mcpConnectFailure{}}
	defer m.CloseAll()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	results := make(chan error, 8)
	for i := 0; i < cap(results); i++ {
		go func() {
			client, e := m.GetClient(ctx, "Fixture")
			if e != nil {
				results <- e
				return
			}
			tools, e := client.ListTools(ctx)
			if e != nil || len(tools) != 1 || tools[0].Name != "inspect" {
				results <- fmt.Errorf("tools %v %v", tools, e)
				return
			}
			out, e := client.CallTool(ctx, "inspect", map[string]any{})
			if e == nil && !strings.Contains(out, "host-confirmed") {
				e = fmt.Errorf("missing result %s", out)
			}
			results <- e
		}()
	}
	for i := 0; i < cap(results); i++ {
		if e := <-results; e != nil {
			t.Error(e)
		}
	}
	if starts.Load() != 1 || int(calls.Load()) != cap(results) {
		t.Fatalf("starts=%d calls=%d", starts.Load(), calls.Load())
	}
}
