package terminal

import (
	"context"
	"fmt"
	"time"
	"ttgide/internal/capabilities"
)

func CronObservationLink(ctx context.Context, job CronSchedule) capabilities.TaskLink {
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
func (s *CronScheduler) SetObservationHandler(handler func(capabilities.TaskContractV1)) {
	s.mu.Lock()
	s.observe = handler
	s.mu.Unlock()
}
func (s *CronScheduler) observeCronCompletion(ctx context.Context, job CronSchedule, runErr, persistErr error) {
	if !capabilities.TaskContractEnabled() {
		return
	}
	s.mu.Lock()
	handler := s.observe
	s.mu.Unlock()
	if handler == nil {
		return
	}
	link, ok := capabilities.TaskExecution(ctx)
	if !ok {
		link = CronObservationLink(ctx, job)
	}
	state := "persisted_success"
	verified := persistErr == nil && runErr == nil
	err := runErr
	if runErr != nil {
		state = "failed"
	}
	if persistErr != nil {
		state = "returned"
		err = fmt.Errorf("UNKNOWN_OUTCOME: scheduler lease outcome was not durably persisted: %w", persistErr)
	}
	outcome := "COMMITTED"
	if persistErr != nil {
		outcome = "UNKNOWN_OUTCOME"
	}
	receipt := capabilities.TaskReceipt{ID: link.Identity.NativeID, Tool: "cron_scheduler", Outcome: outcome, Verified: persistErr == nil}
	if process := capabilities.ToolEvidenceFromContext(ctx).Process; process != nil && process.Done && process.ExitCode != nil {
		exit := *process.ExitCode
		receipt.Evidence = []capabilities.EvidenceRecord{{Kind: capabilities.EvidenceProcess, VerifierID: "cron/managed-process", Identity: capabilities.OperationExecutionMeta{TaskID: link.Identity.Key(), RequestID: link.CorrelationID, OperationID: link.OperationID, AttemptID: link.AttemptID, Origin: "cron_script"}, ExitCode: &exit}}
	}
	handler(capabilities.ObserveTask(link, "cron", state, "", err, verified, []capabilities.TaskReceipt{receipt}))
}
