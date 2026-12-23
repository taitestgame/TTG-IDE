package agent

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestProviderStepPacing(t *testing.T) {
	d, _ := parseRateLimitDetails([]byte(`{"retry_after":1}`), "90")
	if d != 90*time.Second {
		t.Fatal(d)
	}
	l := &sharedProviderRateLimiter{buckets: make(map[string]*providerBucket)}
	scope := providerQuotaScope{BaseURL: "https://test.invalid/v1", Model: "test"}
	l.ObserveRateLimitScope(scope, d)
	buckets := l.bucketsForScope(scope)
	if len(buckets) == 0 || time.Until(buckets[0].cooldownUntil) < 89*time.Second {
		t.Fatal("server cooldown shortened")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if roomForProviderRetry(ctx, d) {
		t.Fatal("deadline ignored")
	}
	step := &providerStep{}
	step.count.Store(maxStepAttempts)
	ctx = context.WithValue(ctx, providerStepKey{}, step)
	_, _, err := doTrackedModelAttempt(ctx, DefaultAgentRuntimeConfig(), "mock", "test", &modelCallbacks{}, "", nil, 0, 0, func(context.Context) (*http.Request, error) { t.Fatal("unexpected dispatch"); return nil, nil })
	if !errors.Is(err, errProviderStepFull) {
		t.Fatal(err)
	}
	m := nativeSessionModel{cfg: DefaultAgentRuntimeConfig()}
	if delay, ok := m.phaseRetryDelay(context.Background(), &nativeProviderFailure{cause: &ProviderError{HTTPStatus: 503, RetryAfter: d}}, false); !ok || delay < d {
		t.Fatal(delay, ok)
	}
}
func TestProviderStepStreamIdle(t *testing.T) {
	ctx, cancel := context.WithCancelCause(context.Background())
	b := &modelDeadlineBody{ctx: ctx, cancel: cancel, limit: 50 * time.Millisecond, sse: true}
	b.arm("FIRST_DATA")
	b.meaningful()
	select {
	case <-ctx.Done():
		var timeout *providerPhaseTimeout
		if !errors.As(context.Cause(ctx), &timeout) || timeout.phase != "STREAM_IDLE" {
			t.Fatal(context.Cause(ctx))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("stale stream was not cancelled")
	}
}

func TestProviderStepRespectsLongServiceDelay(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Retry-After", "90")
		w.WriteHeader(503)
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cfg := DefaultAgentRuntimeConfig()
	cfg.BaseURL, cfg.Model, cfg.APIKey = srv.URL, "short-step", "fixture"
	_, err := callOpenAICompatible(ctx, t.Name(), cfg, []map[string]any{{"role": "user", "content": "fixture"}}, nil, modelCallbacks{})
	var failure *ProviderError
	if calls.Load() != 1 || !errors.As(err, &failure) || failure.HTTPStatus != 503 || failure.RetryAfter != 90*time.Second {
		t.Fatalf("calls=%d, err=%v", calls.Load(), err)
	}
}
