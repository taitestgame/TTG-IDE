package main

import (
	"fmt"
	"strings"
	"ttgide/internal/capabilities"
)

// GetHarnessInventory only projects display metadata. Never send credentials,
// command arguments, file contents or MCP headers to the activity graph.
func (a *App) GetHarnessInventory() []map[string]string {
	rows := []map[string]string{}
	add := func(kind, name, group, state, detail string) {
		rows = append(rows, map[string]string{"kind": kind, "name": name, "group": group, "state": state, "detail": detail})
	}
	enabled := func(on bool) string {
		if on {
			return "Đã bật"
		}
		return "Đã tắt"
	}
	tools := func(manager *capabilities.Manager, mode string) {
		if manager == nil {
			return
		}
		for _, t := range manager.GetAllDefinitions() {
			category := t.Category
			if category == "" {
				category = "general"
			}
			add("tools", t.Name, category, enabled(manager.ToolEnabled(t.Name)), mode+" · "+t.Description)
		}
	}
	a.assistantMu.Lock()
	svc := a.assistantSvc
	a.assistantMu.Unlock()
	if svc != nil {
		svc.mu.Lock()
		if !svc.closed && svc.ownerGen == a.currentWorkspaceGeneration() {
			tools(svc.tools, "Trợ lý")
		}
		svc.mu.Unlock()
	}
	a.reviewApplyMu.Lock()
	defer a.reviewApplyMu.Unlock()
	tools(a.capManager, "Vibe")
	if a.extensionMgr != nil {
		for _, ext := range a.extensionMgr.List() {
			add("extensions", ext.Manifest.Name, ext.Manifest.Version, enabled(ext.Enabled), strings.Join(append(append([]string{ext.Manifest.Title}, ext.Servers...), ext.Skills...), " · "))
		}
	}
	for _, s := range a.GetSkills() {
		add("skills", s.Name, s.Category, "Đã nạp", s.Description)
	}
	for _, s := range a.GetMCPServers() {
		add("mcp", s.Name, s.Transport, s.Status, fmt.Sprintf("%d công cụ", s.ToolCount))
	}
	for _, c := range a.GetIDEConnectors() {
		add("catalog", c.Name, c.Transport, "Danh mục", c.Description)
	}
	for _, m := range a.configuredModels {
		add("models", m.Model, m.ProviderName, "Đã cấu hình", m.Name)
	}
	state := "Đã dừng"
	if a.GetTelegramGatewayStatus().Running {
		state = "Đang chạy"
	}
	add("extensions", "Telegram", "Gateway", state, "Kênh Trợ lý")
	return rows
}
