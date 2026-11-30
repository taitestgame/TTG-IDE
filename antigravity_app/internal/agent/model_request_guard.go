package agent

import (
	"context"
	"net/http"
	"net/http/httptrace"
	"sync"
	"sync/atomic"
)

// ModelRequestGuard allows host-controlled subsystems (such as controlled research)
// to authorize or reject an outgoing model HTTP request before bytes leave the host.
type ModelRequestGuard interface {
	BeforeModelHTTP(context.Context, *http.Request) error
}

type modelHTTPResponseObserver interface {
	ObserveModelHTTP(context.Context, *http.Response, error)
}

type modelRequestGuardKey struct{}
type modelDispatchStateKey struct{}

// modelAttemptDispatchState tracks physical wire dispatch state and per-hop limiter leases
// across all HTTP hops of a single application attempt:
// - dispatched: true ONLY once a live outbound network socket is obtained (or an upstream HTTP response arrives),
//   after BeforeModelHTTP, validateLocalOnlyEndpoint, and pre-dial IP policy checks succeed.
// - dialAttempted: true once net.Dialer initiates a TCP connection attempt.
// - hops: count of physical network hops that obtained a wire connection / upstream response.
// - admittedHops: count of physical HTTP hops admitted by sharedProviderRateLimiter.
// - redirectCount: count of HTTP redirects processed by CheckRedirect.
// - lastHTTPStatus / lastRespID: upstream response metadata from the latest completed hop (e.g. 307 before redirect block).
type modelAttemptDispatchState struct {
	dispatched     atomic.Bool
	dialAttempted  atomic.Bool
	hops           atomic.Int32
	admittedHops   atomic.Int32
	redirectCount  atomic.Int32
	lastHTTPStatus atomic.Int32
	lastRespID     atomic.Value

	leaseMu     sync.Mutex
	activeLease *providerLimiterLease
	hopAdmit    func(ctx context.Context, nextReq *http.Request, via []*http.Request) error
}

func (s *modelAttemptDispatchState) setInitialLease(l *providerLimiterLease) {
	if s == nil {
		return
	}
	s.leaseMu.Lock()
	s.activeLease = l
	s.leaseMu.Unlock()
	if l != nil {
		s.admittedHops.Store(1)
	}
}

func (s *modelAttemptDispatchState) attachNextHopLease(l *providerLimiterLease) {
	if s == nil {
		return
	}
	s.leaseMu.Lock()
	s.activeLease = l
	s.leaseMu.Unlock()
	if l != nil {
		s.admittedHops.Add(1)
	}
}

func (s *modelAttemptDispatchState) releaseActiveLease(actualTokens int64, countTokens bool) bool {
	if s == nil {
		return false
	}
	s.leaseMu.Lock()
	l := s.activeLease
	s.activeLease = nil
	s.leaseMu.Unlock()
	if l == nil {
		return false
	}
	l.Release(actualTokens, countTokens)
	return true
}

func (s *modelAttemptDispatchState) admittedHopsCount() int {
	if s == nil {
		return 0
	}
	return int(s.admittedHops.Load())
}

func (s *modelAttemptDispatchState) physicalHopsCount() int {
	if s == nil {
		return 0
	}
	return int(s.hops.Load())
}

func (s *modelAttemptDispatchState) lastResponseID() string {
	if s == nil {
		return ""
	}
	v, _ := s.lastRespID.Load().(string)
	return v
}

func withModelAttemptDispatchState(ctx context.Context) (context.Context, *modelAttemptDispatchState) {
	st := &modelAttemptDispatchState{}
	return context.WithValue(ctx, modelDispatchStateKey{}, st), st
}

func modelAttemptDispatchStateFromContext(ctx context.Context) *modelAttemptDispatchState {
	if ctx == nil {
		return nil
	}
	st, _ := ctx.Value(modelDispatchStateKey{}).(*modelAttemptDispatchState)
	return st
}

func hostOwnsModelEvidence(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	guard, ok := ctx.Value(modelRequestGuardKey{}).(ModelRequestGuard)
	return ok && guard != nil
}

func WithModelRequestGuard(ctx context.Context, guard ModelRequestGuard) context.Context {
	return context.WithValue(ctx, modelRequestGuardKey{}, guard)
}

func modelRequestGuardFromContext(ctx context.Context) ModelRequestGuard {
	if ctx == nil {
		return nil
	}
	guard, _ := ctx.Value(modelRequestGuardKey{}).(ModelRequestGuard)
	return guard
}

type wireDispatchTrackingTransport struct {
	base http.RoundTripper
}

func (t wireDispatchTrackingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	base := t.base
	if base == nil {
		base = http.DefaultTransport
	}
	st := modelAttemptDispatchStateFromContext(r.Context())
	req := r
	var hopCounted atomic.Bool
	if st != nil {
		trace := &httptrace.ClientTrace{
			ConnectStart: func(_, _ string) {
				st.dialAttempted.Store(true)
			},
			GotConn: func(_ httptrace.GotConnInfo) {
				st.dispatched.Store(true)
				if hopCounted.CompareAndSwap(false, true) {
					st.hops.Add(1)
				}
			},
		}
		req = r.WithContext(httptrace.WithClientTrace(r.Context(), trace))
	}
	resp, err := base.RoundTrip(req)
	if st != nil && resp != nil {
		st.dispatched.Store(true)
		if hopCounted.CompareAndSwap(false, true) {
			st.hops.Add(1)
		}
		st.lastHTTPStatus.Store(int32(resp.StatusCode))
		if id := extractProviderResponseID(resp); id != "" {
			st.lastRespID.Store(id)
		}
	}
	return resp, err
}

type guardedModelTransport struct {
	guard ModelRequestGuard
	base  http.RoundTripper
}

func (t guardedModelTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if err := t.guard.BeforeModelHTTP(r.Context(), r); err != nil {
		return nil, err
	}
	response, err := t.base.RoundTrip(r)
	if observer, ok := t.guard.(modelHTTPResponseObserver); ok {
		observer.ObserveModelHTTP(r.Context(), response, err)
	}
	return response, err
}

func guardModelTransport(ctx context.Context, base http.RoundTripper) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	guard := modelRequestGuardFromContext(ctx)
	if guard == nil {
		return base
	}
	return guardedModelTransport{guard: guard, base: base}
}
