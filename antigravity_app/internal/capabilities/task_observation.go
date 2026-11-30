package capabilities

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"time"
)

// TaskIdentity names an existing lifecycle record. It is not an execution ID
// generator or permission token. Namespace must come from the owning host.
type TaskIdentity struct {
	Source    string `json:"source"`
	Namespace string `json:"namespace"`
	SessionID string `json:"session_id,omitempty"`
	NativeID  string `json:"native_id"`
}

func (i TaskIdentity) Key() string {
	if strings.TrimSpace(i.Source) == "" || strings.TrimSpace(i.NativeID) == "" {
		return ""
	}
	data, _ := json.Marshal([]string{"ttg-task-v1", i.Source, i.Namespace, i.SessionID, i.NativeID})
	return "task_v1_" + TaskDigest(string(data))
}

func TaskDigest(text string) string {
	const chunkSize = 16 << 10
	if len(text) <= chunkSize {
		sum := sha256.Sum256([]byte(text))
		return hex.EncodeToString(sum[:])
	}
	digest := sha256.New()
	var chunk [chunkSize]byte
	for len(text) > 0 {
		n := copy(chunk[:], text)
		_, _ = digest.Write(chunk[:n])
		text = text[n:]
	}
	return hex.EncodeToString(digest.Sum(nil))
}

// TaskLink contains immutable correlation metadata only, never mutable status.
type TaskLink struct {
	ObservationRevision                   uint64
	ObservationEpoch                      string
	Identity                              TaskIdentity
	Parent                                TaskIdentity
	CorrelationID, OperationID, AttemptID string
	WorkerID, ResultRef                   string
	CreatedAt                             time.Time
}
type taskParentKey struct{}
type taskExecutionKey struct{}
type taskNamespaceKey struct{}
type taskCorrelationKey struct{}

func WithTaskCorrelation(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, taskCorrelationKey{}, id)
}
func TaskCorrelation(ctx context.Context, fallback string) string {
	if ctx != nil {
		if id, ok := ctx.Value(taskCorrelationKey{}).(string); ok && id != "" {
			return id
		}
	}
	return fallback
}

func WithTaskNamespace(ctx context.Context, namespace string) context.Context {
	return context.WithValue(ctx, taskNamespaceKey{}, namespace)
}
func TaskNamespace(ctx context.Context, fallback string) string {
	if ctx != nil {
		if s, ok := ctx.Value(taskNamespaceKey{}).(string); ok {
			return s
		}
	}
	return fallback
}
func WithTaskParent(ctx context.Context, parent TaskIdentity) context.Context {
	return context.WithValue(ctx, taskParentKey{}, parent)
}
func TaskParent(ctx context.Context) TaskIdentity {
	if ctx != nil {
		if p, ok := ctx.Value(taskParentKey{}).(TaskIdentity); ok {
			return p
		}
	}
	return TaskIdentity{}
}
func WithTaskExecution(ctx context.Context, link TaskLink) context.Context {
	return context.WithValue(ctx, taskExecutionKey{}, link)
}
func TaskExecution(ctx context.Context) (TaskLink, bool) {
	if ctx != nil {
		l, ok := ctx.Value(taskExecutionKey{}).(TaskLink)
		return l, ok && l.Identity.Key() != ""
	}
	return TaskLink{}, false
}
func ClearTaskExecution(ctx context.Context) context.Context {
	return context.WithValue(ctx, taskExecutionKey{}, TaskLink{})
}

type TaskReceipt struct {
	Evidence []EvidenceRecord `json:"evidence,omitempty"`
	ID       string           `json:"id"`
	Tool     string           `json:"tool,omitempty"`
	Outcome  string           `json:"outcome"`
	Verified bool             `json:"verified"`
}

// TaskEvent is an idempotent observation envelope. Repeated delivery of the same
// event has the same ID. This does not promise exactly-once delivery/execution.
type TaskEvent struct {
	Revision    uint64 `json:"revision,omitempty"`
	Epoch       string `json:"epoch,omitempty"`
	ID          string `json:"id"`
	TaskID      string `json:"task_id"`
	AttemptID   string `json:"attempt_id,omitempty"`
	Kind        string `json:"kind"`
	Status      string `json:"status"`
	Fingerprint string `json:"fingerprint"`
	Producer    string `json:"producer"`
}

// ObserveTask reads a legacy snapshot. The owner still controls every mutation.
func ObserveTask(link TaskLink, worker, legacy, result string, runErr error, verified bool, receipts []TaskReceipt, artifacts ...string) TaskContractV1 {
	t := ProjectTask(worker, link.Identity.NativeID, link.Identity.SessionID, legacy, verified)
	t.Identity = &link.Identity
	t.CanonicalTaskID = link.Identity.Key()
	t.ParentTaskID = link.Parent.Key()
	t.WorkspaceID = link.Identity.Namespace
	t.CorrelationID = link.CorrelationID
	t.OperationID = link.OperationID
	t.AttemptID = link.AttemptID
	t.ParentSessionID = link.Parent.SessionID
	if worker == "subagent" {
		t.SessionID = ""
		t.ParentSessionID = link.Identity.SessionID
	}
	t.WorkerID = link.WorkerID
	t.ResultRef = link.ResultRef
	t.ObservationRevision = link.ObservationRevision
	t.Provenance = "current"
	if link.Identity.Namespace == "" || link.AttemptID == "" {
		t.Provenance = "legacy_partial"
	}
	if !link.CreatedAt.IsZero() {
		created := link.CreatedAt
		t.CreatedAt = &created
	}
	t.Result = result
	t.Receipts = append([]TaskReceipt(nil), receipts...)
	t.Artifacts = append([]string(nil), artifacts...)
	if worker == "runtime" {
		switch legacy {
		case "running":
			t.Status = "RUNNING"
		case "completed":
			t.Status = "VERIFYING"
			if verified {
				t.Status = "SUCCEEDED"
				t.Verification = "HOST_VERIFIED"
			}
		case "failed":
			t.Status = "FAILED"
		}
		if t.Status != "BLOCKED" {
			t.FailureClass = ""
		}
	}
	if worker == "cron" {
		switch legacy {
		case "running":
			t.Status = "RUNNING"
		case "returned":
			t.Status = "VERIFYING"
		case "failed":
			t.Status = "FAILED"
		case "persisted_success":
			t.Status = "VERIFYING"
			if verified {
				t.Status = "SUCCEEDED"
				t.Verification = "OWNER_PERSISTED"
			}
		}
		if t.Status != "BLOCKED" {
			t.FailureClass = ""
		}
	}
	if runErr != nil {
		t.Verification = "NOT_VERIFIED"
		switch {
		case errors.Is(runErr, context.Canceled):
			t.Status = "CANCELED"
			t.FailureClass = "cancellation"
		case errors.Is(runErr, context.DeadlineExceeded):
			t.Status = "FAILED"
			t.FailureClass = "timeout"
		case strings.Contains(runErr.Error(), "UNKNOWN_OUTCOME"):
			t.Status = "RECONCILING"
			t.FailureClass = "unknown_outcome"
		default:
			t.Status = "FAILED"
			t.FailureClass = "worker"
		}
	}
	if t.CanonicalTaskID == "" {
		t.Status = "BLOCKED"
		t.Verification = "NOT_VERIFIED"
		t.FailureClass = "invalid_identity"
		return t
	}
	kind := "progress"
	switch t.Status {
	case "SUCCEEDED", "FAILED", "CANCELED":
		kind = "completion"
	case "VERIFYING":
		kind = "worker_returned"
	case "RECONCILING":
		kind = "reconciliation"
	}
	if legacy == "stopping" {
		kind = "cancellation_requested"
	}
	// Exclude Event itself from its fingerprint. No clocks or mutable counters.
	raw, _ := json.Marshal(t)
	e := TaskEvent{TaskID: t.CanonicalTaskID, AttemptID: t.AttemptID, Kind: kind, Status: t.Status, Fingerprint: TaskDigest(string(raw)), Producer: worker}
	e.Revision = link.ObservationRevision
	e.Epoch = link.ObservationEpoch
	if e.Epoch == "" {
		e.Epoch = TaskObservationEpoch()
	}
	e.ID = "event_v1_" + TaskDigest(e.TaskID+"\x00"+e.AttemptID+"\x00"+worker+"\x00"+kind+"\x00"+t.Status)
	t.Event = &e
	return t
}

// AcceptTaskEvent is a pure consumer guard, not a second execution registry.
// The consumer supplies its own latest event. It never changes worker state.
func AcceptTaskEvent(previous *TaskEvent, next TaskEvent) (bool, error) {
	if next.TaskID == "" || next.ID == "" || next.Fingerprint == "" {
		return false, fmt.Errorf("invalid task event")
	}
	if previous == nil {
		return true, nil
	}
	if previous.TaskID != next.TaskID {
		return false, fmt.Errorf("stale or unrelated task attempt")
	}
	if previous.AttemptID != next.AttemptID {
		if next.Epoch == previous.Epoch && next.Revision > previous.Revision && next.Kind == "progress" && next.Status == "RUNNING" {
			return true, nil
		}
		return false, fmt.Errorf("stale or unselected task attempt")
	}
	if previous.ID == next.ID {
		if previous.Fingerprint != next.Fingerprint {
			return false, fmt.Errorf("conflicting duplicate event")
		}
		return false, nil
	}
	if previous.Status == "CANCELED" || previous.Status == "SUCCEEDED" || previous.Status == "FAILED" {
		return false, fmt.Errorf("late event after terminal observation")
	}
	if previous.Kind == "cancellation_requested" && next.Status != "CANCELED" && next.Status != "FAILED" && next.Status != "RECONCILING" {
		return false, fmt.Errorf("late result after cancellation request")
	}
	if previous.Status == "VERIFYING" && next.Status == "RUNNING" {
		return false, fmt.Errorf("late progress after worker completion")
	}
	return true, nil
}

var observationRevision atomic.Uint64
var observationEpoch = fmt.Sprintf("%d:%d", os.Getpid(), time.Now().UnixNano())

func TaskObservationEpoch() string { return observationEpoch }

// An observation ordering stamp, not a lease, execution ID, or permission grant.
func StampTaskLink(link TaskLink) TaskLink {
	if link.ObservationRevision == 0 {
		link.ObservationRevision = observationRevision.Add(1)
		link.ObservationEpoch = observationEpoch
	}
	return link
}
