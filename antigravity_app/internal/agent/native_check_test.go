package agent

import (
	"context"
	"testing"
	"ttgide/internal/capabilities"
)

func TestNativeCheckAfterEdit(t *testing.T) {
	ctx := WithRequestID(context.Background(), "request")
	r := &ExecutionReceipt{SessionID: "s", Operation: &capabilities.OperationExecutionMeta{RequestID: "request"}, OperationID: "edit1", ArtifactDomain: "project", Effects: []EffectKind{EffectFileWrite}, Outcome: capabilities.OutcomeCommitted, Verified: true, Success: true, PostimageSHA256: "digest"}
	slot := func(cmd string) string {
		c := ToolCall{Name: "run_command", Arguments: map[string]any{"command": cmd}}
		s, _ := nativeCheckSlot(ctx, "s", c, []ToolCall{{Receipt: r}}).Value(preparedToolKey{}).(preparedTool)
		return s.operation
	}
	cmd := "npm test; \"EXITCODE=$LASTEXITCODE\""
	first := slot(cmd)
	if first == "" || slot(cmd) != first || slot("npm test; npm start") != "" || slot("node server.js") != "" {
		t.Fatal("bad operation scope")
	}
	r.OperationID = "edit2"
	if slot(cmd) == first {
		t.Fatal("stale operation")
	}
	r.Outcome = capabilities.OutcomeUnknown
	if slot(cmd) != "" {
		t.Fatal("unconfirmed edit")
	}
}

func TestNativeCheckHostEvidence(t *testing.T) {
	id := capabilities.OperationExecutionMeta{OperationID: "op", RequestID: "req", AttemptID: "att"}
	root := t.TempDir()
	exit := 0
	cmd := "npm --prefix fresh test"
	r := &ExecutionReceipt{CanonicalID: "run_command", Success: true, Outcome: capabilities.OutcomeObserved, Operation: &id, OperationID: "op", WorkspaceRoot: root, Metadata: map[string]string{"host_process_command": cmd, "execution_mode": "trusted_developer"}, Evidence: []capabilities.EvidenceRecord{{Kind: capabilities.EvidenceProcess, VerifierID: "terminal/managed-process", Identity: id, ExitCode: &exit, WorkDir: root}}}
	if !ObservedCheckPassed(r, cmd) || r.Verified || ObservedCheckPassed(r, cmd+" | echo") {
		t.Fatal("bad host check")
	}
	for _, change := range []func(){func() { exit = 1 }, func() { exit = 0; r.Evidence[0].WorkDir = root + "/other" }, func() { r.Evidence[0].WorkDir = root; r.Evidence[0].Identity.AttemptID = "old" }, func() { r.Evidence[0].Identity = id; r.Metadata["persisted_ledger"] = "true" }} {
		change()
		if ObservedCheckPassed(r, cmd) {
			t.Fatal("invalid check accepted")
		}
	}
}
