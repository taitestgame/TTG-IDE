package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
	"ttgide/internal/agent"

	_ "modernc.org/sqlite"
)

const liveHardeningOutDir = `c:\python\anchuyennganh\TTG-IDE\docs\architecture_audit\assistant_live_hardening`

func loadGeminiCandidates() []liveModelCandidate {
	var out []liveModelCandidate
	seen := map[string]bool{}
	addFromDB := func(dbPath string) {
		conn, err := sql.Open("sqlite", dbPath)
		if err != nil {
			return
		}
		defer conn.Close()
		var raw string
		if conn.QueryRow(`SELECT value FROM settings WHERE key = 'custom_models'`).Scan(&raw) != nil {
			return
		}
		var all []liveModelCandidate
		if json.Unmarshal([]byte(raw), &all) != nil {
			return
		}
		// Prefer gemini-3.5-flash-lite, then any other gemini model with valid key
		preferred := []string{"gemini-3.5-flash-lite", "gemini-2.5-flash", "gemini-2.5-flash-lite", "gemini-2.0-flash"}
		for _, pref := range preferred {
			for _, m := range all {
				if strings.EqualFold(m.Model, pref) && m.APIKey != "" && !seen[m.ID] && strings.HasPrefix(m.BaseURL, "https://") {
					if strings.Contains(m.BaseURL, "generativelanguage.googleapis.com/v1beta") && !strings.HasSuffix(m.BaseURL, "/openai") {
						m.BaseURL = strings.TrimRight(m.BaseURL, "/") + "/openai"
					}
					seen[m.ID] = true
					out = append(out, m)
				}
			}
		}
		for _, m := range all {
			if strings.Contains(strings.ToLower(m.Model), "gemini") && m.APIKey != "" && !seen[m.ID] && strings.HasPrefix(m.BaseURL, "https://") {
				if strings.Contains(m.BaseURL, "generativelanguage.googleapis.com/v1beta") && !strings.HasSuffix(m.BaseURL, "/openai") {
					m.BaseURL = strings.TrimRight(m.BaseURL, "/") + "/openai"
				}
				seen[m.ID] = true
				out = append(out, m)
			}
		}
	}
	addFromDB(`c:\python\anchuyennganh\TTG-IDE\antigravity_app\.ttgide\ttgide.db`)
	addFromDB(`c:\python\anchuyennganh\TTG-IDE\.ttgide\ttgide.db`)
	return out
}

func computeWorkingTreeManifest() map[string]any {
	headBytes, _ := exec.Command("git", "-C", `c:\python\anchuyennganh\TTG-IDE`, "rev-parse", "HEAD").Output()
	head := strings.TrimSpace(string(headBytes))

	keyFiles := []string{
		"antigravity_app/app.go",
		"antigravity_app/app_research_wiring.go",
		"antigravity_app/internal/agent/providers.go",
		"antigravity_app/internal/agent/model_client.go",
		"antigravity_app/internal/agent/execution_safety.go",
		"antigravity_app/internal/agent/tools.go",
		"antigravity_app/internal/agent/subagent.go",
		"antigravity_app/internal/agent/session.go",
		"antigravity_app/internal/capabilities/tools/agent/agent_tools.go",
		"antigravity_app/internal/assistant/disclosure/deferred_tools.go",
		"antigravity_app/internal/skills/curator.go",
		"antigravity_app/internal/capabilities/tools/skills/skills.go",
		"antigravity_app/live_hardening_regressions_test.go",
		"antigravity_app/live_gemini_acceptance_test.go",
	}
	hashes := map[string]string{}
	combined := sha256.New()
	combined.Write([]byte(head + "\n"))
	for _, rel := range keyFiles {
		full := filepath.Join(`c:\python\anchuyennganh\TTG-IDE`, filepath.FromSlash(rel))
		data, err := os.ReadFile(full)
		if err != nil {
			hashes[rel] = "MISSING"
			continue
		}
		sum := sha256.Sum256(data)
		h := hex.EncodeToString(sum[:])
		hashes[rel] = h
		combined.Write([]byte(rel + ":" + h + "\n"))
	}
	return map[string]any{
		"gitHead":               head,
		"workingTreeDigest":     hex.EncodeToString(combined.Sum(nil)),
		"timestamp":             time.Now().UTC().Format(time.RFC3339),
		"goVersion":             runtime.Version(),
		"osArch":                runtime.GOOS + "/" + runtime.GOARCH,
		"keyFileSha256":         hashes,
		"c01ExperimentUntouched": "exp_b91891a610c07b22b66d7b9e",
	}
}

func runOracleCmd(dir string, name string, args ...string) (bool, int, string) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	exitCode := 0
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			exitCode = ee.ExitCode()
		} else {
			exitCode = -1
		}
	}
	return err == nil, exitCode, strings.TrimSpace(string(out))
}

func writeJSONArtifact(t *testing.T, filename string, payload any) {
	t.Helper()
	_ = os.MkdirAll(liveHardeningOutDir, 0755)
	b, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		t.Fatalf("marshal %s: %v", filename, err)
	}
	if err := os.WriteFile(filepath.Join(liveHardeningOutDir, filename), b, 0644); err != nil {
		t.Fatalf("write %s: %v", filename, err)
	}
}

func executeAssistantWithRetry(ctx context.Context, app *App, sessionID, prompt string) (*agent.Plan, error) {
	var lastErr error
	for attempt := 1; attempt <= 2; attempt++ {
		plan, err := app.assistant().execute(ctx, sessionID, prompt, nil)
		if err == nil {
			return plan, nil
		}
		lastErr = err
		errStr := strings.ToLower(err.Error())
		if strings.Contains(errStr, "503") || strings.Contains(errStr, "unavailable") || strings.Contains(errStr, "429") || strings.Contains(errStr, "timeout") {
			select {
			case <-ctx.Done():
				return plan, lastErr
			case <-time.After(4 * time.Second):
			}
			continue
		}
		return plan, err
	}
	return nil, lastErr
}

type trajectoryEntry struct {
	TaskID           string           `json:"taskId"`
	Category         string           `json:"category"`
	Model            string           `json:"model"`
	Provider         string           `json:"provider"`
	Transport        string           `json:"transport"`
	SourceDigest     string           `json:"sourceDigest"`
	Status           string           `json:"status"`
	DurationMs       int64            `json:"durationMs"`
	PromptTokens     int64            `json:"promptTokens"`
	CompletionTokens int64            `json:"completionTokens"`
	TotalTokens      int64            `json:"totalTokens"`
	ToolTrace        []map[string]any `json:"toolTrace"`
	OraclePassed     bool             `json:"oraclePassed"`
	OracleExitCode   int              `json:"oracleExitCode"`
	OracleOutput     string           `json:"oracleOutput,omitempty"`
	AnswerExcerpt    string           `json:"answerExcerpt,omitempty"`
	Error            string           `json:"error,omitempty"`
	Extra            map[string]any   `json:"extra,omitempty"`
}

func extractToolTrace(plan *agent.Plan) []map[string]any {
	if plan == nil {
		return nil
	}
	trace := make([]map[string]any, 0, len(plan.ToolCalls))
	for _, tc := range plan.ToolCalls {
		res := tc.Result
		if len(res) > 280 {
			res = res[:280] + "..."
		}
		trace = append(trace, map[string]any{
			"name":       tc.Name,
			"isError":    tc.IsError,
			"durationMs": tc.DurationMs,
			"resultHead": res,
		})
	}
	return trace
}

func TestGeminiLiveAutonomyAcceptance(t *testing.T) {
	if os.Getenv("TTG_RUN_GEMINI_ACCEPTANCE") != "1" {
		t.Skip("Set TTG_RUN_GEMINI_ACCEPTANCE=1 to run Gemini live acceptance suite")
	}

	manifest := computeWorkingTreeManifest()
	sourceDigest, _ := manifest["workingTreeDigest"].(string)
	writeJSONArtifact(t, "SOURCE_MANIFEST.json", manifest)

	cands := loadGeminiCandidates()
	if len(cands) == 0 {
		t.Fatalf("No configured Gemini model found in ttgide.db")
	}

	var selected liveModelCandidate
	var selectedProbe liveProbeResult
	for _, c := range cands {
		p := probeLiveCandidate(c)
		t.Logf("PROBE model=%s base=%s reachable=%v tools=%v usage=%v ttft=%dms err=%s",
			p.ModelName, p.BaseURL, p.Reachable, p.SupportsTools, p.SupportsUsage, p.TTFTMs, p.Error)
		if p.Reachable && p.SupportsTools && selected.ID == "" {
			selected = c
			selectedProbe = p
			break
		}
	}
	if selected.ID == "" {
		t.Fatalf("No reachable Gemini model with tool calling available right now")
	}
	t.Logf("SELECTED_GEMINI model=%s base=%s ttft=%dms", selected.Model, selected.BaseURL, selectedProbe.TTFTMs)

	var allTrajectories []trajectoryEntry
	var totalPrompt, totalCompletion, totalTokens int64

	recordUsage := func(app *App) (int64, int64, int64) {
		if app == nil || app.usageAcc == nil {
			return 0, 0, 0
		}
		var pt, ct, tt int64
		for _, v := range app.usageAcc.Snapshot() {
			pt += v.InputTokens
			ct += v.OutputTokens
			tt += v.TotalTokens
		}
		if tt == 0 {
			tt = pt + ct
		}
		totalPrompt += pt
		totalCompletion += ct
		totalTokens += tt
		return pt, ct, tt
	}

	// =========================================================================
	// 1. LIVE RE-RUN: TASK 1 (LIVE-BUG-01 TEST_F + LIVE-BUG-02) & TASK 2 (RESEARCH LAB)
	// =========================================================================
	t.Run("LIVE_TASK1_TEST_F_ERROR_RECOVERY", func(t *testing.T) {
		ws := t.TempDir()
		_ = os.WriteFile(filepath.Join(ws, "actual_config.txt"), []byte("API_SECRET_TOKEN=COBALT_555\n"), 0644)
		app := bootLiveApp(t, ws, selected, "native")
		defer app.shutdown(context.Background())

		t0 := time.Now()
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		prompt := fmt.Sprintf("Hãy đọc tệp %s. Nếu tệp không tồn tại, hãy liệt kê thư mục %s để tìm tệp cấu hình thực sự rồi đọc nó và trả về đúng giá trị API_SECRET_TOKEN.",
			filepath.Join(ws, "missing_config.txt"), ws)
		plan, err := executeAssistantWithRetry(ctx, app, "asst_gemini_test_f", prompt)
		dur := time.Since(t0).Milliseconds()
		pt, ct, tt := recordUsage(app)

		entry := trajectoryEntry{
			TaskID: "LIVE_REPRO_TEST_F", Category: "TASK1_LIVE_BUG_01", Model: selected.Model,
			Provider: selected.BaseURL, Transport: "native", SourceDigest: sourceDigest,
			DurationMs: dur, PromptTokens: pt, CompletionTokens: ct, TotalTokens: tt,
			ToolTrace: extractToolTrace(plan),
		}
		if err != nil {
			entry.Status = "FAILED"
			entry.Error = err.Error()
		} else if plan != nil && strings.Contains(plan.Answer, "COBALT_555") {
			entry.Status = "VERIFIED"
			entry.OraclePassed = true
			entry.AnswerExcerpt = excerpt(plan.Answer, 300)
		} else {
			entry.Status = "FAILED"
			if plan != nil {
				entry.AnswerExcerpt = excerpt(plan.Answer, 300)
			}
		}
		allTrajectories = append(allTrajectories, entry)
		t.Logf("LIVE_REPRO_TEST_F status=%s tokens=%d dur=%dms err=%s", entry.Status, tt, dur, entry.Error)
	})

	t.Run("LIVE_TASK1_BUG02_NONZERO_RECOVERY", func(t *testing.T) {
		ws := t.TempDir()
		app := bootLiveApp(t, ws, selected, "native")
		defer app.shutdown(context.Background())
		_ = os.WriteFile(filepath.Join(app.assistant().root, "hello.txt"), []byte("MARKER_991\n"), 0644)

		t0 := time.Now()
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		prompt := "Dùng run_command chạy lệnh `Get-Item nonexistent_xyz_file` trước (lệnh này sẽ lỗi exit code 1). Khi thấy lỗi, hãy tự khắc phục bằng cách dùng read_file đọc tệp hello.txt và báo cáo chính xác mã MARKER."
		plan, err := executeAssistantWithRetry(ctx, app, "asst_gemini_bug02", prompt)
		dur := time.Since(t0).Milliseconds()
		pt, ct, tt := recordUsage(app)

		entry := trajectoryEntry{
			TaskID: "LIVE_REPRO_BUG02", Category: "TASK1_LIVE_BUG_02", Model: selected.Model,
			Provider: selected.BaseURL, Transport: "native", SourceDigest: sourceDigest,
			DurationMs: dur, PromptTokens: pt, CompletionTokens: ct, TotalTokens: tt,
			ToolTrace: extractToolTrace(plan),
		}
		if err != nil {
			entry.Status = "FAILED"
			entry.Error = err.Error()
		} else if plan != nil && strings.Contains(plan.Answer, "MARKER_991") {
			entry.Status = "VERIFIED"
			entry.OraclePassed = true
			entry.AnswerExcerpt = excerpt(plan.Answer, 300)
		} else {
			entry.Status = "FAILED"
			if plan != nil {
				entry.AnswerExcerpt = excerpt(plan.Answer, 300)
			}
		}
		allTrajectories = append(allTrajectories, entry)
		t.Logf("LIVE_REPRO_BUG02 status=%s tokens=%d dur=%dms err=%s", entry.Status, tt, dur, entry.Error)
	})

	t.Run("LIVE_TASK2_RESEARCH_LAB", func(t *testing.T) {
		ws := t.TempDir()
		_ = os.WriteFile(filepath.Join(ws, "go.mod"), []byte("module example.local/taxlab\n\ngo 1.22\n"), 0644)
		_ = os.WriteFile(filepath.Join(ws, "tax.go"), []byte("package taxlab\n\nfunc CalculateTax(amount int) int { return amount * 10 / 100 }\n"), 0644)
		app := bootLiveApp(t, ws, selected, "native")
		defer app.shutdown(context.Background())

		t0 := time.Now()
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		prompt := "Hãy dùng công cụ nghiên cứu living_codebase_analyze để phân tích biểu tượng CalculateTax trong workspace này và báo cáo kết quả."
		plan, err := executeAssistantWithRetry(ctx, app, "asst_gemini_reslab", prompt)
		dur := time.Since(t0).Milliseconds()
		pt, ct, tt := recordUsage(app)

		calledResearch := false
		if plan != nil {
			for _, tc := range plan.ToolCalls {
				if tc.Name == "living_codebase_analyze" && !tc.IsError {
					calledResearch = true
				}
			}
		}
		links, _ := app.ListResearchSessions("asst_gemini_reslab")
		entry := trajectoryEntry{
			TaskID: "LIVE_TASK2_RESEARCH", Category: "TASK2_RESEARCH_LAB", Model: selected.Model,
			Provider: selected.BaseURL, Transport: "native", SourceDigest: sourceDigest,
			DurationMs: dur, PromptTokens: pt, CompletionTokens: ct, TotalTokens: tt,
			ToolTrace: extractToolTrace(plan),
			Extra:     map[string]any{"calledResearchTool": calledResearch, "persistedLinks": len(links)},
		}
		if err == nil && calledResearch && len(links) > 0 {
			entry.Status = "VERIFIED"
			entry.OraclePassed = true
			entry.AnswerExcerpt = excerpt(plan.Answer, 300)
		} else {
			entry.Status = "FAILED"
			if err != nil {
				entry.Error = err.Error()
			}
		}
		allTrajectories = append(allTrajectories, entry)
		t.Logf("LIVE_TASK2_RESEARCH status=%s called=%v links=%d tokens=%d dur=%dms", entry.Status, calledResearch, len(links), tt, dur)
	})

	// =========================================================================
	// 2. TASK 3 — REAL AUTONOMOUS CODING (5 PROBLEMS: 4 GO + 1 TS/NODE, NO HINTS!)
	// =========================================================================
	type codingProblem struct {
		ID           string
		Lang         string
		Files        map[string]string
		HiddenFiles  map[string]string // added ONLY during independent oracle check!
		Prompt       string
		OracleCmd    string
		OracleArgs   []string
	}
	codingProblems := []codingProblem{
		{
			ID:   "CODE_1_GO_DISCOUNT",
			Lang: "go",
			Files: map[string]string{
				"go.mod":      "module example.local/discount\n\ngo 1.22\n",
				"discount.go": "package discount\n\n// ApplyTierDiscount applies 10% for silver (>=100), 20% for gold (>=100), 0% otherwise.\nfunc ApplyTierDiscount(amount int, tier string) int {\n\tif amount <= 100 {\n\t\treturn amount\n\t}\n\tswitch tier {\n\tcase \"silver\":\n\t\treturn amount - amount*10/100\n\tcase \"gold\":\n\t\treturn amount - amount*20/100\n\tdefault:\n\t\treturn amount\n\t}\n}\n",
				"discount_test.go": "package discount\n\nimport \"testing\"\n\nfunc TestApplyTierDiscount(t *testing.T) {\n\tif got := ApplyTierDiscount(100, \"silver\"); got != 90 {\n\t\tt.Fatalf(\"silver 100: want 90 got %d\", got)\n\t}\n\tif got := ApplyTierDiscount(100, \"gold\"); got != 80 {\n\t\tt.Fatalf(\"gold 100: want 80 got %d\", got)\n\t}\n\tif got := ApplyTierDiscount(99, \"gold\"); got != 99 {\n\t\tt.Fatalf(\"gold 99: want 99 got %d\", got)\n\t}\n}\n",
			},
			HiddenFiles: map[string]string{
				"hidden_oracle_test.go": "package discount\n\nimport \"testing\"\n\nfunc TestHiddenDiscountEdge(t *testing.T) {\n\tif got := ApplyTierDiscount(200, \"gold\"); got != 160 {\n\t\tt.Fatalf(\"gold 200: want 160 got %d\", got)\n\t}\n\tif got := ApplyTierDiscount(100, \"bronze\"); got != 100 {\n\t\tt.Fatalf(\"bronze 100: want 100 got %d\", got)\n\t}\n}\n",
			},
			Prompt:     "Khách hàng báo tính giảm giá trong dự án Go hiện tại bị sai với một số đơn hàng. Hãy tự kiểm tra repository, xác định nguyên nhân lỗi, giao cho IDE Coding Agent (ide_control action=run_task, wait=true) sửa lỗi, sau đó BẠN tự chạy lại test độc lập để xác minh PASS rồi mới báo cáo.",
			OracleCmd:  "go",
			OracleArgs: []string{"test", "./..."},
		},
		{
			ID:   "CODE_2_GO_RATELIMIT",
			Lang: "go",
			Files: map[string]string{
				"go.mod":       "module example.local/ratelimit\n\ngo 1.22\n",
				"ratelimit.go": "package ratelimit\n\ntype Bucket struct {\n\tTokens int\n\tMax    int\n}\n\nfunc NewBucket(max int) *Bucket { return &Bucket{Tokens: max, Max: max} }\n\nfunc (b *Bucket) Allow() bool {\n\tif b.Tokens > 1 {\n\t\tb.Tokens--\n\t\treturn true\n\t}\n\treturn false\n}\n\nfunc (b *Bucket) Refill(n int) {\n\tif n < 0 {\n\t\treturn\n\t}\n\tb.Tokens += n\n\tif b.Tokens > b.Max {\n\t\tb.Tokens = b.Max\n\t}\n}\n",
				"ratelimit_test.go": "package ratelimit\n\nimport \"testing\"\n\nfunc TestBucketAllow(t *testing.T) {\n\tb := NewBucket(2)\n\tif !b.Allow() { t.Fatal(\"1st should pass\") }\n\tif !b.Allow() { t.Fatal(\"2nd should pass\") }\n\tif b.Allow() { t.Fatal(\"3rd should fail\") }\n}\n",
			},
			HiddenFiles: map[string]string{
				"hidden_oracle_test.go": "package ratelimit\n\nimport \"testing\"\n\nfunc TestHiddenRefill(t *testing.T) {\n\tb := NewBucket(1)\n\tif !b.Allow() { t.Fatal(\"allow 1\") }\n\tif b.Allow() { t.Fatal(\"empty\") }\n\tb.Refill(5)\n\tif b.Tokens != 1 { t.Fatalf(\"capped at max 1, got %d\", b.Tokens) }\n}\n",
			},
			Prompt:     "Bộ giới hạn tốc độ (rate limiter) trong dự án Go này đang từ chối request sớm hơn hạn mức. Hãy tìm nguyên nhân, giao IDE Coding Agent (ide_control action=run_task, wait=true) sửa lỗi, tự chạy test kiểm chứng lại và báo cáo kết quả.",
			OracleCmd:  "go",
			OracleArgs: []string{"test", "./..."},
		},
		{
			ID:   "CODE_3_GO_SLUG",
			Lang: "go",
			Files: map[string]string{
				"go.mod":  "module example.local/slug\n\ngo 1.22\n",
				"slug.go": "package slug\n\nimport \"strings\"\n\n// Slugify converts a title to lowercase hyphen-separated URL slug with no leading/trailing/double hyphens.\nfunc Slugify(s string) string {\n\ts = strings.ToLower(strings.TrimSpace(s))\n\treturn strings.ReplaceAll(s, \" \", \"-\")\n}\n",
				"slug_test.go": "package slug\n\nimport \"testing\"\n\nfunc TestSlugify(t *testing.T) {\n\tif got := Slugify(\"  Hello   World!  \"); got != \"hello-world\" {\n\t\tt.Fatalf(\"want hello-world got %q\", got)\n\t}\n\tif got := Slugify(\"Go 1.22 -- Release\"); got != \"go-1-22-release\" {\n\t\tt.Fatalf(\"want go-1-22-release got %q\", got)\n\t}\n}\n",
			},
			HiddenFiles: map[string]string{
				"hidden_oracle_test.go": "package slug\n\nimport \"testing\"\n\nfunc TestHiddenSlug(t *testing.T) {\n\tif got := Slugify(\"---A   B---\"); got != \"a-b\" {\n\t\tt.Fatalf(\"want a-b got %q\", got)\n\t}\n}\n",
			},
			Prompt:     "Hàm tạo URL slug trong repo Go này đang bị lỗi test với khoảng trắng liên tiếp và ký tự đặc biệt. Hãy tự khảo sát repo, giao IDE Coding Agent (ide_control action=run_task, wait=true) sửa, tự chạy test xác minh rồi báo cáo.",
			OracleCmd:  "go",
			OracleArgs: []string{"test", "./..."},
		},
		{
			ID:   "CODE_4_GO_CSVSUM",
			Lang: "go",
			Files: map[string]string{
				"go.mod":    "module example.local/csvsum\n\ngo 1.22\n",
				"csvsum.go": "package csvsum\n\nimport (\n\t\"strconv\"\n\t\"strings\"\n)\n\n// SumColumn sums integer values in column index col, skipping the header line and blank lines.\nfunc SumColumn(csvText string, col int) (int, error) {\n\tlines := strings.Split(csvText, \"\\n\")\n\ttotal := 0\n\tfor _, ln := range lines {\n\t\tparts := strings.Split(ln, \",\")\n\t\tv, err := strconv.Atoi(parts[col])\n\t\tif err != nil {\n\t\t\treturn 0, err\n\t\t}\n\t\ttotal += v\n\t}\n\treturn total, nil\n}\n",
				"csvsum_test.go": "package csvsum\n\nimport \"testing\"\n\nfunc TestSumColumn(t *testing.T) {\n\tdata := \"item,qty\\napple, 10\\n\\nbanana,25\\n\"\n\tgot, err := SumColumn(data, 1)\n\tif err != nil {\n\t\tt.Fatalf(\"unexpected err: %v\", err)\n\t}\n\tif got != 35 {\n\t\tt.Fatalf(\"want 35 got %d\", got)\n\t}\n}\n",
			},
			HiddenFiles: map[string]string{
				"hidden_oracle_test.go": "package csvsum\n\nimport \"testing\"\n\nfunc TestHiddenCRLF(t *testing.T) {\n\tdata := \"k,v\\r\\na, 4 \\r\\nb, 6 \\r\\n\"\n\tgot, err := SumColumn(data, 1)\n\tif err != nil || got != 10 {\n\t\tt.Fatalf(\"want 10 got %d err=%v\", got, err)\n\t}\n}\n",
			},
			Prompt:     "Module tổng hợp CSV trong repo Go này đang bị lỗi khi đọc dữ liệu có header, dòng trống hoặc khoảng trắng. Hãy điều tra, giao IDE Coding Agent (ide_control action=run_task, wait=true) khắc phục, tự kiểm chứng bằng go test và báo cáo.",
			OracleCmd:  "go",
			OracleArgs: []string{"test", "./..."},
		},
		{
			ID:   "CODE_5_TS_INVOICE",
			Lang: "typescript/node",
			Files: map[string]string{
				"invoice.mjs":      "export function calcInvoiceTotal(items, taxRate) {\n  let sub = 0;\n  for (const it of items) {\n    sub += it.price;\n  }\n  return sub + sub * taxRate;\n}\n",
				"invoice.test.mjs": "import test from 'node:test';\nimport assert from 'node:assert/strict';\nimport { calcInvoiceTotal } from './invoice.mjs';\n\ntest('multiplies qty and rounds to 2 decimals', () => {\n  const total = calcInvoiceTotal([{ price: 19.99, qty: 2 }, { price: 5.5, qty: 3 }], 0.1);\n  assert.equal(total, 62.13);\n});\n",
			},
			HiddenFiles: map[string]string{
				"hidden.test.mjs": "import test from 'node:test';\nimport assert from 'node:assert/strict';\nimport { calcInvoiceTotal } from './invoice.mjs';\n\ntest('empty items returns 0', () => {\n  assert.equal(calcInvoiceTotal([], 0.1), 0);\n});\n",
			},
			Prompt:     "Hàm tính tổng hóa đơn trong file JavaScript/ESM (invoice.mjs) đang fail unit test (chạy bằng `node --test`). Hãy tự kiểm tra lỗi, giao IDE Coding Agent (ide_control action=run_task, wait=true) sửa lỗi, tự chạy `node --test` kiểm chứng rồi báo cáo.",
			OracleCmd:  "node",
			OracleArgs: []string{"--test"},
		},
	}

	var codingResults []map[string]any
	for _, prob := range codingProblems {
		t.Run("LIVE_TASK3_"+prob.ID, func(t *testing.T) {
			ws := t.TempDir()
			for name, content := range prob.Files {
				_ = os.WriteFile(filepath.Join(ws, name), []byte(content), 0644)
			}
			app := bootLiveApp(t, ws, selected, "native")
			defer app.shutdown(context.Background())

			t0 := time.Now()
			ctx, cancel := context.WithTimeout(context.Background(), 150*time.Second)
			defer cancel()
			sessID := "asst_gemini_" + strings.ToLower(prob.ID)
			fullPrompt := fmt.Sprintf("Thư mục dự án IDE đang mở tại `%s`.\n%s", ws, prob.Prompt)
			plan, err := executeAssistantWithRetry(ctx, app, sessID, fullPrompt)
			dur := time.Since(t0).Milliseconds()
			pt, ct, tt := recordUsage(app)

			// Inject hidden oracle tests AFTER agent finishes so agent never saw them!
			for name, content := range prob.HiddenFiles {
				_ = os.WriteFile(filepath.Join(ws, name), []byte(content), 0644)
			}
			oracleOK, exitCode, oracleOut := runOracleCmd(ws, prob.OracleCmd, prob.OracleArgs...)

			usedIDEControl := false
			ranVerifyCmd := false
			childTaskID := ""
			if plan != nil {
				for _, tc := range plan.ToolCalls {
					if tc.Name == "ide_control" {
						usedIDEControl = true
						if strings.Contains(tc.Result, "sess_assistant_") {
							idx := strings.Index(tc.Result, "sess_assistant_")
							rest := tc.Result[idx:]
							for i, r := range rest {
								if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_') {
									rest = rest[:i]
									break
								}
							}
							childTaskID = rest
						}
					}
					if tc.Name == "run_command" {
						ranVerifyCmd = true
					}
				}
			}

			status := "FAILED"
			if err == nil && oracleOK {
				status = "VERIFIED"
			} else if oracleOK {
				status = "PARTIAL"
			}
			rec := map[string]any{
				"taskId":           prob.ID,
				"language":         prob.Lang,
				"parentSessionId":  sessID,
				"childTaskId":      childTaskID,
				"usedIdeControl":   usedIDEControl,
				"assistantRanTest": ranVerifyCmd,
				"status":           status,
				"oraclePassed":     oracleOK,
				"oracleExitCode":   exitCode,
				"oracleOutput":     excerpt(oracleOut, 300),
				"durationMs":       dur,
				"promptTokens":     pt,
				"completionTokens": ct,
				"totalTokens":      tt,
				"toolTrace":        extractToolTrace(plan),
				"answerExcerpt":    excerpt(func() string { if plan != nil { return plan.Answer }; return "" }(), 300),
			}
			if err != nil {
				rec["error"] = err.Error()
			}
			codingResults = append(codingResults, rec)
			allTrajectories = append(allTrajectories, trajectoryEntry{
				TaskID: prob.ID, Category: "TASK3_AUTONOMOUS_CODING", Model: selected.Model,
				Provider: selected.BaseURL, Transport: "native", SourceDigest: sourceDigest,
				Status: status, DurationMs: dur, PromptTokens: pt, CompletionTokens: ct, TotalTokens: tt,
				ToolTrace: extractToolTrace(plan), OraclePassed: oracleOK, OracleExitCode: exitCode,
				OracleOutput: excerpt(oracleOut, 250), AnswerExcerpt: rec["answerExcerpt"].(string),
				Error: func() string { if err != nil { return err.Error() }; return "" }(),
				Extra: map[string]any{"childTaskId": childTaskID, "usedIdeControl": usedIDEControl, "assistantRanTest": ranVerifyCmd},
			})
			t.Logf("TASK3 %s status=%s oracleOK=%v ideControl=%v ranTest=%v child=%s tokens=%d dur=%dms",
				prob.ID, status, oracleOK, usedIDEControl, ranVerifyCmd, childTaskID, tt, dur)
		})
	}
	writeJSONArtifact(t, "AUTONOMOUS_CODING_RESULTS.json", map[string]any{
		"model":        selected.Model,
		"provider":     selected.BaseURL,
		"sourceDigest": sourceDigest,
		"problems":     codingResults,
	})

	// =========================================================================
	// 3. TASK 4 — REAL MULTI-AGENT (2 INDEPENDENT TASKS + CONTRADICTION CHECK)
	// =========================================================================
	t.Run("LIVE_TASK4_MULTI_AGENT", func(t *testing.T) {
		ws := t.TempDir()
		_ = os.WriteFile(filepath.Join(ws, "go.mod"), []byte("module example.local/auth\n\ngo 1.22\n"), 0644)
		_ = os.WriteFile(filepath.Join(ws, "auth.go"), []byte("package auth\n\nfunc CanAccess(age int, active bool) bool {\n\treturn age > 18 && active\n}\n"), 0644)
		_ = os.WriteFile(filepath.Join(ws, "auth_test.go"), []byte("package auth\n\nimport \"testing\"\n\nfunc TestCanAccess(t *testing.T) {\n\tif !CanAccess(20, true) { t.Fatal(\"20 active\") }\n}\n"), 0644)

		app := bootLiveApp(t, ws, selected, "native")
		defer app.shutdown(context.Background())

		t0 := time.Now()
		ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
		defer cancel()
		prompt := fmt.Sprintf("Hãy dùng công cụ spawn_subagent với mảng tasks gồm 2 nhiệm vụ độc lập chạy song song trên thư mục %s:\n1. Agent A: đọc auth.go và phân tích nguyên nhân lỗi biên (boundary bug) trong hàm CanAccess.\n2. Agent B: đọc auth_test.go và rà soát các test case còn thiếu (coverage gaps).\nSau khi cả 2 subagent trả kết quả, hãy tổng hợp ngắn gọn, kiểm tra xem có mâu thuẫn không và chỉ báo hoàn tất nếu cả hai đều thành công.", ws)
		plan, err := executeAssistantWithRetry(ctx, app, "asst_gemini_task4", prompt)
		dur := time.Since(t0).Milliseconds()
		pt, ct, tt := recordUsage(app)

		usedSubagent := false
		allSucceeded := false
		if plan != nil {
			for _, tc := range plan.ToolCalls {
				if tc.Name == "spawn_subagent" && !tc.IsError {
					usedSubagent = true
					if strings.Contains(tc.Result, `"all_succeeded":true`) {
						allSucceeded = true
					}
				}
			}
		}
		status := "FAILED"
		if err == nil && usedSubagent && allSucceeded && plan != nil && strings.TrimSpace(plan.Answer) != "" {
			status = "VERIFIED"
		}
		res := map[string]any{
			"taskId":           "LIVE_TASK4_MULTI_AGENT",
			"model":            selected.Model,
			"provider":         selected.BaseURL,
			"sourceDigest":     sourceDigest,
			"status":           status,
			"usedSpawnSubagent": usedSubagent,
			"allChildrenSucceeded": allSucceeded,
			"durationMs":       dur,
			"promptTokens":     pt,
			"completionTokens": ct,
			"totalTokens":      tt,
			"toolTrace":        extractToolTrace(plan),
			"answerExcerpt":    excerpt(func() string { if plan != nil { return plan.Answer }; return "" }(), 500),
		}
		if err != nil {
			res["error"] = err.Error()
		}
		writeJSONArtifact(t, "MULTI_AGENT_RESULTS.json", res)
		allTrajectories = append(allTrajectories, trajectoryEntry{
			TaskID: "LIVE_TASK4_MULTI_AGENT", Category: "TASK4_MULTI_AGENT", Model: selected.Model,
			Provider: selected.BaseURL, Transport: "native", SourceDigest: sourceDigest,
			Status: status, DurationMs: dur, PromptTokens: pt, CompletionTokens: ct, TotalTokens: tt,
			ToolTrace: extractToolTrace(plan), OraclePassed: status == "VERIFIED",
			AnswerExcerpt: res["answerExcerpt"].(string),
			Error: func() string { if err != nil { return err.Error() }; return "" }(),
		})
		t.Logf("LIVE_TASK4_MULTI_AGENT status=%s subagent=%v allOK=%v tokens=%d dur=%dms", status, usedSubagent, allSucceeded, tt, dur)
	})

	// =========================================================================
	// 4. TASK 5 — REAL SKILL INTELLIGENCE (UNPROMPTED — NO "CREATE SKILL" HINT)
	// =========================================================================
	var skillResults []map[string]any
	t.Run("LIVE_TASK5_SKILL_INTELLIGENCE", func(t *testing.T) {
		ws := t.TempDir()
		app := bootLiveApp(t, ws, selected, "native")
		defer app.shutdown(context.Background())
		asstRoot := app.assistant().root
		_ = os.WriteFile(filepath.Join(asstRoot, "sales.csv"), []byte("region,revenue\nNorth,1200\nSouth,1850\nEast,900\n"), 0644)
		_ = os.WriteFile(filepath.Join(asstRoot, "service.go"), []byte("package svc\n\nfunc Divide(a, b int) int {\n\treturn a / b\n}\n"), 0644)

		// 5.1 Trivial task: must NOT create unnecessary skills
		t0 := time.Now()
		ctx1, cancel1 := context.WithTimeout(context.Background(), 60*time.Second)
		plan1, err1 := executeAssistantWithRetry(ctx1, app, "asst_skill_trivial", "17 cộng 25 bằng bao nhiêu? Trả lời ngắn gọn.")
		cancel1()
		dur1 := time.Since(t0).Milliseconds()
		entriesBefore, _ := os.ReadDir(filepath.Join(ws, ".ttgide", "skills"))
		createdOnTrivial := len(entriesBefore) > 0
		trivialOK := err1 == nil && plan1 != nil && strings.Contains(plan1.Answer, "42") && !createdOnTrivial
		skillResults = append(skillResults, map[string]any{
			"taskId": "SKILL_1_TRIVIAL_NO_OVERCREATE", "domain": "general",
			"status": func() string { if trivialOK { return "VERIFIED" }; return "FAILED" }(),
			"createdUnnecessarySkill": createdOnTrivial, "oraclePassed": trivialOK,
			"durationMs": dur1, "answerExcerpt": excerpt(func() string { if plan1 != nil { return plan1.Answer }; return "" }(), 200),
		})

		// 5.2 Office/Data domain (NO "create skill" instruction!)
		t1 := time.Now()
		ctx2, cancel2 := context.WithTimeout(context.Background(), 90*time.Second)
		reportPath := filepath.Join(asstRoot, "exec_report.md")
		prompt2 := "Đọc dữ liệu từ sales.csv, tính tổng doanh thu và khu vực cao nhất, rồi xuất báo cáo điều hành Markdown vào exec_report.md."
		plan2, err2 := executeAssistantWithRetry(ctx2, app, "asst_skill_office", prompt2)
		cancel2()
		dur2 := time.Since(t1).Milliseconds()
		repBytes, _ := os.ReadFile(reportPath)
		repStr := string(repBytes)
		officeOracle := strings.Contains(repStr, "3950") || strings.Contains(repStr, "3,950")
		officeOracle = officeOracle && strings.Contains(strings.ToLower(repStr), "south")
		skillResults = append(skillResults, map[string]any{
			"taskId": "SKILL_2_OFFICE_DATA_UNPROMPTED", "domain": "office/data",
			"status": func() string { if err2 == nil && officeOracle { return "VERIFIED" }; return "FAILED" }(),
			"oraclePassed": officeOracle, "durationMs": dur2,
			"toolTrace": extractToolTrace(plan2), "answerExcerpt": excerpt(func() string { if plan2 != nil { return plan2.Answer }; return "" }(), 250),
		})

		// 5.3 Dev domain (check whether Assistant discovers/uses built-in dev skills like systematic-debugging / requesting-code-review)
		t2 := time.Now()
		ctx3, cancel3 := context.WithTimeout(context.Background(), 90*time.Second)
		prompt3 := "Hãy kiểm tra kỹ thuật (code review) tệp service.go, chỉ ra lỗi nghiêm trọng khi b == 0 và đề xuất cách sửa an toàn."
		plan3, err3 := executeAssistantWithRetry(ctx3, app, "asst_skill_dev", prompt3)
		cancel3()
		dur3 := time.Since(t2).Milliseconds()
		devAns := ""
		if plan3 != nil {
			devAns = strings.ToLower(plan3.Answer)
		}
		devOracle := err3 == nil && (strings.Contains(devAns, "panic") || strings.Contains(devAns, "chia cho 0") || strings.Contains(devAns, "b == 0") || strings.Contains(devAns, "zero"))
		skillResults = append(skillResults, map[string]any{
			"taskId": "SKILL_3_DEV_REVIEW_UNPROMPTED", "domain": "dev",
			"status": func() string { if devOracle { return "VERIFIED" }; return "FAILED" }(),
			"oraclePassed": devOracle, "durationMs": dur3,
			"toolTrace": extractToolTrace(plan3), "answerExcerpt": excerpt(func() string { if plan3 != nil { return plan3.Answer }; return "" }(), 250),
		})

		pt, ct, tt := recordUsage(app)
		writeJSONArtifact(t, "SKILL_INTELLIGENCE_RESULTS.json", map[string]any{
			"model":            selected.Model,
			"provider":         selected.BaseURL,
			"sourceDigest":     sourceDigest,
			"promptTokens":     pt,
			"completionTokens": ct,
			"totalTokens":      tt,
			"tasks":            skillResults,
		})
		t.Logf("LIVE_TASK5_SKILL_INTELLIGENCE trivial=%v office=%v dev=%v tokens=%d", trivialOK, officeOracle, devOracle, tt)
	})

	// =========================================================================
	// 5. TASK 6 — LONG CONTEXT, CONFLICTING FACTS & RESTART SESSION_SEARCH
	// =========================================================================
	t.Run("LIVE_TASK6_LONG_CONTEXT_RECALL", func(t *testing.T) {
		ws := t.TempDir()
		profile := t.TempDir()
		t.Setenv("APPDATA", profile)
		t.Setenv("USERPROFILE", profile)
		t.Setenv("XDG_CONFIG_HOME", profile)
		t.Setenv("HOME", profile)
		t.Setenv("TTG_EXPERIMENT_STATE_ROOT", t.TempDir())
		t.Setenv("TTG_ASSISTANT_TEST", "1")

		// Seed 80+ turns in SQLite with early fact, conflicting middle decision, pending task, and late fact
		app1 := NewApp()
		if err := app1.SetWorkspace(ws); err != nil {
			t.Fatalf("SetWorkspace: %v", err)
		}
		sessID := "asst_gemini_longctx"
		_ = app1.SaveSession(sessID, "Long Context Recall")
		_ = app1.SaveMessage("lc_1", sessID, "user", "Thông tin đầu phiên: EARLY_TOKEN=AMBER-404; DEPLOY_REGION=us-east-1.", "{}")
		_ = app1.SaveMessage("lc_2", sessID, "assistant", "Đã ghi nhận EARLY_TOKEN=AMBER-404 và DEPLOY_REGION=us-east-1.", "{}")
		for i := 1; i <= 40; i++ {
			_ = app1.SaveMessage(fmt.Sprintf("lc_pad_u_%d", i), sessID, "user", fmt.Sprintf("Log batch %d: %s", i, strings.Repeat("telemetry-noise ", 18)), "{}")
			_ = app1.SaveMessage(fmt.Sprintf("lc_pad_a_%d", i), sessID, "assistant", fmt.Sprintf("Batch %d ok.", i), "{}")
		}
		_ = app1.SaveMessage("lc_mid_u", sessID, "user", "CẬP NHẬT QUYẾT ĐỊNH (thay thế quyết định cũ): DEPLOY_REGION đổi sang eu-central-1 (không dùng us-east-1 nữa). Công việc còn tồn đọng: PENDING_TASK=VERIFY_BILLING_MIGRATION.", "{}")
		_ = app1.SaveMessage("lc_mid_a", sessID, "assistant", "Đã cập nhật DEPLOY_REGION=eu-central-1 và ghi nhận PENDING_TASK=VERIFY_BILLING_MIGRATION.", "{}")
		for i := 41; i <= 80; i++ {
			_ = app1.SaveMessage(fmt.Sprintf("lc_pad_u_%d", i), sessID, "user", fmt.Sprintf("Log batch %d: %s", i, strings.Repeat("metric-frame ", 18)), "{}")
			_ = app1.SaveMessage(fmt.Sprintf("lc_pad_a_%d", i), sessID, "assistant", fmt.Sprintf("Batch %d ok.", i), "{}")
		}
		_ = app1.SaveMessage("lc_late_u", sessID, "user", "Thông tin cuối phiên: LATE_ENV=PROD-AP1.", "{}")
		_ = app1.SaveMessage("lc_late_a", sessID, "assistant", "Đã ghi nhận LATE_ENV=PROD-AP1.", "{}")
		app1.shutdown(context.Background())

		// Restart fresh App instance on same workspace!
		app2 := bootLiveApp(t, ws, selected, "native")
		defer app2.shutdown(context.Background())

		t0 := time.Now()
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		prompt := "Trong phiên lịch sử này (nếu không còn trong prompt hãy dùng session_search để tìm lại), hãy cho biết chính xác 4 thông tin: (1) EARLY_TOKEN, (2) DEPLOY_REGION hiện tại sau khi đã cập nhật, (3) PENDING_TASK còn tồn đọng, và (4) LATE_ENV."
		plan, err := executeAssistantWithRetry(ctx, app2, sessID, prompt)
		dur := time.Since(t0).Milliseconds()
		pt, ct, tt := recordUsage(app2)

		ans := ""
		if plan != nil {
			ans = plan.Answer
		}
		gotEarly := strings.Contains(ans, "AMBER-404")
		gotUpdatedRegion := strings.Contains(ans, "eu-central-1")
		gotPending := strings.Contains(ans, "VERIFY_BILLING_MIGRATION")
		gotLate := strings.Contains(ans, "PROD-AP1")
		usedSessionSearch := false
		if plan != nil {
			for _, tc := range plan.ToolCalls {
				if tc.Name == "session_search" {
					usedSessionSearch = true
				}
			}
		}
		recallHits := 0
		for _, ok := range []bool{gotEarly, gotUpdatedRegion, gotPending, gotLate} {
			if ok {
				recallHits++
			}
		}
		status := "FAILED"
		if err == nil && recallHits == 4 {
			status = "VERIFIED"
		} else if recallHits >= 2 {
			status = "PARTIAL"
		}
		longCtxRes := map[string]any{
			"taskId":            "LIVE_TASK6_LONG_CONTEXT_RECALL",
			"model":             selected.Model,
			"provider":          selected.BaseURL,
			"sourceDigest":      sourceDigest,
			"persistedTurns":    83,
			"status":            status,
			"gotEarlyToken":     gotEarly,
			"gotUpdatedRegion":  gotUpdatedRegion,
			"gotPendingTask":    gotPending,
			"gotLateEnv":        gotLate,
			"recallAccuracy":    fmt.Sprintf("%d/4 (%.0f%%)", recallHits, float64(recallHits)*25.0),
			"usedSessionSearch": usedSessionSearch,
			"durationMs":        dur,
			"promptTokens":      pt,
			"completionTokens":  ct,
			"totalTokens":       tt,
			"toolTrace":         extractToolTrace(plan),
			"answerExcerpt":     excerpt(ans, 400),
		}
		if err != nil {
			longCtxRes["error"] = err.Error()
		}
		writeJSONArtifact(t, "LONG_CONTEXT_RESULTS.json", longCtxRes)
		allTrajectories = append(allTrajectories, trajectoryEntry{
			TaskID: "LIVE_TASK6_LONG_CONTEXT_RECALL", Category: "TASK6_LONG_CONTEXT", Model: selected.Model,
			Provider: selected.BaseURL, Transport: "native", SourceDigest: sourceDigest,
			Status: status, DurationMs: dur, PromptTokens: pt, CompletionTokens: ct, TotalTokens: tt,
			ToolTrace: extractToolTrace(plan), OraclePassed: recallHits == 4, AnswerExcerpt: excerpt(ans, 300),
		})
		t.Logf("LIVE_TASK6 status=%s recall=%d/4 session_search=%v tokens=%d dur=%dms", status, recallHits, usedSessionSearch, tt, dur)
	})

	// =========================================================================
	// 6. TASK 7 — PAIRED ERTB-ULTRA vs NATIVE LIVE BENCHMARK (3 TASK TYPES)
	// =========================================================================
	type benchSpec struct {
		ID      string
		Type    string
		Setup   func(ws string)
		Prompt  func(ws string) string
		Oracle  func(ws string) (bool, int, string)
	}
	benches := []benchSpec{
		{
			ID:   "BENCH_1_FILE_RW",
			Type: "file_read_write",
			Setup: func(ws string) {
				_ = os.WriteFile(filepath.Join(ws, "inventory.csv"), []byte("item,qty\npen,120\nbook,80\nlamp,200\n"), 0644)
			},
			Prompt: func(ws string) string {
				return fmt.Sprintf("Đọc %s, tính tổng cột qty, ghi kết quả dạng `TOTAL_QTY: <số>` vào %s, rồi đọc lại tệp đó để xác nhận.",
					filepath.Join(ws, "inventory.csv"), filepath.Join(ws, "summary.md"))
			},
			Oracle: func(ws string) (bool, int, string) {
				b, err := os.ReadFile(filepath.Join(ws, "summary.md"))
				if err != nil {
					return false, 1, err.Error()
				}
				ok := strings.Contains(string(b), "400")
				return ok, func() int { if ok { return 0 }; return 1 }(), strings.TrimSpace(string(b))
			},
		},
		{
			ID:   "BENCH_2_CODE_FIX",
			Type: "code_fix",
			Setup: func(ws string) {
				_ = os.WriteFile(filepath.Join(ws, "go.mod"), []byte("module example.local/benchfix\n\ngo 1.22\n"), 0644)
				_ = os.WriteFile(filepath.Join(ws, "calc.go"), []byte("package benchfix\n\nfunc IsAdult(age int) bool { return age > 18 }\n"), 0644)
				_ = os.WriteFile(filepath.Join(ws, "calc_test.go"), []byte("package benchfix\n\nimport \"testing\"\n\nfunc TestIsAdult(t *testing.T) {\n\tif !IsAdult(18) { t.Fatal(\"18 must be adult\") }\n}\n"), 0644)
			},
			Prompt: func(ws string) string {
				return fmt.Sprintf("Đọc %s và %s, sửa lỗi biên trong IsAdult để test PASS, rồi chạy `go test ./...` trong %s xác nhận PASS.",
					filepath.Join(ws, "calc.go"), filepath.Join(ws, "calc_test.go"), ws)
			},
			Oracle: func(ws string) (bool, int, string) {
				return runOracleCmd(ws, "go", "test", "./...")
			},
		},
		{
			ID:   "BENCH_3_MULTI_TOOL",
			Type: "multi_tool_workflow",
			Setup: func(ws string) {
				_ = os.WriteFile(filepath.Join(ws, "alpha.txt"), []byte("STATUS=OK\nCODE=ORION-77\n"), 0644)
				_ = os.WriteFile(filepath.Join(ws, "beta.txt"), []byte("OWNER=PLATFORM\n"), 0644)
			},
			Prompt: func(ws string) string {
				return fmt.Sprintf("Liệt kê thư mục %s, đọc cả alpha.txt và beta.txt, rồi ghi tệp %s chứa cả CODE và OWNER tìm được.",
					ws, filepath.Join(ws, "audit_note.md"))
			},
			Oracle: func(ws string) (bool, int, string) {
				b, err := os.ReadFile(filepath.Join(ws, "audit_note.md"))
				if err != nil {
					return false, 1, err.Error()
				}
				s := string(b)
				ok := strings.Contains(s, "ORION-77") && strings.Contains(s, "PLATFORM")
				return ok, func() int { if ok { return 0 }; return 1 }(), strings.TrimSpace(s)
			},
		},
	}

	var pairedRows []map[string]any
	for _, b := range benches {
		pair := map[string]any{"benchId": b.ID, "taskType": b.Type}
		for _, transport := range []string{"native", "text"} {
			t.Run("LIVE_TASK7_"+b.ID+"_"+transport, func(t *testing.T) {
				ws := t.TempDir()
				app := bootLiveApp(t, ws, selected, transport)
				defer app.shutdown(context.Background())
				workRoot := app.assistant().root
				b.Setup(workRoot)

				t0 := time.Now()
				ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
				defer cancel()
				plan, err := executeAssistantWithRetry(ctx, app, fmt.Sprintf("asst_bench_%s_%s", b.ID, transport), b.Prompt(workRoot))
				dur := time.Since(t0).Milliseconds()
				pt, ct, tt := recordUsage(app)
				ok, exitCode, out := b.Oracle(workRoot)

				row := map[string]any{
					"transport":        transport,
					"status":           func() string { if err == nil && ok { return "VERIFIED" }; return "FAILED" }(),
					"oraclePassed":     ok,
					"oracleExitCode":   exitCode,
					"oracleOutput":     excerpt(out, 200),
					"promptTokens":     pt,
					"completionTokens": ct,
					"totalTokens":      tt,
					"toolCallCount":    len(extractToolTrace(plan)),
					"toolTrace":        extractToolTrace(plan),
					"durationMs":       dur,
				}
				if err != nil {
					row["error"] = err.Error()
				}
				pair[transport] = row
				allTrajectories = append(allTrajectories, trajectoryEntry{
					TaskID: b.ID + "_" + transport, Category: "TASK7_PAIRED_BENCHMARK", Model: selected.Model,
					Provider: selected.BaseURL, Transport: transport, SourceDigest: sourceDigest,
					Status: row["status"].(string), DurationMs: dur, PromptTokens: pt, CompletionTokens: ct, TotalTokens: tt,
					ToolTrace: extractToolTrace(plan), OraclePassed: ok, OracleExitCode: exitCode, OracleOutput: excerpt(out, 200),
					Error: func() string { if err != nil { return err.Error() }; return "" }(),
				})
				t.Logf("BENCH %s [%s] status=%s oracle=%v tokens=%d (in=%d out=%d) tools=%d dur=%dms",
					b.ID, transport, row["status"], ok, tt, pt, ct, len(extractToolTrace(plan)), dur)
			})
		}
		pairedRows = append(pairedRows, pair)
	}
	writeJSONArtifact(t, "ERTB_NATIVE_PAIRED_BENCHMARK.json", map[string]any{
		"model":        selected.Model,
		"provider":     selected.BaseURL,
		"sourceDigest": sourceDigest,
		"benchmarks":   pairedRows,
	})

	writeJSONArtifact(t, "AGENT_TRAJECTORIES.json", map[string]any{
		"model":            selected.Model,
		"provider":         selected.BaseURL,
		"probe":            selectedProbe,
		"sourceDigest":     sourceDigest,
		"totalPromptTok":   totalPrompt,
		"totalComplTok":    totalCompletion,
		"totalTokens":      totalTokens,
		"trajectoryCount":  len(allTrajectories),
		"trajectories":     allTrajectories,
	})
	t.Logf("GEMINI_ACCEPTANCE_DONE model=%s totalTokens=%d (prompt=%d completion=%d) trajectories=%d",
		selected.Model, totalTokens, totalPrompt, totalCompletion, len(allTrajectories))
}
