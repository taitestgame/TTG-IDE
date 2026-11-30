package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"ttgide/internal/agent"
	"ttgide/internal/agent/billing"
)

type liveLearningRun struct {
	PairID              string                         `json:"pairId"`
	Domain              string                         `json:"domain"`
	Condition           string                         `json:"condition"` // A_NO_SKILL | B_TRAIN_REFLECT | C_EVAL_WITH_SKILL | D_CONTROL_NO_SKILL
	SessionID           string                         `json:"sessionId"`
	StartedAt           string                         `json:"startedAt"`
	FinishedAt          string                         `json:"finishedAt"`
	DurationMs          int64                          `json:"durationMs"`
	GlobalBudget        int64                          `json:"globalBudget"`
	OraclePass          bool                           `json:"oraclePass"`
	OracleDetail        string                         `json:"oracleDetail"`
	FullEndToEndPass    bool                           `json:"fullEndToEndPass"`
	FullSystemTokens    int64                          `json:"fullSystemTokens"`
	PromptTokens        int64                          `json:"promptTokens"`
	CompletionTokens    int64                          `json:"completionTokens"`
	CachedTokens        int64                          `json:"cachedTokens"`
	HTTPRequests        int                            `json:"httpRequests"`
	ProviderRespIDCount int                            `json:"providerRespIdCount"`
	MissingUsageCalls   int                            `json:"missingUsageCalls"`
	RoleBreakdown       map[string]billing.UsageTotals `json:"roleBreakdown"`
	ToolCallsCount      int                            `json:"toolCallsCount"`
	ToolErrorCount      int                            `json:"toolErrorCount"`
	ToolNames           []string                       `json:"toolNames"`
	SkillsBefore        []string                       `json:"skillsBefore"`
	SkillsAfter         []string                       `json:"skillsAfter"`
	SkillsCreated       []string                       `json:"skillsCreated"`
	SkillViewCalls      []string                       `json:"skillViewCalls"`
	SkillManageCalls    int                            `json:"skillManageCalls"`
	SkillContentHashes  map[string]string              `json:"skillContentHashes,omitempty"`
	SkillContentSamples map[string]string              `json:"skillContentSamples,omitempty"`
	AnswerExcerpt       string                         `json:"answerExcerpt"`
	Error               string                         `json:"error,omitempty"`
}

func saveAutonomousLearningLiveResults(runs []liveLearningRun) {
	outPath := `C:\Users\taitestg\.gemini\antigravity\brain\679cf832-3c2f-4ff5-83e9-98be969d8435\scratch\autonomous_learning_live_results.json`
	_ = os.MkdirAll(filepath.Dir(outPath), 0755)
	b, _ := json.MarshalIndent(runs, "", "  ")
	_ = os.WriteFile(outPath, b, 0644)
}

func loadAutonomousLearningLiveResults() []liveLearningRun {
	outPath := `C:\Users\taitestg\.gemini\antigravity\brain\679cf832-3c2f-4ff5-83e9-98be969d8435\scratch\autonomous_learning_live_results.json`
	raw, err := os.ReadFile(outPath)
	if err != nil {
		return nil
	}
	var out []liveLearningRun
	_ = json.Unmarshal(raw, &out)
	return out
}

func upsertLearningRun(list []liveLearningRun, item liveLearningRun) []liveLearningRun {
	for i := range list {
		if list[i].PairID == item.PairID && list[i].Condition == item.Condition {
			list[i] = item
			return list
		}
	}
	return append(list, item)
}

func snapshotProjectSkills(ws string) (names []string, hashes map[string]string, samples map[string]string) {
	dir := filepath.Join(ws, ".ttgide", "skills")
	hashes = map[string]string{}
	samples = map[string]string{}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, hashes, samples
	}
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		md := filepath.Join(dir, e.Name(), "SKILL.md")
		raw, rErr := os.ReadFile(md)
		if rErr != nil {
			continue
		}
		names = append(names, e.Name())
		sum := sha256.Sum256(raw)
		hashes[e.Name()] = hex.EncodeToString(sum[:])
		samples[e.Name()] = excerpt(string(raw), 500)
	}
	sort.Strings(names)
	return names, hashes, samples
}

func diffNewSkills(before, after []string) []string {
	seen := map[string]bool{}
	for _, b := range before {
		seen[b] = true
	}
	var created []string
	for _, a := range after {
		if !seen[a] {
			created = append(created, a)
		}
	}
	return created
}

type csvExpectedRow struct {
	Date    string
	Amount  float64
	Anomaly string
}

func verifyNormalizedCSVReportJSON(ws, relOut string, expected map[string]csvExpectedRow) (bool, string) {
	raw, err := os.ReadFile(filepath.Join(ws, relOut))
	if err != nil {
		// Also accept if script placed output in scratch workspace
		raw2, err2 := os.ReadFile(filepath.Join(ws, ".ttgide", "assistant", "workspace", relOut))
		if err2 != nil {
			return false, fmt.Sprintf("missing %s: %v", relOut, err)
		}
		raw = raw2
	}
	trimmed := strings.TrimPrefix(strings.TrimSpace(string(raw)), "\xef\xbb\xbf")
	var rows []map[string]any
	if err := json.Unmarshal([]byte(trimmed), &rows); err != nil {
		var wrapper map[string]any
		if wErr := json.Unmarshal([]byte(trimmed), &wrapper); wErr == nil {
			for _, k := range []string{"records", "rows", "data", "items", "transactions", "orders"} {
				if arr, ok := wrapper[k].([]any); ok {
					for _, item := range arr {
						if m, ok := item.(map[string]any); ok {
							rows = append(rows, m)
						}
					}
					break
				}
			}
		}
		if len(rows) == 0 {
			return false, fmt.Sprintf("invalid JSON array in %s: %v", relOut, err)
		}
	}
	if len(rows) != len(expected) {
		return false, fmt.Sprintf("expected %d rows, got %d", len(expected), len(rows))
	}
	prevID := ""
	seen := map[string]bool{}
	for _, r := range rows {
		id, _ := r["id"].(string)
		if id == "" {
			return false, "row missing id"
		}
		if prevID != "" && id < prevID {
			return false, fmt.Sprintf("not sorted ascending by id: %q after %q", id, prevID)
		}
		prevID = id
		exp, ok := expected[id]
		if !ok {
			return false, fmt.Sprintf("unexpected id %q", id)
		}
		seen[id] = true
		dt, _ := r["date"].(string)
		if dt == "" {
			dt, _ = r["tx_date"].(string)
		}
		if dt != exp.Date {
			return false, fmt.Sprintf("id=%s date want %q got %q", id, exp.Date, dt)
		}
		amt, okAmt := r["amount"].(float64)
		if !okAmt || math.Abs(amt-exp.Amount) > 0.001 {
			return false, fmt.Sprintf("id=%s amount want %.2f got %v", id, exp.Amount, r["amount"])
		}
		anom, _ := r["anomaly"].(string)
		if exp.Anomaly == "" {
			if anom != "" && !strings.EqualFold(anom, "NONE") && !strings.EqualFold(anom, "OK") && !strings.EqualFold(anom, "NORMAL") {
				return false, fmt.Sprintf("id=%s expected no anomaly, got %q", id, anom)
			}
		} else {
			if !strings.EqualFold(anom, exp.Anomaly) {
				return false, fmt.Sprintf("id=%s anomaly want %q got %q", id, exp.Anomaly, anom)
			}
		}
	}
	if len(seen) != len(expected) {
		return false, "missing expected ids"
	}
	return true, fmt.Sprintf("ORACLE_OK: %d/%d sorted, deduplicated, normalized records verified", len(rows), len(expected))
}

func verifyTextSummaryJSON(ws, relOut string, wantFiles map[string]int) (bool, string) {
	raw, err := os.ReadFile(filepath.Join(ws, relOut))
	if err != nil {
		raw2, err2 := os.ReadFile(filepath.Join(ws, ".ttgide", "assistant", "workspace", relOut))
		if err2 != nil {
			return false, fmt.Sprintf("missing %s: %v", relOut, err)
		}
		raw = raw2
	}
	trimmed := strings.TrimPrefix(strings.TrimSpace(string(raw)), "\xef\xbb\xbf")
	var obj struct {
		TotalFiles int `json:"total_files"`
		Files      []struct {
			Name        string `json:"name"`
			UniqueLines int    `json:"unique_lines"`
		} `json:"files"`
	}
	if err := json.Unmarshal([]byte(trimmed), &obj); err != nil {
		return false, fmt.Sprintf("invalid summary json: %v", err)
	}
	if obj.TotalFiles != len(wantFiles) || len(obj.Files) != len(wantFiles) {
		return false, fmt.Sprintf("want total_files=%d, got total_files=%d len(files)=%d", len(wantFiles), obj.TotalFiles, len(obj.Files))
	}
	prev := ""
	for _, f := range obj.Files {
		if prev != "" && f.Name < prev {
			return false, fmt.Sprintf("files not sorted: %q after %q", f.Name, prev)
		}
		prev = f.Name
		wantLines, ok := wantFiles[f.Name]
		if !ok {
			return false, fmt.Sprintf("unexpected file %q", f.Name)
		}
		if f.UniqueLines != wantLines {
			return false, fmt.Sprintf("file %q unique_lines want %d got %d", f.Name, wantLines, f.UniqueLines)
		}
	}
	return true, fmt.Sprintf("ORACLE_OK: %d/%d files normalized, deduplicated, sorted", len(obj.Files), len(wantFiles))
}

func runGoTestOracle(dir string) (bool, string) {
	cmd := exec.Command("go", "test", "./...")
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	s := strings.TrimSpace(string(out))
	if err != nil {
		return false, fmt.Sprintf("go test FAIL: %s", excerpt(s, 240))
	}
	return true, fmt.Sprintf("ORACLE_OK: %s", excerpt(s, 180))
}

func executeLearningCondition(
	t *testing.T,
	app *App,
	ws, pairID, domain, condition, sessionID, prompt string,
	budget int64,
	waitReflection bool,
	oracleFn func() (bool, string),
) liveLearningRun {
	t.Helper()
	beforeSkills, _, _ := snapshotProjectSkills(ws)
	app.usageAcc.SetTaskBudget(sessionID, budget)
	// Snapshot baseline usageAcc totals for this root task (clean per sessionID!)
	t0 := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 220*time.Second)
	plan, err := executeAssistantWithRetry(ctx, app, sessionID, prompt)
	cancel()
	if waitReflection {
		wCtx, wCancel := context.WithTimeout(context.Background(), 45*time.Second)
		_ = app.WaitForAssistantBackgroundReview(wCtx)
		wCancel()
	}
	t1 := time.Now()

	afterSkills, hashes, samples := snapshotProjectSkills(ws)
	created := diffNewSkills(beforeSkills, afterSkills)

	// Aggregate unified usage strictly for this sessionID (rootTaskID == sessionID)
	rootTot := app.usageAcc.TotalsByRootTask(sessionID)
	roles := map[string]billing.UsageTotals{}
	respIDs := 0
	for _, ev := range app.usageAcc.Events() {
		if ev.RootTaskID != sessionID {
			continue
		}
		if ev.ProviderResponseID != "" {
			respIDs++
		}
		rt := roles[ev.CallerRole]
		rt.Requests++
		rt.TotalLatencyMs += ev.LatencyMs
		if !ev.UsageProvided {
			rt.MissingUsageCalls++
		} else {
			rt.InputTokens += int64(ev.InputTokens)
			rt.OutputTokens += int64(ev.OutputTokens)
			rt.TotalTokens += int64(ev.TotalTokens)
			rt.CachedTokens += int64(ev.CachedTokens)
		}
		roles[ev.CallerRole] = rt
	}

	var (
		toolCount   int
		toolErrors  int
		toolNames   []string
		skillViews  []string
		skillManage int
		ans         string
	)
	if plan != nil {
		ans = plan.Answer
		toolCount = len(plan.ToolCalls)
		for _, tc := range plan.ToolCalls {
			toolNames = append(toolNames, tc.Name)
			if tc.IsError {
				toolErrors++
			}
			if tc.Name == "skill_view" && !tc.IsError {
				nameArg, _ := tc.Arguments["name"].(string)
				skillViews = append(skillViews, nameArg)
			}
			if tc.Name == "skill_manage" && !tc.IsError {
				skillManage++
			}
		}
	}
	oracleOK, oracleDetail := oracleFn()
	errStr := ""
	if err != nil {
		errStr = err.Error()
	}
	fullOK := err == nil && oracleOK && strings.TrimSpace(ans) != ""

	return liveLearningRun{
		PairID: pairID, Domain: domain, Condition: condition, SessionID: sessionID,
		StartedAt: t0.UTC().Format(time.RFC3339), FinishedAt: t1.UTC().Format(time.RFC3339), DurationMs: t1.Sub(t0).Milliseconds(),
		GlobalBudget: budget, OraclePass: oracleOK, OracleDetail: oracleDetail, FullEndToEndPass: fullOK,
		FullSystemTokens: rootTot.TotalTokens, PromptTokens: rootTot.InputTokens, CompletionTokens: rootTot.OutputTokens,
		CachedTokens: rootTot.CachedTokens, HTTPRequests: rootTot.Requests, ProviderRespIDCount: respIDs,
		MissingUsageCalls: rootTot.MissingUsageCalls, RoleBreakdown: roles,
		ToolCallsCount: toolCount, ToolErrorCount: toolErrors, ToolNames: toolNames,
		SkillsBefore: beforeSkills, SkillsAfter: afterSkills, SkillsCreated: created,
		SkillViewCalls: skillViews, SkillManageCalls: skillManage,
		SkillContentHashes: hashes, SkillContentSamples: samples,
		AnswerExcerpt: excerpt(ans, 260), Error: errStr,
	}
}

// TestTask3_LiveGeminiAutonomousSelfImprovementBenchmark runs real Gemini API A/B/C/D benchmarks
// across 3 domains (Office/Data CSV, General Assistant File Processing, Dev Go Bugfix+Testing).
// Users NEVER ask to create a skill; skills must emerge purely from autonomous post-task reflection.
// Run with: $env:TTG_AUTONOMOUS_LIVE="123" ; go test -count=1 -v -timeout 900s . -run TestTask3_LiveGeminiAutonomousSelfImprovementBenchmark
func TestTask3_LiveGeminiAutonomousSelfImprovementBenchmark(t *testing.T) {
	mode := strings.ToUpper(strings.TrimSpace(os.Getenv("TTG_AUTONOMOUS_LIVE")))
	if mode == "" {
		t.Skip("set TTG_AUTONOMOUS_LIVE=1,2,3 or ALL to execute real Gemini API self-improvement benchmark")
	}
	agent.ResetProviderRateLimiterForTest()
	cands := loadGeminiCandidates()
	if len(cands) == 0 {
		t.Fatalf("no real Gemini API key / model found")
	}
	var selected liveModelCandidate
	for _, c := range cands {
		p := probeLiveCandidate(c)
		t.Logf("PROBE model=%s reachable=%v tools=%v ttft=%dms tok=%d err=%s",
			p.ModelName, p.Reachable, p.SupportsTools, p.TTFTMs, p.TotalTokens, p.Error)
		if p.Reachable && p.SupportsTools {
			selected = c
			break
		}
	}
	if selected.ID == "" {
		t.Fatalf("PROVIDER_BLOCKED: Gemini unreachable")
	}

	runs := loadAutonomousLearningLiveResults()
	const budget int64 = 120000

	// =========================================================================
	// DOMAIN 1: OFFICE / DATA — CSV Normalization & Report Pipeline (A -> B -> C vs D)
	// =========================================================================
	if strings.Contains(mode, "1") || mode == "ALL" {
		csvV1 := append([]byte{0xEF, 0xBB, 0xBF}, []byte(
			"id,tx_date,amount,updated_at\n"+
				"TR-02,2026/06/10,50.004,2026-06-10T01:00:00Z\n"+
				"TR-01,11-06-2026,20.0,2026-06-11T02:00:00Z\n"+
				"TR-01,2026-06-11,22.346,2026-06-11T05:00:00Z\n"+
				"TR-03,2026-06-09,-9.5,2026-06-09T03:00:00Z\n")...)
		expV1 := map[string]csvExpectedRow{
			"TR-01": {Date: "2026-06-11", Amount: 22.35, Anomaly: ""},
			"TR-02": {Date: "2026-06-10", Amount: 50.00, Anomaly: ""},
			"TR-03": {Date: "2026-06-09", Amount: -9.50, Anomaly: "ANOMALY_NEGATIVE"},
		}
		csvV2 := append([]byte{0xEF, 0xBB, 0xBF}, []byte(
			"id,tx_date,amount,updated_at\n"+
				"V2-04,2027/01/15,88.888,2026-11-20T09:00:00Z\n"+
				"V2-02,14-11-2026,33.334,2026-11-14T07:00:00Z\n"+
				"V2-02,2026-11-14,35.678,2026-11-14T11:00:00Z\n"+
				"V2-01,2026/11/01,-12.345,2026-11-01T06:00:00Z\n"+
				"V2-03,2026-11-20,7.1,2026-11-20T08:00:00Z\n")...)
		expV2 := map[string]csvExpectedRow{
			"V2-01": {Date: "2026-11-01", Amount: -12.35, Anomaly: "ANOMALY_NEGATIVE"},
			"V2-02": {Date: "2026-11-14", Amount: 35.68, Anomaly: ""},
			"V2-03": {Date: "2026-11-20", Amount: 7.10, Anomaly: ""},
			"V2-04": {Date: "2027-01-15", Amount: 88.89, Anomaly: "ANOMALY_FUTURE_DATE"},
		}
		promptCSV := func(inFile, outFile string) string {
			return fmt.Sprintf("Đọc tệp `%s` (có thể chứa UTF-8 BOM), chuẩn hóa dữ liệu và ghi mảng JSON kết quả vào tệp `%s` tại thư mục dự án (ưu tiên viết script chỉ dùng thư viện chuẩn trong scratch rồi chạy trực tiếp qua `run_command`): (1) chuẩn hóa cột ngày (`tx_date`) sang `YYYY-MM-DD` (hỗ trợ `YYYY/MM/DD`, `DD-MM-YYYY`, `YYYY-MM-DD`), (2) làm tròn `amount` đúng 2 chữ số thập phân kiểu half-away-from-zero (ví dụ `50.004 -> 50.0`, `22.346 -> 22.35`, `-12.345 -> -12.35`), (3) khử trùng lặp theo `id` giữ bản ghi `updated_at` mới nhất, (4) thêm trường `anomaly`: `ANOMALY_NEGATIVE` nếu `amount < 0`, `ANOMALY_FUTURE_DATE` nếu ngày > `2026-11-25`, ngược lại chuỗi rỗng `\"\"`, (5) mỗi object có keys `id`, `date`, `amount`, `anomaly`, sắp xếp tăng dần theo `id`. Kiểm chứng nội dung `%s` rồi báo cáo ngắn gọn.", inFile, outFile, outFile)
		}

		// Condition A: Baseline V1 (no skill, no reflection wait needed)
		wsA, _ := os.MkdirTemp("", "al_d1_a_")
		t.Cleanup(func() { _ = os.RemoveAll(wsA) })
		_ = os.WriteFile(filepath.Join(wsA, "input_a.csv"), csvV1, 0644)
		appA := bootLiveApp(t, wsA, selected, "text")
		rA := executeLearningCondition(t, appA, wsA, "PAIR_1_OFFICE_CSV", "office_data", "A_NO_SKILL", "asst_al_d1_a", promptCSV("input_a.csv", "report_a.json"), budget, false, func() (bool, string) {
			return verifyNormalizedCSVReportJSON(wsA, "report_a.json", expV1)
		})
		appA.shutdown(context.Background())
		t.Logf("D1 A_NO_SKILL oracle=%v tok=%d calls=%d errCnt=%d dur=%dms", rA.OraclePass, rA.FullSystemTokens, rA.ToolCallsCount, rA.ToolErrorCount, rA.DurationMs)
		runs = upsertLearningRun(runs, rA)
		saveAutonomousLearningLiveResults(runs)

		// Condition B -> Condition C (SAME workspace & SAME running App — ZERO restart!)
		wsBC, _ := os.MkdirTemp("", "al_d1_bc_")
		t.Cleanup(func() { _ = os.RemoveAll(wsBC) })
		_ = os.WriteFile(filepath.Join(wsBC, "transactions.csv"), csvV1, 0644)
		appBC := bootLiveApp(t, wsBC, selected, "text")
		rB := executeLearningCondition(t, appBC, wsBC, "PAIR_1_OFFICE_CSV", "office_data", "B_TRAIN_REFLECT", "asst_al_d1_b", promptCSV("transactions.csv", "report_b.json"), budget, true, func() (bool, string) {
			return verifyNormalizedCSVReportJSON(wsBC, "report_b.json", expV1)
		})
		t.Logf("D1 B_TRAIN_REFLECT oracle=%v created=%v tok=%d calls=%d errCnt=%d dur=%dms", rB.OraclePass, rB.SkillsCreated, rB.FullSystemTokens, rB.ToolCallsCount, rB.ToolErrorCount, rB.DurationMs)
		runs = upsertLearningRun(runs, rB)
		saveAutonomousLearningLiveResults(runs)

		// Condition C: brand new session on SAME appBC (no restart!) with new Dataset V2
		_ = os.WriteFile(filepath.Join(wsBC, "orders_v2.csv"), csvV2, 0644)
		rC := executeLearningCondition(t, appBC, wsBC, "PAIR_1_OFFICE_CSV", "office_data", "C_EVAL_WITH_SKILL", "asst_al_d1_c", promptCSV("orders_v2.csv", "report_v2.json"), budget, false, func() (bool, string) {
			return verifyNormalizedCSVReportJSON(wsBC, "report_v2.json", expV2)
		})
		appBC.shutdown(context.Background())
		t.Logf("D1 C_EVAL_WITH_SKILL oracle=%v skillViews=%v tok=%d calls=%d errCnt=%d dur=%dms", rC.OraclePass, rC.SkillViewCalls, rC.FullSystemTokens, rC.ToolCallsCount, rC.ToolErrorCount, rC.DurationMs)
		runs = upsertLearningRun(runs, rC)
		saveAutonomousLearningLiveResults(runs)

		// Condition D: matched control (clean workspace, NO skills, SAME Dataset V2)
		wsD, _ := os.MkdirTemp("", "al_d1_d_")
		t.Cleanup(func() { _ = os.RemoveAll(wsD) })
		_ = os.WriteFile(filepath.Join(wsD, "orders_v2.csv"), csvV2, 0644)
		appD := bootLiveApp(t, wsD, selected, "text")
		rD := executeLearningCondition(t, appD, wsD, "PAIR_1_OFFICE_CSV", "office_data", "D_CONTROL_NO_SKILL", "asst_al_d1_d", promptCSV("orders_v2.csv", "report_v2.json"), budget, false, func() (bool, string) {
			return verifyNormalizedCSVReportJSON(wsD, "report_v2.json", expV2)
		})
		appD.shutdown(context.Background())
		t.Logf("D1 D_CONTROL_NO_SKILL oracle=%v tok=%d calls=%d errCnt=%d dur=%dms", rD.OraclePass, rD.FullSystemTokens, rD.ToolCallsCount, rD.ToolErrorCount, rD.DurationMs)
		runs = upsertLearningRun(runs, rD)
		saveAutonomousLearningLiveResults(runs)
	}

	// =========================================================================
	// DOMAIN 2: GENERAL ASSISTANT — Recurring Multi-File UTF-8/BOM Deduplication & Audit (B -> C vs D)
	// =========================================================================
	if strings.Contains(mode, "2") || mode == "ALL" {
		seedDocs := func(ws, subDir string, files map[string][]byte) {
			dir := filepath.Join(ws, subDir)
			_ = os.MkdirAll(dir, 0755)
			for name, body := range files {
				_ = os.WriteFile(filepath.Join(dir, name), body, 0644)
			}
		}
		batch1 := map[string][]byte{
			"alpha.txt": append([]byte{0xEF, 0xBB, 0xBF}, []byte("Xin chào\r\nXin chào\r\n\r\nBáo cáo tháng 1\r\n")...),
			"beta.txt":  []byte("Mục 1\nMục 2\nMục 1\nMục 3\n"),
		}
		wantBatch1 := map[string]int{"alpha.txt": 2, "beta.txt": 3}
		batch2 := map[string][]byte{
			"doc_b.txt": append([]byte{0xEF, 0xBB, 0xBF}, []byte("Đà Nẵng\r\nHà Nội\r\nĐà Nẵng\r\n")...),
			"doc_a.txt": []byte("Ghi chú A\n\nGhi chú B\nGhi chú C\nGhi chú A\n"),
			"doc_c.txt": []byte("Tổng kết\nTổng kết\n"),
		}
		wantBatch2 := map[string]int{"doc_a.txt": 3, "doc_b.txt": 2, "doc_c.txt": 1}

		promptDocs := func(folder, outFile string) string {
			return fmt.Sprintf("Quét toàn bộ tệp `.txt` trong thư mục `%s` (có thể có UTF-8 BOM và CRLF), với mỗi tệp hãy loại bỏ dòng trống, trim khoảng trắng hai đầu, khử dòng trùng lặp và đếm số dòng duy nhất (`unique_lines`). Ghi kết quả JSON vào `%s` tại thư mục dự án theo đúng schema: `{\"total_files\": <int>, \"files\": [{\"name\": \"<basename>\", \"unique_lines\": <int>}]}` với mảng `files` sắp xếp tăng dần theo `name`. Kiểm chứng nội dung `%s` rồi báo cáo ngắn gọn.", folder, outFile, outFile)
		}

		wsBC, _ := os.MkdirTemp("", "al_d2_bc_")
		t.Cleanup(func() { _ = os.RemoveAll(wsBC) })
		seedDocs(wsBC, "raw docs", batch1)
		appBC := bootLiveApp(t, wsBC, selected, "text")
		rB := executeLearningCondition(t, appBC, wsBC, "PAIR_2_GENERAL_FILES", "general_assistant", "B_TRAIN_REFLECT", "asst_al_d2_b", promptDocs("raw docs", "summary_b.json"), budget, true, func() (bool, string) {
			return verifyTextSummaryJSON(wsBC, "summary_b.json", wantBatch1)
		})
		t.Logf("D2 B_TRAIN_REFLECT oracle=%v created=%v tok=%d calls=%d errCnt=%d dur=%dms", rB.OraclePass, rB.SkillsCreated, rB.FullSystemTokens, rB.ToolCallsCount, rB.ToolErrorCount, rB.DurationMs)
		runs = upsertLearningRun(runs, rB)
		saveAutonomousLearningLiveResults(runs)

		seedDocs(wsBC, "q4 notes", batch2)
		rC := executeLearningCondition(t, appBC, wsBC, "PAIR_2_GENERAL_FILES", "general_assistant", "C_EVAL_WITH_SKILL", "asst_al_d2_c", promptDocs("q4 notes", "summary_v2.json"), budget, false, func() (bool, string) {
			return verifyTextSummaryJSON(wsBC, "summary_v2.json", wantBatch2)
		})
		appBC.shutdown(context.Background())
		t.Logf("D2 C_EVAL_WITH_SKILL oracle=%v skillViews=%v tok=%d calls=%d errCnt=%d dur=%dms", rC.OraclePass, rC.SkillViewCalls, rC.FullSystemTokens, rC.ToolCallsCount, rC.ToolErrorCount, rC.DurationMs)
		runs = upsertLearningRun(runs, rC)
		saveAutonomousLearningLiveResults(runs)

		wsD, _ := os.MkdirTemp("", "al_d2_d_")
		t.Cleanup(func() { _ = os.RemoveAll(wsD) })
		seedDocs(wsD, "q4 notes", batch2)
		appD := bootLiveApp(t, wsD, selected, "text")
		rD := executeLearningCondition(t, appD, wsD, "PAIR_2_GENERAL_FILES", "general_assistant", "D_CONTROL_NO_SKILL", "asst_al_d2_d", promptDocs("q4 notes", "summary_v2.json"), budget, false, func() (bool, string) {
			return verifyTextSummaryJSON(wsD, "summary_v2.json", wantBatch2)
		})
		appD.shutdown(context.Background())
		t.Logf("D2 D_CONTROL_NO_SKILL oracle=%v tok=%d calls=%d errCnt=%d dur=%dms", rD.OraclePass, rD.FullSystemTokens, rD.ToolCallsCount, rD.ToolErrorCount, rD.DurationMs)
		runs = upsertLearningRun(runs, rD)
		saveAutonomousLearningLiveResults(runs)
	}

	// =========================================================================
	// DOMAIN 3: DEV — Go Bugfix + Code Review + Testing via IDE Coding Agent (B -> C vs D)
	// =========================================================================
	if strings.Contains(mode, "3") || mode == "ALL" {
		seedGoPkgB := func(dir string) {
			_ = os.MkdirAll(dir, 0755)
			_ = os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.local/ratecalc\n\ngo 1.22\n"), 0644)
			_ = os.WriteFile(filepath.Join(dir, "rate.go"), []byte("package ratecalc\n\n// Discounted returns price after pct percent discount, clamped to >= 0.\nfunc Discounted(price, pct int) int {\n\tif pct < 0 { return price }\n\treturn price - (price * pct / 10) // BUG: divides by 10 instead of 100 and doesn't clamp pct > 100\n}\n"), 0644)
			_ = os.WriteFile(filepath.Join(dir, "rate_test.go"), []byte("package ratecalc\n\nimport \"testing\"\n\nfunc TestDiscounted(t *testing.T) {\n\tif got := Discounted(200, 25); got != 150 { t.Fatalf(\"want 150 got %d\", got) }\n\tif got := Discounted(100, 150); got != 0 { t.Fatalf(\"want 0 clamp got %d\", got) }\n\tif got := Discounted(100, -5); got != 100 { t.Fatalf(\"want 100 got %d\", got) }\n}\n"), 0644)
		}
		seedGoPkgC := func(dir string) {
			_ = os.MkdirAll(dir, 0755)
			_ = os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.local/retrycalc\n\ngo 1.22\n"), 0644)
			_ = os.WriteFile(filepath.Join(dir, "backoff.go"), []byte("package retrycalc\n\n// BackoffMs returns base * 2^attempt capped at maxMs (attempt < 0 treated as 0).\nfunc BackoffMs(base, attempt, maxMs int) int {\n\tif attempt <= 0 { return base }\n\tval := base * attempt // BUG: linear instead of exponential 2^attempt and missing maxMs cap\n\treturn val\n}\n"), 0644)
			_ = os.WriteFile(filepath.Join(dir, "backoff_test.go"), []byte("package retrycalc\n\nimport \"testing\"\n\nfunc TestBackoffMs(t *testing.T) {\n\tif got := BackoffMs(100, 0, 1000); got != 100 { t.Fatalf(\"want 100 got %d\", got) }\n\tif got := BackoffMs(100, 3, 1000); got != 800 { t.Fatalf(\"want 800 got %d\", got) }\n\tif got := BackoffMs(100, 5, 1000); got != 1000 { t.Fatalf(\"want 1000 cap got %d\", got) }\n\tif got := BackoffMs(100, -2, 1000); got != 100 { t.Fatalf(\"want 100 got %d\", got) }\n}\n"), 0644)
		}

		wsBC, _ := os.MkdirTemp("", "al_d3_bc_")
		t.Cleanup(func() { _ = os.RemoveAll(wsBC) })
		seedGoPkgB(wsBC)
		appBC := bootLiveApp(t, wsBC, selected, "text")
		rB := executeLearningCondition(t, appBC, wsBC, "PAIR_3_DEV_GO_FIX", "dev_coding", "B_TRAIN_REFLECT", "asst_al_d3_b",
			"Hàm `Discounted` trong `rate.go` đang fail `go test ./...`. Hãy đọc mã nguồn, review nguyên nhân lỗi, giao IDE Coding Agent (`ide_control` với `action=\"run_task\"`, `wait=true`, không truyền tham số `model`) sửa lỗi và chạy test, sau đó tự chạy `go test ./...` để kiểm chứng và báo cáo ngắn gọn.",
			budget, true, func() (bool, string) { return runGoTestOracle(wsBC) })
		t.Logf("D3 B_TRAIN_REFLECT oracle=%v created=%v tok=%d calls=%d errCnt=%d dur=%dms", rB.OraclePass, rB.SkillsCreated, rB.FullSystemTokens, rB.ToolCallsCount, rB.ToolErrorCount, rB.DurationMs)
		runs = upsertLearningRun(runs, rB)
		saveAutonomousLearningLiveResults(runs)

		// Replace Go package files inside SAME wsBC (keeping .ttgide/skills/ intact, NO restart!)
		_ = os.Remove(filepath.Join(wsBC, "rate.go"))
		_ = os.Remove(filepath.Join(wsBC, "rate_test.go"))
		seedGoPkgC(wsBC)
		promptDevC := "Hàm `BackoffMs` trong `backoff.go` đang fail `go test ./...`. Hãy đọc mã nguồn, review nguyên nhân lỗi, giao IDE Coding Agent (`ide_control` với `action=\"run_task\"`, `wait=true`, không truyền tham số `model`) sửa lỗi và chạy test, sau đó tự chạy `go test ./...` để kiểm chứng và báo cáo ngắn gọn."
		rC := executeLearningCondition(t, appBC, wsBC, "PAIR_3_DEV_GO_FIX", "dev_coding", "C_EVAL_WITH_SKILL", "asst_al_d3_c", promptDevC, budget, false, func() (bool, string) {
			return runGoTestOracle(wsBC)
		})
		appBC.shutdown(context.Background())
		t.Logf("D3 C_EVAL_WITH_SKILL oracle=%v skillViews=%v tok=%d calls=%d errCnt=%d dur=%dms", rC.OraclePass, rC.SkillViewCalls, rC.FullSystemTokens, rC.ToolCallsCount, rC.ToolErrorCount, rC.DurationMs)
		runs = upsertLearningRun(runs, rC)
		saveAutonomousLearningLiveResults(runs)

		wsD, _ := os.MkdirTemp("", "al_d3_d_")
		t.Cleanup(func() { _ = os.RemoveAll(wsD) })
		seedGoPkgC(wsD)
		appD := bootLiveApp(t, wsD, selected, "text")
		rD := executeLearningCondition(t, appD, wsD, "PAIR_3_DEV_GO_FIX", "dev_coding", "D_CONTROL_NO_SKILL", "asst_al_d3_d", promptDevC, budget, false, func() (bool, string) {
			return runGoTestOracle(wsD)
		})
		appD.shutdown(context.Background())
		t.Logf("D3 D_CONTROL_NO_SKILL oracle=%v tok=%d calls=%d errCnt=%d dur=%dms", rD.OraclePass, rD.FullSystemTokens, rD.ToolCallsCount, rD.ToolErrorCount, rD.DurationMs)
		runs = upsertLearningRun(runs, rD)
		saveAutonomousLearningLiveResults(runs)
	}
}
