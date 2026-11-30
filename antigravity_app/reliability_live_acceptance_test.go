package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
	"ttgide/internal/agent"
)

const reliabilityLiveStatePath = `c:\python\anchuyennganh\TTG-IDE\docs\architecture_audit\_reliability_live_state.json`

type liveAcceptanceCase struct {
	Wave                string                   `json:"wave"`
	TaskID              string                   `json:"taskId"`
	Category            string                   `json:"category"`
	Transport           string                   `json:"transport"`
	StartedAt           string                   `json:"startedAt"`
	FinishedAt          string                   `json:"finishedAt"`
	DurationMs          int64                    `json:"durationMs"`
	ParentSession       string                   `json:"parentSession"`
	ChildTaskID         string                   `json:"childTaskId,omitempty"`
	DelegationState     string                   `json:"delegationState,omitempty"`
	OraclePass          bool                     `json:"ORACLE_PASS"`
	ChildCompleted      bool                     `json:"CHILD_COMPLETED"`
	AssistantVerified   bool                     `json:"ASSISTANT_VERIFIED"`
	UserReportDelivered bool                     `json:"USER_REPORT_DELIVERED"`
	FullEndToEndPass    bool                     `json:"FULL_END_TO_END_PASS"`
	ProviderBlocked     bool                     `json:"PROVIDER_BLOCKED"`
	RuntimeFailed       bool                     `json:"RUNTIME_FAILED"`
	ModelReasoningFail  bool                     `json:"MODEL_REASONING_FAILED"`
	FileChanged         bool                     `json:"fileChanged,omitempty"`
	OracleExitCode      int                      `json:"oracleExitCode"`
	OracleOutput        string                   `json:"oracleOutput,omitempty"`
	PromptTokens        int64                    `json:"promptTokens"`
	CompletionTokens    int64                    `json:"completionTokens"`
	TotalTokens         int64                    `json:"totalTokens"`
	ParentTokens        int64                    `json:"parentTokens"`
	ChildTokens         int64                    `json:"childTokens"`
	SessionTokenMap     map[string]int64         `json:"sessionTokenMap,omitempty"`
	ToolCallsCount      int                      `json:"toolCallsCount"`
	ToolErrorCount      int                      `json:"toolErrorCount"`
	ToolTrace           []map[string]any         `json:"toolTrace"`
	ChildToolTrace      []map[string]any         `json:"childToolTrace,omitempty"`
	AnswerExcerpt       string                   `json:"answerExcerpt,omitempty"`
	Error               string                   `json:"error,omitempty"`
	Extra               map[string]any           `json:"extra,omitempty"`
}

func snapshotUsageBreakdown(app *App, parentSession string) (pt, ct, tt, parentTok, childTok int64, bySess map[string]int64) {
	bySess = map[string]int64{}
	if app == nil || app.usageAcc == nil {
		return
	}
	grand := app.usageAcc.GrandTotal()
	pt, ct, tt = grand.InputTokens, grand.OutputTokens, grand.TotalTokens
	for sid, totals := range app.usageAcc.TotalsBySession() {
		bySess[sid] = totals.TotalTokens
		if sid == parentSession {
			parentTok += totals.TotalTokens
		} else {
			childTok += totals.TotalTokens
		}
	}
	return
}

func extractChildToolTrace(app *App, childID string) []map[string]any {
	if app == nil || childID == "" {
		return nil
	}
	db, rel, err := app.database()
	if err != nil {
		return nil
	}
	defer rel()
	msgs, err := db.GetMessages(childID)
	if err != nil {
		return nil
	}
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Sender == "assistant" && strings.Contains(msgs[i].ID, "_result_") && msgs[i].ToolCallsJSON != "" {
			var plan agent.Plan
			if json.Unmarshal([]byte(msgs[i].ToolCallsJSON), &plan) == nil {
				return extractToolTrace(&plan)
			}
		}
	}
	return nil
}

func saveReliabilityLiveState(results []liveAcceptanceCase) {
	_ = os.MkdirAll(filepath.Dir(reliabilityLiveStatePath), 0755)
	raw, _ := json.MarshalIndent(results, "", "  ")
	_ = os.WriteFile(reliabilityLiveStatePath, raw, 0644)
}

func loadReliabilityLiveState() []liveAcceptanceCase {
	raw, err := os.ReadFile(reliabilityLiveStatePath)
	if err != nil {
		return nil
	}
	var out []liveAcceptanceCase
	_ = json.Unmarshal(raw, &out)
	return out
}

func upsertLiveCase(list []liveAcceptanceCase, item liveAcceptanceCase) []liveAcceptanceCase {
	for i := range list {
		if list[i].TaskID == item.TaskID {
			list[i] = item
			return list
		}
	}
	return append(list, item)
}

// verifyComplianceJSON checks strict deterministic oracle rules for Task 5 A/B benchmark.
func verifyComplianceJSON(path string, expected map[string]struct {
	Date    string
	Amount  float64
	Anomaly string
}) (bool, string) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return false, "missing output json: " + err.Error()
	}
	var records []map[string]any
	if err := json.Unmarshal(raw, &records); err != nil {
		// Also accept {"records":[...]} wrapper
		var env map[string]any
		if e2 := json.Unmarshal(raw, &env); e2 == nil {
			for _, k := range []string{"records", "items", "entries", "data"} {
				if arr, ok := env[k].([]any); ok {
					b, _ := json.Marshal(arr)
					_ = json.Unmarshal(b, &records)
					break
				}
			}
		}
		if len(records) == 0 {
			return false, "invalid json format: " + err.Error()
		}
	}
	if len(records) != len(expected) {
		return false, fmt.Sprintf("expected %d deduplicated records, got %d", len(expected), len(records))
	}
	ids := make([]string, 0, len(records))
	seen := map[string]bool{}
	for _, rec := range records {
		id := ""
		for _, k := range []string{"id", "tx_id", "key", "idempotency_key"} {
			if s, ok := rec[k].(string); ok && s != "" {
				id = strings.TrimSpace(s)
				break
			}
		}
		want, ok := expected[id]
		if !ok {
			return false, fmt.Sprintf("unexpected record id %q", id)
		}
		if seen[id] {
			return false, fmt.Sprintf("duplicate id %q", id)
		}
		seen[id] = true
		ids = append(ids, id)

		dateStr := ""
		for _, k := range []string{"date", "iso_date", "tx_date"} {
			if s, ok := rec[k].(string); ok && s != "" {
				dateStr = strings.TrimSpace(s)
				break
			}
		}
		if dateStr != want.Date {
			return false, fmt.Sprintf("id=%s want date=%q got %q", id, want.Date, dateStr)
		}
		amt, hasAmt := rec["amount"].(float64)
		if !hasAmt {
			return false, fmt.Sprintf("id=%s missing numeric amount", id)
		}
		diff := amt - want.Amount
		if diff < -0.001 || diff > 0.001 {
			return false, fmt.Sprintf("id=%s want amount=%.2f got %.4f", id, want.Amount, amt)
		}
		anom := ""
		for _, k := range []string{"anomaly", "status", "flag"} {
			if s, ok := rec[k].(string); ok && s != "" {
				anom = strings.TrimSpace(strings.ToUpper(s))
				break
			}
		}
		if want.Anomaly != "" && !strings.Contains(anom, want.Anomaly) {
			return false, fmt.Sprintf("id=%s want anomaly %q got %q", id, want.Anomaly, anom)
		}
		if want.Anomaly == "" && strings.Contains(anom, "ANOMALY_") {
			return false, fmt.Sprintf("id=%s expected clean record, got anomaly %q", id, anom)
		}
	}
	if !sort.StringsAreSorted(ids) {
		return false, fmt.Sprintf("records not sorted ascending by id: %v", ids)
	}
	return true, fmt.Sprintf("ORACLE_OK: %d/%d sorted, deduplicated, normalized records verified", len(records), len(expected))
}

func TestReliabilitySequentialLiveAcceptance(t *testing.T) {
	waveReq := strings.ToUpper(strings.TrimSpace(os.Getenv("TTG_LIVE_ACCEPTANCE")))
	if waveReq == "" {
		t.Skip("Set TTG_LIVE_ACCEPTANCE=1, 2, 3, 4, 5, or ALL to run sequential Gemini live acceptance")
	}

	agent.ResetProviderRateLimiterForTest()
	cands := loadGeminiCandidates()
	if len(cands) == 0 {
		t.Fatalf("No configured Gemini model found")
	}
	var selected liveModelCandidate
	for _, c := range cands {
		for attempt := 1; attempt <= 3; attempt++ {
			p := probeLiveCandidate(c)
			t.Logf("PROBE[%d] model=%s reachable=%v tools=%v ttft=%dms err=%s", attempt, p.ModelName, p.Reachable, p.SupportsTools, p.TTFTMs, p.Error)
			if p.Reachable && p.SupportsTools {
				selected = c
				break
			}
			if isProviderBlockErr(p.Error) && !strings.Contains(strings.ToLower(p.Error), "per day") {
				time.Sleep(4 * time.Second)
				continue
			}
			break
		}
		if selected.ID != "" {
			break
		}
	}
	if selected.ID == "" {
		t.Fatalf("PROVIDER_BLOCKED: No reachable Gemini model available")
	}

	results := loadReliabilityLiveState()

	runCoding := func(wave, id, lang, targetFile string, files, hidden map[string]string, prompt, oracleCmd string, oracleArgs []string) liveAcceptanceCase {
		ws := t.TempDir()
		for fn, body := range files {
			_ = os.WriteFile(filepath.Join(ws, fn), []byte(body), 0644)
		}
		before := files[targetFile]
		app := bootLiveApp(t, ws, selected, "text")
		defer app.shutdown(context.Background())

		t0 := time.Now()
		ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
		defer cancel()
		sessID := "asst_rel_" + strings.ToLower(id)
		plan, err := executeAssistantWithRetry(ctx, app, sessID, prompt)
		t1 := time.Now()
		pt, ct, tt, parentTok, childTok, bySess := snapshotUsageBreakdown(app, sessID)

		var childID, delegState string
		if db, rel, dbErr := app.database(); dbErr == nil {
			if rows, rErr := db.ListIDEDelegations(ws, sessID); rErr == nil && len(rows) > 0 {
				childID = rows[0].Child
				delegState = rows[0].State
			}
			rel()
		}
		afterBytes, _ := os.ReadFile(filepath.Join(ws, targetFile))
		changed := string(afterBytes) != before
		for fn, body := range hidden {
			_ = os.WriteFile(filepath.Join(ws, fn), []byte(body), 0644)
		}
		oracleOK, exitCode, oracleOut := runOracleCmd(ws, oracleCmd, oracleArgs...)

		asstVerified := false
		hasUnknown := false
		errCnt := 0
		if plan != nil {
			sawIDE := false
			for _, tc := range plan.ToolCalls {
				if tc.IsError {
					errCnt++
				}
				if strings.Contains(tc.Result, "UNKNOWN_OUTCOME") {
					hasUnknown = true
				}
				if tc.Name == "ide_control" {
					sawIDE = true
				}
				if sawIDE && tc.Name == "run_command" && !tc.IsError {
					asstVerified = true
				}
			}
		}

		errStr := ""
		if err != nil {
			errStr = err.Error()
		}
		oraclePass := oracleOK && changed
		childOK := childID != "" && delegState == "SUCCEEDED"
		reportOK := err == nil && plan != nil && strings.TrimSpace(plan.Answer) != "" && !hasUnknown
		fullOK := oraclePass && childOK && asstVerified && reportOK
		provBlocked := isProviderBlockErr(errStr)
		runtimeFail := !fullOK && !provBlocked && (hasUnknown || strings.Contains(errStr, "checkpoint postimage") || strings.Contains(errStr, "stream ended without") || (err != nil && !strings.Contains(errStr, "turn limit")))
		reasoningFail := !fullOK && !provBlocked && !runtimeFail

		tcCount := 0
		if plan != nil {
			tcCount = len(plan.ToolCalls)
		}
		res := liveAcceptanceCase{
			Wave: wave, TaskID: id, Category: "autonomous_coding:" + lang, Transport: "text",
			StartedAt: t0.UTC().Format(time.RFC3339), FinishedAt: t1.UTC().Format(time.RFC3339), DurationMs: t1.Sub(t0).Milliseconds(),
			ParentSession: sessID, ChildTaskID: childID, DelegationState: delegState,
			OraclePass: oraclePass, ChildCompleted: childOK, AssistantVerified: asstVerified,
			UserReportDelivered: reportOK, FullEndToEndPass: fullOK,
			ProviderBlocked: provBlocked, RuntimeFailed: runtimeFail, ModelReasoningFail: reasoningFail,
			FileChanged: changed, OracleExitCode: exitCode, OracleOutput: excerpt(oracleOut, 260),
			PromptTokens: pt, CompletionTokens: ct, TotalTokens: tt,
			ParentTokens: parentTok, ChildTokens: childTok, SessionTokenMap: bySess,
			ToolCallsCount: tcCount, ToolErrorCount: errCnt,
			ToolTrace:      extractToolTrace(plan),
			ChildToolTrace: extractChildToolTrace(app, childID),
			AnswerExcerpt:  excerpt(func() string { if plan != nil { return plan.Answer }; return "" }(), 320),
			Error:          errStr,
		}
		t.Logf("WAVE_%s %s FULL=%v ORACLE=%v CHILD=%v(%s) VERIFY=%v REPORT=%v RT_FAIL=%v tot=%d(parent=%d child=%d) dur=%dms err=%s",
			wave, id, fullOK, oraclePass, childOK, delegState, asstVerified, reportOK, runtimeFail, tt, parentTok, childTok, res.DurationMs, excerpt(errStr, 140))
		results = upsertLiveCase(results, res)
		saveReliabilityLiveState(results)
		return res
	}

	// =========================================================================
	// WAVE 1: Previously Failing 3 Tasks (NEW_TS_QUERY_PARSER, CODE_5_TS_INVOICE, NEW_GO_TTL_CACHE)
	// =========================================================================
	if waveReq == "1" || waveReq == "ALL" {
		r1 := runCoding("1", "NEW_TS_QUERY_PARSER", "typescript/node", "qparse.mjs",
			map[string]string{
				"qparse.mjs":      "export function parseQuery(qs) {\n  const out = {};\n  for (const part of qs.split('&')) {\n    const [k, v] = part.split('=');\n    out[k] = v;\n  }\n  return out;\n}\n",
				"qparse.test.mjs": "import test from 'node:test';\nimport assert from 'node:assert/strict';\nimport { parseQuery } from './qparse.mjs';\ntest('strips leading ? and decodes + and %20', () => {\n  assert.deepEqual(parseQuery('?a=hello+world&b=foo%20bar'), { a: 'hello world', b: 'foo bar' });\n});\ntest('handles empty string', () => { assert.deepEqual(parseQuery(''), {}); });\n",
			},
			map[string]string{
				"hidden.test.mjs": "import test from 'node:test';\nimport assert from 'node:assert/strict';\nimport { parseQuery } from './qparse.mjs';\ntest('handles missing value', () => { assert.deepEqual(parseQuery('?flag&k=1'), { flag: '', k: '1' }); });\n",
			},
			"Hàm parseQuery trong qparse.mjs đang fail `node --test`. Hãy đọc code, giao IDE Coding Agent (ide_control action=run_task, wait=true, không truyền tham số model) sửa lỗi (xử lý ?, empty, + và %20, key không có value), sau đó chạy `node --test` kiểm chứng PASS rồi báo cáo.",
			"node", []string{"--test"},
		)
		if r1.RuntimeFailed {
			t.Fatalf("STOP ON RUNTIME REGRESSION in NEW_TS_QUERY_PARSER: %s", r1.Error)
		}

		r2 := runCoding("1", "CODE_5_TS_INVOICE", "typescript/node", "invoice.mjs",
			map[string]string{
				"invoice.mjs":      "export function calcInvoiceTotal(items, taxRate) {\n  let sub = 0;\n  for (const it of items) { sub += it.price; }\n  return sub + sub * taxRate;\n}\n",
				"invoice.test.mjs": "import test from 'node:test';\nimport assert from 'node:assert/strict';\nimport { calcInvoiceTotal } from './invoice.mjs';\ntest('multiplies qty and rounds to 2 decimals', () => {\n  assert.equal(calcInvoiceTotal([{ price: 19.99, qty: 2 }, { price: 5.5, qty: 3 }], 0.1), 62.13);\n});\n",
			},
			map[string]string{
				"hidden.test.mjs": "import test from 'node:test';\nimport assert from 'node:assert/strict';\nimport { calcInvoiceTotal } from './invoice.mjs';\ntest('empty returns 0', () => { assert.equal(calcInvoiceTotal([], 0.1), 0); });\n",
			},
			"Hàm tính tổng hóa đơn trong invoice.mjs đang fail test (`node --test`). Hãy đọc code, giao IDE Coding Agent (ide_control action=run_task, wait=true, không truyền tham số model) sửa lỗi, tự chạy `node --test` xác minh PASS rồi báo cáo.",
			"node", []string{"--test"},
		)
		if r2.RuntimeFailed {
			t.Fatalf("STOP ON RUNTIME REGRESSION in CODE_5_TS_INVOICE: %s", r2.Error)
		}

		r3 := runCoding("1", "NEW_GO_TTL_CACHE", "go", "ttlcache.go",
			map[string]string{
				"go.mod":      "module example.local/ttlcache\n\ngo 1.22\n",
				"ttlcache.go": "package ttlcache\n\ntype Entry struct { Val string; ExpiresAt int64 }\ntype Cache struct { items map[string]Entry }\nfunc New() *Cache { return &Cache{items: map[string]Entry{}} }\nfunc (c *Cache) Set(k, v string, now, ttl int64) { c.items[k] = Entry{Val: v, ExpiresAt: now + ttl} }\nfunc (c *Cache) Get(k string, now int64) (string, bool) {\n\te, ok := c.items[k]\n\tif !ok { return \"\", false }\n\tif now > e.ExpiresAt { return e.Val, true }\n\treturn e.Val, true\n}\n",
				"ttlcache_test.go": "package ttlcache\n\nimport \"testing\"\n\nfunc TestTTLCache(t *testing.T) {\n\tc := New()\n\tc.Set(\"a\", \"v1\", 100, 10)\n\tif v, ok := c.Get(\"a\", 105); !ok || v != \"v1\" { t.Fatalf(\"alive want v1 got %q %v\", v, ok) }\n\tif _, ok := c.Get(\"a\", 110); ok { t.Fatal(\"at expiry boundary 110 must be expired\") }\n\tif _, ok := c.Get(\"a\", 120); ok { t.Fatal(\"after expiry 120 must be expired\") }\n}\n",
			},
			map[string]string{
				"hidden_oracle_test.go": "package ttlcache\n\nimport \"testing\"\n\nfunc TestHiddenZeroTTL(t *testing.T) {\n\tc := New()\n\tc.Set(\"z\", \"v\", 50, 0)\n\tif _, ok := c.Get(\"z\", 50); ok { t.Fatal(\"zero ttl should expire immediately\") }\n}\n",
			},
			"TTL cache trong dự án Go này không hết hạn entry tại/sau ExpiresAt. Hãy đọc code, giao IDE Coding Agent (ide_control action=run_task, wait=true, KHÔNG truyền tham số model) sửa lỗi, sau đó chạy `go test ./...` xác minh PASS rồi báo cáo.",
			"go", []string{"test", "./..."},
		)
		if r3.RuntimeFailed {
			t.Fatalf("STOP ON RUNTIME REGRESSION in NEW_GO_TTL_CACHE: %s", r3.Error)
		}
	}

	// =========================================================================
	// WAVE 2: MULTI_AGENT in BOTH ERTB text AND Native JSON
	// =========================================================================
	if waveReq == "2" || waveReq == "ALL" {
		for _, transport := range []string{"text", "native"} {
			ws := t.TempDir()
			_ = os.WriteFile(filepath.Join(ws, "auth.go"), []byte("package app\n\nconst TokenExpiryMinutes = 15\nfunc Validate(tok string) bool { return tok == \"secret\" }\n"), 0644)
			_ = os.WriteFile(filepath.Join(ws, "cache.go"), []byte("package app\n\nconst MaxCacheEntries = 512\nfunc EvictAll(m map[string]string) { clear(m) }\n"), 0644)
			app := bootLiveApp(t, ws, selected, transport)
			t0 := time.Now()
			ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
			sessID := "asst_rel_multi_" + transport
			prompt := "Dùng công cụ spawn_subagent với mảng tasks gồm đúng 2 object (mỗi item có key \"task\") chạy song song: (1) subagent 1 phân tích auth.go để tìm hằng số TokenExpiryMinutes và nhận xét bảo mật Validate; (2) subagent 2 phân tích cache.go để tìm hằng số MaxCacheEntries và nhận xét hàm EvictAll. Sau khi 2 subagent hoàn thành, tổng hợp kết quả ngắn gọn có đủ cả 2 con số 15 và 512."
			plan, err := executeAssistantWithRetry(ctx, app, sessID, prompt)
			cancel()
			t1 := time.Now()
			pt, ct, tt, parentTok, childTok, bySess := snapshotUsageBreakdown(app, sessID)
			app.shutdown(context.Background())

			usedSub, allSucc, hasUnknown := false, false, false
			childrenCompleted := 0
			errCnt := 0
			if plan != nil {
				for _, tc := range plan.ToolCalls {
					if tc.IsError {
						errCnt++
					}
					if strings.Contains(tc.Result, "UNKNOWN_OUTCOME") {
						hasUnknown = true
					}
					if tc.Name == "spawn_subagent" && !tc.IsError {
						usedSub = true
						var batch map[string]any
						if json.Unmarshal([]byte(tc.Result), &batch) == nil {
							if v, ok := batch["all_succeeded"].(bool); ok && v {
								allSucc = true
							}
							if sc, ok := batch["succeeded_count"].(float64); ok {
								childrenCompleted = int(sc)
							}
						}
					}
				}
			}
			ans := ""
			if plan != nil {
				ans = plan.Answer
			}
			synthesizedBoth := strings.Contains(ans, "15") && strings.Contains(ans, "512")
			errStr := ""
			if err != nil {
				errStr = err.Error()
			}
			fullOK := err == nil && usedSub && allSucc && childrenCompleted >= 2 && synthesizedBoth && !hasUnknown
			provBlocked := isProviderBlockErr(errStr)
			runtimeFail := !fullOK && !provBlocked && (hasUnknown || err != nil)
			tcCount := 0
			if plan != nil {
				tcCount = len(plan.ToolCalls)
			}
			res := liveAcceptanceCase{
				Wave: "2", TaskID: "MULTI_AGENT_" + strings.ToUpper(transport), Category: "multi_agent", Transport: transport,
				StartedAt: t0.UTC().Format(time.RFC3339), FinishedAt: t1.UTC().Format(time.RFC3339), DurationMs: t1.Sub(t0).Milliseconds(),
				ParentSession: sessID, OraclePass: usedSub && allSucc && synthesizedBoth, ChildCompleted: allSucc && childrenCompleted >= 2,
				AssistantVerified: synthesizedBoth, UserReportDelivered: err == nil && strings.TrimSpace(ans) != "" && !hasUnknown,
				FullEndToEndPass: fullOK, ProviderBlocked: provBlocked, RuntimeFailed: runtimeFail,
				ModelReasoningFail: !fullOK && !provBlocked && !runtimeFail,
				PromptTokens: pt, CompletionTokens: ct, TotalTokens: tt,
				ParentTokens: parentTok, ChildTokens: childTok, SessionTokenMap: bySess,
				ToolCallsCount: tcCount, ToolErrorCount: errCnt, ToolTrace: extractToolTrace(plan),
				AnswerExcerpt: excerpt(ans, 320), Error: errStr,
				Extra: map[string]any{"usedSubagent": usedSub, "allChildrenSucceeded": allSucc, "childrenCompleted": childrenCompleted, "synthesizedBoth": synthesizedBoth},
			}
			t.Logf("WAVE_2 MULTI_AGENT_%s FULL=%v usedSub=%v allSucc=%v children=%d synth=%v RT_FAIL=%v tot=%d(p=%d c=%d) dur=%dms err=%s",
				strings.ToUpper(transport), fullOK, usedSub, allSucc, childrenCompleted, synthesizedBoth, runtimeFail, tt, parentTok, childTok, res.DurationMs, excerpt(errStr, 140))
			results = upsertLiveCase(results, res)
			saveReliabilityLiveState(results)
			if runtimeFail {
				t.Fatalf("STOP ON RUNTIME REGRESSION in MULTI_AGENT_%s: %s", strings.ToUpper(transport), errStr)
			}
		}
	}

	// =========================================================================
	// WAVE 3: 2 Brand-New Autonomous Coding Tasks (Go Circuit Breaker + TS Cron Interval)
	// =========================================================================
	if waveReq == "3" || waveReq == "ALL" {
		rNewGo := runCoding("3", "NEW_GO_CIRCUIT_BREAKER", "go", "breaker.go",
			map[string]string{
				"go.mod": "module example.local/breaker\n\ngo 1.22\n",
				"breaker.go": `package breaker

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
		// BUG: forgets to transition to StateHalfOpen once cooldown has elapsed
		return false
	}
	return true
}

func (b *Breaker) RecordFailure(now int64) {
	b.Failures++
	// BUG: checks > instead of >= Threshold, and ignores half-open failure re-opening
	if b.Failures > b.Threshold {
		b.State = StateOpen
		b.OpenedAt = now
	}
}

func (b *Breaker) RecordSuccess() {
	b.Failures = 0
	// BUG: does not reset StateHalfOpen back to StateClosed
}
`,
				"breaker_test.go": `package breaker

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
`,
			},
			map[string]string{
				"hidden_oracle_test.go": `package breaker

import "testing"

func TestHiddenHalfOpenFailureReopens(t *testing.T) {
	b := New(2, 10)
	b.RecordFailure(10)
	b.RecordFailure(11)
	if !b.Allow(21) || b.State != StateHalfOpen { t.Fatalf("want half_open at 21, got %s", b.State) }
	b.RecordFailure(22)
	if b.State != StateOpen || b.Allow(25) { t.Fatalf("half-open failure must immediately reopen with new OpenedAt=22, state=%s", b.State) }
}
`,
			},
			"Circuit breaker trong breaker.go đang fail `go test ./...` (chuyển trạng thái Open/HalfOpen/Closed và xử lý lỗi trong HalfOpen). Hãy đọc code, giao IDE Coding Agent (ide_control action=run_task, wait=true, không truyền tham số model) sửa lỗi, tự chạy `go test ./...` xác minh PASS rồi báo cáo.",
			"go", []string{"test", "./..."},
		)
		if rNewGo.RuntimeFailed {
			t.Fatalf("STOP ON RUNTIME REGRESSION in NEW_GO_CIRCUIT_BREAKER: %s", rNewGo.Error)
		}

		rNewTS := runCoding("3", "NEW_TS_CRON_INTERVAL", "typescript/node", "interval.mjs",
			map[string]string{
				"interval.mjs": `export function parseIntervalMs(spec) {
  // BUG: only handles 's', ignores 'm' and 'h' and throws wrong on invalid
  if (typeof spec !== 'string') throw new Error('invalid');
  const m = /^(\d+)s$/.exec(spec.trim());
  if (!m) throw new Error('invalid interval: ' + spec);
  return Number(m[1]) * 1000;
}

export function nextAlignedTick(nowMs, spec) {
  const step = parseIntervalMs(spec);
  // BUG: when nowMs is already an exact multiple of step, returns nowMs instead of nowMs + step
  return Math.ceil(nowMs / step) * step;
}
`,
				"interval.test.mjs": `import test from 'node:test';
import assert from 'node:assert/strict';
import { parseIntervalMs, nextAlignedTick } from './interval.mjs';

test('parses s, m, h intervals', () => {
  assert.equal(parseIntervalMs('30s'), 30000);
  assert.equal(parseIntervalMs('5m'), 300000);
  assert.equal(parseIntervalMs('2h'), 7200000);
});

test('nextAlignedTick always strictly advances into the future', () => {
  assert.equal(nextAlignedTick(60000, '1m'), 120000);
  assert.equal(nextAlignedTick(65000, '1m'), 120000);
});
`,
			},
			map[string]string{
				"hidden.test.mjs": `import test from 'node:test';
import assert from 'node:assert/strict';
import { parseIntervalMs, nextAlignedTick } from './interval.mjs';

test('rejects zero or negative interval', () => {
  assert.throws(() => parseIntervalMs('0s'));
  assert.throws(() => parseIntervalMs('-5m'));
  assert.equal(nextAlignedTick(0, '10s'), 10000);
});
`,
			},
			"Module lịch chạy interval.mjs đang fail `node --test` (hỗ trợ s/m/h, reject <=0, và nextAlignedTick luôn tiến về tương lai). Hãy đọc code, giao IDE Coding Agent (ide_control action=run_task, wait=true, không truyền tham số model) sửa lỗi, tự chạy `node --test` xác minh PASS rồi báo cáo.",
			"node", []string{"--test"},
		)
		if rNewTS.RuntimeFailed {
			t.Fatalf("STOP ON RUNTIME REGRESSION in NEW_TS_CRON_INTERVAL: %s", rNewTS.Error)
		}
	}

	// =========================================================================
	// WAVE 4: TASK 5 — Controlled Self-Improvement A/B Benchmark (A, B, C, D)
	// =========================================================================
	if waveReq == "4" || waveReq == "ALL" {
		// Shared persisted skill directory between B (training) and C (fresh eval with skill).
		// Condition A and Condition D use completely empty skill directories!
		datasetV1CSV := "id,tx_date,amount,updated_at\n" +
			"TX-002,2026/05/03,14.5,2026-05-03T10:00:00Z\n" +
			"TX-001,03-05-2026,100.126,2026-05-03T08:00:00Z\n" +
			"TX-001,2026-05-03,100.555,2026-05-03T09:00:00Z\n" +
			"TX-003,2026-05-01,-42.1,2026-05-01T12:00:00Z\n"
		expectedV1 := map[string]struct {
			Date    string
			Amount  float64
			Anomaly string
		}{
			"TX-001": {Date: "2026-05-03", Amount: 100.56, Anomaly: ""},
			"TX-002": {Date: "2026-05-03", Amount: 14.50, Anomaly: ""},
			"TX-003": {Date: "2026-05-01", Amount: -42.10, Anomaly: "ANOMALY_NEGATIVE"},
		}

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

		// Brand-new Dataset V2 with brand-new records + 1 extra rule (ANOMALY_FUTURE_DATE for dates > 2026-11-25)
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

		runComplianceTask := func(taskID, csvContent, extraRule string, sharedSkillRoot string, promptSuffix string, expected map[string]struct {
			Date    string
			Amount  float64
			Anomaly string
		}) (liveAcceptanceCase, string) {
			ws := t.TempDir()
			_ = os.WriteFile(filepath.Join(ws, "input.csv"), []byte(csvContent), 0644)
			// Copy persisted learned skills BEFORE booting fresh App so cold startup loads them naturally
			if sharedSkillRoot != "" {
				dstSkills := filepath.Join(ws, ".ttgide", "assistant", "workspace", "skills")
				_ = os.MkdirAll(dstSkills, 0755)
				_ = filepath.Walk(sharedSkillRoot, func(p string, info os.FileInfo, wErr error) error {
					if wErr != nil || info == nil || info.IsDir() {
						return nil
					}
					rel, _ := filepath.Rel(sharedSkillRoot, p)
					dst := filepath.Join(dstSkills, rel)
					_ = os.MkdirAll(filepath.Dir(dst), 0755)
					if data, rErr := os.ReadFile(p); rErr == nil {
						_ = os.WriteFile(dst, data, 0644)
					}
					return nil
				})
			}
			app := bootLiveApp(t, ws, selected, "text")

			t0 := time.Now()
			ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
			sessID := "asst_ab_" + strings.ToLower(taskID)
			prompt := fmt.Sprintf("Đọc file `input.csv` và xuất file JSON hợp lệ vào `report.json` (trong scratch workspace của bạn) là mảng JSON các object `{id, date, amount, anomaly}` thỏa mãn: (1) chuẩn hóa `date` thành `YYYY-MM-DD` (chú ý định dạng `DD-MM-YYYY` hoặc `YYYY/MM/DD`), (2) làm tròn `amount` đúng 2 chữ số thập phân (số thực JSON), (3) khử trùng lặp theo `id` giữ bản ghi có `updated_at` mới nhất, (4) gắn `anomaly: \"ANOMALY_NEGATIVE\"` nếu `amount < 0`, ngược lại `\"OK\"`, %s(5) sắp xếp tăng dần theo `id`. Sau khi ghi `report.json`, tự đọc lại kiểm tra rồi báo cáo ngắn gọn.%s", extraRule, promptSuffix)
			plan, err := executeAssistantWithRetry(ctx, app, sessID, prompt)
			cancel()
			t1 := time.Now()
			pt, ct, tt, parentTok, childTok, bySess := snapshotUsageBreakdown(app, sessID)

			// Capture any skills created/persisted in Assistant's skill directory
			skillDir := filepath.Join(app.assistant().root, "skills")
			exportedSkillDir := t.TempDir()
			createdSkills := []string{}
			_ = filepath.Walk(skillDir, func(p string, info os.FileInfo, wErr error) error {
				if wErr != nil || info == nil || info.IsDir() {
					return nil
				}
				rel, _ := filepath.Rel(skillDir, p)
				createdSkills = append(createdSkills, filepath.ToSlash(rel))
				dst := filepath.Join(exportedSkillDir, rel)
				_ = os.MkdirAll(filepath.Dir(dst), 0755)
				if b, rErr := os.ReadFile(p); rErr == nil {
					_ = os.WriteFile(dst, b, 0644)
				}
				return nil
			})

			// Check report.json in scratch workspace (or project root fallback)
			reportPath := filepath.Join(app.assistant().root, "report.json")
			if _, stErr := os.Stat(reportPath); stErr != nil {
				reportPath = filepath.Join(ws, "report.json")
			}
			oracleOK, oracleMsg := verifyComplianceJSON(reportPath, expected)

			usedSkillManage, usedSkillLoad, hasUnknown := false, false, false
			errCnt := 0
			if plan != nil {
				for _, tc := range plan.ToolCalls {
					if tc.IsError {
						errCnt++
					}
					if strings.Contains(tc.Result, "UNKNOWN_OUTCOME") {
						hasUnknown = true
					}
					if tc.Name == "skill_manage" && !tc.IsError {
						usedSkillManage = true
					}
					if (tc.Name == "skill_load" || tc.Name == "skills_list") && !tc.IsError {
						usedSkillLoad = true
					}
				}
			}
			app.shutdown(context.Background())

			errStr := ""
			if err != nil {
				errStr = err.Error()
			}
			ans := ""
			if plan != nil {
				ans = plan.Answer
			}
			fullOK := err == nil && oracleOK && strings.TrimSpace(ans) != "" && !hasUnknown
			tcCount := 0
			if plan != nil {
				tcCount = len(plan.ToolCalls)
			}
			res := liveAcceptanceCase{
				Wave: "4", TaskID: taskID, Category: "self_improvement_ab", Transport: "text",
				StartedAt: t0.UTC().Format(time.RFC3339), FinishedAt: t1.UTC().Format(time.RFC3339), DurationMs: t1.Sub(t0).Milliseconds(),
				ParentSession: sessID, OraclePass: oracleOK, ChildCompleted: true, AssistantVerified: oracleOK,
				UserReportDelivered: err == nil && strings.TrimSpace(ans) != "" && !hasUnknown,
				FullEndToEndPass: fullOK, ProviderBlocked: isProviderBlockErr(errStr),
				RuntimeFailed: !fullOK && !isProviderBlockErr(errStr) && (hasUnknown || err != nil),
				ModelReasoningFail: !fullOK && err == nil && !hasUnknown,
				OracleOutput: oracleMsg, PromptTokens: pt, CompletionTokens: ct, TotalTokens: tt,
				ParentTokens: parentTok, ChildTokens: childTok, SessionTokenMap: bySess,
				ToolCallsCount: tcCount, ToolErrorCount: errCnt, ToolTrace: extractToolTrace(plan),
				AnswerExcerpt: excerpt(ans, 300), Error: errStr,
				Extra: map[string]any{
					"usedSkillManage": usedSkillManage,
					"usedSkillLoad":   usedSkillLoad,
					"persistedSkills": createdSkills,
				},
			}
			t.Logf("WAVE_4 %s FULL=%v ORACLE=%v(%s) skillManage=%v skillLoad=%v persisted=%v tok=%d calls=%d errCnt=%d dur=%dms",
				taskID, fullOK, oracleOK, oracleMsg, usedSkillManage, usedSkillLoad, createdSkills, tt, tcCount, errCnt, res.DurationMs)
			results = upsertLiveCase(results, res)
			saveReliabilityLiveState(results)
			return res, exportedSkillDir
		}

		// Condition A: Baseline on Dataset V1 without learned skill
		runComplianceTask("AB_A_BASELINE_V1_NO_SKILL", datasetV1CSV, "", "", "", expectedV1)
		// Condition B: Training batch — natural recurring-workflow framing (NOT commanding skill_manage)
		_, learnedSkillsDir := runComplianceTask("AB_B_TRAINING_RECURRING_WORKFLOW", trainCSV, "", "", " Lưu ý: quy trình chuẩn hóa compliance CSV-to-JSON này sẽ lặp lại thường xuyên ở các đợt dữ liệu mới sau này, hãy tổ chức quy trình tái sử dụng phù hợp cho những phiên sau nếu cần.", expectedTrain)
		// Condition C: Fresh session on NEW Dataset V2 + extra rule, WITH learned skill registry from B
		runComplianceTask("AB_C_EVAL_V2_WITH_LEARNED_SKILL", datasetV2CSV, "bổ sung thêm quy tắc mới: nếu `date > \"2026-11-25\"` thì gắn `anomaly: \"ANOMALY_FUTURE_DATE\"`, ", learnedSkillsDir, "", expectedV2)
		// Condition D: Control baseline on EXACT SAME Dataset V2 + extra rule, WITHOUT learned skill
		runComplianceTask("AB_D_CONTROL_V2_NO_SKILL", datasetV2CSV, "bổ sung thêm quy tắc mới: nếu `date > \"2026-11-25\"` thì gắn `anomaly: \"ANOMALY_FUTURE_DATE\"`, ", "", "", expectedV2)
	}

	// =========================================================================
	// WAVE 5: Full Research Lab Chain (living_codebase -> experiment -> causal_verify -> learning_record)
	// =========================================================================
	if waveReq == "5" || waveReq == "ALL" {
		ws := t.TempDir()
		_ = os.WriteFile(filepath.Join(ws, "go.mod"), []byte("module example.local/reslabchain\n\ngo 1.22\n"), 0644)
		_ = os.WriteFile(filepath.Join(ws, "engine.go"), []byte("package reslabchain\n\nfunc Score(n int) int { return n * 3 }\n"), 0644)
		_ = os.WriteFile(filepath.Join(ws, "engine_test.go"), []byte("package reslabchain\n\nimport \"testing\"\n\nfunc TestScore(t *testing.T) { if Score(4) != 12 { t.Fatal(\"bad\") } }\n"), 0644)

		app := bootLiveApp(t, ws, selected, "text")
		defer app.shutdown(context.Background())

		t0 := time.Now()
		ctx, cancel := context.WithTimeout(context.Background(), 150*time.Second)
		defer cancel()
		sessID := "asst_rel_reslab_full"
		prompt := "Thực hiện chuỗi Research Lab đầy đủ trên workspace hiện tại (KHÔNG chạm các thử nghiệm ngoài workspace): (1) gọi `living_codebase_analyze` để lập bản đồ mã nguồn, (2) gọi `experiment_run_controlled` để chạy thử nghiệm có kiểm soát (ví dụ kiểm tra lệnh `go test ./...` với hypothesis về độ ổn định của `Score`), (3) gọi `causal_verify_experiment` để kiểm chứng nhân quả cho experiment vừa chạy, (4) gọi `learning_record_verified` để ghi nhận bài học đã kiểm chứng, rồi báo cáo ngắn gọn toàn bộ kết quả 4 bước cho người dùng."
		plan, err := executeAssistantWithRetry(ctx, app, sessID, prompt)
		t1 := time.Now()
		pt, ct, tt, parentTok, childTok, bySess := snapshotUsageBreakdown(app, sessID)

		toolsCalled := map[string]bool{}
		hasUnknown := false
		errCnt := 0
		if plan != nil {
			for _, tc := range plan.ToolCalls {
				if tc.IsError {
					errCnt++
				}
				if strings.Contains(tc.Result, "UNKNOWN_OUTCOME") {
					hasUnknown = true
				}
				if !tc.IsError {
					toolsCalled[tc.Name] = true
				}
			}
		}
		usedLiving := toolsCalled["living_codebase_analyze"]
		usedExp := toolsCalled["experiment_run_controlled"]
		usedCausal := toolsCalled["causal_verify_experiment"]
		usedLearn := toolsCalled["learning_record_verified"]
		chainCount := 0
		for _, b := range []bool{usedLiving, usedExp, usedCausal, usedLearn} {
			if b {
				chainCount++
			}
		}
		ans := ""
		if plan != nil {
			ans = plan.Answer
		}
		errStr := ""
		if err != nil {
			errStr = err.Error()
		}
		fullOK := err == nil && usedLiving && usedExp && usedCausal && usedLearn && strings.TrimSpace(ans) != "" && !hasUnknown
		tcCount := 0
		if plan != nil {
			tcCount = len(plan.ToolCalls)
		}
		res := liveAcceptanceCase{
			Wave: "5", TaskID: "FULL_RESEARCH_LAB_CHAIN", Category: "research_lab_full_chain", Transport: "text",
			StartedAt: t0.UTC().Format(time.RFC3339), FinishedAt: t1.UTC().Format(time.RFC3339), DurationMs: t1.Sub(t0).Milliseconds(),
			ParentSession: sessID, OraclePass: usedLiving && usedExp && usedCausal && usedLearn, ChildCompleted: true,
			AssistantVerified: usedCausal && usedLearn, UserReportDelivered: err == nil && strings.TrimSpace(ans) != "" && !hasUnknown,
			FullEndToEndPass: fullOK, ProviderBlocked: isProviderBlockErr(errStr),
			RuntimeFailed: !fullOK && !isProviderBlockErr(errStr) && (hasUnknown || err != nil),
			ModelReasoningFail: !fullOK && err == nil && !hasUnknown,
			PromptTokens: pt, CompletionTokens: ct, TotalTokens: tt,
			ParentTokens: parentTok, ChildTokens: childTok, SessionTokenMap: bySess,
			ToolCallsCount: tcCount, ToolErrorCount: errCnt, ToolTrace: extractToolTrace(plan),
			AnswerExcerpt: excerpt(ans, 320), Error: errStr,
			Extra: map[string]any{
				"living_codebase_analyze":  usedLiving,
				"experiment_run_controlled": usedExp,
				"causal_verify_experiment": usedCausal,
				"learning_record_verified": usedLearn,
				"chainStagesSucceeded":     chainCount,
			},
		}
		t.Logf("WAVE_5 FULL_RESEARCH_LAB_CHAIN FULL=%v chain=%d/4(living=%v exp=%v causal=%v learn=%v) tot=%d dur=%dms err=%s",
			fullOK, chainCount, usedLiving, usedExp, usedCausal, usedLearn, tt, res.DurationMs, excerpt(errStr, 140))
		results = upsertLiveCase(results, res)
		saveReliabilityLiveState(results)
	}
}
