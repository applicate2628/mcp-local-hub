//go:build windows

package api

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

func TestStateReadRootWalkCloseSettlement(t *testing.T) {
	root := stateReadCustodyTestRoot(t)
	if len(filepath.VolumeName(root)) != 2 {
		t.Skip("Windows drive-root compatibility requires a local drive fixture")
	}
	custody := &stateReadHandleCustody{}
	fixture := newStateReadCloseFixture(t, func(operation, _ string, _ int) bool { return operation == "close-root" })
	owned := stateReadHandles{custody: custody, beforeClose: fixture.beforeClose}
	got, err := owned.read(context.Background(), root, []string{"never-opened"}, stateReadBeneathRootPolicy{maxBytes: MaxClientConfigBackupBytes, allowEmptyExpectedSHA256: true}, nil, true, windows.GetFileInformationByHandle)
	if got != nil || err == nil {
		t.Fatal("root returned after failed handoff")
	}
	fixture.requireAndRecover(custody, 2, 2)
	if custody.admit() == nil || stateReadBeneathRootAbsent(err) || errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failed root handoff accepted: %v", err)
	}
	var typed *StateFileReadError
	if !errors.As(err, &typed) || typed.Operation != "open-root" {
		t.Fatal("lost original open outcome")
	}
	mixed, ok := typed.Cause.(*stateReadCleanupCause)
	if !ok || len(mixed.closes) != 2 || mixed.closes[0] == mixed.closes[1] {
		t.Fatalf("lost independent root close results: %v", err)
	}
	for i, issue := range mixed.closes {
		if issue.Operation != "close-root" || !errors.Is(issue, fixture.calls[i].close.Error) {
			t.Fatalf("lost root close %d: %v", i, issue)
		}
	}
}

func TestStateReadWindowsCloseNotFoundIsNotAbsence(t *testing.T) {
	failure := newStateFileReadError(StateFileReadErrorUnsafeObjectOrIO, "close-final", "", windows.ERROR_FILE_NOT_FOUND)
	err := stateReadWithCleanupError(nil, []*StateFileReadError{failure})
	if errors.Is(err, os.ErrNotExist) || stateReadBeneathRootAbsent(err) || !errors.Is(err, windows.ERROR_FILE_NOT_FOUND) {
		t.Fatalf("close-only error changed meaning: %v", err)
	}
}
