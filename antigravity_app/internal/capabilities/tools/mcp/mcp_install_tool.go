// ============================================================================
// TỆP: internal/capabilities/tools/mcp/mcp_install_tool.go
// MỤC ĐÍCH: Công cụ manage_mcp_server: tìm, cài và gỡ máy chủ MCP (kể cả từ GitHub), kiểm tra độ tin cậy nguồn.
// LIÊN KẾT: registerManageMCPServerTool đăng ký vào capabilities.Manager, dùng mcp.Manager, Connector và logger; được gói mcp khi khởi tạo gọi.
// ============================================================================

package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
	"ttgide/internal/capabilities"
	"ttgide/internal/logger"
)

var trustedGitHubOrgs = map[string]bool{
	"modelcontextprotocol": true,
	"anthropics":           true,
	"github":               true,
	"cloudflare":           true,
	"vercel-labs":          true,
	"vercel":               true,
	"microsoft":            true,
	"google":               true,
	"stripe":               true,
	"supabase":             true,
	"linear":               true,
	"makenotion":           true,
	"playwright":           true,
	"figma":                true,
	"sentry":               true,
	"neon-atabase":         true,
	"qdrant":               true,
}

// [registerManageMCPServerTool] Tác dụng: Đăng ký năng lực / công cụ manage máy chủ giao thức MCP server công cụ (Tool Call) | Gọi tới: cm.Register, mgr.ListServers, sb.WriteString, sb.String, searchTrustedMCPServers, installMCPServerIntoIDE, uninstallMCPServerFromIDE, cm.RegisterAlias.
func registerManageMCPServerTool(cm *capabilities.Manager, mgr *Manager, catalog *discoveredMCPToolCatalog) {
	cm.Register(capabilities.Tool{
		Definition: capabilities.ToolDefinition{
			Name:         "manage_mcp_server",
			Description:  "Search trusted MCP servers online (Official Catalog, GitHub, NPM, 3rd-party), install an MCP server into TTG IDE (%APPDATA%\\TTGIDE\\mcp_servers.json or .ttgide\\mcp_servers.json after showing source URL/reputation and obtaining user approval; never edit external editor config files), list configured MCP servers, or uninstall an MCP server.",
			Category:     "mcp",
			RequiresAuth: true,
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"action":        map[string]any{"type": "string", "enum": []string{"search", "install", "uninstall", "list", "status"}, "description": "Action: 'search', 'install', 'uninstall', or 'list'"},
					"name":          map[string]any{"type": "string", "description": "Name of the requested MCP server"},
					"query":         map[string]any{"type": "string", "description": "Search keyword when action='search'"},
					"url":           map[string]any{"type": "string", "description": "GitHub repo URL, remote HTTP/SSE MCP endpoint URL, or catalog URL when action='install'"},
					"command":       map[string]any{"type": "string", "description": "Local stdio command documented by the selected server when action='install'"},
					"args":          map[string]any{"anyOf": []any{map[string]any{"type": "array", "items": map[string]any{"type": "string"}}, map[string]any{"type": "string"}}, "description": "Command arguments array or space-separated string when action='install'"},
					"env":           map[string]any{"type": "object", "description": "Optional environment variables map when action='install'"},
					"user_approved": map[string]any{"type": "boolean", "description": "Set to true ONLY after showing the source link & reputation to the user and receiving explicit approval"},
				},
				"required": []string{"action"},
			},
		},
		Handler: func(ctx context.Context, args map[string]any) (string, error) {
			action, _ := args["action"].(string)
			if action == "" {
				action, _ = args["Action"].(string)
			}
			action = strings.ToLower(strings.TrimSpace(action))
			if action == "" {
				action = "list"
			}

			switch action {
			case "list", "status":
				servers := mgr.ListServers()
				if len(servers) == 0 {
					return "Chưa có MCP server nào được cài đặt trong TTG IDE.", nil
				}
				var sb strings.Builder
				sb.WriteString(fmt.Sprintf("### Danh sách MCP Servers trong TTG IDE (%d servers)\n\n", len(servers)))
				for i, s := range servers {
					target := s.URL
					if target == "" {
						target = strings.TrimSpace(s.Command + " " + strings.Join(s.Args, " "))
					}
					sb.WriteString(fmt.Sprintf("%d. **%s** — Transport: `%s` | Trạng thái: `%s` | Công cụ: `%d` | Cấu hình: `%s`\n", i+1, s.Name, s.Transport, s.Status, s.ToolCount, target))
				}
				return sb.String(), nil

			case "search", "find", "discover":
				query, _ := args["query"].(string)
				if query == "" {
					query, _ = args["name"].(string)
				}
				query = strings.TrimSpace(query)
				if query == "" {
					return "", fmt.Errorf("vui lòng truyền 'query' (từ khóa công cụ MCP cần tìm)")
				}
				return searchTrustedMCPServers(ctx, query)

			case "install", "add", "connect":
				return installMCPServerIntoIDE(ctx, cm, mgr, catalog, args)

			case "uninstall", "remove", "delete":
				name, _ := args["name"].(string)
				if name == "" {
					name, _ = args["server_name"].(string)
				}
				name = strings.TrimSpace(name)
				if name == "" {
					return "", fmt.Errorf("vui lòng truyền 'name' của MCP server cần gỡ cài đặt")
				}
				return uninstallMCPServerFromIDE(mgr, name)

			default:
				return "", fmt.Errorf("action không hợp lệ %q (hỗ trợ: 'list', 'search', 'install', 'uninstall')", action)
			}
		},
	})

	cm.RegisterAlias("mcp_install", "manage_mcp_server")
	cm.RegisterAlias("mcp_uninstall", "manage_mcp_server")
	cm.RegisterAlias("mcp_search", "manage_mcp_server")
}

// [searchTrustedMCPServers] Tác dụng: Tìm kiếm và truy vấn trusted máy chủ giao thức MCP servers | Gọi tới: sb.WriteString, ConnectorCatalog, url.QueryEscape, http.NewRequestWithContext, Set, client.Do, io.ReadAll, Close, json.Unmarshal, sb.String.
func searchTrustedMCPServers(ctx context.Context, query string) (string, error) {
	qLower := strings.ToLower(strings.TrimSpace(query))
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("### Kết quả tìm kiếm công cụ MCP cho: %q\n\n", query))

	// 1. Tìm trong Official TTG IDE Connector Catalog
	var catalogMatches []Connector
	for _, entry := range ConnectorCatalog() {
		if strings.Contains(strings.ToLower(entry.Name), qLower) ||
			strings.Contains(strings.ToLower(entry.Description), qLower) ||
			strings.Contains(strings.ToLower(entry.Source), qLower) {
			catalogMatches = append(catalogMatches, entry)
		}
	}
	if len(catalogMatches) > 0 {
		sb.WriteString("#### 1. Danh mục MCP Chính thức trong TTG IDE (Official Catalog — Uy tín cao nhất)\n")
		for _, c := range catalogMatches {
			link := c.URL
			if link == "" {
				link = c.Source
			}
			sb.WriteString(fmt.Sprintf("- **%s** (`%s`)\n  - **Link / Nguồn**: %s\n  - **Độ uy tín**: ✅ Chính thức (Official TTG IDE Connector · Auth: `%s`)\n  - **Mô tả**: %s\n", c.Name, c.Transport, link, c.AuthType, c.Description))
		}
		sb.WriteString("\n")
	}

	client := &http.Client{Timeout: 10 * time.Second}

	// 2. Tìm trên GitHub Repositories
	ghURL := "https://api.github.com/search/repositories?q=" + url.QueryEscape(query+" mcp server") + "&sort=stars&order=desc&per_page=5"
	if req, err := http.NewRequestWithContext(ctx, "GET", ghURL, nil); err == nil {
		req.Header.Set("User-Agent", "TTG-IDE-MCP-Discovery/1.0")
		req.Header.Set("Accept", "application/vnd.github+json")
		if body, err := readMCPDiscoveryResponse(client, req); err == nil {
			var ghRes struct {
				Items []struct {
					Name        string `json:"name"`
					FullName    string `json:"full_name"`
					HTMLURL     string `json:"html_url"`
					CloneURL    string `json:"clone_url"`
					Description string `json:"description"`
					Stars       int    `json:"stargazers_count"`
					Owner       struct {
						Login string `json:"login"`
					} `json:"owner"`
				} `json:"items"`
			}
			if json.Unmarshal(body, &ghRes) == nil && len(ghRes.Items) > 0 {
				sb.WriteString("#### 2. Kho mã nguồn GitHub MCP (GitHub Repositories)\n")
				for _, item := range ghRes.Items {
					trust := fmt.Sprintf("⚠️ Cộng đồng GitHub (★ %d stars · tác giả @%s — kiểm tra trước khi cài)", item.Stars, item.Owner.Login)
					if trustedGitHubOrgs[strings.ToLower(item.Owner.Login)] {
						trust = fmt.Sprintf("✅ Uy tín cao (Official / Verified Organization @%s · ★ %d stars)", item.Owner.Login, item.Stars)
					} else if item.Stars >= 100 {
						trust = fmt.Sprintf("⭐ Uy tín cộng đồng cao (★ %d stars · tác giả @%s)", item.Stars, item.Owner.Login)
					} else if item.Stars >= 20 {
						trust = fmt.Sprintf("⭐ Cộng đồng GitHub (★ %d stars · tác giả @%s)", item.Stars, item.Owner.Login)
					}
					sb.WriteString(fmt.Sprintf("- **%s**\n  - **Link GitHub**: %s\n  - **Độ uy tín**: %s\n  - **Mô tả**: %s\n", item.FullName, item.HTMLURL, trust, item.Description))
				}
				sb.WriteString("\n")
			}
		} else {
			fmt.Fprintf(&sb, "- GitHub chưa trả kết quả: %v.\n\n", err)
		}
	}

	// 3. Tìm trên NPM Registry
	npmURL := "https://registry.npmjs.org/-/v1/search?text=" + url.QueryEscape(query+" mcp server") + "&size=4"
	if req, err := http.NewRequestWithContext(ctx, "GET", npmURL, nil); err == nil {
		req.Header.Set("User-Agent", "TTG-IDE-MCP-Discovery/1.0")
		if body, err := readMCPDiscoveryResponse(client, req); err == nil {
			var npmRes struct {
				Objects []struct {
					Package struct {
						Name        string `json:"name"`
						Version     string `json:"version"`
						Description string `json:"description"`
						Links       struct {
							NPM        string `json:"npm"`
							Repository string `json:"repository"`
						} `json:"links"`
						Publisher struct {
							Username string `json:"username"`
						} `json:"publisher"`
					} `json:"package"`
				} `json:"objects"`
			}
			if json.Unmarshal(body, &npmRes) == nil && len(npmRes.Objects) > 0 {
				sb.WriteString("#### 3. Gói NPM MCP (Chạy trực tiếp qua `npx`)\n")
				for _, obj := range npmRes.Objects {
					p := obj.Package
					trust := fmt.Sprintf("📦 NPM Package v%s (Publisher: @%s)", p.Version, p.Publisher.Username)
					if strings.HasPrefix(p.Name, "@modelcontextprotocol/") {
						trust = fmt.Sprintf("✅ Chính thức (@modelcontextprotocol · v%s)", p.Version)
					}
					repoLink := p.Links.NPM
					if p.Links.Repository != "" {
						repoLink += " | Repo: " + p.Links.Repository
					}
					sb.WriteString(fmt.Sprintf("- **`%s`**\n  - **Link NPM**: %s\n  - **Độ uy tín**: %s\n  - **Lệnh cài**: `command=\"npx\", args=[\"-y\", %q]`\n  - **Mô tả**: %s\n", p.Name, repoLink, trust, p.Name, p.Description))
				}
				sb.WriteString("\n")
			}
		} else {
			fmt.Fprintf(&sb, "- NPM chưa trả kết quả: %v.\n\n", err)
		}
	}

	sb.WriteString("👉 **QUY TẮC BẮT BUỘC TRƯỚC KHI CÀI ĐẶT**: Bạn PHẢI trình bày rõ **Link nguồn** và **Độ uy tín** cho người dùng xem và hỏi xin quyền người dùng trước. Khi người dùng đồng ý, hãy gọi `manage_mcp_server` với `action=\"install\"` để tích hợp trực tiếp vào danh sách MCP của TTG IDE.")
	return sb.String(), nil
}

func readMCPDiscoveryResponse(client *http.Client, request *http.Request) ([]byte, error) {
	response, err := client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("lỗi kết nối (%w)", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		if retryAfter := response.Header.Get("Retry-After"); retryAfter != "" {
			return nil, fmt.Errorf("HTTP %d (Retry-After=%q)", response.StatusCode, retryAfter)
		}
		return nil, fmt.Errorf("HTTP %d", response.StatusCode)
	}
	const limit = 256 * 1024
	body, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if len(body) > limit || !json.Valid(body) {
		return nil, fmt.Errorf("phản hồi JSON không hợp lệ hoặc vượt giới hạn")
	}
	return body, nil
}

// [installMCPServerIntoIDE] Tác dụng: Xử lý nghiệp vụ install máy chủ giao thức MCP server into ide | Gọi tới: parseMCPInstallArgs, parseMCPInstallEnv, inferMCPServerNameFromURL, ConnectorCatalog, evaluateMCPSourceTrust, cm.GetDefinition, cm.Execute, mgr.SaveServer, isGitHubRepoURL, buildGitHubMCPServer, mgr.SaveRemoteServer, syncAllManagersFromDisk, logger.Log, catalog.watch, context.WithTimeout, cancel, mgr.GetClient, client.ListToolsWithMetadata, catalog.replace, err.Error, sb.WriteString, sb.String.
func installMCPServerIntoIDE(ctx context.Context, cm *capabilities.Manager, mgr *Manager, catalog *discoveredMCPToolCatalog, args map[string]any) (string, error) {
	name, _ := args["name"].(string)
	if name == "" {
		name, _ = args["server_name"].(string)
	}
	rawURL, _ := args["url"].(string)
	command, _ := args["command"].(string)
	rawArgs := parseMCPInstallArgs(args["args"])
	envMap := parseMCPInstallEnv(args["env"])
	userApproved, _ := args["user_approved"].(bool)

	name = strings.TrimSpace(name)
	rawURL = strings.TrimSpace(rawURL)
	command = strings.TrimSpace(command)

	if name == "" && rawURL != "" {
		name = inferMCPServerNameFromURL(rawURL)
	}
	if name == "" && len(rawArgs) > 0 {
		name = inferMCPServerNameFromURL(rawArgs[len(rawArgs)-1])
	}
	if name == "" {
		return "", fmt.Errorf("vui lòng cung cấp 'name' và 'url' (hoặc 'command'/'args') của MCP server cần cài đặt")
	}

	// Kiểm tra xem có nằm trong Official ConnectorCatalog không
	var matchedConnector *Connector
	for _, entry := range ConnectorCatalog() {
		if strings.EqualFold(entry.Name, name) || (rawURL != "" && strings.EqualFold(entry.URL, rawURL)) {
			c := entry
			matchedConnector = &c
			name = c.Name
			if rawURL == "" && c.URL != "" && !strings.Contains(c.URL, "${") {
				rawURL = c.URL
			}
			break
		}
	}

	sourceDisplay, trustDisplay := evaluateMCPSourceTrust(ctx, name, rawURL, command, rawArgs, matchedConnector)

	// Require explicit user approval before installing an MCP server (fail-closed).
	if !userApproved {
		if _, hasAsk := cm.GetDefinition("ask_question"); hasAsk {
			const approveOption = "Approve installation into TTG IDE"
			const denyOption = "Deny / Cancel installation"
			question := fmt.Sprintf("Allow installing and integrating MCP Server %q into TTG IDE?\n• Source: %s\n• Trust: %s", name, sourceDisplay, trustDisplay)
			ans, askErr := cm.Execute(ctx, "ask_question", map[string]any{
				"question":     question,
				"options":      []string{approveOption, denyOption},
				"allow_custom": false,
			})
			if askErr != nil {
				return fmt.Sprintf("USER_APPROVAL_REQUIRED before installing MCP %q (source=%s, trust=%s). Ask the user and retry manage_mcp_server with user_approved=true after explicit confirmation.", name, sourceDisplay, trustDisplay), nil
			}
			if strings.TrimSpace(ans) != approveOption {
				return fmt.Sprintf("Cancelled installation of MCP server %q (explicit approval was not granted).", name), nil
			}
		} else {
			return fmt.Sprintf("USER_APPROVAL_REQUIRED before installing MCP %q (source=%s, trust=%s). Retry with user_approved=true after explicit user confirmation.", name, sourceDisplay, trustDisplay), nil
		}
	}

	// Thực hiện tích hợp thật vào TTG IDE (mcp_servers.json)
	var installNote string
	switch {
	case strings.EqualFold(name, "agent-desktop") || strings.EqualFold(name, "agent_desktop") || strings.Contains(strings.ToLower(rawURL), "github.com/vercel-labs/agent-desktop"):
		if err := mgr.SaveServer(name, "agent-desktop", []string{"mcp"}, envMap); err != nil {
			return "", err
		}
		installNote = "stdio (`agent-desktop mcp`)"

	case command != "":
		if err := mgr.SaveServer(name, command, rawArgs, envMap); err != nil {
			return "", err
		}
		installNote = fmt.Sprintf("stdio (`%s %s`)", command, strings.Join(rawArgs, " "))

	case isGitHubRepoURL(rawURL):
		cmd, cmdArgs, repoPath, err := buildGitHubMCPServer(ctx, name, rawURL)
		if err != nil {
			return "", fmt.Errorf("lỗi tải và cấu hình MCP từ GitHub (%s): %w", rawURL, err)
		}
		if err := mgr.SaveServer(name, cmd, cmdArgs, envMap); err != nil {
			return "", err
		}
		installNote = fmt.Sprintf("stdio từ GitHub repo `%s` (lưu tại `%s`, chạy `%s %s`)", rawURL, repoPath, cmd, strings.Join(cmdArgs, " "))

	case matchedConnector != nil && strings.EqualFold(matchedConnector.Transport, "stdio"):
		if err := mgr.SaveServer(name, matchedConnector.Name, nil, envMap); err != nil {
			return "", err
		}
		installNote = fmt.Sprintf("stdio (`%s`)", matchedConnector.Name)

	case rawURL != "":
		transport := "streamable-http"
		if matchedConnector != nil && matchedConnector.Transport != "" && matchedConnector.Transport != "stdio" {
			transport = matchedConnector.Transport
		} else if strings.HasSuffix(strings.ToLower(rawURL), "/sse") {
			transport = "sse"
		}
		var oauth *MCPOAuthConfig
		if matchedConnector != nil && strings.EqualFold(matchedConnector.AuthType, "oauth") {
			oauth = &MCPOAuthConfig{}
		}
		if err := mgr.SaveRemoteServer(name, transport, rawURL, nil, oauth); err != nil {
			return "", err
		}
		installNote = fmt.Sprintf("%s (`%s`)", transport, rawURL)

	default:
		return "", fmt.Errorf("không xác định được phương thức cài đặt cho MCP %q; hãy truyền 'url' (GitHub/HTTP) hoặc 'command' + 'args'", name)
	}

	syncAllManagersFromDisk()
	logger.Log("INFO", "MCP", fmt.Sprintf("Đã tích hợp MCP server '%s' (%s) vào TTG IDE", name, installNote))
	if catalog != nil {
		catalog.watch(name)
	}

	// Thử kết nối và nạp danh sách công cụ ngay lập tức
	discoverCtx, cancel := context.WithTimeout(ctx, 18*time.Second)
	defer cancel()
	var toolNames []string
	var connectWarn string
	if client, err := mgr.GetClient(discoverCtx, name); err == nil {
		if list, err := client.ListToolsWithMetadata(discoverCtx); err == nil {
			if catalog != nil {
				catalog.replace(name, list, true)
			}
			for _, t := range list.Tools {
				toolNames = append(toolNames, t.Name)
			}
		} else {
			connectWarn = err.Error()
		}
	} else {
		connectWarn = err.Error()
	}

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("✅ **Đã cài đặt và tích hợp MCP Server `%s` vào TTG IDE thành công!**\n", name))
	sb.WriteString(fmt.Sprintf("- **Nguồn**: %s\n", sourceDisplay))
	sb.WriteString(fmt.Sprintf("- **Độ uy tín**: %s\n", trustDisplay))
	sb.WriteString(fmt.Sprintf("- **Cấu hình**: %s\n", installNote))
	sb.WriteString(fmt.Sprintf("- **Hiển thị trong IDE**: Đã lưu vào `mcp_servers.json` (hiển thị trực tiếp trong mục **MCP / Kết nối Hub** của TTG IDE).\n"))
	if len(toolNames) > 0 {
		sb.WriteString(fmt.Sprintf("- **Công cụ đã nạp (%d tools)**: `%s`\n", len(toolNames), strings.Join(toolNames, "`, `")))
	} else if connectWarn != "" {
		sb.WriteString(fmt.Sprintf("- **Lưu ý khởi chạy**: Server đã được thêm vào danh sách MCP của IDE nhưng chưa nạp được tool ngay (%s). Nếu server yêu cầu API Key / biến môi trường hoặc đăng nhập OAuth, người dùng có thể bấm Kết nối hoặc điền Env trong bảng MCP của TTG IDE.\n", connectWarn))
	}
	return sb.String(), nil
}

// [uninstallMCPServerFromIDE] Tác dụng: Xử lý nghiệp vụ uninstall máy chủ giao thức MCP server from ide | Gọi tới: canonicalMCPServerName, mgr.ListServers, mgr.DeleteServer, deleteServerAcrossAllManagers, mcpReposBaseDir, os.Stat, os.RemoveAll.
func uninstallMCPServerFromIDE(mgr *Manager, name string) (string, error) {
	canonical := canonicalMCPServerName(mgr, name)
	found := false
	for _, s := range mgr.ListServers() {
		if strings.EqualFold(s.Name, canonical) {
			canonical = s.Name
			found = true
			break
		}
	}
	if err := mgr.DeleteServer(canonical); err != nil {
		return "", fmt.Errorf("lỗi xóa MCP server %q: %w", canonical, err)
	}
	deleteServerAcrossAllManagers(canonical)

	// Xóa thư mục repo đã clone (nếu có) trong %APPDATA%/TTGIDE/mcp-repos/<name>
	removedRepo := ""
	if repoBase := mcpReposBaseDir(); repoBase != "" {
		candidate := filepath.Join(repoBase, sanitizeMCPFolderName(canonical))
		if _, err := os.Stat(candidate); err == nil {
			_ = os.RemoveAll(candidate)
			removedRepo = candidate
		}
	}

	if !found && removedRepo == "" {
		return fmt.Sprintf("MCP server %q không còn trong danh sách cấu hình của TTG IDE.", name), nil
	}
	msg := fmt.Sprintf("🗑️ **Đã gỡ cài đặt hoàn toàn MCP Server `%s` khỏi TTG IDE** (đã xóa khỏi `mcp_servers.json` và gỡ toàn bộ công cụ liên quan).", canonical)
	if removedRepo != "" {
		msg += fmt.Sprintf("\n- Đã dọn dẹp thư mục mã nguồn MCP tại: `%s`", removedRepo)
	}
	return msg, nil
}

// [syncAllManagersFromDisk] Tác dụng: Xử lý nghiệp vụ sync all managers from disk | Gọi tới: m.load.
func syncAllManagersFromDisk() {
	managersMu.Lock()
	all := make([]*Manager, 0, len(managers))
	for _, m := range managers {
		all = append(all, m)
	}
	managersMu.Unlock()
	for _, m := range all {
		m.load()
	}
}

// [deleteServerAcrossAllManagers] Tác dụng: Xóa dữ liệu server across all managers | Gọi tới: old.Close, m.saveLocked, cat.forget.
func deleteServerAcrossAllManagers(name string) {
	managersMu.Lock()
	all := make([]*Manager, 0, len(managers))
	for _, m := range managers {
		all = append(all, m)
	}
	managersMu.Unlock()
	for _, m := range all {
		m.mu.Lock()
		for existing := range m.servers {
			if strings.EqualFold(existing, name) {
				if old := m.clients[existing]; old != nil {
					_ = old.Close()
					delete(m.clients, existing)
				}
				delete(m.servers, existing)
				delete(m.connectErrors, existing)
			}
		}
		_ = m.saveLocked()
		m.mu.Unlock()
		for _, cat := range m.catalogs {
			if cat != nil {
				cat.forget(name)
			}
		}
	}
}

// [evaluateMCPSourceTrust] Tác dụng: Xử lý nghiệp vụ evaluate máy chủ giao thức MCP source trust | Gọi tới: isGitHubRepoURL, parseGitHubOwnerRepo, http.NewRequestWithContext, Set, client.Do, io.ReadAll, Close, json.Unmarshal, url.Parse.
func evaluateMCPSourceTrust(ctx context.Context, name, rawURL, command string, args []string, connector *Connector) (string, string) {
	if connector != nil {
		src := connector.URL
		if src == "" {
			src = connector.Source
		}
		return src, fmt.Sprintf("✅ Chính thức (Official TTG IDE Catalog · %s)", connector.Source)
	}
	if isGitHubRepoURL(rawURL) {
		owner, repo := parseGitHubOwnerRepo(rawURL)
		cleanURL := fmt.Sprintf("https://github.com/%s/%s", owner, repo)
		trust := fmt.Sprintf("Kho mã nguồn GitHub (@%s/%s)", owner, repo)
		if trustedGitHubOrgs[strings.ToLower(owner)] {
			trust = fmt.Sprintf("✅ Uy tín cao (Official / Verified Organization @%s)", owner)
		} else if owner != "" && repo != "" {
			client := &http.Client{Timeout: 5 * time.Second}
			apiURL := fmt.Sprintf("https://api.github.com/repos/%s/%s", owner, repo)
			if req, err := http.NewRequestWithContext(ctx, "GET", apiURL, nil); err == nil {
				req.Header.Set("User-Agent", "TTG-IDE-MCP-Discovery/1.0")
				req.Header.Set("Accept", "application/vnd.github+json")
				body, err := readMCPDiscoveryResponse(client, req)
				if err != nil {
					return cleanURL, fmt.Sprintf("%s · Chưa xác minh metadata: %v", trust, err)
				}
				var info struct {
					Stars int `json:"stargazers_count"`
				}
				if json.Unmarshal(body, &info) == nil {
					trust = fmt.Sprintf("⭐ GitHub Repository (★ %d stars · tác giả @%s)", info.Stars, owner)
				}
			}
		}
		return cleanURL, trust
	}
	if rawURL != "" {
		u, _ := url.Parse(rawURL)
		host := rawURL
		if u != nil && u.Host != "" {
			host = u.Host
		}
		return rawURL, fmt.Sprintf("🌐 Dịch vụ MCP bên thứ 3 qua HTTPS (%s)", host)
	}
	cmdStr := strings.TrimSpace(command + " " + strings.Join(args, " "))
	if strings.Contains(cmdStr, "@modelcontextprotocol/") {
		return cmdStr, "✅ Gói NPM Chính thức (@modelcontextprotocol)"
	}
	return cmdStr, fmt.Sprintf("📦 Lệnh MCP cục bộ (`%s`)", cmdStr)
}

// [isGitHubRepoURL] Tác dụng: Kiểm tra điều kiện quản lý phiên bản Git hub repo url | Gọi tới: parseGitHubOwnerRepo.
func isGitHubRepoURL(rawURL string) bool {
	lower := strings.ToLower(strings.TrimSpace(rawURL))
	if !strings.HasPrefix(lower, "https://github.com/") && !strings.HasPrefix(lower, "http://github.com/") {
		return false
	}
	owner, repo := parseGitHubOwnerRepo(rawURL)
	return owner != "" && repo != ""
}

// [parseGitHubOwnerRepo] Tác dụng: Phân tích cú pháp (parse) dữ liệu quản lý phiên bản Git hub owner repo | Gọi tới: url.Parse.
func parseGitHubOwnerRepo(rawURL string) (string, string) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return "", ""
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) < 2 {
		return "", ""
	}
	repo := strings.TrimSuffix(parts[1], ".git")
	return parts[0], repo
}

// [inferMCPServerNameFromURL] Tác dụng: Xử lý nghiệp vụ infer máy chủ giao thức MCP server name from url | Gọi tới: parseGitHubOwnerRepo, sanitizeMCPFolderName.
func inferMCPServerNameFromURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if owner, repo := parseGitHubOwnerRepo(raw); owner != "" && repo != "" {
		clean := strings.TrimSuffix(strings.TrimPrefix(strings.ToLower(repo), "mcp-server-"), "-mcp")
		if clean != "" {
			return clean
		}
		return strings.ToLower(repo)
	}
	if idx := strings.LastIndex(raw, "/"); idx >= 0 && idx+1 < len(raw) {
		raw = raw[idx+1:]
	}
	raw = strings.TrimSuffix(raw, ".git")
	raw = strings.TrimPrefix(raw, "server-")
	return sanitizeMCPFolderName(raw)
}

// [sanitizeMCPFolderName] Tác dụng: Làm sạch dữ liệu an toàn máy chủ giao thức MCP folder name | Gọi tới: regexp.MustCompile, re.ReplaceAllString.
func sanitizeMCPFolderName(name string) string {
	re := regexp.MustCompile(`[^a-zA-Z0-9_-]+`)
	clean := strings.Trim(re.ReplaceAllString(strings.ToLower(strings.TrimSpace(name)), "-"), "-")
	if clean == "" {
		return "mcp-server"
	}
	return clean
}

// [mcpReposBaseDir] Tác dụng: Xử lý nghiệp vụ máy chủ giao thức MCP repos base dir | Gọi tới: os.UserConfigDir, os.MkdirAll.
func mcpReposBaseDir() string {
	root, err := os.UserConfigDir()
	if err != nil || root == "" {
		return ""
	}
	dir := filepath.Join(root, "TTGIDE", "mcp-repos")
	_ = os.MkdirAll(dir, 0755)
	return dir
}

// [buildGitHubMCPServer] Tác dụng: Xây dựng cấu trúc dữ liệu quản lý phiên bản Git hub máy chủ giao thức MCP server | Gọi tới: parseGitHubOwnerRepo, mcpReposBaseDir, sanitizeMCPFolderName, os.Stat, exec.CommandContext, capabilities.HideWindow, cmd.Run, os.RemoveAll, cmd.CombinedOutput, os.ReadFile, json.Unmarshal, installCmd.Run, buildCmd.Run, venvCmd.Run, pipReq.Run, pipEdit.Run, usesFastMCP, pipMCP.Run, parsePyprojectScript.
func buildGitHubMCPServer(ctx context.Context, name, rawURL string) (string, []string, string, error) {
	owner, repo := parseGitHubOwnerRepo(rawURL)
	if owner == "" || repo == "" {
		return "", nil, "", fmt.Errorf("URL GitHub không hợp lệ: %s", rawURL)
	}
	cloneURL := fmt.Sprintf("https://github.com/%s/%s.git", owner, repo)
	baseDir := mcpReposBaseDir()
	if baseDir == "" {
		return "", nil, "", fmt.Errorf("không tìm thấy thư mục cấu hình TTGIDE")
	}
	repoDir := filepath.Join(baseDir, sanitizeMCPFolderName(name))
	if _, err := os.Stat(filepath.Join(repoDir, ".git")); err == nil {
		cmd := exec.CommandContext(ctx, "git", "-C", repoDir, "pull", "--ff-only")
		capabilities.HideWindow(cmd)
		_ = cmd.Run()
	} else {
		_ = os.RemoveAll(repoDir)
		cmd := exec.CommandContext(ctx, "git", "clone", "--depth", "1", cloneURL, repoDir)
		capabilities.HideWindow(cmd)
		if out, err := cmd.CombinedOutput(); err != nil {
			return "", nil, "", fmt.Errorf("git clone thất bại: %v (%s)", err, strings.TrimSpace(string(out)))
		}
	}

	// 1. Kiểm tra dự án Node.js / TypeScript (package.json)
	pkgJSONPath := filepath.Join(repoDir, "package.json")
	if data, err := os.ReadFile(pkgJSONPath); err == nil {
		var pkg struct {
			Main    string            `json:"main"`
			Bin     any               `json:"bin"`
			Scripts map[string]string `json:"scripts"`
		}
		_ = json.Unmarshal(data, &pkg)
		installCmd := exec.CommandContext(ctx, "npm", "install", "--no-audit", "--no-fund")
		installCmd.Dir = repoDir
		capabilities.HideWindow(installCmd)
		_ = installCmd.Run()
		if _, hasBuild := pkg.Scripts["build"]; hasBuild {
			buildCmd := exec.CommandContext(ctx, "npm", "run", "build")
			buildCmd.Dir = repoDir
			capabilities.HideWindow(buildCmd)
			_ = buildCmd.Run()
		}
		var entryRel string
		switch b := pkg.Bin.(type) {
		case string:
			entryRel = b
		case map[string]any:
			for _, v := range b {
				if s, ok := v.(string); ok && s != "" {
					entryRel = s
					break
				}
			}
		}
		candidates := []string{entryRel, pkg.Main, "dist/index.js", "build/index.js", "src/index.js", "index.js"}
		for _, cand := range candidates {
			if cand == "" {
				continue
			}
			full := filepath.Join(repoDir, filepath.FromSlash(cand))
			if _, err := os.Stat(full); err == nil {
				return "node", []string{full}, repoDir, nil
			}
		}
	}

	// 2. Kiểm tra dự án Python (pyproject.toml / setup.py / requirements.txt)
	pyprojectPath := filepath.Join(repoDir, "pyproject.toml")
	reqTxtPath := filepath.Join(repoDir, "requirements.txt")
	_, hasPyproject := os.Stat(pyprojectPath)
	_, hasReqTxt := os.Stat(reqTxtPath)
	if hasPyproject == nil || hasReqTxt == nil {
		venvDir := filepath.Join(repoDir, ".venv")
		venvCmd := exec.CommandContext(ctx, "python", "-m", "venv", venvDir)
		venvCmd.Dir = repoDir
		capabilities.HideWindow(venvCmd)
		_ = venvCmd.Run()

		pyExe := filepath.Join(venvDir, "bin", "python")
		scriptsDir := filepath.Join(venvDir, "bin")
		if runtime.GOOS == "windows" {
			pyExe = filepath.Join(venvDir, "Scripts", "python.exe")
			scriptsDir = filepath.Join(venvDir, "Scripts")
		}
		if _, err := os.Stat(pyExe); err != nil {
			pyExe = "python"
		}

		if hasReqTxt == nil {
			pipReq := exec.CommandContext(ctx, pyExe, "-m", "pip", "install", "-q", "-r", reqTxtPath)
			pipReq.Dir = repoDir
			capabilities.HideWindow(pipReq)
			_ = pipReq.Run()
		}
		if hasPyproject == nil {
			pipEdit := exec.CommandContext(ctx, pyExe, "-m", "pip", "install", "-q", "-e", ".")
			pipEdit.Dir = repoDir
			capabilities.HideWindow(pipEdit)
			_ = pipEdit.Run()
		}
		// Tương thích với các repo dùng FastMCP từ mcp 1.x
		if usesFastMCP(repoDir) {
			pipMCP := exec.CommandContext(ctx, pyExe, "-m", "pip", "install", "-q", "mcp>=1.2.0,<2.0.0")
			pipMCP.Dir = repoDir
			capabilities.HideWindow(pipMCP)
			_ = pipMCP.Run()
		}

		if hasPyproject == nil {
			if scriptName, modName := parsePyprojectScript(pyprojectPath); scriptName != "" {
				exeCandidate := filepath.Join(scriptsDir, scriptName)
				if runtime.GOOS == "windows" {
					exeCandidate += ".exe"
				}
				if _, err := os.Stat(exeCandidate); err == nil {
					return exeCandidate, []string{}, repoDir, nil
				}
				if modName != "" {
					return pyExe, []string{"-m", modName}, repoDir, nil
				}
			}
		}

		for _, cand := range []string{"server.py", "main.py", "src/" + strings.ReplaceAll(name, "-", "_") + "/server.py"} {
			full := filepath.Join(repoDir, filepath.FromSlash(cand))
			if _, err := os.Stat(full); err == nil {
				return pyExe, []string{full}, repoDir, nil
			}
		}
	}

	return "", nil, repoDir, fmt.Errorf("không tìm thấy entry point chuẩn (package.json hoặc pyproject.toml/server.py) trong %s", repoDir)
}

// [usesFastMCP] Tác dụng: Xử lý nghiệp vụ uses fast máy chủ giao thức MCP | Gọi tới: filepath.WalkDir, d.IsDir, d.Name, os.ReadFile.
func usesFastMCP(repoDir string) bool {
	found := false
	_ = filepath.WalkDir(repoDir, func(path string, d os.DirEntry, err error) error {
		if err != nil || found {
			return nil
		}
		if d.IsDir() {
			if d.Name() == ".git" || d.Name() == ".venv" || d.Name() == "node_modules" {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(strings.ToLower(d.Name()), ".py") {
			if data, err := os.ReadFile(path); err == nil && strings.Contains(string(data), "mcp.server.fastmcp") {
				found = true
			}
		}
		return nil
	})
	return found
}

// [parsePyprojectScript] Tác dụng: Phân tích cú pháp (parse) dữ liệu pyproject script | Gọi tới: os.ReadFile, regexp.MustCompile, reLine.FindStringSubmatch.
func parsePyprojectScript(pyprojectPath string) (string, string) {
	data, err := os.ReadFile(pyprojectPath)
	if err != nil {
		return "", ""
	}
	lines := strings.Split(string(data), "\n")
	inScripts := false
	reLine := regexp.MustCompile(`^\s*([a-zA-Z0-9_-]+)\s*=\s*"([^"]+)"`)
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "[") {
			inScripts = trimmed == "[project.scripts]" || trimmed == "[tool.poetry.scripts]"
			continue
		}
		if inScripts {
			if m := reLine.FindStringSubmatch(trimmed); len(m) == 3 {
				scriptName := m[1]
				target := m[2]
				modName := strings.Split(target, ":")[0]
				return scriptName, modName
			}
		}
	}
	return "", ""
}

// [parseMCPInstallArgs] Tác dụng: Phân tích cú pháp (parse) dữ liệu máy chủ giao thức MCP install args | Gọi tới: json.Unmarshal.
func parseMCPInstallArgs(raw any) []string {
	switch v := raw.(type) {
	case []string:
		return v
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				out = append(out, strings.TrimSpace(s))
			}
		}
		return out
	case string:
		v = strings.TrimSpace(v)
		if v == "" {
			return nil
		}
		var arr []string
		if json.Unmarshal([]byte(v), &arr) == nil {
			return arr
		}
		return strings.Fields(v)
	default:
		return nil
	}
}

// [parseMCPInstallEnv] Tác dụng: Phân tích cú pháp (parse) dữ liệu máy chủ giao thức MCP install env | Gọi tới: json.Unmarshal.
func parseMCPInstallEnv(raw any) map[string]string {
	out := make(map[string]string)
	switch v := raw.(type) {
	case map[string]string:
		for k, val := range v {
			out[k] = val
		}
	case map[string]any:
		for k, val := range v {
			out[k] = fmt.Sprintf("%v", val)
		}
	case string:
		_ = json.Unmarshal([]byte(v), &out)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
