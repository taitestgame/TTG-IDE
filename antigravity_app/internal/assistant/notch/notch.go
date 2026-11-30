// ============================================================================
// TỆP: internal/assistant/notch/notch.go
// MỤC ĐÍCH: Định nghĩa cấu hình, kiểu dữ liệu trạng thái và các hàm xử lý
//           cho thanh nổi Dynamic Island (Notch) của Trợ lý TTG OmniCore.
// ============================================================================

package notch

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const Origin = "https://ttg.notch.local"

// [Settings] Cấu trúc dữ liệu (struct) biểu diễn bộ cài đặt (internal/assistant/notch/notch.go).
type Settings struct {
	Enabled          bool   `json:"enabled"`
	Style            string `json:"style"`
	Width            int    `json:"width"`
	Scale            int    `json:"scale"`
	Popups           bool   `json:"popups"`
	Motion           bool   `json:"motion"`
	CompletionPopups bool   `json:"completionPopups"`
}

// [Prompt] Cấu trúc dữ liệu (struct) biểu diễn câu lệnh Prompt (internal/assistant/notch/notch.go).
type Prompt struct {
	Session string   `json:"session"`
	ID      string   `json:"id"`
	Kind    string   `json:"kind"`
	Text    string   `json:"text"`
	Tool    string   `json:"tool"`
	Options []string `json:"options"`
	Args    string   `json:"args"`
}

// [Task] Cấu trúc dữ liệu (struct) biểu diễn task (internal/assistant/notch/notch.go).
type Task struct {
	Title   string
	Running bool
	Status  string
}

// [Completion] Cấu trúc dữ liệu (struct) biểu diễn completion (internal/assistant/notch/notch.go).
type Completion struct {
	Session string `json:"session"`
	Success bool   `json:"success"`
	Text    string `json:"text"`
	ID      string `json:"id"`
}

// [ViewState] Cấu trúc dữ liệu (struct) biểu diễn view state (internal/assistant/notch/notch.go).
type ViewState struct {
	Target     string      `json:"target"`
	Session    string      `json:"session"`
	Running    bool        `json:"running"`
	Count      int         `json:"count"`
	Text       string      `json:"text"`
	Title      string      `json:"title"`
	Pending    *Prompt     `json:"pending,omitempty"`
	Revision   uint64      `json:"revision"`
	Completion *Completion `json:"completion,omitempty"`
}

// [DefaultSettings] Tác dụng: Xử lý nghiệp vụ default bộ cài đặt | Tệp: internal/assistant/notch/notch.go.
func DefaultSettings() Settings {
	return Settings{Enabled: true, Style: "island", Width: 640, Scale: 100, Popups: true, Motion: true, CompletionPopups: true}
}

// [NormalizeSettings] Tác dụng: Chuẩn hóa dữ liệu bộ cài đặt | Tệp: internal/assistant/notch/notch.go.
func NormalizeSettings(s Settings) Settings {
	if s.Style != "pill" && s.Style != "island" {
		s.Style = "island"
	}
	if s.Width < 460 {
		s.Width = 460
	}
	if s.Width > 880 {
		s.Width = 880
	}
	if s.Scale < 80 {
		s.Scale = 80
	}
	if s.Scale > 130 {
		s.Scale = 130
	}
	return s
}

// [BrowserOffset] Tác dụng: Xử lý nghiệp vụ trình duyệt tự động offset | Tệp: internal/assistant/notch/notch.go.
func BrowserOffset(monitorWidth, windowWidth, browserWidth int) int {
	return (monitorWidth-browserWidth)/2 - (monitorWidth-windowWidth)/2
}

// [IsAssistantSession] Tác dụng: Kiểm tra điều kiện Trợ lý đa năng phiên hội thoại (Session) | Tệp: internal/assistant/notch/notch.go.
func IsAssistantSession(id string) bool {
	return strings.HasPrefix(id, "asst_") || strings.HasPrefix(id, "tg_") || strings.HasPrefix(id, "cron_asst_")
}

// [Target] Tác dụng: Xử lý nghiệp vụ target | Gọi tới: IsAssistantSession.
func Target(id string) string {
	if IsAssistantSession(id) {
		return "assistant"
	}
	return "code"
}

// [Snippet] Tác dụng: Xử lý nghiệp vụ snippet | Tệp: internal/assistant/notch/notch.go.
func Snippet(value string) string {
	r := []rune(value)
	if len(r) > 6000 {
		return string(r[:6000]) + "\n… Xem đầy đủ trong IDE."
	}
	return value
}

// [Title] Tác dụng: Xử lý nghiệp vụ title | Tệp: internal/assistant/notch/notch.go.
func Title(tasks map[string]Task) string {
	n := 0
	title := ""
	for _, t := range tasks {
		if t.Running {
			n++
			if title == "" {
				title = t.Status
				if title == "" {
					title = t.Title
				}
			}
		}
	}
	if n > 0 {
		if title != "" && title != "Đang xử lý công việc" {
			if n > 1 {
				return fmt.Sprintf("%d · %s", n, title)
			}
			return title
		}
		if n == 1 {
			return "Đang thực hiện công việc"
		}
		return fmt.Sprintf("%d tác vụ đang chạy", n)
	}
	return "TTG IDE"
}

// [SavePastedImage] Tác dụng: Lưu trữ dữ liệu pasted hình ảnh | Gọi tới: DecodeString, http.DetectContentType, os.MkdirAll, os.CreateTemp, UnixMilli, f.Name, f.Write, f.Close, os.Remove.
func SavePastedImage(workspaceRoot, value string) (string, error) {
	if len(value) > 12<<20 {
		return "", fmt.Errorf("ảnh tối đa 4 MiB")
	}
	comma := strings.IndexByte(value, ',')
	if comma < 0 || !strings.HasPrefix(value, "data:image/") {
		return "", fmt.Errorf("ảnh clipboard không hợp lệ")
	}
	data, err := base64.StdEncoding.DecodeString(value[comma+1:])
	if err != nil || len(data) == 0 || len(data) > 4<<20 {
		return "", fmt.Errorf("ảnh trống hoặc quá lớn")
	}
	ext := ""
	switch http.DetectContentType(data) {
	case "image/png":
		ext = ".png"
	case "image/jpeg":
		ext = ".jpg"
	case "image/gif":
		ext = ".gif"
	case "image/webp":
		ext = ".webp"
	default:
		return "", fmt.Errorf("chỉ hỗ trợ ảnh PNG/JPEG/GIF/WebP")
	}
	dir := filepath.Join(workspaceRoot, ".ttgide", "attachments", "notch")
	if err = os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	f, err := os.CreateTemp(dir, fmt.Sprintf("paste-%d-*%s", time.Now().UnixMilli(), ext))
	if err != nil {
		return "", err
	}
	path := f.Name()
	if _, err = f.Write(data); err != nil {
		f.Close()
		os.Remove(path)
		return "", err
	}
	if err = f.Close(); err != nil {
		os.Remove(path)
		return "", err
	}
	return path, nil
}

