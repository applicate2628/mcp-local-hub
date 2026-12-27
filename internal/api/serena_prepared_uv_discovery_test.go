package api

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestPreparedSerenaUVDiscovery(t *testing.T) {
	// These ordinary files prove selection only. They are never executed and
	// provide no native image, version, interpreter, or package qualification.
	name := "uv"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	candidate := func(directory string) string {
		t.Helper()
		path := filepath.Join(directory, name)
		if err := os.WriteFile(path, []byte("discovery-only fixture\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	first, second, fallback, ambient := candidate(t.TempDir()), candidate(t.TempDir()), candidate(t.TempDir()), candidate(t.TempDir())
	empty := t.TempDir()
	t.Setenv("PATH", filepath.Dir(ambient))
	literalDirectory := filepath.Join(t.TempDir(), "$SERENA_UV_DISCOVERY_TEST_SEGMENT")
	if err := os.Mkdir(literalDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	literal := candidate(literalDirectory)
	t.Setenv("SERENA_UV_DISCOVERY_TEST_SEGMENT", "expanded")

	for _, tc := range []struct {
		name     string
		pathDirs []string
		hints    []string
		want     string
		useHints bool
	}{
		{
			name:     "qualified-path-before-hints-and-ambient",
			pathDirs: []string{filepath.Dir(first), filepath.Dir(second)},
			hints:    []string{filepath.Dir(fallback)},
			want:     first,
		},
		{
			name:     "qualified-path-order",
			pathDirs: []string{filepath.Dir(second), filepath.Dir(first)},
			hints:    []string{filepath.Dir(fallback)},
			want:     second,
		},
		{
			name:     "qualified-path-is-literal",
			pathDirs: []string{literalDirectory},
			hints:    []string{filepath.Dir(fallback)},
			want:     literal,
		},
		{
			name:     "hints-after-qualified-path-miss",
			pathDirs: []string{empty},
			hints:    []string{empty, filepath.Dir(fallback)},
			want:     fallback,
			useHints: true,
		},
		{
			name:     "missing-does-not-search-ambient-path",
			pathDirs: []string{empty},
			hints:    []string{empty},
			useHints: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			execution := SerenaPreparationEnvironment{values: []string{"PATH=" + strings.Join(tc.pathDirs, string(os.PathListSeparator))}}
			hintCalls := 0
			got, err := discoverPreparedSerenaUV(context.Background(), execution, func() []string {
				hintCalls++
				return tc.hints
			})
			if hintCalls > 1 || (hintCalls == 1) != tc.useHints {
				t.Fatalf("bootstrap hints consulted %d times, want use %t", hintCalls, tc.useHints)
			}
			if tc.want == "" {
				if err == nil || got != "" || !errors.Is(err, exec.ErrNotFound) || !strings.Contains(err.Error(), "SERENA_RUNTIME_INSTALL_NEEDED") {
					t.Fatalf("missing UV: got path %q, error %v", got, err)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("UV selection: got path %q, error %v; want %q", got, err, tc.want)
			}
		})
	}

	t.Run("cancelled-before-selection", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		execution := SerenaPreparationEnvironment{values: []string{"PATH=" + filepath.Dir(first)}}
		got, err := discoverPreparedSerenaUV(ctx, execution, func() []string {
			t.Fatal("cancelled discovery consulted bootstrap metadata")
			return nil
		})
		if got != "" || !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled UV discovery: got path %q, error %v", got, err)
		}
	})

	t.Run("empty-path-elements-do-not-search-working-directory", func(t *testing.T) {
		t.Chdir(t.TempDir())
		if err := os.WriteFile(name, []byte("unqualified working-directory fixture\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		qualified := candidate(t.TempDir())
		hinted := candidate(t.TempDir())
		for _, tc := range []struct {
			name, path, want string
		}{
			{"leading-empty", string(os.PathListSeparator) + filepath.Dir(qualified), qualified},
			{"trailing-empty", filepath.Dir(qualified) + string(os.PathListSeparator), qualified},
			{"empty-falls-back-to-hint", "", hinted},
		} {
			t.Run(tc.name, func(t *testing.T) {
				execution := SerenaPreparationEnvironment{values: []string{"PATH=" + tc.path}}
				got, err := discoverPreparedSerenaUV(context.Background(), execution, func() []string {
					return []string{filepath.Dir(hinted)}
				})
				if err != nil || got != tc.want {
					t.Fatalf("PATH %q selected %q, error %v; want %q", tc.path, got, err, tc.want)
				}
			})
		}
	})
}

func TestPreparedSerenaUVHintRootMetadata(t *testing.T) {
	volumeRoot := string(os.PathSeparator)
	if runtime.GOOS == "windows" {
		volumeRoot = "C:" + volumeRoot
	}
	literalRoot := filepath.Join(volumeRoot, "profile", "$literal-root")
	sep := string(os.PathSeparator)
	for _, tc := range []struct {
		name  string
		root  string
		found bool
		want  string
	}{
		{"empty", "", true, ""},
		{"missing", literalRoot, false, ""},
		{"relative", "profile", true, ""},
		{"unclean", literalRoot + sep + ".", true, ""},
		{"volume-root", volumeRoot, true, filepath.Join(volumeRoot, "bin")},
		{"literal-dollar", literalRoot, true, filepath.Join(literalRoot, "bin")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lookups := 0
			resolve := preparedSerenaUVHintResolver(func(name string) (string, bool) {
				if name != "PROFILE" {
					t.Fatalf("looked up %q rather than the catalogue root", name)
				}
				lookups++
				return tc.root, tc.found
			})
			if got := resolve("$PROFILE" + sep + "bin"); got != tc.want {
				t.Fatalf("resolved hint %q, want %q", got, tc.want)
			}
			wantScripts := ""
			if tc.want != "" {
				wantScripts = filepath.Join(tc.root, "Scripts")
			}
			if got := resolve("${PROFILE}" + sep + "Scripts"); got != wantScripts || lookups != 1 {
				t.Fatalf("second hint %q, want %q; root consulted %d times", got, wantScripts, lookups)
			}
		})
	}
}

func TestPreparedSerenaUVHintChecksBeforeProbe(t *testing.T) {
	volumeRoot := string(os.PathSeparator)
	if runtime.GOOS == "windows" {
		volumeRoot = "C:" + volumeRoot
	}
	literal := filepath.Join(volumeRoot, "profile", "$literal")
	want := filepath.Join(literal, "uv")
	var probes []string
	got, err := findPreparedSerenaUVHint(context.Background(),
		[]string{"relative", literal + string(os.PathSeparator) + ".", literal}, []string{"uv"},
		func(candidate string) bool {
			probes = append(probes, candidate)
			return true
		})
	if err != nil || got != want || len(probes) != 1 || probes[0] != want {
		t.Fatalf("discovery got %q, %v, probed %q; want only %q", got, err, probes, want)
	}
}
