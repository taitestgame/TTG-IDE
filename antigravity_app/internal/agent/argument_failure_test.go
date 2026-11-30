package agent

import (
	"encoding/json"
	"strings"
	"testing"
	"ttgide/internal/agent/ertb"
	"ttgide/internal/capabilities"
)

func TestCanonicalFailureCapsuleSafePointerAndType(t *testing.T) {
	def := capabilities.ToolDefinition{Name: "inspect", Parameters: map[string]any{"type": "object", "properties": map[string]any{"a/b~c": map[string]any{"type": "number"}}, "required": []string{"a/b~c"}}}
	args := map[string]any{"a/b~c": "PRIVATE_TOOL_VALUE"}
	e := validateToolCallSchema(def, "inspect", "inspect", args, args)
	if e == nil {
		t.Fatal("type mismatch accepted")
	}
	var data map[string]any
	if err := json.Unmarshal([]byte(e.CompactFailureCapsule()), &data); err != nil {
		t.Fatal(err)
	}
	if data["argument_pointer"] != "/arguments/a~1b~0c" || data["expected_type"] != "number" || data["actual_type"] != "string" || data["turn_batch_executed"] != false {
		t.Fatal(data)
	}
	if strings.Contains(e.CompactFailureCapsule(), "PRIVATE_TOOL_VALUE") {
		t.Fatal("payload disclosed")
	}
	if e.Code != "INVALID_TOOL_ARGUMENTS" || !strings.Contains(e.FormattedMessage, "[ERTB_PROTOCOL_ERROR]") {
		t.Fatal("legacy diagnostic changed")
	}
}

func TestCanonicalFailureCapsuleMissingUnknownAndScope(t *testing.T) {
	def := capabilities.ToolDefinition{Name: "inspect", Parameters: map[string]any{"type": "object", "properties": map[string]any{"text": map[string]any{"type": "string"}}, "required": []string{"text"}}}
	e := validateToolCallSchema(def, "inspect", "inspect", nil, nil)
	if e == nil || e.ActualType != "missing_or_null" {
		t.Fatal(e)
	}
	e = validateToolCallSchema(def, "inspect", "inspect", map[string]any{"text": "ok", "secret-key": "private"}, map[string]any{"text": "ok", "secret-key": "private"})
	if e == nil || e.ArgumentPath != "/arguments" || strings.Contains(e.CompactFailureCapsule(), "secret-key") {
		t.Fatal(e)
	}
	denied := ertb.FormatERTBProtocolError("ACTION_OUT_OF_SCOPE", "inspect", "SENSITIVE_HOST_PATH")
	if strings.Contains(denied.CompactFailureCapsule(), "SENSITIVE_HOST_PATH") || !strings.Contains(denied.CompactFailureCapsule(), "host denied") {
		t.Fatal("unsafe scope guidance")
	}
	if (AgentRuntimeConfig{}).CompactFailureCapsules {
		t.Fatal("research opt-in enabled by default")
	}
}
