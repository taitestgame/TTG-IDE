package experiments

import (
	"context"
	"fmt"
	"regexp"
	"time"
	"ttgide/internal/capabilities"
)

// A boundary report is diagnostic data. It cannot install an executor, grant
// effects, or turn a caller-provided "verified" boolean into host authority.
type BoundaryDecision struct {
	Profile     string `json:"profile"`
	Status      string `json:"status"`
	Containment string `json:"containment"`
	Filesystem  string `json:"filesystem"`
	Network     string `json:"network"`
	Desktop     string `json:"desktop"`
	Resources   string `json:"resources"`
	Reason      string `json:"reason"`
}
type ResearchExecutionBoundary interface {
	Assess(profile string) BoundaryDecision
}
type controlledResearchBoundary struct{}

func (controlledResearchBoundary) Assess(profile string) BoundaryDecision {
	return BoundaryDecision{Profile: profile, Status: "LIVE_MODEL_EXECUTION_BLOCKED", Containment: "NOT_VERIFIED", Filesystem: "NOT_VERIFIED", Network: "NOT_VERIFIED", Desktop: "NOT_VERIFIED", Resources: "PARTIAL_MANAGED_TERMINAL_ONLY", Reason: "No approved OS-isolated worker installed; worktrees, AST filtering and Job Objects alone are not a hostile-code sandbox"}
}

type LiveAdmissionProposal struct {
	CostPolicy            string           `json:"cost_policy,omitempty"`
	RiskDisclosure        string           `json:"risk_disclosure,omitempty"`
	RouteID               string           `json:"route_id,omitempty"`
	RequestID             string           `json:"request_id,omitempty"`
	RequestEndpointDigest string           `json:"request_endpoint_digest,omitempty"`
	FallbackPolicy        string           `json:"fallback_policy,omitempty"`
	ModelVersion          string           `json:"model_version,omitempty"`
	RouteDigest           string           `json:"route_digest,omitempty"`
	IntentDigest          string           `json:"intent_digest,omitempty"`
	ExperimentID          string           `json:"experiment_id"`
	TaskID                string           `json:"task_id"`
	Provider              string           `json:"provider"`
	Model                 string           `json:"model"`
	Transport             string           `json:"transport"`
	Baseline              string           `json:"baseline"`
	Source                string           `json:"source"`
	Oracle                string           `json:"oracle"`
	Targets               []string         `json:"targets"`
	Profile               string           `json:"profile"`
	Budget                ResearchBudget   `json:"budget"`
	MaxSpendMicros        int64            `json:"max_spend_micros"`
	Revision              uint64           `json:"revision"`
	ExpiresAt             time.Time        `json:"expires_at"`
	Digest                string           `json:"digest"`
	Boundary              BoundaryDecision `json:"boundary"`
	ProviderStatus        string           `json:"provider_status"`
	PricingStatus         string           `json:"pricing_status"`
	ApprovalStatus        string           `json:"approval_status"`
}

var providerIdentity = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,127}$`)

// Prepares reviewable data only. No credentials are read and no provider is
// contacted. Provider identity is a requested identity, not a configured client.
func (m *Manager) PrepareLiveAdmission(ctx context.Context, id, provider, model, profile string) (LiveAdmissionProposal, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e := m.experiments[id]
	if e == nil || e.Research == nil || e.Research.Mode != LiveModel || e.Canceled || e.Archived || m.closed {
		return LiveAdmissionProposal{}, fmt.Errorf("live proposal unavailable")
	}
	if !providerIdentity.MatchString(provider) || !providerIdentity.MatchString(model) || (profile != "generation_only" && profile != "isolated_oracle") {
		return LiveAdmissionProposal{}, fmt.Errorf("bounded provider/model identity and execution profile required; no URLs or credentials")
	}
	if err := m.verifyParent(ctx, *e); err != nil {
		return LiveAdmissionProposal{}, err
	}
	p := LiveAdmissionProposal{ExperimentID: id, TaskID: e.Research.Task, Provider: provider, Model: model, Transport: e.Research.Transport, Baseline: e.Baseline.Fingerprint, Source: e.ParentSource.Fingerprint, Oracle: e.OracleDigest, Targets: append([]string(nil), e.TargetFiles...), Profile: profile, Budget: e.Research.Budget, Revision: e.Revision, ExpiresAt: time.Now().UTC().Add(5 * time.Minute), Boundary: controlledResearchBoundary{}.Assess(profile), ProviderStatus: "BLOCKED_NO_RUN_SPECIFIC_PROVIDER_GRANT", PricingStatus: "BLOCKED_NO_VERIFIED_PRICING_OR_PROVIDER_HARD_CAP", ApprovalStatus: "REVIEW_ONLY_NOT_A_GRANT"}
	p.Digest = capabilities.ExecutionDigest(p)
	m.liveProposals[id] = p
	return p, nil
}

// Host UI approval entry point validates the exact prepared payload and current
// source, but cannot issue an executable grant without installed trusted cost
// enforcement/provider/isolation adapters. It never opens a fallback provider.
func (m *Manager) ApproveLiveAdmission(ctx context.Context, id, digest string, revision uint64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, ok := m.liveProposals[id]
	e := m.experiments[id]
	if !ok || e == nil || e.Canceled || e.Archived || m.closed || time.Now().After(p.ExpiresAt) || p.Digest != digest || p.Revision != revision || e.Revision != revision {
		return fmt.Errorf("LIVE_GRANT_INVALID_EXPIRED_CANCELED_OR_STALE")
	}
	if p.Budget != e.Research.Budget || p.Source != e.ParentSource.Fingerprint || p.Baseline != e.Baseline.Fingerprint || p.Oracle != e.OracleDigest || capabilities.ExecutionDigest(p.Targets) != capabilities.ExecutionDigest(e.TargetFiles) {
		return fmt.Errorf("LIVE_GRANT_SCOPE_OR_BUDGET_CHANGED")
	}
	if err := m.verifyParent(ctx, *e); err != nil {
		return err
	}
	return fmt.Errorf("LIVE_MODEL_ADMISSION_BLOCKED: provider hard cost cap/pricing not verified; %s; zero provider requests", p.Boundary.Status)
}
