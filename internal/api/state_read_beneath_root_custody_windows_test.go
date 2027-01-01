//go:build windows

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"mcp-local-hub/internal/winvolume"
)

func readStateFileBeneathRootWithCustody(
	ctx context.Context,
	root string,
	relativeComponents []string,
	policy stateReadBeneathRootPolicy,
	step stateReadBeneathRootStepFunc,
	custody *stateReadHandleCustody,
	beforeClose stateReadBeforeCloseFunc,
	statFinal func(windows.Handle, *windows.ByHandleFileInformation) error,
) (result []byte, retErr error) {
	// Relative-chain tests count only the operations after the root is held.
	owned := stateReadHandles{custody: custody, beforeClose: func(h *serenaTreeHandle, operation, component string) {
		if operation != "close-root" && beforeClose != nil {
			beforeClose(h, operation, component)
		}
	}}
	return owned.read(ctx, root, relativeComponents, policy, step, winvolume.NeedsLocalDriveRoot(), statFinal)
}

// HANDLE_FLAG_PROTECT_FROM_CLOSE is bit 0x2 in Win32 SetHandleInformation.
// x/sys v0.47.0 has SetHandleInformation but no GetHandleInformation wrapper
// or named protection constant. Keep this probe local to the native fixture.
const stateReadProtectFromClose uint32 = 0x00000002

var stateReadGetHandleInformation = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetHandleInformation")

func stateReadOriginalHandleFlags(h windows.Handle) (uint32, error) {
	var flags uint32
	ok, _, nativeErr := stateReadGetHandleInformation.Call(uintptr(h), uintptr(unsafe.Pointer(&flags)))
	runtime.KeepAlive(&flags)
	if ok == 0 {
		// BOOL failure remains a failure even if the reported native code is 0.
		return 0, fmt.Errorf("GetHandleInformation returned false (native error: %v)", nativeErr)
	}
	return flags, nil
}

// Native acceptance uses a caller-owned native work area. In that mode
// fixtures survive failure and are moved to trash by the external test owner.
func stateReadCustodyTestRoot(t *testing.T) string {
	t.Helper()
	base := os.Getenv("MCPHUB_READER_CUSTODY_FIXTURES")
	if base == "" {
		return t.TempDir()
	}
	if !filepath.IsAbs(base) {
		t.Fatal("MCPHUB_READER_CUSTODY_FIXTURES must be absolute")
	}
	// Explicit native acceptance must exercise the drive walk. Reject an
	// unsupported volume before creating anything or allowing a test skip.
	if _, err := winvolume.ResolveLocalDriveRoot(filepath.VolumeName(base)); err != nil {
		t.Fatalf("MCPHUB_READER_CUSTODY_FIXTURES requires an attested local drive: %v", err)
	}
	if err := os.MkdirAll(base, 0o700); err != nil {
		t.Fatal(err)
	}
	root, err := os.MkdirTemp(base, "go-reader-custody-")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("retained Reader fixture: %s", root)
	return root
}

type stateReadProtectedOriginal struct {
	owner             *serenaTreeHandle
	recoveryAttempted bool
	recoveryError     error
}

// Recovery has separate authority from the Reader: protection was installed on
// this original before its first close. Never alter the Reader's first record.
func (p *stateReadProtectedOriginal) recover() error {
	if p.recoveryAttempted {
		return p.recoveryError
	}
	p.recoveryAttempted = true
	flags, err := stateReadOriginalHandleFlags(p.owner.handle)
	if err != nil {
		p.recoveryError = fmt.Errorf("query protected original: %w", err)
		return p.recoveryError
	}
	if flags&stateReadProtectFromClose == 0 {
		p.recoveryError = errors.New("original protection witness is missing")
		return p.recoveryError
	}
	if err := windows.SetHandleInformation(p.owner.handle, stateReadProtectFromClose, 0); err != nil {
		p.recoveryError = fmt.Errorf("clear original protection: %w", err)
		return p.recoveryError
	}
	p.recoveryError = windows.CloseHandle(p.owner.handle)
	return p.recoveryError
}

type stateReadCloseFixture struct {
	t             *testing.T
	selectClose   func(string, string, int) bool
	calls         []*serenaTreeHandle
	counts        map[*serenaTreeHandle]int
	protected     []*stateReadProtectedOriginal
	setupError    error
	recoveryReady <-chan struct{}
}

func newStateReadCloseFixture(t *testing.T, selectClose func(string, string, int) bool) *stateReadCloseFixture {
	return &stateReadCloseFixture{t: t, selectClose: selectClose, counts: make(map[*serenaTreeHandle]int)}
}

func (f *stateReadCloseFixture) beforeClose(h *serenaTreeHandle, operation, component string) {
	index := len(f.calls)
	f.calls = append(f.calls, h)
	f.counts[h]++
	if !f.selectClose(operation, component, index) {
		return
	}
	if err := windows.SetHandleInformation(h.handle, stateReadProtectFromClose, stateReadProtectFromClose); err != nil {
		// No Fatal/Goexit in this hook: the Reader must reach its close attempt.
		f.setupError = errors.Join(f.setupError, fmt.Errorf("protect original: %w", err))
		return
	}
	p := &stateReadProtectedOriginal{owner: h}
	f.protected = append(f.protected, p)
	// Register immediately, before any later assertion can abort the test.
	f.t.Cleanup(func() {
		if f.recoveryReady != nil {
			select {
			case <-f.recoveryReady:
			default:
				f.t.Error("Reader still running; original retained for process-exit cleanup")
				return
			}
		}
		if err := p.recover(); err != nil {
			f.t.Errorf("fixture original recovery: %v", err)
		}
	})
}

func stateReadReceivedOwners(c *stateReadHandleCustody) []*serenaTreeHandle {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]*serenaTreeHandle(nil), c.failed...)
}

func (f *stateReadCloseFixture) requireAttempts(want int) {
	f.t.Helper()
	if f.setupError != nil {
		f.t.Fatal(f.setupError)
	}
	if len(f.calls) != want || len(f.counts) != want {
		f.t.Fatalf("wrapper-mediated attempts=%d distinct owners=%d, want %d", len(f.calls), len(f.counts), want)
	}
	for h, count := range f.counts {
		if count != 1 {
			f.t.Errorf("wrapper-mediated first attempts=%d, want 1", count)
		}
		protected := false
		for _, p := range f.protected {
			if p.owner == h {
				protected = true
			}
		}
		if !h.close.Attempted {
			f.t.Error("observed original had no first close attempt")
		} else if !protected && (!h.close.Closed || h.close.Error != nil) {
			f.t.Errorf("unprotected original was not confirmed closed: %+v", h.close)
		}
	}
}

func (f *stateReadCloseFixture) requireAndRecover(c *stateReadHandleCustody, want, wantAttempts int) {
	f.t.Helper()
	f.requireAttempts(wantAttempts)
	received := stateReadReceivedOwners(c)
	if len(received) != want || len(f.protected) != want {
		f.t.Fatalf("retained=%d protected=%d, want %d originals", len(received), len(f.protected), want)
	}
	for index, p := range f.protected {
		found := false
		for _, h := range received {
			if h == p.owner {
				found = true
			}
		}
		if !found {
			f.t.Fatal("receiver lost the protected original owner")
		}
		first := p.owner.close
		if !first.Attempted || first.Closed || first.Error == nil {
			f.t.Fatalf("first close outcome=%+v, want attempted/unconfirmed", first)
		}
		flags, err := stateReadOriginalHandleFlags(p.owner.handle)
		if err != nil || flags&stateReadProtectFromClose == 0 {
			f.t.Fatalf("original after Reader return: flags=%x err=%v", flags, err)
		}
		if err := p.recover(); err != nil {
			f.t.Fatal(err)
		}
		if p.owner.close != first {
			f.t.Fatal("fixture recovery changed the Reader's first outcome")
		}
		var native syscall.Errno
		if !errors.As(first.Error, &native) {
			f.t.Fatal("original close did not retain its native diagnostic")
		}
		f.t.Logf("original=%d first_attempted=%t first_closed=%t native_error_present=true native_error=%d protected_after_return=true recovery_confirmed=true", index, first.Attempted, first.Closed, uint32(native))
	}
	if err := c.admit(); err == nil || errors.Is(err, os.ErrNotExist) {
		f.t.Fatalf("late recovery erased unconfirmed admission: %v", err)
	}
	f.t.Logf("native protected close: %d retained originals; %d wrapper-mediated first attempts; %d separate fixture recoveries", want, len(f.calls), want)
}

func stateReadLockTestByte(t *testing.T, path string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	locked := false
	overlapped := &windows.Overlapped{Offset: stateReadChunkSize}
	t.Cleanup(func() {
		if locked {
			if err := windows.UnlockFileEx(windows.Handle(f.Fd()), 0, 1, 0, overlapped); err != nil {
				t.Errorf("unlock fixture byte: %v", err)
			}
		}
		if err := f.Close(); err != nil {
			t.Errorf("close lock fixture: %v", err)
		}
	})
	if err := windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, overlapped); err != nil {
		t.Fatal(err)
	}
	locked = true
}

func TestStateReadCustodyNativeCloseOutcomes(t *testing.T) {
	for _, primary := range []string{"success", "read-error", "checksum", "canceled"} {
		for _, closed := range []string{"final", "parent", "both"} {
			t.Run(primary+"/"+closed, func(t *testing.T) {
				root := stateReadCustodyTestRoot(t)
				data := bytes.Repeat([]byte("r"), stateReadChunkSize+1)
				path := filepath.Join(root, "data")
				if err := os.WriteFile(path, data, 0o600); err != nil {
					t.Fatal(err)
				}
				if primary == "read-error" {
					stateReadLockTestByte(t, path)
				}
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				policy := stateReadBeneathRootPolicy{maxBytes: len(data), expectedSHA256: stateReadDigest(data)}
				if primary == "checksum" {
					policy.expectedSHA256 = stateReadDigest([]byte("different"))
				}
				var requested []int
				step := func(s stateReadBeneathRootStep) error {
					if s.Event == stateReadBeneathRootBeforeRead {
						requested = append(requested, s.Requested)
						if primary == "canceled" {
							cancel()
						}
					}
					return nil
				}
				custody := &stateReadHandleCustody{}
				fixture := newStateReadCloseFixture(t, func(operation, _ string, _ int) bool {
					return closed == "both" || closed == "final" && operation == "close-final" || closed == "parent" && operation == "close-parent"
				})
				got, err := readStateFileBeneathRootWithCustody(ctx, root, []string{"data"}, policy, step, custody, fixture.beforeClose, windows.GetFileInformationByHandle)
				if got != nil || err == nil {
					t.Fatalf("bytes=%v err=%v, want no bytes and failure", got, err)
				}
				var typed *StateFileReadError
				if !errors.As(err, &typed) {
					t.Fatal("lost public typed read error")
				}
				wantCategory := StateFileReadErrorUnsafeObjectOrIO
				wantOperation := "close-final"
				switch primary {
				case "success":
					if closed == "parent" {
						wantOperation = "close-parent"
					}
				case "read-error":
					wantOperation = "read-final"
					if !errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
						t.Fatalf("lost native read failure: %v", err)
					}
					if len(requested) != 2 || requested[0] != stateReadChunkSize || requested[1] != 2 {
						t.Fatalf("native read requests=%v, want [4096 2]", requested)
					}
				case "checksum":
					wantCategory, wantOperation = StateFileReadErrorChecksumMismatch, "verify-checksum"
				case "canceled":
					wantCategory, wantOperation = StateFileReadErrorCanceled, "before-read"
					if !errors.Is(err, context.Canceled) {
						t.Fatal("lost cancellation cause")
					}
				}
				if typed.Category != wantCategory || typed.Operation != wantOperation {
					t.Fatalf("primary=%s/%s, want %s/%s", typed.Category, typed.Operation, wantCategory, wantOperation)
				}
				want := 1
				if closed == "both" {
					want = 2
				}
				mixed, ok := typed.Cause.(*stateReadCleanupCause)
				if !ok || len(mixed.closes) != want {
					t.Fatalf("cleanup cause=%T, want %d original failures", typed.Cause, want)
				}
				if primary == "checksum" && mixed.primary != nil {
					t.Fatal("nil primary Cause was replaced")
				}
				var native syscall.Errno
				if !errors.As(err, &native) {
					t.Fatal("native diagnostic unavailable through errors.As")
				}
				if primary == "read-error" && native != windows.ERROR_LOCK_VIOLATION {
					t.Fatalf("first native cause=%v, want lock violation", native)
				}
				t.Logf("primary_category=%s primary_operation=%s diagnostic_native_error=%d read_requests=%v", typed.Category, typed.Operation, uint32(native), requested)
				if errors.Is(err, os.ErrNotExist) {
					t.Fatal("unconfirmed cleanup qualified as absence")
				}
				received := stateReadReceivedOwners(custody)
				if len(received) != want {
					t.Fatalf("received %d owners, want %d", len(received), want)
				}
				if want == 2 && !errors.Is(received[0].close.Error, received[1].close.Error) {
					t.Fatal("fixture did not establish two equal native close errors")
				}
				text := err.Error()
				err, typed, mixed = nil, nil, nil
				runtime.GC()
				if text == "" {
					t.Fatal("empty diagnostic projection")
				}
				fixture.requireAndRecover(custody, want, 2)
				calls := 0
				got, err = readStateFileBeneathRootWithCustody(context.Background(), root, []string{"data"}, policy, nil, custody, func(*serenaTreeHandle, string, string) { calls++ }, windows.GetFileInformationByHandle)
				if got != nil || err == nil || calls != 0 {
					t.Fatalf("later admission: bytes=%v err=%v close hooks=%d", got, err, calls)
				}
				if !errors.As(err, &typed) || typed.Operation != "cleanup-unconfirmed" {
					t.Fatalf("later read did not stop at admission: %v", err)
				}
			})
		}
	}
}

func TestStateReadCustodyIntermediateFailure(t *testing.T) {
	for _, protectBoth := range []bool{false, true} {
		t.Run(fmt.Sprintf("both=%t", protectBoth), func(t *testing.T) {
			root := stateReadCustodyTestRoot(t)
			if err := os.Mkdir(filepath.Join(root, "child"), 0o700); err != nil {
				t.Fatal(err)
			}
			custody := &stateReadHandleCustody{}
			fixture := newStateReadCloseFixture(t, func(_ string, _ string, index int) bool { return protectBoth || index == 0 })
			got, err := readStateFileBeneathRootWithCustody(context.Background(), root, []string{"child", "never-opened"}, stateReadBeneathRootPolicy{maxBytes: 1, expectedSHA256: stateReadDigest(nil)}, nil, custody, fixture.beforeClose, windows.GetFileInformationByHandle)
			var typed *StateFileReadError
			if got != nil || !errors.As(err, &typed) || typed.Operation != "close-parent" || typed.Component != "child" {
				t.Fatalf("intermediate result: bytes=%v err=%v", got, err)
			}
			want := 1
			if protectBoth {
				want = 2
			}
			fixture.requireAndRecover(custody, want, 2)
		})
	}
}

func TestStateReadCustodyClearsSuccessfulBytes(t *testing.T) {
	root := stateReadCustodyTestRoot(t)
	h, err := ntOpenStateReadRootMode(root, windows.FILE_TRAVERSE|windows.FILE_READ_ATTRIBUTES, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE)
	if err != nil {
		t.Fatal(err)
	}
	custody := &stateReadHandleCustody{}
	fixture := newStateReadCloseFixture(t, func(string, string, int) bool { return true })
	owned := stateReadHandles{custody: custody, current: &serenaTreeHandle{handle: h}, beforeClose: fixture.beforeClose}
	secret := []byte("successful bytes withheld after close failure")
	got, err := owned.finish(secret, nil)
	if got != nil || err == nil || !bytes.Equal(secret, make([]byte, len(secret))) {
		t.Fatal("cleanup failure did not zero and withhold successful bytes")
	}
	fixture.requireAndRecover(custody, 1, 1)
}

func TestStateReadCustodyCompensationDefaultRoute(t *testing.T) {
	root := stateReadCustodyTestRoot(t)
	ctx := context.Background()
	ref := &ManagedBackendInstallReceiptV1{reference: "reader-custody-default", digest: stateReadDigest(nil)}
	target := stateReadDigest([]byte("target"))
	leaf := ref.reference + ".inverse.json"
	path := filepath.Join(root, leaf)

	// The ordinary backup adapter must remain strict. This compensation route
	// deliberately uses the direct Reader's original empty-digest policy.
	_, strictErr := (managedRegistrationBackupIO{}).Read(ctx, root, leaf, "")
	var strict *managedRegistrationFailureError
	if !errors.As(strictErr, &strict) || strict.id != ManagedRegistrationFailureFingerprintInvalid {
		t.Fatalf("backup adapter no longer rejects empty digest: %v", strictErr)
	}

	created, complete, err := prepareOwnedBackendCompensation(ctx, root, ref, target, ReadClientConfigBackupBeneathRootNoFollow)
	if err != nil || complete || created.Received.Outcome != "pending" {
		t.Fatalf("default absent-to-create route: complete=%t err=%v", complete, err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var persisted managedBackendCompensationRecord
	if err := json.Unmarshal(raw, &persisted); err != nil || persisted != created {
		t.Fatalf("default Create did not persist its record: err=%v", err)
	}
	_, complete, err = prepareOwnedBackendCompensation(ctx, root, ref, target, ReadClientConfigBackupBeneathRootNoFollow)
	if err == nil || complete {
		t.Fatal("existing pending inverse was accepted for replay")
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(after, raw) {
		t.Fatalf("existing pending inverse was changed: %v", err)
	}

	settled := created
	settled.Received = ManagedBackendCompensationV1{Outcome: "received", IntentRestored: true, NativeSettled: true}
	raw, err = json.Marshal(settled)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	got, complete, err := prepareOwnedBackendCompensation(ctx, root, ref, target, ReadClientConfigBackupBeneathRootNoFollow)
	if err != nil || !complete || got != settled {
		t.Fatalf("default existing-to-read route: complete=%t err=%v", complete, err)
	}
	after, err = os.ReadFile(path)
	if err != nil || !bytes.Equal(after, raw) {
		t.Fatalf("existing settled inverse was changed: %v", err)
	}
}

func TestStateReadCustodyMixedDiagnostics(t *testing.T) {
	closeErr := newStateFileReadError(StateFileReadErrorUnsafeObjectOrIO, "close-parent", "", windows.ERROR_INVALID_HANDLE)
	for _, cause := range []error{context.Canceled, context.DeadlineExceeded, fmt.Errorf("wrapped missing: %w", os.ErrNotExist), nil} {
		original := newStateFileReadError(StateFileReadErrorCanceled, "before-read", "data", cause)
		if got := stateReadWithCleanupError(original, nil); got != original {
			t.Fatal("confirmed cleanup changed the original error object")
		}
		mixed := stateReadWithCleanupError(original, []*StateFileReadError{closeErr})
		var typed *StateFileReadError
		if !errors.As(mixed, &typed) || typed == original || typed.Category != original.Category || typed.Operation != original.Operation || typed.Component != original.Component {
			t.Fatal("mixed error did not preserve primary fields in a new value")
		}
		if original.Cause != cause {
			t.Fatal("mixed error mutated the original Cause")
		}
		if errors.Is(mixed, os.ErrNotExist) {
			t.Fatal("generic unwrap restored absence through mixed cleanup")
		}
		if cause == context.Canceled || cause == context.DeadlineExceeded {
			if !errors.Is(mixed, cause) {
				t.Fatal("mixed error lost context diagnostic")
			}
		}
		var native syscall.Errno
		if !errors.As(mixed, &native) || native != windows.ERROR_INVALID_HANDLE {
			t.Fatal("mixed error lost close diagnostic")
		}
	}
}

func TestStateReadCustodyConcurrentAdmission(t *testing.T) {
	root := stateReadCustodyTestRoot(t)
	data := []byte("admitted before failure")
	if err := os.WriteFile(filepath.Join(root, "data"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	policy := stateReadBeneathRootPolicy{maxBytes: len(data), expectedSHA256: stateReadDigest(data)}
	custody := &stateReadHandleCustody{}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	entered, release, joined := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()
	// The already admitted invocation must reach its own close failure.
	// This control does not require a successful read.
	firstFixture := newStateReadCloseFixture(t, func(operation, _ string, _ int) bool { return operation == "close-final" })
	firstFixture.recoveryReady = joined
	done := make(chan error, 1)
	go func() {
		defer close(joined)
		_, err := readStateFileBeneathRootWithCustody(ctx, root, []string{"data"}, policy, func(s stateReadBeneathRootStep) error {
			if s.Event == stateReadBeneathRootBeforeComponentOpen {
				close(entered)
				select {
				case <-release:
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			return nil
		}, custody, firstFixture.beforeClose, windows.GetFileInformationByHandle)
		done <- err
	}()
	defer func() {
		unblock()
		cancel()
		// Do not let testing remove the fixture while the reader still owns it.
		// The test process timeout remains the outer failure boundary.
		<-joined
	}()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("first invocation did not reach its admitted barrier")
	}
	secondFixture := newStateReadCloseFixture(t, func(operation, _ string, _ int) bool { return operation == "close-final" })
	_, secondErr := readStateFileBeneathRootWithCustody(ctx, root, []string{"data"}, policy, nil, custody, secondFixture.beforeClose, windows.GetFileInformationByHandle)
	if secondErr == nil || len(stateReadReceivedOwners(custody)) != 1 {
		// Join the admitted invocation before an assertion can run cleanups.
		unblock()
		select {
		case <-done:
		case <-ctx.Done():
		}
		t.Fatal("second invocation did not publish a failed original")
	}
	lateCtx, cancelLate := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelLate()
	if err := lateCtx.Err(); err != nil {
		t.Fatalf("late admission control must start with a live context: %v", err)
	}
	laterSteps, laterCloses := 0, 0
	laterResult, laterErr := readStateFileBeneathRootWithCustody(lateCtx, root, []string{"data"}, policy, func(stateReadBeneathRootStep) error { laterSteps++; return nil }, custody, func(*serenaTreeHandle, string, string) { laterCloses++ }, windows.GetFileInformationByHandle)
	if err := lateCtx.Err(); err != nil {
		t.Fatalf("late admission control ended with a canceled context: %v", err)
	}
	var refusal *StateFileReadError
	if laterResult != nil || !errors.As(laterErr, &refusal) || refusal == nil ||
		refusal.Category != StateFileReadErrorUnsafeObjectOrIO || refusal.Operation != "cleanup-unconfirmed" ||
		errors.Is(laterErr, os.ErrNotExist) || stateReadBeneathRootAbsent(laterErr) {
		t.Fatalf("later read returned bytes or did not refuse unconfirmed custody: bytes=%v error=%v", laterResult, laterErr)
	}
	unblock()
	var firstErr error
	select {
	case firstErr = <-done:
	case <-ctx.Done():
		t.Fatal("admitted invocation did not finish cleanup")
	}
	select {
	case <-joined:
	case <-time.After(5 * time.Second):
		t.Fatal("admitted invocation returned but did not join before recovery")
	}
	if firstErr == nil || laterSteps != 0 || laterCloses != 0 {
		t.Fatalf("admission: first=%v later=%v steps=%d closes=%d", firstErr, laterErr, laterSteps, laterCloses)
	}
	// Combine fixture observations only after the goroutine has joined. Both
	// distinct originals must survive even when their native errors are equal.
	combined := newStateReadCloseFixture(t, func(string, string, int) bool { return false })
	combined.calls = append(firstFixture.calls, secondFixture.calls...)
	for h, count := range firstFixture.counts {
		combined.counts[h] = count
	}
	for h, count := range secondFixture.counts {
		combined.counts[h] += count
	}
	combined.protected = append(firstFixture.protected, secondFixture.protected...)
	combined.setupError = errors.Join(firstFixture.setupError, secondFixture.setupError)
	combined.requireAndRecover(custody, 2, 4)
}
