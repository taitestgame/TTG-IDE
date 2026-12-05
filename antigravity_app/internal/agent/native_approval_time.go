package agent

import (
	"context"
	"errors"
	"time"
)

const nativeApprovalWait = 5 * time.Minute

var errNativeApprovalTimeout = errors.New("Đã hết thời gian chờ cấp quyền. Lệnh chưa chạy. Hãy gửi lại yêu cầu để cấp quyền cho lượt mới")

type nativeApprovalTimeKey struct{}

// The Core runs model requests, approval, and tool execution sequentially.
// Only the operator prompt pauses the execution budget. The parent context
// retains cancellation and a hard deadline for the whole turn.
type nativeApprovalTime struct {
	executionDeadline time.Time
	waitRemaining     time.Duration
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
	if budget.waitRemaining <= 0 {
		return false, errNativeApprovalTimeout
	}
	waitCtx, cancel := context.WithTimeoutCause(ctx, budget.waitRemaining, errNativeApprovalTimeout)
	defer cancel()
	granted, err := ask(waitCtx)
	elapsed := min(time.Since(started), budget.waitRemaining)
	budget.waitRemaining -= elapsed
	budget.executionDeadline = budget.executionDeadline.Add(elapsed)
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	if waitCtx.Err() != nil {
		return false, context.Cause(waitCtx)
	}
	if deadline, ok := waitCtx.Deadline(); ok && !time.Now().Before(deadline) {
		return false, errNativeApprovalTimeout
	}
	return granted, err
}
