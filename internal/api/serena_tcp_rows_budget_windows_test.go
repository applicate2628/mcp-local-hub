//go:build windows

package api

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"testing"
	"time"

	"mcp-local-hub/internal/process"
)

// Exercise the actual bounded netstat owner; parser fixtures cannot detect
// admission failures before its native process is created.
func TestOriginalTCPRowsObservedSettlesNativeQueryAndFindsOwnedListener(t *testing.T) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen on an OS-assigned loopback port: %v", err)
	}
	t.Cleanup(func() {
		if err := listener.Close(); err != nil {
			t.Errorf("close owned listener: %v", err)
		}
	})
	address, ok := listener.Addr().(*net.TCPAddr)
	if !ok || address.IP.String() != "127.0.0.1" || address.Port < 1 {
		t.Fatalf("unexpected owned listener address: %v", listener.Addr())
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	observation, err := ObserveOriginalLoopbackTCPRowsObserved(ctx)
	if err != nil {
		t.Fatalf("observe original TCP rows: %v; invalid_cleanup_timeout=%t",
			err, errors.Is(err, process.ErrInvalidCleanupTimeout))
	}
	if err := observation.Validate(ctx); err != nil {
		t.Fatalf("validate original TCP observation: %v", err)
	}
	receipt := observation.receipt
	if !receipt.StartAttempted || !receipt.RootIdentity.Known || !receipt.RootWaitKnown ||
		receipt.RootExitCode != 0 || receipt.RootExitError != nil ||
		receipt.PrimaryError != nil || receipt.CleanupError != nil {
		t.Fatalf("query did not complete an original successful wait: %+v", receipt)
	}
	if !receipt.NativeSettlement.Complete() || !receipt.IOSettlement.Complete() {
		t.Fatal("original query native or stream custody did not settle")
	}
	native := receipt.NativeSettlement.Snapshot()
	if native.NoChildKnown || native.RootIdentity != receipt.RootIdentity ||
		!native.MembersExited || !native.AccountingKnown || native.FinalActive != 0 || !native.HandlesClosed {
		t.Fatalf("incomplete original native settlement: %+v", native)
	}
	for _, slot := range []process.ContainedStreamSlot{
		receipt.IOSettlement.Stdin, receipt.IOSettlement.StdoutRead, receipt.IOSettlement.StdoutWrite,
		receipt.IOSettlement.StderrRead, receipt.IOSettlement.StderrWrite,
	} {
		if !slot.Acquired || !slot.CloseAttempted || !slot.Closed || slot.CloseError != nil {
			t.Fatalf("original query stream handle did not close: %+v", slot)
		}
	}
	if !receipt.IOSettlement.Stdout.WorkerStarted || !receipt.IOSettlement.Stderr.WorkerStarted ||
		receipt.IOSettlement.Stdout.Bytes == 0 {
		t.Fatal("query did not produce and settle its original output workers")
	}
	digest, err := tcpObservedReceiptSHA(observation)
	if err != nil || !preparedSerenaDigest(digest) || observation.ReceiptSHA256() != digest {
		t.Fatalf("original TCP receipt digest is not bound to its observation: %v", err)
	}
	rows, err := observation.Rows(ctx)
	if err != nil {
		t.Fatalf("receive original TCP rows: %v", err)
	}
	matches := 0
	for _, row := range rows {
		if row.State == "LISTENING" && row.LocalHost == "127.0.0.1" &&
			int(row.LocalPort) == address.Port && row.PID == uint32(os.Getpid()) {
			matches++
		}
	}
	if matches != 1 {
		t.Fatalf("owned loopback listener matches=%d, want exactly one", matches)
	}
	t.Logf("original query settled: pid=%d, stdout_bytes=%d, stderr_bytes=%d, owned_listener_matches=%d",
		receipt.RootIdentity.PID, receipt.IOSettlement.Stdout.Bytes, receipt.IOSettlement.Stderr.Bytes, matches)
}

func TestOriginalTCPFrameCleanupBudgetUsesWholeMilliseconds(t *testing.T) {
	contained := errors.New("controlled run result")
	for _, tc := range []struct {
		name      string
		remaining time.Duration
		want      time.Duration
	}{
		{"fractional", 12*time.Millisecond + 999*time.Microsecond, 12 * time.Millisecond},
		{"integral", 20 * time.Millisecond, 20 * time.Millisecond},
		{"sub-millisecond", 999 * time.Microsecond, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			end, _ := ctx.Deadline()
			o := &LoopbackTCPRowsObservation{}
			var calls int
			got, err := runOriginalLoopbackTCPFrame(ctx, end, tc.remaining, PreparedSerenaFile{}, o, func(runCtx context.Context, _ *exec.Cmd, opts process.ContainedStreamOptions, _ func(io.Reader) error) (process.ContainedStreamReceiptV1, error) {
				calls++
				if runCtx != ctx || !opts.AbsoluteCleanupDeadline.Equal(end) || opts.CleanupTimeout != tc.want {
					t.Errorf("changed original bound: cleanup=%s absolute=%v context_changed=%t", opts.CleanupTimeout, opts.AbsoluteCleanupDeadline, runCtx != ctx)
				}
				return process.ContainedStreamReceiptV1{}, contained
			})
			if tc.want == 0 {
				if calls != 0 || got.runEntered || !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("sub-millisecond budget entered containment: calls=%d entered=%t err=%v", calls, got.runEntered, err)
				}
			} else if calls != 1 || !got.runEntered || !errors.Is(err, contained) {
				t.Fatalf("whole-millisecond budget lost run result: calls=%d entered=%t err=%v", calls, got.runEntered, err)
			}
		})
	}
}
