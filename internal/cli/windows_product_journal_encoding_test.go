//go:build windows

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestCanonicalEntryJournalEncodingOwnsExpectation(t *testing.T) {
	journal := canonicalEntryJournalPersistenceFixture(t, 8)
	encoded, err := encodeRecordedWindowsProductRecoveryJournalV3(journal)
	if err != nil {
		t.Fatal(err)
	}
	want, err := encodeReceivedWindowsProductRecoveryJournalV3(journal)
	if err != nil || !bytes.Equal(want, []byte(encoded.raw)) {
		t.Fatal("private record changed the existing MarshalIndent/newline bytes", err)
	}
	allowance, err := NewWindowsProductJournalAllowance(defaultWindowsProductJournalMaxBytes)
	if err != nil {
		t.Fatal(err)
	}
	var stored []byte
	err = persistEncodedWindowsProductRecoveryJournalV3(context.Background(), allowance, "unused", encoded,
		func(_ string, value []byte) error {
			stored = append([]byte(nil), value...)
			journal.EntryBundle.Bundle.Members[0].Staged.NativeIdentity.CreationTime--
			return nil
		}, func(string) ([]byte, error) { return stored, nil })
	if err == nil || !strings.Contains(err.Error(), "decoded value differs") {
		t.Fatalf("aliased input mutation lost its original mismatch check: %v", err)
	}
}

func TestCanonicalEntryJournalEncodingCallbackIsolation(t *testing.T) {
	for _, scenario := range []string{"success", "writer_buffer_reused", "writer_and_input_changed", "input_changed", "readback_changed"} {
		t.Run(scenario, func(t *testing.T) {
			journal := canonicalEntryJournalPersistenceFixture(t, 8)
			encoded, err := encodeRecordedWindowsProductRecoveryJournalV3(journal)
			if err != nil {
				t.Fatal(err)
			}
			allowance, err := NewWindowsProductJournalAllowance(defaultWindowsProductJournalMaxBytes)
			if err != nil {
				t.Fatal(err)
			}
			var stored []byte
			err = persistEncodedWindowsProductRecoveryJournalV3(context.Background(), allowance, "unused", encoded,
				func(_ string, value []byte) error {
					if scenario == "writer_and_input_changed" {
						changed := bytes.ReplaceAll(value, []byte("18446744073709551615"), []byte("18446744073709551614"))
						if bytes.Equal(changed, value) || len(changed) != len(value) {
							t.Fatal("callback fixture did not change the native identity bytes")
						}
						copy(value, changed)
						for i := range journal.EntryBundle.Bundle.Members {
							journal.EntryBundle.Bundle.Members[i].Staged.NativeIdentity.CreationTime--
						}
					}
					stored = append([]byte(nil), value...)
					if scenario == "writer_buffer_reused" {
						clear(value)
					}
					if scenario == "input_changed" {
						journal.EntryBundle.Bundle.Members[0].Staged.NativeIdentity.CreationTime--
					}
					return nil
				}, func(string) ([]byte, error) {
					if scenario == "readback_changed" {
						return append(stored, '\n'), nil
					}
					return stored, nil
				})
			wantSuccess := scenario == "success" || scenario == "writer_buffer_reused"
			if (err == nil) != wantSuccess {
				t.Fatalf("callback %s: %v", scenario, err)
			}
			if wantSuccess && string(stored) != encoded.raw {
				t.Fatal("success did not preserve encoder bytes")
			}
		})
	}
}

func TestCanonicalEntryJournalEncodingRejectsLossyTypedInput(t *testing.T) {
	for _, scenario := range []string{"null_asides", "invalid_utf8"} {
		t.Run(scenario, func(t *testing.T) {
			journal := canonicalEntryJournalPersistenceFixture(t, 8)
			if scenario == "null_asides" {
				journal.EntryBundle.CanonicalEntry.BaselineAsides = nil
			} else {
				value := "invalid-" + string([]byte{0xff})
				journal.EntryBundle.Bundle.Disposition.CloseError = &value
			}
			// These are precisely gaps that semantic validation alone cannot
			// close. The private record must not normalize them into its proof.
			if err := validateWindowsProductRecoveryJournalV3(journal); err != nil {
				t.Fatal("counterexample no longer reaches the encoding boundary", err)
			}
			encoded, err := encodeRecordedWindowsProductRecoveryJournalV3(journal)
			if err != nil || encoded.raw == "" {
				t.Fatal("existing encoder bytes were not preserved", err)
			}
			allowance, err := NewWindowsProductJournalAllowance(defaultWindowsProductJournalMaxBytes)
			if err != nil {
				t.Fatal(err)
			}
			writes := 0
			err = persistEncodedWindowsProductRecoveryJournalV3(context.Background(), allowance, "unused", encoded,
				func(string, []byte) error {
					writes++
					if scenario == "invalid_utf8" {
						repaired := "invalid-\ufffd"
						journal.EntryBundle.Bundle.Disposition.CloseError = &repaired
					}
					return nil
				}, func(string) ([]byte, error) { return []byte(encoded.raw), nil })
			if err == nil || writes != 0 {
				t.Fatal("unrepresentable input reached a writer callback", err)
			}
		})
	}
}

func TestCanonicalEntryJournalEncodingRejectsMismatchedBinding(t *testing.T) {
	for _, change := range []string{"bytes", "journal"} {
		t.Run(change, func(t *testing.T) {
			journal := canonicalEntryJournalPersistenceFixture(t, 8)
			encoded, err := encodeRecordedWindowsProductRecoveryJournalV3(journal)
			if err != nil {
				t.Fatal(err)
			}
			foreign := canonicalEntryJournalPersistenceFixture(t, 8)
			foreign.EntryBundle.Bundle.Members[0].Staged.NativeIdentity.CreationTime--
			if change == "bytes" {
				raw, err := encodeReceivedWindowsProductRecoveryJournalV3(foreign)
				if err != nil {
					t.Fatal(err)
				}
				encoded.raw = string(raw)
			} else {
				encoded.journal = foreign
			}
			allowance, err := NewWindowsProductJournalAllowance(defaultWindowsProductJournalMaxBytes)
			if err != nil {
				t.Fatal(err)
			}
			err = persistEncodedWindowsProductRecoveryJournalV3(context.Background(), allowance, "unused", encoded,
				func(string, []byte) error { return nil }, func(string) ([]byte, error) { return []byte(encoded.raw), nil })
			if err == nil {
				t.Fatal("independent bytes/value mismatch became a successful readback")
			}
		})
	}
}

func TestCanonicalEntryJournalEncodingKeepsColdStrictness(t *testing.T) {
	journal := canonicalEntryJournalPersistenceFixture(t, 8)
	raw, err := encodeReceivedWindowsProductRecoveryJournalV3(journal)
	if err != nil {
		t.Fatal(err)
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, raw); err != nil {
		t.Fatal(err)
	}
	base := compact.Bytes()
	for name, malformed := range map[string][]byte{
		"escaped_duplicate": bytes.Replace(base, []byte(`"creation_time":18446744073709551615`), []byte(`"creation_time":18446744073709551615,"creation_\u0074ime":1`), 1),
		"inexact_key":       bytes.Replace(base, []byte(`"transaction_id"`), []byte(`"Transaction_ID"`), 2),
		"null_asides":       bytes.Replace(base, []byte(`"baseline_asides":[]`), []byte(`"baseline_asides":null`), -1),
		"trailing":          append(append([]byte(nil), base...), []byte(` {}`)...),
	} {
		t.Run(name, func(t *testing.T) {
			if bytes.Equal(malformed, base) {
				t.Fatal("malformed fixture was unchanged")
			}
			if _, err := decodeWindowsProductRecoveryJournalV3(malformed); err == nil {
				t.Fatal("cold untrusted data bypassed the original strict codec")
			}
		})
	}
}

func TestCanonicalEntryJournalEncodingPreservesCallbackErrors(t *testing.T) {
	journal := canonicalEntryJournalPersistenceFixture(t, 8)
	encoded, err := encodeRecordedWindowsProductRecoveryJournalV3(journal)
	if err != nil {
		t.Fatal(err)
	}
	allowance, err := NewWindowsProductJournalAllowance(defaultWindowsProductJournalMaxBytes)
	if err != nil {
		t.Fatal(err)
	}
	want := errors.New("original callback failure")
	readCalled := false
	if err := persistEncodedWindowsProductRecoveryJournalV3(context.Background(), allowance, "unused", encoded,
		func(string, []byte) error { return want }, func(string) ([]byte, error) { readCalled = true; return nil, nil }); !errors.Is(err, want) || readCalled {
		t.Fatal("writer failure or barrier ordering changed", err)
	}
	if err := persistEncodedWindowsProductRecoveryJournalV3(context.Background(), allowance, "unused", encoded,
		func(string, []byte) error { return nil }, func(string) ([]byte, error) { return nil, want }); !errors.Is(err, want) {
		t.Fatal("reader failure changed", err)
	}

}
