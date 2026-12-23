package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"ttgide/internal/agent"
	webTool "ttgide/internal/capabilities/tools/web"
)

func assistantSourcePreviews(calls []agent.ToolCall) []webTool.SourcePreview {
	const maxPreviews = 6
	seen := make(map[string]bool)
	var previews []webTool.SourcePreview
	for _, call := range calls {
		receipt := call.Receipt
		if call.IsError || call.Name != "fetch_web_request" || receipt == nil || !receipt.Success || !receipt.Verified {
			continue
		}
		for _, source := range webTool.FetchSourcePreviews(call.Result) {
			if source.ImageURL == "" || source.Title == "" || source.URL == "" || seen[source.ImageURL] {
				continue
			}
			seen[source.ImageURL] = true
			previews = append(previews, source)
			if len(previews) == maxPreviews {
				return previews
			}
		}
	}
	return previews
}

// Historical partial answers sometimes inlined raw web tool output. Keep the
// durable transcript and receipts intact while presenting that output in the
// existing expandable tool details instead.
func assistantReadableAnswer(text string) string {
	const recorded = "\n\nRecorded tool results:\n"
	const incomplete = "\n\nIncomplete model response (not verified as final):\n"
	const partialLabel = "\n\n**Phản hồi một phần**\n\n"
	const deadline = "The task deadline passed before the final answer."
	localDeadline := "Đã hết thời gian trước khi có câu trả lời hoàn chỉnh."
	if strings.HasPrefix(text, deadline) {
		text = localDeadline + strings.TrimPrefix(text, deadline)
	} else if strings.HasPrefix(text, "Kết quả từ Vibe · ") {
		text = strings.Replace(text, "\n\n"+deadline, "\n\n"+localDeadline, 1)
	}
	head, tail, found := strings.Cut(text, recorded)
	if !found {
		return strings.Replace(text, incomplete, partialLabel, 1)
	}
	evidence, partial, hasPartial := strings.Cut(tail, incomplete)
	var kept []string
	for _, block := range strings.Split(evidence, "\n\n") {
		heading, _, _ := strings.Cut(block, "\n")
		switch strings.TrimSpace(heading) {
		case "search_web", "fetch_web_request", "fetch_web_browser", "ide_control", "read_file":
			continue
		default:
			kept = append(kept, block)
		}
	}
	if len(kept) > 0 {
		head += "\n\nKết quả công cụ đã ghi nhận:\n" + strings.Join(kept, "\n\n")
	}
	if hasPartial {
		head += partialLabel + partial
	}
	return head
}

func (a *App) readAssistantSourceImage(ctx context.Context, session, messageID, imageURL string) (string, error) {
	if !isAssistantSession(session) || messageID == "" || imageURL == "" {
		return "", fmt.Errorf("thiếu tham chiếu ảnh trong hội thoại Trợ lý")
	}
	workspace := a.activeWorkspace()
	db, release, err := a.databaseForGeneration(a.currentWorkspaceGeneration(), workspace)
	if err != nil {
		return "", err
	}
	var raw, owner string
	err = db.Conn().QueryRowContext(ctx, `SELECT COALESCE(m.tool_calls_json,''), s.workspace_path FROM messages m
		JOIN sessions s ON s.id=m.session_id
		WHERE m.session_id=? AND m.id=? AND m.sender IN ('assistant','agent','error') `,
		session, messageID).Scan(&raw, &owner)
	release()
	if err != nil || !sameWorkspace(owner, workspace) {
		return "", fmt.Errorf("không tìm thấy ảnh trong phiên hiện tại")
	}
	var meta struct {
		ToolCalls []agent.ToolCall `json:"toolCalls"`
	}
	if err := json.Unmarshal([]byte(raw), &meta); err != nil {
		return "", fmt.Errorf("không đọc được kết quả nguồn ảnh")
	}
	for _, preview := range assistantSourcePreviews(meta.ToolCalls) {
		if preview.ImageURL == imageURL {
			return webTool.ReadPublicSourceImage(ctx, imageURL)
		}
	}
	return "", fmt.Errorf("ảnh không thuộc kết quả đã ghi nhận của phiên này")
}
