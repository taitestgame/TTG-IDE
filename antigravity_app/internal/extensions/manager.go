// ============================================================================
// TỆP: internal/extensions/manager.go
// MỤC ĐÍCH: Manager extension: tải/lưu trạng thái, cài, bật/tắt, gỡ và đăng ký skill/máy chủ MCP.
// LIÊN KẾT: Dùng capabilities.Manager, mcp.Manager, Install và logger; được app và tool.go gọi.
// ============================================================================

package extensions

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"ttgide/internal/capabilities"
	"ttgide/internal/capabilities/tools/mcp"
	"ttgide/internal/logger"
)

// State is the persisted per-package record. The manifest is copied in so an
// uninstall still works when the catalog moves on.
// [State] Cấu trúc dữ liệu (struct) biểu diễn state (internal/extensions/manager.go).
type State struct {
	Manifest Manifest `json:"manifest"`
	Enabled  bool     `json:"enabled"`
	Root     string   `json:"root"`
	Servers  []string `json:"servers,omitempty"`
	Skills   []string `json:"skills,omitempty"`
	Warnings []string `json:"warnings,omitempty"`
}

// Binding is one capability a package contributed to the live capability
// manager. It is persisted so the tool can be unregistered by name after a
// restart or after the package files are already gone.
// [Binding] Cấu trúc dữ liệu (struct) biểu diễn binding (internal/extensions/manager.go).
type Binding struct {
	Package string `json:"package"`
	Kind    string `json:"kind"`
	Name    string `json:"name"`
	Root    string `json:"root"`
}

// [stateFile] Cấu trúc dữ liệu (struct) biểu diễn state tệp tin (internal/extensions/manager.go).
type stateFile struct {
	Version  int       `json:"version"`
	Packages []State   `json:"packages"`
	Bindings []Binding `json:"bindings,omitempty"`
}

const stateVersion = 1

// Manager owns installed extension packages for one workspace. Installing
// reads mcp.json and skills/*; it never runs package code.
// [Manager] Cấu trúc dữ liệu (struct) biểu diễn manager (internal/extensions/manager.go).
type Manager struct {
	root     string
	state    string
	catalog  string
	mu       sync.Mutex
	records  map[string]State
	bindings []Binding
	// fetch is the package fetcher. Production uses Install (git clone at the
	// pinned SHA); tests swap in a local reader so no network is involved.
	fetch func(context.Context, Manifest, string) (*Package, error)
	// cm receives the package skill tools. Nil until Attach.
	cm *capabilities.Manager
	// onChange fires after any change that alters the offered skill set.
	onChange func()
}

// NewManager opens (or creates) the extension store for a workspace.
// [NewManager] Tác dụng: Khởi tạo đối tượng mới cho manager | Tệp: internal/extensions/manager.go.
func NewManager(workspace string) *Manager {
	root := filepath.Join(workspace, ".ttgide", "extensions")
	return &Manager{
		root:    root,
		state:   filepath.Join(root, "state.json"),
		catalog: filepath.Join(root, "catalog.json"),
		records: make(map[string]State),
		fetch:   Install,
	}
}

// Root is where installed packages live.
// [Manager.Root] Tác dụng: Xử lý nghiệp vụ root | Tệp: internal/extensions/manager.go.
func (m *Manager) Root() string { return m.root }

// SetChangeHook installs a callback fired whenever the enabled skill set
// changes, so a context engine can refresh its extra skill roots.
// [Manager.SetChangeHook] Tác dụng: Thiết lập cấu hình / giá trị cho change hook | Tệp: internal/extensions/manager.go.
func (m *Manager) SetChangeHook(hook func()) {
	m.mu.Lock()
	m.onChange = hook
	m.mu.Unlock()
}

// Attach wires the workspace capability manager. Already-installed packages
// have their MCP servers and skill tools registered immediately, so a restart
// restores the same live surface the previous session had.
// [Manager.Attach] Tác dụng: Xử lý nghiệp vụ attach | Gọi tới: m.Load, logger.Log, err.Error, mcp.GetManager, m.List, m.applyRecord, readInstalledMCP, m.registerServers, m.Catalog, RegisterCatalogTool, m.notify.
func (m *Manager) Attach(cm *capabilities.Manager, workspace string) {
	if cm == nil {
		return
	}
	m.mu.Lock()
	m.cm = cm
	m.mu.Unlock()
	if err := m.Load(); err != nil {
		logger.Log("WARN", "Extensions", "cannot load extension state: "+err.Error())
	}
	mcpManager := mcp.GetManager(workspace)
	for _, record := range m.List() {
		if !record.Enabled {
			continue
		}
		m.applyRecord(record)
		if cfg, err := readInstalledMCP(record.Root); err == nil && cfg != nil {
			m.registerServers(cfg.Servers, record.Manifest.Name, mcpManager)
		}
	}
	catalog, err := m.Catalog()
	if err != nil {
		logger.Log("WARN", "Extensions", "cannot read extension catalog: "+err.Error())
	}
	RegisterCatalogTool(cm, m, catalog, mcpManager)
	m.notify()
}

// [Manager.notify] Tác dụng: Xử lý nghiệp vụ notify | Gọi tới: hook.
func (m *Manager) notify() {
	m.mu.Lock()
	hook := m.onChange
	m.mu.Unlock()
	if hook != nil {
		hook()
	}
}

// Load reads state.json. A corrupt file is reported and treated as empty so a
// bad write cannot brick the workspace.
// [Manager.Load] Tác dụng: Nạp dữ liệu load | Gọi tới: os.ReadFile, os.IsNotExist, json.Unmarshal, logger.Log, m.containsPath.
func (m *Manager) Load() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.records = make(map[string]State)
	m.bindings = nil
	data, err := os.ReadFile(m.state)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	var file stateFile
	if err := json.Unmarshal(data, &file); err != nil || file.Version != stateVersion {
		logger.Log("WARN", "Extensions", "extension state is unreadable; starting empty")
		return nil
	}
	for _, record := range file.Packages {
		// A tampered state file must not be able to point Uninstall at an
		// arbitrary directory; only paths inside the extension root load.
		if !m.containsPath(record.Root) {
			logger.Log("WARN", "Extensions", "dropping package "+record.Manifest.Name+" with a root outside the extension store")
			continue
		}
		m.records[record.Manifest.Name] = record
	}
	m.bindings = file.Bindings
	return nil
}

// containsPath reports whether path resolves inside the extension root. It is
// the guard that keeps a corrupted state file from turning Uninstall into an
// arbitrary os.RemoveAll.
// [Manager.containsPath] Tác dụng: Xử lý nghiệp vụ contains đường dẫn tệp | Gọi tới: filepath.Abs, filepath.EvalSymlinks, filepath.Rel.
func (m *Manager) containsPath(path string) bool {
	if strings.TrimSpace(path) == "" {
		return false
	}
	root, err := filepath.Abs(m.root)
	if err != nil {
		return false
	}
	target, err := filepath.Abs(path)
	if err != nil {
		return false
	}
	if resolved, resolveErr := filepath.EvalSymlinks(root); resolveErr == nil {
		root = resolved
	}
	if resolved, resolveErr := filepath.EvalSymlinks(target); resolveErr == nil {
		target = resolved
	}
	rel, err := filepath.Rel(root, target)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return true
}

// [Manager.saveLocked] Tác dụng: Lưu trữ dữ liệu locked | Gọi tới: os.MkdirAll, json.MarshalIndent, os.WriteFile, os.Rename.
func (m *Manager) saveLocked() error {
	if err := os.MkdirAll(m.root, 0o700); err != nil {
		return err
	}
	list := make([]State, 0, len(m.records))
	for _, record := range m.records {
		list = append(list, record)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Manifest.Name < list[j].Manifest.Name })
	data, err := json.MarshalIndent(stateFile{Version: stateVersion, Packages: list, Bindings: m.bindings}, "", "  ")
	if err != nil {
		return err
	}
	temp := m.state + ".tmp"
	if err := os.WriteFile(temp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(temp, m.state)
}

// List returns installed packages sorted by name.
// [Manager.List] Tác dụng: Liệt kê danh sách list | Tệp: internal/extensions/manager.go.
func (m *Manager) List() []State {
	m.mu.Lock()
	defer m.mu.Unlock()
	list := make([]State, 0, len(m.records))
	for _, record := range m.records {
		list = append(list, record)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Manifest.Name < list[j].Manifest.Name })
	return list
}

// SkillRoots returns the skills directories of enabled packages.
// [Manager.SkillRoots] Tác dụng: Xử lý nghiệp vụ kỹ năng chuyên môn (Skill) roots | Gọi tới: filepath.Dir.
func (m *Manager) SkillRoots() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var roots []string
	for _, record := range m.records {
		if !record.Enabled {
			continue
		}
		for _, skill := range record.Skills {
			roots = append(roots, filepath.Dir(skill))
		}
	}
	sort.Strings(roots)
	return roots
}

// Catalog reads the workspace catalog file. A missing file is an empty
// catalog, not an error, so a fresh workspace simply offers nothing.
// [Manager.Catalog] Tác dụng: Xử lý nghiệp vụ catalog | Gọi tới: ReadCatalogFile, os.IsNotExist.
func (m *Manager) Catalog() ([]Manifest, error) {
	entries, err := ReadCatalogFile(m.catalog)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	return entries, nil
}

// Install fetches, verifies and records a package, then registers its MCP
// servers and skill tools when it is enabled.
// [Manager.Install] Tác dụng: Xử lý nghiệp vụ install | Gọi tới: m.fetch, appendUnique, packageServerName, m.saveLocked, m.unregisterServers, m.registerServers, m.applyRecord, m.notify.
func (m *Manager) Install(ctx context.Context, manifest Manifest, mcpManager *mcp.Manager) (State, error) {
	pkg, err := m.fetch(ctx, manifest, m.root)
	if err != nil {
		return State{}, err
	}
	record := State{Manifest: manifest, Enabled: true, Root: pkg.Root, Skills: pkg.Skills}
	if pkg.MCP != nil {
		for _, server := range pkg.MCP.Servers {
			record.Servers = appendUnique(record.Servers, packageServerName(manifest.Name, server.Name))
		}
	}

	m.mu.Lock()
	previous := m.records[manifest.Name]
	m.records[manifest.Name] = record
	if err := m.saveLocked(); err != nil {
		if previous.Manifest.Name != "" {
			m.records[manifest.Name] = previous
		} else {
			delete(m.records, manifest.Name)
		}
		m.mu.Unlock()
		return State{}, err
	}
	m.mu.Unlock()

	// Servers are registered after the record is durable, so a failure leaves
	// a package that can be repaired by uninstalling rather than an orphan.
	// A reinstall drops the previous manifest's servers first; otherwise a
	// server removed upstream would linger in the live MCP configuration.
	if previous.Manifest.Name != "" {
		m.unregisterServers(previous, mcpManager)
	}
	if pkg.MCP != nil {
		m.registerServers(pkg.MCP.Servers, manifest.Name, mcpManager)
	}
	m.applyRecord(record)
	m.notify()
	return record, nil
}

// SetEnabled toggles a package. Disabling removes its MCP servers and skill
// tools from the live surface; enabling registers them again.
// [Manager.SetEnabled] Tác dụng: Thiết lập cấu hình / giá trị cho enabled | Gọi tới: readInstalledMCP, m.registerServers, m.applyRecord, m.unregisterServers, m.unapplyRecord, m.saveLocked, m.notify.
func (m *Manager) SetEnabled(name string, enabled bool, mcpManager *mcp.Manager) (State, error) {
	m.mu.Lock()
	record, ok := m.records[name]
	m.mu.Unlock()
	if !ok {
		return State{}, fmt.Errorf("package %q is not installed", name)
	}
	if record.Enabled == enabled {
		return record, nil
	}
	if enabled {
		cfg, err := readInstalledMCP(record.Root)
		if err != nil {
			return State{}, err
		}
		if cfg != nil {
			m.registerServers(cfg.Servers, name, mcpManager)
		}
		m.applyRecord(record)
	} else {
		m.unregisterServers(record, mcpManager)
		m.unapplyRecord(record)
	}
	m.mu.Lock()
	// Re-read under the lock: registerServers appends warnings to the stored
	// record, and writing the stale local copy would drop them.
	record = m.records[name]
	record.Enabled = enabled
	m.records[name] = record
	err := m.saveLocked()
	m.mu.Unlock()
	m.notify()
	return record, err
}

// Uninstall removes the package directory, every server it registered and
// every tool it contributed.
// [Manager.Uninstall] Tác dụng: Xử lý nghiệp vụ uninstall | Gọi tới: m.unregisterServers, m.unapplyRecord, m.containsPath, os.RemoveAll, m.saveLocked, m.notify.
func (m *Manager) Uninstall(name string, mcpManager *mcp.Manager) error {
	m.mu.Lock()
	record, ok := m.records[name]
	m.mu.Unlock()
	if !ok {
		return fmt.Errorf("package %q is not installed", name)
	}
	m.unregisterServers(record, mcpManager)
	m.unapplyRecord(record)
	if !m.containsPath(record.Root) {
		return fmt.Errorf("refusing to remove %q: outside the extension store", record.Root)
	}
	if err := os.RemoveAll(record.Root); err != nil {
		return fmt.Errorf("remove package files: %w", err)
	}
	m.mu.Lock()
	delete(m.records, name)
	err := m.saveLocked()
	m.mu.Unlock()
	m.notify()
	return err
}

// registerServers writes each package server into the MCP configuration under
// a namespaced name so two packages cannot collide.
// [Manager.registerServers] Tác dụng: Đăng ký năng lực / công cụ servers | Gọi tới: packageServerName, mcpManager.SaveServer, mcpManager.SaveRemoteServer, m.appendWarning.
func (m *Manager) registerServers(servers []MCPServer, packageName string, mcpManager *mcp.Manager) {
	if mcpManager == nil {
		return
	}
	for _, server := range servers {
		name := packageServerName(packageName, server.Name)
		var err error
		switch strings.ToLower(strings.TrimSpace(server.Transport)) {
		case "", "stdio":
			err = mcpManager.SaveServer(name, server.Command, server.Args, server.Env)
		case "streamable-http", "http":
			err = mcpManager.SaveRemoteServer(name, "streamable-http", server.URL, server.Headers, nil)
		case "sse":
			err = mcpManager.SaveRemoteServer(name, "sse", server.URL, server.Headers, nil)
		default:
			err = fmt.Errorf("unsupported transport %q", server.Transport)
		}
		if err != nil {
			m.appendWarning(packageName, fmt.Sprintf("server %s: %v", server.Name, err))
		}
	}
}

// [Manager.appendWarning] Tác dụng: Xử lý nghiệp vụ append warning | Gọi tới: appendUnique, m.saveLocked.
func (m *Manager) appendWarning(packageName, message string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	record, ok := m.records[packageName]
	if !ok {
		return
	}
	record.Warnings = appendUnique(record.Warnings, message)
	m.records[packageName] = record
	_ = m.saveLocked()
}

// [Manager.unregisterServers] Tác dụng: Xử lý nghiệp vụ unregister servers | Gọi tới: mcpManager.DeleteServer, logger.Log.
func (m *Manager) unregisterServers(record State, mcpManager *mcp.Manager) {
	if mcpManager == nil {
		return
	}
	for _, name := range record.Servers {
		if err := mcpManager.DeleteServer(name); err != nil {
			logger.Log("WARN", "Extensions", fmt.Sprintf("cannot remove MCP server %s: %v", name, err))
		}
	}
}

// applyRecord registers one tool per packaged skill and records the binding.
// Tool names derive only from the package and skill name, never from a path,
// so unregistering never needs the package files.
// [Manager.applyRecord] Tác dụng: Áp dụng thay đổi cho record | Gọi tới: filepath.Dir, filepath.Base, RegisterPackageSkillTool, appendUniqueBinding, m.saveLocked, logger.Log.
func (m *Manager) applyRecord(record State) {
	m.mu.Lock()
	cm := m.cm
	m.mu.Unlock()
	if cm == nil {
		return
	}
	for _, skillPath := range record.Skills {
		dir := filepath.Dir(skillPath)
		name := filepath.Base(dir)
		RegisterPackageSkillTool(cm, record.Manifest.Name, name, dir)
		m.mu.Lock()
		m.bindings = appendUniqueBinding(m.bindings, Binding{
			Package: record.Manifest.Name, Kind: "skill", Name: name, Root: dir,
		})
		err := m.saveLocked()
		m.mu.Unlock()
		if err != nil {
			logger.Log("WARN", "Extensions", "cannot persist skill binding: "+err.Error())
		}
	}
}

// unapplyRecord removes every tool the package contributed, working from the
// persisted bindings so a package whose files were already deleted still
// unregisters cleanly.
// [Manager.unapplyRecord] Tác dụng: Xử lý nghiệp vụ unapply record | Gọi tới: m.saveLocked, cm.Unregister, packageSkillToolName, logger.Log, err.Error.
func (m *Manager) unapplyRecord(record State) {
	m.mu.Lock()
	cm := m.cm
	kept := m.bindings[:0]
	var removed []Binding
	for _, binding := range m.bindings {
		if binding.Package == record.Manifest.Name {
			removed = append(removed, binding)
			continue
		}
		kept = append(kept, binding)
	}
	m.bindings = kept
	err := m.saveLocked()
	m.mu.Unlock()
	if cm != nil {
		for _, binding := range removed {
			cm.Unregister(packageSkillToolName(binding.Package, binding.Name))
		}
	}
	if err != nil {
		logger.Log("WARN", "Extensions", "cannot persist skill binding removal: "+err.Error())
	}
}

// [readInstalledMCP] Tác dụng: Đọc dữ liệu installed máy chủ giao thức MCP | Gọi tới: os.Lstat, IsRegular, info.Mode, os.ReadFile, os.IsNotExist, json.Unmarshal, validateServer.
func readInstalledMCP(root string) (*MCPConfig, error) {
	mcpPath := filepath.Join(root, "mcp.json")
	// Enabling a package re-reads mcp.json; a symlink swapped in after
	// install could redirect it outside the package, so only a regular
	// file is read.
	if info, err := os.Lstat(mcpPath); err == nil && !info.Mode().IsRegular() {
		return nil, fmt.Errorf("package mcp.json must be a regular file, not a symlink")
	}
	data, err := os.ReadFile(mcpPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var cfg MCPConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("installed package has an invalid mcp.json: %w", err)
	}
	for _, server := range cfg.Servers {
		if err := validateServer(server); err != nil {
			return nil, err
		}
	}
	return &cfg, nil
}

// [packageServerName] Tác dụng: Xử lý nghiệp vụ package server name | Gọi tới: sanitizeIdent.
func packageServerName(packageName, serverName string) string {
	return sanitizeIdent(packageName+"-"+serverName, '-')
}

// packageSkillToolName is the registered tool name for a packaged skill.
// [packageSkillToolName] Tác dụng: Xử lý nghiệp vụ package kỹ năng chuyên môn (Skill) công cụ (Tool Call) name | Gọi tới: sanitizeIdent.
func packageSkillToolName(packageName, skillName string) string {
	return "extension_skill__" + sanitizeIdent(packageName, '_') + "__" + sanitizeIdent(skillName, '_')
}

// [sanitizeIdent] Tác dụng: Làm sạch dữ liệu an toàn ident | Tệp: internal/extensions/manager.go.
func sanitizeIdent(value string, replacement rune) string {
	return strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			return r
		}
		return replacement
	}, value)
}

// [appendUnique] Tác dụng: Xử lý nghiệp vụ append unique | Tệp: internal/extensions/manager.go.
func appendUnique(list []string, value string) []string {
	for _, item := range list {
		if item == value {
			return list
		}
	}
	return append(list, value)
}

// [appendUniqueBinding] Tác dụng: Xử lý nghiệp vụ append unique binding | Tệp: internal/extensions/manager.go.
func appendUniqueBinding(list []Binding, value Binding) []Binding {
	for _, item := range list {
		if item.Package == value.Package && item.Kind == value.Kind && item.Name == value.Name {
			return list
		}
	}
	return append(list, value)
}
