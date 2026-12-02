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
	negotiatedCount int
	deniedCaps      map[ActionCapability]bool
	revoked         bool
}

func newPermissionNegotiator() *PermissionNegotiator {
	return &PermissionNegotiator{
		deniedCaps: make(map[ActionCapability]bool),
	}
}

// MarkRevoked permanently halts any further capability upgrades for this run.
func (pn *PermissionNegotiator) MarkRevoked() {
	if pn == nil {
		return
	}
	pn.revoked = true
}

// CanNegotiate reports whether any of requestedCaps can be negotiated via TaskAuthorizationHandler.
func (pn *PermissionNegotiator) CanNegotiate(requestedCaps []ActionCapability) []ActionCapability {
	if pn == nil || pn.revoked || pn.negotiatedCount >= maxPermissionNegotiationsPerRun {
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

// NegotiateCapabilities requests task-specific authorization for missingCaps (strictly
// inside taskAuth.HostCeiling) via the existing host TaskAuthorizationHandler.
// If approved, returns the monotonically merged TrustedTaskScope (clamped by HostCeiling).
// If denied or unavailable, marks the requested capabilities denied for this run so the
// user is never nagged repeatedly.
func (pn *PermissionNegotiator) NegotiateCapabilities(
	ctx context.Context,
	h *AgentRuntime,
	taskAuth *TaskAuthorization,
	req TaskAuthorizationRequest,
) (approved bool, newlyGranted []ActionCapability, err error) {
	if pn == nil || h == nil || taskAuth == nil || pn.revoked {
		return false, nil, nil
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

	pn.negotiatedCount++
	reqCopy := req
	reqCopy.RequestedCapabilities = withinCeiling
	grant, ok, authErr := authHandler(ctx, reqCopy)
	if authErr != nil || !ok {
		for _, c := range withinCeiling {
			pn.deniedCaps[c] = true
		}
		return false, nil, authErr
	}
	if strings.TrimSpace(grant.Source) == "" {
		grant.Source = "interactive_task_approval"
	}

	// Monotonically merge the newly approved HostTaskGrant into TrustedTaskScope,
	// strictly clamped to HostCeiling so HostCeiling can NEVER be exceeded!
	grantedScope := ApplyHostTaskGrantToCeiling(taskAuth.HostCeiling, grant)
	merged := cloneActionScope(taskAuth.TrustedTaskScope)
	if merged.Capabilities == nil {
		merged.Capabilities = make(map[ActionCapability]bool)
	}
	for c, allow := range grantedScope.EffectiveCapabilities() {
		if allow && taskAuth.HostCeiling.HasCapability(c) {
			if !merged.Capabilities[c] {
				newlyGranted = appendUniqueCapability(newlyGranted, c)
			}
			merged.Capabilities[c] = true
		}
	}
	if grantedScope.DelegatedProjectWriteAuthorized && taskAuth.HostCeiling.HasCapability(CapProjectWrite) {
		merged.DelegatedProjectWriteAuthorized = true
	}
	if grantedScope.TaskGrantApproved {
		merged.TaskGrantApproved = true
	}
	if len(grantedScope.AllowedTargets) > 0 && !merged.RestrictTargets && len(merged.AllowedTargets) == 0 {
		merged.AllowedTargets = append([]string(nil), grantedScope.AllowedTargets...)
		merged.RestrictTargets = grantedScope.RestrictTargets
	}
	merged.SyncEffectsFromCapabilities()
	if strings.TrimSpace(grant.Source) != "" && !strings.Contains(merged.Source, grant.Source) {
		merged.Source = merged.Source + "+" + grant.Source
	}
	taskAuth.TrustedTaskScope = merged
	taskAuth.HasExplicitTaskGrant = true
	return len(newlyGranted) > 0, newlyGranted, nil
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
		for _, req := range h.RequiredCapabilitiesForTool(canonical, evalScope) {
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
// capabilities into an active ActionScope without ever exceeding hostCeiling.
func applyNegotiatedCapabilitiesToScope(active ActionScope, trusted ActionScope, hostCeiling ActionScope, newlyGranted []ActionCapability) ActionScope {
	merged := cloneActionScope(active)
	if merged.Capabilities == nil {
		merged.Capabilities = make(map[ActionCapability]bool)
	}
	for _, c := range newlyGranted {
		if hostCeiling.HasCapability(c) && trusted.HasCapability(c) {
			merged.Capabilities[c] = true
		}
	}
	if trusted.DelegatedProjectWriteAuthorized && hostCeiling.HasCapability(CapProjectWrite) {
		merged.DelegatedProjectWriteAuthorized = true
	}
	if trusted.TaskGrantApproved {
		merged.TaskGrantApproved = true
	}
	if trusted.RestrictTargets && len(trusted.AllowedTargets) > 0 && !merged.RestrictTargets {
		merged.RestrictTargets = true
		merged.AllowedTargets = append([]string(nil), trusted.AllowedTargets...)
	}
	if strings.TrimSpace(trusted.Source) != "" && !strings.Contains(merged.Source, "interactive_task_approval") {
		merged.Source = merged.Source + "+negotiated"
	}
	merged.SyncEffectsFromCapabilities()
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
	seen := make(map[string]bool, len(filtered))
	for _, ts := range filtered {
		if fn, ok := ts["function"].(map[string]any); ok {
			if nm, ok := fn["name"].(string); ok {
				seen[nm] = true
			}
		}
	}
	ceilingAllowed := h.filterToolSchemasByActionScope(hydrated, hostCeiling, true)
	for _, ts := range ceilingAllowed {
		if fn, ok := ts["function"].(map[string]any); ok {
			if nm, ok := fn["name"].(string); ok && !seen[nm] {
				seen[nm] = true
				filtered = append(filtered, ts)
			}
		}
	}
	return filtered
}
