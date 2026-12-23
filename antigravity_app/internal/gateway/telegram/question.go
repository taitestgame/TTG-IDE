// ============================================================================
// TỆP: internal/gateway/telegram/question.go
// MỤC ĐÍCH: Cho agent hỏi người dùng qua Telegram (kèm lựa chọn) và nhận câu trả lời đang chờ.
// LIÊN KẾT: Gateway.AskQuestion do tool hỏi đáp gọi; answerPendingQuestion được vòng xử lý tin nhắn của Gateway gọi.
// ============================================================================

package telegram

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// [pendingQuestion] Cấu trúc dữ liệu (struct) biểu diễn pending question (internal/gateway/telegram/question.go).
type pendingQuestion struct {
	answers     chan string
	options     []string
	allowCustom bool
}

// [Gateway.AskQuestion] Tác dụng: Xử lý nghiệp vụ ask question | Gọi tới: context.WithTimeout, cancel, message.WriteString, SendMessage, message.String, ctx.Err.
func (g *Gateway) AskQuestion(ctx context.Context, chatID int64, question string, options []string, allowCustom bool) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	pending := &pendingQuestion{answers: make(chan string, 1), options: append([]string(nil), options...), allowCustom: allowCustom}
	g.mu.Lock()
	if g.pendingQuestions[chatID] != nil {
		g.mu.Unlock()
		return "", fmt.Errorf("đã có câu hỏi đang chờ trả lời")
	}
	g.pendingQuestions[chatID] = pending
	g.mu.Unlock()
	defer func() {
		g.mu.Lock()
		// Another question can start as soon as the first answer is delivered.
		if g.pendingQuestions[chatID] == pending {
			delete(g.pendingQuestions, chatID)
		}
		g.mu.Unlock()
	}()
	var message strings.Builder
	message.WriteString("❓ " + question)
	for i, option := range options {
		fmt.Fprintf(&message, "\n%d. %s", i+1, option)
	}
	message.WriteString("\n\nGửi số lựa chọn hoặc câu trả lời tại đây. /stop để hủy.")
	if _, err := g.client.SendMessage(ctx, chatID, message.String(), nil); err != nil {
		return "", err
	}
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case answer := <-pending.answers:
		if err := ctx.Err(); err != nil {
			return "", err
		}
		return answer, nil
	}
}

// [Gateway.answerPendingQuestion] Tác dụng: Xử lý nghiệp vụ answer pending question | Gọi tới: SendMessage.
func (g *Gateway) answerPendingQuestion(ctx context.Context, chatID int64, answer string) bool {
	g.mu.Lock()
	pending := g.pendingQuestions[chatID]
	if pending == nil {
		g.mu.Unlock()
		return false
	}
	answer = strings.TrimSpace(answer)
	valid := pending.allowCustom || len(pending.options) == 0
	if index, err := strconv.Atoi(answer); err == nil && index > 0 && index <= len(pending.options) {
		answer, valid = pending.options[index-1], true
	} else {
		for _, option := range pending.options {
			if strings.EqualFold(option, answer) {
				answer, valid = option, true
				break
			}
		}
	}
	if valid {
		select {
		case pending.answers <- answer:
			delete(g.pendingQuestions, chatID)
		default:
		}
	}
	g.mu.Unlock()
	if !valid {
		_, _ = g.client.SendMessage(ctx, chatID, "Vui lòng gửi số hoặc nội dung của một lựa chọn trong câu hỏi.", nil)
	}
	return true
}
