package audit_phase0_test

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ttgide/internal/agent"
	"ttgide/internal/agent/billing"
	"ttgide/internal/assistant/artifacts"
	"ttgide/internal/assistant/disclosure"
	"ttgide/internal/assistant/prompt"
	"ttgide/internal/capabilities"
	"ttgide/internal/capabilities/tools/desktop"
	"ttgide/internal/capabilities/tools/fs"
	"ttgide/internal/capabilities/tools/terminal"
	tfContext "ttgide/internal/context"
	"ttgide/internal/modelrouter"
	"ttgide/internal/skills"
)

func writeSSECompletion(w http.ResponseWriter, id, content string, promptTok, compTok int, includeUsage bool) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("x-request-id", "hdr-"+id)
	flusher, _ := w.(http.Flusher)
	if content != "" {
		chunk := map[string]any{
			"id": id,
			"choices": []map[string]any{
				{"index": 0, "delta": map[string]any{"role": "assistant", "content": content}},
			},
		}
		b, _ := json.Marshal(chunk)
		_, _ = fmt.Fprintf(w, "data: %s\n\n", b)
	}
	fin := map[string]any{
		"id": id,
		"choices": []map[string]any{
			{"index": 0, "delta": map[string]any{}, "finish_reason": "stop"},
		},
	}
	if includeUsage {
		fin["usage"] = map[string]any{
			"prompt_tokens":     promptTok,
			"completion_tokens": compTok,
			"total_tokens":      promptTok + compTok,
		}
	}
	b, _ := json.Marshal(fin)
	_, _ = fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", b)
	if flusher != nil {
		flusher.Flush()
	}
}

func newLocalEngine(ws string) *tfContext.Engine {
	return tfContext.NewEngine(ws, tfContext.NewMemoryManager(ws))
}

func newLocalRuntimeConfig(ws, baseURL string) agent.AgentRuntimeConfig {
	cfg := agent.DefaultAgentRuntimeConfig()
	cfg.WorkspaceRoot = ws
	cfg.SessionDir = filepath.Join(ws, ".ttgide", "sessions")
	cfg.ProviderID = "openai"
	cfg.ProviderName = "openai"
	cfg.BaseURL = baseURL
	cfg.APIKey = "local-test-key"
	cfg.Model = "gpt-4o-mini"
	cfg.ERTBCanaryEnabled = true
	cfg.ERTBToolTransport = "text"
	cfg.LocalOnly = true
	cfg.MaxTurns = 16
	return cfg
}

// =============================================================================
// BUG-01: Global Token Budget Overshoot, Missing Usage Refund, & Schema/Output Omission
// =============================================================================
func TestPhase0_BUG01_GlobalTokenBudgetAndMissingUsage(t *testing.T) {
	t.Run("Overshoot_Budget100_Reserve80_Actual120", func(t *testing.T) {
		acc := billing.NewUsageAccumulator(billing.DefaultCostTable())
		rootID := "task_bug01_overshoot"
		acc.SetTaskBudget(rootID, 100)

		resID, used, reserved, limit, err := acc.ReserveTaskBudget(rootID, 80)
		if err != nil {
			t.Fatalf("unexpected reserve error: %v", err)
		}
		t.Logf("Pre-call reservation admitted: used=%d reserved=%d limit=%d", used, reserved, limit)

		acc.RecordEventWithReservation(billing.UsageRecord{
			CorrelationID: "corr_bug01_1",
			RootTaskID:    rootID,
			SessionID:     rootID,
			CallerRole:    "assistant",
			Model:         "gpt-4o-mini",
			UsageProvided: true,
			InputTokens:   70,
			OutputTokens:  50,
			TotalTokens:   120,
		}, resID)

		got := acc.TotalsByRootTask(rootID)
		status := acc.TaskBudgetStatus(rootID)
		// Phase 1 Architect semantics: never clip confirmed provider usage (TotalTokens=120),
		// explicitly record overshoot (BudgetOvershootTokens=20, ReservationOvershootTokens=40),
		// and block the next reservation.
		if got.TotalTokens != 120 || status.BudgetOvershootTokens != 20 || status.ReservationOvershootTokens != 40 || !status.Exceeded {
			t.Errorf("[BUG-01a] Expected truthful confirmed TotalTokens=120 with BudgetOvershoot=20, ReservationOvershoot=40, Exceeded=true; got tot=%+v status=%+v", got, status)
		}
		if _, _, _, _, nextErr := acc.ReserveTaskBudget(rootID, 1); nextErr == nil {
			t.Errorf("[BUG-01a] Expected subsequent reservation to be blocked after overshoot")
		}
	})

	t.Run("MissingUsage_RefundsReservationToZeroAllowingUnboundedCalls", func(t *testing.T) {
		acc := billing.NewUsageAccumulator(billing.DefaultCostTable())
		rootID := "task_bug01_missing_usage"
		acc.SetTaskBudget(rootID, 100)

		admittedCalls := 0
		for i := 1; i <= 5; i++ {
			resID, _, _, _, err := acc.ReserveTaskBudget(rootID, 80)
			if err != nil {
				break
			}
			admittedCalls++
			acc.RecordEventWithReservation(billing.UsageRecord{
				CorrelationID: fmt.Sprintf("corr_missing_%d", i),
				RootTaskID:    rootID,
				SessionID:     rootID,
				CallerRole:    "assistant",
				Model:         "gemini-2.5-flash",
				UsageProvided: false,
			}, resID)
		}
		tot := acc.TotalsByRootTask(rootID)
		remReserved := acc.ReservedByRootTask(rootID)
		// Phase 1 Architect semantics: estimated tokens must NOT pollute confirmed TotalTokens (must stay 0),
		// while UncertainTokens retains conservative fallback (80) so EffectiveTokens()=80 blocks calls 2..5.
		if admittedCalls > 1 || tot.TotalTokens != 0 || tot.UncertainTokens != 80 || tot.EffectiveTokens() != 80 || remReserved != 0 {
			t.Errorf("[BUG-01b] Missing usage reconciliation invalid: admitted=%d (want 1), ConfirmedTotal=%d (want 0), Uncertain=%d (want 80), Reserved=%d (want 0), MissingUsageCalls=%d",
				admittedCalls, tot.TotalTokens, tot.UncertainTokens, remReserved, tot.MissingUsageCalls)
		}
	})

	t.Run("ToolSchemasAndMaxOutputTokensOmittedFromPreHTTPReservation", func(t *testing.T) {
		ws := t.TempDir()
		var httpCount atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			httpCount.Add(1)
			writeSSECompletion(w, "c1", "Done.", 2600, 600, true)
		}))
		defer srv.Close()

		ce := newLocalEngine(ws)
		cm := capabilities.NewManager()
		cm.Register(capabilities.Tool{
			Definition: capabilities.ToolDefinition{
				Name:        "heavy_schema_tool",
				Description: strings.Repeat("Detailed schema specification for complex enterprise workflow parameters. ", 80),
				Category:    "custom",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"payload": map[string]any{"type": "string", "description": strings.Repeat("schema field docs ", 120)},
					},
				},
			},
			Handler: func(_ context.Context, _ map[string]any) (string, error) { return "ok", nil },
		})

		rt := agent.NewAgentRuntime(ce, cm, nil, nil)
		rt.SetPermissionMode("full")
		acc := billing.NewUsageAccumulator(billing.DefaultCostTable())
		rt.SetUsageAccumulator(acc)

		rootID := "assistant_bug01_schema"
		// Messages alone are ~700 estimated tokens (< 1500), whereas native tool schemas (~2,200 tokens) + MaxOutputTokens(2048) > 4,900 tokens!
		acc.SetTaskBudget(rootID, 1500)

		cfg := newLocalRuntimeConfig(ws, srv.URL+"/v1")
		cfg.ERTBToolTransport = "native"
		cfg.MaxOutputTokens = 2048

		ctx := agent.WithUsageAttribution(context.Background(), rootID, rootID, rootID, "assistant")
		_, _ = rt.ExecuteWithSystemAndConfig(ctx, rootID, "System", "Check status", nil, cfg)

		if httpCount.Load() > 0 {
			t.Errorf("[REPRODUCED BUG-01c] Outgoing HTTP request fired (%d call) despite >2,200-token tool schema + MaxOutputTokens=2048 exceeding task budget=1500; actual recorded=%d",
				httpCount.Load(), acc.TotalsByRootTask(rootID).TotalTokens)
		}
	})
}

// =============================================================================
// BUG-02: Rate Limiter & Usage Accounting Bypassed on Per-HTTP Retries / Schema Adaptation
// =============================================================================
func TestPhase0_BUG02_PerAttemptRateLimitAndUsageAccounting(t *testing.T) {
	agent.ResetProviderRateLimiterForTest()
	ws := t.TempDir()

	var httpAttempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := httpAttempts.Add(1)
		if n == 1 {
			// Trigger HTTP 400 stream_options adaptation retry inside callOpenAICompatible
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"Unsupported parameter: stream_options"}}`))
			return
		}
		writeSSECompletion(w, "c_ok", "Recovered after internal HTTP 400 schema adaptation retry.", 150, 25, true)
	}))
	defer srv.Close()

	ce := newLocalEngine(ws)
	cm := capabilities.NewManager()
	rt := agent.NewAgentRuntime(ce, cm, nil, nil)
	rt.SetPermissionMode("full")
	acc := billing.NewUsageAccumulator(billing.DefaultCostTable())
	rt.SetUsageAccumulator(acc)

	rootID := "assistant_bug02_retries"
	cfg := newLocalRuntimeConfig(ws, srv.URL+"/v1")
	ctx := agent.WithUsageAttribution(context.Background(), rootID, rootID, rootID, "assistant")
	_, err := rt.ExecuteWithSystemAndConfig(ctx, rootID, "System", "Explain architecture", nil, cfg)
	if err != nil {
		t.Fatalf("unexpected execute error: %v", err)
	}

	gotHTTP := int(httpAttempts.Load())
	gotEvents := len(acc.Events())
	if gotHTTP != gotEvents {
		t.Errorf("[REPRODUCED BUG-02] Single Complete() made %d raw client.Do() HTTP attempts (HTTP 400 parameter adaptation + HTTP 200 OK), but UsageAccumulator recorded only %d event(s)",
			gotHTTP, gotEvents)
	}
}

// =============================================================================
// BUG-03: HasCompletionEvidence Basename Collision Across Directories
// =============================================================================
func TestPhase0_BUG03_HasCompletionEvidence_BasenameCollision(t *testing.T) {
	t.Run("DirectReceipt_FrontendVsBackendConfigGo", func(t *testing.T) {
		receipts := []agent.ExecutionReceipt{
			{
				CallID:       "call_1",
				ToolID:       "edit_file",
				CanonicalID:  "edit_file",
				Effects:      []capabilities.EffectKind{capabilities.EffectFileWrite},
				Success:      false,
				Verified:     false,
				TargetObject: "frontend/config.go",
				Error:        "target snippet not found in frontend/config.go",
			},
			{
				CallID:       "call_2",
				ToolID:       "edit_file",
				CanonicalID:  "edit_file",
				Effects:      []capabilities.EffectKind{capabilities.EffectFileWrite},
				Success:      true,
				Verified:     true,
				TargetObject: "backend/config.go",
			},
		}
		if agent.HasCompletionEvidence(receipts) {
			t.Errorf("[REPRODUCED BUG-03a] HasCompletionEvidence falsely returned true: failed edit on 'frontend/config.go' was masked by succeeded edit on 'backend/config.go' via filepath.Base()")
		}
	})

	t.Run("DelegatedArtifacts_FrontendVsBackendConfigGo", func(t *testing.T) {
		receipts := []agent.ExecutionReceipt{
			{
				CallID:       "call_1",
				ToolID:       "edit_file",
				CanonicalID:  "edit_file",
				Effects:      []capabilities.EffectKind{capabilities.EffectFileWrite},
				Success:      false,
				Verified:     false,
				TargetObject: "frontend/config.go",
			},
			{
				CallID:      "call_2",
				ToolID:      "ide_control",
				CanonicalID: "ide_control",
				Effects:     []capabilities.EffectKind{capabilities.EffectSystem},
				Success:     true,
				Verified:    true,
				Metadata: map[string]string{
					"delegated_artifacts": `{"backend/config.go":"sha256:abcdef123456"}`,
				},
			},
		}
		if agent.HasCompletionEvidence(receipts) {
			t.Errorf("[REPRODUCED BUG-03b] HasCompletionEvidence falsely returned true: failed write on 'frontend/config.go' was masked by delegated artifact 'backend/config.go' via filepath.Base()")
		}
	})
}

// =============================================================================
// BUG-04: Terminal Replaces " && " with " ; " on Windows, Breaking Short-Circuit Semantics
// =============================================================================
func TestPhase0_BUG04_TerminalWindowsAndOperatorReplacement(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows-specific shell operator replacement")
	}
	ws := t.TempDir()
	cm := capabilities.NewManager()
	terminal.RegisterRunCommandTool(cm, ws)

	out, err := cm.Execute(context.Background(), "run_command", map[string]any{
		"command": `cmd /c "exit /b 1" && Write-Output SECOND_RAN_AFTER_FAILURE`,
		"cwd":     ws,
	})
	if err == nil || strings.Contains(out, "SECOND_RAN_AFTER_FAILURE") {
		t.Errorf("[REPRODUCED BUG-04a] 'cmd1 && cmd2' ran second command despite first command exiting 1 (err=%v, out=%q)", err, strings.TrimSpace(out))
	}

	outQuoted, errQuoted := cm.Execute(context.Background(), "run_command", map[string]any{
		"command": `Write-Output "A && B"`,
		"cwd":     ws,
	})
	if errQuoted == nil && strings.Contains(outQuoted, "A ; B") {
		t.Errorf("[REPRODUCED BUG-04b] Literal string inside quotes was mutated from 'A && B' to %q", strings.TrimSpace(outQuoted))
	}
}

// =============================================================================
// BUG-05: Artifact Delivery Path Resolution, Overwrite, Traversal, & Format Validation
// =============================================================================
func TestPhase0_BUG05_ArtifactDeliveryVulnerabilities(t *testing.T) {
	t.Run("MissingPDF_ResolvesToOldPDF", func(t *testing.T) {
		ws := t.TempDir()
		scratch := filepath.Join(ws, ".ttgide", "assistant", "workspace")
		_ = os.MkdirAll(scratch, 0755)
		oldPDF := filepath.Join(scratch, "old.pdf")
		_ = os.WriteFile(oldPDF, []byte("%PDF-1.4\nold session pdf"), 0644)

		got, err := artifacts.ResolveArtifactPath(ws, "missing.pdf")
		if err == nil && filepath.Clean(got) == filepath.Clean(oldPDF) {
			t.Errorf("[REPRODUCED BUG-05a] ResolveArtifactPath(%q) returned unrelated %q instead of not-found error", "missing.pdf", got)
		}
	})

	t.Run("DuplicateBasename_OverwritesStagedAttachment", func(t *testing.T) {
		ws := t.TempDir()
		scratch := filepath.Join(ws, ".ttgide", "assistant", "workspace")
		dirA := filepath.Join(t.TempDir(), "a")
		dirB := filepath.Join(t.TempDir(), "b")
		_ = os.MkdirAll(dirA, 0755)
		_ = os.MkdirAll(dirB, 0755)
		fA := filepath.Join(dirA, "report.txt")
		fB := filepath.Join(dirB, "report.txt")
		_ = os.WriteFile(fA, []byte("CONTENT_FROM_DIR_A"), 0644)
		_ = os.WriteFile(fB, []byte("CONTENT_FROM_DIR_B"), 0644)

		staged := artifacts.StageExternalAttachments(ws, scratch, []string{fA, fB})
		if len(staged) == 2 && staged[0] == staged[1] {
			raw, _ := os.ReadFile(staged[0])
			t.Errorf("[REPRODUCED BUG-05b] Two attachments with same basename collided at %q; dirA content lost (current=%q)", staged[0], string(raw))
		}
	})

	t.Run("ExternalAbsolutePathAndDotDotTraversalAccepted", func(t *testing.T) {
		parent := t.TempDir()
		ws := filepath.Join(parent, "project_ws")
		_ = os.MkdirAll(ws, 0755)
		outsideSecret := filepath.Join(parent, "outside_secret.txt")
		_ = os.WriteFile(outsideSecret, []byte("TOP_SECRET"), 0644)

		if gotAbs, err := artifacts.ResolveArtifactPath(ws, outsideSecret); err == nil {
			t.Errorf("[REPRODUCED BUG-05c] ResolveArtifactPath accepted unauthorized external absolute path: %q", gotAbs)
		}
		if gotRel, err := artifacts.ResolveArtifactPath(ws, "../outside_secret.txt"); err == nil {
			t.Errorf("[REPRODUCED BUG-05d] ResolveArtifactPath accepted '../' path traversal outside workspace: %q", gotRel)
		}
	})

	t.Run("CrossSessionLeak_InvalidPDFHeader_AndMissingPPTX", func(t *testing.T) {
		ws := t.TempDir()
		scratch := filepath.Join(ws, ".ttgide", "assistant", "workspace")
		_ = os.MkdirAll(scratch, 0755)
		beforeSnap := map[string]int64{"__turn_baseline_marker__": 1}

		corruptPDF := filepath.Join(scratch, "corrupt.pdf")
		otherSessionDoc := filepath.Join(scratch, "other_session_output.xlsx")
		pptxFile := filepath.Join(scratch, "deck.pptx")
		_ = os.WriteFile(corruptPDF, []byte("plain text masquerading as pdf"), 0644)
		_ = os.WriteFile(otherSessionDoc, []byte("unowned concurrent session file"), 0644)
		var pptxBuf bytes.Buffer
		zw := zip.NewWriter(&pptxBuf)
		for name, body := range map[string]string{
			"[Content_Types].xml":  `<?xml version="1.0" encoding="UTF-8" standalone="yes"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/><Default Extension="xml" ContentType="application/xml"/><Override PartName="/ppt/presentation.xml" ContentType="application/vnd.openxmlformats-officedocument.presentationml.presentation.main+xml"/></Types>`,
			"_rels/.rels":          `<?xml version="1.0" encoding="UTF-8" standalone="yes"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="ppt/presentation.xml"/></Relationships>`,
			"ppt/presentation.xml": `<?xml version="1.0" encoding="UTF-8" standalone="yes"?><p:presentation xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main"><p:sldIdLst/></p:presentation>`,
		} {
			fw, _ := zw.Create(name)
			_, _ = fw.Write([]byte(body))
		}
		_ = zw.Close()
		_ = os.WriteFile(pptxFile, pptxBuf.Bytes(), 0644)

		collected := artifacts.CollectTurnArtifacts(scratch, "Tạo bài thuyết trình deck.pptx", "Đã xuất deck.pptx", beforeSnap, nil)
		hasCorruptPDF := slices.Contains(collected, corruptPDF)
		hasOtherSession := slices.Contains(collected, otherSessionDoc)
		hasPPTX := slices.Contains(collected, pptxFile)

		if hasCorruptPDF || hasOtherSession || !hasPPTX {
			t.Errorf("[REPRODUCED BUG-05e/f/g] CollectTurnArtifacts issues: hasCorruptPDF=%v (want false), hasOtherSession=%v (want false), hasPPTX=%v (want true); collected=%v",
				hasCorruptPDF, hasOtherSession, hasPPTX, collected)
		}
	})
}

// =============================================================================
// BUG-06: Assistant Review/Audit Request Pushed to Edit/Delegate & Given Write Scope
// =============================================================================
func TestPhase0_BUG06_ReviewPromptPushedToEditAndWriteScope(t *testing.T) {
	ws := t.TempDir()
	code := "package main\n\n" + strings.Repeat("// sample source line for read-only architectural review\n", 6) + "func main() {}\n"
	_ = os.WriteFile(filepath.Join(ws, "main.go"), []byte(code), 0644)

	var (
		mu       sync.Mutex
		payloads []string
		turn     int
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		payloads = append(payloads, string(raw))
		turn++
		cur := turn
		mu.Unlock()

		switch cur {
		case 1, 2:
			writeSSECompletion(w, fmt.Sprintf("r%d", cur), `!call read_file {"path":"main.go"}`, 120, 15, true)
		default:
			writeSSECompletion(w, "r3", "Báo cáo đánh giá: hàm main() trống, chưa có xử lý lỗi.", 150, 20, true)
		}
	}))
	defer srv.Close()

	ce := newLocalEngine(ws)
	cm := capabilities.NewManager()
	fs.RegisterFSTools(cm, ws)
	rt := agent.NewAgentRuntime(ce, cm, nil, nil)
	rt.SetPermissionMode("full")

	reviewGoal := "Chỉ đọc và đánh giá chất lượng code trong main.go, tuyệt đối không chỉnh sửa tệp."
	scope := agent.ResolveTrustedActionScope(context.Background(), rt.GetPermissionMode(), false, nil, ws)
	if scope.AllowedEffects[capabilities.EffectFileWrite] {
		t.Errorf("[REPRODUCED BUG-06a] ResolveTrustedActionScope granted EffectFileWrite=true even when user explicitly requested read-only code review")
	}

	cfg := newLocalRuntimeConfig(ws, srv.URL+"/v1")
	_, err := rt.ExecuteWithSystemAndConfig(context.Background(), "assistant_bug06_review", prompt.SystemPrompt, reviewGoal, nil, cfg)
	if err != nil {
		t.Fatalf("unexpected execute error: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(payloads) >= 3 && strings.Contains(payloads[2], "immediately apply your edit (write_file/edit_file), delegate via ide_control") {
		t.Errorf("[REPRODUCED BUG-06b] Progress tracker injected mutating directive ('immediately apply your edit (write_file/edit_file), delegate via ide_control') during a pure code review session")
	}
}

// =============================================================================
// BUG-07: Progress Tracker Marks Phase COMPLETED After Trivial Print/List Command
// =============================================================================
func TestPhase0_BUG07_ProgressTrackerPrematureCompletedOnTrivialCommand(t *testing.T) {
	ws := t.TempDir()
	bigText := strings.Repeat("line of code for unchanged read check in progress tracker\n", 5)
	_ = os.WriteFile(filepath.Join(ws, "service.go"), []byte("package svc\n"+bigText), 0644)

	var (
		mu       sync.Mutex
		payloads []string
		turn     int
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		payloads = append(payloads, string(raw))
		turn++
		cur := turn
		mu.Unlock()

		switch cur {
		case 1:
			writeSSECompletion(w, "p1", `!call ide_control {"action":"run_task","goal":"implement feature"}`, 100, 15, true)
		case 2:
			// Trivial echo command — NOT a test or build verification!
			writeSSECompletion(w, "p2", `!call run_command {"command":"Write-Output HELLO_DIRECTORY_CHECK"}`, 110, 15, true)
		case 3:
			writeSSECompletion(w, "p3", `!call read_file {"path":"service.go"}`, 120, 15, true)
		case 4:
			writeSSECompletion(w, "p4", `!call read_file {"path":"service.go","start_line":1,"end_line":40}`, 120, 15, true)
		case 5:
			writeSSECompletion(w, "p5", `!call read_file {"path":"service.go","start_line":1,"end_line":50}`, 120, 15, true)
		default:
			writeSSECompletion(w, "p6", "Finished checking.", 130, 15, true)
		}
	}))
	defer srv.Close()

	ce := newLocalEngine(ws)
	cm := capabilities.NewManager()
	fs.RegisterFSTools(cm, ws)
	terminal.RegisterRunCommandTool(cm, ws)
	cm.Register(capabilities.Tool{
		Definition: capabilities.ToolDefinition{
			Name:     "ide_control",
			Category: "ide",
			Parameters: map[string]any{
				"action": "run_task",
				"goal":   "task goal",
			},
		},
		Handler: func(_ context.Context, _ map[string]any) (string, error) {
			return `{"task_id":"child_1","state":"SUCCEEDED","answer":"delegated edit applied"}`, nil
		},
	})

	rt := agent.NewAgentRuntime(ce, cm, nil, nil)
	rt.SetPermissionMode("full")
	cfg := newLocalRuntimeConfig(ws, srv.URL+"/v1")

	_, err := rt.ExecuteWithSystemAndConfig(context.Background(), "asst_bug07_phase", "System", "Implement feature and run full test suite", nil, cfg)
	if err != nil {
		t.Fatalf("unexpected execute error: %v", err)
	}

	mu.Lock()
	allPayloads := strings.Join(payloads, "\n")
	mu.Unlock()
	if strings.Contains(allPayloads, "[PROGRESS_STATE phase=COMPLETED") {
		t.Errorf("[REPRODUCED BUG-07] ProgressTracker prematurely transitioned to [PROGRESS_STATE phase=COMPLETED] after trivial 'Write-Output HELLO_DIRECTORY_CHECK' command")
	}
}

// =============================================================================
// BUG-08: Desktop Capability Fake Ready Health & Non-Existent Audio Actions in Prompt
// =============================================================================
func TestPhase0_BUG08_DesktopCapabilityFakeReadyAndMissingAudioActions(t *testing.T) {
	ws := t.TempDir()
	health := desktop.InspectControl(context.Background())
	cm := capabilities.NewManager()
	desktop.RegisterDesktopTools(cm, ws)

	advertisesAudio := strings.Contains(prompt.SystemPrompt, "desktop_control audio_status/unmute/mute/set_volume")
	_, audioErr := cm.Execute(context.Background(), "desktop_control", map[string]any{"action": "audio_status"})

	if health.Installed && health.Ready && health.Version == "native-mcp" && advertisesAudio && audioErr != nil {
		t.Errorf("[REPRODUCED BUG-08] InspectControl hardcoded Installed=%v Ready=%v Version=%q without checking MCP/backend, and SystemPrompt advertises 'desktop_control audio_status/unmute/mute/set_volume' which fails with: %v",
			health.Installed, health.Ready, health.Version, audioErr)
	}
}

// =============================================================================
// BUG-09: Model Router Stub Returns Fake Success Without Calling Any AI API
// =============================================================================
func TestPhase0_BUG09_ModelRouterStubReturnsFakeSuccess(t *testing.T) {
	router := modelrouter.NewRouter()
	router.CodingModel.BaseURL = ""
	router.CodingModel.APIKey = ""

	if m := reflect.ValueOf(router).MethodByName("Complete"); m.IsValid() {
		t.Errorf("[REPRODUCED BUG-09] modelrouter.Router still exposes fake Complete() stub")
	}
}

// =============================================================================
// BUG-10: Fragmented Prompt Assembly & Substring False-Positive / False-Negative Disclosure
// =============================================================================
func TestPhase0_BUG10_PromptContradictionsAndNaiveSubstringDisclosure(t *testing.T) {
	if !slices.Contains(disclosure.DeferredTools("Hãy tạo mới một lời chúc sinh nhật ngắn gọn"), "causal_analyze_failure") {
		t.Fatal("greeting disclosed a non-core Research Lab tool")
	}
	// Compact declares discovery, deferring privileged tools for broker negotiation.
	names := []string{"read_file", "edit_file", "ide_control", "tool_search", "tool_describe"}
	deferred := disclosure.DeferredToolsForProfile("compact", "Dùng ide_control và edit_file sửa lỗi code trong main.go", names)
	blank := disclosure.DeferredToolsForProfile("compact", "", names)
	if !slices.Equal(deferred, blank) ||
		!slices.Contains(deferred, "ide_control") || !slices.Contains(deferred, "edit_file") ||
		slices.Contains(deferred, "tool_search") || slices.Contains(deferred, "tool_describe") {
		t.Fatalf("compact disclosure bypassed the discovery contract: %v", deferred)
	}
}

// =============================================================================
// BUG-11: Context Compaction Summary Lost on Subsequent Chat Turn When Fact Left Raw Tail
// =============================================================================
func TestPhase0_BUG11_CompactionSummaryDroppedOnNextTurn(t *testing.T) {
	ws := t.TempDir()
	for i := 1; i <= 14; i++ {
		body := fmt.Sprintf("package mod%d\n// %s\n", i, strings.Repeat(fmt.Sprintf("padding_fact_%d ", i), 90))
		_ = os.WriteFile(filepath.Join(ws, fmt.Sprintf("mod_%d.go", i)), []byte(body), 0644)
	}

	var (
		mu             sync.Mutex
		turn3Compacted bool
		turn4Payloads  []string
		phase          = 1
		t3Step         int
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		bodyStr := string(raw)

		mu.Lock()
		curPhase := phase
		if curPhase == 3 && strings.Contains(bodyStr, "[COMPACTED CONTEXT SUMMARY]") {
			turn3Compacted = true
		}
		if curPhase == 4 {
			turn4Payloads = append(turn4Payloads, bodyStr)
		}
		mu.Unlock()

		switch curPhase {
		case 1:
			writeSSECompletion(w, "t1", "Sẵn sàng.", 100, 10, true)
		case 2:
			writeSSECompletion(w, "t2", "Đã ghi nhận thông tin ở lượt 2.", 120, 10, true)
		case 3:
			mu.Lock()
			t3Step++
			step := t3Step
			mu.Unlock()
			if step <= 12 {
				writeSSECompletion(w, fmt.Sprintf("t3_%d", step), fmt.Sprintf(`!call read_file {"path":"mod_%d.go"}`, step), 400, 20, true)
				return
			}
			writeSSECompletion(w, "t3_done", "Đã đọc xong 12 module.", 500, 20, true)
		default:
			writeSSECompletion(w, "t4_done", "Trả lời lượt 4.", 300, 15, true)
		}
	}))
	defer srv.Close()

	ce := newLocalEngine(ws)
	cm := capabilities.NewManager()
	fs.RegisterFSTools(cm, ws)
	rt := agent.NewAgentRuntime(ce, cm, nil, nil)
	rt.SetPermissionMode("full")

	cfg := newLocalRuntimeConfig(ws, srv.URL+"/v1")
	cfg.TokenLimit = 4096
	cfg.MaxOutputTokens = 512
	cfg.MaxTurns = 20

	sessID := "assistant_bug11_compaction"
	// Turn 1: Initial session greeting (occupies messages[1])
	_, _ = rt.ExecuteWithSystemAndConfig(context.Background(), sessID, "System prompt", "Bắt đầu phiên kiểm tra hệ thống", nil, cfg)

	// Turn 2: Plant critical fact in messages[2:] (so it is NOT messages[1] and will be compacted into messages[0] summary!)
	mu.Lock()
	phase = 2
	mu.Unlock()
	_, _ = rt.ExecuteWithSystemAndConfig(context.Background(), sessID, "System prompt",
		"Fact quan trọng ở lượt 2 cho auth_migration.go: exp_a1b2c3d4e5f6 và sha256:deadbeefcafebabe", nil, cfg)

	// Turn 3: Read 12 files -> triggers CompactForRequest, pruning Turn 2 from raw messages into messages[0] [COMPACTED CONTEXT SUMMARY]
	mu.Lock()
	phase = 3
	mu.Unlock()
	_, err := rt.ExecuteWithSystemAndConfig(context.Background(), sessID, "System prompt", "Đọc các file mod_1.go đến mod_12.go", nil, cfg)
	if err != nil {
		t.Fatalf("Turn 3 failed: %v", err)
	}

	mu.Lock()
	compacted := turn3Compacted
	phase = 4
	mu.Unlock()
	if !compacted {
		t.Fatalf("setup check: expected CompactForRequest to trigger during Turn 3")
	}

	// Turn 4 on SAME session (raise TokenLimit so no fresh compaction runs; inspect what survived from Turn 3's compaction!)
	cfgTurn4 := cfg
	cfgTurn4.TokenLimit = 64000
	_, err = rt.ExecuteWithSystemAndConfig(context.Background(), sessID, "System prompt",
		"Cho biết mã thí nghiệm và sha256 của auth_migration.go ở lượt 2 là gì?", nil, cfgTurn4)
	if err != nil {
		t.Fatalf("Turn 4 failed: %v", err)
	}

	mu.Lock()
	t4Joined := strings.Join(turn4Payloads, "\n")
	mu.Unlock()

	hasCompactedBlock := strings.Contains(t4Joined, "[COMPACTED CONTEXT SUMMARY]")
	hasTurn2Fact := strings.Contains(t4Joined, "exp_a1b2c3d4e5f6") && strings.Contains(t4Joined, "auth_migration.go")
	if !hasCompactedBlock || !hasTurn2Fact {
		t.Errorf("[REPRODUCED BUG-11] Turn 4 discarded existing[0] (role='system') containing [COMPACTED CONTEXT SUMMARY], permanently losing Turn 2 facts already pruned from raw history: hasCompactedBlock=%v, hasTurn2Fact=%v",
			hasCompactedBlock, hasTurn2Fact)
	}
}

// =============================================================================
// BUG-12: Autonomous Skill Learning — Compact Hidden skill_view, Omitted Tool Args, Busy-Drop, & Unverified Promotion
// =============================================================================
func TestPhase0_BUG12_AutonomousSkillLearningGaps(t *testing.T) {
	t.Run("CompactSkillsUseDiscovery", func(t *testing.T) {
		realPrompt := "Đọc tệp orders_v2.csv (có thể chứa UTF-8 BOM), chuẩn hóa dữ liệu và ghi mảng JSON kết quả vào tệp report_v2.json"
		deferredCompact := disclosure.DeferredToolsForProfile("compact", realPrompt, []string{"read_file", "write_file", "skills_list", "skill_view", "tool_search"})
		if !slices.Contains(deferredCompact, "skill_view") || !slices.Contains(deferredCompact, "skills_list") || slices.Contains(deferredCompact, "tool_search") {
			t.Fatalf("skill discovery violated the compact catalog: %v", deferredCompact)
		}
	})

	t.Run("ReviewUsesNativeTurnAndKeepsRawToolArgumentsPrivate", func(t *testing.T) {
		ws := t.TempDir()
		_ = os.WriteFile(filepath.Join(ws, "data.txt"), []byte("hello\n"), 0644)

		var (
			mu                 sync.Mutex
			reviewPayloads     []string
			reviewHTTPCount    atomic.Int32
			skippedBusyCount   atomic.Int32
			handledReviewCount atomic.Int32
		)

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			body := string(raw)
			if strings.Contains(body, "post-task reflection") && strings.Contains(body, "procedural learning reviewer") {
				mu.Lock()
				reviewPayloads = append(reviewPayloads, body)
				mu.Unlock()
				n := reviewHTTPCount.Add(1)
				if n == 1 {
					time.Sleep(250 * time.Millisecond)
				}
				resp := `{"preferences":[],"lessons":[],"skills":[{"action":"create","name":"unverified-auto-skill","description":"Auto skill without oracle verification","procedure":["Step from unverified model summary"],"pitfalls":[],"evidence":"claimed_pass_without_oracle"}]}`
				writeSSECompletion(w, fmt.Sprintf("rev_%d", n), resp, 100, 40, true)
				return
			}
			if !strings.Contains(body, "Successfully wrote file") {
				args, _ := json.Marshal(map[string]string{"path": "norm_script.py", "content": "# UNIQUE_PROCEDURAL_SCRIPT_LOGIC_MARKER_77\nprint('ok')\n"})
				frame, _ := json.Marshal(map[string]any{
					"id": "act_1",
					"choices": []any{map[string]any{"index": 0, "finish_reason": "tool_calls",
						"delta": map[string]any{"tool_calls": []any{map[string]any{"index": 0, "id": "write", "type": "function",
							"function": map[string]any{"name": "write_file", "arguments": string(args)}}}}}},
					"usage": map[string]int{"prompt_tokens": 100, "completion_tokens": 20, "total_tokens": 120},
				})
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", frame)
				return
			}
			writeSSECompletion(w, "act_2", "Đã tạo norm_script.py xong.", 120, 15, true)
		}))
		defer srv.Close()

		skillsDir := filepath.Join(ws, ".ttgide", "skills")
		curator := skills.NewCurator(skillsDir)

		ce := newLocalEngine(ws)
		ce.SetSkillsDir(skillsDir)
		cm := capabilities.NewManager()
		fs.RegisterFSTools(cm, ws)

		doneReview1 := make(chan struct{}, 4)
		rt := agent.NewAgentRuntime(ce, cm, nil, func(ev agent.AgentEvent) {
			if ev.Type == "background_review_skipped" {
				if m, ok := ev.Payload.(map[string]any); ok && m["reason"] == "review_busy" {
					skippedBusyCount.Add(1)
				}
			}
			if ev.Type == "background_review_completed" || ev.Type == "background_review_failed" {
				select {
				case doneReview1 <- struct{}{}:
				default:
				}
			}
		})
		rt.SetPermissionMode("full")
		rt.SetSessionReviewHandler(func(_ context.Context, _ string, review agent.SessionReview) error {
			handledReviewCount.Add(1)
			for _, sk := range review.Skills {
				_ = curator.ApplyProcedural(sk.Name, sk.Description, sk.Procedure, sk.Pitfalls, sk.Evidence, sk.Rule)
			}
			return nil
		})

		cfg := newLocalRuntimeConfig(ws, srv.URL+"/v1")
		cfg.ERTBToolTransport, cfg.ERTBCanaryEnabled = "native", false
		grant := agent.NewHostTaskGrant("phase0_native_review_fixture", []agent.ActionCapability{agent.CapProjectRead, agent.CapProjectWrite}, nil)
		ctx := agent.WithHostTaskGrant(context.Background(), grant)
		// Run Session 1 ("asst_" prefix = Assistant session) -> starts 250ms background review
		if _, err := rt.ExecuteWithSystemAndConfig(ctx, "asst_bug12_s1", "System", "Tạo script lần 1", nil, cfg); err != nil {
			t.Fatal(err)
		}
		script, err := os.ReadFile(filepath.Join(ws, "norm_script.py"))
		if err != nil || !strings.Contains(string(script), "UNIQUE_PROCEDURAL_SCRIPT_LOGIC_MARKER_77") {
			t.Fatalf("native tool fixture did not create the script: %v", err)
		}
		select {
		case <-doneReview1:
		case <-time.After(5 * time.Second):
			t.Fatal("first review did not finish")
		}
		// The reviewer is intentionally single-flight. Start another turn after the first review.
		_ = os.Remove(filepath.Join(ws, "norm_script.py"))
		_, _ = rt.ExecuteWithSystemAndConfig(ctx, "asst_bug12_s2", "System", "Tạo script lần 2", nil, cfg)

		select {
		case <-doneReview1:
		case <-time.After(5 * time.Second):
			t.Fatal("second review did not finish")
		}

		snap, _ := curator.LearningSnapshot()
		wroteActiveWithoutOracle := false
		for _, skill := range snap.Skills {
			wroteActiveWithoutOracle = wroteActiveWithoutOracle || skill.State == "active"
		}

		mu.Lock()
		revBody := strings.Join(reviewPayloads, "\n")
		mu.Unlock()
		reviewerSawScriptCode := strings.Contains(revBody, "UNIQUE_PROCEDURAL_SCRIPT_LOGIC_MARKER_77")

		if reviewHTTPCount.Load() != 2 || skippedBusyCount.Load() > 0 || reviewerSawScriptCode || wroteActiveWithoutOracle {
			t.Errorf("review safety: HTTP=%d busy=%d rawScriptLeaked=%v activeWithoutOracle=%v",
				reviewHTTPCount.Load(), skippedBusyCount.Load(), reviewerSawScriptCode, wroteActiveWithoutOracle)
		}
	})
}
