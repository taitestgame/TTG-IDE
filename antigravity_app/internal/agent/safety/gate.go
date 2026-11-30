// ============================================================================
// TỆP: internal/agent/safety/gate.go
// MỤC ĐÍCH: Cổng kiểm duyệt an toàn (Safety Gate), phân loại quyền công cụ
//           (ReadOnly, Write, Dangerous) theo chế độ strict/balanced/yolo.
// ============================================================================

package safety

import (
	"fmt"
	"strings"
)

type PermissionLevel int

const (
	PermReadOnly PermissionLevel = iota
	PermWrite
	PermDangerous
)

var blockedPatterns = []string{
	"rm -rf /", "rm -rf ~", "rm -rf *",
	"git push -f", "git push --force",
	"DROP DATABASE", "DROP TABLE",
	"format C:", "del /s /q C:",
	":(){:|:&};:",
	"mkfs.", "dd if=",
}

// [SafetyGate] Cấu trúc dữ liệu (struct) biểu diễn safety gate (internal/agent/safety/gate.go).
type SafetyGate struct {
	mode string
}

// [NewSafetyGate] Tác dụng: Khởi tạo đối tượng mới cho safety gate | Tệp: internal/agent/safety/gate.go.
func NewSafetyGate(mode string) *SafetyGate {
	if mode == "" {
		mode = "balanced"
	}
	return &SafetyGate{mode: mode}
}

// [SafetyGate.Check] Tác dụng: Kiểm tra tính hợp lệ / trạng thái check | Tệp: internal/agent/safety/gate.go.
func (sg *SafetyGate) Check(toolName string, args map[string]any, requiresAuth bool) (bool, string) {
	_ = requiresAuth
	if idx := strings.LastIndex(toolName, ":"); idx >= 0 {
		toolName = toolName[idx+1:]
	}
	action, _ := args["action"].(string)
	if action == "" {
		action, _ = args["Action"].(string)
	}
	if toolName == "run_command" || (toolName == "desktop_control" && strings.EqualFold(action, "run_desktop_command")) {
		cmd, _ := args["command"].(string)
		cmdLower := strings.ToLower(cmd)
		for _, pattern := range blockedPatterns {
			if strings.Contains(cmdLower, strings.ToLower(pattern)) {
				return false, fmt.Sprintf("❌ BLOCKED: Lệnh chứa pattern nguy hiểm '%s'", pattern)
			}
		}
	}
	return true, "Allowed by hard safety checks"
}

