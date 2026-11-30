// ============================================================================
// TỆP: internal/gateway/telegram/client.go
// MỤC ĐÍCH: Client HTTP nhẹ cho Telegram Bot API: getMe, getUpdates, gửi tin/ảnh/tệp, tải tệp, đăng ký lệnh bot.
// LIÊN KẾT: Gateway (gateway.go) và app.go dùng Client; gọi doJSON, sendMultipartFile và các kiểu trong types.go.
// ============================================================================

package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Client is a lightweight HTTP client for the Telegram Bot API
// [Client] Cấu trúc dữ liệu (struct) biểu diễn client (internal/gateway/telegram/client.go).
type Client struct {
	baseURL    string
	botToken   string
	httpClient *http.Client
}

// NewClient creates a new Telegram Bot API client
// [NewClient] Tác dụng: Khởi tạo đối tượng mới cho client | Gọi tới: url.Parse, http.ProxyURL.
func NewClient(baseURL, botToken, proxyURL string) *Client {
	if strings.TrimSpace(baseURL) == "" {
		baseURL = "https://api.telegram.org"
	}
	baseURL = strings.TrimRight(baseURL, "/")

	transport := &http.Transport{
		MaxIdleConns:        50,
		MaxIdleConnsPerHost: 10,
		IdleConnTimeout:     90 * time.Second,
	}

	if proxyURL != "" {
		if u, err := url.Parse(proxyURL); err == nil {
			transport.Proxy = http.ProxyURL(u)
		}
	}

	return &Client{
		baseURL:  baseURL,
		botToken: strings.TrimSpace(botToken),
		httpClient: &http.Client{
			Transport: transport,
			Timeout:   45 * time.Second,
		},
	}
}

// [Client.apiURL] Tác dụng: Xử lý nghiệp vụ api url | Tệp: internal/gateway/telegram/client.go.
func (c *Client) apiURL(method string) string {
	return fmt.Sprintf("%s/bot%s/%s", c.baseURL, c.botToken, method)
}

// [Client.fileDownloadURL] Tác dụng: Xử lý nghiệp vụ tệp tin download url | Tệp: internal/gateway/telegram/client.go.
func (c *Client) fileDownloadURL(filePath string) string {
	return fmt.Sprintf("%s/file/bot%s/%s", c.baseURL, c.botToken, filePath)
}

// [Client.doJSON] Tác dụng: Xử lý nghiệp vụ do json | Gọi tới: c.apiURL, json.Marshal, http.NewRequestWithContext, Set, Do, ctx.Err, io.ReadAll, Close, json.Unmarshal, errors.New.
func (c *Client) doJSON(ctx context.Context, method string, payload any, result any) error {
	url := c.apiURL(method)
	var bodyBytes []byte
	if payload != nil {
		var err error
		bodyBytes, err = json.Marshal(payload)
		if err != nil {
			return fmt.Errorf("marshal request: %w", err)
		}
	}

	const maxRetries = 3
	for attempt := 0; attempt <= maxRetries; attempt++ {
		var body io.Reader
		if bodyBytes != nil {
			body = bytes.NewReader(bodyBytes)
		}

		req, err := http.NewRequestWithContext(ctx, "POST", url, body)
		if err != nil {
			return err
		}
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}

		resp, err := c.httpClient.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if attempt < maxRetries {
				backoff := time.Duration(1<<attempt) * 500 * time.Millisecond
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(backoff):
					continue
				}
			}
			return err
		}

		respBytes, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			if attempt < maxRetries {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(500 * time.Millisecond):
					continue
				}
			}
			return fmt.Errorf("read response: %w", err)
		}

		var envelope struct {
			OK          bool            `json:"ok"`
			Result      json.RawMessage `json:"result,omitempty"`
			Description string          `json:"description,omitempty"`
			ErrorCode   int             `json:"error_code,omitempty"`
			Parameters  *struct {
				RetryAfter int `json:"retry_after,omitempty"`
			} `json:"parameters,omitempty"`
		}

		if err := json.Unmarshal(respBytes, &envelope); err != nil {
			if attempt < maxRetries && (resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests) {
				time.Sleep(time.Second)
				continue
			}
			return fmt.Errorf("unmarshal telegram response: %w (HTTP %d: %s)", err, resp.StatusCode, string(respBytes))
		}

		// Handle HTTP 429 / Telegram Flood Control with RetryAfter (Hermes Parity)
		if !envelope.OK && (envelope.ErrorCode == 429 || resp.StatusCode == http.StatusTooManyRequests) {
			if attempt < maxRetries {
				retryAfter := 2
				if envelope.Parameters != nil && envelope.Parameters.RetryAfter > 0 {
					retryAfter = envelope.Parameters.RetryAfter
				}
				if retryAfter > 30 {
					retryAfter = 30
				}
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(time.Duration(retryAfter) * time.Second):
					continue
				}
			}
		}

		if !envelope.OK {
			return fmt.Errorf("telegram API error (%d): %s", envelope.ErrorCode, envelope.Description)
		}

		if result != nil && len(envelope.Result) > 0 {
			if err := json.Unmarshal(envelope.Result, result); err != nil {
				return fmt.Errorf("unmarshal result: %w", err)
			}
		}
		return nil
	}
	return errors.New("maximum retries exceeded for telegram API request")
}

// GetMe tests credentials and retrieves bot user information
// [Client.GetMe] Tác dụng: Lấy thông tin / trạng thái của me | Gọi tới: c.doJSON.
func (c *Client) GetMe(ctx context.Context) (*User, error) {
	var user User
	if err := c.doJSON(ctx, "getMe", nil, &user); err != nil {
		return nil, err
	}
	return &user, nil
}

// GetUpdates polls incoming events from Telegram
// [Client.GetUpdates] Tác dụng: Lấy thông tin / trạng thái của updates | Gọi tới: c.doJSON.
func (c *Client) GetUpdates(ctx context.Context, offset int64, limit int, timeout int, allowedUpdates []string) ([]Update, error) {
	if limit <= 0 {
		limit = 100
	}
	payload := map[string]any{
		"offset":          offset,
		"limit":           limit,
		"timeout":         timeout,
		"allowed_updates": allowedUpdates,
	}

	var updates []Update
	if err := c.doJSON(ctx, "getUpdates", payload, &updates); err != nil {
		return nil, err
	}
	return updates, nil
}

// SendMessage sends a text message to a chat, with optional inline keyboard
// [Client.SendMessage] Tác dụng: Gửi thông điệp / yêu cầu tin nhắn hội thoại | Gọi tới: c.doJSON.
func (c *Client) SendMessage(ctx context.Context, chatID int64, text string, replyMarkup *InlineKeyboardMarkup) (*Message, error) {
	payload := map[string]any{
		"chat_id": chatID,
		"text":    text,
	}
	if replyMarkup != nil {
		payload["reply_markup"] = replyMarkup
	}

	var msg Message
	if err := c.doJSON(ctx, "sendMessage", payload, &msg); err != nil {
		return nil, err
	}
	return &msg, nil
}

// SendChatAction informs the user that something is happening (e.g. "typing")
// [Client.SendChatAction] Tác dụng: Gửi thông điệp / yêu cầu chat action | Gọi tới: c.doJSON.
func (c *Client) SendChatAction(ctx context.Context, chatID int64, action string) error {
	payload := map[string]any{
		"chat_id": chatID,
		"action":  action,
	}
	return c.doJSON(ctx, "sendChatAction", payload, nil)
}

// AnswerCallbackQuery acknowledges a callback query from an inline keyboard
// [Client.AnswerCallbackQuery] Tác dụng: Xử lý nghiệp vụ answer callback query | Gọi tới: c.doJSON.
func (c *Client) AnswerCallbackQuery(ctx context.Context, queryID string, text string) error {
	payload := map[string]any{
		"callback_query_id": queryID,
		"text":              text,
	}
	return c.doJSON(ctx, "answerCallbackQuery", payload, nil)
}

// SetMyShortDescription sets the short description on the bot profile (used for status indicator)
// [Client.SetMyShortDescription] Tác dụng: Thiết lập cấu hình / giá trị cho my short description | Gọi tới: c.doJSON.
func (c *Client) SetMyShortDescription(ctx context.Context, shortDescription string) error {
	payload := map[string]any{
		"short_description": shortDescription,
	}
	return c.doJSON(ctx, "setMyShortDescription", payload, nil)
}

// BotCommand represents a single Telegram bot command entry shown in the "/" menu
// [BotCommand] Cấu trúc dữ liệu (struct) biểu diễn bot lệnh thực thi (internal/gateway/telegram/client.go).
type BotCommand struct {
	Command     string `json:"command"`
	Description string `json:"description"`
}

// SetMyCommands registers the bot command list shown in the Telegram "/" menu
// [Client.SetMyCommands] Tác dụng: Thiết lập cấu hình / giá trị cho my commands | Gọi tới: c.doJSON.
func (c *Client) SetMyCommands(ctx context.Context, commands []BotCommand) error {
	payload := map[string]any{
		"commands": commands,
	}
	return c.doJSON(ctx, "setMyCommands", payload, nil)
}

// DeleteMyCommandsForScope clears the command list registered for one scope.
// Used to drop stale scope entries left by older builds; the default scope is
// never deleted because it is the one every client falls back to.
// [Client.DeleteMyCommandsForScope] Tác dụng: Xóa dữ liệu my commands for scope | Gọi tới: c.doJSON.
func (c *Client) DeleteMyCommandsForScope(ctx context.Context, scope map[string]any) error {
	payload := map[string]any{}
	if scope != nil {
		payload["scope"] = scope
	}
	return c.doJSON(ctx, "deleteMyCommands", payload, nil)
}

// SetMyCommandsForScope registers the command list for one explicit scope
// ({"type":"default"}, {"type":"all_group_chats"}, {"type":"all_private_chats"}).
// [Client.SetMyCommandsForScope] Tác dụng: Thiết lập cấu hình / giá trị cho my commands for scope | Gọi tới: c.doJSON.
func (c *Client) SetMyCommandsForScope(ctx context.Context, commands []BotCommand, scope map[string]any) error {
	payload := map[string]any{
		"commands": commands,
		"scope":    scope,
	}
	return c.doJSON(ctx, "setMyCommands", payload, nil)
}

// GetFile retrieves file metadata including remote file path for download
// [Client.GetFile] Tác dụng: Lấy thông tin / trạng thái của tệp tin | Gọi tới: c.doJSON, errors.New.
func (c *Client) GetFile(ctx context.Context, fileID string) (string, error) {
	payload := map[string]any{
		"file_id": fileID,
	}
	var res struct {
		FilePath string `json:"file_path"`
	}
	if err := c.doJSON(ctx, "getFile", payload, &res); err != nil {
		return "", err
	}
	if res.FilePath == "" {
		return "", errors.New("empty file_path returned by telegram")
	}
	return res.FilePath, nil
}

// DownloadFile downloads a remote file from Telegram to the local destination path
// [Client.DownloadFile] Tác dụng: Xử lý nghiệp vụ download tệp tin | Gọi tới: c.fileDownloadURL, http.NewRequestWithContext, Do, Close, os.MkdirAll, os.Create, out.Close, io.Copy.
func (c *Client) DownloadFile(ctx context.Context, remoteFilePath, destLocalPath string) error {
	url := c.fileDownloadURL(remoteFilePath)
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return err
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download failed: HTTP %d", resp.StatusCode)
	}

	if err := os.MkdirAll(filepath.Dir(destLocalPath), 0755); err != nil {
		return fmt.Errorf("create destination directory: %w", err)
	}

	out, err := os.Create(destLocalPath)
	if err != nil {
		return fmt.Errorf("create file: %w", err)
	}
	defer out.Close()

	_, err = io.Copy(out, resp.Body)
	return err
}



// sendMultipartFile uploads a local file as multipart/form-data to Telegram Bot API
// [Client.sendMultipartFile] Tác dụng: Gửi thông điệp / yêu cầu multipart tệp tin | Gọi tới: os.Open, file.Close, multipart.NewWriter, w.WriteField, w.CreateFormFile, io.Copy, w.Close, http.NewRequestWithContext, Set, Do, Close, io.ReadAll, json.Unmarshal.
func (c *Client) sendMultipartFile(ctx context.Context, method, fieldName, filePath string, chatID int64, caption string) (*Message, error) {
	file, err := os.Open(filePath)
	if err != nil {
		return nil, fmt.Errorf("open file for telegram upload: %w", err)
	}
	defer file.Close()

	var b bytes.Buffer
	w := multipart.NewWriter(&b)

	if err := w.WriteField("chat_id", strconv.FormatInt(chatID, 10)); err != nil {
		return nil, err
	}
	if caption != "" {
		if err := w.WriteField("caption", caption); err != nil {
			return nil, err
		}
	}

	part, err := w.CreateFormFile(fieldName, filepath.Base(filePath))
	if err != nil {
		return nil, err
	}
	if _, err := io.Copy(part, file); err != nil {
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, "POST", c.apiURL(method), &b)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", w.FormDataContentType())

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}

	var envelope struct {
		OK          bool            `json:"ok"`
		Result      json.RawMessage `json:"result,omitempty"`
		Description string          `json:"description,omitempty"`
		ErrorCode   int             `json:"error_code,omitempty"`
	}
	if err := json.Unmarshal(respBytes, &envelope); err != nil {
		return nil, fmt.Errorf("unmarshal telegram response: %w", err)
	}
	if !envelope.OK {
		return nil, fmt.Errorf("telegram API error (%d): %s", envelope.ErrorCode, envelope.Description)
	}

	var msg Message
	if len(envelope.Result) > 0 {
		_ = json.Unmarshal(envelope.Result, &msg)
	}
	return &msg, nil
}

// SendPhoto uploads and sends a photo to a Telegram chat
// [Client.SendPhoto] Tác dụng: Gửi thông điệp / yêu cầu photo | Gọi tới: c.sendMultipartFile.
func (c *Client) SendPhoto(ctx context.Context, chatID int64, photoPath, caption string) (*Message, error) {
	return c.sendMultipartFile(ctx, "sendPhoto", "photo", photoPath, chatID, caption)
}

// SendDocument uploads and sends an arbitrary file to a Telegram chat
// [Client.SendDocument] Tác dụng: Gửi thông điệp / yêu cầu document | Gọi tới: c.sendMultipartFile.
func (c *Client) SendDocument(ctx context.Context, chatID int64, filePath, caption string) (*Message, error) {
	return c.sendMultipartFile(ctx, "sendDocument", "document", filePath, chatID, caption)
}

// DeleteMessage deletes a message in a Telegram chat
// [Client.DeleteMessage] Tác dụng: Xóa dữ liệu tin nhắn hội thoại | Gọi tới: c.doJSON.
func (c *Client) DeleteMessage(ctx context.Context, chatID int64, messageID int64) error {
	payload := map[string]any{
		"chat_id":    chatID,
		"message_id": messageID,
	}
	return c.doJSON(ctx, "deleteMessage", payload, nil)
}

// EditMessageText edits the text of an existing message in Telegram
// [Client.EditMessageText] Tác dụng: Xử lý nghiệp vụ edit tin nhắn hội thoại text | Gọi tới: c.doJSON.
func (c *Client) EditMessageText(ctx context.Context, chatID int64, messageID int64, text string) (*Message, error) {
	payload := map[string]any{
		"chat_id":    chatID,
		"message_id": messageID,
		"text":       text,
	}
	var msg Message
	if err := c.doJSON(ctx, "editMessageText", payload, &msg); err != nil {
		return nil, err
	}
	return &msg, nil
}
