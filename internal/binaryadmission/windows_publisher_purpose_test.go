package binaryadmission

import (
	"bytes"
	"encoding/binary"
	"os"
	"strings"
	"testing"
)

// Byte fixtures test parser separation; they confer no live image authority.
func writePublisherPurposeFixture(t *testing.T, role WindowsArtifactRole, subsystem uint16, epoch string) string {
	t.Helper()
	path := writeWindowsPEVersionFixture(t, WindowsArtifactRoleProduct, "0.4.65", strings.Repeat("a", 40), "2026-12-03T00:00:00Z", false)
	base, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	internalName, filename := "mcphub", "mcphub.exe"
	if role == WindowsArtifactRoleIntegrationPublisher {
		internalName, filename = "mcphub-integration-publisher", "mcphub-integration-publisher.exe"
	}
	children := [][]byte{
		versionStringFixture("ProductName", "mcp-local-hub"),
		versionStringFixture("ProductVersion", "0.4.65"),
		versionStringFixture("PrivateBuild", "mcphub-build-v1;commit="+strings.Repeat("a", 40)+";build_date=2026-12-03T00:00:00Z"),
		versionStringFixture("SpecialBuild", "mcphub-role-v1;role="+string(role)),
		versionStringFixture("InternalName", internalName),
		versionStringFixture("OriginalFilename", filename),
		versionStringFixture("Comments", "fixture\nmcphub-source-v1;sha256="+epoch),
	}
	stringsBlock := versionFixtureBlock("StringFileInfo", nil, 0, 1, versionFixtureBlock("040904B0", nil, 0, 1, children...))
	translation := make([]byte, 4)
	binary.LittleEndian.PutUint16(translation, 0x0409)
	binary.LittleEndian.PutUint16(translation[2:], 0x04b0)
	vars := versionFixtureBlock("VarFileInfo", nil, 0, 1, versionFixtureBlock("Translation", translation, 4, 0))
	fixed := make([]byte, 52)
	binary.LittleEndian.PutUint32(fixed, 0xFEEF04BD)
	binary.LittleEndian.PutUint32(fixed[4:], 0x00010000)
	resource := versionFixtureBlock("VS_VERSION_INFO", fixed, 52, 0, stringsBlock, vars)
	const peOffset, optionalSize, rawOffset, resourceOffset = 0x80, 0xf0, 0x200, 0x80
	raw := append(append([]byte(nil), base[:rawOffset+resourceOffset]...), resource...)
	binary.LittleEndian.PutUint16(raw[peOffset+24+68:], subsystem)
	binary.LittleEndian.PutUint32(raw[peOffset+24+132:], uint32(resourceOffset+len(resource)))
	section := raw[peOffset+24+optionalSize:]
	binary.LittleEndian.PutUint32(section[8:], uint32(resourceOffset+len(resource)))
	binary.LittleEndian.PutUint32(section[16:], uint32(resourceOffset+len(resource)))
	binary.LittleEndian.PutUint32(raw[rawOffset+0x64:], uint32(len(resource)))
	if err = os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestPublisherPurposeAdmissionSeparatesIntegrationFromProduct(t *testing.T) {
	epoch := strings.Repeat("b", 64)
	for _, integration := range []bool{false, true} {
		name, role, subsystem := "ordinary", WindowsArtifactRoleProduct, WindowsGUISubsystem
		if integration {
			name, role, subsystem = "integration", WindowsArtifactRoleIntegrationPublisher, WindowsCUISubsystem
		}
		t.Run(name, func(t *testing.T) {
			path := writePublisherPurposeFixture(t, role, subsystem, epoch)
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			ordinary, ordinaryErr := ParseWindowsPublisherSourceIdentity(raw)
			test, integrationErr := ParseWindowsIntegrationPublisherSourceIdentity(raw)
			// The test image's headers and version resource occupy this prefix. A
			// large overlay can be hash-checked by the caller without the PE parser reading it.
			fromReader, readerErr := ParseWindowsIntegrationPublisherSourceIdentityAt(bytes.NewReader(raw), 64<<20)
			if fromReader != test || (readerErr == nil) != (integrationErr == nil) {
				t.Fatalf("integration identity differs for the bounded PE reader: %v, %v", fromReader, readerErr)
			}
			if integration {
				if ordinaryErr == nil || integrationErr != nil || test.Role != role || test.SourceEpoch != epoch {
					t.Fatalf("purpose readers: ordinary=%v integration=%v", ordinaryErr, integrationErr)
				}
			} else if ordinaryErr != nil || integrationErr == nil || ordinary.Role != role || ordinary.SourceEpoch != epoch {
				t.Fatalf("ordinary compatibility: ordinary=%v integration=%v", ordinaryErr, integrationErr)
			}
			_, productErr := AdmitWindowsRole(WindowsArtifact{Path: path, Role: WindowsArtifactRoleProduct})
			if (productErr != nil) != integration {
				t.Fatalf("ordinary Product admission: %v", productErr)
			}
			priorErr := AdmitWindowsUpgradePrior(path)
			if (priorErr != nil) != integration {
				t.Fatalf("canonical prior admission: %v", priorErr)
			}
		})
	}
}

func TestIntegrationPublisherRejectsWrongSubsystemOrSource(t *testing.T) {
	for _, tc := range []struct {
		name      string
		subsystem uint16
		epoch     string
	}{
		{"gui", WindowsGUISubsystem, strings.Repeat("b", 64)},
		{"missing-source", WindowsCUISubsystem, ""},
		{"uppercase-source", WindowsCUISubsystem, strings.Repeat("B", 64)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := writePublisherPurposeFixture(t, WindowsArtifactRoleIntegrationPublisher, tc.subsystem, tc.epoch)
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = ParseWindowsIntegrationPublisherSourceIdentity(raw); err == nil {
				t.Fatal("invalid integration metadata accepted")
			}
		})
	}
}
