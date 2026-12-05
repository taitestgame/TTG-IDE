package agent

import (
	"encoding/json"
	"fmt"
	"strings"
)

type ToolProtocolError struct {
	CallIndex        *int   `json:"callIndex,omitempty"`
	CallID           string `json:"callId,omitempty"`
	ArgumentPath     string `json:"argumentPath,omitempty"`
	ExpectedType     string `json:"expectedType,omitempty"`
	ActualType       string `json:"actualType,omitempty"`
	Code             string `json:"code"`
	InvalidPrefix    string `json:"invalidPrefix"`
	Detail           string `json:"detail,omitempty"`
	FormattedMessage string `json:"formattedMessage"`
}

func formatToolProtocolError(code, tool, detail string) ToolProtocolError {
	return ToolProtocolError{
		Code:             code,
		InvalidPrefix:    tool,
		Detail:           detail,
		FormattedMessage: fmt.Sprintf("%s: %s (tool=%q; this batch did not execute)", code, detail, tool),
	}
}

type OutputMode int

const (
	OutputModeAuto      OutputMode = iota
	OutputAssistantText            // Toàn bộ thông điệp là văn bản hiển thị; không thực thi bất kỳ lệnh nào
	OutputToolDirective
)

func (m OutputMode) String() string {
	switch m {
	case OutputAssistantText:
		return "OutputAssistantText"
	case OutputToolDirective:
		return "OutputToolDirective"
	default:
		return "OutputModeAuto"
	}
}

// CompactFailureCapsule is a safe projection of an existing rejection, not a
// parser, repair executor or success receipt. Raw detail/payload stays excluded.
// JSON pointer is used when schema validation has no original wire byte span.
func (e ToolProtocolError) CompactFailureCapsule() string {
	guidance := "Correct the rejected call against the disclosed schema; no tool in this batch executed. Do not replay prior completed or UNKNOWN operations."
	if e.Code == "ACTION_OUT_OF_SCOPE" || e.Code == "TARGET_OUT_OF_SCOPE" || e.Code == "ACTION_SCOPE_EXPIRED" || e.Code == "APPROVAL_REQUIRED" {
		guidance = "The host denied this batch. Stay within the current grant or stop; do not repeat the denied operation."
	}
	data, _ := json.Marshal(struct {
		Code      string `json:"code"`
		CallIndex *int   `json:"call_index,omitempty"`
		CallID    string `json:"call_id,omitempty"`
		Location  string `json:"argument_pointer,omitempty"`
		Expected  string `json:"expected_type,omitempty"`
		Actual    string `json:"actual_type,omitempty"`
		Executed  bool   `json:"turn_batch_executed"`
		Guidance  string `json:"guidance"`
	}{e.Code, e.CallIndex, e.CallID, e.ArgumentPath, e.ExpectedType, e.ActualType, false, guidance})
	return string(data)
}

// findInlineToolDirective detects misplaced wire in prose without authorizing it.
// Markdown inline code, quoted strings and blockquotes remain literal data.
func findInlineToolDirective(line string) (int, string) {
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
