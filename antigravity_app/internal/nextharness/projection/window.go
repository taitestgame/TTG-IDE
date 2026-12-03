// Package projection builds bounded provider views without editing the durable event log.
package projection

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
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
		if len(short) >= len(view[largest]) {
			break
		}
		total -= len(view[largest]) - len(short)
		view[largest] = short
	}
	if total > limit {
		return nil, errors.New("active turn exceeds context capacity after pruning")
	}
	if start > 0 && len(history) > 0 {
		var first struct{ Role string }
		_ = json.Unmarshal(history[0], &first)
		if first.Role == "system" {
			if total+reserved > limit {
				return nil, errors.New("context capacity exceeded")
			}
			return append([]json.RawMessage{history[0]}, view[start:]...), nil
		}
	}
	return view[start:], nil
}
