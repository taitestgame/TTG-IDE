package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ttgide/internal/agent"
)

// The response fixture and oracle are separate. Report wire bytes and process
// allocation as local measurements, with no claims about provider/model use.
func TestPhase15CanonicalRuntimeHoldouts(t *testing.T) {
	for _, fixture := range []struct {
		name, filename, fileContents string
		repair                       bool
	}{
		{"manifest-recovery", "shipments.txt", "dock=Pearl\r\ncargo=ceramic\r\nchannel=91\r\n", true},
		{"large-lookout-note", "lookout.txt", "marker=orion\n" + strings.Repeat("turbine diagnostics and pressure readings\n", 8192), false},
	} {
		for _, arm := range []struct {
			name, transport string
			capsule         bool
		}{
			{"native", "native", false}, {"ertb-direct", "text", false}, {"ertb-direct-capsule", "text", true},
		} {
			t.Run(fixture.name+"/"+arm.name, func(t *testing.T) {
				t.Setenv("TTG_HOST_SECURITY_STATE_ROOT", t.TempDir())
				ws := t.TempDir()
				writeGoFile(t, ws, fixture.filename, fixture.fileContents)
				var requests atomic.Int64
				var requestBytes atomic.Int64
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
					wire, _ := io.ReadAll(req.Body)
					requestBytes.Add(int64(len(wire)))
					number := requests.Add(1)
					msg := map[string]any{"role": "assistant", "content": "The source record was read."}
					finish := "stop"
					if number == 1 || (fixture.repair && number == 2) {
						argument := any(fixture.filename)
						if fixture.repair && number == 1 {
							argument = 91
						}
						args, _ := json.Marshal(map[string]any{"path": argument})
						if arm.transport == "native" {
							msg["content"] = ""
							msg["tool_calls"] = []any{map[string]any{"type": "function", "id": fmt.Sprint("tool_", number), "function": map[string]any{"name": "read_file", "arguments": string(args)}}}
							finish = "tool_calls"
						} else {
							msg["content"] = "!call read_file " + string(args)
						}
					}
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(map[string]any{"id": fmt.Sprint("response_", number), "choices": []any{map[string]any{"index": 0, "finish_reason": finish, "message": msg}}})
				}))
				defer srv.Close()
				app := bootScriptedHardeningApp(t, ws, srv.URL+"/v1", arm.transport, "full")
				defer app.shutdown(context.Background())
				cfg := app.agentRuntime.GetConfig()
				cfg.CompactFailureCapsules = arm.capsule
				cfg.MaxTurns = 4
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				defer cancel()
				ctx = agent.WithHostTaskGrant(ctx, agent.NewHostTaskGrant("phase15-runtime-holdout", []agent.ActionCapability{agent.CapProjectRead}, nil))
				var before, after runtime.MemStats
				runtime.GC()
				runtime.ReadMemStats(&before)
				peak := atomic.Uint64{}
				peak.Store(before.HeapAlloc)
				done, sampling := make(chan struct{}), make(chan struct{})
				go func() {
					defer close(sampling)
					clock := time.NewTicker(5 * time.Millisecond)
					defer clock.Stop()
					var stats runtime.MemStats
					for {
						select {
						case <-done:
							return
						case <-clock.C:
							runtime.ReadMemStats(&stats)
							if stats.HeapAlloc > peak.Load() {
								peak.Store(stats.HeapAlloc)
							}
						}
					}
				}()
				start := time.Now()
				plan, err := app.agentRuntime.ExecuteWithSystemAndConfig(ctx, "phase15_holdout", "Read the requested source using a registered tool.", "Read "+fixture.filename+" and confirm whether it was available.", nil, cfg)
				elapsed := time.Since(start)
				close(done)
				<-sampling
				runtime.ReadMemStats(&after)
				count := 0
				if err != nil || plan == nil {
					t.Fatal(err)
				}
				wantFirstLine := strings.SplitN(strings.ReplaceAll(fixture.fileContents, "\r\n", "\n"), "\n", 2)[0]
				for _, call := range plan.ToolCalls {
					if call.Name == "read_file" && !call.IsError && strings.Contains(call.Result, wantFirstLine) {
						count++
					}
				}
				expected := int64(2)
				if fixture.repair {
					expected++
				}
				if count != 1 || requests.Load() != expected {
					t.Fatalf("execution evidence mismatch: matching reads=%d requests=%d", count, requests.Load())
				}
				t.Logf("request_bytes=%d request_count=%d repair_requests=%d task_evidence_pass=true elapsed_ms=%.3f allocated_bytes=%d allocation_count=%d sampled_process_heap_peak_bytes=%d baseline_heap_bytes=%d", requestBytes.Load(), requests.Load(), expected-2, float64(elapsed)/float64(time.Millisecond), after.TotalAlloc-before.TotalAlloc, after.Mallocs-before.Mallocs, max(peak.Load(), after.HeapAlloc), before.HeapAlloc)
			})
		}
	}
}
