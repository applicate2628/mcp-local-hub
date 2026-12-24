//go:build windows

package api

import (
	"context"
	"errors"

	"golang.org/x/sys/windows"
)

func readStateBeneathRootWithNativeFaults(ctx context.Context, root string, components []string, policy stateReadBeneathRootPolicy, step stateReadBeneathRootStepFunc, faults *stateReadNativeFaults) ([]byte, error) {
	if faults.t == nil {
		return nil, errors.New("Windows Reader fixture requires a cleanup owner")
	}
	t := faults.t
	t.Helper()
	custody := &stateReadHandleCustody{}
	requested := func(index int) bool {
		return index < len(faults.closeErrors) && faults.closeErrors[index] != nil
	}
	fixture := newStateReadCloseFixture(t, func(_, _ string, index int) bool { return requested(index) })
	type expectedClose struct {
		owner                *serenaTreeHandle
		operation, component string
	}
	var expected []expectedClose
	beforeClose := func(owner *serenaTreeHandle, operation, component string) {
		if requested(len(fixture.calls)) {
			expected = append(expected, expectedClose{owner, operation, component})
		}
		fixture.beforeClose(owner, operation, component)
	}
	result, err := readStateFileBeneathRootWithCustody(ctx, root, components, policy, step, custody, beforeClose,
		func(handle windows.Handle, info *windows.ByHandleFileInformation) error {
			faults.statCalls++
			if err := windows.GetFileInformationByHandle(handle, info); err != nil {
				return err
			}
			return faults.statErr
		})

	faults.closeCauses = make([]error, len(fixture.calls))
	faults.closeCounts = make(map[uintptr]int, len(fixture.calls))
	for i, owner := range fixture.calls {
		handle := uintptr(owner.handle)
		faults.closeOrder = append(faults.closeOrder, handle)
		faults.closeCounts[handle]++
		if requested(i) {
			faults.closeCauses[i] = owner.close.Error
		}
	}
	if len(expected) == 0 {
		fixture.requireAttempts(len(fixture.calls))
		if err := custody.admit(); err != nil {
			t.Fatalf("confirmed cleanup closed admission: %v", err)
		}
		return result, err
	}

	fixture.requireAndRecover(custody, len(expected), len(fixture.calls))
	var primary *StateFileReadError
	if !errors.As(err, &primary) || primary == nil {
		t.Fatalf("missing typed Reader outcome: %v", err)
	}
	mixed, ok := primary.Cause.(*stateReadCleanupCause)
	if !ok || mixed == nil || len(mixed.closes) != len(expected) {
		t.Fatalf("cleanup cause=%T, want %d original failures", primary.Cause, len(expected))
	}
	retained := stateReadReceivedOwners(custody)
	seen := make(map[*StateFileReadError]bool, len(expected))
	for i, want := range expected {
		got := mixed.closes[i]
		if got == nil || seen[got] {
			t.Fatalf("cleanup entry %d missing or duplicates another record", i)
		}
		seen[got] = true
		if retained[i] != want.owner || got.Category != StateFileReadErrorUnsafeObjectOrIO ||
			got.Operation != want.operation || got.Component != want.component || !errors.Is(got, want.owner.close.Error) {
			t.Fatalf("cleanup entry %d did not retain its original owner, %s/%q or native cause", i, want.operation, want.component)
		}
	}
	if stateReadOpenCauseIsNotExist(mixed.primary) {
		var missing windows.NTStatus
		if !errors.As(err, &missing) || !windowsAnchoredReadErrIsNotExist(missing) {
			t.Fatalf("mixed cleanup lost the original native missing diagnostic: %v", err)
		}
	}
	return result, err
}
