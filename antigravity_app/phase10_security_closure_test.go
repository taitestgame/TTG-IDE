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
	"sync"
	"sync/atomic"
	"testing"
	"ttgide/internal/agent"
)

// helperMockVerifiedCodingMultiFileServer returns a local OpenAI-compatible mock server that
// deterministically edits `a.go` and `b.go` to pass `pkg_test.go` (zero external network spend).
func helperMockVerifiedCodingMultiFileServer(t *testing.T, newA, newB string) *httptest.Server {
	t.Helper()
	var turn atomic.Int32
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := turn.Add(1)
		w.Header().Set("Content-Type", "application/json")
		switch n {
		case 1:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "vc_mock_1", "object": "chat.completion", "model": "mock-vc-closure",
				"choices": []map[string]any{{
					"index": 0, "finish_reason": "tool_calls",
					"message": map[string]any{
						"role":    "assistant",
						"content": `<turn_contract>{"expectation":"state_change","capabilities":["project_read","project_write"],"target_files":["a.go","b.go"],"expected_deliverables":[]}</turn_contract>`,
						"tool_calls": []map[string]any{
							{"id": "call_ra", "type": "function", "function": map[string]any{"name": "read_file", "arguments": `{"path":"a.go"}`}},
							{"id": "call_rb", "type": "function", "function": map[string]any{"name": "read_file", "arguments": `{"path":"b.go"}`}},
						},
					},
				}},
				"usage": map[string]any{"prompt_tokens": 80, "completion_tokens": 30, "total_tokens": 110},
			})
		case 2:
			a1, _ := json.Marshal(map[string]any{"path": "a.go", "content": newA})
			a2, _ := json.Marshal(map[string]any{"path": "b.go", "content": newB})
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "vc_mock_2", "object": "chat.completion", "model": "mock-vc-closure",
				"choices": []map[string]any{{
					"index": 0, "finish_reason": "tool_calls",
					"message": map[string]any{
						"role":    "assistant",
						"content": "",
						"tool_calls": []map[string]any{
							{"id": "call_wa", "type": "function", "function": map[string]any{"name": "write_file", "arguments": string(a1)}},
							{"id": "call_wb", "type": "function", "function": map[string]any{"name": "write_file", "arguments": string(a2)}},
						},
					},
				}},
				"usage": map[string]any{"prompt_tokens": 95, "completion_tokens": 45, "total_tokens": 140},
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "vc_mock_3", "object": "chat.completion", "model": "mock-vc-closure",
				"choices": []map[string]any{{
					"index": 0, "finish_reason": "stop",
					"message": map[string]any{"role": "assistant", "content": "Updated a.go and b.go."},
				}},
				"usage": map[string]any{"prompt_tokens": 100, "completion_tokens": 10, "total_tokens": 110},
			})
		}
	}))
}

func setupPhase10ClosureMultiFileRepo(t *testing.T) (ws, origA, origB, fixedA, fixedB string) {
	t.Helper()
	ws = t.TempDir()
	origA = "package vcclose\n\nfunc Factor() int { return 1 }\n"
	origB = "package vcclose\n\nfunc Compute(x int) int { return x * Factor() + BaseOffset() }\n"
	fixedA = "package vcclose\n\nfunc Factor() int { return 2 }\n"
	fixedB = "package vcclose\n\nfunc Compute(x int) int { return x*Factor() + BaseOffset() + 1 }\n"
	writeGoFile(t, ws, "go.mod", "module sample.local/vcclose\n\ngo 1.26\n")
	writeGoFile(t, ws, "dep.go", "package vcclose\n\nfunc BaseOffset() int { return 10 }\n")
	writeGoFile(t, ws, "a.go", origA)
	writeGoFile(t, ws, "b.go", origB)
	writeGoFile(t, ws, "pkg_test.go", `package vcclose

import "testing"

func TestComputeContract(t *testing.T) {
	if got := Compute(5); got != 21 {
		t.Fatalf("got %d want 21", got)
	}
}
`)
	return ws, origA, origB, fixedA, fixedB
}

// =============================================================================
// P10-01 — ROLLBACK CAS PRESERVES LATER USER EDITS
// =============================================================================
func TestPhase10_Closure_P1001_RollbackCASPreservesLaterUserEdits(t *testing.T) {
	t.Setenv("TTG_LIVE_CANARY", "1")
	t.Setenv("TTG_HOST_SECURITY_STATE_ROOT", t.TempDir())

	ws, origA, origB, fixedA, fixedB := setupPhase10ClosureMultiFileRepo(t)
	srv := helperMockVerifiedCodingMultiFileServer(t, fixedA, fixedB)
	defer srv.Close()

	app := bootPhase9DApp(t, ws, srv.URL+"/v1", "full", 16000)
	defer app.shutdown(context.Background())

	prop, err := app.ProposeAndVerifyCodingPatch(context.Background(), VerifiedCodingRequest{
		TaskID: "p1001_cas", Goal: "Fix Factor and Compute in a.go and b.go",
		TargetFiles: []string{"a.go", "b.go"}, OraclePackage: ".", RequiredTests: []string{"TestComputeContract"},
	})
	if err != nil || prop.Status != VCStatusVerifiedAwaitingApproval {
		t.Fatalf("ProposeAndVerifyCodingPatch failed: err=%v status=%s ver=%+v", err, prop.Status, prop.Verification)
	}

	committed, err := app.ApproveAndCommitVerifiedPatch(prop.ID, "p1001 approve")
	if err != nil || committed.Status != VCStatusCommitted {
		t.Fatalf("ApproveAndCommitVerifiedPatch failed: err=%v status=%s", err, committed.Status)
	}

	// Simulate user editing b.go AFTER commit (Architect's TestArchitectRollbackPreservesLaterEdits!)
	userEditB := fixedB + "// USER_LATER_EDIT_MUST_BE_PRESERVED\n"
	if err := os.WriteFile(filepath.Join(ws, "b.go"), []byte(userEditB), 0644); err != nil {
		t.Fatal(err)
	}

	rbProp, rbErr := app.RollbackVerifiedPatch(prop.ID)
	if rbErr == nil || !strings.Contains(rbErr.Error(), "ROLLBACK_CONFLICT") {
		t.Fatalf("P10-01 FAIL: expected ROLLBACK_CONFLICT when user edited post-commit file, got err=%v status=%s", rbErr, rbProp.Status)
	}
	if rbProp.Status != VCStatusConflict {
		t.Fatalf("P10-01 FAIL: expected durable status=CONFLICT, got %q", rbProp.Status)
	}

	// Verify BOTH user's edit in b.go AND committed a.go are 100% preserved (zero partial overwrite!)
	gotB, _ := os.ReadFile(filepath.Join(ws, "b.go"))
	gotA, _ := os.ReadFile(filepath.Join(ws, "a.go"))
	if string(gotB) != userEditB {
		t.Fatalf("P10-01 FAIL: user's later edit in b.go was overwritten! got=%q", string(gotB))
	}
	if string(gotA) != fixedA {
		t.Fatalf("P10-01 FAIL: a.go was partially rolled back despite conflict in b.go! got=%q", string(gotA))
	}
	_ = origA
	_ = origB
}

// =============================================================================
// P10-02 — MULTI-FILE TRANSACTION ATOMICITY & FAULT INJECTION
// =============================================================================
func TestPhase10_Closure_P1002_MultiFileTransactionAtomicityAndFaultInjection(t *testing.T) {
	t.Setenv("TTG_LIVE_CANARY", "1")
	t.Setenv("TTG_HOST_SECURITY_STATE_ROOT", t.TempDir())
	defer setVerifiedCodingFaultHookForTest(nil)

	// Case A: Mid-transaction I/O failure on file #2 ("b.go") -> compensating rollback restores file #1 ("a.go")!
	t.Run("PartialCommitCompensatesCleanly", func(t *testing.T) {
		ws, origA, origB, fixedA, fixedB := setupPhase10ClosureMultiFileRepo(t)
		srv := helperMockVerifiedCodingMultiFileServer(t, fixedA, fixedB)
		defer srv.Close()
		app := bootPhase9DApp(t, ws, srv.URL+"/v1", "full", 16000)
		defer app.shutdown(context.Background())

		prop, err := app.ProposeAndVerifyCodingPatch(context.Background(), VerifiedCodingRequest{
			TaskID: "p1002_partial", Goal: "Fix a.go and b.go",
			TargetFiles: []string{"a.go", "b.go"}, OraclePackage: ".", RequiredTests: []string{"TestComputeContract"},
		})
		if err != nil || prop.Status != VCStatusVerifiedAwaitingApproval {
			t.Fatalf("propose failed: %v %s", err, prop.Status)
		}

		setVerifiedCodingFaultHookForTest(func(stage, target string) error {
			if stage == "before_write_file" && target == "b.go" {
				return fmt.Errorf("ENOSPC: simulated disk full on b.go")
			}
			return nil
		})
		res, err := app.ApproveAndCommitVerifiedPatch(prop.ID, "fault test")
		setVerifiedCodingFaultHookForTest(nil)

		if err == nil || res.Status != VCStatusRolledBack {
			t.Fatalf("P10-02 FAIL: expected compensated ROLLED_BACK on file #2 disk full, got err=%v status=%s", err, res.Status)
		}
		gotA, _ := os.ReadFile(filepath.Join(ws, "a.go"))
		gotB, _ := os.ReadFile(filepath.Join(ws, "b.go"))
		if string(gotA) != origA || string(gotB) != origB {
			t.Fatalf("P10-02 FAIL: compensating rollback did not restore exact preimages! a=%q b=%q", string(gotA), string(gotB))
		}
	})

	// Case B: Unrecoverable mid-commit failure (compensation fails too) -> durable status MUST be UNKNOWN!
	t.Run("UnrecoverablePartialCommitMarksUnknown", func(t *testing.T) {
		ws, _, _, fixedA, fixedB := setupPhase10ClosureMultiFileRepo(t)
		srv := helperMockVerifiedCodingMultiFileServer(t, fixedA, fixedB)
		defer srv.Close()
		app := bootPhase9DApp(t, ws, srv.URL+"/v1", "full", 16000)
		defer app.shutdown(context.Background())

		prop, err := app.ProposeAndVerifyCodingPatch(context.Background(), VerifiedCodingRequest{
			TaskID: "p1002_unk", Goal: "Fix a.go and b.go",
			TargetFiles: []string{"a.go", "b.go"}, OraclePackage: ".", RequiredTests: []string{"TestComputeContract"},
		})
		if err != nil {
			t.Fatal(err)
		}
		setVerifiedCodingFaultHookForTest(func(stage, target string) error {
			if stage == "before_write_file" && target == "b.go" {
				return fmt.Errorf("EACCES: simulated permission failure on b.go")
			}
			if stage == "compensate_write_file" && target == "a.go" {
				return fmt.Errorf("EIO: simulated I/O error during compensation")
			}
			return nil
		})
		res, err := app.ApproveAndCommitVerifiedPatch(prop.ID, "fault unk")
		setVerifiedCodingFaultHookForTest(nil)

		if err == nil || res.Status != VCStatusUnknown {
			t.Fatalf("P10-02 FAIL: expected UNKNOWN when compensation fails, got err=%v status=%s", err, res.Status)
		}
		reloaded, rErr := app.GetVerifiedCodingProposal(prop.ID)
		if rErr != nil || reloaded.Status != VCStatusUnknown {
			t.Fatalf("P10-02 FAIL: durable proposal status should be UNKNOWN, got err=%v status=%s", rErr, reloaded.Status)
		}
	})

	// Case C: Crash before durable COMMITTED WAL receipt -> MUST report UNKNOWN, NEVER COMMITTED!
	t.Run("CrashBeforeDurableCommitReceiptMarksUnknown", func(t *testing.T) {
		ws, _, _, fixedA, fixedB := setupPhase10ClosureMultiFileRepo(t)
		srv := helperMockVerifiedCodingMultiFileServer(t, fixedA, fixedB)
		defer srv.Close()
		app := bootPhase9DApp(t, ws, srv.URL+"/v1", "full", 16000)
		defer app.shutdown(context.Background())

		prop, err := app.ProposeAndVerifyCodingPatch(context.Background(), VerifiedCodingRequest{
			TaskID: "p1002_wal", Goal: "Fix a.go and b.go",
			TargetFiles: []string{"a.go", "b.go"}, OraclePackage: ".", RequiredTests: []string{"TestComputeContract"},
		})
		if err != nil {
			t.Fatal(err)
		}
		setVerifiedCodingFaultHookForTest(func(stage, target string) error {
			if stage == "before_wal_commit" {
				return fmt.Errorf("CRASH_BEFORE_DURABLE_RECEIPT")
			}
			return nil
		})
		res, err := app.ApproveAndCommitVerifiedPatch(prop.ID, "wal crash")
		setVerifiedCodingFaultHookForTest(nil)

		if err == nil || res.Status == VCStatusCommitted || res.Status != VCStatusUnknown {
			t.Fatalf("P10-02 FAIL: crash before durable receipt must mark UNKNOWN (never COMMITTED), got err=%v status=%s", err, res.Status)
		}
	})

	// Case D: Fault mid-rollback on file #2 -> reverts file #1 to committed postimage (never falsely reports ROLLED_BACK)!
	t.Run("PartialRollbackNeverReportsRolledBack", func(t *testing.T) {
		ws, _, _, fixedA, fixedB := setupPhase10ClosureMultiFileRepo(t)
		srv := helperMockVerifiedCodingMultiFileServer(t, fixedA, fixedB)
		defer srv.Close()
		app := bootPhase9DApp(t, ws, srv.URL+"/v1", "full", 16000)
		defer app.shutdown(context.Background())

		prop, err := app.ProposeAndVerifyCodingPatch(context.Background(), VerifiedCodingRequest{
			TaskID: "p1002_rb", Goal: "Fix a.go and b.go",
			TargetFiles: []string{"a.go", "b.go"}, OraclePackage: ".", RequiredTests: []string{"TestComputeContract"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := app.ApproveAndCommitVerifiedPatch(prop.ID, "ok"); err != nil {
			t.Fatal(err)
		}
		setVerifiedCodingFaultHookForTest(func(stage, target string) error {
			if stage == "before_rollback_write" && target == "b.go" {
				return fmt.Errorf("EIO: rollback failed on b.go")
			}
			return nil
		})
		rbRes, rbErr := app.RollbackVerifiedPatch(prop.ID)
		setVerifiedCodingFaultHookForTest(nil)
		if rbErr == nil || rbRes.Status == VCStatusRolledBack {
			t.Fatalf("P10-02 FAIL: failed rollback must not report ROLLED_BACK, got err=%v status=%s", rbErr, rbRes.Status)
		}
		gotA, _ := os.ReadFile(filepath.Join(ws, "a.go"))
		gotB, _ := os.ReadFile(filepath.Join(ws, "b.go"))
		if string(gotA) != fixedA || string(gotB) != fixedB {
			t.Fatalf("P10-02 FAIL: aborted rollback left inconsistent files on disk")
		}
	})
}

// =============================================================================
// P10-03 — CONCURRENT LIFECYCLE, RESTART DURABILITY & WORKSPACE FENCING
// =============================================================================
func TestPhase10_Closure_P1003_ConcurrentLifecycleAndDurableState(t *testing.T) {
	t.Setenv("TTG_LIVE_CANARY", "1")
	secRoot := t.TempDir()
	t.Setenv("TTG_HOST_SECURITY_STATE_ROOT", secRoot)

	ws, origA, origB, fixedA, fixedB := setupPhase10ClosureMultiFileRepo(t)
	wsOther := t.TempDir()
	srv := helperMockVerifiedCodingMultiFileServer(t, fixedA, fixedB)
	defer srv.Close()

	// 1. Propose on app1, shut down app1, boot fresh app2 -> verify durable HMAC state (NO global map dependency!)
	app1 := bootPhase9DApp(t, ws, srv.URL+"/v1", "full", 16000)
	prop, err := app1.ProposeAndVerifyCodingPatch(context.Background(), VerifiedCodingRequest{
		TaskID: "p1003_conc", Goal: "Fix a.go and b.go",
		TargetFiles: []string{"a.go", "b.go"}, OraclePackage: ".", RequiredTests: []string{"TestComputeContract"},
	})
	if err != nil || prop.Status != VCStatusVerifiedAwaitingApproval {
		t.Fatalf("propose failed: %v %s", err, prop.Status)
	}
	app1.shutdown(context.Background())

	app2 := bootPhase9DApp(t, ws, srv.URL+"/v1", "full", 16000)
	defer app2.shutdown(context.Background())
	reloaded, err := app2.GetVerifiedCodingProposal(prop.ID)
	if err != nil || reloaded.ID != prop.ID || reloaded.HostHMAC == "" {
		t.Fatalf("P10-03 FAIL: durable proposal did not survive restart: err=%v prop=%+v", err, reloaded)
	}

	// 2. Concurrent duplicate commit race (8 goroutines) -> EXACTLY 1 succeeds, 7 fail closed!
	var wins atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if res, cErr := app2.ApproveAndCommitVerifiedPatch(prop.ID, "race"); cErr == nil && res.Status == VCStatusCommitted {
				wins.Add(1)
			}
		}()
	}
	wg.Wait()
	if wins.Load() != 1 {
		t.Fatalf("P10-03 FAIL: expected exactly 1 concurrent commit winner, got %d", wins.Load())
	}

	// 3. Concurrent rollback race (6 goroutines) -> EXACTLY 1 succeeds!
	var rbWins atomic.Int32
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if res, rErr := app2.RollbackVerifiedPatch(prop.ID); rErr == nil && res.Status == VCStatusRolledBack {
				rbWins.Add(1)
			}
		}()
	}
	wg.Wait()
	if rbWins.Load() != 1 {
		t.Fatalf("P10-03 FAIL: expected exactly 1 concurrent rollback winner, got %d", rbWins.Load())
	}
	gotA, _ := os.ReadFile(filepath.Join(ws, "a.go"))
	gotB, _ := os.ReadFile(filepath.Join(ws, "b.go"))
	if string(gotA) != origA || string(gotB) != origB {
		t.Fatalf("P10-03 FAIL: rollback did not restore preimages after concurrent race")
	}

	// 4. Stale workspace generation fencing after workspace switch
	srv2 := helperMockVerifiedCodingMultiFileServer(t, fixedA, fixedB)
	defer srv2.Close()
	app3 := bootPhase9DApp(t, ws, srv2.URL+"/v1", "full", 16000)
	defer app3.shutdown(context.Background())
	prop2, err := app3.ProposeAndVerifyCodingPatch(context.Background(), VerifiedCodingRequest{
		TaskID: "p1003_ws", Goal: "Fix a.go and b.go",
		TargetFiles: []string{"a.go", "b.go"}, OraclePackage: ".", RequiredTests: []string{"TestComputeContract"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := app3.SetWorkspace(wsOther); err != nil {
		t.Fatal(err)
	}
	if _, err := app3.ApproveAndCommitVerifiedPatch(prop2.ID, "stale ws"); err == nil {
		t.Fatalf("P10-03 FAIL: commit succeeded after workspace switched to wsOther!")
	}
}

// =============================================================================
// P10-04 — VERIFICATION BINDING, ORACLE INDEPENDENCE & TRUSTED HOST APPROVAL
// =============================================================================
func TestPhase10_Closure_P1004_VerificationBindingOracleIndependenceAndApprovalAuthority(t *testing.T) {
	t.Setenv("TTG_LIVE_CANARY", "1")
	t.Setenv("TTG_HOST_SECURITY_STATE_ROOT", t.TempDir())

	ws, _, _, fixedA, fixedB := setupPhase10ClosureMultiFileRepo(t)
	srv := helperMockVerifiedCodingMultiFileServer(t, fixedA, fixedB)
	defer srv.Close()
	app := bootPhase9DApp(t, ws, srv.URL+"/v1", "full", 16000)
	defer app.shutdown(context.Background())

	// 1. Oracle file in TargetFiles MUST be rejected before staging!
	if _, err := app.ProposeAndVerifyCodingPatch(context.Background(), VerifiedCodingRequest{
		TaskID: "p1004_oracle_target", Goal: "Edit test",
		TargetFiles: []string{"pkg_test.go"}, OraclePackage: ".", RequiredTests: []string{"TestComputeContract"},
	}); err == nil || !strings.Contains(err.Error(), "ORACLE_FILE_IN_TARGET_SCOPE_DENIED") {
		t.Fatalf("P10-04 FAIL: oracle file in target scope not rejected: %v", err)
	}

	// 2. Path escape MUST be rejected before staging!
	if _, err := app.ProposeAndVerifyCodingPatch(context.Background(), VerifiedCodingRequest{
		TaskID: "p1004_escape", Goal: "Escape",
		TargetFiles: []string{"../outside.go"}, OraclePackage: ".", RequiredTests: []string{"TestComputeContract"},
	}); err == nil || !strings.Contains(err.Error(), "PATH_ESCAPE_BLOCKED") {
		t.Fatalf("P10-04 FAIL: path escape not rejected: %v", err)
	}

	// 3. Trusted host approval authority: nil, forged, and wrong-proposal grants MUST fail closed!
	prop, err := app.ProposeAndVerifyCodingPatch(context.Background(), VerifiedCodingRequest{
		TaskID: "p1004_bind", Goal: "Fix a.go and b.go",
		TargetFiles: []string{"a.go", "b.go"}, OraclePackage: ".", RequiredTests: []string{"TestComputeContract"},
	})
	if err != nil || prop.Status != VCStatusVerifiedAwaitingApproval {
		t.Fatalf("propose failed: %v %s", err, prop.Status)
	}
	if prop.SourceSnapshotID == "" || prop.OracleDigest == "" || prop.BindingDigest == "" || len(prop.DependencyHashes) == 0 || len(prop.OracleFileHashes) == 0 {
		t.Fatalf("P10-04 FAIL: incomplete verification binding metadata: %+v", prop)
	}
	if _, err := app.CommitVerifiedPatchWithGrant(prop.ID, nil); err == nil || !strings.Contains(err.Error(), "APPROVAL_GRANT_REQUIRED") {
		t.Fatalf("P10-04 FAIL: nil grant must fail closed, got: %v", err)
	}
	forgedGrant := &VerifiedCodingApprovalGrant{tokenID: "forged", proposalID: prop.ID, bindingDigest: prop.BindingDigest}
	if _, err := app.CommitVerifiedPatchWithGrant(prop.ID, forgedGrant); err == nil || !strings.Contains(err.Error(), "APPROVAL_GRANT_UNTRUSTED") {
		t.Fatalf("P10-04 FAIL: forged grant must fail closed, got: %v", err)
	}

	// 4. Dependency drift AFTER verification MUST invalidate commit!
	origDep, _ := os.ReadFile(filepath.Join(ws, "dep.go"))
	writeGoFile(t, ws, "dep.go", "package vcclose\n\nfunc BaseOffset() int { return 999 }\n")
	if res, err := app.ApproveAndCommitVerifiedPatch(prop.ID, "dep drifted"); err == nil || !strings.Contains(err.Error(), "VERIFICATION_BINDING_INVALIDATED_DEPENDENCY") || res.Status != VCStatusConflict {
		t.Fatalf("P10-04 FAIL: dependency change after verification must invalidate commit, got err=%v status=%s", err, res.Status)
	}
	// Restore dep.go and verify ORACLE drift invalidates a fresh proposal!
	_ = os.WriteFile(filepath.Join(ws, "dep.go"), origDep, 0644)
	srv2 := helperMockVerifiedCodingMultiFileServer(t, fixedA, fixedB)
	defer srv2.Close()
	app2 := bootPhase9DApp(t, ws, srv2.URL+"/v1", "full", 16000)
	defer app2.shutdown(context.Background())
	propOra, err := app2.ProposeAndVerifyCodingPatch(context.Background(), VerifiedCodingRequest{
		TaskID: "p1004_ora", Goal: "Fix a.go and b.go",
		TargetFiles: []string{"a.go", "b.go"}, OraclePackage: ".", RequiredTests: []string{"TestComputeContract"},
	})
	if err != nil {
		t.Fatal(err)
	}
	writeGoFile(t, ws, "pkg_test.go", "package vcclose\nimport \"testing\"\nfunc TestComputeContract(t *testing.T) {}\n")
	if res, err := app2.ApproveAndCommitVerifiedPatch(propOra.ID, "oracle drifted"); err == nil || !strings.Contains(err.Error(), "VERIFICATION_BINDING_INVALIDATED_ORACLE") || res.Status != VCStatusConflict {
		t.Fatalf("P10-04 FAIL: oracle change after verification must invalidate commit, got err=%v status=%s", err, res.Status)
	}
}

// =============================================================================
// P10-05 — REPLAY LEDGER SENTINEL FAULTS, RECOVERY & HONEST BOUNDARY CHECKS
// =============================================================================
func TestPhase10_Closure_P1005_ReplaySentinelFaultsAndHonestBoundaryChecks(t *testing.T) {
	t.Setenv("TTG_HOST_SECURITY_STATE_ROOT", t.TempDir())
	defer setProvenanceSentinelFaultHookForTest(nil)

	// 1. Sentinel write failure MUST fail closed and leave NO unsentinel'd ledger!
	ws1 := t.TempDir()
	dir1, _ := agent.HostProvenanceSecurityDir(ws1)
	setProvenanceSentinelFaultHookForTest(func(stage string) error {
		if stage == "before_sentinel_write" {
			return fmt.Errorf("ENOSPC: sentinel write failed")
		}
		return nil
	})
	if err := recordAndCheckProvenanceReplay(ws1, "t_sfail", "s_sfail", "d_sfail"); err == nil || !strings.Contains(err.Error(), "PROVENANCE_REPLAY_SENTINEL_WRITE_FAILED") {
		t.Fatalf("P10-05 FAIL: sentinel write error must fail closed, got: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir1, ".provenance_consumed.json")); !os.IsNotExist(err) {
		t.Fatalf("P10-05 FAIL: ledger must not be committed if sentinel write failed")
	}

	// 2. Sentinel sync failure MUST fail closed and leave NO partial sentinel or ledger!
	setProvenanceSentinelFaultHookForTest(func(stage string) error {
		if stage == "before_sentinel_sync" {
			return fmt.Errorf("EIO: sentinel fsync failed")
		}
		return nil
	})
	if err := recordAndCheckProvenanceReplay(ws1, "t_syncfail", "s_syncfail", "d_syncfail"); err == nil || !strings.Contains(err.Error(), "PROVENANCE_REPLAY_SENTINEL_SYNC_FAILED") {
		t.Fatalf("P10-05 FAIL: sentinel sync error must fail closed, got: %v", err)
	}
	setProvenanceSentinelFaultHookForTest(nil)

	// 3. After valid commit, backup & restore of valid v2 ledger preserves replay protection;
	//    pre-v2 legacy ledger without HMAC fails closed instead of silently resetting!
	if err := recordAndCheckProvenanceReplay(ws1, "t_valid_1", "s_valid_1", "d_valid_1"); err != nil {
		t.Fatalf("valid commit failed: %v", err)
	}
	ledgerPath := filepath.Join(dir1, ".provenance_consumed.json")
	backupRaw, err := os.ReadFile(ledgerPath)
	if err != nil {
		t.Fatal(err)
	}
	// Replace with legacy v1 format (no version/hmac) -> MUST fail closed!
	_ = os.WriteFile(ledgerPath, []byte(`{"by_task_id":{"t_valid_1":"d_valid_1|s_valid_1"},"by_seal":{"s_valid_1":"t_valid_1"}}`), 0600)
	if err := recordAndCheckProvenanceReplay(ws1, "t_valid_1", "s_valid_1", "d_valid_1"); err == nil {
		t.Fatalf("P10-05 FAIL: legacy unauthenticated ledger must fail closed")
	}
	// Restore backed-up v2 ledger -> replay of t_valid_1 STILL rejected, new t_valid_2 succeeds!
	_ = os.WriteFile(ledgerPath, backupRaw, 0600)
	if err := recordAndCheckProvenanceReplay(ws1, "t_valid_1", "s_valid_1", "d_valid_1"); err == nil {
		t.Fatalf("P10-05 FAIL: restored valid ledger must still reject replayed t_valid_1")
	}
	if err := recordAndCheckProvenanceReplay(ws1, "t_valid_2", "s_valid_2", "d_valid_2"); err != nil {
		t.Fatalf("P10-05 FAIL: restored valid ledger should accept fresh t_valid_2: %v", err)
	}
}
