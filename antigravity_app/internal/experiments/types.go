package experiments

import (
	"ttgide/internal/agent"
	"ttgide/internal/capabilities"
)

type TrialOutcome string

const (
	InvalidTrial   TrialOutcome = "INVALID_TRIAL"
	TestFailed     TrialOutcome = "TEST_FAILED"
	Canceled       TrialOutcome = "CANCELED"
	Timeout        TrialOutcome = "TIMEOUT"
	UnknownOutcome TrialOutcome = "UNKNOWN_OUTCOME"
	ValidTrial     TrialOutcome = "VALID_TRIAL"
)

type Comparison string

const (
	Better     Comparison = "BETTER"
	Worse      Comparison = "WORSE"
	Equivalent Comparison = "EQUIVALENT"
	NoDecision Comparison = "NO_DECISION"
)

// Execution verification modes distinguish real AgentRuntime skill execution from
// deterministic/scripted test fixtures so fixtures can never masquerade as real skill runs.
const (
	RealSkillExecutionMode = "REAL_SKILL_EXECUTION_VERIFIED"
	ScriptedFixtureMode    = "SCRIPTED_FIXTURE_VERIFIED"
	SkillExecutionMode     = RealSkillExecutionMode
)

// SkillCandidateResult captures the candidate source mutation and execution provenance
// produced inside an isolated Experiment Lab worktree.
type SkillCandidateResult struct {
	TargetFile         string
	NewContent         string
	ExecutionMode      string   // REAL_SKILL_EXECUTION_VERIFIED or SCRIPTED_FIXTURE_VERIFIED
	RuntimeModel       string   // Actual model ID executed by AgentRuntime (or "scripted_fixture")
	RuntimeSessionID   string   // Actual AgentRuntime session ID
	RuntimeReceiptRefs []string // Host-verified tool execution receipt refs from AgentRuntime
}

// SkillExecutionBinding binds an experiment BEFORE execution to the exact staged skill,
// version, content SHA-256, workspace root, workspace generation, task identity,
// execution boundary, Common Oracle identity, and verified runtime execution evidence.
type SkillExecutionBinding struct {
	SkillName           string   `json:"skill_name"`
	SkillVersion        int      `json:"skill_version"`
	ContentSHA256       string   `json:"content_sha256"`
	WorkspaceRoot       string   `json:"workspace_root"`
	WorkspaceGeneration uint64   `json:"workspace_generation"`
	TaskID              string   `json:"task_id"`
	ExecutionBoundary   string   `json:"execution_boundary"`
	OracleIdentity      string   `json:"oracle_identity,omitempty"`
	SkillFilePath       string   `json:"skill_file_path"`
	ExecutionMode       string   `json:"execution_mode,omitempty"`
	RuntimeModel        string   `json:"runtime_model,omitempty"`
	RuntimeSessionID    string   `json:"runtime_session_id,omitempty"`
	RuntimeReceiptRefs  []string `json:"runtime_receipt_refs,omitempty"`
}

type FileHash struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}
type Manifest struct {
	Files       []FileHash `json:"files"`
	Fingerprint string     `json:"fingerprint"`
}
type Variant struct {
	Lineage          string   `json:"lineage,omitempty"`
	Revision         int      `json:"revision,omitempty"`
	GenerationStatus string   `json:"generation_status,omitempty"`
	ID               string   `json:"id"`
	Name             string   `json:"name"`
	Root             string   `json:"root"`
	CandidateMode    string   `json:"candidate_mode"`
	Initial          Manifest `json:"initial_source"`
	Source           Manifest `json:"source"`
	Diff             string   `json:"diff"`
	Prepared         bool     `json:"prepared"`
	Changed          bool     `json:"changed"`
	InvalidReason    string   `json:"invalid_reason,omitempty"`
}
type ProcessReceipt struct {
	TaskID            string                                  `json:"task_id"`
	Argv              []string                                `json:"argv"`
	Directory         string                                  `json:"directory"`
	EnvironmentDigest string                                  `json:"environment_digest"`
	Done              bool                                    `json:"done"`
	Canceled          bool                                    `json:"canceled"`
	ExitCode          *int                                    `json:"exit_code,omitempty"`
	OutputBytes       int64                                   `json:"output_bytes"`
	Truncated         bool                                    `json:"truncated"`
	Error             string                                  `json:"error,omitempty"`
	Boundary          *capabilities.ExecutionBoundaryEvidence `json:"boundary,omitempty"`
}
type BenchmarkSample struct {
	Name        string  `json:"name"`
	Iterations  int64   `json:"iterations"`
	NsPerOp     float64 `json:"ns_per_op"`
	BytesPerOp  float64 `json:"bytes_per_op,omitempty"`
	AllocsPerOp float64 `json:"allocs_per_op,omitempty"`
}
type Trial struct {
	ID                string                        `json:"id"`
	Arm               string                        `json:"arm"`
	Repetition        int                           `json:"repetition"`
	Status            string                        `json:"status"`
	Outcome           TrialOutcome                  `json:"outcome"`
	SourceFingerprint string                        `json:"source_fingerprint"`
	CommonOracle      string                        `json:"common_oracle"`
	Receipt           ProcessReceipt                `json:"receipt"`
	Tests             map[string]string             `json:"tests"`
	Benchmarks        []BenchmarkSample             `json:"benchmarks"`
	Evidence          []capabilities.EvidenceRecord `json:"evidence"`
	RawLog            string                        `json:"raw_log"`
	RawSHA256         string                        `json:"raw_sha256"`
	DurationMS        int64                         `json:"duration_ms"`
	Reason            string                        `json:"reason"`
	StartedAt         string                        `json:"started_at"`
}
type ArmDecision struct {
	Arm                  string     `json:"arm"`
	Comparison           Comparison `json:"comparison"`
	Reason               string     `json:"reason"`
	Samples              []float64  `json:"samples,omitempty"`
	Median               float64    `json:"median,omitempty"`
	CoefficientVariation float64    `json:"coefficient_variation,omitempty"`
}
type Decision struct {
	Winner                 string        `json:"winner,omitempty"`
	Outcome                Comparison    `json:"outcome"`
	Rationale              string        `json:"rationale"`
	StatisticalLimitations string        `json:"statistical_limitations,omitempty"`
	Arms                   []ArmDecision `json:"arms"`
}
type Experiment struct {
	TargetFiles       []string                        `json:"target_files,omitempty"`
	ModuleName        string                          `json:"module_name,omitempty"`
	Research          *ResearchState                  `json:"research,omitempty"`
	SkillVerification *SkillExecutionBinding          `json:"skill_verification,omitempty"`
	Version           int                             `json:"version"`
	ID                string                          `json:"id"`
	Hypothesis        string                          `json:"hypothesis"`
	Kind              string                          `json:"kind"`
	Status            string                          `json:"status"`
	Revision          uint64                          `json:"revision"`
	Baseline          agent.BaselineReference         `json:"baseline"`
	ParentSource      Manifest                        `json:"parent_source"`
	Oracle            capabilities.CommonOracleConfig `json:"oracle"`
	OracleDigest      string                          `json:"oracle_digest"`
	Variants          []Variant                       `json:"variants"`
	Trials            []Trial                         `json:"trials"`
	MutationReceipts  []agent.ExecutionReceipt        `json:"mutation_receipts"`
	Canceled          bool                            `json:"canceled"`
	Archived          bool                            `json:"archived"`
	Reviewed          bool                            `json:"reviewed"`
	ReviewNote        string                          `json:"review_note,omitempty"`
	Decision          Decision                        `json:"decision"`
	Error             string                          `json:"error,omitempty"`
	Checksum          string                          `json:"checksum"`
	HostSeal          string                          `json:"host_seal,omitempty"`
}
