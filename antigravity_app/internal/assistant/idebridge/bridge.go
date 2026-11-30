// =============================================================================
// TỆP: internal/assistant/idebridge/bridge.go
// MỤC ĐÍCH: Định nghĩa công cụ cầu nối 'ide_control' giúp Trợ lý TTG OmniCore
//           điều khiển IDE, đổi AI model và giao việc trực tiếp cho Coding Agent.
// =============================================================================

package idebridge

import "ttgide/internal/capabilities"

// ToolDefinition trả về cấu trúc JSON Schema của công cụ ide_control.
// [ToolDefinition] Tác dụng: Xử lý nghiệp vụ công cụ (Tool Call) definition | Tệp: internal/assistant/idebridge/bridge.go.
func ToolDefinition() capabilities.ToolDefinition {
	return capabilities.ToolDefinition{
		Name:        "ide_control",
		Category:    "agent",
		Description: "Control TTG IDE, AI model selection, and the Coding Agent harness. Actions: 'status' (workspace, active models, running tasks), 'list_models' (list configured AI models), 'select_model' (switch AI model for 'code', 'assistant', or 'subagent'), 'open_ide' (switch IDE mode or open a coding session on screen), 'run_task' (delegate a coding goal to the Coding Agent with optional model override, wait=true for synchronous completion, and open_in_ide=true), 'task_status' (read coding task messages/progress), 'steer_task' (send live steering or follow-up instructions to a coding task), 'cancel_task' (stop a running coding task). Never changes workspace root.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"action": map[string]any{
					"type": "string",
					"enum": []string{"status", "list_models", "select_model", "open_ide", "run_task", "task_status", "cancel_task", "steer_task"},
				},
				"task_id":          map[string]any{"type": "string", "description": "Existing coding session ID for task_status/steer_task/cancel_task. Omit for run_task: it creates a new supervised child. Status/steer/cancel default to the latest task belonging to this parent conversation."},
				"previous_task_id": map[string]any{"type": "string", "description": "Optional failed/unverified child task_id being repaired when action='run_task'."},
				"goal":        map[string]any{"type": "string", "description": "Coding goal or steering instruction for run_task / steer_task."},
				"files":       map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Target file paths for run_task."},
				"model":       map[string]any{"type": "string", "description": "Optional AI model ID from ide_control(action='list_models'). Omit on run_task to use the IDE's currently active configured model; NEVER invent unconfigured names like gpt-4o."},
				"target":      map[string]any{"type": "string", "enum": []string{"code", "assistant", "subagent", "all"}, "description": "Target runtime when action='select_model' (default: 'code')."},
				"mode":        map[string]any{"type": "string", "enum": []string{"ide", "vibe", "assistant"}, "description": "IDE view mode when action='open_ide'."},
				"wait":        map[string]any{"type": "boolean", "description": "Event-driven wait for child completion (no busy polling). Defaults to true on run_task; also supported on task_status to await a running child's completion event."},
				"open_in_ide": map[string]any{"type": "boolean", "description": "If true on run_task, focus the IDE window on the delegated coding session."},
			},
			"required": []string{"action"},
		},
	}
}

