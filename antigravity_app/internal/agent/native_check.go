package agent

import (
	"context"
	"regexp"
	"strings"

	"ttgide/internal/capabilities"
)

// A delegated check describes required evidence only. It must not feed the
// operator's verification authorization or confer permission to run anything.
type delegatedCheckKey struct{}

func WithDelegatedCheck(ctx context.Context, command string) context.Context {
	return context.WithValue(ctx, delegatedCheckKey{}, strings.TrimSpace(command))
}

// Trusted mode proves the managed process exit, never arbitrary side effects.
// Require a live, matching host receipt, not a transcript or a journal replay.
func ObservedCheckPassed(r *ExecutionReceipt, command string) bool {
	if r == nil || r.CanonicalID != "run_command" || !r.Success || r.Outcome != capabilities.OutcomeObserved ||
		r.Metadata["execution_mode"] != "trusted_developer" || r.Metadata["persisted_ledger"] == "true" ||
		r.Operation == nil || r.OperationID == "" || r.Operation.OperationID != r.OperationID ||
		r.Operation.AttemptID == "" || r.Operation.RequestID == "" || r.WorkspaceRoot == "" ||
		command == "" || strings.TrimSpace(r.Metadata["host_process_command"]) != command {
		return false
	}
	for _, e := range r.Evidence {
		if e.Kind == capabilities.EvidenceProcess && e.VerifierID == "terminal/managed-process" && e.Identity == *r.Operation &&
			e.WorkDir != "" && capabilities.CanonicalFileTarget(e.WorkDir) == capabilities.CanonicalFileTarget(r.WorkspaceRoot) {
			return e.ExitCode != nil && *e.ExitCode == 0
		}
	}
	return false
}

// Only plain test invocations are eligible for a fresh journal slot after
// a committed edit. Never split a pipeline or reinterpret an arbitrary script.
var directTestInvocation = regexp.MustCompile(`(?i)^(?:(?:npm|pnpm|yarn)(?: +--prefix +[a-z0-9_./-]+)? +(?:run +)?test|(?:go|cargo|dotnet) +test|node +--test|(?:python3? +-m +)?(?:pytest|unittest))(?: +[a-z0-9_./=-]+)*(?:; *"EXITCODE=\$LASTEXITCODE")?$`)

func nativeCheckSlot(ctx context.Context, session string, call ToolCall, calls []ToolCall) context.Context {
	if call.Name != "run_command" || ctx.Value(preparedToolKey{}) != nil {
		return ctx
	}
	command, _ := call.Arguments["command"].(string)
	if !directTestInvocation.MatchString(strings.TrimSpace(command)) {
		return ctx
	}
	request := ResolveRequestID(ctx, session)
	for i := len(calls) - 1; i >= 0; i-- {
		r := calls[i].Receipt
		if r == nil || r.ArtifactDomain != "project" || !receiptHasEffect(r.Effects, EffectFileWrite) ||
			r.Outcome != capabilities.OutcomeCommitted || !r.Success || !r.Verified || r.SessionID != session ||
			r.PostimageSHA256 == "" || r.OperationID == "" || r.Operation == nil || r.Operation.RequestID != request {
			continue
		}
		version := request + "|checked-after=" + r.OperationID + "|" + r.PostimageSHA256
		return context.WithValue(ctx, preparedToolKey{}, preparedTool{session: session, request: request, name: call.Name, operation: CanonicalOperationKey(version, call.Name, call.Arguments)})
	}
	return ctx
}
