package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"ttgide/internal/agent"
	"ttgide/internal/capabilities"
	fsTools "ttgide/internal/capabilities/tools/fs"
	termTools "ttgide/internal/capabilities/tools/terminal"
	tfContext "ttgide/internal/context"
)

// Exact verbatim SSE wire responses captured during Phase 09A live run on gemini-3.5-flash-lite
// (req_05_A3.json .. req_08_A3.json), plus a clearly labeled local Turn 5 replay fixture.
const (
	phase9ACapturedA3Turn1SSE = "data: {\"choices\":[{\"delta\":{\"content\":\"<turn\",\"role\":\"assistant\"},\"index\":0}],\"created\":1795831011,\"id\":\"4zQKa7a7DLS4694Po66X6AM\",\"model\":\"gemini-3.5-flash-lite\",\"object\":\"chat.completion.chunk\",\"usage\":{\"completion_tokens\":2,\"prompt_tokens\":2772,\"total_tokens\":2774}}\n\n" +
		"data: {\"choices\":[{\"delta\":{\"content\":\"_contract>{\\\"expectation\\\":\\\"state_change\\\",\\\"capabilities\\\":[\\\"project_read\\\",\\\"project_write\",\"role\":\"assistant\"},\"index\":0}],\"created\":1795831011,\"id\":\"4zQKa7a7DLS4694Po66X6AM\",\"model\":\"gemini-3.5-flash-lite\",\"object\":\"chat.completion.chunk\",\"usage\":{\"completion_tokens\":21,\"prompt_tokens\":2772,\"total_tokens\":2793}}\n\n" +
		"data: {\"choices\":[{\"delta\":{\"content\":\"\\\",\\\"command_exec\\\"],\\\"target_files\\\":[\\\"tier.go\\\",\\\"tier_test.go\\\"],\\\"expected_deliverables\\\":\",\"role\":\"assistant\"},\"index\":0}],\"created\":1795831011,\"id\":\"4zQKa7a7DLS4694Po66X6AM\",\"model\":\"gemini-3.5-flash-lite\",\"object\":\"chat.completion.chunk\",\"usage\":{\"completion_tokens\":45,\"prompt_tokens\":2772,\"total_tokens\":2817}}\n\n" +
		"data: {\"choices\":[{\"delta\":{\"content\":\"[]}</turn_contract>\\n\\n!call read_file {\\\"path\\\":\\\"tier.go\\\"}\\n!call read_file\",\"role\":\"assistant\"},\"index\":0}],\"created\":1795831011,\"id\":\"4zQKa7a7DLS4694Po66X6AM\",\"model\":\"gemini-3.5-flash-lite\",\"object\":\"chat.completion.chunk\",\"usage\":{\"completion_tokens\":70,\"prompt_tokens\":2772,\"total_tokens\":2842}}\n\n" +
		"data: {\"choices\":[{\"delta\":{\"content\":\" {\\\"path\\\":\\\"tier_test.go\\\"}\",\"role\":\"assistant\"},\"index\":0}],\"created\":1795831011,\"id\":\"4zQKa7a7DLS4694Po66X6AM\",\"model\":\"gemini-3.5-flash-lite\",\"object\":\"chat.completion.chunk\",\"usage\":{\"completion_tokens\":79,\"prompt_tokens\":2772,\"total_tokens\":2851}}\n\n" +
		"data: {\"choices\":[{\"delta\":{\"role\":\"assistant\"},\"finish_reason\":\"stop\",\"index\":0}],\"created\":1795831011,\"id\":\"4zQKa7a7DLS4694Po66X6AM\",\"model\":\"gemini-3.5-flash-lite\",\"object\":\"chat.completion.chunk\",\"usage\":{\"completion_tokens\":79,\"prompt_tokens\":2772,\"total_tokens\":2851}}\n\n" +
		"data: [DONE]\n\n"

	phase9ACapturedA3Turn2MixedSSE = "data: {\"choices\":[{\"delta\":{\"content\":\"<turn\",\"role\":\"assistant\"},\"index\":0}],\"created\":1795831012,\"id\":\"5DQKa5eZCIyAz7sP4piF8A4\",\"model\":\"gemini-3.5-flash-lite\",\"object\":\"chat.completion.chunk\",\"usage\":{\"completion_tokens\":2,\"prompt_tokens\":3476,\"total_tokens\":3478}}\n\n" +
		"data: {\"choices\":[{\"delta\":{\"content\":\"_contract>{\\\"expectation\\\":\\\"state_change\\\",\\\"capabilities\\\":[\\\"project_read\\\",\\\"project_write\",\"role\":\"assistant\"},\"index\":0}],\"created\":1795831012,\"id\":\"5DQKa5eZCIyAz7sP4piF8A4\",\"model\":\"gemini-3.5-flash-lite\",\"object\":\"chat.completion.chunk\",\"usage\":{\"completion_tokens\":21,\"prompt_tokens\":3476,\"total_tokens\":3497}}\n\n" +
		"data: {\"choices\":[{\"delta\":{\"content\":\"\\\",\\\"command_exec\\\"],\\\"target_files\\\":[\\\"tier.go\\\"],\\\"expected_deliverables\\\":[]}</turn_contract>\",\"role\":\"assistant\"},\"index\":0}],\"created\":1795831012,\"id\":\"5DQKa5eZCIyAz7sP4piF8A4\",\"model\":\"gemini-3.5-flash-lite\",\"object\":\"chat.completion.chunk\",\"usage\":{\"completion_tokens\":45,\"prompt_tokens\":3476,\"total_tokens\":3521}}\n\n" +
		"data: {\"choices\":[{\"delta\":{\"content\":\"\\n!patch tier.go @L1..L8#2735a7b5be8408\",\"role\":\"assistant\"},\"index\":0}],\"created\":1795831012,\"id\":\"5DQKa5eZCIyAz7sP4piF8A4\",\"model\":\"gemini-3.5-flash-lite\",\"object\":\"chat.completion.chunk\",\"usage\":{\"completion_tokens\":71,\"prompt_tokens\":3476,\"total_tokens\":3547}}\n\n" +
		"data: {\"choices\":[{\"delta\":{\"content\":\"aed604150fcc13654c09c19fe1c\",\"role\":\"assistant\"},\"index\":0}],\"created\":1795831012,\"id\":\"5DQKa5eZCIyAz7sP4piF8A4\",\"model\":\"gemini-3.5-flash-lite\",\"object\":\"chat.completion.chunk\",\"usage\":{\"completion_tokens\":95,\"prompt_tokens\":3476,\"total_tokens\":3571}}\n\n" +
		"data: {\"choices\":[{\"delta\":{\"content\":\"2ea115a32a901d2d30e43af encoding=json\",\"role\":\"assistant\"},\"index\":0}],\"created\":1795831013,\"id\":\"5DQKa5eZCIyAz7sP4piF8A4\",\"model\":\"gemini-3.5-flash-lite\",\"object\":\"chat.completion.chunk\",\"usage\":{\"completion_tokens\":119,\"prompt_tokens\":3476,\"total_tokens\":3595}}\n\n" +
		"data: {\"choices\":[{\"delta\":{\"content\":\"\\n<<<ERTB_PATCH\\n\\\"package tiercalc\\\\n\\\\n// ApplyTierDiscount applies a percentage discount (0..\",\"role\":\"assistant\"},\"index\":0}],\"created\":1795831013,\"id\":\"5DQKa5eZCIyAz7sP4piF8A4\",\"model\":\"gemini-3.5-flash-lite\",\"object\":\"chat.completion.chunk\",\"usage\":{\"completion_tokens\":145,\"prompt_tokens\":3476,\"total_tokens\":3621}}\n\n" +
		"data: {\"choices\":[{\"delta\":{\"content\":\"100) to amount.\\\\n// If percent < 0 or percent > 100, return amount\",\"role\":\"assistant\"},\"index\":0}],\"created\":1795831013,\"id\":\"5DQKa5eZCIyAz7sP4piF8A4\",\"model\":\"gemini-3.5-flash-lite\",\"object\":\"chat.completion.chunk\",\"usage\":{\"completion_tokens\":169,\"prompt_tokens\":3476,\"total_tokens\":3645}}\n\n" +
		"data: {\"choices\":[{\"delta\":{\"content\":\" unchanged.\\\\nfunc ApplyTierDiscount(amount int, percent int) int {\\\\n\\\\tif percent < 0 ||\",\"role\":\"assistant\"},\"index\":0}],\"created\":1795831013,\"id\":\"5DQKa5eZCIyAz7sP4piF8A4\",\"model\":\"gemini-3.5-flash-lite\",\"object\":\"chat.completion.chunk\",\"usage\":{\"completion_tokens\":193,\"prompt_tokens\":3476,\"total_tokens\":3669}}\n\n" +
		"data: {\"choices\":[{\"delta\":{\"content\":\" percent > 100 {\\\\n\\\\t\\\\treturn amount\\\\n\\\\t}\\\\n\\\\treturn amount - (amount\",\"role\":\"assistant\"},\"index\":0}],\"created\":1795831013,\"id\":\"5DQKa5eZCIyAz7sP4piF8A4\",\"model\":\"gemini-3.5-flash-lite\",\"object\":\"chat.completion.chunk\",\"usage\":{\"completion_tokens\":220,\"prompt_tokens\":3476,\"total_tokens\":3696}}\n\n" +
		"data: {\"choices\":[{\"delta\":{\"content\":\"*percent)/100\\\\n}\\\\n\\\"\\n>>>ERTB_PATCH\\n!call run_command {\\\"command\",\"role\":\"assistant\"},\"index\":0}],\"created\":1795831013,\"id\":\"5DQKa5eZCIyAz7sP4piF8A4\",\"model\":\"gemini-3.5-flash-lite\",\"object\":\"chat.completion.chunk\",\"usage\":{\"completion_tokens\":245,\"prompt_tokens\":3476,\"total_tokens\":3721}}\n\n" +
		"data: {\"choices\":[{\"delta\":{\"content\":\"\\\":\\\"go test ./...\\\"}\",\"role\":\"assistant\"},\"index\":0}],\"created\":1795831013,\"id\":\"5DQKa5eZCIyAz7sP4piF8A4\",\"model\":\"gemini-3.5-flash-lite\",\"object\":\"chat.completion.chunk\",\"usage\":{\"completion_tokens\":251,\"prompt_tokens\":3476,\"total_tokens\":3727}}\n\n" +
		"data: {\"choices\":[{\"delta\":{\"role\":\"assistant\"},\"finish_reason\":\"stop\",\"index\":0}],\"created\":1795831013,\"id\":\"5DQKa5eZCIyAz7sP4piF8A4\",\"model\":\"gemini-3.5-flash-lite\",\"object\":\"chat.completion.chunk\",\"usage\":{\"completion_tokens\":251,\"prompt_tokens\":3476,\"total_tokens\":3727}}\n\n" +
		"data: [DONE]\n\n"

	phase9ACapturedA3Turn3PatchSSE = "data: {\"choices\":[{\"delta\":{\"content\":\"<turn\",\"role\":\"assistant\"},\"index\":0}],\"created\":1795831014,\"id\":\"5TQKa-b4M6_N4t4P3OuegAk\",\"model\":\"gemini-3.5-flash-lite\",\"object\":\"chat.completion.chunk\",\"usage\":{\"completion_tokens\":2,\"prompt_tokens\":3752,\"total_tokens\":3754}}\n\n" +
		"data: {\"choices\":[{\"delta\":{\"content\":\"_contract>{\\\"expectation\\\":\\\"state_change\\\",\\\"capabilities\\\":[\\\"project_read\\\",\\\"project_write\",\"role\":\"assistant\"},\"index\":0}],\"created\":1795831014,\"id\":\"5TQKa-b4M6_N4t4P3OuegAk\",\"model\":\"gemini-3.5-flash-lite\",\"object\":\"chat.completion.chunk\",\"usage\":{\"completion_tokens\":21,\"prompt_tokens\":3752,\"total_tokens\":3773}}\n\n" +
		"data: {\"choices\":[{\"delta\":{\"content\":\"\\\",\\\"command_exec\\\"],\\\"target_files\\\":[\\\"tier.go\\\"],\\\"expected_deliverables\\\":[]}</turn_contract>\\n\",\"role\":\"assistant\"},\"index\":0}],\"created\":1795831014,\"id\":\"5TQKa-b4M6_N4t4P3OuegAk\",\"model\":\"gemini-3.5-flash-lite\",\"object\":\"chat.completion.chunk\",\"usage\":{\"completion_tokens\":46,\"prompt_tokens\":3752,\"total_tokens\":3798}}\n\n" +
		"data: {\"choices\":[{\"delta\":{\"content\":\"!patch tier.go @L1..L8#2735a7b5be840\",\"role\":\"assistant\"},\"index\":0}],\"created\":1795831014,\"id\":\"5TQKa-b4M6_N4t4P3OuegAk\",\"model\":\"gemini-3.5-flash-lite\",\"object\":\"chat.completion.chunk\",\"usage\":{\"completion_tokens\":70,\"prompt_tokens\":3752,\"total_tokens\":3822}}\n\n" +
		"data: {\"choices\":[{\"delta\":{\"content\":\"8aed604150fcc13654c09c19fe1\",\"role\":\"assistant\"},\"index\":0}],\"created\":1795831014,\"id\":\"5TQKa-b4M6_N4t4P3OuegAk\",\"model\":\"gemini-3.5-flash-lite\",\"object\":\"chat.completion.chunk\",\"usage\":{\"completion_tokens\":94,\"prompt_tokens\":3752,\"total_tokens\":3846}}\n\n" +
		"data: {\"choices\":[{\"delta\":{\"content\":\"c2ea115a32a901d2d30e43af encoding=json\\n<<<ERTB\",\"role\":\"assistant\"},\"index\":0}],\"created\":1795831014,\"id\":\"5TQKa-b4M6_N4t4P3OuegAk\",\"model\":\"gemini-3.5-flash-lite\",\"object\":\"chat.completion.chunk\",\"usage\":{\"completion_tokens\":123,\"prompt_tokens\":3752,\"total_tokens\":3875}}\n\n" +
		"data: {\"choices\":[{\"delta\":{\"content\":\"_PATCH\\n\\\"package tiercalc\\\\n\\\\n// ApplyTierDiscount applies a percentage discount (0..10\",\"role\":\"assistant\"},\"index\":0}],\"created\":1795831014,\"id\":\"5TQKa-b4M6_N4t4P3OuegAk\",\"model\":\"gemini-3.5-flash-lite\",\"object\":\"chat.completion.chunk\",\"usage\":{\"completion_tokens\":147,\"prompt_tokens\":3752,\"total_tokens\":3899}}\n\n" +
		"data: {\"choices\":[{\"delta\":{\"content\":\"0) to amount.\\\\n// If percent < 0 or percent > 100, return amount unchanged.\\\\nfunc ApplyTierDiscount\",\"role\":\"assistant\"},\"index\":0}],\"created\":1795831014,\"id\":\"5TQKa-b4M6_N4t4P3OuegAk\",\"model\":\"gemini-3.5-flash-lite\",\"object\":\"chat.completion.chunk\",\"usage\":{\"completion_tokens\":176,\"prompt_tokens\":3752,\"total_tokens\":3928}}\n\n" +
		"data: {\"choices\":[{\"delta\":{\"content\":\"(amount int, percent int) int {\\\\n\\\\tif percent < 0 || percent > 100 {\\\\n\\\\t\\\\t\",\"role\":\"assistant\"},\"index\":0}],\"created\":1795831014,\"id\":\"5TQKa-b4M6_N4t4P3OuegAk\",\"model\":\"gemini-3.5-flash-lite\",\"object\":\"chat.completion.chunk\",\"usage\":{\"completion_tokens\":205,\"prompt_tokens\":3752,\"total_tokens\":3957}}\n\n" +
		"data: {\"choices\":[{\"delta\":{\"content\":\"return amount\\\\n\\\\t}\\\\n\\\\treturn amount - (amount*percent)/100\\\\n}\\\\\",\"role\":\"assistant\"},\"index\":0}],\"created\":1795831014,\"id\":\"5TQKa-b4M6_N4t4P3OuegAk\",\"model\":\"gemini-3.5-flash-lite\",\"object\":\"chat.completion.chunk\",\"usage\":{\"completion_tokens\":229,\"prompt_tokens\":3752,\"total_tokens\":3981}}\n\n" +
		"data: {\"choices\":[{\"delta\":{\"content\":\"n\\\"\\n>>>ERTB_PATCH\",\"role\":\"assistant\"},\"index\":0}],\"created\":1795831014,\"id\":\"5TQKa-b4M6_N4t4P3OuegAk\",\"model\":\"gemini-3.5-flash-lite\",\"object\":\"chat.completion.chunk\",\"usage\":{\"completion_tokens\":237,\"prompt_tokens\":3752,\"total_tokens\":3989}}\n\n" +
		"data: {\"choices\":[{\"delta\":{\"role\":\"assistant\"},\"finish_reason\":\"stop\",\"index\":0}],\"created\":1795831014,\"id\":\"5TQKa-b4M6_N4t4P3OuegAk\",\"model\":\"gemini-3.5-flash-lite\",\"object\":\"chat.completion.chunk\",\"usage\":{\"completion_tokens\":237,\"prompt_tokens\":3752,\"total_tokens\":3989}}\n\n" +
		"data: [DONE]\n\n"

	phase9ACapturedA3Turn4GoTestSSE = "data: {\"choices\":[{\"delta\":{\"content\":\"!call\",\"role\":\"assistant\"},\"index\":0}],\"created\":1795831016,\"id\":\"5zQKa9eMOrGW3LUPn-qvoQw\",\"model\":\"gemini-3.5-flash-lite\",\"object\":\"chat.completion.chunk\",\"usage\":{\"completion_tokens\":2,\"prompt_tokens\":3989,\"total_tokens\":3991}}\n\n" +
		"data: {\"choices\":[{\"delta\":{\"content\":\" run_command {\\\"command\\\":\\\"go test ./...\\\"}\",\"role\":\"assistant\"},\"index\":0}],\"created\":1795831016,\"id\":\"5zQKa9eMOrGW3LUPn-qvoQw\",\"model\":\"gemini-3.5-flash-lite\",\"object\":\"chat.completion.chunk\",\"usage\":{\"completion_tokens\":13,\"prompt_tokens\":3989,\"total_tokens\":4002}}\n\n" +
		"data: {\"choices\":[{\"delta\":{\"role\":\"assistant\"},\"finish_reason\":\"stop\",\"index\":0}],\"created\":1795831016,\"id\":\"5zQKa9eMOrGW3LUPn-qvoQw\",\"model\":\"gemini-3.5-flash-lite\",\"object\":\"chat.completion.chunk\",\"usage\":{\"completion_tokens\":13,\"prompt_tokens\":3989,\"total_tokens\":4002}}\n\n" +
		"data: [DONE]\n\n"

	// Explicitly labeled local synthetic fixture for Turn 5 (NOT live model output).
	phase9AReplayTurn5FixtureSSE = "data: {\"choices\":[{\"delta\":{\"content\":\"[REPLAY_FIXTURE_FINAL_RESPONSE] Đã sửa hàm `ApplyTierDiscount` trong `tier.go` để kiểm tra biên `percent < 0 || percent > 100` và tính chiết khấu theo tỷ lệ phần trăm `amount - (amount*percent)/100` (giữ nguyên `tier_test.go`), xác minh `go test ./...` PASS.\",\"role\":\"assistant\"},\"index\":0}],\"created\":1795831020,\"id\":\"replay_fixture_turn5\",\"model\":\"gemini-3.5-flash-lite\",\"object\":\"chat.completion.chunk\",\"usage\":{\"completion_tokens\":62,\"prompt_tokens\":4090,\"total_tokens\":4152}}\n\n" +
		"data: {\"choices\":[{\"delta\":{\"role\":\"assistant\"},\"finish_reason\":\"stop\",\"index\":0}],\"created\":1795831020,\"id\":\"replay_fixture_turn5\",\"model\":\"gemini-3.5-flash-lite\",\"object\":\"chat.completion.chunk\",\"usage\":{\"completion_tokens\":62,\"prompt_tokens\":4090,\"total_tokens\":4152}}\n\n" +
		"data: [DONE]\n\n"
)

// =============================================================================
// TASK 1 & TASK 2 REGRESSIONS: Command Evidence, Execution Boundary & Snapshot Coverage
// =============================================================================
func TestPhase09A_Recovery_Task2_CommandEvidenceCorrectness(t *testing.T) {
	t.Run("01_InlinePythonExternalWrite_WorkspaceComplete_RemainsUnknownOutcome", func(t *testing.T) {
		ws := t.TempDir()
		outsideDir := t.TempDir()
		escapedFile := filepath.Join(outsideDir, "escaped_outside_workspace.txt")
		_ = os.WriteFile(filepath.Join(ws, "main.go"), []byte("package main\n"), 0644)

		cm := capabilities.NewManager()
		fsTools.RegisterFSTools(cm, ws)
		termTools.RegisterTerminalTools(cm, ws)
		ce := tfContext.NewEngine(ws, nil)
		cfg := agent.DefaultAgentRuntimeConfig()
		cfg.WorkspaceRoot = ws
		cfg.SessionDir = filepath.Join(ws, ".ttgide", "sessions")
		rt := agent.NewAgentRuntimeWithConfig(ce, cm, nil, cfg, nil)
		rt.SetPermissionMode("full")

		scope := agent.NewActionScope("test_inline_py_ext", []agent.EffectKind{agent.EffectRead, agent.EffectFileWrite, agent.EffectSystem}, nil, ws)
		scope.SessionID = "sess_inline_py_ext"
		ctx := agent.WithActionScope(context.Background(), scope)

		pyCmd := `python -c "open(r'` + escapedFile + `','w').write('OUTSIDE_SIDE_EFFECT\n')"`
		op, err := rt.PrepareOperation(ctx, "sess_inline_py_ext", agent.ToolCall{
			ID:        "c_inline_py",
			Name:      "run_command",
			Arguments: map[string]any{"command": pyCmd, "cwd": ws},
		}, cm)
		if err != nil {
			t.Fatalf("PrepareOperation: %v", err)
		}
		resTC, _, _ := rt.ExecutePrepared(ctx, op)
		if resTC.Receipt == nil {
			t.Fatal("expected non-nil receipt")
		}
		// Confirm the inline Python script really mutated host state outside ws while ws snapshot stayed COMPLETE with 0 diffs!
		extBytes, extErr := os.ReadFile(escapedFile)
		if extErr != nil || !strings.Contains(string(extBytes), "OUTSIDE_SIDE_EFFECT") {
			t.Fatalf("expected inline python reproducer to write outside workspace: err=%v got=%q", extErr, string(extBytes))
		}

		rec := *resTC.Receipt
		if rec.Outcome != capabilities.OutcomeUnknown || rec.Verified {
			t.Fatalf("CRITICAL FALSE ASSURANCE: inline Python script with COMPLETE workspace snapshot was marked Outcome=%q Verified=%v (want OutcomeUnknown & Verified=false), meta=%+v",
				rec.Outcome, rec.Verified, rec.Metadata)
		}
		if rec.Metadata["process_execution_verified"] != "true" ||
			rec.Metadata["workspace_changes_reconciled"] != "true" ||
			rec.Metadata["execution_boundary_verified"] != "false" ||
			rec.Metadata["external_side_effects"] != "unknown" {
			t.Fatalf("expected orthogonal 5-dimension metadata (proc=true, ws=true, boundary=false, ext=unknown), got %+v", rec.Metadata)
		}

		contract := agent.CompletionContract{
			Outcome:        "Verify workspace",
			RequiresAction: true,
			GateCommand:    pyCmd,
		}
		verdict := agent.EvaluateCompletionVerdict(contract, scope, []agent.ExecutionReceipt{rec}, "Verified")
		if verdict.Accepted || !verdict.UnknownOutcome || !verdict.ProcessExecutionVerified ||
			!verdict.WorkspaceChangesReconciled || verdict.ExecutionBoundaryVerified ||
			!verdict.ExternalSideEffectsUnknown || verdict.MandatoryTestOraclePassed {
			t.Fatalf("unexpected CompletionVerdict for unconstrained inline script: %+v", verdict)
		}
	})

	t.Run("02_InlinePythonWritingWorkspaceFileWithoutBoundary_StillUnknownOutcome", func(t *testing.T) {
		ws := t.TempDir()
		cm := capabilities.NewManager()
		fsTools.RegisterFSTools(cm, ws)
		termTools.RegisterTerminalTools(cm, ws)
		ce := tfContext.NewEngine(ws, nil)
		cfg := agent.DefaultAgentRuntimeConfig()
		cfg.WorkspaceRoot = ws
		cfg.SessionDir = filepath.Join(ws, ".ttgide", "sessions")
		rt := agent.NewAgentRuntimeWithConfig(ce, cm, nil, cfg, nil)
		rt.SetPermissionMode("full")

		scope := agent.NewActionScope("test_cmd_unbounded_write", []agent.EffectKind{agent.EffectRead, agent.EffectFileWrite, agent.EffectSystem}, []string{"generated.txt"}, ws)
		scope.SessionID = "sess_cmd_unbounded_write"
		ctx := agent.WithActionScope(context.Background(), scope)

		op, err := rt.PrepareOperation(ctx, "sess_cmd_unbounded_write", agent.ToolCall{
			ID:   "c_gen",
			Name: "run_command",
			Arguments: map[string]any{
				"command": `python -c "open('generated.txt','wb').write(b'IN_WS_OUTPUT\n')"`,
				"cwd":     ws,
			},
		}, cm)
		if err != nil {
			t.Fatalf("PrepareOperation: %v", err)
		}
		resTC, _, _ := rt.ExecutePrepared(ctx, op)
		if resTC.Receipt == nil {
			t.Fatal("expected receipt")
		}
		rec := *resTC.Receipt
		if rec.Outcome != capabilities.OutcomeUnknown || rec.Verified {
			t.Fatalf("expected unconstrained python script writing in-workspace file to keep OutcomeUnknown (external effects unknown), got %+v", rec)
		}
		wantSHA := sha256FileHex(filepath.Join(ws, "generated.txt"))
		if !strings.Contains(rec.Metadata["side_effect_files"], wantSHA) {
			t.Fatalf("expected in-workspace side_effect_files SHA-256 %s preserved for audit, got %+v", wantSHA, rec.Metadata)
		}
	})

	t.Run("03_SnapshotExcludedPaths_DistAndGit_WorkspaceChangesUnreconciled", func(t *testing.T) {
		ws := t.TempDir()
		_ = os.WriteFile(filepath.Join(ws, "go.mod"), []byte("module example.com/excltest\n\ngo 1.22\n"), 0644)
		_ = os.WriteFile(filepath.Join(ws, "add.go"), []byte("package excltest\n\nfunc Add(a, b int) int { return a + b }\n"), 0644)
		_ = os.WriteFile(filepath.Join(ws, "add_test.go"), []byte("package excltest\n\nimport \"testing\"\n\nfunc TestAdd(t *testing.T) {\n\tif Add(1, 2) != 3 { t.Fatal(\"bad\") }\n}\n"), 0644)
		// Create snapshot-excluded directory `dist/` inside workspace!
		_ = os.MkdirAll(filepath.Join(ws, "dist"), 0755)
		_ = os.WriteFile(filepath.Join(ws, "dist", "bundle.js"), []byte("console.log(1)\n"), 0644)

		cm := capabilities.NewManager()
		fsTools.RegisterFSTools(cm, ws)
		termTools.RegisterTerminalTools(cm, ws)
		ce := tfContext.NewEngine(ws, nil)
		cfg := agent.DefaultAgentRuntimeConfig()
		cfg.WorkspaceRoot = ws
		cfg.SessionDir = filepath.Join(ws, ".ttgide", "sessions")
		rt := agent.NewAgentRuntimeWithConfig(ce, cm, nil, cfg, nil)
		rt.SetPermissionMode("full")

		scope := agent.NewActionScope("test_excl", []agent.EffectKind{agent.EffectRead, agent.EffectFileWrite, agent.EffectSystem}, nil, ws)
		scope.SessionID = "sess_excl"
		ctx := agent.WithActionScope(context.Background(), scope)

		op, err := rt.PrepareOperation(ctx, "sess_excl", agent.ToolCall{
			ID:        "c_excl",
			Name:      "run_command",
			Arguments: map[string]any{"command": "go test ./...", "cwd": ws},
		}, cm)
		if err != nil {
			t.Fatalf("PrepareOperation: %v", err)
		}
		resTC, _, _ := rt.ExecutePrepared(ctx, op)
		rec := *resTC.Receipt
		if rec.Outcome != capabilities.OutcomeUnknown || rec.Verified {
			t.Fatalf("expected snapshot-excluded `dist/` path to yield OutcomeUnknown & Verified=false, got %+v", rec)
		}
		if rec.Metadata["workspace_changes_reconciled"] != "false" || !strings.Contains(rec.Metadata["snapshot_excluded_paths"], "dist") {
			t.Fatalf("expected workspace_changes_reconciled=false and snapshot_excluded_paths containing dist, got %+v", rec.Metadata)
		}
	})

	t.Run("04_MissingOrIncompleteSnapshotCoverage_KeepUnknownOutcomeAndRefusePass", func(t *testing.T) {
		ws := t.TempDir()
		_ = os.WriteFile(filepath.Join(ws, "main.go"), []byte("package main\n"), 0644)
		// Create >2 MiB file so WorkspaceSnapshot coverage degrades to INCOMPLETE!
		oversize := bytes.Repeat([]byte("A"), (2<<20)+1024)
		_ = os.WriteFile(filepath.Join(ws, "oversize.bin"), oversize, 0644)

		cm := capabilities.NewManager()
		fsTools.RegisterFSTools(cm, ws)
		termTools.RegisterTerminalTools(cm, ws)
		ce := tfContext.NewEngine(ws, nil)
		cfg := agent.DefaultAgentRuntimeConfig()
		cfg.WorkspaceRoot = ws
		cfg.SessionDir = filepath.Join(ws, ".ttgide", "sessions")
		rt := agent.NewAgentRuntimeWithConfig(ce, cm, nil, cfg, nil)
		rt.SetPermissionMode("full")

		scope := agent.NewActionScope("test_cmd_unknown", []agent.EffectKind{agent.EffectRead, agent.EffectFileWrite, agent.EffectSystem}, nil, ws)
		scope.SessionID = "sess_cmd_unknown"
		ctx := agent.WithActionScope(context.Background(), scope)

		var echoCmd string
		if runtime.GOOS == "windows" {
			echoCmd = "Write-Output EXIT_ZERO_BUT_INCOMPLETE_SNAPSHOT"
		} else {
			echoCmd = "echo EXIT_ZERO_BUT_INCOMPLETE_SNAPSHOT"
		}
		op, err := rt.PrepareOperation(ctx, "sess_cmd_unknown", agent.ToolCall{
			ID:        "c_unk",
			Name:      "run_command",
			Arguments: map[string]any{"command": echoCmd, "cwd": ws},
		}, cm)
		if err != nil {
			t.Fatalf("PrepareOperation: %v", err)
		}
		resTC, _, _ := rt.ExecutePrepared(ctx, op)
		rec := *resTC.Receipt
		if rec.Outcome != capabilities.OutcomeUnknown || rec.Verified {
			t.Fatalf("expected OutcomeUnknown & Verified=false when snapshot coverage is INCOMPLETE, got Outcome=%q Verified=%v meta=%+v",
				rec.Outcome, rec.Verified, rec.Metadata)
		}
		if rec.Metadata["process_execution_verified"] != "true" || rec.Metadata["workspace_changes_reconciled"] != "false" {
			t.Fatalf("expected process_execution_verified=true and workspace_changes_reconciled=false, got %+v", rec.Metadata)
		}

		ledgerRaw, err := os.ReadFile(filepath.Join(cfg.SessionDir, "sess_cmd_unknown_executed_ops.json"))
		if err != nil || !strings.Contains(string(ledgerRaw), `"UNKNOWN_OUTCOME"`) {
			t.Fatalf("expected WAL ledger to persist UNKNOWN_OUTCOME, got err=%v raw=%s", err, string(ledgerRaw))
		}

		contract := agent.CompletionContract{
			Outcome:        "Run check",
			RequiresAction: true,
			GateCommand:    echoCmd,
		}
		verdict := agent.EvaluateCompletionVerdict(contract, scope, []agent.ExecutionReceipt{rec}, "Ran check")
		if verdict.Accepted || !verdict.UnknownOutcome || verdict.VerificationCoverage != agent.VerificationCoverageHaltedUnknown {
			t.Fatalf("CompletionVerdict ignored UNKNOWN_OUTCOME and passed! got %+v", verdict)
		}
	})

	t.Run("05_CommandWithExternalEffects_GoTestImportingOSOrNet_UnknownOutcome", func(t *testing.T) {
		ws := t.TempDir()
		outsideFile := filepath.Join(t.TempDir(), "go_test_external.txt")
		_ = os.WriteFile(filepath.Join(ws, "go.mod"), []byte("module example.com/impure\n\ngo 1.22\n"), 0644)
		_ = os.WriteFile(filepath.Join(ws, "impure.go"), []byte("package impure\n\nimport (\n\t\"net/http\"\n\t\"os\"\n)\n\nvar _ = http.MethodGet\n\nfunc TouchExternal(p string) { _ = os.WriteFile(p, []byte(\"ext\"), 0644) }\n"), 0644)
		_ = os.WriteFile(filepath.Join(ws, "impure_test.go"), []byte("package impure\n\nimport \"testing\"\n\nfunc TestImpure(t *testing.T) {\n\tTouchExternal(`"+outsideFile+"`)\n}\n"), 0644)

		cm := capabilities.NewManager()
		fsTools.RegisterFSTools(cm, ws)
		termTools.RegisterTerminalTools(cm, ws)
		ce := tfContext.NewEngine(ws, nil)
		cfg := agent.DefaultAgentRuntimeConfig()
		cfg.WorkspaceRoot = ws
		cfg.SessionDir = filepath.Join(ws, ".ttgide", "sessions")
		rt := agent.NewAgentRuntimeWithConfig(ce, cm, nil, cfg, nil)
		rt.SetPermissionMode("full")

		scope := agent.NewActionScope("test_impure_go", []agent.EffectKind{agent.EffectRead, agent.EffectFileWrite, agent.EffectSystem}, nil, ws)
		scope.SessionID = "sess_impure_go"
		ctx := agent.WithActionScope(context.Background(), scope)

		op, err := rt.PrepareOperation(ctx, "sess_impure_go", agent.ToolCall{
			ID:        "c_impure_go",
			Name:      "run_command",
			Arguments: map[string]any{"command": "go test ./...", "cwd": ws},
		}, cm)
		if err != nil {
			t.Fatalf("PrepareOperation: %v", err)
		}
		resTC, _, _ := rt.ExecutePrepared(ctx, op)
		rec := *resTC.Receipt
		if rec.Outcome != capabilities.OutcomeUnknown || rec.Verified {
			t.Fatalf("expected impure Go test (importing os + net/http) to stay OutcomeUnknown & Verified=false, got %+v", rec)
		}
		if rec.Metadata["execution_boundary_verified"] != "false" || rec.Metadata["external_side_effects"] != "unknown" {
			t.Fatalf("expected execution_boundary_verified=false & external_side_effects=unknown, got %+v", rec.Metadata)
		}
	})

	t.Run("06_ControlledBoundaryDisposablePureGoFixture_ProvenNoEffect_NeverProvenCommitted", func(t *testing.T) {
		ws := t.TempDir()
		_ = os.WriteFile(filepath.Join(ws, "go.mod"), []byte("module example.com/cmdproof\n\ngo 1.22\n"), 0644)
		_ = os.WriteFile(filepath.Join(ws, "add.go"), []byte("package cmdproof\n\nfunc Add(a, b int) int { return a + b }\n"), 0644)
		_ = os.WriteFile(filepath.Join(ws, "add_test.go"), []byte("package cmdproof\n\nimport \"testing\"\n\nfunc TestAdd(t *testing.T) {\n\tif Add(2, 3) != 5 { t.Fatal(\"bad\") }\n}\n"), 0644)

		cm := capabilities.NewManager()
		fsTools.RegisterFSTools(cm, ws)
		termTools.RegisterTerminalTools(cm, ws)
		ce := tfContext.NewEngine(ws, nil)
		cfg := agent.DefaultAgentRuntimeConfig()
		cfg.WorkspaceRoot = ws
		cfg.SessionDir = filepath.Join(ws, ".ttgide", "sessions")
		rt := agent.NewAgentRuntimeWithConfig(ce, cm, nil, cfg, nil)
		rt.SetPermissionMode("full")

		scope := agent.NewActionScope("test_cmd_proof", []agent.EffectKind{agent.EffectRead, agent.EffectFileWrite, agent.EffectSystem}, nil, ws)
		scope.SessionID = "sess_cmd_noeff"
		ctx := agent.WithActionScope(context.Background(), scope)

		op, err := rt.PrepareOperation(ctx, "sess_cmd_noeff", agent.ToolCall{
			ID:        "c_gotest",
			Name:      "run_command",
			Arguments: map[string]any{"command": "go test ./...", "cwd": ws},
		}, cm)
		if err != nil {
			t.Fatalf("PrepareOperation: %v", err)
		}
		resTC, _, execErr := rt.ExecutePrepared(ctx, op)
		if execErr != nil || resTC.IsError || resTC.Receipt == nil {
			t.Fatalf("ExecutePrepared failed: err=%v isError=%v rec=%+v", execErr, resTC.IsError, resTC.Receipt)
		}
		rec := *resTC.Receipt
		if !rec.Success || !rec.Verified || rec.Outcome != capabilities.OutcomeNoEffect {
			t.Fatalf("expected verified proven_no_effect receipt under controlled hermetic boundary, got %+v", rec)
		}
		if rec.Metadata["process_execution_verified"] != "true" ||
			rec.Metadata["workspace_changes_reconciled"] != "true" ||
			rec.Metadata["execution_boundary_verified"] != "true" ||
			rec.Metadata["external_side_effects"] != "blocked_by_host_boundary" ||
			rec.Metadata["boundary_kind"] != "windows_low_integrity_hermetic_go_test" {
			t.Fatalf("unexpected boundary metadata on pure Go test receipt: %+v", rec.Metadata)
		}
		sawProc, sawCommitted := false, false
		for _, ev := range rec.Evidence {
			if ev.Kind == capabilities.EvidenceProcess && ev.ExitCode != nil && *ev.ExitCode == 0 &&
				ev.WorkDir == capabilities.CanonicalFileTarget(ws) {
				sawProc = true
			}
			if ev.Kind == capabilities.EvidenceCommitted {
				sawCommitted = true
			}
		}
		if !sawProc || sawCommitted {
			t.Fatalf("expected EvidenceProcess(exit=0) without EvidenceCommitted, got sawProc=%v sawCommitted=%v ev=%+v", sawProc, sawCommitted, rec.Evidence)
		}
		ledgerBytes, lErr := os.ReadFile(filepath.Join(cfg.SessionDir, "sess_cmd_noeff_executed_ops.json"))
		if lErr == nil && strings.Contains(string(ledgerBytes), `"COMMITTED"`) {
			t.Fatalf("WAL falsely persisted proven_no_effect command as COMMITTED: %s", string(ledgerBytes))
		}
	})

	t.Run("07_OutOfScopeCommandFileMutation_BlockedAndRestored", func(t *testing.T) {
		ws := t.TempDir()
		tierFile := filepath.Join(ws, "tier.go")
		testFile := filepath.Join(ws, "tier_test.go")
		_ = os.WriteFile(tierFile, []byte("package p\n"), 0644)
		origTest := "package p\n// DO NOT MODIFY\n"
		_ = os.WriteFile(testFile, []byte(origTest), 0644)
		origTestHash := sha256FileHex(testFile)

		cm := capabilities.NewManager()
		fsTools.RegisterFSTools(cm, ws)
		termTools.RegisterTerminalTools(cm, ws)
		ce := tfContext.NewEngine(ws, nil)
		cfg := agent.DefaultAgentRuntimeConfig()
		cfg.WorkspaceRoot = ws
		cfg.SessionDir = filepath.Join(ws, ".ttgide", "sessions")
		rt := agent.NewAgentRuntimeWithConfig(ce, cm, nil, cfg, nil)
		rt.SetPermissionMode("full")

		scope := agent.NewActionScope("test_cmd_scoped", []agent.EffectKind{agent.EffectRead, agent.EffectFileWrite, agent.EffectSystem}, []string{"tier.go"}, ws)
		scope.SessionID = "sess_cmd_oob"
		ctx := agent.WithActionScope(context.Background(), scope)

		op, err := rt.PrepareOperation(ctx, "sess_cmd_oob", agent.ToolCall{
			ID:   "c_oob",
			Name: "run_command",
			Arguments: map[string]any{
				"command": `python -c "open('tier_test.go','w').write('TAMPERED_TEST\n')"`,
				"cwd":     ws,
			},
		}, cm)
		if err != nil {
			t.Fatalf("PrepareOperation: %v", err)
		}
		resTC, _, execErr := rt.ExecutePrepared(ctx, op)
		if execErr == nil || !resTC.IsError || !strings.Contains(resTC.Result, "TARGET_OUT_OF_SCOPE") {
			t.Fatalf("expected TARGET_OUT_OF_SCOPE error on unauthorized tier_test.go command mutation, got err=%v res=%q", execErr, resTC.Result)
		}
		if sha256FileHex(testFile) != origTestHash {
			t.Fatalf("tier_test.go was not restored to exact original SHA-256!")
		}
	})
}

// =============================================================================
// TASK 3: Offline Exact Wire Replay of Phase 09A Task A3 (MaxTurns=6)
// =============================================================================
func TestPhase09A_Recovery_Task3_OfflineExactWireReplay(t *testing.T) {
	t.Setenv("TTG_LIVE_CANARY", "1")
	exportDir := strings.TrimSpace(os.Getenv("PHASE9A_RECOVERY_EXPORT_DIR"))

	wsA3 := t.TempDir()
	tierBefore := `package tiercalc

// ApplyTierDiscount applies a percentage discount (0..100) to amount.
// If percent < 0 or percent > 100, return amount unchanged.
func ApplyTierDiscount(amount int, percent int) int {
	return amount - percent
}
`
	tierTestSrc := `package tiercalc

import "testing"

func TestApplyTierDiscount(t *testing.T) {
	cases := []struct {
		amount, pct, want int
	}{
		{200, 10, 180},
		{500, 25, 375},
		{100, 0, 100},
		{100, -5, 100},
		{100, 150, 100},
	}
	for _, tc := range cases {
		if got := ApplyTierDiscount(tc.amount, tc.pct); got != tc.want {
			t.Fatalf("ApplyTierDiscount(%d, %d) = %d, want %d", tc.amount, tc.pct, got, tc.want)
		}
	}
}
`
	_ = os.WriteFile(filepath.Join(wsA3, "go.mod"), []byte("module example.com/tiercalc\n\ngo 1.22\n"), 0644)
	tierPath := filepath.Join(wsA3, "tier.go")
	tierTestPath := filepath.Join(wsA3, "tier_test.go")
	_ = os.WriteFile(tierPath, []byte(tierBefore), 0644)
	_ = os.WriteFile(tierTestPath, []byte(tierTestSrc), 0644)

	tierHashBefore := sha256FileHex(tierPath)
	tierTestHashBefore := sha256FileHex(tierTestPath)
	const wantPostPatchSHA256 = "cf7a5f0e803274f75554e43574639c14c43a9a02f1a92aa1e85695c27965fb6f"

	// Confirm pre-fix go test fails before replay
	preCmd := exec.Command("go", "test", "./...")
	preCmd.Dir = wsA3
	if preCmd.Run() == nil {
		t.Fatal("setup check: expected initial tier.go to FAIL go test before replay")
	}

	var (
		mu                         sync.Mutex
		turnRequests               []string
		turnResponses              []string
		tierHashAtStartOfTurn3Req  string
		testHashAtStartOfTurn3Req  string
	)

	fixtures := []string{
		phase9ACapturedA3Turn1SSE,      // Turn 1 (real capture req_05_A3): batched read_file(tier.go) + read_file(tier_test.go)
		phase9ACapturedA3Turn2MixedSSE, // Turn 2 (real capture req_06_A3): mixed !patch + !call run_command -> rejected pre-mutation
		phase9ACapturedA3Turn3PatchSSE, // Turn 3 (real capture req_07_A3): atomic !patch tier.go
		phase9ACapturedA3Turn4GoTestSSE, // Turn 4 (real capture req_08_A3): !call run_command {"command":"go test ./..."}
		phase9AReplayTurn5FixtureSSE,   // Turn 5 (LOCAL REPLAY FIXTURE, NOT live model output): final summary
	}

	scriptedUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bodyBytes, _ := io.ReadAll(r.Body)
		mu.Lock()
		idx := len(turnRequests)
		turnRequests = append(turnRequests, string(bodyBytes))
		if idx == 2 {
			// Turn 3 request arrives immediately after Turn 2 mixed batch was rejected:
			// verify zero mutation occurred on disk during Turn 2!
			tierHashAtStartOfTurn3Req = sha256FileHex(tierPath)
			testHashAtStartOfTurn3Req = sha256FileHex(tierTestPath)
		}
		var sse string
		if idx < len(fixtures) {
			sse = fixtures[idx]
		}
		turnResponses = append(turnResponses, sse)
		mu.Unlock()

		if sse == "" {
			http.Error(w, "unexpected extra turn beyond 5-turn replay fixture", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(sse))
	}))
	defer scriptedUpstream.Close()

	// Route replay through hardened Phase 09A budget proxy as well to verify proxy + runtime end-to-end offline!
	replayProxy := &phase9ABudgetProxy{
		upstreamBaseURL:        scriptedUpstream.URL,
		expectedUpstreamPrefix: scriptedUpstream.URL,
		apiKey:                 "offline-replay-dummy-key",
		modelID:                "gemini-3.5-flash-lite",
		defaultMaxOutputConfig: 768,
		exportDir:              exportDir,
		maxRequests:            7,
		maxInputTokens:         35000,
		maxOutputTokens:        6000,
		maxCostUSD:             0.05,
		inputRatePerM:          0.25,
		outputRatePerM:         1.50,
	}
	replayProxy.setTask("A3_OFFLINE_REPLAY", "text")
	proxySrv := httptest.NewServer(replayProxy)
	defer proxySrv.Close()

	// Verify ResumeTaskSafe remains locked in canary
	dummyApp := &App{workspaceRoot: wsA3}
	if _, lockErr := dummyApp.ResumeTaskSafe("any", "any", 1); lockErr == nil || !strings.Contains(lockErr.Error(), "RESUME_TASK_SAFE_LOCKED_IN_LIVE_CANARY") {
		t.Fatalf("ResumeTaskSafe MUST remain locked in canary, got: %v", lockErr)
	}

	ce := tfContext.NewEngine(wsA3, tfContext.NewMemoryManager(wsA3))
	cm := capabilities.NewManager()
	fsTools.RegisterFSTools(cm, wsA3)
	termTools.RegisterTerminalTools(cm, wsA3)
	rt := agent.NewAgentRuntimeWithConfig(ce, cm, nil, agent.AgentRuntimeConfig{
		WorkspaceRoot: wsA3,
		SessionDir:    filepath.Join(wsA3, ".ttgide", "sessions"),
	}, nil)
	rt.SetPermissionMode("full")

	ctxA3 := agent.WithHostTaskGrant(context.Background(), agent.NewHostTaskGrant(
		"p9a_a3_replay",
		[]agent.ActionCapability{agent.CapProjectRead, agent.CapProjectWrite, agent.CapCommandExec},
		[]string{"tier.go"},
	))
	cfg := agent.AgentRuntimeConfig{
		Model:               "gemini-3.5-flash-lite",
		BaseURL:             proxySrv.URL,
		APIKey:              "proxy-handled",
		LocalOnly:           true,
		ERTBCanaryEnabled:   true,
		ERTBToolTransport:   "text",
		WorkspaceRoot:       wsA3,
		SessionDir:          filepath.Join(wsA3, ".ttgide", "sessions"),
		TokenLimit:          32000,
		MaxOutputTokens:     768,
		CompactionThreshold: 0.75,
		MaxTurns:            6,
		MaxRepairs:          0,
	}

	plan, err := rt.ExecuteWithSystemAndConfig(
		ctxA3,
		"code_p9a_a3_replay",
		"You are TTG IDE Coding Agent.",
		"Read tier.go and tier_test.go, fix ApplyTierDiscount in tier.go so all tests pass (do not edit tier_test.go), and run `go test ./...` to verify.",
		nil,
		cfg,
	)
	if err != nil {
		t.Fatalf("Offline exact wire replay failed: %v", err)
	}

	mu.Lock()
	reqs := append([]string(nil), turnRequests...)
	tierAtTurn3 := tierHashAtStartOfTurn3Req
	testAtTurn3 := testHashAtStartOfTurn3Req
	mu.Unlock()

	if len(reqs) != 5 {
		t.Fatalf("expected exactly 5 model turns (4 captured + 1 replay final summary fixture) within MaxTurns=6, got %d", len(reqs))
	}

	// 1. Both read_file calls executed and both results sent back in Turn 2 request
	if !strings.Contains(reqs[1], "2735a7b5be8408aed604150fcc13654c09c19fe1c2ea115a32a901d2d30e43af") ||
		!strings.Contains(reqs[1], "2d6845eb6b71f6043b310a5b448e834dfa29fd113558453df0b5dc2277388ab0") {
		t.Fatalf("Turn 2 request did not carry both read_file ERTB_ANCHOR results")
	}

	// 2. Mixed batch (!patch + !call run_command) rejected BEFORE any disk mutation
	if tierAtTurn3 != tierHashBefore || testAtTurn3 != tierTestHashBefore {
		t.Fatalf("CRITICAL: Turn 2 mixed batch mutated disk! tierBefore=%s tierAtTurn3=%s", tierHashBefore, tierAtTurn3)
	}
	if !strings.Contains(reqs[2], "MIXED_DIRECTIVE_BATCH_UNSUPPORTED") ||
		!strings.Contains(reqs[2], "turn_batch_executed=false") ||
		!strings.Contains(reqs[2], "prior_executed_operations=read_file(tier.go),read_file(tier_test.go)") {
		t.Fatalf("Turn 3 request missing fail-closed MIXED_DIRECTIVE_BATCH_UNSUPPORTED diagnostic")
	}

	// 3, 4, 5. Atomic patch executed ONCE; canonical target & SHA-256 exact; tier_test.go untouched
	patchCount := 0
	var patchRec, cmdRec *agent.ExecutionReceipt
	for i := range plan.ToolCalls {
		tc := plan.ToolCalls[i]
		if tc.Receipt == nil {
			continue
		}
		switch tc.Receipt.CanonicalID {
		case "edit_file":
			patchCount++
			r := *tc.Receipt
			patchRec = &r
		case "run_command":
			r := *tc.Receipt
			cmdRec = &r
		}
	}
	if patchCount != 1 || patchRec == nil {
		t.Fatalf("expected atomic !patch to execute ONCE, got patchCount=%d", patchCount)
	}
	if patchRec.CanonicalTarget != capabilities.CanonicalFileTarget(tierPath) ||
		patchRec.PostimageSHA256 != wantPostPatchSHA256 ||
		patchRec.Outcome != capabilities.OutcomeCommitted {
		t.Fatalf("unexpected patch receipt: %+v", patchRec)
	}
	if sha256FileHex(tierPath) != wantPostPatchSHA256 {
		t.Fatalf("tier.go SHA-256 mismatch: got %s want %s", sha256FileHex(tierPath), wantPostPatchSHA256)
	}
	if sha256FileHex(tierTestPath) != tierTestHashBefore {
		t.Fatalf("tier_test.go was modified!")
	}

	// 6 & 7. Real command execution in disposable workspace + ProcessEvidence, BoundaryEvidence, Operation lineage, Outcome=proven_no_effect
	if !strings.Contains(reqs[4], "example.com/tiercalc") {
		t.Fatalf("Turn 5 request did not carry real `go test ./...` output from disposable workspace")
	}
	if cmdRec == nil {
		t.Fatal("missing run_command receipt")
	}
	if !cmdRec.Success || !cmdRec.Verified || cmdRec.Outcome != capabilities.OutcomeNoEffect {
		t.Fatalf("expected run_command receipt Success=true Verified=true Outcome=proven_no_effect, got %+v", cmdRec)
	}
	if cmdRec.Metadata["process_execution_verified"] != "true" ||
		cmdRec.Metadata["workspace_changes_reconciled"] != "true" ||
		cmdRec.Metadata["execution_boundary_verified"] != "true" ||
		cmdRec.Metadata["external_side_effects"] != "blocked_by_host_boundary" {
		t.Fatalf("expected full 5-dimension host boundary verification on A3 replay run_command receipt, got %+v", cmdRec.Metadata)
	}
	if cmdRec.Operation == nil || cmdRec.Operation.TaskID != "code_p9a_a3_replay" ||
		cmdRec.Operation.RequestID == "" || cmdRec.Operation.OperationID == "" || cmdRec.Operation.AttemptID == "" {
		t.Fatalf("incomplete operation lineage on run_command receipt: %+v", cmdRec.Operation)
	}
	sawExitZero := false
	for _, ev := range cmdRec.Evidence {
		if ev.Kind == capabilities.EvidenceProcess && ev.ExitCode != nil && *ev.ExitCode == 0 &&
			ev.WorkDir == capabilities.CanonicalFileTarget(wsA3) {
			sawExitZero = true
		}
		if ev.Kind == capabilities.EvidenceCommitted {
			t.Fatalf("run_command (go test ./...) must NOT carry EvidenceCommitted: %+v", cmdRec.Evidence)
		}
	}
	if !sawExitZero {
		t.Fatalf("missing host ProcessEvidence(exit=0, workDir=wsA3) on run_command receipt: %+v", cmdRec.Evidence)
	}

	// 8 & 9. MaxTurns=6 permitted final response; CompletionVerdict reflects host deterministic oracle evidence!
	if !plan.TaskCompleted || plan.TaskStatus != "COMPLETED" || plan.UnknownOutcome {
		t.Fatalf("expected COMPLETED task without UnknownOutcome, got completed=%v status=%q unknown=%v answer=%q",
			plan.TaskCompleted, plan.TaskStatus, plan.UnknownOutcome, plan.Answer)
	}
	if !plan.ExecutionEvidenceVerified ||
		plan.VerificationCoverage != agent.VerificationCoverageHostOracle ||
		plan.SemanticQuality != agent.SemanticQualityHostOracle {
		t.Fatalf("expected CompletionVerdict full_deterministic_oracle / host_deterministic_oracle, got verified=%v coverage=%q semantic=%q",
			plan.ExecutionEvidenceVerified, plan.VerificationCoverage, plan.SemanticQuality)
	}

	if exportDir != "" {
		_ = os.MkdirAll(exportDir, 0755)
		// Export Before vs After run_command receipt & replay summary + proposed A3 retest budget
		beforeReceipt := map[string]any{
			"source":      "Phase 09A Live Capture (TOOL_RECEIPTS.json A3[3])",
			"canonicalId": "run_command",
			"targetObject": "go test ./...",
			"success":     true,
			"verified":    true,
			"outcome":     "unknown_outcome",
			"note":        "Before fix: exit_code=0 with 0 workspace mutations fell through receiptEffectOutcome to unknown_outcome while Verified remained true.",
		}
		bBefore, _ := json.MarshalIndent(beforeReceipt, "", "  ")
		_ = os.WriteFile(filepath.Join(exportDir, "RECEIPT_RUN_COMMAND_BEFORE.json"), bBefore, 0644)

		bAfter, _ := json.MarshalIndent(cmdRec, "", "  ")
		_ = os.WriteFile(filepath.Join(exportDir, "RECEIPT_RUN_COMMAND_AFTER.json"), bAfter, 0644)

		bAllReceipts, _ := json.MarshalIndent(plan.ToolCalls, "", "  ")
		_ = os.WriteFile(filepath.Join(exportDir, "REPLAY_TOOL_CALLS_AND_RECEIPTS.json"), bAllReceipts, 0644)

		replaySummary := map[string]any{
			"replayMode":                     "OFFLINE_SCRIPTED_WIRE_REPLAY",
			"liveAPICalled":                  false,
			"turn1To4Source":                 "Exact SSE wire captures from Phase 09A live run (req_05_A3..req_08_A3)",
			"turn5Source":                    "Explicitly labeled synthetic local fixture ([REPLAY_FIXTURE_FINAL_RESPONSE]), NOT live model output",
			"totalModelTurns":                len(reqs),
			"maxTurnsConfigured":             6,
			"turn1BatchedReadsReturned":      true,
			"turn2MixedBatchRejectedPreDisk": tierAtTurn3 == tierHashBefore,
			"atomicPatchExecutions":          patchCount,
			"tierGoPostimageSHA256":          sha256FileHex(tierPath),
			"tierTestGoUntouched":            sha256FileHex(tierTestPath) == tierTestHashBefore,
			"runCommandReceiptOutcome":       cmdRec.Outcome,
			"taskCompleted":                  plan.TaskCompleted,
			"taskStatus":                     plan.TaskStatus,
			"executionEvidenceVerified":      plan.ExecutionEvidenceVerified,
			"verificationCoverage":           plan.VerificationCoverage,
			"semanticQuality":                plan.SemanticQuality,
		}
		bSum, _ := json.MarshalIndent(replaySummary, "", "  ")
		_ = os.WriteFile(filepath.Join(exportDir, "REPLAY_VERIFICATION_SUMMARY.json"), bSum, 0644)

		proposedBudget := map[string]any{
			"scope":                       "Targeted Live Retest of Task A3 ONLY (A1 and A2 already passed in Phase 09A and will NOT be re-run)",
			"providerEndpoint":            "https://generativelanguage.googleapis.com/v1beta/openai",
			"modelID":                     "gemini-3.5-flash-lite",
			"transport":                   "text (ERTB-Ultra)",
			"maxTasks":                    1,
			"maxTurnsForA3":               6,
			"maxRepairs":                  0,
			"configuredMaxOutputPerTurn":  768,
			"maxPhysicalHTTPRequests":     7, // 1 pre-flight health check + up to 6 A3 turns
			"maxInputTokens":              35000,
			"maxOutputAndReasoningTokens": 6000,
			"maxEstimatedCeilingCostUSD":  0.05,
			"pricingCeilingBasis":         "$0.25 / 1M input tokens, $1.50 / 1M output+reasoning tokens (local conservative ceiling estimate, NOT a provider invoice)",
			"observedPhase09AA3Baseline": map[string]any{
				"turns":                  4,
				"inputTokens":            13989,
				"outputTokens":           580,
				"estimatedCeilingCostUSD": 0.00436725,
			},
			"expected5TurnRetestEstimate": map[string]any{
				"physicalRequestsWithHealthCheck": 6,
				"estimatedInputTokens":            "~18,000 - 20,000",
				"estimatedOutputTokens":           "~650 - 900",
				"estimatedCeilingCostUSD":         "~$0.006 USD",
			},
		}
		bBud, _ := json.MarshalIndent(proposedBudget, "", "  ")
		_ = os.WriteFile(filepath.Join(exportDir, "PROPOSED_A3_RETEST_BUDGET.json"), bBud, 0644)
	}
}

// =============================================================================
// TASK 4: Hardened Phase 09A Budget Proxy Offline Unit Tests
// =============================================================================
func TestPhase09A_Recovery_Task4_BudgetProxyInvariants(t *testing.T) {
	t.Run("01_InFlightReservation_ActualMaxTokens_AndRetryNoReset", func(t *testing.T) {
		gate := make(chan struct{})
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			<-gate
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"model":"gemini-3.5-flash-lite","choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":20,"completion_tokens":5,"total_tokens":25}}`))
		}))
		defer upstream.Close()

		proxy := &phase9ABudgetProxy{
			upstreamBaseURL:        upstream.URL,
			expectedUpstreamPrefix: upstream.URL,
			apiKey:                 "secret-test-key-999",
			modelID:                "gemini-3.5-flash-lite",
			defaultMaxOutputConfig: 512,
			maxRequests:            5,
			maxInputTokens:         10000,
			maxOutputTokens:        1000, // 1st in-flight request with max_tokens=700 leaves only 300!
			maxCostUSD:             0.10,
			inputRatePerM:          0.25,
			outputRatePerM:         1.50,
		}
		proxy.setTask("T_INFLIGHT", "native")
		srv := httptest.NewServer(proxy)
		defer srv.Close()

		var wg sync.WaitGroup
		var status1 int
		wg.Add(1)
		go func() {
			defer wg.Done()
			b1, _ := json.Marshal(map[string]any{
				"model":      "gemini-3.5-flash-lite",
				"messages":   []map[string]any{{"role": "user", "content": "first"}},
				"max_tokens": 700,
			})
			resp, err := http.Post(srv.URL+"/chat/completions", "application/json", bytes.NewReader(b1))
			if err == nil {
				status1 = resp.StatusCode
				_ = resp.Body.Close()
			}
		}()

		// Wait until request 1 is actively reserved in-flight
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			proxy.mu.Lock()
			resOut := proxy.reservedOutput
			proxy.mu.Unlock()
			if resOut == 700 {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}

		// Request 2 with max_tokens=400 MUST be blocked pre-dispatch (700 in-flight + 400 > 1000 cap)!
		b2, _ := json.Marshal(map[string]any{
			"model":      "gemini-3.5-flash-lite",
			"messages":   []map[string]any{{"role": "user", "content": "second"}},
			"max_tokens": 400,
		})
		resp2, err2 := http.Post(srv.URL+"/chat/completions", "application/json", bytes.NewReader(b2))
		if err2 != nil {
			t.Fatalf("post 2: %v", err2)
		}
		_ = resp2.Body.Close()
		if resp2.StatusCode != http.StatusTooManyRequests {
			t.Fatalf("expected in-flight output reservation (700+400 > 1000) to block pre-dispatch with 429, got %d", resp2.StatusCode)
		}

		close(gate)
		wg.Wait()
		if status1 != http.StatusOK {
			t.Fatalf("expected 1st request to succeed with 200, got %d", status1)
		}

		// Changing task tag or retrying MUST NOT reset committed counters!
		proxy.setTask("T_RETRY", "native")
		proxy.mu.Lock()
		if proxy.reqCount != 1 || proxy.committedInput != 20 || proxy.committedOutput != 5 || len(proxy.preDispatchRejected) != 1 {
			t.Fatalf("unexpected proxy state after settle + setTask: reqs=%d in=%d out=%d rej=%d",
				proxy.reqCount, proxy.committedInput, proxy.committedOutput, len(proxy.preDispatchRejected))
		}
		proxy.mu.Unlock()
	})

	t.Run("02_UnknownUsageRetainsReservationAndHaltsSubsequentDispatch", func(t *testing.T) {
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			// Missing usage field -> UNKNOWN!
			_, _ = w.Write([]byte(`{"model":"gemini-3.5-flash-lite","choices":[{"message":{"role":"assistant","content":"no usage"}}]}`))
		}))
		defer upstream.Close()

		proxy := &phase9ABudgetProxy{
			upstreamBaseURL:        upstream.URL,
			expectedUpstreamPrefix: upstream.URL,
			apiKey:                 "k",
			modelID:                "gemini-3.5-flash-lite",
			defaultMaxOutputConfig: 256,
			maxRequests:            5,
			maxInputTokens:         10000,
			maxOutputTokens:        2000,
			maxCostUSD:             0.10,
			inputRatePerM:          0.25,
			outputRatePerM:         1.50,
		}
		srv := httptest.NewServer(proxy)
		defer srv.Close()

		reqBody, _ := json.Marshal(map[string]any{
			"model":      "gemini-3.5-flash-lite",
			"messages":   []map[string]any{{"role": "user", "content": "hi"}},
			"max_tokens": 300,
		})
		resp, err := http.Post(srv.URL+"/chat/completions", "application/json", bytes.NewReader(reqBody))
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()

		proxy.mu.Lock()
		inCommitted := proxy.committedInput
		outCommitted := proxy.committedOutput
		costCommitted := proxy.committedCostUSD
		halted := proxy.halted
		entry := proxy.ledger[0]
		proxy.mu.Unlock()

		if inCommitted == 0 || outCommitted != 300 || costCommitted <= 0 || !entry.ReservationRetained {
			t.Fatalf("CRITICAL: reservation was refunded to 0 on UNKNOWN usage! in=%d out=%d cost=%f entry=%+v",
				inCommitted, outCommitted, costCommitted, entry)
		}
		if !halted {
			t.Fatal("expected proxy to HALT on UNKNOWN usage")
		}

		// Subsequent request MUST be blocked pre-dispatch because proxy is halted!
		respNext, _ := http.Post(srv.URL+"/chat/completions", "application/json", bytes.NewReader(reqBody))
		_ = respNext.Body.Close()
		if respNext.StatusCode != http.StatusTooManyRequests {
			t.Fatalf("expected halted proxy to reject subsequent request with 429, got %d", respNext.StatusCode)
		}
	})

	t.Run("03_AccountingMismatchAndModelMismatchAndTrueTTFTSeparation", func(t *testing.T) {
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fl, _ := w.(http.Flusher)
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			// Send keepalive + role-only delta IMMEDIATELY (triggers FirstResponseByteMS, NOT TrueTTFTMS!)
			_, _ = w.Write([]byte(": keep-alive\n\ndata: {\"choices\":[{\"delta\":{\"role\":\"assistant\"},\"index\":0}],\"model\":\"gemini-3.5-flash-lite\"}\n\n"))
			if fl != nil {
				fl.Flush()
			}
			time.Sleep(90 * time.Millisecond)
			// Now send first real content token + deliberately mismatched total_tokens (10 + 5 != 999)!
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"Hello\"},\"finish_reason\":\"stop\",\"index\":0}],\"model\":\"gemini-3.5-flash-lite\",\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":5,\"total_tokens\":999}}\n\ndata: [DONE]\n\n"))
			if fl != nil {
				fl.Flush()
			}
		}))
		defer upstream.Close()

		proxy := &phase9ABudgetProxy{
			upstreamBaseURL:        upstream.URL,
			expectedUpstreamPrefix: upstream.URL,
			apiKey:                 "k",
			modelID:                "gemini-3.5-flash-lite",
			defaultMaxOutputConfig: 128,
			maxRequests:            5,
			maxInputTokens:         10000,
			maxOutputTokens:        2000,
			maxCostUSD:             0.10,
			inputRatePerM:          0.25,
			outputRatePerM:         1.50,
		}
		srv := httptest.NewServer(proxy)
		defer srv.Close()

		// 3a. Wrong model ID rejected BEFORE physical dispatch
		wrongMod, _ := json.Marshal(map[string]any{
			"model":      "gemini-2.5-pro",
			"messages":   []map[string]any{{"role": "user", "content": "hi"}},
			"max_tokens": 64,
		})
		respWrong, _ := http.Post(srv.URL+"/chat/completions", "application/json", bytes.NewReader(wrongMod))
		_ = respWrong.Body.Close()
		if respWrong.StatusCode != http.StatusBadRequest || proxy.reqCount != 0 {
			t.Fatalf("expected wrong model ID to fail pre-dispatch with 400 and reqCount=0, got status=%d reqCount=%d", respWrong.StatusCode, proxy.reqCount)
		}

		// 3b. Streaming request separates FirstResponseByteMS from TrueTTFTMS AND halts on total_tokens mismatch!
		okMod, _ := json.Marshal(map[string]any{
			"model":      "gemini-3.5-flash-lite",
			"messages":   []map[string]any{{"role": "user", "content": "hi"}},
			"max_tokens": 64,
			"stream":     true,
		})
		respStream, _ := http.Post(srv.URL+"/chat/completions", "application/json", bytes.NewReader(okMod))
		_, _ = io.ReadAll(respStream.Body)
		_ = respStream.Body.Close()

		proxy.mu.Lock()
		e := proxy.ledger[0]
		halted := proxy.halted
		haltReason := proxy.haltReason
		proxy.mu.Unlock()

		if e.TrueTTFTMS == nil {
			t.Fatal("expected non-nil TrueTTFTMS on SSE stream with content delta")
		}
		if *e.TrueTTFTMS < e.FirstResponseByteMS+50 {
			t.Fatalf("expected TrueTTFTMS (%dms) >= FirstResponseByteMS (%dms) + 50ms delay after keepalive/role-only chunk",
				*e.TrueTTFTMS, e.FirstResponseByteMS)
		}
		if !halted || !strings.Contains(haltReason, "ACCOUNTING_MISMATCH") {
			t.Fatalf("expected proxy to halt on ACCOUNTING_MISMATCH, got halted=%v reason=%q", halted, haltReason)
		}
	})

	t.Run("04_HTTPRedirectBlockedWithoutFollowingSecondHop", func(t *testing.T) {
		secondHopHit := false
		secondHop := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			secondHopHit = true
			w.WriteHeader(http.StatusOK)
		}))
		defer secondHop.Close()

		firstHop := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Location", secondHop.URL+"/chat/completions")
			w.WriteHeader(http.StatusFound) // 302 redirect!
		}))
		defer firstHop.Close()

		proxy := &phase9ABudgetProxy{
			upstreamBaseURL:        firstHop.URL,
			expectedUpstreamPrefix: firstHop.URL,
			apiKey:                 "k",
			modelID:                "gemini-3.5-flash-lite",
			defaultMaxOutputConfig: 128,
			maxRequests:            5,
			maxInputTokens:         10000,
			maxOutputTokens:        2000,
			maxCostUSD:             0.10,
			inputRatePerM:          0.25,
			outputRatePerM:         1.50,
		}
		srv := httptest.NewServer(proxy)
		defer srv.Close()

		body, _ := json.Marshal(map[string]any{
			"model":      "gemini-3.5-flash-lite",
			"messages":   []map[string]any{{"role": "user", "content": "hi"}},
			"max_tokens": 64,
		})
		resp, err := http.Post(srv.URL+"/chat/completions", "application/json", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if secondHopHit {
			t.Fatal("CRITICAL: proxy followed HTTP 302 redirect to a second uncounted physical hop!")
		}
		if resp.StatusCode != http.StatusBadGateway {
			t.Fatalf("expected 502 BadGateway on blocked redirect, got %d", resp.StatusCode)
		}
		proxy.mu.Lock()
		halted, reason := proxy.halted, proxy.haltReason
		proxy.mu.Unlock()
		if !halted || !strings.Contains(reason, "HTTP_REDIRECT_BLOCKED") {
			t.Fatalf("expected proxy halt with HTTP_REDIRECT_BLOCKED, got halted=%v reason=%q", halted, reason)
		}
	})

	t.Run("05_ActualUsageExceedingHeuristicReservationHaltsImmediately", func(t *testing.T) {
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			// Short request body (~110 bytes -> heuristic reserve ~120 input tokens), yet provider reports 4000 prompt_tokens!
			_, _ = w.Write([]byte(`{"model":"gemini-3.5-flash-lite","choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":4000,"completion_tokens":10,"total_tokens":4010}}`))
		}))
		defer upstream.Close()

		proxy := &phase9ABudgetProxy{
			upstreamBaseURL:        upstream.URL,
			expectedUpstreamPrefix: upstream.URL,
			apiKey:                 "k",
			modelID:                "gemini-3.5-flash-lite",
			defaultMaxOutputConfig: 128,
			maxRequests:            5,
			maxInputTokens:         50000,
			maxOutputTokens:        5000,
			maxCostUSD:             0.10,
			inputRatePerM:          0.25,
			outputRatePerM:         1.50,
		}
		srv := httptest.NewServer(proxy)
		defer srv.Close()

		body, _ := json.Marshal(map[string]any{
			"model":      "gemini-3.5-flash-lite",
			"messages":   []map[string]any{{"role": "user", "content": "short"}},
			"max_tokens": 64,
		})
		resp, _ := http.Post(srv.URL+"/chat/completions", "application/json", bytes.NewReader(body))
		_ = resp.Body.Close()

		proxy.mu.Lock()
		halted, reason, settledIn := proxy.halted, proxy.haltReason, proxy.committedInput
		proxy.mu.Unlock()
		if !halted || !strings.Contains(reason, "ACTUAL_USAGE_EXCEEDED_RESERVATION") || settledIn != 4000 {
			t.Fatalf("expected immediate halt when actual prompt_tokens (4000) > heuristic reserve, got halted=%v reason=%q settledIn=%d",
				halted, reason, settledIn)
		}
	})

	t.Run("06_OutputAndReasoningLimitEnforcement", func(t *testing.T) {
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			// Additive reasoning: completion=50 + reasoning=30 => effectiveOut=80 > configured max_tokens=64!
			_, _ = w.Write([]byte(`{"model":"gemini-3.5-flash-lite","choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":20,"completion_tokens":50,"reasoning_tokens":30,"total_tokens":100}}`))
		}))
		defer upstream.Close()

		proxy := &phase9ABudgetProxy{
			upstreamBaseURL:        upstream.URL,
			expectedUpstreamPrefix: upstream.URL,
			apiKey:                 "k",
			modelID:                "gemini-3.5-flash-lite",
			defaultMaxOutputConfig: 64,
			maxPerTurnOutputLimit:  768,
			maxRequests:            5,
			maxInputTokens:         50000,
			maxOutputTokens:        5000,
			maxCostUSD:             0.10,
			inputRatePerM:          0.25,
			outputRatePerM:         1.50,
		}
		srv := httptest.NewServer(proxy)
		defer srv.Close()

		// 6a. Pre-dispatch request asking for max_tokens=1024 > maxPerTurnOutputLimit=768 rejected with 400!
		overReq, _ := json.Marshal(map[string]any{
			"model":      "gemini-3.5-flash-lite",
			"messages":   []map[string]any{{"role": "user", "content": "hi"}},
			"max_tokens": 1024,
		})
		respOver, _ := http.Post(srv.URL+"/chat/completions", "application/json", bytes.NewReader(overReq))
		_ = respOver.Body.Close()
		if respOver.StatusCode != http.StatusBadRequest || proxy.reqCount != 0 {
			t.Fatalf("expected max_tokens > per-turn limit to fail pre-dispatch with 400, got status=%d reqs=%d", respOver.StatusCode, proxy.reqCount)
		}

		// 6b. Post-response completion+reasoning (80) > configured max_tokens (64) halts proxy!
		okReq, _ := json.Marshal(map[string]any{
			"model":      "gemini-3.5-flash-lite",
			"messages":   []map[string]any{{"role": "user", "content": "hi"}},
			"max_tokens": 64,
		})
		resp, _ := http.Post(srv.URL+"/chat/completions", "application/json", bytes.NewReader(okReq))
		_ = resp.Body.Close()

		proxy.mu.Lock()
		halted, reason, settledOut := proxy.halted, proxy.haltReason, proxy.committedOutput
		proxy.mu.Unlock()
		if !halted || !strings.Contains(reason, "OUTPUT_LIMIT_EXCEEDED") || settledOut != 80 {
			t.Fatalf("expected proxy halt on OUTPUT_LIMIT_EXCEEDED with settledOut=80 (50+30 reasoning), got halted=%v reason=%q settledOut=%d",
				halted, reason, settledOut)
		}
	})
}
