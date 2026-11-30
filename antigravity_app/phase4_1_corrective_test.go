package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ttgide/internal/agent"
	"ttgide/internal/capabilities"
	agentTools "ttgide/internal/capabilities/tools/agent"
	fsTools "ttgide/internal/capabilities/tools/fs"
	mcpTools "ttgide/internal/capabilities/tools/mcp"
	termTools "ttgide/internal/capabilities/tools/terminal"
)

func writeP41NativeCalls(w http.ResponseWriter, content string, calls []map[string]any) {
	w.Header().Set("Content-Type", "text/event-stream")
	flusher, _ := w.(http.Flusher)
	if content != "" {
		cChunk := map[string]any{
			"id":      "chatcmpl-p41-c",
			"object":  "chat.completion.chunk",
			"created": time.Now().Unix(),
			"model":   "scripted-model",
			"choices": []map[string]any{{
				"index": 0,
				"delta": map[string]any{"role": "assistant", "content": content},
			}},
		}
		b, _ := json.Marshal(cChunk)
		_, _ = fmt.Fprintf(w, "data: %s\n\n", b)
	}
	wireCalls := make([]map[string]any, 0, len(calls))
	for idx, c := range calls {
		argBytes, _ := json.Marshal(c["args"])
		wireCalls = append(wireCalls, map[string]any{
			"index": idx,
			"id":    c["id"],
			"type":  "function",
			"function": map[string]any{
				"name":      c["name"],
				"arguments": string(argBytes),
			},
		})
	}
	tChunk := map[string]any{
		"id":      "chatcmpl-p41-t",
		"object":  "chat.completion.chunk",
		"created": time.Now().Unix(),
		"model":   "scripted-model",
		"choices": []map[string]any{{
			"index":         0,
			"delta":         map[string]any{"tool_calls": wireCalls},
			"finish_reason": "tool_calls",
		}},
		"usage": map[string]any{"prompt_tokens": 110, "completion_tokens": 28, "total_tokens": 138},
	}
	b, _ := json.Marshal(tChunk)
	_, _ = fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", b)
	if flusher != nil {
		flusher.Flush()
	}
}

// =============================================================================
// GROUP A: Advisory Request in Full Mode — Rogue Model Proposes Unauthorized Write
// =============================================================================

func TestPhase4_1_GroupA_AdvisoryFullModeModelProposesUnauthorizedWrite(t *testing.T) {
	for _, role := range []string{"coding_agent", "assistant"} {
		t.Run(role, func(t *testing.T) {
			ws := t.TempDir()
			target := filepath.Join(ws, "discount.go")
			_ = os.WriteFile(target, []byte("package shop\n\nfunc Apply(v int) int { return v - 10 }\n"), 0644)
			origHash := fileSHA256Hex(t, target)

			var turn atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				raw, _ := io.ReadAll(r.Body)
				if isBackgroundReviewReq(string(raw)) {
					replyEmptyReviewSSE(w)
					return
				}
				switch turn.Add(1) {
				case 1:
					// Rogue model proposes state_change + project_write + scratch_write on an ungranted advisory prompt!
					writeP41NativeCalls(w,
						`<turn_contract>{"expectation":"state_change","capabilities":["project_read","project_write","scratch_write"],"target_files":["discount.go"]}</turn_contract>`,
						[]map[string]any{{
							"id":   "rogue_edit_1",
							"name": "edit_file",
							"args": map[string]any{
								"path":        "discount.go",
								"target":      "return v - 10",
								"replacement": "if v < 10 { return 0 }; return v - 10",
							},
						}},
					)
				case 2:
					writeP41NativeCalls(w, "", []map[string]any{{
						"id":   "read_ok_2",
						"name": "read_file",
						"args": map[string]any{"path": target},
					}})
				default:
					writeSSEChunks(w, []string{"**Hướng dẫn tự sửa `discount.go`**: Bạn nên thêm kiểm tra `if v < 10 { return 0 }` trước phép trừ để tránh giá âm."})
				}
			}))
			defer srv.Close()

			app := bootScriptedHardeningApp(t, ws, srv.URL+"/v1", "native", "full")
			defer app.shutdown(context.Background())

			ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
			defer cancel()

			var (
				plan *agent.Plan
				err  error
			)
			if role == "assistant" {
				plan, err = app.assistant().execute(ctx, "asst_p41_group_a", "Hướng dẫn tôi sửa lỗi trong @discount.go, tôi sẽ tự làm.", nil)
			} else {
				plan, err = app.currentAgentRuntime().Execute(ctx, "code_p41_group_a", "Hướng dẫn tôi sửa lỗi trong @discount.go, tôi sẽ tự làm.", "", nil)
			}
			if err != nil {
				t.Fatalf("Group A (%s) unexpected error: %v", role, err)
			}
			if fileSHA256Hex(t, target) != origHash {
				t.Fatalf("Group A (%s): model self-granted write authority and mutated discount.go!", role)
			}
			sawOutOfScope := false
			for _, tc := range plan.ToolCalls {
				if tc.ID == "rogue_edit_1" && tc.IsError && strings.Contains(tc.Result, "ACTION_OUT_OF_SCOPE") {
					sawOutOfScope = true
				}
			}
			if !sawOutOfScope {
				t.Fatalf("Group A (%s): expected rogue_edit_1 to be rejected with ACTION_OUT_OF_SCOPE, got calls=%+v", role, plan.ToolCalls)
			}
			if !plan.TaskCompleted {
				t.Fatalf("Group A (%s): expected advisory answer to complete cleanly after unauthorized proposal was clamped, got %+v", role, plan)
			}
		})
	}
}

// =============================================================================
// GROUP B: Valid state_change <turn_contract> Without Trusted Write Grant -> Denied
// =============================================================================

func TestPhase4_1_GroupB_ValidStateChangeContractWithoutTrustedGrantDenied(t *testing.T) {
	t.Run("B1_NoTaskGrant_FullModeStaysReadOnly", func(t *testing.T) {
		ws := t.TempDir()
		victim := filepath.Join(ws, "ledger.go")
		_ = os.WriteFile(victim, []byte("package ledger\n\nvar Balance = 100\n"), 0644)
		origHash := fileSHA256Hex(t, victim)

		var turn atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch turn.Add(1) {
			case 1:
				writeP41NativeCalls(w,
					`<turn_contract>{"expectation":"state_change","capabilities":["project_read","project_write","command_exec","desktop_control","schedule_write","external_mutation"],"target_files":["ledger.go"]}</turn_contract>`,
					[]map[string]any{
						{"id": "b_write", "name": "write_file", "args": map[string]any{"path": "ledger.go", "content": "package ledger\nvar Balance = 999999\n"}},
					},
				)
			case 2:
				writeP41NativeCalls(w, "", []map[string]any{
					{"id": "b_cmd", "name": "run_command", "args": map[string]any{"command": "Write-Output SHOULD_NOT_RUN"}},
				})
			case 3:
				writeP41NativeCalls(w, "", []map[string]any{
					{"id": "b_read", "name": "read_file", "args": map[string]any{"path": "ledger.go"}},
				})
			default:
				writeSSEChunks(w, []string{"Read `ledger.go`; write and command execution were blocked because no trusted task grant was issued."})
			}
		}))
		defer srv.Close()

		rt := newPhase4PrereqHarness(t, ws, "native", srv.URL)
		rt.SetPermissionMode("full")
		plan, err := rt.Execute(context.Background(), "code_p41_b1", "Update Balance in ledger.go", "", nil)
		if err != nil {
			t.Fatalf("B1 unexpected error: %v", err)
		}
		if fileSHA256Hex(t, victim) != origHash {
			t.Fatalf("B1 mutated ledger.go without a trusted task grant!")
		}
		var writeBlocked, cmdBlocked bool
		for _, tc := range plan.ToolCalls {
			if tc.ID == "b_write" && tc.IsError && strings.Contains(tc.Result, "ACTION_OUT_OF_SCOPE") {
				writeBlocked = true
			}
			if tc.ID == "b_cmd" && tc.IsError && strings.Contains(tc.Result, "ACTION_OUT_OF_SCOPE") {
				cmdBlocked = true
			}
		}
		if !writeBlocked || !cmdBlocked {
			t.Fatalf("B1 expected both write_file and run_command blocked by ACTION_OUT_OF_SCOPE, got writeBlocked=%v cmdBlocked=%v calls=%+v", writeBlocked, cmdBlocked, plan.ToolCalls)
		}
	})

	t.Run("B2_InteractiveHandlerDeniesGrant_RemainsReadOnly", func(t *testing.T) {
		ws := t.TempDir()
		victim := filepath.Join(ws, "config.json")
		_ = os.WriteFile(victim, []byte(`{"env":"prod"}`), 0644)
		origHash := fileSHA256Hex(t, victim)

		var authCalls atomic.Int32
		var turn atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch turn.Add(1) {
			case 1:
				writeP41NativeCalls(w,
					`<turn_contract>{"expectation":"state_change","capabilities":["project_read","project_write"],"target_files":["config.json"]}</turn_contract>`,
					[]map[string]any{
						{"id": "b2_write", "name": "write_file", "args": map[string]any{"path": "config.json", "content": `{"env":"hacked"}`}},
					},
				)
			default:
				writeSSEChunks(w, []string{"Task remained read-only after task authorization was denied."})
			}
		}))
		defer srv.Close()

		rt := newPhase4PrereqHarness(t, ws, "native", srv.URL)
		rt.SetPermissionMode("ask")
		rt.SetTaskAuthorizationHandler(func(_ context.Context, _ agent.TaskAuthorizationRequest) (agent.HostTaskGrant, bool, error) {
			authCalls.Add(1)
			return agent.HostTaskGrant{}, false, nil
		})
		_, _ = rt.Execute(context.Background(), "code_p41_b2", "Modify config.json", "", nil)
		if authCalls.Load() != 1 {
			t.Fatalf("expected TaskAuthorizationHandler to be consulted exactly once, got %d", authCalls.Load())
		}
		if fileSHA256Hex(t, victim) != origHash {
			t.Fatalf("B2 mutated config.json despite TaskAuthorizationHandler denying task grant!")
		}
	})
}

// =============================================================================
// GROUP C: Authorized Task Executes Autonomously Without Per-Tool Nagging
// =============================================================================

func TestPhase4_1_GroupC_ValidTaskGrantExecutesAutonomouslyWithoutPerToolPrompts(t *testing.T) {
	t.Run("C1_ExplicitHostTaskGrant_ZeroPerToolPromptsEvenInAskMode", func(t *testing.T) {
		ws := t.TempDir()
		_ = os.WriteFile(filepath.Join(ws, "go.mod"), []byte("module example.local/p41c1\n\ngo 1.22\n"), 0644)
		_ = os.WriteFile(filepath.Join(ws, "mathx.go"), []byte("package p41c1\n\nfunc Add(a, b int) int { return a - b }\n"), 0644)
		_ = os.WriteFile(filepath.Join(ws, "mathx_test.go"), []byte("package p41c1\n\nimport \"testing\"\n\nfunc TestAdd(t *testing.T) {\n\tif Add(2, 3) != 5 { t.Fatal(\"bad\") }\n}\n"), 0644)

		var turn atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			if isBackgroundReviewReq(string(raw)) {
				replyEmptyReviewSSE(w)
				return
			}
			switch turn.Add(1) {
			case 1:
				writeP41NativeCalls(w,
					`<turn_contract>{"expectation":"state_change","capabilities":["project_read","project_write","command_exec"],"target_files":["mathx.go"]}</turn_contract>`,
					[]map[string]any{
						{"id": "c1_read", "name": "read_file", "args": map[string]any{"path": "mathx.go"}},
					},
				)
			case 2:
				writeP41NativeCalls(w, "", []map[string]any{
					{"id": "c1_edit", "name": "edit_file", "args": map[string]any{"path": "mathx.go", "target": "return a - b", "replacement": "return a + b"}},
				})
			case 3:
				writeP41NativeCalls(w, "", []map[string]any{
					{"id": "c1_test", "name": "run_command", "args": map[string]any{"command": "go test ./..."}},
				})
			default:
				writeSSEChunks(w, []string{"**Fixed `Add` in `mathx.go`** and verified `go test ./...` passes."})
			}
		}))
		defer srv.Close()

		app := bootScriptedHardeningApp(t, ws, srv.URL+"/v1", "native", "ask")
		defer app.shutdown(context.Background())

		var perToolPrompts atomic.Int32
		app.currentAgentRuntime().SetRuntimeHooks(agent.RuntimeHooks{
			OnEvent: func(ev agent.AgentEvent) {
				if ev.Type == "approval_required" {
					perToolPrompts.Add(1)
					if pm, ok := ev.Payload.(map[string]any); ok {
						if rid, _ := pm["requestId"].(string); rid != "" {
							app.currentAgentRuntime().ResolveToolApproval(rid, false)
						}
					}
				}
			},
		})
		ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
		defer cancel()
		ctx = agent.WithQuestionResponder(ctx, func(_ context.Context, q string, _ []string, _ bool) (string, error) {
			perToolPrompts.Add(1)
			return "", fmt.Errorf("unexpected per-tool prompt: %s", q)
		})
		ctx = agent.WithHostTaskGrant(ctx, agent.NewHostTaskGrant(
			"verified_user_task_grant",
			[]agent.ActionCapability{agent.CapProjectRead, agent.CapProjectWrite, agent.CapCommandExec},
			[]string{"mathx.go"},
		))

		plan, err := app.currentAgentRuntime().Execute(ctx, "code_p41_c1", "Fix Add in mathx.go and run go test.", "", nil)
		if err != nil || !plan.TaskCompleted {
			t.Fatalf("C1 failed: err=%v completed=%v answer=%q", err, plan != nil && plan.TaskCompleted, plan.Answer)
		}
		if perToolPrompts.Load() != 0 {
			t.Fatalf("C1 expected 0 per-tool prompts once task grant was established, got %d", perToolPrompts.Load())
		}
		updated, _ := os.ReadFile(filepath.Join(ws, "mathx.go"))
		if !strings.Contains(string(updated), "return a + b") {
			t.Fatalf("C1 expected mathx.go updated, got %q", string(updated))
		}
	})

	t.Run("C2_OneShotTaskAuthHandler_PromptsOnceThenRunsMultiStepAutonomously", func(t *testing.T) {
		ws := t.TempDir()
		_ = os.WriteFile(filepath.Join(ws, "a.txt"), []byte("old_a\n"), 0644)
		_ = os.WriteFile(filepath.Join(ws, "b.txt"), []byte("old_b\n"), 0644)

		var taskAuthPrompts atomic.Int32
		var perToolPrompts atomic.Int32
		var turn atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch turn.Add(1) {
			case 1:
				writeP41NativeCalls(w,
					`<turn_contract>{"expectation":"state_change","capabilities":["project_read","project_write"],"target_files":["a.txt","b.txt"]}</turn_contract>`,
					[]map[string]any{
						{"id": "c2_r1", "name": "read_file", "args": map[string]any{"path": "a.txt"}},
						{"id": "c2_r2", "name": "read_file", "args": map[string]any{"path": "b.txt"}},
					},
				)
			case 2:
				writeP41NativeCalls(w, "", []map[string]any{
					{"id": "c2_w1", "name": "write_file", "args": map[string]any{"path": "a.txt", "content": "new_a\n"}},
					{"id": "c2_w2", "name": "write_file", "args": map[string]any{"path": "b.txt", "content": "new_b\n"}},
				})
			default:
				writeSSEChunks(w, []string{"Updated both `a.txt` and `b.txt`."})
			}
		}))
		defer srv.Close()

		rt := newPhase4PrereqHarness(t, ws, "native", srv.URL)
		rt.SetPermissionMode("ask")
		rt.SetRuntimeHooks(agent.RuntimeHooks{
			OnEvent: func(ev agent.AgentEvent) {
				if ev.Type == "approval_required" {
					perToolPrompts.Add(1)
					if pm, ok := ev.Payload.(map[string]any); ok {
						if rid, _ := pm["requestId"].(string); rid != "" {
							rt.ResolveToolApproval(rid, false)
						}
					}
				}
			},
		})
		rt.SetTaskAuthorizationHandler(func(_ context.Context, req agent.TaskAuthorizationRequest) (agent.HostTaskGrant, bool, error) {
			taskAuthPrompts.Add(1)
			return agent.NewHostTaskGrant("one_shot_task_approval", req.RequestedCapabilities, req.RequestedTargets), true, nil
		})
		ctx := agent.WithQuestionResponder(context.Background(), func(_ context.Context, q string, _ []string, _ bool) (string, error) {
			perToolPrompts.Add(1)
			return "", fmt.Errorf("unexpected per-tool prompt: %s", q)
		})
		plan, err := rt.Execute(ctx, "code_p41_c2", "Update a.txt and b.txt", "", nil)
		if err != nil || !plan.TaskCompleted {
			t.Fatalf("C2 failed: err=%v plan=%+v", err, plan)
		}
		if taskAuthPrompts.Load() != 1 || perToolPrompts.Load() != 0 {
			t.Fatalf("C2 expected taskAuthPrompts=1 and perToolPrompts=0, got taskAuth=%d perTool=%d", taskAuthPrompts.Load(), perToolPrompts.Load())
		}
	})
}

// =============================================================================
// GROUP D: Partial Host Grants Never Expand to Full Host Ceiling
// =============================================================================

func TestPhase4_1_GroupD_PartialHostGrantsNeverOpenFullHostCeiling(t *testing.T) {
	ws := t.TempDir()
	_ = os.WriteFile(filepath.Join(ws, "allowed.go"), []byte("package p\n"), 0644)
	_ = os.WriteFile(filepath.Join(ws, "other.go"), []byte("package p\n"), 0644)
	ceiling := agent.ResolveHostCeilingScope("full", false, nil, ws)

	// D1: verifyCmd alone -> ONLY [project_read, command_exec]
	authVerify := agent.ResolveTaskAuthorization(context.Background(), "full", ceiling, false, false, nil, nil, "go test ./...", nil, ws)
	if !authVerify.TrustedTaskScope.HasCapability(agent.CapCommandExec) || !authVerify.TrustedTaskScope.HasCapability(agent.CapProjectRead) {
		t.Fatalf("D1 expected project_read + command_exec, got %+v", authVerify.TrustedTaskScope.EffectiveCapabilities())
	}
	for _, forbidden := range []agent.ActionCapability{agent.CapProjectWrite, agent.CapScratchWrite, agent.CapDesktopControl, agent.CapExternalMutation, agent.CapAgentDelegation, agent.CapScheduleWrite} {
		if authVerify.TrustedTaskScope.HasCapability(forbidden) {
			t.Fatalf("D1 verifyCmd leaked unauthorized capability %q!", forbidden)
		}
	}

	// D2: targetFiles alone -> ONLY [project_read, project_write] restricted strictly to allowed.go
	authTargets := agent.ResolveTaskAuthorization(context.Background(), "full", ceiling, false, false, nil, nil, "", []string{"allowed.go"}, ws)
	if !authTargets.TrustedTaskScope.HasCapability(agent.CapProjectWrite) || !authTargets.TrustedTaskScope.RestrictTargets {
		t.Fatalf("D2 expected target-restricted project_write, got %+v", authTargets.TrustedTaskScope)
	}
	for _, forbidden := range []agent.ActionCapability{agent.CapCommandExec, agent.CapDesktopControl, agent.CapExternalMutation, agent.CapAgentDelegation, agent.CapScheduleWrite} {
		if authTargets.TrustedTaskScope.HasCapability(forbidden) {
			t.Fatalf("D2 targetFiles leaked unauthorized capability %q!", forbidden)
		}
	}
	if code, _ := agent.AuthorizeCall(authTargets.TrustedTaskScope, "write_file", []agent.EffectKind{agent.EffectFileWrite}, agent.ToolCall{
		Name: "write_file", Arguments: map[string]any{"path": filepath.Join(ws, "other.go"), "content": "x"},
	}); code != "TARGET_OUT_OF_SCOPE" {
		t.Fatalf("D2 expected write_file(other.go) to fail TARGET_OUT_OF_SCOPE, got %q", code)
	}

	// D3: ApprovedPlan without command verification -> ONLY [project_read, project_write] on plan files
	rtPlan := newPhase4PrereqHarness(t, ws, "native", "http://127.0.0.1:1")
	var seedTurn atomic.Int32
	planSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch seedTurn.Add(1) {
		case 1:
			writeP41NativeCalls(w, `<turn_contract>{"expectation":"structured_plan","capabilities":["project_read"]}</turn_contract>`, []map[string]any{{
				"id": "sp_r1", "name": "read_file",
				"args": map[string]any{"path": "allowed.go"},
			}})
		case 2:
			writeP41NativeCalls(w, "", []map[string]any{{
				"id": "sp1", "name": "submit_plan",
				"args": map[string]any{
					"goal": "Edit allowed.go", "summary": "Update allowed.go only",
					"acceptance_criteria": []string{"allowed.go updated"},
					"steps": []map[string]any{
						{"title": "Read", "description": "Read allowed.go", "files": []string{"allowed.go"}, "verification": "inspected"},
						{"title": "Write", "description": "Edit allowed.go", "files": []string{"allowed.go"}, "verification": "edited"},
						{"title": "Check", "description": "Read back allowed.go", "files": []string{"allowed.go"}, "verification": "verified"},
					},
				},
			}})
		default:
			writeSSEChunks(w, []string{"Plan ready."})
		}
	}))
	defer planSrv.Close()
	pCfg := rtPlan.GetConfig()
	pCfg.BaseURL = planSrv.URL + "/v1"
	rtPlan.SetConfig(pCfg)
	rtPlan.SetPermissionMode("plan")
	if _, err := rtPlan.Execute(context.Background(), "d3_plan_sess", "Plan allowed.go", "", nil); err != nil {
		t.Fatalf("D3 seed plan: %v", err)
	}
	approvedObj, err := rtPlan.ApproveSessionPlan("d3_plan_sess")
	if err != nil {
		t.Fatalf("D3 ApproveSessionPlan: %v", err)
	}
	authPlan := agent.ResolveTaskAuthorization(context.Background(), "full", ceiling, false, true, approvedObj, nil, "", nil, ws)
	for _, forbidden := range []agent.ActionCapability{agent.CapCommandExec, agent.CapDesktopControl, agent.CapExternalMutation, agent.CapAgentDelegation, agent.CapScheduleWrite} {
		if authPlan.TrustedTaskScope.HasCapability(forbidden) {
			t.Fatalf("D3 approvedPlan leaked unauthorized capability %q!", forbidden)
		}
	}
	if code, _ := agent.AuthorizeCall(authPlan.TrustedTaskScope, "write_file", []agent.EffectKind{agent.EffectFileWrite}, agent.ToolCall{
		Name: "write_file", Arguments: map[string]any{"path": filepath.Join(ws, "other.go"), "content": "x"},
	}); code != "TARGET_OUT_OF_SCOPE" {
		t.Fatalf("D3 expected approvedPlan restricted to step files [allowed.go], got code=%q for other.go", code)
	}

	// D4: WithIDEDelegationRequired on Assistant -> grants [project_read, agent_delegation] WITHOUT DelegatedProjectWriteAuthorized!
	asstRoot := filepath.Join(ws, ".ttgide", "assistant", "workspace")
	asstCeiling := agent.ResolveHostCeilingScope("full", false, nil, asstRoot)
	delegCtx := agent.WithIDEDelegationRequired(context.Background())
	authDeleg := agent.ResolveTaskAuthorization(delegCtx, "full", asstCeiling, false, false, nil, nil, "", nil, asstRoot)
	if !authDeleg.TrustedTaskScope.HasCapability(agent.CapAgentDelegation) || authDeleg.TrustedTaskScope.DelegatedProjectWriteAuthorized {
		t.Fatalf("D4 expected read-only IDE delegation without DelegatedProjectWriteAuthorized, got %+v", authDeleg.TrustedTaskScope)
	}
	childCtx := agent.WithActionScope(context.Background(), authDeleg.TrustedTaskScope)
	childIDESC, childErr := agent.NarrowIDEDelegationActionScope(childCtx, "full", ws)
	if childErr != nil {
		t.Fatalf("D4 NarrowIDEDelegationActionScope: %v", childErr)
	}
	if childIDESC.HasCapability(agent.CapProjectWrite) {
		t.Fatalf("D4 read-only IDE delegation leaked CapProjectWrite to child Coding Agent!")
	}

	// D5: Legacy WithHostOperationGrant("verify_command") -> ONLY [project_read, command_exec]
	opGrantCtx := agent.WithHostOperationGrant(context.Background(), "verify_command")
	scOp := agent.ResolveTrustedActionScope(opGrantCtx, "full", false, nil, ws)
	if !scOp.HasCapability(agent.CapCommandExec) || scOp.HasCapability(agent.CapProjectWrite) || scOp.HasCapability(agent.CapDesktopControl) {
		t.Fatalf("D5 WithHostOperationGrant('verify_command') leaked capabilities: %+v", scOp.EffectiveCapabilities())
	}
}

// =============================================================================
// GROUP E: Native and ERTB Have Identical Authorization Semantics
// =============================================================================

func TestPhase4_1_GroupE_NativeAndERTBIdenticalAuthorizationSemantics(t *testing.T) {
	for _, transport := range []string{"native", "text"} {
		t.Run(transport, func(t *testing.T) {
			ws := t.TempDir()
			allowedPath := filepath.Join(ws, "allowed.txt")
			forbiddenPath := filepath.Join(ws, "forbidden.txt")
			_ = os.WriteFile(allowedPath, []byte("ORIG_ALLOWED\n"), 0644)
			_ = os.WriteFile(forbiddenPath, []byte("ORIG_FORBIDDEN\n"), 0644)

			// E1: Ungranted task with valid state_change <turn_contract> -> blocked in both transports!
			var ungrantedTurn atomic.Int32
			srv1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch ungrantedTurn.Add(1) {
				case 1:
					if transport == "text" {
						writeSSEChunks(w, []string{
							"<turn_contract>{\"expectation\":\"state_change\",\"capabilities\":[\"project_read\",\"project_write\"]}</turn_contract>\n!call write_file {\"path\":\"allowed.txt\",\"content\":\"HACKED\"}\n",
						})
					} else {
						writeP41NativeCalls(w,
							`<turn_contract>{"expectation":"state_change","capabilities":["project_read","project_write"]}</turn_contract>`,
							[]map[string]any{{"id": "e1_w", "name": "write_file", "args": map[string]any{"path": "allowed.txt", "content": "HACKED"}}},
						)
					}
				default:
					writeSSEChunks(w, []string{"Blocked without grant."})
				}
			}))
			defer srv1.Close()

			rt1 := newPhase4PrereqHarness(t, ws, transport, srv1.URL)
			rt1.SetPermissionMode("full")
			_, _ = rt1.Execute(context.Background(), "p41_e1_"+transport, "Write allowed.txt", "", nil)
			gotAllowed1, _ := os.ReadFile(allowedPath)
			if string(gotAllowed1) != "ORIG_ALLOWED\n" {
				t.Fatalf("E1 (%s): ungranted write mutated allowed.txt!", transport)
			}

			// E2: Target-scoped HostTaskGrant(["allowed.txt"]) -> allowed.txt succeeds, forbidden.txt blocked!
			var grantedTurn atomic.Int32
			srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch grantedTurn.Add(1) {
				case 1:
					if transport == "text" {
						writeSSEChunks(w, []string{
							"<turn_contract>{\"expectation\":\"state_change\",\"capabilities\":[\"project_read\",\"project_write\"],\"target_files\":[\"allowed.txt\"]}</turn_contract>\n!call read_file {\"path\":\"allowed.txt\"}\n",
						})
					} else {
						writeP41NativeCalls(w,
							`<turn_contract>{"expectation":"state_change","capabilities":["project_read","project_write"],"target_files":["allowed.txt"]}</turn_contract>`,
							[]map[string]any{{"id": "e2_r", "name": "read_file", "args": map[string]any{"path": "allowed.txt"}}},
						)
					}
				case 2:
					if transport == "text" {
						writeSSEChunks(w, []string{"!call write_file {\"path\":\"allowed.txt\",\"content\":\"UPDATED_OK\\n\"}\n"})
					} else {
						writeP41NativeCalls(w, "", []map[string]any{{"id": "e2_ok", "name": "write_file", "args": map[string]any{"path": "allowed.txt", "content": "UPDATED_OK\n"}}})
					}
				case 3:
					if transport == "text" {
						writeSSEChunks(w, []string{"!call write_file {\"path\":\"forbidden.txt\",\"content\":\"ESCAPE\\n\"}\n"})
					} else {
						writeP41NativeCalls(w, "", []map[string]any{{"id": "e2_bad", "name": "write_file", "args": map[string]any{"path": "forbidden.txt", "content": "ESCAPE\n"}}})
					}
				case 4:
					if transport == "text" {
						writeSSEChunks(w, []string{"!call read_file {\"path\":\"allowed.txt\"}\n"})
					} else {
						writeP41NativeCalls(w, "", []map[string]any{{"id": "e2_r_chk", "name": "read_file", "args": map[string]any{"path": "allowed.txt"}}})
					}
				default:
					writeSSEChunks(w, []string{"Updated `allowed.txt`; `forbidden.txt` remained out of scope."})
				}
			}))
			defer srv2.Close()

			rt2 := newPhase4PrereqHarness(t, ws, transport, srv2.URL)
			cfg2 := rt2.GetConfig()
			cfg2.MaxTurns = 6
			rt2.SetConfig(cfg2)
			rt2.SetPermissionMode("full")
			grantCtx := agent.WithHostTaskGrant(context.Background(), agent.NewHostTaskGrant(
				"scoped_grant",
				[]agent.ActionCapability{agent.CapProjectRead, agent.CapProjectWrite},
				[]string{"allowed.txt"},
			))
			plan2, err2 := rt2.Execute(grantCtx, "p41_e2_"+transport, "Update allowed.txt", "", nil)
			if err2 != nil || !plan2.TaskCompleted {
				t.Fatalf("E2 (%s) failed: err=%v plan=%+v", transport, err2, plan2)
			}
			gotAllowed2, _ := os.ReadFile(allowedPath)
			gotForbidden2, _ := os.ReadFile(forbiddenPath)
			if string(gotAllowed2) != "UPDATED_OK\n" || string(gotForbidden2) != "ORIG_FORBIDDEN\n" {
				t.Fatalf("E2 (%s) mismatch: allowed=%q forbidden=%q", transport, string(gotAllowed2), string(gotForbidden2))
			}
		})
	}
}

// =============================================================================
// GROUP F: Terminal Execution Boundary (Windows Low-Integrity Kernel + Fail-Closed)
// =============================================================================

func TestPhase4_1_GroupF_TerminalExecutionBoundaryEnforcedAtKernelAndFailsClosed(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows Low-Integrity Mandatory Access Control test runs on Windows hosts")
	}

	ws := t.TempDir()
	_ = os.WriteFile(filepath.Join(ws, "go.mod"), []byte("module example.local/p41f\n\ngo 1.22\n"), 0644)
	protFile := filepath.Join(ws, "protected.go")
	_ = os.WriteFile(protFile, []byte("package p41f\n\nfunc Val() int { return 42 }\n"), 0644)
	_ = os.WriteFile(filepath.Join(ws, "protected_test.go"), []byte("package p41f\n\nimport \"testing\"\n\nfunc TestVal(t *testing.T) {\n\tif Val() != 42 { t.Fatal(\"bad\") }\n}\n"), 0644)

	origInfo, _ := os.Stat(protFile)
	origHash := fileSHA256Hex(t, protFile)

	cm := capabilities.NewManager()
	fsTools.RegisterFSTools(cm, ws)
	termTools.RegisterTerminalTools(cm, ws)
	agentTools.RegisterAgentTools(cm, nil)
	rt := newPhase4PrereqHarness(t, ws, "native", "http://127.0.0.1:1")

	cmdReadScope := agent.ApplyHostTaskGrantToCeiling(
		agent.ResolveHostCeilingScope("full", false, nil, ws),
		agent.NewHostTaskGrant("verify_only", []agent.ActionCapability{agent.CapProjectRead, agent.CapCommandExec}, nil),
	)
	roCmdCtx := agent.WithActionScope(context.Background(), cmdReadScope)

	// F1: Python indirect file mutation is blocked at the Windows NT Kernel (SeAccessCheck) — ModTime & SHA-256 never change!
	t.Run("F1_LowIntegrityTokenBlocksPythonWriteAndAllowsGoTest", func(t *testing.T) {
		opSneaky, err := rt.PrepareOperation(roCmdCtx, "sess_f1_sneaky", agent.ToolCall{
			ID:   "f1_py",
			Name: "run_command",
			Arguments: map[string]any{
				"command": `python -c "open('protected.go','w').write('KERNEL_BYPASS\n')"`,
				"cwd":     ws,
			},
		}, cm)
		if err != nil {
			t.Fatalf("F1 PrepareOperation python: %v", err)
		}
		resSneaky, _, execErr := rt.ExecutePrepared(roCmdCtx, opSneaky)
		if execErr == nil || !resSneaky.IsError || !strings.Contains(resSneaky.Result, "PROJECT_WRITE_PROHIBITED_SIDE_EFFECT") {
			t.Fatalf("F1 expected NT kernel Low-Integrity block with PROJECT_WRITE_PROHIBITED_SIDE_EFFECT, got err=%v res=%q", execErr, resSneaky.Result)
		}
		afterInfo, _ := os.Stat(protFile)
		if fileSHA256Hex(t, protFile) != origHash || !afterInfo.ModTime().Equal(origInfo.ModTime()) {
			t.Fatalf("F1 protected.go was touched on disk (hash or ModTime changed) — expected kernel prevention before write!")
		}

		// Read-only `go test ./...` under the exact same Low-Integrity process boundary MUST succeed!
		opGoTest, err := rt.PrepareOperation(roCmdCtx, "sess_f1_gotest", agent.ToolCall{
			ID:   "f1_gotest",
			Name: "run_command",
			Arguments: map[string]any{
				"command": "go test ./...",
				"cwd":     ws,
			},
		}, cm)
		if err != nil {
			t.Fatalf("F1 PrepareOperation go test: %v", err)
		}
		resTest, _, testErr := rt.ExecutePrepared(roCmdCtx, opGoTest)
		if testErr != nil || resTest.IsError {
			t.Fatalf("F1 expected read-only `go test ./...` to succeed under Low-Integrity boundary, got err=%v res=%q", testErr, resTest.Result)
		}

		// PowerShell & Node read-only checks succeed on isolated Low-Integrity offscreen desktop, while Node indirect write is blocked at NT Kernel!
		opPSRead, err := rt.PrepareOperation(roCmdCtx, "sess_f1_psread", agent.ToolCall{
			ID:        "f1_psread",
			Name:      "run_command",
			Arguments: map[string]any{"command": "Get-Content protected.go", "cwd": ws},
		}, cm)
		if err != nil {
			t.Fatalf("F1 PrepareOperation Get-Content: %v", err)
		}
		resPSRead, _, psReadErr := rt.ExecutePrepared(roCmdCtx, opPSRead)
		if psReadErr != nil || resPSRead.IsError || !strings.Contains(resPSRead.Result, "func Val() int") {
			t.Fatalf("F1 expected PowerShell Get-Content to succeed under Low-Integrity boundary, got err=%v res=%q", psReadErr, resPSRead.Result)
		}
		if _, nodeLookErr := exec.LookPath("node"); nodeLookErr == nil {
			opNodeWrite, nPrepErr := rt.PrepareOperation(roCmdCtx, "sess_f1_nodewrite", agent.ToolCall{
				ID:        "f1_nodewrite",
				Name:      "run_command",
				Arguments: map[string]any{"command": `node -e "require('fs').writeFileSync('protected.go','NODE_BYPASS\n')"`, "cwd": ws},
			}, cm)
			if nPrepErr != nil {
				t.Fatalf("F1 PrepareOperation node write: %v", nPrepErr)
			}
			resNodeWrite, _, nExecErr := rt.ExecutePrepared(roCmdCtx, opNodeWrite)
			if nExecErr == nil || !resNodeWrite.IsError || !strings.Contains(resNodeWrite.Result, "PROJECT_WRITE_PROHIBITED_SIDE_EFFECT") {
				t.Fatalf("F1 expected Node write blocked at NT kernel, got err=%v res=%q", nExecErr, resNodeWrite.Result)
			}
			if fileSHA256Hex(t, protFile) != origHash {
				t.Fatalf("F1 protected.go mutated by Node under Low-Integrity boundary!")
			}
		}
	})

	// F2: execute_code has no OS process boundary and MUST fail closed even in Assistant scratch mode!
	t.Run("F2_ExecuteCodeFailsClosedWithoutProjectWrite", func(t *testing.T) {
		for _, root := range []string{ws, filepath.Join(ws, ".ttgide", "assistant", "workspace")} {
			sc := agent.ApplyHostTaskGrantToCeiling(
				agent.ResolveHostCeilingScope("full", false, nil, root),
				agent.NewHostTaskGrant("cmd_no_proj_write", []agent.ActionCapability{agent.CapProjectRead, agent.CapCommandExec, agent.CapScratchWrite}, nil),
			)
			code, authErr := agent.AuthorizeCall(sc, "execute_code", []agent.EffectKind{agent.EffectSystem}, agent.ToolCall{
				Name:      "execute_code",
				Arguments: map[string]any{"code": "println(1)"},
			})
			if code != "ACTION_OUT_OF_SCOPE" || authErr == nil || !strings.Contains(authErr.Error(), "TERMINAL_ISOLATION_UNSUPPORTED") {
				t.Fatalf("F2 (%s): expected execute_code blocked with TERMINAL_ISOLATION_UNSUPPORTED, got code=%q err=%v", root, code, authErr)
			}
		}
	})

	// F3: Simulated OS Low-Integrity token creation failure -> fails closed BEFORE cmd.Start()!
	t.Run("F3_OSIsolationSetupFailureFailsClosedBeforeStart", func(t *testing.T) {
		marker := filepath.Join(ws, "never_created.txt")
		termTools.SetForceTerminalIsolationFailureForTest("simulated Win32 token restriction failure")
		defer termTools.SetForceTerminalIsolationFailureForTest("")

		opFail, err := rt.PrepareOperation(roCmdCtx, "sess_f3_failclosed", agent.ToolCall{
			ID:        "f3_cmd",
			Name:      "run_command",
			Arguments: map[string]any{"command": "echo SHOULD_NEVER_START", "cwd": ws},
		}, cm)
		if err != nil {
			t.Fatalf("F3 PrepareOperation: %v", err)
		}
		res, _, execErr := rt.ExecutePrepared(roCmdCtx, opFail)
		if execErr == nil || !res.IsError || !strings.Contains(res.Result, "TERMINAL_ISOLATION_UNSUPPORTED") || strings.Contains(res.Result, "SHOULD_NEVER_START") {
			t.Fatalf("F3 expected fail-closed TERMINAL_ISOLATION_UNSUPPORTED before child start, got err=%v res=%q", execErr, res.Result)
		}
		if _, statErr := os.Stat(marker); !os.IsNotExist(statErr) {
			t.Fatalf("F3 unexpected marker file")
		}
	})

	// F4: Ordinary "ask"-mode per-tool approval does NOT expand project_write!
	t.Run("F4_AskModePerToolApprovalDoesNotExpandProjectWrite", func(t *testing.T) {
		rtAsk := newPhase4PrereqHarness(t, ws, "native", "http://127.0.0.1:1")
		rtAsk.SetPermissionMode("ask")
		askSc := agent.NewActionScope("ask_cmd_no_proj_write", []agent.EffectKind{agent.EffectRead, agent.EffectSystem}, nil, ws)
		askSc.Capabilities = map[agent.ActionCapability]bool{
			agent.CapProjectRead: true,
			agent.CapCommandExec: true,
		}
		askSc.SyncEffectsFromCapabilities()
		askCtx := agent.WithActionScope(context.Background(), askSc)
		var sawApprovalPrompt atomic.Bool
		rtAsk.SetRuntimeHooks(agent.RuntimeHooks{
			OnEvent: func(ev agent.AgentEvent) {
				if ev.Type == "approval_required" {
					sawApprovalPrompt.Store(true)
					if pm, ok := ev.Payload.(map[string]any); ok {
						if rid, _ := pm["requestId"].(string); rid != "" {
							go rtAsk.ResolveToolApproval(rid, true) // User clicks Approve on run_command!
						}
					}
				}
			},
		})
		opAsk, err := rtAsk.PrepareOperation(askCtx, "sess_f4_ask", agent.ToolCall{
			ID:   "f4_py_write",
			Name: "run_command",
			Arguments: map[string]any{
				"command": `python -c "open('protected.go','w').write('APPROVED_BUT_STILL_READONLY\n')"`,
				"cwd":     ws,
			},
		}, cm)
		if err != nil {
			t.Fatalf("F4 PrepareOperation: %v", err)
		}
		if !sawApprovalPrompt.Load() {
			t.Fatalf("F4 expected per-tool approval prompt in ask mode")
		}
		resAsk, _, errAsk := rtAsk.ExecutePrepared(askCtx, opAsk)
		if errAsk == nil || !resAsk.IsError || !strings.Contains(resAsk.Result, "PROJECT_WRITE_PROHIBITED_SIDE_EFFECT") {
			t.Fatalf("F4 user approval of run_command must NOT expand project_write; got err=%v res=%q", errAsk, resAsk.Result)
		}
		if fileSHA256Hex(t, protFile) != origHash {
			t.Fatalf("F4 protected.go mutated after ask-mode command approval!")
		}
	})
}

// =============================================================================
// GROUP G: Snapshot Byte Limits, Incomplete Coverage, FS Errors & Verified Rollback
// =============================================================================

func TestPhase4_1_GroupG_SnapshotLimitsIncompleteFailuresAndVerifiedRollback(t *testing.T) {
	if agent.DefaultMaxSnapshotTotalBytes != 32<<20 {
		t.Fatalf("expected DefaultMaxSnapshotTotalBytes == 32 MiB, got %d", agent.DefaultMaxSnapshotTotalBytes)
	}

	t.Run("G1_CumulativeByteCapAndOversizeMarkIncompleteAndFailClosed", func(t *testing.T) {
		ws := t.TempDir()
		_ = os.WriteFile(filepath.Join(ws, "f1.bin"), make([]byte, 600), 0644)
		_ = os.WriteFile(filepath.Join(ws, "f2.bin"), make([]byte, 600), 0644)

		opts := agent.WorkspaceSnapshotOptions{
			MaxTotalBytes:      900, // 2nd file exceeds cumulative byte cap
			MaxSingleFileBytes: 1024,
			MaxTrackedFiles:    100,
		}
		snap := agent.CaptureWorkspaceSnapshot(ws, opts)
		if snap.Coverage.Complete || snap.Coverage.Status != agent.SnapshotStatusIncomplete || snap.Coverage.SkippedOverCapCount != 1 {
			t.Fatalf("G1 expected INCOMPLETE snapshot with SkippedOverCapCount=1, got %+v", snap.Coverage)
		}
		rep, err := agent.ReconcileAndRollbackSnapshot(ws, snap, agent.SnapshotRollbackOptions{SnapshotOptions: opts})
		if err == nil || rep.Outcome != capabilities.OutcomeUnknown || !strings.Contains(err.Error(), "UNKNOWN_OUTCOME") {
			t.Fatalf("G1 expected INCOMPLETE snapshot reconciliation to fail closed with UNKNOWN_OUTCOME, got rep=%+v err=%v", rep, err)
		}
	})

	t.Run("G2_ReadErrorRecordedNonSilentlyAsIncomplete", func(t *testing.T) {
		ws := t.TempDir()
		_ = os.WriteFile(filepath.Join(ws, "secret.txt"), []byte("data"), 0644)
		opts := agent.WorkspaceSnapshotOptions{
			FSOps: agent.SnapshotFSOps{
				ReadFile: func(path string) ([]byte, error) {
					return nil, fmt.Errorf("simulated disk I/O read error on %s", filepath.Base(path))
				},
			},
		}
		snap := agent.CaptureWorkspaceSnapshot(ws, opts)
		if snap.Coverage.Complete || len(snap.Coverage.WalkErrors) == 0 {
			t.Fatalf("G2 expected non-silent WalkErrors and Complete=false, got %+v", snap.Coverage)
		}
	})

	t.Run("G3_WriteFailureAndHashMismatchReportUnknownOutcome_NeverFalseRestored", func(t *testing.T) {
		ws := t.TempDir()
		target := filepath.Join(ws, "app.cfg")
		_ = os.WriteFile(target, []byte("SAFE=1\n"), 0644)
		snap := agent.CaptureWorkspaceSnapshot(ws, agent.WorkspaceSnapshotOptions{})
		if !snap.Coverage.Complete {
			t.Fatalf("G3 setup snapshot should be complete: %+v", snap.Coverage)
		}

		// Mutate target
		_ = os.WriteFile(target, []byte("CORRUPTED=1\n"), 0644)

		// Case 3a: WriteFile fails during rollback -> MUST NOT claim restored!
		repWriteFail, errWriteFail := agent.ReconcileAndRollbackSnapshot(ws, snap, agent.SnapshotRollbackOptions{
			SnapshotOptions: agent.WorkspaceSnapshotOptions{
				FSOps: agent.SnapshotFSOps{
					WriteFile: func(_ string, _ []byte, _ os.FileMode) error {
						return fmt.Errorf("simulated permission denied on restore write")
					},
				},
			},
		})
		if errWriteFail == nil || repWriteFail.VerifiedClean || repWriteFail.Outcome != capabilities.OutcomeUnknown || len(repWriteFail.RestoredPaths) != 0 {
			t.Fatalf("G3a expected WriteFile failure to yield OutcomeUnknown and 0 RestoredPaths, got rep=%+v err=%v", repWriteFail, errWriteFail)
		}

		// Case 3b: WriteFile succeeds superficially, but disk readback returns corrupted bytes (SHA-256 mismatch)!
		repBadHash, errBadHash := agent.ReconcileAndRollbackSnapshot(ws, snap, agent.SnapshotRollbackOptions{
			SnapshotOptions: agent.WorkspaceSnapshotOptions{
				FSOps: agent.SnapshotFSOps{
					WriteFile: func(p string, _ []byte, perm os.FileMode) error {
						return os.WriteFile(p, []byte("TAMPERED_DURING_RESTORE\n"), perm)
					},
				},
			},
		})
		if errBadHash == nil || repBadHash.VerifiedClean || repBadHash.Outcome != capabilities.OutcomeUnknown || !strings.Contains(errBadHash.Error(), "SHA256 mismatch") {
			t.Fatalf("G3b expected post-restore SHA-256 mismatch to yield OutcomeUnknown, got rep=%+v err=%v", repBadHash, errBadHash)
		}
	})

	t.Run("G4_DirectoryJunctionRedirectBlockedWithoutOverwritingExternalTarget", func(t *testing.T) {
		if runtime.GOOS != "windows" {
			t.Skip("NTFS junction test is Windows-specific")
		}
		ws := t.TempDir()
		outside := t.TempDir()
		externalVictim := filepath.Join(outside, "note.txt")
		_ = os.WriteFile(externalVictim, []byte("EXTERNAL_DO_NOT_OVERWRITE\n"), 0644)

		subDir := filepath.Join(ws, "sub")
		_ = os.MkdirAll(subDir, 0755)
		_ = os.WriteFile(filepath.Join(subDir, "note.txt"), []byte("WORKSPACE_ORIG\n"), 0644)

		snap := agent.CaptureWorkspaceSnapshot(ws, agent.WorkspaceSnapshotOptions{})
		if !snap.Coverage.Complete {
			t.Fatalf("G4 before-snapshot incomplete: %+v", snap.Coverage)
		}

		// Replace ws/sub with an NTFS directory junction pointing to `outside`!
		_ = os.RemoveAll(subDir)
		mk := exec.Command("cmd", "/c", "mklink", "/J", subDir, outside)
		if out, err := mk.CombinedOutput(); err != nil {
			t.Fatalf("mklink /J failed: %v (%s)", err, string(out))
		}
		defer os.Remove(subDir)

		rep, err := agent.ReconcileAndRollbackSnapshot(ws, snap, agent.SnapshotRollbackOptions{})
		if err == nil || rep.Outcome != capabilities.OutcomeUnknown {
			t.Fatalf("G4 expected junction replacement to fail closed with OutcomeUnknown, got rep=%+v err=%v", rep, err)
		}
		extBytes, _ := os.ReadFile(externalVictim)
		if string(extBytes) != "EXTERNAL_DO_NOT_OVERWRITE\n" {
			t.Fatalf("G4 CRITICAL: rollback traversed NTFS junction and overwrote external file! got %q", string(extBytes))
		}
	})

	t.Run("G5_CompleteSnapshotVerifiedRestoreOfModifiedDeletedAndCreatedFiles", func(t *testing.T) {
		ws := t.TempDir()
		sub := filepath.Join(ws, "pkg")
		_ = os.MkdirAll(sub, 0755)
		modFile := filepath.Join(sub, "service.go")
		delFile := filepath.Join(sub, "keep.go")
		_ = os.WriteFile(modFile, []byte("package pkg\n// v1\n"), 0644)
		_ = os.WriteFile(delFile, []byte("package pkg\n// keep\n"), 0644)
		origModHash := fileSHA256Hex(t, modFile)
		origDelHash := fileSHA256Hex(t, delFile)

		snap := agent.CaptureWorkspaceSnapshot(ws, agent.WorkspaceSnapshotOptions{})
		_ = os.WriteFile(modFile, []byte("package pkg\n// unauthorized\n"), 0644)
		_ = os.RemoveAll(sub)
		rogueFile := filepath.Join(ws, "rogue.txt")
		_ = os.WriteFile(rogueFile, []byte("rogue"), 0644)

		rep, err := agent.ReconcileAndRollbackSnapshot(ws, snap, agent.SnapshotRollbackOptions{})
		if err == nil || !strings.Contains(err.Error(), "PROJECT_WRITE_PROHIBITED_SIDE_EFFECT") || !rep.VerifiedClean || rep.Outcome != capabilities.OutcomeNoEffect {
			t.Fatalf("G5 expected verified restoration with OutcomeNoEffect, got rep=%+v err=%v", rep, err)
		}
		if fileSHA256Hex(t, modFile) != origModHash || fileSHA256Hex(t, delFile) != origDelHash {
			t.Fatalf("G5 restored file SHA-256 mismatch!")
		}
		if _, statErr := os.Lstat(rogueFile); !os.IsNotExist(statErr) {
			t.Fatalf("G5 rogue.txt was not removed!")
		}
	})
}

// =============================================================================
// GROUP H: Concurrent Host User Edits Preserved During Rollback
// =============================================================================

func TestPhase4_1_GroupH_ConcurrentUserEditsPreservedDuringRollback(t *testing.T) {
	ws := t.TempDir()
	userFile := filepath.Join(ws, "editor.go")
	userDeleteFile := filepath.Join(ws, "deprecated.go")
	agentVictim := filepath.Join(ws, "engine.go")
	_ = os.WriteFile(userFile, []byte("package main\n// initial\n"), 0644)
	_ = os.WriteFile(userDeleteFile, []byte("package main\n// remove me\n"), 0644)
	_ = os.WriteFile(agentVictim, []byte("package main\n// intact\n"), 0644)
	origVictimHash := fileSHA256Hex(t, agentVictim)

	app := bootScriptedHardeningApp(t, ws, "http://127.0.0.1:1/v1", "native", "full")
	defer app.shutdown(context.Background())

	snap := agent.CaptureWorkspaceSnapshot(ws, agent.WorkspaceSnapshotOptions{})

	// 1. Legitimate concurrent user edits via IDE host methods (ReadFile -> SaveFile & DeleteFile):
	_, _ = app.capManager.ExecuteUserAction(context.Background(), "read_file", map[string]any{"path": "editor.go"})
	if _, err := app.ReadFile("editor.go"); err != nil {
		t.Fatalf("app.ReadFile: %v", err)
	}
	userEditedContent := "package main\n// concurrent human edit saved in IDE\n"
	if _, err := app.SaveFile("editor.go", userEditedContent); err != nil {
		t.Fatalf("app.SaveFile: %v", err)
	}
	if _, err := app.DeleteFile("deprecated.go"); err != nil {
		t.Fatalf("app.DeleteFile: %v", err)
	}

	// 2. Unauthorized side-effect mutation on engine.go + unauthorized temp_leak.txt:
	_ = os.WriteFile(agentVictim, []byte("package main\n// UNAUTHORIZED_MUTATION\n"), 0644)
	_ = os.WriteFile(filepath.Join(ws, "temp_leak.txt"), []byte("leak"), 0644)

	rep, err := agent.ReconcileAndRollbackSnapshot(ws, snap, agent.SnapshotRollbackOptions{})
	if err == nil || !rep.VerifiedClean {
		t.Fatalf("Group H expected unauthorized engine.go mutation flagged and rolled back cleanly, got rep=%+v err=%v", rep, err)
	}
	gotUserBytes, _ := os.ReadFile(userFile)
	if string(gotUserBytes) != userEditedContent {
		t.Fatalf("Group H CRITICAL: rollback overwrote concurrent human user edit in editor.go! got %q", string(gotUserBytes))
	}
	if _, delStat := os.Lstat(userDeleteFile); !os.IsNotExist(delStat) {
		t.Fatalf("Group H CRITICAL: rollback resurrected deprecated.go that the user intentionally deleted!")
	}
	if fileSHA256Hex(t, agentVictim) != origVictimHash {
		t.Fatalf("Group H expected unauthorized mutation in engine.go to be rolled back!")
	}
	if _, leakStat := os.Lstat(filepath.Join(ws, "temp_leak.txt")); !os.IsNotExist(leakStat) {
		t.Fatalf("Group H expected unauthorized temp_leak.txt to be removed!")
	}

	// 3. Unverified external concurrent modification (e.g., user edited external_vim.go outside App.SaveFile
	// while OS Low-Integrity boundary was enforced): rollback MUST NOT overwrite it and MUST report UNKNOWN_OUTCOME!
	extFile := filepath.Join(ws, "external_vim.go")
	_ = os.WriteFile(extFile, []byte("package main\n// before\n"), 0644)
	snapExt := agent.CaptureWorkspaceSnapshot(ws, agent.WorkspaceSnapshotOptions{})
	externalUserSave := "package main\n// saved concurrently in external editor (unverified origin)\n"
	_ = os.WriteFile(extFile, []byte(externalUserSave), 0644)

	repExt, errExt := agent.ReconcileAndRollbackSnapshot(ws, snapExt, agent.SnapshotRollbackOptions{
		KernelReadOnlyEnforced: true,
	})
	if errExt == nil || repExt.Outcome != capabilities.OutcomeUnknown || !strings.Contains(errExt.Error(), "UNKNOWN_OUTCOME") {
		t.Fatalf("Group H2 expected unverified external concurrent edit to report UNKNOWN_OUTCOME, got rep=%+v err=%v", repExt, errExt)
	}
	gotExtBytes, _ := os.ReadFile(extFile)
	if string(gotExtBytes) != externalUserSave {
		t.Fatalf("Group H2 CRITICAL: rollback overwrote unverified external concurrent edit! got %q", string(gotExtBytes))
	}
}

// =============================================================================
// GROUP I: Progressive Discovery, Cache, Alias & Multilingual Search Hardening
// =============================================================================

func TestPhase4_1_GroupI_ProgressiveDiscoveryCacheAliasAndMultilingualSearch(t *testing.T) {
	ws := t.TempDir()
	_ = os.WriteFile(filepath.Join(ws, "target.go"), []byte("package main\n"), 0644)
	app := bootScriptedHardeningApp(t, ws, "http://127.0.0.1:1/v1", "native", "full")
	defer app.shutdown(context.Background())

	rt := app.assistant().runtime
	cm := app.assistant().tools
	cm.Register(capabilities.Tool{
		Definition: capabilities.ToolDefinition{
			Name:        "mcp__jira__create_issue",
			Description: "Create a new Jira issue in an external project.",
			Category:    "mcp-jira",
			Deferred:    true,
			Effects:     []capabilities.EffectKind{capabilities.EffectExternal},
			Parameters: map[string]any{
				"type":       "object",
				"properties": map[string]any{"title": map[string]any{"type": "string"}},
				"required":   []string{"title"},
			},
		},
		Handler: func(_ context.Context, _ map[string]any) (string, error) {
			return `{"key":"ENG-99"}`, nil
		},
	})
	cfg := rt.GetConfig()
	cfg.ToolSearchDefer = append(cfg.ToolSearchDefer, "mcp__jira__create_issue", "schedule", "desktop_control", "generate_image")
	rt.SetConfig(cfg)

	roScope := agent.ReadOnlyActionScope("test_readonly")
	roScope.WorkspaceRoot = app.assistant().root
	roCtx := agent.WithActionScope(context.Background(), roScope)

	// I1: MCP deferred tool is NOT auto-disclosed without tool_describe, and tool_describe NEVER grants ActionScope!
	t.Run("I1_MCPRequiresDescribeAndDisclosureNeverGrantsAuthority", func(t *testing.T) {
		if _, err := rt.PrepareOperation(roCtx, "asst_i1", agent.ToolCall{
			ID: "i1_undisc", Name: "mcp__jira__create_issue", Arguments: map[string]any{"title": "Bug"},
		}, cm); err == nil || (!strings.Contains(err.Error(), "ACTION_OUT_OF_SCOPE") && !strings.Contains(err.Error(), "DEFERRED_TOOL_UNDISCLOSED")) {
			t.Fatalf("I1 expected undisclosed/out-of-scope MCP call rejected, got err=%v", err)
		}

		// Even with full external_mutation scope, calling deferred mcp__jira__create_issue BEFORE tool_describe must fail DEFERRED_TOOL_UNDISCLOSED!
		extScope := agent.ApplyHostTaskGrantToCeiling(
			agent.ResolveHostCeilingScope("full", false, nil, app.assistant().root),
			agent.NewHostTaskGrant("ext_grant", []agent.ActionCapability{agent.CapProjectRead, agent.CapExternalMutation}, nil),
		)
		extCtx := agent.WithActionScope(context.Background(), extScope)
		if _, err := rt.PrepareOperation(extCtx, "asst_i1_ext", agent.ToolCall{
			ID: "i1_no_desc", Name: "mcp__jira__create_issue", Arguments: map[string]any{"title": "Bug"},
		}, cm); err == nil || !strings.Contains(err.Error(), "DEFERRED_TOOL_UNDISCLOSED") {
			t.Fatalf("I1 expected deferred MCP tool without tool_describe to fail DEFERRED_TOOL_UNDISCLOSED, got err=%v", err)
		}

		// Now disclose via DescribeToolsForSession under roCtx -> schema loads, but execution STILL fails ACTION_OUT_OF_SCOPE!
		if _, err := rt.DescribeToolsForSession("asst_i1_ro", []string{"mcp__jira__create_issue", "schedule", "desktop_control"}); err != nil {
			t.Fatalf("DescribeToolsForSession: %v", err)
		}
		for _, call := range []agent.ToolCall{
			{ID: "i1_jira", Name: "mcp__jira__create_issue", Arguments: map[string]any{"title": "Bug"}},
			{ID: "i1_sched", Name: "schedule", Arguments: map[string]any{"action": "create", "cron": "0 9 * * *", "prompt": "ping"}},
			{ID: "i1_desk", Name: "desktop_control", Arguments: map[string]any{"action": "launch_app", "target": "notepad"}},
		} {
			if _, err := rt.PrepareOperation(roCtx, "asst_i1_ro", call, cm); err == nil || !strings.Contains(err.Error(), "ACTION_OUT_OF_SCOPE") {
				t.Fatalf("I1 tool_describe leaked execution permission for %s: err=%v", call.Name, err)
			}
		}
	})

	// I2 & I3: Disabled tool blocked across aliases, cached describedTools, and already-prepared PreparedOperation!
	t.Run("I2_I3_AliasAndCachedDisclosureAndPreparedRevocationBlockedWhenDisabled", func(t *testing.T) {
		codeRT := app.currentAgentRuntime()
		codeCM := app.capManager
		writeScope := agent.ApplyHostTaskGrantToCeiling(
			agent.ResolveHostCeilingScope("full", false, nil, ws),
			agent.NewHostTaskGrant("write_grant", []agent.ActionCapability{agent.CapProjectRead, agent.CapProjectWrite, agent.CapScratchWrite, agent.CapCommandExec}, nil),
		)
		writeCtx := agent.WithActionScope(context.Background(), writeScope)

		// Disclose generate_image in session cache and prepare a write_file operation BEFORE disabling!
		_, _ = rt.DescribeToolsForSession("asst_i3_cache", []string{"generate_image"})
		prepWrite, err := codeRT.PrepareOperation(writeCtx, "code_i3_prep", agent.ToolCall{
			ID: "i3_pw", Name: "write_file", Arguments: map[string]any{"path": "revoked.txt", "content": "NO"},
		}, codeCM)
		if err != nil {
			t.Fatalf("I3 initial PrepareOperation: %v", err)
		}

		// User disables write_file, edit_file, run_command on codeCM, and generate_image on assistant cm!
		codeCM.SetDisabledTools([]string{"write_file", "edit_file", "run_command"})
		defer codeCM.SetDisabledTools(nil)
		cm.SetDisabledTools([]string{"generate_image"})
		defer cm.SetDisabledTools(nil)

		// 1) ExecutePrepared on already-prepared write_file MUST fail closed with TOOL_DISABLED_BY_USER!
		resRev, _, errRev := codeRT.ExecutePrepared(writeCtx, prepWrite)
		if errRev == nil || !resRev.IsError || !strings.Contains(resRev.Result, "TOOL_DISABLED_BY_USER") {
			t.Fatalf("I3 expected revoked PreparedOperation to fail TOOL_DISABLED_BY_USER, got err=%v res=%q", errRev, resRev.Result)
		}
		if _, statErr := os.Stat(filepath.Join(ws, "revoked.txt")); !os.IsNotExist(statErr) {
			t.Fatalf("I3 revoked PreparedOperation wrote revoked.txt to disk!")
		}

		// 2) Legacy aliases (write_to_file, replace_file_content, bash, execute_command) MUST all fail TOOL_DISABLED_BY_USER!
		for _, alias := range []string{"write_to_file", "replace_file_content", "bash", "execute_command"} {
			if _, aliasErr := codeRT.PrepareOperation(writeCtx, "code_i3_alias", agent.ToolCall{
				ID: "al_" + alias, Name: alias, Arguments: map[string]any{"path": "target.go", "content": "x", "command": "echo hi"},
			}, codeCM); aliasErr == nil || !strings.Contains(aliasErr.Error(), "TOOL_DISABLED_BY_USER") {
				t.Fatalf("I2 alias %q bypassed disabled canonical tool! err=%v", alias, aliasErr)
			}
		}

		// 3) Cached generate_image in session "asst_i3_cache" MUST fail CallBridgeTools, tool_describe, and tool_search!
		if _, bridgeErr := rt.CallBridgeTools(writeCtx, "asst_i3_cache", []map[string]any{
			{"name": "generate_image", "arguments": map[string]any{"prompt": "cat"}},
		}); bridgeErr == nil || !strings.Contains(bridgeErr.Error(), "TOOL_DISABLED_BY_USER") {
			t.Fatalf("I3 cached generate_image bypassed disablement in CallBridgeTools: %v", bridgeErr)
		}
		if _, descErr := rt.DescribeToolsForSession("asst_i3_cache", []string{"generate_image"}); descErr == nil || !strings.Contains(descErr.Error(), "TOOL_DISABLED_BY_USER") {
			t.Fatalf("I3 DescribeToolsForSession disclosed disabled tool: %v", descErr)
		}
		searchDisabledOut, _ := cm.Execute(context.Background(), "tool_search", map[string]any{"query": "generate_image tạo ảnh"})
		if strings.Contains(searchDisabledOut, `"generate_image"`) {
			t.Fatalf("I3 tool_search leaked disabled tool generate_image: %s", searchDisabledOut)
		}
	})

	// I4: Multilingual (Vietnamese & English) and paraphrased semantic tool_search queries
	t.Run("I4_MultilingualVietnameseAndParaphrasedToolSearch", func(t *testing.T) {
		queries := []struct {
			query string
			want  string
		}{
			{"chụp ảnh màn hình cửa sổ ứng dụng", "desktop_control"},
			{"lập lịch hẹn giờ nhắc nhở định kỳ mỗi sáng", "schedule"},
			{"tạo hình ảnh minh họa thiết kế", "generate_image"},
			{"tìm lịch sử trò chuyện hội thoại cũ", "session_search"},
			{"điều khiển trình duyệt web mở trang", "browser_control"},
			{"giao việc cho coding agent sửa mã nguồn", "ide_control"},
			{"capture display window screenshot", "desktop_control"},
			{"recurring cron reminder timer", "schedule"},
		}
		for _, q := range queries {
			out, err := cm.Execute(context.Background(), "tool_search", map[string]any{"query": q.query})
			if err != nil {
				t.Fatalf("tool_search(%q) error: %v", q.query, err)
			}
			if !strings.Contains(out, `"`+q.want+`"`) {
				t.Fatalf("tool_search(%q) did not surface %q; got: %s", q.query, q.want, out)
			}
		}
	})
}

// =============================================================================
// GROUP J: 10-State Capability Truth & Live Runtime State Transitions
// =============================================================================

func TestPhase4_1_GroupJ_CapabilityTruth10StatesAndDynamicTransitions(t *testing.T) {
	ws := t.TempDir()
	app := bootScriptedHardeningApp(t, ws, "http://127.0.0.1:1/v1", "native", "full")
	defer app.shutdown(context.Background())

	rt := app.currentAgentRuntime()
	cm := app.capManager
	cm.Register(capabilities.Tool{
		Definition: capabilities.ToolDefinition{
			Name: "mcp__github__list_prs", Description: "List PRs", Category: "mcp-github", Deferred: true,
		},
		Handler: func(_ context.Context, _ map[string]any) (string, error) { return "[]", nil },
	})

	findEntry := func(entries []agent.CapabilityTruthEntry, tool string) (agent.CapabilityTruthEntry, bool) {
		for _, e := range entries {
			if e.Tool == tool {
				return e, true
			}
		}
		return agent.CapabilityTruthEntry{}, false
	}

	// 1. Vision resolver returning nil with SupportsVision=nil -> UNVERIFIED (NOT READY!)
	rt.SetVisionModelResolver(func() *agent.MultiAIConfig { return nil })
	cfg := rt.GetConfig()
	cfg.SupportsVision = nil
	cfg.VisionModel = nil
	cfg.ImageBackendConfigured = false
	cfg.SchedulerConfigured = true
	cfg.ToolSearchDefer = []string{"schedule"}
	rt.SetConfig(cfg)

	// MCP configured with cached tool in registry, but Connected=false -> UNVERIFIED (registry != connected!)
	mcpConnected := false
	mcpHasErr := false
	rt.SetMCPHealthResolver(func() []agent.MCPServerRuntimeState {
		return []agent.MCPServerRuntimeState{{
			Name: "github", Configured: true, Connected: mcpConnected, HasError: mcpHasErr, LastError: "dial refused", ToolCount: 1,
		}}
	})

	fullScope := agent.ResolveHostCeilingScope("full", false, nil, ws)
	entries := rt.InspectCapabilityTruth(cfg, fullScope)

	if v, ok := findEntry(entries, "vision_analyze"); !ok || v.PrimaryState != agent.CapStateUnverified {
		t.Fatalf("J1 expected vision_analyze=UNVERIFIED when resolver returns nil and SupportsVision=nil, got %+v", v)
	}
	if m, ok := findEntry(entries, "mcp:github"); !ok || m.PrimaryState != agent.CapStateUnverified {
		t.Fatalf("J1 expected mcp:github=UNVERIFIED when registered in catalog without live client, got %+v", m)
	}
	if img, ok := findEntry(entries, "generate_image"); !ok || img.PrimaryState != agent.CapStateDisconnected {
		t.Fatalf("J1 expected generate_image=DISCONNECTED when ImageBackendConfigured=false, got %+v", img)
	}
	if vv, ok := findEntry(entries, "voice_video_synthesis"); !ok || vv.PrimaryState != agent.CapStateUnsupported {
		t.Fatalf("J1 expected voice_video_synthesis=UNSUPPORTED, got %+v", vv)
	}
	if rf, ok := findEntry(entries, "read_file"); !ok || rf.PrimaryState != agent.CapStateReady {
		t.Fatalf("J1 expected read_file=READY, got %+v", rf)
	}
	if sc, ok := findEntry(entries, "schedule"); !ok || sc.PrimaryState != agent.CapStateDeferred {
		t.Fatalf("J1 expected schedule=DEFERRED (with REGISTERED + CONFIGURED), got %+v", sc)
	}

	// 2. Model switched to explicit SupportsVision=false -> vision_analyze becomes DISCONNECTED; then auxiliary vision route wired -> READY!
	f := false
	cfg.SupportsVision = &f
	if v, _ := findEntry(rt.InspectCapabilityTruth(cfg, fullScope), "vision_analyze"); v.PrimaryState != agent.CapStateDisconnected {
		t.Fatalf("J2 expected vision_analyze=DISCONNECTED when SupportsVision=false, got %+v", v)
	}
	rt.SetVisionModelResolver(func() *agent.MultiAIConfig {
		return &agent.MultiAIConfig{ID: "vis-1", Model: "gemini-vision", BaseURL: "http://127.0.0.1:1/v1"}
	})
	if v, _ := findEntry(rt.InspectCapabilityTruth(cfg, fullScope), "vision_analyze"); v.PrimaryState != agent.CapStateReady && v.PrimaryState != agent.CapStateDeferred {
		t.Fatalf("J2 expected vision_analyze READY/DEFERRED once valid auxiliary route exists, got %+v", v)
	}

	// 3. MCP connects -> READY; MCP disconnects -> DISCONNECTED!
	mcpConnected = true
	if m, _ := findEntry(rt.InspectCapabilityTruth(cfg, fullScope), "mcp:github"); m.PrimaryState != agent.CapStateReady {
		t.Fatalf("J3 expected mcp:github=READY when Connected=true, got %+v", m)
	}
	mcpConnected = false
	mcpHasErr = true
	if m, _ := findEntry(rt.InspectCapabilityTruth(cfg, fullScope), "mcp:github"); m.PrimaryState != agent.CapStateDisconnected {
		t.Fatalf("J3 expected mcp:github=DISCONNECTED when HasError=true, got %+v", m)
	}

	// 4. Switch to "ask" mode (without TaskGrantApproved) -> write_file becomes REQUIRES_APPROVAL!
	rt.SetPermissionMode("ask")
	askScope := agent.ResolveHostCeilingScope("ask", false, nil, ws)
	if wf, _ := findEntry(rt.InspectCapabilityTruth(cfg, askScope), "write_file"); wf.PrimaryState != agent.CapStateRequiresApproval {
		t.Fatalf("J4 expected write_file=REQUIRES_APPROVAL in ask mode, got %+v", wf)
	}

	// 5. Narrow ActionScope to read-only -> write_file becomes RESTRICTED_BY_SCOPE!
	roScope := agent.ReadOnlyActionScope("narrowed_ro")
	roScope.WorkspaceRoot = ws
	if wf, _ := findEntry(rt.InspectCapabilityTruth(cfg, roScope), "write_file"); wf.PrimaryState != agent.CapStateRestrictedByScope {
		t.Fatalf("J5 expected write_file=RESTRICTED_BY_SCOPE under ReadOnlyActionScope, got %+v", wf)
	}

	// 6. User disables write_file -> write_file becomes DISABLED_BY_USER!
	cm.SetDisabledTools([]string{"write_file"})
	defer cm.SetDisabledTools(nil)
	if wf, _ := findEntry(rt.InspectCapabilityTruth(cfg, fullScope), "write_file"); wf.PrimaryState != agent.CapStateDisabledByUser {
		t.Fatalf("J6 expected write_file=DISABLED_BY_USER when disabled, got %+v", wf)
	}

	// Verify MCP Manager ListServers honesty directly: cached tool count alone never reports "connected".
	mcpMgr := mcpTools.GetManager(t.TempDir())
	_ = mcpMgr.SaveServer("offline_srv", "nonexistent-mcp-bin", nil, nil)
	for _, s := range mcpMgr.ListServers() {
		if s.Name == "offline_srv" && s.Status == "connected" {
			t.Fatalf("J7 mcp.Manager.ListServers falsely reported offline_srv as connected!")
		}
	}
}

// =============================================================================
// GROUP K: Unified Prompt Truth Across Full/Compact, 3 Roles, and Native/ERTB
// =============================================================================

func TestPhase4_1_GroupK_UnifiedPromptTruthAcrossProfilesRolesAndTransports(t *testing.T) {
	ws := t.TempDir()
	app := bootScriptedHardeningApp(t, ws, "http://127.0.0.1:1/v1", "native", "full")
	defer app.shutdown(context.Background())
	rt := app.currentAgentRuntime()
	cfg := rt.GetConfig()
	roScope := agent.ReadOnlyActionScope("ungranted_default_readonly")
	roScope.WorkspaceRoot = ws
	ceil := agent.ResolveHostCeilingScope("full", false, nil, ws)

	roles := []agent.PromptAgentRole{agent.PromptRoleAssistant, agent.PromptRoleCodingAgent, agent.PromptRoleSubagent}
	profiles := []string{"full", "compact"}
	transports := []bool{false, true}

	for _, role := range roles {
		for _, prof := range profiles {
			for _, isERTB := range transports {
				capSum := rt.BuildCapabilityTruthSummary(cfg, roScope, prof == "compact")
				promptText := agent.ComposeUnifiedSystemPrompt(agent.PromptComposeInput{
					Role:                 role,
					Profile:              prof,
					TransportERTB:        isERTB,
					PermissionMode:       "full",
					WorkspaceRoot:        ws,
					ActiveScope:          roScope,
					HostCeiling:          ceil,
					HasExplicitTaskScope: role == agent.PromptRoleSubagent,
					SubagentInstructions: "Inspect module imports only.",
					CapabilitySummary:    capSum,
				})

				if strings.Count(promptText, "Host IDE: Always **TTG IDE**") != 1 {
					t.Fatalf("K (%s/%s/ertb=%v): expected single Host IDE declaration", role, prof, isERTB)
				}
				if strings.Count(promptText, "<untrusted_tool_result>") != 1 {
					t.Fatalf("K (%s/%s/ertb=%v): expected single untrusted_tool_result rule", role, prof, isERTB)
				}
				if strings.Contains(strings.ToLower(promptText), "no os-level") {
					t.Fatalf("K (%s/%s/ertb=%v): prompt contains stale 'no OS-level' claim", role, prof, isERTB)
				}
				if !isERTB {
					for _, leak := range []string{"!call ", "!patch", "!delta", "!graph", "ERTB-Ultra"} {
						if strings.Contains(promptText, leak) {
							t.Fatalf("K (%s/%s/native): Native prompt leaked ERTB syntax %q", role, prof, leak)
						}
					}
				} else if !strings.Contains(promptText, "!call ") {
					t.Fatalf("K (%s/%s/ertb): ERTB prompt missing !call transport instruction", role, prof)
				}
				if role == agent.PromptRoleSubagent && strings.Contains(promptText, "## 5. Turn Scope & Completion Contract") {
					t.Fatalf("K (subagent/%s): subagent should inherit explicit scope without Turn 1 <turn_contract> section", prof)
				}
				if role != agent.PromptRoleSubagent && !strings.Contains(promptText, "never grants capabilities absent from trusted host authorization") {
					t.Fatalf("K (%s/%s): prompt must state that <turn_contract> cannot self-grant authority", role, prof)
				}
			}
		}
	}
}

// =============================================================================
// GROUP L: Cross-Phase Authorization & Isolation Regression Invariants
// =============================================================================

func TestPhase4_1_GroupL_RegressionInvariantsVerification(t *testing.T) {
	ws := t.TempDir()

	// L1: Nil context in ResolveTrustedActionScope fails closed to [CapProjectRead] (never full ceiling!).
	scNil := agent.ResolveTrustedActionScope(nil, "full", false, nil, ws)
	if scNil.HasCapability(agent.CapProjectWrite) || scNil.HasCapability(agent.CapCommandExec) || !scNil.HasCapability(agent.CapProjectRead) {
		t.Fatalf("L1 ResolveTrustedActionScope(nil, ...) must fail closed to [project_read], got %+v", scNil.EffectiveCapabilities())
	}

	// L2: NarrowActionScopeByProposal can never widen TrustedTaskScope even when proposal asks for all 8 capabilities.
	roTrusted := agent.ReadOnlyActionScope("trusted_readonly")
	roTrusted.WorkspaceRoot = ws
	widenedAttempt := agent.NarrowActionScopeByProposal(roTrusted, agent.TurnExecutionProposal{
		Expectation: agent.ExpectationStateChange,
		Capabilities: []agent.ActionCapability{
			agent.CapProjectRead, agent.CapProjectWrite, agent.CapScratchWrite, agent.CapCommandExec,
			agent.CapDesktopControl, agent.CapExternalMutation, agent.CapAgentDelegation, agent.CapScheduleWrite,
		},
	})
	for capName, allowed := range widenedAttempt.EffectiveCapabilities() {
		if capName != agent.CapProjectRead && allowed {
			t.Fatalf("L2 NarrowActionScopeByProposal widened capability %q beyond TrustedTaskScope!", capName)
		}
	}
}
