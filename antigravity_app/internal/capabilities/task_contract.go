package capabilities

import (
	"os"
	"time"
)

// TaskContractV1 is a read-only compatibility view, never an execution authority.
// Missing fields are unknown, not grants, zero budgets, or valid leases.
type TaskContractV1 struct {
	Version               string              `json:"version"`
	TaskID                string              `json:"task_id"`
	ParentTaskID          string              `json:"parent_task_id,omitempty"`
	ParentSessionID       string              `json:"parent_session_id,omitempty"`
	Origin                string              `json:"origin"`
	Owner                 string              `json:"owner,omitempty"`
	WorkerID              string              `json:"worker_id,omitempty"`
	ExecutorModelID       string              `json:"executor_model_id,omitempty"`
	WorkspaceID           string              `json:"workspace_id,omitempty"`
	SessionID             string              `json:"session_id,omitempty"`
	CorrelationID         string              `json:"correlation_id,omitempty"`
	OperationID           string              `json:"operation_id,omitempty"`
	RequestedCapabilities []string            `json:"requested_capabilities,omitempty"`
	Permissions           []string            `json:"permissions,omitempty"`
	Status                string              `json:"status"`
	LegacyStatus          string              `json:"legacy_status"`
	Verification          string              `json:"verification"`
	FailureClass          string              `json:"failure_class,omitempty"`
	Result                string              `json:"result,omitempty"`
	Artifacts             []string            `json:"artifacts,omitempty"`
	Progress              *float64            `json:"progress,omitempty"`
	CreatedAt             *time.Time          `json:"created_at,omitempty"`
	UpdatedAt             *time.Time          `json:"updated_at,omitempty"`
	Deadline              *time.Time          `json:"deadline,omitempty"`
	ResourceBudget        *TaskResourceBudget `json:"resource_budget,omitempty"`
	TokenBudget           *int64              `json:"token_budget,omitempty"`
	AttemptCount          *int                `json:"attempt_count,omitempty"`
	LeaseEpoch            *uint64             `json:"lease_epoch,omitempty"`
	CheckpointID          string              `json:"checkpoint_id,omitempty"`
	CanonicalTaskID       string              `json:"canonical_task_id,omitempty"`
	Identity              *TaskIdentity       `json:"identity,omitempty"`
	AttemptID             string              `json:"attempt_id,omitempty"`
	Receipts              []TaskReceipt       `json:"receipts,omitempty"`
	Event                 *TaskEvent          `json:"event,omitempty"`
	ResultRef             string              `json:"result_ref,omitempty"`
	Provenance            string              `json:"provenance,omitempty"`
	ObservationRevision   uint64              `json:"observation_revision,omitempty"`
}

type TaskResourceBudget struct {
	PrivateBytes *int64 `json:"private_bytes,omitempty"`
	WorkerSlots  *int   `json:"worker_slots,omitempty"`
}

// Opt-in output only. This flag does not enable a scheduler, change permissions,
// authorize model calls, or migrate persisted state.
func TaskContractEnabled() bool { return os.Getenv("TTG_TASK_CONTRACT_V1") == "1" }

// ProjectTask maps an existing worker record conservatively. A parent session
// is deliberately not a parent task: callers must only set proven task linkage.
// verified must come from host evidence, never model text or a handoff receipt.
func ProjectTask(worker, id, session, legacy string, verified bool) TaskContractV1 {
	t := TaskContractV1{Version: "1", TaskID: id, Origin: worker,
		SessionID: session, LegacyStatus: legacy, Status: "BLOCKED", Verification: "NOT_VERIFIED"}
	switch worker {
	case "ide":
		switch legacy {
		case "DISPATCHING", "INTERRUPTED_UNKNOWN":
			t.Status = "RECONCILING"
		case "RUNNING":
			t.Status = "RUNNING"
		case "SUCCEEDED":
			t.Status = "VERIFYING"
			if verified {
				t.Status = "SUCCEEDED"
				t.Verification = "HOST_VERIFIED"
			}
		case "UNVERIFIED":
			t.Status = "VERIFYING"
		case "FAILED":
			t.Status = "FAILED"
			t.FailureClass = "worker"
		case "CANCELLED":
			t.Status = "CANCELED"
		}
	case "subagent":
		switch legacy {
		case "running", "stopping":
			t.Status = "RUNNING"
		case "completed":
			t.Status = "VERIFYING"
		case "error":
			t.Status = "FAILED"
			t.FailureClass = "worker"
		// Legacy interruption conflates deadline and cancellation.
		case "interrupted":
			t.Status = "BLOCKED"
			t.FailureClass = "interrupted"
		}
	case "terminal":
		switch legacy {
		case "RUNNING":
			t.Status = "RUNNING"
		case "DONE":
			t.Status = "VERIFYING"
		case "FAILED":
			t.Status = "FAILED"
			t.FailureClass = "process"
		case "CANCELLED":
			t.Status = "CANCELED"
		}
	}
	if t.Status == "BLOCKED" && t.FailureClass == "" {
		t.FailureClass = "unsupported_legacy_status"
	}
	return t
}
