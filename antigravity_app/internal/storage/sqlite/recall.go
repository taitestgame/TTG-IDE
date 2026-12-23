// ============================================================================
// TỆP: internal/storage/sqlite/recall.go
// MỤC ĐÍCH: Truy hồi bằng chứng cũ trong cùng phiên (FTS với từ được trích dẫn), không lấy chat khác hay cửa sổ gần đây.
// LIÊN KẾT: *DB.RecallSession được agent/context gọi; dùng bảng messages và FTS trong schema.go.
// ============================================================================

package sqlite

import (
	"context"
	"strings"
	"unicode"
)

// [RecallSource] Cấu trúc dữ liệu (struct) biểu diễn recall source (internal/storage/sqlite/recall.go).
type RecallSource struct {
	SessionID string `json:"-"`
	MessageID string `json:"messageId"`
	Sender    string `json:"sender"`
	Content   string `json:"content"`
	Timestamp string `json:"timestamp"`
}

// RecallSession retrieves older evidence, never other chats or the recent window
// already supplied as normal history. FTS input is built from quoted words only.
// [DB.RecallSession] Tác dụng: Xử lý nghiệp vụ recall phiên hội thoại (Session) | Gọi tới: unicode.IsLetter, unicode.IsNumber, QueryContext, rows.Close, rows.Next, rows.Scan, rows.Err.
func (d *DB) RecallSession(ctx context.Context, workspace, sessionID, query string) ([]RecallSource, error) {
	return d.recallConversation(ctx, workspace, sessionID, query, false)
}

// RecallAssistantHistory searches only user messages from other local Assistant chats.
func (d *DB) RecallAssistantHistory(ctx context.Context, workspace, sessionID, query string) ([]RecallSource, error) {
	return d.recallConversation(ctx, workspace, sessionID, query, true)
}

func (d *DB) recallConversation(ctx context.Context, workspace, sessionID, query string, priorAssistantChats bool) ([]RecallSource, error) {
	stop := map[string]bool{}
	for _, word := range strings.Fields("tôi bạn anh em cho giúp với của là và thì mà này đó các những một được không có lại làm hãy về đã đang the a an is are to of in and please hi hello chào xin ơi") {
		stop[word] = true
	}
	seen := map[string]bool{}
	var terms []string
	for _, word := range strings.FieldsFunc(strings.ToLower(query), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) }) {
		if stop[word] || seen[word] || len([]rune(word)) < 2 {
			continue
		}
		seen[word] = true
		terms = append(terms, `"`+word+`"`)
		if len(terms) == 12 {
			break
		}
	}
	if len(terms) == 0 || sessionID == "" || workspace == "" {
		return nil, nil
	}
	filter := `m.session_id=? AND lower(m.sender) IN ('user','assistant','agent')
	 AND m.rowid NOT IN (SELECT rowid FROM messages WHERE session_id=? ORDER BY rowid DESC LIMIT 12)`
	args := []any{"content : (" + strings.Join(terms, " OR ") + ")", workspace, sessionID, sessionID}
	if priorAssistantChats {
		filter = `m.session_id<>? AND s.id GLOB 'asst_*' AND s.parent_session_id='' AND lower(m.sender)='user'`
		args = args[:3]
	}
	rows, err := d.conn.QueryContext(ctx, `SELECT m.session_id,m.id,m.sender,snippet(messages_fts,2,'','',' … ',64),m.timestamp
	 FROM messages_fts JOIN messages m ON m.rowid=messages_fts.rowid JOIN sessions s ON s.id=m.session_id
	 WHERE messages_fts MATCH ? AND s.workspace_path=? AND `+filter+` ORDER BY rank,m.rowid DESC LIMIT 4`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var sources []RecallSource
	seenContent := map[string]bool{}
	totalRunes := 0
	const maxTotalRecallRunes = 3200
	for rows.Next() {
		var source RecallSource
		if err := rows.Scan(&source.SessionID, &source.MessageID, &source.Sender, &source.Content, &source.Timestamp); err != nil {
			return nil, err
		}
		trimmed := strings.TrimSpace(source.Content)
		if trimmed == "" {
			continue
		}
		norm := strings.ToLower(strings.Join(strings.Fields(trimmed), " "))
		if seenContent[norm] {
			continue
		}
		seenContent[norm] = true
		runes := []rune(trimmed)
		if len(runes) > 1000 {
			trimmed = string(runes[:1000]) + "…"
			runes = []rune(trimmed)
		}
		if totalRunes+len(runes) > maxTotalRecallRunes && len(sources) > 0 {
			break
		}
		source.Content = trimmed
		totalRunes += len(runes)
		sources = append(sources, source)
	}
	return sources, rows.Err()
}
