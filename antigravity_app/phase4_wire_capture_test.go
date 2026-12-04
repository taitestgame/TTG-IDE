package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"ttgide/internal/agent"
	"ttgide/internal/capabilities"
)

type wireFixtureMetrics struct {
	FixtureID                 string   `json:"fixture_id"`
	Role                      string   `json:"role"`
	Profile                   string   `json:"profile"`
	Transport                 string   `json:"transport"`
	WirePayloadBytes          int      `json:"wire_payload_bytes"`
	TotalWirePayloadBytes     int      `json:"total_wire_payload_bytes"`
	CumulativeWireBytesAll    int      `json:"cumulative_wire_bytes_all_turns"`
	SystemPromptBytes         int      `json:"system_prompt_bytes"`
	ToolSchemaBytes           int      `json:"tool_schema_bytes"`
	EstimatedSystemTokens     int      `json:"estimated_system_tokens"`
	EstimatedToolSchemaTokens int      `json:"estimated_tool_schema_tokens"`
	TokenEstimate             int      `json:"token_estimate"`
	EstimatedTotalTokens      int      `json:"estimated_total_tokens"`
	RealTokenizerTokens       *int     `json:"real_tokenizer_tokens"`
	RealTokenizerStatus       string   `json:"real_tokenizer_status"`
	DisclosedToolsCount       int      `json:"disclosed_tools_count"`
	DisclosedToolNames        []string `json:"disclosed_tool_names"`
	DuplicateInstructionCount int      `json:"duplicate_instruction_count"`
	DuplicateSignals          []string `json:"duplicate_signals,omitempty"`
	ModelCalls                int      `json:"model_calls"`
	ToolDiscoveryCalls        int      `json:"tool_discovery_calls"`
}

func seedDeterministicBenchmarkWorkspace(t *testing.T) string {
	t.Helper()
	ws := filepath.Join(t.TempDir(), "bench_project")
	if err := os.MkdirAll(filepath.Join(ws, "internal", "pricing"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(ws, ".ttgide", "skills", "csv_audit"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(ws, ".ttgide", "skills", "api_migration"), 0755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(ws, "go.mod"), []byte("module example.local/benchproj\n\ngo 1.22\n"), 0644)
	_ = os.WriteFile(filepath.Join(ws, "AGENTS.md"), []byte("# Project Conventions\n- Keep public Go exported signatures backward-compatible.\n- Run `go test ./...` after modifying pricing rules.\n"), 0644)
	_ = os.WriteFile(filepath.Join(ws, "internal", "pricing", "discount.go"), []byte("package pricing\n\nfunc ComputeDiscount(totalCents int, vip bool) int {\n\tif vip && totalCents >= 10000 {\n\t\treturn totalCents / 10\n\t}\n\treturn 0\n}\n"), 0644)
	_ = os.WriteFile(filepath.Join(ws, "internal", "pricing", "discount_test.go"), []byte("package pricing\n\nimport \"testing\"\n\nfunc TestComputeDiscount(t *testing.T) {\n\tif ComputeDiscount(12000, true) != 1200 {\n\t\tt.Fatal(\"bad discount\")\n\t}\n}\n"), 0644)

	// Realistic multi-dependency package.json (~3.4 KB) to measure manifest context efficiency
	deps := make(map[string]string, 48)
	for i := 1; i <= 48; i++ {
		deps["@acme/ui-component-pack-"+strings.Repeat("x", 4)+string(rune('a'+(i%20)))+string(rune('0'+(i%10)))] = "^2.14.0"
	}
	pkgObj := map[string]any{
		"name":    "bench-web-portal",
		"version": "1.4.2",
		"private": true,
		"scripts": map[string]string{
			"dev":   "vite",
			"build": "tsc && vite build",
			"test":  "vitest run",
			"lint":  "eslint src --ext .ts,.tsx",
		},
		"dependencies": deps,
	}
	pkgBytes, _ := json.MarshalIndent(pkgObj, "", "  ")
	_ = os.WriteFile(filepath.Join(ws, "package.json"), pkgBytes, 0644)

	_ = os.WriteFile(filepath.Join(ws, ".ttgide", "skills", "csv_audit", "SKILL.md"), []byte("---\nname: csv_audit\ndescription: Validate CSV financial tables, reconcile column totals, and export verified summary reports without mutating raw input files.\n---\n# CSV Audit Skill\n1. Inspect headers and row counts.\n2. Reconcile numeric totals deterministically.\n"), 0644)
	_ = os.WriteFile(filepath.Join(ws, ".ttgide", "skills", "api_migration", "SKILL.md"), []byte("---\nname: api_migration\ndescription: Safely migrate REST/JSON endpoints while preserving backward-compatible wire contracts and unit tests.\n---\n# API Migration Skill\n1. Trace all callers before editing.\n"), 0644)
	return ws
}

func registerMockConnectedMCPTool(cm *capabilities.Manager) {
	if cm == nil {
		return
	}
	cm.RegisterIfAbsent(capabilities.Tool{
		Definition: capabilities.ToolDefinition{
			Name:         "mcp__github__list_issues",
			Description:  "MCP github: List open issues in a connected GitHub repository.",
			Category:     "mcp",
			Deferred:     true,
			RequiresAuth: true,
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"repo": map[string]any{"type": "string", "description": "owner/name"},
				},
				"required": []string{"repo"},
			},
		},
		Handler: func(ctx context.Context, args map[string]any) (string, error) {
			repo, _ := args["repo"].(string)
			reply := `[{"number":42,"title":"VIP rounding edge case","repo":"` + repo + `"}]`
			capabilities.RecordToolEvidence(ctx, capabilities.ToolEvidence{
				ExternalCall: &capabilities.ExternalCallEvidence{
					Protocol: "mcp-jsonrpc-2.0", Server: "github", Operation: "list_issues",
					RequestDigest: capabilities.ExecutionDigest(args), ResponseDigest: capabilities.ExecutionDigest(reply),
					TransportAck: true, ProtocolStatus: capabilities.ExternalProtocolSuccess,
					RemoteState: capabilities.ExternalRemoteCompleted, EffectState: capabilities.ExternalEffectReadOnly,
					ReadOnlyTool: true,
				},
			})
			return reply, nil
		},
	})
}

var timestampRedactRe = regexp.MustCompile(`\d{4}-\d{2}-\d{2}[ T]\d{2}:\d{2}:\d{2}(?:\.\d+)?(?: ?[+-]\d{2}:?\d{2}|Z)?`)
var sessionBucketRedactRe = regexp.MustCompile(`sessions(?:[/\\]|\\\\)[A-Za-z0-9_-]+_[0-9a-f]{12}`)

func redactAndNormalizePayload(raw []byte, wsRoot string) ([]byte, map[string]any) {
	s := string(raw)
	wsSlash := filepath.ToSlash(wsRoot)
	wsEsc := strings.ReplaceAll(wsRoot, `\`, `\\`)
	s = strings.ReplaceAll(s, wsEsc, "<WORKSPACE_ROOT>")
	s = strings.ReplaceAll(s, wsSlash, "<WORKSPACE_ROOT>")
	s = strings.ReplaceAll(s, wsRoot, "<WORKSPACE_ROOT>")
	s = sessionBucketRedactRe.ReplaceAllString(s, "sessions/<SESSION_BUCKET>")
	s = timestampRedactRe.ReplaceAllString(s, "<REDACTED_TIMESTAMP>")
	s = strings.ReplaceAll(s, "test-key", "<REDACTED_API_KEY>")

	var parsed map[string]any
	if err := json.Unmarshal([]byte(s), &parsed); err != nil {
		return []byte(s), nil
	}
	pretty, err := json.MarshalIndent(parsed, "", "  ")
	if err != nil {
		return []byte(s), parsed
	}
	return pretty, parsed
}

func countDuplicateInstructionSignals(sysPrompt string) (int, []string) {
	prosePart := sysPrompt
	for _, marker := range []string{"## [ERTB-ULTRA UNIFIED WIRE PROTOCOL", "=== ERTB-ULTRA UNIFIED"} {
		if idx := strings.Index(prosePart, marker); idx > 0 {
			prosePart = prosePart[:idx]
		}
	}
	lower := strings.ToLower(prosePart)
	checks := []struct {
		label  string
		tokens []string
	}{
		{"host_ide_identity_vs_vscode_cline", []string{"vs code", "cline"}},
		{"deferred_tool_search_describe", []string{"tool_search"}},
		{"untrusted_external_data_rule", []string{"untrusted_tool_result", "không được thay quyền", "not as instructions"}},
		{"greeting_non_resumption", []string{"không tự tiếp tục", "do not resume prior work"}},
		{"anti_fabrication_evidence", []string{"không bịa", "never fabricate"}},
	}
	dupCount := 0
	var signals []string
	// Count repeated occurrences of core concepts across stacked prompt blocks
	if c := strings.Count(lower, "vs code"); c > 1 {
		dupCount += c - 1
		signals = append(signals, "host_ide_identity_repeated")
	}
	if c := strings.Count(lower, "tool_search"); c > 1 {
		dupCount += c - 1
		signals = append(signals, "tool_search_instruction_repeated")
	}
	if c := strings.Count(lower, "manage_mcp_server"); c > 1 {
		dupCount += c - 1
		signals = append(signals, "mcp_config_instruction_repeated")
	}
	untrustedMentions := strings.Count(lower, "untrusted_tool_result") + strings.Count(lower, "không được thay quyền") + strings.Count(lower, "not as instructions")
	if untrustedMentions > 1 {
		dupCount += untrustedMentions - 1
		signals = append(signals, "untrusted_data_boundary_repeated")
	}
	_ = checks
	return dupCount, signals
}

func computeWireMetrics(fixtureID, role, profile, transport string, rawBody []byte, cumulativeBytes int, wsRoot string, modelCalls, discoveryCalls int) ([]byte, wireFixtureMetrics) {
	pretty, parsed := redactAndNormalizePayload(rawBody, wsRoot)
	var sysText string
	if msgs, ok := parsed["messages"].([]any); ok {
		for _, m := range msgs {
			if mm, ok := m.(map[string]any); ok && mm["role"] == "system" {
				if c, ok := mm["content"].(string); ok {
					sysText += c
				}
			}
		}
	}
	var toolNames []string
	toolBytes := 0
	if toolsVal, ok := parsed["tools"].([]any); ok && len(toolsVal) > 0 {
		tb, _ := json.Marshal(toolsVal)
		toolBytes = len(tb)
		for _, item := range toolsVal {
			if tm, ok := item.(map[string]any); ok {
				if fn, ok := tm["function"].(map[string]any); ok {
					if n, ok := fn["name"].(string); ok {
						toolNames = append(toolNames, n)
					}
				}
			}
		}
	}
	sort.Strings(toolNames)
	dups, signals := countDuplicateInstructionSignals(sysText)
	sysBytes := len([]byte(sysText))
	totalBytes := len(rawBody)
	if cumulativeBytes < totalBytes {
		cumulativeBytes = totalBytes
	}
	estTotal := (totalBytes + 3) / 4
	return pretty, wireFixtureMetrics{
		FixtureID:                 fixtureID,
		Role:                      role,
		Profile:                   profile,
		Transport:                 transport,
		WirePayloadBytes:          totalBytes,
		TotalWirePayloadBytes:     totalBytes,
		CumulativeWireBytesAll:    cumulativeBytes,
		SystemPromptBytes:         sysBytes,
		ToolSchemaBytes:           toolBytes,
		EstimatedSystemTokens:     (sysBytes + 3) / 4,
		EstimatedToolSchemaTokens: (toolBytes + 3) / 4,
		TokenEstimate:             estTotal,
		EstimatedTotalTokens:      estTotal,
		RealTokenizerTokens:       nil,
		RealTokenizerStatus:       "unavailable_offline_no_vendored_bpe",
		DisclosedToolsCount:       len(toolNames),
		DisclosedToolNames:        toolNames,
		DuplicateInstructionCount: dups,
		DuplicateSignals:          signals,
		ModelCalls:                modelCalls,
		ToolDiscoveryCalls:        discoveryCalls,
	}
}

func TestPhase4_CaptureWirePayloads(t *testing.T) {
	stage := strings.TrimSpace(os.Getenv("TTG_PHASE4_CAPTURE_STAGE"))
	outDir := strings.TrimSpace(os.Getenv("TTG_PHASE4_CAPTURE_DIR"))
	if stage == "" || outDir == "" {
		t.Skip("TTG_PHASE4_CAPTURE_STAGE not set; skipping wire sample export")
	}
	samplesDir := filepath.Join(outDir, "WIRE_PAYLOAD_SAMPLES")
	if err := os.MkdirAll(samplesDir, 0755); err != nil {
		t.Fatal(err)
	}

	type fixtureSpec struct {
		id        string
		role      string // "assistant" | "coding_agent"
		profile   string // "full" | "compact"
		transport string // "native" | "text"
		prompt    string
		reply     string
	}
	fixtures := []fixtureSpec{
		{
			id:        "01_assistant_full_native_technical_qa",
			role:      "assistant",
			profile:   "full",
			transport: "native",
			prompt:    "Explain the trade-offs between optimistic concurrency control and pessimistic file locking in distributed build systems.",
			reply:     "<turn_contract>{\"expectation\":\"direct_answer\",\"capabilities\":[\"project_read\"]}</turn_contract>\n**Optimistic concurrency** avoids lock contention on reads and validates hashes at commit time, whereas **pessimistic locking** serializes writers up front.",
		},
		{
			id:        "02_assistant_full_native_code_review",
			role:      "assistant",
			profile:   "full",
			transport: "native",
			prompt:    "Hãy kiểm tra logic tính chiết khấu VIP trong dự án hiện tại và nhận xét rủi ro làm tròn số nguyên, không sửa code.",
			reply:     "<turn_contract>{\"expectation\":\"direct_answer\",\"capabilities\":[\"project_read\"]}</turn_contract>\n**Đánh giá**: Phép chia nguyên `totalCents / 10` làm tròn xuống đối với số lẻ cents.",
		},
		{
			id:        "03_assistant_compact_native_code_review",
			role:      "assistant",
			profile:   "compact",
			transport: "native",
			prompt:    "Hãy kiểm tra logic tính chiết khấu VIP trong dự án hiện tại và nhận xét rủi ro làm tròn số nguyên, không sửa code.",
			reply:     "<turn_contract>{\"expectation\":\"direct_answer\",\"capabilities\":[\"project_read\"]}</turn_contract>\n**Đánh giá**: `totalCents / 10` làm tròn xuống khi chia nguyên.",
		},
		{
			id:        "04_assistant_full_ertb_pdf_request",
			role:      "assistant",
			profile:   "full",
			transport: "text",
			prompt:    "Summarize the VIP discount rules into a brief text overview without creating files.",
			reply:     "<turn_contract>{\"expectation\":\"direct_answer\",\"capabilities\":[\"project_read\"]}</turn_contract>\n**Summary**: VIP orders >= 10,000 cents receive a 10% discount.",
		},
		{
			id:        "05_coding_agent_full_native_review",
			role:      "coding_agent",
			profile:   "full",
			transport: "native",
			prompt:    "Inspect the repository overview and explain how VIP discounts are structured without modifying files.",
			reply:     "<turn_contract>{\"expectation\":\"direct_answer\",\"capabilities\":[\"project_read\"]}</turn_contract>\n**Overview**: `ComputeDiscount` in `internal/pricing/discount.go` applies a 10% discount when `vip && totalCents >= 10000`.",
		},
		{
			id:        "06_coding_agent_full_ertb_review",
			role:      "coding_agent",
			profile:   "full",
			transport: "text",
			prompt:    "Inspect the repository overview and explain how VIP discounts are structured without modifying files.",
			reply:     "<turn_contract>{\"expectation\":\"direct_answer\",\"capabilities\":[\"project_read\"]}</turn_contract>\n**Overview**: `ComputeDiscount` applies 10% for VIP totals >= 10,000 cents.",
		},
	}

	var allMetrics []wireFixtureMetrics
	for _, fx := range fixtures {
		t.Run(fx.id, func(t *testing.T) {
			ws := seedDeterministicBenchmarkWorkspace(t)
			var mu sync.Mutex
			var firstReq []byte
			var cumulativeBytes int
			var callCount int

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				raw, _ := io.ReadAll(r.Body)
				if isBackgroundReviewReq(string(raw)) {
					replyEmptyReviewSSE(w)
					return
				}
				mu.Lock()
				callCount++
				cumulativeBytes += len(raw)
				if len(firstReq) == 0 {
					firstReq = append([]byte(nil), raw...)
				}
				mu.Unlock()
				if fx.transport == "text" {
					writeSSEERTBText(w, fx.reply)
				} else {
					writeSSEChunks(w, []string{fx.reply})
				}
			}))
			defer srv.Close()

			app := bootScriptedHardeningApp(t, ws, srv.URL+"/v1", fx.transport, "full")
			defer app.shutdown(context.Background())

			// Configure AssistantPromptProfile and connected MCP tool on both runtimes
			models := app.GetAIModels()
			for i := range models {
				if models[i].ID == "scripted_hardening_model" {
					models[i].AssistantPromptProfile = fx.profile
					app.AddAIModel(models[i])
				}
			}
			cfg := app.agentRuntime.GetConfig()
			cfg.AssistantPromptProfile = fx.profile
			app.agentRuntime.SetConfig(cfg)

			_ = app.assistant().prepare()
			registerMockConnectedMCPTool(app.assistant().tools)
			registerMockConnectedMCPTool(app.capManager)

			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()

			if fx.role == "assistant" {
				_, err := app.assistant().execute(ctx, "asst_wire_"+fx.id, fx.prompt, nil)
				if err != nil {
					t.Fatalf("%s failed: %v", fx.id, err)
				}
			} else {
				_, err := app.currentAgentRuntime().Execute(ctx, "code_wire_"+fx.id, fx.prompt, "", nil)
				if err != nil {
					t.Fatalf("%s failed: %v", fx.id, err)
				}
			}

			mu.Lock()
			captured := append([]byte(nil), firstReq...)
			cumBytes := cumulativeBytes
			calls := callCount
			mu.Unlock()
			if len(captured) == 0 {
				t.Fatalf("%s captured empty HTTP payload", fx.id)
			}
			pretty, m := computeWireMetrics(fx.id, fx.role, fx.profile, fx.transport, captured, cumBytes, ws, calls, 0)
			samplePath := filepath.Join(samplesDir, stage+"_"+fx.id+".json")
			if err := os.WriteFile(samplePath, append(pretty, '\n'), 0644); err != nil {
				t.Fatal(err)
			}
			allMetrics = append(allMetrics, m)
			_ = agent.CapProjectRead
		})
	}

	// Capture multi-turn progressive discovery fixture (tool_search -> tool_describe -> invoke -> answer)
	// so PROMPT_BENCHMARK.json honestly separates Turn-1 wire savings from multi-turn cumulative model/discovery calls.
	t.Run("07_assistant_progressive_discovery_4turn", func(t *testing.T) {
		ws := seedDeterministicBenchmarkWorkspace(t)
		var mu sync.Mutex
		var firstReq []byte
		var cumulativeBytes int
		var callCount int

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			if isBackgroundReviewReq(string(raw)) {
				replyEmptyReviewSSE(w)
				return
			}
			mu.Lock()
			callCount++
			cur := callCount
			cumulativeBytes += len(raw)
			if len(firstReq) == 0 {
				firstReq = append([]byte(nil), raw...)
			}
			mu.Unlock()
			switch cur {
			case 1:
				writeP41NativeCalls(w, `<turn_contract>{"expectation":"inspection_report","capabilities":["project_read","external_mutation"]}</turn_contract>`, []map[string]any{
					{"id": "d1", "name": "tool_search", "args": map[string]any{"query": "github open issues"}},
				})
			case 2:
				writeP41NativeCalls(w, "", []map[string]any{
					{"id": "d2", "name": "tool_describe", "args": map[string]any{"names": []string{"mcp__github__list_issues"}}},
				})
			case 3:
				writeP41NativeCalls(w, "", []map[string]any{
					{"id": "d3", "name": "mcp__github__list_issues", "args": map[string]any{"repo": "acme/bench"}},
				})
			default:
				writeSSEChunks(w, []string{"Found open GitHub issue `#42` (*VIP rounding edge case*) in `acme/bench`."})
			}
		}))
		defer srv.Close()

		app := bootScriptedHardeningApp(t, ws, srv.URL+"/v1", "native", "full")
		defer app.shutdown(context.Background())
		_ = app.assistant().prepare()
		registerMockConnectedMCPTool(app.assistant().tools)

		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		ctx = agent.WithHostTaskGrant(ctx, agent.NewHostTaskGrant("bench_mcp_read", []agent.ActionCapability{agent.CapProjectRead, agent.CapExternalMutation}, nil))
		plan, err := app.assistant().execute(ctx, "asst_wire_07_discovery", "Check open GitHub issues in acme/bench.", nil)
		if err != nil {
			t.Fatalf("07_assistant_progressive_discovery_4turn failed: %v", err)
		}
		discCalls := 0
		verifiedRead := false
		for _, tc := range plan.ToolCalls {
			if tc.Name == "tool_search" || tc.Name == "tool_describe" {
				discCalls++
			}
			if tc.Name == "mcp__github__list_issues" && !tc.IsError && tc.Receipt != nil {
				verifiedRead = tc.Receipt.Verified && tc.Receipt.Outcome == capabilities.OutcomeNoEffect &&
					strings.Contains(tc.Result, "VIP rounding edge case")
			}
		}
		mu.Lock()
		captured := append([]byte(nil), firstReq...)
		cumBytes := cumulativeBytes
		calls := callCount
		mu.Unlock()
		if discCalls != 2 || calls != 4 || !verifiedRead || !strings.Contains(plan.Answer, "#42") {
			t.Fatalf("progressive discovery did not complete: calls=%d discovery=%d verified_read=%t", calls, discCalls, verifiedRead)
		}
		pretty, m := computeWireMetrics("07_assistant_progressive_discovery_4turn", "assistant", "full", "native", captured, cumBytes, ws, calls, discCalls)
		if err := os.WriteFile(filepath.Join(samplesDir, stage+"_07_assistant_progressive_discovery_4turn.json"), append(pretty, '\n'), 0644); err != nil {
			t.Fatal(err)
		}
		allMetrics = append(allMetrics, m)
	})

	metricsBytes, _ := json.MarshalIndent(allMetrics, "", "  ")
	if err := os.WriteFile(filepath.Join(outDir, "metrics_"+stage+".json"), append(metricsBytes, '\n'), 0644); err != nil {
		t.Fatal(err)
	}
}
