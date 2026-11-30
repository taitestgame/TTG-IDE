package main

import (
	"context"
	"fmt"
	"time"
	"ttgide/internal/agent"
	"ttgide/internal/capabilities"
	"ttgide/internal/experiments"
)

// Uses only the existing, already-loaded model settings. This projection never
// invokes GetAIModels, reads credential files, exposes keys or rotates accounts.
type configuredGenerationRoutes struct{ app *App }

func (a *App) snapshotConfiguredModels() []agent.MultiAIConfig {
	if a == nil {
		return nil
	}
	a.modelsMu.RLock()
	defer a.modelsMu.RUnlock()
	out := make([]agent.MultiAIConfig, len(a.configuredModels))
	copy(out, a.configuredModels)
	return out
}

func (s configuredGenerationRoutes) DescribeGenerationRoute(id string) (experiments.GenerationRouteInfo, error) {
	for _, model := range s.app.snapshotConfiguredModels() {
		if model.ID != id {
			continue
		}
		cfg := agent.AgentRuntimeConfig{BaseURL: model.BaseURL, Model: model.Model}
		if agent.ConfirmedGenerationModel(cfg, time.Now().UTC()) != nil {
			return experiments.GenerationRouteInfo{}, fmt.Errorf("configured model is not generation compatibility-confirmed")
		}
		limit := 4096
		if model.MaxOutputTokens > 0 && model.MaxOutputTokens < limit {
			limit = model.MaxOutputTokens
		}
		info := experiments.GenerationRouteInfo{ID: model.ID, Provider: "openai", Model: model.Model, Version: model.Model, Endpoint: model.BaseURL, MaxOutputTokens: limit, EvidenceKind: "REAL_PROVIDER"}
		// Public revision binds route and relevant non-secret settings. Credential
		// material remains confined to resolution after the exact grant check.
		info.Revision = capabilities.ExecutionDigest([]any{model.ID, model.BaseURL, model.Model, model.ProviderID, limit})
		return info, nil
	}
	return experiments.GenerationRouteInfo{}, fmt.Errorf("configured generation model unavailable; configure through existing model settings")
}
func (s configuredGenerationRoutes) ResolveGenerationRoute(ctx context.Context, id, revision string) (agent.AgentRuntimeConfig, error) {
	if err := ctx.Err(); err != nil {
		return agent.AgentRuntimeConfig{}, err
	}
	info, err := s.DescribeGenerationRoute(id)
	if err != nil || info.Revision != revision {
		return agent.AgentRuntimeConfig{}, fmt.Errorf("generation model configuration changed")
	}
	for _, model := range s.app.snapshotConfiguredModels() {
		if model.ID == id {
			if model.APIKey == "" {
				return agent.AgentRuntimeConfig{}, fmt.Errorf("selected configuration has no explicit API credential; no environment/pool fallback")
			}
			return agent.AgentRuntimeConfig{
				Model:                model.Model,
				ModelConfigID:        model.ID,
				ProviderID:           "openai",
				BaseURL:              model.BaseURL,
				APIKey:               model.APIKey,
				MaxOutputTokens:      info.MaxOutputTokens,
				LocalOnly:            model.LocalOnly,
				AllowedRedirectHosts: append([]string(nil), model.AllowedRedirectHosts...),
				QuotaGroup:           model.QuotaGroup,
				QuotaScopeMode:       model.QuotaScopeMode,
				ProxyURL:             "://disabled",
			}, nil
		}
	}
	return agent.AgentRuntimeConfig{}, fmt.Errorf("generation credential unavailable")
}
func (a *App) ListControlledGenerationRoutes() []experiments.GenerationRouteInfo {
	rows := []experiments.GenerationRouteInfo{}
	source := configuredGenerationRoutes{a}
	for _, model := range a.snapshotConfiguredModels() {
		if info, err := source.DescribeGenerationRoute(model.ID); err == nil {
			rows = append(rows, info)
		}
	}
	return rows
}
func (a *App) PrepareControlledProviderGeneration(id, routeID, policy string, maxSpendMicros int64) (experiments.LiveAdmissionProposal, error) {
	m, err := a.controlledExperiments()
	if err != nil {
		return experiments.LiveAdmissionProposal{}, err
	}
	return m.PrepareProviderGeneration(a.experimentContext(), id, routeID, policy, maxSpendMicros)
}
func (a *App) ApproveControlledProviderGeneration(id, digest string, revision uint64, ack string) error {
	m, err := a.controlledExperiments()
	if err != nil {
		return err
	}
	return m.ApproveProviderGeneration(a.experimentContext(), id, digest, revision, ack)
}
