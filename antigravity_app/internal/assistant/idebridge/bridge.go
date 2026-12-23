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
		Description: "Control TTG IDE and the Coding Agent. Actions: 'status', 'list_models', 'select_model', 'open_ide' (only when the user asks to navigate), 'run_task' (delegate to Vibe in the background and keep the current view), 'task_status', 'steer_task', 'cancel_task'. Never changes workspace root.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"action": map[string]any{
					"type": "string",
					"enum": []string{"status", "list_models", "select_model", "open_ide", "run_task", "task_status", "cancel_task", "steer_task"},
				},
				"task_id":              map[string]any{"type": "string", "description": "Existing coding session ID for task_status/steer_task/cancel_task. Omit for run_task: it creates a new supervised child. task_status can use the latest task in this conversation. steer_task and cancel_task require an explicit ID."},
				"previous_task_id":     map[string]any{"type": "string", "description": "Optional failed/unverified child task_id being repaired when action='run_task'."},
				"goal":                 map[string]any{"type": "string", "description": "Coding goal or steering instruction for run_task / steer_task."},
				"verification_command": map[string]any{"type": "string", "description": "For run_task when tests are requested, supply the exact test command Vibe should run from the workspace root after the final edit. Use the user-specified command when supplied. A runtime version check is not a test."},
				"files":                map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Target file paths for run_task."},
				"vibe_permissions": map[string]any{"type": "array", "uniqueItems": true, "items": map[string]any{
					"type": "string", "enum": []string{"project_write", "command_exec"},
				}, "description": "Request project_write when the user asks Vibe to create or edit files, and command_exec for sandboxed build or test. Vibe asks the operator to approve these capabilities separately. Omit for read-only work."},
				"model":       map[string]any{"type": "string", "description": "Optional AI model ID from ide_control(action='list_models'). Omit on run_task to use the IDE's currently active configured model; Use a model ID returned by the configured model list."},
				"target":      map[string]any{"type": "string", "enum": []string{"code", "assistant", "subagent", "all"}, "description": "Target runtime when action='select_model' (default: 'code')."},
				"mode":        map[string]any{"type": "string", "enum": []string{"ide", "vibe", "assistant"}, "description": "IDE view mode when action='open_ide'."},
				"open_in_ide": map[string]any{"type": "boolean", "description": "Deprecated. Delegated tasks keep the current view."},
				"wait":        map[string]any{"type": "boolean", "description": "Event-driven wait for child completion (no busy polling). Defaults to true on run_task; also supported on task_status to await a running child's completion event."},
			},
			"required": []string{"action"},
		},
	}
}
