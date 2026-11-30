package main

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"ttgide/internal/causal"
	"ttgide/internal/impact"
)

func (a *App) livingCodebaseForGeneration(expectedGen uint64, expectedWorkspace string) (*impact.LivingIndex, error) {
	if expectedGen != 0 && a.currentWorkspaceGeneration() != expectedGen {
		return nil, fmt.Errorf("WORKSPACE_GENERATION_CHANGED")
	}
	activeWS := a.activeWorkspace()
	targetWS := strings.TrimSpace(expectedWorkspace)
	if targetWS != "" {
		targetWS = filepath.Clean(targetWS)
		if activeWS == "" || !sameWorkspace(targetWS, activeWS) {
			return nil, fmt.Errorf("WORKSPACE_MISMATCH")
		}
	} else {
		targetWS = activeWS
	}
	if targetWS == "" {
		return nil, fmt.Errorf("WORKSPACE_UNSET")
	}
	a.livingMu.Lock()
	defer a.livingMu.Unlock()
	if expectedGen != 0 && a.currentWorkspaceGeneration() != expectedGen {
		return nil, fmt.Errorf("WORKSPACE_GENERATION_CHANGED")
	}
	if a.livingIndex == nil || !sameWorkspace(a.livingIndex.Workspace(), targetWS) {
		idx, err := impact.NewLivingIndex(targetWS)
		if err != nil {
			return nil, err
		}
		a.livingIndex = idx
		a.causalEngine = nil
	}
	a.livingIndex.SetWorkspaceGeneration(a.currentWorkspaceGeneration())
	return a.livingIndex, nil
}

func (a *App) livingCodebase() (*impact.LivingIndex, error) {
	return a.livingCodebaseForGeneration(0, "")
}

func (a *App) causalDebuggerForGeneration(expectedGen uint64, expectedWorkspace string) (*causal.Engine, error) {
	idx, err := a.livingCodebaseForGeneration(expectedGen, expectedWorkspace)
	if err != nil {
		return nil, err
	}
	a.livingMu.Lock()
	defer a.livingMu.Unlock()
	if expectedGen != 0 && a.currentWorkspaceGeneration() != expectedGen {
		return nil, fmt.Errorf("WORKSPACE_GENERATION_CHANGED")
	}
	if a.causalEngine != nil {
		return a.causalEngine, nil
	}
	var store causal.Store
	if db, release, dbErr := a.databaseForGeneration(expectedGen, expectedWorkspace); dbErr == nil {
		if sqlStore, sErr := causal.NewSQLiteStore(db.Conn()); sErr == nil {
			store = sqlStore
		}
		release()
	}
	a.causalEngine = causal.NewEngine(idx, store)
	return a.causalEngine, nil
}

func (a *App) causalDebugger() (*causal.Engine, error) {
	return a.causalDebuggerForGeneration(0, "")
}

func (a *App) phase3dContext() context.Context {
	if a.ctx != nil {
		return a.ctx
	}
	return context.Background()
}

// IndexLivingCodebase incrementally indexes Go source in the active workspace.
// Dirty editor drafts are overlaid read-only and explicitly tagged DIRTY_DRAFT_OVERLAY.
func (a *App) IndexLivingCodebase(opID string, dirtyDrafts []impact.DirtyDraft) (impact.LivingIndexSummary, error) {
	a.impactWorkspaceMu.RLock()
	defer a.impactWorkspaceMu.RUnlock()
	idx, err := a.livingCodebase()
	if err != nil {
		return impact.LivingIndexSummary{}, err
	}
	return idx.Refresh(a.phase3dContext(), opID, dirtyDrafts)
}

// CheckLivingCodebaseStaleness checks whether on-disk Go sources have changed since the last Refresh.
func (a *App) CheckLivingCodebaseStaleness() (impact.StaleIndexReport, error) {
	a.impactWorkspaceMu.RLock()
	defer a.impactWorkspaceMu.RUnlock()
	idx, err := a.livingCodebase()
	if err != nil {
		return impact.StaleIndexReport{}, err
	}
	return idx.CheckStaleness(a.phase3dContext())
}

// CancelLivingCodebase cancels an active Living Codebase indexing operation.
func (a *App) CancelLivingCodebase(opID string) bool {
	a.livingMu.Lock()
	idx := a.livingIndex
	a.livingMu.Unlock()
	if idx == nil {
		return false
	}
	return idx.Cancel(opID)
}

// FindCodeSymbols searches indexed Go symbols (functions, methods, types, interfaces, tests).
func (a *App) FindCodeSymbols(query, kind string, limit int) (impact.SymbolSearchResult, error) {
	idx, err := a.livingCodebase()
	if err != nil {
		return impact.SymbolSearchResult{}, err
	}
	return idx.FindSymbol(a.phase3dContext(), query, kind, limit)
}

// GetCodeSymbolDetails returns references, callers/callees, bounded dependency graph,
// guaranteed vs heuristic impact, and candidate tests for a symbol.
func (a *App) GetCodeSymbolDetails(symbolID string, depth, limit int) (impact.SymbolDetailResult, error) {
	idx, err := a.livingCodebase()
	if err != nil {
		return impact.SymbolDetailResult{}, err
	}
	ctx := a.phase3dContext()
	refs, err := idx.FindReferences(ctx, symbolID)
	if err != nil {
		return impact.SymbolDetailResult{}, err
	}
	callers, err := idx.GetCallers(ctx, symbolID)
	if err != nil {
		return impact.SymbolDetailResult{}, err
	}
	graph, err := idx.GetDependencies(ctx, symbolID, depth, limit)
	if err != nil {
		return impact.SymbolDetailResult{}, err
	}
	affected, err := idx.GetAffectedSymbols(ctx, []string{symbolID}, depth)
	if err != nil {
		return impact.SymbolDetailResult{}, err
	}
	return impact.SymbolDetailResult{
		Metadata:      refs.Metadata,
		Symbol:        refs.Symbol,
		References:    refs,
		Callers:       callers,
		Graph:         graph,
		Affected:      affected,
		RelevantTests: affected.RelatedTests,
	}, nil
}

// ExplainCodeRelationship explains the provenance-backed path between two symbols.
func (a *App) ExplainCodeRelationship(sourceID, targetID string) (impact.RelationshipExplanation, error) {
	idx, err := a.livingCodebase()
	if err != nil {
		return impact.RelationshipExplanation{}, err
	}
	return idx.ExplainRelationship(a.phase3dContext(), sourceID, targetID)
}

// AnalyzeCausalFailure runs the read-only Causal Debugger pipeline on an observed failure.
func (a *App) AnalyzeCausalFailure(req causal.AnalysisRequest) (causal.Investigation, error) {
	a.impactWorkspaceMu.RLock()
	defer a.impactWorkspaceMu.RUnlock()
	eng, err := a.causalDebugger()
	if err != nil {
		return causal.Investigation{}, err
	}
	return eng.AnalyzeFailure(a.phase3dContext(), req)
}

// CancelCausalAnalysis cancels an in-flight causal debugging operation.
func (a *App) CancelCausalAnalysis(opID string) bool {
	a.livingMu.Lock()
	eng := a.causalEngine
	a.livingMu.Unlock()
	if eng == nil {
		return false
	}
	return eng.Cancel(opID)
}

// ListCausalInvestigations returns persisted investigations from SQLite.
func (a *App) ListCausalInvestigations() ([]causal.Investigation, error) {
	db, release, err := a.database()
	if err != nil {
		return nil, err
	}
	defer release()
	store, err := causal.NewSQLiteStore(db.Conn())
	if err != nil {
		return nil, err
	}
	return store.List()
}

// GetCausalInvestigation reloads a single persisted investigation with integrity check.
func (a *App) GetCausalInvestigation(id string) (causal.Investigation, error) {
	db, release, err := a.database()
	if err != nil {
		return causal.Investigation{}, err
	}
	defer release()
	store, err := causal.NewSQLiteStore(db.Conn())
	if err != nil {
		return causal.Investigation{}, err
	}
	return store.Get(id)
}

// ProposeCausalExperiment creates a review-only experiment proposal bound to source baseline & oracle.
func (a *App) ProposeCausalExperiment(investigationID, hypothesisID, pinnedOracle string) (causal.ExperimentProposal, error) {
	eng, err := a.causalDebugger()
	if err != nil {
		return causal.ExperimentProposal{}, err
	}
	inv, err := a.GetCausalInvestigation(investigationID)
	if err != nil {
		return causal.ExperimentProposal{}, err
	}
	prop, _, err := eng.ProposeExperiment(inv, hypothesisID, pinnedOracle)
	return prop, err
}

// EvaluateCausalExperiment evaluates a hypothesis against a completed controlled Experiment from Experiment Lab.
func (a *App) EvaluateCausalExperiment(investigationID, hypothesisID, experimentID, expectedFingerprint string) (causal.Investigation, error) {
	eng, err := a.causalDebugger()
	if err != nil {
		return causal.Investigation{}, err
	}
	inv, err := a.GetCausalInvestigation(investigationID)
	if err != nil {
		return causal.Investigation{}, err
	}
	exp, err := a.GetControlledExperiment(experimentID)
	if err != nil {
		return causal.Investigation{}, err
	}
	return eng.EvaluateWithExperiment(inv, hypothesisID, exp, expectedFingerprint)
}
