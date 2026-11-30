package agent

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ttgide/internal/capabilities"
	fsTool "ttgide/internal/capabilities/tools/fs"
)

func sha256HexAgentTest(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func TestPhase2_1_Task1_ExecutionEvidenceFailClosed_Internal(t *testing.T) {
	t.Run("01_ReceiptMissingPostimageHash_MustFailClosed", func(t *testing.T) {
		ws := t.TempDir()
		target := filepath.Join(ws, "main.go")
		_ = os.WriteFile(target, []byte("package main\n"), 0644)

		recNoHash := ExecutionReceipt{
			CallID:          "c_no_hash",
			ToolID:          "write_file",
			CanonicalID:     "write_file",
			Effects:         []EffectKind{EffectFileWrite},
			Success:         true,
			Verified:        true,
			TargetObject:    "main.go",
			WorkspaceRoot:   capabilities.CanonicalFileTarget(ws),
			CanonicalTarget: capabilities.CanonicalFileTarget(target),
			ArtifactDomain:  "project",
			SessionID:       "sess_1",
			RootTaskID:      "sess_1",
			PostimageSHA256: "",
		}
		if isReceiptArtifactFresh(recNoHash, nil) {
			t.Errorf("[REPRODUCED T1-1a] isReceiptArtifactFresh returned true when PostimageSHA256 is empty")
		}
		if HasCompletionEvidence([]ExecutionReceipt{recNoHash}) {
			t.Errorf("[REPRODUCED T1-1b] HasCompletionEvidence accepted EffectFileWrite receipt missing PostimageSHA256")
		}
	})

	t.Run("02_ReceiptMissingTargetOrAbsPath_MustFailClosed", func(t *testing.T) {
		ws := t.TempDir()
		body := []byte("package main\n")
		target := filepath.Join(ws, "main.go")
		_ = os.WriteFile(target, body, 0644)
		h := sha256HexAgentTest(body)

		recNoTarget := ExecutionReceipt{
			CallID:          "c_no_target",
			ToolID:          "write_file",
			CanonicalID:     "write_file",
			Effects:         []EffectKind{EffectFileWrite},
			Success:         true,
			Verified:        true,
			TargetObject:    "",
			CanonicalTarget: "",
			WorkspaceRoot:   capabilities.CanonicalFileTarget(ws),
			ArtifactDomain:  "project",
			SessionID:       "sess_1",
			RootTaskID:      "sess_1",
			PostimageSHA256: h,
		}
		if isReceiptArtifactFresh(recNoTarget, nil) {
			t.Errorf("[REPRODUCED T1-2a] isReceiptArtifactFresh returned true when CanonicalTarget/TargetObject is missing")
		}
		if HasCompletionEvidence([]ExecutionReceipt{recNoTarget}) {
			t.Errorf("[REPRODUCED T1-2b] HasCompletionEvidence accepted EffectFileWrite receipt missing target")
		}

		recRelOnly := ExecutionReceipt{
			CallID:          "c_rel_only",
			ToolID:          "write_file",
			CanonicalID:     "write_file",
			Effects:         []EffectKind{EffectFileWrite},
			Success:         true,
			Verified:        true,
			TargetObject:    "main.go",
			WorkspaceRoot:   "",
			CanonicalTarget: "",
			ArtifactDomain:  "project",
			SessionID:       "sess_1",
			RootTaskID:      "sess_1",
			PostimageSHA256: h,
		}
		if isReceiptArtifactFresh(recRelOnly, nil) {
			t.Errorf("[REPRODUCED T1-2c] isReceiptArtifactFresh returned true without concrete absolute target path")
		}
	})

	t.Run("03_BuildExecutionReceipt_HostEvidenceTargetMismatch_MustNotFallbackToFirstFile", func(t *testing.T) {
		ws := t.TempDir()
		front := filepath.Join(ws, "frontend", "config.go")
		back := filepath.Join(ws, "backend", "config.go")
		_ = os.MkdirAll(filepath.Dir(front), 0755)
		_ = os.MkdirAll(filepath.Dir(back), 0755)
		_ = os.WriteFile(front, []byte("package frontend\n"), 0644)
		backBytes := []byte("package backend\n")
		_ = os.WriteFile(back, backBytes, 0644)

		cm := capabilities.NewManager()
		fsTool.RegisterFSTools(cm, ws)

		tc := ToolCall{
			ID:                 "call_mismatch",
			Name:               "write_file",
			Arguments:          map[string]any{"path": "frontend/config.go", "_project_root": ws, "_session_id": "sess_m"},
			Result:             "Successfully wrote file",
			IsError:            false,
			hostExecution:      &capabilities.OperationExecutionMeta{TaskID: "sess_m", OperationID: "op_1"},
			hostHandlerSuccess: true,
			hostOutcome:        capabilities.OutcomeCommitted,
			// Mismatched host evidence belonging to backend/config.go instead of frontend/config.go!
			hostEvidence: &capabilities.ToolEvidence{
				WorkspaceRoot: ws,
				Files:         map[string]string{back: sha256HexAgentTest(backBytes)},
			},
		}
		rec := BuildExecutionReceipt(tc, cm)
		if rec.PostimageSHA256 != "" {
			t.Errorf("[REPRODUCED T1-3a] BuildExecutionReceipt fell back to unrelated file in host.Files: got PostimageSHA256=%q CanonicalTarget=%q", rec.PostimageSHA256, rec.CanonicalTarget)
		}
		if rec.Verified {
			t.Errorf("[REPRODUCED T1-3b] BuildExecutionReceipt marked mismatched file receipt Verified=true")
		}
	})

	t.Run("04_MissingLineageInProductionPath_MustFailClosed", func(t *testing.T) {
		ws := t.TempDir()
		target := filepath.Join(ws, "svc.go")
		body := []byte("package main\n")
		_ = os.WriteFile(target, body, 0644)
		h := sha256HexAgentTest(body)

		recAnon := ExecutionReceipt{
			CallID:          "c_anon",
			ToolID:          "write_file",
			CanonicalID:     "write_file",
			Effects:         []EffectKind{EffectFileWrite},
			Arguments:       map[string]any{"path": "svc.go"},
			Success:         true,
			Verified:        true,
			TargetObject:    "svc.go",
			WorkspaceRoot:   capabilities.CanonicalFileTarget(ws),
			CanonicalTarget: capabilities.CanonicalFileTarget(target),
			ArtifactDomain:  "project",
			SessionID:       "",
			RootTaskID:      "",
			PostimageSHA256: h,
		}
		recNamed := recAnon
		recNamed.SessionID = "sess_prod"
		recNamed.RootTaskID = "sess_prod"

		if receiptSameTaskLineage(recNamed, recAnon) {
			t.Errorf("[REPRODUCED T1-4a] receiptSameTaskLineage returned true when one receipt lacked lineage")
		}
		scope := ResolveTrustedActionScope(nil, "full", false, nil, ws)
		scope.SessionID = "sess_prod"
		if receiptMatchesActionScopeLineage(scope, recAnon) {
			t.Errorf("[REPRODUCED T1-4b] receiptMatchesActionScopeLineage accepted receipt missing lineage when scope.SessionID=%q", scope.SessionID)
		}
		contract := BuildCompletionContract("Write svc.go", "", nil, ws)
		if ok, reason := VerifyCompletionAgainstContract(contract, scope, []ExecutionReceipt{recAnon}, "Wrote svc.go"); ok {
			t.Errorf("[REPRODUCED T1-4c] VerifyCompletionAgainstContract accepted receipt missing lineage: %s", reason)
		}
		if HasCompletionEvidence([]ExecutionReceipt{recAnon}) {
			t.Errorf("[REPRODUCED T1-4d] HasCompletionEvidence accepted receipt missing lineage")
		}
	})

	t.Run("05_ValidReceipts_ReadOnlyNonFile_SequentialEdits_AndDelegatedRepairWork", func(t *testing.T) {
		ws := t.TempDir()
		cm := capabilities.NewManager()
		fsTool.RegisterFSTools(cm, ws)

		// Read-only receipt does NOT require file postimage hash
		readTC := ToolCall{
			ID:                 "c_read",
			Name:               "read_file",
			Arguments:          map[string]any{"path": "README.md", "_project_root": ws, "_session_id": "sess_ok"},
			Result:             "# Project README",
			IsError:            false,
			hostExecution:      &capabilities.OperationExecutionMeta{TaskID: "sess_ok", OperationID: "op_read"},
			hostHandlerSuccess: true,
		}
		readRec := BuildExecutionReceipt(readTC, cm)
		if !readRec.Verified || !HasCompletionEvidence([]ExecutionReceipt{readRec}) {
			t.Fatalf("read-only receipt with valid lineage must remain Verified without file hash: %+v", readRec)
		}

		// Valid write_file receipt + sequential edit + delegated repair
		front := filepath.Join(ws, "frontend", "app.go")
		_ = os.MkdirAll(filepath.Dir(front), 0755)
		v1 := []byte("package frontend\nconst V = 1\n")
		_ = os.WriteFile(front, v1, 0644)
		tc1 := ToolCall{
			ID:                 "c_w1",
			Name:               "write_file",
			Arguments:          map[string]any{"path": "frontend/app.go", "_project_root": ws, "_session_id": "sess_ok"},
			Result:             "Successfully wrote file",
			hostExecution:      &capabilities.OperationExecutionMeta{TaskID: "sess_ok", OperationID: "op_w1"},
			hostHandlerSuccess: true,
			hostOutcome:        capabilities.OutcomeCommitted,
			hostEvidence:       &capabilities.ToolEvidence{WorkspaceRoot: ws, Files: map[string]string{front: sha256HexAgentTest(v1)}},
		}
		rec1 := BuildExecutionReceipt(tc1, cm)
		if !rec1.Verified || !HasCompletionEvidence([]ExecutionReceipt{rec1}) {
			t.Fatalf("valid write_file receipt must pass HasCompletionEvidence: %+v", rec1)
		}

		v2 := []byte("package frontend\nconst V = 2\n")
		_ = os.WriteFile(front, v2, 0644)
		tc2 := tc1
		tc2.ID = "c_w2"
		tc2.hostEvidence = &capabilities.ToolEvidence{WorkspaceRoot: ws, Files: map[string]string{front: sha256HexAgentTest(v2)}}
		rec2 := BuildExecutionReceipt(tc2, cm)
		if !HasCompletionEvidence([]ExecutionReceipt{rec1, rec2}) {
			t.Fatalf("sequential valid edits must pass HasCompletionEvidence")
		}

		// Delegated repair
		failDirect := ExecutionReceipt{
			CallID:          "c_fail",
			CanonicalID:     "edit_file",
			Effects:         []EffectKind{EffectFileWrite},
			Success:         false,
			Verified:        false,
			TargetObject:    "frontend/app.go",
			WorkspaceRoot:   capabilities.CanonicalFileTarget(ws),
			CanonicalTarget: capabilities.CanonicalFileTarget(front),
			ArtifactDomain:  "project",
			SessionID:       "sess_ok",
			RootTaskID:      "sess_ok",
		}
		delegBytes, _ := json.Marshal(map[string]string{"frontend/app.go": sha256HexAgentTest(v2)})
		delegOK := ExecutionReceipt{
			CallID:        "c_deleg",
			CanonicalID:   "ide_control",
			Effects:       []EffectKind{EffectSystem},
			Arguments:     map[string]any{"action": "run_task", "goal": "update frontend/app.go"},
			Success:       true,
			Verified:      true,
			WorkspaceRoot: capabilities.CanonicalFileTarget(ws),
			SessionID:     "sess_ok",
			RootTaskID:    "sess_ok",
			ChildTaskID:   "child_1",
			Metadata: map[string]string{
				"delegated_artifacts":  string(delegBytes),
				"delegated_task_id":    "child_1",
				"delegated_attempt_id": "child_1",
				"delegated_workspace":  ws,
			},
		}
		if !HasCompletionEvidence([]ExecutionReceipt{failDirect, delegOK}) {
			t.Fatalf("valid delegated repair must resolve failed direct edit")
		}
		delegCtx := WithHostTaskGrant(nil, NewHostTaskGrant("delegated_repair_test", []ActionCapability{CapProjectRead, CapAgentDelegation}, nil))
		scope := ResolveTrustedActionScope(delegCtx, "full", false, nil, ws)
		scope.SessionID = "sess_ok"
		contract := BuildCompletionContract("Update frontend/app.go", "", nil, ws)
		if ok, reason := VerifyCompletionAgainstContract(contract, scope, []ExecutionReceipt{failDirect, delegOK}, "Updated frontend/app.go"); !ok || !strings.Contains(reason, "ACCEPTED") {
			t.Fatalf("expected contract verification ACCEPTED, got ok=%v reason=%s", ok, reason)
		}
	})
}
