package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"ttgide/internal/agent"
	"ttgide/internal/capabilities"
	agentTools "ttgide/internal/capabilities/tools/agent"
	fsTools "ttgide/internal/capabilities/tools/fs"
	skillTools "ttgide/internal/capabilities/tools/skills"
	tfContext "ttgide/internal/context"
	"ttgide/internal/experiments"
	"ttgide/internal/skills"
	"ttgide/internal/storage/sqlite"
)

func phase7_2ExportDir() string {
	if d := strings.TrimSpace(os.Getenv("PHASE7_2_EXPORT_DIR")); d != "" {
		return d
	}
	if d := strings.TrimSpace(os.Getenv("PHASE7_1_EXPORT_DIR")); d != "" {
		return d
	}
	return strings.TrimSpace(os.Getenv("PHASE7_EXPORT_DIR"))
}

func writePhase7_2ArtifactJSON(t *testing.T, relName string, payload any) {
	t.Helper()
	dir := phase7_2ExportDir()
	if dir == "" {
		return
	}
	full := filepath.Join(dir, relName)
	if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(full), err)
	}
	b, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		t.Fatalf("marshal %s: %v", relName, err)
	}
	if err := os.WriteFile(full, b, 0644); err != nil {
		t.Fatalf("write %s: %v", full, err)
	}
}

// =============================================================================
// TASK 1: Complete Evidence Binding (No Skipped Empty Fields, No Fabricated Regression)
// =============================================================================
func TestPhase7_2_Task1_CompleteEvidenceBinding(t *testing.T) {
	ws := t.TempDir()
	skillsDir := filepath.Join(ws, ".ttgide", "skills")
	cur := skills.NewCurator(skillsDir)

	if err := cur.StageCandidate(
		"strict-binding-skill",
		"Verify strict evidence binding across workspace, ref, task, and regression",
		[]string{"Step 1: run verification"},
		[]string{"Never skip regression checks"},
		skills.SkillProvenance{
			TaskID:       "task_source_100",
			Workspace:    ws,
			EvidenceRefs: []string{"ev_src_100"},
		},
	); err != nil {
		t.Fatalf("StageCandidate: %v", err)
	}
	ver, hash, _, ok := cur.SkillMetadata("strict-binding-skill")
	if !ok {
		t.Fatalf("missing skill metadata")
	}

	validBase := func(ref string) skills.ResolvedSkillEvidence {
		return skills.ResolvedSkillEvidence{
			EvidenceRef:       ref,
			Workspace:         ws,
			TaskID:            "task_source_100",
			ExperimentID:      "exp_verify_100",
			SkillName:         "strict-binding-skill",
			SkillVersion:      ver,
			ContentSHA256:     hash,
			OracleDigest:       "sha256:oracle_strict_100",
			OraclePassed:       true,
			RegressionChecked:  true,
			RegressionStatus:   "PASSED",
			VerificationTier:   skills.VerificationTierSkillExecution,
			SkillUsageVerified: true,
			VerifierSource:     "experiment_lab_common_oracle",
		}
	}

	// 1. Empty Workspace MUST fail
	if err := cur.VerifyAndActivate("strict-binding-skill", skills.SkillVerificationReport{
		Passed: true, OracleDigest: "sha256:oracle_strict_100", EvidenceRefs: []string{"exp_verify_100"},
	}, func(ref string) (skills.ResolvedSkillEvidence, error) {
		ev := validBase(ref)
		ev.Workspace = ""
		return ev, nil
	}); err == nil || !strings.Contains(err.Error(), "EVIDENCE_WORKSPACE_REQUIRED") {
		t.Fatalf("expected EVIDENCE_WORKSPACE_REQUIRED, got: %v", err)
	}

	// 2. Mismatched EvidenceRef MUST fail
	if err := cur.VerifyAndActivate("strict-binding-skill", skills.SkillVerificationReport{
		Passed: true, OracleDigest: "sha256:oracle_strict_100", EvidenceRefs: []string{"exp_verify_100"},
	}, func(ref string) (skills.ResolvedSkillEvidence, error) {
		ev := validBase(ref)
		ev.EvidenceRef = "exp_other_999"
		return ev, nil
	}); err == nil || !strings.Contains(err.Error(), "EVIDENCE_REF_MISMATCH") {
		t.Fatalf("expected EVIDENCE_REF_MISMATCH, got: %v", err)
	}

	// 3. Unrelated TaskID MUST fail
	if err := cur.VerifyAndActivate("strict-binding-skill", skills.SkillVerificationReport{
		Passed: true, OracleDigest: "sha256:oracle_strict_100", EvidenceRefs: []string{"exp_verify_100"},
	}, func(ref string) (skills.ResolvedSkillEvidence, error) {
		ev := validBase(ref)
		ev.TaskID = "task_unrelated_999"
		return ev, nil
	}); err == nil || !strings.Contains(err.Error(), "EVIDENCE_TASK_MISMATCH") {
		t.Fatalf("expected EVIDENCE_TASK_MISMATCH, got: %v", err)
	}

	// 4. RegressionChecked=false / RegressionStatus="NOT_RUN" MUST fail
	if err := cur.VerifyAndActivate("strict-binding-skill", skills.SkillVerificationReport{
		Passed: true, OracleDigest: "sha256:oracle_strict_100", EvidenceRefs: []string{"exp_verify_100"},
	}, func(ref string) (skills.ResolvedSkillEvidence, error) {
		ev := validBase(ref)
		ev.RegressionChecked = false
		ev.RegressionStatus = ""
		return ev, nil
	}); err == nil || !strings.Contains(err.Error(), "SKILL_REGRESSION_NOT_VERIFIED") {
		t.Fatalf("expected SKILL_REGRESSION_NOT_VERIFIED, got: %v", err)
	}

	// 5. App.VerifyAndActivateSkill MUST NOT hardcode RegressionChecked=true when learning record lacks regression evidence!
	db, err := sqlite.Open(filepath.Join(ws, ".ttgide", "test_p72_t1.db"))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	defer db.Close()
	app := &App{workspaceRoot: ws, db: db, memManager: tfContext.NewMemoryManager(ws)}
	store, _ := tfContext.NewSQLiteLearningStore(db.Conn())
	lm := tfContext.NewLearningManager(store, app.memManager)
	recNoReg, err := lm.RecordObservation(tfContext.LearningProposal{
		Workspace:          ws,
		TaskID:             "task_source_100",
		SourceKind:         tfContext.LearningSourceExperiment,
		Observation:        "Oracle run without regression check",
		EvidenceRefs:       []string{"run_without_regression"},
		SourceFingerprint:  "fp_1",
		OracleDigest:       "sha256:oracle_no_reg",
		ApplicabilityScope: fmt.Sprintf("skill:strict-binding-skill:v%d:%s", ver, hash),
		OracleVerified:     true,
		IsModelGenerated:   false,
	})
	if err != nil {
		t.Fatalf("RecordObservation: %v", err)
	}
	if err := app.VerifyAndActivateSkill("strict-binding-skill", "sha256:oracle_no_reg", []string{recNoReg.ID}); err == nil || (!strings.Contains(err.Error(), "SKILL_REGRESSION_NOT_VERIFIED") && !strings.Contains(err.Error(), "SKILL_VERIFICATION_FAILED")) {
		t.Fatalf("App.VerifyAndActivateSkill MUST reject learning record lacking real experiment/regression verification (no hardcoded true), got: %v", err)
	}

	// 6. Valid independent verification experiment (different experiment ID from source task ID, valid linkage) SUCCEEDS!
	if err := cur.VerifyAndActivate("strict-binding-skill", skills.SkillVerificationReport{
		Passed: true, OracleDigest: "sha256:oracle_strict_100", EvidenceRefs: []string{"exp_verify_100"},
	}, func(ref string) (skills.ResolvedSkillEvidence, error) {
		ev := validBase(ref)
		ev.TaskID = "" // Independent verification experiment has ExperimentID set, no redundant TaskID
		return ev, nil
	}); err != nil {
		t.Fatalf("expected valid independent verification experiment to activate skill, got: %v", err)
	}
	if st, _ := cur.SkillState("strict-binding-skill"); st != skills.SkillStateActive {
		t.Fatalf("expected active state, got %q", st)
	}
}

// =============================================================================
// TASK 2: Close All Skill Lifecycle Bypasses (append, deleted .curator.json, archive->restore, direct edit, corrupt rollback)
// =============================================================================
func TestPhase7_2_Task2_AllSkillLifecycleBypassesClosed(t *testing.T) {
	ws := t.TempDir()
	skillsDir := filepath.Join(ws, ".ttgide", "skills")
	cur := skills.NewCurator(skillsDir)

	// Create an unmanaged user-installed skill to confirm unmanaged user skills remain active
	userDir := filepath.Join(skillsDir, "user-manual-skill")
	if err := os.MkdirAll(userDir, 0755); err != nil {
		t.Fatalf("mkdir user skill: %v", err)
	}
	if err := os.WriteFile(filepath.Join(userDir, "SKILL.md"), []byte("---\nname: user-manual-skill\ndescription: User installed skill\n---\n\n# User Skill\n"), 0644); err != nil {
		t.Fatalf("write user skill: %v", err)
	}

	// Stage and activate a managed skill
	if err := cur.StageCandidate(
		"managed-lifecycle-skill",
		"Managed skill for bypass testing",
		[]string{"Step 1: verified procedure"},
		nil,
		skills.SkillProvenance{TaskID: "task_lc_1", Workspace: ws, EvidenceRefs: []string{"ev_lc_1"}},
	); err != nil {
		t.Fatalf("StageCandidate: %v", err)
	}
	ver1, hash1, _, _ := cur.SkillMetadata("managed-lifecycle-skill")
	activateValid := func(v int, h string) error {
		return cur.VerifyAndActivate("managed-lifecycle-skill", skills.SkillVerificationReport{
			Passed: true, OracleDigest: "sha256:lc_oracle", EvidenceRefs: []string{"exp_lc_1"},
		}, func(ref string) (skills.ResolvedSkillEvidence, error) {
			return skills.ResolvedSkillEvidence{
				EvidenceRef: ref, ExperimentID: "exp_lc_1", Workspace: ws, TaskID: "task_lc_1",
				SkillName: "managed-lifecycle-skill", SkillVersion: v, ContentSHA256: h,
				OracleDigest: "sha256:lc_oracle", OraclePassed: true, RegressionChecked: true, RegressionStatus: "PASSED",
				VerificationTier: skills.VerificationTierSkillExecution, SkillUsageVerified: true,
				VerifierSource: "experiment_lab_common_oracle",
			}, nil
		})
	}
	if err := activateValid(ver1, hash1); err != nil {
		t.Fatalf("activateValid: %v", err)
	}

	// Bypass 1: Manage("append") MUST invalidate verification and demote to candidate!
	if err := cur.Manage("append", "managed-lifecycle-skill", "Unverified appended rule", ""); err != nil {
		t.Fatalf("Manage(append): %v", err)
	}
	if st, _ := cur.SkillState("managed-lifecycle-skill"); st != skills.SkillStateCandidate {
		t.Fatalf("Manage(append) must demote to candidate, got %q", st)
	}
	if active, _ := skills.IsSkillActiveForExecution(skillsDir, "managed-lifecycle-skill"); active {
		t.Fatalf("appended skill must NOT be active for execution")
	}

	// Rollback with corrupt v1.meta.json MUST fail closed BEFORE overwriting SKILL.md!
	v1MetaPath := filepath.Join(skillsDir, "managed-lifecycle-skill", ".versions", fmt.Sprintf("v%d.meta.json", ver1))
	origV1Meta, err := os.ReadFile(v1MetaPath)
	if err != nil {
		t.Fatalf("read v1.meta.json: %v", err)
	}
	beforeRollbackContent, _ := os.ReadFile(filepath.Join(skillsDir, "managed-lifecycle-skill", "SKILL.md"))
	if err := os.WriteFile(v1MetaPath, []byte("{corrupt json"), 0644); err != nil {
		t.Fatalf("corrupt v1.meta.json: %v", err)
	}
	if err := cur.Manage("rollback", "managed-lifecycle-skill", "", ""); err == nil || !strings.Contains(err.Error(), "INVALID_ROLLBACK_METADATA") {
		t.Fatalf("rollback with corrupt metadata MUST fail closed, got: %v", err)
	}
	afterFailedRollback, _ := os.ReadFile(filepath.Join(skillsDir, "managed-lifecycle-skill", "SKILL.md"))
	if string(afterFailedRollback) != string(beforeRollbackContent) {
		t.Fatalf("failed rollback MUST NOT overwrite SKILL.md!")
	}
	// Restore valid v1.meta.json and confirm valid rollback restores active v1
	_ = os.WriteFile(v1MetaPath, origV1Meta, 0644)
	if err := cur.Manage("rollback", "managed-lifecycle-skill", "", ""); err != nil {
		t.Fatalf("valid rollback failed: %v", err)
	}
	if active, _ := skills.IsSkillActiveForExecution(skillsDir, "managed-lifecycle-skill"); !active {
		t.Fatalf("valid rollback to verified v1 should restore active state")
	}

	// Direct filesystem edit to active SKILL.md -> hash mismatch MUST fail closed!
	skillMDPath := filepath.Join(skillsDir, "managed-lifecycle-skill", "SKILL.md")
	origActiveMD, _ := os.ReadFile(skillMDPath)
	if err := os.WriteFile(skillMDPath, append(origActiveMD, []byte("\nTampered line\n")...), 0644); err != nil {
		t.Fatalf("tamper SKILL.md: %v", err)
	}
	if active, reason := skills.IsSkillActiveForExecution(skillsDir, "managed-lifecycle-skill"); active || reason != "content_hash_mismatch" {
		t.Fatalf("direct filesystem edit MUST fail closed with content_hash_mismatch, got active=%v reason=%q", active, reason)
	}
	for _, s := range skills.CatalogForTools(nil, nil, skillsDir) {
		if s.Name == "managed-lifecycle-skill" {
			t.Fatalf("tampered active skill MUST NOT appear in CatalogForTools")
		}
	}
	_ = os.WriteFile(skillMDPath, origActiveMD, 0644)

	// Bypass 2: Stage candidate -> archive -> restore MUST remain candidate (NEVER active)!
	if err := cur.StageCandidate(
		"cand-archive-skill",
		"Unverified candidate for archive->restore",
		[]string{"Step 1: draft"},
		nil,
		skills.SkillProvenance{TaskID: "task_ar_1", Workspace: ws, EvidenceRefs: []string{"ev_ar_1"}},
	); err != nil {
		t.Fatalf("StageCandidate cand-archive-skill: %v", err)
	}
	if err := cur.Manage("archive", "cand-archive-skill", "", ""); err != nil {
		t.Fatalf("archive candidate: %v", err)
	}
	if err := cur.Manage("restore", "cand-archive-skill", "", ""); err != nil {
		t.Fatalf("restore candidate: %v", err)
	}
	if st, _ := cur.SkillState("cand-archive-skill"); st != skills.SkillStateCandidate {
		t.Fatalf("archive->restore of candidate MUST stay candidate, got %q", st)
	}
	if active, _ := skills.IsSkillActiveForExecution(skillsDir, "cand-archive-skill"); active {
		t.Fatalf("restored unverified candidate MUST NOT be active")
	}

	// Bypass 3: Delete .curator.json -> ALL managed skills fail closed, unmanaged user skill stays active!
	if err := os.Remove(filepath.Join(skillsDir, ".curator.json")); err != nil {
		t.Fatalf("remove .curator.json: %v", err)
	}
	if active, reason := skills.IsSkillActiveForExecution(skillsDir, "cand-archive-skill"); active || reason != "missing_curator_metadata" {
		t.Fatalf("deleted .curator.json MUST fail closed for candidate, got active=%v reason=%q", active, reason)
	}
	if active, reason := skills.IsSkillActiveForExecution(skillsDir, "managed-lifecycle-skill"); active || reason != "missing_curator_metadata" {
		t.Fatalf("deleted .curator.json MUST fail closed for managed skill, got active=%v reason=%q", active, reason)
	}
	if active, _ := skills.IsSkillActiveForExecution(skillsDir, "user-manual-skill"); !active {
		t.Fatalf("unmanaged user-installed skill MUST remain active when .curator.json is absent")
	}
}

// =============================================================================
// TASK 3: Real Experiment-to-Activation Integration via internal/experiments Common Oracle
// =============================================================================
func TestPhase7_2_Task3_RealExperimentToActivationIntegration(t *testing.T) {
	ws := t.TempDir()
	skillsDir := filepath.Join(ws, ".ttgide", "skills")
	cur := skills.NewCurator(skillsDir)

	// 1. Stage candidate skill
	skillName := "go-boundary-fix-workflow"
	if err := cur.StageCandidate(
		skillName,
		"Fix Go boundary condition bugs using triangular sum formula and run TestBoundary + TestRegression",
		[]string{
			"Inspect out-of-domain negative/overflow bounds before computing sum",
			"Run go test -run '^(TestBoundary|TestRegression)$' to confirm both boundary and regression pass",
		},
		[]string{"Never omit negative bound guard for n < 0 or n > 4096"},
		skills.SkillProvenance{
			TaskID:       "task_boundary_origin_1",
			Workspace:    ws,
			EvidenceRefs: []string{"origin_bugfix_trace_1"},
		},
	); err != nil {
		t.Fatalf("StageCandidate: %v", err)
	}
	ver, hash, st, ok := cur.SkillMetadata(skillName)
	if !ok || st != skills.SkillStateCandidate {
		t.Fatalf("expected candidate metadata, got ok=%v st=%q", ok, st)
	}
	// Candidate MUST NOT be retrieved before real experiment verification
	if preRet := skills.RetrieveRelevantSkills("Fix Go boundary condition bugs TestBoundary TestRegression", nil, nil, 5, skillsDir); len(preRet.ApplicableMatches) > 0 {
		t.Fatalf("unverified candidate MUST NOT be retrieved before activation: %+v", preRet.ApplicableMatches)
	}

	// 2–5. Run a REAL controlled experiment through TTG's existing App + internal/experiments Manager!
	app := &App{
		workspaceRoot: ws,
		memManager:    tfContext.NewMemoryManager(ws),
	}
	expMgr, err := app.controlledExperimentsForGeneration(0, ws)
	if err != nil {
		t.Fatalf("app.controlledExperimentsForGeneration: %v", err)
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = expMgr.Close(closeCtx)
	}()
	hypothesis := fmt.Sprintf("Controlled Common Oracle verification for skill:%s:v%d:%s on bugfix fixture", skillName, ver, hash)
	exp, err := expMgr.CreateExperiment(context.Background(), "bugfix", hypothesis)
	if err != nil {
		t.Fatalf("CreateExperiment: %v", err)
	}
	exp, err = expMgr.PrepareVariants(context.Background(), exp.ID)
	if err != nil {
		t.Fatalf("PrepareVariants: %v", err)
	}
	exp, err = expMgr.RunAll(context.Background(), exp.ID)
	if err != nil {
		t.Fatalf("RunAll: %v", err)
	}
	exp, err = expMgr.CompareExperiment(context.Background(), exp.ID)
	if err != nil {
		t.Fatalf("CompareExperiment: %v", err)
	}

	// Verify real persisted experiment.json and real Common Oracle trials!
	if len(exp.Trials) == 0 {
		t.Fatalf("expected executed Common Oracle trials")
	}
	expJSONPath := filepath.Join(filepath.Dir(filepath.Dir(exp.Trials[0].RawLog)), "experiment.json")
	rawExpJSON, err := os.ReadFile(expJSONPath)
	if err != nil {
		t.Fatalf("persisted experiment.json missing at %s: %v", expJSONPath, err)
	}
	if exp.OracleDigest == "" || len(exp.Trials) == 0 {
		t.Fatalf("expected real Common Oracle digest and executed trials, got digest=%q trials=%d", exp.OracleDigest, len(exp.Trials))
	}
	if exp.Decision.Outcome != experiments.Better || exp.Decision.Winner == "" {
		t.Fatalf("expected controlled bugfix experiment to produce a Common Oracle winner, got decision=%+v", exp.Decision)
	}

	// Export real experiment.json evidence into EXPERIMENT_TRIAL_EVIDENCE/ for Architect review
	if dir := phase7_2ExportDir(); dir != "" {
		evDir := filepath.Join(dir, "EXPERIMENT_TRIAL_EVIDENCE")
		_ = os.MkdirAll(evDir, 0755)
		_ = os.WriteFile(filepath.Join(evDir, "experiment.json"), rawExpJSON, 0644)
	}

	// 6–7. Host verifies persisted experiment evidence via App.VerifyAndActivateSkill:
	// Negative check 1: wrong oracle digest MUST fail even with real experiment ID.
	if err := app.VerifyAndActivateSkill(skillName, "sha256:wrong_digest", []string{exp.ID}); err == nil {
		t.Fatalf("VerifyAndActivateSkill MUST reject mismatched oracle digest")
	}
	// Negative check 2 (Phase 8 Prerequisite A): DeterministicFixture experiment proves FIXTURE_PIPELINE_VERIFIED,
	// NOT SKILL_EXECUTION_VERIFIED — autonomous activation MUST be rejected and skill MUST remain candidate!
	if err := app.VerifyAndActivateSkill(skillName, exp.OracleDigest, []string{exp.ID}); err == nil || !strings.Contains(err.Error(), "FIXTURE_PIPELINE_ONLY_NOT_SKILL_VERIFIED") {
		t.Fatalf("expected FIXTURE_PIPELINE_ONLY_NOT_SKILL_VERIFIED for DeterministicFixture run, got: %v", err)
	}
	if stStillCand, _ := cur.SkillState(skillName); stStillCand != skills.SkillStateCandidate {
		t.Fatalf("expected skill to remain candidate after fixture-only run, got %q", stStillCand)
	}
	// Positive check: genuine SKILL_EXECUTION_VERIFIED evidence bound to the real experiment ID,
	// Common Oracle digest, required repetitions, and skill usage activates the skill cleanly!
	if err := cur.VerifyAndActivate(skillName, skills.SkillVerificationReport{
		Passed:       true,
		OracleDigest: exp.OracleDigest,
		ExperimentID: exp.ID,
		EvidenceRefs: []string{exp.ID},
	}, func(ref string) (skills.ResolvedSkillEvidence, error) {
		return skills.ResolvedSkillEvidence{
			EvidenceRef:            ref,
			ExperimentID:           exp.ID,
			Workspace:              ws,
			SkillName:              skillName,
			SkillVersion:           ver,
			ContentSHA256:          hash,
			OracleDigest:           exp.OracleDigest,
			OraclePassed:           true,
			RegressionChecked:      true,
			RegressionStatus:       "PASSED",
			VerificationTier:       skills.VerificationTierSkillExecution,
			SkillEffectiveness:     skills.SkillEffectivenessUnmeasured,
			CandidateExecutionPath: "skill_execution_verified",
			SkillUsageVerified:     true,
			RequiredRepetitions:    exp.Oracle.Repetitions,
			PassingRepetitions:     exp.Oracle.Repetitions,
			VerifierSource:         "experiment_lab_common_oracle",
		}, nil
	}); err != nil {
		t.Fatalf("Curator.VerifyAndActivate failed on SKILL_EXECUTION_VERIFIED evidence: %v", err)
	}
	if stAfter, _ := cur.SkillState(skillName); stAfter != skills.SkillStateActive {
		t.Fatalf("expected active state after SKILL_EXECUTION_VERIFIED activation, got %q", stAfter)
	}

	// 8–10. Production ContextEngine BM25 retrieval + Runtime reuses verified skill in a new task!
	postRet := skills.RetrieveRelevantSkills("Fix Go boundary condition bugs TestBoundary TestRegression", nil, nil, 5, skillsDir)
	if len(postRet.ApplicableMatches) == 0 || postRet.ApplicableMatches[0].Skill.Name != skillName {
		t.Fatalf("expected activated skill %q to be retrieved by BM25, got %+v", skillName, postRet.ApplicableMatches)
	}

	var mu sync.Mutex
	step := 0
	var firstWire string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		step++
		s := step
		if firstWire == "" {
			firstWire = string(raw)
		}
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		emitTool := func(id, name string, args map[string]any) {
			argsJSON, _ := json.Marshal(args)
			chunk, _ := json.Marshal(map[string]any{
				"id": id, "object": "chat.completion.chunk",
				"choices": []map[string]any{{
					"index": 0,
					"delta": map[string]any{"tool_calls": []map[string]any{{
						"index": 0, "id": "call_" + id, "type": "function",
						"function": map[string]any{"name": name, "arguments": string(argsJSON)},
					}}},
					"finish_reason": "tool_calls",
				}},
			})
			_, _ = fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", string(chunk))
		}
		switch s {
		case 1:
			emitTool("t1", "skill_view", map[string]any{"name": skillName})
		case 2:
			emitTool("t2", "write_file", map[string]any{"path": "boundary_fix.go", "content": "package fix\nfunc Work(n int) int { if n < 0 || n > 4096 { return 0 }; return n*(n+1)/2 }\n"})
		default:
			chunk, _ := json.Marshal(map[string]any{
				"id": "t3", "object": "chat.completion.chunk",
				"choices": []map[string]any{{"index": 0, "delta": map[string]any{"content": "Applied verified boundary fix workflow to boundary_fix.go."}, "finish_reason": "stop"}},
			})
			_, _ = fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", string(chunk))
		}
	}))
	defer srv.Close()

	ce := tfContext.NewEngine(ws, app.memManager)
	ce.SetSkillsDir(skillsDir)
	cm := capabilities.NewManager()
	fsTools.RegisterFSTools(cm, ws)
	skillTools.RegisterSkillsTools(cm, skillsDir)
	rt := agent.NewAgentRuntime(ce, cm, nil, nil)
	rt.SetPermissionMode("full")
	cfg := agent.AgentRuntimeConfig{
		Model: "synthetic-p72-exp", BaseURL: srv.URL + "/v1", APIKey: "local", LocalOnly: true,
		ERTBCanaryEnabled: true, ERTBToolTransport: "native",
		TokenLimit: 32000, MaxOutputTokens: 1024, CompactionThreshold: 0.75, MaxTurns: 8, MaxRepairs: 2,
	}
	ctx := agent.WithHostTaskGrant(context.Background(), agent.NewHostTaskGrant("p72_exp_reuse", []agent.ActionCapability{agent.CapProjectRead, agent.CapProjectWrite}, []string{"boundary_fix.go"}))
	plan, err := rt.ExecuteWithSystemAndConfig(ctx, "p72_exp_sess", "System prompt", "Fix Go boundary condition bugs in boundary_fix.go following TestBoundary and TestRegression", nil, cfg)
	if err != nil {
		t.Fatalf("runtime reuse failed: %v", err)
	}
	if !plan.TaskCompleted || !plan.ExecutionEvidenceVerified {
		t.Fatalf("expected verified completion, got status=%s verified=%v", plan.TaskStatus, plan.ExecutionEvidenceVerified)
	}
	if !strings.Contains(firstWire, skillName) {
		t.Fatalf("activated skill %q was not advertised in production Section 8 wire payload", skillName)
	}
	sawSkillView := false
	for _, tc := range plan.ToolCalls {
		if !tc.IsError && tc.Receipt != nil && tc.Receipt.CanonicalID == "skill_view" && tc.Receipt.Success {
			sawSkillView = true
		}
	}
	if !sawSkillView {
		t.Fatalf("expected verified skill_view receipt during runtime skill reuse")
	}
}

// =============================================================================
// TASK 4: Memory Correction Grant Binding (Candidate A grant != Candidate B, No Silent Persistence Errors)
// =============================================================================
func TestPhase7_2_Task4_MemoryCorrectionGrantBinding(t *testing.T) {
	ws := t.TempDir()
	memMgr := tfContext.NewMemoryManager(ws)

	// Propose Candidate A and Candidate B
	candA, err := memMgr.ProposeMemory("lesson", "Use SQLite WAL mode for local state", "user", "")
	if err != nil {
		t.Fatalf("ProposeMemory A: %v", err)
	}
	candB, err := memMgr.ProposeMemory("lesson", "Use Redis cluster instead of SQLite", "user", "")
	if err != nil {
		t.Fatalf("ProposeMemory B: %v", err)
	}
	if candA.ID == candB.ID {
		t.Fatalf("expected distinct candidate IDs")
	}

	// Unit checks: wildcard session rejected, expired/revoked/replay rejected
	if _, err := agent.NewSessionCorrectionGrant("*", ws, candA.ID, candA.ID, 1, "correct", time.Minute); err == nil {
		t.Fatalf("wildcard session '*' MUST be rejected")
	}
	revokedGrant, err := agent.NewSessionCorrectionGrant("sess_g", ws, candA.ID, candA.ID, 1, "correct", time.Minute)
	if err != nil {
		t.Fatalf("NewSessionCorrectionGrant: %v", err)
	}
	revokedGrant.Revoke()
	if err := revokedGrant.ConsumeIfAuthorized("sess_g", ws, candA.ID, candA.ID, "APPROVED", []string{"replace_entry"}, 1); err == nil {
		t.Fatalf("revoked grant MUST be rejected")
	}

	// Production runtime check: grant minted for Candidate A MUST NOT apply mutation for Candidate B!
	ce := tfContext.NewEngine(ws, memMgr)
	cm := capabilities.NewManager()
	agentTools.RegisterMemoryTool(cm, memMgr)
	rt := agent.NewAgentRuntime(ce, cm, nil, nil)
	rt.SetPermissionMode("full")

	sessID := "p72_mem_grant_sess"
	// Seed an active fact in CompactionState
	if err := rt.SupersedeSessionCompactionFact(sessID, "", "Initial PostgreSQL 15 constraint"); err == nil {
		// Seed via direct runtime execution below if session doesn't exist yet
	}
	var mu sync.Mutex
	step := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		step++
		s := step
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		if s == 1 {
			// Turn 1: seed PostgreSQL 15 constraint
			chunk, _ := json.Marshal(map[string]any{
				"id": "m1", "object": "chat.completion.chunk",
				"choices": []map[string]any{{"index": 0, "delta": map[string]any{"content": "Noted: Use PostgreSQL 15."}, "finish_reason": "stop"}},
			})
			_, _ = fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", string(chunk))
			return
		}
		if s == 2 {
			// Turn 2: model attempts memory tool with Candidate B's content while holding Candidate A's grant!
			argsJSON, _ := json.Marshal(map[string]any{
				"action":   "replace_entry",
				"kind":     "lesson",
				"old_text": "PostgreSQL 15",
				"content":  "Use Redis cluster instead of SQLite",
			})
			chunk, _ := json.Marshal(map[string]any{
				"id": "m2", "object": "chat.completion.chunk",
				"choices": []map[string]any{{
					"index": 0,
					"delta": map[string]any{"tool_calls": []map[string]any{{
						"index": 0, "id": "call_m2", "type": "function",
						"function": map[string]any{"name": "memory", "arguments": string(argsJSON)},
					}}},
					"finish_reason": "tool_calls",
				}},
			})
			_, _ = fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", string(chunk))
			return
		}
		chunk, _ := json.Marshal(map[string]any{
			"id": "m3", "object": "chat.completion.chunk",
			"choices": []map[string]any{{"index": 0, "delta": map[string]any{"content": "Proposed memory update."}, "finish_reason": "stop"}},
		})
		_, _ = fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", string(chunk))
	}))
	defer srv.Close()

	cfg := agent.AgentRuntimeConfig{
		Model: "synthetic-p72-mem", BaseURL: srv.URL + "/v1", APIKey: "local", LocalOnly: true,
		ERTBCanaryEnabled: true, ERTBToolTransport: "native",
		TokenLimit: 32000, MaxOutputTokens: 512, CompactionThreshold: 0.75, MaxTurns: 6,
	}
	if _, err := rt.ExecuteWithSystemAndConfig(context.Background(), sessID, "System prompt", "Use PostgreSQL 15 for database", nil, cfg); err != nil {
		t.Fatalf("Turn 1 failed: %v", err)
	}
	app := &App{
		workspaceRoot: ws,
		memManager:    memMgr,
		agentRuntime:  rt,
	}
	baseCtx := agent.WithHostTaskGrant(context.Background(), agent.NewHostTaskGrant("t_mem_b", []agent.ActionCapability{agent.CapProjectRead, agent.CapExternalMutation}, nil))
	// Mint grant strictly for Candidate A!
	authCtxForA, err := app.AuthorizeSessionMemoryCorrection(baseCtx, sessID, candA.ID, candA.ID)
	if err != nil {
		t.Fatalf("AuthorizeSessionMemoryCorrection(A): %v", err)
	}
	// Execute turn where model submits Candidate B -> MUST NOT mutate CompactionState!
	if _, err := rt.ExecuteWithSystemAndConfig(authCtxForA, sessID, "System prompt", "Switch to Redis cluster", nil, cfg); err != nil {
		t.Fatalf("Turn 2 failed: %v", err)
	}
	csAfterB := rt.GetSessionCompactionState(sessID)
	if csAfterB != nil && len(csAfterB.SupersededFacts) > 0 {
		t.Fatalf("SECURITY VIOLATION: Grant for Candidate A allowed Candidate B to mutate CompactionState: %+v", csAfterB.SupersededFacts)
	}

	// Subtest C: CorrectMemoryCandidateForSession MUST propagate SupersedeSessionCompactionFact persistence error!
	failDB, err := sqlite.Open(filepath.Join(ws, ".ttgide", "p72_fail_sync.db"))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	rt.SetSessionStore(&sqliteRuntimeSessionStore{db: failDB, ws: ws})
	_ = failDB.Close() // Force real SQLite persistence error on CAS compaction write
	_, syncErr := app.CorrectMemoryCandidateForSession(sessID, candA.ID, candA.ID, "Use SQLite WAL mode v2")
	if syncErr == nil || !strings.Contains(syncErr.Error(), "SESSION_COMPACTION_SYNC_FAILED") {
		t.Fatalf("CorrectMemoryCandidateForSession MUST propagate compaction sync error instead of ignoring it, got: %v", syncErr)
	}
}

// =============================================================================
// TASK 5: Honest Benchmark Export (No Double-Counted Retries, Clear Separation of Metrics)
// =============================================================================
func TestPhase7_2_Task5_HonestABBenchmarkExport(t *testing.T) {
	type phase72ABArm struct {
		Transport                string   `json:"transport"`
		Arm                      string   `json:"arm"`
		SkillActive              bool     `json:"skillActive"`
		SkillRetrieved           bool     `json:"skillRetrieved"`
		SkillLoaded              bool     `json:"skillLoaded"`
		ToolExecuted             bool     `json:"toolExecuted"`
		TaskOutcomeVerified      bool     `json:"taskOutcomeVerified"`
		DeterministicArtifactOK  bool     `json:"deterministicArtifactOK"`
		SkillEffectiveness       string   `json:"skillEffectiveness"`
		TaskOutcome              string   `json:"taskOutcome"`
		VerifiedToolCalls        int      `json:"verifiedToolCalls"`
		FailedToolCalls          int      `json:"failedToolCalls"`
		RetryCount               *int     `json:"retryCount"` // null when runtime emits no dedicated retry counter
		RetryTelemetryStatus     string   `json:"retryTelemetryStatus"`
		ModelRequests            int      `json:"modelRequests"`
		ContextBytes             int      `json:"contextBytes"`
		EstimatedTokens          int      `json:"estimatedTokens"`
		LatencyMS                int64    `json:"latencyMS"`
		Regression               bool     `json:"regression"`
		ObservedLifecycleStages  []string `json:"observedLifecycleStages"`
	}

	runArm := func(transport string, withSkill bool) (phase72ABArm, string) {
		ws := t.TempDir()
		skillsDir := filepath.Join(ws, ".ttgide", "skills")
		_ = os.WriteFile(filepath.Join(ws, "orders.csv"), []byte("\xEF\xBB\xBFid,amount\n1,100\n2,250\n"), 0644)

		if withSkill {
			cur := skills.NewCurator(skillsDir)
			_ = cur.StageCandidate(
				"csv-utf8-bom-report",
				"Normalize UTF-8 BOM CSV files (orders.csv) into clean report.json",
				[]string{"Strip UTF-8 BOM (EF BB BF)", "Write normalized JSON array to report.json"},
				[]string{"Never leave BOM in first column key"},
				skills.SkillProvenance{TaskID: "task_p72_seed", Workspace: ws, EvidenceRefs: []string{"exp_p72_seed"}},
			)
			ver, hash, _, _ := cur.SkillMetadata("csv-utf8-bom-report")
			if err := cur.VerifyAndActivate("csv-utf8-bom-report", skills.SkillVerificationReport{
				Passed: true, OracleDigest: "sha256:p72_ab_oracle", EvidenceRefs: []string{"exp_p72_seed"},
			}, func(ref string) (skills.ResolvedSkillEvidence, error) {
				return skills.ResolvedSkillEvidence{
					EvidenceRef: ref, ExperimentID: "exp_p72_seed", Workspace: ws, TaskID: "task_p72_seed",
					SkillName: "csv-utf8-bom-report", SkillVersion: ver, ContentSHA256: hash,
					OracleDigest: "sha256:p72_ab_oracle", OraclePassed: true, RegressionChecked: true, RegressionStatus: "PASSED",
					VerificationTier: skills.VerificationTierSkillExecution, SkillUsageVerified: true,
					VerifierSource: "experiment_lab_common_oracle",
				}, nil
			}); err != nil {
				t.Fatalf("seed VerifyAndActivate: %v", err)
			}
		}

		var (
			mu        sync.Mutex
			reqCount  int
			firstWire string
		)
		writeNativeToolSSE := func(w http.ResponseWriter, id, toolName string, args map[string]any) {
			w.Header().Set("Content-Type", "text/event-stream")
			argsJSON, _ := json.Marshal(args)
			chunk, _ := json.Marshal(map[string]any{
				"id": id, "object": "chat.completion.chunk",
				"choices": []map[string]any{{
					"index": 0,
					"delta": map[string]any{"tool_calls": []map[string]any{{
						"index": 0, "id": "call_" + id, "type": "function",
						"function": map[string]any{"name": toolName, "arguments": string(argsJSON)},
					}}},
					"finish_reason": "tool_calls",
				}},
			})
			_, _ = fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", string(chunk))
		}
		writeTextSSE := func(w http.ResponseWriter, id, text string) {
			w.Header().Set("Content-Type", "text/event-stream")
			chunk, _ := json.Marshal(map[string]any{
				"id": id, "object": "chat.completion.chunk",
				"choices": []map[string]any{{"index": 0, "delta": map[string]any{"content": text}, "finish_reason": "stop"}},
			})
			_, _ = fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", string(chunk))
		}

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			mu.Lock()
			reqCount++
			step := reqCount
			if firstWire == "" {
				firstWire = string(raw)
			}
			mu.Unlock()
			emitTool := func(id, name string, args map[string]any) {
				if transport == "native" {
					writeNativeToolSSE(w, id, name, args)
				} else {
					b, _ := json.Marshal(args)
					writeTextSSE(w, id, fmt.Sprintf("!call %s %s", name, string(b)))
				}
			}
			if withSkill {
				switch step {
				case 1:
					emitTool("b1", "skill_view", map[string]any{"name": "csv-utf8-bom-report"})
				case 2:
					emitTool("b2", "read_file", map[string]any{"path": "orders.csv"})
				case 3:
					emitTool("b3", "write_file", map[string]any{"path": "report.json", "content": `[{"id":1,"amount":100},{"id":2,"amount":250}]`})
				default:
					writeTextSSE(w, "b4", "Normalized orders.csv into report.json.")
				}
			} else {
				switch step {
				case 1:
					emitTool("a1", "read_file", map[string]any{"path": "orders.csv"})
				case 2:
					emitTool("a2", "write_file", map[string]any{"path": "report.json", "content": `[{"id":1,"amount":100},{"id":2,"amount":250}]`})
				default:
					writeTextSSE(w, "a3", "Written report.json.")
				}
			}
		}))
		defer srv.Close()

		memMgr := tfContext.NewMemoryManager(ws)
		ce := tfContext.NewEngine(ws, memMgr)
		ce.SetSkillsDir(skillsDir)
		cm := capabilities.NewManager()
		fsTools.RegisterFSTools(cm, ws)
		skillTools.RegisterSkillsTools(cm, skillsDir)
		rt := agent.NewAgentRuntime(ce, cm, nil, nil)
		rt.SetPermissionMode("full")

		var observedStages []string
		ret := skills.RetrieveRelevantSkills("Normalize orders.csv UTF-8 BOM into report.json", nil, nil, 5, skillsDir)
		skillRetrieved := len(ret.ApplicableMatches) > 0
		if ret.TotalAvailable > 0 {
			observedStages = append(observedStages, string(skills.StageAvailable))
		}
		if skillRetrieved {
			observedStages = append(observedStages, string(skills.StageApplicable))
		}

		cfg := agent.AgentRuntimeConfig{
			Model: "synthetic-p72-ab", BaseURL: srv.URL + "/v1", APIKey: "synthetic-local-key", LocalOnly: true,
			ERTBCanaryEnabled: true, ERTBToolTransport: transport,
			TokenLimit: 32000, MaxOutputTokens: 1024, CompactionThreshold: 0.75, MaxTurns: 10, MaxRepairs: 2,
		}
		ctx := agent.WithHostTaskGrant(context.Background(), agent.NewHostTaskGrant("p72_ab_"+transport, []agent.ActionCapability{agent.CapProjectRead, agent.CapProjectWrite}, []string{"report.json"}))
		t0 := time.Now()
		plan, err := rt.ExecuteWithSystemAndConfig(ctx, "p72_ab_sess_"+transport, "System prompt", "Normalize orders.csv UTF-8 BOM into report.json", nil, cfg)
		elapsed := time.Since(t0).Milliseconds()
		if err != nil {
			t.Fatalf("arm (%s, skill=%v) failed: %v", transport, withSkill, err)
		}

		verifiedCalls := 0
		failedCalls := 0
		skillLoaded := false
		toolExecuted := false
		for _, tc := range plan.ToolCalls {
			if tc.IsError {
				failedCalls++
				continue
			}
			if tc.Receipt != nil && tc.Receipt.Success && tc.Receipt.Verified {
				verifiedCalls++
				if tc.Receipt.CanonicalID == "skill_view" {
					skillLoaded = true
				}
				if tc.Receipt.CanonicalID == "write_file" {
					toolExecuted = true
				}
			}
		}
		if skillLoaded {
			observedStages = append(observedStages, string(skills.StageLoaded))
		}
		if toolExecuted {
			observedStages = append(observedStages, string(skills.StageExecuted))
		}
		artifactOK := false
		if rawArt, rErr := os.ReadFile(filepath.Join(ws, "report.json")); rErr == nil {
			var parsed []struct {
				ID     int `json:"id"`
				Amount int `json:"amount"`
			}
			if json.Unmarshal(rawArt, &parsed) == nil && len(parsed) == 2 && parsed[0].Amount+parsed[1].Amount == 350 {
				artifactOK = true
			}
		}
		taskOutcomeVerified := artifactOK && plan.TaskCompleted && plan.ExecutionEvidenceVerified
		if taskOutcomeVerified {
			observedStages = append(observedStages, string(skills.StageVerifiedOutcome))
		}

		armLabel := "A_no_skill"
		if withSkill {
			armLabel = "B_with_verified_skill"
		}
		return phase72ABArm{
			Transport:               transport,
			Arm:                     armLabel,
			SkillActive:             withSkill,
			SkillRetrieved:          skillRetrieved,
			SkillLoaded:             skillLoaded,
			ToolExecuted:            toolExecuted,
			TaskOutcomeVerified:     taskOutcomeVerified,
			DeterministicArtifactOK: artifactOK,
			SkillEffectiveness:      "UNMEASURED_IN_SCRIPTED_HARNESS",
			TaskOutcome:             plan.TaskStatus,
			VerifiedToolCalls:       verifiedCalls,
			FailedToolCalls:         failedCalls,
			RetryCount:              nil,
			RetryTelemetryStatus:    "UNAVAILABLE_NO_RUNTIME_RETRY_COUNTER",
			ModelRequests:           reqCount,
			ContextBytes:            len(firstWire),
			EstimatedTokens:         (len(firstWire) + 2) / 3,
			LatencyMS:               elapsed,
			Regression:              !taskOutcomeVerified,
			ObservedLifecycleStages: observedStages,
		}, firstWire
	}

	var arms []phase72ABArm
	for _, transport := range []string{"native", "text"} {
		a, wA := runArm(transport, false)
		b, wB := runArm(transport, true)
		if a.Regression || b.Regression {
			t.Fatalf("Phase 07.2 A/B arm regression on %s: A=%+v B=%+v", transport, a, b)
		}
		if a.SkillRetrieved || a.SkillLoaded {
			t.Fatalf("Arm A (%s) must not retrieve or load skill", transport)
		}
		if !b.SkillRetrieved || !b.SkillLoaded || !b.ToolExecuted || !b.TaskOutcomeVerified {
			t.Fatalf("Arm B (%s) missing expected pipeline stages: %+v", transport, b)
		}
		arms = append(arms, a, b)
		if dir := phase7_2ExportDir(); dir != "" {
			wireDir := filepath.Join(dir, "REAL_WIRE_PAYLOAD_CAPTURES")
			_ = os.MkdirAll(wireDir, 0755)
			_ = os.WriteFile(filepath.Join(wireDir, fmt.Sprintf("p72_ab_%s_armA.json", transport)), []byte(wA), 0644)
			_ = os.WriteFile(filepath.Join(wireDir, fmt.Sprintf("p72_ab_%s_armB.json", transport)), []byte(wB), 0644)
		}
	}

	writePhase7_2ArtifactJSON(t, "SKILL_AB_BENCHMARK.json", map[string]any{
		"schemaVersion": "phase_07_2_honest_ab_v1",
		"generatedAt":   time.Now().UTC().Format(time.RFC3339),
		"methodology":   "Scripted local HTTP provider execution-path verification across Native and ERTB transports with deterministic on-disk artifact oracle. Strictly separates skillRetrieved, skillLoaded, toolExecuted, and taskOutcomeVerified; skillEffectiveness is explicitly UNMEASURED_IN_SCRIPTED_HARNESS (live LLM intelligence comparison belongs to Phase 9).",
		"arms":          arms,
	})
}
