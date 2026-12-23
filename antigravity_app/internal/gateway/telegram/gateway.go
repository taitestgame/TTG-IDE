// ============================================================================
// TỆP: internal/gateway/telegram/gateway.go
// MỤC ĐÍCH: Gateway Telegram: vòng lặp polling, xử lý lệnh/callback, chuyển tin nhắn tới agent và gửi phản hồi, tệp đính kèm.
// LIÊN KẾT: app.go tạo qua NewGateway và đăng ký handler (SetModelHandler...); gọi Client, DispatchFunc, model_menu.go, question.go, progress.go.
// ============================================================================

package telegram

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	asstArtifacts "ttgide/internal/assistant/artifacts"
	"ttgide/internal/logger"
)

// DispatchResult is what a dispatch returns: the answer text, files written by
// mutating tools during this run only, and the facts the gateway prints in its
// latency trace. Artifacts are never inferred from the answer text.
// [DispatchResult] Cấu trúc dữ liệu (struct) biểu diễn dispatch result (internal/gateway/telegram/gateway.go).
type DispatchResult struct {
	Answer    string
	Artifacts []string
	SessionID string
	Model     string
	Provider  string
	ToolCalls int
}

// DispatchFunc processes an inbound message through the AI Agent runtime.
type DispatchFunc func(ctx context.Context, chatID int64, sender, prompt, replyContext, sessionHint string, attachments []string) (DispatchResult, error)

// Gateway is the multi-platform messaging adapter for Telegram
// [Gateway] Cấu trúc dữ liệu (struct) biểu diễn gateway (internal/gateway/telegram/gateway.go).
type Gateway struct {
	mu                sync.RWMutex
	cfg               GatewayConfig
	client            *Client
	dispatch          DispatchFunc
	replyLookup       func(int64, int64) string
	replySave         func(int64, int64, string)
	sessionState      func(int64) string
	currentSession    func(int64) string
	modelListFunc     func() ([]string, string)
	modelMenus        map[int64]modelMenu
	infoFunc          func(string) (string, error)
	setModelFunc      func(string) (string, error)
	undoFunc          func(int64) (string, error)
	resetFunc         func(int64) (string, error)
	newSessionFunc    func(int64) (string, error)
	chatFunc          func(int64) (string, error)
	sessionsListFunc  func() []string
	sessionChoices    map[int64]map[string]string
	switchSessionFunc func(int64, string) (string, error)
	screenshotFunc    func() (string, error)
	running           bool
	loopCtx           context.Context
	cancel            context.CancelFunc
	botUser           *User
	status            GatewayStatus
	messagesReceived  int64
	messagesSent      int64
	pendingApproval   map[string]chan bool
	approvalChats     map[string]int64
	activeChatCancel  map[int64]context.CancelFunc
	chatGeneration    map[int64]uint64
	pendingQuestions  map[int64]*pendingQuestion
	seenUpdatesMu     sync.Mutex
	seenUpdates       map[int64]time.Time
	receiptFilePath   string
	chatQueuesMu      sync.Mutex
	chatQueues        map[int64]chan *Message
	// queuedAt records when a message entered the per-chat FIFO, so the trace
	// can separate queue wait from model latency. Keyed by chatID:messageID.
	queuedAtMu    sync.Mutex
	queuedAt      map[string]time.Time
	replySessions map[int64]map[int64]string
}

// NewGateway instantiates a Telegram gateway
// [NewGateway] Tác dụng: Khởi tạo đối tượng mới cho gateway | Gọi tới: NewClient, gw.initReceipts.
func NewGateway(cfg GatewayConfig, client *Client, dispatch DispatchFunc) *Gateway {
	if client == nil {
		client = NewClient("", cfg.BotToken, cfg.ProxyURL)
	}
	gw := &Gateway{
		cfg:              cfg,
		client:           client,
		dispatch:         dispatch,
		pendingApproval:  make(map[string]chan bool),
		approvalChats:    make(map[string]int64),
		activeChatCancel: make(map[int64]context.CancelFunc),
		chatGeneration:   make(map[int64]uint64),
		pendingQuestions: make(map[int64]*pendingQuestion),
		seenUpdates:      make(map[int64]time.Time),
		chatQueues:       make(map[int64]chan *Message),
		queuedAt:         make(map[string]time.Time),
		replySessions:    make(map[int64]map[int64]string),
	}
	gw.initReceipts()
	return gw
}

// SetModelHandler registers hooks to inspect and switch the active AI model
// [Gateway.SetModelHandler] Tác dụng: Thiết lập cấu hình / giá trị cho Model AI handler | Tệp: internal/gateway/telegram/gateway.go.
func (g *Gateway) SetModelHandler(listFunc func() ([]string, string), setFunc func(string) (string, error)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.modelListFunc = listFunc
	g.setModelFunc = setFunc
}

// SetUndoHandler registers a hook to undo or rollback the last turn
// [Gateway.SetReplySessionStore] Tác dụng: Thiết lập cấu hình / giá trị cho reply phiên hội thoại (Session) store | Tệp: internal/gateway/telegram/gateway.go.
func (g *Gateway) SetReplySessionStore(lookup func(int64, int64) string, save func(int64, int64, string)) {
	g.replyLookup, g.replySave = lookup, save
}

// [Gateway.SetSessionStateHandler] Tác dụng: Thiết lập cấu hình / giá trị cho phiên hội thoại (Session) state handler | Tệp: internal/gateway/telegram/gateway.go.
func (g *Gateway) SetSessionStateHandler(state func(int64) string) { g.sessionState = state }

// [Gateway.SetInfoHandler] Tác dụng: Thiết lập cấu hình / giá trị cho info handler | Tệp: internal/gateway/telegram/gateway.go.
func (g *Gateway) SetInfoHandler(info func(string) (string, error)) { g.infoFunc = info }

// SetUndoHandler registers a hook to undo or rollback the last turn
// [Gateway.SetCurrentSessionHandler] Tác dụng: Thiết lập cấu hình / giá trị cho current phiên hội thoại (Session) handler | Tệp: internal/gateway/telegram/gateway.go.
func (g *Gateway) SetCurrentSessionHandler(current func(int64) string) { g.currentSession = current }

// [Gateway.SetUndoHandler] Tác dụng: Thiết lập cấu hình / giá trị cho undo handler | Tệp: internal/gateway/telegram/gateway.go.
func (g *Gateway) SetUndoHandler(undoFunc func(int64) (string, error)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.undoFunc = undoFunc
}

// [Gateway.SetResetHandler] Tác dụng: Thiết lập cấu hình / giá trị cho reset handler | Tệp: internal/gateway/telegram/gateway.go.
func (g *Gateway) SetResetHandler(resetFunc func(int64) (string, error)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.resetFunc = resetFunc
}

// SetNewSessionHandler registers a hook to create a fresh session for Telegram
// [Gateway.SetNewSessionHandler] Tác dụng: Thiết lập cấu hình / giá trị cho new phiên hội thoại (Session) handler | Tệp: internal/gateway/telegram/gateway.go.
func (g *Gateway) SetNewSessionHandler(newFunc func(int64) (string, error)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.newSessionFunc = newFunc
}

// SetChatHandler returns Telegram to its isolated conversation after an IDE session was selected.
// [Gateway.SetChatHandler] Tác dụng: Thiết lập cấu hình / giá trị cho chat handler | Tệp: internal/gateway/telegram/gateway.go.
func (g *Gateway) SetChatHandler(chatFunc func(int64) (string, error)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.chatFunc = chatFunc
}

// SetSessionsHandler registers hooks to list and switch tracked sessions
// [Gateway.SetSessionsHandler] Tác dụng: Thiết lập cấu hình / giá trị cho danh sách phiên hội thoại handler | Tệp: internal/gateway/telegram/gateway.go.
func (g *Gateway) SetSessionsHandler(listFunc func() []string, switchFunc func(int64, string) (string, error)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.sessionsListFunc = listFunc
	g.switchSessionFunc = switchFunc
}

// SetScreenshotHandler registers a hook to take desktop screenshots
// [Gateway.SetScreenshotHandler] Tác dụng: Thiết lập cấu hình / giá trị cho screenshot handler | Tệp: internal/gateway/telegram/gateway.go.
func (g *Gateway) SetScreenshotHandler(screenshotFunc func() (string, error)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.screenshotFunc = screenshotFunc
}

// SendDirectMessage sends a proactive text message directly to a Telegram chat
// [Gateway.SendDirectMessage] Tác dụng: Gửi thông điệp / yêu cầu direct tin nhắn hội thoại | Gọi tới: errors.New, formattedChunks, client.sendEntities, g.rememberCommandReply, atomic.AddInt64.
func (g *Gateway) SendDirectMessage(ctx context.Context, chatID int64, text string) error {
	g.mu.RLock()
	client := g.client
	running := g.running
	g.mu.RUnlock()
	if !running || client == nil {
		return errors.New("telegram gateway is not running")
	}
	for _, chunk := range formattedChunks(text, 3500) {
		sent, err := client.sendEntities(ctx, chatID, chunk.Text, chunk.Entities)
		if err != nil {
			return err
		}
		g.rememberCommandReply(chatID, sent)
		atomic.AddInt64(&g.messagesSent, 1)
	}
	return nil
}

// SendDirectPhoto sends a photo directly to a Telegram chat
// [Gateway.SendDirectPhoto] Tác dụng: Gửi thông điệp / yêu cầu direct photo | Gọi tới: errors.New, client.SendPhoto, g.rememberCommandReply, atomic.AddInt64.
func (g *Gateway) SendDirectPhoto(ctx context.Context, chatID int64, photoPath, caption string) error {
	g.mu.RLock()
	client := g.client
	running := g.running
	g.mu.RUnlock()
	if !running || client == nil {
		return errors.New("telegram gateway is not running")
	}
	sent, err := client.SendPhoto(ctx, chatID, photoPath, caption)
	if err == nil {
		g.rememberCommandReply(chatID, sent)
		atomic.AddInt64(&g.messagesSent, 1)
	}
	return err
}

// Start boots the Telegram polling loop
// [Gateway.Start] Tác dụng: Khởi chạy tiến trình start | Gọi tới: errors.New, GetMe, context.WithCancel, SetMyShortDescription, g.registerCommands, g.pollingLoop.
func (g *Gateway) Start(ctx context.Context) error {
	g.mu.Lock()
	if g.running {
		g.mu.Unlock()
		return errors.New("telegram gateway is already running")
	}

	botUser, err := g.client.GetMe(ctx)
	if err != nil {
		g.mu.Unlock()
		return fmt.Errorf("failed to verify telegram bot token: %w", err)
	}
	g.botUser = botUser

	loopCtx, cancel := context.WithCancel(ctx)
	g.cancel = cancel
	g.loopCtx = loopCtx
	g.running = true
	g.status.Running = true
	g.status.BotUsername = botUser.Username
	g.status.BotID = botUser.ID
	g.status.ConnectedAt = time.Now()
	g.status.LastError = ""
	g.mu.Unlock()

	// Update status indicator to Online if configured
	if g.cfg.StatusIndicator {
		onlineText := g.cfg.StatusOnline
		if onlineText == "" {
			onlineText = "🟢 Online"
		}
		_ = g.client.SetMyShortDescription(ctx, onlineText)
	}

	// Register the bot's "/" menu for the private and group scopes explicitly.
	commands := []BotCommand{
		{Command: "start", Description: "Bắt đầu trò chuyện với bot"},
		{Command: "help", Description: "Xem hướng dẫn và danh sách lệnh bot"},
		{Command: "new", Description: "Bắt đầu phiên làm việc mới độc lập"},
		{Command: "chat", Description: "Quay lại cuộc trò chuyện Telegram riêng"},
		{Command: "tools", Description: "Xem công cụ được bật trong IDE"},
		{Command: "skills", Description: "Xem kỹ năng của workspace"},
		{Command: "mcp", Description: "Xem các kết nối MCP"},
		{Command: "plugins", Description: "Xem gói mở rộng đã cài"},
		{Command: "screenshot", Description: "Chụp ảnh màn hình máy tính gửi về Telegram"},
		{Command: "model", Description: "Xem và đổi model AI đang sử dụng"},
		{Command: "sessions", Description: "Danh sách và chuyển phiên làm việc"},
		{Command: "status", Description: "Xem trạng thái hệ thống bot"},
		{Command: "undo", Description: "Thu hồi lượt chat, không thay đổi tệp"},
		{Command: "stop", Description: "Dừng ngay tác vụ đang chạy"},
		{Command: "plan", Description: "Lập kế hoạch trước khi thực hiện"},
		{Command: "goal", Description: "Thực hiện công việc nhiều bước"},
		{Command: "test", Description: "Chạy kiểm thử phù hợp"},
		{Command: "schedule", Description: "Yêu cầu lên lịch công việc"},
		{Command: "learn", Description: "Ghi nhớ hướng dẫn của bạn"},
	}
	g.registerCommands(loopCtx, commands)

	go g.pollingLoop(loopCtx)
	return nil
}

// registerCommands pushes the "/" menu to every scope we serve and records
// any failure on the gateway status so the IDE can surface it. Errors are
// never swallowed here: an unregistered menu is invisible in Telegram.
// [Gateway.registerCommands] Tác dụng: Đăng ký năng lực / công cụ commands | Gọi tới: DeleteMyCommandsForScope, SetMyCommands.
func (g *Gateway) registerCommands(ctx context.Context, commands []BotCommand) {
	// The default scope is the only one every Telegram client reads. Per-chat
	// scopes are resolved first when present, so an older build that wrote
	// private/group scopes shadows the default and desktop and mobile end up
	// showing different menus. Clear those stale scopes, then register default.
	for _, stale := range []map[string]any{
		{"type": "all_private_chats"},
		{"type": "all_group_chats"},
	} {
		if err := g.client.DeleteMyCommandsForScope(ctx, stale); err != nil {
			fmt.Printf("[TG-WARN] deleteMyCommands(%v): %v\n", stale["type"], err)
		}
	}

	if err := g.client.SetMyCommands(ctx, commands); err != nil {
		msg := fmt.Sprintf("setMyCommands(default): %v", err)
		g.mu.Lock()
		g.status.LastError = msg
		g.mu.Unlock()
		fmt.Printf("[TG-ERROR] %s\n", msg)
		return
	}
	g.mu.Lock()
	if strings.HasPrefix(g.status.LastError, "setMyCommands(") {
		g.status.LastError = ""
	}
	g.mu.Unlock()
}

// Stop cleans up and halts the gateway
// [Gateway.Stop] Tác dụng: Dừng tiến trình stop | Gọi tới: g.cancel, context.WithTimeout, context.Background, cancel, SetMyShortDescription.
func (g *Gateway) Stop() error {
	g.mu.Lock()
	if !g.running {
		g.mu.Unlock()
		return nil
	}
	g.running = false
	g.status.Running = false
	g.loopCtx = nil
	if g.cancel != nil {
		g.cancel()
	}
	g.mu.Unlock()

	// Update status indicator to Offline
	if g.cfg.StatusIndicator {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		offlineText := g.cfg.StatusOffline
		if offlineText == "" {
			offlineText = "🔴 Offline"
		}
		_ = g.client.SetMyShortDescription(ctx, offlineText)
	}

	return nil
}

// IsRunning reports whether the gateway is active
// [Gateway.IsRunning] Tác dụng: Kiểm tra điều kiện running | Tệp: internal/gateway/telegram/gateway.go.
func (g *Gateway) IsRunning() bool {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.running
}

// Status returns a snapshot of gateway health
// [Gateway.Status] Tác dụng: Xử lý nghiệp vụ status | Gọi tới: atomic.LoadInt64.
func (g *Gateway) Status() GatewayStatus {
	g.mu.RLock()
	defer g.mu.RUnlock()
	status := g.status
	status.MessagesReceived = atomic.LoadInt64(&g.messagesReceived)
	status.MessagesSent = atomic.LoadInt64(&g.messagesSent)
	return status
}

// QueuePrompt routes a local IDE chat message through Telegram's per-chat FIFO.
// [Gateway.QueuePrompt] Tác dụng: Xử lý nghiệp vụ queue câu lệnh Prompt | Gọi tới: errors.New, g.enqueueMessage, UnixNano.
func (g *Gateway) QueuePrompt(chatID int64, prompt string) error {
	prompt = strings.TrimSpace(prompt)
	if chatID == 0 || prompt == "" {
		return errors.New("chat ID và nội dung là bắt buộc")
	}
	g.mu.RLock()
	ctx, running := g.loopCtx, g.running
	g.mu.RUnlock()
	if !running || ctx == nil {
		return errors.New("telegram gateway chưa khởi động")
	}
	return g.enqueueMessage(ctx, &Message{
		MessageID: time.Now().UnixNano(),
		From:      &User{FirstName: "IDE"},
		Chat:      Chat{ID: chatID},
		Text:      prompt,
		Local:     true,
	})
}

// [Gateway.isAllowed] Tác dụng: Kiểm tra điều kiện allowed | Tệp: internal/gateway/telegram/gateway.go.
func (g *Gateway) isAllowed(user *User) bool {
	if len(g.cfg.AllowedUsers) == 0 {
		return false // SECURITY: Bắt buộc phải cấu hình Allowlist trước khi cho phép điều khiển desktop
	}
	if user == nil {
		return false
	}

	uidStr := strconv.FormatInt(user.ID, 10)
	uname := strings.TrimPrefix(strings.ToLower(user.Username), "@")

	for _, allowed := range g.cfg.AllowedUsers {
		allowed = strings.TrimSpace(strings.ToLower(allowed))
		if allowed == "" {
			continue
		}
		if allowed == uidStr || strings.TrimPrefix(allowed, "@") == uname {
			return true
		}
	}
	return false
}

// [Gateway.pollingLoop] Tác dụng: Xử lý nghiệp vụ polling loop | Gọi tới: GetUpdates, errors.Is, err.Error, isPollingConflict, cancel, g.handleCallbackQuery, g.isUpdateAdmitted, atomic.AddInt64, g.enqueueMessage.
func (g *Gateway) pollingLoop(ctx context.Context) {
	var offset int64 = 0

	// Handle cold-boot pending queue
	if g.cfg.DropPendingOnColdBoot {
		updates, err := g.client.GetUpdates(ctx, -1, 1, 1, nil)
		if err == nil && len(updates) > 0 {
			offset = updates[len(updates)-1].UpdateID + 1
		}
	}

	timeoutSec := g.cfg.PollingTimeoutSeconds
	if timeoutSec <= 0 {
		timeoutSec = 30
	}

	for {
		select {
		case <-ctx.Done():
			return
		default:
		}

		updates, err := g.client.GetUpdates(ctx, offset, 100, timeoutSec, []string{"message", "callback_query"})
		if err != nil {
			if errors.Is(err, context.Canceled) {
				return
			}
			g.mu.Lock()
			g.status.LastError = err.Error()
			if isPollingConflict(err) {
				g.running = false
				g.status.Running = false
				cancel := g.cancel
				g.mu.Unlock()
				if cancel != nil {
					cancel()
				}
				return
			}
			g.mu.Unlock()
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
			}
			continue
		}

		for _, update := range updates {
			if update.UpdateID >= offset {
				offset = update.UpdateID + 1
				g.mu.Lock()
				g.status.LastUpdateID = offset
				g.mu.Unlock()
			}

			// Handle inline callback query (e.g. approval buttons)
			if update.CallbackQuery != nil {
				go g.handleCallbackQuery(ctx, update.CallbackQuery)
				continue
			}

			// Hermes Update Admission Check (Chống update trùng/replay sau reconnect)
			if g.isUpdateAdmitted(update.UpdateID) {
				continue
			}

			// Handle chat message qua hàng đợi tuần tự FIFO theo chat (Hermes PerChatUpdateProcessor)
			if update.Message != nil {
				atomic.AddInt64(&g.messagesReceived, 1)
				_ = g.enqueueMessage(ctx, update.Message)
			}
		}
	}
}

// [isPollingConflict] Tác dụng: Kiểm tra điều kiện polling conflict | Gọi tới: err.Error.
func isPollingConflict(err error) bool {
	if err == nil {
		return false
	}
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "409") && strings.Contains(message, "getupdates")
}

// [Gateway.handleCallbackQuery] Tác dụng: Xử lý sự kiện / yêu cầu callback query | Gọi tới: g.isAllowed, AnswerCallbackQuery, g.handleModelCallback, SendMessage.
func (g *Gateway) handleCallbackQuery(ctx context.Context, cb *CallbackQuery) {
	if !g.isAllowed(&cb.From) {
		_ = g.client.AnswerCallbackQuery(ctx, cb.ID, "Unauthorized")
		return
	}

	data := cb.Data
	if strings.HasPrefix(data, "mdlpage:") || strings.HasPrefix(data, "mdlset:") {
		g.handleModelCallback(ctx, cb)
		return
	}
	if strings.HasPrefix(data, "appr:") || strings.HasPrefix(data, "deny:") {
		parts := strings.SplitN(data, ":", 2)
		action := parts[0]
		approvalID := parts[1]

		g.mu.Lock()
		ch, exists := g.pendingApproval[approvalID]
		if !exists || cb.Message == nil || cb.Message.Chat.ID != g.approvalChats[approvalID] {
			g.mu.Unlock()
			_ = g.client.AnswerCallbackQuery(ctx, cb.ID, "Yêu cầu đã hết hạn hoặc không thuộc cuộc trò chuyện này")
			return
		}
		if exists {
			delete(g.pendingApproval, approvalID)
			delete(g.approvalChats, approvalID)
		}
		g.mu.Unlock()

		approved := action == "appr"
		if exists && ch != nil {
			ch <- approved
			close(ch)
		}

		answerText := "Approval Denied ❌"
		if approved {
			answerText = "Action Approved ✅"
		}
		_ = g.client.AnswerCallbackQuery(ctx, cb.ID, answerText)

		if cb.Message != nil {
			chatText := fmt.Sprintf("%s\nResult: %s", cb.Message.Text, answerText)
			_, _ = g.client.SendMessage(ctx, cb.Message.Chat.ID, chatText, nil)
		}
	}
}

// [Gateway.handleMessage] Tác dụng: Xử lý sự kiện / yêu cầu tin nhắn hội thoại | Gọi tới: g.takeQueuedAt, g.isAllowed, SendMessage, g.currentSession, g.rememberReplySession, g.sendCommandText, g.newSessionFunc, g.resetFunc, g.chatFunc, g.sessionsListFunc, sb.WriteString, g.switchSessionFunc, g.modelListFunc, g.Status, g.sessionState, g.showModelMenu, g.setModelFunc, g.infoFunc, err.Error, g.undoFunc, g.screenshotFunc, os.Remove, SendPhoto, cancel, context.WithTimeout, context.WithValue, prevCancel, GetFile, DownloadFile, g.replyLookup, DeleteMessage, queuedAt.IsZero, g.dispatch, chatCtx.Err, logger.Log, errors.Is, formattedChunks, sendEntities, atomic.AddInt64, sendErr.Error, g.sendArtifacts.
func (g *Gateway) handleMessage(ctx context.Context, msg *Message) {
	chatID := msg.Chat.ID
	defer g.takeQueuedAt(chatID, msg.MessageID)
	if !msg.Local && !g.isAllowed(msg.From) {
		if msg.From == nil {
			return
		}
		var warnText string
		if len(g.cfg.AllowedUsers) == 0 {
			warnText = fmt.Sprintf("⛔ **Cảnh báo bảo mật TTG-IDE**\n\nBot Telegram chưa được cấu hình danh sách người dùng cho phép (Allowed Users).\n\nDo bot có quyền điều khiển máy tính và thực thi lệnh hệ điều hành, bạn cần vào **Cài đặt TTG-IDE -> Bot Telegram Gateway -> Thêm User ID của bạn**:\n`%d`\nvào danh sách rồi bấm Lưu để kích hoạt quyền truy cập.", msg.From.ID)
		} else {
			warnText = fmt.Sprintf("⛔ **Truy cập bị từ chối**: Tài khoản của bạn (ID: `%d`, @%s) không nằm trong danh sách được cấp quyền của TTG-IDE.", msg.From.ID, msg.From.Username)
		}
		_, _ = g.client.SendMessage(ctx, chatID, warnText, nil)
		return
	}

	text := strings.TrimSpace(msg.Text)
	if text == "" {
		text = strings.TrimSpace(msg.Caption)
	}

	// Commands
	if strings.HasPrefix(text, "/") {
		defer func() {
			if g.currentSession != nil {
				if id := g.currentSession(chatID); id != "" {
					g.rememberReplySession(chatID, msg.MessageID, id)
				}
			}
		}()
		fields := strings.Fields(text)
		cmd := fields[0]
		commandArgs := strings.TrimSpace(strings.TrimPrefix(text, fields[0]))
		// Hermes parity: Strip @bot_username suffix (vd: /help@ttgidetaitestgame_bot -> /help)
		if atIdx := strings.Index(cmd, "@"); atIdx != -1 {
			cmd = cmd[:atIdx]
		}
		cmd = strings.ToLower(cmd)
		switch cmd {
		case "/start", "/help":
			helpText := "🤖 **TTG-IDE AI Agent Telegram Gateway**\n\n" +
				"Gửi bất kỳ yêu cầu lập trình, câu hỏi, hoặc điều khiển máy tính trực tiếp từ đây!\n\n" +
				"**Các lệnh điều khiển:**\n" +
				"• `/start` - Bắt đầu trò chuyện với bot\n" +
				"• `/model` - Xem model hiện tại hoặc danh sách model trong IDE\n" +
				"• `/model <tên/id>` - Đổi model đang dùng (vd: `/model gemini` hoặc `/model deepseek`)\n" +
				"• `/sessions` - Xem các phiên làm việc trong IDE\n" +
				"• `/sessions <số>` - Chuyển sang một phiên IDE\n" +
				"• `/new` - Tạo phiên IDE mới để tiếp tục code\n" +
				"• `/chat` - Tạo chat mới sạch; giữ lịch sử phiên cũ để reply\n" +
				"• `/tools`, `/skills`, `/mcp`, `/plugins` - Xem catalog trong IDE\n" +
				"• `/screenshot` - Chụp ngay ảnh màn hình PC gửi về Telegram\n" +
				"• `/undo` - Thu hồi lượt chat cuối; không hoàn tác tệp\n" +
				"• `/status` - Xem trạng thái hệ thống\n" +
				"• `/stop` - Hủy tác vụ đang chạy dở\n" +
				"• `/plan`, `/goal`, `/test`, `/schedule`, `/learn` - Yêu cầu lập kế hoạch, kiểm thử, lên lịch và ghi nhớ.\n" +
				"• Đính kèm ảnh hoặc tệp tin để xử lý trong phiên hiện tại."
			g.sendCommandText(ctx, chatID, helpText)
			return

		case "/new":
			if g.newSessionFunc != nil {
				res, err := g.newSessionFunc(chatID)
				if err != nil {
					g.sendCommandText(ctx, chatID, fmt.Sprintf("❌ Lỗi tạo session mới: %v", err))
				} else {
					g.sendCommandText(ctx, chatID, fmt.Sprintf("🆕 **Đã bắt đầu phiên mới!**\n%s", res))
				}
				return
			}
			g.sendCommandText(ctx, chatID, "❌ Chức năng tạo phiên chưa sẵn sàng.")
			return

		case "/reset":
			if g.resetFunc != nil {
				res, err := g.resetFunc(chatID)
				if err != nil {
					g.sendCommandText(ctx, chatID, fmt.Sprintf("❌ Lỗi làm mới ngữ cảnh: %v", err))
				} else {
					g.sendCommandText(ctx, chatID, "🔄 "+res)
				}
				return
			}
			g.sendCommandText(ctx, chatID, "❌ Chức năng làm mới ngữ cảnh chưa sẵn sàng.")
			return

		case "/chat":
			if g.chatFunc != nil {
				res, err := g.chatFunc(chatID)
				if err != nil {
					g.sendCommandText(ctx, chatID, fmt.Sprintf("❌ Lỗi quay lại chat Telegram: %v", err))
				} else {
					g.sendCommandText(ctx, chatID, "💬 "+res)
				}
				return
			}
			g.sendCommandText(ctx, chatID, "❌ Chức năng quay lại chat riêng chưa sẵn sàng.")
			return

		case "/sessions":
			if commandArgs == "" {
				if g.sessionsListFunc != nil {
					list := g.sessionsListFunc()
					choices := map[string]string{}
					for index, line := range list {
						if _, id, ok := strings.Cut(line, "\nID: "); ok {
							choices[strconv.Itoa(index+1)] = strings.TrimSpace(id)
						}
					}
					g.mu.Lock()
					if g.sessionChoices == nil {
						g.sessionChoices = make(map[int64]map[string]string)
					}
					g.sessionChoices[chatID] = choices
					g.mu.Unlock()
					var sb strings.Builder
					sb.WriteString("📂 **Các phiên IDE:**\n\n")
					if len(list) == 0 {
						sb.WriteString("Chưa có phiên làm việc nào được lưu.\n")
					} else {
						for _, s := range list {
							sb.WriteString(fmt.Sprintf("%s\n", s))
						}
					}
					sb.WriteString("\n💡 Gõ `/sessions <số>` để tiếp tục một phiên IDE.")
					sb.WriteString("\n💡 Gõ `/new` tạo session IDE mới; gõ `/chat` để quay lại chat Telegram.")
					g.sendCommandText(ctx, chatID, sb.String())
				} else {
					g.sendCommandText(ctx, chatID, "ℹ️ Chưa có phiên nào khả dụng.")
				}
				return
			}
			target := commandArgs
			if g.switchSessionFunc != nil {
				if _, err := strconv.Atoi(target); err == nil {
					g.mu.RLock()
					id := g.sessionChoices[chatID][target]
					g.mu.RUnlock()
					if id == "" {
						g.sendCommandText(ctx, chatID, "Gõ /sessions để tải danh sách trước khi chọn số.")
						return
					}
					target = id
				}
				title, err := g.switchSessionFunc(chatID, target)
				if err != nil {
					g.sendCommandText(ctx, chatID, fmt.Sprintf("❌ Lỗi chuyển phiên: %v", err))
				} else {
					g.sendCommandText(ctx, chatID, fmt.Sprintf("🔗 **Đang theo dõi phiên làm việc:**\n%s\n\nTừ bây giờ các câu hỏi trên Telegram sẽ tiếp tục công việc trong phiên này!", title))
				}
				return
			}
			g.sendCommandText(ctx, chatID, "❌ Chức năng chuyển session chưa sẵn sàng.")
			return

		case "/status":
			activeModelInfo := "chưa chọn model Telegram"
			if g.modelListFunc != nil {
				_, active := g.modelListFunc()
				if active != "" {
					activeModelInfo = active
				}
			}
			status := g.Status()
			g.mu.RLock()
			active := g.activeChatCancel[chatID] != nil
			g.mu.RUnlock()
			g.chatQueuesMu.Lock()
			queued := len(g.chatQueues[chatID])
			g.chatQueuesMu.Unlock()
			statusText := fmt.Sprintf("🟢 **TTG-IDE Agent Online**\n\n"+
				"• Bot: @%s\n"+
				"• Model Telegram: `%s`\n"+
				"• Tin Nhắn Đã Nhận: %d\n"+
				"• Tin Nhắn Đã Gửi: %d",
				status.BotUsername, activeModelInfo, status.MessagesReceived, status.MessagesSent)
			statusText += fmt.Sprintf("\n• Tác vụ đang chạy: %t\n• Đang chờ: %d", active, queued)
			if g.sessionState != nil {
				statusText += "\n\n" + g.sessionState(chatID)
			}
			if status.LastError != "" {
				statusText += fmt.Sprintf("\n\n⚠️ Polling error: `%s`", status.LastError)
			}
			g.sendCommandText(ctx, chatID, statusText)
			return

		case "/model":
			if commandArgs == "" {
				g.showModelMenu(ctx, chatID, 0, "")
				return
			}
			target := commandArgs
			if g.setModelFunc != nil {
				switched, err := g.setModelFunc(target)
				if err != nil {
					g.sendCommandText(ctx, chatID, fmt.Sprintf("❌ Lỗi chuyển model: %v", err))
				} else {
					g.sendCommandText(ctx, chatID, fmt.Sprintf("✅ Đã chuyển thành công sang model:\n**%s**", switched))
				}
			} else {
				g.sendCommandText(ctx, chatID, "❌ Chức năng đổi model chưa sẵn sàng.")
			}
			return

		case "/tools", "/skills", "/mcp", "/plugins":
			if g.infoFunc == nil {
				g.sendCommandText(ctx, chatID, "Chưa kết nối catalog IDE.")
				return
			}
			result, err := g.infoFunc(strings.TrimPrefix(cmd, "/"))
			if err != nil {
				result = err.Error()
			}
			g.sendCommandText(ctx, chatID, result)
			return

		case "/undo":
			if g.undoFunc != nil {
				res, err := g.undoFunc(chatID)
				if err != nil {
					g.sendCommandText(ctx, chatID, fmt.Sprintf("❌ Lỗi hoàn tác: %v", err))
				} else {
					g.sendCommandText(ctx, chatID, fmt.Sprintf("↩️ %s", res))
				}
				return
			}
			g.sendCommandText(ctx, chatID, "❌ Chức năng hoàn tác chưa sẵn sàng.")
			return

		case "/screenshot", "/anh":
			if g.screenshotFunc != nil {
				path, err := g.screenshotFunc()
				if err != nil {
					g.sendCommandText(ctx, chatID, fmt.Sprintf("❌ Lỗi chụp màn hình: %v", err))
				} else {
					defer os.Remove(path)
					caption := fmt.Sprintf("📸 Ảnh chụp màn hình máy tính (%s)", time.Now().Format("15:04:05"))
					if _, err := g.client.SendPhoto(ctx, chatID, path, caption); err != nil {
						g.sendCommandText(ctx, chatID, fmt.Sprintf("❌ Đã chụp ảnh nhưng Telegram không nhận được ảnh: %v", err))
					}
				}
				return
			}
			g.sendCommandText(ctx, chatID, "❌ Chức năng chụp ảnh chưa sẵn sàng.")
			return

		case "/stop":
			g.mu.Lock()
			cancel, ok := g.activeChatCancel[chatID]
			if ok {
				cancel()
				delete(g.activeChatCancel, chatID)
			}
			g.mu.Unlock()
			message := "ℹ️ Hiện không có tác vụ nào đang chạy."
			if ok {
				message = "🛑 Đã gửi yêu cầu dừng tác vụ hiện tại."
			}
			g.sendCommandText(ctx, chatID, message)
			return

		case "/plan", "/goal", "/test", "/learn", "/schedule", "/grill-me", "/reverse-engineer-anything":
			// Task commands use the same runtime interpretation as the IDE.

		default:
			// Hermes parity: Lệnh không nhận diện không để rơi xuống luồng chat AI
			g.sendCommandText(ctx, chatID, fmt.Sprintf("❓ Lệnh `%s` không được hỗ trợ. Gõ `/help` hoặc bấm `/` để xem menu lệnh.", cmd))
			return
		}
	}

	// Create scoped execution context for cancellation
	chatCtx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	progress := &runProgress{phase: "Đang chuẩn bị yêu cầu", updated: time.Now()}
	chatCtx = context.WithValue(chatCtx, progressKey{}, progress)
	g.mu.Lock()
	if msg.generation != g.chatGeneration[chatID] {
		g.mu.Unlock()
		cancel()
		return
	}
	if prevCancel, exists := g.activeChatCancel[chatID]; exists && prevCancel != nil {
		prevCancel()
	}
	g.activeChatCancel[chatID] = cancel
	g.mu.Unlock()

	defer func() {
		g.mu.Lock()
		delete(g.activeChatCancel, chatID)
		g.mu.Unlock()
		cancel()
	}()

	// Process media attachments
	var attachments []string
	mediaDir := filepath.Join(os.TempDir(), "ttgide_telegram_media")

	// 1. Photo
	if len(msg.Photo) > 0 {
		bestPhoto := msg.Photo[len(msg.Photo)-1]
		if filePath, err := g.client.GetFile(chatCtx, bestPhoto.FileID); err == nil {
			dest := filepath.Join(mediaDir, fmt.Sprintf("photo_%s_%s", bestPhoto.FileUniqueID, filepath.Base(filePath)))
			if err := g.client.DownloadFile(chatCtx, filePath, dest); err == nil {
				attachments = append(attachments, dest)
			}
		}
	}

	// 2. Document
	if msg.Document != nil {
		if filePath, err := g.client.GetFile(chatCtx, msg.Document.FileID); err == nil {
			dest := filepath.Join(mediaDir, fmt.Sprintf("doc_%d_%s", msg.MessageID, filepath.Base(msg.Document.FileName)))
			if err := g.client.DownloadFile(chatCtx, filePath, dest); err == nil {
				attachments = append(attachments, dest)
			}
		}
	}

	// 3. Voice
	if msg.Voice != nil {
		if filePath, err := g.client.GetFile(chatCtx, msg.Voice.FileID); err == nil {
			dest := filepath.Join(mediaDir, fmt.Sprintf("voice_%d.ogg", msg.MessageID))
			if err := g.client.DownloadFile(chatCtx, filePath, dest); err == nil {
				attachments = append(attachments, dest)
			}
		}
	}

	if text == "" && len(attachments) == 0 {
		return
	}
	defer func() {
		for _, path := range attachments {
			_ = os.Remove(path)
		}
	}()

	statusMsg, _ := g.client.SendMessage(chatCtx, chatID, "⏳ Đang xử lý · /status xem trạng thái · /stop để dừng", nil)
	started := time.Now()
	// One worker owns placeholder edits; join it before deleting the placeholder.
	typingStop := make(chan struct{})
	typingDone := make(chan struct{})
	go func() {
		defer close(typingDone)
		notifyCtx, notifyCancel := context.WithTimeout(chatCtx, 3*time.Second)
		_ = g.client.SendChatAction(notifyCtx, chatID, "typing")
		notifyCancel()
		ticker := time.NewTicker(4 * time.Second)
		defer ticker.Stop()
		progressTicker := time.NewTicker(15 * time.Second)
		defer progressTicker.Stop()
		for {
			select {
			case <-chatCtx.Done():
				return
			case <-typingStop:
				return
			case <-ticker.C:
				notifyCtx, notifyCancel := context.WithTimeout(chatCtx, 3*time.Second)
				_ = g.client.SendChatAction(notifyCtx, chatID, "typing")
				notifyCancel()
			case <-progressTicker.C:
				if statusMsg != nil {
					notifyCtx, notifyCancel := context.WithTimeout(chatCtx, 3*time.Second)
					_, _ = g.client.EditMessageText(notifyCtx, chatID, statusMsg.MessageID, progress.text(started))
					notifyCancel()
				}
			}
		}
	}()

	// Every message, greetings included, goes through the model. No fast-path:
	// a hardcoded greeting skips the model and hides the real latency.

	// Dispatch to Agent Runtime
	senderName := "User"
	if msg.From != nil && msg.From.FirstName != "" {
		senderName = msg.From.FirstName
	}

	var replyContext string
	var sessionHint string
	if msg.ReplyToMessage != nil {
		replyContext = strings.TrimSpace(msg.ReplyToMessage.Text)
		if replyContext == "" {
			replyContext = strings.TrimSpace(msg.ReplyToMessage.Caption)
		}
		g.mu.RLock()
		sessionHint = g.replySessions[chatID][msg.ReplyToMessage.MessageID]
		g.mu.RUnlock()
		if sessionHint == "" && g.replyLookup != nil {
			sessionHint = g.replyLookup(chatID, msg.ReplyToMessage.MessageID)
		}
		if sessionHint == "" {
			close(typingStop)
			<-typingDone
			if statusMsg != nil {
				_ = g.client.DeleteMessage(ctx, chatID, statusMsg.MessageID)
			}
			_, _ = g.client.SendMessage(chatCtx, chatID, "Không tìm thấy session của tin được reply. Dùng /sessions để chọn phiên; tôi không tự chuyển sang phiên khác.", nil)
			return
		}
	}
	if msg.Local {
		sessionHint = "local:"
	}

	queuedAt := g.takeQueuedAt(chatID, msg.MessageID)
	queueWait := time.Duration(0)
	if !queuedAt.IsZero() {
		queueWait = time.Since(queuedAt)
	}
	tDispatchStart := time.Now()
	result, err := g.dispatch(chatCtx, chatID, senderName, text, replyContext, sessionHint, attachments)
	if chatCtx.Err() != nil {
		err = chatCtx.Err()
	}
	dispatchDuration := time.Since(tDispatchStart)
	if result.SessionID != "" {
		g.rememberReplySession(chatID, msg.MessageID, result.SessionID)
	}
	close(typingStop)
	<-typingDone
	logger.Log("INFO", "Telegram", fmt.Sprintf("chat=%d message=%d model=%s provider=%s tools=%d queue=%v duration=%v artifacts=%d error=%v", chatID, msg.MessageID, result.Model, result.Provider, result.ToolCalls, queueWait, dispatchDuration, len(result.Artifacts), err))

	// Remove the working placeholder message once response is ready
	if statusMsg != nil {
		_ = g.client.DeleteMessage(ctx, chatID, statusMsg.MessageID)
	}

	if err != nil {
		if errors.Is(err, context.Canceled) {
			return
		}
		_, _ = g.client.SendMessage(ctx, chatID, fmt.Sprintf("❌ Lỗi: %s", err.Error()), nil)
		return
	}

	// Send chunked responses (Telegram max message length is 4096)
	chunks := formattedChunks(result.Answer, 3500)
	for _, chunk := range chunks {
		if chatCtx.Err() != nil {
			return
		}
		if strings.TrimSpace(chunk.Text) == "" {
			continue
		}
		sent, sendErr := g.client.sendEntities(chatCtx, chatID, chunk.Text, chunk.Entities)
		if sendErr == nil && sent != nil && result.SessionID != "" {
			g.rememberReplySession(chatID, sent.MessageID, result.SessionID)
		}
		if sendErr == nil {
			atomic.AddInt64(&g.messagesSent, 1)
		} else {
			g.mu.Lock()
			g.status.LastError = "sendMessage: " + sendErr.Error()
			g.mu.Unlock()
			logger.Log("ERROR", "Telegram", "Final response delivery failed: "+sendErr.Error())
		}
	}

	// Log Latency Tracing (Hermes Parity)
	fmt.Printf("[TG-TRACE] chatID=%d msg=%d prompt=%q model=%s provider=%s tools=%d queue=%v duration=%v artifacts=%d\n", chatID, msg.MessageID, text, result.Model, result.Provider, result.ToolCalls, queueWait, dispatchDuration, len(result.Artifacts))

	// Send only artifacts the runtime recorded as written in this run.
	if failed := g.sendArtifacts(chatCtx, chatID, result.Artifacts); failed > 0 {
		_, _ = g.client.SendMessage(chatCtx, chatID, fmt.Sprintf("Không gửi được %d tệp đính kèm. Xem kết quả và trạng thái trong TTG IDE.", failed), nil)
	}
}

// [Gateway.rememberReplySession] Tác dụng: Xử lý nghiệp vụ remember reply phiên hội thoại (Session) | Gọi tới: g.replySave, uint64.
func (g *Gateway) rememberReplySession(chatID, messageID int64, sessionID string) {
	if g.replySave != nil {
		g.replySave(chatID, messageID, sessionID)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.replySessions[chatID] == nil {
		g.replySessions[chatID] = make(map[int64]string)
	}
	g.replySessions[chatID][messageID] = sessionID
	if len(g.replySessions[chatID]) > 512 {
		oldest := int64(^uint64(0) >> 1)
		for id := range g.replySessions[chatID] {
			if id < oldest {
				oldest = id
			}
		}
		delete(g.replySessions[chatID], oldest)
	}
}

// [Gateway.clearReplySessions] Tác dụng: Xử lý nghiệp vụ clear reply danh sách phiên hội thoại | Tệp: internal/gateway/telegram/gateway.go.
func (g *Gateway) clearReplySessions(chatID int64) {
	g.mu.Lock()
	delete(g.replySessions, chatID)
	g.mu.Unlock()
}

// [Gateway.ForgetChatReplies] Tác dụng: Xử lý nghiệp vụ forget chat replies | Gọi tới: g.clearReplySessions.
func (g *Gateway) ForgetChatReplies(chatID int64) { g.clearReplySessions(chatID) }

// sendArtifacts uploads files a mutating tool wrote during the current run.
// No directory scan, no "newest file" heuristic, no path parsing from the
// model's answer: an empty list sends nothing.
// [Gateway.sendArtifacts] Tác dụng: Gửi thông điệp / yêu cầu artifacts | Gọi tới: filepath.IsAbs, os.Stat, info.IsDir, filepath.Base, info.Size, SendChatAction, SendPhoto, SendDocument, atomic.AddInt64, os.Remove.
func (g *Gateway) sendArtifacts(ctx context.Context, chatID int64, artifacts []string) int {
	sent := make(map[string]bool, len(artifacts))
	failed := 0
	for _, raw := range artifacts {
		path := strings.TrimSpace(raw)
		if path == "" || sent[path] {
			continue
		}
		sent[path] = true
		resolved := path
		if !filepath.IsAbs(resolved) && g.cfg.WorkspaceRoot != "" {
			cand := filepath.Join(g.cfg.WorkspaceRoot, ".ttgide", "assistant", "workspace", path)
			if info, err := os.Stat(cand); err == nil && !info.IsDir() {
				resolved = cand
			} else {
				resolved = filepath.Join(g.cfg.WorkspaceRoot, path)
			}
		}
		info, err := os.Stat(resolved)
		if err != nil || info.IsDir() {
			failed++
			continue
		}
		if err := asstArtifacts.VerifyDeliverableIntegrity(resolved); err != nil {
			logger.Log("WARN", "Telegram", fmt.Sprintf("Blocked stale or invalid deliverable %s: %v", filepath.Base(resolved), err))
			failed++
			continue
		}
		sent[resolved] = true

		lower := strings.ToLower(resolved)
		isImage := strings.HasSuffix(lower, ".png") || strings.HasSuffix(lower, ".jpg") ||
			strings.HasSuffix(lower, ".jpeg") || strings.HasSuffix(lower, ".webp") ||
			strings.HasSuffix(lower, ".gif")
		caption := fmt.Sprintf("%s (%.1f KB)", filepath.Base(resolved), float64(info.Size())/1024.0)
		if isImage {
			_ = g.client.SendChatAction(ctx, chatID, "upload_photo")
			_, sendErr := g.client.SendPhoto(ctx, chatID, resolved, "📸 "+caption)
			if sendErr != nil {
				_, sendErr = g.client.SendDocument(ctx, chatID, resolved, "📁 "+caption)
			}
			if sendErr == nil {
				atomic.AddInt64(&g.messagesSent, 1)
			} else {
				failed++
			}
			continue
		}
		_ = g.client.SendChatAction(ctx, chatID, "upload_document")
		if _, err := g.client.SendDocument(ctx, chatID, resolved, "📁 "+caption); err == nil {
			atomic.AddInt64(&g.messagesSent, 1)
		} else {
			failed++
		}
	}
	return failed
}

// RequestApproval displays interactive inline buttons for human confirmation of sensitive actions
// [Gateway.RequestApproval] Tác dụng: Xử lý nghiệp vụ request yêu cầu phê duyệt quyền | Gọi tới: newApprovalID, SendMessage, ctx.Err, errors.New.
func (g *Gateway) RequestApproval(ctx context.Context, chatID int64, toolName, prompt string, timeout time.Duration) (bool, error) {
	approvalID := newApprovalID()
	ch := make(chan bool, 1)

	g.mu.Lock()
	g.pendingApproval[approvalID] = ch
	g.approvalChats[approvalID] = chatID
	g.mu.Unlock()

	defer func() {
		g.mu.Lock()
		delete(g.pendingApproval, approvalID)
		delete(g.approvalChats, approvalID)
		g.mu.Unlock()
	}()

	text := fmt.Sprintf("⚠️ **Action Approval Required**\n\nTool: `%s`\nRequest: %s", toolName, prompt)
	markup := &InlineKeyboardMarkup{
		InlineKeyboard: [][]InlineKeyboardButton{
			{
				{Text: "✅ Approve", CallbackData: "appr:" + approvalID},
				{Text: "❌ Deny", CallbackData: "deny:" + approvalID},
			},
		},
	}

	if _, err := g.client.SendMessage(ctx, chatID, text, markup); err != nil {
		return false, fmt.Errorf("failed to send approval prompt: %w", err)
	}

	select {
	case <-ctx.Done():
		return false, ctx.Err()
	case <-time.After(timeout):
		_, _ = g.client.SendMessage(ctx, chatID, "⏱️ Approval request timed out.", nil)
		return false, errors.New("approval request timed out")
	case approved := <-ch:
		return approved, nil
	}
}

// ChunkTelegramMessage splits long markdown strings into safe blocks <= maxChunkSize
// [ChunkTelegramMessage] Tác dụng: Xử lý nghiệp vụ chunk cổng kết nối Telegram Bot tin nhắn hội thoại | Tệp: internal/gateway/telegram/gateway.go.
func ChunkTelegramMessage(content string, maxChunkSize int) []string {
	if maxChunkSize <= 0 {
		maxChunkSize = 4000
	}
	runes := []rune(content)
	if len(runes) <= maxChunkSize {
		return []string{content}
	}

	var chunks []string
	remaining := runes
	inCodeBlock := false
	codeBlockLang := ""

	for len(remaining) > maxChunkSize {
		limit := maxChunkSize
		if limit > len(remaining) {
			limit = len(remaining)
		}
		segment := remaining[:limit]

		splitIdx := -1
		strSegment := string(segment)
		if idx := strings.LastIndex(strSegment, "\n\n"); idx >= maxChunkSize/2 {
			splitIdx = len([]rune(strSegment[:idx]))
		} else if idx := strings.LastIndex(strSegment, "\n"); idx >= maxChunkSize/2 {
			splitIdx = len([]rune(strSegment[:idx]))
		} else if idx := strings.LastIndex(strSegment, " "); idx >= maxChunkSize/3 {
			splitIdx = len([]rune(strSegment[:idx]))
		} else {
			splitIdx = limit
		}

		chunkRunes := segment[:splitIdx]
		chunkStr := strings.TrimSpace(string(chunkRunes))

		fences := strings.Count(chunkStr, "```")
		if inCodeBlock {
			chunkStr = "```" + codeBlockLang + "\n" + chunkStr
			fences++
		}
		if fences%2 != 0 {
			if lastIdx := strings.LastIndex(chunkStr, "```"); lastIdx != -1 {
				lineEnd := strings.Index(chunkStr[lastIdx+3:], "\n")
				if lineEnd != -1 {
					codeBlockLang = strings.TrimSpace(chunkStr[lastIdx+3 : lastIdx+3+lineEnd])
				}
			}
			chunkStr += "\n```"
			inCodeBlock = true
		} else {
			inCodeBlock = false
			codeBlockLang = ""
		}

		if chunkStr != "" {
			chunks = append(chunks, chunkStr)
		}
		remaining = []rune(strings.TrimSpace(string(remaining[splitIdx:])))
	}

	if len(remaining) > 0 {
		finalStr := string(remaining)
		if inCodeBlock {
			finalStr = "```" + codeBlockLang + "\n" + finalStr
		}
		if strings.TrimSpace(finalStr) != "" {
			chunks = append(chunks, finalStr)
		}
	}
	return chunks
}

// --- HERMES UPDATE ADMISSION & PER-CHAT FIFO PROCESSOR ---

// [tgReceiptStore] Cấu trúc dữ liệu (struct) biểu diễn tg receipt store (internal/gateway/telegram/gateway.go).
type tgReceiptStore struct {
	UpdateIDs map[string]float64 `json:"update_ids"`
}

// [Gateway.initReceipts] Tác dụng: Xử lý nghiệp vụ init receipts | Gọi tới: os.TempDir, os.MkdirAll, sha256.Sum256, g.loadReceipts.
func (g *Gateway) initReceipts() {
	g.seenUpdates = make(map[int64]time.Time)
	receiptDir := os.TempDir()
	if g.cfg.WorkspaceRoot != "" {
		receiptDir = filepath.Join(g.cfg.WorkspaceRoot, ".ttgide")
		_ = os.MkdirAll(receiptDir, 0755)
	}
	hash := sha256.Sum256([]byte(g.cfg.BotToken))
	g.receiptFilePath = filepath.Join(receiptDir, fmt.Sprintf("telegram_receipts_%x.json", hash[:8]))
	g.loadReceipts()
}

// [Gateway.loadReceipts] Tác dụng: Nạp dữ liệu receipts | Gọi tới: os.ReadFile, json.Unmarshal, t.After.
func (g *Gateway) loadReceipts() {
	g.seenUpdatesMu.Lock()
	defer g.seenUpdatesMu.Unlock()

	data, err := os.ReadFile(g.receiptFilePath)
	if err != nil {
		return
	}
	var store tgReceiptStore
	if err := json.Unmarshal(data, &store); err != nil {
		return
	}
	cutoff := time.Now().Add(-24 * time.Hour)
	for idStr, tsFloat := range store.UpdateIDs {
		id, err := strconv.ParseInt(idStr, 10, 64)
		if err != nil {
			continue
		}
		t := time.Unix(int64(tsFloat), 0)
		if t.After(cutoff) {
			g.seenUpdates[id] = t
		}
	}
}

// [Gateway.flushReceipts] Tác dụng: Xử lý nghiệp vụ flush receipts | Gọi tới: t.After, t.Unix, json.Marshal, os.WriteFile.
func (g *Gateway) flushReceipts() {
	g.seenUpdatesMu.Lock()
	store := tgReceiptStore{
		UpdateIDs: make(map[string]float64),
	}
	cutoff := time.Now().Add(-24 * time.Hour)
	for id, t := range g.seenUpdates {
		if t.After(cutoff) {
			store.UpdateIDs[strconv.FormatInt(id, 10)] = float64(t.Unix())
		}
	}
	path := g.receiptFilePath
	g.seenUpdatesMu.Unlock()

	data, err := json.Marshal(store)
	if err != nil || path == "" {
		return
	}
	_ = os.WriteFile(path, data, 0644)
}

// [Gateway.isUpdateAdmitted] Tác dụng: Kiểm tra điều kiện update admitted | Gọi tới: ts.After, t.Before.
func (g *Gateway) isUpdateAdmitted(updateID int64) bool {
	g.seenUpdatesMu.Lock()
	defer g.seenUpdatesMu.Unlock()

	cutoff := time.Now().Add(-24 * time.Hour)
	if ts, exists := g.seenUpdates[updateID]; exists {
		if ts.After(cutoff) {
			return true // Đã xử lý (trùng lặp) -> Bỏ qua
		}
	}
	g.seenUpdates[updateID] = time.Now()
	if len(g.seenUpdates) > 4096 {
		for id, t := range g.seenUpdates {
			if t.Before(cutoff) {
				delete(g.seenUpdates, id)
			}
		}
	}
	return false
}

// markQueued records when a message entered the FIFO for trace timing.
// [Gateway.markQueued] Tác dụng: Xử lý nghiệp vụ mark queued | Gọi tới: t.Before.
func (g *Gateway) markQueued(chatID, messageID int64) {
	g.queuedAtMu.Lock()
	if g.queuedAt == nil {
		g.queuedAt = make(map[string]time.Time)
	}
	g.queuedAt[fmt.Sprintf("%d:%d", chatID, messageID)] = time.Now()
	if len(g.queuedAt) > 4096 {
		cutoff := time.Now().Add(-30 * time.Minute)
		for k, t := range g.queuedAt {
			if t.Before(cutoff) {
				delete(g.queuedAt, k)
			}
		}
	}
	g.queuedAtMu.Unlock()
}

// takeQueuedAt returns and clears the enqueue timestamp for one message.
// [Gateway.takeQueuedAt] Tác dụng: Xử lý nghiệp vụ take queued at | Tệp: internal/gateway/telegram/gateway.go.
func (g *Gateway) takeQueuedAt(chatID, messageID int64) time.Time {
	key := fmt.Sprintf("%d:%d", chatID, messageID)
	g.queuedAtMu.Lock()
	defer g.queuedAtMu.Unlock()
	if t, ok := g.queuedAt[key]; ok {
		delete(g.queuedAt, key)
		return t
	}
	return time.Time{}
}

// enqueueMessage đưa tin nhắn vào hàng đợi FIFO riêng của từng chat (Hermes PerChatUpdateProcessor)
// [Gateway.enqueueMessage] Tác dụng: Xử lý nghiệp vụ enqueue tin nhắn hội thoại | Gọi tới: ctx.Err, g.isAllowed, errors.New, g.answerPendingQuestion, g.handleMessage, cancel, g.takeQueuedAt, g.sendCommandText, g.currentSession, g.rememberReplySession, g.markQueued, g.chatWorker, SendMessage.
func (g *Gateway) enqueueMessage(ctx context.Context, msg *Message) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !msg.Local && !g.isAllowed(msg.From) {
		return errors.New("telegram user is not allowed")
	}
	chatID := msg.Chat.ID
	text := strings.TrimSpace(msg.Text)
	if text == "" {
		text = strings.TrimSpace(msg.Caption)
	}

	// Lệnh /stop ưu tiên cao: hủy ngay tác vụ đang chạy dở mà không chờ hàng đợi
	command := strings.Fields(text)
	cmd := ""
	if len(command) > 0 {
		cmd = strings.ToLower(strings.SplitN(command[0], "@", 2)[0])
	}
	if text != "" && !strings.HasPrefix(cmd, "/") && g.answerPendingQuestion(ctx, chatID, text) {
		return nil
	}
	if cmd == "/status" || cmd == "/model" || cmd == "/help" || cmd == "/tools" || cmd == "/skills" || cmd == "/mcp" || cmd == "/plugins" {
		go g.handleMessage(ctx, msg)
		return nil
	}
	if cmd == "/stop" {
		g.mu.Lock()
		g.chatGeneration[chatID]++
		if cancel, ok := g.activeChatCancel[chatID]; ok && cancel != nil {
			cancel()
			delete(g.activeChatCancel, chatID)
		}
		g.mu.Unlock()
		g.chatQueuesMu.Lock()
		if ch, exists := g.chatQueues[chatID]; exists {
			for len(ch) > 0 {
				select {
				case queued := <-ch:
					g.takeQueuedAt(chatID, queued.MessageID)
				default:
				}
			}
		}
		g.chatQueuesMu.Unlock()
		g.sendCommandText(ctx, chatID, "Đã yêu cầu dừng tác vụ và bỏ hàng đợi. Phiên và thư mục làm việc được giữ nguyên; thao tác đã thực hiện trước đó không tự hoàn tác.")
		if g.currentSession != nil {
			if id := g.currentSession(chatID); id != "" {
				g.rememberReplySession(chatID, msg.MessageID, id)
			}
		}
		return nil
	}

	g.mu.Lock()
	msg.generation = g.chatGeneration[chatID]
	g.mu.Unlock()
	g.markQueued(chatID, msg.MessageID)

	g.chatQueuesMu.Lock()
	ch, exists := g.chatQueues[chatID]
	if !exists {
		ch = make(chan *Message, 64)
		g.chatQueues[chatID] = ch
		go g.chatWorker(ctx, chatID, ch)
	}
	g.chatQueuesMu.Unlock()

	select {
	case ch <- msg:
		return nil
	default:
		g.takeQueuedAt(chatID, msg.MessageID)
		_, _ = g.client.SendMessage(ctx, chatID, "⏳ Hàng đợi tin nhắn đang đầy, vui lòng đợi tác vụ trước hoàn thành.", nil)
		return errors.New("hàng đợi Telegram đang đầy")
	}
}

// [Gateway.chatWorker] Tác dụng: Xử lý nghiệp vụ chat worker | Gọi tới: g.takeQueuedAt, g.coalesceSplitTelegramMessages, g.handleMessage.
func (g *Gateway) chatWorker(ctx context.Context, chatID int64, ch chan *Message) {
	defer func() {
		g.chatQueuesMu.Lock()
		if g.chatQueues[chatID] == ch {
			delete(g.chatQueues, chatID)
		}
		g.chatQueuesMu.Unlock()
		for len(ch) > 0 {
			msg := <-ch
			g.takeQueuedAt(chatID, msg.MessageID)
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return
		case msg, ok := <-ch:
			if !ok {
				return
			}
			msg = g.coalesceSplitTelegramMessages(ctx, chatID, msg, ch)
			g.handleMessage(ctx, msg)
		}
	}
}

// [Gateway.coalesceSplitTelegramMessages] Tác dụng: Xử lý nghiệp vụ coalesce split cổng kết nối Telegram Bot danh sách tin nhắn | Gọi tới: timer.Stop, g.handleMessage, g.takeQueuedAt.
func (g *Gateway) coalesceSplitTelegramMessages(ctx context.Context, chatID int64, first *Message, ch chan *Message) *Message {
	if first == nil || strings.HasPrefix(strings.TrimSpace(first.Text), "/") {
		return first
	}
	if len([]rune(first.Text)) < 3500 && len(ch) == 0 {
		return first
	}
	combined := *first
	for {
		if len(ch) == 0 && len([]rune(combined.Text)) >= 3500 {
			timer := time.NewTimer(1200 * time.Millisecond)
			select {
			case <-ctx.Done():
				timer.Stop()
				return &combined
			case next, ok := <-ch:
				timer.Stop()
				if !ok || next == nil {
					return &combined
				}
				if strings.HasPrefix(strings.TrimSpace(next.Text), "/") || next.Text == "" {
					g.handleMessage(ctx, &combined)
					return next
				}
				g.takeQueuedAt(chatID, next.MessageID)
				combined.Text = strings.TrimSpace(combined.Text) + "\n" + strings.TrimSpace(next.Text)
				combined.MessageID = next.MessageID
				continue
			case <-timer.C:
				return &combined
			}
		}
		select {
		case next := <-ch:
			if next == nil {
				return &combined
			}
			if strings.HasPrefix(strings.TrimSpace(next.Text), "/") || next.Text == "" {
				g.handleMessage(ctx, &combined)
				return next
			}
			g.takeQueuedAt(chatID, next.MessageID)
			combined.Text = strings.TrimSpace(combined.Text) + "\n" + strings.TrimSpace(next.Text)
			combined.MessageID = next.MessageID
		default:
			return &combined
		}
	}
}

// [newApprovalID] Tác dụng: Khởi tạo đối tượng mới cho yêu cầu phê duyệt quyền id | Gọi tới: rand.Read, UnixNano, hex.EncodeToString.
func newApprovalID() string {
	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano()%1000000)
	}
	return hex.EncodeToString(b)
}
