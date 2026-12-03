package agent

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
	"ttgide/internal/capabilities"
	nh "ttgide/internal/nextharness"
)

// The capability manager owns handlers; the outgoing schemas follow the session's discovery state.
type sessionTools struct {
	*nh.Registry
	host  *AgentRuntime
	id    string
	scope ActionScope
	base  []map[string]any
}

func (t sessionTools) Definitions() []nh.Message {
	schemas := t.host.filterToolSchemasByActionScope(t.host.appendSessionDescribedTools(t.id, t.base), t.scope, true)
	defs := make([]nh.Message, 0, len(schemas))
	for _, schema := range schemas {
		if raw, err := json.Marshal(schema); err == nil {
			defs = append(defs, raw)
		}
	}
	return defs
}

type nativeSessionModel struct {
	host            *AgentRuntime
	cfg             AgentRuntimeConfig
	session, system string
}

func (m nativeSessionModel) Complete(ctx context.Context, history, tools []nh.Message) (nh.Message, string, error) {
	var messages, defs []map[string]any
	if m.system != "" {
		messages = append(messages, map[string]any{"role": "system", "content": m.system})
	}
	for _, raw := range history {
		var v map[string]any
		if err := json.Unmarshal(raw, &v); err != nil {
			return nil, "", err
		}
		messages = append(messages, v)
	}
	for _, raw := range tools {
		var v map[string]any
		if err := json.Unmarshal(raw, &v); err != nil {
			return nil, "", err
		}
		defs = append(defs, v)
	}
	out, err := m.host.callModelOrFallbackWithConfig(ctx, m.session, m.cfg, messages, defs)
	if err != nil {
		return nil, "", err
	}
	if out == nil {
		return nil, "", errors.New("empty provider response")
	}
	p, err := json.Marshal(out.RawMessage)
	return p, out.FinishReason, err
}

// RunNativeSession binds the IDE provider and prepared operation services to the SQLite turn loop.
func RunNativeSession(ctx context.Context, db *sql.DB, h *AgentRuntime, id, system, input, verify string, files []string, cfg AgentRuntimeConfig) (*Plan, error) {
	core, err := nh.Open(ctx, db)
	if err != nil {
		return nil, err
	}
	if !h.sessions.lifecycle.beginRun(id) {
		return nil, fmt.Errorf("session %q already running", id)
	}
	defer h.sessions.lifecycle.endRun(id)
	// Import only completed legacy conversation pairs. A UI may already have
	// stored this turn's user message. Never import its pending tool operations.
	if _, err := db.ExecContext(ctx, `WITH previous AS (
      SELECT rowid AS rid,sender,content FROM messages WHERE session_id=?
      AND sender IN ('user','agent','assistant')
    ), finished AS (
      SELECT *, row_number() OVER (ORDER BY rid) AS seq FROM previous
      WHERE rid <= (SELECT max(rid) FROM previous WHERE sender IN ('agent','assistant'))
    )
    INSERT INTO next_harness_events(session,seq,kind,payload)
    SELECT ?,seq,CASE WHEN sender='user' THEN 'user' ELSE 'final' END,
      json_object('role',CASE WHEN sender='user' THEN 'user' ELSE 'assistant' END,'content',content)
    FROM finished WHERE NOT EXISTS(SELECT 1 FROM next_harness_events WHERE session=?)`, id, id, id); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, timeoutSeconds(cfg.Timeouts.TaskSeconds, 300))
	defer cancel()
	h.sessions.lifecycle.setCancel(id, cancel)
	defer h.sessions.lifecycle.removeCancel(id)
	ctx = context.WithValue(ctx, sessionIDContextKey{}, id)
	if dir, ok := ctx.Value(workingDirectoryContextKey{}).(string); ok {
		h.sessions.lifecycle.setWorkingDir(id, dir)
	}
	root := cfg.WorkspaceRoot
	if h.contextEngine != nil {
		root = h.contextEngine.GetWorkspaceRoot()
	}
	mode := h.GetPermissionMode()
	ceiling := ResolveHostCeilingScope(mode, mode == "plan", files, root)
	request := ResolveRequestID(ctx, id)
	ceiling.SessionID = id
	ceiling.RequestID = request
	approved := h.getSessionPlan(id)
	executePlan := hostOperationGrantFromContext(ctx) == "approved_plan_execution"
	if executePlan && (approved == nil || !approved.IsApproved()) {
		return nil, errors.New("approved plan required")
	}
	auth := ResolveTaskAuthorization(ctx, mode, ceiling, mode == "plan" && !executePlan, executePlan, approved, nil, verify, nil, root)
	scope := auth.TrustedTaskScope
	scope.SessionID = id
	scope.RequestID = request
	ctx = WithActionScope(WithRequestID(ctx, request), scope)
	cfg.ERTBCanaryEnabled = false
	cfg.ERTBToolTransport = "native"
	if cfg.MaxTurns <= 0 {
		cfg.MaxTurns = DefaultAgentRuntimeConfig().MaxTurns
	}
	plan := &Plan{Goal: input, CreatedAt: time.Now()}
	run := func(ctx context.Context, session string, c nh.Call) (string, error) {
		call := ToolCall{ID: c.ID, Name: c.Function.Name}
		if err := json.Unmarshal([]byte(c.Function.Arguments), &call.Arguments); err != nil {
			return "", err
		}
		op, err := h.PrepareOperation(ctx, session, call, h.capManager)
		if err != nil {
			return "Operation rejected: " + err.Error(), nil
		}
		result, _, err := h.ExecutePrepared(ctx, op)
		if result.Receipt == nil {
			receipts := BuildExecutionReceipts([]ToolCall{result}, h.capManager)
			if len(receipts) == 1 {
				result.Receipt = &receipts[0]
			}
		}
		plan.ToolCalls = append(plan.ToolCalls, result)
		if result.hostOutcome == capabilities.OutcomeUnknown || (result.Receipt != nil && result.Receipt.Outcome == capabilities.OutcomeUnknown) {
			plan.UnknownOutcome = true
			return "", errors.New("operation outcome requires reconciliation")
		}
		if err != nil && result.Receipt != nil && result.Receipt.Outcome == capabilities.OutcomeNoEffect && ctx.Err() == nil {
			return result.Result, nil
		}
		if err != nil {
			return "", err
		}
		return result.Result, nil
	}
	var plugins []nh.Plugin
	for _, schema := range h.filterToolSchemasByActionScope(h.buildOpenAIToolSchemas(true), scope, true) {
		fn := schema["function"].(map[string]any)
		name := fn["name"].(string)
		raw, err := json.Marshal(schema)
		if err != nil {
			return nil, err
		}
		plugins = append(plugins, nh.Plugin{Name: name, Start: func(context.Context) ([]nh.Tool, func(), error) {
			return []nh.Tool{{Definition: raw, Run: run}}, nil, nil
		}})
	}
	registry, failed := nh.Activate(ctx, func(ctx context.Context, session string, c nh.Call) error {
		if session != id || !h.capManager.ToolEnabled(c.Function.Name) {
			return errors.New("tool disabled for session")
		}
		return ctx.Err()
	}, plugins)
	defer registry.Close()
	if len(failed) > 0 {
		return nil, fmt.Errorf("invalid capability registration: %v", failed)
	}
	h.resetDescribedTools(id)
	defer h.resetDescribedTools(id)
	tools := sessionTools{Registry: registry, host: h, id: id, scope: scope, base: h.buildOpenAIToolSchemas()}
	h.emit("run_started", id, map[string]any{"engine": "nextharness", "model": cfg.Model})
	if len(files) > 0 {
		input += fmt.Sprintf("\nContext files: %q", files)
	}
	if verify != "" {
		input += "\nRequested verification: " + verify
	}
	answer, err := core.Turn(ctx, id, input, nativeSessionModel{h, cfg, id, system}, tools, cfg.MaxTurns)
	plan.Answer = answer
	if err == nil {
		h.emit("answer", id, map[string]any{"text": answer, "toolCalls": plan.ToolCalls, "response_handled": true})
	}
	h.emit("run_finished", id, map[string]any{"engine": "nextharness", "success": err == nil})
	return plan, err
}
