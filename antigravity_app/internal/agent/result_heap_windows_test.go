//go:build windows

package agent

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func measuredProcessCPU(t *testing.T) uint64 {
	t.Helper()
	var created, exited, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(windows.CurrentProcess(), &created, &exited, &kernel, &user); err != nil {
		t.Fatal(err)
	}
	units := func(v windows.Filetime) uint64 { return uint64(v.HighDateTime)<<32 | uint64(v.LowDateTime) }
	return 100 * (units(kernel) + units(user))
}

func TestCanonicalResultRetainedHeap(t *testing.T) {
	if os.Getenv("ERTB_MEASURE_RESULT_HEAP") != "1" {
		t.Skip("heap sampling enabled by the performance runner")
	}
	for _, sample := range []struct {
		size    int
		escaped bool
	}{{8, false}, {64 << 10, false}, {1 << 20, false}, {4 << 20, false}, {4 << 20, true}} {
		for _, sealed := range []bool{false, true} {
			t.Run(fmt.Sprintf("bytes=%d/escaped=%t/sealed=%t", sample.size, sample.escaped, sealed), func(t *testing.T) {
				rt, manager, ctx := setupDataflow(t)
				var schema map[string]string
				wire := `{"n":1} `
				if sample.size == 8 && sealed {
					schema = map[string]string{"n": "integer"}
				}
				if sample.size > 8 {
					var escaped string
					if sample.escaped {
						escaped = `\n`
					}
					wire = `{"text":"` + strings.Repeat("x", sample.size-len(`{"text":""}`)-len(escaped)) + escaped + `"}`
					if sealed {
						schema = map[string]string{"text": "string"}
					}
				}
				manager.Register(dataflowTool("read_file", "path", "string", schema, func(context.Context, map[string]any) (string, error) { return wire, nil }))
				call := ToolCall{Name: "read_file", Arguments: map[string]any{"path": "payload.txt"}}
				runtime.GC()
				var before, completed, retained runtime.MemStats
				runtime.ReadMemStats(&before)
				done, peakResult := make(chan struct{}), make(chan uint64)
				go func() {
					tick := time.NewTicker(time.Millisecond)
					defer tick.Stop()
					peak := before.HeapAlloc
					var sample runtime.MemStats
					for {
						select {
						case <-done:
							peakResult <- peak
							return
						case <-tick.C:
							runtime.ReadMemStats(&sample)
							peak = max(peak, sample.HeapAlloc)
						}
					}
				}()
				startCPU := measuredProcessCPU(t)
				start := time.Now()
				p, err := rt.PrepareOperation(ctx, "heap", call, manager)
				var result ToolCall
				var executed bool
				if err == nil {
					result, executed, err = rt.ExecutePrepared(ctx, p)
				}
				wall := time.Since(start)
				cpu := measuredProcessCPU(t) - startCPU
				runtime.ReadMemStats(&completed)
				close(done)
				peak := max(<-peakResult, completed.HeapAlloc)
				runtime.GC()
				runtime.ReadMemStats(&retained)
				runtime.KeepAlive(result)
				runtime.KeepAlive(wire)
				if err != nil || !executed || (result.ResultHandle() != nil) != sealed {
					t.Fatal(executed, err)
				}
				t.Logf("heap_sample wire_bytes=%d escaped=%t sealed=%t wall_ns=%d cpu_ns=%d allocated_bytes=%d allocations=%d sampled_peak_heap_delta=%d retained_heap_delta=%d", len(wire), sample.escaped, sealed, wall.Nanoseconds(), cpu, completed.TotalAlloc-before.TotalAlloc, completed.Mallocs-before.Mallocs, int64(peak)-int64(before.HeapAlloc), int64(retained.HeapAlloc)-int64(before.HeapAlloc))
			})
		}
	}
}
