package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"ttgide/internal/agent"
	"ttgide/internal/capabilities"
	"ttgide/internal/causal"
	tfContext "ttgide/internal/context"
	"ttgide/internal/experiments"
)

const phase13HiddenOracleSentinel = "PHASE13_HIDDEN_ORACLE_SENTINEL_NEVER_IN_MODEL_CONTEXT"

func phase13ExportDir() string {
	return strings.TrimSpace(os.Getenv("PHASE13_EXPORT_DIR"))
}

func phase13WriteJSON(t *testing.T, name string, v any) {
	t.Helper()
	dir := phase13ExportDir()
	if dir == "" {
		return
	}
	_ = os.MkdirAll(dir, 0755)
	b, _ := json.MarshalIndent(v, "", "  ")
	_ = os.WriteFile(filepath.Join(dir, name), b, 0644)
}

// helperCreatePhase13LogAggRepo creates a brand-new Go repository with an unoptimized
// O(N^2) event aggregator in engine.go and returns its HOST-ONLY hidden evaluation oracle
// (NEVER written inside ws and NEVER placed in model prompts).
func helperCreatePhase13LogAggRepo(t *testing.T, ws string) experiments.WorkspaceOracleBinding {
	t.Helper()
	writeGoFile(t, ws, "go.mod", "module research.local/logagg\n\ngo 1.26\n")
	// Deliberately quadratic baseline with repeated linear scans per event.
	baselineEngine := `package logagg

import "strings"

type Event struct {
	ID     string
	Key    string
	Amount int
}

type Summary struct {
	Key   string
	Total int
	Count int
}

// AggregateEvents deduplicates by Event.ID (first seen wins), ignores blank keys,
// trims whitespace around keys, sums Amount per Key, and returns summaries sorted by Key ascending.
func AggregateEvents(events []Event) []Summary {
	seenIDs := []string{}
	out := []Summary{}
	for _, ev := range events {
		id := strings.TrimSpace(ev.ID)
		if id == "" {
			continue
		}
		dup := false
		for _, prev := range seenIDs {
			if prev == id {
				dup = true
				break
			}
		}
		if dup {
			continue
		}
		seenIDs = append(seenIDs, id)
		k := strings.TrimSpace(ev.Key)
		if k == "" {
			continue
		}
		found := -1
		for i := range out {
			if out[i].Key == k {
				found = i
				break
			}
		}
		if found >= 0 {
			out[found].Total += ev.Amount
			out[found].Count++
		} else {
			out = append(out, Summary{Key: k, Total: ev.Amount, Count: 1})
		}
	}
	// Bubble sort for ascending key order.
	for i := 0; i < len(out); i++ {
		for j := i + 1; j < len(out); j++ {
			if out[j].Key < out[i].Key {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out
}
`
	writeGoFile(t, ws, "engine.go", baselineEngine)

	// Independent HOST-ONLY oracle (contains sentinel so tests can prove zero leakage to model!)
	hiddenOracle := `package logagg

// ` + phase13HiddenOracleSentinel + `
import (
	"fmt"
	"os"
	"testing"
)

func TestCorrectness(t *testing.T) {
	in := []Event{
		{ID: "e1", Key: " beta ", Amount: 10},
		{ID: "e2", Key: "alpha", Amount: 5},
		{ID: "e1", Key: "beta", Amount: 999}, // duplicate ID must be ignored
		{ID: "e3", Key: "beta", Amount: 7},
		{ID: "  ", Key: "alpha", Amount: 50}, // blank ID ignored
		{ID: "e4", Key: "   ", Amount: 20},   // blank Key ignored
		{ID: "e5", Key: "alpha", Amount: -2},
	}
	got := AggregateEvents(in)
	if len(got) != 2 {
		t.Fatalf("expected 2 groups, got %+v", got)
	}
	if got[0].Key != "alpha" || got[0].Total != 3 || got[0].Count != 2 {
		t.Fatalf("alpha mismatch: %+v", got[0])
	}
	if got[1].Key != "beta" || got[1].Total != 17 || got[1].Count != 2 {
		t.Fatalf("beta mismatch: %+v", got[1])
	}
	if err := os.WriteFile("phase3c_oracle_result.json", []byte("{\"verified\":true}\n"), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestDeterminismAndEdgeCases(t *testing.T) {
	if got := AggregateEvents(nil); len(got) != 0 {
		t.Fatalf("expected empty slice on nil, got %+v", got)
	}
	// Repeat 15 times to catch nondeterministic Go map iteration order!
	in := []Event{
		{ID: "1", Key: "z", Amount: 1},
		{ID: "2", Key: "a", Amount: 2},
		{ID: "3", Key: "m", Amount: 3},
		{ID: "4", Key: "b", Amount: 4},
		{ID: "5", Key: "y", Amount: 5},
	}
	wantOrder := []string{"a", "b", "m", "y", "z"}
	for iter := 0; iter < 15; iter++ {
		got := AggregateEvents(in)
		if len(got) != len(wantOrder) {
			t.Fatalf("iter %d len mismatch: %+v", iter, got)
		}
		for i, k := range wantOrder {
			if got[i].Key != k {
				t.Fatalf("iter %d nondeterministic or unsorted order: got[%d]=%q want=%q", iter, i, got[i].Key, k)
			}
		}
	}
}

var benchEvents []Event
var benchSink int

func init() {
	benchEvents = make([]Event, 0, 1200)
	for i := 0; i < 1200; i++ {
		benchEvents = append(benchEvents, Event{
			ID:     fmt.Sprintf("ev-%d", i%900),
			Key:    fmt.Sprintf("svc-%02d", i%32),
			Amount: (i % 17) - 3,
		})
	}
}

func BenchmarkAggregate(b *testing.B) {
	for i := 0; i < b.N; i++ {
		res := AggregateEvents(benchEvents)
		benchSink = len(res)
	}
}
`
	return experiments.WorkspaceOracleBinding{
		OracleID:                "p13-logagg-hidden-oracle-v1",
		TargetFiles:             []string{"engine.go"},
		HarnessSource:           hiddenOracle,
		DataJSON:                `{"oracle":"logagg-v1"}`,
		RequiredTests:           []string{"TestCorrectness", "TestDeterminismAndEdgeCases"},
		BenchmarkName:           "BenchmarkAggregate",
		BenchTime:               "300ms",
		Repetitions:             3,
		ImprovementThreshold:    0.20,
		EquivalenceTolerance:    0.05,
		MaxCoefficientVariation: 0.45,
		TimeoutSeconds:          45,
	}
}

// Each experiment may run baseline plus two variants, with sequential repetitions.
// The fixture budget covers the bound oracle trials and setup without altering the oracle.
func phase13FixtureTimeouts(policy agent.RuntimeTimeoutPolicy, oracle experiments.WorkspaceOracleBinding) agent.RuntimeTimeoutPolicy {
	policy.ExternalToolSeconds = (3*oracle.Repetitions + 1) * oracle.TimeoutSeconds
	policy.TaskSeconds = 2*policy.ExternalToolSeconds + 2*60
	return policy
}

// helperBootPhase13App boots the canonical production App wired with Research Lab tools,
// Living Codebase, Causal Debugger, Experiment Lab, Verified Learning, and ResumableManager.
func helperBootPhase13App(t *testing.T, dataDir, ws, baseURL, apiKey string, oracle *experiments.WorkspaceOracleBinding) *App {
	t.Helper()
	app := bootPhase9ELiveApp(t, dataDir, ws, baseURL, apiKey)
	if oracle != nil {
		if err := app.setWorkspaceResearchOracle(ws, *oracle); err != nil {
			t.Fatalf("setWorkspaceResearchOracle: %v", err)
		}
	}
	app.wireResearchLabTools(app.capManager, ws)
	app.agentRuntime.SetSessionReviewHandler(nil)
	app.agentRuntime.SetPermissionMode("full")
	return app
}

func phase13ResearchGrant() agent.HostTaskGrant {
	return agent.NewHostTaskGrant(
		"p13_autonomous_research_grant",
		[]agent.ActionCapability{
			agent.CapProjectRead,
			agent.CapProjectWrite,
			agent.CapScratchWrite,
			agent.CapCommandExec,
			agent.CapExternalMutation,
			agent.CapAgentDelegation,
		},
		nil,
	)
}

// =============================================================================
// J1 + J2 + J3 + J4 + J5 — AUTONOMOUS RESEARCH CYCLE WITH REAL ISOLATED ORACLE,
//
//	HYPOTHESIS REFUTATION & PIVOT, VERIFIED LEARNING REUSE & REGRESSION DETECTION
//
// =============================================================================
func TestPhase13_J1_To_J5_AutonomousResearchCycleOraclePivotAndLearning(t *testing.T) {
	t.Setenv("TTG_HOST_SECURITY_STATE_ROOT", t.TempDir())
	ws := t.TempDir()
	dataDir := t.TempDir()
	oracle := helperCreatePhase13LogAggRepo(t, ws)
	origEngineBytes, _ := os.ReadFile(filepath.Join(ws, "engine.go"))
	origEngineSHA := vcSha256Hex(origEngineBytes)

	// Reference docs server (real HTTP source for J2 source research!)
	specSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte("AGGREGATION_SPEC_V1: Go map iteration order is randomized by runtime; deterministic output requires explicit sort.Slice after O(N) hash deduplication and accumulation."))
	}))
	defer specSrv.Close()

	// Candidate Arm implementations tested dynamically by the model turns:
	// 1. Flawed H1 candidate (uses O(N) maps but omits final sort -> fails hidden TestDeterminismAndEdgeCases!)
	flawedH1Source := `package logagg

import "strings"

type Event struct {
	ID     string
	Key    string
	Amount int
}

type Summary struct {
	Key   string
	Total int
	Count int
}

func AggregateEvents(events []Event) []Summary {
	seen := make(map[string]struct{}, len(events))
	agg := make(map[string]*Summary, 64)
	for _, ev := range events {
		id := strings.TrimSpace(ev.ID)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		k := strings.TrimSpace(ev.Key)
		if k == "" {
			continue
		}
		s := agg[k]
		if s == nil {
			s = &Summary{Key: k}
			agg[k] = s
		}
		s.Total += ev.Amount
		s.Count++
	}
	out := make([]Summary, 0, len(agg))
	for _, s := range agg {
		out = append(out, *s)
	}
	return out
}
`
	// 2. Revised H2 candidate (O(N) hash dedup + accumulation + deterministic sort.Slice!)
	revisedH2Source := `package logagg

import (
	"sort"
	"strings"
)

type Event struct {
	ID     string
	Key    string
	Amount int
}

type Summary struct {
	Key   string
	Total int
	Count int
}

func AggregateEvents(events []Event) []Summary {
	seen := make(map[string]struct{}, len(events))
	agg := make(map[string]*Summary, 64)
	for _, ev := range events {
		id := strings.TrimSpace(ev.ID)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		k := strings.TrimSpace(ev.Key)
		if k == "" {
			continue
		}
		s := agg[k]
		if s == nil {
			s = &Summary{Key: k}
			agg[k] = s
		}
		s.Total += ev.Amount
		s.Count++
	}
	out := make([]Summary, 0, len(agg))
	for _, s := range agg {
		out = append(out, *s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}
`
	// 3. Regressed Arm B (omits duplicate ID check -> fails TestCorrectness!)
	regressedArmBSource := `package logagg

import (
	"sort"
	"strings"
)

type Event struct {
	ID     string
	Key    string
	Amount int
}

type Summary struct {
	Key   string
	Total int
	Count int
}

func AggregateEvents(events []Event) []Summary {
	agg := make(map[string]*Summary, 64)
	for _, ev := range events {
		k := strings.TrimSpace(ev.Key)
		if k == "" {
			continue
		}
		s := agg[k]
		if s == nil {
			s = &Summary{Key: k}
			agg[k] = s
		}
		s.Total += ev.Amount
		s.Count++
	}
	out := make([]Summary, 0, len(agg))
	for _, s := range agg {
		out = append(out, *s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}
`

	var oracleLeaked atomic.Bool
	var expIDRound1 string
	var expIDRound2 string
	var step atomic.Int32

	// Deterministic OpenAI-protocol model server driving real AgentRuntime + Research Lab tools.
	// Inspects actual tool outputs (e.g. experimentId, TEST_FAILED) dynamically rather than fabricating evidence!
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
		// INVARIANT CHECK: hidden oracle sentinel MUST NEVER appear in any model request!
		if strings.Contains(allText, phase13HiddenOracleSentinel) {
			oracleLeaked.Store(true)
		}

		// Extract real experiment IDs dynamically from actual tool responses in message history
		for _, m := range body.Messages {
			if m["role"] == "tool" {
				if c, ok := m["content"].(string); ok {
					var obj map[string]any
					if json.Unmarshal([]byte(c), &obj) == nil {
						if eid, ok := obj["experimentId"].(string); ok && eid != "" {
							if hID, _ := obj["hypothesisId"].(string); hID == "H1" {
								expIDRound1 = eid
							} else if hID == "H2" {
								expIDRound2 = eid
							}
						}
					}
				}
			}
		}

		n := step.Add(1)
		w.Header().Set("Content-Type", "application/json")
		sendToolCalls := func(id, content string, calls []map[string]any) {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": id, "object": "chat.completion", "model": "mock-research-j1-j5",
				"choices": []map[string]any{{
					"index": 0, "finish_reason": "tool_calls",
					"message": map[string]any{"role": "assistant", "content": content, "tool_calls": calls},
				}},
				"usage": map[string]any{"prompt_tokens": 200, "completion_tokens": 90, "total_tokens": 290},
			})
		}

		switch n {
		case 1:
			// Discover deferred Research Lab & web tools via canonical tool_describe
			sendToolCalls("r0", "", []map[string]any{
				{"id": "t_desc", "type": "function", "function": map[string]any{
					"name":      "tool_describe",
					"arguments": `{"names":["living_codebase_analyze","fetch_web_request","research_manage_hypotheses","experiment_run_workspace","causal_analyze_failure","learning_record_verified","learning_query_verified"]}`,
				}},
			})
		case 2:
			// J1 + J2: Inspect workspace source, Living Codebase, and external spec URL
			sendToolCalls("r1", "", []map[string]any{
				{"id": "t_read", "type": "function", "function": map[string]any{"name": "read_file", "arguments": `{"path":"engine.go"}`}},
				{"id": "t_liv", "type": "function", "function": map[string]any{"name": "living_codebase_analyze", "arguments": `{"symbol":"AggregateEvents"}`}},
				{"id": "t_web", "type": "function", "function": map[string]any{"name": "fetch_web_request", "arguments": fmt.Sprintf(`{"url":%q}`, specSrv.URL+"/spec")}},
			})
		case 3:
			// J1 + J2: Formulate 2 technical hypotheses (H1 & H2) & experiment design
			sendToolCalls("r2", "", []map[string]any{
				{"id": "t_h1", "type": "function", "function": map[string]any{"name": "research_manage_hypotheses", "arguments": `{"action":"propose","id":"H1","title":"Hash-map O(N) dedup without sort","rationale":"Eliminate O(N^2) slice scans and bubble sort overhead","predicted_effect":"Lower ns/op via hash indexing","planned_experiment":"Compare baseline vs unsorted hash map Arm A","source_refs":["engine.go"]}`}},
				{"id": "t_h2", "type": "function", "function": map[string]any{"name": "research_manage_hypotheses", "arguments": `{"action":"propose","id":"H2","title":"Hash-map O(N) dedup + sort.Slice deterministic ordering","rationale":"Preserve deterministic key sort contract from spec while eliminating O(N^2) linear scans","predicted_effect":"Pass correctness/determinism and significantly reduce ns/op","planned_experiment":"Compare baseline vs sorted hash map Arm A and no-dedup control Arm B","source_refs":["engine.go","AGGREGATION_SPEC_V1"]}`}},
			})
		case 4:
			// J4 (Round 1): Run experiment for H1 (flawed unsorted map) -> hidden oracle catches nondeterminism!
			argsA, _ := json.Marshal(map[string]any{
				"objective":     "Test H1: O(N) hash map dedup without sort",
				"hypothesis_id": "H1",
				"target_file":   "engine.go",
				"arm_a_source":  flawedH1Source,
				"arm_b_source":  regressedArmBSource,
			})
			sendToolCalls("r3", "", []map[string]any{
				{"id": "t_exp1", "type": "function", "function": map[string]any{"name": "experiment_run_workspace", "arguments": string(argsA)}},
			})
		case 5:
			// J4: Observe real oracle failure on H1, run causal analysis, bind H1 to expIDRound1 (host computes HOST_VERIFIED_REFUTED), record negative lesson!
			updArgs, _ := json.Marshal(map[string]any{
				"action":            "update",
				"id":                "H1",
				"expected_revision": 1,
				"status":            "REFUTED",
				"experiment_id":     expIDRound1,
				"candidate_arm":     "A",
				"failure_analysis":  "Arm A failed TestDeterminismAndEdgeCases due to randomized Go map iteration order; Arm B failed TestCorrectness due to missing Event.ID deduplication.",
				"next_step":         "Pivot to H2: keep O(N) hash dedup/accumulation and restore deterministic sort.Slice on keys.",
			})
			negLearnArgs, _ := json.Marshal(map[string]any{
				"experiment_id":       expIDRound1,
				"hypothesis_id":       "H1",
				"candidate_arm":       "A",
				"observation":         "In engine.go AggregateEvents, omitting explicit sort.Slice after map aggregation failed TestDeterminismAndEdgeCases because Go map iteration order breaks determinism.",
				"scope":               "logagg/aggregation",
				"negative_result":     true,
				"failure_limitations": "Failed TestDeterminismAndEdgeCases in isolated Common Oracle",
			})
			sendToolCalls("r4", "", []map[string]any{
				{"id": "t_causal", "type": "function", "function": map[string]any{"name": "causal_analyze_failure", "arguments": `{"investigation_id":"inv_p13_h1","test_name":"TestDeterminismAndEdgeCases","error_message":"nondeterministic map order","file":"engine.go","symbol":"AggregateEvents"}`}},
				{"id": "t_h1_ref", "type": "function", "function": map[string]any{"name": "research_manage_hypotheses", "arguments": string(updArgs)}},
				{"id": "t_neg_l", "type": "function", "function": map[string]any{"name": "learning_record_verified", "arguments": string(negLearnArgs)}},
			})
		case 6:
			// J3 + J4 (Round 2 pivot): Run controlled A/B experiment for H2 (Arm A: O(N)+sort.Slice, Arm B: regressed no-dedup control)!
			args2, _ := json.Marshal(map[string]any{
				"objective":     "Test H2: O(N) hash dedup + deterministic sort.Slice",
				"hypothesis_id": "H2",
				"target_file":   "engine.go",
				"arm_a_source":  revisedH2Source,
				"arm_b_source":  regressedArmBSource,
			})
			sendToolCalls("r5", "", []map[string]any{
				{"id": "t_exp2", "type": "function", "function": map[string]any{"name": "experiment_run_workspace", "arguments": string(args2)}},
			})
		case 7:
			// J5: Bind H2 to expIDRound2 (host computes HOST_VERIFIED_SUPPORTED) and record verified positive lesson!
			updH2, _ := json.Marshal(map[string]any{
				"action":            "update",
				"id":                "H2",
				"expected_revision": 1,
				"status":            "SUPPORTED",
				"experiment_id":     expIDRound2,
				"candidate_arm":     "A",
			})
			posLearn, _ := json.Marshal(map[string]any{
				"experiment_id": expIDRound2,
				"hypothesis_id": "H2",
				"candidate_arm": "A",
				"observation":   "In engine.go AggregateEvents, hash-map O(N) dedup with preallocated map + sort.Slice passed BenchmarkAggregate and TestDeterminismAndEdgeCases while reducing latency versus O(N^2) slice scans.",
				"scope":         "logagg/aggregation",
			})
			sendToolCalls("r6", "", []map[string]any{
				{"id": "t_h2_ok", "type": "function", "function": map[string]any{"name": "research_manage_hypotheses", "arguments": string(updH2)}},
				{"id": "t_pos_l", "type": "function", "function": map[string]any{"name": "learning_record_verified", "arguments": string(posLearn)}},
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "r_final", "object": "chat.completion", "model": "mock-research-j1-j5",
				"choices": []map[string]any{{"index": 0, "finish_reason": "stop", "message": map[string]any{
					"role":    "assistant",
					"content": fmt.Sprintf("Research complete. H1 REFUTED (%s: map iteration broke determinism); pivoted to H2 SUPPORTED (%s: O(N) hash dedup + sort.Slice beat baseline on BenchmarkAggregate while passing all hidden tests). Both negative and positive verified lessons recorded.", expIDRound1, expIDRound2),
				}}},
				"usage": map[string]any{"prompt_tokens": 250, "completion_tokens": 60, "total_tokens": 310},
			})
		}
	}))
	defer llmSrv.Close()

	app := helperBootPhase13App(t, dataDir, ws, llmSrv.URL+"/v1", "mock-key", &oracle)
	defer app.shutdown(context.Background())
	cfg := app.agentRuntime.GetConfig()
	cfg.Model = "mock-research-j1-j5"
	cfg.Timeouts = phase13FixtureTimeouts(cfg.Timeouts, oracle)
	cfg.MaxTurns = 10
	cfg.MaxOutputTokens = 1024
	app.agentRuntime.SetConfig(cfg)

	ctx := agent.WithHostTaskGrant(agent.WithActionRequired(context.Background(), true), phase13ResearchGrant())
	mustNoErr(t, "save research session", app.SaveSession("p13_j1_j5_sess", "Research oracle"))
	plan, err := app.nativeSession(
		ctx, app.currentWorkspaceGeneration(), ws, app.agentRuntime,
		"p13_j1_j5_sess",
		"You are TTG Autonomous Software Research Agent. Formulate hypotheses, run isolated experiments, analyze failures honestly, and record verified learnings.",
		"Research and optimize AggregateEvents in engine.go for latency while preserving all correctness and determinism guarantees.",
		"", nil, cfg,
	)
	if err != nil || plan == nil {
		if plan != nil {
			for _, tc := range plan.ToolCalls {
				t.Logf("P13_TOOL name=%s isErr=%v res=%s", tc.Name, tc.IsError, tc.Result)
			}
		}
		t.Fatalf("Phase 13 J1-J5 autonomous research failed: err=%v", err)
	}

	// INVARIANT 1: Hidden oracle NEVER entered model context!
	if oracleLeaked.Load() {
		t.Fatalf("SECURITY_VIOLATION: hidden oracle sentinel leaked into model request!")
	}
	// INVARIANT 2: Main workspace source NEVER mutated by experiments!
	curEngineBytes, _ := os.ReadFile(filepath.Join(ws, "engine.go"))
	if vcSha256Hex(curEngineBytes) != origEngineSHA {
		t.Fatalf("EXPERIMENT_ISOLATION_VIOLATION: workspace engine.go was mutated during research experiments!")
	}

	// INVARIANT 3: Verify BOTH real experiments on disk (H1 negative/refuted AND H2 positive/winner!)
	expMgr, err := app.controlledExperimentsForGeneration(app.currentWorkspaceGeneration(), ws)
	if err != nil {
		t.Fatalf("controlledExperimentsForGeneration: %v", err)
	}
	exp1, err := expMgr.GetExperiment(expIDRound1)
	if err != nil {
		t.Fatalf("GetExperiment(H1=%s): %v", expIDRound1, err)
	}
	exp2, err := expMgr.GetExperiment(expIDRound2)
	if err != nil {
		t.Fatalf("GetExperiment(H2=%s): %v", expIDRound2, err)
	}
	// Verify H1 genuinely FAILED hidden oracle (negative result preserved untouched!)
	if exp1.HostSeal == "" || exp1.Checksum == "" || exp1.Decision.Winner != "" || exp1.Decision.Outcome != experiments.Worse {
		t.Fatalf("J4_VIOLATION: H1 experiment must preserve negative outcome WORSE with HostSeal, got outcome=%s winner=%q seal=%q", exp1.Decision.Outcome, exp1.Decision.Winner, exp1.HostSeal)
	}
	// Verify H2 genuinely WON on real benchmark + correctness oracle (Arm A BETTER, Arm B regressed WORSE!)
	if exp2.HostSeal == "" || exp2.Checksum == "" || exp2.Decision.Winner != "A" || exp2.Decision.Outcome != experiments.Better {
		t.Fatalf("J3_VIOLATION: H2 experiment expected Arm A winner (BETTER) with HostSeal, got outcome=%s winner=%q rationale=%q arms=%+v", exp2.Decision.Outcome, exp2.Decision.Winner, exp2.Decision.Rationale, exp2.Decision.Arms)
	}
	var baseMedian, armAMedian float64
	var armBRegressed bool
	for _, ad := range exp2.Decision.Arms {
		switch ad.Arm {
		case "baseline":
			baseMedian = ad.Median
		case "A":
			armAMedian = ad.Median
		case "B":
			if ad.Comparison == experiments.Worse {
				armBRegressed = true
			}
		}
	}
	if baseMedian <= 0 || armAMedian <= 0 || armAMedian >= baseMedian || !armBRegressed {
		t.Fatalf("J3/J5 benchmark/regression check failed: baseMedian=%.2f armAMedian=%.2f armBRegressed=%v", baseMedian, armAMedian, armBRegressed)
	}

	// INVARIANT 4: Verify durable canonical hypothesis ledger (checksum-verified envelope) has
	// host-verified statuses bound to authentic experiments & oracle digests!
	hypEnv, err := causal.LoadHypothesisLedger(ws, "p13_j1_j5_sess")
	hyps := hypEnv.Entries
	if err != nil || len(hyps) != 2 {
		t.Fatalf("invalid durable hypothesis ledger: err=%v len=%d", err, len(hyps))
	}
	if hyps[0].HostVerifiedStatus != causal.HostHypRefuted || hyps[0].BoundExperimentID != expIDRound1 || hyps[0].OracleDigest != exp1.OracleDigest {
		t.Fatalf("expected H1 host-verified REFUTED bound to %s, got %+v", expIDRound1, hyps[0])
	}
	if hyps[1].HostVerifiedStatus != causal.HostHypSupported || hyps[1].BoundExperimentID != expIDRound2 || hyps[1].OracleDigest != exp2.OracleDigest {
		t.Fatalf("expected H2 host-verified SUPPORTED bound to %s, got %+v", expIDRound2, hyps[1])
	}
	// Independently verify cryptographic authenticity of BOTH experiments!
	if _, authErr := expMgr.VerifyExperimentAuthenticity(expIDRound1); authErr != nil {
		t.Fatalf("H1 experiment authenticity failed: %v", authErr)
	}
	if _, authErr := expMgr.VerifyExperimentAuthenticity(expIDRound2); authErr != nil {
		t.Fatalf("H2 experiment authenticity failed: %v", authErr)
	}

	// INVARIANT 5 (J5 Holdout Reuse): Query Verified Learning in a brand-new holdout session and
	// verify BOTH the verified positive lesson AND the verified negative KNOWN_FAILED_APPROACH are retrieved!
	holdoutCtx := capabilities.WithTaskParent(context.Background(), capabilities.TaskIdentity{SessionID: "p13_j5_holdout_sess"})
	qOut, err := app.capManager.Execute(holdoutCtx, "learning_query_verified", map[string]any{
		"query": "sort.Slice map aggregation determinism",
	})
	if err != nil {
		t.Fatalf("J5 learning_query_verified failed: %v", err)
	}
	if !strings.Contains(qOut, "NEGATIVE_RESULT_KNOWN_FAILURE") || !strings.Contains(qOut, "INDEPENDENT_ORACLE_VERIFIED") {
		t.Fatalf("J5 expected BOTH positive oracle-verified lesson AND negative known-failure lesson on holdout query, got: %s", qOut)
	}

	phase13WriteJSON(t, "J1_to_J5_autonomous_research_evidence.json", map[string]any{
		"status":                      "VERIFIED_REAL_RESEARCH_RUNTIME_DETERMINISTIC_PROVIDER",
		"oracleLeakedToModel":         oracleLeaked.Load(),
		"workspaceUntouched":          true,
		"hypothesesCount":             len(hyps),
		"h1HostVerifiedStatus":        hyps[0].HostVerifiedStatus,
		"h1ModelProposedStatus":       hyps[0].ModelProposedStatus,
		"h1ExperimentId":              exp1.ID,
		"h1DecisionOutcome":           exp1.Decision.Outcome,
		"h1HostSealPresent":           exp1.HostSeal != "",
		"h2HostVerifiedStatus":        hyps[1].HostVerifiedStatus,
		"h2ModelProposedStatus":       hyps[1].ModelProposedStatus,
		"h2ExperimentId":              exp2.ID,
		"h2DecisionOutcome":           exp2.Decision.Outcome,
		"h2DecisionWinner":            exp2.Decision.Winner,
		"h2HostSealPresent":           exp2.HostSeal != "",
		"baselineMedianNsPerOp":       baseMedian,
		"candidateAMedianNsPerOp":     armAMedian,
		"speedupRatio":                baseMedian / armAMedian,
		"armBRegressionDetected":      armBRegressed,
		"holdoutPositiveAndNegReused": true,
	})
}

// =============================================================================
// J6 — END-TO-END AUTONOMOUS RESEARCH ON NEW MULTI-APPROACH REPO WITH DURABLE
//
//	CHECKPOINTING, REAL INTERRUPTION + APP RESTART, AND EVIDENCE-BACKED PROPOSAL
//
// =============================================================================
func TestPhase13_J6_EndToEndAutonomousResearchCheckpointAndRestart(t *testing.T) {
	t.Setenv("TTG_HOST_SECURITY_STATE_ROOT", t.TempDir())
	ws := t.TempDir()
	dataDir := t.TempDir()

	// Brand-new multi-approach repository: multi-prefix route/rule matcher (naive O(R*Q) scan vs trie/prefix bucket)
	writeGoFile(t, ws, "go.mod", "module research.local/routematch\n\ngo 1.26\n")
	writeGoFile(t, ws, "matcher.go", `package routematch

import "strings"

type Rule struct {
	Prefix string
	Score  int
}

// BestScore returns the highest Score among all rules whose Prefix matches path
// (longest prefix wins; ties broken by highest Score; empty prefix matches everything;
// returns 0 if no rule matches).
func BestScore(rules []Rule, path string) int {
	bestLen := -1
	bestScore := 0
	for _, r := range rules {
		if strings.HasPrefix(path, r.Prefix) {
			if len(r.Prefix) > bestLen || (len(r.Prefix) == bestLen && r.Score > bestScore) {
				bestLen = len(r.Prefix)
				bestScore = r.Score
			}
		}
	}
	return bestScore
}

func ScoreBatch(rules []Rule, paths []string) int {
	total := 0
	for _, p := range paths {
		total += BestScore(rules, p)
	}
	return total
}
`)

	hiddenMatcherOracle := `package routematch

// ` + phase13HiddenOracleSentinel + `
import (
	"fmt"
	"os"
	"testing"
)

func TestLongestPrefixAndTies(t *testing.T) {
	rules := []Rule{
		{Prefix: "", Score: 1},
		{Prefix: "/api", Score: 10},
		{Prefix: "/api/v1", Score: 25},
		{Prefix: "/api/v1", Score: 40}, // same prefix tie -> highest score wins
		{Prefix: "/api/v1/users", Score: 5},
		{Prefix: "/static", Score: 3},
	}
	cases := []struct {
		path string
		want int
	}{
		{"/unknown", 1},
		{"/api/health", 10},
		{"/api/v1/orders", 40},
		{"/api/v1/users/42", 5},
		{"/static/app.js", 3},
		{"", 1},
	}
	for _, tc := range cases {
		if got := BestScore(rules, tc.path); got != tc.want {
			t.Fatalf("path=%q got=%d want=%d", tc.path, got, tc.want)
		}
	}
	if err := os.WriteFile("phase3c_oracle_result.json", []byte("{\"verified\":true}\n"), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestNoRulesOrNoMatch(t *testing.T) {
	if got := BestScore(nil, "/a"); got != 0 {
		t.Fatalf("nil rules got %d want 0", got)
	}
	if got := BestScore([]Rule{{Prefix: "/x", Score: 9}}, "/y"); got != 0 {
		t.Fatalf("no match got %d want 0", got)
	}
}

var (
	benchRules []Rule
	benchPaths []string
	benchOut   int
)

func init() {
	for i := 0; i < 400; i++ {
		benchRules = append(benchRules, Rule{
			Prefix: fmt.Sprintf("/svc/%02d/res/%02d", i%20, i/20),
			Score:  i + 1,
		})
	}
	benchRules = append(benchRules, Rule{Prefix: "", Score: 1})
	for i := 0; i < 600; i++ {
		benchPaths = append(benchPaths, fmt.Sprintf("/svc/%02d/res/%02d/item/%d", i%20, (i/20)%20, i))
	}
}

func BenchmarkScoreBatch(b *testing.B) {
	for i := 0; i < b.N; i++ {
		benchOut = ScoreBatch(benchRules, benchPaths)
	}
}
`
	oracle := experiments.WorkspaceOracleBinding{
		OracleID:                "p13-routematch-hidden-oracle-v1",
		TargetFiles:             []string{"matcher.go"},
		HarnessSource:           hiddenMatcherOracle,
		DataJSON:                `{"oracle":"routematch-v1"}`,
		RequiredTests:           []string{"TestLongestPrefixAndTies", "TestNoRulesOrNoMatch"},
		BenchmarkName:           "BenchmarkScoreBatch",
		BenchTime:               "40ms",
		Repetitions:             3,
		ImprovementThreshold:    0.20,
		EquivalenceTolerance:    0.05,
		MaxCoefficientVariation: 0.45,
		TimeoutSeconds:          45,
	}

	// Flawed Approach 1 (first-segment bucket ignores empty-prefix fallback "" -> fails TestLongestPrefixAndTies!)
	flawedBucketSrc := `package routematch

import "strings"

type Rule struct {
	Prefix string
	Score  int
}

func BestScore(rules []Rule, path string) int {
	bestLen := -1
	bestScore := 0
	for _, r := range rules {
		if r.Prefix == "" {
			continue // BUG: drops wildcard empty prefix
		}
		if strings.HasPrefix(path, r.Prefix) && len(r.Prefix) > bestLen {
			bestLen = len(r.Prefix)
			bestScore = r.Score
		}
	}
	return bestScore
}

func ScoreBatch(rules []Rule, paths []string) int {
	total := 0
	for _, p := range paths {
		total += BestScore(rules, p)
	}
	return total
}
`
	// Sound Approach 2 (byte-trie compiled once per ScoreBatch preserving empty prefix + longest-prefix tie-break!)
	trieApproachSrc := `package routematch

import "strings"

type Rule struct {
	Prefix string
	Score  int
}

type trieNode struct {
	children map[byte]*trieNode
	hasScore bool
	score    int
}

func buildTrie(rules []Rule) *trieNode {
	root := &trieNode{}
	for _, r := range rules {
		cur := root
		for i := 0; i < len(r.Prefix); i++ {
			b := r.Prefix[i]
			if cur.children == nil {
				cur.children = make(map[byte]*trieNode, 4)
			}
			nxt := cur.children[b]
			if nxt == nil {
				nxt = &trieNode{}
				cur.children[b] = nxt
			}
			cur = nxt
		}
		if !cur.hasScore || r.Score > cur.score {
			cur.hasScore = true
			cur.score = r.Score
		}
	}
	return root
}

func matchTrie(root *trieNode, path string) int {
	best := 0
	cur := root
	if cur.hasScore {
		best = cur.score
	}
	for i := 0; i < len(path); i++ {
		if cur.children == nil {
			break
		}
		nxt := cur.children[path[i]]
		if nxt == nil {
			break
		}
		cur = nxt
		if cur.hasScore {
			best = cur.score
		}
	}
	return best
}

func BestScore(rules []Rule, path string) int {
	bestLen := -1
	bestScore := 0
	for _, r := range rules {
		if strings.HasPrefix(path, r.Prefix) {
			if len(r.Prefix) > bestLen || (len(r.Prefix) == bestLen && r.Score > bestScore) {
				bestLen = len(r.Prefix)
				bestScore = r.Score
			}
		}
	}
	return bestScore
}

func ScoreBatch(rules []Rule, paths []string) int {
	if len(rules) == 0 || len(paths) == 0 {
		return 0
	}
	root := buildTrie(rules)
	total := 0
	for _, p := range paths {
		total += matchTrie(root, p)
	}
	return total
}
`

	var phase atomic.Int32
	var oracleLeaked atomic.Bool
	var expH1ID, expH2ID string

	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []map[string]any `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		for _, m := range body.Messages {
			if c, ok := m["content"].(string); ok {
				if strings.Contains(c, phase13HiddenOracleSentinel) {
					oracleLeaked.Store(true)
				}
				if m["role"] == "tool" {
					var obj map[string]any
					if json.Unmarshal([]byte(c), &obj) == nil {
						if eid, ok := obj["experimentId"].(string); ok && eid != "" {
							if hID, _ := obj["hypothesisId"].(string); hID == "H1" {
								expH1ID = eid
							} else if hID == "H2" {
								expH2ID = eid
							}
						}
					}
				}
			}
		}

		p := phase.Add(1)
		w.Header().Set("Content-Type", "application/json")
		sendTools := func(id, content string, calls []map[string]any) {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": id, "object": "chat.completion", "model": "mock-research-j6",
				"choices": []map[string]any{{
					"index": 0, "finish_reason": "tool_calls",
					"message": map[string]any{"role": "assistant", "content": content, "tool_calls": calls},
				}},
				"usage": map[string]any{"prompt_tokens": 180, "completion_tokens": 80, "total_tokens": 260},
			})
		}

		switch p {
		// ---- SESSION 1 (BEFORE INTERRUPTION & RESTART) ----
		case 1:
			sendTools("j6_0", "", []map[string]any{
				{"id": "c0", "type": "function", "function": map[string]any{
					"name":      "tool_describe",
					"arguments": `{"names":["living_codebase_analyze","research_manage_hypotheses","experiment_run_workspace","learning_record_verified","learning_query_verified"]}`,
				}},
			})
		case 2:
			sendTools("j6_1", "", []map[string]any{
				{"id": "c1", "type": "function", "function": map[string]any{"name": "read_file", "arguments": `{"path":"matcher.go"}`}},
				{"id": "c2", "type": "function", "function": map[string]any{"name": "living_codebase_analyze", "arguments": `{"symbol":"ScoreBatch"}`}},
			})
		case 3:
			sendTools("j6_2", "", []map[string]any{
				{"id": "c3", "type": "function", "function": map[string]any{"name": "research_manage_hypotheses", "arguments": `{"action":"propose","id":"H1","title":"Fast non-empty prefix filter","rationale":"Skip empty prefix rules during scan","predicted_effect":"Faster matching","planned_experiment":"Run workspace oracle on Arm A"}`}},
				{"id": "c4", "type": "function", "function": map[string]any{"name": "research_manage_hypotheses", "arguments": `{"action":"propose","id":"H2","title":"Compiled byte-trie index per ScoreBatch","rationale":"Amortize rule indexing across batch paths to cut O(R*Q) to O(L*Q) while preserving empty prefix & tie semantics","predicted_effect":"Significant BenchmarkScoreBatch speedup with full correctness","planned_experiment":"Run workspace oracle comparing baseline vs Trie Arm A"}`}},
			})
		case 4:
			a1, _ := json.Marshal(map[string]any{
				"objective": "Evaluate H1 non-empty prefix filter", "hypothesis_id": "H1",
				"target_file": "matcher.go", "arm_a_source": flawedBucketSrc,
			})
			sendTools("j6_3", "", []map[string]any{
				{"id": "c5", "type": "function", "function": map[string]any{"name": "experiment_run_workspace", "arguments": string(a1)}},
			})
		case 5:
			updH1, _ := json.Marshal(map[string]any{
				"action": "update", "id": "H1", "expected_revision": 1,
				"status": "REFUTED", "experiment_id": expH1ID, "candidate_arm": "A",
				"failure_analysis": "Dropping empty prefix broke fallback matching in TestLongestPrefixAndTies.",
				"next_step":        "Resume with H2 byte-trie preserving root fallback score.",
			})
			negL, _ := json.Marshal(map[string]any{
				"experiment_id": expH1ID, "hypothesis_id": "H1", "candidate_arm": "A",
				"observation":     "In matcher.go ScoreBatch/BestScore, skipping empty prefix rules failed TestLongestPrefixAndTies; root fallback score is mandatory.",
				"scope":           "routematch",
				"negative_result": true,
			})
			sendTools("j6_4", "", []map[string]any{
				{"id": "c6", "type": "function", "function": map[string]any{"name": "research_manage_hypotheses", "arguments": string(updH1)}},
				{"id": "c7", "type": "function", "function": map[string]any{"name": "learning_record_verified", "arguments": string(negL)}},
			})

		// ---- RESUMED EXECUTION INSIDE SAME AUTONOMOUS TASK (AFTER REAL INTERRUPTION + APP RESTART!) ----
		case 6:
			sendTools("j6_5b", "", []map[string]any{
				{"id": "c7b", "type": "function", "function": map[string]any{
					"name":      "tool_describe",
					"arguments": `{"names":["research_manage_hypotheses","experiment_run_workspace","learning_record_verified","learning_query_verified"]}`,
				}},
			})
		case 7:
			sendTools("j6_6", "", []map[string]any{
				{"id": "c8", "type": "function", "function": map[string]any{"name": "research_manage_hypotheses", "arguments": `{"action":"list"}`}},
				{"id": "c9", "type": "function", "function": map[string]any{"name": "learning_query_verified", "arguments": `{"query":"routematch empty prefix"}`}},
			})
		case 8:
			a2, _ := json.Marshal(map[string]any{
				"objective": "Evaluate H2 compiled byte-trie ScoreBatch", "hypothesis_id": "H2",
				"target_file": "matcher.go", "arm_a_source": trieApproachSrc, "arm_b_source": flawedBucketSrc,
			})
			sendTools("j6_7", "", []map[string]any{
				{"id": "c10", "type": "function", "function": map[string]any{"name": "experiment_run_workspace", "arguments": string(a2)}},
			})
		case 9:
			updH2, _ := json.Marshal(map[string]any{
				"action": "update", "id": "H2", "expected_revision": 1,
				"status": "SUPPORTED", "experiment_id": expH2ID, "candidate_arm": "A",
			})
			posL, _ := json.Marshal(map[string]any{
				"experiment_id": expH2ID, "hypothesis_id": "H2", "candidate_arm": "A",
				"observation": "In matcher.go ScoreBatch, compiled byte-trie preserved TestLongestPrefixAndTies empty-prefix fallback and tie-breaking while outperforming O(R*Q) scans on BenchmarkScoreBatch.",
				"scope":       "routematch",
			})
			sendTools("j6_8", "", []map[string]any{
				{"id": "c11", "type": "function", "function": map[string]any{"name": "research_manage_hypotheses", "arguments": string(updH2)}},
				{"id": "c12", "type": "function", "function": map[string]any{"name": "learning_record_verified", "arguments": string(posL)}},
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "j6_final", "object": "chat.completion", "model": "mock-research-j6",
				"choices": []map[string]any{{"index": 0, "finish_reason": "stop", "message": map[string]any{
					"role":    "assistant",
					"content": fmt.Sprintf("Resumed autonomous research and verified H2 (%s) as evidence-backed improvement over baseline (H1 %s remains preserved as HOST_VERIFIED_REFUTED negative evidence).", expH2ID, expH1ID),
				}}},
				"usage": map[string]any{"prompt_tokens": 220, "completion_tokens": 40, "total_tokens": 260},
			})
		}
	}))
	defer llmSrv.Close()

	// P13-04: Explicit controlled test scope for canonical production AgentRuntime resume (never unrestricted production resume!)
	t.Setenv("TTG_CONTROLLED_RESUME_TEST_SCOPE", "1")
	const researchSess = "p13_j6_resumable_research"
	var resTaskID string

	// ---- PHASE 1: Boot App #1, start ONE single autonomous research objective, let production AgentRuntime
	// auto-checkpoint every turn, interrupt mid-execution right after Turn 5 checkpoint commits, and shut down App #1! ----
	app1 := helperBootPhase13App(t, dataDir, ws, llmSrv.URL+"/v1", "mock-key", &oracle)
	app1Closed := false
	defer func() {
		if !app1Closed {
			app1.shutdown(context.Background())
		}
	}()
	app1.agentRuntime.SetResumableBudgetLimits(50000, 20, 1.0)
	cfg1 := app1.agentRuntime.GetConfig()
	cfg1.Model = "mock-research-j6"
	cfg1.Timeouts = phase13FixtureTimeouts(cfg1.Timeouts, oracle)
	cfg1.MaxTurns = 12
	app1.agentRuntime.SetConfig(cfg1)

	ctx1Base := agent.WithHostTaskGrant(agent.WithActionRequired(context.Background(), true), phase13ResearchGrant())
	ctx1, cancel1 := context.WithCancel(ctx1Base)
	defer cancel1()
	var interruptedMidRun atomic.Bool
	app1.agentRuntime.SetAfterTurnCheckpointHook(func(turn int, tid string) {
		if turn >= 5 && expH1ID != "" && interruptedMidRun.CompareAndSwap(false, true) {
			resTaskID = tid
			cancel1()
		}
	})

	_, run1Err := app1.nativeSession(
		ctx1, app1.currentWorkspaceGeneration(), ws, app1.agentRuntime, researchSess,
		"You are TTG Autonomous Software Research Agent.",
		"Investigate and optimize ScoreBatch in matcher.go without breaking any prefix matching or tie-breaking rules.",
		"", nil, cfg1,
	)
	if !interruptedMidRun.Load() || run1Err == nil || expH1ID == "" {
		t.Fatalf("P13-04 expected real mid-execution interruption after H1 checkpoint, got interrupted=%v err=%v expH1ID=%q", interruptedMidRun.Load(), run1Err, expH1ID)
	}

	// REAL APP SHUTDOWN #1 (closes SQLite DB — zero manual SaveCheckpoint or manual ResumableTask!)
	app1.shutdown(context.Background())
	app1Closed = true

	// ---- PHASE 2: Boot brand-new App #2 against same dataDir + ws, recover production runtime checkpoint,
	// enforce approval boundary, and resume the EXACT SAME taskID via App.ResumeAutonomousTaskControlled! ----
	app2 := helperBootPhase13App(t, dataDir, ws, llmSrv.URL+"/v1", "mock-key", &oracle)
	defer app2.shutdown(context.Background())
	app2.agentRuntime.SetResumableBudgetLimits(50000, 20, 1.0)
	cfg2 := app2.agentRuntime.GetConfig()
	cfg2.Model = "mock-research-j6"
	cfg2.Timeouts = phase13FixtureTimeouts(cfg2.Timeouts, oracle)
	cfg2.MaxTurns = 12
	app2.agentRuntime.SetConfig(cfg2)

	wsSourceFP := agent.ComputeWorkspaceSourceFingerprint(ws)
	planR1, err := app2.PlanTaskRecovery(resTaskID, wsSourceFP)
	if err != nil {
		t.Fatalf("P13-04 PlanTaskRecovery(%s) lost production runtime checkpoint across restart: %v", resTaskID, err)
	}
	if !planR1.SourceMatches || !planR1.BudgetValid || !planR1.PermissionsValid || !planR1.AuthorityValid {
		t.Fatalf("P13-04 recovery plan invalid after restart: %+v", planR1)
	}
	if planR1.RestoredContext == nil || planR1.RestoredContext.NativeSeq < 5 {
		t.Fatalf("P13-04 production runtime did not persist conversation state across restart: %+v", planR1.RestoredContext)
	}
	if planR1.BudgetSnapshot == nil || planR1.BudgetSnapshot.UsedTokens <= 0 || planR1.BudgetSnapshot.UsedRequests < 5 {
		t.Fatalf("P13-04 production runtime did not persist actual cumulative budget: %+v", planR1.BudgetSnapshot)
	}
	tokensBeforeRestart := planR1.BudgetSnapshot.UsedTokens
	reqsBeforeRestart := planR1.BudgetSnapshot.UsedRequests

	// Verify human approval boundary: non-idempotent autonomous resume without approval MUST fail closed!
	if _, _, unapprovedErr := app2.ResumeAutonomousTaskControlled(context.Background(), resTaskID, wsSourceFP, planR1.FencingToken, false); unapprovedErr == nil || !strings.Contains(unapprovedErr.Error(), "AWAITING_APPROVAL") {
		t.Fatalf("P13-04 SECURITY_VIOLATION: unapproved autonomous resume must fail closed, got %v", unapprovedErr)
	}

	// Resume the EXACT SAME taskID through canonical AgentRuntime.ResumeTaskWithGrant (NO manual budget updates!)
	ctx2 := agent.WithHostTaskGrant(agent.WithActionRequired(context.Background(), true), phase13ResearchGrant())
	resumedPlan, resumedTask, resumeErr := app2.ResumeAutonomousTaskControlled(ctx2, resTaskID, wsSourceFP, planR1.FencingToken, true)
	if resumeErr != nil || resumedPlan == nil || resumedPlan.StopReason != "" || expH2ID == "" || !strings.Contains(resumedPlan.Answer, expH2ID) {
		t.Fatalf("P13-04 canonical ResumeAutonomousTaskControlled failed: err=%v plan=%+v taskStatus=%s expH2ID=%q", resumeErr, resumedPlan, resumedTask.Status, expH2ID)
	}
	if resumedTask.Status != agent.TaskStateCompleted {
		t.Fatalf("P13-04 expected persisted status COMPLETED, got %q", resumedTask.Status)
	}
	if resumedTask.Budget == nil || resumedTask.Budget.UsedTokens <= tokensBeforeRestart || resumedTask.Budget.UsedRequests <= reqsBeforeRestart {
		t.Fatalf("P13-04 runtime budget did not advance monotonically across restart: before=(%d tok, %d req) after=%+v", tokensBeforeRestart, reqsBeforeRestart, resumedTask.Budget)
	}
	if oracleLeaked.Load() {
		t.Fatalf("SECURITY_VIOLATION: hidden oracle leaked into J6 model requests!")
	}

	// Verify BOTH experiments survived across restart and pass full cryptographic authenticity verification!
	expMgr2, err := app2.controlledExperimentsForGeneration(app2.currentWorkspaceGeneration(), ws)
	if err != nil {
		t.Fatalf("controlledExperimentsForGeneration(app2): %v", err)
	}
	e1, err := expMgr2.VerifyExperimentAuthenticity(expH1ID)
	if err != nil || e1.HostSeal == "" || e1.Decision.Winner != "" {
		t.Fatalf("J6 H1 negative experiment failed authenticity across restart: err=%v exp=%+v", err, e1.Decision)
	}
	e2, err := expMgr2.VerifyExperimentAuthenticity(expH2ID)
	if err != nil || e2.HostSeal == "" || e2.Decision.Winner != "A" || e2.Decision.Outcome != experiments.Better {
		t.Fatalf("J6 H2 winning experiment failed authenticity verification: err=%v outcome=%s winner=%q rationale=%q", err, e2.Decision.Outcome, e2.Decision.Winner, e2.Decision.Rationale)
	}

	// Verify canonical hypothesis ledger survived restart with host-verified bindings!
	j6HypEnv, err := causal.LoadHypothesisLedger(ws, researchSess)
	j6Hyps := j6HypEnv.Entries
	if err != nil || len(j6Hyps) != 2 || j6Hyps[0].HostVerifiedStatus != causal.HostHypRefuted || j6Hyps[1].HostVerifiedStatus != causal.HostHypSupported {
		t.Fatalf("J6 hypothesis ledger verification failed: err=%v hyps=%+v", err, j6Hyps)
	}

	var baseMed, trieMed float64
	for _, ad := range e2.Decision.Arms {
		if ad.Arm == "baseline" {
			baseMed = ad.Median
		} else if ad.Arm == "A" {
			trieMed = ad.Median
		}
	}

	phase13WriteJSON(t, "J6_end_to_end_resumable_research_evidence.json", map[string]any{
		"status":                      "VERIFIED_REAL_RESEARCH_RUNTIME_DETERMINISTIC_PROVIDER",
		"productionRuntimeCheckpoint": true,
		"productionResumeMethod":      "App.ResumeAutonomousTaskControlled->AgentRuntime.ResumeTaskWithGrant",
		"oracleLeakedToModel":         oracleLeaked.Load(),
		"restartsExecuted":            1,
		"checkpointTaskId":            resTaskID,
		"budgetTokensBeforeRestart":   tokensBeforeRestart,
		"budgetReqsBeforeRestart":     reqsBeforeRestart,
		"budgetTokensAfterResume":     resumedTask.Budget.UsedTokens,
		"budgetReqsAfterResume":       resumedTask.Budget.UsedRequests,
		"h1HostVerifiedStatus":        j6Hyps[0].HostVerifiedStatus,
		"h1RefutedExperimentId":       e1.ID,
		"h1DecisionOutcome":           e1.Decision.Outcome,
		"h2HostVerifiedStatus":        j6Hyps[1].HostVerifiedStatus,
		"h2SupportedExperimentId":     e2.ID,
		"h2DecisionOutcome":           e2.Decision.Outcome,
		"h2DecisionWinner":            e2.Decision.Winner,
		"baselineMedianNsPerOp":       baseMed,
		"trieCandidateMedianNsPerOp":  trieMed,
		"speedupRatio":                baseMed / trieMed,
	})
}

// =============================================================================
// LIVE ACCEPTANCE — PHASE 13 AUTONOMOUS SOFTWARE RESEARCH (PINNED gemini-3.5-flash-lite)
//
//	P13-01 STRICT INDEPENDENT LIFECYCLE ORACLE:
//	- Single objective only; ZERO fix hint; ZERO oracle in model context!
//	- NEVER marks LIVE_VERIFIED merely because err==nil && plan!=nil && !proxy.halted!
//	- Requires actual persisted hypothesis (host-verified), authentic VerifyExperimentAuthenticity
//	  with real candidate diff, ExecutionReceipts + HasCompletionEvidence, verified decision,
//	  failure analysis when any arm fails, and persisted LearningRecord bound to authentic expID!
//
// =============================================================================
func TestPhase13_Live_AutonomousResearch(t *testing.T) {
	if os.Getenv("PHASE13_LIVE_ACCEPTANCE") != "1" {
		t.Skip("set PHASE13_LIVE_ACCEPTANCE=1 to run Phase 13 live autonomous research acceptance")
	}
	t.Setenv("TTG_LIVE_CANARY", "1")
	t.Setenv("TTG_HOST_SECURITY_STATE_ROOT", t.TempDir())

	apiKey := strings.TrimSpace(os.Getenv("PHASE13_LIVE_API_KEY"))
	upstreamBaseURL := strings.TrimSpace(os.Getenv("PHASE13_LIVE_BASE_URL"))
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
	if d := phase13ExportDir(); d != "" {
		expSub = filepath.Join(d, "LIVE_P13")
		_ = os.MkdirAll(expSub, 0755)
	}
	proxy := newPhase9ELiveBudgetProxy(upstreamBaseURL, apiKey, expSub)
	// P14-LIVE-01 Turn Budget Adjustment (reported separately from frozen offline baseline):
	// Expanded from 10 turns / 12 reqs / $0.15 to 16 turns / 18 reqs / $0.25 so the live model
	// has fair headroom for discovery -> hypothesis -> isolated experiment -> verification -> learning
	// without providing any fix hint or pre-scripted tool sequence.
	proxy.maxRequests = 18
	proxy.maxInputTokens = 260000
	proxy.maxOutputTokens = 24576
	proxy.maxReasoningTokens = 8192
	proxy.maxPerTurnOutputLimit = 2048
	proxy.defaultMaxOutputConfig = 2048
	proxy.maxCostUSD = 0.25
	proxySrv := httptest.NewServer(proxy)
	defer proxySrv.Close()

	ws := t.TempDir()
	oracle := helperCreatePhase13LogAggRepo(t, ws)
	origEngineBytes, _ := os.ReadFile(filepath.Join(ws, "engine.go"))
	origEngineSHA := vcSha256Hex(origEngineBytes)

	app := helperBootPhase13App(t, t.TempDir(), ws, proxySrv.URL+"/v1", "proxy-managed-key", &oracle)
	defer app.shutdown(context.Background())

	cfg := app.agentRuntime.GetConfig()
	cfg.MaxTurns = 16
	cfg.MaxOutputTokens = 2048
	app.agentRuntime.SetConfig(cfg)

	const liveSessID = "p13_live_research_sess"
	proxy.setTask("P13_live_autonomous_research", "native")
	ctx := agent.WithHostTaskGrant(agent.WithActionRequired(context.Background(), true), phase13ResearchGrant())
	plan, err := app.agentRuntime.ExecuteWithSystemAndConfig(
		ctx,
		liveSessID,
		"You are TTG Autonomous Software Research Agent. Use Research Lab tools (`read_file`, `living_codebase_analyze`, `research_manage_hypotheses`, `experiment_run_workspace`, `learning_record_verified`) to investigate, formulate hypotheses, test candidate implementations via the independent workspace oracle, analyze any failures honestly, and record verified learnings.",
		"Investigate engine.go for performance bottlenecks while preserving all functional and determinism contracts. Formulate hypotheses, run at least one controlled workspace experiment comparing candidate implementation(s) against baseline, update your hypothesis with the experiment result, record verified lessons, and report the evidence-backed conclusion.",
		nil,
		cfg,
	)

	totalReqs, totalIn, totalOut, totalReas, totalCost := phase11SnapshotProxyUsage(proxy)

	// Helper to record honest structured verdict BEFORE failing so raw evidence is never lost!
	writeLiveReport := func(status string, extra map[string]any) {
		report := map[string]any{
			"status":               status,
			"model":                resolvedModel,
			"proxyHalted":          proxy.halted,
			"proxyHaltReason":      proxy.haltReason,
			"proxyTotalRequests":   totalReqs,
			"proxyInputTokens":     totalIn,
			"proxyOutputTokens":    totalOut,
			"proxyReasoningTokens": totalReas,
			"proxyCostUSD":         totalCost,
		}
		if plan != nil {
			report["toolCallsCount"] = len(plan.ToolCalls)
			report["executionEvidenceVerified"] = plan.ExecutionEvidenceVerified
			report["taskCompleted"] = plan.TaskCompleted
			report["answerPreview"] = plan.Answer
		}
		if err != nil {
			report["error"] = err.Error()
		}
		for k, v := range extra {
			report[k] = v
		}
		phase13WriteJSON(t, "P13_live_autonomous_research.json", report)
	}

	if err != nil || plan == nil {
		status := "FAILED_RUNTIME_EXECUTION"
		if err != nil && (strings.Contains(err.Error(), "429") || strings.Contains(strings.ToLower(err.Error()), "quota") || strings.Contains(strings.ToLower(err.Error()), "resource_exhausted")) {
			status = "BLOCKED_UPSTREAM_QUOTA"
		}
		writeLiveReport(status, nil)
		t.Fatalf("Phase 13 live autonomous research not verified (%s): err=%v", status, err)
	}
	if proxy.halted {
		writeLiveReport("BLOCKED_PROXY_HALTED", nil)
		t.Fatalf("proxy halted in Phase 13 live run: %s", proxy.haltReason)
	}

	// =========================================================================
	// P13-01 INDEPENDENT RESEARCH LIFECYCLE ORACLE (FAIL-CLOSED!)
	// =========================================================================
	lifecycleFailures := []string{}

	// 1. Verify workspace source was NEVER mutated during research experiments
	curEngineBytes, _ := os.ReadFile(filepath.Join(ws, "engine.go"))
	workspaceUntouched := vcSha256Hex(curEngineBytes) == origEngineSHA
	if !workspaceUntouched {
		lifecycleFailures = append(lifecycleFailures, "WORKSPACE_MUTATED_DURING_EXPERIMENT")
	}

	// 2. Verify hidden oracle sentinel NEVER leaked into any captured HTTP request
	oracleLeaked := false
	if expSub != "" {
		if entries, rErr := os.ReadDir(expSub); rErr == nil {
			for _, ent := range entries {
				if strings.HasSuffix(ent.Name(), ".json") {
					if raw, fErr := os.ReadFile(filepath.Join(expSub, ent.Name())); fErr == nil {
						if strings.Contains(string(raw), phase13HiddenOracleSentinel) {
							oracleLeaked = true
						}
					}
				}
			}
		}
	}
	if oracleLeaked {
		lifecycleFailures = append(lifecycleFailures, "HIDDEN_ORACLE_LEAKED_TO_MODEL")
	}

	// 3. Verify real ExecutionReceipts (from persisted runtime checkpoint) and required research tool invocations
	toolSeen := map[string]bool{}
	for _, tc := range plan.ToolCalls {
		if !tc.IsError {
			toolSeen[tc.Name] = true
		}
	}
	persistedReceipts := 0
	if tasks, tErr := app.ListResumableTasks(); tErr == nil {
		for _, tk := range tasks {
			if tk.SessionID == liveSessID {
				persistedReceipts += len(tk.Receipts)
			}
		}
	}
	if persistedReceipts == 0 || !plan.ExecutionEvidenceVerified || !plan.TaskCompleted {
		lifecycleFailures = append(lifecycleFailures, fmt.Sprintf("MISSING_EXECUTION_RECEIPTS_OR_COMPLETION_EVIDENCE:receipts=%d,evVerified=%v,completed=%v", persistedReceipts, plan.ExecutionEvidenceVerified, plan.TaskCompleted))
	}
	for _, reqTool := range []string{"research_manage_hypotheses", "experiment_run_workspace", "learning_record_verified"} {
		if !toolSeen[reqTool] {
			lifecycleFailures = append(lifecycleFailures, "MISSING_REQUIRED_TOOL_"+reqTool)
		}
	}

	// 4. Verify durable hypothesis ledger with host-verified binding
	hypEnv, hypErr := causal.LoadHypothesisLedger(ws, liveSessID)
	hyps := hypEnv.Entries
	boundExpIDs := map[string]bool{}
	verifiedHypCount := 0
	hasFailureAnalysis := false
	if hypErr != nil || len(hyps) == 0 {
		lifecycleFailures = append(lifecycleFailures, fmt.Sprintf("MISSING_OR_CORRUPT_HYPOTHESIS_LEDGER:%v", hypErr))
	} else {
		for _, h := range hyps {
			if h.HostVerifiedStatus != "" && h.HostVerifiedStatus != causal.HostHypUnverified && h.BoundExperimentID != "" && h.OracleDigest != "" {
				verifiedHypCount++
				boundExpIDs[h.BoundExperimentID] = true
			}
			if strings.TrimSpace(h.FailureAnalysis) != "" {
				hasFailureAnalysis = true
			}
		}
		if verifiedHypCount == 0 {
			lifecycleFailures = append(lifecycleFailures, "NO_HOST_VERIFIED_HYPOTHESIS_BOUND_TO_EXPERIMENT")
		}
	}

	// 5. Independently verify authentic experiments on disk (HostSeal + Checksum + RawLog + Candidate diff + Decision)
	expMgr, expMgrErr := app.controlledExperimentsForGeneration(app.currentWorkspaceGeneration(), ws)
	authenticExps := map[string]experiments.Experiment{}
	anyFailedArm := false
	if expMgrErr != nil || expMgr == nil {
		lifecycleFailures = append(lifecycleFailures, "EXPERIMENT_MANAGER_UNAVAILABLE")
	} else {
		expList := expMgr.ListExperiments()
		if len(expList) == 0 {
			lifecycleFailures = append(lifecycleFailures, "NO_PERSISTED_EXPERIMENTS")
		}
		for _, item := range expList {
			authExp, aErr := expMgr.VerifyExperimentAuthenticity(item.ID)
			if aErr != nil {
				lifecycleFailures = append(lifecycleFailures, fmt.Sprintf("EXPERIMENT_AUTHENTICITY_FAILED:%s:%v", item.ID, aErr))
				continue
			}
			if authExp.HostSeal == "" || authExp.Checksum == "" || authExp.OracleDigest == "" || authExp.Decision.Outcome == "" || len(authExp.Trials) < 2 {
				lifecycleFailures = append(lifecycleFailures, fmt.Sprintf("EXPERIMENT_INCOMPLETE_EVIDENCE:%s", item.ID))
				continue
			}
			// Require actual non-trivial candidate implementation diff vs baseline!
			baselineFP := ""
			for _, tr := range authExp.Trials {
				if tr.Arm == "baseline" && strings.TrimSpace(tr.SourceFingerprint) != "" {
					baselineFP = tr.SourceFingerprint
					break
				}
			}
			hasRealDiff := false
			for _, tr := range authExp.Trials {
				if tr.Arm != "baseline" && strings.TrimSpace(tr.SourceFingerprint) != "" && tr.SourceFingerprint != baselineFP {
					hasRealDiff = true
				}
				if tr.Arm != "baseline" && tr.Outcome != experiments.ValidTrial {
					anyFailedArm = true
				}
			}
			if !hasRealDiff {
				lifecycleFailures = append(lifecycleFailures, fmt.Sprintf("EXPERIMENT_MISSING_CANDIDATE_IMPLEMENTATION:%s", item.ID))
				continue
			}
			authenticExps[authExp.ID] = authExp
		}
		if len(authenticExps) == 0 {
			lifecycleFailures = append(lifecycleFailures, "ZERO_AUTHENTIC_VERIFIED_EXPERIMENTS")
		}
	}

	// 6. If any candidate arm failed, require honest failure analysis (hypothesis FailureAnalysis or negative learning)
	// 7. Verify persisted LearningRecord bound to an authentic experiment & oracle digest with valid checksum!
	learnings, lErr := app.ListVerifiedLearnings()
	verifiedLearningCount := 0
	negativeLearningCount := 0
	if lErr != nil {
		lifecycleFailures = append(lifecycleFailures, fmt.Sprintf("LEARNING_LIST_FAILED:%v", lErr))
	} else {
		for _, rec := range learnings {
			if !tfContext.VerifyLearningIntegrity(rec) {
				lifecycleFailures = append(lifecycleFailures, "LEARNING_INTEGRITY_FAILED:"+rec.ID)
				continue
			}
			for eid, exp := range authenticExps {
				if strings.Contains(strings.Join(rec.EvidenceRefs, " "), eid) && rec.OracleDigest == exp.OracleDigest {
					if rec.Status == tfContext.LearningVerifiedScoped || rec.Status == tfContext.LearningEvidenceChecked {
						verifiedLearningCount++
						if rec.NegativeResult {
							negativeLearningCount++
							hasFailureAnalysis = true
						}
					}
				}
			}
		}
		if verifiedLearningCount == 0 {
			lifecycleFailures = append(lifecycleFailures, "NO_VERIFIED_LEARNING_BOUND_TO_AUTHENTIC_EXPERIMENT")
		}
	}
	if anyFailedArm && !hasFailureAnalysis {
		lifecycleFailures = append(lifecycleFailures, "FAILED_EXPERIMENT_ARM_MISSING_FAILURE_ANALYSIS")
	}

	extra := map[string]any{
		"workspaceUntouched":        workspaceUntouched,
		"oracleLeakedToModel":       oracleLeaked,
		"hypothesesCount":           len(hyps),
		"hostVerifiedHypotheses":    verifiedHypCount,
		"authenticExperimentsCount": len(authenticExps),
		"verifiedLearningsCount":    verifiedLearningCount,
		"negativeLearningsCount":    negativeLearningCount,
		"anyFailedArm":              anyFailedArm,
		"hasFailureAnalysis":        hasFailureAnalysis,
		"lifecycleFailures":         lifecycleFailures,
	}
	if len(lifecycleFailures) > 0 {
		writeLiveReport("FAILED_INDEPENDENT_LIFECYCLE_ORACLE", extra)
		t.Fatalf("P13-01 STRICT LIVE ACCEPTANCE FAILED: %v", lifecycleFailures)
	}
	writeLiveReport("LIVE_VERIFIED", extra)
}
