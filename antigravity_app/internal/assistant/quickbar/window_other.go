//go:build !windows

// ============================================================================
// TỆP: internal/assistant/quickbar/window_other.go
// MỤC ĐÍCH: Stub cửa sổ QuickBar cho nền tảng không phải Windows (Start, Show, Notify, Compact, Preview, Close đều rỗng).
// LIÊN KẾT: Cùng kiểu Window với window_windows.go; được assistant gọi.
// ============================================================================

// ============================================================================
// TỆP: internal/assistant/quickbar/window_other.go
// MỤC ĐÍCH: Bản thay thế (stub) cho cửa sổ nổi Dynamic Island trên các hệ điều
//           hành không phải Windows.
// ============================================================================

package quickbar

import "fmt"

// [Window.Start] Tác dụng: Khởi chạy tiến trình start | Tệp: internal/assistant/quickbar/window_other.go.
func (q *Window) Start() error {
	return fmt.Errorf("thanh lệnh nổi hiện hỗ trợ Windows")
}
// [Window.Show] Tác dụng: Xử lý nghiệp vụ show | Tệp: internal/assistant/quickbar/window_other.go.
func (q *Window) Show()        {}
// [Window.Notify] Tác dụng: Xử lý nghiệp vụ notify | Tệp: internal/assistant/quickbar/window_other.go.
func (q *Window) Notify()      {}
// [Window.Compact] Tác dụng: Nén gọn ngữ cảnh / dữ liệu compact | Tệp: internal/assistant/quickbar/window_other.go.
func (q *Window) Compact()     {}
// [Window.Preview] Tác dụng: Xử lý nghiệp vụ preview | Tệp: internal/assistant/quickbar/window_other.go.
func (q *Window) Preview(bool) {}
// [Window.Close] Tác dụng: Đóng kết nối / giải phóng tài nguyên close | Gọi tới: Do.
func (q *Window) Close()       { q.Once.Do(func() { close(q.Quit) }) }

