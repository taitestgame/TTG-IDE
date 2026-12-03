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
func TestActiveBatchFitsAcrossMultipleLargeResults(t *testing.T) {
	var h []json.RawMessage
	h = append(h, json.RawMessage(`{"role":"user","content":"compare the results"}`))
	for _, id := range []string{"one", "two", "three", "four", "five", "six", "seven", "eight"} {
		call, _ := json.Marshal(map[string]any{"role": "assistant", "tool_calls": []map[string]string{{"id": id}}})
		result, _ := json.Marshal(map[string]string{"role": "tool", "tool_call_id": id, "content": id + strings.Repeat("Ā", 450)})
		h = append(h, call, result)
	}
	view, err := Window(h, 4200)
	if err != nil || len(view) != len(h) {
		t.Fatalf("batch lost: len=%d err=%v", len(view), err)
	}
	size := 0
	for i, raw := range view {
		size += len(raw)
		if !json.Valid(raw) || i%2 == 1 && !bytes.Equal(raw, h[i]) {
			t.Fatalf("damaged native frame %d", i)
		}
	}
	if size > 4200 {
		t.Fatalf("batch size %d", size)
	}
}

func TestLargeContextStillBoundsToolResult(t *testing.T) {
	body := "first fact " + strings.Repeat("context ", 3500) + "last fact"
	full, err := json.Marshal(map[string]string{"role": "tool", "tool_call_id": "read", "content": body})
	if err != nil {
		t.Fatal(err)
	}
	history := []json.RawMessage{
		json.RawMessage(`{"role":"user","content":"read the report"}`),
		json.RawMessage(`{"role":"assistant","tool_calls":[{"id":"read"}]}`),
		full,
	}
	projected, err := Window(history, 100000)
	if err != nil || len(projected) != len(history) {
		t.Fatalf("lost native framing: %v", err)
	}
	var result map[string]string
	if err := json.Unmarshal(projected[2], &result); err != nil {
		t.Fatal(err)
	}
	content := result["content"]
	if len(content) > 8192 || !strings.HasPrefix(content, "first fact") || !strings.HasSuffix(content, "last fact") ||
		result["tool_call_id"] != "read" || !bytes.Equal(history[2], full) {
		t.Fatalf("unexpected projected result: bytes=%d call=%q", len(content), result["tool_call_id"])
	}
}
