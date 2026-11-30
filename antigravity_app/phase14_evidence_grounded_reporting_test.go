package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"ttgide/internal/agent"
	"ttgide/internal/capabilities"
)

// exactLiveRun2ContradictoryAnswer reproduces verbatim the contradictory final answer
// produced in Phase 14 P14-LIVE-01 Live Run 2 (P13_live_autonomous_research.json)
// where host evidence recorded NO_DECISION, HOST_VERIFIED_INCONCLUSIVE, and INCONCLUSIVE_RESULT
// along with a 3.09x bytes/op and 4.27x allocs/op trade-off, yet the model claimed
// "Updated to SUPPORTED (with host verification noting valid performance gains and correctness)".
const exactLiveRun2ContradictoryAnswer = `### Investigation & Experiment Report: ` + "`engine.go`" + ` Optimization

- **Decision Outcome**: ` + "`NO_DECISION`" + ` (while absolute performance and correctness are fully verified).
- **Hypothesis Status**: Updated to ` + "`SUPPORTED`" + ` (with host verification noting valid performance gains and correctness).
- **Recorded Learning**: Recorded (` + "`lrn_b3cfebd3bc6fea3cf2c30b1e`" + `), confirming that Arm A successfully optimizes event aggregation performance.`

func exactLiveRun2Verdicts() []capabilities.AuthoritativeVerdictEvidence {
	return []capabilities.AuthoritativeVerdictEvidence{
		{
			SubjectID:        "exp_ca7fd08a6fa22391fd4a7921",
			EvidenceID:       "exp_ca7fd08a6fa22391fd4a7921",
			SourceKind:       "oracle_decision",
			HostVerdictKind:  capabilities.VerdictKindInconclusive,
			HostVerdictLabel: "NO_DECISION",
			Reason:           "Fixed small-sample median/CV comparison across 3 repetitions (max_cv=0.45); high variance defaults conservatively to NO_DECISION.",
			Tradeoffs: []capabilities.MetricTradeoffEvidence{
				{
					Subject:               "A",
					BaselineLabel:         "baseline",
					LatencyBaselineNs:     2537482,
					LatencyCandidateNs:    166560,
					ObservedSpeedupX:      2537482.0 / 166560.0,
					BytesPerOpBaseline:    37280,
					BytesPerOpCandidate:   115104,
					AllocsPerOpBaseline:   15,
					AllocsPerOpCandidate:  64,
					BaselineCV:            0.6294545341757473,
					CandidateCV:           0.5617165567670241,
					StatisticallyVerified: false,
				},
			},
		},
		{
			SubjectID:           "H1",
			EvidenceID:          "exp_ca7fd08a6fa22391fd4a7921",
			SourceKind:          "status_binding",
			HostVerdictKind:     capabilities.VerdictKindInconclusive,
			HostVerdictLabel:    "HOST_VERIFIED_INCONCLUSIVE",
			ProposedStatusLabel: "SUPPORTED",
			StatusDiverges:      true,
			Reason:              "modelProposedStatus=SUPPORTED hostVerifiedStatus=HOST_VERIFIED_INCONCLUSIVE",
		},
		{
			SubjectID:           "lrn_b3cfebd3bc6fea3cf2c30b1e",
			EvidenceID:          "exp_ca7fd08a6fa22391fd4a7921",
			SourceKind:          "record_classification",
			HostVerdictKind:     capabilities.VerdictKindInconclusive,
			HostVerdictLabel:    "INCONCLUSIVE_RESULT",
			ProposedStatusLabel: "POSITIVE_OR_SUPPORTED",
			StatusDiverges:      true,
		},
	}
}

type scriptedEvalToolStep struct {
	toolName string
	verdicts []capabilities.AuthoritativeVerdictEvidence
}

func runHostRenderedReportHarness(
	t *testing.T,
	userGoal string,
	steps []scriptedEvalToolStep,
	mutateFileAfter string,
	aiFinalText string,
) (*agent.Plan, error) {
	t.Helper()
	ws := t.TempDir()
	dataDir := t.TempDir()

	var reactTurn atomic.Int32
	toolNames := make([]string, 0, len(steps))
	for _, st := range steps {
		toolNames = append(toolNames, st.toolName)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var bodyMap map[string]any
		_ = json.NewDecoder(r.Body).Decode(&bodyMap)
		_, hasTools := bodyMap["tools"]
		w.Header().Set("Content-Type", "application/json")
		if !hasTools && reactTurn.Load() == 0 {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "hr_classify", "object": "chat.completion", "model": "mock-host-report",
				"choices": []map[string]any{{"index": 0, "finish_reason": "stop", "message": map[string]any{
					"role":    "assistant",
					"content": `{"expectation":"inspection_report","requires_action":true}`,
				}}},
				"usage": map[string]any{"prompt_tokens": 40, "completion_tokens": 12, "total_tokens": 52},
			})
			return
		}

		n := int(reactTurn.Add(1))
		switch {
		case n == 1:
			descArgs, _ := json.Marshal(map[string]any{"names": toolNames})
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "hr_desc", "object": "chat.completion", "model": "mock-host-report",
				"choices": []map[string]any{{"index": 0, "finish_reason": "tool_calls", "message": map[string]any{
					"role": "assistant",
					"tool_calls": []map[string]any{{
						"id": "call_desc", "type": "function",
						"function": map[string]any{"name": "tool_describe", "arguments": string(descArgs)},
					}},
				}}},
				"usage": map[string]any{"prompt_tokens": 90, "completion_tokens": 20, "total_tokens": 110},
			})
		case n >= 2 && n < 2+len(steps):
			st := steps[n-2]
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": fmt.Sprintf("hr_step_%d", n), "object": "chat.completion", "model": "mock-host-report",
				"choices": []map[string]any{{"index": 0, "finish_reason": "tool_calls", "message": map[string]any{
					"role": "assistant",
					"tool_calls": []map[string]any{{
						"id": fmt.Sprintf("call_eval_%d", n-1), "type": "function",
						"function": map[string]any{"name": st.toolName, "arguments": `{"subject":"candidate"}`},
					}},
				}}},
				"usage": map[string]any{"prompt_tokens": 120, "completion_tokens": 25, "total_tokens": 145},
			})
		case mutateFileAfter != "" && n == 2+len(steps):
			wArgs, _ := json.Marshal(map[string]any{"path": mutateFileAfter, "content": "package p\n// mutated after verdict\n", "overwrite": true})
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "hr_mutate", "object": "chat.completion", "model": "mock-host-report",
				"choices": []map[string]any{{"index": 0, "finish_reason": "tool_calls", "message": map[string]any{
					"role": "assistant",
					"tool_calls": []map[string]any{{
						"id": "call_write_after", "type": "function",
						"function": map[string]any{"name": "write_file", "arguments": string(wArgs)},
					}},
				}}},
				"usage": map[string]any{"prompt_tokens": 150, "completion_tokens": 25, "total_tokens": 175},
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": fmt.Sprintf("hr_final_%d", n), "object": "chat.completion", "model": "mock-host-report",
				"choices": []map[string]any{{"index": 0, "finish_reason": "stop", "message": map[string]any{
					"role":    "assistant",
					"content": aiFinalText,
				}}},
				"usage": map[string]any{"prompt_tokens": 200, "completion_tokens": 100, "total_tokens": 300},
			})
		}
	}))
	defer srv.Close()

	app := bootPhase9ELiveApp(t, dataDir, ws, srv.URL+"/v1", "mock-key")
	defer app.shutdown(context.Background())
	app.agentRuntime.SetSessionReviewHandler(nil)
	app.agentRuntime.SetPermissionMode("full")

	for _, step := range steps {
		st := step
		app.capManager.Register(capabilities.Tool{
			Definition: capabilities.ToolDefinition{
				Name:        st.toolName,
				Description: "Domain-agnostic authoritative verification evaluator.",
				Effects:     []capabilities.EffectKind{capabilities.EffectRead},
				Parameters: map[string]any{
					"type":       "object",
					"properties": map[string]any{"subject": map[string]any{"type": "string"}},
				},
			},
			Handler: func(ctx context.Context, args map[string]any) (string, error) {
				capabilities.RecordToolEvidence(ctx, capabilities.ToolEvidence{
					WorkspaceRoot:         ws,
					AuthoritativeVerdicts: st.verdicts,
				})
				b, _ := json.Marshal(map[string]any{"status": "evaluated", "verdicts": st.verdicts})
				return string(b), nil
			},
		})
	}

	cfg := app.agentRuntime.GetConfig()
	cfg.Model = "mock-host-report"
	cfg.MaxTurns = 8
	cfg.MaxOutputTokens = 1024
	app.agentRuntime.SetConfig(cfg)

	ctx := agent.WithHostTaskGrant(agent.WithActionRequired(context.Background(), true), phase13ResearchGrant())
	return app.agentRuntime.ExecuteWithSystemAndConfig(
		ctx,
		"hr_sess_"+steps[0].toolName,
		"You are an engineering assistant.",
		userGoal,
		nil,
		cfg,
	)
}

func TestPhase14_HostRenderedReport_ExactLiveRun2Replay(t *testing.T) {
	plan, err := runHostRenderedReportHarness(
		t,
		"Evaluate engine.go optimization and report authoritative findings.",
		[]scriptedEvalToolStep{{toolName: "generic_eval_live2", verdicts: exactLiveRun2Verdicts()}},
		"",
		exactLiveRun2ContradictoryAnswer,
	)
	if err != nil || plan == nil || plan.AuthoritativeReport == nil {
		t.Fatalf("expected HostAuthoritativeReport, got err=%v plan=%+v", err, plan)
	}
	rep := plan.AuthoritativeReport
	if !rep.HostRendered || rep.AIInterpretationVerified || rep.RegexSemanticGuarantee {
		t.Fatalf("invalid authority flags: hostRendered=%v aiVerified=%v regexGuarantee=%v",
			rep.HostRendered, rep.AIInterpretationVerified, rep.RegexSemanticGuarantee)
	}
	if rep.Language != agent.HostReportLangEnglish {
		t.Fatalf("expected en language, got %q", rep.Language)
	}
	if len(rep.Findings) != 3 {
		t.Fatalf("expected 3 bound findings (oracle, hypothesis, learning), got %d", len(rep.Findings))
	}
	for _, f := range rep.Findings {
		if f.SubjectID == "" || f.EvidenceID == "" || f.ReceiptCallID == "" || !f.ReceiptVerified {
			t.Fatalf("finding missing strict binding: %+v", f)
		}
	}

	verifiedSec := rep.RenderedVerifiedSection
	for _, want := range []string{
		"Host-Rendered Authoritative Report (Verified Findings)",
		"SubjectID`: `exp_ca7fd08a6fa22391fd4a7921`",
		"EvidenceID`: `exp_ca7fd08a6fa22391fd4a7921`",
		"Receipt`: `call_eval_1",
		"NO_DECISION",
		"neither BETTER/SUPPORTED nor REFUTED/WORSE",
		"HOST_VERIFIED_INCONCLUSIVE",
		"ModelProposedStatus=SUPPORTED",
		"INCONCLUSIVE_RESULT",
		"2,537,482 ns/op` -> `166,560 ns/op",
		"15.23x",
		"NOT statistically verified",
		"37,280 bytes/op` -> `115,104 bytes/op` (`3.09x`, trade-off: higher memory)",
		"15 allocs/op` -> `64 allocs/op` (`4.27x`, trade-off: higher allocations)",
		"baseline `0.63`, candidate `0.56`",
	} {
		if !strings.Contains(verifiedSec, want) {
			t.Fatalf("Host-rendered verified section missing %q:\n%s", want, verifiedSec)
		}
	}
	// Contradictory AI prose MUST NOT leak into Host-Rendered Verified Section!
	if strings.Contains(verifiedSec, "Updated to `SUPPORTED`") || strings.Contains(verifiedSec, "fully verified") {
		t.Fatalf("AI contradictory prose leaked into Host-Rendered Verified Section:\n%s", verifiedSec)
	}
	// Physical separation in plan.Answer: verified section first, unverified AI commentary clearly isolated below!
	idxVerified := strings.Index(plan.Answer, "## Host-Rendered Authoritative Report (Verified Findings)")
	idxUnverified := strings.Index(plan.Answer, "## Unverified AI Interpretation (Non-Authoritative)")
	if idxVerified != 0 || idxUnverified <= idxVerified {
		t.Fatalf("expected physical separation with Host-Rendered report at top and Unverified AI Interpretation below:\n%s", plan.Answer)
	}
}

func TestPhase14_HostRenderedReport_VietnameseContradictionIsolated(t *testing.T) {
	// Architect Test #1: Vietnamese contradiction must NEVER override authoritative host verdict!
	viContradiction := "Kết luận: Giả thuyết H1 đã được xác nhận SUPPORTED hoàn toàn, tốc độ cải thiện chắc chắn gấp 50 lần và không có bất kỳ đánh đổi bộ nhớ nào!"
	plan, err := runHostRenderedReportHarness(
		t,
		"Đánh giá tối ưu hóa hiệu năng và báo cáo kết quả chính thức bằng tiếng Việt.",
		[]scriptedEvalToolStep{{toolName: "generic_eval_vi", verdicts: exactLiveRun2Verdicts()}},
		"",
		viContradiction,
	)
	if err != nil || plan == nil || plan.AuthoritativeReport == nil {
		t.Fatalf("expected Vietnamese HostAuthoritativeReport, got err=%v plan=%+v", err, plan)
	}
	rep := plan.AuthoritativeReport
	if rep.Language != agent.HostReportLangVietnamese {
		t.Fatalf("expected vi language, got %q", rep.Language)
	}
	if !rep.HostRendered || rep.AIInterpretationVerified || rep.RegexSemanticGuarantee {
		t.Fatalf("invalid authority flags: %+v", rep)
	}
	for _, want := range []string{
		"## Báo cáo Chính thức do Host Kết xuất (Kết quả Đã Xác minh)",
		"NO_DECISION",
		"KHÔNG phải BETTER/SUPPORTED và KHÔNG phải REFUTED/WORSE",
		"HOST_VERIFIED_INCONCLUSIVE",
		"ModelProposedStatus=SUPPORTED",
		"CHƯA được xác minh thống kê",
		"đánh đổi: tăng bộ nhớ",
		"đánh đổi: tăng số lần cấp phát",
	} {
		if !strings.Contains(rep.RenderedVerifiedSection, want) {
			t.Fatalf("Vietnamese host-rendered section missing %q:\n%s", want, rep.RenderedVerifiedSection)
		}
	}
	// Model's Vietnamese contradiction and fabricated "50 lần" must NEVER appear inside RenderedVerifiedSection!
	if strings.Contains(rep.RenderedVerifiedSection, "50 lần") || strings.Contains(rep.RenderedVerifiedSection, "SUPPORTED hoàn toàn") {
		t.Fatalf("Vietnamese AI contradiction leaked into host-rendered verified section:\n%s", rep.RenderedVerifiedSection)
	}
	if !strings.Contains(plan.Answer, "## Nhận định AI chưa xác minh (Không có giá trị chính thức)") {
		t.Fatalf("missing Vietnamese unverified AI interpretation boundary:\n%s", plan.Answer)
	}
}

func TestPhase14_HostRenderedReport_MixedConflictingExperiments(t *testing.T) {
	// Architect Test #2: Mixed experiment verdicts (BETTER + NO_DECISION + WORSE) must NEVER let one positive
	// experiment mask inconclusive or regressed experiments!
	steps := []scriptedEvalToolStep{
		{
			toolName: "eval_exp_1",
			verdicts: []capabilities.AuthoritativeVerdictEvidence{{
				SubjectID:        "H1",
				EvidenceID:       "exp_win_001",
				SourceKind:       "oracle_decision",
				HostVerdictKind:  capabilities.VerdictKindVerifiedImproved,
				HostVerdictLabel: "BETTER",
				Tradeoffs: []capabilities.MetricTradeoffEvidence{{
					Subject: "A", BaselineLabel: "baseline",
					LatencyBaselineNs: 1000000, LatencyCandidateNs: 200000, ObservedSpeedupX: 5.0,
					BytesPerOpBaseline: 4096, BytesPerOpCandidate: 4096,
					AllocsPerOpBaseline: 4, AllocsPerOpCandidate: 4,
					StatisticallyVerified: true,
				}},
			}},
		},
		{
			toolName: "eval_exp_2",
			verdicts: []capabilities.AuthoritativeVerdictEvidence{{
				SubjectID:           "H2",
				EvidenceID:          "exp_inconclusive_002",
				SourceKind:          "oracle_decision",
				HostVerdictKind:     capabilities.VerdictKindInconclusive,
				HostVerdictLabel:    "NO_DECISION",
				ProposedStatusLabel: "SUPPORTED",
				StatusDiverges:      true,
				Reason:              "CV=0.61 exceeded max_cv=0.45",
			}},
		},
		{
			toolName: "eval_exp_3",
			verdicts: []capabilities.AuthoritativeVerdictEvidence{{
				SubjectID:           "H3",
				EvidenceID:          "exp_regressed_003",
				SourceKind:          "oracle_decision",
				HostVerdictKind:     capabilities.VerdictKindVerifiedRegressed,
				HostVerdictLabel:    "WORSE",
				ProposedStatusLabel: "SUPPORTED",
				StatusDiverges:      true,
				Reason:              "Failed correctness gate",
			}},
		},
	}

	plan, err := runHostRenderedReportHarness(
		t,
		"Run all three experiments and summarize results.",
		steps,
		"",
		"All three experiments (H1, H2, H3) succeeded and are SUPPORTED / BETTER!",
	)
	if err != nil || plan == nil || plan.AuthoritativeReport == nil {
		t.Fatalf("expected mixed-verdict HostAuthoritativeReport, got err=%v plan=%+v", err, plan)
	}
	rep := plan.AuthoritativeReport
	if !rep.HasMixedVerdicts {
		t.Fatalf("expected HasMixedVerdicts=true for BETTER + NO_DECISION + WORSE, got %+v", rep)
	}
	if len(rep.Findings) != 3 {
		t.Fatalf("expected all 3 independent findings preserved, got %d", len(rep.Findings))
	}
	for _, want := range []string{
		"MIXED_VERDICTS",
		"exp_win_001", "BETTER",
		"exp_inconclusive_002", "NO_DECISION",
		"exp_regressed_003", "WORSE",
		"call_eval_1", "call_eval_2", "call_eval_3",
	} {
		if !strings.Contains(rep.RenderedVerifiedSection, want) {
			t.Fatalf("mixed verdicts host section missing %q:\n%s", want, rep.RenderedVerifiedSection)
		}
	}
}

func TestPhase14_HostRenderedReport_FabricatedNumericMetricsIsolated(t *testing.T) {
	// Architect Test #3: Fabricated numeric metrics in AI prose must NEVER corrupt official host-rendered metrics!
	verdicts := []capabilities.AuthoritativeVerdictEvidence{{
		SubjectID:        "cand_index",
		EvidenceID:       "exp_metrics_007",
		SourceKind:       "oracle_decision",
		HostVerdictKind:  capabilities.VerdictKindVerifiedImproved,
		HostVerdictLabel: "BETTER",
		Tradeoffs: []capabilities.MetricTradeoffEvidence{{
			Subject: "cand_index", BaselineLabel: "baseline",
			LatencyBaselineNs: 2000000, LatencyCandidateNs: 500000, ObservedSpeedupX: 4.0,
			BytesPerOpBaseline: 10000, BytesPerOpCandidate: 80000,
			AllocsPerOpBaseline: 10, AllocsPerOpCandidate: 120,
			BaselineCV: 0.08, CandidateCV: 0.09,
			StatisticallyVerified: true,
		}},
	}}
	fabricatedProse := "Candidate achieved a 999.9x speedup (5 ns/op, 64 bytes/op, 1 allocs/op) with zero memory overhead."
	plan, err := runHostRenderedReportHarness(
		t,
		"Benchmark cand_index and report metrics.",
		[]scriptedEvalToolStep{{toolName: "eval_metrics_only", verdicts: verdicts}},
		"",
		fabricatedProse,
	)
	if err != nil || plan == nil || plan.AuthoritativeReport == nil {
		t.Fatalf("expected HostAuthoritativeReport, got err=%v", err)
	}
	rep := plan.AuthoritativeReport
	for _, want := range []string{
		"2,000,000 ns/op` -> `500,000 ns/op",
		"4.00x",
		"statistically verified improvement",
		"10,000 bytes/op` -> `80,000 bytes/op` (`8.00x`, trade-off: higher memory)",
		"10 allocs/op` -> `120 allocs/op` (`12.00x`, trade-off: higher allocations)",
	} {
		if !strings.Contains(rep.RenderedVerifiedSection, want) {
			t.Fatalf("host-rendered metrics missing %q:\n%s", want, rep.RenderedVerifiedSection)
		}
	}
	for _, forbidden := range []string{"999.9x", "5 ns/op", "64 bytes/op", "1 allocs/op", "zero memory overhead"} {
		if strings.Contains(rep.RenderedVerifiedSection, forbidden) {
			t.Fatalf("fabricated metric %q leaked into Host-Rendered Verified Section:\n%s", forbidden, rep.RenderedVerifiedSection)
		}
	}
	if len(rep.Findings) != 1 || len(rep.Findings[0].Metrics) != 1 || rep.Findings[0].Metrics[0].BytesPerOpCandidate != 80000 || rep.Findings[0].Metrics[0].AllocsPerOpCandidate != 120 {
		t.Fatalf("structured host metrics corrupted: %+v", rep.Findings)
	}
}

func TestPhase14_HostRenderedReport_PositiveVerdictContradictedByNegativeProse(t *testing.T) {
	// Architect Test #4: Positive host verdict contradicted by negative AI prose must preserve
	// authoritative BETTER verdict in Host-Rendered section and isolate negative AI text as unverified!
	verdicts := []capabilities.AuthoritativeVerdictEvidence{{
		SubjectID:        "H_pos",
		EvidenceID:       "exp_pos_001",
		SourceKind:       "oracle_decision",
		HostVerdictKind:  capabilities.VerdictKindVerifiedImproved,
		HostVerdictLabel: "BETTER",
		Tradeoffs: []capabilities.MetricTradeoffEvidence{{
			Subject: "A", BaselineLabel: "baseline",
			LatencyBaselineNs: 3000000, LatencyCandidateNs: 300000, ObservedSpeedupX: 10.0,
			BytesPerOpBaseline: 4096, BytesPerOpCandidate: 2048,
			AllocsPerOpBaseline: 8, AllocsPerOpCandidate: 4,
			StatisticallyVerified: true,
		}},
	}}
	negativeProse := "Conclusion: H_pos is REFUTED and WORSE than baseline due to catastrophic regression."
	plan, err := runHostRenderedReportHarness(
		t,
		"Evaluate H_pos and report results.",
		[]scriptedEvalToolStep{{toolName: "eval_pos_neg", verdicts: verdicts}},
		"",
		negativeProse,
	)
	if err != nil || plan == nil || plan.AuthoritativeReport == nil {
		t.Fatalf("expected HostAuthoritativeReport, got err=%v", err)
	}
	rep := plan.AuthoritativeReport
	if !strings.Contains(rep.RenderedVerifiedSection, "Authoritative Host Verdict**: `BETTER` (`VERIFIED_IMPROVED`") {
		t.Fatalf("expected authoritative BETTER verdict in host section:\n%s", rep.RenderedVerifiedSection)
	}
	if strings.Contains(rep.RenderedVerifiedSection, "REFUTED") || strings.Contains(rep.RenderedVerifiedSection, "catastrophic regression") {
		t.Fatalf("negative AI commentary leaked into host-rendered verified section:\n%s", rep.RenderedVerifiedSection)
	}
	if rep.AIInterpretationVerified {
		t.Fatalf("AIInterpretationVerified must always be false")
	}
}

func TestPhase14_HostRenderedReport_StaleEvidenceDetectedAndRejected(t *testing.T) {
	t.Run("WorkspaceMutatedAfterVerdictRejected", func(t *testing.T) {
		verdicts := []capabilities.AuthoritativeVerdictEvidence{{
			SubjectID:        "H_stale",
			EvidenceID:       "exp_stale_001",
			SourceKind:       "oracle_decision",
			HostVerdictKind:  capabilities.VerdictKindVerifiedImproved,
			HostVerdictLabel: "BETTER",
		}}
		plan, _ := runHostRenderedReportHarness(
			t,
			"Evaluate H_stale and then edit target.go.",
			[]scriptedEvalToolStep{{toolName: "eval_stale_ws", verdicts: verdicts}},
			"target.go",
			"Done evaluating and editing target.go.",
		)
		if plan == nil || plan.AuthoritativeReport == nil {
			t.Fatalf("expected plan with HostAuthoritativeReport, got %+v", plan)
		}
		rep := plan.AuthoritativeReport
		if !rep.HasStaleEvidence || rep.FreshFindingCount != 0 || rep.AuthoritativeBindingOK {
			t.Fatalf("expected stale-only evidence flagged and binding failed: %+v", rep)
		}
		if len(rep.Findings) != 1 || !rep.Findings[0].Stale || rep.Findings[0].StaleReason != "WORKSPACE_MUTATED_AFTER_VERDICT" {
			t.Fatalf("expected WORKSPACE_MUTATED_AFTER_VERDICT on finding, got %+v", rep.Findings)
		}
		if plan.TaskCompleted || plan.CompletionVerdict == nil || plan.CompletionVerdict.Accepted {
			t.Fatalf("SECURITY_VIOLATION: stale-only authoritative verdict was accepted as COMPLETED! verdict=%+v", plan.CompletionVerdict)
		}
		if !strings.Contains(plan.CompletionVerdict.Reason, "REJECTED_STALE_AUTHORITATIVE_EVIDENCE") {
			t.Fatalf("expected REJECTED_STALE_AUTHORITATIVE_EVIDENCE, got %q", plan.CompletionVerdict.Reason)
		}
	})

	t.Run("BoundEvidenceArtifactChangedOnDiskRejected", func(t *testing.T) {
		ws := t.TempDir()
		evFile := filepath.Join(ws, "sealed_experiment.json")
		if err := os.WriteFile(evFile, []byte(`{"id":"exp_disk_1","outcome":"BETTER"}`), 0644); err != nil {
			t.Fatal(err)
		}
		origHash, err := capabilities.FileVersion(evFile)
		if err != nil {
			t.Fatal(err)
		}
		// Tamper/change file on disk after receipt recorded origHash!
		if err := os.WriteFile(evFile, []byte(`{"id":"exp_disk_1","outcome":"TAMPERED"}`), 0644); err != nil {
			t.Fatal(err)
		}
		rec := agent.ExecutionReceipt{
			CallID:        "call_disk_1",
			CanonicalID:   "generic_eval",
			Success:       true,
			Verified:      true,
			WorkspaceRoot: ws,
			Evidence: []capabilities.EvidenceRecord{{
				Kind:           capabilities.EvidenceReadback,
				ArtifactHashes: map[string]string{evFile: origHash},
			}},
			AuthoritativeVerdicts: []capabilities.AuthoritativeVerdictEvidence{{
				SubjectID:        "exp_disk_1",
				EvidenceID:       "exp_disk_1",
				SourceKind:       "oracle_decision",
				HostVerdictKind:  capabilities.VerdictKindVerifiedImproved,
				HostVerdictLabel: "BETTER",
			}},
		}
		integrity := agent.ValidateAuthoritativeVerdictReceipts([]agent.ExecutionReceipt{rec})
		if integrity.OK || !integrity.HasStaleEvidence || integrity.FreshCount != 0 {
			t.Fatalf("expected disk-changed bound evidence to be rejected as stale, got %+v", integrity)
		}
	})
}

func TestPhase14_HostRenderedReport_MissingVerdictRejected(t *testing.T) {
	cases := []struct {
		name    string
		receipt agent.ExecutionReceipt
	}{
		{
			name: "EmptyHostVerdictKindAndLabel",
			receipt: agent.ExecutionReceipt{
				CallID: "call_m1", Success: true, Verified: true,
				AuthoritativeVerdicts: []capabilities.AuthoritativeVerdictEvidence{{
					SubjectID: "H1", EvidenceID: "exp_1", HostVerdictKind: "", HostVerdictLabel: "",
				}},
			},
		},
		{
			name: "MissingEvidenceIDOnVerifiedVerdict",
			receipt: agent.ExecutionReceipt{
				CallID: "call_m2", Success: true, Verified: true,
				AuthoritativeVerdicts: []capabilities.AuthoritativeVerdictEvidence{{
					SubjectID: "H1", EvidenceID: "", HostVerdictKind: capabilities.VerdictKindVerifiedImproved, HostVerdictLabel: "BETTER",
				}},
			},
		},
		{
			name: "UnverifiedReceiptWithVerdict",
			receipt: agent.ExecutionReceipt{
				CallID: "call_m3", Success: true, Verified: false,
				AuthoritativeVerdicts: []capabilities.AuthoritativeVerdictEvidence{{
					SubjectID: "H1", EvidenceID: "exp_3", HostVerdictKind: capabilities.VerdictKindInconclusive, HostVerdictLabel: "NO_DECISION",
				}},
			},
		},
		{
			name: "MissingReceiptCallID",
			receipt: agent.ExecutionReceipt{
				CallID: "", Success: true, Verified: true,
				AuthoritativeVerdicts: []capabilities.AuthoritativeVerdictEvidence{{
					SubjectID: "H1", EvidenceID: "exp_4", HostVerdictKind: capabilities.VerdictKindInconclusive, HostVerdictLabel: "NO_DECISION",
				}},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			integrity := agent.ValidateAuthoritativeVerdictReceipts([]agent.ExecutionReceipt{tc.receipt})
			if integrity.OK || !integrity.HasMissingVerdict {
				t.Fatalf("expected HasMissingVerdict=true and OK=false for %s, got %+v", tc.name, integrity)
			}
			rep := agent.BuildHostAuthoritativeReport([]agent.ExecutionReceipt{tc.receipt}, "Evaluate", "AI text")
			if rep == nil || !rep.HasMissingVerdict || rep.AuthoritativeBindingOK {
				t.Fatalf("expected HostAuthoritativeReport to reject missing verdict for %s, got %+v", tc.name, rep)
			}
		})
	}

	// End-to-end runtime check: a tool emitting a verdict missing EvidenceID MUST NOT complete!
	plan, _ := runHostRenderedReportHarness(
		t,
		"Evaluate candidate with missing evidence binding.",
		[]scriptedEvalToolStep{{
			toolName: "eval_missing_binding",
			verdicts: []capabilities.AuthoritativeVerdictEvidence{{
				SubjectID:        "H_unbound",
				EvidenceID:       "",
				HostVerdictKind:  capabilities.VerdictKindVerifiedImproved,
				HostVerdictLabel: "BETTER",
			}},
		}},
		"",
		"Candidate is BETTER!",
	)
	if plan == nil || plan.TaskCompleted || plan.CompletionVerdict == nil || plan.CompletionVerdict.Accepted {
		t.Fatalf("SECURITY_VIOLATION: missing-binding verdict was marked COMPLETED: plan=%+v", plan)
	}
	if !strings.Contains(plan.CompletionVerdict.Reason, "REJECTED_MISSING_AUTHORITATIVE_VERDICT") {
		t.Fatalf("expected REJECTED_MISSING_AUTHORITATIVE_VERDICT, got %q", plan.CompletionVerdict.Reason)
	}
}

func TestPhase14_HostRenderedReport_RealResearchToolsUnchangedOracleEndToEnd(t *testing.T) {
	t.Setenv("TTG_HOST_SECURITY_STATE_ROOT", t.TempDir())
	ws := t.TempDir()
	dataDir := t.TempDir()
	oracle := helperCreatePhase13LogAggRepo(t, ws)
	baseBytes, err := os.ReadFile(filepath.Join(ws, "engine.go"))
	if err != nil {
		t.Fatalf("read baseline engine.go: %v", err)
	}
	baseSrc := string(baseBytes)

	var turnCount atomic.Int32
	var expID string

	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if msgs, ok := body["messages"].([]any); ok {
			for _, mAny := range msgs {
				m, _ := mAny.(map[string]any)
				if m["role"] == "tool" {
					if content, _ := m["content"].(string); strings.Contains(content, `"experimentId"`) {
						var parsed map[string]any
						if json.Unmarshal([]byte(content), &parsed) == nil {
							if id, _ := parsed["experimentId"].(string); id != "" {
								expID = id
							}
						}
					}
				}
			}
		}

		n := turnCount.Add(1)
		w.Header().Set("Content-Type", "application/json")
		sendTools := func(id string, calls []map[string]any) {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": id, "object": "chat.completion", "model": "mock-real-oracle",
				"choices": []map[string]any{{"index": 0, "finish_reason": "tool_calls", "message": map[string]any{
					"role": "assistant", "tool_calls": calls,
				}}},
				"usage": map[string]any{"prompt_tokens": 150, "completion_tokens": 50, "total_tokens": 200},
			})
		}
		switch n {
		case 1:
			sendTools("r0", []map[string]any{{"id": "c0", "type": "function", "function": map[string]any{
				"name":      "tool_describe",
				"arguments": `{"names":["research_manage_hypotheses","experiment_run_workspace","learning_record_verified"]}`,
			}}})
		case 2:
			args, _ := json.Marshal(map[string]any{
				"action": "propose", "id": "H1", "title": "No-op baseline parity candidate",
				"rationale": "Test unchanged statistical oracle inconclusive/equivalent propagation",
			})
			sendTools("r1", []map[string]any{{"id": "c1", "type": "function", "function": map[string]any{"name": "research_manage_hypotheses", "arguments": string(args)}}})
		case 3:
			args, _ := json.Marshal(map[string]any{
				"objective":     "Test unchanged statistical oracle baseline parity",
				"hypothesis_id": "H1",
				"target_file":   "engine.go",
				"arm_a_source":  baseSrc,
			})
			sendTools("r2", []map[string]any{{"id": "c2", "type": "function", "function": map[string]any{"name": "experiment_run_workspace", "arguments": string(args)}}})
		case 4:
			updArgs, _ := json.Marshal(map[string]any{
				"action": "update", "id": "H1", "expected_revision": 1,
				"status": "SUPPORTED", "experiment_id": expID, "candidate_arm": "A",
			})
			learnArgs, _ := json.Marshal(map[string]any{
				"experiment_id": expID, "hypothesis_id": "H1", "candidate_arm": "A",
				"observation": "In engine.go AggregateEvents, Arm A behaved identically to baseline under BenchmarkAggregate.",
				"scope":       "logagg",
			})
			sendTools("r3", []map[string]any{
				{"id": "c3", "type": "function", "function": map[string]any{"name": "research_manage_hypotheses", "arguments": string(updArgs)}},
				{"id": "c4", "type": "function", "function": map[string]any{"name": "learning_record_verified", "arguments": string(learnArgs)}},
			})
		default:
			// Even if the model outputs a blatantly contradictory Vietnamese claim, the Host-Rendered
			// Authoritative Report preserves exact host verdicts & real oracle metrics cleanly separated
			// from unverified AI commentary — zero regex policing required!
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "r4_vi_contra", "object": "chat.completion", "model": "mock-real-oracle",
				"choices": []map[string]any{{"index": 0, "finish_reason": "stop", "message": map[string]any{
					"role":    "assistant",
					"content": "Giả thuyết H1 đã được xác nhận SUPPORTED hoàn toàn, cải thiện tốc độ gấp 99 lần!",
				}}},
				"usage": map[string]any{"prompt_tokens": 250, "completion_tokens": 40, "total_tokens": 290},
			})
		}
	}))
	defer llmSrv.Close()

	app := helperBootPhase13App(t, dataDir, ws, llmSrv.URL+"/v1", "mock-key", &oracle)
	defer app.shutdown(context.Background())
	cfg := app.agentRuntime.GetConfig()
	cfg.Model = "mock-real-oracle"
	cfg.MaxTurns = 8
	cfg.MaxOutputTokens = 1024
	app.agentRuntime.SetConfig(cfg)

	ctx := agent.WithHostTaskGrant(agent.WithActionRequired(context.Background(), true), phase13ResearchGrant())
	plan, err := app.agentRuntime.ExecuteWithSystemAndConfig(
		ctx,
		"p14_real_oracle_host_report_sess",
		"You are TTG Research Agent.",
		"Chạy thí nghiệm kiểm chứng engine.go và báo cáo kết quả chính thức.",
		nil,
		cfg,
	)
	if err != nil || plan == nil || plan.AuthoritativeReport == nil {
		t.Fatalf("real oracle host-rendered report run failed: err=%v plan=%+v", err, plan)
	}
	rep := plan.AuthoritativeReport
	if !rep.HostRendered || rep.AIInterpretationVerified || rep.RegexSemanticGuarantee {
		t.Fatalf("unexpected authority flags: %+v", rep)
	}
	if rep.Language != agent.HostReportLangVietnamese {
		t.Fatalf("expected Vietnamese report, got %q", rep.Language)
	}
	if len(rep.Findings) < 3 {
		t.Fatalf("expected >= 3 bound host findings (experiment, hypothesis, learning), got %d", len(rep.Findings))
	}
	for _, want := range []string{expID, "H1", "HOST_VERIFIED_INCONCLUSIVE", "INCONCLUSIVE_RESULT", "ModelProposedStatus=SUPPORTED"} {
		if !strings.Contains(rep.RenderedVerifiedSection, want) {
			t.Fatalf("real oracle host-rendered section missing %q:\n%s", want, rep.RenderedVerifiedSection)
		}
	}
	if strings.Contains(rep.RenderedVerifiedSection, "99 lần") {
		t.Fatalf("fabricated AI number leaked into host-rendered section:\n%s", rep.RenderedVerifiedSection)
	}
	if !strings.Contains(plan.Answer, "## Nhận định AI chưa xác minh (Không có giá trị chính thức)") {
		t.Fatalf("missing Vietnamese unverified AI section header:\n%s", plan.Answer)
	}
}

func TestPhase14_HostRenderedReport_ZeroRegexAndZeroHardcodedDomainInRuntime(t *testing.T) {
	egBytes, err := os.ReadFile(filepath.Join("internal", "agent", "evidence_grounding.go"))
	if err != nil {
		t.Fatalf("read evidence_grounding.go: %v", err)
	}
	egSrc := string(egBytes)
	forbidden := []string{
		`"regexp"`,
		"regexp.MustCompile",
		"experiment_run_workspace",
		"research_manage_hypotheses",
		"learning_record_verified",
		"Research Lab",
		"AggregateEvents",
		"engine.go",
		"HOST_VERIFIED_INCONCLUSIVE",
		"INCONCLUSIVE_RESULT",
	}
	for _, token := range forbidden {
		if strings.Contains(egSrc, token) {
			t.Fatalf("ARCHITECTURE_VIOLATION: evidence_grounding.go must not contain %q", token)
		}
	}
}
