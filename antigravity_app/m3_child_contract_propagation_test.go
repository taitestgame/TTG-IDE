package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"ttgide/internal/agent"
	"ttgide/internal/capabilities"
	fsTools "ttgide/internal/capabilities/tools/fs"
	tfContext "ttgide/internal/context"
	"ttgide/internal/storage/sqlite"
)

func writeM3RootOpenAISSE(w http.ResponseWriter, content string) {
	w.Header().Set("Content-Type", "text/event-stream")
	chunk, _ := json.Marshal(map[string]any{
		"id":     "m3_root_chunk",
		"object": "chat.completion.chunk",
		"choices": []map[string]any{{
			"index":         0,
			"delta":         map[string]any{"content": content},
			"finish_reason": "stop",
		}},
	})
	_, _ = fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", string(chunk))
}

func newM3RootTestAssistantService(t *testing.T, serverURL, ws, permMode string) (*App, *assistantService, *sqlite.DB) {
	t.Helper()
	dbPath := filepath.Join(ws, ".ttgide", "m3_test.db")
	if err := os.MkdirAll(filepath.Dir(dbPath), 0755); err != nil {
		t.Fatalf("mkdir db dir: %v", err)
	}
	db, err := sqlite.Open(dbPath)
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	memMgr := tfContext.NewMemoryManager(ws)
	ce := tfContext.NewEngine(ws, memMgr)
	cm := capabilities.NewManager()
	fsTools.RegisterFSTools(cm, ws)

	codeRT := agent.NewAgentRuntime(ce, cm, nil, nil)
	codeRT.SetPermissionMode(permMode)
	codeRT.SetConfig(agent.AgentRuntimeConfig{
		Model:             "synthetic-m3-child",
		BaseURL:           serverURL + "/v1",
		APIKey:            "local-offline",
		LocalOnly:         true,
		WorkspaceRoot:     ws,
		ERTBCanaryEnabled: true,
		ERTBToolTransport: "native",
		TokenLimit:        32000,
		MaxOutputTokens:   512,
		MaxTurns:          3,
	})

	app := &App{
		dbWorkspace:  ws,
		db:           db,
		agentRuntime: codeRT,
		workspaceGen: 1,
	}
	svc := &assistantService{
		ownerGen:       1,
		ownerWorkspace: ws,
		app:            app,
		codeTasks:      make(map[string]context.CancelFunc),
		codeDone:       make(map[string]<-chan struct{}),
		childWaiters:   make(map[string][]func(sqlite.IDEDelegation)),
		runs:           make(map[string]*assistantRun),
		events:         make(map[string][]agent.AgentEvent),
	}
	return app, svc, db
}

// TestM3_ChildContractPropagation_ZeroFileEditReturnsUnverified_ClosesFI02RootCause
// verifies that supervised ide_control coding delegations propagate a structured
// CompletionContract + parent GoalLedger onto the child Coding Agent run so when the
// child claims success while editing 0 files, finishSupervisedCode / evaluateChildCompletion
// records UNVERIFIED (never false SUCCEEDED) — zero keyword heuristics required.
func TestM3_ChildContractPropagation_ZeroFileEditReturnsUnverified_ClosesFI02RootCause(t *testing.T) {
	ws := t.TempDir()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Child model claims completion in prose without calling any write tool!
		writeM3RootOpenAISSE(w, "I fixed the rate limiter bug in ratelimit.go and everything looks great.")
	}))
	defer srv.Close()

	_, svc, db := newM3RootTestAssistantService(t, srv.URL, ws, "full")

	parentSession := "asst_m3_parent_fi02"
	if err := db.SaveSession(parentSession, "Parent Assistant", ws); err != nil {
		t.Fatalf("SaveSession parent: %v", err)
	}
	rec, _, err := db.ClaimIDEDelegation(ws, parentSession, "req_m3_fi02", "op_m3_fi02", map[string]any{"action": "run_task"}, "Fix rate limiter bug in ratelimit.go")
	if err != nil {
		t.Fatalf("ClaimIDEDelegation: %v", err)
	}
	if err := db.SaveSession(rec.Child, "Child Code", ws); err != nil {
		t.Fatalf("SaveSession child: %v", err)
	}

	parentScope := agent.NewActionScope("parent_full", []agent.EffectKind{agent.EffectRead, agent.EffectFileWrite, agent.EffectSystem}, nil, ws)
	parentScope.Capabilities = map[agent.ActionCapability]bool{
		agent.CapProjectRead:     true,
		agent.CapProjectWrite:    true,
		agent.CapAgentDelegation: true,
	}
	parentLedger := agent.ReconcileGoalLedgerTurn(nil, agent.GoalReconcileInput{
		SessionID: parentSession,
		Proposal: &agent.TurnExecutionProposal{
			Expectation:  agent.ExpectationStateChange,
			Capabilities: []agent.ActionCapability{agent.CapProjectRead, agent.CapProjectWrite, agent.CapAgentDelegation},
			GoalCategory: agent.GoalCategoryCoding,
			GoalAction:   agent.GoalActionNew,
			Objective:    "Fix rate limiter bug in ratelimit.go",
			TargetFiles:  []string{"ratelimit.go"},
		},
		EffectiveScope: parentScope,
	})
	parentContract := agent.CompletionContract{
		Outcome:               "Fix rate limiter bug in ratelimit.go",
		Expectation:           agent.ExpectationStateChange,
		RequiresAction:        true,
		RequiresStateMutation: true,
		RequiredCapabilities:  []agent.ActionCapability{agent.CapProjectWrite},
		TargetFiles:           []string{"ratelimit.go"},
	}

	parentCtx := context.WithValue(context.Background(), supervisedCodeContextKey{}, rec)
	parentCtx = agent.WithActionScope(parentCtx, parentScope)
	parentCtx = agent.WithParentGoalLedger(parentCtx, parentLedger)
	parentCtx = agent.WithInheritedCompletionContract(parentCtx, parentContract)

	_, done, err := svc.launchCodeTurnWithContext(parentCtx, rec.Child, "Fix rate limiter bug in ratelimit.go", "", nil, false)
	if err != nil {
		t.Fatalf("launchCodeTurnWithContext failed: %v", err)
	}
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatalf("child code turn timed out")
	}

	updated, err := db.GetIDEDelegation(rec.Workspace, rec.Parent, rec.Request, rec.Operation)
	if err != nil {
		t.Fatalf("GetIDEDelegation: %v", err)
	}
	if updated.State == "SUCCEEDED" {
		t.Fatalf("FI_02 root cause NOT closed: zero-file-edit child coding delegation reported SUCCEEDED! rec=%+v", updated)
	}
	if updated.State != "UNVERIFIED" && updated.State != "FAILED" {
		t.Fatalf("expected UNVERIFIED or FAILED for zero-file-edit coding child, got state=%s rec=%+v", updated.State, updated)
	}
}

func writeM3RootOpenAISSEWithTool(w http.ResponseWriter, content string, toolCall map[string]any) {
	w.Header().Set("Content-Type", "text/event-stream")
	delta := map[string]any{}
	finish := "stop"
	if content != "" {
		delta["content"] = content
	}
	if toolCall != nil {
		delta["tool_calls"] = []map[string]any{toolCall}
		finish = "tool_calls"
	}
	chunk, _ := json.Marshal(map[string]any{
		"id":     "m3_root_chunk",
		"object": "chat.completion.chunk",
		"choices": []map[string]any{{
			"index":         0,
			"delta":         delta,
			"finish_reason": finish,
		}},
	})
	_, _ = fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", string(chunk))
}

// TestM3_ChildContractPropagation_ReadOnlyDiagnosticDoesNotRequireEdit ensures
// read-only diagnostic delegations never spuriously require project file edits.
func TestM3_ChildContractPropagation_ReadOnlyDiagnosticDoesNotRequireEdit(t *testing.T) {
	ws := t.TempDir()
	callNum := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		callNum++
		if callNum == 1 {
			writeM3RootOpenAISSEWithTool(w, "", map[string]any{
				"index": 0, "id": "call_diag_1", "type": "function",
				"function": map[string]any{"name": "list_dir", "arguments": `{"path":"."}`},
			})
			return
		}
		writeM3RootOpenAISSE(w, "Analysis complete: the limiter uses a sliding window with burst=10.")
	}))
	defer srv.Close()

	_, svc, db := newM3RootTestAssistantService(t, srv.URL, ws, "ask")
	parentSession := "asst_m3_parent_diag"
	_ = db.SaveSession(parentSession, "Parent Assistant", ws)
	rec, _, err := db.ClaimIDEDelegation(ws, parentSession, "req_m3_diag", "op_m3_diag", map[string]any{"action": "run_task"}, "Only analyze ratelimit.go and explain the bug")
	if err != nil {
		t.Fatalf("ClaimIDEDelegation: %v", err)
	}
	_ = db.SaveSession(rec.Child, "Child Code", ws)

	parentScope := agent.NewActionScope("parent_readonly", []agent.EffectKind{agent.EffectRead, agent.EffectSystem}, nil, ws)
	parentScope.Capabilities = map[agent.ActionCapability]bool{
		agent.CapProjectRead:     true,
		agent.CapAgentDelegation: true,
	}
	parentContract := agent.CompletionContract{
		Outcome:     "Analyze ratelimit.go",
		Expectation: agent.ExpectationInspectionReport,
	}

	parentCtx := context.WithValue(context.Background(), supervisedCodeContextKey{}, rec)
	parentCtx = agent.WithActionScope(parentCtx, parentScope)
	parentCtx = agent.WithInheritedCompletionContract(parentCtx, parentContract)

	_, done, err := svc.launchCodeTurnWithContext(parentCtx, rec.Child, "Only analyze ratelimit.go and explain the bug", "", nil, false)
	if err != nil {
		t.Fatalf("launchCodeTurnWithContext failed: %v", err)
	}
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatalf("child diagnostic turn timed out")
	}

	updated, err := db.GetIDEDelegation(rec.Workspace, rec.Parent, rec.Request, rec.Operation)
	if err != nil {
		t.Fatalf("GetIDEDelegation: %v", err)
	}
	if updated.State != "SUCCEEDED" {
		t.Fatalf("read-only diagnostic child should SUCCEED without file edits, got state=%s rec=%+v", updated.State, updated)
	}
}
