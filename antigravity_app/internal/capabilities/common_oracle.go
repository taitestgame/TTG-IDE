package capabilities

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

type OracleMetric struct {
	Name string `json:"name"`
	Unit string `json:"unit"`
	Goal string `json:"goal"`
}
type OracleBudgets struct {
	TimeoutSeconds int   `json:"timeout_seconds"`
	MaxOutputBytes int64 `json:"max_output_bytes"`
	MaxTrials      int   `json:"max_trials"`
	MaxParallel    int   `json:"max_parallel"`
}
type CommonOracleConfig struct {
	ID                        string            `json:"id"`
	Version                   int               `json:"version"`
	BaselineIdentity          string            `json:"baseline_identity"`
	BaselineSourceFingerprint string            `json:"baseline_source_fingerprint"`
	Argv                      []string          `json:"argv"`
	WorkingDirectoryPolicy    string            `json:"working_directory_policy"`
	HarnessHashes             map[string]string `json:"harness_hashes"`
	ArtifactHashes            map[string]string `json:"artifact_hashes"`
	RequiredTests             []string          `json:"required_tests"`
	ToolchainVersion          string            `json:"toolchain_version"`
	ToolchainHash             string            `json:"toolchain_hash"`
	Environment               map[string]string `json:"environment_allowlist"`
	Budgets                   OracleBudgets     `json:"budgets"`
	ExpectedOutcomes          []string          `json:"expected_outcomes"`
	Metrics                   []OracleMetric    `json:"metrics"`
	Repetitions               int               `json:"repetitions"`
	MaxCoefficientVariation   float64           `json:"max_coefficient_variation"`
	ImprovementThreshold      float64           `json:"improvement_threshold"`
	EquivalenceTolerance      float64           `json:"equivalence_tolerance"`
}

func PinCommonOracle(config CommonOracleConfig) (*OracleSpec, error) {
	if config.ID == "" || config.Version != 1 || !validSHA256(config.BaselineIdentity) || config.WorkingDirectoryPolicy != "arm_root" || config.ToolchainVersion == "" || !validSHA256(config.ToolchainHash) || len(config.RequiredTests) == 0 || config.Repetitions < 3 || config.Budgets.MaxParallel != 1 || config.Budgets.MaxTrials < 3*config.Repetitions || config.Budgets.MaxOutputBytes <= 0 {
		return nil, fmt.Errorf("invalid common oracle identity, inventory or budgets")
	}
	count := false
	for _, arg := range config.Argv {
		if arg == "-count=1" {
			count = true
		}
	}
	if !count {
		return nil, fmt.Errorf("common oracle requires explicit test cache policy -count=1")
	}
	for key := range config.Environment {
		switch strings.ToUpper(key) {
		case "PATH", "SYSTEMROOT", "WINDIR", "TEMP", "TMP", "USERPROFILE", "HOME", "APPDATA", "LOCALAPPDATA", "GOPATH", "GOCACHE", "GOMODCACHE", "GOPROXY", "GOSUMDB", "GOWORK", "GOTOOLCHAIN", "GOENV", "GOFLAGS", "GOMAXPROCS", "CGO_ENABLED":
		default:
			return nil, fmt.Errorf("environment key outside oracle allowlist")
		}
	}
	for _, key := range []string{"GOPROXY", "GOWORK", "GOTOOLCHAIN", "GOENV"} {
		want := map[string]string{"GOPROXY": "off", "GOWORK": "off", "GOTOOLCHAIN": "local", "GOENV": "off"}[key]
		if config.Environment[key] != want {
			return nil, fmt.Errorf("non-hermetic Go environment policy")
		}
	}
	for _, hash := range config.HarnessHashes {
		if !validSHA256(hash) {
			return nil, fmt.Errorf("invalid oracle artifact hash")
		}
	}
	seen := map[string]bool{}
	for _, name := range config.RequiredTests {
		if name == "" || seen[name] {
			return nil, fmt.Errorf("invalid required test inventory")
		}
		seen[name] = true
	}
	if config.MaxCoefficientVariation <= 0 || config.ImprovementThreshold <= 0 || config.EquivalenceTolerance < 0 {
		return nil, fmt.Errorf("invalid comparison policy")
	}
	b, _ := json.Marshal(config)
	var frozen CommonOracleConfig
	_ = json.Unmarshal(b, &frozen)
	artifacts := map[string]string{}
	for k, v := range frozen.HarnessHashes {
		artifacts[k] = v
	}
	for k, v := range frozen.ArtifactHashes {
		artifacts[k] = v
	}
	p, err := PinOracle(frozen.BaselineSourceFingerprint, ExecutionDigest(frozen.HarnessHashes), frozen.Argv, time.Duration(frozen.Budgets.TimeoutSeconds)*time.Second, len(frozen.RequiredTests), artifacts)
	if err != nil {
		return nil, err
	}
	p.common = &frozen
	p.digest = ExecutionDigest(frozen)
	return p, nil
}
func (p *OracleSpec) CommonConfig() (CommonOracleConfig, bool) {
	if p == nil || p.common == nil {
		return CommonOracleConfig{}, false
	}
	b, _ := json.Marshal(p.common)
	var c CommonOracleConfig
	_ = json.Unmarshal(b, &c)
	return c, true
}

// The common oracle ID is unchanged when an actual variant source is bound.
// The host must measure/recheck that source before and after the managed run.
func (p *OracleSpec) BindSource(source string) (*OracleSpec, error) {
	if p == nil || p.common == nil || !validSHA256(source) {
		return nil, fmt.Errorf("common oracle and actual source required")
	}
	bound := *p
	bound.source = source
	return &bound, nil
}
func verifyCommonObservation(c *CommonOracleConfig, r ProcessObservation) error {
	if r.WorkingDirectoryPolicy != c.WorkingDirectoryPolicy || r.ToolchainVersion != c.ToolchainVersion || r.ToolchainHash != c.ToolchainHash || r.EnvironmentDigest != ExecutionDigest(c.Environment) {
		return fmt.Errorf("oracle toolchain/environment/cwd mismatch")
	}
	if r.OutputBytes > c.Budgets.MaxOutputBytes {
		return fmt.Errorf("oracle output budget exceeded")
	}
	if len(r.TestInventory) != len(c.RequiredTests) {
		return fmt.Errorf("required test inventory mismatch")
	}
	for _, name := range c.RequiredTests {
		if r.TestInventory[name] != "PASS" {
			return fmt.Errorf("required test did not pass")
		}
	}
	return nil
}
