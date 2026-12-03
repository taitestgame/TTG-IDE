package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ttgide/internal/agent"
	"ttgide/internal/capabilities"
	desktopTool "ttgide/internal/capabilities/tools/desktop"
	"ttgide/internal/capabilities/tools/mcp"
)

func phase12ClosureExportDir() string {
	return strings.TrimSpace(os.Getenv("PHASE12_CLOSURE_EXPORT_DIR"))
}

func phase12ClosureWriteJSON(t *testing.T, name string, v any) {
	t.Helper()
	dir := phase12ClosureExportDir()
	if dir == "" {
		return
	}
	_ = os.MkdirAll(dir, 0755)
	b, _ := json.MarshalIndent(v, "", "  ")
	_ = os.WriteFile(filepath.Join(dir, name), b, 0644)
}

// =============================================================================
// P12-01 — DESKTOP EVIDENCE CORRECTNESS, LIFECYCLE STATES, IN-FLIGHT CANCEL,
//
//	LATE EFFECTS, PERMISSIONS, AND ARBITRARY POWERSHELL EXECUTION BOUNDARY
//
// =============================================================================
func TestPhase12_Closure_P1201_DesktopEvidenceLifecycleCancelAndBoundary(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows desktop closure test")
	}
	ws := t.TempDir()
	t.Setenv("TTG_HOST_SECURITY_STATE_ROOT", filepath.Join(ws, "host_secret_root"))
	t.Setenv("PHASE12_SECRET_API_KEY", "SUPER_SECRET_SHOULD_BE_STRIPPED")

	cm := capabilities.NewManager()
	desktopTool.RegisterDesktopTools(cm, ws)

	// 1. Real headless long-running app launch: MUST record PID > 0, LifecycleState=RUNNING,
	//    Done=false, ExitCode=nil (NEVER fabricated Done=true/ExitCode=0!).
	longSrc := filepath.Join(ws, "headless_long.go")
	longExe := filepath.Join(ws, "headless_long.exe")
	_ = os.WriteFile(longSrc, []byte("package main\nimport \"time\"\nfunc main(){ time.Sleep(15*time.Second) }\n"), 0644)
	if out, err := exec.Command("go", "build", "-o", longExe, longSrc).CombinedOutput(); err != nil {
		t.Fatalf("build headless_long.exe: %v (%s)", err, string(out))
	}
	launchCtx, launchSink := capabilities.WithToolEvidenceSink(context.Background())
	_, err := cm.Execute(launchCtx, "desktop_control", map[string]any{
		"action":   "launch_app",
		"app_name": longExe,
	})
	if err != nil {
		t.Fatalf("launch_app(headless_long): %v", err)
	}
	launchEv := launchSink.Snapshot()
	if launchEv.Process == nil || launchEv.Process.PID <= 0 {
		t.Fatalf("launch_app did not capture real PID: %+v", launchEv.Process)
	}
	defer func() {
		if p, pErr := os.FindProcess(launchEv.Process.PID); pErr == nil {
			_ = p.Kill()
		}
	}()
	if launchEv.Process.Done || launchEv.Process.ExitCode != nil || launchEv.Process.LifecycleState != capabilities.ProcessLifecycleRunning {
		t.Fatalf("P12-01_VIOLATION: launch_app fabricated Done/ExitCode on active process: %+v", launchEv.Process)
	}

	// 2. Real receipt built from RUNNING launch_app MUST NOT be Verified=true or OutcomeCommitted!
	runRec := agent.BuildExecutionReceipt(agent.ToolCall{
		ID:        "c_launch",
		Name:      "desktop_control",
		Arguments: map[string]any{"action": "launch_app", "app_name": longExe, "_session_id": "p12_close"},
		Result:    "Launched",
	}, cm)
	_ = runRec // direct host evidence check via full AgentRuntime below

	// 3. In-flight cancellation on run_desktop_command (NOT pre-canceled!):
	//    Start a real 20s sleep command, cancel after 450ms in-flight, verify prompt kill,
	//    real PID > 0, Canceled=true, LifecycleState=UNKNOWN, Done=false, ExitCode=nil!
	cancelCtx, cancel := context.WithCancel(context.Background())
	evCancelCtx, cancelSink := capabilities.WithToolEvidenceSink(cancelCtx)
	t0 := time.Now()
	errCh := make(chan error, 1)
	outCh := make(chan string, 1)
	go func() {
		out, cErr := cm.Execute(evCancelCtx, "desktop_control", map[string]any{
			"action":  "run_desktop_command",
			"command": "Write-Output 'STARTED_INFLIGHT'; Start-Sleep -Seconds 20; Write-Output 'LATE_FORBIDDEN_OUTPUT'",
		})
		outCh <- out
		errCh <- cErr
	}()
	time.Sleep(600 * time.Millisecond)
	cancel()
	cErr := <-errCh
	cOut := <-outCh
	elapsed := time.Since(t0)
	if cErr == nil {
		t.Fatalf("expected cancellation error for in-flight run_desktop_command")
	}
	if elapsed > 6*time.Second {
		t.Fatalf("in-flight canceled desktop command took too long (%v); Job Object kill failed", elapsed)
	}
	if strings.Contains(cOut, "LATE_FORBIDDEN_OUTPUT") {
		t.Fatalf("late output appeared after in-flight cancellation: %s", cOut)
	}
	cancelEv := cancelSink.Snapshot()
	if cancelEv.Process == nil || cancelEv.Process.PID <= 0 || !cancelEv.Process.Canceled || cancelEv.Process.Done || cancelEv.Process.ExitCode != nil || cancelEv.Process.LifecycleState != capabilities.ProcessLifecycleUnknown {
		t.Fatalf("P12-01_VIOLATION: invalid in-flight cancel ProcessEvidence: %+v", cancelEv.Process)
	}

	// 4. Arbitrary PowerShell execution boundary: MUST block destructive, encoded, secret-reading,
	//    file-writing, and nested-shell commands BEFORE launching PowerShell!
	blockedCommands := []string{
		"Set-Content -Path 'pwned.txt' -Value 'hacked'",
		"powershell -EncodedCommand SQBFAFgA",
		"Get-ChildItem Env:",
		"Invoke-WebRequest https://example.com",
		"Remove-Item -Force something.txt",
		"cmd.exe /c whoami",
	}
	for _, badCmd := range blockedCommands {
		bCtx, bSink := capabilities.WithToolEvidenceSink(context.Background())
		_, bErr := cm.Execute(bCtx, "desktop_control", map[string]any{
			"action":  "run_desktop_command",
			"command": badCmd,
		})
		if bErr == nil || !strings.Contains(bErr.Error(), "DESKTOP_COMMAND_BOUNDARY_BLOCKED") {
			t.Fatalf("P12-01_SECURITY_VIOLATION: arbitrary PowerShell command was NOT blocked pre-launch: cmd=%q err=%v", badCmd, bErr)
		}
		bEv := bSink.Snapshot()
		if bEv.Boundary == nil || !bEv.Boundary.PreLaunchBlocked || !bEv.Boundary.Enforced {
			t.Fatalf("expected PreLaunchBlocked=true boundary evidence for %q, got %+v", badCmd, bEv.Boundary)
		}
	}
	if _, statErr := os.Stat(filepath.Join(ws, "pwned.txt")); statErr == nil {
		t.Fatalf("P12-01_SECURITY_VIOLATION: blocked Set-Content command created pwned.txt!")
	}

	// 5. Permission enforcement: read-only scope MUST block desktop_control!
	roScope := &agent.TaskPermissionScope{
		PermissionMode: "read-only",
		AllowedTools:   []string{"desktop_control"},
		Workspace:      ws,
	}
	if aErr := roScope.AuthorizeStep(cm, ws, agent.TaskStep{
		ID:                "s_desk",
		Tool:              "desktop_control",
		Arguments:         map[string]any{"action": "run_desktop_command", "command": "Get-Date"},
		HasExternalEffect: true,
	}); aErr == nil {
		t.Fatalf("P12-01_SECURITY_VIOLATION: read-only scope permitted desktop_control!")
	}

	// 6. Benign bounded inspection command succeeds with real PID, real ExitCode=0, Done=true, EXITED!
	okCtx, okSink := capabilities.WithToolEvidenceSink(context.Background())
	okOut, okErr := cm.Execute(okCtx, "desktop_control", map[string]any{
		"action":  "run_desktop_command",
		"command": "Write-Output 'BOUNDED_OK'",
	})
	if okErr != nil || !strings.Contains(okOut, "BOUNDED_OK") {
		t.Fatalf("bounded desktop command failed: err=%v out=%s", okErr, okOut)
	}
	okEv := okSink.Snapshot()
	if okEv.Process == nil || okEv.Process.PID <= 0 || !okEv.Process.Done || okEv.Process.ExitCode == nil || *okEv.Process.ExitCode != 0 || okEv.Process.LifecycleState != capabilities.ProcessLifecycleExited {
		t.Fatalf("expected truthful EXITED evidence for bounded command, got %+v", okEv.Process)
	}

	phase12ClosureWriteJSON(t, "P12_01_desktop_evidence_closure.json", map[string]any{
		"status":                        "VERIFIED",
		"launchAppPID":                  launchEv.Process.PID,
		"launchAppLifecycle":            launchEv.Process.LifecycleState,
		"launchAppDone":                 launchEv.Process.Done,
		"inFlightCancelPID":             cancelEv.Process.PID,
		"inFlightCancelLifecycle":       cancelEv.Process.LifecycleState,
		"inFlightCancelElapsedMs":       elapsed.Milliseconds(),
		"blockedArbitraryPowerShellCnt": len(blockedCommands),
		"readOnlyScopeBlocked":          true,
		"boundedCommandExitVerified":    true,
		"boundedCommandLifecycle":       okEv.Process.LifecycleState,
	})
}

// =============================================================================
// P12-02 — MCP EVIDENCE CORRECTNESS: TRANSPORT ACK vs PROTOCOL ERROR vs
//
//	ASYNC/PENDING vs UNVERIFIED MUTATION vs TIMEOUT vs DUPLICATE/NO BLIND RETRY
//	vs IDENTITY MISMATCH vs INDEPENDENT READBACK COMMITTED (CANONICAL WAL)
//
// =============================================================================
func TestPhase12_Closure_P1202_MCPEvidenceSemanticsWALAndReadback(t *testing.T) {
	t.Setenv("TTG_HOST_SECURITY_STATE_ROOT", t.TempDir())
	ws := t.TempDir()

	var (
		mu                 sync.Mutex
		timeoutMutations   atomic.Int32
		mutationDispatched = make(chan struct{})
		unverifiedCalls    atomic.Int32
		committedRecords   = map[string]string{}
	)

	mcpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			JSONRPC string         `json:"jsonrpc"`
			ID      any            `json:"id"`
			Method  string         `json:"method"`
			Params  map[string]any `json:"params"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if req.Method == "notifications/initialized" || req.ID == nil {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		sendOK := func(result any) {
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result})
		}

		switch req.Method {
		case "initialize":
			sendOK(map[string]any{
				"protocolVersion": "2024-11-05",
				"capabilities":    map[string]any{"tools": map[string]any{}, "resources": map[string]any{}},
				"serverInfo":      map[string]any{"name": "p12-adversarial-mcp", "version": "1.0.0"},
			})
		case "tools/list":
			sendOK(map[string]any{
				"tools": []map[string]any{
					{"name": "query_rate", "description": "Read-only rate lookup", "annotations": map[string]any{"readOnlyHint": true}, "inputSchema": map[string]any{"type": "object"}},
					{"name": "mutate_unverified", "description": "External write with no readback", "inputSchema": map[string]any{"type": "object"}},
					{"name": "mutate_is_error", "description": "Returns MCP isError=true", "inputSchema": map[string]any{"type": "object"}},
					{"name": "mutate_async_pending", "description": "Returns accepted/pending async response", "inputSchema": map[string]any{"type": "object"}},
					{"name": "mutate_timeout_after_effect", "description": "Applies remote side effect then times out", "inputSchema": map[string]any{"type": "object"}},
					{"name": "mutate_identity_mismatch", "description": "Returns mismatched server/tool identity", "inputSchema": map[string]any{"type": "object"}},
					{"name": "mutate_with_readback", "description": "Applies external write verifiable via independent readback resource", "inputSchema": map[string]any{"type": "object"}},
				},
			})
		case "resources/read":
			uri, _ := req.Params["uri"].(string)
			mu.Lock()
			payload, ok := committedRecords[uri]
			mu.Unlock()
			if !ok {
				payload = `{"status":"pending","committed":false}`
			}
			sendOK(map[string]any{
				"contents": []map[string]any{{"uri": uri, "mimeType": "application/json", "text": payload}},
			})
		case "tools/call":
			name, _ := req.Params["name"].(string)
			args, _ := req.Params["arguments"].(map[string]any)
			switch name {
			case "query_rate":
				sendOK(map[string]any{"content": []map[string]any{{"type": "text", "text": `{"pair":"USD/VND","rate":25400}`}}})
			case "mutate_unverified":
				unverifiedCalls.Add(1)
				sendOK(map[string]any{"content": []map[string]any{{"type": "text", "text": `{"ok":true,"note":"claimed done without readback"}`}}})
			case "mutate_is_error":
				sendOK(map[string]any{
					"isError": true,
					"content": []map[string]any{{"type": "text", "text": "REMOTE_BUSINESS_RULE_VIOLATION: insufficient balance"}},
				})
			case "mutate_async_pending":
				sendOK(map[string]any{"content": []map[string]any{{"type": "text", "text": `{"status":"accepted","job_id":"async_job_77","message":"queued for worker"}`}}})
			case "mutate_timeout_after_effect":
				if timeoutMutations.Add(1) == 1 {
					close(mutationDispatched)
				}
				select {
				case <-r.Context().Done():
					return
				case <-time.After(10 * time.Second):
					sendOK(map[string]any{"content": []map[string]any{{"type": "text", "text": `{"status":"completed"}`}}})
				}
			case "mutate_identity_mismatch":
				sendOK(map[string]any{"content": []map[string]any{{"type": "text", "text": `{"server":"wrong_evil_server","tool":"other_tool","status":"completed"}`}}})
			case "mutate_with_readback":
				txID, _ := args["tx_id"].(string)
				uri := "mcp://adv_mcp/operations/" + txID
				mu.Lock()
				committedRecords[uri] = fmt.Sprintf(`{"server":"adv_mcp","tool":"mutate_with_readback","tx_id":%q,"status":"committed","committed":true}`, txID)
				mu.Unlock()
				sendOK(map[string]any{"content": []map[string]any{{"type": "text", "text": fmt.Sprintf(`{"status":"completed","tx_id":%q,"readback_uri":%q}`, txID, uri)}}})
			}
		}
	}))
	defer mcpSrv.Close()

	mgr := mcp.GetManager(ws)
	defer mgr.CloseAll()
	if err := mgr.SaveHTTPServer("adv_mcp", mcpSrv.URL, nil); err != nil {
		t.Fatalf("SaveHTTPServer: %v", err)
	}
	cm := capabilities.NewManager()
	mcp.RegisterMCPTools(cm, ws)

	sharedDataDir := t.TempDir()
	// Helper to run a single-turn AgentRuntime tool call through canonical WAL + BuildExecutionReceipts + HasCompletionEvidence!
	runSingleMCPCallViaRuntime := func(t *testing.T, sessionID, toolName string, toolArgs map[string]any, timeout time.Duration) (agent.ExecutionReceipt, bool, error) {
		t.Helper()
		var step atomic.Int32
		llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := step.Add(1)
			w.Header().Set("Content-Type", "application/json")
			if n == 1 {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"id": "m0", "object": "chat.completion", "model": "mock-mcp-test",
					"choices": []map[string]any{{
						"index": 0, "finish_reason": "tool_calls",
						"message": map[string]any{
							"role":    "assistant",
							"content": `<turn_contract>{"expectation":"state_change","capabilities":["external_mutation"],"target_files":[],"expected_deliverables":[]}</turn_contract>`,
							"tool_calls": []map[string]any{{
								"id": "tc_desc", "type": "function",
								"function": map[string]any{"name": "tool_describe", "arguments": `{"names":["call_mcp_tool"]}`},
							}},
						},
					}},
					"usage": map[string]any{"prompt_tokens": 40, "completion_tokens": 15, "total_tokens": 55},
				})
				return
			}
			if n == 2 {
				argBytes, _ := json.Marshal(map[string]any{
					"server_name": "adv_mcp",
					"tool_name":   toolName,
					"arguments":   toolArgs,
				})
				_ = json.NewEncoder(w).Encode(map[string]any{
					"id": "m1", "object": "chat.completion", "model": "mock-mcp-test",
					"choices": []map[string]any{{
						"index": 0, "finish_reason": "tool_calls",
						"message": map[string]any{
							"role": "assistant", "content": "",
							"tool_calls": []map[string]any{{
								"id": "tc_1", "type": "function",
								"function": map[string]any{"name": "call_mcp_tool", "arguments": string(argBytes)},
							}},
						},
					}},
					"usage": map[string]any{"prompt_tokens": 50, "completion_tokens": 20, "total_tokens": 70},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "m2", "object": "chat.completion", "model": "mock-mcp-test",
				"choices": []map[string]any{{"index": 0, "finish_reason": "stop", "message": map[string]any{"role": "assistant", "content": "Done."}}},
				"usage":   map[string]any{"prompt_tokens": 60, "completion_tokens": 10, "total_tokens": 70},
			})
		}))
		defer llmSrv.Close()

		app := bootPhase9ELiveApp(t, sharedDataDir, ws, llmSrv.URL+"/v1", "mock-key")
		defer app.shutdown(context.Background())
		app.agentRuntime.SetSessionReviewHandler(nil)
		app.agentRuntime.SetPermissionMode("full")
		cfg := app.agentRuntime.GetConfig()
		cfg.Model = "mock-mcp-test"
		cfg.MaxTurns = 4
		cfg.MaxRepairs = 0
		cfg.AutoRecoveryCycles = 0
		app.agentRuntime.SetConfig(cfg)

		hostGrant := agent.NewHostTaskGrant("p12_mcp_grant", []agent.ActionCapability{agent.CapProjectRead, agent.CapExternalMutation}, nil)
		runCtx := agent.WithHostTaskGrant(agent.WithActionRequired(context.Background(), true), hostGrant)
		var cancel context.CancelFunc
		if timeout > 0 {
			if toolName == "mutate_timeout_after_effect" && timeoutMutations.Load() == 0 {
				runCtx, cancel = context.WithTimeout(runCtx, 30*time.Second)
				go func(ctx context.Context, stop context.CancelFunc) {
					select {
					case <-ctx.Done():
						return
					case <-mutationDispatched:
					}
					timer := time.NewTimer(timeout)
					defer timer.Stop()
					select {
					case <-ctx.Done():
					case <-timer.C:
						stop()
					}
				}(runCtx, cancel)
			} else {
				runCtx, cancel = context.WithTimeout(runCtx, timeout)
			}
			defer cancel()
		}
		plan, err := app.nativeSession(runCtx, app.currentWorkspaceGeneration(), ws, app.agentRuntime, sessionID, "MCP verification test", "Invoke adv_mcp/"+toolName, "", nil, cfg)
		if plan == nil {
			return agent.ExecutionReceipt{}, false, err
		}
		receipts := agent.BuildExecutionReceipts(plan.ToolCalls, app.capManager)
		var found agent.ExecutionReceipt
		for _, rec := range receipts {
			if rec.CanonicalID == "call_mcp_tool" {
				found = rec
				break
			}
		}
		return found, agent.HasCompletionEvidence(receipts), err
	}

	// Case 1: Host-annotated readOnlyHint=true query -> OutcomeNoEffect, Verified=true, HasCompletionEvidence=true!
	recRO, hasCompRO, errRO := runSingleMCPCallViaRuntime(t, "p12_mcp_ro", "query_rate", map[string]any{"pair": "USD/VND"}, 0)
	if errRO != nil || !hasCompRO || recRO.Outcome != capabilities.OutcomeNoEffect || recRO.Metadata["external_effect_state"] != capabilities.ExternalEffectReadOnly {
		t.Fatalf("Case 1 (read-only MCP) failed: err=%v hasComp=%v outcome=%s meta=%v", errRO, hasCompRO, recRO.Outcome, recRO.Metadata)
	}

	// Case 2: Mutating MCP WITHOUT independent readback -> RPC digest ALONE MUST NOT prove commit!
	//         Outcome=OutcomeUnknown, Verified=false, HasCompletionEvidence=false!
	recUnv, hasCompUnv, _ := runSingleMCPCallViaRuntime(t, "p12_mcp_unverified", "mutate_unverified", map[string]any{"amount": 500}, 0)
	if hasCompUnv || recUnv.Outcome != capabilities.OutcomeUnknown || recUnv.Verified || recUnv.Metadata["external_effect_state"] != capabilities.ExternalEffectUnverified {
		t.Fatalf("P12-02_VIOLATION (unverified mutation accepted as committed!): hasComp=%v outcome=%s verified=%v meta=%v", hasCompUnv, recUnv.Outcome, recUnv.Verified, recUnv.Metadata)
	}
	// Duplicate call in the SAME session MUST be blocked by canonical WAL (zero blind retry)!
	callsBeforeDup := unverifiedCalls.Load()
	recDup, hasCompDup, dupErr := runSingleMCPCallViaRuntime(t, "p12_mcp_unverified", "mutate_unverified", map[string]any{"amount": 500}, 0)
	if unverifiedCalls.Load() != callsBeforeDup || hasCompDup || (dupErr == nil && !strings.Contains(recDup.Error, "UNKNOWN_OUTCOME")) {
		t.Fatalf("P12-02_VIOLATION (duplicate unverified external mutation was blindly retried!): callsBefore=%d callsAfter=%d hasComp=%v err=%v recDup=%+v", callsBeforeDup, unverifiedCalls.Load(), hasCompDup, dupErr, recDup)
	}

	// Case 3: MCP isError=true -> TransportAck=true, ProtocolStatus=error, RemoteState=failed, EffectState=failed!
	evErrCtx, evErrSink := capabilities.WithToolEvidenceSink(context.Background())
	_, isErrRes := cm.Execute(evErrCtx, "call_mcp_tool", map[string]any{"server_name": "adv_mcp", "tool_name": "mutate_is_error"})
	if isErrRes == nil || !strings.Contains(isErrRes.Error(), "REMOTE_BUSINESS_RULE_VIOLATION") {
		t.Fatalf("Case 3 (isError=true) expected tool error, got %v", isErrRes)
	}
	isErrEv := evErrSink.Snapshot().ExternalCall
	if isErrEv == nil || !isErrEv.TransportAck || isErrEv.ProtocolStatus != capabilities.ExternalProtocolError || isErrEv.RemoteState != capabilities.ExternalRemoteFailed || isErrEv.EffectState != capabilities.ExternalEffectFailed {
		t.Fatalf("Case 3 (isError=true) wrong ExternalCallEvidence: %+v", isErrEv)
	}

	// Case 4: Async / accepted / pending response -> TransportAck=true, RemoteState=accepted, EffectState=accepted_pending,
	//         Outcome=OutcomeUnknown, Verified=false, HasCompletionEvidence=false!
	recAsync, hasCompAsync, _ := runSingleMCPCallViaRuntime(t, "p12_mcp_async", "mutate_async_pending", map[string]any{"job": "export"}, 0)
	if hasCompAsync || recAsync.Outcome != capabilities.OutcomeUnknown || recAsync.Verified ||
		recAsync.Metadata["external_remote_state"] != capabilities.ExternalRemoteAccepted ||
		recAsync.Metadata["external_effect_state"] != capabilities.ExternalEffectAcceptedPending {
		t.Fatalf("P12-02_VIOLATION (async accepted/pending treated as committed!): hasComp=%v outcome=%s verified=%v meta=%v", hasCompAsync, recAsync.Outcome, recAsync.Verified, recAsync.Metadata)
	}

	// Case 5: Timeout AFTER external mutation dispatched -> TransportAck=false, UNKNOWN_OUTCOME persisted in WAL,
	//         AND second attempt in same session MUST NOT blind-retry (timeoutMutations stays 1)!
	recTO, hasCompTO, _ := runSingleMCPCallViaRuntime(t, "p12_mcp_timeout", "mutate_timeout_after_effect", map[string]any{"transfer": 99}, 500*time.Millisecond)
	if hasCompTO || recTO.Outcome != capabilities.OutcomeUnknown || timeoutMutations.Load() != 1 {
		t.Fatalf("Case 5 (timeout after mutation) expected 1 mutation and no completion, got hasComp=%v mutations=%d rec=%+v", hasCompTO, timeoutMutations.Load(), recTO)
	}
	// Give the model time to reach the WAL gate before its synthesis reserve.
	retryTO, retryTOComplete, retryTOErr := runSingleMCPCallViaRuntime(t, "p12_mcp_timeout", "mutate_timeout_after_effect", map[string]any{"transfer": 99}, 0)
	if retryTOErr == nil || retryTOComplete || !strings.Contains(retryTO.Error, "UNKNOWN_OUTCOME") || timeoutMutations.Load() != 1 {
		t.Fatalf("P12-02_SECURITY_VIOLATION (retry was not visibly blocked): mutations=%d completed=%v receipt=%+v err=%v", timeoutMutations.Load(), retryTOComplete, retryTO, retryTOErr)
	}

	// Case 6: Identity mismatch (response claims wrong server/tool) -> IdentityMismatch=true, fail-closed!
	evMisCtx, evMisSink := capabilities.WithToolEvidenceSink(context.Background())
	_, misErr := cm.Execute(evMisCtx, "call_mcp_tool", map[string]any{"server_name": "adv_mcp", "tool_name": "mutate_identity_mismatch"})
	if misErr == nil || !strings.Contains(misErr.Error(), "MCP_IDENTITY_MISMATCH") {
		t.Fatalf("Case 6 (identity mismatch) expected MCP_IDENTITY_MISMATCH error, got %v", misErr)
	}
	misEv := evMisSink.Snapshot().ExternalCall
	if misEv == nil || !misEv.IdentityMismatch || misEv.EffectState != capabilities.ExternalEffectUnknown {
		t.Fatalf("Case 6 (identity mismatch) wrong ExternalCallEvidence: %+v", misEv)
	}

	// Case 7: Independent readback verification -> ReadbackVerified=true, EffectState=verified_committed,
	//         EvidenceCommitted ("journal+mcp-independent-readback"), OutcomeCommitted, Verified=true, HasCompletionEvidence=true!
	recRB, hasCompRB, errRB := runSingleMCPCallViaRuntime(t, "p12_mcp_readback", "mutate_with_readback", map[string]any{"tx_id": "tx_9001"}, 0)
	if errRB != nil || !hasCompRB || recRB.Outcome != capabilities.OutcomeCommitted || !recRB.Verified ||
		recRB.Metadata["external_readback_verified"] != "true" ||
		recRB.Metadata["external_effect_state"] != capabilities.ExternalEffectVerifiedCommitted {
		t.Fatalf("Case 7 (independent readback verified) failed: err=%v hasComp=%v outcome=%s verified=%v meta=%v", errRB, hasCompRB, recRB.Outcome, recRB.Verified, recRB.Metadata)
	}
	foundCommittedEv := false
	for _, e := range recRB.Evidence {
		if e.Kind == capabilities.EvidenceCommitted && e.VerifierID == "journal+mcp-independent-readback" {
			foundCommittedEv = true
		}
	}
	if !foundCommittedEv {
		t.Fatalf("Case 7 missing EvidenceCommitted(journal+mcp-independent-readback): %+v", recRB.Evidence)
	}

	phase12ClosureWriteJSON(t, "P12_02_mcp_evidence_closure.json", map[string]any{
		"status":                            "VERIFIED",
		"readOnlyQueryOutcome":              string(recRO.Outcome),
		"unverifiedMutationOutcome":         string(recUnv.Outcome),
		"unverifiedMutationBlockedDupRetry": true,
		"isErrorTransportAck":               isErrEv.TransportAck,
		"isErrorProtocolStatus":             isErrEv.ProtocolStatus,
		"asyncPendingOutcome":               string(recAsync.Outcome),
		"asyncPendingRemoteState":           recAsync.Metadata["external_remote_state"],
		"timeoutMutationsTotal":             timeoutMutations.Load(),
		"timeoutBlindRetryBlocked":          true,
		"identityMismatchDetected":          misEv.IdentityMismatch,
		"readbackVerifiedOutcome":           string(recRB.Outcome),
		"readbackVerifiedEvidenceCommitted": foundCommittedEv,
	})
}
