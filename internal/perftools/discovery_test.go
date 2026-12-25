package perftools

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"testing"
)

func TestVersionProbeCancellationAttribution(t *testing.T) {
	waitErr := errors.New("version command failed")
	tests := []struct {
		name        string
		request     bool
		cancelErr   error
		wantContext bool
	}{
		{name: "late context without cancel"},
		{name: "cancel found command settled", request: true, cancelErr: os.ErrProcessDone},
		{name: "acknowledged cancel", request: true, wantContext: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, stop := context.WithCancel(context.Background())
			defer stop()
			cancels := 0
			cmd := &exec.Cmd{Cancel: func() error {
				cancels++
				return tt.cancelErr
			}}
			out, err := runVersionProbe(ctx, cmd, func() error {
				// The fake's wait result remains the same even if its parent
				// context becomes done before that result is returned.
				completed := waitErr
				stop()
				if tt.request {
					if got := cmd.Cancel(); got != tt.cancelErr {
						t.Fatalf("Cancel returned %v, want %v", got, tt.cancelErr)
					}
				}
				return completed
			})
			if (cancels == 1) != tt.request || cancels > 1 {
				t.Fatalf("Cancel called %d times; requested = %t", cancels, tt.request)
			}
			if out != nil || !errors.Is(err, waitErr) || errors.Is(err, context.Canceled) != tt.wantContext {
				t.Fatalf("result = %q, %v; want wait cause and context cause = %t", out, err, tt.wantContext)
			}
			if !tt.wantContext && err != waitErr {
				t.Fatalf("wait error changed without acknowledgement: %v", err)
			}
		})
	}
}

func TestVersionProbeSharedOutputLimit(t *testing.T) {
	tests := []struct {
		name   string
		stderr string
	}{
		{name: "exact limit succeeds", stderr: "y"},
		{name: "overflow outranks cancel and wait error", stderr: "yz"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, stop := context.WithCancel(context.Background())
			defer stop()
			cmd := &exec.Cmd{Cancel: func() error { return nil }}
			stdout := bytes.Repeat([]byte("x"), versionProbeOutputLimit-1)
			overflow := len(tt.stderr) > 1
			out, err := runVersionProbe(ctx, cmd, func() error {
				if _, err := cmd.Stdout.Write(stdout); err != nil {
					t.Fatal(err)
				}
				_, writeErr := cmd.Stderr.Write([]byte(tt.stderr))
				if overflow {
					if writeErr != errOutputLimitExceeded {
						t.Fatalf("overflow write returned %v", writeErr)
					}
					stop()
					if err := cmd.Cancel(); err != nil {
						t.Fatal(err)
					}
					return errors.New("version command failed")
				}
				return writeErr
			})
			if overflow {
				if out != nil || err != errOutputLimitExceeded {
					t.Fatalf("overflow returned %d bytes, %v", len(out), err)
				}
				return
			}
			if err != nil || !bytes.Equal(out, append(stdout, 'y')) {
				t.Fatalf("exact limit returned %d bytes, %v", len(out), err)
			}
		})
	}
}
