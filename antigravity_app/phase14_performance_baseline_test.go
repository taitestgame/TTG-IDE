package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"ttgide/internal/agent"
	"ttgide/internal/capabilities"
	tfContext "ttgide/internal/context"
)

type latencySummary struct {
	Samples int     `json:"samples"`
	MinMs   float64 `json:"minMs"`
	P50Ms   float64 `json:"p50Ms"`
	P95Ms   float64 `json:"p95Ms"`
	MaxMs   float64 `json:"maxMs"`
	MeanMs  float64 `json:"meanMs"`
}

func summarizeLatencies(durs []time.Duration) latencySummary {
	if len(durs) == 0 {
		return latencySummary{}
	}
	ms := make([]float64, len(durs))
	sum := 0.0
	for i, d := range durs {
		v := float64(d.Nanoseconds()) / 1e6
		ms[i] = v
		sum += v
	}
	sort.Float64s(ms)
	p50Idx := int(float64(len(ms)-1) * 0.50)
	p95Idx := int(float64(len(ms)-1) * 0.95)
	return latencySummary{
		Samples: len(ms),
		MinMs:   ms[0],
		P50Ms:   ms[p50Idx],
		P95Ms:   ms[p95Idx],
		MaxMs:   ms[len(ms)-1],
		MeanMs:  sum / float64(len(ms)),
	}
}

type winProcessMemoryCountersEx struct {
	CB                         uint32
	PageFaultCount             uint32
	PeakWorkingSetSize         uintptr
	WorkingSetSize             uintptr
	QuotaPeakPagedPoolUsage    uintptr
	QuotaPagedPoolUsage        uintptr
	QuotaPeakNonPagedPoolUsage uintptr
	QuotaNonPagedPoolUsage     uintptr
	PagefileUsage              uintptr
	PeakPagefileUsage          uintptr
	PrivateUsage               uintptr
}

func currentProcessOSMemoryBytes() (workingSetBytes uint64, privateBytes uint64) {
	hProc, err := syscall.GetCurrentProcess()
	if err != nil {
		return 0, 0
	}
	psapi := syscall.NewLazyDLL("psapi.dll")
	proc := psapi.NewProc("GetProcessMemoryInfo")
	if proc.Find() != nil {
		return 0, 0
	}
	var pmc winProcessMemoryCountersEx
	pmc.CB = uint32(unsafe.Sizeof(pmc))
	r1, _, _ := proc.Call(uintptr(hProc), uintptr(unsafe.Pointer(&pmc)), uintptr(pmc.CB))
	if r1 == 0 {
		return 0, 0
	}
	return uint64(pmc.WorkingSetSize), uint64(pmc.PrivateUsage)
}

type memSnapshot struct {
	GoHeapAllocBytes      uint64 `json:"goHeapAllocBytes"`
	GoHeapInuseBytes      uint64 `json:"goHeapInuseBytes"`
	GoHeapObjects         uint64 `json:"goHeapObjects"`
	GoTotalAllocBytes     uint64 `json:"goTotalAllocBytes"`
	GoMallocs             uint64 `json:"goMallocs"`
	GoSysBytes            uint64 `json:"goSysBytes"`
	GoNumGC               uint32 `json:"goNumGC"`
	GoGoroutines          int    `json:"goGoroutines"`
	OSProcessWorkingSetB  uint64 `json:"osProcessWorkingSetBytes"`
	OSProcessPrivateBytes uint64 `json:"osProcessPrivateBytes"`
}

func captureMemSnapshot() memSnapshot {
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	wsB, privB := currentProcessOSMemoryBytes()
	return memSnapshot{
		GoHeapAllocBytes:      m.Alloc,
		GoHeapInuseBytes:      m.HeapInuse,
		GoHeapObjects:         m.HeapObjects,
		GoTotalAllocBytes:     m.TotalAlloc,
		GoMallocs:             m.Mallocs,
		GoSysBytes:            m.Sys,
		GoNumGC:               m.NumGC,
		GoGoroutines:          runtime.NumGoroutine(),
		OSProcessWorkingSetB:  wsB,
		OSProcessPrivateBytes: privB,
	}
}

// TestPhase14_PerformanceBaseline_MeasuredMetrics measures actual engine performance
// from a single synchronized runId across startup, Go heap & allocations vs OS process RAM
// (explicitly distinguished from full WebView2 desktop RAM), goroutines, context assembly,
// tool execution overhead, SQLite read/write, verified memory/learning retrieval with real
// retrieved items (>0), Living Codebase indexing, and a 9-turn autonomous task.
func TestPhase14_PerformanceBaseline_MeasuredMetrics(t *testing.T) {
	t.Setenv("TTG_HOST_SECURITY_STATE_ROOT", t.TempDir())
	runID := strings.TrimSpace(os.Getenv("PHASE14_PERF_RUN_ID"))
	if runID == "" {
		runID = "p14_baseline_" + time.Now().UTC().Format("20060102T150405Z")
	}

	ws := t.TempDir()
	dataDir := t.TempDir()

	// Create a realistic 25-file Go workspace for Living Codebase indexing & tool measurements
	writeGoFile(t, ws, "go.mod", "module perf.local/benchws\n\ngo 1.26\n")
	for i := 0; i < 25; i++ {
		src := fmt.Sprintf("package benchws\n\n// Service%02d handles domain task %02d.\nfunc Service%02d(in int) int {\n\treturn helper%02d(in) + %d\n}\n\nfunc helper%02d(v int) int {\n\treturn v * 3\n}\n", i, i, i, i, i, i)
		writeGoFile(t, ws, fmt.Sprintf("svc_%02d.go", i), src)
	}

	var turnCounter atomic.Int32
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := turnCounter.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if n <= 8 {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": fmt.Sprintf("perf_t%d", n), "object": "chat.completion", "model": "mock-p14-perf",
				"choices": []map[string]any{{
					"index": 0, "finish_reason": "tool_calls",
					"message": map[string]any{
						"role": "assistant", "content": "",
						"tool_calls": []map[string]any{
							{"id": fmt.Sprintf("pc_%d", n), "type": "function", "function": map[string]any{
								"name":      "read_file",
								"arguments": fmt.Sprintf(`{"path":"svc_%02d.go"}`, int(n)%25),
							}},
						},
					},
				}},
				"usage": map[string]any{"prompt_tokens": 240 + int(n)*40, "completion_tokens": 45, "total_tokens": 285 + int(n)*40},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "perf_final", "object": "chat.completion", "model": "mock-p14-perf",
			"choices": []map[string]any{{
				"index": 0, "finish_reason": "stop",
				"message": map[string]any{"role": "assistant", "content": "Completed 8-turn inspection across workspace services."},
			}},
			"usage": map[string]any{"prompt_tokens": 620, "completion_tokens": 40, "total_tokens": 660},
		})
	}))
	defer llmSrv.Close()

	// 1. Measure App startup latency & baseline memory/goroutines
	beforeBoot := captureMemSnapshot()
	tBoot := time.Now()
	app := helperBootPhase13App(t, dataDir, ws, llmSrv.URL+"/v1", "mock-key", nil)
	startupLatency := time.Since(tBoot)
	afterBoot := captureMemSnapshot()

	// 2. Measure Context Engine assembly latency (50 iterations)
	if mm := app.contextEngine.GetMemoryManager(); mm != nil {
		_ = mm.AddRule("Always verify workspace changes with independent tests")
		_ = mm.AddRule("Preserve deterministic sorting and bounded token budgets")
	}
	sampleCodeBytes, _ := os.ReadFile(filepath.Join(ws, "svc_00.go"))
	ctxDurs := make([]time.Duration, 0, 50)
	var lastCtxLen int
	for i := 0; i < 50; i++ {
		t0 := time.Now()
		assembled := app.contextEngine.AssembleContext(
			fmt.Sprintf("Inspect Service%02d latency and correctness", i%25),
			"svc_00.go",
			string(sampleCodeBytes),
		)
		ctxDurs = append(ctxDurs, time.Since(t0))
		lastCtxLen = len(assembled)
	}

	// 3. Measure Tool Execution overhead (50 real read_file executions via capabilities.Manager)
	toolCtx := capabilities.WithTaskParent(context.Background(), capabilities.TaskIdentity{SessionID: "p14_perf_tool"})
	toolDurs := make([]time.Duration, 0, 50)
	for i := 0; i < 50; i++ {
		t0 := time.Now()
		out, err := app.capManager.Execute(toolCtx, "read_file", map[string]any{"path": fmt.Sprintf("svc_%02d.go", i%25)})
		toolDurs = append(toolDurs, time.Since(t0))
		if err != nil || !strings.Contains(out, "package benchws") {
			t.Fatalf("read_file failed: err=%v", err)
		}
	}

	// 4. Measure SQLite write & read latency (50 LearningRecords persisted + host-approved so retrieval exercises real verified hits!)
	lm, relLM, err := app.learningManager()
	if err != nil {
		t.Fatalf("learningManager: %v", err)
	}
	sqlWriteDurs := make([]time.Duration, 0, 50)
	savedIDs := make([]string, 0, 50)
	for i := 0; i < 50; i++ {
		t0 := time.Now()
		rec, rErr := lm.RecordObservation(tfContext.LearningProposal{
			Workspace:          ws,
			TaskID:             fmt.Sprintf("perf_lrn_%02d", i),
			SourceKind:         tfContext.LearningSourceHumanLesson,
			Observation:        fmt.Sprintf("Service%02d delegates computation to helper%02d in benchws module (record %02d)", i%25, i%25, i),
			ApplicabilityScope: fmt.Sprintf("benchws/svc_%02d", i%25),
			SourceFingerprint:  "fp_perf_baseline",
		})
		sqlWriteDurs = append(sqlWriteDurs, time.Since(t0))
		if rErr != nil {
			relLM()
			t.Fatalf("RecordObservation(%d): %v", i, rErr)
		}
		// Approve via canonical single-use host review grant so RetrieveForTask genuinely retrieves & scores verified entries!
		grant, gErr := lm.AuthorizeLocalLearningReview(rec.ID, rec.Checksum, "approve")
		if gErr != nil {
			relLM()
			t.Fatalf("AuthorizeLocalLearningReview(%d): %v", i, gErr)
		}
		if _, revErr := lm.ReviewLearning(rec.ID, rec.Checksum, "approve", grant); revErr != nil {
			relLM()
			t.Fatalf("ReviewLearning(%d): %v", i, revErr)
		}
		savedIDs = append(savedIDs, rec.ID)
	}
	relLM()

	db, relDB, err := app.database()
	if err != nil {
		t.Fatal(err)
	}
	store, err := tfContext.NewSQLiteLearningStore(db.Conn())
	if err != nil {
		relDB()
		t.Fatal(err)
	}
	sqlReadDurs := make([]time.Duration, 0, len(savedIDs))
	for _, id := range savedIDs {
		t0 := time.Now()
		_, gErr := store.GetLearning(id)
		sqlReadDurs = append(sqlReadDurs, time.Since(t0))
		if gErr != nil {
			relDB()
			t.Fatalf("GetLearning(%s): %v", id, gErr)
		}
	}
	relDB()

	// 5. Measure Verified Learning / Memory retrieval latency (50 queries with STRICT non-zero retrieval proof!)
	lm2, relLM2, err := app.learningManager()
	if err != nil {
		t.Fatal(err)
	}
	memRetDurs := make([]time.Duration, 0, 50)
	totalRetrieved := 0
	minRetrieved := 1<<31 - 1
	maxRetrieved := 0
	for i := 0; i < 50; i++ {
		t0 := time.Now()
		res, rErr := lm2.RetrieveForTask(ws, fmt.Sprintf("Service%02d helper%02d benchws", i%25, i%25), "fp_perf_baseline", 2048)
		memRetDurs = append(memRetDurs, time.Since(t0))
		if rErr != nil {
			relLM2()
			t.Fatalf("RetrieveForTask(%d): err=%v", i, rErr)
		}
		n := len(res.Items)
		if n == 0 {
			relLM2()
			t.Fatalf("PERFORMANCE_BENCHMARK_INVALID: RetrieveForTask(%d) returned 0 items; memory retrieval must exercise real verified records", i)
		}
		totalRetrieved += n
		if n < minRetrieved {
			minRetrieved = n
		}
		if n > maxRetrieved {
			maxRetrieved = n
		}
	}
	relLM2()

	// 6. Measure Living Codebase indexing latency on the 25-file Go workspace!
	tIdx := time.Now()
	idx, err := app.livingCodebaseForGeneration(app.currentWorkspaceGeneration(), ws)
	if err != nil || idx == nil {
		t.Fatalf("livingCodebaseForGeneration: %v", err)
	}
	_, refErr := idx.Refresh(context.Background(), "p14_perf_refresh", nil)
	livingIndexBuildDur := time.Since(tIdx)
	if refErr != nil {
		t.Fatalf("LivingIndex.Refresh: %v", refErr)
	}
	tQuery := time.Now()
	symRes, symErr := idx.FindSymbol(context.Background(), "Service05", "", 10)
	livingSymbolQueryDur := time.Since(tQuery)
	if symErr != nil || len(symRes.Matches) == 0 {
		t.Fatalf("LivingIndex.FindSymbol: err=%v matches=%d", symErr, len(symRes.Matches))
	}

	// 7. Measure 9-turn long-running autonomous task resource usage & exact provider accounting
	cfg := app.agentRuntime.GetConfig()
	cfg.Model = "mock-p14-perf"
	cfg.MaxTurns = 12
	cfg.MaxOutputTokens = 512
	app.agentRuntime.SetConfig(cfg)

	beforeLong := captureMemSnapshot()
	tLong := time.Now()
	const perfSess = "p14_perf_long_sess"
	plan, err := app.agentRuntime.ExecuteWithSystemAndConfig(
		agent.WithHostTaskGrant(context.Background(), phase13ResearchGrant()),
		perfSess,
		"Performance baseline system prompt",
		"Inspect workspace services across turns",
		nil, cfg,
	)
	longWallDur := time.Since(tLong)
	if err != nil || plan == nil || !plan.TaskCompleted {
		t.Fatalf("long-running baseline task failed: err=%v plan=%+v", err, plan)
	}
	afterWorkload := captureMemSnapshot()
	usageSnap := app.usageAcc.TotalsBySession()[perfSess]

	// 8. Clean shutdown and post-shutdown snapshot
	app.shutdown(context.Background())
	llmSrv.Close()
	for i := 0; i < 4; i++ {
		runtime.GC()
		time.Sleep(40 * time.Millisecond)
	}
	afterShutdown := captureMemSnapshot()

	metrics := map[string]any{
		"runId":         runID,
		"measuredAtUTC": time.Now().UTC().Format(time.RFC3339),
		"goVersion":     runtime.Version(),
		"goos":          runtime.GOOS,
		"goarch":        runtime.GOARCH,
		"numCPU":        runtime.NumCPU(),
		"raceDetector": map[string]any{
			"status": "NOT_RUN",
			"reason": "Host toolchain is go1.27.0 windows/amd64 with CGO_ENABLED=0 and no gcc compiler installed.",
		},
		"memoryMeasurementBoundary": "Distinguishes Go runtime heap (goHeapAllocBytes/goHeapInuseBytes/goTotalAllocBytes/goMallocs) and headless Go test process OS memory (osProcessWorkingSetBytes/osProcessPrivateBytes via Win32 GetProcessMemoryInfo) from full Wails Desktop RAM (which additionally includes WebView2/Chromium renderer processes and is NOT_MEASURED_HEADLESS).",
		"startup": map[string]any{
			"appBootLatencyMs": float64(startupLatency.Nanoseconds()) / 1e6,
		},
		"memoryAndGoroutines": map[string]any{
			"beforeBoot":             beforeBoot,
			"afterBoot":              afterBoot,
			"afterWorkload":          afterWorkload,
			"afterShutdown":          afterShutdown,
			"shutdownGoroutineDelta": afterShutdown.GoGoroutines - beforeBoot.GoGoroutines,
		},
		"contextAssembly": map[string]any{
			"latency":            summarizeLatencies(ctxDurs),
			"lastAssembledBytes": lastCtxLen,
		},
		"toolExecutionOverheadReadFile": summarizeLatencies(toolDurs),
		"sqlitePerformance": map[string]any{
			"learningWrite": summarizeLatencies(sqlWriteDurs),
			"learningRead":  summarizeLatencies(sqlReadDurs),
		},
		"memoryLearningRetrieval": map[string]any{
			"seededApprovedRecords": len(savedIDs),
			"queriesExecuted":       50,
			"minRetrievedPerQuery":  minRetrieved,
			"maxRetrievedPerQuery":  maxRetrieved,
			"meanRetrievedPerQuery": float64(totalRetrieved) / 50.0,
			"totalRetrievedItems":   totalRetrieved,
			"latency":               summarizeLatencies(memRetDurs),
		},
		"livingCodebase": map[string]any{
			"workspaceGoFiles": 25,
			"indexBuildMs":     float64(livingIndexBuildDur.Nanoseconds()) / 1e6,
			"symbolQueryMs":    float64(livingSymbolQueryDur.Nanoseconds()) / 1e6,
			"symbolMatches":    len(symRes.Matches),
		},
		"longRunningTask": map[string]any{
			"turnsExecuted":        len(plan.ToolCalls) + 1,
			"toolCallsExecuted":    len(plan.ToolCalls),
			"wallClockMs":          float64(longWallDur.Nanoseconds()) / 1e6,
			"goHeapDeltaBytes":     int64(afterWorkload.GoHeapAllocBytes) - int64(beforeLong.GoHeapAllocBytes),
			"goTotalAllocDeltaB":   int64(afterWorkload.GoTotalAllocBytes) - int64(beforeLong.GoTotalAllocBytes),
			"goMallocsDelta":       int64(afterWorkload.GoMallocs) - int64(beforeLong.GoMallocs),
			"osWorkingSetDeltaB":   int64(afterWorkload.OSProcessWorkingSetB) - int64(beforeLong.OSProcessWorkingSetB),
			"providerRequests":     usageSnap.Requests,
			"providerInputTokens":  usageSnap.InputTokens,
			"providerOutputTokens": usageSnap.OutputTokens,
			"providerTotalTokens":  usageSnap.TotalTokens,
			"providerMode":         "DETERMINISTIC_LOCAL_OPENAI_SERVER",
		},
	}

	b, _ := json.MarshalIndent(metrics, "", "  ")
	t.Logf("PHASE14_PERF_RUN_ID=%s\nPHASE14_PERFORMANCE_BASELINE:\n%s", runID, string(b))
	if expDir := strings.TrimSpace(os.Getenv("PHASE14_EXPORT_DIR")); expDir != "" {
		_ = os.MkdirAll(expDir, 0755)
		if err := os.WriteFile(filepath.Join(expDir, "PHASE_14_PERFORMANCE_BASELINE.json"), append(b, '\n'), 0644); err != nil {
			t.Fatalf("write PHASE_14_PERFORMANCE_BASELINE.json: %v", err)
		}
	}
}
