package main

import (
	"context"
	"encoding/json"
	"errors"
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
	"unicode/utf8"

	"ttgide/internal/agent"
	"ttgide/internal/capabilities"
	agentTools "ttgide/internal/capabilities/tools/agent"
	fsTools "ttgide/internal/capabilities/tools/fs"
	tfContext "ttgide/internal/context"
	"ttgide/internal/storage/sqlite"
)

// sqliteRuntimeSessionStore wires a real sqlite.DB directly to AgentRuntime as both
// SessionStore and SessionCompactionCASStore for end-to-end restart recovery testing.
type sqliteRuntimeSessionStore struct {
	db *sqlite.DB
	ws string
}

func (s *sqliteRuntimeSessionStore) LoadSessionMessages(sessionID string) ([]agent.StoredSessionMessage, error) {
	rows, err := s.db.GetMessages(sessionID)
	if err != nil {
		return nil, err
	}
	out := make([]agent.StoredSessionMessage, 0, len(rows))
	for _, r := range rows {
		out = append(out, agent.StoredSessionMessage{
			Sender:        r.Sender,
			Content:       r.Content,
			ToolCallsJSON: r.ToolCallsJSON,
		})
	}
	return out, nil
}

func (s *sqliteRuntimeSessionStore) LoadSessionCompaction(sessionID string) (string, error) {
	return s.db.GetSessionCompactionState(sessionID, s.ws)
}

func (s *sqliteRuntimeSessionStore) SaveSessionCompaction(sessionID, stateJSON string) error {
	return s.db.SaveSessionCompactionState(sessionID, s.ws, stateJSON)
}

func (s *sqliteRuntimeSessionStore) LoadSessionCompactionWithRevision(sessionID string) (string, int64, error) {
	return s.db.GetSessionCompactionStateWithRevision(sessionID, s.ws)
}

func (s *sqliteRuntimeSessionStore) SaveSessionCompactionCAS(sessionID, stateJSON string, expectedRev int64) (int64, error) {
	return s.db.SaveSessionCompactionStateCAS(sessionID, s.ws, stateJSON, expectedRev)
}

// =============================================================================
// TASK 1: Structured Task State Freshness (in_progress -> completed / cancelled)
// =============================================================================
func TestPhase6_1_Task1_StructuredTaskFreshness(t *testing.T) {
	ws := t.TempDir()
	memMgr := tfContext.NewMemoryManager(ws)
	ce := tfContext.NewEngine(ws, memMgr)
	cm := capabilities.NewManager()
	rt := agent.NewAgentRuntime(ce, cm, nil, nil)
	sessID := "p61_task_freshness"

	// Seed an initial in_progress todo and trigger compaction state via TodoList + plan
	if _, err := rt.TodoList(sessID, []map[string]any{
		{"id": "t1", "content": "Migrate auth schema", "status": "in_progress"},
		{"id": "t2", "content": "Write regression test", "status": "pending"},
	}, false); err != nil {
		t.Fatalf("TodoList initial: %v", err)
	}
	_ = rt.SupersedeSessionCompactionFact(sessID, "placeholder_init", "Active migration work")
	cs := rt.GetSessionCompactionState(sessID)
	if cs == nil {
		t.Fatalf("expected non-nil CompactionState")
	}

	// Simulate in_progress -> completed for all todos!
	if _, err := rt.TodoList(sessID, []map[string]any{
		{"id": "t1", "content": "Migrate auth schema", "status": "completed"},
		{"id": "t2", "content": "Write regression test", "status": "cancelled"},
	}, false); err != nil {
		t.Fatalf("TodoList transition: %v", err)
	}

	// Build a fresh CompactionState sync via runtime (or direct SyncStructuredTaskState via plan)
	planCompleted := &agent.Plan{
		ID: "p1",
		Steps: []agent.PlanStep{
			{ID: 1, Title: "Step 1", Status: agent.StatusSuccess},
			{ID: 2, Title: "Step 2", Status: agent.StatusFailed},
		},
	}
	cs.PendingWork = []string{"todo[t1](in_progress): Migrate auth schema"} // stale pending!
	cs.SyncStructuredTaskState(nil, planCompleted)
	if len(cs.PendingWork) != 0 {
		t.Fatalf("stale PendingWork was NOT cleared when all plan steps finished/failed: %+v", cs.PendingWork)
	}
	if len(cs.CompletedWork) != 1 || len(cs.CancelledOrFailedWork) != 1 {
		t.Fatalf("expected 1 completed and 1 failed historical step, got completed=%+v cancelled=%+v", cs.CompletedWork, cs.CancelledOrFailedWork)
	}
	rendered := cs.RenderForContext(4096)
	if strings.Contains(rendered, "Structured pending work (active):") {
		t.Fatalf("rendered context must NOT show active pending work when none remain: %s", rendered)
	}
	if !strings.Contains(rendered, "Completed tasks (historical — do not resume):") {
		t.Fatalf("rendered context missing separated historical completed section: %s", rendered)
	}
}

// =============================================================================
// TASK 2: Fact Supersession & Revocation Lifecycle (ActiveObjective & No Resurrection)
// =============================================================================
func TestPhase6_1_Task2_FactSupersessionLifecycle(t *testing.T) {
	cs := &agent.CompactionState{Version: 1, SessionID: "p61_supersede"}
	cs.IngestCompactedMessages("Thiết kế hệ thống dùng PostgreSQL 15", []map[string]any{
		{"role": "user", "content": "Quyết định lưu trữ: dùng PostgreSQL 15 cho auth_migration.go"},
		{"role": "assistant", "content": "Đã ghi nhận dùng PostgreSQL 15 cho auth_migration.go"},
	})
	if !strings.Contains(cs.ActiveObjective, "PostgreSQL 15") {
		t.Fatalf("setup check: expected ActiveObjective to contain PostgreSQL 15, got %q", cs.ActiveObjective)
	}

	// Supersede PostgreSQL 15 -> SQLite WAL mode
	cs.SupersedeFact("PostgreSQL 15", "Chuyển sang SQLite WAL mode")
	if strings.Contains(cs.ActiveObjective, "PostgreSQL 15") {
		t.Fatalf("ActiveObjective still contains superseded fact 'PostgreSQL 15': %q", cs.ActiveObjective)
	}
	if !strings.Contains(cs.ActiveObjective, "SQLite WAL mode") {
		t.Fatalf("ActiveObjective was not updated to replacement: %q", cs.ActiveObjective)
	}
	if !cs.OriginalObjectiveSuperseded {
		t.Fatalf("OriginalObjectiveSuperseded should be true when original goal contained revoked fact")
	}
	rendered := cs.RenderForContext(8192)
	if strings.Contains(rendered, "Original user request (historical): Thiết kế hệ thống dùng PostgreSQL 15") {
		t.Fatalf("superseded OriginalObjective leaked into active render: %s", rendered)
	}
	if strings.Contains(rendered, "Active compacted user topic: Quyết định lưu trữ: dùng PostgreSQL 15") {
		t.Fatalf("superseded ActiveObjective leaked into active render: %s", rendered)
	}

	// Subsequent compaction pass mentioning old text MUST NOT re-activate PostgreSQL 15!
	cs.IngestCompactedMessages("Thiết kế hệ thống dùng PostgreSQL 15", []map[string]any{
		{"role": "user", "content": "Nhắc lại cũ: dùng PostgreSQL 15"},
		{"role": "user", "content": "Kiểm tra tiến độ SQLite WAL mode"},
	})
	if strings.Contains(cs.ActiveObjective, "PostgreSQL 15") {
		t.Fatalf("subsequent compaction resurrected revoked fact in ActiveObjective: %q", cs.ActiveObjective)
	}
	renderedAfter := cs.RenderForContext(8192)
	if strings.Contains(renderedAfter, "[USER_TURN] user: Nhắc lại cũ: dùng PostgreSQL 15") {
		t.Fatalf("subsequent compaction resurrected revoked fact in OmittedTurnDigests: %s", renderedAfter)
	}
}

// =============================================================================
// TASK 3: Production Correction Integration (via AgentRuntime + `memory` tool)
// Note: Uses a local scripted provider to verify production runtime wiring,
//       distinct from live LLM semantic understanding.
// =============================================================================
func TestPhase6_1_Task3_ProductionCorrectionIntegration(t *testing.T) {
	ws := t.TempDir()
	for i := 1; i <= 14; i++ {
		body := fmt.Sprintf("package mod%d\n// %s\n", i, strings.Repeat(fmt.Sprintf("p61_module_%d ", i), 90))
		_ = os.WriteFile(filepath.Join(ws, fmt.Sprintf("mod_%d.go", i)), []byte(body), 0644)
	}

	var (
		mu        sync.Mutex
		phase     = 1
		t3Step    int
		t5Step    int
		turn6Wire string
	)
	writeSSE := func(w http.ResponseWriter, id, text string) {
		w.Header().Set("Content-Type", "text/event-stream")
		chunk, _ := json.Marshal(map[string]any{
			"id":      id,
			"object":  "chat.completion.chunk",
			"choices": []map[string]any{{"index": 0, "delta": map[string]any{"content": text}, "finish_reason": "stop"}},
		})
		_, _ = fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", string(chunk))
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		bodyStr := string(raw)
		mu.Lock()
		cur := phase
		if cur == 6 && turn6Wire == "" {
			turn6Wire = bodyStr
		}
		mu.Unlock()

		switch cur {
		case 1:
			writeSSE(w, "p61_t1", "Sẵn sàng.")
		case 2:
			writeSSE(w, "p61_t2", "Đã ghi nhận dùng PostgreSQL 15 cho auth_migration.go.")
		case 3:
			mu.Lock()
			t3Step++
			step := t3Step
			mu.Unlock()
			if step <= 12 {
				writeSSE(w, fmt.Sprintf("p61_t3_%d", step), fmt.Sprintf(`!call read_file {"path":"mod_%d.go"}`, step))
				return
			}
			writeSSE(w, "p61_t3_done", "Đã đọc 12 module.")
		case 5:
			// Scripted model discloses `memory` via progressive discovery then proposes structured correction (ZERO keyword classifier in host!)
			mu.Lock()
			t5Step++
			step := t5Step
			mu.Unlock()
			if step == 1 {
				writeSSE(w, "p61_t5_desc", `!call tool_describe {"names":["memory"]}`)
				return
			}
			if step == 2 {
				writeSSE(w, "p61_t5_call", `!call memory {"target":"memory","operations":[{"action":"patch","old_text":"PostgreSQL 15","content":"SQLite WAL mode"}]}`)
				return
			}
			writeSSE(w, "p61_t5_done", "Đã cập nhật đề xuất bộ nhớ sang SQLite WAL mode.")
		default:
			writeSSE(w, "p61_t6", "Hiện tại dự án sử dụng SQLite WAL mode.")
		}
	}))
	defer srv.Close()

	memMgr := tfContext.NewMemoryManager(ws)
	ce := tfContext.NewEngine(ws, memMgr)
	cm := capabilities.NewManager()
	fsTools.RegisterFSTools(cm, ws)
	agentTools.RegisterMemoryTool(cm, memMgr)
	rt := agent.NewAgentRuntime(ce, cm, nil, nil)
	rt.SetPermissionMode("full")

	cfg := agent.AgentRuntimeConfig{
		Model:               "synthetic-p61-model",
		BaseURL:             srv.URL + "/v1",
		APIKey:              "synthetic-local-key",
		LocalOnly:           true,
		ERTBCanaryEnabled:   true,
		ERTBToolTransport:   "text",
		TokenLimit:          4096,
		MaxOutputTokens:     512,
		CompactionThreshold: 0.70,
		MaxTurns:            20,
		MaxRepairs:          2,
	}

	sessID := "p61_prod_correction"
	_, _ = rt.ExecuteWithSystemAndConfig(context.Background(), sessID, "System prompt", "Khởi tạo phiên kiểm tra production correction", nil, cfg)

	mu.Lock()
	phase = 2
	mu.Unlock()
	_, _ = rt.ExecuteWithSystemAndConfig(context.Background(), sessID, "System prompt", "Dùng PostgreSQL 15 cho auth_migration.go", nil, cfg)

	mu.Lock()
	phase = 3
	mu.Unlock()
	if _, err := rt.ExecuteWithSystemAndConfig(context.Background(), sessID, "System prompt", "Đọc mod_1.go đến mod_12.go", nil, cfg); err != nil {
		t.Fatalf("Turn 3 failed: %v", err)
	}

	// Turn 5a: WITHOUT host authorization, a model `memory` tool call creates ONLY an UNVERIFIED proposal
	// and MUST NOT mutate CompactionState (Prerequisite A: Proposal != committed mutation)!
	mu.Lock()
	phase = 5
	t5Step = 0
	mu.Unlock()
	cfgBig := cfg
	cfgBig.TokenLimit = 64000
	memGrantCtx := agent.WithHostTaskGrant(context.Background(), agent.NewHostTaskGrant("t5_mem", []agent.ActionCapability{agent.CapProjectRead, agent.CapScratchWrite, agent.CapProjectWrite, agent.CapCommandExec, agent.CapExternalMutation}, nil))
	if _, err := rt.ExecuteWithSystemAndConfig(memGrantCtx, sessID, "System prompt", "Đề xuất đổi sang SQLite WAL mode (chưa cấp quyền host)", nil, cfgBig); err != nil {
		t.Fatalf("Turn 5a failed: %v", err)
	}
	csUnauth := rt.GetSessionCompactionState(sessID)
	if csUnauth == nil || len(csUnauth.SupersededFacts) > 0 || len(csUnauth.RevokedFactKeys) > 0 {
		t.Fatalf("unauthorized model memory proposal must NOT mutate CompactionState: %+v", csUnauth)
	}

	// Turn 5b: WITH host-authorized SessionCorrectionGrant bound strictly to the proposed candidate,
	// session, workspace, revision, and action, the structured `memory` tool supersedes PostgreSQL 15!
	cands, cErr := memMgr.MemoryCandidates()
	if cErr != nil || len(cands) == 0 {
		t.Fatalf("expected Turn 5a to create a memory candidate before host authorization: err=%v count=%d", cErr, len(cands))
	}
	grant, gErr := agent.NewSessionCorrectionGrant(sessID, ws, cands[0].ID, cands[0].ID, csUnauth.Revision, "correct", 5*time.Minute)
	if gErr != nil {
		t.Fatalf("NewSessionCorrectionGrant: %v", gErr)
	}
	mu.Lock()
	phase = 5
	t5Step = 0
	mu.Unlock()
	authCtx := agent.WithAuthorizedSessionCorrectionGrant(memGrantCtx, grant)
	if _, err := rt.ExecuteWithSystemAndConfig(authCtx, sessID, "System prompt", "Cập nhật cấu trúc lưu trữ sang SQLite WAL mode thay cho PostgreSQL 15", nil, cfgBig); err != nil {
		t.Fatalf("Turn 5b failed: %v", err)
	}

	// Turn 6: Verify real HTTP wire payload reflects SQLite WAL mode and NOT stale ActiveObjective
	mu.Lock()
	phase = 6
	mu.Unlock()
	if _, err := rt.ExecuteWithSystemAndConfig(context.Background(), sessID, "System prompt", "Xác nhận cơ sở dữ liệu đang hoạt động", nil, cfgBig); err != nil {
		t.Fatalf("Turn 6 failed: %v", err)
	}

	cs := rt.GetSessionCompactionState(sessID)
	if cs == nil || strings.Contains(cs.ActiveObjective, "PostgreSQL 15") {
		t.Fatalf("production memory tool failed to demote stale ActiveObjective: %+v", cs)
	}
	mu.Lock()
	t6W := turn6Wire
	mu.Unlock()
	if !strings.Contains(t6W, "SQLite WAL mode") {
		t.Fatalf("Turn 6 wire payload missing SQLite WAL mode after production correction")
	}
	if strings.Contains(t6W, "Active compacted user topic: Dùng PostgreSQL 15") {
		t.Fatalf("Turn 6 wire payload still shows superseded PostgreSQL 15 as active topic")
	}
	if dir := phase6ExportDir(); dir != "" {
		wireDir := filepath.Join(dir, "REAL_WIRE_PAYLOAD_CAPTURES")
		_ = os.MkdirAll(wireDir, 0755)
		_ = os.WriteFile(filepath.Join(wireDir, "04_production_memory_correction_turn6_wire.json"), []byte(t6W), 0644)
	}
}

// =============================================================================
// TASK 4: Persistence CAS Concurrency, Workspace Ownership & Atomic Memory Save
// =============================================================================
func TestPhase6_1_Task4_ConcurrencyCASAndOwnership(t *testing.T) {
	wsA := t.TempDir()
	wsB := t.TempDir()
	dbPath := filepath.Join(t.TempDir(), "p61_cas.db")
	db, err := sqlite.Open(dbPath)
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	defer db.Close()

	// 1. SaveSessionWithParent MUST reject workspace ownership hijacking!
	if err := db.SaveSessionWithParent("sess_owned_A", "Title A", wsA, ""); err != nil {
		t.Fatalf("SaveSessionWithParent wsA: %v", err)
	}
	if err := db.SaveSessionWithParent("sess_owned_A", "Hijacked", wsB, ""); !errors.Is(err, sqlite.ErrSessionWorkspaceMismatch) {
		t.Fatalf("expected ErrSessionWorkspaceMismatch on cross-workspace upsert, got: %v", err)
	}

	// 2. SaveSessionCompactionStateCAS MUST reject cross-workspace write (NEVER silent nil on 0 rows!)
	if _, err := db.SaveSessionCompactionStateCAS("sess_owned_A", wsB, `{"version":1}`, -1); !errors.Is(err, sqlite.ErrSessionWorkspaceMismatch) {
		t.Fatalf("expected ErrSessionWorkspaceMismatch on cross-workspace compaction save, got: %v", err)
	}

	// 3. Stale snapshot overwrite after revocation MUST fail with ErrCompactionRevisionConflict!
	rev1, err := db.SaveSessionCompactionStateCAS("sess_owned_A", wsA, `{"version":1,"active_objective":"PostgreSQL 15"}`, 0)
	if err != nil || rev1 != 1 {
		t.Fatalf("initial CAS save failed: rev=%d err=%v", rev1, err)
	}
	rev2, err := db.SaveSessionCompactionStateCAS("sess_owned_A", wsA, `{"version":1,"active_objective":"SQLite WAL","revoked_fact_keys":["postgresql 15"]}`, rev1)
	if err != nil || rev2 != 2 {
		t.Fatalf("revocation CAS save failed: rev=%d err=%v", rev2, err)
	}
	// Stale writer using rev1 attempts to overwrite rev2 -> MUST FAIL!
	if _, err := db.SaveSessionCompactionStateCAS("sess_owned_A", wsA, `{"version":1,"active_objective":"PostgreSQL 15"}`, rev1); !errors.Is(err, sqlite.ErrCompactionRevisionConflict) {
		t.Fatalf("stale snapshot overwrite MUST fail with ErrCompactionRevisionConflict, got: %v", err)
	}

	// 4. Concurrent CAS contention: 10 goroutines race at rev2 -> EXACTLY 1 succeeds, 9 fail with conflict!
	var winners int64
	var conflicts int64
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			payload := fmt.Sprintf(`{"version":1,"active_objective":"winner_%d"}`, idx)
			_, cErr := db.SaveSessionCompactionStateCAS("sess_owned_A", wsA, payload, rev2)
			if cErr == nil {
				atomic.AddInt64(&winners, 1)
			} else if errors.Is(cErr, sqlite.ErrCompactionRevisionConflict) {
				atomic.AddInt64(&conflicts, 1)
			} else {
				t.Errorf("unexpected error in CAS race: %v", cErr)
			}
		}(i)
	}
	wg.Wait()
	if winners != 1 || conflicts != 9 {
		t.Fatalf("expected exactly 1 CAS winner and 9 conflicts, got winners=%d conflicts=%d", winners, conflicts)
	}

	// 5. MemoryManager.Save atomic persistence: zero leftover temp files and NO silent fallback when target is a directory!
	memDir := t.TempDir()
	badTarget := filepath.Join(memDir, ".ttgide", "memory.json")
	_ = os.MkdirAll(badTarget, 0700) // make memory.json a directory so atomic rename MUST fail
	badMgr := tfContext.NewMemoryManager(memDir)
	if err := badMgr.AddLesson("Should fail atomically without silent overwrite"); err == nil {
		t.Fatalf("expected atomic Save to return error when target is a directory")
	}
	entries, _ := os.ReadDir(filepath.Join(memDir, ".ttgide"))
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".tmp") {
			t.Fatalf("temp file leaked after failed atomic write: %s", e.Name())
		}
	}
}

// =============================================================================
// TASK 5: Real Restart & Interruption Recovery (Runtime #1 -> Close -> Runtime #2)
// =============================================================================
func TestPhase6_1_Task5_RealRestartAndInterruptionRecovery(t *testing.T) {
	ws := t.TempDir()
	sessDir := t.TempDir()
	dbPath := filepath.Join(t.TempDir(), "p61_restart.db")
	for i := 1; i <= 14; i++ {
		body := fmt.Sprintf("package rmod%d\n// %s\n", i, strings.Repeat(fmt.Sprintf("restart_mod_%d ", i), 90))
		_ = os.WriteFile(filepath.Join(ws, fmt.Sprintf("rmod_%d.go", i)), []byte(body), 0644)
	}

	var (
		mu         sync.Mutex
		phase      = 1
		t3Step     int
		restartWir string
	)
	writeSSE := func(w http.ResponseWriter, id, text string) {
		w.Header().Set("Content-Type", "text/event-stream")
		chunk, _ := json.Marshal(map[string]any{
			"id":      id,
			"object":  "chat.completion.chunk",
			"choices": []map[string]any{{"index": 0, "delta": map[string]any{"content": text}, "finish_reason": "stop"}},
		})
		_, _ = fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", string(chunk))
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		bodyStr := string(raw)
		mu.Lock()
		cur := phase
		if cur == 5 && restartWir == "" {
			restartWir = bodyStr
		}
		mu.Unlock()

		switch cur {
		case 1:
			writeSSE(w, "r_t1", "Sẵn sàng kiểm thử restart.")
		case 2:
			writeSSE(w, "r_t2", "Đã lưu fact restart_anchor.go và task_restart_777.")
		case 3:
			mu.Lock()
			t3Step++
			step := t3Step
			mu.Unlock()
			if step <= 12 {
				writeSSE(w, fmt.Sprintf("r_t3_%d", step), fmt.Sprintf(`!call read_file {"path":"rmod_%d.go"}`, step))
				return
			}
			writeSSE(w, "r_t3_done", "Đã đọc xong 12 module.")
		case 4:
			// Simulate slow provider while caller cancels context!
			select {
			case <-r.Context().Done():
				return
			case <-time.After(3 * time.Second):
				writeSSE(w, "r_t4_late", "Too late")
			}
		default:
			writeSSE(w, "r_t5", "Chào bạn! Đã khôi phục ngữ cảnh sau khi khởi động lại.")
		}
	}))
	defer srv.Close()

	// --- PROCESS 1: Run compaction, complete todo, then cancel Turn 4 ---
	db1, err := sqlite.Open(dbPath)
	if err != nil {
		t.Fatalf("open db1: %v", err)
	}
	sessID := "p61_restart_sess"
	_ = db1.SaveSession(sessID, "Restart Recovery Session", ws)
	_ = db1.SaveMessage("m1", sessID, "user", "Bắt đầu phiên restart", "")
	_ = db1.SaveMessage("m2", sessID, "assistant", "Sẵn sàng kiểm thử restart.", "")
	_ = db1.SaveMessage("m3", sessID, "user", "Fact quan trọng: restart_anchor.go với mã task_restart_777", "")
	_ = db1.SaveMessage("m4", sessID, "assistant", "Đã lưu fact restart_anchor.go và task_restart_777.", "")

	mem1 := tfContext.NewMemoryManager(ws)
	ce1 := tfContext.NewEngine(ws, mem1)
	cm1 := capabilities.NewManager()
	fsTools.RegisterFSTools(cm1, ws)
	rt1 := agent.NewAgentRuntime(ce1, cm1, nil, nil)
	rt1.SetPermissionMode("full")
	rt1.SetSessionStore(&sqliteRuntimeSessionStore{db: db1, ws: ws})

	cfg := agent.AgentRuntimeConfig{
		Model:               "synthetic-p61-restart",
		BaseURL:             srv.URL + "/v1",
		APIKey:              "synthetic-local-key",
		LocalOnly:           true,
		ERTBCanaryEnabled:   true,
		ERTBToolTransport:   "text",
		SessionDir:          sessDir,
		TokenLimit:          4096,
		MaxOutputTokens:     512,
		CompactionThreshold: 0.70,
		MaxTurns:            20,
		MaxRepairs:          2,
	}

	_, _ = rt1.ExecuteWithSystemAndConfig(context.Background(), sessID, "System prompt", "Bắt đầu phiên restart", nil, cfg)
	mu.Lock()
	phase = 2
	mu.Unlock()
	_, _ = rt1.ExecuteWithSystemAndConfig(context.Background(), sessID, "System prompt", "Fact quan trọng: restart_anchor.go với mã task_restart_777", nil, cfg)
	// Add a todo and mark it completed BEFORE compaction so it must NOT resurrect as pending!
	_, _ = rt1.TodoList(sessID, []map[string]any{{"id": "todo_done", "content": "Finished task", "status": "completed"}}, false)

	mu.Lock()
	phase = 3
	mu.Unlock()
	if _, err := rt1.ExecuteWithSystemAndConfig(context.Background(), sessID, "System prompt", "Đọc rmod_1.go đến rmod_12.go", nil, cfg); err != nil {
		t.Fatalf("Turn 3 failed: %v", err)
	}

	// Cancel Turn 4 mid-flight!
	mu.Lock()
	phase = 4
	mu.Unlock()
	cancelCtx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	_, _ = rt1.ExecuteWithSystemAndConfig(cancelCtx, sessID, "System prompt", "Tác vụ dài bị hủy giữa chừng", nil, cfg)
	cancel()
	// Persist interrupted marker in DB as host does on cancel
	_ = db1.SaveMessage("m_stop", sessID, "system", "Interrupted", `{"interrupted":true}`)

	// Close DB 1 and discard Runtime 1 (full application restart!)
	_ = db1.Close()

	// --- PROCESS 2: Open fresh DB 2 & fresh AgentRuntime 2 ---
	db2, err := sqlite.Open(dbPath)
	if err != nil {
		t.Fatalf("open db2: %v", err)
	}
	defer db2.Close()

	mem2 := tfContext.NewMemoryManager(ws)
	ce2 := tfContext.NewEngine(ws, mem2)
	cm2 := capabilities.NewManager()
	fsTools.RegisterFSTools(cm2, ws)
	rt2 := agent.NewAgentRuntime(ce2, cm2, nil, nil)
	rt2.SetPermissionMode("full")
	rt2.SetSessionStore(&sqliteRuntimeSessionStore{db: db2, ws: ws})

	mu.Lock()
	phase = 5
	mu.Unlock()
	cfgBig := cfg
	cfgBig.TokenLimit = 64000
	if _, err := rt2.ExecuteWithSystemAndConfig(context.Background(), sessID, "System prompt", "Xin chào sau khi khởi động lại", nil, cfgBig); err != nil {
		t.Fatalf("Turn 5 after restart failed: %v", err)
	}

	mu.Lock()
	rw := restartWir
	mu.Unlock()
	for _, want := range []string{"[COMPACTED CONTEXT SUMMARY]", "restart_anchor.go", "task_restart_777", agent.InterruptedTurnNotice} {
		if !strings.Contains(rw, want) {
			t.Errorf("post-restart HTTP wire payload missing %q", want)
		}
	}
	if strings.Contains(rw, "Structured pending work (active):") {
		t.Errorf("completed todo falsely resurrected as active PendingWork after restart!")
	}
	if dir := phase6ExportDir(); dir != "" {
		wireDir := filepath.Join(dir, "REAL_WIRE_PAYLOAD_CAPTURES")
		_ = os.MkdirAll(wireDir, 0755)
		_ = os.WriteFile(filepath.Join(wireDir, "05_real_restart_recovery_turn5_wire.json"), []byte(rw), 0644)
	}
}

// =============================================================================
// TASK 6: Honest Long-Horizon Memory Benchmark (30 / 100 / 500 / 1000 Turns + Holdouts)
// =============================================================================
func TestPhase6_1_Task6_HonestLongHorizonBenchmark1000Turns(t *testing.T) {
	type honestBenchRow struct {
		Scenario                    string  `json:"scenario"`
		Turns                       int     `json:"turns"`
		RawHistoryBytes             int     `json:"rawHistoryBytes"`
		ContextBytesAfter           int     `json:"contextBytesAfter"`
		EstimatedTokensAfter        int     `json:"estimatedTokensAfter"`
		CompactionCount             int     `json:"compactionCount"`
		HoldoutFactsPlanted          int     `json:"holdoutFactsPlanted"`
		IdentifierRetentionInSummary int     `json:"identifierRetentionInSummary"`
		FactValueRetentionInSummary  int     `json:"factValueRetentionInSummary"`
		MissingFactValuesFromSummary int     `json:"missingFactValuesFromSummary"`
		HoldoutRetrievalAccuracyFTS  float64 `json:"holdoutRetrievalAccuracyFts5"`
		SupersededFactExcluded      bool    `json:"supersededFactExcluded"`
		StalePendingTasks           int     `json:"stalePendingTasks"`
		MemoryStorageBytes          int     `json:"memoryStorageBytes"`
		UnicodeUTF8Valid            bool    `json:"unicodeUtf8Valid"`
		ActualLatencyMS             int64   `json:"actualLatencyMs"`
	}

	var rows []honestBenchRow
	for _, totalTurns := range []int{30, 100, 500, 1000} {
		start := time.Now()
		ws := t.TempDir()
		dbPath := filepath.Join(t.TempDir(), fmt.Sprintf("bench_%d.db", totalTurns))
		db, err := sqlite.Open(dbPath)
		if err != nil {
			t.Fatalf("sqlite.Open bench %d: %v", totalTurns, err)
		}
		sessID := fmt.Sprintf("bench_sess_%d", totalTurns)
		_ = db.SaveSession(sessID, "Benchmark", ws)

		// Plant 4 distinct holdout facts at Turn 2, 25%, 50%, 75% (NOT just Turn 1!)
		holdoutPositions := map[int]struct {
			file string
			id   string
			fact string
		}{
			2:                  {"holdout_early.go", "task_holdout_001", "EarlyHoldoutAlpha"},
			totalTurns / 4:     {"holdout_q1.go", "task_holdout_002", "QuarterOneHoldoutBeta"},
			totalTurns / 2:     {"holdout_mid.go", "task_holdout_003", "MidpointHoldoutGamma"},
			(totalTurns * 3) / 4: {"holdout_late.go", "task_holdout_004", "LateQuarterHoldoutDelta"},
		}
		supersededTurn := totalTurns / 3

		ch := &agent.ContextHistory{}
		ch.Add(map[string]any{"role": "system", "content": "Canonical System Prompt"})
		ch.Add(map[string]any{"role": "user", "content": "Mục tiêu chung: vận hành hệ thống bộ nhớ dài hạn tiếng Việt ổn định"})

		rawBytes := 0
		for turn := 1; turn <= totalTurns; turn++ {
			var uText string
			if h, ok := holdoutPositions[turn]; ok {
				uText = fmt.Sprintf("Lượt %d holdout: tệp %s mã %s giá trị %s", turn, h.file, h.id, h.fact)
			} else if turn == supersededTurn {
				uText = fmt.Sprintf("Lượt %d: tạm dùng LegacyOracleDB99 cho bước thử nghiệm", turn)
			} else {
				uText = fmt.Sprintf("Lượt %d: xử lý dữ liệu thông thường tiếng Việt %s", turn, strings.Repeat("noi_dung_luot ", 8))
			}
			aText := fmt.Sprintf("Đã xử lý xong lượt %d %s", turn, strings.Repeat("phan_hoi_chi_tiet ", 10))
			uMsg := map[string]any{"role": "user", "content": uText}
			aMsg := map[string]any{"role": "assistant", "content": aText}
			bU, _ := json.Marshal(uMsg)
			bA, _ := json.Marshal(aMsg)
			rawBytes += len(bU) + len(bA)

			ch.Add(uMsg)
			ch.Add(aMsg)
			_ = db.SaveMessage(fmt.Sprintf("u_%d", turn), sessID, "user", uText, "")
			_ = db.SaveMessage(fmt.Sprintf("a_%d", turn), sessID, "assistant", aText, "")

			ch.CompactForRequest(6000, 512, 0.70, nil)
			if turn == supersededTurn+2 {
				if cs := ch.CompactionState(); cs != nil {
					cs.SupersedeFact("LegacyOracleDB99", "Dùng SQLite WAL chuẩn hóa")
					ch.SetCompactionState(cs)
				}
			}
		}

		// Sync completed task -> verify zero stale pending tasks
		cs := ch.CompactionState()
		if cs != nil {
			cs.SyncStructuredTaskState(nil, &agent.Plan{
				Steps: []agent.PlanStep{{ID: 1, Title: "Completed benchmark step", Status: agent.StatusSuccess}},
			})
			_ = db.SaveSessionCompactionState(sessID, ws, cs.MarshalJSONString())
		}

		rendered := ""
		memStorageBytes := 0
		stalePending := 0
		supersededExcluded := true
		if cs != nil {
			rendered = cs.RenderForContext(8192)
			memStorageBytes = len(cs.MarshalJSONString())
			stalePending = len(cs.PendingWork)
			supersededExcluded = !strings.Contains(cs.ActiveObjective, "LegacyOracleDB99")
		}

		// Honestly separate identifier retention (file+ID), exact fact-value retention, and FTS5 recovery!
		idRetained := 0
		valRetained := 0
		ftsRecovered := 0
		for _, h := range holdoutPositions {
			if strings.Contains(rendered, h.file) && strings.Contains(rendered, h.id) {
				idRetained++
			}
			if strings.Contains(rendered, h.fact) {
				valRetained++
			}
			hits, _ := db.RecallSession(context.Background(), ws, sessID, h.fact+" "+h.id)
			for _, hit := range hits {
				if strings.Contains(hit.Content, h.fact) {
					ftsRecovered++
					break
				}
			}
		}

		ctxBytesAfter := 0
		for _, m := range ch.Messages() {
			mb, _ := json.Marshal(m)
			ctxBytesAfter += len(mb)
		}

		row := honestBenchRow{
			Scenario:                     fmt.Sprintf("honest_holdout_%d_turns", totalTurns),
			Turns:                        totalTurns,
			RawHistoryBytes:              rawBytes,
			ContextBytesAfter:            ctxBytesAfter,
			EstimatedTokensAfter:         ch.EstimateTokens(),
			CompactionCount:              ch.LastCompactionStats().CompactionCount,
			HoldoutFactsPlanted:          len(holdoutPositions),
			IdentifierRetentionInSummary: idRetained,
			FactValueRetentionInSummary:  valRetained,
			MissingFactValuesFromSummary: len(holdoutPositions) - valRetained,
			HoldoutRetrievalAccuracyFTS:  float64(ftsRecovered) / float64(len(holdoutPositions)),
			SupersededFactExcluded:      supersededExcluded,
			StalePendingTasks:           stalePending,
			MemoryStorageBytes:          memStorageBytes,
			UnicodeUTF8Valid:            utf8.ValidString(rendered),
			ActualLatencyMS:             time.Since(start).Milliseconds(),
		}
		if !row.UnicodeUTF8Valid || !row.SupersededFactExcluded || row.StalePendingTasks != 0 || row.HoldoutRetrievalAccuracyFTS < 1.0 {
			t.Errorf("honest benchmark %s failed invariants: %+v", row.Scenario, row)
		}
		rows = append(rows, row)
		_ = db.Close()
	}

	writePhase6ArtifactJSON(t, "HONEST_MEMORY_BENCHMARK_1000.json", map[string]any{
		"generatedAt": time.Now().UTC().Format(time.RFC3339),
		"note":        "Measures multi-position holdout facts (Turn 2, 25%, 50%, 75%) honestly separating compaction-summary retention vs SQLite FTS5/BM25 recovery.",
		"benchmarks":  rows,
	})
}
