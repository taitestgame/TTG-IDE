package agent

import (
	"time"
	nh "ttgide/internal/nextharness"
	"ttgide/internal/nextharness/projection"
)

func historyBytes(h []nh.Message) int {
	n := 0
	for _, v := range h {
		n += nativeHistorySize(v)
	}
	return n
}
func (m *nativeSessionModel) contextWindow(history []nh.Message, room, limit, input int) ([]nh.Message, error) {
	threshold := m.cfg.CompactionThreshold
	if threshold <= 0 || threshold >= 1 {
		threshold = .75
	}
	base := 3*input - room
	before := base + historyBytes(history)
	soft := min(room, int(float64(3*limit)*threshold)-base)
	pressure := before >= int(float64(3*limit)*threshold) || before > 3*input
	send := func(phase string, used, omitted int) {
		if m.privacySession != "" || m.host == nil {
			return
		}
		var total int64
		if acc := m.host.GetUsageAccumulator(); acc != nil {
			total = acc.TotalsBySession()[m.session].TotalTokens
		}
		m.host.emit("context_usage", m.session, map[string]any{"phase": phase, "limit": limit, "used": (used + 2) / 3, "before": (before + 2) / 3, "threshold": threshold, "reserved": limit - input, "omitted": omitted, "total": total, "at": time.Now().UnixMilli()})
	}
	if pressure {
		send("compacting", before, 0)
	}
	goal := room
	if pressure && soft > 0 {
		goal = soft
	}
	v, err := projection.SessionWindow(history, goal, nativeHistorySize)
	if err != nil && goal != room {
		v, err = projection.SessionWindow(history, room, nativeHistorySize)
	}
	phase := "ready"
	if err != nil {
		if next, ok := projection.Handoff(history, room, nativeHistorySize); ok {
			v = next
			phase = "handoff"
		} else {
			send("blocked", before, 0)
			return nil, err
		}
	}
	after := base + historyBytes(v)
	if phase == "ready" && after < before {
		phase = "compacted"
	}
	omitted := max(0, len(history)-len(v))
	if phase != "ready" && m.privacySession == "" && m.host != nil {
		if err := m.host.sessions.mutateCompactionState(m.session, func(state *CompactionState) (bool, error) {
			if omitted <= state.NativeProjectedMessages && state.WindowInputBytes == before && state.WindowOutputBytes == after {
				return false, nil
			}
			state.NativeProjectedMessages = max(omitted, state.NativeProjectedMessages)
			state.WindowInputBytes = before
			state.WindowOutputBytes = after
			state.CompactionCount++
			state.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
			return true, nil
		}); err != nil {
			return nil, err
		}
	}
	send(phase, after, omitted)
	return v, nil
}
