package agent

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	"ttgide/internal/agent/ertb"
	"ttgide/internal/capabilities"
)

// DataflowInput is host metadata for a batch. A Native call ID or an ERTB
// step ID identifies the already-declared producer. Wire arguments are literals.
type DataflowInput struct {
	From  string
	Field string
}

// ExecuteNativeDataflow accepts decoded Native calls and host-approved edges.
// It is an opt-in dispatch entry for a host, outside the default model loop.
func (h *AgentRuntime) ExecuteNativeDataflow(ctx context.Context, session string, calls []ToolCall, edges map[string]map[string]DataflowInput) ([]ToolCall, error) {
	return h.executeDataflowBatch(ctx, session, calls, edges, nil)
}

// ExecuteERTBGraphDataflow accepts the existing read-only search/MCP graph
// subset. Transactional graphs remain on the existing guarded mutation path.
func (h *AgentRuntime) ExecuteERTBGraphDataflow(ctx context.Context, session, wire string, edges map[string]map[string]DataflowInput) ([]ToolCall, error) {
	if !utf8.ValidString(wire) || !strings.HasSuffix(strings.TrimSpace(wire), "\n>>>") {
		return nil, fmt.Errorf("DATAFLOW_INVALID_GRAPH")
	}
	env, err := ertb.DecodeERTBUltraUnified(wire)
	if err != nil || env.Graph == nil || env.Graph.RollbackOnFail || env.Graph.CommitIfVerifyID != "" {
		return nil, fmt.Errorf("DATAFLOW_INVALID_GRAPH")
	}
	graph := env.Graph
	calls := make([]ToolCall, 0, len(graph.Nodes))
	after := make(map[string][]string, len(graph.Nodes))
	for _, node := range graph.Nodes {
		if node.Kind != "WEB_SEARCH" && (node.Kind != "MCP_CALL" || !strings.HasPrefix(node.ToolName, "mcp__")) {
			return nil, fmt.Errorf("DATAFLOW_UNSUPPORTED_GRAPH_NODE")
		}
		args := make(map[string]any, len(node.ToolArgs))
		for name, value := range node.ToolArgs {
			args[name] = value
		}
		calls = append(calls, ToolCall{ID: node.StepID, Name: node.ToolName, Arguments: args})
		after[node.StepID] = node.DependsOn
	}
	return h.executeDataflowBatch(ctx, session, calls, edges, after)
}

func (h *AgentRuntime) executeDataflowBatch(ctx context.Context, session string, calls []ToolCall, edges map[string]map[string]DataflowInput, after map[string][]string) ([]ToolCall, error) {
	mgr := h.capManager
	if mgr == nil || strings.TrimSpace(session) == "" || len(calls) == 0 || len(calls) > maxDataflowDependencies || len(edges) > maxDataflowDependencies {
		return nil, fmt.Errorf("DATAFLOW_INVALID_BATCH")
	}
	inputs := make(map[string]map[string]DataflowInput, len(edges))
	for id, bindings := range edges {
		if len(bindings) > maxDataflowDependencies {
			return nil, fmt.Errorf("DATAFLOW_BINDING_LIMIT")
		}
		inputs[id] = maps.Clone(bindings)
	}
	request := ResolveRequestID(ctx, session)
	ctx = WithRequestID(ctx, request)
	if err := h.checkDataflowJournal(session, request); err != nil {
		return nil, err
	}
	revision := mgr.Revision()
	scope := ResolveTrustedActionScope(ctx, h.GetPermissionMode(), false, nil, h.effectiveWorkspaceRoot())
	planned := make(map[string]capabilities.RegistryBinding, len(calls))
	defs := make(map[string]capabilities.ToolDefinition, len(calls))
	owned := make([]ToolCall, 0, len(calls))
	for _, call := range calls {
		name := mgr.CanonicalToolName(call.Name)
		binding, def, ok := mgr.BindTool(call.Name)
		effects, _ := effectiveEffectsForCapabilityCheck(scope, name, capabilities.ResolveToolCallEffects(mgr, name, call.Arguments), call)
		if name != call.Name || !ok || !mgr.ToolEnabled(call.Name) || mgr.RequiresAuth(name) ||
			!isReadOnlyDataflowTool(def, effects) {
			return nil, fmt.Errorf("DATAFLOW_READ_ONLY_REQUIRED")
		}
		if _, exists := defs[call.ID]; exists || strings.TrimSpace(call.ID) == "" || len(call.ID) > 256 {
			return nil, fmt.Errorf("DATAFLOW_INVALID_CALL_ID")
		}
		for _, source := range after[call.ID] {
			if len(defs[source].ResultFields) == 0 {
				return nil, fmt.Errorf("DATAFLOW_UNSEALED_DEPENDENCY")
			}
		}
		args, err := snapshotToolArguments(call.Arguments)
		if err != nil {
			return nil, err
		}
		if after != nil {
			for _, input := range inputs[call.ID] {
				if !slices.Contains(after[call.ID], input.From) {
					return nil, fmt.Errorf("DATAFLOW_UNDECLARED_GRAPH_EDGE")
				}
			}
			// !search always creates a query slot. The host can bind an
			// explicitly empty slot while nonempty wire values stay literal.
			if _, bound := inputs[call.ID]["query"]; bound && name == "web_search" && args["query"] == "" {
				delete(args, "query")
			}
		}
		call = ToolCall{ID: call.ID, Name: call.Name, Arguments: args}
		if err := validateDataflowInputs(mgr, def, call, defs, inputs[call.ID]); err != nil {
			return nil, err
		}
		planned[call.ID] = binding
		defs[call.ID] = def
		owned = append(owned, call)
	}
	for id := range inputs {
		if _, found := defs[id]; !found {
			return nil, fmt.Errorf("DATAFLOW_UNKNOWN_CALL_ID")
		}
	}
	if mgr.Revision() != revision {
		return nil, capabilities.ErrStaleRegistryBinding
	}
	handles := make(map[string]*ResultHandle, len(owned))
	return ExecuteToolSegments(ctx, []ToolBatchSegment{{Kind: BatchKindSequential, Calls: owned}}, func(ctx context.Context, call ToolCall) ToolCall {
		fail := func(err error) ToolCall {
			call.IsError, call.Result = true, err.Error()
			return call
		}
		if err := h.checkDataflowJournal(session, request); err != nil {
			return fail(err)
		}
		if !mgr.ResultBindingCurrent(planned[call.ID]) {
			return fail(capabilities.ErrStaleRegistryBinding)
		}
		bindings := make(map[string]ResultBinding, len(inputs[call.ID]))
		for arg, edge := range inputs[call.ID] {
			bindings[arg] = ResultBinding{Result: handles[edge.From], Field: edge.Field}
		}
		var predecessors []*ResultHandle
		for _, id := range after[call.ID] {
			if handles[id] == nil {
				return fail(fmt.Errorf("DATAFLOW_DEPENDENCY_UNAVAILABLE"))
			}
			predecessors = append(predecessors, handles[id])
		}
		op, err := h.prepareOperation(ctx, session, call, mgr, bindings, predecessors)
		if err != nil {
			return fail(err)
		}
		if !mgr.ResultBindingCurrent(planned[call.ID]) {
			return fail(capabilities.ErrStaleRegistryBinding)
		}
		// Dispatch only through the same hooks and checkpoint/receipt boundary
		// used by regular model tool calls. A receipt never mints a handle.
		dispatchCtx := context.WithValue(ctx, preparedOperationKey{}, op)
		var checkpoint *Checkpoint
		result, executed, err := h.executeToolCallWithManager(dispatchCtx, session, session, "Read-only typed dataflow", op.displayCall(), &checkpoint, mgr, h.checkpoints, true)
		if !executed && err != nil {
			return fail(err)
		}
		if executed && err == nil && !result.IsError && result.hostOutcome != capabilities.OutcomeUnknown {
			handles[call.ID] = result.hostResult
		}
		return result
	}, 1), nil
}

// Inspect the existing WAL without invoking reconciliation or retrying an
// unresolved operation. This entry also supports callers outside runAgent.
func (h *AgentRuntime) checkDataflowJournal(session, request string) error {
	root, dir := h.effectiveWorkspaceRoot(), h.GetConfig().SessionDir
	unlock, err := lockOperationLedger(root, dir, session)
	if err != nil {
		return fmt.Errorf("DATAFLOW_JOURNAL_UNAVAILABLE")
	}
	defer unlock()
	ledger := readPersistedOpLedger(root, dir, session)
	if ledger.ReadError != nil {
		return fmt.Errorf("DATAFLOW_JOURNAL_UNAVAILABLE")
	}
	for _, record := range ledger.Records {
		if record.RequestID == request && (record.Status == OpStatusExecuting || record.Status == OpStatusUnknownOutcome ||
			record.Status == OpStatusPrepared || record.Status == "PENDING_EXECUTION") {
			return fmt.Errorf("DATAFLOW_UNKNOWN_OUTCOME: reconcile the existing operation before continuing")
		}
	}
	return nil
}

// All literal shapes and edge schemas are checked before the first real call.
// Placeholder values here only validate shape. The canonical preflight checks
// actual bound values and authority immediately before dispatch.
func validateDataflowInputs(mgr *capabilities.Manager, def capabilities.ToolDefinition, call ToolCall, sources map[string]capabilities.ToolDefinition, inputs map[string]DataflowInput) error {
	if len(inputs) > maxDataflowDependencies {
		return fmt.Errorf("DATAFLOW_BINDING_LIMIT")
	}
	props, _ := def.Parameters["properties"].(map[string]any)
	args := mgr.NormalizeArguments(call.Arguments)
	for arg, input := range inputs {
		if _, exists := lookupArgCaseInsensitive(args, arg); exists {
			return fmt.Errorf("DATAFLOW_BINDING_CONFLICT")
		}
		prop, _ := props[arg].(map[string]any)
		want, _ := prop["type"].(string)
		got := sources[input.From].ResultFields[input.Field]
		if want == "" || (want != got && !(want == "number" && got == "integer")) {
			return fmt.Errorf("DATAFLOW_BINDING_TYPE_MISMATCH")
		}
		switch want {
		case "string":
			args[arg] = "dataflow"
		case "number", "integer":
			args[arg] = float64(1)
		case "boolean":
			args[arg] = true
		case "object":
			args[arg] = map[string]any{}
		case "array":
			args[arg] = []any{}
		default:
			return fmt.Errorf("DATAFLOW_BINDING_TYPE_MISMATCH")
		}
	}
	if problem := validateToolCallSchema(def, def.Name, call.Name, args, args); problem != nil {
		return fmt.Errorf("DATAFLOW_INVALID_ARGUMENTS: %s", problem.CompactFailureCapsule())
	}
	return nil
}
