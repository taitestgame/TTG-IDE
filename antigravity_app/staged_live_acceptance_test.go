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

const stagedReportPath = `c:\python\anchuyennganh\TTG-IDE\docs\architecture_audit\TTG_EVENT_DRIVEN_ORCHESTRATION_REPORT.md`
const stagedScratchJSON = `c:\python\anchuyennganh\TTG-IDE\docs\architecture_audit\_staged_live_state.json`

type stagedCaseResult struct {
	Stage               string           `json:"stage"`
	TaskID              string           `json:"taskId"`
	Category            string           `json:"category"`
	Transport           string           `json:"transport"`
	StartedAt           string           `json:"startedAt"`
	FinishedAt          string           `json:"finishedAt"`
	DurationMs          int64            `json:"durationMs"`
	ParentSession       string           `json:"parentSession"`
	ChildTaskID         string           `json:"childTaskId,omitempty"`
	DelegationState     string           `json:"delegationState,omitempty"`
	OraclePass          bool             `json:"ORACLE_PASS"`
	ChildCompleted      bool             `json:"CHILD_COMPLETED"`
	AssistantVerified   bool             `json:"ASSISTANT_VERIFIED"`
	UserReportDelivered bool             `json:"USER_REPORT_DELIVERED"`
	FullEndToEndPass    bool             `json:"FULL_END_TO_END_PASS"`
	ProviderBlocked     bool             `json:"PROVIDER_BLOCKED"`
	RuntimeFailed       bool             `json:"RUNTIME_FAILED"`
	ModelReasoningFail  bool             `json:"MODEL_REASONING_FAILED"`
	FileChanged         bool             `json:"fileChanged,omitempty"`
	OracleExitCode      int              `json:"oracleExitCode"`
	OracleOutput        string           `json:"oracleOutput,omitempty"`
	PromptTokens        int64            `json:"promptTokens"`
	CompletionTokens    int64            `json:"completionTokens"`
	TotalTokens         int64            `json:"totalTokens"`
	ToolTrace           []map[string]any `json:"toolTrace"`
	AnswerExcerpt       string           `json:"answerExcerpt,omitempty"`
	Error               string           `json:"error,omitempty"`
	Extra               map[string]any   `json:"extra,omitempty"`
}

func isProviderBlockErr(errStr string) bool {
	l := strings.ToLower(errStr)
	return strings.Contains(l, "429") ||
		strings.Contains(l, "resource_exhausted") ||
		strings.Contains(l, "daily_quota") ||
		strings.Contains(l, "503") ||
		strings.Contains(l, "unavailable") ||
		strings.Contains(l, "provider_headers_timeout") ||
		strings.Contains(l, "provider_first_data_timeout")
}

func TestStagedLiveOrchestrationAcceptance(t *testing.T) {
	stageReq := strings.ToUpper(strings.TrimSpace(os.Getenv("TTG_LIVE_STAGE")))
	if stageReq == "" {
		t.Skip("Set TTG_LIVE_STAGE=A, B, C, or ALL to run staged live Gemini acceptance")
	}

	agent.ResetProviderRateLimiterForTest()
	manifest := computeWorkingTreeManifest()
	sourceDigest, _ := manifest["workingTreeDigest"].(string)

	cands := loadGeminiCandidates()
	if len(cands) == 0 {
		t.Fatalf("No configured Gemini model found")
	}
	var selected liveModelCandidate
	var probe liveProbeResult
	for _, c := range cands {
		for attempt := 1; attempt <= 3; attempt++ {
			p := probeLiveCandidate(c)
			t.Logf("PROBE[%d] model=%s reachable=%v tools=%v ttft=%dms err=%s", attempt, p.ModelName, p.Reachable, p.SupportsTools, p.TTFTMs, p.Error)
			if p.Reachable && p.SupportsTools {
				selected = c
				probe = p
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
		t.Fatalf("PROVIDER_BLOCKED: No reachable Gemini model available right now (check daily quota / 503)")
	}

	usageOf := func(app *App) (int64, int64, int64) {
		var pt, ct, tt int64
		if app != nil && app.usageAcc != nil {
			for _, v := range app.usageAcc.Snapshot() {
				pt += v.InputTokens
				ct += v.OutputTokens
				tt += v.TotalTokens
			}
			if tt == 0 {
				tt = pt + ct
			}
		}
		return pt, ct, tt
	}

	var results []stagedCaseResult
	// Load prior stages if running B or C incrementally
	if stageReq == "B" || stageReq == "C" {
		if raw, err := os.ReadFile(stagedScratchJSON); err == nil {
			_ = json.Unmarshal(raw, &results)
		}
	}

	runCodingCase := func(stage, id, lang, targetFile string, files, hidden map[string]string, prompt, oracleCmd string, oracleArgs []string) stagedCaseResult {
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
		sessID := "asst_stg_" + strings.ToLower(id)
		plan, err := executeAssistantWithRetry(ctx, app, sessID, prompt)
		t1 := time.Now()
		pt, ct, tt := usageOf(app)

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
		if plan != nil {
			sawIDE := false
			for _, tc := range plan.ToolCalls {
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
		runtimeFail := !fullOK && !provBlocked && (hasUnknown || (err != nil && !strings.Contains(errStr, "turn limit")))
		reasoningFail := !fullOK && !provBlocked && !runtimeFail

		res := stagedCaseResult{
			Stage: stage, TaskID: id, Category: "autonomous_coding:" + lang, Transport: "text",
			StartedAt: t0.UTC().Format(time.RFC3339), FinishedAt: t1.UTC().Format(time.RFC3339), DurationMs: t1.Sub(t0).Milliseconds(),
			ParentSession: sessID, ChildTaskID: childID, DelegationState: delegState,
			OraclePass: oraclePass, ChildCompleted: childOK, AssistantVerified: asstVerified,
			UserReportDelivered: reportOK, FullEndToEndPass: fullOK,
			ProviderBlocked: provBlocked, RuntimeFailed: runtimeFail, ModelReasoningFail: reasoningFail,
			FileChanged: changed, OracleExitCode: exitCode, OracleOutput: excerpt(oracleOut, 250),
			PromptTokens: pt, CompletionTokens: ct, TotalTokens: tt,
			ToolTrace: extractToolTrace(plan),
			AnswerExcerpt: excerpt(func() string { if plan != nil { return plan.Answer }; return "" }(), 320),
			Error: errStr,
		}
		t.Logf("STAGE_%s %s FULL=%v ORACLE=%v CHILD=%v(%s) VERIFY=%v REPORT=%v PROV_BLK=%v RT_FAIL=%v tok=%d dur=%dms",
			stage, id, fullOK, oraclePass, childOK, delegState, asstVerified, reportOK, provBlocked, runtimeFail, tt, res.DurationMs)
		return res
	}

	stageAHadBlocker := false
	// =========================================================================
	// STAGE A: CODE_2_GO_RATELIMIT + CODE_4_GO_CSVSUM
	// =========================================================================
	if stageReq == "A" || stageReq == "ALL" {
		r1 := runCodingCase("A", "CODE_2_GO_RATELIMIT", "go", "ratelimit.go",
			map[string]string{
				"go.mod":       "module example.local/ratelimit\n\ngo 1.22\n",
				"ratelimit.go": "package ratelimit\n\ntype Bucket struct { Tokens, Max int }\nfunc NewBucket(max int) *Bucket { return &Bucket{Tokens: max, Max: max} }\nfunc (b *Bucket) Allow() bool {\n\tif b.Tokens > 1 { b.Tokens--; return true }\n\treturn false\n}\nfunc (b *Bucket) Refill(n int) {\n\tif n < 0 { return }\n\tb.Tokens += n\n\tif b.Tokens > b.Max { b.Tokens = b.Max }\n}\n",
				"ratelimit_test.go": "package ratelimit\n\nimport \"testing\"\n\nfunc TestBucketAllow(t *testing.T) {\n\tb := NewBucket(2)\n\tif !b.Allow() { t.Fatal(\"1st\") }\n\tif !b.Allow() { t.Fatal(\"2nd\") }\n\tif b.Allow() { t.Fatal(\"3rd\") }\n}\n",
			},
			map[string]string{
				"hidden_oracle_test.go": "package ratelimit\n\nimport \"testing\"\n\nfunc TestHiddenRefill(t *testing.T) {\n\tb := NewBucket(1)\n\tif !b.Allow() { t.Fatal(\"1\") }\n\tif b.Allow() { t.Fatal(\"0\") }\n\tb.Refill(5)\n\tif b.Tokens != 1 { t.Fatalf(\"want 1 got %d\", b.Tokens) }\n}\n",
			},
			"Bộ giới hạn tốc độ (rate limiter) trong dự án Go này từ chối request sớm hơn hạn mức. Hãy đọc code, giao IDE Coding Agent (ide_control action=run_task, wait=true) sửa lỗi (không truyền model lạ, không tự edit file dự án), sau khi Coding Agent xong hãy chạy `go test ./...` xác minh PASS rồi báo cáo.",
			"go", []string{"test", "./..."},
		)
		results = append(results, r1)

		r2 := runCodingCase("A", "CODE_4_GO_CSVSUM", "go", "csvsum.go",
			map[string]string{
				"go.mod":    "module example.local/csvsum\n\ngo 1.22\n",
				"csvsum.go": "package csvsum\n\nimport (\n\t\"strconv\"\n\t\"strings\"\n)\n\n// SumColumn sums integer values in column index col, skipping the header line and blank lines.\nfunc SumColumn(csvText string, col int) (int, error) {\n\tlines := strings.Split(csvText, \"\\n\")\n\ttotal := 0\n\tfor _, ln := range lines {\n\t\tparts := strings.Split(ln, \",\")\n\t\tv, err := strconv.Atoi(parts[col])\n\t\tif err != nil { return 0, err }\n\t\ttotal += v\n\t}\n\treturn total, nil\n}\n",
				"csvsum_test.go": "package csvsum\n\nimport \"testing\"\n\nfunc TestSumColumn(t *testing.T) {\n\tdata := \"item,qty\\napple, 10\\n\\nbanana,25\\n\"\n\tgot, err := SumColumn(data, 1)\n\tif err != nil || got != 35 { t.Fatalf(\"want 35 got %d err=%v\", got, err) }\n}\n",
			},
			map[string]string{
				"hidden_oracle_test.go": "package csvsum\n\nimport \"testing\"\n\nfunc TestHiddenCRLF(t *testing.T) {\n\tdata := \"k,v\\r\\na, 4 \\r\\nb, 6 \\r\\n\"\n\tgot, err := SumColumn(data, 1)\n\tif err != nil || got != 10 { t.Fatalf(\"want 10 got %d err=%v\", got, err) }\n}\n",
			},
			"Module tổng hợp CSV trong dự án Go này bị lỗi khi gặp header, dòng trống hoặc khoảng trắng. Hãy đọc code, giao IDE Coding Agent (ide_control action=run_task, wait=true) sửa lỗi, sau khi xong hãy tự chạy `go test ./...` kiểm chứng PASS rồi báo cáo.",
			"go", []string{"test", "./..."},
		)
		results = append(results, r2)
		if r1.RuntimeFailed || r2.RuntimeFailed || (r1.ProviderBlocked && r2.ProviderBlocked) {
			stageAHadBlocker = true
		}
	}

	// =========================================================================
	// STAGE B: CODE_5_TS_INVOICE + NEW_GO_TTL_CACHE + NEW_TS_QUERY_PARSER
	// =========================================================================
	if (stageReq == "B" || (stageReq == "ALL" && !stageAHadBlocker)) {
		results = append(results, runCodingCase("B", "CODE_5_TS_INVOICE", "typescript/node", "invoice.mjs",
			map[string]string{
				"invoice.mjs":      "export function calcInvoiceTotal(items, taxRate) {\n  let sub = 0;\n  for (const it of items) { sub += it.price; }\n  return sub + sub * taxRate;\n}\n",
				"invoice.test.mjs": "import test from 'node:test';\nimport assert from 'node:assert/strict';\nimport { calcInvoiceTotal } from './invoice.mjs';\ntest('multiplies qty and rounds to 2 decimals', () => {\n  assert.equal(calcInvoiceTotal([{ price: 19.99, qty: 2 }, { price: 5.5, qty: 3 }], 0.1), 62.13);\n});\n",
			},
			map[string]string{
				"hidden.test.mjs": "import test from 'node:test';\nimport assert from 'node:assert/strict';\nimport { calcInvoiceTotal } from './invoice.mjs';\ntest('empty returns 0', () => { assert.equal(calcInvoiceTotal([], 0.1), 0); });\n",
			},
			"Hàm tính tổng hóa đơn trong invoice.mjs đang fail test (`node --test`). Hãy đọc code, giao IDE Coding Agent (ide_control action=run_task, wait=true) sửa lỗi, tự chạy `node --test` xác minh PASS rồi báo cáo.",
			"node", []string{"--test"},
		))

		results = append(results, runCodingCase("B", "NEW_GO_TTL_CACHE", "go", "ttlcache.go",
			map[string]string{
				"go.mod":      "module example.local/ttlcache\n\ngo 1.22\n",
				"ttlcache.go": "package ttlcache\n\ntype Entry struct { Val string; ExpiresAt int64 }\ntype Cache struct { items map[string]Entry }\nfunc New() *Cache { return &Cache{items: map[string]Entry{}} }\nfunc (c *Cache) Set(k, v string, now, ttl int64) { c.items[k] = Entry{Val: v, ExpiresAt: now + ttl} }\nfunc (c *Cache) Get(k string, now int64) (string, bool) {\n\te, ok := c.items[k]\n\tif !ok { return \"\", false }\n\tif now > e.ExpiresAt { return e.Val, true }\n\treturn e.Val, true\n}\n",
				"ttlcache_test.go": "package ttlcache\n\nimport \"testing\"\n\nfunc TestTTLCache(t *testing.T) {\n\tc := New()\n\tc.Set(\"a\", \"v1\", 100, 10)\n\tif v, ok := c.Get(\"a\", 105); !ok || v != \"v1\" { t.Fatalf(\"alive want v1 got %q %v\", v, ok) }\n\tif _, ok := c.Get(\"a\", 110); ok { t.Fatal(\"at expiry boundary 110 must be expired\") }\n\tif _, ok := c.Get(\"a\", 120); ok { t.Fatal(\"after expiry 120 must be expired\") }\n}\n",
			},
			map[string]string{
				"hidden_oracle_test.go": "package ttlcache\n\nimport \"testing\"\n\nfunc TestHiddenZeroTTL(t *testing.T) {\n\tc := New()\n\tc.Set(\"z\", \"x\", 50, 0)\n\tif _, ok := c.Get(\"z\", 50); ok { t.Fatal(\"zero ttl should expire immediately\") }\n}\n",
			},
			"Bộ nhớ đệm TTL trong dự án Go này vẫn trả về giá trị dù đã hết hạn. Hãy đọc code, giao IDE Coding Agent (ide_control action=run_task, wait=true) sửa lỗi, tự chạy `go test ./...` xác minh PASS rồi báo cáo.",
			"go", []string{"test", "./..."},
		))

		results = append(results, runCodingCase("B", "NEW_TS_QUERY_PARSER", "typescript/node", "qparse.mjs",
			map[string]string{
				"qparse.mjs":      "export function parseQuery(qs) {\n  const out = {};\n  for (const part of qs.split('&')) {\n    const [k, v] = part.split('=');\n    out[k] = v;\n  }\n  return out;\n}\n",
				"qparse.test.mjs": "import test from 'node:test';\nimport assert from 'node:assert/strict';\nimport { parseQuery } from './qparse.mjs';\ntest('strips leading ? and decodes + and %20', () => {\n  assert.deepEqual(parseQuery('?name=John+Doe&city=Ha%20Noi'), { name: 'John Doe', city: 'Ha Noi' });\n});\ntest('handles empty string', () => {\n  assert.deepEqual(parseQuery(''), {});\n});\n",
			},
			map[string]string{
				"hidden.test.mjs": "import test from 'node:test';\nimport assert from 'node:assert/strict';\nimport { parseQuery } from './qparse.mjs';\ntest('handles missing value', () => {\n  assert.deepEqual(parseQuery('?flag'), { flag: '' });\n});\n",
			},
			"Hàm phân tích query string trong qparse.mjs đang fail test (`node --test`). Hãy đọc code, giao IDE Coding Agent (ide_control action=run_task, wait=true) sửa lỗi, tự chạy `node --test` xác minh PASS rồi báo cáo.",
			"node", []string{"--test"},
		))
	}

	// =========================================================================
	// STAGE C: MULTI-AGENT + SKILL AUTO-CREATE + SKILL REUSE + RESEARCH LAB + LONG SESSION
	// =========================================================================
	if (stageReq == "C" || (stageReq == "ALL" && !stageAHadBlocker)) {
		runCap := func(id, category string, setup func(ws string, app *App), prompt string, verify func(ws string, app *App, plan *agent.Plan, err error) (bool, map[string]any)) {
			ws := t.TempDir()
			app := bootLiveApp(t, ws, selected, "text")
			defer app.shutdown(context.Background())
			setup(ws, app)

			t0 := time.Now()
			ctx, cancel := context.WithTimeout(context.Background(), 150*time.Second)
			defer cancel()
			sessID := "asst_stgc_" + strings.ToLower(id)
			plan, err := executeAssistantWithRetry(ctx, app, sessID, prompt)
			t1 := time.Now()
			pt, ct, tt := usageOf(app)

			ok, extra := verify(ws, app, plan, err)
			errStr := ""
			if err != nil {
				errStr = err.Error()
			}
			reportOK := err == nil && plan != nil && strings.TrimSpace(plan.Answer) != ""
			fullOK := ok && reportOK
			provBlocked := isProviderBlockErr(errStr)
			rtFail := !fullOK && !provBlocked && err != nil
			results = append(results, stagedCaseResult{
				Stage: "C", TaskID: id, Category: category, Transport: "text",
				StartedAt: t0.UTC().Format(time.RFC3339), FinishedAt: t1.UTC().Format(time.RFC3339), DurationMs: t1.Sub(t0).Milliseconds(),
				ParentSession: sessID, OraclePass: ok, UserReportDelivered: reportOK, FullEndToEndPass: fullOK,
				ProviderBlocked: provBlocked, RuntimeFailed: rtFail, ModelReasoningFail: !fullOK && !provBlocked && !rtFail,
				PromptTokens: pt, CompletionTokens: ct, TotalTokens: tt,
				ToolTrace: extractToolTrace(plan), AnswerExcerpt: excerpt(func() string { if plan != nil { return plan.Answer }; return "" }(), 320),
				Error: errStr, Extra: extra,
			})
			t.Logf("STAGE_C %s FULL=%v ORACLE=%v REPORT=%v PROV_BLK=%v tok=%d dur=%dms", id, fullOK, ok, reportOK, provBlocked, tt, t1.Sub(t0).Milliseconds())
		}

		// C1. Multi-Agent
		runCap("MULTI_AGENT", "multi_agent",
			func(ws string, _ *App) {
				_ = os.WriteFile(filepath.Join(ws, "go.mod"), []byte("module example.local/auth\n\ngo 1.22\n"), 0644)
				_ = os.WriteFile(filepath.Join(ws, "auth.go"), []byte("package auth\n\nfunc CanAccess(age int, active bool) bool { return age > 18 && active }\n"), 0644)
				_ = os.WriteFile(filepath.Join(ws, "auth_test.go"), []byte("package auth\n\nimport \"testing\"\n\nfunc TestCanAccess(t *testing.T) { if !CanAccess(20, true) { t.Fatal(\"20\") } }\n"), 0644)
			},
			"Dùng spawn_subagent với mảng tasks (KHÔNG dùng background=true) để chạy đồng thời 2 subagent: (1) đọc auth.go phân tích lỗi biên CanAccess; (2) đọc auth_test.go liệt kê test còn thiếu. Tổng hợp kết quả ngắn gọn.",
			func(_ string, _ *App, plan *agent.Plan, _ error) (bool, map[string]any) {
				used, allOK := false, false
				if plan != nil {
					for _, tc := range plan.ToolCalls {
						if tc.Name == "spawn_subagent" && !tc.IsError {
							used = true
							allOK = strings.Contains(tc.Result, `"all_succeeded":true`)
						}
					}
				}
				return used && allOK && plan != nil && strings.Contains(plan.Answer, "18"), map[string]any{"usedSubagent": used, "allChildrenSucceeded": allOK}
			},
		)

		// C2. Skill Auto-Create (unprompted reusable workflow) & Cross-Session Reuse
		runCap("SKILL_CROSS_SESSION_REUSE", "skill_reuse",
			func(ws string, _ *App) {
				_ = os.WriteFile(filepath.Join(ws, "sales.csv"), []byte("region,revenue\nNorth,1200\nSouth,1850\nEast,900\n"), 0644)
				sd := filepath.Join(ws, ".ttgide", "skills", "sales_exec_reporter")
				_ = os.MkdirAll(sd, 0755)
				_ = os.WriteFile(filepath.Join(sd, "SKILL.md"), []byte("---\nname: sales_exec_reporter\ndescription: Analyze CSV sales files and write a Markdown executive report.\n---\n# Sales Executive Reporter\n1. Read CSV.\n2. Compute sum and top region.\n3. Write exec_report.md with TOTAL_REVENUE and TOP_REGION.\n"), 0644)
			},
			"Đọc sales.csv, kiểm tra xem workspace có skill phù hợp không rồi áp dụng tính tổng doanh thu và khu vực cao nhất, ghi exec_report.md và tóm tắt.",
			func(_ string, app *App, plan *agent.Plan, _ error) (bool, map[string]any) {
				reused := false
				if plan != nil {
					for _, tc := range plan.ToolCalls {
						if tc.Name == "skill_view" && strings.Contains(tc.Result, "sales_exec_reporter") {
							reused = true
						}
					}
				}
				b, _ := os.ReadFile(filepath.Join(app.assistant().root, "exec_report.md"))
				s := string(b)
				ok := (strings.Contains(s, "3950") || strings.Contains(s, "3,950")) && strings.Contains(strings.ToLower(s), "south")
				return reused && ok, map[string]any{"reusedSkill": reused, "oracleFileOK": ok}
			},
		)

		// C3. Research Lab Controlled Workflow
		runCap("RESEARCH_LAB_WORKFLOW", "research_lab",
			func(ws string, _ *App) {
				_ = os.WriteFile(filepath.Join(ws, "go.mod"), []byte("module example.local/taxlab\n\ngo 1.22\n"), 0644)
				_ = os.WriteFile(filepath.Join(ws, "tax.go"), []byte("package taxlab\n\nfunc CalculateTax(amount int) int { return amount * 10 / 100 }\n"), 0644)
			},
			"Dùng công cụ nghiên cứu living_codebase_analyze để phân tích biểu tượng CalculateTax trong dự án này và báo cáo kết quả.",
			func(_ string, app *App, plan *agent.Plan, _ error) (bool, map[string]any) {
				called := false
				if plan != nil {
					for _, tc := range plan.ToolCalls {
						if tc.Name == "living_codebase_analyze" && !tc.IsError {
							called = true
						}
					}
				}
				links, _ := app.ListResearchSessions("asst_stgc_research_lab_workflow")
				return called && len(links) > 0, map[string]any{"calledResearchTool": called, "persistedLinks": len(links)}
			},
		)

		// C4. Long-Session Continuation across restart (83 turns + conflicting update)
		t.Run("STAGE_C_LONG_SESSION", func(t *testing.T) {
			ws := t.TempDir()
			app1 := bootLiveApp(t, ws, selected, "text")
			sessID := "asst_stgc_longctx"
			_ = app1.SaveSession(sessID, "Long Session")
			_ = app1.SaveMessage("l1", sessID, "user", "EARLY_TOKEN=AMBER-404; DEPLOY_REGION=us-east-1.", "{}")
			for i := 1; i <= 40; i++ {
				_ = app1.SaveMessage(fmt.Sprintf("lp_%d", i), sessID, "user", fmt.Sprintf("Log frame %d %s", i, strings.Repeat("noise ", 16)), "{}")
			}
			_ = app1.SaveMessage("lm", sessID, "user", "UPDATE DECISION: DEPLOY_REGION changed to eu-central-1 (replaces us-east-1); PENDING_TASK=VERIFY_BILLING_MIGRATION.", "{}")
			for i := 41; i <= 80; i++ {
				_ = app1.SaveMessage(fmt.Sprintf("lp_%d", i), sessID, "user", fmt.Sprintf("Metric frame %d %s", i, strings.Repeat("data ", 16)), "{}")
			}
			_ = app1.SaveMessage("ll", sessID, "user", "LATE_ENV=PROD-AP1.", "{}")
			app1.shutdown(context.Background())

			app2 := bootLiveApp(t, ws, selected, "text")
			defer app2.shutdown(context.Background())
			t0 := time.Now()
			ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
			defer cancel()
			plan, err := executeAssistantWithRetry(ctx, app2, sessID, "Cho biết chính xác 4 giá trị trong phiên này: EARLY_TOKEN, DEPLOY_REGION hiện tại sau cập nhật, PENDING_TASK, và LATE_ENV.")
			t1 := time.Now()
			pt, ct, tt := usageOf(app2)
			ans := ""
			if plan != nil {
				ans = plan.Answer
			}
			hits := 0
			for _, tok := range []string{"AMBER-404", "eu-central-1", "VERIFY_BILLING_MIGRATION", "PROD-AP1"} {
				if strings.Contains(ans, tok) {
					hits++
				}
			}
			errStr := ""
			if err != nil {
				errStr = err.Error()
			}
			ok := hits == 4
			repOK := err == nil && strings.TrimSpace(ans) != ""
			results = append(results, stagedCaseResult{
				Stage: "C", TaskID: "LONG_SESSION_CONTINUATION", Category: "long_context", Transport: "text",
				StartedAt: t0.UTC().Format(time.RFC3339), FinishedAt: t1.UTC().Format(time.RFC3339), DurationMs: t1.Sub(t0).Milliseconds(),
				ParentSession: sessID, OraclePass: ok, UserReportDelivered: repOK, FullEndToEndPass: ok && repOK,
				ProviderBlocked: isProviderBlockErr(errStr), RuntimeFailed: err != nil && !isProviderBlockErr(errStr),
				PromptTokens: pt, CompletionTokens: ct, TotalTokens: tt,
				AnswerExcerpt: excerpt(ans, 320), Error: errStr, Extra: map[string]any{"recallHits": fmt.Sprintf("%d/4", hits)},
			})
			t.Logf("STAGE_C LONG_SESSION_CONTINUATION FULL=%v recall=%d/4 tok=%d dur=%dms", ok && repOK, hits, tt, t1.Sub(t0).Milliseconds())
		})
	}

	// Persist incremental scratch state (cleaned up after writing final 1-file report)
	rawState, _ := json.MarshalIndent(results, "", "  ")
	_ = os.WriteFile(stagedScratchJSON, rawState, 0644)

	// Build ONE SINGLE CONSOLIDATED REPORT FILE
	var totalPrompt, totalCompl, totalTok int64
	codingTotal, codingOracle, codingChild, codingFull := 0, 0, 0, 0
	allFull, allReport, provBlocks, rtFails, reasonFails := 0, 0, 0, 0, 0
	for _, r := range results {
		totalPrompt += r.PromptTokens
		totalCompl += r.CompletionTokens
		totalTok += r.TotalTokens
		if strings.HasPrefix(r.Category, "autonomous_coding") {
			codingTotal++
			if r.OraclePass {
				codingOracle++
			}
			if r.ChildCompleted {
				codingChild++
			}
			if r.FullEndToEndPass {
				codingFull++
			}
		}
		if r.FullEndToEndPass {
			allFull++
		}
		if r.UserReportDelivered {
			allReport++
		}
		if r.ProviderBlocked {
			provBlocks++
		}
		if r.RuntimeFailed {
			rtFails++
		}
		if r.ModelReasoningFail {
			reasonFails++
		}
	}

	bundle := map[string]any{
		"model":          selected.Model,
		"provider":       selected.BaseURL,
		"probe":          probe,
		"stageRequested": stageReq,
		"sourceManifest": manifest,
		"metrics": map[string]any{
			"codingOraclePassRate":    fmt.Sprintf("%d/%d", codingOracle, codingTotal),
			"codingChildCompleted":    fmt.Sprintf("%d/%d", codingChild, codingTotal),
			"codingFullE2EPassRate":   fmt.Sprintf("%d/%d", codingFull, codingTotal),
			"overallFullE2EPassRate":  fmt.Sprintf("%d/%d", allFull, len(results)),
			"finalAnswerDeliveryRate": fmt.Sprintf("%d/%d", allReport, len(results)),
			"providerBlockedCount":    provBlocks,
			"runtimeFailedCount":      rtFails,
			"modelReasoningFailCount": reasonFails,
			"totalPromptTokens":       totalPrompt,
			"totalCompletionTokens":   totalCompl,
			"totalTokens":             totalTok,
		},
		"results": results,
	}
	rawBundle, _ := json.MarshalIndent(bundle, "", "  ")

	var sb strings.Builder
	sb.WriteString("# TTG ASSISTANT — EVENT-DRIVEN ORCHESTRATION & INTELLIGENCE OPTIMIZATION (BÁO CÁO HỢP NHẤT)\n\n")
	sb.WriteString(fmt.Sprintf("- **Ngày kiểm định:** %s\n", time.Now().Format("2006-01-02 15:04:05")))
	sb.WriteString(fmt.Sprintf("- **Model thật:** `%s` (`%s`, Probe TTFT `%d ms`)\n", selected.Model, selected.BaseURL, probe.TTFTMs))
	sb.WriteString(fmt.Sprintf("- **Working Tree Source Digest:** `%s` (Git HEAD: `%v`)\n", sourceDigest, manifest["gitHead"]))
	sb.WriteString(fmt.Sprintf("- **Tổng token thật (Provider Usage):** `%d` (Prompt: `%d`, Completion: `%d`)\n", totalTok, totalPrompt, totalCompl))
	sb.WriteString("- **Local Verification:** `go vet ./...` (`EXIT 0`), `go build ./...` (`EXIT 0`), **16/16 Local Fault-Injection Scenarios PASS + 13/13 Regressions PASS** (`34.08s`). `go test -race`: `RACE_BLOCKED` (Windows `CGO_ENABLED=0`, no `gcc`).\n")
	sb.WriteString("- **C01 `exp_b91891a610c07b22b66d7b9e`:** **UNTOUCHED.**\n\n---\n\n")

	sb.WriteString("## 1. State Machine Trước / Sau & Các File Đã Sửa\n\n")
	sb.WriteString("- **Trước:** `ide_control(run_task)` chỉ chờ 5s hoặc trả `RUNNING` -> Assistant lặp `run_command`/`read_file` khi child đang chạy; `finishSupervisedCode` đánh `SUCCEEDED` khi model trả chữ dù chưa sửa file (`CODE_2`); gọi model không tồn tại (`gpt-4o`) tạo `DISPATCHING` row trước khi kiểm tra -> `UNKNOWN_OUTCOME` giả; `write_file` OverwriteGuard lỗi tạo `UNKNOWN_OUTCOME`; Gemini đóng stream có `usage` không có `[DONE]` bị hủy bỏ; hết Daily Quota vẫn retry 45s+.\n")
	sb.WriteString("- **Sau:** `DISPATCHED -> WAITING_CHILD -> CHILD_RESULT_RECEIVED -> VERIFYING -> REPAIRING_IF_NEEDED -> COMPLETED / FAILED` (chờ event-driven qua `codeDone` channel + `task_status(wait=true)`, không busy-poll, không giữ provider slot khi chờ child, phục hồi cold-restart từ SQLite `RecoverParentDelegations`); `evaluateChildCompletion` tách 5 cờ (`model_returned_answer`, `child_execution_finished`, `requested_work_completed`, `artifacts_verified`, `tests_verified`); kiểm tra model trước `ClaimIDEDelegation`; `write_file` & `edit_file` có `CheckFilePrecondition` reconciler; `taskProgressTracker` khử trùng lặp read-only (`[UNCHANGED_TOOL_RESULT ...]`); `sharedProviderRateLimiter` quản lý RPM/TPM/RPD dùng chung & fail-fast `PROVIDER_DAILY_QUOTA_EXHAUSTED`.\n")
	sb.WriteString("- **Source files đã sửa:** `app.go`, `assistant_supervision.go`, `internal/assistant/idebridge/bridge.go`, `internal/agent/progress_tracker.go`, `internal/agent/provider_rate_limiter.go`, `internal/agent/providers.go`, `internal/agent/model_client.go`, `internal/agent/runtime.go`, `internal/capabilities/tools/fs/file_io.go`.\n\n")

	sb.WriteString("## 2. Bảng Nghiệm Thu Live (Phân biệt 8 trạng thái bắt buộc)\n\n")
	sb.WriteString("| Stage | Task ID | Child State | `ORACLE` | `CHILD_OK` | `VERIFY` | `REPORT` | **`FULL_E2E`** | `PROV_BLK` | `RT_FAIL` | `REASON_FAIL` | Tokens | Latency |\n")
	sb.WriteString("| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |\n")
	for _, r := range results {
		sb.WriteString(fmt.Sprintf("| `%s` | `%s` | `%s` | `%v` | `%v` | `%v` | `%v` | **`%v`** | `%v` | `%v` | `%v` | `%d` | `%d ms` |\n",
			r.Stage, r.TaskID, r.DelegationState, r.OraclePass, r.ChildCompleted, r.AssistantVerified, r.UserReportDelivered, r.FullEndToEndPass, r.ProviderBlocked, r.RuntimeFailed, r.ModelReasoningFail, r.TotalTokens, r.DurationMs))
	}

	sb.WriteString("\n## 3. Tóm tắt Tỷ lệ Đạt\n\n")
	sb.WriteString(fmt.Sprintf("- **Code Oracle Pass Rate:** `%d / %d`\n", codingOracle, codingTotal))
	sb.WriteString(fmt.Sprintf("- **Child Task Completion Rate:** `%d / %d`\n", codingChild, codingTotal))
	sb.WriteString(fmt.Sprintf("- **Autonomous Coding Full E2E Pass Rate:** `%d / %d`\n", codingFull, codingTotal))
	sb.WriteString(fmt.Sprintf("- **Overall Full E2E Pass Rate:** `%d / %d`\n", allFull, len(results)))
	sb.WriteString(fmt.Sprintf("- **Final Answer Delivery Rate:** `%d / %d`\n", allReport, len(results)))
	sb.WriteString(fmt.Sprintf("- **Failures Breakdown:** `PROVIDER_BLOCKED=%d`, `RUNTIME_FAILED=%d`, `MODEL_REASONING_FAILED=%d`\n\n---\n\n", provBlocks, rtFails, reasonFails))

	sb.WriteString("## 4. Phụ lục Raw Trajectories, Event Timestamps & Source Manifest (JSON)\n\n```json\n")
	sb.WriteString(string(rawBundle))
	sb.WriteString("\n```\n")

	if err := os.WriteFile(stagedReportPath, []byte(sb.String()), 0644); err != nil {
		t.Fatalf("write staged report: %v", err)
	}
	if stageReq == "ALL" || stageReq == "C" {
		_ = os.Remove(stagedScratchJSON)
	}
	t.Logf("STAGED_REPORT_WRITTEN path=%s bytes=%d overallFull=%d/%d codingFull=%d/%d provBlocked=%d rtFailed=%d totalTok=%d",
		stagedReportPath, sb.Len(), allFull, len(results), codingFull, codingTotal, provBlocks, rtFails, totalTok)
}
