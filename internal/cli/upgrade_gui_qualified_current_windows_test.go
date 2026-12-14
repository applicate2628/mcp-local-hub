//go:build windows

package cli

import (
	"path/filepath"
	"testing"

	"mcp-local-hub/internal/binaryadmission"
)

func TestCurrentQualifiedEntryRejectsMixedInput(t *testing.T) {
	f := loadQualifiedWindowsEntry(t, "MCPHUB_CANONICAL_ENTRY_FIXTURE_REQUIRED", "MCPHUB_CANONICAL_NATIVE_ENTRY_FIXTURE", true)
	if f.current == nil {
		t.Skip("requires the stock current runtime actor fixture")
	}
	different := func(value string) string {
		if value[0] == '0' {
			return "1" + value[1:]
		}
		return "0" + value[1:]
	}
	for _, tc := range []struct {
		name   string
		change func(*windowsCanonicalEntryFixtureInput, *string)
	}{
		{"epoch", func(in *windowsCanonicalEntryFixtureInput, _ *string) { in.SourceEpoch = different(in.SourceEpoch) }},
		{"version", func(in *windowsCanonicalEntryFixtureInput, _ *string) { in.ProductVersion += ".1" }},
		{"build-owner", func(in *windowsCanonicalEntryFixtureInput, _ *string) { in.BuildID = different(in.BuildID) }},
		{"launcher", func(in *windowsCanonicalEntryFixtureInput, _ *string) {
			in.CanonicalEntrySHA256 = different(in.CanonicalEntrySHA256)
		}},
		{"product", func(in *windowsCanonicalEntryFixtureInput, _ *string) { in.ProductSHA256 = different(in.ProductSHA256) }},
		{"identity", func(in *windowsCanonicalEntryFixtureInput, _ *string) {
			in.IdentitySHA256 = different(in.IdentitySHA256)
		}},
		{"runtime", func(_ *windowsCanonicalEntryFixtureInput, runtime *string) { *runtime = different(*runtime) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input, runtime := f.Input, f.currentSnapshot.RuntimePayload.SHA256
			tc.change(&input, &runtime)
			if err := verifyCurrentQualifiedEntry(input, runtime, f.currentSnapshot); err == nil {
				t.Fatal("mixed current tuple accepted")
			}
		})
	}
	wrong, err := binaryadmission.NewWindowsCanonicalEntryBuildBindingV1(different(f.Input.BuildID), f.Input.CanonicalEntrySHA256, f.Input.ReverseProjection)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, entry string
		binding     binaryadmission.WindowsCanonicalEntryBuildBindingV1
	}{
		{"wrong-native-owner", f.currentTargets.CanonicalEntryPath, wrong},
		{"absent-native-entry", filepath.Join(t.TempDir(), binaryadmission.WindowsCanonicalEntryRelativePathV1), f.Binding},
	} {
		t.Run(tc.name, func(t *testing.T) {
			owner, err := binaryadmission.AdmitWindowsCanonicalEntrySetV2(t.Context(), tc.entry, tc.binding)
			if owner != nil {
				t.Cleanup(func() {
					if err := owner.Close(); err != nil {
						t.Error(err)
					}
				})
			}
			if err == nil {
				t.Fatal("unexpected current native admission")
			}
		})
	}
	if err := f.current.VerifyUnchanged(); err != nil {
		t.Fatal("rejected inputs disturbed the retained original", err)
	}
}
