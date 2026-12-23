package capabilities

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"time"
)

// ExecutionContract is an observation of a host decision, never a grant. The
// runtime's PreparedOperation holds its authority and executable payload privately.
type ExecutionContract struct {
	Identity           OperationExecutionMeta `json:"identity"`
	Tool               string                 `json:"tool"`
	Authority          string                 `json:"authority"`
	Effects            []EffectKind           `json:"effects"`
	Targets            []string               `json:"targets,omitempty"`
	PayloadDigest      string                 `json:"payload_digest"`
	SchemaSHA256       string                 `json:"schema_sha256,omitempty"`
	ResultSchemaSHA256 string                 `json:"result_schema_sha256,omitempty"`
	DependencySHA256   string                 `json:"dependency_sha256,omitempty"`
	RegistryRevision   uint64                 `json:"registry_revision,omitempty"`
	Preconditions      map[string]string      `json:"preconditions,omitempty"`
	ApprovalBinding    string                 `json:"approval_binding,omitempty"`
	Deadline           *time.Time             `json:"deadline,omitempty"`
}

type EffectOutcome string

const (
	OutcomeCommitted EffectOutcome = "proven_committed"
	OutcomeNoEffect  EffectOutcome = "proven_no_effect"
	OutcomeFailed    EffectOutcome = "failed"
	OutcomeUnknown   EffectOutcome = "unknown_outcome"
	OutcomeObserved  EffectOutcome = "process_observed"
)

type EvidenceKind string

const (
	EvidenceResponse  EvidenceKind = "tool_response_received"
	EvidenceHandler   EvidenceKind = "handler_success"
	EvidenceCommitted EvidenceKind = "effect_committed"
	EvidenceReadback  EvidenceKind = "artifact_readback"
	EvidenceProcess   EvidenceKind = "process_exit"
	EvidenceOracle    EvidenceKind = "deterministic_oracle"
	EvidenceGoal      EvidenceKind = "user_goal"
)

// EvidenceRecord is a serializable projection. Deserializing it does not verify
// anything; consumers requiring an oracle must use VerifyOracleRun.
type EvidenceRecord struct {
	Kind              EvidenceKind           `json:"kind"`
	VerifierID        string                 `json:"verifier_id"`
	Identity          OperationExecutionMeta `json:"identity"`
	SourceFingerprint string                 `json:"source_fingerprint,omitempty"`
	StateSHA256       string                 `json:"state_sha256,omitempty"`
	ExitCode          *int                   `json:"exit_code,omitempty"`
	WorkDir           string                 `json:"work_dir,omitempty"`
	ArtifactHashes    map[string]string      `json:"artifact_hashes,omitempty"`
}

func ExecutionDigest(value any) string {
	b, err := json.Marshal(value)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%x", sha256.Sum256(b))
}

type executionProfileKey struct{}

// WithExecutionProfile is a trusted host entry adapter. JSON origin/task fields
// never flow into this context. It grants no effects or permissions.
func WithExecutionProfile(ctx context.Context, task, origin string) context.Context {
	return context.WithValue(ctx, executionProfileKey{}, OperationExecutionMeta{TaskID: task, Origin: origin})
}
func ExecutionProfile(ctx context.Context, fallbackTask, fallbackOrigin string) OperationExecutionMeta {
	m, _ := ctx.Value(executionProfileKey{}).(OperationExecutionMeta)
	if m.TaskID == "" {
		m.TaskID = fallbackTask
	}
	if m.Origin == "" {
		m.Origin = fallbackOrigin
	}
	return m
}

// ExecutionObservation contains no arguments, prompts, paths or tool output.
// It supplements TaskContract rather than owning workflow transitions.
type ExecutionObservation struct {
	Identity      OperationExecutionMeta `json:"identity"`
	Stage         string                 `json:"stage"`
	Outcome       EffectOutcome          `json:"outcome,omitempty"`
	Authorization string                 `json:"authorization"`
	PayloadDigest string                 `json:"payload_digest"`
	Effects       []EffectKind           `json:"effects,omitempty"`
	EvidenceKinds []EvidenceKind         `json:"evidence_kinds,omitempty"`
	DurationMS    int64                  `json:"duration_ms,omitempty"`
	CancelCause   string                 `json:"cancel_cause,omitempty"`
}
