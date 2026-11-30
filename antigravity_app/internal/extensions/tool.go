// ============================================================================
// TỆP: internal/extensions/tool.go
// MỤC ĐÍCH: Công cụ catalog extension: tìm kiếm và cài extension từ danh mục.
// LIÊN KẾT: RegisterCatalogTool dùng capabilities.Manager, extensions.Manager và mcp.Manager.
// ============================================================================

package extensions

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"ttgide/internal/capabilities"
	"ttgide/internal/capabilities/tools/mcp"
)

// RegisterCatalogTool exposes the catalog and lifecycle to the agent. Install
// and uninstall still go through Manager, so policy, path checks and state
// writes stay in one place.
// [RegisterCatalogTool] Tác dụng: Đăng ký năng lực / công cụ catalog công cụ (Tool Call) | Gọi tới: cm.Register, manager.Catalog, encodeJSON, searchCatalog, manager.List, findManifest, manager.Install, manager.SetEnabled, manager.Uninstall.
func RegisterCatalogTool(cm *capabilities.Manager, manager *Manager, catalog []Manifest, mcpManager *mcp.Manager) {
	if cm == nil || manager == nil {
		return
	}
	cm.Register(capabilities.Tool{
		Definition: capabilities.ToolDefinition{
			Name: "extension_catalog", Category: "extensions",
			// Installing or enabling a package registers MCP servers that run a
			// command taken from the package's mcp.json on connect, so this tool
			// always requires explicit approval.
			RequiresAuth: true,
			Description:  "Browse, install, enable, disable and remove workspace extension packages. A package ships an mcp.json and/or skill directories; installing fetches its repository at the pinned commit and registers its MCP servers and skills. No package code is executed.",
			Parameters: map[string]any{"type": "object", "properties": map[string]any{
				"action": map[string]any{"type": "string", "enum": []string{"list", "search", "installed", "install", "enable", "disable", "uninstall"}},
				"name":   map[string]any{"type": "string", "description": "Package name from the catalog or from installed."},
				"query":  map[string]any{"type": "string", "description": "Optional substring filter for search."},
			}, "required": []string{"action"}},
		},
		Handler: func(ctx context.Context, args map[string]any) (string, error) {
			action, _ := args["action"].(string)
			action = strings.ToLower(strings.TrimSpace(action))
			name, _ := args["name"].(string)
			currentCatalog := catalog
			if action == "list" || action == "search" || action == "install" {
				var err error
				currentCatalog, err = manager.Catalog()
				if err != nil {
					return "", err
				}
			}
			switch strings.ToLower(strings.TrimSpace(action)) {
			case "list":
				return encodeJSON(currentCatalog), nil
			case "search":
				query, _ := args["query"].(string)
				return encodeJSON(searchCatalog(currentCatalog, query)), nil
			case "installed":
				return encodeJSON(manager.List()), nil
			case "install":
				entry, ok := findManifest(currentCatalog, name)
				if !ok {
					return "", fmt.Errorf("package %q is not in the catalog", name)
				}
				record, err := manager.Install(ctx, entry, mcpManager)
				if err != nil {
					return "", err
				}
				return encodeJSON(record), nil
			case "enable", "disable":
				record, err := manager.SetEnabled(name, strings.EqualFold(action, "enable"), mcpManager)
				if err != nil {
					return "", err
				}
				return encodeJSON(record), nil
			case "uninstall":
				if err := manager.Uninstall(name, mcpManager); err != nil {
					return "", err
				}
				return "Package " + name + " removed.", nil
			default:
				return "", fmt.Errorf("unsupported action %q", action)
			}
		},
	})
}

// [searchCatalog] Tác dụng: Tìm kiếm và truy vấn catalog | Tệp: internal/extensions/tool.go.
func searchCatalog(catalog []Manifest, query string) []Manifest {
	query = strings.ToLower(strings.TrimSpace(query))
	if query == "" {
		return catalog
	}
	out := make([]Manifest, 0, len(catalog))
	for _, entry := range catalog {
		haystack := strings.ToLower(entry.Name + " " + entry.Title + " " + entry.Description + " " + entry.Category)
		if strings.Contains(haystack, query) {
			out = append(out, entry)
		}
	}
	return out
}

// [findManifest] Tác dụng: Dò tìm phần tử manifest | Tệp: internal/extensions/tool.go.
func findManifest(catalog []Manifest, name string) (Manifest, bool) {
	for _, entry := range catalog {
		if strings.EqualFold(entry.Name, name) {
			return entry, true
		}
	}
	return Manifest{}, false
}

// [encodeJSON] Tác dụng: Mã hóa dữ liệu json | Gọi tới: json.MarshalIndent.
func encodeJSON(value any) string {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return "{}"
	}
	return string(data)
}
