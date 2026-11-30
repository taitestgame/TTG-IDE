package agent

import (
	"context"
	"errors"
)

// ExecutionOutcome distinguishes a handled response from verified goal success.
// Legacy success/completed fields keep their response-lifetime semantics.
func ExecutionOutcome(plan *Plan, err error) map[string]any {
	status := "NOT_STARTED"
	if plan != nil && len(plan.ToolCalls) > 0 {
		status = "RETURNED_UNVERIFIED"
	}
	verified := err == nil && plan != nil && plan.TaskCompleted
	if verified {
		status = "VERIFIED"
	}
	if err != nil {
		status = "FAILED"
		if errors.Is(err, context.Canceled) {
			status = "CANCELED"
		}
	}
	return map[string]any{"response_handled": err == nil && plan != nil, "execution_status": status, "goal_verified": verified}
}
