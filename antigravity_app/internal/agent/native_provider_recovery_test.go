package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"ttgide/internal/capabilities"
	fsTool "ttgide/internal/capabilities/tools/fs"
	projectcontext "ttgide/internal/context"
	nh "ttgide/internal/nextharness"
	"ttgide/internal/storage/sqlite"
)

func TestNativeWorkerRequestsCorrectedStructuredCallAfterTextDirective(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []map[string]any
			Tools    []map[string]any
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Tools) == 0 {
			t.Errorf("worker must keep the same tool contract: %v", err)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		write := func(delta map[string]any, finish any) {
			payload, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finish}}})
			fmt.Fprintf(w, "data: %s\n\n", payload)
		}
		if requests.Add(1) == 1 {
			write(map[string]any{"role": "assistant", "content": "Inspecting.\n<｜DSML｜ calls>\n<｜DSML｜ invoke name=\"read_file\">"}, nil)
			write(map[string]any{}, "stop")
		} else {
			if history := fmt.Sprint(req.Messages); strings.Contains(history, "DSML") || !strings.Contains(history, "native structured tool call") {
				t.Errorf("retry leaked the rejected directive or omitted the correction: %s", history)
			}
			write(map[string]any{"role": "assistant", "tool_calls": []any{
				map[string]any{"index": 0, "id": "read-corrected", "type": "function",
					"function": map[string]any{"name": "read_file", "arguments": "{\"path\":\"memo.txt\"}"}},
			}}, nil)
			write(map[string]any{}, "tool_calls")
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer server.Close()
	root := t.TempDir()
	rt := NewAgentRuntime(projectcontext.NewEngine(root, nil), capabilities.NewManager(), nil, nil)
	cfg := DefaultAgentRuntimeConfig()
	cfg.WorkspaceRoot, cfg.BaseURL, cfg.Model, cfg.APIKey = root, server.URL, "fixture-model", "fixture-key"
	cfg.MaxTurns = 4
	model := &nativeSessionModel{host: rt, cfg: cfg, session: "worker", privacySession: "parent"}
	history := []nh.Message{nh.Message("{\"role\":\"user\",\"content\":\"Read memo.txt\"}")}
	tools := []nh.Message{nh.Message("{\"type\":\"function\",\"function\":{\"name\":\"read_file\",\"parameters\":{\"type\":\"object\"}}}")}
	payload, reason, err := model.Complete(t.Context(), history, tools)
	if err != nil || requests.Load() != 2 || reason != "tool_calls" || !strings.Contains(string(payload), "read-corrected") {
		t.Fatalf("expected only the corrected native call, requests=%d reason=%q response=%s error=%v", requests.Load(), reason, payload, err)
	}
}

func TestNativeVibeContinuesAfterBusyWriteTarget(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "index.html")
	release, err := lockWorkspaceTargets(root, []string{target})
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Messages []map[string]any }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("invalid request: %v", err)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		chunk := func(delta any, finish any) {
			data, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finish}}})
			fmt.Fprintf(w, "data: %s\n\n", data)
		}
		switch requests.Add(1) {
		case 1:
			chunk(map[string]any{"role": "assistant", "tool_calls": []any{
				map[string]any{"index": 0, "id": "write-index", "type": "function",
					"function": map[string]any{"name": "write_file", "arguments": `{"path":"index.html","content":"fixture"}`}},
			}}, nil)
			chunk(map[string]any{}, "tool_calls")
		case 2:
			found := false
			for _, msg := range req.Messages {
				if msg["tool_call_id"] == "write-index" && strings.Contains(fmt.Sprint(msg["content"]), "This write was not dispatched") {
					found = true
				}
			}
			if !found {
				t.Error("model did not receive the pre-dispatch conflict")
			}
			chunk(map[string]any{"role": "assistant", "content": "index.html is locked; no write occurred."}, nil)
			chunk(map[string]any{}, "stop")
		default:
			t.Error("unexpected extra model request")
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer server.Close()
	db, err := sqlite.Open(filepath.Join(root, "ttgide.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	manager := capabilities.NewManager()
	fsTool.RegisterWriteFileTool(manager, root)
	rt := NewAgentRuntime(projectcontext.NewEngine(root, nil), manager, nil, nil)
	rt.SetPermissionMode("full")
	cfg := DefaultAgentRuntimeConfig()
	cfg.WorkspaceRoot, cfg.BaseURL, cfg.Model, cfg.APIKey = root, server.URL, "fixture-model", "fixture-key"
	cfg.MaxTurns = 4
	cfg.Timeouts = RuntimeTimeoutPolicy{RequestSeconds: 5, TaskSeconds: 30}
	rt.SetConfig(cfg)
	ctx := WithHostTaskGrant(WithNativeCodingEntry(context.Background()), NewHostTaskGrant("vibe-busy-test", []ActionCapability{CapProjectRead, CapProjectWrite}, nil))
	plan, err := RunNativeSession(ctx, db.Conn(), rt, "vibe-busy-test", "", "Write index.html.", "", nil, cfg)
	if err != nil || plan == nil || plan.UnknownOutcome || requests.Load() != 2 || !strings.Contains(plan.Answer, "index.html is locked") {
		t.Fatalf("expected a recoverable conflict and honest answer, requests=%d, plan=%#v, err=%v", requests.Load(), plan, err)
	}
	if _, err := os.Stat(target); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("blocked write reached the target: %v", err)
	}
}

func TestWorkspaceTargetWaitAcquiresAfterRelease(t *testing.T) {
	root := t.TempDir()
	paths := []string{"locked.txt"}
	release, err := lockWorkspaceTargets(root, paths)
	if err != nil {
		t.Fatal(err)
	}
	unlocked := make(chan struct{})
	time.AfterFunc(120*time.Millisecond, func() {
		release()
		close(unlocked)
	})
	defer func() { <-unlocked }()
	acquired, err := waitForWorkspaceTargets(context.Background(), root, paths)
	if err != nil {
		t.Fatal(err)
	}
	acquired()
}

func TestNativeVibeApprovesNewFileTargetSeparately(t *testing.T) {
	for _, approveSecond := range []bool{true, false} {
		t.Run(fmt.Sprint(approveSecond), func(t *testing.T) {
			root := t.TempDir()
			db, err := sqlite.Open(filepath.Join(root, "ttgide.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				chunk := func(delta any, finish any) {
					data, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finish}}})
					fmt.Fprintf(w, "data: %s\n\n", data)
				}
				switch n := requests.Add(1); n {
				case 1, 2:
					name := []string{"main.py", "index.html"}[n-1]
					args, _ := json.Marshal(map[string]string{"path": name, "content": "fixture"})
					chunk(map[string]any{"role": "assistant", "tool_calls": []any{
						map[string]any{"index": 0, "id": fmt.Sprint(n), "type": "function",
							"function": map[string]string{"name": "write_file", "arguments": string(args)}},
					}}, "tool_calls")
				default:
					chunk(map[string]any{"role": "assistant", "content": "Changes inspected."}, "stop")
				}
				fmt.Fprint(w, "data: [DONE]\n\n")
			}))
			defer server.Close()
			manager := capabilities.NewManager()
			fsTool.RegisterWriteFileTool(manager, root)
			rt := NewAgentRuntime(projectcontext.NewEngine(root, nil), manager, nil, nil)
			rt.SetPermissionMode("full")
			var approvedTargets []string
			rt.SetTaskAuthorizationHandler(func(_ context.Context, req TaskAuthorizationRequest) (HostTaskGrant, bool, error) {
				if len(req.RequestedTargets) != 1 || len(req.RequestedCapabilities) != 1 || req.RequestedCapabilities[0] != CapProjectWrite {
					t.Fatalf("expected one exact path and only file-write permission, got %+v", req)
				}
				approvedTargets = append(approvedTargets, req.RequestedTargets[0])
				return NewHostTaskGrant("interactive_user_task_approval", req.RequestedCapabilities, req.RequestedTargets), req.RequestedTargets[0] == "main.py" || approveSecond, nil
			})
			cfg := DefaultAgentRuntimeConfig()
			cfg.WorkspaceRoot, cfg.BaseURL, cfg.Model, cfg.APIKey = root, server.URL, "fixture-model", "fixture-key"
			cfg.MaxTurns = 4
			cfg.Timeouts = RuntimeTimeoutPolicy{RequestSeconds: 5, TaskSeconds: 30}
			rt.SetConfig(cfg)
			ctx := WithNativeInteractiveApproval(WithNativeCodingEntry(context.Background()))
			plan, err := RunNativeSession(ctx, db.Conn(), rt, "vibe-two-files", "", "Write main.py and index.html.", "", nil, cfg)
			if err != nil || plan == nil || plan.UnknownOutcome || strings.Join(approvedTargets, ",") != "main.py,index.html" {
				t.Fatalf("expected two separate prompts and a settled turn, prompts=%v, plan=%#v, err=%v", approvedTargets, plan, err)
			}
			if _, err := os.Stat(filepath.Join(root, "main.py")); err != nil {
				t.Fatal(err)
			}
			_, err = os.Stat(filepath.Join(root, "index.html"))
			if (approveSecond && err != nil) || (!approveSecond && !errors.Is(err, os.ErrNotExist)) {
				t.Fatalf("index.html does not follow the second approval decision: %v", err)
			}
		})
	}
}

func TestNativeDesktopLaunchApprovalIsBoundToOneCall(t *testing.T) {
	root := t.TempDir()
	executables := []string{filepath.Join(root, "FirstApp.exe"), filepath.Join(root, "SecondApp.exe")}
	for _, path := range executables {
		if err := os.WriteFile(path, []byte("fixture application"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	db, err := sqlite.Open(filepath.Join(root, "ttgide.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		chunk := func(delta any, finish any) {
			body, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finish}}})
			fmt.Fprintf(w, "data: %s\n\n", body)
		}
		switch n := requests.Add(1); n {
		case 1, 2:
			args, _ := json.Marshal(map[string]string{"action": "launch_app", "app_name": executables[n-1]})
			chunk(map[string]any{"tool_calls": []any{map[string]any{
				"index": 0, "id": fmt.Sprint(n), "type": "function",
				"function": map[string]string{"name": "desktop_control", "arguments": string(args)},
			}}}, "tool_calls")
		default:
			chunk(map[string]any{"content": "Finished checking."}, "stop")
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer server.Close()

	manager := capabilities.NewManager()
	var launched, prompted []string
	manager.Register(capabilities.Tool{
		Definition: capabilities.ToolDefinition{Name: "desktop_control", Category: "desktop", Parameters: map[string]any{"type": "object"}},
		Handler: func(ctx context.Context, args map[string]any) (string, error) {
			launched = append(launched, filepath.Base(args["app_name"].(string)))
			capabilities.RecordToolEvidence(ctx, capabilities.ToolEvidence{
				Boundary: &capabilities.ExecutionBoundaryEvidence{Kind: "desktop_launch_app"},
				Process: &capabilities.ProcessEvidence{
					PID: 123, LifecycleState: capabilities.ProcessLifecycleVerified, WorkDir: root,
				},
			})
			return "Fixture launch completed", nil
		},
	})
	runtime := NewAgentRuntime(projectcontext.NewEngine(root, nil), manager, nil, nil)
	runtime.SetPermissionMode("full")
	runtime.SetTaskAuthorizationHandler(func(_ context.Context, req TaskAuthorizationRequest) (HostTaskGrant, bool, error) {
		if len(req.RequestedCapabilities) != 1 || req.RequestedCapabilities[0] != CapDesktopControl {
			t.Fatalf("unexpected capabilities: %+v", req)
		}
		if !strings.EqualFold(req.DesktopLaunchPath, req.DesktopLaunchApp) {
			t.Fatalf("prompt not bound to the executable: %+v", req)
		}
		prompted = append(prompted, filepath.Base(req.DesktopLaunchApp))
		return NewHostTaskGrant("fixture_launch", req.RequestedCapabilities, nil), filepath.Base(req.DesktopLaunchApp) == "FirstApp.exe", nil
	})
	cfg := DefaultAgentRuntimeConfig()
	cfg.WorkspaceRoot, cfg.BaseURL, cfg.Model, cfg.APIKey = root, server.URL, "fixture-model", "fixture-key"
	cfg.MaxTurns = 4
	runtime.SetConfig(cfg)
	ctx := WithNativeInteractiveApproval(WithQuestionResponder(t.Context(), func(context.Context, string, []string, bool) (string, error) {
		return "", errors.New("unexpected fallback question")
	}))
	_, err = RunNativeSession(ctx, db.Conn(), runtime, "asst_launch_fixture", "", "Open FirstApp and SecondApp after permission.", "", nil, cfg)
	if err != nil || strings.Join(prompted, ",") != "FirstApp.exe,SecondApp.exe" || strings.Join(launched, ",") != "FirstApp.exe" {
		t.Fatalf("launch approval leaked or was skipped: prompted=%v launched=%v err=%v", prompted, launched, err)
	}
}

func TestNativeProviderTimeoutRetryKeepsFinalRequest(t *testing.T) {
	cfg := DefaultAgentRuntimeConfig()
	model := nativeSessionModel{cfg: cfg, attempts: 2}
	model.cfg.MaxTurns = 4
	transport := &nativeProviderFailure{cause: &url.Error{Op: "Post", Err: &net.DNSError{IsTimeout: true}}}
	if _, ok := model.phaseRetryDelay(context.Background(), transport, true); !ok {
		t.Fatal("an incomplete transport attempt with room for both retry and synthesis should be eligible")
	}
	model.cfg.MaxTurns = 3
	if _, ok := model.phaseRetryDelay(context.Background(), transport, true); ok {
		t.Fatal("an exploratory retry must preserve the final request")
	}
	model.cfg.MaxTurns = 4
	if _, ok := model.phaseRetryDelay(context.Background(), &nativeProviderFailure{cause: &ProviderError{HTTPStatus: 429}}, true); ok {
		t.Fatal("a rate limit must remain governed by the provider limiter")
	}
}

func TestNativeRefusedFallbackPreservesPrimaryRateLimit(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		fmt.Fprint(w, `{"error":{"message":"fixture refused this request","code":"cache_only_cold"}}`)
	}))
	defer upstream.Close()
	local, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	fallbackURL := "http://" + local.Addr().String()
	if err := local.Close(); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	host := NewAgentRuntime(projectcontext.NewEngine(root, nil), capabilities.NewManager(), nil, nil)
	cfg := DefaultAgentRuntimeConfig()
	cfg.WorkspaceRoot, cfg.BaseURL, cfg.Model, cfg.APIKey = root, upstream.URL, "primary-model", "fixture-key"
	cfg.FallbackModels = []MultiAIConfig{{ID: "local-fallback", Model: "fallback-model", BaseURL: fallbackURL}}
	model := nativeSessionModel{host: host, cfg: cfg, session: "asst_rate_limit_fixture"}
	model.phaseRetried = true
	_, _, err = model.Complete(t.Context(), []nh.Message{nh.Message(`{"role":"user","content":"test"}`)}, nil)
	var rateLimit *providerRateLimitError
	if !errors.As(err, &rateLimit) || model.cfg.Model != cfg.Model || !strings.Contains(err.Error(), "fixture refused") {
		t.Fatalf("expected original failure and route, got model=%q error=%v", model.cfg.Model, err)
	}
}

func TestNativeRetryForRefusedLocalModelConnection(t *testing.T) {
	model := nativeSessionModel{cfg: DefaultAgentRuntimeConfig()}
	model.cfg.MaxTurns = 4
	dialFailure := func(ip string) error {
		return &nativeProviderFailure{cause: &url.Error{Op: "Post", Err: &net.OpError{
			Op: "dial", Addr: &net.TCPAddr{IP: net.ParseIP(ip), Port: 65282}, Err: syscall.Errno(10061),
		}}}
	}
	if delay, ok := model.phaseRetryDelay(context.Background(), dialFailure("127.0.0.1"), false); !ok || delay <= 0 {
		t.Fatal("refused local connection should receive a bounded delayed retry")
	}
	if _, ok := model.phaseRetryDelay(context.Background(), dialFailure("192.0.2.1"), false); ok {
		t.Fatal("remote connection refusals are outside the local bridge retry rule")
	}
	model.phaseRetried = true
	if _, ok := model.phaseRetryDelay(context.Background(), dialFailure("127.0.0.1"), false); ok {
		t.Fatal("the retry must be bounded")
	}
}

func TestResponsesModelProbeUsesResponsesEndpoint(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Method != http.MethodPost || r.URL.Path != "/v1/responses" {
			t.Errorf("unexpected probe endpoint %s %s", r.Method, r.URL.Path)
		}
		var request struct {
			Stream bool `json:"stream"`
			Tools  []struct{ Name string }
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || !request.Stream ||
			len(request.Tools) != 1 || request.Tools[0].Name != "ping_check" {
			t.Errorf("unexpected Responses probe request: %+v, %v", request, err)
		}
		if r.URL.Query().Has("limited") {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, `data: {"type":"response.completed","response":{"id":"fixture","output":[{"id":"fc_check","type":"function_call","call_id":"ping-1","name":"ping_check","arguments":"{\"value\":\"ok\"}"}],"usage":{"input_tokens":20,"output_tokens":10,"total_tokens":30}}}`+"\n\n")
	}))
	defer server.Close()
	cfg := DefaultAgentRuntimeConfig()
	cfg.BaseURL, cfg.Model, cfg.APIKey = server.URL+"/v1/responses", "fixture-model", "fixture-key"
	result := ProbeModelInference(context.Background(), cfg, nil)
	if !result.Reachable || !result.SupportsTools || !result.SupportsUsage || result.TotalTokens != 30 || requests.Load() != 1 {
		t.Fatalf("Responses probe failed: %+v, requests=%d", result, requests.Load())
	}
	cfg.BaseURL += "?limited=1"
	limited := ProbeModelInference(context.Background(), cfg, nil)
	if limited.Reachable || limited.Error == "" || requests.Load() != 2 {
		t.Fatalf("rate-limited probe must stop after one attempt: %+v, requests=%d", limited, requests.Load())
	}
}

func TestNativeProviderTimeoutRecoversAfterCommittedToolResult(t *testing.T) {
	t.Run("retry same model", func(t *testing.T) { exerciseProviderRecovery(t, false) })
	t.Run("switch to configured model", func(t *testing.T) { exerciseProviderRecovery(t, true) })
}

func exerciseProviderRecovery(t *testing.T, switchRoute bool) {
	t.Helper()
	var attempts, reads, retractions atomic.Int32
	var switches atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Model    string           `json:"model"`
			Messages []map[string]any `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("unexpected model request: %v", err)
		}
		attempt := attempts.Add(1)
		want := "fixture-model"
		if switchRoute && attempt == 3 {
			want = "recovery-model"
		}
		if req.Model != want {
			t.Errorf("attempt %d: model %q, want %q", attempt, req.Model, want)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		writeChunk := func(delta any, finish any) {
			p, _ := json.Marshal(map[string]any{"id": fmt.Sprintf("reply-%d", attempt), "object": "chat.completion.chunk", "choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finish}}})
			fmt.Fprintf(w, "data: %s\n\n", p)
		}
		toolCall := func(id string) map[string]any {
			return map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"index": 0, "id": id, "type": "function", "function": map[string]any{"name": "list_dir", "arguments": `{"path":"."}`}}}}
		}
		switch attempt {
		case 1:
			writeChunk(toolCall("list-first"), nil)
			writeChunk(map[string]any{}, "tool_calls")
		case 2:
			if switchRoute {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			writeChunk(map[string]any{"role": "assistant", "content": "uncommitted attempt"}, nil)
			writeChunk(toolCall("never-dispatch"), nil)
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			return
		case 3:
			count := 0
			for _, msg := range req.Messages {
				if msg["role"] == "tool" && msg["tool_call_id"] == "list-first" && strings.Contains(fmt.Sprint(msg["content"]), "inventory-marker") {
					count++
				}
				if strings.Contains(fmt.Sprint(msg), "uncommitted attempt") || strings.Contains(fmt.Sprint(msg), "never-dispatch") {
					t.Error("failed response was included in replay history")
				}
			}
			if count != 1 {
				t.Errorf("verified tool result replayed %d times", count)
			}
			writeChunk(map[string]any{"role": "assistant", "content": "Found inventory-marker."}, nil)
			writeChunk(map[string]any{}, "stop")
		default:
			t.Errorf("unexpected attempt %d", attempt)
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer server.Close()
	root := t.TempDir()
	db, err := sqlite.Open(filepath.Join(root, "ttgide.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	manager := capabilities.NewManager()
	manager.Register(capabilities.Tool{Definition: capabilities.ToolDefinition{
		Name: "list_dir", Category: "file", Description: "List directory contents", Effects: []capabilities.EffectKind{capabilities.EffectRead},
		Parameters: map[string]any{"type": "object", "properties": map[string]any{"path": map[string]any{"type": "string"}}},
	}, Handler: func(context.Context, map[string]any) (string, error) {
		reads.Add(1)
		return "inventory-marker", nil
	}})
	rt := NewAgentRuntime(projectcontext.NewEngine(root, nil), manager, nil, func(event AgentEvent) {
		if event.Type == "response_retracted" {
			retractions.Add(1)
		}
		if event.Type == "model_rotated" {
			switches.Add(1)
		}
	})
	cfg := DefaultAgentRuntimeConfig()
	cfg.WorkspaceRoot, cfg.BaseURL, cfg.Model, cfg.APIKey = root, server.URL, "fixture-model", "fixture-key"
	if switchRoute {
		cfg.RecoverProviderInPlace = true
		cfg.FallbackModels = []MultiAIConfig{{ID: "recovery-provider", Model: "recovery-model", BaseURL: server.URL, APIKey: "fixture-key"}}
	}
	// The second response deliberately waits for cancellation. Allow enough
	// time for the first and third local responses under race instrumentation.
	cfg.Timeouts = RuntimeTimeoutPolicy{RequestSeconds: 3, TaskSeconds: 60}
	cfg.MaxTurns = 5
	// Keep enough time for a retry outside the reserved final synthesis window.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	plan, err := RunNativeSession(WithNativeCodingEntry(ctx), db.Conn(), rt, "recovery-test", "", "List the workspace.", "", nil, cfg)
	if err != nil || plan == nil || plan.ProviderFailure != nil || plan.UnknownOutcome || !strings.Contains(plan.Answer, "inventory-marker") {
		t.Fatalf("recovery failed: %#v, err=%v", plan, err)
	}
	var wantSwitches, wantRetractions int32 = 0, 1
	if switchRoute {
		wantSwitches, wantRetractions = 1, 0
	}
	if attempts.Load() != 3 || reads.Load() != 1 || retractions.Load() != wantRetractions || switches.Load() != wantSwitches {
		t.Fatalf("attempts=%d, reads=%d, retractions=%d, switches=%d", attempts.Load(), reads.Load(), retractions.Load(), switches.Load())
	}
}

func TestNativeConversationImportsExplicitHandoffWithoutDuplicatingUserTurn(t *testing.T) {
	const session = "sess_handoff_fixture"
	const handoff = "The release identifier is SEED-781."
	const prompt = "What did we decide earlier?"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Messages []struct{ Role, Content string }
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("decode provider request: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var seed, current int
		for _, message := range request.Messages {
			if message.Role == "user" {
				seed += strings.Count(message.Content, handoff)
				current += strings.Count(message.Content, prompt)
			}
		}
		if seed != 1 || current != 1 {
			t.Errorf("handoff count = %d and current request count = %d, want 1 each", seed, current)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"SEED-781\"},\"finish_reason\":null}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer server.Close()

	root := t.TempDir()
	db, err := sqlite.Open(filepath.Join(root, "ttgide.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.SaveSession(session, "Continuation", root); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveMessage("handoff_"+session, session, "user", handoff, ""); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveMessage("pending-user-message", session, "user", prompt, ""); err != nil {
		t.Fatal(err)
	}

	runtime := NewAgentRuntime(projectcontext.NewEngine(root, nil), capabilities.NewManager(), nil, nil)
	cfg := DefaultAgentRuntimeConfig()
	cfg.WorkspaceRoot, cfg.BaseURL, cfg.APIKey, cfg.Model = root, server.URL, "fixture-key", "fixture-model"
	cfg.MaxTurns = 1
	plan, err := RunNativeSession(t.Context(), db.Conn(), runtime, session, "", prompt, "", nil, cfg)
	if err != nil || plan == nil || !strings.Contains(plan.Answer, "SEED-781") {
		t.Fatalf("handoff turn failed: %+v, %v", plan, err)
	}
}

func TestNativeFinalToolRequestDoesNotDispatchOrDumpDiscovery(t *testing.T) {
	root := t.TempDir()
	var requests, dispatches atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Tools []json.RawMessage }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		n := requests.Add(1)
		if (n == 1) != (len(req.Tools) > 0) {
			t.Errorf("unexpected tools in request %d: %d", n, len(req.Tools))
		}
		w.Header().Set("Content-Type", "text/event-stream")
		id := fmt.Sprintf("discovery-%d", n)
		fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"tool_calls\":[{\"index\":0,\"id\":%q,\"type\":\"function\",\"function\":{\"name\":\"list_mcp_tools\",\"arguments\":\"{}\"}}]},\"finish_reason\":null}]}\n\n", id)
		fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer server.Close()
	db, err := sqlite.Open(filepath.Join(root, "ttgide.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	manager := capabilities.NewManager()
	manager.Register(capabilities.Tool{
		Definition: capabilities.ToolDefinition{Name: "list_mcp_tools", Effects: []capabilities.EffectKind{capabilities.EffectRead}},
		Handler: func(context.Context, map[string]any) (string, error) {
			dispatches.Add(1)
			return `{"tools":["fixture_catalog_entry"]}`, nil
		},
	})
	rt := NewAgentRuntime(projectcontext.NewEngine(root, nil), manager, nil, nil)
	cfg := DefaultAgentRuntimeConfig()
	cfg.WorkspaceRoot, cfg.BaseURL, cfg.APIKey, cfg.Model = root, server.URL, "fixture-key", "fixture-model"
	cfg.MaxTurns = 2
	plan, err := RunNativeSession(t.Context(), db.Conn(), rt, "asst_final_fixture", "", "Hãy tìm dữ liệu và báo cáo kết quả cho tôi.", "", nil, cfg)
	if err != nil || plan == nil || plan.TaskStatus != TaskStatePartial || plan.StopReason != "INVALID_FINAL_TOOL_CALL" ||
		!strings.Contains(plan.Answer, "tác vụ vẫn chưa hoàn tất") || strings.Contains(plan.Answer, "fixture_catalog_entry") ||
		requests.Load() != 2 || dispatches.Load() != 1 {
		t.Fatalf("final synthesis: requests=%d dispatches=%d plan=%+v err=%v", requests.Load(), dispatches.Load(), plan, err)
	}
}

func TestNativePartialEvidenceDistinguishesObservedProcessFromUnknownEffect(t *testing.T) {
	runtime := NewAgentRuntime(projectcontext.NewEngine(t.TempDir(), nil), capabilities.NewManager(), nil, nil)
	calls := []ToolCall{
		{Result: `{"tools":[{"name":"catalog_only"}]}`, Receipt: &ExecutionReceipt{
			CanonicalID: "tool_search", Success: true, Verified: true, Outcome: capabilities.OutcomeNoEffect,
		}},
		{Result: "Configured MCP servers", Receipt: &ExecutionReceipt{
			CanonicalID: "list_mcp_tools", Success: true, Verified: true, Outcome: capabilities.OutcomeNoEffect,
		}},
		{Result: "[FILE] old-run.stderr.log", Receipt: &ExecutionReceipt{
			CanonicalID: "list_dir", Success: true, Verified: true, Outcome: capabilities.OutcomeNoEffect,
		}},
		{Result: "fixture HTTP 200", Receipt: &ExecutionReceipt{
			CanonicalID: "run_command", Success: true, Outcome: capabilities.OutcomeObserved,
			Metadata: map[string]string{"process_exit_verified": "true"},
		}},
		{Result: "unconfirmed change", Receipt: &ExecutionReceipt{
			CanonicalID: "run_command", Success: true, Outcome: capabilities.OutcomeUnknown,
			Metadata: map[string]string{"process_exit_verified": "true"},
		}},
	}
	evidence := runtime.nativePartialEvidence("partial-process-fixture", calls)
	if !strings.Contains(evidence, "fixture HTTP 200") || !strings.Contains(evidence, "side effects unverified") ||
		strings.Contains(evidence, "unconfirmed change") || strings.Contains(evidence, "catalog_only") ||
		strings.Contains(evidence, "Configured MCP servers") || strings.Contains(evidence, "old-run.stderr.log") ||
		!strings.Contains(evidence, "Directory listing is available in the tool details.") {
		t.Fatalf("unexpected partial evidence: %q", evidence)
	}
}
func TestNativeOpenAICompatibleHTTPAndStreamingContracts(t *testing.T) {
	for _, tc := range []struct {
		status int
		label  string
		retry  bool
	}{
		{400, "invalid request", false}, {401, "provider configuration", false}, {403, "provider configuration", false},
		{429, "", true}, {500, "", true}, {502, "", true}, {503, "", true},
	} {
		t.Run(fmt.Sprintf("HTTP_%d", tc.status), func(t *testing.T) {
			var count atomic.Int32
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				attempt := count.Add(1)
				if attempt == 1 || !tc.retry {
					if tc.status == 429 {
						w.Header().Set("Retry-After", "1")
					}
					w.WriteHeader(tc.status)
					fmt.Fprint(w, "{\"error\":{\"message\":\"fixture rejected request\"}}")
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, "data: {\"id\":\"ok\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"fixture pass\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
			}))
			defer provider.Close()
			cfg := DefaultAgentRuntimeConfig()
			cfg.BaseURL, cfg.APIKey, cfg.Model = provider.URL, "fixture-key", "provider-contract-fixture"
			cfg.FallbackModels = nil
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			start := time.Now()
			out, err := callOpenAICompatible(ctx, t.Name(), cfg, []map[string]any{{"role": "user", "content": "fixture"}}, nil, modelCallbacks{})
			if tc.retry {
				if err != nil || out == nil || count.Load() != 2 {
					t.Fatalf("bounded recovery failed: calls=%d err=%v", count.Load(), err)
				}
				if tc.status == 429 && time.Since(start) < time.Second {
					t.Fatal("retry was earlier than Retry-After")
				}
			} else {
				var providerErr *ProviderError
				if !errors.As(err, &providerErr) || providerErr.HTTPStatus != tc.status || classifyModelError(err).label != tc.label || count.Load() != 1 {
					t.Fatalf("terminal provider status classification failed: calls=%d err=%v", count.Load(), err)
				}
			}
			t.Logf("requests=%d elapsed_ms=%d", count.Load(), time.Since(start).Milliseconds())
		})
	}
	t.Run("FragmentedCompleteTool", func(t *testing.T) {
		provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"id\":\"fragment-1\",\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call-1\",\"type\":\"function\",\"function\":{\"name\":\"fixture_lookup\",\"arguments\":\"{\\\"key\\\":\"}}]},\"finish_reason\":null}]}\n\n")
			w.(http.Flusher).Flush()
			fmt.Fprint(w, "data: {\"id\":\"fragment-1\",\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"arguments\":\"\\\"value\\\"}\"}}]},\"finish_reason\":\"tool_calls\"}]}\n\ndata: [DONE]\n\n")
		}))
		defer provider.Close()
		cfg := DefaultAgentRuntimeConfig()
		cfg.BaseURL, cfg.APIKey, cfg.Model = provider.URL, "fixture-key", "provider-contract-fixture"
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		out, err := callOpenAICompatible(ctx, t.Name(), cfg, []map[string]any{{"role": "user", "content": "fixture"}}, nil, modelCallbacks{})
		if err != nil || out == nil || len(out.ToolCalls) != 1 {
			t.Fatalf("fragment assembly failed: %v", err)
		}
		if out.ToolCalls[0].Name != "fixture_lookup" || out.ToolCalls[0].Arguments["key"] != "value" {
			t.Fatal("fragmented tool identity or arguments changed")
		}
	})
	t.Run("MalformedAfterFinalPrefix", func(t *testing.T) {
		provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"prefix\"}}]}\n\n")
			fmt.Fprint(w, "data: {\"broken\":\n\n")
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"untrusted suffix\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		}))
		defer provider.Close()
		cfg := DefaultAgentRuntimeConfig()
		cfg.BaseURL, cfg.APIKey, cfg.Model = provider.URL, "fixture-key", "provider-contract-fixture"
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		ctx = context.WithValue(ctx, nativeFinalResponseKey{}, true)
		out, err := callOpenAICompatible(ctx, t.Name(), cfg, []map[string]any{{"role": "user", "content": "fixture"}}, nil, modelCallbacks{})
		var failure *ProviderError
		if !errors.As(err, &failure) || failure.ProviderStatus != "INVALID_STREAM" || out == nil || out.ContentText != "prefix" || len(out.ToolCalls) != 0 {
			t.Fatalf("corrupt synthesis did not preserve only the earlier prefix: out=%+v err=%v", out, err)
		}
	})
	for _, tc := range []struct{ name, wire string }{
		{"malformed", "data: {\"broken\":\n\ndata: [DONE]\n\n"},
		{"disconnect_partial_tool", "data: {\"id\":\"incomplete\",\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"bad\",\"type\":\"function\",\"function\":{\"name\":\"fixture_lookup\",\"arguments\":\"{\\\"key\\\":\"}}]},\"finish_reason\":null}]}\n\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, tc.wire)
				w.(http.Flusher).Flush()
			}))
			defer provider.Close()
			cfg := DefaultAgentRuntimeConfig()
			cfg.BaseURL, cfg.APIKey, cfg.Model = provider.URL, "fixture-key", "provider-contract-fixture"
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			out, err := callOpenAICompatible(ctx, t.Name(), cfg, []map[string]any{{"role": "user", "content": "fixture"}}, nil, modelCallbacks{})
			if err == nil || (out != nil && len(out.ToolCalls) != 0) {
				t.Fatalf("failed stream accepted: err=%v output=%+v", err, out)
			}
		})
	}
}
