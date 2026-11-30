package experiments

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"ttgide/internal/capabilities"
)

const hostSealKeyFile = ".host_seal.key"

// loadOrCreateHostSealKey loads or generates a local 32-byte HMAC-SHA256 key inside the
// Experiment Lab state directory. Recomputing Checksum alone on a tampered experiment.json
// can never forge HostSeal without this key AND matching raw oracle trial logs.
func loadOrCreateHostSealKey(root string) ([]byte, error) {
	keyPath := filepath.Join(root, hostSealKeyFile)
	if raw, err := os.ReadFile(keyPath); err == nil {
		if decoded, dErr := hex.DecodeString(strings.TrimSpace(string(raw))); dErr == nil && len(decoded) == 32 {
			return decoded, nil
		}
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, fmt.Errorf("generate host seal key: %w", err)
	}
	if err := os.WriteFile(keyPath, []byte(hex.EncodeToString(key)), 0600); err != nil {
		return nil, fmt.Errorf("persist host seal key: %w", err)
	}
	return key, nil
}

func (m *Manager) computeHostSeal(e Experiment) string {
	if len(m.sealKey) == 0 {
		return ""
	}
	mac := hmac.New(sha256.New, m.sealKey)
	parts := []string{
		"ttg_exp_host_seal_v1",
		e.ID,
		strconv.FormatUint(e.Revision, 10),
		e.Checksum,
		e.OracleDigest,
		capabilities.ExecutionDigest(e.SkillVerification),
		capabilities.ExecutionDigest(e.Variants),
		capabilities.ExecutionDigest(e.Trials),
		capabilities.ExecutionDigest(e.MutationReceipts),
		capabilities.ExecutionDigest(e.Decision),
	}
	mac.Write([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(mac.Sum(nil))
}

// VerifyExperimentAuthenticity reads experiment.json fresh from disk and verifies:
//  1. Schema + Checksum integrity (readExperimentState).
//  2. Host HMAC-SHA256 Seal authenticity (rejecting post-execution edits even when Checksum was recomputed).
//  3. Every winning-arm ValidTrial against its actual on-disk RawLog (SHA-256 + re-parsing go test -json
//     events + verifying Tests/ExitCode match actual execution logs).
//  4. Decision consistency against the verified trial outcomes.
//  5. Pre-execution SkillVerification binding consistency (if present).
func (m *Manager) VerifyExperimentAuthenticity(id string) (Experiment, error) {
	if !idPattern.MatchString(strings.TrimSpace(id)) {
		return Experiment{}, fmt.Errorf("INVALID_EXPERIMENT_ID: %q", id)
	}
	expPath := filepath.Join(m.root, id, "experiment.json")
	e, err := readExperimentState(expPath)
	if err != nil {
		return Experiment{}, fmt.Errorf("EXPERIMENT_INTEGRITY_FAILED (%s): %w", id, err)
	}
	if e.ID != id {
		return Experiment{}, fmt.Errorf("EXPERIMENT_ID_MISMATCH: path=%q state=%q", id, e.ID)
	}
	expectedSeal := m.computeHostSeal(e)
	if e.HostSeal == "" || expectedSeal == "" || !hmac.Equal([]byte(e.HostSeal), []byte(expectedSeal)) {
		return Experiment{}, fmt.Errorf("EXPERIMENT_HOST_SEAL_INVALID: experiment %q failed host HMAC authenticity verification (checksum alone is not proof of authenticity)", id)
	}
	if e.Canceled || e.Status == "BLOCKED" {
		return Experiment{}, fmt.Errorf("EXPERIMENT_UNAVAILABLE: experiment %q status=%q canceled=%v", id, e.Status, e.Canceled)
	}

	// Re-verify every trial's raw log SHA-256 and parsed test outcomes on disk!
	passingByArm := map[string]int{}
	for _, tr := range e.Trials {
		if tr.Status != "FINISHED" {
			continue
		}
		if tr.RawLog == "" || tr.RawSHA256 == "" {
			return Experiment{}, fmt.Errorf("EXPERIMENT_TRIAL_RAW_LOG_MISSING: trial %q lacks raw log evidence", tr.ID)
		}
		actualLogHash, hErr := digestFile(tr.RawLog)
		if hErr != nil || actualLogHash != tr.RawSHA256 {
			return Experiment{}, fmt.Errorf("EXPERIMENT_TRIAL_LOG_TAMPERED: trial %q raw log SHA-256 mismatch", tr.ID)
		}
		if tr.Outcome == ValidTrial {
			if tr.Receipt.Boundary == nil || !tr.Receipt.Boundary.Enforced || !tr.Receipt.Boundary.ExternalEffectsBlocked ||
				strings.TrimSpace(tr.Receipt.Boundary.Kind) == "" || tr.Receipt.Boundary.Kind == "unconstrained_host_process" {
				return Experiment{}, fmt.Errorf("EXPERIMENT_TRIAL_BOUNDARY_NOT_HERMETIC: valid trial %q lacks enforced hermetic isolation boundary (boundary=%+v)", tr.ID, tr.Receipt.Boundary)
			}
			if tr.Receipt.ExitCode == nil || *tr.Receipt.ExitCode != 0 {
				return Experiment{}, fmt.Errorf("EXPERIMENT_TRIAL_EXIT_MISMATCH: valid trial %q has non-zero or missing exit code", tr.ID)
			}
			rawBytes, rErr := os.ReadFile(tr.RawLog)
			if rErr != nil {
				return Experiment{}, fmt.Errorf("EXPERIMENT_TRIAL_LOG_UNREADABLE: %w", rErr)
			}
			benchNames := []string{}
			for _, arg := range e.Oracle.Argv {
				if strings.HasPrefix(arg, "-bench=^") && strings.HasSuffix(arg, "$") {
					benchNames = append(benchNames, strings.TrimSuffix(strings.TrimPrefix(arg, "-bench=^"), "$"))
				}
			}
			parsedTests, _, pErr := parseRunForModule(string(rawBytes), e.Oracle.RequiredTests, e.ModuleName, benchNames)
			if pErr != nil {
				return Experiment{}, fmt.Errorf("EXPERIMENT_TRIAL_LOG_PARSE_FAILED: trial %q: %w", tr.ID, pErr)
			}
			for _, reqTest := range e.Oracle.RequiredTests {
				if parsedTests[reqTest] != "PASS" || !strings.EqualFold(tr.Tests[reqTest], "PASS") {
					return Experiment{}, fmt.Errorf("EXPERIMENT_TRIAL_TEST_MISMATCH: trial %q test %q log=%q state=%q", tr.ID, reqTest, parsedTests[reqTest], tr.Tests[reqTest])
				}
			}
			passingByArm[tr.Arm]++
		}
	}

	// Verify decision winner actually has passing trials meeting required repetitions!
	if e.Decision.Winner != "" && (e.Decision.Outcome == Better || e.Decision.Outcome == Equivalent) {
		reqReps := e.Oracle.Repetitions
		if reqReps <= 0 {
			reqReps = 1
		}
		if passingByArm[e.Decision.Winner] < reqReps {
			return Experiment{}, fmt.Errorf("EXPERIMENT_DECISION_MISMATCH: declared winner %q has only %d/%d log-verified passing trials", e.Decision.Winner, passingByArm[e.Decision.Winner], reqReps)
		}
	}

	// Verify pre-execution SkillVerification binding when present
	if e.SkillVerification != nil {
		b := e.SkillVerification
		if strings.TrimSpace(b.SkillName) == "" || b.SkillVersion <= 0 || strings.TrimSpace(b.ContentSHA256) == "" || strings.TrimSpace(b.WorkspaceRoot) == "" || strings.TrimSpace(b.TaskID) == "" || strings.TrimSpace(b.ExecutionBoundary) == "" {
			return Experiment{}, fmt.Errorf("EXPERIMENT_SKILL_BINDING_INCOMPLETE: experiment %q has incomplete pre-execution skill binding", id)
		}
		if strings.TrimSpace(b.OracleIdentity) != "" && b.OracleIdentity != e.OracleDigest {
			return Experiment{}, fmt.Errorf("EXPERIMENT_ORACLE_BINDING_MISMATCH: binding=%q actual=%q", b.OracleIdentity, e.OracleDigest)
		}
		if b.ExecutionMode == RealSkillExecutionMode {
			if strings.TrimSpace(b.RuntimeModel) == "" || strings.TrimSpace(b.RuntimeSessionID) == "" || len(b.RuntimeReceiptRefs) == 0 {
				return Experiment{}, fmt.Errorf("EXPERIMENT_REAL_SKILL_RUNTIME_EVIDENCE_MISSING: experiment %q claims %s without runtime_model, runtime_session_id, and runtime_receipt_refs", id, RealSkillExecutionMode)
			}
		}
	}

	return e, nil
}

// RunSkillVerification executes a genuine, end-to-end controlled skill verification inside
// TTG's existing Experiment Lab without any post-execution editing of experiment.json:
//  1. Pre-binds SkillName, SkillVersion, ContentSHA256 (verified live from SkillFilePath on disk),
//     WorkspaceRoot, WorkspaceGeneration, TaskID, ExecutionBoundary, and OracleIdentity BEFORE execution.
//  2. Creates isolated git worktrees via CreateExperiment + PrepareVariants.
//  3. Loads the actual SKILL.md bytes, invokes applyWithSkill (real AgentRuntime execution or
//     explicitly-labeled SCRIPTED_FIXTURE unit test callback) on isolated arm "A", validates
//     mode-specific runtime evidence, and applies any generated change through canonical ApplyChanges.
//  4. Runs real Common Oracle trials (`go test -json`) across baseline and arm "A" for all repetitions.
//  5. Computes the final Decision strictly from actual trial outcomes via CompareExperiment and seals with HostSeal.
func (m *Manager) RunSkillVerification(
	ctx context.Context,
	fixtureKind string,
	binding SkillExecutionBinding,
	applyWithSkill func(ctx context.Context, armRoot, loadedSkillContent string) (SkillCandidateResult, error),
) (Experiment, error) {
	if applyWithSkill == nil {
		return Experiment{}, fmt.Errorf("SKILL_EXECUTOR_REQUIRED")
	}
	binding.SkillName = strings.TrimSpace(binding.SkillName)
	binding.ContentSHA256 = strings.TrimSpace(binding.ContentSHA256)
	binding.WorkspaceRoot = filepath.Clean(strings.TrimSpace(binding.WorkspaceRoot))
	binding.TaskID = strings.TrimSpace(binding.TaskID)
	binding.ExecutionBoundary = strings.TrimSpace(binding.ExecutionBoundary)
	binding.SkillFilePath = strings.TrimSpace(binding.SkillFilePath)
	if binding.SkillName == "" || binding.SkillVersion <= 0 || binding.ContentSHA256 == "" || binding.WorkspaceRoot == "" || binding.TaskID == "" || binding.ExecutionBoundary == "" || binding.SkillFilePath == "" {
		return Experiment{}, fmt.Errorf("INVALID_SKILL_BINDING: skill_name, skill_version, content_sha256, workspace_root, task_id, execution_boundary, and skill_file_path are required before execution")
	}

	// Read and hash the actual SKILL.md from disk BEFORE creating the experiment.
	rawSkillBytes, err := os.ReadFile(binding.SkillFilePath)
	if err != nil {
		return Experiment{}, fmt.Errorf("SKILL_SOURCE_UNREADABLE: %w", err)
	}
	sum := sha256.Sum256(rawSkillBytes)
	actualDiskHash := hex.EncodeToString(sum[:])
	if actualDiskHash != binding.ContentSHA256 {
		return Experiment{}, fmt.Errorf("SKILL_BINDING_HASH_MISMATCH: expected=%s actual=%s", binding.ContentSHA256, actualDiskHash)
	}

	hyp := fmt.Sprintf("Real Common Oracle verification for skill:%s:v%d:%s (task=%s gen=%d)",
		binding.SkillName, binding.SkillVersion, binding.ContentSHA256, binding.TaskID, binding.WorkspaceGeneration)
	exp, err := m.CreateExperiment(ctx, fixtureKind, hyp)
	if err != nil {
		return Experiment{}, err
	}

	// Bind SkillVerification + OracleIdentity BEFORE PrepareVariants or any execution.
	binding.OracleIdentity = exp.OracleDigest
	m.mu.Lock()
	if cur := m.experiments[exp.ID]; cur != nil {
		bCopy := binding
		cur.SkillVerification = &bCopy
		if pErr := m.persistLocked(cur); pErr != nil {
			m.mu.Unlock()
			return Experiment{}, pErr
		}
	}
	m.mu.Unlock()

	exp, err = m.PrepareVariants(ctx, exp.ID)
	if err != nil {
		return exp, err
	}

	var armARoot string
	m.mu.Lock()
	if cur := m.experiments[exp.ID]; cur != nil {
		idxA := armIndex(cur, "A")
		if idxA < 0 {
			m.mu.Unlock()
			return exp, fmt.Errorf("variant arm A missing")
		}
		armARoot = cur.Variants[idxA].Root
	}
	m.mu.Unlock()

	// Execute skill-guided candidate generation on isolated arm "A" using the actual loaded SKILL.md!
	res, err := applyWithSkill(ctx, armARoot, string(rawSkillBytes))
	if err != nil {
		return exp, fmt.Errorf("skill-guided candidate generation failed: %w", err)
	}
	mode := strings.TrimSpace(res.ExecutionMode)
	if mode != RealSkillExecutionMode && mode != ScriptedFixtureMode {
		return exp, fmt.Errorf("INVALID_SKILL_EXECUTION_MODE: %q (must be %s or %s)", res.ExecutionMode, RealSkillExecutionMode, ScriptedFixtureMode)
	}
	if mode == RealSkillExecutionMode {
		if strings.TrimSpace(res.RuntimeModel) == "" || strings.TrimSpace(res.RuntimeSessionID) == "" || len(res.RuntimeReceiptRefs) == 0 {
			return exp, fmt.Errorf("MISSING_REAL_SKILL_RUNTIME_EVIDENCE: %s requires runtime_model, runtime_session_id, and host runtime_receipt_refs", RealSkillExecutionMode)
		}
	}

	// Record verified execution mode and runtime evidence BEFORE applying changes or running trials.
	m.mu.Lock()
	if cur := m.experiments[exp.ID]; cur != nil {
		idxA := armIndex(cur, "A")
		if idxA < 0 {
			m.mu.Unlock()
			return exp, fmt.Errorf("variant arm A missing")
		}
		cur.Variants[idxA].CandidateMode = mode
		if cur.SkillVerification != nil {
			cur.SkillVerification.ExecutionMode = mode
			cur.SkillVerification.RuntimeModel = strings.TrimSpace(res.RuntimeModel)
			cur.SkillVerification.RuntimeSessionID = strings.TrimSpace(res.RuntimeSessionID)
			cur.SkillVerification.RuntimeReceiptRefs = append([]string(nil), res.RuntimeReceiptRefs...)
		}
		if pErr := m.persistLocked(cur); pErr != nil {
			m.mu.Unlock()
			return exp, pErr
		}
	}
	m.mu.Unlock()

	// Apply generated source change via canonical ApplyChanges when the executor produced content.
	// If the executor legitimately declined to modify the target file (e.g. empty/unrelated/contradictory skill),
	// arm "A" stays at baseline and naturally fails the real Common Oracle trials.
	if strings.TrimSpace(res.TargetFile) != "" && res.NewContent != "" {
		exp, err = m.ApplyChanges(ctx, exp.ID, "A", res.TargetFile, res.NewContent)
		if err != nil {
			return exp, fmt.Errorf("apply skill-guided changes to arm A: %w", err)
		}
		// Stamp host-measured skill provenance metadata directly onto the real ExecutionReceipt produced by ApplyChanges.
		m.mu.Lock()
		if cur := m.experiments[exp.ID]; cur != nil && len(cur.MutationReceipts) > 0 {
			lastIdx := len(cur.MutationReceipts) - 1
			if cur.MutationReceipts[lastIdx].Metadata == nil {
				cur.MutationReceipts[lastIdx].Metadata = map[string]string{}
			}
			cur.MutationReceipts[lastIdx].Metadata["skill_name"] = binding.SkillName
			cur.MutationReceipts[lastIdx].Metadata["skill_version"] = strconv.Itoa(binding.SkillVersion)
			cur.MutationReceipts[lastIdx].Metadata["skill_sha256"] = actualDiskHash
			cur.MutationReceipts[lastIdx].Metadata["workspace_root"] = binding.WorkspaceRoot
			cur.MutationReceipts[lastIdx].Metadata["workspace_generation"] = strconv.FormatUint(binding.WorkspaceGeneration, 10)
			cur.MutationReceipts[lastIdx].Metadata["task_id"] = binding.TaskID
			cur.MutationReceipts[lastIdx].Metadata["execution_boundary"] = binding.ExecutionBoundary
			cur.MutationReceipts[lastIdx].Metadata["execution_mode"] = mode
			cur.MutationReceipts[lastIdx].Metadata["runtime_model"] = strings.TrimSpace(res.RuntimeModel)
			cur.MutationReceipts[lastIdx].Metadata["runtime_session_id"] = strings.TrimSpace(res.RuntimeSessionID)
			if pErr := m.persistLocked(cur); pErr != nil {
				m.mu.Unlock()
				return exp, pErr
			}
		}
		m.mu.Unlock()
	}

	// Execute real Common Oracle trials across baseline and arm "A" (and arm "B" baseline control) for all repetitions.
	for rep := 1; rep <= exp.Oracle.Repetitions; rep++ {
		for _, arm := range []string{"baseline", "A", "B"} {
			tr, tErr := m.RunTrial(ctx, exp.ID, arm, rep)
			if tErr != nil {
				return m.snapshotError(exp.ID, tErr)
			}
			if tr.Outcome == Canceled || tr.Outcome == Timeout || tr.Outcome == UnknownOutcome {
				return m.GetExperiment(exp.ID)
			}
		}
	}

	// Compute real Decision strictly from actual executed Common Oracle trials (never edited post-hoc).
	return m.CompareExperiment(ctx, exp.ID)
}

// VerifyCandidateCompile runs a hermetic, read-only `go build -mod=readonly .` inside an isolated
// candidate worktree through the canonical Experiment Lab managed process boundary (never raw os/exec),
// strictly enforcing OS Low-MIC isolation, Job Object containment, sanitized env, and pure-stdlib AST closure.
func (m *Manager) VerifyCandidateCompile(ctx context.Context, armRoot string) (ProcessReceipt, string, error) {
	if strings.TrimSpace(armRoot) == "" {
		return ProcessReceipt{}, "", fmt.Errorf("INVALID_WORKTREE_ROOT")
	}
	cCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	cCtx = capabilities.WithStrictExecutionBoundary(cCtx, true)
	cCtx = capabilities.WithReadOnlyProjectBoundary(cCtx, capabilities.ReadOnlyProjectBoundary{
		EnforceReadOnlyProject: true,
		ProjectRoot:            armRoot,
	})
	argv := []string{m.goPath, "build", "-mod=readonly", "."}
	rc, out, err := managed(cCtx, armRoot, armRoot, argv, m.env, 128<<10)
	if err != nil {
		return rc, out, err
	}
	if rc.Boundary == nil || !rc.Boundary.Enforced || !rc.Boundary.ExternalEffectsBlocked ||
		strings.TrimSpace(rc.Boundary.Kind) == "" || rc.Boundary.Kind == "unconstrained_host_process" {
		return rc, out, fmt.Errorf("EXECUTION_BOUNDARY_NOT_HERMETIC: compile check lacked verified hermetic isolation (boundary=%+v)", rc.Boundary)
	}
	return rc, out, nil
}
