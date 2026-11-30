package causal

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"ttgide/internal/agent"
	"ttgide/internal/capabilities"
	tfContext "ttgide/internal/context"
	"ttgide/internal/experiments"
	"ttgide/internal/impact"
)

// ResearchSessionEvent represents a real backend lifecycle event emitted when the Agent
// invokes a Research Lab tool via Harness 2.0, linking chat/task sessions to Research Lab state.
type ResearchSessionEvent struct {
	ResearchID      string `json:"researchId"`
	ChatSessionID   string `json:"chatSessionId"`
	WorkspaceRoot   string `json:"workspaceRoot,omitempty"`
	TaskID          string `json:"taskId"`
	Lab             string `json:"lab"`      // living | causal | experiments | learning
	ToolName        string `json:"toolName"` // living_codebase_analyze, etc.
	Status          string `json:"status"`   // RUNNING | WAITING_APPROVAL | COMPLETED | FAILED | CANCELED | UNKNOWN_OUTCOME
	Summary         string `json:"summary"`
	ExperimentID    string `json:"experimentId,omitempty"`
	InvestigationID string `json:"investigationId,omitempty"`
	OracleDigest    string `json:"oracleDigest,omitempty"`
	Winner          string `json:"winner,omitempty"`
	Error           string `json:"error,omitempty"`
	Timestamp       string `json:"timestamp"`
}

// ResearchLabToolDeps wires existing TTG Research Lab managers into capabilities.Manager
// as thin tool adapters. It creates NO second runtime, executor, WAL, or permission engine.
type ResearchLabToolDeps struct {
	Workspace  string
	Index      *impact.LivingIndex
	Causal     *Engine
	ExpManager *experiments.Manager
	Learning   *tfContext.LearningManager

	// Optional lazy resolvers for production desktop startup (when DB/managers initialize in startup(ctx)).
	GetIndex      func() (*impact.LivingIndex, error)
	GetCausal     func() (*Engine, error)
	GetExpManager func() (*experiments.Manager, error)
	GetLearning   func() (*tfContext.LearningManager, func(), error)

	// Optional production isolation guards:
	// - GetWorkspace verifies this tool registration still belongs to the active workspace.
	// - RequireSession rejects calls without a valid chat/task session ID.
	// - VerifySessionAccess verifies persisted cross-session / cross-workspace ownership after restart.
	GetWorkspace        func() string
	RequireSession      bool
	VerifySessionAccess func(chatSessionID, workspace, experimentID, investigationID string) error

	// Optional host-only independent oracle resolver for workspace-backed autonomous research
	// (Phase 13). Oracle source code NEVER enters the model context or tool outputs.
	ResolveWorkspaceOracle func(workspace string) (experiments.WorkspaceOracleBinding, error)

	// Optional real backend event sink for Vibe <-> Research Lab synchronization.
	OnResearchEvent func(ev ResearchSessionEvent)
}

type ownedInvestigation struct {
	inv           Investigation
	chatSessionID string
	workspace     string
}

type ownedExperiment struct {
	exp           experiments.Experiment
	chatSessionID string
	workspace     string
}

func (d ResearchLabToolDeps) resolveIndex() (*impact.LivingIndex, error) {
	if d.Index != nil {
		return d.Index, nil
	}
	if d.GetIndex != nil {
		return d.GetIndex()
	}
	return nil, fmt.Errorf("LIVING_INDEX_UNAVAILABLE")
}

func (d ResearchLabToolDeps) resolveCausal() (*Engine, error) {
	if d.Causal != nil {
		return d.Causal, nil
	}
	if d.GetCausal != nil {
		return d.GetCausal()
	}
	return nil, fmt.Errorf("CAUSAL_ENGINE_UNAVAILABLE")
}

func (d ResearchLabToolDeps) resolveExpManager() (*experiments.Manager, error) {
	if d.ExpManager != nil {
		return d.ExpManager, nil
	}
	if d.GetExpManager != nil {
		return d.GetExpManager()
	}
	return nil, fmt.Errorf("EXPERIMENT_MANAGER_UNAVAILABLE")
}

func (d ResearchLabToolDeps) resolveLearning() (*tfContext.LearningManager, func(), error) {
	if d.Learning != nil {
		return d.Learning, func() {}, nil
	}
	if d.GetLearning != nil {
		return d.GetLearning()
	}
	return nil, nil, fmt.Errorf("LEARNING_MANAGER_UNAVAILABLE")
}

func resolveChatSessionID(ctx context.Context) string {
	if id := strings.TrimSpace(agent.SessionIDFromContext(ctx)); id != "" {
		return id
	}
	return strings.TrimSpace(capabilities.TaskParent(ctx).SessionID)
}

func sameWorkspacePath(a, b string) bool {
	ca := strings.TrimSpace(a)
	cb := strings.TrimSpace(b)
	if ca == "" || cb == "" {
		return false
	}
	return strings.EqualFold(filepath.Clean(ca), filepath.Clean(cb))
}

func validateResearchContext(ctx context.Context, deps ResearchLabToolDeps) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if strings.TrimSpace(deps.Workspace) == "" {
		return "", fmt.Errorf("INVALID_WORKSPACE: empty workspace")
	}
	if deps.GetWorkspace != nil {
		active := strings.TrimSpace(deps.GetWorkspace())
		if active == "" || !sameWorkspacePath(active, deps.Workspace) {
			return "", fmt.Errorf("WORKSPACE_MISMATCH: tool workspace %q != active workspace %q", deps.Workspace, active)
		}
	}
	sessionID := resolveChatSessionID(ctx)
	if deps.RequireSession && sessionID == "" {
		return "", fmt.Errorf("INVALID_SESSION: missing active chat session")
	}
	return sessionID, nil
}

func emitResearchEvent(deps ResearchLabToolDeps, ctx context.Context, ev ResearchSessionEvent) {
	if deps.OnResearchEvent == nil {
		return
	}
	parent := capabilities.TaskParent(ctx)
	if ev.ChatSessionID == "" {
		ev.ChatSessionID = resolveChatSessionID(ctx)
	}
	if ev.WorkspaceRoot == "" {
		ev.WorkspaceRoot = deps.Workspace
	}
	if ev.TaskID == "" {
		ev.TaskID = parent.NativeID
	}
	if ev.Timestamp == "" {
		ev.Timestamp = time.Now().UTC().Format(time.RFC3339)
	}
	if ev.ResearchID == "" {
		switch {
		case ev.ExperimentID != "":
			ev.ResearchID = ev.ExperimentID
		case ev.InvestigationID != "":
			ev.ResearchID = ev.InvestigationID
		case ev.ChatSessionID != "":
			ev.ResearchID = "res_" + ev.ChatSessionID + "_" + ev.Lab
		default:
			ev.ResearchID = fmt.Sprintf("res_%d", time.Now().UnixNano())
		}
	}
	deps.OnResearchEvent(ev)
}

func statusFromError(ctx context.Context, err error) string {
	if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
		return "CANCELED"
	}
	return "FAILED"
}

func findVerifiedOracleTrial(exp experiments.Experiment, expectedID string) (experiments.Trial, bool) {
	if expectedID == "" || exp.ID != expectedID {
		return experiments.Trial{}, false
	}
	if exp.Canceled || exp.Archived {
		return experiments.Trial{}, false
	}
	if strings.TrimSpace(exp.Baseline.Fingerprint) == "" || strings.TrimSpace(exp.OracleDigest) == "" || strings.TrimSpace(exp.Checksum) == "" {
		return experiments.Trial{}, false
	}
	for _, tr := range exp.Trials {
		if tr.Outcome != experiments.ValidTrial {
			continue
		}
		if strings.TrimSpace(tr.ID) == "" || strings.TrimSpace(tr.SourceFingerprint) == "" || strings.TrimSpace(tr.RawSHA256) == "" {
			continue
		}
		if strings.TrimSpace(tr.CommonOracle) == "" || tr.CommonOracle != exp.OracleDigest {
			continue
		}
		return tr, true
	}
	return experiments.Trial{}, false
}

// findVerifiedNegativeTrial locates a real, provenance-bound completed trial from an experiment
// that established a valid negative finding (TEST_FAILED, WORSE, or EQUIVALENT without improvement).
func findVerifiedNegativeTrial(exp experiments.Experiment, expectedID string) (experiments.Trial, bool) {
	if expectedID == "" || exp.ID != expectedID || exp.Canceled || exp.Archived {
		return experiments.Trial{}, false
	}
	if strings.TrimSpace(exp.Baseline.Fingerprint) == "" || strings.TrimSpace(exp.OracleDigest) == "" || strings.TrimSpace(exp.Checksum) == "" {
		return experiments.Trial{}, false
	}
	for _, tr := range exp.Trials {
		if tr.Arm == "baseline" {
			continue
		}
		if tr.Outcome != experiments.TestFailed && tr.Outcome != experiments.ValidTrial {
			continue
		}
		if strings.TrimSpace(tr.ID) == "" || strings.TrimSpace(tr.SourceFingerprint) == "" || strings.TrimSpace(tr.RawSHA256) == "" {
			continue
		}
		if strings.TrimSpace(tr.CommonOracle) == "" || tr.CommonOracle != exp.OracleDigest {
			continue
		}
		if tr.Outcome == experiments.TestFailed || exp.Decision.Outcome == experiments.Worse || exp.Decision.Outcome == experiments.Equivalent || exp.Decision.Outcome == experiments.NoDecision {
			return tr, true
		}
	}
	return experiments.Trial{}, false
}

// Host-verified hypothesis status constants (strictly computed by host from authentic Experiment readback).
const (
	HostHypUnverified   = "UNVERIFIED"
	HostHypSupported    = "HOST_VERIFIED_SUPPORTED"
	HostHypRefuted      = "HOST_VERIFIED_REFUTED"
	HostHypInconclusive = "HOST_VERIFIED_INCONCLUSIVE"
)

// ResearchHypothesisEntry is persisted per-session in the Research Lab hypothesis ledger
// with strict separation between model-proposed status and host-verified oracle status.
type ResearchHypothesisEntry struct {
	ID                  string   `json:"id"`
	Revision            uint64   `json:"revision"`
	SessionID           string   `json:"sessionId"`
	Workspace           string   `json:"workspace"`
	Title               string   `json:"title"`
	Rationale           string   `json:"rationale"`
	PredictedEffect     string   `json:"predictedEffect"`
	PlannedExperiment   string   `json:"plannedExperiment,omitempty"`
	SourceRefs          []string `json:"sourceRefs,omitempty"`
	ModelProposedStatus string   `json:"modelProposedStatus"` // PROPOSED | TESTING | SUPPORTED | REFUTED | PIVOTED | INCONCLUSIVE
	HostVerifiedStatus  string   `json:"hostVerifiedStatus"`  // UNVERIFIED | HOST_VERIFIED_SUPPORTED | HOST_VERIFIED_REFUTED | HOST_VERIFIED_INCONCLUSIVE
	Status              string   `json:"status"`              // Legacy display mirror of HostVerifiedStatus (or PROPOSED/TESTING before verification)
	BoundExperimentID   string   `json:"boundExperimentId,omitempty"`
	CandidateArm        string   `json:"candidateArm,omitempty"`
	SourceFingerprint   string   `json:"sourceFingerprint,omitempty"`
	OracleDigest        string   `json:"oracleDigest,omitempty"`
	TrialIDs            []string `json:"trialIds,omitempty"`
	EvidenceDigest      string   `json:"evidenceDigest,omitempty"`
	ExperimentIDs       []string `json:"experimentIds,omitempty"`
	FailureAnalysis     string   `json:"failureAnalysis,omitempty"`
	NextStep            string   `json:"nextStep,omitempty"`
	UpdatedAt           string   `json:"updatedAt"`
}

// HypothesisLedgerEnvelope wraps persisted hypotheses with schema version, session/workspace
// identity binding, and SHA-256 integrity checksum so corrupt/tampered/colliding files fail closed.
type HypothesisLedgerEnvelope struct {
	Version   int                       `json:"version"`
	SessionID string                    `json:"sessionId"`
	Workspace string                    `json:"workspace"`
	Checksum  string                    `json:"checksum"`
	Entries   []ResearchHypothesisEntry `json:"entries"`
}

func computeHypothesisLedgerChecksum(sessID, normWS string, entries []ResearchHypothesisEntry) string {
	raw, _ := json.Marshal(struct {
		Version   int                       `json:"version"`
		SessionID string                    `json:"sessionId"`
		Workspace string                    `json:"workspace"`
		Entries   []ResearchHypothesisEntry `json:"entries"`
	}{Version: 1, SessionID: sessID, Workspace: normWS, Entries: entries})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// HypothesisLedgerFilePath returns the collision-free, contained ledger path for (workspace, sessionID).
// Uses a SHA-256 session suffix so distinct session IDs (e.g. "a/b" vs "a_b") NEVER collide.
func HypothesisLedgerFilePath(workspace, sessionID string) (string, error) {
	wsClean := filepath.Clean(strings.TrimSpace(workspace))
	if wsClean == "" || wsClean == "." {
		return "", fmt.Errorf("INVALID_WORKSPACE_FOR_HYPOTHESIS_LEDGER")
	}
	sess := strings.TrimSpace(sessionID)
	if sess == "" {
		return "", fmt.Errorf("INVALID_SESSION_FOR_HYPOTHESIS_LEDGER")
	}
	sum := sha256.Sum256([]byte(sess))
	var safe strings.Builder
	for _, r := range sess {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			safe.WriteRune(r)
			if safe.Len() >= 24 {
				break
			}
		}
	}
	prefix := safe.String()
	if prefix == "" {
		prefix = "sess"
	}
	baseDir := filepath.Join(wsClean, ".ttgide", "experiments")
	target := filepath.Join(baseDir, fmt.Sprintf("hypotheses_%s_%s.json", prefix, hex.EncodeToString(sum[:6])))
	rel, err := filepath.Rel(baseDir, target)
	if err != nil || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
		return "", fmt.Errorf("HYPOTHESIS_LEDGER_PATH_ESCAPE")
	}
	return target, nil
}

func checkNoSymlinkInHypothesisPath(ws, target string) error {
	wsClean := filepath.Clean(ws)
	for _, p := range []string{
		filepath.Join(wsClean, ".ttgide"),
		filepath.Join(wsClean, ".ttgide", "experiments"),
		target,
	} {
		info, err := os.Lstat(p)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("HYPOTHESIS_LEDGER_SYMLINK_REJECTED: %s", p)
		}
	}
	return nil
}

// LoadHypothesisLedger reads and strictly validates a persisted hypothesis ledger envelope.
// Distinguishes first initialization (os.IsNotExist -> empty valid envelope) from corrupt/null/truncated/tampered state (fail-closed!).
func LoadHypothesisLedger(workspace, sessionID string) (HypothesisLedgerEnvelope, error) {
	p, err := HypothesisLedgerFilePath(workspace, sessionID)
	if err != nil {
		return HypothesisLedgerEnvelope{}, err
	}
	if err := checkNoSymlinkInHypothesisPath(workspace, p); err != nil {
		return HypothesisLedgerEnvelope{}, err
	}
	normWS := strings.ToLower(filepath.Clean(strings.TrimSpace(workspace)))
	raw, err := os.ReadFile(p)
	if err != nil {
		if os.IsNotExist(err) {
			return HypothesisLedgerEnvelope{
				Version:   1,
				SessionID: strings.TrimSpace(sessionID),
				Workspace: normWS,
				Entries:   []ResearchHypothesisEntry{},
			}, nil
		}
		return HypothesisLedgerEnvelope{}, err
	}
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" || trimmed == "{}" {
		return HypothesisLedgerEnvelope{}, fmt.Errorf("CORRUPT_HYPOTHESIS_LEDGER: empty/null envelope at %s", p)
	}
	var env HypothesisLedgerEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return HypothesisLedgerEnvelope{}, fmt.Errorf("CORRUPT_HYPOTHESIS_LEDGER: invalid JSON at %s: %w", p, err)
	}
	if env.Version != 1 || env.Entries == nil || env.SessionID != strings.TrimSpace(sessionID) || !strings.EqualFold(env.Workspace, normWS) {
		return HypothesisLedgerEnvelope{}, fmt.Errorf("CORRUPT_HYPOTHESIS_LEDGER: schema or identity mismatch (ver=%d sess=%q ws=%q)", env.Version, env.SessionID, env.Workspace)
	}
	expected := computeHypothesisLedgerChecksum(env.SessionID, env.Workspace, env.Entries)
	if env.Checksum == "" || env.Checksum != expected {
		return HypothesisLedgerEnvelope{}, fmt.Errorf("CORRUPT_HYPOTHESIS_LEDGER: checksum mismatch at %s", p)
	}
	return env, nil
}

func saveHypothesisLedgerAtomic(workspace, sessionID string, entries []ResearchHypothesisEntry) (string, string, error) {
	p, err := HypothesisLedgerFilePath(workspace, sessionID)
	if err != nil {
		return "", "", err
	}
	if err := checkNoSymlinkInHypothesisPath(workspace, p); err != nil {
		return "", "", err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
		return "", "", err
	}
	if err := checkNoSymlinkInHypothesisPath(workspace, p); err != nil {
		return "", "", err
	}
	if entries == nil {
		entries = []ResearchHypothesisEntry{}
	}
	normWS := strings.ToLower(filepath.Clean(strings.TrimSpace(workspace)))
	env := HypothesisLedgerEnvelope{
		Version:   1,
		SessionID: strings.TrimSpace(sessionID),
		Workspace: normWS,
		Entries:   entries,
	}
	env.Checksum = computeHypothesisLedgerChecksum(env.SessionID, env.Workspace, env.Entries)
	raw, err := json.MarshalIndent(env, "", "  ")
	if err != nil {
		return "", "", err
	}
	tmp, err := os.CreateTemp(filepath.Dir(p), ".hypotheses-*.tmp")
	if err != nil {
		return "", "", err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return "", "", err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return "", "", err
	}
	if err := tmp.Close(); err != nil {
		return "", "", err
	}
	if err := os.Rename(tmpName, p); err != nil {
		return "", "", err
	}
	ver, err := capabilities.FileVersion(p)
	if err != nil {
		return p, "", err
	}
	return p, ver, nil
}

// classifyArmOracleOutcome strictly maps an authentic Experiment + candidate arm to one of:
//   - ("VERIFIED_POSITIVE_FINDING", HostHypSupported)
//   - ("VERIFIED_NEGATIVE_FINDING", HostHypRefuted)
//   - ("INCONCLUSIVE_RESULT", HostHypInconclusive)  // NO_DECISION or EQUIVALENT — NEVER REFUTED!
//   - ("UNVERIFIED", HostHypUnverified)
func classifyArmOracleOutcome(exp experiments.Experiment, arm string) (outcomeClass, hostStatus string, trialIDs []string, armFingerprint string) {
	arm = strings.TrimSpace(arm)
	if arm == "" {
		arm = "A"
	}
	for _, v := range exp.Variants {
		if v.ID == arm {
			armFingerprint = v.Source.Fingerprint
			break
		}
	}
	hasValid := false
	hasTestFailed := false
	for _, tr := range exp.Trials {
		if tr.Arm != arm {
			continue
		}
		if tr.CommonOracle != exp.OracleDigest || tr.RawSHA256 == "" || tr.ID == "" {
			continue
		}
		trialIDs = append(trialIDs, tr.ID)
		switch tr.Outcome {
		case experiments.ValidTrial:
			hasValid = true
		case experiments.TestFailed:
			hasTestFailed = true
		}
	}
	if len(trialIDs) == 0 {
		return "UNVERIFIED", HostHypUnverified, nil, armFingerprint
	}
	var armComp experiments.Comparison
	for _, ad := range exp.Decision.Arms {
		if ad.Arm == arm {
			armComp = ad.Comparison
			break
		}
	}
	if hasTestFailed || armComp == experiments.Worse {
		return "VERIFIED_NEGATIVE_FINDING", HostHypRefuted, trialIDs, armFingerprint
	}
	if hasValid && (armComp == experiments.Better || (exp.Decision.Winner == arm && exp.Decision.Outcome == experiments.Better)) {
		return "VERIFIED_POSITIVE_FINDING", HostHypSupported, trialIDs, armFingerprint
	}
	// NO_DECISION or EQUIVALENT -> strictly INCONCLUSIVE (NEVER conflated with REFUTED or SUPPORTED!)
	if hasValid && (armComp == experiments.Equivalent || armComp == experiments.NoDecision || exp.Decision.Outcome == experiments.NoDecision || exp.Decision.Outcome == experiments.Equivalent) {
		return "INCONCLUSIVE_RESULT", HostHypInconclusive, trialIDs, armFingerprint
	}
	return "UNVERIFIED", HostHypUnverified, trialIDs, armFingerprint
}

// observationSemanticallyBoundToExperiment prevents elevating arbitrary unrelated text into
// verified truth merely by citing a valid experiment ID. Requires concrete semantic overlap
// with the experiment's target files, module name, hypothesis text, or scope/outcome anchors.
func observationSemanticallyBoundToExperiment(obs, scope string, exp experiments.Experiment, hyp *ResearchHypothesisEntry) bool {
	obsLower := strings.ToLower(strings.TrimSpace(obs))
	if len(obsLower) < 12 {
		return false
	}
	stopWords := map[string]bool{
		"the": true, "and": true, "for": true, "with": true, "that": true, "this": true,
		"from": true, "into": true, "test": true, "experiment": true, "baseline": true,
		"candidate": true, "evaluate": true, "verify": true, "using": true, "when": true,
		"not": true, "all": true, "are": true, "was": true, "were": true, "has": true,
	}
	anchors := map[string]bool{}
	addTokens := func(s string) {
		for _, tok := range strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
			return !((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_')
		}) {
			if len(tok) >= 4 && !stopWords[tok] {
				anchors[tok] = true
			}
		}
	}
	for _, tf := range exp.TargetFiles {
		addTokens(tf)
		addTokens(strings.TrimSuffix(filepath.Base(tf), filepath.Ext(tf)))
	}
	if exp.ModuleName != "" {
		parts := strings.Split(exp.ModuleName, "/")
		addTokens(parts[len(parts)-1])
	}
	addTokens(exp.Hypothesis)
	if hyp != nil {
		addTokens(hyp.Title)
		addTokens(hyp.Rationale)
	}
	for _, tr := range exp.Trials {
		for testName := range tr.Tests {
			addTokens(testName)
		}
	}
	hits := 0
	for tok := range anchors {
		if strings.Contains(obsLower, tok) {
			hits++
		}
	}
	return hits >= 1
}

// RegisterResearchLabTools registers the Research Lab capability tools on TTG's existing
// capabilities.Manager so AgentRuntime can drive Living Codebase, Causal Debugger,
// Experiment Lab + Common Oracle, and Verified Learning strictly through tool-calling contracts.
func RegisterResearchLabTools(cm *capabilities.Manager, deps ResearchLabToolDeps) {
	if cm == nil {
		return
	}
	// Register Research Lab tool IDs in Harness 2.0's official dynamic registry with exact EffectKinds.
	agent.RegisterDynamicHarness20Tool("living_codebase_analyze", agent.EffectRead)
	agent.RegisterDynamicHarness20Tool("causal_analyze_failure", agent.EffectRead)
	agent.RegisterDynamicHarness20Tool("experiment_run_controlled", agent.EffectSystem)
	agent.RegisterDynamicHarness20Tool("experiment_run_workspace", agent.EffectSystem)
	agent.RegisterDynamicHarness20Tool("causal_verify_experiment", agent.EffectRead)
	agent.RegisterDynamicHarness20Tool("learning_record_verified", agent.EffectFileWrite)
	agent.RegisterDynamicHarness20Tool("learning_query_verified", agent.EffectRead)
	agent.RegisterDynamicHarness20Tool("research_manage_hypotheses", agent.EffectExternal)
	var (
		mu        sync.Mutex
		refreshMu sync.Mutex
	)
	investigations := map[string]ownedInvestigation{}
	expCache := map[string]ownedExperiment{}

	// 1. living_codebase_analyze (read-only)
	cm.Register(capabilities.Tool{
		Definition: capabilities.ToolDefinition{
			Name:        "living_codebase_analyze",
			Description: "Refresh Living Codebase Go AST/type index and find symbols + impacted tests. Use when investigating code structure or symbol impact; do not call for casual chat.",
			Category:    "research_lab",
			Effects:     []capabilities.EffectKind{capabilities.EffectRead},
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"symbol": map[string]any{"type": "string", "description": "Symbol name to inspect"},
				},
				"required": []string{"symbol"},
			},
		},
		Handler: func(ctx context.Context, args map[string]any) (string, error) {
			if _, err := validateResearchContext(ctx, deps); err != nil {
				return "", err
			}
			idx, err := deps.resolveIndex()
			if err != nil {
				return "", err
			}
			sym, _ := args["symbol"].(string)
			emitResearchEvent(deps, ctx, ResearchSessionEvent{
				Lab:      "living",
				ToolName: "living_codebase_analyze",
				Status:   "RUNNING",
				Summary:  fmt.Sprintf("Đang phân tích biểu tượng %q bằng Tri thức mã nguồn", sym),
			})
			var (
				summary impact.LivingIndexSummary
			)
			if eng, engErr := deps.resolveCausal(); engErr == nil && eng != nil {
				summary, err = eng.RefreshIndex(ctx, "agent-living-refresh", nil)
			} else {
				refreshMu.Lock()
				if err := ctx.Err(); err != nil {
					refreshMu.Unlock()
					return "", err
				}
				summary, err = idx.Refresh(ctx, "agent-living-refresh", nil)
				refreshMu.Unlock()
			}
			if err != nil {
				emitResearchEvent(deps, ctx, ResearchSessionEvent{
					Lab:      "living",
					ToolName: "living_codebase_analyze",
					Status:   statusFromError(ctx, err),
					Summary:  fmt.Sprintf("Phân tích biểu tượng %q thất bại", sym),
					Error:    err.Error(),
				})
				return "", err
			}
			matches, err := idx.FindSymbol(ctx, sym, "", 10)
			if err != nil {
				emitResearchEvent(deps, ctx, ResearchSessionEvent{
					Lab:      "living",
					ToolName: "living_codebase_analyze",
					Status:   statusFromError(ctx, err),
					Summary:  fmt.Sprintf("Tìm kiếm biểu tượng %q thất bại", sym),
					Error:    err.Error(),
				})
				return "", err
			}
			emitResearchEvent(deps, ctx, ResearchSessionEvent{
				Lab:      "living",
				ToolName: "living_codebase_analyze",
				Status:   "COMPLETED",
				Summary:  fmt.Sprintf("Tìm thấy %d biểu tượng khớp %q (%d tệp thay đổi)", len(matches.Matches), sym, len(summary.ChangedFiles)),
			})
			b, _ := json.Marshal(map[string]any{
				"changedFiles": len(summary.ChangedFiles),
				"matches":      len(matches.Matches),
				"symbols":      matches.Matches,
			})
			return string(b), nil
		},
	})

	// 2. causal_analyze_failure (read-only analysis + investigation record)
	cm.Register(capabilities.Tool{
		Definition: capabilities.ToolDefinition{
			Name:        "causal_analyze_failure",
			Description: "Analyze a test failure observation using Causal Debugger and return candidate root causes. Use when diagnosing bugs or test failures.",
			Category:    "research_lab",
			Effects:     []capabilities.EffectKind{capabilities.EffectRead},
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"investigation_id": map[string]any{"type": "string"},
					"test_name":        map[string]any{"type": "string"},
					"error_message":    map[string]any{"type": "string"},
					"stack_trace":      map[string]any{"type": "string"},
					"file":             map[string]any{"type": "string"},
					"symbol":           map[string]any{"type": "string"},
					"control_symbol":   map[string]any{"type": "string"},
				},
				"required": []string{"investigation_id", "test_name", "error_message", "file", "symbol"},
			},
		},
		Handler: func(ctx context.Context, args map[string]any) (string, error) {
			sessionID, err := validateResearchContext(ctx, deps)
			if err != nil {
				return "", err
			}
			eng, err := deps.resolveCausal()
			if err != nil {
				return "", err
			}
			invID, _ := args["investigation_id"].(string)
			testName, _ := args["test_name"].(string)
			errMsg, _ := args["error_message"].(string)
			stack, _ := args["stack_trace"].(string)
			file, _ := args["file"].(string)
			symbol, _ := args["symbol"].(string)
			ctrlSym, _ := args["control_symbol"].(string)

			emitResearchEvent(deps, ctx, ResearchSessionEvent{
				ResearchID:      invID,
				InvestigationID: invID,
				Lab:             "causal",
				ToolName:        "causal_analyze_failure",
				Status:          "RUNNING",
				Summary:         fmt.Sprintf("Đang điều tra nguyên nhân lỗi %s (%s)", testName, symbol),
			})

			changes := []ChangeRecord{{File: file, Symbol: symbol, DiffSummary: "candidate root cause"}}
			if ctrlSym != "" {
				changes = append(changes, ChangeRecord{File: file, Symbol: ctrlSym, DiffSummary: "negative control candidate"})
			}
			inv, err := eng.AnalyzeFailure(ctx, AnalysisRequest{
				ID: invID,
				Observation: FailureObservation{
					TestName:     testName,
					ErrorMessage: errMsg,
					StackTrace:   stack,
				},
				Changes: changes,
			})
			if err != nil {
				emitResearchEvent(deps, ctx, ResearchSessionEvent{
					ResearchID:      invID,
					InvestigationID: invID,
					Lab:             "causal",
					ToolName:        "causal_analyze_failure",
					Status:          statusFromError(ctx, err),
					Summary:         fmt.Sprintf("Phân tích nguyên nhân lỗi %s thất bại", testName),
					Error:           err.Error(),
				})
				return "", err
			}
			mu.Lock()
			investigations[inv.ID] = ownedInvestigation{
				inv:           inv,
				chatSessionID: sessionID,
				workspace:     deps.Workspace,
			}
			mu.Unlock()
			emitResearchEvent(deps, ctx, ResearchSessionEvent{
				ResearchID:      inv.ID,
				InvestigationID: inv.ID,
				Lab:             "causal",
				ToolName:        "causal_analyze_failure",
				Status:          "COMPLETED",
				Summary:         fmt.Sprintf("Đã xác định %d giả thuyết nguyên nhân cho %s", len(inv.Candidates), testName),
			})
			out := map[string]any{"investigationId": inv.ID, "candidates": inv.Candidates}
			b, _ := json.Marshal(out)
			return string(b), nil
		},
	})

	// 3. experiment_run_controlled (runs baseline + Arm A candidate + Arm B negative control through real Common Oracle)
	type expOpState struct {
		mu           sync.Mutex
		experimentID string
		startedRuns  bool
		completed    bool
		result       string
	}
	type persistedExpOp struct {
		OperationID  string `json:"operationId"`
		ExperimentID string `json:"experimentId,omitempty"`
		Stage        string `json:"stage"` // CREATED | PREPARED | RUNNING | COMPLETED
		Result       string `json:"result,omitempty"`
		UpdatedAt    string `json:"updatedAt"`
	}
	var expOps sync.Map // operationID -> *expOpState

	opJournalPath := func(opID string) string {
		safe := strings.NewReplacer("/", "_", "\\", "_", ":", "_", "..", "_", " ", "_").Replace(strings.TrimSpace(opID))
		if safe == "" {
			return ""
		}
		return filepath.Join(deps.Workspace, ".ttgide", "experiments", ".op_journal", safe+".json")
	}
	persistExpOp := func(rec persistedExpOp) {
		p := opJournalPath(rec.OperationID)
		if p == "" {
			return
		}
		rec.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			return
		}
		raw, err := json.Marshal(rec)
		if err != nil {
			return
		}
		tmp := p + ".tmp"
		if err := os.WriteFile(tmp, raw, 0644); err == nil {
			_ = os.Rename(tmp, p)
		}
	}
	loadExpOp := func(opID string) (persistedExpOp, bool) {
		p := opJournalPath(opID)
		if p == "" {
			return persistedExpOp{}, false
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return persistedExpOp{}, false
		}
		var rec persistedExpOp
		if err := json.Unmarshal(raw, &rec); err != nil {
			return persistedExpOp{}, false
		}
		return rec, true
	}

	cm.Register(capabilities.Tool{
		Definition: capabilities.ToolDefinition{
			Name:        "experiment_run_controlled",
			Description: "Create and run a controlled experiment (baseline + positive Arm A + negative Arm B) through Common Oracle without modifying main workspace source.",
			Category:    "research_lab",
			Effects:     []capabilities.EffectKind{capabilities.EffectSystem},
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"objective":    map[string]any{"type": "string"},
					"target_file":  map[string]any{"type": "string"},
					"arm_a_source": map[string]any{"type": "string"},
					"arm_b_source": map[string]any{"type": "string"},
				},
				"required": []string{"objective"},
			},
		},
		Reconciler: func(ctx context.Context, opID string, args map[string]any) (bool, string, error) {
			if strings.TrimSpace(opID) == "" {
				return false, "", fmt.Errorf("missing operation identity for experiment_run_controlled reconciliation")
			}
			// 1. Fast path: check live in-memory state when running in the same process.
			if raw, exists := expOps.Load(opID); exists {
				st := raw.(*expOpState)
				st.mu.Lock()
				completed, res, started := st.completed, st.result, st.startedRuns
				st.mu.Unlock()
				if completed {
					return true, res, nil
				}
				if !started {
					return false, "", nil
				}
				return false, "", fmt.Errorf("experiment oracle execution started for operation %s; cannot confirm completion", opID)
			}
			// 2. Cold-restart / crash-recovery path: consult atomic disk op journal + persisted ExpManager state.
			rec, found := loadExpOp(opID)
			if !found {
				// Never reached CreateExperiment / RunAll -> proven OutcomeNoEffect!
				return false, "", nil
			}
			switch rec.Stage {
			case "COMPLETED":
				return true, rec.Result, nil
			case "CREATED", "PREPARED":
				// Failed/rejected before RunAll started (e.g. CANDIDATE_POLICY_REJECTED) -> proven OutcomeNoEffect!
				return false, "", nil
			case "RUNNING":
				// Cross-check persisted Experiment store on disk: if Common Oracle actually finished
				// all trials cleanly before crash (no RUNNING / UNKNOWN_OUTCOME trials, valid checksum),
				// recover as OutcomeCommitted!
				if rec.ExperimentID != "" {
					if expMgr, eErr := deps.resolveExpManager(); eErr == nil {
						if exp, gErr := expMgr.GetExperiment(rec.ExperimentID); gErr == nil {
							allFinished := len(exp.Trials) > 0 && strings.TrimSpace(exp.Checksum) != "" && !exp.Canceled && exp.Status != "BLOCKED"
							for _, tr := range exp.Trials {
								if tr.Status != "FINISHED" || tr.Outcome == experiments.UnknownOutcome {
									allFinished = false
									break
								}
							}
							if allFinished {
								armOutcomes := map[string]string{}
								for _, tr := range exp.Trials {
									armOutcomes[tr.Arm] = string(tr.Outcome)
								}
								b, _ := json.Marshal(map[string]any{
									"experimentId":   exp.ID,
									"baselineFp":     exp.Baseline.Fingerprint,
									"oracleDigest":   exp.OracleDigest,
									"armOutcomes":    armOutcomes,
									"trialCount":     len(exp.Trials),
									"decisionWinner": exp.Decision.Winner,
									"recovered":      true,
								})
								res := string(b)
								persistExpOp(persistedExpOp{OperationID: opID, ExperimentID: exp.ID, Stage: "COMPLETED", Result: res})
								return true, res, nil
							}
						}
					}
				}
				return false, "", fmt.Errorf("experiment oracle execution interrupted during RUNNING for operation %s (experiment=%s); cannot confirm completion", opID, rec.ExperimentID)
			default:
				return false, "", fmt.Errorf("unrecognized persisted operation stage %q for %s", rec.Stage, opID)
			}
		},
		Handler: func(ctx context.Context, args map[string]any) (string, error) {
			sessionID, err := validateResearchContext(ctx, deps)
			if err != nil {
				return "", err
			}
			expMgr, err := deps.resolveExpManager()
			if err != nil {
				return "", err
			}
			obj, _ := args["objective"].(string)
			targetFile, _ := args["target_file"].(string)
			armASrc, _ := args["arm_a_source"].(string)
			armBSrc, _ := args["arm_b_source"].(string)

			opID := ""
			if meta, ok := capabilities.OperationMetaFromContext(ctx); ok {
				opID = strings.TrimSpace(meta.OperationID)
			}
			var opState *expOpState
			if opID != "" {
				actual, loaded := expOps.LoadOrStore(opID, &expOpState{})
				opState = actual.(*expOpState)
				if loaded {
					opState.mu.Lock()
					done, saved := opState.completed, opState.result
					opState.mu.Unlock()
					if done {
						return saved, nil
					}
				}
			}

			exp, err := expMgr.CreateExperiment(ctx, "bugfix", obj)
			if err != nil {
				return "", err
			}
			if opID != "" {
				if opState != nil {
					opState.mu.Lock()
					opState.experimentID = exp.ID
					opState.mu.Unlock()
				}
				persistExpOp(persistedExpOp{OperationID: opID, ExperimentID: exp.ID, Stage: "CREATED"})
			}
			emitResearchEvent(deps, ctx, ResearchSessionEvent{
				ResearchID:   exp.ID,
				ExperimentID: exp.ID,
				Lab:          "experiments",
				ToolName:     "experiment_run_controlled",
				Status:       "RUNNING",
				Summary:      fmt.Sprintf("Đang chạy thử nghiệm có kiểm soát: %s", obj),
			})
			exp, err = expMgr.PrepareVariants(ctx, exp.ID)
			if err != nil {
				emitResearchEvent(deps, ctx, ResearchSessionEvent{
					ResearchID:   exp.ID,
					ExperimentID: exp.ID,
					Lab:          "experiments",
					ToolName:     "experiment_run_controlled",
					Status:       statusFromError(ctx, err),
					Summary:      "Chuẩn bị nhánh thử nghiệm thất bại",
					Error:        err.Error(),
				})
				return "", err
			}
			if opID != "" {
				persistExpOp(persistedExpOp{OperationID: opID, ExperimentID: exp.ID, Stage: "PREPARED"})
			}
			if targetFile != "" && strings.TrimSpace(armASrc) != "" {
				if _, err := expMgr.ApplyChanges(ctx, exp.ID, "A", targetFile, armASrc); err != nil {
					emitResearchEvent(deps, ctx, ResearchSessionEvent{
						ResearchID:   exp.ID,
						ExperimentID: exp.ID,
						Lab:          "experiments",
						ToolName:     "experiment_run_controlled",
						Status:       statusFromError(ctx, err),
						Summary:      "Áp dụng nhánh A thất bại",
						Error:        err.Error(),
					})
					return "", fmt.Errorf("%w (target_file=%q must be one of declared TargetFiles %v; main workspace untouched — fix target_file or omit arm_a_source/arm_b_source to run baseline oracle)", err, targetFile, exp.TargetFiles)
				}
			}
			if targetFile != "" && strings.TrimSpace(armBSrc) != "" {
				if _, err := expMgr.ApplyChanges(ctx, exp.ID, "B", targetFile, armBSrc); err != nil {
					emitResearchEvent(deps, ctx, ResearchSessionEvent{
						ResearchID:   exp.ID,
						ExperimentID: exp.ID,
						Lab:          "experiments",
						ToolName:     "experiment_run_controlled",
						Status:       statusFromError(ctx, err),
						Summary:      "Áp dụng nhánh B thất bại",
						Error:        err.Error(),
					})
					return "", fmt.Errorf("%w (target_file=%q must be one of declared TargetFiles %v; main workspace untouched)", err, targetFile, exp.TargetFiles)
				}
			}
			if opState != nil {
				opState.mu.Lock()
				opState.startedRuns = true
				opState.mu.Unlock()
			}
			if opID != "" {
				persistExpOp(persistedExpOp{OperationID: opID, ExperimentID: exp.ID, Stage: "RUNNING"})
			}
			exp, err = expMgr.RunAll(ctx, exp.ID)
			if err != nil {
				emitResearchEvent(deps, ctx, ResearchSessionEvent{
					ResearchID:   exp.ID,
					ExperimentID: exp.ID,
					Lab:          "experiments",
					ToolName:     "experiment_run_controlled",
					Status:       statusFromError(ctx, err),
					Summary:      "Chạy Common Oracle thất bại hoặc bị hủy",
					Error:        err.Error(),
				})
				return "", err
			}
			mu.Lock()
			expCache[exp.ID] = ownedExperiment{
				exp:           exp,
				chatSessionID: sessionID,
				workspace:     deps.Workspace,
			}
			mu.Unlock()

			armOutcomes := map[string]string{}
			for _, tr := range exp.Trials {
				armOutcomes[tr.Arm] = string(tr.Outcome)
			}
			emitResearchEvent(deps, ctx, ResearchSessionEvent{
				ResearchID:   exp.ID,
				ExperimentID: exp.ID,
				Lab:          "experiments",
				ToolName:     "experiment_run_controlled",
				Status:       "COMPLETED",
				Summary:      fmt.Sprintf("Hoàn tất %d lượt thử nghiệm (Nhánh thắng: %s)", len(exp.Trials), exp.Decision.Winner),
				OracleDigest: exp.OracleDigest,
				Winner:       exp.Decision.Winner,
			})
			b, _ := json.Marshal(map[string]any{
				"experimentId":   exp.ID,
				"baselineFp":     exp.Baseline.Fingerprint,
				"oracleDigest":   exp.OracleDigest,
				"armOutcomes":    armOutcomes,
				"trialCount":     len(exp.Trials),
				"decisionWinner": exp.Decision.Winner,
			})
			res := string(b)
			if opState != nil {
				opState.mu.Lock()
				opState.completed = true
				opState.result = res
				opState.mu.Unlock()
			}
			if opID != "" {
				persistExpOp(persistedExpOp{OperationID: opID, ExperimentID: exp.ID, Stage: "COMPLETED", Result: res})
			}
			return res, nil
		},
	})

	// 4. causal_verify_experiment (evaluates positive & negative control arms against real experiment provenance)
	cm.Register(capabilities.Tool{
		Definition: capabilities.ToolDefinition{
			Name:        "causal_verify_experiment",
			Description: "Verify causal hypotheses against a completed controlled experiment's immutable oracle evidence.",
			Category:    "research_lab",
			Effects:     []capabilities.EffectKind{capabilities.EffectRead},
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"investigation_id": map[string]any{"type": "string"},
					"experiment_id":    map[string]any{"type": "string"},
					"positive_id":      map[string]any{"type": "string"},
					"negative_id":      map[string]any{"type": "string"},
				},
				"required": []string{"investigation_id", "experiment_id", "positive_id"},
			},
		},
		Handler: func(ctx context.Context, args map[string]any) (string, error) {
			sessionID, err := validateResearchContext(ctx, deps)
			if err != nil {
				return "", err
			}
			eng, err := deps.resolveCausal()
			if err != nil {
				return "", err
			}
			invID, _ := args["investigation_id"].(string)
			expID, _ := args["experiment_id"].(string)
			posID, _ := args["positive_id"].(string)
			negID, _ := args["negative_id"].(string)

			mu.Lock()
			cachedInv, okInv := investigations[invID]
			cachedExp, okExp := expCache[expID]
			mu.Unlock()

			var inv Investigation
			if okInv {
				if cachedInv.chatSessionID != "" && sessionID != "" && cachedInv.chatSessionID != sessionID {
					return "", fmt.Errorf("SESSION_ISOLATION_VIOLATION: investigation %s belongs to another session", invID)
				}
				if !sameWorkspacePath(cachedInv.workspace, deps.Workspace) {
					return "", fmt.Errorf("WORKSPACE_MISMATCH: investigation %s belongs to another workspace", invID)
				}
				inv = cachedInv.inv
			} else if invID != "" {
				if deps.VerifySessionAccess != nil {
					if vErr := deps.VerifySessionAccess(sessionID, deps.Workspace, "", invID); vErr != nil {
						return "", fmt.Errorf("%w (investigation_id %q not found in current session — call causal_analyze_failure first to create an investigation and obtain candidate IDs before causal_verify_experiment)", vErr, invID)
					}
				}
				if loadedInv, lErr := eng.GetInvestigation(invID); lErr == nil {
					inv = loadedInv
					okInv = true
				}
			}

			var exp experiments.Experiment
			if okExp {
				if cachedExp.chatSessionID != "" && sessionID != "" && cachedExp.chatSessionID != sessionID {
					return "", fmt.Errorf("SESSION_ISOLATION_VIOLATION: experiment %s belongs to another session", expID)
				}
				if !sameWorkspacePath(cachedExp.workspace, deps.Workspace) {
					return "", fmt.Errorf("WORKSPACE_MISMATCH: experiment %s belongs to another workspace", expID)
				}
				exp = cachedExp.exp
			} else if expID != "" {
				if deps.VerifySessionAccess != nil {
					if vErr := deps.VerifySessionAccess(sessionID, deps.Workspace, expID, ""); vErr != nil {
						return "", vErr
					}
				}
				if expMgr, eErr := deps.resolveExpManager(); eErr == nil {
					if loaded, gErr := expMgr.GetExperiment(expID); gErr == nil {
						exp = loaded
						okExp = true
					}
				}
			}
			if !okInv {
				return "", fmt.Errorf("INVESTIGATION_NOT_FOUND: %s", invID)
			}
			if !okExp {
				return "", fmt.Errorf("EXPERIMENT_NOT_FOUND: %s", expID)
			}
			inv, err = eng.EvaluateArmWithExperiment(inv, posID, exp, "A", exp.Baseline.Fingerprint)
			if err != nil {
				return "", err
			}
			if negID != "" {
				inv, err = eng.EvaluateArmWithExperiment(inv, negID, exp, "B", exp.Baseline.Fingerprint)
				if err != nil {
					return "", err
				}
			}
			mu.Lock()
			investigations[invID] = ownedInvestigation{
				inv:           inv,
				chatSessionID: sessionID,
				workspace:     deps.Workspace,
			}
			mu.Unlock()
			statuses := map[string]string{}
			for _, c := range inv.Candidates {
				statuses[c.SymbolName] = string(c.Status)
			}
			emitResearchEvent(deps, ctx, ResearchSessionEvent{
				ResearchID:      expID,
				ExperimentID:    expID,
				InvestigationID: invID,
				Lab:             "causal",
				ToolName:        "causal_verify_experiment",
				Status:          "COMPLETED",
				Summary:         fmt.Sprintf("Đã kiểm chứng nguyên nhân với bằng chứng Common Oracle (%s)", expID),
				OracleDigest:    exp.OracleDigest,
				Winner:          exp.Decision.Winner,
			})
			b, _ := json.Marshal(map[string]any{"investigationId": invID, "experimentId": expID, "statuses": statuses})
			return string(b), nil
		},
	})

	// 5. learning_record_verified (strictly enforces trust boundaries: model args can NEVER set
	// OracleVerified=true; promotion requires verified persisted experiment readback, session/workspace
	// ownership, source fingerprint, oracle digest, checksum, and a real VALID_TRIAL).
	cm.Register(capabilities.Tool{
		Definition: capabilities.ToolDefinition{
			Name:        "learning_record_verified",
			Description: "Record an evidence-backed learning observation under TTG Memory Trust boundaries.",
			Category:    "research_lab",
			Effects:     []capabilities.EffectKind{capabilities.EffectFileWrite},
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"experiment_id":       map[string]any{"type": "string"},
					"hypothesis_id":       map[string]any{"type": "string", "description": "Optional bound hypothesis ID linked to the experiment."},
					"candidate_arm":       map[string]any{"type": "string", "enum": []string{"A", "B"}, "description": "Candidate arm evaluated by the experiment (default A)."},
					"observation":         map[string]any{"type": "string"},
					"scope":               map[string]any{"type": "string"},
					"negative_result":     map[string]any{"type": "boolean", "description": "Set true when recording a verified failed/regressed approach from a real experiment."},
					"inconclusive_result": map[string]any{"type": "boolean", "description": "Set true when recording an inconclusive (NO_DECISION / EQUIVALENT) experiment result."},
					"failure_limitations": map[string]any{"type": "string", "description": "Conditions or failure reasons observed in the experiment."},
				},
				"required": []string{"observation", "scope"},
			},
		},
		Handler: func(ctx context.Context, args map[string]any) (string, error) {
			sessionID, err := validateResearchContext(ctx, deps)
			if err != nil {
				return "", err
			}
			learnMgr, release, err := deps.resolveLearning()
			if err != nil {
				return "", err
			}
			if release != nil {
				defer release()
			}
			// Never read trust/verification privilege flags (e.g. oracle_verified, OracleVerified,
			// is_model_generated, status, review_authority) from model-supplied args.
			expID, _ := args["experiment_id"].(string)
			expID = strings.TrimSpace(expID)
			hypID, _ := args["hypothesis_id"].(string)
			hypID = strings.TrimSpace(hypID)
			candArm, _ := args["candidate_arm"].(string)
			candArm = strings.TrimSpace(candArm)
			if candArm == "" {
				candArm = "A"
			}
			obs, _ := args["observation"].(string)
			scope, _ := args["scope"].(string)
			negFlag, _ := args["negative_result"].(bool)
			inconcFlag, _ := args["inconclusive_result"].(bool)
			failLimits, _ := args["failure_limitations"].(string)

			var (
				exp           experiments.Experiment
				hasAuthExp    bool
				expAuthReason string
			)
			if expID != "" {
				mu.Lock()
				cached, inCache := expCache[expID]
				mu.Unlock()
				if inCache {
					if cached.chatSessionID != "" && sessionID != "" && cached.chatSessionID != sessionID {
						return "", fmt.Errorf("EXPERIMENT_ACCESS_DENIED: experiment %s belongs to another session", expID)
					}
					if !sameWorkspacePath(cached.workspace, deps.Workspace) {
						return "", fmt.Errorf("EXPERIMENT_ACCESS_DENIED: experiment %s belongs to another workspace", expID)
					}
				} else if deps.VerifySessionAccess != nil {
					if vErr := deps.VerifySessionAccess(sessionID, deps.Workspace, expID, ""); vErr != nil {
						if expMgr, eErr := deps.resolveExpManager(); eErr == nil {
							if _, gErr := expMgr.GetExperiment(expID); gErr == nil {
								return "", fmt.Errorf("EXPERIMENT_ACCESS_DENIED: %w", vErr)
							}
						}
					}
				}

				// Cryptographically verify persisted experiment authenticity (HostSeal HMAC + Checksum + RawLog SHA-256).
				if expMgr, eErr := deps.resolveExpManager(); eErr == nil {
					persisted, aErr := expMgr.VerifyExperimentAuthenticity(expID)
					if aErr == nil {
						if inCache {
							if persisted.ID != cached.exp.ID ||
								persisted.OracleDigest != cached.exp.OracleDigest ||
								persisted.Baseline.Fingerprint != cached.exp.Baseline.Fingerprint {
								return "", fmt.Errorf("EXPERIMENT_PROVENANCE_MISMATCH: persisted readback disagrees with cached experiment %s", expID)
							}
						}
						exp = persisted
						hasAuthExp = true
					} else {
						// Distinguish tampered/corrupt existing experiment from nonexistent hallucinated ID
						if _, existsErr := expMgr.GetExperiment(expID); existsErr == nil {
							return "", fmt.Errorf("EXPERIMENT_AUTHENTICITY_FAILED: %w", aErr)
						}
						expAuthReason = "EXPERIMENT_NOT_FOUND"
					}
				}
			}

			// Optional hypothesis binding verification: if hypothesis_id is supplied, verify it exists and matches expID!
			var boundHyp *ResearchHypothesisEntry
			if hypID != "" && sessionID != "" {
				if env, lErr := LoadHypothesisLedger(deps.Workspace, sessionID); lErr == nil {
					for i := range env.Entries {
						if env.Entries[i].ID == hypID {
							cp := env.Entries[i]
							boundHyp = &cp
							break
						}
					}
				}
			}

			prop := tfContext.LearningProposal{
				Workspace:          deps.Workspace,
				TaskID:             expID,
				SourceKind:         tfContext.LearningSourceModelSummaryRaw,
				Observation:        obs,
				ApplicabilityScope: scope,
				FailureLimitations: failLimits,
				IsModelGenerated:   true,
				OracleVerified:     false,
			}
			classification := "MODEL_INTERPRETATION_AWAITING_REVIEW"
			elevationBlockedReason := expAuthReason

			if hasAuthExp {
				// Enforce semantic binding between observation, hypothesis, arm, and actual oracle outcome (P13-03)!
				hypMismatch := hypID != "" && (boundHyp == nil || (boundHyp.BoundExperimentID != "" && boundHyp.BoundExperimentID != expID))
				semBound := observationSemanticallyBoundToExperiment(obs, scope, exp, boundHyp)
				armClass, _, trialIDs, _ := classifyArmOracleOutcome(exp, candArm)

				if hypMismatch {
					elevationBlockedReason = "HYPOTHESIS_BINDING_MISMATCH"
				} else if !semBound {
					elevationBlockedReason = "OBSERVATION_NOT_SEMANTICALLY_BOUND_TO_EXPERIMENT"
				} else {
					switch armClass {
					case "VERIFIED_POSITIVE_FINDING":
						if !negFlag && !inconcFlag {
							prop.SourceKind = tfContext.LearningSourceCausalFinding
							prop.EvidenceRefs = append([]string{exp.ID}, trialIDs...)
							prop.SourceFingerprint = exp.Baseline.Fingerprint
							prop.OracleDigest = exp.OracleDigest
							prop.IsModelGenerated = false
							prop.OracleVerified = true
							classification = "VERIFIED_POSITIVE_FINDING"
						} else {
							elevationBlockedReason = "POLARITY_MISMATCH_WITH_POSITIVE_ORACLE_OUTCOME"
						}
					case "VERIFIED_NEGATIVE_FINDING":
						if negFlag && !inconcFlag {
							prop.SourceKind = tfContext.LearningSourceFailedApproach
							prop.EvidenceRefs = append([]string{exp.ID}, trialIDs...)
							prop.SourceFingerprint = exp.Baseline.Fingerprint
							prop.OracleDigest = exp.OracleDigest
							prop.IsModelGenerated = false
							prop.OracleVerified = true
							prop.NegativeResult = true
							classification = "VERIFIED_NEGATIVE_FINDING"
						} else {
							elevationBlockedReason = "POLARITY_MISMATCH_WITH_NEGATIVE_ORACLE_OUTCOME"
						}
					case "INCONCLUSIVE_RESULT":
						// NO_DECISION / EQUIVALENT is NEVER elevated to VERIFIED_POSITIVE or VERIFIED_NEGATIVE (REFUTED)!
						if !negFlag {
							prop.SourceKind = tfContext.LearningSourceInconclusive
							prop.EvidenceRefs = append([]string{exp.ID}, trialIDs...)
							prop.SourceFingerprint = exp.Baseline.Fingerprint
							prop.OracleDigest = exp.OracleDigest
							prop.IsModelGenerated = false
							prop.OracleVerified = false
							prop.InconclusiveResult = true
							classification = "INCONCLUSIVE_RESULT"
						} else {
							elevationBlockedReason = "NO_DECISION_IS_NOT_REFUTED"
						}
					default:
						elevationBlockedReason = "ARM_OUTCOME_UNVERIFIED"
					}
				}
			}

			rec, err := learnMgr.RecordObservation(prop)
			if err != nil {
				return "", err
			}
			learnVerdictKind := capabilities.VerdictKindUnverified
			switch classification {
			case "VERIFIED_POSITIVE_FINDING":
				learnVerdictKind = capabilities.VerdictKindVerifiedImproved
			case "VERIFIED_NEGATIVE_FINDING":
				learnVerdictKind = capabilities.VerdictKindVerifiedRegressed
			case "INCONCLUSIVE_RESULT":
				learnVerdictKind = capabilities.VerdictKindInconclusive
			}
			learnProposed := ""
			learnDiverges := false
			if negFlag && learnVerdictKind != capabilities.VerdictKindVerifiedRegressed {
				learnProposed = "NEGATIVE_OR_REFUTED"
				learnDiverges = true
			} else if !negFlag && !inconcFlag && learnVerdictKind == capabilities.VerdictKindInconclusive {
				learnProposed = "POSITIVE_OR_SUPPORTED"
				learnDiverges = true
			}
			capabilities.RecordToolEvidence(ctx, capabilities.ToolEvidence{
				WorkspaceRoot: deps.Workspace,
				MemoryCandidate: &capabilities.MemoryCandidateEvidence{
					CandidateID: rec.ID,
					Namespace:   "verified_learning",
					Kind:        rec.SourceKind,
					Status:      rec.Status,
				},
				AuthoritativeVerdicts: []capabilities.AuthoritativeVerdictEvidence{
					{
						SubjectID:           rec.ID,
						EvidenceID:          expID,
						SourceKind:          "record_classification",
						HostVerdictKind:     learnVerdictKind,
						HostVerdictLabel:    classification,
						ProposedStatusLabel: learnProposed,
						StatusDiverges:      learnDiverges,
						Reason:              elevationBlockedReason,
					},
				},
			})
			emitResearchEvent(deps, ctx, ResearchSessionEvent{
				ResearchID:   expID,
				ExperimentID: expID,
				Lab:          "learning",
				ToolName:     "learning_record_verified",
				Status:       "COMPLETED",
				Summary:      fmt.Sprintf("Recorded learning (%s / %s)", classification, rec.ConfidenceCategory),
				OracleDigest: rec.OracleDigest,
			})
			outMap := map[string]any{
				"id":                 rec.ID,
				"status":             rec.Status,
				"classification":     classification,
				"confidenceCategory": rec.ConfidenceCategory,
				"negativeResult":     rec.NegativeResult,
				"inconclusiveResult": rec.InconclusiveResult,
				"untrustedSanitized": rec.UntrustedSanitized,
				"oracleDigest":       rec.OracleDigest,
			}
			if elevationBlockedReason != "" {
				outMap["elevationBlockedReason"] = elevationBlockedReason
			}
			b, _ := json.Marshal(outMap)
			return string(b), nil
		},
	})

	// 6. learning_query_verified (read-only retrieval of verified lessons and negative results for holdout reuse)
	cm.Register(capabilities.Tool{
		Definition: capabilities.ToolDefinition{
			Name:        "learning_query_verified",
			Description: "Query verified lessons and known failed approaches from TTG Verified Learning for the current workspace (or an explicit scope query) to inform hypotheses and prevent regressions.",
			Category:    "research_lab",
			Effects:     []capabilities.EffectKind{capabilities.EffectRead},
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query":      map[string]any{"type": "string", "description": "Keywords or technical topic to search verified learnings for"},
					"max_tokens": map[string]any{"type": "integer", "description": "Optional token budget for retrieved learnings (default 1024)"},
				},
				"required": []string{"query"},
			},
		},
		Handler: func(ctx context.Context, args map[string]any) (string, error) {
			if _, err := validateResearchContext(ctx, deps); err != nil {
				return "", err
			}
			learnMgr, release, err := deps.resolveLearning()
			if err != nil {
				return "", err
			}
			if release != nil {
				defer release()
			}
			query, _ := args["query"].(string)
			maxTokens := 1024
			if mt, ok := args["max_tokens"].(float64); ok && int(mt) > 0 {
				maxTokens = int(mt)
			}
			res, err := learnMgr.RetrieveForTask(deps.Workspace, query, "", maxTokens)
			if err != nil {
				return "", err
			}
			b, _ := json.Marshal(res)
			return string(b), nil
		},
	})

	// 7. research_manage_hypotheses (durable, checksum-sealed, symlink-safe, CAS-revisioned hypothesis ledger
	// strictly separating model-proposed status from host-verified oracle status — P13-02 & P13-05).
	cm.Register(capabilities.Tool{
		Definition: capabilities.ToolDefinition{
			Name:        "research_manage_hypotheses",
			Description: "Propose, list, or update technical research hypotheses. Model status is stored as modelProposedStatus; hostVerifiedStatus is computed exclusively by the host from authentic persisted Common Oracle experiment readback.",
			Category:    "research_lab",
			Effects:     []capabilities.EffectKind{capabilities.EffectExternal},
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"action":             map[string]any{"type": "string", "enum": []string{"propose", "list", "update"}},
					"id":                 map[string]any{"type": "string", "description": "Hypothesis ID (e.g. H1, H2)"},
					"expected_revision":  map[string]any{"type": "integer", "description": "Optional CAS revision expected on update (fails closed if stale)."},
					"title":              map[string]any{"type": "string"},
					"rationale":          map[string]any{"type": "string"},
					"predicted_effect":   map[string]any{"type": "string"},
					"planned_experiment": map[string]any{"type": "string"},
					"source_refs":        map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"status":             map[string]any{"type": "string", "enum": []string{"PROPOSED", "TESTING", "SUPPORTED", "REFUTED", "PIVOTED", "INCONCLUSIVE"}},
					"experiment_id":      map[string]any{"type": "string", "description": "Authentic experiment ID required on update to bind evidence and compute hostVerifiedStatus from Common Oracle readback."},
					"candidate_arm":      map[string]any{"type": "string", "enum": []string{"A", "B"}, "description": "Candidate arm evaluated in experiment_id (defaults to A)."},
					"failure_analysis":   map[string]any{"type": "string"},
					"next_step":          map[string]any{"type": "string"},
				},
				"required": []string{"action"},
			},
		},
		Handler: func(ctx context.Context, args map[string]any) (string, error) {
			sessionID, err := validateResearchContext(ctx, deps)
			if err != nil {
				return "", err
			}
			if sessionID == "" {
				return "", fmt.Errorf("INVALID_SESSION: research_manage_hypotheses requires an active session ID")
			}
			action := strings.ToLower(strings.TrimSpace(fmt.Sprint(args["action"])))
			mu.Lock()
			defer mu.Unlock()
			env, err := LoadHypothesisLedger(deps.Workspace, sessionID)
			if err != nil {
				return "", err
			}
			items := env.Entries
			now := time.Now().UTC().Format(time.RFC3339)
			normWS := strings.ToLower(filepath.Clean(strings.TrimSpace(deps.Workspace)))

			switch action {
			case "list":
				capabilities.RecordToolEvidence(ctx, capabilities.ToolEvidence{
					WorkspaceRoot: deps.Workspace,
					MemoryCandidate: &capabilities.MemoryCandidateEvidence{
						CandidateID: "list:" + sessionID,
						Namespace:   "research_hypotheses",
						Kind:        "hypothesis_list",
						Status:      "READ",
					},
				})
				b, _ := json.Marshal(map[string]any{"sessionId": sessionID, "hypotheses": items})
				return string(b), nil

			case "propose":
				id, _ := args["id"].(string)
				id = strings.TrimSpace(id)
				if id == "" {
					id = fmt.Sprintf("H%d", len(items)+1)
				}
				for _, existing := range items {
					if strings.EqualFold(existing.ID, id) {
						return "", fmt.Errorf("DUPLICATE_HYPOTHESIS_ID: hypothesis %q already exists (use action='update' with expected_revision=%d)", id, existing.Revision)
					}
				}
				title, _ := args["title"].(string)
				rationale, _ := args["rationale"].(string)
				pred, _ := args["predicted_effect"].(string)
				planExp, _ := args["planned_experiment"].(string)
				if strings.TrimSpace(title) == "" || strings.TrimSpace(rationale) == "" {
					return "", fmt.Errorf("propose requires non-empty title and rationale")
				}
				var refs []string
				if rawRefs, ok := args["source_refs"].([]any); ok {
					for _, r := range rawRefs {
						if s := strings.TrimSpace(fmt.Sprint(r)); s != "" {
							refs = append(refs, s)
						}
					}
				}
				entry := ResearchHypothesisEntry{
					ID:                  id,
					Revision:            1,
					SessionID:           sessionID,
					Workspace:           normWS,
					Title:               strings.TrimSpace(title),
					Rationale:           strings.TrimSpace(rationale),
					PredictedEffect:     strings.TrimSpace(pred),
					PlannedExperiment:   strings.TrimSpace(planExp),
					SourceRefs:          refs,
					ModelProposedStatus: "PROPOSED",
					HostVerifiedStatus:  HostHypUnverified,
					Status:              "PROPOSED",
					UpdatedAt:           now,
				}
				items = append(items, entry)
				if _, _, sErr := saveHypothesisLedgerAtomic(deps.Workspace, sessionID, items); sErr != nil {
					return "", sErr
				}
				capabilities.RecordToolEvidence(ctx, capabilities.ToolEvidence{
					WorkspaceRoot: deps.Workspace,
					MemoryCandidate: &capabilities.MemoryCandidateEvidence{
						CandidateID: entry.ID,
						Namespace:   "research_hypotheses",
						Kind:        "hypothesis",
						Status:      entry.HostVerifiedStatus,
					},
				})
				emitResearchEvent(deps, ctx, ResearchSessionEvent{
					ResearchID: "hyp_" + sessionID + "_" + id,
					Lab:        "experiments",
					ToolName:   "research_manage_hypotheses",
					Status:     "COMPLETED",
					Summary:    fmt.Sprintf("Proposed hypothesis %s (rev=1): %s", id, entry.Title),
				})
				b, _ := json.Marshal(map[string]any{"hypothesis": entry, "total": len(items)})
				return string(b), nil

			case "update":
				id, _ := args["id"].(string)
				id = strings.TrimSpace(id)
				modelStatus := strings.ToUpper(strings.TrimSpace(fmt.Sprint(args["status"])))
				expID, _ := args["experiment_id"].(string)
				expID = strings.TrimSpace(expID)
				candArm, _ := args["candidate_arm"].(string)
				candArm = strings.TrimSpace(candArm)
				if candArm == "" {
					candArm = "A"
				}
				failAnalysis, _ := args["failure_analysis"].(string)
				nextStep, _ := args["next_step"].(string)

				foundIdx := -1
				for i := range items {
					if items[i].ID == id {
						foundIdx = i
						break
					}
				}
				if foundIdx < 0 {
					return "", fmt.Errorf("HYPOTHESIS_NOT_FOUND: %s", id)
				}
				// CAS revision check (reject stale revision updates!)
				if rawRev, hasRev := args["expected_revision"]; hasRev && rawRev != nil {
					var wantRev uint64
					switch v := rawRev.(type) {
					case float64:
						if v < 0 {
							return "", fmt.Errorf("STALE_HYPOTHESIS_REVISION: negative revision")
						}
						wantRev = uint64(v)
					case int:
						wantRev = uint64(v)
					case int64:
						wantRev = uint64(v)
					}
					if wantRev != items[foundIdx].Revision {
						return "", fmt.Errorf("STALE_HYPOTHESIS_REVISION: hypothesis %q expected rev=%d, current rev=%d", id, wantRev, items[foundIdx].Revision)
					}
				}

				switch modelStatus {
				case "PROPOSED", "TESTING", "SUPPORTED", "REFUTED", "PIVOTED", "INCONCLUSIVE":
					items[foundIdx].ModelProposedStatus = modelStatus
				case "", "<NIL>":
				default:
					return "", fmt.Errorf("invalid hypothesis status %q", modelStatus)
				}

				// Host-verified evidence binding (P13-02):
				// Model can NEVER directly promote HostVerifiedStatus to SUPPORTED/REFUTED.
				// Host verifies ownership, authenticity (HostSeal + Checksum + RawLog), and arm outcome!
				if expID != "" {
					cached, inCache := expCache[expID]
					if inCache {
						if cached.chatSessionID != "" && cached.chatSessionID != sessionID {
							return "", fmt.Errorf("SESSION_ISOLATION_VIOLATION: experiment %s belongs to another session", expID)
						}
						if !sameWorkspacePath(cached.workspace, deps.Workspace) {
							return "", fmt.Errorf("WORKSPACE_MISMATCH: experiment %s belongs to another workspace", expID)
						}
					} else if deps.VerifySessionAccess != nil {
						if vErr := deps.VerifySessionAccess(sessionID, deps.Workspace, expID, ""); vErr != nil {
							return "", fmt.Errorf("HYPOTHESIS_EXPERIMENT_ACCESS_DENIED: %w", vErr)
						}
					}
					expMgr, eErr := deps.resolveExpManager()
					if eErr != nil {
						return "", eErr
					}
					authExp, aErr := expMgr.VerifyExperimentAuthenticity(expID)
					if aErr != nil {
						return "", fmt.Errorf("HYPOTHESIS_EXPERIMENT_UNVERIFIED: %w", aErr)
					}
					_, hostStatus, trialIDs, armFP := classifyArmOracleOutcome(authExp, candArm)
					if armFP == "" {
						armFP = authExp.Baseline.Fingerprint
					}
					evSum := sha256.Sum256([]byte(fmt.Sprintf("%s|%s|%s|%s|%s|%s",
						authExp.ID, candArm, armFP, authExp.OracleDigest, hostStatus, strings.Join(trialIDs, ","))))

					items[foundIdx].HostVerifiedStatus = hostStatus
					items[foundIdx].BoundExperimentID = authExp.ID
					items[foundIdx].CandidateArm = candArm
					items[foundIdx].SourceFingerprint = armFP
					items[foundIdx].OracleDigest = authExp.OracleDigest
					items[foundIdx].TrialIDs = trialIDs
					items[foundIdx].EvidenceDigest = hex.EncodeToString(evSum[:])
					items[foundIdx].ExperimentIDs = append(items[foundIdx].ExperimentIDs, authExp.ID)
					items[foundIdx].Status = hostStatus
				} else if items[foundIdx].HostVerifiedStatus == "" || items[foundIdx].HostVerifiedStatus == HostHypUnverified {
					items[foundIdx].HostVerifiedStatus = HostHypUnverified
					items[foundIdx].Status = HostHypUnverified
				}

				if strings.TrimSpace(failAnalysis) != "" {
					items[foundIdx].FailureAnalysis = strings.TrimSpace(failAnalysis)
				}
				if strings.TrimSpace(nextStep) != "" {
					items[foundIdx].NextStep = strings.TrimSpace(nextStep)
				}
				items[foundIdx].Revision++
				items[foundIdx].UpdatedAt = now
				if _, _, sErr := saveHypothesisLedgerAtomic(deps.Workspace, sessionID, items); sErr != nil {
					return "", sErr
				}
				hypVerdictKind := capabilities.VerdictKindUnverified
				switch items[foundIdx].HostVerifiedStatus {
				case HostHypSupported:
					hypVerdictKind = capabilities.VerdictKindVerifiedImproved
				case HostHypRefuted:
					hypVerdictKind = capabilities.VerdictKindVerifiedRegressed
				case HostHypInconclusive:
					hypVerdictKind = capabilities.VerdictKindInconclusive
				}
				propUpper := strings.ToUpper(strings.TrimSpace(items[foundIdx].ModelProposedStatus))
				hypDiverges := (propUpper == "SUPPORTED" && hypVerdictKind != capabilities.VerdictKindVerifiedImproved) ||
					(propUpper == "REFUTED" && hypVerdictKind != capabilities.VerdictKindVerifiedRegressed) ||
					(propUpper == "INCONCLUSIVE" && hypVerdictKind != capabilities.VerdictKindInconclusive && hypVerdictKind != capabilities.VerdictKindUnverified)
				capabilities.RecordToolEvidence(ctx, capabilities.ToolEvidence{
					WorkspaceRoot: deps.Workspace,
					MemoryCandidate: &capabilities.MemoryCandidateEvidence{
						CandidateID: items[foundIdx].ID,
						Namespace:   "research_hypotheses",
						Kind:        "hypothesis",
						Status:      items[foundIdx].HostVerifiedStatus,
					},
					AuthoritativeVerdicts: []capabilities.AuthoritativeVerdictEvidence{
						{
							SubjectID:           items[foundIdx].ID,
							EvidenceID:          items[foundIdx].BoundExperimentID,
							SourceKind:          "status_binding",
							HostVerdictKind:     hypVerdictKind,
							HostVerdictLabel:    items[foundIdx].HostVerifiedStatus,
							ProposedStatusLabel: items[foundIdx].ModelProposedStatus,
							StatusDiverges:      hypDiverges,
							Reason:              fmt.Sprintf("modelProposedStatus=%s hostVerifiedStatus=%s", items[foundIdx].ModelProposedStatus, items[foundIdx].HostVerifiedStatus),
						},
					},
				})
				emitResearchEvent(deps, ctx, ResearchSessionEvent{
					ResearchID:   "hyp_" + sessionID + "_" + id,
					ExperimentID: items[foundIdx].BoundExperimentID,
					Lab:          "experiments",
					ToolName:     "research_manage_hypotheses",
					Status:       "COMPLETED",
					Summary:      fmt.Sprintf("Updated hypothesis %s (rev=%d model=%s host=%s)", id, items[foundIdx].Revision, items[foundIdx].ModelProposedStatus, items[foundIdx].HostVerifiedStatus),
					OracleDigest: items[foundIdx].OracleDigest,
				})
				respObj := map[string]any{"hypothesis": items[foundIdx]}
				if strings.TrimSpace(expID) == "" && items[foundIdx].HostVerifiedStatus == HostHypUnverified &&
					(items[foundIdx].ModelProposedStatus == "SUPPORTED" || items[foundIdx].ModelProposedStatus == "REFUTED" || items[foundIdx].ModelProposedStatus == "INCONCLUSIVE") {
					respObj["hostVerificationNote"] = "experiment_id was omitted; hostVerifiedStatus remains UNVERIFIED until update binds an authentic persisted experiment_id."
				} else if hypDiverges {
					respObj["hostVerificationNote"] = fmt.Sprintf("modelProposedStatus=%s diverges from authoritative hostVerifiedStatus=%s; report both separately and treat hostVerifiedStatus as authoritative.", items[foundIdx].ModelProposedStatus, items[foundIdx].HostVerifiedStatus)
				}
				b, _ := json.Marshal(respObj)
				return string(b), nil

			default:
				return "", fmt.Errorf("unsupported hypothesis action %q", action)
			}
		},
	})

	// 8. experiment_run_workspace (runs real workspace baseline + candidate variants against hidden host Common Oracle!)
	cm.Register(capabilities.Tool{
		Definition: capabilities.ToolDefinition{
			Name:        "experiment_run_workspace",
			Description: "Create and execute a controlled experiment on the current workspace repository against the host's hidden independent Common Oracle in isolated git worktrees (baseline + Arm A + optional Arm B). Main workspace source is NEVER modified. Returns immutable trial outcomes, test statuses, benchmark metrics, and decision without revealing oracle code.",
			Category:    "research_lab",
			Effects:     []capabilities.EffectKind{capabilities.EffectSystem},
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"objective":     map[string]any{"type": "string", "description": "Research objective or hypothesis being tested"},
					"hypothesis_id": map[string]any{"type": "string", "description": "Optional hypothesis ID (e.g. H1) linked to this experiment"},
					"target_file":   map[string]any{"type": "string", "description": "Workspace target Go source file to vary across arms (e.g. engine.go)"},
					"arm_a_source":  map[string]any{"type": "string", "description": "Complete Go source code for candidate Arm A"},
					"arm_b_source":  map[string]any{"type": "string", "description": "Optional complete Go source code for candidate Arm B"},
				},
				"required": []string{"objective", "target_file"},
			},
		},
		Handler: func(ctx context.Context, args map[string]any) (string, error) {
			sessionID, err := validateResearchContext(ctx, deps)
			if err != nil {
				return "", err
			}
			if deps.ResolveWorkspaceOracle == nil {
				return "", fmt.Errorf("WORKSPACE_ORACLE_UNAVAILABLE: host has not bound an independent oracle for this workspace")
			}
			expMgr, err := deps.resolveExpManager()
			if err != nil {
				return "", err
			}
			binding, err := deps.ResolveWorkspaceOracle(deps.Workspace)
			if err != nil {
				return "", fmt.Errorf("WORKSPACE_ORACLE_RESOLVE_FAILED: %w", err)
			}
			obj, _ := args["objective"].(string)
			hypID, _ := args["hypothesis_id"].(string)
			targetFile, _ := args["target_file"].(string)
			armASrc, _ := args["arm_a_source"].(string)
			armBSrc, _ := args["arm_b_source"].(string)

			exp, err := expMgr.CreateWorkspaceExperiment(ctx, deps.Workspace, obj, binding)
			if err != nil {
				return "", err
			}
			emitResearchEvent(deps, ctx, ResearchSessionEvent{
				ResearchID:   exp.ID,
				ExperimentID: exp.ID,
				Lab:          "experiments",
				ToolName:     "experiment_run_workspace",
				Status:       "RUNNING",
				Summary:      fmt.Sprintf("Running controlled workspace experiment (%s) for %s", hypID, obj),
			})
			exp, err = expMgr.PrepareVariants(ctx, exp.ID)
			if err != nil {
				return "", err
			}
			if strings.TrimSpace(armASrc) != "" {
				if _, err := expMgr.ApplyChanges(ctx, exp.ID, "A", targetFile, armASrc); err != nil {
					return "", fmt.Errorf("Arm A rejected: %w", err)
				}
			}
			if strings.TrimSpace(armBSrc) != "" {
				if _, err := expMgr.ApplyChanges(ctx, exp.ID, "B", targetFile, armBSrc); err != nil {
					return "", fmt.Errorf("Arm B rejected: %w", err)
				}
			}
			exp, err = expMgr.RunAll(ctx, exp.ID)
			if err != nil {
				emitResearchEvent(deps, ctx, ResearchSessionEvent{
					ResearchID:   exp.ID,
					ExperimentID: exp.ID,
					Lab:          "experiments",
					ToolName:     "experiment_run_workspace",
					Status:       statusFromError(ctx, err),
					Summary:      "Workspace experiment oracle run failed/canceled",
					Error:        err.Error(),
				})
				return "", err
			}
			mu.Lock()
			expCache[exp.ID] = ownedExperiment{
				exp:           exp,
				chatSessionID: sessionID,
				workspace:     deps.Workspace,
			}
			mu.Unlock()

			// Build sanitized telemetry: NEVER reveal hidden oracle source code or hidden test inputs!
			armSummaries := map[string]map[string]any{}
			for _, tr := range exp.Trials {
				sum := armSummaries[tr.Arm]
				if sum == nil {
					sum = map[string]any{
						"arm":        tr.Arm,
						"trials":     0,
						"outcomes":   []string{},
						"tests":      tr.Tests,
						"benchmarks": []experiments.BenchmarkSample{},
					}
					armSummaries[tr.Arm] = sum
				}
				sum["trials"] = sum["trials"].(int) + 1
				sum["outcomes"] = append(sum["outcomes"].([]string), string(tr.Outcome))
				sum["tests"] = tr.Tests
				if len(tr.Benchmarks) > 0 {
					sum["benchmarks"] = append(sum["benchmarks"].([]experiments.BenchmarkSample), tr.Benchmarks...)
				}
				if tr.Outcome != experiments.ValidTrial && strings.TrimSpace(tr.Reason) != "" {
					sum["failureReason"] = tr.Reason
				}
			}
			emitResearchEvent(deps, ctx, ResearchSessionEvent{
				ResearchID:   exp.ID,
				ExperimentID: exp.ID,
				Lab:          "experiments",
				ToolName:     "experiment_run_workspace",
				Status:       "COMPLETED",
				Summary:      fmt.Sprintf("Completed workspace experiment %s (%d trials, outcome=%s, winner=%s)", exp.ID, len(exp.Trials), exp.Decision.Outcome, exp.Decision.Winner),
				OracleDigest: exp.OracleDigest,
				Winner:       exp.Decision.Winner,
			})
			// Build host-measured multi-dimensional trade-off evidence (latency, bytes/op, allocs/op)
			// strictly from persisted trial benchmark samples without altering the statistical oracle.
			outcomeStr := string(exp.Decision.Outcome)
			expVerdictKind := capabilities.VerdictKindInconclusive
			switch strings.ToUpper(strings.TrimSpace(outcomeStr)) {
			case "BETTER":
				expVerdictKind = capabilities.VerdictKindVerifiedImproved
			case "WORSE":
				expVerdictKind = capabilities.VerdictKindVerifiedRegressed
			case "EQUIVALENT":
				expVerdictKind = capabilities.VerdictKindVerifiedEquivalent
			case "NO_DECISION":
				expVerdictKind = capabilities.VerdictKindInconclusive
			}
			armDecByName := make(map[string]experiments.ArmDecision, len(exp.Decision.Arms))
			for _, ad := range exp.Decision.Arms {
				armDecByName[ad.Arm] = ad
			}
			medianInt64 := func(vals []int64) int64 {
				if len(vals) == 0 {
					return 0
				}
				cp := append([]int64(nil), vals...)
				sort.Slice(cp, func(i, j int) bool { return cp[i] < cp[j] })
				return cp[len(cp)/2]
			}
			armBytes := map[string][]int64{}
			armAllocs := map[string][]int64{}
			for _, tr := range exp.Trials {
				for _, bm := range tr.Benchmarks {
					armBytes[tr.Arm] = append(armBytes[tr.Arm], int64(bm.BytesPerOp))
					armAllocs[tr.Arm] = append(armAllocs[tr.Arm], int64(bm.AllocsPerOp))
				}
			}
			baseDec := armDecByName["baseline"]
			baseBytesMed := medianInt64(armBytes["baseline"])
			baseAllocsMed := medianInt64(armAllocs["baseline"])
			var tradeoffs []capabilities.MetricTradeoffEvidence
			for _, ad := range exp.Decision.Arms {
				if ad.Arm == "baseline" {
					continue
				}
				speedup := 0.0
				if baseDec.Median > 0 && ad.Median > 0 {
					speedup = baseDec.Median / ad.Median
				}
				tradeoffs = append(tradeoffs, capabilities.MetricTradeoffEvidence{
					Subject:               ad.Arm,
					BaselineLabel:         "baseline",
					LatencyBaselineNs:     baseDec.Median,
					LatencyCandidateNs:    ad.Median,
					ObservedSpeedupX:      speedup,
					BytesPerOpBaseline:    baseBytesMed,
					BytesPerOpCandidate:   medianInt64(armBytes[ad.Arm]),
					AllocsPerOpBaseline:   baseAllocsMed,
					AllocsPerOpCandidate:  medianInt64(armAllocs[ad.Arm]),
					BaselineCV:            baseDec.CoefficientVariation,
					CandidateCV:           ad.CoefficientVariation,
					StatisticallyVerified: strings.EqualFold(strings.TrimSpace(string(ad.Comparison)), "BETTER"),
				})
			}

			// Record host-verified readback evidence of the sealed experiment.json on disk
			// along with the authoritative oracle verdict and metric trade-offs.
			expFilePath := expMgr.ExperimentStatePath(exp.ID)
			evFiles := map[string]string{}
			if ver, vErr := capabilities.FileVersion(expFilePath); vErr == nil && ver != "" && ver != "MISSING" {
				evFiles[expFilePath] = ver
			}
			capabilities.RecordToolEvidence(ctx, capabilities.ToolEvidence{
				WorkspaceRoot: deps.Workspace,
				Files:         evFiles,
				AuthoritativeVerdicts: []capabilities.AuthoritativeVerdictEvidence{
					{
						SubjectID:        exp.ID,
						EvidenceID:       exp.ID,
						SourceKind:       "oracle_decision",
						HostVerdictKind:  expVerdictKind,
						HostVerdictLabel: outcomeStr,
						Reason:           exp.Decision.StatisticalLimitations,
						Tradeoffs:        tradeoffs,
					},
				},
			})
			b, _ := json.Marshal(map[string]any{
				"experimentId":           exp.ID,
				"hypothesisId":           hypID,
				"baselineFp":             exp.Baseline.Fingerprint,
				"oracleDigest":           exp.OracleDigest,
				"hostSeal":               exp.HostSeal,
				"checksum":               exp.Checksum,
				"trialCount":             len(exp.Trials),
				"decisionOutcome":        exp.Decision.Outcome,
				"decisionWinner":         exp.Decision.Winner,
				"decisionRationale":      exp.Decision.Rationale,
				"statisticalLimitations": exp.Decision.StatisticalLimitations,
				"armDecisions":           exp.Decision.Arms,
				"arms":                   armSummaries,
			})
			return string(b), nil
		},
	})
}
