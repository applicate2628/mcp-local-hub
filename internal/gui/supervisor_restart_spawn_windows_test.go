//go:build windows

package gui

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"

	processowner "mcp-local-hub/internal/process"
)

// These integration guards pin GUI command/result mapping around the shared
// internal/process policy owner. The owner-level tests deterministically cover
// required, flagless, minimal, attempt-count, and error-classification paths.

// TestStartDetachedSupervisorTolerant_SuccessReturnsStarted asserts the
// common dev-host path: build()+Start() succeeds, the started cmd is returned,
// and no error surfaces.
func TestStartDetachedSupervisorTolerant_SuccessReturnsStarted(t *testing.T) {
	build := func() *exec.Cmd { return exec.Command("cmd", "/c", "exit", "0") }
	started, err := startDetachedSupervisorTolerant(build, processowner.BreakawayOptional)
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	if started == nil || started.Process == nil {
		t.Fatal("no process started")
	}
	defer func() { _, _ = started.Process.Wait() }()
}

// Inject the first error so the host Job cannot change its classification.
func TestStartDetachedSupervisorTolerant_NonAccessDeniedError_NotRetried(t *testing.T) {
	missing := &os.PathError{Op: "fork/exec", Path: "mcphub-nope.exe", Err: windows.ERROR_PATH_NOT_FOUND}
	var built *exec.Cmd
	builds, starts := 0, 0
	build := func() *exec.Cmd {
		builds++
		built = &exec.Cmd{Path: missing.Path}
		return built
	}
	returned, err := startDetachedSupervisorTolerantWithStart(build, processowner.BreakawayOptional, func(cmd *exec.Cmd) error {
		starts++
		if cmd != built {
			t.Fatal("start received a different command")
		}
		return missing
	})
	if builds != 1 || starts != 1 || returned != built {
		t.Fatalf("builds=%d starts=%d returned built command=%t, want 1, 1, true", builds, starts, returned == built)
	}
	if !errors.Is(err, missing) || !errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
		t.Fatalf("missing original path error: %v", err)
	}
}

// A real Job can deny breakaway before Windows reports the missing executable.
func TestStartDetachedSupervisorTolerant_MissingExecutable(t *testing.T) {
	bad := filepath.Join(t.TempDir(), "missing", "mcphub-nope.exe")
	builds := 0
	var startErrors []error
	build := func() *exec.Cmd {
		if builds != len(startErrors) || (builds > 0 && !errors.Is(startErrors[builds-1], windows.ERROR_ACCESS_DENIED)) {
			t.Fatalf("unexpected rebuild after %d builds and start errors %v", builds, startErrors)
		}
		builds++
		return exec.Command(bad)
	}
	_, err := startDetachedSupervisorTolerantWithStart(build, processowner.BreakawayOptional, func(cmd *exec.Cmd) error {
		startErr := cmd.Start()
		startErrors = append(startErrors, startErr)
		if startErr == nil {
			waitErr := cmd.Wait()
			t.Fatalf("unexpectedly started missing executable, wait error: %v", waitErr)
		}
		return startErr
	})
	if builds != len(startErrors) || builds < 1 || builds > 3 {
		t.Fatalf("builds=%d starts=%d, want one start per permitted attempt", builds, len(startErrors))
	}
	last := startErrors[len(startErrors)-1]
	if !errors.Is(last, windows.ERROR_FILE_NOT_FOUND) && !errors.Is(last, windows.ERROR_PATH_NOT_FOUND) {
		t.Fatalf("expected missing file or path on final attempt, got %v", startErrors)
	}
	if !errors.Is(err, last) {
		t.Fatalf("returned error %v lost final start error %v", err, last)
	}
}

func TestStartDetachedSupervisorTolerant_RequiredAccessDeniedNoFallback(t *testing.T) {
	calls := 0
	build := func() *exec.Cmd { calls++; return exec.Command("cmd", "/c", "exit", "0") }
	starts := 0
	started, err := startDetachedSupervisorTolerantWithStart(build, processowner.BreakawayRequired, func(*exec.Cmd) error {
		starts++
		return windows.ERROR_ACCESS_DENIED
	})
	if started == nil || !errors.Is(err, processowner.ErrWindowsBreakawayRequired) {
		t.Fatalf("started=%v error=%v", started, err)
	}
	if calls != 1 || starts != 1 {
		t.Fatalf("build calls=%d start calls=%d, want exactly one required attempt", calls, starts)
	}
}
