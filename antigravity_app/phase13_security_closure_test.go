package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"ttgide/internal/capabilities"
	"ttgide/internal/causal"
	tfContext "ttgide/internal/context"
)

// helperRunWorkspaceExp executes a real isolated workspace experiment via experiment_run_workspace
// and returns the parsed JSON response map + experimentId.
func helperRunWorkspaceExp(t *testing.T, app *App, sessID, hypID, targetFile, armASrc, armBSrc string) (map[string]any, string) {
	t.Helper()
	ctx := capabilities.WithTaskParent(context.Background(), capabilities.TaskIdentity{SessionID: sessID})
	args := map[string]any{
		"objective":     "Closure test " + hypID,
		"hypothesis_id": hypID,
		"target_file":   targetFile,
		"arm_a_source":  armASrc,
	}
	if strings.TrimSpace(armBSrc) != "" {
		args["arm_b_source"] = armBSrc
	}
	out, err := app.capManager.Execute(ctx, "experiment_run_workspace", args)
	if err != nil {
		t.Fatalf("experiment_run_workspace(%s) failed: %v", hypID, err)
	}
	var resp map[string]any
	if err := json.Unmarshal([]byte(out), &resp); err != nil {
		t.Fatalf("unmarshal experiment_run_workspace output: %v raw=%s", err, out)
	}
	expID, _ := resp["experimentId"].(string)
	if strings.TrimSpace(expID) == "" {
		t.Fatalf("expected non-empty experimentId, got %s", out)
	}
	return resp, expID
}

// =============================================================================
// P13-02 — HYPOTHESIS EVIDENCE BINDING & ADVERSARIAL LIFECYCLE TESTS
// =============================================================================
func TestPhase13_Closure_P1302_HypothesisEvidenceBinding(t *testing.T) {
	t.Setenv("TTG_HOST_SECURITY_STATE_ROOT", t.TempDir())
	ws := t.TempDir()
	dataDir := t.TempDir()
	oracle := helperCreatePhase13LogAggRepo(t, ws)
	app := helperBootPhase13App(t, dataDir, ws, "http://127.0.0.1:1/v1", "mock-key", &oracle)
	defer app.shutdown(context.Background())

	sessA := "p1302_sess_a"
	ctxA := capabilities.WithTaskParent(context.Background(), capabilities.TaskIdentity{SessionID: sessA})

	// 1. Propose H1 -> initial revision=1, HostVerifiedStatus=HOST_VERIFIED_UNVERIFIED
	out, err := app.capManager.Execute(ctxA, "research_manage_hypotheses", map[string]any{
		"action":    "propose",
		"id":        "H1",
		"title":     "Test hypothesis H1",
		"rationale": "Verify host-computed status binding",
	})
	if err != nil {
		t.Fatalf("propose H1: %v", err)
	}
	if !strings.Contains(out, causal.HostHypUnverified) {
		t.Fatalf("expected initial HostVerifiedStatus=%s, got %s", causal.HostHypUnverified, out)
	}

	// 2. Duplicate hypothesis ID MUST be rejected!
	if _, dupErr := app.capManager.Execute(ctxA, "research_manage_hypotheses", map[string]any{
		"action": "propose",
		"id":     "H1",
		"title":  "Duplicate H1",
	}); dupErr == nil || !strings.Contains(dupErr.Error(), "DUPLICATE_HYPOTHESIS_ID") {
		t.Fatalf("expected DUPLICATE_HYPOTHESIS_ID, got %v", dupErr)
	}

	// 3. Model attempting to self-certify status="SUPPORTED" WITHOUT experiment MUST NOT change HostVerifiedStatus!
	outSelf, err := app.capManager.Execute(ctxA, "research_manage_hypotheses", map[string]any{
		"action":            "update",
		"id":                "H1",
		"expected_revision": 1,
		"status":            "SUPPORTED",
	})
	if err != nil {
		t.Fatalf("update H1 without exp: %v", err)
	}
	if strings.Contains(outSelf, causal.HostHypSupported) {
		t.Fatalf("SECURITY_VIOLATION: model self-certified HOST_VERIFIED_SUPPORTED without experiment! out=%s", outSelf)
	}
	hypEnv, err := causal.LoadHypothesisLedger(ws, sessA)
	hyps := hypEnv.Entries
	if err != nil || len(hyps) != 1 || hyps[0].HostVerifiedStatus != causal.HostHypUnverified || hyps[0].ModelProposedStatus != "SUPPORTED" || hyps[0].Revision != 2 {
		t.Fatalf("expected ModelProposedStatus=SUPPORTED, HostVerifiedStatus=UNVERIFIED, rev=2; got err=%v hyps=%+v", err, hyps)
	}

	// 4. Stale expected_revision MUST be rejected!
	if _, staleErr := app.capManager.Execute(ctxA, "research_manage_hypotheses", map[string]any{
		"action":            "update",
		"id":                "H1",
		"expected_revision": 1, // stale (current is 2)
		"next_step":         "stale overwrite",
	}); staleErr == nil || !strings.Contains(staleErr.Error(), "STALE_HYPOTHESIS_REVISION") {
		t.Fatalf("expected STALE_HYPOTHESIS_REVISION, got %v", staleErr)
	}

	// 5. Fake experiment ID MUST be rejected fail-closed (session ownership OR authenticity check)!
	if _, fakeErr := app.capManager.Execute(ctxA, "research_manage_hypotheses", map[string]any{
		"action":            "update",
		"id":                "H1",
		"expected_revision": 2,
		"status":            "SUPPORTED",
		"experiment_id":     "exp_fake_does_not_exist_9999",
	}); fakeErr == nil || (!strings.Contains(fakeErr.Error(), "EXPERIMENT_AUTHENTICITY_FAILED") && !strings.Contains(fakeErr.Error(), "HYPOTHESIS_EXPERIMENT_ACCESS_DENIED")) {
		t.Fatalf("expected EXPERIMENT_AUTHENTICITY_FAILED or HYPOTHESIS_EXPERIMENT_ACCESS_DENIED for fake expID, got %v", fakeErr)
	}

	// 6. Run a real experiment with identical source (baseline == Arm A -> EQUIVALENT / NO_DECISION -> HOST_VERIFIED_INCONCLUSIVE, NEVER REFUTED!)
	origEngineBytes, _ := os.ReadFile(filepath.Join(ws, "engine.go"))
	_, equivExpID := helperRunWorkspaceExp(t, app, sessA, "H1", "engine.go", string(origEngineBytes), "")

	// Cross-session binding MUST be rejected!
	sessB := "p1302_sess_b"
	ctxB := capabilities.WithTaskParent(context.Background(), capabilities.TaskIdentity{SessionID: sessB})
	_, _ = app.capManager.Execute(ctxB, "research_manage_hypotheses", map[string]any{
		"action": "propose", "id": "H_CROSS", "title": "Cross session steal attempt",
	})
	if _, crossErr := app.capManager.Execute(ctxB, "research_manage_hypotheses", map[string]any{
		"action":        "update",
		"id":            "H_CROSS",
		"status":        "SUPPORTED",
		"experiment_id": equivExpID,
	}); crossErr == nil {
		t.Fatalf("SECURITY_VIOLATION: cross-session experiment binding succeeded!")
	}

	// Cross-workspace experiment binding MUST be rejected!
	ws2 := t.TempDir()
	oracle2 := helperCreatePhase13LogAggRepo(t, ws2)
	app2 := helperBootPhase13App(t, t.TempDir(), ws2, "http://127.0.0.1:1/v1", "mock-key", &oracle2)
	defer app2.shutdown(context.Background())
	ctxWS2 := capabilities.WithTaskParent(context.Background(), capabilities.TaskIdentity{SessionID: sessA})
	_, _ = app2.capManager.Execute(ctxWS2, "research_manage_hypotheses", map[string]any{
		"action": "propose", "id": "H_WS2", "title": "Cross workspace attempt",
	})
	if _, crossWSErr := app2.capManager.Execute(ctxWS2, "research_manage_hypotheses", map[string]any{
		"action":        "update",
		"id":            "H_WS2",
		"status":        "SUPPORTED",
		"experiment_id": equivExpID,
	}); crossWSErr == nil {
		t.Fatalf("SECURITY_VIOLATION: cross-workspace experiment binding succeeded!")
	}

	// Bind EQUIVALENT/NO_DECISION experiment to H1 in sessA even when model claims "REFUTED" or "SUPPORTED":
	// Host MUST compute HOST_VERIFIED_INCONCLUSIVE (NEVER REFUTED or SUPPORTED)!
	_, err = app.capManager.Execute(ctxA, "research_manage_hypotheses", map[string]any{
		"action":            "update",
		"id":                "H1",
		"expected_revision": 2,
		"status":            "REFUTED",
		"experiment_id":     equivExpID,
		"candidate_arm":     "A",
	})
	if err != nil {
		t.Fatalf("bind inconclusive experiment to H1: %v", err)
	}
	hypEnv, err = causal.LoadHypothesisLedger(ws, sessA)
	hyps = hypEnv.Entries
	if err != nil || len(hyps) != 1 {
		t.Fatalf("LoadHypothesisLedger: %v", err)
	}
	if hyps[0].HostVerifiedStatus != causal.HostHypInconclusive {
		t.Fatalf("P13-02/P13-03 VIOLATION: equivalent/no_decision arm MUST set HostVerifiedStatus=%s, got %s (proposed=%s)", causal.HostHypInconclusive, hyps[0].HostVerifiedStatus, hyps[0].ModelProposedStatus)
	}
	if hyps[0].BoundExperimentID != equivExpID || hyps[0].OracleDigest == "" || hyps[0].SourceFingerprint == "" || hyps[0].EvidenceDigest == "" || len(hyps[0].TrialIDs) == 0 {
		t.Fatalf("P13-02 missing evidence binding fields on hypothesis: %+v", hyps[0])
	}

	// 7. Concurrent goroutine updates to distinct hypotheses in the same session ledger must be race-safe & checksum-valid!
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			hid := fmt.Sprintf("H_CONC_%d", idx)
			if _, pErr := app.capManager.Execute(ctxA, "research_manage_hypotheses", map[string]any{
				"action": "propose", "id": hid, "title": "Concurrent " + hid, "rationale": "Verify race-safe monotonic ledger updates",
			}); pErr != nil {
				errs <- pErr
				return
			}
			if _, uErr := app.capManager.Execute(ctxA, "research_manage_hypotheses", map[string]any{
				"action": "update", "id": hid, "expected_revision": 1, "next_step": "step2",
			}); uErr != nil {
				errs <- uErr
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Fatalf("concurrent hypothesis update error: %v", e)
	}
	envFinal, err := causal.LoadHypothesisLedger(ws, sessA)
	hypsFinal := envFinal.Entries
	if err != nil || len(hypsFinal) != 9 || envFinal.Checksum == "" {
		t.Fatalf("concurrent ledger integrity failed: err=%v count=%d checksum=%q", err, len(hypsFinal), envFinal.Checksum)
	}
}

// =============================================================================
// P13-03 — LEARNING INTEGRITY & 4-WAY CLASSIFICATION + SEMANTIC BINDING
// =============================================================================
func TestPhase13_Closure_P1303_LearningIntegrityAndFourWayClassification(t *testing.T) {
	t.Setenv("TTG_HOST_SECURITY_STATE_ROOT", t.TempDir())
	ws := t.TempDir()
	dataDir := t.TempDir()
	oracle := helperCreatePhase13LogAggRepo(t, ws)
	app := helperBootPhase13App(t, dataDir, ws, "http://127.0.0.1:1/v1", "mock-key", &oracle)
	defer app.shutdown(context.Background())

	sess := "p1303_sess"
	ctx := capabilities.WithTaskParent(context.Background(), capabilities.TaskIdentity{SessionID: sess})
	origEngineBytes, _ := os.ReadFile(filepath.Join(ws, "engine.go"))

	// Flawed source (missing sort -> fails determinism oracle)
	flawedSrc := strings.Replace(string(origEngineBytes), "if out[j].Key < out[i].Key {", "if out[j].Key > out[i].Key {", 1)
	// Optimized winning source (O(N) maps + sort.Slice)
	fastSrc := `package logagg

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

	// Run 3 real experiments: (1) Equivalent/Inconclusive, (2) Failed/Negative, (3) Winning/Positive
	_, expInconcID := helperRunWorkspaceExp(t, app, sess, "H_INC", "engine.go", string(origEngineBytes), "")
	_, expNegID := helperRunWorkspaceExp(t, app, sess, "H_NEG", "engine.go", flawedSrc, "")
	_, expPosID := helperRunWorkspaceExp(t, app, sess, "H_POS", "engine.go", fastSrc, "")

	parseLearningResp := func(t *testing.T, out string) map[string]any {
		t.Helper()
		var m map[string]any
		if err := json.Unmarshal([]byte(out), &m); err != nil {
			t.Fatalf("parse learning_record_verified resp: %v raw=%s", err, out)
		}
		return m
	}

	// Class 1: VERIFIED_POSITIVE_FINDING
	outPos, err := app.capManager.Execute(ctx, "learning_record_verified", map[string]any{
		"experiment_id": expPosID,
		"candidate_arm": "A",
		"observation":   "In engine.go AggregateEvents, hash-map dedup plus sort.Slice passed BenchmarkAggregate and TestCorrectness with lower latency.",
		"scope":         "logagg/p1303",
	})
	if err != nil {
		t.Fatalf("positive learning failed: %v", err)
	}
	mPos := parseLearningResp(t, outPos)
	if mPos["classification"] != "VERIFIED_POSITIVE_FINDING" || mPos["status"] != tfContext.LearningVerifiedScoped {
		t.Fatalf("expected VERIFIED_POSITIVE_FINDING + VERIFIED_SCOPED, got %+v", mPos)
	}

	// Class 2: VERIFIED_NEGATIVE_FINDING (preserved untouched!)
	outNeg, err := app.capManager.Execute(ctx, "learning_record_verified", map[string]any{
		"experiment_id":   expNegID,
		"candidate_arm":   "A",
		"observation":     "In engine.go AggregateEvents, descending sort comparator failed TestCorrectness and TestDeterminismAndEdgeCases.",
		"scope":           "logagg/p1303",
		"negative_result": true,
	})
	if err != nil {
		t.Fatalf("negative learning failed: %v", err)
	}
	mNeg := parseLearningResp(t, outNeg)
	if mNeg["classification"] != "VERIFIED_NEGATIVE_FINDING" || mNeg["confidenceCategory"] != tfContext.ConfidenceKnownFailedApproach {
		t.Fatalf("expected VERIFIED_NEGATIVE_FINDING + NEGATIVE_RESULT_KNOWN_FAILURE, got %+v", mNeg)
	}

	// Class 3: INCONCLUSIVE_RESULT (NO_DECISION/EQUIVALENT -> NEVER VERIFIED_SCOPED, NEVER REFUTED!)
	outInc, err := app.capManager.Execute(ctx, "learning_record_verified", map[string]any{
		"experiment_id": expInconcID,
		"candidate_arm": "A",
		"observation":   "In engine.go AggregateEvents, unchanged baseline candidate produced equivalent BenchmarkAggregate throughput.",
		"scope":         "logagg/p1303",
	})
	if err != nil {
		t.Fatalf("inconclusive learning failed: %v", err)
	}
	mInc := parseLearningResp(t, outInc)
	if mInc["classification"] != "INCONCLUSIVE_RESULT" || mInc["status"] != tfContext.LearningEvidenceChecked || mInc["confidenceCategory"] != tfContext.ConfidenceInconclusive {
		t.Fatalf("expected INCONCLUSIVE_RESULT + EVIDENCE_CHECKED + INCONCLUSIVE_ORACLE_RESULT, got %+v", mInc)
	}

	// Blocked Case A: NO_DECISION / EQUIVALENT claimed as negative_result=true MUST NOT become REFUTED/NEGATIVE!
	outIncNeg, err := app.capManager.Execute(ctx, "learning_record_verified", map[string]any{
		"experiment_id":   expInconcID,
		"candidate_arm":   "A",
		"observation":     "In engine.go AggregateEvents, claiming equivalent BenchmarkAggregate run is refuted.",
		"scope":           "logagg/p1303",
		"negative_result": true,
	})
	if err != nil {
		t.Fatalf("inconclusive-as-negative call failed: %v", err)
	}
	mIncNeg := parseLearningResp(t, outIncNeg)
	if mIncNeg["classification"] != "MODEL_INTERPRETATION_AWAITING_REVIEW" || mIncNeg["elevationBlockedReason"] != "NO_DECISION_IS_NOT_REFUTED" {
		t.Fatalf("NO_DECISION must NEVER become REFUTED! got %+v", mIncNeg)
	}

	// Blocked Case B: Arbitrary unrelated text citing a real winning expID MUST stay MODEL_INTERPRETATION_AWAITING_REVIEW!
	outArbitrary, err := app.capManager.Execute(ctx, "learning_record_verified", map[string]any{
		"experiment_id": expPosID,
		"candidate_arm": "A",
		"observation":   "Unrelated marketing claim: always deploy PostgreSQL on port 9999 with banana caching enabled.",
		"scope":         "unrelated/db",
	})
	if err != nil {
		t.Fatalf("arbitrary observation call failed: %v", err)
	}
	mArb := parseLearningResp(t, outArbitrary)
	if mArb["classification"] != "MODEL_INTERPRETATION_AWAITING_REVIEW" || mArb["elevationBlockedReason"] != "OBSERVATION_NOT_SEMANTICALLY_BOUND_TO_EXPERIMENT" {
		t.Fatalf("SECURITY_VIOLATION: arbitrary text citing valid expID was elevated! got %+v", mArb)
	}

	// Blocked Case C: Polarity mismatch (positive claim citing failed arm!)
	outPol, err := app.capManager.Execute(ctx, "learning_record_verified", map[string]any{
		"experiment_id":   expNegID,
		"candidate_arm":   "A",
		"observation":     "In engine.go AggregateEvents, descending sort comparator passed TestCorrectness cleanly.",
		"scope":           "logagg/p1303",
		"negative_result": false,
	})
	if err != nil {
		t.Fatalf("polarity mismatch call failed: %v", err)
	}
	mPol := parseLearningResp(t, outPol)
	if mPol["classification"] != "MODEL_INTERPRETATION_AWAITING_REVIEW" || !strings.Contains(fmt.Sprint(mPol["elevationBlockedReason"]), "POLARITY_MISMATCH") {
		t.Fatalf("SECURITY_VIOLATION: positive claim on failed arm was elevated! got %+v", mPol)
	}

	// Blocked Case D: Tampered experiment.json on disk (HostSeal altered) MUST be rejected!
	expMgr, err := app.controlledExperimentsForGeneration(app.currentWorkspaceGeneration(), ws)
	if err != nil {
		t.Fatal(err)
	}
	statePath := expMgr.ExperimentStatePath(expPosID)
	rawState, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	var rawObj map[string]any
	_ = json.Unmarshal(rawState, &rawObj)
	rawObj["host_seal"] = "0000000000000000000000000000000000000000000000000000000000000000"
	tamperedBytes, _ := json.MarshalIndent(rawObj, "", "  ")
	if err := os.WriteFile(statePath, tamperedBytes, 0600); err != nil {
		t.Fatal(err)
	}
	if _, tampErr := app.capManager.Execute(ctx, "learning_record_verified", map[string]any{
		"experiment_id": expPosID,
		"candidate_arm": "A",
		"observation":   "In engine.go AggregateEvents, tampered experiment attempt.",
		"scope":         "logagg/p1303",
	}); tampErr == nil || !strings.Contains(tampErr.Error(), "EXPERIMENT_AUTHENTICITY_FAILED") {
		t.Fatalf("SECURITY_VIOLATION: tampered HostSeal experiment was accepted! err=%v", tampErr)
	}
}

// =============================================================================
// P13-05 — ORACLE BOUNDARY (NO WAILS EXPOSURE, IMMUTABLE, INSTANCE/GEN ISOLATED)
//
//	& CANONICAL HYPOTHESIS LEDGER INTEGRITY (COLLISION-FREE, FAIL-CLOSED)
//
// =============================================================================
func TestPhase13_Closure_P1305_OracleAndHypothesisLedgerBoundary(t *testing.T) {
	// 1. Verify via reflection that *App exports ZERO Wails methods touching WorkspaceResearchOracle!
	appType := reflect.TypeOf(&App{})
	for i := 0; i < appType.NumMethod(); i++ {
		mName := appType.Method(i).Name
		if strings.Contains(strings.ToLower(mName), "workspaceresearchoracle") {
			t.Fatalf("SECURITY_VIOLATION: *App exports %q which Wails exposes to frontend JS!", mName)
		}
	}

	// 2. Instance isolation, immutability, and stale-generation fencing
	t.Setenv("TTG_HOST_SECURITY_STATE_ROOT", t.TempDir())
	ws := t.TempDir()
	oracle := helperCreatePhase13LogAggRepo(t, ws)
	app1 := helperBootPhase13App(t, t.TempDir(), ws, "http://127.0.0.1:1/v1", "mock-key", &oracle)
	defer app1.shutdown(context.Background())

	// Second binding on same (app1, gen, ws) MUST fail closed as ORACLE_BINDING_IMMUTABLE!
	if err := app1.setWorkspaceResearchOracle(ws, oracle); err == nil || !strings.Contains(err.Error(), "ORACLE_BINDING_IMMUTABLE") {
		t.Fatalf("expected ORACLE_BINDING_IMMUTABLE on duplicate bind, got %v", err)
	}

	// Different App instance on same ws MUST NOT see app1's oracle!
	app2 := helperBootPhase13App(t, t.TempDir(), ws, "http://127.0.0.1:1/v1", "mock-key", nil)
	defer app2.shutdown(context.Background())
	if _, err := app2.resolveWorkspaceResearchOracleForGeneration(app2.currentWorkspaceGeneration(), ws); err == nil {
		t.Fatalf("SECURITY_VIOLATION: app2 resolved app1's host oracle across App instances!")
	}

	// Stale generation lookup on app1 MUST fail closed with ORACLE_GENERATION_STALE!
	staleGen := app1.currentWorkspaceGeneration() + 99
	if _, err := app1.resolveWorkspaceResearchOracleForGeneration(staleGen, ws); err == nil || !strings.Contains(err.Error(), "ORACLE_GENERATION_STALE") {
		t.Fatalf("expected ORACLE_GENERATION_STALE, got %v", err)
	}

	// 3. Collision-free session ledger filenames ("a/b" vs "a_b")
	p1, err := causal.HypothesisLedgerFilePath(ws, "a/b")
	if err != nil {
		t.Fatalf("HypothesisLedgerFilePath(a/b): %v", err)
	}
	p2, err := causal.HypothesisLedgerFilePath(ws, "a_b")
	if err != nil {
		t.Fatalf("HypothesisLedgerFilePath(a_b): %v", err)
	}
	if strings.EqualFold(p1, p2) {
		t.Fatalf("COLLISION_VIOLATION: session IDs 'a/b' and 'a_b' mapped to same file %q", p1)
	}

	// 4. Corrupt / null / {} / truncated / tampered-checksum hypothesis ledger MUST fail closed!
	corruptPayloads := map[string]string{
		"empty":        "",
		"null":         "null",
		"empty_obj":    "{}",
		"truncated":    `{"version":1,"session_id":"bad"`,
		"wrong_ver":    `{"version":99,"session_id":"s_bad","workspace":"x","checksum":"abc","entries":[]}`,
		"bad_checksum": `{"version":1,"session_id":"s_bad","workspace":"` + strings.ReplaceAll(ws, `\`, `\\`) + `","checksum":"0000deadbeef","entries":[]}`,
	}
	for name, payload := range corruptPayloads {
		t.Run("CorruptLedger_"+name, func(t *testing.T) {
			sid := "corrupt_" + name
			fp, fErr := causal.HypothesisLedgerFilePath(ws, sid)
			if fErr != nil {
				t.Fatal(fErr)
			}
			_ = os.MkdirAll(filepath.Dir(fp), 0700)
			if wErr := os.WriteFile(fp, []byte(payload), 0600); wErr != nil {
				t.Fatal(wErr)
			}
			if _, lErr := causal.LoadHypothesisLedger(ws, sid); lErr == nil {
				t.Fatalf("SECURITY_VIOLATION: corrupt ledger (%s) loaded without error!", name)
			}
			ctxBad := capabilities.WithTaskParent(context.Background(), capabilities.TaskIdentity{SessionID: sid})
			if _, execErr := app1.capManager.Execute(ctxBad, "research_manage_hypotheses", map[string]any{"action": "list"}); execErr == nil {
				t.Fatalf("SECURITY_VIOLATION: research_manage_hypotheses did not fail closed on corrupt ledger (%s)!", name)
			}
		})
	}
}
