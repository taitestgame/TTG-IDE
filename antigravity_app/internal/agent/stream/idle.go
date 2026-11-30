// ============================================================================
// TỆP: internal/agent/stream/idle.go
// MỤC ĐÍCH: Bộ đếm thời gian chờ (Idle Watchdog) cho kết nối SSE Stream, tự
//           động ngắt khi mô hình treo không phản hồi.
// ============================================================================

package stream

import (
	"context"
	"fmt"
	"sync"
	"time"
)

// [IdleError] Cấu trúc dữ liệu (struct) biểu diễn idle lỗi phát sinh (internal/agent/stream/idle.go).
type IdleError struct{ duration time.Duration }

// [IdleError.Error] Tác dụng: Xử lý nghiệp vụ lỗi phát sinh | Tệp: internal/agent/stream/idle.go.
func (e *IdleError) Error() string {
	return fmt.Sprintf("model không có tiến độ trong %s; đã ngắt kết nối. Kiểm tra endpoint/proxy hoặc chọn model khác", e.duration)
}

// [modelIdleKey] Cấu trúc dữ liệu (struct) biểu diễn Model AI idle key (internal/agent/stream/idle.go).
type modelIdleKey struct{}

// A stalled stream must release its chat without imposing a deadline on active generation.
// [WithIdleTimeout] Tác dụng: Xử lý nghiệp vụ with idle timeout | Gọi tới: context.WithCancelCause, timer.Reset, cancel, context.WithValue, timer.Stop.
func WithIdleTimeout(parent context.Context, duration time.Duration) (context.Context, func()) {
	ctx, cancel := context.WithCancelCause(parent)
	var mu sync.Mutex
	stopped := false
	deadline := time.Now().Add(duration)
	var timer *time.Timer
	timer = time.AfterFunc(duration, func() {
		mu.Lock()
		defer mu.Unlock()
		if !stopped && time.Until(deadline) > 0 {
			timer.Reset(time.Until(deadline))
			return
		}
		if !stopped {
			stopped = true
			cancel(&IdleError{duration})
		}
	})
	touch := func() {
		mu.Lock()
		defer mu.Unlock()
		if !stopped {
			deadline = time.Now().Add(duration)
			timer.Reset(duration)
		}
	}
	return context.WithValue(ctx, modelIdleKey{}, touch), func() {
		mu.Lock()
		stopped = true
		timer.Stop()
		mu.Unlock()
		cancel(nil)
	}
}

// Touch records provider progress without exposing the context key.
// [Touch] Tác dụng: Xử lý nghiệp vụ touch | Gọi tới: ctx.Value, touch.
func Touch(ctx context.Context) {
	if touch, ok := ctx.Value(modelIdleKey{}).(func()); ok {
		touch()
	}
}
