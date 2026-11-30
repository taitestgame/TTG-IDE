// ============================================================================
// TỆP: internal/agent/billing/usage.go
// MỤC ĐÍCH: Thống kê số lượng token đầu vào/đầu ra (Input/Output Tokens),
//           phân biệt rõ Confirmed Provider Usage / Reserved / Uncertain /
//           Overshoot và kiểm soát ngân sách tác vụ toàn cục (Global Budget).
// ============================================================================

package billing

import (
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	ReconcileConfirmed              = "CONFIRMED"
	ReconcileConfirmedOvershoot     = "CONFIRMED_OVERSHOOT"
	ReconcileConfirmedPartial       = "CONFIRMED_PARTIAL"
	ReconcileUnknownUsage           = "UNKNOWN_USAGE"
	ReconcileProvenNoInference      = "PROVEN_NO_INFERENCE"
	ReconcileMediaNonToken          = "MEDIA_NON_TOKEN"
	ReconcileEstimatedMissingUsage  = "ESTIMATED_MISSING_USAGE"
	ReconcileStreamInterruptedUnc   = "STREAM_INTERRUPTED_UNCERTAIN"
	ReconcileDispatchedTransportUnc = "DISPATCHED_TRANSPORT_UNCERTAIN"
	ReconcileHTTPErrorReleased      = "HTTP_ERROR_RELEASED"
	ReconcileConnectFailedReleased  = "CONNECT_FAILED_RELEASED"

	UsageStateConfirmedComplete = "CONFIRMED_COMPLETE"
	UsageStateConfirmedPartial  = "CONFIRMED_PARTIAL"
	UsageStateUnknownUsage      = "UNKNOWN_USAGE"
	UsageStateProvenNoInference = "PROVEN_NO_INFERENCE"
	UsageStateNonTokenMedia     = "NON_TOKEN_MEDIA"

	BudgetEnforcementModeHeuristic = "HEURISTIC_PRE_DISPATCH_ADMISSION_AND_POST_HOC_STOP"
)

// TokenUsage stores the input and output token counts of one model call.
// [TokenUsage] Cấu trúc dữ liệu (struct) biểu diễn Token thống kê mức sử dụng (internal/agent/billing/usage.go).
type TokenUsage struct {
	InputTokens  int `json:"inputTokens"`
	OutputTokens int `json:"outputTokens"`
}

// [TokenUsage.Total] Tác dụng: Xử lý nghiệp vụ total | Tệp: internal/agent/billing/usage.go.
func (u TokenUsage) Total() int { return u.InputTokens + u.OutputTokens }

// ModelPricing stores optional USD cost per million tokens configured by the user.
// [ModelPricing] Cấu trúc dữ liệu (struct) biểu diễn Model AI pricing (internal/agent/billing/usage.go).
type ModelPricing struct {
	InputPerMillion  float64 `json:"inputPerMillion"`
	OutputPerMillion float64 `json:"outputPerMillion"`
}

// [ModelPricing.Cost] Tác dụng: Xử lý nghiệp vụ cost | Tệp: internal/agent/billing/usage.go.
func (p ModelPricing) Cost(u TokenUsage) float64 {
	return float64(u.InputTokens)/1e6*p.InputPerMillion +
		float64(u.OutputTokens)/1e6*p.OutputPerMillion
}

// CostTable resolves optional per-model pricing without hardcoded model tables.
// [CostTable] Cấu trúc dữ liệu (struct) biểu diễn cost table (internal/agent/billing/usage.go).
type CostTable struct {
	mu       sync.RWMutex
	prices   map[string]ModelPricing
	fallback ModelPricing
}

// [NewCostTable] Tác dụng: Khởi tạo đối tượng mới cho cost table | Gọi tới: t.Set.
func NewCostTable(prices map[string]ModelPricing, fallback ModelPricing) *CostTable {
	t := &CostTable{prices: make(map[string]ModelPricing), fallback: fallback}
	for model, price := range prices {
		t.Set(model, price)
	}
	return t
}

// [DefaultCostTable] Tác dụng: Xử lý nghiệp vụ default cost table | Gọi tới: NewCostTable.
func DefaultCostTable() *CostTable {
	return NewCostTable(nil, ModelPricing{})
}

// [CostTable.Set] Tác dụng: Thiết lập cấu hình / giá trị cho set | Tệp: internal/agent/billing/usage.go.
func (t *CostTable) Set(model string, price ModelPricing) {
	if t == nil {
		return
	}
	key := strings.ToLower(strings.TrimSpace(model))
	if key == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.prices == nil {
		t.prices = make(map[string]ModelPricing)
	}
	t.prices[key] = price
}

// [CostTable.Pricing] Tác dụng: Xử lý nghiệp vụ pricing | Tệp: internal/agent/billing/usage.go.
func (t *CostTable) Pricing(model string) ModelPricing {
	if t == nil {
		return ModelPricing{}
	}
	t.mu.RLock()
	defer t.mu.RUnlock()
	if price, ok := t.prices[strings.ToLower(strings.TrimSpace(model))]; ok {
		return price
	}
	return t.fallback
}

// [CostTable.Cost] Tác dụng: Xử lý nghiệp vụ cost | Gọi tới: Cost, t.Pricing.
func (t *CostTable) Cost(model string, u TokenUsage) float64 {
	return t.Pricing(model).Cost(u)
}

// UsageTotals stores accumulated token, latency, uncertainty, overshoot, and request counts.
// InputTokens, OutputTokens, and TotalTokens store ONLY confirmed provider-reported tokens;
// UncertainTokens stores conservative fallback estimates when provider usage is absent or interrupted.
// [UsageTotals] Cấu trúc dữ liệu (struct) biểu diễn thống kê mức sử dụng totals (internal/agent/billing/usage.go).
type UsageTotals struct {
	Requests                   int     `json:"requests"`
	MediaRequests              int     `json:"mediaRequests,omitempty"`
	MediaUnits                 int     `json:"mediaUnits,omitempty"`
	InputTokens                int64   `json:"inputTokens"`
	OutputTokens               int64   `json:"outputTokens"`
	TotalTokens                int64   `json:"totalTokens"`
	CachedTokens               int64   `json:"cachedTokens,omitempty"`
	ReasoningTokens            int64   `json:"reasoningTokens,omitempty"`
	UncertainTokens            int64   `json:"uncertainTokens,omitempty"`
	UncertainCalls             int     `json:"uncertainCalls,omitempty"`
	ReservationOvershootTokens int64   `json:"reservationOvershootTokens,omitempty"`
	BudgetOvershootTokens      int64   `json:"budgetOvershootTokens,omitempty"`
	OvershootCalls             int     `json:"overshootCalls,omitempty"`
	FailedAttempts             int     `json:"failedAttempts,omitempty"`
	MissingUsageCalls          int     `json:"missingUsageCalls,omitempty"`
	TotalLatencyMs             int64   `json:"totalLatencyMs,omitempty"`
	CostUSD                    float64 `json:"costUsd"`
}

// EffectiveTokens returns total budget-bearing tokens (confirmed provider tokens + uncertain fallback tokens).
func (t UsageTotals) EffectiveTokens() int64 {
	return t.TotalTokens + t.UncertainTokens
}

// UsageRecord captures full provenance, attribution, and budget reconciliation for one physical HTTP attempt.
type UsageRecord struct {
	LogicalRequestID           string  `json:"logicalRequestId,omitempty"`
	CorrelationID              string  `json:"correlationId"`
	ProviderResponseID         string  `json:"providerResponseId,omitempty"`
	RootTaskID                 string  `json:"rootTaskId"`
	ParentSessionID            string  `json:"parentSessionId,omitempty"`
	SessionID                  string  `json:"sessionId"`
	ChildTaskID                string  `json:"childTaskId,omitempty"`
	CallerRole                 string  `json:"callerRole"` // assistant | coding_agent | subagent | background_review | research_lab | memory_compaction | vision_aux | probe | media_image | other
	Model                      string  `json:"model"`
	Provider                   string  `json:"provider"`
	Transport                  string  `json:"transport,omitempty"`
	Attempt                    int     `json:"attempt"`
	HTTPStatus                 int     `json:"httpStatus"`
	TransportError             string  `json:"transportError,omitempty"`
	RedirectCount              int     `json:"redirectCount,omitempty"`
	PhysicalHops               int     `json:"physicalHops,omitempty"`
	AdmittedHops               int     `json:"admittedHops,omitempty"`
	LatencyMs                  int64   `json:"latencyMs"`
	UsageProvided              bool    `json:"usageProvided"`
	PartialUsage               bool    `json:"partialUsage,omitempty"`
	UsageState                 string  `json:"usageState,omitempty"`
	UsageUnit                  string  `json:"usageUnit,omitempty"`
	MediaCount                 int     `json:"mediaCount,omitempty"`
	InputTokens                int     `json:"inputTokens"`
	OutputTokens               int     `json:"outputTokens"`
	TotalTokens                int     `json:"totalTokens"`
	CachedTokens               int     `json:"cachedTokens,omitempty"`
	ReasoningTokens            int     `json:"reasoningTokens,omitempty"`
	EstimatedInputTokens       int     `json:"estimatedInputTokens,omitempty"`
	ReservedTokens             int     `json:"reservedTokens,omitempty"`
	ReservedOutputTokens       int     `json:"reservedOutputTokens,omitempty"`
	ReasoningAllowanceTokens   int     `json:"reasoningAllowanceTokens,omitempty"`
	UncertainTokens            int64   `json:"uncertainTokens,omitempty"`
	ReservationOvershootTokens int64   `json:"reservationOvershootTokens,omitempty"`
	BudgetOvershootTokens      int64   `json:"budgetOvershootTokens,omitempty"`
	UncertaintyReason          string  `json:"uncertaintyReason,omitempty"`
	ReconciliationStatus       string  `json:"reconciliationStatus,omitempty"`
	CostUSD                    float64 `json:"costUsd,omitempty"`
	Timestamp                  string  `json:"timestamp"`
}

// TaskBudgetStatus exposes explicit budget reconciliation figures without conflating confirmed and estimated usage.
type TaskBudgetStatus struct {
	RootTaskID                 string `json:"rootTaskId"`
	Limit                      int64  `json:"limit"`
	ConfirmedTokens            int64  `json:"confirmedTokens"`
	UncertainTokens            int64  `json:"uncertainTokens"`
	EffectiveUsedTokens        int64  `json:"effectiveUsedTokens"`
	ReservedTokens             int64  `json:"reservedTokens"`
	RemainingTokens            int64  `json:"remainingTokens"`
	BudgetOvershootTokens      int64  `json:"budgetOvershootTokens"`
	ReservationOvershootTokens int64  `json:"reservationOvershootTokens"`
	MissingUsageCalls          int    `json:"missingUsageCalls"`
	UncertainCalls             int    `json:"uncertainCalls"`
	OvershootCalls             int    `json:"overshootCalls"`
	FailedAttempts             int    `json:"failedAttempts"`
	Requests                   int    `json:"requests"`
	Exceeded                   bool   `json:"exceeded"`
	EnforcementMode            string `json:"enforcementMode"`
}

type budgetReservation struct {
	RootTaskID string
	Estimated  int64
}

// UsageAccumulator aggregates unified full-system token usage across all runtimes
// (Assistant, Coding Agent, Subagents, Background Review, Research Lab, Memory/Compaction,
// Vision, Retries, and Probes), with correlation-ID deduplication and global per-root-task budgets
// enforced via atomic reservation + reconciliation.
// [UsageAccumulator] Cấu trúc dữ liệu (struct) biểu diễn thống kê mức sử dụng accumulator (internal/agent/billing/usage.go).
type UsageAccumulator struct {
	mu              sync.Mutex
	costs           *CostTable
	byModel         map[string]*UsageTotals
	byRootTask      map[string]*UsageTotals
	bySession       map[string]*UsageTotals
	byRole          map[string]*UsageTotals
	taskBudgets     map[string]int64
	reserved        map[string]int64
	reservations    map[string]budgetReservation
	resSeq          uint64
	seenCorrelation map[string]struct{}
	events          []UsageRecord
	order           []string
}

// [NewUsageAccumulator] Tác dụng: Khởi tạo đối tượng mới cho thống kê mức sử dụng accumulator | Tệp: internal/agent/billing/usage.go.
func NewUsageAccumulator(costs *CostTable) *UsageAccumulator {
	return &UsageAccumulator{
		costs:           costs,
		byModel:         make(map[string]*UsageTotals),
		byRootTask:      make(map[string]*UsageTotals),
		bySession:       make(map[string]*UsageTotals),
		byRole:          make(map[string]*UsageTotals),
		taskBudgets:     make(map[string]int64),
		reserved:        make(map[string]int64),
		reservations:    make(map[string]budgetReservation),
		seenCorrelation: make(map[string]struct{}),
	}
}

func addUsageToBucket(m map[string]*UsageTotals, key string, ev UsageRecord, cost float64) {
	if key == "" {
		return
	}
	totals, ok := m[key]
	if !ok {
		totals = &UsageTotals{}
		m[key] = totals
	}
	if ev.UsageUnit != "" && ev.UsageUnit != "tokens" {
		totals.MediaRequests++
		totals.MediaUnits += ev.MediaCount
		totals.TotalLatencyMs += ev.LatencyMs
		if ev.HTTPStatus >= 400 || ev.TransportError != "" {
			totals.FailedAttempts++
		}
		return
	}
	totals.Requests++
	totals.TotalLatencyMs += ev.LatencyMs
	if ev.HTTPStatus >= 400 || ev.TransportError != "" {
		totals.FailedAttempts++
	}
	if ev.ReservationOvershootTokens > 0 || ev.BudgetOvershootTokens > 0 {
		totals.OvershootCalls++
		totals.ReservationOvershootTokens += ev.ReservationOvershootTokens
		totals.BudgetOvershootTokens += ev.BudgetOvershootTokens
	}
	if !ev.UsageProvided {
		if ev.UsageState != UsageStateProvenNoInference &&
			ev.ReconciliationStatus != ReconcileHTTPErrorReleased &&
			ev.ReconciliationStatus != ReconcileConnectFailedReleased &&
			ev.ReconciliationStatus != ReconcileProvenNoInference {
			totals.MissingUsageCalls++
		}
		if ev.UncertainTokens > 0 {
			totals.UncertainTokens += ev.UncertainTokens
			totals.UncertainCalls++
		}
		return
	}
	totals.InputTokens += int64(ev.InputTokens)
	totals.OutputTokens += int64(ev.OutputTokens)
	tot := int64(ev.TotalTokens)
	if tot == 0 && (ev.InputTokens > 0 || ev.OutputTokens > 0) {
		tot = int64(ev.InputTokens + ev.OutputTokens)
	}
	totals.TotalTokens += tot
	totals.CachedTokens += int64(ev.CachedTokens)
	totals.ReasoningTokens += int64(ev.ReasoningTokens)
	totals.CostUSD += cost
	if ev.PartialUsage && ev.UncertainTokens > 0 {
		totals.UncertainTokens += ev.UncertainTokens
		totals.UncertainCalls++
		totals.MissingUsageCalls++
	}
}

// RecordEvent records one attributed model HTTP request idempotently (deduplicated by CorrelationID).
// Returns (costUSD, recorded=true) on first recording, or (0, false) if already counted.
func (a *UsageAccumulator) RecordEvent(ev UsageRecord) (float64, bool) {
	return a.RecordEventWithReservation(ev, "")
}

// RecordEventWithReservation atomically reconciles reservationID (if any) and records ev
// in the same critical section so concurrent tasks observe neither a double-charge nor an uncounted gap.
func (a *UsageAccumulator) RecordEventWithReservation(ev UsageRecord, reservationID string) (float64, bool) {
	if a == nil {
		return 0, false
	}
	modelKey := strings.TrimSpace(ev.Model)
	if modelKey == "" {
		modelKey = "unknown"
	}
	ev.Model = modelKey
	if ev.CallerRole == "" {
		ev.CallerRole = "other"
	}
	if ev.Timestamp == "" {
		ev.Timestamp = time.Now().UTC().Format(time.RFC3339Nano)
	}

	a.mu.Lock()
	defer a.mu.Unlock()

	var res budgetReservation
	var hadRes bool
	if reservationID != "" && a.reservations != nil {
		if found, ok := a.reservations[reservationID]; ok {
			res = found
			hadRes = true
			delete(a.reservations, reservationID)
			if a.reserved != nil {
				a.reserved[found.RootTaskID] -= found.Estimated
				if a.reserved[found.RootTaskID] <= 0 {
					delete(a.reserved, found.RootTaskID)
				}
			}
		}
	}
	if ev.RootTaskID == "" {
		if hadRes && res.RootTaskID != "" {
			ev.RootTaskID = res.RootTaskID
		} else if ev.ParentSessionID != "" {
			ev.RootTaskID = ev.ParentSessionID
		} else {
			ev.RootTaskID = ev.SessionID
		}
	}
	if ev.ReservedTokens == 0 && hadRes && res.Estimated > 0 {
		ev.ReservedTokens = int(res.Estimated)
	}

	if a.byModel == nil {
		a.byModel = make(map[string]*UsageTotals)
	}
	if a.byRootTask == nil {
		a.byRootTask = make(map[string]*UsageTotals)
	}
	if a.bySession == nil {
		a.bySession = make(map[string]*UsageTotals)
	}
	if a.byRole == nil {
		a.byRole = make(map[string]*UsageTotals)
	}
	if a.seenCorrelation == nil {
		a.seenCorrelation = make(map[string]struct{})
	}
	if ev.CorrelationID != "" {
		if _, dup := a.seenCorrelation[ev.CorrelationID]; dup {
			return 0, false
		}
		a.seenCorrelation[ev.CorrelationID] = struct{}{}
	}

	// Reject negative token values defensively: malformed provider numbers must never poison confirmed counters.
	if ev.UsageProvided && (ev.InputTokens < 0 || ev.OutputTokens < 0 || ev.TotalTokens < 0 || ev.CachedTokens < 0 || ev.ReasoningTokens < 0) {
		ev.UsageProvided = false
		ev.PartialUsage = false
		if ev.UncertaintyReason == "" {
			ev.UncertaintyReason = "malformed_negative_provider_usage"
		}
		ev.ReconciliationStatus = ReconcileUnknownUsage
	}

	isNonTokenMedia := ev.UsageUnit != "" && ev.UsageUnit != "tokens"
	isPartialConfirmed := ev.UsageProvided && (ev.PartialUsage || ev.ReconciliationStatus == ReconcileConfirmedPartial || ev.UsageState == UsageStateConfirmedPartial)

	if isNonTokenMedia {
		// Non-token media endpoints (e.g. /images/generations) record real attempt/media provenance
		// without fabricating LLM token counts.
		ev.UsageProvided = false
		ev.PartialUsage = false
		ev.InputTokens = 0
		ev.OutputTokens = 0
		ev.TotalTokens = 0
		ev.CachedTokens = 0
		ev.ReasoningTokens = 0
		ev.UncertainTokens = 0
		ev.UsageState = UsageStateNonTokenMedia
		if ev.ReconciliationStatus == "" {
			ev.ReconciliationStatus = ReconcileMediaNonToken
		}
	} else if isPartialConfirmed {
		ev.PartialUsage = true
		ev.UsageState = UsageStateConfirmedPartial
		if ev.TotalTokens == 0 && (ev.InputTokens > 0 || ev.OutputTokens > 0) {
			ev.TotalTokens = ev.InputTokens + ev.OutputTokens
		}
		// Keep confirmed provider tokens strictly disjoint from unconfirmed stage allowance
		// (never double-counting confirmed input or confirmed output into UncertainTokens).
		if ev.UncertainTokens <= 0 {
			var unconfirmed int64
			if ev.InputTokens > 0 && ev.OutputTokens == 0 {
				unconfirmed = int64(ev.ReservedOutputTokens + ev.ReasoningAllowanceTokens)
			} else if ev.OutputTokens > 0 && ev.InputTokens == 0 {
				unconfirmed = int64(ev.EstimatedInputTokens + ev.ReasoningAllowanceTokens)
			} else {
				unconfirmed = int64(ev.ReservedOutputTokens + ev.ReasoningAllowanceTokens)
			}
			if unconfirmed <= 0 {
				unconfirmed = 16
			}
			ev.UncertainTokens = unconfirmed
		}
		if ev.UncertaintyReason == "" {
			ev.UncertaintyReason = "partial_provider_usage_unconfirmed_tail"
		}
		ev.ReconciliationStatus = ReconcileConfirmedPartial
		effectiveAttempt := int64(ev.TotalTokens) + ev.UncertainTokens
		if hadRes && res.Estimated > 0 && effectiveAttempt > res.Estimated {
			ev.ReservationOvershootTokens = effectiveAttempt - res.Estimated
		}
	} else if ev.UsageProvided {
		ev.PartialUsage = false
		ev.UsageState = UsageStateConfirmedComplete
		if ev.TotalTokens == 0 && (ev.InputTokens > 0 || ev.OutputTokens > 0) {
			ev.TotalTokens = ev.InputTokens + ev.OutputTokens
		}
		// Complete confirmed provider usage (including explicit 0) never mixes uncertain estimates.
		ev.UncertainTokens = 0
		if hadRes && res.Estimated > 0 && int64(ev.TotalTokens) > res.Estimated {
			ev.ReservationOvershootTokens = int64(ev.TotalTokens) - res.Estimated
			if ev.ReconciliationStatus == "" {
				ev.ReconciliationStatus = ReconcileConfirmedOvershoot
			}
		} else if ev.ReconciliationStatus == "" {
			ev.ReconciliationStatus = ReconcileConfirmed
		}
	} else {
		// Never write estimated tokens into confirmed provider token counters.
		ev.PartialUsage = false
		ev.InputTokens = 0
		ev.OutputTokens = 0
		ev.TotalTokens = 0
		ev.CachedTokens = 0
		ev.ReasoningTokens = 0

		provenNoInference := ev.ReconciliationStatus == ReconcileHTTPErrorReleased ||
			ev.ReconciliationStatus == ReconcileConnectFailedReleased ||
			ev.ReconciliationStatus == ReconcileProvenNoInference ||
			ev.UsageState == UsageStateProvenNoInference

		if provenNoInference {
			ev.UncertainTokens = 0
			ev.UsageState = UsageStateProvenNoInference
			if ev.ReconciliationStatus == "" {
				ev.ReconciliationStatus = ReconcileProvenNoInference
			}
		} else {
			ev.UsageState = UsageStateUnknownUsage
			if ev.UncertainTokens <= 0 {
				if hadRes && res.Estimated > 0 {
					ev.UncertainTokens = res.Estimated
				} else if ev.ReservedTokens > 0 {
					ev.UncertainTokens = int64(ev.ReservedTokens)
				} else if ev.EstimatedInputTokens > 0 {
					ev.UncertainTokens = int64(ev.EstimatedInputTokens + ev.ReservedOutputTokens + ev.ReasoningAllowanceTokens)
				}
			}
			if ev.UncertaintyReason == "" {
				ev.UncertaintyReason = "missing_provider_usage"
			}
			if ev.ReconciliationStatus == "" {
				ev.ReconciliationStatus = ReconcileEstimatedMissingUsage
			}
		}
	}

	// Track true post-hoc budget overshoot against the root task's limit without clipping numbers.
	if a.taskBudgets != nil {
		if limit := a.taskBudgets[ev.RootTaskID]; limit > 0 {
			var prevEffective int64
			if cur := a.byRootTask[ev.RootTaskID]; cur != nil {
				prevEffective = cur.EffectiveTokens()
			}
			addedEffective := int64(ev.TotalTokens) + ev.UncertainTokens
			newEffective := prevEffective + addedEffective
			if newEffective > limit {
				prevOver := int64(0)
				if prevEffective > limit {
					prevOver = prevEffective - limit
				}
				ev.BudgetOvershootTokens = (newEffective - limit) - prevOver
				if ev.UsageProvided && ev.ReconciliationStatus == ReconcileConfirmed {
					ev.ReconciliationStatus = ReconcileConfirmedOvershoot
				}
			}
		}
	}

	var cost float64
	if a.costs != nil && ev.UsageProvided {
		cost = a.costs.Cost(modelKey, TokenUsage{
			InputTokens:  ev.InputTokens,
			OutputTokens: ev.OutputTokens,
		})
	}
	ev.CostUSD = cost

	if _, ok := a.byModel[modelKey]; !ok {
		a.order = append(a.order, modelKey)
	}
	addUsageToBucket(a.byModel, modelKey, ev, cost)
	addUsageToBucket(a.byRootTask, ev.RootTaskID, ev, cost)
	addUsageToBucket(a.bySession, ev.SessionID, ev, cost)
	addUsageToBucket(a.byRole, ev.CallerRole, ev, cost)
	a.events = append(a.events, ev)
	if len(a.events) > 5000 {
		a.events = a.events[len(a.events)-5000:]
	}
	return cost, true
}

// SetTaskBudget sets a global full-system token ceiling for a root task
// (covering parent, Coding Agent children, subagents, background reviews, and compaction).
func (a *UsageAccumulator) SetTaskBudget(rootTaskID string, maxTokens int64) {
	if a == nil || strings.TrimSpace(rootTaskID) == "" {
		return
	}
	key := strings.TrimSpace(rootTaskID)
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.taskBudgets == nil {
		a.taskBudgets = make(map[string]int64)
	}
	if maxTokens <= 0 {
		delete(a.taskBudgets, key)
		return
	}
	a.taskBudgets[key] = maxTokens
}

// TaskBudget returns the configured max total tokens for rootTaskID (0 if unlimited).
func (a *UsageAccumulator) TaskBudget(rootTaskID string) int64 {
	if a == nil || strings.TrimSpace(rootTaskID) == "" {
		return 0
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.taskBudgets[strings.TrimSpace(rootTaskID)]
}

// RemainingTaskBudget returns remaining available tokens for rootTaskID (-1 if no budget limit is configured).
func (a *UsageAccumulator) RemainingTaskBudget(rootTaskID string) int64 {
	if a == nil || strings.TrimSpace(rootTaskID) == "" {
		return -1
	}
	key := strings.TrimSpace(rootTaskID)
	a.mu.Lock()
	defer a.mu.Unlock()
	limit := a.taskBudgets[key]
	if limit <= 0 {
		return -1
	}
	var used int64
	if t, ok := a.byRootTask[key]; ok {
		used = t.EffectiveTokens()
	}
	rem := limit - (used + a.reserved[key])
	if rem < 0 {
		return 0
	}
	return rem
}

// TaskBudgetStatus returns a complete breakdown of confirmed, uncertain, reserved, remaining, and overshoot tokens.
func (a *UsageAccumulator) TaskBudgetStatus(rootTaskID string) TaskBudgetStatus {
	key := strings.TrimSpace(rootTaskID)
	if a == nil || key == "" {
		return TaskBudgetStatus{RootTaskID: key, RemainingTokens: -1, EnforcementMode: BudgetEnforcementModeHeuristic}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	limit := a.taskBudgets[key]
	var res int64
	if a.reserved != nil {
		res = a.reserved[key]
	}
	var tot UsageTotals
	if ptr, ok := a.byRootTask[key]; ok && ptr != nil {
		tot = *ptr
	}
	effective := tot.EffectiveTokens()
	rem := int64(-1)
	var budgetOvershoot int64
	exceeded := false
	if limit > 0 {
		rem = limit - (effective + res)
		if rem < 0 {
			rem = 0
		}
		if effective > limit {
			budgetOvershoot = effective - limit
		}
		exceeded = (effective + res) >= limit
	}
	if tot.BudgetOvershootTokens > budgetOvershoot {
		budgetOvershoot = tot.BudgetOvershootTokens
	}
	return TaskBudgetStatus{
		RootTaskID:                 key,
		Limit:                      limit,
		ConfirmedTokens:            tot.TotalTokens,
		UncertainTokens:            tot.UncertainTokens,
		EffectiveUsedTokens:        effective,
		ReservedTokens:             res,
		RemainingTokens:            rem,
		BudgetOvershootTokens:      budgetOvershoot,
		ReservationOvershootTokens: tot.ReservationOvershootTokens,
		MissingUsageCalls:          tot.MissingUsageCalls,
		UncertainCalls:             tot.UncertainCalls,
		OvershootCalls:             tot.OvershootCalls,
		FailedAttempts:             tot.FailedAttempts,
		Requests:                   tot.Requests,
		Exceeded:                   exceeded,
		EnforcementMode:            BudgetEnforcementModeHeuristic,
	}
}

// ReserveTaskBudget atomically checks (confirmed + uncertain + in-flight reserved + estimatedTokens <= limit)
// and reserves estimatedTokens under mutex so concurrent parent/child/subagent requests cannot
// jointly overshoot a global budget via check-then-act races.
func (a *UsageAccumulator) ReserveTaskBudget(rootTaskID string, estimatedTokens int64) (reservationID string, used, reserved, limit int64, err error) {
	if a == nil || strings.TrimSpace(rootTaskID) == "" {
		return "", 0, 0, 0, nil
	}
	key := strings.TrimSpace(rootTaskID)
	if estimatedTokens < 0 {
		estimatedTokens = 0
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	limit = a.taskBudgets[key]
	var confirmed, uncertain int64
	if t, ok := a.byRootTask[key]; ok {
		confirmed = t.TotalTokens
		uncertain = t.UncertainTokens
		used = t.EffectiveTokens()
	}
	if a.reserved != nil {
		reserved = a.reserved[key]
	}
	if limit > 0 {
		if used+reserved >= limit || (estimatedTokens > 0 && used+reserved+estimatedTokens > limit) {
			return "", used, reserved, limit, fmt.Errorf(
				"GLOBAL_TOKEN_BUDGET_EXCEEDED: root_task=%s effective_used=%d (confirmed=%d uncertain=%d) reserved=%d requested=%d limit=%d (includes parent, children, subagents, and background tasks)",
				key, used, confirmed, uncertain, reserved, estimatedTokens, limit,
			)
		}
	}
	if estimatedTokens == 0 {
		return "", used, reserved, limit, nil
	}
	if a.reserved == nil {
		a.reserved = make(map[string]int64)
	}
	if a.reservations == nil {
		a.reservations = make(map[string]budgetReservation)
	}
	seq := atomic.AddUint64(&a.resSeq, 1)
	resID := fmt.Sprintf("res_%d_%d", time.Now().UnixNano(), seq)
	a.reserved[key] += estimatedTokens
	a.reservations[resID] = budgetReservation{RootTaskID: key, Estimated: estimatedTokens}
	return resID, used, reserved + estimatedTokens, limit, nil
}

// ReleaseReservation releases an unused pre-dispatch budget reservation (idempotent).
func (a *UsageAccumulator) ReleaseReservation(reservationID string) {
	if a == nil || reservationID == "" {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.reservations == nil {
		return
	}
	res, ok := a.reservations[reservationID]
	if !ok {
		return
	}
	delete(a.reservations, reservationID)
	if a.reserved != nil {
		a.reserved[res.RootTaskID] -= res.Estimated
		if a.reserved[res.RootTaskID] <= 0 {
			delete(a.reserved, res.RootTaskID)
		}
	}
}

// ReservedByRootTask returns currently reserved (in-flight) tokens for rootTaskID.
func (a *UsageAccumulator) ReservedByRootTask(rootTaskID string) int64 {
	if a == nil || strings.TrimSpace(rootTaskID) == "" {
		return 0
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.reserved == nil {
		return 0
	}
	return a.reserved[strings.TrimSpace(rootTaskID)]
}

// CheckTaskBudget checks total full-system token consumption (confirmed + uncertain + in-flight reserved) for rootTaskID against its budget.
func (a *UsageAccumulator) CheckTaskBudget(rootTaskID string) (used, limit int64, exceeded bool) {
	if a == nil || strings.TrimSpace(rootTaskID) == "" {
		return 0, 0, false
	}
	key := strings.TrimSpace(rootTaskID)
	a.mu.Lock()
	defer a.mu.Unlock()
	limit = a.taskBudgets[key]
	if t, ok := a.byRootTask[key]; ok {
		used = t.EffectiveTokens()
	}
	if a.reserved != nil {
		used += a.reserved[key]
	}
	if limit > 0 && used >= limit {
		return used, limit, true
	}
	return used, limit, false
}

// TotalsByRootTask returns full-system aggregated totals for a root task.
func (a *UsageAccumulator) TotalsByRootTask(rootTaskID string) UsageTotals {
	if a == nil {
		return UsageTotals{}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if t, ok := a.byRootTask[strings.TrimSpace(rootTaskID)]; ok {
		return *t
	}
	return UsageTotals{}
}

// TotalsBySession returns aggregated usage keyed by session ID.
func (a *UsageAccumulator) TotalsBySession() map[string]UsageTotals {
	if a == nil {
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make(map[string]UsageTotals, len(a.bySession))
	for k, v := range a.bySession {
		out[k] = *v
	}
	return out
}

// TotalsByRole returns aggregated usage keyed by caller role.
func (a *UsageAccumulator) TotalsByRole() map[string]UsageTotals {
	if a == nil {
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make(map[string]UsageTotals, len(a.byRole))
	for k, v := range a.byRole {
		out[k] = *v
	}
	return out
}

// Events returns a copy of recorded usage events.
func (a *UsageAccumulator) Events() []UsageRecord {
	if a == nil {
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]UsageRecord(nil), a.events...)
}

// [UsageAccumulator.Record] Tác dụng: Ghi nhận lịch sử / số liệu record | Gọi tới: Cost, u.Total.
func (a *UsageAccumulator) Record(model string, u TokenUsage) float64 {
	key := strings.TrimSpace(model)
	if key == "" {
		key = "unknown"
	}
	var cost float64
	if a.costs != nil {
		cost = a.costs.Cost(key, u)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.byModel == nil {
		a.byModel = make(map[string]*UsageTotals)
	}
	totals, ok := a.byModel[key]
	if !ok {
		totals = &UsageTotals{}
		a.byModel[key] = totals
		a.order = append(a.order, key)
	}
	totals.Requests++
	totals.InputTokens += int64(u.InputTokens)
	totals.OutputTokens += int64(u.OutputTokens)
	totals.TotalTokens += int64(u.Total())
	totals.CostUSD += cost
	return cost
}

// [UsageAccumulator.Hydrate] Tác dụng: Xử lý nghiệp vụ hydrate | Gọi tới: Cost.
func (a *UsageAccumulator) Hydrate(model string, inputTokens, outputTokens, totalTokens int64, requests int) {
	key := strings.TrimSpace(model)
	if key == "" {
		key = "unknown"
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.byModel == nil {
		a.byModel = make(map[string]*UsageTotals)
	}
	totals, ok := a.byModel[key]
	if !ok {
		totals = &UsageTotals{}
		a.byModel[key] = totals
		a.order = append(a.order, key)
	}
	totals.Requests += requests
	totals.InputTokens += inputTokens
	totals.OutputTokens += outputTokens
	totals.TotalTokens += totalTokens
	if a.costs != nil {
		totals.CostUSD += a.costs.Cost(key, TokenUsage{
			InputTokens:  int(inputTokens),
			OutputTokens: int(outputTokens),
		})
	}
}

// [UsageAccumulator.ModelTotals] Tác dụng: Xử lý nghiệp vụ Model AI totals | Tệp: internal/agent/billing/usage.go.
func (a *UsageAccumulator) ModelTotals(model string) (UsageTotals, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if totals, ok := a.byModel[strings.TrimSpace(model)]; ok {
		return *totals, true
	}
	return UsageTotals{}, false
}

// [UsageAccumulator.Snapshot] Tác dụng: Xử lý nghiệp vụ snapshot | Tệp: internal/agent/billing/usage.go.
func (a *UsageAccumulator) Snapshot() map[string]UsageTotals {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make(map[string]UsageTotals, len(a.byModel))
	for model, totals := range a.byModel {
		out[model] = *totals
	}
	return out
}

// [UsageAccumulator.GrandTotal] Tác dụng: Xử lý nghiệp vụ grand total | Tệp: internal/agent/billing/usage.go.
func (a *UsageAccumulator) GrandTotal() UsageTotals {
	a.mu.Lock()
	defer a.mu.Unlock()
	var total UsageTotals
	for _, totals := range a.byModel {
		total.Requests += totals.Requests
		total.MediaRequests += totals.MediaRequests
		total.MediaUnits += totals.MediaUnits
		total.InputTokens += totals.InputTokens
		total.OutputTokens += totals.OutputTokens
		total.TotalTokens += totals.TotalTokens
		total.CachedTokens += totals.CachedTokens
		total.ReasoningTokens += totals.ReasoningTokens
		total.UncertainTokens += totals.UncertainTokens
		total.UncertainCalls += totals.UncertainCalls
		total.ReservationOvershootTokens += totals.ReservationOvershootTokens
		total.BudgetOvershootTokens += totals.BudgetOvershootTokens
		total.OvershootCalls += totals.OvershootCalls
		total.FailedAttempts += totals.FailedAttempts
		total.MissingUsageCalls += totals.MissingUsageCalls
		total.TotalLatencyMs += totals.TotalLatencyMs
		total.CostUSD += totals.CostUSD
	}
	return total
}

// [UsageAccumulator.Reset] Tác dụng: Đặt lại trạng thái reset | Tệp: internal/agent/billing/usage.go.
func (a *UsageAccumulator) Reset() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.byModel = make(map[string]*UsageTotals)
	a.byRootTask = make(map[string]*UsageTotals)
	a.bySession = make(map[string]*UsageTotals)
	a.byRole = make(map[string]*UsageTotals)
	a.taskBudgets = make(map[string]int64)
	a.reserved = make(map[string]int64)
	a.reservations = make(map[string]budgetReservation)
	a.seenCorrelation = make(map[string]struct{})
	a.events = nil
	a.order = nil
}
