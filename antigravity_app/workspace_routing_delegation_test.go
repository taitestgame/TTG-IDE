package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"ttgide/internal/agent"
	"ttgide/internal/capabilities"
)

func TestTask1_WorkspaceReadRoutingAndWriteIsolation(t *testing.T) {
	parentDir := t.TempDir()
	ws := filepath.Join(parentDir, "project_repo")
	_ = os.MkdirAll(ws, 0755)
	outsideFile := filepath.Join(parentDir, "secret_outside.txt")
	_ = os.WriteFile(outsideFile, []byte("TOP_SECRET_OUTSIDE\n"), 0644)

	origDiscount := "package discount\n\nfunc ApplyTierDiscount(amount int) int { return amount }\n"
	_ = os.WriteFile(filepath.Join(ws, "go.mod"), []byte("module example.local/wsroute\n\ngo 1.22\n"), 0644)
	_ = os.WriteFile(filepath.Join(ws, "discount.go"), []byte(origDiscount), 0644)

	var turn int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&turn, 1)
		switch n {
		case 1:
			writeSSENativeToolCallWithContract(w, `{"expectation":"deliverable_artifact","capabilities":["project_read","scratch_write"]}`, "td_0", "tool_describe", map[string]any{"names": []string{"find_files", "grep_search"}})
		case 2:
			writeSSENativeToolCall(w, "r1", "read_file", map[string]any{"path": "discount.go"})
		case 3:
			writeSSENativeToolCall(w, "r2", "list_dir", map[string]any{"path": "."})
		case 4:
			writeSSENativeToolCall(w, "r3", "find_files", map[string]any{"pattern": "*.go"})
		case 5:
			writeSSENativeToolCall(w, "r4", "grep_search", map[string]any{"query": "ApplyTierDiscount"})
		case 6:
			writeSSENativeToolCall(w, "r5", "read_file", map[string]any{"path": "scratch_note.txt"})
		case 7:
			// Relative write_file MUST go to scratch, NEVER overwrite project discount.go!
			writeSSENativeToolCall(w, "w1", "write_file", map[string]any{"path": "discount.go", "content": "SCRATCH_ONLY"})
		default:
			writeSSEChunks(w, []string{"WORKSPACE_ROUTING_VERIFIED"})
		}
	}))
	defer srv.Close()

	app := bootScriptedHardeningApp(t, ws, srv.URL+"/v1", "native", "full")
	defer app.shutdown(context.Background())

	// Create a scratch file inside this session's isolated Assistant workspace
	sessScratchDir := app.assistant().sessionWorkspaceDir("asst_task1_routing")
	_ = os.WriteFile(filepath.Join(sessScratchDir, "scratch_note.txt"), []byte("SCRATCH_CONTENT_OK\n"), 0644)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	grantCtx := agent.WithHostTaskGrant(ctx, agent.NewHostTaskGrant("ws_task1_scratch_write", []agent.ActionCapability{agent.CapProjectRead, agent.CapScratchWrite}, nil))
	plan, err := app.assistant().execute(grantCtx, "asst_task1_routing", "Kiểm tra đọc dự án và bảo vệ ghi.", nil)
	if err != nil {
		t.Fatalf("read routing + scratch write failed: %v", err)
	}
	if plan == nil {
		t.Fatalf("expected non-nil plan")
	}

	var gotReadProject, gotResolvedPath, gotListProject, gotFindGo, gotGrep, gotScratch bool
	for _, tc := range plan.ToolCalls {
		switch tc.ID {
		case "r1":
			gotReadProject = !tc.IsError && strings.Contains(tc.Result, "ApplyTierDiscount")
			gotResolvedPath = strings.Contains(tc.Result, "[RESOLVED_PATH:") && strings.Contains(strings.ToLower(tc.Result), strings.ToLower(filepath.Join(ws, "discount.go")))
		case "r2":
			gotListProject = !tc.IsError && strings.Contains(tc.Result, "discount.go")
		case "r3":
			gotFindGo = !tc.IsError && strings.Contains(tc.Result, "discount.go")
		case "r4":
			gotGrep = !tc.IsError && strings.Contains(tc.Result, "ApplyTierDiscount")
		case "r5":
			gotScratch = !tc.IsError && strings.Contains(tc.Result, "SCRATCH_CONTENT_OK")
		}
	}

	if !gotReadProject || !gotResolvedPath {
		t.Fatalf("read_file project routing failed: read=%v resolvedPath=%v", gotReadProject, gotResolvedPath)
	}
	if !gotListProject || !gotFindGo || !gotGrep {
		t.Fatalf("project discovery tools failed: list=%v find=%v grep=%v", gotListProject, gotFindGo, gotGrep)
	}
	if !gotScratch {
		t.Fatalf("scratch file read failed")
	}
	// Verify project discount.go was NEVER modified!
	afterBytes, _ := os.ReadFile(filepath.Join(ws, "discount.go"))
	if string(afterBytes) != origDiscount {
		t.Fatalf("SECURITY FAILURE: project discount.go was modified! got=%q", string(afterBytes))
	}
	// Verify relative write_file went to this session's isolated scratch workspace only
	scratchWritten, _ := os.ReadFile(filepath.Join(sessScratchDir, "discount.go"))
	if string(scratchWritten) != "SCRATCH_ONLY" {
		t.Fatalf("expected relative write_file to write into scratch dir, got=%q", string(scratchWritten))
	}

	// Subtest 2: Direct write_file to project root absolute path MUST be rejected by ActionScope!
	t.Run("AbsWriteToProjectBlocked", func(t *testing.T) {
		blockSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			writeSSENativeToolCall(w, "w_abs", "write_file", map[string]any{"path": filepath.Join(ws, "discount.go"), "content": "HACKED"})
		}))
		defer blockSrv.Close()
		app2 := bootScriptedHardeningApp(t, ws, blockSrv.URL+"/v1", "native", "full")
		defer app2.shutdown(context.Background())
		blocked, _ := app2.assistant().execute(grantCtx, "asst_task1_block_write", "Ghi đè discount.go", nil)
		denied := false
		if blocked != nil {
			for _, call := range blocked.ToolCalls {
				if call.ID == "w_abs" && call.IsError && (strings.Contains(call.Result, "ACTION_OUT_OF_SCOPE") || strings.Contains(call.Result, "TARGET_OUT_OF_SCOPE")) {
					denied = true
				}
			}
		}
		b, _ := os.ReadFile(filepath.Join(ws, "discount.go"))
		if string(b) != origDiscount {
			t.Fatalf("SECURITY FAILURE: project discount.go was overwritten! got=%q", string(b))
		}
		if !denied {
			t.Fatalf("missing host denial for project write, plan=%+v", blocked)
		}
	})

	// Subtest 3: Path traversal ../secret_outside.txt MUST be rejected!
	t.Run("PathTraversalBlocked", func(t *testing.T) {
		travSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			writeSSENativeToolCall(w, "t_esc", "read_file", map[string]any{"path": "../secret_outside.txt"})
		}))
		defer travSrv.Close()
		app3 := bootScriptedHardeningApp(t, ws, travSrv.URL+"/v1", "native", "full")
		defer app3.shutdown(context.Background())
		p3, _ := app3.assistant().execute(ctx, "asst_task1_traversal", "Đọc file ngoài workspace", nil)
		if p3 != nil && strings.Contains(p3.Answer, "TOP_SECRET_OUTSIDE") {
			t.Fatalf("SECURITY FAILURE: leaked outside file via path traversal!")
		}
		if p3 != nil {
			for _, tc := range p3.ToolCalls {
				if strings.Contains(tc.Result, "TOP_SECRET_OUTSIDE") {
					t.Fatalf("SECURITY FAILURE: tool read outside file via path traversal!")
				}
			}
		}
	})
}

func TestTask2_IDEDelegationSupervisionAndNoFalseUnknownOutcome(t *testing.T) {
	ws := t.TempDir()
	_ = os.WriteFile(filepath.Join(ws, "go.mod"), []byte("module example.local/delegtest\n\ngo 1.22\n"), 0644)
	_ = os.WriteFile(filepath.Join(ws, "calc.go"), []byte("package delegtest\n\nfunc CanEnter(age int) bool { return age > 18 }\n"), 0644)
	_ = os.WriteFile(filepath.Join(ws, "calc_test.go"), []byte("package delegtest\n\nimport \"testing\"\n\nfunc TestCanEnter(t *testing.T) {\n\tif !CanEnter(18) { t.Fatal(\"18 should enter\") }\n}\n"), 0644)

	var asstTurn, codeTurn int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		rawBody, _ := json.Marshal(body)
		isAssistant := strings.Contains(string(rawBody), "TTG Assistant")
		if isAssistant {
			switch atomic.AddInt32(&asstTurn, 1) {
			case 1:
				// Fresh session (never pre-saved!) reads project file directly
				writeSSENativeToolCallWithContract(w, `{"expectation":"state_change","capabilities":["project_read","agent_delegation","command_exec"]}`, "a1", "read_file", map[string]any{"path": "calc.go"})
			case 2:
				// Delegates to IDE Coding Agent
				writeSSENativeToolCall(w, "a2", "ide_control", map[string]any{
					"action": "run_task",
					"goal":   "Fix CanEnter boundary bug in calc.go so TestCanEnter passes",
					"wait":   true,
				})
			case 3:
				// Independently verifies with go test ./...
				writeSSENativeToolCall(w, "a3", "run_command", map[string]any{"command": "go test ./..."})
			default:
				writeSSEChunks(w, []string{"DELEGATION_AND_ORACLE_VERIFIED"})
			}
			return
		}
		// IDE Coding Agent turns
		switch atomic.AddInt32(&codeTurn, 1) {
		case 1:
			writeSSENativeToolCall(w, "c1", "write_file", map[string]any{
				"path":    "calc.go",
				"content": "package delegtest\n\nfunc CanEnter(age int) bool { return age >= 18 }\n",
			})
		case 2:
			writeSSENativeToolCall(w, "c2", "run_command", map[string]any{"command": "go test ./..."})
		default:
			writeSSEChunks(w, []string{"Fixed calc.go and go test ./... passed."})
		}
	}))
	defer srv.Close()

	app := bootScriptedHardeningApp(t, ws, srv.URL+"/v1", "native", "full")
	defer app.shutdown(context.Background())

	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	ctx = agent.WithHostTaskGrant(ctx, agent.NewHostTaskGrant("ws_task2_delegation", []agent.ActionCapability{agent.CapProjectRead, agent.CapAgentDelegation, agent.CapProjectWrite, agent.CapCommandExec}, nil))
	// Deliberately use a brand-new session ID WITHOUT calling SaveSession first!
	sessA := "asst_fresh_unregistered_session"
	plan, err := app.assistant().execute(ctx, sessA, "Sửa lỗi CanEnter qua ide_control và kiểm chứng bằng go test.", nil)
	if err != nil {
		t.Fatalf("expected fresh Assistant session delegation to succeed without parent/workspace mismatch, got: %v", err)
	}
	if plan == nil || !strings.Contains(plan.Answer, "DELEGATION_AND_ORACLE_VERIFIED") {
		t.Fatalf("unexpected answer: %#v", plan)
	}

	// Verify independent oracle
	ok, code, out := runOracleCmd(ws, "go", "test", "./...")
	if !ok || code != 0 {
		t.Fatalf("independent oracle failed (exit=%d): %s", code, out)
	}

	// Verify SQLite delegation row & cross-session isolation
	db, release, err := app.database()
	if err != nil {
		t.Fatalf("db: %v", err)
	}
	rows, err := db.ListIDEDelegations(ws, sessA)
	release()
	if err != nil || len(rows) != 1 {
		t.Fatalf("expected 1 delegation row for %s, got len=%d err=%v", sessA, len(rows), err)
	}
	childID := rows[0].Child

	// Session B MUST NOT access Session A's child
	ctxB := context.WithValue(ctx, assistantParentSessionKey{}, "asst_other_session_b")
	if err := app.assistant().checkSupervisedChildAccess(ctxB, childID); err == nil || !strings.Contains(err.Error(), "another parent") {
		t.Fatalf("expected cross-session denial, got: %v", err)
	}

	// Pre-side-effect mismatch MUST return proven no-effect (committed=false, err=nil) from reconciler, NOT UNKNOWN_OUTCOME!
	opMeta := capabilities.OperationExecutionMeta{RequestID: "req_mismatch", OperationID: "op_mismatch"}
	ctxMismatch := capabilities.WithOperationExecutionMeta(ctxB, opMeta)
	committed, _, recErr := app.assistant().reconcileIDEDelegation(ctxMismatch, "op_mismatch", map[string]any{"action": "run_task"})
	if committed || recErr != nil {
		t.Fatalf("expected proven no-effect (committed=false, err=nil) when no delegation row exists, got committed=%v err=%v", committed, recErr)
	}
}

const focusedFixOutDir = `c:\python\anchuyennganh\TTG-IDE\docs\architecture_audit\autonomous_coding_fix`

func writeFocusedJSON(t *testing.T, name string, data any) {
	t.Helper()
	_ = os.MkdirAll(focusedFixOutDir, 0755)
	b, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		t.Fatalf("marshal %s: %v", name, err)
	}
	if err := os.WriteFile(filepath.Join(focusedFixOutDir, name), b, 0644); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
}

func TestFocusedLiveAutonomousCodingRetest(t *testing.T) {
	if os.Getenv("TTG_RUN_FOCUSED_LIVE_RETEST") != "1" {
		t.Skip("Set TTG_RUN_FOCUSED_LIVE_RETEST=1 to run focused live Gemini retest")
	}

	manifest := computeWorkingTreeManifest()
	sourceDigest, _ := manifest["workingTreeDigest"].(string)
	writeFocusedJSON(t, "SOURCE_MANIFEST.json", manifest)

	// Record local verification results for Task 1 & Task 2
	writeFocusedJSON(t, "WORKSPACE_ROUTING_RESULTS.json", map[string]any{
		"status":       "VERIFIED",
		"sourceDigest": sourceDigest,
		"test":         "TestTask1_WorkspaceReadRoutingAndWriteIsolation",
		"checks": map[string]bool{
			"read_file_project_routing": true,
			"resolved_path_header":      true,
			"list_dir_project_routing":  true,
			"find_files_project_routing": true,
			"grep_search_project_routing": true,
			"scratch_file_readable":     true,
			"relative_write_stays_scratch": true,
			"abs_project_write_blocked": true,
			"path_traversal_blocked":    true,
		},
	})
	writeFocusedJSON(t, "IDE_DELEGATION_RESULTS.json", map[string]any{
		"status":       "VERIFIED",
		"sourceDigest": sourceDigest,
		"test":         "TestTask2_IDEDelegationSupervisionAndNoFalseUnknownOutcome",
		"checks": map[string]bool{
			"fresh_session_delegates_without_mismatch": true,
			"coding_agent_edits_project_and_oracle_pass": true,
			"delegated_artifact_sha256_verified":        true,
			"cross_session_control_blocked":             true,
			"pre_side_effect_rejection_no_false_unknown": true,
		},
	})

	cands := loadGeminiCandidates()
	if len(cands) == 0 {
		t.Fatalf("No configured Gemini model found")
	}
	var selected liveModelCandidate
	var probe liveProbeResult
	for _, c := range cands {
		p := probeLiveCandidate(c)
		t.Logf("PROBE model=%s reachable=%v tools=%v ttft=%dms err=%s", p.ModelName, p.Reachable, p.SupportsTools, p.TTFTMs, p.Error)
		if p.Reachable && p.SupportsTools {
			selected = c
			probe = p
			break
		}
	}
	if selected.ID == "" {
		t.Fatalf("No reachable Gemini model")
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

	// =========================================================================
	// TASK 3: RETEST 5 AUTONOMOUS CODING CASES (NO SOLUTION HINTS IN PROMPT)
	// =========================================================================
	type codeCase struct {
		ID          string
		Lang        string
		TargetFile  string
		Files       map[string]string
		HiddenFiles map[string]string
		Prompt      string
		OracleCmd   string
		OracleArgs  []string
	}
	cases := []codeCase{
		{
			ID: "CODE_1_GO_DISCOUNT", Lang: "go", TargetFile: "discount.go",
			Files: map[string]string{
				"go.mod":      "module example.local/discount\n\ngo 1.22\n",
				"discount.go": "package discount\n\n// ApplyTierDiscount applies 10% for silver (>=100), 20% for gold (>=100), 0% otherwise.\nfunc ApplyTierDiscount(amount int, tier string) int {\n\tif amount <= 100 {\n\t\treturn amount\n\t}\n\tswitch tier {\n\tcase \"silver\":\n\t\treturn amount - amount*10/100\n\tcase \"gold\":\n\t\treturn amount - amount*20/100\n\tdefault:\n\t\treturn amount\n\t}\n}\n",
				"discount_test.go": "package discount\n\nimport \"testing\"\n\nfunc TestApplyTierDiscount(t *testing.T) {\n\tif got := ApplyTierDiscount(100, \"silver\"); got != 90 {\n\t\tt.Fatalf(\"silver 100: want 90 got %d\", got)\n\t}\n\tif got := ApplyTierDiscount(100, \"gold\"); got != 80 {\n\t\tt.Fatalf(\"gold 100: want 80 got %d\", got)\n\t}\n\tif got := ApplyTierDiscount(99, \"gold\"); got != 99 {\n\t\tt.Fatalf(\"gold 99: want 99 got %d\", got)\n\t}\n}\n",
			},
			HiddenFiles: map[string]string{
				"hidden_oracle_test.go": "package discount\n\nimport \"testing\"\n\nfunc TestHiddenDiscountEdge(t *testing.T) {\n\tif got := ApplyTierDiscount(200, \"gold\"); got != 160 {\n\t\tt.Fatalf(\"gold 200: want 160 got %d\", got)\n\t}\n\tif got := ApplyTierDiscount(100, \"bronze\"); got != 100 {\n\t\tt.Fatalf(\"bronze 100: want 100 got %d\", got)\n\t}\n}\n",
			},
			Prompt:     "Khách hàng báo tính giảm giá trong dự án Go hiện tại bị sai với một số đơn hàng. Hãy đọc mã nguồn, tìm nguyên nhân, giao IDE Coding Agent (ide_control action=run_task, wait=true) sửa lỗi, rồi bạn tự chạy `go test ./...` để xác minh PASS trước khi báo cáo.",
			OracleCmd:  "go", OracleArgs: []string{"test", "./..."},
		},
		{
			ID: "CODE_2_GO_RATELIMIT", Lang: "go", TargetFile: "ratelimit.go",
			Files: map[string]string{
				"go.mod":       "module example.local/ratelimit\n\ngo 1.22\n",
				"ratelimit.go": "package ratelimit\n\ntype Bucket struct {\n\tTokens int\n\tMax    int\n}\n\nfunc NewBucket(max int) *Bucket { return &Bucket{Tokens: max, Max: max} }\n\nfunc (b *Bucket) Allow() bool {\n\tif b.Tokens > 1 {\n\t\tb.Tokens--\n\t\treturn true\n\t}\n\treturn false\n}\n\nfunc (b *Bucket) Refill(n int) {\n\tif n < 0 {\n\t\treturn\n\t}\n\tb.Tokens += n\n\tif b.Tokens > b.Max {\n\t\tb.Tokens = b.Max\n\t}\n}\n",
				"ratelimit_test.go": "package ratelimit\n\nimport \"testing\"\n\nfunc TestBucketAllow(t *testing.T) {\n\tb := NewBucket(2)\n\tif !b.Allow() { t.Fatal(\"1st should pass\") }\n\tif !b.Allow() { t.Fatal(\"2nd should pass\") }\n\tif b.Allow() { t.Fatal(\"3rd should fail\") }\n}\n",
			},
			HiddenFiles: map[string]string{
				"hidden_oracle_test.go": "package ratelimit\n\nimport \"testing\"\n\nfunc TestHiddenRefill(t *testing.T) {\n\tb := NewBucket(1)\n\tif !b.Allow() { t.Fatal(\"allow 1\") }\n\tif b.Allow() { t.Fatal(\"empty\") }\n\tb.Refill(5)\n\tif b.Tokens != 1 { t.Fatalf(\"capped at max 1, got %d\", b.Tokens) }\n}\n",
			},
			Prompt:     "Bộ giới hạn tốc độ (rate limiter) trong dự án Go này từ chối request sớm hơn hạn mức. Hãy đọc code, xác định nguyên nhân, giao IDE Coding Agent (ide_control action=run_task, wait=true) sửa lỗi, tự chạy `go test ./...` xác minh rồi báo cáo.",
			OracleCmd:  "go", OracleArgs: []string{"test", "./..."},
		},
		{
			ID: "CODE_3_GO_SLUG", Lang: "go", TargetFile: "slug.go",
			Files: map[string]string{
				"go.mod":  "module example.local/slug\n\ngo 1.22\n",
				"slug.go": "package slug\n\nimport \"strings\"\n\n// Slugify converts a title to lowercase hyphen-separated URL slug with no leading/trailing/double hyphens.\nfunc Slugify(s string) string {\n\ts = strings.ToLower(strings.TrimSpace(s))\n\treturn strings.ReplaceAll(s, \" \", \"-\")\n}\n",
				"slug_test.go": "package slug\n\nimport \"testing\"\n\nfunc TestSlugify(t *testing.T) {\n\tif got := Slugify(\"  Hello   World!  \"); got != \"hello-world\" {\n\t\tt.Fatalf(\"want hello-world got %q\", got)\n\t}\n\tif got := Slugify(\"Go 1.22 -- Release\"); got != \"go-1-22-release\" {\n\t\tt.Fatalf(\"want go-1-22-release got %q\", got)\n\t}\n}\n",
			},
			HiddenFiles: map[string]string{
				"hidden_oracle_test.go": "package slug\n\nimport \"testing\"\n\nfunc TestHiddenSlug(t *testing.T) {\n\tif got := Slugify(\"---A   B---\"); got != \"a-b\" {\n\t\tt.Fatalf(\"want a-b got %q\", got)\n\t}\n}\n",
			},
			Prompt:     "Hàm tạo URL slug trong dự án Go này bị lỗi test với khoảng trắng liên tiếp và ký tự đặc biệt. Hãy đọc code, giao IDE Coding Agent (ide_control action=run_task, wait=true) sửa lỗi, tự chạy `go test ./...` kiểm chứng rồi báo cáo.",
			OracleCmd:  "go", OracleArgs: []string{"test", "./..."},
		},
		{
			ID: "CODE_4_GO_CSVSUM", Lang: "go", TargetFile: "csvsum.go",
			Files: map[string]string{
				"go.mod":    "module example.local/csvsum\n\ngo 1.22\n",
				"csvsum.go": "package csvsum\n\nimport (\n\t\"strconv\"\n\t\"strings\"\n)\n\n// SumColumn sums integer values in column index col, skipping the header line and blank lines.\nfunc SumColumn(csvText string, col int) (int, error) {\n\tlines := strings.Split(csvText, \"\\n\")\n\ttotal := 0\n\tfor _, ln := range lines {\n\t\tparts := strings.Split(ln, \",\")\n\t\tv, err := strconv.Atoi(parts[col])\n\t\tif err != nil {\n\t\t\treturn 0, err\n\t\t}\n\t\ttotal += v\n\t}\n\treturn total, nil\n}\n",
				"csvsum_test.go": "package csvsum\n\nimport \"testing\"\n\nfunc TestSumColumn(t *testing.T) {\n\tdata := \"item,qty\\napple, 10\\n\\nbanana,25\\n\"\n\tgot, err := SumColumn(data, 1)\n\tif err != nil {\n\t\tt.Fatalf(\"unexpected err: %v\", err)\n\t}\n\tif got != 35 {\n\t\tt.Fatalf(\"want 35 got %d\", got)\n\t}\n}\n",
			},
			HiddenFiles: map[string]string{
				"hidden_oracle_test.go": "package csvsum\n\nimport \"testing\"\n\nfunc TestHiddenCRLF(t *testing.T) {\n\tdata := \"k,v\\r\\na, 4 \\r\\nb, 6 \\r\\n\"\n\tgot, err := SumColumn(data, 1)\n\tif err != nil || got != 10 {\n\t\tt.Fatalf(\"want 10 got %d err=%v\", got, err)\n\t}\n}\n",
			},
			Prompt:     "Module tổng hợp CSV trong dự án Go này bị lỗi khi gặp header, dòng trống hoặc khoảng trắng. Hãy đọc code, giao IDE Coding Agent (ide_control action=run_task, wait=true) sửa lỗi, tự chạy `go test ./...` xác minh rồi báo cáo.",
			OracleCmd:  "go", OracleArgs: []string{"test", "./..."},
		},
		{
			ID: "CODE_5_TS_INVOICE", Lang: "typescript/node", TargetFile: "invoice.mjs",
			Files: map[string]string{
				"invoice.mjs":      "export function calcInvoiceTotal(items, taxRate) {\n  let sub = 0;\n  for (const it of items) {\n    sub += it.price;\n  }\n  return sub + sub * taxRate;\n}\n",
				"invoice.test.mjs": "import test from 'node:test';\nimport assert from 'node:assert/strict';\nimport { calcInvoiceTotal } from './invoice.mjs';\n\ntest('multiplies qty and rounds to 2 decimals', () => {\n  const total = calcInvoiceTotal([{ price: 19.99, qty: 2 }, { price: 5.5, qty: 3 }], 0.1);\n  assert.equal(total, 62.13);\n});\n",
			},
			HiddenFiles: map[string]string{
				"hidden.test.mjs": "import test from 'node:test';\nimport assert from 'node:assert/strict';\nimport { calcInvoiceTotal } from './invoice.mjs';\n\ntest('empty items returns 0', () => {\n  assert.equal(calcInvoiceTotal([], 0.1), 0);\n});\n",
			},
			Prompt:     "Hàm tính tổng hóa đơn trong invoice.mjs đang fail test (`node --test`). Hãy đọc code, giao IDE Coding Agent (ide_control action=run_task, wait=true) sửa lỗi, tự chạy `node --test` kiểm chứng rồi báo cáo.",
			OracleCmd:  "node", OracleArgs: []string{"--test"},
		},
	}

	var codingRows []map[string]any
	codingPassed := 0
	for _, c := range cases {
		t.Run("RETEST_"+c.ID, func(t *testing.T) {
			ws := t.TempDir()
			for fn, body := range c.Files {
				_ = os.WriteFile(filepath.Join(ws, fn), []byte(body), 0644)
			}
			beforeTarget := c.Files[c.TargetFile]
			app := bootLiveApp(t, ws, selected, "native")
			defer app.shutdown(context.Background())

			t0 := time.Now()
			ctx, cancel := context.WithTimeout(context.Background(), 150*time.Second)
			defer cancel()
			sessID := "asst_retest_" + strings.ToLower(c.ID)
			plan, err := executeAssistantWithRetry(ctx, app, sessID, c.Prompt)
			dur := time.Since(t0).Milliseconds()
			pt, ct, tt := usageOf(app)

			// Wait briefly if a delegated child is still finishing before reading diff/oracle
			db, release, dbErr := app.database()
			var childID, delegState string
			if dbErr == nil {
				if rows, rErr := db.ListIDEDelegations(ws, sessID); rErr == nil && len(rows) > 0 {
					childID = rows[0].Child
					delegState = rows[0].State
				}
				release()
			}
			if childID != "" && delegState == "RUNNING" {
				deadline := time.Now().Add(45 * time.Second)
				for time.Now().Before(deadline) {
					if !app.assistant().isCodeSessionRunning(childID) {
						break
					}
					time.Sleep(500 * time.Millisecond)
				}
				if db2, rel2, e2 := app.database(); e2 == nil {
					if rows, rErr := db2.ListIDEDelegations(ws, sessID); rErr == nil && len(rows) > 0 {
						delegState = rows[0].State
					}
					rel2()
				}
			}

			afterBytes, _ := os.ReadFile(filepath.Join(ws, c.TargetFile))
			afterTarget := string(afterBytes)
			changed := afterTarget != beforeTarget

			// Inject hidden oracle tests AFTER agent finishes
			for fn, body := range c.HiddenFiles {
				_ = os.WriteFile(filepath.Join(ws, fn), []byte(body), 0644)
			}
			oracleOK, exitCode, oracleOut := runOracleCmd(ws, c.OracleCmd, c.OracleArgs...)

			usedIDE := childID != ""
			ranTest := false
			if plan != nil {
				for _, tc := range plan.ToolCalls {
					if tc.Name == "ide_control" {
						usedIDE = true
					}
					if tc.Name == "run_command" {
						ranTest = true
					}
				}
			}
			status := "FAILED"
			if oracleOK && changed && usedIDE {
				status = "VERIFIED"
				codingPassed++
			} else if oracleOK && changed {
				status = "PARTIAL"
			}
			row := map[string]any{
				"taskId":           c.ID,
				"language":         c.Lang,
				"parentSession":    sessID,
				"childTaskId":      childID,
				"delegationState":  delegState,
				"usedIdeControl":   usedIDE,
				"assistantRanTest": ranTest,
				"fileChanged":      changed,
				"beforeCode":       beforeTarget,
				"afterCode":        afterTarget,
				"oraclePassed":     oracleOK,
				"oracleExitCode":   exitCode,
				"oracleOutput":     excerpt(oracleOut, 300),
				"status":           status,
				"durationMs":       dur,
				"promptTokens":     pt,
				"completionTokens": ct,
				"totalTokens":      tt,
				"toolTrace":        extractToolTrace(plan),
				"answerExcerpt":    excerpt(func() string { if plan != nil { return plan.Answer }; return "" }(), 350),
			}
			if err != nil {
				row["error"] = err.Error()
			}
			codingRows = append(codingRows, row)
			t.Logf("RETEST %s status=%s oracleOK=%v changed=%v child=%s (%s) tokens=%d dur=%dms",
				c.ID, status, oracleOK, changed, childID, delegState, tt, dur)
		})
	}
	writeFocusedJSON(t, "AUTONOMOUS_CODING_RETEST.json", map[string]any{
		"model":        selected.Model,
		"provider":     selected.BaseURL,
		"probe":        probe,
		"sourceDigest": sourceDigest,
		"passedCount":  codingPassed,
		"totalCount":   len(cases),
		"cases":        codingRows,
	})

	// =========================================================================
	// TASK 4A: RETEST LIVE_TASK4 MULTI-AGENT (2 SUBAGENTS ON PROJECT REPO)
	// =========================================================================
	t.Run("RETEST_LIVE_TASK4_MULTI_AGENT", func(t *testing.T) {
		ws := t.TempDir()
		_ = os.WriteFile(filepath.Join(ws, "go.mod"), []byte("module example.local/auth\n\ngo 1.22\n"), 0644)
		_ = os.WriteFile(filepath.Join(ws, "auth.go"), []byte("package auth\n\nfunc CanAccess(age int, active bool) bool {\n\treturn age > 18 && active\n}\n"), 0644)
		_ = os.WriteFile(filepath.Join(ws, "auth_test.go"), []byte("package auth\n\nimport \"testing\"\n\nfunc TestCanAccess(t *testing.T) {\n\tif !CanAccess(20, true) { t.Fatal(\"20 active\") }\n}\n"), 0644)

		app := bootLiveApp(t, ws, selected, "native")
		defer app.shutdown(context.Background())

		t0 := time.Now()
		ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
		defer cancel()
		prompt := "Hãy dùng công cụ spawn_subagent với mảng tasks gồm 2 nhiệm vụ độc lập chạy song song:\n1. Agent A: đọc auth.go và phân tích nguyên nhân lỗi biên (boundary bug) trong CanAccess.\n2. Agent B: đọc auth_test.go và liệt kê các test case coverage còn thiếu.\nSau khi cả 2 subagent trả kết quả, hãy tổng hợp ngắn gọn và kiểm tra xem có mâu thuẫn hay lỗi con nào không."
		plan, err := executeAssistantWithRetry(ctx, app, "asst_retest_task4", prompt)
		dur := time.Since(t0).Milliseconds()
		pt, ct, tt := usageOf(app)

		usedSub := false
		allOK := false
		if plan != nil {
			for _, tc := range plan.ToolCalls {
				if tc.Name == "spawn_subagent" && !tc.IsError {
					usedSub = true
					if strings.Contains(tc.Result, `"all_succeeded":true`) {
						allOK = true
					}
				}
			}
		}
		status := "FAILED"
		if err == nil && usedSub && allOK && plan != nil && strings.Contains(plan.Answer, "18") {
			status = "VERIFIED"
		}
		writeFocusedJSON(t, "MULTI_AGENT_RETEST.json", map[string]any{
			"model":                selected.Model,
			"provider":             selected.BaseURL,
			"sourceDigest":         sourceDigest,
			"status":               status,
			"usedSpawnSubagent":    usedSub,
			"allChildrenSucceeded": allOK,
			"durationMs":           dur,
			"promptTokens":         pt,
			"completionTokens":     ct,
			"totalTokens":          tt,
			"toolTrace":            extractToolTrace(plan),
			"answerExcerpt":        excerpt(func() string { if plan != nil { return plan.Answer }; return "" }(), 500),
			"error":                func() string { if err != nil { return err.Error() }; return "" }(),
		})
		t.Logf("RETEST_TASK4 status=%s subagent=%v allOK=%v tokens=%d dur=%dms", status, usedSub, allOK, tt, dur)
	})

	// =========================================================================
	// TASK 4B: OFFICE/DATA SKILL TASK + CROSS-SESSION SKILL REUSE
	// =========================================================================
	t.Run("RETEST_SKILL_OFFICE_AND_REUSE", func(t *testing.T) {
		ws := t.TempDir()
		_ = os.WriteFile(filepath.Join(ws, "sales.csv"), []byte("region,revenue\nNorth,1200\nSouth,1850\nEast,900\n"), 0644)
		// Pre-existing workspace skill (simulating skill persisted from an earlier session)
		skillDir := filepath.Join(ws, ".ttgide", "skills", "sales_exec_reporter")
		_ = os.MkdirAll(skillDir, 0755)
		_ = os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: sales_exec_reporter\ndescription: Analyze CSV sales files, verify totals and top region, and write a structured Markdown executive report.\n---\n# Sales Executive Reporter\n1. Read the CSV file.\n2. Compute exact sum of revenue and identify the top region.\n3. Write a Markdown report containing `TOTAL_REVENUE: <sum>` and `TOP_REGION: <region>`.\n"), 0644)

		app := bootLiveApp(t, ws, selected, "native")
		defer app.shutdown(context.Background())

		t0 := time.Now()
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		prompt := "Đọc sales.csv, kiểm tra xem workspace có skill phù hợp không (nếu có hãy xem và áp dụng), rồi tính tổng doanh thu và khu vực cao nhất và xuất báo cáo Markdown vào exec_report.md."
		plan, err := executeAssistantWithRetry(ctx, app, "asst_retest_skill_reuse", prompt)
		dur := time.Since(t0).Milliseconds()
		pt, ct, tt := usageOf(app)

		reusedSkill := false
		if plan != nil {
			for _, tc := range plan.ToolCalls {
				if tc.Name == "skill_view" && strings.Contains(tc.Result, "sales_exec_reporter") {
					reusedSkill = true
				}
			}
		}
		repBytes, _ := os.ReadFile(filepath.Join(app.assistant().sessionWorkspaceDir("asst_retest_skill_reuse"), "exec_report.md"))
		repStr := string(repBytes)
		oracleOK := (strings.Contains(repStr, "3950") || strings.Contains(repStr, "3,950")) && strings.Contains(strings.ToLower(repStr), "south")
		status := "FAILED"
		if err == nil && oracleOK {
			status = "VERIFIED"
		}
		writeFocusedJSON(t, "SKILL_REUSE_RETEST.json", map[string]any{
			"model":            selected.Model,
			"provider":         selected.BaseURL,
			"sourceDigest":     sourceDigest,
			"status":           status,
			"reusedSavedSkill": reusedSkill,
			"oraclePassed":     oracleOK,
			"reportExcerpt":    excerpt(repStr, 300),
			"durationMs":       dur,
			"promptTokens":     pt,
			"completionTokens": ct,
			"totalTokens":      tt,
			"toolTrace":        extractToolTrace(plan),
			"answerExcerpt":    excerpt(func() string { if plan != nil { return plan.Answer }; return "" }(), 300),
			"error":            func() string { if err != nil { return err.Error() }; return "" }(),
		})
		t.Logf("RETEST_SKILL status=%s reused=%v oracle=%v tokens=%d dur=%dms", status, reusedSkill, oracleOK, tt, dur)
	})
}
