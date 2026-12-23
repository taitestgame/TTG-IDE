package nextharness

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	_ "modernc.org/sqlite"
)

type functionModel func(context.Context, []Message, []Message) (Message, string, error)

func TestPublishKeepsRegistryAuthorization(t *testing.T) {
	authorized := false
	registry, _ := Activate(t.Context(), func(context.Context, string, Call) error {
		if !authorized {
			return errors.New("denied")
		}
		return nil
	}, nil)
	tool := Tool{
		Definition: Message(`{"type":"function","function":{"name":"custom_example"}}`),
		Run:        func(context.Context, string, Call) (string, error) { return "ran", nil },
	}
	if !registry.Publish(tool) || registry.Publish(tool) {
		t.Fatal("expected a new tool without replacing the existing handler")
	}
	var call Call
	call.Function.Name = "custom_example"
	if _, err := registry.Execute(t.Context(), "test", call); err == nil {
		t.Fatal("dynamic tool bypassed the authorization gate")
	}
	authorized = true
	if out, err := registry.Execute(t.Context(), "test", call); err != nil || out != "ran" {
		t.Fatalf("dynamic tool returned %q, %v", out, err)
	}
	if err := registry.Close(); err != nil || registry.Publish(tool) {
		t.Fatal("closed registry still accepts tools")
	}
}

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
	reply := functionModel(func(_ context.Context, history, _ []Message) (Message, string, error) {
		if len(history) != 5 || !strings.Contains(string(history[3]), `"content":"receipt"`) {
			t.Fatalf("missing complete tool result in %s", history)
		}
		return Message(`{"role":"assistant","content":"ok"}`), "stop", nil
	})
	if _, err = core.Turn(context.Background(), "s", "what happened?", reply, &host, 1); err != nil || host.calls != 1 {
		t.Fatalf("could not continue after cancellation, calls=%d err=%v", host.calls, err)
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

type failingBatchHost struct {
	calls []string
}

func (h *failingBatchHost) Definitions() []Message { return nil }
func (h *failingBatchHost) Execute(_ context.Context, _ string, call Call) (string, error) {
	h.calls = append(h.calls, call.ID)
	if call.ID == "uncertain" {
		return "", errors.New("missing operation receipt")
	}
	return "verified read", nil
}

func TestIncompleteBatchDoesNotPoisonConversation(t *testing.T) {
	const batch = `{"role":"assistant","tool_calls":[{"id":"read","type":"function","function":{"name":"read","arguments":"{}"}},{"id":"uncertain","type":"function","function":{"name":"write","arguments":"{}"}},{"id":"next","type":"function","function":{"name":"write","arguments":"{}"}}]}`
	for _, priorVersion := range []bool{false, true} {
		name := "host failure"
		if priorVersion {
			name = "legacy incomplete history"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			database := filepath.Join(t.TempDir(), "session.db")
			open := func() (*sql.DB, *Core) {
				t.Helper()
				db, err := sql.Open("sqlite", database)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { db.Close() })
				core, err := Open(ctx, db)
				if err != nil {
					t.Fatal(err)
				}
				return db, core
			}
			db, core := open()
			host := new(failingBatchHost)
			calls := functionModel(func(context.Context, []Message, []Message) (Message, string, error) {
				return Message(batch), "tool_calls", nil
			})
			if _, err := core.Turn(ctx, "s", "first request", calls, host, 2); err == nil || strings.Join(host.calls, ",") != "read,uncertain" {
				t.Fatalf("failed batch should stop immediately, calls=%v err=%v", host.calls, err)
			}
			core.Checkpoint.ResumeSeq = 3
			if _, err := core.Turn(ctx, "s", "", calls, host, 2); err == nil || strings.Join(host.calls, ",") != "read,uncertain" {
				t.Fatalf("interruption made a partial batch resumable, calls=%v err=%v", host.calls, err)
			}
			if priorVersion {
				if _, err := db.Exec(`DELETE FROM next_harness_events WHERE session='s' AND kind='interrupted'`); err != nil {
					t.Fatal(err)
				}
				core.Checkpoint.ResumeSeq = 3
				if _, err := core.Turn(ctx, "s", "", calls, host, 2); err == nil || strings.Join(host.calls, ",") != "read,uncertain" {
					t.Fatalf("partial batch became a resumable checkpoint, calls=%v err=%v", host.calls, err)
				}
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			db, core = open()
			reply := functionModel(func(_ context.Context, messages, _ []Message) (Message, string, error) {
				if len(messages) != 7 {
					t.Fatalf("unexpected recovered history %s", messages)
				}
				if !strings.Contains(string(messages[3]), `"tool_call_id":"read"`) ||
					!strings.Contains(string(messages[3]), "verified read") ||
					!strings.Contains(string(messages[4]), `"tool_call_id":"uncertain"`) ||
					!strings.Contains(string(messages[4]), "unconfirmed") ||
					!strings.Contains(string(messages[5]), `"tool_call_id":"next"`) ||
					!strings.Contains(string(messages[5]), "unconfirmed") ||
					!strings.Contains(string(messages[6]), "what happened?") {
					t.Fatalf("invalid recovered history %s", messages)
				}
				return Message(`{"role":"assistant","content":"The result is unconfirmed."}`), "stop", nil
			})
			if answer, err := core.Turn(ctx, "s", "what happened?", reply, host, 1); err != nil || answer != "The result is unconfirmed." {
				t.Fatalf("follow-up = %q, %v", answer, err)
			}
			var result string
			if err := db.QueryRow(`SELECT json_extract(payload,'$.content') FROM next_harness_events WHERE session='s' AND seq=3`).Scan(&result); err != nil || result != "verified read" {
				t.Fatalf("previous tool evidence changed: %q, %v", result, err)
			}
		})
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
	if _, err = core.Turn(ctx, "s", "read", model, &host, 2); !errors.Is(err, ErrFinalToolCall) || host.calls != 1 || calls != 2 {
		t.Fatalf("budget: %v executes=%d calls=%d", err, host.calls, calls)
	}
	core.Checkpoint.ResumeSeq = 3
	providerErr := errors.New("provider unavailable on resume")
	badResume := functionModel(func(context.Context, []Message, []Message) (Message, string, error) {
		return nil, "", providerErr
	})
	for range 2 {
		if _, err := core.Turn(ctx, "s", "", badResume, &host, 1); !errors.Is(err, providerErr) {
			t.Fatalf("resume must reach the provider without re-executing tools: %v", err)
		}
	}
	reply := functionModel(func(_ context.Context, history, _ []Message) (Message, string, error) {
		if len(history) != 4 || !strings.Contains(string(history[3]), `"content":"receipt"`) {
			t.Fatalf("verified tool batch missing from resume: %s", history)
		}
		return Message(`{"role":"assistant","content":"verified result"}`), "stop", nil
	})
	if answer, err := core.Turn(ctx, "s", "", reply, &host, 1); err != nil || host.calls != 1 || answer != "verified result" {
		t.Fatalf("resume after interrupted final: %q err=%v executes=%d", answer, err, host.calls)
	}
}
