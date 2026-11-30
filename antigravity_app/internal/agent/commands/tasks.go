// ============================================================================
// TỆP: internal/agent/commands/tasks.go
// MỤC ĐÍCH: Mở rộng các lệnh tắt (slash commands: /plan, /goal, /test, /review)
//           thành chỉ thị tác vụ đầy đủ cho Trợ lý TTG và IDE.
// ============================================================================

package commands

import "strings"

// Task slash commands are explicit user intent, shared by IDE and Telegram.
// [Expand] Tác dụng: Xử lý nghiệp vụ expand | Tệp: internal/agent/commands/tasks.go.
func Expand(text string) string {
	parts := strings.Fields(text)
	if len(parts) == 0 {
		return text
	}
	command := strings.ToLower(strings.SplitN(parts[0], "@", 2)[0])
	commands := map[string]string{
		"/plan":     "Lập kế hoạch cho yêu cầu sau. Đọc ngữ cảnh cần thiết và tạo kế hoạch để người dùng duyệt, chưa chỉnh sửa file:",
		"/goal":     "Thực hiện công việc nhiều bước sau, dùng công cụ và kiểm tra kết quả trong ngân sách runtime đã cấu hình:",
		"/test":     "Kiểm tra cấu hình kiểm thử, chạy các test phù hợp và báo kết quả thực tế cho yêu cầu sau:",
		"/schedule": "Dùng công cụ schedule để tạo lịch theo yêu cầu sau; hỏi lại nếu thiếu thời gian hoặc nội dung:",
		"/learn":    "Ghi nhớ hướng dẫn rõ ràng sau bằng công cụ memory; phân biệt sở thích toàn cục và bài học dự án, không lưu bí mật:",
		"/grill-me": "Hỏi để làm rõ các quyết định thiết kế cho yêu cầu sau trước khi thực hiện:",
	}
	if instruction, ok := commands[command]; ok {
		return instruction + "\n" + strings.TrimSpace(strings.TrimPrefix(text, parts[0]))
	}
	return text
}
