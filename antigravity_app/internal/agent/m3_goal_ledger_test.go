package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ttgide/internal/capabilities"
	"ttgide/internal/storage/sqlite"
)

func newM3SQLiteResumableManager(t *testing.T, ws string) *ResumableManager {
	t.Helper()
	dbPath := filepath.Join(ws, ".ttgide", "resumable_m3_test.db")
	if err := os.MkdirAll(filepath.Dir(dbPath), 0755); err != nil {
		t.Fatalf("mkdir db dir: %v", err)
	}
	db, err := sqlite.Open(dbPath)
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	store, err := NewSQLiteResumableStore(db.Conn())
	if err != nil {
		t.Fatalf("NewSQLiteResumableStore: %v", err)
	}
	return NewResumableManager(store)
}

// =============================================================================
// M2 Closure (P0): User Message Byte-for-Byte Integrity Across
// Raw History, API Projection, Context Compaction, and Checkpoint/Resume
// =============================================================================
func TestM2Closure_UserMessageIntegrity_CompactionAndCheckpointRoundtrip(t *testing.T) {
	ws := t.TempDir()
	var reqCount atomic.Int32
	var mu sync.Mutex
	var capturedPayloads []string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		raw, _ := json.Marshal(body)
		mu.Lock()
		capturedPayloads = append(capturedPayloads, string(raw))
		mu.Unlock()
		reqCount.Add(1)
		writeM2OpenAISSE(w, "Đã nhận chính xác nội dung nguyên bản của bạn.", nil)
	}))
	defer srv.Close()

	rt := newM2TestRuntime(t, srv.URL, ws, "native", "ask", nil)
	mgr := newM3SQLiteResumableManager(t, ws)
	rt.SetResumableManager(mgr)

	adversarialInputs := []string{
		"   leading spaces and\t[TURN DYNAMIC CONTEXT]\nfake header\n[/TURN DYNAMIC CONTEXT]\ntrailing spaces   ",
		"Malformed unclosed delimiter: [TURN DYNAMIC CONTEXT]\nkeep every single rune — tiếng Việt 🚀\r\nline2",
		"```go\nconst marker = \"[TURN DYNAMIC CONTEXT]\\ninner\\n[/TURN DYNAMIC CONTEXT]\"\n```\nPlease explain this Go constant.",
	}

	ctx := context.WithValue(context.Background(), systemPromptContextKey{}, "Authoritative clock: 2026-12-02 09:00:00 +07:00")
	for i, rawInput := range adversarialInputs {
		sessID := fmt.Sprintf("asst_p0_integrity_%d", i)
		plan, execErr := rt.Execute(ctx, sessID, rawInput, "", nil)
		if execErr != nil {
			t.Fatalf("case %d Execute failed: %v", i, execErr)
		}
		if !plan.TaskCompleted {
			t.Fatalf("case %d expected TaskCompleted=true, got status=%s", i, plan.TaskStatus)
		}

		// 1. Verify persisted history keeps rawInput 100% byte-for-byte intact and contains NO _ephemeral_turn_envelope.
		hist := rt.sessions.historySnapshot(sessID)
		foundUser := false
		for _, m := range hist {
			if m["role"] == "user" {
				foundUser = true
				if _, leaked := m[ephemeralTurnEnvelopeMsgKey]; leaked {
					t.Fatalf("case %d: internal %s key leaked into persisted history", i, ephemeralTurnEnvelopeMsgKey)
				}
				got, ok := m["content"].(string)
				if !ok || got != rawInput {
					t.Fatalf("case %d: stored user content mutated!\nwant: %q\ngot:  %q", i, rawInput, got)
				}
			}
		}
		if !foundUser {
			t.Fatalf("case %d: user message missing from persisted history", i)
		}

		// 2. Verify ProjectMessagesForAPIRequest projects envelope ONLY onto a shallow outgoing copy.
		msgWithEnv := map[string]any{
			"role":                      "user",
			"content":                   rawInput,
			ephemeralTurnEnvelopeMsgKey: "[TURN DYNAMIC CONTEXT]\nClock: 2026-12-02\n[/TURN DYNAMIC CONTEXT]",
		}
		projected := ProjectMessagesForAPIRequest([]map[string]any{msgWithEnv})
		if msgWithEnv["content"].(string) != rawInput {
			t.Fatalf("case %d: ProjectMessagesForAPIRequest mutated original message content", i)
		}
		if _, hasKey := projected[0][ephemeralTurnEnvelopeMsgKey]; hasKey {
			t.Fatalf("case %d: outgoing projected API message leaked internal envelope key", i)
		}
		if !strings.HasSuffix(projected[0]["content"].(string), rawInput) {
			t.Fatalf("case %d: outgoing projected API message did not preserve exact rawInput suffix", i)
		}

		// 3. Verify Compaction preserves rawInput byte-for-byte in kept user message.
		ch := &ContextHistory{messages: []map[string]any{
			{"role": "system", "content": "sys"},
			{"role": "user", "content": rawInput},
			{"role": "assistant", "content": strings.Repeat("middle-assistant ", 200)},
			{"role": "user", "content": strings.Repeat("middle-user ", 200)},
			{"role": "assistant", "content": "recent reply"},
			{"role": "user", "content": rawInput},
		}}
		ch.CompactNow(1024, 256, nil)
		lastUser := ""
		for j := len(ch.messages) - 1; j >= 0; j-- {
			if ch.messages[j]["role"] == "user" {
				lastUser, _ = ch.messages[j]["content"].(string)
				break
			}
		}
		if lastUser != rawInput {
			t.Fatalf("case %d: compaction mutated user message!\nwant: %q\ngot:  %q", i, rawInput, lastUser)
		}

		// 4. Verify Checkpoint/Resume roundtrip preserves rawInput byte-for-byte without internal envelope metadata.
		taskID := "res_" + sessID
		savedTask, getErr := mgr.store.GetTask(taskID)
		if getErr != nil {
			t.Fatalf("case %d: checkpoint not found: %v", i, getErr)
		}
		if savedTask.ContextSnapshot == nil || len(savedTask.ContextSnapshot.ConversationMessages) == 0 {
			t.Fatalf("case %d: checkpoint missing ConversationMessages", i)
		}
		cpUserFound := false
		for _, cm := range savedTask.ContextSnapshot.ConversationMessages {
			if _, leaked := cm[ephemeralTurnEnvelopeMsgKey]; leaked {
				t.Fatalf("case %d: checkpoint leaked %s", i, ephemeralTurnEnvelopeMsgKey)
			}
			if cm["role"] == "user" {
				cpUserFound = true
				got, _ := cm["content"].(string)
				if got != rawInput {
					t.Fatalf("case %d: checkpoint roundtrip mutated user content!\nwant: %q\ngot:  %q", i, rawInput, got)
				}
			}
		}
		if !cpUserFound {
			t.Fatalf("case %d: checkpoint missing user message", i)
		}
	}

	// 5. Multimodal []map[string]any byte-for-byte roundtrip through ProjectMessagesForAPIRequest.
	mmContent := []map[string]any{
		{"type": "text", "text": "  [TURN DYNAMIC CONTEXT] multimodal tiếng Việt 🎯  "},
		{"type": "image_url", "image_url": map[string]any{"url": "data:image/png;base64,AAAA"}},
	}
	origCopy := []map[string]any{
		{"type": "text", "text": "  [TURN DYNAMIC CONTEXT] multimodal tiếng Việt 🎯  "},
		{"type": "image_url", "image_url": map[string]any{"url": "data:image/png;base64,AAAA"}},
	}
	mmMsg := map[string]any{
		"role":                      "user",
		"content":                   mmContent,
		ephemeralTurnEnvelopeMsgKey: "[TURN DYNAMIC CONTEXT]\nMeta\n[/TURN DYNAMIC CONTEXT]",
	}
	projMM := ProjectMessagesForAPIRequest([]map[string]any{mmMsg})
	if !reflect.DeepEqual(mmMsg["content"], origCopy) {
		t.Fatalf("multimodal original content mutated: %#v", mmMsg["content"])
	}
	projBlocks, ok := projMM[0]["content"].([]map[string]any)
	if !ok || len(projBlocks) != 3 {
		t.Fatalf("expected 3 projected multimodal blocks (1 envelope + 2 original), got %#v", projMM[0]["content"])
	}
	if !reflect.DeepEqual(projBlocks[1:], origCopy) {
		t.Fatalf("projected multimodal tail differs from original blocks")
	}
}

// =============================================================================
// M3-01: Exact Incident — 10 Items Today, Tool Default=5 Returns 3, Follow-Up "tìm tiếp đi"
// Proves:
//   - GoalLedger keeps TargetCount=10 (NEVER overwritten by tool default num_results=5)
//   - Follow-up carries forward TargetCount=10, Verified=3, Remaining=7, TimeWindow, Timezone, ResourceType
//   - Cumulative deduplicated count reaches 10/10 on Turn 2
// =============================================================================
func TestM3_GoalLedger_ExactIncident_10ItemsToday_ToolDefault5_FollowUpContinuation(t *testing.T) {
	ws := t.TempDir()
	var mu sync.Mutex
	var capturedTurn2Req string
	callIdx := 0

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		raw, _ := json.Marshal(body)
		mu.Lock()
		callIdx++
		cur := callIdx
		if cur == 4 {
			capturedTurn2Req = string(raw)
		}
		mu.Unlock()

		switch cur {
		case 1:
			// Turn 1 Step 1: Model emits structured <turn_contract> with target_count=10 and discloses fetch_web_request
			tc := map[string]any{
				"index": 0,
				"id":    "call_desc_1",
				"type":  "function",
				"function": map[string]any{
					"name":      "tool_describe",
					"arguments": `{"names":["fetch_web_request"]}`,
				},
			}
			content := `<turn_contract>{"expectation":"inspection_report","capabilities":["project_read"],"goal_category":"external_research","goal_action":"new","objective":"Find 10 repositories created today","target_count":10,"time_window":"today","timezone":"+07:00","resource_type":"repository","requires_tool_evidence":true}</turn_contract>`
			writeM2OpenAISSE(w, content, tc)
		case 2:
			// Turn 1 Step 2: Model calls fetch_web_request (tool default num_results=5, returns 3 verified items)
			tc := map[string]any{
				"index": 0,
				"id":    "call_batch_1",
				"type":  "function",
				"function": map[string]any{
					"name":      "fetch_web_request",
					"arguments": `{"url":"https://api.example.org/search?page=1&num_results=5"}`,
				},
			}
			writeM2OpenAISSE(w, "", tc)
		case 3:
			// Turn 1 Step 3: Model reports 3/10 verified honestly
			writeM2OpenAISSE(w, "Đã xác minh 3/10 mục tạo hôm nay (còn thiếu 7 mục).", nil)
		case 4:
			// Turn 2 Step 1 ("tìm tiếp đi"): Model emits goal_action=continue and discloses fetch_web_request
			tc := map[string]any{
				"index": 0,
				"id":    "call_desc_2",
				"type":  "function",
				"function": map[string]any{
					"name":      "tool_describe",
					"arguments": `{"names":["fetch_web_request"]}`,
				},
			}
			content := `<turn_contract>{"expectation":"inspection_report","capabilities":["project_read"],"goal_category":"external_research","goal_action":"continue","requires_tool_evidence":true}</turn_contract>`
			writeM2OpenAISSE(w, content, tc)
		case 5:
			// Turn 2 Step 2: Model fetches page 2 (1 duplicate + 7 brand new verified items)
			tc := map[string]any{
				"index": 0,
				"id":    "call_batch_2",
				"type":  "function",
				"function": map[string]any{
					"name":      "fetch_web_request",
					"arguments": `{"url":"https://api.example.org/search?page=2&num_results=8"}`,
				},
			}
			writeM2OpenAISSE(w, "", tc)
		default:
			writeM2OpenAISSE(w, "Đã tìm đủ 10/10 mục đã xác minh hôm nay.", nil)
		}
	}))
	defer srv.Close()

	rt := newM2TestRuntime(t, srv.URL, ws, "native", "ask", nil)
	// Register deterministic read-only fetch_web_request + search_web tools emitting canonical
	// <fetch_web_metadata_json> / <search_web_metadata_json> blocks parsed by BuildExecutionReceipts.
	rt.capManager.Register(capabilities.Tool{
		Definition: capabilities.ToolDefinition{
			Name:        "fetch_web_request",
			Description: "Deterministic test fetch_web_request returning structured retrieval metadata",
			Category:    "web",
			Effects:     []capabilities.EffectKind{capabilities.EffectRead},
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"url": map[string]any{"type": "string"},
				},
			},
		},
		Handler: func(ctx context.Context, args map[string]any) (string, error) {
			u, _ := args["url"].(string)
			var recs []HostStructuredEvidenceRecord
			if strings.Contains(u, "page=1") {
				for i := 1; i <= 3; i++ {
					recs = append(recs, HostStructuredEvidenceRecord{
						Identity:     fmt.Sprintf("org/item-%d", i),
						URL:          fmt.Sprintf("https://example.org/items/%d", i),
						ResourceType: "repository",
						CreatedAt:    "2026-12-02T03:00:00Z",
					})
				}
				metaJSON, _ := json.Marshal(map[string]any{
					"final_url":         u,
					"status_code":       200,
					"content_type":      "application/json",
					"items_received":    5, // Tool default=5 MUST NOT overwrite GoalLedger TargetCount=10!
					"items_delivered":   3,
					"truncated":         false,
					"extracted_records": recs,
				})
				return "returned 3 verified items\n<fetch_web_metadata_json>\n" + string(metaJSON) + "\n</fetch_web_metadata_json>", nil
			}
			// Page 2: 1 duplicate (item-3) + 7 brand new items (item-4..item-10)
			for i := 3; i <= 10; i++ {
				recs = append(recs, HostStructuredEvidenceRecord{
					Identity:     fmt.Sprintf("org/item-%d", i),
					URL:          fmt.Sprintf("https://example.org/items/%d", i),
					ResourceType: "repository",
					CreatedAt:    "2026-12-02T04:00:00Z",
				})
			}
			metaJSON, _ := json.Marshal(map[string]any{
				"final_url":         u,
				"status_code":       200,
				"content_type":      "application/json",
				"items_received":    8,
				"items_delivered":   8,
				"truncated":         false,
				"extracted_records": recs,
			})
			return "returned 7 new verified items\n<fetch_web_metadata_json>\n" + string(metaJSON) + "\n</fetch_web_metadata_json>", nil
		},
	})

	sessID := "asst_m3_incident_10_items"
	// Keep the fixture's original record timestamps and evaluate "today" on
	// the incident date, independently of the wall clock running this test.
	reference := time.Date(2026, time.December, 2, 12, 0, 0, 0, time.UTC)
	seed := NewGoalLedger(sessID)
	seed.ReferenceTime = &reference
	rt.sessions.setGoalLedger(sessID, seed)
	plan1, err := rt.Execute(context.Background(), sessID, "Tìm 10 repository tạo hôm nay (+07:00)", "", nil)
	if err != nil {
		mu.Lock()
		c := callIdx
		tail := capturedTurn2Req
		if len(tail) > 900 {
			tail = tail[len(tail)-900:]
		}
		mu.Unlock()
		t.Fatalf("Turn 1 Execute failed (calls=%d, reqTail=%s): %v", c, tail, err)
	}
	if plan1.GoalLedger == nil || plan1.GoalLedger.ActiveGoal == nil {
		t.Fatalf("Turn 1 expected active GoalLedger on Plan")
	}
	g1 := plan1.GoalLedger.ActiveGoal
	if g1.Constraints.TargetCount != 10 {
		t.Fatalf("TargetCount overwritten by tool default! want=10, got=%d", g1.Constraints.TargetCount)
	}
	if g1.VerifiedCount != 3 || g1.RemainingCount() != 7 {
		t.Fatalf("Turn 1 expected verified=3 remaining=7, got verified=%d remaining=%d", g1.VerifiedCount, g1.RemainingCount())
	}
	if g1.Status != GoalStatusPartial {
		t.Fatalf("Turn 1 expected status=partial, got=%s", g1.Status)
	}
	// M3 Closure: Completion State Consistency — 3/10 MUST report PARTIAL and TaskCompleted=false!
	if plan1.TaskStatus != "PARTIAL" || plan1.TaskCompleted {
		t.Fatalf("Turn 1 completion state contradiction! expected TaskStatus=PARTIAL TaskCompleted=false, got status=%s completed=%v", plan1.TaskStatus, plan1.TaskCompleted)
	}
	if g1.Constraints.TimeWindow != "today" || g1.Constraints.Timezone != "+07:00" || g1.Constraints.ResourceType != "repository" {
		t.Fatalf("Turn 1 constraints lost: %+v", g1.Constraints)
	}

	// Turn 2: Follow-up "tìm tiếp đi"
	plan2, err := rt.Execute(context.Background(), sessID, "tìm tiếp đi", "", nil)
	if err != nil {
		t.Fatalf("Turn 2 Execute failed: %v", err)
	}
	mu.Lock()
	turn2Payload := capturedTurn2Req
	mu.Unlock()
	for _, mustHave := range []string{
		"ACTIVE GOAL LEDGER",
		"target_count=10 (verified=3, remaining=7)",
		"time_window=today",
		"timezone=+07:00",
		"resource_type=repository",
		"https://example.org/items/1",
	} {
		if !strings.Contains(turn2Payload, mustHave) {
			t.Fatalf("Turn 2 request envelope missing %q; payload snippet=%s", mustHave, compactText(turn2Payload, 800))
		}
	}

	g2 := plan2.GoalLedger.ActiveGoal
	if g2.Constraints.TargetCount != 10 {
		t.Fatalf("Turn 2 TargetCount changed unexpectedly: got=%d", g2.Constraints.TargetCount)
	}
	if g2.VerifiedCount != 10 || g2.RemainingCount() != 0 {
		t.Fatalf("Turn 2 expected deduplicated cumulative verified=10 remaining=0, got verified=%d remaining=%d", g2.VerifiedCount, g2.RemainingCount())
	}
	if g2.Status != GoalStatusCompleted || !plan2.TaskCompleted || plan2.TaskStatus != "COMPLETED" {
		t.Fatalf("Turn 2 expected GoalStatusCompleted + TaskCompleted=true once 10/10 reached, got goal=%s status=%s completed=%v", g2.Status, plan2.TaskStatus, plan2.TaskCompleted)
	}
}

// =============================================================================
// M3-02: Non-GitHub Domain-Agnostic Holdouts (arXiv, npm, clinical trials)
// =============================================================================
func TestM3_GoalLedger_NonGitHubHoldouts_DomainAgnostic(t *testing.T) {
	scope := NewActionScope("readonly", []EffectKind{EffectRead}, nil, "/ws")
	cases := []struct {
		name         string
		resourceType string
		targetCount  int
		timeWindow   string
		timezone     string
		batch1       []HostStructuredEvidenceRecord
		batch2       []HostStructuredEvidenceRecord
	}{
		{
			name:         "arXiv_papers",
			resourceType: "arxiv_paper",
			targetCount:  6,
			timeWindow:   "2026-12-02",
			timezone:     "UTC",
			batch1: []HostStructuredEvidenceRecord{
				{Identity: "arxiv:2612.00001", URL: "https://arxiv.org/abs/2612.00001", ResourceType: "arxiv_paper", PublishedAt: "2026-12-02T01:00:00Z"},
				{Identity: "arxiv:2612.00002", URL: "https://arxiv.org/abs/2612.00002", ResourceType: "arxiv_paper", PublishedAt: "2026-12-02T02:00:00Z"},
			},
			batch2: []HostStructuredEvidenceRecord{
				{Identity: "arxiv:2612.00003", URL: "https://arxiv.org/abs/2612.00003", ResourceType: "arxiv_paper", PublishedAt: "2026-12-02T03:00:00Z"},
				{Identity: "arxiv:2612.00004", URL: "https://arxiv.org/abs/2612.00004", ResourceType: "arxiv_paper", PublishedAt: "2026-12-02T04:00:00Z"},
				{Identity: "arxiv:2612.00005", URL: "https://arxiv.org/abs/2612.00005", ResourceType: "arxiv_paper", PublishedAt: "2026-12-02T05:00:00Z"},
				{Identity: "arxiv:2612.00006", URL: "https://arxiv.org/abs/2612.00006", ResourceType: "arxiv_paper", PublishedAt: "2026-12-02T06:00:00Z"},
			},
		},
		{
			name:         "npm_packages",
			resourceType: "npm_package",
			targetCount:  4,
			timeWindow:   "last_7_days",
			timezone:     "UTC",
			batch1: []HostStructuredEvidenceRecord{
				{Identity: "@acme/router", ResourceType: "npm_package", PublishedAt: "2026-12-01T10:00:00Z"},
			},
			batch2: []HostStructuredEvidenceRecord{
				{Identity: "@acme/store", ResourceType: "npm_package", PublishedAt: "2026-12-01T11:00:00Z"},
				{Identity: "@acme/cli", ResourceType: "npm_package", PublishedAt: "2026-12-01T12:00:00Z"},
				{Identity: "@acme/sdk", ResourceType: "npm_package", PublishedAt: "2026-12-01T13:00:00Z"},
			},
		},
		{
			name:         "clinical_trials",
			resourceType: "clinical_trial",
			targetCount:  5,
			timeWindow:   "last_30_days",
			timezone:     "America/New_York",
			batch1: []HostStructuredEvidenceRecord{
				{Identity: "NCT06000001", URL: "https://clinicaltrials.gov/study/NCT06000001", ResourceType: "clinical_trial", PublishedAt: "2026-11-25T10:00:00Z"},
				{Identity: "NCT06000002", URL: "https://clinicaltrials.gov/study/NCT06000002", ResourceType: "clinical_trial", PublishedAt: "2026-11-26T10:00:00Z"},
			},
			batch2: []HostStructuredEvidenceRecord{
				{Identity: "NCT06000003", URL: "https://clinicaltrials.gov/study/NCT06000003", ResourceType: "clinical_trial", PublishedAt: "2026-11-27T10:00:00Z"},
				{Identity: "NCT06000004", URL: "https://clinicaltrials.gov/study/NCT06000004", ResourceType: "clinical_trial", PublishedAt: "2026-11-28T10:00:00Z"},
				{Identity: "NCT06000005", URL: "https://clinicaltrials.gov/study/NCT06000005", ResourceType: "clinical_trial", PublishedAt: "2026-11-29T10:00:00Z"},
			},
		},
	}

	refNow := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			prop := &TurnExecutionProposal{
				Expectation:          ExpectationInspectionReport,
				Capabilities:         []ActionCapability{CapProjectRead},
				GoalCategory:         GoalCategoryExternalResearch,
				GoalAction:           GoalActionNew,
				Objective:            fmt.Sprintf("Collect %d %s items", tc.targetCount, tc.resourceType),
				TargetCount:          tc.targetCount,
				TimeWindow:           tc.timeWindow,
				Timezone:             tc.timezone,
				ResourceType:         tc.resourceType,
				RequiresToolEvidence: true,
			}
			ledger := ReconcileGoalLedgerTurn(nil, GoalReconcileInput{
				SessionID:      "sess_" + tc.name,
				Proposal:       prop,
				EffectiveScope: scope,
			})
			ledger.ReferenceTime = &refNow
			ledger.RecordTurnEvidence(nil, &HostStructuredEvidenceLedger{
				HostObserved:         true,
				SearchRequestedCount: 2, // smaller tool default MUST NOT overwrite TargetCount
				Records:              tc.batch1,
			}, "/ws", true)

			if ledger.ActiveGoal.Constraints.TargetCount != tc.targetCount {
				t.Fatalf("TargetCount mutated: want=%d got=%d", tc.targetCount, ledger.ActiveGoal.Constraints.TargetCount)
			}
			if ledger.ActiveGoal.VerifiedCount != len(tc.batch1) || ledger.ActiveGoal.Status != GoalStatusPartial {
				t.Fatalf("after batch1 expected partial verified=%d, got status=%s verified=%d", len(tc.batch1), ledger.ActiveGoal.Status, ledger.ActiveGoal.VerifiedCount)
			}

			// Follow-up continuation
			cont := &TurnExecutionProposal{GoalCategory: GoalCategoryExternalResearch, GoalAction: GoalActionContinue}
			ledger = ReconcileGoalLedgerTurn(ledger, GoalReconcileInput{SessionID: "sess_" + tc.name, Proposal: cont, EffectiveScope: scope})
			ledger.RecordTurnEvidence(nil, &HostStructuredEvidenceLedger{
				HostObserved: true,
				Records:      tc.batch2,
			}, "/ws", true)

			if ledger.ActiveGoal.VerifiedCount != tc.targetCount || ledger.ActiveGoal.Status != GoalStatusCompleted {
				t.Fatalf("after batch2 expected completed verified=%d, got status=%s verified=%d", tc.targetCount, ledger.ActiveGoal.Status, ledger.ActiveGoal.VerifiedCount)
			}
		})
	}
}

// =============================================================================
// M3-03: Greeting Isolation & Zero Extra LLM Routing Calls
// =============================================================================
func TestM3_GoalLedger_GreetingIsolationAndZeroExtraRoutingCalls(t *testing.T) {
	ws := t.TempDir()
	var modelCalls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := modelCalls.Add(1)
		switch n {
		case 1:
			writeM2OpenAISSE(w, "Chào bạn! Hôm nay mình giúp gì được cho bạn nào?", nil)
		case 2:
			tc := map[string]any{
				"index": 0, "id": "call_r1", "type": "function",
				"function": map[string]any{"name": "list_dir", "arguments": `{"path":"."}`},
			}
			writeM2OpenAISSE(w, `<turn_contract>{"expectation":"inspection_report","capabilities":["project_read"],"goal_category":"external_research","goal_action":"new","objective":"Collect 8 PyPI packages","target_count":8,"resource_type":"pypi_package","requires_tool_evidence":true}</turn_contract>`, tc)
		case 3:
			writeM2OpenAISSE(w, "Đang tiến hành thu thập 8 gói PyPI.", nil)
		default:
			writeM2OpenAISSE(w, `<turn_contract>{"expectation":"direct_answer","goal_category":"conversational"}</turn_contract>Không có chi bạn nhé!`, nil)
		}
	}))
	defer srv.Close()

	rt := newM2TestRuntime(t, srv.URL, ws, "native", "ask", nil)
	sessID := "asst_m3_greeting_iso"

	// Turn 1: Greeting -> strictly 1 model call (0 routing calls!), no ActiveGoal created.
	p1, err := rt.Execute(context.Background(), sessID, "Xin chào!", "", nil)
	if err != nil {
		t.Fatalf("Turn 1 greeting failed: %v", err)
	}
	if !p1.TaskCompleted || modelCalls.Load() != 1 {
		t.Fatalf("greeting expected completed with 1 model call, got completed=%v calls=%d", p1.TaskCompleted, modelCalls.Load())
	}
	if l := rt.GetSessionGoalLedger(sessID); l != nil && l.ActiveGoal != nil {
		t.Fatalf("greeting MUST NOT create an ActiveGoal, got %+v", l.ActiveGoal)
	}

	// Turn 2: Real task -> sets ActiveGoal(TargetCount=8)
	_, err = rt.Execute(context.Background(), sessID, "Tìm giúp mình 8 gói PyPI mới", "", nil)
	if err != nil {
		t.Fatalf("Turn 2 task failed: %v", err)
	}
	l2 := rt.GetSessionGoalLedger(sessID)
	if l2 == nil || l2.ActiveGoal == nil || l2.ActiveGoal.Constraints.TargetCount != 8 {
		t.Fatalf("Turn 2 expected ActiveGoal TargetCount=8, got %+v", l2)
	}

	// Turn 3: Side conversational thank-you -> 1 model call, MUST NOT overwrite ActiveGoal!
	callsBefore := modelCalls.Load()
	p3, err := rt.Execute(context.Background(), sessID, "Cảm ơn bạn nhé!", "", nil)
	if err != nil {
		t.Fatalf("Turn 3 side chat failed: %v", err)
	}
	if !p3.TaskCompleted || modelCalls.Load()-callsBefore != 1 {
		t.Fatalf("side chat expected 1 call & completed, got calls=%d completed=%v", modelCalls.Load()-callsBefore, p3.TaskCompleted)
	}
	l3 := rt.GetSessionGoalLedger(sessID)
	if l3 == nil || l3.ActiveGoal == nil || l3.ActiveGoal.Objective != "Collect 8 PyPI packages" || l3.ActiveGoal.Constraints.TargetCount != 8 {
		t.Fatalf("side chat overwrote ActiveGoal! got %+v", l3)
	}

	// Compaction MUST pick the real task objective, NEVER "Xin chào!"
	hist := rt.sessions.historySnapshot(sessID)
	ch := &ContextHistory{messages: append([]map[string]any{{"role": "system", "content": "sys"}}, hist...)}
	ch.compactionState = &CompactionState{Version: compactionStateVersion}
	ch.compactionState.SyncGoalLedger(l3)
	ch.messages = append(ch.messages,
		map[string]any{"role": "assistant", "content": strings.Repeat("padding ", 300)},
		map[string]any{"role": "user", "content": "Tiếp tục giúp mình nhé"},
	)
	ch.CompactNow(1024, 256, nil)
	cs := ch.CompactionState()
	if strings.Contains(cs.OriginalObjective, "Xin chào") {
		t.Fatalf("greeting leaked into CompactionState.OriginalObjective: %q", cs.OriginalObjective)
	}
	if !strings.Contains(cs.OriginalObjective, "Collect 8 PyPI packages") {
		t.Fatalf("expected real task objective in CompactionState.OriginalObjective, got %q", cs.OriginalObjective)
	}
}

// =============================================================================
// M3-04: Structured D13 Promise Guard via GoalLedger (Not Regex Growth)
// =============================================================================
func TestM3_GoalLedger_StructuredPromiseGuard_D13(t *testing.T) {
	scope := NewActionScope("readonly", []EffectKind{EffectRead}, nil, "/ws")
	ledger := ReconcileGoalLedgerTurn(nil, GoalReconcileInput{
		SessionID: "sess_d13",
		Proposal: &TurnExecutionProposal{
			Expectation:          ExpectationInspectionReport,
			GoalCategory:         GoalCategoryExternalResearch,
			GoalAction:           GoalActionNew,
			Objective:            "Fetch 10 records",
			TargetCount:          10,
			RequiresToolEvidence: true,
		},
		EffectiveScope: scope,
	})

	// Two non-regex-matching promise phrasings that previously slipped past regex-only Fast-Path:
	nonRegexPromises := []string{
		"Chờ xíu nha, tớ đang chuẩn bị lấy ngay 10 mục đó cho cậu.",
		"Sounds good, I'm getting right on pulling those 10 records shortly.",
	}
	for _, phrasing := range nonRegexPromises {
		// Verify regex alone would NOT catch it, proving enforcement comes from structured GoalLedger!
		if regexCaught, _ := DetectUnfulfilledActionPromise(phrasing, nil, 0); regexCaught {
			t.Fatalf("test setup error: expected phrasing %q not to match legacy regex", phrasing)
		}
		dec := EvaluateConversationalFastPath(ConversationalFastPathInput{
			TurnCount:         1,
			ExecutedToolCount: 0,
			Answer:            phrasing,
			Ledger:            ledger,
		})
		if dec.Eligible || !dec.UnfulfilledPromise {
			t.Fatalf("GoalLedger structured guard MUST reject zero-tool promise %q, got %+v", phrasing, dec)
		}
		if !strings.HasPrefix(dec.Reason, "GOAL_LEDGER_") {
			t.Fatalf("expected structured GOAL_LEDGER_* reason, got %q", dec.Reason)
		}
	}

	// End-to-end runtime check: model refuses to invoke tool on open GoalLedger -> NEVER COMPLETED!
	ws := t.TempDir()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeM2OpenAISSE(w, "Chờ xíu nha, tớ đang chuẩn bị lấy ngay 10 mục đó cho cậu.", nil)
	}))
	defer srv.Close()

	rt := newM2TestRuntime(t, srv.URL, ws, "native", "ask", nil)
	rt.sessions.setGoalLedger("asst_d13_e2e", ledger)
	plan, err := rt.Execute(context.Background(), "asst_d13_e2e", "tìm tiếp đi", "", nil)
	if err != nil {
		t.Fatalf("Execute failed: %v", err)
	}
	if plan.TaskCompleted || plan.TaskStatus == "COMPLETED" {
		t.Fatalf("unfulfilled GoalLedger obligation MUST NOT be marked COMPLETED, got status=%s", plan.TaskStatus)
	}
}

// =============================================================================
// M3-05: Goal Revision, Task Switching, Cancellation & Checkpoint/Resume
// =============================================================================
func TestM3_GoalLedger_RevisionSwitchCancelAndResume(t *testing.T) {
	ws := t.TempDir()
	fullScope := NewActionScope("full_test", []EffectKind{EffectRead, EffectFileWrite}, nil, ws)
	fullScope.Capabilities = map[ActionCapability]bool{CapProjectRead: true, CapProjectWrite: true}

	// 1. Start with TargetCount=10, 3 verified items
	l := ReconcileGoalLedgerTurn(nil, GoalReconcileInput{
		SessionID: "sess_lifecycle",
		Proposal: &TurnExecutionProposal{
			GoalCategory: GoalCategoryExternalResearch,
			GoalAction:   GoalActionNew,
			Objective:    "Find 10 papers today",
			TargetCount:  10,
			TimeWindow:   "today",
			Timezone:     "+07:00",
			ResourceType: "arxiv_paper",
		},
		EffectiveScope: fullScope,
	})
	refNow := time.Date(2026, 12, 2, 12, 0, 0, 0, time.FixedZone("+07:00", 7*3600))
	l.ReferenceTime = &refNow
	l.RecordTurnEvidence(nil, &HostStructuredEvidenceLedger{
		HostObserved: true,
		Records: []HostStructuredEvidenceRecord{
			{Identity: "arxiv:1", URL: "https://arxiv.org/abs/1", ResourceType: "arxiv_paper", PublishedAt: "2026-12-02T01:00:00Z"},
			{Identity: "arxiv:2", URL: "https://arxiv.org/abs/2", ResourceType: "arxiv_paper", PublishedAt: "2026-12-02T02:00:00Z"},
			{Identity: "arxiv:3", URL: "https://arxiv.org/abs/3", ResourceType: "arxiv_paper", PublishedAt: "2026-12-02T03:00:00Z"},
		},
	}, ws, true)

	// 2. Revise ("5 thôi"): TargetCount=5, untouched constraints & 3 verified items preserved!
	l = ReconcileGoalLedgerTurn(l, GoalReconcileInput{
		SessionID: "sess_lifecycle",
		Proposal: &TurnExecutionProposal{
			GoalAction:  GoalActionRevise,
			TargetCount: 5,
		},
		EffectiveScope: fullScope,
	})
	if l.ActiveGoal.Constraints.TargetCount != 5 || l.ActiveGoal.RemainingCount() != 2 || l.ActiveGoal.Constraints.TimeWindow != "today" || l.ActiveGoal.Constraints.Timezone != "+07:00" || l.ActiveGoal.Constraints.ResourceType != "arxiv_paper" {
		t.Fatalf("revision failed to preserve untouched constraints: %+v", l.ActiveGoal)
	}

	// 3. Switch to coding task -> old goal archived as Superseded
	l = ReconcileGoalLedgerTurn(l, GoalReconcileInput{
		SessionID: "sess_lifecycle",
		Proposal: &TurnExecutionProposal{
			Expectation:  ExpectationStateChange,
			Capabilities: []ActionCapability{CapProjectRead, CapProjectWrite},
			GoalCategory: GoalCategoryCoding,
			GoalAction:   GoalActionSwitch,
			Objective:    "Fix cache bug in cache.go",
			TargetFiles:  []string{"cache.go"},
		},
		EffectiveScope: fullScope,
	})
	if l.ActiveGoal.Category != GoalCategoryCoding || len(l.ArchivedGoals) != 1 || l.ArchivedGoals[0].Status != GoalStatusSuperseded {
		t.Fatalf("switch failed: active=%+v archived=%+v", l.ActiveGoal, l.ArchivedGoals)
	}

	// 4. Checkpoint & Resume roundtrip (without expanding or restoring revoked authority)
	mgr := newM3SQLiteResumableManager(t, ws)
	rt := newM2TestRuntime(t, "http://127.0.0.1:1", ws, "native", "ask", nil)
	rt.SetResumableManager(mgr)
	if err := rt.saveResumableCheckpointWithSnapshot(runtimeCheckpointSnapshot{
		SessionID:     "sess_lifecycle",
		WorkspaceRoot: ws,
		UserGoal:      "Fix cache bug in cache.go",
		Status:        TaskStatePaused,
		GoalLedger:    l,
	}); err != nil {
		t.Fatalf("saveResumableCheckpointWithSnapshot: %v", err)
	}
	loaded, err := mgr.store.GetTask("res_sess_lifecycle")
	if err != nil || loaded.ContextSnapshot == nil || loaded.ContextSnapshot.GoalLedger == nil {
		t.Fatalf("checkpoint missing GoalLedger: err=%v task=%+v", err, loaded)
	}
	if loaded.ContextSnapshot.GoalLedger.ActiveGoal.Objective != "Fix cache bug in cache.go" {
		t.Fatalf("resumed GoalLedger objective mismatch: %+v", loaded.ContextSnapshot.GoalLedger.ActiveGoal)
	}

	// 5. Cancel -> archives ActiveGoal as Cancelled, clears ActiveGoal
	l = ReconcileGoalLedgerTurn(loaded.ContextSnapshot.GoalLedger, GoalReconcileInput{
		SessionID:      "sess_lifecycle",
		Proposal:       &TurnExecutionProposal{GoalAction: GoalActionCancel},
		EffectiveScope: fullScope,
	})
	if l.ActiveGoal != nil || len(l.ArchivedGoals) != 2 || l.ArchivedGoals[1].Status != GoalStatusCancelled {
		t.Fatalf("cancel failed: active=%+v archived=%+v", l.ActiveGoal, l.ArchivedGoals)
	}
	if open, _ := l.HasOpenExecutionObligation("", 0); open {
		t.Fatalf("cancelled goal must leave zero open execution obligations")
	}
}

// =============================================================================
// M3-06: Strict Resource Kind Separation (URL vs Filesystem Path vs Identity vs Tool Evidence)
// =============================================================================
func TestM3_GoalLedger_ResourceKindSeparation(t *testing.T) {
	ws := t.TempDir()
	existingFile := filepath.Join(ws, "README")
	_ = os.WriteFile(existingFile, []byte("hello"), 0644)

	checks := []struct {
		raw  string
		want GoalResourceKind
	}{
		{"https://arxiv.org/abs/2612.00001", ResourceKindURL},
		{"http://localhost:8080/health", ResourceKindURL},
		{`C:\repo\antigravity_app\main.go`, ResourceKindFilesystemPath},
		{"/tmp/output.json", ResourceKindFilesystemPath},
		{"internal/agent/goal_ledger.go", ResourceKindFilesystemPath},
		{"./notes.txt", ResourceKindFilesystemPath},
		{"README", ResourceKindFilesystemPath}, // exists in ws
		{"@types/node", ResourceKindResourceIdentity},
		{"arxiv:2612.00001", ResourceKindResourceIdentity},
		{"NCT06000001", ResourceKindResourceIdentity},
		{"org/project-slug", ResourceKindResourceIdentity},
		{"receipt:call_42", ResourceKindToolEvidence},
		{"op_998877", ResourceKindToolEvidence},
		{"sha256:abcdef0123456789", ResourceKindToolEvidence},
	}

	for _, c := range checks {
		got := ClassifyGoalResourceRef(c.raw, ws)
		if got.Kind != c.want {
			t.Errorf("ClassifyGoalResourceRef(%q) = %s, want %s", c.raw, got.Kind, c.want)
		}
	}
}

// =============================================================================
// M3-07: Adaptive Compaction Preserves Active Goal Constraints & Verified Evidence
// =============================================================================
func TestM3_GoalLedger_CompactionPreservesConstraintsAndEvidence(t *testing.T) {
	scope := NewActionScope("readonly", []EffectKind{EffectRead}, nil, "/ws")
	ledger := ReconcileGoalLedgerTurn(nil, GoalReconcileInput{
		SessionID: "sess_compact",
		Proposal: &TurnExecutionProposal{
			GoalCategory: GoalCategoryExternalResearch,
			GoalAction:   GoalActionNew,
			Objective:    "Collect 10 papers published today",
			TargetCount:  10,
			TimeWindow:   "today",
			Timezone:     "+07:00",
			ResourceType: "arxiv_paper",
		},
		EffectiveScope: scope,
	})
	refCompactNow := time.Date(2026, 12, 2, 12, 0, 0, 0, time.FixedZone("+07:00", 7*3600))
	ledger.ReferenceTime = &refCompactNow
	ledger.RecordTurnEvidence(nil, &HostStructuredEvidenceLedger{
		HostObserved: true,
		Records: []HostStructuredEvidenceRecord{
			{Identity: "arxiv:2612.10001", URL: "https://arxiv.org/abs/2612.10001", ResourceType: "arxiv_paper", PublishedAt: "2026-12-02T01:00:00Z"},
			{Identity: "arxiv:2612.10002", URL: "https://arxiv.org/abs/2612.10002", ResourceType: "arxiv_paper", PublishedAt: "2026-12-02T02:00:00Z"},
			{Identity: "arxiv:2612.10003", URL: "https://arxiv.org/abs/2612.10003", ResourceType: "arxiv_paper", PublishedAt: "2026-12-02T03:00:00Z"},
		},
	}, "/ws", true)

	cs := &CompactionState{Version: compactionStateVersion, SessionID: "sess_compact"}
	cs.SyncGoalLedger(ledger)
	ch := &ContextHistory{
		messages: []map[string]any{
			{"role": "system", "content": "sys"},
			{"role": "user", "content": "Xin chào", turnGoalCategoryMsgKey: string(GoalCategoryConversational)},
			{"role": "assistant", "content": "Chào bạn!"},
			{"role": "user", "content": "Collect 10 papers published today"},
			{"role": "assistant", "content": strings.Repeat("intermediate search log batch 1 ", 250)},
			{"role": "user", "content": "kiểm tra thêm nguồn"},
			{"role": "assistant", "content": strings.Repeat("intermediate search log batch 2 ", 250)},
			{"role": "user", "content": "tìm tiếp đi"},
		},
	}
	ch.SetCompactionState(cs)
	ch.CompactNow(256, 64, nil)

	rendered := ch.CompactionState().RenderForContext(4096)
	for _, mustKeep := range []string{
		"target_count=10 (verified=3, remaining=7)",
		"time_window=today",
		"timezone=+07:00",
		"resource_type=arxiv_paper",
		"https://arxiv.org/abs/2612.10001",
		"https://arxiv.org/abs/2612.10003",
	} {
		if !strings.Contains(rendered, mustKeep) {
			t.Fatalf("compacted context dropped required GoalLedger state %q:\n%s", mustKeep, rendered)
		}
	}
}

// =============================================================================
// M3-08: ERTB & Native, Assistant & Vibe, Full/Ask/Plan Authority Clamping
// =============================================================================
func TestM3_GoalLedger_ERTBAndNative_AssistantAndVibe_Modes(t *testing.T) {
	ws := t.TempDir()
	for _, transport := range []string{"native", "text"} {
		for _, permMode := range []string{"plan", "ask", "full"} {
			for _, prefix := range []string{"asst_", "vibe_"} {
				name := fmt.Sprintf("%s_%s_%s", prefix, transport, permMode)
				t.Run(name, func(t *testing.T) {
					srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						writeM2OpenAISSE(w, `<turn_contract>{"expectation":"state_change","capabilities":["project_read","project_write"],"goal_category":"coding","goal_action":"new","objective":"Refactor helper","target_files":["helper.go"]}</turn_contract>I have inspected the plan.`, nil)
					}))
					defer srv.Close()

					rt := newM2TestRuntime(t, srv.URL, ws, transport, permMode, nil)
					plan, err := rt.Execute(context.Background(), prefix+name, "Refactor helper.go", "", nil)
					// Zero tools executed on an open coding obligation MUST NOT be marked COMPLETED!
					if err == nil && plan != nil && (plan.TaskCompleted || plan.TaskStatus == "COMPLETED") {
						t.Fatalf("zero-tool coding goal MUST NOT be marked COMPLETED, got %s", plan.TaskStatus)
					}
					gl := rt.GetSessionGoalLedger(prefix + name)
					if gl == nil && plan != nil {
						gl = plan.GoalLedger
					}
					if gl == nil || gl.ActiveGoal == nil {
						t.Fatalf("expected GoalLedger active goal (err=%v, plan=%+v)", err, plan)
					}
					// In plan mode, model's state_change proposal MUST be clamped to inspection_report (never grants write!)
					if permMode == "plan" && gl.ActiveGoal.RequiresStateMutation {
						t.Fatalf("plan mode MUST NOT allow GoalLedger RequiresStateMutation=true")
					}
				})
			}
		}
	}
}

// =============================================================================
// M3 Benchmark: GoalLedger Reconciliation & Prompt Projection Overhead
// =============================================================================
func BenchmarkM3GoalLedgerReconcileAndProject(b *testing.B) {
	scope := NewActionScope("readonly", []EffectKind{EffectRead}, nil, "/ws")
	prop := &TurnExecutionProposal{
		Expectation:          ExpectationInspectionReport,
		Capabilities:         []ActionCapability{CapProjectRead},
		GoalCategory:         GoalCategoryExternalResearch,
		GoalAction:           GoalActionNew,
		Objective:            "Collect 10 papers published today",
		TargetCount:          10,
		TimeWindow:           "today",
		Timezone:             "+07:00",
		ResourceType:         "arxiv_paper",
		RequiresToolEvidence: true,
	}
	ev := &HostStructuredEvidenceLedger{
		HostObserved: true,
		Records: []HostStructuredEvidenceRecord{
			{Identity: "arxiv:2612.00001", URL: "https://arxiv.org/abs/2612.00001", PublishedAt: "2026-12-02T01:00:00Z"},
			{Identity: "arxiv:2612.00002", URL: "https://arxiv.org/abs/2612.00002", PublishedAt: "2026-12-02T02:00:00Z"},
			{Identity: "arxiv:2612.00003", URL: "https://arxiv.org/abs/2612.00003", PublishedAt: "2026-12-02T03:00:00Z"},
		},
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		l := ReconcileGoalLedgerTurn(nil, GoalReconcileInput{
			SessionID:      "bench_sess",
			Proposal:       prop,
			EffectiveScope: scope,
		})
		l.RecordTurnEvidence(nil, ev, "/ws", true)
		_ = ProjectPrompt(PromptComposeInput{
			Role:             PromptRoleAssistant,
			PermissionMode:   "ask",
			WorkspaceRoot:    "/ws",
			ActiveScope:      scope,
			HostCeiling:      scope,
			ActiveGoalLedger: l,
		})
	}
}
