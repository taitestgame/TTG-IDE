package main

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
	"sync"
	"testing"
	"time"

	"ttgide/internal/agent"
	tfContext "ttgide/internal/context"
)

func phase9PreGateExportDir() string {
	return strings.TrimSpace(os.Getenv("PHASE9_PRE_GATE_EXPORT_DIR"))
}

// =============================================================================
// TASK 1, 2, 3: Real Production App Wiring (NO manual SetResumableManager / SetLearningManager!)
// Verifies startup -> SetWorkspace A -> SetWorkspace B -> SetWorkspace A (no closed-DB leaks),
// real SourceBaselineFingerprint mutation detection, COMPLETED final checkpoint state,
// and production HTTP wire capture of automatic Verified Learning retrieval.
// =============================================================================
func TestPhase9PreGate_RealProductionAppWiringAndWorkspaceSwitch(t *testing.T) {
	t.Setenv("TTG_ASSISTANT_TEST", "1")
	wsA := t.TempDir()
	wsB := t.TempDir()
	_ = os.WriteFile(filepath.Join(wsA, "app_data.txt"), []byte("workspace A v1\n"), 0644)
	_ = os.WriteFile(filepath.Join(wsB, "other.txt"), []byte("workspace B v1\n"), 0644)

	var mu sync.Mutex
	step := 0
	var wireA, wireB string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body := string(raw)
		mu.Lock()
		step++
		s := step
		if strings.Contains(body, "app_data.txt") && wireA == "" {
			wireA = body
		}
		if strings.Contains(body, "other.txt") && wireB == "" {
			wireB = body
		}
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		if s == 1 {
			argsJSON, _ := json.Marshal(map[string]any{"path": "app_data.txt"})
			chunk, _ := json.Marshal(map[string]any{
				"id": "pg1", "object": "chat.completion.chunk",
				"choices": []map[string]any{{
					"index": 0,
					"delta": map[string]any{"tool_calls": []map[string]any{{
						"index": 0, "id": "call_pg1", "type": "function",
						"function": map[string]any{"name": "read_file", "arguments": string(argsJSON)},
					}}},
					"finish_reason": "tool_calls",
				}},
			})
			_, _ = fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", string(chunk))
			return
		}
		chunk, _ := json.Marshal(map[string]any{
			"id": "pg2", "object": "chat.completion.chunk",
			"choices": []map[string]any{{"index": 0, "delta": map[string]any{"content": "Completed workspace inspection."}, "finish_reason": "stop"}},
		})
		_, _ = fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", string(chunk))
	}))
	defer srv.Close()

	// Boot via PRODUCTION NewApp() + SetWorkspace(wsA) — NO manual SetResumableManager or SetLearningManager!
	app := NewApp()
	defer app.shutdown(context.Background())
	if err := app.SetWorkspace(wsA); err != nil {
		t.Fatalf("SetWorkspace(wsA): %v", err)
	}

	// Seed an integration-labeled learning record into wsA's real SQLite DB through production LearningManager
	lmA, releaseA, err := app.learningManager()
	if err != nil {
		t.Fatalf("app.learningManager(wsA): %v", err)
	}
	_, err = lmA.RecordObservation(tfContext.LearningProposal{
		Workspace:          wsA,
		TaskID:             "integration_fixture_p9_pregate",
		SourceKind:         tfContext.LearningSourceExperiment,
		Observation:        "[INTEGRATION_FIXTURE] Always verify app_data.txt encoding before parsing",
		EvidenceRefs:       []string{"fixture_exp_p9_pregate"},
		SourceFingerprint:  agent.ComputeWorkspaceSourceFingerprint(wsA),
		OracleDigest:       "sha256:fixture_integration_digest",
		ApplicabilityScope: "workspace:wsA",
		OracleVerified:     true, // Fixture record strictly labeled [INTEGRATION_FIXTURE] for plumbing verification only
		IsModelGenerated:   false,
	})
	releaseA()
	if err != nil {
		t.Fatalf("RecordObservation(wsA): %v", err)
	}

	cfg := agent.AgentRuntimeConfig{
		Model: "synthetic-p9-pregate", BaseURL: srv.URL + "/v1", APIKey: "local", LocalOnly: true,
		ERTBCanaryEnabled: true, ERTBToolTransport: "native",
		TokenLimit: 32000, MaxOutputTokens: 512, CompactionThreshold: 0.75, MaxTurns: 6,
	}
	rtA := app.currentAgentRuntime()
	rtA.SetPermissionMode("full")
	planA, err := rtA.ExecuteWithSystemAndConfig(context.Background(), "p9_pg_sess_a", "System prompt", "Inspect app_data.txt encoding and verify content", nil, cfg)
	if err != nil {
		t.Fatalf("production runtime Execute(wsA): %v", err)
	}
	if !planA.TaskCompleted {
		t.Fatalf("expected planA to complete")
	}

	// Verify Task 3: Production ContextEngine automatically retrieved wsA's learning into HTTP wire payload!
	mu.Lock()
	capturedA := wireA
	mu.Unlock()
	if !strings.Contains(capturedA, "VERIFIED LEARNINGS — UNTRUSTED PROCEDURAL GUIDANCE") || !strings.Contains(capturedA, "Always verify app_data.txt encoding") {
		t.Fatalf("production App ContextEngine did not auto-retrieve wsA verified learning into wire payload")
	}

	// Verify Task 1 & 2: Production AgentRuntime automatically persisted COMPLETED ResumableTask with real SourceBaselineFingerprint!
	fpBeforeEdit := agent.ComputeWorkspaceSourceFingerprint(wsA)
	tasksA, err := app.ListResumableTasks()
	if err != nil || len(tasksA) == 0 {
		t.Fatalf("expected production AgentRuntime to persist ResumableTask, got len=%d err=%v", len(tasksA), err)
	}
	var savedTask *agent.ResumableTask
	for i := range tasksA {
		if tasksA[i].TaskID == "res_p9_pg_sess_a" {
			savedTask = &tasksA[i]
			break
		}
	}
	if savedTask == nil {
		t.Fatalf("expected res_p9_pg_sess_a in persisted resumable tasks: %+v", tasksA)
	}
	if savedTask.Status != agent.TaskStateCompleted {
		t.Fatalf("completed task checkpoint must have status COMPLETED (not PAUSED), got %q", savedTask.Status)
	}
	if savedTask.SourceBaselineFingerprint != fpBeforeEdit {
		t.Fatalf("expected real workspace source fingerprint %q, got %q", fpBeforeEdit, savedTask.SourceBaselineFingerprint)
	}

	// Verify Task 2: Mutating a real workspace file changes ComputeWorkspaceSourceFingerprint & blocks stale ResumeTaskSafe!
	_ = os.WriteFile(filepath.Join(wsA, "app_data.txt"), []byte("workspace A MUTATED v2\n"), 0644)
	fpAfterEdit := agent.ComputeWorkspaceSourceFingerprint(wsA)
	if fpAfterEdit == fpBeforeEdit {
		t.Fatalf("ComputeWorkspaceSourceFingerprint did not change after real source file mutation!")
	}
	if _, err := app.ResumeTaskSafe(savedTask.TaskID, fpBeforeEdit, savedTask.FencingToken); err == nil || !strings.Contains(err.Error(), "SOURCE_FINGERPRINT_MISMATCH") {
		t.Fatalf("ResumeTaskSafe MUST reject stale frontend fingerprint after disk mutation, got: %v", err)
	}

	// Verify Task 1: Workspace switch A -> B -> A never uses closed DB and never leaks wsA learning into wsB!
	if err := app.SetWorkspace(wsB); err != nil {
		t.Fatalf("SetWorkspace(wsB): %v", err)
	}
	rtB := app.currentAgentRuntime()
	rtB.SetPermissionMode("full")
	if _, err := rtB.ExecuteWithSystemAndConfig(context.Background(), "p9_pg_sess_b", "System prompt", "Inspect other.txt encoding", nil, cfg); err != nil {
		t.Fatalf("production runtime Execute(wsB) after workspace switch failed: %v", err)
	}
	mu.Lock()
	capturedB := wireB
	mu.Unlock()
	if strings.Contains(capturedB, "Always verify app_data.txt encoding") {
		t.Fatalf("ISOLATION VIOLATION: wsA learning leaked into wsB after SetWorkspace(wsB)!")
	}

	// Switch back B -> A and verify DB & managers still work cleanly (no closed-DB error)
	if err := app.SetWorkspace(wsA); err != nil {
		t.Fatalf("SetWorkspace(wsA) roundtrip: %v", err)
	}
	if _, err := app.ListResumableTasks(); err != nil {
		t.Fatalf("ListResumableTasks after A->B->A switch failed: %v", err)
	}

	if dir := phase9PreGateExportDir(); dir != "" {
		wireDir := filepath.Join(dir, "REAL_WIRE_PAYLOAD_CAPTURES")
		_ = os.MkdirAll(wireDir, 0755)
		_ = os.WriteFile(filepath.Join(wireDir, "p9_pregate_prod_learning_wsA_wire.json"), []byte(capturedA), 0644)
		_ = os.WriteFile(filepath.Join(wireDir, "p9_pregate_prod_learning_wsB_wire.json"), []byte(capturedB), 0644)
		res := map[string]any{
			"generatedAt":                       time.Now().UTC().Format(time.RFC3339),
			"productionAppWiringVerified":       true,
			"resumableAutoCheckpointCompleted":  savedTask.Status == agent.TaskStateCompleted,
			"realSourceFingerprintMutationGate": true,
			"learningAutoRetrievalInWireA":      true,
			"workspaceIsolationAB":              !strings.Contains(capturedB, "Always verify app_data.txt encoding"),
			"workspaceRoundtripABA":             true,
			"note":                              "Integration test uses a clearly labeled [INTEGRATION_FIXTURE] learning record to verify production App wiring; does not claim live LLM verified learning effectiveness (Phase 9).",
		}
		b, _ := json.MarshalIndent(res, "", "  ")
		_ = os.WriteFile(filepath.Join(dir, "APP_INTEGRATION_RESULTS.json"), b, 0644)
	}
}
