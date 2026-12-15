package perftools

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPerfCaptureExitIsNotCancellation(t *testing.T) {
	image, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	env := os.Environ()
	run := func(args ...string) (*captureResult, error) {
		return runCaptureLimitedWithEnv(ctx, image, "", args, 1024, 1024, env)
	}
	result, err := run(versionProbeHelperSelector, "--", "exit-error")
	if err != nil || result == nil || result.ExitCode != 7 || !strings.Contains(string(result.Stdout), "plausible") {
		t.Fatalf("normal analyzer diagnostics were lost: %+v, %v", result, err)
	}

	ready := filepath.Join(t.TempDir(), "ready")
	type outcome struct {
		result *captureResult
		err    error
	}
	done := make(chan outcome, 1)
	go func() {
		result, err := run(versionProbeHelperSelector, "--", "wait", ready)
		done <- outcome{result, err}
	}()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		if bytes, err := os.ReadFile(ready); err == nil && string(bytes) == "ready" {
			break
		}
		select {
		case got := <-done:
			t.Fatalf("helper exited before readiness: %+v", got)
		case <-ctx.Done():
			t.Fatal("helper never reached readiness")
		case <-tick.C:
		}
	}
	cancel()
	select {
	case got := <-done:
		if got.result != nil || !errors.Is(got.err, context.Canceled) {
			t.Fatalf("canceled analyzer was reported as ordinary diagnostics: %+v, %v", got.result, got.err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("canceled capture did not settle")
	}
}

const perfPipeFixtureSelector = "-test.run=^TestPerfCapturePipeFixture$"

func TestPerfCapturePipeFixture(t *testing.T) {
	if len(os.Args) != 4 || os.Args[1] != perfPipeFixtureSelector || os.Args[2] != "--" {
		return
	}
	switch os.Args[3] {
	case "root", "root-reports-diagnostics", "root-retains-stderr":
		cmd := exec.Command(os.Args[0], perfPipeFixtureSelector, "--", "finite-holder")
		if os.Args[3] == "root-retains-stderr" {
			cmd.Stderr = os.Stderr
		} else {
			cmd.Stdout = os.Stdout
		}
		if err := cmd.Start(); err != nil {
			os.Exit(4)
		}
		if err := cmd.Process.Release(); err != nil {
			os.Exit(5)
		}
		if os.Args[3] != "root" {
			os.Exit(7)
		}
		os.Exit(0)
	case "finite-holder":
		time.Sleep(3500 * time.Millisecond)
		os.Exit(0)
	default:
		os.Exit(2)
	}
}

func TestPerfCaptureRetainedPipeIsNotComplete(t *testing.T) {
	image, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	for _, mode := range []string{"root", "root-reports-diagnostics", "root-retains-stderr"} {
		t.Run(mode, func(t *testing.T) {
			got, err := runCaptureLimitedWithEnv(ctx, image, "", []string{perfPipeFixtureSelector, "--", mode}, 1024, 1024, os.Environ())
			if got != nil || !errors.Is(err, exec.ErrWaitDelay) {
				t.Fatalf("analyzer root exit was confused with complete output: %+v, %v", got, err)
			}
		})
	}
}

func TestPerfCaptureSeparatesWaitFromContext(t *testing.T) {
	waitErr := &exec.ExitError{}
	if got := toolWaitOutcome(waitErr, false, context.Canceled); got != waitErr {
		t.Fatalf("later cancellation replaced ordinary diagnostics: %v", got)
	}
	if got := toolWaitOutcome(waitErr, true, context.Canceled); !errors.Is(got, context.Canceled) {
		t.Fatalf("acknowledged cancellation was lost: %v", got)
	}
	if got := toolWaitOutcome(nil, true, context.Canceled); got != nil {
		t.Fatalf("success was replaced by cancellation: %v", got)
	}
}
