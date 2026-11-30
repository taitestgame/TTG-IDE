package agent

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestSharedProviderRateLimiter_ConcurrencyCooldownAndCancellation(t *testing.T) {
	lim := &sharedProviderRateLimiter{buckets: map[string]*providerBucket{}}
	// Configure tight limits via env for deterministic local test
	t.Setenv("TTG_PROVIDER_RPM", "60")
	t.Setenv("TTG_PROVIDER_CONCURRENCY", "2")

	baseURL := "https://example.provider.test/v1"
	model := "gemini-test"

	// 1. Bounded concurrency: 4 callers share maxConcurrent=2 without deadlock
	var inFlight, maxObserved int32
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rel, err := lim.Acquire(context.Background(), baseURL, model)
			if err != nil {
				t.Errorf("Acquire failed: %v", err)
				return
			}
			cur := atomic.AddInt32(&inFlight, 1)
			for {
				prev := atomic.LoadInt32(&maxObserved)
				if cur <= prev || atomic.CompareAndSwapInt32(&maxObserved, prev, cur) {
					break
				}
			}
			time.Sleep(40 * time.Millisecond)
			atomic.AddInt32(&inFlight, -1)
			rel()
		}()
	}
	wg.Wait()
	if maxObserved > 2 {
		t.Fatalf("expected maxConcurrent <= 2, observed %d", maxObserved)
	}

	// 2. ObserveRateLimit enforces shared backoff and respects ctx cancellation
	lim.ObserveRateLimit(baseURL, model, 500*time.Millisecond)
	cancelCtx, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
	defer cancel()
	if _, err := lim.Acquire(cancelCtx, baseURL, model); err == nil {
		t.Fatalf("expected Acquire to honor ctx deadline while in shared cooldown")
	}

	// 3. Loopback servers are never throttled
	relLocal, err := lim.Acquire(context.Background(), "http://127.0.0.1:9999/v1", model)
	if err != nil {
		t.Fatalf("loopback Acquire failed: %v", err)
	}
	relLocal()
}
