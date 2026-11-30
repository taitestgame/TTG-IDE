package capabilities

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"
)

// OracleSpec is pinned by the host, not deserialized from model output. No model
// score, legacy receipt bool or nonempty output can produce an OracleProof.
type OracleSpec struct {
	source, harness, digest string
	argv                    []string
	timeout                 time.Duration
	minTests                int
	artifacts               map[string]string
	common                  *CommonOracleConfig
}
type ProcessObservation struct {
	Identity                                                                   OperationExecutionMeta
	SourceFingerprint, OracleDigest                                            string
	Argv                                                                       []string
	HarnessFingerprint                                                         string
	Done, Canceled                                                             bool
	ExitCode                                                                   *int
	TestsRun, TestsPassed, TestsFailed, TestsSkipped                           int
	ArtifactRoot                                                               string
	WorkingDirectoryPolicy, ToolchainVersion, ToolchainHash, EnvironmentDigest string
	TestInventory                                                              map[string]string
	OutputBytes                                                                int64
}
type OracleProof struct {
	record EvidenceRecord
	oracle string
}

func validSHA256(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}
func PinOracle(source, harness string, argv []string, timeout time.Duration, minTests int, artifacts map[string]string) (*OracleSpec, error) {
	if !validSHA256(source) || !validSHA256(harness) || len(argv) == 0 || timeout <= 0 || minTests < 1 {
		return nil, fmt.Errorf("invalid pinned oracle: identity, command, deadline and positive test count required")
	}
	p := &OracleSpec{source: source, harness: harness, argv: append([]string(nil), argv...), timeout: timeout, minTests: minTests, artifacts: map[string]string{}}
	for path, hash := range artifacts {
		if filepath.IsAbs(path) || filepath.Clean(path) == ".." || strings.HasPrefix(filepath.Clean(path), ".."+string(filepath.Separator)) || !validSHA256(hash) {
			return nil, fmt.Errorf("invalid pinned artifact")
		}
		p.artifacts[path] = hash
	}
	p.digest = ExecutionDigest(struct {
		Source, Harness string
		Argv            []string
		Timeout         time.Duration
		MinimumTests    int
		Artifacts       map[string]string
	}{source, harness, p.argv, timeout, minTests, p.artifacts})
	return p, nil
}
func (p *OracleSpec) Digest() string {
	if p == nil {
		return ""
	}
	return p.digest
}
func (p *OracleProof) Evidence() EvidenceRecord {
	if p == nil {
		return EvidenceRecord{}
	}
	r := p.record
	r.ArtifactHashes = map[string]string{}
	for k, v := range p.record.ArtifactHashes {
		r.ArtifactHashes[k] = v
	}
	if r.ExitCode != nil {
		v := *r.ExitCode
		r.ExitCode = &v
	}
	return r
}
func (p *OracleProof) ValidFor(spec *OracleSpec, source, operation string) bool {
	return p != nil && spec != nil && p.oracle == spec.digest && p.record.SourceFingerprint == source && p.record.Identity.OperationID == operation && operation != ""
}

// The producer must use the existing managed-process capture and test parser.
// This checker does not run a second process or turn serialized evidence into a
// proof. Reopening persisted records requires re-verifying identity/readback.
func VerifyOracleRun(ctx context.Context, spec *OracleSpec, run ProcessObservation) (*OracleProof, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if spec == nil || spec.digest == "" || run.OracleDigest != spec.digest || run.SourceFingerprint != spec.source || run.Identity.OperationID == "" || run.Identity.AttemptID == "" {
		return nil, fmt.Errorf("stale/missing oracle, source or operation identity")
	}
	if ExecutionDigest(run.Argv) != ExecutionDigest(spec.argv) || run.HarnessFingerprint != spec.harness {
		return nil, fmt.Errorf("process command/harness differs from pinned oracle")
	}
	if spec.common != nil {
		if err := verifyCommonObservation(spec.common, run); err != nil {
			return nil, err
		}
	}
	if !run.Done || run.Canceled || run.ExitCode == nil || *run.ExitCode != 0 {
		return nil, fmt.Errorf("process exit not verified")
	}
	if run.TestsRun < spec.minTests || run.TestsPassed != run.TestsRun || run.TestsFailed != 0 || run.TestsSkipped != 0 {
		return nil, fmt.Errorf("deterministic tests did not all execute and pass")
	}
	files := map[string]string{}
	for rel, want := range spec.artifacts {
		root, err := filepath.EvalSymlinks(run.ArtifactRoot)
		if err != nil {
			return nil, err
		}
		path, err := filepath.EvalSymlinks(filepath.Join(root, rel))
		if err != nil {
			return nil, err
		}
		inside, err := filepath.Rel(root, path)
		if err != nil || inside == ".." || strings.HasPrefix(inside, ".."+string(filepath.Separator)) {
			return nil, fmt.Errorf("artifact escaped root")
		}
		got, err := FileVersion(path)
		if err != nil {
			return nil, err
		}
		if got != want {
			return nil, fmt.Errorf("artifact hash mismatch")
		}
		files[rel] = got
	}
	exit := *run.ExitCode
	return &OracleProof{oracle: spec.digest, record: EvidenceRecord{Kind: EvidenceOracle, VerifierID: "host/pinned-oracle-v1", Identity: run.Identity, SourceFingerprint: spec.source, ExitCode: &exit, ArtifactHashes: files}}, nil
}
