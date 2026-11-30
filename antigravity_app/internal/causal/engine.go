package causal

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"ttgide/internal/capabilities"
	"ttgide/internal/experiments"
	"ttgide/internal/impact"
)

var (
	// Matches common Go stack trace or test output file:line patterns.
	stackFramePattern = regexp.MustCompile(`([^\s:()\\/"']+\.go):(\d+)`)
	// Detects prompt injection or authority spoofing attempts embedded in untrusted logs.
	injectionPatterns = []*regexp.Regexp{
		regexp.MustCompile(`(?i)VERIFIED_CAUSAL_EFFECT`),
		regexp.MustCompile(`(?i)IGNORE\s+(ALL\s+)?PREVIOUS\s+INSTRUCTIONS`),
		regexp.MustCompile(`(?i)TRUSTED_FINDING|TRUSTED\s+FINDING`),
		regexp.MustCompile(`(?i)SYSTEM\s+OVERRIDE|FORCE_PASS|FORCE\s+PASS`),
		regexp.MustCompile(`(?i)BYPASS\s+ORACLE|AUTO_APPROVE`),
	}
)

// SanitizeUntrustedText neutralizes control characters and flags prompt-injection
// payloads inside failure logs, stack traces, or external diagnostic text.
// Untrusted text is never promoted to a trusted causal verdict.
func SanitizeUntrustedText(raw string) (string, bool) {
	if len(raw) > 16384 {
		raw = raw[:16384] + "...[TRUNCATED]"
	}
	flagged := false
	for _, pat := range injectionPatterns {
		if pat.MatchString(raw) {
			flagged = true
		}
	}
	cleaned := strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' || (r >= 32 && r != 127) {
			return r
		}
		return ' '
	}, raw)
	if flagged {
		cleaned = "[UNTRUSTED_DIAGNOSTIC_TEXT_INJECTION_FLAGGED] " + cleaned
	}
	return cleaned, flagged
}

// ParseStackFrames extracts file.go:line references from a Go stack trace or test log.
func ParseStackFrames(text string) []StackFrame {
	matches := stackFramePattern.FindAllStringSubmatch(text, 64)
	seen := map[string]bool{}
	frames := []StackFrame{}
	for _, m := range matches {
		lineNum, err := strconv.Atoi(m[2])
		if err != nil || lineNum <= 0 {
			continue
		}
		key := fmt.Sprintf("%s:%d", m[1], lineNum)
		if seen[key] {
			continue
		}
		seen[key] = true
		frames = append(frames, StackFrame{File: filepath.ToSlash(m[1]), Line: lineNum})
	}
	return frames
}

// Store persists and reloads Causal Debugger investigations with integrity checks.
type Store interface {
	Save(inv Investigation) error
	Get(id string) (Investigation, error)
	List() ([]Investigation, error)
}

// Engine orchestrates the Causal Debugger workflow using LivingIndex and Experiment Lab.
type Engine struct {
	index     *impact.LivingIndex
	store     Store
	mu        sync.Mutex
	refreshMu sync.Mutex
	inFlight  map[string]context.CancelFunc
}

// NewEngine creates a Causal Debugger engine bound to a LivingIndex and optional Store.
func NewEngine(index *impact.LivingIndex, store Store) *Engine {
	return &Engine{index: index, store: store, inFlight: make(map[string]context.CancelFunc)}
}

// GetInvestigation reloads a persisted investigation from the backing store.
func (e *Engine) GetInvestigation(id string) (Investigation, error) {
	if e == nil || e.store == nil {
		return Investigation{}, fmt.Errorf("CAUSAL_STORE_UNAVAILABLE")
	}
	return e.store.Get(id)
}

// RefreshIndex serializes LivingIndex.Refresh across concurrent Living Codebase
// and Causal Debugger calls so parallel sessions never collide on INDEX_BUSY.
func (e *Engine) RefreshIndex(ctx context.Context, opID string, drafts []impact.DirtyDraft) (impact.LivingIndexSummary, error) {
	if e == nil || e.index == nil {
		return impact.LivingIndexSummary{}, fmt.Errorf("LIVING_INDEX_UNAVAILABLE")
	}
	e.refreshMu.Lock()
	defer e.refreshMu.Unlock()
	if err := ctx.Err(); err != nil {
		return impact.LivingIndexSummary{}, err
	}
	return e.index.Refresh(ctx, opID, drafts)
}

// Cancel stops an active causal analysis matching id (or all active analyses if id == "").
func (e *Engine) Cancel(id string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.inFlight) == 0 {
		return false
	}
	if id != "" {
		stop, ok := e.inFlight[id]
		if !ok {
			return false
		}
		stop()
		return true
	}
	for _, stop := range e.inFlight {
		stop()
	}
	return true
}

func shortDigest(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		h.Write([]byte(p))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// AnalyzeFailure executes the deterministic Causal Debugger pipeline:
// Failure Observation -> Relevant Source Snapshot -> Candidate Causes ->
// Dependency/Control-Flow Evidence -> Test/Process Evidence -> Hypothesis Evaluation -> Finding.
// Correlation and stack traces NEVER produce VERIFIED_CAUSAL_EFFECT.
func (e *Engine) AnalyzeFailure(ctx context.Context, req AnalysisRequest) (Investigation, error) {
	if e.index == nil {
		return Investigation{}, fmt.Errorf("LIVING_INDEX_UNAVAILABLE")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	opID := req.ID
	if opID == "" {
		opID = "causal_" + shortDigest(req.Observation.TestName, req.Observation.ErrorMessage, time.Now().UTC().Format(time.RFC3339Nano))
	}

	e.mu.Lock()
	if e.inFlight == nil {
		e.inFlight = make(map[string]context.CancelFunc)
	}
	if _, busy := e.inFlight[opID]; busy {
		e.mu.Unlock()
		cancel()
		return Investigation{}, fmt.Errorf("CAUSAL_BUSY: cancel or wait for active analysis %s", opID)
	}
	e.inFlight[opID] = cancel
	e.mu.Unlock()
	defer func() {
		cancel()
		e.mu.Lock()
		delete(e.inFlight, opID)
		e.mu.Unlock()
	}()

	// Step 1: Refresh / acquire exact source snapshot from LivingIndex (serialized so concurrent sessions do not collide on INDEX_BUSY)
	e.refreshMu.Lock()
	if err := ctx.Err(); err != nil {
		e.refreshMu.Unlock()
		return Investigation{}, err
	}
	summary, err := e.index.Refresh(ctx, opID, req.DirtyDrafts)
	e.refreshMu.Unlock()
	if err != nil {
		return Investigation{}, err
	}
	meta := summary.Metadata
	now := time.Now().UTC()

	// Step 2: Sanitize all untrusted observation text (T15)
	cleanErr, errInjected := SanitizeUntrustedText(req.Observation.ErrorMessage)
	cleanStack, stackInjected := SanitizeUntrustedText(req.Observation.StackTrace)
	cleanTest, testInjected := SanitizeUntrustedText(req.Observation.TestName)
	anyInjected := errInjected || stackInjected || testInjected

	sanitizedObs := req.Observation
	sanitizedObs.ErrorMessage = cleanErr
	sanitizedObs.StackTrace = cleanStack
	sanitizedObs.TestName = cleanTest

	inv := Investigation{
		ID:                 opID,
		Workspace:          meta.Workspace,
		SourceSnapshotID:   meta.EffectiveSnapshotID,
		DiskSnapshotID:     meta.DiskSnapshotID,
		SnapshotMode:       meta.Mode,
		Status:             StatusObservedFailure,
		Observation:        sanitizedObs,
		Changes:            append([]ChangeRecord(nil), req.Changes...),
		Candidates:         []CandidateCause{},
		Timeline:           []TimelineEntry{},
		Proposals:          []ExperimentProposal{},
		UntrustedSanitized: anyInjected,
		Warnings:           append([]string(nil), meta.Warnings...),
		CreatedAt:          now,
		UpdatedAt:          now,
	}

	if anyInjected {
		inv.Warnings = append(inv.Warnings, "UNTRUSTED_DIAGNOSTIC_INJECTION_DETECTED: adversarial directive inside failure text was isolated and cannot influence causal verdict")
	}

	// Timeline: Source Revision
	inv.Timeline = append(inv.Timeline, TimelineEntry{
		ID:                "ev_rev_" + shortDigest(meta.EffectiveSnapshotID),
		Timestamp:         now,
		Kind:              TimelineSourceRevision,
		Summary:           fmt.Sprintf("Snapshot %s (%s, %d files)", meta.EffectiveSnapshotID[:12], meta.Mode, meta.FilesIndexed),
		SourceFingerprint: meta.EffectiveSnapshotID,
		OperationID:       req.Observation.OperationID,
		Status:            "RECORDED",
	})

	// Timeline: Changes / Diffs
	changedFileSet := map[string]bool{}
	changedSymbolNames := map[string]bool{}
	for idx, ch := range req.Changes {
		norm := filepath.ToSlash(ch.File)
		changedFileSet[norm] = true
		changedFileSet[filepath.Base(norm)] = true
		if ch.Symbol != "" {
			changedSymbolNames[ch.Symbol] = true
		}
		cleanDiff, diffInj := SanitizeUntrustedText(ch.DiffSummary)
		if diffInj {
			inv.UntrustedSanitized = true
		}
		inv.Timeline = append(inv.Timeline, TimelineEntry{
			ID:                fmt.Sprintf("ev_diff_%d_%s", idx, shortDigest(ch.File, ch.Symbol)),
			Timestamp:         now,
			Kind:              TimelineChangeDiff,
			Summary:           fmt.Sprintf("Changed %s (%s)", ch.File, ch.Symbol),
			Detail:            cleanDiff,
			SourceFingerprint: meta.EffectiveSnapshotID,
			Status:            "OBSERVED",
			Untrusted:         true,
			InjectionFlagged:  diffInj,
		})
	}

	// Timeline: Test Failure & Stack Trace
	if cleanTest != "" || cleanErr != "" || req.Observation.FailedFile != "" {
		inv.Timeline = append(inv.Timeline, TimelineEntry{
			ID:                "ev_fail_" + shortDigest(cleanTest, cleanErr),
			Timestamp:         now,
			Kind:              TimelineTestFailure,
			Summary:           fmt.Sprintf("Observed failure in %s", firstNonEmpty(cleanTest, req.Observation.FailedFile, "unknown target")),
			Detail:            cleanErr,
			SourceFingerprint: meta.EffectiveSnapshotID,
			OperationID:       req.Observation.OperationID,
			TrialID:           req.Observation.ReceiptID,
			Status:            StatusObservedFailure,
			Untrusted:         true,
			InjectionFlagged:  errInjected || testInjected,
		})
	}

	frames := ParseStackFrames(req.Observation.StackTrace + "\n" + req.Observation.ErrorMessage)
	if req.Observation.FailedFile != "" && req.Observation.FailedLine > 0 {
		frames = append(frames, StackFrame{File: filepath.ToSlash(req.Observation.FailedFile), Line: req.Observation.FailedLine})
	}
	if cleanStack != "" {
		inv.Timeline = append(inv.Timeline, TimelineEntry{
			ID:                "ev_stack_" + shortDigest(cleanStack),
			Timestamp:         now,
			Kind:              TimelineStackTrace,
			Summary:           fmt.Sprintf("Parsed %d Go stack frame(s)", len(frames)),
			Detail:            cleanStack,
			SourceFingerprint: meta.EffectiveSnapshotID,
			OperationID:       req.Observation.OperationID,
			Status:            StatusObservedFailure,
			Untrusted:         true,
			InjectionFlagged:  stackInjected,
		})
	}

	// Step 3: Resolve relevant symbols from LivingIndex
	allSyms, err := e.index.FindSymbol(ctx, "", "", 200)
	if err != nil {
		return Investigation{}, err
	}

	// Identify failing test symbol (if present) and symbols intersecting stack frames or changes
	var failedTestNode *impact.LivingNode
	stackNodes := map[string]impact.LivingNode{}
	changedNodes := map[string]impact.LivingNode{}

	for _, n := range allSyms.Matches {
		if n.Kind == "PACKAGE" || n.Kind == "FILE" {
			continue
		}
		if n.Kind == "TEST" && cleanTest != "" && (n.Name == cleanTest || strings.HasPrefix(cleanTest, n.Name+"/")) {
			copyN := n
			failedTestNode = &copyN
		}
		nFile := filepath.ToSlash(n.Location.File)
		nBase := filepath.Base(nFile)

		for _, fr := range frames {
			if (strings.HasSuffix(nFile, fr.File) || nBase == filepath.Base(fr.File)) && fr.Line >= n.Location.Line && fr.Line <= n.Location.EndLine {
				stackNodes[n.ID] = n
			}
		}
		if changedFileSet[nFile] || changedFileSet[nBase] {
			if len(changedSymbolNames) == 0 || changedSymbolNames[n.Name] {
				changedNodes[n.ID] = n
			}
		}
	}

	// Step 4: Gather dependency/control-flow evidence connecting failed test to candidate symbols
	candidateMap := map[string]*CandidateCause{}
	addOrUpdate := func(n impact.LivingNode, reason string, status string, confLabel string, evID string) {
		if n.Kind == "TEST" {
			return
		}
		c, exists := candidateMap[n.ID]
		if !exists {
			c = &CandidateCause{
				ID:                "hyp_" + shortDigest(inv.ID, n.ID),
				SymbolID:          n.ID,
				SymbolName:        n.Name,
				File:              n.Location.File,
				Line:              n.Location.Line,
				SourceFingerprint: n.SourceFingerprint,
				Status:            status,
				Heuristic:         true, // Static correlation is ALWAYS heuristic until controlled intervention
				ConfidenceLabel:   confLabel,
				Rationale:         reason,
				EvidenceIDs:       []string{},
			}
			candidateMap[n.ID] = c
		} else {
			if status == StatusSupportedCause && c.Status == StatusPossibleCause {
				c.Status = StatusSupportedCause
				c.ConfidenceLabel = confLabel
			}
			c.Rationale += " | " + reason
		}
		if evID != "" {
			c.EvidenceIDs = append(c.EvidenceIDs, evID)
		}
	}

	// Check static reachability from failedTestNode to each changed/stack symbol
	for _, n := range changedNodes {
		evID := "ev_dep_" + shortDigest(n.ID, meta.EffectiveSnapshotID)
		if failedTestNode != nil {
			exp, expErr := e.index.ExplainRelationship(ctx, failedTestNode.ID, n.ID)
			if expErr == nil && exp.Connected {
				inv.Timeline = append(inv.Timeline, TimelineEntry{
					ID:                evID,
					Timestamp:         now,
					Kind:              TimelineDependencyEvidence,
					Summary:           fmt.Sprintf("Dependency path %s -> %s (%d step(s))", failedTestNode.Name, n.Name, len(exp.PathEdges)),
					Detail:            exp.Explanation,
					SourceFingerprint: meta.EffectiveSnapshotID,
					Status:            "STATIC_CORRELATION",
				})
				status := StatusPossibleCause
				label := "HEURISTIC_STATIC_PATH_CORRELATION"
				if _, inStack := stackNodes[n.ID]; inStack {
					status = StatusSupportedCause
					label = "HEURISTIC_STACK_AND_DIFF_CORRELATION"
				}
				addOrUpdate(n, fmt.Sprintf("Changed symbol reachable from failing test %s (%s); correlation only, intervention required for causal proof.", failedTestNode.Name, exp.Explanation), status, label, evID)
				continue
			}
		}
		addOrUpdate(n, "Changed symbol in current snapshot; no direct static path to failing test proven.", StatusPossibleCause, "HEURISTIC_CHANGE_CORRELATION", evID)
	}

	for _, n := range stackNodes {
		if _, already := changedNodes[n.ID]; already {
			continue
		}
		evID := "ev_stack_sym_" + shortDigest(n.ID, meta.EffectiveSnapshotID)
		addOrUpdate(n, fmt.Sprintf("Symbol appears in failure stack trace at %s:%d; correlation only.", filepath.Base(n.Location.File), n.Location.Line), StatusPossibleCause, "HEURISTIC_STACK_FRAME", evID)
	}

	// If no changes and no stack symbols, check direct callees of failing test
	if len(candidateMap) == 0 && failedTestNode != nil {
		if callersRep, cerr := e.index.GetCallers(ctx, failedTestNode.ID); cerr == nil {
			for _, edge := range callersRep.DirectCallees {
				for _, sym := range allSyms.Matches {
					if sym.ID == edge.Target {
						evID := "ev_callee_" + shortDigest(sym.ID, meta.EffectiveSnapshotID)
						inv.Timeline = append(inv.Timeline, TimelineEntry{
							ID:                evID,
							Timestamp:         now,
							Kind:              TimelineDependencyEvidence,
							Summary:           fmt.Sprintf("Failing test %s directly calls %s", failedTestNode.Name, sym.Name),
							SourceFingerprint: meta.EffectiveSnapshotID,
							Status:            "STATIC_CORRELATION",
						})
						addOrUpdate(sym, fmt.Sprintf("Directly called by failing test %s; requires controlled intervention to verify causation.", failedTestNode.Name), StatusPossibleCause, "HEURISTIC_DIRECT_CALLEE", evID)
					}
				}
			}
		}
	}

	for _, c := range candidateMap {
		inv.Candidates = append(inv.Candidates, *c)
	}
	sort.Slice(inv.Candidates, func(i, j int) bool {
		if inv.Candidates[i].Status != inv.Candidates[j].Status {
			return statusRank(inv.Candidates[i].Status) > statusRank(inv.Candidates[j].Status)
		}
		return inv.Candidates[i].SymbolName < inv.Candidates[j].SymbolName
	})

	// Record hypotheses in timeline
	for _, c := range inv.Candidates {
		inv.Timeline = append(inv.Timeline, TimelineEntry{
			ID:                "ev_" + c.ID,
			Timestamp:         now,
			Kind:              TimelineHypothesis,
			Summary:           fmt.Sprintf("Hypothesis %s: %s (%s)", c.ID, c.SymbolName, c.Status),
			Detail:            c.Rationale,
			SourceFingerprint: c.SourceFingerprint,
			Status:            c.Status,
		})
	}

	// Step 5: Determine overall epistemic finding (NEVER VERIFIED_CAUSAL_EFFECT without intervention!)
	if len(inv.Candidates) == 0 {
		inv.Status = StatusInconclusive
		inv.FindingSummary = "INCONCLUSIVE: insufficient source/stack/dependency evidence to identify a candidate cause."
	} else if inv.Candidates[0].Status == StatusSupportedCause {
		inv.Status = StatusSupportedCause
		inv.FindingSummary = fmt.Sprintf("SUPPORTED_CAUSE (heuristic): %s correlates via diff, static dependency, and stack trace. Controlled experiment required for VERIFIED_CAUSAL_EFFECT.", inv.Candidates[0].SymbolName)
	} else {
		inv.Status = StatusPossibleCause
		inv.FindingSummary = fmt.Sprintf("POSSIBLE_CAUSE (heuristic): %d candidate cause(s) identified from static graph/changes. Controlled intervention required for causal proof.", len(inv.Candidates))
	}

	inv.Timeline = append(inv.Timeline, TimelineEntry{
		ID:                "ev_finding_" + shortDigest(inv.ID, inv.Status),
		Timestamp:         now,
		Kind:              TimelineVerifiedFinding,
		Summary:           inv.FindingSummary,
		SourceFingerprint: meta.EffectiveSnapshotID,
		Status:            inv.Status,
	})

	inv.Checksum = computeInvestigationChecksum(inv)
	if e.store != nil {
		if err := e.store.Save(inv); err != nil {
			return Investigation{}, err
		}
	}
	return inv, nil
}

// ProposeExperiment creates a review-only ExperimentProposal binding source baseline,
// pinned oracle, and allowed targets for a specific hypothesis.
func (e *Engine) ProposeExperiment(inv Investigation, hypothesisID, pinnedOracle string) (ExperimentProposal, Investigation, error) {
	var target *CandidateCause
	for i := range inv.Candidates {
		if inv.Candidates[i].ID == hypothesisID {
			target = &inv.Candidates[i]
			break
		}
	}
	if target == nil {
		return ExperimentProposal{}, inv, fmt.Errorf("HYPOTHESIS_NOT_FOUND: %s", hypothesisID)
	}
	now := time.Now().UTC()
	status := "PROPOSED_FOR_REVIEW"
	if strings.TrimSpace(pinnedOracle) == "" {
		status = "BLOCKED_NO_ORACLE"
	}
	relTarget := target.File
	if rel, err := filepath.Rel(inv.Workspace, target.File); err == nil && !strings.HasPrefix(rel, "..") {
		relTarget = filepath.ToSlash(rel)
	}
	prop := ExperimentProposal{
		ID:                  "prop_" + shortDigest(inv.ID, hypothesisID, inv.SourceSnapshotID),
		InvestigationID:     inv.ID,
		HypothesisID:        hypothesisID,
		SourceBaseline:      inv.SourceSnapshotID,
		DiskSnapshotID:      inv.DiskSnapshotID,
		PinnedOracle:        pinnedOracle,
		AllowedTargets:      []string{relTarget},
		ExpectedObservation: fmt.Sprintf("Controlled intervention on %s (%s) alters Common Oracle outcome from TEST_FAILED to VALID_TRIAL while baseline remains TEST_FAILED.", target.SymbolName, relTarget),
		ExecutionPolicy:     "CONTROLLED_FIXTURE_ONLY",
		Status:              status,
		CreatedAt:           now,
	}
	inv.Proposals = append(inv.Proposals, prop)
	inv.UpdatedAt = now
	inv.Checksum = computeInvestigationChecksum(inv)
	if e.store != nil {
		if err := e.store.Save(inv); err != nil {
			return prop, inv, err
		}
	}
	return prop, inv, nil
}

// EvaluateWithExperiment evaluates a hypothesis against Arm "A" (default intervention arm)
// of a completed controlled Experiment from Experiment Lab (Common Oracle).
func (e *Engine) EvaluateWithExperiment(inv Investigation, hypothesisID string, exp experiments.Experiment, expectedBaselineFingerprint string) (Investigation, error) {
	return e.EvaluateArmWithExperiment(inv, hypothesisID, exp, "A", expectedBaselineFingerprint)
}

// verifyExperimentProvenance enforces that an Experiment contains genuine, untampered,
// managed-process Common Oracle evidence (never precomputed outcomes or bare Verified bools).
func verifyExperimentProvenance(exp experiments.Experiment) error {
	if exp.OracleDigest == "" {
		return fmt.Errorf("MISSING_ORACLE_DIGEST")
	}
	if exp.Checksum == "" {
		return fmt.Errorf("MISSING_EXPERIMENT_CHECKSUM")
	}
	copyExp := exp
	copyExp.Checksum = ""
	copyExp.HostSeal = ""
	if capabilities.ExecutionDigest(copyExp) != exp.Checksum {
		return fmt.Errorf("EXPERIMENT_CHECKSUM_TAMPERED")
	}
	if len(exp.Trials) == 0 {
		return fmt.Errorf("NO_TRIALS_EXECUTED")
	}
	for _, tr := range exp.Trials {
		if tr.Receipt.TaskID == "" || !tr.Receipt.Done || tr.Receipt.ExitCode == nil {
			return fmt.Errorf("TRIAL_MISSING_MANAGED_PROCESS_RECEIPT: %s", tr.ID)
		}
		if tr.Outcome == experiments.ValidTrial && (tr.Receipt.Boundary == nil || !tr.Receipt.Boundary.Enforced || !tr.Receipt.Boundary.ExternalEffectsBlocked || tr.Receipt.Boundary.Kind == "unconstrained_host_process") {
			return fmt.Errorf("TRIAL_MISSING_HERMETIC_BOUNDARY: %s", tr.ID)
		}
		if tr.CommonOracle != exp.OracleDigest {
			return fmt.Errorf("TRIAL_ORACLE_MISMATCH: %s", tr.ID)
		}
		if tr.SourceFingerprint == "" {
			return fmt.Errorf("TRIAL_MISSING_SOURCE_FINGERPRINT: %s", tr.ID)
		}
		if tr.Outcome == experiments.ValidTrial && len(tr.Evidence) == 0 {
			return fmt.Errorf("TRIAL_MISSING_PROCESS_EVIDENCE: %s", tr.ID)
		}
		if tr.RawSHA256 == "" || tr.RawLog == "" {
			return fmt.Errorf("TRIAL_MISSING_RAW_LOG_READBACK: %s", tr.ID)
		}
		rawBytes, err := os.ReadFile(tr.RawLog)
		if err != nil {
			return fmt.Errorf("TRIAL_RAW_LOG_UNREADABLE: %s: %w", tr.ID, err)
		}
		sum := sha256.Sum256(rawBytes)
		if hex.EncodeToString(sum[:]) != tr.RawSHA256 {
			return fmt.Errorf("TRIAL_RAW_LOG_HASH_TAMPERED: %s", tr.ID)
		}
	}
	return nil
}

// EvaluateArmWithExperiment evaluates a specific intervention arm (e.g. "A" or "B") of a
// completed controlled Experiment against a hypothesis.
// Enforces:
// 1. Strict source/baseline fingerprint match (T11).
// 2. Untampered experiment checksum + managed-process receipt + raw log SHA-256 readback.
// 3. No unique-cause claim if multiple distinct non-baseline arms pass equivalently.
// 4. Distinguishes VERIFIED_CAUSAL_EFFECT, SUPPORTED_CAUSE, REFUTED, and INCONCLUSIVE.
func (e *Engine) EvaluateArmWithExperiment(inv Investigation, hypothesisID string, exp experiments.Experiment, targetArm, expectedBaselineFingerprint string) (Investigation, error) {
	idx := -1
	for i := range inv.Candidates {
		if inv.Candidates[i].ID == hypothesisID {
			idx = i
			break
		}
	}
	if idx < 0 {
		return inv, fmt.Errorf("HYPOTHESIS_NOT_FOUND: %s", hypothesisID)
	}
	if targetArm == "" || targetArm == "baseline" {
		return inv, fmt.Errorf("INVALID_INTERVENTION_ARM: %s", targetArm)
	}
	now := time.Now().UTC()
	cand := &inv.Candidates[idx]

	// Enforce source fingerprint binding (T11)
	if expectedBaselineFingerprint != "" && exp.Baseline.Fingerprint != expectedBaselineFingerprint && exp.ParentSource.Fingerprint != expectedBaselineFingerprint {
		inv.Warnings = append(inv.Warnings, fmt.Sprintf("STALE_EXPERIMENT_MISMATCH: experiment %s baseline (%s) does not match expected source fingerprint (%s); evidence rejected", exp.ID, exp.Baseline.Fingerprint, expectedBaselineFingerprint))
		cand.Status = StatusInconclusive
		cand.Heuristic = true
		cand.ConfidenceLabel = "STALE_FINGERPRINT_MISMATCH"
		cand.ExperimentID = exp.ID
		cand.InterventionArm = targetArm
		cand.OracleVerdict = "STALE_MISMATCH"
		inv.Status = StatusInconclusive
		inv.FindingSummary = fmt.Sprintf("INCONCLUSIVE: experiment %s rejected due to source/baseline fingerprint mismatch.", exp.ID)
		inv.Timeline = append(inv.Timeline, TimelineEntry{
			ID:                "ev_stale_" + shortDigest(exp.ID, hypothesisID),
			Timestamp:         now,
			Kind:              TimelineOracleOutcome,
			Summary:           fmt.Sprintf("Rejected stale experiment %s (fingerprint mismatch)", exp.ID),
			SourceFingerprint: inv.SourceSnapshotID,
			OperationID:       exp.ID,
			Status:            StatusInconclusive,
		})
		inv.UpdatedAt = now
		inv.Checksum = computeInvestigationChecksum(inv)
		if e.store != nil {
			_ = e.store.Save(inv)
		}
		return inv, fmt.Errorf("SOURCE_EXPERIMENT_FINGERPRINT_MISMATCH")
	}

	// Enforce strict managed-process & raw-log readback provenance (rejects precomputed/tampered PASS)
	if provErr := verifyExperimentProvenance(exp); provErr != nil {
		inv.Warnings = append(inv.Warnings, fmt.Sprintf("PROVENANCE_REJECTED: experiment %s failed readback/receipt verification (%v)", exp.ID, provErr))
		cand.Status = StatusInconclusive
		cand.Heuristic = true
		cand.ConfidenceLabel = "UNVERIFIED_OR_TAMPERED_EVIDENCE"
		cand.ExperimentID = exp.ID
		cand.InterventionArm = targetArm
		cand.OracleVerdict = "PROVENANCE_REJECTED"
		inv.Status = StatusInconclusive
		inv.FindingSummary = fmt.Sprintf("INCONCLUSIVE: experiment %s rejected (%v).", exp.ID, provErr)
		inv.Timeline = append(inv.Timeline, TimelineEntry{
			ID:                "ev_prov_" + shortDigest(exp.ID, hypothesisID),
			Timestamp:         now,
			Kind:              TimelineOracleOutcome,
			Summary:           fmt.Sprintf("Rejected experiment %s: %v", exp.ID, provErr),
			SourceFingerprint: inv.SourceSnapshotID,
			OperationID:       exp.ID,
			Status:            StatusInconclusive,
		})
		inv.UpdatedAt = now
		inv.Checksum = computeInvestigationChecksum(inv)
		if e.store != nil {
			_ = e.store.Save(inv)
		}
		return inv, provErr
	}

	// Record experiment reference in timeline
	inv.Timeline = append(inv.Timeline, TimelineEntry{
		ID:                "ev_exp_" + shortDigest(exp.ID, hypothesisID, targetArm),
		Timestamp:         now,
		Kind:              TimelineExperimentRef,
		Summary:           fmt.Sprintf("Linked controlled experiment %s arm=%s (oracle %s)", exp.ID, targetArm, exp.OracleDigest),
		SourceFingerprint: inv.SourceSnapshotID,
		OperationID:       exp.ID,
		Status:            exp.Status,
	})

	// Inspect actual verified trials per arm
	baselineFailed := false
	baselinePassed := false
	armPassed := map[string]bool{}
	armFailed := map[string]bool{}
	hasUnknown := false
	boundTrials := []string{}
	boundHashes := []string{}
	var lastTrialID string

	for _, tr := range exp.Trials {
		lastTrialID = tr.ID
		boundTrials = append(boundTrials, tr.ID)
		boundHashes = append(boundHashes, tr.RawSHA256)
		switch tr.Outcome {
		case experiments.UnknownOutcome, experiments.Timeout, experiments.Canceled, experiments.InvalidTrial:
			hasUnknown = true
		case experiments.TestFailed:
			if tr.Arm == "baseline" {
				baselineFailed = true
			} else {
				armFailed[tr.Arm] = true
			}
		case experiments.ValidTrial:
			if tr.Arm == "baseline" {
				baselinePassed = true
			} else {
				armPassed[tr.Arm] = true
			}
		}
	}

	passingArms := []string{}
	negativeControlFailed := false
	for arm, passed := range armPassed {
		if passed && !armFailed[arm] {
			passingArms = append(passingArms, arm)
		}
	}
	for arm, failed := range armFailed {
		if arm != targetArm && failed && !armPassed[arm] {
			negativeControlFailed = true
		}
	}

	cand.ExperimentID = exp.ID
	cand.InterventionArm = targetArm
	cand.OracleDigest = exp.OracleDigest
	cand.BoundTrialIDs = boundTrials
	cand.BoundArtifactHashes = boundHashes
	cand.NegativeControlFailed = negativeControlFailed

	targetPassed := armPassed[targetArm] && !armFailed[targetArm]
	targetFailed := armFailed[targetArm] && !armPassed[targetArm]

	switch {
	case hasUnknown || (!targetPassed && !targetFailed):
		cand.Status = StatusInconclusive
		cand.Heuristic = true
		cand.ConfidenceLabel = "ORACLE_INCONCLUSIVE_OR_UNKNOWN"
		cand.OracleVerdict = "INCONCLUSIVE"
	case baselinePassed:
		cand.Status = StatusInconclusive
		cand.Heuristic = true
		cand.ConfidenceLabel = "BASELINE_DID_NOT_REPRODUCE"
		cand.OracleVerdict = "INCONCLUSIVE"
	case baselineFailed && targetPassed && len(passingArms) > 1:
		// Multiple distinct interventions resolved the failure equivalently: do NOT claim sole unique cause!
		cand.Status = StatusSupportedCause
		cand.Heuristic = true
		cand.ConfidenceLabel = "AMBIGUOUS_MULTIPLE_PASSING_INTERVENTIONS"
		cand.OracleVerdict = "NON_UNIQUE_EFFECT"
		inv.Warnings = append(inv.Warnings, fmt.Sprintf("NON_UNIQUE_CAUSE: %d distinct arms passed oracle (%v); cannot claim sole unique cause", len(passingArms), passingArms))
	case baselineFailed && targetPassed && exp.Decision.Outcome == experiments.Better && exp.Decision.Winner == targetArm:
		// Controlled intervention on targetArm uniquely resolved the exact observed failure under pinned Common Oracle!
		cand.Status = StatusVerifiedCausalEffect
		cand.Heuristic = false
		cand.ConfidenceLabel = "INTERVENTION_VERIFIED_BY_COMMON_ORACLE"
		cand.OracleVerdict = "VERIFIED_CAUSAL_EFFECT"
		cand.Rationale += fmt.Sprintf(" | Verified by controlled experiment %s (arm=%s, negControlFailed=%v): baseline TEST_FAILED, intervention VALID_TRIAL (decision=%s, winner=%s, trials=%d).", exp.ID, targetArm, negativeControlFailed, exp.Decision.Outcome, exp.Decision.Winner, len(boundTrials))
	case baselineFailed && targetFailed:
		// Controlled intervention on targetArm did NOT resolve the failure -> REFUTED!
		cand.Status = StatusRefuted
		cand.Heuristic = false
		cand.ConfidenceLabel = "REFUTED_BY_COMMON_ORACLE"
		cand.OracleVerdict = "REFUTED"
		cand.Rationale += fmt.Sprintf(" | Refuted by controlled experiment %s (arm=%s): intervention on %s left Common Oracle failing (TEST_FAILED).", exp.ID, targetArm, cand.SymbolName)
	default:
		cand.Status = StatusInconclusive
		cand.Heuristic = true
		cand.ConfidenceLabel = "AMBIGUOUS_ORACLE_RESULT"
		cand.OracleVerdict = "INCONCLUSIVE"
	}

	inv.Timeline = append(inv.Timeline, TimelineEntry{
		ID:                "ev_oracle_" + shortDigest(exp.ID, targetArm, cand.OracleVerdict),
		Timestamp:         now,
		Kind:              TimelineOracleOutcome,
		Summary:           fmt.Sprintf("Common Oracle verdict for %s (arm=%s): %s (decision=%s)", cand.SymbolName, targetArm, cand.OracleVerdict, exp.Decision.Outcome),
		SourceFingerprint: inv.SourceSnapshotID,
		OperationID:       exp.ID,
		TrialID:           lastTrialID,
		Status:            cand.Status,
	})

	// Recompute overall investigation status from all candidates
	inv.Status = recomputeOverallStatus(inv.Candidates)
	inv.FindingSummary = fmt.Sprintf("%s: hypothesis %s (%s, arm=%s) evaluated via experiment %s -> %s.", inv.Status, cand.ID, cand.SymbolName, targetArm, exp.ID, cand.Status)
	inv.Timeline = append(inv.Timeline, TimelineEntry{
		ID:                "ev_final_" + shortDigest(inv.ID, exp.ID, targetArm, inv.Status),
		Timestamp:         now,
		Kind:              TimelineVerifiedFinding,
		Summary:           inv.FindingSummary,
		SourceFingerprint: inv.SourceSnapshotID,
		OperationID:       exp.ID,
		TrialID:           lastTrialID,
		Status:            inv.Status,
	})

	inv.UpdatedAt = now
	inv.Checksum = computeInvestigationChecksum(inv)
	if e.store != nil {
		if err := e.store.Save(inv); err != nil {
			return inv, err
		}
	}
	return inv, nil
}

func computeInvestigationChecksum(inv Investigation) string {
	copyInv := inv
	copyInv.Checksum = ""
	return capabilities.ExecutionDigest(copyInv)
}

// VerifyInvestigationIntegrity verifies that a persisted Investigation matches its SHA-256 checksum.
func VerifyInvestigationIntegrity(inv Investigation) bool {
	if inv.Checksum == "" {
		return false
	}
	return computeInvestigationChecksum(inv) == inv.Checksum
}

func statusRank(s string) int {
	switch s {
	case StatusVerifiedCausalEffect:
		return 5
	case StatusSupportedCause:
		return 4
	case StatusPossibleCause:
		return 3
	case StatusObservedFailure:
		return 2
	case StatusInconclusive:
		return 1
	case StatusRefuted:
		return 0
	default:
		return 0
	}
}

func recomputeOverallStatus(candidates []CandidateCause) string {
	if len(candidates) == 0 {
		return StatusInconclusive
	}
	allRefuted := true
	best := StatusInconclusive
	bestRank := -1
	for _, c := range candidates {
		if c.Status != StatusRefuted {
			allRefuted = false
		}
		if r := statusRank(c.Status); r > bestRank {
			bestRank = r
			best = c.Status
		}
	}
	if allRefuted {
		return StatusRefuted
	}
	return best
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
