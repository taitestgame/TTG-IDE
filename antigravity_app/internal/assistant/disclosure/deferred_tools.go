// File: internal/assistant/disclosure/deferred_tools.go
// Purpose: Language-independent, role-aware and profile-aware progressive tool disclosure.
//          Contains zero natural-language keyword or phrase classifiers; specialized
//          capabilities are discovered semantically via tool_search and loaded via tool_describe.

package disclosure

import "strings"

var (
	assistantFullCoreTools = map[string]bool{
		"tool_search":       true,
		"tool_describe":     true,
		"ask_question":      true,
		"read_file":         true,
		"write_file":        true,
		"send_file":         true,
		"list_dir":          true,
		"run_command":       true,
		"execute_code":      true,
		"ide_control":       true,
		"search_web":        true,
		"fetch_web_request": true,
		"diagnose_session":  true,
		"skill_view":        true,
	}

	assistantCompactCoreTools = map[string]bool{
		"tool_search":   true,
		"tool_describe": true,
		"ask_question":  true,
		"read_file":     true,
		"write_file":    true,
		"list_dir":      true,
	}

	codingFullCoreTools = map[string]bool{
		"tool_search":   true,
		"tool_describe": true,
		"ask_question":  true,
		"read_file":     true,
		"write_file":    true,
		"edit_file":     true,
		"list_dir":      true,
		"grep_search":   true,
		"find_files":    true,
		"run_command":   true,
		"skill_view":    true,
	}

	codingCompactCoreTools = map[string]bool{
		"tool_search":   true,
		"tool_describe": true,
		"read_file":     true,
		"write_file":    true,
		"edit_file":     true,
		"list_dir":      true,
		"run_command":   true,
	}

	defaultAssistantDeferredList = []string{
		"attempt_completion",
		"browser_control",
		"call_mcp_tool",
		"causal_analyze_failure",
		"causal_verify_experiment",
		"delete_file",
		"desktop_control",
		"edit_file",
		"experiment_run_controlled",
		"extract_symbols",
		"fetch_web_browser",
		"fetch_web_request",
		"file_ops",
		"find_files",
		"generate_image",
		"git_action",
		"git_commit",
		"git_diff",
		"git_status",
		"grep_search",
		"learning_record_verified",
		"list_mcp_resources",
		"list_mcp_tools",
		"living_codebase_analyze",
		"manage_mcp_server",
		"manage_subagent",
		"manage_task",
		"memory",
		"move_file",
		"quantum_council",
		"read_mcp_resource",
		"remember_lesson",
		"remember_preference",
		"research_synthesis",
		"schedule",
		"session_search",
		"skill_manage",
		"skills_list",
		"spawn_subagent",
		"todo_list",
		"tool_call",
		"tool_forge",
		"vision_analyze",
	}
)

// CoreToolsForRole returns the baseline always-disclosed tool set for a runtime role and prompt profile.
func CoreToolsForRole(role, profile string) map[string]bool {
	isCompact := strings.EqualFold(strings.TrimSpace(profile), "compact")
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "coding_agent", "coding", "code":
		if isCompact {
			return codingCompactCoreTools
		}
		return codingFullCoreTools
	default:
		if isCompact {
			return assistantCompactCoreTools
		}
		return assistantFullCoreTools
	}
}

// DeferredToolsForRole computes the deferred tool names from registeredNames using strictly
// role and profile core sets, with zero prompt keyword heuristics.
func DeferredToolsForRole(role, profile string, registeredNames []string) []string {
	if len(registeredNames) == 0 {
		return append([]string(nil), defaultAssistantDeferredList...)
	}
	core := CoreToolsForRole(role, profile)
	deferred := make([]string, 0, len(registeredNames))
	for _, name := range registeredNames {
		trimmed := strings.TrimSpace(name)
		if trimmed != "" && !core[trimmed] {
			deferred = append(deferred, trimmed)
		}
	}
	return deferred
}

// DeferredToolsForProfile returns the non-core deferred tools for Assistant sessions.
// Prompt text is intentionally ignored so tool disclosure never depends on natural-language keywords.
func DeferredToolsForProfile(profile, _ string, registeredNames []string) []string {
	return DeferredToolsForRole("assistant", profile, registeredNames)
}

// DeferredTools returns the baseline deferred tools for Assistant without inspecting prompt keywords.
func DeferredTools(_ string) []string {
	return append([]string(nil), defaultAssistantDeferredList...)
}

// IsRequiredTool returns true for core orchestration tools that cannot be disabled in the UI.
func IsRequiredTool(name string) bool {
	switch name {
	case "tool_search", "tool_describe", "ask_question", "send_file", "manage_mcp_server":
		return true
	}
	return false
}
