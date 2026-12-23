package capabilities

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
)

// ToolEvidence is host-produced result provenance, never parsed from model/tool
// argument JSON. It grants no permission and does not own task transitions.
type ToolEvidence struct {
	Process               *ProcessEvidence
	Boundary              *ExecutionBoundaryEvidence
	Schedule              *ScheduleEvidence
	MemoryCandidate       *MemoryCandidateEvidence
	ExternalCall          *ExternalCallEvidence
	AuthoritativeVerdicts []AuthoritativeVerdictEvidence
	TaskID                string
	TaskState             string // "completed" | "running" | "failed" (host-verified execution state; never fabricated)
	AttemptID             string
	WorkspaceRoot         string
	Files                 map[string]string
	StateReadbackSHA256   string // Verified host state that is not a user artifact.
}

const NodeTestBoundary = "windows_lpac_node_test"
const AgentDesktopLocalProtocol = "mcp-local-agent-desktop"
const AgentDesktopCaptureBoundary = "agent_desktop_capture"
const ToolchainVersionBoundary = "windows_lpac_toolchain_version"

// Authoritative host verdict kinds (domain-agnostic; produced only by host tools/oracles).
const (
	VerdictKindVerifiedImproved   = "VERIFIED_IMPROVED"
	VerdictKindVerifiedRegressed  = "VERIFIED_REGRESSED"
	VerdictKindVerifiedEquivalent = "VERIFIED_EQUIVALENT"
	VerdictKindInconclusive       = "INCONCLUSIVE"
	VerdictKindUnverified         = "UNVERIFIED"
)

// MetricTradeoffEvidence records host-measured latency, memory (bytes/op), and allocation
// (allocs/op) comparisons for a candidate relative to a baseline, explicitly separating raw
// observed differences from statistically verified improvements.
type MetricTradeoffEvidence struct {
	Subject               string  `json:"subject"`
	BaselineLabel         string  `json:"baseline_label,omitempty"`
	LatencyBaselineNs     float64 `json:"latency_baseline_ns,omitempty"`
	LatencyCandidateNs    float64 `json:"latency_candidate_ns,omitempty"`
	ObservedSpeedupX      float64 `json:"observed_speedup_x,omitempty"`
	BytesPerOpBaseline    int64   `json:"bytes_per_op_baseline,omitempty"`
	BytesPerOpCandidate   int64   `json:"bytes_per_op_candidate,omitempty"`
	AllocsPerOpBaseline   int64   `json:"allocs_per_op_baseline,omitempty"`
	AllocsPerOpCandidate  int64   `json:"allocs_per_op_candidate,omitempty"`
	BaselineCV            float64 `json:"baseline_cv,omitempty"`
	CandidateCV           float64 `json:"candidate_cv,omitempty"`
	StatisticallyVerified bool    `json:"statistically_verified"`
}

// AuthoritativeVerdictEvidence carries a host-computed authoritative outcome that final
// user-facing reports MUST NOT contradict. It is completely domain-agnostic so AgentRuntime
// can enforce evidence-grounded reporting without hardcoding any tool or domain names.
type AuthoritativeVerdictEvidence struct {
	SubjectID           string                   `json:"subject_id,omitempty"`
	EvidenceID          string                   `json:"evidence_id,omitempty"`
	SourceKind          string                   `json:"source_kind,omitempty"`
	HostVerdictKind     string                   `json:"host_verdict_kind"`
	HostVerdictLabel    string                   `json:"host_verdict_label"`
	ProposedStatusLabel string                   `json:"proposed_status_label,omitempty"`
	StatusDiverges      bool                     `json:"status_diverges,omitempty"`
	Reason              string                   `json:"reason,omitempty"`
	Tradeoffs           []MetricTradeoffEvidence `json:"tradeoffs,omitempty"`
}

// Process lifecycle state constants (host-observed; never fabricated).
const (
	ProcessLifecycleStarted  = "STARTED"
	ProcessLifecycleRunning  = "RUNNING"
	ProcessLifecycleExited   = "EXITED"
	ProcessLifecycleVerified = "VERIFIED"
	ProcessLifecycleUnknown  = "UNKNOWN"
)

// External call evidence state constants (host-observed; never derived from model args).
const (
	ExternalProtocolSuccess = "success"
	ExternalProtocolError   = "error"
	ExternalProtocolUnknown = "unknown"

	ExternalRemoteCompleted = "completed"
	ExternalRemoteAccepted  = "accepted"
	ExternalRemotePending   = "pending"
	ExternalRemoteFailed    = "failed"
	ExternalRemoteUnknown   = "unknown"

	ExternalEffectReadOnly          = "read_only"
	ExternalEffectVerifiedCommitted = "verified_committed"
	ExternalEffectAcceptedPending   = "accepted_pending"
	ExternalEffectUnverified        = "unverified_mutation"
	ExternalEffectFailed            = "failed"
	ExternalEffectUnknown           = "unknown"
)

// ExternalCallEvidence records host-verified transport, protocol, remote lifecycle,
// and independent readback state for external RPC transports (such as MCP JSON-RPC 2.0).
// A raw RPC response digest alone NEVER proves that an external mutation committed.
type ExternalCallEvidence struct {
	Protocol         string `json:"protocol"`
	Server           string `json:"server"`
	Operation        string `json:"operation"`
	OperationID      string `json:"operation_id,omitempty"`
	RequestDigest    string `json:"request_digest,omitempty"`
	ResponseDigest   string `json:"response_digest,omitempty"`
	TransportAck     bool   `json:"transport_ack"`
	ProtocolStatus   string `json:"protocol_status"`
	RemoteState      string `json:"remote_state"`
	EffectState      string `json:"effect_state"`
	ReadOnlyTool     bool   `json:"read_only_tool,omitempty"`
	ReadbackVerified bool   `json:"readback_verified,omitempty"`
	ReadbackDigest   string `json:"readback_digest,omitempty"`
	IdentityMismatch bool   `json:"identity_mismatch,omitempty"`
}

const ToolForgeValidationBoundary = "tool_forge_validation"

// ExecutionBoundaryEvidence records host-verified OS/process containment properties
// observed at execution time. Never populated from model arguments or shell token heuristics.
type ExecutionBoundaryEvidence struct {
	Enforced                 bool   `json:"enforced"`
	Kind                     string `json:"kind,omitempty"`
	PreLaunchBlocked         bool   `json:"pre_launch_blocked,omitempty"`
	DirectArgv               bool   `json:"direct_argv,omitempty"`
	LowIntegrityToken        bool   `json:"low_integrity_token,omitempty"`
	JobObjectIsolated        bool   `json:"job_object_isolated,omitempty"`
	SanitizedEnv             bool   `json:"sanitized_env,omitempty"`
	HermeticOfflineToolchain bool   `json:"hermetic_offline_toolchain,omitempty"`
	PureGoImportClosure      bool   `json:"pure_go_import_closure,omitempty"`
	ExternalEffectsBlocked   bool   `json:"external_effects_blocked"`
	WorkspaceWritesBlocked   bool   `json:"workspace_writes_blocked,omitempty"`
}

// MemoryCandidateEvidence records host-produced candidate provenance from ProposeMemory.
type MemoryCandidateEvidence struct {
	CandidateID string `json:"candidate_id"`
	Namespace   string `json:"namespace,omitempty"`
	Kind        string `json:"kind,omitempty"`
	Status      string `json:"status,omitempty"`
}
type ProcessEvidence struct {
	TaskID         string
	PID            int    `json:"pid,omitempty"`
	LifecycleState string `json:"lifecycle_state,omitempty"` // STARTED | RUNNING | EXITED | VERIFIED | UNKNOWN
	Done, Canceled bool
	ExitCode       *int
	WorkDir        string // Host-confirmed cmd.Dir (never model-declared cwd)
	Command        string // Host-confirmed executed command string
	StdinWritten   bool   // Full pipe write only, not command success.
	PTYInputQueued bool   // Local delivery queue accepted input; command effects are not established.
}

// ScheduleEvidence records host-verified schedule persistence and readback state.
type ScheduleEvidence struct {
	ScheduleID       string `json:"schedule_id"`
	Kind             string `json:"kind"`   // "cron" | "timer"
	Action           string `json:"action"` // "create" | "edit" | "pause" | "resume" | "delete" | "run_now" | "list" | "health"
	WorkspaceRoot    string `json:"workspace_root,omitempty"`
	Expression       string `json:"expression,omitempty"`
	Timezone         string `json:"timezone,omitempty"`
	Enabled          bool   `json:"enabled"`
	Deleted          bool   `json:"deleted,omitempty"`
	NextRunUTC       string `json:"next_run_utc,omitempty"`
	StateDigest      string `json:"state_digest,omitempty"`
	ReadbackVerified bool   `json:"readback_verified"`
}
type toolEvidenceKey struct{}
type ToolEvidenceSink struct {
	mu    sync.Mutex
	value ToolEvidence
}

func WithToolEvidenceSink(ctx context.Context) (context.Context, *ToolEvidenceSink) {
	s := &ToolEvidenceSink{}
	return context.WithValue(ctx, toolEvidenceKey{}, s), s
}

func ToolEvidenceFromContext(ctx context.Context) ToolEvidence {
	if s, ok := ctx.Value(toolEvidenceKey{}).(*ToolEvidenceSink); ok {
		return s.Snapshot()
	}
	return ToolEvidence{}
}
func RecordToolEvidence(ctx context.Context, e ToolEvidence) {
	if s, ok := ctx.Value(toolEvidenceKey{}).(*ToolEvidenceSink); ok {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.value.Files == nil {
			s.value.Files = map[string]string{}
		}
		for path, hash := range e.Files {
			s.value.Files[path] = hash
		}
		if e.TaskID != "" {
			s.value.TaskID = e.TaskID
			s.value.AttemptID = e.AttemptID
		}
		if e.TaskState != "" {
			s.value.TaskState = e.TaskState
		}
		if e.WorkspaceRoot != "" {
			s.value.WorkspaceRoot = e.WorkspaceRoot
		}
		if e.StateReadbackSHA256 != "" {
			s.value.StateReadbackSHA256 = e.StateReadbackSHA256
		}
		if e.Process != nil {
			s.value.Process = cloneToolEvidence(e).Process
		}
		if e.Boundary != nil {
			s.value.Boundary = cloneToolEvidence(e).Boundary
		}
		if e.Schedule != nil {
			s.value.Schedule = cloneToolEvidence(e).Schedule
		}
		if e.MemoryCandidate != nil {
			s.value.MemoryCandidate = cloneToolEvidence(e).MemoryCandidate
		}
		if e.ExternalCall != nil {
			s.value.ExternalCall = cloneToolEvidence(e).ExternalCall
		}
		if len(e.AuthoritativeVerdicts) > 0 {
			cloned := cloneToolEvidence(e).AuthoritativeVerdicts
			s.value.AuthoritativeVerdicts = append(s.value.AuthoritativeVerdicts, cloned...)
		}
	}
}

// RecordAuthoritativeVerdict records a host-computed authoritative verdict on ctx.
func RecordAuthoritativeVerdict(ctx context.Context, v AuthoritativeVerdictEvidence) {
	RecordToolEvidence(ctx, ToolEvidence{
		AuthoritativeVerdicts: []AuthoritativeVerdictEvidence{v},
	})
}

// RecordScheduleEvidence records structured host schedule readback evidence on ctx.
func RecordScheduleEvidence(ctx context.Context, sched ScheduleEvidence) {
	cp := sched
	RecordToolEvidence(ctx, ToolEvidence{
		WorkspaceRoot: sched.WorkspaceRoot,
		Schedule:      &cp,
	})
}

func cloneToolEvidence(e ToolEvidence) ToolEvidence {
	c := e
	if e.Process != nil {
		p := *e.Process
		if p.ExitCode != nil {
			v := *p.ExitCode
			p.ExitCode = &v
		}
		c.Process = &p
	}
	if e.Boundary != nil {
		b := *e.Boundary
		c.Boundary = &b
	}
	if e.Schedule != nil {
		sc := *e.Schedule
		c.Schedule = &sc
	}
	if e.MemoryCandidate != nil {
		mc := *e.MemoryCandidate
		c.MemoryCandidate = &mc
	}
	if e.ExternalCall != nil {
		ec := *e.ExternalCall
		c.ExternalCall = &ec
	}
	if len(e.AuthoritativeVerdicts) > 0 {
		c.AuthoritativeVerdicts = make([]AuthoritativeVerdictEvidence, len(e.AuthoritativeVerdicts))
		for i, av := range e.AuthoritativeVerdicts {
			cp := av
			if len(av.Tradeoffs) > 0 {
				cp.Tradeoffs = append([]MetricTradeoffEvidence(nil), av.Tradeoffs...)
			}
			c.AuthoritativeVerdicts[i] = cp
		}
	}
	c.Files = make(map[string]string, len(e.Files))
	for p, h := range e.Files {
		c.Files[p] = h
	}
	return c
}
func (s *ToolEvidenceSink) Snapshot() ToolEvidence {
	s.mu.Lock()
	defer s.mu.Unlock()
	return cloneToolEvidence(s.value)
}

// SessionWorkspaceBucket returns the deterministic per-session isolation directory name.
func SessionWorkspaceBucket(sessionID string) string {
	trimmed := strings.TrimSpace(sessionID)
	if trimmed == "" {
		return "shared"
	}
	sum := sha256.Sum256([]byte(trimmed))
	var safe strings.Builder
	for _, r := range trimmed {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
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
	return prefix + "_" + hex.EncodeToString(sum[:6])
}

// CheckSessionWorkspaceIsolation enforces strict per-session boundaries under /.ttgide/assistant/workspace/.
// When sessionID is non-empty:
//   - sessions/<bucket>, attachments/<bucket>, and .deliveries/<bucket> are private to that session;
//   - shared/ and skills/ are explicitly shared across sessions;
//   - unshared files sitting directly in /.ttgide/assistant/workspace/ are rejected when isolated session scratch is active.
func CheckSessionWorkspaceIsolation(fullPath, sessionID, scratchDir string) error {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" || strings.TrimSpace(fullPath) == "" {
		return nil
	}
	wantBucket := SessionWorkspaceBucket(sessionID)
	slash := filepath.ToSlash(filepath.Clean(fullPath))
	lowerSlash := strings.ToLower(slash)
	const asstMarker = "/.ttgide/assistant/workspace"
	idx := strings.Index(lowerSlash, asstMarker)
	if idx < 0 {
		return nil
	}
	after := slash[idx+len(asstMarker):]
	if after != "" && !strings.HasPrefix(after, "/") {
		// e.g. /.ttgide/assistant/workspace_other — not the assistant workspace root
		return nil
	}
	after = strings.TrimPrefix(after, "/")
	isolatedSessionScratch := strings.Contains(strings.ToLower(filepath.ToSlash(scratchDir)), "/.ttgide/assistant/workspace/sessions/")
	if after == "" {
		if isolatedSessionScratch {
			return fmt.Errorf("CROSS_SESSION_ARTIFACT_ACCESS_DENIED: session %q must use its isolated session workspace or shared/", sessionID)
		}
		return nil
	}
	parts := strings.SplitN(after, "/", 3)
	topSeg := strings.ToLower(parts[0])
	switch topSeg {
	case "shared", "skills":
		return nil
	case "sessions", "attachments", ".deliveries":
		if len(parts) < 2 || strings.TrimSpace(parts[1]) == "" {
			return fmt.Errorf("CROSS_SESSION_ARTIFACT_ACCESS_DENIED: session %q cannot enumerate cross-session container %q", sessionID, parts[0])
		}
		bucket := parts[1]
		if !strings.EqualFold(bucket, wantBucket) && !strings.EqualFold(bucket, "shared") {
			return fmt.Errorf("CROSS_SESSION_ARTIFACT_ACCESS_DENIED: session %q cannot access artifact owned by another session", sessionID)
		}
		return nil
	default:
		if isolatedSessionScratch {
			return fmt.Errorf("CROSS_SESSION_ARTIFACT_ACCESS_DENIED: session %q cannot access unshared assistant root file %q", sessionID, parts[0])
		}
		return nil
	}
}

// ReadOnlyProjectBoundary carries an unforgeable host directive instructing OS-level
// child process spawners (e.g. terminal run_command) to enforce a kernel-level
// read-only boundary on ProjectRoot (Windows Low Mandatory Integrity Level S-1-16-4096)
// or fail closed BEFORE starting the child process if OS isolation is unavailable.
type ReadOnlyProjectBoundary struct {
	EnforceReadOnlyProject  bool
	ProjectRoot             string
	AllowedScratchDir       string
	AllowedOutputFile       string
	TrustedOracleFileHashes map[string]string
}

type readOnlyProjectBoundaryKey struct{}

// WithReadOnlyProjectBoundary binds a ReadOnlyProjectBoundary onto ctx using a private key.
func WithReadOnlyProjectBoundary(ctx context.Context, boundary ReadOnlyProjectBoundary) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, readOnlyProjectBoundaryKey{}, boundary)
}

// ReadOnlyProjectBoundaryFromContext retrieves the active ReadOnlyProjectBoundary if set.
func ReadOnlyProjectBoundaryFromContext(ctx context.Context) (ReadOnlyProjectBoundary, bool) {
	if ctx == nil {
		return ReadOnlyProjectBoundary{}, false
	}
	b, ok := ctx.Value(readOnlyProjectBoundaryKey{}).(ReadOnlyProjectBoundary)
	return b, ok && b.EnforceReadOnlyProject
}

type strictExecutionBoundaryKey struct{}

// WithStrictExecutionBoundary binds a host directive requiring every command
// execution to satisfy a verified hermetic boundary or be refused BEFORE
// launching any child OS process.
func WithStrictExecutionBoundary(ctx context.Context, enforce bool) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, strictExecutionBoundaryKey{}, enforce)
}

// IsStrictExecutionBoundaryEnforced reports whether ctx explicitly enforces
// pre-launch refusal for commands lacking a verified hermetic execution boundary.
func IsStrictExecutionBoundaryEnforced(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, _ := ctx.Value(strictExecutionBoundaryKey{}).(bool)
	return v
}
