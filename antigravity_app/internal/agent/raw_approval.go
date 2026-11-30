package agent

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"time"
	"ttgide/hanesstool"
	"ttgide/internal/capabilities"
)

// The grant is local to this invocation, never read from model arguments or
// persisted as reusable authority. Include host-only scope fields omitted by
// ActionScope's JSON representation, and the compiler's exact pre/post images.
func rawApprovalDigest(root, wire, mode string, scope ActionScope, compiled *hanesstool.LegacyCompilationResult) string {
	wireHash := sha256.Sum256([]byte(wire))
	return capabilities.ExecutionDigest(struct {
		Root, Wire, Mode, Scope string
		Calls                   []hanesstool.LegacyHostToolCall
	}{root, hex.EncodeToString(wireHash[:]), mode, trustedScopeDigest(scope), compiled.HostToolCalls})
}

func (h *AgentRuntime) executeApprovedRawMutation(ctx context.Context, cfg AgentRuntimeConfig, root, session, request, wire string, scope ActionScope) (result ERTBCanaryTelemetry) {
	started := time.Now()
	id := capabilities.ExecutionProfile(ctx, session, "ertb_raw")
	id.RequestID = request
	id.OperationID = fmt.Sprintf("ertb_%x", sha256.Sum256([]byte(request+"\x00"+wire)))
	defer func() {
		outcome := capabilities.OutcomeNoEffect
		if result.DiskCommitSucceeded {
			outcome = capabilities.OutcomeCommitted
		} else if result.CommitPhase == hanesstool.CommitPhaseMidTxUnknownConflict {
			outcome = capabilities.OutcomeUnknown
		}
		id.AttemptID = result.AttemptID
		kinds := []capabilities.EvidenceKind{}
		if result.DiskCommitSucceeded {
			kinds = []capabilities.EvidenceKind{capabilities.EvidenceCommitted, capabilities.EvidenceReadback}
		}
		h.emit("execution", session, capabilities.ExecutionObservation{Identity: id, Stage: "raw_outcome", Outcome: outcome, Authorization: "host_raw_guard", PayloadDigest: capabilities.TaskDigest(wire), Effects: []EffectKind{EffectFileWrite}, EvidenceKinds: kinds, DurationMS: time.Since(started).Milliseconds()})
	}()
	var binding string
	mode := h.GetPermissionMode()
	check := func(c *hanesstool.LegacyCompilationResult) error {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("RAW_APPROVAL_CANCELED: %w", err)
		}
		if h.GetPermissionMode() != mode || mode == "plan" || (scope.Enforced && !scope.ExpiresAt.IsZero() && !time.Now().Before(scope.ExpiresAt)) {
			return fmt.Errorf("RAW_APPROVAL_EXPIRED: permission or trusted scope changed/expired")
		}
		if binding == "" || binding != rawApprovalDigest(root, wire, mode, scope, c) {
			return fmt.Errorf("RAW_APPROVAL_STALE: payload, targets, preconditions or trusted scope changed")
		}
		return nil
	}
	prepare := func() error {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("RAW_APPROVAL_CANCELED: %w", err)
		}
		var calls []hanesstool.LegacyHostToolCall
		preview := tryExecuteERTBRawGuarded(cfg, root, wire, scope, func(c *hanesstool.LegacyCompilationResult) error {
			binding = rawApprovalDigest(root, wire, mode, scope, c)
			calls = c.HostToolCalls
			return fmt.Errorf("RAW_APPROVAL_PREPARED")
		})
		if preview.AbortReason != "RAW_APPROVAL_PREPARED" || len(calls) == 0 {
			// Preserve existing parser/stale-anchor recovery when no approval was
			// issued. A denied/canceled/broken grant, in contrast, is terminal.
			return fmt.Errorf("%s", preview.AbortReason)
		}
		preconditions := map[string]string{}
		for _, c := range calls {
			if c.Name != "edit_file" {
				return fmt.Errorf("RAW_APPROVAL_INVALID: unsupported raw effect %q", c.Name)
			}
			path := scopeTargetPath(root, extractPathArg(c.Arguments))
			if _, exists := preconditions[path]; !exists {
				preconditions[path] = c.PreconditionSHA256
			}
		}
		targets := make([]string, 0, len(preconditions))
		for p := range preconditions {
			targets = append(targets, p)
		}
		sort.Strings(targets)
		nonce := make([]byte, 16)
		if _, err := rand.Read(nonce); err != nil {
			return fmt.Errorf("RAW_APPROVAL_INVALID: cannot create approval identity")
		}
		payloadHash := sha256.Sum256([]byte(wire))
		// Use exactly the direct/native session permission and safety decision.
		// A unique host-generated ID prevents a response to an old prompt from
		// approving this payload; all targets/images are bound by binding.
		args := map[string]any{"path": targets[0], "targets": targets, "preconditions": preconditions,
			"payload_sha256": hex.EncodeToString(payloadHash[:]), "approval_binding_sha256": binding, "ertb_raw_wire": wire}
		allowed, reason, err := h.authorizeToolExecutionWithManager(ctx, session,
			ToolCall{ID: "raw_" + hex.EncodeToString(nonce), Name: "edit_file", Arguments: args}, h.capManager, true)
		if err != nil {
			return fmt.Errorf("RAW_APPROVAL_CANCELED: %w", err)
		}
		if !allowed {
			return fmt.Errorf("RAW_APPROVAL_DENIED: %s", reason)
		}
		return check(&hanesstool.LegacyCompilationResult{HostToolCalls: calls})
	}
	return executeRawCommitWithLedger(cfg, root, session, request, wire, func() ERTBCanaryTelemetry {
		return tryExecuteERTBRawGuarded(cfg, root, wire, scope, check)
	}, prepare)
}
