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

	check := func(t *testing.T, parts []string, wantOperation string, wantCloses int, faults ...error) {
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
			return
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
	t.Run("read-only", func(t *testing.T) {
		check(t, []string{"state.json"}, "", 2)
	})
}
