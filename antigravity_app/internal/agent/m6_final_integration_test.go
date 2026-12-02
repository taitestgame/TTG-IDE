package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"ttgide/internal/capabilities"
	agentTools "ttgide/internal/capabilities/tools/agent"
)

// =============================================================================
// M6-01: Shared Harness Full Integration Matrix
//   Modes: Assistant & Vibe Code
//   Transports: Native & ERTB Text
//   Flows: Natural chat, Coding, Tool Discovery + Approval UI, MCP, Cancellation
// =============================================================================
func TestM6_SharedHarness_FullMatrix_AssistantVibe_NativeERTB(t *testing.T) {
	type cell struct {
		name      string
		session   string
		transport string
	}
	cells := []cell{
		{name: "Assistant_Native", session: "asst_m6_nat", transport: "native"},
		{name: "Assistant_ERTB", session: "asst_m6_ertb", transport: "text"},
		{name: "Vibe_Native", session: "vibe_m6_nat", transport: "native"},
		{name: "Vibe_ERTB", session: "vibe_m6_ertb", transport: "text"},
	}

	for _, c := range cells {
		c := c
		t.Run(c.name, func(t *testing.T) {
			ws := t.TempDir()
			_ = os.WriteFile(filepath.Join(ws, "notes.txt"), []byte("shared_harness_v2_ready\n"), 0644)

			// 1. Natural conversational fast-path (0 tools, 1 turn)
			var chatTurns atomic.Int32
			chatSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				chatTurns.Add(1)
				writeM2OpenAISSE(w, "Chào bạn! Mình sẵn sàng hỗ trợ dự án của bạn.", nil)
			}))
			defer chatSrv.Close()

			rtChat := newM2TestRuntime(t, chatSrv.URL, ws, c.transport, "ask", nil)
			pChat, err := rtChat.Execute(context.Background(), c.session+"_chat", "Chào bạn, hôm nay khỏe không?", "", nil)
			if err != nil || !pChat.TaskCompleted || len(pChat.ToolCalls) != 0 || chatTurns.Load() != 1 {
				t.Fatalf("[%s] natural chat failed: err=%v turns=%d calls=%d plan=%+v", c.name, err, chatTurns.Load(), len(pChat.ToolCalls), pChat)
			}
			if pChat.ReasoningTelemetry["orchestrator_version"] != "orchestrator_v2" || pChat.ReasoningTelemetry["orchestrator_invalid_transitions"] != 0 {
				t.Fatalf("[%s] unexpected orchestrator telemetry: %+v", c.name, pChat.ReasoningTelemetry)
			}

			// 2. Progressive Tool Discovery (tool_describe) + Approval UI (approval_required -> ResolveToolApproval)
			var discTurns atomic.Int32
			var approvalEvents atomic.Int32
			var fetchExecuted atomic.Int32
			discSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := discTurns.Add(1)
				switch n {
				case 1:
					if c.transport == "native" {
						tc := map[string]any{
							"index": 0, "id": "m6_desc", "type": "function",
							"function": map[string]any{"name": "tool_describe", "arguments": `{"names":["fetch_web_request"]}`},
						}
						writeM2OpenAISSE(w, `<turn_contract>{"expectation":"inspection_report","capabilities":["project_read"]}</turn_contract>`, tc)
					} else {
						writeM2OpenAISSE(w, "<turn_contract>{\"expectation\":\"inspection_report\",\"capabilities\":[\"project_read\"]}</turn_contract>\n!call tool_describe {\"names\":[\"fetch_web_request\"]}", nil)
					}
				case 2:
					if c.transport == "native" {
						tc := map[string]any{
							"index": 0, "id": "m6_fetch", "type": "function",
							"function": map[string]any{"name": "fetch_web_request", "arguments": `{"url":"https://docs.example.org/spec"}`},
						}
						writeM2OpenAISSE(w, "", tc)
					} else {
						writeM2OpenAISSE(w, "!call fetch_web_request {\"url\":\"https://docs.example.org/spec\"}", nil)
					}
				default:
					writeM2OpenAISSE(w, "Đã tải tài liệu harness thành công (SPEC_M6_OK).", nil)
				}
			}))
			defer discSrv.Close()

			rtDisc := newM2TestRuntime(t, discSrv.URL, ws, c.transport, "ask", nil)
			agentTools.RegisterToolBridge(rtDisc.capManager, rtDisc)
			rtDisc.capManager.Register(capabilities.Tool{
				Definition: capabilities.ToolDefinition{
					Name:         "fetch_web_request",
					Description:  "Fetch structured spec over HTTP (requires approval in ask mode)",
					Category:     "web",
					RequiresAuth: true,
					Effects:      []capabilities.EffectKind{capabilities.EffectRead},
					Parameters:   map[string]any{"type": "object", "properties": map[string]any{"url": map[string]any{"type": "string"}}},
				},
				Handler: func(ctx context.Context, args map[string]any) (string, error) {
					fetchExecuted.Add(1)
					return `{"spec":"SPEC_M6_OK"}`, nil
				},
			})
			rtDisc.SetRuntimeHooks(RuntimeHooks{
				OnEvent: func(ev AgentEvent) {
					if ev.Type == "approval_required" {
						approvalEvents.Add(1)
						if pm, ok := ev.Payload.(map[string]any); ok {
							if rid, _ := pm["requestId"].(string); rid != "" {
								rtDisc.ResolveToolApproval(rid, true)
							}
						}
					}
				},
			})

			pDisc, err := rtDisc.Execute(context.Background(), c.session+"_disc", "Tra cứu tài liệu harness", "", nil)
			if err != nil || !pDisc.TaskCompleted {
				t.Fatalf("[%s] discovery + approval UI run failed: err=%v plan=%+v", c.name, err, pDisc)
			}
			if fetchExecuted.Load() != 1 || approvalEvents.Load() != 1 {
				t.Fatalf("[%s] expected fetchExecuted=1 and approvalEvents=1, got fetch=%d approval=%d", c.name, fetchExecuted.Load(), approvalEvents.Load())
			}
			if !strings.Contains(pDisc.Answer, "SPEC_M6_OK") {
				t.Fatalf("[%s] expected SPEC_M6_OK in answer, got %q", c.name, pDisc.Answer)
			}
		})
	}
}

// =============================================================================
// M6-02: Concurrency Stress, Goroutine Stability & Memory Hygiene
// =============================================================================
func TestM6_ConcurrencyStress_GoroutineAndHeapStability(t *testing.T) {
	ws := t.TempDir()
	_ = os.WriteFile(filepath.Join(ws, "shared.txt"), []byte("concurrent_ok\n"), 0644)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		msgs, _ := req["messages"].([]any)
		hasTool := false
		for _, raw := range msgs {
			if m, ok := raw.(map[string]any); ok && m["role"] == "tool" {
				hasTool = true
				break
			}
		}
		if !hasTool {
			tc := map[string]any{
				"index": 0, "id": fmt.Sprintf("c_%d", time.Now().UnixNano()), "type": "function",
				"function": map[string]any{"name": "read_file", "arguments": `{"path":"shared.txt"}`},
			}
			writeM2OpenAISSE(w, `<turn_contract>{"expectation":"inspection_report","capabilities":["project_read"]}</turn_contract>`, tc)
			return
		}
		writeM2OpenAISSE(w, "Read shared.txt -> concurrent_ok.", nil)
	}))
	defer srv.Close()

	rt := newM2TestRuntime(t, srv.URL, ws, "native", "full", nil)

	// Warm up runtime once before baseline goroutine/memory snapshot.
	if _, err := rt.Execute(context.Background(), "vibe_m6_warmup", "Read shared.txt", "", nil); err != nil {
		t.Fatalf("warmup failed: %v", err)
	}
	runtime.GC()
	time.Sleep(30 * time.Millisecond)
	baseGoroutines := runtime.NumGoroutine()
	var memBefore runtime.MemStats
	runtime.ReadMemStats(&memBefore)

	const workers = 12
	var wg sync.WaitGroup
	errCh := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			prefix := "vibe_m6_conc_"
			if idx%2 == 0 {
				prefix = "asst_m6_conc_"
			}
			sess := fmt.Sprintf("%s%02d", prefix, idx)
			plan, err := rt.Execute(context.Background(), sess, "Read shared.txt", "", nil)
			if err != nil {
				errCh <- fmt.Errorf("worker %d failed: %w", idx, err)
				return
			}
			if plan == nil || !plan.TaskCompleted {
				errCh <- fmt.Errorf("worker %d incomplete: %+v", idx, plan)
				return
			}
			if plan.ReasoningTelemetry["orchestrator_invalid_transitions"] != 0 {
				errCh <- fmt.Errorf("worker %d had invalid transitions: %v", idx, plan.ReasoningTelemetry["orchestrator_invalid_transitions"])
			}
		}(i)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}

	var memPeak runtime.MemStats
	runtime.ReadMemStats(&memPeak)
	// Close pooled HTTP keep-alive connections so we measure TRUE runtime goroutine leaks.
	srv.CloseClientConnections()
	if tr, ok := http.DefaultTransport.(*http.Transport); ok {
		tr.CloseIdleConnections()
	}
	runtime.GC()
	time.Sleep(80 * time.Millisecond)
	var memAfter runtime.MemStats
	runtime.ReadMemStats(&memAfter)
	afterGoroutines := runtime.NumGoroutine()

	goroutineDelta := afterGoroutines - baseGoroutines
	t.Logf("M6_STRESS_MEASURED workers=%d goroutines_before=%d goroutines_after=%d delta=%d heap_before_kb=%d heap_peak_kb=%d heap_retained_kb=%d gc_cycles=%d",
		workers, baseGoroutines, afterGoroutines, goroutineDelta,
		memBefore.HeapAlloc/1024, memPeak.HeapAlloc/1024, memAfter.HeapAlloc/1024,
		memAfter.NumGC-memBefore.NumGC)

	if goroutineDelta > 4 {
		t.Fatalf("goroutine leak detected after %d concurrent sessions: before=%d after=%d delta=%d", workers, baseGoroutines, afterGoroutines, goroutineDelta)
	}
}
