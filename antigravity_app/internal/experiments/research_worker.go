package experiments

import (
	"context"
	"fmt"
	"ttgide/internal/agent"
	"ttgide/internal/capabilities"
)

// Worker contracts reuse task/receipt/oracle identities. They do not install an
// executor, grant authority, introduce a second WAL, or execute candidate code.
type ResearchWorkerTask struct {
	Task            capabilities.TaskContractV1 `json:"task"`
	ExperimentID    string                      `json:"experiment_id"`
	Baseline        string                      `json:"baseline"`
	CandidateDigest string                      `json:"candidate_digest"`
	OracleDigest    string                      `json:"oracle_digest"`
}
type ResearchWorkerEvidence struct {
	Task     capabilities.TaskContractV1   `json:"task"`
	Receipt  agent.ExecutionReceipt        `json:"receipt"`
	Evidence []capabilities.EvidenceRecord `json:"evidence"`
	Outcome  capabilities.EffectOutcome    `json:"outcome"`
}
type ResearchWorkerAssessment struct {
	Status             string `json:"status"`
	Filesystem         string `json:"filesystem"`
	Network            string `json:"network"`
	Process            string `json:"process"`
	Desktop            string `json:"desktop"`
	Quotas             string `json:"quotas"`
	TreeTermination    string `json:"tree_termination"`
	WorkspaceLifecycle string `json:"workspace_lifecycle"`
	EvidenceIntegrity  string `json:"evidence_integrity"`
	Reason             string `json:"reason"`
}
type ResearchWorker interface {
	Assess() ResearchWorkerAssessment
	Create(context.Context, ResearchWorkerTask) (capabilities.TaskContractV1, error)
	BindBaseline(context.Context, ResearchWorkerTask) error
	StageReviewed(context.Context, ResearchWorkerTask, GenerationCandidate) error
	ExecutePinnedOracle(context.Context, ResearchWorkerTask) (ResearchWorkerEvidence, error)
	Collect(context.Context, ResearchWorkerTask) (ResearchWorkerEvidence, error)
	Cancel(context.Context, ResearchWorkerTask) error
	Reconcile(context.Context, ResearchWorkerTask) (ResearchWorkerEvidence, error)
	Archive(context.Context, ResearchWorkerTask) error
}
type unavailableResearchWorker struct{}

func (unavailableResearchWorker) Assess() ResearchWorkerAssessment {
	return ResearchWorkerAssessment{Status: "ISOLATED_WORKER_BLOCKED", Filesystem: "NOT_VERIFIED", Network: "NOT_VERIFIED", Process: "NOT_VERIFIED", Desktop: "NOT_VERIFIED", Quotas: "NOT_VERIFIED", TreeTermination: "NOT_VERIFIED", WorkspaceLifecycle: "NOT_VERIFIED", EvidenceIntegrity: "NOT_VERIFIED", Reason: "No approved disposable VM, container/remote worker or complete Windows isolation adapter; zero candidate executions"}
}
func (unavailableResearchWorker) Create(context.Context, ResearchWorkerTask) (capabilities.TaskContractV1, error) {
	return capabilities.TaskContractV1{}, workerUnavailable()
}
func (unavailableResearchWorker) BindBaseline(context.Context, ResearchWorkerTask) error {
	return workerUnavailable()
}
func (unavailableResearchWorker) StageReviewed(context.Context, ResearchWorkerTask, GenerationCandidate) error {
	return workerUnavailable()
}
func (unavailableResearchWorker) ExecutePinnedOracle(context.Context, ResearchWorkerTask) (ResearchWorkerEvidence, error) {
	return ResearchWorkerEvidence{}, workerUnavailable()
}
func (unavailableResearchWorker) Collect(context.Context, ResearchWorkerTask) (ResearchWorkerEvidence, error) {
	return ResearchWorkerEvidence{}, workerUnavailable()
}
func (unavailableResearchWorker) Cancel(context.Context, ResearchWorkerTask) error {
	return workerUnavailable()
}
func (unavailableResearchWorker) Reconcile(context.Context, ResearchWorkerTask) (ResearchWorkerEvidence, error) {
	return ResearchWorkerEvidence{}, workerUnavailable()
}
func (unavailableResearchWorker) Archive(context.Context, ResearchWorkerTask) error {
	return workerUnavailable()
}
func workerUnavailable() error {
	return fmt.Errorf("ISOLATED_WORKER_BLOCKED: no verified worker; no effect, no replay")
}
func ResearchWorkerStatus() ResearchWorkerAssessment { return unavailableResearchWorker{}.Assess() }
