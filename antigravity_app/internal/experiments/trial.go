package experiments

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"ttgide/internal/capabilities"
)

var benchmarkLine = regexp.MustCompile(`(?m)^(Benchmark[A-Za-z0-9_]+(?:-\d+)?)\s+(\d+)\s+([\d.]+) ns/op(?:\s+([\d.]+) B/op\s+([\d.]+) allocs/op)?`)

// Only go test's structured run/terminal events count; printed PASS is data.
func parseRun(raw string, required []string) (map[string]string, []BenchmarkSample, error) {
	return parseRunForModule(raw, required, moduleName, nil)
}

func parseRunForModule(raw string, required []string, expectedModule string, allowedMetrics []string) (map[string]string, []BenchmarkSample, error) {
	if strings.TrimSpace(expectedModule) == "" {
		expectedModule = moduleName
	}
	allowedBench := map[string]bool{"BenchmarkWork": true}
	for _, m := range allowedMetrics {
		if base := strings.TrimSpace(m); base != "" {
			allowedBench[base] = true
		}
	}
	isAllowedBenchTest := func(testName string) bool {
		if !strings.HasPrefix(testName, "Benchmark") {
			return false
		}
		base := testName
		if idx := strings.LastIndex(base, "-"); idx > 0 {
			if _, err := strconv.Atoi(base[idx+1:]); err == nil {
				base = base[:idx]
			}
		}
		return allowedBench[base]
	}

	tests := map[string]string{}
	started := map[string]bool{}
	wanted := map[string]bool{}
	for _, n := range required {
		wanted[n] = true
	}
	var output strings.Builder
	s := bufio.NewScanner(strings.NewReader(raw))
	s.Buffer(make([]byte, 4096), 1<<20)
	for s.Scan() {
		var e struct{ Action, Package, Test, Output string }
		if json.Unmarshal(s.Bytes(), &e) != nil {
			continue
		}
		if e.Package != expectedModule {
			continue
		}
		output.WriteString(e.Output)
		if e.Test == "" {
			continue
		}
		// go test -json also emits benchmark run/output events in Test. They
		// are measured below and must not be counted as correctness tests.
		if isAllowedBenchTest(e.Test) {
			continue
		}
		if !wanted[e.Test] {
			return tests, nil, fmt.Errorf("unexpected test inventory: %s", e.Test)
		}
		switch e.Action {
		case "run":
			if started[e.Test] {
				return tests, nil, fmt.Errorf("duplicate test execution")
			}
			started[e.Test] = true
		case "pass", "fail", "skip":
			if !started[e.Test] || tests[e.Test] != "" {
				return tests, nil, fmt.Errorf("unbound/duplicate terminal test event")
			}
			tests[e.Test] = strings.ToUpper(e.Action)
		}
	}
	if s.Err() != nil {
		return tests, nil, s.Err()
	}
	for _, n := range required {
		if tests[n] == "" {
			return tests, nil, fmt.Errorf("missing required test %s", n)
		}
	}
	samples := []BenchmarkSample{}
	for _, v := range benchmarkLine.FindAllStringSubmatch(output.String(), -1) {
		if !isAllowedBenchTest(v[1]) {
			continue
		}
		iterations, _ := strconv.ParseInt(v[2], 10, 64)
		ns, _ := strconv.ParseFloat(v[3], 64)
		bytes, _ := strconv.ParseFloat(v[4], 64)
		allocs, _ := strconv.ParseFloat(v[5], 64)
		if iterations > 0 && ns > 0 {
			samples = append(samples, BenchmarkSample{v[1], iterations, ns, bytes, allocs})
		}
	}
	return tests, samples, nil
}

func (m *Manager) RunTrial(ctx context.Context, id, arm string, repetition int) (Trial, error) {
	m.mu.Lock()
	e := m.experiments[id]
	if m.researchActive[id] != nil && ctx.Value(researchControlKey{}) != m {
		m.mu.Unlock()
		return Trial{}, fmt.Errorf("research owns candidate dispatch")
	}
	if e != nil && e.Research != nil && e.Research.Mode != ScriptedModel {
		m.mu.Unlock()
		return Trial{}, fmt.Errorf("LIVE_MODEL_EXECUTION_BLOCKED")
	}
	if m.closed || e == nil || e.Archived || e.Canceled || e.Status == "BLOCKED" || m.active[id] != nil {
		m.mu.Unlock()
		return Trial{}, fmt.Errorf("experiment unavailable or busy")
	}
	idx := armIndex(e, arm)
	if idx < 0 || repetition < 1 || repetition > e.Oracle.Repetitions {
		m.mu.Unlock()
		return Trial{}, fmt.Errorf("invalid arm/repetition")
	}
	for _, t := range e.Trials {
		if t.Arm == arm && t.Repetition == repetition {
			m.mu.Unlock()
			return t, nil
		}
	}
	if len(e.Trials) >= e.Oracle.Budgets.MaxTrials {
		m.mu.Unlock()
		return Trial{}, fmt.Errorf("trial budget exhausted")
	}
	trial := Trial{ID: nonce("trial_"), Arm: arm, Repetition: repetition, Status: "RUNNING", SourceFingerprint: e.Variants[idx].Source.Fingerprint, CommonOracle: e.OracleDigest, Tests: map[string]string{}, StartedAt: time.Now().UTC().Format(time.RFC3339Nano)}
	e.Trials = append(e.Trials, trial)
	e.Status = "RUNNING"
	if err := m.persistLocked(e); err != nil {
		m.mu.Unlock()
		return trial, err
	}
	runCtx, cancel := context.WithTimeout(ctx, time.Duration(e.Oracle.Budgets.TimeoutSeconds)*time.Second)
	m.active[id] = cancel
	m.wg.Add(1)
	snap := clone(e)
	variant := snap.Variants[idx]
	m.mu.Unlock()
	m.emit(snap)
	defer m.wg.Done()
	defer cancel()
	start := time.Now()
	raw := ""
	finish := func(outcome TrialOutcome, reason string) (Trial, error) {
		trial.Status = "FINISHED"
		trial.Outcome = outcome
		trial.Reason = reason
		trial.DurationMS = time.Since(start).Milliseconds()
		dir := filepath.Join(m.root, id, "trials")
		err := os.MkdirAll(dir, 0700)
		if err == nil {
			trial.RawLog = filepath.Join(dir, trial.ID+".log")
			err = os.WriteFile(trial.RawLog, []byte(raw), 0600)
			if err == nil {
				trial.RawSHA256, err = digestFile(trial.RawLog)
			}
		}
		m.mu.Lock()
		current := m.experiments[id]
		delete(m.active, id)
		if err != nil {
			trial.Outcome = UnknownOutcome
			trial.Reason = "evidence persistence failed"
			current.Status = "BLOCKED"
		}
		for i := range current.Trials {
			if current.Trials[i].ID == trial.ID {
				current.Trials[i] = trial
			}
		}
		if trial.Outcome == UnknownOutcome {
			current.Status = "BLOCKED"
		} else if !current.Canceled && current.Status != "BLOCKED" {
			current.Status = "PREPARED"
		}
		persistErr := m.persistLocked(current)
		if persistErr != nil {
			trial.Outcome = UnknownOutcome
			trial.Evidence = nil
			trial.Reason = "RECEIPT_STATE_PERSIST_FAILED: " + persistErr.Error()
			current.Status = "BLOCKED"
			current.Error = trial.Reason
			for i := range current.Trials {
				if current.Trials[i].ID == trial.ID {
					current.Trials[i] = trial
				}
			}
		}
		out := clone(current)
		m.mu.Unlock()
		m.emit(out)
		if err != nil {
			return trial, err
		}
		return trial, persistErr
	}
	invalid := func(err error) (Trial, error) {
		if runCtx.Err() == context.DeadlineExceeded {
			return finish(Timeout, "deadline before process dispatch")
		}
		if runCtx.Err() != nil {
			return finish(Canceled, "canceled before process dispatch")
		}
		return finish(InvalidTrial, err.Error())
	}
	if variant.InvalidReason != "" {
		return invalid(fmt.Errorf("%s", variant.InvalidReason))
	}
	if snap.Research != nil && arm != "baseline" {
		if snap.Research.Mode != ScriptedModel {
			return invalid(fmt.Errorf("LIVE_MODEL_EXECUTION_BLOCKED"))
		}
		if variant.GenerationStatus != "GENERATED" {
			return invalid(fmt.Errorf("CANDIDATE_NOT_GENERATED"))
		}
		if err := validateResearchSource(variant.Root, snap.TargetFiles); err != nil {
			return invalid(err)
		}
	}
	if err := m.verifyParent(runCtx, snap); err != nil {
		return invalid(err)
	}
	b, err := m.pinBaseline(runCtx, snap)
	if err != nil {
		return invalid(err)
	}
	if _, err = b.OpenWorktree(runCtx, variant.Root); err != nil {
		return invalid(err)
	}
	source, err := sourceManifest(variant.Root, snap.TargetFiles...)
	if err != nil {
		return invalid(err)
	}
	if source.Fingerprint != variant.Source.Fingerprint {
		return invalid(fmt.Errorf("SOURCE_CHANGED_BEFORE_RUN"))
	}
	spec, err := capabilities.PinCommonOracle(snap.Oracle)
	if err != nil || spec.Digest() != snap.OracleDigest {
		return invalid(fmt.Errorf("COMMON_ORACLE_CHANGED"))
	}
	spec, err = spec.BindSource(source.Fingerprint)
	if err != nil {
		return invalid(err)
	}
	if err = m.verifyOracleFiles(snap, filepath.Join(m.root, id, "oracle")); err != nil {
		return invalid(err)
	}
	if err = m.installOracle(snap, variant.Root); err != nil {
		return invalid(err)
	}
	result := filepath.Join(variant.Root, resultName)
	if info, statErr := os.Lstat(result); statErr == nil {
		if !info.Mode().IsRegular() {
			return invalid(fmt.Errorf("irregular owned result artifact"))
		}
		if err = os.Remove(result); err != nil {
			return invalid(err)
		}
	} else if !os.IsNotExist(statErr) {
		return invalid(statErr)
	}
	// Pre-create empty owned result file so Low-MIC isolated oracle execution can write ONLY this single
	// file while variant.Root, candidate source files, oracle harness, workspace, and host keys stay Medium-MIC.
	if err = os.WriteFile(result, nil, 0600); err != nil {
		return invalid(fmt.Errorf("precreate owned result artifact: %w", err))
	}
	toolHash, err := digestFile(m.goPath)
	if err != nil || toolHash != snap.Oracle.ToolchainHash {
		return invalid(fmt.Errorf("TOOLCHAIN_CHANGED"))
	}
	isolatedCtx := capabilities.WithStrictExecutionBoundary(runCtx, true)
	isolatedCtx = capabilities.WithReadOnlyProjectBoundary(isolatedCtx, capabilities.ReadOnlyProjectBoundary{
		EnforceReadOnlyProject:  true,
		ProjectRoot:             variant.Root,
		AllowedOutputFile:       result,
		TrustedOracleFileHashes: snap.Oracle.HarnessHashes,
	})
	trial.Receipt, raw, err = managed(isolatedCtx, variant.Root, variant.Root, snap.Oracle.Argv, snap.Oracle.Environment, snap.Oracle.Budgets.MaxOutputBytes, func(taskID string) {
		m.mu.Lock()
		defer m.mu.Unlock()
		current := m.experiments[id]
		for i := range current.Trials {
			if current.Trials[i].ID == trial.ID {
				current.Trials[i].Receipt.TaskID = taskID
			}
		}
		if err := m.persistLocked(current); err != nil {
			cancel()
		}
	})
	if runCtx.Err() == context.DeadlineExceeded {
		return finish(Timeout, "host process deadline exceeded")
	}
	if runCtx.Err() != nil || trial.Receipt.Canceled {
		return finish(Canceled, "host cancellation; no result promoted")
	}
	if err != nil && (strings.Contains(err.Error(), "TERMINAL_ISOLATION_UNSUPPORTED") || strings.Contains(err.Error(), "EXECUTION_BOUNDARY_BLOCKED")) {
		m.mu.Lock()
		if cur := m.experiments[id]; cur != nil {
			cur.Status = "BLOCKED"
			cur.Error = err.Error()
		}
		m.mu.Unlock()
		return invalid(fmt.Errorf("EXPERIMENT_ISOLATION_BLOCKED: %w", err))
	}
	if trial.Receipt.TaskID == "" {
		return invalid(fmt.Errorf("managed process did not start: %v", err))
	}
	if trial.Receipt.Boundary == nil || !trial.Receipt.Boundary.Enforced || !trial.Receipt.Boundary.ExternalEffectsBlocked ||
		strings.TrimSpace(trial.Receipt.Boundary.Kind) == "" || trial.Receipt.Boundary.Kind == "unconstrained_host_process" {
		m.mu.Lock()
		if cur := m.experiments[id]; cur != nil {
			cur.Status = "BLOCKED"
			cur.Error = "EXPERIMENT_BOUNDARY_NOT_HERMETIC"
		}
		m.mu.Unlock()
		return invalid(fmt.Errorf("EXPERIMENT_BOUNDARY_NOT_HERMETIC: trial executed without verified hermetic isolation (boundary=%+v)", trial.Receipt.Boundary))
	}
	if !trial.Receipt.Done || trial.Receipt.ExitCode == nil {
		return finish(UnknownOutcome, "managed process exit unavailable; reconciliation required")
	}
	post, postErr := sourceManifest(variant.Root, snap.TargetFiles...)
	if postErr != nil || post.Fingerprint != source.Fingerprint {
		return invalid(fmt.Errorf("SOURCE_CHANGED_DURING_RUN: %v", postErr))
	}
	if err = m.verifyParent(ctx, snap); err != nil {
		return invalid(err)
	}
	if err = m.verifyOracleFiles(snap, variant.Root); err != nil {
		return invalid(err)
	}
	if err = m.verifyOracleFiles(snap, filepath.Join(m.root, id, "oracle")); err != nil {
		return invalid(err)
	}
	hashAfter, _ := digestFile(m.goPath)
	if hashAfter != toolHash {
		return invalid(fmt.Errorf("TOOLCHAIN_CHANGED_DURING_RUN"))
	}
	if trial.Receipt.Truncated {
		return invalid(fmt.Errorf("OUTPUT_BUDGET_EXCEEDED"))
	}
	benchNames := []string{}
	for _, arg := range snap.Oracle.Argv {
		if strings.HasPrefix(arg, "-bench=^") && strings.HasSuffix(arg, "$") {
			benchNames = append(benchNames, strings.TrimSuffix(strings.TrimPrefix(arg, "-bench=^"), "$"))
		}
	}
	trial.Tests, trial.Benchmarks, err = parseRunForModule(raw, snap.Oracle.RequiredTests, snap.ModuleName, benchNames)
	if err != nil {
		return invalid(err)
	}
	failed := 0
	skipped := 0
	for _, status := range trial.Tests {
		if status == "FAIL" {
			failed++
		}
		if status == "SKIP" {
			skipped++
		}
	}
	if *trial.Receipt.ExitCode != 0 || failed > 0 || skipped > 0 {
		return finish(TestFailed, "actual process/test outcome did not satisfy correctness gate")
	}
	if len(snap.Oracle.Metrics) > 0 && len(trial.Benchmarks) != 1 {
		return invalid(fmt.Errorf("required benchmark sample absent/duplicated"))
	}
	identity := capabilities.OperationExecutionMeta{RequestID: trial.ID, OperationID: trial.ID, AttemptID: trial.Receipt.TaskID}
	observation := capabilities.ProcessObservation{Identity: identity, SourceFingerprint: source.Fingerprint, OracleDigest: snap.OracleDigest, Argv: trial.Receipt.Argv, HarnessFingerprint: capabilities.ExecutionDigest(snap.Oracle.HarnessHashes), Done: trial.Receipt.Done, Canceled: trial.Receipt.Canceled, ExitCode: trial.Receipt.ExitCode, TestsRun: len(trial.Tests), TestsPassed: len(trial.Tests), ArtifactRoot: variant.Root, WorkingDirectoryPolicy: "arm_root", ToolchainVersion: m.goVersion, ToolchainHash: toolHash, EnvironmentDigest: trial.Receipt.EnvironmentDigest, TestInventory: trial.Tests, OutputBytes: trial.Receipt.OutputBytes}
	if filepath.Clean(trial.Receipt.Directory) != filepath.Clean(variant.Root) {
		return invalid(fmt.Errorf("ACTUAL_CWD_MISMATCH"))
	}
	proof, err := capabilities.VerifyOracleRun(ctx, spec, observation)
	if err != nil {
		return invalid(err)
	}
	evRec := proof.Evidence()
	if snap.SkillVerification != nil && (variant.CandidateMode == RealSkillExecutionMode || variant.CandidateMode == ScriptedFixtureMode) {
		// Host-measured skill source verification: re-hash the actual SKILL.md on disk
		// and fail closed if it changed during trial execution. Never accept caller-injected hashes.
		actualSkillHash, hErr := digestFile(snap.SkillVerification.SkillFilePath)
		if hErr != nil || actualSkillHash == "" || actualSkillHash != snap.SkillVerification.ContentSHA256 {
			return invalid(fmt.Errorf("SKILL_SOURCE_CHANGED_DURING_TRIAL: expected=%s actual=%s err=%v", snap.SkillVerification.ContentSHA256, actualSkillHash, hErr))
		}
		if evRec.ArtifactHashes == nil {
			evRec.ArtifactHashes = map[string]string{}
		}
		skillToken := fmt.Sprintf("skill:%s:v%d:%s", snap.SkillVerification.SkillName, snap.SkillVerification.SkillVersion, actualSkillHash)
		evRec.ArtifactHashes[skillToken] = actualSkillHash
	}
	trial.Evidence = append(trial.Evidence, evRec)
	return finish(ValidTrial, "actual managed exit, inventory, source, oracle and artifact verified")
}

func (m *Manager) RunAll(ctx context.Context, id string) (Experiment, error) {
	m.mu.Lock()
	if e := m.experiments[id]; e != nil && e.Research != nil {
		m.mu.Unlock()
		return Experiment{}, fmt.Errorf("use RunResearch; deterministic presets never overwrite model candidates")
	}
	if m.closed || m.experiments[id] == nil || m.batches[id] {
		m.mu.Unlock()
		return Experiment{}, fmt.Errorf("experiment unavailable or orchestration already active")
	}
	m.batches[id] = true
	m.wg.Add(1)
	m.mu.Unlock()
	defer func() { m.mu.Lock(); delete(m.batches, id); m.mu.Unlock(); m.wg.Done() }()
	e, err := m.GetExperiment(id)
	if err != nil {
		return e, err
	}
	if len(e.Variants) != 3 {
		if e, err = m.PrepareVariants(ctx, id); err != nil {
			return e, err
		}
	}
	if len(e.Trials) == 0 && e.Kind != "workspace_research" {
		if _, err = m.ApplyFixtureCandidates(ctx, id); err != nil {
			return e, err
		}
	}
	for rep := 1; rep <= e.Oracle.Repetitions; rep++ {
		for _, arm := range []string{"baseline", "A", "B"} {
			t, err := m.RunTrial(ctx, id, arm, rep)
			if err != nil {
				return m.snapshotError(id, err)
			}
			if t.Outcome == Canceled || t.Outcome == Timeout || t.Outcome == UnknownOutcome {
				return m.GetExperiment(id)
			}
		}
	}
	return m.CompareExperiment(ctx, id)
}
func (m *Manager) snapshotError(id string, err error) (Experiment, error) {
	e, _ := m.GetExperiment(id)
	return e, err
}
