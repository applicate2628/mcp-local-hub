//go:build windows

package binaryadmission

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"

	"mcp-local-hub/internal/process"
)

type runtimeProcessProofSource struct {
	WindowsCanonicalRecoverySourceV2
	validations int
	err         error
}

func (s *runtimeProcessProofSource) ValidateOriginalRecovery(ctx context.Context) error {
	s.validations++
	return errors.Join(ctx.Err(), s.err)
}

func openRuntimeProcessProofFixture(t *testing.T, image string) (*WindowsCanonicalEntryRuntimeV1, *runtimeProcessProofSource) {
	t.Helper()
	name := filepath.Base(image)
	prior := &WindowsCanonicalEntryPriorSetV2{original: newCanonicalEntryMembersV2(), runtimeMember: name}
	t.Cleanup(func() {
		if err := prior.Close(); err != nil {
			t.Error(err)
		}
	})
	bank := &prior.original
	var err error
	bank.parent, err = bank.root.openAbsolute(filepath.Dir(image), true)
	if err != nil {
		t.Fatal(err)
	}
	if member, absence, err := bank.openMember(t.Context(), name, name); err != nil || absence != nil || member == nil {
		t.Fatalf("retain native Product fixture: member=%v absence=%v err=%v", member != nil, absence != nil, err)
	}
	bank.keys = []string{name}
	bank.ready = true
	source := &runtimeProcessProofSource{}
	bank.source = source
	return &WindowsCanonicalEntryRuntimeV1{owner: prior}, source
}

func TestOriginalPriorV2ProcessProofReceivesNativeBankOncePerObservation(t *testing.T) {
	image, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	var current windows.Handle
	if err := windows.DuplicateHandle(windows.CurrentProcess(), windows.CurrentProcess(), windows.CurrentProcess(),
		&current, windows.PROCESS_QUERY_LIMITED_INFORMATION, false, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := windows.CloseHandle(current); err != nil {
			t.Error(err)
		}
	})

	body, err := os.ReadFile(image)
	if err != nil {
		t.Fatal(err)
	}
	otherImage := filepath.Join(t.TempDir(), filepath.Base(image))
	if err := os.WriteFile(otherImage, body, 0600); err != nil {
		t.Fatal(err)
	}

	runtime, source := openRuntimeProcessProofFixture(t, image)
	if err := runtime.VerifyOriginalProductProcessHandleContext(t.Context(), uintptr(current)); err != nil || source.validations != 1 {
		t.Fatalf("first observation of the live image: validations=%d err=%v", source.validations, err)
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if err := runtime.VerifyOriginalProductProcessHandleContext(canceled, uintptr(current)); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled observation: %v", err)
	}
	if err := runtime.VerifyOriginalProductProcessHandleContext(t.Context(), 0); err == nil || source.validations != 1 {
		t.Fatalf("missing handle supplied a proof or read the bank: validations=%d err=%v", source.validations, err)
	}
	source.err = errors.New("original file authority revoked between observations")
	if err := runtime.VerifyOriginalProductProcessHandleContext(t.Context(), uintptr(current)); !errors.Is(err, source.err) || source.validations != 2 {
		t.Fatalf("later observation reused earlier file authority: validations=%d err=%v", source.validations, err)
	}

	other, otherSource := openRuntimeProcessProofFixture(t, otherImage)
	if err := other.VerifyOriginalProductProcessHandleContext(t.Context(), uintptr(current)); err == nil ||
		!strings.Contains(err.Error(), "actual original process image differs from retained Product") || otherSource.validations != 1 {
		t.Fatalf("same bytes under a different native image identity: validations=%d err=%v", otherSource.validations, err)
	}
}

type runtimeProcessHandleBorrowerFunc func(func(uintptr) error) error

func (f runtimeProcessHandleBorrowerFunc) BorrowOriginalProcessHandle(consume func(uintptr) error) error {
	return f(consume)
}

func runtimeProcessHandleFixture(handle windows.Handle) process.HeldOriginalProcessHandleBorrower {
	return runtimeProcessHandleBorrowerFunc(func(consume func(uintptr) error) error {
		return consume(uintptr(handle))
	})
}

func startSuspendedRuntimeImageFixture(t *testing.T, image string) windows.Handle {
	t.Helper()
	application, err := windows.UTF16PtrFromString(image)
	if err != nil {
		t.Fatal(err)
	}
	var startup windows.StartupInfo
	startup.Cb = uint32(unsafe.Sizeof(startup))
	var child windows.ProcessInformation
	if err := windows.CreateProcess(application, nil, nil, nil, false,
		windows.CREATE_SUSPENDED|windows.CREATE_NO_WINDOW, nil, nil, &startup, &child); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		terminateErr := windows.TerminateProcess(child.Process, 1)
		result, waitErr := windows.WaitForSingleObject(child.Process, 5_000)
		closeErr := errors.Join(windows.CloseHandle(child.Thread), windows.CloseHandle(child.Process))
		if err := errors.Join(terminateErr, waitErr, closeErr); err != nil || result != windows.WAIT_OBJECT_0 {
			t.Errorf("settle suspended image fixture: wait=%d err=%v", result, err)
		}
	})
	return child.Process
}

func TestOriginalPriorV2ProcessBatchPreservesNativeImagesAndFinalReadback(t *testing.T) {
	image, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(image)
	if err != nil {
		t.Fatal(err)
	}
	otherImage := filepath.Join(t.TempDir(), filepath.Base(image))
	if err := os.WriteFile(otherImage, body, 0600); err != nil {
		t.Fatal(err)
	}
	wrong := runtimeProcessHandleFixture(startSuspendedRuntimeImageFixture(t, otherImage))

	companionFile, err := os.CreateTemp(filepath.Dir(image), "runtime-bank-fixture-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Remove(companionFile.Name()); err != nil {
			t.Error(err)
		}
	})
	_, writeErr := companionFile.WriteString("another retained bank member")
	if err := errors.Join(writeErr, companionFile.Close()); err != nil {
		t.Fatal(err)
	}

	runtime, recoverySource := openRuntimeProcessProofFixture(t, image)
	prior := runtime.owner.(*WindowsCanonicalEntryPriorSetV2)
	bank := &prior.original
	bank.source = nil
	companionName := filepath.Base(companionFile.Name())
	companion, absence, err := bank.openMember(t.Context(), companionName, companionName)
	if err != nil || absence != nil || companion == nil {
		t.Fatalf("retain companion bank fixture: absent=%v err=%v", absence != nil, err)
	}
	bank.keys = append(bank.keys, companionName)

	var handles [3]windows.Handle
	for i := range handles {
		var handle windows.Handle
		if err := windows.DuplicateHandle(windows.CurrentProcess(), windows.CurrentProcess(), windows.CurrentProcess(),
			&handle, windows.PROCESS_QUERY_LIMITED_INFORMATION, false, 0); err != nil {
			t.Fatal(err)
		}
		handles[i] = handle
		t.Cleanup(func() {
			if err := windows.CloseHandle(handle); err != nil {
				t.Error(err)
			}
		})
	}
	valid := []process.HeldOriginalProcessHandleBorrower{
		runtimeProcessHandleFixture(handles[0]),
		runtimeProcessHandleFixture(handles[1]),
		runtimeProcessHandleFixture(handles[2]),
	}
	if err := runtime.VerifyOriginalProductProcesses(t.Context(), valid); err != nil {
		t.Fatalf("valid topology: %v", err)
	}
	for index, role := range []string{"GUI", "tray", "supervisor"} {
		t.Run(role, func(t *testing.T) {
			changed := append([]process.HeldOriginalProcessHandleBorrower(nil), valid...)
			changed[index] = wrong
			if err := runtime.VerifyOriginalProductProcesses(t.Context(), changed); err == nil ||
				!strings.Contains(err.Error(), "actual original process image differs") {
				t.Fatalf("wrong native image for %s: %v", role, err)
			}
		})
	}

	t.Run("repeated_real_holder", func(t *testing.T) {
		held, err := process.HoldPIDForObservation(os.Getpid())
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := held.Close(); err != nil {
				t.Error(err)
			}
		}()
		borrower, ok := held.(process.HeldOriginalProcessHandleBorrower)
		if !ok {
			t.Fatal("native query owner lacks an identity-bound handle borrow")
		}
		if err := runtime.VerifyOriginalProductProcesses(t.Context(), []process.HeldOriginalProcessHandleBorrower{borrower, borrower}); err == nil ||
			!strings.Contains(err.Error(), "duplicate original process handle") {
			t.Fatalf("repeated real holder returned %v", err)
		}
	})

	noCallback := runtimeProcessHandleBorrowerFunc(func(func(uintptr) error) error { return nil })
	if err := runtime.VerifyOriginalProductProcesses(t.Context(), []process.HeldOriginalProcessHandleBorrower{noCallback}); err == nil ||
		!strings.Contains(err.Error(), "original process handle was not verified") {
		t.Fatalf("borrower skipped its consumer: %v", err)
	}
	canceled, cancel := context.WithCancel(t.Context())
	defer cancel()
	interrupted := []process.HeldOriginalProcessHandleBorrower{
		runtimeProcessHandleBorrowerFunc(func(consume func(uintptr) error) error {
			cancel()
			return consume(uintptr(handles[0]))
		}),
		valid[1], valid[2],
	}
	if err := runtime.VerifyOriginalProductProcesses(canceled, interrupted); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled topology: %v", err)
	}

	t.Run("initial_and_final_full_readback", func(t *testing.T) {
		originalHash := companion.evidence.File.SHA256
		setCompanionHash := func(hash string) {
			bank.mu.Lock()
			defer bank.mu.Unlock()
			companion.evidence.File.SHA256 = hash
		}
		defer setCompanionHash(originalHash)
		changedHash := strings.Repeat("0", 64)
		if changedHash == originalHash {
			t.Fatal("test companion digest unexpectedly matches the failure control")
		}

		setCompanionHash(changedHash)
		unexpectedBorrow := runtimeProcessHandleBorrowerFunc(func(func(uintptr) error) error {
			t.Error("initial original bank was not checked before the first borrow")
			return nil
		})
		if err := runtime.VerifyOriginalProductProcesses(t.Context(), []process.HeldOriginalProcessHandleBorrower{unexpectedBorrow}); err == nil {
			t.Fatal("invalid companion admitted at initial observation")
		}
		setCompanionHash(originalHash)

		introduceDrift := runtimeProcessHandleBorrowerFunc(func(consume func(uintptr) error) error {
			setCompanionHash(changedHash)
			return consume(uintptr(handles[0]))
		})
		restoreBeforeFinal := runtimeProcessHandleBorrowerFunc(func(consume func(uintptr) error) error {
			setCompanionHash(originalHash)
			return consume(uintptr(handles[2]))
		})
		if err := runtime.VerifyOriginalProductProcesses(t.Context(), []process.HeldOriginalProcessHandleBorrower{introduceDrift, valid[1], restoreBeforeFinal}); err != nil {
			t.Fatalf("ordinary image check reread unrelated bundle members: %v", err)
		}

		if err := runtime.VerifyOriginalProductProcesses(t.Context(), []process.HeldOriginalProcessHandleBorrower{introduceDrift, valid[1], valid[2]}); err == nil ||
			!strings.Contains(err.Error(), "original canonical entry member bytes changed") {
			t.Fatalf("final readback accepted changed companion evidence: %v", err)
		}
	})

	bank.source = recoverySource
	if err := runtime.VerifyOriginalProductProcesses(t.Context(), valid); err != nil || recoverySource.validations != 4 {
		t.Fatalf("recovery topology must retain three independent proofs and final readback: validations=%d err=%v", recoverySource.validations, err)
	}
	recoverySource.err = errors.New("original locator witness withdrawn")
	if err := runtime.VerifyOriginalProductProcesses(t.Context(), valid); !errors.Is(err, recoverySource.err) || recoverySource.validations != 5 {
		t.Fatalf("later observation returned stale recovery authority: validations=%d err=%v", recoverySource.validations, err)
	}
}
