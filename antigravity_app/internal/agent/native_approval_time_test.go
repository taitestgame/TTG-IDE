package agent

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestNativeApprovalPreservesExecutionTime(t *testing.T) {
	initial := time.Now().Add(200 * time.Millisecond)
	clock := &nativeApprovalTime{executionDeadline: initial, waitRemaining: 2 * time.Second}
	ctx := context.WithValue(context.Background(), nativeApprovalTimeKey{}, clock)
	granted, err := waitForNativeApproval(ctx, func(ctx context.Context) (bool, error) {
		time.Sleep(250 * time.Millisecond)
		return ctx.Err() == nil, ctx.Err()
	})
	if !granted || err != nil || time.Now().Before(initial) {
		t.Fatalf("approval failed after the original execution deadline: granted=%t err=%v", granted, err)
	}
	exec, finish := limitNativeExecution(ctx)
	defer finish()
	if d, _ := exec.Deadline(); d != clock.executionDeadline || exec.Err() != nil || clock.waitRemaining >= 2*time.Second {
		t.Fatalf("execution time or approval allowance was not accounted for: deadline=%v err=%v remaining=%v", d, exec.Err(), clock.waitRemaining)
	}
}

func TestNativeApprovalRejectsExpiredOrCanceledGrant(t *testing.T) {
	for _, name := range []string{"expired", "canceled"} {
		t.Run(name, func(t *testing.T) {
			parent, cancel := context.WithCancel(context.Background())
			defer cancel()
			clock := &nativeApprovalTime{executionDeadline: time.Now().Add(time.Second), waitRemaining: 20 * time.Millisecond}
			ctx := context.WithValue(parent, nativeApprovalTimeKey{}, clock)
			want := errNativeApprovalTimeout
			if name == "canceled" {
				want = context.Canceled
			}
			granted, err := waitForNativeApproval(ctx, func(ctx context.Context) (bool, error) {
				if name == "canceled" {
					cancel()
				}
				<-ctx.Done()
				return true, nil
			})
			if granted || !errors.Is(err, want) {
				t.Fatalf("granted=%t err=%v, want denial with %v", granted, err, want)
			}
		})
	}
}
