package lldb

import (
	"errors"
	"io"
	"net"
	"os"
	"testing"
	"testing/synctest"
	"time"
)

func TestWaitForPortDeadlineObservation(t *testing.T) {
	for _, tc := range []struct {
		name, publish string
		failed        bool
		dialDelay     time.Duration
		lateSuccess   bool
	}{
		{name: "recorded_exit_at_deadline", publish: "deadline", failed: true},
		{name: "genuine_expiry"},
		{name: "interrupted_before_first_probe", publish: "signal-before"},
		{name: "interrupted_during_poll", publish: "signal-wait"},
		{name: "interrupted_connection_is_closed", publish: "signal-ready", lateSuccess: true},
		{name: "recorded_early_exit", publish: "early", failed: true},
		{name: "recorded_clean_exit", publish: "early"},
		{name: "dial_is_clipped", dialDelay: lldbConnectTimeout},
		{name: "poll_is_clipped", dialDelay: 150 * time.Millisecond},
		{name: "late_connection_is_closed", dialDelay: lldbConnectTimeout, lateSuccess: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := &spawnedLldb{done: make(chan struct{})}
				start := time.Now()
				sentinel := errors.New("inert original exit")
				published := false
				publish := func() {
					if tc.failed {
						s.waitErr = sentinel
					}
					published = true
					close(s.done)
				}
				now := func() time.Time {
					v := time.Now()
					if tc.publish == "deadline" && !published && !v.Before(start.Add(lldbSpawnTimeout)) {
						publish()
					}
					return v
				}
				var late, peer net.Conn
				if tc.lateSuccess {
					late, peer = net.Pipe()
					defer late.Close()
					defer peer.Close()
				}
				sigCh := make(chan os.Signal, 1)
				if tc.publish == "signal-before" {
					sigCh <- os.Interrupt
				}
				if tc.publish == "signal-wait" {
					go func() {
						time.Sleep(lldbPollInterval / 2)
						sigCh <- os.Interrupt
					}()
				}
				dials := 0
				dial := func(_, _ string, timeout time.Duration) (net.Conn, error) {
					dials++
					time.Sleep(min(tc.dialDelay, timeout))
					if tc.publish == "early" {
						publish()
					}
					if tc.publish == "signal-ready" {
						sigCh <- os.Interrupt
						return late, nil
					}
					if tc.lateSuccess && !time.Now().Before(start.Add(lldbSpawnTimeout)) {
						return late, nil
					}
					return nil, errors.New("inert dial refused")
				}
				conn, err := waitForPortWithDial("inert", s, sigCh, now, dial)
				if conn != nil || err == nil || (dials == 0) != (tc.publish == "signal-before") {
					t.Fatalf("bad polling result: conn=%v err=%v dials=%d", conn, err, dials)
				}
				switch {
				case tc.publish == "signal-before" || tc.publish == "signal-wait" || tc.publish == "signal-ready":
					if err.Error() != "interrupted by "+os.Interrupt.String() || dials > 1 {
						t.Fatalf("startup interruption: err=%v, dials=%d", err, dials)
					}
				case tc.failed:
					if !errors.Is(err, sentinel) || err.Error() != "lldb exited before listening on inert: "+sentinel.Error() {
						t.Fatalf("recorded exit unavailable at decision: %v", err)
					}
				case tc.publish == "early":
					if err.Error() != "lldb exited before listening on inert" {
						t.Fatal(err)
					}
				default:
					if err.Error() != "lldb did not open inert within "+lldbSpawnTimeout.String()+": timeout" || published {
						t.Fatalf("expected genuine timeout: %v, published=%v", err, published)
					}
				}
				want := lldbSpawnTimeout
				switch tc.publish {
				case "early", "signal-before", "signal-ready":
					want = 0
				case "signal-wait":
					want = lldbPollInterval / 2
				}
				if elapsed := time.Since(start); elapsed != want {
					t.Fatalf("elapsed %v, want %v", elapsed, want)
				}
				if tc.lateSuccess {
					_ = peer.SetWriteDeadline(time.Now().Add(time.Second))
					if _, err := peer.Write([]byte("x")); !errors.Is(err, io.ErrClosedPipe) {
						t.Fatalf("late connection was not closed: %v", err)
					}
				}
			})
		})
	}
}
