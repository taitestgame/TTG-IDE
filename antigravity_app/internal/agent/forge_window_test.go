package agent

import (
	"context"
	"testing"
	"time"
)

func TestVerifiedForgeVerificationWindow(t *testing.T) {
	m := nativeSessionModel{verifiedResult: true, attempts: 4, peakLatency: 12 * time.Second}
	m.cfg.MaxTurns = 6
	m.cfg.Timeouts.TaskSeconds = 150
	m.cfg.Timeouts.FirstDataSeconds = 55
	ctx, cancel := context.WithTimeout(context.Background(), 85*time.Second)
	defer cancel()
	if m.RemainingRequests(ctx) != 1 {
		t.Fatal("ordinary synthesis reserve changed")
	}
	m.forgeVerificationAt = 4
	if m.RemainingRequests(ctx) != 2 {
		t.Fatal("verification prematurely disabled")
	}
	short, stop := context.WithTimeout(ctx, 5*time.Second)
	defer stop()
	if m.RemainingRequests(short) != 1 {
		t.Fatal("final answer reserve lost")
	}
	m.attempts++
	if m.RemainingRequests(ctx) != 1 || m.exploratoryLatency() <= m.peakLatency {
		t.Fatal("verification window must expire")
	}
	m.attempts++
	if m.RemainingRequests(ctx) != 0 {
		t.Fatal("request limit bypassed")
	}
}
