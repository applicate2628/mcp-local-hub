package binaryadmission

import (
	"context"
	"errors"
	"os"
	"testing"

	"golang.org/x/sys/windows"
)

func TestCurrentLauncherProcessPathUsesBorrowedHandle(t *testing.T) {
	ctx := context.Background()
	targets, binding, _ := boundRuntimeV2Fixture(t)
	o, err := acquireCurrentCanonicalEntryOriginal(ctx, targets.CanonicalEntryPath, boundRuntimeV4Registry(t), binding.BuildID())
	keepBoundRuntimeOwnerForCleanup(t, o)
	if err != nil {
		t.Fatal(err)
	}
	var handle windows.Handle
	process := windows.CurrentProcess()
	if err := windows.DuplicateHandle(process, process, process, &handle, windows.PROCESS_QUERY_LIMITED_INFORMATION, false, 0); err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(handle)
	if err := o.VerifyCurrentLauncherProcessPath(ctx, uintptr(handle)); err == nil {
		t.Fatal("unrelated process image admitted")
	}
	// Substitute the running disposable test executable as the retained Launcher
	// to exercise native image identity without changing any installed state.
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	entry, err := o.open(ctx, executable)
	if err != nil {
		t.Fatal(err)
	}
	digest, err := canonicalEntryHashFile(ctx, entry.file)
	if err != nil {
		t.Fatal(err)
	}
	o.entry = entry
	o.snapshot.CanonicalEntry.Path = executable
	o.snapshot.CanonicalEntry.SHA256 = digest
	if err := o.VerifyCurrentLauncherProcessPath(ctx, uintptr(handle)); err != nil {
		t.Fatalf("borrowed Launcher image proof: %v", err)
	}
	if err := o.VerifyCurrentProductProcessPath(ctx, uintptr(handle)); err == nil {
		t.Fatal("Launcher image incorrectly admitted as Product")
	}
	if err := o.VerifyCurrentLauncherProcessPath(ctx, 0); err == nil {
		t.Fatal("missing process handle admitted")
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := o.VerifyCurrentLauncherProcessPath(canceled, uintptr(handle)); !errors.Is(err, context.Canceled) {
		t.Fatalf("launcher verification lost its cancellation: %v", err)
	}
	if err := o.Close(); err != nil {
		t.Fatal(err)
	}
	if err := o.VerifyCurrentLauncherProcessPath(ctx, uintptr(handle)); err == nil {
		t.Fatal("closed owner admitted a Launcher")
	}
}
