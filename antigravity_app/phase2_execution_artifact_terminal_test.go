package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"ttgide/internal/agent"
	"ttgide/internal/assistant/artifacts"
	"ttgide/internal/capabilities"
	fsTools "ttgide/internal/capabilities/tools/fs"
	gitTools "ttgide/internal/capabilities/tools/git"
	"ttgide/internal/capabilities/tools/mcp"
	termTools "ttgide/internal/capabilities/tools/terminal"
	"ttgide/internal/checkpoint"
	tfContext "ttgide/internal/context"
	"ttgide/internal/storage/sqlite"
)

func TestGitActionRequiresExplicitAction(t *testing.T) {
	manager := capabilities.NewManager()
	gitTools.RegisterGitTools(manager, t.TempDir())
	args := map[string]any{"message": "ambiguous request"}
	if _, err := manager.Execute(t.Context(), "git_action", args); err == nil || !strings.Contains(err.Error(), "unsupported Git action") {
		t.Fatalf("missing action reached Git: %v", err)
	}
	effects := capabilities.ResolveToolCallEffects(manager, "git_action", args)
	if slices.Contains(effects, capabilities.EffectRead) {
		t.Fatalf("missing action was classified as read: %v", effects)
	}
}

func TestAgentDesktopInventoryHandlesLegacyJSONFlag(t *testing.T) {
	const name = "mcp__agent-desktop__agent_desktop_command"
	args := map[string]any{"command": "list-windows", "args": []any{"--json", "--compact", "--timeout-ms", "5000"}}
	clean, inventory := capabilities.AgentDesktopWindowInventoryArgs(args)
	if !inventory || !slices.Equal(clean, []string{"--timeout-ms", "5000"}) {
		t.Fatalf("inventory arguments were not normalized: %v, %v", clean, inventory)
	}
	manager := capabilities.NewManager()
	tool := capabilities.Tool{Definition: capabilities.ToolDefinition{Name: name, Category: "mcp", RequiresAuth: true}}
	manager.Register(tool)
	if slices.Equal(capabilities.ResolveToolCallEffects(manager, name, args), []capabilities.EffectKind{capabilities.EffectRead}) {
		t.Fatal("server name alone classified the call as read-only")
	}
	tool.Definition.LocalAgentDesktop = true
	manager.Register(tool)
	if !slices.Equal(capabilities.ResolveToolCallEffects(manager, name, args), []capabilities.EffectKind{capabilities.EffectRead}) || !manager.RequiresAuth(name) {
		t.Fatal("inventory classification or permission contract is wrong")
	}
	for _, option := range []string{"--trace", "--screenshot", "--headed"} {
		other := map[string]any{"command": "list-windows", "args": []any{option, "fixture"}}
		if _, readOnly := capabilities.AgentDesktopWindowInventoryArgs(other); readOnly {
			t.Fatalf("side-effect option %q was classified as read-only", option)
		}
	}
	if runtime.GOOS != "windows" {
		return
	}
	if _, err := exec.LookPath("agent-desktop"); err != nil {
		t.Log("Agent Desktop CLI unavailable for live inventory check")
		return
	}
	client := mcp.NewClient(mcp.MCPServerConfig{Name: "agent-desktop"}, t.TempDir())
	t.Cleanup(func() { client.Close() })
	result, err := client.CallToolDetailed(t.Context(), "agent_desktop_command", args)
	var info struct {
		OK      bool   `json:"ok"`
		Command string `json:"command"`
	}
	if err != nil || !result.TransportAck || json.Unmarshal([]byte(result.ResultText), &info) != nil || !info.OK || info.Command != "list-windows" {
		t.Fatalf("Windows inventory did not produce a successful JSON receipt: %v", err)
	}
}

func TestAgentDesktopCaptureSealsOnlyVerifiedScreenshotForItsSession(t *testing.T) {
	const session = "asst_capture_fixture"
	root := t.TempDir()
	assistantRoot := filepath.Join(root, ".ttgide", "assistant", "workspace")
	if err := os.MkdirAll(assistantRoot, 0700); err != nil {
		t.Fatal(err)
	}
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, image.NewRGBA(image.Rect(0, 0, 24, 16))); err != nil {
		t.Fatal(err)
	}
	path, _, hash, err := capabilities.WriteContainedAtomicFile(root, []string{".ttgide", "mcp-media"}, "desktop-capture", ".png", encoded.Bytes(), 4096)
	if err != nil {
		t.Fatal(err)
	}
	receipt := agent.ExecutionReceipt{
		CanonicalID: "mcp__agent-desktop__agent_desktop_command", SessionID: session,
		OperationID: "capture-fixture", Success: true, Verified: true,
		Outcome: capabilities.OutcomeNoEffect, Effects: []agent.EffectKind{agent.EffectExternal},
		CanonicalTarget: path, PostimageSHA256: hash,
		Metadata: map[string]string{"verified_desktop_capture": "true"},
	}
	plan := &agent.Plan{ToolCalls: []agent.ToolCall{{Name: receipt.CanonicalID, Receipt: &receipt}}}
	claims := extractVerifiedTurnArtifactClaims(plan, session, nil)
	paths, err := artifacts.CollectVerifiedTurnArtifactsForSession(assistantRoot, session, "", "", claims, nil)
	if err != nil || len(paths) != 1 || paths[0] == path || artifacts.VerifyDeliverableIntegrity(paths[0]) != nil {
		t.Fatalf("verified capture was not sealed as an attachment: paths=%d, error=%v", len(paths), err)
	}
	if _, err := artifacts.CollectVerifiedTurnArtifactsForSession(assistantRoot, "asst_other", "", "", claims, nil); err == nil {
		t.Fatal("a different chat was allowed to attach the capture")
	}
}

func TestAssistantRecallIsolatesOtherChatsAndHonorsDeletion(t *testing.T) {
	workspace := t.TempDir()
	db, err := sqlite.Open(filepath.Join(workspace, "recall.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	for _, fixture := range []struct{ id, root, sender string }{
		{"asst_current", workspace, "user"},
		{"asst_prior", workspace, "user"},
		{"asst_model", workspace, "assistant"},
		{"asst_other", t.TempDir(), "user"},
		{"vibe_fixture", workspace, "user"},
		{"tg_fixture", workspace, "user"},
	} {
		if err := db.SaveSession(fixture.id, fixture.id, fixture.root); err != nil {
			t.Fatal(err)
		}
		if err := db.SaveMessage(fixture.id+"_message", fixture.id, fixture.sender, "Tôi thích cà phê arabica", "{}"); err != nil {
			t.Fatal(err)
		}
	}
	listed, err := db.ListAssistantSessions(workspace)
	if err != nil || len(listed) != 4 || !slices.ContainsFunc(listed, func(session sqlite.SessionRecord) bool { return session.ID == "tg_fixture" }) {
		t.Fatalf("Assistant sidebar did not include local and Telegram chats: %#v, %v", listed, err)
	}
	recalled, err := db.RecallAssistantHistory(t.Context(), workspace, "asst_current", "arabica")
	if err != nil || len(recalled) != 1 || recalled[0].MessageID != "asst_prior_message" {
		t.Fatalf("unexpected cross-session recall: %#v, %v", recalled, err)
	}
	if err := db.DeleteSession("asst_prior"); err != nil {
		t.Fatal(err)
	}
	recalled, err = db.RecallAssistantHistory(t.Context(), workspace, "asst_current", "arabica")
	if err != nil || len(recalled) != 0 {
		t.Fatalf("deleted message still returned: %#v, %v", recalled, err)
	}
}

func TestDelegatedReportGatesCompletionAndDetectsChanges(t *testing.T) {
	rec := sqlite.IDEDelegation{Workspace: t.TempDir(), Parent: "asst_parent", Child: "sess_assistant_child"}
	verification := delegatedVerification{Required: true, Command: "go test ./..."}
	plan := &agent.Plan{TaskCompleted: true}
	if state, _ := evaluateChildCompletion("", plan, nil, "finished", verification); state != "UNVERIFIED" {
		t.Fatalf("task without a test receipt was reported as %s", state)
	}

	exitCode := 0
	plan.ToolCalls = []agent.ToolCall{{
		Arguments: map[string]any{"command": verification.Command},
		Result:    "verified test output",
		Receipt: &agent.ExecutionReceipt{
			CanonicalID: "run_command", Success: true, Verified: true, Outcome: capabilities.OutcomeNoEffect,
			WorkspaceRoot: rec.Workspace,
			Evidence:      []capabilities.EvidenceRecord{{Kind: capabilities.EvidenceProcess, ExitCode: &exitCode, WorkDir: rec.Workspace}},
		},
	}}
	rec.State, rec.Result, _ = encodeDelegatedResult(rec, "", plan, nil, "finished", verification)
	var envelope delegatedResult
	if err := json.Unmarshal([]byte(rec.Result), &envelope); err != nil || envelope.Report == nil {
		t.Fatalf("report missing: %v", err)
	}
	ack := delegationAcknowledgement(rec)
	if !strings.Contains(ack, `"worker_completion_verified":true`) || !strings.Contains(ack, "verified test output") {
		t.Fatalf("verified test did not reach the Assistant: %s", ack)
	}
	if err := os.WriteFile(envelope.Report.Path, []byte("forged markdown"), 0600); err != nil {
		t.Fatal(err)
	}
	ack = delegationAcknowledgement(rec)
	if !strings.Contains(ack, `"worker_completion_verified":false`) || strings.Contains(ack, "forged markdown") {
		t.Fatal("changed report was accepted")
	}
	plan.ToolCalls = append(plan.ToolCalls, agent.ToolCall{Receipt: &agent.ExecutionReceipt{
		CanonicalID: "write_file", Verified: true, Success: true, Effects: []agent.EffectKind{agent.EffectFileWrite},
	}})
	if state, _ := evaluateChildCompletion("", plan, nil, "finished", verification); state != "UNVERIFIED" {
		t.Fatalf("test from before the last write was accepted: %s", state)
	}
}

func buildValidTestPPTXBytes(t *testing.T, slideTitle string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	entries := map[string]string{
		"[Content_Types].xml":   `<?xml version="1.0" encoding="UTF-8" standalone="yes"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/><Default Extension="xml" ContentType="application/xml"/><Override PartName="/ppt/presentation.xml" ContentType="application/vnd.openxmlformats-officedocument.presentationml.presentation.main+xml"/><Override PartName="/ppt/slides/slide1.xml" ContentType="application/vnd.openxmlformats-officedocument.presentationml.slide+xml"/></Types>`,
		"_rels/.rels":           `<?xml version="1.0" encoding="UTF-8" standalone="yes"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="ppt/presentation.xml"/></Relationships>`,
		"ppt/presentation.xml":  `<?xml version="1.0" encoding="UTF-8" standalone="yes"?><p:presentation xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships" xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main"><p:sldIdLst><p:sldId id="256" r:id="rId2"/></p:sldIdLst></p:presentation>`,
		"ppt/slides/slide1.xml": `<?xml version="1.0" encoding="UTF-8" standalone="yes"?><p:sld xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main"><p:cSld><p:spTree><p:sp><p:txBody><a:p><a:r><a:t>` + slideTitle + `</a:t></a:r></a:p></p:txBody></p:sp></p:spTree></p:cSld></p:sld>`,
	}
	for name, body := range entries {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatalf("create zip entry %s: %v", name, err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatalf("write zip entry %s: %v", name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close pptx zip: %v", err)
	}
	return buf.Bytes()
}

func createDirectoryAlias(t *testing.T, linkPath, targetDir string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		cmd := exec.Command("cmd", "/c", "mklink", "/J", linkPath, targetDir)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("mklink /J failed (%v): %s", err, string(out))
		}
		return
	}
	if err := os.Symlink(targetDir, linkPath); err != nil {
		t.Fatalf("os.Symlink failed: %v", err)
	}
}

func sha256HexBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// =============================================================================
// SECTION 3 — BUG-03: CANONICAL EXECUTION EVIDENCE (8 MANDATORY REGRESSIONS)
// =============================================================================

func TestPhase2_BUG03_CanonicalExecutionEvidence(t *testing.T) {
	t.Run("01_SameBasenameDifferentDirectories", func(t *testing.T) {
		ws := t.TempDir()
		frontPath := filepath.Join(ws, "frontend", "config.go")
		backPath := filepath.Join(ws, "backend", "config.go")
		_ = os.MkdirAll(filepath.Dir(frontPath), 0755)
		_ = os.MkdirAll(filepath.Dir(backPath), 0755)
		_ = os.WriteFile(frontPath, []byte("package frontend\n"), 0644)
		backBytes := []byte("package backend\nconst Port = 9000\n")
		_ = os.WriteFile(backPath, backBytes, 0644)
		backHash := sha256HexBytes(backBytes)

		failedFront := agent.ExecutionReceipt{
			CallID:          "c1",
			ToolID:          "edit_file",
			CanonicalID:     "edit_file",
			Effects:         []agent.EffectKind{agent.EffectFileWrite},
			Success:         false,
			Verified:        false,
			TargetObject:    "frontend/config.go",
			WorkspaceRoot:   capabilities.CanonicalFileTarget(ws),
			CanonicalTarget: capabilities.CanonicalFileTarget(frontPath),
			ArtifactDomain:  "project",
			SessionID:       "sess_1",
			RootTaskID:      "sess_1",
			Error:           "target snippet not found",
		}
		succeededBack := agent.ExecutionReceipt{
			CallID:          "c2",
			ToolID:          "edit_file",
			CanonicalID:     "edit_file",
			Effects:         []agent.EffectKind{agent.EffectFileWrite},
			Success:         true,
			Verified:        true,
			TargetObject:    "backend/config.go",
			WorkspaceRoot:   capabilities.CanonicalFileTarget(ws),
			CanonicalTarget: capabilities.CanonicalFileTarget(backPath),
			ArtifactDomain:  "project",
			SessionID:       "sess_1",
			RootTaskID:      "sess_1",
			PostimageSHA256: backHash,
		}
		if agent.HasCompletionEvidence([]agent.ExecutionReceipt{failedFront, succeededBack}) {
			t.Fatalf("backend/config.go receipt must NEVER resolve failed frontend/config.go")
		}

		frontUpdated := []byte("package frontend\nconst Port = 3000\n")
		_ = os.WriteFile(frontPath, frontUpdated, 0644)
		succeededFront := agent.ExecutionReceipt{
			CallID:          "c3",
			ToolID:          "edit_file",
			CanonicalID:     "edit_file",
			Effects:         []agent.EffectKind{agent.EffectFileWrite},
			Success:         true,
			Verified:        true,
			TargetObject:    "frontend/config.go",
			WorkspaceRoot:   capabilities.CanonicalFileTarget(ws),
			CanonicalTarget: capabilities.CanonicalFileTarget(frontPath),
			ArtifactDomain:  "project",
			SessionID:       "sess_1",
			RootTaskID:      "sess_1",
			PostimageSHA256: sha256HexBytes(frontUpdated),
		}
		if !agent.HasCompletionEvidence([]agent.ExecutionReceipt{failedFront, succeededBack, succeededFront}) {
			t.Fatalf("expected exact canonical frontend/config.go receipt to resolve earlier failure")
		}
	})

	t.Run("02_SameRelativePathDifferentWorkspaces", func(t *testing.T) {
		wsA := t.TempDir()
		wsB := t.TempDir()
		fileA := filepath.Join(wsA, "frontend", "config.go")
		fileB := filepath.Join(wsB, "frontend", "config.go")
		_ = os.MkdirAll(filepath.Dir(fileA), 0755)
		_ = os.MkdirAll(filepath.Dir(fileB), 0755)
		_ = os.WriteFile(fileA, []byte("package a\n"), 0644)
		bytesB := []byte("package b\n")
		_ = os.WriteFile(fileB, bytesB, 0644)

		failA := agent.ExecutionReceipt{
			CallID:        "a1",
			CanonicalID:   "edit_file",
			Effects:       []agent.EffectKind{agent.EffectFileWrite},
			Success:       false,
			Verified:      false,
			TargetObject:  "frontend/config.go",
			WorkspaceRoot: wsA,
			SessionID:     "sess_shared",
		}
		okB := agent.ExecutionReceipt{
			CallID:          "b1",
			CanonicalID:     "edit_file",
			Effects:         []agent.EffectKind{agent.EffectFileWrite},
			Success:         true,
			Verified:        true,
			TargetObject:    "frontend/config.go",
			WorkspaceRoot:   wsB,
			SessionID:       "sess_shared",
			PostimageSHA256: sha256HexBytes(bytesB),
		}
		if agent.HasCompletionEvidence([]agent.ExecutionReceipt{failA, okB}) {
			t.Fatalf("receipt from wsB must NEVER resolve failed receipt on same relative path in wsA")
		}

		scopeA := agent.NewActionScope("test", []agent.EffectKind{agent.EffectRead, agent.EffectFileWrite}, nil, wsA)
		contract := agent.BuildCompletionContract("Update frontend/config.go", "", nil, wsA)
		if ok, reason := agent.VerifyCompletionAgainstContract(contract, scopeA, []agent.ExecutionReceipt{okB}, "Updated frontend/config.go"); ok {
			t.Fatalf("expected VerifyCompletionAgainstContract to reject foreign workspace receipt, got ok=true (%s)", reason)
		}
	})

	t.Run("03_ProjectFileVsAssistantScratchSameName", func(t *testing.T) {
		ws := t.TempDir()
		scratch := filepath.Join(ws, ".ttgide", "assistant", "workspace")
		_ = os.MkdirAll(scratch, 0755)
		projCfg := filepath.Join(ws, "config.go")
		scratchCfg := filepath.Join(scratch, "config.go")
		_ = os.WriteFile(projCfg, []byte("package main\n"), 0644)

		cm := capabilities.NewManager()
		fsTools.RegisterFSTools(cm, ws)

		// Assistant attempts direct edit on project config.go -> rejected by sandbox isolation.
		_, editErr := cm.Execute(context.Background(), "edit_file", map[string]any{
			"path":    scratchCfg,
			"target":  "package main",
			"replace": "package edited",
		})
		if editErr == nil || !strings.Contains(editErr.Error(), "[ASSISTANT_SANDBOX_READ_ONLY_PROJECT]") {
			t.Fatalf("expected ASSISTANT_SANDBOX_READ_ONLY_PROJECT error, got: %v", editErr)
		}
		failCall := agent.ToolCall{
			ID:      "tc_fail_proj",
			Name:    "edit_file",
			IsError: true,
			Result:  editErr.Error(),
			Arguments: map[string]any{
				"path":                scratchCfg,
				"_project_root":       ws,
				"_scratch_dir":        scratch,
				"_logical_target_rel": "config.go",
				"_session_id":         "asst_sess_1",
			},
		}
		failRec := agent.BuildExecutionReceipt(failCall, cm)
		if failRec.ArtifactDomain != "project" {
			t.Fatalf("expected failed Assistant project edit to have ArtifactDomain='project', got %q", failRec.ArtifactDomain)
		}

		// Assistant writes scratch config.go -> succeeds in assistant_scratch domain, must NOT resolve project failure!
		scratchData := []byte("package scratch\n")
		_ = os.WriteFile(scratchCfg, scratchData, 0644)
		scratchRec := agent.ExecutionReceipt{
			CallID:          "tc_scratch_ok",
			CanonicalID:     "write_file",
			Effects:         []agent.EffectKind{agent.EffectFileWrite},
			Success:         true,
			Verified:        true,
			TargetObject:    scratchCfg,
			WorkspaceRoot:   capabilities.CanonicalFileTarget(ws),
			CanonicalTarget: capabilities.CanonicalFileTarget(scratchCfg),
			ArtifactDomain:  "assistant_scratch",
			SessionID:       "asst_sess_1",
			RootTaskID:      "asst_sess_1",
			PostimageSHA256: sha256HexBytes(scratchData),
		}
		if agent.HasCompletionEvidence([]agent.ExecutionReceipt{failRec, scratchRec}) {
			t.Fatalf("assistant_scratch write on config.go must NEVER resolve failed project edit on config.go")
		}
	})

	t.Run("04_ReceiptFromDifferentTaskOrSessionRejected", func(t *testing.T) {
		ws := t.TempDir()
		target := filepath.Join(ws, "app_config.go")
		body := []byte("package main\nconst Ready = true\n")
		_ = os.WriteFile(target, body, 0644)

		failTaskA := agent.ExecutionReceipt{
			CallID:          "a1",
			CanonicalID:     "edit_file",
			Effects:         []agent.EffectKind{agent.EffectFileWrite},
			Success:         false,
			Verified:        false,
			TargetObject:    "app_config.go",
			WorkspaceRoot:   capabilities.CanonicalFileTarget(ws),
			CanonicalTarget: capabilities.CanonicalFileTarget(target),
			ArtifactDomain:  "project",
			SessionID:       "sess_A",
			RootTaskID:      "task_A",
		}
		okTaskB := agent.ExecutionReceipt{
			CallID:          "b1",
			CanonicalID:     "edit_file",
			Effects:         []agent.EffectKind{agent.EffectFileWrite},
			Success:         true,
			Verified:        true,
			TargetObject:    "app_config.go",
			WorkspaceRoot:   capabilities.CanonicalFileTarget(ws),
			CanonicalTarget: capabilities.CanonicalFileTarget(target),
			ArtifactDomain:  "project",
			SessionID:       "sess_B",
			RootTaskID:      "task_B",
			PostimageSHA256: sha256HexBytes(body),
		}
		if agent.HasCompletionEvidence([]agent.ExecutionReceipt{failTaskA, okTaskB}) {
			t.Fatalf("receipt from task_B/sess_B must NEVER resolve failure in task_A/sess_A")
		}

		scopeA := agent.NewActionScope("test", []agent.EffectKind{agent.EffectRead, agent.EffectFileWrite}, nil, ws)
		scopeA.SessionID = "sess_A"
		contract := agent.BuildCompletionContract("Edit app_config.go", "", nil, ws)
		if ok, reason := agent.VerifyCompletionAgainstContract(contract, scopeA, []agent.ExecutionReceipt{okTaskB}, "Edited app_config.go"); ok {
			t.Fatalf("expected cross-session receipt to be rejected by VerifyCompletionAgainstContract, got ok=true (%s)", reason)
		}
	})

	t.Run("05_ArtifactModifiedAfterReceiptInvalidatesStaleEvidence", func(t *testing.T) {
		ws := t.TempDir()
		target := filepath.Join(ws, "handler.go")
		v1 := []byte("package main\nfunc Version() int { return 1 }\n")
		_ = os.WriteFile(target, v1, 0644)
		h1 := sha256HexBytes(v1)

		rec1 := agent.ExecutionReceipt{
			CallID:          "r1",
			CanonicalID:     "write_file",
			Effects:         []agent.EffectKind{agent.EffectFileWrite},
			Arguments:       map[string]any{"path": "handler.go"},
			Success:         true,
			Verified:        true,
			TargetObject:    "handler.go",
			WorkspaceRoot:   capabilities.CanonicalFileTarget(ws),
			CanonicalTarget: capabilities.CanonicalFileTarget(target),
			ArtifactDomain:  "project",
			SessionID:       "sess_fresh",
			RootTaskID:      "sess_fresh",
			PostimageSHA256: h1,
			Metadata:        map[string]string{"postcondition_sha256": h1},
		}
		if !agent.HasCompletionEvidence([]agent.ExecutionReceipt{rec1}) {
			t.Fatalf("expected fresh receipt matching disk postimage to be valid")
		}

		// External modification after receipt was recorded -> receipt is now stale!
		_ = os.WriteFile(target, []byte("package main\nfunc Version() int { return 999 /* tampered */ }\n"), 0644)
		if agent.HasCompletionEvidence([]agent.ExecutionReceipt{rec1}) {
			t.Fatalf("stale receipt must NOT validate artifact whose disk bytes changed afterward")
		}
		scope := agent.NewActionScope("test", []agent.EffectKind{agent.EffectRead, agent.EffectFileWrite}, nil, ws)
		scope.ExpectedFileSHA256 = map[string]string{"handler.go": h1}
		contract := agent.BuildCompletionContract("Write handler.go", "", nil, ws)
		if ok, _ := agent.VerifyCompletionAgainstContract(contract, scope, []agent.ExecutionReceipt{rec1}, "Wrote handler.go"); ok {
			t.Fatalf("VerifyCompletionAgainstContract must reject stale postimage when disk file changed")
		}

		// Legitimate subsequent agent edit recording new postimage H2 -> valid again!
		v2 := []byte("package main\nfunc Version() int { return 2 }\n")
		_ = os.WriteFile(target, v2, 0644)
		h2 := sha256HexBytes(v2)
		rec2 := rec1
		rec2.CallID = "r2"
		rec2.PostimageSHA256 = h2
		rec2.Metadata = map[string]string{"postcondition_sha256": h2}
		if !agent.HasCompletionEvidence([]agent.ExecutionReceipt{rec1, rec2}) {
			t.Fatalf("sequential agent edits where latest receipt matches live disk must be valid")
		}
	})

	t.Run("06_DelegatedCodingAgentEditsExactFileAndToolSuccessNotEqualTaskSuccess", func(t *testing.T) {
		ws := t.TempDir()
		frontPath := filepath.Join(ws, "frontend", "config.go")
		_ = os.MkdirAll(filepath.Dir(frontPath), 0755)
		_ = os.WriteFile(frontPath, []byte("package frontend\nconst Mode = \"old\"\n"), 0644)

		cm := capabilities.NewManager()
		fsTools.RegisterFSTools(cm, ws)

		// Child Coding Agent executes edit_file on frontend/config.go
		ctxChild, childSink := capabilities.WithToolEvidenceSink(context.Background())
		resStr, err := cm.Execute(ctxChild, "edit_file", map[string]any{
			"path":        "frontend/config.go",
			"target":      `const Mode = "old"`,
			"replacement": `const Mode = "verified_new"`,
		})
		if err != nil {
			t.Fatalf("child edit_file failed: %v", err)
		}
		evChild := childSink.Snapshot()
		childTC := agent.ToolCall{
			ID:   "child_tc_1",
			Name: "edit_file",
			Arguments: map[string]any{
				"path":          "frontend/config.go",
				"_project_root": ws,
				"_session_id":   "child_sess_1",
			},
			Result:  resStr,
			IsError: false,
		}
		// Build receipt via live file version
		liveFrontHash, _ := capabilities.FileVersion(frontPath)
		childReceipt := agent.BuildExecutionReceipt(childTC, cm)
		childReceipt.Verified = true
		childReceipt.CanonicalTarget = capabilities.CanonicalFileTarget(frontPath)
		childReceipt.PostimageSHA256 = liveFrontHash
		childReceipt.Metadata["postcondition_sha256"] = liveFrontHash
		childReceipt.Metadata["canonical_target"] = childReceipt.CanonicalTarget
		childTC.Receipt = &childReceipt

		_ = evChild
		childPlan := &agent.Plan{
			ID:            "plan_child_1",
			Goal:          "Fix frontend/config.go",
			Answer:        "Updated Mode in frontend/config.go",
			TaskCompleted: true,
			ToolCalls:     []agent.ToolCall{childTC},
		}
		state, compEv := evaluateChildCompletion("Fix frontend/config.go", childPlan, nil, childPlan.Answer, delegatedVerification{})
		if state != "SUCCEEDED" || !compEv.ArtifactsVerified {
			t.Fatalf("expected child completion SUCCEEDED with verified artifacts, got state=%s ev=%+v", state, compEv)
		}

		// Tool success != Task success: read_file alone on a code-edit contract must NOT be SUCCEEDED!
		readOnlyPlan := &agent.Plan{
			ID:            "plan_readonly",
			Goal:          "Fix frontend/config.go",
			Answer:        "I read frontend/config.go",
			TaskCompleted: true,
			CompletionContract: &agent.CompletionContract{
				Outcome:               "Fix frontend/config.go",
				Expectation:           agent.ExpectationStateChange,
				RequiresAction:        true,
				RequiresStateMutation: true,
				TargetFiles:           []string{"frontend/config.go"},
			},
			ToolCalls: []agent.ToolCall{{
				ID:        "ro_1",
				Name:      "read_file",
				Arguments: map[string]any{"path": "frontend/config.go"},
				Result:    "package frontend...",
			}},
		}
		roState, _ := evaluateChildCompletion("Fix bug in frontend/config.go", readOnlyPlan, nil, readOnlyPlan.Answer, delegatedVerification{})
		if roState == "SUCCEEDED" {
			t.Fatalf("read_file tool success alone must NOT mark code-edit task SUCCEEDED")
		}

		// Parent Assistant failed direct edit on frontend/config.go, then received ide_control delegated_artifacts for frontend/config.go
		delegJSON, _ := json.Marshal(map[string]string{"frontend/config.go": liveFrontHash})
		parentFail := agent.ExecutionReceipt{
			CallID:          "p_fail",
			CanonicalID:     "edit_file",
			Effects:         []agent.EffectKind{agent.EffectFileWrite},
			Success:         false,
			Verified:        false,
			TargetObject:    "frontend/config.go",
			WorkspaceRoot:   capabilities.CanonicalFileTarget(ws),
			CanonicalTarget: capabilities.CanonicalFileTarget(frontPath),
			ArtifactDomain:  "project",
			SessionID:       "parent_sess_1",
			RootTaskID:      "parent_sess_1",
		}
		parentDeleg := agent.ExecutionReceipt{
			CallID:        "p_deleg",
			CanonicalID:   "ide_control",
			Effects:       []agent.EffectKind{agent.EffectSystem},
			Arguments:     map[string]any{"action": "run_task", "goal": "Fix frontend/config.go"},
			Success:       true,
			Verified:      true,
			WorkspaceRoot: capabilities.CanonicalFileTarget(ws),
			SessionID:     "parent_sess_1",
			RootTaskID:    "parent_sess_1",
			ChildTaskID:   "child_sess_1",
			Metadata: map[string]string{
				"delegated_artifacts":  string(delegJSON),
				"delegated_task_id":    "child_sess_1",
				"delegated_attempt_id": "child_sess_1",
				"delegated_workspace":  ws,
			},
		}
		if !agent.HasCompletionEvidence([]agent.ExecutionReceipt{parentFail, parentDeleg}) {
			t.Fatalf("expected verified ide_control delegation on exact canonical frontend/config.go to resolve parent failure")
		}
		parentScope := agent.NewActionScope("test", []agent.EffectKind{agent.EffectRead, agent.EffectFileWrite, agent.EffectSystem}, nil, ws)
		parentScope.SessionID = "parent_sess_1"
		parentContract := agent.BuildCompletionContract("Update frontend/config.go", "", nil, ws)
		if ok, reason := agent.VerifyCompletionAgainstContract(parentContract, parentScope, []agent.ExecutionReceipt{parentFail, parentDeleg}, "Delegated update to frontend/config.go"); !ok {
			t.Fatalf("expected parent contract verification to succeed, got ok=false: %s", reason)
		}
	})

	t.Run("07_SymlinkJunctionAndPlatformPathAliases", func(t *testing.T) {
		root := t.TempDir()
		ws := filepath.Join(root, "workspace")
		outside := filepath.Join(root, "outside")
		_ = os.MkdirAll(filepath.Join(ws, "frontend"), 0755)
		_ = os.MkdirAll(outside, 0755)
		realFile := filepath.Join(ws, "frontend", "config.go")
		body := []byte("package frontend\nconst AliasOK = true\n")
		_ = os.WriteFile(realFile, body, 0644)
		_ = os.WriteFile(filepath.Join(outside, "secret.go"), []byte("package secret\n"), 0644)

		aliasDir := filepath.Join(ws, "alias_front")
		createDirectoryAlias(t, aliasDir, filepath.Join(ws, "frontend"))

		escapeDir := filepath.Join(ws, "escape_out")
		createDirectoryAlias(t, escapeDir, outside)

		// Alias inside workspace resolves to exact same canonical target as Frontend\./config.go
		failAlias := agent.ExecutionReceipt{
			CallID:        "al_1",
			CanonicalID:   "edit_file",
			Effects:       []agent.EffectKind{agent.EffectFileWrite},
			Success:       false,
			Verified:      false,
			TargetObject:  filepath.Join("Frontend", ".", "Config.go"),
			WorkspaceRoot: ws,
			SessionID:     "sess_alias",
		}
		okAlias := agent.ExecutionReceipt{
			CallID:          "al_2",
			CanonicalID:     "edit_file",
			Effects:         []agent.EffectKind{agent.EffectFileWrite},
			Success:         true,
			Verified:        true,
			TargetObject:    "alias_front/config.go",
			WorkspaceRoot:   ws,
			SessionID:       "sess_alias",
			PostimageSHA256: sha256HexBytes(body),
		}
		if runtime.GOOS == "windows" {
			if !agent.HasCompletionEvidence([]agent.ExecutionReceipt{failAlias, okAlias}) {
				t.Fatalf("in-workspace junction and case/dot alias to same physical file must resolve canonically")
			}
		}

		// Escaping junction outside workspace must be blocked by VerifyWorkspaceTargetAtExecutionTime
		if err := agent.VerifyWorkspaceTargetAtExecutionTime(ws, filepath.Join(escapeDir, "secret.go")); err == nil {
			t.Fatalf("expected junction escaping workspace to be rejected")
		}
	})

	t.Run("08_CheckpointRecoveryPreservesCanonicalArtifactIdentity", func(t *testing.T) {
		ws := t.TempDir()
		front := filepath.Join(ws, "frontend", "config.go")
		back := filepath.Join(ws, "backend", "config.go")
		_ = os.MkdirAll(filepath.Dir(front), 0755)
		_ = os.MkdirAll(filepath.Dir(back), 0755)
		_ = os.WriteFile(front, []byte("FRONT_V0"), 0644)
		_ = os.WriteFile(back, []byte("BACK_V0"), 0644)

		mgr := checkpoint.NewManager(ws)
		cp, err := mgr.CreateCheckpoint("sess_cp", "before dual config edit", []string{`Frontend\Config.go`, "backend/config.go"})
		if err != nil {
			t.Fatalf("CreateCheckpoint: %v", err)
		}

		frontV1 := []byte("FRONT_V1_EDITED")
		backV1 := []byte("BACK_V1_EDITED")
		_ = os.WriteFile(front, frontV1, 0644)
		_ = os.WriteFile(back, backV1, 0644)

		if err := mgr.RecordCommittedFiles(cp.ID, map[string]string{
			front: sha256HexBytes(frontV1),
			back:  sha256HexBytes(backV1),
		}); err != nil {
			t.Fatalf("RecordCommittedFiles: %v", err)
		}

		// Reload manager from disk to test full checkpoint recovery persistence
		reloaded := checkpoint.NewManager(ws)
		if errs := reloaded.LoadErrors(); len(errs) > 0 {
			t.Fatalf("unexpected checkpoint load errors: %v", errs)
		}
		if err := reloaded.Rollback(cp.ID); err != nil {
			t.Fatalf("Rollback failed: %v", err)
		}
		gotFront, _ := os.ReadFile(front)
		gotBack, _ := os.ReadFile(back)
		if string(gotFront) != "FRONT_V0" || string(gotBack) != "BACK_V0" {
			t.Fatalf("checkpoint rollback corrupted identity: front=%q back=%q", string(gotFront), string(gotBack))
		}
	})
}

// =============================================================================
// SECTION 4 — BUG-04: TERMINAL EXECUTION CORRECTNESS (10 MANDATORY REGRESSIONS)
// =============================================================================

func TestPhase2_BUG04_TerminalExecutionCorrectness(t *testing.T) {
	ws := t.TempDir()
	cm := capabilities.NewManager()
	fsTools.RegisterFSTools(cm, ws)
	termTools.RegisterTerminalTools(cm, ws)

	t.Run("01_FirstCommandFails_SecondCommandDoesNotRun", func(t *testing.T) {
		marker := filepath.Join(ws, "must_not_exist.txt")
		var cmdStr string
		if runtime.GOOS == "windows" {
			cmdStr = `cmd /c "exit /b 3" && Write-Output SECOND_RAN && Set-Content -Path "must_not_exist.txt" -Value "bad"`
		} else {
			cmdStr = `sh -c "exit 3" && echo SECOND_RAN && touch must_not_exist.txt`
		}
		out, err := cm.Execute(context.Background(), "run_command", map[string]any{"command": cmdStr, "cwd": ws})
		if err == nil {
			t.Fatalf("expected failing first command in && chain to return error, got nil (out=%q)", out)
		}
		if strings.Contains(out, "SECOND_RAN") {
			t.Fatalf("second command ran after failure: %q", out)
		}
		if _, statErr := os.Stat(marker); statErr == nil {
			t.Fatalf("marker file was created despite first command failing")
		}
	})

	t.Run("02_FirstCommandSucceeds_SecondCommandRuns", func(t *testing.T) {
		var cmdStr string
		if runtime.GOOS == "windows" {
			cmdStr = `cmd /c "exit /b 0" && Write-Output CHAIN_SUCCESS_OK`
		} else {
			cmdStr = `true && echo CHAIN_SUCCESS_OK`
		}
		out, err := cm.Execute(context.Background(), "run_command", map[string]any{"command": cmdStr, "cwd": ws})
		if err != nil {
			t.Fatalf("expected && chain to succeed: %v (out=%q)", err, out)
		}
		if !strings.Contains(out, "CHAIN_SUCCESS_OK") {
			t.Fatalf("expected CHAIN_SUCCESS_OK in output, got %q", out)
		}
	})

	t.Run("03_QuotedAmpersandStringsRemainUntouched", func(t *testing.T) {
		var cmdDouble, cmdSingle string
		if runtime.GOOS == "windows" {
			cmdDouble = `Write-Output "A && B && C"`
			cmdSingle = `Write-Output 'X && Y ; Z'`
		} else {
			cmdDouble = `printf '%s\n' "A && B && C"`
			cmdSingle = `printf '%s\n' 'X && Y ; Z'`
		}
		outD, err := cm.Execute(context.Background(), "run_command", map[string]any{"command": cmdDouble, "cwd": ws})
		if err != nil || strings.TrimSpace(outD) != "A && B && C" {
			t.Fatalf("double-quoted && mutated: err=%v out=%q", err, outD)
		}
		outS, err := cm.Execute(context.Background(), "run_command", map[string]any{"command": cmdSingle, "cwd": ws})
		if err != nil || strings.TrimSpace(outS) != "X && Y ; Z" {
			t.Fatalf("single-quoted && mutated: err=%v out=%q", err, outS)
		}
	})

	t.Run("04_PathsWithSpacesAndVietnameseUnicode", func(t *testing.T) {
		vnDir := filepath.Join(ws, "Báo cáo quý 1 năm 2026")
		_ = os.MkdirAll(vnDir, 0755)
		pyScript := filepath.Join(vnDir, "tính doanh thu.py")
		_ = os.WriteFile(pyScript, []byte("import os\nprint('CWD_OK=' + os.path.basename(os.getcwd()))\n"), 0644)

		out, err := cm.Execute(context.Background(), "run_command", map[string]any{
			"script_path": pyScript,
			"cwd":         vnDir,
		})
		if err != nil {
			t.Fatalf("Vietnamese path with spaces failed: %v", err)
		}
		if !strings.Contains(out, "CWD_OK=Báo cáo quý 1 năm 2026") {
			t.Fatalf("unexpected Vietnamese cwd output: %q", out)
		}
	})

	t.Run("05_ExplicitShellSelectionPowerShellAndCmd", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			outCmd, err := cm.Execute(context.Background(), "run_command", map[string]any{
				"command": `echo FIRST_CMD_OK && echo "LITERAL && IN CMD"`,
				"shell":   "cmd",
				"cwd":     ws,
			})
			if err != nil || !strings.Contains(outCmd, "FIRST_CMD_OK") || !strings.Contains(outCmd, `"LITERAL && IN CMD"`) {
				t.Fatalf("cmd shell execution failed: err=%v out=%q", err, outCmd)
			}
			outFail, err := cm.Execute(context.Background(), "run_command", map[string]any{
				"command": `exit /b 2 && echo SHOULD_NOT_RUN`,
				"shell":   "cmd",
				"cwd":     ws,
			})
			if err == nil || strings.Contains(outFail, "SHOULD_NOT_RUN") {
				t.Fatalf("cmd shell && did not short-circuit: err=%v out=%q", err, outFail)
			}
		}
		if _, err := cm.Execute(context.Background(), "run_command", map[string]any{
			"command": "echo hi",
			"shell":   "nonexistent_shell_xyz",
			"cwd":     ws,
		}); err == nil {
			t.Fatalf("expected unsupported shell to be rejected cleanly")
		}
	})

	t.Run("06_NodeAndPythonScriptsInAssistantScratchIsolation", func(t *testing.T) {
		projRoot := t.TempDir()
		scratch := filepath.Join(projRoot, ".ttgide", "assistant", "workspace")
		_ = os.MkdirAll(scratch, 0755)

		asstCM := capabilities.NewManager()
		fsTools.RegisterFSTools(asstCM, projRoot)
		termTools.RegisterTerminalTools(asstCM, projRoot)

		// Create Python and Node scripts in Assistant scratch that write relative output files
		pyCode := "open('py_artifact.txt', 'w', encoding='utf-8').write('PY_SCRATCH_ONLY')\nprint('PY_DONE')\n"
		jsCode := "require('fs').writeFileSync('js_artifact.json', JSON.stringify({ok:true})); console.log('JS_DONE');\n"
		_ = os.WriteFile(filepath.Join(scratch, "make_py.py"), []byte(pyCode), 0644)
		_ = os.WriteFile(filepath.Join(scratch, "make_js.js"), []byte(jsCode), 0644)

		// Assistant runtime config has WorkspaceRoot = scratch; omitted cwd must default to scratch, NOT projRoot!
		ctxEng := tfContext.NewEngine(scratch, nil)
		rtCfg := agent.DefaultAgentRuntimeConfig()
		rtCfg.WorkspaceRoot = scratch
		rt := agent.NewAgentRuntimeWithConfig(ctxEng, asstCM, nil, rtCfg, nil)
		_ = rt

		if _, err := asstCM.Execute(context.Background(), "run_command", map[string]any{
			"command":                 "python make_py.py",
			"_scratch_dir":            scratch,
			"_assistant_sandbox_only": true,
		}); err != nil {
			t.Fatalf("assistant python scratch execution failed: %v", err)
		}
		if _, err := asstCM.Execute(context.Background(), "run_command", map[string]any{
			"script_path":             "make_js.js",
			"_scratch_dir":            scratch,
			"_assistant_sandbox_only": true,
		}); err != nil {
			t.Fatalf("assistant node scratch execution failed: %v", err)
		}

		// Artifacts MUST exist in scratch and MUST NOT pollute projRoot!
		if _, err := os.Stat(filepath.Join(scratch, "py_artifact.txt")); err != nil {
			t.Fatalf("expected py_artifact.txt in scratch: %v", err)
		}
		if _, err := os.Stat(filepath.Join(scratch, "js_artifact.json")); err != nil {
			t.Fatalf("expected js_artifact.json in scratch: %v", err)
		}
		if _, err := os.Stat(filepath.Join(projRoot, "py_artifact.txt")); err == nil {
			t.Fatalf("Assistant run_command leaked py_artifact.txt into project root!")
		}
		if _, err := os.Stat(filepath.Join(projRoot, "js_artifact.json")); err == nil {
			t.Fatalf("Assistant run_command leaked js_artifact.json into project root!")
		}
	})

	t.Run("07_ScriptArgsWithSpecialCharacters", func(t *testing.T) {
		echoPy := filepath.Join(ws, "echo_args.py")
		_ = os.WriteFile(echoPy, []byte("import json, sys\nprint(json.dumps(sys.argv[1:], ensure_ascii=False))\n"), 0644)
		wantArgs := []string{"a && b", "x ; y | z", `"double" & 'single' $HOME %PATH%`, "Tiếng Việt 100%"}
		out, err := cm.Execute(context.Background(), "run_command", map[string]any{
			"script_path": echoPy,
			"script_args": wantArgs,
			"cwd":         ws,
		})
		if err != nil {
			t.Fatalf("script_args execution failed: %v", err)
		}
		var gotArgs []string
		if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &gotArgs); err != nil {
			t.Fatalf("unmarshal echoed args (%q): %v", out, err)
		}
		if !slices.Equal(gotArgs, wantArgs) {
			t.Fatalf("script_args mismatch:\ngot:  %#v\nwant: %#v", gotArgs, wantArgs)
		}
	})

	t.Run("08_UTF8AndUTF8BOMScripts", func(t *testing.T) {
		bomPy := filepath.Join(ws, "bom_utf8.py")
		_ = os.WriteFile(bomPy, []byte("\xef\xbb\xbfprint('PY_BOM:Phở Bò Đà Nẵng')\n"), 0644)
		outPy, err := cm.Execute(context.Background(), "run_command", map[string]any{"script_path": bomPy, "cwd": ws})
		if err != nil || !strings.Contains(outPy, "PY_BOM:Phở Bò Đà Nẵng") {
			t.Fatalf("UTF-8 BOM python failed: err=%v out=%q", err, outPy)
		}

		if runtime.GOOS == "windows" {
			noBomPS1 := filepath.Join(ws, "nobom_vn.ps1")
			_ = os.WriteFile(noBomPS1, []byte("param([string]$Name)\nWrite-Output \"PS_NOBOM:Xin chào $Name\"\n"), 0644)
			outPS1, err := cm.Execute(context.Background(), "run_command", map[string]any{
				"script_path": noBomPS1,
				"script_args": []string{"Hà Nội"},
				"cwd":         ws,
			})
			if err != nil || !strings.Contains(outPS1, "PS_NOBOM:Xin chào Hà Nội") {
				t.Fatalf("BOM-less UTF-8 .ps1 failed: err=%v out=%q", err, outPS1)
			}

			bomPS1 := filepath.Join(ws, "bom_vn.ps1")
			_ = os.WriteFile(bomPS1, []byte("\xef\xbb\xbfWrite-Output \"PS_WITH_BOM:Bánh Mì Sài Gòn\"\n"), 0644)
			outPSBom, err := cm.Execute(context.Background(), "run_command", map[string]any{"script_path": bomPS1, "cwd": ws})
			if err != nil || !strings.Contains(outPSBom, "PS_WITH_BOM:Bánh Mì Sài Gòn") {
				t.Fatalf("UTF-8 BOM .ps1 failed: err=%v out=%q", err, outPSBom)
			}
		}
	})

	t.Run("09_CancellationAndTimeoutCleanlyTerminatesAndReleasesLock", func(t *testing.T) {
		ctxTimeout, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		defer cancel()

		var sleepCmd string
		if runtime.GOOS == "windows" {
			sleepCmd = "Start-Sleep -Seconds 10"
		} else {
			sleepCmd = "sleep 10"
		}
		_, err := cm.Execute(ctxTimeout, "run_command", map[string]any{"command": sleepCmd, "cwd": ws})
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected context.DeadlineExceeded, got: %v", err)
		}

		// Workspace execution lock must be cleanly released immediately after cancellation
		outNext, errNext := cm.Execute(context.Background(), "run_command", map[string]any{
			"command": `python -c "print('AFTER_TIMEOUT_OK')"`,
			"cwd":     ws,
		})
		if errNext != nil || !strings.Contains(outNext, "AFTER_TIMEOUT_OK") {
			t.Fatalf("subsequent command after timeout failed: err=%v out=%q", errNext, outNext)
		}
	})

	t.Run("10_FailedCommandAfterCreatingFilePreservesSideEffectEvidence", func(t *testing.T) {
		sideDir := t.TempDir()
		sideCM := capabilities.NewManager()
		fsTools.RegisterFSTools(sideCM, sideDir)
		termTools.RegisterTerminalTools(sideCM, sideDir)

		ctxEng := tfContext.NewEngine(sideDir, nil)
		rtCfg := agent.DefaultAgentRuntimeConfig()
		rtCfg.WorkspaceRoot = sideDir
		rt := agent.NewAgentRuntimeWithConfig(ctxEng, sideCM, nil, rtCfg, nil)
		rt.SetPermissionMode("full")

		// Execute through PreparedOperation with explicit trusted host ActionScope so journaled finishToolIntent + executionAssurance + BuildExecutionReceipt run end-to-end!
		hostCtx := agent.WithActionScope(
			context.Background(),
			agent.NewActionScope("test_host_prepared_op", []agent.EffectKind{agent.EffectRead, agent.EffectSystem, agent.EffectFileWrite}, nil, sideDir),
		)
		op, err := rt.PrepareOperation(hostCtx, "sess_side", agent.ToolCall{
			ID:   "call_side_fail",
			Name: "run_command",
			Arguments: map[string]any{
				"command": `python -c "open('partial_output.txt','wb').write(b'PARTIAL_SIDE_EFFECT'); raise SystemExit(4)"`,
				"cwd":     sideDir,
			},
		}, sideCM)
		if err != nil {
			t.Fatalf("PrepareOperation: %v", err)
		}
		resTC, _, execErr := rt.ExecutePrepared(hostCtx, op)
		if execErr == nil || !resTC.IsError {
			t.Fatalf("expected non-zero command to report error, got execErr=%v isError=%v", execErr, resTC.IsError)
		}
		if strings.Contains(execErr.Error(), "UNKNOWN_OUTCOME") || strings.Contains(resTC.Result, "UNKNOWN_OUTCOME") {
			t.Fatalf("deterministic non-zero exit must NOT be misclassified as UNKNOWN_OUTCOME: %v / %s", execErr, resTC.Result)
		}

		rec := agent.BuildExecutionReceipt(resTC, sideCM)
		if rec.Outcome != capabilities.OutcomeFailed {
			t.Fatalf("expected Receipt.Outcome=OutcomeFailed (never OutcomeNoEffect or OutcomeUnknown), got %q", rec.Outcome)
		}
		if rec.Metadata["has_side_effects"] != "true" {
			t.Fatalf("expected Receipt.Metadata[has_side_effects]=true, got %+v", rec.Metadata)
		}
		wantHash := sha256HexBytes([]byte("PARTIAL_SIDE_EFFECT"))
		foundReadback := false
		for _, ev := range rec.Evidence {
			if ev.Kind == capabilities.EvidenceReadback {
				for _, h := range ev.ArtifactHashes {
					if strings.EqualFold(h, wantHash) {
						foundReadback = true
					}
				}
			}
		}
		if !foundReadback {
			t.Fatalf("expected EvidenceReadback with partial_output.txt SHA-256 %s, got evidence=%+v", wantHash, rec.Evidence)
		}
	})
}

// =============================================================================
// SECTION 5 — BUG-05: ARTIFACT DELIVERY CORRECTNESS (12 MANDATORY REGRESSIONS)
// =============================================================================

func TestPhase2_BUG05_ArtifactDeliveryCorrectness(t *testing.T) {
	t.Run("01_MissingPDFNeverReplacedByOldPDF_AndAmbiguityDetected", func(t *testing.T) {
		ws := t.TempDir()
		scratch := filepath.Join(ws, ".ttgide", "assistant", "workspace")
		_ = os.MkdirAll(filepath.Join(scratch, "subA"), 0755)
		_ = os.MkdirAll(filepath.Join(scratch, "subB"), 0755)

		cm := capabilities.NewManager()
		fsTools.RegisterFSTools(cm, ws)

		// Valid old.pdf exists, user/model requests missing.pdf
		_, _ = cm.Execute(context.Background(), "write_file", map[string]any{"path": filepath.Join(scratch, "old.pdf"), "content": "Old Report"})
		if got, err := artifacts.ResolveArtifactPath(ws, "missing.pdf"); err == nil {
			t.Fatalf("expected FILE_NOT_FOUND for missing.pdf, got %q", got)
		} else if !strings.Contains(err.Error(), "FILE_NOT_FOUND") {
			t.Fatalf("expected FILE_NOT_FOUND error code, got: %v", err)
		}

		// Fuzzy filename must NOT match (my-report.txt vs my_report.txt)
		_ = os.WriteFile(filepath.Join(scratch, "my_report.txt"), []byte("underscore file"), 0644)
		if got, err := artifacts.ResolveArtifactPath(ws, "my-report.txt"); err == nil {
			t.Fatalf("fuzzy filename matched %q instead of returning FILE_NOT_FOUND", got)
		}

		// Ambiguous duplicate bare filename across two subdirectories -> AMBIGUOUS_ARTIFACT_PATH
		_ = os.WriteFile(filepath.Join(scratch, "subA", "dup.txt"), []byte("A"), 0644)
		_ = os.WriteFile(filepath.Join(scratch, "subB", "dup.txt"), []byte("B"), 0644)
		if got, err := artifacts.ResolveArtifactPath(ws, "dup.txt"); err == nil {
			t.Fatalf("expected AMBIGUOUS_ARTIFACT_PATH for dup.txt, got %q", got)
		} else if !strings.Contains(err.Error(), "AMBIGUOUS_ARTIFACT_PATH") {
			t.Fatalf("expected AMBIGUOUS_ARTIFACT_PATH error, got: %v", err)
		}
	})

	t.Run("02_DuplicateAttachmentBasenamesDoNotOverwriteAndKeepDisplayName", func(t *testing.T) {
		root := t.TempDir()
		ws := filepath.Join(root, "ws")
		scratch := filepath.Join(ws, ".ttgide", "assistant", "workspace")
		dirA := filepath.Join(root, "a")
		dirB := filepath.Join(root, "b")
		_ = os.MkdirAll(scratch, 0755)
		_ = os.MkdirAll(dirA, 0755)
		_ = os.MkdirAll(dirB, 0755)

		fA := filepath.Join(dirA, "same.txt")
		fB := filepath.Join(dirB, "same.txt")
		_ = os.WriteFile(fA, []byte("FROM_A"), 0644)
		_ = os.WriteFile(fB, []byte("FROM_B"), 0644)

		staged, meta := artifacts.StageSessionExternalAttachments(ws, scratch, "sess_attach", []string{fA, fB})
		if len(staged) != 2 || staged[0] == staged[1] {
			t.Fatalf("expected 2 distinct staged paths, got %v", staged)
		}
		b0, _ := os.ReadFile(staged[0])
		b1, _ := os.ReadFile(staged[1])
		if string(b0) != "FROM_A" || string(b1) != "FROM_B" {
			t.Fatalf("staged contents overwritten: %q vs %q", string(b0), string(b1))
		}
		if meta[0].DisplayName != "same.txt" || meta[1].DisplayName != "same.txt" || artifacts.AttachmentDisplayName(staged[0]) != "same.txt" {
			t.Fatalf("expected original display name 'same.txt' preserved, got %+v", meta)
		}
	})

	t.Run("03_UnauthorizedExternalAbsolutePathRejected", func(t *testing.T) {
		root := t.TempDir()
		ws := filepath.Join(root, "ws")
		_ = os.MkdirAll(ws, 0755)
		extSecret := filepath.Join(root, "secret.txt")
		_ = os.WriteFile(extSecret, []byte("TOP_SECRET"), 0644)

		if got, err := artifacts.ResolveArtifactPath(ws, extSecret); err == nil {
			t.Fatalf("ResolveArtifactPath accepted unauthorized external path: %q", got)
		}
		if err := artifacts.OpenArtifact(ws, extSecret); err == nil {
			t.Fatalf("OpenArtifact accepted unauthorized external path")
		}
		cm := capabilities.NewManager()
		fsTools.RegisterFSTools(cm, ws)
		if _, err := cm.Execute(context.Background(), "send_file", map[string]any{"path": extSecret}); err == nil {
			t.Fatalf("send_file accepted unauthorized external path")
		}
	})

	t.Run("04_ExplicitlyUserAuthorizedExternalFileWorks", func(t *testing.T) {
		root := t.TempDir()
		ws := filepath.Join(root, "ws")
		scratch := filepath.Join(ws, ".ttgide", "assistant", "workspace")
		_ = os.MkdirAll(scratch, 0755)
		userPicked := filepath.Join(root, "user_picked_notes.txt")
		_ = os.WriteFile(userPicked, []byte("USER_APPROVED_EXTERNAL_DATA"), 0644)

		got, err := artifacts.ResolveAuthorizedArtifactPath(ws, userPicked, []string{userPicked})
		if err != nil {
			t.Fatalf("expected explicitly user-authorized external file to resolve, got err: %v", err)
		}
		data, _ := os.ReadFile(got)
		if string(data) != "USER_APPROVED_EXTERNAL_DATA" {
			t.Fatalf("unexpected content: %q", string(data))
		}

		// Staging user-selected external file makes it safely readable inside Assistant session
		staged, _ := artifacts.StageSessionExternalAttachments(ws, scratch, "sess_u", []string{userPicked})
		if len(staged) != 1 {
			t.Fatalf("expected staged external file, got %v", staged)
		}
		cm := capabilities.NewManager()
		fsTools.RegisterFSTools(cm, ws)
		readOut, err := cm.Execute(context.Background(), "read_file", map[string]any{"path": staged[0]})
		if err != nil || !strings.Contains(readOut, "USER_APPROVED_EXTERNAL_DATA") {
			t.Fatalf("reading staged user external file failed: err=%v out=%q", err, readOut)
		}
	})

	t.Run("05_PathTraversalAndSymlinkJunctionEscapeBlocked", func(t *testing.T) {
		root := t.TempDir()
		ws := filepath.Join(root, "ws")
		scratch := filepath.Join(ws, ".ttgide", "assistant", "workspace")
		outside := filepath.Join(root, "outside")
		_ = os.MkdirAll(scratch, 0755)
		_ = os.MkdirAll(outside, 0755)
		_ = os.WriteFile(filepath.Join(outside, "leak.txt"), []byte("LEAKED"), 0644)

		createDirectoryAlias(t, filepath.Join(scratch, "junction_out"), outside)

		for _, attack := range []string{
			"../outside/leak.txt",
			`..\..\outside\leak.txt`,
			"junction_out/leak.txt",
			filepath.Join(scratch, "junction_out", "leak.txt"),
		} {
			if got, err := artifacts.ResolveArtifactPath(ws, attack); err == nil {
				t.Fatalf("ResolveArtifactPath failed to block %q -> %q", attack, got)
			}
		}

		cm := capabilities.NewManager()
		fsTools.RegisterFSTools(cm, ws)
		if _, err := cm.Execute(context.Background(), "send_file", map[string]any{"path": filepath.Join(scratch, "junction_out", "leak.txt")}); err == nil {
			t.Fatalf("send_file failed to block junction escape")
		}
	})

	t.Run("06_ConcurrentSessionsNeverCrossDeliverArtifacts", func(t *testing.T) {
		root := t.TempDir()
		ws := filepath.Join(root, "ws")
		scratch := filepath.Join(ws, ".ttgide", "assistant", "workspace")
		extDir := filepath.Join(root, "ext")
		_ = os.MkdirAll(scratch, 0755)
		_ = os.MkdirAll(extDir, 0755)

		inA := filepath.Join(extDir, "input_A.txt")
		inB := filepath.Join(extDir, "input_B.txt")
		_ = os.WriteFile(inA, []byte("INPUT_A"), 0644)
		_ = os.WriteFile(inB, []byte("INPUT_B"), 0644)

		cm := capabilities.NewManager()
		fsTools.RegisterFSTools(cm, ws)

		beforeSnap := artifacts.SnapshotWorkspaceFiles(scratch)
		outA := filepath.Join(scratch, "deliverable_A.pdf")
		outB := filepath.Join(scratch, "deliverable_B.xlsx")

		var wg sync.WaitGroup
		var gotA, gotB []string
		wg.Add(2)
		go func() {
			defer wg.Done()
			stagedA, _ := artifacts.StageSessionExternalAttachments(ws, scratch, "session_A", []string{inA})
			_, _ = cm.Execute(context.Background(), "write_file", map[string]any{"path": outA, "content": "Report for Session A"})
			gotA = artifacts.CollectTurnArtifactsForSession(scratch, "session_A", "Xuất deliverable_A.pdf", "Đã tạo deliverable_A.pdf", beforeSnap, nil, []string{outA}, stagedA)
		}()
		go func() {
			defer wg.Done()
			stagedB, _ := artifacts.StageSessionExternalAttachments(ws, scratch, "session_B", []string{inB})
			_, _ = cm.Execute(context.Background(), "write_file", map[string]any{"path": outB, "content": "col1,col2\n1,2\n"})
			gotB = artifacts.CollectTurnArtifactsForSession(scratch, "session_B", "Xuất deliverable_B.xlsx", "Đã tạo deliverable_B.xlsx", beforeSnap, nil, []string{outB}, stagedB)
		}()
		wg.Wait()

		if len(gotA) != 1 || capabilities.CanonicalFileTarget(gotA[0]) != capabilities.CanonicalFileTarget(outA) {
			t.Fatalf("session_A collected wrong artifacts: %v", gotA)
		}
		if len(gotB) != 1 || capabilities.CanonicalFileTarget(gotB[0]) != capabilities.CanonicalFileTarget(outB) {
			t.Fatalf("session_B collected wrong artifacts: %v", gotB)
		}
	})

	t.Run("07_FakePDFDetectedAndRejected", func(t *testing.T) {
		ws := t.TempDir()
		cm := capabilities.NewManager()
		fsTools.RegisterFSTools(cm, ws)

		fakePDF1 := filepath.Join(ws, "plain_text.pdf")
		fakePDF2 := filepath.Join(ws, "truncated_header.pdf")
		_ = os.WriteFile(fakePDF1, []byte("Just plain text pretending to be PDF"), 0644)
		_ = os.WriteFile(fakePDF2, []byte("%PDF-1.4\ntruncated without objects or EOF"), 0644)

		for _, p := range []string{fakePDF1, fakePDF2} {
			if err := artifacts.ValidateArtifactFormat(p); err == nil {
				t.Fatalf("expected ValidateArtifactFormat to reject fake PDF %s", p)
			}
			if _, err := cm.Execute(context.Background(), "send_file", map[string]any{"path": p}); err == nil {
				t.Fatalf("expected send_file to reject fake PDF %s", p)
			}
		}
		// write_file with broken "%PDF-..." prefix must also fail rather than writing a corrupt PDF
		if _, err := cm.Execute(context.Background(), "write_file", map[string]any{
			"path":    filepath.Join(ws, "bad_write.pdf"),
			"content": "%PDF-1.4 corrupt",
		}); err == nil {
			t.Fatalf("expected write_file with corrupt %%PDF- bytes to fail validation")
		}
	})

	t.Run("08_FakeDOCX_XLSX_PPTXDetectedAndRejected", func(t *testing.T) {
		ws := t.TempDir()
		cm := capabilities.NewManager()
		fsTools.RegisterFSTools(cm, ws)

		for _, ext := range []string{".docx", ".xlsx", ".pptx"} {
			plainPath := filepath.Join(ws, "fake_plain"+ext)
			truncZipPath := filepath.Join(ws, "fake_zip_hdr"+ext)
			_ = os.WriteFile(plainPath, []byte("Not an Office Open XML archive"), 0644)
			_ = os.WriteFile(truncZipPath, []byte("PK\x03\x04fake-header-without-central-directory"), 0644)

			if err := artifacts.ValidateArtifactFormat(plainPath); err == nil {
				t.Fatalf("ValidateArtifactFormat accepted plain text %s", ext)
			}
			if err := artifacts.ValidateArtifactFormat(truncZipPath); err == nil {
				t.Fatalf("ValidateArtifactFormat accepted truncated ZIP header %s", ext)
			}
			if _, err := cm.Execute(context.Background(), "send_file", map[string]any{"path": plainPath}); err == nil {
				t.Fatalf("send_file accepted fake %s", ext)
			}
		}

		// Plain text write_file to .pptx must fail (no Office PPTX generator in write_file)
		if _, err := cm.Execute(context.Background(), "write_file", map[string]any{
			"path":    filepath.Join(ws, "plain_slides.pptx"),
			"content": "# Slide 1\nPlain text must not be saved as .pptx",
		}); err == nil {
			t.Fatalf("expected write_file plain text into .pptx to be rejected")
		}
	})

	t.Run("09_ValidFilesDeliveredIntactWithVerifiedHashes", func(t *testing.T) {
		ws := t.TempDir()
		scratch := filepath.Join(ws, ".ttgide", "assistant", "workspace")
		_ = os.MkdirAll(scratch, 0755)
		cm := capabilities.NewManager()
		fsTools.RegisterFSTools(cm, ws)

		_, err := cm.Execute(context.Background(), "write_file", map[string]any{"path": filepath.Join(scratch, "valid.pdf"), "content": "Quarterly Summary"})
		if err != nil {
			t.Fatalf("write valid.pdf: %v", err)
		}
		_, err = cm.Execute(context.Background(), "write_file", map[string]any{"path": filepath.Join(scratch, "valid.docx"), "content": "# Heading\nParagraph"})
		if err != nil {
			t.Fatalf("write valid.docx: %v", err)
		}
		_, err = cm.Execute(context.Background(), "write_file", map[string]any{"path": filepath.Join(scratch, "valid.xlsx"), "content": "item,qty\nA,10\n"})
		if err != nil {
			t.Fatalf("write valid.xlsx: %v", err)
		}
		pptxBytes := buildValidTestPPTXBytes(t, "Phase 2 Verified Deck")
		pptxPath := filepath.Join(scratch, "valid.pptx")
		_ = os.WriteFile(pptxPath, pptxBytes, 0644)

		var pngBuf bytes.Buffer
		chartImg := image.NewNRGBA(image.Rect(0, 0, 8, 8))
		for y := 0; y < 8; y++ {
			for x := 0; x < 8; x++ {
				chartImg.SetNRGBA(x, y, color.NRGBA{R: uint8(x * 28), G: uint8(y * 28), B: 180, A: 255})
			}
		}
		if err := png.Encode(&pngBuf, chartImg); err != nil {
			t.Fatalf("png.Encode chart.png: %v", err)
		}
		pngBytes := pngBuf.Bytes()
		pngPath := filepath.Join(scratch, "chart.png")
		_ = os.WriteFile(pngPath, pngBytes, 0644)

		jsonPath := filepath.Join(scratch, "metrics.json")
		_ = os.WriteFile(jsonPath, []byte(`{"status":"ok","count":3}`), 0644)

		allValid := []string{
			filepath.Join(scratch, "valid.pdf"),
			filepath.Join(scratch, "valid.docx"),
			filepath.Join(scratch, "valid.xlsx"),
			pptxPath,
			pngPath,
			jsonPath,
		}
		wantHashes := map[string]string{}
		for _, p := range allValid {
			if err := artifacts.ValidateArtifactFormat(p); err != nil {
				t.Fatalf("valid deliverable %s rejected: %v", p, err)
			}
			b, _ := os.ReadFile(p)
			wantHashes[capabilities.CanonicalFileTarget(p)] = sha256HexBytes(b)
		}

		collected := artifacts.CollectTurnArtifactsForSession(scratch, "sess_ok", "Xuất bộ báo cáo", "Đã hoàn tất", nil, allValid, nil, nil)
		if len(collected) != len(allValid) {
			t.Fatalf("expected %d valid deliverables, got %d: %v", len(allValid), len(collected), collected)
		}
		for _, p := range collected {
			b, _ := os.ReadFile(p)
			if sha256HexBytes(b) != wantHashes[capabilities.CanonicalFileTarget(p)] {
				t.Fatalf("delivered file %s hash changed", p)
			}
		}
	})

	t.Run("10_SubdirectoryArtifactsHandledProperly", func(t *testing.T) {
		ws := t.TempDir()
		scratch := filepath.Join(ws, ".ttgide", "assistant", "workspace")
		subDir := filepath.Join(scratch, "exports", "2026_q1")
		_ = os.MkdirAll(subDir, 0755)
		before := artifacts.SnapshotWorkspaceFiles(scratch)

		cm := capabilities.NewManager()
		fsTools.RegisterFSTools(cm, ws)
		subPDF := filepath.Join(subDir, "nested_report.pdf")
		if _, err := cm.Execute(context.Background(), "write_file", map[string]any{"path": subPDF, "content": "Nested Deliverable"}); err != nil {
			t.Fatalf("write nested_report.pdf: %v", err)
		}

		resolved, err := artifacts.ResolveArtifactPath(ws, "exports/2026_q1/nested_report.pdf")
		if err != nil || capabilities.CanonicalFileTarget(resolved) != capabilities.CanonicalFileTarget(subPDF) {
			t.Fatalf("ResolveArtifactPath failed on subdirectory artifact: err=%v resolved=%q", err, resolved)
		}
		subHash, hErr := capabilities.FileVersion(subPDF)
		if hErr != nil || subHash == "" {
			t.Fatalf("FileVersion(nested_report.pdf): %v", hErr)
		}
		_ = before
		claims := []artifacts.VerifiedArtifactClaim{{
			SessionID:       "sess_subdir_10",
			RootTaskID:      "sess_subdir_10",
			OperationID:     "op_subdir_10",
			ToolID:          "write_file",
			CanonicalTarget: subPDF,
			ExpectedSHA256:  subHash,
			ExplicitSend:    true,
		}}
		collected, cErr := artifacts.CollectVerifiedTurnArtifactsForSession(scratch, "sess_subdir_10", "Xuất exports/2026_q1/nested_report.pdf", "Đã tạo nested_report.pdf", claims, nil)
		if cErr != nil || len(collected) != 1 {
			t.Fatalf("CollectVerifiedTurnArtifactsForSession missed subdirectory artifact: err=%v collected=%v", cErr, collected)
		}
	})

	t.Run("11_AttachmentStagingNeverOverwritesOlderSnapshot", func(t *testing.T) {
		root := t.TempDir()
		ws := filepath.Join(root, "ws")
		scratch := filepath.Join(ws, ".ttgide", "assistant", "workspace")
		_ = os.MkdirAll(scratch, 0755)

		extCSV := filepath.Join(root, "feed.csv")
		_ = os.WriteFile(extCSV, []byte("id,val\n1,100\n"), 0644)
		staged1, _ := artifacts.StageSessionExternalAttachments(ws, scratch, "sess_hist", []string{extCSV})
		if len(staged1) != 1 {
			t.Fatalf("stage 1 failed: %v", staged1)
		}

		// User updates external file and attaches again in a later turn
		_ = os.WriteFile(extCSV, []byte("id,val\n1,999\n2,500\n"), 0644)
		staged2, _ := artifacts.StageSessionExternalAttachments(ws, scratch, "sess_hist", []string{extCSV})
		if len(staged2) != 1 || staged2[0] == staged1[0] {
			t.Fatalf("expected distinct staged snapshot path after source edit, got %v vs %v", staged1, staged2)
		}
		b1, _ := os.ReadFile(staged1[0])
		b2, _ := os.ReadFile(staged2[0])
		if string(b1) != "id,val\n1,100\n" || string(b2) != "id,val\n1,999\n2,500\n" {
			t.Fatalf("historical staged attachment was overwritten: b1=%q b2=%q", string(b1), string(b2))
		}
	})

	t.Run("12_StandaloneGreetingNeverAttachesPreviousTaskDocuments", func(t *testing.T) {
		ws := t.TempDir()
		scratch := filepath.Join(ws, ".ttgide", "assistant", "workspace")
		_ = os.MkdirAll(scratch, 0755)
		cm := capabilities.NewManager()
		fsTools.RegisterFSTools(cm, ws)

		prevDoc := filepath.Join(scratch, "previous_task_report.pdf")
		_, _ = cm.Execute(context.Background(), "write_file", map[string]any{"path": prevDoc, "content": "Old Task Output"})

		// Even with an empty `before` map, a standalone greeting must attach ZERO files!
		got1 := artifacts.CollectTurnArtifacts(scratch, "Xin chào bạn!", "Chào bạn! Tôi có thể giúp gì cho bạn hôm nay?", map[string]int64{}, nil)
		if len(got1) != 0 {
			t.Fatalf("greeting turn leaked previous task artifact via CollectTurnArtifacts: %v", got1)
		}
		got2 := artifacts.CollectTurnArtifactsForSession(scratch, "sess_greet", "Xin chào!", "Chào bạn!", artifacts.SnapshotWorkspaceFiles(scratch), nil, nil, nil)
		if len(got2) != 0 {
			t.Fatalf("greeting turn leaked previous task artifact via CollectTurnArtifactsForSession: %v", got2)
		}
	})
}
