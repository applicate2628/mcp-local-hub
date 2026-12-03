package process

import (
	"bytes"
	"context"
	"errors"
	"os"
	"testing"
	"time"
)

func TestReceiveProductDispatchFrameRequiresOneFrameAndEOF(t *testing.T) {
	frame, err := EncodeProductDispatchFrame(ContainedRootIdentity{PID: 712, NativeBirthFILETIME: 983, Known: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		wire  []byte
		valid bool
	}{
		{"valid", frame[:], true},
		{"missing", nil, false},
		{"truncated", frame[:len(frame)-1], false},
		{"malformed", make([]byte, len(frame)), false},
		{"duplicate", bytes.Repeat(frame[:], 2), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reader, writer, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = reader.Close(); _ = writer.Close() })
			if len(tc.wire) > 0 {
				if _, err := writer.Write(tc.wire); err != nil {
					t.Fatal(err)
				}
			}
			if err := writer.Close(); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			got, err := ReceiveProductDispatchFrame(ctx, reader)
			if tc.valid {
				if err != nil || got != (ProductDispatchIdentity{PID: 712, NativeBirthFILETIME: 983}) {
					t.Fatalf("identity=%+v, err=%v", got, err)
				}
			} else if !errors.Is(err, errInvalidProductDispatchFrame) || got != (ProductDispatchIdentity{}) {
				t.Fatalf("invalid frame returned identity=%+v, err=%v", got, err)
			}
			assertProductDispatchReaderClosed(t, reader)
		})
	}
}

func TestReceiveProductDispatchFrameClosesOnPreflightRefusal(t *testing.T) {
	for _, name := range []string{"nil context", "unbounded", "pre-canceled"} {
		t.Run(name, func(t *testing.T) {
			reader, writer, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = reader.Close(); _ = writer.Close() })
			frame, err := EncodeProductDispatchFrame(ContainedRootIdentity{PID: 712, NativeBirthFILETIME: 983, Known: true})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := writer.Write(frame[:]); err != nil {
				t.Fatal(err)
			}
			if err := writer.Close(); err != nil {
				t.Fatal(err)
			}
			var ctx context.Context
			want := errProductDispatchDeadlineRequired
			switch name {
			case "unbounded":
				ctx = context.Background()
			case "pre-canceled":
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(t.Context(), time.Second)
				cancel()
				want = context.Canceled
			}
			got, err := ReceiveProductDispatchFrame(ctx, reader)
			if !errors.Is(err, want) || got != (ProductDispatchIdentity{}) {
				t.Fatalf("preflight returned identity=%+v, err=%v; want %v", got, err, want)
			}
			assertProductDispatchReaderClosed(t, reader)
		})
	}
}

func TestReceiveProductDispatchFrameInterruptsOpenPipe(t *testing.T) {
	for _, name := range []string{"canceled while waiting for EOF", "deadline without bytes"} {
		t.Run(name, func(t *testing.T) {
			reader, writer, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = reader.Close(); _ = writer.Close() })

			deadline := 100 * time.Millisecond
			if name == "canceled while waiting for EOF" {
				deadline = 5 * time.Second
			}
			ctx, cancel := context.WithTimeout(t.Context(), deadline)
			defer cancel()
			type result struct {
				identity ProductDispatchIdentity
				err      error
			}
			done := make(chan result, 1)
			go func() {
				identity, err := ReceiveProductDispatchFrame(ctx, reader)
				done <- result{identity, err}
			}()
			want := context.DeadlineExceeded
			if name == "canceled while waiting for EOF" {
				frame, err := EncodeProductDispatchFrame(ContainedRootIdentity{PID: 712, NativeBirthFILETIME: 983, Known: true})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := writer.Write(frame[:]); err != nil {
					t.Fatal(err)
				}
				select {
				case got := <-done:
					t.Fatalf("receiver returned before EOF: %+v", got)
				case <-time.After(50 * time.Millisecond):
				}
				cancel()
				want = context.Canceled
			}
			select {
			case got := <-done:
				if !errors.Is(got.err, want) || got.identity != (ProductDispatchIdentity{}) {
					t.Fatalf("interruption returned %+v, want %v", got, want)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("receiver still blocked with writer open after interruption")
			}
			assertProductDispatchReaderClosed(t, reader)
			if err := writer.Close(); err != nil {
				t.Fatalf("receiver closed writer: %v", err)
			}
		})
	}
}

func assertProductDispatchReaderClosed(t *testing.T, reader *os.File) {
	t.Helper()
	if err := reader.Close(); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("transferred reader still available: %v", err)
	}
}
