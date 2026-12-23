package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"runtime"
	"strings"
	"testing"

	"ttgide/internal/capabilities"
	tfContext "ttgide/internal/context"
)

func newKernelSecurityTestRuntime(t *testing.T, ws string) *AgentRuntime {
	t.Helper()
	cm := capabilities.NewManager()
	ce := tfContext.NewEngine(ws, nil)
	cfg := DefaultAgentRuntimeConfig()
	cfg.WorkspaceRoot = ws
	cfg.SessionDir = t.TempDir()
	rt := NewAgentRuntimeWithConfig(ce, cm, nil, cfg, nil)
	rt.SetPermissionMode("full")
	t.Cleanup(func() { rt.CloseGoCodeKernels() })
	return rt
}

func TestPhase09C_KernelSecurity_BoundaryEvidenceTruthfulnessAndModeIsolation(t *testing.T) {
	t.Run("PureAndRPCModesUseSeparateProcessesAndCannotContaminateInterpreterState", func(t *testing.T) {
		ws := t.TempDir()
		rt := newKernelSecurityTestRuntime(t, ws)
		const sess = "sess_mode_isolation"

		// 1. Privileged RPC-mode cell defines a persistent variable in the RPC interpreter.
		rpcCtx, rpcSink := capabilities.WithToolEvidenceSink(context.Background())
		outRPC, err := rt.ExecuteGoCode(rpcCtx, sess, `import "fmt"; leakedSecret := "PRIVILEGED_RPC_STATE"; fmt.Println(leakedSecret)`, 30, 5)
		if err != nil {
			t.Fatalf("RPC cell failed: %v (%s)", err, outRPC)
		}
		rpcEv := rpcSink.Snapshot()
		if rpcEv.Boundary == nil {
			t.Fatalf("expected non-nil Boundary evidence on RPC cell")
		}
		if rpcEv.Boundary.Enforced || rpcEv.Boundary.PureGoImportClosure || rpcEv.Boundary.ExternalEffectsBlocked {
			t.Fatalf("RPC cell MUST NEVER claim Enforced/PureGoImportClosure/ExternalEffectsBlocked: %+v", rpcEv.Boundary)
		}
		if runtime.GOOS == "windows" && !rpcEv.Boundary.JobObjectIsolated {
			t.Fatalf("expected Windows JobObjectIsolated=true on RPC cell: %+v", rpcEv.Boundary)
		}

		// 2. Subsequent pure-computation cell on the SAME session MUST run in an isolated pure child
		//    process: `leakedSecret` from the privileged RPC interpreter MUST NOT exist, and `Tool` MUST NOT exist.
		pureCtx, pureFailureSink := capabilities.WithToolEvidenceSink(context.Background())
		_, errLeak := rt.ExecuteGoCode(pureCtx, sess, `import "fmt"; fmt.Println(leakedSecret)`, 30, 0)
		if errLeak == nil {
			t.Fatalf("SECURITY VIOLATION: pure-computation cell saw privileged RPC interpreter variable leakedSecret!")
		}
		if runtime.GOOS == "windows" {
			outcome := reconcileExecutedCommandSideEffects(ActionScope{}, nil, commandSnapshotPair{}, pureFailureSink.Snapshot(), errLeak, nil)
			if outcome.Outcome != capabilities.OutcomeNoEffect {
				t.Fatalf("failed isolated calculation must not halt the task for reconciliation: %+v", outcome)
			}
		}

		// 3. Valid pure-computation cell succeeds with truthful verified boundary evidence.
		pureOKCtx, pureOKSink := capabilities.WithToolEvidenceSink(context.Background())
		outPure, errPure := rt.ExecuteGoCode(pureOKCtx, sess, `import "fmt"; fmt.Println(6 * 7)`, 30, 0)
		if errPure != nil || !strings.Contains(outPure, "42") {
			t.Fatalf("valid pure cell failed: err=%v out=%s", errPure, outPure)
		}
		pureEv := pureOKSink.Snapshot()
		if pureEv.Boundary == nil {
			t.Fatalf("expected non-nil Boundary evidence on pure cell")
		}
		if pureEv.Boundary.LowIntegrityToken {
			t.Fatalf("pure kernel MUST NOT falsely claim LowIntegrityToken=true: %+v", pureEv.Boundary)
		}
		if runtime.GOOS == "windows" {
			if !pureEv.Boundary.Enforced || !pureEv.Boundary.JobObjectIsolated || !pureEv.Boundary.PureGoImportClosure || !pureEv.Boundary.ExternalEffectsBlocked || !pureEv.Boundary.SanitizedEnv {
				t.Fatalf("expected full verified Windows Job+PureAllowlist evidence, got %+v", pureEv.Boundary)
			}
		}

		// Verify two distinct kernel pool entries exist for pure vs rpc modes.
		rt.goKernelsMu.Lock()
		rpcEntry, hasRPC := rt.goKernels[goCodeKernelPoolKey(sess, goKernelModeRPC)]
		pureEntry, hasPure := rt.goKernels[goCodeKernelPoolKey(sess, goKernelModePure)]
		rt.goKernelsMu.Unlock()
		if !hasRPC || !hasPure || rpcEntry.process == pureEntry.process {
			t.Fatalf("expected separate OS kernel processes for rpc vs pure modes (hasRPC=%v hasPure=%v same=%v)", hasRPC, hasPure, rpcEntry.process == pureEntry.process)
		}
	})

	t.Run("SimulatedNonWindowsNoJobObjectReportsPartialAndFailsClosedInReconciler", func(t *testing.T) {
		setForceKernelJobUnavailableForTest(true)
		defer setForceKernelJobUnavailableForTest(false)

		ws := t.TempDir()
		rt := newKernelSecurityTestRuntime(t, ws)
		scope := NewActionScope("readonly_pure_no_job", []EffectKind{EffectRead}, nil, ws)
		scope.SessionID = "sess_no_job"
		snaps := captureCommandSnapshots(scope, ws)

		ctx, sink := capabilities.WithToolEvidenceSink(WithActionScope(context.Background(), scope))
		out, err := rt.ExecuteGoCode(ctx, "sess_no_job", `import "fmt"; fmt.Println(1 + 2)`, 30, 0)
		if err != nil || !strings.Contains(out, "3") {
			t.Fatalf("expected pure cell execution to complete before reconciliation: err=%v out=%s", err, out)
		}
		ev := sink.Snapshot()
		if ev.Boundary == nil {
			t.Fatalf("expected Boundary evidence")
		}
		if ev.Boundary.JobObjectIsolated {
			t.Fatalf("JobObjectIsolated MUST be false when OS Job Object is unavailable: %+v", ev.Boundary)
		}
		if ev.Boundary.Enforced || ev.Boundary.ExternalEffectsBlocked {
			t.Fatalf("Enforced and ExternalEffectsBlocked MUST be false without OS Job Object isolation (PARTIAL/fail-closed): %+v", ev.Boundary)
		}
		if !ev.Boundary.PureGoImportClosure || ev.Boundary.Kind != "yaegi_pure_computation_partial_no_os_job_object" {
			t.Fatalf("expected honest PARTIAL boundary kind, got %+v", ev.Boundary)
		}

		// Reconciler MUST fail closed (OutcomeUnknown, external_side_effects="unknown") when Enforced=false!
		rec := reconcileExecutedCommandSideEffects(scope, map[string]any{"max_tool_calls": 0}, snaps, ev, nil, nil)
		if rec.ExecutionBoundaryVerified || rec.ExternalSideEffects != "unknown" || rec.Outcome != capabilities.OutcomeUnknown {
			t.Fatalf("reconciler MUST fail closed on PARTIAL kernel boundary without OS Job Object, got %+v", rec)
		}
	})

	t.Run("WorkspaceGenerationAndPathChangeEvictCachedKernel", func(t *testing.T) {
		ws1 := t.TempDir()
		rt := newKernelSecurityTestRuntime(t, ws1)
		rt.SetWorkspaceGeneration(1)

		ctx1 := context.Background()
		if _, err := rt.ExecuteGoCode(ctx1, "sess_gen", `x := 11`, 30, 0); err != nil {
			t.Fatalf("gen1 cell failed: %v", err)
		}
		rt.goKernelsMu.Lock()
		p1 := rt.goKernels[goCodeKernelPoolKey("sess_gen", goKernelModePure)].process
		rt.goKernelsMu.Unlock()
		if p1 == nil {
			t.Fatal("expected cached pure kernel for gen1")
		}

		// Advancing workspace generation MUST stop and evict the old kernel so state cannot leak across workspaces.
		rt.SetWorkspaceGeneration(2)
		if !p1.isClosed() {
			t.Fatal("expected gen1 kernel to be stopped when workspace generation advanced")
		}
		if _, err := rt.ExecuteGoCode(ctx1, "sess_gen", `import "fmt"; fmt.Println(x)`, 30, 0); err == nil {
			t.Fatal("expected old variable x to be absent after workspace generation switch")
		}
	})

	t.Run("PureChildKernelRejectsNonAllowlistedImportsAndRPCInjectionFailClosed", func(t *testing.T) {
		// Direct pure child protocol check: zero toolbridge, rejects RPC fields, rejects flag/log/reflect/os/Tool.
		reqs := []goKernelRequest{
			{ID: "r1", Code: `import "os"; println(os.Getpid())`},
			{ID: "r2", Code: `import "flag"; println(flag.NArg())`},
			{ID: "r3", Code: `import "reflect"; println(reflect.TypeOf(1))`},
			{ID: "r4", Code: `import "fmt"; fmt.Println(1)`, RPCURL: "http://127.0.0.1:9999", RPCToken: "tok"},
			{ID: "r5", Code: `import "fmt"; fmt.Println(2 + 3)`},
		}
		var inBuf, outBuf bytes.Buffer
		for _, r := range reqs {
			b, _ := json.Marshal(r)
			inBuf.Write(b)
			inBuf.WriteByte('\n')
		}
		if err := runGoCodeKernelWithMode(&inBuf, &outBuf, true); err != nil {
			t.Fatalf("runGoCodeKernelWithMode(pure) returned fatal error: %v", err)
		}
		lines := strings.Split(strings.TrimSpace(outBuf.String()), "\n")
		if len(lines) != len(reqs) {
			t.Fatalf("expected %d responses, got %d (%s)", len(reqs), len(lines), outBuf.String())
		}
		for i, line := range lines {
			var resp goKernelResponse
			if err := json.Unmarshal([]byte(line), &resp); err != nil {
				t.Fatalf("unmarshal resp %d: %v", i, err)
			}
			if !resp.PureModeVerified {
				t.Fatalf("resp %d missing PureModeVerified=true", i)
			}
			if i < 4 && resp.Error == "" {
				t.Fatalf("resp %d (%s) MUST have failed closed in pure child kernel, got %+v", i, reqs[i].ID, resp)
			}
			if i == 4 && (resp.Error != "" || strings.TrimSpace(resp.Output) != "5") {
				t.Fatalf("resp 4 expected clean pure output 5, got %+v", resp)
			}
		}
	})
}
