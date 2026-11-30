package agent

import "strings"

// Keep dialogue context without emitting orphan native tool calls/results.
func synthesisContext(messages []map[string]any) ([]map[string]any, []string) {
	var out []map[string]any
	var tools []string
	for _, m := range messages {
		role, _ := m["role"].(string)
		if role == "system" {
			out = append(out, m)
		} else if role == "user" {
			if m["content"] != nil {
				out = append(out, map[string]any{"role": role, "content": m["content"]})
			}
		} else if role == "assistant" {
			content, _ := m["content"].(string)
			if strings.TrimSpace(content) != "" {
				out = append(out, map[string]any{"role": role, "content": content})
			}
		} else if role == "tool" {
			content, _ := m["content"].(string)
			if len(content) > 800 {
				content = content[:800] + "\n...[kết quả dài đã rút gọn]..."
			}
			tools = append(tools, content)
		}
	}
	return out, tools
}
