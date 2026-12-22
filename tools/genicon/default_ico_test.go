package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"mcp-local-hub/internal/branding"
)

func TestWriteDefaultICO(t *testing.T) {
	stageErr := errors.New("injected precommit write or close error")
	for _, tc := range []struct {
		name       string
		writeErr   error
		leaveStage bool
	}{
		{name: "partial stage failure preserves original", writeErr: stageErr},
		{name: "replacement preserves mode"},
		{name: "successful replacement is not a cleanup failure", leaveStage: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			dst := filepath.Join(dir, "icon.ico")
			if err := os.WriteFile(dst, []byte("previous"), 0o640); err != nil {
				t.Fatal(err)
			}
			old, err := os.Stat(dst)
			if err != nil {
				t.Fatal(err)
			}
			var staged string
			write := func(p string, data []byte, mode os.FileMode) error {
				staged = p
				if tc.writeErr != nil {
					if err := os.WriteFile(p, data[:1], mode); err != nil {
						return err
					}
					return tc.writeErr
				}
				if tc.leaveStage {
					if err := os.WriteFile(filepath.Join(filepath.Dir(p), "cleanup-control"), []byte("keep"), mode); err != nil {
						return err
					}
				}
				return os.WriteFile(p, data, mode)
			}
			payload := []byte("updated")
			if tc.writeErr == nil && !tc.leaveStage {
				payload, err = buildICO(iconSizes, branding.BrandColor)
				if err != nil {
					t.Fatal(err)
				}
			}
			if err := writeDefaultICO(dst, payload, write); !errors.Is(err, tc.writeErr) {
				t.Fatalf("write returned %v, want %v", err, tc.writeErr)
			}
			got, err := os.ReadFile(dst)
			want := payload
			if tc.writeErr != nil {
				want = []byte("previous")
			}
			if err != nil || !bytes.Equal(got, want) {
				t.Fatalf("readback differs: got %d bytes, want exact %d-byte payload, read error: %v", len(got), len(want), err)
			}
			fi, err := os.Stat(dst)
			if err != nil {
				t.Fatal(err)
			}
			if fi.Mode().Perm() != old.Mode().Perm() {
				t.Fatalf("mode got %v, want %v", fi.Mode().Perm(), old.Mode().Perm())
			}
			if _, err := os.Stat(staged); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("temporary ICO still present or unknown: %v", err)
			}
			_, err = os.Stat(filepath.Dir(staged))
			if tc.leaveStage && err != nil || !tc.leaveStage && !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("temporary directory state: %v", err)
			}
		})
	}
}
