package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

func TestConnectedTrailDependenciesVerifyNestedHoistedAndAliasedPackages(t *testing.T) {
	root := t.TempDir()
	rootRelease := connectedTrailDependencyRelease{name: "@trailhq/trail-code", version: "1.2.3"}
	top := writeConnectedTrailDependencyFixture(t, root, "", `{
		"name":"@trailhq/trail-code","version":"1.2.3",
		"dependencies":{"outer":"^0.2.0","shared":"^1.0.0","parser":"npm:web-tree-sitter@0.22.2"},
		"optionalDependencies":{"missing-platform":"1.0.0"},
		"peerDependencies":{"optional-peer":">=5 <9"},"peerDependenciesMeta":{"optional-peer":{"optional":true}}
	}`)
	outer := writeConnectedTrailDependencyFixture(t, root, "node_modules/outer", `{
		"name":"outer","version":"0.2.3","bin":{"outer-cmd":"index.js"},
		"dependencies":{"shared":"^2.0.0","helper":"~1.0.2","parser":"npm:web-tree-sitter@0.22.2"},
		"peerDependencies":{"shared":"^1.0.0"}}`)
	sharedOne := writeConnectedTrailDependencyFixture(t, root, "node_modules/shared", `{"name":"shared","version":"1.2.0"}`)
	sharedTwo := writeConnectedTrailDependencyFixture(t, root, "node_modules/outer/node_modules/shared", `{"name":"shared","version":"2.1.0"}`)
	helper := writeConnectedTrailDependencyFixture(t, root, "node_modules/helper", `{"name":"helper","version":"1.0.7"}`)
	parser := writeConnectedTrailDependencyFixture(t, root, "node_modules/parser", `{"name":"web-tree-sitter","version":"0.22.2"}`)
	writeConnectedTrailDependencyFixture(t, root, "node_modules/outer/node_modules/parser", `{"name":"web-tree-sitter","version":"0.22.2"}`)
	for _, suffix := range []string{"", ".cmd", ".ps1"} {
		writeConnectedTrailDependencyFile(t, root, "node_modules/.bin/outer-cmd"+suffix, "generated fixture")
	}
	writeConnectedTrailDependencyFile(t, root, "node_modules/.package-lock.json", "{}")
	publishers := map[string]connectedTrailDependencyFixture{
		"outer@0.2.3": outer, "shared@1.2.0": sharedOne, "shared@2.1.0": sharedTwo, "web-tree-sitter@0.22.2": parser,
		"helper@1.0.7": helper,
	}
	var mu sync.Mutex
	calls := make(map[string]int)
	fetch := func(_ context.Context, name, version string) (map[string]connectedTrailPackageEntry, []byte, error) {
		key := name + "@" + version
		mu.Lock()
		calls[key]++
		mu.Unlock()
		fixture, found := publishers[key]
		if !found {
			return nil, nil, fmt.Errorf("unexpected publisher request %q", key)
		}
		return fixture.entries, fixture.raw, nil
	}
	local, paths, err := qualifyConnectedTrailDependencies(t.Context(), root, top.entries, rootRelease, fetch)
	if err != nil || local == "" || !slices.IsSorted(paths) || len(calls) != len(publishers) || calls["web-tree-sitter@0.22.2"] != 1 {
		t.Fatalf("qualified dependency inventory missing: files=%v calls=%v err=%v", paths, calls, err)
	}
	for _, relative := range []string{"package.json", "node_modules/parser/index.js", "node_modules/helper/index.js", "node_modules/outer/node_modules/shared/index.js"} {
		if !slices.Contains(paths, relative) {
			t.Errorf("publisher-qualified file missing: %s", relative)
		}
	}
	for _, relative := range []string{"node_modules/.bin/outer-cmd.cmd", "node_modules/.package-lock.json"} {
		if slices.Contains(paths, relative) {
			t.Errorf("generated package manager file received publisher authority: %s", relative)
		}
	}
	reread, err := readConnectedTrailPackage(t.Context(), root, top.entries)
	if err != nil || reread != local {
		t.Fatalf("unchanged local dependency inventory failed readback: %v", err)
	}
	writeConnectedTrailDependencyFile(t, root, "node_modules/outer/node_modules/shared/index.js", "tampered fixture")
	if _, _, err := qualifyConnectedTrailDependencies(t.Context(), root, top.entries, rootRelease, fetch); err == nil || !strings.Contains(err.Error(), "differs from its official archive") {
		t.Fatalf("modified nested dependency was accepted: %v", err)
	}
}

func TestConnectedTrailDependenciesRefuseParentFallbackAndUnreachablePackages(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "trail")
	release := connectedTrailDependencyRelease{name: "@trailhq/trail-code", version: "1.2.3"}
	fetch := func(context.Context, string, string) (map[string]connectedTrailPackageEntry, []byte, error) {
		return nil, nil, errors.New("publisher should not be consulted")
	}
	top := writeConnectedTrailDependencyFixture(t, root, "", `{"name":"@trailhq/trail-code","version":"1.2.3","dependencies":{"external":"1.0.0"}}`)
	writeConnectedTrailDependencyFixture(t, parent, "node_modules/external", `{"name":"external","version":"1.0.0"}`)
	if _, _, err := qualifyConnectedTrailDependencies(t.Context(), root, top.entries, release, fetch); err == nil || !strings.Contains(err.Error(), "required dependency is missing") {
		t.Fatalf("parent dependency fallback was accepted: %v", err)
	}
	top = writeConnectedTrailDependencyFixture(t, root, "", `{"name":"@trailhq/trail-code","version":"1.2.3"}`)
	writeConnectedTrailDependencyFixture(t, root, "node_modules/external", `{"name":"external","version":"1.0.0"}`)
	if _, _, err := qualifyConnectedTrailDependencies(t.Context(), root, top.entries, release, fetch); err == nil || !strings.Contains(err.Error(), "unqualified path") {
		t.Fatalf("unreachable dependency was accepted: %v", err)
	}
}

func TestConnectedTrailDependencyVersionMatchesWaveRanges(t *testing.T) {
	for _, test := range []struct {
		spec, version string
		matches       bool
	}{
		{"^0.1.0", "0.1.5", true}, {"^0.1.0", "0.2.0", false}, {"~1.0.2", "1.0.8", true},
		{"^3.25 || ^4.0", "4.5.0", true}, {">=3.972.0 <4", "3.980.1", true},
		{">=5 <9", "9.0.0", false}, {">=5 <9", "8.2.1", true}, {">=5.0.2", "5.0.1", false},
		{"1.2.3-beta.1", "1.2.3-beta.1", true},
	} {
		if matches, err := connectedTrailDependencyVersionMatches(test.spec, test.version); err != nil || matches != test.matches {
			t.Errorf("match %s against %s = %v, %v", test.version, test.spec, matches, err)
		}
	}
	for _, spec := range []string{"file:../outside", "latest", "https://outside.example/p.tgz", "!=1.2.3", "==1.2.3"} {
		if _, err := connectedTrailDependencyVersionMatches(spec, "1.2.3"); err == nil {
			t.Errorf("unsupported dependency selector accepted: %q", spec)
		}
	}
}

type connectedTrailDependencyFixture struct {
	entries map[string]connectedTrailPackageEntry
	raw     []byte
}

func writeConnectedTrailDependencyFixture(t *testing.T, root, prefix, manifest string) connectedTrailDependencyFixture {
	t.Helper()
	fixture := connectedTrailDependencyFixture{entries: make(map[string]connectedTrailPackageEntry), raw: []byte(manifest)}
	for relative, body := range map[string]string{"package.json": manifest, "index.js": "publisher fixture"} {
		writeConnectedTrailDependencyFile(t, root, path.Join(prefix, relative), body)
		digest := sha256.Sum256([]byte(body))
		fixture.entries[relative] = connectedTrailPackageEntry{size: int64(len(body)), digest: hex.EncodeToString(digest[:])}
	}
	return fixture
}

func writeConnectedTrailDependencyFile(t *testing.T, root, relative, body string) {
	t.Helper()
	physical := filepath.Join(root, filepath.FromSlash(relative))
	if err := os.MkdirAll(filepath.Dir(physical), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(physical, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}
