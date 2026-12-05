package agent

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestNativeApprovalPreservesExecutionTime(t *testing.T) {
	initial := time.Now().Add(200 * time.Millisecond)
	clock := &nativeApprovalTime{executionDeadline: initial}
	ctx := context.WithValue(context.Background(), nativeApprovalTimeKey{}, clock)
	granted, err := waitForNativeApproval(ctx, func(ctx context.Context) (bool, error) {
		if _, hasDeadline := ctx.Deadline(); hasDeadline {
			t.Fatal("the execution deadline must not limit the approval prompt")
		}
		time.Sleep(250 * time.Millisecond)
		return ctx.Err() == nil, ctx.Err()
	})
	if !granted || err != nil || time.Now().Before(initial) {
		t.Fatalf("approval failed after the original execution deadline: granted=%t err=%v", granted, err)
	}
	exec, finish := limitNativeExecution(ctx)
	defer finish()
	if d, _ := exec.Deadline(); d != clock.executionDeadline || exec.Err() != nil {
		t.Fatalf("execution time was not preserved: deadline=%v err=%v", d, exec.Err())
	}
}

func TestNativeApprovalRejectsExpiredOrCanceledGrant(t *testing.T) {
	for _, name := range []string{"parent deadline", "canceled"} {
		t.Run(name, func(t *testing.T) {
			parent, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
			defer cancel()
			clock := &nativeApprovalTime{executionDeadline: time.Now().Add(time.Second)}
			ctx := context.WithValue(parent, nativeApprovalTimeKey{}, clock)
			want := context.DeadlineExceeded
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

func TestNativeApprovalOnlyAcceptsItsOwnPrompt(t *testing.T) {
	t.Setenv("TTG_ASSISTANT_TEST", "")
	t.Setenv("TTG_LIVE_CANARY", "")
	h := &AgentRuntime{sessions: newSessionService()}
	var id string
	h.eventCallback = func(event AgentEvent) {
		if event.Type != "ask_question" {
			return
		}
		id, _ = event.Payload.(map[string]any)["approvalId"].(string)
		if id == "" || h.ResolveToolApproval("old-prompt", true) || !h.ResolveToolApproval(id, true) {
			t.Fatal("approval was not tied to the active prompt")
		}
	}
	ctx := context.WithValue(context.Background(), sessionIDContextKey{}, "vibe-test")
	answer, err := h.AskSingleChoiceQuestion(ctx, "Authorize command?", []string{"Approve", "Keep read-only"})
	if err != nil || answer != "Approve" || h.ResolveToolApproval(id, true) {
		t.Fatalf("unexpected approval answer %q, error %v", answer, err)
	}
}

func TestNativeApprovalRefreshesOnlyAnUngrantedScope(t *testing.T) {
	for _, explicit := range []bool{false, true} {
		h := &AgentRuntime{}
		workspace := t.TempDir()
		ctx := context.WithValue(context.Background(), nativeApprovalTimeKey{}, &nativeApprovalTime{executionDeadline: time.Now().Add(time.Second)})
		ceiling := ResolveHostCeilingScope("ask", false, nil, workspace)
		auth := ResolveTaskAuthorization(ctx, "ask", ceiling, false, false, nil, "", nil, workspace)
		auth.HasExplicitTaskGrant = explicit
		h.SetTaskAuthorizationHandler(func(context.Context, TaskAuthorizationRequest) (HostTaskGrant, bool, error) {
			auth.HostCeiling.ExpiresAt = time.Now().Add(-time.Second)
			auth.TrustedTaskScope.ExpiresAt = auth.HostCeiling.ExpiresAt
			return NewHostTaskGrant("test", []ActionCapability{CapCommandExec}, nil), true, nil
		})
		approved, _, err := newPermissionNegotiator().NegotiateCapabilities(ctx, h, &auth, TaskAuthorizationRequest{
			PermissionMode: "ask", WorkspaceRoot: workspace, RequestedCapabilities: []ActionCapability{CapCommandExec},
		})
		if approved == explicit || (err != nil) != explicit || (!explicit && !auth.TrustedTaskScope.HasCapability(CapCommandExec)) {
			t.Fatalf("explicit=%t: approved=%t, err=%v", explicit, approved, err)
		}
	}
}
