package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Seconds are explicit in the persisted configuration; zero selects defaults.
type RuntimeTimeoutPolicy struct {
	ResearchNoProgressBatches int `json:"researchNoProgressBatches,omitempty"`
	SynthesisReserveSeconds   int `json:"synthesisReserveSeconds,omitempty"`
	HeaderSeconds             int `json:"headerSeconds,omitempty"`
	FirstDataSeconds          int `json:"firstDataSeconds,omitempty"`
	RequestSeconds            int `json:"requestSeconds,omitempty"`
	TaskSeconds               int `json:"taskSeconds,omitempty"`
	ReadToolSeconds           int `json:"readToolSeconds,omitempty"`
	WriteToolSeconds          int `json:"writeToolSeconds,omitempty"`
	ExternalToolSeconds       int `json:"externalToolSeconds,omitempty"`
}

func timeoutSeconds(value, fallback int) time.Duration {
	if value <= 0 {
		value = fallback
	}
	return time.Duration(value) * time.Second
}

type providerPhaseTimeout struct {
	phase    string
	duration time.Duration
}

func (e *providerPhaseTimeout) Error() string {
	return fmt.Sprintf("PROVIDER_%s_TIMEOUT: no completed provider phase within %s; request stopped, completion not verified", e.phase, e.duration)
}
func (e *providerPhaseTimeout) Unwrap() error { return context.DeadlineExceeded }
func isProviderPhaseTimeout(err error) bool   { var e *providerPhaseTimeout; return errors.As(err, &e) }

type runtimeTimeoutPolicyKey struct{}

// A separate first-data watchdog is needed: SSE comments are not model data.
// Cancelling the HTTP request unblocks reads; no goroutine executes tools later.
type modelDeadlineTransport struct {
	base   http.RoundTripper
	policy RuntimeTimeoutPolicy
}

func (t modelDeadlineTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	ctx, cancel := context.WithCancelCause(req.Context())
	headerLimit := timeoutSeconds(t.policy.HeaderSeconds, 45)
	headerTimer := time.AfterFunc(headerLimit, func() { cancel(&providerPhaseTimeout{"HEADERS", headerLimit}) })
	resp, err := t.base.RoundTrip(req.Clone(ctx))
	headerTimer.Stop()
	if err != nil {
		cause := context.Cause(ctx)
		cancel(nil)
		if cause != nil {
			return nil, cause
		}
		return nil, err
	}
	if cause := context.Cause(ctx); cause != nil {
		resp.Body.Close()
		cancel(nil)
		return nil, cause
	}
	// HTTP errors retain their actual status/body classification.
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		limit := timeoutSeconds(t.policy.FirstDataSeconds, 45)
		body := &modelDeadlineBody{ReadCloser: resp.Body, ctx: ctx, cancel: cancel, sse: strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "text/event-stream")}
		body.timer = time.AfterFunc(limit, func() { cancel(&providerPhaseTimeout{"FIRST_DATA", limit}) })
		resp.Body = body
	} else {
		resp.Body = &modelDeadlineBody{ReadCloser: resp.Body, ctx: ctx, cancel: cancel}
	}
	return resp, nil
}

type modelDeadlineBody struct {
	io.ReadCloser
	ctx     context.Context
	cancel  context.CancelCauseFunc
	timer   *time.Timer
	sse     bool
	pending []byte
	once    sync.Once
}

func (b *modelDeadlineBody) meaningful() {
	b.once.Do(func() {
		if b.timer != nil {
			b.timer.Stop()
		}
	})
}
func (b *modelDeadlineBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if n > 0 {
		if !b.sse {
			if len(bytes.TrimSpace(p[:n])) > 0 {
				b.meaningful()
			}
		} else {
			for _, c := range p[:n] {
				if c == '\n' {
					line := bytes.TrimSpace(b.pending)
					if bytes.HasPrefix(line, []byte("data:")) {
						data := bytes.TrimSpace(line[5:])
						if bytes.Equal(data, []byte("[DONE]")) || (len(data) > 2 && json.Valid(data)) {
							b.meaningful()
						}
					}
					b.pending = b.pending[:0]
				} else if len(b.pending) < 1<<20 {
					b.pending = append(b.pending, c)
				}
			}
		}
	}
	if cause := context.Cause(b.ctx); cause != nil {
		return n, cause
	}
	return n, err
}
func (b *modelDeadlineBody) Close() error { b.meaningful(); b.cancel(nil); return b.ReadCloser.Close() }

func toolTimeout(policy RuntimeTimeoutPolicy, tc ToolCall) time.Duration {
	if isInspectionToolCall(tc) {
		return timeoutSeconds(policy.ReadToolSeconds, 30)
	}
	if tc.Name == "write_file" || tc.Name == "edit_file" || tc.Name == "file_ops" || tc.Name == "move_file" || tc.Name == "delete_file" {
		return timeoutSeconds(policy.WriteToolSeconds, 60)
	}
	return timeoutSeconds(policy.ExternalToolSeconds, 120)
}
