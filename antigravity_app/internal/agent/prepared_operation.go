package agent

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"
	"ttgide/internal/capabilities"
)

// All fields are private: unmarshaled model JSON cannot construct authority.
// Prepared operations are single-use, bound to this runtime, manager and context
// scope. The existing executor/journal remains the only dispatch implementation.
type PreparedOperation struct {
	owner                      *AgentRuntime
	manager                    *capabilities.Manager
	registry                   capabilities.RegistryBinding
	resultFields               map[string]string
	dependencies               []*ResultHandle
	session, mode, scopeDigest string
	call                       ToolCall
	dispatchArgs               map[string]any
	workingDir, requestDigest  string
	scope                      ActionScope
	contract                   capabilities.ExecutionContract
	perActionApproved          bool
	used                       atomic.Bool
}
type preparedOperationKey struct{}
type operationDenied struct{ reason string }

func (e *operationDenied) Error() string { return e.reason }

func (h *AgentRuntime) effectiveWorkspaceRoot() string {
	if h == nil {
		return ""
	}
	if h.contextEngine != nil {
		if ws := strings.TrimSpace(h.contextEngine.GetWorkspaceRoot()); ws != "" {
			return ws
		}
	}
	return strings.TrimSpace(h.GetConfig().WorkspaceRoot)
}

func trustedScopeDigest(scope ActionScope) string {
	return capabilities.ExecutionDigest(struct {
		Scope    ActionScope
		Expected map[string]string
		Patch    any
	}{scope, scope.ExpectedFileSHA256, nil})
}

// Contract returns a detached observation; mutating it cannot change execution.
func (p *PreparedOperation) Contract() capabilities.ExecutionContract {
	if p == nil {
		return capabilities.ExecutionContract{}
	}
	b, _ := json.Marshal(p.contract)
	var c capabilities.ExecutionContract
	_ = json.Unmarshal(b, &c)
	return c
}

func (h *AgentRuntime) PrepareOperation(ctx context.Context, session string, call ToolCall, manager *capabilities.Manager) (*PreparedOperation, error) {
	return h.prepareOperation(ctx, session, call, manager, nil, nil)
}

// PrepareOperationWithBindings resolves explicit host-created references through
// the same approval and execution boundary as ordinary tool calls.
func (h *AgentRuntime) PrepareOperationWithBindings(ctx context.Context, session string, call ToolCall, manager *capabilities.Manager, bindings map[string]ResultBinding) (*PreparedOperation, error) {
	return h.prepareOperation(ctx, session, call, manager, bindings, nil)
}

// Drop only empty optional fields before authorization and journal identity.
func terminalArgs(args map[string]any) map[string]any {
	out := make(map[string]any, len(args))
	for k, v := range args {
		switch k {
		case "code_navigation", "go_lsp":
			if obj, ok := v.(map[string]any); ok && len(obj) == 0 {
				continue
			}
			if v == nil {
				continue
			}
		case "command", "script_args", "script_path", "interpreter", "cwd", "shell", "venv", "wait_ms", "interactive_pty":
			if v == nil {
				continue
			}
		}
		out[k] = v
	}
	return out
}

func (h *AgentRuntime) prepareOperation(ctx context.Context, session string, call ToolCall, manager *capabilities.Manager, bindings map[string]ResultBinding, predecessors []*ResultHandle) (*PreparedOperation, error) {
	ctx = WithRequestID(ctx, ResolveRequestID(ctx, session))
	if manager == nil {
		return nil, fmt.Errorf("INVALID_PREPARED_OPERATION: no capability manager")
	}
	binding, definition, registered := manager.BindTool(call.Name)
	call.hostResult = nil
	var dependencies []*ResultHandle
	var err error
	if len(bindings) > 0 {
		call.Arguments, dependencies, err = h.resolveResultBindings(ctx, session, manager, definition, call.Arguments, bindings)
		if err != nil {
			return nil, err
		}
	}
	for _, predecessor := range predecessors {
		if err := predecessor.authorize(ctx, h, session, manager); err != nil {
			return nil, err
		}
		dependencies = appendDependency(dependencies, predecessor)
		for _, upstream := range predecessor.source.dependencies {
			if err := upstream.authorize(ctx, h, session, manager); err != nil {
				return nil, err
			}
			dependencies = appendDependency(dependencies, upstream)
		}
		if len(dependencies) > maxDataflowDependencies {
			return nil, fmt.Errorf("DATAFLOW_DEPENDENCY_LIMIT")
		}
	}
	canonTool := manager.CanonicalToolName(call.Name)
	if canonTool == "run_command" {
		call.Arguments = terminalArgs(call.Arguments)
	}
	incomingCall := call
	if !manager.ToolEnabled(canonTool) || !manager.ToolEnabled(call.Name) {
		return nil, fmt.Errorf("TOOL_DISABLED_BY_USER: tool %q is disabled in IDE settings", canonTool)
	}
	// Freeze a detached payload before approval, including nested operations.
	frozenArgs, err := snapshotToolArguments(manager.NormalizeArguments(call.Arguments))
	if err != nil {
		return nil, err
	}
	call.Arguments = frozenArgs
	call.hostEvidence = nil
	call.hostExecution = nil
	call.hostHandlerSuccess = false
	call.hostOutcome = ""
	call.hostReconciled = false
	call.Receipt = nil
	EnrichToolCallMetadata(&call)
	dispatch := h.applySessionWorkingDir(session, manager.CanonicalToolName(call.Name), call.Arguments)
	frozenDispatch, err := snapshotToolArguments(dispatch)
	if err != nil {
		return nil, err
	}
	mode := h.GetPermissionMode()
	wsRoot := h.effectiveWorkspaceRoot()
	scope := ResolveTrustedActionScope(ctx, mode, false, nil, wsRoot)
	p := &PreparedOperation{owner: h, manager: manager, registry: binding, resultFields: definition.ResultFields, dependencies: dependencies, session: session, mode: mode, scopeDigest: trustedScopeDigest(scope), call: call, scope: scope, dispatchArgs: frozenDispatch, workingDir: h.sessions.lifecycle.workingDir(session), requestDigest: capabilities.ExecutionDigest(call.Arguments)}
	id := capabilities.ExecutionProfile(ctx, session, "agent")
	id.RequestID = ResolveRequestID(ctx, session)
	id.OperationID = CanonicalOperationKey(id.RequestID, manager.CanonicalToolName(call.Name), call.Arguments)
	if slot, ok := ctx.Value(preparedToolKey{}).(preparedTool); ok && slot.operation != "" && slot.session == session && slot.name == manager.CanonicalToolName(call.Name) {
		id.RequestID, id.OperationID = slot.request, slot.operation
	}
	// Host-injected dispatch arguments must not change the slot identity
	// used by the durable journal.
	if err := h.preflightExecutionWithApprovalGate(ctx, session, incomingCall, manager, true, id.OperationID); err != nil {
		return nil, err
	}
	p.contract = capabilities.ExecutionContract{Identity: id, Tool: manager.CanonicalToolName(call.Name), Authority: scope.Source, Effects: capabilities.ResolveToolCallEffects(manager, call.Name, frozenDispatch), PayloadDigest: capabilities.ExecutionDigest(frozenDispatch), Preconditions: map[string]string{}}
	if !registered || definition.Name != p.contract.Tool || !manager.RegistryBindingCurrent(binding) {
		return nil, fmt.Errorf("APPROVAL_BINDING_STALE: registry entry disappeared")
	}
	if len(p.resultFields) > 0 || len(dependencies) > 0 {
		if err := checkDomainAttemptScope(ctx, scope.WorkspaceRoot, session, id.RequestID); err != nil {
			return nil, err
		}
	}
	p.contract.RegistryRevision = binding.Revision()
	dataflowEffects, _ := effectiveEffectsForCapabilityCheck(scope, p.contract.Tool, p.contract.Effects, call)
	if len(dependencies) > 0 && (!isReadOnlyDataflowTool(definition, dataflowEffects) || manager.RequiresAuth(p.contract.Tool)) {
		return nil, fmt.Errorf("DATAFLOW_READ_ONLY_REQUIRED")
	}
	if len(p.resultFields) > 0 && (!isReadOnlyDataflowTool(definition, dataflowEffects) || manager.RequiresAuth(p.contract.Tool)) {
		return nil, fmt.Errorf("DATAFLOW_INVALID_RESULT_SCHEMA")
	}
	if len(dependencies) > 0 {
		p.contract.DependencySHA256 = dependencyDigest(dependencies, bindings)
	}
	if len(p.resultFields) > 0 {
		p.contract.ResultSchemaSHA256 = capabilities.ExecutionDigest(p.resultFields)
	}
	p.contract.SchemaSHA256 = capabilities.ExecutionDigest(definition.Parameters)
	if p.contract.SchemaSHA256 == "" {
		return nil, fmt.Errorf("INVALID_TOOL_SCHEMA")
	}
	effective := call
	effective.Arguments = frozenDispatch
	authCode, err := authorizeCallWithOperation(scope, p.contract.Tool, p.contract.Effects, effective, p.contract.Identity.OperationID)
	if err != nil && authCode != "APPROVAL_REQUIRED" {
		return nil, fmt.Errorf("%s: %w", authCode, err)
	}
	if deadline, ok := ctx.Deadline(); ok {
		p.contract.Deadline = &deadline
	}
	if receiptHasEffect(p.contract.Effects, EffectFileWrite) {
		for _, target := range toolMutationTargets(effective) {
			path := scopeTargetPath(scope.WorkspaceRoot, target)
			if err := VerifyWorkspaceTargetAtExecutionTime(scope.WorkspaceRoot, path); err != nil {
				return nil, err
			}
			p.contract.Targets = append(p.contract.Targets, path)
			if stat, e := os.Stat(path); e == nil && stat.IsDir() {
				continue
			}
			version, e := capabilities.FileVersion(path)
			if e != nil {
				return nil, e
			}
			p.contract.Preconditions[path] = version
		}
	}
	p.contract.ApprovalBinding = capabilities.ExecutionDigest(struct {
		Contract    capabilities.ExecutionContract
		Scope, Mode string
	}{p.contract, p.scopeDigest, mode})
	// The model call ID is history only, never an approval identity.
	nonce := make([]byte, 16)
	if _, err = rand.Read(nonce); err != nil {
		return nil, err
	}
	authCall := call
	authCall.ID = "prepared_" + hex.EncodeToString(nonce)
	authCall.Arguments, err = snapshotToolArguments(frozenDispatch)
	if err != nil {
		return nil, err
	}
	authCall.Arguments["_approval_binding"] = p.contract.ApprovalBinding
	authCall.Arguments["_approval_targets"] = append([]string(nil), p.contract.Targets...)
	pre := map[string]string{}
	for k, v := range p.contract.Preconditions {
		pre[k] = v
	}
	authCall.Arguments["_approval_preconditions"] = pre
	allowed, reason, err := h.authorizeToolExecutionWithManager(ctx, session, authCall, manager, authCode == "APPROVAL_REQUIRED")
	if err != nil {
		return nil, err
	}
	if !allowed {
		return nil, &operationDenied{reason}
	}
	if authCode == "APPROVAL_REQUIRED" || mode == "ask" {
		p.perActionApproved = true
	}
	if p.perActionApproved && (len(p.resultFields) > 0 || len(p.dependencies) > 0) {
		return nil, fmt.Errorf("DATAFLOW_REUSABLE_SCOPE_REQUIRED")
	}
	if err = p.validate(ctx); err != nil {
		return nil, err
	}
	return p, nil
}

func (p *PreparedOperation) validate(ctx context.Context) error {
	if p == nil {
		return fmt.Errorf("INVALID_PREPARED_OPERATION")
	}
	for _, dep := range p.dependencies {
		if err := dep.authorize(ctx, p.owner, p.session, p.manager); err != nil {
			return err
		}
	}
	return p.validateLocal(ctx, false)
}

func (p *PreparedOperation) validateLocal(ctx context.Context, result bool) error {
	if p == nil || p.owner == nil || p.manager == nil || p.contract.ApprovalBinding == "" {
		return fmt.Errorf("INVALID_PREPARED_OPERATION")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if capabilities.ExecutionDigest(p.call.Arguments) != p.requestDigest || capabilities.ExecutionDigest(p.dispatchArgs) != p.contract.PayloadDigest {
		return fmt.Errorf("APPROVAL_BINDING_STALE: payload changed")
	}
	if p.owner.sessions.lifecycle.workingDir(p.session) != p.workingDir {
		return fmt.Errorf("APPROVAL_BINDING_STALE: session working directory changed")
	}
	if p.manager.CanonicalToolName(p.call.Name) != p.contract.Tool {
		return fmt.Errorf("APPROVAL_BINDING_STALE: alias target changed")
	}
	definition, registered := p.manager.GetDefinition(p.contract.Tool)
	if !registered || p.contract.SchemaSHA256 == "" || capabilities.ExecutionDigest(definition.Parameters) != p.contract.SchemaSHA256 {
		return fmt.Errorf("APPROVAL_BINDING_STALE: registered schema changed")
	}
	if !p.manager.ToolEnabled(p.contract.Tool) || !p.manager.ToolEnabled(p.call.Name) {
		return fmt.Errorf("TOOL_DISABLED_BY_USER: tool %q was disabled before execution", p.contract.Tool)
	}
	scope := ResolveTrustedActionScope(ctx, p.owner.GetPermissionMode(), false, nil, p.owner.effectiveWorkspaceRoot())
	// ResolveTrustedActionScope supplies defaults relative to "now". Pin those
	// host defaults once; explicit caller values and grant-map changes stay live.
	explicit, hasScope := ctx.Value(actionScopeContextKey{}).(ActionScope)
	if !hasScope || explicit.RequestID == "" {
		scope.RequestID = p.scope.RequestID
	}
	if !hasScope || explicit.ExpiresAt.IsZero() {
		scope.ExpiresAt = p.scope.ExpiresAt
	}
	if p.owner.GetPermissionMode() != p.mode || trustedScopeDigest(scope) != p.scopeDigest || (scope.Enforced && !scope.ExpiresAt.IsZero() && !time.Now().Before(scope.ExpiresAt)) {
		return fmt.Errorf("APPROVAL_BINDING_STALE: permission/scope changed")
	}
	if (!result && !p.manager.RegistryBindingCurrent(p.registry)) ||
		(result && !p.manager.ResultBindingCurrent(p.registry)) {
		return capabilities.ErrStaleRegistryBinding
	}
	if err := p.owner.preflightExecutionWithApprovalGate(ctx, p.session, p.call, p.manager, p.perActionApproved, p.contract.Identity.OperationID); err != nil {
		return err
	}
	effective := p.call
	effective.Arguments = p.dispatchArgs
	if valCode, err := authorizeCallWithOperation(scope, p.contract.Tool, p.contract.Effects, effective, p.contract.Identity.OperationID); err != nil {
		if !(valCode == "APPROVAL_REQUIRED" && p.perActionApproved) {
			return err
		}
	}
	if capabilities.ExecutionDigest(capabilities.ResolveToolCallEffects(p.manager, p.call.Name, p.dispatchArgs)) != capabilities.ExecutionDigest(p.contract.Effects) {
		return fmt.Errorf("APPROVAL_BINDING_STALE: resolved effects changed")
	}
	for path, want := range p.contract.Preconditions {
		if err := VerifyWorkspaceTargetAtExecutionTime(scope.WorkspaceRoot, path); err != nil {
			return err
		}
		got, err := capabilities.FileVersion(filepath.Clean(path))
		if err != nil {
			return err
		}
		if got != want {
			return fmt.Errorf("APPROVAL_BINDING_STALE: file precondition changed")
		}
	}
	return nil
}

// ExecutePrepared uses the existing execution boundary, never a parallel executor.
func (h *AgentRuntime) ExecutePrepared(ctx context.Context, p *PreparedOperation) (ToolCall, bool, error) {
	if p == nil || p.owner != h {
		return ToolCall{}, false, fmt.Errorf("INVALID_PREPARED_OPERATION")
	}
	if len(p.dependencies) > 0 {
		if err := p.validate(ctx); err != nil {
			return ToolCall{}, false, err
		}
	}
	ctx = context.WithValue(ctx, preparedOperationKey{}, p)
	var checkpoint *Checkpoint
	return h.executeToolCallWithManager(ctx, p.session, p.session, "Prepared host operation", p.displayCall(), &checkpoint, p.manager, h.checkpoints, false)
}
