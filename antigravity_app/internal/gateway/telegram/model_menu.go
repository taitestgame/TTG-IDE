// ============================================================================
// TỆP: internal/gateway/telegram/model_menu.go
// MỤC ĐÍCH: Menu inline chọn model AI qua Telegram (phân trang, callback) và các hàm gửi/ghi nhớ phản hồi lệnh.
// LIÊN KẾT: Gateway gọi showModelMenu, handleModelCallback; dùng Client và hook SetModelHandler.
// ============================================================================

package telegram

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// [modelMenu] Cấu trúc dữ liệu (struct) biểu diễn Model AI menu (internal/gateway/telegram/model_menu.go).
type modelMenu struct {
	token   string
	models  []string
	active  string
	created time.Time
}

// [modelTarget] Tác dụng: Xử lý nghiệp vụ Model AI target | Tệp: internal/gateway/telegram/model_menu.go.
func modelTarget(label string) string {
	if i := strings.LastIndex(label, " ("); i >= 0 && strings.HasSuffix(label, ")") {
		return label[i+2 : len(label)-1]
	}
	return label
}

// [Gateway.showModelMenu] Tác dụng: Xử lý nghiệp vụ show Model AI menu | Gọi tới: g.sendCommandText, g.modelListFunc, UnixNano, modelTarget, SendMessage, g.commandDeliveryError, g.rememberCommandReply.
func (g *Gateway) showModelMenu(ctx context.Context, chatID int64, page int, token string) {
	g.mu.Lock()
	if g.modelMenus == nil {
		g.modelMenus = make(map[int64]modelMenu)
	}
	menu := g.modelMenus[chatID]
	if token != "" && (menu.token != token || time.Since(menu.created) > 10*time.Minute) {
		g.mu.Unlock()
		g.sendCommandText(ctx, chatID, "Menu model đã hết hạn. Gõ /model để mở lại.")
		return
	}
	g.mu.Unlock()
	if token == "" {
		if g.modelListFunc == nil {
			g.sendCommandText(ctx, chatID, "Chưa liên kết danh sách model.")
			return
		}
		models, active := g.modelListFunc()
		menu = modelMenu{token: fmt.Sprintf("%x", time.Now().UnixNano()), models: append([]string(nil), models...), active: active, created: time.Now()}
		g.mu.Lock()
		g.modelMenus[chatID] = menu
		g.mu.Unlock()
	}
	if len(menu.models) == 0 {
		g.sendCommandText(ctx, chatID, "Chưa có model được cấu hình. Thêm model trong Cài đặt IDE.")
		return
	}
	const perPage = 6
	pages := (len(menu.models) + perPage - 1) / perPage
	if page < 0 || page >= pages {
		return
	}
	var text strings.Builder
	fmt.Fprintf(&text, "Model Telegram · Trang %d/%d\nHiện tại: %s\n\nChọn model bên dưới hoặc dùng /model <ID>.", page+1, pages, menu.active)
	keyboard := &InlineKeyboardMarkup{}
	for i := page * perPage; i < len(menu.models) && i < (page+1)*perPage; i++ {
		label := []rune(menu.models[i])
		if len(label) > 70 {
			label = label[:70]
		}
		prefix := ""
		if modelTarget(menu.models[i]) == menu.active {
			prefix = "✓ "
		}
		keyboard.InlineKeyboard = append(keyboard.InlineKeyboard, []InlineKeyboardButton{{Text: prefix + string(label), CallbackData: fmt.Sprintf("mdlset:%s:%d", menu.token, i)}})
	}
	var nav []InlineKeyboardButton
	if page > 0 {
		nav = append(nav, InlineKeyboardButton{Text: "← Trước", CallbackData: fmt.Sprintf("mdlpage:%s:%d", menu.token, page-1)})
	}
	if page+1 < pages {
		nav = append(nav, InlineKeyboardButton{Text: "Sau →", CallbackData: fmt.Sprintf("mdlpage:%s:%d", menu.token, page+1)})
	}
	if len(nav) > 0 {
		keyboard.InlineKeyboard = append(keyboard.InlineKeyboard, nav)
	}
	if sent, err := g.client.SendMessage(ctx, chatID, text.String(), keyboard); err != nil {
		g.commandDeliveryError(err)
	} else {
		g.rememberCommandReply(chatID, sent)
	}
}

// [Gateway.handleModelCallback] Tác dụng: Xử lý sự kiện / yêu cầu Model AI callback | Gọi tới: AnswerCallbackQuery, g.showModelMenu, g.setModelFunc, modelTarget, g.sendCommandText.
func (g *Gateway) handleModelCallback(ctx context.Context, cb *CallbackQuery) {
	if cb.Message == nil {
		return
	}
	parts := strings.Split(cb.Data, ":")
	if len(parts) != 3 {
		return
	}
	index, err := strconv.Atoi(parts[2])
	if err != nil {
		return
	}
	chatID := cb.Message.Chat.ID
	g.mu.RLock()
	menu := g.modelMenus[chatID]
	g.mu.RUnlock()
	if menu.token != parts[1] || time.Since(menu.created) > 10*time.Minute {
		_ = g.client.AnswerCallbackQuery(ctx, cb.ID, "Menu đã hết hạn hoặc không thuộc chat này")
		return
	}
	_ = g.client.AnswerCallbackQuery(ctx, cb.ID, "")
	if parts[0] == "mdlpage" {
		g.showModelMenu(ctx, chatID, index, menu.token)
		return
	}
	if index < 0 || index >= len(menu.models) || g.setModelFunc == nil {
		return
	}
	name, err := g.setModelFunc(modelTarget(menu.models[index]))
	if err != nil {
		g.sendCommandText(ctx, chatID, "Không đổi được model: "+err.Error())
		return
	}
	menu.active = modelTarget(menu.models[index])
	g.mu.Lock()
	g.modelMenus[chatID] = menu
	g.mu.Unlock()
	g.sendCommandText(ctx, chatID, "Model Telegram đã đổi: "+name+". Áp dụng từ lượt kế tiếp; phiên code IDE dùng model IDE.")
}

// [Gateway.commandDeliveryError] Tác dụng: Xử lý nghiệp vụ lệnh thực thi delivery lỗi phát sinh | Gọi tới: err.Error.
func (g *Gateway) commandDeliveryError(err error) {
	g.mu.Lock()
	g.status.LastError = "command delivery: " + err.Error()
	g.mu.Unlock()
}
// [Gateway.sendCommandText] Tác dụng: Gửi thông điệp / yêu cầu lệnh thực thi text | Gọi tới: ChunkTelegramMessage, SendMessage, g.commandDeliveryError, g.rememberCommandReply.
func (g *Gateway) sendCommandText(ctx context.Context, chatID int64, text string) {
	for _, chunk := range ChunkTelegramMessage(text, 3500) {
		if sent, err := g.client.SendMessage(ctx, chatID, chunk, nil); err != nil {
			g.commandDeliveryError(err)
			return
		} else {
			g.rememberCommandReply(chatID, sent)
		}
	}
}

// [Gateway.rememberCommandReply] Tác dụng: Xử lý nghiệp vụ remember lệnh thực thi reply | Gọi tới: g.currentSession, g.rememberReplySession.
func (g *Gateway) rememberCommandReply(chatID int64, sent *Message) {
	if sent != nil && g.currentSession != nil {
		if id := g.currentSession(chatID); id != "" {
			g.rememberReplySession(chatID, sent.MessageID, id)
		}
	}
}
