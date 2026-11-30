// ============================================================================
// TỆP: internal/skills/skill_config.go
// MỤC ĐÍCH: Phân tích khai báo cấu hình skill trong SKILL.md và tạo khối [Skill config] chèn vào prompt.
// LIÊN KẾT: Gọi SkillConfigVars, SkillConfigBlock; được tầng tool skills và cron/prompt builder dùng.
// ============================================================================

package skills

import (
	"strings"
)

// SkillConfigVar is one `metadata.hermes.config` declaration from SKILL.md.
// It mirrors the TTG IDE shape: a logical key, a human description, an optional
// default and an optional longer prompt.
// [SkillConfigVar] Cấu trúc dữ liệu (struct) biểu diễn kỹ năng chuyên môn (Skill) cấu hình hệ thống var (internal/skills/skill_config.go).
type SkillConfigVar struct {
	Key         string
	Description string
	Default     string
	Prompt      string
}

// SkillConfigVars parses the declarations under `metadata.hermes.config`.
// Entries missing a key or a description are skipped, matching TTG IDE.
// [SkillConfigVars] Tác dụng: Xử lý nghiệp vụ kỹ năng chuyên môn (Skill) cấu hình hệ thống vars | Gọi tới: frontmatterLines, locateSkillConfigBlock, parseSkillConfigEntries.
func SkillConfigVars(content string) []SkillConfigVar {
	lines, ok := frontmatterLines(content)
	if !ok {
		return nil
	}
	start, indent, ok := locateSkillConfigBlock(lines)
	if !ok {
		return nil
	}
	return parseSkillConfigEntries(lines, start, indent)
}

// frontmatterLines returns the lines between the first pair of `---` markers.
// [frontmatterLines] Tác dụng: Xử lý nghiệp vụ frontmatter lines | Tệp: internal/skills/skill_config.go.
func frontmatterLines(content string) ([]string, bool) {
	content = strings.TrimPrefix(content, "\ufeff")
	lines := strings.Split(content, "\n")
	if len(lines) < 3 || strings.TrimSpace(lines[0]) != "---" {
		return nil, false
	}
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "---" {
			return lines[1:i], true
		}
	}
	return nil, false
}

// locateSkillConfigBlock finds the line after `metadata: > hermes: > config:`
// and returns its index and the indent of the `config` key.
// [locateSkillConfigBlock] Tác dụng: Xử lý nghiệp vụ locate kỹ năng chuyên môn (Skill) cấu hình hệ thống block | Gọi tới: isMetadataNamespace.
func locateSkillConfigBlock(lines []string) (int, int, bool) {
	type frame struct {
		key    string
		indent int
	}
	var stack []frame
	for i, raw := range lines {
		line := strings.TrimRight(raw, "\r\t ")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, "- ") {
			continue
		}
		key, value, ok := strings.Cut(trimmed, ":")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		indent := len(line) - len(strings.TrimLeft(line, " \t"))
		for len(stack) > 0 && indent <= stack[len(stack)-1].indent {
			stack = stack[:len(stack)-1]
		}
		if strings.TrimSpace(value) != "" {
			continue
		}
		if key == "config" && len(stack) == 2 &&
			strings.EqualFold(stack[0].key, "metadata") &&
			isMetadataNamespace(stack[1].key) {
			return i + 1, indent, true
		}
		stack = append(stack, frame{key: key, indent: indent})
	}
	return 0, 0, false
}

// parseSkillConfigEntries reads the `- key: ...` list that follows the config
// key. A line at or left of the config indent ends the block.
// [parseSkillConfigEntries] Tác dụng: Phân tích cú pháp (parse) dữ liệu kỹ năng chuyên môn (Skill) cấu hình hệ thống entries | Gọi tới: flush, cleanMetadataValue.
func parseSkillConfigEntries(lines []string, start, blockIndent int) []SkillConfigVar {
	var out []SkillConfigVar
	var current *SkillConfigVar
	flush := func() {
		if current != nil {
			out = append(out, *current)
			current = nil
		}
	}
	for _, raw := range lines[start:] {
		line := strings.TrimRight(raw, "\r\t ")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		indent := len(line) - len(strings.TrimLeft(line, " \t"))
		if indent <= blockIndent {
			break
		}
		if strings.HasPrefix(trimmed, "- ") {
			flush()
			current = &SkillConfigVar{}
			trimmed = strings.TrimSpace(trimmed[2:])
		}
		if current == nil {
			continue
		}
		key, value, ok := strings.Cut(trimmed, ":")
		if !ok {
			continue
		}
		value = cleanMetadataValue(value)
		switch strings.TrimSpace(key) {
		case "key":
			current.Key = value
		case "description":
			current.Description = value
		case "default":
			current.Default = value
		case "prompt":
			current.Prompt = value
		}
	}
	flush()
	valid := out[:0]
	for _, entry := range out {
		if entry.Key == "" || entry.Description == "" {
			continue
		}
		if entry.Prompt == "" {
			entry.Prompt = entry.Description
		}
		valid = append(valid, entry)
	}
	return valid
}

// SkillConfigBlock renders the `[Skill config: ...]` block TTG IDE injects so
// the agent need not read settings itself. A declared default is used when the
// workspace has no value; an unset key is reported as `(not set)` rather than
// omitted, so the agent knows the setting exists.
// [SkillConfigBlock] Tác dụng: Xử lý nghiệp vụ kỹ năng chuyên môn (Skill) cấu hình hệ thống block | Gọi tới: out.WriteString, lookup, out.String.
func SkillConfigBlock(vars []SkillConfigVar, lookup func(string) string) string {
	if len(vars) == 0 {
		return ""
	}
	var out strings.Builder
	out.WriteString("[Skill config (from workspace settings):\n")
	for _, entry := range vars {
		value := ""
		if lookup != nil {
			value = strings.TrimSpace(lookup(entry.Key))
		}
		if value == "" {
			value = strings.TrimSpace(entry.Default)
		}
		if value == "" {
			value = "(not set)"
		}
		out.WriteString("  " + entry.Key + " = " + value + "\n")
	}
	out.WriteString("]")
	return out.String()
}
