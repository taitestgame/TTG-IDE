package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestNativeSearchFinalAnswerOmitsInternalCoverageCounter(t *testing.T) {
	const searchResult = "### Search Results for: query\nverified_matched=1/10\ncutoff=2026-01-20\n\n1. [Public source](https://example.test)\n   - published_at=2026-01-20\n\n<search_web_metadata_json>\n{}\n</search_web_metadata_json>"
	receipt := &ExecutionReceipt{CanonicalID: "search_web", Metadata: map[string]string{"search_evidence_present": "true"}}
	projected := nativeSearchResultForModel(searchResult, receipt)
	if strings.Contains(projected, "verified_matched") || strings.Contains(projected, "metadata_json") ||
		!strings.Contains(projected, "published_at=2026-01-20") || !strings.Contains(projected, "https://example.test") {
		t.Fatalf("expected evidence links and dates without search telemetry: %q", projected)
	}
	answer := json.RawMessage(`{"role":"assistant","content":"Candidate result with a source link."}`)
	mixed := nativeSearchCoverage{requested: 10}
	mixed.observe(ExecutionReceipt{CanonicalID: "read_file"})
	if !mixed.onlyUnverified() {
		t.Fatal("reading a workspace file must not verify the web search")
	}
	withDiagnostics := json.RawMessage(`{"role":"assistant","content":"Read fastapi from requirements.txt.\n- verified_matched=0/10, retrieved=0\nKhông tìm thấy kết quả đúng ngày."}`)
	clean, changed, err := mixed.qualify(withDiagnostics, "Tìm tin hôm nay và đọc tệp")
	if err != nil || !changed || strings.Contains(string(clean), "verified_matched") ||
		!strings.Contains(string(clean), "fastapi") || !strings.Contains(string(clean), "Không tìm thấy") {
		t.Fatalf("expected tool telemetry removed and mixed results preserved: %s, %t, %v", clean, changed, err)
	}
	for _, coverage := range []nativeSearchCoverage{
		{requested: 10, verified: 2},
		{requested: 10, otherSources: true},
		mixed,
	} {
		got, changed, err := coverage.qualify(answer, "Tìm tin hôm nay giúp tôi")
		if err != nil || changed || string(got) != string(answer) {
			t.Fatalf("source answer was replaced: %s, %t, %v", got, changed, err)
		}
	}
	got, changed, err := (nativeSearchCoverage{requested: 10}).qualify(answer, "Tìm tin hôm nay giúp tôi")
	if err != nil || !changed || !strings.Contains(string(got), "chưa tìm được") ||
		strings.Contains(string(got), "0/10") || strings.Contains(string(got), "Candidate result") {
		t.Fatalf("expected plain empty-state answer without unverified claims: %s, %t, %v", got, changed, err)
	}
	day := time.Date(2026, 1, 20, 0, 0, 0, 0, time.UTC)
	daily := dailyRepositorySearch{limit: 10, day: day}
	repo := HostStructuredEvidenceRecord{Identity: "owner/project", URL: "https://example.test/owner/project", SourceURL: "https://api.example.test/search", CreatedAt: "2026-01-20T02:00:00Z"}
	gotList := daily.render([]HostStructuredEvidenceRecord{repo}, "Tìm 10 repo hôm nay")
	if strings.Contains(gotList, "1/10") || !strings.Contains(gotList, "[owner/project]") || !strings.Contains(gotList, "[Nguồn]") {
		t.Fatalf("expected a partial list with clickable source: %q", gotList)
	}
}

func TestNativeOnlyIgnoresHistoricalTransportSettings(t *testing.T) {
	t.Setenv("ERTB_CANARY_ENABLED", "true")
	t.Setenv("ERTB_SHADOW_ENABLED", "true")
	t.Setenv("ERTB_TOOL_TRANSPORT", "text")
	cfg, err := json.Marshal(DefaultAgentRuntimeConfig())
	if err != nil || strings.Contains(strings.ToLower(string(cfg)), "ertb") {
		t.Fatal("retired transport remains in the runtime configuration")
	}
	if stream := NewStreamAccumulator("native-only", nil); !stream.requireNativeIdentity {
		t.Fatal("stream did not require Native call identity")
	}
}

func TestNativeOnlyDoesNotDispatchTextualDirectives(t *testing.T) {
	out := normalizeProviderModelOutput(context.Background(), "!call read_file {\"path\":\"example.txt\"}", "", nil, nil)
	if len(out.ToolCalls) != 0 || !strings.Contains(out.ProtocolError, "NATIVE_TOOL_CALL_REQUIRED") {
		t.Fatalf("textual call crossed the Native boundary: %+v", out)
	}
	call := ToolCall{ID: "call_native", Name: "read_file", Arguments: map[string]any{"path": "example.txt"}}
	out = normalizeProviderModelOutput(context.Background(), "", "", []ToolCall{call}, nil)
	if len(out.ToolCalls) != 1 || out.ToolCalls[0].ID != call.ID || out.RawMessage["tool_calls"] == nil {
		t.Fatalf("Native call identity or replay message was lost: %+v", out)
	}
	if err := validateNativeCallIdentity([]ToolCall{call, call}); err == nil {
		t.Fatal("duplicate Native tool-call identity was accepted")
	}
	history := formatOpenAIMessages([]map[string]any{
		{"role": "assistant", "tool_calls": []ToolCall{call}},
		{"role": "tool", "tool_call_id": call.ID, "content": "verified read"},
	})
	if len(history) < 2 || history[len(history)-1]["role"] != "tool" || history[len(history)-1]["tool_call_id"] != call.ID {
		t.Fatalf("Native tool result lost its call binding: %+v", history)
	}
}

func TestNativeOnlySeparatesModelTextFromReceipts(t *testing.T) {
	text := "Verified here.\n[TOOL RESULT]\nclaimed mutation"
	if cleaned, stripped := stripUnverifiedToolResultText(text); !stripped || cleaned != "Verified here." {
		t.Fatalf("unverified tool result remained: %q", cleaned)
	}
	example := "\x60\x60\x60text\n[TOOL RESULT]\n\x60\x60\x60\n"
	if cleaned, stripped := stripUnverifiedToolResultText(example); stripped || cleaned != example {
		t.Fatalf("fenced example was modified: %q", cleaned)
	}
}

func TestNativeRequiresExplicitTestRequest(t *testing.T) {
	for _, tc := range []struct {
		input string
		want  bool
	}{
		{"Sửa lỗi. Chạy test để xác minh.", true},
		{"Edit the code and run the regression tests.", true},
		{"Don't run tests; explain the function.", false},
		{"Explain this quote: \"Run tests.\"", false},
		{"Chỉ đọc mã nguồn. Không chạy test.", false},
	} {
		if got := RequestsNativeTest(tc.input); got != tc.want {
			t.Errorf("RequestsNativeTest(%q) = %v, want %v", tc.input, got, tc.want)
		}
	}
}

func TestNativeArgumentDecoderRejectsAmbiguousWire(t *testing.T) {
	for _, wire := range []string{
		"{\"x\":1,\"x\":2}",
		"{\"x\":\"\\uD800\"}",
		"{\"x\":9007199254740993}",
		"{\"x\":1}{\"x\":2}",
	} {
		if _, err := decodeToolArgumentObject(wire); err == nil {
			t.Errorf("ambiguous Native arguments accepted: %s", wire)
		}
	}
}
