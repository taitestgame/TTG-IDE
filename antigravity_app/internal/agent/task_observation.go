package agent

import (
	"context"
	"fmt"
	"os"
	"time"
	"ttgide/internal/capabilities"
)

// Observation metadata travels with the existing execution context. No registry,
// scheduler, permission or durable state is added here.
func (h *AgentRuntime) observeTaskRun(ctx context.Context, sessionID string) (context.Context, func(*Plan, error)) {
	if !capabilities.TaskContractEnabled() {
		return ctx, nil
	}
	requestID := ResolveRequestID(ctx, sessionID)
	ctx = WithRequestID(ctx, requestID)
	link, provided := capabilities.TaskExecution(ctx)
	if !provided {
		root := h.GetConfig().WorkspaceRoot
		if pinned, ok := ctx.Value(cronRuntimeConfigContextKey{}).(AgentRuntimeConfig); ok {
			root = pinned.WorkspaceRoot
		}
		if root == "" && h.contextEngine != nil {
			root = h.contextEngine.GetWorkspaceRoot()
		}
		link = capabilities.TaskLink{Identity: capabilities.TaskIdentity{Source: "runtime", Namespace: capabilities.TaskNamespace(ctx, root), SessionID: sessionID, NativeID: requestID}, Parent: capabilities.TaskParent(ctx), CorrelationID: capabilities.TaskCorrelation(ctx, requestID)}
	}
	if link.AttemptID == "" {
		link.AttemptID = fmt.Sprintf("observed_run_%d", time.Now().UnixNano())
	}
	link = capabilities.StampTaskLink(link)
	link.WorkerID = fmt.Sprintf("process:%d/session:%s", os.Getpid(), sessionID)
	ctx = capabilities.WithTaskCorrelation(capabilities.WithTaskParent(capabilities.ClearTaskExecution(ctx), link.Identity), link.CorrelationID)
	h.emit("task_contract", sessionID, capabilities.ObserveTask(link, "runtime", "running", "", nil, false, nil))
	return ctx, func(plan *Plan, err error) {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		state := "completed"
		if err != nil {
			state = "failed"
		}
		answer := ""
		verified := false
		var receipts []capabilities.TaskReceipt
		var artifacts []string
		if plan != nil {
			answer = plan.Answer
			verified = plan.TaskCompleted && err == nil && !provided
			artifacts = plan.Artifacts
			for _, r := range BuildExecutionReceipts(plan.ToolCalls, h.capManager) {
				outcome := "FAILED"
				if r.Success {
					outcome = "SUCCEEDED"
				}
				receipts = append(receipts, capabilities.TaskReceipt{ID: r.CallID, Tool: r.CanonicalID, Outcome: outcome, Verified: r.Verified, Evidence: r.Evidence})
			}
		}
		view := capabilities.ObserveTask(link, "runtime", state, answer, err, verified, receipts, artifacts...)
		h.emit("task_contract", sessionID, view)
	}
}
