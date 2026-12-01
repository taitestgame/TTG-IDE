package agent

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// structuredProtocolErrorInfo holds parsed structured metadata from an ERTB or tool-batch
// validation error so recovery logic NEVER relies on fragile substring checks like
// strings.Contains(err, "!patch") (which falsely matches allowed_directives=!call,!patch,!delta,!graph).
type structuredProtocolErrorInfo struct {
	Code          string
	DirectiveKind string
	InvalidPrefix string
	Detail        string
}

var (
	recoverySecretPatterns = []*regexp.Regexp{
		regexp.MustCompile(`AIza[0-9A-Za-z\-_]{20,}`),
		regexp.MustCompile(`\bsk-[A-Za-z0-9\-_]{16,}`),
		regexp.MustCompile(`\b(?:ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9]{16,}`),
		regexp.MustCompile(`\b\d{8,11}:[A-Za-z0-9_-]{25,}\b`),
		regexp.MustCompile(`(?i)Bearer\s+[A-Za-z0-9\-_\.=]{16,}`),
		regexp.MustCompile(`(?im)^(?:Cookie|Set-Cookie|Authorization):\s*[^\r\n]+`),
	}
)

// classifyStructuredProtocolError inspects structured ProtocolErrors first and falls back to
// structured key=value fields (code=..., invalid_prefix=...) only when ProtocolErrors is empty.
func classifyStructuredProtocolError(parsed *ParsedModelOutput) structuredProtocolErrorInfo {
	var info structuredProtocolErrorInfo
	if parsed == nil {
		return info
	}
	if len(parsed.ProtocolErrors) > 0 {
		pe := parsed.ProtocolErrors[0]
		info.Code = strings.TrimSpace(pe.Code)
		info.InvalidPrefix = strings.TrimSpace(pe.InvalidPrefix)
		info.Detail = strings.TrimSpace(pe.Detail)
	} else {
		raw := parsed.ProtocolError
		for _, ln := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
			t := strings.TrimSpace(ln)
			if strings.HasPrefix(t, "code=") {
				info.Code = strings.TrimSpace(strings.TrimPrefix(t, "code="))
			} else if strings.HasPrefix(t, "invalid_prefix=") {
				val := strings.TrimSpace(strings.TrimPrefix(t, "invalid_prefix="))
				info.InvalidPrefix = strings.Trim(val, `"`)
			} else if strings.HasPrefix(t, "detail=") {
				info.Detail = strings.TrimSpace(strings.TrimPrefix(t, "detail="))
			} else if strings.HasPrefix(t, "[TOOL_VALIDATION_ERROR]") {
				for _, field := range strings.Fields(t) {
					if strings.HasPrefix(field, "code=") {
						info.Code = strings.TrimPrefix(field, "code=")
					} else if strings.HasPrefix(field, "tool=") {
						info.InvalidPrefix = strings.TrimSuffix(strings.TrimPrefix(field, "tool="), ":")
					}
				}
			}
		}
	}

	prefixLower := strings.ToLower(info.InvalidPrefix)
	switch {
	case prefixLower == "!patch" || info.Code == "INVALID_PATCH_SYNTAX":
		info.DirectiveKind = "!patch"
	case prefixLower == "!delta" || info.Code == "INVALID_DELTA_SYNTAX":
		info.DirectiveKind = "!delta"
	case prefixLower == "!graph" || info.Code == "INVALID_GRAPH_SYNTAX":
		info.DirectiveKind = "!graph"
	case prefixLower == "!call" || info.Code == "INVALID_CALL_SYNTAX" || info.Code == "INVALID_CALL_GRAMMAR" || info.Code == "UNCLOSED_JSON_ARGUMENTS":
		info.DirectiveKind = "!call"
	case strings.HasPrefix(prefixLower, "!"):
		info.DirectiveKind = prefixLower
	default:
		info.DirectiveKind = "none"
	}
	return info
}

// protocolFailureSignature produces a deterministic fingerprint for no-progress detection
// across consecutive failed protocol recovery turns.
func protocolFailureSignature(info structuredProtocolErrorInfo, rejectedText string) string {
	norm := strings.TrimSpace(strings.ReplaceAll(rejectedText, "\r\n", "\n"))
	sum := sha256.Sum256([]byte(norm))
	return info.Code + "|" + info.DirectiveKind + "|" + info.InvalidPrefix + "|" + hex.EncodeToString(sum[:8])
}

// sanitizeBoundedOffendingPreview returns a size-bounded, secret-redacted preview of the
// rejected model output for diagnostic recovery, explicitly bounded so it cannot amplify
// prompt context or leak secrets.
func sanitizeBoundedOffendingPreview(raw string, maxChars int) string {
	if maxChars <= 0 {
		maxChars = 240
	}
	s := strings.TrimSpace(strings.ReplaceAll(raw, "\r\n", "\n"))
	if s == "" {
		return ""
	}
	for _, re := range recoverySecretPatterns {
		s = re.ReplaceAllString(s, "[REDACTED]")
	}
	// Neutralize any nested closing tag so untrusted output cannot escape the envelope.
	s = strings.ReplaceAll(s, "</untrusted_offending_output>", "[/untrusted_offending_output]")
	runes := []rune(s)
	if len(runes) > maxChars {
		s = string(runes[:maxChars]) + "...[truncated]"
	}
	return s
}

func activeToolNames(activeTools []map[string]any) []string {
	if len(activeTools) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(activeTools))
	names := make([]string, 0, len(activeTools))
	for _, tool := range activeTools {
		fn, _ := tool["function"].(map[string]any)
		name, _ := fn["name"].(string)
		name = strings.TrimSpace(name)
		if name != "" && !seen[name] {
			seen[name] = true
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

func hasToolInList(names []string, target string) bool {
	for _, n := range names {
		if n == target {
			return true
		}
	}
	return false
}

// buildStructuredProtocolRecoveryPrompt builds an accurate, scope-aware, transport-aware
// protocol recovery prompt using structured error fields (never strings.Contains(..., "!patch")).
func buildStructuredProtocolRecoveryPrompt(
	parsed *ParsedModelOutput,
	scope ActionScope,
	activeTools []map[string]any,
	ertbTransport bool,
	priorReceipts []ExecutionReceipt,
) (recoveryContent string, isAnswerRecovery bool, info structuredProtocolErrorInfo) {
	info = classifyStructuredProtocolError(parsed)
	toolNames := activeToolNames(activeTools)

	isScopeBlocked := info.Code == "ACTION_OUT_OF_SCOPE" ||
		info.Code == "TARGET_OUT_OF_SCOPE" ||
		info.Code == "ACTION_SCOPE_EXPIRED"
	isAnswerRecovery = info.Code == "FORGED_TOOL_RESULT_IN_ANSWER" || isScopeBlocked

	var sb strings.Builder
	sb.WriteString(strings.TrimSpace(parsed.ProtocolError))

	switch {
	case isScopeBlocked:
		sb.WriteString("\n[SCOPE_ENFORCEMENT] That action was blocked by the host ActionScope for the current user request (zero side effects occurred). Do NOT retry unauthorized mutating, terminal, MCP, or delegation tools; fulfill the request using authorized tools or provide your grounded response.")
	case info.Code == "DEFERRED_TOOL_UNDISCLOSED":
		sb.WriteString(fmt.Sprintf("\n[RECOVERY_HINT] Tool %q is deferred and must be disclosed via tool_search/tool_describe before calling. Check currently active tools first.", info.InvalidPrefix))
	case info.Code == "UNKNOWN_TOOL" || info.Code == "TOOL_DISABLED_BY_USER":
		sb.WriteString(fmt.Sprintf("\n[RECOVERY_HINT] Tool %q is unavailable (%s). Use only registered, enabled tools from the active tool catalog.", info.InvalidPrefix, info.Code))
	case info.Code == "INVALID_TOOL_ARGUMENTS" || info.Code == "INVALID_TOOL_SCHEMA":
		sb.WriteString(fmt.Sprintf("\n[RECOVERY_HINT] Fix the JSON arguments for tool %q to satisfy its schema (%s). Zero tools were executed in that batch.", info.InvalidPrefix, info.Detail))
	case (info.DirectiveKind == "!patch" || info.DirectiveKind == "!delta" || info.DirectiveKind == "!graph") && (info.Code == "INVALID_BLOCK_GRAMMAR" || info.Code == "INVALID_PATCH_SYNTAX"):
		if scope.HasCapability(CapProjectWrite) || scope.HasCapability(CapScratchWrite) {
			if info.DirectiveKind == "!patch" {
				sb.WriteString("\n[RECOVERY_HINT] Do NOT repeat a malformed !patch block and do NOT bypass a rejected !patch by switching to write_file/edit_file. Re-emit a valid column-0 `!patch <file> @L<start>..L<end>#<hash> encoding=json` block using matching `<<<TAG` and `>>>TAG` delimiters (choose a tag absent from the payload if the body contains `>>>`), with one valid JSON string body.")
			} else {
				sb.WriteString(fmt.Sprintf("\n[RECOVERY_HINT] Do NOT repeat a malformed %s block. Emit a valid column-0 %s directive terminated cleanly with matching `>>>` (or `>>>TAG`) delimiter on its own line.", info.DirectiveKind, info.DirectiveKind))
			}
		} else {
			sb.WriteString(fmt.Sprintf("\n[RECOVERY_HINT] Do NOT emit a %s block here (project_write is not authorized in the active ActionScope). Use only authorized read/inspection tools or return a grounded natural-language answer.", info.DirectiveKind))
		}
	case info.Code == "UNEXPECTED_TEXT_IN_TOOL_MODE" || info.Code == "INVALID_DIRECTIVE_PREFIX" || info.Code == "INVALID_DIRECTIVE" || info.Code == "INVALID_CALL_SYNTAX" || info.Code == "INVALID_CALL_GRAMMAR" || info.Code == "UNCLOSED_JSON_ARGUMENTS" || info.Code == "EMPTY_TOOL_DIRECTIVE":
		if ertbTransport {
			sb.WriteString(fmt.Sprintf("\n[RECOVERY_HINT] Protocol error %s (offending_prefix=%q). Active transport is ERTB text directives: emit ONLY valid column-0 lowercase `!call <tool_name> {\"arg\":\"value\"}` with valid JSON arguments. Do NOT include prose, Markdown fences, or `<turn_contract>` during protocol recovery.", info.Code, info.InvalidPrefix))
		} else {
			sb.WriteString(fmt.Sprintf("\n[RECOVERY_HINT] Protocol error %s. Active transport is Native Tool Calling: invoke tools strictly via structured function calls (do NOT emit textual `!call` or `!patch` directives).", info.Code))
		}
	case info.Code == "NATIVE_TOOL_CALL_REQUIRED":
		sb.WriteString("\n[RECOVERY_HINT] Active transport is Native Tool Calling: invoke tools via structured function calls instead of textual `!call` directives, or provide your grounded final answer.")
	}

	if len(toolNames) > 0 {
		// Only list tools that are actually permitted in the active ActionScope so recovery
		// never nudges the model toward read-only-blocked tools such as write_file/edit_file.
		var permitted []string
		for _, n := range toolNames {
			if (n == "write_file" || n == "edit_file" || n == "delete_file" || n == "move_file") && !scope.HasCapability(CapProjectWrite) && !scope.HasCapability(CapScratchWrite) {
				continue
			}
			if n == "run_command" && !scope.HasCapability(CapCommandExec) && !scope.HasCapability(CapProjectRead) {
				continue
			}
			permitted = append(permitted, n)
		}
		if len(permitted) > 0 {
			sb.WriteString("\nauthorized_active_tools=" + strings.Join(permitted, ","))
		}
	}

	if preview := sanitizeBoundedOffendingPreview(parsed.RejectedProtocolText, 240); preview != "" {
		sb.WriteString("\n<untrusted_offending_output>\n")
		sb.WriteString(preview)
		sb.WriteString("\n</untrusted_offending_output>")
	}

	var completedOps []string
	for _, rec := range priorReceipts {
		if rec.Success && rec.Verified {
			opDesc := rec.CanonicalID
			if opDesc == "" {
				opDesc = rec.ToolID
			}
			if rec.TargetObject != "" {
				opDesc += "(" + rec.TargetObject + ")"
			}
			completedOps = append(completedOps, opDesc)
		}
	}
	if len(completedOps) > 0 {
		sb.WriteString("\nprior_executed_operations=" + strings.Join(completedOps, ","))
	} else {
		sb.WriteString("\nprior_executed_operations=none")
	}

	return sb.String(), isAnswerRecovery, info
}
