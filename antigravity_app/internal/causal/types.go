package causal

import (
	"time"
	"ttgide/internal/impact"
)

// Epistemic statuses for Causal Debugger findings and hypotheses.
// Correlation or static graph paths alone NEVER justify VERIFIED_CAUSAL_EFFECT.
const (
	StatusObservedFailure      = "OBSERVED_FAILURE"
	StatusPossibleCause        = "POSSIBLE_CAUSE"
	StatusSupportedCause       = "SUPPORTED_CAUSE"
	StatusVerifiedCausalEffect = "VERIFIED_CAUSAL_EFFECT"
	StatusRefuted              = "REFUTED"
	StatusInconclusive         = "INCONCLUSIVE"
)

// Timeline entry kinds.
const (
	TimelineSourceRevision     = "SOURCE_REVISION"
	TimelineChangeDiff         = "CHANGE_DIFF"
	TimelineDependencyEvidence = "DEPENDENCY_EVIDENCE"
	TimelineTestFailure        = "TEST_FAILURE"
	TimelineStackTrace         = "STACK_TRACE"
	TimelineHypothesis         = "HYPOTHESIS"
	TimelineExperimentRef      = "EXPERIMENT_REF"
	TimelineOracleOutcome      = "ORACLE_OUTCOME"
	TimelineVerifiedFinding    = "VERIFIED_FINDING"
)

// FailureObservation is the raw observed failure input (untrusted text).
type FailureObservation struct {
	TestName     string `json:"testName"`
	ErrorMessage string `json:"errorMessage"`
	StackTrace   string `json:"stackTrace"`
	FailedFile   string `json:"failedFile"`
	FailedLine   int    `json:"failedLine"`
	OperationID  string `json:"operationId"`
	ReceiptID    string `json:"receiptId"`
	ExitCode     *int   `json:"exitCode,omitempty"`
}

// ChangeRecord describes a source change/diff observed prior to failure.
type ChangeRecord struct {
	File        string `json:"file"`
	Symbol      string `json:"symbol,omitempty"`
	DiffSummary string `json:"diffSummary"`
	BeforeHash  string `json:"beforeHash,omitempty"`
	AfterHash   string `json:"afterHash,omitempty"`
}

// AnalysisRequest starts a causal debugging investigation on a workspace snapshot.
type AnalysisRequest struct {
	ID            string              `json:"id"`
	Observation   FailureObservation  `json:"observation"`
	Changes       []ChangeRecord      `json:"changes,omitempty"`
	DirtyDrafts   []impact.DirtyDraft `json:"dirtyDrafts,omitempty"`
	OracleCommand string              `json:"oracleCommand,omitempty"`
}

// StackFrame represents a parsed file:line reference from a stack trace.
type StackFrame struct {
	File     string `json:"file"`
	Line     int    `json:"line"`
	Function string `json:"function,omitempty"`
}

// CandidateCause is a ranked hypothesis about what caused an observed failure.
type CandidateCause struct {
	ID                string   `json:"id"`
	SymbolID          string   `json:"symbolId"`
	SymbolName        string   `json:"symbolName"`
	File              string   `json:"file"`
	Line              int      `json:"line"`
	SourceFingerprint string   `json:"sourceFingerprint"`
	Status            string   `json:"status"`
	Heuristic         bool     `json:"heuristic"`
	ConfidenceLabel   string   `json:"confidenceLabel"` // e.g., HEURISTIC_CORRELATION, INTERVENTION_VERIFIED, REFUTED_BY_ORACLE
	Rationale         string   `json:"rationale"`
	EvidenceIDs       []string `json:"evidenceIds"`
	ExperimentID          string   `json:"experimentId,omitempty"`
	InterventionArm       string   `json:"interventionArm,omitempty"`
	OracleDigest          string   `json:"oracleDigest,omitempty"`
	OracleVerdict         string   `json:"oracleVerdict,omitempty"`
	BoundTrialIDs         []string `json:"boundTrialIds,omitempty"`
	BoundArtifactHashes   []string `json:"boundArtifactHashes,omitempty"`
	NegativeControlFailed bool     `json:"negativeControlFailed,omitempty"`
}

// TimelineEntry binds a single piece of evidence to its source and operation identity.
type TimelineEntry struct {
	ID                string    `json:"id"`
	Timestamp         time.Time `json:"timestamp"`
	Kind              string    `json:"kind"`
	Summary           string    `json:"summary"`
	Detail            string    `json:"detail,omitempty"`
	SourceFingerprint string    `json:"sourceFingerprint"`
	OperationID       string    `json:"operationId,omitempty"`
	TrialID           string    `json:"trialId,omitempty"`
	Status            string    `json:"status"`
	Untrusted         bool      `json:"untrusted"`
	InjectionFlagged  bool      `json:"injectionFlagged,omitempty"`
}

// ExperimentProposal binds a hypothesis to an immutable source baseline and pinned oracle
// for user review in Experiment Lab. Never executes or mutates user source automatically.
type ExperimentProposal struct {
	ID                  string    `json:"id"`
	InvestigationID     string    `json:"investigationId"`
	HypothesisID        string    `json:"hypothesisId"`
	SourceBaseline      string    `json:"sourceBaseline"`
	DiskSnapshotID      string    `json:"diskSnapshotId"`
	PinnedOracle        string    `json:"pinnedOracle"`
	AllowedTargets      []string  `json:"allowedTargets"`
	ExpectedObservation string    `json:"expectedObservation"`
	ExecutionPolicy     string    `json:"executionPolicy"` // CONTROLLED_FIXTURE_ONLY
	Status              string    `json:"status"`          // PROPOSED_FOR_REVIEW or BLOCKED_NO_ORACLE
	CreatedAt           time.Time `json:"createdAt"`
}

// Investigation is the complete persisted record of a causal debugging session.
type Investigation struct {
	ID                 string               `json:"id"`
	Workspace          string               `json:"workspace"`
	SourceSnapshotID   string               `json:"sourceSnapshotId"`
	DiskSnapshotID     string               `json:"diskSnapshotId"`
	SnapshotMode       string               `json:"snapshotMode"`
	Status             string               `json:"status"` // Overall finding epistemic status
	FindingSummary     string               `json:"findingSummary"`
	Observation        FailureObservation   `json:"observation"`
	Changes            []ChangeRecord       `json:"changes"`
	Candidates         []CandidateCause     `json:"candidates"`
	Timeline           []TimelineEntry      `json:"timeline"`
	Proposals          []ExperimentProposal `json:"proposals"`
	UntrustedSanitized bool                 `json:"untrustedSanitized"`
	Warnings           []string             `json:"warnings"`
	Checksum           string               `json:"checksum"`
	CreatedAt          time.Time            `json:"createdAt"`
	UpdatedAt          time.Time            `json:"updatedAt"`
}
