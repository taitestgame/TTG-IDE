package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	asstPrompt "ttgide/internal/assistant/prompt"
	"ttgide/internal/capabilities"
)

func TestNativeFirstRuntimeGeminiSchemaRecovery(t *testing.T) {
	var searchCalls, fetchCalls, requests atomic.Int32
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fetchCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, buildIncidentJSONItems(10, 1, false))
	}))
	defer source.Close()

	const final = "Đã xác minh đủ 10/10 repository tạo ngày 2026-12-01 từ API có cấu trúc."
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var request struct {
			Tools []struct {
				Declarations []struct {
					Name       string          `json:"name"`
					Parameters json.RawMessage `json:"parameters"`
					JSONSchema json.RawMessage `json:"parametersJsonSchema"`
				} `json:"functionDeclarations"`
			} `json:"tools"`
		}
		if err := json.Unmarshal(body, &request); err != nil {
			t.Errorf("invalid provider request: %v", err)
			http.Error(w, "bad fixture request", 500)
			return
		}
		n := requests.Add(1)
		var declaration = -1
		if len(request.Tools) != 0 {
			for i, tool := range request.Tools[0].Declarations {
				if tool.Name != "search_web" {
					continue
				}
				declaration = i
				switch n {
				case 2:
					if !strings.Contains(string(tool.Parameters), `"minimum":0`) ||
						!strings.Contains(string(tool.Parameters), `"maximum":0`) {
						t.Error("initial declaration did not preserve singleton integer bounds")
					}
				case 3:
					if !strings.Contains(string(tool.JSONSchema), `"enum":[0]`) || len(tool.Parameters) != 0 {
						t.Error("recovered declaration did not preserve the canonical integer enum")
					}
				}
			}
		}
		if n == 2 || n == 3 {
			if declaration < 0 || strings.Count(string(body), `"functionResponse"`) != 1 ||
				!strings.Contains(string(body), "search_web_metadata_json") || searchCalls.Load() != 1 || fetchCalls.Load() != 0 {
				t.Errorf("turn %d did not contain exactly the committed search result", n)
			}
		}
		if n == 2 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			message := fmt.Sprintf("Invalid value at 'tools[0].function_declarations[%d].parameters.properties[1].value.enum[0]' (TYPE_STRING), 0", declaration)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": 400, "status": "INVALID_ARGUMENT", "message": message}})
			return
		}

		w.Header().Set("Content-Type", "text/event-stream")
		switch n {
		case 1:
			_, _ = io.WriteString(w, makeGeminiSSEChunks([]string{
				`<turn_contract>{"expectation":"inspection_report","capabilities":["project_read"],"target_files":[],"expected_deliverables":[],"goal_category":"external_research","goal_action":"new","target_count":10,"time_window":"today","timezone":"+07:00","timestamp_field":"created","resource_type":"repository","requires_tool_evidence":true}</turn_contract>`,
			}, map[string]any{"name": "search_web", "args": map[string]any{
				"query": "created:2026-12-01", "num_results": 10, "time_range": "today", "offset": 0,
			}}, 1200, 50))
		case 3:
			_, _ = io.WriteString(w, makeGeminiSSEChunks(nil, map[string]any{"name": "fetch_web_request", "args": map[string]any{
				"url": source.URL + "/search?q=created:2026-12-01&per_page=10",
			}}, 1500, 50))
		case 4:
			if fetchCalls.Load() != 1 || strings.Count(string(body), `"functionResponse"`) != 2 {
				t.Error("verified source result missing from final request")
			}
			_, _ = io.WriteString(w, makeGeminiSSEChunks([]string{final}, nil, 1800, 40))
		default:
			t.Errorf("unexpected provider request %d", n)
			http.Error(w, "unexpected request", 500)
		}
	}))
	defer provider.Close()

	rt, manager := newAutonomousTestRuntime(t, provider.URL, "gemini-native", "native", "")
	search, _ := manager.GetDefinition("search_web")
	search.Parameters["properties"].(map[string]any)["offset"] = map[string]any{"type": "integer", "enum": []int{0}}
	manager.Register(capabilities.Tool{
		Definition: search,
		Handler: func(context.Context, map[string]any) (string, error) {
			searchCalls.Add(1)
			return "### Search\n<search_web_metadata_json>\n" +
				`{"requested_count":10,"retrieved_count":1,"verified_matched_count":0,"unverified_count":1,"partial_result":true,"time_range":"today","date_field":"created"}` +
				"\n</search_web_metadata_json>", nil
		},
	})

	refTime := time.Date(2026, 12, 1, 20, 30, 0, 0, time.FixedZone("+07", 7*3600))
	seed := NewGoalLedger("asst_gemini_schema_retest")
	seed.ReferenceTime = &refTime
	rt.sessions.setGoalLedger(seed.SessionID, seed)
	sys := asstPrompt.BuildTurnSystemPromptForProfile("full", "", "", refTime)
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	plan, err := rt.ExecuteWithSystemAndConfig(ctx, seed.SessionID, sys, "Tìm cho tôi 10 repository mới nhất hôm nay", nil, rt.GetConfig())
	if err != nil || plan == nil {
		t.Fatalf("runtime result: %v", err)
	}
	if requests.Load() != 4 || searchCalls.Load() != 1 || fetchCalls.Load() != 1 {
		t.Fatalf("exactly-once failed: provider=%d search=%d fetch=%d", requests.Load(), searchCalls.Load(), fetchCalls.Load())
	}
	if plan.GoalLedger == nil || plan.GoalLedger.ActiveGoal == nil || plan.GoalLedger.ActiveGoal.Constraints.TimeWindow != "today" ||
		plan.GoalLedger.ActiveGoal.Constraints.TargetCount != 10 || plan.GoalLedger.ActiveGoal.VerifiedCount != 10 ||
		plan.StructuredEvidence == nil || plan.StructuredEvidence.UniqueVerifiedRecords != 10 || plan.TaskCompleted || plan.StopReason != StopResearchRanking ||
		!strings.Contains(plan.Answer, "10 / 10") || strings.Count(plan.Answer, "source=fetch_web_request") != 10 ||
		!strings.Contains(plan.Answer, "team10/repo-10") || plan.ProviderFailure != nil {
		t.Fatalf("count validation or ranking gate failed: answer=%q status=%s goal=%+v evidence=%+v", plan.Answer, plan.TaskStatus, plan.GoalLedger, plan.StructuredEvidence)
	}
	t.Logf("verified answer: %s", plan.Answer)
}

func TestNativeForensicDefaultsAndRetention(t *testing.T) {
	t.Setenv("TTG_AI_WIRE_LOG_MODE", "")
	if currentWireLogMode() != WireLogModeMetadata {
		t.Fatal("raw diagnostics were enabled by default")
	}
	t.Setenv("TTG_AI_WIRE_LOG_MODE", "diagnostic_full")
	if currentWireLogMode() != WireLogModeDiagnostic {
		t.Fatal("diagnostic opt-in was not honored")
	}
	path := filepath.Join(t.TempDir(), "ai_traffic.log")
	for i := 0; i < maxWireLogBackups+2; i++ {
		f, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		err = f.Truncate(maxWireLogBytes)
		_ = f.Close()
		if err != nil {
			t.Fatal(err)
		}
		rotateWireLogIfNeeded(path)
	}
	backups, err := filepath.Glob(path + ".*")
	if err != nil || len(backups) != maxWireLogBackups {
		t.Fatalf("unexpected diagnostic retention: %v %v", backups, err)
	}
}
