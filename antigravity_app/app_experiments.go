package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"github.com/wailsapp/wails/v2/pkg/runtime"
	"os"
	"path/filepath"
	"strings"
	"time"
	"ttgide/internal/agent"
	"ttgide/internal/capabilities"
	"ttgide/internal/experiments"
)

type controlledExperimentLab struct {
	workspace string
	manager   *experiments.Manager
}

func experimentStateRootForWorkspace(baseRoot, workspace string) string {
	ws := strings.TrimSpace(workspace)
	if ws == "" {
		return baseRoot
	}
	norm := strings.ToLower(filepath.Clean(ws))
	sum := sha256.Sum256([]byte(norm))
	// Compact namespace (\w\<12-hex>) stays well within Windows MAX_PATH for nested git worktree refs.
	return filepath.Join(baseRoot, "w", hex.EncodeToString(sum[:6]))
}

func (a *App) controlledExperimentsForGeneration(expectedGen uint64, expectedWorkspace string) (*experiments.Manager, error) {
	if expectedGen != 0 && a.currentWorkspaceGeneration() != expectedGen {
		return nil, fmt.Errorf("workspace generation changed; experiment manager unavailable")
	}
	activeWS := strings.TrimSpace(a.activeWorkspace())
	if activeWS != "" {
		activeWS = filepath.Clean(activeWS)
	}
	if strings.TrimSpace(expectedWorkspace) != "" && (activeWS == "" || !sameWorkspace(expectedWorkspace, activeWS)) {
		return nil, fmt.Errorf("workspace changed; experiment manager unavailable")
	}

	a.experimentMu.Lock()
	if a.ideQuitting.Load() {
		a.experimentMu.Unlock()
		return nil, fmt.Errorf("application is shutting down")
	}
	var stale *experiments.Manager
	if a.experimentLab != nil {
		if (activeWS == "" && a.experimentLab.workspace == "") || sameWorkspace(a.experimentLab.workspace, activeWS) {
			mgr := a.experimentLab.manager
			a.experimentMu.Unlock()
			return mgr, nil
		}
		stale = a.experimentLab.manager
		a.experimentLab = nil
	}
	a.experimentMu.Unlock()

	if stale != nil {
		closeCtx, cancelClose := context.WithTimeout(context.Background(), 5*time.Second)
		_ = stale.Close(closeCtx)
		cancelClose()
	}

	a.experimentMu.Lock()
	defer a.experimentMu.Unlock()
	if a.ideQuitting.Load() {
		return nil, fmt.Errorf("application is shutting down")
	}
	if expectedGen != 0 && a.currentWorkspaceGeneration() != expectedGen {
		return nil, fmt.Errorf("workspace generation changed; experiment manager unavailable")
	}
	if a.experimentLab != nil && ((activeWS == "" && a.experimentLab.workspace == "") || sameWorkspace(a.experimentLab.workspace, activeWS)) {
		return a.experimentLab.manager, nil
	}
	baseRoot := os.Getenv("TTG_EXPERIMENT_STATE_ROOT")
	if baseRoot == "" {
		cache, err := os.UserCacheDir()
		if err != nil {
			return nil, err
		}
		baseRoot = filepath.Join(cache, "TaitestgameIDE", "controlled-experiments")
	}
	root := experimentStateRootForWorkspace(baseRoot, activeWS)
	ctx, cancel := context.WithTimeout(a.experimentContext(), 30*time.Second)
	defer cancel()
	m, err := experiments.NewManager(ctx, root, func(event capabilities.TaskContractV1) {
		if a.ctx != nil {
			runtime.EventsEmit(a.ctx, "experiment:task", event)
		}
	}, func(ctx context.Context, rt *agent.AgentRuntime, id, system, goal string, cfg agent.AgentRuntimeConfig) (*agent.Plan, error) {
		return a.nativeSession(ctx, expectedGen, activeWS, rt, id, system, goal, "", nil, cfg)
	})
	if err != nil {
		return nil, err
	}
	a.experimentLab = &controlledExperimentLab{workspace: activeWS, manager: m}
	m.SetGenerationRouteSource(configuredGenerationRoutes{a})
	return m, nil
}

// These explicit desktop bindings accept preset IDs only, never caller argv,
// source paths, credentials or an arbitrary project snapshot. No model tools.
func (a *App) controlledExperiments() (*experiments.Manager, error) {
	return a.controlledExperimentsForGeneration(0, "")
}
func (a *App) experimentContext() context.Context {
	base := context.Background()
	if a.ctx != nil {
		base = a.ctx
	}
	if a.usageAcc != nil {
		base = agent.WithUsageAccumulator(base, a.usageAcc)
	}
	return base
}
func (a *App) closeControlledExperiments(ctx context.Context) {
	a.clearWorkspaceResearchOracle("")
	a.experimentMu.Lock()
	lab := a.experimentLab
	a.experimentLab = nil
	a.experimentMu.Unlock()
	if lab != nil && lab.manager != nil {
		_ = lab.manager.Close(ctx)
	}
}
func (a *App) CreateControlledExperiment(kind, hypothesis string) (experiments.Experiment, error) {
	switch kind {
	case "bugfix", "performance", "no_winner", "cancellation":
	default:
		return experiments.Experiment{}, fmt.Errorf("use bounded research creation for research tasks")
	}
	m, err := a.controlledExperiments()
	if err != nil {
		return experiments.Experiment{}, err
	}
	ctx, cancel := context.WithTimeout(a.experimentContext(), 60*time.Second)
	defer cancel()
	return m.CreateExperiment(ctx, kind, hypothesis)
}
func (a *App) PrepareControlledExperiment(id string) (experiments.Experiment, error) {
	m, err := a.controlledExperiments()
	if err != nil {
		return experiments.Experiment{}, err
	}
	ctx, cancel := context.WithTimeout(a.experimentContext(), 60*time.Second)
	defer cancel()
	return m.PrepareVariants(ctx, id)
}
func (a *App) RunControlledExperiment(id string) (experiments.Experiment, error) {
	m, err := a.controlledExperiments()
	if err != nil {
		return experiments.Experiment{}, err
	}
	ctx, cancel := context.WithTimeout(a.experimentContext(), 10*time.Minute)
	defer cancel()
	current, getErr := m.GetExperiment(id)
	if getErr != nil {
		return current, getErr
	}
	if current.Research != nil {
		return m.RunResearch(ctx, id)
	}
	return m.RunAll(ctx, id)
}

// Only bounded owned fixtures are supported. LIVE_MODEL records a BLOCKED
// result before any provider request; desktop callers cannot supply endpoints.
func (a *App) CreateControlledResearch(task, objective, mode, transport string, maxRequests, maxRepairs, wallSeconds int) (experiments.Experiment, error) {
	m, err := a.controlledExperiments()
	if err != nil {
		return experiments.Experiment{}, err
	}
	ctx, cancel := context.WithTimeout(a.experimentContext(), time.Minute)
	defer cancel()
	budget := experiments.DefaultResearchBudget()
	budget.MaxModelRequests = maxRequests
	budget.MaxRepairs = maxRepairs
	budget.WallSeconds = wallSeconds
	return m.CreateResearch(ctx, task, objective, mode, transport, budget)
}
func (a *App) GetControlledExperiment(id string) (experiments.Experiment, error) {
	m, err := a.controlledExperiments()
	if err != nil {
		return experiments.Experiment{}, err
	}
	return m.GetExperiment(id)
}
func (a *App) ListControlledExperiments() ([]experiments.Experiment, error) {
	m, err := a.controlledExperiments()
	if err != nil {
		return nil, err
	}
	if len(m.LoadErrors()) > 0 {
		return m.ListExperiments(), fmt.Errorf("one or more experiment records failed integrity checks; no automatic replay")
	}
	return m.ListExperiments(), nil
}
func (a *App) CompareControlledExperiment(id string) (experiments.Experiment, error) {
	m, err := a.controlledExperiments()
	if err != nil {
		return experiments.Experiment{}, err
	}
	return m.CompareExperiment(a.experimentContext(), id)
}
func (a *App) CancelControlledExperiment(id string) error {
	m, err := a.controlledExperiments()
	if err != nil {
		return err
	}
	return m.CancelExperiment(id)
}
func (a *App) ReviewControlledExperiment(id, note string) error {
	m, err := a.controlledExperiments()
	if err != nil {
		return err
	}
	return m.ReviewExperiment(id, note)
}
func (a *App) ArchiveControlledExperiment(id string) error {
	m, err := a.controlledExperiments()
	if err != nil {
		return err
	}
	return m.ArchiveExperiment(id)
}
func (a *App) ReadControlledExperimentEvidence(id, trial string) (string, error) {
	m, err := a.controlledExperiments()
	if err != nil {
		return "", err
	}
	return m.ReadEvidence(id, trial)
}

// Live admission UI is review-only until provider hard caps and an isolated worker
// are verified. Neither binding accepts a key, endpoint, arbitrary argv or source.
func (a *App) PrepareControlledLiveAdmission(id, provider, model, profile string) (experiments.LiveAdmissionProposal, error) {
	m, err := a.controlledExperiments()
	if err != nil {
		return experiments.LiveAdmissionProposal{}, err
	}
	return m.PrepareLiveAdmission(a.experimentContext(), id, provider, model, profile)
}
func (a *App) ApproveControlledLiveAdmission(id, digest string, revision uint64) error {
	m, err := a.controlledExperiments()
	if err != nil {
		return err
	}
	return m.ApproveLiveAdmission(a.experimentContext(), id, digest, revision)
}
func (a *App) ListResearchCorpus() []experiments.CorpusTask { return experiments.ResearchCorpus() }

func (a *App) PrepareControlledGenerationAdmission(id string) (experiments.LiveAdmissionProposal, error) {
	m, err := a.controlledExperiments()
	if err != nil {
		return experiments.LiveAdmissionProposal{}, err
	}
	return m.PrepareGenerationAdmission(a.experimentContext(), id)
}
func (a *App) ApproveControlledGenerationAdmission(id, digest string, revision uint64) error {
	m, err := a.controlledExperiments()
	if err != nil {
		return err
	}
	return m.ApproveGenerationAdmission(a.experimentContext(), id, digest, revision)
}
func (a *App) RunControlledGeneration(id string) (experiments.Experiment, error) {
	m, err := a.controlledExperiments()
	if err != nil {
		return experiments.Experiment{}, err
	}
	return m.RunGeneration(a.experimentContext(), id)
}
func (a *App) ReadControlledGenerationEvidence(id string) (string, error) {
	m, err := a.controlledExperiments()
	if err != nil {
		return "", err
	}
	return m.ReadGenerationEvidence(id)
}
func (a *App) ResearchWorkerAssessment() experiments.ResearchWorkerAssessment {
	return experiments.ResearchWorkerStatus()
}
