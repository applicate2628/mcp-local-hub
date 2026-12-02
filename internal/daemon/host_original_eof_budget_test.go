package daemon

import (
	"testing"
	"time"
)

func TestCooperativeDrainLeavesSettlementReserve(t *testing.T) {
	now := time.Unix(0, 0)
	for _, tc := range []struct{ remaining, wanted time.Duration }{
		{-time.Millisecond, 0},
		{300 * time.Millisecond, 0},
		{time.Second, 0},
		{1050 * time.Millisecond, 50 * time.Millisecond},
		{1250 * time.Millisecond, 250 * time.Millisecond},
		{2 * time.Second, 250 * time.Millisecond},
	} {
		t.Run(tc.remaining.String(), func(t *testing.T) {
			got := stdioOriginalEOFDrainDeadline(now, now.Add(tc.remaining))
			if tc.wanted == 0 && !got.IsZero() {
				t.Fatalf("no new root wait must leave the prior member policy unchanged: %v", got)
			}
			wait := time.Duration(0)
			if got.After(now) {
				wait = got.Sub(now)
			}
			if wait != tc.wanted {
				t.Fatalf("grace %v; want %v", wait, tc.wanted)
			}
		})
	}
}
