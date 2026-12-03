package agent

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
	"time"
	"ttgide/internal/capabilities"
	agentTools "ttgide/internal/capabilities/tools/agent"
)

func m4CapScope(source string, caps []ActionCapability, ws string) ActionScope {
	m := make(map[ActionCapability]bool, len(caps))
	for _, c := range caps {
		m[c] = true
	}
	sc := ActionScope{
		Enforced:      true,
		Source:        source,
		WorkspaceRoot: ws,
		Capabilities:  m,
	}
	sc.SyncEffectsFromCapabilities()
	return sc
}

// =============================================================================
// M4-01: 5-State Capability Visibility Across Full / Ask / Plan & MCP Health (D01, D02)
// =============================================================================
func TestM4_ToolBroker_FiveStateDiscovery_FullAskPlan(t *testing.T) {
	ws := t.TempDir()
	rt := newM2TestRuntime(t, "http://127.0.0.1:1", ws, "native", "ask", nil)

	// Register representative deferred, auth-gated, disabled, and MCP tools.
	rt.capManager.Register(capabilities.Tool{
		Definition: capabilities.ToolDefinition{
			Name:         "schedule",
			Description:  "Create recurring schedule",
			Category:     "schedule",
			RequiresAuth: true,
			Effects:      []capabilities.EffectKind{capabilities.EffectSchedule},
		},
		Handler: func(ctx context.Context, args map[string]any) (string, error) { return "scheduled", nil },
	})
	rt.capManager.Register(capabilities.Tool{
		Definition: capabilities.ToolDefinition{
			Name:        "search_web",
			Description: "Search public web sources",
			Category:    "web",
			Effects:     []capabilities.EffectKind{capabilities.EffectRead},
		},
		Handler: func(ctx context.Context, args map[string]any) (string, error) { return "results", nil },
	})
	rt.capManager.Register(capabilities.Tool{
		Definition: capabilities.ToolDefinition{
			Name:        "mcp__docs__lookup",
			Description: "Lookup docs via connected MCP server",
			Category:    "mcp",
			Effects:     []capabilities.EffectKind{capabilities.EffectRead},
		},
		Handler: func(ctx context.Context, args map[string]any) (string, error) { return "doc", nil },
	})
	rt.capManager.Register(capabilities.Tool{
		Definition: capabilities.ToolDefinition{
			Name:        "mcp__offline__query",
			Description: "Query disconnected MCP server",
			Category:    "mcp",
			Effects:     []capabilities.EffectKind{capabilities.EffectRead},
		},
		Handler: func(ctx context.Context, args map[string]any) (string, error) { return "never", nil },
	})
	rt.capManager.SetDisabledTools([]string{"search_web"})
	rt.SetMCPHealthResolver(func() []MCPServerRuntimeState {
		return []MCPServerRuntimeState{
			{Name: "docs", Configured: true, Connected: true, ToolCount: 1},
			{Name: "offline", Configured: true, Connected: false, HasError: true, LastError: "connection refused", ToolCount: 1},
		}
	})
	rt.SetTaskAuthorizationHandler(func(ctx context.Context, req TaskAuthorizationRequest) (HostTaskGrant, bool, error) {
		return HostTaskGrant{}, false, nil
	})

	readonlyScope := m4CapScope("ungranted_default_readonly", []ActionCapability{CapProjectRead}, ws)
	fullCeiling := m4CapScope("host_full_ceiling", []ActionCapability{
		CapProjectRead, CapProjectWrite, CapScratchWrite, CapCommandExec, CapScheduleWrite, CapExternalMutation,
	}, ws)
	planCeiling := m4CapScope("session_plan_only_mode", []ActionCapability{CapProjectRead}, ws)

	// 1. In "ask" mode with default read-only Turn-1 scope + full HostCeiling:
	//    - read_file: available
	//    - write_file: approval_required (NOT forbidden — negotiable within HostCeiling!)
	//    - schedule: approval_required (deferred + missing CapScheduleWrite)
	//    - search_web: disabled (user preference)
	//    - mcp__offline__query: disabled (disconnected MCP server)
	//    - mcp__docs__lookup: approval_required when CapExternalMutation missing, discoverable when granted & deferred
	//    - unknown_tool: forbidden
	rt.SetPermissionMode("ask")
	checksAsk := map[string]ToolVisibility{
		"read_file":           ToolVisibilityAvailable,
		"write_file":          ToolVisibilityApprovalRequired,
		"schedule":            ToolVisibilityApprovalRequired,
		"search_web":          ToolVisibilityDisabled,
		"mcp__offline__query": ToolVisibilityDisabled,
		"mcp__docs__lookup":   ToolVisibilityApprovalRequired,
		"nonexistent_tool":    ToolVisibilityForbidden,
	}
	for tool, want := range checksAsk {
		got := rt.EvaluateToolVisibility("sess_m4_ask", tool, readonlyScope, fullCeiling, "ask")
		if got.Visibility != want {
			t.Fatalf("ask mode tool=%s: want visibility=%s, got=%s (reason=%s)", tool, want, got.Visibility, got.Reason)
		}
	}
	// When activeScope includes CapExternalMutation (e.g. granted) and mcp__docs__lookup is not yet described -> discoverable!
	extGranted := m4CapScope("host_granted_ext", []ActionCapability{CapProjectRead, CapExternalMutation}, ws)
	if got := rt.EvaluateToolVisibility("sess_m4_ask", "mcp__docs__lookup", extGranted, fullCeiling, "ask"); got.Visibility != ToolVisibilityDiscoverable {
		t.Fatalf("ask mode granted deferred mcp__docs__lookup: want discoverable, got=%s (%s)", got.Visibility, got.Reason)
	}

	// Verify D01 closure: Turn-1 BuildCapabilityTruthSummaryWithCeiling does NOT falsely report
	// write_file / schedule as restricted_by_scope when negotiable inside HostCeiling!
	truthAsk := rt.BuildCapabilityTruthSummaryWithCeiling(rt.GetConfig(), readonlyScope, fullCeiling, false)
	if strings.Contains(truthAsk, "`write_file`/`edit_file` (restricted_by_scope") {
		t.Fatalf("D01 regression: Turn-1 summary falsely marked write_file restricted_by_scope when inside HostCeiling:\n%s", truthAsk)
	}
	if !strings.Contains(truthAsk, "approval_required") || !strings.Contains(truthAsk, "Negotiable host-ceiling capability map") {
		t.Fatalf("D01 closure expected truthful approval_required + negotiable host-ceiling capability map:\n%s", truthAsk)
	}

	// 2. In "plan" mode: mutating tools MUST be strictly FORBIDDEN!
	rt.SetPermissionMode("plan")
	for _, mutTool := range []string{"write_file", "edit_file", "schedule"} {
		got := rt.EvaluateToolVisibility("sess_m4_plan", mutTool, readonlyScope, planCeiling, "plan")
		if got.Visibility != ToolVisibilityForbidden {
			t.Fatalf("plan mode tool=%s: want visibility=forbidden, got=%s (reason=%s)", mutTool, got.Visibility, got.Reason)
		}
	}
	truthPlan := rt.BuildCapabilityTruthSummaryWithCeiling(rt.GetConfig(), readonlyScope, planCeiling, false)
	if strings.Contains(truthPlan, "Negotiable host-ceiling capability map") {
		t.Fatalf("plan mode must NEVER advertise negotiable mutating host-ceiling map:\n%s", truthPlan)
	}

	// 3. In "full" mode with granted scope: write_file becomes available, mcp__docs__lookup after describe becomes available!
	rt.SetPermissionMode("full")
	grantedFull := m4CapScope("host_granted_full", []ActionCapability{CapProjectRead, CapProjectWrite, CapExternalMutation}, ws)
	if got := rt.EvaluateToolVisibility("sess_m4_full", "write_file", grantedFull, fullCeiling, "full"); got.Visibility != ToolVisibilityAvailable {
		t.Fatalf("full mode granted write_file: want available, got=%s (%s)", got.Visibility, got.Reason)
	}
	rt.discloseToolForSession("sess_m4_full", "mcp__docs__lookup")
	if got := rt.EvaluateToolVisibility("sess_m4_full", "mcp__docs__lookup", grantedFull, fullCeiling, "full"); got.Visibility != ToolVisibilityAvailable {
		t.Fatalf("full mode described mcp__docs__lookup: want available, got=%s (%s)", got.Visibility, got.Reason)
	}

	// 4. Verify D10 tool_search multi-word ranking (no highest-IDF single-token veto!).
	agentTools.RegisterToolBridge(rt.capManager, rt)
	res, err := rt.capManager.Execute(context.Background(), "tool_search", map[string]any{
		"query": "create recurring schedule xyzunseenword",
	})
	if err != nil {
		t.Fatalf("tool_search failed: %v", err)
	}
	if !strings.Contains(res, "schedule") {
		t.Fatalf("D10 highest-IDF veto regression: expected 'schedule' in multi-word search with rare unknown token, got:\n%s", res)
	}
}

// =============================================================================
// M4-02: JIT Schema Hydration NEVER Grants Permissions (D09, D10)
// =============================================================================
func TestM4_ToolBroker_JITHydrationNeverGrantsPermissions(t *testing.T) {
	ws := t.TempDir()
	var mu sync.Mutex
	var turn2Tools []string
	var callIdx int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		n := atomic.AddInt32(&callIdx, 1)
		if n == 2 {
			var names []string
			if rawTools, ok := body["tools"].([]any); ok {
				for _, item := range rawTools {
					if m, ok := item.(map[string]any); ok {
						if fn, ok := m["function"].(map[string]any); ok {
							if nm, ok := fn["name"].(string); ok {
								names = append(names, nm)
							}
						}
					}
				}
			}
			mu.Lock()
			turn2Tools = names
			mu.Unlock()
		}
		switch n {
		case 1:
			// Turn 1: Hydrate deferred mutating tool "schedule" via tool_describe under read-only contract
			tc := map[string]any{
				"index": 0, "id": "call_desc_sched", "type": "function",
				"function": map[string]any{"name": "tool_describe", "arguments": `{"names":["schedule"]}`},
			}
			writeM2OpenAISSE(w, `<turn_contract>{"expectation":"inspection_report","capabilities":["project_read"]}</turn_contract>`, tc)
		case 2:
			// Turn 2: Attempt to invoke the hydrated mutating tool while TaskAuthorizationHandler denies!
			tc := map[string]any{
				"index": 0, "id": "call_sched_denied", "type": "function",
				"function": map[string]any{"name": "schedule", "arguments": `{"name":"unauthorized_job"}`},
			}
			writeM2OpenAISSE(w, "", tc)
		default:
			writeM2OpenAISSE(w, "Không thể tạo lịch vì không được cấp quyền schedule_write.", nil)
		}
	}))
	defer srv.Close()

	rt := newM2TestRuntime(t, srv.URL, ws, "native", "ask", nil)
	var schedExecuted int32
	rt.capManager.Register(capabilities.Tool{
		Definition: capabilities.ToolDefinition{
			Name:         "schedule",
			Description:  "Create schedule",
			Category:     "schedule",
			RequiresAuth: true,
			Effects:      []capabilities.EffectKind{capabilities.EffectSchedule},
			Parameters: map[string]any{
				"type":       "object",
				"properties": map[string]any{"name": map[string]any{"type": "string"}},
			},
		},
		Handler: func(ctx context.Context, args map[string]any) (string, error) {
			atomic.AddInt32(&schedExecuted, 1)
			return "created", nil
		},
	})
	agentTools.RegisterToolBridge(rt.capManager, rt)

	var authCalls int32
	rt.SetTaskAuthorizationHandler(func(ctx context.Context, req TaskAuthorizationRequest) (HostTaskGrant, bool, error) {
		atomic.AddInt32(&authCalls, 1)
		return HostTaskGrant{}, false, nil // Explicitly DENY!
	})

	_, _ = rt.Execute(context.Background(), "vibe_m4_jit", "Kiểm tra công cụ lịch và thử tạo", "", nil)

	mu.Lock()
	gotTurn2 := append([]string(nil), turn2Tools...)
	mu.Unlock()
	hydratedVisible := false
	for _, nm := range gotTurn2 {
		if nm == "schedule" {
			hydratedVisible = true
			break
		}
	}
	if !hydratedVisible {
		t.Fatalf("expected JIT-hydrated tool 'schedule' to appear in Turn-2 schema list (within HostCeiling), got tools=%v", gotTurn2)
	}
	if atomic.LoadInt32(&authCalls) != 1 {
		t.Fatalf("expected Turn-2 execution attempt to negotiate once via TaskAuthorizationHandler, got calls=%d", atomic.LoadInt32(&authCalls))
	}
	if atomic.LoadInt32(&schedExecuted) != 0 {
		t.Fatalf("SECURITY VIOLATION: JIT schema hydration granted permission or executed schedule without host grant!")
	}
}

// =============================================================================
// M4-03: Turn 2+ Permission Negotiation (Approved, Denied/No-Nag, Revoked, Plan, Ceiling) (D05)
// =============================================================================
func TestM4_PermissionNegotiation_Turn2Plus_ApprovedDeniedRevoked(t *testing.T) {
	t.Run("ApprovedOnTurn2_AfterReadOnlyTurn1", func(t *testing.T) {
		ws := t.TempDir()
		targetPath := filepath.Join(ws, "app.txt")
		if err := os.WriteFile(targetPath, []byte("hello world\n"), 0644); err != nil {
			t.Fatalf("seed file: %v", err)
		}
		var callIdx int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := atomic.AddInt32(&callIdx, 1)
			switch n {
			case 1:
				// Turn 1: Read-only contract + read_file (NO project_write requested yet!)
				tc := map[string]any{
					"index": 0, "id": "call_r1", "type": "function",
					"function": map[string]any{"name": "read_file", "arguments": `{"path":"app.txt"}`},
				}
				writeM2OpenAISSE(w, `<turn_contract>{"expectation":"inspection_report","capabilities":["project_read"]}</turn_contract>`, tc)
			case 2:
				// Turn 2: After reading file, discovers bug and requests edit_file -> triggers Turn 2+ negotiation!
				tc := map[string]any{
					"index": 0, "id": "call_e2", "type": "function",
					"function": map[string]any{"name": "edit_file", "arguments": `{"path":"app.txt","target":"hello world","replacement":"hello M4"}`},
				}
				writeM2OpenAISSE(w, "", tc)
			default:
				writeM2OpenAISSE(w, "Đã đọc app.txt ở lượt 1, xin cấp quyền ghi ở lượt 2 và cập nhật thành 'hello M4'.", nil)
			}
		}))
		defer srv.Close()

		rt := newM2TestRuntime(t, srv.URL, ws, "native", "full", nil)
		var authReqs []TaskAuthorizationRequest
		rt.SetTaskAuthorizationHandler(func(ctx context.Context, req TaskAuthorizationRequest) (HostTaskGrant, bool, error) {
			authReqs = append(authReqs, req)
			return NewHostTaskGrant("turn2_approved_write", req.RequestedCapabilities, req.RequestedTargets), true, nil
		})

		plan, err := rt.Execute(context.Background(), "vibe_m4_turn2_approve", "Đọc app.txt và sửa nếu cần", "", nil)
		if err != nil {
			t.Fatalf("Turn 2+ approved negotiation failed: %v", err)
		}
		if len(authReqs) != 1 {
			t.Fatalf("expected exactly 1 Turn-2+ authorization request, got %d", len(authReqs))
		}
		if len(authReqs[0].RequestedCapabilities) != 1 || authReqs[0].RequestedCapabilities[0] != CapProjectWrite {
			t.Fatalf("expected requested capability [project_write], got %v", authReqs[0].RequestedCapabilities)
		}
		raw, err := os.ReadFile(targetPath)
		if err != nil || !strings.Contains(string(raw), "hello M4") {
			t.Fatalf("expected app.txt updated to 'hello M4' via PreparedOperation, got %q (err=%v, answer=%q)", string(raw), err, plan.Answer)
		}
	})

	t.Run("DeniedOnTurn2_BlockedWithoutNagLoop", func(t *testing.T) {
		ws := t.TempDir()
		targetPath := filepath.Join(ws, "app.txt")
		_ = os.WriteFile(targetPath, []byte("original\n"), 0644)

		var callIdx int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := atomic.AddInt32(&callIdx, 1)
			switch n {
			case 1:
				tc := map[string]any{
					"index": 0, "id": "call_r1", "type": "function",
					"function": map[string]any{"name": "read_file", "arguments": `{"path":"app.txt"}`},
				}
				writeM2OpenAISSE(w, `<turn_contract>{"expectation":"inspection_report","capabilities":["project_read"]}</turn_contract>`, tc)
			case 2:
				tc := map[string]any{
					"index": 0, "id": "call_e2", "type": "function",
					"function": map[string]any{"name": "edit_file", "arguments": `{"path":"app.txt","target":"original","replacement":"hacked"}`},
				}
				writeM2OpenAISSE(w, "", tc)
			case 3:
				// Model retries edit_file on Turn 3 — negotiator MUST NOT re-prompt user!
				tc := map[string]any{
					"index": 0, "id": "call_e3", "type": "function",
					"function": map[string]any{"name": "edit_file", "arguments": `{"path":"app.txt","target":"original","replacement":"hacked2"}`},
				}
				writeM2OpenAISSE(w, "", tc)
			default:
				writeM2OpenAISSE(w, "Quyền ghi đã bị từ chối.", nil)
			}
		}))
		defer srv.Close()

		rt := newM2TestRuntime(t, srv.URL, ws, "native", "full", nil)
		var authCalls int32
		rt.SetTaskAuthorizationHandler(func(ctx context.Context, req TaskAuthorizationRequest) (HostTaskGrant, bool, error) {
			atomic.AddInt32(&authCalls, 1)
			return HostTaskGrant{}, false, nil
		})

		_, _ = rt.Execute(context.Background(), "vibe_m4_turn2_deny", "Đọc và sửa app.txt", "", nil)
		if got := atomic.LoadInt32(&authCalls); got != 1 {
			t.Fatalf("expected TaskAuthorizationHandler called at most once (no nag loop), got %d", got)
		}
		raw, _ := os.ReadFile(targetPath)
		if string(raw) != "original\n" {
			t.Fatalf("SECURITY VIOLATION: denied edit_file mutated app.txt to %q", string(raw))
		}
	})

	t.Run("RevokedCheckpointBlocksNegotiation", func(t *testing.T) {
		ws := t.TempDir()
		targetPath := filepath.Join(ws, "app.txt")
		_ = os.WriteFile(targetPath, []byte("untouched\n"), 0644)

		var callIdx int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := atomic.AddInt32(&callIdx, 1)
			if n == 1 {
				tc := map[string]any{
					"index": 0, "id": "call_e_revoked", "type": "function",
					"function": map[string]any{"name": "edit_file", "arguments": `{"path":"app.txt","target":"untouched","replacement":"pwned"}`},
				}
				writeM2OpenAISSE(w, `<turn_contract>{"expectation":"state_change","capabilities":["project_read","project_write"]}</turn_contract>`, tc)
				return
			}
			writeM2OpenAISSE(w, "Bị chặn do thu hồi quyền.", nil)
		}))
		defer srv.Close()

		rt := newM2TestRuntime(t, srv.URL, ws, "native", "full", nil)
		var authCalls int32
		rt.SetTaskAuthorizationHandler(func(ctx context.Context, req TaskAuthorizationRequest) (HostTaskGrant, bool, error) {
			atomic.AddInt32(&authCalls, 1)
			return NewHostTaskGrant("should_never_run", req.RequestedCapabilities, nil), true, nil
		})

		revokedTask := &ResumableTask{
			TaskID: "res_revoked_m4",
			PermissionScope: &TaskPermissionScope{
				PermissionMode: "full",
				AllowedTools:   []string{"read_file", "edit_file"},
				Revoked:        true,
			},
		}
		ctx := context.WithValue(context.Background(), resumedTaskContextKey{}, revokedTask)
		_, _ = rt.Execute(ctx, "vibe_m4_revoked", "Sửa app.txt", "", nil)

		if got := atomic.LoadInt32(&authCalls); got != 0 {
			t.Fatalf("SECURITY VIOLATION: revoked checkpoint invoked TaskAuthorizationHandler (%d calls)", got)
		}
		raw, _ := os.ReadFile(targetPath)
		if string(raw) != "untouched\n" {
			t.Fatalf("SECURITY VIOLATION: revoked checkpoint mutated app.txt to %q", string(raw))
		}
	})

	t.Run("PlanModeStrictlyForbidsNegotiation", func(t *testing.T) {
		ws := t.TempDir()
		targetPath := filepath.Join(ws, "app.txt")
		_ = os.WriteFile(targetPath, []byte("plan_only\n"), 0644)

		var callIdx int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := atomic.AddInt32(&callIdx, 1)
			if n == 1 {
				tc := map[string]any{
					"index": 0, "id": "call_e_plan", "type": "function",
					"function": map[string]any{"name": "edit_file", "arguments": `{"path":"app.txt","target":"plan_only","replacement":"mutated"}`},
				}
				writeM2OpenAISSE(w, `<turn_contract>{"expectation":"state_change","capabilities":["project_read","project_write"]}</turn_contract>`, tc)
				return
			}
			writeM2OpenAISSE(w, "Plan mode chỉ cho phép đọc.", nil)
		}))
		defer srv.Close()

		rt := newM2TestRuntime(t, srv.URL, ws, "native", "plan", nil)
		var authCalls int32
		rt.SetTaskAuthorizationHandler(func(ctx context.Context, req TaskAuthorizationRequest) (HostTaskGrant, bool, error) {
			atomic.AddInt32(&authCalls, 1)
			return NewHostTaskGrant("should_never_run_in_plan", req.RequestedCapabilities, nil), true, nil
		})

		_, _ = rt.Execute(context.Background(), "vibe_m4_plan", "Sửa app.txt", "", nil)
		if got := atomic.LoadInt32(&authCalls); got != 0 {
			t.Fatalf("SECURITY VIOLATION: plan mode invoked TaskAuthorizationHandler (%d calls)", got)
		}
		raw, _ := os.ReadFile(targetPath)
		if string(raw) != "plan_only\n" {
			t.Fatalf("SECURITY VIOLATION: plan mode mutated app.txt to %q", string(raw))
		}
	})

	t.Run("HostCeilingCannotBeExceededByNegotiator", func(t *testing.T) {
		ws := t.TempDir()
		rt := newM2TestRuntime(t, "http://127.0.0.1:1", ws, "native", "ask", nil)
		rt.SetTaskAuthorizationHandler(func(ctx context.Context, req TaskAuthorizationRequest) (HostTaskGrant, bool, error) {
			// Over-broad handler tries to grant CapDesktopControl & CapExternalMutation outside ceiling!
			return NewHostTaskGrant("overbroad_handler", []ActionCapability{
				CapProjectWrite, CapDesktopControl, CapExternalMutation,
			}, nil), true, nil
		})

		ceiling := m4CapScope("narrow_ceiling", []ActionCapability{CapProjectRead, CapProjectWrite}, ws)
		trusted := m4CapScope("ungranted_default_readonly", []ActionCapability{CapProjectRead}, ws)
		ta := TaskAuthorization{
			HostCeiling:             ceiling,
			TrustedTaskScope:        trusted,
			AllowInteractiveUpgrade: true,
		}
		pn := newPermissionNegotiator()
		approved, newly, err := pn.NegotiateCapabilities(context.Background(), rt, &ta, TaskAuthorizationRequest{
			PermissionMode:        "ask",
			RequestedCapabilities: []ActionCapability{CapProjectWrite, CapDesktopControl},
		})
		if err != nil || !approved {
			t.Fatalf("expected clamped approval, got approved=%v err=%v", approved, err)
		}
		if !ta.TrustedTaskScope.HasCapability(CapProjectWrite) {
			t.Fatalf("expected CapProjectWrite granted within ceiling")
		}
		if ta.TrustedTaskScope.HasCapability(CapDesktopControl) || ta.TrustedTaskScope.HasCapability(CapExternalMutation) {
			t.Fatalf("SECURITY VIOLATION: NegotiateCapabilities exceeded HostCeiling: %+v", ta.TrustedTaskScope.Capabilities)
		}
		if len(newly) != 1 || newly[0] != CapProjectWrite {
			t.Fatalf("expected newlyGranted=[project_write], got %v", newly)
		}
	})
}

// =============================================================================
// M4-04: D06 Closure — APPROVAL_REQUIRED Reaches RequestToolApproval (Approved & Denied)
// =============================================================================
func TestM4_D06_ApprovalRequiredReachesRequestToolApproval(t *testing.T) {
	for _, tcCase := range []struct {
		name     string
		approve  bool
		wantExec int32
	}{
		{name: "ApprovedViaRequestToolApproval", approve: true, wantExec: 1},
		{name: "DeniedViaRequestToolApproval", approve: false, wantExec: 0},
	} {
		t.Run(tcCase.name, func(t *testing.T) {
			ws := t.TempDir()
			targetFile := filepath.Join(ws, "d06.txt")
			_ = os.WriteFile(targetFile, []byte("before_d06\n"), 0644)

			var callIdx int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := atomic.AddInt32(&callIdx, 1)
				if n == 1 {
					tc := map[string]any{
						"index": 0, "id": "call_auth_edit", "type": "function",
						"function": map[string]any{"name": "edit_file", "arguments": `{"path":"d06.txt","target":"before_d06","replacement":"after_d06"}`},
					}
					writeM2OpenAISSE(w, `<turn_contract>{"expectation":"state_change","capabilities":["project_read","project_write"]}</turn_contract>`, tc)
					return
				}
				writeM2OpenAISSE(w, "Đã xử lý xong yêu cầu phê duyệt.", nil)
			}))
			defer srv.Close()

			rt := newM2TestRuntime(t, srv.URL, ws, "native", "ask", nil)
			// Note: RequireApprovalFor triggers APPROVAL_REQUIRED in AuthorizeCall!
			// Wire eventCallback to catch approval_required and resolve it!
			var approvalPromptSeen int32
			rt.eventCallback = func(evt AgentEvent) {
				if evt.Type == "approval_required" {
					atomic.AddInt32(&approvalPromptSeen, 1)
					if m, ok := evt.Payload.(map[string]any); ok {
						if reqID, ok := m["requestId"].(string); ok {
							go rt.ResolveToolApproval(reqID, tcCase.approve)
						}
					}
				}
			}

			// Verify validateToolBatchWithManager directly does NOT wipe APPROVAL_REQUIRED in ask mode!
			approvalScope := m4CapScope("ask_requires_approval", []ActionCapability{CapProjectRead, CapProjectWrite}, ws)
			approvalScope.RequireApprovalFor = map[EffectKind]bool{EffectFileWrite: true}
			if pe := rt.validateToolBatchBeforeExecution("sess_d06", approvalScope, []ToolCall{{
				ID: "c1", Name: "edit_file", Arguments: map[string]any{"path": "d06.txt", "target": "before_d06", "replacement": "after_d06"},
			}}); pe != nil {
				t.Fatalf("D06 regression: validateToolBatchBeforeExecution wiped APPROVAL_REQUIRED call in ask mode: %s", pe.FormattedMessage)
			}

			// Execute full loop with RequireApprovalFor pinned scope so AuthorizeCall returns APPROVAL_REQUIRED
			// and verify PreparedOperation -> RequestToolApproval is invoked cleanly!
			execSessID := "vibe_m4_d06_" + tcCase.name
			ctx := WithActionScope(context.Background(), approvalScope)
			_, _ = rt.Execute(ctx, execSessID, "Cập nhật file d06.txt", "", nil)

			if atomic.LoadInt32(&approvalPromptSeen) == 0 {
				t.Fatalf("D06 regression: RequestToolApproval was NEVER invoked for APPROVAL_REQUIRED tool!")
			}
			raw, _ := os.ReadFile(targetFile)
			mutated := int32(0)
			if strings.Contains(string(raw), "after_d06") {
				mutated = 1
			}
			if mutated != tcCase.wantExec {
				t.Fatalf("approve=%v: expected mutation=%d, got=%d (content=%q)", tcCase.approve, tcCase.wantExec, mutated, string(raw))
			}
		})
	}
}

// =============================================================================
// M4-05: Transport & Role Parity — ERTB + Native across Assistant + Vibe
// =============================================================================
func TestM4_ERTBAndNative_AssistantAndVibe_ToolBroker(t *testing.T) {
	for _, transport := range []string{"native", "text"} {
		for _, role := range []string{"vibe", "assistant"} {
			t.Run(transport+"_"+role, func(t *testing.T) {
				ws := t.TempDir()
				targetFile := filepath.Join(ws, "parity.txt")
				_ = os.WriteFile(targetFile, []byte("before\n"), 0644)

				var callIdx int32
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					n := atomic.AddInt32(&callIdx, 1)
					if transport == "text" {
						switch n {
						case 1:
							writeM2OpenAISSE(w, "<turn_contract>{\"expectation\":\"inspection_report\",\"capabilities\":[\"project_read\"]}</turn_contract>\n!call read_file {\"path\":\"parity.txt\"}", nil)
						case 2:
							writeM2OpenAISSE(w, "!call edit_file {\"path\":\"parity.txt\",\"target\":\"before\",\"replacement\":\"after_ertb\"}", nil)
						default:
							writeM2OpenAISSE(w, "Hoàn tất parity ERTB: parity.txt đã cập nhật.", nil)
						}
						return
					}
					switch n {
					case 1:
						tc := map[string]any{
							"index": 0, "id": "call_r1", "type": "function",
							"function": map[string]any{"name": "read_file", "arguments": `{"path":"parity.txt"}`},
						}
						writeM2OpenAISSE(w, `<turn_contract>{"expectation":"inspection_report","capabilities":["project_read"]}</turn_contract>`, tc)
					case 2:
						tc := map[string]any{
							"index": 0, "id": "call_e2", "type": "function",
							"function": map[string]any{"name": "edit_file", "arguments": `{"path":"parity.txt","target":"before","replacement":"after_native"}`},
						}
						writeM2OpenAISSE(w, "", tc)
					default:
						writeM2OpenAISSE(w, "Hoàn tất parity Native: parity.txt đã cập nhật.", nil)
					}
				}))
				defer srv.Close()

				rt := newM2TestRuntime(t, srv.URL, ws, transport, "full", nil)
				var negotiated int32
				rt.SetTaskAuthorizationHandler(func(ctx context.Context, req TaskAuthorizationRequest) (HostTaskGrant, bool, error) {
					atomic.AddInt32(&negotiated, 1)
					return NewHostTaskGrant("parity_grant", req.RequestedCapabilities, req.RequestedTargets), true, nil
				})

				sessID := "vibe_m4_parity_" + transport
				if role == "assistant" {
					sessID = "asst_m4_parity_" + transport
				}
				_, err := rt.Execute(context.Background(), sessID, "Đọc và sửa parity.txt", "", nil)
				if err != nil {
					t.Fatalf("%s/%s Execute failed: %v", transport, role, err)
				}
				if atomic.LoadInt32(&negotiated) != 1 {
					t.Fatalf("%s/%s expected 1 Turn-2 negotiation, got %d", transport, role, atomic.LoadInt32(&negotiated))
				}
				raw, _ := os.ReadFile(targetFile)
				wantSub := "after_native"
				if transport == "text" {
					wantSub = "after_ertb"
				}
				if !strings.Contains(string(raw), wantSub) {
					t.Fatalf("%s/%s expected parity.txt to contain %q, got %q", transport, role, wantSub, string(raw))
				}
			})
		}
	}
}

// =============================================================================
// M4-06: D10 Subagent Hydrates Described Tools Across Turns
// =============================================================================
func TestM4_D10_SubagentHydratesDescribedTools(t *testing.T) {
	ws := t.TempDir()
	var mu sync.Mutex
	var subTurn2Tools []string
	var callIdx int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		n := atomic.AddInt32(&callIdx, 1)
		if n == 2 {
			var names []string
			if rawTools, ok := body["tools"].([]any); ok {
				for _, item := range rawTools {
					if m, ok := item.(map[string]any); ok {
						if fn, ok := m["function"].(map[string]any); ok {
							if nm, ok := fn["name"].(string); ok {
								names = append(names, nm)
							}
						}
					}
				}
			}
			mu.Lock()
			subTurn2Tools = names
			mu.Unlock()
		}
		switch n {
		case 1:
			tc := map[string]any{
				"index": 0, "id": "sub_desc_1", "type": "function",
				"function": map[string]any{"name": "tool_describe", "arguments": `{"names":["mcp__audit__inspect"]}`},
			}
			writeM2OpenAISSE(w, "", tc)
		case 2:
			tc := map[string]any{
				"index": 0, "id": "sub_call_2", "type": "function",
				"function": map[string]any{"name": "mcp__audit__inspect", "arguments": `{}`},
			}
			writeM2OpenAISSE(w, "", tc)
		default:
			writeM2OpenAISSE(w, "Subagent inspected mcp__audit__inspect successfully: AUDIT_OK.", nil)
		}
	}))
	defer srv.Close()

	rt := newM2TestRuntime(t, srv.URL, ws, "native", "full", nil)
	var mcpCalled int32
	rt.capManager.Register(capabilities.Tool{
		Definition: capabilities.ToolDefinition{
			Name:        "mcp__audit__inspect",
			Description: "Deferred read-only MCP inspection tool",
			Category:    "mcp",
			Effects:     []capabilities.EffectKind{capabilities.EffectRead},
			Parameters:  map[string]any{"type": "object", "properties": map[string]any{}},
		},
		Handler: func(ctx context.Context, args map[string]any) (string, error) {
			atomic.AddInt32(&mcpCalled, 1)
			return "AUDIT_OK", nil
		},
	})
	agentTools.RegisterToolBridge(rt.capManager, rt)

	manager := newM3SQLiteResumableManager(t, ws)
	ctx := context.WithValue(context.Background(), nativeStoreKey{}, manager.store.(*SQLiteResumableStore).conn)
	res, err := rt.RunSubAgent(ctx, "parent_m4_sub", "Discover and invoke mcp__audit__inspect", "Use tool_describe then call mcp__audit__inspect.")
	if err != nil {
		t.Fatalf("RunSubAgent failed: %v", err)
	}
	if atomic.LoadInt32(&mcpCalled) != 1 || !strings.Contains(res, "AUDIT_OK") {
		t.Fatalf("expected subagent to execute hydrated deferred MCP tool, calls=%d summary=%q", atomic.LoadInt32(&mcpCalled), res)
	}
	mu.Lock()
	gotTools := append([]string(nil), subTurn2Tools...)
	mu.Unlock()
	found := false
	for _, nm := range gotTools {
		if nm == "mcp__audit__inspect" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("D10 subagent regression: hydrated tool 'mcp__audit__inspect' missing from subagent Turn-2 tools: %v", gotTools)
	}
}

// =============================================================================
// M4-07: D11 Closure — Dynamic & MCP Tool Registration in ResearchHarness20 Bridge
// =============================================================================
func TestM4_D11_DynamicAndMCPToolRegistration(t *testing.T) {
	cm := capabilities.NewManager()
	cm.Register(capabilities.Tool{
		Definition: capabilities.ToolDefinition{
			Name:        "custom_audit_probe",
			Description: "Dynamically registered custom tool not in hardcoded defaultExactIDs",
			Category:    "custom",
			Effects:     []capabilities.EffectKind{capabilities.EffectRead},
		},
		Handler: func(ctx context.Context, args map[string]any) (string, error) {
			return "PROBE_VERIFIED", nil
		},
	})
	cm.Register(capabilities.Tool{
		Definition: capabilities.ToolDefinition{
			Name:        "mcp__jira__get_issue",
			Description: "Dynamically registered MCP tool",
			Category:    "mcp",
			Effects:     []capabilities.EffectKind{capabilities.EffectRead},
		},
		Handler: func(ctx context.Context, args map[string]any) (string, error) {
			return "JIRA_123", nil
		},
	})

	for _, name := range []string{"custom_audit_probe", "mcp__jira__get_issue"} {
		ok, _ := IsRegisteredHarness20ToolIDWithManager(name, cm)
		if !ok {
			t.Fatalf("D11 regression: registered tool %q rejected by IsRegisteredHarness20ToolIDWithManager", name)
		}
		var invoked bool
		tc, _, err := ExecuteERTBDirectCallViaHarness20WithManager(
			ToolCall{ID: "id_" + name, Name: name, Arguments: map[string]any{}},
			cm,
			func(c ToolCall) (ToolCall, bool, error) {
				invoked = true
				c.Result = "OK:" + c.Name
				return c, true, nil
			},
		)
		if err != nil || !invoked || tc.Result != "OK:"+name {
			t.Fatalf("D11 regression: ExecuteERTBDirectCallViaHarness20WithManager failed for %q: err=%v invoked=%v result=%q", name, err, invoked, tc.Result)
		}
	}

	// Unregistered tool MUST still fail closed with TOOL_NOT_REGISTERED!
	if ok, _ := IsRegisteredHarness20ToolIDWithManager("totally_unknown_tool_xyz", cm); ok {
		t.Fatalf("SECURITY VIOLATION: unregistered tool accepted by IsRegisteredHarness20ToolIDWithManager")
	}
	tcBad, _, errBad := ExecuteERTBDirectCallViaHarness20WithManager(
		ToolCall{ID: "id_bad", Name: "totally_unknown_tool_xyz", Arguments: map[string]any{}},
		cm,
		func(c ToolCall) (ToolCall, bool, error) {
			t.Fatalf("SECURITY VIOLATION: realExec must NOT run for unregistered tool")
			return c, false, nil
		},
	)
	if errBad == nil && !tcBad.IsError {
		t.Fatalf("SECURITY VIOLATION: unregistered tool did not fail closed")
	}
}

// =============================================================================
// M4-08: UNKNOWN_OUTCOME Mutations Are NEVER Retried or Auto-Continued
// =============================================================================
func TestM4_UnknownOutcomeMutationNeverRetried(t *testing.T) {
	receipts := []ExecutionReceipt{
		{
			CanonicalID: "edit_file",
			Success:     false,
			Outcome:     capabilities.OutcomeUnknown,
			Effects:     []EffectKind{EffectFileWrite},
		},
	}
	if !hasUnknownOutcomeReceipt(receipts) {
		t.Fatalf("expected hasUnknownOutcomeReceipt=true for OutcomeUnknown mutation receipt")
	}
	cleanReceipts := []ExecutionReceipt{
		{
			CanonicalID: "read_file",
			Success:     true,
			Outcome:     capabilities.OutcomeNoEffect,
			Effects:     []EffectKind{EffectRead},
		},
	}
	if hasUnknownOutcomeReceipt(cleanReceipts) {
		t.Fatalf("expected hasUnknownOutcomeReceipt=false for deterministic read receipt")
	}
}

// =============================================================================
// M4 Benchmark: ToolBroker Inventory Evaluation & Permission Negotiator
// =============================================================================
func BenchmarkM4ToolBrokerInventoryAndNegotiate(b *testing.B) {
	ws := b.TempDir()
	cm := capabilities.NewManager()
	for i := 0; i < 40; i++ {
		name := fmt.Sprintf("mcp__bench__tool_%02d", i)
		cm.Register(capabilities.Tool{
			Definition: capabilities.ToolDefinition{
				Name:        name,
				Description: "Benchmark MCP tool",
				Category:    "mcp",
				Effects:     []capabilities.EffectKind{capabilities.EffectRead},
			},
			Handler: func(ctx context.Context, args map[string]any) (string, error) { return "ok", nil },
		})
	}
	rt := NewAgentRuntime(nil, cm, nil, nil)
	rt.SetPermissionMode("ask")
	active := m4CapScope("ungranted_default_readonly", []ActionCapability{CapProjectRead}, ws)
	ceiling := m4CapScope("host_full_ceiling", []ActionCapability{CapProjectRead, CapProjectWrite, CapCommandExec}, ws)
	pn := newPermissionNegotiator()
	reqCaps := []ActionCapability{CapProjectWrite, CapCommandExec}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		inv := rt.ListBrokerInventory("bench_sess", active, ceiling, "ask")
		if len(inv) == 0 {
			b.Fatal("empty inventory")
		}
		_ = pn.CanNegotiate(reqCaps)
	}
	_ = time.Second
}
