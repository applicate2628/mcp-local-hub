//go:build windows

package binary_discovery

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"testing/fstest"
)

func TestWindowsDefaultHintsBindBeforePythonDirectoryRead(t *testing.T) {
	const pythonTemplate = "${LOCALAPPDATA}\\Programs\\Python"
	const firstDefault = "C:\\msys64\\ucrt64\\bin"
	const literalRoot = "C:\\Profile\\$literal\\Programs\\Python"

	for _, root := range []string{"", literalRoot} {
		var reads []string
		got := windowsDefaultHints(func(template string) string {
			switch template {
			case firstDefault:
				return template
			case pythonTemplate:
				return root
			default:
				return ""
			}
		}, func(directory string) ([]os.DirEntry, error) {
			reads = append(reads, directory)
			return fs.ReadDir(fstest.MapFS{
				"Python3Fixture/Scripts/marker": {},
			}, ".")
		})

		wantHints := []string{firstDefault}
		var wantReads []string
		if root != "" {
			wantReads = []string{root}
			dir := filepath.Join(root, "Python3Fixture")
			wantHints = append(wantHints, dir, filepath.Join(dir, "Scripts"))
		}
		if !slices.Equal(reads, wantReads) || !slices.Equal(got, wantHints) {
			t.Fatalf("resolved root %q: read %q and returned %q; want %q and %q", root, reads, got, wantReads, wantHints)
		}
	}
}
