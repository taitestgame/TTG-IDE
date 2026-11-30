// ============================================================================
// TỆP: internal/agent/credentials/pool.go
// MỤC ĐÍCH: Quản lý bể tài khoản/API Key (Credential Pool), tự động xoay vòng
//           key khi hết hạn mức (Rate Limit 429 / Quota Exhausted).
// ============================================================================

package credentials

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"sort"
	"strings"
	"sync"
	"time"
)

type CredentialStatus string

const (
	StatusOK        CredentialStatus = "ok"
	StatusExhausted CredentialStatus = "exhausted"
	StatusDead      CredentialStatus = "dead"
)

type PoolStrategy string

const (
	StrategyFillFirst  PoolStrategy = "fill_first"
	StrategyRoundRobin PoolStrategy = "round_robin"
	StrategyLeastUsed  PoolStrategy = "least_used"
	StrategyRandom     PoolStrategy = "random"
	StrategyDefaultKey PoolStrategy = StrategyFillFirst
	authTypeAPIKey                  = "api_key"
	authTypeOAuth                   = "oauth"
	defaultSourceManual             = "manual"
)

var terminalAuthReasons = map[string]bool{
	"token_invalidated":         true,
	"token_revoked":             true,
	"invalid_token":             true,
	"invalid_grant":             true,
	"unauthorized_client":       true,
	"refresh_token_reused":      true,
	"credential_persist_failed": true,
}

const (
	exhaustedTTL401       = 5 * time.Minute
	exhaustedTTLThrottle  = time.Hour
	exhaustedTTLSole      = time.Minute
	deadManualPruneWindow = 24 * time.Hour
)

const (
	FailureReasonBilling           = "billing"
	FailureReasonBillingUnverified = "billing_unverified"
)

var ErrNoAvailableCredential = errors.New("credential pool: no available entries")

// [PooledCredential] Cấu trúc dữ liệu (struct) biểu diễn pooled thông tin xác thực API Key (internal/agent/credentials/pool.go).
type PooledCredential struct {
	ID             string `json:"id"`
	Label          string `json:"label"`
	AuthType       string `json:"authType,omitempty"`
	Priority       int    `json:"priority"`
	Source         string `json:"source,omitempty"`
	AccessToken    string `json:"accessToken,omitempty"`
	RefreshToken   string `json:"refreshToken,omitempty"`
	BaseURL        string `json:"baseUrl,omitempty"`
	ExpiresAt      string `json:"expiresAt,omitempty"`
	QuotaGroup     string `json:"quotaGroup,omitempty"`
	QuotaScopeMode string `json:"quotaScopeMode,omitempty"`

	LastStatus       CredentialStatus `json:"lastStatus,omitempty"`
	LastStatusAt     float64          `json:"lastStatusAt,omitempty"`
	LastErrorCode    int              `json:"lastErrorCode,omitempty"`
	LastErrorReason  string           `json:"lastErrorReason,omitempty"`
	LastErrorMessage string           `json:"lastErrorMessage,omitempty"`
	LastErrorResetAt float64          `json:"lastErrorResetAt,omitempty"`
	StatusClearedAt  float64          `json:"statusClearedAt,omitempty"`
	FailureReason    string           `json:"failureReason,omitempty"`

	RequestCount   int                `json:"requestCount,omitempty"`
	ModelCooldowns map[string]float64 `json:"modelCooldowns,omitempty"`
}

// [PooledCredential.clone] Tác dụng: Sao chép độc lập đối tượng clone | Tệp: internal/agent/credentials/pool.go.
func (c PooledCredential) clone() *PooledCredential {
	out := c
	if c.ModelCooldowns != nil {
		out.ModelCooldowns = make(map[string]float64, len(c.ModelCooldowns))
		for k, v := range c.ModelCooldowns {
			out.ModelCooldowns[k] = v
		}
	}
	return &out
}

// [PooledCredential.Masked] Tác dụng: Xử lý nghiệp vụ masked | Tệp: internal/agent/credentials/pool.go.
func (c PooledCredential) Masked() PooledCredential {
	clone := c
	if len(clone.AccessToken) > 8 {
		clone.AccessToken = clone.AccessToken[:4] + "..." + clone.AccessToken[len(clone.AccessToken)-4:]
	} else if len(clone.AccessToken) > 0 {
		clone.AccessToken = "******"
	}
	if len(clone.RefreshToken) > 0 {
		clone.RefreshToken = "******"
	}
	return clone
}

// [PooledCredential.authType] Tác dụng: Xử lý nghiệp vụ auth type | Tệp: internal/agent/credentials/pool.go.
func (c *PooledCredential) authType() string {
	if strings.TrimSpace(c.AuthType) == "" {
		return authTypeAPIKey
	}
	return c.AuthType
}

// [PooledCredential.hasSecret] Tác dụng: Kiểm tra sự tồn tại của secret | Tệp: internal/agent/credentials/pool.go.
func (c *PooledCredential) hasSecret() bool {
	return strings.TrimSpace(c.AccessToken) != ""
}

// [modelCooldownKey] Tác dụng: Xử lý nghiệp vụ Model AI thời gian nghỉ hạn mức (Cooldown) key | Tệp: internal/agent/credentials/pool.go.
func modelCooldownKey(provider, model string) string {
	model = strings.TrimSpace(model)
	if model == "" {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(provider)) + "|" + model
}

// [PooledCredential.modelCoolingUntil] Tác dụng: Xử lý nghiệp vụ Model AI cooling until | Gọi tới: modelCooldownKey.
func (c *PooledCredential) modelCoolingUntil(provider, model string) (time.Time, bool) {
	key := modelCooldownKey(provider, model)
	if key == "" || c.ModelCooldowns == nil {
		return time.Time{}, false
	}
	epoch, ok := c.ModelCooldowns[key]
	if !ok || epoch <= 0 {
		return time.Time{}, false
	}
	return time.Unix(0, int64(epoch*float64(time.Second))), true
}

// [PooledCredential.exhaustedUntil] Tác dụng: Xử lý nghiệp vụ exhausted until | Gọi tới: exhaustedTTL.
func (c *PooledCredential) exhaustedUntil(provider string, sole bool) (time.Time, bool) {
	if c.LastStatus != StatusExhausted {
		return time.Time{}, false
	}
	if c.LastErrorResetAt > 0 {
		return time.Unix(0, int64(c.LastErrorResetAt*float64(time.Second))), true
	}
	if c.LastStatusAt <= 0 {
		return time.Time{}, false
	}
	base := time.Unix(0, int64(c.LastStatusAt*float64(time.Second)))
	return base.Add(exhaustedTTL(c.LastErrorCode, sole, c.FailureReason)), true
}

// [exhaustedTTL] Tác dụng: Xử lý nghiệp vụ exhausted ttl | Gọi tới: minDuration.
func exhaustedTTL(statusCode int, sole bool, failureReason string) time.Duration {
	if statusCode == 401 {
		return exhaustedTTL401
	}
	base := exhaustedTTLThrottle
	if failureReason == FailureReasonBillingUnverified && statusCode != 402 {
		return minDuration(base, exhaustedTTLSole)
	}
	isBilling := statusCode == 402 || failureReason == FailureReasonBilling
	if sole && !isBilling {
		return minDuration(base, exhaustedTTLSole)
	}
	return base
}

// [minDuration] Tác dụng: Xử lý nghiệp vụ min duration | Tệp: internal/agent/credentials/pool.go.
func minDuration(a, b time.Duration) time.Duration {
	if a < b {
		return a
	}
	return b
}

// [isTerminalAuthFailure] Tác dụng: Kiểm tra điều kiện cửa sổ dòng lệnh Terminal auth failure | Tệp: internal/agent/credentials/pool.go.
func isTerminalAuthFailure(statusCode int, reason string) bool {
	reason = strings.ToLower(strings.TrimSpace(reason))
	if reason == "" {
		return false
	}
	if reason == "credential_persist_failed" {
		return true
	}
	return statusCode == 401 && terminalAuthReasons[reason]
}

// [ParsePoolStrategy] Tác dụng: Phân tích cú pháp (parse) dữ liệu nhóm tài khoản xoay vòng (Pool) strategy | Tệp: internal/agent/credentials/pool.go.
func ParsePoolStrategy(raw string) PoolStrategy {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case string(StrategyRoundRobin):
		return StrategyRoundRobin
	case string(StrategyLeastUsed):
		return StrategyLeastUsed
	case string(StrategyRandom):
		return StrategyRandom
	default:
		return StrategyFillFirst
	}
}

// [CredentialPool] Cấu trúc dữ liệu (struct) biểu diễn thông tin xác thực API Key nhóm tài khoản xoay vòng (Pool) (internal/agent/credentials/pool.go).
type CredentialPool struct {
	mu       sync.Mutex
	provider string
	entries  []*PooledCredential
	strategy PoolStrategy
	current  string
	store    *AuthStore
	now      func() time.Time
}

// [NewCredentialPool] Tác dụng: Khởi tạo đối tượng mới cho thông tin xác thực API Key nhóm tài khoản xoay vòng (Pool) | Gọi tới: ParsePoolStrategy, store.ReadPool, clone.
func NewCredentialPool(provider string, strategy PoolStrategy, store *AuthStore) *CredentialPool {
	p := &CredentialPool{
		provider: strings.ToLower(strings.TrimSpace(provider)),
		strategy: ParsePoolStrategy(string(strategy)),
		store:    store,
		now:      time.Now,
	}
	if store != nil {
		if rows, err := store.ReadPool(p.provider); err == nil {
			for i := range rows {
				p.entries = append(p.entries, rows[i].clone())
			}
		}
	}
	sort.SliceStable(p.entries, func(i, j int) bool { return p.entries[i].Priority < p.entries[j].Priority })
	return p
}

// [CredentialPool.Provider] Tác dụng: Xử lý nghiệp vụ nhà cung cấp AI (Provider) | Tệp: internal/agent/credentials/pool.go.
func (p *CredentialPool) Provider() string { return p.provider }

// [CredentialPool.SetStrategy] Tác dụng: Thiết lập cấu hình / giá trị cho strategy | Gọi tới: ParsePoolStrategy.
func (p *CredentialPool) SetStrategy(s PoolStrategy) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.strategy = ParsePoolStrategy(string(s))
}

// [CredentialPool.Strategy] Tác dụng: Xử lý nghiệp vụ strategy | Tệp: internal/agent/credentials/pool.go.
func (p *CredentialPool) Strategy() PoolStrategy {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.strategy
}

// [CredentialPool.SetClock] Tác dụng: Thiết lập cấu hình / giá trị cho clock | Tệp: internal/agent/credentials/pool.go.
func (p *CredentialPool) SetClock(now func() time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if now != nil {
		p.now = now
	}
}

// [CredentialPool.Entries] Tác dụng: Xử lý nghiệp vụ entries | Gọi tới: e.clone.
func (p *CredentialPool) Entries() []PooledCredential {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]PooledCredential, 0, len(p.entries))
	for _, e := range p.entries {
		out = append(out, *e.clone())
	}
	return out
}

// [CredentialPool.Add] Tác dụng: Thêm mới add | Gọi tới: newPoolID, c.clone, p.persistLocked, stored.clone.
func (p *CredentialPool) Add(c PooledCredential) PooledCredential {
	p.mu.Lock()
	defer p.mu.Unlock()
	if strings.TrimSpace(c.ID) == "" {
		c.ID = newPoolID()
	}
	if strings.TrimSpace(c.Label) == "" {
		c.Label = c.ID
	}
	if c.Source == "" {
		c.Source = defaultSourceManual
	}
	if strings.TrimSpace(c.AuthType) == "" {
		c.AuthType = authTypeAPIKey
	}
	if c.Priority == 0 && len(p.entries) > 0 {
		c.Priority = p.entries[len(p.entries)-1].Priority + 1
	}
	stored := c.clone()
	stored.Priority = c.Priority
	p.entries = append(p.entries, stored)
	sort.SliceStable(p.entries, func(i, j int) bool { return p.entries[i].Priority < p.entries[j].Priority })
	_ = p.persistLocked()
	return *stored.clone()
}

// [CredentialPool.Remove] Tác dụng: Gỡ bỏ remove | Gọi tới: p.persistLocked.
func (p *CredentialPool) Remove(id string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for i, e := range p.entries {
		if e.ID == id {
			p.entries = append(p.entries[:i], p.entries[i+1:]...)
			if p.current == id {
				p.current = ""
			}
			_ = p.persistLocked()
			return true
		}
	}
	return false
}

// [CredentialPool.HasCredentials] Tác dụng: Kiểm tra sự tồn tại của kho khóa xác thực | Tệp: internal/agent/credentials/pool.go.
func (p *CredentialPool) HasCredentials() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.entries) > 0
}

// [CredentialPool.HasAvailable] Tác dụng: Kiểm tra sự tồn tại của available | Gọi tới: p.liftExpiredLocked, p.availableLocked.
func (p *CredentialPool) HasAvailable(model string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.liftExpiredLocked()
	return len(p.availableLocked(model)) > 0
}

// [CredentialPool.Current] Tác dụng: Xử lý nghiệp vụ current | Gọi tới: p.findLocked, e.clone.
func (p *CredentialPool) Current() *PooledCredential {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.current == "" {
		return nil
	}
	if e := p.findLocked(p.current); e != nil {
		return e.clone()
	}
	return nil
}

// [CredentialPool.Peek] Tác dụng: Xử lý nghiệp vụ peek | Gọi tới: p.findLocked, e.clone, p.liftExpiredLocked, p.availableLocked, clone.
func (p *CredentialPool) Peek() *PooledCredential {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.current != "" {
		if e := p.findLocked(p.current); e != nil {
			return e.clone()
		}
	}
	p.liftExpiredLocked()
	if avail := p.availableLocked(""); len(avail) > 0 {
		return avail[0].clone()
	}
	return nil
}

// [CredentialPool.Select] Tác dụng: Lựa chọn cấu hình select | Gọi tới: p.liftExpiredLocked, p.availableLocked, randomIndex, p.rotateLocked, p.findLocked, p.persistLocked, pick.clone.
func (p *CredentialPool) Select(model string) (*PooledCredential, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.liftExpiredLocked()
	avail := p.availableLocked(model)
	if len(avail) == 0 {
		p.current = ""
		return nil, ErrNoAvailableCredential
	}

	var pick *PooledCredential
	switch p.strategy {
	case StrategyRandom:
		pick = avail[randomIndex(len(avail))]
	case StrategyLeastUsed:
		pick = avail[0]
		for _, e := range avail[1:] {
			if e.RequestCount < pick.RequestCount {
				pick = e
			}
		}
	default:
		pick = avail[0]
	}

	pick.RequestCount++
	if p.strategy == StrategyRoundRobin && len(avail) > 1 {
		p.rotateLocked(pick.ID)
		pick = p.findLocked(pick.ID)
	}
	p.current = pick.ID
	_ = p.persistLocked()
	return pick.clone(), nil
}

// [CredentialPool.MarkOK] Tác dụng: Xử lý nghiệp vụ mark ok | Gọi tới: p.findLocked, clearStatusLocked, Unix, p.now, p.persistLocked.
func (p *CredentialPool) MarkOK(id string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if e := p.findLocked(id); e != nil {
		clearStatusLocked(e, p.now().Unix())
		_ = p.persistLocked()
	}
}

// [CredentialPool.MarkExhausted] Tác dụng: Xử lý nghiệp vụ mark exhausted | Gọi tới: p.findLocked, p.now, isTerminalAuthFailure, now.UnixNano, resetAt.IsZero, p.persistLocked.
func (p *CredentialPool) MarkExhausted(id string, statusCode int, reason, message string, resetAt time.Time, failureReason string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	e := p.findLocked(id)
	if e == nil {
		return
	}
	now := p.now()
	terminal := e.LastStatus == StatusDead || isTerminalAuthFailure(statusCode, reason)

	e.LastStatusAt = float64(now.UnixNano()) / float64(time.Second)
	e.LastErrorCode = statusCode
	e.LastErrorReason = strings.TrimSpace(reason)
	e.LastErrorMessage = strings.TrimSpace(message)
	e.LastErrorResetAt = 0
	if !resetAt.IsZero() {
		e.LastErrorResetAt = float64(resetAt.UnixNano()) / float64(time.Second)
	}
	e.FailureReason = strings.TrimSpace(failureReason)
	if terminal {
		e.LastStatus = StatusDead
	} else {
		e.LastStatus = StatusExhausted
	}
	if p.current == id {
		p.current = ""
	}
	_ = p.persistLocked()
}

// [CredentialPool.MarkModelCooling] Tác dụng: Xử lý nghiệp vụ mark Model AI cooling | Gọi tới: modelCooldownKey, p.findLocked, UnixNano, p.now, p.persistLocked.
func (p *CredentialPool) MarkModelCooling(id, model string, d time.Duration) {
	if d <= 0 {
		return
	}
	key := modelCooldownKey(p.provider, model)
	if key == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	e := p.findLocked(id)
	if e == nil {
		return
	}
	if e.ModelCooldowns == nil {
		e.ModelCooldowns = make(map[string]float64)
	}
	e.ModelCooldowns[key] = float64(p.now().Add(d).UnixNano()) / float64(time.Second)
	_ = p.persistLocked()
}

// [CredentialPool.ClearModelCooling] Tác dụng: Xử lý nghiệp vụ clear Model AI cooling | Gọi tới: modelCooldownKey, p.findLocked, p.persistLocked.
func (p *CredentialPool) ClearModelCooling(id, model string) {
	key := modelCooldownKey(p.provider, model)
	if key == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	e := p.findLocked(id)
	if e == nil || e.ModelCooldowns == nil {
		return
	}
	delete(e.ModelCooldowns, key)
	_ = p.persistLocked()
}

// [CredentialPool.NextAvailableAt] Tác dụng: Xử lý nghiệp vụ next available at | Gọi tới: p.now, p.liftExpiredLocked, p.availableLocked, p.isSoleCredentialLocked, earliest.IsZero, t.Before, e.exhaustedUntil, until.After, record, e.modelCoolingUntil.
func (p *CredentialPool) NextAvailableAt(model string) (time.Time, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	p.liftExpiredLocked()
	if len(p.availableLocked(model)) > 0 {
		return time.Time{}, false
	}
	sole := p.isSoleCredentialLocked()
	var earliest time.Time
	record := func(t time.Time) {
		if earliest.IsZero() || t.Before(earliest) {
			earliest = t
		}
	}
	for _, e := range p.entries {
		if e.LastStatus == StatusDead {
			continue
		}
		if until, ok := e.exhaustedUntil(p.provider, sole); ok && until.After(now) {
			record(until)
		}
		if until, ok := e.modelCoolingUntil(p.provider, model); ok && until.After(now) {
			record(until)
		}
	}
	if earliest.IsZero() {
		return time.Time{}, false
	}
	return earliest, true
}

// [CredentialPool.PruneDeadManual] Tác dụng: Xử lý nghiệp vụ prune dead manual | Gọi tới: p.now, now.Sub, p.persistLocked.
func (p *CredentialPool) PruneDeadManual() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	kept := p.entries[:0]
	removed := 0
	for _, e := range p.entries {
		if e.LastStatus == StatusDead && strings.HasPrefix(e.Source, defaultSourceManual) {
			deadAt := time.Unix(0, int64(e.LastStatusAt*float64(time.Second)))
			if e.LastStatusAt > 0 && now.Sub(deadAt) > deadManualPruneWindow {
				removed++
				continue
			}
		}
		kept = append(kept, e)
	}
	p.entries = kept
	if removed > 0 {
		_ = p.persistLocked()
	}
	return removed
}

// [CredentialPool.findLocked] Tác dụng: Dò tìm phần tử locked | Tệp: internal/agent/credentials/pool.go.
func (p *CredentialPool) findLocked(id string) *PooledCredential {
	for _, e := range p.entries {
		if e.ID == id {
			return e
		}
	}
	return nil
}

// [CredentialPool.isSoleCredentialLocked] Tác dụng: Kiểm tra điều kiện sole thông tin xác thực API Key locked | Tệp: internal/agent/credentials/pool.go.
func (p *CredentialPool) isSoleCredentialLocked() bool {
	live := 0
	for _, e := range p.entries {
		if e.LastStatus != StatusDead {
			live++
		}
	}
	return live <= 1
}

// [CredentialPool.liftExpiredLocked] Tác dụng: Xử lý nghiệp vụ lift expired locked | Gọi tới: p.now, p.isSoleCredentialLocked, e.exhaustedUntil, now.Before, clearStatusLocked, p.persistLocked.
func (p *CredentialPool) liftExpiredLocked() {
	now := p.now()
	sole := p.isSoleCredentialLocked()
	changed := false
	for _, e := range p.entries {
		if e.LastStatus == StatusExhausted {
			if until, ok := e.exhaustedUntil(p.provider, sole); ok && !now.Before(until) {
				clearStatusLocked(e, now.Unix())
				changed = true
			}
		}
		if e.ModelCooldowns != nil {
			for key, epoch := range e.ModelCooldowns {
				if epoch <= 0 || !now.Before(time.Unix(0, int64(epoch*float64(time.Second)))) {
					delete(e.ModelCooldowns, key)
					changed = true
				}
			}
		}
	}
	if changed {
		_ = p.persistLocked()
	}
}

// [CredentialPool.availableLocked] Tác dụng: Xử lý nghiệp vụ available locked | Gọi tới: p.now, e.authType, e.hasSecret, e.modelCoolingUntil, now.Before, e.exhaustedUntil.
func (p *CredentialPool) availableLocked(model string) []*PooledCredential {
	now := p.now()
	out := make([]*PooledCredential, 0, len(p.entries))
	for _, e := range p.entries {
		if e.LastStatus == StatusDead {
			continue
		}
		if e.authType() == authTypeAPIKey && !e.hasSecret() {
			continue
		}
		if e.authType() == authTypeOAuth && !e.hasSecret() {
			continue
		}
		if until, ok := e.modelCoolingUntil(p.provider, model); ok && now.Before(until) {
			continue
		}
		if e.LastStatus == StatusExhausted {
			until, ok := e.exhaustedUntil(p.provider, p.isSoleCredentialLocked())
			if !ok || now.Before(until) {
				continue
			}
		}
		out = append(out, e)
	}
	return out
}

// [CredentialPool.rotateLocked] Tác dụng: Xử lý nghiệp vụ rotate locked | Gọi tới: p.findLocked.
func (p *CredentialPool) rotateLocked(pickedID string) {
	picked := p.findLocked(pickedID)
	if picked == nil {
		return
	}
	rest := make([]*PooledCredential, 0, len(p.entries))
	for _, e := range p.entries {
		if e.ID != pickedID {
			rest = append(rest, e)
		}
	}
	rest = append(rest, picked)
	for i, e := range rest {
		e.Priority = i
	}
	p.entries = rest
}

// [clearStatusLocked] Tác dụng: Xử lý nghiệp vụ clear status locked | Tệp: internal/agent/credentials/pool.go.
func clearStatusLocked(e *PooledCredential, clearedAtUnix int64) {
	e.LastStatus = StatusOK
	e.LastStatusAt = 0
	e.LastErrorCode = 0
	e.LastErrorReason = ""
	e.LastErrorMessage = ""
	e.LastErrorResetAt = 0
	e.FailureReason = ""
	e.StatusClearedAt = float64(clearedAtUnix)
}

// [CredentialPool.persistLocked] Tác dụng: Xử lý nghiệp vụ persist locked | Gọi tới: e.clone, WritePool.
func (p *CredentialPool) persistLocked() error {
	if p.store == nil {
		return nil
	}
	rows := make([]PooledCredential, 0, len(p.entries))
	for _, e := range p.entries {
		rows = append(rows, *e.clone())
	}
	return p.store.WritePool(p.provider, rows)
}

// [randomIndex] Tác dụng: Xử lý nghiệp vụ random index | Gọi tới: rand.Int, big.NewInt, v.Int64.
func randomIndex(n int) int {
	if n <= 1 {
		return 0
	}
	v, err := rand.Int(rand.Reader, big.NewInt(int64(n)))
	if err != nil {
		return 0
	}
	return int(v.Int64())
}

// [newPoolID] Tác dụng: Khởi tạo đối tượng mới cho nhóm tài khoản xoay vòng (Pool) id | Gọi tới: rand.Read, UnixNano, hex.EncodeToString.
func newPoolID() string {
	var buf [4]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return fmt.Sprintf("cred-%d", time.Now().UnixNano())
	}
	return "cred-" + hex.EncodeToString(buf[:])
}

