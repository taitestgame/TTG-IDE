package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"ttgide/internal/agent/ertb"
)

func TestCanonicalDataflowNativeAndGraphEquivalent(t *testing.T) {
	const session = "transport-dataflow"
	var expected any
	for _, transport := range []string{"native", "graph"} {
		t.Run(transport, func(t *testing.T) {
			rt, manager, ctx := setupDataflow(t)
			edges := map[string]map[string]DataflowInput{"consume": {"query": {"source", "text"}}}
			rt.SetRuntimeHooks(RuntimeHooks{AfterTool: func(_ string, call ToolCall) {
				if call.ID == "source" {
					// A callback editing the caller's map must not rewire the plan.
					edges["consume"]["query"] = DataflowInput{From: "missing", Field: "text"}
				}
			}})
			var inputLog []string
			manager.Register(dataflowTool("web_search", "query", "string", map[string]string{"text": "string"}, func(_ context.Context, args map[string]any) (string, error) {
				query := args["query"].(string)
				inputLog = append(inputLog, query)
				out, err := json.Marshal(map[string]string{"text": strings.ToUpper(query)})
				return string(out), err
			}))
			var calls []ToolCall
			var err error
			if transport == "graph" {
				wire := "!graph tx=transport\nstep source: !search lunar tết\nstep consume[after=source]: !search \"\"\n>>>"
				calls, err = rt.ExecuteERTBGraphDataflow(ctx, session, wire, edges)
			} else {
				a, decodeErr := ertb.DecodeToolArgumentObject(`{"query":"lunar tết"}`)
				if decodeErr != nil {
					t.Fatal(decodeErr)
				}
				calls, err = rt.ExecuteNativeDataflow(ctx, session, []ToolCall{{ID: "source", Name: "web_search", Arguments: a}, {ID: "consume", Name: "web_search"}}, edges)
			}
			if err != nil || len(calls) != 2 || calls[0].IsError || calls[1].IsError {
				t.Fatalf("tool calls=%+v err=%v", calls, err)
			}
			if !reflect.DeepEqual(inputLog, []string{"lunar tết", "LUNAR TẾT"}) {
				t.Fatalf("execution evidence %q", inputLog)
			}
			receipt := calls[1].Receipt
			if receipt == nil || !receipt.Success || receipt.Metadata["dataflow_dependency_provenance"] == "" || calls[1].Arguments != nil {
				t.Fatalf("authority/provenance/argument isolation failed: %+v", receipt)
			}
			actual, err := rt.MaterializeResult(ctx, session, calls[1].ResultHandle())
			if err != nil || actual["text"] != "LUNAR TẾT" {
				t.Fatal(actual, err)
			}
			if expected == nil {
				expected = actual
			} else if !reflect.DeepEqual(expected, actual) {
				t.Fatal("transport semantic divergence")
			}
			written, err := json.Marshal(calls[1])
			if err != nil {
				t.Fatal(err)
			}
			var replay ToolCall
			if err := json.Unmarshal(written, &replay); err != nil {
				t.Fatal(err)
			}
			if replay.Receipt.Metadata["dataflow_dependency_provenance"] == "" || replay.ResultHandle() != nil {
				t.Fatal("serialized observation lost provenance or reconstructed authority")
			}
			if _, err := rt.MaterializeResult(ctx, session, replay.ResultHandle()); err == nil {
				t.Fatal("replay minted a live reference")
			}
		})
	}
}

func TestCanonicalDataflowBatchRejectsEdgesBeforeRead(t *testing.T) {
	rt, manager, ctx := setupDataflow(t)
	calls := 0
	manager.Register(dataflowTool("web_search", "query", "string", map[string]string{"text": "string"}, func(context.Context, map[string]any) (string, error) {
		calls++
		return `{"text":"seen"}`, nil
	}))
	edges := map[string]map[string]DataflowInput{"b": {"query": {"a", "text"}}}
	wire := "!graph tx=test\nstep a: !search first\nstep b: !search \"\"\n>>>"
	if _, err := rt.ExecuteERTBGraphDataflow(ctx, "reject", wire, edges); err == nil || calls != 0 {
		t.Fatal("undeclared edge dispatched", err, calls)
	}
	if _, err := rt.ExecuteNativeDataflow(ctx, "reject", []ToolCall{{ID: "b", Name: "web_search"}, {ID: "a", Name: "web_search", Arguments: map[string]any{"query": "first"}}}, edges); err == nil || calls != 0 {
		t.Fatal("forward edge dispatched", err, calls)
	}
}

func TestCanonicalDataflowRevocationBetweenTransportSteps(t *testing.T) {
	rt, manager, ctx := setupDataflow(t)
	source := dataflowTool("read_file", "path", "string", map[string]string{"text": "string"}, func(context.Context, map[string]any) (string, error) {
		return `{"text":"protected"}`, nil
	})
	reads := 0
	sink := dataflowTool("inspect_data", "text", "string", nil, func(_ context.Context, args map[string]any) (string, error) {
		reads++
		if args["text"] != "public" {
			return "", fmt.Errorf("revoked source crossed boundary")
		}
		return "public", nil
	})
	manager.Register(source)
	manager.Register(sink)
	rt.SetRuntimeHooks(RuntimeHooks{AfterTool: func(_ string, call ToolCall) {
		if call.ID == "source" {
			manager.SetDisabledTools([]string{"read_file"})
		}
	}})
	edges := map[string]map[string]DataflowInput{"derived": {"text": {"source", "text"}}}
	out, err := rt.ExecuteNativeDataflow(ctx, "revoked", []ToolCall{{ID: "source", Name: "read_file", Arguments: map[string]any{"path": "memo.txt"}}, {ID: "derived", Name: "inspect_data"}, {ID: "independent", Name: "inspect_data", Arguments: map[string]any{"text": "public"}}}, edges)
	if err != nil || len(out) != 3 || !out[1].IsError || out[2].IsError || reads != 1 {
		t.Fatalf("results=%+v err=%v executions=%d", out, err, reads)
	}
}

func TestCanonicalDataflowResumeRejectsPreviousEpochHandle(t *testing.T) {
	rt, manager, ctx := setupDataflow(t)
	manager.Register(dataflowTool("read_file", "path", "string", map[string]string{"text": "string"}, func(context.Context, map[string]any) (string, error) {
		return `{"text":"owned"}`, nil
	}))
	root, dir := rt.GetConfig().WorkspaceRoot, t.TempDir()
	const session, request, contract = "resume-dataflow", "typed-dataflow-request", "canonical-read-v1"
	lease, err := ClaimDomainAttempt(root, dir, session, request, contract, false, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Close()
	oldCtx := WithDomainAttempt(ctx, lease)
	out, err := rt.ExecuteNativeDataflow(oldCtx, session, []ToolCall{{ID: "source", Name: "read_file", Arguments: map[string]any{"path": "memo.txt"}}}, nil)
	if err != nil || len(out) != 1 || out[0].ResultHandle() == nil {
		t.Fatal(out, err)
	}
	if err := lease.PrepareHandoff([]string{"continue reads"}, nil, contract); err != nil {
		t.Fatal(err)
	}
	lease.Close()
	advanced, err := ClaimDomainAttempt(root, dir, session, request, contract, true, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	defer advanced.Close()
	if _, err := rt.MaterializeResult(WithDomainAttempt(ctx, advanced), session, out[0].ResultHandle()); err == nil {
		t.Fatal("previous epoch handle restored")
	}
}

func FuzzSealedResultStrictParity(f *testing.F) {
	for _, seed := range []string{`{"text":"café"}`, `{"text":"line\r\n\"2\""}`, `{"te\u0078t":"a","text":"b"}`, `{"text":"\ud800"}`, "{\"text\":\"\xff\"}", "{\"text\":\"a\x00b\"}"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		if len(raw) > 1<<16 {
			return
		}
		ordinary, strong := ertb.DecodeToolArgumentObject(raw)
		optimized, err := decodeSealedResult(raw, map[string]string{"text": "string"})
		if (strong == nil) != (err == nil) || !reflect.DeepEqual(ordinary, optimized) {
			t.Fatalf("decoder mismatch: strict=%v fast=%v", strong, err)
		}
	})
}

func TestCanonicalDataflowHonorsExistingUnknownFence(t *testing.T) {
	rt, manager, ctx := setupDataflow(t)
	reads := 0
	manager.Register(dataflowTool("read_file", "path", "string", nil, func(context.Context, map[string]any) (string, error) {
		reads++
		return "read", nil
	}))
	const session = "unknown-dataflow"
	cfg := rt.GetConfig()
	if err := savePersistedUnknownOutcome(cfg.WorkspaceRoot, cfg.SessionDir, session, ResolveRequestID(ctx, session), "prior-operation", "write_file", "uncertain"); err != nil {
		t.Fatal(err)
	}
	_, err := rt.ExecuteNativeDataflow(ctx, session, []ToolCall{{ID: "read", Name: "read_file", Arguments: map[string]any{"path": "memo.txt"}}}, nil)
	if err == nil || !strings.Contains(err.Error(), "UNKNOWN_OUTCOME") || reads != 0 {
		t.Fatalf("UNKNOWN fence state err=%v reads=%d", err, reads)
	}
}
