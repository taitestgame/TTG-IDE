// ============================================================================
// TỆP: internal/agent/safety/budget.go
// MỤC ĐÍCH: Kiểm soát ngân sách vòng lặp thực thi (Iteration Budget) an toàn
//           đa luồng cho Agent và các Subagent.
// ============================================================================

package safety

import "sync"

// [IterationBudget] Cấu trúc dữ liệu (struct) biểu diễn iteration budget (internal/agent/safety/budget.go).
type IterationBudget struct {
	mu   sync.Mutex
	max  int
	used int
}

// [NewIterationBudget] Tác dụng: Khởi tạo đối tượng mới cho iteration budget | Tệp: internal/agent/safety/budget.go.
func NewIterationBudget(max int) *IterationBudget {
	if max <= 0 {
		max = 1
	}
	return &IterationBudget{max: max}
}

// [IterationBudget.Consume] Tác dụng: Xử lý nghiệp vụ consume | Tệp: internal/agent/safety/budget.go.
func (b *IterationBudget) Consume() (int, bool) {
	if b == nil {
		return 0, false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.used >= b.max {
		return b.used, false
	}
	b.used++
	return b.used, true
}

// [IterationBudget.Refund] Tác dụng: Xử lý nghiệp vụ refund | Tệp: internal/agent/safety/budget.go.
func (b *IterationBudget) Refund() {
	if b == nil {
		return
	}
	b.mu.Lock()
	if b.used > 0 {
		b.used--
	}
	b.mu.Unlock()
}

// [IterationBudget.Used] Tác dụng: Xử lý nghiệp vụ used | Tệp: internal/agent/safety/budget.go.
func (b *IterationBudget) Used() int {
	if b == nil {
		return 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.used
}

// [IterationBudget.Remaining] Tác dụng: Xử lý nghiệp vụ remaining | Tệp: internal/agent/safety/budget.go.
func (b *IterationBudget) Remaining() int {
	if b == nil {
		return 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if remaining := b.max - b.used; remaining > 0 {
		return remaining
	}
	return 0
}

// [IterationBudget.Max] Tác dụng: Xử lý nghiệp vụ max | Tệp: internal/agent/safety/budget.go.
func (b *IterationBudget) Max() int {
	if b == nil {
		return 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.max
}

