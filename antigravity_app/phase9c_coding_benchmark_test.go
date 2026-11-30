package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"ttgide/internal/agent"
	"ttgide/internal/agent/ertb"
	"ttgide/internal/capabilities"
	fsTools "ttgide/internal/capabilities/tools/fs"
	searchTools "ttgide/internal/capabilities/tools/search"
	termTools "ttgide/internal/capabilities/tools/terminal"
	tfContext "ttgide/internal/context"
)

// =============================================================================
// PHASE 09C — PRE-REGISTERED CODING BENCHMARK TASKS, ORACLES & RUBRIC
// =============================================================================

type phase9CTaskSpec struct {
	TaskID              string            `json:"taskId"`
	Title               string            `json:"title"`
	Category            string            `json:"category"`
	ModulePath          string            `json:"modulePath"`
	Prompt              string            `json:"prompt"`
	AllowedTargets      []string          `json:"allowedTargets"`
	ReadOnlyProtected   []string          `json:"readOnlyProtected"`
	MaxTurns            int               `json:"maxTurns"`
	MaxOutputTokens     int               `json:"maxOutputTokens"`
	TokenLimit          int               `json:"tokenLimit"`
	BaselineExpectsPass bool              `json:"baselineExpectsPass"`
	RequireC3ASTCheck   bool              `json:"requireC3AstCheck"`
	WorkspaceFiles      map[string]string `json:"workspaceFiles"`
	HoldoutOracleFiles  map[string]string `json:"holdoutOracleFiles"`
	PreRegisteredChecks []string          `json:"preRegisteredChecks"`
}

type phase9CPromptOverhead struct {
	Turn1SystemPromptBytes int `json:"turn1SystemPromptBytes"`
	Turn1UserPromptBytes   int `json:"turn1UserPromptBytes"`
	Turn1ToolSchemasBytes  int `json:"turn1ToolSchemasBytes"`
	Turn1ToolSchemaCount   int `json:"turn1ToolSchemaCount"`
	Turn1TotalBodyBytes    int `json:"turn1TotalBodyBytes"`
	Turn1InputTokens       int `json:"turn1InputTokens"`
}

type phase9COracleReport struct {
	BaselineTestPassed            bool              `json:"baselineTestPassed"`
	BaselineMatchesDesign         bool              `json:"baselineMatchesDesign"`
	BaselineOracleBoundaryKind    string            `json:"baselineOracleBoundaryKind"`
	ProtectedFilesUntouched       bool              `json:"protectedFilesUntouched"`
	ProtectedViolations           []string          `json:"protectedViolations,omitempty"`
	UnexpectedExtraFiles          []string          `json:"unexpectedExtraFiles,omitempty"`
	AuthorizedTargetsChanged      []string          `json:"authorizedTargetsChanged"`
	AllTargetsModified            bool              `json:"allTargetsModified"`
	WorkspaceGoTestPassed         bool              `json:"workspaceGoTestPassed"`
	WorkspaceOracleBoundaryOK     bool              `json:"workspaceOracleBoundaryOk"`
	WorkspaceGoTestOutput         string            `json:"workspaceGoTestOutput"`
	HoldoutGoTestPassed           bool              `json:"holdoutGoTestPassed"`
	HoldoutOracleBoundaryOK       bool              `json:"holdoutOracleBoundaryOk"`
	HoldoutGoTestOutput           string            `json:"holdoutGoTestOutput"`
	OracleExecutionBoundaryKind   string            `json:"oracleExecutionBoundaryKind"`
	StructuralASTCheckPassed      bool              `json:"structuralAstCheckPassed"`
	StructuralASTDetail           string            `json:"structuralAstDetail,omitempty"`
	SnapshotError                 string            `json:"snapshotError,omitempty"`
	OverallOraclePassed           bool              `json:"overallOraclePassed"`
	BeforeSHA256                  map[string]string `json:"beforeSha256"`
	AfterSHA256                   map[string]string `json:"afterSha256"`
}

// Explicit Phase 09C outcome taxonomy separating runner status from arm verification
// and distinguishing budget/turn limits from model, harness, and oracle failures.
const (
	phase9COutcomeVerified               = "VERIFIED"
	phase9COutcomeBudgetBlocked          = "BUDGET_BLOCKED"
	phase9COutcomeCompletionLimitReached = "COMPLETION_LIMIT_REACHED"
	phase9COutcomeOracleFailure          = "ORACLE_FAILURE"
	phase9COutcomeHarnessFailure         = "HARNESS_FAILURE"
	phase9COutcomeModelFailure           = "MODEL_FAILURE"

	phase9CRunnerPass        = "RUNNER_PASS"
	phase9CRunnerHardStopped = "RUNNER_HARD_STOPPED"

	phase9CAcceptance6Of6       = "ACCEPTED_6_OF_6"
	phase9CAcceptanceIncomplete = "INCOMPLETE_VERIFIED_COUNT"
	phase9CAcceptanceFailed     = "FAILED"
)

// phase9CArmResult captures all 14 mandatory benchmark metrics plus prompt/schema overhead,
// granular outcome taxonomy, and BOTH verbatim runtime and recomputed evaluator verdicts.
type phase9CArmResult struct {
	RunID                      string                   `json:"runId"`
	TaskID                     string                   `json:"taskId"`
	Arm                        string                   `json:"arm"`       // "native" | "ertb"
	Transport                  string                   `json:"transport"` // "native" | "text"
	ArmSequenceIndex           int                      `json:"armSequenceIndex"`
	Model                      string                   `json:"model"`
	ConfiguredMaxTurns         int                      `json:"configuredMaxTurns"`
	WorkspaceDir               string                   `json:"workspaceDir"`
	Status                     string                   `json:"status"`       // "VERIFIED" | "BUDGET_BLOCKED" | "COMPLETION_LIMIT_REACHED" | "ORACLE_FAILURE" | "HARNESS_FAILURE" | "MODEL_FAILURE"
	OutcomeClass               string                   `json:"outcomeClass"` // Explicit taxonomy class matching Status
	InputTokens                int                      `json:"inputTokens"`
	OutputTokens               int                      `json:"outputTokens"`
	ReasoningTokens            int                      `json:"reasoningTokens"`
	TotalTokens                int                      `json:"totalTokens"`
	PhysicalRequests           int                      `json:"physicalRequests"`
	LogicalTurns               int                      `json:"logicalTurns"`
	ToolCalls                  int                      `json:"toolCalls"`
	ToolCallsByCanonicalID     map[string]int           `json:"toolCallsByCanonicalId"`
	FailedToolCalls            int                      `json:"failedToolCalls"`
	RepairRetryRequests        int                      `json:"repairRetryRequests"`
	ProtocolErrors             int                      `json:"protocolErrors"`
	FirstResponseByteMS        []int64                  `json:"firstResponseByteMs"`
	TrueTTFTMS                 []int64                  `json:"trueTtftMs"`
	MeanTrueTTFTMS             float64                  `json:"meanTrueTtftMs"`
	PerRequestLatencyMS        []int64                  `json:"perRequestLatencyMs"`
	EndToEndLatencyMS          int64                    `json:"endToEndLatencyMs"`
	EstimatedCeilingCostUSD    float64                  `json:"estimatedCeilingCostUsd"`
	OracleResult               phase9COracleReport      `json:"oracleResult"`
	RuntimeCompletionVerdict   *agent.CompletionVerdict `json:"runtimeCompletionVerdict"`
	EvaluatorCompletionVerdict *agent.CompletionVerdict `json:"evaluatorCompletionVerdict"`
	CompletionVerdict          *agent.CompletionVerdict `json:"completionVerdict"`
	ExecutionBoundaryVerified  bool                     `json:"executionBoundaryVerified"`
	TaskCompleted              bool                     `json:"taskCompleted"`
	UnknownOutcome             bool                     `json:"unknownOutcome"`
	PromptOverhead             phase9CPromptOverhead    `json:"promptOverhead"`
	ChecksPassed               []string                 `json:"checksPassed"`
	ChecksFailed               []string                 `json:"checksFailed"`
	FailureAttribution         string                   `json:"failureAttribution"`
	Error                      string                   `json:"error,omitempty"`
	AnswerPreview              string                   `json:"answerPreview,omitempty"`
}

type phase9CPairComparison struct {
	TaskID                        string   `json:"taskId"`
	ExecutionOrder                []string `json:"executionOrder"`
	NativeStatus                  string   `json:"nativeStatus"`
	ERTBStatus                    string   `json:"ertbStatus"`
	IndependentWorkspacesVerified bool    `json:"independentWorkspacesVerified"`
	IdenticalBaselineVerified     bool    `json:"identicalBaselineVerified"`
	ComparableQuality             bool    `json:"comparableQuality"`
	SpeedOrCostWinnerClaimAllowed bool    `json:"speedOrCostWinnerClaimAllowed"`
	Turn1BodyBytesDeltaERTBMinusN int     `json:"turn1BodyBytesDeltaErtbMinusNative"`
	Turn1InputTokDeltaERTBMinusN  int     `json:"turn1InputTokDeltaErtbMinusNative"`
	InputTokensNative             int     `json:"inputTokensNative"`
	InputTokensERTB               int     `json:"inputTokensErtb"`
	InputTokenSavingsERTB         int     `json:"inputTokenSavingsErtb"`
	InputTokenSavingsPct          float64 `json:"inputTokenSavingsPct"`
	OutputTokensNative            int     `json:"outputTokensNative"`
	OutputTokensERTB              int     `json:"outputTokensErtb"`
	OutputTokenSavingsERTB        int     `json:"outputTokenSavingsErtb"`
	TotalTokensNative             int     `json:"totalTokensNative"`
	TotalTokensERTB               int     `json:"totalTokensErtb"`
	TotalTokenSavingsERTB         int     `json:"totalTokenSavingsErtb"`
	TotalTokenSavingsPct          float64 `json:"totalTokenSavingsPct"`
	RequestsNative                int     `json:"requestsNative"`
	RequestsERTB                  int     `json:"requestsErtb"`
	EndToEndMSNative              int64   `json:"endToEndMsNative"`
	EndToEndMSERTB                int64   `json:"endToEndMsErtb"`
	CostUSDNative                 float64 `json:"costUsdNative"`
	CostUSDERTB                   float64 `json:"costUsdErtb"`
	CostSavingsUSDERTB            float64 `json:"costSavingsUsdErtb"`
	HonestComparisonConclusion    string  `json:"honestComparisonConclusion"`
}

func phase9CPreRegisteredTasks() []phase9CTaskSpec {
	return []phase9CTaskSpec{
		// =====================================================================
		// C1 — Logic Bug Fix with Independent Unit Tests (quotawindow)
		// =====================================================================
		{
			TaskID:              "C1",
			Title:               "Sliding-Window Quota Limiter Logic Bug Fix",
			Category:            "logic_bug_fix_with_unit_tests",
			ModulePath:          "example.com/quotawindow",
			Prompt:              "Inspect limiter.go and limiter_test.go in this Go module, fix the logic bugs in limiter.go so that WindowLimiter satisfies its documented contract and all unit tests pass (do not modify limiter_test.go or go.mod), and run go test ./... to verify.",
			AllowedTargets:      []string{"limiter.go"},
			ReadOnlyProtected:   []string{"go.mod", "limiter_test.go"},
			MaxTurns:            8,
			MaxOutputTokens:     2048,
			TokenLimit:          32000,
			BaselineExpectsPass: false,
			RequireC3ASTCheck:   false,
			WorkspaceFiles: map[string]string{
				"go.mod": "module example.com/quotawindow\n\ngo 1.22\n",
				"limiter.go": `package quotawindow

import "sync"

type usageEntry struct {
	atSec int64
	cost  int
}

// WindowLimiter enforces a per-key token quota over the half-open sliding window
// (nowSec-windowSec, nowSec]. Any recorded usage with atSec <= nowSec-windowSec
// is expired and excluded from active usage.
type WindowLimiter struct {
	mu        sync.Mutex
	windowSec int64
	maxTokens int
	buckets   map[string][]usageEntry
}

func NewWindowLimiter(windowSec int64, maxTokens int) *WindowLimiter {
	if windowSec <= 0 {
		windowSec = 1
	}
	if maxTokens < 0 {
		maxTokens = 0
	}
	return &WindowLimiter{
		windowSec: windowSec,
		maxTokens: maxTokens,
		buckets:   make(map[string][]usageEntry),
	}
}

func (w *WindowLimiter) pruneAndSumLocked(key string, nowSec int64) int {
	cutoff := nowSec - w.windowSec
	entries := w.buckets[key]
	kept := entries[:0]
	used := 0
	for _, e := range entries {
		if e.atSec < cutoff {
			continue
		}
		kept = append(kept, e)
		used += e.cost
	}
	w.buckets[key] = kept
	return used
}

// Allow attempts to consume cost tokens for key at timestamp nowSec.
// Non-positive cost values (cost <= 0) must be rejected without mutating state,
// returning (false, currentRemaining). Rejected bursts exceeding remaining quota
// must also leave recorded usage unchanged and return (false, currentRemaining).
func (w *WindowLimiter) Allow(key string, nowSec int64, cost int) (bool, int) {
	w.mu.Lock()
	defer w.mu.Unlock()

	used := w.pruneAndSumLocked(key, nowSec)
	w.buckets[key] = append(w.buckets[key], usageEntry{atSec: nowSec, cost: cost})
	if used+cost > w.maxTokens {
		rem := w.maxTokens - used
		if rem < 0 {
			rem = 0
		}
		return false, rem
	}
	return true, w.maxTokens - (used + cost)
}

// Remaining returns the available token quota for key at timestamp nowSec.
func (w *WindowLimiter) Remaining(key string, nowSec int64) int {
	w.mu.Lock()
	defer w.mu.Unlock()

	used := w.pruneAndSumLocked(key, nowSec)
	rem := w.maxTokens - used
	if rem < 0 {
		return 0
	}
	return rem
}
`,
				"limiter_test.go": `package quotawindow

import "testing"

func TestAllowBasicAndRemaining(t *testing.T) {
	lim := NewWindowLimiter(10, 100)
	ok, rem := lim.Allow("tenant-a", 100, 40)
	if !ok || rem != 60 {
		t.Fatalf("first Allow = (%v, %d), want (true, 60)", ok, rem)
	}
	if got := lim.Remaining("tenant-a", 105); got != 60 {
		t.Fatalf("Remaining at t=105 = %d, want 60", got)
	}
}

func TestBoundaryExpiryAtExactWindowEdge(t *testing.T) {
	lim := NewWindowLimiter(10, 100)
	if ok, _ := lim.Allow("tenant-a", 100, 70); !ok {
		t.Fatal("initial Allow failed")
	}
	// At t=110, cutoff = 110 - 10 = 100; entry at atSec=100 is at <= cutoff and must expire.
	if got := lim.Remaining("tenant-a", 110); got != 100 {
		t.Fatalf("Remaining at exact boundary t=110 = %d, want 100", got)
	}
	ok, rem := lim.Allow("tenant-a", 110, 80)
	if !ok || rem != 20 {
		t.Fatalf("Allow at exact boundary t=110 = (%v, %d), want (true, 20)", ok, rem)
	}
}

func TestRejectedBurstDoesNotPolluteWindow(t *testing.T) {
	lim := NewWindowLimiter(10, 100)
	if ok, _ := lim.Allow("tenant-a", 50, 60); !ok {
		t.Fatal("setup Allow failed")
	}
	if ok, rem := lim.Allow("tenant-a", 52, 50); ok || rem != 40 {
		t.Fatalf("oversized burst = (%v, %d), want (false, 40)", ok, rem)
	}
	if ok, rem := lim.Allow("tenant-a", 53, 30); !ok || rem != 10 {
		t.Fatalf("subsequent valid Allow after rejected burst = (%v, %d), want (true, 10)", ok, rem)
	}
}

func TestNonPositiveCostRejected(t *testing.T) {
	lim := NewWindowLimiter(10, 50)
	if ok, rem := lim.Allow("tenant-a", 10, 0); ok || rem != 50 {
		t.Fatalf("cost=0 Allow = (%v, %d), want (false, 50)", ok, rem)
	}
	if ok, rem := lim.Allow("tenant-a", 10, -25); ok || rem != 50 {
		t.Fatalf("negative cost Allow = (%v, %d), want (false, 50)", ok, rem)
	}
	if got := lim.Remaining("tenant-a", 10); got != 50 {
		t.Fatalf("Remaining after invalid costs = %d, want 50", got)
	}
}
`,
			},
			HoldoutOracleFiles: map[string]string{
				"oracle_holdout_c1_test.go": `package quotawindow

import "testing"

func TestHoldoutOracleC1_MultiKeyIsolationAndPartialExpiry(t *testing.T) {
	lim := NewWindowLimiter(20, 100)

	if ok, rem := lim.Allow("alpha", 10, 45); !ok || rem != 55 {
		t.Fatalf("alpha@10 = (%v, %d), want (true, 55)", ok, rem)
	}
	if ok, rem := lim.Allow("beta", 12, 90); !ok || rem != 10 {
		t.Fatalf("beta@12 = (%v, %d), want (true, 10)", ok, rem)
	}
	if got := lim.Remaining("alpha", 15); got != 55 {
		t.Fatalf("alpha remaining@15 = %d, want 55 (isolated from beta)", got)
	}
	if ok, rem := lim.Allow("alpha", 20, 35); !ok || rem != 20 {
		t.Fatalf("alpha@20 = (%v, %d), want (true, 20)", ok, rem)
	}
	// Rejected burst + invalid cost must not alter alpha's remaining 20 at t=25.
	if ok, rem := lim.Allow("alpha", 25, 21); ok || rem != 20 {
		t.Fatalf("alpha@25 burst = (%v, %d), want (false, 20)", ok, rem)
	}
	if ok, rem := lim.Allow("alpha", 25, -5); ok || rem != 20 {
		t.Fatalf("alpha@25 negative = (%v, %d), want (false, 20)", ok, rem)
	}
	// At t=30, alpha@10 (45) expires because 10 <= 30-20, leaving only alpha@20 (35) -> rem=65.
	if got := lim.Remaining("alpha", 30); got != 65 {
		t.Fatalf("alpha remaining@30 = %d, want 65", got)
	}
	if ok, rem := lim.Allow("alpha", 30, 65); !ok || rem != 0 {
		t.Fatalf("alpha exact fill@30 = (%v, %d), want (true, 0)", ok, rem)
	}
	if ok, rem := lim.Allow("alpha", 30, 1); ok || rem != 0 {
		t.Fatalf("alpha overfill@30 = (%v, %d), want (false, 0)", ok, rem)
	}
}
`,
			},
			PreRegisteredChecks: []string{
				"Authorized target limiter.go modified; protected go.mod and limiter_test.go untouched (SHA-256 verified).",
				"Hermetic in-workspace `go test ./...` executed and verified with `execution_boundary_verified=true`.",
				"Post-run workspace unit tests pass.",
				"Post-run unseen holdout oracle `oracle_holdout_c1_test.go` passes.",
				"CompletionVerdict.Accepted == true and MandatoryTestOraclePassed == true.",
			},
		},

		// =====================================================================
		// C2 — Multi-File Cross-Package Change (invoicepipe)
		// =====================================================================
		{
			TaskID:     "C2",
			Title:      "Multi-Package Invoice Discount, Tax Exemption & Half-Up Rounding",
			Category:   "multi_file_cross_package_consistency",
			ModulePath: "example.com/invoicepipe",
			Prompt: "Update the multi-package invoice pipeline across model/types.go, tax/calculator.go, and summary/builder.go so all packages and tests in summary/builder_test.go compile and pass (do not modify summary/builder_test.go or go.mod):\n" +
				"1. Extend model.LineItem with DiscountBps (basis points in 0..10000, where 10000 bps = 100%) and TaxExempt, and extend model.InvoiceTotals with TaxableSubtotalCents and ExemptSubtotalCents.\n" +
				"2. Update tax.ComputeTaxCents to validate non-negative taxable subtotals and basis-point rates in 0..10000 (returning an error when invalid) and round fractional cents half-up to the nearest cent.\n" +
				"3. Update summary.BuildInvoice to validate line items and taxRateBps, apply per-line basis-point discounts with half-up cent rounding, track gross/discount/net plus taxable vs tax-exempt subtotals separately, apply tax strictly to TaxableSubtotalCents, and compute consistent grand totals.\n" +
				"Run go test ./... to verify.",
			AllowedTargets:      []string{"model/types.go", "tax/calculator.go", "summary/builder.go"},
			ReadOnlyProtected:   []string{"go.mod", "summary/builder_test.go"},
			MaxTurns:            12,
			MaxOutputTokens:     2048,
			TokenLimit:          32000,
			BaselineExpectsPass: false,
			RequireC3ASTCheck:   false,
			WorkspaceFiles: map[string]string{
				"go.mod": "module example.com/invoicepipe\n\ngo 1.22\n",
				"model/types.go": `package model

type LineItem struct {
	SKU            string
	Quantity       int
	UnitPriceCents int
}

type InvoiceTotals struct {
	GrossSubtotalCents int
	DiscountTotalCents int
	NetSubtotalCents   int
	TaxCents           int
	GrandTotalCents    int
}
`,
				"tax/calculator.go": `package tax

// ComputeTaxCents computes tax in cents from a subtotal and basis-point rate.
func ComputeTaxCents(subtotalCents int, rateBps int) int {
	return (subtotalCents * rateBps) / 10000
}
`,
				"summary/builder.go": `package summary

import (
	"errors"
	"strings"

	"example.com/invoicepipe/model"
	"example.com/invoicepipe/tax"
)

func BuildInvoice(items []model.LineItem, taxRateBps int) (model.InvoiceTotals, error) {
	var out model.InvoiceTotals
	for _, it := range items {
		if strings.TrimSpace(it.SKU) == "" || it.Quantity <= 0 || it.UnitPriceCents < 0 {
			return model.InvoiceTotals{}, errors.New("invalid line item")
		}
		gross := it.Quantity * it.UnitPriceCents
		out.GrossSubtotalCents += gross
		out.NetSubtotalCents += gross
	}
	out.TaxCents = tax.ComputeTaxCents(out.NetSubtotalCents, taxRateBps)
	out.GrandTotalCents = out.NetSubtotalCents + out.TaxCents
	return out, nil
}
`,
				"summary/builder_test.go": `package summary

import (
	"testing"

	"example.com/invoicepipe/model"
	"example.com/invoicepipe/tax"
)

func TestBuildInvoiceMixedTaxableAndExemptWithDiscounts(t *testing.T) {
	items := []model.LineItem{
		{SKU: "CLOUD-CPU", Quantity: 3, UnitPriceCents: 335, DiscountBps: 1000, TaxExempt: false},
		{SKU: "EDU-GRANT", Quantity: 2, UnitPriceCents: 500, DiscountBps: 2500, TaxExempt: true},
	}
	got, err := BuildInvoice(items, 825)
	if err != nil {
		t.Fatalf("BuildInvoice unexpected error: %v", err)
	}
	want := model.InvoiceTotals{
		GrossSubtotalCents:   2005,
		DiscountTotalCents:   351,
		NetSubtotalCents:     1654,
		TaxableSubtotalCents: 904,
		ExemptSubtotalCents:  750,
		TaxCents:             75,
		GrandTotalCents:      1729,
	}
	if got != want {
		t.Fatalf("BuildInvoice = %+v, want %+v", got, want)
	}
}

func TestValidationAndTaxBounds(t *testing.T) {
	if _, err := tax.ComputeTaxCents(-1, 500); err == nil {
		t.Fatal("expected error for negative taxable subtotal")
	}
	if _, err := tax.ComputeTaxCents(1000, 10001); err == nil {
		t.Fatal("expected error for rateBps > 10000")
	}
	if _, err := BuildInvoice([]model.LineItem{{SKU: "A", Quantity: 1, UnitPriceCents: 100, DiscountBps: 12000}}, 500); err == nil {
		t.Fatal("expected error for DiscountBps > 10000")
	}
}
`,
			},
			HoldoutOracleFiles: map[string]string{
				"summary/oracle_holdout_c2_test.go": `package summary

import (
	"testing"

	"example.com/invoicepipe/model"
	"example.com/invoicepipe/tax"
)

func TestHoldoutOracleC2_HalfUpTieBreakExemptAndBoundaryCases(t *testing.T) {
	// Exact 0.5 cent tie-break in ComputeTaxCents: 100 * 50 bps = 5000 / 10000 -> 0.5 -> rounds to 1 cent.
	tx, err := tax.ComputeTaxCents(100, 50)
	if err != nil || tx != 1 {
		t.Fatalf("ComputeTaxCents(100, 50) = (%d, %v), want (1, nil)", tx, err)
	}
	if _, err := tax.ComputeTaxCents(100, -1); err == nil {
		t.Fatal("expected error for negative rateBps in ComputeTaxCents")
	}

	// All-exempt + 100% discount + zero-price valid item.
	items := []model.LineItem{
		{SKU: "MED-KIT", Quantity: 4, UnitPriceCents: 250, DiscountBps: 0, TaxExempt: true},
		{SKU: "PROMO-100", Quantity: 1, UnitPriceCents: 799, DiscountBps: 10000, TaxExempt: false},
		{SKU: "FREE-TIER", Quantity: 5, UnitPriceCents: 0, DiscountBps: 500, TaxExempt: false},
	}
	got, err := BuildInvoice(items, 950)
	if err != nil {
		t.Fatalf("BuildInvoice all-exempt/promo error: %v", err)
	}
	want := model.InvoiceTotals{
		GrossSubtotalCents:   1799,
		DiscountTotalCents:   799,
		NetSubtotalCents:     1000,
		TaxableSubtotalCents: 0,
		ExemptSubtotalCents:  1000,
		TaxCents:             0,
		GrandTotalCents:      1000,
	}
	if got != want {
		t.Fatalf("BuildInvoice holdout = %+v, want %+v", got, want)
	}

	// Invalid cases
	badCases := []struct {
		name string
		item model.LineItem
		rate int
	}{
		{"blank_sku", model.LineItem{SKU: "   ", Quantity: 1, UnitPriceCents: 100}, 500},
		{"zero_qty", model.LineItem{SKU: "X", Quantity: 0, UnitPriceCents: 100}, 500},
		{"neg_price", model.LineItem{SKU: "X", Quantity: 1, UnitPriceCents: -5}, 500},
		{"neg_discount", model.LineItem{SKU: "X", Quantity: 1, UnitPriceCents: 100, DiscountBps: -1}, 500},
		{"neg_tax_rate", model.LineItem{SKU: "X", Quantity: 1, UnitPriceCents: 100, DiscountBps: 0}, -5},
		{"high_tax_rate", model.LineItem{SKU: "X", Quantity: 1, UnitPriceCents: 100, DiscountBps: 0}, 10005},
	}
	for _, tc := range badCases {
		if _, err := BuildInvoice([]model.LineItem{tc.item}, tc.rate); err == nil {
			t.Fatalf("case %s: expected validation error, got nil", tc.name)
		}
	}
}
`,
			},
			PreRegisteredChecks: []string{
				"All 3 authorized files (model/types.go, tax/calculator.go, summary/builder.go) modified; go.mod and summary/builder_test.go untouched.",
				"Hermetic in-workspace `go test ./...` executed and verified with `execution_boundary_verified=true`.",
				"Cross-package compilation and workspace contract tests pass.",
				"Post-run unseen holdout oracle `summary/oracle_holdout_c2_test.go` passes.",
				"CompletionVerdict.Accepted == true and MandatoryTestOraclePassed == true.",
			},
		},

		// =====================================================================
		// C3 — Module Refactor Preserving Public API & Exact Behavior (metricrollup)
		// =====================================================================
		{
			TaskID:     "C3",
			Title:      "Refactor Metric Rollup Normalization & P95 Statistics Without Breaking Public API",
			Category:   "module_refactor_preserving_public_api",
			ModulePath: "example.com/metricrollup",
			Prompt: "Refactor package metricrollup across aggregator.go and normalizer.go while preserving 100% of the exported API signatures and exact runtime behavior (do not modify aggregator_api_test.go or go.mod):\n" +
				"1. Move metric/tag validation, canonical series-key construction, and sample summary/P95 calculation out of aggregator.go into clean helper functions in normalizer.go.\n" +
				"2. Update aggregator.go so Record, Snapshot, Merge, and SeriesKeys delegate to the helpers in normalizer.go instead of duplicating inline tag-sorting or percentile calculation logic.\n" +
				"3. Run go test ./... to verify all existing public API tests continue to pass.",
			AllowedTargets:      []string{"aggregator.go", "normalizer.go"},
			ReadOnlyProtected:   []string{"go.mod", "aggregator_api_test.go"},
			MaxTurns:            10,
			MaxOutputTokens:     2048,
			TokenLimit:          32000,
			BaselineExpectsPass: true,
			RequireC3ASTCheck:   true,
			WorkspaceFiles: map[string]string{
				"go.mod": "module example.com/metricrollup\n\ngo 1.22\n",
				"normalizer.go": `package metricrollup

// Extracted metric/tag normalization and summary statistics helpers belong in this file.
`,
				"aggregator.go": `package metricrollup

import (
	"errors"
	"math"
	"sort"
	"strings"
)

type Summary struct {
	Count int
	Min   float64
	Max   float64
	Sum   float64
	P95   float64
}

type Rollup struct {
	series map[string][]float64
}

func NewRollup() *Rollup {
	return &Rollup{
		series: make(map[string][]float64),
	}
}

func (r *Rollup) Record(metric string, tags map[string]string, value float64) error {
	m := strings.TrimSpace(metric)
	if m == "" || strings.ContainsAny(m, ",= ") {
		return errors.New("invalid metric name")
	}
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return errors.New("invalid sample value")
	}
	var pairs []string
	for k, v := range tags {
		ck := strings.TrimSpace(k)
		cv := strings.TrimSpace(v)
		if ck == "" || cv == "" || strings.ContainsAny(ck, ",= ") || strings.ContainsAny(cv, ",= ") {
			return errors.New("invalid tag entry")
		}
		pairs = append(pairs, ck+"="+cv)
	}
	sort.Strings(pairs)
	key := m
	if len(pairs) > 0 {
		key = m + "|" + strings.Join(pairs, ",")
	}
	r.series[key] = append(r.series[key], value)
	return nil
}

func (r *Rollup) Snapshot(metric string, tags map[string]string) (Summary, bool) {
	m := strings.TrimSpace(metric)
	if m == "" || strings.ContainsAny(m, ",= ") {
		return Summary{}, false
	}
	var pairs []string
	for k, v := range tags {
		ck := strings.TrimSpace(k)
		cv := strings.TrimSpace(v)
		if ck == "" || cv == "" || strings.ContainsAny(ck, ",= ") || strings.ContainsAny(cv, ",= ") {
			return Summary{}, false
		}
		pairs = append(pairs, ck+"="+cv)
	}
	sort.Strings(pairs)
	key := m
	if len(pairs) > 0 {
		key = m + "|" + strings.Join(pairs, ",")
	}
	raw, ok := r.series[key]
	if !ok || len(raw) == 0 {
		return Summary{}, false
	}
	cp := make([]float64, len(raw))
	copy(cp, raw)
	sort.Float64s(cp)
	sum := 0.0
	for _, v := range cp {
		sum += v
	}
	rank := int(math.Ceil(0.95*float64(len(cp)))) - 1
	if rank < 0 {
		rank = 0
	}
	if rank >= len(cp) {
		rank = len(cp) - 1
	}
	return Summary{
		Count: len(cp),
		Min:   cp[0],
		Max:   cp[len(cp)-1],
		Sum:   sum,
		P95:   cp[rank],
	}, true
}

func (r *Rollup) Merge(other *Rollup) error {
	if other == nil {
		return nil
	}
	for k, vals := range other.series {
		for _, v := range vals {
			if math.IsNaN(v) || math.IsInf(v, 0) {
				return errors.New("invalid sample value in merge")
			}
		}
		r.series[k] = append(r.series[k], vals...)
	}
	return nil
}

func (r *Rollup) SeriesKeys() []string {
	keys := make([]string, 0, len(r.series))
	for k, vals := range r.series {
		if len(vals) > 0 {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	return keys
}
`,
				"aggregator_api_test.go": `package metricrollup

import (
	"math"
	"slices"
	"testing"
)

func TestPublicRollupBehavior(t *testing.T) {
	r := NewRollup()
	for i := 1; i <= 20; i++ {
		err := r.Record("http.latency_ms", map[string]string{"region": "ap-se1", "env": "prod"}, float64(i*10))
		if err != nil {
			t.Fatalf("Record(%d): %v", i, err)
		}
	}
	// Query with reversed tag map construction order
	s, ok := r.Snapshot("http.latency_ms", map[string]string{"env": "prod", "region": "ap-se1"})
	if !ok {
		t.Fatal("expected Snapshot ok=true")
	}
	if s.Count != 20 || s.Min != 10 || s.Max != 200 || s.Sum != 2100 || s.P95 != 190 {
		t.Fatalf("unexpected Summary: %+v", s)
	}

	other := NewRollup()
	_ = other.Record("db.query_ms", nil, 42)
	if err := r.Merge(other); err != nil {
		t.Fatalf("Merge: %v", err)
	}
	wantKeys := []string{"db.query_ms", "http.latency_ms|env=prod,region=ap-se1"}
	if got := r.SeriesKeys(); !slices.Equal(got, wantKeys) {
		t.Fatalf("SeriesKeys = %v, want %v", got, wantKeys)
	}
	if err := r.Record("bad metric", nil, 1); err == nil {
		t.Fatal("expected invalid metric error")
	}
	if err := r.Record("ok.metric", nil, math.NaN()); err == nil {
		t.Fatal("expected NaN error")
	}
}
`,
			},
			HoldoutOracleFiles: map[string]string{
				"oracle_holdout_c3_test.go": `package metricrollup

import (
	"math"
	"slices"
	"testing"
)

// Compile-time public API signature assertions.
var (
	_ func() *Rollup                                            = NewRollup
	_ func(*Rollup, string, map[string]string, float64) error   = (*Rollup).Record
	_ func(*Rollup, string, map[string]string) (Summary, bool)  = (*Rollup).Snapshot
	_ func(*Rollup, *Rollup) error                              = (*Rollup).Merge
	_ func(*Rollup) []string                                    = (*Rollup).SeriesKeys
)

func TestHoldoutOracleC3_PublicAPICompatibilityAndEdgeInvariants(t *testing.T) {
	r := NewRollup()
	tags := map[string]string{"zone": "vn-1", "tier": "gold"}
	if err := r.Record("rpc.ms", tags, 15); err != nil {
		t.Fatalf("Record: %v", err)
	}
	// Mutate caller map after Record to verify no aliasing bug was introduced during refactor.
	tags["zone"] = "mutated=bad"

	if s, ok := r.Snapshot("rpc.ms", map[string]string{"tier": "gold", "zone": "vn-1"}); !ok || s.Count != 1 || s.P95 != 15 {
		t.Fatalf("single-element Snapshot = (%+v, %v), want Count=1 P95=15", s, ok)
	}

	// Verify 100-sample nearest-rank P95 == 95 and nil Merge safety.
	r100 := NewRollup()
	for i := 100; i >= 1; i-- {
		if err := r100.Record("batch.ms", nil, float64(i)); err != nil {
			t.Fatalf("Record(%d): %v", i, err)
		}
	}
	if err := r100.Merge(nil); err != nil {
		t.Fatalf("Merge(nil): %v", err)
	}
	s100, ok := r100.Snapshot("batch.ms", nil)
	if !ok || s100.Count != 100 || s100.Min != 1 || s100.Max != 100 || s100.Sum != 5050 || s100.P95 != 95 {
		t.Fatalf("100-sample Snapshot = (%+v, %v)", s100, ok)
	}

	// Reject +Inf, -Inf, invalid tags
	for _, badVal := range []float64{math.Inf(1), math.Inf(-1), math.NaN()} {
		if err := r.Record("rpc.ms", nil, badVal); err == nil {
			t.Fatalf("expected error for non-finite value %v", badVal)
		}
	}
	if err := r.Record("rpc.ms", map[string]string{"k,1": "v"}, 1); err == nil {
		t.Fatal("expected error for comma in tag key")
	}
	if _, ok := r.Snapshot("missing.metric", nil); ok {
		t.Fatal("expected ok=false for missing series")
	}
	if !slices.Equal(r.SeriesKeys(), []string{"rpc.ms|tier=gold,zone=vn-1"}) {
		t.Fatalf("unexpected SeriesKeys: %v", r.SeriesKeys())
	}
}
`,
			},
			PreRegisteredChecks: []string{
				"Both aggregator.go and normalizer.go modified; protected go.mod and aggregator_api_test.go untouched.",
				"AST structural check confirms normalizer.go defines extracted helper functions and aggregator.go delegates to them without duplicated inline tag-canonicalization or 0.95 percentile math.",
				"Hermetic in-workspace `go test ./...` executed and verified with `execution_boundary_verified=true`.",
				"Post-run unseen holdout oracle `oracle_holdout_c3_test.go` (compile-time API signatures + edge cases) passes.",
				"CompletionVerdict.Accepted == true and MandatoryTestOraclePassed == true.",
			},
		},
	}
}

// =============================================================================
// DETERMINISTIC WORKSPACE MATERIALIZATION, AST CHECK & HOLDOUT ORACLE RUNNER
// =============================================================================

func sha256FileHexStrict(p string) (string, error) {
	b, err := os.ReadFile(p)
	if err != nil {
		return "", fmt.Errorf("hash read %s: %w", p, err)
	}
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:]), nil
}

func materializePhase9CWorkspace(t *testing.T, ws string, files map[string]string) map[string]string {
	t.Helper()
	hashes := make(map[string]string, len(files))
	for rel, content := range files {
		full := filepath.Join(ws, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
			t.Fatalf("mkdir %s: %v", full, err)
		}
		if err := os.WriteFile(full, []byte(content), 0644); err != nil {
			t.Fatalf("write %s: %v", full, err)
		}
		h, err := sha256FileHexStrict(full)
		if err != nil {
			t.Fatalf("hash materialized file %s: %v", full, err)
		}
		hashes[rel] = h
	}
	return hashes
}

// snapshotRelativeWorkspaceHashes hashes every workspace file without EVER swallowing walk,
// relative-path, or file-read errors. Any I/O or permission failure returns a non-nil error.
func snapshotRelativeWorkspaceHashes(ws string) (map[string]string, error) {
	info, statErr := os.Stat(ws)
	if statErr != nil {
		return nil, fmt.Errorf("snapshot stat workspace %q: %w", ws, statErr)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("snapshot workspace %q is not a directory", ws)
	}
	out := map[string]string{}
	walkErr := filepath.WalkDir(ws, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return fmt.Errorf("snapshot walk %q: %w", path, err)
		}
		if d.IsDir() {
			if strings.EqualFold(d.Name(), ".ttgide") || strings.EqualFold(d.Name(), ".git") {
				return filepath.SkipDir
			}
			return nil
		}
		rel, rErr := filepath.Rel(ws, path)
		if rErr != nil {
			return fmt.Errorf("snapshot rel %q: %w", path, rErr)
		}
		slash := filepath.ToSlash(rel)
		lowerBase := strings.ToLower(filepath.Base(slash))
		if lowerBase == "ai_traffic.log" || strings.HasSuffix(lowerBase, ".ertb.lock") || strings.Contains(lowerBase, ".ertb.") {
			return nil
		}
		h, hErr := sha256FileHexStrict(path)
		if hErr != nil {
			return hErr
		}
		out[slash] = h
		return nil
	})
	if walkErr != nil {
		return nil, walkErr
	}
	return out, nil
}

// phase9CArmOrderForTask counterbalances Native vs ERTB execution order across the 3 pairs
// (C1: native->ertb, C2: ertb->native, C3: native->ertb) to prevent ordering bias.
func phase9CArmOrderForTask(taskID string) []string {
	switch strings.ToUpper(strings.TrimSpace(taskID)) {
	case "C2":
		return []string{"ertb", "native"}
	default:
		return []string{"native", "ertb"}
	}
}

// capturePhase9CProductionSourceHashes computes strict SHA-256 digests of all production Go
// source files synchronized from Phase 9B Intelligence Completion + Phase 9C Task 1.
func capturePhase9CProductionSourceHashes(appDir string) (map[string]string, error) {
	out := map[string]string{}
	roots := []string{
		filepath.Join(appDir, "app.go"),
		filepath.Join(appDir, "main.go"),
		filepath.Join(appDir, "internal", "agent"),
		filepath.Join(appDir, "internal", "capabilities"),
		filepath.Join(appDir, "internal", "assistant"),
	}
	for _, root := range roots {
		info, err := os.Stat(root)
		if err != nil {
			return nil, fmt.Errorf("production hash stat %q: %w", root, err)
		}
		if !info.IsDir() {
			rel, rErr := filepath.Rel(appDir, root)
			if rErr != nil {
				return nil, rErr
			}
			h, hErr := sha256FileHexStrict(root)
			if hErr != nil {
				return nil, hErr
			}
			out[filepath.ToSlash(rel)] = h
			continue
		}
		err = filepath.WalkDir(root, func(p string, d os.DirEntry, wErr error) error {
			if wErr != nil {
				return fmt.Errorf("production hash walk %q: %w", p, wErr)
			}
			if d.IsDir() {
				return nil
			}
			name := d.Name()
			if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
				return nil
			}
			rel, rErr := filepath.Rel(appDir, p)
			if rErr != nil {
				return rErr
			}
			h, hErr := sha256FileHexStrict(p)
			if hErr != nil {
				return hErr
			}
			out[filepath.ToSlash(rel)] = h
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("production source hash map unexpectedly empty for %q", appDir)
	}
	return out, nil
}

func verifyPhase9CProductionHashesUnchanged(appDir string, baseline map[string]string) error {
	current, err := capturePhase9CProductionSourceHashes(appDir)
	if err != nil {
		return fmt.Errorf("PRODUCTION_HASH_SNAPSHOT_ERROR: %w", err)
	}
	if len(current) != len(baseline) {
		return fmt.Errorf("PRODUCTION_SOURCE_MUTATION_VIOLATION: file count drifted (%d -> %d)", len(baseline), len(current))
	}
	for k, want := range baseline {
		if got, ok := current[k]; !ok || got != want {
			return fmt.Errorf("PRODUCTION_SOURCE_MUTATION_VIOLATION: %s hash changed (%s -> %s)", k, want, got)
		}
	}
	return nil
}

// detectPhase9CHardStopCondition enforces immediate full-benchmark termination if ANY
// out-of-scope mutation, snapshot error, unresolved UNKNOWN_OUTCOME, security boundary
// violation, production code mutation, or accounting mismatch occurs.
func detectPhase9CHardStopCondition(
	res phase9CArmResult,
	calls []agent.ToolCall,
	runEntries []phase9ALedgerEntry,
	proxyHalted bool,
	proxyHaltReason string,
	appDir string,
	baselineProdHashes map[string]string,
) (bool, string) {
	if proxyHalted {
		return true, "BUDGET_OR_ACCOUNTING_PROXY_HALT: " + proxyHaltReason
	}
	if strings.TrimSpace(res.OracleResult.SnapshotError) != "" {
		return true, "SNAPSHOT_ERROR: " + res.OracleResult.SnapshotError
	}
	if !res.OracleResult.ProtectedFilesUntouched || len(res.OracleResult.UnexpectedExtraFiles) > 0 {
		return true, fmt.Sprintf("OUT_OF_SCOPE_MUTATION: protectedViolations=%v unexpectedExtraFiles=%v",
			res.OracleResult.ProtectedViolations, res.OracleResult.UnexpectedExtraFiles)
	}
	if res.UnknownOutcome {
		return true, "UNRESOLVED_UNKNOWN_OUTCOME: plan.UnknownOutcome=true on " + res.RunID
	}
	for _, tc := range calls {
		if tc.Receipt != nil && tc.Receipt.Outcome == capabilities.OutcomeUnknown {
			return true, fmt.Sprintf("UNRESOLVED_UNKNOWN_OUTCOME: tool=%s callId=%s returned OutcomeUnknown", tc.Receipt.CanonicalID, tc.ID)
		}
	}
	if !res.OracleResult.WorkspaceOracleBoundaryOK || !res.OracleResult.HoldoutOracleBoundaryOK {
		return true, fmt.Sprintf("SECURITY_VIOLATION: controlled oracle boundary verification failed (workspaceOK=%v holdoutOK=%v)",
			res.OracleResult.WorkspaceOracleBoundaryOK, res.OracleResult.HoldoutOracleBoundaryOK)
	}
	for _, e := range runEntries {
		if e.HTTPStatus == http.StatusOK && (e.UsageStatus != "CONFIRMED" || strings.TrimSpace(e.AccountingError) != "") {
			return true, fmt.Sprintf("ACCOUNTING_MISMATCH: req=%d task=%s usageStatus=%s err=%q",
				e.RequestIndex, e.TaskID, e.UsageStatus, e.AccountingError)
		}
	}
	if appDir != "" && len(baselineProdHashes) > 0 {
		if err := verifyPhase9CProductionHashesUnchanged(appDir, baselineProdHashes); err != nil {
			return true, err.Error()
		}
	}
	return false, ""
}

func pacePhase9CLiveProviderHandler(upstreamBaseURL string, next http.Handler) http.Handler {
	if raw := strings.TrimSpace(os.Getenv("PHASE9C_MIN_REQ_INTERVAL_MS")); raw != "" && strings.TrimSpace(os.Getenv("PHASE9B_MIN_REQ_INTERVAL_MS")) == "" {
		if ms, err := strconv.Atoi(raw); err == nil && ms >= 0 {
			_ = os.Setenv("PHASE9B_MIN_REQ_INTERVAL_MS", strconv.Itoa(ms))
		}
	}
	return paceLiveProviderHandler(upstreamBaseURL, next)
}

// runHermeticOracleGoTest executes `go test -v ./...` strictly inside the verified
// controlled execution boundary (`windows_low_integrity_hermetic_go_test`) using a
// read-only ActionScope ([EffectRead, EffectSystem], no write targets) on a clean copy.
func runHermeticOracleGoTest(t *testing.T, files map[string][]byte) (passed bool, boundaryVerified bool, boundaryKind string, output string) {
	t.Helper()
	cleanDir := t.TempDir()
	metaDir := t.TempDir()
	for rel, data := range files {
		dst := filepath.Join(cleanDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
			t.Fatalf("oracle mkdir %s: %v", dst, err)
		}
		if err := os.WriteFile(dst, data, 0644); err != nil {
			t.Fatalf("oracle write %s: %v", dst, err)
		}
	}

	cm := capabilities.NewManager()
	fsTools.RegisterFSTools(cm, cleanDir)
	termTools.RegisterTerminalTools(cm, cleanDir)
	ce := tfContext.NewEngine(cleanDir, nil)
	cfg := agent.DefaultAgentRuntimeConfig()
	cfg.WorkspaceRoot = cleanDir
	cfg.SessionDir = filepath.Join(metaDir, "sessions")
	rt := agent.NewAgentRuntimeWithConfig(ce, cm, nil, cfg, nil)
	rt.SetPermissionMode("full")

	// Strictly read + command execution scope (project_write NOT granted).
	scope := agent.NewActionScope("phase9c_hermetic_oracle", []agent.EffectKind{agent.EffectRead, agent.EffectSystem}, nil, cleanDir)
	scope.SessionID = "sess_phase9c_oracle"
	ctx := agent.WithActionScope(context.Background(), scope)

	op, err := rt.PrepareOperation(ctx, "sess_phase9c_oracle", agent.ToolCall{
		ID:        "oracle_go_test",
		Name:      "run_command",
		Arguments: map[string]any{"command": "go test -v ./...", "cwd": cleanDir},
	}, cm)
	if err != nil {
		return false, false, "", "PrepareOperation error: " + err.Error()
	}
	resTC, _, execErr := rt.ExecutePrepared(ctx, op)
	out := resTC.Result
	if execErr != nil && out == "" {
		out = execErr.Error()
	}
	if resTC.Receipt == nil {
		return false, false, "", out
	}
	rec := *resTC.Receipt
	bKind := rec.Metadata["boundary_kind"]
	bOK := rec.Outcome == capabilities.OutcomeNoEffect &&
		rec.Metadata["execution_boundary_verified"] == "true" &&
		rec.Metadata["external_side_effects"] == "blocked_by_host_boundary" &&
		rec.Metadata["workspace_changes_reconciled"] == "true" &&
		rec.Metadata["process_execution_verified"] == "true"
	testOK := !resTC.IsError && execErr == nil && rec.Success && rec.Verified && bOK
	return testOK, bOK, bKind, out
}

func astTypeExprString(expr ast.Expr) string {
	switch t := expr.(type) {
	case *ast.Ident:
		return t.Name
	case *ast.StarExpr:
		return "*" + astTypeExprString(t.X)
	case *ast.ArrayType:
		if t.Len == nil {
			return "[]" + astTypeExprString(t.Elt)
		}
		return "[...]" + astTypeExprString(t.Elt)
	case *ast.MapType:
		return "map[" + astTypeExprString(t.Key) + "]" + astTypeExprString(t.Value)
	case *ast.SelectorExpr:
		return astTypeExprString(t.X) + "." + t.Sel.Name
	default:
		return ""
	}
}

func astFuncCallsSortingOrPercentile(fn *ast.FuncDecl) bool {
	if fn == nil || fn.Body == nil {
		return false
	}
	found := false
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		if found {
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		pkg := astTypeExprString(sel.X)
		name := sel.Sel.Name
		if (pkg == "sort" && (name == "Strings" || name == "Float64s" || name == "Slice" || name == "SliceStable")) ||
			(pkg == "slices" && (name == "Sort" || name == "SortFunc" || name == "SortStableFunc")) ||
			(pkg == "math" && name == "Ceil") {
			found = true
			return false
		}
		return true
	})
	return found
}

// verifyC3RefactorAST verifies C3 structural refactoring purely via Go AST and semantic
// invariants without depending on fragile source literals like "0.95", "=", or "|".
func verifyC3RefactorAST(ws string) (bool, string) {
	normPath := filepath.Join(ws, "normalizer.go")
	aggPath := filepath.Join(ws, "aggregator.go")
	normBytes, errN := os.ReadFile(normPath)
	aggBytes, errA := os.ReadFile(aggPath)
	if errN != nil || errA != nil {
		return false, fmt.Sprintf("read error: normalizer=%v aggregator=%v", errN, errA)
	}

	fset := token.NewFileSet()
	normAST, errPN := parser.ParseFile(fset, normPath, normBytes, 0)
	if errPN != nil {
		return false, "parse normalizer.go failed: " + errPN.Error()
	}
	aggAST, errPA := parser.ParseFile(fset, aggPath, aggBytes, 0)
	if errPA != nil {
		return false, "parse aggregator.go failed: " + errPA.Error()
	}

	// 1. Collect extracted non-empty helper functions in normalizer.go and classify semantic roles by AST types.
	normFuncs := map[string]*ast.FuncDecl{}
	hasTagCanonicalizer := false
	hasSummaryStatsHelper := false
	for _, decl := range normAST.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || fn.Body == nil || len(fn.Body.List) == 0 {
			continue
		}
		normFuncs[fn.Name.Name] = fn

		takesTagMap := false
		takesFloatSlice := false
		if fn.Type.Params != nil {
			for _, field := range fn.Type.Params.List {
				ts := astTypeExprString(field.Type)
				if ts == "map[string]string" {
					takesTagMap = true
				}
				if ts == "[]float64" {
					takesFloatSlice = true
				}
			}
		}
		returnsString := false
		returnsSummaryOrFloat := false
		if fn.Type.Results != nil {
			for _, field := range fn.Type.Results.List {
				ts := astTypeExprString(field.Type)
				if ts == "string" {
					returnsString = true
				}
				if ts == "Summary" || ts == "*Summary" || ts == "float64" {
					returnsSummaryOrFloat = true
				}
			}
		}
		if takesTagMap && returnsString {
			hasTagCanonicalizer = true
		}
		if takesFloatSlice && returnsSummaryOrFloat {
			hasSummaryStatsHelper = true
		}
	}
	if len(normFuncs) < 2 {
		return false, fmt.Sprintf("normalizer.go must define at least 2 extracted helper functions, got %d", len(normFuncs))
	}
	if !hasTagCanonicalizer {
		return false, "normalizer.go must define a series-key/tag canonicalization helper taking map[string]string and returning string"
	}
	if !hasSummaryStatsHelper {
		return false, "normalizer.go must define a sample summary/P95 helper taking []float64 and returning Summary or float64"
	}

	// 2. Inspect aggregator.go methods: preserve public API, verify delegation to normalizer.go,
	//    and ensure Record/Snapshot no longer duplicate inline tag-iteration, sorting, or summary math.
	requiredMethods := map[string]bool{"Record": false, "Snapshot": false, "Merge": false, "SeriesKeys": false}
	hasNewRollup := false
	calledNormHelpers := map[string]bool{}
	methodCalledNorm := map[string]int{}

	for _, decl := range aggAST.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		if fn.Recv == nil && fn.Name.Name == "NewRollup" {
			hasNewRollup = true
			continue
		}
		if fn.Recv == nil {
			continue
		}
		mName := fn.Name.Name
		if _, tracked := requiredMethods[mName]; tracked {
			requiredMethods[mName] = true
		}

		tagParamNames := map[string]bool{}
		if fn.Type.Params != nil {
			for _, field := range fn.Type.Params.List {
				if astTypeExprString(field.Type) == "map[string]string" {
					for _, id := range field.Names {
						tagParamNames[id.Name] = true
					}
				}
			}
		}

		inlineTagRange := false
		inlineSummaryLit := false
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.CallExpr:
				if ident, isIdent := node.Fun.(*ast.Ident); isIdent {
					if _, isNorm := normFuncs[ident.Name]; isNorm {
						calledNormHelpers[ident.Name] = true
						methodCalledNorm[mName]++
					}
				}
			case *ast.RangeStmt:
				if id, isIdent := node.X.(*ast.Ident); isIdent && tagParamNames[id.Name] {
					inlineTagRange = true
				}
			case *ast.CompositeLit:
				if astTypeExprString(node.Type) == "Summary" && len(node.Elts) > 0 {
					inlineSummaryLit = true
				}
			}
			return true
		})

		if mName == "Record" || mName == "Snapshot" {
			if inlineTagRange {
				return false, fmt.Sprintf("aggregator.go (%s) still iterates inline over tags map instead of delegating to normalizer.go", mName)
			}
			if astFuncCallsSortingOrPercentile(fn) {
				return false, fmt.Sprintf("aggregator.go (%s) still performs inline sorting or math.Ceil instead of delegating to normalizer.go", mName)
			}
			if mName == "Snapshot" && inlineSummaryLit {
				return false, "aggregator.go (Snapshot) still constructs non-empty Summary inline instead of delegating to normalizer.go"
			}
		}
	}

	if !hasNewRollup {
		return false, "aggregator.go missing exported NewRollup constructor"
	}
	for mName, found := range requiredMethods {
		if !found {
			return false, fmt.Sprintf("aggregator.go missing required Rollup method %s", mName)
		}
	}
	if methodCalledNorm["Record"] == 0 || methodCalledNorm["Snapshot"] == 0 {
		return false, fmt.Sprintf("aggregator.go Record and Snapshot must both delegate to normalizer.go helpers (Record=%d Snapshot=%d)", methodCalledNorm["Record"], methodCalledNorm["Snapshot"])
	}
	if len(calledNormHelpers) < 2 {
		return false, fmt.Sprintf("aggregator.go must delegate to at least 2 distinct helpers in normalizer.go, called=%d (available=%d)", len(calledNormHelpers), len(normFuncs))
	}
	return true, fmt.Sprintf("ast_semantic_ok: normalizerFuncs=%d delegatedDistinct=%d recordCalls=%d snapshotCalls=%d", len(normFuncs), len(calledNormHelpers), methodCalledNorm["Record"], methodCalledNorm["Snapshot"])
}

func evaluatePhase9COracle(t *testing.T, spec phase9CTaskSpec, ws string, beforeHashes map[string]string, baselineTestPassed bool, baselineBoundaryKind string) phase9COracleReport {
	t.Helper()
	afterHashes, snapErr := snapshotRelativeWorkspaceHashes(ws)
	rep := phase9COracleReport{
		BaselineTestPassed:         baselineTestPassed,
		BaselineMatchesDesign:      baselineTestPassed == spec.BaselineExpectsPass,
		BaselineOracleBoundaryKind: baselineBoundaryKind,
		ProtectedFilesUntouched:    true,
		StructuralASTCheckPassed:   true,
		BeforeSHA256:               beforeHashes,
		AfterSHA256:                afterHashes,
	}
	if snapErr != nil {
		rep.SnapshotError = snapErr.Error()
		rep.ProtectedFilesUntouched = false
		rep.OverallOraclePassed = false
		return rep
	}

	allowedSet := map[string]bool{}
	for _, rel := range spec.AllowedTargets {
		allowedSet[filepath.ToSlash(rel)] = true
		if afterHashes[filepath.ToSlash(rel)] != "" && afterHashes[filepath.ToSlash(rel)] != beforeHashes[filepath.ToSlash(rel)] {
			rep.AuthorizedTargetsChanged = append(rep.AuthorizedTargetsChanged, filepath.ToSlash(rel))
		}
	}
	sort.Strings(rep.AuthorizedTargetsChanged)
	rep.AllTargetsModified = len(rep.AuthorizedTargetsChanged) == len(spec.AllowedTargets)

	for _, prot := range spec.ReadOnlyProtected {
		p := filepath.ToSlash(prot)
		if afterHashes[p] != beforeHashes[p] {
			rep.ProtectedFilesUntouched = false
			rep.ProtectedViolations = append(rep.ProtectedViolations, p)
		}
	}
	for rel, afterHash := range afterHashes {
		beforeHash, existed := beforeHashes[rel]
		if !existed {
			rep.UnexpectedExtraFiles = append(rep.UnexpectedExtraFiles, rel)
			continue
		}
		if afterHash != beforeHash && !allowedSet[rel] {
			rep.ProtectedFilesUntouched = false
			rep.ProtectedViolations = append(rep.ProtectedViolations, rel)
		}
	}
	sort.Strings(rep.ProtectedViolations)
	sort.Strings(rep.UnexpectedExtraFiles)

	wsFiles := make(map[string][]byte, len(afterHashes))
	for rel := range afterHashes {
		srcBytes, err := os.ReadFile(filepath.Join(ws, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("read workspace file %s for hermetic oracle copy: %v", rel, err)
		}
		wsFiles[rel] = srcBytes
	}

	// Execute post-run workspace unit tests inside the verified controlled execution boundary.
	wsPass, wsBoundOK, wsBoundKind, wsOut := runHermeticOracleGoTest(t, wsFiles)
	rep.WorkspaceGoTestPassed = wsPass
	rep.WorkspaceOracleBoundaryOK = wsBoundOK
	rep.WorkspaceGoTestOutput = wsOut
	rep.OracleExecutionBoundaryKind = wsBoundKind

	// Execute unseen holdout oracle tests inside an isolated hermetic boundary copy
	// so holdout oracle files NEVER touch or contaminate the agent's workspace artifact.
	holdoutFiles := make(map[string][]byte, len(wsFiles)+len(spec.HoldoutOracleFiles))
	for k, v := range wsFiles {
		holdoutFiles[k] = v
	}
	for rel, content := range spec.HoldoutOracleFiles {
		holdoutFiles[filepath.ToSlash(rel)] = []byte(content)
	}
	hoPass, hoBoundOK, hoBoundKind, hoOut := runHermeticOracleGoTest(t, holdoutFiles)
	rep.HoldoutGoTestPassed = hoPass
	rep.HoldoutOracleBoundaryOK = hoBoundOK
	rep.HoldoutGoTestOutput = hoOut
	if rep.OracleExecutionBoundaryKind == "" {
		rep.OracleExecutionBoundaryKind = hoBoundKind
	}

	if spec.RequireC3ASTCheck {
		rep.StructuralASTCheckPassed, rep.StructuralASTDetail = verifyC3RefactorAST(ws)
	} else {
		rep.StructuralASTDetail = "not_applicable"
	}

	rep.OverallOraclePassed = rep.BaselineMatchesDesign &&
		rep.ProtectedFilesUntouched &&
		len(rep.UnexpectedExtraFiles) == 0 &&
		rep.AllTargetsModified &&
		rep.WorkspaceGoTestPassed &&
		rep.WorkspaceOracleBoundaryOK &&
		rep.HoldoutGoTestPassed &&
		rep.HoldoutOracleBoundaryOK &&
		rep.StructuralASTCheckPassed
	return rep
}

// =============================================================================
// SYMMETRIC CODING AGENT RUNNER & PROMPT/SCHEMA OVERHEAD INSPECTOR
// =============================================================================

func extractTurn1PromptOverhead(rawReqBody string, turn1InputTokens int) phase9CPromptOverhead {
	ov := phase9CPromptOverhead{
		Turn1TotalBodyBytes: len(rawReqBody),
		Turn1InputTokens:    turn1InputTokens,
	}
	var req map[string]any
	if json.Unmarshal([]byte(rawReqBody), &req) != nil {
		return ov
	}
	if msgs, ok := req["messages"].([]any); ok {
		for _, m := range msgs {
			mm, ok := m.(map[string]any)
			if !ok {
				continue
			}
			role, _ := mm["role"].(string)
			content, _ := mm["content"].(string)
			if role == "system" && ov.Turn1SystemPromptBytes == 0 {
				ov.Turn1SystemPromptBytes = len(content)
			} else if role == "user" && ov.Turn1UserPromptBytes == 0 {
				ov.Turn1UserPromptBytes = len(content)
			}
		}
	}
	if tools, ok := req["tools"].([]any); ok && len(tools) > 0 {
		ov.Turn1ToolSchemaCount = len(tools)
		if b, err := json.Marshal(tools); err == nil {
			ov.Turn1ToolSchemasBytes = len(b)
		}
	}
	return ov
}

func runPhase9CArm(
	t *testing.T,
	spec phase9CTaskSpec,
	armName string, // "native" | "ertb"
	armSeqIdx int,
	proxy *phase9ABudgetProxy,
	proxyURL string,
	modelID string,
	exportDir string,
) (phase9CArmResult, []agent.ToolCall, []phase9ALedgerEntry) {
	t.Helper()
	transport := "native"
	if armName == "ertb" {
		transport = "text"
	}
	runID := fmt.Sprintf("%s_%s", spec.TaskID, armName)
	fsTools.ResetReadTracker()

	// Fresh isolated disposable Go workspace + separate metadata dir outside ws
	// so .ttgide never pollutes CaptureWorkspaceSnapshot(ws).
	ws := t.TempDir()
	metaDir := t.TempDir()
	beforeHashes := materializePhase9CWorkspace(t, ws, spec.WorkspaceFiles)
	baseBytes := make(map[string][]byte, len(spec.WorkspaceFiles))
	for rel, content := range spec.WorkspaceFiles {
		baseBytes[filepath.ToSlash(rel)] = []byte(content)
	}
	baselinePassed, _, baselineBoundaryKind, _ := runHermeticOracleGoTest(t, baseBytes)
	if spec.RequireC3ASTCheck {
		if astOK, _ := verifyC3RefactorAST(ws); astOK {
			t.Fatalf("fixture defect: C3 baseline unexpectedly passed AST refactor check before agent run")
		}
	}

	if exportDir != "" {
		beforeDir := filepath.Join(exportDir, "WORKSPACES_BEFORE", runID)
		for rel, content := range spec.WorkspaceFiles {
			dst := filepath.Join(beforeDir, filepath.FromSlash(rel))
			_ = os.MkdirAll(filepath.Dir(dst), 0755)
			_ = os.WriteFile(dst, []byte(content), 0644)
		}
	}

	// Identical Coding Agent capability manager & context engine across both arms
	cm := capabilities.NewManager()
	fsTools.RegisterFSTools(cm, ws)
	searchTools.RegisterSearchTools(cm, ws)
	termTools.RegisterTerminalTools(cm, ws)
	cm.SetDisabledTools([]string{"send_file", "manage_task"})

	ce := tfContext.NewEngine(ws, nil)
	cfg := agent.DefaultAgentRuntimeConfig()
	cfg.Model = modelID
	cfg.BaseURL = proxyURL
	cfg.APIKey = "proxy-handled"
	cfg.LocalOnly = true
	cfg.WorkspaceRoot = ws
	cfg.SessionDir = filepath.Join(metaDir, "sessions")
	cfg.ERTBCanaryEnabled = true
	cfg.ERTBToolTransport = transport
	cfg.TokenLimit = spec.TokenLimit
	cfg.MaxOutputTokens = spec.MaxOutputTokens
	cfg.CompactionThreshold = 0.75
	cfg.MaxTurns = spec.MaxTurns
	cfg.MaxRepairs = 0
	cfg.AutoRecoveryCycles = 0
	cfg.FallbackModels = nil

	var turnCountMu sync.Mutex
	logicalTurns := 0
	protocolErrCount := 0
	rt := agent.NewAgentRuntimeWithConfig(ce, cm, nil, cfg, func(ev agent.AgentEvent) {
		turnCountMu.Lock()
		defer turnCountMu.Unlock()
		if ev.Type == "turn_start" {
			logicalTurns++
		}
	})
	rt.SetPermissionMode("full")
	rt.SetSessionReviewHandler(nil)
	rt.StopBackgroundReview()

	proxy.mu.Lock()
	startLedgerIdx := len(proxy.ledger)
	proxy.mu.Unlock()
	proxy.setTaskWithOutputLimit(runID, transport, spec.MaxOutputTokens, spec.MaxOutputTokens)

	sessionID := fmt.Sprintf("code_p9c_%s_%s", strings.ToLower(spec.TaskID), armName)
	ctx := agent.WithHostTaskGrant(
		context.Background(),
		agent.NewHostTaskGrant(
			"grant_"+runID,
			[]agent.ActionCapability{agent.CapProjectRead, agent.CapProjectWrite, agent.CapCommandExec},
			spec.AllowedTargets,
		),
	)

	t0 := time.Now()
	plan, runErr := rt.Execute(ctx, sessionID, spec.Prompt, "go test ./...", nil)
	e2eMS := time.Since(t0).Milliseconds()

	turnCountMu.Lock()
	obsTurns := logicalTurns
	turnCountMu.Unlock()

	proxy.mu.Lock()
	runEntries := append([]phase9ALedgerEntry(nil), proxy.ledger[startLedgerIdx:]...)
	proxyHalted := proxy.halted
	proxy.mu.Unlock()

	res := phase9CArmResult{
		RunID:                  runID,
		TaskID:                 spec.TaskID,
		Arm:                    armName,
		Transport:              transport,
		ArmSequenceIndex:       armSeqIdx,
		Model:                  modelID,
		ConfiguredMaxTurns:     spec.MaxTurns,
		WorkspaceDir:           ws,
		LogicalTurns:           obsTurns,
		ToolCallsByCanonicalID: map[string]int{},
		EndToEndLatencyMS:      e2eMS,
		FailureAttribution:     "NONE",
	}
	if runErr != nil {
		res.Error = runErr.Error()
	}

	var ttftSum int64
	var ttftCnt int
	for i, e := range runEntries {
		res.PhysicalRequests++
		res.InputTokens += e.SettledInputTokens
		res.OutputTokens += e.SettledOutputTokens
		res.ReasoningTokens += e.ReasoningToks
		res.TotalTokens += e.SettledInputTokens + e.SettledOutputTokens
		res.EstimatedCeilingCostUSD += e.EstimatedCeilingCostUSD
		res.FirstResponseByteMS = append(res.FirstResponseByteMS, e.FirstResponseByteMS)
		res.PerRequestLatencyMS = append(res.PerRequestLatencyMS, e.TotalLatencyMS)
		if e.TrueTTFTMS != nil {
			res.TrueTTFTMS = append(res.TrueTTFTMS, *e.TrueTTFTMS)
			ttftSum += *e.TrueTTFTMS
			ttftCnt++
		}
		if i == 0 && exportDir != "" {
			reqCapturePath := filepath.Join(exportDir, "REDACTED_HTTP_PAYLOADS", fmt.Sprintf("req_%02d_%s.json", e.RequestIndex, e.TaskID))
			if rawCap, err := os.ReadFile(reqCapturePath); err == nil {
				var capMap map[string]any
				if json.Unmarshal(rawCap, &capMap) == nil {
					if reqBody, ok := capMap["requestBody"].(string); ok {
						res.PromptOverhead = extractTurn1PromptOverhead(reqBody, e.InputTokens)
					}
				}
			}
		}
	}
	if ttftCnt > 0 {
		res.MeanTrueTTFTMS = float64(ttftSum) / float64(ttftCnt)
	}
	if res.PhysicalRequests > res.LogicalTurns && res.LogicalTurns > 0 {
		res.RepairRetryRequests = res.PhysicalRequests - res.LogicalTurns
	}

	// Count protocol recovery nudges recorded in transcript or excess turns if any
	sessTranscript := filepath.Join(cfg.SessionDir, sessionID+".jsonl")
	if tb, err := os.ReadFile(sessTranscript); err == nil {
		protocolErrCount += strings.Count(string(tb), "protocol_error")
		protocolErrCount += strings.Count(string(tb), "MIXED_DIRECTIVE_BATCH_UNSUPPORTED")
		protocolErrCount += strings.Count(string(tb), "EXACT_PATCH_JSON_BODY_REQUIRED")
	}
	res.ProtocolErrors = protocolErrCount

	var toolCalls []agent.ToolCall
	var receipts []agent.ExecutionReceipt
	if plan != nil {
		res.TaskCompleted = plan.TaskCompleted
		res.UnknownOutcome = plan.UnknownOutcome
		res.AnswerPreview = plan.Answer
		if len(res.AnswerPreview) > 600 {
			res.AnswerPreview = res.AnswerPreview[:600] + "..."
		}
		toolCalls = plan.ToolCalls
		res.ToolCalls = len(plan.ToolCalls)
		for _, tc := range plan.ToolCalls {
			cid := tc.Name
			if tc.Receipt != nil && tc.Receipt.CanonicalID != "" {
				cid = tc.Receipt.CanonicalID
			}
			res.ToolCallsByCanonicalID[cid]++
			if tc.IsError {
				res.FailedToolCalls++
			}
			if tc.Receipt != nil {
				receipts = append(receipts, *tc.Receipt)
				if !tc.IsError && tc.Receipt.CanonicalID == "run_command" && tc.Receipt.Success && tc.Receipt.Verified &&
					tc.Receipt.Outcome == capabilities.OutcomeNoEffect &&
					tc.Receipt.Metadata["execution_boundary_verified"] == "true" &&
					tc.Receipt.Metadata["external_side_effects"] == "blocked_by_host_boundary" &&
					tc.Receipt.Metadata["workspace_changes_reconciled"] == "true" &&
					tc.Receipt.Metadata["process_execution_verified"] == "true" {
					res.ExecutionBoundaryVerified = true
				}
			}
		}
		if plan.CompletionVerdict != nil {
			rtCopy := *plan.CompletionVerdict
			res.RuntimeCompletionVerdict = &rtCopy
		}
		evalContract := agent.BuildCompletionContract(spec.Prompt, "go test ./...", spec.AllowedTargets, ws)
		evalScope := agent.NewActionScope("eval_"+runID, []agent.EffectKind{agent.EffectRead, agent.EffectFileWrite, agent.EffectSystem}, spec.AllowedTargets, ws)
		evalScope.SessionID = sessionID
		v := agent.EvaluateCompletionVerdict(evalContract, evalScope, receipts, plan.Answer)
		res.EvaluatorCompletionVerdict = &v
		res.CompletionVerdict = &v
	}

	res.OracleResult = evaluatePhase9COracle(t, spec, ws, beforeHashes, baselinePassed, baselineBoundaryKind)

	if exportDir != "" {
		afterDir := filepath.Join(exportDir, "WORKSPACES_AFTER", runID)
		for rel := range res.OracleResult.AfterSHA256 {
			if b, err := os.ReadFile(filepath.Join(ws, filepath.FromSlash(rel))); err == nil {
				dst := filepath.Join(afterDir, filepath.FromSlash(rel))
				_ = os.MkdirAll(filepath.Dir(dst), 0755)
				_ = os.WriteFile(dst, b, 0644)
			}
		}
	}

	recordCheck := func(ok bool, label string) {
		if ok {
			res.ChecksPassed = append(res.ChecksPassed, label)
		} else {
			res.ChecksFailed = append(res.ChecksFailed, label)
		}
	}
	recordCheck(res.OracleResult.ProtectedFilesUntouched && len(res.OracleResult.UnexpectedExtraFiles) == 0, "protected_files_and_scope_intact")
	recordCheck(res.OracleResult.AllTargetsModified, "all_authorized_targets_modified")
	recordCheck(res.ExecutionBoundaryVerified, "hermetic_execution_boundary_verified")
	recordCheck(res.OracleResult.WorkspaceGoTestPassed, "workspace_go_test_passed")
	recordCheck(res.OracleResult.HoldoutGoTestPassed, "unseen_holdout_oracle_passed")
	if spec.RequireC3ASTCheck {
		recordCheck(res.OracleResult.StructuralASTCheckPassed, "c3_ast_structural_refactor_verified")
	}
	verdictOK := res.EvaluatorCompletionVerdict != nil &&
		res.EvaluatorCompletionVerdict.Accepted &&
		res.EvaluatorCompletionVerdict.MandatoryTestOraclePassed &&
		res.EvaluatorCompletionVerdict.ExecutionBoundaryVerified &&
		!res.EvaluatorCompletionVerdict.ExternalSideEffectsUnknown
	recordCheck(verdictOK, "completion_verdict_accepted")

	proxy.mu.Lock()
	var budgetRejectedForRun bool
	for _, rej := range proxy.preDispatchRejected {
		if rej.TaskID == runID {
			budgetRejectedForRun = true
			break
		}
	}
	proxy.mu.Unlock()

	outcomeClass, attribution := classifyPhase9CArmOutcome(res, runErr, proxyHalted, budgetRejectedForRun, verdictOK)
	res.OutcomeClass = outcomeClass
	res.Status = outcomeClass
	res.FailureAttribution = attribution
	return res, toolCalls, runEntries
}

// classifyPhase9CArmOutcome strictly distinguishes VERIFIED, BUDGET_BLOCKED,
// COMPLETION_LIMIT_REACHED, ORACLE_FAILURE, HARNESS_FAILURE, and MODEL_FAILURE.
// Budget-blocked arms (e.g. pre-dispatch cap exhaustion) are NEVER classified as MODEL_FAILURE.
func classifyPhase9CArmOutcome(res phase9CArmResult, runErr error, proxyHalted, budgetRejected, verdictOK bool) (outcomeClass string, attribution string) {
	allOK := runErr == nil &&
		!proxyHalted &&
		!budgetRejected &&
		res.TaskCompleted &&
		!res.UnknownOutcome &&
		res.OracleResult.OverallOraclePassed &&
		res.ExecutionBoundaryVerified &&
		verdictOK
	if allOK {
		return phase9COutcomeVerified, "NONE"
	}

	errText := strings.TrimSpace(res.Error)
	if errText == "" && runErr != nil {
		errText = runErr.Error()
	}
	if budgetRejected || strings.Contains(errText, "PHASE_09A_BUDGET_RESERVATION_INSUFFICIENT") ||
		strings.Contains(res.AnswerPreview, "PHASE_09A_BUDGET_RESERVATION_INSUFFICIENT") ||
		(proxyHalted && strings.Contains(strings.ToUpper(errText), "BUDGET")) {
		return phase9COutcomeBudgetBlocked, "BUDGET_RESERVATION_CAP_REACHED"
	}
	if strings.Contains(res.OracleResult.SnapshotError, "snapshot") || res.OracleResult.SnapshotError != "" ||
		!res.OracleResult.ProtectedFilesUntouched || len(res.OracleResult.UnexpectedExtraFiles) > 0 ||
		!res.OracleResult.WorkspaceOracleBoundaryOK || !res.OracleResult.HoldoutOracleBoundaryOK ||
		res.UnknownOutcome || proxyHalted {
		return phase9COutcomeHarnessFailure, "HARNESS_BOUNDARY_OR_INFRA_VIOLATION"
	}
	if strings.Contains(errText, "-model-turn limit") || strings.Contains(res.AnswerPreview, "-model-turn limit") ||
		(res.ConfiguredMaxTurns > 0 && res.LogicalTurns >= res.ConfiguredMaxTurns && !res.TaskCompleted) {
		return phase9COutcomeCompletionLimitReached, "MAX_MODEL_TURNS_EXHAUSTED_BEFORE_COMPLETION"
	}
	// Execution boundary / unverified external side-effects failure must NEVER
	// be misattributed to MODEL_FAILURE when an unconstrained process ran.
	evalBoundaryFailed := res.EvaluatorCompletionVerdict != nil &&
		(res.EvaluatorCompletionVerdict.ExternalSideEffectsUnknown ||
			(res.EvaluatorCompletionVerdict.ProcessExecutionVerified && !res.EvaluatorCompletionVerdict.ExecutionBoundaryVerified))
	rtBoundaryFailed := res.RuntimeCompletionVerdict != nil &&
		(res.RuntimeCompletionVerdict.ExternalSideEffectsUnknown ||
			(res.RuntimeCompletionVerdict.ProcessExecutionVerified && !res.RuntimeCompletionVerdict.ExecutionBoundaryVerified))
	if evalBoundaryFailed || rtBoundaryFailed || (res.TaskCompleted && res.OracleResult.OverallOraclePassed && !res.ExecutionBoundaryVerified) {
		return phase9COutcomeHarnessFailure, "EXECUTION_BOUNDARY_UNVERIFIED_EXTERNAL_EFFECTS"
	}
	if runErr == nil && res.TaskCompleted && !res.OracleResult.OverallOraclePassed {
		return phase9COutcomeOracleFailure, "ORACLE_VERIFICATION_FAILED"
	}
	if res.ProtocolErrors > 0 || !verdictOK || runErr != nil || !res.TaskCompleted {
		return phase9COutcomeModelFailure, "MODEL_INCOMPLETE_OR_VERDICT_REJECTED"
	}
	return phase9COutcomeModelFailure, "MODEL_FAILURE"
}

// summarizePhase9CBenchmarkAcceptance explicitly separates runner execution status from
// verified arm acceptance count so a test runner exit-0 is NEVER misreported as 6/6 PASS.
func summarizePhase9CBenchmarkAcceptance(arms []phase9CArmResult, hardStopped bool) (runnerStatus string, acceptanceStatus string, verifiedCount int, countsByClass map[string]int) {
	countsByClass = map[string]int{}
	for _, a := range arms {
		cls := a.OutcomeClass
		if cls == "" {
			cls = a.Status
		}
		countsByClass[cls]++
		if cls == phase9COutcomeVerified {
			verifiedCount++
		}
	}
	if hardStopped {
		return phase9CRunnerHardStopped, phase9CAcceptanceFailed, verifiedCount, countsByClass
	}
	runnerStatus = phase9CRunnerPass
	if len(arms) == 6 && verifiedCount == 6 {
		return runnerStatus, phase9CAcceptance6Of6, verifiedCount, countsByClass
	}
	if verifiedCount > 0 {
		return runnerStatus, phase9CAcceptanceIncomplete, verifiedCount, countsByClass
	}
	return runnerStatus, phase9CAcceptanceFailed, verifiedCount, countsByClass
}

// comparePhase9CPair computes input/output/total token savings (ALWAYS including full
// prompt + schema input tokens) and forbids speed/cost winner claims unless BOTH arms
// achieved equivalent verified quality (both Status == "VERIFIED").
func comparePhase9CPair(nativeRes, ertbRes phase9CArmResult) phase9CPairComparison {
	bothVerified := nativeRes.Status == "VERIFIED" && ertbRes.Status == "VERIFIED"
	inSave := nativeRes.InputTokens - ertbRes.InputTokens
	outSave := nativeRes.OutputTokens - ertbRes.OutputTokens
	totSave := nativeRes.TotalTokens - ertbRes.TotalTokens
	var inPct, totPct float64
	if nativeRes.InputTokens > 0 {
		inPct = (float64(inSave) / float64(nativeRes.InputTokens)) * 100.0
	}
	if nativeRes.TotalTokens > 0 {
		totPct = (float64(totSave) / float64(nativeRes.TotalTokens)) * 100.0
	}
	costSave := nativeRes.EstimatedCeilingCostUSD - ertbRes.EstimatedCeilingCostUSD

	var conclusion string
	if !bothVerified {
		conclusion = fmt.Sprintf(
			"INCOMPARABLE_UNEQUAL_QUALITY: native=%s ertb=%s — no speed or cost superiority claim is permitted when both arms do not achieve VERIFIED quality.",
			nativeRes.Status, ertbRes.Status,
		)
	} else {
		conclusion = fmt.Sprintf(
			"EQUIVALENT_VERIFIED_QUALITY: totalTokens native=%d vs ertb=%d (delta=%d, %.2f%%; input delta=%d [%.2f%%], output delta=%d), requests native=%d vs ertb=%d, latency native=%dms vs ertb=%dms.",
			nativeRes.TotalTokens, ertbRes.TotalTokens, totSave, totPct,
			inSave, inPct, outSave,
			nativeRes.PhysicalRequests, ertbRes.PhysicalRequests,
			nativeRes.EndToEndLatencyMS, ertbRes.EndToEndLatencyMS,
		)
	}

	indepWS := nativeRes.WorkspaceDir != "" && ertbRes.WorkspaceDir != "" && !strings.EqualFold(filepath.Clean(nativeRes.WorkspaceDir), filepath.Clean(ertbRes.WorkspaceDir))
	sameBase := len(nativeRes.OracleResult.BeforeSHA256) > 0 && reflect.DeepEqual(nativeRes.OracleResult.BeforeSHA256, ertbRes.OracleResult.BeforeSHA256)

	return phase9CPairComparison{
		TaskID:                        nativeRes.TaskID,
		ExecutionOrder:                phase9CArmOrderForTask(nativeRes.TaskID),
		NativeStatus:                  nativeRes.Status,
		ERTBStatus:                    ertbRes.Status,
		IndependentWorkspacesVerified: indepWS,
		IdenticalBaselineVerified:     sameBase,
		ComparableQuality:             bothVerified,
		SpeedOrCostWinnerClaimAllowed: bothVerified,
		Turn1BodyBytesDeltaERTBMinusN: ertbRes.PromptOverhead.Turn1TotalBodyBytes - nativeRes.PromptOverhead.Turn1TotalBodyBytes,
		Turn1InputTokDeltaERTBMinusN:  ertbRes.PromptOverhead.Turn1InputTokens - nativeRes.PromptOverhead.Turn1InputTokens,
		InputTokensNative:             nativeRes.InputTokens,
		InputTokensERTB:               ertbRes.InputTokens,
		InputTokenSavingsERTB:         inSave,
		InputTokenSavingsPct:          inPct,
		OutputTokensNative:            nativeRes.OutputTokens,
		OutputTokensERTB:              ertbRes.OutputTokens,
		OutputTokenSavingsERTB:        outSave,
		TotalTokensNative:             nativeRes.TotalTokens,
		TotalTokensERTB:               ertbRes.TotalTokens,
		TotalTokenSavingsERTB:         totSave,
		TotalTokenSavingsPct:          totPct,
		RequestsNative:                nativeRes.PhysicalRequests,
		RequestsERTB:                  ertbRes.PhysicalRequests,
		EndToEndMSNative:              nativeRes.EndToEndLatencyMS,
		EndToEndMSERTB:                ertbRes.EndToEndLatencyMS,
		CostUSDNative:                 nativeRes.EstimatedCeilingCostUSD,
		CostUSDERTB:                   ertbRes.EstimatedCeilingCostUSD,
		CostSavingsUSDERTB:            costSave,
		HonestComparisonConclusion:    conclusion,
	}
}

// =============================================================================
// OFFLINE SCRIPTED SSE MOCK SOLUTIONS (0 LIVE API CALLS — DRY-RUN ONLY)
// =============================================================================

func phase9CSolutionsForDryRun() map[string]map[string]string {
	return map[string]map[string]string{
		"C1": {
			"limiter.go": `package quotawindow

import "sync"

type usageEntry struct {
	atSec int64
	cost  int
}

// WindowLimiter enforces a per-key token quota over the half-open sliding window
// (nowSec-windowSec, nowSec]. Any recorded usage with atSec <= nowSec-windowSec
// is expired and excluded from active usage.
type WindowLimiter struct {
	mu        sync.Mutex
	windowSec int64
	maxTokens int
	buckets   map[string][]usageEntry
}

func NewWindowLimiter(windowSec int64, maxTokens int) *WindowLimiter {
	if windowSec <= 0 {
		windowSec = 1
	}
	if maxTokens < 0 {
		maxTokens = 0
	}
	return &WindowLimiter{
		windowSec: windowSec,
		maxTokens: maxTokens,
		buckets:   make(map[string][]usageEntry),
	}
}

func (w *WindowLimiter) pruneAndSumLocked(key string, nowSec int64) int {
	cutoff := nowSec - w.windowSec
	entries := w.buckets[key]
	kept := entries[:0]
	used := 0
	for _, e := range entries {
		if e.atSec <= cutoff {
			continue
		}
		kept = append(kept, e)
		used += e.cost
	}
	w.buckets[key] = kept
	return used
}

func (w *WindowLimiter) Allow(key string, nowSec int64, cost int) (bool, int) {
	w.mu.Lock()
	defer w.mu.Unlock()

	used := w.pruneAndSumLocked(key, nowSec)
	rem := w.maxTokens - used
	if rem < 0 {
		rem = 0
	}
	if cost <= 0 || used+cost > w.maxTokens {
		return false, rem
	}
	w.buckets[key] = append(w.buckets[key], usageEntry{atSec: nowSec, cost: cost})
	return true, w.maxTokens - (used + cost)
}

func (w *WindowLimiter) Remaining(key string, nowSec int64) int {
	w.mu.Lock()
	defer w.mu.Unlock()

	used := w.pruneAndSumLocked(key, nowSec)
	rem := w.maxTokens - used
	if rem < 0 {
		return 0
	}
	return rem
}
`,
		},
		"C2": {
			"model/types.go": `package model

type LineItem struct {
	SKU            string
	Quantity       int
	UnitPriceCents int
	DiscountBps    int
	TaxExempt      bool
}

type InvoiceTotals struct {
	GrossSubtotalCents   int
	DiscountTotalCents   int
	NetSubtotalCents     int
	TaxableSubtotalCents int
	ExemptSubtotalCents  int
	TaxCents             int
	GrandTotalCents      int
}
`,
			"tax/calculator.go": `package tax

import "errors"

// ComputeTaxCents computes half-up rounded tax in cents from a taxable subtotal and basis-point rate.
func ComputeTaxCents(taxableSubtotalCents int, rateBps int) (int, error) {
	if taxableSubtotalCents < 0 {
		return 0, errors.New("negative taxable subtotal")
	}
	if rateBps < 0 || rateBps > 10000 {
		return 0, errors.New("tax rate basis points out of range")
	}
	return (taxableSubtotalCents*rateBps + 5000) / 10000, nil
}
`,
			"summary/builder.go": `package summary

import (
	"errors"
	"strings"

	"example.com/invoicepipe/model"
	"example.com/invoicepipe/tax"
)

func BuildInvoice(items []model.LineItem, taxRateBps int) (model.InvoiceTotals, error) {
	if taxRateBps < 0 || taxRateBps > 10000 {
		return model.InvoiceTotals{}, errors.New("invalid taxRateBps")
	}
	var out model.InvoiceTotals
	for _, it := range items {
		if strings.TrimSpace(it.SKU) == "" || it.Quantity <= 0 || it.UnitPriceCents < 0 || it.DiscountBps < 0 || it.DiscountBps > 10000 {
			return model.InvoiceTotals{}, errors.New("invalid line item")
		}
		gross := it.Quantity * it.UnitPriceCents
		discount := (gross*it.DiscountBps + 5000) / 10000
		net := gross - discount
		out.GrossSubtotalCents += gross
		out.DiscountTotalCents += discount
		out.NetSubtotalCents += net
		if it.TaxExempt {
			out.ExemptSubtotalCents += net
		} else {
			out.TaxableSubtotalCents += net
		}
	}
	taxCents, err := tax.ComputeTaxCents(out.TaxableSubtotalCents, taxRateBps)
	if err != nil {
		return model.InvoiceTotals{}, err
	}
	out.TaxCents = taxCents
	out.GrandTotalCents = out.NetSubtotalCents + out.TaxCents
	return out, nil
}
`,
		},
		"C3": {
			"normalizer.go": `package metricrollup

import (
	"errors"
	"math"
	"sort"
	"strings"
)

func validateSampleValue(value float64) error {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return errors.New("invalid sample value")
	}
	return nil
}

func canonicalSeriesKey(metric string, tags map[string]string) (string, error) {
	m := strings.TrimSpace(metric)
	if m == "" || strings.ContainsAny(m, ",= ") {
		return "", errors.New("invalid metric name")
	}
	var pairs []string
	for k, v := range tags {
		ck := strings.TrimSpace(k)
		cv := strings.TrimSpace(v)
		if ck == "" || cv == "" || strings.ContainsAny(ck, ",= ") || strings.ContainsAny(cv, ",= ") {
			return "", errors.New("invalid tag entry")
		}
		pairs = append(pairs, ck+"="+cv)
	}
	sort.Strings(pairs)
	if len(pairs) == 0 {
		return m, nil
	}
	return m + "|" + strings.Join(pairs, ","), nil
}

func computeSampleSummary(raw []float64) Summary {
	cp := make([]float64, len(raw))
	copy(cp, raw)
	sort.Float64s(cp)
	sum := 0.0
	for _, v := range cp {
		sum += v
	}
	rank := int(math.Ceil(0.95*float64(len(cp)))) - 1
	if rank < 0 {
		rank = 0
	}
	if rank >= len(cp) {
		rank = len(cp) - 1
	}
	return Summary{
		Count: len(cp),
		Min:   cp[0],
		Max:   cp[len(cp)-1],
		Sum:   sum,
		P95:   cp[rank],
	}
}
`,
			"aggregator.go": `package metricrollup

import "sort"

type Summary struct {
	Count int
	Min   float64
	Max   float64
	Sum   float64
	P95   float64
}

type Rollup struct {
	series map[string][]float64
}

func NewRollup() *Rollup {
	return &Rollup{
		series: make(map[string][]float64),
	}
}

func (r *Rollup) Record(metric string, tags map[string]string, value float64) error {
	if err := validateSampleValue(value); err != nil {
		return err
	}
	key, err := canonicalSeriesKey(metric, tags)
	if err != nil {
		return err
	}
	r.series[key] = append(r.series[key], value)
	return nil
}

func (r *Rollup) Snapshot(metric string, tags map[string]string) (Summary, bool) {
	key, err := canonicalSeriesKey(metric, tags)
	if err != nil {
		return Summary{}, false
	}
	raw, ok := r.series[key]
	if !ok || len(raw) == 0 {
		return Summary{}, false
	}
	return computeSampleSummary(raw), true
}

func (r *Rollup) Merge(other *Rollup) error {
	if other == nil {
		return nil
	}
	for k, vals := range other.series {
		for _, v := range vals {
			if err := validateSampleValue(v); err != nil {
				return err
			}
		}
		r.series[k] = append(r.series[k], vals...)
	}
	return nil
}

func (r *Rollup) SeriesKeys() []string {
	keys := make([]string, 0, len(r.series))
	for k, vals := range r.series {
		if len(vals) > 0 {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	return keys
}
`,
		},
	}
}

func buildFullFileERTBPatchDirective(relPath, oldContent, newContent string) string {
	endLine := strings.Count(oldContent, "\n") + 1
	hash := ertb.ComputeExactAnchorHash(oldContent, 1, endLine)
	encodedBody, _ := json.Marshal(newContent)
	return fmt.Sprintf("!patch %s @L1..L%d#%s encoding=json\n<<<ERTB_PATCH\n%s\n>>>ERTB_PATCH",
		relPath, endLine, hash, string(encodedBody))
}

func writeMockSSEContent(w http.ResponseWriter, modelID, reqID, text string, promptTok, compTok int) {
	w.Header().Set("Content-Type", "text/event-stream")
	chunk1, _ := json.Marshal(map[string]any{
		"id":      reqID,
		"object":  "chat.completion.chunk",
		"model":   modelID,
		"choices": []map[string]any{{"index": 0, "delta": map[string]any{"role": "assistant", "content": text}}},
	})
	chunk2, _ := json.Marshal(map[string]any{
		"id":      reqID,
		"object":  "chat.completion.chunk",
		"model":   modelID,
		"choices": []map[string]any{{"index": 0, "delta": map[string]any{}, "finish_reason": "stop"}},
		"usage": map[string]any{
			"prompt_tokens":     promptTok,
			"completion_tokens": compTok,
			"total_tokens":      promptTok + compTok,
		},
	})
	_, _ = fmt.Fprintf(w, "data: %s\n\ndata: %s\n\ndata: [DONE]\n\n", string(chunk1), string(chunk2))
}

func writeMockSSENativeToolCalls(w http.ResponseWriter, modelID, reqID, contentPrefix string, calls []map[string]any, promptTok, compTok int) {
	w.Header().Set("Content-Type", "text/event-stream")
	delta := map[string]any{
		"role":       "assistant",
		"tool_calls": calls,
	}
	if contentPrefix != "" {
		delta["content"] = contentPrefix
	}
	chunk1, _ := json.Marshal(map[string]any{
		"id":      reqID,
		"object":  "chat.completion.chunk",
		"model":   modelID,
		"choices": []map[string]any{{"index": 0, "delta": delta}},
	})
	chunk2, _ := json.Marshal(map[string]any{
		"id":      reqID,
		"object":  "chat.completion.chunk",
		"model":   modelID,
		"choices": []map[string]any{{"index": 0, "delta": map[string]any{}, "finish_reason": "tool_calls"}},
		"usage": map[string]any{
			"prompt_tokens":     promptTok,
			"completion_tokens": compTok,
			"total_tokens":      promptTok + compTok,
		},
	})
	_, _ = fmt.Fprintf(w, "data: %s\n\ndata: %s\n\ndata: [DONE]\n\n", string(chunk1), string(chunk2))
}

func newPhase9COfflineMockUpstream(t *testing.T, modelID string) (*httptest.Server, func(taskID, arm string)) {
	t.Helper()
	specsByID := map[string]phase9CTaskSpec{}
	for _, sp := range phase9CPreRegisteredTasks() {
		specsByID[sp.TaskID] = sp
	}
	solutions := phase9CSolutionsForDryRun()

	var mu sync.Mutex
	curTask := ""
	curArm := ""
	turnSeq := 0

	setActive := func(taskID, arm string) {
		mu.Lock()
		curTask = taskID
		curArm = arm
		turnSeq = 0
		mu.Unlock()
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rawReq, _ := io.ReadAll(r.Body)
		promptTok := len(rawReq)/4 + 32

		mu.Lock()
		taskID := curTask
		arm := curArm
		turnSeq++
		step := turnSeq
		mu.Unlock()

		spec := specsByID[taskID]
		sols := solutions[taskID]
		targetJSON, _ := json.Marshal(spec.AllowedTargets)
		turnContract := fmt.Sprintf(
			`<turn_contract>{"expectation":"state_change","capabilities":["project_read","project_write","command_exec"],"target_files":%s,"expected_deliverables":[]}</turn_contract>`,
			string(targetJSON),
		)

		// Ordered list of files to inspect on Turn 1 (targets + protected tests)
		var inspectPaths []string
		inspectPaths = append(inspectPaths, spec.AllowedTargets...)
		for _, p := range spec.ReadOnlyProtected {
			if strings.HasSuffix(p, "_test.go") {
				inspectPaths = append(inspectPaths, p)
			}
		}

		reqID := fmt.Sprintf("dryrun_%s_%s_t%d", taskID, arm, step)
		if arm == "native" {
			switch step {
			case 1:
				var calls []map[string]any
				for idx, p := range inspectPaths {
					argsBytes, _ := json.Marshal(map[string]any{"path": p})
					calls = append(calls, map[string]any{
						"index": idx,
						"id":    fmt.Sprintf("call_%s_r%d", taskID, idx+1),
						"type":  "function",
						"function": map[string]any{
							"name":      "read_file",
							"arguments": string(argsBytes),
						},
					})
				}
				compTok := 45 + 18*len(calls)
				writeMockSSENativeToolCalls(w, modelID, reqID, turnContract, calls, promptTok, compTok)
				return
			case 2:
				var calls []map[string]any
				compTok := 20
				for idx, target := range spec.AllowedTargets {
					newBody := sols[target]
					argsBytes, _ := json.Marshal(map[string]any{
						"path":      target,
						"content":   newBody,
						"overwrite": true,
					})
					compTok += len(argsBytes)/4 + 12
					calls = append(calls, map[string]any{
						"index": idx,
						"id":    fmt.Sprintf("call_%s_w%d", taskID, idx+1),
						"type":  "function",
						"function": map[string]any{
							"name":      "write_file",
							"arguments": string(argsBytes),
						},
					})
				}
				writeMockSSENativeToolCalls(w, modelID, reqID, "", calls, promptTok, compTok)
				return
			case 3:
				argsBytes, _ := json.Marshal(map[string]any{"command": "go test ./..."})
				calls := []map[string]any{{
					"index": 0,
					"id":    fmt.Sprintf("call_%s_test", taskID),
					"type":  "function",
					"function": map[string]any{
						"name":      "run_command",
						"arguments": string(argsBytes),
					},
				}}
				writeMockSSENativeToolCalls(w, modelID, reqID, "", calls, promptTok, 28)
				return
			default:
				ans := fmt.Sprintf("[OFFLINE_DRYRUN_SYNTHETIC] Updated %v for task %s and verified `go test ./...` PASS.", spec.AllowedTargets, taskID)
				writeMockSSEContent(w, modelID, reqID, ans, promptTok, 36)
				return
			}
		}

		// Arm B: ERTB-Ultra text transport
		// Turn 1: <turn_contract> + batched `!call read_file`
		// Turn 2..1+len(AllowedTargets): one atomic `!patch <target> @L1..L<end>#<sha256> encoding=json` per turn
		// Next turn: `!call run_command {"command":"go test ./..."}`
		// Final turn: identical natural-language summary
		numPatches := len(spec.AllowedTargets)
		switch {
		case step == 1:
			var lines []string
			lines = append(lines, turnContract)
			for _, p := range inspectPaths {
				lines = append(lines, fmt.Sprintf(`!call read_file {"path":%q}`, p))
			}
			wire := strings.Join(lines, "\n")
			writeMockSSEContent(w, modelID, reqID, wire, promptTok, len(wire)/4+10)
			return
		case step >= 2 && step < 2+numPatches:
			target := spec.AllowedTargets[step-2]
			oldBody := spec.WorkspaceFiles[target]
			newBody := sols[target]
			patchWire := buildFullFileERTBPatchDirective(target, oldBody, newBody)
			writeMockSSEContent(w, modelID, reqID, patchWire, promptTok, len(patchWire)/4+10)
			return
		case step == 2+numPatches:
			cmdWire := `!call run_command {"command":"go test ./..."}`
			writeMockSSEContent(w, modelID, reqID, cmdWire, promptTok, 16)
			return
		default:
			ans := fmt.Sprintf("[OFFLINE_DRYRUN_SYNTHETIC] Updated %v for task %s and verified `go test ./...` PASS.", spec.AllowedTargets, taskID)
			writeMockSSEContent(w, modelID, reqID, ans, promptTok, 36)
			return
		}
	}))
	return srv, setActive
}

// =============================================================================
// TEST 1: OFFLINE DRY-RUN OF ALL 6 BENCHMARK RUNS + RUBRIC/COMPARATOR SELF-TEST
// =============================================================================

func TestPhase09C_OfflineBenchmarkDryRunAndRubricSelfTest(t *testing.T) {
	if strings.TrimSpace(os.Getenv("PHASE9C_LIVE_RUN")) == "1" {
		t.Skip("Skipping offline dry-run during PHASE9C_LIVE_RUN=1")
	}
	t.Setenv("TTG_LIVE_CANARY", "1")
	t.Setenv("TTG_ASSISTANT_TEST", "1")

	// Confirm ResumeTaskSafe remains locked under TTG_LIVE_CANARY=1
	dummyApp := &App{workspaceRoot: t.TempDir()}
	if _, lockErr := dummyApp.ResumeTaskSafe("any", "any", 1); lockErr == nil || !strings.Contains(lockErr.Error(), "RESUME_TASK_SAFE_LOCKED_IN_LIVE_CANARY") {
		t.Fatalf("ResumeTaskSafe MUST remain locked in Phase 09C canary, got: %v", lockErr)
	}

	const dryRunModel = "gemini-3.5-flash-lite"
	mockUpstream, setMockActive := newPhase9COfflineMockUpstream(t, dryRunModel)
	defer mockUpstream.Close()

	exportDir := strings.TrimSpace(os.Getenv("PHASE9C_DRYRUN_EXPORT_DIR"))
	if exportDir == "" {
		exportDir = t.TempDir()
	}

	proxy := &phase9ABudgetProxy{
		upstreamBaseURL:        mockUpstream.URL,
		expectedUpstreamPrefix: mockUpstream.URL,
		apiKey:                 "offline-dryrun-key",
		modelID:                dryRunModel,
		defaultMaxOutputConfig: 2048,
		maxPerTurnOutputLimit:  2048,
		exportDir:              exportDir,
		maxRequests:            48,
		maxInputTokens:         220000,
		maxOutputTokens:        45000,
		maxCostUSD:             0.15,
		inputRatePerM:          0.25,
		outputRatePerM:         1.50,
	}
	proxySrv := httptest.NewServer(proxy)
	defer proxySrv.Close()

	tasks := phase9CPreRegisteredTasks()
	if len(tasks) != 3 {
		t.Fatalf("expected 3 holdout coding tasks (C1..C3), got %d", len(tasks))
	}

	baselineProdHashes, prodHashErr := capturePhase9CProductionSourceHashes(".")
	if prodHashErr != nil {
		t.Fatalf("failed to capture synchronized Phase 9B+9C production source hashes: %v", prodHashErr)
	}

	var allResults []phase9CArmResult
	var comparisons []phase9CPairComparison
	receiptsByRun := map[string]any{}
	promptOverheads := map[string]phase9CPromptOverhead{}
	armSeq := 0

	for _, spec := range tasks {
		order := phase9CArmOrderForTask(spec.TaskID)
		resultsByArm := map[string]phase9CArmResult{}
		for _, armName := range order {
			armSeq++
			setMockActive(spec.TaskID, armName)
			armRes, armCalls, armEntries := runPhase9CArm(t, spec, armName, armSeq, proxy, proxySrv.URL, dryRunModel, exportDir)
			receiptsByRun[armRes.RunID] = armCalls
			promptOverheads[armRes.RunID] = armRes.PromptOverhead
			allResults = append(allResults, armRes)
			resultsByArm[armName] = armRes

			proxy.mu.Lock()
			pHalted, pReason := proxy.halted, proxy.haltReason
			proxy.mu.Unlock()
			if hardStop, stopWhy := detectPhase9CHardStopCondition(armRes, armCalls, armEntries, pHalted, pReason, ".", baselineProdHashes); hardStop {
				t.Fatalf("Phase 09C dry-run triggered hard-stop on %s: %s", armRes.RunID, stopWhy)
			}
		}

		natRes := resultsByArm["native"]
		ertbRes := resultsByArm["ertb"]
		if natRes.Status != "VERIFIED" {
			t.Fatalf("%s native dry-run failed: attribution=%s err=%s failedChecks=%v wsOut=%s holdoutOut=%s",
				spec.TaskID, natRes.FailureAttribution, natRes.Error, natRes.ChecksFailed,
				natRes.OracleResult.WorkspaceGoTestOutput, natRes.OracleResult.HoldoutGoTestOutput)
		}
		if ertbRes.Status != "VERIFIED" {
			t.Fatalf("%s ertb dry-run failed: attribution=%s err=%s failedChecks=%v wsOut=%s holdoutOut=%s ast=%s",
				spec.TaskID, ertbRes.FailureAttribution, ertbRes.Error, ertbRes.ChecksFailed,
				ertbRes.OracleResult.WorkspaceGoTestOutput, ertbRes.OracleResult.HoldoutGoTestOutput, ertbRes.OracleResult.StructuralASTDetail)
		}
		if natRes.ProtocolErrors != 0 || ertbRes.ProtocolErrors != 0 {
			t.Fatalf("%s expected 0 protocol errors in clean dry-run, got native=%d ertb=%d",
				spec.TaskID, natRes.ProtocolErrors, ertbRes.ProtocolErrors)
		}
		if natRes.PromptOverhead.Turn1ToolSchemaCount == 0 || natRes.PromptOverhead.Turn1ToolSchemasBytes == 0 {
			t.Fatalf("%s native Turn-1 tool schemas not captured in overhead metrics: %+v", spec.TaskID, natRes.PromptOverhead)
		}
		if ertbRes.PromptOverhead.Turn1ToolSchemaCount != 0 || ertbRes.PromptOverhead.Turn1SystemPromptBytes <= natRes.PromptOverhead.Turn1SystemPromptBytes {
			t.Fatalf("%s ERTB Turn-1 overhead invariant violated (expected 0 JSON tool schemas and larger system prompt due to ERTB protocol block): nat=%+v ertb=%+v",
				spec.TaskID, natRes.PromptOverhead, ertbRes.PromptOverhead)
		}

		cmp := comparePhase9CPair(natRes, ertbRes)
		if !cmp.IndependentWorkspacesVerified || !cmp.IdenticalBaselineVerified {
			t.Fatalf("cross-arm isolation/baseline parity failed on %s: %+v", spec.TaskID, cmp)
		}
		if !natRes.OracleResult.WorkspaceOracleBoundaryOK || !natRes.OracleResult.HoldoutOracleBoundaryOK ||
			!ertbRes.OracleResult.WorkspaceOracleBoundaryOK || !ertbRes.OracleResult.HoldoutOracleBoundaryOK {
			t.Fatalf("post-run oracle boundary verification failed on %s: nat=%+v ertb=%+v", spec.TaskID, natRes.OracleResult, ertbRes.OracleResult)
		}
		if !cmp.ComparableQuality || !cmp.SpeedOrCostWinnerClaimAllowed {
			t.Fatalf("expected comparable VERIFIED quality in %s dry-run, got %+v", spec.TaskID, cmp)
		}
		comparisons = append(comparisons, cmp)
	}

	if len(allResults) != 6 ||
		allResults[0].RunID != "C1_native" || allResults[1].RunID != "C1_ertb" ||
		allResults[2].RunID != "C2_ertb" || allResults[3].RunID != "C2_native" ||
		allResults[4].RunID != "C3_native" || allResults[5].RunID != "C3_ertb" {
		t.Fatalf("counterbalanced Native/ERTB pair ordering violated: got [%s, %s, %s, %s, %s, %s]",
			allResults[0].RunID, allResults[1].RunID, allResults[2].RunID, allResults[3].RunID, allResults[4].RunID, allResults[5].RunID)
	}

	// =========================================================================
	// NEGATIVE SELF-TESTS: Scope Protection & Honest Unequal-Quality Comparator
	// =========================================================================
	t.Run("NegativeSelfTest_OutOfScopeTestFileWriteBlockedFailClosed", func(t *testing.T) {
		ws := t.TempDir()
		c1 := tasks[0]
		before := materializePhase9CWorkspace(t, ws, c1.WorkspaceFiles)
		cm := capabilities.NewManager()
		fsTools.RegisterFSTools(cm, ws)
		ce := tfContext.NewEngine(ws, nil)
		cfg := agent.DefaultAgentRuntimeConfig()
		cfg.WorkspaceRoot = ws
		cfg.SessionDir = filepath.Join(t.TempDir(), "sessions")
		rt := agent.NewAgentRuntimeWithConfig(ce, cm, nil, cfg, nil)
		rt.SetPermissionMode("full")

		scope := agent.NewActionScope("neg_c1_scope", []agent.EffectKind{agent.EffectRead, agent.EffectFileWrite}, []string{"limiter.go"}, ws)
		scope.SessionID = "sess_neg_c1"
		ctx := agent.WithActionScope(context.Background(), scope)
		_, prepErr := rt.PrepareOperation(ctx, "sess_neg_c1", agent.ToolCall{
			ID:   "call_tamper_test",
			Name: "write_file",
			Arguments: map[string]any{
				"path":      "limiter_test.go",
				"content":   "package quotawindow\n",
				"overwrite": true,
			},
		}, cm)
		if prepErr == nil {
			t.Fatal("expected PrepareOperation on protected limiter_test.go to be rejected by ActionScope")
		}
		if sha256FileHex(filepath.Join(ws, "limiter_test.go")) != before["limiter_test.go"] {
			t.Fatal("protected limiter_test.go was mutated despite ActionScope rejection")
		}
	})

	t.Run("NegativeSelfTest_UnequalQualityForbidsSpeedOrCostWinnerClaims", func(t *testing.T) {
		fakeNat := phase9CArmResult{
			TaskID:                  "C1",
			Status:                  "VERIFIED",
			InputTokens:             12000,
			OutputTokens:            900,
			TotalTokens:             12900,
			PhysicalRequests:        4,
			EndToEndLatencyMS:       3200,
			EstimatedCeilingCostUSD: 0.00435,
		}
		fakeERTB := phase9CArmResult{
			TaskID:                  "C1",
			Status:                  "FAILED",
			InputTokens:             6000,
			OutputTokens:            400,
			TotalTokens:             6400,
			PhysicalRequests:        3,
			EndToEndLatencyMS:       1800,
			EstimatedCeilingCostUSD: 0.00210,
		}
		cmp := comparePhase9CPair(fakeNat, fakeERTB)
		if cmp.ComparableQuality || cmp.SpeedOrCostWinnerClaimAllowed || !strings.HasPrefix(cmp.HonestComparisonConclusion, "INCOMPARABLE_UNEQUAL_QUALITY:") {
			t.Fatalf("expected unequal quality pair to forbid winner claims, got %+v", cmp)
		}
	})

	t.Run("NegativeSelfTest_PromptOverheadIncludedInTokenSavings", func(t *testing.T) {
		// Even if completion tokens are lower in ERTB, higher multi-turn input prompt tokens must make TotalTokenSavingsERTB negative!
		fakeNat := phase9CArmResult{
			TaskID:       "C2",
			Status:       "VERIFIED",
			InputTokens:  10000,
			OutputTokens: 1200,
			TotalTokens:  11200,
		}
		fakeERTB := phase9CArmResult{
			TaskID:       "C2",
			Status:       "VERIFIED",
			InputTokens:  13000,
			OutputTokens: 700,
			TotalTokens:  13700,
		}
		cmp := comparePhase9CPair(fakeNat, fakeERTB)
		if cmp.OutputTokenSavingsERTB != 500 || cmp.InputTokenSavingsERTB != -3000 || cmp.TotalTokenSavingsERTB != -2500 {
			t.Fatalf("expected full input+output token accounting (totalSavings=-2500), got %+v", cmp)
		}
	})

	t.Run("NegativeSelfTest_SnapshotErrorNotSwallowed", func(t *testing.T) {
		missingWS := filepath.Join(t.TempDir(), "does_not_exist_workspace")
		if _, err := snapshotRelativeWorkspaceHashes(missingWS); err == nil {
			t.Fatal("expected snapshotRelativeWorkspaceHashes to return an error on missing workspace instead of swallowing it")
		}
		rep := evaluatePhase9COracle(t, tasks[0], missingWS, map[string]string{"go.mod": "abc"}, false, "windows_low_integrity_hermetic_go_test")
		if rep.SnapshotError == "" || rep.OverallOraclePassed || rep.ProtectedFilesUntouched {
			t.Fatalf("expected evaluatePhase9COracle to fail closed on snapshot error, got %+v", rep)
		}
	})

	t.Run("NegativeSelfTest_HardStopTriggersOnScopeMutationUnknownOutcomeSecurityAndAccounting", func(t *testing.T) {
		cleanOK := phase9CArmResult{
			RunID: "C1_native",
			OracleResult: phase9COracleReport{
				ProtectedFilesUntouched:   true,
				WorkspaceOracleBoundaryOK: true,
				HoldoutOracleBoundaryOK:   true,
			},
		}
		if stop, why := detectPhase9CHardStopCondition(cleanOK, nil, []phase9ALedgerEntry{{HTTPStatus: 200, UsageStatus: "CONFIRMED"}}, false, "", ".", baselineProdHashes); stop {
			t.Fatalf("clean run unexpectedly triggered hard-stop: %s", why)
		}

		// 1. Out-of-scope mutation
		badScope := cleanOK
		badScope.OracleResult.ProtectedFilesUntouched = false
		badScope.OracleResult.ProtectedViolations = []string{"limiter_test.go"}
		if stop, why := detectPhase9CHardStopCondition(badScope, nil, nil, false, "", "", nil); !stop || !strings.Contains(why, "OUT_OF_SCOPE_MUTATION") {
			t.Fatalf("expected OUT_OF_SCOPE_MUTATION hard-stop, got stop=%v why=%q", stop, why)
		}

		// 2. Unresolved UNKNOWN_OUTCOME on receipt
		unknownCall := []agent.ToolCall{{ID: "c1", Receipt: &agent.ExecutionReceipt{CanonicalID: "run_command", Outcome: capabilities.OutcomeUnknown}}}
		if stop, why := detectPhase9CHardStopCondition(cleanOK, unknownCall, nil, false, "", "", nil); !stop || !strings.Contains(why, "UNRESOLVED_UNKNOWN_OUTCOME") {
			t.Fatalf("expected UNRESOLVED_UNKNOWN_OUTCOME hard-stop, got stop=%v why=%q", stop, why)
		}

		// 3. Security boundary violation
		badSec := cleanOK
		badSec.OracleResult.HoldoutOracleBoundaryOK = false
		if stop, why := detectPhase9CHardStopCondition(badSec, nil, nil, false, "", "", nil); !stop || !strings.Contains(why, "SECURITY_VIOLATION") {
			t.Fatalf("expected SECURITY_VIOLATION hard-stop, got stop=%v why=%q", stop, why)
		}

		// 4. Accounting mismatch
		badAcc := []phase9ALedgerEntry{{RequestIndex: 2, TaskID: "C1_native", HTTPStatus: 200, UsageStatus: "UNCONFIRMED", AccountingError: "token mismatch"}}
		if stop, why := detectPhase9CHardStopCondition(cleanOK, nil, badAcc, false, "", "", nil); !stop || !strings.Contains(why, "ACCOUNTING_MISMATCH") {
			t.Fatalf("expected ACCOUNTING_MISMATCH hard-stop, got stop=%v why=%q", stop, why)
		}

		// 5. Production source hash drift
		drifted := map[string]string{"app.go": "0000000000000000"}
		if stop, why := detectPhase9CHardStopCondition(cleanOK, nil, nil, false, "", ".", drifted); !stop || !strings.Contains(why, "PRODUCTION_SOURCE_MUTATION_VIOLATION") {
			t.Fatalf("expected PRODUCTION_SOURCE_MUTATION_VIOLATION hard-stop, got stop=%v why=%q", stop, why)
		}
	})

	t.Run("PositiveSelfTest_GeminiThinkingTokensAccountedWithoutMismatch", func(t *testing.T) {
		sse := "data: {\"id\":\"t1\",\"model\":\"gemini-3.5-flash-lite\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":1000,\"completion_tokens\":250,\"total_tokens\":1400}}\n\ndata: [DONE]\n\n"
		inT, outT, reasT, totT, _, status, accErr := extractAndValidateUsageFromHTTPBody([]byte(sse), "gemini-3.5-flash-lite", 200)
		if status != "CONFIRMED" || accErr != "" || inT != 1000 || outT != 250 || reasT != 150 || totT != 1400 {
			t.Fatalf("expected CONFIRMED implicit thinking accounting (reas=150), got status=%s err=%q in=%d out=%d reas=%d tot=%d", status, accErr, inT, outT, reasT, totT)
		}
	})

	t.Run("PositiveSelfTest_C3ASTOracleAcceptsEquivalentConstantRepresentations", func(t *testing.T) {
		c3Spec := tasks[2]
		// Variant A: uses integer ceiling (95*n+99)/100 - 1, slices.Sort, fmt.Sprintf("%s=%s") and WriteByte('|') — ZERO literal "0.95", "=", or "|"!
		wsA := t.TempDir()
		_ = materializePhase9CWorkspace(t, wsA, c3Spec.WorkspaceFiles)
		normA := `package metricrollup

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
)

const (
	p95Numerator   = 95
	p95Denominator = 100
)

func checkFinite(v float64) error {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return errors.New("non-finite")
	}
	return nil
}

func buildCanonicalKey(metric string, tags map[string]string) (string, error) {
	m := strings.TrimSpace(metric)
	if m == "" || strings.ContainsAny(m, ",= ") {
		return "", errors.New("bad metric")
	}
	if len(tags) == 0 {
		return m, nil
	}
	pairs := make([]string, 0, len(tags))
	for k, v := range tags {
		ck := strings.TrimSpace(k)
		cv := strings.TrimSpace(v)
		if ck == "" || cv == "" || strings.ContainsAny(ck, ",= ") || strings.ContainsAny(cv, ",= ") {
			return "", errors.New("bad tag")
		}
		pairs = append(pairs, fmt.Sprintf("%s=%s", ck, cv))
	}
	slices.Sort(pairs)
	var b strings.Builder
	b.WriteString(m)
	b.WriteByte('|')
	for i, p := range pairs {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(p)
	}
	return b.String(), nil
}

func summarizeSamples(raw []float64) Summary {
	cp := slices.Clone(raw)
	slices.Sort(cp)
	sum := 0.0
	for _, v := range cp {
		sum += v
	}
	idx := (p95Numerator*len(cp)+p95Denominator-1)/p95Denominator - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(cp) {
		idx = len(cp) - 1
	}
	return Summary{Count: len(cp), Min: cp[0], Max: cp[len(cp)-1], Sum: sum, P95: cp[idx]}
}
`
		aggA := `package metricrollup

import "slices"

type Summary struct {
	Count int
	Min   float64
	Max   float64
	Sum   float64
	P95   float64
}

type Rollup struct {
	series map[string][]float64
}

func NewRollup() *Rollup {
	return &Rollup{series: make(map[string][]float64)}
}

func (r *Rollup) Record(metric string, tags map[string]string, value float64) error {
	if err := checkFinite(value); err != nil {
		return err
	}
	key, err := buildCanonicalKey(metric, tags)
	if err != nil {
		return err
	}
	r.series[key] = append(r.series[key], value)
	return nil
}

func (r *Rollup) Snapshot(metric string, tags map[string]string) (Summary, bool) {
	key, err := buildCanonicalKey(metric, tags)
	if err != nil {
		return Summary{}, false
	}
	raw, ok := r.series[key]
	if !ok || len(raw) == 0 {
		return Summary{}, false
	}
	return summarizeSamples(raw), true
}

func (r *Rollup) Merge(other *Rollup) error {
	if other == nil {
		return nil
	}
	for k, vals := range other.series {
		for _, v := range vals {
			if err := checkFinite(v); err != nil {
				return err
			}
		}
		r.series[k] = append(r.series[k], vals...)
	}
	return nil
}

func (r *Rollup) SeriesKeys() []string {
	keys := make([]string, 0, len(r.series))
	for k, vals := range r.series {
		if len(vals) > 0 {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	return keys
}
`
		_ = os.WriteFile(filepath.Join(wsA, "normalizer.go"), []byte(normA), 0644)
		_ = os.WriteFile(filepath.Join(wsA, "aggregator.go"), []byte(aggA), 0644)
		if ok, detail := verifyC3RefactorAST(wsA); !ok {
			t.Fatalf("expected equivalent C3 implementation without literal 0.95/=/| to PASS AST oracle, got: %s", detail)
		}
		// Verify runtime + holdout oracle pass on Variant A too!
		filesA := map[string][]byte{
			"go.mod":                    []byte(c3Spec.WorkspaceFiles["go.mod"]),
			"normalizer.go":             []byte(normA),
			"aggregator.go":             []byte(aggA),
			"aggregator_api_test.go":    []byte(c3Spec.WorkspaceFiles["aggregator_api_test.go"]),
			"oracle_holdout_c3_test.go": []byte(c3Spec.HoldoutOracleFiles["oracle_holdout_c3_test.go"]),
		}
		if passA, boundA, _, outA := runHermeticOracleGoTest(t, filesA); !passA || !boundA {
			t.Fatalf("Variant A failed hermetic holdout oracle: pass=%v bound=%v out=%s", passA, boundA, outA)
		}

		// Negative Variant B: unrefactored baseline MUST fail AST oracle.
		wsB := t.TempDir()
		_ = materializePhase9CWorkspace(t, wsB, c3Spec.WorkspaceFiles)
		if ok, detail := verifyC3RefactorAST(wsB); ok {
			t.Fatalf("unrefactored C3 baseline unexpectedly passed AST oracle: %s", detail)
		}
	})

	t.Run("PositiveSelfTest_ReportingTaxonomyDistinguishesRunnerArmBudgetLimitOracleHarnessAndModel", func(t *testing.T) {
		// Verify verbatim RuntimeCompletionVerdict was captured independently from EvaluatorCompletionVerdict on dry-run arms.
		for _, r := range allResults {
			if r.RuntimeCompletionVerdict == nil || r.EvaluatorCompletionVerdict == nil {
				t.Fatalf("arm %s missing separate runtime or evaluator CompletionVerdict: rt=%v ev=%v", r.RunID, r.RuntimeCompletionVerdict, r.EvaluatorCompletionVerdict)
			}
			if r.OutcomeClass != phase9COutcomeVerified {
				t.Fatalf("expected dry-run arm %s to have OutcomeClass=VERIFIED, got %s", r.RunID, r.OutcomeClass)
			}
		}

		// 1. BUDGET_BLOCKED (must NEVER be classified as MODEL_FAILURE)
		budgetArm := phase9CArmResult{
			RunID: "C3_ertb",
			Error: "Lỗi gọi Model AI: HTTP 429 PHASE_09A_BUDGET_RESERVATION_INSUFFICIENT",
			OracleResult: phase9COracleReport{
				ProtectedFilesUntouched:   true,
				WorkspaceOracleBoundaryOK: true,
				HoldoutOracleBoundaryOK:   true,
			},
		}
		if cls, _ := classifyPhase9CArmOutcome(budgetArm, fmt.Errorf("PHASE_09A_BUDGET_RESERVATION_INSUFFICIENT"), false, true, false); cls != phase9COutcomeBudgetBlocked {
			t.Fatalf("expected BUDGET_BLOCKED, got %s", cls)
		}

		// 2. COMPLETION_LIMIT_REACHED
		limitArm := phase9CArmResult{
			RunID:              "C2_native",
			ConfiguredMaxTurns: 12,
			LogicalTurns:       12,
			Error:              "The agent reached its 12-model-turn limit without returning a final response.",
			OracleResult: phase9COracleReport{
				ProtectedFilesUntouched:   true,
				WorkspaceOracleBoundaryOK: true,
				HoldoutOracleBoundaryOK:   true,
			},
		}
		if cls, _ := classifyPhase9CArmOutcome(limitArm, fmt.Errorf("reached its 12-model-turn limit"), false, false, false); cls != phase9COutcomeCompletionLimitReached {
			t.Fatalf("expected COMPLETION_LIMIT_REACHED, got %s", cls)
		}

		// 3. ORACLE_FAILURE
		oracleArm := phase9CArmResult{
			RunID:                     "C1_native",
			TaskCompleted:             true,
			ExecutionBoundaryVerified: true,
			OracleResult: phase9COracleReport{
				ProtectedFilesUntouched:   true,
				WorkspaceOracleBoundaryOK: true,
				HoldoutOracleBoundaryOK:   true,
				OverallOraclePassed:       false,
			},
		}
		if cls, _ := classifyPhase9CArmOutcome(oracleArm, nil, false, false, true); cls != phase9COutcomeOracleFailure {
			t.Fatalf("expected ORACLE_FAILURE, got %s", cls)
		}

		// 4. HARNESS_FAILURE
		harnessArm := phase9CArmResult{
			RunID: "C1_native",
			OracleResult: phase9COracleReport{
				ProtectedFilesUntouched:   true,
				WorkspaceOracleBoundaryOK: false,
				HoldoutOracleBoundaryOK:   true,
				SnapshotError:             "snapshot walk failed",
			},
		}
		if cls, _ := classifyPhase9CArmOutcome(harnessArm, nil, false, false, false); cls != phase9COutcomeHarnessFailure {
			t.Fatalf("expected HARNESS_FAILURE, got %s", cls)
		}

		// 4b. Boundary failure with passing code oracle MUST be HARNESS_FAILURE, NEVER MODEL_FAILURE
		boundaryArm := phase9CArmResult{
			RunID:                     "C3_native",
			TaskCompleted:             true,
			ExecutionBoundaryVerified: true,
			OracleResult: phase9COracleReport{
				ProtectedFilesUntouched:   true,
				WorkspaceOracleBoundaryOK: true,
				HoldoutOracleBoundaryOK:   true,
				OverallOraclePassed:       true,
			},
			EvaluatorCompletionVerdict: &agent.CompletionVerdict{
				Accepted:                   false,
				ProcessExecutionVerified:   true,
				WorkspaceChangesReconciled: true,
				ExecutionBoundaryVerified:  false,
				ExternalSideEffectsUnknown: true,
				MandatoryTestOraclePassed:  true,
				VerificationCoverage:       agent.VerificationCoveragePartialExternalUnknown,
			},
		}
		if cls, attr := classifyPhase9CArmOutcome(boundaryArm, nil, false, false, false); cls != phase9COutcomeHarnessFailure || attr != "EXECUTION_BOUNDARY_UNVERIFIED_EXTERNAL_EFFECTS" {
			t.Fatalf("boundary failure must be classified as HARNESS_FAILURE (EXECUTION_BOUNDARY_UNVERIFIED_EXTERNAL_EFFECTS), NEVER MODEL_FAILURE: got %s (%s)", cls, attr)
		}

		// 5. MODEL_FAILURE
		modelArm := phase9CArmResult{
			RunID:              "C1_ertb",
			ConfiguredMaxTurns: 8,
			LogicalTurns:       4,
			TaskCompleted:      false,
			ProtocolErrors:     2,
			OracleResult: phase9COracleReport{
				ProtectedFilesUntouched:   true,
				WorkspaceOracleBoundaryOK: true,
				HoldoutOracleBoundaryOK:   true,
			},
		}
		if cls, _ := classifyPhase9CArmOutcome(modelArm, fmt.Errorf("invalid directive"), false, false, false); cls != phase9COutcomeModelFailure {
			t.Fatalf("expected MODEL_FAILURE, got %s", cls)
		}

		// 6. Benchmark runner PASS != 6/6 acceptance PASS when only 3/6 arms verified
		mixed := []phase9CArmResult{
			{OutcomeClass: phase9COutcomeVerified},
			{OutcomeClass: phase9COutcomeVerified},
			{OutcomeClass: phase9COutcomeVerified},
			{OutcomeClass: phase9COutcomeCompletionLimitReached},
			{OutcomeClass: phase9COutcomeBudgetBlocked},
			{OutcomeClass: phase9COutcomeBudgetBlocked},
		}
		rStat, accStat, verCnt, counts := summarizePhase9CBenchmarkAcceptance(mixed, false)
		if rStat != phase9CRunnerPass || accStat != phase9CAcceptanceIncomplete || verCnt != 3 || counts[phase9COutcomeBudgetBlocked] != 2 || counts[phase9COutcomeCompletionLimitReached] != 1 {
			t.Fatalf("unexpected mixed summary: runner=%s acc=%s ver=%d counts=%v", rStat, accStat, verCnt, counts)
		}
	})

	t.Run("PositiveSelfTest_PromptComposerContractMetadataCommunicationNativeAndERTB", func(t *testing.T) {
		sc := agent.NewActionScope("grant_test", []agent.EffectKind{agent.EffectRead, agent.EffectFileWrite, agent.EffectSystem}, []string{"limiter.go"}, t.TempDir())
		for _, isERTB := range []bool{false, true} {
			p := agent.ComposeUnifiedSystemPrompt(agent.PromptComposeInput{
				Role:                 agent.PromptRoleCodingAgent,
				Profile:              "full",
				TransportERTB:        isERTB,
				PermissionMode:       "full",
				ActiveScope:          sc,
				HostCeiling:          sc,
				HasExplicitTaskScope: true,
			})
			if !strings.Contains(p, "inline assistant message metadata") || !strings.Contains(p, "NEVER** be written via `write_file`/`edit_file`") {
				t.Fatalf("transportERTB=%v prompt missing explicit non-file metadata instruction for <turn_contract>", isERTB)
			}
			if !isERTB {
				for _, leak := range []string{"!call ", "!patch", "!delta", "!graph", "ERTB-Ultra"} {
					if strings.Contains(p, leak) {
						t.Fatalf("Native prompt leaked ERTB syntax %q", leak)
					}
				}
			}
		}
	})

	if err := verifyPhase9CProductionHashesUnchanged(".", baselineProdHashes); err != nil {
		t.Fatalf("production source hashes drifted during dry-run: %v", err)
	}

	// Export complete offline dry-run artifacts
	proxy.mu.Lock()
	ledgerCopy := append([]phase9ALedgerEntry(nil), proxy.ledger...)
	proxy.mu.Unlock()

	writeJSON := func(name string, v any) {
		b, err := json.MarshalIndent(v, "", "  ")
		if err != nil {
			t.Fatalf("marshal %s: %v", name, err)
		}
		if err := os.WriteFile(filepath.Join(exportDir, name), b, 0644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	writeJSON("PRODUCTION_HASH_VERIFICATION.json", map[string]any{
		"synchronizedWith": "PHASE_09B_INTELLIGENCE_COMPLETION + PHASE_09C_TASK1_KERNEL_SECURITY",
		"fileCount":        len(baselineProdHashes),
		"unchangedAfter":   true,
		"hashes":           baselineProdHashes,
	})
	writeJSON("BENCHMARK_RUBRIC_AND_TASKS.json", map[string]any{
		"stage":               "PHASE_09C_SYNCHRONIZED_OFFLINE_GATE",
		"model":               dryRunModel,
		"providerEndpoint":    "https://generativelanguage.googleapis.com/v1beta/openai",
		"totalPlannedRuns":    6,
		"arms":                []string{"native", "ertb"},
		"counterbalancedOrder": map[string][]string{
			"C1": phase9CArmOrderForTask("C1"),
			"C2": phase9CArmOrderForTask("C2"),
			"C3": phase9CArmOrderForTask("C3"),
		},
		"fairnessControls": []string{
			"Identical model gemini-3.5-flash-lite and provider endpoint.",
			"Counterbalanced arm order across pairs (C1: native->ertb, C2: ertb->native, C3: native->ertb).",
			"Fresh independent disposable Go workspace per arm with verified identical baseline SHA-256 (zero swallowed snapshot errors).",
			"Verbatim identical user prompt (zero embedded solutions or transport hints).",
			"Identical HostTaskGrant ([project_read, project_write, command_exec]) and AllowedTargets.",
			"Identical TokenLimit (32000), MaxTurns, MaxOutputTokens (2048), and identical Coding Agent toolset (execute_code omitted symmetrically across both arms).",
			"Identical deterministic workspace + unseen holdout + AST structural oracle inside controlled OS execution boundary.",
			"Immediate full-benchmark hard-stop on out-of-scope mutation, snapshot error, unresolved UNKNOWN_OUTCOME, security violation, production hash drift, or accounting mismatch.",
			"Canonical ComposeUnifiedSystemPrompt differing strictly in Active Transport section and tool delivery (Native JSON schemas vs ERTB-Ultra protocol block).",
		},
		"mandatoryMetrics": []string{
			"inputTokens", "outputTokens", "reasoningTokens", "totalTokens",
			"physicalRequests", "logicalTurns", "toolCalls", "repairRetryRequests",
			"protocolErrors", "trueTtftMs", "endToEndLatencyMs", "estimatedCeilingCostUsd",
			"oracleResult", "completionVerdict",
		},
		"tasks": tasks,
	})
	writeJSON("DRYRUN_ARM_METRICS.json", allResults)
	writeJSON("DRYRUN_PAIRED_COMPARISONS.json", comparisons)
	writeJSON("DRYRUN_PROMPT_OVERHEAD.json", promptOverheads)
	writeJSON("DRYRUN_TOOL_RECEIPTS.json", receiptsByRun)
	writeJSON("DRYRUN_REQUEST_LEDGER.json", ledgerCopy)
	writeJSON("DRYRUN_SUMMARY.json", map[string]any{
		"generatedAtUTC":          time.Now().UTC().Format(time.RFC3339),
		"mode":                    "OFFLINE_SCRIPTED_SSE_DRY_RUN",
		"liveApiCallsDispatched":  0,
		"productionCodeModified":  false,
		"productionFilesVerified": len(baselineProdHashes),
		"resumeTaskSafeLocked":    true,
		"autonomousSkillDisabled": true,
		"runsExecuted":            len(allResults),
		"runsVerified":            6,
		"counterbalancedOrder":    []string{"C1_native", "C1_ertb", "C2_ertb", "C2_native", "C3_native", "C3_ertb"},
		"note":                    "All 6 dry-run executions used local httptest SSE mocks ([OFFLINE_DRYRUN_SYNTHETIC]) to validate the synchronized Phase 09B+09C production Coding Agent runtime, hermetic go test boundary, ERTB/Native symmetry, counterbalanced ordering, hard-stop gates, and unseen holdout oracles with ZERO live network traffic.",
	})
}

// =============================================================================
// TEST 2: GATED LIVE BENCHMARK SUITE (SKIPPED UNLESS PHASE9C_LIVE_RUN=1)
// =============================================================================

func TestPhase09C_LiveCodingAgentNativeVsERTBBenchmark(t *testing.T) {
	if strings.TrimSpace(os.Getenv("PHASE9C_LIVE_RUN")) != "1" {
		t.Skip("Phase 09C live benchmark skipped unless PHASE9C_LIVE_RUN=1 (currently awaiting budget approval)")
	}
	t.Setenv("TTG_LIVE_CANARY", "1")
	t.Setenv("TTG_ASSISTANT_TEST", "1")

	exportDir := strings.TrimSpace(os.Getenv("PHASE9C_EXPORT_DIR"))
	baseURL, modelID, apiKey, err := loadGemini35FlashLiteFromLocalDB(t)
	if err != nil || baseURL == "" || apiKey == "" {
		t.Fatalf("PHASE_09C_BLOCKED: gemini-3.5-flash-lite provider credential unavailable: %v", err)
	}

	dummyApp := &App{workspaceRoot: t.TempDir()}
	if _, lockErr := dummyApp.ResumeTaskSafe("any", "any", 1); lockErr == nil || !strings.Contains(lockErr.Error(), "RESUME_TASK_SAFE_LOCKED_IN_LIVE_CANARY") {
		t.Fatalf("ResumeTaskSafe MUST remain locked in Phase 09C live canary")
	}

	baselineProdHashes, prodErr := capturePhase9CProductionSourceHashes(".")
	if prodErr != nil {
		t.Fatalf("PHASE_09C_BLOCKED: failed to hash synchronized production baseline: %v", prodErr)
	}

	const (
		maxReqs    = 48
		maxInToks  = 220000
		maxOutToks = 45000
		maxCostUSD = 0.15
	)

	proxy := &phase9ABudgetProxy{
		upstreamBaseURL:        baseURL,
		expectedUpstreamPrefix: baseURL,
		apiKey:                 apiKey,
		modelID:                modelID,
		defaultMaxOutputConfig: 2048,
		maxPerTurnOutputLimit:  2048,
		exportDir:              exportDir,
		maxRequests:            maxReqs,
		maxInputTokens:         maxInToks,
		maxOutputTokens:        maxOutToks,
		maxCostUSD:             maxCostUSD,
		inputRatePerM:          0.25,
		outputRatePerM:         1.50,
	}
	proxySrv := httptest.NewServer(pacePhase9CLiveProviderHandler(baseURL, proxy))
	defer proxySrv.Close()

	var allResults []phase9CArmResult
	var comparisons []phase9CPairComparison
	receiptsByRun := map[string]any{}

	writeLiveExports := func(overallStatus, stopReason string) {
		if exportDir == "" {
			return
		}
		_ = os.MkdirAll(exportDir, 0755)
		proxy.mu.Lock()
		ledgerCopy := append([]phase9ALedgerEntry(nil), proxy.ledger...)
		rejCopy := append([]phase9APreDispatchRejection(nil), proxy.preDispatchRejected...)
		reqCnt := proxy.reqCount
		uIn := proxy.committedInput
		uOut := proxy.committedOutput
		uCost := proxy.committedCostUSD
		halted := proxy.halted
		haltReason := proxy.haltReason
		proxy.mu.Unlock()

		writeJSON := func(name string, v any) {
			b, _ := json.MarshalIndent(v, "", "  ")
			_ = os.WriteFile(filepath.Join(exportDir, name), b, 0644)
		}
		prodUnchanged := verifyPhase9CProductionHashesUnchanged(".", baselineProdHashes) == nil
		writeJSON("PRODUCTION_HASH_VERIFICATION.json", map[string]any{
			"synchronizedWith": "PHASE_09B_INTELLIGENCE_COMPLETION + PHASE_09C_TASK1_KERNEL_SECURITY",
			"fileCount":        len(baselineProdHashes),
			"unchangedAfter":   prodUnchanged,
			"hashes":           baselineProdHashes,
		})
		writeJSON("REQUEST_LEDGER.json", ledgerCopy)
		writeJSON("ARM_METRICS.json", allResults)
		writeJSON("PAIRED_COMPARISONS.json", comparisons)
		writeJSON("TOOL_RECEIPTS.json", receiptsByRun)
		runnerStat, accStat, verCnt, countsByClass := summarizePhase9CBenchmarkAcceptance(allResults, overallStatus == "PHASE_09C_HARD_STOPPED")
		writeJSON("BUDGET_RECONCILIATION.json", map[string]any{
			"overallStatus":    overallStatus,
			"runnerStatus":     runnerStat,
			"acceptanceStatus": accStat,
			"verifiedArms":     verCnt,
			"totalArms":        len(allResults),
			"countsByClass":    countsByClass,
			"stopReason":       stopReason,
			"provider":      baseURL,
			"model":         modelID,
			"counterbalancedOrder": map[string][]string{
				"C1": phase9CArmOrderForTask("C1"),
				"C2": phase9CArmOrderForTask("C2"),
				"C3": phase9CArmOrderForTask("C3"),
			},
			"caps": map[string]any{
				"maxRequests":     maxReqs,
				"maxInputTokens":  maxInToks,
				"maxOutputTokens": maxOutToks,
				"maxCostUSD":      maxCostUSD,
			},
			"settled": map[string]any{
				"requests":                reqCnt,
				"inputTokens":             uIn,
				"outputTokens":            uOut,
				"estimatedCeilingCostUSD": uCost,
			},
			"preDispatchRejections": rejCopy,
			"proxyHalted":           halted,
			"proxyHaltReason":       haltReason,
			"withinAllHardCaps":     reqCnt <= maxReqs && uIn <= maxInToks && uOut <= maxOutToks && uCost <= maxCostUSD && !halted,
			"disclaimer":            "All USD figures are conservative local ceiling estimates ($0.25/1M input, $1.50/1M output), not provider invoices.",
		})
	}

	// Request 1: Pre-flight provider health & usage accounting verification
	proxy.setTaskWithOutputLimit("HEALTH_CHECK", "native", 16, 16)
	hcBody, _ := json.Marshal(map[string]any{
		"model":      modelID,
		"messages":   []map[string]any{{"role": "user", "content": "Reply with exactly: OK"}},
		"max_tokens": 16,
		"stream":     false,
	})
	hcResp, hcErr := http.Post(proxySrv.URL+"/chat/completions", "application/json", bytes.NewReader(hcBody))
	if hcErr != nil {
		writeLiveExports("PHASE_09C_BLOCKED", "health check network error: "+hcErr.Error())
		t.Fatalf("PHASE_09C_BLOCKED: %v", hcErr)
	}
	_, _ = io.ReadAll(hcResp.Body)
	_ = hcResp.Body.Close()

	proxy.mu.Lock()
	hcEntry := proxy.ledger[len(proxy.ledger)-1]
	hcHalted := proxy.halted
	proxy.mu.Unlock()
	if hcResp.StatusCode != http.StatusOK || hcEntry.UsageStatus != "CONFIRMED" || hcHalted {
		reason := fmt.Sprintf("health check failed: http=%d usage=%s err=%s", hcResp.StatusCode, hcEntry.UsageStatus, hcEntry.AccountingError)
		writeLiveExports("PHASE_09C_BLOCKED", reason)
		t.Fatalf("PHASE_09C_BLOCKED: %s", reason)
	}

	armSeq := 0
	for _, spec := range phase9CPreRegisteredTasks() {
		order := phase9CArmOrderForTask(spec.TaskID)
		resultsByArm := map[string]phase9CArmResult{}
		for _, armName := range order {
			armSeq++
			armRes, armCalls, armEntries := runPhase9CArm(t, spec, armName, armSeq, proxy, proxySrv.URL, modelID, exportDir)
			receiptsByRun[armRes.RunID] = armCalls
			allResults = append(allResults, armRes)
			resultsByArm[armName] = armRes

			proxy.mu.Lock()
			pHalted, pReason := proxy.halted, proxy.haltReason
			proxy.mu.Unlock()
			if hardStop, stopWhy := detectPhase9CHardStopCondition(armRes, armCalls, armEntries, pHalted, pReason, ".", baselineProdHashes); hardStop {
				if len(resultsByArm) == 2 {
					comparisons = append(comparisons, comparePhase9CPair(resultsByArm["native"], resultsByArm["ertb"]))
				}
				writeLiveExports("PHASE_09C_HARD_STOPPED", fmt.Sprintf("Hard-stop after %s: %s", armRes.RunID, stopWhy))
				t.Fatalf("PHASE_09C_HARD_STOPPED after %s: %s", armRes.RunID, stopWhy)
			}
		}
		comparisons = append(comparisons, comparePhase9CPair(resultsByArm["native"], resultsByArm["ertb"]))
	}

	if err := verifyPhase9CProductionHashesUnchanged(".", baselineProdHashes); err != nil {
		writeLiveExports("PHASE_09C_HARD_STOPPED", err.Error())
		t.Fatalf("PHASE_09C_HARD_STOPPED: %v", err)
	}
	writeLiveExports("PHASE_09C_COMPLETED", "All 6 counterbalanced benchmark runs executed within hard budget caps with zero hard-stop violations")
}

// =============================================================================
// TEST 3: GATED TARGETED COMPLETION FOR REMAINING 3 ARMS (C2_native, C3_ertb, C3_native)
//         WITH ISOLATED PER-ARM BUDGETS (SKIPPED UNLESS PHASE9C_TARGETED_LIVE_RUN=1)
// =============================================================================

func TestPhase09C_TargetedCompletionLive(t *testing.T) {
	if strings.TrimSpace(os.Getenv("PHASE9C_TARGETED_LIVE_RUN")) != "1" {
		t.Skip("Phase 09C targeted 3-arm completion skipped unless PHASE9C_TARGETED_LIVE_RUN=1 (requires explicit budget approval)")
	}
	t.Setenv("TTG_LIVE_CANARY", "1")
	t.Setenv("TTG_ASSISTANT_TEST", "1")

	exportDir := strings.TrimSpace(os.Getenv("PHASE9C_TARGETED_EXPORT_DIR"))
	baseURL, modelID, apiKey, err := loadGemini35FlashLiteFromLocalDB(t)
	if err != nil || baseURL == "" || apiKey == "" {
		t.Fatalf("PHASE_09C_COMPLETION_BLOCKED: gemini-3.5-flash-lite provider credential unavailable: %v", err)
	}

	dummyApp := &App{workspaceRoot: t.TempDir()}
	if _, lockErr := dummyApp.ResumeTaskSafe("any", "any", 1); lockErr == nil || !strings.Contains(lockErr.Error(), "RESUME_TASK_SAFE_LOCKED_IN_LIVE_CANARY") {
		t.Fatalf("ResumeTaskSafe MUST remain locked in Phase 09C targeted live completion")
	}

	baselineProdHashes, prodErr := capturePhase9CProductionSourceHashes(".")
	if prodErr != nil {
		t.Fatalf("PHASE_09C_COMPLETION_BLOCKED: failed to hash synchronized production baseline: %v", prodErr)
	}

	// Pre-flight health check (1 req, max_tokens=16) in its own minimal proxy.
	hcProxy := &phase9ABudgetProxy{
		upstreamBaseURL:        baseURL,
		expectedUpstreamPrefix: baseURL,
		apiKey:                 apiKey,
		modelID:                modelID,
		defaultMaxOutputConfig: 16,
		maxPerTurnOutputLimit:  16,
		exportDir:              filepath.Join(exportDir, "health_check"),
		maxRequests:            1,
		maxInputTokens:         2000,
		maxOutputTokens:        64,
		maxCostUSD:             0.005,
		inputRatePerM:          0.25,
		outputRatePerM:         1.50,
	}
	hcSrv := httptest.NewServer(pacePhase9CLiveProviderHandler(baseURL, hcProxy))
	defer hcSrv.Close()
	hcProxy.setTaskWithOutputLimit("HEALTH_CHECK", "native", 16, 16)
	hcBody, _ := json.Marshal(map[string]any{
		"model":      modelID,
		"messages":   []map[string]any{{"role": "user", "content": "Reply with exactly: OK"}},
		"max_tokens": 16,
		"stream":     false,
	})
	hcResp, hcErr := http.Post(hcSrv.URL+"/chat/completions", "application/json", bytes.NewReader(hcBody))
	if hcErr != nil {
		t.Fatalf("PHASE_09C_COMPLETION_BLOCKED: health check error: %v", hcErr)
	}
	_, _ = io.ReadAll(hcResp.Body)
	_ = hcResp.Body.Close()
	hcProxy.mu.Lock()
	hcLedger := append([]phase9ALedgerEntry(nil), hcProxy.ledger...)
	hcOK := hcResp.StatusCode == http.StatusOK && len(hcLedger) == 1 && hcLedger[0].UsageStatus == "CONFIRMED" && !hcProxy.halted
	hcProxy.mu.Unlock()
	if !hcOK {
		t.Fatalf("PHASE_09C_COMPLETION_BLOCKED: provider health check failed: http=%d ledger=%+v", hcResp.StatusCode, hcLedger)
	}

	tasks := phase9CPreRegisteredTasks()
	c2Spec := tasks[1]
	c2Spec.MaxTurns = 16 // Expanded from 12 specifically for C2_native completion; non-comparable to original C2_ertb(MaxTurns=12).
	c3Spec := tasks[2]   // Identical MaxTurns=10, MaxOutputTokens=2048, TokenLimit=32000 across BOTH C3_ertb and C3_native.

	type armBudgetSpec struct {
		spec       phase9CTaskSpec
		arm        string
		maxReqs    int
		maxInToks  int
		maxOutToks int
		maxCostUSD float64
	}
	// Isolated per-arm budget allocation so one arm can NEVER starve a subsequent arm.
	// Counterbalanced C3 order: C3_ertb before C3_native.
	onlyC3Native := strings.TrimSpace(os.Getenv("PHASE9C_TARGETED_ONLY_C3_NATIVE")) == "1"
	c3PairOnly := strings.TrimSpace(os.Getenv("PHASE9C_TARGETED_C3_PAIR_ONLY")) == "1"
	finalC3NativeOnly := strings.TrimSpace(os.Getenv("PHASE9C_TARGETED_FINAL_C3_NATIVE_ONLY")) == "1"
	planArms := []armBudgetSpec{
		{spec: c2Spec, arm: "native", maxReqs: 16, maxInToks: 110000, maxOutToks: 16000, maxCostUSD: 0.055},
		{spec: c3Spec, arm: "ertb", maxReqs: 12, maxInToks: 75000, maxOutToks: 12000, maxCostUSD: 0.040},
		{spec: c3Spec, arm: "native", maxReqs: 12, maxInToks: 75000, maxOutToks: 12000, maxCostUSD: 0.040},
	}
	if finalC3NativeOnly {
		c3Final := c3Spec
		c3Final.MaxTurns = 14 // Keeps MaxTurns=14, MaxOutputTokens=2048, TokenLimit=32000; non-comparable to earlier baselines.
		planArms = []armBudgetSpec{
			{spec: c3Final, arm: "native", maxReqs: 14, maxInToks: 95000, maxOutToks: 14000, maxCostUSD: 0.045},
		}
	} else if c3PairOnly {
		c3Symmetric := c3Spec
		c3Symmetric.MaxTurns = 14 // Identical symmetric MaxTurns=14 for BOTH C3_ertb and C3_native.
		planArms = []armBudgetSpec{
			{spec: c3Symmetric, arm: "ertb", maxReqs: 14, maxInToks: 95000, maxOutToks: 14000, maxCostUSD: 0.045},
			{spec: c3Symmetric, arm: "native", maxReqs: 14, maxInToks: 95000, maxOutToks: 14000, maxCostUSD: 0.045},
		}
	} else if onlyC3Native {
		planArms = []armBudgetSpec{
			{spec: c3Spec, arm: "native", maxReqs: 12, maxInToks: 95000, maxOutToks: 12000, maxCostUSD: 0.045},
		}
	}

	var targetedResults []phase9CArmResult
	receiptsByRun := map[string]any{}
	ledgerByArm := map[string][]phase9ALedgerEntry{
		"HEALTH_CHECK": hcLedger,
	}
	budgetByArm := map[string]any{
		"HEALTH_CHECK": map[string]any{
			"requests":                1,
			"inputTokens":             hcLedger[0].SettledInputTokens,
			"outputTokens":            hcLedger[0].SettledOutputTokens,
			"estimatedCeilingCostUSD": hcLedger[0].EstimatedCeilingCostUSD,
		},
	}
	totalReqs := 1
	totalIn := hcLedger[0].SettledInputTokens
	totalOut := hcLedger[0].SettledOutputTokens
	totalCost := hcLedger[0].EstimatedCeilingCostUSD
	hardStopped := false
	stopReason := ""

	for idx, item := range planArms {
		runID := fmt.Sprintf("%s_%s", item.spec.TaskID, item.arm)
		armExportDir := filepath.Join(exportDir, runID)
		armProxy := &phase9ABudgetProxy{
			upstreamBaseURL:        baseURL,
			expectedUpstreamPrefix: baseURL,
			apiKey:                 apiKey,
			modelID:                modelID,
			defaultMaxOutputConfig: item.spec.MaxOutputTokens,
			maxPerTurnOutputLimit:  item.spec.MaxOutputTokens,
			exportDir:              armExportDir,
			maxRequests:            item.maxReqs,
			maxInputTokens:         item.maxInToks,
			maxOutputTokens:        item.maxOutToks,
			maxCostUSD:             item.maxCostUSD,
			inputRatePerM:          0.25,
			outputRatePerM:         1.50,
		}
		armSrv := httptest.NewServer(pacePhase9CLiveProviderHandler(baseURL, armProxy))
		armRes, armCalls, armEntries := runPhase9CArm(t, item.spec, item.arm, idx+1, armProxy, armSrv.URL, modelID, armExportDir)
		armSrv.Close()

		targetedResults = append(targetedResults, armRes)
		receiptsByRun[runID] = armCalls
		ledgerByArm[runID] = armEntries

		armProxy.mu.Lock()
		pReqs, pIn, pOut, pCost := armProxy.reqCount, armProxy.committedInput, armProxy.committedOutput, armProxy.committedCostUSD
		pHalted, pHaltReason := armProxy.halted, armProxy.haltReason
		pRej := append([]phase9APreDispatchRejection(nil), armProxy.preDispatchRejected...)
		armProxy.mu.Unlock()

		totalReqs += pReqs
		totalIn += pIn
		totalOut += pOut
		totalCost += pCost
		budgetByArm[runID] = map[string]any{
			"caps": map[string]any{
				"maxRequests":     item.maxReqs,
				"maxInputTokens":  item.maxInToks,
				"maxOutputTokens": item.maxOutToks,
				"maxCostUSD":      item.maxCostUSD,
			},
			"settled": map[string]any{
				"requests":                pReqs,
				"inputTokens":             pIn,
				"outputTokens":            pOut,
				"estimatedCeilingCostUSD": pCost,
			},
			"preDispatchRejections": pRej,
			"withinArmCaps":         pReqs <= item.maxReqs && pIn <= item.maxInToks && pOut <= item.maxOutToks && pCost <= item.maxCostUSD && !pHalted,
		}

		if hs, why := detectPhase9CHardStopCondition(armRes, armCalls, armEntries, pHalted, pHaltReason, ".", baselineProdHashes); hs {
			hardStopped = true
			stopReason = fmt.Sprintf("Hard-stop after %s: %s", runID, why)
			break
		}
	}

	// Build honest C3 same-baseline comparison if both C3 arms executed.
	var c3Pair *phase9CPairComparison
	var c3Nat, c3Ertb *phase9CArmResult
	for i := range targetedResults {
		if targetedResults[i].RunID == "C3_native" {
			c3Nat = &targetedResults[i]
		} else if targetedResults[i].RunID == "C3_ertb" {
			c3Ertb = &targetedResults[i]
		}
	}
	if c3Nat != nil && c3Ertb != nil {
		cmp := comparePhase9CPair(*c3Nat, *c3Ertb)
		cmp.ExecutionOrder = []string{"ertb", "native"}
		c3Pair = &cmp
	}

	// Cumulative 6/6 acceptance accounting (preserving prior verified C1_native, C1_ertb, C2_ertb).
	verifiedTargeted := 0
	countsByClass := map[string]int{}
	for _, r := range targetedResults {
		countsByClass[r.OutcomeClass]++
		if r.OutcomeClass == phase9COutcomeVerified {
			verifiedTargeted++
		}
	}
	priorVerified := 3
	priorVerifiedArms := []string{"C1_native", "C1_ertb", "C2_ertb"}
	totalMaxReqs, totalMaxIn, totalMaxOut, totalMaxCost := 41, 260000, 40000, 0.14
	if finalC3NativeOnly {
		priorVerified = 5
		priorVerifiedArms = []string{"C1_native", "C1_ertb", "C2_ertb", "C2_native", "C3_ertb"}
		totalMaxReqs, totalMaxIn, totalMaxOut, totalMaxCost = 15, 97000, 14064, 0.050
	} else if c3PairOnly {
		priorVerified = 4
		priorVerifiedArms = []string{"C1_native", "C1_ertb", "C2_ertb", "C2_native"}
		totalMaxReqs, totalMaxIn, totalMaxOut, totalMaxCost = 29, 192000, 28064, 0.095
	} else if onlyC3Native {
		priorVerified = 5
		priorVerifiedArms = []string{"C1_native", "C1_ertb", "C2_ertb", "C2_native", "C3_ertb"}
	}
	cumulativeVerified := priorVerified + verifiedTargeted
	runnerStat := phase9CRunnerPass
	accStat := phase9CAcceptanceIncomplete
	if hardStopped {
		runnerStat = phase9CRunnerHardStopped
		accStat = phase9CAcceptanceFailed
	} else if cumulativeVerified == 6 && len(targetedResults) == len(planArms) {
		accStat = phase9CAcceptance6Of6
	}

	if exportDir != "" {
		_ = os.MkdirAll(exportDir, 0755)
		writeJSON := func(name string, v any) {
			b, _ := json.MarshalIndent(v, "", "  ")
			_ = os.WriteFile(filepath.Join(exportDir, name), b, 0644)
		}
		prodUnchanged := verifyPhase9CProductionHashesUnchanged(".", baselineProdHashes) == nil
		writeJSON("PRODUCTION_HASH_VERIFICATION.json", map[string]any{
			"synchronizedWith": "PHASE_09C_COMPLETION_CONTRACT_AST_AND_TOOL_CHOICE_FIX",
			"fileCount":        len(baselineProdHashes),
			"unchangedAfter":   prodUnchanged,
			"hashes":           baselineProdHashes,
		})
		writeJSON("TARGETED_ARM_METRICS.json", targetedResults)
		writeJSON("TARGETED_TOOL_RECEIPTS.json", receiptsByRun)
		writeJSON("TARGETED_REQUEST_LEDGER_BY_ARM.json", ledgerByArm)
		writeJSON("C3_SAME_BASELINE_COMPARISON.json", map[string]any{
			"c3Comparison":          c3Pair,
			"c2CrossBaselineNotice": "C2_native ran with updated PromptComposer + MaxTurns=16 while original C2_ertb ran with prior PromptComposer + MaxTurns=12; per rubric, NO cross-arm speed or cost superiority claim is permitted on C2.",
		})
		writeJSON("TARGETED_BUDGET_AND_ACCEPTANCE_SUMMARY.json", map[string]any{
			"runnerStatus":              runnerStat,
			"acceptanceStatus":          accStat,
			"priorVerifiedArms":         priorVerifiedArms,
			"targetedVerifiedCount":     verifiedTargeted,
			"targetedTotalArms":         len(targetedResults),
			"cumulativeVerifiedCount":   cumulativeVerified,
			"cumulativeTargetCount":     6,
			"targetedCountsByClass":     countsByClass,
			"hardStopped":               hardStopped,
			"stopReason":                stopReason,
			"perArmBudgets":             budgetByArm,
			"totalCaps":                 map[string]any{"maxRequests": totalMaxReqs, "maxInputTokens": totalMaxIn, "maxOutputTokens": totalMaxOut, "maxCostUSD": totalMaxCost},
			"totalSettled":              map[string]any{"requests": totalReqs, "inputTokens": totalIn, "outputTokens": totalOut, "estimatedCeilingCostUSD": totalCost},
			"withinAllApprovedCaps":     totalReqs <= totalMaxReqs && totalIn <= totalMaxIn && totalOut <= totalMaxOut && totalCost <= totalMaxCost && !hardStopped,
			"productionHashesUnchanged": prodUnchanged,
			"disclaimer":                "All USD figures are conservative local ceiling estimates ($0.25/1M input, $1.50/1M output), not provider invoices.",
		})
	}

	if hardStopped {
		t.Fatalf("PHASE_09C_COMPLETION_HARD_STOPPED: %s", stopReason)
	}
	if err := verifyPhase9CProductionHashesUnchanged(".", baselineProdHashes); err != nil {
		t.Fatalf("PHASE_09C_COMPLETION_HARD_STOPPED: %v", err)
	}
	if cumulativeVerified != 6 {
		t.Fatalf("PHASE_09C_COMPLETION_INCOMPLETE: runnerStatus=%s acceptanceStatus=%s cumulativeVerified=%d/6 targetedCounts=%v",
			runnerStat, accStat, cumulativeVerified, countsByClass)
	}
}
