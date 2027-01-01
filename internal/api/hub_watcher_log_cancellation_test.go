package api

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/gofrs/flock"
)

func TestJoinedWatchersLeaveContendedLogOnCancellation(t *testing.T) {
	for _, tc := range []struct {
		name    string
		watcher func() func(context.Context)
	}{
		{"health", func() func(context.Context) {
			w := NewHubListenerHealthWatcher(3439, time.Hour)
			w.consecutiveFailures = hubHealthUnresponsiveThreshold - 1
			w.dialFn = func(context.Context, string, string, time.Duration) error {
				return errors.New("connection refused")
			}
			return w.Run
		}},
		{"restart", func() func(context.Context) {
			w := NewDaemonRestartWatcher(func(context.Context) ([]DaemonStatus, error) {
				return nil, errors.New("status unavailable")
			}, nil, time.Hour)
			w.consecutiveErrors = restartWatcherErrorLogThreshold - 1
			return w.Run
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := isolateStateDir(t)
			lock := flock.New(filepath.Join(dir, hubMcpLogLockFileLeaf))
			if err := lock.Lock(); err != nil {
				t.Fatalf("hold log lock: %v", err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan struct{})
			run := tc.watcher()
			go func() {
				defer close(done)
				run(ctx)
			}()
			defer func() {
				cancel()
				if err := lock.Unlock(); err != nil {
					t.Errorf("release fixture lock: %v", err)
				}
				select {
				case <-done:
				case <-time.After(2 * time.Second):
					t.Error("watcher still running after the fixture released the log lock")
				}
			}()

			// The writer holds the local mutex while acquiring the real log
			// flock. Wait for that state before exercising cancellation.
			deadline := time.After(2 * time.Second)
			poll := time.NewTicker(time.Millisecond)
			defer poll.Stop()
			for hubMcpLogAppendMu.TryLock() {
				hubMcpLogAppendMu.Unlock()
				select {
				case <-deadline:
					t.Fatal("watcher never entered the contended append")
				case <-poll.C:
				}
			}
			cancel()
			select {
			case <-done:
			case <-time.After(time.Second):
				t.Fatal("watcher cancellation could not finish while the log lock was held")
			}
			events, err := RecentHubMcpEvents(10)
			if err != nil || len(events) != 0 {
				t.Fatalf("contended event was persisted after cancellation: %v, %v", events, err)
			}
		})
	}
}

// A second watcher can queue behind an emitter that already owns the local
// mutex. Cancel after the real TryLock observes contention.
func TestWatcherLogCancellationWhileWaitingForAppendMutex(t *testing.T) {
	hubMcpLogAppendMu.Lock()
	effects := hubMcpLogProductionEffects()
	effects.legacyDir = func() (string, error) {
		return "", errors.New("contended append reached state directory")
	}
	firstAttempt := make(chan bool, 1)
	tryLock := effects.mutexTryLock
	effects.mutexTryLock = func() bool {
		locked := tryLock()
		select {
		case firstAttempt <- locked:
		default:
		}
		return locked
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	var appendErr error
	go func() {
		appendErr = appendHubMcpLogLineCore(nil, nil, effects, ctx, nil)
		close(done)
	}()
	defer func() {
		cancel()
		hubMcpLogAppendMu.Unlock()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Error("append still running after the fixture released the process mutex")
		}
	}()
	select {
	case locked := <-firstAttempt:
		if locked {
			t.Fatal("watcher acquired a mutex held by the fixture")
		}
	case <-time.After(time.Second):
		t.Fatal("watcher never tried the process mutex")
	}
	cancel()
	select {
	case <-done:
		if !errors.Is(appendErr, context.Canceled) {
			t.Fatalf("append returned %v, want context cancellation", appendErr)
		}
	case <-time.After(time.Second):
		t.Fatal("watcher did not leave the contended process mutex on cancellation")
	}
}

// An active watcher uses the normal event envelope and the same log file.
func TestWatcherLogPersistsEventWithActiveContext(t *testing.T) {
	isolateStateDir(t)
	const event = "hub-listener-unresponsive"
	if err := logHubMcpEventContext(context.Background(), "warn", event, map[string]any{"port": 3439}); err != nil {
		t.Fatalf("append watcher event: %v", err)
	}
	events, err := RecentHubMcpEvents(10)
	if err != nil || len(events) != 1 {
		t.Fatalf("read watcher event: %v, %v", events, err)
	}
	if row := events[0]; row["event"] != event || row["level"] != "warn" || row["port"] != float64(3439) {
		t.Fatalf("watcher event differs from the existing envelope: %+v", row)
	}
}
