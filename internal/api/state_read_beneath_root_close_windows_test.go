//go:build windows

package api

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

func TestReadStateBeneathRootWindowsCloseSettlement(t *testing.T) {
	const payload = "ordinary fixture data"
	firstClose := errors.New("first synthetic close result")
	secondClose := errors.New("second synthetic close result")

	check := func(t *testing.T, parts []string, wantOperation string, wantCloses int, faults ...error) error {
		t.Helper()
		root := t.TempDir()
		nested := filepath.Join(root, "nested")
		if err := os.Mkdir(nested, 0o700); err != nil {
			t.Fatal(err)
		}
		for _, dir := range []string{root, nested} {
			if err := os.WriteFile(filepath.Join(dir, "state.json"), []byte(payload), 0o600); err != nil {
				t.Fatal(err)
			}
		}

		closed := make(map[*serenaTreeHandle]bool)
		var closeCalls int
		closeHandle := func(owner *serenaTreeHandle) error {
			index := closeCalls
			closeCalls++
			if closed[owner] {
				t.Error("reader attempted the same original owner again")
				return nil // Never repeat a native close in the fixture.
			}
			closed[owner] = true
			receipt, err := owner.closeOnce()
			if err != nil || !receipt.Attempted || !receipt.Closed {
				t.Errorf("fixture did not actually close its original handle: %v", err)
				return err
			}
			if index < len(faults) {
				// The real temporary handle was released. Only the reported outcome is synthetic.
				return faults[index]
			}
			return nil
		}
		result, err := readStateFileBeneathRootWindowsWithClose(context.Background(), root, parts,
			stateReadBeneathRootPolicy{maxBytes: MaxClientConfigBackupBytes, allowEmptyExpectedSHA256: true}, nil, closeHandle)
		if closeCalls != wantCloses || len(closed) != wantCloses {
			t.Errorf("close calls=%d originals=%d, want %d of each", closeCalls, len(closed), wantCloses)
		}
		if wantOperation == "" {
			if err != nil || !bytes.Equal(result, []byte(payload)) {
				t.Errorf("ordinary read: data=%q error=%v", result, err)
			}
			return err
		}
		if result != nil {
			t.Errorf("failed read published bytes: %q", result)
		}
		var outcome *StateFileReadError
		if !errors.As(err, &outcome) || outcome.Category != StateFileReadErrorUnsafeObjectOrIO || outcome.Operation != wantOperation {
			t.Errorf("outcome=%+v error=%v, want %s", outcome, err, wantOperation)
		}
		wantMissing := wantOperation == "open-final" && len(faults) == 0
		if errors.Is(err, os.ErrNotExist) != wantMissing {
			t.Errorf("absence=%t, want %t: %v", errors.Is(err, os.ErrNotExist), wantMissing, err)
		}
		if wantOperation == "open-final" {
			var status windows.NTStatus
			if !errors.As(err, &status) || !windowsAnchoredReadErrIsNotExist(status) {
				t.Errorf("original native open outcome lost: %v", err)
			}
		}
		for _, fault := range faults {
			if !errors.Is(err, fault) {
				t.Errorf("close cause %v missing: %v", fault, err)
			}
		}
		return err
	}

	t.Run("parent-handoff", func(t *testing.T) {
		check(t, []string{"nested", "state.json"}, "close-parent", 2, firstClose, secondClose)
	})
	t.Run("missing-with-close", func(t *testing.T) {
		check(t, []string{"missing.json"}, "open-final", 1, firstClose)
	})
	t.Run("missing-only", func(t *testing.T) {
		check(t, []string{"missing.json"}, "open-final", 1)
	})
	t.Run("read-with-two-close-failures", func(t *testing.T) {
		check(t, []string{"state.json"}, "close-final", 2, firstClose, secondClose)
	})
	t.Run("same-native-failure-at-both-closes", func(t *testing.T) {
		fault := windows.ERROR_INVALID_HANDLE
		err := check(t, []string{"state.json"}, "close-final", 2, fault, fault)
		var outcome *StateFileReadError
		if !errors.As(err, &outcome) {
			t.Fatal("missing typed read outcome")
		}
		cleanup, ok := outcome.Cause.(stateReadWindowsCloseCause)
		if !ok {
			t.Fatal("missing combined cleanup cause")
		}
		var joined interface{ Unwrap() []error }
		if !errors.As(cleanup.err, &joined) {
			t.Fatal("missing separate close outcomes")
		}
		branches := joined.Unwrap()
		if len(branches) != 2 || !errors.Is(branches[0], fault) || !errors.Is(branches[1], fault) {
			t.Fatalf("want both occurrences of the native close error, got %v", branches)
		}
	})
	t.Run("close-reports-not-found", func(t *testing.T) {
		check(t, []string{"state.json"}, "close-final", 2, windows.ERROR_FILE_NOT_FOUND)
	})
	t.Run("read-only", func(t *testing.T) {
		check(t, []string{"state.json"}, "", 2)
	})
}

func TestPrepareOwnedBackendCompensationRejectsIncompleteAbsenceWindows(t *testing.T) {
	closeFailure := errors.New("synthetic backup reader close failure")
	for _, scenario := range []struct {
		name         string
		closeFailure error
	}{
		{name: "clean-absence"},
		{name: "absence-with-failed-close", closeFailure: closeFailure},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			ctx := context.Background()
			root := t.TempDir()
			ref := &ManagedBackendInstallReceiptV1{reference: "backend-fixture.json", digest: projectClientHash([]byte("capsule"))}
			leaf := ref.reference + ".inverse.json"
			closeCalls := 0
			readBackup := func(ctx context.Context, gotRoot string, parts []string, digest string) ([]byte, error) {
				if gotRoot != root || len(parts) != 1 || parts[0] != leaf || digest != "" {
					t.Fatal("compensation received different backup read inputs")
				}
				return readStateFileBeneathRootWindowsWithClose(ctx, root, parts,
					stateReadBeneathRootPolicy{maxBytes: MaxClientConfigBackupBytes, allowEmptyExpectedSHA256: true},
					nil, func(owner *serenaTreeHandle) error {
						closeCalls++
						if err := closeStateReadWindowsNative(owner); err != nil {
							return err
						}
						return scenario.closeFailure
					})
			}
			record, terminal, err := prepareOwnedBackendCompensation(ctx, root, ref, projectClientHash([]byte("target")), readBackup)
			if terminal || closeCalls != 1 {
				t.Fatalf("compensation terminal=%t, close calls=%d", terminal, closeCalls)
			}
			if scenario.closeFailure != nil {
				if !errors.Is(err, scenario.closeFailure) || errors.Is(err, os.ErrNotExist) {
					t.Fatalf("compensation misclassified failed close: %v", err)
				}
				entries, readErr := os.ReadDir(root)
				if readErr != nil || len(entries) != 0 {
					t.Fatalf("compensation created a record without clean absence: entries=%v error=%v", entries, readErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			stored, err := os.ReadFile(filepath.Join(root, leaf))
			if err != nil {
				t.Fatal(err)
			}
			var received managedBackendCompensationRecord
			if err := decodeProjectAttachmentJSON(stored, &received); err != nil || received != record {
				t.Fatalf("compensation record differs from the received result: %v", err)
			}
		})
	}
}
