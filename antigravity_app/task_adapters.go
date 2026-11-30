package main

import (
	"context"
	"time"
	"ttgide/internal/agent"
	"ttgide/internal/capabilities"
	termTool "ttgide/internal/capabilities/tools/terminal"
)

// Adapter around the existing scheduler callback, not a new scheduling path.
// The scheduler persists its lease outcome after this callback returns, so a nil
// worker error is VERIFYING, never a durable SUCCEEDED claim.
func (a *App) runCronSchedule(ctx context.Context, job termTool.CronSchedule) (runErr error) {
	if ctx == nil {
		return a.runCronScheduleLegacy(ctx, job)
	}
	if !capabilities.TaskContractEnabled() {
		return a.runCronScheduleLegacy(ctx, job)
	}
	link, provided := capabilities.TaskExecution(ctx)
	if !provided {
		link = capabilities.StampTaskLink(cronTaskLink(ctx, job))
	}
	emit := func(state string, err error) {
		view := capabilities.ObserveTask(link, "cron", state, "", err, false, nil)
		a.handleAgentEvent(agent.AgentEvent{Type: "task_contract", WorkspaceRoot: job.WorkspacePath, SessionID: job.SessionID, Payload: view})
	}
	emit("running", nil)
	defer func() {
		err := runErr
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		emit("returned", err)
	}()
	ctx = capabilities.WithTaskExecution(capabilities.WithTaskParent(ctx, link.Identity), link)
	return a.runCronScheduleLegacy(ctx, job)
}

func cronTaskLink(ctx context.Context, job termTool.CronSchedule) capabilities.TaskLink {
	slot := job.OccurrenceAt
	if slot.IsZero() {
		slot = job.NextRun
	}
	id := ""
	if job.ID != "" && !slot.IsZero() {
		id = job.ID + "@" + slot.UTC().Format(time.RFC3339Nano)
	}
	link := capabilities.TaskLink{Identity: capabilities.TaskIdentity{Source: "cron", Namespace: job.WorkspacePath, SessionID: job.SessionID, NativeID: id}, Parent: capabilities.TaskParent(ctx), CorrelationID: id, ResultRef: "session:" + job.SessionID}
	if job.LeaseToken != "" {
		link.AttemptID = "lease_" + capabilities.TaskDigest(job.LeaseToken)
	}
	return link
}
