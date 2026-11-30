// ============================================================================
// TỆP: internal/gateway/telegram/progress.go
// MỤC ĐÍCH: Theo dõi và báo tiến độ (phase) của một lượt chạy agent mà không gọi mạng trong vòng lặp agent.
// LIÊN KẾT: Agent gọi ReportProgress(ctx, phase); Gateway đọc runProgress.text để hiển thị trạng thái.
// ============================================================================

package telegram

import (
	"context"
	"fmt"
	"sync"
	"time"
)

// [progressKey] Cấu trúc dữ liệu (struct) biểu diễn progress key (internal/gateway/telegram/progress.go).
type progressKey struct{}

// [runProgress] Cấu trúc dữ liệu (struct) biểu diễn run progress (internal/gateway/telegram/progress.go).
type runProgress struct {
	mu      sync.Mutex
	phase   string
	updated time.Time
}

// ReportProgress records a phase without doing network I/O in the agent loop.
// [ReportProgress] Tác dụng: Xử lý nghiệp vụ report progress | Gọi tới: ctx.Value.
func ReportProgress(ctx context.Context, phase string) {
	if p, ok := ctx.Value(progressKey{}).(*runProgress); ok {
		p.mu.Lock()
		p.phase, p.updated = phase, time.Now()
		p.mu.Unlock()
	}
}

// [runProgress.text] Tác dụng: Xử lý nghiệp vụ text | Gọi tới: Truncate.
func (p *runProgress) text(started time.Time) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return fmt.Sprintf("⏳ %s\nĐã chạy %s · Pha hiện tại %s\n/status xem trạng thái · /stop để dừng", p.phase, time.Since(started).Truncate(time.Second), time.Since(p.updated).Truncate(time.Second))
}
