package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"ttgide/internal/capabilities"
)

type workerClaim struct {
	Parent, Request, Operation, Fingerprint string
	Jobs                                    []workerClaimJob
}
type workerClaimJob struct {
	Snapshot subagentJobSnapshot
	Link     capabilities.TaskLink
}

// Observation writes may briefly contend with the parent's existing journal
// commit. Bounded lock acquisition avoids losing an otherwise durable result.
func lockWorkerObservation(root, dir, parent string) (func(), error) {
	deadline := time.Now().Add(time.Second)
	for {
		unlock, err := lockOperationLedger(root, dir, parent)
		if err == nil {
			return unlock, nil
		}
		if time.Now().After(deadline) {
			return nil, err
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func workerClaimFingerprint(tasks []capabilities.SubagentTask) string {
	data, _ := json.Marshal(tasks)
	return capabilities.TaskDigest(string(data))
}
func (h *AgentRuntime) workerClaimLocation(ctx context.Context, parent string) (string, string, string, capabilities.OperationExecutionMeta) {
	cfg := h.GetConfig()
	meta, _ := capabilities.OperationMetaFromContext(ctx)
	if cfg.WorkspaceRoot == "" || meta.RequestID == "" || meta.OperationID == "" {
		return "", "", "", meta
	}
	identity, _ := json.Marshal([]string{cfg.WorkspaceRoot, parent, meta.RequestID, meta.OperationID})
	return cfg.WorkspaceRoot, cfg.SessionDir, "worker_claim_" + capabilities.TaskDigest(string(identity)), meta
}
func (h *AgentRuntime) loadWorkerClaim(ctx context.Context, parent string, tasks []capabilities.SubagentTask) (*workerClaim, string, error) {
	root, dir, key, _ := h.workerClaimLocation(ctx, parent)
	if key == "" {
		return nil, "", nil
	}
	unlock, err := lockWorkerObservation(root, dir, parent)
	if err != nil {
		return nil, key, err
	}
	defer unlock()
	ledger := readPersistedOpLedger(root, dir, parent)
	if ledger.ReadError != nil {
		return nil, key, ledger.ReadError
	}
	rec, ok := ledger.Records[key]
	if !ok {
		return nil, key, nil
	}
	var claim workerClaim
	if rec.Tool != "subagent_dispatch_claim" || json.Unmarshal(rec.WorkerClaim, &claim) != nil || claim.Parent != parent || claim.Fingerprint != workerClaimFingerprint(tasks) {
		return nil, key, fmt.Errorf("worker dispatch identity/fingerprint conflict")
	}
	return &claim, key, nil
}

// Only the existing operation journal stores the dispatch claim. The RAM job
// registry still owns active status/cancel/steer. A missing controller is never resumed.
func (h *AgentRuntime) persistWorkerClaim(ctx context.Context, parent, key string, tasks []capabilities.SubagentTask, jobs []*subagentJob) (*workerClaim, bool, error) {
	root, dir, _, meta := h.workerClaimLocation(ctx, parent)
	unlock, err := lockWorkerObservation(root, dir, parent)
	if err != nil {
		return nil, false, err
	}
	defer unlock()
	ledger := readPersistedOpLedger(root, dir, parent)
	if ledger.ReadError != nil {
		return nil, false, ledger.ReadError
	}
	if rec, ok := ledger.Records[key]; ok {
		var existing workerClaim
		if json.Unmarshal(rec.WorkerClaim, &existing) != nil || existing.Fingerprint != workerClaimFingerprint(tasks) {
			return nil, false, fmt.Errorf("worker claim conflict")
		}
		return &existing, false, nil
	}
	claim := &workerClaim{Parent: parent, Request: meta.RequestID, Operation: meta.OperationID, Fingerprint: workerClaimFingerprint(tasks)}
	for _, job := range jobs {
		job.claimRoot, job.claimDir, job.claimKey = root, dir, key
		// Preserve trusted provenance even while optional event projection is OFF.
		if job.taskLink.Identity.Key() == "" {
			namespace := capabilities.TaskNamespace(ctx, root)
			owner := capabilities.TaskParent(ctx)
			if owner.Key() == "" {
				owner = capabilities.TaskIdentity{Source: "runtime", Namespace: namespace, SessionID: parent, NativeID: meta.RequestID}
			}
			job.taskLink = capabilities.TaskLink{Identity: capabilities.TaskIdentity{Source: "subagent", Namespace: namespace, SessionID: parent, NativeID: job.ID}, Parent: owner, CorrelationID: meta.RequestID, OperationID: meta.OperationID, AttemptID: job.ID}
		}
		claim.Jobs = append(claim.Jobs, workerClaimJob{snapshotSubagentJob(job), job.taskLink})
	}
	raw, err := json.Marshal(claim)
	if err != nil {
		return nil, false, err
	}
	ledger.Records[key] = PersistedOpRecord{RequestID: meta.RequestID, OperationID: key, OpKey: key, Tool: "subagent_dispatch_claim", Status: OpStatusCommitted, WorkerClaim: raw, ResultSummary: "Durable worker dispatch claim; not worker completion"}
	if err = writePersistedOpLedger(root, dir, parent, ledger); err != nil {
		return nil, false, err
	}
	return claim, true, nil
}
func persistWorkerCompletion(job *subagentJob) error {
	if job.claimKey == "" {
		return nil
	}
	unlock, err := lockWorkerObservation(job.claimRoot, job.claimDir, job.ParentSessionID)
	if err != nil {
		return err
	}
	defer unlock()
	ledger := readPersistedOpLedger(job.claimRoot, job.claimDir, job.ParentSessionID)
	if ledger.ReadError != nil {
		return ledger.ReadError
	}
	rec, ok := ledger.Records[job.claimKey]
	if !ok {
		return fmt.Errorf("worker dispatch claim missing")
	}
	var claim workerClaim
	if err = json.Unmarshal(rec.WorkerClaim, &claim); err != nil {
		return err
	}
	found := false
	for i := range claim.Jobs {
		if claim.Jobs[i].Snapshot.ID == job.ID {
			claim.Jobs[i] = workerClaimJob{snapshotSubagentJob(job), job.taskLink}
			found = true
			break
		}
	}
	if !found {
		return fmt.Errorf("worker not owned by dispatch claim")
	}
	rec.WorkerClaim, err = json.Marshal(claim)
	if err != nil {
		return err
	}
	ledger.Records[job.claimKey] = rec
	return writePersistedOpLedger(job.claimRoot, job.claimDir, job.ParentSessionID, ledger)
}
func (h *AgentRuntime) restoreWorkerClaim(claim *workerClaim) []string {
	h.subagentJobsMu.Lock()
	defer h.subagentJobsMu.Unlock()
	if h.subagentJobs == nil {
		h.subagentJobs = map[string]*subagentJob{}
	}
	var ids []string
	for _, saved := range claim.Jobs {
		v := saved.Snapshot
		ids = append(ids, v.ID)
		if h.subagentJobs[v.ID] != nil {
			continue
		}
		// Do not evict or reconstitute a live worker to load historic observations.
		if len(h.subagentJobs) >= maxStoredSubagentJobs {
			continue
		}
		status, result, runErr := v.Status, v.Result, v.Error
		failure := ""
		if status == "running" || status == "stopping" {
			status = "interrupted"
			failure = "unknown_outcome"
			runErr = "UNKNOWN_OUTCOME: persisted dispatch has no controller in this runtime; automatic restart is blocked"
		}
		done := make(chan struct{})
		close(done)
		h.subagentJobs[v.ID] = &subagentJob{ID: v.ID, ParentSessionID: claim.Parent, Task: v.Task, Status: status, Result: result, Error: runErr, StartedAt: v.StartedAt, CompletedAt: v.CompletedAt, Usage: v.Usage, ToolTrace: v.ToolTrace, taskLink: saved.Link, taskFailureClass: failure, done: done}
	}
	return ids
}
func (h *AgentRuntime) findWorkerClaim(parent, id string) (*workerClaim, error) {
	cfg := h.GetConfig()
	if cfg.WorkspaceRoot == "" {
		return nil, nil
	}
	unlock, err := lockWorkerObservation(cfg.WorkspaceRoot, cfg.SessionDir, parent)
	if err != nil {
		return nil, err
	}
	defer unlock()
	ledger := readPersistedOpLedger(cfg.WorkspaceRoot, cfg.SessionDir, parent)
	if ledger.ReadError != nil {
		return nil, ledger.ReadError
	}
	for _, rec := range ledger.Records {
		if rec.Tool != "subagent_dispatch_claim" {
			continue
		}
		var claim workerClaim
		if json.Unmarshal(rec.WorkerClaim, &claim) != nil || claim.Parent != parent {
			continue
		}
		for _, job := range claim.Jobs {
			if job.Snapshot.ID == id {
				return &claim, nil
			}
		}
	}
	if strings.TrimSpace(id) == "" {
		return nil, fmt.Errorf("worker ID required")
	}
	return nil, nil
}
