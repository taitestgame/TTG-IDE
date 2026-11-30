package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ttgide/internal/capabilities"
	tfContext "ttgide/internal/context"
)

type atomicRestoreMockStore struct {
	mu             sync.Mutex
	messages       map[string][]StoredSessionMessage
	compactionJSON map[string]string
	compactionRev  map[string]int64
	compactionErr  error
	messagesErr    error
	loadDelay      time.Duration
	loadCalls      atomic.Int32
	compLoadCalls  atomic.Int32
}

func (s *atomicRestoreMockStore) LoadSessionMessages(sessionID string) ([]StoredSessionMessage, error) {
	s.loadCalls.Add(1)
	if s.loadDelay > 0 {
		time.Sleep(s.loadDelay)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.messagesErr != nil {
		return nil, s.messagesErr
	}
	return append([]StoredSessionMessage(nil), s.messages[sessionID]...), nil
}

var _ SessionCompactionCASStore = (*atomicRestoreMockStore)(nil)

func (s *atomicRestoreMockStore) LoadSessionCompaction(sessionID string) (string, error) {
	raw, _, err := s.LoadSessionCompactionWithRevision(sessionID)
	return raw, err
}

func (s *atomicRestoreMockStore) SaveSessionCompaction(sessionID, stateJSON string) error {
	_, err := s.SaveSessionCompactionCAS(sessionID, stateJSON, -1)
	return err
}

func (s *atomicRestoreMockStore) LoadSessionCompactionWithRevision(sessionID string) (string, int64, error) {
	s.compLoadCalls.Add(1)
	if s.loadDelay > 0 {
		time.Sleep(s.loadDelay)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.compactionErr != nil {
		return "", 0, s.compactionErr
	}
	return s.compactionJSON[sessionID], s.compactionRev[sessionID], nil
}

func (s *atomicRestoreMockStore) SaveSessionCompactionCAS(sessionID, stateJSON string, expectedRev int64) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur := s.compactionRev[sessionID]
	if expectedRev >= 0 && cur != expectedRev {
		return cur, fmt.Errorf("cas conflict")
	}
	next := cur + 1
	if s.compactionJSON == nil {
		s.compactionJSON = make(map[string]string)
	}
	if s.compactionRev == nil {
		s.compactionRev = make(map[string]int64)
	}
	s.compactionJSON[sessionID] = stateJSON
	s.compactionRev[sessionID] = next
	return next, nil
}

func newTestRestoreRuntime(t *testing.T, baseURL string, store SessionStore) *AgentRuntime {
	t.Helper()
	ws := t.TempDir()
	mm := tfContext.NewMemoryManager(ws)
	ce := tfContext.NewEngine(ws, mm)
	cm := capabilities.NewManager()
	rt := NewAgentRuntime(ce, cm, nil, nil)
	rt.SetSessionStore(store)
	rt.SetPermissionMode("full")
	cfg := DefaultAgentRuntimeConfig()
	cfg.Model = "scripted-restore-test"
	cfg.BaseURL = baseURL
	cfg.APIKey = "local-test-key"
	cfg.LocalOnly = true
	cfg.ERTBToolTransport = "native"
	cfg.MaxTurns = 4
	cfg.MaxRepairs = 0
	cfg.AutoRecoveryCycles = 0
	rt.SetConfig(cfg)
	return rt
}

func writeSimpleSSEResponse(w http.ResponseWriter, text string) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	chunk, _ := json.Marshal(map[string]any{
		"id":      "chatcmpl-restore",
		"object":  "chat.completion.chunk",
		"created": time.Now().Unix(),
		"model":   "scripted-restore-test",
		"choices": []map[string]any{{
			"index":         0,
			"delta":         map[string]any{"role": "assistant", "content": text},
			"finish_reason": "stop",
		}},
	})
	_, _ = fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", string(chunk))
}

func seedMessagesWithSecretPlanAndTodo(secretTok, keepTok string) []StoredSessionMessage {
	planBlob, _ := json.Marshal(map[string]any{
		"plan": &Plan{
			Goal:           "Audit security boundary",
			Summary:        "Verify transactional restore",
			ApprovalStatus: PlanApprovalDraft,
		},
		"toolCalls": []ToolCall{{
			ID:   "tc_todo_1",
			Name: "todo_list",
			Arguments: map[string]any{
				"todos": []map[string]any{
					{"id": "t1", "content": "Verify restore atomicity", "status": "in_progress"},
				},
			},
		}},
		"files": []string{"internal/agent/session.go"},
	})
	return []StoredSessionMessage{
		{ID: "msg_secret_1", Sender: "user", Content: "Confidential credential token: " + secretTok},
		{ID: "msg_secret_2", Sender: "assistant", Content: "Acknowledged " + secretTok, ToolCallsJSON: string(planBlob)},
		{ID: "msg_keep_3", Sender: "user", Content: "Active non-revoked configuration: " + keepTok},
		{ID: "msg_keep_4", Sender: "assistant", Content: "Confirmed active config: " + keepTok},
	}
}

func TestRestoreSessionFromStore_P0_AtomicityAndSecurity(t *testing.T) {
	const (
		secretTok = "P0_REVOKED_SECRET_TOKEN_99182"
		keepTok   = "P0_VALID_ACTIVE_CONFIG_44210"
	)

	// A. Corrupt State — Repeated Retry
	t.Run("A_CorruptState_RepeatedRetry_ZeroPartialCommitAndZeroProviderDispatch", func(t *testing.T) {
		corruptCases := []struct {
			name string
			raw  string
		}{
			{"malformed_json", "{corrupt_json"},
			{"literal_null", "null"},
			{"revocation_with_zero_revision", `{"version":1,"revision":0,"revoked_message_ids":["msg_secret_1"]}`},
			{"wrong_session_id", `{"version":1,"session_id":"other_session","revision":2,"revoked_message_ids":["msg_secret_1"]}`},
			{"active_fact_conflicts_with_revoked_fact_id", `{"version":1,"session_id":"sess_corrupt","revision":2,"revoked_fact_ids":["f1"],"architectural_decisions":[{"id":"f1","summary":"leaked","state":"active"}]}`},
		}

		for _, tc := range corruptCases {
			t.Run(tc.name, func(t *testing.T) {
				var upstreamHits atomic.Int32
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					upstreamHits.Add(1)
					writeSimpleSSEResponse(w, "SHOULD_NEVER_BE_CALLED")
				}))
				defer srv.Close()

				sessID := "sess_corrupt"
				store := &atomicRestoreMockStore{
					messages:       map[string][]StoredSessionMessage{sessID: seedMessagesWithSecretPlanAndTodo(secretTok, keepTok)},
					compactionJSON: map[string]string{sessID: tc.raw},
					compactionRev:  map[string]int64{sessID: 2},
				}
				rt := newTestRestoreRuntime(t, srv.URL+"/v1", store)

				// Retry 1 and Retry 2 (and Retry 3) on the SAME AgentRuntime MUST all fail-closed.
				for attempt := 1; attempt <= 3; attempt++ {
					_, err := rt.ExecuteWithSystem(context.Background(), sessID, "", fmt.Sprintf("Attempt %d: inspect config", attempt), nil)
					if err == nil || !strings.Contains(err.Error(), "REVOCATION_STATE_CORRUPT") {
						t.Fatalf("attempt %d: expected REVOCATION_STATE_CORRUPT, got err=%v", attempt, err)
					}
					if rt.HasSessionHistory(sessID) {
						t.Fatalf("attempt %d: P0 VIOLATION: partial history leaked into RAM after failed restore!", attempt)
					}
					snap := rt.SnapshotSession(sessID)
					if len(snap.Messages) != 0 || snap.Plan != nil || len(snap.TouchedFiles) != 0 {
						t.Fatalf("attempt %d: P0 VIOLATION: partial session state committed to RAM: msgs=%d plan=%v files=%d", attempt, len(snap.Messages), snap.Plan, len(snap.TouchedFiles))
					}
					if rt.GetSessionCompactionState(sessID) != nil {
						t.Fatalf("attempt %d: P0 VIOLATION: partial compaction state present in RAM", attempt)
					}
					if todos := rt.sessions.todoItems(sessID); len(todos) != 0 {
						t.Fatalf("attempt %d: P0 VIOLATION: partial todos committed to RAM: %+v", attempt, todos)
					}
				}
				if hits := upstreamHits.Load(); hits != 0 {
					t.Fatalf("P0 VIOLATION: provider received %d requests despite corrupt revocation state", hits)
				}
				// Verify durable store history was never deleted.
				if len(store.messages[sessID]) != 4 {
					t.Fatalf("durable store messages must not be deleted, got %d", len(store.messages[sessID]))
				}
			})
		}
	})

	// B. Unreadable State — Repeated Retry (3+ attempts, 0 provider requests)
	t.Run("B_UnreadableState_RepeatedRetry_AtLeast3Times_ZeroProviderRequests", func(t *testing.T) {
		var upstreamHits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			upstreamHits.Add(1)
			writeSimpleSSEResponse(w, "SHOULD_NEVER_BE_CALLED")
		}))
		defer srv.Close()

		sessID := "sess_unreadable"
		store := &atomicRestoreMockStore{
			messages:      map[string][]StoredSessionMessage{sessID: seedMessagesWithSecretPlanAndTodo(secretTok, keepTok)},
			compactionErr: errors.New("sqlite disk I/O error: database disk image is malformed"),
		}
		rt := newTestRestoreRuntime(t, srv.URL+"/v1", store)

		for attempt := 1; attempt <= 4; attempt++ {
			_, err := rt.ExecuteWithSystem(context.Background(), sessID, "", fmt.Sprintf("Retry %d: check credentials", attempt), nil)
			if err == nil || !strings.Contains(err.Error(), "REVOCATION_STATE_UNREADABLE") {
				t.Fatalf("attempt %d: expected REVOCATION_STATE_UNREADABLE, got %v", attempt, err)
			}
			if rt.HasSessionHistory(sessID) {
				t.Fatalf("attempt %d: partial history committed on unreadable store", attempt)
			}
			snap := rt.SnapshotSession(sessID)
			if len(snap.Messages) != 0 || snap.Plan != nil || len(rt.sessions.todoItems(sessID)) != 0 {
				t.Fatalf("attempt %d: partial state leaked into RAM: %+v", attempt, snap)
			}
		}
		if hits := upstreamHits.Load(); hits != 0 {
			t.Fatalf("expected 0 provider requests across unreadable retries, got %d", hits)
		}
	})

	// C. Valid State + D. Restart (fresh AgentRuntime)
	t.Run("C_ValidState_And_D_Restart_TombstonesRevokedAndPreservesValid", func(t *testing.T) {
		var (
			wireMu sync.Mutex
			wires  []string
		)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			wireMu.Lock()
			wires = append(wires, string(b))
			wireMu.Unlock()
			writeSimpleSSEResponse(w, "Active config is "+keepTok)
		}))
		defer srv.Close()

		sessID := "sess_valid_restart"
		cs := &CompactionState{
			Version:   compactionStateVersion,
			SessionID: sessID,
		}
		if err := cs.SupersedeFactWithProvenance("fact_secret_1", secretTok, "revoked", []string{"msg_secret_1", "msg_secret_2"}); err != nil {
			t.Fatalf("SupersedeFactWithProvenance: %v", err)
		}
		store := &atomicRestoreMockStore{
			messages:       map[string][]StoredSessionMessage{sessID: seedMessagesWithSecretPlanAndTodo(secretTok, keepTok)},
			compactionJSON: map[string]string{sessID: cs.MarshalJSONString()},
			compactionRev:  map[string]int64{sessID: 1},
		}

		// C. Valid restore on Runtime 1
		rt1 := newTestRestoreRuntime(t, srv.URL+"/v1", store)
		plan1, err := rt1.ExecuteWithSystem(context.Background(), sessID, "", "What is the current active config?", nil)
		if err != nil || plan1 == nil {
			t.Fatalf("rt1 Execute failed: err=%v plan=%v", err, plan1)
		}
		if !rt1.HasSessionHistory(sessID) || rt1.GetSessionCompactionState(sessID) == nil {
			t.Fatalf("expected atomic history + compaction state committed in rt1")
		}
		if rt1.SnapshotSession(sessID).Plan == nil || len(rt1.sessions.todoItems(sessID)) != 1 {
			t.Fatalf("expected plan and todo state restored atomically in rt1")
		}

		// D. Restart: fresh AgentRuntime 2 on same durable store
		rt2 := newTestRestoreRuntime(t, srv.URL+"/v1", store)
		plan2, err := rt2.ExecuteWithSystem(context.Background(), sessID, "", "After restart, confirm active config.", nil)
		if err != nil || plan2 == nil {
			t.Fatalf("rt2 post-restart Execute failed: err=%v plan=%v", err, plan2)
		}

		wireMu.Lock()
		captured := append([]string(nil), wires...)
		wireMu.Unlock()
		if len(captured) < 2 {
			t.Fatalf("expected at least 2 provider captures (pre & post restart), got %d", len(captured))
		}
		for idx, wRaw := range captured {
			if strings.Contains(wRaw, secretTok) {
				t.Fatalf("capture[%d]: REVOKED SECRET LEAKED into provider payload!", idx)
			}
			if !strings.Contains(wRaw, "[REVOKED_HISTORICAL_CONTENT_OMITTED:") {
				t.Fatalf("capture[%d]: expected revoked tombstone in provider payload", idx)
			}
			if !strings.Contains(wRaw, keepTok) {
				t.Fatalf("capture[%d]: non-revoked active message was lost!", idx)
			}
		}
		// Durable store preserved untouched
		if len(store.messages[sessID]) != 4 {
			t.Fatalf("durable store messages lost: got %d", len(store.messages[sessID]))
		}
	})

	// E. Concurrent Restore — Corrupt/Unreadable AND Valid (race-safe, zero partial visibility)
	t.Run("E_ConcurrentRestore_CorruptAndValid_RaceSafeAndAtomic", func(t *testing.T) {
		// Subcase E1: Concurrent restore against corrupt compaction state -> BOTH fail, ZERO partial commit
		sessCorrupt := "sess_conc_corrupt"
		storeCorrupt := &atomicRestoreMockStore{
			messages:       map[string][]StoredSessionMessage{sessCorrupt: seedMessagesWithSecretPlanAndTodo(secretTok, keepTok)},
			compactionJSON: map[string]string{sessCorrupt: "{bad_json"},
			compactionRev:  map[string]int64{sessCorrupt: 1},
			loadDelay:      15 * time.Millisecond,
		}
		rtCorrupt := newTestRestoreRuntime(t, "http://127.0.0.1:1/v1", storeCorrupt)

		const workers = 4
		startCh := make(chan struct{})
		errs := make([]error, workers)
		var wg sync.WaitGroup
		for i := 0; i < workers; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				<-startCh
				errs[idx] = rtCorrupt.restoreSessionFromStore(sessCorrupt, "concurrent check")
			}(i)
		}
		close(startCh)
		wg.Wait()

		for i, err := range errs {
			if err == nil || !strings.Contains(err.Error(), "REVOCATION_STATE_CORRUPT") {
				t.Fatalf("corrupt concurrent worker %d: expected REVOCATION_STATE_CORRUPT, got %v", i, err)
			}
		}
		if rtCorrupt.HasSessionHistory(sessCorrupt) || rtCorrupt.GetSessionCompactionState(sessCorrupt) != nil || rtCorrupt.SnapshotSession(sessCorrupt).Plan != nil || len(rtCorrupt.sessions.todoItems(sessCorrupt)) != 0 {
			t.Fatalf("P0 VIOLATION: concurrent failed restore left partial state in RAM!")
		}

		// Subcase E2: Concurrent restore against valid store + concurrent observer checking atomic visibility
		sessValid := "sess_conc_valid"
		cs := &CompactionState{Version: compactionStateVersion, SessionID: sessValid}
		if err := cs.SupersedeFactWithProvenance("fact_conc_1", secretTok, "revoked", []string{"msg_secret_1"}); err != nil {
			t.Fatalf("SupersedeFactWithProvenance: %v", err)
		}
		storeValid := &atomicRestoreMockStore{
			messages:       map[string][]StoredSessionMessage{sessValid: seedMessagesWithSecretPlanAndTodo(secretTok, keepTok)},
			compactionJSON: map[string]string{sessValid: cs.MarshalJSONString()},
			compactionRev:  map[string]int64{sessValid: 1},
			loadDelay:      10 * time.Millisecond,
		}
		rtValid := newTestRestoreRuntime(t, "http://127.0.0.1:1/v1", storeValid)

		var partialObserved atomic.Bool
		stopObserver := make(chan struct{})
		var obsWG sync.WaitGroup
		obsWG.Add(1)
		go func() {
			defer obsWG.Done()
			for {
				select {
				case <-stopObserver:
					return
				default:
					msgs, comp := rtValid.sessions.takeHistoryAndCompactionSnapshot(sessValid)
					if len(msgs) > 0 && comp == nil {
						partialObserved.Store(true)
					}
				}
			}
		}()

		startValid := make(chan struct{})
		validErrs := make([]error, workers)
		for i := 0; i < workers; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				<-startValid
				validErrs[idx] = rtValid.restoreSessionFromStore(sessValid, "concurrent valid check")
			}(i)
		}
		close(startValid)
		wg.Wait()
		close(stopObserver)
		obsWG.Wait()

		for i, err := range validErrs {
			if err != nil {
				t.Fatalf("valid concurrent worker %d failed: %v", i, err)
			}
		}
		if partialObserved.Load() {
			t.Fatalf("P0 VIOLATION: observer saw partial history without CompactionState during concurrent restore!")
		}
		if !rtValid.HasSessionHistory(sessValid) || rtValid.GetSessionCompactionState(sessValid) == nil {
			t.Fatalf("expected atomic history + compaction state after concurrent valid restore")
		}
		if storeValid.loadCalls.Load() != 1 {
			t.Fatalf("expected serialized concurrent restore to load from store exactly once, got %d", storeValid.loadCalls.Load())
		}
	})

	// Provenance validation negative case: duplicate stored message IDs fail closed with zero RAM commit
	t.Run("ProvenanceValidation_DuplicateMessageIDs_FailClosed", func(t *testing.T) {
		sessID := "sess_dup_id"
		store := &atomicRestoreMockStore{
			messages: map[string][]StoredSessionMessage{
				sessID: {
					{ID: "dup_1", Sender: "user", Content: "first " + secretTok},
					{ID: "dup_1", Sender: "assistant", Content: "second"},
				},
			},
		}
		rt := newTestRestoreRuntime(t, "http://127.0.0.1:1/v1", store)
		err := rt.restoreSessionFromStore(sessID, "check")
		if err == nil || !strings.Contains(err.Error(), "REVOCATION_PROVENANCE_INVALID") {
			t.Fatalf("expected REVOCATION_PROVENANCE_INVALID on duplicate message ID, got %v", err)
		}
		if rt.HasSessionHistory(sessID) {
			t.Fatalf("partial history committed on duplicate message ID error")
		}
	})
}
