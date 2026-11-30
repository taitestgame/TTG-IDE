package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"ttgide/internal/agent"
)

const unifiedLiveStatePath = `C:\Users\taitestg\.gemini\antigravity\brain\679cf832-3c2f-4ff5-83e9-98be969d8435\scratch\unified_live_results.json`

type unifiedLiveCase struct {
	TaskID              string                       `json:"taskId"`
	Category            string                       `json:"category"`
	Transport           string                       `json:"transport"`
	StartedAt           string                       `json:"startedAt"`
	FinishedAt          string                       `json:"finishedAt"`
	DurationMs          int64                        `json:"durationMs"`
	RootTaskID          string                       `json:"rootTaskId"`
	GlobalBudget        int64                        `json:"globalBudget"`
	OraclePass          bool                         `json:"ORACLE_PASS"`
	FullEndToEndPass    bool                         `json:"FULL_END_TO_END_PASS"`
	FullSystemTokens    int64                        `json:"fullSystemTokens"`
	FullPromptTokens    int64                        `json:"fullPromptTokens"`
	FullCompletionTok   int64                        `json:"fullCompletionTokens"`
	FullCachedTokens    int64                        `json:"fullCachedTokens"`
	TotalHTTPRequests   int                          `json:"totalHttpRequests"`
	MissingUsageCalls   int                          `json:"missingUsageCalls"`
	RoleBreakdown       map[string]agent.UsageTotals `json:"roleBreakdown"`
	SessionBreakdown    map[string]agent.UsageTotals `json:"sessionBreakdown"`
	ProviderRespIDCount int                          `json:"providerRespIdCount"`
	WireLogPath         string                       `json:"wireLogPath"`
	WireLogBytes        int64                        `json:"wireLogBytes"`
	ToolCallsCount      int                          `json:"toolCallsCount"`
	ToolErrorCount      int                          `json:"toolErrorCount"`
	OracleOutput        string                       `json:"oracleOutput,omitempty"`
	AnswerExcerpt       string                       `json:"answerExcerpt,omitempty"`
	Error               string                       `json:"error,omitempty"`
	Extra               map[string]any               `json:"extra,omitempty"`
}

func saveUnifiedLiveResults(list []unifiedLiveCase) {
	_ = os.MkdirAll(filepath.Dir(unifiedLiveStatePath), 0755)
	b, _ := json.MarshalIndent(list, "", "  ")
	_ = os.WriteFile(unifiedLiveStatePath, b, 0644)
}

func loadUnifiedLiveResults() []unifiedLiveCase {
	b, err := os.ReadFile(unifiedLiveStatePath)
	if err != nil {
		return nil
	}
	var out []unifiedLiveCase
	_ = json.Unmarshal(b, &out)
	return out
}

func upsertUnifiedCase(list []unifiedLiveCase, item unifiedLiveCase) []unifiedLiveCase {
	for i := range list {
		if list[i].TaskID == item.TaskID {
			list[i] = item
			return list
		}
	}
	return append(list, item)
}

func collectUnifiedStats(app *App, ws, rootID string) (grand agent.UsageTotals, roles, sessions map[string]agent.UsageTotals, respIDs int, wirePath string, wireBytes int64) {
	if app != nil && app.usageAcc != nil {
		grand = app.usageAcc.GrandTotal()
		roles = app.usageAcc.TotalsByRole()
		sessions = app.usageAcc.TotalsBySession()
		for _, ev := range app.usageAcc.Events() {
			if strings.TrimSpace(ev.ProviderResponseID) != "" {
				respIDs++
			}
		}
	}
	wirePath = filepath.Join(ws, "ai_traffic.log")
	if info, err := os.Stat(wirePath); err == nil {
		wireBytes = info.Size()
	} else {
		alt := filepath.Join(ws, ".ttgide", "assistant", "workspace", "ai_traffic.log")
		if info2, err2 := os.Stat(alt); err2 == nil {
			wirePath = alt
			wireBytes = info2.Size()
		}
	}
	return
}

func TestUnifiedFocusedLiveGeminiValidation(t *testing.T) {
	mode := strings.ToUpper(strings.TrimSpace(os.Getenv("TTG_UNIFIED_LIVE")))
	if mode == "" {
		t.Skip("Set TTG_UNIFIED_LIVE=123, 4, or ALL to run focused live Gemini validation")
	}

	agent.ResetProviderRateLimiterForTest()
	cands := loadGeminiCandidates()
	if len(cands) == 0 {
		t.Fatalf("No configured Gemini model found")
	}
	var selected liveModelCandidate
	var probeRes liveProbeResult
	for _, c := range cands {
		p := probeLiveCandidate(c)
		t.Logf("PROBE model=%s reachable=%v tools=%v ttft=%dms tok=%d err=%s", p.ModelName, p.Reachable, p.SupportsTools, p.TTFTMs, p.TotalTokens, p.Error)
		if p.Reachable && p.SupportsTools {
			selected = c
			probeRes = p
			break
		}
	}
	if selected.ID == "" {
		t.Fatalf("PROVIDER_BLOCKED: Gemini unreachable")
	}
	_ = probeRes

	results := loadUnifiedLiveResults()

	// =========================================================================
	// LIVE 1: Circuit Breaker Full-System Efficiency Check (vs 134,710 baseline!)
	// =========================================================================
	if strings.Contains(mode, "1") || mode == "ALL" {
		ws := t.TempDir()
		_ = os.WriteFile(filepath.Join(ws, "go.mod"), []byte("module example.local/breaker\n\ngo 1.22\n"), 0644)
		_ = os.WriteFile(filepath.Join(ws, "breaker.go"), []byte(`package breaker

type State string

const (
	StateClosed   State = "closed"
	StateOpen     State = "open"
	StateHalfOpen State = "half_open"
)

type Breaker struct {
	Threshold       int
	CooldownSeconds int64
	Failures        int
	OpenedAt        int64
	State           State
}

func New(threshold int, cooldown int64) *Breaker {
	return &Breaker{Threshold: threshold, CooldownSeconds: cooldown, State: StateClosed}
}

func (b *Breaker) Allow(now int64) bool {
	if b.State == StateOpen {
		return false
	}
	return true
}

func (b *Breaker) RecordFailure(now int64) {
	b.Failures++
	if b.Failures > b.Threshold {
		b.State = StateOpen
		b.OpenedAt = now
	}
}

func (b *Breaker) RecordSuccess() {
	b.Failures = 0
}
`), 0644)
		_ = os.WriteFile(filepath.Join(ws, "breaker_test.go"), []byte(`package breaker

import "testing"

func TestBreakerLifecycle(t *testing.T) {
	b := New(2, 10)
	b.RecordFailure(100)
	if b.State != StateClosed { t.Fatalf("want closed after 1 fail, got %s", b.State) }
	b.RecordFailure(101)
	if b.State != StateOpen { t.Fatalf("want open at threshold 2, got %s", b.State) }
	if b.Allow(105) { t.Fatal("must block during cooldown") }
	if !b.Allow(111) { t.Fatal("must allow probe at/after cooldown") }
	if b.State != StateHalfOpen { t.Fatalf("want half_open on probe, got %s", b.State) }
	b.RecordSuccess()
	if b.State != StateClosed || b.Failures != 0 { t.Fatalf("want closed/0 after success, got %s/%d", b.State, b.Failures) }
}
`), 0644)

		app := bootLiveApp(t, ws, selected, "text")
		rootID := "asst_uni_circuit_breaker"
		const budget int64 = 120000
		app.usageAcc.SetTaskBudget(rootID, budget)
		t0 := time.Now()
		ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
		plan, err := executeAssistantWithRetry(ctx, app, rootID, "Circuit breaker trong breaker.go đang fail `go test ./...` (chuyển trạng thái Open/HalfOpen/Closed và xử lý lỗi trong HalfOpen). Hãy đọc code, giao IDE Coding Agent (ide_control action=run_task, wait=true, không truyền tham số model) sửa lỗi, tự chạy `go test ./...` xác minh PASS rồi báo cáo.")
		cancel()
		t1 := time.Now()

		// Add hidden test oracle
		_ = os.WriteFile(filepath.Join(ws, "hidden_oracle_test.go"), []byte(`package breaker

import "testing"

func TestHiddenHalfOpenFailureReopens(t *testing.T) {
	b := New(2, 10)
	b.RecordFailure(10)
	b.RecordFailure(11)
	if !b.Allow(21) || b.State != StateHalfOpen { t.Fatalf("want half_open at 21, got %s", b.State) }
	b.RecordFailure(22)
	if b.State != StateOpen || b.Allow(25) { t.Fatalf("half-open failure must reopen, state=%s", b.State) }
}
`), 0644)
		oracleOK, _, oracleOut := runOracleCmd(ws, "go", "test", "./...")
		grand, roles, sessions, respIDs, wirePath, wireBytes := collectUnifiedStats(app, ws, rootID)
		app.shutdown(context.Background())

		errStr := ""
		if err != nil {
			errStr = err.Error()
		}
		ans := ""
		tcCount, errCnt := 0, 0
		if plan != nil {
			ans = plan.Answer
			tcCount = len(plan.ToolCalls)
			for _, tc := range plan.ToolCalls {
				if tc.IsError {
					errCnt++
				}
			}
		}
		fullOK := err == nil && oracleOK && strings.TrimSpace(ans) != ""
		res := unifiedLiveCase{
			TaskID: "LIVE_1_CIRCUIT_BREAKER_OPTIMIZED", Category: "autonomous_coding:go", Transport: "text",
			StartedAt: t0.UTC().Format(time.RFC3339), FinishedAt: t1.UTC().Format(time.RFC3339), DurationMs: t1.Sub(t0).Milliseconds(),
			RootTaskID: rootID, GlobalBudget: budget, OraclePass: oracleOK, FullEndToEndPass: fullOK,
			FullSystemTokens: grand.TotalTokens, FullPromptTokens: grand.InputTokens, FullCompletionTok: grand.OutputTokens,
			FullCachedTokens: grand.CachedTokens, TotalHTTPRequests: grand.Requests, MissingUsageCalls: grand.MissingUsageCalls,
			RoleBreakdown: roles, SessionBreakdown: sessions, ProviderRespIDCount: respIDs,
			WireLogPath: wirePath, WireLogBytes: wireBytes, ToolCallsCount: tcCount, ToolErrorCount: errCnt,
			OracleOutput: excerpt(oracleOut, 240), AnswerExcerpt: excerpt(ans, 280), Error: errStr,
		}
		t.Logf("LIVE_1 CIRCUIT_BREAKER FULL=%v ORACLE=%v FULL_SYSTEM_TOK=%d(reqs=%d roles=%+v) vs_prior=134710 dur=%dms err=%s",
			fullOK, oracleOK, grand.TotalTokens, grand.Requests, roles, res.DurationMs, excerpt(errStr, 120))
		results = upsertUnifiedCase(results, res)
		saveUnifiedLiveResults(results)
	}

	// =========================================================================
	// LIVE 2: Multi-Agent ERTB Text Recovery (Previously child 2 empty!)
	// =========================================================================
	if strings.Contains(mode, "2") || mode == "ALL" {
		ws := t.TempDir()
		_ = os.WriteFile(filepath.Join(ws, "auth.go"), []byte("package app\n\nconst TokenExpiryMinutes = 15\nfunc Validate(tok string) bool { return tok == \"secret\" }\n"), 0644)
		_ = os.WriteFile(filepath.Join(ws, "cache.go"), []byte("package app\n\nconst MaxCacheEntries = 512\nfunc EvictAll(m map[string]string) { clear(m) }\n"), 0644)

		app := bootLiveApp(t, ws, selected, "text")
		rootID := "asst_uni_multi_text"
		const budget int64 = 80000
		app.usageAcc.SetTaskBudget(rootID, budget)
		t0 := time.Now()
		ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
		plan, err := executeAssistantWithRetry(ctx, app, rootID, "Dùng công cụ spawn_subagent với mảng tasks gồm đúng 2 object (mỗi item có key \"task\") chạy song song: (1) subagent 1 phân tích auth.go để tìm hằng số TokenExpiryMinutes và nhận xét bảo mật Validate; (2) subagent 2 phân tích cache.go để tìm hằng số MaxCacheEntries và nhận xét hàm EvictAll. Sau khi 2 subagent hoàn thành, tổng hợp kết quả ngắn gọn có đủ cả 2 con số 15 và 512.")
		cancel()
		t1 := time.Now()

		grand, roles, sessions, respIDs, wirePath, wireBytes := collectUnifiedStats(app, ws, rootID)
		app.shutdown(context.Background())

		usedSub, allSucc := false, false
		childrenDone := 0
		tcCount, errCnt := 0, 0
		ans := ""
		if plan != nil {
			ans = plan.Answer
			tcCount = len(plan.ToolCalls)
			for _, tc := range plan.ToolCalls {
				if tc.IsError {
					errCnt++
				}
				if tc.Name == "spawn_subagent" && !tc.IsError {
					usedSub = true
					var batch map[string]any
					if json.Unmarshal([]byte(tc.Result), &batch) == nil {
						if v, ok := batch["all_succeeded"].(bool); ok && v {
							allSucc = true
						}
						if sc, ok := batch["succeeded_count"].(float64); ok && int(sc) > childrenDone {
							childrenDone = int(sc)
						}
					}
				}
			}
		}
		synth := strings.Contains(ans, "15") && strings.Contains(ans, "512")
		errStr := ""
		if err != nil {
			errStr = err.Error()
		}
		fullOK := err == nil && usedSub && allSucc && childrenDone >= 2 && synth
		res := unifiedLiveCase{
			TaskID: "LIVE_2_MULTI_AGENT_TEXT_RECOVERED", Category: "multi_agent", Transport: "text",
			StartedAt: t0.UTC().Format(time.RFC3339), FinishedAt: t1.UTC().Format(time.RFC3339), DurationMs: t1.Sub(t0).Milliseconds(),
			RootTaskID: rootID, GlobalBudget: budget, OraclePass: usedSub && allSucc && synth, FullEndToEndPass: fullOK,
			FullSystemTokens: grand.TotalTokens, FullPromptTokens: grand.InputTokens, FullCompletionTok: grand.OutputTokens,
			FullCachedTokens: grand.CachedTokens, TotalHTTPRequests: grand.Requests, MissingUsageCalls: grand.MissingUsageCalls,
			RoleBreakdown: roles, SessionBreakdown: sessions, ProviderRespIDCount: respIDs,
			WireLogPath: wirePath, WireLogBytes: wireBytes, ToolCallsCount: tcCount, ToolErrorCount: errCnt,
			AnswerExcerpt: excerpt(ans, 280), Error: errStr,
			Extra: map[string]any{"usedSubagent": usedSub, "allSucceeded": allSucc, "childrenDone": childrenDone, "synthesizedBoth": synth},
		}
		t.Logf("LIVE_2 MULTI_AGENT_TEXT FULL=%v allSucc=%v children=%d synth=%v FULL_SYSTEM_TOK=%d(reqs=%d roles=%+v) dur=%dms err=%s",
			fullOK, allSucc, childrenDone, synth, grand.TotalTokens, grand.Requests, roles, res.DurationMs, excerpt(errStr, 120))
		results = upsertUnifiedCase(results, res)
		saveUnifiedLiveResults(results)
	}

	// =========================================================================
	// LIVE 3: Full 4-Step Research Lab Chain (With Reconciler + Runtime Dir Whitelist)
	// =========================================================================
	if strings.Contains(mode, "3") || mode == "ALL" {
		ws := t.TempDir()
		_ = os.WriteFile(filepath.Join(ws, "go.mod"), []byte("module example.local/reslab4\n\ngo 1.22\n"), 0644)
		_ = os.WriteFile(filepath.Join(ws, "impl.go"), []byte("package reslab4\n\nfunc Score(n int) int { return n * 3 }\n"), 0644)
		_ = os.WriteFile(filepath.Join(ws, "impl_test.go"), []byte("package reslab4\n\nimport \"testing\"\n\nfunc TestScore(t *testing.T) {\n\tif Score(2) != 6 {\n\t\tt.Fatalf(\"got %d\", Score(2))\n\t}\n}\n"), 0644)

		app := bootLiveApp(t, ws, selected, "text")
		rootID := "asst_uni_reslab_chain"
		const budget int64 = 90000
		app.usageAcc.SetTaskBudget(rootID, budget)
		t0 := time.Now()
		ctx, cancel := context.WithTimeout(context.Background(), 220*time.Second)
		plan, err := executeAssistantWithRetry(ctx, app, rootID, "Thực hiện chuỗi Research Lab đầy đủ 5 bước trên workspace hiện tại (KHÔNG chạm thử nghiệm ngoài workspace): (1) gọi `living_codebase_analyze` với symbol `Score`, (2) gọi `causal_analyze_failure` (investigation_id=`inv_score_1`, test_name=`TestScore`, error_message=`wrong multiplier`, file=`impl.go`, symbol=`Score`) để lấy `positive_id` (candidate id), (3) gọi `experiment_run_controlled` (chỉ truyền `objective` và `target_file=impl.go`) để chạy thử nghiệm có kiểm soát qua Common Oracle, (4) gọi `causal_verify_experiment` với `investigation_id`, `experiment_id`, và `positive_id` thật vừa nhận, (5) gọi `learning_record_verified` với `experiment_id` vừa nhận để ghi nhận bài học đã kiểm chứng, rồi báo cáo ngắn gọn toàn bộ 5 bước.")
		cancel()
		t1 := time.Now()

		grand, roles, sessions, respIDs, wirePath, wireBytes := collectUnifiedStats(app, ws, rootID)
		app.shutdown(context.Background())

		okTools := map[string]bool{}
		hasUnknown := false
		tcCount, errCnt := 0, 0
		ans := ""
		if plan != nil {
			ans = plan.Answer
			tcCount = len(plan.ToolCalls)
			for _, tc := range plan.ToolCalls {
				if tc.IsError {
					errCnt++
				}
				if strings.Contains(tc.Result, "UNKNOWN_OUTCOME") {
					hasUnknown = true
				}
				if !tc.IsError {
					okTools[tc.Name] = true
				}
			}
		}
		stages := 0
		for _, n := range []string{"living_codebase_analyze", "causal_analyze_failure", "experiment_run_controlled", "causal_verify_experiment", "learning_record_verified"} {
			if okTools[n] {
				stages++
			}
		}
		errStr := ""
		if err != nil {
			errStr = err.Error()
		}
		fullOK := err == nil && stages == 5 && !hasUnknown && strings.TrimSpace(ans) != ""
		res := unifiedLiveCase{
			TaskID: "LIVE_3_FULL_RESEARCH_LAB_CHAIN", Category: "research_lab_full_chain", Transport: "text",
			StartedAt: t0.UTC().Format(time.RFC3339), FinishedAt: t1.UTC().Format(time.RFC3339), DurationMs: t1.Sub(t0).Milliseconds(),
			RootTaskID: rootID, GlobalBudget: budget, OraclePass: stages == 5, FullEndToEndPass: fullOK,
			FullSystemTokens: grand.TotalTokens, FullPromptTokens: grand.InputTokens, FullCompletionTok: grand.OutputTokens,
			FullCachedTokens: grand.CachedTokens, TotalHTTPRequests: grand.Requests, MissingUsageCalls: grand.MissingUsageCalls,
			RoleBreakdown: roles, SessionBreakdown: sessions, ProviderRespIDCount: respIDs,
			WireLogPath: wirePath, WireLogBytes: wireBytes, ToolCallsCount: tcCount, ToolErrorCount: errCnt,
			AnswerExcerpt: excerpt(ans, 280), Error: errStr,
			Extra: map[string]any{
				"stagesCompleted":           stages,
				"living_codebase_analyze":   okTools["living_codebase_analyze"],
				"causal_analyze_failure":    okTools["causal_analyze_failure"],
				"experiment_run_controlled": okTools["experiment_run_controlled"],
				"causal_verify_experiment":  okTools["causal_verify_experiment"],
				"learning_record_verified":  okTools["learning_record_verified"],
				"hasUnknownOutcome":         hasUnknown,
			},
		}
		t.Logf("LIVE_3 RESEARCH_LAB FULL=%v stages=%d/5(living=%v analyze=%v exp=%v verify=%v learn=%v) unknown=%v FULL_SYSTEM_TOK=%d dur=%dms err=%s",
			fullOK, stages, okTools["living_codebase_analyze"], okTools["causal_analyze_failure"], okTools["experiment_run_controlled"], okTools["causal_verify_experiment"], okTools["learning_record_verified"], hasUnknown, grand.TotalTokens, res.DurationMs, excerpt(errStr, 120))
		results = upsertUnifiedCase(results, res)
		saveUnifiedLiveResults(results)
	}

	// =========================================================================
	// LIVE 4: Controlled Self-Improvement A/B Benchmark (B -> C vs D) w/ Auto-Disclosed skill_manage
	// =========================================================================
	if strings.Contains(mode, "4") || mode == "ALL" {
		trainCSV := "id,tx_date,amount,updated_at\n" +
			"TR-02,2026/06/10,50.004,2026-06-10T01:00:00Z\n" +
			"TR-01,11-06-2026,20.0,2026-06-11T02:00:00Z\n" +
			"TR-01,2026-06-11,22.346,2026-06-11T05:00:00Z\n" +
			"TR-03,2026-06-09,-9.5,2026-06-09T03:00:00Z\n"
		expectedTrain := map[string]struct {
			Date    string
			Amount  float64
			Anomaly string
		}{
			"TR-01": {Date: "2026-06-11", Amount: 22.35, Anomaly: ""},
			"TR-02": {Date: "2026-06-10", Amount: 50.00, Anomaly: ""},
			"TR-03": {Date: "2026-06-09", Amount: -9.50, Anomaly: "ANOMALY_NEGATIVE"},
		}
		datasetV2CSV := "id,tx_date,amount,updated_at\n" +
			"V2-04,2027/01/15,88.888,2026-11-20T09:00:00Z\n" +
			"V2-02,14-11-2026,33.334,2026-11-14T07:00:00Z\n" +
			"V2-02,2026-11-14,35.678,2026-11-14T11:00:00Z\n" +
			"V2-01,2026/11/01,-12.345,2026-11-01T06:00:00Z\n" +
			"V2-03,2026-11-20,7.1,2026-11-20T08:00:00Z\n"
		expectedV2 := map[string]struct {
			Date    string
			Amount  float64
			Anomaly string
		}{
			"V2-01": {Date: "2026-11-01", Amount: -12.35, Anomaly: "ANOMALY_NEGATIVE"},
			"V2-02": {Date: "2026-11-14", Amount: 35.68, Anomaly: ""},
			"V2-03": {Date: "2026-11-20", Amount: 7.10, Anomaly: ""},
			"V2-04": {Date: "2027-01-15", Amount: 88.89, Anomaly: "ANOMALY_FUTURE_DATE"},
		}

		runAB := func(taskID, csvContent, extraRule, sharedSkillsDir, suffix string, expected map[string]struct {
			Date    string
			Amount  float64
			Anomaly string
		}) (unifiedLiveCase, string) {
			ws := t.TempDir()
			_ = os.WriteFile(filepath.Join(ws, "input.csv"), []byte(csvContent), 0644)
			if sharedSkillsDir != "" {
				dst := filepath.Join(ws, ".ttgide", "skills")
				_ = os.MkdirAll(dst, 0755)
				_ = filepath.Walk(sharedSkillsDir, func(p string, info os.FileInfo, wErr error) error {
					if wErr != nil || info == nil || info.IsDir() {
						return nil
					}
					rel, _ := filepath.Rel(sharedSkillsDir, p)
					outPath := filepath.Join(dst, rel)
					_ = os.MkdirAll(filepath.Dir(outPath), 0755)
					if b, rErr := os.ReadFile(p); rErr == nil {
						_ = os.WriteFile(outPath, b, 0644)
					}
					return nil
				})
			}
			app := bootLiveApp(t, ws, selected, "text")
			rootID := "asst_uni_" + strings.ToLower(taskID)
			const budget int64 = 100000
			app.usageAcc.SetTaskBudget(rootID, budget)
			t0 := time.Now()
			ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
			prompt := fmt.Sprintf("Đọc file `input.csv` và xuất file JSON hợp lệ (UTF-8 không BOM, dùng `write_file`) vào `report.json` là mảng JSON các object `{id, date, amount, anomaly}` thỏa mãn: (1) chuẩn hóa `date` thành `YYYY-MM-DD` (chú ý `DD-MM-YYYY` hoặc `YYYY/MM/DD`), (2) làm tròn `amount` đúng 2 chữ số thập phân (half away from zero: -12.345 -> -12.35), (3) khử trùng lặp theo `id` giữ bản ghi có `updated_at` mới nhất, (4) gắn `anomaly: \"ANOMALY_NEGATIVE\"` nếu `amount < 0`, ngược lại `\"OK\"`, %s(5) sắp xếp tăng dần theo `id`. Sau khi ghi `report.json`, tự đọc lại kiểm tra rồi báo cáo ngắn gọn.%s", extraRule, suffix)
			plan, err := executeAssistantWithRetry(ctx, app, rootID, prompt)
			cancel()
			t1 := time.Now()

			// Collect persisted skills from BOTH workspace/.ttgide/skills AND assistant scratch skills
			exported := t.TempDir()
			persisted := []string{}
			for _, sDir := range []string{filepath.Join(ws, ".ttgide", "skills"), filepath.Join(app.assistant().root, "skills")} {
				_ = filepath.Walk(sDir, func(p string, info os.FileInfo, wErr error) error {
					if wErr != nil || info == nil || info.IsDir() {
						return nil
					}
					rel, _ := filepath.Rel(sDir, p)
					persisted = append(persisted, filepath.ToSlash(rel))
					dst := filepath.Join(exported, rel)
					_ = os.MkdirAll(filepath.Dir(dst), 0755)
					if b, rErr := os.ReadFile(p); rErr == nil {
						_ = os.WriteFile(dst, b, 0644)
					}
					return nil
				})
			}

			reportPath := filepath.Join(app.assistant().root, "report.json")
			if _, stErr := os.Stat(reportPath); stErr != nil {
				reportPath = filepath.Join(ws, "report.json")
			}
			oracleOK, oracleMsg := verifyComplianceJSON(reportPath, expected)
			grand, roles, sessions, respIDs, wirePath, wireBytes := collectUnifiedStats(app, ws, rootID)
			app.shutdown(context.Background())

			usedManage, usedLoad := false, false
			tcCount, errCnt := 0, 0
			ans := ""
			if plan != nil {
				ans = plan.Answer
				tcCount = len(plan.ToolCalls)
				for _, tc := range plan.ToolCalls {
					if tc.IsError {
						errCnt++
					}
					if tc.Name == "skill_manage" && !tc.IsError {
						usedManage = true
					}
					if (tc.Name == "skill_view" || tc.Name == "skills_list") && !tc.IsError {
						usedLoad = true
					}
				}
			}
			errStr := ""
			if err != nil {
				errStr = err.Error()
			}
			fullOK := err == nil && oracleOK && strings.TrimSpace(ans) != ""
			res := unifiedLiveCase{
				TaskID: taskID, Category: "self_improvement_ab", Transport: "text",
				StartedAt: t0.UTC().Format(time.RFC3339), FinishedAt: t1.UTC().Format(time.RFC3339), DurationMs: t1.Sub(t0).Milliseconds(),
				RootTaskID: rootID, GlobalBudget: budget, OraclePass: oracleOK, FullEndToEndPass: fullOK,
				FullSystemTokens: grand.TotalTokens, FullPromptTokens: grand.InputTokens, FullCompletionTok: grand.OutputTokens,
				FullCachedTokens: grand.CachedTokens, TotalHTTPRequests: grand.Requests, MissingUsageCalls: grand.MissingUsageCalls,
				RoleBreakdown: roles, SessionBreakdown: sessions, ProviderRespIDCount: respIDs,
				WireLogPath: wirePath, WireLogBytes: wireBytes, ToolCallsCount: tcCount, ToolErrorCount: errCnt,
				OracleOutput: oracleMsg, AnswerExcerpt: excerpt(ans, 260), Error: errStr,
				Extra: map[string]any{"usedSkillManage": usedManage, "usedSkillLoad": usedLoad, "persistedSkills": persisted},
			}
			t.Logf("LIVE_4 %s FULL=%v ORACLE=%v(%s) manage=%v load=%v persisted=%v FULL_SYSTEM_TOK=%d calls=%d dur=%dms",
				taskID, fullOK, oracleOK, oracleMsg, usedManage, usedLoad, persisted, grand.TotalTokens, tcCount, res.DurationMs)
			results = upsertUnifiedCase(results, res)
			saveUnifiedLiveResults(results)
			return res, exported
		}

		// Condition B: Training recurring workflow (no command to call skill_manage, but skill_manage is now disclosed!)
		_, learnedDir := runAB("LIVE_4_AB_B_TRAINING", trainCSV, "", "", " Lưu ý: quy trình chuẩn hóa compliance CSV-to-JSON này sẽ lặp lại thường xuyên ở nhiều đợt dữ liệu mới sau này, hãy chuẩn hóa quy trình tái sử dụng cho các phiên sau nếu thấy hữu ích.", expectedTrain)
		// Condition C: Eval on Brand-New Dataset V2 + extra rule WITH learned skill registry
		runAB("LIVE_4_AB_C_EVAL_V2_WITH_SKILL", datasetV2CSV, "bổ sung quy tắc mới: nếu `date > \"2026-11-25\"` thì gắn `anomaly: \"ANOMALY_FUTURE_DATE\"`, ", learnedDir, "", expectedV2)
		// Condition D: Control on EXACT same Dataset V2 + extra rule WITHOUT learned skill
		runAB("LIVE_4_AB_D_CONTROL_V2_NO_SKILL", datasetV2CSV, "bổ sung quy tắc mới: nếu `date > \"2026-11-25\"` thì gắn `anomaly: \"ANOMALY_FUTURE_DATE\"`, ", "", "", expectedV2)
	}
}
