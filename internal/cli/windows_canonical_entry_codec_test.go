//go:build windows

package cli

import (
	"bytes"
	"encoding/json"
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

func canonicalEntryJournalCodecBytes(t testing.TB, journal windowsCanonicalEntrySetJournalV2) []byte {
	t.Helper()
	// Use the real outer serializer, including retained Launcher's null stage.
	raw, err := json.MarshalIndent(windowsProductRecoveryJournalV3{EntryBundle: &journal}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatal(err)
	}
	return envelope["entry_set"]
}

func TestCanonicalEntryJournalCodecRoundTrip(t *testing.T) {
	for _, retained := range []bool{false, true} {
		t.Run(fmt.Sprintf("retained_launcher_%v", retained), func(t *testing.T) {
			want := canonicalEntryJournalCodecFixture(t, 8)
			if retained {
				want.Bundle.Retained = &windowsCanonicalEntryRetainedRuntimeV2{MembersSHA256: strings.Repeat("1", 64), Singletons: []string{want.Expected.CanonicalEntryRelativePath}}
				want.StagedEntry = windowsProductRecoveryStagedV3{}
			}
			raw := canonicalEntryJournalCodecBytes(t, want)
			var got windowsCanonicalEntrySetJournalV2
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(want, got) {
				t.Fatal("codec changed nullability, empty collections or 64-bit native identities")
			}
			if got.Bundle.Members[0].Staged.NativeIdentity.CreationTime != ^uint64(0) {
				t.Fatal("native identity lost integer precision")
			}
		})
	}
}

func TestCanonicalEntryJournalCodecRejectsMalformed(t *testing.T) {
	want := canonicalEntryJournalCodecFixture(t, 8)
	var compact bytes.Buffer
	if err := json.Compact(&compact, canonicalEntryJournalCodecBytes(t, want)); err != nil {
		t.Fatal(err)
	}
	base := compact.Bytes()
	var baseline windowsCanonicalEntrySetJournalV2
	if err := json.Unmarshal(base, &baseline); err != nil || !reflect.DeepEqual(want, baseline) {
		t.Fatal("malformed-case baseline must first decode without loss", err)
	}
	nativeRaw, err := json.Marshal(want.Bundle.Members[0].Staged.NativeIdentity)
	if err != nil {
		t.Fatal(err)
	}
	stagedRaw, err := json.Marshal(want.StagedEntry)
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct{ name, from, to string }{
		{"missing_root", `"transaction_id":"` + want.TransactionID + `",`, ""},
		{"unknown_descendant", `"members":[{`, `"members":[{"foreign":true,`},
		{"wrongcase_descendant", `"native_identity":`, `"Native_identity":`},
		{"escaped_duplicate_descendant", `"file":{"path":`, `"file":{"p\u0061th":"duplicate","path":`},
		{"required_null", `"native_identity":` + string(nativeRaw), `"native_identity":null`},
		{"missing_descendant", `"native_identity":` + string(nativeRaw) + `,`, ""},
		{"wrong_scalar_type", `"creation_time":18446744073709551615`, `"creation_time":"18446744073709551615"`},
		{"numeric_overflow", `"creation_time":18446744073709551615`, `"creation_time":1e1000`},
		{"wrong_array_type", `"cleanup":[]`, `"cleanup":{}`},
		{"retained_null", `"effect":"prepared"`, `"retained":null,"effect":"prepared"`},
		{"unretained_null_stage", `"staged_entry":` + string(stagedRaw), `"staged_entry":null`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if !bytes.Contains(base, []byte(tc.from)) {
				t.Fatalf("mutation anchor absent: %s", tc.from)
			}
			raw := bytes.Replace(base, []byte(tc.from), []byte(tc.to), 1)
			got := canonicalEntryJournalCodecFixture(t, 8)
			before, err := json.Marshal(got)
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(raw, &got); err == nil {
				t.Fatal("malformed current journal accepted")
			}
			after, err := json.Marshal(got)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatal("failed decode mutated its receiver", err)
			}
		})
	}
	for _, raw := range [][]byte{[]byte("null"), []byte("[]"), append(append([]byte(nil), base...), []byte(" {}")...)} {
		got := want
		if err := json.Unmarshal(raw, &got); err == nil || !reflect.DeepEqual(want, got) {
			t.Fatal("null, non-object or trailing record accepted or mutated the receiver", err)
		}
	}
}

func TestCanonicalEntryJournalCodecStandaloneReceipt(t *testing.T) {
	wire := canonicalEntryReceiptWire(t)
	entry := wire["entry_set"].(map[string]any)
	entry["schema"] = binaryadmission.WindowsCanonicalEntrySetSchemaV2
	wire["admission"] = UpgradeAdmissionCanonicalEntryProductV2
	raw, err := json.Marshal(wire)
	if err != nil {
		t.Fatal(err)
	}
	var receipt UpgradeReceiptV3
	if err := json.Unmarshal(raw, &receipt); err != nil {
		t.Fatal("valid standalone current receipt rejected", err)
	}
	entryRaw, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	duplicate := bytes.Replace(entryRaw, []byte(`"transaction_id":`), []byte(`"transact\u0069on_id":"duplicate","transaction_id":`), 1)
	bad := bytes.Replace(raw, entryRaw, duplicate, 1)
	before, err := json.Marshal(receipt)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(bad, &receipt); err == nil {
		t.Fatal("standalone receipt lost escaped-duplicate rejection")
	}
	after, err := json.Marshal(receipt)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("failed standalone receipt decode mutated its receiver", err)
	}
}

func BenchmarkCanonicalEntryJournalCodec(b *testing.B) {
	for _, members := range []int{8, 943} {
		b.Run(fmt.Sprintf("members_%d", members), func(b *testing.B) {
			want := canonicalEntryJournalCodecFixture(b, members)
			raw := canonicalEntryJournalCodecBytes(b, want)
			b.Logf("detached fixture: members=%d raw_bytes=%d raw_sha256=%s", members, len(raw), binaryadmission.RuntimeDigest(raw))
			b.SetBytes(int64(len(raw)))
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				var got windowsCanonicalEntrySetJournalV2
				if err := json.Unmarshal(raw, &got); err != nil {
					b.Fatal(err)
				}
				if !reflect.DeepEqual(want, got) {
					b.Fatal("codec roundtrip changed the journal")
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(len(raw)), "raw-B")
			b.ReportMetric(float64(members), "members")
		})
	}
}
