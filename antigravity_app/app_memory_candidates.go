package main

import (
	"context"
	"fmt"
	"time"
	"ttgide/internal/agent"
	tfContext "ttgide/internal/context"
)

// Explicit local review bindings, never registered as agent/model tools.
func (a *App) ListMemoryCandidates() ([]tfContext.MemoryCandidate, error) {
	return a.memManager.MemoryCandidates()
}
func (a *App) ReviewMemoryCandidate(id, expectedHash, decision string) (tfContext.MemoryCandidate, error) {
	grant, err := a.memManager.AuthorizeLocalMemoryReview(id, expectedHash, decision)
	if err != nil {
		return tfContext.MemoryCandidate{}, err
	}
	return a.memManager.ReviewMemoryCandidate(id, expectedHash, decision, grant)
}
func (a *App) CorrectMemoryCandidate(id, expectedHash, content string) (tfContext.MemoryCandidate, error) {
	grant, err := a.memManager.AuthorizeLocalMemoryReview(id, expectedHash, "correct")
	if err != nil {
		return tfContext.MemoryCandidate{}, err
	}
	return a.memManager.CorrectMemoryCandidate(id, expectedHash, content, grant)
}

// AuthorizeSessionMemoryCorrection mints a local MemoryReviewGrant for an existing candidate
// and binds an unforgeable, single-use SessionCorrectionGrant onto ctx tied strictly to
// session, workspace, candidate identity, expected hash, base revision, and allowed action.
func (a *App) AuthorizeSessionMemoryCorrection(ctx context.Context, sessionID, candidateID, expectedHash string) (context.Context, error) {
	if _, err := a.memManager.AuthorizeLocalMemoryReview(candidateID, expectedHash, "approve"); err != nil {
		return ctx, err
	}
	var baseRev int64
	var targetRT *agent.AgentRuntime
	if isAssistantSession(sessionID) {
		a.assistantMu.Lock()
		svc := a.assistantSvc
		a.assistantMu.Unlock()
		if svc != nil {
			svc.mu.Lock()
			targetRT = svc.runtime
			svc.mu.Unlock()
		}
	}
	if targetRT == nil {
		targetRT = a.currentAgentRuntime()
	}
	if targetRT != nil {
		if cs := targetRT.GetSessionCompactionState(sessionID); cs != nil {
			baseRev = cs.Revision
		}
	}
	grant, err := agent.NewSessionCorrectionGrant(sessionID, a.activeWorkspace(), candidateID, expectedHash, baseRev, "correct", 5*time.Minute)
	if err != nil {
		return ctx, err
	}
	return agent.WithAuthorizedSessionCorrectionGrant(ctx, grant), nil
}

// CorrectMemoryCandidateForSession applies a user-reviewed correction via MemoryReviewGrant
// and propagates the supersession into the active session's CompactionState via CAS.
// Persistence errors are NEVER silently ignored so durable memory and session compaction cannot diverge.
func (a *App) CorrectMemoryCandidateForSession(sessionID, id, expectedHash, content string) (tfContext.MemoryCandidate, error) {
	all, err := a.memManager.MemoryCandidates()
	if err != nil {
		return tfContext.MemoryCandidate{}, fmt.Errorf("READ_MEMORY_CANDIDATES_FAILED: %w", err)
	}
	oldContent := ""
	for _, c := range all {
		if c.ID == id {
			oldContent = c.Content
			break
		}
	}
	updated, err := a.CorrectMemoryCandidate(id, expectedHash, content)
	if err != nil {
		return updated, err
	}
	var targetRT *agent.AgentRuntime
	if isAssistantSession(sessionID) {
		a.assistantMu.Lock()
		svc := a.assistantSvc
		a.assistantMu.Unlock()
		if svc != nil {
			svc.mu.Lock()
			targetRT = svc.runtime
			svc.mu.Unlock()
		}
	}
	if targetRT == nil {
		targetRT = a.currentAgentRuntime()
	}
	if targetRT != nil && sessionID != "" && oldContent != "" {
		if syncErr := targetRT.SupersedeSessionCompactionFact(sessionID, oldContent, content); syncErr != nil {
			return updated, fmt.Errorf("SESSION_COMPACTION_SYNC_FAILED: %w", syncErr)
		}
	}
	return updated, nil
}
