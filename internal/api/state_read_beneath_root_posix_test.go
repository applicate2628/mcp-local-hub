//go:build !windows

package api

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestReadStateFileBeneathRootNoFollowPOSIXReadsVerifiedFinalHandle(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "pins")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	want := []byte(`{"mcpServers":{"serena":{"url":"http://127.0.0.1:9137/serena/mcp"}}}`)
	if err := os.WriteFile(filepath.Join(dir, "baseline.json"), want, 0o600); err != nil {
		t.Fatal(err)
	}
	finalFD := -1
	readReached := false
	got, err := readStateFileBeneathRootNoFollowWithNative(context.Background(), root, []string{"pins", "baseline.json"}, stateReadBeneathRootPolicy{
		maxBytes: maxStateFileBytes, expectedSHA256: stateReadDigest(want),
	}, func(event stateReadBeneathRootStep) error {
		if event.Event == stateReadBeneathRootBeforeRead {
			readReached = true
			flags, err := unix.FcntlInt(uintptr(finalFD), unix.F_GETFL, 0)
			if err != nil {
				return err
			}
			if flags&unix.O_NONBLOCK != 0 {
				t.Error("verified regular file still has O_NONBLOCK before read")
			}
		}
		return nil
	}, stateReadBeneathRootNative{
		statFinal: func(fd int, info *unix.Stat_t) error {
			finalFD = fd
			return unix.Fstat(fd, info)
		},
		close: unix.Close,
	})
	if err != nil {
		t.Fatalf("read verified pin: %v", err)
	}
	if !readReached {
		t.Fatal("verified regular file did not reach read")
	}
	if string(got) != string(want) {
		t.Fatalf("bytes=%q, want %q", got, want)
	}
}

func TestReadStateFileBeneathRootNoFollowPOSIXRejectsFIFOWithoutWriter(t *testing.T) {
	root := t.TempDir()
	fifo := filepath.Join(root, "fifo")
	if err := unix.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	faults := &stateReadNativeFaults{}
	var got []byte
	var readErr error
	var finished time.Time
	done := make(chan struct{})
	deadline := time.Now().Add(3 * time.Second)
	go func() {
		defer close(done)
		got, readErr = readStateBeneathRootWithNativeFaults(context.Background(), root, []string{"fifo"}, stateReadBeneathRootPolicy{
			maxBytes: maxStateFileBytes, expectedSHA256: stateReadDigest(nil),
		}, nil, faults)
		finished = time.Now()
	}()
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
		t.Error("reader did not reject a FIFO without a writer before its deadline")
		// Release the old blocking-open regression only after recording FAIL.
		// A passing test never opens a writer. Join before inspecting the
		// reader's result or the per-call native-operation observations.
		select {
		case <-done:
		default:
			writer, err := unix.Open(fifo, unix.O_WRONLY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
			if err != nil {
				t.Errorf("open owned FIFO rescue writer: %v", err)
			} else {
				defer func() {
					if err := unix.Close(writer); err != nil {
						t.Errorf("close owned FIFO rescue writer: %v", err)
					}
				}()
			}
			cleanupTimer := time.NewTimer(3 * time.Second)
			defer cleanupTimer.Stop()
			select {
			case <-done:
			case <-cleanupTimer.C:
				// Do not leave a stuck reader running in the test process.
				panic("FIFO reader remained active after the bounded rescue")
			}
		}
	}
	if !finished.Before(deadline) {
		t.Error("FIFO refusal completed after the original deadline")
	}
	if got != nil {
		t.Errorf("FIFO read released bytes: %q", got)
	}
	requireStateReadCategory(t, readErr, StateFileReadErrorUnsafeObjectOrIO)
	var typed *StateFileReadError
	if !errors.As(readErr, &typed) || typed.Operation != "stat-final" || typed.Cause != nil {
		t.Errorf("FIFO refusal=%v, want a successful native stat followed by type rejection", readErr)
	}
	// The existing observer performs real Fstat and Close operations. Both
	// the final FIFO and retained parent must have one successful close.
	faults.check(t, 2, 1)
}

func TestReadStateFileBeneathRootNoFollowPOSIXSecurityMatrix(t *testing.T) {
	t.Run("root-symlink", func(t *testing.T) {
		outside := t.TempDir()
		if err := os.Mkdir(filepath.Join(outside, "pins"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(outside, "pins", "baseline.json"), []byte(`{}`), 0o600); err != nil {
			t.Fatal(err)
		}
		root := filepath.Join(t.TempDir(), "root-link")
		if err := os.Symlink(outside, root); err != nil {
			t.Fatal(err)
		}
		_, err := ReadStateFileBeneathRootNoFollow(context.Background(), root, []string{"pins", "baseline.json"}, stateReadDigest([]byte(`{}`)))
		requireStateReadCategory(t, err, StateFileReadErrorUnsafeObjectOrIO)
	})

	t.Run("intermediate-symlink", func(t *testing.T) {
		root := t.TempDir()
		outside := t.TempDir()
		if err := os.WriteFile(filepath.Join(outside, "baseline.json"), []byte(`{}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(root, "pins")); err != nil {
			t.Fatal(err)
		}
		_, err := ReadStateFileBeneathRootNoFollow(context.Background(), root, []string{"pins", "baseline.json"}, stateReadDigest([]byte(`{}`)))
		requireStateReadCategory(t, err, StateFileReadErrorUnsafeObjectOrIO)
	})

	t.Run("final-symlink", func(t *testing.T) {
		root := t.TempDir()
		outside := filepath.Join(t.TempDir(), "outside.json")
		if err := os.WriteFile(outside, []byte(`{}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(root, "baseline.json")); err != nil {
			t.Fatal(err)
		}
		_, err := ReadStateFileBeneathRootNoFollow(context.Background(), root, []string{"baseline.json"}, stateReadDigest([]byte(`{}`)))
		requireStateReadCategory(t, err, StateFileReadErrorUnsafeObjectOrIO)
	})

	t.Run("directory-as-final", func(t *testing.T) {
		root := t.TempDir()
		if err := os.Mkdir(filepath.Join(root, "directory-final"), 0o700); err != nil {
			t.Fatal(err)
		}
		_, err := ReadStateFileBeneathRootNoFollow(context.Background(), root, []string{"directory-final"}, stateReadDigest(nil))
		requireStateReadCategory(t, err, StateFileReadErrorUnsafeObjectOrIO)
	})

	t.Run("cancellation", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := ReadStateFileBeneathRootNoFollow(ctx, t.TempDir(), []string{"missing.json"}, stateReadDigest(nil))
		requireStateReadCategory(t, err, StateFileReadErrorCanceled)
	})

	t.Run("mid-read-cancellation", func(t *testing.T) {
		root := t.TempDir()
		payload := bytes.Repeat([]byte("x"), stateReadChunkSize+1)
		if err := os.WriteFile(filepath.Join(root, "baseline.json"), payload, 0o600); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		triggered := false
		_, err := readStateFileBeneathRootNoFollow(ctx, root, []string{"baseline.json"}, stateReadDigest(payload), func(event stateReadBeneathRootStep) error {
			if event.Event == stateReadBeneathRootBeforeRead && !triggered {
				triggered = true
				cancel()
			}
			return nil
		})
		if !triggered {
			t.Fatal("mid-read cancellation seam did not run")
		}
		requireStateReadCategory(t, err, StateFileReadErrorCanceled)
	})

	t.Run("injected-step-preserves-cause", func(t *testing.T) {
		root := t.TempDir()
		payload := []byte(`{}`)
		if err := os.WriteFile(filepath.Join(root, "baseline.json"), payload, 0o600); err != nil {
			t.Fatal(err)
		}
		sentinel := errors.New("injected reader step failure")
		_, err := readStateFileBeneathRootNoFollow(context.Background(), root, []string{"baseline.json"}, stateReadDigest(payload), func(stateReadBeneathRootStep) error {
			return sentinel
		})
		requireStateReadCategory(t, err, StateFileReadErrorUnsafeObjectOrIO)
		if !errors.Is(err, sentinel) {
			t.Fatalf("injected failure lost its cause: %v", err)
		}
	})

	t.Run("checksum-mismatch", func(t *testing.T) {
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, "baseline.json"), []byte(`{"actual":true}`), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := ReadStateFileBeneathRootNoFollow(context.Background(), root, []string{"baseline.json"}, stateReadDigest([]byte(`{"expected":true}`)))
		requireStateReadCategory(t, err, StateFileReadErrorChecksumMismatch)
	})

	t.Run("oversize", func(t *testing.T) {
		root := t.TempDir()
		payload := bytes.Repeat([]byte("x"), maxStateFileBytes+1)
		if err := os.WriteFile(filepath.Join(root, "baseline.json"), payload, 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := ReadStateFileBeneathRootNoFollow(context.Background(), root, []string{"baseline.json"}, stateReadDigest(payload))
		requireStateReadCategory(t, err, StateFileReadErrorTooLarge)
	})

	t.Run("component-swap", func(t *testing.T) {
		root := t.TempDir()
		pins := filepath.Join(root, "pins")
		if err := os.Mkdir(pins, 0o700); err != nil {
			t.Fatal(err)
		}
		outside := t.TempDir()
		if err := os.WriteFile(filepath.Join(outside, "baseline.json"), []byte(`{}`), 0o600); err != nil {
			t.Fatal(err)
		}
		swapped := false
		_, err := readStateFileBeneathRootNoFollow(context.Background(), root, []string{"pins", "baseline.json"}, stateReadDigest([]byte(`{}`)), func(event stateReadBeneathRootStep) error {
			if event.Event != stateReadBeneathRootBeforeComponentOpen || event.Component != "pins" || swapped {
				return nil
			}
			swapped = true
			if err := os.Rename(pins, filepath.Join(root, "pins-old")); err != nil {
				return err
			}
			return os.Symlink(outside, pins)
		})
		if !swapped {
			t.Fatal("component-swap hook did not run")
		}
		requireStateReadCategory(t, err, StateFileReadErrorUnsafeObjectOrIO)
	})

	t.Run("growth-at-cap-uses-one-byte-sentinel", func(t *testing.T) {
		root := t.TempDir()
		path := filepath.Join(root, "baseline.json")
		payload := bytes.Repeat([]byte("x"), maxStateFileBytes)
		if err := os.WriteFile(path, payload, 0o600); err != nil {
			t.Fatal(err)
		}
		grew := false
		sawSentinel := false
		var requests []int
		_, err := readStateFileBeneathRootNoFollow(context.Background(), root, []string{"baseline.json"}, stateReadDigest(payload), func(event stateReadBeneathRootStep) error {
			if event.Event != stateReadBeneathRootBeforeRead {
				return nil
			}
			requests = append(requests, event.Requested)
			if event.Requested == 1 {
				sawSentinel = true
			}
			if grew {
				return nil
			}
			grew = true
			return os.WriteFile(path, append(payload, 'y'), 0o600)
		})
		requireStateReadCategory(t, err, StateFileReadErrorTooLarge)
		if !grew || !sawSentinel {
			t.Fatalf("growth=%v sentinel=%v, want a bounded one-byte over-cap read", grew, sawSentinel)
		}
		for _, requested := range requests {
			if requested <= 0 || requested > stateReadChunkSize {
				t.Fatalf("read request=%d, want 1..%d", requested, stateReadChunkSize)
			}
		}
	})
}

func TestReadStateFileBeneathRootNoFollowPOSIXClosesDescriptorsOnEveryReturn(t *testing.T) {
	for _, test := range []struct {
		name             string
		expected         []byte
		checksumMismatch bool
	}{
		{name: "success", expected: []byte(`{"ok":true}`)},
		{name: "checksum-failure", expected: []byte(`{"other":true}`), checksumMismatch: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "baseline.json")
			payload := []byte(`{"ok":true}`)
			if err := os.WriteFile(path, payload, 0o600); err != nil {
				t.Fatal(err)
			}
			faults := &stateReadNativeFaults{}
			got, err := readStateBeneathRootWithNativeFaults(context.Background(), root, []string{"baseline.json"}, stateReadBeneathRootPolicy{
				maxBytes: maxStateFileBytes, expectedSHA256: stateReadDigest(test.expected),
			}, nil, faults)
			faults.check(t, 2, 1)
			if test.checksumMismatch {
				if got != nil {
					t.Errorf("checksum mismatch released bytes: %q", got)
				}
				requireStateReadCategory(t, err, StateFileReadErrorChecksumMismatch)
			} else if err != nil || !bytes.Equal(got, payload) {
				t.Errorf("verified read = %q, %v; want %q, nil", got, err, payload)
			}
		})
	}
}

func TestReadClientConfigBackupBeneathRootNoFollowPOSIXRejectsGrowthAfterStat(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "backup.json")
	payload := bytes.Repeat([]byte("x"), MaxClientConfigBackupBytes)
	if err := os.WriteFile(path, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	grew := false
	sawSentinel := false
	_, err := readStateFileBeneathRootNoFollowWithPolicy(context.Background(), root, []string{"backup.json"}, stateReadBeneathRootPolicy{
		maxBytes: MaxClientConfigBackupBytes, allowEmptyExpectedSHA256: true,
	}, func(event stateReadBeneathRootStep) error {
		if event.Event != stateReadBeneathRootBeforeRead {
			return nil
		}
		if event.Requested == 1 {
			sawSentinel = true
		}
		if grew {
			return nil
		}
		grew = true
		return os.WriteFile(path, append(payload, 'y'), 0o600)
	})
	requireStateReadCategory(t, err, StateFileReadErrorTooLarge)
	if !grew || !sawSentinel {
		t.Fatalf("growth=%v sentinel=%v, want a bounded one-byte over-cap read", grew, sawSentinel)
	}
}
