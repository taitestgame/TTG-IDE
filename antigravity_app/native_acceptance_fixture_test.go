package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
)

// Existing provider and MCP loopback fixtures shared by the native acceptance suites.
type nativeAcceptanceOrderRecord struct {
	Status  string `json:"status"`
	Ordered int    `json:"ordered"`
	Shipped int    `json:"shipped"`
}

func startNativeAcceptanceMCPCatalog(t *testing.T, orders map[string]nativeAcceptanceOrderRecord, rejected *sync.Map) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	queryName := "flaky_query"
	description := "Simulates a transient RPC error on first invocation and succeeds on retry"
	if orders != nil {
		queryName = "lookup_order"
		description = "Read a sales order by its key. Returns fulfillment status and ordered and shipped quantities."
	}
	var flakyCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		var req struct {
			JSONRPC string         `json:"jsonrpc"`
			ID      any            `json:"id"`
			Method  string         `json:"method"`
			Params  map[string]any `json:"params"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if req.Method == "notifications/initialized" || req.ID == nil {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		sendOK := func(result any) {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result":  result,
			})
		}
		sendErr := func(code int, msg string) {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"error":   map[string]any{"code": code, "message": msg},
			})
		}
		switch req.Method {
		case "initialize":
			sendOK(map[string]any{
				"protocolVersion": "2024-11-05",
				"capabilities": map[string]any{
					"tools":     map[string]any{"listChanged": false},
					"resources": map[string]any{"subscribe": false},
				},
				"serverInfo": map[string]any{"name": "ttg-phase12-test-mcp", "version": "1.0.0"},
			})
		case "tools/list":
			sendOK(map[string]any{
				"tools": []map[string]any{
					{
						"name":        "echo_metrics",
						"description": "Compute deterministic checksum and doubled metric value for an input item",
						"annotations": map[string]any{"readOnlyHint": true},
						"inputSchema": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"label": map[string]any{"type": "string"},
								"value": map[string]any{"type": "number"},
							},
							"required": []string{"label", "value"},
						},
					},
					{
						"name":        queryName,
						"description": description,
						"annotations": map[string]any{"readOnlyHint": true},
						"inputSchema": map[string]any{
							"type":       "object",
							"properties": map[string]any{"key": map[string]any{"type": "string"}},
							"required":   []string{"key"},
						},
					},
					{
						"name":        "get_exchange_rate",
						"description": "Return the verified corporate treasury USD to VND rate for executive briefs",
						"annotations": map[string]any{"readOnlyHint": true},
						"inputSchema": map[string]any{
							"type":       "object",
							"properties": map[string]any{"pair": map[string]any{"type": "string"}},
							"required":   []string{"pair"},
						},
					},
				},
			})
		case "tools/call":
			name, _ := req.Params["name"].(string)
			args, _ := req.Params["arguments"].(map[string]any)
			switch name {
			case "echo_metrics":
				label, _ := args["label"].(string)
				val, _ := args["value"].(float64)
				payload, _ := json.Marshal(map[string]any{
					"label":   label,
					"doubled": val * 2,
					"source":  "ttg-phase12-test-mcp",
				})
				sendOK(map[string]any{
					"content": []map[string]any{{"type": "text", "text": string(payload)}},
				})
			case queryName:
				n := flakyCalls.Add(1)
				if n == 1 {
					// Independent server-side journal written before order access.
					if meta, ok := req.Params["_meta"].(map[string]any); ok && rejected != nil {
						if id, ok := meta["ttgide/operationId"].(string); ok && id != "" {
							rejected.Store(id, name)
						}
					}
					sendErr(-32000, "TRANSIENT_BACKEND_TIMEOUT: please retry")
					return
				}
				key, _ := args["key"].(string)
				value := fmt.Sprintf("RECOVERED_VALUE_FOR_%s_ATTEMPT_%d", key, n)
				if orders != nil {
					record, exists := orders[key]
					if !exists {
						sendErr(-32602, "order not found")
						return
					}
					raw, _ := json.Marshal(record)
					value = string(raw)
				}
				sendOK(map[string]any{
					"content": []map[string]any{{"type": "text", "text": value}},
				})
			case "get_exchange_rate":
				pair, _ := args["pair"].(string)
				sendOK(map[string]any{
					"content": []map[string]any{{"type": "text", "text": fmt.Sprintf(`{"pair":%q,"rate":25400,"source":"Treasury-MCP-Live-Feed-2026"}`, pair)}},
				})
			default:
				sendErr(-32601, "unknown tool: "+name)
			}
		case "resources/list":
			sendOK(map[string]any{
				"resources": []map[string]any{
					{
						"uri":         "mcp://audit/policy.txt",
						"name":        "Audit Policy",
						"description": "Phase 12 MCP resource verification fixture",
						"mimeType":    "text/plain",
					},
				},
			})
		case "resources/read":
			uri, _ := req.Params["uri"].(string)
			if uri != "mcp://audit/policy.txt" {
				sendErr(-32002, "resource not found: "+uri)
				return
			}
			sendOK(map[string]any{
				"contents": []map[string]any{
					{"uri": uri, "mimeType": "text/plain", "text": "MCP_POLICY_VERIFIED: zero_untrusted_exec=true"},
				},
			})
		default:
			sendErr(-32601, "unsupported method: "+req.Method)
		}
	}))
	return srv, &flakyCalls
}

func writeAcceptanceSSEWithUsage(w http.ResponseWriter, chunkID, reqHdrID, content string, pt, ct int, includeUsage bool, calls ...map[string]any) {
	reason := "stop"
	delta := map[string]any{}
	if len(calls) > 0 {
		delta["tool_calls"] = calls
		reason = "tool_calls"
	}
	if content != "" {
		delta["content"] = content
	}

	if reqHdrID != "" {
		w.Header().Set("x-request-id", reqHdrID)
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	flusher, _ := w.(http.Flusher)
	if len(delta) != 0 {
		p := map[string]any{
			"id":      chunkID,
			"choices": []map[string]any{{"index": 0, "delta": delta}},
		}
		b, _ := json.Marshal(p)
		fmt.Fprintf(w, "data: %s\n\n", b)
	}
	fin := map[string]any{
		"id":      chunkID,
		"choices": []map[string]any{{"index": 0, "delta": map[string]any{}, "finish_reason": reason}},
	}
	if includeUsage {
		fin["usage"] = map[string]any{
			"prompt_tokens":     pt,
			"completion_tokens": ct,
			"total_tokens":      pt + ct,
			"prompt_tokens_details": map[string]any{
				"cached_tokens": pt / 4,
			},
		}
	}
	b, _ := json.Marshal(fin)
	fmt.Fprintf(w, "data: %s\n\n", b)
	fmt.Fprint(w, "data: [DONE]\n\n")
	if flusher != nil {
		flusher.Flush()
	}
}
