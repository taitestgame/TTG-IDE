package experiments

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"ttgide/internal/agent"
	"ttgide/internal/capabilities"
)

// WorkspaceOracleBinding binds a host-owned, hidden independent evaluation oracle
// to a real workspace repository for controlled experiments. HarnessSource and DataJSON
// are NEVER serialized into tool outputs or injected into the model context.
type WorkspaceOracleBinding struct {
	OracleID                string   `json:"oracle_id"`
	TargetFiles             []string `json:"target_files"`
	HarnessSource           string   `json:"-"`
	DataJSON                string   `json:"-"`
	RequiredTests           []string `json:"required_tests"`
	BenchmarkName           string   `json:"benchmark_name,omitempty"`
	BenchTime               string   `json:"bench_time,omitempty"`
	Repetitions             int      `json:"repetitions,omitempty"`
	ImprovementThreshold    float64  `json:"improvement_threshold,omitempty"`
	EquivalenceTolerance    float64  `json:"equivalence_tolerance,omitempty"`
	MaxCoefficientVariation float64  `json:"max_cv,omitempty"`
	TimeoutSeconds          int      `json:"timeout_seconds,omitempty"`
}

var goModModuleRe = regexp.MustCompile(`(?m)^\s*module\s+([^\s]+)\s*$`)

// ExperimentStatePath returns the exact host filesystem path to the sealed experiment.json
// artifact for id inside this Manager's storage root.
func (m *Manager) ExperimentStatePath(id string) string {
	if m == nil || strings.TrimSpace(id) == "" {
		return ""
	}
	return filepath.Join(m.root, strings.TrimSpace(id), "experiment.json")
}

// CreateWorkspaceExperiment snapshots declared target files + go.mod from a real workspace
// repository into an isolated Experiment Lab baseline repository and binds a host-owned,
// hidden Common Oracle. The caller's live workspace is NEVER mutated.
func (m *Manager) CreateWorkspaceExperiment(ctx context.Context, workspaceRoot, hypothesis string, binding WorkspaceOracleBinding) (Experiment, error) {
	wsAbs, err := filepath.Abs(strings.TrimSpace(workspaceRoot))
	if err != nil || strings.TrimSpace(workspaceRoot) == "" {
		return Experiment{}, fmt.Errorf("invalid workspace root")
	}
	if len(strings.TrimSpace(hypothesis)) == 0 || len(hypothesis) > 4096 {
		return Experiment{}, fmt.Errorf("bounded hypothesis required")
	}
	if len(binding.TargetFiles) == 0 {
		return Experiment{}, fmt.Errorf("at least one declared target file is required")
	}
	if strings.TrimSpace(binding.HarnessSource) == "" || len(binding.RequiredTests) == 0 {
		return Experiment{}, fmt.Errorf("independent oracle harness and required tests are mandatory")
	}
	goModPath := filepath.Join(wsAbs, "go.mod")
	goModBytes, err := os.ReadFile(goModPath)
	if err != nil {
		return Experiment{}, fmt.Errorf("read workspace go.mod: %w", err)
	}
	modMatch := goModModuleRe.FindSubmatch(goModBytes)
	if len(modMatch) < 2 {
		return Experiment{}, fmt.Errorf("unable to parse module name from workspace go.mod")
	}
	parsedModule := strings.TrimSpace(string(modMatch[1]))

	targets := make([]string, 0, len(binding.TargetFiles))
	inputs := map[string]string{
		"go.mod": string(goModBytes),
	}
	for _, rawTarget := range binding.TargetFiles {
		clean := filepath.ToSlash(filepath.Clean(strings.TrimSpace(rawTarget)))
		if clean == "" || !filepath.IsLocal(clean) || strings.Contains(clean, "/") || strings.HasSuffix(strings.ToLower(clean), "_test.go") || clean == harnessName || clean == dataName || clean == resultName {
			return Experiment{}, fmt.Errorf("invalid or oracle/test target file %q", rawTarget)
		}
		full := filepath.Join(wsAbs, filepath.FromSlash(clean))
		info, statErr := os.Lstat(full)
		if statErr != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			return Experiment{}, fmt.Errorf("target file %q missing or irregular", clean)
		}
		body, readErr := os.ReadFile(full)
		if readErr != nil {
			return Experiment{}, fmt.Errorf("read target file %q: %w", clean, readErr)
		}
		targets = append(targets, clean)
		inputs[clean] = string(body)
	}

	id := nonce("exp_")
	dir := filepath.Join(m.root, id)
	repo := filepath.Join(dir, "repository")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return Experiment{}, err
	}
	if err := os.Mkdir(repo, 0700); err != nil {
		return Experiment{}, err
	}
	for name, body := range inputs {
		if err := os.WriteFile(filepath.Join(repo, name), []byte(body), 0600); err != nil {
			return Experiment{}, err
		}
	}

	git, err := exec.LookPath("git")
	if err != nil {
		return Experiment{}, err
	}
	gitEnv := map[string]string{}
	for k, v := range m.env {
		gitEnv[k] = v
	}
	gitEnv["GIT_CONFIG_NOSYSTEM"] = "1"
	gitEnv["GIT_CONFIG_GLOBAL"] = os.DevNull
	gitEnv["GIT_TERMINAL_PROMPT"] = "0"
	addArgs := append([]string{"add", "--", "go.mod"}, targets...)
	for _, args := range [][]string{
		{"init"},
		addArgs,
		{"-c", "user.name=TTG Research", "-c", "user.email=research@invalid", "-c", "commit.gpgsign=false", "-c", "core.hooksPath=" + dir, "commit", "--no-verify", "-m", "workspace research baseline"},
	} {
		r, _, e := managed(ctx, dir, repo, append([]string{git}, args...), gitEnv, 64<<10)
		if e != nil || r.ExitCode == nil || *r.ExitCode != 0 {
			return Experiment{}, fmt.Errorf("workspace experiment git init failed: %v", e)
		}
	}
	r, headOut, err := managed(ctx, dir, repo, []string{git, "rev-parse", "HEAD"}, gitEnv, 64<<10)
	if err != nil || r.ExitCode == nil || *r.ExitCode != 0 {
		return Experiment{}, fmt.Errorf("workspace experiment commit unavailable")
	}
	base, err := agent.PinReviewedBaseline(ctx, repo, strings.TrimSpace(headOut))
	if err != nil {
		return Experiment{}, err
	}
	parentSource, err := sourceManifest(repo, targets...)
	if err != nil {
		return Experiment{}, err
	}

	oracleDir := filepath.Join(dir, "oracle")
	if err := os.Mkdir(oracleDir, 0700); err != nil {
		return Experiment{}, err
	}
	dataJSON := strings.TrimSpace(binding.DataJSON)
	if dataJSON == "" {
		dataJSON = "{}"
	}
	if err := os.WriteFile(filepath.Join(oracleDir, harnessName), []byte(binding.HarnessSource), 0600); err != nil {
		return Experiment{}, err
	}
	if err := os.WriteFile(filepath.Join(oracleDir, dataName), []byte(dataJSON), 0600); err != nil {
		return Experiment{}, err
	}
	hHash, err := digestFile(filepath.Join(oracleDir, harnessName))
	if err != nil {
		return Experiment{}, err
	}
	dHash, err := digestFile(filepath.Join(oracleDir, dataName))
	if err != nil {
		return Experiment{}, err
	}

	reps := binding.Repetitions
	if reps <= 0 {
		if strings.TrimSpace(binding.BenchmarkName) != "" {
			reps = 3
		} else {
			reps = 1
		}
	}
	timeoutSec := binding.TimeoutSeconds
	if timeoutSec <= 0 {
		timeoutSec = 60
	}
	argv := []string{
		m.goPath, "test", "-mod=readonly", "-json", "-count=1", "-p=1", "-parallel=1",
		"-timeout=20s", "-run=^(" + strings.Join(binding.RequiredTests, "|") + ")$",
	}
	metrics := []capabilities.OracleMetric{}
	if bench := strings.TrimSpace(binding.BenchmarkName); bench != "" {
		benchTime := strings.TrimSpace(binding.BenchTime)
		if benchTime == "" {
			benchTime = "60ms"
		}
		argv = append(argv, "-bench=^"+bench+"$", "-benchtime="+benchTime, "-benchmem", "-cpu=1")
		metrics = []capabilities.OracleMetric{{Name: "ns_per_op", Unit: "ns/op", Goal: "minimize"}}
	}
	argv = append(argv, ".")

	impr := binding.ImprovementThreshold
	if impr <= 0 {
		impr = 0.15
	}
	equiv := binding.EquivalenceTolerance
	if equiv <= 0 {
		equiv = 0.05
	}
	maxCV := binding.MaxCoefficientVariation
	if maxCV <= 0 {
		maxCV = 0.35
	}
	oracleID := strings.TrimSpace(binding.OracleID)
	if oracleID == "" {
		oracleID = "ttg-workspace-autonomous-research-v1"
	}

	resultHash := sha256.Sum256([]byte(resultJSON))
	cfg := capabilities.CommonOracleConfig{
		ID:                        oracleID,
		Version:                   1,
		BaselineIdentity:          base.Fingerprint(),
		BaselineSourceFingerprint: parentSource.Fingerprint,
		Argv:                      argv,
		WorkingDirectoryPolicy:    "arm_root",
		Environment:               m.env,
		ToolchainVersion:          m.goVersion,
		ToolchainHash:             m.goHash,
		HarnessHashes:             map[string]string{harnessName: hHash, dataName: dHash},
		ArtifactHashes:            map[string]string{resultName: hex.EncodeToString(resultHash[:])},
		RequiredTests:             append([]string(nil), binding.RequiredTests...),
		ExpectedOutcomes:          []string{"exit0", "all_required_tests_pass", "artifact_readback"},
		Metrics:                   metrics,
		Repetitions:               reps,
		Budgets:                   capabilities.OracleBudgets{TimeoutSeconds: timeoutSec, MaxOutputBytes: 256 << 10, MaxTrials: reps * 3, MaxParallel: 1},
		MaxCoefficientVariation:   maxCV,
		ImprovementThreshold:      impr,
		EquivalenceTolerance:      equiv,
	}
	spec, err := capabilities.PinCommonOracle(cfg)
	if err != nil {
		return Experiment{}, err
	}
	cfg, _ = spec.CommonConfig()

	exp := &Experiment{
		Version:          1,
		ID:               id,
		Hypothesis:       hypothesis,
		Kind:             "workspace_research",
		ModuleName:       parsedModule,
		Status:           "CREATED",
		Baseline:         base.Reference(),
		ParentSource:     parentSource,
		TargetFiles:      targets,
		Oracle:           cfg,
		OracleDigest:     spec.Digest(),
		Variants:         []Variant{},
		Trials:           []Trial{},
		MutationReceipts: []agent.ExecutionReceipt{},
		Decision:         Decision{Outcome: NoDecision, Rationale: "No trials executed"},
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return Experiment{}, fmt.Errorf("experiment manager closed")
	}
	m.experiments[exp.ID] = exp
	if err = m.persistLocked(exp); err != nil {
		delete(m.experiments, exp.ID)
		return Experiment{}, err
	}
	out := clone(exp)
	m.emit(out)
	return out, nil
}
