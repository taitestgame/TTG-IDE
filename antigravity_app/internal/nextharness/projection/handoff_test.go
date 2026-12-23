package projection

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
	"testing"
)

func TestSessionWindowContinuity(t *testing.T) {
	raw := func(role, body string) json.RawMessage {
		r, _ := json.Marshal(map[string]string{"role": role, "content": body})
		return r
	}
	size := func(b json.RawMessage) int { return len(b) }
	h := []json.RawMessage{raw("system", "policy"), raw("user", "goal"), raw("assistant", strings.Repeat("old", 2000)), raw("assistant", "last report AB12"), raw("user", "continue")}
	snapshot, _ := json.Marshal(h)
	v, e := SessionWindow(h, 760, size)
	if e != nil || len(v) != 4 || !bytes.Contains(v[1], []byte("goal")) || !bytes.Contains(v[2], []byte("AB12")) || !bytes.Equal(v[3], h[4]) {
		t.Fatalf("%s %v", v, e)
	}
	after, _ := json.Marshal(h)
	if !bytes.Equal(snapshot, after) {
		t.Fatal("changed history")
	}
	if _, e = SessionWindow([]json.RawMessage{raw("user", strings.Repeat("x", 3000))}, 100, size); e == nil {
		t.Fatal("lost current request")
	}
}
func TestWindowHandoffPairs(t *testing.T) {
	h := []json.RawMessage{
		[]byte(`{"role":"user","content":"goal"}`),
		[]byte(`{"role":"assistant","tool_calls":[{"id":"a","function":{"name":"read_file"}}]}`),
		[]byte(`{"role":"tool","tool_call_id":"a","content":"notes"}`),
		[]byte(`{"role":"assistant","tool_calls":[{"id":"b"}]}`),
		[]byte(`{"role":"tool","tool_call_id":"b","content":"recent"}`)}
	size := func(b json.RawMessage) int { return len(b) }
	v, ok := Handoff(h, 900, size)
	if !ok || len(v) != 4 || !bytes.Contains(v[1], []byte("notes")) || !bytes.Equal(h[4], v[3]) {
		t.Fatal("lost recent batch")
	}
	h[2] = []byte(`{"role":"tool","tool_call_id":"orphan","content":"oops"}`)
	if _, ok = Handoff(h, 900, size); ok {
		t.Fatal("accepted orphan")
	}
}

func TestHandoffLongTask(t *testing.T) {
	h := []json.RawMessage{[]byte(`{"role":"system","content":"policy"}`), []byte(`{"role":"user","content":"original objective"}`)}
	for i := 0; i < 500; i++ {
		id := strconv.Itoa(i)
		h = append(h, []byte(`{"role":"assistant","tool_calls":[{"id":"`+id+`","function":{"name":"read_file"}}]}`), []byte(`{"role":"tool","tool_call_id":"`+id+`","content":"evidence `+id+`"}`))
	}
	size := func(b json.RawMessage) int { return len(b) }
	if _, err := SessionWindow(h, 4096, size); err == nil {
		t.Fatal("expected overflow")
	}
	out, ok := Handoff(h, 4096, size)
	if !ok || len(out) != 5 || !bytes.Equal(out[1], h[1]) || !bytes.Contains(out[2], []byte("evidence 498")) || !bytes.Equal(out[4], h[len(h)-1]) {
		t.Fatal("lost continuity")
	}
	total := 0
	for _, msg := range out {
		total += len(msg)
	}
	if total > 4096 {
		t.Fatal("over budget")
	}
}
