package agent

import (
	"context"
	"errors"
	"math/rand"
	"net/http"
	"sync/atomic"
	"time"
)

// One inference step shares this ceiling across provider adapters, schema
// repairs and route changes. The existing task and token limits still apply.
type providerStepKey struct{}
type providerStep struct{ count atomic.Int32 }

const maxStepAttempts = 4

var errProviderStepFull = errors.New("PROVIDER_RETRY_LIMIT: model step attempts exhausted")

func (s *providerStep) full() bool { return s != nil && s.count.Load() >= maxStepAttempts }
func providerBackoff(index int, base time.Duration) time.Duration {
	d := base << min(max(index, 0), 4)
	return d + time.Duration(rand.Int63n(int64(d/4)+1))
}
func roomForProviderRetry(ctx context.Context, delay time.Duration) bool {
	step, _ := ctx.Value(providerStepKey{}).(*providerStep)
	if step.full() || modelRequestGuardFromContext(ctx) != nil {
		return false
	}
	deadline, ok := ctx.Deadline()
	return ctx.Err() == nil && (!ok || time.Until(deadline)-time.Second > delay)
}

func responseBackoff(resp *http.Response, index int) (time.Duration, time.Duration) {
	base := 750 * time.Millisecond
	if resp == nil {
		return providerBackoff(index, base), 0
	}
	if resp.StatusCode == 502 || resp.StatusCode == 503 || resp.StatusCode == 504 {
		base = 3 * time.Second
	}
	server, _ := parseRateLimitDetails(nil, resp.Header.Get("Retry-After"))
	return max(server, providerBackoff(index, base)), server
}
