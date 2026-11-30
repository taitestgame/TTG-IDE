package main

import (
	"context"
	"fmt"
	"regexp"
	"sync"
	"time"
	fsTools "ttgide/internal/capabilities/tools/fs"
	"ttgide/internal/impact"
)

type impactLabState struct {
	mu       sync.Mutex
	id       string
	cancel   context.CancelFunc
	last     *impact.Result
	storedAt time.Time
}

func (a *App) impactStore() *impactLabState {
	a.impactMu.Lock()
	defer a.impactMu.Unlock()
	if a.impactLab == nil {
		a.impactLab = &impactLabState{}
	}
	return a.impactLab
}
func (a *App) cancelImpactLab() {
	a.impactMu.Lock()
	s := a.impactLab
	a.impactMu.Unlock()
	if s != nil {
		s.mu.Lock()
		if s.cancel != nil {
			s.cancel()
		}
		s.last = nil
		s.mu.Unlock()
	}
}

var impactRequestID = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,80}$`)

func (s *impactLabState) begin(parent context.Context, id string) (context.Context, func(), error) {
	if !impactRequestID.MatchString(id) {
		return nil, nil, fmt.Errorf("invalid impact request id")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cancel != nil {
		return nil, nil, fmt.Errorf("IMPACT_BUSY: cancel/wait for current operation")
	}
	ctx, cancel := context.WithCancel(parent)
	s.id, s.cancel = id, cancel
	return ctx, func() { cancel(); s.mu.Lock(); s.id = ""; s.cancel = nil; s.mu.Unlock() }, nil
}
func (a *App) CancelCodeImpact(id string) bool {
	s := a.impactStore()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.id != id || s.cancel == nil {
		return false
	}
	s.cancel()
	return true
}
func (a *App) AnalyzeCodeImpact(req impact.Request) (impact.Result, error) {
	a.impactWorkspaceMu.RLock()
	defer a.impactWorkspaceMu.RUnlock()
	parent := a.ctx
	if parent == nil {
		parent = context.Background()
	}
	s := a.impactStore()
	ctx, end, err := s.begin(parent, req.ID)
	if err != nil {
		return impact.Result{}, err
	}
	defer end()
	path, err := fsTools.ResolvePath(a.workspaceRoot, req.File)
	if err != nil {
		return impact.Result{}, err
	}
	req.EditorDirty = req.EditorDirty || a.editorStore().DirtyForAnalysis(path)
	r, err := impact.Analyze(ctx, a.workspaceRoot, req)
	if err == nil && ctx.Err() == nil {
		s.mu.Lock()
		s.last = &r
		s.storedAt = time.Now()
		s.mu.Unlock()
	}
	return r, err
}
func (a *App) RunCodeImpactTests(req impact.RunRequest) (impact.RunResult, error) {
	a.impactWorkspaceMu.RLock()
	defer a.impactWorkspaceMu.RUnlock()
	parent := a.ctx
	if parent == nil {
		parent = context.Background()
	}
	s := a.impactStore()
	ctx, end, err := s.begin(parent, req.ID)
	if err != nil {
		return impact.RunResult{}, err
	}
	defer end()
	s.mu.Lock()
	last := s.last
	age := time.Since(s.storedAt)
	s.mu.Unlock()
	if last == nil || age > 5*time.Minute {
		return impact.RunResult{}, fmt.Errorf("ANALYSIS_EXPIRED: analyze again")
	}
	if a.capManager == nil {
		return impact.RunResult{}, fmt.Errorf("BLOCKED: native terminal capability unavailable")
	}
	return impact.RunSelected(ctx, a.capManager, *last, req)
}
