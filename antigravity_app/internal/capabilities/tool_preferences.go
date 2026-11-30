// ============================================================================
// TỆP: internal/capabilities/tool_preferences.go
// MỤC ĐÍCH: Quản lý danh sách công cụ bị tắt theo tùy chọn người dùng trên Manager.
// LIÊN KẾT: Các phương thức SetDisabledTools, DisabledTools, ToolEnabled, IsToolDisabled được UI và agent gọi.
// ============================================================================

package capabilities

import (
	"maps"
	"sort"
	"strings"
)

var duplicateToolEquivalenceGroups = [][]string{
	{"read_file", "view_file"},
	{"write_file", "write_to_file"},
	{"edit_file", "replace_file_content", "multi_replace_file_content"},
	{"list_dir", "list_files"},
	{"grep_search", "search_code"},
	{"browser_control", "fetch_web_browser"},
	{"file_ops", "delete_file", "move_file"},
	{"git_action", "git_status", "git_diff", "git_commit", "git_checkout"},
	{"memory", "remember_lesson", "remember_preference"},
}

// [Manager.SetDisabledTools] Tác dụng: Thiết lập cấu hình / giá trị cho disabled danh sách công cụ (Tools) | Gọi tới: m.canonicalToolNameLocked, m.changed.
func (m *Manager) SetDisabledTools(names []string) {
	m.mu.Lock()
	resolved := make([]string, 0, len(names)*2)
	for _, raw := range names {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		canon := m.canonicalToolNameLocked(trimmed)
		resolved = append(resolved, trimmed, canon)
		for _, grp := range duplicateToolEquivalenceGroups {
			inGroup := false
			for _, member := range grp {
				if strings.EqualFold(member, trimmed) || strings.EqualFold(member, canon) {
					inGroup = true
					break
				}
			}
			if inGroup {
				// If the primary canonical tool of the group was disabled, disable its duplicate aliases too.
				if strings.EqualFold(grp[0], trimmed) || strings.EqualFold(grp[0], canon) {
					resolved = append(resolved, grp...)
				}
			}
		}
	}
	disabled := make(map[string]bool, len(resolved))
	for _, name := range resolved {
		disabled[name] = true
	}
	if !maps.Equal(m.disabled, disabled) {
		m.revision++
		m.disabled = disabled
	}
	m.mu.Unlock()
	m.changed()
}

// [Manager.DisabledTools] Tác dụng: Xử lý nghiệp vụ disabled danh sách công cụ (Tools) | Tệp: internal/capabilities/tool_preferences.go.
func (m *Manager) DisabledTools() []string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	names := []string{}
	for name, disabled := range m.disabled {
		if disabled {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

// [Manager.ToolEnabled] Tác dụng: Xử lý nghiệp vụ công cụ (Tool Call) enabled | Gọi tới: m.CanonicalToolName.
func (m *Manager) ToolEnabled(name string) bool {
	name = m.CanonicalToolName(name)
	m.mu.RLock()
	defer m.mu.RUnlock()
	_, registered := m.tools[name]
	return registered && !m.disabled[name]
}

// [Manager.IsToolDisabled] Tác dụng: Kiểm tra điều kiện công cụ (Tool Call) disabled | Gọi tới: m.CanonicalToolName.
func (m *Manager) IsToolDisabled(name string) bool {
	name = m.CanonicalToolName(name)
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.disabled[name]
}
