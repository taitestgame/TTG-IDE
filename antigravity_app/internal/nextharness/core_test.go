package nextharness

import (
	"context"
	"database/sql"
	"errors"
	_ "modernc.org/sqlite"
	"testing"
)

type functionModel func(context.Context, []Message, []Message) (Message, string, error)

func (m functionModel) Complete(c context.Context, h, d []Message) (Message, string, error) {
	return m(c, h, d)
}

type cancelHost struct {
	cancel context.CancelFunc
	calls  int
}

func (h *cancelHost) Definitions() []Message { return nil }
func (h *cancelHost) Execute(context.Context, string, Call) (string, error) {
	h.calls++
	h.cancel()
	return "receipt", nil
}
func TestCancelAfterExecutionPreservesResult(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	core, err := Open(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	host := cancelHost{cancel: cancel}
	model := functionModel(func(context.Context, []Message, []Message) (Message, string, error) {
		return Message(`{"role":"assistant","content":null,"reasoning_content":"context","tool_calls":[{"id":"a","type":"function","function":{"name":"read","arguments":"{}"}}]}`), "tool_calls", nil
	})
	if _, err = core.Turn(ctx, "s", "read", model, &host, 2); err != context.Canceled {
		t.Fatalf("cancel result %v", err)
	}
	var content string
	if err = db.QueryRow("select json_extract(payload,'$.content') from next_harness_events where seq=3").Scan(&content); err != nil || content != "receipt" {
		t.Fatalf("stored result %q %v", content, err)
	}
	if _, err = core.Turn(context.Background(), "s", "retry", model, &host, 2); err == nil || host.calls != 1 {
		t.Fatal("retried interrupted operation")
	}
}
func TestProviderFailureAllowsNextUserTurn(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	core, err := Open(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	host := new(cancelHost)
	unavailable := functionModel(func(context.Context, []Message, []Message) (Message, string, error) {
		return nil, "", context.DeadlineExceeded
	})
	if _, err = core.Turn(ctx, "s", "first", unavailable, host, 1); err == nil {
		t.Fatal("missing provider failure")
	}
	reply := functionModel(func(_ context.Context, messages, defs []Message) (Message, string, error) {
		if len(messages) != 3 {
			t.Fatalf("unexpected projected history %s", messages)
		}
		return Message(`{"role":"assistant","content":"ok"}`), "stop", nil
	})
	if _, err = core.Turn(ctx, "s", "continue", reply, host, 1); err != nil {
		t.Fatal(err)
	}
}
func TestLastRequestIsReservedForSynthesis(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	core, err := Open(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	host := cancelHost{cancel: func() {}}
	calls := 0
	model := functionModel(func(_ context.Context, h, d []Message) (Message, string, error) {
		calls++
		if calls == 2 && (len(d) != 0 || len(h) != 4) {
			t.Fatalf("final request has %d messages and %d tools", len(h), len(d))
		}
		return Message(`{"role":"assistant","tool_calls":[{"id":"one","type":"function","function":{"name":"read","arguments":"{}"}}]}`), "tool_calls", nil
	})
	if _, err = core.Turn(ctx, "s", "read", model, &host, 2); !errors.Is(err, ErrBudget) || host.calls != 1 || calls != 2 {
		t.Fatalf("budget: %v executes=%d calls=%d", err, host.calls, calls)
	}
}
