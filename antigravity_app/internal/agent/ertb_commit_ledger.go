package agent

import (
	"crypto/sha256"
	"fmt"
	"os"
	"strings"
	"time"
	"ttgide/hanesstool"
)

// Reuse the operation journal for raw transactions as well as ordinary tools.
// An interrupted transaction is never replayed, even if the next wire changes.
func executeRawCommitWithLedger(cfg AgentRuntimeConfig, root, sessionID, requestID, wire string, execute func() ERTBCanaryTelemetry, prepare ...func() error) ERTBCanaryTelemetry {
	halt := func(reason string, uncertain bool) ERTBCanaryTelemetry {
		phase := hanesstool.CommitPhaseNoSideEffect
		if uncertain {
			phase = hanesstool.CommitPhaseMidTxUnknownConflict
		}
		return ERTBCanaryTelemetry{CanaryActive: true, CommitPhase: phase, AbortReason: reason}
	}
	unlock, lockErr := lockOperationLedger(root, cfg.SessionDir, sessionID)
	if lockErr != nil {
		return halt("ERTB_LEDGER_LOCK_UNAVAILABLE: no transaction executed", true)
	}
	defer func() {
		if unlock != nil {
			auditOperationFault("releasing_lock")
			unlock()
		}
	}()
	ledger := readPersistedOpLedger(root, cfg.SessionDir, sessionID)
	if ledger.ReadError != nil {
		return halt("ERTB_LEDGER_UNREADABLE: reconciliation required", true)
	}
	key := fmt.Sprintf("ertb_%x", sha256.Sum256([]byte(requestID+"\x00"+wire)))
	for _, rec := range ledger.Records {
		if rec.RequestID == requestID && (rec.Status == OpStatusExecuting || rec.Status == OpStatusUnknownOutcome || rec.Status == OpStatusPrepared) {
			return halt("ERTB_UNKNOWN_OUTCOME: an earlier operation has no durable completion receipt; reconcile before continuing", true)
		}
	}
	if rec, exists := ledger.Records[key]; exists && rec.Status == OpStatusCommitted {
		if rec.RequestID != requestID || rec.OperationID != key || rec.OpKey != key || rec.ERTBCommit == nil || rec.ERTBCommit.TransactionID != key {
			return halt("ERTB_RECEIPT_IDENTITY_MISMATCH", true)
		}
		if rec.ERTBCommit == nil || len(rec.ERTBCommit.VerifiedFileSHA256) == 0 {
			return halt("ERTB_RECEIPT_UNVERIFIABLE", true)
		}
		finalWrites := make(map[string]string)
		for _, call := range rec.ERTBCommit.CompiledCalls {
			content, ok := call.Arguments["new_string"].(string)
			if !ok {
				return halt("ERTB_RECEIPT_CONTENT_UNVERIFIABLE", true)
			}
			finalWrites[scopeTargetPath(root, extractPathArg(call.Arguments))] = content
		}
		if len(finalWrites) == 0 || len(finalWrites) != len(rec.ERTBCommit.VerifiedFileSHA256) {
			return halt("ERTB_RECEIPT_TARGET_MISMATCH", true)
		}
		for target, content := range finalWrites {
			wanted := fmt.Sprintf("%x", sha256.Sum256([]byte(content)))
			if !strings.EqualFold(rec.ERTBCommit.VerifiedFileSHA256[target], wanted) {
				return halt("ERTB_RECEIPT_CONTENT_MISMATCH", true)
			}
		}
		for target, wanted := range rec.ERTBCommit.VerifiedFileSHA256 {
			path := scopeTargetPath(root, target)
			if VerifyWorkspaceTargetAtExecutionTime(root, path) != nil {
				return halt("ERTB_REPLAY_TARGET_CHANGED", true)
			}
			content, err := os.ReadFile(path)
			if err != nil || !strings.EqualFold(fmt.Sprintf("%x", sha256.Sum256(content)), wanted) {
				return halt("ERTB_REPLAY_CONTENT_CHANGED: external edits preserved", true)
			}
		}
		result := *rec.ERTBCommit
		if result.AttemptID == "" {
			result.AttemptID = rec.AttemptID
		}
		result.ReplayedReceipt = true
		return result
	}
	if len(prepare) > 0 {
		// Never hold journal/target locks while waiting for user approval. Re-enter
		// the unchanged replay/UNKNOWN_OUTCOME checks after preparation: another
		// caller may have committed while this caller was waiting.
		unlock()
		unlock = nil
		if err := prepare[0](); err != nil {
			return halt(err.Error(), false)
		}
		return executeRawCommitWithLedger(cfg, root, sessionID, requestID, wire, execute)
	}
	rec := PersistedOpRecord{RequestID: requestID, OperationID: key, OpKey: key, AttemptID: fmt.Sprintf("att_%d", time.Now().UnixNano()), Tool: "ertb_atomic_commit", Status: OpStatusExecuting, AttemptCount: 1, UpdatedAt: time.Now().UTC().Format(time.RFC3339Nano)}
	ledger.Records[key] = rec
	auditOperationFault("before_intent")
	if err := writePersistedOpLedger(root, cfg.SessionDir, sessionID, ledger); err != nil {
		return halt("ERTB_LEDGER_PREPARE_FAILED: no transaction executed", false)
	}
	auditOperationFault("after_intent_sync")
	result := execute()
	result.AttemptID = rec.AttemptID
	result.TransactionID = key
	if result.DiskCommitSucceeded {
		result.VerifiedFileSHA256 = make(map[string]string)
		result.BeforeFileSHA256 = make(map[string]string)
		finalContents := make(map[string]string)
		for _, call := range result.CompiledCalls {
			path := scopeTargetPath(root, extractPathArg(call.Arguments))
			before, _ := call.Arguments["old_string"].(string)
			if _, seen := result.BeforeFileSHA256[path]; !seen {
				result.BeforeFileSHA256[path] = fmt.Sprintf("%x", sha256.Sum256([]byte(before)))
			}
			wanted, ok := call.Arguments["new_string"].(string)
			if !ok {
				result.DiskCommitSucceeded = false
				result.CommitPhase = hanesstool.CommitPhaseMidTxUnknownConflict
				result.AbortReason = "ERTB_COMMIT_READBACK_FAILED"
				break
			}
			finalContents[path] = wanted
		}
		for path, wanted := range finalContents {
			if VerifyWorkspaceTargetAtExecutionTime(root, path) != nil {
				result.DiskCommitSucceeded = false
				result.CommitPhase = hanesstool.CommitPhaseMidTxUnknownConflict
				result.AbortReason = "ERTB_COMMIT_READBACK_FAILED"
				break
			}
			auditOperationFault("before_readback")
			content, err := os.ReadFile(path)
			if err != nil || string(content) != wanted {
				result.DiskCommitSucceeded = false
				result.CommitPhase = hanesstool.CommitPhaseMidTxUnknownConflict
				result.AbortReason = "ERTB_COMMIT_READBACK_FAILED"
				break
			}
			result.VerifiedFileSHA256[path] = fmt.Sprintf("%x", sha256.Sum256(content))
			auditOperationFault("after_readback")
		}
	}
	switch {
	case result.DiskCommitSucceeded:
		rec.Status, rec.ERTBCommit = OpStatusCommitted, &result
	case result.CommitPhase == hanesstool.CommitPhaseMidTxUnknownConflict:
		rec.Status = OpStatusUnknownOutcome
	default:
		rec.Status = OpStatusFailed
	}
	rec.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	ledger.Records[key] = rec
	auditOperationFault("before_durable_receipt")
	if err := writePersistedOpLedger(root, cfg.SessionDir, sessionID, ledger); err != nil {
		return halt("ERTB_LEDGER_COMPLETION_FAILED: outcome not durably recorded; do not retry", true)
	}
	auditOperationFault("after_durable_receipt")
	return result
}
