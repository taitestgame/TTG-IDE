// ============================================================================
// TỆP: internal/capabilities/manager.go
// MỤC ĐÍCH: Quản lý registry công cụ (Tool): đăng ký, gỡ, alias, tra cứu và thực thi.
// LIÊN KẾT: Manager được agent, extensions và các gói tools/* dùng qua Register, RegisterAlias; NewManager khởi tạo.
// ============================================================================

package capabilities

import (
	"context"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Manager quản lý việc đăng ký, phân quyền và điều phối thực thi các công cụ (Tool) của hệ thống
// [Manager] Cấu trúc dữ liệu (struct) biểu diễn manager (internal/capabilities/manager.go).
type Manager struct {
	mu            sync.RWMutex
	revision      uint64
	toolRevisions map[string]uint64
	tools         map[string]Tool
	descriptors   map[string]ToolDescriptor
	aliases       map[string]string
	requireAuth   map[string]bool
	disabled      map[string]bool
	// onChange fires after the tool set changes, outside the lock, so a
	// consumer (the markdown tool gate) can re-read GetDefinitions safely.
	onChange func()
}

// compatibilityAliases keeps the OpenAI/TTG IDE tool contract tolerant of the
// common Cline, Claude and terminal spellings that models emit in text mode.
// Aliases resolve to real tools and are not exposed as duplicate schemas.
var compatibilityAliases = map[string]string{
	"run": "run_command", "bash": "run_command", "cmd": "run_command", "terminal": "run_command", "exec": "run_command",
	"cat": "read_file", "view": "read_file", "fileread": "read_file",
	"write": "write_file", "save": "write_file", "writetofile": "write_file", "filewrite": "write_file",
	"fileedit": "edit_file", "patch": "edit_file", "modify": "edit_file",
	"open_browser_url": "fetch_web_browser", "read_url_content": "fetch_web_request", "browser_subagent": "fetch_web_browser",
	"use_mcp_tool": "call_mcp_tool", "ask_followup_question": "ask_question",
	"finish_task": "attempt_completion", "complete_task": "attempt_completion", "task_completed": "attempt_completion",
}

// SetChangeHook installs a callback fired after the registered tool set
// changes. It runs outside the manager lock.
// [Manager.SetChangeHook] Tác dụng: Thiết lập cấu hình / giá trị cho change hook | Tệp: internal/capabilities/manager.go.
func (m *Manager) SetChangeHook(hook func()) {
	m.mu.Lock()
	m.onChange = hook
	m.mu.Unlock()
}

// changed reports whether a change hook is installed.
// [Manager.changed] Tác dụng: Xử lý nghiệp vụ changed | Gọi tới: hook.
func (m *Manager) changed() {
	m.mu.RLock()
	hook := m.onChange
	m.mu.RUnlock()
	if hook != nil {
		hook()
	}
}

// NewManager khởi tạo một đối tượng quản lý năng lực (Capability Manager) mới
// [NewManager] Tác dụng: Khởi tạo đối tượng mới cho manager | Tệp: internal/capabilities/manager.go.
func NewManager() *Manager {
	return &Manager{
		tools:         make(map[string]Tool),
		toolRevisions: make(map[string]uint64),
		descriptors:   make(map[string]ToolDescriptor),
		aliases:       make(map[string]string),
		requireAuth:   make(map[string]bool),
	}
}

// Register đăng ký một công cụ mới vào hệ thống kèm theo ToolDescriptor trong Registry.
// [Manager.Register] Tác dụng: Đăng ký năng lực / công cụ register | Gọi tới: m.changed.
func (m *Manager) Register(tool Tool) {
	tool.Definition = cloneToolDefinition(tool.Definition)
	desc := BuildToolDescriptor(tool.Definition)
	if len(tool.Definition.Effects) == 0 {
		tool.Definition.Effects = desc.Effects
	}
	m.mu.Lock()
	if m.descriptors == nil {
		m.descriptors = make(map[string]ToolDescriptor)
	}
	m.revision++
	m.toolRevisions[tool.Definition.Name] = m.revision
	m.tools[tool.Definition.Name] = tool
	m.descriptors[tool.Definition.Name] = desc
	if tool.Definition.RequiresAuth || desc.RequiresApproval {
		m.requireAuth[tool.Definition.Name] = true
	}
	m.mu.Unlock()
	m.changed()
}

// RegisterIfAbsent adds a dynamically discovered tool without allowing an
// external tool catalog to replace a built-in capability or alias.
// [Manager.RegisterIfAbsent] Tác dụng: Đăng ký năng lực / công cụ if absent | Gọi tới: m.changed.
func (m *Manager) RegisterIfAbsent(tool Tool) bool {
	tool.Definition = cloneToolDefinition(tool.Definition)
	name := tool.Definition.Name
	if strings.TrimSpace(name) == "" {
		return false
	}
	desc := BuildToolDescriptor(tool.Definition)
	if len(tool.Definition.Effects) == 0 {
		tool.Definition.Effects = desc.Effects
	}
	m.mu.Lock()
	if _, exists := m.tools[name]; exists {
		m.mu.Unlock()
		return false
	}
	if _, exists := m.aliases[name]; exists {
		m.mu.Unlock()
		return false
	}
	if _, exists := compatibilityAliases[strings.ToLower(name)]; exists {
		m.mu.Unlock()
		return false
	}
	if m.descriptors == nil {
		m.descriptors = make(map[string]ToolDescriptor)
	}
	m.revision++
	m.toolRevisions[name] = m.revision
	m.tools[name] = tool
	m.descriptors[name] = desc
	if tool.Definition.RequiresAuth || desc.RequiresApproval {
		m.requireAuth[name] = true
	}
	m.mu.Unlock()
	// A dynamically discovered MCP tool must reach the markdown gate too.
	m.changed()
	return true
}

// Unregister removes a dynamically discovered capability by its exact name.
// [Manager.Unregister] Tác dụng: Xử lý nghiệp vụ unregister | Gọi tới: m.changed.
func (m *Manager) Unregister(name string) bool {
	m.mu.Lock()
	if _, exists := m.tools[name]; !exists {
		m.mu.Unlock()
		return false
	}
	m.revision++
	delete(m.tools, name)
	delete(m.toolRevisions, name)
	delete(m.descriptors, name)
	delete(m.requireAuth, name)
	m.mu.Unlock()
	m.changed()
	return true
}

// RegisterAlias đăng ký một tên gọi bí danh (alias) trỏ về công cụ đích
// [Manager.RegisterAlias] Tác dụng: Đăng ký năng lực / công cụ alias | Tệp: internal/capabilities/manager.go.
func (m *Manager) RegisterAlias(aliasName, targetName string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.aliases[aliasName] != targetName {
		m.revision++
		m.aliases[aliasName] = targetName
	}
}

// CanonicalToolName resolves namespaces and aliases before policy checks.
// [Manager.CanonicalToolName] Tác dụng: Xử lý nghiệp vụ canonical công cụ (Tool Call) name | Tệp: internal/capabilities/manager.go.
func (m *Manager) CanonicalToolName(name string) string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.canonicalToolNameLocked(name)
}

func (m *Manager) canonicalToolNameLocked(name string) string {
	cleanName := name
	if idx := strings.LastIndex(cleanName, ":"); idx != -1 {
		cleanName = cleanName[idx+1:]
	}
	if target, ok := compatibilityAliases[strings.ToLower(cleanName)]; ok {
		cleanName = target
	}
	seen := make(map[string]bool)
	for !seen[cleanName] {
		seen[cleanName] = true
		target, ok := m.aliases[cleanName]
		if !ok {
			for alias, registeredTarget := range m.aliases {
				if strings.EqualFold(alias, cleanName) {
					target, ok = registeredTarget, true
					break
				}
			}
		}
		if !ok {
			break
		}
		cleanName = target
	}
	return cleanName
}

// [Manager.RequiresAuth] Tác dụng: Xử lý nghiệp vụ requires auth | Gọi tới: m.CanonicalToolName.
func (m *Manager) RequiresAuth(name string) bool {
	canonical := m.CanonicalToolName(name)
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.requireAuth[canonical]
}

// GetDefinitions trả về danh sách định nghĩa (schema) của toàn bộ các tool để AI Agent sử dụng khi gọi Tool (Tool Calling)
// [Manager.GetDefinitions] Tác dụng: Lấy thông tin / trạng thái của definitions | Gọi tới: m.definitions.
func (m *Manager) GetDefinitions() []ToolDefinition {
	return m.definitions(false)
}

// [Manager.GetAllDefinitions] Tác dụng: Lấy thông tin / trạng thái của all definitions | Gọi tới: m.definitions.
func (m *Manager) GetAllDefinitions() []ToolDefinition { return m.definitions(true) }

// [Manager.definitions] Tác dụng: Xử lý nghiệp vụ definitions | Tệp: internal/capabilities/manager.go.
func (m *Manager) definitions(includeDisabled bool) []ToolDefinition {
	m.mu.RLock()
	defer m.mu.RUnlock()
	defs := make([]ToolDefinition, 0, len(m.tools))
	for _, t := range m.tools {
		if !includeDisabled && m.disabled[t.Definition.Name] {
			continue
		}
		defs = append(defs, cloneToolDefinition(t.Definition))
	}
	sort.Slice(defs, func(i, j int) bool { return defs[i].Name < defs[j].Name })
	return defs
}

// ToolDisclosureMetadata reads the enabled catalog size and the policy
// metadata for one tool without materializing any input or output schemas.
func (m *Manager) ToolDisclosureMetadata(name string) (canonical, category string, deferred, enabled bool, enabledCount int) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	canonical = m.canonicalToolNameLocked(name)
	tool, ok := m.tools[canonical]
	if !ok || m.disabled[canonical] {
		return canonical, "", false, false, 0
	}
	enabledCount = len(m.tools)
	for disabled := range m.disabled {
		if _, registered := m.tools[disabled]; registered {
			enabledCount--
		}
	}
	return canonical, tool.Definition.Category, tool.Definition.Deferred, true, enabledCount
}

// GetDefinition returns a copy of a registered tool's public schema.
// [Manager.GetDefinition] Tác dụng: Lấy thông tin / trạng thái của definition | Gọi tới: m.CanonicalToolName.
func (m *Manager) GetDefinition(name string) (ToolDefinition, bool) {
	canonical := m.CanonicalToolName(name)
	m.mu.RLock()
	defer m.mu.RUnlock()
	tool, ok := m.tools[canonical]
	if !ok {
		return ToolDefinition{}, false
	}
	return cloneToolDefinition(tool.Definition), true
}

// NormalizeArguments applies the same cross-provider argument aliases as Execute.
// [Manager.NormalizeArguments] Tác dụng: Chuẩn hóa dữ liệu arguments | Gọi tới: normalizeToolArgs.
func (m *Manager) NormalizeArguments(args map[string]any) map[string]any {
	return normalizeToolArgs(args)
}

// ReconcileOperation kiểm tra trạng thái thực tế của một thao tác bị gián đoạn giữa chừng (UNKNOWN_OUTCOME) sau khi crash.
func (m *Manager) ReconcileOperation(ctx context.Context, name, operationID string, args map[string]any) (committed bool, resultSummary string, supported bool, err error) {
	if m == nil {
		return false, "", false, nil
	}
	cleanName := name
	if idx := strings.LastIndex(name, ":"); idx != -1 {
		cleanName = name[idx+1:]
	}
	canonicalName := m.CanonicalToolName(cleanName)
	m.mu.RLock()
	tool, exists := m.tools[canonicalName]
	if !exists {
		tool, exists = m.tools[cleanName]
	}
	m.mu.RUnlock()
	if !exists || tool.Reconciler == nil {
		return false, "", false, nil
	}
	c, res, errR := tool.Reconciler(ctx, operationID, normalizeToolArgs(args))
	return c, res, true, errR
}

// Execute thực thi an toàn một công cụ dựa trên tên và các tham số đầu vào
// [Manager.Execute] Tác dụng: Thực thi tác vụ execute | Gọi tới: m.execute.
func (m *Manager) Execute(ctx context.Context, name string, args map[string]any) (string, error) {
	return m.execute(ctx, name, args, false, RegistryBinding{}, nil)
}

// Native editor/terminal actions are explicit user operations, separate from agent tool policy.
// [Manager.ExecuteUserAction] Tác dụng: Thực thi tác vụ user action | Gọi tới: m.execute.
func (m *Manager) ExecuteUserAction(ctx context.Context, name string, args map[string]any) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, ok := OperationMetaFromContext(ctx); !ok {
		meta := ExecutionProfile(ctx, "", "host_action")
		meta.RequestID = fmt.Sprintf("host_request_%d", time.Now().UnixNano())
		if meta.TaskID == "" {
			meta.TaskID = meta.RequestID
		}
		meta.OperationID = TaskDigest(meta.RequestID + "\x00" + m.CanonicalToolName(name) + "\x00" + ExecutionDigest(args))
		meta.AttemptID = fmt.Sprintf("att_%d", time.Now().UnixNano())
		ctx = WithOperationExecutionMeta(ctx, meta)
	}
	return m.execute(ctx, name, args, true, RegistryBinding{}, nil)
}

type nativeUserActionKey struct{}

// Only ExecuteUserAction supplies this authority; model JSON cannot set it.
func IsNativeUserAction(ctx context.Context) bool {
	value, _ := ctx.Value(nativeUserActionKey{}).(bool)
	return value
}

// [Manager.execute] Tác dụng: Thực thi tác vụ execute | Gọi tới: ctx.Err, m.CanonicalToolName, normalizeToolArgs, tool.Handler.
func (m *Manager) execute(ctx context.Context, name string, args map[string]any, userAction bool, binding RegistryBinding, admitted *bool) (string, error) {
	ctx = context.WithValue(ctx, nativeUserActionKey{}, userAction)
	if err := ctx.Err(); err != nil {
		return "", err
	}
	// 1. Tự động bóc tách namespace (ví dụ: default_api:view_file -> view_file, tools:read_file -> read_file)
	cleanName := name
	if idx := strings.LastIndex(name, ":"); idx != -1 {
		cleanName = name[idx+1:]
	}
	m.mu.RLock()
	canonicalName := m.canonicalToolNameLocked(cleanName)
	if binding.manager != nil {
		if !m.registryBindingCurrentLocked(binding) || name != binding.canonical {
			m.mu.RUnlock()
			return "", ErrStaleRegistryBinding
		}
		// Selecting the exact handler under the revision lock is the dispatch
		// admission point. A subsequent registry edit cannot substitute it.
		handler := m.tools[binding.canonical].Handler
		m.mu.RUnlock()
		*admitted = true
		return handler(ctx, normalizeToolArgs(args))
	}
	if !userAction && m.disabled[canonicalName] {
		m.mu.RUnlock()
		return "", fmt.Errorf("tool %q is disabled in IDE settings", canonicalName)
	}
	tool, exists := m.tools[name]
	if !exists {
		tool, exists = m.tools[cleanName]
	}
	if !exists {
		tool, exists = m.tools[canonicalName]
	}
	if !exists {
		if targetName, ok := m.aliases[name]; ok {
			tool, exists = m.tools[targetName]
		} else if targetName, ok := m.aliases[cleanName]; ok {
			tool, exists = m.tools[targetName]
		} else {
			for alias, targetName := range m.aliases {
				if strings.EqualFold(alias, cleanName) {
					tool, exists = m.tools[targetName]
					break
				}
			}
		}
	}
	m.mu.RUnlock()

	if !exists {
		return "", fmt.Errorf("công cụ '%s' chưa được đăng ký trong hệ thống", name)
	}

	// 2. Tự động chuẩn hóa tham số (Argument Normalization) giữa các chuẩn schema Antigravity, Claude Code, Cline và OpenAI Codex
	normalizedArgs := normalizeToolArgs(args)

	// Nếu công cụ yêu cầu quyền xác thực (RequiresAuth), hệ thống có thể phát sự kiện lên giao diện để người dùng bấm đồng ý
	return tool.Handler(ctx, normalizedArgs)
}

// normalizeToolArgs maps equivalent arguments across supported agent tool protocols.
// [normalizeToolArgs] Tác dụng: Chuẩn hóa dữ liệu công cụ (Tool Call) args | Tệp: internal/capabilities/manager.go.
func normalizeToolArgs(args map[string]any) map[string]any {
	if args == nil {
		return make(map[string]any)
	}
	res := make(map[string]any, len(args)+6)
	for k, v := range args {
		res[k] = v
	}

	// Chuẩn hóa path / TargetFile / AbsolutePath
	if _, ok := res["path"]; !ok {
		for _, alt := range []string{"TargetFile", "targetFile", "AbsolutePath", "absolutePath", "filePath", "file_path", "file"} {
			if v, found := res[alt]; found && v != "" {
				res["path"] = v
				break
			}
		}
	}
	// Chuẩn hóa content / CodeContent
	if _, ok := res["content"]; !ok {
		for _, alt := range []string{"CodeContent", "codeContent", "code"} {
			if v, found := res[alt]; found && v != "" {
				res["content"] = v
				break
			}
		}
	}
	// Chuẩn hóa target / TargetContent
	if _, ok := res["target"]; !ok {
		for _, alt := range []string{"TargetContent", "targetContent", "old_string", "old_str"} {
			if v, found := res[alt]; found && v != "" {
				res["target"] = v
				break
			}
		}
	}
	// Chuẩn hóa replacement / ReplacementContent
	if _, ok := res["replacement"]; !ok {
		for _, alt := range []string{"ReplacementContent", "replacementContent", "new_string", "new_str"} {
			if v, found := res[alt]; found && v != "" {
				res["replacement"] = v
				break
			}
		}
	}
	// Chuẩn hóa replacements / ReplacementChunks
	if _, ok := res["replacements"]; !ok {
		for _, alt := range []string{"ReplacementChunks", "replacementChunks", "chunks"} {
			if v, found := res[alt]; found {
				res["replacements"] = v
				break
			}
		}
	}
	// Chuẩn hóa command / CommandLine
	if _, ok := res["command"]; !ok {
		for _, alt := range []string{"CommandLine", "commandLine", "cmd"} {
			if v, found := res[alt]; found && v != "" {
				res["command"] = v
				break
			}
		}
	}
	// Chuẩn hóa cwd / Cwd
	if _, ok := res["cwd"]; !ok {
		if v, found := res["Cwd"]; found && v != "" {
			res["cwd"] = v
		}
	}
	// Chuẩn hóa wait_ms / WaitMsBeforeAsync
	if _, ok := res["wait_ms"]; !ok {
		for _, alt := range []string{"WaitMsBeforeAsync", "waitMsBeforeAsync", "timeout"} {
			if v, found := res[alt]; found {
				res["wait_ms"] = v
				break
			}
		}
	}
	// Chuẩn hóa query / Query
	if _, ok := res["query"]; !ok {
		for _, alt := range []string{"Query", "pattern"} {
			if v, found := res[alt]; found && v != "" {
				res["query"] = v
				break
			}
		}
	}
	// Chuẩn hóa question / Question
	if _, ok := res["question"]; !ok {
		if v, found := res["Question"]; found && v != "" {
			res["question"] = v
		}
	}
	// Chuẩn hóa action / Action
	if _, ok := res["action"]; !ok {
		if v, found := res["Action"]; found && v != "" {
			res["action"] = v
		}
	}
	// Chuẩn hóa task_id / TaskId
	if _, ok := res["task_id"]; !ok {
		for _, alt := range []string{"TaskId", "taskId"} {
			if v, found := res[alt]; found && v != "" {
				res["task_id"] = v
				break
			}
		}
	}

	return res
}

// defaultToolRegistryDescriptors chứa cấu hình metadata gốc cho các Tool của hệ thống tại thời điểm đăng ký.
var defaultToolRegistryDescriptors = map[string]ToolDescriptor{
	"read_file":             {ID: "read_file", Effects: []EffectKind{EffectRead}},
	"list_dir":              {ID: "list_dir", Effects: []EffectKind{EffectRead}},
	"find_files":            {ID: "find_files", Effects: []EffectKind{EffectRead}},
	"grep_search":           {ID: "grep_search", Effects: []EffectKind{EffectRead}},
	"extract_symbols":       {ID: "extract_symbols", Effects: []EffectKind{EffectRead}},
	"search_web":            {ID: "search_web", Effects: []EffectKind{EffectRead}},
	"fetch_web_request":     {ID: "fetch_web_request", Effects: []EffectKind{EffectRead}},
	"fetch_web_browser":     {ID: "fetch_web_browser", Effects: []EffectKind{EffectRead}},
	"vision_analyze":        {ID: "vision_analyze", Effects: []EffectKind{EffectRead}},
	"session_search":        {ID: "session_search", Effects: []EffectKind{EffectRead}},
	"diagnose_session":      {ID: "diagnose_session", Effects: []EffectKind{EffectRead}},
	"skills_list":           {ID: "skills_list", Effects: []EffectKind{EffectRead}},
	"skill_view":            {ID: "skill_view", Effects: []EffectKind{EffectRead}},
	"list_mcp_tools":        {ID: "list_mcp_tools", Effects: []EffectKind{EffectRead}},
	"list_mcp_resources":    {ID: "list_mcp_resources", Effects: []EffectKind{EffectRead}},
	"read_mcp_resource":     {ID: "read_mcp_resource", Effects: []EffectKind{EffectRead}},
	"tool_search":           {ID: "tool_search", Effects: []EffectKind{EffectRead}},
	"tool_describe":         {ID: "tool_describe", Effects: []EffectKind{EffectRead}},
	"ask_question":          {ID: "ask_question", Effects: []EffectKind{EffectRead}},
	"attempt_completion":    {ID: "attempt_completion", Effects: []EffectKind{EffectRead}},
	"write_file":            {ID: "write_file", Effects: []EffectKind{EffectFileWrite}},
	"edit_file":             {ID: "edit_file", Effects: []EffectKind{EffectFileWrite}},
	"file_ops":              {ID: "file_ops", Effects: []EffectKind{EffectFileWrite}},
	"delete_file":           {ID: "delete_file", Effects: []EffectKind{EffectFileWrite}, RequiresApproval: true},
	"move_file":             {ID: "move_file", Effects: []EffectKind{EffectFileWrite}},
	"schedule":              {ID: "schedule", Effects: []EffectKind{EffectSchedule}, RequiresApproval: true},
	"run_command":           {ID: "run_command", Effects: []EffectKind{EffectSystem}, RequiresApproval: true},
	"manage_task":           {ID: "manage_task", Effects: []EffectKind{EffectRead, EffectSystem}},
	"desktop_control":       {ID: "desktop_control", Effects: []EffectKind{EffectRead, EffectSystem}, RequiresApproval: true},
	"agent_desktop_command": {ID: "agent_desktop_command", Effects: []EffectKind{EffectRead, EffectSystem}, RequiresApproval: true},
	"ide_control":           {ID: "ide_control", Effects: []EffectKind{EffectSystem}},
	"spawn_subagent":        {ID: "spawn_subagent", Effects: []EffectKind{EffectSystem}},
	"manage_subagent":       {ID: "manage_subagent", Effects: []EffectKind{EffectRead, EffectSystem}},
	"delegate_task":         {ID: "delegate_task", Effects: []EffectKind{EffectSystem}},
	"execute_code":          {ID: "execute_code", Effects: []EffectKind{EffectSystem}},
	"tool_forge":            {ID: "tool_forge", Effects: []EffectKind{EffectSystem}, RequiresApproval: true},
	"skill_manage":          {ID: "skill_manage", Effects: []EffectKind{EffectSystem}},
	"manage_mcp_server":     {ID: "manage_mcp_server", Effects: []EffectKind{EffectRead, EffectSystem}, RequiresApproval: true},
	"extension_catalog":     {ID: "extension_catalog", Effects: []EffectKind{EffectRead, EffectSystem}, RequiresApproval: true},
	"git_action":            {ID: "git_action", Effects: []EffectKind{EffectRead, EffectExternal, EffectFileWrite}},
	"git_status":            {ID: "git_status", Effects: []EffectKind{EffectRead}},
	"git_diff":              {ID: "git_diff", Effects: []EffectKind{EffectRead}},
	"git_commit":            {ID: "git_commit", Effects: []EffectKind{EffectExternal, EffectFileWrite}, RequiresApproval: true},
	"git_checkout":          {ID: "git_checkout", Effects: []EffectKind{EffectFileWrite}},
	"browser_control":       {ID: "browser_control", Effects: []EffectKind{EffectRead, EffectExternal}},
	// send_file can create content and convert an existing document in place.
	// Treat it conservatively as a writer even when content was omitted.
	"send_file":           {ID: "send_file", Effects: []EffectKind{EffectExternal, EffectFileWrite}},
	"generate_image":      {ID: "generate_image", Effects: []EffectKind{EffectExternal}},
	"call_mcp_tool":       {ID: "call_mcp_tool", Effects: []EffectKind{EffectRead, EffectExternal}},
	"research_synthesis":  {ID: "research_synthesis", Effects: []EffectKind{EffectRead, EffectExternal}},
	"vanguard_team":       {ID: "vanguard_team", Effects: []EffectKind{EffectExternal, EffectSystem}},
	"memory":              {ID: "memory", Effects: []EffectKind{EffectRead, EffectExternal}},
	"remember_lesson":     {ID: "remember_lesson", Effects: []EffectKind{EffectExternal}},
	"remember_preference": {ID: "remember_preference", Effects: []EffectKind{EffectExternal}},
	"todo_list":           {ID: "todo_list", Effects: []EffectKind{EffectExternal}},
}

// BuildToolDescriptor tạo ToolDescriptor chuẩn cho một ToolDefinition khi đăng ký vào Registry.
func BuildToolDescriptor(def ToolDefinition) ToolDescriptor {
	name := strings.TrimSpace(def.Name)
	if idx := strings.LastIndex(name, ":"); idx >= 0 {
		name = name[idx+1:]
	}
	canonical := name
	if aliasTarget, ok := compatibilityAliases[strings.ToLower(name)]; ok {
		canonical = aliasTarget
	}
	if len(def.Effects) > 0 {
		return ToolDescriptor{
			ID:               name,
			Effects:          append([]EffectKind(nil), def.Effects...),
			RequiresApproval: def.RequiresAuth,
		}
	}
	if preset, ok := defaultToolRegistryDescriptors[strings.ToLower(canonical)]; ok {
		out := ToolDescriptor{
			ID:               name,
			Effects:          append([]EffectKind(nil), preset.Effects...),
			RequiresApproval: def.RequiresAuth || preset.RequiresApproval,
		}
		return out
	}
	lowerName := strings.ToLower(canonical)
	lowerCat := strings.ToLower(strings.TrimSpace(def.Category))
	switch {
	case strings.HasPrefix(lowerName, "mcp__") || strings.HasPrefix(lowerName, "mcp_") || strings.HasPrefix(lowerCat, "mcp"):
		if strings.Contains(lowerName, "get") || strings.Contains(lowerName, "list") || strings.Contains(lowerName, "search") || strings.Contains(lowerName, "read") || strings.Contains(lowerName, "find") {
			return ToolDescriptor{ID: name, Effects: []EffectKind{EffectRead, EffectExternal}, RequiresApproval: def.RequiresAuth}
		}
		return ToolDescriptor{ID: name, Effects: []EffectKind{EffectExternal}, RequiresApproval: def.RequiresAuth}
	case lowerCat == "search":
		return ToolDescriptor{ID: name, Effects: []EffectKind{EffectRead}, RequiresApproval: def.RequiresAuth}
	case lowerCat == "fs":
		return ToolDescriptor{ID: name, Effects: []EffectKind{EffectFileWrite}, RequiresApproval: def.RequiresAuth}
	case lowerCat == "terminal":
		return ToolDescriptor{ID: name, Effects: []EffectKind{EffectSystem}, RequiresApproval: def.RequiresAuth}
	default:
		return ToolDescriptor{ID: name, Effects: []EffectKind{EffectExternal}, RequiresApproval: def.RequiresAuth}
	}
}

// GetDescriptor trả về ToolDescriptor từ Registry của Manager (hoặc descriptor mặc định nếu chưa khởi tạo Manager).
func (m *Manager) GetDescriptor(name string) (ToolDescriptor, bool) {
	if m != nil {
		canonical := m.CanonicalToolName(name)
		m.mu.RLock()
		desc, ok := m.descriptors[canonical]
		if !ok {
			desc, ok = m.descriptors[name]
		}
		m.mu.RUnlock()
		if ok {
			desc.Effects = append([]EffectKind(nil), desc.Effects...)
			return desc, true
		}
	}
	clean := strings.TrimSpace(name)
	if idx := strings.LastIndex(clean, ":"); idx >= 0 {
		clean = clean[idx+1:]
	}
	if aliasTarget, ok := compatibilityAliases[strings.ToLower(clean)]; ok {
		clean = aliasTarget
	}
	if preset, ok := defaultToolRegistryDescriptors[strings.ToLower(clean)]; ok {
		preset.Effects = append([]EffectKind(nil), preset.Effects...)
		return preset, true
	}
	if strings.HasPrefix(strings.ToLower(clean), "mcp__") || strings.HasPrefix(strings.ToLower(clean), "mcp_") || strings.HasPrefix(strings.ToLower(clean), "custom_") {
		return BuildToolDescriptor(ToolDefinition{Name: clean, Category: "mcp"}), true
	}
	return ToolDescriptor{}, false
}

// ResolveToolCallEffects xác định chính xác tập hợp EffectKind mà một lệnh gọi công cụ cụ thể tạo ra
// dựa trên ToolDescriptor trong Registry và tham số cấu trúc của lệnh gọi (ví dụ action="list" vs CronExpression).
func ResolveToolCallEffects(manager *Manager, name string, args map[string]any) []EffectKind {
	clean := strings.TrimSpace(name)
	if idx := strings.LastIndex(clean, ":"); idx >= 0 {
		clean = clean[idx+1:]
	}
	if manager != nil {
		clean = manager.CanonicalToolName(clean)
	} else if aliasTarget, ok := compatibilityAliases[strings.ToLower(clean)]; ok {
		clean = aliasTarget
	}
	lower := strings.ToLower(clean)
	if manager != nil && strings.HasPrefix(lower, "mcp__") {
		manager.mu.RLock()
		tool := manager.tools[clean]
		manager.mu.RUnlock()
		if tool.Definition.LocalAgentDesktop && IsAgentDesktopInventory(args) {
			// The local adapter rejects non-observation options before launch.
			return []EffectKind{EffectRead}
		}
	}

	action := ""
	if args != nil {
		if v, ok := args["action"].(string); ok && strings.TrimSpace(v) != "" {
			action = strings.ToLower(strings.TrimSpace(v))
		} else if v, ok := args["Action"].(string); ok && strings.TrimSpace(v) != "" {
			action = strings.ToLower(strings.TrimSpace(v))
		}
	}

	switch lower {
	case "tool_forge":
		if action == "list" {
			return []EffectKind{EffectRead}
		}
		return []EffectKind{EffectExternal}
	case "schedule":
		if action == "list" || action == "status" {
			return []EffectKind{EffectRead}
		}
		return []EffectKind{EffectSchedule}
	case "git_action":
		switch action {
		case "status", "diff", "log", "branch":
			return []EffectKind{EffectRead}
		case "commit", "push", "pull", "merge", "rebase":
			return []EffectKind{EffectExternal, EffectFileWrite}
		case "checkout", "reset", "stash":
			return []EffectKind{EffectFileWrite}
		default:
			return []EffectKind{EffectExternal}
		}
	case "manage_mcp_server", "extension_catalog":
		switch action {
		case "list", "search", "installed", "status", "find", "discover":
			return []EffectKind{EffectRead}
		default:
			return []EffectKind{EffectSystem}
		}
	case "desktop_control":
		return []EffectKind{EffectSystem}
	case "agent_desktop_command":
		switch action {
		case "screenshot", "list_apps", "snapshot", "find", "get":
			return []EffectKind{EffectRead}
		default:
			return []EffectKind{EffectSystem}
		}
	case "ide_control":
		switch action {
		case "status", "list_models", "task_status":
			return []EffectKind{EffectRead}
		default:
			return []EffectKind{EffectSystem}
		}
	case "manage_task":
		switch action {
		case "list", "status", "logs", "":
			return []EffectKind{EffectRead}
		default:
			return []EffectKind{EffectSystem}
		}
	case "browser_control":
		browserAction, _ := args["action"].(string)
		browserAction = strings.ToLower(strings.TrimSpace(browserAction))
		expression, _ := args["expression"].(string)
		if BrowserObservationScript(browserAction, expression) != "" {
			return []EffectKind{EffectRead}
		}
		switch browserAction {
		case "tabs", "screenshot", "read", "extract":
			return []EffectKind{EffectRead}
		default:
			return []EffectKind{EffectRead, EffectExternal}
		}
	case "memory":
		switch action {
		case "get", "list", "search", "read":
			return []EffectKind{EffectRead}
		default:
			return []EffectKind{EffectExternal}
		}
	case "execute_code":
		if IsPureComputationExecuteCode(args) {
			return []EffectKind{EffectRead}
		}
		return []EffectKind{EffectSystem}
	}

	if desc, ok := manager.GetDescriptor(clean); ok && len(desc.Effects) > 0 {
		return desc.Effects
	}
	return nil
}

// AgentDesktopWindowInventoryArgs accepts only options that cannot write files,
// focus windows or deliver input. The CLI already emits JSON for list-windows.
func AgentDesktopWindowInventoryArgs(args map[string]any) ([]string, bool) {
	command, _ := args["command"].(string)
	switch strings.TrimSpace(command) {
	case "list-windows", "list-apps":
		return agentDesktopObservationArgs(args, true, "--app", "--timeout-ms")
	case "list-displays", "status":
		return agentDesktopObservationArgs(args, true)
	default:
		return nil, false
	}
}

// IsAgentDesktopInventory identifies the CLI operations that the host routes
// through the closed inventory argument parser, even if input is invalid.
func IsAgentDesktopInventory(args map[string]any) bool {
	command, _ := args["command"].(string)
	switch strings.TrimSpace(command) {
	case "list-windows", "list-apps", "list-displays", "status":
		return true
	default:
		return false
	}
}

// AgentDesktopScreenshotArgs allows capture into memory only; TTG chooses the
// destination after validating the image. Capture still requires MCP approval.
func AgentDesktopScreenshotArgs(args map[string]any) ([]string, bool) {
	clean, ok := agentDesktopObservationArgs(args, false, "--app", "--window-id", "--window", "--screen")
	for i := 0; i < len(clean); i++ {
		key, _, inline := strings.Cut(clean[i], "=")
		if key == "--window" {
			clean[i] = "--window-id" + strings.TrimPrefix(clean[i], "--window")
		}
		if !inline {
			i++
		}
	}
	return clean, ok
}

// AgentDesktopFocusArgs accepts the single explicit window target for readback.
func AgentDesktopFocusArgs(args map[string]any) ([]string, bool) {
	return agentDesktopObservationArgs(args, false, "--window-id")
}

func agentDesktopObservationArgs(args map[string]any, inventory bool, allowed ...string) ([]string, bool) {
	var values []string
	switch raw := args["args"].(type) {
	case nil:
	case []string:
		values = raw
	case []any:
		for _, item := range raw {
			value, ok := item.(string)
			if !ok {
				return nil, false
			}
			values = append(values, value)
		}
	default:
		return nil, false
	}
	var clean []string
	for i := 0; i < len(values); i++ {
		value := values[i]
		if value == "--json" || (inventory && value == "--compact") {
			continue
		}
		key, parameter, inline := strings.Cut(value, "=")
		if !slices.Contains(allowed, key) {
			return nil, false
		}
		if inline {
			if strings.TrimSpace(parameter) == "" {
				return nil, false
			}
			clean = append(clean, value)
			continue
		}
		if i+1 >= len(values) || strings.TrimSpace(values[i+1]) == "" || strings.HasPrefix(values[i+1], "-") {
			return nil, false
		}
		clean = append(clean, value, values[i+1])
		i++
	}
	return clean, true
}

var (
	pureGoLeadingPkgRe = regexp.MustCompile(`(?m)^\s*package\s+[A-Za-z_][A-Za-z0-9_]*\s*(?:;|\r?\n|$)`)
	pureGoImportDeclRe = regexp.MustCompile(`(?ms)^[\t ]*import[\t ]*(?:\([^)]*\)|(?:[[:alpha:]_][[:alnum:]_]*[\t ]+)?"[^"\n]+")`)
)

// IsAllowedPureGoImport reports whether importPath is on the explicit pure-computation
// standard library allowlist (zero host filesystem, OS, network, env, reflection,
// runtime, flag, log, unsafe, plugin, or RPC bridge packages).
func IsAllowedPureGoImport(importPath string) bool {
	switch importPath {
	case "bufio", "bytes", "cmp",
		"container/heap", "container/list", "container/ring",
		"crypto/md5", "crypto/sha1", "crypto/sha256", "crypto/sha512",
		"encoding/ascii85", "encoding/base32", "encoding/base64", "encoding/binary",
		"encoding/csv", "encoding/hex", "encoding/json", "encoding/xml",
		"errors", "fmt",
		"hash", "hash/adler32", "hash/crc32", "hash/crc64", "hash/fnv",
		"io", "iter", "maps",
		"math", "math/big", "math/bits", "math/cmplx", "math/rand", "math/rand/v2",
		"regexp", "regexp/syntax",
		"slices", "sort", "strconv", "strings",
		"sync", "sync/atomic",
		"time",
		"unicode", "unicode/utf16", "unicode/utf8":
		return true
	default:
		return false
	}
}

// IsRestrictedGoKernelImport reports whether importPath is blocked inside the sandboxed Go kernel.
func IsRestrictedGoKernelImport(importPath string) bool {
	if strings.HasPrefix(importPath, "github.com/traefik/yaegi/") ||
		strings.HasPrefix(importPath, "ttgide/") ||
		strings.HasPrefix(importPath, "net/") || strings.HasPrefix(importPath, "os/") ||
		strings.HasPrefix(importPath, "syscall/") || strings.HasPrefix(importPath, "archive/") ||
		strings.HasPrefix(importPath, "debug/") || strings.HasPrefix(importPath, "testing/") ||
		strings.HasPrefix(importPath, "runtime/") || strings.HasPrefix(importPath, "database/sql") {
		return true
	}
	switch importPath {
	case "os", "os/exec", "io/ioutil", "net", "syscall", "unsafe", "plugin",
		"path/filepath", "go/parser", "go/importer", "go/build", "text/template",
		"html/template", "log/syslog", "crypto/tls", "crypto/x509", "mime/multipart",
		"runtime/debug", "testing":
		return true
	default:
		return false
	}
}

// StripLeadingGoPackageClause removes an optional leading `package <ident>` clause from a Go code cell.
func StripLeadingGoPackageClause(code string) string {
	loc := pureGoLeadingPkgRe.FindStringIndex(code)
	if loc == nil {
		return code
	}
	if strings.TrimSpace(code[:loc[0]]) != "" {
		return code
	}
	return code[loc[1]:]
}

// HasDisallowedPureGoConstruct inspects code for non-allowlisted imports, nested Tool/toolbridge RPC
// references, or background goroutines that are prohibited in pure-computation sandbox mode.
// ValidatePureGoCellSyntax accepts declarations and statement cells. It does not authorize execution.
func ValidatePureGoCellSyntax(code string) error {
	body := StripLeadingGoPackageClause(code)
	if _, err := parser.ParseFile(token.NewFileSet(), "<tool>", "package main\n"+body, 0); err == nil {
		return nil
	}
	statements := pureGoImportDeclRe.ReplaceAllString(body, "")
	_, err := parser.ParseFile(token.NewFileSet(), "<tool>", "package main\nfunc check(){\n"+statements+"\n}", 0)
	return err
}

func HasDisallowedPureGoConstruct(code string) bool {
	trimmed := strings.TrimSpace(code)
	if trimmed == "" || len(code) > 200*1024 {
		return true
	}
	body := StripLeadingGoPackageClause(code)
	cleanBytes := []byte(body)
	for _, loc := range pureGoImportDeclRe.FindAllIndex(cleanBytes, -1) {
		if loc[0] >= loc[1] || loc[1] > len(cleanBytes) {
			continue
		}
		decl := string(cleanBytes[loc[0]:loc[1]])
		impFile, err := parser.ParseFile(token.NewFileSet(), "<imports>", "package main\n"+decl, parser.AllErrors)
		if err != nil {
			return true
		}
		for _, d := range impFile.Decls {
			gen, ok := d.(*ast.GenDecl)
			if !ok || gen.Tok != token.IMPORT {
				continue
			}
			for _, raw := range gen.Specs {
				spec, ok := raw.(*ast.ImportSpec)
				if !ok || spec.Path == nil {
					return true
				}
				impPath, uErr := strconv.Unquote(spec.Path.Value)
				if uErr != nil || !IsAllowedPureGoImport(impPath) {
					return true
				}
			}
		}
		for i := loc[0]; i < loc[1]; i++ {
			if cleanBytes[i] != '\r' && cleanBytes[i] != '\n' {
				cleanBytes[i] = ' '
			}
		}
	}
	rest := string(cleanBytes)
	inspectAST := func(node ast.Node) bool {
		disallowed := false
		ast.Inspect(node, func(n ast.Node) bool {
			if disallowed || n == nil {
				return false
			}
			switch v := n.(type) {
			case *ast.GoStmt:
				disallowed = true
				return false
			case *ast.ImportSpec:
				if v.Path != nil {
					if impPath, err := strconv.Unquote(v.Path.Value); err != nil || !IsAllowedPureGoImport(impPath) {
						disallowed = true
						return false
					}
				}
			case *ast.Ident:
				if v.Name == "Tool" || v.Name == "toolbridge" {
					disallowed = true
					return false
				}
			}
			return true
		})
		return disallowed
	}
	if file, err := parser.ParseFile(token.NewFileSet(), "<cell>", "package main\n"+rest, parser.AllErrors); err == nil && file != nil {
		return inspectAST(file)
	}
	if wrapped, err := parser.ParseFile(token.NewFileSet(), "<cell>", "package main\nfunc __ttg_pure_check() {\n"+rest+"\n}", parser.AllErrors); err == nil && wrapped != nil {
		return inspectAST(wrapped)
	}
	// Unparseable cell: block if it mentions Tool/toolbridge/import of restricted packages; otherwise allow
	// the isolated RPC-disabled Yaegi kernel to surface a clean Go syntax error without side effects.
	lower := strings.ToLower(code)
	if strings.Contains(code, "Tool") || strings.Contains(lower, "toolbridge") || strings.Contains(lower, "import") {
		return true
	}
	return false
}

// HasExplicitZeroMaxToolCalls reports whether args explicitly sets max_tool_calls to 0.
func HasExplicitZeroMaxToolCalls(args map[string]any) bool {
	if args == nil {
		return false
	}
	raw, exists := args["max_tool_calls"]
	if !exists || raw == nil {
		return false
	}
	switch v := raw.(type) {
	case int:
		return v == 0
	case int64:
		return v == 0
	case float64:
		return v == 0
	case json.Number:
		n, err := v.Int64()
		return err == nil && n == 0
	default:
		return false
	}
}

// IsPureComputationExecuteCode reports whether an execute_code invocation explicitly requests
// pure-computation mode (max_tool_calls == 0) with zero nested RPC or restricted host imports.
func IsPureComputationExecuteCode(args map[string]any) bool {
	if !HasExplicitZeroMaxToolCalls(args) {
		return false
	}
	code, _ := args["code"].(string)
	if strings.TrimSpace(code) == "" {
		return false
	}
	return !HasDisallowedPureGoConstruct(code)
}

// HasToolEffect kiểm tra xem lệnh gọi công cụ có tạo ra EffectKind chỉ định hay không.
func HasToolEffect(manager *Manager, name string, args map[string]any, target EffectKind) bool {
	for _, eff := range ResolveToolCallEffects(manager, name, args) {
		if eff == target {
			return true
		}
	}
	return false
}

// HasAnyToolEffect kiểm tra xem lệnh gọi công cụ có tạo ra bất kỳ EffectKind nào trong danh sách hay không.
func HasAnyToolEffect(manager *Manager, name string, args map[string]any, targets ...EffectKind) bool {
	effects := ResolveToolCallEffects(manager, name, args)
	for _, eff := range effects {
		for _, target := range targets {
			if eff == target {
				return true
			}
		}
	}
	return false
}
