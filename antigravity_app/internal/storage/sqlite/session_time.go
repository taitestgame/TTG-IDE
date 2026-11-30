// ============================================================================
// TỆP: internal/storage/sqlite/session_time.go
// MỤC ĐÍCH: Phân tích giới hạn thời gian phiên từ ngày ISO hoặc khoảng giờ/ngày/tuần.
// LIÊN KẾT: ParseSessionTimeBound dùng cho bộ lọc tìm kiếm phiên (SessionSearchFilters trong operations.go).
// ============================================================================

package sqlite

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// ParseSessionTimeBound accepts an ISO date/datetime or an hours/days/weeks duration.
// [ParseSessionTimeBound] Tác dụng: Phân tích cú pháp (parse) dữ liệu phiên hội thoại (Session) time bound | Gọi tới: invalidTimeBound, uint64, now.UTC, parsed.UTC.
func ParseSessionTimeBound(value string, now time.Time) (*time.Time, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil, nil
	}
	if len(value) > 1 {
		unit := strings.ToLower(value[len(value)-1:])
		multiplier := time.Duration(0)
		switch unit {
		case "h":
			multiplier = time.Hour
		case "d":
			multiplier = 24 * time.Hour
		case "w":
			multiplier = 7 * 24 * time.Hour
		}
		if multiplier > 0 {
			n, err := strconv.ParseUint(strings.TrimSpace(value[:len(value)-1]), 10, 64)
			if err != nil {
				return nil, invalidTimeBound(value)
			}
			if n > uint64((1<<63-1)/int64(multiplier)) {
				return nil, invalidTimeBound(value)
			}
			bound := now.UTC().Add(-time.Duration(n) * multiplier)
			return &bound, nil
		}
	}
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.999999999", "2006-01-02 15:04:05.999999999", "2006-01-02"} {
		if parsed, err := time.Parse(layout, value); err == nil {
			parsed = parsed.UTC()
			return &parsed, nil
		}
	}
	return nil, invalidTimeBound(value)
}

// [invalidTimeBound] Tác dụng: Xử lý nghiệp vụ invalid time bound | Tệp: internal/storage/sqlite/session_time.go.
func invalidTimeBound(value string) error {
	return fmt.Errorf("invalid time bound %q (expected ISO date/datetime or duration such as 7d, 24h, 2w)", value)
}
