//go:build windows

package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"mcp-local-hub/internal/binaryadmission"
)

// This is detached codec DATA. No Product, native owner, task, process, file
// inventory or install receipt is acquired. The existing snapshot decoder
// still validates the registry, identity and runtime relationships.
func canonicalEntryJournalCodecFixture(t testing.TB, members int) windowsCanonicalEntrySetJournalV2 {
	t.Helper()
	if members < 8 {
		t.Fatal("codec fixture needs Launcher, three core and four component metadata files")
	}
	registry, err := binaryadmission.CompiledWindowsProductRegistry()
	if errors.Is(err, binaryadmission.ErrCompiledWindowsProductRegistryAbsent) {
		t.Skip("current Product journal fixture requires the Windows V4 registry linker input")
	}
	if err != nil {
		t.Fatal(err)
	}
	projection, err := registry.ProjectionSHA256()
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(os.TempDir(), "canonical-entry-codec-fixture")
	targets, err := binaryadmission.CanonicalEntryTargetsV2(filepath.Join(root, "mcphub.exe"))
	if err != nil {
		t.Fatal(err)
	}
	digest := strings.Repeat("a", 64)
	launcherDigest := strings.Repeat("b", 64)
	payload := binaryadmission.RuntimePayloadV1{Schema: binaryadmission.RuntimePayloadSchemaV1, Target: "win32-x64"}
	objects := make(map[string]binaryadmission.RuntimeObjectV1)
	addFile := func(name, hash string, size int64) {
		objects[name] = binaryadmission.RuntimeObjectV1{Path: name, Kind: "file", Size: &size, SHA256: hash}
		for parent := path.Dir(name); parent != "."; parent = path.Dir(parent) {
			objects[parent] = binaryadmission.RuntimeObjectV1{Path: parent, Kind: "directory"}
		}
	}
	for _, id := range []string{"python", "uv"} {
		contentID, err := binaryadmission.RuntimeComponentContentID(payload.Target, digest, digest)
		if err != nil {
			t.Fatal(err)
		}
		prefix := "runtimes/" + id + "/" + contentID
		component := binaryadmission.RuntimeComponentV1{ID: id, DescriptorPath: prefix + "/release.yaml", DescriptorSHA256: digest, Root: prefix + "/root", Inventory: prefix + "/inventory.json", TreeSHA256: digest}
		payload.Components = append(payload.Components, component)
		addFile(component.DescriptorPath, digest, 1)
		addFile(component.Inventory, digest, 1)
		objects[component.Root] = binaryadmission.RuntimeObjectV1{Path: component.Root, Kind: "directory"}
	}
	payloadRaw, err := binaryadmission.CanonicalRuntimeJSON(payload)
	if err != nil {
		t.Fatal(err)
	}
	identity := binaryadmission.WindowsProductIdentityV2{
		Schema: "windows-product-identity-v2", Role: binaryadmission.WindowsArtifactRoleProduct,
		Filename: "mcphub.exe", Subsystem: 2, Machine: 0x8664,
		Version: "0.1.0", Commit: strings.Repeat("c", 40), BuildDate: "2026-01-01T00:00:00Z",
		SHA256: digest, SourceEpoch: strings.Repeat("d", 64), LauncherSHA256: launcherDigest,
		RuntimePayloadPath: "runtime-payload.json", RuntimePayloadSHA256: binaryadmission.RuntimeDigest(payloadRaw),
	}
	identityRaw, err := binaryadmission.CanonicalRuntimeJSON(identity)
	if err != nil {
		t.Fatal(err)
	}
	addFile(path.Base(registry.Artifacts[0].Filename), digest, 1)
	addFile(filepath.Base(targets.IdentityPath), binaryadmission.RuntimeDigest(identityRaw), int64(len(identityRaw)))
	addFile(identity.RuntimePayloadPath, identity.RuntimePayloadSHA256, int64(len(payloadRaw)))
	for i := 0; i < members-8; i++ {
		addFile(fmt.Sprintf("%s/Lib/site-packages/codec_fixture/module_%04d.py", payload.Components[0].Root, i), digest, int64(i+1))
	}
	inventory := binaryadmission.RuntimeInventoryV1{Schema: binaryadmission.RuntimeInventorySchemaV1, Target: payload.Target}
	for _, object := range objects {
		inventory.Objects = append(inventory.Objects, object)
	}
	sort.Slice(inventory.Objects, func(i, j int) bool { return inventory.Objects[i].Path < inventory.Objects[j].Path })
	inventoryRaw, err := binaryadmission.CanonicalRuntimeJSON(inventory)
	if err != nil {
		t.Fatal(err)
	}
	expected := binaryadmission.WindowsCanonicalEntrySetSnapshotV2{
		Schema: binaryadmission.WindowsCanonicalEntrySetSchemaV2, BuildID: strings.Repeat("e", 32), RegistryProjectionSHA256: projection,
		CanonicalEntryRelativePath: registry.Artifacts[1].Filename, ProductRelativePath: registry.Artifacts[0].Filename,
		IdentityRelativePath: filepath.ToSlash(filepath.Join(filepath.Base(targets.BundlePath), filepath.Base(targets.IdentityPath))),
		ReverseProjection:    binaryadmission.WindowsCanonicalEntryReverseProjectionV1,
		CanonicalEntry:       binaryadmission.WindowsCanonicalEntryFileV1{Path: targets.CanonicalEntryPath, SHA256: launcherDigest},
		Product:              binaryadmission.WindowsCanonicalEntryFileV1{Path: targets.ProductPath, SHA256: digest},
		Identity:             binaryadmission.WindowsCanonicalEntryFileV1{Path: targets.IdentityPath, SHA256: binaryadmission.RuntimeDigest(identityRaw)},
		Machine:              0x8664, ProductArtifact: binaryadmission.WindowsArtifact{Path: targets.ProductPath, Role: identity.Role, Version: identity.Version, Commit: identity.Commit, BuildDate: identity.BuildDate, SHA256: digest, Machine: identity.Machine, Subsystem: identity.Subsystem},
		IdentityBytes: identityRaw, BundleRelativePath: filepath.Base(targets.BundlePath), BundleInventory: inventory.Objects,
		BundleTreeSHA256: binaryadmission.RuntimeDigest(inventoryRaw), RuntimePayload: binaryadmission.WindowsCanonicalEntryFileV1{Path: registry.RuntimePayload.Filename, SHA256: identity.RuntimePayloadSHA256}, RuntimePayloadBytes: payloadRaw,
	}
	if err := binaryadmission.ValidateWindowsCanonicalEntrySetSnapshotV2(expected); err != nil {
		t.Fatal("invalid detached codec fixture", err)
	}
	j := windowsCanonicalEntrySetJournalV2{
		Schema: binaryadmission.WindowsCanonicalEntrySetSchemaV2, TransactionID: strings.Repeat("f", 32), Expected: expected,
		CanonicalEntry: windowsProductRecoveryArtifactV3{Target: targets.CanonicalEntryPath, NewSHA256: launcherDigest, BaselineAsides: []windowsProductRecoveryAsideV3{}},
		StagedEntry:    windowsProductRecoveryStagedV3{Path: filepath.Join(root, "stage", "mcphub.exe"), SHA256: launcherDigest},
		Bundle: windowsCanonicalEntryBundleJournalV2{RelativePath: expected.BundleRelativePath, BeforeKind: binaryadmission.WindowsCanonicalEntryBeforeAbsentV2,
			Disposition: windowsCanonicalEntryDispositionV2{State: "open"}, Effect: "prepared", Members: []windowsCanonicalEntryMemberJournalV2{}, Directories: []windowsCanonicalEntryDirectoryJournalV2{}},
		Moves: []windowsCanonicalEntryMoveRecordV2{}, Cleanup: []windowsCanonicalEntryCleanupV2{},
	}
	plan := []binaryadmission.RuntimeObjectV1{{Path: expected.CanonicalEntryRelativePath, Kind: "file", SHA256: launcherDigest}}
	for _, object := range inventory.Objects {
		if object.Kind == "file" {
			object.Path = path.Join(expected.BundleRelativePath, object.Path)
			plan = append(plan, object)
		}
	}
	sort.Slice(plan, func(i, j int) bool { return plan[i].Path < plan[j].Path })
	parent := binaryadmission.WindowsCanonicalEntryDirectoryIdentityV1{VolumeSerialNumber: 3, FileIndexHigh: 5, FileIndexLow: 7, CreationTime: uint64(1)<<63 + 17}
	for i, file := range plan {
		aside := path.Join(".codec-successor", file.Path)
		size := int64(1)
		if file.Size != nil {
			size = *file.Size
		}
		j.Bundle.Members = append(j.Bundle.Members, windowsCanonicalEntryMemberJournalV2{
			Member: file.Path, PriorAbsence: &binaryadmission.WindowsCanonicalEntryMemberAbsenceV2{ParentRelative: path.Dir(file.Path), ParentIdentity: parent, MissingRelative: file.Path},
			Staged: &binaryadmission.WindowsCanonicalEntryMemberEvidenceV2{Member: file.Path, File: binaryadmission.WindowsCanonicalEntryFileV1{Path: filepath.Join(root, "stage", filepath.FromSlash(file.Path)), SHA256: file.SHA256},
				NativeIdentity: binaryadmission.WindowsCanonicalEntryFileIdentityV2{VolumeSerialNumber: 3, FileIndexHigh: 11, FileIndexLow: uint32(i + 1), CreationTime: ^uint64(0)}, ParentIdentity: parent, Size: size},
			SuccessorAsideRelative: &aside,
		})
		j.Moves = append(j.Moves, windowsCanonicalEntryMoveRecordV2{Member: file.Path, SourceRelative: aside, DestinationRelative: file.Path, Attempted: true, NativeStatusKnown: true, Applied: true, Readback: true})
	}
	if len(j.Bundle.Members) != members {
		t.Fatalf("member fixture count = %d, want %d", len(j.Bundle.Members), members)
	}
	return j
}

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

func TestCanonicalEntryJournalEncodingCallbackIsolation(t *testing.T) {
	for _, scenario := range []string{"success", "writer_buffer_reused", "writer_and_input_changed", "input_changed", "readback_changed"} {
		t.Run(scenario, func(t *testing.T) {
			journal := canonicalEntryJournalPersistenceFixture(t, 8)
			want, err := encodeWindowsProductRecoveryJournalV3(journal)
			if err != nil {
				t.Fatal(err)
			}
			var stored []byte
			err = persistWindowsProductRecoveryJournalV3(productJournalFixtureContext(), productJournalFixtureAllowance(), "unused", journal,
				func(_ string, value []byte) error {
					if scenario == "writer_and_input_changed" {
						changed := bytes.ReplaceAll(value, []byte("18446744073709551615"), []byte("18446744073709551614"))
						if bytes.Equal(changed, value) || len(changed) != len(value) {
							t.Fatal("fixture did not change native identity bytes")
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
					return append([]byte(nil), stored...), nil
				})
			wantSuccess := scenario == "success" || scenario == "writer_buffer_reused"
			if (err == nil) != wantSuccess {
				t.Fatalf("callback %s: %v", scenario, err)
			}
			if wantSuccess && !bytes.Equal(stored, want) {
				t.Fatal("success did not preserve encoder bytes")
			}
		})
	}
}

func TestCanonicalEntryJournalEncodingPreservesCallbackErrors(t *testing.T) {
	journal := canonicalEntryJournalPersistenceFixture(t, 8)
	want := errors.New("original callback failure")
	readCalled := false
	if err := persistWindowsProductRecoveryJournalV3(productJournalFixtureContext(), productJournalFixtureAllowance(), "unused", journal,
		func(string, []byte) error { return want }, func(string) ([]byte, error) { readCalled = true; return nil, nil }); !errors.Is(err, want) || readCalled {
		t.Fatal("writer failure or barrier ordering changed", err)
	}
	if err := persistWindowsProductRecoveryJournalV3(productJournalFixtureContext(), productJournalFixtureAllowance(), "unused", journal,
		func(string, []byte) error { return nil }, func(string) ([]byte, error) { return nil, want }); !errors.Is(err, want) {
		t.Fatal("reader failure changed", err)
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
