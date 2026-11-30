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
	var plan agent.Plan
	found := false
	for i := len(messages) - 1; i >= 0; i-- {
		m := messages[i]
		if m.Sender == "assistant" && strings.Contains(m.ID, "_result_") {
			if json.Unmarshal([]byte(m.ToolCallsJSON), &plan) == nil && plan.TaskCompleted {
				found = true
			}
			break
		}
	}
	if !found {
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
