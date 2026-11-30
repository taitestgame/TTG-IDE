package main

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"ttgide/internal/agent"
	"ttgide/internal/capabilities"
	"ttgide/internal/causal"
	tfContext "ttgide/internal/context"
	"ttgide/internal/experiments"
	"ttgide/internal/impact"

	wailsRuntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

// ResearchSessionLink persists the real linkage between a Vibe chat/task session
// and a Research Lab execution (Living Codebase, Causal Debugger, Controlled Experiment, Learning).
type ResearchSessionLink struct {
	ResearchID      string `json:"researchId"`
	ChatSessionID   string `json:"chatSessionId"`
	WorkspaceRoot   string `json:"workspaceRoot,omitempty"`
	TaskID          string `json:"taskId"`
	Lab             string `json:"lab"`
	ToolName        string `json:"toolName"`
	Status          string `json:"status"`
	Summary         string `json:"summary"`
	ExperimentID    string `json:"experimentId,omitempty"`
	InvestigationID string `json:"investigationId,omitempty"`
	OracleDigest    string `json:"oracleDigest,omitempty"`
	Winner          string `json:"winner,omitempty"`
	Error           string `json:"error,omitempty"`
	UpdatedAt       string `json:"updatedAt"`
}

func (a *App) activeWorkspace() string {
	a.reviewApplyMu.Lock()
	ws := a.workspaceRoot
	a.reviewApplyMu.Unlock()
	return ws
}

func sameWorkspace(a, b string) bool {
	ca := strings.TrimSpace(a)
	cb := strings.TrimSpace(b)
	if ca == "" || cb == "" {
		return false
	}
	return strings.EqualFold(filepath.Clean(ca), filepath.Clean(cb))
}

// wireResearchLabTools registers the 5 Research Lab capability tools bound to the current workspace generation.
func (a *App) wireResearchLabTools(manager *capabilities.Manager, workspace string) {
	a.wireResearchLabToolsForWorkspace(manager, workspace, a.currentWorkspaceGeneration())
}

// wireResearchLabToolsForWorkspace registers the 5 Research Lab capability tools bound to (expectedGen, workspace)
// so a stale runtime from an earlier workspace generation cannot read or mutate a newer workspace's DB or index.
func (a *App) wireResearchLabToolsForWorkspace(manager *capabilities.Manager, workspace string, expectedGen uint64) {
	if manager == nil || strings.TrimSpace(workspace) == "" {
		return
	}
	boundWS := filepath.Clean(strings.TrimSpace(workspace))
	causal.RegisterResearchLabTools(manager, causal.ResearchLabToolDeps{
		Workspace: boundWS,
		GetIndex: func() (*impact.LivingIndex, error) {
			return a.livingCodebaseForGeneration(expectedGen, boundWS)
		},
		GetCausal: func() (*causal.Engine, error) {
			return a.causalDebuggerForGeneration(expectedGen, boundWS)
		},
		GetExpManager: func() (*experiments.Manager, error) {
			return a.controlledExperimentsForGeneration(expectedGen, boundWS)
		},
		GetLearning: func() (*tfContext.LearningManager, func(), error) {
			return a.learningManagerForGeneration(expectedGen, boundWS)
		},
		GetWorkspace: func() string {
			if expectedGen != 0 && a.currentWorkspaceGeneration() != expectedGen {
				return ""
			}
			active := a.activeWorkspace()
			if !sameWorkspace(boundWS, active) {
				return ""
			}
			return boundWS
		},
		RequireSession: true,
		VerifySessionAccess: func(chatSessionID, ws, experimentID, investigationID string) error {
			return a.verifyResearchSessionAccessForGeneration(expectedGen, boundWS, chatSessionID, ws, experimentID, investigationID)
		},
		ResolveWorkspaceOracle: func(ws string) (experiments.WorkspaceOracleBinding, error) {
			return a.resolveWorkspaceResearchOracleForGeneration(expectedGen, ws)
		},
		OnResearchEvent: func(ev causal.ResearchSessionEvent) {
			a.handleResearchSessionEventForGeneration(expectedGen, boundWS, ev)
		},
	})
	refreshMarkdownToolGate(manager)
}

// workspaceOracleKey scopes each host-owned hidden research oracle strictly to a single
// (App instance, workspaceGeneration, canonicalWorkspace) tuple — eliminating global
// cross-instance leakage, stale-generation reuse, and Wails frontend exposure.
type workspaceOracleKey struct {
	app        *App
	generation uint64
	workspace  string
}

type immutableOracleEntry struct {
	binding experiments.WorkspaceOracleBinding
	boundAt time.Time
}

var (
	workspaceResearchOracleMu sync.RWMutex
	workspaceResearchOracles  = map[workspaceOracleKey]immutableOracleEntry{}
)

// setWorkspaceResearchOracle is strictly unexported (NEVER bound by Wails to frontend JS).
// It binds an immutable host-owned hidden Common Oracle for (a, currentGeneration, workspace).
// Re-binding an already bound generation without explicit host clear is rejected fail-closed.
func (a *App) setWorkspaceResearchOracle(workspace string, binding experiments.WorkspaceOracleBinding) error {
	if a == nil {
		return fmt.Errorf("HOST_APP_NIL")
	}
	normWS := strings.ToLower(filepath.Clean(strings.TrimSpace(workspace)))
	if normWS == "" {
		return fmt.Errorf("INVALID_WORKSPACE_FOR_ORACLE")
	}
	if active := a.activeWorkspace(); active != "" && !sameWorkspace(active, workspace) {
		return fmt.Errorf("WORKSPACE_MISMATCH: active=%q requested=%q", active, workspace)
	}
	if strings.TrimSpace(binding.HarnessSource) == "" || len(binding.TargetFiles) == 0 || len(binding.RequiredTests) == 0 {
		return fmt.Errorf("INVALID_ORACLE_BINDING: harness, target_files, and required_tests are mandatory")
	}
	// Deep-copy slices so caller cannot mutate the pinned binding post-registration.
	pinned := binding
	pinned.TargetFiles = append([]string(nil), binding.TargetFiles...)
	pinned.RequiredTests = append([]string(nil), binding.RequiredTests...)

	gen := a.currentWorkspaceGeneration()
	key := workspaceOracleKey{app: a, generation: gen, workspace: normWS}
	workspaceResearchOracleMu.Lock()
	defer workspaceResearchOracleMu.Unlock()
	if _, exists := workspaceResearchOracles[key]; exists {
		return fmt.Errorf("ORACLE_BINDING_IMMUTABLE: oracle already bound for generation %d workspace %q", gen, normWS)
	}
	workspaceResearchOracles[key] = immutableOracleEntry{binding: pinned, boundAt: time.Now().UTC()}
	return nil
}

// clearWorkspaceResearchOracle removes all host oracle bindings belonging to this App instance
// (unexported; never callable from Wails frontend, model tools, or candidate code).
func (a *App) clearWorkspaceResearchOracle(workspace string) {
	if a == nil {
		return
	}
	normWS := strings.ToLower(filepath.Clean(strings.TrimSpace(workspace)))
	workspaceResearchOracleMu.Lock()
	for k := range workspaceResearchOracles {
		if k.app == a && (normWS == "" || k.workspace == normWS) {
			delete(workspaceResearchOracles, k)
		}
	}
	workspaceResearchOracleMu.Unlock()
}

func (a *App) resolveWorkspaceResearchOracleForGeneration(expectedGen uint64, workspace string) (experiments.WorkspaceOracleBinding, error) {
	if a == nil {
		return experiments.WorkspaceOracleBinding{}, fmt.Errorf("HOST_APP_NIL")
	}
	curGen := a.currentWorkspaceGeneration()
	if expectedGen != 0 && curGen != expectedGen {
		return experiments.WorkspaceOracleBinding{}, fmt.Errorf("ORACLE_GENERATION_STALE: bound=%d current=%d", expectedGen, curGen)
	}
	active := a.activeWorkspace()
	if active == "" || !sameWorkspace(active, workspace) {
		return experiments.WorkspaceOracleBinding{}, fmt.Errorf("ORACLE_WORKSPACE_MISMATCH: active=%q requested=%q", active, workspace)
	}
	normWS := strings.ToLower(filepath.Clean(strings.TrimSpace(workspace)))
	key := workspaceOracleKey{app: a, generation: curGen, workspace: normWS}
	workspaceResearchOracleMu.RLock()
	entry, ok := workspaceResearchOracles[key]
	workspaceResearchOracleMu.RUnlock()
	if !ok {
		return experiments.WorkspaceOracleBinding{}, fmt.Errorf("ORACLE_NOT_BOUND: no host workspace oracle registered for generation %d workspace %q", curGen, workspace)
	}
	// Return defensive copy so caller can never mutate pinned slices.
	cp := entry.binding
	cp.TargetFiles = append([]string(nil), entry.binding.TargetFiles...)
	cp.RequiredTests = append([]string(nil), entry.binding.RequiredTests...)
	return cp, nil
}

func (a *App) verifyResearchSessionAccess(chatSessionID, workspace, experimentID, investigationID string) error {
	return a.verifyResearchSessionAccessForGeneration(0, workspace, chatSessionID, workspace, experimentID, investigationID)
}

// verifyResearchSessionAccessForGeneration verifies persisted cross-session and cross-workspace ownership
// of an experimentID or investigationID against the bound generation's SQLite research_session_links.
func (a *App) verifyResearchSessionAccessForGeneration(expectedGen uint64, expectedWorkspace, chatSessionID, workspace, experimentID, investigationID string) error {
	if expectedGen != 0 && a.currentWorkspaceGeneration() != expectedGen {
		return fmt.Errorf("WORKSPACE_GENERATION_CHANGED")
	}
	activeWS := a.activeWorkspace()
	boundWS := strings.TrimSpace(expectedWorkspace)
	if boundWS == "" {
		boundWS = activeWS
	}
	if activeWS == "" || !sameWorkspace(activeWS, workspace) || !sameWorkspace(boundWS, workspace) {
		return fmt.Errorf("WORKSPACE_MISMATCH: %q != %q", workspace, activeWS)
	}
	if strings.TrimSpace(chatSessionID) == "" {
		return fmt.Errorf("INVALID_SESSION")
	}

	a.researchMu.Lock()
	for _, l := range a.researchSessions {
		if l.WorkspaceRoot != "" && !sameWorkspace(l.WorkspaceRoot, boundWS) {
			continue
		}
		if experimentID != "" && l.ExperimentID == experimentID {
			if l.ChatSessionID == chatSessionID {
				a.researchMu.Unlock()
				return nil
			}
			a.researchMu.Unlock()
			return fmt.Errorf("SESSION_ISOLATION_VIOLATION: experiment %s belongs to session %s", experimentID, l.ChatSessionID)
		}
		if investigationID != "" && l.InvestigationID == investigationID {
			if l.ChatSessionID == chatSessionID {
				a.researchMu.Unlock()
				return nil
			}
			a.researchMu.Unlock()
			return fmt.Errorf("SESSION_ISOLATION_VIOLATION: investigation %s belongs to session %s", investigationID, l.ChatSessionID)
		}
	}
	a.researchMu.Unlock()

	db, release, err := a.databaseForGeneration(expectedGen, boundWS)
	if err != nil {
		return fmt.Errorf("RESEARCH_DB_UNAVAILABLE: %w", err)
	}
	defer release()
	if err := ensureResearchSessionTable(db.Conn()); err != nil {
		return err
	}

	var rows *sql.Rows
	switch {
	case experimentID != "":
		rows, err = db.Conn().Query(`SELECT chat_session_id, workspace_root FROM research_session_links WHERE experiment_id = ?`, experimentID)
	case investigationID != "":
		rows, err = db.Conn().Query(`SELECT chat_session_id, workspace_root FROM research_session_links WHERE investigation_id = ?`, investigationID)
	default:
		return fmt.Errorf("MISSING_RESEARCH_REFERENCE")
	}
	if err != nil {
		return err
	}
	defer rows.Close()

	matchedAny := false
	for rows.Next() {
		var ownerSession, ownerWS string
		if scanErr := rows.Scan(&ownerSession, &ownerWS); scanErr != nil {
			continue
		}
		matchedAny = true
		if ownerWS != "" && !sameWorkspace(ownerWS, boundWS) {
			continue
		}
		if ownerSession == chatSessionID {
			return nil
		}
	}
	if matchedAny {
		return fmt.Errorf("SESSION_ISOLATION_VIOLATION: resource not owned by session %s in workspace %s", chatSessionID, boundWS)
	}
	return fmt.Errorf("RESEARCH_OWNERSHIP_NOT_FOUND: resource not registered in workspace %s", boundWS)
}

func (a *App) handleResearchSessionEvent(ev causal.ResearchSessionEvent) {
	a.handleResearchSessionEventForGeneration(0, ev.WorkspaceRoot, ev)
}

func (a *App) handleResearchSessionEventForGeneration(expectedGen uint64, expectedWorkspace string, ev causal.ResearchSessionEvent) {
	if expectedGen != 0 && a.currentWorkspaceGeneration() != expectedGen {
		return
	}
	activeWS := a.activeWorkspace()
	boundWS := strings.TrimSpace(expectedWorkspace)
	if boundWS == "" {
		boundWS = strings.TrimSpace(ev.WorkspaceRoot)
	}
	if boundWS != "" && activeWS != "" && !sameWorkspace(boundWS, activeWS) {
		return
	}
	if ev.WorkspaceRoot != "" && activeWS != "" && !sameWorkspace(ev.WorkspaceRoot, activeWS) {
		return
	}
	ws := boundWS
	if ws == "" {
		ws = activeWS
	}
	link := ResearchSessionLink{
		ResearchID:      ev.ResearchID,
		ChatSessionID:   ev.ChatSessionID,
		WorkspaceRoot:   ws,
		TaskID:          ev.TaskID,
		Lab:             ev.Lab,
		ToolName:        ev.ToolName,
		Status:          ev.Status,
		Summary:         ev.Summary,
		ExperimentID:    ev.ExperimentID,
		InvestigationID: ev.InvestigationID,
		OracleDigest:    ev.OracleDigest,
		Winner:          ev.Winner,
		Error:           ev.Error,
		UpdatedAt:       ev.Timestamp,
	}
	if link.UpdatedAt == "" {
		link.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	}

	db, release, err := a.databaseForGeneration(expectedGen, ws)
	if err != nil {
		return
	}
	_ = upsertResearchSessionLink(db.Conn(), link)
	release()

	a.researchMu.Lock()
	if expectedGen == 0 || a.currentWorkspaceGeneration() == expectedGen {
		if a.researchSessions == nil {
			a.researchSessions = make(map[string]ResearchSessionLink)
		}
		a.researchSessions[link.ResearchID] = link
	}
	a.researchMu.Unlock()

	if a.ctx != nil {
		wailsRuntime.EventsEmit(a.ctx, "research:session_event", link)
	}
}

func ensureResearchSessionTable(conn *sql.DB) error {
	if conn == nil {
		return nil
	}
	_, err := conn.Exec(`CREATE TABLE IF NOT EXISTS research_session_links (
		research_id TEXT PRIMARY KEY,
		chat_session_id TEXT NOT NULL,
		workspace_root TEXT NOT NULL DEFAULT '',
		task_id TEXT NOT NULL,
		lab TEXT NOT NULL,
		tool_name TEXT NOT NULL,
		status TEXT NOT NULL,
		summary TEXT NOT NULL,
		experiment_id TEXT NOT NULL,
		investigation_id TEXT NOT NULL,
		oracle_digest TEXT NOT NULL,
		winner TEXT NOT NULL,
		error_text TEXT NOT NULL,
		updated_at TEXT NOT NULL
	)`)
	if err != nil {
		return err
	}
	_, _ = conn.Exec(`ALTER TABLE research_session_links ADD COLUMN workspace_root TEXT NOT NULL DEFAULT ''`)
	return nil
}

func upsertResearchSessionLink(conn *sql.DB, link ResearchSessionLink) error {
	if err := ensureResearchSessionTable(conn); err != nil {
		return err
	}
	_, err := conn.Exec(`INSERT INTO research_session_links
		(research_id, chat_session_id, workspace_root, task_id, lab, tool_name, status, summary, experiment_id, investigation_id, oracle_digest, winner, error_text, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(research_id) DO UPDATE SET
			chat_session_id=excluded.chat_session_id,
			workspace_root=CASE WHEN excluded.workspace_root != '' THEN excluded.workspace_root ELSE research_session_links.workspace_root END,
			task_id=excluded.task_id,
			lab=excluded.lab,
			tool_name=excluded.tool_name,
			status=excluded.status,
			summary=excluded.summary,
			experiment_id=CASE WHEN excluded.experiment_id != '' THEN excluded.experiment_id ELSE research_session_links.experiment_id END,
			investigation_id=CASE WHEN excluded.investigation_id != '' THEN excluded.investigation_id ELSE research_session_links.investigation_id END,
			oracle_digest=CASE WHEN excluded.oracle_digest != '' THEN excluded.oracle_digest ELSE research_session_links.oracle_digest END,
			winner=CASE WHEN excluded.winner != '' THEN excluded.winner ELSE research_session_links.winner END,
			error_text=excluded.error_text,
			updated_at=excluded.updated_at`,
		link.ResearchID, link.ChatSessionID, link.WorkspaceRoot, link.TaskID, link.Lab, link.ToolName,
		link.Status, link.Summary, link.ExperimentID, link.InvestigationID,
		link.OracleDigest, link.Winner, link.Error, link.UpdatedAt,
	)
	return err
}

// ListResearchSessions returns real persisted Research Lab sessions for the active workspace.
func (a *App) ListResearchSessions(chatSessionID string) ([]ResearchSessionLink, error) {
	activeWS := a.activeWorkspace()
	merged := make(map[string]ResearchSessionLink)

	if db, release, err := a.databaseForGeneration(0, activeWS); err == nil {
		if ensureResearchSessionTable(db.Conn()) == nil {
			var rows *sql.Rows
			var qErr error
			if chatSessionID != "" {
				rows, qErr = db.Conn().Query(`SELECT research_id, chat_session_id, workspace_root, task_id, lab, tool_name, status, summary, experiment_id, investigation_id, oracle_digest, winner, error_text, updated_at FROM research_session_links WHERE chat_session_id = ? ORDER BY updated_at DESC`, chatSessionID)
			} else {
				rows, qErr = db.Conn().Query(`SELECT research_id, chat_session_id, workspace_root, task_id, lab, tool_name, status, summary, experiment_id, investigation_id, oracle_digest, winner, error_text, updated_at FROM research_session_links ORDER BY updated_at DESC`)
			}
			if qErr == nil {
				for rows.Next() {
					var l ResearchSessionLink
					if scanErr := rows.Scan(&l.ResearchID, &l.ChatSessionID, &l.WorkspaceRoot, &l.TaskID, &l.Lab, &l.ToolName, &l.Status, &l.Summary, &l.ExperimentID, &l.InvestigationID, &l.OracleDigest, &l.Winner, &l.Error, &l.UpdatedAt); scanErr == nil {
						if activeWS != "" && l.WorkspaceRoot != "" && !sameWorkspace(l.WorkspaceRoot, activeWS) {
							continue
						}
						merged[l.ResearchID] = l
					}
				}
				_ = rows.Close()
			}
		}
		release()
	}

	a.researchMu.Lock()
	for id, l := range a.researchSessions {
		if activeWS != "" && l.WorkspaceRoot != "" && !sameWorkspace(l.WorkspaceRoot, activeWS) {
			continue
		}
		if chatSessionID == "" || l.ChatSessionID == chatSessionID {
			merged[id] = l
		}
	}
	a.researchMu.Unlock()

	out := make([]ResearchSessionLink, 0, len(merged))
	for _, l := range merged {
		out = append(out, l)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].UpdatedAt > out[j].UpdatedAt
	})
	return out, nil
}

func (a *App) observeResearchApprovalEvent(evt agent.AgentEvent) {
	a.observeResearchApprovalEventForGeneration(0, "", evt)
}

func (a *App) observeResearchApprovalEventForGeneration(expectedGen uint64, expectedWorkspace string, evt agent.AgentEvent) {
	if evt.Type != "approval_required" {
		return
	}
	m, ok := evt.Payload.(map[string]any)
	if !ok {
		return
	}
	toolName, _ := m["toolName"].(string)
	var lab string
	switch toolName {
	case "living_codebase_analyze":
		lab = "living"
	case "causal_analyze_failure", "causal_verify_experiment":
		lab = "causal"
	case "experiment_run_controlled":
		lab = "experiments"
	case "learning_record_verified":
		lab = "learning"
	default:
		return
	}
	ws := strings.TrimSpace(expectedWorkspace)
	if ws == "" {
		ws = a.activeWorkspace()
	}
	reason, _ := m["reason"].(string)
	a.handleResearchSessionEventForGeneration(expectedGen, ws, causal.ResearchSessionEvent{
		ResearchID:    "res_" + evt.SessionID + "_" + lab,
		ChatSessionID: evt.SessionID,
		WorkspaceRoot: ws,
		Lab:           lab,
		ToolName:      toolName,
		Status:        "WAITING_APPROVAL",
		Summary:       "Đang chờ người dùng phê duyệt công cụ " + toolName + ": " + reason,
		Timestamp:     time.Now().UTC().Format(time.RFC3339),
	})
}
