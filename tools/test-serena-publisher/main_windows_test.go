//go:build windows

package main

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func validOptionsForTest(t *testing.T) options {
	t.Helper()
	root := t.TempDir()
	return options{
		checkout:    filepath.Join(root, "source", "checkout"),
		commit:      strings.Repeat("a", 40),
		goPath:      filepath.Join(root, "tools", "go.exe"),
		goRoot:      filepath.Join(root, "tools", "go-root"),
		moduleCache: filepath.Join(root, "cache", "modules"),
		root:        filepath.Join(root, "qualification"),
		timeout:     time.Minute,
	}
}

func TestQualificationBuilderRejectsAmbiguousOrOverlappingInputs(t *testing.T) {
	good := validOptionsForTest(t)
	if err := validateOptions(good, 0); err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*options){
		"unbounded deadline":       func(o *options) { o.timeout = 0 },
		"excessive deadline":       func(o *options) { o.timeout = 11 * time.Minute },
		"noncanonical commit":      func(o *options) { o.commit = strings.Repeat("A", 40) },
		"relative checkout":        func(o *options) { o.checkout = "checkout" },
		"drive-relative checkout":  func(o *options) { o.checkout = filepath.VolumeName(o.checkout) + filepath.Base(o.checkout) },
		"device root":              func(o *options) { o.root = "\\\\?\\" + o.root },
		"UNC root":                 func(o *options) { o.root = "\\\\server\\share\\qualification" },
		"alternate data stream":    func(o *options) { o.goPath += ":stream" },
		"checkout output":          func(o *options) { o.root = filepath.Join(o.checkout, "build") },
		"cache output":             func(o *options) { o.root = filepath.Join(o.moduleCache, "build") },
		"output includes checkout": func(o *options) { o.root = filepath.Dir(o.checkout) },
	} {
		t.Run(name, func(t *testing.T) {
			o := good
			mutate(&o)
			if err := validateOptions(o, 0); err == nil {
				t.Fatal("ambiguous or overlapping input accepted")
			}
		})
	}
	if err := validateOptions(good, 1); err == nil {
		t.Fatal("unbound positional input accepted")
	}
}

func TestQualificationBuildEnvironmentCannotInheritSourceOrTagOverrides(t *testing.T) {
	foreign := t.TempDir()
	t.Setenv("GOFLAGS", "-tags=foreign -overlay="+filepath.Join(foreign, "overlay.json"))
	t.Setenv("GOROOT", filepath.Join(foreign, "toolchain"))
	t.Setenv("GOCACHEPROG", filepath.Join(foreign, "cache.exe"))
	t.Setenv("GO111MODULE", "off")
	t.Setenv("GOEXPERIMENT", "foreign")
	t.Setenv("GOAMD64", "v3")
	t.Setenv("GOFIPS140", "latest")
	t.Setenv("GOPROXY", "https://foreign.invalid,direct")
	t.Setenv("GOPRIVATE", "*")
	t.Setenv("GONOPROXY", "*")
	t.Setenv("GONOSUMDB", "*")
	t.Setenv("APPDATA", filepath.Join(foreign, "config"))
	t.Setenv("LOCALAPPDATA", filepath.Join(foreign, "cache"))
	t.Setenv("TEST_TELEMETRY_DIR", filepath.Join(foreign, "telemetry"))
	t.Setenv("GO_TELEMETRY_CHILD", "1")
	t.Setenv("GO_TELEMETRY_CHILD_UPLOAD", "1")
	t.Setenv("GOWORK", filepath.Join(foreign, "foreign.work"))
	t.Setenv("GOOS", "linux")
	t.Setenv("CGO_ENABLED", "1")
	t.Setenv("MCPHUB_TEST_CHILD_EXIT_CODE", "0")
	o := validOptionsForTest(t)
	got := map[string]string{}
	for _, entry := range buildEnvironment(o) {
		key, value, _ := strings.Cut(entry, "=")
		key = strings.ToUpper(key)
		if strings.HasPrefix(key, "MCPHUB_") {
			t.Fatalf("inherited helper sentinel %s", key)
		}
		if _, ok := got[key]; ok && key != "" {
			t.Fatalf("duplicate environment key %q", key)
		}
		got[key] = value
	}
	for key, want := range map[string]string{
		"GOFLAGS": "", "GOWORK": "off", "GOENV": "off", "GOTOOLCHAIN": "local",
		"GOSUMDB": "off", "GOVCS": "*:off", "CGO_ENABLED": "0",
		"GOOS": "windows", "GOARCH": "amd64", "GOMODCACHE": o.moduleCache,
		"GOROOT": o.goRoot, "GOCACHEPROG": "", "GO111MODULE": "on", "GOEXPERIMENT": "",
		"GOAMD64": "v1", "GOFIPS140": "off",
		"TEST_TELEMETRY_DIR": "", "GO_TELEMETRY_CHILD": "", "GO_TELEMETRY_CHILD_UPLOAD": "",
		"GOPRIVATE": "", "GONOPROXY": "none", "GONOSUMDB": "none",
		"APPDATA": filepath.Join(o.root, "appdata"), "LOCALAPPDATA": filepath.Join(o.root, "localappdata"),
		"GOCACHE": filepath.Join(o.root, "gocache"), "GOTMPDIR": filepath.Join(o.root, "temp"),
	} {
		if got[key] != want {
			t.Errorf("%s=%q, want %q", key, got[key], want)
		}
	}
	assertLocalModuleProxy(t, got["GOPROXY"], o.moduleCache)
	if os.Getenv("MCPHUB_TEST_CHILD_EXIT_CODE") != "0" {
		t.Fatal("child environment selection mutated the parent")
	}
}

func TestQualificationBuildEnvironmentKeepsProxyPathLiteral(t *testing.T) {
	o := validOptionsForTest(t)
	o.moduleCache = filepath.Join(t.TempDir(), "cache space,$literal%value#fragment", "modules")
	var proxy string
	for _, entry := range buildEnvironment(o) {
		if value, ok := strings.CutPrefix(entry, "GOPROXY="); ok {
			proxy = value
		}
	}
	assertLocalModuleProxy(t, proxy, o.moduleCache)
}

func TestQualificationLinksVerifiedWindowsProductRegistry(t *testing.T) {
	const registryPath = "windows-product-artifacts.json"
	registry, err := os.ReadFile(filepath.Join("..", "..", registryPath))
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name      string
		selected  []byte
		onDisk    []byte
		wantError string
	}{
		{name: "selected V4", selected: registry, onDisk: registry},
		{name: "absent", wantError: "required source file missing"},
		{name: "malformed", selected: []byte("{"), onDisk: []byte("{"), wantError: "validate qualification registry"},
		{name: "changed after selection", selected: registry, onDisk: []byte("{"), wantError: "changed source file"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := t.TempDir()
			files := map[string]map[string]string{}
			addSource := func(name string, selected, onDisk []byte) {
				t.Helper()
				hash := sha256.Sum256(selected)
				files[name] = map[string]string{"sha256": hex.EncodeToString(hash[:])}
				if err := os.WriteFile(filepath.Join(source, name), onDisk, 0600); err != nil {
					t.Fatal(err)
				}
			}
			addSource("go.mod", []byte("module test"), []byte("module test"))
			if tc.selected != nil {
				addSource(registryPath, tc.selected, tc.onDisk)
			}
			snapshot, err := json.Marshal(map[string]any{
				"schema": "reused-graphify-source-snapshot-v1",
				"files":  files,
			})
			if err != nil {
				t.Fatal(err)
			}

			sourceInput, flags, err := qualificationLinkerInputs(t.Context(), source, snapshot, strings.Repeat("a", 40), "2026-01-01T00:00:00Z")
			if tc.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantError) || flags != "" || sourceInput.SourceEpoch != "" {
					t.Fatalf("flags and source identity must stay unavailable: flags=%q, source=%+v, error=%v", flags, sourceInput, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			const registrySymbol = "mcp-local-hub/internal/binaryadmission.compiledWindowsProductRegistryBase64="
			for _, flag := range strings.Fields(flags) {
				if encoded, ok := strings.CutPrefix(flag, registrySymbol); ok {
					got, err := base64.StdEncoding.DecodeString(encoded)
					if err != nil || string(got) != string(registry) {
						t.Fatal("linker input must encode the exact selected registry bytes", err)
					}
					return
				}
			}
			t.Fatal("compiled registry missing from linker flags")
		})
	}
}

func assertLocalModuleProxy(t *testing.T, proxy, moduleCache string) {
	t.Helper()
	if strings.ContainsAny(proxy, ",|") {
		t.Fatalf("module path introduced a proxy fallback: %q", proxy)
	}
	if !strings.HasPrefix(proxy, "file:///") || strings.Contains(proxy, " ") {
		t.Fatalf("module proxy is not an escaped local drive URL: %q", proxy)
	}
	parsed, err := url.Parse(proxy)
	if err != nil {
		t.Fatal(err)
	}
	want := "/" + filepath.ToSlash(filepath.Join(moduleCache, "cache", "download"))
	if parsed.Scheme != "file" || parsed.Host != "" || parsed.RawQuery != "" || parsed.Fragment != "" || parsed.Path != want {
		t.Fatalf("local proxy changed its path or transport: %q, parsed %#v, want %q", proxy, parsed, want)
	}
}
