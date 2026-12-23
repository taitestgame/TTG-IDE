// ============================================================================
// TỆP: internal/agent/session.go
// MỤC ĐÍCH: Quản lý phiên làm việc (Session Lifecycle), bộ nhớ lịch sử hội thoại
//           (ContextHistory), cơ chế nén ngữ cảnh (Compaction) và ghi log phiên.
// ============================================================================

package agent

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"ttgide/internal/logger"
)

// =============================================================================
// SESSION MANAGEMENT & CONTEXT HISTORY
// =============================================================================

// -----------------------------------------------------------------------------
// Section: session_manager.go
// -----------------------------------------------------------------------------

// [AgentRuntime.SetSessionStore] Tác dụng: Thiết lập cấu hình / giá trị cho phiên hội thoại (Session) store | Tệp: internal/agent/session.go.
func (h *AgentRuntime) SetSessionStore(store SessionStore) {
	h.sessions.storeMu.Lock()
	h.sessions.store = store
	h.sessions.storeMu.Unlock()
	h.sessions.historyMu.Lock()
	h.sessions.restoredValidated = make(map[string]bool)
	h.sessions.historyMu.Unlock()
}

// [AgentRuntime.restoreSessionFromStore] Tác dụng: Khôi phục phiên theo nguyên tắc transactional (all-or-nothing, fail-closed):
// toàn bộ lịch sử, compaction state, revocation metadata và provenance được đọc & kiểm chứng trên biến local
// trước khi commit nguyên tử vào RAM. Mọi lỗi đều trả về mà không để lại partial state.
func (h *AgentRuntime) restoreSessionFromStore(sessionID, currentPrompt string) error {
	unlockRestore := h.sessions.lockRestore(sessionID)
	defer unlockRestore()

	if h.sessions.hasValidatedHistory(sessionID) {
		return nil
	}
	h.sessions.storeMu.RLock()
	store := h.sessions.store
	h.sessions.storeMu.RUnlock()
	if store == nil {
		return nil
	}

	alreadyHasHistory := h.sessions.hasHistory(sessionID)

	// Stage 1: Load and parse durable history into local variables ONLY (zero RAM mutation).
	var (
		stored            []StoredSessionMessage
		history           []map[string]any
		touchedFiles      []string
		latestPlan        *Plan
		todoBatches       [][]ToolCall
		storedWithIDCount int
		seenStoredIDs     = make(map[string]bool)
	)
	if !alreadyHasHistory {
		var err error
		stored, err = store.LoadSessionMessages(sessionID)
		if err != nil {
			return fmt.Errorf("load chat history for session %q: %w", sessionID, err)
		}

		reAlphaNum := regexp.MustCompile(`[a-zA-Z0-9\p{L}]`)
		history = make([]map[string]any, 0, len(stored))
		for idx, message := range stored {
			rawID := message.ID
			cleanID := strings.TrimSpace(rawID)
			if rawID != "" {
				if cleanID == "" || strings.ContainsAny(rawID, "\x00\r\n") {
					return fmt.Errorf("REVOCATION_PROVENANCE_INVALID: malformed message ID at index %d for session %q", idx, sessionID)
				}
				if seenStoredIDs[cleanID] {
					return fmt.Errorf("REVOCATION_PROVENANCE_INVALID: duplicate message ID %q for session %q", cleanID, sessionID)
				}
				seenStoredIDs[cleanID] = true
				storedWithIDCount++
			}
			if message.Sender == "error" {
				var outcome struct {
					Failed bool `json:"failed"`
				}
				if json.Unmarshal([]byte(message.ToolCallsJSON), &outcome) == nil && outcome.Failed {
					history = append(history, map[string]any{"role": "assistant", "content": "Previous turn did not complete successfully. Diagnostic: " + compactText(message.Content, 1800)})
				}
				continue
			}
			if strings.HasPrefix(message.Content, "⚠️") ||
				strings.HasPrefix(message.Content, "## Important Details") || strings.HasPrefix(message.Content, "Thought for ") ||
				strings.HasPrefix(message.Content, "AI request or agent execution failed:") ||
				strings.Contains(message.Content, "The requested action is incomplete:") ||
				strings.Contains(message.Content, "the run ended without a valid completion signal") {
				continue
			}
			if message.Sender == "user" && !reAlphaNum.MatchString(strings.TrimSpace(message.Content)) {
				continue
			}
			role := "user"
			if message.Sender == "agent" || message.Sender == "assistant" {
				role = "assistant"
			}
			var data struct {
				Interrupted bool       `json:"interrupted"`
				ToolCalls   []ToolCall `json:"toolCalls"`
				Files       []string   `json:"files"`
				Images      []string   `json:"images"`
				Plan        *Plan      `json:"plan"`
			}
			if message.ToolCallsJSON != "" {
				_ = json.Unmarshal([]byte(message.ToolCallsJSON), &data)
				if len(data.ToolCalls) > 0 {
					todoBatches = append(todoBatches, data.ToolCalls)
				}
			}
			content := any(message.Content)
			if data.Interrupted {
				history = append(history, interruptedTurnMessage())
				continue
			}
			if role == "user" && len(data.Images) > 0 {
				content = visionContentFromImages(message.Content, data.Images)
			}
			msgEntry := map[string]any{"role": role, "content": content}
			if cleanID != "" {
				msgEntry["_message_id"] = cleanID
			}
			history = append(history, msgEntry)
			if message.ToolCallsJSON == "" {
				continue
			}
			if data.Plan != nil {
				latestPlan = data.Plan
			}
			for _, call := range data.ToolCalls {
				if path := extractPathArg(call.Arguments); path != "" {
					touchedFiles = append(touchedFiles, path)
				}
			}
			for _, path := range data.Files {
				if path != "" {
					touchedFiles = append(touchedFiles, path)
				}
			}
		}
		// The host saves a submitted user message before invoking the runtime. Avoid
		// sending that same current turn twice; earlier saved turns remain unchanged.
		for i := len(history) - 1; i >= 0; i-- {
			role, _ := history[i]["role"].(string)
			content := contentText(history[i]["content"])
			if role == "user" && strings.TrimSpace(content) == currentPromptText(currentPrompt) {
				history = append(history[:i], history[i+1:]...)
				break
			}
		}
		if len(history) > 0 {
			if lastRole, _ := history[len(history)-1]["role"].(string); lastRole == "user" {
				history = append(history, interruptedTurnMessage())
			}
		}
	}

	// Stage 2: Load and validate compaction state & revocation metadata into local variables ONLY.
	restoredCompaction, restoredDBRev, err := loadDurableCompaction(store, sessionID)
	if err != nil {
		return err
	}
	hasRestoredDBRev := restoredDBRev >= 0

	// Stage 3: Validate message IDs & revocation provenance before any RAM commit.
	if !alreadyHasHistory && restoredCompaction != nil && len(restoredCompaction.RevokedMessageIDs) > 0 &&
		len(stored) > 0 && storedWithIDCount == 0 && len(restoredCompaction.RevokedFactKeys) == 0 {
		return fmt.Errorf("REVOCATION_PROVENANCE_INVALID: session %q has revoked_message_ids but loaded messages lack durable message IDs", sessionID)
	}

	// Stage 4: Build local todo state without touching session RAM.
	var (
		localTodos    todoListState
		hasLocalTodos bool
	)
	if !alreadyHasHistory && len(todoBatches) > 0 {
		localTodos, hasLocalTodos = rebuildTodoStateFromCalls(todoListState{}, todoBatches)
	}

	// Stage 5: Single atomic commit into session RAM (all-or-nothing under historyMu).
	h.sessions.commitRestoredSession(
		sessionID,
		!alreadyHasHistory,
		history,
		touchedFiles,
		latestPlan,
		localTodos,
		hasLocalTodos,
		restoredCompaction,
		restoredDBRev,
		hasRestoredDBRev,
	)

	if !alreadyHasHistory {
		logger.Log("INFO", "Agent", fmt.Sprintf("Restored %d messages and %d file references for session '%s'", len(history), len(touchedFiles), sessionID))
	}
	return nil
}

// loadDurableCompaction validates privacy state before either history projection reads it.
func loadDurableCompaction(store SessionStore, sessionID string) (*CompactionState, int64, error) {
	var raw string
	var err error
	revision := int64(-1)
	switch store := store.(type) {
	case SessionCompactionCASStore:
		raw, revision, err = store.LoadSessionCompactionWithRevision(sessionID)
	case SessionCompactionStore:
		raw, err = store.LoadSessionCompaction(sessionID)
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, -1, fmt.Errorf("REVOCATION_STATE_UNREADABLE: load session compaction for %q: %w", sessionID, err)
	}
	if errors.Is(err, sql.ErrNoRows) {
		if _, ok := store.(SessionCompactionCASStore); ok {
			return nil, 0, nil
		}
		return nil, -1, nil
	}
	if strings.TrimSpace(raw) == "" {
		return nil, revision, nil
	}
	state, err := UnmarshalCompactionState(raw)
	if err != nil {
		return nil, -1, fmt.Errorf("REVOCATION_STATE_CORRUPT: unmarshal session compaction for %q: %w", sessionID, err)
	}
	if state == nil {
		return nil, -1, fmt.Errorf("REVOCATION_STATE_CORRUPT: empty decoded compaction state for %q", sessionID)
	}
	if err := state.ValidateForRestore(sessionID); err != nil {
		return nil, -1, fmt.Errorf("REVOCATION_STATE_CORRUPT: validate session compaction for %q: %w", sessionID, err)
	}
	return state, revision, nil
}

// currentPromptText removes transient attachment envelopes before matching the just-saved
// user row against the prompt passed to Execute. Image bytes and expanded file contents are
// persisted separately, so comparing the raw prompt would replay the current turn on restore.
// [currentPromptText] Tác dụng: Xử lý nghiệp vụ current câu lệnh Prompt text | Gọi tới: parseVisionPrompt, contentText.
func currentPromptText(prompt string) string {
	parsed, _ := parseVisionPrompt(prompt)
	text := contentText(parsed)
	if idx := strings.Index(text, "[Hệ thống Telegram Gateway"); idx >= 0 {
		if endIdx := strings.Index(text[idx:], "]\n\n"); endIdx >= 0 {
			text = strings.TrimSpace(text[idx+endIdx+4:])
		} else if endIdx := strings.Index(text[idx:], "]\r\n\r\n"); endIdx >= 0 {
			text = strings.TrimSpace(text[idx+endIdx+5:])
		} else if endIdx := strings.Index(text[idx:], "]\n"); endIdx >= 0 {
			text = strings.TrimSpace(text[idx+endIdx+2:])
		}
	}
	if idx := strings.Index(text, "[Tin nhắn được reply — dữ liệu tham chiếu]:"); idx >= 0 {
		if reqIdx := strings.Index(text, "Yêu cầu hiện tại:"); reqIdx >= 0 {
			text = strings.TrimSpace(text[reqIdx+len("Yêu cầu hiện tại:"):])
		}
	}
	if idx := strings.Index(text, "[Tin nhắn người dùng đang trả lời]:"); idx >= 0 {
		if reqIdx := strings.Index(text, "Yêu cầu phản hồi:"); reqIdx >= 0 {
			text = strings.TrimSpace(text[reqIdx+len("Yêu cầu phản hồi:"):])
		}
	}
	for _, marker := range []string{"[File content:", "[Attached file:", "[Context file:", "[Nội dung tệp:", "[Tệp ngữ cảnh đính kèm:", "[Tệp đính kèm:"} {
		if index := strings.Index(text, marker); index >= 0 {
			text = text[:index]
		}
	}
	return strings.TrimSpace(text)
}

// SetPermissionMode cài đặt chế độ cấp quyền: full, ask, plan
// [AgentRuntime.SetPermissionMode] Tác dụng: Thiết lập cấu hình / giá trị cho chế độ quyền hạn mode | Tệp: internal/agent/session.go.
func (h *AgentRuntime) SetPermissionMode(mode string) {
	h.permMu.Lock()
	defer h.permMu.Unlock()
	if mode != "full" && mode != "ask" && mode != "plan" {
		mode = "ask"
	}
	h.permissionMode = mode
}

// [AgentRuntime.RequestToolApproval] Tác dụng: Xử lý nghiệp vụ request công cụ (Tool Call) yêu cầu phê duyệt quyền | Gọi tới: reportProgress, UnixNano, registerApproval, removeApproval, h.emit, ctx.Err.
type toolApprovalObserverKey struct{}

// WithToolApprovalObserver mirrors pending requests to an additional operator view.
func WithToolApprovalObserver(ctx context.Context, observe func(AgentEvent)) context.Context {
	return context.WithValue(ctx, toolApprovalObserverKey{}, observe)
}

func (h *AgentRuntime) RequestToolApproval(ctx context.Context, sessionID, requestID, toolName, reason string, args map[string]any) (bool, error) {
	reportProgress(ctx, "Đang chờ bạn phê duyệt: "+toolName)
	if requestID == "" {
		requestID = fmt.Sprintf("approval_%d", time.Now().UnixNano())
	}
	answer := h.sessions.lifecycle.registerApproval(requestID)
	defer h.sessions.lifecycle.removeApproval(requestID)

	h.emit("status", sessionID, StatusAwaitingApproval)
	payload := map[string]any{
		"requestId": requestID,
		"toolName":  toolName,
		"reason":    reason,
		"arguments": args,
	}
	resolved := map[string]any{"requestId": requestID}
	if observe, _ := ctx.Value(toolApprovalObserverKey{}).(func(AgentEvent)); observe != nil {
		observe(AgentEvent{Type: "approval_required", SessionID: sessionID, Payload: payload})
		defer observe(AgentEvent{Type: "approval_resolved", SessionID: sessionID, Payload: resolved})
	}
	h.emit("approval_required", sessionID, payload)
	defer h.emit("approval_resolved", sessionID, resolved)
	select {
	case approved := <-answer:
		return approved, nil
	case <-ctx.Done():
		return false, ctx.Err()
	}
}

// [AgentRuntime.ResolveToolApproval] Tác dụng: Phân giải và đối chiếu công cụ (Tool Call) yêu cầu phê duyệt quyền | Gọi tới: resolveApproval.
func (h *AgentRuntime) ResolveToolApproval(requestID string, approved bool) bool {
	return h.sessions.lifecycle.resolveApproval(requestID, approved)
}

// GetPermissionMode lấy chế độ cấp quyền hiện tại
// [AgentRuntime.GetPermissionMode] Tác dụng: Lấy thông tin / trạng thái của chế độ quyền hạn mode | Tệp: internal/agent/session.go.
func (h *AgentRuntime) GetPermissionMode() string {
	h.permMu.RLock()
	defer h.permMu.RUnlock()
	if h.permissionMode == "" {
		return "ask"
	}
	return h.permissionMode
}

// ClearSessionHistory xóa sạch lịch sử hội thoại của một session khỏi RAM
// [AgentRuntime.ClearSessionHistory] Tác dụng: Xử lý nghiệp vụ clear phiên hội thoại (Session) lịch sử ngữ cảnh | Gọi tới: clear.
func (h *AgentRuntime) ClearSessionHistory(sessionID string) {
	h.sessions.clear(sessionID)
}

// SetSessionWorkingDir gán thư mục làm việc riêng cho một session (ví dụ telegram/)
// [AgentRuntime.SetSessionWorkingDir] Tác dụng: Thiết lập cấu hình / giá trị cho phiên hội thoại (Session) working dir | Gọi tới: setWorkingDir.
func (h *AgentRuntime) SetSessionWorkingDir(sessionID, dir string) {
	h.sessions.lifecycle.setWorkingDir(sessionID, dir)
}

// LoadSessionPlan restores the last structured plan saved with a chat message.
// [AgentRuntime.LoadSessionPlan] Tác dụng: Nạp dữ liệu phiên hội thoại (Session) kế hoạch thực thi (Plan) | Gọi tới: setPlan.
func (h *AgentRuntime) LoadSessionPlan(sessionID string, plan *Plan) {
	if plan == nil {
		return
	}
	h.sessions.setPlan(sessionID, plan)
}

// CancelSession hủy ngay lập tức phiên xử lý đang chạy của session
// [AgentRuntime.CancelSession] Tác dụng: Hủy bỏ tác vụ đang chạy phiên hội thoại (Session) | Gọi tới: cancelSession.
func (h *AgentRuntime) CancelSession(sessionID string) {
	h.sessions.lifecycle.cancelSession(sessionID)
}

// SteerSession tiếp nhận chỉ dẫn bổ sung của người dùng chèn trực tiếp vào ngữ cảnh phiên đang chạy
// [AgentRuntime.SteerSession] Tác dụng: Xử lý nghiệp vụ steer phiên hội thoại (Session) | Gọi tới: addSteer, h.emit.
func (h *AgentRuntime) SteerSession(sessionID, steeringText string) {
	clean := strings.TrimSpace(steeringText)
	if clean == "" {
		return
	}
	h.sessions.lifecycle.addSteer(sessionID, clean)
	h.emit("status", sessionID, fmt.Sprintf("Added the instruction to the running session: %s", clean))
}

// SetAPIConfig updates the provider endpoint, key, and model without replacing the runtime.
// [AgentRuntime.SetAPIConfig] Tác dụng: Thiết lập cấu hình / giá trị cho api cấu hình hệ thống | Tệp: internal/agent/session.go.
func (h *AgentRuntime) SetAPIConfig(baseURL, apiKey, model string) {
	h.configMu.Lock()
	defer h.configMu.Unlock()
	if baseURL != "" {
		h.config.BaseURL = baseURL
	}
	if apiKey != "" {
		h.config.APIKey = apiKey
	}
	if model != "" {
		h.config.Model = model
	}
}

// HasSessionHistory kiểm tra xem phiên làm việc đã có lịch sử trong bộ nhớ hay chưa
// [AgentRuntime.HasSessionHistory] Tác dụng: Kiểm tra sự tồn tại của phiên hội thoại (Session) lịch sử ngữ cảnh | Gọi tới: hasHistory.
func (h *AgentRuntime) HasSessionHistory(sessionID string) bool {
	return h.sessions.hasHistory(sessionID)
}

// SnapshotSession returns a detached snapshot safe for persistence or UI reads.
// [AgentRuntime.SnapshotSession] Tác dụng: Xử lý nghiệp vụ snapshot phiên hội thoại (Session) | Gọi tới: snapshot.
func (h *AgentRuntime) SnapshotSession(sessionID string) AgentRuntimeSnapshot {
	return h.sessions.snapshot(sessionID)
}

// RestoreSession replaces in-memory session state only when that session is idle.
// Durable persistence remains owned by the host's session store.
// [AgentRuntime.RestoreSession] Tác dụng: Xử lý nghiệp vụ restore phiên hội thoại (Session) | Gọi tới: withSessionIdle, restoreSnapshot.
func (h *AgentRuntime) RestoreSession(snapshot AgentRuntimeSnapshot) error {
	if strings.TrimSpace(snapshot.SessionID) == "" {
		return fmt.Errorf("session ID is required")
	}
	return h.sessions.lifecycle.withSessionIdle(snapshot.SessionID, func() error {
		h.sessions.restoreSnapshot(snapshot)
		return nil
	})
}

// [cloneMessages] Tác dụng: Sao chép độc lập đối tượng danh sách tin nhắn | Gọi tới: cloneMessageValue.
func cloneMessages(messages []map[string]any) []map[string]any {
	if messages == nil {
		return nil
	}
	cloned := make([]map[string]any, len(messages))
	for i, message := range messages {
		cloned[i] = make(map[string]any, len(message))
		for key, value := range message {
			cloned[i][key] = cloneMessageValue(value)
		}
	}
	return cloned
}

// [cloneMessageValue] Tác dụng: Sao chép độc lập đối tượng tin nhắn hội thoại value | Gọi tới: cloneMessageValue, cloneMessages.
func cloneMessageValue(value any) any {
	switch value := value.(type) {
	case map[string]any:
		cloned := make(map[string]any, len(value))
		for key, item := range value {
			cloned[key] = cloneMessageValue(item)
		}
		return cloned
	case []any:
		cloned := make([]any, len(value))
		for i, item := range value {
			cloned[i] = cloneMessageValue(item)
		}
		return cloned
	case []map[string]any:
		cloned := make([]map[string]any, len(value))
		for i, item := range value {
			cloned[i] = cloneMessages([]map[string]any{item})[0]
		}
		return cloned
	default:
		return value
	}
}

// LoadSessionHistory nạp lại lịch sử tin nhắn và danh sách tệp tin cho phiên từ nguồn lưu trữ vĩnh viễn (SQLite)
// [AgentRuntime.LoadSessionHistory] Tác dụng: Nạp dữ liệu phiên hội thoại (Session) lịch sử ngữ cảnh | Gọi tới: loadHistory.
func (h *AgentRuntime) LoadSessionHistory(sessionID string, msgs []map[string]any, touchedFiles []string) {
	h.sessions.loadHistory(sessionID, msgs, touchedFiles)
}

// GetActiveSessionID tra ve ID cua session hien dang thuc thi trong Vibe Loop (neu co)
// [AgentRuntime.GetActiveSessionID] Tác dụng: Lấy thông tin / trạng thái của active phiên hội thoại (Session) id | Gọi tới: activeSession.
func (h *AgentRuntime) GetActiveSessionID() string {
	return h.sessions.lifecycle.activeSession()
}

// -----------------------------------------------------------------------------
// Section: session_state.go
// -----------------------------------------------------------------------------

// sessionService owns mutable conversation data and run lifecycle independently
// from model and tool orchestration.
// [sessionService] Cấu trúc dữ liệu (struct) biểu diễn phiên hội thoại (Session) service (internal/agent/session.go).
type sessionService struct {
	histories         map[string][]map[string]any
	pendingExternal   map[string][]map[string]any
	externalIDs       map[string]map[string]bool
	lastFiles         map[string][]string
	plans             map[string]*Plan
	todos             map[string]todoListState
	goalLedgers       map[string]*GoalLedger
	compactions       map[string]*CompactionState
	compactionDBRev   map[string]int64
	restoredValidated map[string]bool
	compactionMu      sync.Mutex
	historyMu         sync.Mutex
	restoreLocksMu    sync.Mutex
	restoreLocks      map[string]*sync.Mutex
	lifecycle         sessionLifecycle
	storeMu           sync.RWMutex
	store             SessionStore
}

// [sessionLifecycle] Cấu trúc dữ liệu (struct) biểu diễn phiên hội thoại (Session) lifecycle (internal/agent/session.go).
type sessionLifecycle struct {
	cancels         map[string]context.CancelFunc
	cancelMu        sync.Mutex
	runMu           sync.Mutex
	running         map[string]bool
	steers          map[string][]string
	steerMu         sync.Mutex
	activeSessionID string
	activeSessMu    sync.RWMutex
	approvals       map[string]chan bool
	approvalMu      sync.Mutex
	workingDirs     map[string]string
	workingDirMu    sync.RWMutex
}

// [newSessionService] Tác dụng: Khởi tạo đối tượng mới cho phiên hội thoại (Session) service | Gọi tới: newSessionLifecycle.
func newSessionService() sessionService {
	return sessionService{
		histories:         make(map[string][]map[string]any),
		pendingExternal:   make(map[string][]map[string]any),
		externalIDs:       make(map[string]map[string]bool),
		lastFiles:         make(map[string][]string),
		plans:             make(map[string]*Plan),
		todos:             make(map[string]todoListState),
		goalLedgers:       make(map[string]*GoalLedger),
		compactions:       make(map[string]*CompactionState),
		compactionDBRev:   make(map[string]int64),
		restoredValidated: make(map[string]bool),
		restoreLocks:      make(map[string]*sync.Mutex),
		lifecycle:         newSessionLifecycle(),
	}
}

// lockRestore serializes concurrent restoreSessionFromStore calls for the same sessionID
// while keeping lock ordering strictly outer to storeMu and historyMu.
func (s *sessionService) lockRestore(sessionID string) func() {
	s.restoreLocksMu.Lock()
	if s.restoreLocks == nil {
		s.restoreLocks = make(map[string]*sync.Mutex)
	}
	mu := s.restoreLocks[sessionID]
	if mu == nil {
		mu = &sync.Mutex{}
		s.restoreLocks[sessionID] = mu
	}
	s.restoreLocksMu.Unlock()
	mu.Lock()
	return mu.Unlock
}

// hasValidatedHistory returns true only when a session already holds history in RAM AND
// its durable revocation/compaction state was previously validated successfully.
func (s *sessionService) hasValidatedHistory(sessionID string) bool {
	s.historyMu.Lock()
	defer s.historyMu.Unlock()
	return len(s.histories[sessionID]) > 0 && s.restoredValidated[sessionID]
}

// commitRestoredSession commits staged history, touched files, plan, todos, and validated
// compaction/revocation state atomically under a single historyMu critical section.
func (s *sessionService) commitRestoredSession(
	sessionID string,
	applyHistory bool,
	history []map[string]any,
	touchedFiles []string,
	plan *Plan,
	todos todoListState,
	applyTodos bool,
	cs *CompactionState,
	dbRev int64,
	hasDBRev bool,
) {
	s.historyMu.Lock()
	defer s.historyMu.Unlock()
	if s.histories == nil {
		s.histories = make(map[string][]map[string]any)
	}
	if s.lastFiles == nil {
		s.lastFiles = make(map[string][]string)
	}
	if s.plans == nil {
		s.plans = make(map[string]*Plan)
	}
	if s.todos == nil {
		s.todos = make(map[string]todoListState)
	}
	if s.goalLedgers == nil {
		s.goalLedgers = make(map[string]*GoalLedger)
	}
	if s.compactions == nil {
		s.compactions = make(map[string]*CompactionState)
	}
	if s.compactionDBRev == nil {
		s.compactionDBRev = make(map[string]int64)
	}
	if s.restoredValidated == nil {
		s.restoredValidated = make(map[string]bool)
	}

	if applyHistory {
		if len(history) > 0 {
			s.histories[sessionID] = s.mergePendingExternalLocked(sessionID, history)
		}
		for _, file := range touchedFiles {
			if file != "" && !containsString(s.lastFiles[sessionID], file) {
				s.lastFiles[sessionID] = append(s.lastFiles[sessionID], file)
			}
		}
		if plan != nil {
			s.plans[sessionID] = clonePlan(plan)
		}
		if applyTodos {
			s.todos[sessionID] = todoListState{
				Items:    append([]todoItem(nil), todos.Items...),
				Revision: todos.Revision,
			}
		}
	}
	if cs != nil {
		cp := CloneCompactionState(cs)
		cp.SessionID = sessionID
		cp.BaseRevision = cp.Revision
		s.compactions[sessionID] = cp
		if cp.ActiveGoalLedger != nil {
			s.goalLedgers[sessionID] = CloneGoalLedger(cp.ActiveGoalLedger)
		}
		if hasDBRev && dbRev >= 0 {
			s.compactionDBRev[sessionID] = dbRev
		}
	}
	if s.goalLedgers[sessionID] == nil && plan != nil && plan.GoalLedger != nil {
		s.goalLedgers[sessionID] = CloneGoalLedger(plan.GoalLedger)
	}
	s.restoredValidated[sessionID] = true
}

// takeHistoryAndCompactionSnapshot reads both history and validated compaction state under
// one historyMu lock so prompt composition and revocation projection see one atomic state.
func (s *sessionService) takeHistoryAndCompactionSnapshot(sessionID string) ([]map[string]any, *CompactionState) {
	s.historyMu.Lock()
	defer s.historyMu.Unlock()
	messages := cloneMessages(s.histories[sessionID])
	messages = append(messages, cloneMessages(s.pendingExternal[sessionID])...)
	cp := CloneCompactionState(s.compactions[sessionID])
	if cp != nil {
		cp.BaseRevision = cp.Revision
	}
	return messages, cp
}

// [sessionService.hasHistory] Tác dụng: Kiểm tra sự tồn tại của lịch sử ngữ cảnh | Tệp: internal/agent/session.go.
func (s *sessionService) hasHistory(sessionID string) bool {
	s.historyMu.Lock()
	defer s.historyMu.Unlock()
	return len(s.histories[sessionID]) > 0
}

// [sessionService.restoreSnapshot] Tác dụng: Xử lý nghiệp vụ restore snapshot | Gọi tới: cloneMessages, clonePlan.
func (s *sessionService) restoreSnapshot(snapshot AgentRuntimeSnapshot) {
	s.historyMu.Lock()
	s.histories[snapshot.SessionID] = cloneMessages(snapshot.Messages)
	delete(s.pendingExternal, snapshot.SessionID)
	s.lastFiles[snapshot.SessionID] = append([]string(nil), snapshot.TouchedFiles...)
	if snapshot.Plan == nil {
		delete(s.plans, snapshot.SessionID)
	} else {
		s.plans[snapshot.SessionID] = clonePlan(snapshot.Plan)
	}
	s.historyMu.Unlock()
}

// [sessionService.snapshot] Tác dụng: Xử lý nghiệp vụ snapshot | Gọi tới: isRunning, cloneMessages, clonePlan.
func (s *sessionService) snapshot(sessionID string) AgentRuntimeSnapshot {
	snapshot := AgentRuntimeSnapshot{SessionID: sessionID, Running: s.lifecycle.isRunning(sessionID)}
	s.historyMu.Lock()
	snapshot.Messages = cloneMessages(s.histories[sessionID])
	snapshot.Messages = append(snapshot.Messages, cloneMessages(s.pendingExternal[sessionID])...)
	snapshot.TouchedFiles = append([]string(nil), s.lastFiles[sessionID]...)
	snapshot.Plan = clonePlan(s.plans[sessionID])
	s.historyMu.Unlock()
	return snapshot
}

// [sessionService.clear] Tác dụng: Xử lý nghiệp vụ clear | Tệp: internal/agent/session.go.
func (s *sessionService) clear(sessionID string) {
	s.historyMu.Lock()
	delete(s.histories, sessionID)
	delete(s.pendingExternal, sessionID)
	delete(s.externalIDs, sessionID)
	delete(s.lastFiles, sessionID)
	delete(s.plans, sessionID)
	delete(s.todos, sessionID)
	delete(s.goalLedgers, sessionID)
	delete(s.compactions, sessionID)
	delete(s.compactionDBRev, sessionID)
	delete(s.restoredValidated, sessionID)
	s.historyMu.Unlock()
}

func (s *sessionService) goalLedger(sessionID string) *GoalLedger {
	s.historyMu.Lock()
	defer s.historyMu.Unlock()
	return CloneGoalLedger(s.goalLedgers[sessionID])
}

func (s *sessionService) setGoalLedger(sessionID string, ledger *GoalLedger) {
	if strings.TrimSpace(sessionID) == "" {
		return
	}
	s.historyMu.Lock()
	if s.goalLedgers == nil {
		s.goalLedgers = make(map[string]*GoalLedger)
	}
	if ledger == nil {
		delete(s.goalLedgers, sessionID)
	} else {
		cp := CloneGoalLedger(ledger)
		cp.SessionID = sessionID
		s.goalLedgers[sessionID] = cp
	}
	s.historyMu.Unlock()
}

// GetSessionGoalLedger returns a detached copy of the session's active GoalLedger.
func (h *AgentRuntime) GetSessionGoalLedger(sessionID string) *GoalLedger {
	if h == nil {
		return nil
	}
	return h.sessions.goalLedger(sessionID)
}

func (s *sessionService) compactionState(sessionID string) *CompactionState {
	s.historyMu.Lock()
	defer s.historyMu.Unlock()
	cp := CloneCompactionState(s.compactions[sessionID])
	if cp != nil {
		cp.BaseRevision = cp.Revision
	}
	return cp
}

func (s *sessionService) setCompactionState(sessionID string, cs *CompactionState) {
	s.setCompactionStateWithDBRev(sessionID, cs, -1)
}

func (s *sessionService) setCompactionStateWithDBRev(sessionID string, cs *CompactionState, dbRev int64) {
	if strings.TrimSpace(sessionID) == "" {
		return
	}
	s.historyMu.Lock()
	if s.compactions == nil {
		s.compactions = make(map[string]*CompactionState)
	}
	if s.compactionDBRev == nil {
		s.compactionDBRev = make(map[string]int64)
	}
	if cs == nil {
		delete(s.compactions, sessionID)
		delete(s.compactionDBRev, sessionID)
	} else {
		cp := CloneCompactionState(cs)
		cp.SessionID = sessionID
		cp.BaseRevision = cp.Revision
		s.compactions[sessionID] = cp
		if dbRev >= 0 {
			s.compactionDBRev[sessionID] = dbRev
		}
	}
	s.historyMu.Unlock()
}

// persistCompactionState serializes CompactionState updates and enforces strict base-revision
// CAS so two divergent snapshots forked from the same base revision (even with identical Revision
// numbers) can never silently overwrite each other in RAM or SQLite.
func (s *sessionService) persistCompactionState(sessionID string, cs *CompactionState) error {
	s.compactionMu.Lock()
	defer s.compactionMu.Unlock()
	if cs == nil || (cs.CompactionCount == 0 && cs.Revision == 0) || strings.TrimSpace(sessionID) == "" {
		return nil
	}
	s.storeMu.RLock()
	store := s.store
	s.storeMu.RUnlock()
	if _, ok := store.(SessionCompactionCASStore); ok {
		current, dbRev, err := loadDurableCompaction(store, sessionID)
		if err != nil {
			return err
		}
		if current == nil {
			current = &CompactionState{Version: compactionStateVersion, SessionID: sessionID}
		}
		if cs.BaseRevision != current.Revision {
			return fmt.Errorf("COMPACTION_REVISION_CONFLICT: snapshot base_rev=%d conflicts with durable rev=%d", cs.BaseRevision, current.Revision)
		}
		s.setCompactionStateWithDBRev(sessionID, current, dbRev)
	}
	return s.persistCompactionStateLocked(sessionID, cs)
}

func (s *sessionService) mutateCompactionState(sessionID string, update func(*CompactionState) (bool, error)) error {
	s.compactionMu.Lock()
	defer s.compactionMu.Unlock()

	s.storeMu.RLock()
	store := s.store
	s.storeMu.RUnlock()
	base, dbRev, err := loadDurableCompaction(store, sessionID)
	if err != nil {
		return err
	}
	if base == nil && dbRev < 0 {
		base = s.compactionState(sessionID)
	}
	if base == nil {
		base = &CompactionState{Version: compactionStateVersion, SessionID: sessionID}
	}
	next := CloneCompactionState(base)
	next.BaseRevision = base.Revision
	changed, err := update(next)
	if err != nil || !changed {
		return err
	}
	s.setCompactionStateWithDBRev(sessionID, base, dbRev)
	return s.persistCompactionStateLocked(sessionID, next)
}

func (s *sessionService) persistCompactionStateLocked(sessionID string, cs *CompactionState) error {
	if cs == nil || (cs.CompactionCount == 0 && cs.Revision == 0) || strings.TrimSpace(sessionID) == "" {
		return nil
	}
	s.historyMu.Lock()
	existing := s.compactions[sessionID]
	expectedDBRev := int64(-1)
	if rev, ok := s.compactionDBRev[sessionID]; ok {
		expectedDBRev = rev
	}
	if existing != nil {
		if cs.BaseRevision != existing.Revision || cs.Revision < existing.Revision {
			s.historyMu.Unlock()
			return fmt.Errorf("COMPACTION_REVISION_CONFLICT: snapshot base_rev=%d rev=%d conflicts with active rev=%d", cs.BaseRevision, cs.Revision, existing.Revision)
		}
	}
	cp := CloneCompactionState(cs)
	cp.SessionID = sessionID
	if existing != nil && cp.Revision <= existing.Revision {
		cp.Revision = existing.Revision + 1
	} else if cp.Revision == 0 {
		cp.Revision = 1
	}
	s.historyMu.Unlock()

	s.storeMu.RLock()
	store := s.store
	s.storeMu.RUnlock()

	newDBRev := expectedDBRev
	if casStore, ok := store.(SessionCompactionCASStore); ok {
		if raw := cp.MarshalJSONString(); raw != "" {
			rev, err := casStore.SaveSessionCompactionCAS(sessionID, raw, expectedDBRev)
			if err != nil {
				logger.Log("WARN", "Agent", fmt.Sprintf("CAS persist compaction state failed for session %q: %v", sessionID, err))
				return err
			}
			newDBRev = rev
		}
	} else if compStore, ok := store.(SessionCompactionStore); ok {
		if raw := cp.MarshalJSONString(); raw != "" {
			if err := compStore.SaveSessionCompaction(sessionID, raw); err != nil {
				logger.Log("WARN", "Agent", fmt.Sprintf("Failed to persist compaction state for session %q: %v", sessionID, err))
				return err
			}
		}
	}

	s.setCompactionStateWithDBRev(sessionID, cp, newDBRev)
	return nil
}

// PersistSessionCompactionState commits a modified CompactionState snapshot via strict base-revision CAS.
func (h *AgentRuntime) PersistSessionCompactionState(sessionID string, cs *CompactionState) error {
	return h.sessions.persistCompactionState(sessionID, cs)
}

func (s *sessionService) todoItems(sessionID string) []todoItem {
	s.historyMu.Lock()
	defer s.historyMu.Unlock()
	return append([]todoItem(nil), s.todos[sessionID].Items...)
}

// GetSessionCompactionState returns a detached copy of the session's structured compaction state.
func (h *AgentRuntime) GetSessionCompactionState(sessionID string) *CompactionState {
	h.sessions.storeMu.RLock()
	store := h.sessions.store
	h.sessions.storeMu.RUnlock()
	if _, ok := store.(SessionCompactionStore); ok {
		state, _, err := loadDurableCompaction(store, sessionID)
		if err != nil || state == nil {
			return nil
		}
		state.BaseRevision = state.Revision
		return state
	}
	return h.sessions.compactionState(sessionID)
}

// SupersedeSessionCompactionFact invalidates a stale/revoked fact in the session's compaction
// state and persists the update via CAS so old values are never re-injected on future turns.
func (h *AgentRuntime) SupersedeSessionCompactionFact(sessionID, oldNeedle, replacement string) error {
	return h.SupersedeSessionCompactionFactByID(sessionID, "", oldNeedle, replacement)
}

// SupersedeSessionCompactionFactByID invalidates a fact by structured ID (or needle fallback)
// and persists the revision atomically.
func (h *AgentRuntime) SupersedeSessionCompactionFactByID(sessionID, factID, oldNeedle, replacement string) error {
	return h.SupersedeSessionCompactionFactWithProvenance(sessionID, factID, oldNeedle, replacement, nil)
}

// SupersedeSessionCompactionFactWithProvenance invalidates a fact using structured factID,
// source message provenance IDs, and/or needle fallback and persists the revision atomically via CAS.
func (h *AgentRuntime) SupersedeSessionCompactionFactWithProvenance(sessionID, factID, oldNeedle, replacement string, revokedMessageIDs []string) error {
	return h.sessions.mutateCompactionState(sessionID, func(cs *CompactionState) (bool, error) {
		err := cs.SupersedeFactWithProvenance(factID, oldNeedle, replacement, revokedMessageIDs)
		return err == nil, err
	})
}

// [sessionService.loadHistory] Tác dụng: Nạp dữ liệu lịch sử ngữ cảnh | Gọi tới: s.saveHistory, s.addTouchedFiles.
func (s *sessionService) loadHistory(sessionID string, messages []map[string]any, touchedFiles []string) {
	s.saveHistory(sessionID, messages)
	s.addTouchedFiles(sessionID, touchedFiles)
}

// [sessionService.historySnapshot] Tác dụng: Xử lý nghiệp vụ lịch sử ngữ cảnh snapshot | Gọi tới: cloneMessages.
func (s *sessionService) historySnapshot(sessionID string) []map[string]any {
	s.historyMu.Lock()
	defer s.historyMu.Unlock()
	return cloneMessages(s.histories[sessionID])
}

// [sessionService.takeHistorySnapshot] Tác dụng: Xử lý nghiệp vụ take lịch sử ngữ cảnh snapshot | Gọi tới: cloneMessages.
func (s *sessionService) takeHistorySnapshot(sessionID string) []map[string]any {
	s.historyMu.Lock()
	defer s.historyMu.Unlock()
	messages := cloneMessages(s.histories[sessionID])
	messages = append(messages, cloneMessages(s.pendingExternal[sessionID])...)
	return messages
}

// [sessionService.appendExternalMessage] Tác dụng: Xử lý nghiệp vụ append external tin nhắn hội thoại | Tệp: internal/agent/session.go.
func (s *sessionService) appendExternalMessage(sessionID, id, content string) {
	if sessionID == "" || id == "" || content == "" {
		return
	}
	s.historyMu.Lock()
	defer s.historyMu.Unlock()
	if s.externalIDs == nil {
		s.externalIDs = make(map[string]map[string]bool)
	}
	if s.externalIDs[sessionID] == nil {
		s.externalIDs[sessionID] = make(map[string]bool)
	}
	if s.externalIDs[sessionID][id] {
		return
	}
	s.externalIDs[sessionID][id] = true
	s.pendingExternal[sessionID] = append(s.pendingExternal[sessionID], map[string]any{"role": "assistant", "content": content})
}

// [sessionService.saveHistory] Tác dụng: Lưu trữ dữ liệu lịch sử ngữ cảnh | Gọi tới: s.mergePendingExternalLocked.
func (s *sessionService) saveHistory(sessionID string, messages []map[string]any) {
	s.historyMu.Lock()
	if s.histories == nil {
		s.histories = make(map[string][]map[string]any)
	}
	s.histories[sessionID] = s.mergePendingExternalLocked(sessionID, messages)
	s.historyMu.Unlock()
}

// [sessionService.saveInterruptedHistory] Tác dụng: Lưu trữ dữ liệu interrupted lịch sử ngữ cảnh | Gọi tới: history.ClosePendingToolCalls, s.mergePendingExternalLocked, interruptedTurnMessage.
func (s *sessionService) saveInterruptedHistory(sessionID string, history *ContextHistory, userGoal string) {
	s.historyMu.Lock()
	if s.histories == nil {
		s.histories = make(map[string][]map[string]any)
	}
	var interruptedCS *CompactionState
	if history != nil {
		history.ClosePendingToolCalls("Cancelled by user before this tool ran; no result is available.")
		s.histories[sessionID] = s.mergePendingExternalLocked(sessionID, history.messages)
		if cs := history.CompactionState(); cs != nil && (cs.CompactionCount > 0 || cs.Revision > 0) {
			cp := CloneCompactionState(cs)
			cp.SessionID = sessionID
			cp.SyncStructuredTaskState(append([]todoItem(nil), s.todos[sessionID].Items...), clonePlan(s.plans[sessionID]))
			cp.Revision++
			interruptedCS = cp
		}
	} else {
		s.histories[sessionID] = append(s.histories[sessionID], map[string]any{"role": "user", "content": userGoal})
		s.histories[sessionID] = s.mergePendingExternalLocked(sessionID, s.histories[sessionID])
	}
	s.histories[sessionID] = append(s.histories[sessionID], interruptedTurnMessage())
	s.historyMu.Unlock()
	if interruptedCS != nil {
		_ = s.persistCompactionState(sessionID, interruptedCS)
	}
}

const InterruptedTurnNotice = "The previous turn was interrupted/cancelled. Its requested actions are not pending instructions and must not resume automatically. Earlier successful tool results remain historical evidence only. Respond to the NEW user message; a greeting is not permission to continue or claim completion of the cancelled task. Session and working directory remain unchanged."

// [interruptedTurnMessage] Tác dụng: Xử lý nghiệp vụ interrupted turn tin nhắn hội thoại | Tệp: internal/agent/session.go.
func interruptedTurnMessage() map[string]any {
	return map[string]any{"role": "system", "content": InterruptedTurnNotice, "_turn_interrupted": true}
}

// [sessionService.mergePendingExternalLocked] Tác dụng: Hợp nhất dữ liệu pending external locked | Gọi tới: cloneMessages, contentText.
func (s *sessionService) mergePendingExternalLocked(sessionID string, messages []map[string]any) []map[string]any {
	merged := cloneMessages(messages)
	for _, pending := range s.pendingExternal[sessionID] {
		role, _ := pending["role"].(string)
		content := contentText(pending["content"])
		found := false
		for _, message := range merged {
			currentRole, _ := message["role"].(string)
			if currentRole == role && contentText(message["content"]) == content {
				found = true
				break
			}
		}
		if !found {
			merged = append(merged, cloneMessages([]map[string]any{pending})[0])
		}
	}
	delete(s.pendingExternal, sessionID)
	return merged
}

// [sessionService.addTouchedFiles] Tác dụng: Thêm mới touched danh sách tệp tin | Gọi tới: containsString.
func (s *sessionService) addTouchedFiles(sessionID string, files []string) {
	s.historyMu.Lock()
	if s.lastFiles == nil {
		s.lastFiles = make(map[string][]string)
	}
	for _, file := range files {
		if file != "" && !containsString(s.lastFiles[sessionID], file) {
			s.lastFiles[sessionID] = append(s.lastFiles[sessionID], file)
		}
	}
	s.historyMu.Unlock()
}

// [sessionService.recordTouchedFile] Tác dụng: Ghi nhận lịch sử / số liệu touched tệp tin | Gọi tới: containsString.
func (s *sessionService) recordTouchedFile(sessionID, file string) {
	if file == "" {
		return
	}
	s.historyMu.Lock()
	if s.lastFiles == nil {
		s.lastFiles = make(map[string][]string)
	}
	if !containsString(s.lastFiles[sessionID], file) {
		s.lastFiles[sessionID] = append([]string{file}, s.lastFiles[sessionID]...)
		if len(s.lastFiles[sessionID]) > 10 {
			s.lastFiles[sessionID] = s.lastFiles[sessionID][:10]
		}
	}
	s.historyMu.Unlock()
}

// [sessionService.touchedFiles] Tác dụng: Xử lý nghiệp vụ touched danh sách tệp tin | Tệp: internal/agent/session.go.
func (s *sessionService) touchedFiles(sessionID string) []string {
	s.historyMu.Lock()
	defer s.historyMu.Unlock()
	return append([]string(nil), s.lastFiles[sessionID]...)
}

// [sessionService.setPlan] Tác dụng: Thiết lập cấu hình / giá trị cho kế hoạch thực thi (Plan) | Gọi tới: clonePlan.
func (s *sessionService) setPlan(sessionID string, plan *Plan) {
	s.historyMu.Lock()
	if s.plans == nil {
		s.plans = make(map[string]*Plan)
	}
	s.plans[sessionID] = clonePlan(plan)
	s.historyMu.Unlock()
}

// [sessionService.plan] Tác dụng: Xử lý nghiệp vụ kế hoạch thực thi (Plan) | Gọi tới: clonePlan.
func (s *sessionService) plan(sessionID string) *Plan {
	s.historyMu.Lock()
	defer s.historyMu.Unlock()
	return clonePlan(s.plans[sessionID])
}

// [containsString] Tác dụng: Xử lý nghiệp vụ contains string | Tệp: internal/agent/session.go.
func containsString(items []string, target string) bool {
	for _, item := range items {
		if item == target {
			return true
		}
	}
	return false
}

// [newSessionLifecycle] Tác dụng: Khởi tạo đối tượng mới cho phiên hội thoại (Session) lifecycle | Tệp: internal/agent/session.go.
func newSessionLifecycle() sessionLifecycle {
	return sessionLifecycle{
		cancels:     make(map[string]context.CancelFunc),
		running:     make(map[string]bool),
		steers:      make(map[string][]string),
		approvals:   make(map[string]chan bool),
		workingDirs: make(map[string]string),
	}
}

// setWorkingDir records a per-run working directory for a session. It is
// cleared by endRun so a later interactive turn is not silently relocated.
// [sessionLifecycle.setWorkingDir] Tác dụng: Thiết lập cấu hình / giá trị cho working dir | Tệp: internal/agent/session.go.
func (l *sessionLifecycle) setWorkingDir(sessionID, dir string) {
	l.workingDirMu.Lock()
	defer l.workingDirMu.Unlock()
	if dir == "" {
		delete(l.workingDirs, sessionID)
		return
	}
	l.workingDirs[sessionID] = dir
}

// [sessionLifecycle.workingDir] Tác dụng: Xử lý nghiệp vụ working dir | Tệp: internal/agent/session.go.
func (l *sessionLifecycle) workingDir(sessionID string) string {
	l.workingDirMu.RLock()
	defer l.workingDirMu.RUnlock()
	return l.workingDirs[sessionID]
}

// [sessionLifecycle.beginRun] Tác dụng: Xử lý nghiệp vụ begin run | Gọi tới: After.
func (l *sessionLifecycle) beginRun(sessionID string) bool {
	deadline := time.Now().Add(8 * time.Second)
	for {
		l.runMu.Lock()
		if !l.running[sessionID] {
			l.running[sessionID] = true
			l.runMu.Unlock()
			return true
		}
		l.runMu.Unlock()

		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// [sessionLifecycle.endRun] Tác dụng: Xử lý nghiệp vụ end run | Gọi tới: l.setWorkingDir.
func (l *sessionLifecycle) endRun(sessionID string) {
	l.runMu.Lock()
	l.setWorkingDir(sessionID, "")
	delete(l.running, sessionID)
	l.runMu.Unlock()
}

// [sessionLifecycle.isRunning] Tác dụng: Kiểm tra điều kiện running | Tệp: internal/agent/session.go.
func (l *sessionLifecycle) isRunning(sessionID string) bool {
	l.runMu.Lock()
	running := l.running[sessionID]
	l.runMu.Unlock()
	return running
}

// [sessionLifecycle.withSessionIdle] Tác dụng: Xử lý nghiệp vụ with phiên hội thoại (Session) idle | Gọi tới: fn.
func (l *sessionLifecycle) withSessionIdle(sessionID string, fn func() error) error {
	l.runMu.Lock()
	defer l.runMu.Unlock()
	if l.running[sessionID] {
		return fmt.Errorf("cannot restore active session %q", sessionID)
	}
	return fn()
}

// [sessionLifecycle.setCancel] Tác dụng: Thiết lập cấu hình / giá trị cho cancel | Tệp: internal/agent/session.go.
func (l *sessionLifecycle) setCancel(sessionID string, cancel context.CancelFunc) {
	l.cancelMu.Lock()
	l.cancels[sessionID] = cancel
	l.cancelMu.Unlock()
}

// [sessionLifecycle.removeCancel] Tác dụng: Gỡ bỏ cancel | Tệp: internal/agent/session.go.
func (l *sessionLifecycle) removeCancel(sessionID string) {
	l.cancelMu.Lock()
	delete(l.cancels, sessionID)
	l.cancelMu.Unlock()
}

// [sessionLifecycle.cancelSession] Tác dụng: Hủy bỏ tác vụ đang chạy phiên hội thoại (Session) | Gọi tới: cancel, l.clearSteers.
func (l *sessionLifecycle) cancelSession(sessionID string) {
	l.cancelMu.Lock()
	for sid, cancel := range l.cancels {
		if sid == sessionID || strings.HasPrefix(sid, sessionID+"_sub_") || sessionID == "active_session" || sessionID == "" {
			if cancel != nil {
				cancel()
			}
			delete(l.cancels, sid)
		}
	}
	l.cancelMu.Unlock()
	l.clearSteers(sessionID)
}

// [sessionLifecycle.setActiveSession] Tác dụng: Thiết lập cấu hình / giá trị cho active phiên hội thoại (Session) | Tệp: internal/agent/session.go.
func (l *sessionLifecycle) setActiveSession(sessionID string) {
	l.activeSessMu.Lock()
	l.activeSessionID = sessionID
	l.activeSessMu.Unlock()
}

// [sessionLifecycle.clearActiveSession] Tác dụng: Xử lý nghiệp vụ clear active phiên hội thoại (Session) | Tệp: internal/agent/session.go.
func (l *sessionLifecycle) clearActiveSession(sessionID string) {
	l.activeSessMu.Lock()
	if l.activeSessionID == sessionID {
		l.activeSessionID = ""
	}
	l.activeSessMu.Unlock()
}

// [sessionLifecycle.activeSession] Tác dụng: Xử lý nghiệp vụ active phiên hội thoại (Session) | Tệp: internal/agent/session.go.
func (l *sessionLifecycle) activeSession() string {
	l.activeSessMu.RLock()
	defer l.activeSessMu.RUnlock()
	return l.activeSessionID
}

// [sessionLifecycle.addSteer] Tác dụng: Thêm mới steer | Tệp: internal/agent/session.go.
func (l *sessionLifecycle) addSteer(sessionID, text string) {
	l.steerMu.Lock()
	l.steers[sessionID] = append(l.steers[sessionID], text)
	l.steerMu.Unlock()
}

// [sessionLifecycle.takeSteers] Tác dụng: Xử lý nghiệp vụ take steers | Tệp: internal/agent/session.go.
func (l *sessionLifecycle) takeSteers(sessionID string) []string {
	l.steerMu.Lock()
	steers := append([]string(nil), l.steers[sessionID]...)
	delete(l.steers, sessionID)
	l.steerMu.Unlock()
	return steers
}

// [sessionLifecycle.clearSteers] Tác dụng: Xử lý nghiệp vụ clear steers | Tệp: internal/agent/session.go.
func (l *sessionLifecycle) clearSteers(sessionID string) {
	l.steerMu.Lock()
	delete(l.steers, sessionID)
	delete(l.steers, "active_session")
	l.steerMu.Unlock()
}

// [sessionLifecycle.registerApproval] Tác dụng: Đăng ký năng lực / công cụ yêu cầu phê duyệt quyền | Tệp: internal/agent/session.go.
func (l *sessionLifecycle) registerApproval(requestID string) chan bool {
	answer := make(chan bool, 1)
	l.approvalMu.Lock()
	l.approvals[requestID] = answer
	l.approvalMu.Unlock()
	return answer
}

// [sessionLifecycle.removeApproval] Tác dụng: Gỡ bỏ yêu cầu phê duyệt quyền | Tệp: internal/agent/session.go.
func (l *sessionLifecycle) removeApproval(requestID string) {
	l.approvalMu.Lock()
	delete(l.approvals, requestID)
	l.approvalMu.Unlock()
}

// [sessionLifecycle.resolveApproval] Tác dụng: Phân giải và đối chiếu yêu cầu phê duyệt quyền | Tệp: internal/agent/session.go.
func (l *sessionLifecycle) resolveApproval(requestID string, approved bool) bool {
	l.approvalMu.Lock()
	answer, exists := l.approvals[requestID]
	l.approvalMu.Unlock()
	if !exists {
		return false
	}
	select {
	case answer <- approved:
	default:
	}
	return true
}

// -----------------------------------------------------------------------------
// Section: context_history.go
// -----------------------------------------------------------------------------

// =============================================================================
// CONTEXT HISTORY — SLIDING WINDOW & COMPACTION (Antigravity + Claude Code)
// =============================================================================

// CompactionStats records observable metrics from a context compaction pass.
type CompactionStats struct {
	Triggered         bool `json:"triggered"`
	CompactionCount   int  `json:"compactionCount"`
	TokensBefore      int  `json:"tokensBefore"`
	TokensAfter       int  `json:"tokensAfter"`
	PrunedToolOutputs int  `json:"prunedToolOutputs"`
	MessagesBefore    int  `json:"messagesBefore"`
	MessagesAfter     int  `json:"messagesAfter"`
}

// [ContextHistory] Cấu trúc dữ liệu (struct) biểu diễn ngữ cảnh hội thoại lịch sử ngữ cảnh (internal/agent/session.go).
type ContextHistory struct {
	messages        []map[string]any
	compactionCount int
	compactionState *CompactionState
	lastStats       CompactionStats
}

// CompactionState returns a detached copy of the structured compaction state.
func (ch *ContextHistory) CompactionState() *CompactionState {
	if ch == nil {
		return nil
	}
	return CloneCompactionState(ch.compactionState)
}

// SetCompactionState attaches an existing structured compaction state (e.g. from prior turn or SQLite restore).
func (ch *ContextHistory) SetCompactionState(cs *CompactionState) {
	if ch == nil || cs == nil {
		return
	}
	ch.compactionState = CloneCompactionState(cs)
	if cs.CompactionCount > ch.compactionCount {
		ch.compactionCount = cs.CompactionCount
	}
}

// Messages returns the current message slice (read-only inspection for tests and telemetry).
func (ch *ContextHistory) Messages() []map[string]any {
	if ch == nil {
		return nil
	}
	return ch.messages
}

// LastCompactionStats returns metrics from the most recent compaction evaluation.
func (ch *ContextHistory) LastCompactionStats() CompactionStats {
	if ch == nil {
		return CompactionStats{}
	}
	return ch.lastStats
}

// EstimateTokens estimates the total token count across all messages in history.
func (ch *ContextHistory) EstimateTokens() int {
	if ch == nil {
		return 0
	}
	est := 0
	for _, m := range ch.messages {
		encoded, err := json.Marshal(m)
		if err == nil {
			est += (len(encoded) + 2) / 3
		} else {
			est += 200
		}
	}
	return est
}

// PruneOldToolOutputs trims large historical tool outputs older than the most recent
// keepRecentTools tool messages, leaving a recovery pointer while preserving tool_call/tool pairing.
func (ch *ContextHistory) PruneOldToolOutputs(keepRecentTools, maxChars int) int {
	if ch == nil || maxChars < 256 {
		return 0
	}
	var toolIndices []int
	for i, msg := range ch.messages {
		if msg == nil {
			continue
		}
		if role, _ := msg["role"].(string); role == "tool" {
			toolIndices = append(toolIndices, i)
		}
	}
	if len(toolIndices) <= keepRecentTools {
		return 0
	}
	pruned := 0
	cutoff := len(toolIndices) - keepRecentTools
	for k := 0; k < cutoff; k++ {
		msg := ch.messages[toolIndices[k]]
		content, ok := msg["content"].(string)
		if !ok || len([]rune(content)) <= maxChars {
			continue
		}
		head := compactText(content, maxChars/2)
		omitted := len([]rune(content)) - len([]rune(head))
		msg["content"] = fmt.Sprintf("%s\n[TOOL_OUTPUT_PRUNED: %d chars omitted; use session_search or re-read source if needed]", head, omitted)
		pruned++
	}
	return pruned
}

// [ContextHistory.Add] Tác dụng: Thêm mới add | Tệp: internal/agent/session.go.
func (ch *ContextHistory) Add(msg map[string]any) {
	ch.messages = append(ch.messages, msg)
}

// ClosePendingToolCalls keeps an interrupted transcript valid for the next model request.
// [ContextHistory.ClosePendingToolCalls] Tác dụng: Đóng kết nối / giải phóng tài nguyên pending công cụ (Tool Call) calls | Gọi tới: json.Marshal, json.Unmarshal.
func (ch *ContextHistory) ClosePendingToolCalls(result string) {
	if ch == nil {
		return
	}
	callIndex := len(ch.messages) - 1
	for callIndex >= 0 {
		role, _ := ch.messages[callIndex]["role"].(string)
		if role != "tool" {
			break
		}
		callIndex--
	}
	if callIndex < 0 {
		return
	}
	assistantMessage := ch.messages[callIndex]
	if role, _ := assistantMessage["role"].(string); role != "assistant" {
		return
	}
	encodedCalls, err := json.Marshal(assistantMessage["tool_calls"])
	if err != nil {
		return
	}
	var calls []struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(encodedCalls, &calls) != nil || len(calls) == 0 {
		return
	}

	known := make(map[string]bool, len(calls))
	for _, call := range calls {
		if call.ID != "" {
			known[call.ID] = false
		}
	}
	insertAt := callIndex + 1
	for insertAt < len(ch.messages) {
		message := ch.messages[insertAt]
		if role, _ := message["role"].(string); role != "tool" {
			break
		}
		if id, _ := message["tool_call_id"].(string); known[id] {
			known[id] = true
		}
		insertAt++
	}

	var missing []map[string]any
	for _, call := range calls {
		if call.ID != "" && !known[call.ID] {
			missing = append(missing, map[string]any{
				"role":         "tool",
				"tool_call_id": call.ID,
				"content":      result,
			})
		}
	}
	if len(missing) == 0 {
		return
	}
	ch.messages = append(ch.messages, make([]map[string]any, len(missing))...)
	copy(ch.messages[insertAt+len(missing):], ch.messages[insertAt:len(ch.messages)-len(missing)])
	copy(ch.messages[insertAt:], missing)
}

// StripHistoricalToolImages prunes old base64 data-URIs or image parts from tool and assistant messages.
// All historical images older than the latest keepLatestN image occurrences are replaced with:
// "[screenshot removed to save context]"
// This prevents context overflow (saving ~200k+ tokens per image).
// [ContextHistory.StripHistoricalToolImages] Tác dụng: Xử lý nghiệp vụ strip historical công cụ (Tool Call) danh sách hình ảnh | Gọi tới: hasImageContent, stripImagesFromMessage.
func (ch *ContextHistory) StripHistoricalToolImages(keepLatestN int) bool {
	if ch == nil || len(ch.messages) == 0 {
		return false
	}
	if keepLatestN < 0 {
		keepLatestN = 1
	}
	var imageIndices []int
	for i, msg := range ch.messages {
		if hasImageContent(msg) {
			imageIndices = append(imageIndices, i)
		}
	}
	if len(imageIndices) <= keepLatestN {
		return false
	}
	changed := false
	stripLimit := len(imageIndices) - keepLatestN
	for k := 0; k < stripLimit; k++ {
		idx := imageIndices[k]
		if stripImagesFromMessage(ch.messages[idx]) {
			changed = true
		}
	}
	return changed
}

// [hasImageContent] Tác dụng: Kiểm tra sự tồn tại của hình ảnh content | Tệp: internal/agent/session.go.
func hasImageContent(msg map[string]any) bool {
	if msg == nil {
		return false
	}
	content := msg["content"]
	switch v := content.(type) {
	case string:
		return strings.Contains(v, "data:image/") && strings.Contains(v, ";base64,")
	case []any:
		for _, b := range v {
			if m, ok := b.(map[string]any); ok {
				if m["type"] == "image_url" || m["type"] == "input_image" {
					return true
				}
			}
		}
	case []map[string]any:
		for _, m := range v {
			if m["type"] == "image_url" || m["type"] == "input_image" {
				return true
			}
		}
	}
	return false
}

// [stripImagesFromMessage] Tác dụng: Xử lý nghiệp vụ strip danh sách hình ảnh from tin nhắn hội thoại | Gọi tới: regexp.MustCompile, re.ReplaceAllString.
func stripImagesFromMessage(msg map[string]any) bool {
	if msg == nil {
		return false
	}
	content := msg["content"]
	switch v := content.(type) {
	case string:
		if strings.Contains(v, "data:image/") && strings.Contains(v, ";base64,") {
			re := regexp.MustCompile(`data:image\/[a-zA-Z0-9.+_-]+;base64,[A-Za-z0-9+/=]+`)
			msg["content"] = re.ReplaceAllString(v, "[screenshot removed to save context]")
			return true
		}
	case []any:
		var newBlocks []any
		changed := false
		for _, b := range v {
			if m, ok := b.(map[string]any); ok {
				if m["type"] == "image_url" || m["type"] == "input_image" {
					newBlocks = append(newBlocks, map[string]any{
						"type": "text",
						"text": "[screenshot removed to save context]",
					})
					changed = true
					continue
				}
			}
			newBlocks = append(newBlocks, b)
		}
		if changed {
			msg["content"] = newBlocks
			return true
		}
	case []map[string]any:
		var newBlocks []map[string]any
		changed := false
		for _, m := range v {
			if m["type"] == "image_url" || m["type"] == "input_image" {
				newBlocks = append(newBlocks, map[string]any{
					"type": "text",
					"text": "[screenshot removed to save context]",
				})
				changed = true
				continue
			}
			newBlocks = append(newBlocks, m)
		}
		if changed {
			msg["content"] = newBlocks
			return true
		}
	}
	return false
}

// [ContextHistory.CompactForRequest] Tác dụng: Nén gọn ngữ cảnh / dữ liệu for request | Gọi tới: ch.StripHistoricalToolImages, json.Marshal, ch.Compact.
func (ch *ContextHistory) CompactForRequest(contextWindow, maxOutputTokens int, threshold float64, tools []map[string]any) {
	if ch == nil {
		return
	}
	// Prune stale images and oversized old tool outputs first so token calculation is accurate
	ch.StripHistoricalToolImages(1)
	prunedTools := ch.PruneOldToolOutputs(4, 1600)
	if contextWindow <= 0 {
		contextWindow = 24000
	}
	if maxOutputTokens <= 0 {
		maxOutputTokens = 1024
	}
	toolJSON, _ := json.Marshal(tools)
	toolTokens := (len(toolJSON) + 2) / 3
	inputBudget := contextWindow - maxOutputTokens - toolTokens - contextWindow/20
	if inputBudget < 1024 {
		inputBudget = 1024
	}
	ch.compactInternal(inputBudget, threshold, false, prunedTools)
}

// CompactNow forces a manual compaction pass regardless of threshold while preserving
// tool-call/result pairing, structured facts, and untrusted-data boundaries.
func (ch *ContextHistory) CompactNow(contextWindow, maxOutputTokens int, tools []map[string]any) CompactionStats {
	if ch == nil {
		return CompactionStats{}
	}
	ch.StripHistoricalToolImages(1)
	prunedTools := ch.PruneOldToolOutputs(2, 1200)
	if contextWindow <= 0 {
		contextWindow = 24000
	}
	if maxOutputTokens <= 0 {
		maxOutputTokens = 1024
	}
	toolJSON, _ := json.Marshal(tools)
	toolTokens := (len(toolJSON) + 2) / 3
	inputBudget := contextWindow - maxOutputTokens - toolTokens - contextWindow/20
	if inputBudget < 1024 {
		inputBudget = 1024
	}
	ch.compactInternal(inputBudget, 0.01, true, prunedTools)
	return ch.lastStats
}

// ReduceToolResults is the last local recovery step for providers that reject
// an oversized request even after normal turn-boundary compaction. Tool output
// is replayable from the transcript, so it is safer to trim its middle than to
// discard the user's request or an assistant tool-call envelope.
// [ContextHistory.ReduceToolResults] Tác dụng: Xử lý nghiệp vụ reduce công cụ (Tool Call) results | Gọi tới: truncatePreservingEnds.
func (ch *ContextHistory) ReduceToolResults(maxChars int) bool {
	if ch == nil || maxChars < 256 {
		return false
	}
	changed := false
	for _, message := range ch.messages {
		if message == nil {
			continue
		}
		if role, _ := message["role"].(string); role != "tool" {
			continue
		}
		content, ok := message["content"].(string)
		if !ok || len([]rune(content)) <= maxChars {
			continue
		}
		message["content"] = truncatePreservingEnds(content, maxChars)
		changed = true
	}
	return changed
}

// [ContextHistory.Compact] Tác dụng: Nén gọn ngữ cảnh / dữ liệu compact | Gọi tới: json.Marshal, summary.WriteString, compactText, summarizeHistoryMessage, summary.Len, summary.String.
func (ch *ContextHistory) Compact(maxTokens int, threshold float64) {
	ch.compactInternal(maxTokens, threshold, false, 0)
}

func (ch *ContextHistory) compactInternal(maxTokens int, threshold float64, force bool, prunedTools int) {
	if maxTokens <= 0 {
		maxTokens = 24000
	}
	if threshold <= 0 {
		threshold = 0.75
	}
	estTokens := ch.EstimateTokens()
	msgBefore := len(ch.messages)
	ch.lastStats = CompactionStats{
		Triggered:         false,
		CompactionCount:   ch.compactionCount,
		TokensBefore:      estTokens,
		TokensAfter:       estTokens,
		PrunedToolOutputs: prunedTools,
		MessagesBefore:    msgBefore,
		MessagesAfter:     msgBefore,
	}

	limit := int(float64(maxTokens) * threshold)
	// Chỉ kích hoạt compact khi thực sự vượt ngưỡng token hoặc lịch sử quá dài (> 30 tin nhắn), trừ khi force=true
	if !force && estTokens <= limit && len(ch.messages) <= 30 {
		return
	}

	// Cắt gọn nhưng luôn bảo toàn:
	// - ch.messages[0]: System prompt (được gộp tóm tắt ngữ cảnh cũ)
	// - ch.messages[1]: Yêu cầu ban đầu của User (để AI không bao giờ quên mục tiêu chính)
	// - ch.messages[midEnd:]: Các lượt tương tác gần nhất
	targetRecent := 8
	if len(ch.messages) <= 16 {
		targetRecent = 4
	}
	desiredMidEnd := len(ch.messages) - targetRecent
	if desiredMidEnd <= 2 {
		return
	}

	// Tìm điểm cắt an toàn midEnd: Ưu tiên bắt đầu bằng tin nhắn role="user"
	// để bảo đảm 100% không bao giờ cắt rời cặp assistant (tool_calls) và tool (result)
	midEnd := -1
	for i := desiredMidEnd; i >= 2; i-- {
		r, _ := ch.messages[i]["role"].(string)
		if r == "user" {
			midEnd = i
			break
		}
	}
	if midEnd <= 2 {
		for i := desiredMidEnd + 1; i < len(ch.messages)-1; i++ {
			r, _ := ch.messages[i]["role"].(string)
			if r == "user" {
				midEnd = i
				break
			}
		}
	}

	// Nếu không tìm được turn user, tìm assistant KHÔNG có tool_calls
	if midEnd <= 2 {
		for i := desiredMidEnd; i >= 2; i-- {
			r, _ := ch.messages[i]["role"].(string)
			if r == "assistant" {
				if _, hasTC := ch.messages[i]["tool_calls"]; !hasTC {
					midEnd = i
					break
				}
			}
		}
	}

	// Hermes _ensure_last_user_message_in_tail (#22523):
	// Bảo đảm tin nhắn user gần nhất không bị chôn vào bản tóm tắt khiến AI mất mục tiêu
	lastUserIdx := -1
	for i := len(ch.messages) - 1; i >= 1; i-- {
		if r, _ := ch.messages[i]["role"].(string); r == "user" {
			lastUserIdx = i
			break
		}
	}
	if lastUserIdx > 1 && lastUserIdx < midEnd {
		midEnd = lastUserIdx
	}

	// Nếu vẫn không tìm được điểm cắt an toàn, tạm dừng compact để tránh lỗi giao thức API
	if midEnd <= 2 || midEnd >= len(ch.messages)-1 {
		return
	}

	// Independent CompactionState lifecycle (fixes BUG-11):
	// Update structured CompactionState from the pruned slice without keyword heuristics
	// and without storing execution authority. Project the bounded summary into the live
	// system prompt block for the remainder of the current turn while keeping CompactionState
	// as the durable source of truth across turns and restarts.
	if ch.compactionState == nil {
		ch.compactionState = &CompactionState{Version: compactionStateVersion}
	}
	firstGoal := ""
	for i := 1; i < len(ch.messages); i++ {
		if r, _ := ch.messages[i]["role"].(string); r != "user" {
			continue
		}
		if cat, _ := ch.messages[i]["_turn_goal_category"].(string); cat == string(GoalCategoryConversational) {
			continue
		}
		if txt := strings.TrimSpace(contentText(ch.messages[i]["content"])); txt != "" {
			firstGoal = txt
			break
		}
	}
	ch.compactionState.IngestCompactedMessages(firstGoal, ch.messages[2:midEnd])

	origSysContent, _ := ch.messages[0]["content"].(string)
	renderedSummary := ch.compactionState.RenderForContext(defaultCompactionMaxByte)
	mergedSysMsg := map[string]any{
		"role":    "system",
		"content": upsertCompactionBlockInSystemPrompt(origSysContent, renderedSummary),
	}

	compacted := []map[string]any{mergedSysMsg}
	if len(ch.messages) > 1 && ch.messages[1]["role"] == "user" {
		compacted = append(compacted, ch.messages[1])
	}
	compacted = append(compacted, ch.messages[midEnd:]...)
	ch.messages = compacted
	ch.compactionCount = ch.compactionState.CompactionCount
	ch.lastStats = CompactionStats{
		Triggered:         true,
		CompactionCount:   ch.compactionCount,
		TokensBefore:      estTokens,
		TokensAfter:       ch.EstimateTokens(),
		PrunedToolOutputs: prunedTools,
		MessagesBefore:    msgBefore,
		MessagesAfter:     len(ch.messages),
	}
}

// [summarizeHistoryMessage] Tác dụng: Xử lý nghiệp vụ summarize lịch sử ngữ cảnh tin nhắn hội thoại | Gọi tới: summarizeToolCalls, compactText.
func summarizeHistoryMessage(message map[string]any) string {
	role, _ := message["role"].(string)
	var parts []string
	if calls, ok := message["tool_calls"]; ok {
		parts = append(parts, summarizeToolCalls(calls))
	}
	if content, ok := message["content"].(string); ok && strings.TrimSpace(content) != "" {
		limit := 450
		if isErr, _ := message["_is_error"].(bool); isErr {
			limit = 900
		}
		parts = append(parts, compactText(content, limit))
	}
	if len(parts) == 0 {
		return ""
	}
	return role + ": " + strings.Join(parts, " | ")
}

// [summarizeToolCalls] Tác dụng: Xử lý nghiệp vụ summarize công cụ (Tool Call) calls | Gọi tới: json.Marshal, json.Unmarshal.
func summarizeToolCalls(raw any) string {
	encoded, err := json.Marshal(raw)
	if err != nil {
		return "tool call"
	}
	var calls []map[string]any
	if json.Unmarshal(encoded, &calls) != nil {
		return "tool call"
	}
	var summaries []string
	for _, call := range calls {
		name, _ := call["name"].(string)
		fn, _ := call["function"].(map[string]any)
		if name == "" {
			name, _ = fn["name"].(string)
		}
		args, _ := call["arguments"].(map[string]any)
		if len(args) == 0 {
			args, _ = fn["arguments"].(map[string]any)
		}
		if rawArgs, ok := fn["arguments"].(string); ok && len(args) == 0 {
			_ = json.Unmarshal([]byte(rawArgs), &args)
		}
		shortArgs := make(map[string]any)
		for key, value := range args {
			if text, ok := value.(string); ok && len(text) > 300 {
				shortArgs[key] = fmt.Sprintf("[omitted %d characters]", len(text))
			} else if strings.Contains(strings.ToLower(key), "content") || strings.Contains(strings.ToLower(key), "patch") {
				shortArgs[key] = "[omitted file content]"
			} else {
				shortArgs[key] = value
			}
		}
		argJSON, _ := json.Marshal(shortArgs)
		summaries = append(summaries, name+" "+string(argJSON))
	}
	return strings.Join(summaries, "; ")
}

// [compactText] Tác dụng: Nén gọn ngữ cảnh / dữ liệu text | Tệp: internal/agent/session.go.
func compactText(text string, maxChars int) string {
	text = strings.Join(strings.Fields(text), " ")
	runes := []rune(text)
	if len(runes) <= maxChars {
		return text
	}
	return string(runes[:maxChars]) + "..."
}

// [truncatePreservingEnds] Tác dụng: Xử lý nghiệp vụ truncate preserving ends | Tệp: internal/agent/session.go.
func truncatePreservingEnds(text string, maxChars int) string {
	runes := []rune(text)
	if len(runes) <= maxChars {
		return text
	}
	marker := []rune(fmt.Sprintf("\n...[tool output truncated: %d chars omitted]...\n", len(runes)-maxChars))
	if len(marker) >= maxChars {
		return string(runes[:maxChars])
	}
	keep := maxChars - len(marker)
	head := keep / 2
	tail := keep - head
	return string(runes[:head]) + string(marker) + string(runes[len(runes)-tail:])
}

// -----------------------------------------------------------------------------
// Section: transcript.go
// -----------------------------------------------------------------------------

// =============================================================================
// TRANSCRIPT LOGGER — PERSISTENCE & AUDIT TRAIL (Antigravity JSONL)
// =============================================================================

// [TranscriptLogger] Cấu trúc dữ liệu (struct) biểu diễn transcript logger (internal/agent/session.go).
type TranscriptLogger struct {
	mu   sync.Mutex
	file *os.File
}

// [NewTranscriptLogger] Tác dụng: Khởi tạo đối tượng mới cho transcript logger | Gọi tới: os.TempDir, os.MkdirAll, os.OpenFile.
func NewTranscriptLogger(sessionDir, sessionID string) (*TranscriptLogger, error) {
	if sessionDir == "" {
		sessionDir = filepath.Join(os.TempDir(), "ttgide_transcripts")
	}
	dir := filepath.Join(sessionDir, sessionID)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, "transcript.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0644)
	if err != nil {
		return nil, err
	}
	return &TranscriptLogger{file: f}, nil
}

// [TranscriptLogger.Log] Tác dụng: Xử lý nghiệp vụ log | Gọi tới: Format, UTC, json.Marshal, Write.
func (tl *TranscriptLogger) Log(stepType string, data any) {
	if tl == nil || tl.file == nil {
		return
	}
	tl.mu.Lock()
	defer tl.mu.Unlock()

	entry := map[string]any{
		"timestamp": time.Now().UTC().Format(time.RFC3339Nano),
		"type":      stepType,
		"data":      data,
	}
	line, _ := json.Marshal(entry)
	tl.file.Write(append(line, '\n'))
}

// [TranscriptLogger.Close] Tác dụng: Đóng kết nối / giải phóng tài nguyên close | Gọi tới: Close.
func (tl *TranscriptLogger) Close() {
	if tl != nil && tl.file != nil {
		tl.file.Close()
	}
}

// [AgentRuntime.SessionWorkingDirectory] Tác dụng: Xử lý nghiệp vụ phiên hội thoại (Session) working directory | Gọi tới: workingDir, GetWorkspaceRoot.
func (h *AgentRuntime) SessionWorkingDirectory(id string) string {
	if dir := h.sessions.lifecycle.workingDir(id); dir != "" {
		return dir
	}
	if h.contextEngine != nil {
		return h.contextEngine.GetWorkspaceRoot()
	}
	return ""
}

// [AgentRuntime.ActiveRunIDs] Tác dụng: Xử lý nghiệp vụ active run ids | Tệp: internal/agent/session.go.
func (h *AgentRuntime) ActiveRunIDs() []string {
	h.sessions.lifecycle.runMu.Lock()
	defer h.sessions.lifecycle.runMu.Unlock()
	ids := []string{}
	for id, running := range h.sessions.lifecycle.running {
		if running {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return ids
}
