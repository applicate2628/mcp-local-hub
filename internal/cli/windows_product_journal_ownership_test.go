//go:build windows

package cli

import (
	"bytes"
	"strings"
	"testing"
)

func TestWindowsProductJournalReadbackKeepsEncoderBytes(t *testing.T) {
	_, journal, _ := canonicalPendingValidationFixture(t, WindowsProductRecoveryPrepared)
	for _, tc := range []struct {
		name         string
		storeChanged bool
	}{
		{"stored_bytes_changed", true},
		{"writer_reused_buffer_after_storing", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stored []byte
			writes, reads := 0, 0
			err := persistWindowsProductRecoveryJournalV3(t.Context(), productJournalFixtureAllowance(), "unused", journal,
				func(_ string, raw []byte) error {
					writes++
					if len(raw) == 0 || raw[len(raw)-1] != '\n' {
						t.Fatal("expected a newline-terminated journal")
					}
					stored = bytes.Clone(raw)
					// Whitespace changes preserve the decoded value but violate byte identity.
					raw[len(raw)-1] = ' '
					if tc.storeChanged {
						stored = bytes.Clone(raw)
					}
					return nil
				}, func(string) ([]byte, error) {
					reads++
					return stored, nil
				})
			if writes != 1 || reads != 1 {
				t.Fatalf("journal write/read calls = %d/%d, want 1/1", writes, reads)
			}
			if tc.storeChanged {
				if err == nil || !strings.Contains(err.Error(), "exact-byte readback differs") {
					t.Fatalf("changed stored bytes accepted or misclassified: %v", err)
				}
			} else if err != nil {
				t.Fatalf("unchanged stored bytes rejected after writer buffer reuse: %v", err)
			}
		})
	}
}
