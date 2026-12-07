//go:build windows

package api

import (
	"context"
	"errors"
	"math"
	"net"
	"os"
	"testing"
	"time"

	"mcp-local-hub/internal/process"
)

func TestOriginalTCPRowsNativeFiniteDeadline(t *testing.T) {
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := listener.Close(); err != nil {
			t.Error(err)
		}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second+time.Nanosecond)
	defer cancel()
	o, err := ObserveOriginalLoopbackTCPRowsObserved(ctx)
	if errors.Is(err, process.ErrInvalidCleanupTimeout) && o != nil {
		t.Fatalf("finite scanner cleanup refused: start_attempted=%t stage=%s: %v (matched %v)", o.receipt.StartAttempted, o.receipt.Stage, err, process.ErrInvalidCleanupTimeout)
	}
	if err != nil || o == nil {
		t.Fatal("original scanner", err)
	}
	r := o.receipt
	if !r.StartAttempted || !r.RootIdentity.Known || r.RootIdentity.PID <= 0 || r.RootIdentity.NativeBirthFILETIME == 0 ||
		!r.RootWaitKnown || r.RootExitCode != 0 || !r.NativeSettlement.Complete() || !r.IOSettlement.Complete() ||
		!r.IOSettlement.Stdout.EOF || !r.IOSettlement.Stderr.EOF || r.IOSettlement.Stdout.Bytes <= 0 {
		t.Fatal("missing original scanner process, exit, or stream settlement")
	}
	rows, err := o.Rows(ctx)
	if err != nil {
		t.Fatal(err)
	}
	port := uint16(listener.Addr().(*net.TCPAddr).Port)
	for _, row := range rows {
		if row.State == "LISTENING" && row.LocalHost == "127.0.0.1" && row.LocalPort == port && row.PID == uint32(os.Getpid()) {
			t.Logf("original scanner exit=%d native and I/O settled, both streams reached EOF, owned listener observed", r.RootExitCode)
			return
		}
	}
	t.Fatal("scanner missed the test process's original live loopback listener")
}

func TestOriginalTCPRowsNativeDeadlineRefusals(t *testing.T) {
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	for _, tc := range []struct {
		name string
		ctx  context.Context
		want string
	}{
		{"canceled", canceled, "ORIGINAL_TCP_QUERY_CONTEXT_INVALID"},
		{"no-deadline", context.Background(), "ORIGINAL_TCP_QUERY_DEADLINE_REQUIRED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o, err := ObserveOriginalLoopbackTCPRowsObserved(tc.ctx)
			if o != nil || err == nil || err.Error() != tc.want {
				t.Fatal("invalid context reached scanner acquisition", err)
			}
		})
	}
	t.Run("outside-native-range", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Duration(math.MaxUint32)*time.Millisecond+time.Minute)
		defer cancel()
		o, err := ObserveOriginalLoopbackTCPRowsObserved(ctx)
		if !errors.Is(err, process.ErrInvalidCleanupTimeout) || o == nil || o.receipt.Stage != process.ContainedStageValidate ||
			o.receipt.StartAttempted || o.receipt.RootIdentity.Known || o.receipt.IOSettlement.Stdout.WorkerStarted || o.ReceiptSHA256() != "" {
			t.Fatal("unrepresentable duration lost its original pre-start refusal", err)
		}
	})
}
