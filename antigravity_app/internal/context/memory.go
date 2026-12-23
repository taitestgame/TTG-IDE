// ============================================================================
// TỆP: internal/context/memory.go
// MỤC ĐÍCH: MemoryManager lưu bộ nhớ dự án, sở thích, bài học; hỗ trợ provider ngoài, prefetch và đồng bộ lượt hội thoại.
// LIÊN KẾT: Được Engine và agent gọi; dùng MemoryProvider, threat_scan và memory_quality/redaction.
// ============================================================================

package context

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"ttgide/internal/logger"
)

// ProjectMemory lưu trữ các quy chuẩn kiến trúc, nguyên tắc và bài học kinh nghiệm dài hạn
// [ProjectMemory] Cấu trúc dữ liệu (struct) biểu diễn project bộ nhớ dài hạn (internal/context/memory.go).
type ProjectMemory struct {
	ProjectName  string   `json:"projectName"`  // Tên dự án
	TechStack    string   `json:"techStack"`    // Công nghệ sử dụng (vd: Go, React)
	Architecture string   `json:"architecture"` // Kiến trúc (vd: Clean Architecture)
	Rules        []string `json:"rules"`        // Các nguyên tắc bắt buộc AI tuân thủ
	Database     string   `json:"database"`     // Loại cơ sở dữ liệu
	Lessons      []string `json:"lessons"`      // Bài học kinh nghiệm tích luỹ dài hạn (Cross-Session)
}

// MemoryManager quản lý bộ nhớ dài hạn của workspace, tự động đồng bộ xuống đĩa
// [MemoryManager] Cấu trúc dữ liệu (struct) biểu diễn bộ nhớ dài hạn manager (internal/context/memory.go).
type MemoryManager struct {
	mu              sync.RWMutex
	memorySaveMu    sync.Mutex
	prefsSaveMu     sync.Mutex
	memory          ProjectMemory
	preferences     []string
	workspacePath   string
	preferencesPath string
	provider        MemoryProvider
	syncTurnWG      sync.WaitGroup
	syncTurnClosed  bool
}

// [MemoryOperation] Cấu trúc dữ liệu (struct) biểu diễn bộ nhớ dài hạn operation (internal/context/memory.go).
type MemoryOperation struct {
	Action  string `json:"action"`
	Content string `json:"content,omitempty"`
	OldText string `json:"old_text,omitempty"`
}

// ApplyOperations applies a validated batch to one bounded memory target.
// [MemoryManager.ApplyOperations] Tác dụng: Áp dụng thay đổi cho operations | Gọi tới: m.Save, m.savePreferences.
func (m *MemoryManager) ApplyOperations(target string, operations []MemoryOperation) (string, error) {
	if len(operations) == 0 || len(operations) > 20 {
		return "", fmt.Errorf("memory operations must contain 1 to 20 changes")
	}
	m.mu.Lock()
	oldMemory := m.memory
	oldMemory.Rules = append([]string(nil), m.memory.Rules...)
	oldMemory.Lessons = append([]string(nil), m.memory.Lessons...)
	oldPreferences := append([]string(nil), m.preferences...)
	var entries []string
	limit := 0
	switch target {
	case "memory":
		entries, limit = append([]string(nil), m.memory.Lessons...), 2200
	case "user":
		entries, limit = append([]string(nil), m.preferences...), 1375
	case "rules":
		entries, limit = append([]string(nil), m.memory.Rules...), 6000
	default:
		m.mu.Unlock()
		return "", fmt.Errorf("memory target must be 'memory', 'user' or 'rules'")
	}
	originalSize := len([]rune(strings.Join(entries, "\n§\n")))
	for _, operation := range operations {
		action := strings.ToLower(strings.TrimSpace(operation.Action))
		switch action {
		case "replace_entry":
			match := -1
			for i, entry := range entries {
				if entry == operation.OldText {
					if match >= 0 {
						m.mu.Unlock()
						return "", fmt.Errorf("duplicate entry; refresh before editing")
					}
					match = i
				}
			}
			if match < 0 {
				m.mu.Unlock()
				return "", fmt.Errorf("memory changed; refresh before editing")
			}
			if content := strings.TrimSpace(operation.Content); content != "" {
				entries[match] = content
			} else {
				entries = append(entries[:match], entries[match+1:]...)
			}
		case "add":
			content := strings.TrimSpace(RedactRecallText(operation.Content))
			if content == "" || content == "[REDACTED]" {
				m.mu.Unlock()
				return "", fmt.Errorf("add requires non-secret content")
			}
			entries = append(entries, content)
		case "patch", "remove":
			needle := strings.TrimSpace(operation.OldText)
			if needle == "" {
				m.mu.Unlock()
				return "", fmt.Errorf("%s requires old_text", action)
			}
			match := -1
			for i, entry := range entries {
				if strings.Contains(strings.ToLower(entry), strings.ToLower(needle)) {
					if match >= 0 {
						m.mu.Unlock()
						return "", fmt.Errorf("old_text matches multiple entries; use a more specific substring")
					}
					match = i
				}
			}
			if match < 0 {
				m.mu.Unlock()
				return "", fmt.Errorf("old_text did not match an entry")
			}
			if action == "remove" {
				entries = append(entries[:match], entries[match+1:]...)
				continue
			}
			content := strings.TrimSpace(operation.Content)
			if content == "" || strings.Count(strings.ToLower(entries[match]), strings.ToLower(needle)) != 1 {
				m.mu.Unlock()
				return "", fmt.Errorf("patch requires content and old_text must occur once in the selected entry")
			}
			entry := entries[match]
			at := strings.Index(strings.ToLower(entry), strings.ToLower(needle))
			entries[match] = entry[:at] + content + entry[at+len(needle):]
		default:
			m.mu.Unlock()
			return "", fmt.Errorf("unsupported memory action %q", action)
		}
	}
	used := len([]rune(strings.Join(entries, "\n§\n")))
	if used > limit && originalSize > limit {
		for len(entries) > 1 && len([]rune(strings.Join(entries, "\n§\n"))) > limit {
			entries = entries[1:]
		}
		used = len([]rune(strings.Join(entries, "\n§\n")))
	}
	if used > limit && used >= originalSize {
		m.mu.Unlock()
		return "", fmt.Errorf("memory would use %d/%d characters; shorten or remove entries in the same batch", used, limit)
	}
	if target == "memory" {
		m.memory.Lessons = entries
	} else if target == "rules" {
		m.memory.Rules = entries
	} else {
		m.preferences = entries
	}
	m.mu.Unlock()
	var err error
	if target != "user" {
		err = m.Save()
	} else {
		err = m.savePreferences()
	}
	if err != nil {
		m.mu.Lock()
		m.memory, m.preferences = oldMemory, oldPreferences
		m.mu.Unlock()
		return "", err
	}
	return fmt.Sprintf("Updated %s memory: %d/%d characters across %d entries.", target, used, limit, len(entries)), nil
}

// NewMemoryManager khởi tạo bộ quản lý bộ nhớ dự án
// [NewMemoryManager] Tác dụng: Khởi tạo đối tượng mới cho bộ nhớ dài hạn manager | Gọi tới: userPreferencesPath, mgr.Load, mgr.loadPreferences.
func NewMemoryManager(workspacePath ...string) *MemoryManager {
	ws := ""
	if len(workspacePath) > 0 {
		ws = workspacePath[0]
	}
	mgr := &MemoryManager{
		workspacePath: ws,
		memory: ProjectMemory{
			Rules:   []string{},
			Lessons: []string{},
		},
	}
	if path, err := userPreferencesPath(); err == nil {
		mgr.preferencesPath = path
	}
	if ws != "" {
		_ = mgr.Load()
	}
	_ = mgr.loadPreferences()
	return mgr
}

// Fork creates a memory copy whose project data and preferences persist only in the given workspace.
// [MemoryManager.Fork] Tác dụng: Xử lý nghiệp vụ fork | Gọi tới: m.GetMemory, m.GetPreferences, fork.Save, fork.savePreferences.
func (m *MemoryManager) Fork(workspacePath string) *MemoryManager {
	fork := &MemoryManager{
		workspacePath:   workspacePath,
		preferencesPath: filepath.Join(workspacePath, ".ttgide", "preferences.json"),
		memory:          ProjectMemory{Rules: []string{}, Lessons: []string{}},
	}
	if m != nil {
		fork.memory = m.GetMemory()
		fork.preferences = m.GetPreferences()
	}
	_ = fork.Save()
	_ = fork.savePreferences()
	return fork
}

// SetWorkspace cập nhật workspace và tải bộ nhớ nếu có
// [MemoryManager.SetWorkspace] Tác dụng: Thiết lập cấu hình / giá trị cho không gian làm việc (Workspace) | Gọi tới: m.Load, provider.Load.
func (m *MemoryManager) SetWorkspace(path string) {
	m.mu.Lock()
	m.workspacePath = path
	m.memory = ProjectMemory{Rules: []string{}, Lessons: []string{}}
	provider := m.provider
	m.mu.Unlock()
	_ = m.Load()
	if provider != nil {
		if mem, prefs, err := provider.Load(path); err == nil {
			m.mu.Lock()
			m.memory = mem
			m.preferences = append([]string(nil), prefs...)
			m.mu.Unlock()
		}
	}
}

// SetProvider attaches an optional external provider and imports its snapshot
// when available. Local files stay usable if the provider is offline.
// [MemoryManager.SetProvider] Tác dụng: Thiết lập cấu hình / giá trị cho nhà cung cấp AI (Provider) | Gọi tới: provider.Load.
func (m *MemoryManager) SetProvider(provider MemoryProvider) error {
	m.mu.Lock()
	m.provider = provider
	workspace := m.workspacePath
	m.mu.Unlock()
	if provider == nil || workspace == "" {
		return nil
	}
	mem, prefs, err := provider.Load(workspace)
	if err != nil {
		return err
	}
	m.mu.Lock()
	m.memory = mem
	m.preferences = append([]string(nil), prefs...)
	m.mu.Unlock()
	return nil
}

// [MemoryManager.ProviderName] Tác dụng: Xử lý nghiệp vụ nhà cung cấp AI (Provider) name | Gọi tới: Name.
func (m *MemoryManager) ProviderName() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.provider == nil {
		return ""
	}
	return m.provider.Name()
}

// PrefetchContext asks an optional external provider for bounded, redacted
// recall. Existing load/save providers need not implement this capability.
// [MemoryManager.PrefetchContext] Tác dụng: Xử lý nghiệp vụ prefetch ngữ cảnh hội thoại | Gọi tới: isTrivialMemoryQuery, context.Background, redactMemoryEgress, context.WithTimeout, cancel, prefetcher.Prefetch.
func (m *MemoryManager) PrefetchContext(ctx context.Context, query, sessionID string) (string, error) {
	m.mu.RLock()
	provider, workspace := m.provider, m.workspacePath
	m.mu.RUnlock()
	prefetcher, ok := provider.(MemoryPrefetcher)
	if !ok || isEmptyOrPunctuationQuery(query) {
		return "", nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	query = redactMemoryEgress(query)
	if query == "" {
		return "", nil
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	content, err := prefetcher.Prefetch(ctx, workspace, query, sessionID)
	if err != nil {
		return "", err
	}
	content = strings.TrimSpace(content)
	if len(content) > 16*1024 {
		content = strings.ToValidUTF8(content[:16*1024], "")
	}
	return content, nil
}

// SyncTurn forwards only the visible user request and final answer. Callers
// should run it in a background job so external providers cannot delay a turn.
// [MemoryManager.SyncTurn] Tác dụng: Xử lý nghiệp vụ sync turn | Gọi tới: redactMemoryEgress, isTrivialMemoryQuery, truncateMemoryText, syncMemoryTurn.
func (m *MemoryManager) SyncTurn(ctx context.Context, userContent, assistantContent, sessionID string) error {
	m.mu.RLock()
	provider, workspace := m.provider, m.workspacePath
	m.mu.RUnlock()
	syncer, ok := provider.(MemoryTurnSyncer)
	userContent, assistantContent = redactMemoryEgress(userContent), redactMemoryEgress(assistantContent)
	if !ok || workspace == "" || isEmptyOrPunctuationQuery(userContent) || (userContent == "" && assistantContent == "") {
		return nil
	}
	userContent = truncateMemoryText(userContent, 4000)
	assistantContent = truncateMemoryText(assistantContent, 8000)
	return syncMemoryTurn(ctx, syncer, workspace, userContent, assistantContent, sessionID)
}

// [syncMemoryTurn] Tác dụng: Xử lý nghiệp vụ sync bộ nhớ dài hạn turn | Gọi tới: context.Background, context.WithTimeout, cancel, syncer.SyncTurn.
func syncMemoryTurn(ctx context.Context, syncer MemoryTurnSyncer, workspace, userContent, assistantContent, sessionID string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	return syncer.SyncTurn(ctx, workspace, userContent, assistantContent, sessionID)
}

// ScheduleSyncTurn runs the provider call off the response path. The provider
// and workspace are captured together so a workspace switch cannot leak a turn.
// [MemoryManager.ScheduleSyncTurn] Tác dụng: Xử lý nghiệp vụ lịch trình hẹn giờ sync turn | Gọi tới: redactMemoryEgress, isTrivialMemoryQuery, truncateMemoryText, logger.Log, syncMemoryTurn.
func (m *MemoryManager) ScheduleSyncTurn(userContent, assistantContent, sessionID string, expectedWorkspace ...string) bool {
	m.mu.Lock()
	provider, workspace := m.provider, m.workspacePath
	if len(expectedWorkspace) > 0 && expectedWorkspace[0] != workspace {
		m.mu.Unlock()
		return false
	}
	if m.syncTurnClosed {
		m.mu.Unlock()
		return false
	}
	syncer, ok := provider.(MemoryTurnSyncer)
	if !ok || workspace == "" {
		m.mu.Unlock()
		return false
	}
	m.syncTurnWG.Add(1)
	m.mu.Unlock()

	userContent, assistantContent = redactMemoryEgress(userContent), redactMemoryEgress(assistantContent)
	if isEmptyOrPunctuationQuery(userContent) || (userContent == "" && assistantContent == "") {
		m.syncTurnWG.Done()
		return false
	}
	userContent = truncateMemoryText(userContent, 4000)
	assistantContent = truncateMemoryText(assistantContent, 8000)
	go func() {
		defer m.syncTurnWG.Done()
		// Auxiliary sync: a panic here must not crash the desktop app.
		defer func() {
			if r := recover(); r != nil {
				logger.Log("WARN", "Memory", fmt.Sprint("external memory turn sync panicked: ", r))
			}
		}()
		if err := syncMemoryTurn(context.Background(), syncer, workspace, userContent, assistantContent, sessionID); err != nil {
			logger.Log("WARN", "Memory", "external memory turn sync failed: "+err.Error())
		}
	}()
	return true
}

// [MemoryManager.Close] Tác dụng: Đóng kết nối / giải phóng tài nguyên close | Gọi tới: context.Background, Wait, ctx.Err.
func (m *MemoryManager) Close(ctx context.Context) error {
	m.mu.Lock()
	m.syncTurnClosed = true
	m.mu.Unlock()
	if ctx == nil {
		ctx = context.Background()
	}
	done := make(chan struct{})
	go func() { m.syncTurnWG.Wait(); close(done) }()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// [truncateMemoryText] Tác dụng: Xử lý nghiệp vụ truncate bộ nhớ dài hạn text | Tệp: internal/context/memory.go.
func truncateMemoryText(value string, maxBytes int) string {
	if len(value) <= maxBytes {
		return value
	}
	return strings.ToValidUTF8(value[:maxBytes], "")
}

func isEmptyOrPunctuationQuery(query string) bool {
	trimmed := strings.TrimSpace(query)
	trimmed = strings.Trim(trimmed, " \t\r\n!?.:,;~…")
	return trimmed == ""
}

// GetMemory trả về bản sao bộ nhớ hiện tại
// [MemoryManager.GetMemory] Tác dụng: Lấy thông tin / trạng thái của bộ nhớ dài hạn | Tệp: internal/context/memory.go.
func (m *MemoryManager) GetMemory() ProjectMemory {
	m.mu.RLock()
	defer m.mu.RUnlock()
	mem := m.memory
	mem.Rules = append([]string(nil), m.memory.Rules...)
	mem.Lessons = append([]string(nil), m.memory.Lessons...)
	return mem
}

// GetPreferences returns durable preferences for this local user across workspaces.
// [MemoryManager.GetPreferences] Tác dụng: Lấy thông tin / trạng thái của preferences | Tệp: internal/context/memory.go.
func (m *MemoryManager) GetPreferences() []string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return append([]string(nil), m.preferences...)
}

// AddPreference stores an explicitly stated user preference outside project files.
// [MemoryManager.AddPreference] Tác dụng: Thêm mới preference | Gọi tới: m.savePreferences.
func (m *MemoryManager) AddPreference(preference string) error {
	preference = strings.TrimSpace(RedactRecallText(preference))
	if preference == "" || preference == "[REDACTED]" {
		return nil
	}
	if len([]rune(preference)) > 300 {
		return fmt.Errorf("preference is too long (maximum 300 characters)")
	}

	m.mu.Lock()
	for _, existing := range m.preferences {
		if strings.EqualFold(existing, preference) {
			m.mu.Unlock()
			return nil
		}
	}
	m.preferences = append(m.preferences, preference)
	if len(m.preferences) > 30 {
		m.preferences = append([]string(nil), m.preferences[len(m.preferences)-30:]...)
	}
	m.mu.Unlock()
	return m.savePreferences()
}

// [MemoryManager.RemovePreference] Tác dụng: Gỡ bỏ preference | Gọi tới: m.savePreferences.
func (m *MemoryManager) RemovePreference(preference string) error {
	m.mu.Lock()
	for i, existing := range m.preferences {
		if strings.EqualFold(existing, preference) {
			m.preferences = append(m.preferences[:i], m.preferences[i+1:]...)
			m.mu.Unlock()
			return m.savePreferences()
		}
	}
	m.mu.Unlock()
	return nil
}

// UpdateMemory cập nhật toàn bộ thông tin bộ nhớ
// [MemoryManager.UpdateMemory] Tác dụng: Cập nhật bộ nhớ dài hạn | Gọi tới: m.Save.
func (m *MemoryManager) UpdateMemory(mem ProjectMemory) {
	m.mu.Lock()
	m.memory = sanitizedMemory(mem)
	m.mu.Unlock()
	_ = m.Save()
}

// AddLesson bổ sung một bài học kinh nghiệm dài hạn mới và lưu lại
// [MemoryManager.AddLesson] Tác dụng: Thêm mới lesson | Gọi tới: m.Save.
func (m *MemoryManager) AddLesson(lesson string) error {
	lesson = strings.TrimSpace(RedactRecallText(lesson))
	if lesson == "" || lesson == "[REDACTED]" {
		return nil
	}
	if len([]rune(lesson)) > 400 {
		lesson = string([]rune(lesson)[:400])
	}
	m.mu.Lock()
	// Keep project memory bounded and avoid duplicate lessons with different casing.
	for _, l := range m.memory.Lessons {
		if strings.EqualFold(strings.TrimSpace(l), lesson) {
			m.mu.Unlock()
			return nil
		}
	}
	m.memory.Lessons = append(m.memory.Lessons, lesson)
	if len(m.memory.Lessons) > 20 {
		m.memory.Lessons = append([]string(nil), m.memory.Lessons[len(m.memory.Lessons)-20:]...)
	}
	m.mu.Unlock()
	return m.Save()
}

// AddRule bổ sung quy tắc mới
// [MemoryManager.AddRule] Tác dụng: Thêm mới rule | Gọi tới: m.Save.
func (m *MemoryManager) AddRule(rule string) error {
	rule = strings.TrimSpace(RedactRecallText(rule))
	if rule == "" || rule == "[REDACTED]" {
		return nil
	}
	m.mu.Lock()
	for _, r := range m.memory.Rules {
		if r == rule {
			m.mu.Unlock()
			return nil
		}
	}
	m.memory.Rules = append(m.memory.Rules, rule)
	if len(m.memory.Rules) > 30 {
		m.memory.Rules = append([]string(nil), m.memory.Rules[len(m.memory.Rules)-30:]...)
	}
	m.mu.Unlock()
	return m.Save()
}

// writeFileAtomic writes data to a temporary file with strict 0600 permissions,
// fsyncs it, and atomically replaces target. On any error, it removes the temp file
// and returns the error without silently falling back to direct overwrite.
func writeFileAtomic(target string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(target)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "."+filepath.Base(target)+".*.tmp")
	if err != nil {
		return err
	}
	tmpPath := f.Name()
	cleanup := func() {
		_ = f.Close()
		_ = os.Remove(tmpPath)
	}
	if err := f.Chmod(perm); err != nil {
		// On Windows, Chmod on open file may be partial; ignore only if unsupported, else fail
		_ = err
	}
	if _, err := f.Write(data); err != nil {
		cleanup()
		return err
	}
	if err := f.Sync(); err != nil {
		cleanup()
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, target); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("atomic replace %s failed: %w", filepath.Base(target), err)
	}
	return nil
}

// Save lưu bộ nhớ vào file .ttgide/memory.json trong workspace
// [MemoryManager.Save] Tác dụng: Lưu trữ dữ liệu save | Gọi tới: json.MarshalIndent, writeFileAtomic, m.persistProvider.
func (m *MemoryManager) Save() error {
	m.memorySaveMu.Lock()
	defer m.memorySaveMu.Unlock()
	m.mu.RLock()
	ws := m.workspacePath
	if ws == "" {
		m.mu.RUnlock()
		return nil
	}
	data, err := json.MarshalIndent(m.memory, "", "  ")
	m.mu.RUnlock()
	if err != nil {
		return err
	}
	target := filepath.Join(ws, ".ttgide", "memory.json")
	if err := writeFileAtomic(target, data, 0600); err != nil {
		return err
	}
	m.persistProvider()
	return nil
}

// Load tải bộ nhớ từ .ttgide/memory.json nếu có
// [MemoryManager.Load] Tác dụng: Nạp dữ liệu load | Gọi tới: os.ReadFile, json.Unmarshal.
func (m *MemoryManager) Load() error {
	if m.workspacePath == "" {
		return nil
	}
	filePath := filepath.Join(m.workspacePath, ".ttgide", "memory.json")
	data, err := os.ReadFile(filePath)
	if err != nil {
		return err
	}
	var memory ProjectMemory
	if err := json.Unmarshal(data, &memory); err != nil {
		return err
	}
	m.mu.Lock()
	m.memory = memory
	m.mu.Unlock()
	return nil
}

// [userPreferencesPath] Tác dụng: Xử lý nghiệp vụ user preferences đường dẫn tệp | Gọi tới: os.UserConfigDir.
func userPreferencesPath() (string, error) {
	configDir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(configDir, "TTGIDE", "preferences.json"), nil
}

// [MemoryManager.savePreferences] Tác dụng: Lưu trữ dữ liệu preferences | Gọi tới: userPreferencesPath, json.MarshalIndent, os.MkdirAll, filepath.Dir, os.WriteFile, m.persistProvider.
func (m *MemoryManager) savePreferences() error {
	m.prefsSaveMu.Lock()
	defer m.prefsSaveMu.Unlock()
	path := m.preferencesPath
	if path == "" {
		var err error
		path, err = userPreferencesPath()
		if err != nil {
			return err
		}
	}
	m.mu.RLock()
	data, err := json.MarshalIndent(m.preferences, "", "  ")
	m.mu.RUnlock()
	if err != nil {
		return err
	}
	if err := writeFileAtomic(path, data, 0600); err != nil {
		return err
	}
	m.persistProvider()
	return nil
}

// [MemoryManager.persistProvider] Tác dụng: Xử lý nghiệp vụ persist nhà cung cấp AI (Provider) | Gọi tới: provider.Save.
func (m *MemoryManager) persistProvider() {
	m.mu.RLock()
	provider, workspace, memory, preferences := m.provider, m.workspacePath, m.memory, append([]string(nil), m.preferences...)
	m.mu.RUnlock()
	if provider != nil && workspace != "" {
		// Local persistence is authoritative when an external provider is down.
		_ = provider.Save(workspace, sanitizedMemory(memory), sanitizedStrings(preferences))
	}
}

// [MemoryManager.loadPreferences] Tác dụng: Nạp dữ liệu preferences | Gọi tới: userPreferencesPath, os.ReadFile, json.Unmarshal.
func (m *MemoryManager) loadPreferences() error {
	path := m.preferencesPath
	if path == "" {
		var err error
		path, err = userPreferencesPath()
		if err != nil {
			return err
		}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var preferences []string
	if err := json.Unmarshal(data, &preferences); err != nil {
		return err
	}
	if len(preferences) > 30 {
		preferences = preferences[len(preferences)-30:]
	}
	m.mu.Lock()
	m.preferences = preferences
	m.mu.Unlock()
	return nil
}
