package agent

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
)

// Same fixture can run unchanged against the pre-fix and post-fix commits.
// The provider returns scripted usage only. These counts do not measure billing.
func TestExecutionClosureComparableCorpus(t *testing.T) {
	var requests, bytesOnWire, fetches, deliveredTokens atomic.Int64
	var peakHeap atomic.Uint64
	sampleHeap := func() {
		var now runtime.MemStats
		runtime.ReadMemStats(&now)
		for peak := peakHeap.Load(); now.HeapAlloc > peak; peak = peakHeap.Load() {
			if peakHeap.CompareAndSwap(peak, now.HeapAlloc) {
				break
			}
		}
	}
	row := map[string]any{
		"name": "Joint conference paper", "url": "https://example.test/p/joint",
		"resource_type": "paper", "published_at": "2026-06-04T15:00:00Z",
		"abstract": strings.Repeat("Detailed replication abstract. ", 5), "metadata": strings.Repeat("raw data ", 100),
	}
	payload, _ := json.Marshal([]map[string]any{
		row,
		{"name": "Paper with the wrong day", "url": "https://example.test/p/old", "resource_type": "paper", "published_at": "2026-06-03T15:00:00Z"},
		{"name": "Wrong type", "url": "https://example.test/p/code", "resource_type": "repository", "published_at": "2026-06-04T16:00:00Z"},
	})
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fetches.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(payload)
	}))
	defer source.Close()
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		bytesOnWire.Add(int64(len(body)))
		n := requests.Add(1)
		sampleHeap()
		w.Header().Set("Content-Type", "text/event-stream")
		const in, out = 1100, 40
		deliveredTokens.Add(in + out)
		if n > 7 {
			_, _ = io.WriteString(w, makeGeminiSSEChunks([]string{"The source supplied one paper matching the requested date."}, nil, in, out))
			return
		}
		_, _ = io.WriteString(w, makeGeminiSSEChunks(nil, map[string]any{
			"id":   fmt.Sprintf("discovery_%d", n),
			"name": "fetch_web_request", "args": map[string]any{"url": fmt.Sprintf("%s/collection?page=%d", source.URL, n)},
		}, in, out))
	}))
	defer provider.Close()
	rt, _ := newAutonomousTestRuntime(t, provider.URL, "gemini-native", "native", "")
	cfg := rt.GetConfig()
	cfg.ERTBCanaryEnabled = false
	cfg.MaxTurns = 8
	runCtx := WithTurnExecutionProposal(context.Background(), TurnExecutionProposal{
		GoalCategory: GoalCategoryExternalResearch, GoalAction: GoalActionNew, Expectation: ExpectationInspectionReport,
		TargetCount: 2, TimeWindow: "2026-06-04", Timezone: "UTC", TimestampField: "published_at", ResourceType: "paper",
		RequiresToolEvidence: true, Capabilities: []ActionCapability{CapProjectRead},
	})
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	sampleHeap()
	start := time.Now()
	plan, err := rt.ExecuteWithSystemAndConfig(runCtx, "asst_closure_comparable", "", "Collect 2 papers published on 2026-06-04", nil, cfg)
	elapsed := time.Since(start)
	sampleHeap()
	runtime.GC()
	runtime.ReadMemStats(&after)
	if plan == nil || plan.GoalLedger == nil || plan.GoalLedger.ActiveGoal == nil {
		t.Fatalf("run returned no measurable goal: %v", err)
	}
	verified := plan.GoalLedger.ActiveGoal.VerifiedCount
	metrics, _ := json.Marshal(map[string]any{
		"task_completed": plan.TaskCompleted, "task_status": plan.TaskStatus, "verified_matching": verified,
		"provider_requests": requests.Load(), "fetch_executions": fetches.Load(), "repeated_fetches": max(0, fetches.Load()-1),
		"wire_request_bytes": bytesOnWire.Load(), "fixture_reported_tokens": deliveredTokens.Load(),
		"elapsed_ms":            float64(elapsed.Microseconds()) / 1000,
		"total_allocated_bytes": after.TotalAlloc - before.TotalAlloc, "allocation_count": after.Mallocs - before.Mallocs,
		"sampled_peak_heap_bytes": peakHeap.Load(), "heap_at_start_bytes": before.HeapAlloc,
		"post_gc_retained_heap_bytes": after.HeapAlloc,
	})
	t.Logf("COMPARABLE_METRICS=%s", metrics)
	if verified != 1 || plan.TaskCompleted {
		t.Fatalf("same workload must retain one verified item and reject completion: %s", plan.Answer)
	}
}
