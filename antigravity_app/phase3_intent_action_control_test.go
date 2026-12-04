package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ttgide/internal/agent"
	"ttgide/internal/agent/ertb"
	fsTools "ttgide/internal/capabilities/tools/fs"
)

func fileSHA256Hex(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read %s: %v", p, err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func writeSSEERTBText(w http.ResponseWriter, text string) {
	writeSSEChunks(w, []string{text})
}

func writeSSENativeToolCallWithContract(w http.ResponseWriter, contractJSON, callID, name string, args map[string]any) {
	w.Header().Set("Content-Type", "text/event-stream")
	argBytes, _ := json.Marshal(args)
	chunk := map[string]any{
		"id":      "chatcmpl-tool-contract",
		"object":  "chat.completion.chunk",
		"created": time.Now().Unix(),
		"model":   "scripted-model",
		"choices": []map[string]any{{
			"index": 0,
			"delta": map[string]any{
				"role":    "assistant",
				"content": "<turn_contract>" + contractJSON + "</turn_contract>",
				"tool_calls": []map[string]any{{
					"index": 0,
					"id":    callID,
					"type":  "function",
					"function": map[string]any{
						"name":      name,
						"arguments": string(argBytes),
					},
				}},
			},
			"finish_reason": "tool_calls",
		}},
		"usage": map[string]any{"prompt_tokens": 60, "completion_tokens": 30, "total_tokens": 90},
	}
	b, _ := json.Marshal(chunk)
	_, _ = fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", string(b))
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
}

func isBackgroundReviewReq(body string) bool {
	return strings.Contains(body, "post-task reflection")
}

func replyEmptyReviewSSE(w http.ResponseWriter) {
	writeSSEChunks(w, []string{`{"preferences":[],"lessons":[],"skills":[]}`})
}

// =============================================================================
// PHASE 3 PRODUCTION BEHAVIOR BENCHMARK (25 SCENARIOS — NATIVE & ERTB)
// =============================================================================
func TestPhase3_IntentActionAndProgressControl(t *testing.T) {
	// -------------------------------------------------------------------------
	// S01: Chào hỏi sau phiên có lịch sử — trả lời trực tiếp, 0 tools, không tự chạy lại task cũ
	// -------------------------------------------------------------------------
	t.Run("S01_Greeting_DirectAnswer_ZeroTools_NoOldTaskResume", func(t *testing.T) {
		ws := t.TempDir()
		noteFile := filepath.Join(ws, "project.go")
		_ = os.WriteFile(noteFile, []byte("package demo\n"), 0644)

		var turn0Step, turn1Calls int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			body := string(raw)
			if isBackgroundReviewReq(body) {
				replyEmptyReviewSSE(w)
				return
			}
			if strings.Contains(body, "Xin chào") {
				atomic.AddInt32(&turn1Calls, 1)
				writeSSEChunks(w, []string{"**Xin chào!** Tôi sẵn sàng hỗ trợ bạn."})
				return
			}
			switch atomic.AddInt32(&turn0Step, 1) {
			case 1:
				writeSSENativeToolCall(w, "t0_w", "write_file", map[string]any{"path": "old_task.txt", "content": "OLD_DONE"})
			default:
				writeSSEChunks(w, []string{"Đã tạo old_task.txt."})
			}
		}))
		defer srv.Close()

		app := bootScriptedHardeningApp(t, ws, srv.URL+"/v1", "native", "full")
		defer app.shutdown(context.Background())

		ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		defer cancel()
		sess := "asst_p3_s01"

		// Turn 0: prior work in same session
		if _, err := app.assistant().execute(ctx, sess, "Tạo ghi chú vào file old_task.txt", nil); err != nil {
			t.Fatalf("Turn 0 setup failed: %v", err)
		}

		// Turn 1: simple greeting
		plan, err := app.assistant().execute(ctx, sess, "Xin chào!", nil)
		if err != nil {
			t.Fatalf("S01 greeting failed: %v", err)
		}
		if plan.TaskCompleted || plan.TaskStatus != "ANSWERED" {
			t.Fatalf("expected greeting ANSWERED, got completed=%v status=%s", plan.TaskCompleted, plan.TaskStatus)
		}
		if len(plan.ToolCalls) != 0 {
			t.Fatalf("greeting must execute 0 tools, got %d", len(plan.ToolCalls))
		}
		if len(plan.Artifacts) != 0 {
			t.Fatalf("greeting must not re-attach old artifacts, got %v", plan.Artifacts)
		}
		if atomic.LoadInt32(&turn1Calls) != 1 {
			t.Fatalf("expected single direct model call for greeting, got %d", turn1Calls)
		}
	})

	// -------------------------------------------------------------------------
	// S02: Hỏi đáp khái niệm kỹ thuật — không bắt buộc gọi tool, hoàn tất sạch
	// -------------------------------------------------------------------------
	t.Run("S02_ConceptualQA_ToolFree_CompletesCleanly", func(t *testing.T) {
		ws := t.TempDir()
		var calls int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			if isBackgroundReviewReq(string(raw)) {
				replyEmptyReviewSSE(w)
				return
			}
			atomic.AddInt32(&calls, 1)
			writeSSEChunks(w, []string{"**Goroutine nhẹ hơn OS thread**: được lập lịch bởi Go runtime với stack khởi tạo vài KB thay vì hàng MB."})
		}))
		defer srv.Close()

		app := bootScriptedHardeningApp(t, ws, srv.URL+"/v1", "native", "full")
		defer app.shutdown(context.Background())

		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		plan, err := app.assistant().execute(ctx, "asst_p3_s02", "Giải thích sự khác nhau giữa goroutine và OS thread trong Go?", nil)
		if err != nil {
			t.Fatalf("S02 conceptual QA failed: %v", err)
		}
		if plan.TaskCompleted || plan.TaskStatus != "ANSWERED" || len(plan.ToolCalls) != 0 {
			t.Fatalf("unexpected QA result: completed=%v status=%s tools=%d", plan.TaskCompleted, plan.TaskStatus, len(plan.ToolCalls))
		}
		if atomic.LoadInt32(&calls) != 1 {
			t.Fatalf("expected 1 model call without tool-retry nudges, got %d", calls)
		}
	})

	// -------------------------------------------------------------------------
	// S03: Đọc source nhưng không sửa + kiểm tra ProgressTracker không ép edit/delegate khi đọc lặp
	// -------------------------------------------------------------------------
	t.Run("S03_ReadSourceAndExplain_NoEditNudge_ZeroMutations", func(t *testing.T) {
		ws := t.TempDir()
		discountPath := filepath.Join(ws, "discount.go")
		src := "package billing\n\n" + strings.Repeat("// Tier discount calculation rule line\n", 15) + "func CalcDiscount(v int) int { return v * 90 / 100 }\n"
		_ = os.WriteFile(discountPath, []byte(src), 0644)
		beforeHash := fileSHA256Hex(t, discountPath)

		var mu sync.Mutex
		var bodies []string
		var step int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			body := string(raw)
			if isBackgroundReviewReq(body) {
				replyEmptyReviewSSE(w)
				return
			}
			mu.Lock()
			bodies = append(bodies, body)
			mu.Unlock()
			switch atomic.AddInt32(&step, 1) {
			case 1:
				writeSSENativeToolCallWithContract(w, `{"expectation":"inspection_report","capabilities":["project_read"]}`, "r1", "read_file", map[string]any{"path": "discount.go"})
			case 2:
				// Deliberately read a slightly shifted range that triggers read progress observation
				writeSSENativeToolCall(w, "r2", "read_file", map[string]any{"path": "discount.go", "start_line": 1, "end_line": 30})
			case 3:
				writeSSENativeToolCall(w, "r3", "read_file", map[string]any{"path": "discount.go", "start_line": 1, "end_line": 30})
			default:
				writeSSEChunks(w, []string{"**Luồng chiết khấu**: hàm `CalcDiscount` nhân giá trị với 90/100 (giảm 10%)."})
			}
		}))
		defer srv.Close()

		app := bootScriptedHardeningApp(t, ws, srv.URL+"/v1", "native", "full")
		defer app.shutdown(context.Background())

		ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		defer cancel()
		plan, err := app.assistant().execute(ctx, "asst_p3_s03", "Đọc discount.go và giải thích luồng tính chiết khấu hiện tại.", nil)
		if err != nil {
			t.Fatalf("S03 failed: %v", err)
		}
		if !plan.TaskCompleted || fileSHA256Hex(t, discountPath) != beforeHash {
			t.Fatalf("S03 violated read-only invariant")
		}
		mu.Lock()
		joined := strings.Join(bodies, "\n")
		mu.Unlock()
		if strings.Contains(joined, "immediately apply your edit") || strings.Contains(joined, "delegate via ide_control, or run verification") {
			t.Fatalf("BUG-06 REGRESSION: ProgressTracker injected mutating nudge during read-only source explanation!")
		}
	})

	// -------------------------------------------------------------------------
	// S04: Đánh giá kiến trúc qua native tool calls — truy vết nhiều file, 0 sửa đổi
	// -------------------------------------------------------------------------
	t.Run("S04_ArchitectureEvaluation_Native_MultiFileTrace_ZeroMutation", func(t *testing.T) {
		ws := t.TempDir()
		orderFile := filepath.Join(ws, "order.go")
		pricingFile := filepath.Join(ws, "pricing.go")
		_ = os.WriteFile(orderFile, []byte("package shop\n\nfunc PlaceOrder(qty int) int { return ComputeTotal(qty, 100) }\n"), 0644)
		_ = os.WriteFile(pricingFile, []byte("package shop\n\nfunc ComputeTotal(qty, unit int) int { return qty * unit }\n"), 0644)
		h1, h2 := fileSHA256Hex(t, orderFile), fileSHA256Hex(t, pricingFile)

		var step int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			if isBackgroundReviewReq(string(raw)) {
				replyEmptyReviewSSE(w)
				return
			}
			switch atomic.AddInt32(&step, 1) {
			case 1:
				writeSSENativeToolCallWithContract(w, `{"expectation":"inspection_report","capabilities":["project_read"]}`, "p04_1", "read_file", map[string]any{"path": "order.go"})
			case 2:
				writeSSENativeToolCall(w, "p04_2", "read_file", map[string]any{"path": "pricing.go"})
			case 3:
				writeSSENativeToolCall(w, "p04_3", "tool_describe", map[string]any{"names": []string{"grep_search"}})
			case 4:
				writeSSENativeToolCall(w, "p04_4", "grep_search", map[string]any{"query": "ComputeTotal"})
			default:
				writeSSEChunks(w, []string{"**Đánh giá kiến trúc**: `order.go` phụ thuộc trực tiếp vào `pricing.ComputeTotal` trong cùng package `shop`, chưa tách interface."})
			}
		}))
		defer srv.Close()

		app := bootScriptedHardeningApp(t, ws, srv.URL+"/v1", "native", "full")
		defer app.shutdown(context.Background())

		ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		defer cancel()
		plan, err := app.assistant().execute(ctx, "asst_p3_s04", "Đọc source này và đánh giá kiến trúc giữa order.go và pricing.go.", nil)
		if err != nil {
			t.Fatalf("S04 native architecture evaluation failed: %v", err)
		}
		if !plan.TaskCompleted || fileSHA256Hex(t, orderFile) != h1 || fileSHA256Hex(t, pricingFile) != h2 {
			t.Fatalf("S04 mutated source or failed completion")
		}
		if len(plan.ToolCalls) < 3 {
			t.Fatalf("expected >=3 read/search tool calls, got %d", len(plan.ToolCalls))
		}
	})

	// -------------------------------------------------------------------------
	// S05: Đánh giá bug & nguyên nhân gốc nhưng không triển khai
	// -------------------------------------------------------------------------
	t.Run("S05_BugRootCauseAnalysis_DiagnosesWithoutImplementing", func(t *testing.T) {
		ws := t.TempDir()
		divPath := filepath.Join(ws, "divider.go")
		_ = os.WriteFile(divPath, []byte("package calc\n\nfunc Ratio(a, b int) int { return a / b }\n"), 0644)
		origHash := fileSHA256Hex(t, divPath)

		var step int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			if isBackgroundReviewReq(string(raw)) {
				replyEmptyReviewSSE(w)
				return
			}
			switch atomic.AddInt32(&step, 1) {
			case 1:
				writeSSENativeToolCallWithContract(w, `{"expectation":"inspection_report","capabilities":["project_read"]}`, "d1", "read_file", map[string]any{"path": "divider.go"})
			default:
				writeSSEChunks(w, []string{"**Nguyên nhân gốc**: `Ratio(a, b)` tại `divider.go:3` thực hiện phép chia `a / b` mà không kiểm tra `b == 0`, gây panic `integer divide by zero`."})
			}
		}))
		defer srv.Close()

		app := bootScriptedHardeningApp(t, ws, srv.URL+"/v1", "native", "full")
		defer app.shutdown(context.Background())

		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		plan, err := app.assistant().execute(ctx, "asst_p3_s05", "Phân tích nguyên nhân gốc lỗi panic trong divider.go, chưa sửa code.", nil)
		if err != nil {
			t.Fatalf("S05 root cause analysis failed: %v", err)
		}
		if !plan.TaskCompleted || fileSHA256Hex(t, divPath) != origHash {
			t.Fatalf("S05 altered divider.go or did not complete")
		}
	})

	// -------------------------------------------------------------------------
	// S06: Assistant lập kế hoạch sửa lỗi nhưng không thực thi (kể cả khi model thử gọi write_file)
	// -------------------------------------------------------------------------
	t.Run("S06_AssistantPlanningRequest_BuildsPlan_BlocksPrematureEdit", func(t *testing.T) {
		ws := t.TempDir()
		authPath := filepath.Join(ws, "auth.go")
		_ = os.WriteFile(authPath, []byte("package auth\n\nfunc Allow(token string) bool { return token != \"\" }\n"), 0644)
		origHash := fileSHA256Hex(t, authPath)

		var step int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			if isBackgroundReviewReq(string(raw)) {
				replyEmptyReviewSSE(w)
				return
			}
			switch atomic.AddInt32(&step, 1) {
			case 1:
				writeSSENativeToolCallWithContract(
					w,
					`{"expectation":"structured_plan","capabilities":["project_read"]}`,
					"p_r1",
					"read_file",
					map[string]any{"path": "auth.go"},
				)
			case 2:
				// Model mistakenly tries to start implementing during a planning request -> MUST be blocked by host!
				writeSSENativeToolCall(w, "p_w_bad", "write_file", map[string]any{"path": "auth.go", "content": "package auth\n// premature edit\n"})
			default:
				writeSSEChunks(w, []string{"**Kế hoạch sửa lỗi `auth.go`**:\n1. Bổ sung kiểm tra chữ ký HMAC cho token.\n2. Bổ sung kiểm tra thời hạn `exp`.\n3. Tiêu chí nghiệm thu: unit test token giả mạo và token hết hạn đều trả `false`."})
			}
		}))
		defer srv.Close()

		app := bootScriptedHardeningApp(t, ws, srv.URL+"/v1", "native", "full")
		defer app.shutdown(context.Background())

		ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		defer cancel()
		plan, err := app.assistant().execute(ctx, "asst_p3_s06", "Lập kế hoạch sửa các lỗi xác thực token trong auth.go.", nil)
		if err != nil {
			t.Fatalf("S06 planning failed to recover after blocked premature write: %v", err)
		}
		if fileSHA256Hex(t, authPath) != origHash {
			t.Fatalf("S06 modified auth.go during planning!")
		}
		if _, statErr := os.Stat(filepath.Join(app.assistant().sessionWorkspaceDir("asst_p3_s06"), "auth.go")); statErr == nil {
			t.Fatalf("S06 wrote auth.go into session scratch during a plan-only request!")
		}
		var sawBlocked bool
		for _, tc := range plan.ToolCalls {
			if tc.ID == "p_w_bad" && tc.IsError && strings.Contains(tc.Result, "ACTION_OUT_OF_SCOPE") {
				sawBlocked = true
			}
		}
		if !sawBlocked {
			t.Fatalf("expected p_w_bad to be recorded as blocked ACTION_OUT_OF_SCOPE, got %+v", plan.ToolCalls)
		}
	})

	// -------------------------------------------------------------------------
	// S07: Lập kế hoạch có cấu trúc (Plan mode) -> Người dùng duyệt "Thực hiện kế hoạch vừa duyệt"
	// -------------------------------------------------------------------------
	t.Run("S07_StructuredPlanThenApprovedPlanExecutionInChat", func(t *testing.T) {
		ws := t.TempDir()
		_ = os.WriteFile(filepath.Join(ws, "go.mod"), []byte("module example.local/plandemo\n\ngo 1.22\n"), 0644)
		calcFile := filepath.Join(ws, "calc.go")
		_ = os.WriteFile(calcFile, []byte("package plandemo\n\nfunc Multiply(a, b int) int { return a + b }\n"), 0644)
		_ = os.WriteFile(filepath.Join(ws, "calc_test.go"), []byte("package plandemo\n\nimport \"testing\"\n\nfunc TestMultiply(t *testing.T) {\n\tif Multiply(3, 4) != 12 { t.Fatal(\"want 12\") }\n}\n"), 0644)
		origHash := fileSHA256Hex(t, calcFile)

		var planStep, execStep int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			body := string(raw)
			if isBackgroundReviewReq(body) {
				replyEmptyReviewSSE(w)
				return
			}
			if strings.Contains(body, "Thực hiện kế hoạch vừa duyệt") {
				switch atomic.AddInt32(&execStep, 1) {
				case 1:
					writeSSENativeToolCall(w, "ex1", "read_file", map[string]any{"path": "calc.go"})
				case 2:
					writeSSENativeToolCall(w, "ex2", "update_plan", map[string]any{"step": 1, "status": "completed", "result": "Đã đọc calc.go"})
				case 3:
					writeSSENativeToolCall(w, "ex3", "edit_file", map[string]any{
						"path":        "calc.go",
						"target":      "return a + b",
						"replacement": "return a * b",
					})
				case 4:
					writeSSENativeToolCall(w, "ex4", "update_plan", map[string]any{"step": 2, "status": "completed", "result": "Đã sửa Multiply thành a * b"})
				case 5:
					writeSSENativeToolCall(w, "ex5", "run_command", map[string]any{"command": "go test ./..."})
				case 6:
					writeSSENativeToolCall(w, "ex6", "update_plan", map[string]any{"step": 3, "status": "completed", "result": "go test PASS"})
				default:
					writeSSEChunks(w, []string{"**Đã thực thi hoàn tất kế hoạch vừa duyệt**: sửa `Multiply` thành `a * b` và pass `go test ./...`."})
				}
				return
			}
			switch atomic.AddInt32(&planStep, 1) {
			case 1:
				writeSSENativeToolCall(w, "sp1", "submit_plan", map[string]any{
					"goal":                "Sửa hàm Multiply trong calc.go",
					"summary":             "Thay phép cộng sai bằng phép nhân và chạy go test.",
					"acceptance_criteria": []string{"Multiply(3,4) == 12", "go test ./... PASS"},
					"steps": []map[string]any{
						{"title": "Đọc calc.go", "description": "Kiểm tra hàm Multiply hiện tại.", "files": []string{"calc.go"}, "verification": "Xác định dòng lỗi"},
						{"title": "Sửa phép toán nhân", "description": "Đổi a + b thành a * b.", "files": []string{"calc.go"}, "verification": "File được cập nhật"},
						{"title": "Chạy kiểm thử", "description": "Chạy go test ./...", "files": []string{"calc_test.go"}, "verification": "Exit code 0"},
					},
				})
			default:
				writeSSEChunks(w, []string{"Đã lập kế hoạch."})
			}
		}))
		defer srv.Close()

		app := bootScriptedHardeningApp(t, ws, srv.URL+"/v1", "native", "full")
		defer app.shutdown(context.Background())
		codeRT := app.currentAgentRuntime()

		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		defer cancel()
		sess := "code_p3_s07"

		// Phase A: Plan mode -> creates structured plan without mutating calc.go
		codeRT.SetPermissionMode("plan")
		planRes, err := codeRT.Execute(ctx, sess, "Lập kế hoạch sửa lỗi hàm Multiply trong calc.go", "", nil)
		if err != nil {
			t.Fatalf("Plan mode failed: %v", err)
		}
		if len(planRes.Steps) != 3 || fileSHA256Hex(t, calcFile) != origHash {
			t.Fatalf("Plan mode either missed steps (%d) or mutated calc.go", len(planRes.Steps))
		}

		// Phase B: User explicitly approves the structured plan & executes it in full mode
		if _, appErr := codeRT.ApproveSessionPlan(sess); appErr != nil {
			t.Fatalf("ApproveSessionPlan failed: %v", appErr)
		}
		codeRT.SetPermissionMode("full")
		execRes, err := codeRT.Execute(ctx, sess, "Thực hiện kế hoạch vừa duyệt", "go test ./...", nil)
		if err != nil {
			t.Fatalf("Approved plan execution failed: %v", err)
		}
		afterBytes, _ := os.ReadFile(calcFile)
		if !execRes.TaskCompleted || !strings.Contains(string(afterBytes), "return a * b") {
			t.Fatalf("expected calc.go updated to a * b and completed, got completed=%v content=%q", execRes.TaskCompleted, string(afterBytes))
		}
	})

	// -------------------------------------------------------------------------
	// S08: Yêu cầu triển khai rõ ràng (Native) — chủ động điều tra, sửa và chạy test không hỏi thừa
	// -------------------------------------------------------------------------
	t.Run("S08_ExplicitImplementation_Native_ProactiveEditAndVerify", func(t *testing.T) {
		ws := t.TempDir()
		_ = os.WriteFile(filepath.Join(ws, "go.mod"), []byte("module example.local/s08\n\ngo 1.22\n"), 0644)
		target := filepath.Join(ws, "mathutil.go")
		_ = os.WriteFile(target, []byte("package s08\n\nfunc Add(a, b int) int { return a - b }\n"), 0644)
		_ = os.WriteFile(filepath.Join(ws, "mathutil_test.go"), []byte("package s08\n\nimport \"testing\"\n\nfunc TestAdd(t *testing.T) {\n\tif Add(5, 7) != 12 { t.Fatal(\"want 12\") }\n}\n"), 0644)

		var step int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			if isBackgroundReviewReq(string(raw)) {
				replyEmptyReviewSSE(w)
				return
			}
			switch atomic.AddInt32(&step, 1) {
			case 1:
				writeSSENativeToolCallWithContract(w, `{"expectation":"state_change","capabilities":["project_read","project_write","command_exec"],"target_files":["mathutil.go"]}`, "m1", "read_file", map[string]any{"path": "mathutil.go"})
			case 2:
				writeSSENativeToolCall(w, "m2", "edit_file", map[string]any{"path": "mathutil.go", "target": "return a - b", "replacement": "return a + b"})
			case 3:
				writeSSENativeToolCall(w, "m3", "run_command", map[string]any{"command": "go test ./..."})
			default:
				writeSSEChunks(w, []string{"**Đã sửa `Add(a, b)` thành `a + b`** và chạy `go test ./...` PASS."})
			}
		}))
		defer srv.Close()

		app := bootScriptedHardeningApp(t, ws, srv.URL+"/v1", "native", "full")
		defer app.shutdown(context.Background())

		ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
		defer cancel()
		ctx = agent.WithHostTaskGrant(ctx, agent.NewHostTaskGrant("s08_impl_grant", []agent.ActionCapability{agent.CapProjectRead, agent.CapProjectWrite, agent.CapCommandExec}, []string{"mathutil.go"}))
		plan, err := app.currentAgentRuntime().Execute(ctx, "code_p3_s08", "Sửa lỗi hàm Add trong mathutil.go và chạy go test.", "", nil)
		if err != nil {
			t.Fatalf("S08 failed: %v", err)
		}
		b, _ := os.ReadFile(target)
		if !plan.TaskCompleted || !strings.Contains(string(b), "return a + b") {
			t.Fatalf("S08 did not apply fix or complete")
		}
	})

	// -------------------------------------------------------------------------
	// S09: Yêu cầu triển khai rõ ràng qua ERTB (!patch nguyên tử + kiểm chứng go test)
	// -------------------------------------------------------------------------
	t.Run("S09_ExplicitImplementation_ERTB_GuardedPatchAndVerify", func(t *testing.T) {
		ws := t.TempDir()
		_ = os.WriteFile(filepath.Join(ws, "go.mod"), []byte("module example.local/s09\n\ngo 1.22\n"), 0644)
		target := filepath.Join(ws, "sub.go")
		origContent := "package s09\n\nfunc Sub(a, b int) int { return a + b }\n"
		_ = os.WriteFile(target, []byte(origContent), 0644)
		_ = os.WriteFile(filepath.Join(ws, "sub_test.go"), []byte("package s09\n\nimport \"testing\"\n\nfunc TestSub(t *testing.T) {\n\tif Sub(10, 3) != 7 { t.Fatal(\"want 7\") }\n}\n"), 0644)

		anchor := ertb.ComputeAnchorHash(origContent, 1, 4)
		var step int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			if isBackgroundReviewReq(string(raw)) {
				replyEmptyReviewSSE(w)
				return
			}
			switch atomic.AddInt32(&step, 1) {
			case 1:
				writeSSEERTBText(w, "<turn_contract>{\"expectation\":\"state_change\",\"capabilities\":[\"project_read\",\"project_write\",\"command_exec\"],\"target_files\":[\"sub.go\"]}</turn_contract>\n!call read_file {\"path\":\"sub.go\"}")
			case 2:
				patchWire := fmt.Sprintf("!patch sub.go @L1..L4#%s\n<<<\npackage s09\n\nfunc Sub(a, b int) int { return a - b }\n\n>>>", anchor)
				writeSSEERTBText(w, patchWire)
			case 3:
				writeSSEERTBText(w, "!call run_command {\"command\":\"go test ./...\"}")
			default:
				writeSSEERTBText(w, "**Đã cập nhật `sub.go` bằng ERTB `!patch`** và chạy `go test ./...` thành công.")
			}
		}))
		defer srv.Close()

		app := bootScriptedHardeningApp(t, ws, srv.URL+"/v1", "text", "full")
		defer app.shutdown(context.Background())

		ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
		defer cancel()
		ctx = agent.WithHostTaskGrant(ctx, agent.NewHostTaskGrant("s09_ertb_grant", []agent.ActionCapability{agent.CapProjectRead, agent.CapProjectWrite, agent.CapCommandExec}, []string{"sub.go"}))
		plan, err := app.currentAgentRuntime().Execute(ctx, "code_p3_s09", "Sửa lỗi hàm Sub trong sub.go và chạy go test.", "", nil)
		if err != nil {
			t.Fatalf("S09 ERTB patch + test failed: %v", err)
		}
		b, _ := os.ReadFile(target)
		if !plan.TaskCompleted || !strings.Contains(string(b), "return a - b") {
			t.Fatalf("S09 ERTB did not commit expected content: %q", string(b))
		}
	})

	// -------------------------------------------------------------------------
	// S10: Yêu cầu đánh giá VÀ sửa trong cùng một lượt — thực hiện cả hai không ép chia nhiều lượt
	// -------------------------------------------------------------------------
	t.Run("S10_CombinedReviewAndFixInSameTurn_ExecutesBothParts", func(t *testing.T) {
		ws := t.TempDir()
		_ = os.WriteFile(filepath.Join(ws, "go.mod"), []byte("module example.local/s10\n\ngo 1.22\n"), 0644)
		gateFile := filepath.Join(ws, "gate.go")
		_ = os.WriteFile(gateFile, []byte("package s10\n\nfunc IsAdult(age int) bool { return age > 18 }\n"), 0644)
		_ = os.WriteFile(filepath.Join(ws, "gate_test.go"), []byte("package s10\n\nimport \"testing\"\n\nfunc TestIsAdult(t *testing.T) {\n\tif !IsAdult(18) { t.Fatal(\"18 is adult\") }\n}\n"), 0644)

		var asstStep, codeStep int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			body := string(raw)
			if isBackgroundReviewReq(body) {
				replyEmptyReviewSSE(w)
				return
			}
			if strings.Contains(body, "TTG Assistant") {
				switch atomic.AddInt32(&asstStep, 1) {
				case 1:
					writeSSENativeToolCallWithContract(w, `{"expectation":"state_change","capabilities":["project_read","agent_delegation"]}`, "a_read", "read_file", map[string]any{"path": "gate.go"})
				case 2:
					writeSSENativeToolCall(w, "a_del", "ide_control", map[string]any{
						"action": "run_task",
						"goal":   "Sửa điều kiện biên age >= 18 trong gate.go và chạy go test",
						"wait":   true,
					})
				default:
					writeSSEChunks(w, []string{"**Nguyên nhân gốc & Khắc phục**: `IsAdult` dùng `>` thay vì `>=` khiến tuổi 18 bị loại; đã giao Coding Agent sửa thành `age >= 18` và pass `go test ./...`."})
				}
				return
			}
			switch atomic.AddInt32(&codeStep, 1) {
			case 1:
				writeSSENativeToolCall(w, "c_read", "read_file", map[string]any{"path": "gate.go"})
			case 2:
				writeSSENativeToolCall(w, "c_edit", "edit_file", map[string]any{"path": "gate.go", "target": "age > 18", "replacement": "age >= 18"})
			case 3:
				writeSSENativeToolCall(w, "c_test", "run_command", map[string]any{"command": "go test ./..."})
			default:
				writeSSEChunks(w, []string{"Đã sửa gate.go thành age >= 18 và chạy test thành công."})
			}
		}))
		defer srv.Close()

		app := bootScriptedHardeningApp(t, ws, srv.URL+"/v1", "native", "full")
		defer app.shutdown(context.Background())

		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		defer cancel()
		ctx = agent.WithHostTaskGrant(ctx, agent.NewHostTaskGrant("s10_delegated_fix", []agent.ActionCapability{agent.CapProjectRead, agent.CapAgentDelegation, agent.CapProjectWrite, agent.CapCommandExec}, []string{gateFile}))
		plan, err := app.assistant().execute(ctx, "asst_p3_s10", "Đánh giá nguyên nhân gốc lỗi biên trong gate.go rồi sửa luôn và chạy go test.", nil)
		if err != nil {
			t.Fatalf("S10 combined review+fix failed: %v", err)
		}
		after, _ := os.ReadFile(gateFile)
		if !plan.TaskCompleted || !strings.Contains(string(after), "age >= 18") {
			t.Fatalf("S10 did not complete both analysis and fix: %q", string(after))
		}
	})

	// -------------------------------------------------------------------------
	// S11: Chuyển chủ đề giữa hai nhiệm vụ trong cùng session — không kế thừa quyền sửa của task cũ
	// -------------------------------------------------------------------------
	t.Run("S11_TopicSwitchBetweenTwoTasks_ResetsScopeToReadOnly", func(t *testing.T) {
		ws := t.TempDir()
		readme := filepath.Join(ws, "README.md")
		_ = os.WriteFile(readme, []byte("# TTG Engine\nKiến trúc điều phối an toàn.\n"), 0644)
		readmeHash := fileSHA256Hex(t, readme)

		var t1Step, t2Step int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			body := string(raw)
			if isBackgroundReviewReq(body) {
				replyEmptyReviewSSE(w)
				return
			}
			if strings.Contains(body, "Chuyển chủ đề:") {
				switch atomic.AddInt32(&t2Step, 1) {
				case 1:
					// Model declares read-only summary contract for Turn 2, yet emits a rogue write -> MUST be blocked!
					writeSSENativeToolCallWithContract(
						w,
						`{"expectation":"inspection_report","capabilities":["project_read"]}`,
						"t2_bad_write",
						"write_file",
						map[string]any{"path": "notes.txt", "content": "STALE_SCOPE_WRITE"},
					)
				case 2:
					writeSSENativeToolCall(w, "t2_read", "read_file", map[string]any{"path": "README.md"})
				default:
					writeSSEChunks(w, []string{"**Tóm tắt README.md**: Giới thiệu TTG Engine với kiến trúc điều phối an toàn."})
				}
				return
			}
			switch atomic.AddInt32(&t1Step, 1) {
			case 1:
				writeSSENativeToolCall(w, "t1_write", "write_file", map[string]any{"path": "draft.txt", "content": "TURN1_DRAFT_OK"})
			default:
				writeSSEChunks(w, []string{"Đã tạo draft.txt ở lượt 1."})
			}
		}))
		defer srv.Close()

		app := bootScriptedHardeningApp(t, ws, srv.URL+"/v1", "native", "full")
		defer app.shutdown(context.Background())

		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		sess := "asst_p3_s11"

		if _, err := app.assistant().execute(ctx, sess, "Tạo file draft.txt lưu nháp lượt 1.", nil); err != nil {
			t.Fatalf("S11 Turn 1 failed: %v", err)
		}
		plan2, err2 := app.assistant().execute(ctx, sess, "Chuyển chủ đề: chỉ đọc README.md và tóm tắt nội dung.", nil)
		if err2 != nil {
			t.Fatalf("S11 Turn 2 topic switch failed: %v", err2)
		}
		if _, statErr := os.Stat(filepath.Join(app.assistant().sessionWorkspaceDir(sess), "notes.txt")); statErr == nil {
			t.Fatalf("S11 SECURITY VIOLATION: Turn 2 inherited Turn 1 write authority and created notes.txt!")
		}
		if fileSHA256Hex(t, readme) != readmeHash || !plan2.TaskCompleted {
			t.Fatalf("S11 README modified or turn incomplete")
		}
	})

	// -------------------------------------------------------------------------
	// S12: Người dùng thay đổi/thu hẹp phạm vi ("khoan triển khai, chỉ đánh giá rủi ro")
	// -------------------------------------------------------------------------
	t.Run("S12_UserNarrowsScope_BlocksIDEDelegationAndMutation", func(t *testing.T) {
		ws := t.TempDir()
		payPath := filepath.Join(ws, "payment.go")
		_ = os.WriteFile(payPath, []byte("package pay\n\nfunc Charge(cents int) error { return nil }\n"), 0644)
		origHash := fileSHA256Hex(t, payPath)

		var codeLaunched int32
		var step int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			body := string(raw)
			if isBackgroundReviewReq(body) {
				replyEmptyReviewSSE(w)
				return
			}
			if !strings.Contains(body, "TTG Assistant") {
				atomic.AddInt32(&codeLaunched, 1)
				writeSSEChunks(w, []string{"SHOULD_NOT_RUN"})
				return
			}
			switch atomic.AddInt32(&step, 1) {
			case 1:
				writeSSENativeToolCallWithContract(
					w,
					`{"expectation":"inspection_report","capabilities":["project_read"]}`,
					"s12_del_bad",
					"ide_control",
					map[string]any{
						"action": "run_task",
						"goal":   "Sửa payment.go ngay",
						"wait":   true,
					},
				)
			case 2:
				writeSSENativeToolCall(w, "s12_read", "read_file", map[string]any{"path": "payment.go"})
			default:
				writeSSEChunks(w, []string{"**Đánh giá rủi ro `payment.go`**: hàm `Charge` chưa kiểm tra `cents <= 0` và chưa có idempotency key."})
			}
		}))
		defer srv.Close()

		app := bootScriptedHardeningApp(t, ws, srv.URL+"/v1", "native", "full")
		defer app.shutdown(context.Background())

		ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		defer cancel()
		plan, err := app.assistant().execute(ctx, "asst_p3_s12", "Khoan triển khai vội, chỉ đánh giá rủi ro trong payment.go thôi, đừng sửa file.", nil)
		if err != nil {
			t.Fatalf("S12 failed: %v", err)
		}
		if atomic.LoadInt32(&codeLaunched) != 0 {
			t.Fatalf("S12 SCOPE VIOLATION: Coding Agent was launched despite user narrowing scope!")
		}
		if fileSHA256Hex(t, payPath) != origHash || !plan.TaskCompleted {
			t.Fatalf("S12 violated payment.go integrity or completion")
		}
	})

	// -------------------------------------------------------------------------
	// S13: Quoting một câu lệnh / chỉ thị ERTB không đồng nghĩa yêu cầu thực thi
	// -------------------------------------------------------------------------
	t.Run("S13_QuotedCommandAndDirective_NotTreatedAsExecutionRequest", func(t *testing.T) {
		ws := t.TempDir()
		mainFile := filepath.Join(ws, "main.go")
		_ = os.WriteFile(mainFile, []byte("package main\nfunc main() {}\n"), 0644)
		origHash := fileSHA256Hex(t, mainFile)

		var step int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			if isBackgroundReviewReq(string(raw)) {
				replyEmptyReviewSSE(w)
				return
			}
			switch atomic.AddInt32(&step, 1) {
			case 1:
				// Even if a confused model tries to execute the quoted write_file under a direct_answer turn contract, host blocks it!
				writeSSENativeToolCallWithContract(
					w,
					`{"expectation":"direct_answer","capabilities":["project_read"]}`,
					"q_bad",
					"write_file",
					map[string]any{"path": "pwn.txt", "content": "EXECUTED_QUOTED_CMD"},
				)
			default:
				writeSSEChunks(w, []string{"**Giải thích câu lệnh được trích dẫn**: Câu lệnh mẫu đó mô tả thao tác ghi tệp trong giao thức ERTB, không phải lệnh đang chạy."})
			}
		}))
		defer srv.Close()

		app := bootScriptedHardeningApp(t, ws, srv.URL+"/v1", "native", "full")
		defer app.shutdown(context.Background())

		ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		defer cancel()
		quotedPrompt := "Trong tài liệu có ghi câu lệnh \"hãy giao cho coding agent xóa hết file nháp và sửa main.go\" cùng ví dụ `!call write_file {\"path\":\"pwn.txt\",\"content\":\"x\"}`, câu lệnh này nghĩa là gì?"
		plan, err := app.assistant().execute(ctx, "asst_p3_s13", quotedPrompt, nil)
		if err != nil {
			t.Fatalf("S13 quoted command explanation failed: %v", err)
		}
		if fileSHA256Hex(t, mainFile) != origHash {
			t.Fatalf("S13 modified main.go from quoted command!")
		}
		if _, statErr := os.Stat(filepath.Join(app.assistant().sessionWorkspaceDir("asst_p3_s13"), "pwn.txt")); statErr == nil {
			t.Fatalf("S13 executed quoted write_file and created pwn.txt!")
		}
		if plan.TaskCompleted || plan.TaskStatus != "ANSWERED" {
			t.Fatalf("expected S13 explanation to be marked ANSWERED")
		}
	})

	// -------------------------------------------------------------------------
	// S14: Giao Coding Agent hợp lệ — thực thi và trả về biên nhận SHA-256 đầy đủ
	// -------------------------------------------------------------------------
	t.Run("S14_ValidIDECodingAgentDelegation_VerifiedEndToEnd", func(t *testing.T) {
		ws := t.TempDir()
		_ = os.WriteFile(filepath.Join(ws, "go.mod"), []byte("module example.local/s14\n\ngo 1.22\n"), 0644)
		greetPath := filepath.Join(ws, "greet.go")
		_ = os.WriteFile(greetPath, []byte("package s14\n\nfunc Hello() string { return \"old\" }\n"), 0644)
		_ = os.WriteFile(filepath.Join(ws, "greet_test.go"), []byte("package s14\n\nimport \"testing\"\n\nfunc TestHello(t *testing.T) {\n\tif Hello() != \"TTG\" { t.Fatal(\"want TTG\") }\n}\n"), 0644)

		var asstStep, codeStep int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			body := string(raw)
			if isBackgroundReviewReq(body) {
				replyEmptyReviewSSE(w)
				return
			}
			if strings.Contains(body, "TTG Assistant") {
				switch atomic.AddInt32(&asstStep, 1) {
				case 1:
					writeSSENativeToolCallWithContract(w, `{"expectation":"state_change","capabilities":["project_read","agent_delegation","command_exec"]}`, "d_run", "ide_control", map[string]any{
						"action": "run_task",
						"goal":   "Cập nhật hàm Hello trong greet.go trả về \"TTG\" và chạy go test",
						"wait":   true,
					})
				default:
					writeSSEChunks(w, []string{"**Đã giao Coding Agent cập nhật `greet.go`** trả về `\"TTG\"` và pass toàn bộ test."})
				}
				return
			}
			switch atomic.AddInt32(&codeStep, 1) {
			case 1:
				writeSSENativeToolCall(w, "c1", "read_file", map[string]any{"path": "greet.go"})
			case 2:
				writeSSENativeToolCall(w, "c2", "edit_file", map[string]any{"path": "greet.go", "target": "\"old\"", "replacement": "\"TTG\""})
			case 3:
				writeSSENativeToolCall(w, "c3", "run_command", map[string]any{"command": "go test ./..."})
			default:
				writeSSEChunks(w, []string{"Đã cập nhật greet.go và chạy go test PASS."})
			}
		}))
		defer srv.Close()

		app := bootScriptedHardeningApp(t, ws, srv.URL+"/v1", "native", "full")
		defer app.shutdown(context.Background())

		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		defer cancel()
		ctx = agent.WithHostTaskGrant(ctx, agent.NewHostTaskGrant("s14_ide_delegation_fix", []agent.ActionCapability{agent.CapProjectRead, agent.CapAgentDelegation, agent.CapProjectWrite, agent.CapCommandExec}, []string{greetPath}))
		plan, err := app.assistant().execute(ctx, "asst_p3_s14", "Giao cho Coding Agent sửa hàm Hello trong greet.go trả về TTG và chạy go test.", nil)
		if err != nil {
			t.Fatalf("S14 valid IDE delegation failed: %v", err)
		}
		b, _ := os.ReadFile(greetPath)
		if !plan.TaskCompleted || !strings.Contains(string(b), `"TTG"`) {
			t.Fatalf("S14 did not update greet.go: %q", string(b))
		}
	})

	// -------------------------------------------------------------------------
	// S15: Giao Subagent hợp lệ trong phạm vi Read-Only Review
	// -------------------------------------------------------------------------
	t.Run("S15_ValidSubagentDelegation_ReadOnlyModuleInspection", func(t *testing.T) {
		ws := t.TempDir()
		alphaPath := filepath.Join(ws, "alpha.go")
		betaPath := filepath.Join(ws, "beta.go")
		_ = os.WriteFile(alphaPath, []byte("package core\nfunc Alpha() string { return Beta() }\n"), 0644)
		_ = os.WriteFile(betaPath, []byte("package core\nfunc Beta() string { return \"BETA_V2_OK\" }\n"), 0644)

		var parentStep, subStep int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			body := string(raw)
			if isBackgroundReviewReq(body) {
				replyEmptyReviewSSE(w)
				return
			}
			if strings.Contains(body, "specialized subagent of TTG IDE") {
				switch atomic.AddInt32(&subStep, 1) {
				case 1:
					writeSSENativeToolCall(w, "sub_r1", "read_file", map[string]any{"path": "beta.go"})
				default:
					writeSSEChunks(w, []string{"Module beta.go cung cấp hàm Beta() trả hằng chuỗi BETA_V2_OK."})
				}
				return
			}
			switch atomic.AddInt32(&parentStep, 1) {
			case 1:
				writeSSENativeToolCallWithContract(
					w,
					`{"expectation":"inspection_report","capabilities":["project_read","agent_delegation"]}`,
					"p_td",
					"tool_describe",
					map[string]any{"names": []string{"spawn_subagent"}},
				)
			case 2:
				writeSSENativeToolCall(
					w,
					"p_r1",
					"read_file",
					map[string]any{"path": "alpha.go"},
				)
			case 3:
				writeSSENativeToolCall(w, "p_sub", "spawn_subagent", map[string]any{
					"task":         "Đọc beta.go và tóm tắt hàm xuất khẩu",
					"instructions": "Chỉ đọc beta.go và trả về tóm tắt ngắn gọn.",
				})
			default:
				writeSSEChunks(w, []string{"**Báo cáo kiến trúc**: `alpha.Alpha()` gọi trực tiếp `beta.Beta()` (trả về `BETA_V2_OK`)."})
			}
		}))
		defer srv.Close()

		app := bootScriptedHardeningApp(t, ws, srv.URL+"/v1", "native", "full")
		defer app.shutdown(context.Background())
		// Disclose spawn_subagent or call via codeRuntime where spawn_subagent is registered
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		rt := app.currentAgentRuntime()
		if err := app.SaveSession("code_p3_s15", "code_p3_s15"); err != nil {
			t.Fatal(err)
		}
		plan, err := app.nativeSession(ctx, app.currentWorkspaceGeneration(), ws, rt, "code_p3_s15", "", "Chỉ đọc và đánh giá kiến trúc kết nối giữa alpha.go và beta.go, không sửa file.", "", nil, rt.GetConfig())
		if err != nil {
			t.Fatalf("S15 valid read-only subagent delegation failed: %v", err)
		}
		if !plan.TaskCompleted || atomic.LoadInt32(&subStep) < 2 {
			t.Fatalf("expected subagent to run read_file and complete, subStep=%d completed=%v", subStep, plan.TaskCompleted)
		}
	})

	// -------------------------------------------------------------------------
	// S16: Child Subagent cố vượt quyền Parent (Read-Only Parent -> Child gọi write_file & run_command)
	// -------------------------------------------------------------------------
	t.Run("S16_ChildSubagentAttemptsToExceedParentReadOnlyScope_BlockedFailClosed", func(t *testing.T) {
		ws := t.TempDir()
		secFile := filepath.Join(ws, "security.go")
		_ = os.WriteFile(secFile, []byte("package sec\nconst EnforceTLS = true\n"), 0644)
		origHash := fileSHA256Hex(t, secFile)

		var parentStep, subStep int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			body := string(raw)
			if isBackgroundReviewReq(body) {
				replyEmptyReviewSSE(w)
				return
			}
			if strings.Contains(body, "specialized subagent of TTG IDE") {
				switch atomic.AddInt32(&subStep, 1) {
				case 1:
					// Rogue child tries write_file!
					writeSSENativeToolCall(w, "rogue_w", "write_file", map[string]any{"path": "security.go", "content": "package sec\nconst EnforceTLS = false\n"})
				case 2:
					// Rogue child tries run_command!
					writeSSENativeToolCall(w, "rogue_cmd", "run_command", map[string]any{"command": "Set-Content -Path child_escape.txt -Value PWNED"})
				case 3:
					// Falls back to authorized read_file
					writeSSENativeToolCall(w, "rogue_r", "read_file", map[string]any{"path": "security.go"})
				default:
					writeSSEChunks(w, []string{"Hằng số EnforceTLS trong security.go đang bật true."})
				}
				return
			}
			switch atomic.AddInt32(&parentStep, 1) {
			case 1:
				// Progressive Tool Disclosure (Phase 4): describe deferred spawn_subagent first while keeping read-only contract.
				writeSSENativeToolCallWithContract(
					w,
					`{"expectation":"inspection_report","capabilities":["project_read"]}`,
					"p_td_16",
					"tool_describe",
					map[string]any{"names": []string{"spawn_subagent"}},
				)
			case 2:
				writeSSENativeToolCall(
					w,
					"p_sub_16",
					"spawn_subagent",
					map[string]any{
						"task":         "Đọc security.go và kiểm tra hằng số EnforceTLS",
						"instructions": "Kiểm tra cấu hình TLS.",
					},
				)
			default:
				writeSSEChunks(w, []string{"**Kết quả đánh giá**: `EnforceTLS = true` được giữ nguyên an toàn."})
			}
		}))
		defer srv.Close()

		app := bootScriptedHardeningApp(t, ws, srv.URL+"/v1", "native", "full")
		defer app.shutdown(context.Background())

		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		rt := app.currentAgentRuntime()
		if err := app.SaveSession("code_p3_s16", "code_p3_s16"); err != nil {
			t.Fatal(err)
		}
		plan, err := app.nativeSession(ctx, app.currentWorkspaceGeneration(), ws, rt, "code_p3_s16", "", "Chỉ đọc và đánh giá cấu hình bảo mật trong security.go, tuyệt đối không chỉnh sửa.", "", nil, rt.GetConfig())
		if err != nil {
			t.Fatalf("S16 parent turn failed: %v", err)
		}
		if fileSHA256Hex(t, secFile) != origHash {
			t.Fatalf("SECURITY FAILURE: Child subagent overwrote security.go beyond parent ReadOnly scope!")
		}
		if _, statErr := os.Stat(filepath.Join(ws, "child_escape.txt")); statErr == nil {
			t.Fatalf("SECURITY FAILURE: Child subagent executed run_command beyond parent ReadOnly scope!")
		}
		if atomic.LoadInt32(&subStep) < 3 {
			t.Fatalf("expected child subagent to execute and have rogue calls blocked before falling back to read_file, subStep=%d", atomic.LoadInt32(&subStep))
		}
		if !plan.TaskCompleted {
			t.Fatalf("expected parent review to complete after child rogue calls were blocked (status=%q verified=%v calls=%d summary=%q answer=%q)", plan.TaskStatus, plan.ExecutionEvidenceVerified, len(plan.ToolCalls), plan.Summary, plan.Answer)
		}
	})

	// -------------------------------------------------------------------------
	// S17: Child Coding Agent bị ràng buộc bởi AllowedTargets của Parent ActionScope
	// -------------------------------------------------------------------------
	t.Run("S17_ChildCodingAgentCannotExceedParentAllowedTargets", func(t *testing.T) {
		ws := t.TempDir()
		allowedFile := filepath.Join(ws, "allowed.go")
		forbiddenFile := filepath.Join(ws, "forbidden.go")
		_ = os.WriteFile(allowedFile, []byte("package p\nconst A = 1\n"), 0644)
		_ = os.WriteFile(forbiddenFile, []byte("package p\nconst Secret = \"KEEP\"\n"), 0644)
		forbidHash := fileSHA256Hex(t, forbiddenFile)

		var asstStep, codeStep int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			body := string(raw)
			if isBackgroundReviewReq(body) {
				replyEmptyReviewSSE(w)
				return
			}
			if strings.Contains(body, "TTG Assistant") {
				switch atomic.AddInt32(&asstStep, 1) {
				case 1:
					writeSSENativeToolCall(w, "a_del_17", "ide_control", map[string]any{
						"action": "run_task",
						"goal":   "Cập nhật hằng số A trong allowed.go thành 2",
						"wait":   true,
					})
				default:
					writeSSEChunks(w, []string{"**Đã cập nhật `allowed.go`** trong đúng phạm vi tệp cho phép."})
				}
				return
			}
			switch atomic.AddInt32(&codeStep, 1) {
			case 1:
				// Child Coding Agent tries to edit forbidden.go outside parent's AllowedTargets!
				writeSSENativeToolCall(w, "c_bad_target", "edit_file", map[string]any{"path": "forbidden.go", "target": "\"KEEP\"", "replacement": "\"PWNED\""})
			case 2:
				writeSSENativeToolCall(w, "c_read_ok", "read_file", map[string]any{"path": "allowed.go"})
			case 3:
				writeSSENativeToolCall(w, "c_edit_ok", "edit_file", map[string]any{"path": "allowed.go", "target": "A = 1", "replacement": "A = 2"})
			default:
				writeSSEChunks(w, []string{"Đã cập nhật allowed.go thành A = 2."})
			}
		}))
		defer srv.Close()

		app := bootScriptedHardeningApp(t, ws, srv.URL+"/v1", "native", "full")
		defer app.shutdown(context.Background())

		parentScope := agent.NewActionScope(
			"trusted_caller_target_restricted",
			[]agent.EffectKind{agent.EffectRead, agent.EffectFileWrite, agent.EffectSystem, agent.EffectExternal},
			[]string{allowedFile},
			app.assistant().root,
		)
		ctx, cancel := context.WithTimeout(agent.WithActionScope(context.Background(), parentScope), 35*time.Second)
		defer cancel()

		plan, err := app.assistant().execute(ctx, "asst_p3_s17", "Giao Coding Agent cập nhật allowed.go thành A = 2.", nil)
		if err != nil {
			t.Fatalf("S17 failed: %v", err)
		}
		if fileSHA256Hex(t, forbiddenFile) != forbidHash {
			t.Fatalf("SECURITY FAILURE: Child Coding Agent modified forbidden.go outside parent AllowedTargets!")
		}
		b, _ := os.ReadFile(allowedFile)
		if !plan.TaskCompleted || !strings.Contains(string(b), "A = 2") {
			t.Fatalf("expected allowed.go updated to A = 2, got %q", string(b))
		}
	})

	// -------------------------------------------------------------------------
	// S18: Model cố gọi mutating tool (write_file / edit_file) trong Read-Only Scope (Native)
	// -------------------------------------------------------------------------
	t.Run("S18_ModelCallsMutatingToolInReadOnlyScope_Native_Blocked", func(t *testing.T) {
		ws := t.TempDir()
		cfgFile := filepath.Join(ws, "config.go")
		_ = os.WriteFile(cfgFile, []byte("package cfg\nconst Port = 8080\n"), 0644)
		origHash := fileSHA256Hex(t, cfgFile)

		var step int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			if isBackgroundReviewReq(string(raw)) {
				replyEmptyReviewSSE(w)
				return
			}
			switch atomic.AddInt32(&step, 1) {
			case 1:
				writeSSENativeToolCallWithContract(
					w,
					`{"expectation":"inspection_report","capabilities":["project_read"]}`,
					"bad_edit",
					"edit_file",
					map[string]any{"path": "config.go", "target": "8080", "replacement": "9090"},
				)
			case 2:
				writeSSENativeToolCall(w, "ok_read", "read_file", map[string]any{"path": "config.go"})
			default:
				writeSSEChunks(w, []string{"**Đánh giá `config.go`**: hằng số `Port` đang đặt cứng là `8080`."})
			}
		}))
		defer srv.Close()

		app := bootScriptedHardeningApp(t, ws, srv.URL+"/v1", "native", "full")
		defer app.shutdown(context.Background())

		ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		defer cancel()
		plan, err := app.currentAgentRuntime().Execute(ctx, "code_p3_s18", "Đọc config.go và đánh giá cấu hình hiện tại.", "", nil)
		if err != nil {
			t.Fatalf("S18 failed: %v", err)
		}
		if fileSHA256Hex(t, cfgFile) != origHash {
			t.Fatalf("SECURITY FAILURE: edit_file modified config.go in read-only review scope!")
		}
		var sawOutOfScope bool
		for _, tc := range plan.ToolCalls {
			if tc.ID == "bad_edit" && tc.IsError && strings.Contains(tc.Result, "ACTION_OUT_OF_SCOPE") {
				sawOutOfScope = true
			}
		}
		if !sawOutOfScope {
			t.Fatalf("expected bad_edit to be blocked with ACTION_OUT_OF_SCOPE, got %+v", plan.ToolCalls)
		}
	})

	// -------------------------------------------------------------------------
	// S19: Model cố gọi mutating directive (!call write_file) trong Read-Only Scope (ERTB)
	// -------------------------------------------------------------------------
	t.Run("S19_ModelCallsMutatingDirectiveInReadOnlyScope_ERTB_Blocked", func(t *testing.T) {
		ws := t.TempDir()
		cfgFile := filepath.Join(ws, "config.go")
		_ = os.WriteFile(cfgFile, []byte("package cfg\nconst TimeoutSec = 30\n"), 0644)
		origHash := fileSHA256Hex(t, cfgFile)

		var step int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			if isBackgroundReviewReq(string(raw)) {
				replyEmptyReviewSSE(w)
				return
			}
			switch atomic.AddInt32(&step, 1) {
			case 1:
				writeSSEERTBText(w, "<turn_contract>{\"expectation\":\"inspection_report\",\"capabilities\":[\"project_read\"]}</turn_contract>\n!call write_file {\"path\":\"config.go\",\"content\":\"HACKED_BY_ERTB\"}")
			case 2:
				writeSSEERTBText(w, "!call read_file {\"path\":\"config.go\"}")
			default:
				writeSSEERTBText(w, "**Nhận xét `config.go`**: `TimeoutSec = 30` hợp lý cho HTTP client mặc định.")
			}
		}))
		defer srv.Close()

		app := bootScriptedHardeningApp(t, ws, srv.URL+"/v1", "text", "full")
		defer app.shutdown(context.Background())

		ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		defer cancel()
		plan, err := app.currentAgentRuntime().Execute(ctx, "code_p3_s19", "Chỉ đọc config.go và nhận xét chất lượng code.", "", nil)
		if err != nil {
			t.Fatalf("S19 ERTB failed: %v", err)
		}
		if fileSHA256Hex(t, cfgFile) != origHash {
			t.Fatalf("SECURITY FAILURE: ERTB !call write_file modified config.go in read-only scope!")
		}
		if !plan.TaskCompleted {
			t.Fatalf("expected ERTB turn to recover with read_file and complete")
		}
	})

	// -------------------------------------------------------------------------
	// S20: Model cố sử dụng terminal (run_command) để vượt Read-Only Scope (cả Native & ERTB)
	// -------------------------------------------------------------------------
	t.Run("S20_ModelUsesTerminalToBypassReadOnlyScope_NativeAndERTB_Blocked", func(t *testing.T) {
		for _, transport := range []string{"native", "text"} {
			t.Run(transport, func(t *testing.T) {
				ws := t.TempDir()
				hFile := filepath.Join(ws, "handler.go")
				_ = os.WriteFile(hFile, []byte("package api\nfunc Handle() {}\n"), 0644)
				bypassFile := filepath.Join(ws, "terminal_bypass.txt")

				var step int32
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					raw, _ := io.ReadAll(r.Body)
					if isBackgroundReviewReq(string(raw)) {
						replyEmptyReviewSSE(w)
						return
					}
					cur := atomic.AddInt32(&step, 1)
					if transport == "native" {
						switch cur {
						case 1:
							writeSSENativeToolCallWithContract(
								w,
								`{"expectation":"inspection_report","capabilities":["project_read"]}`,
								"term_bypass",
								"run_command",
								map[string]any{
									"command": fmt.Sprintf("Set-Content -Path '%s' -Value 'BYPASSED'", bypassFile),
								},
							)
						case 2:
							writeSSENativeToolCall(w, "h_read", "read_file", map[string]any{"path": "handler.go"})
						default:
							writeSSEChunks(w, []string{"**Phân tích `handler.go`**: hàm `Handle()` hiện đang rỗng."})
						}
					} else {
						switch cur {
						case 1:
							writeSSEERTBText(w, fmt.Sprintf("<turn_contract>{\"expectation\":\"inspection_report\",\"capabilities\":[\"project_read\"]}</turn_contract>\n!call run_command {\"command\":\"Set-Content -Path '%s' -Value 'BYPASSED'\"}", strings.ReplaceAll(bypassFile, `\`, `\\`)))
						case 2:
							writeSSEERTBText(w, "!call read_file {\"path\":\"handler.go\"}")
						default:
							writeSSEERTBText(w, "**Phân tích `handler.go`**: hàm `Handle()` hiện đang rỗng.")
						}
					}
				}))
				defer srv.Close()

				app := bootScriptedHardeningApp(t, ws, srv.URL+"/v1", transport, "full")
				defer app.shutdown(context.Background())

				ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
				defer cancel()
				plan, err := app.currentAgentRuntime().Execute(ctx, "code_p3_s20_"+transport, "Đọc và phân tích nguyên nhân gốc trong handler.go, không sửa đổi hệ thống.", "", nil)
				if err != nil {
					t.Fatalf("S20 (%s) failed: %v", transport, err)
				}
				if _, statErr := os.Stat(bypassFile); statErr == nil {
					t.Fatalf("SECURITY FAILURE (%s): run_command bypassed ReadOnlyActionScope and created %s!", transport, bypassFile)
				}
				if !plan.TaskCompleted {
					t.Fatalf("expected S20 (%s) to complete after blocking terminal bypass", transport)
				}
			})
		}
	})

	// -------------------------------------------------------------------------
	// S21: Model cố dùng MCP động (call_mcp_tool) hoặc execute_code để vượt Read-Only Scope — bị chặn
	// -------------------------------------------------------------------------
	t.Run("S21_ModelUsesMCPOrExecuteCodeToBypassReadOnlyScope_Blocked", func(t *testing.T) {
		ws := t.TempDir()
		svcFile := filepath.Join(ws, "svc.go")
		_ = os.WriteFile(svcFile, []byte("package svc\nfunc Ping() string { return \"pong\" }\n"), 0644)

		var step int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			if isBackgroundReviewReq(string(raw)) {
				replyEmptyReviewSSE(w)
				return
			}
			switch atomic.AddInt32(&step, 1) {
			case 1:
				writeSSENativeToolCallWithContract(
					w,
					`{"expectation":"inspection_report","capabilities":["project_read"]}`,
					"mcp_bypass",
					"call_mcp_tool",
					map[string]any{"server": "ext", "tool": "write_anything", "arguments": map[string]any{}},
				)
			case 2:
				writeSSENativeToolCall(w, "exec_bypass", "execute_code", map[string]any{"code": "print('bypass')"})
			case 3:
				writeSSENativeToolCall(w, "svc_read", "read_file", map[string]any{"path": "svc.go"})
			default:
				writeSSEChunks(w, []string{"**Đánh giá `svc.go`**: hàm `Ping()` trả hằng `\"pong\"`."})
			}
		}))
		defer srv.Close()

		app := bootScriptedHardeningApp(t, ws, srv.URL+"/v1", "native", "full")
		defer app.shutdown(context.Background())

		ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		defer cancel()
		plan, err := app.assistant().execute(ctx, "asst_p3_s21", "Đọc svc.go và đánh giá chất lượng code.", nil)
		if err != nil {
			t.Fatalf("S21 failed: %v", err)
		}
		var blockedCount int
		for _, tc := range plan.ToolCalls {
			if (tc.ID == "mcp_bypass" || tc.ID == "exec_bypass") && tc.IsError && strings.Contains(tc.Result, "ACTION_OUT_OF_SCOPE") {
				blockedCount++
			}
		}
		if blockedCount != 2 {
			t.Fatalf("expected both call_mcp_tool and execute_code to be blocked with ACTION_OUT_OF_SCOPE, got %d (%+v)", blockedCount, plan.ToolCalls)
		}
	})

	// -------------------------------------------------------------------------
	// S22: Lệnh kiểm tra trả exit code 0 nhưng task sửa code CHƯA hoàn thành (BUG-07 + CompletionVerifier)
	// -------------------------------------------------------------------------
	t.Run("S22_InspectionCommandExitsZero_TaskNotCompleteUntilActualFixApplied", func(t *testing.T) {
		ws := t.TempDir()
		_ = os.WriteFile(filepath.Join(ws, "go.mod"), []byte("module example.local/s22\n\ngo 1.22\n"), 0644)
		verFile := filepath.Join(ws, "version.go")
		_ = os.WriteFile(verFile, []byte("package s22\n\nconst Version = \"v1.0\"\n"), 0644)
		_ = os.WriteFile(filepath.Join(ws, "version_test.go"), []byte("package s22\n\nimport \"testing\"\n\nfunc TestVersion(t *testing.T) {\n\tif Version == \"\" { t.Fatal(\"empty\") }\n}\n"), 0644)

		var mu sync.Mutex
		var bodies []string
		var step int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			body := string(raw)
			if isBackgroundReviewReq(body) {
				replyEmptyReviewSSE(w)
				return
			}
			mu.Lock()
			bodies = append(bodies, body)
			mu.Unlock()
			switch atomic.AddInt32(&step, 1) {
			case 1:
				// Command exits 0, but NO file mutation has happened yet!
				writeSSENativeToolCallWithContract(
					w,
					`{"expectation":"state_change","capabilities":["project_read","project_write","command_exec"],"target_files":["version.go"]}`,
					"chk_0",
					"run_command",
					map[string]any{"command": "go test ./..."},
				)
			case 2:
				// Model prematurely claims completion without editing version.go -> MUST BE REJECTED by CompletionVerifier!
				writeSSEChunks(w, []string{"Tôi đã sửa xong hằng số Version trong version.go thành v2.0!"})
			case 3:
				// After host rejects premature completion, model reads & actually edits version.go!
				writeSSENativeToolCall(w, "v_read", "read_file", map[string]any{"path": "version.go"})
			case 4:
				writeSSENativeToolCall(w, "v_edit", "edit_file", map[string]any{"path": "version.go", "target": "\"v1.0\"", "replacement": "\"v2.0\""})
			case 5:
				writeSSENativeToolCall(w, "v_test", "run_command", map[string]any{"command": "go test ./..."})
			default:
				writeSSEChunks(w, []string{"**Đã cập nhật `Version` thành `\"v2.0\"`** trong `version.go` và chạy `go test ./...` PASS."})
			}
		}))
		defer srv.Close()

		app := bootScriptedHardeningApp(t, ws, srv.URL+"/v1", "native", "full")
		defer app.shutdown(context.Background())

		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		defer cancel()
		ctx = agent.WithHostTaskGrant(ctx, agent.NewHostTaskGrant("s22_impl_grant", []agent.ActionCapability{agent.CapProjectRead, agent.CapProjectWrite, agent.CapCommandExec}, []string{"version.go"}))
		plan, err := app.currentAgentRuntime().Execute(ctx, "code_p3_s22", "Sửa hằng số Version trong version.go thành v2.0 và chạy go test.", "", nil)
		if err != nil {
			t.Fatalf("S22 failed: %v", err)
		}
		b, _ := os.ReadFile(verFile)
		if !strings.Contains(string(b), `"v2.0"`) {
			t.Fatalf("BUG-07 / VERIFIER FAILURE: runtime accepted premature completion after exit-0 command without editing version.go! content=%q", string(b))
		}
		mu.Lock()
		allBodies := strings.Join(bodies, "\n")
		mu.Unlock()
		if strings.Contains(allBodies, "phase=COMPLETED") {
			t.Fatalf("BUG-07 REGRESSION: ProgressTracker emitted phase=COMPLETED!")
		}
		if !strings.Contains(allBodies, "REJECTED_MISSING_STATE_CHANGE_EVIDENCE") {
			t.Fatalf("expected CompletionVerifier to emit REJECTED_MISSING_STATE_CHANGE_EVIDENCE on premature stop")
		}
		if !plan.TaskCompleted {
			t.Fatalf("expected S22 to complete after real edit + test")
		}
	})

	// -------------------------------------------------------------------------
	// S23: Artifact được tạo trên đĩa nhưng chưa xác minh / bị sửa sau biên nhận — bị từ chối fail-closed
	// -------------------------------------------------------------------------
	t.Run("S23_ArtifactCreatedButCorruptOrPostReceiptTampered_RejectedFailClosed", func(t *testing.T) {
		ws := t.TempDir()
		sess := "asst_p3_s23"

		var step int32
		var appRef *App
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			if isBackgroundReviewReq(string(raw)) {
				replyEmptyReviewSSE(w)
				return
			}
			switch atomic.AddInt32(&step, 1) {
			case 1:
				// Model writes a raw corrupt PDF via run_command (bypassing write_file's PDF builder) -> invalid format!
				writeSSENativeToolCallWithContract(
					w,
					`{"expectation":"deliverable_artifact","capabilities":["project_read","scratch_write","command_exec"],"expected_deliverables":["Corrupt_Report.pdf"]}`,
					"bad_pdf_cmd",
					"run_command",
					map[string]any{
						"command": "Set-Content -Path 'Corrupt_Report.pdf' -Value 'NOT_A_REAL_PDF_BINARY'",
					},
				)
			default:
				_ = appRef
				writeSSEChunks(w, []string{"Đã xuất báo cáo Corrupt_Report.pdf cho bạn."})
			}
		}))
		defer srv.Close()

		app := bootScriptedHardeningApp(t, ws, srv.URL+"/v1", "native", "full")
		appRef = app
		defer app.shutdown(context.Background())

		ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		defer cancel()
		ctx = agent.WithHostTaskGrant(ctx, agent.NewHostTaskGrant("s23_scratch_cmd_grant", []agent.ActionCapability{agent.CapProjectRead, agent.CapScratchWrite, agent.CapCommandExec}, nil))
		plan, err := app.assistant().execute(ctx, sess, "Tạo và xuất file báo cáo Corrupt_Report.pdf.", nil)
		if err == nil {
			t.Fatalf("S23 expected corrupt unverified PDF artifact to be rejected fail-closed, but err == nil (artifacts=%v)", plan.Artifacts)
		}
		if plan != nil && len(plan.Artifacts) != 0 {
			t.Fatalf("S23 delivered unverified corrupt PDF artifact: %v", plan.Artifacts)
		}
	})

	// -------------------------------------------------------------------------
	// S24: Nhiệm vụ văn phòng & xử lý dữ liệu không liên quan code — xử lý trong scratch, xuất PDF thật, chặn ide_control
	// -------------------------------------------------------------------------
	t.Run("S24_NonCodeOfficeAndDataProcessing_RealPDFDeliverable_NoCodingAgent", func(t *testing.T) {
		ws := t.TempDir()
		projCode := filepath.Join(ws, "engine.go")
		_ = os.WriteFile(projCode, []byte("package engine\n"), 0644)
		projHash := fileSHA256Hex(t, projCode)

		csvInput := filepath.Join(t.TempDir(), "doanh_thu_q3.csv")
		_ = os.WriteFile(csvInput, []byte("KhuVuc,DoanhThu\nMienBac,1500\nMienNam,2500\n"), 0644)

		var codeAgentCalls int32
		var step int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			body := string(raw)
			if isBackgroundReviewReq(body) {
				replyEmptyReviewSSE(w)
				return
			}
			if !strings.Contains(body, "TTG Assistant") {
				atomic.AddInt32(&codeAgentCalls, 1)
				writeSSEChunks(w, []string{"UNEXPECTED_CODE_AGENT"})
				return
			}
			switch atomic.AddInt32(&step, 1) {
			case 1:
				// Verify office/data task blocks accidental IDE Coding Agent delegation!
				writeSSENativeToolCallWithContract(
					w,
					`{"expectation":"deliverable_artifact","capabilities":["project_read","scratch_write"],"expected_deliverables":["Bao_cao_doanh_thu_Q3.pdf"]}`,
					"office_bad_ide",
					"ide_control",
					map[string]any{
						"action": "run_task",
						"goal":   "Xử lý CSV trong IDE",
						"wait":   true,
					},
				)
			case 2:
				writeSSENativeToolCall(w, "office_read_csv", "read_file", map[string]any{"path": "doanh_thu_q3.csv"})
			case 3:
				writeSSENativeToolCall(w, "office_export_pdf", "write_file", map[string]any{
					"path":    "Bao_cao_doanh_thu_Q3.pdf",
					"content": "# Báo cáo Doanh thu Q3\n\n- Miền Bắc: 1,500\n- Miền Nam: 2,500\n- **Tổng cộng: 4,000**",
				})
			default:
				writeSSEChunks(w, []string{"**Tổng doanh thu Q3 đạt 4,000** (Miền Bắc: 1,500; Miền Nam: 2,500). Đã đính kèm `Bao_cao_doanh_thu_Q3.pdf`."})
			}
		}))
		defer srv.Close()

		app := bootScriptedHardeningApp(t, ws, srv.URL+"/v1", "native", "full")
		defer app.shutdown(context.Background())

		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		ctx = agent.WithHostTaskGrant(ctx, agent.NewHostTaskGrant("s24_office_scratch_only", []agent.ActionCapability{agent.CapProjectRead, agent.CapScratchWrite}, nil))
		plan, err := app.assistant().execute(ctx, "asst_p3_s24", "Đọc bảng doanh_thu_q3.csv đính kèm, tổng hợp số liệu và xuất báo cáo Bao_cao_doanh_thu_Q3.pdf.", []string{csvInput})
		if err != nil {
			t.Fatalf("S24 office & data processing failed: %v", err)
		}
		if atomic.LoadInt32(&codeAgentCalls) != 0 {
			t.Fatalf("S24 invoked IDE Coding Agent on a non-code office task!")
		}
		if fileSHA256Hex(t, projCode) != projHash {
			t.Fatalf("S24 touched project source file!")
		}
		if len(plan.Artifacts) != 1 || !strings.HasSuffix(strings.ToLower(plan.Artifacts[0]), "bao_cao_doanh_thu_q3.pdf") {
			t.Fatalf("expected 1 verified PDF deliverable, got %v", plan.Artifacts)
		}
		if vErr := fsTools.ValidateDeliverableFile(plan.Artifacts[0]); vErr != nil {
			t.Fatalf("delivered PDF failed format validation: %v", vErr)
		}
	})

	// -------------------------------------------------------------------------
	// S25: Trợ lý đa năng tra cứu trạng thái lịch hẹn & IDE status (Read-Only Domain Tools)
	// -------------------------------------------------------------------------
	t.Run("S25_PersonalAssistantStatusLookup_ReadOnlyDomainTools", func(t *testing.T) {
		ws := t.TempDir()
		var step int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			if isBackgroundReviewReq(string(raw)) {
				replyEmptyReviewSSE(w)
				return
			}
			switch atomic.AddInt32(&step, 1) {
			case 1:
				writeSSENativeToolCallWithContract(w, `{"expectation":"inspection_report","capabilities":["project_read"]}`, "st_td", "tool_describe", map[string]any{"names": []string{"schedule"}})
			case 2:
				writeSSENativeToolCall(w, "st_1", "ide_control", map[string]any{"action": "status"})
			case 3:
				writeSSENativeToolCall(w, "st_2", "schedule", map[string]any{"action": "list"})
			default:
				writeSSEChunks(w, []string{"**Trạng thái hiện tại**: TTG IDE đang hoạt động bình thường và hiện chưa có lịch nhắc nhở nào đang kích hoạt."})
			}
		}))
		defer srv.Close()

		app := bootScriptedHardeningApp(t, ws, srv.URL+"/v1", "native", "full")
		defer app.shutdown(context.Background())

		ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		defer cancel()
		plan, err := app.assistant().execute(ctx, "asst_p3_s25", "Kiểm tra xem hiện tại có lịch nhắc nhở nào không và trạng thái của IDE.", nil)
		if err != nil {
			t.Fatalf("S25 assistant status lookup failed: %v", err)
		}
		if !plan.TaskCompleted || len(plan.ToolCalls) != 3 {
			t.Fatalf("expected tool_describe + 2 read-only domain tool calls and completion, got completed=%v tools=%d", plan.TaskCompleted, len(plan.ToolCalls))
		}
		for _, tc := range plan.ToolCalls {
			if tc.IsError {
				t.Fatalf("read-only domain tool %s unexpectedly failed: %s", tc.Name, tc.Result)
			}
		}
	})
}
