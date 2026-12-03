// Package projection builds bounded provider views without editing the durable event log.
package projection

import (
	"encoding/json"
	"errors"
	"unicode/utf8"
)

func Window(history []json.RawMessage, limit int) ([]json.RawMessage, error) {
	if limit <= 0 {
		return nil, errors.New("context window exhausted")
	}
	view := make([]json.RawMessage, 0, len(history))
	total := 0
	var starts []int
	for _, raw := range history {
		var header struct{ Role string }
		if err := json.Unmarshal(raw, &header); err != nil {
			return nil, err
		}
		if header.Role == "user" {
			starts = append(starts, len(view))
		}
		if header.Role == "tool" && len(raw) > limit/4 {
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(raw, &fields); err != nil {
				return nil, err
			}
			var body string
			if json.Unmarshal(fields["content"], &body) == nil && len(body) > limit/8 {
				end := limit / 8
				for end > 0 && !utf8.RuneStart(body[end]) {
					end--
				}
				fields["content"], _ = json.Marshal(body[:end] + "\n[Output shortened for context. Full result retained in session.]")
				raw, _ = json.Marshal(fields)
			}
		}
		view = append(view, raw)
		total += len(raw)
	}
	start := 0
	for _, next := range starts {
		if total <= limit {
			break
		}
		for _, raw := range view[start:next] {
			total -= len(raw)
		}
		start = next
	}
	if total > limit {
		return nil, errors.New("active turn exceeds context capacity after pruning")
	}
	if start > 0 && len(history) > 0 {
		var first struct{ Role string }
		_ = json.Unmarshal(history[0], &first)
		if first.Role == "system" {
			if total+len(history[0]) > limit {
				return nil, errors.New("context capacity exceeded")
			}
			return append([]json.RawMessage{history[0]}, view[start:]...), nil
		}
	}
	return view[start:], nil
}
