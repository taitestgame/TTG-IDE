package experiments

import (
	"context"
	"fmt"
	"time"
	"ttgide/internal/agent"
	"ttgide/internal/capabilities"
)

const StrictHardCap = "STRICT_HARD_CAP"
const ExplicitBoundedRisk = "EXPLICIT_BOUNDED_RISK"
const GenerationRiskAcknowledgment = "I_ACCEPT_NO_ABSOLUTE_SPEND_CAP_FOR_THIS_EXACT_RUN"

// Redacted projection of the existing model registry, never a credential store.
type GenerationRouteInfo struct {
	ID              string `json:"id"`
	Provider        string `json:"provider"`
	Model           string `json:"model"`
	Version         string `json:"version"`
	Endpoint        string `json:"endpoint"`
	Revision        string `json:"revision"`
	MaxOutputTokens int    `json:"max_output_tokens"`
	EvidenceKind    string `json:"evidence_kind"`
}
type GenerationRouteSource interface {
	DescribeGenerationRoute(string) (GenerationRouteInfo, error)
	ResolveGenerationRoute(context.Context, string, string) (agent.AgentRuntimeConfig, error)
}

// Trusted host wiring only. No Wails/model binding accepts a source, URL, key,
// hard-cap verification flag, account pool or fallback configuration.
func (m *Manager) SetGenerationRouteSource(source GenerationRouteSource) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.generationRouteSource = source
}

func (m *Manager) PrepareProviderGeneration(ctx context.Context, id, routeID, policy string, maxSpendMicros int64) (LiveAdmissionProposal, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e := m.experiments[id]
	if m.closed || e == nil || e.Research == nil || e.Research.Mode != LiveGeneration || e.Canceled || e.Archived || m.researchActive[id] != nil || e.Research.Generation == nil || e.Research.Generation.Status != "AWAITING_GRANT" {
		return LiveAdmissionProposal{}, fmt.Errorf("live generation unavailable")
	}
	if policy != StrictHardCap && policy != ExplicitBoundedRisk || maxSpendMicros < 0 || maxSpendMicros > 100_000_000 {
		return LiveAdmissionProposal{}, fmt.Errorf("explicit bounded cost policy required")
	}
	if m.generationRouteSource == nil {
		return LiveAdmissionProposal{}, fmt.Errorf("no configured generation route source")
	}
	info, err := m.generationRouteSource.DescribeGenerationRoute(routeID)
	if err != nil {
		return LiveAdmissionProposal{}, err
	}
	if info.ID != routeID || info.Model == "" || info.Version != info.Model || info.Revision == "" || info.MaxOutputTokens < 1 || info.MaxOutputTokens > 8192 {
		return LiveAdmissionProposal{}, fmt.Errorf("unconfirmed generation route")
	}
	if err = m.verifyParent(ctx, *e); err != nil {
		return LiveAdmissionProposal{}, err
	}
	cfg := agent.AgentRuntimeConfig{BaseURL: info.Endpoint, Model: info.Model, MaxOutputTokens: info.MaxOutputTokens}
	endpoint, err := agent.GenerationEndpoint(cfg)
	if err != nil {
		return LiveAdmissionProposal{}, err
	}
	if m.generationProviders == nil {
		m.generationProviders = map[string]*generationProvider{}
	}
	m.generationProviders[id] = &generationProvider{cfg: cfg, route: &info}
	p := LiveAdmissionProposal{ExperimentID: id, TaskID: e.Research.Task, Provider: info.Provider, Model: info.Model, ModelVersion: info.Version, Transport: "data_json_no_tools", Baseline: e.Baseline.Fingerprint, Source: e.ParentSource.Fingerprint, Oracle: e.OracleDigest, Targets: append([]string(nil), e.TargetFiles...), Profile: "generation_only", Budget: e.Research.Budget, MaxSpendMicros: maxSpendMicros, Revision: e.Revision, ExpiresAt: time.Now().UTC().Add(5 * time.Minute), FallbackPolicy: "DENY", RouteDigest: capabilities.ExecutionDigest(info), IntentDigest: capabilities.ExecutionDigest([]string{e.Research.Task, e.Research.Objective}), CostPolicy: policy, RouteID: routeID, RequestID: nonce("request_"), RequestEndpointDigest: capabilities.ExecutionDigest(endpoint), ProviderStatus: "CONFIGURED_COMPATIBLE_ROUTE_NOT_DISPATCHED", ApprovalStatus: "AWAITING_EXACT_HUMAN_GRANT", Boundary: BoundaryDecision{Profile: "generation_only", Status: "DATA_ONLY_NO_EXECUTOR"}}
	p.PricingStatus = "BLOCKED_NO_PROVIDER_ENFORCED_HARD_CAP"
	if policy == ExplicitBoundedRisk {
		p.PricingStatus = "BOUNDED_RISK_NOT_A_HARD_CAP"
		p.RiskDisclosure = GenerationRiskAcknowledgment
	}
	p.Digest = capabilities.ExecutionDigest(p)
	m.liveProposals[id] = p
	return p, nil
}

func (m *Manager) ApproveProviderGeneration(ctx context.Context, id, digest string, revision uint64, ack string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	e := m.experiments[id]
	p, ok := m.liveProposals[id]
	if !ok || e == nil || e.Research == nil || e.Research.Mode != LiveGeneration || p.Digest != digest || p.Revision != revision || e.Revision != revision || m.researchActive[id] != nil {
		return fmt.Errorf("GENERATION_GRANT_INVALID_OR_STALE")
	}
	if p.CostPolicy != ExplicitBoundedRisk || ack != GenerationRiskAcknowledgment || p.RiskDisclosure != ack {
		return fmt.Errorf("GENERATION_COST_POLICY_BLOCKED_OR_RISK_NOT_EXPLICITLY_ACCEPTED")
	}
	if err := m.validateGenerationGrantLocked(ctx, e, p); err != nil {
		return err
	}
	if e.Research.Generation.Status != "AWAITING_GRANT" {
		return fmt.Errorf("generation single-dispatch")
	}
	if m.generationGrants == nil {
		m.generationGrants = map[string]generationGrant{}
	}
	e.Research.Generation.Status = "AUTHORIZED_LIVE_GENERATION"
	e.Research.Generation.GrantDigest = p.Digest
	e.Research.Model = p.Model
	if err := m.persistLocked(e); err != nil {
		e.Research.Generation.Status = "BLOCKED"
		return err
	}
	m.generationGrants[id] = generationGrant{proposal: p, revision: e.Revision}
	return nil
}

func (m *Manager) validateProviderRouteLocked(e *Experiment, p LiveAdmissionProposal) error {
	provider := m.generationProviders[e.ID]
	if e.Research.Mode != LiveGeneration || provider == nil || provider.route == nil || m.generationRouteSource == nil || p.CostPolicy != ExplicitBoundedRisk || p.RiskDisclosure != GenerationRiskAcknowledgment || p.RequestID == "" {
		return fmt.Errorf("LIVE_GENERATION_BLOCKED_COST_POLICY_OR_ROUTE")
	}
	info, err := m.generationRouteSource.DescribeGenerationRoute(p.RouteID)
	if err != nil || capabilities.ExecutionDigest(info) != p.RouteDigest || info.ID != p.RouteID || info.Provider != p.Provider || info.Model != p.Model || info.Version != p.ModelVersion {
		return fmt.Errorf("GENERATION_PROVIDER_CONFIGURATION_CHANGED")
	}
	endpoint, err := agent.GenerationEndpoint(provider.cfg)
	if err != nil || capabilities.ExecutionDigest(endpoint) != p.RequestEndpointDigest {
		return fmt.Errorf("GENERATION_PROVIDER_ENDPOINT_CHANGED")
	}
	return nil
}
