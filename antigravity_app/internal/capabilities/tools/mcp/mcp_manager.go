// TỆP: internal/capabilities/tools/mcp/mcp_manager.go
// MỤC ĐÍCH: Quản lý vòng đời máy chủ MCP, tự động phục hồi kết nối, bộ nhớ đệm schema và danh mục MCP.

package mcp

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"ttgide/internal/capabilities"
	"ttgide/internal/logger"
	"unicode"
)

// --- mcp_manager.go ---
// MCPServerConfig định nghĩa cấu hình của một máy chủ Model Context Protocol (MCP)
// [MCPServerConfig] Cấu trúc dữ liệu (struct) biểu diễn máy chủ giao thức MCP server cấu hình hệ thống (internal/capabilities/tools/mcp/mcp_manager.go).
type MCPServerConfig struct {
	Status    string            `json:"status,omitempty"`
	ToolCount int               `json:"toolCount,omitempty"`
	Name      string            `json:"name"`
	Transport string            `json:"transport,omitempty"`
	URL       string            `json:"url,omitempty"`
	Headers   map[string]string `json:"headers,omitempty"`
	OAuth     *MCPOAuthConfig   `json:"oauth,omitempty"`
	Command   string            `json:"command"`
	Args      []string          `json:"args"`
	Env       map[string]string `json:"env"`
}

// [mcpConnectFailure] Cấu trúc dữ liệu (struct) biểu diễn máy chủ giao thức MCP connect failure (internal/capabilities/tools/mcp/mcp_manager.go).
type mcpConnectFailure struct {
	attempts int
	retryAt  time.Time
	lastErr  string
}

// [mcpConnectCall] Cấu trúc dữ liệu (struct) biểu diễn máy chủ giao thức MCP connect call (internal/capabilities/tools/mcp/mcp_manager.go).
type mcpConnectCall struct {
	ownerCanceled bool // published before done closes
	done          chan struct{}
	cancel        context.CancelFunc
	client        *Client
	err           error
}

// MCPReadbackResult is returned by an independent host readback verifier for external MCP mutations.
type MCPReadbackResult struct {
	NoEffectVerified bool // Explicit independent proof that this operation made no change.
	Committed        bool
	RemoteState      string // completed | accepted | pending | failed | unknown
	OperationID      string
	Server           string
	Tool             string
	Payload          string
	IdentityMismatch bool
}

// MCPReadbackVerifier independently queries remote state to verify whether an external MCP
// mutation committed. Never derived from model arguments or the original RPC response digest.
type MCPReadbackVerifier func(ctx context.Context, serverName, toolName, operationID, readbackURI string) (MCPReadbackResult, error)

// Manager quản lý danh sách và vòng đời của các MCP server theo từng workspace
// [Manager] Cấu trúc dữ liệu (struct) biểu diễn manager (internal/capabilities/tools/mcp/mcp_manager.go).
type Manager struct {
	workspaceRoot     string
	configFile        string
	servers           map[string]MCPServerConfig
	clients           map[string]*Client
	connecting        map[string]*mcpConnectCall
	connectErrors     map[string]mcpConnectFailure
	toolsChanged      map[string]func()
	serverRemoved     map[string]func()
	toolReadOnlyCache map[string]map[string]bool
	readbackVerifiers map[string]MCPReadbackVerifier
	catalogs          []*discoveredMCPToolCatalog
	browserOpener     func(string) error
	mu                sync.RWMutex
	closeMu           sync.Mutex
	closing           bool

	superviseMu   sync.Mutex
	superviseStop chan struct{}
	superviseDone chan struct{}
	supervision   map[string]mcpSupervisorState
}

var (
	managers   = make(map[string]*Manager)
	managersMu sync.Mutex
)

// GetManager lấy hoặc khởi tạo instance Manager cho workspaceRoot
// [GetManager] Tác dụng: Lấy thông tin / trạng thái của manager | Gọi tới: os.MkdirAll, mgr.load.
func GetManager(workspaceRoot string) *Manager {
	managersMu.Lock()
	defer managersMu.Unlock()

	if mgr, exists := managers[workspaceRoot]; exists {
		return mgr
	}

	cfgDir := filepath.Join(workspaceRoot, ".ttgide")
	_ = os.MkdirAll(cfgDir, 0755)
	cfgFile := filepath.Join(cfgDir, "mcp_servers.json")

	mgr := &Manager{
		workspaceRoot:     workspaceRoot,
		configFile:        cfgFile,
		servers:           make(map[string]MCPServerConfig),
		clients:           make(map[string]*Client),
		connecting:        make(map[string]*mcpConnectCall),
		connectErrors:     make(map[string]mcpConnectFailure),
		toolsChanged:      make(map[string]func()),
		serverRemoved:     make(map[string]func()),
		toolReadOnlyCache: make(map[string]map[string]bool),
		readbackVerifiers: make(map[string]MCPReadbackVerifier),
	}
	mgr.load()
	managers[workspaceRoot] = mgr
	return mgr
}

// SetReadbackVerifier registers a host-side independent readback verifier for a configured MCP server.
func (m *Manager) SetReadbackVerifier(serverName string, verifier MCPReadbackVerifier) {
	if m == nil {
		return
	}
	key := strings.ToLower(strings.TrimSpace(serverName))
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.readbackVerifiers == nil {
		m.readbackVerifiers = make(map[string]MCPReadbackVerifier)
	}
	if verifier == nil {
		delete(m.readbackVerifiers, key)
		return
	}
	m.readbackVerifiers[key] = verifier
}

func (m *Manager) getReadbackVerifier(serverName string) MCPReadbackVerifier {
	if m == nil {
		return nil
	}
	key := strings.ToLower(strings.TrimSpace(serverName))
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.readbackVerifiers == nil {
		return nil
	}
	return m.readbackVerifiers[key]
}

// isToolReadOnly consults host-cached server tools/list annotations (never model arguments).
func (m *Manager) isToolReadOnly(ctx context.Context, client *Client, serverName, toolName string) bool {
	if m == nil || client == nil {
		return false
	}
	srvKey := strings.ToLower(strings.TrimSpace(serverName))
	m.mu.RLock()
	if cached, ok := m.toolReadOnlyCache[srvKey]; ok {
		ro, exists := cached[toolName]
		m.mu.RUnlock()
		if exists {
			return ro
		}
	} else {
		m.mu.RUnlock()
	}

	tools, err := client.ListTools(ctx)
	if err != nil {
		return false
	}
	roMap := make(map[string]bool, len(tools))
	for _, t := range tools {
		isRO := t.Annotations != nil && t.Annotations.ReadOnlyHint != nil && *t.Annotations.ReadOnlyHint
		roMap[t.Name] = isRO
	}
	m.mu.Lock()
	if m.toolReadOnlyCache == nil {
		m.toolReadOnlyCache = make(map[string]map[string]bool)
	}
	m.toolReadOnlyCache[srvKey] = roMap
	m.mu.Unlock()
	return roMap[toolName]
}

// verifyExternalReadback independently verifies remote state via a host-registered verifier
// or an explicit MCP resources/read call. Checks operation/server/tool identity strictly.
func verifyExternalReadback(
	ctx context.Context,
	mgr *Manager,
	client *Client,
	serverName, toolName, opID, readbackURI string,
) (MCPReadbackResult, error) {
	checkIdentity := func(res *MCPReadbackResult) {
		if res.OperationID != "" && opID != "" && res.OperationID != opID {
			res.IdentityMismatch = true
		}
		if res.Server != "" && !strings.EqualFold(res.Server, serverName) {
			res.IdentityMismatch = true
		}
		if res.Tool != "" && res.Tool != toolName {
			res.IdentityMismatch = true
		}
	}
	if verifier := mgr.getReadbackVerifier(serverName); verifier != nil {
		res, err := verifier(ctx, serverName, toolName, opID, readbackURI)
		if err != nil {
			return MCPReadbackResult{RemoteState: capabilities.ExternalRemoteUnknown}, err
		}
		checkIdentity(&res)
		return res, nil
	}
	if strings.TrimSpace(readbackURI) != "" && client != nil {
		raw, err := client.ReadResource(ctx, readbackURI)
		if err != nil {
			return MCPReadbackResult{RemoteState: capabilities.ExternalRemoteUnknown}, err
		}
		res := MCPReadbackResult{
			RemoteState: capabilities.ExternalRemoteUnknown,
			Payload:     raw,
		}
		var obj map[string]any
		if json.Unmarshal([]byte(strings.TrimSpace(raw)), &obj) == nil && obj != nil {
			if s, ok := obj["operation_id"].(string); ok {
				res.OperationID = strings.TrimSpace(s)
			} else if s, ok := obj["operationId"].(string); ok {
				res.OperationID = strings.TrimSpace(s)
			}
			if s, ok := obj["server"].(string); ok {
				res.Server = strings.TrimSpace(s)
			} else if s, ok := obj["server_name"].(string); ok {
				res.Server = strings.TrimSpace(s)
			}
			if s, ok := obj["tool"].(string); ok {
				res.Tool = strings.TrimSpace(s)
			} else if s, ok := obj["tool_name"].(string); ok {
				res.Tool = strings.TrimSpace(s)
			}
			if status, ok := obj["status"].(string); ok {
				switch strings.ToLower(strings.TrimSpace(status)) {
				case "committed", "completed":
					res.Committed = true
					res.RemoteState = capabilities.ExternalRemoteCompleted
				case "accepted", "queued":
					res.RemoteState = capabilities.ExternalRemoteAccepted
				case "pending", "in_progress", "running":
					res.RemoteState = capabilities.ExternalRemotePending
				case "failed", "error":
					res.RemoteState = capabilities.ExternalRemoteFailed
				}
			}
			if c, ok := obj["committed"].(bool); ok {
				res.Committed = c
				if c && res.RemoteState == capabilities.ExternalRemoteUnknown {
					res.RemoteState = capabilities.ExternalRemoteCompleted
				}
			}
		}
		checkIdentity(&res)
		return res, nil
	}
	return MCPReadbackResult{RemoteState: capabilities.ExternalRemoteUnknown}, nil
}

// executeAndRecordMCPCall dispatches an MCP tools/call and emits truthful, structured
// ExternalCallEvidence distinguishing transport ack, protocol status, remote async/pending
// state, identity mismatches, read-only queries, and independent readback-verified commits.
func executeAndRecordMCPCall(
	ctx context.Context,
	mgr *Manager,
	client *Client,
	workspaceRoot, sName, tName string,
	toolArgs map[string]any,
) (string, error) {
	opID := ""
	if meta, ok := capabilities.OperationMetaFromContext(ctx); ok {
		opID = strings.TrimSpace(meta.OperationID)
	}
	reqBytes, _ := json.Marshal(map[string]any{
		"server":       sName,
		"tool":         tName,
		"operation_id": opID,
		"arguments":    toolArgs,
	})
	reqSum := sha256.Sum256(reqBytes)
	reqDigest := hex.EncodeToString(reqSum[:])

	readOnlyTool := false
	localObservation := false
	if client.isBuiltinAgentDesktop() && tName == "agent_desktop_command" {
		command, _ := toolArgs["command"].(string)
		// Screenshots are captured into memory and written only to host-chosen
		// storage. The existing MCP permission check still applies.
		localObservation = capabilities.IsAgentDesktopInventory(toolArgs) || strings.TrimSpace(command) == "screenshot"
		readOnlyTool = localObservation
	} else {
		readOnlyTool = mgr.isToolReadOnly(ctx, client, sName, tName)
	}

	details, err := client.CallToolDetailed(ctx, tName, toolArgs)
	respSum := sha256.Sum256([]byte(details.ResultText))
	respDigest := ""
	if details.ResultText != "" || details.RawResultJSON != "" {
		respDigest = hex.EncodeToString(respSum[:])
	}

	ev := capabilities.ExternalCallEvidence{
		Protocol:       "mcp-jsonrpc-2.0",
		Server:         sName,
		Operation:      tName,
		OperationID:    opID,
		RequestDigest:  reqDigest,
		ResponseDigest: respDigest,
		TransportAck:   details.TransportAck,
		ProtocolStatus: details.ProtocolStatus,
		RemoteState:    details.RemoteState,
		EffectState:    capabilities.ExternalEffectUnknown,
		ReadOnlyTool:   readOnlyTool,
	}
	if localObservation {
		ev.Protocol = capabilities.AgentDesktopLocalProtocol
	}

	// Check response identity claims against dispatched (opID, sName, tName).
	if (details.ClaimedOperationID != "" && opID != "" && details.ClaimedOperationID != opID) ||
		(details.ClaimedServer != "" && !strings.EqualFold(details.ClaimedServer, sName)) ||
		(details.ClaimedTool != "" && details.ClaimedTool != tName) {
		ev.IdentityMismatch = true
		ev.EffectState = capabilities.ExternalEffectUnknown
		capabilities.RecordToolEvidence(ctx, capabilities.ToolEvidence{
			WorkspaceRoot: workspaceRoot,
			ExternalCall:  &ev,
		})
		return "", fmt.Errorf("MCP_IDENTITY_MISMATCH: response identity (op=%q server=%q tool=%q) does not match dispatched (op=%q server=%q tool=%q)",
			details.ClaimedOperationID, details.ClaimedServer, details.ClaimedTool, opID, sName, tName)
	}

	if err != nil {
		if localObservation {
			ev.ProtocolStatus = capabilities.ExternalProtocolError
			ev.RemoteState = capabilities.ExternalRemoteFailed
			ev.EffectState = capabilities.ExternalEffectReadOnly
		} else if details.TransportAck && (details.IsToolError || details.ProtocolStatus == capabilities.ExternalProtocolError) {
			ev.ProtocolStatus = capabilities.ExternalProtocolError
			ev.RemoteState = capabilities.ExternalRemoteFailed
			ev.EffectState = capabilities.ExternalEffectFailed
		} else {
			// Transport timeout / cancel / dropped connection after dispatch -> UNKNOWN outcome!
			ev.TransportAck = false
			ev.ProtocolStatus = capabilities.ExternalProtocolUnknown
			ev.RemoteState = capabilities.ExternalRemoteUnknown
			ev.EffectState = capabilities.ExternalEffectUnknown
		}
		capabilities.RecordToolEvidence(ctx, capabilities.ToolEvidence{
			WorkspaceRoot: workspaceRoot,
			ExternalCall:  &ev,
		})
		return "", fmt.Errorf("failed to execute MCP tool '%s/%s': %w", sName, tName, err)
	}

	// Transport + protocol succeeded; classify remote & effect state honestly!
	switch details.RemoteState {
	case capabilities.ExternalRemoteAccepted, capabilities.ExternalRemotePending:
		ev.EffectState = capabilities.ExternalEffectAcceptedPending
		ev.ReadbackVerified = false
	case capabilities.ExternalRemoteFailed:
		ev.EffectState = capabilities.ExternalEffectFailed
		ev.ReadbackVerified = false
	case capabilities.ExternalRemoteUnknown:
		ev.EffectState = capabilities.ExternalEffectUnknown
		ev.ReadbackVerified = false
	default:
		if details.focusReadback != "" {
			ev.ReadbackDigest = details.focusReadback
			ev.ReadbackVerified = true
			ev.EffectState = capabilities.ExternalEffectVerifiedCommitted
		} else if readOnlyTool {
			ev.EffectState = capabilities.ExternalEffectReadOnly
			ev.ReadbackVerified = false
		} else {
			// Mutating MCP call: RPC response digest alone NEVER proves commit!
			// Require independent host readback verification.
			ev.EffectState = capabilities.ExternalEffectUnverified
			ev.ReadbackVerified = false
			if mgr.getReadbackVerifier(sName) != nil || strings.TrimSpace(details.ReadbackURI) != "" {
				rb, rbErr := verifyExternalReadback(ctx, mgr, client, sName, tName, opID, details.ReadbackURI)
				if rbErr == nil {
					if rb.IdentityMismatch {
						ev.IdentityMismatch = true
						ev.EffectState = capabilities.ExternalEffectUnknown
						capabilities.RecordToolEvidence(ctx, capabilities.ToolEvidence{
							WorkspaceRoot: workspaceRoot,
							ExternalCall:  &ev,
						})
						return "", fmt.Errorf("MCP_READBACK_IDENTITY_MISMATCH: independent readback identity does not match dispatched (op=%q server=%q tool=%q)", opID, sName, tName)
					}
					if rb.Committed && rb.RemoteState == capabilities.ExternalRemoteCompleted {
						rbSum := sha256.Sum256([]byte(rb.Payload))
						ev.ReadbackVerified = true
						ev.ReadbackDigest = hex.EncodeToString(rbSum[:])
						ev.EffectState = capabilities.ExternalEffectVerifiedCommitted
					} else if rb.RemoteState == capabilities.ExternalRemoteAccepted || rb.RemoteState == capabilities.ExternalRemotePending {
						ev.RemoteState = rb.RemoteState
						ev.EffectState = capabilities.ExternalEffectAcceptedPending
					} else if rb.RemoteState == capabilities.ExternalRemoteFailed {
						ev.RemoteState = capabilities.ExternalRemoteFailed
						ev.EffectState = capabilities.ExternalEffectFailed
					}
				}
			}
		}
	}

	evidence := capabilities.ToolEvidence{
		WorkspaceRoot: workspaceRoot,
		ExternalCall:  &ev,
	}
	if len(details.captureFiles) == 1 {
		evidence.Files = details.captureFiles
		evidence.Boundary = &capabilities.ExecutionBoundaryEvidence{Kind: capabilities.AgentDesktopCaptureBoundary, Enforced: true}
	}
	capabilities.RecordToolEvidence(ctx, evidence)
	return details.ResultText, nil
}

// [globalMCPServersPath] Tác dụng: Xử lý nghiệp vụ global máy chủ giao thức MCP servers đường dẫn tệp | Gọi tới: os.UserConfigDir.
func globalMCPServersPath() string {
	root, err := os.UserConfigDir()
	if err != nil || root == "" {
		return ""
	}
	return filepath.Join(root, "TTGIDE", "mcp_servers.json")
}

// [Manager.load] Tác dụng: Nạp dữ liệu load | Gọi tới: os.ReadFile, json.Unmarshal, isBrokenAgentDesktopConfig, loadFile, globalMCPServersPath, ConnectorCatalog, HasSavedOAuthToken, m.saveLocked.
func (m *Manager) load() {
	m.mu.Lock()
	defer m.mu.Unlock()

	migrated := false
	loadFile := func(path string) bool {
		if path == "" {
			return false
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return false
		}
		var list []MCPServerConfig
		if err := json.Unmarshal(data, &list); err != nil {
			return false
		}
		for _, s := range list {
			if strings.TrimSpace(s.Name) == "" {
				continue
			}
			if isBrokenAgentDesktopConfig(s) {
				s = MCPServerConfig{
					Name:      s.Name,
					Transport: "stdio",
					Command:   "agent-desktop",
					Args:      []string{"mcp"},
					Env:       map[string]string{},
				}
				migrated = true
			}
			m.servers[s.Name] = s
		}
		return true
	}

	_ = loadFile(globalMCPServersPath())
	_ = loadFile(m.configFile)

	for _, entry := range ConnectorCatalog() {
		if entry.URL == "" || strings.Contains(entry.URL, "${") {
			continue
		}
		already := false
		for existingName := range m.servers {
			if strings.EqualFold(existingName, entry.Name) {
				already = true
				break
			}
		}
		if already {
			continue
		}
		probe := MCPServerConfig{Name: entry.Name, Transport: entry.Transport, URL: entry.URL}
		if HasSavedOAuthToken(probe) {
			if probe.Transport == "" {
				probe.Transport = "streamable-http"
			}
			m.servers[entry.Name] = probe
			migrated = true
		}
	}

	if migrated {
		_ = m.saveLocked()
	}
}

// [isBrokenAgentDesktopConfig] Tác dụng: Kiểm tra điều kiện broken Agent tự hành desktop cấu hình hệ thống | Tệp: internal/capabilities/tools/mcp/mcp_manager.go.
func isBrokenAgentDesktopConfig(s MCPServerConfig) bool {
	name := strings.ToLower(strings.TrimSpace(s.Name))
	if name != "agent-desktop" && name != "agent_desktop" {
		return false
	}
	if strings.Contains(strings.ToLower(s.URL), "github.com/vercel-labs/agent-desktop") {
		return true
	}
	if (s.Transport == "streamable-http" || s.Transport == "http" || s.Transport == "sse") && s.Command == "" {
		return true
	}
	return false
}

// ResetCooldown xóa trạng thái cooldown lỗi kết nối để người dùng bấm kiểm tra lại ngay lập tức
// [Manager.ResetCooldown] Tác dụng: Đặt lại trạng thái thời gian nghỉ hạn mức (Cooldown) | Gọi tới: isBrokenAgentDesktopConfig, m.saveLocked.
func (m *Manager) ResetCooldown(name string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.connectErrors, name)
	for serverName := range m.servers {
		if strings.EqualFold(serverName, name) {
			delete(m.connectErrors, serverName)
			if s, ok := m.servers[serverName]; ok && isBrokenAgentDesktopConfig(s) {
				m.servers[serverName] = MCPServerConfig{
					Name:      s.Name,
					Transport: "stdio",
					Command:   "agent-desktop",
					Args:      []string{"mcp"},
					Env:       map[string]string{},
				}
				_ = m.saveLocked()
			}
		}
	}
}

// [Manager.saveLocked] Tác dụng: Lưu trữ dữ liệu locked | Gọi tới: json.MarshalIndent, globalMCPServersPath, os.MkdirAll, filepath.Dir, os.WriteFile.
func (m *Manager) saveLocked() error {
	var list []MCPServerConfig
	for _, s := range m.servers {
		list = append(list, s)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })

	data, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	if globalPath := globalMCPServersPath(); globalPath != "" {
		_ = os.MkdirAll(filepath.Dir(globalPath), 0755)
		_ = os.WriteFile(globalPath, data, 0644)
	}
	return os.WriteFile(m.configFile, data, 0644)
}

// MCPServerRuntimeInfo reports live in-memory connection health for an MCP server
// without triggering any network or subprocess probe.
type MCPServerRuntimeInfo struct {
	Name       string `json:"name"`
	Configured bool   `json:"configured"`
	Connected  bool   `json:"connected"`
	Connecting bool   `json:"connecting"`
	HasError   bool   `json:"hasError"`
	LastError  string `json:"lastError,omitempty"`
	ToolCount  int    `json:"toolCount"`
}

// InspectRuntimeStates returns honest in-memory MCP server states (never equating
// cached tool definitions or OAuth tokens with a live healthy client connection).
func (m *Manager) InspectRuntimeStates() []MCPServerRuntimeInfo {
	if m == nil {
		return nil
	}
	m.mu.RLock()
	catalogs := append([]*discoveredMCPToolCatalog(nil), m.catalogs...)
	out := make([]MCPServerRuntimeInfo, 0, len(m.servers))
	for name, s := range m.servers {
		info := MCPServerRuntimeInfo{
			Name:       name,
			Configured: strings.TrimSpace(s.Command) != "",
			Connecting: m.connecting[name] != nil,
		}
		if client := m.clients[name]; client != nil {
			if client.Healthy() {
				info.Connected = true
			} else {
				info.HasError = true
				info.LastError = "client transport unhealthy/closed"
			}
		} else if failure, ok := m.connectErrors[name]; ok && failure.lastErr != "" {
			info.HasError = true
			info.LastError = failure.lastErr
		}
		out = append(out, info)
	}
	m.mu.RUnlock()

	for i := range out {
		for _, cat := range catalogs {
			if cat == nil {
				continue
			}
			cat.mu.Lock()
			n := len(cat.namesByServer[out[i].Name])
			if n == 0 {
				if entry, ok := cat.cache.Servers[out[i].Name]; ok {
					n = len(entry.Tools)
				}
			}
			cat.mu.Unlock()
			if n > out[i].ToolCount {
				out[i].ToolCount = n
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// ListServers trả về danh sách các MCP Server đã cấu hình
// [Manager.ListServers] Tác dụng: Liệt kê danh sách servers | Gọi tới: client.Healthy.
func (m *Manager) ListServers() []MCPServerConfig {
	m.mu.RLock()
	catalogs := append([]*discoveredMCPToolCatalog(nil), m.catalogs...)
	var res []MCPServerConfig
	for name, s := range m.servers {
		s.Status = "configured"
		if m.connecting[name] != nil {
			s.Status = "connecting"
		} else if client := m.clients[name]; client != nil {
			if client.Healthy() {
				s.Status = "connected"
			} else {
				s.Status = "disconnected"
			}
		} else if failure, ok := m.connectErrors[name]; ok && failure.lastErr != "" {
			s.Status = "error"
		}
		res = append(res, s)
	}
	m.mu.RUnlock()

	for i := range res {
		for _, cat := range catalogs {
			if cat == nil {
				continue
			}
			cat.mu.Lock()
			n := len(cat.namesByServer[res[i].Name])
			if n == 0 {
				if entry, ok := cat.cache.Servers[res[i].Name]; ok {
					n = len(entry.Tools)
				}
			}
			cat.mu.Unlock()
			if n > res[i].ToolCount {
				res[i].ToolCount = n
			}
		}
	}
	sort.Slice(res, func(i, j int) bool { return res[i].Name < res[j].Name })
	return res
}

// [Manager.cancelConnectingLocked] Tác dụng: Hủy bỏ tác vụ đang chạy connecting locked | Gọi tới: call.cancel.
func (m *Manager) cancelConnectingLocked(name string) {
	if call := m.connecting[name]; call != nil {
		call.cancel()
	}
}

// SaveServer lưu hoặc cập nhật cấu hình của một MCP Server
// [Manager.SaveServer] Tác dụng: Lưu trữ dữ liệu server | Gọi tới: m.cancelConnectingLocked, oldClient.Close, m.saveLocked.
func (m *Manager) SaveServer(name, command string, args []string, env map[string]string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if name == "" {
		return fmt.Errorf("MCP server name cannot be empty")
	}

	m.cancelConnectingLocked(name)
	m.servers[name] = MCPServerConfig{
		Name:    name,
		Command: command,
		Args:    args,
		Env:     env,
	}
	delete(m.connectErrors, name)

	// Nếu đã có client cũ đang chạy, đóng để lần gọi tiếp theo nạp cấu hình mới
	if oldClient, ok := m.clients[name]; ok {
		_ = oldClient.Close()
		delete(m.clients, name)
	}

	return m.saveLocked()
}

// SaveHTTPServer stores a Streamable HTTP MCP endpoint and its explicit headers.
// [Manager.SaveHTTPServer] Tác dụng: Lưu trữ dữ liệu http server | Gọi tới: m.SaveRemoteServer.
func (m *Manager) SaveHTTPServer(name, endpoint string, headers map[string]string) error {
	return m.SaveRemoteServer(name, "streamable-http", endpoint, headers, nil)
}

// SaveRemoteServer stores an HTTP-based MCP endpoint and optional OAuth client settings.
// [Manager.SaveRemoteServer] Tác dụng: Lưu trữ dữ liệu remote server | Gọi tới: validateMCPHTTPURL, validateOAuthRedirectURI, m.cancelConnectingLocked, oldClient.Close, m.saveLocked.
func (m *Manager) SaveRemoteServer(name, transport, endpoint string, headers map[string]string, oauth *MCPOAuthConfig) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if strings.TrimSpace(name) == "" {
		return fmt.Errorf("MCP server name cannot be empty")
	}
	if transport != "streamable-http" && transport != "sse" {
		return fmt.Errorf("unsupported MCP remote transport %q", transport)
	}
	if err := validateMCPHTTPURL(endpoint); err != nil {
		return err
	}
	if oauth != nil {
		oauth.ClientID = strings.TrimSpace(oauth.ClientID)
		oauth.RedirectURI = strings.TrimSpace(oauth.RedirectURI)
		if oauth.RedirectURI != "" {
			if _, err := validateOAuthRedirectURI(oauth.RedirectURI); err != nil {
				return err
			}
		}
		if oauth.ClientID == "" && len(oauth.Scopes) == 0 {
			if oauth.RedirectURI == "" {
				oauth = nil
			}
		}
	}
	m.cancelConnectingLocked(name)
	m.servers[name] = MCPServerConfig{Name: name, Transport: transport, URL: strings.TrimSpace(endpoint), Headers: headers, OAuth: oauth}
	delete(m.connectErrors, name)
	if oldClient := m.clients[name]; oldClient != nil {
		_ = oldClient.Close()
		delete(m.clients, name)
	}
	return m.saveLocked()
}

// SaveSSEServer stores a legacy MCP HTTP+SSE endpoint.
// [Manager.SaveSSEServer] Tác dụng: Lưu trữ dữ liệu sse server | Gọi tới: m.SaveRemoteServer.
func (m *Manager) SaveSSEServer(name, endpoint string, headers map[string]string) error {
	return m.SaveRemoteServer(name, "sse", endpoint, headers, nil)
}

// DeleteServer xóa MCP Server theo tên
// [Manager.DeleteServer] Tác dụng: Xóa dữ liệu server | Gọi tới: m.cancelConnectingLocked, oldClient.Close, m.saveLocked, removed, cat.forget.
func (m *Manager) DeleteServer(name string) error {
	m.mu.Lock()
	m.cancelConnectingLocked(name)
	if oldClient, ok := m.clients[name]; ok {
		_ = oldClient.Close()
		delete(m.clients, name)
	}
	delete(m.servers, name)
	delete(m.toolsChanged, name)
	delete(m.connectErrors, name)
	removed := m.serverRemoved[name]
	delete(m.serverRemoved, name)
	catalogs := append([]*discoveredMCPToolCatalog(nil), m.catalogs...)
	err := m.saveLocked()
	m.mu.Unlock()

	// Call outside the lock: the handler unregisters tools through the
	// capability manager and must be free to touch this manager again.
	if removed != nil {
		removed()
	}
	for _, cat := range catalogs {
		cat.forget(name)
	}
	return err
}

// SetServerRemovedHandler registers the callback that drops a server's
// discovered tools when its configuration is deleted.
// [Manager.SetServerRemovedHandler] Tác dụng: Thiết lập cấu hình / giá trị cho server removed handler | Tệp: internal/capabilities/tools/mcp/mcp_manager.go.
func (m *Manager) SetServerRemovedHandler(serverName string, handler func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for name := range m.servers {
		if strings.EqualFold(name, serverName) {
			serverName = name
			break
		}
	}
	if handler == nil {
		delete(m.serverRemoved, serverName)
		return
	}
	m.serverRemoved[serverName] = handler
}

// [Manager.SetToolsChangedHandler] Tác dụng: Thiết lập cấu hình / giá trị cho danh sách công cụ (Tools) changed handler | Gọi tới: client.SetToolsChangedHandler.
func (m *Manager) SetToolsChangedHandler(serverName string, handler func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for name := range m.servers {
		if strings.EqualFold(name, serverName) {
			serverName = name
			break
		}
	}
	if handler == nil {
		delete(m.toolsChanged, serverName)
	} else {
		m.toolsChanged[serverName] = handler
	}
	if client := m.clients[serverName]; client != nil {
		client.SetToolsChangedHandler(handler)
	}
}

// SetBrowserOpener supplies the desktop browser handoff used by MCP OAuth 2.1.
// [Manager.SetBrowserOpener] Tác dụng: Thiết lập cấu hình / giá trị cho trình duyệt tự động opener | Gọi tới: client.SetBrowserOpener.
func (m *Manager) SetBrowserOpener(open func(string) error) {
	m.mu.Lock()
	m.browserOpener = open
	for _, client := range m.clients {
		client.SetBrowserOpener(open)
	}
	m.mu.Unlock()
}

// GetClient lấy hoặc khởi chạy MCP Client kết nối thật tới tiến trình server
// [Manager.GetClient] Tác dụng: Lấy thông tin / trạng thái của client | Gọi tới: ctx.Err, Before, Round, context.WithCancel, NewClient, client.SetToolsChangedHandler, client.Start, cancel, mcpServerFingerprint, startErr.Error, logger.Log, client.SetBrowserOpener, client.Close.
func (m *Manager) GetClient(ctx context.Context, serverName string) (*Client, error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		m.mu.Lock()
		if m.closing {
			m.mu.Unlock()
			return nil, fmt.Errorf("MCP manager is closing")
		}
		cfg, exists := m.servers[serverName]
		if !exists {
			for name, configured := range m.servers {
				if strings.EqualFold(name, serverName) {
					cfg, serverName, exists = configured, name, true
					break
				}
			}
		}
		if !exists {
			var available []string
			for name := range m.servers {
				available = append(available, name)
			}
			m.mu.Unlock()
			return nil, fmt.Errorf("MCP server %q is not configured. Available servers: %v", serverName, available)
		}
		if client := m.clients[serverName]; client != nil {
			m.mu.Unlock()
			return client, nil
		}
		if inFlight := m.connecting[serverName]; inFlight != nil {
			m.mu.Unlock()
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-inFlight.done:
				if err := ctx.Err(); err != nil {
					return nil, err
				}
				// A canceled tab cannot cancel another tab waiting for the same connection.
				// Re-enter single-flight admission only for canceled setup, never replay a tool.
				if inFlight.ownerCanceled {
					continue
				}
				return inFlight.client, inFlight.err
			}
		}
		if failure, ok := m.connectErrors[serverName]; ok && time.Now().Before(failure.retryAt) {
			remaining := time.Until(failure.retryAt).Round(time.Second)
			m.mu.Unlock()
			return nil, fmt.Errorf("MCP server '%s' is in connection cooldown for %s after: %s; update its configuration to retry immediately", serverName, remaining, failure.lastErr)
		}

		startCtx, cancel := context.WithCancel(ctx)
		call := &mcpConnectCall{done: make(chan struct{}), cancel: cancel}
		m.connecting[serverName] = call
		workspaceRoot, browserOpener := m.workspaceRoot, m.browserOpener
		toolsChanged := m.toolsChanged[serverName]
		m.mu.Unlock()

		client := NewClient(cfg, workspaceRoot, browserOpener)
		client.SetToolsChangedHandler(toolsChanged)
		startErr := client.Start(startCtx)
		callerCanceled := ctx.Err() != nil
		cancel()

		m.mu.Lock()
		if m.connecting[serverName] == call {
			delete(m.connecting, serverName)
		}
		current, stillConfigured := m.servers[serverName]
		invalidated := m.closing || !stillConfigured || mcpServerFingerprint(current) != mcpServerFingerprint(cfg)
		if startErr == nil && invalidated {
			if m.closing {
				startErr = fmt.Errorf("MCP manager is closing")
			} else {
				startErr = fmt.Errorf("MCP server configuration changed while it was connecting")
			}
		}
		if startErr != nil {
			call.ownerCanceled = callerCanceled && !invalidated
			if !callerCanceled && !invalidated {
				failure := m.connectErrors[serverName]
				failure.attempts++
				delay := 30 * time.Second
				for i := 1; i < failure.attempts && delay < 10*time.Minute; i++ {
					delay *= 2
				}
				if delay > 10*time.Minute {
					delay = 10 * time.Minute
				}
				failure.retryAt = time.Now().Add(delay)
				failure.lastErr = startErr.Error()
				m.connectErrors[serverName] = failure
				logger.Log("WARN", "MCP", fmt.Sprintf("MCP server '%s' connection failed; retry cooldown is %s (attempt %d): %v", serverName, delay, failure.attempts, startErr))
			}
			call.err = fmt.Errorf("failed to start MCP server %q: %w", serverName, startErr)
		} else {
			delete(m.connectErrors, serverName)
			client.SetToolsChangedHandler(m.toolsChanged[serverName])
			client.SetBrowserOpener(m.browserOpener)
			m.clients[serverName] = client
			call.client = client
		}
		close(call.done)
		resultErr, resultClient := call.err, call.client
		m.mu.Unlock()

		if resultErr != nil {
			_ = client.Close()
			return nil, resultErr
		}
		return resultClient, nil
	}
}

// CloseAll đóng toàn bộ các tiến trình MCP con đang chạy
// [Manager.CloseAll] Tác dụng: Đóng kết nối / giải phóng tài nguyên all | Gọi tới: call.cancel, client.Close.
func (m *Manager) CloseAll() {
	m.closeMu.Lock()
	defer m.closeMu.Unlock()
	m.mu.Lock()
	clients := make([]*Client, 0, len(m.clients))
	for _, client := range m.clients {
		clients = append(clients, client)
	}
	m.clients = make(map[string]*Client)
	m.closing = true
	starts := make([]*mcpConnectCall, 0, len(m.connecting))
	for _, call := range m.connecting {
		starts = append(starts, call)
		call.cancel()
	}
	m.mu.Unlock()
	for _, call := range starts {
		<-call.done
	}
	m.mu.Lock()
	for _, client := range m.clients {
		clients = append(clients, client)
	}
	m.clients = make(map[string]*Client)
	m.closing = false
	m.mu.Unlock()
	for _, client := range clients {
		_ = client.Close()
	}
}

// RegisterMCPTools đăng ký các công cụ giao tiếp Model Context Protocol chuẩn RFC vào capabilities.Manager
// [RegisterMCPTools] Tác dụng: Đăng ký năng lực / công cụ máy chủ giao thức MCP danh sách công cụ (Tools) | Gọi tới: GetManager, newDiscoveredMCPToolCatalog, cm.Register, canonicalMCPServerName, cm.IsToolDisabled, json.Unmarshal, logger.Log, mgr.GetClient, client.CallTool, registerManageMCPServerTool.
func RegisterMCPTools(cm *capabilities.Manager, workspaceRoot string) {
	if cm == nil {
		return
	}

	mgr := GetManager(workspaceRoot)
	catalog := newDiscoveredMCPToolCatalog(cm, mgr)

	// 1. call_mcp_tool: Call tool via JSON-RPC 2.0 (tools/call)
	cm.Register(capabilities.Tool{
		Definition: capabilities.ToolDefinition{
			Name:         "call_mcp_tool",
			Description:  "Call a tool from a registered Model Context Protocol (MCP) server via JSON-RPC 2.0 protocol.",
			Category:     "mcp",
			RequiresAuth: true,
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"server_name": map[string]any{"type": "string", "minLength": 1, "description": "Name of configured MCP server (e.g. 'chrome_devtools')"},
					"tool_name":   map[string]any{"type": "string", "minLength": 1, "description": "Name of tool to call on the MCP server"},
					"arguments":   map[string]any{"anyOf": []any{map[string]any{"type": "object"}, map[string]any{"type": "string"}}, "description": "Arguments map or JSON object passed to the tool (optional)"},
				},
				"required": []string{"server_name", "tool_name"},
			},
		},
		Reconciler: func(ctx context.Context, opID string, args map[string]any) (bool, string, error) {
			sName, _ := args["server_name"].(string)
			tName, _ := args["tool_name"].(string)
			if strings.TrimSpace(sName) == "" || strings.TrimSpace(tName) == "" || strings.TrimSpace(opID) == "" {
				return false, "", fmt.Errorf("insufficient identity to reconcile MCP operation")
			}
			sName = canonicalMCPServerName(mgr, sName)
			if mgr.getReadbackVerifier(sName) == nil {
				return false, "", fmt.Errorf("no independent readback verifier configured for MCP server %q (fail-closed: no blind retry)", sName)
			}
			client, _ := mgr.GetClient(ctx, sName)
			rb, err := verifyExternalReadback(ctx, mgr, client, sName, tName, opID, "")
			if err != nil {
				return false, "", err
			}
			if rb.IdentityMismatch {
				return false, "", fmt.Errorf("MCP_READBACK_IDENTITY_MISMATCH during reconciliation for %s/%s (%s)", sName, tName, opID)
			}
			if rb.Committed && rb.RemoteState == capabilities.ExternalRemoteCompleted {
				return true, rb.Payload, nil
			}
			if !rb.Committed && rb.NoEffectVerified && rb.RemoteState == capabilities.ExternalRemoteFailed &&
				rb.OperationID == opID && rb.Tool == tName && strings.EqualFold(rb.Server, sName) {
				return false, "", nil
			}
			if rb.RemoteState == capabilities.ExternalRemoteFailed {
				// Proven failed with no committed external effect -> safe to clear intent as failed/no-effect ONLY if readback explicitly proves not committed.
				return false, "", fmt.Errorf("MCP readback reported remote state %q for %s/%s (%s)", rb.RemoteState, sName, tName, opID)
			}
			return false, "", fmt.Errorf("MCP readback cannot prove completion for %s/%s (%s): state=%q", sName, tName, opID, rb.RemoteState)
		},
		Handler: func(ctx context.Context, args map[string]any) (string, error) {
			sName, _ := args["server_name"].(string)
			tName, _ := args["tool_name"].(string)
			if sName == "" || tName == "" {
				return "", fmt.Errorf("must provide 'server_name' and 'tool_name'")
			}
			sName = canonicalMCPServerName(mgr, sName)
			if cm.IsToolDisabled(dynamicMCPToolName(sName, tName)) {
				return "", fmt.Errorf("MCP tool %s/%s is disabled in IDE settings", sName, tName)
			}

			toolArgs := make(map[string]any)
			if rawArgs, ok := args["arguments"]; ok {
				switch v := rawArgs.(type) {
				case map[string]any:
					toolArgs = v
				case string:
					if err := json.Unmarshal([]byte(v), &toolArgs); err != nil {
						return "", fmt.Errorf("MCP arguments must be valid JSON: %w", err)
					}
					if toolArgs == nil {
						return "", fmt.Errorf("MCP arguments must be a JSON object")
					}
				default:
					return "", fmt.Errorf("MCP arguments must be a JSON object")
				}
			}

			logger.Log("INFO", "MCP", fmt.Sprintf("Thực thi MCP tool '%s' trên server '%s'...", tName, sName))
			client, err := mgr.GetClient(ctx, sName)
			if err != nil {
				return "", err
			}

			result, err := executeAndRecordMCPCall(ctx, mgr, client, workspaceRoot, sName, tName, toolArgs)
			if err != nil {
				return "", err
			}

			logger.Log("INFO", "MCP", fmt.Sprintf("Hoàn thành MCP tool '%s/%s' (kết quả: %d bytes)", sName, tName, len(result)))
			return result, nil
		},
	})

	// 2. list_mcp_tools: Discover tools from MCP server (tools/list)
	cm.Register(capabilities.Tool{
		Definition: capabilities.ToolDefinition{
			Name:        "list_mcp_tools",
			Description: "Discover and list available tools provided by a Model Context Protocol (MCP) server.",
			Category:    "mcp",
			Deferred:    true,
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"server_name": map[string]any{"type": "string", "description": "Name of the MCP server to inspect. Omit to list configured servers and inspect tools if there is just one."},
				},
			},
		},
		Handler: func(ctx context.Context, args map[string]any) (string, error) {
			sName, _ := args["server_name"].(string)
			serverList := ""
			if sName == "" {
				servers := publicMCPServers(mgr)
				b, _ := json.MarshalIndent(servers, "", "  ")
				serverList = fmt.Sprintf("Configured MCP servers:\n%s\n", b)
				if len(servers) != 1 {
					return serverList + "Specify server_name to inspect its tools.", nil
				}
				sName = servers[0]["name"]
			}
			sName = canonicalMCPServerName(mgr, sName)
			catalog.watch(sName)

			client, err := mgr.GetClient(ctx, sName)
			if err != nil {
				if serverList != "" {
					return serverList + "Tool discovery unavailable: " + err.Error(), nil
				}
				return "", err
			}

			list, err := client.ListToolsWithMetadata(ctx)
			if err != nil {
				return "", err
			}
			tools := catalog.replace(sName, list, true)

			b, err := json.MarshalIndent(tools, "", "  ")
			if err != nil {
				return "", err
			}
			return serverList + string(b), nil
		},
	})

	// 3. list_mcp_resources: List resources (resources/list)
	cm.Register(capabilities.Tool{
		Definition: capabilities.ToolDefinition{
			Name:        "list_mcp_resources",
			Description: "List available resources provided by a Model Context Protocol (MCP) server.",
			Category:    "mcp",
			Deferred:    true,
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"server_name": map[string]any{"type": "string", "description": "MCP server name (optional)"},
				},
			},
		},
		Handler: func(ctx context.Context, args map[string]any) (string, error) {
			sName, _ := args["server_name"].(string)
			if sName == "" {
				servers := publicMCPServers(mgr)
				b, _ := json.MarshalIndent(servers, "", "  ")
				return string(b), nil
			}

			client, err := mgr.GetClient(ctx, sName)
			if err != nil {
				return "", err
			}

			resList, err := client.ListResources(ctx)
			if err != nil {
				return "", err
			}

			b, _ := json.MarshalIndent(resList, "", "  ")
			return string(b), nil
		},
	})

	// 4. read_mcp_resource: Read resource (resources/read)
	cm.Register(capabilities.Tool{
		Definition: capabilities.ToolDefinition{
			Name:        "read_mcp_resource",
			Description: "Read content of an MCP resource via URI.",
			Category:    "mcp",
			Deferred:    true,
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"server_name": map[string]any{"type": "string", "description": "Name of the MCP server hosting the resource (optional if URI uses mcp://<server>/...)"},
					"uri":         map[string]any{"type": "string", "minLength": 1, "description": "URI path of the resource"},
				},
				"required": []string{"uri"},
			},
		},
		Handler: func(ctx context.Context, args map[string]any) (string, error) {
			sName, _ := args["server_name"].(string)
			uri, _ := args["uri"].(string)
			if uri == "" {
				return "", fmt.Errorf("missing parameter 'uri'")
			}

			if sName == "" {
				// Infer server name from URI if mcp://serverName/...
				if strings.HasPrefix(uri, "mcp://") {
					parts := strings.Split(strings.TrimPrefix(uri, "mcp://"), "/")
					if len(parts) > 0 {
						sName = parts[0]
					}
				}
			}

			if sName == "" {
				return "", fmt.Errorf("must specify 'server_name' to read resource")
			}

			client, err := mgr.GetClient(ctx, sName)
			if err != nil {
				return "", err
			}

			return client.ReadResource(ctx, uri)
		},
	})

	// 5. manage_mcp_server: Search, install (with user approval), list, or uninstall MCP servers in TTG IDE
	registerManageMCPServerTool(cm, mgr, catalog)
}

// [dynamicMCPToolName] Tác dụng: Xử lý nghiệp vụ dynamic máy chủ giao thức MCP công cụ (Tool Call) name | Gọi tới: unicode.IsLetter, unicode.IsDigit, safe.WriteRune, safe.WriteByte, safe.String, sha256.Sum256, hex.EncodeToString.
func dynamicMCPToolName(serverName, toolName string) string {
	raw := "mcp__" + serverName + "__" + toolName
	var safe strings.Builder
	for _, char := range raw {
		if char < unicode.MaxASCII && (unicode.IsLetter(char) || unicode.IsDigit(char) || char == '_' || char == '-') {
			safe.WriteRune(char)
		} else {
			safe.WriteByte('_')
		}
	}
	name := safe.String()
	if name == raw && len(name) <= 64 {
		return name
	}
	digest := sha256.Sum256([]byte(raw))
	suffix := "_" + hex.EncodeToString(digest[:5])
	if len(name) > 64-len(suffix) {
		name = name[:64-len(suffix)]
	}
	return strings.TrimRight(name, "_") + suffix
}

// --- connector_catalog.go ---
//
//go:embed connector_catalog.json
var connectorCatalog []byte

// [Connector] Cấu trúc dữ liệu (struct) biểu diễn connector (internal/capabilities/tools/mcp/mcp_manager.go).
type Connector struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Source      string `json:"source"`
	Transport   string `json:"transport"`
	URL         string `json:"url"`
	AuthType    string `json:"authType"`
}

// Catalog is a bundled reference snapshot; listing it never connects accounts.
// [ConnectorCatalog] Tác dụng: Xử lý nghiệp vụ connector catalog | Gọi tới: json.Unmarshal.
func ConnectorCatalog() []Connector {
	var entries []Connector
	_ = json.Unmarshal(connectorCatalog, &entries)
	return entries
}

// --- public_servers.go ---
// Agent discovery needs names and transports, never headers, env values or OAuth secrets.
// [publicMCPServers] Tác dụng: Xử lý nghiệp vụ public máy chủ giao thức MCP servers | Gọi tới: manager.ListServers.
func publicMCPServers(manager *Manager) []map[string]string {
	entries := []map[string]string{}
	for _, server := range manager.ListServers() {
		entries = append(entries, map[string]string{"name": server.Name, "transport": server.Transport})
	}
	return entries
}

// --- mcp_supervisor.go ---
const (
	mcpSupervisorInterval = 30 * time.Second
	mcpSupervisorRetry    = time.Minute
)

// Health is the supervisor's view of one server's transport state.
// Restarts are counted separately from GetClient's connect cooldown so a
// crash loop backs off without hiding the server from the settings UI.
// [mcpSupervisorState] Cấu trúc dữ liệu (struct) biểu diễn máy chủ giao thức MCP supervisor state (internal/capabilities/tools/mcp/mcp_manager.go).
type mcpSupervisorState struct {
	restarts int
	nextTry  time.Time
}

// StartHealthSupervisor starts the background transport check. It only touches
// servers that already have a live client; it never spawns one, so a lazily
// configured server still starts on first use.
// [Manager.StartHealthSupervisor] Tác dụng: Khởi chạy tiến trình health supervisor | Gọi tới: ticker.Stop, m.checkClientHealth.
func (m *Manager) StartHealthSupervisor(ctx context.Context) {
	if m == nil || ctx == nil {
		return
	}
	m.superviseMu.Lock()
	if m.superviseStop != nil {
		m.superviseMu.Unlock()
		return
	}
	stop, done := make(chan struct{}), make(chan struct{})
	m.superviseStop, m.superviseDone = stop, done
	m.superviseMu.Unlock()

	go func() {
		defer close(done)
		ticker := time.NewTicker(mcpSupervisorInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-stop:
				return
			case <-ticker.C:
				m.checkClientHealth(ctx)
			}
		}
	}()
}

// StopHealthSupervisor stops the loop and waits for the in-flight check.
// CloseAll calls it so shutdown cannot race a restart.
// [Manager.StopHealthSupervisor] Tác dụng: Dừng tiến trình health supervisor | Tệp: internal/capabilities/tools/mcp/mcp_manager.go.
func (m *Manager) StopHealthSupervisor() {
	if m == nil {
		return
	}
	m.superviseMu.Lock()
	stop, done := m.superviseStop, m.superviseDone
	m.superviseStop, m.superviseDone = nil, nil
	if stop != nil {
		close(stop)
	}
	m.superviseMu.Unlock()
	if done != nil {
		<-done
	}
}

// checkClientHealth runs two passes under one snapshot:
//  1. evict a live client whose transport died, and schedule its retry;
//  2. retry a server that is already in supervision, has no live client,
//     and whose backoff has elapsed.
//
// Pass 2 is what makes the backoff real: eviction deletes the client, so a
// loop that only walked m.clients would never see the server again.
// [Manager.checkClientHealth] Tác dụng: Kiểm tra tính hợp lệ / trạng thái client health | Gọi tới: client.Healthy, After, mcpSupervisorBackoff, Close, logger.Log, m.restartClient.
func (m *Manager) checkClientHealth(ctx context.Context) {
	type dead struct {
		name     string
		client   *Client
		restarts int
	}
	m.mu.Lock()
	if m.closing {
		m.mu.Unlock()
		return
	}
	now := time.Now()
	if m.supervision == nil {
		m.supervision = make(map[string]mcpSupervisorState)
	}
	var broken []dead
	for name, client := range m.clients {
		if client == nil || client.Healthy() {
			continue
		}
		state := m.supervision[name]
		if state.nextTry.After(now) {
			continue
		}
		broken = append(broken, dead{name: name, client: client, restarts: state.restarts + 1})
	}
	// Second pass: servers awaiting a retry with no live client.
	var retry []string
	for name, state := range m.supervision {
		if _, live := m.clients[name]; live {
			continue
		}
		if state.nextTry.After(now) {
			continue
		}
		if _, configured := m.servers[name]; !configured {
			// The server was deleted; stop supervising it.
			delete(m.supervision, name)
			continue
		}
		retry = append(retry, name)
	}
	for _, item := range broken {
		delete(m.clients, item.name)
		state := m.supervision[item.name]
		state.restarts = item.restarts
		state.nextTry = now.Add(mcpSupervisorBackoff(item.restarts))
		m.supervision[item.name] = state
	}
	for _, name := range retry {
		state := m.supervision[name]
		state.restarts++
		state.nextTry = now.Add(mcpSupervisorBackoff(state.restarts))
		m.supervision[name] = state
	}
	m.mu.Unlock()

	for _, item := range broken {
		_ = item.client.Close()
		logger.Log("WARN", "MCP", fmt.Sprintf("MCP server '%s' transport died; restart scheduled (attempt %d)", item.name, item.restarts))
		m.restartClient(ctx, item.name)
	}
	for _, name := range retry {
		logger.Log("INFO", "MCP", fmt.Sprintf("MCP server '%s' retrying reconnect after backoff", name))
		m.restartClient(ctx, name)
	}
}

// mcpSupervisorBackoff doubles from one minute up to a ten-minute ceiling.
// [mcpSupervisorBackoff] Tác dụng: Xử lý nghiệp vụ máy chủ giao thức MCP supervisor backoff | Tệp: internal/capabilities/tools/mcp/mcp_manager.go.
func mcpSupervisorBackoff(attempts int) time.Duration {
	delay := mcpSupervisorRetry
	for i := 1; i < attempts && delay < 10*time.Minute; i++ {
		delay *= 2
	}
	if delay > 10*time.Minute {
		delay = 10 * time.Minute
	}
	return delay
}

// [Manager.restartClient] Tác dụng: Xử lý nghiệp vụ restart client | Gọi tới: context.WithTimeout, context.WithoutCancel, cancel, m.GetClient, logger.Log.
func (m *Manager) restartClient(ctx context.Context, name string) {
	restartCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	client, err := m.GetClient(restartCtx, name)
	if err != nil {
		// Keep the entry so the next tick retries it; nextTry was set by
		// the caller and the count keeps growing the backoff.
		logger.Log("WARN", "MCP", fmt.Sprintf("MCP server '%s' restart failed: %v", name, err))
		return
	}
	m.mu.Lock()
	state := m.supervision[name]
	state.restarts = 0
	state.nextTry = time.Time{}
	m.supervision[name] = state
	m.mu.Unlock()
	_ = client
}

// --- mcp_schema_cache.go ---
const (
	mcpSchemaCacheVersion = 1
	mcpSchemaCacheMaxSize = 8 << 20
	mcpSchemaMaxSize      = 1 << 20
)

// [mcpToolSchemaCache] Cấu trúc dữ liệu (struct) biểu diễn máy chủ giao thức MCP công cụ (Tool Call) schema cache (internal/capabilities/tools/mcp/mcp_manager.go).
type mcpToolSchemaCache struct {
	Version int                           `json:"version"`
	Servers map[string]mcpToolSchemaEntry `json:"servers"`
}

// [mcpToolSchemaEntry] Cấu trúc dữ liệu (struct) biểu diễn máy chủ giao thức MCP công cụ (Tool Call) schema entry (internal/capabilities/tools/mcp/mcp_manager.go).
type mcpToolSchemaEntry struct {
	Fingerprint string        `json:"fingerprint"`
	Tools       []MCPToolInfo `json:"tools"`
	TTLMS       *int64        `json:"ttl_ms,omitempty"`
	WrittenAt   int64         `json:"written_at,omitempty"`
}

// [discoveredMCPToolCatalog] Cấu trúc dữ liệu (struct) biểu diễn discovered máy chủ giao thức MCP công cụ (Tool Call) catalog (internal/capabilities/tools/mcp/mcp_manager.go).
type discoveredMCPToolCatalog struct {
	mu            sync.Mutex
	refreshMu     sync.Mutex
	capabilities  *capabilities.Manager
	mcp           *Manager
	cachePath     string
	cache         mcpToolSchemaCache
	namesByServer map[string][]string
}

// [newDiscoveredMCPToolCatalog] Tác dụng: Khởi tạo đối tượng mới cho discovered máy chủ giao thức MCP công cụ (Tool Call) catalog | Gọi tới: mcpToolSchemaCachePath, catalog.readCache, manager.ListServers, catalog.watch, mcpServerFingerprint, mcpSchemaCacheExpired, catalog.replace.
func newDiscoveredMCPToolCatalog(cm *capabilities.Manager, manager *Manager) *discoveredMCPToolCatalog {
	catalog := &discoveredMCPToolCatalog{
		capabilities:  cm,
		mcp:           manager,
		cache:         mcpToolSchemaCache{Version: mcpSchemaCacheVersion, Servers: make(map[string]mcpToolSchemaEntry)},
		namesByServer: make(map[string][]string),
	}
	if path, err := mcpToolSchemaCachePath(manager.workspaceRoot); err == nil {
		catalog.cachePath = path
		catalog.readCache()
	}
	manager.mu.Lock()
	var existing []*discoveredMCPToolCatalog
	for _, c := range manager.catalogs {
		if c.capabilities != cm {
			existing = append(existing, c)
		}
	}
	manager.catalogs = append(existing, catalog)
	manager.mu.Unlock()
	for _, other := range existing {
		other.mu.Lock()
		for serverName, entry := range other.cache.Servers {
			if _, ok := catalog.cache.Servers[serverName]; !ok {
				catalog.cache.Servers[serverName] = entry
			}
		}
		other.mu.Unlock()
	}
	for _, server := range manager.ListServers() {
		catalog.watch(server.Name)
		if entry, ok := catalog.cache.Servers[server.Name]; ok && entry.Fingerprint == mcpServerFingerprint(server) && !mcpSchemaCacheExpired(entry, time.Now()) {
			catalog.replace(server.Name, MCPToolList{Tools: entry.Tools}, false)
		} else if ok {
			delete(catalog.cache.Servers, server.Name)
		}
	}
	return catalog
}

// [mcpToolSchemaCachePath] Tác dụng: Xử lý nghiệp vụ máy chủ giao thức MCP công cụ (Tool Call) schema cache đường dẫn tệp | Gọi tới: os.UserConfigDir, filepath.Abs, filepath.Clean, sha256.Sum256, hex.EncodeToString.
func mcpToolSchemaCachePath(workspaceRoot string) (string, error) {
	root, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	workspace, err := filepath.Abs(workspaceRoot)
	if err != nil {
		return "", err
	}
	workspace = filepath.Clean(workspace)
	if filepath.Separator == '\\' {
		workspace = strings.ToLower(workspace)
	}
	key := sha256.Sum256([]byte(workspace))
	return filepath.Join(root, "TTGIDE", "mcp-tool-cache", hex.EncodeToString(key[:])+".json"), nil
}

// [globalMCPToolSchemaCachePath] Tác dụng: Xử lý nghiệp vụ global máy chủ giao thức MCP công cụ (Tool Call) schema cache đường dẫn tệp | Gọi tới: os.UserConfigDir.
func globalMCPToolSchemaCachePath() string {
	root, err := os.UserConfigDir()
	if err != nil || root == "" {
		return ""
	}
	return filepath.Join(root, "TTGIDE", "mcp-tool-cache", "global.json")
}

// [readMCPToolSchemaCacheFile] Tác dụng: Đọc dữ liệu máy chủ giao thức MCP công cụ (Tool Call) schema cache tệp tin | Gọi tới: os.Stat, info.Size, os.Open, file.Close, io.ReadAll, json.Unmarshal.
func readMCPToolSchemaCacheFile(path string) (mcpToolSchemaCache, bool) {
	if path == "" {
		return mcpToolSchemaCache{}, false
	}
	info, err := os.Stat(path)
	if err != nil || info.Size() <= 0 || info.Size() > mcpSchemaCacheMaxSize {
		return mcpToolSchemaCache{}, false
	}
	file, err := os.Open(path)
	if err != nil {
		return mcpToolSchemaCache{}, false
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, mcpSchemaCacheMaxSize+1))
	if err != nil || len(data) > mcpSchemaCacheMaxSize {
		return mcpToolSchemaCache{}, false
	}
	var cache mcpToolSchemaCache
	if json.Unmarshal(data, &cache) != nil || cache.Version != mcpSchemaCacheVersion || cache.Servers == nil {
		return mcpToolSchemaCache{}, false
	}
	return cache, true
}

// [discoveredMCPToolCatalog.readCache] Tác dụng: Đọc dữ liệu cache | Gọi tới: readMCPToolSchemaCacheFile, globalMCPToolSchemaCachePath, filepath.Dir, os.ReadDir, entry.IsDir.
func (c *discoveredMCPToolCatalog) readCache() {
	if c.cache.Servers == nil {
		c.cache = mcpToolSchemaCache{Version: mcpSchemaCacheVersion, Servers: make(map[string]mcpToolSchemaEntry)}
	}
	if globalCache, ok := readMCPToolSchemaCacheFile(globalMCPToolSchemaCachePath()); ok {
		for k, v := range globalCache.Servers {
			c.cache.Servers[k] = v
		}
	}
	if wsCache, ok := readMCPToolSchemaCacheFile(c.cachePath); ok {
		for k, v := range wsCache.Servers {
			c.cache.Servers[k] = v
		}
	}
	if c.mcp != nil && c.cachePath != "" {
		var missing []string
		c.mcp.mu.RLock()
		for _, srv := range c.mcp.servers {
			if _, ok := c.cache.Servers[srv.Name]; !ok && srv.URL != "" {
				missing = append(missing, srv.Name)
			}
		}
		c.mcp.mu.RUnlock()
		if len(missing) > 0 {
			dir := filepath.Dir(c.cachePath)
			if entries, err := os.ReadDir(dir); err == nil {
				for _, entry := range entries {
					if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
						continue
					}
					otherCache, ok := readMCPToolSchemaCacheFile(filepath.Join(dir, entry.Name()))
					if !ok {
						continue
					}
					for _, srvName := range missing {
						if cached, found := otherCache.Servers[srvName]; found && len(cached.Tools) > 0 {
							c.cache.Servers[srvName] = cached
						}
					}
				}
			}
		}
	}
}

// [mcpServerFingerprint] Tác dụng: Xử lý nghiệp vụ máy chủ giao thức MCP server fingerprint | Gọi tới: json.Marshal, sha256.Sum256, hex.EncodeToString.
func mcpServerFingerprint(server MCPServerConfig) string {
	oauth := server.OAuth
	if oauth != nil && strings.TrimSpace(oauth.ClientID) == "" && strings.TrimSpace(oauth.RedirectURI) == "" && len(oauth.Scopes) == 0 {
		oauth = nil
	}
	headers := server.Headers
	if len(headers) == 0 {
		headers = nil
	}
	args := server.Args
	if len(args) == 0 {
		args = nil
	}
	env := server.Env
	if len(env) == 0 {
		env = nil
	}
	data, _ := json.Marshal(struct {
		Transport string            `json:"transport"`
		URL       string            `json:"url"`
		Headers   map[string]string `json:"headers"`
		OAuth     *MCPOAuthConfig   `json:"oauth"`
		Command   string            `json:"command"`
		Args      []string          `json:"args"`
		Env       map[string]string `json:"env"`
	}{server.Transport, server.URL, headers, oauth, server.Command, args, env})
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:8])
}

// [mcpSchemaCacheExpired] Tác dụng: Xử lý nghiệp vụ máy chủ giao thức MCP schema cache expired | Gọi tới: now.UnixMilli.
func mcpSchemaCacheExpired(entry mcpToolSchemaEntry, now time.Time) bool {
	if entry.TTLMS == nil {
		return false
	}
	return *entry.TTLMS <= 0 || entry.WrittenAt <= 0 || now.UnixMilli()-entry.WrittenAt >= *entry.TTLMS
}

// [discoveredMCPToolCatalog.watch] Tác dụng: Xử lý nghiệp vụ watch | Gọi tới: SetToolsChangedHandler, c.refresh, SetServerRemovedHandler, c.forget.
func (c *discoveredMCPToolCatalog) watch(serverName string) {
	c.mcp.SetToolsChangedHandler(serverName, func() { c.refresh(serverName) })
	c.mcp.SetServerRemovedHandler(serverName, func() { c.forget(serverName) })
}

// forget unregisters every tool discovered from a server that no longer exists,
// so a deleted configuration cannot leave callable MCP tools behind.
// [discoveredMCPToolCatalog.forget] Tác dụng: Xử lý nghiệp vụ forget | Gọi tới: Unregister, c.writeCache.
func (c *discoveredMCPToolCatalog) forget(serverName string) {
	c.refreshMu.Lock()
	defer c.refreshMu.Unlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, name := range c.namesByServer[serverName] {
		c.capabilities.Unregister(name)
	}
	delete(c.namesByServer, serverName)
	delete(c.cache.Servers, serverName)
	c.writeCache()
}

// [discoveredMCPToolCatalog.refresh] Tác dụng: Làm mới dữ liệu refresh | Gọi tới: context.WithTimeout, context.Background, cancel, GetClient, logger.Log, client.ListToolsWithMetadata, c.replace.
func (c *discoveredMCPToolCatalog) refresh(serverName string) {
	c.refreshMu.Lock()
	defer c.refreshMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	client, err := c.mcp.GetClient(ctx, serverName)
	if err != nil {
		logger.Log("WARN", "MCP", fmt.Sprintf("Unable to refresh tools for %s: %v", serverName, err))
		return
	}
	list, err := client.ListToolsWithMetadata(ctx)
	if err != nil {
		logger.Log("WARN", "MCP", fmt.Sprintf("Unable to refresh tools for %s: %v", serverName, err))
		return
	}
	c.replace(serverName, list, true)
}

// [discoveredMCPToolCatalog.replace] Tác dụng: Xử lý nghiệp vụ replace | Gọi tới: c.replaceLocal, peer.replaceLocal.
func (c *discoveredMCPToolCatalog) replace(serverName string, list MCPToolList, persist bool) []MCPToolInfo {
	tools := c.replaceLocal(serverName, list, persist)
	if persist && c.mcp != nil {
		c.mcp.mu.RLock()
		peers := append([]*discoveredMCPToolCatalog(nil), c.mcp.catalogs...)
		c.mcp.mu.RUnlock()
		for _, peer := range peers {
			if peer != nil && peer != c {
				peer.replaceLocal(serverName, list, false)
			}
		}
	}
	return tools
}

// [discoveredMCPToolCatalog.replaceLocal] Tác dụng: Xử lý nghiệp vụ replace local | Gọi tới: mcpServerFingerprint, c.serverConfig, dynamicMCPToolName, json.Marshal, logger.Log, GetClient, client.CallTool, Register, RegisterIfAbsent, Unregister, stripTTGToolNames, UnixMilli, c.writeCache.
func (c *discoveredMCPToolCatalog) replaceLocal(serverName string, list MCPToolList, persist bool) []MCPToolInfo {
	tools := append([]MCPToolInfo(nil), list.Tools...)
	serverConfig := c.serverConfig(serverName)
	localAgentDesktop := (&Client{cfg: serverConfig}).isBuiltinAgentDesktop()
	var fp string
	if persist {
		fp = mcpServerFingerprint(serverConfig)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	previous := make(map[string]bool, len(c.namesByServer[serverName]))
	for _, name := range c.namesByServer[serverName] {
		previous[name] = true
	}
	registeredNames := make([]string, 0, len(tools))
	seen := make(map[string]bool, len(tools))
	for i := range tools {
		tool := tools[i]
		tool.TTGToolName = ""
		if strings.TrimSpace(tool.Name) == "" {
			tools[i] = tool
			continue
		}
		name := dynamicMCPToolName(serverName, tool.Name)
		if seen[name] {
			tools[i] = tool
			continue
		}
		parameters := tool.InputSchema
		if parameters == nil {
			parameters = map[string]any{"type": "object", "properties": map[string]any{}}
		} else if _, exists := parameters["type"]; !exists {
			parameters["type"] = "object"
		}
		schemaBytes, err := json.Marshal(parameters)
		if err != nil || len(schemaBytes) > mcpSchemaMaxSize {
			logger.Log("WARN", "MCP", fmt.Sprintf("Skipping MCP tool %s/%s: invalid or oversized input schema", serverName, tool.Name))
			tools[i] = tool
			continue
		}
		if kind, ok := parameters["type"].(string); !ok || kind != "object" {
			logger.Log("WARN", "MCP", fmt.Sprintf("Skipping MCP tool %s/%s: input schema type must be object", serverName, tool.Name))
			tools[i] = tool
			continue
		}
		seen[name] = true
		remoteName, exactServerName := tool.Name, serverName
		localDesktopTool := localAgentDesktop && remoteName == "agent_desktop_command"
		dynamic := capabilities.Tool{
			Definition: capabilities.ToolDefinition{
				Name: name, Description: fmt.Sprintf("MCP %s: %s", serverName, tool.Description),
				Category: "mcp", Parameters: parameters, RequiresAuth: true, Deferred: true, LocalAgentDesktop: localDesktopTool,
			},
			Handler: func(ctx context.Context, args map[string]any) (string, error) {
				toolArgs := make(map[string]any, len(args))
				for key, value := range args {
					if key != "_session_id" {
						toolArgs[key] = value
					}
				}
				client, err := c.mcp.GetClient(ctx, exactServerName)
				if err != nil {
					return "", err
				}
				if localDesktopTool && !client.isBuiltinAgentDesktop() {
					return "", capabilities.ErrStaleRegistryBinding
				}
				return executeAndRecordMCPCall(ctx, c.mcp, client, c.mcp.workspaceRoot, exactServerName, remoteName, toolArgs)
			},
		}
		if previous[name] {
			c.capabilities.Register(dynamic)
		} else if !c.capabilities.RegisterIfAbsent(dynamic) {
			logger.Log("WARN", "MCP", fmt.Sprintf("Skipping MCP tool %s: name conflicts with a registered IDE tool", name))
			tools[i] = tool
			continue
		}
		tool.TTGToolName = name
		tools[i] = tool
		registeredNames = append(registeredNames, name)
	}
	for name := range previous {
		if !seen[name] {
			c.capabilities.Unregister(name)
		}
	}
	c.namesByServer[serverName] = registeredNames
	if persist {
		c.cache.Servers[serverName] = mcpToolSchemaEntry{Fingerprint: fp, Tools: stripTTGToolNames(tools), TTLMS: list.TTLMS, WrittenAt: time.Now().UnixMilli()}
		c.writeCache()
	}
	return tools
}

// [discoveredMCPToolCatalog.serverConfig] Tác dụng: Xử lý nghiệp vụ server cấu hình hệ thống | Tệp: internal/capabilities/tools/mcp/mcp_manager.go.
func (c *discoveredMCPToolCatalog) serverConfig(name string) MCPServerConfig {
	if c == nil || c.mcp == nil {
		return MCPServerConfig{Name: name}
	}
	c.mcp.mu.RLock()
	defer c.mcp.mu.RUnlock()
	if server, ok := c.mcp.servers[name]; ok {
		return server
	}
	for _, server := range c.mcp.servers {
		if strings.EqualFold(server.Name, name) {
			return server
		}
	}
	return MCPServerConfig{Name: name}
}

// [canonicalMCPServerName] Tác dụng: Xử lý nghiệp vụ canonical máy chủ giao thức MCP server name | Tệp: internal/capabilities/tools/mcp/mcp_manager.go.
func canonicalMCPServerName(manager *Manager, name string) string {
	if manager == nil {
		return name
	}
	manager.mu.RLock()
	defer manager.mu.RUnlock()
	if server, ok := manager.servers[name]; ok {
		return server.Name
	}
	for _, server := range manager.servers {
		if strings.EqualFold(server.Name, name) {
			return server.Name
		}
	}
	return name
}

// [stripTTGToolNames] Tác dụng: Xử lý nghiệp vụ strip ttg công cụ (Tool Call) names | Tệp: internal/capabilities/tools/mcp/mcp_manager.go.
func stripTTGToolNames(tools []MCPToolInfo) []MCPToolInfo {
	clean := append([]MCPToolInfo(nil), tools...)
	for i := range clean {
		clean[i].TTGToolName = ""
	}
	return clean
}

// [writeMCPToolSchemaCacheAtomic] Tác dụng: Ghi dữ liệu máy chủ giao thức MCP công cụ (Tool Call) schema cache atomic | Gọi tới: filepath.Dir, os.MkdirAll, os.CreateTemp, temp.Name, temp.Chmod, temp.Write, temp.Sync, temp.Close, os.Remove, os.Rename.
func writeMCPToolSchemaCacheAtomic(targetPath string, data []byte) {
	if targetPath == "" {
		return
	}
	dir := filepath.Dir(targetPath)
	if os.MkdirAll(dir, 0700) != nil {
		return
	}
	temp, err := os.CreateTemp(dir, "mcp-schemas-*.tmp")
	if err != nil {
		return
	}
	name := temp.Name()
	if err = temp.Chmod(0600); err == nil {
		_, err = temp.Write(data)
	}
	if syncErr := temp.Sync(); err == nil {
		err = syncErr
	}
	if closeErr := temp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		_ = os.Remove(targetPath)
		err = os.Rename(name, targetPath)
	}
	if err != nil {
		_ = os.Remove(name)
	}
}

// [discoveredMCPToolCatalog.writeCache] Tác dụng: Ghi dữ liệu cache | Gọi tới: json.Marshal, logger.Log, writeMCPToolSchemaCacheAtomic, globalMCPToolSchemaCachePath.
func (c *discoveredMCPToolCatalog) writeCache() {
	if c.cachePath == "" {
		return
	}
	data, err := json.Marshal(c.cache)
	if err != nil || len(data) > mcpSchemaCacheMaxSize {
		logger.Log("WARN", "MCP", "MCP tool schema cache exceeds the size limit; keeping this discovery in memory only")
		return
	}
	writeMCPToolSchemaCacheAtomic(c.cachePath, data)
	writeMCPToolSchemaCacheAtomic(globalMCPToolSchemaCachePath(), data)
}
