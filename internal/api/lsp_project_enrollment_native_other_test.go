//go:build !windows

package api

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEnrollProjectDemandNativeRefusesUnsupportedObservation(t *testing.T) {
	h := newRegisterHarness(t)
	defer h.restore()
	base := t.TempDir()
	root, selector := trustedDemandRegistryProject(t, base, "project")
	intentPath := writeDemandConfirmationIntentFixture(t)
	ordinaryRoot := projectBindingFixtureDir(t, filepath.Join(base, "ordinary"))
	ordinary := newEnsuredLSPRegistration(WorkspaceKey(ordinaryRoot), ordinaryRoot, "go", "mcp-language-server", 65000)
	writeOrdinaryDemandRegistryFixture(t, NewRegistry(h.regPath), ordinary)
	type preimage struct {
		path string
		info os.FileInfo
		raw  []byte
	}
	var before []preimage
	for _, path := range []string{intentPath, h.regPath} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		before = append(before, preimage{path, info, raw})
	}
	verified, activated := false, false
	release, err := EnrollProjectDemand(t.Context(), root, selector, "go", ProjectEnrollmentOwner{
		Executable: testCanonicalMcphubPathOverride,
		Verify: func(context.Context) error {
			verified = true
			return nil
		},
		Activate: func(context.Context, WorkspaceEntry, SupervisorDaemon, func(context.Context) (WorkspaceEntry, error)) (func(context.Context) error, error) {
			activated = true
			return nil, errors.New("fixture unexpectedly reached activation")
		},
	})
	if release != nil || !verified || activated || err == nil ||
		!strings.Contains(err.Error(), "observed canonical known-folder resolver unavailable on this platform") {
		t.Fatalf("native enrollment did not stop at original intent authority: verified=%t activated=%t err=%v", verified, activated, err)
	}
	for _, original := range before {
		info, err := os.Stat(original.path)
		if err != nil || !os.SameFile(original.info, info) {
			t.Fatalf("native refusal lost or replaced a state file: %v", err)
		}
		raw, err := os.ReadFile(original.path)
		if err != nil || !bytes.Equal(original.raw, raw) {
			t.Fatalf("native refusal changed registry or intent bytes: %v", err)
		}
	}
}

func TestEnrollProjectDemandFixtureDistinguishesLeafAndParentAbsence(t *testing.T) {
	root := hardenedTempDir(t)
	if intent, err := readProjectEnrollmentFixtureIntent(t.Context(), filepath.Join(root, supervisorIntentFileLeaf)); intent != nil || err != nil {
		t.Fatalf("missing intent leaf did not produce clean absence: %v", err)
	}
	if intent, err := readProjectEnrollmentFixtureIntent(t.Context(), filepath.Join(root, "missing-parent", supervisorIntentFileLeaf)); intent != nil || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing intent parent did not retain its error: %v", err)
	}
}
