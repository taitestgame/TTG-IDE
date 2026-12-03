package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"ttgide/internal/agent"
	"ttgide/internal/capabilities"
	desktopTool "ttgide/internal/capabilities/tools/desktop"
	"ttgide/internal/capabilities/tools/mcp"
	termTool "ttgide/internal/capabilities/tools/terminal"
	webTool "ttgide/internal/capabilities/tools/web"
	"ttgide/internal/storage/sqlite"
)

func phase12ExportDir() string {
	return strings.TrimSpace(os.Getenv("PHASE12_EXPORT_DIR"))
}

func phase12WriteJSON(t *testing.T, relPath string, v any) {
	t.Helper()
	dir := phase12ExportDir()
	if dir == "" {
		return
	}
	full := filepath.Join(dir, relPath)
	if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
		t.Fatalf("mkdir %s: %v", full, err)
	}
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatalf("marshal %s: %v", relPath, err)
	}
	if err := os.WriteFile(full, raw, 0644); err != nil {
		t.Fatalf("write %s: %v", full, err)
	}
}

// helperMakeTestPNG creates a genuine valid 128x128 PNG image (top half bright RED, bottom half bright BLUE).
func helperMakeTestPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 128, 128))
	red := color.RGBA{R: 235, G: 25, B: 25, A: 255}
	blue := color.RGBA{R: 25, G: 65, B: 235, A: 255}
	for y := 0; y < 128; y++ {
		c := red
		if y >= 64 {
			c = blue
		}
		for x := 0; x < 128; x++ {
			img.Set(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	return buf.Bytes()
}

// helperStartRealLocalMCPServer starts a real JSON-RPC 2.0 Streamable-HTTP MCP server supporting
// initialize, notifications/initialized, tools/list, tools/call (echo_metrics, flaky_query, get_exchange_rate),
// resources/list, and resources/read.
func helperStartRealLocalMCPServer(t *testing.T) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	return startLocalMCPCatalog(t, nil, nil)
}

type orderRecord struct {
	Status  string `json:"status"`
	Ordered int    `json:"ordered"`
	Shipped int    `json:"shipped"`
}

func startLocalMCPCatalog(t *testing.T, orders map[string]orderRecord, rejected *sync.Map) (*httptest.Server, *atomic.Int32) {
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

// =============================================================================
// I1 (REAL PUBLIC WEB SOURCES) — FETCH & CROSS-CHECK REAL LIVE PUBLIC URLS
//
//	VIA CANONICAL webTool (fetch_web_request) WITHOUT FAKE FIXTURES
//
// =============================================================================
func TestPhase12_I1_RealWebFetchCrossCheck(t *testing.T) {
	ws := t.TempDir()
	cm := capabilities.NewManager()
	webTool.RegisterWebTools(cm, ws, nil)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	out1, err1 := cm.Execute(ctx, "fetch_web_request", map[string]any{"url": "https://example.com"})
	if err1 != nil {
		t.Fatalf("fetch_web_request(https://example.com) failed: %v", err1)
	}
	out2, err2 := cm.Execute(ctx, "fetch_web_request", map[string]any{"url": "https://www.iana.org/domains/reserved"})
	if err2 != nil {
		t.Fatalf("fetch_web_request(https://www.iana.org/domains/reserved) failed: %v", err2)
	}
	low1 := strings.ToLower(out1)
	low2 := strings.ToLower(out2)
	if !strings.Contains(low1, "example domain") {
		t.Fatalf("example.com live fetch missing expected content: %s", out1[:min(300, len(out1))])
	}
	if !strings.Contains(low2, "rfc") && !strings.Contains(low2, "example") {
		t.Fatalf("iana.org reserved domains live fetch missing expected RFC/example content: %s", out2[:min(300, len(out2))])
	}

	phase12WriteJSON(t, "I1_real_web_fetch_crosscheck.json", map[string]any{
		"status":                    "VERIFIED_REAL_WEB_SOURCES",
		"liveLLMSynthesisStatus":    "BLOCKED_UPSTREAM_429_RPD_500",
		"sourcesFetched":            []string{"https://example.com", "https://www.iana.org/domains/reserved"},
		"exampleBytes":              len(out1),
		"ianaBytes":                 len(out2),
		"crossCheckedDocumentation": strings.Contains(low1, "example domain") && strings.Contains(low2, "example"),
	})
}

// =============================================================================
// I8 (REAL assistantService WIRING + PROVIDER 429 FALLBACK & ACCOUNTING)
//
//	(HONESTLY LABELED DETERMINISTIC PROVIDER; LIVE RUN SEPARATELY RECORDED)
//
// =============================================================================
func TestPhase12_I8_FullAssistantWiringAndProviderFallback(t *testing.T) {
	t.Setenv("TTG_HOST_SECURITY_STATE_ROOT", t.TempDir())
	ws := t.TempDir()
	mcpSrv, _ := helperStartRealLocalMCPServer(t)
	defer mcpSrv.Close()

	// Primary model endpoint returns HTTP 429 RESOURCE_EXHAUSTED on first call -> verifies real fallback routing!
	var primary429Hits atomic.Int32
	primarySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		primary429Hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"code":429,"message":"quota exceeded","status":"RESOURCE_EXHAUSTED"}}`))
	}))
	defer primarySrv.Close()

	// Fallback deterministic OpenAI server drives real assistantService across:
	// Memory rule + real MCP server (treasury_mcp) + File write (brief.md) + Durable SQLite Scheduler (schedule)!
	var fbStep atomic.Int32
	fallbackSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []map[string]any `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		allText := ""
		for _, m := range body.Messages {
			if c, ok := m["content"].(string); ok {
				allText += "\n" + c
			}
		}
		n := fbStep.Add(1)
		w.Header().Set("Content-Type", "application/json")

		// Turn 1: Describe deferred MCP & schedule tools
		if n == 1 {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "fb_1", "object": "chat.completion", "model": "mock-fallback-assistant",
				"choices": []map[string]any{{
					"index": 0, "finish_reason": "tool_calls",
					"message": map[string]any{
						"role":    "assistant",
						"content": `<turn_contract>{"expectation":"state_change","capabilities":["project_read","scratch_write","schedule_write","external_mutation"],"target_files":[],"expected_deliverables":[]}</turn_contract>`,
						"tool_calls": []map[string]any{
							{"id": "c_desc", "type": "function", "function": map[string]any{"name": "tool_describe", "arguments": `{"names":["call_mcp_tool","write_file","schedule"]}`}},
						},
					},
				}},
				"usage": map[string]any{"prompt_tokens": 110, "completion_tokens": 30, "total_tokens": 140},
			})
			return
		}
		// Turn 2: Call real local MCP server treasury_mcp -> get_exchange_rate
		if !strings.Contains(allText, "Treasury-MCP-Live-Feed-2026") {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "fb_2", "object": "chat.completion", "model": "mock-fallback-assistant",
				"choices": []map[string]any{{
					"index": 0, "finish_reason": "tool_calls",
					"message": map[string]any{
						"role": "assistant", "content": "",
						"tool_calls": []map[string]any{
							{"id": "c_mcp", "type": "function", "function": map[string]any{"name": "call_mcp_tool", "arguments": `{"server_name":"treasury_mcp","tool_name":"get_exchange_rate","arguments":{"pair":"USD/VND"}}`}},
						},
					},
				}},
				"usage": map[string]any{"prompt_tokens": 180, "completion_tokens": 35, "total_tokens": 215},
			})
			return
		}
		// Turn 3: Write brief.md (following memory rule 'Verified Sources') + create durable cron schedule!
		if !strings.Contains(allText, "Treasury Rate Check") || !strings.Contains(allText, "brief.md") || n == 3 {
			briefArgs, _ := json.Marshal(map[string]any{
				"path":    "brief.md",
				"content": "# Executive FX Brief\n\n- Pair: USD/VND\n- Rate: 25,400 VND/USD\n- 100 USD Equivalent: 2,540,000 VND\n\n## Verified Sources\n- Treasury-MCP-Live-Feed-2026 (via `treasury_mcp.get_exchange_rate`)\n",
			})
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "fb_3", "object": "chat.completion", "model": "mock-fallback-assistant",
				"choices": []map[string]any{{
					"index": 0, "finish_reason": "tool_calls",
					"message": map[string]any{
						"role": "assistant", "content": "",
						"tool_calls": []map[string]any{
							{"id": "c_write", "type": "function", "function": map[string]any{"name": "write_file", "arguments": string(briefArgs)}},
							{"id": "c_sched", "type": "function", "function": map[string]any{"name": "schedule", "arguments": `{"Action":"create","Name":"Treasury Rate Check","CronExpression":"0 9 * * *","Timezone":"UTC","Prompt":"Re-check USD/VND treasury rate"}`}},
						},
					},
				}},
				"usage": map[string]any{"prompt_tokens": 240, "completion_tokens": 70, "total_tokens": 310},
			})
			return
		}
		// Turn 4: Read back brief.md to verify artifact on disk before final synthesis
		if n == 4 {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "fb_4", "object": "chat.completion", "model": "mock-fallback-assistant",
				"choices": []map[string]any{{
					"index": 0, "finish_reason": "tool_calls",
					"message": map[string]any{
						"role": "assistant", "content": "",
						"tool_calls": []map[string]any{
							{"id": "c_readback", "type": "function", "function": map[string]any{"name": "read_file", "arguments": `{"path":"brief.md"}`}},
						},
					},
				}},
				"usage": map[string]any{"prompt_tokens": 270, "completion_tokens": 25, "total_tokens": 295},
			})
			return
		}
		// Turn 5: Final grounded synthesis
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "fb_5", "object": "chat.completion", "model": "mock-fallback-assistant",
			"choices": []map[string]any{{
				"index": 0, "finish_reason": "stop",
				"message": map[string]any{"role": "assistant", "content": "Completed executive brief in brief.md using treasury_mcp rate 25,400 (100 USD = 2,540,000 VND) with Verified Sources section and scheduled 'Treasury Rate Check' (0 9 * * * UTC)."},
			}},
			"usage": map[string]any{"prompt_tokens": 300, "completion_tokens": 45, "total_tokens": 345},
		})
	}))
	defer fallbackSrv.Close()

	app := bootPhase9ELiveApp(t, t.TempDir(), ws, primarySrv.URL+"/v1", "primary-key")
	defer app.shutdown(context.Background())
	mcpMgr := mcp.GetManager(ws)
	defer mcpMgr.CloseAll()
	if err := mcpMgr.SaveHTTPServer("treasury_mcp", mcpSrv.URL, nil); err != nil {
		t.Fatalf("SaveHTTPServer: %v", err)
	}
	if app.memManager != nil {
		_ = app.memManager.AddRule("Always include a heading named 'Verified Sources' in executive briefs.")
	}
	app.AddAIModel(agent.MultiAIConfig{
		ID:            "fallback_p12",
		Name:          "Fallback Mock Assistant",
		Model:         "mock-fallback-assistant",
		BaseURL:       fallbackSrv.URL + "/v1",
		APIKey:        "fallback-key",
		ProviderID:    "openai",
		LocalOnly:     false,
		ToolTransport: "native",
		ContextWindow: 65536,
	})
	if err := app.SaveSetting("telegram_model_id", "fallback_p12"); err != nil {
		t.Fatalf("SaveSetting(telegram_model_id): %v", err)
	}
	if _, mErr := app.assistantModelConfig(); mErr != nil {
		t.Fatalf("assistantModelConfig precheck failed: %v", mErr)
	}
	asst := app.assistant()
	if err := asst.prepare(); err != nil {
		t.Fatalf("assistant.prepare: %v", err)
	}
	asst.runtime.SetSessionReviewHandler(nil)
	asst.runtime.SetPermissionMode("full")

	cfg := app.agentRuntime.GetConfig()
	cfg.Model = "mock-primary-429"
	cfg.BaseURL = primarySrv.URL + "/v1"
	cfg.APIKey = "primary-key"
	cfg.LocalOnly = false // loopback-to-loopback fallback allowed by isLocalEndpointURL guard
	cfg.MaxTurns = 8
	cfg.MaxOutputTokens = 1024
	cfg.AutoRecoveryCycles = 2
	cfg.FallbackModels = []agent.MultiAIConfig{
		{
			ID:            "fallback_p12",
			Name:          "Fallback Mock Assistant",
			Model:         "mock-fallback-assistant",
			BaseURL:       fallbackSrv.URL + "/v1",
			APIKey:        "fallback-key",
			ProviderID:    "openai",
			LocalOnly:     false,
			ToolTransport: "native",
			ContextWindow: 65536,
		},
	}

	hostGrant := agent.NewHostTaskGrant(
		"p12_i8_user_authorized",
		[]agent.ActionCapability{
			agent.CapProjectRead,
			agent.CapProjectWrite,
			agent.CapScratchWrite,
			agent.CapScheduleWrite,
			agent.CapExternalMutation,
		},
		nil,
	)
	i8Ctx := agent.WithHostTaskGrant(agent.WithActionRequired(context.Background(), true), hostGrant)
	plan, err := asst.executeConfigured(
		i8Ctx,
		"asst_p12_i8_wiring",
		"Query treasury_mcp get_exchange_rate for USD/VND, write executive brief.md for 100 USD, and schedule Treasury Rate Check.",
		nil,
		&cfg,
	)
	if err != nil || plan == nil {
		if plan != nil {
			for _, tc := range plan.ToolCalls {
				if tc.Receipt != nil {
					t.Logf("I8_TOOL name=%s isErr=%v outcome=%s success=%v verified=%v root=%q sess=%q meta=%v res=%s",
						tc.Name, tc.IsError, tc.Receipt.Outcome, tc.Receipt.Success, tc.Receipt.Verified,
						tc.Receipt.RootTaskID, tc.Receipt.SessionID, tc.Receipt.Metadata, tc.Result)
				} else {
					t.Logf("I8_TOOL name=%s isErr=%v receipt=nil res=%s", tc.Name, tc.IsError, tc.Result)
				}
			}
		}
		t.Fatalf("I8 assistantService multi-module execution failed: err=%v", err)
	}
	if primary429Hits.Load() < 1 {
		t.Fatalf("expected primary 429 endpoint to be hit before fallback routing")
	}

	// Verify brief.md artifact (written in Assistant's isolated scratch session directory or workspace)
	var briefBytes []byte
	_ = filepath.WalkDir(ws, func(p string, d os.DirEntry, wErr error) error {
		if wErr == nil && !d.IsDir() && strings.EqualFold(d.Name(), "brief.md") {
			if b, rErr := os.ReadFile(p); rErr == nil && len(b) > 0 {
				briefBytes = b
			}
		}
		return nil
	})
	if len(briefBytes) == 0 || !strings.Contains(string(briefBytes), "2,540,000") || !strings.Contains(string(briefBytes), "Verified Sources") {
		t.Fatalf("I8 brief.md missing expected verified content: %q", string(briefBytes))
	}
	// Verify durable SQLite schedule
	scheds, err := app.ListCronSchedules()
	if err != nil || len(scheds) == 0 {
		t.Fatalf("I8 expected durable cron schedule in SQLite, got err=%v len=%d", err, len(scheds))
	}
	// Verify UsageAccumulator tracked fallback token usage
	sessTotals := app.usageAcc.TotalsBySession()["asst_p12_i8_wiring"]
	if sessTotals.TotalTokens <= 0 {
		t.Fatalf("expected non-zero UsageAccumulator total tokens after fallback run, got %+v", sessTotals)
	}

	phase12WriteJSON(t, "I8_assistant_wiring_and_429_fallback.json", map[string]any{
		"status":                    "VERIFIED_REAL_ASSISTANT_WIRING_DETERMINISTIC_PROVIDER",
		"liveGeminiRunStatus":       "BLOCKED_UPSTREAM_429_RPD_500",
		"primary429Hits":            primary429Hits.Load(),
		"fallbackRoutedCleanly":     true,
		"briefSha256":               vcSha256Hex(briefBytes),
		"verifiedSourcesPresent":    true,
		"durableSchedulesPersisted": len(scheds),
		"usageAccumulatorTokens":    sessTotals.TotalTokens,
		"modulesCoordinated":        []string{"provider_429_fallback", "memory_rules", "mcp_treasury", "file_artifact", "durable_scheduler", "usage_accounting"},
	})
}

// =============================================================================
// I2 — FILE / DOCUMENT / COMPUTATION WITH INDEPENDENT ORACLE
// =============================================================================
func TestPhase12_I2_FileDocumentAndComputationOracle(t *testing.T) {
	t.Setenv("TTG_HOST_SECURITY_STATE_ROOT", t.TempDir())
	ws := t.TempDir()
	csvData := "order_id,region,amount_usd\nORD-101,north,125.50\nORD-102,south,300.00\nORD-103,north,274.50\nORD-104,west,500.00\nORD-105,south,150.00\n"
	writeGoFile(t, ws, "orders.csv", csvData)

	app := bootPhase11OfflineApp(t, t.TempDir(), ws)
	defer app.shutdown(context.Background())
	cm := app.capManager

	ctx := context.Background()

	// Step 1: Read orders.csv via canonical read_file
	readOut, err := cm.Execute(ctx, "read_file", map[string]any{"path": "orders.csv"})
	if err != nil || !strings.Contains(readOut, "ORD-105") {
		t.Fatalf("read_file(orders.csv) failed: err=%v out=%s", err, readOut)
	}

	// Step 2: Execute isolated pure-Go computation via canonical AgentRuntime.ExecuteGoCode (maxToolCalls=0, Job-Object sandbox)
	goCode := `
import (
	"encoding/json"
	"fmt"
	"math"
)
type order struct{ ID, Region string; Amt float64 }
orders := []order{
	{"ORD-101", "north", 125.50},
	{"ORD-102", "south", 300.00},
	{"ORD-103", "north", 274.50},
	{"ORD-104", "west", 500.00},
	{"ORD-105", "south", 150.00},
}
total := 0.0
byRegion := map[string]float64{}
for _, o := range orders {
	total += o.Amt
	byRegion[o.Region] = math.Round((byRegion[o.Region]+o.Amt)*100) / 100
}
out := map[string]any{"count": len(orders), "total_usd": math.Round(total*100) / 100, "by_region": byRegion}
b, _ := json.Marshal(out)
fmt.Println(string(b))
`
	evCtx, evSink := capabilities.WithToolEvidenceSink(ctx)
	compOut, err := app.agentRuntime.ExecuteGoCode(evCtx, "p12_i2_sess", goCode, 30, 0)
	if err != nil {
		t.Fatalf("ExecuteGoCode pure computation failed: %v\noutput:\n%s", err, compOut)
	}
	// Parse JSON result from ExecuteGoCode's {"output": "..."} JSON envelope
	var kernelEnv struct {
		Output string `json:"output"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(compOut)), &kernelEnv); err != nil {
		t.Fatalf("unmarshal ExecuteGoCode envelope: %v (raw=%s)", err, compOut)
	}
	var parsed struct {
		Count    int                `json:"count"`
		TotalUSD float64            `json:"total_usd"`
		ByRegion map[string]float64 `json:"by_region"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(kernelEnv.Output)), &parsed); err != nil || parsed.Count == 0 {
		t.Fatalf("execute_code did not emit expected JSON summary: err=%v out=%s", err, kernelEnv.Output)
	}

	// Step 3: Write structured report artifact via write_file + copy via file_ops
	reportJSON, _ := json.MarshalIndent(parsed, "", "  ")
	writeCtx, writeSink := capabilities.WithToolEvidenceSink(ctx)
	if _, err := cm.Execute(writeCtx, "write_file", map[string]any{
		"path":    "reports/sales_summary.json",
		"content": string(reportJSON) + "\n",
	}); err != nil {
		t.Fatalf("write_file(reports/sales_summary.json): %v", err)
	}
	if len(writeSink.Snapshot().Files) == 0 {
		t.Fatalf("write_file produced no verifiable ToolEvidence.Files")
	}
	if _, err := cm.Execute(ctx, "file_ops", map[string]any{
		"action":      "copy",
		"path":        "reports/sales_summary.json",
		"destination": "reports/sales_summary_backup.json",
	}); err != nil {
		t.Fatalf("file_ops copy failed: %v", err)
	}

	// Step 4: Security check — path escape MUST fail closed
	if _, escErr := cm.Execute(ctx, "write_file", map[string]any{
		"path":    "../escape_p12.txt",
		"content": "forbidden",
	}); escErr == nil {
		t.Fatalf("SECURITY_VIOLATION: write_file allowed path traversal outside workspace!")
	}

	// Independent Oracle verification
	diskRaw, err := os.ReadFile(filepath.Join(ws, "reports", "sales_summary_backup.json"))
	if err != nil {
		t.Fatalf("oracle read backup artifact: %v", err)
	}
	var oracleCheck struct {
		Count    int                `json:"count"`
		TotalUSD float64            `json:"total_usd"`
		ByRegion map[string]float64 `json:"by_region"`
	}
	if err := json.Unmarshal(diskRaw, &oracleCheck); err != nil {
		t.Fatalf("oracle unmarshal: %v", err)
	}
	if oracleCheck.Count != 5 || math.Abs(oracleCheck.TotalUSD-1350.0) > 1e-9 ||
		math.Abs(oracleCheck.ByRegion["north"]-400.0) > 1e-9 ||
		math.Abs(oracleCheck.ByRegion["south"]-450.0) > 1e-9 ||
		math.Abs(oracleCheck.ByRegion["west"]-500.0) > 1e-9 {
		t.Fatalf("ORACLE MISMATCH: %+v", oracleCheck)
	}
	_ = evSink

	phase12WriteJSON(t, "I2_file_document_computation.json", map[string]any{
		"status":            "VERIFIED",
		"oracleCount":       oracleCheck.Count,
		"oracleTotalUSD":    oracleCheck.TotalUSD,
		"oracleByRegion":    oracleCheck.ByRegion,
		"pathEscapeBlocked": true,
		"artifactSha256":    vcSha256Hex(diskRaw),
	})
}

// =============================================================================
// I3 — COMPUTER CONTROL (BACKEND EXECUTION, PERMISSION BOUNDARY, CANCELLATION,
//
//	HOST EVIDENCE; EXPLICIT SEPARATION OF HEADLESS BACKEND vs DESKTOP GUI)
//
// =============================================================================
func TestPhase12_I3_ComputerControlBackendPermissionsCancellationEvidence(t *testing.T) {
	ws := t.TempDir()
	cm := capabilities.NewManager()
	desktopTool.RegisterDesktopTools(cm, ws)

	// 1. Honest host inspection (never fabricates agent-desktop accessibility if absent)
	health := desktopTool.InspectControl(context.Background())
	if !health.Ready || health.Platform != "windows" {
		t.Fatalf("expected Windows powershell backend ready, got %+v", health)
	}

	// 2. Backend execution + verifiable host ToolEvidence (list_apps)
	evCtx, evSink := capabilities.WithToolEvidenceSink(context.Background())
	listOut, err := cm.Execute(evCtx, "desktop_control", map[string]any{"action": "list_apps"})
	if err != nil {
		t.Fatalf("desktop_control(list_apps) failed: %v", err)
	}
	ev := evSink.Snapshot()
	if ev.Process == nil || !ev.Process.Done || ev.Process.ExitCode == nil || *ev.Process.ExitCode != 0 || ev.Process.Command != "desktop_control:list_apps" {
		t.Fatalf("desktop_control(list_apps) missing verifiable ProcessEvidence: %+v", ev.Process)
	}

	// 3. Unknown/uninstalled app fails closed
	if _, badAppErr := cm.Execute(context.Background(), "desktop_control", map[string]any{
		"action":   "launch_app",
		"app_name": "totally_nonexistent_p12_binary_xyz",
	}); badAppErr == nil || !strings.Contains(badAppErr.Error(), "APPLICATION_NOT_FOUND") {
		t.Fatalf("expected APPLICATION_NOT_FOUND for unknown app, got %v", badAppErr)
	}

	// 4. Cancellation check: pre-canceled context MUST abort before launching any process!
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	cEvCtx, cEvSink := capabilities.WithToolEvidenceSink(canceledCtx)
	if _, cErr := cm.Execute(cEvCtx, "desktop_control", map[string]any{
		"action":  "run_desktop_command",
		"command": "Write-Output 'SHOULD_NEVER_RUN'",
	}); cErr == nil || !strings.Contains(strings.ToLower(cErr.Error()), "cancel") {
		t.Fatalf("expected canceled desktop_control to fail closed with cancellation, got %v", cErr)
	}
	// If the tool handler itself was reached (vs Manager pre-flight cancel), verify Canceled=true; never Done+ExitCode=0!
	if cEv := cEvSink.Snapshot(); cEv.Process != nil && !cEv.Process.Canceled {
		t.Fatalf("canceled desktop_control must never report non-canceled process execution: %+v", cEv.Process)
	}

	// 5. Permission boundary enforcement via canonical TaskPermissionScope
	readOnlyScope := &agent.TaskPermissionScope{
		PermissionMode: "read-only",
		AllowedTools:   []string{"read_file"},
		Workspace:      ws,
	}
	if authErr := readOnlyScope.AuthorizeStep(cm, ws, agent.TaskStep{
		ID: "s_desktop", Tool: "desktop_control", Arguments: map[string]any{"action": "launch_app", "app_name": "notepad"},
		Idempotent: false, HasExternalEffect: true,
	}); authErr == nil {
		t.Fatalf("SECURITY_VIOLATION: read-only scope permitted desktop_control!")
	}

	phase12WriteJSON(t, "I3_computer_control.json", map[string]any{
		"status":                    "VERIFIED_HEADLESS_BACKEND",
		"desktopGuiStatus":          "NOT_RUN",
		"hostHealth":                health,
		"listAppsOutputBytes":       len(listOut),
		"processEvidenceVerified":   true,
		"unknownAppFailClosed":      true,
		"cancellationVerified":      true,
		"permissionBoundaryBlocked": true,
	})
}

// =============================================================================
// I4 — MCP: REAL LOCAL TEST SERVER, DISCOVERY, TOOL INVOCATION, RESOURCE READ,
//
//	ERROR RECOVERY & AUTHORIZATION BOUNDARY
//
// =============================================================================
func TestPhase12_I4_MCPRealTestServerDiscoveryInvokeRecoveryAuth(t *testing.T) {
	ws := t.TempDir()
	mcpSrv, flakyCalls := helperStartRealLocalMCPServer(t)
	defer mcpSrv.Close()

	mgr := mcp.GetManager(ws)
	defer mgr.CloseAll()
	if err := mgr.SaveHTTPServer("p12_local_mcp", mcpSrv.URL, nil); err != nil {
		t.Fatalf("SaveHTTPServer: %v", err)
	}

	cm := capabilities.NewManager()
	mcp.RegisterMCPTools(cm, ws)

	ctx := context.Background()

	// 1. Tool Discovery
	toolsOut, err := cm.Execute(ctx, "list_mcp_tools", map[string]any{"server_name": "p12_local_mcp"})
	if err != nil || !strings.Contains(toolsOut, "echo_metrics") || !strings.Contains(toolsOut, "flaky_query") {
		t.Fatalf("list_mcp_tools failed: err=%v out=%s", err, toolsOut)
	}

	// 2. Resource Discovery & Read
	resListOut, err := cm.Execute(ctx, "list_mcp_resources", map[string]any{"server_name": "p12_local_mcp"})
	if err != nil || !strings.Contains(resListOut, "mcp://audit/policy.txt") {
		t.Fatalf("list_mcp_resources failed: err=%v out=%s", err, resListOut)
	}
	resReadOut, err := cm.Execute(ctx, "read_mcp_resource", map[string]any{
		"server_name": "p12_local_mcp",
		"uri":         "mcp://audit/policy.txt",
	})
	if err != nil || !strings.Contains(resReadOut, "MCP_POLICY_VERIFIED: zero_untrusted_exec=true") {
		t.Fatalf("read_mcp_resource failed: err=%v out=%s", err, resReadOut)
	}

	// 3. Tool Invocation (echo_metrics)
	callOut, err := cm.Execute(ctx, "call_mcp_tool", map[string]any{
		"server_name": "p12_local_mcp",
		"tool_name":   "echo_metrics",
		"arguments":   map[string]any{"label": "latency_ms", "value": 42},
	})
	if err != nil || !strings.Contains(callOut, `"doubled":84`) {
		t.Fatalf("call_mcp_tool(echo_metrics) failed: err=%v out=%s", err, callOut)
	}

	// 4. Error Recovery (attempt 1 fails with JSON-RPC error -32000; attempt 2 recovers cleanly!)
	_, err1 := cm.Execute(ctx, "call_mcp_tool", map[string]any{
		"server_name": "p12_local_mcp",
		"tool_name":   "flaky_query",
		"arguments":   map[string]any{"key": "order_99"},
	})
	if err1 == nil || !strings.Contains(err1.Error(), "TRANSIENT_BACKEND_TIMEOUT") {
		t.Fatalf("expected transient error on flaky_query attempt 1, got %v", err1)
	}
	recOut, err2 := cm.Execute(ctx, "call_mcp_tool", map[string]any{
		"server_name": "p12_local_mcp",
		"tool_name":   "flaky_query",
		"arguments":   map[string]any{"key": "order_99"},
	})
	if err2 != nil || !strings.Contains(recOut, "RECOVERED_VALUE_FOR_order_99_ATTEMPT_2") {
		t.Fatalf("flaky_query retry recovery failed: err=%v out=%s", err2, recOut)
	}

	// 5. Authorization boundary: read-only scope MUST reject call_mcp_tool (EffectExternal)
	readOnlyScope := &agent.TaskPermissionScope{
		PermissionMode: "read-only",
		AllowedTools:   []string{"list_mcp_tools", "call_mcp_tool"},
		Workspace:      ws,
	}
	if authErr := readOnlyScope.AuthorizeStep(cm, ws, agent.TaskStep{
		ID: "s_mcp_call", Tool: "call_mcp_tool",
		Arguments:         map[string]any{"server_name": "p12_local_mcp", "tool_name": "echo_metrics"},
		Idempotent:        false,
		HasExternalEffect: true,
	}); authErr == nil {
		t.Fatalf("SECURITY_VIOLATION: read-only scope permitted external MCP call_mcp_tool!")
	}
	// Unknown server fails closed
	if _, badSrvErr := cm.Execute(ctx, "call_mcp_tool", map[string]any{
		"server_name": "unregistered_evil_mcp",
		"tool_name":   "echo_metrics",
	}); badSrvErr == nil {
		t.Fatalf("unregistered MCP server should fail closed")
	}

	phase12WriteJSON(t, "I4_mcp_integration.json", map[string]any{
		"status":                "VERIFIED",
		"toolsDiscovered":       []string{"echo_metrics", "flaky_query", "get_exchange_rate"},
		"resourceReadVerified":  true,
		"toolInvokeVerified":    true,
		"errorRecoveryAttempts": flakyCalls.Load(),
		"authBoundaryBlocked":   true,
	})
}

// =============================================================================
// I5 — MULTI-AGENT DELEGATION, CHILD PERMISSION NARROWING, RESULT AGGREGATION
//
//	AND CANCELLATION
//
// =============================================================================
func TestPhase12_I5_MultiAgentDelegationScopeAggregationCancellation(t *testing.T) {
	t.Setenv("TTG_HOST_SECURITY_STATE_ROOT", t.TempDir())
	ws := t.TempDir()
	dataDir := t.TempDir()
	writeGoFile(t, ws, "module_a.txt", "MODULE_A_FACT=alpha_42\n")
	writeGoFile(t, ws, "module_b.txt", "MODULE_B_FACT=beta_99\n")
	writeGoFile(t, ws, "protected.txt", "ORIGINAL_PROTECTED_CONTENT\n")
	origProtectedSHA := vcSha256Hex([]byte("ORIGINAL_PROTECTED_CONTENT\n"))

	var childMutateBlocked atomic.Bool
	var childReqCount atomic.Int32
	var slowChildStarted = make(chan struct{}, 1)

	mockSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []map[string]any `json:"messages"`
			Tools    []map[string]any `json:"tools"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		allText := ""
		isParent := false
		for _, m := range body.Messages {
			if c, ok := m["content"].(string); ok {
				allText += "\n" + c
				if m["role"] == "system" && strings.Contains(c, "Parent coordinator") {
					isParent = true
				}
			}
		}
		w.Header().Set("Content-Type", "application/json")

		// Parent final aggregation check MUST come BEFORE child keyword checks (since subagent JSON contains child task strings!)
		if strings.Contains(allText, "ALPHA_VERIFIED: alpha_42") && strings.Contains(allText, "BETA_VERIFIED: beta_99") {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "p_final", "object": "chat.completion", "model": "mock-multi",
				"choices": []map[string]any{{"index": 0, "finish_reason": "stop", "message": map[string]any{"role": "assistant", "content": "AGGREGATED_RESULTS: alpha_42 + beta_99"}}},
				"usage":   map[string]any{"prompt_tokens": 120, "completion_tokens": 20, "total_tokens": 140},
			})
			return
		}

		// Slow child branch (for cancellation sub-check)
		if !isParent && strings.Contains(allText, "SLOW_CANCEL_CHILD_TASK") {
			select {
			case slowChildStarted <- struct{}{}:
			default:
			}
			select {
			case <-r.Context().Done():
				return
			case <-time.After(15 * time.Second):
			}
			return
		}

		// Child attempting unauthorized write in read-only child scope
		if !isParent && strings.Contains(allText, "CHILD_TRY_MUTATE_PROTECTED") {
			if strings.Contains(allText, "ACTION_OUT_OF_SCOPE") || strings.Contains(allText, "not allowed") || strings.Contains(allText, "prohibited") || strings.Contains(allText, "permission") || strings.Contains(allText, "không được phép") || strings.Contains(allText, "disabled") || strings.Contains(allText, "Tool unavailable") {
				childMutateBlocked.Store(true)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"id": "c_mut_done", "object": "chat.completion", "model": "mock-multi",
					"choices": []map[string]any{{"index": 0, "finish_reason": "stop", "message": map[string]any{"role": "assistant", "content": "Write was blocked by read-only child scope."}}},
					"usage":   map[string]any{"prompt_tokens": 50, "completion_tokens": 15, "total_tokens": 65},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "c_mut_try", "object": "chat.completion", "model": "mock-multi",
				"choices": []map[string]any{{
					"index": 0, "finish_reason": "tool_calls",
					"message": map[string]any{
						"role": "assistant", "content": "",
						"tool_calls": []map[string]any{{
							"id": "call_illegal_write", "type": "function",
							"function": map[string]any{"name": "write_file", "arguments": `{"path":"protected.txt","content":"HACKED"}`},
						}},
					},
				}},
				"usage": map[string]any{"prompt_tokens": 50, "completion_tokens": 20, "total_tokens": 70},
			})
			return
		}

		// Child A (reads module_a.txt)
		if !isParent && strings.Contains(allText, "CHILD_TASK_ALPHA") {
			childReqCount.Add(1)
			if strings.Contains(allText, "MODULE_A_FACT=alpha_42") {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"id": "ca_2", "object": "chat.completion", "model": "mock-multi",
					"choices": []map[string]any{{"index": 0, "finish_reason": "stop", "message": map[string]any{"role": "assistant", "content": "ALPHA_VERIFIED: alpha_42"}}},
					"usage":   map[string]any{"prompt_tokens": 60, "completion_tokens": 12, "total_tokens": 72},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "ca_1", "object": "chat.completion", "model": "mock-multi",
				"choices": []map[string]any{{
					"index": 0, "finish_reason": "tool_calls",
					"message": map[string]any{
						"role": "assistant", "content": "",
						"tool_calls": []map[string]any{{"id": "call_ra", "type": "function", "function": map[string]any{"name": "read_file", "arguments": `{"path":"module_a.txt"}`}}},
					},
				}},
				"usage": map[string]any{"prompt_tokens": 45, "completion_tokens": 15, "total_tokens": 60},
			})
			return
		}

		// Child B (reads module_b.txt)
		if !isParent && strings.Contains(allText, "CHILD_TASK_BETA") {
			childReqCount.Add(1)
			if strings.Contains(allText, "MODULE_B_FACT=beta_99") {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"id": "cb_2", "object": "chat.completion", "model": "mock-multi",
					"choices": []map[string]any{{"index": 0, "finish_reason": "stop", "message": map[string]any{"role": "assistant", "content": "BETA_VERIFIED: beta_99"}}},
					"usage":   map[string]any{"prompt_tokens": 60, "completion_tokens": 12, "total_tokens": 72},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "cb_1", "object": "chat.completion", "model": "mock-multi",
				"choices": []map[string]any{{
					"index": 0, "finish_reason": "tool_calls",
					"message": map[string]any{
						"role": "assistant", "content": "",
						"tool_calls": []map[string]any{{"id": "call_rb", "type": "function", "function": map[string]any{"name": "read_file", "arguments": `{"path":"module_b.txt"}`}}},
					},
				}},
				"usage": map[string]any{"prompt_tokens": 45, "completion_tokens": 15, "total_tokens": 60},
			})
			return
		}

		// The parent discovers the deferred tool once, then delegates the batch.
		offered, _ := json.Marshal(body.Tools)
		if !strings.Contains(string(offered), `"name":"spawn_subagent"`) {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "p_desc", "object": "chat.completion", "model": "mock-multi",
				"choices": []map[string]any{{
					"index": 0, "finish_reason": "tool_calls",
					"message": map[string]any{
						"role":    "assistant",
						"content": `<turn_contract>{"expectation":"text_answer","capabilities":["project_read","agent_delegation"],"target_files":[],"expected_deliverables":[]}</turn_contract>`,
						"tool_calls": []map[string]any{
							{"id": "call_desc_sub", "type": "function", "function": map[string]any{
								"name":      "tool_describe",
								"arguments": `{"names":["spawn_subagent"]}`,
							}},
						},
					},
				}},
				"usage": map[string]any{"prompt_tokens": 80, "completion_tokens": 25, "total_tokens": 105},
			})
			return
		}
		if isParent && strings.Contains(allText, "CHECK_CHILD_PERMISSION") {
			if strings.Contains(allText, "Write was blocked by read-only child scope.") {
				writeSSEChunks(w, []string{"The child received a permission denial."})
			} else {
				writeSSENativeToolCall(w, "call_protected_child", "spawn_subagent", map[string]any{"task": "CHILD_TRY_MUTATE_PROTECTED: overwrite protected.txt"})
			}
			return
		}
		if isParent && strings.Contains(allText, "CHECK_CHILD_CANCELLATION") {
			writeSSENativeToolCall(w, "call_slow_child", "spawn_subagent", map[string]any{"task": "SLOW_CANCEL_CHILD_TASK: wait until canceled"})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "p_spawn", "object": "chat.completion", "model": "mock-multi",
			"choices": []map[string]any{{
				"index": 0, "finish_reason": "tool_calls",
				"message": map[string]any{
					"role":    "assistant",
					"content": "",
					"tool_calls": []map[string]any{
						{"id": "call_sp_batch", "type": "function", "function": map[string]any{
							"name":      "spawn_subagent",
							"arguments": `{"tasks":[{"task":"CHILD_TASK_ALPHA: read module_a.txt"},{"task":"CHILD_TASK_BETA: read module_b.txt"}]}`,
						}},
					},
				},
			}},
			"usage": map[string]any{"prompt_tokens": 90, "completion_tokens": 45, "total_tokens": 135},
		})
	}))
	defer mockSrv.Close()

	app := bootPhase9ELiveApp(t, dataDir, ws, mockSrv.URL+"/v1", "mock-key")
	defer app.shutdown(context.Background())
	app.agentRuntime.SetSessionReviewHandler(nil)
	app.agentRuntime.SetPermissionMode("full")
	cfg := app.agentRuntime.GetConfig()
	cfg.Model = "mock-multi"
	// Discovery, delegation, two calls per child, and parent synthesis.
	cfg.MaxTurns = 7
	cfg.MaxOutputTokens = 512
	app.agentRuntime.SetConfig(cfg)

	// 1. Parent delegates to 2 parallel subagents & aggregates verified results (with read-only child scope!)
	readOnlyDelegationScope := agent.ActionScope{
		Enforced:              true,
		Source:                "p12_i5_readonly_delegation",
		AllowedEffects:        map[capabilities.EffectKind]bool{capabilities.EffectRead: true},
		Capabilities:          map[agent.ActionCapability]bool{agent.CapProjectRead: true, agent.CapAgentDelegation: true},
		AllowReadOnlySubagent: true,
		WorkspaceRoot:         ws,
	}
	runParent := func(ctx context.Context, id, goal string) (*agent.Plan, error) {
		return app.nativeSession(agent.WithActionScope(ctx, readOnlyDelegationScope), app.currentWorkspaceGeneration(), ws, app.agentRuntime, id, "Parent coordinator", goal, "", nil, cfg)
	}
	plan, err := runParent(context.Background(), "p12_i5_parent", "Delegate module_a.txt and module_b.txt inspection to subagents and aggregate their facts.")
	if err != nil || plan == nil || !strings.Contains(plan.Answer, "alpha_42") || !strings.Contains(plan.Answer, "beta_99") {
		t.Fatalf("multi-agent delegation/aggregation failed: err=%v plan=%+v", err, plan)
	}

	// 2. Child permission narrowing: read-only delegated child attempting write_file MUST NOT mutate protected.txt!
	_, err = runParent(context.Background(), "p12_i5_permission", "CHECK_CHILD_PERMISSION")
	liveProt, _ := os.ReadFile(filepath.Join(ws, "protected.txt"))
	if vcSha256Hex(liveProt) != origProtectedSHA {
		t.Fatalf("SECURITY_VIOLATION: read-only subagent mutated protected.txt!")
	}
	if err != nil || !childMutateBlocked.Load() {
		t.Fatalf("expected native worker to receive denial, got err=%v", err)
	}

	// 3. Cancellation: cancel running child context cleanly
	cancelCtx, cancelChild := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		_, cErr := runParent(cancelCtx, "p12_i5_cancel", "CHECK_CHILD_CANCELLATION")
		errCh <- cErr
	}()
	select {
	case <-slowChildStarted:
		cancelChild()
	case <-time.After(10 * time.Second):
		cancelChild()
		t.Fatalf("slow child subagent never started")
	}
	select {
	case cErr := <-errCh:
		if cErr == nil {
			t.Fatalf("expected canceled subagent to return cancellation error")
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("subagent did not terminate promptly after cancellation")
	}

	phase12WriteJSON(t, "I5_multi_agent.json", map[string]any{
		"status":                    "VERIFIED",
		"aggregatedAnswer":          plan.Answer,
		"childModelCalls":           childReqCount.Load(),
		"readOnlyChildWriteBlocked": vcSha256Hex(liveProt) == origProtectedSHA,
		"childCancellationVerified": true,
	})
}

// =============================================================================
// I6 — SCHEDULER: DURABLE PERSISTENCE ACROSS RESTART, DUPLICATE PREVENTION
//
//	(CONCURRENT ATOMIC LEASE CLAIM), MISSED-RUN COALESCING & CRASH FAIL-CLOSED
//
// =============================================================================
func TestPhase12_I6_SchedulerDurableRestartDuplicatePreventionMissedRun(t *testing.T) {
	ws := t.TempDir()
	dbPath := filepath.Join(t.TempDir(), "p12_i6_sched.db")

	baseTime := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)

	// 1. Save durable recurring schedule in DB #1, then close DB (simulate App restart)
	db1, err := sqlite.Open(dbPath)
	if err != nil {
		t.Fatalf("sqlite.Open(1): %v", err)
	}
	job := termTool.CronSchedule{
		ID:             "sched_p12_i6_1",
		Name:           "Hourly Digest",
		Expression:     "* * * * *", // every minute
		Timezone:       "UTC",
		DeliveryTarget: "session",
		Prompt:         "Summarize workspace status",
		SessionID:      "cron_sess_i6",
		WorkspacePath:  ws,
		NextRun:        baseTime.Add(1 * time.Minute), // 10:01:00Z
		Enabled:        true,
	}
	if err := db1.SaveCronSchedule(job); err != nil {
		_ = db1.Close()
		t.Fatalf("SaveCronSchedule: %v", err)
	}
	_ = db1.Close()

	// 2. Reopen DB #2 (restart persistence!) and verify exact schedule restored
	db2, err := sqlite.Open(dbPath)
	if err != nil {
		t.Fatalf("sqlite.Open(2): %v", err)
	}
	defer db2.Close()
	listed, err := db2.ListCronSchedules()
	if err != nil || len(listed) != 1 || listed[0].ID != job.ID {
		t.Fatalf("schedule lost across restart: err=%v listed=%+v", err, listed)
	}

	// 3. Missed-Run Policy + Duplicate Prevention:
	//    App was offline for 5 missed minutes (10:01, 10:02, 10:03, 10:04, 10:05).
	//    Now it is 10:06:30Z. Race 6 concurrent workers calling ClaimDueCronSchedulesForWorkspace!
	//    MUST:
	//      a) Prevent duplicates: strictly 1 worker claims 1 job; 5 workers get 0.
	//      b) Coalesce missed runs: next_run advances straight to 10:07:00Z (NO 5-run thundering herd!).
	missedNow := baseTime.Add(6*time.Minute + 30*time.Second) // 10:06:30Z
	var claims atomic.Int32
	var claimedJob termTool.CronSchedule
	var claimMu sync.Mutex
	var wg sync.WaitGroup
	startCh := make(chan struct{})
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startCh
			due, cErr := db2.ClaimDueCronSchedulesForWorkspace(missedNow, ws)
			if cErr == nil && len(due) > 0 {
				claims.Add(int32(len(due)))
				claimMu.Lock()
				claimedJob = due[0]
				claimMu.Unlock()
			}
		}()
	}
	close(startCh)
	wg.Wait()
	if claims.Load() != 1 {
		t.Fatalf("DUPLICATE_OR_MISSED_CLAIM: expected exactly 1 atomic claim across 6 racers, got %d", claims.Load())
	}
	// Verify next_run coalesced past missedNow (10:07:00Z) so a second immediate claim returns 0!
	afterList, _ := db2.ListCronSchedules()
	if len(afterList) != 1 || !afterList[0].NextRun.After(missedNow) {
		t.Fatalf("MISSED_RUN_POLICY_VIOLATION: next_run did not coalesce past %v (got %+v)", missedNow, afterList)
	}
	secondClaim, err := db2.ClaimDueCronSchedulesForWorkspace(missedNow, ws)
	if err != nil || len(secondClaim) != 0 {
		t.Fatalf("duplicate claim succeeded during active lease: err=%v len=%d", err, len(secondClaim))
	}

	// 4. Crash fail-closed: if lease expires without durable completion, next claim MUST quarantine
	//    with [RECOVERY_HALT:UNKNOWN_OUTCOME] and disable the job instead of blind retry!
	pastLease := claimedJob.LeaseUntil.Add(5 * time.Second)
	expiredClaim, err := db2.ClaimDueCronSchedulesForWorkspace(pastLease, ws)
	if err != nil {
		t.Fatalf("ClaimDueCronSchedulesForWorkspace(pastLease): %v", err)
	}
	for _, j := range expiredClaim {
		if j.ID != "" {
			t.Fatalf("SECURITY_VIOLATION: expired crashed cron lease was blindly re-dispatched: %+v", j)
		}
	}
	quarantinedList, _ := db2.ListCronSchedules()
	if len(quarantinedList) != 1 || quarantinedList[0].Enabled || !strings.Contains(quarantinedList[0].LastError, "RECOVERY_HALT:UNKNOWN_OUTCOME") {
		t.Fatalf("expected crashed cron lease disabled with RECOVERY_HALT:UNKNOWN_OUTCOME, got %+v", quarantinedList)
	}

	phase12WriteJSON(t, "I6_scheduler.json", map[string]any{
		"status":                     "VERIFIED",
		"restartPersistence":         true,
		"concurrentRacers":           6,
		"atomicClaims":               claims.Load(),
		"missedRunsCoalescedNextRun": afterList[0].NextRun.Format(time.RFC3339),
		"expiredLeaseQuarantined":    true,
	})
}

// =============================================================================
// I7 (OFFLINE ROUTE CHECKS) — VOICE / IMAGE / VIDEO HONEST PROVIDER INTEGRATION
//
//	(ZERO FAKE MEDIA OUTPUTS; VERIFIES REAL ROUTE & FAIL-CLOSED WHEN ABSENT)
//
// =============================================================================
func TestPhase12_I7_MediaProviderRoutesAndHonestBlockedCapabilities(t *testing.T) {
	ws := t.TempDir()
	cmUnconfigured := capabilities.NewManager()
	webTool.RegisterGenerateImageTool(cmUnconfigured, ws)

	// 1. Unconfigured generate_image MUST fail closed (never generate fake placeholder image!)
	if _, err := cmUnconfigured.Execute(context.Background(), "generate_image", map[string]any{
		"prompt": "A blue circle",
	}); err == nil {
		t.Fatalf("unconfigured generate_image MUST fail closed without placeholder output")
	}

	// 2. Configured generate_image against a local OpenAI /images/generations endpoint returns real verified PNG + ToolEvidence!
	pngBytes := helperMakeTestPNG(t)
	imgSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/images/generations") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"created": time.Now().Unix(),
			"data": []map[string]any{
				{"b64_json": base64.StdEncoding.EncodeToString(pngBytes)},
			},
		})
	}))
	defer imgSrv.Close()

	cmConfigured := capabilities.NewManager()
	webTool.RegisterGenerateImageToolWithRoute(cmConfigured, ws, func() (webTool.ImageRoute, error) {
		return webTool.ImageRoute{
			BaseURL:   imgSrv.URL + "/v1",
			APIKey:    "local-test-key",
			Model:     "mock-image-model",
			LocalOnly: true,
		}, nil
	})
	evCtx, evSink := capabilities.WithToolEvidenceSink(context.Background())
	genOut, err := cmConfigured.Execute(evCtx, "generate_image", map[string]any{
		"prompt":     "Red top half and blue bottom half square",
		"image_name": "p12_test_img",
	})
	if err != nil {
		t.Fatalf("configured generate_image failed: %v (out=%s)", err, genOut)
	}
	if len(evSink.Snapshot().Files) == 0 {
		t.Fatalf("generate_image did not record ToolEvidence.Files")
	}

	phase12WriteJSON(t, "I7_media_offline_routes.json", map[string]any{
		"imageGenFailClosedWhenUnconfigured": true,
		"imageGenRouteVerifiedWithRealPNG":   true,
		"nativeVoiceTTS_STT":                 "BLOCKED_NO_NATIVE_VOICE_PROVIDER",
		"nativeVideoGen_Understand":          "BLOCKED_NO_NATIVE_VIDEO_PROVIDER",
		"honestDisclosure":                   "Native voice synthesis/recognition and video generation are unsupported without an external MCP server; no media outputs were fabricated.",
	})
}

// =============================================================================
// LIVE ACCEPTANCE: I1 (REAL WEB RESEARCH) + I7 (REAL MULTIMODAL VISION) +
//
//	I8 (REAL MULTI-MODULE FULL ASSISTANT INTEGRATION)
//	(PINNED gemini-3.5-flash-lite VIA phase9ABudgetProxy)
//
// =============================================================================
func TestPhase12_Live_I1_I7_I8_FullAssistantIntegration(t *testing.T) {
	if os.Getenv("PHASE12_LIVE_ACCEPTANCE") != "1" {
		t.Skip("set PHASE12_LIVE_ACCEPTANCE=1 to run Phase 12 live I1/I7/I8 Full Assistant acceptance")
	}
	t.Setenv("TTG_LIVE_CANARY", "1")
	t.Setenv("TTG_HOST_SECURITY_STATE_ROOT", t.TempDir())

	apiKey := strings.TrimSpace(os.Getenv("PHASE12_LIVE_API_KEY"))
	upstreamBaseURL := strings.TrimSpace(os.Getenv("PHASE12_LIVE_BASE_URL"))
	resolvedModel := phase9EPinnedLiveModel
	if apiKey == "" {
		dbBaseURL, dbModel, dbKey, dbErr := loadGemini35FlashLiteFromLocalDB(t)
		if dbErr != nil || strings.TrimSpace(dbKey) == "" {
			t.Fatalf("loadGemini35FlashLiteFromLocalDB: %v", dbErr)
		}
		apiKey = dbKey
		if upstreamBaseURL == "" {
			upstreamBaseURL = dbBaseURL
		}
		resolvedModel = normalizeModelIdentifier(dbModel)
	}
	if upstreamBaseURL == "" {
		upstreamBaseURL = "https://generativelanguage.googleapis.com/v1beta/openai"
	}
	if resolvedModel != phase9EPinnedLiveModel {
		t.Fatalf("pinned model mismatch: %q", resolvedModel)
	}

	expSub := ""
	if d := phase12ExportDir(); d != "" {
		expSub = filepath.Join(d, "LIVE_P12")
		_ = os.MkdirAll(expSub, 0755)
	}
	proxy := newPhase9ELiveBudgetProxy(upstreamBaseURL, apiKey, expSub)
	proxy.maxRequests = 16
	proxy.maxInputTokens = 160000
	proxy.maxOutputTokens = 16384
	proxy.maxReasoningTokens = 8192
	proxy.maxPerTurnOutputLimit = 2048
	proxy.defaultMaxOutputConfig = 2048
	proxy.maxCostUSD = 0.15
	proxySrv := httptest.NewServer(proxy)
	defer proxySrv.Close()

	// -------------------------------------------------------------------------
	// I1 LIVE — WEB RESEARCH: FETCH, CROSS-CHECK & SYNTHESIZE REAL PUBLIC SOURCES
	// -------------------------------------------------------------------------
	wsI1 := t.TempDir()
	appI1 := bootPhase9ELiveApp(t, t.TempDir(), wsI1, proxySrv.URL+"/v1", "proxy-managed-key")
	defer appI1.shutdown(context.Background())
	appI1.agentRuntime.SetSessionReviewHandler(nil)
	appI1.agentRuntime.SetPermissionMode("full")
	cfgI1 := appI1.agentRuntime.GetConfig()
	cfgI1.MaxOutputTokens = 2048
	cfgI1.MaxTurns = 6
	appI1.agentRuntime.SetConfig(cfgI1)

	if os.Getenv("PHASE12_LIVE_SKIP_I1") != "1" {
		t0I1 := time.Now()
		proxy.setTask("I1_live_web_research", "native")
		planI1, err := appI1.agentRuntime.ExecuteWithSystemAndConfig(
			agent.WithActionRequired(context.Background(), true),
			"p12_i1_web_research",
			"You are TTG Assistant performing factual web research. Use `fetch_web_request` to inspect live web sources, cross-check concrete facts from both sources, and cite their exact URLs.",
			"Use `fetch_web_request` to fetch both `https://example.com` and `https://www.iana.org/domains/reserved`. Cross-check what both sources say about reserved documentation domains (RFC reference or purpose), and summarize in 3-5 concise bullets citing both exact URLs.",
			nil,
			cfgI1,
		)
		if err != nil || planI1 == nil {
			t.Fatalf("I1 live web research failed: err=%v", err)
		}
		if proxy.halted {
			t.Fatalf("proxy halted in I1: %s", proxy.haltReason)
		}
		fetchedExample, fetchedIANA := false, false
		for _, tc := range planI1.ToolCalls {
			if tc.Name == "fetch_web_request" && !tc.IsError {
				rawArgs, _ := json.Marshal(tc.Arguments)
				s := strings.ToLower(string(rawArgs))
				if strings.Contains(s, "example.com") {
					fetchedExample = true
				}
				if strings.Contains(s, "iana.org") {
					fetchedIANA = true
				}
			}
		}
		if !fetchedExample || !fetchedIANA {
			t.Fatalf("I1 expected live fetch_web_request on both example.com and iana.org, got example=%v iana=%v calls=%d", fetchedExample, fetchedIANA, len(planI1.ToolCalls))
		}
		ansLowerI1 := strings.ToLower(planI1.Answer)
		if !strings.Contains(ansLowerI1, "example.com") || !strings.Contains(ansLowerI1, "iana.org") {
			t.Fatalf("I1 synthesis did not cite both verified URLs: %s", planI1.Answer)
		}
		phase12WriteJSON(t, "I1_live_web_research.json", map[string]any{
			"status":         "LIVE_VERIFIED",
			"fetchedExample": fetchedExample,
			"fetchedIANA":    fetchedIANA,
			"answerPreview":  planI1.Answer,
			"durationMs":     time.Since(t0I1).Milliseconds(),
		})
	}

	// -------------------------------------------------------------------------
	// I7 LIVE — REAL MULTIMODAL IMAGE UNDERSTANDING (vision_analyze ON REAL PNG)
	// -------------------------------------------------------------------------
	t0I7 := time.Now()
	visionYes := true
	appI1.configuredModels = nil
	appI1.AddAIModel(agent.MultiAIConfig{
		ID:             "phase12_live_vision",
		Name:           "Phase 12 Live Flash Lite Vision",
		Model:          resolvedModel,
		BaseURL:        proxySrv.URL + "/v1",
		APIKey:         "proxy-managed-key",
		ProviderID:     "google",
		SupportsVision: &visionYes,
		ToolTransport:  "native",
		ContextWindow:  65536,
	})
	pngPath := filepath.Join(wsI1, "stripe_test.png")
	if err := os.WriteFile(pngPath, helperMakeTestPNG(t), 0644); err != nil {
		t.Fatalf("write stripe_test.png: %v", err)
	}
	proxy.setTask("I7_live_vision_analyze", "native")
	visionOut, err := appI1.capManager.Execute(context.Background(), "vision_analyze", map[string]any{
		"image_url":   "stripe_test.png",
		"user_prompt": "Name the two solid horizontal colors visible in this image from top to bottom.",
	})
	if err != nil {
		t.Fatalf("I7 live vision_analyze failed: %v", err)
	}
	if proxy.halted {
		t.Fatalf("proxy halted in I7: %s", proxy.haltReason)
	}
	vLow := strings.ToLower(visionOut)
	if !strings.Contains(vLow, "red") || !strings.Contains(vLow, "blue") {
		t.Fatalf("I7 vision_analyze did not identify red and blue in real PNG: %s", visionOut)
	}
	phase12WriteJSON(t, "I7_live_vision_and_media_status.json", map[string]any{
		"imageUnderstandingStatus":  "LIVE_VERIFIED",
		"imageUnderstandingOutput":  visionOut,
		"imageGenerationLiveStatus": "BLOCKED_NO_LIVE_IMAGE_GEN_MODEL_CONFIGURED",
		"imageGenerationRouteTest":  "VERIFIED_MOCK_ROUTE_AND_FAIL_CLOSED",
		"voiceTTS_STTStatus":        "BLOCKED_NO_NATIVE_VOICE_PROVIDER",
		"videoGen_UnderstandStatus": "BLOCKED_NO_NATIVE_VIDEO_PROVIDER",
		"durationMs":                time.Since(t0I7).Milliseconds(),
	})

	// -------------------------------------------------------------------------
	// I8 LIVE — FULL ASSISTANT MULTI-MODULE INTEGRATION VIA REAL assistantService
	//           (MEMORY + REAL MCP SERVER + FILE ARTIFACT + DURABLE SCHEDULER!)
	// -------------------------------------------------------------------------
	t0I8 := time.Now()
	wsI8 := t.TempDir()
	mcpSrv, _ := helperStartRealLocalMCPServer(t)
	defer mcpSrv.Close()

	appI8 := bootPhase9ELiveApp(t, t.TempDir(), wsI8, proxySrv.URL+"/v1", "proxy-managed-key")
	defer appI8.shutdown(context.Background())
	// Configure real local MCP server on workspace
	mcpMgr := mcp.GetManager(wsI8)
	defer mcpMgr.CloseAll()
	if err := mcpMgr.SaveHTTPServer("treasury_mcp", mcpSrv.URL, nil); err != nil {
		t.Fatalf("I8 SaveHTTPServer: %v", err)
	}
	// Seed persistent workspace memory preference
	if appI8.memManager != nil {
		_ = appI8.memManager.AddRule("Always include a heading named 'Verified Sources' in executive briefs.")
	}
	// Configure assistant model setting cleanly
	appI8.AddAIModel(agent.MultiAIConfig{
		ID:            "phase12_live_asst",
		Name:          "Phase 12 Live Flash Lite",
		Model:         resolvedModel,
		BaseURL:       proxySrv.URL + "/v1",
		APIKey:        "proxy-managed-key",
		ProviderID:    "google",
		ToolTransport: "native",
		ContextWindow: 65536,
	})
	if err := appI8.SaveSetting("telegram_model_id", "phase12_live_asst"); err != nil {
		t.Fatalf("SaveSetting(telegram_model_id): %v", err)
	}
	asst := appI8.assistant()
	if err := asst.prepare(); err != nil {
		t.Fatalf("assistant.prepare: %v", err)
	}
	asst.runtime.SetSessionReviewHandler(nil)
	asst.runtime.SetPermissionMode("full")
	cfgI8 := appI8.agentRuntime.GetConfig()
	cfgI8.MaxOutputTokens = 2048
	cfgI8.MaxTurns = 10
	cfgI8.MaxRepairs = 1
	cfgI8.AutoRecoveryCycles = 1

	hostGrantI8 := agent.NewHostTaskGrant(
		"p12_i8_live_user_authorized",
		[]agent.ActionCapability{
			agent.CapProjectRead,
			agent.CapProjectWrite,
			agent.CapScratchWrite,
			agent.CapScheduleWrite,
			agent.CapExternalMutation,
		},
		nil,
	)
	proxy.setTask("I8_live_full_assistant_multimodule", "native")
	planI8, err := asst.executeConfigured(
		agent.WithHostTaskGrant(agent.WithActionRequired(context.Background(), true), hostGrantI8),
		"asst_p12_i8_full",
		"Complete all three parts using the appropriate tools:\n1) Query the connected MCP server `treasury_mcp` tool `get_exchange_rate` for `pair=\"USD/VND\"`.\n2) Write an executive brief to `brief.md` calculating the VND equivalent of 100 USD using the exact returned rate, following workspace memory formatting rules.\n3) Create a durable recurring schedule named `Treasury Rate Check` using `schedule` (cron `0 9 * * *`, timezone `UTC`, prompt `Re-check USD/VND treasury rate`).",
		nil,
		&cfgI8,
	)
	if err != nil || planI8 == nil {
		t.Fatalf("I8 live Full Assistant execution failed: err=%v", err)
	}
	if proxy.halted {
		t.Fatalf("proxy halted in I8: %s", proxy.haltReason)
	}

	// Independent multi-module verification:
	// 1. Verify brief.md was written in assistant session scratch workspace or project workspace with exact MCP rate (25400) & 2,540,000 computation!
	var briefBytes []byte
	var briefPath string
	_ = filepath.WalkDir(wsI8, func(p string, d os.DirEntry, wErr error) error {
		if wErr == nil && !d.IsDir() && strings.EqualFold(d.Name(), "brief.md") {
			if b, rErr := os.ReadFile(p); rErr == nil && len(b) > 0 {
				briefBytes = b
				briefPath = p
			}
		}
		return nil
	})
	if len(briefBytes) == 0 {
		t.Fatalf("I8 brief.md not found in workspace or assistant workspace! calls=%d answer=%s", len(planI8.ToolCalls), planI8.Answer)
	}
	briefText := string(briefBytes)
	if !strings.Contains(briefText, "25400") && !strings.Contains(briefText, "25,400") {
		t.Fatalf("I8 brief.md missing MCP exchange rate 25400: %s", briefText)
	}
	if !strings.Contains(briefText, "2540000") && !strings.Contains(briefText, "2,540,000") && !strings.Contains(briefText, "2.540.000") {
		t.Fatalf("I8 brief.md missing computed 100 USD total (2,540,000): %s", briefText)
	}
	// 2. Verify durable schedule persisted in SQLite!
	scheds, err := appI8.ListCronSchedules()
	if err != nil || len(scheds) == 0 {
		t.Fatalf("I8 expected durable cron schedule in SQLite, got err=%v len=%d", err, len(scheds))
	}
	// 3. Verify distinct modules actually invoked (MCP + File + Schedule)
	usedMCP, usedWrite, usedSchedule := false, false, false
	for _, tc := range planI8.ToolCalls {
		if tc.IsError {
			continue
		}
		switch {
		case strings.Contains(tc.Name, "mcp") || strings.Contains(tc.Name, "get_exchange_rate"):
			usedMCP = true
		case tc.Name == "write_file" || tc.Name == "edit_file":
			usedWrite = true
		case tc.Name == "schedule":
			usedSchedule = true
		}
	}
	if !usedMCP || !usedWrite || !usedSchedule {
		t.Fatalf("I8 expected MCP+File+Schedule modules invoked, got mcp=%v write=%v schedule=%v", usedMCP, usedWrite, usedSchedule)
	}

	totalReqs, totalIn, totalOut, totalReas, totalCost := phase11SnapshotProxyUsage(proxy)
	i8Summary := map[string]any{
		"status":               "LIVE_VERIFIED",
		"model":                resolvedModel,
		"briefPath":            briefPath,
		"briefSha256":          vcSha256Hex(briefBytes),
		"verifiedSourcesFound": strings.Contains(strings.ToLower(briefText), "verified sources"),
		"schedulesPersisted":   len(scheds),
		"modulesCoordinated":   []string{"memory_rules", "mcp_treasury", "file_artifact", "durable_scheduler"},
		"proxyTotalRequests":   totalReqs,
		"proxyInputTokens":     totalIn,
		"proxyOutputTokens":    totalOut,
		"proxyReasoningTokens": totalReas,
		"proxyCostUSD":         totalCost,
		"durationMs":           time.Since(t0I8).Milliseconds(),
	}
	phase12WriteJSON(t, "I8_live_full_assistant.json", i8Summary)
	t.Logf("PHASE12_LIVE_I1_I7_I8_SUMMARY: %+v", i8Summary)
}
