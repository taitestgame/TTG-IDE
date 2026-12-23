package projection

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
	"testing"
)

func TestPrunesViewsWithoutBreakingCurrentToolBatch(t *testing.T) {
	raw := func(m map[string]string) json.RawMessage { b, _ := json.Marshal(m); return b }
	full := raw(map[string]string{"role": "tool", "content": strings.Repeat("é", 4000), "tool_call_id": "current"})
	h := []json.RawMessage{raw(map[string]string{"role": "system", "content": "synthesize"}), raw(map[string]string{"role": "user", "content": strings.Repeat("old", 600)}), raw(map[string]string{"role": "assistant", "content": "old answer"}), raw(map[string]string{"role": "user", "content": "current"}), json.RawMessage(`{"role":"assistant","reasoning_content":"keep","tool_calls":[{"id":"current"}]}`), full}
	view, err := Window(h, 1000)
	if err != nil || len(view) != 5 {
		t.Fatalf("view length %d error %v", len(view), err)
	}
	if !bytes.Equal(view[0], h[0]) || !bytes.Equal(view[3], h[4]) || len(view[4]) >= len(full) || !bytes.Contains(view[4], []byte("current")) || !json.Valid(view[4]) {
		t.Fatal("projection violated native turn continuity")
	}
	if !bytes.Equal(h[5], full) {
		t.Fatal("raw history mutated")
	}
}

func TestProjectionKeepsOriginalUserRequestAfterLongToolResults(t *testing.T) {
	history := []json.RawMessage{
		json.RawMessage(`{"role":"user","content":"Kiếm cho tôi 10 repo hôm nay"}`),
	}
	for i := 0; i < 8; i++ {
		id := strconv.Itoa(i)
		call, _ := json.Marshal(map[string]any{"role": "assistant", "tool_calls": []map[string]string{{"id": id}}})
		result, _ := json.Marshal(map[string]string{"role": "tool", "tool_call_id": id, "content": id + strings.Repeat("large search result ", 200)})
		history = append(history, call, result)
	}
	history = append(history, json.RawMessage(`{"role":"assistant","content":"Prior listing."}`),
		json.RawMessage(`{"role":"user","content":"Phải hôm nay không?"}`))
	view, err := Window(history, 1100)
	if err != nil || len(view) != 2 || !bytes.Contains(view[0], []byte("Kiếm cho tôi 10 repo hôm nay")) ||
		!bytes.Equal(view[1], history[len(history)-1]) || bytes.Contains(view[0], []byte("large search result")) {
		t.Fatalf("original request or current follow-up lost: %s, %v", view, err)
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

func TestMeasuredWindowUsesProviderCostWhenPruning(t *testing.T) {
	history := []json.RawMessage{json.RawMessage(`{"role":"user","content":"Compare the test results"}`)}
	for _, id := range []string{"a", "b", "c", "d", "e"} {
		call, _ := json.Marshal(map[string]any{"role": "assistant", "tool_calls": []map[string]string{{"id": id}}})
		result, _ := json.Marshal(map[string]string{"role": "tool", "tool_call_id": id, "content": id + strings.Repeat("result ", 100)})
		history = append(history, call, result)
	}
	size := func(raw json.RawMessage) int { return 2 * len(raw) }
	const limit = 4800
	view, err := MeasuredWindow(history, limit, size)
	if err != nil || len(view) != len(history) {
		t.Fatalf("measured view has %d messages: %v", len(view), err)
	}
	total := 0
	for _, raw := range view {
		total += size(raw)
	}
	if total > limit {
		t.Fatalf("provider cost = %d, limit = %d", total, limit)
	}
}

func TestWindowLongBuildRetainsPairsAndLatestEdit(t *testing.T) {
	h := []json.RawMessage{json.RawMessage(`{"role":"user","content":"build app"}`)}
	for i := 0; i < 14; i++ {
		id := strconv.Itoa(i)
		args, _ := json.Marshal(map[string]string{"path": "app" + id, "content": strings.Repeat("xyz", 700)})
		m, _ := json.Marshal(map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": id, "function": map[string]string{"name": "write_file", "arguments": string(args)}}}})
		r, _ := json.Marshal(map[string]string{"role": "tool", "tool_call_id": id, "content": "success"})
		h = append(h, m, r)
	}
	v, e := Window(h, 7200)
	if e != nil || len(v) != len(h) || !bytes.Equal(v[len(v)-2], h[len(h)-2]) || len(h[1]) < 2000 || !bytes.Contains(v[1], []byte("app0")) {
		t.Fatal(e)
	}
	for i := 2; i < len(h); i += 2 {
		if !bytes.Equal(h[i], v[i]) {
			t.Fatal("lost result")
		}
	}
}
