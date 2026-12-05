package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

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
		if got := requestsNativeTest(tc.input); got != tc.want {
			t.Errorf("requestsNativeTest(%q) = %v, want %v", tc.input, got, tc.want)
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
