// ============================================================================
// TỆP: internal/gateway/telegram/types.go
// MỤC ĐÍCH: Định nghĩa kiểu dữ liệu và cấu hình của Telegram Bot API (GatewayConfig, Message, Update, InlineKeyboardMarkup...).
// LIÊN KẾT: Được Client, Gateway và app.go dùng; DefaultGatewayConfig cung cấp cấu hình mặc định.
// ============================================================================

package telegram

import (
	"time"
)

// =============================================================================
// TELEGRAM MESSAGING GATEWAY TYPES & PROTOCOL (HERMES PARITY)
// Aligned with _research_hermes/plugins/platforms/telegram/
// =============================================================================

// GatewayConfig holds configuration for the Telegram messaging gateway
// [GatewayConfig] Cấu trúc dữ liệu (struct) biểu diễn gateway cấu hình hệ thống (internal/gateway/telegram/types.go).
type GatewayConfig struct {
	BotToken              string   `json:"bot_token"`
	AllowedUsers          []string `json:"allowed_users"` // numeric user IDs or @usernames
	AdminUsers            []string `json:"admin_users"`
	DropPendingOnColdBoot bool     `json:"drop_pending_on_cold_boot"`
	StatusIndicator       bool     `json:"status_indicator"`
	StatusOnline          string   `json:"status_online"`  // default: "🟢 Online"
	StatusOffline         string   `json:"status_offline"` // default: "🔴 Offline"
	ProxyURL              string   `json:"proxy_url,omitempty"`
	WorkspaceRoot         string   `json:"workspace_root,omitempty"`
	PollingTimeoutSeconds int      `json:"polling_timeout_seconds"` // default 30
}

// DefaultGatewayConfig returns sane production defaults
// [DefaultGatewayConfig] Tác dụng: Xử lý nghiệp vụ default gateway cấu hình hệ thống | Tệp: internal/gateway/telegram/types.go.
func DefaultGatewayConfig() GatewayConfig {
	return GatewayConfig{
		DropPendingOnColdBoot: true,
		StatusIndicator:       true,
		StatusOnline:          "🟢 Online",
		StatusOffline:         "🔴 Offline",
		PollingTimeoutSeconds: 30,
	}
}

// GatewayStatus represents the live operational status of the gateway
// [GatewayStatus] Cấu trúc dữ liệu (struct) biểu diễn gateway status (internal/gateway/telegram/types.go).
type GatewayStatus struct {
	Running          bool      `json:"running"`
	BotUsername      string    `json:"bot_username,omitempty"`
	BotID            int64     `json:"bot_id,omitempty"`
	ConnectedAt      time.Time `json:"connected_at,omitempty"`
	LastUpdateID     int64     `json:"last_update_id"`
	MessagesReceived int64     `json:"messages_received"`
	MessagesSent     int64     `json:"messages_sent"`
	LastError        string    `json:"last_error,omitempty"`
}

// ---- Telegram Bot API Models -----------------------------------------------

// User represents a Telegram user or bot
// [User] Cấu trúc dữ liệu (struct) biểu diễn user (internal/gateway/telegram/types.go).
type User struct {
	ID        int64  `json:"id"`
	IsBot     bool   `json:"is_bot"`
	FirstName string `json:"first_name"`
	LastName  string `json:"last_name,omitempty"`
	Username  string `json:"username,omitempty"`
}

// Chat represents a Telegram chat
// [Chat] Cấu trúc dữ liệu (struct) biểu diễn chat (internal/gateway/telegram/types.go).
type Chat struct {
	ID       int64  `json:"id"`
	Type     string `json:"type"` // "private", "group", "supergroup", "channel"
	Title    string `json:"title,omitempty"`
	Username string `json:"username,omitempty"`
}

// PhotoSize represents one size of a photo
// [PhotoSize] Cấu trúc dữ liệu (struct) biểu diễn photo size (internal/gateway/telegram/types.go).
type PhotoSize struct {
	FileID       string `json:"file_id"`
	FileUniqueID string `json:"file_unique_id"`
	Width        int    `json:"width"`
	Height       int    `json:"height"`
	FileSize     int    `json:"file_size,omitempty"`
}

// Document represents a general file attachment
// [Document] Cấu trúc dữ liệu (struct) biểu diễn document (internal/gateway/telegram/types.go).
type Document struct {
	FileID   string `json:"file_id"`
	FileName string `json:"file_name,omitempty"`
	MimeType string `json:"mime_type,omitempty"`
	FileSize int    `json:"file_size,omitempty"`
}

// Voice represents a voice recording
// [Voice] Cấu trúc dữ liệu (struct) biểu diễn voice (internal/gateway/telegram/types.go).
type Voice struct {
	FileID   string `json:"file_id"`
	Duration int    `json:"duration"`
	MimeType string `json:"mime_type,omitempty"`
	FileSize int    `json:"file_size,omitempty"`
}

// Message represents an inbound or outbound Telegram message
// [Message] Cấu trúc dữ liệu (struct) biểu diễn tin nhắn hội thoại (internal/gateway/telegram/types.go).
type Message struct {
	MessageID      int64       `json:"message_id"`
	From           *User       `json:"from,omitempty"`
	Chat           Chat        `json:"chat"`
	Date           int64       `json:"date"`
	Text           string      `json:"text,omitempty"`
	Caption        string      `json:"caption,omitempty"`
	Photo          []PhotoSize `json:"photo,omitempty"`
	Document       *Document   `json:"document,omitempty"`
	Voice          *Voice      `json:"voice,omitempty"`
	ReplyToMessage *Message    `json:"reply_to_message,omitempty"`
	Local          bool        `json:"-"`
	generation     uint64
}

// CallbackQuery represents an incoming callback query from an inline keyboard button
// [CallbackQuery] Cấu trúc dữ liệu (struct) biểu diễn callback query (internal/gateway/telegram/types.go).
type CallbackQuery struct {
	ID      string   `json:"id"`
	From    User     `json:"from"`
	Message *Message `json:"message,omitempty"`
	Data    string   `json:"data"`
}

// Update represents an incoming update from getUpdates
// [Update] Cấu trúc dữ liệu (struct) biểu diễn update (internal/gateway/telegram/types.go).
type Update struct {
	UpdateID      int64          `json:"update_id"`
	Message       *Message       `json:"message,omitempty"`
	CallbackQuery *CallbackQuery `json:"callback_query,omitempty"`
}

// InlineKeyboardButton represents a button in an inline keyboard
// [InlineKeyboardButton] Cấu trúc dữ liệu (struct) biểu diễn inline keyboard button (internal/gateway/telegram/types.go).
type InlineKeyboardButton struct {
	Text         string `json:"text"`
	CallbackData string `json:"callback_data"`
}

// InlineKeyboardMarkup represents an inline keyboard markup
// [InlineKeyboardMarkup] Cấu trúc dữ liệu (struct) biểu diễn inline keyboard markup (internal/gateway/telegram/types.go).
type InlineKeyboardMarkup struct {
	InlineKeyboard [][]InlineKeyboardButton `json:"inline_keyboard"`
}

// ResponseParameters contains information about why a request was unsuccessful (Hermes Parity)
// [ResponseParameters] Cấu trúc dữ liệu (struct) biểu diễn response parameters (internal/gateway/telegram/types.go).
type ResponseParameters struct {
	MigrateToChatID int64 `json:"migrate_to_chat_id,omitempty"`
	RetryAfter      int   `json:"retry_after,omitempty"`
}

// TelegramAPIResponse wraps standard Telegram Bot API response envelope
// [TelegramAPIResponse] Cấu trúc dữ liệu (struct) biểu diễn cổng kết nối Telegram Bot api response (internal/gateway/telegram/types.go).
type TelegramAPIResponse struct {
	OK          bool                `json:"ok"`
	Result      any                 `json:"result,omitempty"`
	Description string              `json:"description,omitempty"`
	ErrorCode   int                 `json:"error_code,omitempty"`
	Parameters  *ResponseParameters `json:"parameters,omitempty"`
}
