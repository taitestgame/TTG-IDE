package agent

import (
	"fmt"
	"strings"
)

func usesERTBTextTransport(cfg AgentRuntimeConfig) bool {
	return IsERTBCanaryEnabled(cfg) && !strings.EqualFold(strings.TrimSpace(cfg.ERTBToolTransport), "native")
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
	case "", "text":
		return nil
	case "native":
		if !IsERTBCanaryEnabled(cfg) {
			return fmt.Errorf("ERTB native transport requires the guarded ERTB executor to be enabled")
		}
		return nil
	default:
		return fmt.Errorf("unsupported ERTB tool transport %q", cfg.ERTBToolTransport)
	}
}
