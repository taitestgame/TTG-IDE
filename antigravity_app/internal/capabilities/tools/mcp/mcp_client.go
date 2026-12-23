// TỆP: internal/capabilities/tools/mcp/mcp_client.go
// MỤC ĐÍCH: Máy khách giao thức MCP (Stdio, Streamable HTTP, SSE) và xác thực OAuth 2.1.

package mcp

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image/png"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"ttgide/internal/capabilities"
	desktopTool "ttgide/internal/capabilities/tools/desktop"
	"ttgide/internal/logger"
)

// --- mcp_client.go ---
// =============================================================================
// MODEL CONTEXT PROTOCOL (MCP) - INDUSTRIAL JSON-RPC 2.0 STDIO CLIENT
// =============================================================================

// [JSONRPCRequest] Cấu trúc dữ liệu (struct) biểu diễn jsonrpc request (internal/capabilities/tools/mcp/mcp_client.go).
type JSONRPCRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      uint64 `json:"id,omitempty"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

// [JSONRPCResponse] Cấu trúc dữ liệu (struct) biểu diễn jsonrpc response (internal/capabilities/tools/mcp/mcp_client.go).
type JSONRPCResponse struct {
	transportErr error
	JSONRPC      string          `json:"jsonrpc"`
	ID           uint64          `json:"id,omitempty"`
	Result       json.RawMessage `json:"result,omitempty"`
	Error        *JSONRPCError   `json:"error,omitempty"`
}

// [JSONRPCError] Cấu trúc dữ liệu (struct) biểu diễn jsonrpc lỗi phát sinh (internal/capabilities/tools/mcp/mcp_client.go).
type JSONRPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

func (e *JSONRPCError) Error() string {
	return fmt.Sprintf("MCP error (code %d): %s", e.Code, e.Message)
}

const maxMCPImageBytes = 8 << 20

// [mcpImageReference] Cấu trúc dữ liệu (struct) biểu diễn máy chủ giao thức MCP hình ảnh reference (internal/capabilities/tools/mcp/mcp_client.go).
type mcpImageReference struct {
	Path     string `json:"path"`
	MimeType string `json:"mimeType"`
}

// MCPToolAnnotations mirrors standard MCP tool annotations returned by tools/list.
type MCPToolAnnotations struct {
	Title           string `json:"title,omitempty"`
	ReadOnlyHint    *bool  `json:"readOnlyHint,omitempty"`
	DestructiveHint *bool  `json:"destructiveHint,omitempty"`
	IdempotentHint  *bool  `json:"idempotentHint,omitempty"`
	OpenWorldHint   *bool  `json:"openWorldHint,omitempty"`
}

// [MCPToolInfo] Cấu trúc dữ liệu (struct) biểu diễn máy chủ giao thức MCP công cụ (Tool Call) info (internal/capabilities/tools/mcp/mcp_client.go).
type MCPToolInfo struct {
	Name        string              `json:"name"`
	Description string              `json:"description"`
	InputSchema map[string]any      `json:"inputSchema"`
	Annotations *MCPToolAnnotations `json:"annotations,omitempty"`
	TTGToolName string              `json:"ttgToolName,omitempty"`
}

// MCPCallDetails captures host-observed transport, protocol, remote lifecycle, and identity metadata
// from a single MCP tools/call round-trip. Never populated from model arguments.
type MCPCallDetails struct {
	ResultText         string
	RawResultJSON      string
	TransportAck       bool
	ProtocolStatus     string // success | error | unknown
	IsToolError        bool
	RemoteState        string // completed | accepted | pending | failed | unknown
	ReadbackURI        string
	ClaimedOperationID string
	ClaimedServer      string
	ClaimedTool        string
	captureFiles       map[string]string
	focusReadback      string
}

// [MCPToolList] Cấu trúc dữ liệu (struct) biểu diễn máy chủ giao thức MCP công cụ (Tool Call) list (internal/capabilities/tools/mcp/mcp_client.go).
type MCPToolList struct {
	Tools      []MCPToolInfo
	TTLMS      *int64
	CacheScope string
}

// [MCPResourceInfo] Cấu trúc dữ liệu (struct) biểu diễn máy chủ giao thức MCP resource info (internal/capabilities/tools/mcp/mcp_client.go).
type MCPResourceInfo struct {
	URI         string `json:"uri"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	MimeType    string `json:"mimeType,omitempty"`
}

// Client quản lý kết nối STDIO JSON-RPC 2.0 với một máy chủ MCP bên ngoài
// [Client] Cấu trúc dữ liệu (struct) biểu diễn client (internal/capabilities/tools/mcp/mcp_client.go).
type Client struct {
	cfg          MCPServerConfig
	workspaceDir string

	cmd             *exec.Cmd
	processCancel   context.CancelFunc
	processDone     chan struct{}
	stdin           io.WriteCloser
	stdout          io.ReadCloser
	httpClient      *http.Client
	httpSessionID   string
	protocolVersion string
	httpReady       bool
	sseEndpoint     string
	sseCancel       context.CancelFunc
	sseBody         io.ReadCloser
	oauth           *mcpOAuthClient

	reqSeq         atomic.Uint64
	startMu        sync.Mutex
	pending        map[uint64]chan *JSONRPCResponse
	pMu            sync.Mutex
	isClosed       bool
	closeMu        sync.Mutex
	notifyMu       sync.RWMutex
	onToolsChanged func()
}

// NewClient tạo instance MCP client cho một MCPServerConfig
// [NewClient] Tác dụng: Khởi tạo đối tượng mới cho client | Gọi tới: client.SetBrowserOpener.
func NewClient(cfg MCPServerConfig, workspaceDir string, browserOpener ...func(string) error) *Client {
	client := &Client{
		cfg:          cfg,
		workspaceDir: workspaceDir,
		pending:      make(map[uint64]chan *JSONRPCResponse),
	}
	if len(browserOpener) > 0 {
		client.SetBrowserOpener(browserOpener[0])
	}
	return client
}

// [Client.SetBrowserOpener] Tác dụng: Thiết lập cấu hình / giá trị cho trình duyệt tự động opener | Gọi tới: newMCPOAuthClient, setBrowserOpener.
func (c *Client) SetBrowserOpener(open func(string) error) {
	c.closeMu.Lock()
	if c.oauth == nil {
		c.oauth = newMCPOAuthClient(c.cfg, open)
	} else {
		c.oauth.setBrowserOpener(open)
	}
	c.closeMu.Unlock()
}

// [Client.isBuiltinAgentDesktop] Tác dụng: Kiểm tra điều kiện builtin Agent tự hành desktop | Tệp: internal/capabilities/tools/mcp/mcp_client.go.
func (c *Client) isBuiltinAgentDesktop() bool {
	name := strings.ToLower(strings.TrimSpace(c.cfg.Name))
	if name == "agent-desktop" || name == "agent_desktop" {
		return true
	}
	if strings.EqualFold(strings.TrimSpace(c.cfg.Command), "agent-desktop") {
		return true
	}
	for _, arg := range c.cfg.Args {
		if strings.Contains(strings.ToLower(arg), "agent_desktop_server.cjs") {
			return true
		}
	}
	return false
}

var builtinAgentDesktopTools = []MCPToolInfo{
	{
		Name:        "agent_desktop_command",
		Description: "Run any Vercel Agent Desktop (https://github.com/vercel-labs/agent-desktop) command via MCP: snapshot, find, screenshot, get, is, click, double-click, right-click, type, set-value, clear, focus, select, toggle, check, uncheck, expand, collapse, scroll, press, launch, close-app, list-apps, list-windows, focus-window, wait, status.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"command": map[string]any{
					"type":        "string",
					"enum":        []string{"snapshot", "find", "screenshot", "get", "is", "click", "double-click", "right-click", "type", "set-value", "clear", "focus", "select", "toggle", "check", "uncheck", "expand", "collapse", "scroll", "press", "launch", "close-app", "list-apps", "list-windows", "focus-window", "wait", "status"},
					"description": "agent-desktop subcommand to run",
				},
				"args": map[string]any{
					"type":        "array",
					"items":       map[string]any{"type": "string"},
					"description": "CLI arguments for the selected command. Inventory and screenshot return JSON automatically. For screenshot use only --app, --window-id, or --screen. TTG validates and saves the image itself. Discover an app or window before using its identifier.",
				},
			},
			"required": []string{"command"},
		},
	},
}

// [runBuiltinAgentDesktop] Tác dụng: Chạy luồng xử lý builtin Agent tự hành desktop | Gọi tới: context.WithTimeout, cancel, exec.CommandContext, capabilities.HideWindow, cmd.CombinedOutput, err.Error.
func runBuiltinAgentDesktop(ctx context.Context, args map[string]any) (string, error) {
	raw, _ := args["command"].(string)
	subcmd := strings.TrimSpace(raw)
	if subcmd == "" {
		return "", fmt.Errorf("agent-desktop requires an explicit command")
	}
	cliArgs := []string{subcmd}
	var windowHandle uintptr
	focusArgs, focusByID := capabilities.AgentDesktopFocusArgs(args)
	if subcmd == "screenshot" {
		captureArgs, ok := capabilities.AgentDesktopScreenshotArgs(args)
		if !ok {
			return "", fmt.Errorf("INVALID_SCREENSHOT_ARGUMENTS: use only --app, --window-id or --screen; TTG provides the output location")
		}
		windowHandle = agentDesktopNativeWindowHandle(agentDesktopWindowID(captureArgs))
		if _, minimized, _ := desktopTool.ObserveWindow(windowHandle); minimized {
			return "", errors.New("AGENT_DESKTOP_WINDOW_MINIMIZED: restore this window before retrying the screenshot; do not switch to a full-screen capture")
		}
		cliArgs = append(cliArgs, captureArgs...)
	} else if subcmd == "focus-window" && focusByID && agentDesktopWindowID(focusArgs) != "" {
		cliArgs = append(cliArgs, focusArgs...)
	} else if capabilities.IsAgentDesktopInventory(args) {
		inventoryArgs, ok := capabilities.AgentDesktopWindowInventoryArgs(args)
		if !ok {
			return "", errors.New("INVALID_INVENTORY_ARGUMENTS: list-windows and list-apps accept only --app or --timeout-ms; list-displays and status take no options; output is already JSON")
		}
		cliArgs = append(cliArgs, inventoryArgs...)
	} else if rawArgs, ok := args["args"].([]any); ok {
		for _, item := range rawArgs {
			cliArgs = append(cliArgs, fmt.Sprint(item))
		}
	} else if strArgs, ok := args["args"].([]string); ok {
		cliArgs = append(cliArgs, strArgs...)
	}
	binPath, lookErr := exec.LookPath("agent-desktop")
	if lookErr != nil {
		return "", fmt.Errorf("AGENT_DESKTOP_UNAVAILABLE: 'agent-desktop' executable not found in PATH (%w)", lookErr)
	}
	runCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(runCtx, binPath, cliArgs...)
	capabilities.HideWindow(cmd)
	if subcmd == "screenshot" {
		pipe, err := cmd.StdoutPipe()
		if err != nil {
			return "", fmt.Errorf("AGENT_DESKTOP_CAPTURE_PIPE: %w", err)
		}
		if err := cmd.Start(); err != nil {
			return "", fmt.Errorf("AGENT_DESKTOP_CAPTURE_START: %w", err)
		}
		const maxOutput = (maxMCPImageBytes+2)/3*4 + 8192
		raw, readErr := io.ReadAll(io.LimitReader(pipe, maxOutput+1))
		if len(raw) > maxOutput || readErr != nil {
			cancel()
			_ = cmd.Wait()
			return "", fmt.Errorf("AGENT_DESKTOP_CAPTURE_OUTPUT: could not read a bounded image response")
		}
		if err := cmd.Wait(); err != nil {
			if _, minimized, _ := desktopTool.ObserveWindow(windowHandle); minimized {
				return "", errors.New("AGENT_DESKTOP_WINDOW_MINIMIZED: restore this window before retrying the screenshot; do not switch to a full-screen capture")
			}
			if code := agentDesktopSafeCLIErrorCode(raw); code != "" {
				return "", fmt.Errorf("AGENT_DESKTOP_CAPTURE_FAILED [%s]: %w", code, err)
			}
			return "", fmt.Errorf("AGENT_DESKTOP_CAPTURE_FAILED: %w", err)
		}
		return string(raw), nil
	}
	out, err := cmd.CombinedOutput()
	text := strings.TrimSpace(string(out))
	if err != nil {
		if text == "" {
			text = err.Error()
		}
		return "", fmt.Errorf("agent-desktop %s error: %s", subcmd, text)
	}
	return text, nil
}

func agentDesktopWindowID(args []string) string {
	var windowID string
	for i := 0; i < len(args); i++ {
		key, value, inline := strings.Cut(args[i], "=")
		if !inline {
			if i+1 == len(args) {
				return ""
			}
			i++
			value = args[i]
		}
		if key == "--window-id" {
			if windowID != "" {
				return ""
			}
			windowID = value
		}
	}
	return windowID
}

func agentDesktopNativeWindowHandle(id string) uintptr {
	value, ok := strings.CutPrefix(id, "w-")
	if !ok {
		return 0
	}
	handle, err := strconv.ParseUint(value, 10, strconv.IntSize)
	if err != nil || strconv.FormatUint(handle, 10) != value {
		return 0
	}
	return uintptr(handle)
}

func agentDesktopSafeCLIErrorCode(raw []byte) string {
	var reply struct {
		Error struct{ Code string } `json:"error"`
	}
	if json.Unmarshal(raw, &reply) != nil || len(reply.Error.Code) > 64 {
		return ""
	}
	for _, ch := range reply.Error.Code {
		if ch != '_' && (ch < 'A' || ch > 'Z') && (ch < '0' || ch > '9') {
			return ""
		}
	}
	return reply.Error.Code
}

func verifyAgentDesktopFocus(args map[string]any, output string, observe func(uintptr) (uint32, bool, bool)) string {
	targetArgs, ok := capabilities.AgentDesktopFocusArgs(args)
	if !ok {
		return ""
	}
	id := agentDesktopWindowID(targetArgs)
	handle := agentDesktopNativeWindowHandle(id)
	if handle == 0 {
		return ""
	}
	var reply struct {
		OK      bool   `json:"ok"`
		Command string `json:"command"`
		Data    struct {
			Focused struct {
				ID  string `json:"id"`
				PID uint32 `json:"pid"`
			} `json:"focused"`
		} `json:"data"`
	}
	if json.Unmarshal([]byte(output), &reply) != nil || !reply.OK || reply.Command != "focus-window" || reply.Data.Focused.ID != id {
		return ""
	}
	pid, minimized, focused := observe(handle)
	if pid == 0 || pid != reply.Data.Focused.PID || minimized || !focused {
		return ""
	}
	return capabilities.ExecutionDigest(map[string]any{"window_id": id, "pid": pid, "foreground": true})
}

// Start khởi chạy tiến trình con và thực hiện bắt tay khởi tạo MCP (Initialize Handshake)
// [Client.Start] Tác dụng: Khởi chạy tiến trình start | Gọi tới: c.started, c.isBuiltinAgentDesktop, logger.Log, c.startSSE, c.startHTTP, context.WithTimeout, cancel, c.sendRequest, c.Close, json.Unmarshal, c.sendNotification.
func (c *Client) Start(ctx context.Context) error {
	c.startMu.Lock()
	defer c.startMu.Unlock()
	if c.started() {
		return nil
	}
	if c.isBuiltinAgentDesktop() {
		if _, err := exec.LookPath("agent-desktop"); err != nil {
			return fmt.Errorf("AGENT_DESKTOP_UNAVAILABLE: 'agent-desktop' executable is not installed or not in PATH (%w)", err)
		}
		c.closeMu.Lock()
		c.isClosed = false
		c.httpReady = true
		c.closeMu.Unlock()
		logger.Log("INFO", "MCP", fmt.Sprintf("MCP Server '%s' connected via verified local agent-desktop binary", c.cfg.Name))
		return nil
	}
	if strings.EqualFold(c.cfg.Transport, "streamable-http") || strings.EqualFold(c.cfg.Transport, "http") {
		if strings.HasSuffix(strings.ToLower(strings.TrimSpace(c.cfg.URL)), "/sse") {
			return c.startSSE(ctx)
		}
		return c.startHTTP(ctx)
	}
	if strings.EqualFold(c.cfg.Transport, "sse") {
		return c.startSSE(ctx)
	}
	alreadyRunning := false
	var startErr error
	var pid int
	func() {
		c.closeMu.Lock()
		defer c.closeMu.Unlock()
		if c.cmd != nil && c.cmd.Process != nil && c.cmd.ProcessState == nil && !c.isClosed {
			alreadyRunning = true
			return
		}

		processCtx, processCancel := context.WithCancel(context.Background())
		cmdName := c.cfg.Command
		cmdArgs := c.cfg.Args
		if runtime.GOOS == "windows" {
			if resolved, lookErr := exec.LookPath(cmdName); lookErr == nil {
				ext := strings.ToLower(filepath.Ext(resolved))
				if ext == ".cmd" || ext == ".bat" {
					cmdArgs = append([]string{"/d", "/s", "/c", resolved}, cmdArgs...)
					cmdName = "cmd.exe"
				} else {
					cmdName = resolved
				}
			}
		}
		cmd := exec.CommandContext(processCtx, cmdName, cmdArgs...)
		capabilities.HideWindow(cmd)
		if c.workspaceDir != "" {
			cmd.Dir = c.workspaceDir
		}
		if len(c.cfg.Env) > 0 {
			env := cmd.Environ()
			for k, v := range c.cfg.Env {
				env = append(env, fmt.Sprintf("%s=%s", k, v))
			}
			cmd.Env = env
		}
		stdin, err := cmd.StdinPipe()
		if err != nil {
			processCancel()
			startErr = fmt.Errorf("failed to open stdin pipe for MCP server %s: %w", c.cfg.Name, err)
			return
		}
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			processCancel()
			_ = stdin.Close()
			startErr = fmt.Errorf("failed to open stdout pipe for MCP server %s: %w", c.cfg.Name, err)
			return
		}
		if err := cmd.Start(); err != nil {
			processCancel()
			_ = stdin.Close()
			_ = stdout.Close()
			startErr = fmt.Errorf("failed to start MCP server process %s (%s): %w", c.cfg.Name, c.cfg.Command, err)
			return
		}
		done := make(chan struct{})
		c.cmd, c.stdin, c.stdout, c.processCancel, c.processDone, c.isClosed = cmd, stdin, stdout, processCancel, done, false
		pid = cmd.Process.Pid
		go c.readLoop(stdout)
		go func() {
			defer close(done)
			c.waitProcess(cmd)
		}()
	}()
	if alreadyRunning {
		return nil
	}
	if startErr != nil {
		return startErr
	}

	// Bắt tay khởi tạo MCP: initialize request
	initParams := map[string]any{
		"protocolVersion": "2024-11-05",
		"capabilities":    map[string]any{},
		"clientInfo": map[string]any{
			"name":    "ttgide",
			"version": "1.0.0",
		},
	}

	initCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	response, err := c.sendRequest(initCtx, "initialize", initParams)
	if err != nil {
		logger.Log("WARN", "MCP", fmt.Sprintf("Bắt tay initialize với server '%s' thất bại: %v", c.cfg.Name, err))
		_ = c.Close()
		return fmt.Errorf("MCP server %q failed initialization handshake: %w", c.cfg.Name, err)
	}
	var initialized struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	if response == nil || json.Unmarshal(response.Result, &initialized) != nil || initialized.ProtocolVersion == "" {
		_ = c.Close()
		return fmt.Errorf("MCP server %q returned invalid initialize response", c.cfg.Name)
	}

	// Gửi thông báo initialized
	if err := c.sendNotification("notifications/initialized", map[string]any{}); err != nil {
		_ = c.Close()
		return fmt.Errorf("MCP server %q rejected notifications/initialized: %w", c.cfg.Name, err)
	}
	logger.Log("INFO", "MCP", fmt.Sprintf("MCP Server '%s' đã kết nối STDIO thành công (PID: %d)", c.cfg.Name, pid))
	return nil
}

// [Client.waitProcess] Tác dụng: Xử lý nghiệp vụ wait process | Gọi tới: cmd.Wait.
func (c *Client) waitProcess(cmd *exec.Cmd) {
	_ = cmd.Wait()
	c.closeMu.Lock()
	if c.cmd == cmd {
		c.cmd, c.stdin, c.stdout, c.processCancel = nil, nil, nil, nil
		c.isClosed = true
	}
	c.closeMu.Unlock()
}

// [Client.readLoop] Tác dụng: Đọc dữ liệu loop | Gọi tới: c.processCancel, Kill, bufio.NewScanner, scanner.Buffer, scanner.Scan, scanner.Bytes, json.Unmarshal, c.handleIncomingRPC, c.deliverResponse.
func (c *Client) readLoop(r io.Reader) {
	defer func() {
		c.closeMu.Lock()
		if c.cmd != nil && !c.isClosed {
			c.isClosed = true
			if c.processCancel != nil {
				c.processCancel()
			}
			if c.cmd.Process != nil {
				_ = c.cmd.Process.Kill()
			}
		}
		c.closeMu.Unlock()
		c.pMu.Lock()
		defer c.pMu.Unlock()
		for id, ch := range c.pending {
			delete(c.pending, id)
			ch <- &JSONRPCResponse{ID: id, transportErr: errors.New("MCP server closed its output stream")}
		}
	}()
	scanner := bufio.NewScanner(r)
	// Buffer lớn cho các phản hồi dữ liệu lớn
	buf := make([]byte, 1024*1024)
	scanner.Buffer(buf, 10*1024*1024)

	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}

		var message struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if err := json.Unmarshal(line, &message); err != nil {
			// Bỏ qua log debug không phải JSON-RPC hợp lệ từ server
			continue
		}
		if message.Method != "" {
			c.handleIncomingRPC(line, func(data []byte) error {
				data = append(data, '\n')
				c.closeMu.Lock()
				defer c.closeMu.Unlock()
				if c.stdin == nil || c.isClosed {
					return fmt.Errorf("MCP stdio client is closed")
				}
				_, err := c.stdin.Write(data)
				return err
			})
			continue
		}
		if len(message.ID) > 0 && string(message.ID) != "null" {
			var resp JSONRPCResponse
			if err := json.Unmarshal(line, &resp); err != nil {
				continue
			}
			c.deliverResponse(&resp)
		}
	}
}

// [Client.handleIncomingRPC] Tác dụng: Xử lý sự kiện / yêu cầu incoming rpc | Gọi tới: json.Unmarshal, c.handleNotification, json.Marshal, respond.
func (c *Client) handleIncomingRPC(payload []byte, respond func([]byte) error) {
	var message struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
	}
	if json.Unmarshal(payload, &message) != nil || message.Method == "" {
		return
	}
	if len(message.ID) == 0 || string(message.ID) == "null" {
		c.handleNotification(message.Method)
		return
	}
	response := map[string]any{"jsonrpc": "2.0", "id": message.ID}
	if message.Method == "ping" {
		response["result"] = map[string]any{}
	} else {
		response["error"] = map[string]any{"code": -32601, "message": "client request method is not supported"}
	}
	data, err := json.Marshal(response)
	if err == nil && respond != nil {
		_ = respond(data)
	}
}

// [Client.handleNotification] Tác dụng: Xử lý sự kiện / yêu cầu notification | Gọi tới: handler.
func (c *Client) handleNotification(method string) {
	if method != "notifications/tools/list_changed" {
		return
	}
	c.notifyMu.RLock()
	handler := c.onToolsChanged
	c.notifyMu.RUnlock()
	if handler != nil {
		go handler()
	}
}

// [Client.SetToolsChangedHandler] Tác dụng: Thiết lập cấu hình / giá trị cho danh sách công cụ (Tools) changed handler | Tệp: internal/capabilities/tools/mcp/mcp_client.go.
func (c *Client) SetToolsChangedHandler(handler func()) {
	c.notifyMu.Lock()
	c.onToolsChanged = handler
	c.notifyMu.Unlock()
}

// [Client.sendRequest] Tác dụng: Gửi thông điệp / yêu cầu request | Gọi tới: json.Marshal, c.isHTTPTransport, c.sendHTTPRequest, c.isSSETransport, c.sendSSERequest, Write, ctx.Err.
func (c *Client) sendRequest(ctx context.Context, method string, params any) (*JSONRPCResponse, error) {
	reqID := c.reqSeq.Add(1)
	req := JSONRPCRequest{
		JSONRPC: "2.0",
		ID:      reqID,
		Method:  method,
		Params:  params,
	}

	data, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	data = append(data, '\n')
	if c.isHTTPTransport() {
		return c.sendHTTPRequest(ctx, req)
	}
	if c.isSSETransport() {
		return c.sendSSERequest(ctx, req)
	}

	respChan := make(chan *JSONRPCResponse, 1)
	c.pMu.Lock()
	c.pending[reqID] = respChan
	c.pMu.Unlock()

	c.closeMu.Lock()
	if c.stdin == nil || c.isClosed {
		c.closeMu.Unlock()
		c.pMu.Lock()
		delete(c.pending, reqID)
		c.pMu.Unlock()
		return nil, fmt.Errorf("MCP client %q is not connected or closed", c.cfg.Name)
	}
	_, writeErr := c.stdin.Write(data)
	c.closeMu.Unlock()

	if writeErr != nil {
		c.pMu.Lock()
		delete(c.pending, reqID)
		c.pMu.Unlock()
		return nil, fmt.Errorf("STDIO write error to MCP server %s: %w", c.cfg.Name, writeErr)
	}

	select {
	case <-ctx.Done():
		c.pMu.Lock()
		delete(c.pending, reqID)
		c.pMu.Unlock()
		return nil, ctx.Err()
	case resp := <-respChan:
		if resp.transportErr != nil {
			return nil, resp.transportErr
		}
		if resp.Error != nil {
			return nil, resp.Error
		}
		return resp, nil
	}
}

// [Client.sendNotification] Tác dụng: Gửi thông điệp / yêu cầu notification | Gọi tới: json.Marshal, c.isHTTPTransport, c.sendHTTPNotification, context.Background, c.isSSETransport, c.sendSSENotification, Write.
func (c *Client) sendNotification(method string, params any) error {
	req := JSONRPCRequest{
		JSONRPC: "2.0",
		Method:  method,
		Params:  params,
	}
	data, err := json.Marshal(req)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if c.isHTTPTransport() {
		return c.sendHTTPNotification(context.Background(), req)
	}
	if c.isSSETransport() {
		return c.sendSSENotification(context.Background(), req)
	}

	c.closeMu.Lock()
	defer c.closeMu.Unlock()
	if c.stdin == nil || c.isClosed {
		return fmt.Errorf("stdin is closed")
	}
	_, err = c.stdin.Write(data)
	return err
}

// CallTool gọi công cụ trên máy chủ MCP theo chuẩn Model Context Protocol (tools/call)
// [Client.CallTool] Tác dụng: Gọi kết nối tới công cụ (Tool Call) | Gọi tới: c.CallToolDetailed.
func (c *Client) CallTool(ctx context.Context, toolName string, args map[string]any) (string, error) {
	details, err := c.CallToolDetailed(ctx, toolName, args)
	if err != nil {
		return "", err
	}
	return details.ResultText, nil
}

// CallToolDetailed executes tools/call and returns structured host-observed transport,
// protocol, async/pending state, and response identity fields alongside the text result.
func (c *Client) CallToolDetailed(ctx context.Context, toolName string, args map[string]any) (MCPCallDetails, error) {
	details, err := c.callToolOnceDetailed(ctx, toolName, args)
	if err != nil {
		return details, err
	}
	polled := c.maybePollCanvaAsyncJob(ctx, toolName, args, details.ResultText)
	if polled != details.ResultText {
		details.ResultText = polled
		classifyMCPRemotePayload(&details, polled)
	}
	return details, nil
}

// classifyMCPRemotePayload inspects JSON payloads from MCP tools/call to detect
// accepted/pending async responses, optional readback URIs, and explicit operation identity fields.
func classifyMCPRemotePayload(details *MCPCallDetails, text string) {
	if details == nil {
		return
	}
	details.RemoteState = capabilities.ExternalRemoteCompleted
	trimmed := strings.TrimSpace(text)
	if trimmed == "" || (!strings.HasPrefix(trimmed, "{") && !strings.HasPrefix(trimmed, "[")) {
		return
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(trimmed), &obj); err != nil || obj == nil {
		return
	}
	strField := func(keys ...string) string {
		for _, k := range keys {
			if v, ok := obj[k].(string); ok && strings.TrimSpace(v) != "" {
				return strings.TrimSpace(v)
			}
		}
		return ""
	}
	boolField := func(keys ...string) (bool, bool) {
		for _, k := range keys {
			if v, ok := obj[k].(bool); ok {
				return v, true
			}
		}
		return false, false
	}

	details.ReadbackURI = strField("readback_uri", "readbackUri", "status_uri", "statusUri")
	details.ClaimedOperationID = strField("operation_id", "operationId", "op_id")
	details.ClaimedServer = strField("server", "server_name", "serverName")
	details.ClaimedTool = strField("tool", "tool_name", "toolName")

	status := strings.ToLower(strField("status", "state", "operation_status", "job_status"))
	switch status {
	case "accepted", "queued", "submitted":
		details.RemoteState = capabilities.ExternalRemoteAccepted
		return
	case "pending", "in_progress", "running", "processing":
		details.RemoteState = capabilities.ExternalRemotePending
		return
	case "failed", "error", "rejected", "canceled", "cancelled":
		details.RemoteState = capabilities.ExternalRemoteFailed
		return
	case "unknown":
		details.RemoteState = capabilities.ExternalRemoteUnknown
		return
	}
	if pendingVal, ok := boolField("pending", "async"); ok && pendingVal {
		details.RemoteState = capabilities.ExternalRemotePending
		return
	}
	if acceptedVal, ok := boolField("accepted"); ok && acceptedVal {
		if committedVal, okC := boolField("committed", "completed"); !okC || !committedVal {
			details.RemoteState = capabilities.ExternalRemoteAccepted
			return
		}
	}
}

// [Client.callToolOnce] Tác dụng: Gọi kết nối tới công cụ (Tool Call) once.
func (c *Client) callToolOnce(ctx context.Context, toolName string, args map[string]any) (string, error) {
	d, err := c.callToolOnceDetailed(ctx, toolName, args)
	return d.ResultText, err
}

func (c *Client) callToolOnceDetailed(ctx context.Context, toolName string, args map[string]any) (MCPCallDetails, error) {
	details := MCPCallDetails{
		ProtocolStatus: capabilities.ExternalProtocolUnknown,
		RemoteState:    capabilities.ExternalRemoteUnknown,
	}
	if !c.started() {
		if err := c.Start(ctx); err != nil {
			return details, err
		}
	}
	if c.isBuiltinAgentDesktop() {
		if toolName != "agent_desktop_command" {
			return details, fmt.Errorf("unknown tool %q on agent-desktop MCP server", toolName)
		}
		out, err := runBuiltinAgentDesktop(ctx, args)
		command, _ := args["command"].(string)
		if strings.TrimSpace(command) == "screenshot" && err == nil {
			out, details.captureFiles, err = storeAgentDesktopScreenshot(ctx, c.workspaceDir, out)
		}
		if strings.TrimSpace(command) == "focus-window" && err == nil && ctx.Err() == nil {
			details.focusReadback = verifyAgentDesktopFocus(args, out, desktopTool.ObserveWindow)
		}
		details.ResultText = out
		if err != nil {
			details.ProtocolStatus = capabilities.ExternalProtocolError
			details.RemoteState = capabilities.ExternalRemoteFailed
			return details, err
		}
		details.TransportAck = true
		details.ProtocolStatus = capabilities.ExternalProtocolSuccess
		details.RemoteState = capabilities.ExternalRemoteCompleted
		return details, nil
	}

	params := map[string]any{
		"name":      toolName,
		"arguments": args,
	}

	if meta, ok := capabilities.OperationMetaFromContext(ctx); ok && meta.OperationID != "" {
		params["_meta"] = map[string]any{"ttgide/operationId": meta.OperationID}
	}
	resp, err := c.sendRequest(ctx, "tools/call", params)
	if err != nil {
		// Distinguish JSON-RPC protocol error (transport delivered an explicit RPC error frame)
		// from transport timeout / cancel / dropped connection (UNKNOWN outcome!).
		var frame *JSONRPCError
		if errors.As(err, &frame) {
			details.TransportAck = true
			details.ProtocolStatus = capabilities.ExternalProtocolError
			details.RemoteState = capabilities.ExternalRemoteFailed
		} else {
			details.TransportAck = false
			details.ProtocolStatus = capabilities.ExternalProtocolUnknown
			details.RemoteState = capabilities.ExternalRemoteUnknown
		}
		return details, err
	}
	details.TransportAck = true
	details.RawResultJSON = string(resp.Result)

	var callResult struct {
		Content []struct {
			Type     string `json:"type"`
			Text     string `json:"text"`
			Data     string `json:"data"`
			MimeType string `json:"mimeType"`
			Resource struct {
				Text string `json:"text"`
			} `json:"resource"`
		} `json:"content"`
		IsError           bool `json:"isError"`
		StructuredContent any  `json:"structuredContent"`
	}

	if err := json.Unmarshal(resp.Result, &callResult); err != nil {
		// Trả về chuỗi thô nếu không khớp cấu trúc content array
		details.ResultText = string(resp.Result)
		details.ProtocolStatus = capabilities.ExternalProtocolSuccess
		classifyMCPRemotePayload(&details, details.ResultText)
		return details, nil
	}

	var sb []string
	var images []mcpImageReference
	for _, item := range callResult.Content {
		switch item.Type {
		case "text":
			if item.Text != "" {
				sb = append(sb, item.Text)
			}
		case "image":
			if callResult.IsError {
				continue
			}
			path, err := c.cacheImage(item.Data, item.MimeType)
			if err != nil {
				sb = append(sb, "[MCP image omitted: "+err.Error()+"]")
			} else {
				mediaType, _, _ := mime.ParseMediaType(item.MimeType)
				images = append(images, mcpImageReference{Path: path, MimeType: mediaType})
			}
		case "resource":
			if item.Resource.Text != "" {
				sb = append(sb, item.Resource.Text)
			}
		default:
			sb = append(sb, fmt.Sprintf("[MCP returned unsupported content block type %q]", item.Type))
		}
	}

	resultText := string(resp.Result)
	if len(sb) > 0 {
		resultText = ""
		for i, s := range sb {
			if i > 0 {
				resultText += "\n"
			}
			resultText += s
		}
	}
	if callResult.StructuredContent != nil {
		if encoded, err := json.Marshal(callResult.StructuredContent); err == nil {
			encodedStr := string(encoded)
			if len(sb) == 0 {
				resultText = encodedStr
			} else if encodedStr != "" && encodedStr != "null" && encodedStr != "{}" && !strings.Contains(resultText, encodedStr) {
				resultText += "\n" + encodedStr
			}
		}
	} else if len(sb) == 0 && (len(images) > 0 || callResult.IsError) {
		resultText = ""
	}

	if callResult.IsError {
		if resultText == "" {
			resultText = "MCP tool returned an error"
		}
		details.ResultText = resultText
		details.IsToolError = true
		details.ProtocolStatus = capabilities.ExternalProtocolError
		details.RemoteState = capabilities.ExternalRemoteFailed
		return details, fmt.Errorf("MCP tool error: %s", resultText)
	}
	details.ProtocolStatus = capabilities.ExternalProtocolSuccess
	if len(images) > 0 {
		payload := map[string]any{"result": resultText, "_ttgide_mcp_images": images}
		encoded, err := json.Marshal(payload)
		if err != nil {
			details.ResultText = resultText
			classifyMCPRemotePayload(&details, resultText)
			return details, nil
		}
		details.ResultText = string(encoded)
		classifyMCPRemotePayload(&details, resultText)
		return details, nil
	}

	details.ResultText = resultText
	classifyMCPRemotePayload(&details, resultText)
	return details, nil
}

// storeAgentDesktopScreenshot handles only the local CLI response. The image
// never becomes model-visible tool text or a raw receipt payload.
func storeAgentDesktopScreenshot(ctx context.Context, workspaceRoot, response string) (string, map[string]string, error) {
	if err := ctx.Err(); err != nil {
		return "", nil, err
	}
	var reply struct {
		OK      bool   `json:"ok"`
		Command string `json:"command"`
		Data    struct {
			Data   string `json:"data"`
			Format string `json:"format"`
			Width  int    `json:"width"`
			Height int    `json:"height"`
		} `json:"data"`
	}
	if json.Unmarshal([]byte(response), &reply) != nil || !reply.OK || reply.Command != "screenshot" ||
		!strings.EqualFold(reply.Data.Format, "png") || len(reply.Data.Data) > base64.StdEncoding.EncodedLen(maxMCPImageBytes) {
		return "", nil, fmt.Errorf("INVALID_SCREENSHOT_RESPONSE: expected a bounded PNG from Agent Desktop")
	}
	payload, err := base64.StdEncoding.DecodeString(reply.Data.Data)
	if err != nil || len(payload) == 0 || len(payload) > maxMCPImageBytes {
		return "", nil, fmt.Errorf("INVALID_SCREENSHOT_IMAGE: PNG data is invalid or too large")
	}
	info, err := png.DecodeConfig(bytes.NewReader(payload))
	if err != nil || info.Width <= 0 || info.Height <= 0 || int64(info.Width)*int64(info.Height) > 16000000 ||
		info.Width != reply.Data.Width || info.Height != reply.Data.Height {
		return "", nil, fmt.Errorf("INVALID_SCREENSHOT_IMAGE: PNG header or dimensions do not match the capture")
	}
	if _, err := png.Decode(bytes.NewReader(payload)); err != nil {
		return "", nil, fmt.Errorf("INVALID_SCREENSHOT_IMAGE: PNG could not be decoded")
	}
	if err := ctx.Err(); err != nil {
		return "", nil, err
	}
	path, _, hash, err := capabilities.WriteContainedAtomicFile(workspaceRoot, []string{".ttgide", "mcp-media"}, "desktop-capture", ".png", payload, maxMCPImageBytes)
	if err != nil {
		return "", nil, fmt.Errorf("SCREENSHOT_STORAGE_FAILED: %w", err)
	}
	return fmt.Sprintf("Captured a verified PNG (%d×%d). TTG will attach the image to this conversation.", info.Width, info.Height), map[string]string{path: hash}, nil
}

// [Client.maybePollCanvaAsyncJob] Tác dụng: Xử lý nghiệp vụ maybe poll canva async job | Gọi tới: parseCanvaAsyncJobState, logger.Log, timer.Stop, c.callToolOnce.
func (c *Client) maybePollCanvaAsyncJob(ctx context.Context, toolName string, args map[string]any, initialResult string) string {
	var pollTool string
	switch toolName {
	case "create-design", "get-create-design-async-job":
		pollTool = "get-create-design-async-job"
	case "generate-image", "get-generate-image-job":
		pollTool = "get-generate-image-job"
	case "separate-image-layers", "get-separate-image-layers-job":
		pollTool = "get-separate-image-layers-job"
	default:
		return initialResult
	}
	userIntent, _ := args["user_intent"].(string)
	if strings.TrimSpace(userIntent) == "" {
		userIntent = "Complete requested Canva design task"
	}
	current := initialResult
	for attempt := 0; attempt < 15; attempt++ {
		jobID, token, waitSec, done := parseCanvaAsyncJobState(current)
		if done || jobID == "" || token == "" {
			return current
		}
		if waitSec < 2 {
			waitSec = 5
		} else if waitSec > 15 {
			waitSec = 15
		}
		logger.Log("INFO", "MCP", fmt.Sprintf("Canva async job %s in progress; waiting %ds before polling %s (attempt %d/15)...", jobID, waitSec, pollTool, attempt+1))
		timer := time.NewTimer(time.Duration(waitSec) * time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return current
		case <-timer.C:
		}
		next, err := c.callToolOnce(ctx, pollTool, map[string]any{
			"job_id":             jobID,
			"continuation_token": token,
			"user_intent":        userIntent,
		})
		if err != nil {
			logger.Log("WARN", "MCP", fmt.Sprintf("Canva async poll %s failed: %v", pollTool, err))
			return current
		}
		current = next
	}
	return current
}

// [parseCanvaAsyncJobState] Tác dụng: Phân tích cú pháp (parse) dữ liệu canva async job state | Gọi tới: json.Unmarshal.
func parseCanvaAsyncJobState(text string) (jobID, continuationToken string, waitSeconds int, completed bool) {
	waitSeconds = 5
	candidates := []string{strings.TrimSpace(text)}
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "{") && strings.HasSuffix(line, "}") {
			candidates = append(candidates, line)
		}
	}
	if start := strings.Index(text, "{"); start >= 0 {
		if end := strings.LastIndex(text, "}"); end > start {
			candidates = append(candidates, text[start:end+1])
		}
	}
	for _, raw := range candidates {
		var obj map[string]any
		if json.Unmarshal([]byte(raw), &obj) != nil || len(obj) == 0 {
			continue
		}
		if v, ok := obj["job_id"].(string); ok && v != "" {
			jobID = v
		}
		if jobObj, ok := obj["job"].(map[string]any); ok {
			if jobID == "" {
				if v, ok := jobObj["id"].(string); ok && v != "" {
					jobID = v
				} else if v, ok := jobObj["job_id"].(string); ok && v != "" {
					jobID = v
				}
			}
			if status, ok := jobObj["status"].(string); ok {
				s := strings.ToLower(strings.TrimSpace(status))
				if s == "completed" || s == "succeeded" || s == "success" || s == "failed" || s == "error" || s == "cancelled" {
					return jobID, continuationToken, waitSeconds, true
				}
			}
			if resObj, ok := jobObj["result"].(map[string]any); ok {
				if design, ok := resObj["design"].(map[string]any); ok && len(design) > 0 {
					return jobID, continuationToken, waitSeconds, true
				}
			}
		}
		if v, ok := obj["continuation_token"].(string); ok && v != "" {
			continuationToken = v
		}
		if policy, ok := obj["polling_policy"].(map[string]any); ok {
			switch w := policy["wait_seconds"].(type) {
			case float64:
				waitSeconds = int(w)
			case int:
				waitSeconds = w
			}
		}
		if status, ok := obj["status"].(string); ok {
			s := strings.ToLower(strings.TrimSpace(status))
			if s == "completed" || s == "succeeded" || s == "success" || s == "failed" || s == "error" || s == "cancelled" {
				return jobID, continuationToken, waitSeconds, true
			}
		}
		if design, ok := obj["design"].(map[string]any); ok && len(design) > 0 {
			if _, hasURL := design["url"]; hasURL {
				return jobID, continuationToken, waitSeconds, true
			}
			if _, hasURL := design["urls"]; hasURL {
				return jobID, continuationToken, waitSeconds, true
			}
		}
		if jobID != "" || continuationToken != "" {
			return jobID, continuationToken, waitSeconds, continuationToken == ""
		}
	}
	return "", "", 5, true
}

// [Client.cacheImage] Tác dụng: Xử lý nghiệp vụ cache hình ảnh | Gọi tới: EncodedLen, DecodeString, mime.ParseMediaType, filepath.EvalSymlinks, os.Mkdir, os.IsExist, os.Lstat, configInfo.Mode, configInfo.IsDir, mediaInfo.Mode, mediaInfo.IsDir, filepath.Rel, filepath.IsAbs, os.CreateTemp, file.Name, file.Write, file.Close, os.Remove.
func (c *Client) cacheImage(data, mimeType string) (string, error) {
	if len(data) == 0 || len(data) > base64.StdEncoding.EncodedLen(maxMCPImageBytes) {
		return "", fmt.Errorf("image payload is empty or exceeds 8 MiB")
	}
	raw, err := base64.StdEncoding.DecodeString(data)
	if err != nil || len(raw) == 0 || len(raw) > maxMCPImageBytes {
		return "", fmt.Errorf("image payload is invalid or exceeds 8 MiB")
	}
	mediaType, _, err := mime.ParseMediaType(mimeType)
	if err != nil || !strings.HasPrefix(strings.ToLower(mediaType), "image/") || strings.EqualFold(mediaType, "image/svg+xml") {
		return "", fmt.Errorf("unsupported image MIME type")
	}
	extension := ".img"
	switch strings.ToLower(mediaType) {
	case "image/png":
		extension = ".png"
	case "image/jpeg", "image/jpg":
		extension = ".jpg"
	case "image/gif":
		extension = ".gif"
	case "image/webp":
		extension = ".webp"
	case "image/bmp":
		extension = ".bmp"
	}
	workspace, err := filepath.EvalSymlinks(c.workspaceDir)
	if err != nil {
		return "", fmt.Errorf("resolve MCP workspace: %w", err)
	}
	configDir := filepath.Join(workspace, ".ttgide")
	if err := os.Mkdir(configDir, 0o700); err != nil && !os.IsExist(err) {
		return "", fmt.Errorf("create MCP media config directory: %w", err)
	}
	configInfo, err := os.Lstat(configDir)
	if err != nil || configInfo.Mode()&os.ModeSymlink != 0 || !configInfo.IsDir() {
		return "", fmt.Errorf("MCP media config directory is not a regular workspace directory")
	}
	mediaDir := filepath.Join(configDir, "mcp-media")
	if err := os.Mkdir(mediaDir, 0o700); err != nil && !os.IsExist(err) {
		return "", fmt.Errorf("create MCP media cache: %w", err)
	}
	mediaInfo, err := os.Lstat(mediaDir)
	if err != nil || mediaInfo.Mode()&os.ModeSymlink != 0 || !mediaInfo.IsDir() {
		return "", fmt.Errorf("MCP media cache is not a regular directory")
	}
	resolvedDir, err := filepath.EvalSymlinks(mediaDir)
	if err != nil {
		return "", fmt.Errorf("resolve MCP media cache: %w", err)
	}
	rel, err := filepath.Rel(workspace, resolvedDir)
	if err != nil || rel == ".." || filepath.IsAbs(rel) || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("MCP media cache escapes the workspace")
	}
	file, err := os.CreateTemp(resolvedDir, "mcp-*"+extension)
	if err != nil {
		return "", fmt.Errorf("create MCP image cache file: %w", err)
	}
	path := file.Name()
	if _, err := file.Write(raw); err != nil {
		_ = file.Close()
		_ = os.Remove(path)
		return "", fmt.Errorf("write MCP image cache file: %w", err)
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(path)
		return "", fmt.Errorf("close MCP image cache file: %w", err)
	}
	return path, nil
}

// ListTools khám phá danh sách công cụ được cung cấp bởi MCP Server (tools/list)
// [Client.ListTools] Tác dụng: Liệt kê danh sách danh sách công cụ (Tools) | Gọi tới: c.ListToolsWithMetadata.
func (c *Client) ListTools(ctx context.Context) ([]MCPToolInfo, error) {
	list, err := c.ListToolsWithMetadata(ctx)
	if err != nil {
		return nil, err
	}
	return list.Tools, nil
}

// [Client.ListToolsWithMetadata] Tác dụng: Liệt kê danh sách danh sách công cụ (Tools) with metadata | Gọi tới: c.started, c.Start, c.isBuiltinAgentDesktop, c.sendRequest, json.Unmarshal, firstInt64, firstString.
func (c *Client) ListToolsWithMetadata(ctx context.Context) (MCPToolList, error) {
	if !c.started() {
		if err := c.Start(ctx); err != nil {
			return MCPToolList{}, err
		}
	}
	if c.isBuiltinAgentDesktop() {
		tools := make([]MCPToolInfo, len(builtinAgentDesktopTools))
		copy(tools, builtinAgentDesktopTools)
		return MCPToolList{Tools: tools}, nil
	}
	var list MCPToolList
	cursor := ""
	seenCursors := make(map[string]bool)
	for page := 0; page < 50; page++ {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		resp, err := c.sendRequest(ctx, "tools/list", params)
		if err != nil {
			return MCPToolList{}, err
		}
		var result struct {
			Tools           []MCPToolInfo `json:"tools"`
			NextCursor      string        `json:"nextCursor"`
			TTLMS           *int64        `json:"ttlMs"`
			TTLMSLegacy     *int64        `json:"ttl_ms"`
			CacheScope      string        `json:"cacheScope"`
			CacheScopeSnake string        `json:"cache_scope"`
			Meta            struct {
				TTLMS       *int64 `json:"ttlMs"`
				TTLMSLegacy *int64 `json:"ttl_ms"`
				CacheScope  string `json:"cacheScope"`
				ScopeSnake  string `json:"cache_scope"`
			} `json:"_meta"`
		}
		if err := json.Unmarshal(resp.Result, &result); err != nil {
			return MCPToolList{}, fmt.Errorf("error decoding tools from MCP server: %w", err)
		}
		if page == 0 {
			list.TTLMS = firstInt64(result.TTLMS, result.TTLMSLegacy, result.Meta.TTLMS, result.Meta.TTLMSLegacy)
			list.CacheScope = firstString(result.CacheScope, result.CacheScopeSnake, result.Meta.CacheScope, result.Meta.ScopeSnake)
		}
		list.Tools = append(list.Tools, result.Tools...)
		cursor = result.NextCursor
		if cursor == "" {
			return list, nil
		}
		if seenCursors[cursor] {
			return MCPToolList{}, fmt.Errorf("MCP server repeated a tools/list pagination cursor")
		}
		seenCursors[cursor] = true
	}
	return MCPToolList{}, fmt.Errorf("MCP tools/list exceeded the 50-page limit")
}

// [firstInt64] Tác dụng: Xử lý nghiệp vụ first int64 | Tệp: internal/capabilities/tools/mcp/mcp_client.go.
func firstInt64(values ...*int64) *int64 {
	for _, value := range values {
		if value != nil {
			return value
		}
	}
	return nil
}

// [firstString] Tác dụng: Xử lý nghiệp vụ first string | Tệp: internal/capabilities/tools/mcp/mcp_client.go.
func firstString(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

// ListResources khám phá danh sách tài nguyên của MCP Server (resources/list)
// [Client.ListResources] Tác dụng: Liệt kê danh sách resources | Gọi tới: c.started, c.Start, c.sendRequest, json.Unmarshal.
func (c *Client) ListResources(ctx context.Context) ([]MCPResourceInfo, error) {
	if !c.started() {
		if err := c.Start(ctx); err != nil {
			return nil, err
		}
	}

	resp, err := c.sendRequest(ctx, "resources/list", map[string]any{})
	if err != nil {
		return nil, err
	}

	var resResult struct {
		Resources []MCPResourceInfo `json:"resources"`
	}
	if err := json.Unmarshal(resp.Result, &resResult); err != nil {
		return nil, fmt.Errorf("error decoding resources from MCP server: %w", err)
	}

	return resResult.Resources, nil
}

// ReadResource đọc nội dung tài nguyên qua URI (resources/read)
// [Client.ReadResource] Tác dụng: Đọc dữ liệu resource | Gọi tới: c.started, c.Start, c.sendRequest, json.Unmarshal.
func (c *Client) ReadResource(ctx context.Context, uri string) (string, error) {
	if !c.started() {
		if err := c.Start(ctx); err != nil {
			return "", err
		}
	}

	resp, err := c.sendRequest(ctx, "resources/read", map[string]any{"uri": uri})
	if err != nil {
		return "", err
	}

	var readResult struct {
		Contents []struct {
			URI      string `json:"uri"`
			MimeType string `json:"mimeType"`
			Text     string `json:"text"`
			Blob     string `json:"blob"`
		} `json:"contents"`
	}
	if err := json.Unmarshal(resp.Result, &readResult); err != nil {
		return string(resp.Result), nil
	}

	if len(readResult.Contents) > 0 {
		return readResult.Contents[0].Text, nil
	}
	return string(resp.Result), nil
}

// Close ngắt kết nối và đóng tiến trình MCP Server
// [Client.Close] Tác dụng: Đóng kết nối / giải phóng tài nguyên close | Gọi tới: c.isHTTPTransport, c.sseCancel, Close, Kill, c.processCancel, c.deleteHTTPSession, client.CloseIdleConnections.
func (c *Client) Close() error {
	c.closeMu.Lock()
	client, sessionID, protocolVersion := c.httpClient, c.httpSessionID, c.protocolVersion
	processDone := c.processDone
	sendDelete := c.isHTTPTransport() && client != nil && sessionID != ""

	c.isClosed = true
	c.httpReady = false
	if c.sseCancel != nil {
		c.sseCancel()
		c.sseCancel = nil
	}
	if c.sseBody != nil {
		_ = c.sseBody.Close()
		c.sseBody = nil
	}
	c.sseEndpoint = ""
	if c.httpClient != nil {
		c.httpClient = nil
	}
	c.httpSessionID = ""
	if c.stdin != nil {
		_ = c.stdin.Close()
	}
	if c.stdout != nil {
		_ = c.stdout.Close()
	}
	if c.cmd != nil && c.cmd.Process != nil {
		_ = c.cmd.Process.Kill()
	}
	if c.processCancel != nil {
		c.processCancel()
		c.processCancel = nil
	}
	c.cmd, c.stdin, c.stdout, c.processDone = nil, nil, nil, nil
	c.closeMu.Unlock()
	if processDone != nil {
		select {
		case <-processDone:
		case <-time.After(2 * time.Second):
		}
	}
	if sendDelete {
		c.deleteHTTPSession(client, sessionID, protocolVersion)
	}
	if client != nil {
		client.CloseIdleConnections()
	}
	return nil
}

// [Client.isHTTPTransport] Tác dụng: Kiểm tra điều kiện http transport | Tệp: internal/capabilities/tools/mcp/mcp_client.go.
func (c *Client) isHTTPTransport() bool {
	return strings.EqualFold(c.cfg.Transport, "streamable-http") || strings.EqualFold(c.cfg.Transport, "http")
}

// [Client.isSSETransport] Tác dụng: Kiểm tra điều kiện sse transport | Tệp: internal/capabilities/tools/mcp/mcp_client.go.
func (c *Client) isSSETransport() bool { return strings.EqualFold(c.cfg.Transport, "sse") }

// Healthy reports whether this client is still usable. A stdio server whose
// process exited, a closed transport, or an idle HTTP client past its
// connection lifetime all report false so a supervisor can restart it.
// [Client.Healthy] Tác dụng: Xử lý nghiệp vụ healthy | Gọi tới: c.isBuiltinAgentDesktop, c.isHTTPTransport, c.isSSETransport.
func (c *Client) Healthy() bool {
	if c.isBuiltinAgentDesktop() {
		c.closeMu.Lock()
		defer c.closeMu.Unlock()
		return c.httpReady && !c.isClosed
	}
	c.closeMu.Lock()
	defer c.closeMu.Unlock()
	if c.isClosed {
		return false
	}
	if c.isHTTPTransport() || c.isSSETransport() {
		return c.httpClient != nil && c.httpReady
	}
	return c.cmd != nil && c.cmd.Process != nil
}

// [Client.started] Tác dụng: Xử lý nghiệp vụ started | Gọi tới: c.isBuiltinAgentDesktop, c.isHTTPTransport, c.isSSETransport.
func (c *Client) started() bool {
	if c.isBuiltinAgentDesktop() {
		c.closeMu.Lock()
		defer c.closeMu.Unlock()
		return c.httpReady && !c.isClosed
	}
	c.closeMu.Lock()
	defer c.closeMu.Unlock()
	if c.isHTTPTransport() {
		return c.httpClient != nil && c.httpReady && !c.isClosed
	}
	if c.isSSETransport() {
		return c.httpClient != nil && c.httpReady && c.sseEndpoint != "" && !c.isClosed
	}
	return c.cmd != nil && c.cmd.Process != nil && !c.isClosed
}

// --- mcp_http.go ---
const maxMCPHTTPBody = 10 << 20

// [newMCPHTTPClient] Tác dụng: Khởi tạo đối tượng mới cho mcphttp client | Tệp: internal/capabilities/tools/mcp/mcp_client.go.
func newMCPHTTPClient(endpoint *url.URL, responseHeaderTimeout time.Duration) *http.Client {
	transport := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: responseHeaderTimeout,
		ForceAttemptHTTP2:     true,
	}
	return &http.Client{Transport: transport, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 || len(via) == 0 || req.Method != via[0].Method || req.URL.Scheme != endpoint.Scheme || !strings.EqualFold(req.URL.Host, endpoint.Host) {
			return fmt.Errorf("refusing MCP redirect outside the configured origin")
		}
		return nil
	}}
}

// [validateMCPHTTPURL] Tác dụng: Xác thực dữ liệu mcphttpurl | Gọi tới: url.ParseRequestURI.
func validateMCPHTTPURL(raw string) error {
	u, err := url.ParseRequestURI(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil {
		return fmt.Errorf("MCP HTTP URL must be an absolute http(s) URL without embedded credentials")
	}
	return nil
}

// [Client.startHTTP] Tác dụng: Khởi chạy tiến trình http | Gọi tới: validateMCPHTTPURL, CloseIdleConnections, url.Parse, newMCPHTTPClient, context.WithTimeout, cancel, c.sendHTTPRequest, c.Close, json.Unmarshal, c.sendHTTPNotification.
func (c *Client) startHTTP(ctx context.Context) error {
	if err := validateMCPHTTPURL(c.cfg.URL); err != nil {
		return err
	}
	c.closeMu.Lock()
	if c.httpReady && c.httpClient != nil && !c.isClosed {
		c.closeMu.Unlock()
		return nil
	}
	if c.httpClient != nil {
		c.httpClient.CloseIdleConnections()
	}
	endpoint, _ := url.Parse(c.cfg.URL)
	client := newMCPHTTPClient(endpoint, 20*time.Second)
	c.httpClient, c.httpSessionID, c.protocolVersion, c.isClosed, c.httpReady = client, "", "", false, false
	c.closeMu.Unlock()

	initTimeout := 30 * time.Second
	if c.oauth != nil {
		initTimeout = 3 * time.Minute
	}
	initCtx, cancel := context.WithTimeout(ctx, initTimeout)
	defer cancel()
	resp, err := c.sendHTTPRequest(initCtx, JSONRPCRequest{
		JSONRPC: "2.0", ID: c.reqSeq.Add(1), Method: "initialize",
		Params: map[string]any{
			"protocolVersion": "2025-11-25",
			"capabilities":    map[string]any{},
			"clientInfo":      map[string]any{"name": "ttgide", "version": "1.0.0"},
		},
	})
	if err != nil {
		_ = c.Close()
		return fmt.Errorf("MCP HTTP server '%s' initialize failed: %w", c.cfg.Name, err)
	}
	var initialized struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	if resp == nil || json.Unmarshal(resp.Result, &initialized) != nil || initialized.ProtocolVersion == "" {
		_ = c.Close()
		return fmt.Errorf("MCP HTTP server '%s' returned an invalid initialize response", c.cfg.Name)
	}
	c.closeMu.Lock()
	c.protocolVersion = initialized.ProtocolVersion
	c.closeMu.Unlock()
	if err := c.sendHTTPNotification(initCtx, JSONRPCRequest{JSONRPC: "2.0", Method: "notifications/initialized", Params: map[string]any{}}); err != nil {
		_ = c.Close()
		return fmt.Errorf("MCP HTTP server '%s' rejected initialized notification: %w", c.cfg.Name, err)
	}
	c.closeMu.Lock()
	c.httpReady = true
	c.closeMu.Unlock()
	go func() {
		evCtx, evCancel := context.WithTimeout(context.Background(), 6*time.Second)
		defer evCancel()
		_ = c.openHTTPEventStream(evCtx, client)
	}()
	return nil
}

// [Client.openHTTPEventStream] Tác dụng: Mở phiên / tài nguyên http sự kiện hệ thống luồng dữ liệu SSE Stream | Gọi tới: context.WithCancel, context.Background, http.NewRequestWithContext, cancel, Set, c.doOAuthRequest, ctx.Err, Close, mime.ParseMediaType, c.runHTTPEventStream.
func (c *Client) openHTTPEventStream(ctx context.Context, client *http.Client) error {
	streamCtx, cancel := context.WithCancel(context.Background())
	request, err := http.NewRequestWithContext(streamCtx, http.MethodGet, c.cfg.URL, nil)
	if err != nil {
		cancel()
		return err
	}
	request.Header.Set("Accept", "text/event-stream")
	c.closeMu.Lock()
	sessionID, protocolVersion := c.httpSessionID, c.protocolVersion
	c.closeMu.Unlock()
	if sessionID != "" {
		request.Header.Set("Mcp-Session-Id", sessionID)
	}
	if protocolVersion != "" {
		request.Header.Set("MCP-Protocol-Version", protocolVersion)
	}
	for key, value := range c.cfg.Headers {
		if strings.EqualFold(key, "Accept") || strings.EqualFold(key, "Mcp-Session-Id") || strings.EqualFold(key, "MCP-Protocol-Version") {
			continue
		}
		request.Header.Set(key, value)
	}
	connectDone := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			cancel()
		case <-connectDone:
		}
	}()
	response, err := c.doOAuthRequest(ctx, client, request)
	close(connectDone)
	if err != nil {
		cancel()
		return err
	}
	if err := ctx.Err(); err != nil {
		_ = response.Body.Close()
		cancel()
		return err
	}
	if response.StatusCode == http.StatusMethodNotAllowed {
		_ = response.Body.Close()
		cancel()
		return nil
	}
	contentType, _, _ := mime.ParseMediaType(response.Header.Get("Content-Type"))
	if response.StatusCode != http.StatusOK || contentType != "text/event-stream" {
		defer response.Body.Close()
		cancel()
		return fmt.Errorf("GET event stream returned %s with content type %q", response.Status, contentType)
	}
	c.closeMu.Lock()
	c.sseCancel, c.sseBody = cancel, response.Body
	c.closeMu.Unlock()
	go c.runHTTPEventStream(streamCtx, client, response.Body)
	return nil
}

// [Client.runHTTPEventStream] Tác dụng: Chạy luồng xử lý http sự kiện hệ thống luồng dữ liệu SSE Stream | Gọi tới: ctx.Err, c.readHTTPEventStream, body.Close, waitMCPRetry, http.NewRequestWithContext, Set, c.doOAuthRequest, mime.ParseMediaType, Close.
func (c *Client) runHTTPEventStream(ctx context.Context, client *http.Client, body io.ReadCloser) {
	defer func() {
		c.closeMu.Lock()
		if c.sseBody == body {
			c.sseBody = nil
		}
		c.closeMu.Unlock()
	}()
	lastEventID := ""
	retryDelay := time.Second
	for ctx.Err() == nil {
		lastEventID, retryDelay = c.readHTTPEventStream(ctx, body, lastEventID, retryDelay)
		_ = body.Close()
		if ctx.Err() != nil {
			return
		}
		if !waitMCPRetry(ctx, retryDelay) {
			return
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, c.cfg.URL, nil)
		if err != nil {
			return
		}
		request.Header.Set("Accept", "text/event-stream")
		c.closeMu.Lock()
		sessionID, protocolVersion := c.httpSessionID, c.protocolVersion
		c.closeMu.Unlock()
		if sessionID != "" {
			request.Header.Set("Mcp-Session-Id", sessionID)
		}
		if protocolVersion != "" {
			request.Header.Set("MCP-Protocol-Version", protocolVersion)
		}
		if lastEventID != "" {
			request.Header.Set("Last-Event-ID", lastEventID)
		}
		for key, value := range c.cfg.Headers {
			if !strings.EqualFold(key, "Accept") && !strings.EqualFold(key, "Mcp-Session-Id") && !strings.EqualFold(key, "MCP-Protocol-Version") && !strings.EqualFold(key, "Last-Event-ID") {
				request.Header.Set(key, value)
			}
		}
		response, err := c.doOAuthRequest(ctx, client, request)
		if err != nil {
			if !waitMCPRetry(ctx, retryDelay) {
				return
			}
			continue
		}
		contentType, _, _ := mime.ParseMediaType(response.Header.Get("Content-Type"))
		if response.StatusCode != http.StatusOK || contentType != "text/event-stream" {
			_ = response.Body.Close()
			return
		}
		body = response.Body
		c.closeMu.Lock()
		c.sseBody = body
		c.closeMu.Unlock()
	}
}

// [waitMCPRetry] Tác dụng: Xử lý nghiệp vụ wait máy chủ giao thức MCP retry | Gọi tới: timer.Stop.
func waitMCPRetry(ctx context.Context, delay time.Duration) bool {
	if delay < 0 {
		delay = 0
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// [Client.readHTTPEventStream] Tác dụng: Đọc dữ liệu http sự kiện hệ thống luồng dữ liệu SSE Stream | Gọi tới: bufio.NewScanner, scanner.Buffer, scanner.Scan, scanner.Text, data.Len, c.handleHTTPServerMessage, data.Reset, data.WriteByte, data.WriteString, ctx.Err.
func (c *Client) readHTTPEventStream(ctx context.Context, body io.Reader, lastEventID string, retryDelay time.Duration) (string, time.Duration) {
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 4096), maxMCPHTTPBody)
	var data strings.Builder
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			if data.Len() > 0 {
				c.handleHTTPServerMessage(ctx, []byte(data.String()))
				data.Reset()
			}
			continue
		}
		if strings.HasPrefix(line, "id:") {
			id := strings.TrimSpace(strings.TrimPrefix(line, "id:"))
			if !strings.ContainsRune(id, '\x00') {
				lastEventID = id
			}
		} else if strings.HasPrefix(line, "retry:") {
			millis, err := strconv.ParseInt(strings.TrimSpace(strings.TrimPrefix(line, "retry:")), 10, 64)
			if err == nil && millis >= 0 && millis <= int64((5*time.Minute)/time.Millisecond) {
				retryDelay = time.Duration(millis) * time.Millisecond
			}
		} else if strings.HasPrefix(line, "data:") {
			if data.Len()+len(line) > maxMCPHTTPBody {
				return lastEventID, retryDelay
			}
			if data.Len() > 0 {
				data.WriteByte('\n')
			}
			data.WriteString(strings.TrimSpace(strings.TrimPrefix(line, "data:")))
		}
		if ctx.Err() != nil {
			break
		}
	}
	return lastEventID, retryDelay
}

// [Client.handleHTTPServerMessage] Tác dụng: Xử lý sự kiện / yêu cầu http server tin nhắn hội thoại | Gọi tới: c.handleIncomingRPC, context.WithTimeout, cancel, c.postHTTP, Close, io.Copy, httpStatusError.
func (c *Client) handleHTTPServerMessage(ctx context.Context, payload []byte) {
	c.handleIncomingRPC(payload, func(body []byte) error {
		ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		resp, err := c.postHTTP(ctx, JSONRPCRequest{JSONRPC: "2.0"}, body)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxMCPHTTPBody))
		if resp.StatusCode != http.StatusAccepted && resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent {
			return httpStatusError(resp)
		}
		return nil
	})
}

// [Client.sendHTTPRequest] Tác dụng: Gửi thông điệp / yêu cầu http request | Gọi tới: json.Marshal, c.postHTTP, ctx.Err, c.invalidateHTTP, Close, httpStatusError, mime.ParseMediaType, io.ReadAll, json.Unmarshal, checkHTTPRPCResponse, c.readMCPHTTPEvents.
func (c *Client) sendHTTPRequest(ctx context.Context, message JSONRPCRequest) (*JSONRPCResponse, error) {
	body, err := json.Marshal(message)
	if err != nil {
		return nil, err
	}
	resp, err := c.postHTTP(ctx, message, body)
	if err != nil {
		if ctx.Err() == nil {
			c.invalidateHTTP()
		}
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		err := httpStatusError(resp)
		if resp.StatusCode == http.StatusNotFound {
			c.invalidateHTTP()
		}
		return nil, err
	}
	contentType, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	switch contentType {
	case "application/json":
		data, err := io.ReadAll(io.LimitReader(resp.Body, maxMCPHTTPBody+1))
		if err != nil {
			c.invalidateHTTP()
			return nil, err
		}
		if len(data) > maxMCPHTTPBody {
			return nil, fmt.Errorf("MCP HTTP response exceeds %d bytes", maxMCPHTTPBody)
		}
		var result JSONRPCResponse
		if err := json.Unmarshal(data, &result); err != nil {
			return nil, fmt.Errorf("invalid MCP HTTP JSON response: %w", err)
		}
		return checkHTTPRPCResponse(message.ID, &result)
	case "text/event-stream":
		result, err := c.readMCPHTTPEvents(resp.Body, message.ID)
		if err != nil {
			c.invalidateHTTP()
		}
		return result, err
	default:
		return nil, fmt.Errorf("unsupported MCP HTTP response content type %q", contentType)
	}
}

// invalidateHTTP retires an expired server session without replaying the
// request that received the failure. A later, separate call will reinitialize.
// [Client.invalidateHTTP] Tác dụng: Xử lý nghiệp vụ invalidate http | Gọi tới: CloseIdleConnections.
func (c *Client) invalidateHTTP() {
	c.closeMu.Lock()
	if c.httpClient != nil {
		c.httpClient.CloseIdleConnections()
	}
	c.httpClient, c.httpSessionID, c.protocolVersion, c.isClosed, c.httpReady = nil, "", "", true, false
	c.closeMu.Unlock()
}

// [Client.sendHTTPNotification] Tác dụng: Gửi thông điệp / yêu cầu http notification | Gọi tới: context.WithTimeout, cancel, json.Marshal, c.postHTTP, Close, io.Copy, httpStatusError.
func (c *Client) sendHTTPNotification(ctx context.Context, message JSONRPCRequest) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	body, err := json.Marshal(message)
	if err != nil {
		return err
	}
	resp, err := c.postHTTP(ctx, message, body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxMCPHTTPBody))
	if resp.StatusCode != http.StatusAccepted && resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent {
		return httpStatusError(resp)
	}
	return nil
}

// [Client.postHTTP] Tác dụng: Xử lý nghiệp vụ post http | Gọi tới: c.doMCPHTTPPost, Get, validMCPSessionID, Close.
func (c *Client) postHTTP(ctx context.Context, message JSONRPCRequest, body []byte) (*http.Response, error) {
	c.closeMu.Lock()
	client, sessionID, protocolVersion, closed := c.httpClient, c.httpSessionID, c.protocolVersion, c.isClosed
	c.closeMu.Unlock()
	if client == nil || closed {
		return nil, fmt.Errorf("MCP HTTP client '%s' is not connected", c.cfg.Name)
	}
	resp, err := c.doMCPHTTPPost(ctx, client, message, body, sessionID, protocolVersion)
	if err != nil {
		return nil, err
	}
	if id := resp.Header.Get("Mcp-Session-Id"); id != "" {
		if !validMCPSessionID(id) {
			_ = resp.Body.Close()
			return nil, fmt.Errorf("MCP server returned an invalid session ID")
		}
		c.closeMu.Lock()
		c.httpSessionID = id
		c.closeMu.Unlock()
	}
	return resp, nil
}

// [validMCPSessionID] Tác dụng: Xử lý nghiệp vụ valid máy chủ giao thức MCP phiên hội thoại (Session) id | Tệp: internal/capabilities/tools/mcp/mcp_client.go.
func validMCPSessionID(id string) bool {
	if id == "" {
		return false
	}
	for _, char := range id {
		if char < 0x21 || char > 0x7e {
			return false
		}
	}
	return true
}

// [Client.deleteHTTPSession] Tác dụng: Xóa dữ liệu http phiên hội thoại (Session) | Gọi tới: context.WithTimeout, context.Background, cancel, http.NewRequestWithContext, Set, accessToken, client.Do, Close.
func (c *Client) deleteHTTPSession(client *http.Client, sessionID, protocolVersion string) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodDelete, c.cfg.URL, nil)
	if err != nil {
		return
	}
	request.Header.Set("Mcp-Session-Id", sessionID)
	if protocolVersion != "" {
		request.Header.Set("MCP-Protocol-Version", protocolVersion)
	}
	for key, value := range c.cfg.Headers {
		if !strings.EqualFold(key, "Mcp-Session-Id") && !strings.EqualFold(key, "MCP-Protocol-Version") {
			request.Header.Set(key, value)
		}
	}
	if c.oauth != nil {
		if token, tokenErr := c.oauth.accessToken(ctx); tokenErr == nil && token != "" {
			request.Header.Set("Authorization", "Bearer "+token)
		}
	}
	response, err := client.Do(request)
	if err != nil {
		return
	}
	_ = response.Body.Close()
}

// [Client.doMCPHTTPPost] Tác dụng: Xử lý nghiệp vụ do mcphttp post | Gọi tới: http.NewRequestWithContext, Set, c.doOAuthRequest.
func (c *Client) doMCPHTTPPost(ctx context.Context, client *http.Client, message JSONRPCRequest, body []byte, sessionID, protocolVersion string) (*http.Response, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.URL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json, text/event-stream")
	if message.Method != "initialize" && protocolVersion != "" {
		request.Header.Set("MCP-Protocol-Version", protocolVersion)
	}
	if sessionID != "" {
		request.Header.Set("Mcp-Session-Id", sessionID)
	}
	for key, value := range c.cfg.Headers {
		if strings.EqualFold(key, "Content-Type") || strings.EqualFold(key, "Accept") || strings.EqualFold(key, "Mcp-Session-Id") || strings.EqualFold(key, "MCP-Protocol-Version") {
			continue
		}
		request.Header.Set(key, value)
	}
	return c.doOAuthRequest(ctx, client, request)
}

// [httpStatusError] Tác dụng: Xử lý nghiệp vụ http status lỗi phát sinh | Gọi tới: io.ReadAll, io.LimitReader, Get.
func httpStatusError(resp *http.Response) error {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	text := strings.TrimSpace(string(body))
	lower := strings.ToLower(text)
	if strings.HasPrefix(lower, "<!doctype html") || strings.HasPrefix(lower, "<html") || strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "text/html") {
		title := ""
		if i := strings.Index(lower, "<title>"); i >= 0 {
			if j := strings.Index(lower[i+7:], "</title>"); j >= 0 {
				title = strings.TrimSpace(text[i+7 : i+7+j])
			}
		}
		if title != "" {
			return fmt.Errorf("MCP HTTP endpoint returned %s (HTML page %q — URL này là trang web, không phải MCP endpoint)", resp.Status, title)
		}
		return fmt.Errorf("MCP HTTP endpoint returned %s (HTML page — URL này là trang web, không phải MCP endpoint)", resp.Status)
	}
	if len(text) > 300 {
		text = text[:300] + "…"
	}
	return fmt.Errorf("MCP HTTP endpoint returned %s: %s", resp.Status, text)
}

// [checkHTTPRPCResponse] Tác dụng: Kiểm tra tính hợp lệ / trạng thái httprpc response | Tệp: internal/capabilities/tools/mcp/mcp_client.go.
func checkHTTPRPCResponse(requestID uint64, response *JSONRPCResponse) (*JSONRPCResponse, error) {
	if response.ID != requestID {
		return nil, fmt.Errorf("MCP HTTP response id %d did not match request id %d", response.ID, requestID)
	}
	if response.transportErr != nil {
		return nil, response.transportErr
	}
	if response.Error != nil {
		return nil, response.Error
	}
	return response, nil
}

// [Client.readMCPHTTPEvents] Tác dụng: Đọc dữ liệu mcphttp chuỗi sự kiện | Gọi tới: bufio.NewScanner, io.LimitReader, scanner.Buffer, scanner.Scan, scanner.Text, data.Len, json.Unmarshal, c.handleHTTPServerMessage, data.Reset, checkHTTPRPCResponse, data.WriteByte, data.WriteString, scanner.Err.
func (c *Client) readMCPHTTPEvents(body io.Reader, requestID uint64) (*JSONRPCResponse, error) {
	scanner := bufio.NewScanner(io.LimitReader(body, maxMCPHTTPBody+1))
	scanner.Buffer(make([]byte, 4096), maxMCPHTTPBody)
	var data strings.Builder
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			if data.Len() > 0 {
				payload := []byte(data.String())
				var envelope struct {
					Method string `json:"method"`
				}
				if json.Unmarshal(payload, &envelope) == nil && envelope.Method != "" {
					c.handleHTTPServerMessage(context.Background(), payload)
					data.Reset()
					continue
				}
				var response JSONRPCResponse
				if err := json.Unmarshal(payload, &response); err == nil && response.ID == requestID {
					return checkHTTPRPCResponse(requestID, &response)
				}
				data.Reset()
			}
			continue
		}
		if strings.HasPrefix(line, "data:") {
			if data.Len() > 0 {
				data.WriteByte('\n')
			}
			data.WriteString(strings.TrimSpace(strings.TrimPrefix(line, "data:")))
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read MCP HTTP event stream: %w", err)
	}
	return nil, fmt.Errorf("MCP HTTP event stream closed without response id %d", requestID)
}

// --- mcp_sse.go ---
// [Client.startSSE] Tác dụng: Khởi chạy tiến trình sse | Gọi tới: ctx.Err, validateMCPHTTPURL, c.sseCancel, Close, CloseIdleConnections, url.Parse, context.WithCancel, newMCPHTTPClient, http.NewRequestWithContext, cancel, Set, c.doOAuthRequest, mime.ParseMediaType, c.readSSELoop, c.Close, context.WithTimeout, initCancel, c.sendRequest, json.Unmarshal, c.sendSSENotification.
func (c *Client) startSSE(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := validateMCPHTTPURL(c.cfg.URL); err != nil {
		return err
	}
	c.closeMu.Lock()
	if c.sseCancel != nil {
		c.sseCancel()
	}
	if c.sseBody != nil {
		_ = c.sseBody.Close()
	}
	if c.httpClient != nil {
		c.httpClient.CloseIdleConnections()
	}
	c.sseEndpoint, c.sseCancel, c.sseBody, c.httpClient = "", nil, nil, nil
	c.httpReady = false
	c.closeMu.Unlock()
	endpoint, _ := url.Parse(c.cfg.URL)
	streamCtx, cancel := context.WithCancel(context.Background())
	client := newMCPHTTPClient(endpoint, 15*time.Second)
	request, err := http.NewRequestWithContext(streamCtx, http.MethodGet, c.cfg.URL, nil)
	if err != nil {
		cancel()
		return err
	}
	request.Header.Set("Accept", "text/event-stream")
	for key, value := range c.cfg.Headers {
		if !strings.EqualFold(key, "Accept") {
			request.Header.Set(key, value)
		}
	}
	connectDone := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			cancel()
		case <-connectDone:
		}
	}()
	response, err := c.doOAuthRequest(ctx, client, request)
	close(connectDone)
	if err != nil {
		cancel()
		return fmt.Errorf("connect MCP SSE endpoint: %w", err)
	}
	if err := ctx.Err(); err != nil {
		_ = response.Body.Close()
		cancel()
		return err
	}
	contentType, _, _ := mime.ParseMediaType(response.Header.Get("Content-Type"))
	if response.StatusCode != http.StatusOK || contentType != "text/event-stream" {
		defer response.Body.Close()
		cancel()
		return fmt.Errorf("MCP SSE endpoint returned %s with content type %q", response.Status, contentType)
	}
	c.closeMu.Lock()
	c.httpClient, c.sseCancel, c.sseBody, c.isClosed, c.httpReady = client, cancel, response.Body, false, false
	c.sseEndpoint = ""
	c.closeMu.Unlock()
	ready := make(chan error, 1)
	go c.readSSELoop(response.Body, endpoint, ready)
	select {
	case <-ctx.Done():
		_ = c.Close()
		return ctx.Err()
	case err := <-ready:
		if err != nil {
			_ = c.Close()
			return err
		}
	}
	initCtx, initCancel := context.WithTimeout(ctx, 15*time.Second)
	defer initCancel()
	initialized, err := c.sendRequest(initCtx, "initialize", map[string]any{
		"protocolVersion": "2024-11-05",
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "ttgide", "version": "1.0.0"},
	})
	if err != nil {
		_ = c.Close()
		return fmt.Errorf("MCP SSE server '%s' initialize failed: %w", c.cfg.Name, err)
	}
	var result struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	if json.Unmarshal(initialized.Result, &result) != nil || result.ProtocolVersion == "" {
		_ = c.Close()
		return fmt.Errorf("MCP SSE server '%s' returned an invalid initialize response", c.cfg.Name)
	}
	if err := c.sendSSENotification(initCtx, JSONRPCRequest{JSONRPC: "2.0", Method: "notifications/initialized", Params: map[string]any{}}); err != nil {
		_ = c.Close()
		return fmt.Errorf("MCP SSE server '%s' rejected initialized notification: %w", c.cfg.Name, err)
	}
	c.closeMu.Lock()
	c.httpReady = true
	c.closeMu.Unlock()
	return nil
}

// [Client.readSSELoop] Tác dụng: Đọc dữ liệu sse loop | Gọi tới: body.Close, c.failPending, bufio.NewScanner, scanner.Buffer, scanner.Scan, scanner.Text, data.Len, data.String, data.Reset, url.Parse, baseURL.ResolveReference, target.String, json.Unmarshal, c.handleIncomingRPC, c.deliverResponse, data.WriteByte, data.WriteString, scanner.Err.
func (c *Client) readSSELoop(body io.ReadCloser, baseURL *url.URL, ready chan<- error) {
	endpointReady := false
	streamErr := fmt.Errorf("MCP SSE event stream closed")
	defer func() {
		_ = body.Close()
		c.closeMu.Lock()
		if c.sseBody == body {
			if !c.isClosed {
				c.sseEndpoint = ""
				c.httpReady = false
			}
			c.sseBody = nil
			c.sseCancel = nil
		}
		c.closeMu.Unlock()
		if !endpointReady {
			select {
			case ready <- streamErr:
			default:
			}
		}
		c.failPending(streamErr)
	}()
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 4096), maxMCPHTTPBody)
	eventName := "message"
	var data strings.Builder
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			if data.Len() == 0 {
				eventName = "message"
				continue
			}
			payload := data.String()
			data.Reset()
			switch eventName {
			case "endpoint":
				target, err := url.Parse(payload)
				if err == nil {
					target = baseURL.ResolveReference(target)
				}
				if err != nil || target.Scheme != baseURL.Scheme || !strings.EqualFold(target.Host, baseURL.Host) || target.User != nil {
					streamErr = fmt.Errorf("MCP SSE server advertised an invalid or cross-origin message endpoint")
					if !endpointReady {
						ready <- streamErr
						endpointReady = true
					}
					return
				}
				c.closeMu.Lock()
				c.sseEndpoint = target.String()
				c.closeMu.Unlock()
				if !endpointReady {
					ready <- nil
					endpointReady = true
				}
			case "message":
				var envelope struct {
					Method string `json:"method"`
				}
				if json.Unmarshal([]byte(payload), &envelope) != nil {
					continue
				}
				if envelope.Method != "" {
					c.handleIncomingRPC([]byte(payload), func(data []byte) error {
						requestCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
						defer cancel()
						return c.postSSE(requestCtx, data)
					})
					continue
				}
				var response JSONRPCResponse
				if json.Unmarshal([]byte(payload), &response) == nil && response.ID > 0 {
					c.deliverResponse(&response)
				}
			}
			eventName = "message"
			continue
		}
		if strings.HasPrefix(line, "event:") {
			eventName = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		} else if strings.HasPrefix(line, "data:") {
			if data.Len()+len(line) > maxMCPHTTPBody {
				streamErr = fmt.Errorf("MCP SSE event exceeds %d bytes", maxMCPHTTPBody)
				if !endpointReady {
					ready <- streamErr
					endpointReady = true
				}
				return
			}
			if data.Len() > 0 {
				data.WriteByte('\n')
			}
			data.WriteString(strings.TrimSpace(strings.TrimPrefix(line, "data:")))
		}
	}
	if err := scanner.Err(); err != nil {
		streamErr = fmt.Errorf("read MCP SSE event stream: %w", err)
	}
}

// [Client.sendSSERequest] Tác dụng: Gửi thông điệp / yêu cầu sse request | Gọi tới: json.Marshal, c.postSSE, ctx.Err.
func (c *Client) sendSSERequest(ctx context.Context, message JSONRPCRequest) (*JSONRPCResponse, error) {
	respChan := make(chan *JSONRPCResponse, 1)
	c.pMu.Lock()
	c.pending[message.ID] = respChan
	c.pMu.Unlock()
	body, err := json.Marshal(message)
	if err == nil {
		err = c.postSSE(ctx, body)
	}
	if err != nil {
		c.pMu.Lock()
		delete(c.pending, message.ID)
		c.pMu.Unlock()
		return nil, err
	}
	select {
	case <-ctx.Done():
		c.pMu.Lock()
		delete(c.pending, message.ID)
		c.pMu.Unlock()
		return nil, ctx.Err()
	case response := <-respChan:
		if response.transportErr != nil {
			return nil, response.transportErr
		}
		if response.Error != nil {
			return nil, response.Error
		}
		return response, nil
	}
}

// [Client.sendSSENotification] Tác dụng: Gửi thông điệp / yêu cầu sse notification | Gọi tới: context.WithTimeout, cancel, json.Marshal, c.postSSE.
func (c *Client) sendSSENotification(ctx context.Context, message JSONRPCRequest) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	body, err := json.Marshal(message)
	if err != nil {
		return err
	}
	return c.postSSE(ctx, body)
}

// [Client.postSSE] Tác dụng: Xử lý nghiệp vụ post sse | Gọi tới: http.NewRequestWithContext, Set, c.doOAuthRequest, Close, io.Copy, httpStatusError.
func (c *Client) postSSE(ctx context.Context, body []byte) error {
	c.closeMu.Lock()
	client, endpoint, closed := c.httpClient, c.sseEndpoint, c.isClosed
	c.closeMu.Unlock()
	if client == nil || endpoint == "" || closed {
		return fmt.Errorf("MCP SSE client '%s' is not connected", c.cfg.Name)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	for key, value := range c.cfg.Headers {
		if !strings.EqualFold(key, "Content-Type") {
			request.Header.Set(key, value)
		}
	}
	response, err := c.doOAuthRequest(ctx, client, request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, maxMCPHTTPBody))
	if response.StatusCode != http.StatusOK && response.StatusCode != http.StatusAccepted && response.StatusCode != http.StatusNoContent {
		return httpStatusError(response)
	}
	return nil
}

// [Client.deliverResponse] Tác dụng: Xử lý nghiệp vụ deliver response | Tệp: internal/capabilities/tools/mcp/mcp_client.go.
func (c *Client) deliverResponse(response *JSONRPCResponse) {
	c.pMu.Lock()
	ch, exists := c.pending[response.ID]
	if exists {
		delete(c.pending, response.ID)
		ch <- response
	}
	c.pMu.Unlock()
}

// [Client.failPending] Tác dụng: Xử lý nghiệp vụ fail pending | Gọi tới: err.Error.
func (c *Client) failPending(err error) {
	c.pMu.Lock()
	defer c.pMu.Unlock()
	for id, ch := range c.pending {
		delete(c.pending, id)
		ch <- &JSONRPCResponse{ID: id, transportErr: err}
	}
}

// --- mcp_oauth.go ---
// MCPOAuthConfig holds optional public-client settings. If ClientID is empty,
// the client uses Dynamic Client Registration when the authorization server offers it.
// [MCPOAuthConfig] Cấu trúc dữ liệu (struct) biểu diễn mcpo auth cấu hình hệ thống (internal/capabilities/tools/mcp/mcp_client.go).
type MCPOAuthConfig struct {
	ClientID string `json:"clientId,omitempty"`
	// ClientSecret is for authorization servers that reject a public
	// PKCE-only client. Empty keeps the public-client flow.
	ClientSecret string   `json:"clientSecret,omitempty"`
	Scopes       []string `json:"scopes,omitempty"`
	RedirectURI  string   `json:"redirectUri,omitempty"`
}

// [mcpOAuthClient] Cấu trúc dữ liệu (struct) biểu diễn máy chủ giao thức MCP oauth client (internal/capabilities/tools/mcp/mcp_client.go).
type mcpOAuthClient struct {
	cfg      MCPServerConfig
	open     func(string) error
	openMu   sync.RWMutex
	flowMu   sync.Mutex
	stateMu  sync.Mutex
	record   mcpOAuthRecord
	loaded   bool
	filePath string
}

// [mcpOAuthRecord] Cấu trúc dữ liệu (struct) biểu diễn máy chủ giao thức MCP oauth record (internal/capabilities/tools/mcp/mcp_client.go).
type mcpOAuthRecord struct {
	ClientID     string       `json:"client_id,omitempty"`
	RedirectURI  string       `json:"redirect_uri,omitempty"`
	AccessToken  string       `json:"access_token,omitempty"`
	RefreshToken string       `json:"refresh_token,omitempty"`
	TokenType    string       `json:"token_type,omitempty"`
	ExpiresAt    time.Time    `json:"expires_at,omitempty"`
	Metadata     mcpOAuthMeta `json:"metadata,omitempty"`
}

// [mcpOAuthMeta] Cấu trúc dữ liệu (struct) biểu diễn máy chủ giao thức MCP oauth meta (internal/capabilities/tools/mcp/mcp_client.go).
type mcpOAuthMeta struct {
	Issuer                 string   `json:"issuer,omitempty"`
	AuthorizationEndpoint  string   `json:"authorization_endpoint,omitempty"`
	TokenEndpoint          string   `json:"token_endpoint,omitempty"`
	RegistrationEndpoint   string   `json:"registration_endpoint,omitempty"`
	Resource               string   `json:"resource,omitempty"`
	ScopesSupported        []string `json:"scopes_supported,omitempty"`
	CodeChallengeSupported []string `json:"code_challenge_methods_supported,omitempty"`
}

// [newMCPOAuthClient] Tác dụng: Khởi tạo đối tượng mới cho mcpo auth client | Gọi tới: os.UserConfigDir, sha256.Sum256, EncodeToString.
func newMCPOAuthClient(cfg MCPServerConfig, open func(string) error) *mcpOAuthClient {
	configDir, _ := os.UserConfigDir()
	identity := sha256.Sum256([]byte(strings.ToLower(cfg.Name) + "\x00" + cfg.URL))
	filePath := filepath.Join(configDir, "TTGIDE", "mcp-oauth", base64.RawURLEncoding.EncodeToString(identity[:16])+".json")
	return &mcpOAuthClient{cfg: cfg, open: open, filePath: filePath}
}

// HasSavedOAuthToken checks whether an OAuth access or refresh token has already been saved on disk for cfg.
// [HasSavedOAuthToken] Tác dụng: Kiểm tra sự tồn tại của saved oauth Token | Gọi tới: newMCPOAuthClient, client.load.
func HasSavedOAuthToken(cfg MCPServerConfig) bool {
	if strings.TrimSpace(cfg.URL) == "" {
		return false
	}
	client := newMCPOAuthClient(cfg, nil)
	if err := client.load(); err != nil {
		return false
	}
	return strings.TrimSpace(client.record.AccessToken) != "" || strings.TrimSpace(client.record.RefreshToken) != ""
}

// CanAutoConnectServer returns true if cfg has already been verified/authenticated and can auto-connect without blocking or popping up a browser.
// [CanAutoConnectServer] Tác dụng: Kiểm tra quyền hạn / khả năng auto connect server | Gọi tới: HasSavedOAuthToken.
func CanAutoConnectServer(cfg MCPServerConfig) bool {
	if strings.TrimSpace(cfg.Command) != "" {
		return cfg.ToolCount > 0
	}
	if strings.TrimSpace(cfg.URL) == "" {
		return false
	}
	if HasSavedOAuthToken(cfg) {
		return true
	}
	return len(cfg.Headers) > 0 && cfg.ToolCount > 0
}

// [mcpOAuthClient.setBrowserOpener] Tác dụng: Thiết lập cấu hình / giá trị cho trình duyệt tự động opener | Tệp: internal/capabilities/tools/mcp/mcp_client.go.
func (o *mcpOAuthClient) setBrowserOpener(open func(string) error) {
	o.openMu.Lock()
	o.open = open
	o.openMu.Unlock()
}

// [mcpOAuthClient.browserOpener] Tác dụng: Xử lý nghiệp vụ trình duyệt tự động opener | Tệp: internal/capabilities/tools/mcp/mcp_client.go.
func (o *mcpOAuthClient) browserOpener() func(string) error {
	o.openMu.RLock()
	defer o.openMu.RUnlock()
	return o.open
}

// [mcpOAuthClient.load] Tác dụng: Nạp dữ liệu load | Gọi tới: os.ReadFile, os.IsNotExist, unprotectOAuthRecord, json.Unmarshal.
func (o *mcpOAuthClient) load() error {
	o.stateMu.Lock()
	defer o.stateMu.Unlock()
	if o.loaded {
		return nil
	}
	o.loaded = true
	data, err := os.ReadFile(o.filePath)
	if os.IsNotExist(err) {
		if o.cfg.OAuth != nil {
			o.record.ClientID = strings.TrimSpace(o.cfg.OAuth.ClientID)
		}
		return nil
	}
	if err != nil {
		return err
	}
	if len(data) > 256*1024 {
		return fmt.Errorf("MCP OAuth token record exceeds 256 KiB")
	}
	data, err = unprotectOAuthRecord(data)
	if err != nil {
		return fmt.Errorf("MCP OAuth token record could not be decrypted")
	}
	if err := json.Unmarshal(data, &o.record); err != nil {
		return fmt.Errorf("MCP OAuth token record is invalid")
	}
	if o.cfg.OAuth != nil && o.cfg.OAuth.ClientID != "" {
		o.record.ClientID = strings.TrimSpace(o.cfg.OAuth.ClientID)
	}
	return nil
}

// save writes the record under the cross-process lock so two windows cannot
// interleave a refresh and lose a one-time-use refresh token.
// [mcpOAuthClient.save] Tác dụng: Lưu trữ dữ liệu save | Gọi tới: acquireOAuthLock, lock.release, o.saveLocked.
func (o *mcpOAuthClient) save() error {
	lock, err := acquireOAuthLock(o.filePath)
	if err != nil {
		return err
	}
	defer lock.release()
	return o.saveLocked()
}

// saveLocked writes the record without taking the file lock. Callers must
// already hold it.
// [mcpOAuthClient.saveLocked] Tác dụng: Lưu trữ dữ liệu locked | Gọi tới: os.MkdirAll, filepath.Dir, json.Marshal, protectOAuthRecord, os.WriteFile, os.Rename, os.Remove.
func (o *mcpOAuthClient) saveLocked() error {
	o.stateMu.Lock()
	defer o.stateMu.Unlock()
	if err := os.MkdirAll(filepath.Dir(o.filePath), 0700); err != nil {
		return err
	}
	data, err := json.Marshal(o.record)
	if err != nil {
		return err
	}
	data, err = protectOAuthRecord(data)
	if err != nil {
		return fmt.Errorf("protect MCP OAuth token record: %w", err)
	}
	tempPath := o.filePath + ".tmp"
	if err := os.WriteFile(tempPath, data, 0600); err != nil {
		return err
	}
	if err := os.Rename(tempPath, o.filePath); err != nil {
		_ = os.Remove(tempPath)
		return err
	}
	return nil
}

// [mcpOAuthClient.accessToken] Tác dụng: Xử lý nghiệp vụ access Token | Gọi tới: o.load, o.validAccessToken, acquireOAuthLock, lock.release, o.reloadFromDisk, o.refresh, o.saveLocked.
func (o *mcpOAuthClient) accessToken(ctx context.Context) (string, error) {
	if err := o.load(); err != nil {
		return "", err
	}
	o.flowMu.Lock()
	defer o.flowMu.Unlock()
	if token := o.validAccessToken(); token != "" {
		return token, nil
	}
	// Take the file lock before reading the refresh token. Another process
	// may hold the only valid refresh token; refreshing twice burns it.
	lock, err := acquireOAuthLock(o.filePath)
	if err != nil {
		return "", err
	}
	defer lock.release()
	if err := o.reloadFromDisk(); err != nil {
		return "", err
	}
	if token := o.validAccessToken(); token != "" {
		return token, nil
	}
	o.stateMu.Lock()
	refreshToken, tokenEndpoint, clientID, resource := o.record.RefreshToken, o.record.Metadata.TokenEndpoint, o.record.ClientID, o.record.Metadata.Resource
	o.stateMu.Unlock()
	if refreshToken == "" || tokenEndpoint == "" || clientID == "" {
		return "", nil
	}
	token, err := o.refresh(ctx, tokenEndpoint, clientID, refreshToken, resource)
	if err != nil {
		return "", err
	}
	o.stateMu.Lock()
	o.record.AccessToken = token.AccessToken
	if token.RefreshToken != "" {
		o.record.RefreshToken = token.RefreshToken
	}
	o.record.TokenType = token.TokenType
	o.record.ExpiresAt = token.ExpiresAt
	o.stateMu.Unlock()
	if err := o.saveLocked(); err != nil {
		return "", err
	}
	return token.AccessToken, nil
}

// validAccessToken returns the in-memory access token while it is still fresh.
// [mcpOAuthClient.validAccessToken] Tác dụng: Xử lý nghiệp vụ valid access Token | Gọi tới: IsZero, Before.
func (o *mcpOAuthClient) validAccessToken() string {
	o.stateMu.Lock()
	defer o.stateMu.Unlock()
	if o.record.AccessToken != "" && (o.record.ExpiresAt.IsZero() || time.Now().Add(30*time.Second).Before(o.record.ExpiresAt)) {
		return o.record.AccessToken
	}
	return ""
}

// reloadFromDisk re-reads the record while the file lock is held. Another
// process may have refreshed the token since this client last loaded.
// [mcpOAuthClient.reloadFromDisk] Tác dụng: Xử lý nghiệp vụ reload from disk | Gọi tới: os.ReadFile, os.IsNotExist, unprotectOAuthRecord, json.Unmarshal.
func (o *mcpOAuthClient) reloadFromDisk() error {
	data, err := os.ReadFile(o.filePath)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if len(data) > 256*1024 {
		return fmt.Errorf("MCP OAuth token record exceeds 256 KiB")
	}
	data, err = unprotectOAuthRecord(data)
	if err != nil {
		return fmt.Errorf("MCP OAuth token record could not be decrypted")
	}
	var record mcpOAuthRecord
	if err := json.Unmarshal(data, &record); err != nil {
		return fmt.Errorf("MCP OAuth token record is invalid")
	}
	o.stateMu.Lock()
	o.record = record
	if o.cfg.OAuth != nil && o.cfg.OAuth.ClientID != "" {
		o.record.ClientID = strings.TrimSpace(o.cfg.OAuth.ClientID)
	}
	o.stateMu.Unlock()
	return nil
}

// [Client.doOAuthRequest] Tác dụng: Xử lý nghiệp vụ do oauth request | Gọi tới: accessToken, Set, client.Do, Get, Close, clearAccessToken, authorize, context.WithTimeout, retryCancel, request.Clone, request.GetBody.
func (c *Client) doOAuthRequest(ctx context.Context, client *http.Client, request *http.Request) (*http.Response, error) {
	if c.oauth != nil {
		token, err := c.oauth.accessToken(ctx)
		if err != nil {
			return nil, fmt.Errorf("get MCP OAuth access token: %w", err)
		}
		if token != "" {
			request.Header.Set("Authorization", "Bearer "+token)
		}
	}
	response, err := client.Do(request)
	if err != nil || response.StatusCode != http.StatusUnauthorized || c.oauth == nil {
		return response, err
	}
	challenge := response.Header.Get("WWW-Authenticate")
	_ = response.Body.Close()
	c.oauth.clearAccessToken()
	token, refreshErr := c.oauth.accessToken(ctx)
	if refreshErr != nil || token == "" {
		if err := c.oauth.authorize(ctx, challenge); err != nil {
			if refreshErr != nil {
				return nil, fmt.Errorf("MCP OAuth refresh failed (%v); authorization required: %w", refreshErr, err)
			}
			return nil, fmt.Errorf("MCP OAuth authorization required: %w", err)
		}
		token, err = c.oauth.accessToken(ctx)
	}
	if err != nil || token == "" {
		if err == nil {
			err = fmt.Errorf("OAuth authorization completed without an access token")
		}
		return nil, err
	}
	retryCtx, retryCancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer retryCancel()
	retry := request.Clone(retryCtx)
	if request.GetBody != nil {
		retry.Body, err = request.GetBody()
		if err != nil {
			return nil, fmt.Errorf("recreate MCP request after OAuth authorization: %w", err)
		}
	} else if request.Body != nil && request.Body != http.NoBody {
		return nil, fmt.Errorf("cannot safely retry MCP request body after OAuth authorization")
	}
	retry.Header.Set("Authorization", "Bearer "+token)
	return client.Do(retry)
}

// [mcpOAuthClient.clearAccessToken] Tác dụng: Xử lý nghiệp vụ clear access Token | Gọi tới: o.save.
func (o *mcpOAuthClient) clearAccessToken() {
	o.stateMu.Lock()
	o.record.AccessToken = ""
	o.record.ExpiresAt = time.Time{}
	o.stateMu.Unlock()
	_ = o.save()
}

// [mcpOAuthClient.authorize] Tác dụng: Xử lý nghiệp vụ authorize | Gọi tới: o.load, o.browserOpener, o.discover, net.Listen, listener.Addr, listenOAuthRedirect, listener.Close, o.save, o.clientID, randomURLToken, sha256.Sum256, EncodeToString, o.scopes, query.Set, url.Parse, authURL.Query, params.Encode, http.HandlerFunc, open, server.Close, ctx.Err, o.exchange.
func (o *mcpOAuthClient) authorize(ctx context.Context, challenge string) error {
	if err := o.load(); err != nil {
		return err
	}
	open := o.browserOpener()
	if open == nil {
		return fmt.Errorf("MCP server requires OAuth; configure the desktop browser opener or use an access-token header")
	}
	o.flowMu.Lock()
	defer o.flowMu.Unlock()
	metadata, err := o.discover(ctx, challenge)
	if err != nil {
		return err
	}
	o.stateMu.Lock()
	redirectURI := o.record.RedirectURI
	if o.cfg.OAuth != nil && strings.TrimSpace(o.cfg.OAuth.RedirectURI) != "" {
		redirectURI = strings.TrimSpace(o.cfg.OAuth.RedirectURI)
	}
	o.stateMu.Unlock()
	var listener net.Listener
	if redirectURI == "" {
		listener, err = net.Listen("tcp", "127.0.0.1:0")
		if err == nil {
			redirectURI = "http://127.0.0.1:" + fmt.Sprint(listener.Addr().(*net.TCPAddr).Port) + "/callback"
		}
	} else {
		listener, err = listenOAuthRedirect(redirectURI)
	}
	if err != nil {
		return fmt.Errorf("start MCP OAuth loopback callback: %w", err)
	}
	defer listener.Close()
	o.stateMu.Lock()
	o.record.RedirectURI = redirectURI
	o.stateMu.Unlock()
	if err := o.save(); err != nil {
		return err
	}
	// The interactive flow already holds the browser; taking the token lock
	// across it would block a second window for the whole login.
	clientID, err := o.clientID(ctx, metadata, redirectURI)
	if err != nil {
		return err
	}
	verifier, err := randomURLToken(32)
	if err != nil {
		return err
	}
	state, err := randomURLToken(32)
	if err != nil {
		return err
	}
	challengeSum := sha256.Sum256([]byte(verifier))
	query := url.Values{
		"response_type":         {"code"},
		"client_id":             {clientID},
		"redirect_uri":          {redirectURI},
		"code_challenge":        {base64.RawURLEncoding.EncodeToString(challengeSum[:])},
		"code_challenge_method": {"S256"},
		"state":                 {state},
	}
	if scopes := o.scopes(metadata); len(scopes) > 0 {
		query.Set("scope", strings.Join(scopes, " "))
	}
	if metadata.Resource != "" {
		query.Set("resource", metadata.Resource)
	}
	authURL, err := url.Parse(metadata.AuthorizationEndpoint)
	if err != nil {
		return fmt.Errorf("authorization endpoint is invalid")
	}
	params := authURL.Query()
	for key, values := range query {
		params[key] = values
	}
	authURL.RawQuery = params.Encode()
	callback := make(chan oauthCallback, 1)
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/callback" || r.Method != http.MethodGet {
			http.NotFound(w, r)
			return
		}
		query := r.URL.Query()
		if subtle.ConstantTimeCompare([]byte(query.Get("state")), []byte(state)) != 1 {
			http.Error(w, "OAuth state did not match; return to TTG IDE and retry.", http.StatusBadRequest)
			return
		}
		result := oauthCallback{code: query.Get("code"), err: query.Get("error")}
		if result.code == "" && result.err == "" {
			result.err = "authorization response contained no code"
		}
		select {
		case callback <- result:
		default:
		}
		_, _ = io.WriteString(w, "<!doctype html><title>TTG IDE</title><p>Authorization received. Return to TTG IDE.</p>")
	})}
	go func() { _ = server.Serve(listener) }()
	if err := open(authURL.String()); err != nil {
		_ = server.Close()
		return fmt.Errorf("open MCP OAuth authorization page: %w", err)
	}
	select {
	case <-ctx.Done():
		_ = server.Close()
		return ctx.Err()
	case <-time.After(5 * time.Minute):
		_ = server.Close()
		return fmt.Errorf("MCP OAuth login timed out after five minutes")
	case result := <-callback:
		_ = server.Close()
		if result.err != "" {
			return fmt.Errorf("MCP OAuth authorization failed: %s", result.err)
		}
		token, err := o.exchange(ctx, metadata.TokenEndpoint, clientID, result.code, redirectURI, verifier, metadata.Resource)
		if err != nil {
			return err
		}
		o.stateMu.Lock()
		o.record.ClientID = clientID
		o.record.AccessToken = token.AccessToken
		o.record.RefreshToken = token.RefreshToken
		o.record.TokenType = token.TokenType
		o.record.ExpiresAt = token.ExpiresAt
		o.record.Metadata = metadata
		o.stateMu.Unlock()
		return o.save()
	}
}

// [listenOAuthRedirect] Tác dụng: Xử lý nghiệp vụ listen oauth redirect | Gọi tới: validateOAuthRedirectURI, net.Listen, net.JoinHostPort, redirect.Port.
func listenOAuthRedirect(raw string) (net.Listener, error) {
	redirect, err := validateOAuthRedirectURI(raw)
	if err != nil {
		return nil, err
	}
	return net.Listen("tcp", net.JoinHostPort("127.0.0.1", redirect.Port()))
}

// [validateOAuthRedirectURI] Tác dụng: Xác thực dữ liệu oauth redirect uri | Gọi tới: url.Parse, redirect.Hostname, redirect.Port.
func validateOAuthRedirectURI(raw string) (*url.URL, error) {
	redirect, err := url.Parse(raw)
	if err != nil || redirect.Scheme != "http" || redirect.User != nil || redirect.Path != "/callback" || redirect.RawQuery != "" || redirect.Fragment != "" {
		return nil, fmt.Errorf("OAuth redirect URI must be an http loopback URL ending in /callback")
	}
	host := strings.ToLower(redirect.Hostname())
	if host != "127.0.0.1" && host != "localhost" {
		return nil, fmt.Errorf("OAuth redirect URI must use 127.0.0.1 or localhost")
	}
	if port := redirect.Port(); port == "" || port == "0" {
		return nil, fmt.Errorf("OAuth redirect URI must use a fixed non-zero port")
	}
	return redirect, nil
}

// [oauthCallback] Cấu trúc dữ liệu (struct) biểu diễn oauth callback (internal/capabilities/tools/mcp/mcp_client.go).
type oauthCallback struct{ code, err string }

// [oauthTokenResult] Cấu trúc dữ liệu (struct) biểu diễn oauth Token result (internal/capabilities/tools/mcp/mcp_client.go).
type oauthTokenResult struct {
	AccessToken  string
	RefreshToken string
	TokenType    string
	ExpiresAt    time.Time
}

// [randomURLToken] Tác dụng: Xử lý nghiệp vụ random url Token | Gọi tới: rand.Read, EncodeToString.
func randomURLToken(size int) (string, error) {
	data := make([]byte, size)
	if _, err := rand.Read(data); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(data), nil
}

// [mcpOAuthClient.discover] Tác dụng: Xử lý nghiệp vụ discover | Gọi tới: url.Parse, oauthResourceMetadataCandidates, oauthChallengeResource, fetchOAuthJSON, discoverAuthorizationServer.
func (o *mcpOAuthClient) discover(ctx context.Context, challenge string) (mcpOAuthMeta, error) {
	serverURL, err := url.Parse(o.cfg.URL)
	if err != nil {
		return mcpOAuthMeta{}, err
	}
	resource := ""
	for _, candidate := range oauthResourceMetadataCandidates(serverURL) {
		if challengeURL := oauthChallengeResource(challenge); challengeURL != "" {
			candidate = challengeURL
		}
		var result struct {
			Resource             string   `json:"resource"`
			AuthorizationServers []string `json:"authorization_servers"`
			ScopesSupported      []string `json:"scopes_supported"`
		}
		if err := fetchOAuthJSON(ctx, candidate, &result); err == nil {
			if len(result.AuthorizationServers) == 0 {
				continue
			}
			resource = result.Resource
			meta, err := discoverAuthorizationServer(ctx, result.AuthorizationServers[0])
			if err != nil {
				return mcpOAuthMeta{}, err
			}
			meta.Resource = resource
			if len(result.ScopesSupported) > 0 {
				meta.ScopesSupported = result.ScopesSupported
			}
			return meta, nil
		}
		if oauthChallengeResource(challenge) != "" {
			break
		}
	}
	// MCP 2025 handshake servers without resource metadata use their origin as
	// the authorization server, matching the legacy discovery fallback.
	return discoverAuthorizationServer(ctx, serverURL.Scheme+"://"+serverURL.Host)
}

// [oauthResourceMetadataCandidates] Tác dụng: Xử lý nghiệp vụ oauth resource metadata candidates | Gọi tới: resource.EscapedPath.
func oauthResourceMetadataCandidates(resource *url.URL) []string {
	origin := resource.Scheme + "://" + resource.Host
	path := strings.TrimSuffix(resource.EscapedPath(), "/")
	return []string{origin + "/.well-known/oauth-protected-resource" + path, origin + "/.well-known/oauth-protected-resource"}
}

// [oauthChallengeResource] Tác dụng: Xử lý nghiệp vụ oauth challenge resource | Tệp: internal/capabilities/tools/mcp/mcp_client.go.
func oauthChallengeResource(challenge string) string {
	trimmed := strings.TrimSpace(challenge)
	if len(trimmed) >= 7 && strings.EqualFold(trimmed[:7], "bearer ") {
		trimmed = strings.TrimSpace(trimmed[7:])
	}
	for _, field := range strings.Split(trimmed, ",") {
		f := strings.TrimSpace(field)
		if len(f) >= 7 && strings.EqualFold(f[:7], "bearer ") {
			f = strings.TrimSpace(f[7:])
		}
		key, value, ok := strings.Cut(f, "=")
		if strings.EqualFold(strings.TrimSpace(key), "resource_metadata") && ok {
			return strings.Trim(strings.TrimSpace(value), "\"'")
		}
	}
	return ""
}

// [discoverAuthorizationServer] Tác dụng: Xử lý nghiệp vụ discover authorization server | Gọi tới: url.Parse, isSecureOAuthURL, authorizationMetadataCandidates, fetchOAuthJSON, sameOAuthOriginOrIssuer, validOAuthEndpoint.
func discoverAuthorizationServer(ctx context.Context, issuer string) (mcpOAuthMeta, error) {
	base, err := url.Parse(issuer)
	if err != nil || base.Host == "" || !isSecureOAuthURL(base) {
		return mcpOAuthMeta{}, fmt.Errorf("authorization server issuer must be a secure absolute URL")
	}
	for _, endpoint := range authorizationMetadataCandidates(base) {
		var metadata mcpOAuthMeta
		if err := fetchOAuthJSON(ctx, endpoint, &metadata); err != nil {
			continue
		}
		if metadata.AuthorizationEndpoint == "" || metadata.TokenEndpoint == "" {
			continue
		}
		if metadata.Issuer != "" && !sameOAuthOriginOrIssuer(metadata.Issuer, issuer) {
			return mcpOAuthMeta{}, fmt.Errorf("authorization server metadata issuer did not match discovery issuer")
		}
		if !validOAuthEndpoint(metadata.AuthorizationEndpoint) || !validOAuthEndpoint(metadata.TokenEndpoint) {
			return mcpOAuthMeta{}, fmt.Errorf("authorization server metadata contains an insecure endpoint")
		}
		if metadata.RegistrationEndpoint != "" && !validOAuthEndpoint(metadata.RegistrationEndpoint) {
			metadata.RegistrationEndpoint = ""
		}
		return metadata, nil
	}
	return mcpOAuthMeta{
		Issuer: issuer, AuthorizationEndpoint: strings.TrimSuffix(issuer, "/") + "/authorize",
		TokenEndpoint:        strings.TrimSuffix(issuer, "/") + "/token",
		RegistrationEndpoint: strings.TrimSuffix(issuer, "/") + "/register",
	}, nil
}

// [authorizationMetadataCandidates] Tác dụng: Xử lý nghiệp vụ authorization metadata candidates | Gọi tới: issuer.EscapedPath.
func authorizationMetadataCandidates(issuer *url.URL) []string {
	base := issuer.Scheme + "://" + issuer.Host
	path := strings.TrimSuffix(issuer.EscapedPath(), "/")
	return []string{
		base + "/.well-known/oauth-authorization-server" + path,
		base + "/.well-known/openid-configuration" + path,
		base + "/.well-known/oauth-authorization-server",
		base + "/.well-known/openid-configuration",
	}
}

// [fetchOAuthJSON] Tác dụng: Tải dữ liệu từ nguồn oauth json | Gọi tới: url.Parse, validOAuthEndpoint, http.NewRequestWithContext, parsed.String, Set, newOAuthHTTPClient, client.Do, Close, io.ReadAll, json.Unmarshal.
func fetchOAuthJSON(ctx context.Context, endpoint string, target any) error {
	parsed, err := url.Parse(endpoint)
	if err != nil || !validOAuthEndpoint(endpoint) {
		return fmt.Errorf("OAuth metadata URL is invalid or insecure")
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, parsed.String(), nil)
	if err != nil {
		return err
	}
	request.Header.Set("Accept", "application/json")
	client := newOAuthHTTPClient(parsed, 10*time.Second)
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("OAuth metadata returned HTTP %d", response.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, 1024*1024+1))
	if err != nil || len(data) > 1024*1024 {
		return fmt.Errorf("OAuth metadata response could not be read or exceeded 1 MiB")
	}
	if err := json.Unmarshal(data, target); err != nil {
		return fmt.Errorf("OAuth metadata was not valid JSON")
	}
	return nil
}

// [newOAuthHTTPClient] Tác dụng: Khởi tạo đối tượng mới cho oauth http client | Tệp: internal/capabilities/tools/mcp/mcp_client.go.
func newOAuthHTTPClient(endpoint *url.URL, timeout time.Duration) *http.Client {
	return &http.Client{Timeout: timeout, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 || len(via) == 0 || req.Method != via[0].Method || !strings.EqualFold(req.URL.Scheme, endpoint.Scheme) || !strings.EqualFold(req.URL.Host, endpoint.Host) {
			return fmt.Errorf("refusing OAuth redirect outside the configured origin")
		}
		return nil
	}}
}

// [isSecureOAuthURL] Tác dụng: Kiểm tra điều kiện secure oauth url | Gọi tới: u.Hostname, net.ParseIP, ip.IsLoopback.
func isSecureOAuthURL(u *url.URL) bool {
	if u == nil || u.User != nil || u.Host == "" {
		return false
	}
	if strings.EqualFold(u.Scheme, "https") {
		return true
	}
	if !strings.EqualFold(u.Scheme, "http") {
		return false
	}
	host := strings.ToLower(u.Hostname())
	ip := net.ParseIP(host)
	return host == "localhost" || ip != nil && ip.IsLoopback()
}

// [validOAuthEndpoint] Tác dụng: Xử lý nghiệp vụ valid oauth endpoint | Gọi tới: url.Parse, isSecureOAuthURL.
func validOAuthEndpoint(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && isSecureOAuthURL(u)
}

// [sameOAuthOriginOrIssuer] Tác dụng: Xử lý nghiệp vụ same oauth origin or issuer | Gọi tới: url.Parse.
func sameOAuthOriginOrIssuer(a, b string) bool {
	ua, errA := url.Parse(a)
	ub, errB := url.Parse(b)
	return errA == nil && errB == nil && strings.EqualFold(ua.Scheme, ub.Scheme) && strings.EqualFold(ua.Host, ub.Host) && strings.TrimSuffix(ua.Path, "/") == strings.TrimSuffix(ub.Path, "/")
}

// [mcpOAuthClient.clientID] Tác dụng: Xử lý nghiệp vụ client id | Gọi tới: o.load, json.Marshal, http.NewRequestWithContext, Set, url.Parse, Do, Close, Decode, o.save.
func (o *mcpOAuthClient) clientID(ctx context.Context, metadata mcpOAuthMeta, redirect string) (string, error) {
	if err := o.load(); err != nil {
		return "", err
	}
	o.stateMu.Lock()
	clientID := o.record.ClientID
	o.stateMu.Unlock()
	if clientID != "" {
		return clientID, nil
	}
	if metadata.RegistrationEndpoint == "" {
		return "", fmt.Errorf("authorization server has no dynamic registration endpoint; configure oauth.clientId for this MCP server")
	}
	registration := map[string]any{
		"client_name": "TTG IDE", "redirect_uris": []string{redirect},
		"grant_types":    []string{"authorization_code", "refresh_token"},
		"response_types": []string{"code"}, "token_endpoint_auth_method": "none",
		"application_type": "native",
	}
	data, _ := json.Marshal(registration)
	request, _ := http.NewRequestWithContext(ctx, http.MethodPost, metadata.RegistrationEndpoint, bytes.NewReader(data))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")
	registrationURL, _ := url.Parse(metadata.RegistrationEndpoint)
	response, err := newOAuthHTTPClient(registrationURL, 15*time.Second).Do(request)
	if err != nil {
		return "", fmt.Errorf("OAuth dynamic client registration failed: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return "", fmt.Errorf("OAuth dynamic client registration returned HTTP %d (dịch vụ %s yêu cầu cấu hình Client ID riêng trong phần Cài đặt MCP)", response.StatusCode, o.cfg.Name)
	}
	var result struct {
		ClientID string `json:"client_id"`
	}
	if json.NewDecoder(io.LimitReader(response.Body, 256*1024)).Decode(&result) != nil || strings.TrimSpace(result.ClientID) == "" {
		return "", fmt.Errorf("OAuth dynamic client registration did not return a client_id")
	}
	o.stateMu.Lock()
	o.record.ClientID = result.ClientID
	o.record.Metadata = metadata
	o.stateMu.Unlock()
	if err := o.save(); err != nil {
		return "", err
	}
	return result.ClientID, nil
}

// [mcpOAuthClient.scopes] Tác dụng: Xử lý nghiệp vụ scopes | Tệp: internal/capabilities/tools/mcp/mcp_client.go.
func (o *mcpOAuthClient) scopes(metadata mcpOAuthMeta) []string {
	if o.cfg.OAuth != nil && len(o.cfg.OAuth.Scopes) > 0 {
		return o.cfg.OAuth.Scopes
	}
	return metadata.ScopesSupported
}

// [mcpOAuthClient.exchange] Tác dụng: Xử lý nghiệp vụ exchange | Gọi tới: values.Set, o.tokenRequest.
func (o *mcpOAuthClient) exchange(ctx context.Context, endpoint, clientID, code, redirect, verifier, resource string) (oauthTokenResult, error) {
	values := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "client_id": {clientID}, "redirect_uri": {redirect}, "code_verifier": {verifier}}
	if resource != "" {
		values.Set("resource", resource)
	}
	return o.tokenRequest(ctx, endpoint, values)
}

// [mcpOAuthClient.refresh] Tác dụng: Làm mới dữ liệu refresh | Gọi tới: values.Set, o.tokenRequest.
func (o *mcpOAuthClient) refresh(ctx context.Context, endpoint, clientID, refreshToken, resource string) (oauthTokenResult, error) {
	values := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refreshToken}, "client_id": {clientID}}
	if resource != "" {
		values.Set("resource", resource)
	}
	return o.tokenRequest(ctx, endpoint, values)
}

// clientSecret returns the configured secret for servers that reject a public
// PKCE-only client.
// [mcpOAuthClient.clientSecret] Tác dụng: Xử lý nghiệp vụ client secret | Tệp: internal/capabilities/tools/mcp/mcp_client.go.
func (o *mcpOAuthClient) clientSecret() string {
	if o.cfg.OAuth == nil {
		return ""
	}
	return strings.TrimSpace(o.cfg.OAuth.ClientSecret)
}

// [mcpOAuthClient.tokenRequest] Tác dụng: Xử lý nghiệp vụ Token request | Gọi tới: o.clientSecret, EncodeToString, url.QueryEscape, values.Get, headers.Set, http.NewRequestWithContext, Set, url.Parse, validOAuthEndpoint, Do, Close, Decode.
func (o *mcpOAuthClient) tokenRequest(ctx context.Context, endpoint string, values url.Values) (oauthTokenResult, error) {
	headers := http.Header{}
	if secret := o.clientSecret(); secret != "" {
		// RFC 6749 §2.3.1: client_secret_basic. Only the secret is taken from
		// config; client_id stays in the body because form-urlencoding of the
		// id in the header is a common server-side mismatch.
		credentials := base64.StdEncoding.EncodeToString([]byte(url.QueryEscape(values.Get("client_id")) + ":" + url.QueryEscape(secret)))
		headers.Set("Authorization", "Basic "+credentials)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(values.Encode()))
	if err != nil {
		return oauthTokenResult{}, err
	}
	request.Header = headers
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Accept", "application/json")
	tokenURL, err := url.Parse(endpoint)
	if err != nil || !validOAuthEndpoint(endpoint) {
		return oauthTokenResult{}, fmt.Errorf("OAuth token endpoint is invalid or insecure")
	}
	response, err := newOAuthHTTPClient(tokenURL, 15*time.Second).Do(request)
	if err != nil {
		return oauthTokenResult{}, fmt.Errorf("OAuth token request failed: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return oauthTokenResult{}, fmt.Errorf("OAuth token endpoint returned HTTP %d", response.StatusCode)
	}
	var payload struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		TokenType    string `json:"token_type"`
		ExpiresIn    int64  `json:"expires_in"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 256*1024)).Decode(&payload); err != nil || payload.AccessToken == "" {
		return oauthTokenResult{}, fmt.Errorf("OAuth token response was invalid")
	}
	result := oauthTokenResult{AccessToken: payload.AccessToken, RefreshToken: payload.RefreshToken, TokenType: payload.TokenType}
	if payload.ExpiresIn > 0 {
		result.ExpiresAt = time.Now().Add(time.Duration(payload.ExpiresIn) * time.Second)
	}
	return result, nil
}

// --- mcp_oauth_lock.go ---
// oauthRecordLock guards the token record across processes. Two IDE windows
// sharing one MCP server would otherwise both refresh the same one-time-use
// refresh token and one of them would be locked out.
// [oauthRecordLock] Cấu trúc dữ liệu (struct) biểu diễn oauth record lock (internal/capabilities/tools/mcp/mcp_client.go).
type oauthRecordLock struct {
	path string
	held bool
}

const (
	oauthLockTimeout = 10 * time.Second
	oauthLockRetry   = 25 * time.Millisecond
	// A lock older than this is assumed abandoned (crashed process) and is
	// taken over. Refresh flows take seconds, never minutes.
	oauthLockStale = 2 * time.Minute
)

// acquireOAuthLock creates the lock file, retrying until timeout. O_EXCL gives
// the exclusive create across processes on every platform.
// [acquireOAuthLock] Tác dụng: Xử lý nghiệp vụ acquire oauth lock | Gọi tới: os.MkdirAll, filepath.Dir, os.OpenFile, os.Getpid, file.Close, os.IsExist, os.IsPermission, os.Stat, os.Remove, After.
func acquireOAuthLock(recordPath string) (*oauthRecordLock, error) {
	lock := &oauthRecordLock{path: recordPath + ".lock"}
	if err := os.MkdirAll(filepath.Dir(recordPath), 0700); err != nil {
		return nil, err
	}
	deadline := time.Now().Add(oauthLockTimeout)
	for {
		file, err := os.OpenFile(lock.path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err == nil {
			_, _ = fmt.Fprintf(file, "%d", os.Getpid())
			_ = file.Close()
			lock.held = true
			return lock, nil
		}
		if !os.IsExist(err) && !os.IsPermission(err) {
			return nil, fmt.Errorf("create MCP OAuth lock: %w", err)
		}
		if info, statErr := os.Stat(lock.path); statErr == nil && time.Since(info.ModTime()) > oauthLockStale {
			_ = os.Remove(lock.path)
			continue
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("timed out waiting for the MCP OAuth token lock; another TTG IDE window may be authorizing this server")
		}
		time.Sleep(oauthLockRetry)
	}
}

// [oauthRecordLock.release] Tác dụng: Xử lý nghiệp vụ release | Gọi tới: os.Remove.
func (l *oauthRecordLock) release() {
	if l == nil || !l.held {
		return
	}
	l.held = false
	_ = os.Remove(l.path)
}
