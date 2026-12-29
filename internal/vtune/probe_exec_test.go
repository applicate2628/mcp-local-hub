package vtune

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mcp-local-hub/internal/process"
)

func TestCapabilityProbeFixture(t *testing.T) {
	switch os.Getenv("MCPHUB_TEST_VTUNE_CAPABILITY_MODE") {
	case "wait":
		fmt.Println("fixture VTune header")
		if err := os.WriteFile(os.Getenv("MCPHUB_TEST_VTUNE_CAPABILITY_READY"), nil, 0600); err != nil {
			os.Exit(2)
		}
		time.Sleep(15 * time.Second)
		os.Exit(3)
	case "too-much":
		fmt.Print(strings.Repeat("X", vtuneOutputCap+1))
		os.Exit(0)
	case "ok":
		fmt.Println("fixture VTune version")
		os.Exit(0)
	case "failure":
		fmt.Println("fixture failure details")
		os.Exit(4)
	}
}

func TestCapabilityProbeCancellationAndCapture(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// The empty explicit oneAPI root prevents invoking any vendor script.
	t.Setenv("ONEAPI_ROOT", t.TempDir())
	const flag = "-test.run=^TestCapabilityProbeFixture$"
	ready := filepath.Join(t.TempDir(), "ready")
	t.Setenv("MCPHUB_TEST_VTUNE_CAPABILITY_READY", ready)
	t.Setenv("MCPHUB_TEST_VTUNE_CAPABILITY_MODE", "wait")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := runCapabilityProbe(ctx, executable, flag)
		done <- err
	}()
	readyCtx, cancelReady := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancelReady()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("probe exited before ready: %v", err)
		case <-readyCtx.Done():
			cancel()
			<-done
			t.Fatal("fixture did not start")
		case <-ticker.C:
		}
	}
	cancel()
	err = <-done
	var contained *process.ContainedRunError
	if !errors.Is(err, context.Canceled) || !errors.As(err, &contained) || contained.CleanupCause != nil {
		t.Fatalf("canceled probe did not settle successfully: %#v", err)
	}

	t.Setenv("MCPHUB_TEST_VTUNE_CAPABILITY_MODE", "too-much")
	if out, err := runCapabilityProbe(t.Context(), executable, flag); len(out) != 0 || !errors.Is(err, process.ErrContainedOutputLimit) {
		t.Fatalf("oversized output retained %d bytes, err=%v", len(out), err)
	}
	t.Setenv("MCPHUB_TEST_VTUNE_CAPABILITY_MODE", "failure")
	if out, err := runCapabilityProbe(t.Context(), executable, flag); err == nil || strings.TrimSpace(string(out)) != "fixture failure details" {
		t.Fatalf("nonzero exit gave %q, err=%v", out, err)
	}
	t.Setenv("MCPHUB_TEST_VTUNE_CAPABILITY_MODE", "ok")
	if out, err := runCapabilityProbe(t.Context(), executable, flag); err != nil || strings.TrimSpace(string(out)) != "fixture VTune version" {
		t.Fatalf("next probe decoded %q, err=%v", out, err)
	}
}

func TestCapabilityProbeWaitsForSlowPreparationBeforeStartingCommandBudget(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	callerDeadline, _ := ctx.Deadline()
	started := make(chan time.Time, 1)
	resume := make(chan struct{})
	type outcome struct {
		out []byte
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		const flag = "-test.run=^TestCapabilityProbeFixture$"
		out, err := runCapabilityProbeWithEnv(ctx, executable, flag, func(preparation context.Context) []string {
			deadline, _ := preparation.Deadline()
			started <- deadline
			select {
			case <-resume:
				return append(os.Environ(), "MCPHUB_TEST_VTUNE_CAPABILITY_MODE=ok")
			case <-preparation.Done():
				return nil
			}
		})
		done <- outcome{out, err}
	}()
	var preparationDeadline time.Time
	select {
	case preparationDeadline = <-started:
	case <-ctx.Done():
		t.Fatal("probe never started environment preparation")
	}
	close(resume)
	result := <-done
	if !preparationDeadline.Equal(callerDeadline) {
		t.Fatalf("preparation deadline was shortened by %v", callerDeadline.Sub(preparationDeadline))
	}
	if result.err != nil || strings.TrimSpace(string(result.out)) != "fixture VTune version" {
		t.Fatalf("post-preparation probe decoded %q, err=%v", result.out, result.err)
	}
}

func TestCapabilityProbeCancellationDuringPreparationStopsBeforeLaunch(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ready := filepath.Join(t.TempDir(), "ready")
	const flag = "-test.run=^TestCapabilityProbeFixture$"
	_, err = runCapabilityProbeWithEnv(ctx, executable, flag, func(preparation context.Context) []string {
		cancel()
		if !errors.Is(preparation.Err(), context.Canceled) {
			t.Fatalf("preparation context did not inherit cancellation: %v", preparation.Err())
		}
		return append(os.Environ(), "MCPHUB_TEST_VTUNE_CAPABILITY_MODE=wait", "MCPHUB_TEST_VTUNE_CAPABILITY_READY="+ready)
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled preparation returned %v", err)
	}
	if _, err := os.Stat(ready); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("probe started after preparation cancellation, readiness file: %v", err)
	}
}
