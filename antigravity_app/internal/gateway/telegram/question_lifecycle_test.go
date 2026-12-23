package telegram

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestQuestionCleanupKeepsNewerQuestion(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	first := make(chan struct{})
	second := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch calls.Add(1) {
		case 1:
			close(first)
			select {
			case <-release:
			case <-ctx.Done():
				return
			}
		case 2:
			close(second)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"ok":true,"result":{"message_id":1}}`)
	}))
	defer server.Close()
	g := &Gateway{client: NewClient(server.URL, "fixture", ""), pendingQuestions: map[int64]*pendingQuestion{}}
	ask := func(label string) chan string {
		result := make(chan string, 1)
		go func() {
			s, err := g.AskQuestion(ctx, 41, label, []string{"allow", "deny"}, false)
			if err != nil {
				s = err.Error()
			}
			result <- s
		}()
		return result
	}
	wait := func(ch chan struct{}) {
		select {
		case <-ch:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	a := ask("first")
	wait(first)
	if g.answerPendingQuestion(ctx, 42, "1") || !g.answerPendingQuestion(ctx, 41, " 1 ") {
		t.Fatal("response routed to wrong chat")
	}
	b := ask("next")
	wait(second)
	close(release)
	if x := <-a; x != "allow" {
		t.Fatal(x)
	}
	if !g.answerPendingQuestion(ctx, 41, "2") {
		t.Fatal("stale cleanup removed next question")
	}
	if x := <-b; x != "deny" {
		t.Fatal(x)
	}
	if g.answerPendingQuestion(ctx, 41, "1") {
		t.Fatal("stale answer accepted")
	}
	stopped, stop := context.WithCancel(ctx)
	stop()
	if _, err := g.AskQuestion(stopped, 41, "canceled", nil, true); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if g.answerPendingQuestion(ctx, 41, "late") {
		t.Fatal("canceled question remained pending")
	}
}
