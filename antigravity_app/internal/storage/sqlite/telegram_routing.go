// ============================================================================
// TỆP: internal/storage/sqlite/telegram_routing.go
// MỤC ĐÍCH: Lưu và tra cứu phiên được gán cho tin nhắn trả lời Telegram (chat, message) trong SQLite.
// LIÊN KẾT: *DB.SaveTelegramReplySession/TelegramReplySession được app.go nối với Gateway.SetReplySessionStore.
// ============================================================================

package sqlite

// [DB.SaveTelegramReplySession] Tác dụng: Lưu trữ dữ liệu cổng kết nối Telegram Bot reply phiên hội thoại (Session) | Gọi tới: Exec.
func (d *DB) SaveTelegramReplySession(chatID, messageID int64, sessionID string) error {
	_, err := d.conn.Exec(`INSERT INTO telegram_reply_sessions(chat_id,message_id,session_id) VALUES(?,?,?) ON CONFLICT(chat_id,message_id) DO UPDATE SET session_id=excluded.session_id`, chatID, messageID, sessionID)
	return err
}

// [DB.TelegramReplySession] Tác dụng: Xử lý nghiệp vụ cổng kết nối Telegram Bot reply phiên hội thoại (Session) | Gọi tới: Scan, QueryRow.
func (d *DB) TelegramReplySession(chatID, messageID int64) (string, error) {
	var id string
	err := d.conn.QueryRow(`SELECT r.session_id FROM telegram_reply_sessions r JOIN sessions s ON s.id=r.session_id WHERE chat_id=? AND message_id=?`, chatID, messageID).Scan(&id)
	return id, err
}
