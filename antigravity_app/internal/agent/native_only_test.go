package agent

import (
	"context"
	"strings"
	"testing"
)

func TestNativeOnlyIgnoresHistoricalTransportSettings(t *testing.T) {
	t.Setenv("ERTB_CANARY_ENABLED", "true")
	t.Setenv("ERTB_SHADOW_ENABLED", "true")
	t.Setenv("ERTB_TOOL_TRANSPORT", "text")
	cfg := DefaultAgentRuntimeConfig()
	if cfg.ERTBCanaryEnabled || cfg.ERTBShadowEnabled || cfg.ERTBToolTransport != "native" {
		t.Fatal("historical environment flags overrode Native defaults")
	}
	cfg.ERTBToolTransport = "text"
	if usesERTBTextTransport(cfg) || !isNativeToolTransport(cfg) {
		t.Fatal("persisted transport overrode Native routing")
	}
	if stream := NewStreamAccumulatorForTransport("native-only", nil, true); stream.ertbGateway != nil || !stream.requireNativeIdentity {
		t.Fatal("stream accepted historical transport")
	}
}

func TestNativeOnlyDoesNotDispatchTextualDirectives(t *testing.T) {
	out := normalizeProviderModelOutput(context.Background(), "!call read_file {\"path\":\"example.txt\"}", "", nil, true, nil)
	if len(out.ToolCalls) != 0 || out.ExtractedFromERTB || !strings.Contains(out.ProtocolError, "NATIVE_TOOL_CALL_REQUIRED") {
		t.Fatalf("textual call crossed the Native boundary: %+v", out)
	}

	call := ToolCall{ID: "call_native", Name: "read_file", Arguments: map[string]any{"path": "example.txt"}}
	out = normalizeProviderModelOutput(context.Background(), "", "", []ToolCall{call}, true, nil)
	if len(out.ToolCalls) != 1 || out.ToolCalls[0].ID != call.ID || out.RawMessage["tool_calls"] == nil {
		t.Fatalf("Native call identity or replay message was lost: %+v", out)
	}
	if err := validateNativeCallIdentity([]ToolCall{call, call}); err == nil {
		t.Fatal("duplicate Native tool-call identity was accepted")
	}
}

func TestNativeOnlySeparatesModelTextFromReceipts(t *testing.T) {
	text := "Verified here.\n[TOOL RESULT]\nclaimed mutation"
	if cleaned, stripped := stripUnverifiedToolResultText(text); !stripped || cleaned != "Verified here." {
		t.Fatalf("unverified tool result remained: %q", cleaned)
	}
	example := "```text\n[TOOL RESULT]\n```\n"
	if cleaned, stripped := stripUnverifiedToolResultText(example); stripped || cleaned != example {
		t.Fatalf("fenced example was modified: %q", cleaned)
	}
}
