package ertb

import "strings"

// FindInlineToolDirective detects misplaced wire in prose without authorizing it.
// Markdown inline code, quoted strings and blockquotes remain literal data.
func FindInlineToolDirective(line string) (int, string) {
	return inlineToolDirective(line, false)
}

func inlineToolDirective(line string, partial bool) (int, string) {
	if strings.HasPrefix(strings.TrimSpace(line), ">") {
		return -1, ""
	}
	codeTicks := 0
	quoted := false
	for i := 0; i < len(line); i++ {
		if line[i] == '`' && !quoted {
			run := 1
			for i+run < len(line) && line[i+run] == '`' {
				run++
			}
			if codeTicks == 0 {
				codeTicks = run
			} else if codeTicks == run {
				codeTicks = 0
			}
			i += run - 1
			continue
		}
		if codeTicks > 0 {
			continue
		}
		if quoted && line[i] == '\\' {
			i++
			continue
		}
		if line[i] == '"' {
			quoted = !quoted
			continue
		}
		if quoted || line[i] != '!' || i == 0 || strings.TrimSpace(line[:i]) == "" {
			continue
		}
		prefix := strings.TrimSpace(line[:i])
		if prefix == "-" || prefix == "*" || prefix == "+" {
			continue
		}
		rest := strings.ToLower(line[i:])
		for _, keyword := range []string{"!call", "!patch", "!delta", "!graph"} {
			if strings.HasPrefix(rest, keyword) && (len(rest) == len(keyword) || strings.ContainsRune(" \t\r\n", rune(rest[len(keyword)]))) {
				return i, line[i : i+len(keyword)]
			}
			if partial && len(rest) < len(keyword) && strings.HasPrefix(keyword, rest) {
				return i, line[i:]
			}
		}
	}
	return -1, ""
}
