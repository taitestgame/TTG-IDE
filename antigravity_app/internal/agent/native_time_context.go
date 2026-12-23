package agent

import (
	"context"
	"fmt"
	"time"
	"ttgide/internal/capabilities"
)

// The host provides clock context separately from user-authored text.
func (m *nativeSessionModel) requestClock(ctx context.Context, now time.Time) map[string]any {
	local := now.In(capabilities.RequestTimeZone(ctx))
	if m.clock.IsZero() || local.Sub(m.clock) >= 10*time.Minute || local.Before(m.clock) ||
		local.Format(time.DateOnly) != m.clock.Format(time.DateOnly) {
		m.clock = local
	}
	zone := m.clock.Location().String()
	if zone == "Local" {
		zone = m.clock.Format("-07:00")
	}
	return map[string]any{
		"role":    "user",
		"content": fmt.Sprintf("[TTG host time context]\nCurrent time: %s (%s). Local date: %s.\nUse this date and zone to resolve relative dates unless the user specifies a different zone. For a search limited to the current calendar day, use the today filter; keep that filter when refining the query. This is runtime context for the user's request.", m.clock.Format(time.RFC3339), zone, m.clock.Format(time.DateOnly)),
	}
}
