package main

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ttgide/internal/agent"
	"ttgide/internal/capabilities"
	skilltools "ttgide/internal/capabilities/tools/skills"
	tfContext "ttgide/internal/context"
	"ttgide/internal/skills"
	"ttgide/internal/storage/sqlite"
)

func TestAssistantAutoApproveAppliesOnlyToDesktopFullOperations(t *testing.T) {
	ctx := context.WithValue(context.Background(), desktopAssistantTurnKey{}, "asst_local")
	req := agent.TaskAuthorizationRequest{
		SessionID: "asst_local", PermissionMode: "full", ToolName: "tool_forge", ToolAction: "create",
		RequestedCapabilities: []agent.ActionCapability{agent.CapExternalMutation},
	}
	if !autoApproveAssistantOperation(ctx, req) {
		t.Fatal("local full mode should allow creating a reusable tool")
	}
	if autoApproveAssistantOperation(context.Background(), req) {
		t.Fatal("remote request must not inherit desktop approval")
	}
	req.ToolAction = "delete"
	if autoApproveAssistantOperation(ctx, req) {
		t.Fatal("forge deletion needs its own authorization")
	}
	req.ToolName, req.ToolAction = "browser_control", "open"
	if !autoApproveAssistantOperation(ctx, req) {
		t.Fatal("local full mode should allow navigation")
	}
	req.PermissionMode = "ask"
	if autoApproveAssistantOperation(ctx, req) {
		t.Fatal("ask mode must retain approval")
	}
}

func TestForgedGoToolRegistersAndUsesIsolatedKernel(t *testing.T) {
	m := capabilities.NewManager()
	skilltools.RegisterSkillsTools(m, filepath.Join(t.TempDir(), ".ttgide", "skills"))
	m.Register(capabilities.Tool{
		Definition: capabilities.ToolDefinition{Name: "execute_code"},
		Handler: func(_ context.Context, args map[string]any) (string, error) {
			if args["max_tool_calls"] != 0 || args["reset"] != true || args["_session_id"] != "asst_test:forge:custom_echo" {
				t.Fatalf("unexpected kernel limits: %v", args)
			}
			if code, _ := args["code"].(string); strings.Contains(code, "{{TTG_TOOL_ARGS}}") || !strings.Contains(code, "sample") {
				t.Fatalf("input was not substituted: %s", code)
			}
			return "sample", nil
		},
	})
	ctx, sink := capabilities.WithToolEvidenceSink(t.Context())
	_, err := m.Execute(ctx, "tool_forge", map[string]any{
		"action": "create", "name": "echo", "description": "Echo input JSON using Go", "runtime": "go",
		"script": `import "fmt"; fmt.Println({{TTG_TOOL_ARGS}})`,
	})
	if err != nil || sink.Snapshot().StateReadbackSHA256 == "" {
		t.Fatalf("forge did not verify its stored definition: %v", err)
	}
	out, err := m.Execute(ctx, "custom_echo", map[string]any{"input": "sample", "_session_id": "asst_test"})
	if err != nil || out != "sample" {
		t.Fatalf("registered tool returned %q, %v", out, err)
	}
}

func TestPhase8_PrereqA_FixtureCannotAutoActivate(t *testing.T) {
	ws := t.TempDir()
	skillsDir := filepath.Join(ws, ".ttgide", "skills")
	cur := skills.NewCurator(skillsDir)
	skillName := "prereq-a-fixture-skill"
	if err := cur.StageCandidate(skillName, "Boundary fix skill", []string{"Guard bounds"}, nil, skills.SkillProvenance{
		TaskID: "task_p8a", Workspace: ws, EvidenceRefs: []string{"ev_p8a"},
	}); err != nil {
		t.Fatalf("StageCandidate: %v", err)
	}
	ver, hash, _, _ := cur.SkillMetadata(skillName)

	app := &App{workspaceRoot: ws, memManager: tfContext.NewMemoryManager(ws)}
	expMgr, err := app.controlledExperimentsForGeneration(0, ws)
	if err != nil {
		t.Fatalf("controlledExperimentsForGeneration: %v", err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = expMgr.Close(ctx)
	}()
	hyp := fmt.Sprintf("Fixture pipeline run for skill:%s:v%d:%s", skillName, ver, hash)
	exp, err := expMgr.CreateExperiment(context.Background(), "bugfix", hyp)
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

	// DeterministicFixture experiment MUST NOT autonomously activate a skill as EXPERIMENTALLY_VERIFIED!
	if err := app.VerifyAndActivateSkill(skillName, exp.OracleDigest, []string{exp.ID}); err == nil {
		t.Fatalf("PRE-FIX BUG REPRODUCED (Prereq A): DeterministicFixture experiment autonomously activated skill %q without real skill execution evidence", skillName)
	}
	if st, _ := cur.SkillState(skillName); st != skills.SkillStateCandidate {
		t.Fatalf("expected skill to remain candidate after fixture-only run, got %q", st)
	}
}

func TestPhase8_PrereqB_FakeRegressionStringRejected(t *testing.T) {
	ws := t.TempDir()
	skillsDir := filepath.Join(ws, ".ttgide", "skills")
	cur := skills.NewCurator(skillsDir)
	skillName := "prereq-b-fake-reg-skill"
	if err := cur.StageCandidate(skillName, "Fake regression test", []string{"Step 1"}, nil, skills.SkillProvenance{
		TaskID: "task_p8b", Workspace: ws, EvidenceRefs: []string{"ev_p8b"},
	}); err != nil {
		t.Fatalf("StageCandidate: %v", err)
	}
	ver, hash, _, _ := cur.SkillMetadata(skillName)

	db, err := sqlite.Open(filepath.Join(ws, ".ttgide", "p8b.db"))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	defer db.Close()
	app := &App{workspaceRoot: ws, db: db, memManager: tfContext.NewMemoryManager(ws)}
	store, _ := tfContext.NewSQLiteLearningStore(db.Conn())
	lm := tfContext.NewLearningManager(store, app.memManager)
	rec, err := lm.RecordObservation(tfContext.LearningProposal{
		Workspace:          ws,
		TaskID:             "task_p8b",
		SourceKind:         tfContext.LearningSourceExperiment,
		Observation:        "Claimed pass via literal regression:passed string",
		EvidenceRefs:       []string{"regression:passed"},
		SourceFingerprint:  "fp_p8b",
		OracleDigest:       "sha256:fake_reg_digest",
		ApplicabilityScope: fmt.Sprintf("skill:%s:v%d:%s", skillName, ver, hash),
		OracleVerified:     true,
		IsModelGenerated:   false,
	})
	if err != nil {
		t.Fatalf("RecordObservation: %v", err)
	}
	if err := app.VerifyAndActivateSkill(skillName, "sha256:fake_reg_digest", []string{rec.ID}); err == nil {
		t.Fatalf("PRE-FIX BUG REPRODUCED (Prereq B): VerifyAndActivateSkill accepted literal string 'regression:passed' without real experiment/trial evidence")
	}
}

func TestPhase8_PrereqC_MemoryGrantZeroRevisionNotWildcard(t *testing.T) {
	ws := t.TempDir()
	grant, err := agent.NewSessionCorrectionGrant("sess_p8c", ws, "cand_1", "hash_1", 0, "correct", time.Minute)
	if err != nil {
		t.Fatalf("NewSessionCorrectionGrant: %v", err)
	}
	// 1. ExpectedBaseRevision=0 MUST NOT match currentBaseRevision=42!
	if err := grant.ConsumeIfAuthorized("sess_p8c", ws, "cand_1", "hash_1", "APPROVED", []string{"replace_entry"}, 42); err == nil {
		t.Fatalf("PRE-FIX BUG REPRODUCED (Prereq C): SessionCorrectionGrant with ExpectedBaseRevision=0 was accepted at revision 42!")
	}
	// 2. Mismatched ExpectedHash at consume time MUST be rejected!
	if err := grant.ConsumeIfAuthorized("sess_p8c", ws, "cand_1", "wrong_hash", "APPROVED", []string{"replace_entry"}, 0); err == nil {
		t.Fatalf("expected ExpectedHash mismatch to be rejected")
	}
	// 3. REJECTED candidate status MUST be rejected!
	if err := grant.ConsumeIfAuthorized("sess_p8c", ws, "cand_1", "hash_1", "REJECTED", []string{"replace_entry"}, 0); err == nil {
		t.Fatalf("expected REJECTED candidate status to be rejected")
	}
	// 4. Multi-op batch where ops[1].Action is disallowed MUST be rejected (not just ops[0])!
	if err := grant.ConsumeIfAuthorized("sess_p8c", ws, "cand_1", "hash_1", "APPROVED", []string{"replace_entry", "drop_all"}, 0); err == nil {
		t.Fatalf("expected disallowed second op in batch to be rejected")
	}
	// 5. Exact revision 0 + matching hash + valid status + valid actions SUCCEEDS once, then blocks replay!
	if err := grant.ConsumeIfAuthorized("sess_p8c", ws, "cand_1", "hash_1", "APPROVED", []string{"replace_entry", "patch"}, 0); err != nil {
		t.Fatalf("expected exact revision 0 grant to succeed, got: %v", err)
	}
	if err := grant.ConsumeIfAuthorized("sess_p8c", ws, "cand_1", "hash_1", "APPROVED", []string{"replace_entry"}, 0); err == nil {
		t.Fatalf("expected single-use grant replay to be rejected")
	}
}

func TestPhase8_Audit_HonestInitialWorkspaceAndHarnessOverview(t *testing.T) {
	ws := getInitialWorkspace()
	if ws == `C:\code\python\Anchuyennganh` {
		t.Fatalf("getInitialWorkspace must not return hardcoded developer path %q", ws)
	}
	app := &App{workspaceRoot: t.TempDir()}
	ov, err := app.GetHarnessOverview()
	if err != nil {
		t.Fatalf("GetHarnessOverview failed: %v", err)
	}
	if ov.Workspace == "" {
		t.Fatalf("expected non-empty workspace in overview")
	}
}
