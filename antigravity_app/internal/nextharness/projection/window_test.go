package projection

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestPrunesViewsWithoutBreakingCurrentToolBatch(t *testing.T) {
	raw := func(m map[string]string) json.RawMessage { b, _ := json.Marshal(m); return b }
	full := raw(map[string]string{"role": "tool", "content": strings.Repeat("é", 4000), "tool_call_id": "current"})
	h := []json.RawMessage{raw(map[string]string{"role": "system", "content": "synthesize"}), raw(map[string]string{"role": "user", "content": strings.Repeat("old", 600)}), raw(map[string]string{"role": "assistant", "content": "old answer"}), raw(map[string]string{"role": "user", "content": "current"}), json.RawMessage(`{"role":"assistant","reasoning_content":"keep","tool_calls":[{"id":"current"}]}`), full}
	view, err := Window(h, 1000)
	if err != nil || len(view) != 4 {
		t.Fatalf("view length %d error %v", len(view), err)
	}
	if !bytes.Equal(view[0], h[0]) || !bytes.Equal(view[2], h[4]) || len(view[3]) >= len(full) || !bytes.Contains(view[3], []byte("current")) || !json.Valid(view[3]) {
		t.Fatal("projection violated native turn continuity")
	}
	if !bytes.Equal(h[5], full) {
		t.Fatal("raw history mutated")
	}
}
