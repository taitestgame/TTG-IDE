package agent

import (
	"encoding/json"
	"regexp"
	"strings"
	nh "ttgide/internal/nextharness"
)

var unsupportedExecution = regexp.MustCompile("(?i)(?:^|[.!?] +)(?:[*_]*)(?:(?:tôi|mình|em|chúng tôi) +(?:đã +)?|đã +)(?:(?:chạy|thực thi) +(?:thử|test|lệnh|mã|chương trình|go test|python|npm|pytest|đoạn mã|đoạn code)|mô phỏng .*?(?:sandbox|môi trường tính toán))|(?:^|[.!?] +)[*_]*(?:i |we )(?:have |successfully )?(?:ran |executed |tested (?:it|the code))")

// Only qualify first-person execution assertions on source inspection turns.
// Keep quoted code, the remainder of the analysis and structured metadata intact.
func qualifyStaticAnswer(raw nh.Message, calls []ToolCall) nh.Message {
	read := len(calls) == 0
	for _, c := range calls {
		switch c.Name {
		case "read_file", "list_dir", "grep_search", "find_files", "extract_symbols", "tool_search", "tool_describe":
			read = true

		default:
			return raw
		}
	}
	if !read {
		return raw
	}
	var msg map[string]json.RawMessage
	var content string
	if json.Unmarshal(raw, &msg) != nil || json.Unmarshal(msg["content"], &content) != nil {
		return raw
	}
	lines := strings.Split(content, "\n")
	fenced, changed := false, false
	for i, line := range lines {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "~~~") || strings.HasPrefix(t, string([]byte{96, 96, 96})) {
			fenced = !fenced
			continue
		}
		if fenced {
			continue
		}
		if unsupportedExecution.MatchString(strings.TrimLeft(t, "*- ")) {
			lines[i] = "Chỉ phân tích mã nguồn. Lượt này không có bằng chứng chạy chương trình hay kiểm thử."
			changed = true
		}
	}
	if !changed {
		return raw
	}
	msg["content"], _ = json.Marshal(strings.Join(lines, "\n"))
	out, _ := json.Marshal(msg)
	return out
}

// A successful source read should not exhaust the action phase during recovery.
// Never relax the replay boundary for commands, writes or missing evidence.
func replaySafeInspection(c ToolCall) bool {
	r := c.Receipt
	if r == nil || !r.Success || r.CanonicalID != c.Name || len(r.Effects) == 0 {
		return false
	}
	for _, e := range r.Effects {
		if e != EffectRead {
			return false
		}
	}
	switch c.Name {
	case "read_file", "list_dir", "find_files", "grep_search", "extract_symbols", "tool_search", "tool_describe":
		return true
	}
	return false
}
