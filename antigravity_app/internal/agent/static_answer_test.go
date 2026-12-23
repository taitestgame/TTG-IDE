package agent

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestStaticInspectionClaims(t *testing.T) {
	calls := []ToolCall{{Name: "read_file", Receipt: &ExecutionReceipt{CanonicalID: "read_file", Success: true, Effects: []EffectKind{EffectRead}}}}
	if !replaySafeInspection(calls[0]) {
		t.Fatal("read blocked")
	}
	for _, line := range []string{"Đã đọc xong hai file. Tôi mô phỏng riêng hàm parseQty trong sandbox tính toán", "Đọc xong. **Tôi đã chạy thử**.", "Tôi mô phỏng riêng hàm trong sandbox tính toán", "Tôi đã chạy thử chương trình", "I ran tests"} {
		raw, _ := json.Marshal(map[string]string{"content": line + "\n## Analysis", "role": "assistant"})
		got := string(qualifyStaticAnswer(raw, calls))
		if strings.Contains(got, line) || !strings.Contains(got, "## Analysis") {
			t.Fatal(got)
		}
		cmd := ToolCall{Name: "run_command", Receipt: &ExecutionReceipt{CanonicalID: "run_command", Success: true, Effects: []EffectKind{EffectRead}}}
		if replaySafeInspection(cmd) || string(qualifyStaticAnswer(raw, append(calls, cmd))) != string(raw) {
			t.Fatal("command evidence mishandled")
		}
	}
}
