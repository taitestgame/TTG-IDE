// Package projection builds bounded provider views without editing the durable event log.
package projection

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"
)

// shorten preserves both ends of a result, including trailing diagnostics.
func shorten(fields map[string]json.RawMessage, body string, keep int) json.RawMessage {
	left, right := keep*2/3, len(body)-keep/3
	for left > 0 && !utf8.RuneStart(body[left]) {
		left--
	}
	for right < len(body) && !utf8.RuneStart(body[right]) {
		right++
	}
	fields["content"], _ = json.Marshal(body[:left] + "\n[Output shortened; full result retained in session.]\n" + body[right:])
	raw, _ := json.Marshal(fields)
	return raw
}

func Window(history []json.RawMessage, limit int) ([]json.RawMessage, error) {
	return MeasuredWindow(history, limit, func(raw json.RawMessage) int { return len(raw) })
}

// MeasuredWindow uses the provider's size estimate for messages with media.
func MeasuredWindow(history []json.RawMessage, limit int, size func(json.RawMessage) int) ([]json.RawMessage, error) {
	if limit <= 0 {
		return nil, errors.New("context window exhausted")
	}
	view := make([]json.RawMessage, 0, len(history))
	total := 0
	var starts []int
	seen := map[[32]byte]string{}
	var activeTools []int
	for _, raw := range history {
		var header struct{ Role string }
		if err := json.Unmarshal(raw, &header); err != nil {
			return nil, err
		}
		if header.Role == "user" {
			starts = append(starts, len(view))
			clear(seen)
			activeTools = activeTools[:0]
		}
		if header.Role == "tool" {
			activeTools = append(activeTools, len(view))
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(raw, &fields); err != nil {
				return nil, err
			}
			var body, id string
			_ = json.Unmarshal(fields["tool_call_id"], &id)
			if json.Unmarshal(fields["content"], &body) == nil && id != "" && len(body) > 256 {
				key := sha256.Sum256([]byte(body))
				if previous := seen[key]; previous != "" {
					fields["content"], _ = json.Marshal("[UNCHANGED_TOOL_RESULT] Same response bytes as tool call " + previous + ".")
					raw, _ = json.Marshal(fields)
				} else {
					seen[key] = id
					// Bound large results even for models with a large context
					// window. Full tool data stays in the event log and receipt UI.
					const maxResultBytes = 8 << 10
					if len(body) > min(limit/4, maxResultBytes) {
						raw = shorten(fields, body, min(limit/8, maxResultBytes-64))
					}
				}
			}
		}
		view = append(view, raw)
		total += size(raw)
	}
	start := 0
	for _, next := range starts {
		if total <= limit {
			break
		}
		for _, raw := range view[start:next] {
			total -= size(raw)
		}
		start = next
	}
	// Reclaim space across the *whole* active batch. A per-result cap alone
	// lets enough individually small tool results exhaust the window.
	reserved := 0
	if start > 0 && len(history) > 0 {
		var first struct{ Role string }
		_ = json.Unmarshal(history[0], &first)
		if first.Role == "system" {
			reserved = size(history[0])
		}
	}
	var earlier messageAnchor
	if start > 0 {
		earlier = earlierUsers(view[:start], min(limit/8, 1000), size)
	}
	reserved += earlier.cost
	for total+reserved > limit {
		largest := -1
		for _, index := range activeTools {
			if index >= start && (largest < 0 || len(view[index]) > len(view[largest])) {
				largest = index
			}
		}
		if largest < 0 {
			break
		}
		var fields map[string]json.RawMessage
		var body string
		_ = json.Unmarshal(view[largest], &fields)
		if json.Unmarshal(fields["content"], &body) != nil || len(body) < 160 {
			break
		}
		short := shorten(fields, body, len(body)/2)
		saved := size(view[largest]) - size(short)
		if saved <= 0 {
			break
		}
		total -= saved
		view[largest] = short
	}
	// Compact only completed, historical call arguments in the provider view.
	// Keep the latest batch, user text, result IDs and the durable log intact.
	if total+reserved > limit && len(activeTools) > 0 {
		latest := -1
		for i := activeTools[len(activeTools)-1] - 1; i >= start; i-- {
			var h struct{ Role string }
			if json.Unmarshal(view[i], &h) == nil && h.Role == "assistant" {
				latest = i
				break
			}
		}
		for i := start; i < latest && total+reserved > limit; i++ {
			short := compactCompletedEdit(view[i])
			if saved := size(view[i]) - size(short); saved > 0 {
				view[i] = short
				total -= saved
			}
		}
	}
	if total+reserved > limit && earlier.cost > 0 {
		reserved -= earlier.cost
		earlier = messageAnchor{}
	}
	if total+reserved > limit {
		return nil, errors.New("active turn exceeds context capacity after pruning")
	}
	if reserved == 0 {
		return view[start:], nil
	}
	var prefix []json.RawMessage
	if reserved > earlier.cost {
		prefix = append(prefix, history[0])
	}
	if earlier.cost > 0 {
		prefix = append(prefix, earlier.message)
	}
	return append(prefix, view[start:]...), nil
}

type messageAnchor struct {
	message json.RawMessage
	cost    int
}

// Keep the first and most recent omitted user text as context for follow-ups.
// Keep it in a user-role frame, and never copy discarded assistant/tool data.
func earlierUsers(omitted []json.RawMessage, limit int, size func(json.RawMessage) int) messageAnchor {
	var first, last string
	for _, raw := range omitted {
		var msg struct {
			Role    string
			Content json.RawMessage
		}
		if json.Unmarshal(raw, &msg) != nil || msg.Role != "user" {
			continue
		}
		var content string
		if json.Unmarshal(msg.Content, &content) != nil || strings.TrimSpace(content) == "" {
			continue
		}
		if first == "" {
			first = content
		} else {
			last = content
		}
	}
	if first == "" {
		return messageAnchor{}
	}
	for chars := min(320, limit/3); chars >= 16; chars /= 2 {
		clip := func(s string) string {
			if len(s) <= chars {
				return s
			}
			end := chars
			for !utf8.RuneStart(s[end]) {
				end--
			}
			return s[:end] + "…"
		}
		content := "Earlier user requests (for context):\n" + clip(first)
		if last != "" && last != first {
			content += "\n" + clip(last)
		}
		raw, _ := json.Marshal(map[string]string{"role": "user", "content": content})
		if cost := size(raw); cost <= limit {
			return messageAnchor{message: raw, cost: cost}
		}
	}
	return messageAnchor{}
}

func compactCompletedEdit(raw json.RawMessage) json.RawMessage {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || string(fields["role"]) != "\"assistant\"" {
		return raw
	}
	var calls []map[string]json.RawMessage
	if json.Unmarshal(fields["tool_calls"], &calls) != nil || len(calls) == 0 {
		return raw
	}
	changed := false
	// Preserve the reasoning field and its boundaries for compatible providers.
	// Opaque signatures and the current assistant batch must never be shortened.
	var reasoning string
	if fields["signature"] == nil && fields["reasoning_signature"] == nil && json.Unmarshal(fields["reasoning_content"], &reasoning) == nil && len(reasoning) > 1200 {
		part := []rune(reasoning)
		if len(part) > 512 {
			fields["reasoning_content"], _ = json.Marshal(string(part[:192]) + " … " + string(part[len(part)-256:]))
			changed = true
		}
	}
	for _, call := range calls {
		var fn map[string]json.RawMessage
		var name, encoded string
		if json.Unmarshal(call["function"], &fn) != nil || json.Unmarshal(fn["name"], &name) != nil || (name != "write_file" && name != "edit_file") || json.Unmarshal(fn["arguments"], &encoded) != nil {
			continue
		}
		var args map[string]json.RawMessage
		if json.Unmarshal([]byte(encoded), &args) != nil {
			continue
		}
		for _, key := range []string{"content", "target", "replacement", "old_string", "new_string", "old_text", "new_text"} {
			if len(args[key]) > 256 {
				args[key], _ = json.Marshal("[Earlier edit text omitted. Read the current file before editing.]")
				changed = true
			}
		}
		b, _ := json.Marshal(args)
		fn["arguments"], _ = json.Marshal(string(b))
		call["function"], _ = json.Marshal(fn)
	}
	if !changed {
		return raw
	}
	fields["tool_calls"], _ = json.Marshal(calls)
	out, _ := json.Marshal(fields)
	return out
}
