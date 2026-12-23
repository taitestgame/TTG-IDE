package agent

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
	"ttgide/internal/agent/billing"
)

// ErrProviderDailyQuotaExhausted signals that the upstream provider reported daily
// quota exhaustion (RPD). Callers must halt, rotate to an independent project, or checkpoint instead of spinning.
var ErrProviderDailyQuotaExhausted = errors.New("PROVIDER_DAILY_QUOTA_EXHAUSTED")

const (
	QuotaPolicyExplicitGroup       = "EXPLICIT_QUOTA_GROUP"
	QuotaPolicyConservativeUnknown = "CONSERVATIVE_SHARED_HOST_UNKNOWN_ACCOUNT"

	// Canonical QuotaScopeMode values supported by sharedProviderRateLimiter:
	// 1. QuotaScopeModelScoped (default): per-(host, group_or_conservative, model) bucket.
	// 2. QuotaScopeAccountProject: per-(host, account_project:<group>, *) bucket shared across all models
	//    inside an explicit cloud project/account (falling back to conservative host-wide when QuotaGroup is empty).
	// 3. QuotaScopeSharedGroup: cross-endpoint shared pool bucket ("shared_group|<group>|*") shared across
	//    all endpoints/hosts and models carrying the same explicit QuotaGroup (falling back to conservative host-wide when empty).
	// 4. QuotaScopeProviderWide: single host-wide bucket ("<host>|provider_wide|*") across all groups and models on that host.
	// 5. QuotaScopeHierarchical: two-level atomic acquisition of parent ("<host>|<group_or_conservative>|*")
	//    AND child ("<host>|<group_or_conservative>|<model>") buckets.
	QuotaScopeModelScoped    = "model_scoped"
	QuotaScopeAccountProject = "account_project"
	QuotaScopeSharedGroup    = "shared_group"
	QuotaScopeProviderWide   = "provider_wide"
	QuotaScopeHierarchical   = "hierarchical"
)

// sharedProviderRateLimiter coordinates RPM, TPM (both completed and in-flight reserved),
// RPD, bounded concurrency, stream-lifetime slot holding, and Retry-After cooldowns
// across Assistant, IDE Coding Agent, Subagents, Research Lab, Vision, Probes, Media, and Background Review.
// Loopback/local test servers are never throttled unless TTG_RATE_LIMIT_LOCALHOST=1 is set.
type sharedProviderRateLimiter struct {
	mu      sync.Mutex
	buckets map[string]*providerBucket
}

type tokenSample struct {
	at     time.Time
	tokens int64
}

// providerQuotaScope identifies the quota domain without assuming distinct API keys have independent quotas.
// When QuotaGroup is empty (unknown account/project), requests against the same provider host conservatively
// share the host's quota scope rather than guessing project IDs from API key prefixes or hashes.
type providerQuotaScope struct {
	BaseURL        string
	ProviderID     string
	QuotaGroup     string
	QuotaScopeMode string
	Model          string
}

type providerBucket struct {
	mu                       sync.Mutex
	rpm                      int
	tpm                      int64
	rpd                      int
	maxConcurrent            int
	inFlight                 int
	inFlightTokens           int64
	requestTimes             []time.Time
	tokenSamples             []tokenSample
	dailyDay                 string
	dailyCount               int
	cooldownUntil            time.Time
	dailyQuotaExhaustedUntil time.Time
	dailyQuotaReason         string
	notifyCh                 chan struct{}
}

// providerLimiterLease tracks one acquired physical HTTP attempt slot (and optional hierarchical group-wide parent bucket)
// and its in-flight TPM reservation. Release is guaranteed idempotent via sync.Once across body close, cancel, and error paths.
type providerLimiterLease struct {
	buckets       []*providerBucket
	reserveTokens int64
	once          sync.Once
}

func (l *providerLimiterLease) Release(actualTokens int64, countTokens bool) {
	if l == nil {
		return
	}
	l.once.Do(func() {
		for _, b := range l.buckets {
			if b == nil {
				continue
			}
			b.mu.Lock()
			if b.inFlight > 0 {
				b.inFlight--
			}
			b.inFlightTokens -= l.reserveTokens
			if b.inFlightTokens < 0 {
				b.inFlightTokens = 0
			}
			if countTokens && actualTokens > 0 {
				now := time.Now()
				cutoff := now.Add(-60 * time.Second)
				keptTok := b.tokenSamples[:0]
				for _, s := range b.tokenSamples {
					if s.at.After(cutoff) {
						keptTok = append(keptTok, s)
					}
				}
				b.tokenSamples = append(keptTok, tokenSample{at: now, tokens: actualTokens})
			}
			close(b.notifyCh)
			b.notifyCh = make(chan struct{})
			b.mu.Unlock()
		}
	})
}

var globalProviderLimiter = &sharedProviderRateLimiter{
	buckets: map[string]*providerBucket{},
}

func normalizeQuotaGroupScope(explicitGroup string) (groupKey string, policy string) {
	if g := strings.ToLower(strings.TrimSpace(explicitGroup)); g != "" {
		return "group:" + g, QuotaPolicyExplicitGroup
	}
	return "conservative_shared_host", QuotaPolicyConservativeUnknown
}

// NormalizeQuotaScopeMode validates and resolves the canonical QuotaScopeMode.
// Returns ("", false) when an unrecognized non-empty mode string is configured so
// callers never silently alias distinct or misspelled mode names.
func NormalizeQuotaScopeMode(mode string) (string, bool) {
	if strings.TrimSpace(os.Getenv("TTG_PROVIDER_ACCOUNT_WIDE_QUOTA")) == "1" && strings.TrimSpace(mode) == "" {
		return QuotaScopeProviderWide, true
	}
	clean := strings.ToLower(strings.TrimSpace(mode))
	switch clean {
	case "", QuotaScopeModelScoped:
		return QuotaScopeModelScoped, true
	case QuotaScopeAccountProject:
		return QuotaScopeAccountProject, true
	case QuotaScopeSharedGroup:
		return QuotaScopeSharedGroup, true
	case QuotaScopeProviderWide:
		return QuotaScopeProviderWide, true
	case QuotaScopeHierarchical:
		return QuotaScopeHierarchical, true
	default:
		return "", false
	}
}

func quotaScopeFromConfig(cfg AgentRuntimeConfig) providerQuotaScope {
	return providerQuotaScope{
		BaseURL:        cfg.BaseURL,
		ProviderID:     cfg.ProviderID,
		QuotaGroup:     cfg.QuotaGroup,
		QuotaScopeMode: cfg.QuotaScopeMode,
		Model:          cfg.Model,
	}
}

func resolveQuotaBucketKeys(host, explicitGroup, rawMode, rawModel string) (keys []string, canonicalMode string, policy string, valid bool) {
	canonicalMode, valid = NormalizeQuotaScopeMode(rawMode)
	if !valid {
		_, p := normalizeQuotaGroupScope(explicitGroup)
		return nil, "", p, false
	}
	groupKey, policy := normalizeQuotaGroupScope(explicitGroup)
	cleanGroup := strings.ToLower(strings.TrimSpace(explicitGroup))
	model := strings.ToLower(strings.TrimSpace(rawModel))
	if model == "" {
		model = "*"
	}

	switch canonicalMode {
	case QuotaScopeProviderWide:
		// 1. provider_wide: single host-wide quota ceiling across ALL groups and ALL models on this host.
		return []string{host + "|provider_wide|*"}, canonicalMode, policy, true

	case QuotaScopeAccountProject:
		// 2. account_project: cloud project/account ceiling shared across all models inside an explicit project;
		//    falls back conservatively to shared host-wide when project identity (QuotaGroup) is unknown.
		if cleanGroup != "" {
			return []string{host + "|account_project:" + cleanGroup + "|*"}, canonicalMode, QuotaPolicyExplicitGroup, true
		}
		return []string{host + "|conservative_shared_host|*"}, canonicalMode, QuotaPolicyConservativeUnknown, true

	case QuotaScopeSharedGroup:
		// 3. shared_group: cross-endpoint/multi-region shared pool ceiling keyed by explicit group across hosts & models;
		//    falls back conservatively to shared host-wide when QuotaGroup is empty.
		if cleanGroup != "" {
			return []string{"shared_group|" + cleanGroup + "|*"}, canonicalMode, QuotaPolicyExplicitGroup, true
		}
		return []string{host + "|conservative_shared_host|*"}, canonicalMode, QuotaPolicyConservativeUnknown, true

	case QuotaScopeHierarchical:
		// 4. hierarchical: atomic two-level enforcement of BOTH parent group-wide ceiling AND child per-model ceiling.
		parentWideKey := host + "|" + groupKey + "|*"
		if model == "*" {
			return []string{parentWideKey}, canonicalMode, policy, true
		}
		childModelKey := host + "|" + groupKey + "|" + model
		return []string{parentWideKey, childModelKey}, canonicalMode, policy, true

	default:
		// 5. model_scoped (default): per-(host, group_or_conservative, model) bucket.
		if model == "*" {
			return []string{host + "|" + groupKey + "|*"}, QuotaScopeModelScoped, policy, true
		}
		return []string{host + "|" + groupKey + "|" + model}, QuotaScopeModelScoped, policy, true
	}
}

// DescribeQuotaScopeBuckets returns the full ordered list of resolved bucket keys, canonical mode,
// and account/group policy ("EXPLICIT_QUOTA_GROUP" vs "CONSERVATIVE_SHARED_HOST_UNKNOWN_ACCOUNT").
func DescribeQuotaScopeBuckets(cfg AgentRuntimeConfig) (bucketKeys []string, canonicalMode string, policy string, err error) {
	scope := quotaScopeFromConfig(cfg)
	_, policy = normalizeQuotaGroupScope(scope.QuotaGroup)
	u, parseErr := url.Parse(strings.TrimSpace(scope.BaseURL))
	if parseErr != nil || u.Hostname() == "" {
		canonicalMode, ok := NormalizeQuotaScopeMode(scope.QuotaScopeMode)
		if !ok {
			return nil, "", policy, fmt.Errorf("INVALID_QUOTA_SCOPE_MODE: unsupported quota scope mode %q", scope.QuotaScopeMode)
		}
		return nil, canonicalMode, policy, nil
	}
	host := strings.ToLower(u.Hostname())
	keys, canon, pol, ok := resolveQuotaBucketKeys(host, scope.QuotaGroup, scope.QuotaScopeMode, scope.Model)
	if !ok {
		return nil, "", pol, fmt.Errorf("INVALID_QUOTA_SCOPE_MODE: unsupported quota scope mode %q", scope.QuotaScopeMode)
	}
	return keys, canon, pol, nil
}

// DescribeQuotaScope returns the resolved primary bucket key and resolution policy
// ("EXPLICIT_QUOTA_GROUP" vs "CONSERVATIVE_SHARED_HOST_UNKNOWN_ACCOUNT") for audit/inspection.
func DescribeQuotaScope(cfg AgentRuntimeConfig) (bucketKey string, policy string) {
	keys, _, pol, err := DescribeQuotaScopeBuckets(cfg)
	if err != nil || len(keys) == 0 {
		return "", pol
	}
	return keys[len(keys)-1], pol
}

func providerBucketKeysFromScope(scope providerQuotaScope) ([]string, bool) {
	u, err := url.Parse(strings.TrimSpace(scope.BaseURL))
	if err != nil || u.Hostname() == "" {
		return nil, false
	}
	host := strings.ToLower(u.Hostname())
	if (host == "127.0.0.1" || host == "localhost" || host == "::1") && os.Getenv("TTG_RATE_LIMIT_LOCALHOST") != "1" {
		return nil, false
	}
	keys, _, _, ok := resolveQuotaBucketKeys(host, scope.QuotaGroup, scope.QuotaScopeMode, scope.Model)
	if !ok || len(keys) == 0 {
		return nil, false
	}
	return keys, true
}

func providerBucketKeyFromScope(scope providerQuotaScope) (string, bool) {
	keys, ok := providerBucketKeysFromScope(scope)
	if !ok || len(keys) == 0 {
		return "", false
	}
	return keys[len(keys)-1], true
}

func providerBucketKey(baseURL, model string) (string, bool) {
	return providerBucketKeyFromScope(providerQuotaScope{BaseURL: baseURL, Model: model})
}

// QuotaLimitProvenance explicitly tracks where each rate-limit dimension came from
// so conservative safety defaults are never confused with verified account/provider quotas.
type QuotaLimitProvenance string

const (
	QuotaProvenanceConfigured          QuotaLimitProvenance = "CONFIGURED_LIMIT"
	QuotaProvenanceConservativeDefault QuotaLimitProvenance = "CONSERVATIVE_DEFAULT"
	QuotaProvenanceProviderReported    QuotaLimitProvenance = "PROVIDER_REPORTED_LIMIT"
	QuotaProvenanceAccountProject      QuotaLimitProvenance = "ACCOUNT_PROJECT_QUOTA"
	QuotaProvenanceUnknown             QuotaLimitProvenance = "UNKNOWN_QUOTA"
)

// QuotaLimitSnapshot exposes current enforced caps along with the provenance of each dimension.
type QuotaLimitSnapshot struct {
	RPM                   int                  `json:"rpm"`
	RPMProvenance         QuotaLimitProvenance `json:"rpmProvenance"`
	TPM                   int64                `json:"tpm"`
	TPMProvenance         QuotaLimitProvenance `json:"tpmProvenance"`
	RPD                   int                  `json:"rpd"`
	RPDProvenance         QuotaLimitProvenance `json:"rpdProvenance"`
	MaxConcurrent         int                  `json:"maxConcurrent"`
	ConcurrencyProvenance QuotaLimitProvenance `json:"concurrencyProvenance"`
}

func defaultProviderLimitsWithProvenance(baseURL string) QuotaLimitSnapshot {
	snap := QuotaLimitSnapshot{
		RPM:                   30,
		RPMProvenance:         QuotaProvenanceConservativeDefault,
		TPM:                   250000,
		TPMProvenance:         QuotaProvenanceConservativeDefault,
		RPD:                   0,
		RPDProvenance:         QuotaProvenanceUnknown,
		MaxConcurrent:         3,
		ConcurrencyProvenance: QuotaProvenanceConservativeDefault,
	}
	if strings.Contains(strings.ToLower(baseURL), "generativelanguage.googleapis.com") {
		// Conservative local per-minute pacing defaults only; never hardcode a free-tier daily RPD cap
		// that would falsely block paid accounts when no RPD limit was configured or reported.
		snap.RPM = 12
		snap.TPM = 220000
		snap.MaxConcurrent = 2
	}
	if v := strings.TrimSpace(os.Getenv("TTG_PROVIDER_RPM")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			snap.RPM = n
			snap.RPMProvenance = QuotaProvenanceConfigured
		}
	}
	if v := strings.TrimSpace(os.Getenv("TTG_PROVIDER_TPM")); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
			snap.TPM = n
			snap.TPMProvenance = QuotaProvenanceConfigured
		}
	}
	if v := strings.TrimSpace(os.Getenv("TTG_PROVIDER_RPD")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			snap.RPD = n
			snap.RPDProvenance = QuotaProvenanceConfigured
		}
	}
	if v := strings.TrimSpace(os.Getenv("TTG_PROVIDER_CONCURRENCY")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			snap.MaxConcurrent = n
			snap.ConcurrencyProvenance = QuotaProvenanceConfigured
		}
	}
	return snap
}

func defaultProviderLimits(baseURL string) (rpm int, tpm int64, rpd int, maxConc int) {
	s := defaultProviderLimitsWithProvenance(baseURL)
	return s.RPM, s.TPM, s.RPD, s.MaxConcurrent
}

// InspectProviderQuotaLimits returns the effective rate-limit snapshot and provenance for a provider baseURL.
func InspectProviderQuotaLimits(baseURL string) QuotaLimitSnapshot {
	return defaultProviderLimitsWithProvenance(baseURL)
}

func (l *sharedProviderRateLimiter) getOrCreateBucketByKey(key, baseURL string) *providerBucket {
	l.mu.Lock()
	defer l.mu.Unlock()
	if b, exists := l.buckets[key]; exists {
		return b
	}
	rpm, tpm, rpd, maxConc := defaultProviderLimits(baseURL)
	b := &providerBucket{
		rpm:           rpm,
		tpm:           tpm,
		rpd:           rpd,
		maxConcurrent: maxConc,
		dailyDay:      time.Now().UTC().Format("2006-01-02"),
		notifyCh:      make(chan struct{}),
	}
	l.buckets[key] = b
	return b
}

func (l *sharedProviderRateLimiter) bucketsForScope(scope providerQuotaScope) []*providerBucket {
	keys, ok := providerBucketKeysFromScope(scope)
	if !ok || len(keys) == 0 {
		return nil
	}
	out := make([]*providerBucket, 0, len(keys))
	for _, k := range keys {
		out = append(out, l.getOrCreateBucketByKey(k, scope.BaseURL))
	}
	return out
}

func (l *sharedProviderRateLimiter) bucketForScope(scope providerQuotaScope) *providerBucket {
	bs := l.bucketsForScope(scope)
	if len(bs) == 0 {
		return nil
	}
	return bs[len(bs)-1]
}

func (l *sharedProviderRateLimiter) bucket(baseURL, model string) *providerBucket {
	return l.bucketForScope(providerQuotaScope{BaseURL: baseURL, Model: model})
}

func acquireSingleBucket(ctx context.Context, b *providerBucket, scope providerQuotaScope, reserveTokens int64) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		b.mu.Lock()
		snap := defaultProviderLimitsWithProvenance(scope.BaseURL)
		b.rpm, b.tpm, b.rpd, b.maxConcurrent = snap.RPM, snap.TPM, snap.RPD, snap.MaxConcurrent
		now := time.Now()
		today := now.UTC().Format("2006-01-02")
		if b.dailyDay != today {
			b.dailyDay = today
			b.dailyCount = 0
		}

		// Fail fast if a single attempt's token reservation exceeds the entire 60s TPM window.
		if b.tpm > 0 && reserveTokens > b.tpm {
			limit := b.tpm
			prov := snap.TPMProvenance
			b.mu.Unlock()
			return fmt.Errorf("PROVIDER_TPM_LIMIT_EXCEEDED: single attempt reservation %d exceeds %s TPM limit %d", reserveTokens, prov, limit)
		}

		// Fail fast if daily quota is exhausted — never waste turns retrying for hours.
		if now.Before(b.dailyQuotaExhaustedUntil) {
			reason := b.dailyQuotaReason
			until := b.dailyQuotaExhaustedUntil
			b.mu.Unlock()
			return fmt.Errorf("%w: %s (resets around %s)", ErrProviderDailyQuotaExhausted, reason, until.UTC().Format(time.RFC3339))
		}
		if b.rpd > 0 && (snap.RPDProvenance == QuotaProvenanceConfigured || snap.RPDProvenance == QuotaProvenanceProviderReported || snap.RPDProvenance == QuotaProvenanceAccountProject) && b.dailyCount >= b.rpd {
			rpdCap := b.rpd
			rpdProv := snap.RPDProvenance
			b.mu.Unlock()
			return fmt.Errorf("%w: %s RPD cap %d reached for %s", ErrProviderDailyQuotaExhausted, rpdProv, rpdCap, scope.Model)
		}

		// Prune request timestamps and token samples older than 60s.
		cutoff := now.Add(-60 * time.Second)
		keptReq := b.requestTimes[:0]
		for _, ts := range b.requestTimes {
			if ts.After(cutoff) {
				keptReq = append(keptReq, ts)
			}
		}
		b.requestTimes = keptReq

		var windowTokens int64
		keptTok := b.tokenSamples[:0]
		for _, s := range b.tokenSamples {
			if s.at.After(cutoff) {
				keptTok = append(keptTok, s)
				windowTokens += s.tokens
			}
		}
		b.tokenSamples = keptTok

		var waitDur time.Duration
		if now.Before(b.cooldownUntil) {
			waitDur = b.cooldownUntil.Sub(now)
		}
		if b.rpm > 0 && len(b.requestTimes) >= b.rpm {
			oldest := b.requestTimes[0]
			rpmWait := oldest.Add(60*time.Second).Sub(now) + 50*time.Millisecond
			if rpmWait > waitDur {
				waitDur = rpmWait
			}
		}

		tpmBlockedByInFlight := false
		if b.tpm > 0 {
			effectiveTokens := windowTokens + b.inFlightTokens
			if (reserveTokens > 0 && effectiveTokens+reserveTokens > b.tpm) || (reserveTokens == 0 && effectiveTokens >= b.tpm) {
				if len(b.tokenSamples) > 0 {
					oldestTok := b.tokenSamples[0].at
					tpmWait := oldestTok.Add(60*time.Second).Sub(now) + 50*time.Millisecond
					if tpmWait > waitDur {
						waitDur = tpmWait
					}
				} else if b.inFlightTokens > 0 {
					tpmBlockedByInFlight = true
				}
			}
		}

		if waitDur <= 0 && !tpmBlockedByInFlight && b.inFlight < b.maxConcurrent {
			b.inFlight++
			b.inFlightTokens += reserveTokens
			b.requestTimes = append(b.requestTimes, now)
			b.dailyCount++
			b.mu.Unlock()
			return nil
		}
		ch := b.notifyCh
		b.mu.Unlock()

		if waitDur > 0 {
			timer := time.NewTimer(waitDur)
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			case <-ch:
				timer.Stop()
			}
		} else {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-ch:
			}
		}
	}
}

// AcquireAttempt reserves a physical HTTP attempt slot honoring RPM, completed+in-flight TPM,
// RPD, bounded concurrency, shared Retry-After cooldowns, and ctx cancellation/deadlines.
// The returned lease MUST remain held until the HTTP response stream closes (or fails),
// and MUST be released before retry backoff sleeps, tool execution, or child delegation.
func (l *sharedProviderRateLimiter) AcquireAttempt(ctx context.Context, scope providerQuotaScope, reserveTokens int64) (*providerLimiterLease, error) {
	if _, ok := NormalizeQuotaScopeMode(scope.QuotaScopeMode); !ok {
		return nil, fmt.Errorf("INVALID_QUOTA_SCOPE_MODE: unsupported quota scope mode %q", scope.QuotaScopeMode)
	}
	if l == nil {
		return &providerLimiterLease{}, nil
	}
	bs := l.bucketsForScope(scope)
	if len(bs) == 0 {
		return &providerLimiterLease{}, nil
	}
	if reserveTokens < 0 {
		reserveTokens = 0
	}
	acquired := make([]*providerBucket, 0, len(bs))
	for _, b := range bs {
		if err := acquireSingleBucket(ctx, b, scope, reserveTokens); err != nil {
			if len(acquired) > 0 {
				(&providerLimiterLease{buckets: acquired, reserveTokens: reserveTokens}).Release(0, false)
			}
			return nil, err
		}
		acquired = append(acquired, b)
	}
	return &providerLimiterLease{
		buckets:       acquired,
		reserveTokens: reserveTokens,
	}, nil
}

// Acquire reserves a provider request slot honoring RPM, TPM, RPD, bounded concurrency,
// shared Retry-After cooldowns, and ctx cancellation/deadlines.
func (l *sharedProviderRateLimiter) Acquire(ctx context.Context, baseURL, model string) (func(), error) {
	lease, err := l.AcquireAttempt(ctx, providerQuotaScope{BaseURL: baseURL, Model: model}, 0)
	if err != nil {
		return nil, err
	}
	return func() {
		lease.Release(0, false)
	}, nil
}

// ObserveUsage records real provider-reported token usage into the shared 60s TPM window.
func (l *sharedProviderRateLimiter) ObserveUsage(baseURL, model string, tokens int64) {
	l.ObserveUsageScope(providerQuotaScope{BaseURL: baseURL, Model: model}, tokens)
}

func (l *sharedProviderRateLimiter) ObserveUsageScope(scope providerQuotaScope, tokens int64) {
	if tokens <= 0 {
		return
	}
	for _, b := range l.bucketsForScope(scope) {
		if b == nil {
			continue
		}
		b.mu.Lock()
		b.tokenSamples = append(b.tokenSamples, tokenSample{at: time.Now(), tokens: tokens})
		b.mu.Unlock()
	}
}

// ObserveRateLimit records an upstream transient 429/503 Retry-After delay (with jitter)
// so all concurrent callers sharing this quota scope back off together.
func (l *sharedProviderRateLimiter) ObserveRateLimit(baseURL, model string, retryAfter time.Duration) {
	l.ObserveRateLimitScope(providerQuotaScope{BaseURL: baseURL, Model: model}, retryAfter)
}

func (l *sharedProviderRateLimiter) ObserveRateLimitScope(scope providerQuotaScope, retryAfter time.Duration) {
	bs := l.bucketsForScope(scope)
	if len(bs) == 0 {
		return
	}
	if retryAfter <= 0 {
		retryAfter = 3 * time.Second
	}
	// A caller may stop waiting earlier, but must not shorten the server's cooldown for other tabs.
	jitter := time.Duration(float64(min(retryAfter, 10*time.Second)) * (0.10 + rand.Float64()*0.15))
	until := time.Now().Add(retryAfter).Add(jitter)
	for _, b := range bs {
		b.mu.Lock()
		if until.After(b.cooldownUntil) {
			b.cooldownUntil = until
		}
		close(b.notifyCh)
		b.notifyCh = make(chan struct{})
		b.mu.Unlock()
	}
}

// ObserveDailyQuotaExhausted marks the provider/group/model bucket as daily-quota-exhausted
// so all callers sharing that quota group stop immediately (or fail over to an independent group).
func (l *sharedProviderRateLimiter) ObserveDailyQuotaExhausted(baseURL, model string, retryAfter time.Duration, reason string) {
	l.ObserveDailyQuotaExhaustedScope(providerQuotaScope{BaseURL: baseURL, Model: model}, retryAfter, reason)
}

func (l *sharedProviderRateLimiter) ObserveDailyQuotaExhaustedScope(scope providerQuotaScope, retryAfter time.Duration, reason string) {
	bs := l.bucketsForScope(scope)
	if len(bs) == 0 {
		return
	}
	if retryAfter < 5*time.Minute {
		retryAfter = 1 * time.Hour
	}
	until := time.Now().Add(retryAfter)
	for _, b := range bs {
		b.mu.Lock()
		if until.After(b.dailyQuotaExhaustedUntil) {
			b.dailyQuotaExhaustedUntil = until
			b.dailyQuotaReason = strings.TrimSpace(reason)
		}
		close(b.notifyCh)
		b.notifyCh = make(chan struct{})
		b.mu.Unlock()
	}
}

// AcquireProviderMediaSlot applies shared provider/group/model rate limiting to auxiliary
// AI media endpoints (such as /images/generations) without fabricating LLM token counts.
func AcquireProviderMediaSlot(ctx context.Context, baseURL, _, model string) (func(statusCode int, reqErr error), error) {
	return TrackProviderMediaAttempt(ctx, nil, AgentRuntimeConfig{
		BaseURL: baseURL,
		Model:   model,
	})
}

// TrackProviderMediaAttempt governs auxiliary non-token AI media attempts (such as /images/generations)
// under the shared provider rate limiter (honoring QuotaGroup & QuotaScopeMode) and records truthful
// non-token media attempt provenance (UsageUnit="image", MediaCount=1 on 2xx, 0 fabricated tokens) in acc.
func TrackProviderMediaAttempt(ctx context.Context, acc *UsageAccumulator, cfg AgentRuntimeConfig) (func(statusCode int, reqErr error), error) {
	scope := quotaScopeFromConfig(cfg)
	lease, err := globalProviderLimiter.AcquireAttempt(ctx, scope, 0)
	if err != nil {
		return nil, err
	}
	startedAt := time.Now()
	corrID := nextUsageCorrelationID()
	attr := UsageAttributionFromContext(ctx)
	sessID := strings.TrimSpace(attr.ChildTaskID)
	if sessID == "" {
		sessID = strings.TrimSpace(attr.ParentSessionID)
	}
	if sessID == "" {
		sessID = strings.TrimSpace(attr.RootTaskID)
	}
	if sessID == "" {
		sessID = "media_generation"
	}
	rootID := strings.TrimSpace(attr.RootTaskID)
	if rootID == "" {
		rootID = sessID
	}
	prov := strings.TrimSpace(cfg.ProviderID)
	if prov == "" {
		prov = strings.TrimSpace(cfg.ProviderName)
	}
	if prov == "" {
		prov = "media-image"
	}
	var once sync.Once
	return func(statusCode int, reqErr error) {
		once.Do(func() {
			if statusCode == 429 || statusCode == 503 {
				globalProviderLimiter.ObserveRateLimitScope(scope, 3*time.Second)
			}
			lease.Release(0, false)
			if acc != nil {
				mediaCount := 0
				if reqErr == nil && statusCode >= 200 && statusCode < 300 {
					mediaCount = 1
				}
				acc.RecordEvent(billing.UsageRecord{
					CorrelationID:        corrID,
					RootTaskID:           rootID,
					ParentSessionID:      attr.ParentSessionID,
					SessionID:            sessID,
					ChildTaskID:          attr.ChildTaskID,
					CallerRole:           "media_image",
					Model:                cfg.Model,
					Provider:             prov,
					Attempt:              1,
					HTTPStatus:           statusCode,
					TransportError:       boundedTransportError(reqErr),
					LatencyMs:            time.Since(startedAt).Milliseconds(),
					UsageProvided:        false,
					UsageState:           billing.UsageStateNonTokenMedia,
					UsageUnit:            "image",
					MediaCount:           mediaCount,
					ReconciliationStatus: billing.ReconcileMediaNonToken,
				})
			}
		})
	}, nil
}

// ResetProviderRateLimiterForTest clears in-memory rate-limit buckets (for isolated tests).
func ResetProviderRateLimiterForTest() {
	globalProviderLimiter.mu.Lock()
	globalProviderLimiter.buckets = map[string]*providerBucket{}
	globalProviderLimiter.mu.Unlock()
}
