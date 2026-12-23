// File: internal/agent/tool_broker.go
// Purpose: Option B M4 Adaptive Tool Broker & Permission Negotiation.
//          Provides truthful 5-state capability visibility (available, discoverable,
//          approval_required, disabled, forbidden) derived strictly from live
//          Capability Registry, HostCeiling, active ActionScope, and MCP health;
//          just-in-time schema hydration without granting permissions; and bounded
//          Turn 1 & Turn 2+ task-specific capability negotiation through the existing
//          host TaskAuthorizationHandler (eliminating the Turn-1 scopeLocked deadlock
//          and APPROVAL_REQUIRED dead-end while preserving HostCeiling, trusted grants,
//          revocation, PreparedOperation, RegistryBinding, Typed Dataflow, TOCTOU,
//          and exactly-once semantics).
//
// Zero parallel execution engines, registries, parsers, WALs, or databases.
// Zero hardcoded domain/tool keyword routing.

package agent

import (
	"context"
	"fmt"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
	"ttgide/internal/capabilities"
)

// ToolVisibility is the canonical 5-state availability classification exposed by ToolBroker.
type ToolVisibility string

const (
	ToolVisibilityAvailable        ToolVisibility = "available"
	ToolVisibilityDiscoverable     ToolVisibility = "discoverable"
	ToolVisibilityApprovalRequired ToolVisibility = "approval_required"
	ToolVisibilityDisabled         ToolVisibility = "disabled"
	ToolVisibilityForbidden        ToolVisibility = "forbidden"
)

// ToolBrokerEntry summarizes the exact, truthful availability of one registered tool.
type ToolBrokerEntry struct {
	Name                 string             `json:"name"`
	Category             string             `json:"category,omitempty"`
	Visibility           ToolVisibility     `json:"visibility"`
	Deferred             bool               `json:"deferred,omitempty"`
	Described            bool               `json:"described,omitempty"`
	RequiresApproval     bool               `json:"requires_approval,omitempty"`
	RequiredCapabilities []ActionCapability `json:"required_capabilities,omitempty"`
	MissingCapabilities  []ActionCapability `json:"missing_capabilities,omitempty"`
	Reason               string             `json:"reason,omitempty"`
}

// EvaluateToolVisibility computes the exact 5-state availability of toolName using
// live Capability Registry metadata, activeScope, hostCeiling, and permissionMode.
// Disclosure/discovery NEVER grants permissions.
func (h *AgentRuntime) EvaluateToolVisibility(
	sessionID string,
	toolName string,
	activeScope ActionScope,
	hostCeiling ActionScope,
	permMode string,
) ToolBrokerEntry {
	entry := ToolBrokerEntry{
		Name:       strings.TrimSpace(toolName),
		Visibility: ToolVisibilityForbidden,
	}
	if h == nil || h.capManager == nil || entry.Name == "" {
		entry.Reason = "runtime or capability registry unavailable"
		return entry
	}
	canonical := h.capManager.CanonicalToolName(entry.Name)
	entry.Name = canonical
	def, exists := h.capManager.GetDefinition(canonical)
	if !exists {
		entry.Visibility = ToolVisibilityForbidden
		entry.Reason = "not registered in capability registry"
		return entry
	}
	entry.Category = strings.TrimSpace(def.Category)
	entry.Deferred = h.IsToolDeferred(canonical)
	entry.Described = h.hasDescribedTool(sessionID, canonical)

	if !h.capManager.ToolEnabled(canonical) {
		entry.Visibility = ToolVisibilityDisabled
		entry.Reason = "disabled by user tool preferences"
		return entry
	}

	// Reflect live MCP server connectivity for mcp__* tools truthfully.
	if strings.HasPrefix(canonical, "mcp__") {
		if parts := strings.SplitN(canonical, "__", 3); len(parts) >= 2 {
			serverName := parts[1]
			for _, st := range h.mcpHealthSnapshot() {
				if strings.EqualFold(strings.TrimSpace(st.Name), serverName) {
					if !st.Connected {
						entry.Visibility = ToolVisibilityDisabled
						if strings.TrimSpace(st.LastError) != "" {
							entry.Reason = "MCP server disconnected: " + st.LastError
						} else {
							entry.Reason = "MCP server disconnected"
						}
						return entry
					}
					break
				}
			}
		}
	}

	mode := strings.ToLower(strings.TrimSpace(permMode))
	if mode == "" {
		mode = strings.ToLower(strings.TrimSpace(h.GetPermissionMode()))
	}
	if mode == "" {
		mode = "ask"
	}

	// Required capabilities evaluated against hostCeiling workspace context.
	evalScope := ActionScope{
		WorkspaceRoot: h.effectiveCapabilityWorkspace(hostCeiling),
		Capabilities: map[ActionCapability]bool{
			CapProjectRead:      true,
			CapProjectWrite:     true,
			CapScratchWrite:     true,
			CapCommandExec:      true,
			CapDesktopControl:   true,
			CapExternalMutation: true,
			CapAgentDelegation:  true,
			CapScheduleWrite:    true,
		},
	}
	reqCaps := h.RequiredCapabilitiesForTool(canonical, evalScope)
	entry.RequiredCapabilities = reqCaps

	// 1. Check HostCeiling first: anything outside HostCeiling (e.g., mutating tools in plan mode
	//    or revoked ceiling) is strictly FORBIDDEN.
	if hostCeiling.Enforced {
		for _, req := range reqCaps {
			if !hostCeiling.HasCapability(req) {
				entry.Visibility = ToolVisibilityForbidden
				entry.Reason = fmt.Sprintf("capability %q prohibited by host ceiling (%s)", req, hostCeiling.Source)
				return entry
			}
		}
	}
	if canonical == "run_command" && activeScope.Enforced && !activeScope.HasCapability(CapProjectWrite) && !hostCeiling.HasCapability(CapProjectWrite) && runtime.GOOS != "windows" {
		entry.Visibility = ToolVisibilityForbidden
		entry.Reason = "OS-level read-only process boundary unavailable on non-Windows host"
		return entry
	}

	// 2. Check active TrustedTaskScope vs HostCeiling:
	//    If a tool is INSIDE HostCeiling but missing capability in activeScope, it is NOT forbidden —
	//    it is DISCOVERABLE (or APPROVAL_REQUIRED when negotiable via TaskAuthorizationHandler)!
	var missing []ActionCapability
	if activeScope.Enforced {
		for _, req := range reqCaps {
			if !activeScope.HasCapability(req) {
				missing = append(missing, req)
			}
		}
	}
	entry.MissingCapabilities = missing
	if len(missing) > 0 {
		if mode == "plan" {
			entry.Visibility = ToolVisibilityForbidden
			entry.Reason = fmt.Sprintf("plan mode prohibits %v", missing)
			return entry
		}
		if h.taskAuthorizationHandlerSnapshot() != nil {
			entry.Visibility = ToolVisibilityApprovalRequired
			entry.RequiresApproval = true
			entry.Reason = fmt.Sprintf("within host ceiling; requires task authorization for %v", missing)
			return entry
		}
		entry.Visibility = ToolVisibilityDiscoverable
		entry.Reason = fmt.Sprintf("discoverable within host ceiling; missing task grant for %v", missing)
		return entry
	}

	// 3. Tool is inside activeScope. Check per-action approval requirement and deferred disclosure.
	effects := capabilities.ResolveToolCallEffects(h.capManager, canonical, nil)
	authCode, _ := AuthorizeCall(activeScope, canonical, effects, ToolCall{Name: canonical})
	needsApproval := authCode == "APPROVAL_REQUIRED" || (mode == "ask" && !activeScope.TaskGrantApproved && def.RequiresAuth)
	if needsApproval {
		entry.RequiresApproval = true
		entry.Visibility = ToolVisibilityApprovalRequired
		entry.Reason = "authorized in scope; requires explicit user approval before execution"
		return entry
	}
	if entry.Deferred && !entry.Described {
		entry.Visibility = ToolVisibilityDiscoverable
		entry.Reason = "deferred tool; call tool_describe to hydrate schema before invoking"
		return entry
	}
	entry.Visibility = ToolVisibilityAvailable
	entry.Reason = "ready in active scope"
	return entry
}

// ListBrokerInventory returns the complete, sorted 5-state ToolBroker inventory for
// all registered tools in the runtime without hiding negotiable HostCeiling tools.
func (h *AgentRuntime) ListBrokerInventory(sessionID string, activeScope, hostCeiling ActionScope, permMode string) []ToolBrokerEntry {
	if h == nil || h.capManager == nil {
		return nil
	}
	defs := h.capManager.GetDefinitions()
	out := make([]ToolBrokerEntry, 0, len(defs))
	for _, def := range defs {
		name := strings.TrimSpace(def.Name)
		if name == "" {
			continue
		}
		out = append(out, h.EvaluateToolVisibility(sessionID, name, activeScope, hostCeiling, permMode))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// =============================================================================
// Bounded Turn 1 & Turn 2+ Task-Specific Permission Negotiator (D05 Closure)
// =============================================================================

const maxPermissionNegotiationsPerRun = 3

// PermissionNegotiator tracks per-run capability negotiation state so Turn 1 AND
// Turn 2+ turns can negotiate missing HostCeiling capabilities through the existing
// host TaskAuthorizationHandler without deadlocking on scopeLocked, without nagging
// on denied capabilities, and without ever expanding beyond HostCeiling or revoked grants.
type PermissionNegotiator struct {
	mu              sync.RWMutex
	negotiatedCount int
	deniedCaps      map[ActionCapability]bool
	revoked         bool
}

func newPermissionNegotiator() *PermissionNegotiator {
	return &PermissionNegotiator{
		deniedCaps: make(map[ActionCapability]bool),
	}
}

// MarkRevoked permanently halts any further capability upgrades for this run (thread-safe).
func (pn *PermissionNegotiator) MarkRevoked() {
	if pn == nil {
		return
	}
	pn.mu.Lock()
	pn.revoked = true
	pn.mu.Unlock()
}

// IsRevoked reports whether this negotiator has been revoked (thread-safe).
func (pn *PermissionNegotiator) IsRevoked() bool {
	if pn == nil {
		return true
	}
	pn.mu.RLock()
	defer pn.mu.RUnlock()
	return pn.revoked
}

// CanNegotiate reports whether any of requestedCaps can be negotiated via TaskAuthorizationHandler.
func (pn *PermissionNegotiator) CanNegotiate(requestedCaps []ActionCapability) []ActionCapability {
	if pn == nil {
		return nil
	}
	pn.mu.RLock()
	defer pn.mu.RUnlock()
	if pn.revoked || pn.negotiatedCount >= maxPermissionNegotiationsPerRun {
		return nil
	}
	var eligible []ActionCapability
	for _, c := range requestedCaps {
		if pn.deniedCaps[c] {
			continue
		}
		eligible = appendUniqueCapability(eligible, c)
	}
	return eligible
}

func isActionScopeExpiredAt(sc ActionScope, now time.Time) bool {
	return sc.Enforced && !sc.ExpiresAt.IsZero() && !now.Before(sc.ExpiresAt)
}

func sameScopeWorkspaceIdentity(a, b string) bool {
	ta := strings.TrimSpace(a)
	tb := strings.TrimSpace(b)
	if ta == "" || tb == "" {
		return true
	}
	ca := capabilities.CanonicalFileTarget(ta)
	cb := capabilities.CanonicalFileTarget(tb)
	if ca != "" && cb != "" && strings.EqualFold(ca, cb) {
		return true
	}
	// Also allow Assistant scratch <-> owner project root lineage only when explicitly same owner.
	oa := ownerProjectRootForScope(ta)
	ob := ownerProjectRootForScope(tb)
	if oa != "" && ob != "" && strings.EqualFold(capabilities.CanonicalFileTarget(oa), capabilities.CanonicalFileTarget(ob)) {
		return true
	}
	return false
}

// mergeGrantedScopePreservingRestrictions monotonically merges newlyGranted capabilities
// into base while strictly preserving ALL grant restrictions:
//   - AllowedTargets & RestrictTargets (including EMPTY intersection -> RestrictTargets=true, AllowedTargets=[])
//   - MaxMutatingOps / AuthorizedSlotsByTool / AuthorizedSlotsByEffect & chained SharedSlotBudget
//   - Earliest non-zero ExpiresAt (rejecting already-expired scopes)
//   - WorkspaceRoot, SessionID, RequestID identity binding
//   - RequireApprovalFor preserved for any effect not covered by newlyGranted
//   - ApprovedCapabilities tracks ONLY explicitly approved capabilities (never global bypass!)
func mergeGrantedScopePreservingRestrictions(
	base ActionScope,
	granted ActionScope,
	hostCeiling ActionScope,
	newlyGranted []ActionCapability,
	now time.Time,
) (ActionScope, error) {
	if isActionScopeExpiredAt(hostCeiling, now) {
		return base, fmt.Errorf("ACTION_SCOPE_EXPIRED: host ceiling expired at %s", hostCeiling.ExpiresAt.Format(time.RFC3339))
	}
	if isActionScopeExpiredAt(base, now) {
		return base, fmt.Errorf("ACTION_SCOPE_EXPIRED: active scope expired at %s", base.ExpiresAt.Format(time.RFC3339))
	}
	if isActionScopeExpiredAt(granted, now) {
		return base, fmt.Errorf("ACTION_SCOPE_EXPIRED: negotiated grant expired at %s", granted.ExpiresAt.Format(time.RFC3339))
	}
	if !sameScopeWorkspaceIdentity(base.WorkspaceRoot, granted.WorkspaceRoot) ||
		!sameScopeWorkspaceIdentity(hostCeiling.WorkspaceRoot, granted.WorkspaceRoot) {
		return base, fmt.Errorf("WORKSPACE_MISMATCH: negotiated grant workspace %q does not match scope workspace %q", granted.WorkspaceRoot, base.WorkspaceRoot)
	}
	if base.SessionID != "" && granted.SessionID != "" && base.SessionID != granted.SessionID {
		return base, fmt.Errorf("SESSION_BINDING_MISMATCH: grant session %q != active session %q", granted.SessionID, base.SessionID)
	}
	if base.RequestID != "" && granted.RequestID != "" && base.RequestID != granted.RequestID {
		return base, fmt.Errorf("REQUEST_BINDING_MISMATCH: grant request %q != active request %q", granted.RequestID, base.RequestID)
	}

	merged := cloneActionScope(base)
	if merged.Capabilities == nil {
		merged.Capabilities = make(map[ActionCapability]bool)
	}
	if merged.ApprovedCapabilities == nil {
		merged.ApprovedCapabilities = make(map[ActionCapability]bool)
		// Seed with already-approved capabilities if base previously held a task grant.
		if base.TaskGrantApproved && len(base.ApprovedCapabilities) == 0 {
			for c, ok := range base.EffectiveCapabilities() {
				if ok {
					merged.ApprovedCapabilities[c] = true
				}
			}
		}
	}
	for _, c := range newlyGranted {
		if hostCeiling.HasCapability(c) && granted.HasCapability(c) {
			merged.Capabilities[c] = true
			merged.ApprovedCapabilities[c] = true
		}
	}
	if granted.DelegatedProjectWriteAuthorized && hostCeiling.HasCapability(CapProjectWrite) && hostCeiling.DelegatedProjectWriteAuthorized {
		merged.DelegatedProjectWriteAuthorized = true
		merged.ApprovedCapabilities[CapAgentDelegation] = true
	}

	// Preserve RequireApprovalFor: union approval requirements from hostCeiling/base/granted,
	// clearing ONLY effects covered by newlyGranted capabilities when granted.TaskGrantApproved
	// is true AND granted itself did not keep RequireApprovalFor on that effect.
	// Any ungranted capability sharing an effect remains independently blocked by ApprovedCapabilities in tools.go.
	if len(base.RequireApprovalFor) > 0 || len(granted.RequireApprovalFor) > 0 || len(hostCeiling.RequireApprovalFor) > 0 {
		reqApp := make(map[EffectKind]bool)
		for eff, req := range hostCeiling.RequireApprovalFor {
			if req {
				reqApp[eff] = true
			}
		}
		for eff, req := range base.RequireApprovalFor {
			if req {
				reqApp[eff] = true
			}
		}
		if granted.TaskGrantApproved {
			for _, c := range newlyGranted {
				if !merged.ApprovedCapabilities[c] {
					continue
				}
				switch c {
				case CapProjectWrite, CapScratchWrite:
					delete(reqApp, EffectFileWrite)
				case CapCommandExec, CapDesktopControl:
					delete(reqApp, EffectSystem)
				case CapExternalMutation:
					delete(reqApp, EffectExternal)
				case CapScheduleWrite:
					delete(reqApp, EffectSchedule)
				}
			}
		}
		for eff, req := range granted.RequireApprovalFor {
			if req {
				reqApp[eff] = true
			}
		}
		if len(reqApp) > 0 {
			merged.RequireApprovalFor = reqApp
		} else {
			merged.RequireApprovalFor = nil
		}
	}

	// Mark TaskGrantApproved ONLY when there is at least one approved capability;
	// tools.go strictly enforces ApprovedCapabilities + RequireApprovalFor per tool so
	// TaskGrantApproved can NEVER bypass approval for ungranted or approval-gated effects!
	if granted.TaskGrantApproved && len(merged.ApprovedCapabilities) > 0 {
		merged.TaskGrantApproved = true
	}

	// Preserve AllowedTargets & RestrictTargets via strict intersection, including EMPTY intersection!
	wsForTargets := merged.WorkspaceRoot
	if wsForTargets == "" {
		wsForTargets = hostCeiling.WorkspaceRoot
	}
	merged.AllowedTargets, merged.RestrictTargets = intersectTargetSlices(
		wsForTargets,
		base.AllowedTargets, base.RestrictTargets || len(base.AllowedTargets) > 0,
		granted.AllowedTargets, granted.RestrictTargets || len(granted.AllowedTargets) > 0,
	)
	// Also re-intersect against hostCeiling targets so ceiling target restriction can never loosen.
	merged.AllowedTargets, merged.RestrictTargets = intersectTargetSlices(
		wsForTargets,
		merged.AllowedTargets, merged.RestrictTargets,
		hostCeiling.AllowedTargets, hostCeiling.RestrictTargets || len(hostCeiling.AllowedTargets) > 0,
	)

	// Preserve & narrow per-tool and per-effect quotas (MaxMutatingOps) and chain SharedSlotBudget
	// so previously claimed slots are NEVER reset and child scopes share one aggregate quota!
	merged.AuthorizedSlotsByTool = intersectToolSlotMaps(base.AuthorizedSlotsByTool, granted.AuthorizedSlotsByTool)
	merged.AuthorizedSlotsByTool = intersectToolSlotMaps(merged.AuthorizedSlotsByTool, hostCeiling.AuthorizedSlotsByTool)
	merged.AuthorizedSlotsByEffect = intersectEffectSlotMaps(base.AuthorizedSlotsByEffect, granted.AuthorizedSlotsByEffect)
	merged.AuthorizedSlotsByEffect = intersectEffectSlotMaps(merged.AuthorizedSlotsByEffect, hostCeiling.AuthorizedSlotsByEffect)
	if len(merged.AuthorizedSlotsByTool) > 0 || len(merged.AuthorizedSlotsByEffect) > 0 || base.sharedBudget != nil || granted.sharedBudget != nil {
		parentBudget := base.sharedBudget
		if parentBudget == nil {
			parentBudget = granted.sharedBudget
		}
		merged.sharedBudget = newSharedSlotBudget(parentBudget, merged.AuthorizedSlotsByTool, merged.AuthorizedSlotsByEffect)
	}

	// Preserve earliest non-zero ExpiresAt across base, hostCeiling, and granted.
	merged.ExpiresAt = earliestNonZeroTime(base.ExpiresAt, hostCeiling.ExpiresAt, granted.ExpiresAt)

	// Preserve identity fields.
	if merged.WorkspaceRoot == "" {
		merged.WorkspaceRoot = hostCeiling.WorkspaceRoot
	}
	if merged.SessionID == "" {
		merged.SessionID = hostCeiling.SessionID
	}
	if merged.RequestID == "" {
		merged.RequestID = hostCeiling.RequestID
	}

	merged.SyncEffectsFromCapabilities()
	if strings.TrimSpace(granted.Source) != "" && !strings.Contains(merged.Source, granted.Source) {
		merged.Source = merged.Source + "+" + granted.Source
	}
	return merged, nil
}

// NegotiateCapabilities requests task-specific authorization for missingCaps (strictly
// inside taskAuth.HostCeiling) via the existing host TaskAuthorizationHandler.
// Checks revocation, context cancellation, and expiration both BEFORE and AFTER waiting
// on authHandler. Preserves all grant restrictions (AllowedTargets including empty
// intersection, MaxMutatingOps/SharedSlotBudget, ExpiresAt, RequireApprovalFor, workspace
// & session/request bindings) and strictly tracks ApprovedCapabilities per capability.
func (pn *PermissionNegotiator) NegotiateCapabilities(
	ctx context.Context,
	h *AgentRuntime,
	taskAuth *TaskAuthorization,
	req TaskAuthorizationRequest,
) (approved bool, newlyGranted []ActionCapability, err error) {
	if pn == nil || h == nil || taskAuth == nil || pn.IsRevoked() {
		return false, nil, nil
	}
	if ctx != nil && ctx.Err() != nil {
		return false, nil, ctx.Err()
	}
	nowBefore := time.Now()
	if isActionScopeExpiredAt(taskAuth.HostCeiling, nowBefore) || isActionScopeExpiredAt(taskAuth.TrustedTaskScope, nowBefore) {
		return false, nil, fmt.Errorf("ACTION_SCOPE_EXPIRED: cannot negotiate capabilities on expired scope")
	}
	if !taskAuth.AllowInteractiveUpgrade || strings.EqualFold(strings.TrimSpace(req.PermissionMode), "plan") {
		return false, nil, nil
	}
	eligible := pn.CanNegotiate(req.RequestedCapabilities)
	if len(eligible) == 0 {
		return false, nil, nil
	}
	// Strictly clamp requested capabilities against HostCeiling before ever consulting the handler.
	var withinCeiling []ActionCapability
	for _, c := range eligible {
		if taskAuth.HostCeiling.HasCapability(c) && !taskAuth.TrustedTaskScope.HasCapability(c) {
			withinCeiling = appendUniqueCapability(withinCeiling, c)
		}
	}
	if len(withinCeiling) == 0 {
		return false, nil, nil
	}
	authHandler := h.taskAuthorizationHandlerSnapshot()
	if authHandler == nil {
		return false, nil, nil
	}

	pn.mu.Lock()
	if pn.revoked || pn.negotiatedCount >= maxPermissionNegotiationsPerRun {
		pn.mu.Unlock()
		return false, nil, nil
	}
	pn.negotiatedCount++
	pn.mu.Unlock()

	reqCopy := req
	reqCopy.RequestedCapabilities = withinCeiling
	workspaceGeneration := h.currentWorkspaceGeneration()
	grant, ok, authErr := authHandler(ctx, reqCopy)

	// Re-check revocation, cancellation, and expiration AFTER waiting on authHandler!
	if pn.IsRevoked() {
		return false, nil, fmt.Errorf("PERMISSION_REVOKED: authorization revoked while awaiting approval")
	}
	if ctx != nil && ctx.Err() != nil {
		return false, nil, ctx.Err()
	}
	nowAfter := time.Now()
	interactive, _ := ctx.Value(nativeApprovalTimeKey{}).(*nativeApprovalTime)
	if interactive != nil && (h.currentWorkspaceGeneration() != workspaceGeneration || h.GetPermissionMode() != req.PermissionMode) {
		return false, nil, fmt.Errorf("ACTION_OUT_OF_SCOPE: workspace or permission mode changed while awaiting approval")
	}
	if isActionScopeExpiredAt(taskAuth.HostCeiling, nowAfter) || isActionScopeExpiredAt(taskAuth.TrustedTaskScope, nowAfter) {
		if interactive == nil || authErr != nil || !ok || taskAuth.HasExplicitTaskGrant || taskAuth.Provenance != "ungranted_default_readonly" {
			return false, nil, fmt.Errorf("ACTION_SCOPE_EXPIRED: scope expired while awaiting approval")
		}
		// A first grant is issued at the operator's decision. Refresh only the
		// ungranted baseline's expiry, preserving its targets and restrictions.
		fresh := ResolveHostCeilingScope(req.PermissionMode, false, nil, req.WorkspaceRoot)
		taskAuth.HostCeiling.ExpiresAt = fresh.ExpiresAt
		taskAuth.TrustedTaskScope.ExpiresAt = fresh.ExpiresAt
	}
	if authErr != nil || !ok {
		pn.mu.Lock()
		for _, c := range withinCeiling {
			pn.deniedCaps[c] = true
		}
		pn.mu.Unlock()
		return false, nil, authErr
	}
	if strings.TrimSpace(grant.Source) == "" {
		grant.Source = "interactive_task_approval"
	}

	// Apply HostTaskGrant strictly within HostCeiling, then preserve all grant restrictions!
	grantedScope := ApplyHostTaskGrantToCeiling(taskAuth.HostCeiling, grant)
	if req.SessionID != "" {
		grantedScope.SessionID = req.SessionID
	}
	if req.RequestID != "" {
		grantedScope.RequestID = req.RequestID
	}
	for c, allow := range grantedScope.EffectiveCapabilities() {
		if allow && taskAuth.HostCeiling.HasCapability(c) && !taskAuth.TrustedTaskScope.HasCapability(c) {
			newlyGranted = appendUniqueCapability(newlyGranted, c)
		}
	}
	if len(newlyGranted) == 0 {
		return false, nil, nil
	}
	merged, mergeErr := mergeGrantedScopePreservingRestrictions(taskAuth.TrustedTaskScope, grantedScope, taskAuth.HostCeiling, newlyGranted, nowAfter)
	if mergeErr != nil {
		return false, nil, mergeErr
	}
	taskAuth.TrustedTaskScope = merged
	taskAuth.HasExplicitTaskGrant = true
	return true, newlyGranted, nil
}

// RequiredCapabilitiesForToolBatch collects the unique non-read capabilities required by
// calls that are inside hostCeiling but not yet present in activeScope.
func (h *AgentRuntime) MissingCapabilitiesForToolBatch(
	sessionID string,
	calls []ToolCall,
	activeScope ActionScope,
	hostCeiling ActionScope,
) ([]ActionCapability, []string) {
	if h == nil || h.capManager == nil || len(calls) == 0 {
		return nil, nil
	}
	var missing []ActionCapability
	var targets []string
	evalScope := ActionScope{
		WorkspaceRoot: h.effectiveCapabilityWorkspace(hostCeiling),
		Capabilities: map[ActionCapability]bool{
			CapProjectRead:      true,
			CapProjectWrite:     true,
			CapScratchWrite:     true,
			CapCommandExec:      true,
			CapDesktopControl:   true,
			CapExternalMutation: true,
			CapAgentDelegation:  true,
			CapScheduleWrite:    true,
		},
	}
	for _, tc := range calls {
		canonical := h.capManager.CanonicalToolName(strings.TrimSpace(tc.Name))
		if canonical == "" || !h.capManager.ToolEnabled(canonical) {
			continue
		}
		if p := strings.TrimSpace(extractPathArg(tc.Arguments)); p != "" {
			targets = appendUniqueString(targets, p)
		}
		effects := capabilities.ResolveToolCallEffects(h.capManager, canonical, tc.Arguments)
		_, required := effectiveEffectsForCapabilityCheck(evalScope, strings.ToLower(canonical), effects, tc)
		for _, req := range required {
			if req == CapProjectRead {
				continue
			}
			if hostCeiling.HasCapability(req) && !activeScope.HasCapability(req) {
				missing = appendUniqueCapability(missing, req)
			}
		}
	}
	return missing, targets
}

// applyNegotiatedCapabilitiesToScope monotonically merges newly approved HostCeiling
// capabilities into an active ActionScope while strictly preserving ALL grant restrictions
// (targets including empty intersection, slot quotas/SharedSlotBudget, expiry, workspace/session
// bindings, RequireApprovalFor, and per-capability ApprovedCapabilities).
func applyNegotiatedCapabilitiesToScope(active ActionScope, trusted ActionScope, hostCeiling ActionScope, newlyGranted []ActionCapability) ActionScope {
	merged, err := mergeGrantedScopePreservingRestrictions(active, trusted, hostCeiling, newlyGranted, time.Now())
	if err != nil {
		// Fail closed: keep active scope unchanged when grant invariants fail!
		return active
	}
	return merged
}

// hasUnknownOutcomeReceipt reports whether any execution receipt recorded an uncertain
// outcome (OutcomeUnknown), which strictly prohibits automatic retries or continuation.
func hasUnknownOutcomeReceipt(receipts []ExecutionReceipt) bool {
	for _, r := range receipts {
		if r.Outcome == capabilities.OutcomeUnknown {
			return true
		}
	}
	return false
}

// filterToolSchemasForActiveTurn filters base tool schemas strictly by activeScope while
// keeping explicitly tool_describe-hydrated tools visible when they lie within hostCeiling
// and interactive permission negotiation is permitted (JIT schema hydration without granting
// permissions).
func (h *AgentRuntime) filterToolSchemasForActiveTurn(
	sessionID string,
	baseSchemas []map[string]any,
	activeScope ActionScope,
	hostCeiling ActionScope,
	allowNegotiableHydration bool,
) []map[string]any {
	filtered := h.filterToolSchemasByActionScope(baseSchemas, activeScope, true)
	if !allowNegotiableHydration || !hostCeiling.Enforced {
		return filtered
	}
	hydrated := h.appendSessionDescribedTools(sessionID, nil)
	if len(hydrated) == 0 {
		return filtered
	}
	positions := make(map[string]int, len(filtered))
	for i, ts := range filtered {
		if fn, ok := ts["function"].(map[string]any); ok {
			if nm, ok := fn["name"].(string); ok {
				positions[nm] = i
			}
		}
	}
	ceilingAllowed := h.filterToolSchemasByActionScope(hydrated, hostCeiling, true)
	for _, ts := range ceilingAllowed {
		if fn, ok := ts["function"].(map[string]any); ok {
			if nm, ok := fn["name"].(string); ok {
				if i, exists := positions[nm]; exists {
					// Keep negotiable actions visible after explicit discovery.
					// PreparedOperation still authorizes the specific call.
					if _, actionTool := h.scopeToolActionSchema(hostCeiling, nm, ts); actionTool {
						filtered[i] = ts
					}
					continue
				}
				positions[nm] = len(filtered)
				filtered = append(filtered, ts)
			}
		}
	}
	return filtered
}
