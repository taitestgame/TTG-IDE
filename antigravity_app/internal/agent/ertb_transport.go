package agent

import (
	"fmt"
	"strings"
	"sync/atomic"
)

// nativeModeERTBParserHits counts any invocation of the ERTB directive parser while
// Native transport is active (must stay strictly 0; exported for verification tests).
var nativeModeERTBParserHits atomic.Int64

// NativeModeERTBParserHits returns the number of ERTB directive parser invocations
// observed in Native mode (strict invariant: must remain 0).
func NativeModeERTBParserHits() int64 {
	return nativeModeERTBParserHits.Load()
}

// ResetNativeModeERTBParserHits resets the verification counter for tests.
func ResetNativeModeERTBParserHits() {
	nativeModeERTBParserHits.Store(0)
}

func usesERTBTextTransport(cfg AgentRuntimeConfig) bool {
	if !IsERTBCanaryEnabled(cfg) {
		return false
	}
	t := strings.ToLower(strings.TrimSpace(cfg.ERTBToolTransport))
	if t == "native" {
		return false
	}
	return t == "text" || t == ""
}

func isNativeToolTransport(cfg AgentRuntimeConfig) bool {
	return !usesERTBTextTransport(cfg)
}

func validateNativeCallIdentity(calls []ToolCall) error {
	seen := make(map[string]bool, len(calls))
	for _, call := range calls {
		if strings.TrimSpace(call.ID) == "" || seen[call.ID] {
			return fmt.Errorf("INVALID_NATIVE_CALL_ID: missing or duplicate tool-call identity")
		}
		if strings.TrimSpace(call.Name) == "" {
			return fmt.Errorf("INVALID_NATIVE_CALL_NAME: missing tool function name")
		}
		seen[call.ID] = true
	}
	return nil
}

func validateERTBTransport(cfg AgentRuntimeConfig) error {
	switch strings.ToLower(strings.TrimSpace(cfg.ERTBToolTransport)) {
	case "", "native":
		return nil
	case "text":
		return nil
	default:
		return fmt.Errorf("unsupported ERTB tool transport %q", cfg.ERTBToolTransport)
	}
}

// isPureTextualDirectiveOnly detects responses consisting EXCLUSIVELY of raw textual
// !call / !patch / !delta / !graph lines (zero natural prose) WITHOUT invoking the
// ERTB parser or ERTBStreamingGateway. Any prose or markdown explanation returns false.
func isPureTextualDirectiveOnly(text string) bool {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return false
	}
	sawDirective := false
	for _, ln := range strings.Split(strings.ReplaceAll(trimmed, "\r\n", "\n"), "\n") {
		t := strings.TrimSpace(ln)
		if t == "" || t == ">>>" {
			continue
		}
		low := strings.ToLower(t)
		if strings.HasPrefix(low, "!call") ||
			strings.HasPrefix(low, "!patch") ||
			strings.HasPrefix(low, "!delta") ||
			strings.HasPrefix(low, "!graph") ||
			strings.Contains(low, "!call ") ||
			strings.Contains(low, "!patch ") ||
			strings.Contains(low, "!delta ") ||
			strings.Contains(low, "!graph ") {
			sawDirective = true
			continue
		}
		return false
	}
	return sawDirective
}

// stripBareDirectiveLinesPure removes bare unquoted ERTB directive lines (!call/!patch/!delta/!graph)
// from mixed prose in Native mode using a simple line filter, WITHOUT invoking the ERTB parser
// or ERTBStreamingGateway. Lines inside Markdown code fences are preserved verbatim.
func stripBareDirectiveLinesPure(text string) string {
	if !strings.Contains(text, "!") {
		return text
	}
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	out := make([]string, 0, len(lines))
	inFence := false
	for _, ln := range lines {
		t := strings.TrimSpace(ln)
		if strings.HasPrefix(t, "```") || strings.HasPrefix(t, "~~~") {
			inFence = !inFence
			out = append(out, ln)
			continue
		}
		if !inFence {
			low := strings.ToLower(t)
			if strings.HasPrefix(low, "!call ") ||
				strings.HasPrefix(low, "!patch ") ||
				strings.HasPrefix(low, "!delta ") ||
				strings.HasPrefix(low, "!graph ") {
				continue
			}
		}
		out = append(out, ln)
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}
