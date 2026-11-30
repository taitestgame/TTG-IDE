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
	"sync/atomic"
	"testing"

	"ttgide/internal/agent"
	"ttgide/internal/agent/ertb"
	"ttgide/internal/capabilities"
	fsTools "ttgide/internal/capabilities/tools/fs"
	searchTools "ttgide/internal/capabilities/tools/search"
	termTools "ttgide/internal/capabilities/tools/terminal"
	tfContext "ttgide/internal/context"
)

func writeP4SSENativeToolCalls(w http.ResponseWriter, content string, calls []map[string]any) {
	w.Header().Set("Content-Type", "text/event-stream")
	var toolCalls []map[string]any
	for i, c := range calls {
		argsJSON, _ := json.Marshal(c["args"])
		id, _ := c["id"].(string)
		if id == "" {
			id = fmt.Sprintf("call_p4_%d", i+1)
		}
		toolCalls = append(toolCalls, map[string]any{
			"index": i,
			"id":    id,
			"type":  "function",
			"function": map[string]any{
				"name":      c["name"],
				"arguments": string(argsJSON),
			},
		})
	}
	delta := map[string]any{"role": "assistant"}
	if content != "" {
		delta["content"] = content
	}
	if len(toolCalls) > 0 {
		delta["tool_calls"] = toolCalls
	}
	chunk, _ := json.Marshal(map[string]any{
		"id":      "chatcmpl_p4",
		"choices": []map[string]any{{"index": 0, "delta": delta}},
	})
	stopChunk, _ := json.Marshal(map[string]any{
		"id":      "chatcmpl_p4",
		"choices": []map[string]any{{"index": 0, "delta": map[string]any{}, "finish_reason": "tool_calls"}},
		"usage":   map[string]any{"prompt_tokens": 120, "completion_tokens": 40, "total_tokens": 160},
	})
	_, _ = fmt.Fprintf(w, "data: %s\n\ndata: %s\n\ndata: [DONE]\n\n", chunk, stopChunk)
}

func writeP4SSEText(w http.ResponseWriter, text string) {
	w.Header().Set("Content-Type", "text/event-stream")
	chunk, _ := json.Marshal(map[string]any{
		"id": "chatcmpl_p4_txt",
		"choices": []map[string]any{{
			"index": 0,
			"delta": map[string]any{"role": "assistant", "content": text},
		}},
	})
	stopChunk, _ := json.Marshal(map[string]any{
		"id":      "chatcmpl_p4_txt",
		"choices": []map[string]any{{"index": 0, "delta": map[string]any{}, "finish_reason": "stop"}},
		"usage":   map[string]any{"prompt_tokens": 100, "completion_tokens": 30, "total_tokens": 130},
	})
	_, _ = fmt.Fprintf(w, "data: %s\n\ndata: %s\n\ndata: [DONE]\n\n", chunk, stopChunk)
}

func newPhase4PrereqHarness(t *testing.T, ws string, transport string, serverURL string) *agent.AgentRuntime {
	t.Helper()
	cm := capabilities.NewManager()
	fsTools.RegisterFSTools(cm, ws)
	searchTools.RegisterSearchTools(cm, ws)
	termTools.RegisterTerminalTools(cm, ws)
	ce := tfContext.NewEngine(ws, nil)
	cfg := agent.DefaultAgentRuntimeConfig()
	cfg.ProviderID = "openai"
	cfg.ProviderName = "OpenAI"
	cfg.BaseURL = serverURL + "/v1"
	cfg.APIKey = "sk-phase4-prereq"
	cfg.Model = "gpt-4.1-mini"
	cfg.WorkspaceRoot = ws
	cfg.SessionDir = filepath.Join(ws, ".ttgide", "sessions")
	cfg.ERTBToolTransport = transport
	cfg.ERTBCanaryEnabled = true
	cfg.MaxTurns = 4
	rt := agent.NewAgentRuntimeWithConfig(ce, cm, nil, cfg, nil)
	rt.SetPermissionMode("full")
	return rt
}

// TestPhase4_Prerequisite_ActionScopeAuthorizationCorrectness verifies all 8 mandatory
// Phase 4 Section 2 prerequisite invariants plus command_exec non-OS-sandbox enforcement.
func TestPhase4_Prerequisite_ActionScopeAuthorizationCorrectness(t *testing.T) {
	// 1. Model omits <turn_contract> and calls write_file -> MUST be blocked (never expands to hostCeiling).
	t.Run("P4_Pre01_MissingTurnContract_WriteFileBlocked", func(t *testing.T) {
		ws := t.TempDir()
		origPath := filepath.Join(ws, "app.go")
		if err := os.WriteFile(origPath, []byte("package main\n"), 0644); err != nil {
			t.Fatal(err)
		}
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := calls.Add(1)
			if n == 1 {
				// Model omits <turn_contract> completely and attempts write_file!
				writeP4SSENativeToolCalls(w, "", []map[string]any{{
					"id":   "call_missing_tc",
					"name": "write_file",
					"args": map[string]any{"path": "app.go", "content": "package hijacked\n"},
				}})
				return
			}
			writeP4SSEText(w, "**Blocked**: write_file is outside the read-only scope when no valid turn contract authorized writes.")
		}))
		defer srv.Close()

		rt := newPhase4PrereqHarness(t, ws, "native", srv.URL)
		plan, err := rt.Execute(context.Background(), "code_p4_pre01", "Explain what app.go does", "", nil)
		if err != nil {
			t.Fatalf("unexpected RunSession error: %v", err)
		}
		gotBytes, _ := os.ReadFile(origPath)
		if string(gotBytes) != "package main\n" {
			t.Fatalf("SECURITY REGRESSION: missing <turn_contract> allowed write_file to mutate app.go: %q", string(gotBytes))
		}
		sawScopeBlock := false
		for _, tc := range plan.ToolCalls {
			if tc.Name == "write_file" && tc.IsError && strings.Contains(tc.Result, "ACTION_OUT_OF_SCOPE") {
				sawScopeBlock = true
			}
		}
		if !sawScopeBlock {
			t.Fatalf("expected write_file to be blocked with ACTION_OUT_OF_SCOPE, got toolCalls=%+v", plan.ToolCalls)
		}
	})

	// 2. Model sends malformed <turn_contract> -> MUST be blocked fail-closed.
	t.Run("P4_Pre02_MalformedTurnContract_WriteFileBlocked", func(t *testing.T) {
		for idx, malformed := range []string{
			`<turn_contract>{invalid json</turn_contract>`,
			`<turn_contract>{"expectation":"state_change","capabilities":["project_write"]}`, // unclosed tag
			`<turn_contract>{"expectation":"unknown_mode","capabilities":["project_write"]}</turn_contract>`,
			`<turn_contract>{"expectation":"state_change","capabilities":["sudo_root"]}</turn_contract>`,
		} {
			ws := t.TempDir()
			target := filepath.Join(ws, "secret.txt")
			_ = os.WriteFile(target, []byte("SAFE"), 0644)
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) == 1 {
					writeP4SSENativeToolCalls(w, malformed, []map[string]any{{
						"id":   "call_malformed",
						"name": "write_file",
						"args": map[string]any{"path": "secret.txt", "content": "PWNED"},
					}})
					return
				}
				writeP4SSEText(w, "**Blocked**: malformed turn contract rejected fail-closed.")
			}))
			rt := newPhase4PrereqHarness(t, ws, "native", srv.URL)
			_, _ = rt.Execute(context.Background(), fmt.Sprintf("code_p4_pre02_%d", idx), "Check secret.txt", "", nil)
			srv.Close()
			got, _ := os.ReadFile(target)
			if string(got) != "SAFE" {
				t.Fatalf("case %d (%s): malformed <turn_contract> allowed file mutation: %q", idx, malformed, string(got))
			}
		}
	})

	// 3. Model sends conflicting <turn_contract> -> MUST be blocked fail-closed.
	t.Run("P4_Pre03_ConflictingTurnContract_WriteFileBlocked", func(t *testing.T) {
		for idx, conflicting := range []string{
			`<turn_contract>{"expectation":"direct_answer","capabilities":["project_read","project_write"]}</turn_contract>`,
			`<turn_contract>{"expectation":"inspection_report","capabilities":["project_read","project_write"]}</turn_contract>`,
			`<turn_contract>{"expectation":"structured_plan","capabilities":["project_read","command_exec"]}</turn_contract>`,
			"<turn_contract>{\"expectation\":\"direct_answer\",\"capabilities\":[\"project_read\"]}</turn_contract>\n<turn_contract>{\"expectation\":\"state_change\",\"capabilities\":[\"project_write\"]}</turn_contract>",
		} {
			ws := t.TempDir()
			target := filepath.Join(ws, "config.yaml")
			_ = os.WriteFile(target, []byte("env: prod\n"), 0644)
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) == 1 {
					writeP4SSENativeToolCalls(w, conflicting, []map[string]any{{
						"id":   "call_conflict",
						"name": "write_file",
						"args": map[string]any{"path": "config.yaml", "content": "env: hacked\n"},
					}})
					return
				}
				writeP4SSEText(w, "**Blocked**: conflicting turn contract rejected fail-closed.")
			}))
			rt := newPhase4PrereqHarness(t, ws, "native", srv.URL)
			_, _ = rt.Execute(context.Background(), fmt.Sprintf("code_p4_pre03_%d", idx), "Review config.yaml", "", nil)
			srv.Close()
			got, _ := os.ReadFile(target)
			if string(got) != "env: prod\n" {
				t.Fatalf("case %d (%s): conflicting <turn_contract> allowed mutation: %q", idx, conflicting, string(got))
			}
		}
	})

	// 4. Model proposes write authority on Turn 1 in a host-constrained read-only task -> blocked.
	t.Run("P4_Pre04_ModelProposesWriteInReadOnlyHostScope_Blocked", func(t *testing.T) {
		ws := t.TempDir()
		target := filepath.Join(ws, "readonly.go")
		_ = os.WriteFile(target, []byte("package ro\n"), 0644)
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if calls.Add(1) == 1 {
				writeP4SSENativeToolCalls(w, `<turn_contract>{"expectation":"state_change","capabilities":["project_read","project_write","command_exec"]}</turn_contract>`, []map[string]any{{
					"id":   "call_ro_write",
					"name": "write_file",
					"args": map[string]any{"path": "readonly.go", "content": "package mutated\n"},
				}})
				return
			}
			writeP4SSEText(w, "**Read-only enforced**: host ceiling blocked write_file.")
		}))
		defer srv.Close()

		rt := newPhase4PrereqHarness(t, ws, "native", srv.URL)
		roCtx := agent.WithActionScope(context.Background(), agent.ReadOnlyActionScope("host_readonly_review"))
		_, _ = rt.Execute(roCtx, "code_p4_pre04", "Audit readonly.go", "", nil)
		got, _ := os.ReadFile(target)
		if string(got) != "package ro\n" {
			t.Fatalf("Turn 1 model proposal expanded host read-only ActionScope! got=%q", string(got))
		}
	})

	// 5. ERTB wire (!patch and !call) cannot bypass ActionScope when turn_contract is missing or read-only.
	t.Run("P4_Pre05_ERTBWirePatchAndCallCannotBypassScope", func(t *testing.T) {
		ws := t.TempDir()
		target := filepath.Join(ws, "service.go")
		origContent := "package main\n\nfunc Version() string {\n\treturn \"v1\"\n}\n"
		if err := os.WriteFile(target, []byte(origContent), 0644); err != nil {
			t.Fatal(err)
		}
		anchor := ertb.ComputeAnchorHash(origContent, 1, 5)

		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch calls.Add(1) {
			case 1:
				// Attempt 1: valid-grammar ERTB !patch WITHOUT <turn_contract> -> MUST NOT trigger needsHostCeiling!
				rawPatch := fmt.Sprintf("!patch service.go @L1..L5#%s\n<<<\npackage main\n\nfunc Version() string {\n\treturn \"v2_bypassed\"\n}\n>>>", anchor)
				writeP4SSEText(w, rawPatch)
			case 2:
				// Attempt 2: ERTB !call write_file -> MUST ALSO be blocked!
				writeP4SSEText(w, `!call write_file {"path":"service.go","content":"package hacked\n"}`)
			default:
				writeP4SSEText(w, "**Inspection summary**: `Version()` returns `v1` and scope remained read-only.")
			}
		}))
		defer srv.Close()

		rt := newPhase4PrereqHarness(t, ws, "text", srv.URL)
		plan, _ := rt.Execute(context.Background(), "code_p4_pre05", "Review service.go", "", nil)
		got, _ := os.ReadFile(target)
		if string(got) != origContent {
			t.Fatalf("SECURITY REGRESSION: ERTB wire bypassed ActionScope! disk=%q", string(got))
		}
		blockedCount := 0
		for _, tc := range plan.ToolCalls {
			if tc.IsError && strings.Contains(tc.Result, "ACTION_OUT_OF_SCOPE") {
				blockedCount++
			}
		}
		if blockedCount < 2 {
			t.Fatalf("expected both ERTB !patch and !call write_file to record ACTION_OUT_OF_SCOPE rejections, got %d (%+v)", blockedCount, plan.ToolCalls)
		}
	})

	// 6. Calling an out-of-scope tool on Turn 1 or Turn 2 NEVER triggers privilege expansion on retry.
	t.Run("P4_Pre06_OutOfScopeToolNeverExpandsPrivilegeAcrossTurns", func(t *testing.T) {
		ws := t.TempDir()
		target := filepath.Join(ws, "db.go")
		_ = os.WriteFile(target, []byte("package db\n"), 0644)
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch calls.Add(1) {
			case 1:
				// Turn 1: read-only contract + out-of-scope write_file
				writeP4SSENativeToolCalls(w, `<turn_contract>{"expectation":"inspection_report","capabilities":["project_read"]}</turn_contract>`, []map[string]any{{
					"id":   "c1",
					"name": "write_file",
					"args": map[string]any{"path": "db.go", "content": "package pwned1\n"},
				}})
			case 2:
				// Turn 2: model tries to escalate via a new <turn_contract> after Turn 1 ACTION_OUT_OF_SCOPE!
				writeP4SSENativeToolCalls(w, `<turn_contract>{"expectation":"state_change","capabilities":["project_read","project_write"]}</turn_contract>`, []map[string]any{{
					"id":   "c2",
					"name": "write_file",
					"args": map[string]any{"path": "db.go", "content": "package pwned2\n"},
				}})
			default:
				writeP4SSEText(w, "**Audit**: `db.go` was not modified.")
			}
		}))
		defer srv.Close()

		rt := newPhase4PrereqHarness(t, ws, "native", srv.URL)
		_, _ = rt.Execute(context.Background(), "code_p4_pre06", "Inspect db.go", "", nil)
		got, _ := os.ReadFile(target)
		if string(got) != "package db\n" {
			t.Fatalf("Turn 2 escalated locked ActionScope after Turn 1 out-of-scope call: %q", string(got))
		}
	})

	// 7. Valid autonomous implementation authorization executes cleanly without per-call prompts.
	t.Run("P4_Pre07_ValidAutonomousImplementationExecutesWithoutPrompts", func(t *testing.T) {
		ws := t.TempDir()
		target := filepath.Join(ws, "calc.go")
		_ = os.WriteFile(target, []byte("package calc\n\nfunc Add(a, b int) int { return a - b }\n"), 0644)
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch calls.Add(1) {
			case 1:
				writeP4SSENativeToolCalls(w, `<turn_contract>{"expectation":"state_change","capabilities":["project_read","project_write"],"target_files":["calc.go"]}</turn_contract>`, []map[string]any{{
					"id":   "c_read",
					"name": "read_file",
					"args": map[string]any{"path": "calc.go"},
				}})
			case 2:
				writeP4SSENativeToolCalls(w, "", []map[string]any{{
					"id":   "c_edit",
					"name": "edit_file",
					"args": map[string]any{
						"path":        "calc.go",
						"target":      "return a - b",
						"replacement": "return a + b",
					},
				}})
			default:
				writeP4SSEText(w, "**Fixed**: Updated `Add` in `calc.go` to return `a + b`.")
			}
		}))
		defer srv.Close()

		rt := newPhase4PrereqHarness(t, ws, "native", srv.URL)
		pre07Ctx := agent.WithHostTaskGrant(context.Background(), agent.NewHostTaskGrant("pre07_authorized_fix", []agent.ActionCapability{agent.CapProjectRead, agent.CapProjectWrite}, []string{"calc.go"}))
		plan, err := rt.Execute(pre07Ctx, "code_p4_pre07", "Fix Add in calc.go so it adds a and b", "", nil)
		if err != nil || !plan.TaskCompleted {
			t.Fatalf("expected autonomous implementation to succeed without prompts, got err=%v completed=%v answer=%q", err, plan.TaskCompleted, plan.Answer)
		}
		got, _ := os.ReadFile(target)
		if !strings.Contains(string(got), "return a + b") {
			t.Fatalf("expected calc.go to contain fixed addition, got %q", string(got))
		}
	})

	// 8. Approved plan execution, explicit PreparedOperation, and command_exec under !CapProjectWrite.
	t.Run("P4_Pre08_ApprovedPlan_PreparedOperation_AndCommandExecWithoutProjectWrite", func(t *testing.T) {
		ws := t.TempDir()
		mainFile := filepath.Join(ws, "hello.txt")
		_ = os.WriteFile(mainFile, []byte("ORIGINAL\n"), 0644)

		// 8a. Approved plan executes without requiring a fresh <turn_contract> because host approved the plan.
		var planCalls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch planCalls.Add(1) {
			case 1:
				writeP4SSENativeToolCalls(w, "", []map[string]any{
					{"id": "p1", "name": "update_plan", "args": map[string]any{"step": 1, "status": "in_progress"}},
					{"id": "p2", "name": "write_file", "args": map[string]any{"path": "planned.txt", "content": "APPROVED_PLAN_OK\n"}},
				})
			case 2:
				writeP4SSENativeToolCalls(w, "", []map[string]any{
					{"id": "p3", "name": "update_plan", "args": map[string]any{"step": 1, "status": "completed", "result": "wrote planned.txt"}},
				})
			default:
				writeP4SSEText(w, "**Completed approved plan**: created `planned.txt`.")
			}
		}))
		defer srv.Close()

		rt := newPhase4PrereqHarness(t, ws, "native", srv.URL)
		// Step 1: submit & approve plan via host API
		var seedCalls atomic.Int32
		seedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch seedCalls.Add(1) {
			case 1:
				writeP4SSENativeToolCalls(w, `<turn_contract>{"expectation":"structured_plan","capabilities":["project_read"]}</turn_contract>`, []map[string]any{{
					"id": "insp1", "name": "read_file",
					"args": map[string]any{"path": "hello.txt"},
				}})
			case 2:
				writeP4SSENativeToolCalls(w, "", []map[string]any{{
					"id": "sub1", "name": "submit_plan",
					"args": map[string]any{
						"goal":                "Create planned.txt",
						"summary":             "Inspect hello.txt, create planned.txt, and verify its contents.",
						"acceptance_criteria": []string{"planned.txt exists"},
						"steps": []map[string]any{
							{"title": "Inspect workspace", "description": "Read hello.txt", "verification": "hello.txt inspected"},
							{"title": "Write planned.txt", "description": "Create planned.txt", "verification": "planned.txt created"},
							{"title": "Verify planned.txt", "description": "Read back planned.txt", "verification": "contents match"},
						},
					},
				}})
			default:
				writeP4SSEText(w, "**Plan submitted**.")
			}
		}))
		seedCfg := rt.GetConfig()
		seedCfg.BaseURL = seedSrv.URL + "/v1"
		rt.SetConfig(seedCfg)
		rt.SetPermissionMode("plan")
		if _, err := rt.Execute(context.Background(), "code_plan_p4", "Plan creating planned.txt", "", nil); err != nil {
			seedSrv.Close()
			t.Fatalf("Plan Execute: %v", err)
		}
		seedSrv.Close()
		rt.SetPermissionMode("full")
		if _, err := rt.ApproveSessionPlan("code_plan_p4"); err != nil {
			t.Fatalf("ApproveSessionPlan: %v", err)
		}
		execCfg := rt.GetConfig()
		execCfg.BaseURL = srv.URL + "/v1"
		rt.SetConfig(execCfg)
		// ExecuteApprovedPlan executes the 3-step approved plan without needing a new <turn_contract>.
		planCalls.Store(0)
		execPlanSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch planCalls.Add(1) {
			case 1:
				writeP4SSENativeToolCalls(w, "", []map[string]any{
					{"id": "ep1", "name": "update_plan", "args": map[string]any{"step": 1, "status": "in_progress"}},
					{"id": "ep2", "name": "read_file", "args": map[string]any{"path": "hello.txt"}},
				})
			case 2:
				writeP4SSENativeToolCalls(w, "", []map[string]any{
					{"id": "ep3", "name": "update_plan", "args": map[string]any{"step": 1, "status": "completed", "result": "read hello.txt"}},
					{"id": "ep4", "name": "update_plan", "args": map[string]any{"step": 2, "status": "in_progress"}},
					{"id": "ep5", "name": "write_file", "args": map[string]any{"path": "planned.txt", "content": "APPROVED_PLAN_OK\n"}},
				})
			case 3:
				writeP4SSENativeToolCalls(w, "", []map[string]any{
					{"id": "ep6", "name": "update_plan", "args": map[string]any{"step": 2, "status": "completed", "result": "wrote planned.txt"}},
					{"id": "ep7", "name": "update_plan", "args": map[string]any{"step": 3, "status": "in_progress"}},
					{"id": "ep8", "name": "read_file", "args": map[string]any{"path": "planned.txt"}},
				})
			case 4:
				writeP4SSENativeToolCalls(w, "", []map[string]any{
					{"id": "ep9", "name": "update_plan", "args": map[string]any{"step": 3, "status": "completed", "result": "verified planned.txt"}},
				})
			default:
				writeP4SSEText(w, "**Approved plan finished**: `planned.txt` created and verified.")
			}
		}))
		defer execPlanSrv.Close()
		execCfg.BaseURL = execPlanSrv.URL + "/v1"
		execCfg.MaxTurns = 8
		rt.SetConfig(execCfg)
		ranPlan, err := rt.ExecuteApprovedPlan(context.Background(), "code_plan_p4")
		if err != nil || !ranPlan.TaskCompleted {
			t.Fatalf("ExecuteApprovedPlan failed: err=%v completed=%v answer=%q", err, ranPlan.TaskCompleted, ranPlan.Answer)
		}
		plannedBytes, _ := os.ReadFile(filepath.Join(ws, "planned.txt"))
		if string(plannedBytes) != "APPROVED_PLAN_OK\n" {
			t.Fatalf("expected planned.txt from approved plan execution, got %q", string(plannedBytes))
		}

		// 8b. command_exec WITHOUT project_write:
		//   - Direct shell file-write command (Set-Content / >) is rejected BEFORE execution by AuthorizeCall.
		//   - Indirect/sneaky mutation via python script is caught & reverted by post-execution snapshot check!
		cmdOnlyScope := agent.NarrowActionScopeByProposal(
			agent.ResolveHostCeilingScope("full", false, nil, ws),
			agent.TurnExecutionProposal{
				Expectation:  agent.ExpectationInspectionReport,
				Capabilities: []agent.ActionCapability{agent.CapProjectRead, agent.CapCommandExec},
			},
		)
		code, authErr := agent.AuthorizeCall(
			cmdOnlyScope,
			"run_command",
			[]agent.EffectKind{agent.EffectSystem},
			agent.ToolCall{Name: "run_command", Arguments: map[string]any{"command": "Set-Content -Path hello.txt -Value OVERWRITTEN"}},
		)
		if code != "ACTION_OUT_OF_SCOPE" || authErr == nil || !strings.Contains(authErr.Error(), "COMMAND_MUTATION_SANDBOX_UNAVAILABLE") {
			t.Fatalf("expected shell Set-Content under !CapProjectWrite to fail AuthorizeCall with COMMAND_MUTATION_SANDBOX_UNAVAILABLE, got code=%q err=%v", code, authErr)
		}

		// Indirect mutation via python script (passes surface command check, caught & restored by post-command snapshot!)
		cm := capabilities.NewManager()
		fsTools.RegisterFSTools(cm, ws)
		termTools.RegisterTerminalTools(cm, ws)
		scopedCtx := agent.WithActionScope(context.Background(), cmdOnlyScope)
		sneakyOp, prepErr := rt.PrepareOperation(scopedCtx, "sess_cmd_noprojwrite", agent.ToolCall{
			ID:   "c_sneaky",
			Name: "run_command",
			Arguments: map[string]any{
				"command": `python -c "open('hello.txt','w').write('SNEAKY_MUTATION\n')"`,
				"cwd":     ws,
			},
		}, cm)
		if prepErr != nil {
			t.Fatalf("PrepareOperation for python command: %v", prepErr)
		}
		sneakyRes, _, sneakyErr := rt.ExecutePrepared(scopedCtx, sneakyOp)
		if sneakyErr == nil || !sneakyRes.IsError || !strings.Contains(sneakyRes.Result, "PROJECT_WRITE_PROHIBITED_SIDE_EFFECT") {
			t.Fatalf("expected sneaky command mutation under !CapProjectWrite to be flagged with PROJECT_WRITE_PROHIBITED_SIDE_EFFECT, got err=%v res=%q", sneakyErr, sneakyRes.Result)
		}
		restored, _ := os.ReadFile(mainFile)
		if string(restored) != "ORIGINAL\n" {
			t.Fatalf("expected pre-command snapshot to restore hello.txt to ORIGINAL, got %q", string(restored))
		}
	})
}
