//go:build windows

package cli

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"testing"
)

// This is detached DATA for the real persistence codec. The synthetic member
// identities are never acquired or used to move files. Unlike the wire-only
// arm fixture, this complete prepared/setup journal passes the production
// semantic validator and unchanged cold decoder before every measurement.
func canonicalEntryJournalPersistenceFixture(t testing.TB, members int) windowsProductRecoveryJournalV3 {
	t.Helper()
	e := canonicalEntryJournalCodecFixture(t, members)
	root := filepath.Dir(e.Expected.CanonicalEntry.Path)
	e.Bundle.Effect = "exact-members"
	e.Bundle.Disposition = windowsCanonicalEntryDispositionV2{State: "transferred", Transferred: true}
	e.Moves = []windowsCanonicalEntryMoveRecordV2{}
	var productStage string
	for i := range e.Bundle.Members {
		member := &e.Bundle.Members[i]
		member.Staged.File.Path = fmt.Sprintf(".codec-stage-%04d", i)
		aside := fmt.Sprintf(".codec-successor-%04d", i)
		member.SuccessorAsideRelative = &aside
		member.PriorAbsence.ParentRelative = ""
		switch member.Member {
		case e.Expected.CanonicalEntryRelativePath:
			e.StagedEntry.Path = filepath.Join(root, member.Staged.File.Path)
		case e.Expected.ProductRelativePath:
			productStage = filepath.Join(root, member.Staged.File.Path)
		}
	}
	j := windowsProductRecoveryJournalV3{
		EntryBundle: &e, Schema: WindowsProductRecoverySchemaV3, TransactionID: e.TransactionID,
		Phase: WindowsProductRecoveryPrepared, Mode: WindowsProductPairModeSetup,
		Product:          windowsProductRecoveryArtifactV3{Target: e.Expected.Product.Path, NewSHA256: e.Expected.Product.SHA256, BaselineAsides: []windowsProductRecoveryAsideV3{}},
		LegacyWindowless: windowsProductRecoveryLegacyWindowlessV3{Target: filepath.Join(root, "mcphub-windowless.exe"), BaselineAsides: []windowsProductRecoveryAsideV3{}},
		Receipts: windowsProductRecoveryReceiptsV3{
			V3: windowsProductPairRecoveryReceipt{Path: filepath.Join(root, "state", UpgradeReceiptSchemaV3+".json")},
			V2: windowsProductPairRecoveryReceipt{Path: filepath.Join(root, "state", UpgradeReceiptSchemaV2+".json")},
		},
		Tasks:  WindowsProductPairTaskRecovery{StoreRoot: filepath.Join(root, "tasks"), Backups: []WindowsProductPairTaskBackup{}},
		Staged: windowsProductRecoveryStagedV3{Path: productStage, SHA256: e.Expected.Product.SHA256},
	}
	if err := validateWindowsProductRecoveryJournalV3(j); err != nil {
		t.Fatal("invalid detached persistence fixture", err)
	}
	raw, err := json.MarshalIndent(j, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := decodeWindowsProductRecoveryJournalV3(append(raw, '\n'))
	if err != nil || !reflect.DeepEqual(decoded, j) {
		t.Fatalf("cold persistence fixture roundtrip: %v", err)
	}
	return j
}

func TestCanonicalEntryJournalPersistenceFixture(t *testing.T) {
	for _, members := range []int{8, 943} {
		t.Run(fmt.Sprintf("members_%d", members), func(t *testing.T) {
			_ = canonicalEntryJournalPersistenceFixture(t, members)
		})
	}
}

func BenchmarkCanonicalEntryJournalPersistence(b *testing.B) {
	for _, members := range []int{8, 943} {
		b.Run(fmt.Sprintf("members_%d", members), func(b *testing.B) {
			journal := canonicalEntryJournalPersistenceFixture(b, members)
			raw, err := encodeWindowsProductRecoveryJournalV3(journal)
			if err != nil {
				b.Fatal(err)
			}
			b.Logf("synthetic_prepared_setup_members=%d raw_bytes=%d raw_sha256=%x", members, len(raw), sha256.Sum256(raw))
			allowance, err := NewWindowsProductJournalAllowance(defaultWindowsProductJournalMaxBytes)
			if err != nil {
				b.Fatal(err)
			}
			var stored []byte
			write := func(_ string, value []byte) error { stored = append([]byte(nil), value...); return nil }
			read := func(string) ([]byte, error) { return append([]byte(nil), stored...), nil }
			journalPath := filepath.Join(filepath.Dir(journal.EntryBundle.Expected.CanonicalEntry.Path), "codec-journal.json")
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				if err := persistWindowsProductRecoveryJournalV3(context.Background(), allowance, journalPath, journal, write, read); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
