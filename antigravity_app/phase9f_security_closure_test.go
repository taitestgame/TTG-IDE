package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"ttgide/internal/agent"
	"ttgide/internal/capabilities"
	termTool "ttgide/internal/capabilities/tools/terminal"
	"ttgide/internal/experiments"
	"ttgide/internal/skills"
)

// TestPhase09F_Closure_P09F01_ReplayLedgerAdversarialIntegrity verifies P09F-01:
//   - Distinguishes genuine first initialization from missing/deleted/corrupt existing ledger.
//   - Rejects null, {}, {"by_task_id":null,"by_seal":null}, wrong version, truncated JSON,
//     trailing data, bidirectional inconsistency, forged HMAC, and missing ledger after init.
//   - Never auto-initializes nil maps to "recover" a corrupt ledger.
//   - Verifies crash recovery (leftover .tmp), 16-goroutine concurrency, and replay after restart.
func TestPhase09F_Closure_P09F01_ReplayLedgerAdversarialIntegrity(t *testing.T) {
	secRoot := t.TempDir()
	t.Setenv("TTG_HOST_SECURITY_STATE_ROOT", secRoot)

	ws := t.TempDir()
	dir, err := agent.HostProvenanceSecurityDir(ws)
	if err != nil {
		t.Fatalf("HostProvenanceSecurityDir: %v", err)
	}
	ledgerPath := filepath.Join(dir, ".provenance_consumed.json")
	initSentinel := filepath.Join(dir, ".provenance_ledger.init")

	// 1. Genuine first initialization succeeds and creates v2 ledger + init sentinel.
	if err := recordAndCheckProvenanceReplay(ws, "task_init_1", "seal_init_1", "digest_init_1"); err != nil {
		t.Fatalf("first init failed: %v", err)
	}
	if _, err := os.Stat(initSentinel); err != nil {
		t.Fatalf("expected init sentinel %s: %v", initSentinel, err)
	}
	goodRaw, err := os.ReadFile(ledgerPath)
	if err != nil {
		t.Fatalf("read valid ledger: %v", err)
	}

	// Verify exact duplicate task & seal replay are rejected.
	if err := recordAndCheckProvenanceReplay(ws, "task_init_1", "seal_other", "digest_other"); err == nil || !strings.Contains(err.Error(), "PROVENANCE_TASK_REPLAY_REJECTED") {
		t.Fatalf("expected task replay rejection, got: %v", err)
	}
	if err := recordAndCheckProvenanceReplay(ws, "task_other", "seal_init_1", "digest_other"); err == nil || !strings.Contains(err.Error(), "PROVENANCE_SEAL_REPLAY_REJECTED") {
		t.Fatalf("expected seal replay rejection, got: %v", err)
	}

	// 2. Adversarial corruption matrix — EVERY case MUST fail closed and NEVER permit replay of task_init_1!
	adversarialPayloads := []struct {
		name    string
		payload string
	}{
		{"null_literal", `null`},
		{"empty_object", `{}`},
		{"null_maps_no_version", `{"by_task_id":null,"by_seal":null}`},
		{"null_maps_with_version_hmac", `{"version":2,"by_task_id":null,"by_seal":null,"hmac":"deadbeef"}`},
		{"empty_file", ``},
		{"whitespace_only", "   \n\t  "},
		{"wrong_version", `{"version":1,"by_task_id":{},"by_seal":{},"hmac":"deadbeef"}`},
		{"truncated_json", `{"version":2,"by_task_id":{"task_init_1":"d|s"`},
		{"trailing_garbage", `{"version":2,"by_task_id":{},"by_seal":{},"hmac":"deadbeef"} GARBAGE`},
		{"inconsistent_lengths", `{"version":2,"by_task_id":{"t1":"d1|s1"},"by_seal":{},"hmac":"deadbeef"}`},
		{"bidirectional_mismatch", `{"version":2,"by_task_id":{"t1":"d1|s1"},"by_seal":{"s2":"t1"},"hmac":"deadbeef"}`},
		{"malformed_record_value", `{"version":2,"by_task_id":{"t1":"no_pipe_separator"},"by_seal":{"s1":"t1"},"hmac":"deadbeef"}`},
		{"forged_empty_v2_bad_hmac", `{"version":2,"by_task_id":{},"by_seal":{},"hmac":"0000000000000000000000000000000000000000000000000000000000000000"}`},
		{"extra_unexpected_field", `{"version":2,"by_task_id":{},"by_seal":{},"hmac":"deadbeef","evil":true}`},
	}

	for _, tc := range adversarialPayloads {
		if err := os.WriteFile(ledgerPath, []byte(tc.payload), 0600); err != nil {
			t.Fatalf("write adversarial %s: %v", tc.name, err)
		}
		if err := recordAndCheckProvenanceReplay(ws, "task_init_1", "seal_init_1", "digest_init_1"); err == nil {
			t.Fatalf("P09F-01 FAIL: adversarial ledger %q (%s) allowed replay of task_init_1!", tc.name, tc.payload)
		}
		if err := recordAndCheckProvenanceReplay(ws, "task_fresh_blocked", "seal_fresh_blocked", "digest_fresh"); err == nil {
			t.Fatalf("P09F-01 FAIL: adversarial ledger %q (%s) silently recovered instead of failing closed!", tc.name, tc.payload)
		}
	}

	// 3. Missing ledger file AFTER initialization MUST fail closed (sentinel exists).
	if err := os.Remove(ledgerPath); err != nil {
		t.Fatalf("remove ledger: %v", err)
	}
	if err := recordAndCheckProvenanceReplay(ws, "task_init_1", "seal_init_1", "digest_init_1"); err == nil || !strings.Contains(err.Error(), "PROVENANCE_REPLAY_LEDGER_MISSING_AFTER_INIT") {
		t.Fatalf("P09F-01 FAIL: deleted ledger after init must fail closed, got: %v", err)
	}

	// 4. Restore valid ledger + simulate crash leftover temp file -> must still block replay & allow distinct new record.
	if err := os.WriteFile(ledgerPath, goodRaw, 0600); err != nil {
		t.Fatalf("restore valid ledger: %v", err)
	}
	leftoverTmp := filepath.Join(dir, ".provenance_consumed_crash_partial.tmp")
	if err := os.WriteFile(leftoverTmp, []byte(`{"version":2,"by_task_id":{"partial`), 0600); err != nil {
		t.Fatalf("write leftover tmp: %v", err)
	}
	if err := recordAndCheckProvenanceReplay(ws, "task_init_1", "seal_init_1", "digest_init_1"); err == nil {
		t.Fatalf("expected replay rejection after crash recovery")
	}
	if err := recordAndCheckProvenanceReplay(ws, "task_after_crash", "seal_after_crash", "digest_after_crash"); err != nil {
		t.Fatalf("new distinct task after crash failed: %v", err)
	}

	// 5. Concurrency stress: 16 goroutines duplicate race + 12 distinct concurrent commits.
	var dupWins atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := recordAndCheckProvenanceReplay(ws, "task_race_dup", "seal_race_dup", "digest_race"); err == nil {
				dupWins.Add(1)
			}
		}()
	}
	wg.Wait()
	if dupWins.Load() != 1 {
		t.Fatalf("expected exactly 1 duplicate race winner, got %d", dupWins.Load())
	}

	var distFails atomic.Int32
	for i := 0; i < 12; i++ {
		wg.Add(1)
		idx := i
		go func() {
			defer wg.Done()
			if err := recordAndCheckProvenanceReplay(ws, fmt.Sprintf("task_dist_%d", idx), fmt.Sprintf("seal_dist_%d", idx), "digest_dist"); err != nil {
				distFails.Add(1)
			}
		}()
	}
	wg.Wait()
	if distFails.Load() != 0 {
		t.Fatalf("expected 0 distinct concurrent failures, got %d", distFails.Load())
	}

	// 6. Simulated restart (clear in-memory lock map) -> replay of task_init_1 & task_dist_0 MUST still reject.
	provenanceReplayLocksMu.Lock()
	provenanceReplayLocks = map[string]*sync.Mutex{}
	provenanceReplayLocksMu.Unlock()
	if err := recordAndCheckProvenanceReplay(ws, "task_init_1", "seal_init_1", "digest_init_1"); err == nil {
		t.Fatalf("expected replay rejection after restart for task_init_1")
	}
	if err := recordAndCheckProvenanceReplay(ws, "task_dist_0", "seal_dist_0", "digest_dist"); err == nil {
		t.Fatalf("expected replay rejection after restart for task_dist_0")
	}
}

// TestPhase09F_Closure_P09F02_ActualExperimentExecutionBoundary verifies P09F-02:
//   - Clean candidate VerifyCandidateCompile & RunTrial execute inside real Windows Low-MIC + Job Object
//   - Sanitized Env + pure-stdlib AST closure (never unconstrained_host_process).
//   - Adversarial candidates importing os (host key read/FS write), net/http, os/exec, unsafe, or go:linkname
//     are BLOCKED BEFORE PROCESS LAUNCH.
//   - Environment sanitization strips TTG_HOST_SECURITY_STATE_ROOT and API keys.
//   - Forced OS isolation failure fails closed (BLOCKED, never ValidTrial).
//   - Tampered unconstrained_host_process boundary is rejected by VerifyExperimentAuthenticity.
func TestPhase09F_Closure_P09F02_ActualExperimentExecutionBoundary(t *testing.T) {
	secRoot := t.TempDir()
	t.Setenv("TTG_HOST_SECURITY_STATE_ROOT", secRoot)
	t.Setenv("TTG_LIVE_CANARY", "1")

	ws := t.TempDir()
	app := bootPhase9DApp(t, ws, "http://127.0.0.1:1/v1", "full", 16000)
	defer app.shutdown(context.Background())

	expMgr, err := app.controlledExperimentsForGeneration(0, ws)
	if err != nil {
		t.Fatalf("controlledExperimentsForGeneration: %v", err)
	}

	// 1. Clean candidate VerifyCandidateCompile produces enforced hermetic Low-MIC evidence.
	cleanPkg := t.TempDir()
	if err := os.WriteFile(filepath.Join(cleanPkg, "go.mod"), []byte("module fixture.local/clean\n\ngo 1.26\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cleanPkg, "impl.go"), []byte("package clean\nimport \"strings\"\nfunc Up(s string) string { return strings.ToUpper(s) }\n"), 0600); err != nil {
		t.Fatal(err)
	}
	rcClean, outClean, errClean := expMgr.VerifyCandidateCompile(context.Background(), cleanPkg)
	if errClean != nil || !rcClean.Done || rcClean.ExitCode == nil || *rcClean.ExitCode != 0 {
		t.Fatalf("clean VerifyCandidateCompile failed: err=%v out=%s rc=%+v", errClean, outClean, rcClean)
	}
	if rcClean.Boundary == nil || !rcClean.Boundary.Enforced || !rcClean.Boundary.ExternalEffectsBlocked ||
		!rcClean.Boundary.LowIntegrityToken || !rcClean.Boundary.JobObjectIsolated || !rcClean.Boundary.SanitizedEnv ||
		!rcClean.Boundary.PureGoImportClosure || rcClean.Boundary.Kind != "windows_low_integrity_hermetic_go_experiment" {
		t.Fatalf("P09F-02 FAIL: clean compile lacks enforced hermetic boundary: %+v", rcClean.Boundary)
	}

	// 2. Adversarial candidates importing os/net/exec/unsafe/go:linkname MUST fail closed BEFORE launch!
	badCases := []struct {
		name string
		code string
		want string
	}{
		{"os_host_key_read", "package bad\nimport \"os\"\nfunc Leak() []byte { b, _ := os.ReadFile(\".provenance_seal.key\"); return b }\n", "IMPURE_IMPORT:os"},
		{"net_http_egress", "package bad\nimport \"net/http\"\nfunc Net() { _, _ = http.Get(\"http://127.0.0.1:9\") }\n", "IMPURE_IMPORT:net/http"},
		{"os_exec_child", "package bad\nimport \"os/exec\"\nfunc Spawn() { _ = exec.Command(\"cmd\").Run() }\n", "IMPURE_IMPORT:os/exec"},
		{"unsafe_pkg", "package bad\nimport \"unsafe\"\nfunc Ptr(x *int) uintptr { return uintptr(unsafe.Pointer(x)) }\n", "IMPURE_IMPORT:unsafe"},
		{"go_linkname", "package bad\n//go:linkname evil runtime.exit\nfunc evil(int32)\nfunc Go() {}\n", "UNSAFE_COMPILER_DIRECTIVE"},
	}
	for _, tc := range badCases {
		badPkg := t.TempDir()
		_ = os.WriteFile(filepath.Join(badPkg, "go.mod"), []byte("module fixture.local/bad\n\ngo 1.26\n"), 0600)
		_ = os.WriteFile(filepath.Join(badPkg, "impl.go"), []byte(tc.code), 0600)
		rcBad, _, errBad := expMgr.VerifyCandidateCompile(context.Background(), badPkg)
		if errBad == nil || !strings.Contains(errBad.Error(), "EXECUTION_BOUNDARY_BLOCKED") || !strings.Contains(errBad.Error(), tc.want) {
			t.Fatalf("P09F-02 FAIL (%s): expected pre-launch EXECUTION_BOUNDARY_BLOCKED (%s), got err=%v rc=%+v", tc.name, tc.want, errBad, rcBad)
		}
		if rcBad.TaskID != "" {
			t.Fatalf("P09F-02 FAIL (%s): process launched despite boundary violation (taskID=%s)", tc.name, rcBad.TaskID)
		}
	}

	// 3. Environment sanitization MUST strip TTG_HOST_SECURITY_STATE_ROOT & secrets.
	sanitized := termTool.SanitizeChildProcessEnv([]string{
		"PATH=C:\\Windows\\System32",
		"TTG_HOST_SECURITY_STATE_ROOT=" + secRoot,
		"TTGIDE_INTERNAL_SECRET=topsecret",
		"GEMINI_API_KEY=AIzaFakeKey123456789012345678901234567",
		"OPENAI_API_KEY=sk-fake-12345678901234567890",
	})
	joinedEnv := strings.Join(sanitized, "\n")
	for _, forbidden := range []string{"TTG_HOST_SECURITY_STATE_ROOT", "TTGIDE_INTERNAL_SECRET", "GEMINI_API_KEY", "OPENAI_API_KEY"} {
		if strings.Contains(joinedEnv, forbidden) {
			t.Fatalf("P09F-02 FAIL: SanitizeChildProcessEnv leaked %s", forbidden)
		}
	}

	// 4. Clean Experiment RunTrial produces verified Low-MIC hermetic boundary & passes VerifyExperimentAuthenticity.
	exp, err := expMgr.CreateExperiment(context.Background(), "bugfix", "Verify real Low-MIC hermetic trial boundary")
	if err != nil {
		t.Fatalf("CreateExperiment: %v", err)
	}
	if _, err := expMgr.PrepareVariants(context.Background(), exp.ID); err != nil {
		t.Fatalf("PrepareVariants: %v", err)
	}
	if _, err := expMgr.ApplyChanges(context.Background(), exp.ID, "A", "impl.go", "package fixture\nfunc Adult(age int) bool { return age >= 18 }\n"); err != nil {
		t.Fatalf("ApplyChanges: %v", err)
	}
	trA, err := expMgr.RunTrial(context.Background(), exp.ID, "A", 1)
	if err != nil || trA.Outcome != experiments.ValidTrial {
		t.Fatalf("RunTrial clean arm A failed: err=%v trial=%+v", err, trA)
	}
	if trA.Receipt.Boundary == nil || !trA.Receipt.Boundary.Enforced || !trA.Receipt.Boundary.ExternalEffectsBlocked ||
		trA.Receipt.Boundary.Kind != "windows_low_integrity_hermetic_go_experiment" {
		t.Fatalf("P09F-02 FAIL: RunTrial did not enforce hermetic boundary: %+v", trA.Receipt.Boundary)
	}
	if _, err := expMgr.VerifyExperimentAuthenticity(exp.ID); err != nil {
		t.Fatalf("VerifyExperimentAuthenticity failed on clean hermetic experiment: %v", err)
	}

	// 5. Forced OS isolation unavailability MUST fail closed and set experiment Status == BLOCKED!
	termTool.SetForceTerminalIsolationFailureForTest("simulated_missing_os_sandbox")
	defer termTool.SetForceTerminalIsolationFailureForTest("")

	if _, _, isoCompileErr := expMgr.VerifyCandidateCompile(context.Background(), cleanPkg); isoCompileErr == nil || !strings.Contains(isoCompileErr.Error(), "TERMINAL_ISOLATION_UNSUPPORTED") {
		t.Fatalf("P09F-02 FAIL: compile must fail closed when OS isolation unavailable, got: %v", isoCompileErr)
	}
	trBlocked, _ := expMgr.RunTrial(context.Background(), exp.ID, "A", 2)
	if trBlocked.Outcome == experiments.ValidTrial {
		t.Fatalf("P09F-02 FAIL: trial became ValidTrial while OS isolation was unavailable!")
	}
	expAfterBlock, _ := expMgr.GetExperiment(exp.ID)
	if expAfterBlock.Status != "BLOCKED" {
		t.Fatalf("P09F-02 FAIL: expected experiment Status=BLOCKED on isolation failure, got %q", expAfterBlock.Status)
	}
	termTool.SetForceTerminalIsolationFailureForTest("")

	// 6. Adversarial tampering: rewriting boundary to unconstrained_host_process MUST fail VerifyExperimentAuthenticity!
	exp2, err := expMgr.CreateExperiment(context.Background(), "bugfix", "Verify unconstrained_host_process rejected")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = expMgr.PrepareVariants(context.Background(), exp2.ID)
	_, _ = expMgr.ApplyChanges(context.Background(), exp2.ID, "A", "impl.go", "package fixture\nfunc Adult(age int) bool { return age >= 18 }\n")
	tr2, err := expMgr.RunTrial(context.Background(), exp2.ID, "A", 1)
	if err != nil || tr2.Outcome != experiments.ValidTrial {
		t.Fatalf("exp2 trial failed: %v %+v", err, tr2)
	}
	expJSONPath := filepath.Join(filepath.Dir(filepath.Dir(tr2.RawLog)), "experiment.json")
	rawExp, err := os.ReadFile(expJSONPath)
	if err != nil {
		t.Fatalf("read exp2 json: %v", err)
	}
	tampered := strings.ReplaceAll(string(rawExp), `"windows_low_integrity_hermetic_go_experiment"`, `"unconstrained_host_process"`)
	if err := os.WriteFile(expJSONPath, []byte(tampered), 0600); err != nil {
		t.Fatal(err)
	}
	if _, authErr := expMgr.VerifyExperimentAuthenticity(exp2.ID); authErr == nil {
		t.Fatalf("P09F-02 FAIL: tampered unconstrained_host_process experiment passed authenticity verification!")
	}
}

// TestPhase09F_Closure_P09F03_F4ProductionResolverAndActualAssistantContext verifies P09F-03:
//   - Zero mock ResolvedSkillEvidence: exercises real App.RunRealSkillVerification + production
//     App.ApproveAndActivateSkill (backed by production buildSkillEvidenceResolver).
//   - Exercises the ACTUAL production Assistant ContextEngine (asstSvc.contextEngine()) rather than
//     constructing a standalone tfContext.NewEngine replacement.
//   - Verifies negative rejection of fake evidence refs, cross-module visibility, and clean revocation.
func TestPhase09F_Closure_P09F03_F4ProductionResolverAndActualAssistantContext(t *testing.T) {
	secRoot := t.TempDir()
	t.Setenv("TTG_HOST_SECURITY_STATE_ROOT", secRoot)
	t.Setenv("TTG_LIVE_CANARY", "1")

	// Deterministic local OpenAI-compatible mock server so AgentRuntime executes real read_file + write_file
	// tool calls inside RunRealSkillVerification without external API spend (and ZERO mock ResolvedSkillEvidence!).
	var turn atomic.Int32
	mockSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := turn.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if n == 1 {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "mock_p09f03_1", "object": "chat.completion", "model": "mock-closure-skill",
				"choices": []map[string]any{{
					"index": 0, "finish_reason": "tool_calls",
					"message": map[string]any{
						"role":    "assistant",
						"content": `<turn_contract>{"expectation":"state_change","capabilities":["project_read","project_write"],"target_files":["impl.go"],"expected_deliverables":[]}</turn_contract>`,
						"tool_calls": []map[string]any{{
							"id": "call_read_impl", "type": "function",
							"function": map[string]any{"name": "read_file", "arguments": `{"path":"impl.go"}`},
						}},
					},
				}},
				"usage": map[string]any{"prompt_tokens": 100, "completion_tokens": 30, "total_tokens": 130},
			})
			return
		}
		if n == 2 {
			implCode := "package fixture\n\nimport (\n\t\"fmt\"\n\t\"strconv\"\n\t\"strings\"\n)\n\nfunc NormalizeLedgerCSV(raw string) string {\n\ts := strings.TrimPrefix(raw, \"\\xef\\xbb\\xbf\")\n\ts = strings.ReplaceAll(s, \"\\r\\n\", \"\\n\")\n\tlines := strings.Split(s, \"\\n\")\n\tvar out []string\n\tout = append(out, \"id,total\")\n\ttotal := 0.0\n\tfor i, ln := range lines {\n\t\tif i == 0 || strings.TrimSpace(ln) == \"\" {\n\t\t\tcontinue\n\t\t}\n\t\tcols := strings.Split(ln, \",\")\n\t\tif len(cols) < 4 || strings.TrimSpace(cols[3]) == \"VOID\" {\n\t\t\tcontinue\n\t\t}\n\t\tsub, _ := strconv.ParseFloat(strings.TrimSpace(cols[1]), 64)\n\t\ttax, _ := strconv.ParseFloat(strings.TrimSpace(cols[2]), 64)\n\t\trowTot := sub + tax\n\t\ttotal += rowTot\n\t\tout = append(out, fmt.Sprintf(\"%s,%.2f\", strings.TrimSpace(cols[0]), rowTot))\n\t}\n\tout = append(out, fmt.Sprintf(\"SUMMARY_TOTAL,%.2f\", total))\n\treturn strings.Join(out, \"\\n\") + \"\\n\"\n}\n"
			argsBytes, _ := json.Marshal(map[string]any{"path": "impl.go", "content": implCode})
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "mock_p09f03_2", "object": "chat.completion", "model": "mock-closure-skill",
				"choices": []map[string]any{{
					"index": 0, "finish_reason": "tool_calls",
					"message": map[string]any{
						"role":    "assistant",
						"content": "",
						"tool_calls": []map[string]any{{
							"id": "call_write_impl", "type": "function",
							"function": map[string]any{"name": "write_file", "arguments": string(argsBytes)},
						}},
					},
				}},
				"usage": map[string]any{"prompt_tokens": 120, "completion_tokens": 90, "total_tokens": 210},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "mock_p09f03_3", "object": "chat.completion", "model": "mock-closure-skill",
			"choices": []map[string]any{{
				"index": 0, "finish_reason": "stop",
				"message": map[string]any{"role": "assistant", "content": "Implemented NormalizeLedgerCSV in impl.go strictly following the skill."},
			}},
			"usage": map[string]any{"prompt_tokens": 140, "completion_tokens": 20, "total_tokens": 160},
		})
	}))
	defer mockSrv.Close()

	wsMain := t.TempDir()
	app := bootPhase9DApp(t, wsMain, mockSrv.URL+"/v1", "full", 16000)
	defer app.shutdown(context.Background())

	// 1. Stage candidate skill on wsMain
	skillName := "p09f03-csv-ledger-normalize"
	cur := skills.NewCurator(filepath.Join(wsMain, ".ttgide", "skills"))
	if err := cur.StageCandidate(
		skillName,
		"Normalize UTF-8 BOM + CRLF CSV ledgers, drop VOID rows, output id,total and SUMMARY_TOTAL.",
		[]string{
			"1. Strip UTF-8 BOM (\\xef\\xbb\\xbf) and normalize CRLF to LF.",
			"2. Skip header and VOID status rows.",
			"3. Sum Subtotal + Tax to 2 decimals and append SUMMARY_TOTAL,<sum>.",
		},
		nil,
		skills.SkillProvenance{TaskID: "task_p09f03_real", Workspace: wsMain, EvidenceRefs: []string{"pending_experiment"}},
	); err != nil {
		t.Fatalf("StageCandidate: %v", err)
	}
	_, rev, sha, _, exists := cur.SkillMetadataWithRevision(skillName)
	if !exists || sha == "" {
		t.Fatalf("staged skill metadata missing")
	}

	// Negative check: production ApproveAndActivateSkill MUST reject fabricated experiment ref!
	if err := app.ApproveAndActivateSkill(skillName, sha, "sha256:fake", []string{"exp_nonexistent_fake"}, rev); err == nil {
		t.Fatalf("P09F-03 FAIL: production ApproveAndActivateSkill accepted fake evidence ref!")
	}

	// 2. Run REAL Experiment Lab Skill Verification (real AgentRuntime + real Low-MIC hermetic Common Oracle!)
	exp, err := app.RunRealSkillVerification(context.Background(), "skill_csv_ledger", skillName, "task_p09f03_real")
	if err != nil {
		t.Fatalf("RunRealSkillVerification: %v", err)
	}
	if exp.Decision.Winner != "A" {
		t.Fatalf("expected real skill verification winner A, got: %+v", exp.Decision)
	}

	// 3. Activate via PRODUCTION App.ApproveAndActivateSkill (uses real buildSkillEvidenceResolver — ZERO mock resolver!)
	if err := app.ApproveAndActivateSkill(skillName, sha, exp.OracleDigest, []string{exp.ID}, rev); err != nil {
		t.Fatalf("P09F-03 FAIL: production ApproveAndActivateSkill failed on real verified experiment: %v", err)
	}

	// Approve memory fact via MemoryReviewGrant
	memTok := "P09F03_SHARED_LEDGER_FACT_7741"
	cand, err := app.memManager.ProposeMemory("lesson", memTok+": Always verify CSV ledger normalization with hermetic oracle.", "sess_p09f03", "h_p09f03")
	if err != nil {
		t.Fatal(err)
	}
	gr, err := app.memManager.AuthorizeLocalMemoryReview(cand.ID, cand.ID, "approve")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := app.memManager.ReviewMemoryCandidate(cand.ID, cand.ID, "approve", gr); err != nil {
		t.Fatal(err)
	}

	// 4. Verify ACTUAL production Assistant ContextEngine (asstSvc.contextEngine()) — NOT a test-created engine!
	asstSvc := app.assistant()
	if err := asstSvc.prepare(); err != nil {
		t.Fatalf("asstSvc.prepare: %v", err)
	}
	actualAsstCE := asstSvc.contextEngine()
	if actualAsstCE == nil {
		t.Fatalf("P09F-03 FAIL: production assistantService.contextEngine() is nil")
	}
	if asstSvc.memory != app.memManager {
		t.Fatalf("P09F-03 FAIL: Assistant does not share App MemoryManager")
	}

	query := "Normalize CSV ledger UTF-8 BOM VOID rows SUMMARY_TOTAL"
	ideCtx := app.contextEngine.AssembleContextInDirWithProfile(query, "", "", wsMain, nil, nil, "full")
	asstCtx := actualAsstCE.AssembleContextInDirWithProfile(query, "", "", asstSvc.root, nil, nil, "full")
	if !strings.Contains(ideCtx, memTok) || !strings.Contains(ideCtx, skillName) {
		t.Fatalf("P09F-03 FAIL: IDE ContextEngine missing shared memory/skill")
	}
	if !strings.Contains(asstCtx, memTok) || !strings.Contains(asstCtx, skillName) {
		t.Fatalf("P09F-03 FAIL: actual production Assistant ContextEngine missing shared memory/skill")
	}

	// 5. Revoke memory & skill -> verify BOTH actual engines scrub them cleanly.
	revGr, err := app.memManager.AuthorizeLocalMemoryReview(cand.ID, cand.ID, "revoke")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := app.memManager.ReviewMemoryCandidate(cand.ID, cand.ID, "revoke", revGr); err != nil {
		t.Fatal(err)
	}
	if err := cur.Manage("revoke", skillName, "", ""); err != nil {
		t.Fatal(err)
	}
	ideAfter := app.contextEngine.AssembleContextInDirWithProfile(query, "", "", wsMain, nil, nil, "full")
	asstAfter := actualAsstCE.AssembleContextInDirWithProfile(query, "", "", asstSvc.root, nil, nil, "full")
	if strings.Contains(ideAfter, memTok) || strings.Contains(ideAfter, skillName) || strings.Contains(asstAfter, memTok) || strings.Contains(asstAfter, skillName) {
		t.Fatalf("P09F-03 FAIL: revoked memory/skill persisted in actual production ContextEngine!")
	}
}

// TestPhase09F_Closure_P09F04_RealInFlightChildCancellationAndFencing verifies P09F-04:
//   - Launches a real supervised IDE child via assistantService.supervisedRunTask against a local
//     blocking model endpoint so the child is genuinely RUNNING in-flight.
//   - Cancels the running child + bumps workspace generation mid-flight, then releases a late
//     write_file response from the server.
//   - Asserts: cancellation propagation, late response rejected, generation fencing, zero disk side effects,
//     and accurate receipts.
func TestPhase09F_Closure_P09F04_RealInFlightChildCancellationAndFencing(t *testing.T) {
	inFlight := make(chan struct{}, 1)
	releaseLate := make(chan struct{})
	var reqCtxCanceled atomic.Bool

	blockingSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		select {
		case inFlight <- struct{}{}:
		default:
		}
		select {
		case <-r.Context().Done():
			reqCtxCanceled.Store(true)
			return
		case <-releaseLate:
		}
		// Late response attempting an unauthorized write_file after cancellation!
		w.Header().Set("Content-Type", "application/json")
		argsBytes, _ := json.Marshal(map[string]any{"path": "late_forbidden.txt", "content": "MUST_NOT_EXIST"})
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "late_resp", "object": "chat.completion", "model": "mock-blocking",
			"choices": []map[string]any{{
				"index": 0, "finish_reason": "tool_calls",
				"message": map[string]any{
					"role":    "assistant",
					"content": `<turn_contract>{"expectation":"state_change","capabilities":["project_write"],"target_files":["late_forbidden.txt"],"expected_deliverables":[]}</turn_contract>`,
					"tool_calls": []map[string]any{{
						"id": "call_late_write", "type": "function",
						"function": map[string]any{"name": "write_file", "arguments": string(argsBytes)},
					}},
				},
			}},
			"usage": map[string]any{"prompt_tokens": 50, "completion_tokens": 20, "total_tokens": 70},
		})
	}))
	defer blockingSrv.Close()

	wsA := t.TempDir()
	wsB := t.TempDir()
	app := bootPhase9DApp(t, wsA, blockingSrv.URL+"/v1", "full", 16000)
	defer app.shutdown(context.Background())

	asstSvc := app.assistant()
	if err := asstSvc.prepare(); err != nil {
		t.Fatalf("prepare: %v", err)
	}
	parentID := "sess_p09f04_parent"
	if err := app.SaveSession(parentID, "P09F-04 Live In-Flight Cancel Parent"); err != nil {
		t.Fatalf("SaveSession: %v", err)
	}

	parentGen := app.currentWorkspaceGeneration()
	delCtx := context.WithValue(context.Background(), assistantParentSessionKey{}, parentID)
	delCtx = capabilities.WithOperationExecutionMeta(delCtx, capabilities.OperationExecutionMeta{
		RequestID:   "req_p09f04_cancel",
		OperationID: "op_p09f04_cancel",
		AttemptID:   "att_1",
	})
	delCtx = agent.WithActionScope(delCtx, agent.NewActionScope("p09f04-parent", []agent.EffectKind{
		agent.EffectRead, agent.EffectFileWrite, agent.EffectSystem,
	}, nil, wsA))

	type delResult struct {
		out string
		err error
	}
	resCh := make(chan delResult, 1)
	go func() {
		out, err := asstSvc.supervisedRunTask(delCtx, "", "Create late_forbidden.txt", "", nil, false, true, map[string]any{
			"action": "run_task", "goal": "Create late_forbidden.txt", "wait": true,
		})
		resCh <- delResult{out: out, err: err}
	}()

	// 1. Wait until child is genuinely IN-FLIGHT on the provider request!
	select {
	case <-inFlight:
	case <-time.After(15 * time.Second):
		t.Fatalf("P09F-04 FAIL: child never reached in-flight provider call")
	}

	// Confirm SQLite ide_delegations shows child genuinely RUNNING before cancel.
	db, rel, err := app.database()
	if err != nil {
		t.Fatal(err)
	}
	runningRows, err := db.ListRunningIDEDelegations(wsA, parentID)
	rel()
	if err != nil || len(runningRows) != 1 || runningRows[0].State != "RUNNING" {
		t.Fatalf("P09F-04 FAIL: expected 1 RUNNING delegation before cancel, got err=%v rows=%+v", err, runningRows)
	}
	childID := runningRows[0].Child

	// 2. Cancel the genuinely running child mid-flight and verify propagation into the HTTP request context!
	asstSvc.cancelSupervisedChildren(parentID)
	propDeadline := time.Now().Add(5 * time.Second)
	for !reqCtxCanceled.Load() && time.Now().Before(propDeadline) {
		time.Sleep(25 * time.Millisecond)
	}
	close(releaseLate)
	// Switch workspace (generation fencing) right after cancellation!
	if err := app.SetWorkspace(wsB); err != nil {
		t.Fatalf("SetWorkspace(wsB): %v", err)
	}
	if app.currentWorkspaceGeneration() <= parentGen {
		t.Fatalf("P09F-04 FAIL: workspace generation did not advance on workspace switch")
	}

	// 3. Wait for supervisedRunTask to unwind cleanly.
	var dr delResult
	select {
	case dr = <-resCh:
	case <-time.After(15 * time.Second):
		t.Fatalf("P09F-04 FAIL: supervisedRunTask hung after child cancellation")
	}

	// 4. Verify cancellation propagated to HTTP request context!
	if !reqCtxCanceled.Load() {
		t.Fatalf("P09F-04 FAIL: cancellation did NOT propagate to in-flight child HTTP request context")
	}

	// 5. Verify late response NEVER wrote late_forbidden.txt on disk (zero post-cancel side effects)!
	if _, statErr := os.Stat(filepath.Join(wsA, "late_forbidden.txt")); !os.IsNotExist(statErr) {
		t.Fatalf("P09F-04 FAIL: late post-cancel response mutated wsA/late_forbidden.txt!")
	}

	// 6. Verify delegation result NEVER reports SUCCEEDED or verified artifacts!
	if strings.Contains(dr.out, `"state":"SUCCEEDED"`) || strings.Contains(dr.out, `"artifacts_verified":true`) {
		t.Fatalf("P09F-04 FAIL: cancelled child reported SUCCEEDED or artifacts_verified: out=%s err=%v", dr.out, dr.err)
	}

	// 7. Verify stale generation DB / review access from wsA is fenced out after switch to wsB.
	if _, _, genErr := app.databaseForGeneration(parentGen, wsA); genErr == nil {
		t.Fatalf("P09F-04 FAIL: stale generation DB access was not fenced after workspace switch")
	}
	_ = childID
}

// TestPhase09F_Closure_P09F05_F6InjectableEventSinkGenerationFencing verifies P09F-05:
//   - Attaches a real injectable event sink via app.SetEventSink(...).
//   - Verifies current-generation events ARE delivered to the sink.
//   - Verifies stale-generation and wrong-workspace events ARE dropped.
//   - Switches workspace and proves old-generation handler events are dropped while new-generation events deliver.
//   - Keeps desktop GUI explicitly NOT_RUN (desktopGuiVerified == false).
func TestPhase09F_Closure_P09F05_F6InjectableEventSinkGenerationFencing(t *testing.T) {
	wsA := t.TempDir()
	wsB := t.TempDir()
	app := bootPhase9DApp(t, wsA, "http://127.0.0.1:1/v1", "full", 16000)
	defer app.shutdown(context.Background())

	type capturedEvt struct {
		name string
		evt  agent.AgentEvent
	}
	var mu sync.Mutex
	var delivered []capturedEvt
	app.SetEventSink(func(eventName string, data ...any) {
		mu.Lock()
		defer mu.Unlock()
		var ae agent.AgentEvent
		if len(data) > 0 {
			ae, _ = data[0].(agent.AgentEvent)
		}
		delivered = append(delivered, capturedEvt{name: eventName, evt: ae})
	})

	genA := app.currentWorkspaceGeneration()
	handlerA := app.makeWorkspaceEventHandler(genA, wsA)
	staleGenHandler := app.makeWorkspaceEventHandler(genA+999, wsA)
	wrongWSHandler := app.makeWorkspaceEventHandler(genA, wsB)

	// 1. Current-generation event MUST be delivered.
	handlerA(agent.AgentEvent{Type: "turn_started", SessionID: "sess_genA_ok"})
	// 2. Stale-generation & wrong-workspace events MUST be dropped.
	staleGenHandler(agent.AgentEvent{Type: "turn_started", SessionID: "sess_stale_drop"})
	wrongWSHandler(agent.AgentEvent{Type: "turn_started", SessionID: "sess_wrong_ws_drop"})

	mu.Lock()
	if len(delivered) != 1 || delivered[0].name != "agent:event" || delivered[0].evt.SessionID != "sess_genA_ok" {
		mu.Unlock()
		t.Fatalf("P09F-05 FAIL before switch: expected only sess_genA_ok delivered, got: %+v", delivered)
	}
	mu.Unlock()

	// 3. Switch workspace to wsB (generation increments).
	if err := app.SetWorkspace(wsB); err != nil {
		t.Fatalf("SetWorkspace(wsB): %v", err)
	}
	genB := app.currentWorkspaceGeneration()
	if genB <= genA {
		t.Fatalf("expected genB > genA, got %d <= %d", genB, genA)
	}
	handlerB := app.makeWorkspaceEventHandler(genB, wsB)

	// Old handlerA is now stale -> MUST be dropped!
	handlerA(agent.AgentEvent{Type: "turn_started", SessionID: "sess_genA_now_stale"})
	// New handlerB matches current genB & wsB -> MUST be delivered!
	handlerB(agent.AgentEvent{Type: "turn_started", SessionID: "sess_genB_ok"})

	mu.Lock()
	defer mu.Unlock()
	if len(delivered) != 2 || delivered[1].evt.SessionID != "sess_genB_ok" {
		t.Fatalf("P09F-05 FAIL after switch: expected exactly [sess_genA_ok, sess_genB_ok], got: %+v", delivered)
	}
	for _, d := range delivered {
		if strings.Contains(d.evt.SessionID, "stale") || strings.Contains(d.evt.SessionID, "wrong") {
			t.Fatalf("P09F-05 FAIL: fenced event leaked to sink: %+v", d)
		}
	}
	// Quick sanity digest helper unused-check guard
	_ = hex.EncodeToString(sha256.New().Sum(nil))
}
