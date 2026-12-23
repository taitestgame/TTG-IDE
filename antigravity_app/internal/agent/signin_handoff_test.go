package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"ttgide/internal/capabilities"
	"ttgide/internal/capabilities/tools/terminal"
	projectcontext "ttgide/internal/context"
	"ttgide/internal/storage/sqlite"
)

func TestSetupOriginDistinguishesRuntimePrerequisite(t *testing.T) {
	calls := []ToolCall{{Name: "read_file", Result: "Use your [service](https://service.example.test) account here.\nYou need [runtime](https://runtime.example.test) and an account.", Receipt: &ExecutionReceipt{Verified: true, Success: true}}}
	if got := signInOrigin("Install https://source.example.test/a/b.git and let me log in", calls); got != "https://service.example.test/" {
		t.Fatal(got)
	}
}

func TestSignInFromSetupFailure(t *testing.T) {
	for _, mode := range []string{"ready", "decline", "disabled", "ambiguous", "no-request", "unknown", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			m := capabilities.NewManager()
			for _, name := range []string{"browser_control", "ask_question"} {
				m.Register(capabilities.Tool{Definition: capabilities.ToolDefinition{Name: name}})
			}
			h := NewAgentRuntime(nil, m, nil, nil)
			h.SetPermissionMode("full")
			if mode == "disabled" {
				m.SetDisabledTools([]string{"browser_control"})
			}
			doc := "24 | A free [site](https://login.example.test/path?x=1) account"
			if mode == "ambiguous" {
				doc += " and https://other.example.test/ account"
			}
			calls := []ToolCall{{Name: "read_file", Result: doc, Receipt: &ExecutionReceipt{Verified: true, Success: true}}, {Name: "run_command", IsError: true, Result: "doctor: auth file missing", Receipt: &ExecutionReceipt{Outcome: capabilities.OutcomeObserved}}}
			if mode == "unknown" {
				calls[1].Receipt.Outcome = capabilities.OutcomeUnknown
			}
			prompt := "Cài dự án. Nếu cần đăng nhập thì để tôi tự đăng nhập, sau đó tiếp tục."
			if mode == "no-request" {
				prompt = "read project"
			}
			opens, asks := 0, 0
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			ctx = context.WithValue(ctx, nativeApprovalTimeKey{}, &nativeApprovalTime{executionDeadline: time.Now().Add(time.Minute)})
			ctx = WithLocalSignIn(ctx, func(site string) error {
				opens++
				if site != "https://login.example.test/" {
					t.Fatal(site)
				}
				return nil
			})
			ctx = WithQuestionResponder(ctx, func(ctx context.Context, q string, options []string, custom bool) (string, error) {
				asks++
				if custom || strings.Contains(q, "?x=") {
					t.Fatal(q)
				}
				if mode == "cancel" {
					cancel()
				}
				if mode == "decline" {
					return options[1], nil
				}
				return options[0], nil
			})
			var s signInHandoff
			msg, err := s.offer(ctx, h, prompt, calls)
			if mode == "cancel" {
				if err == nil || opens != 0 {
					t.Fatal(msg, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "ready":
				if opens != 1 || asks != 2 || !strings.Contains(msg, "does not prove") {
					t.Fatal(opens, asks, msg)
				}
			case "decline", "ambiguous":
				if opens != 0 || asks != 1 {
					t.Fatal(opens, asks)
				}
			default:
				if opens+asks != 0 {
					t.Fatal(opens, asks)
				}
			}
			if next, _ := s.offer(ctx, h, prompt, calls); next != "" {
				t.Fatal("duplicate")
			}
		})
	}
}
func TestVibeLoginAfterRealCommandFailure(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows process fixture")
	}
	root := t.TempDir()
	db, err := sqlite.Open(filepath.Join(root, "ttgide.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		body, _ := io.ReadAll(r.Body)
		delta := map[string]any{"role": "assistant"}
		finish := "stop"
		if requests.Add(1) == 1 {
			args, _ := json.Marshal(map[string]any{"command": "Write-Output 'auth file missing'; exit 2", "wait_ms": 10000})
			delta["tool_calls"] = []any{map[string]any{"index": 0, "id": "call_check", "type": "function", "function": map[string]string{"name": "run_command", "arguments": string(args)}}}
			finish = "tool_calls"
		} else {
			if !strings.Contains(string(body), "User reports completing manual") {
				t.Error("handoff did not reach model")
			}
			delta["content"] = "Manual step acknowledged. Application status pending."
		}
		data, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finish}}})
		fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", data)
	}))
	defer server.Close()
	manager := capabilities.NewManager()
	terminal.RegisterRunCommandTool(manager, root)
	for _, n := range []string{"ask_question", "browser_control"} {
		manager.Register(capabilities.Tool{Definition: capabilities.ToolDefinition{Name: n}})
	}
	rt := NewAgentRuntime(projectcontext.NewEngine(root, nil), manager, nil, nil)
	rt.SetPermissionMode("full")
	cfg := DefaultAgentRuntimeConfig()
	cfg.WorkspaceRoot, cfg.BaseURL, cfg.Model, cfg.APIKey = root, server.URL, "fixture-model", "fixture-key"
	cfg.MaxTurns = 4
	rt.SetConfig(cfg)
	ctx := WithNativeInteractiveApproval(WithNativeCodingEntry(t.Context()))
	ctx = capabilities.WithDeveloperExecution(ctx, capabilities.DeveloperExecutionGrant{Workspace: root, Life: t.Context()})
	grant := NewHostTaskGrant("trusted_developer_workspace", []ActionCapability{CapProjectWrite, CapCommandExec}, nil)
	grant.AllowAllWorkspaceTargets = true
	ctx = WithHostTaskGrant(ctx, grant)
	asked, opened := 0, 0
	ctx = WithQuestionResponder(ctx, func(ctx context.Context, q string, opts []string, custom bool) (string, error) {
		asked++
		return opts[0], nil
	})
	ctx = WithLocalSignIn(ctx, func(site string) error { opened++; return nil })
	plan, err := RunNativeSession(ctx, db.Conn(), rt, "vibe-handoff-fixture", "", "Set up the application. I will sign in at https://example.test/ when required.", "", nil, cfg)
	if err != nil || plan == nil || plan.UnknownOutcome || opened != 1 || asked != 2 {
		if plan != nil {
			for _, c := range plan.ToolCalls {
				t.Logf("%s %v %.240s", c.Name, c.IsError, c.Result)
			}
		}
		t.Fatalf("handoff opened=%d asked=%d err=%v", opened, asked, err)
	}
}
