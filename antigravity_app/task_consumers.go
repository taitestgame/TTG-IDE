package main

import (
	"ttgide/internal/agent"
	"ttgide/internal/capabilities"
)

func (a *App) notifyTerminalParent(session, message string) {
	a.reviewApplyMu.Lock()
	runtime := a.agentRuntime
	a.reviewApplyMu.Unlock()
	curGen := a.currentWorkspaceGeneration()

	if isAssistantSession(session) {
		a.assistantMu.Lock()
		service := a.assistantSvc
		a.assistantMu.Unlock()
		if service == nil {
			return
		}
		service.mu.Lock()
		runtime = service.runtime
		closed := service.closed
		svcGen := service.ownerGen
		service.mu.Unlock()
		if closed || (svcGen != 0 && svcGen != curGen) {
			return
		}
	}
	if runtime != nil {
		runtime.SteerSession(session, message)
	}
}

func (a *App) acceptTaskObservation(evt agent.AgentEvent) bool {
	if !capabilities.TaskContractEnabled() {
		return true
	}
	var view capabilities.TaskContractV1
	found := false
	if v, ok := evt.Payload.(capabilities.TaskContractV1); ok {
		view, found = v, true
	}
	if payload, ok := evt.Payload.(map[string]any); ok {
		if v, ok := payload["task_contract"].(capabilities.TaskContractV1); ok {
			view, found = v, true
		}
	}
	if !found {
		return evt.Type != "task_contract"
	}
	activeWS := a.activeWorkspace()
	if activeWS != "" && !sameWorkspace(view.WorkspaceID, activeWS) {
		return evt.Type != "task_contract"
	}
	accepted := a.taskObservations.Accept(view)
	return evt.Type != "task_contract" || accepted
}

func (a *App) TaskObservationSnapshot() []capabilities.TaskContractV1 {
	if !capabilities.TaskContractEnabled() {
		return nil
	}
	activeWS := a.activeWorkspace()
	all := a.taskObservations.Snapshot()
	views := make([]capabilities.TaskContractV1, 0, len(all))
	for _, v := range all {
		if activeWS == "" || sameWorkspace(v.WorkspaceID, activeWS) {
			views = append(views, v)
		}
	}
	return views
}
