package agent

import (
	"context"
	"time"
)

type nativeApprovalTimeKey struct{}

func waitsForInteractiveClarification(ctx context.Context, tool string) bool {
	_, interactive := ctx.Value(nativeApprovalTimeKey{}).(*nativeApprovalTime)
	return tool == "ask_question" && interactive
}

// The Core runs model requests, approval, and tool execution sequentially.
// Only the operator prompt pauses the execution budget. The parent context
// remains cancellable and any caller-supplied deadline still applies.
type nativeApprovalTime struct {
	executionDeadline time.Time
}

func nativeExecutionDeadline(ctx context.Context) (time.Time, bool) {
	deadline, ok := ctx.Deadline()
	if budget, _ := ctx.Value(nativeApprovalTimeKey{}).(*nativeApprovalTime); budget != nil && (!ok || budget.executionDeadline.Before(deadline)) {
		return budget.executionDeadline, true
	}
	return deadline, ok
}

func limitNativeExecution(ctx context.Context) (context.Context, context.CancelFunc) {
	if budget, _ := ctx.Value(nativeApprovalTimeKey{}).(*nativeApprovalTime); budget != nil {
		return context.WithDeadline(ctx, budget.executionDeadline)
	}
	return ctx, func() {}
}

func waitForNativeApproval(ctx context.Context, ask func(context.Context) (bool, error)) (bool, error) {
	budget, _ := ctx.Value(nativeApprovalTimeKey{}).(*nativeApprovalTime)
	if budget == nil {
		return ask(ctx)
	}
	started := time.Now()
	if !started.Before(budget.executionDeadline) {
		return false, context.DeadlineExceeded
	}
	granted, err := ask(ctx)
	budget.executionDeadline = budget.executionDeadline.Add(time.Since(started))
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	return granted, err
}
