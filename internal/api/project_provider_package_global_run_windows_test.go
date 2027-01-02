//go:build windows

package api

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
)

func makeProviderCaptureFixture(t *testing.T) *globalProjectProviderRun {
	t.Helper()
	ctx := context.Background()
	root := hardenedTempDir(t)
	run := &globalProjectProviderRun{}
	if err := run.openCaptureRoot(ctx, root); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, resource := range run.recorder.resources {
			if resource.view.Acquired && !resource.view.CloseAttempted {
				if err := run.recorder.closeResource(resource.view.Slot); err != nil {
					t.Errorf("fixture close %s: %v", resource.view.Slot, err)
				}
			}
		}
	})
	if err := run.createFiles(ctx, root); err != nil {
		t.Fatal(err)
	}
	for _, capture := range []*os.File{run.stdout, run.stderr} {
		if _, err := capture.WriteString("capture output"); err != nil {
			t.Fatal(err)
		}
	}
	if err := run.receiveOutputs(ctx); err != nil {
		t.Fatal(err)
	}
	return run
}

type providerCaptureReadbackCancelContext struct {
	context.Context
	run    *globalProjectProviderRun
	cancel context.CancelFunc
}

func (c providerCaptureReadbackCancelContext) Err() error {
	for _, resource := range c.run.recorder.resources {
		if strings.HasPrefix(resource.view.Slot, "npm-temp-stdout-readback") &&
			resource.view.Acquired && !resource.view.CloseAttempted {
			c.cancel()
			break
		}
	}
	return c.Context.Err()
}

func TestProjectProviderCaptureRetentionResumesAfterCancellation(t *testing.T) {
	for _, cancelDuringReadback := range []bool{false, true} {
		name := "before preservation"
		if cancelDuringReadback {
			name = "during digest readback"
		}
		t.Run(name, func(t *testing.T) {
			run := makeProviderCaptureFixture(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if cancelDuringReadback {
				ctx = providerCaptureReadbackCancelContext{ctx, run, cancel}
			} else {
				cancel()
			}

			if err := run.preserveCapturedOutputs(ctx); !errors.Is(err, context.Canceled) {
				t.Fatalf("first preservation returned %v, want cancellation", err)
			}
			if run.recorder.resource("npm-temp-root").view.CloseAttempted || run.preserved {
				t.Error("cancellation finalized the capture root")
			}
			readbackClosed := false
			for _, resource := range run.recorder.resources {
				if strings.HasPrefix(resource.view.Slot, "npm-temp-stdout-readback") && resource.view.Acquired {
					readbackClosed = resource.view.Closed
				}
			}
			if run.recorder.resource("npm-temp-stdout").view.Closed != cancelDuringReadback ||
				run.recorder.resource("npm-temp-stderr").view.Closed != cancelDuringReadback ||
				readbackClosed != cancelDuringReadback {
				t.Error("cancellation did not settle exactly the handles it had entered")
			}
			if err := run.preserveCapturedOutputs(context.Background()); err != nil {
				t.Fatalf("retry preservation: %v", err)
			}
			if !run.preserved || run.settlement == nil || !run.settlement.view.OwnedResourcesComplete ||
				!run.settlement.view.BorrowedResourcesComplete {
				t.Fatal("resume did not verify and settle the captures")
			}

			for _, capture := range []*os.File{run.stdout, run.stderr} {
				data, err := os.ReadFile(capture.Name())
				if err != nil || string(data) != "capture output" {
					t.Fatalf("retained capture: bytes=%q error=%v", data, err)
				}
			}
			settlement := run.settlement
			if err := run.preserveCapturedOutputs(context.Background()); err != nil || run.settlement != settlement {
				t.Fatalf("completed preservation was replayed: %v", err)
			}
		})
	}
}

func TestProjectProviderCaptureRetentionKeepsReadbackFailure(t *testing.T) {
	run := makeProviderCaptureFixture(t)
	if _, err := run.stdout.WriteAt([]byte("changed output"), 0); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	err := run.preserveCapturedOutputs(ctx)
	if err == nil || !strings.Contains(err.Error(), "PROJECT_PROVIDER_STREAM_READBACK_MISMATCH") {
		t.Fatalf("first preservation returned %v, want native readback mismatch", err)
	}
	if run.preserved || run.settlement == nil || !run.settlement.view.OwnedResourcesComplete {
		t.Fatal("readback mismatch did not close the original and readback handles")
	}
	if repeated := run.preserveCapturedOutputs(ctx); repeated != err {
		t.Fatalf("readback failure was replaced on retry: %v", repeated)
	}
}
