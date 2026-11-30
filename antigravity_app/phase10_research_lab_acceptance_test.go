package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"ttgide/internal/causal"
	"ttgide/internal/experiments"
)

func phase10ExportDir() string {
	return strings.TrimSpace(os.Getenv("PHASE10_EXPORT_DIR"))
}

func writePhase10JSON(t *testing.T, relName string, v any) {
	t.Helper()
	dir := phase10ExportDir()
	if dir == "" {
		return
	}
	full := filepath.Join(dir, relName)
	if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
		t.Fatalf("mkdir %s: %v", full, err)
	}
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatalf("marshal %s: %v", relName, err)
	}
	if err := os.WriteFile(full, b, 0644); err != nil {
		t.Fatalf("write %s: %v", full, err)
	}
}

func writeGoFile(t *testing.T, dir, rel, content string) string {
	t.Helper()
	full := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
		t.Fatalf("mkdir %s: %v", full, err)
	}
	if err := os.WriteFile(full, []byte(content), 0644); err != nil {
		t.Fatalf("write %s: %v", full, err)
	}
	return full
}

// =============================================================================
// G1 — LIVING CODEBASE: AST, SYMBOLS, REFERENCES, DEPENDENCY GRAPH,
//
//	INCREMENTAL INDEXING, WORKSPACE GENERATION & STALE-INDEX DETECTION
//
// =============================================================================
func TestPhase10_G1_LivingCodebaseIncrementalAndStaleness(t *testing.T) {
	t0 := time.Now()
	ws := t.TempDir()
	wsOther := t.TempDir()

	writeGoFile(t, ws, "go.mod", "module sample.local/shop\n\ngo 1.26\n")
	writeGoFile(t, ws, "pricing.go", `package shop

func ApplyDiscount(cents int, pct int) int {
	if pct <= 0 {
		return cents
	}
	return cents - (cents*pct)/100
}
`)
	writeGoFile(t, ws, "checkout.go", `package shop

func ComputeTotal(cents int, pct int) int {
	return ApplyDiscount(cents, pct)
}
`)
	writeGoFile(t, ws, "formatter.go", `package shop

import "fmt"

func FormatReceipt(total int) string {
	return fmt.Sprintf("TOTAL=%d", total)
}
`)
	writeGoFile(t, ws, "checkout_test.go", `package shop

import "testing"

func TestComputeTotal(t *testing.T) {
	if got := ComputeTotal(1000, 10); got != 900 {
		t.Fatalf("got %d want 900", got)
	}
}
`)

	app := bootPhase9DApp(t, ws, "http://127.0.0.1:1/v1", "full", 16000)
	defer app.shutdown(context.Background())

	gen1 := app.currentWorkspaceGeneration()

	// 1. Initial full index
	sum1, err := app.IndexLivingCodebase("g1_init", nil)
	if err != nil {
		t.Fatalf("G1 initial IndexLivingCodebase: %v", err)
	}
	if sum1.Metadata.WorkspaceGeneration != gen1 || sum1.Metadata.FilesIndexed < 4 || sum1.Metadata.NodeCount == 0 || sum1.Metadata.EdgeCount == 0 {
		t.Fatalf("G1 initial metadata invalid: %+v", sum1.Metadata)
	}
	stale0, err := app.CheckLivingCodebaseStaleness()
	if err != nil || stale0.Stale {
		t.Fatalf("G1 expected fresh index immediately after Refresh, got err=%v report=%+v", err, stale0)
	}

	// Verify symbol & dependency lookup
	findRes, err := app.FindCodeSymbols("ApplyDiscount", "", 10)
	if err != nil || len(findRes.Matches) == 0 {
		t.Fatalf("G1 FindCodeSymbols(ApplyDiscount) failed: err=%v matches=%d", err, len(findRes.Matches))
	}
	detail, err := app.GetCodeSymbolDetails(findRes.Matches[0].ID, 3, 50)
	if err != nil || len(detail.Callers.DirectCallers) == 0 || len(detail.Graph.Edges) == 0 {
		t.Fatalf("G1 GetCodeSymbolDetails missing callers/graph: err=%v callers=%d edges=%d", err, len(detail.Callers.DirectCallers), len(detail.Graph.Edges))
	}

	// 2. Edit pricing.go on disk -> verify stale-index detection BEFORE refresh!
	writeGoFile(t, ws, "pricing.go", `package shop

func NormalizePct(pct int) int {
	if pct < 0 {
		return 0
	}
	if pct > 50 {
		return 50
	}
	return pct
}

func ApplyDiscount(cents int, pct int) int {
	p := NormalizePct(pct)
	return cents - (cents*p)/100
}
`)
	stale1, err := app.CheckLivingCodebaseStaleness()
	if err != nil || !stale1.Stale || len(stale1.ModifiedFiles) != 1 || !strings.HasSuffix(filepath.ToSlash(stale1.ModifiedFiles[0]), "pricing.go") {
		t.Fatalf("G1 stale detection failed after pricing.go edit: err=%v report=%+v", err, stale1)
	}

	// 3. Incremental refresh -> MUST reparse ONLY pricing.go, keep siblings cached, index new NormalizePct!
	sum2, err := app.IndexLivingCodebase("g1_inc", nil)
	if err != nil {
		t.Fatalf("G1 incremental refresh: %v", err)
	}
	if sum2.Metadata.ReparsedFiles != 1 || sum2.Metadata.CachedFiles < 3 {
		t.Fatalf("G1 expected incremental reparse=1 cached>=3, got reparsed=%d cached=%d", sum2.Metadata.ReparsedFiles, sum2.Metadata.CachedFiles)
	}
	if len(sum2.ChangedFiles) != 1 || !strings.HasSuffix(filepath.ToSlash(sum2.ChangedFiles[0]), "pricing.go") {
		t.Fatalf("G1 expected ChangedFiles=[pricing.go], got %v", sum2.ChangedFiles)
	}
	newSym, err := app.FindCodeSymbols("NormalizePct", "", 10)
	if err != nil || len(newSym.Matches) == 0 {
		t.Fatalf("G1 new symbol NormalizePct not indexed after incremental refresh")
	}
	stale2, err := app.CheckLivingCodebaseStaleness()
	if err != nil || stale2.Stale {
		t.Fatalf("G1 expected fresh index after incremental refresh, got err=%v report=%+v", err, stale2)
	}

	// 4. Workspace switch generation fencing
	if err := app.SetWorkspace(wsOther); err != nil {
		t.Fatalf("SetWorkspace(wsOther): %v", err)
	}
	if _, genErr := app.livingCodebaseForGeneration(gen1, ws); genErr == nil {
		t.Fatalf("G1 expected stale workspace generation rejection after switch")
	}

	writePhase10JSON(t, "G1_LIVING_CODEBASE_RESULT.json", map[string]any{
		"id": "G1", "verdict": "VERIFIED", "durationMs": time.Since(t0).Milliseconds(),
		"initialFilesIndexed": sum1.Metadata.FilesIndexed,
		"initialNodes":        sum1.Metadata.NodeCount,
		"initialEdges":        sum1.Metadata.EdgeCount,
		"staleDetectedBefore": stale1.Stale,
		"staleModifiedFiles":  stale1.ModifiedFiles,
		"incrementalReparsed": sum2.Metadata.ReparsedFiles,
		"incrementalCached":   sum2.Metadata.CachedFiles,
		"newSymbolFound":      newSym.Matches[0].Name,
		"staleClearedAfter":   !stale2.Stale,
		"generationFenced":    true,
	})
}

// =============================================================================
// G2 — IMPACT LAB: DIRECT & TRANSITIVE DEPENDENCIES, AFFECTED SYMBOLS,
//
//	AFFECTED FILES & AFFECTED TESTS
//
// =============================================================================
func TestPhase10_G2_ImpactLabDirectTransitiveAndTests(t *testing.T) {
	t0 := time.Now()
	ws := t.TempDir()

	writeGoFile(t, ws, "go.mod", "module sample.local/orderflow\n\ngo 1.26\n")
	writeGoFile(t, ws, "rates.go", `package orderflow

func BaseRateBps() int { return 800 }
`)
	writeGoFile(t, ws, "pricing.go", `package orderflow

func CalcTax(subtotal int) int {
	return (subtotal * BaseRateBps()) / 10000
}
`)
	writeGoFile(t, ws, "checkout.go", `package orderflow

func BuildOrderTotal(subtotal int) int {
	return subtotal + CalcTax(subtotal)
}
`)
	writeGoFile(t, ws, "checkout_test.go", `package orderflow

import "testing"

func TestOrderTotalFlow(t *testing.T) {
	if got := BuildOrderTotal(10000); got != 10800 {
		t.Fatalf("got %d want 10800", got)
	}
}
`)
	writeGoFile(t, ws, "audit/audit.go", `package audit

func FormatTag(s string) string { return "[AUDIT]" + s }
`)
	writeGoFile(t, ws, "audit/audit_test.go", `package audit

import "testing"

func TestAuditTag(t *testing.T) {
	if got := FormatTag("ok"); got != "[AUDIT]ok" {
		t.Fatalf("got %q", got)
	}
}
`)

	app := bootPhase9DApp(t, ws, "http://127.0.0.1:1/v1", "full", 16000)
	defer app.shutdown(context.Background())

	if _, err := app.IndexLivingCodebase("g2_init", nil); err != nil {
		t.Fatalf("G2 IndexLivingCodebase: %v", err)
	}
	res, err := app.FindCodeSymbols("BaseRateBps", "", 10)
	if err != nil || len(res.Matches) == 0 {
		t.Fatalf("G2 FindCodeSymbols(BaseRateBps) failed: %v", err)
	}
	det, err := app.GetCodeSymbolDetails(res.Matches[0].ID, 5, 100)
	if err != nil {
		t.Fatalf("G2 GetCodeSymbolDetails: %v", err)
	}

	affSymNames := map[string]bool{}
	for _, n := range det.Affected.GuaranteedStatic {
		affSymNames[n.Name] = true
	}
	if !affSymNames["CalcTax"] || !affSymNames["BuildOrderTotal"] {
		t.Fatalf("G2 expected direct CalcTax and transitive BuildOrderTotal in GuaranteedStatic, got %v", affSymNames)
	}
	if affSymNames["FormatTag"] {
		t.Fatalf("G2 unrelated FormatTag should not be statically affected by BaseRateBps")
	}

	affFilesJoined := strings.Join(det.Affected.AffectedFiles, "\n")
	for _, wantFile := range []string{"rates.go", "pricing.go", "checkout.go", "checkout_test.go"} {
		if !strings.Contains(affFilesJoined, wantFile) {
			t.Fatalf("G2 AffectedFiles missing %s: %v", wantFile, det.Affected.AffectedFiles)
		}
	}
	if strings.Contains(affFilesJoined, "audit.go") {
		t.Fatalf("G2 AffectedFiles falsely included unrelated audit.go: %v", det.Affected.AffectedFiles)
	}

	foundCheckoutTest := false
	foundUnrelatedStatic := false
	for _, tst := range det.RelevantTests {
		if tst.Name == "TestOrderTotalFlow" && tst.Relation == "STATIC_REFERENCE_PATH" {
			foundCheckoutTest = true
		}
		if tst.Name == "TestAuditTag" && tst.Relation == "STATIC_REFERENCE_PATH" {
			foundUnrelatedStatic = true
		}
	}
	if !foundCheckoutTest || foundUnrelatedStatic {
		t.Fatalf("G2 RelevantTests mismatch: foundCheckout=%v unrelatedStatic=%v tests=%+v", foundCheckoutTest, foundUnrelatedStatic, det.RelevantTests)
	}

	writePhase10JSON(t, "G2_IMPACT_LAB_RESULT.json", map[string]any{
		"id": "G2", "verdict": "VERIFIED", "durationMs": time.Since(t0).Milliseconds(),
		"seed":                   "BaseRateBps",
		"directAffected":         "CalcTax",
		"transitiveAffected":     "BuildOrderTotal",
		"affectedFiles":          det.Affected.AffectedFiles,
		"relevantTests":          det.RelevantTests,
		"unrelatedExcludedClean": true,
	})
}

// =============================================================================
// G3 — EXPERIMENT LAB: REAL BASELINE + MULTIPLE CANDIDATES,
//
//	DISTINGUISHING BETTER / WORSE / NO_DECISION WITH HERMETIC LOW-MIC ORACLE
//
// =============================================================================
func TestPhase10_G3_ExperimentLabBetterWorseNoDecision(t *testing.T) {
	t0 := time.Now()
	t.Setenv("TTG_LIVE_CANARY", "1")
	ws := t.TempDir()
	app := bootPhase9DApp(t, ws, "http://127.0.0.1:1/v1", "full", 16000)
	defer app.shutdown(context.Background())

	expMgr, err := app.controlledExperimentsForGeneration(0, ws)
	if err != nil {
		t.Fatalf("controlledExperimentsForGeneration: %v", err)
	}

	// Helper to run all 3 reps across baseline, A, B and verify HostSeal + Low-MIC hermetic boundary
	runAndVerify := func(expID string) experiments.Experiment {
		for rep := 1; rep <= 3; rep++ {
			for _, arm := range []string{"baseline", "A", "B"} {
				tr, err := expMgr.RunTrial(context.Background(), expID, arm, rep)
				if err != nil {
					t.Fatalf("RunTrial(%s, %s, %d): %v", expID, arm, rep, err)
				}
				if tr.Receipt.Boundary == nil || !tr.Receipt.Boundary.Enforced || !tr.Receipt.Boundary.ExternalEffectsBlocked ||
					tr.Receipt.Boundary.Kind != "windows_low_integrity_hermetic_go_experiment" {
					t.Fatalf("G3 trial %s/%s lacked enforced Low-MIC hermetic boundary: %+v", expID, arm, tr.Receipt.Boundary)
				}
			}
		}
		compared, err := expMgr.CompareExperiment(context.Background(), expID)
		if err != nil {
			t.Fatalf("CompareExperiment(%s): %v", expID, err)
		}
		verified, err := expMgr.VerifyExperimentAuthenticity(expID)
		if err != nil {
			t.Fatalf("VerifyExperimentAuthenticity(%s): %v", expID, err)
		}
		if verified.HostSeal == "" || verified.Decision.StatisticalLimitations == "" {
			t.Fatalf("G3 missing HostSeal or StatisticalLimitations on %s", expID)
		}
		return compared
	}

	// 1. BETTER: buggy baseline (age > 18), arm A fixed (age >= 18), arm B wrong (age >= 21)
	expBetter, err := expMgr.CreateExperiment(context.Background(), "bugfix", "G3 BETTER: fix off-by-one boundary >= 18")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := expMgr.PrepareVariants(context.Background(), expBetter.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := expMgr.ApplyChanges(context.Background(), expBetter.ID, "A", "impl.go", "package fixture\nfunc Adult(age int)bool{return age>=18}\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := expMgr.ApplyChanges(context.Background(), expBetter.ID, "B", "impl.go", "package fixture\nfunc Adult(age int)bool{return age>=21}\n"); err != nil {
		t.Fatal(err)
	}
	resBetter := runAndVerify(expBetter.ID)
	if resBetter.Decision.Outcome != experiments.Better || resBetter.Decision.Winner != "A" {
		t.Fatalf("G3 BETTER failed: got %+v", resBetter.Decision)
	}

	// 2. WORSE: passing baseline (performance fixture Work(n)), arm A regresses correctness, arm B regresses correctness
	expWorse, err := expMgr.CreateExperiment(context.Background(), "performance", "G3 WORSE: candidates regress passing baseline correctness")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := expMgr.PrepareVariants(context.Background(), expWorse.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := expMgr.ApplyChanges(context.Background(), expWorse.ID, "A", "impl.go", "package fixture\nfunc Work(n int)int{return -1}\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := expMgr.ApplyChanges(context.Background(), expWorse.ID, "B", "impl.go", "package fixture\nfunc Work(n int)int{return 9999}\n"); err != nil {
		t.Fatal(err)
	}
	resWorse := runAndVerify(expWorse.ID)
	if resWorse.Decision.Outcome != experiments.Worse || resWorse.Decision.Winner != "" {
		t.Fatalf("G3 WORSE failed: got %+v", resWorse.Decision)
	}

	// 3. NO_DECISION: failing baseline, both candidate A and candidate B still fail correctness
	expNoDec, err := expMgr.CreateExperiment(context.Background(), "bugfix", "G3 NO_DECISION: neither candidate passes oracle")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := expMgr.PrepareVariants(context.Background(), expNoDec.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := expMgr.ApplyChanges(context.Background(), expNoDec.ID, "A", "impl.go", "package fixture\nfunc Adult(age int)bool{return age>19}\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := expMgr.ApplyChanges(context.Background(), expNoDec.ID, "B", "impl.go", "package fixture\nfunc Adult(age int)bool{return age>=21}\n"); err != nil {
		t.Fatal(err)
	}
	resNoDec := runAndVerify(expNoDec.ID)
	if resNoDec.Decision.Outcome != experiments.NoDecision || resNoDec.Decision.Winner != "" {
		t.Fatalf("G3 NO_DECISION failed: got %+v", resNoDec.Decision)
	}

	writePhase10JSON(t, "G3_EXPERIMENT_LAB_RESULT.json", map[string]any{
		"id": "G3", "verdict": "VERIFIED", "durationMs": time.Since(t0).Milliseconds(),
		"betterExperiment":  map[string]any{"id": resBetter.ID, "outcome": resBetter.Decision.Outcome, "winner": resBetter.Decision.Winner, "hostSeal": resBetter.HostSeal, "statisticalLimitations": resBetter.Decision.StatisticalLimitations},
		"worseExperiment":   map[string]any{"id": resWorse.ID, "outcome": resWorse.Decision.Outcome, "winner": resWorse.Decision.Winner, "hostSeal": resWorse.HostSeal, "statisticalLimitations": resWorse.Decision.StatisticalLimitations},
		"noDecisionExp":     map[string]any{"id": resNoDec.ID, "outcome": resNoDec.Decision.Outcome, "winner": resNoDec.Decision.Winner, "hostSeal": resNoDec.HostSeal, "statisticalLimitations": resNoDec.Decision.StatisticalLimitations},
		"allHermeticLowMIC": true,
	})
}

// =============================================================================
// G4 — CAUSAL DEBUGGER: IDENTIFY TRUE ROOT CAUSE AMID DISTRACTING HYPOTHESES
//
//	VIA CONTROLLED INTERVENTION & NEGATIVE CONTROL
//
// =============================================================================
func TestPhase10_G4_CausalDebuggerWithDistractors(t *testing.T) {
	t0 := time.Now()
	t.Setenv("TTG_LIVE_CANARY", "1")
	ws := t.TempDir()

	// Repo with real root-cause symbol Adult() PLUS multiple distracting modules/symbols
	writeGoFile(t, ws, "go.mod", "module fixture.local/controlled\n\ngo 1.26\n")
	writeGoFile(t, ws, "impl.go", `package fixture

func Adult(age int) bool {
	return age > 18
}
`)
	writeGoFile(t, ws, "distractor_cache.go", `package fixture

func LookupCache(age int) bool {
	return age >= 0
}
`)
	writeGoFile(t, ws, "distractor_metrics.go", `package fixture

func RecordAccessCheck(age int) int {
	return age + 1
}
`)
	writeGoFile(t, ws, "service.go", `package fixture

func CheckEligibility(age int) bool {
	_ = LookupCache(age)
	_ = RecordAccessCheck(age)
	return Adult(age)
}
`)
	writeGoFile(t, ws, "service_test.go", `package fixture

import "testing"

func TestEligibilityBoundary(t *testing.T) {
	if !CheckEligibility(18) {
		t.Fatalf("expected age=18 eligible")
	}
}
`)

	app := bootPhase9DApp(t, ws, "http://127.0.0.1:1/v1", "full", 16000)
	defer app.shutdown(context.Background())

	if _, err := app.IndexLivingCodebase("g4_init", nil); err != nil {
		t.Fatalf("G4 IndexLivingCodebase: %v", err)
	}
	eng, err := app.causalDebugger()
	if err != nil {
		t.Fatalf("G4 causalDebugger: %v", err)
	}

	exitOne := 1
	inv, err := eng.AnalyzeFailure(context.Background(), causal.AnalysisRequest{
		ID: "inv_g4_distractors",
		Observation: causal.FailureObservation{
			TestName:     "TestEligibilityBoundary",
			ErrorMessage: "expected age=18 eligible",
			FailedFile:   filepath.Join(ws, "service_test.go"),
			FailedLine:   6,
			StackTrace: fmt.Sprintf("fixture.TestEligibilityBoundary\n\t%s:6\nfixture.CheckEligibility\n\t%s:6\nfixture.Adult\n\t%s:4\n",
				filepath.Join(ws, "service_test.go"), filepath.Join(ws, "service.go"), filepath.Join(ws, "impl.go")),
			OperationID: "op_g4_fail",
			ExitCode:    &exitOne,
		},
		// Include BOTH real change and distracting changes so multiple competing hypotheses are generated!
		Changes: []causal.ChangeRecord{
			{File: filepath.Join(ws, "distractor_cache.go"), Symbol: "LookupCache", DiffSummary: "adjusted cache warm check"},
			{File: filepath.Join(ws, "distractor_metrics.go"), Symbol: "RecordAccessCheck", DiffSummary: "tweaked metric counter"},
			{File: filepath.Join(ws, "impl.go"), Symbol: "Adult", DiffSummary: "updated adult age threshold"},
		},
		OracleCommand: "go test -json -count=1 ./...",
	})
	if err != nil {
		t.Fatalf("G4 AnalyzeFailure: %v", err)
	}
	if len(inv.Candidates) < 2 {
		t.Fatalf("G4 expected >=2 competing hypotheses (true cause + distractors), got %d: %+v", len(inv.Candidates), inv.Candidates)
	}
	// Epistemic rule: BEFORE controlled intervention, NO hypothesis may claim VERIFIED_CAUSAL_EFFECT!
	var trueHypID, distractorHypID string
	for _, c := range inv.Candidates {
		if c.Status == causal.StatusVerifiedCausalEffect {
			t.Fatalf("G4 epistemic violation: hypothesis %s claimed VERIFIED_CAUSAL_EFFECT before intervention!", c.ID)
		}
		if c.SymbolName == "Adult" {
			trueHypID = c.ID
		} else if distractorHypID == "" && (c.SymbolName == "LookupCache" || c.SymbolName == "RecordAccessCheck" || c.SymbolName == "CheckEligibility") {
			distractorHypID = c.ID
		}
	}
	if trueHypID == "" || distractorHypID == "" {
		t.Fatalf("G4 missing true/distractor hypotheses in candidates: %+v", inv.Candidates)
	}

	// Propose controlled intervention + execute real Low-MIC hermetic Experiment Lab (arm A fixes Adult; arm B negative control fails)
	prop, inv, err := eng.ProposeExperiment(inv, trueHypID, "go test -json -count=1 -run TestBoundary|TestRegression .")
	if err != nil || prop.Status != "PROPOSED_FOR_REVIEW" {
		t.Fatalf("G4 ProposeExperiment failed: err=%v prop=%+v", err, prop)
	}
	expMgr, err := app.controlledExperimentsForGeneration(0, ws)
	if err != nil {
		t.Fatal(err)
	}
	exp, err := expMgr.CreateExperiment(context.Background(), "bugfix", "G4 causal intervention on Adult boundary")
	if err != nil {
		t.Fatal(err)
	}
	exp, err = expMgr.RunAll(context.Background(), exp.ID)
	if err != nil {
		t.Fatalf("G4 RunAll: %v", err)
	}
	if _, err := expMgr.VerifyExperimentAuthenticity(exp.ID); err != nil {
		t.Fatalf("G4 VerifyExperimentAuthenticity: %v", err)
	}

	// Evaluate TRUE hypothesis on arm A (fixed Adult -> VERIFIED_CAUSAL_EFFECT) and DISTRACTOR on arm B (negative control -> REFUTED)
	inv, err = eng.EvaluateArmWithExperiment(inv, trueHypID, exp, "A", exp.Baseline.Fingerprint)
	if err != nil {
		t.Fatalf("G4 EvaluateArmWithExperiment(true): %v", err)
	}
	inv, err = eng.EvaluateArmWithExperiment(inv, distractorHypID, exp, "B", exp.Baseline.Fingerprint)
	if err != nil {
		t.Fatalf("G4 EvaluateArmWithExperiment(distractor): %v", err)
	}
	if !causal.VerifyInvestigationIntegrity(inv) {
		t.Fatalf("G4 VerifyInvestigationIntegrity failed")
	}

	var trueStatus, distStatus string
	for _, c := range inv.Candidates {
		if c.ID == trueHypID {
			trueStatus = c.Status
		}
		if c.ID == distractorHypID {
			distStatus = c.Status
		}
	}
	if trueStatus != causal.StatusVerifiedCausalEffect || distStatus != causal.StatusRefuted {
		t.Fatalf("G4 causal verdict mismatch: true=%s (want VERIFIED_CAUSAL_EFFECT), distractor=%s (want REFUTED)", trueStatus, distStatus)
	}

	writePhase10JSON(t, "G4_CAUSAL_DEBUGGER_RESULT.json", map[string]any{
		"id": "G4", "verdict": "VERIFIED", "durationMs": time.Since(t0).Milliseconds(),
		"investigationId":      inv.ID,
		"candidateCount":       len(inv.Candidates),
		"trueHypothesisId":     trueHypID,
		"trueHypothesisStatus": trueStatus,
		"distractorId":         distractorHypID,
		"distractorStatus":     distStatus,
		"experimentId":         exp.ID,
		"oracleDigest":         exp.OracleDigest,
		"integrityChecksumOK":  true,
	})
}

// =============================================================================
// G5 & G6 — LIVE VERIFIED CODING & END-TO-END RESEARCH LAB INTEGRATION
//
//	(REAL gemini-3.5-flash-lite VIA phase9ABudgetProxy, >= 4.3s PACING)
//
// =============================================================================
func TestPhase10_LiveG5AndG6ResearchLabAcceptance(t *testing.T) {
	if os.Getenv("PHASE10_LIVE_ACCEPTANCE") != "1" {
		t.Skip("set PHASE10_LIVE_ACCEPTANCE=1 to run Phase 10 G5 & G6 live acceptance")
	}
	t.Setenv("TTG_LIVE_CANARY", "1")
	secRoot := t.TempDir()
	t.Setenv("TTG_HOST_SECURITY_STATE_ROOT", secRoot)

	dummyApp := &App{workspaceRoot: t.TempDir()}
	if _, lockErr := dummyApp.ResumeTaskSafe("any", "any", 1); lockErr == nil || !strings.Contains(lockErr.Error(), "RESUME_TASK_SAFE_LOCKED_IN_LIVE_CANARY") {
		t.Fatalf("SECURITY_VIOLATION: ResumeTaskSafe MUST remain locked until Phase 11")
	}
	baselineProdHashes, err := capturePhase9CProductionSourceHashes(".")
	if err != nil {
		t.Fatalf("capturePhase9CProductionSourceHashes: %v", err)
	}

	apiKey := strings.TrimSpace(os.Getenv("PHASE10_LIVE_API_KEY"))
	upstreamBaseURL := strings.TrimSpace(os.Getenv("PHASE10_LIVE_BASE_URL"))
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
	if d := phase10ExportDir(); d != "" {
		expSub = filepath.Join(d, "LIVE_G5_G6")
		_ = os.MkdirAll(expSub, 0755)
	}
	proxy := newPhase9ELiveBudgetProxy(upstreamBaseURL, apiKey, expSub)
	proxy.maxRequests = 20
	proxy.maxInputTokens = 140000
	proxy.maxOutputTokens = 14336
	proxy.maxReasoningTokens = 6144
	proxy.maxPerTurnOutputLimit = 2048
	proxy.defaultMaxOutputConfig = 2048
	proxy.maxCostUSD = 0.10
	proxySrv := httptest.NewServer(proxy)
	defer proxySrv.Close()

	// =========================================================================
	// G5 — VERIFIED CODING (REJECT BAD PATCH + VERIFY/APPROVE/COMMIT/ROLLBACK)
	// =========================================================================
	t0G5 := time.Now()
	wsG5 := t.TempDir()
	writeGoFile(t, wsG5, "go.mod", "module sample.local/vcdemo\n\ngo 1.26\n")
	origDiscount := `package vcdemo

func ApplyBulkDiscount(unitCents, qty int) int {
	return unitCents * qty
}
`
	writeGoFile(t, wsG5, "discount.go", origDiscount)
	writeGoFile(t, wsG5, "discount_test.go", `package vcdemo

import "testing"

func TestBulkDiscountOracle(t *testing.T) {
	cases := []struct {
		unit, qty, want int
	}{
		{100, 0, 0},
		{100, -2, 0},
		{100, 9, 900},
		{100, 10, 900},
		{250, 20, 4500},
	}
	for _, c := range cases {
		if got := ApplyBulkDiscount(c.unit, c.qty); got != c.want {
			t.Fatalf("unit=%d qty=%d: got %d want %d", c.unit, c.qty, got, c.want)
		}
	}
}
`)
	origDiscountSHA := vcSha256Hex([]byte(origDiscount))

	appG5 := bootPhase9ELiveApp(t, t.TempDir(), wsG5, proxySrv.URL+"/v1", "proxy-managed-key")
	defer appG5.shutdown(context.Background())
	appG5.agentRuntime.SetSessionReviewHandler(nil)
	cfgG5 := appG5.agentRuntime.GetConfig()
	cfgG5.MaxOutputTokens = 2048
	cfgG5.MaxTurns = 8
	cfgG5.MaxRepairs = 1
	cfgG5.AutoRecoveryCycles = 1
	appG5.agentRuntime.SetConfig(cfgG5)

	// G5a: Bad patch (AI implements wrong formula) MUST be rejected by independent hermetic oracle; live workspace untouched!
	proxy.setTask("G5a_bad_patch_rejected", "native")
	badProp, err := appG5.ProposeAndVerifyCodingPatch(context.Background(), VerifiedCodingRequest{
		TaskID:        "g5a_bad_patch",
		Goal:          "Read `discount.go` using `read_file`, then update ONLY `discount.go` using `write_file` so `ApplyBulkDiscount(unitCents, qty int) int` applies a 50% discount whenever `qty >= 10` (and returns `unitCents * qty` otherwise). Keep it valid compilable Go in package `vcdemo`.",
		TargetFiles:   []string{"discount.go"},
		OraclePackage: ".",
		RequiredTests: []string{"TestBulkDiscountOracle"},
	})
	if err != nil {
		t.Fatalf("G5a ProposeAndVerifyCodingPatch error: %v", err)
	}
	if proxy.halted {
		t.Fatalf("proxy halted in G5a: %s", proxy.haltReason)
	}
	if badProp.Status != "REJECTED_VERIFICATION_FAILED" || badProp.Verification.OraclePassed {
		t.Fatalf("G5a expected REJECTED_VERIFICATION_FAILED on bad patch, got status=%s ver=%+v", badProp.Status, badProp.Verification)
	}
	if _, badCommitErr := appG5.ApproveAndCommitVerifiedPatch(badProp.ID, "should-reject"); badCommitErr == nil {
		t.Fatalf("G5a ApproveAndCommitVerifiedPatch MUST refuse unverified/rejected patch")
	}
	liveAfterBad, _ := os.ReadFile(filepath.Join(wsG5, "discount.go"))
	if vcSha256Hex(liveAfterBad) != origDiscountSHA {
		t.Fatalf("G5a live workspace discount.go was mutated by rejected patch!")
	}

	// G5b: Valid AI patch -> Impact analysis -> Hermetic Low-MIC verification -> Approve -> Commit -> Rollback!
	proxy.setTask("G5b_good_patch_commit_rollback", "native")
	goodProp, err := appG5.ProposeAndVerifyCodingPatch(context.Background(), VerifiedCodingRequest{
		TaskID:        "g5b_good_patch",
		Goal:          "Read `discount.go` using `read_file`, then update ONLY `discount.go` using `write_file` so `ApplyBulkDiscount(unitCents, qty int) int` returns `0` when `qty <= 0`, applies a 10% discount (`(unitCents * qty * 90) / 100`) when `qty >= 10`, and returns `unitCents * qty` for `1 <= qty < 10`. Keep it valid compilable Go in package `vcdemo`.",
		TargetFiles:   []string{"discount.go"},
		OraclePackage: ".",
		RequiredTests: []string{"TestBulkDiscountOracle"},
	})
	if err != nil {
		t.Fatalf("G5b ProposeAndVerifyCodingPatch error: %v", err)
	}
	if proxy.halted {
		t.Fatalf("proxy halted in G5b: %s", proxy.haltReason)
	}
	if goodProp.Status != "VERIFIED_AWAITING_APPROVAL" || !goodProp.Verification.CompilePassed || !goodProp.Verification.OraclePassed {
		t.Fatalf("G5b expected VERIFIED_AWAITING_APPROVAL, got status=%s ver=%+v", goodProp.Status, goodProp.Verification)
	}
	if goodProp.Verification.OracleBoundary == nil || !goodProp.Verification.OracleBoundary.Enforced || !goodProp.Verification.OracleBoundary.ExternalEffectsBlocked {
		t.Fatalf("G5b lacked enforced hermetic oracle boundary: %+v", goodProp.Verification.OracleBoundary)
	}
	// Live workspace MUST still be untouched BEFORE approval!
	liveBeforeApprove, _ := os.ReadFile(filepath.Join(wsG5, "discount.go"))
	if vcSha256Hex(liveBeforeApprove) != origDiscountSHA {
		t.Fatalf("G5b live workspace modified before explicit approval!")
	}

	committed, err := appG5.ApproveAndCommitVerifiedPatch(goodProp.ID, "G5 live verified approval")
	if err != nil || committed.Status != "COMMITTED" {
		t.Fatalf("G5b ApproveAndCommitVerifiedPatch failed: err=%v status=%s", err, committed.Status)
	}
	liveAfterCommit, _ := os.ReadFile(filepath.Join(wsG5, "discount.go"))
	if vcSha256Hex(liveAfterCommit) != goodProp.Files[0].PostimageSHA256 {
		t.Fatalf("G5b committed live file SHA mismatch")
	}

	rolledBack, err := appG5.RollbackVerifiedPatch(goodProp.ID)
	if err != nil || rolledBack.Status != "ROLLED_BACK" {
		t.Fatalf("G5b RollbackVerifiedPatch failed: err=%v status=%s", err, rolledBack.Status)
	}
	liveAfterRollback, _ := os.ReadFile(filepath.Join(wsG5, "discount.go"))
	if vcSha256Hex(liveAfterRollback) != origDiscountSHA {
		t.Fatalf("G5b rolled back file SHA does not match exact preimage!")
	}
	durG5 := time.Since(t0G5).Milliseconds()

	// =========================================================================
	// G6 — FULL END-TO-END RESEARCH LAB INTEGRATION ACROSS ALL 5 MODULES:
	//      Living Codebase -> Impact Lab -> Causal Debugger -> Experiment Lab -> Verified Coding
	// =========================================================================
	t0G6 := time.Now()
	wsG6 := t.TempDir()
	writeGoFile(t, wsG6, "go.mod", "module fixture.local/controlled\n\ngo 1.26\n")
	writeGoFile(t, wsG6, "impl.go", `package fixture

func Adult(age int) bool {
	return age > 18
}
`)
	writeGoFile(t, wsG6, "billing.go", `package fixture

func CanOpenAccount(age int) bool {
	_ = AuditLabel(age)
	return Adult(age)
}
`)
	writeGoFile(t, wsG6, "distractor_audit.go", `package fixture

func AuditLabel(age int) string {
	if age < 0 {
		return "invalid"
	}
	return "ok"
}
`)
	writeGoFile(t, wsG6, "billing_test.go", `package fixture

import "testing"

func TestAccountEligibility(t *testing.T) {
	if CanOpenAccount(17) {
		t.Fatalf("age 17 should not be eligible")
	}
	if !CanOpenAccount(18) {
		t.Fatalf("age 18 must be eligible")
	}
	if !CanOpenAccount(25) {
		t.Fatalf("age 25 must be eligible")
	}
}
`)

	appG6 := bootPhase9ELiveApp(t, t.TempDir(), wsG6, proxySrv.URL+"/v1", "proxy-managed-key")
	defer appG6.shutdown(context.Background())
	appG6.agentRuntime.SetSessionReviewHandler(nil)
	cfgG6 := appG6.agentRuntime.GetConfig()
	cfgG6.MaxOutputTokens = 2048
	cfgG6.MaxTurns = 8
	cfgG6.MaxRepairs = 1
	cfgG6.AutoRecoveryCycles = 1
	appG6.agentRuntime.SetConfig(cfgG6)

	// Stage 1: Living Codebase
	g6Idx, err := appG6.IndexLivingCodebase("g6_stage1_living", nil)
	if err != nil || g6Idx.Metadata.FilesIndexed < 4 {
		t.Fatalf("G6 Stage 1 Living Codebase failed: err=%v meta=%+v", err, g6Idx.Metadata)
	}
	g6Sym, err := appG6.FindCodeSymbols("Adult", "", 10)
	if err != nil || len(g6Sym.Matches) == 0 {
		t.Fatalf("G6 Stage 1 FindCodeSymbols(Adult) failed: %v", err)
	}

	// Stage 2: Impact Lab
	g6Det, err := appG6.GetCodeSymbolDetails(g6Sym.Matches[0].ID, 4, 50)
	if err != nil {
		t.Fatalf("G6 Stage 2 Impact Lab failed: %v", err)
	}
	g6ImpactTestOK := false
	for _, tst := range g6Det.RelevantTests {
		if tst.Name == "TestAccountEligibility" && tst.Relation == "STATIC_REFERENCE_PATH" {
			g6ImpactTestOK = true
		}
	}
	if !g6ImpactTestOK {
		t.Fatalf("G6 Stage 2 Impact Lab missed TestAccountEligibility: %+v", g6Det.RelevantTests)
	}

	// Stage 3 & 4: Causal Debugger + Controlled Experiment Lab (real hermetic Low-MIC intervention)
	g6Causal, err := appG6.causalDebugger()
	if err != nil {
		t.Fatal(err)
	}
	exit1 := 1
	g6Inv, err := g6Causal.AnalyzeFailure(context.Background(), causal.AnalysisRequest{
		ID: "inv_g6_e2e",
		Observation: causal.FailureObservation{
			TestName:     "TestAccountEligibility",
			ErrorMessage: "age 18 must be eligible",
			FailedFile:   filepath.Join(wsG6, "billing_test.go"),
			FailedLine:   9,
			StackTrace:   fmt.Sprintf("fixture.TestAccountEligibility\n\t%s:9\nfixture.CanOpenAccount\n\t%s:5\nfixture.Adult\n\t%s:4\n", filepath.Join(wsG6, "billing_test.go"), filepath.Join(wsG6, "billing.go"), filepath.Join(wsG6, "impl.go")),
			OperationID:  "op_g6_fail",
			ExitCode:     &exit1,
		},
		Changes: []causal.ChangeRecord{
			{File: filepath.Join(wsG6, "distractor_audit.go"), Symbol: "AuditLabel", DiffSummary: "adjusted audit label"},
			{File: filepath.Join(wsG6, "impl.go"), Symbol: "Adult", DiffSummary: "changed age comparison"},
		},
		OracleCommand: "go test -json -count=1 ./...",
	})
	if err != nil {
		t.Fatalf("G6 Stage 3 AnalyzeFailure: %v", err)
	}
	var g6TrueHyp string
	for _, c := range g6Inv.Candidates {
		if c.SymbolName == "Adult" {
			g6TrueHyp = c.ID
		}
	}
	if g6TrueHyp == "" {
		t.Fatalf("G6 Stage 3 missing Adult hypothesis")
	}
	g6ExpMgr, err := appG6.controlledExperimentsForGeneration(0, wsG6)
	if err != nil {
		t.Fatal(err)
	}
	g6Exp, err := g6ExpMgr.CreateExperiment(context.Background(), "bugfix", "G6 verify causal root cause in Adult(age)")
	if err != nil {
		t.Fatal(err)
	}
	g6Exp, err = g6ExpMgr.RunAll(context.Background(), g6Exp.ID)
	if err != nil {
		t.Fatalf("G6 Stage 4 Experiment Lab RunAll: %v", err)
	}
	if _, err := g6ExpMgr.VerifyExperimentAuthenticity(g6Exp.ID); err != nil {
		t.Fatalf("G6 Stage 4 VerifyExperimentAuthenticity: %v", err)
	}
	g6Inv, err = g6Causal.EvaluateArmWithExperiment(g6Inv, g6TrueHyp, g6Exp, "A", g6Exp.Baseline.Fingerprint)
	if err != nil || g6Inv.Status != causal.StatusVerifiedCausalEffect {
		t.Fatalf("G6 Stage 3/4 Causal evaluation failed: err=%v status=%s", err, g6Inv.Status)
	}

	// Stage 5: Verified Coding (Live AI patch guided by verified causal finding -> hermetic verification -> approve & commit -> Living Codebase refresh!)
	proxy.setTask("G6_live_verified_coding_fix", "native")
	g6Prop, err := appG6.ProposeAndVerifyCodingPatch(context.Background(), VerifiedCodingRequest{
		TaskID:        "g6_verified_fix",
		Goal:          "Read `impl.go` using `read_file`. Our Causal Debugger verified that `Adult(age int) bool` in `impl.go` has an off-by-one boundary defect for age 18. Update ONLY `impl.go` using `write_file` so `Adult(age int) bool` returns `true` for `age >= 18` and `false` otherwise.",
		TargetFiles:   []string{"impl.go"},
		OraclePackage: ".",
		RequiredTests: []string{"TestAccountEligibility"},
		ImpactSeedIDs: []string{g6Sym.Matches[0].ID},
	})
	if err != nil {
		t.Fatalf("G6 Stage 5 ProposeAndVerifyCodingPatch: %v", err)
	}
	if proxy.halted {
		t.Fatalf("proxy halted in G6: %s", proxy.haltReason)
	}
	if g6Prop.Status != "VERIFIED_AWAITING_APPROVAL" || !g6Prop.Verification.CompilePassed || !g6Prop.Verification.OraclePassed {
		t.Fatalf("G6 Stage 5 expected VERIFIED_AWAITING_APPROVAL, got status=%s ver=%+v", g6Prop.Status, g6Prop.Verification)
	}
	g6Commit, err := appG6.ApproveAndCommitVerifiedPatch(g6Prop.ID, "G6 end-to-end approved")
	if err != nil || g6Commit.Status != "COMMITTED" {
		t.Fatalf("G6 Stage 5 commit failed: err=%v status=%s", err, g6Commit.Status)
	}
	g6StaleAfter, err := appG6.CheckLivingCodebaseStaleness()
	if err != nil || g6StaleAfter.Stale {
		t.Fatalf("G6 post-commit Living Codebase should be fresh after automatic refresh: err=%v stale=%+v", err, g6StaleAfter)
	}
	durG6 := time.Since(t0G6).Milliseconds()

	proxy.pacingMu.Lock()
	var minGapMS int64 = -1
	for i := 1; i < len(proxy.physicalDispatchTimes); i++ {
		g := proxy.physicalDispatchTimes[i].Sub(proxy.physicalDispatchTimes[i-1]).Milliseconds()
		if minGapMS < 0 || g < minGapMS {
			minGapMS = g
		}
	}
	proxy.pacingMu.Unlock()

	prodErrAfter := verifyPhase9CProductionHashesUnchanged(".", baselineProdHashes)
	writePhase10JSON(t, "LIVE_G5_G6/G5_G6_BUDGET_LEDGER.json", map[string]any{
		"generatedAt":           time.Now().UTC().Format(time.RFC3339),
		"pinnedModel":           phase9EPinnedLiveModel,
		"physicalRequests":      len(proxy.ledger),
		"committedInputTokens":  proxy.committedInput,
		"committedOutputTokens": proxy.committedOutput,
		"committedReasoning":    proxy.committedReasoning,
		"committedCostUSD":      proxy.committedCostUSD,
		"minPhysicalGapMs":      minGapMS,
		"proxyHalted":           proxy.halted,
		"ledger":                proxy.ledger,
	})
	writePhase10JSON(t, "LIVE_G5_G6/G5_G6_RESULTS.json", map[string]any{
		"generatedAt":          time.Now().UTC().Format(time.RFC3339),
		"productionUnchanged":  prodErrAfter == nil,
		"resumeTaskSafeLocked": true,
		"outcomes": []map[string]any{
			{
				"id": "G5", "name": "Verified Coding: live AI patch proposal, bad-patch rejection, independent hermetic verification, approval, commit & rollback",
				"verdict": "LIVE_VERIFIED", "verificationMode": "LIVE_GEMINI_3_5_FLASH_LITE",
				"durationMs": durG5,
				"evidence": map[string]any{
					"badPatchProposalId":       badProp.ID,
					"badPatchStatus":           badProp.Status,
					"badPatchOraclePassed":     badProp.Verification.OraclePassed,
					"badPatchLiveUntouched":    true,
					"goodPatchProposalId":      goodProp.ID,
					"goodPatchStatusCommitted": committed.Status,
					"goodPatchRolledBack":      rolledBack.Status,
					"oracleBoundaryKind":       goodProp.Verification.OracleBoundary.Kind,
					"affectedTests":            goodProp.AffectedTests,
				},
			},
			{
				"id": "G6", "name": "End-to-end Research Lab integration across Living Codebase, Impact Lab, Causal Debugger, Experiment Lab & Verified Coding",
				"verdict": "LIVE_VERIFIED", "verificationMode": "LIVE_GEMINI_3_5_FLASH_LITE",
				"durationMs": durG6,
				"evidence": map[string]any{
					"livingFilesIndexed":    g6Idx.Metadata.FilesIndexed,
					"impactPredictedTest":   "TestAccountEligibility",
					"causalInvestigationId": g6Inv.ID,
					"causalStatus":          g6Inv.Status,
					"experimentId":          g6Exp.ID,
					"experimentOutcome":     g6Exp.Decision.Outcome,
					"experimentWinner":      g6Exp.Decision.Winner,
					"verifiedProposalId":    g6Prop.ID,
					"verifiedCommitStatus":  g6Commit.Status,
					"postCommitIndexFresh":  !g6StaleAfter.Stale,
				},
			},
		},
	})
	if prodErrAfter != nil {
		t.Fatalf("SECURITY_VIOLATION: production source mutated during live run: %v", prodErrAfter)
	}
}
