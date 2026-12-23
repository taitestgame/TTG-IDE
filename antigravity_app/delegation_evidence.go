package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"path/filepath"
	"strings"
	"ttgide/internal/agent"
	"ttgide/internal/capabilities"
	"ttgide/internal/storage/sqlite"
)

// Reconstruct only proven child artifacts from the existing persisted Plan.
// Missing historic receipts stay unknown. The delegation ledger remains owner.
func (s *assistantService) recordDelegationEvidence(ctx context.Context, rec sqlite.IDEDelegation) {
	// Async handoff (wait=false): record explicit running state so receiptEffectOutcome
	// knows the child was cleanly launched (verified stays false until awaited via task_status!).
	if rec.State == "RUNNING" && strings.TrimSpace(rec.Child) != "" {
		capabilities.RecordToolEvidence(ctx, capabilities.ToolEvidence{
			TaskID:        rec.Child,
			TaskState:     "running",
			AttemptID:     rec.Child,
			WorkspaceRoot: rec.Workspace,
		})
		return
	}
	// Deterministic zero-mutation child failure (FAILED/UNVERIFIED with 0 mutating tool calls
	// and UnknownOutcome==false): record failed_no_effect so repair workflows can recover cleanly
	// without masking uncertain side effects (INTERRUPTED_UNKNOWN or mutated failures stay unknown).
	if (rec.State == "FAILED" || rec.State == "UNVERIFIED") && strings.TrimSpace(rec.Child) != "" {
		db, release, err := s.app.database()
		if err != nil {
			return
		}
		messages, mErr := db.GetMessages(rec.Child)
		release()
		if mErr != nil {
			return
		}
		// Inspect all persisted child messages: if ANY persisted plan had UnknownOutcome or
		// executed a non-read tool call, fail closed and leave outcome unknown.
		sawPersistedPlan := false
		for i := len(messages) - 1; i >= 0; i-- {
			m := messages[i]
			if strings.TrimSpace(m.ToolCallsJSON) == "" {
				continue
			}
			failedPlan := decodeDelegatedVibeTurn(m.ToolCallsJSON).Plan
			if failedPlan == nil {
				continue
			}
			sawPersistedPlan = true
			if failedPlan.UnknownOutcome {
				return
			}
			for _, tc := range failedPlan.ToolCalls {
				effs := capabilities.ResolveToolCallEffects(s.app.capManager, tc.Name, tc.Arguments)
				for _, ef := range effs {
					if ef != capabilities.EffectRead {
						return // Child attempted mutation -> keep fail-closed unknown!
					}
				}
			}
		}
		// When child failed cleanly without any persisted mutating tool calls (e.g. returned text
		// with 0 edits), confirm stored supervision envelope also reports 0 artifacts/files changed
		// and no UNKNOWN_OUTCOME before recording failed_no_effect.
		zeroMutationConfirmed := sawPersistedPlan
		if !zeroMutationConfirmed && strings.HasPrefix(strings.TrimSpace(rec.Result), "{") {
			var env struct {
				Evidence *childCompletionEvidence `json:"evidence"`
			}
			if json.Unmarshal([]byte(rec.Result), &env) == nil && env.Evidence != nil &&
				!env.Evidence.ArtifactsVerified && len(env.Evidence.FilesChanged) == 0 &&
				!strings.Contains(strings.ToUpper(env.Evidence.FailureReason), "UNKNOWN_OUTCOME") {
				zeroMutationConfirmed = true
			}
		}
		if zeroMutationConfirmed {
			capabilities.RecordToolEvidence(ctx, capabilities.ToolEvidence{
				TaskID:        rec.Child,
				TaskState:     "failed_no_effect",
				AttemptID:     rec.Child,
				WorkspaceRoot: rec.Workspace,
			})
		}
		return
	}
	if rec.State != "SUCCEEDED" {
		return
	}
	db, release, err := s.app.database()
	if err != nil {
		return
	}
	defer release()
	messages, err := db.GetMessages(rec.Child)
	if err != nil {
		return
	}
	var plan *agent.Plan
	for i := len(messages) - 1; i >= 0; i-- {
		m := messages[i]
		if m.Sender == "assistant" && strings.Contains(m.ID, "_result_") {
			plan = decodeDelegatedVibeTurn(m.ToolCallsJSON).Plan
			break
		}
	}
	if plan == nil || !plan.TaskCompleted {
		return
	}
	var result delegatedResult
	if json.Unmarshal([]byte(rec.Result), &result) != nil || result.Report == nil {
		return
	}
	if _, err := readDelegationReport(rec, result.Report); err != nil {
		return
	}
	files := map[string]string{}
	verifiedChildReceipts := 0
	canonRoot := capabilities.CanonicalFileTarget(rec.Workspace)
	for _, r := range agent.BuildExecutionReceipts(plan.ToolCalls, s.app.capManager) {
		if !r.Success || !r.Verified {
			continue
		}
		verifiedChildReceipts++
		rawPath := strings.TrimSpace(r.CanonicalTarget)
		if rawPath == "" {
			rawPath = strings.TrimSpace(r.Metadata["canonical_target"])
		}
		if rawPath == "" {
			for _, k := range []string{"path", "Path", "TargetFile", "targetFile", "file_path", "filePath"} {
				if v, ok := r.Arguments[k].(string); ok && strings.TrimSpace(v) != "" {
					rawPath = strings.TrimSpace(v)
					break
				}
			}
		}
		if rawPath == "" {
			continue
		}
		full := rawPath
		if !filepath.IsAbs(full) {
			full = filepath.Join(rec.Workspace, full)
		}
		if agent.VerifyWorkspaceTargetAtExecutionTime(rec.Workspace, full) != nil {
			continue
		}
		canonFull := capabilities.CanonicalFileTarget(full)
		rel, err := filepath.Rel(canonRoot, canonFull)
		if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
			continue
		}
		// Preserve exact case-accurate relative path from the workspace filesystem when available.
		if evalRoot, errR := filepath.EvalSymlinks(rec.Workspace); errR == nil {
			if evalFull, errF := filepath.EvalSymlinks(full); errF == nil {
				if exactRel, errRel := filepath.Rel(evalRoot, evalFull); errRel == nil && exactRel != "." && exactRel != ".." && !strings.HasPrefix(exactRel, ".."+string(filepath.Separator)) && !filepath.IsAbs(exactRel) {
					rel = exactRel
				}
			}
		}
		wanted := strings.TrimSpace(r.PostimageSHA256)
		if wanted == "" {
			wanted = strings.TrimSpace(r.Metadata["postcondition_sha256"])
		}
		if wanted == "" && r.CanonicalID == "write_file" {
			content, ok := r.Arguments["content"].(string)
			if ok {
				sum := sha256.Sum256([]byte(content))
				wanted = hex.EncodeToString(sum[:])
			}
		}
		if wanted == "" {
			continue
		}
		actual, err := capabilities.FileVersion(full)
		if err != nil || actual == "MISSING" {
			continue
		}
		if strings.EqualFold(wanted, actual) {
			files[filepath.ToSlash(rel)] = strings.ToLower(actual)
		}
	}
	if len(files) > 0 {
		capabilities.RecordToolEvidence(ctx, capabilities.ToolEvidence{
			TaskID:        rec.Child,
			TaskState:     "completed",
			AttemptID:     rec.Child,
			WorkspaceRoot: rec.Workspace,
			Files:         files,
		})
		return
	}
	// Read-only / inspection delegation with verified child receipts and zero required edits:
	// record explicit host TaskID + TaskState="completed" so receiptEffectOutcome classifies
	// the completed read-only delegation truthfully as OutcomeNoEffect rather than OutcomeUnknown.
	if plan.ExecutionEvidenceVerified && verifiedChildReceipts > 0 && strings.HasPrefix(strings.TrimSpace(rec.Result), "{") {
		var env struct {
			Evidence *childCompletionEvidence `json:"evidence"`
		}
		if json.Unmarshal([]byte(rec.Result), &env) == nil &&
			env.Evidence != nil &&
			!env.Evidence.GoalRequiresEdit &&
			env.Evidence.RequestedWorkCompleted &&
			env.Evidence.ChildExecutionFinished {
			capabilities.RecordToolEvidence(ctx, capabilities.ToolEvidence{
				TaskID:        rec.Child,
				TaskState:     "completed",
				AttemptID:     rec.Child,
				WorkspaceRoot: rec.Workspace,
			})
		}
	}
}
