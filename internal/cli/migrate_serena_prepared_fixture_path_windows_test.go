//go:build windows && serena_qualification && test_state_path_env

package cli

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestSerenaQualificationWorkingDirectoryBudget(t *testing.T) {
	volume := filepath.VolumeName(t.TempDir())
	if len(volume) != 2 || volume[1] != ':' {
		t.Fatalf("qualification path fixture requires a local drive volume, got %q", volume)
	}
	root := volume + string(filepath.Separator)
	runRoot := filepath.Join(root, "qualification-run")
	for _, test := range []struct {
		name     string
		stateDir string
		wantErr  bool
	}{
		{name: "short-retained-case", stateDir: filepath.Join(runRoot, "retained-state")},
		{name: "ascii-at-limit", stateDir: root + strings.Repeat("a", 96)},
		{name: "ascii-over-limit", stateDir: root + strings.Repeat("a", 97), wantErr: true},
		{name: "surrogate-pair-at-limit", stateDir: root + strings.Repeat("a", 94) + "\U0001F642"},
		{name: "surrogate-pair-over-limit", stateDir: root + strings.Repeat("a", 95) + "\U0001F642", wantErr: true},
		{
			name: "short-run-root-with-original-temp-name-still-too-long",
			stateDir: filepath.Join(runRoot, "tmp",
				"TestMigrateSerena_CatalogDynamicPool_RuntimeLegacyMissing_Proceeds"[:64]+"4294967295",
				"002", "hardened-parent"),
			wantErr: true,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := validateSerenaQualificationWorkingDirectoryBudget(test.stateDir)
			if (err != nil) != test.wantErr {
				t.Fatalf("working-directory budget error = %v; want error = %t", err, test.wantErr)
			}
		})
	}
}
