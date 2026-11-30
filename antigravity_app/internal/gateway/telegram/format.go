// ============================================================================
// TỆP: internal/gateway/telegram/format.go
// MỤC ĐÍCH: Chuyển Markdown sang entity Telegram (offset UTF-16) và chia nhỏ tin nhắn theo giới hạn độ dài.
// LIÊN KẾT: Gateway gọi Client.SendFormattedMessage; dùng markdownEntities, formattedChunks, sendEntities.
// ============================================================================

package telegram

import (
	"context"
	"sort"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// [textEntity] Cấu trúc dữ liệu (struct) biểu diễn text entity (internal/gateway/telegram/format.go).
type textEntity struct {
	Type   string `json:"type"`
	Offset int    `json:"offset"`
	Length int    `json:"length"`
	URL    string `json:"url,omitempty"`
}

// Entities use UTF-16 offsets; literal HTML and unmatched Markdown remain text.
// [markdownEntities] Tác dụng: Xử lý nghiệp vụ markdown entities | Gọi tới: out.WriteString, utf16.Encode, out.Len, out.String, render, appendText, utf8.DecodeRuneInString.
func markdownEntities(source string) (string, []textEntity) {
	var out strings.Builder
	var entities []textEntity
	offset := 0
	appendText := func(text string) { out.WriteString(text); offset += len(utf16.Encode([]rune(text))) }
	var render func(string)
	render = func(s string) {
		for len(s) > 0 {
			if out.Len() == 0 || strings.HasSuffix(out.String(), "\n") {
				if strings.HasPrefix(s, "#") {
					line, end, _ := strings.Cut(s, "\n")
					heading := strings.TrimLeft(line, "#")
					if strings.HasPrefix(heading, " ") {
						start := offset
						render(strings.TrimPrefix(heading, " "))
						entities = append(entities, textEntity{Type: "bold", Offset: start, Length: offset - start})
						s = end
						if end != "" {
							appendText("\n")
						}
						continue
					}
				}
				if strings.HasPrefix(s, "- ") || strings.HasPrefix(s, "* ") {
					appendText("• ")
					s = s[2:]
					continue
				}
			}
			if strings.HasPrefix(s, "\\") && len(s) > 1 && strings.ContainsRune("*_`~[]\\", rune(s[1])) {
				appendText(s[1:2])
				s = s[2:]
				continue
			}
			matched := false
			for _, mark := range []struct{ token, kind string }{{"```", "pre"}, {"`", "code"}, {"**", "bold"}, {"__", "bold"}, {"~~", "strikethrough"}, {"*", "italic"}} {
				if !strings.HasPrefix(s, mark.token) {
					continue
				}
				end := strings.Index(s[len(mark.token):], mark.token)
				if end <= 0 {
					continue
				}
				inner := s[len(mark.token) : len(mark.token)+end]
				if mark.kind == "pre" {
					if line := strings.IndexByte(inner, '\n'); line >= 0 {
						inner = inner[line+1:]
					}
				}
				start := offset
				if mark.kind == "code" || mark.kind == "pre" {
					appendText(inner)
				} else {
					render(inner)
				}
				entities = append(entities, textEntity{Type: mark.kind, Offset: start, Length: offset - start})
				s = s[end+2*len(mark.token):]
				matched = true
				break
			}
			if matched {
				continue
			}
			if strings.HasPrefix(s, "[") {
				if label := strings.Index(s, "]("); label > 0 {
					if end := strings.IndexByte(s[label+2:], ')'); end >= 0 {
						url := s[label+2 : label+2+end]
						if strings.HasPrefix(url, "https://") || strings.HasPrefix(url, "http://") {
							start := offset
							render(s[1:label])
							entities = append(entities, textEntity{Type: "text_link", Offset: start, Length: offset - start, URL: url})
							s = s[label+3+end:]
							continue
						}
					}
				}
			}
			_, size := utf8.DecodeRuneInString(s)
			appendText(s[:size])
			s = s[size:]
		}
	}
	render(source)
	// Telegram forbids formatting entities from enclosing code/pre entities.
	var normalized []textEntity
	seen := map[textEntity]bool{}
	for _, entity := range entities {
		segments := []textEntity{entity}
		if entity.Type != "code" && entity.Type != "pre" {
			for _, code := range entities {
				if code.Type != "code" && code.Type != "pre" {
					continue
				}
				var next []textEntity
				for _, segment := range segments {
					end := segment.Offset + segment.Length
					if code.Offset >= end || code.Offset+code.Length <= segment.Offset {
						next = append(next, segment)
						continue
					}
					if code.Offset > segment.Offset {
						left := segment
						left.Length = code.Offset - segment.Offset
						next = append(next, left)
					}
					if code.Offset+code.Length < end {
						right := segment
						right.Offset = code.Offset + code.Length
						right.Length = end - right.Offset
						next = append(next, right)
					}
				}
				segments = next
			}
		}
		for _, segment := range segments {
			if segment.Length > 0 && !seen[segment] {
				seen[segment] = true
				normalized = append(normalized, segment)
			}
		}
	}
	sort.SliceStable(normalized, func(i, j int) bool {
		if normalized[i].Offset == normalized[j].Offset {
			return normalized[i].Length > normalized[j].Length
		}
		return normalized[i].Offset < normalized[j].Offset
	})
	return out.String(), normalized
}

// [formattedChunk] Cấu trúc dữ liệu (struct) biểu diễn formatted chunk (internal/gateway/telegram/format.go).
type formattedChunk struct {
	Text     string
	Entities []textEntity
}

// [formattedChunks] Tác dụng: Xử lý nghiệp vụ formatted chunks | Gọi tới: markdownEntities, utf16.Encode.
func formattedChunks(markdown string, limit int) []formattedChunk {
	text, entities := markdownEntities(markdown)
	var chunks []formattedChunk
	offset := 0
	if limit <= 0 || limit > 4096 {
		limit = 3500
	}
	var parts []string
	start, units := 0, 0
	for index, r := range text {
		width := 1
		if r > 0xffff {
			width = 2
		}
		if units+width > limit {
			parts = append(parts, text[start:index])
			start = index
			units = 0
		}
		units += width
	}
	if start < len(text) {
		parts = append(parts, text[start:])
	}
	for _, part := range parts {
		length := len(utf16.Encode([]rune(part)))
		chunk := formattedChunk{Text: part}
		for _, entity := range entities {
			start, end := max(offset, entity.Offset), min(offset+length, entity.Offset+entity.Length)
			if end > start {
				entity.Offset = start - offset
				entity.Length = end - start
				chunk.Entities = append(chunk.Entities, entity)
			}
		}
		chunks = append(chunks, chunk)
		offset += length
	}
	return chunks
}

// [Client.sendEntities] Tác dụng: Gửi thông điệp / yêu cầu entities | Gọi tới: c.doJSON.
func (c *Client) sendEntities(ctx context.Context, chatID int64, text string, entities []textEntity) (*Message, error) {
	payload := map[string]any{"chat_id": chatID, "text": text}
	if len(entities) > 0 {
		payload["entities"] = entities
	}
	var msg Message
	if err := c.doJSON(ctx, "sendMessage", payload, &msg); err != nil {
		return nil, err
	}
	return &msg, nil
}

// [Client.SendFormattedMessage] Tác dụng: Gửi thông điệp / yêu cầu formatted tin nhắn hội thoại | Gọi tới: markdownEntities, c.sendEntities.
func (c *Client) SendFormattedMessage(ctx context.Context, chatID int64, markdown string) (*Message, error) {
	text, entities := markdownEntities(markdown)
	return c.sendEntities(ctx, chatID, text, entities)
}
