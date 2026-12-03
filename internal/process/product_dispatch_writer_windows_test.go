package process

import (
	"context"
	"errors"
	"io"
	"os"
	"strconv"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestProductDispatchWriterRefusesInvalidAdvertisement(t *testing.T) {
	for _, s := range []string{"", "0", "+12", " 12", "012", "0x12", "18446744073709551616", "18446744073709551615", "4294967295", strconv.FormatUint(uint64(os.Stdout.Fd()), 10)} {
		t.Run(s, func(t *testing.T) {
			t.Setenv(ProductDispatchHandleEnv, s)
			f, err := TakeInheritedProductDispatchWriter()
			if f != nil || err == nil {
				t.Fatalf("expected refusal, got %v %v", f, err)
			}
			if _, exists := os.LookupEnv(ProductDispatchHandleEnv); exists {
				t.Fatal("environment key not consumed on refusal")
			}
			if f, err := TakeInheritedProductDispatchWriter(); f != nil || err != nil {
				t.Fatalf("absent key: %v %v", f, err)
			}
		})
	}
}

func TestProductDispatchWriterRoundTrip(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	self := windows.CurrentProcess()
	var h windows.Handle
	if err := windows.DuplicateHandle(self, windows.Handle(w.Fd()), self, &h, 0, true, windows.DUPLICATE_SAME_ACCESS); err != nil {
		t.Fatal(err)
	}
	t.Setenv(ProductDispatchHandleEnv, strconv.FormatUint(uint64(h), 10))
	writer, err := TakeInheritedProductDispatchWriter()
	if err != nil {
		_ = windows.CloseHandle(h)
		t.Fatal(err)
	}
	defer writer.Close()
	if _, exists := os.LookupEnv(ProductDispatchHandleEnv); exists {
		t.Fatal("environment key retained")
	}
	var flags uint32
	if err := productDispatchHandleInformation(h, &flags); err != nil || flags&windows.HANDLE_FLAG_INHERIT != 0 {
		t.Fatalf("inherit flag: %v %v", flags, err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := SendProductDispatchFrame(ctx, writer, ContainedRootIdentity{Known: true, PID: 123, NativeBirthFILETIME: 456}); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(writer.Close(), os.ErrClosed) {
		t.Fatal("writer not consumed")
	}
	got, err := ReceiveProductDispatchFrame(ctx, r)
	if got != (ProductDispatchIdentity{PID: 123, NativeBirthFILETIME: 456}) || err != nil {
		t.Fatalf("got %v %v", got, err)
	}
}

func TestProductDispatchWriterRejectsBeforeWriting(t *testing.T) {
	t.Run("unbounded", func(t *testing.T) {
		testProductDispatchWriterRefusal(t, context.Background(), errProductDispatchDeadlineRequired)
	})
	t.Run("canceled", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		cancel()
		testProductDispatchWriterRefusal(t, ctx, context.Canceled)
	})
}
func testProductDispatchWriterRefusal(t *testing.T, ctx context.Context, want error) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	if err := SendProductDispatchFrame(ctx, w, ContainedRootIdentity{Known: true, PID: 123, NativeBirthFILETIME: 456}); !errors.Is(err, want) {
		t.Fatalf("got %v, want %v", err, want)
	}
	if !errors.Is(w.Close(), os.ErrClosed) {
		t.Fatal("writer not consumed after refusal")
	}
	var b [1]byte
	if n, err := r.Read(b[:]); n != 0 || err != io.EOF {
		t.Fatalf("write after refusal: %v %v", n, err)
	}
}

func TestProductDispatchWriterRefusesNonPipeWithoutClosing(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "not-a-pipe-")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	self := windows.CurrentProcess()
	var h windows.Handle
	if err := windows.DuplicateHandle(self, windows.Handle(f.Fd()), self, &h, 0, true, windows.DUPLICATE_SAME_ACCESS); err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)
	t.Setenv(ProductDispatchHandleEnv, strconv.FormatUint(uint64(h), 10))
	if got, err := TakeInheritedProductDispatchWriter(); got != nil || err == nil {
		t.Fatalf("expected refusal, got %v %v", got, err)
	}
	var flags uint32
	if err := productDispatchHandleInformation(h, &flags); err != nil || flags&windows.HANDLE_FLAG_INHERIT == 0 {
		t.Fatalf("unowned file altered: %v %v", flags, err)
	}
}

func TestProductDispatchWriterBrokenPipe(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := SendProductDispatchFrame(ctx, w, ContainedRootIdentity{Known: true, PID: 123, NativeBirthFILETIME: 456}); err == nil {
		t.Fatal("write to closed reader succeeded")
	}
	if !errors.Is(w.Close(), os.ErrClosed) {
		t.Fatal("writer not consumed")
	}
}

func TestProductDispatchWriterDeadlineUnblocksNativeWrite(t *testing.T) {
	const capacity = 4096
	var r, w windows.Handle
	if err := windows.CreatePipe(&r, &w, nil, capacity); err != nil {
		t.Fatal(err)
	}
	reader, writer := os.NewFile(uintptr(r), "dispatch-fill-read"), os.NewFile(uintptr(w), "dispatch-fill-write")
	defer reader.Close()
	defer writer.Close()
	// Keep the reader open and idle until the watchdog. A successful send
	// would mean the fixture had capacity and did not exercise blocking I/O.
	watchdog := time.AfterFunc(2*time.Second, func() { _ = reader.Close() })
	defer watchdog.Stop()
	var fill [capacity]byte
	if n, err := writer.Write(fill[:]); n != len(fill) || err != nil {
		t.Fatalf("prime pipe: %d %v", n, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	before := time.Now()
	err := SendProductDispatchFrame(ctx, writer, ContainedRootIdentity{Known: true, PID: 123, NativeBirthFILETIME: 456})
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(before) > time.Second {
		t.Fatalf("blocked write did not cancel within budget: %v in %v", err, time.Since(before))
	}
	if !errors.Is(writer.Close(), os.ErrClosed) {
		t.Fatal("writer not consumed after deadline")
	}
}
