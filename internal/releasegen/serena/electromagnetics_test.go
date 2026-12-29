package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const electromagneticsFixtureCommit = "1111111111111111111111111111111111111111"

func writeElectromagneticsFixture(t *testing.T, root string) {
	t.Helper()
	writeTestFile(t, filepath.Join(root, electromagneticsDescriptorPath), "source_commit: "+electromagneticsFixtureCommit+"\n")
	for _, server := range []string{"cst", "hfss"} {
		manifest := fmt.Sprintf("name: %s\nkind: global\ntransport: stdio-bridge\ncommand: uvx\nbase_args:\n  - \"--from\"\n  - \"git+https://github.com/applicate2628/mcp-local-hub.git@%s#subdirectory=servers/electromagnetics-mcp\"\n  - \"mcphub-%s-mcp\"\n", server, electromagneticsFixtureCommit, server)
		writeTestFile(t, filepath.Join(root, "servers", server, "manifest.yaml"), manifest)
	}
}

func TestElectromagneticsSourceCommitProjectsToBothManifests(t *testing.T) {
	const newCommit = "2222222222222222222222222222222222222222"
	root := t.TempDir()
	writeCurrentSerenaFixture(t, root)
	if err := Generate(root); err != nil {
		t.Fatal(err)
	}
	before := snapshotExistingProjectionTargets(t, root)
	descriptor := filepath.Join(root, electromagneticsDescriptorPath)
	paths := []string{"servers/cst/manifest.yaml", "servers/hfss/manifest.yaml"}

	writeTestFile(t, descriptor, "source_commit: "+newCommit+"\n")
	if err := Check(root); err == nil || !strings.Contains(err.Error(), paths[0]) {
		t.Fatalf("Check must detect CST drift: %v", err)
	}
	writeTestFile(t, filepath.Join(root, paths[0]), strings.ReplaceAll(string(before[paths[0]]), electromagneticsFixtureCommit, newCommit))
	if err := Check(root); err == nil || !strings.Contains(err.Error(), paths[1]) {
		t.Fatalf("Check must detect HFSS drift: %v", err)
	}
	writeTestFile(t, filepath.Join(root, paths[0]), string(before[paths[0]]))
	if err := Generate(root); err != nil {
		t.Fatal(err)
	}
	if err := Check(root); err != nil {
		t.Fatal(err)
	}
	for _, relative := range paths {
		got, err := os.ReadFile(filepath.Join(root, relative))
		if err != nil {
			t.Fatal(err)
		}
		want := bytes.ReplaceAll(before[relative], []byte(electromagneticsFixtureCommit), []byte(newCommit))
		if !bytes.Equal(got, want) {
			t.Fatalf("generated %s changed fields beyond the source commit", relative)
		}
	}
	writeTestFile(t, descriptor, "source_commit: "+electromagneticsFixtureCommit+"\n")
	if err := Generate(root); err != nil {
		t.Fatal(err)
	}
	if err := Check(root); err != nil {
		t.Fatal(err)
	}
	for relative, got := range snapshotExistingProjectionTargets(t, root) {
		if !bytes.Equal(got, before[relative]) {
			t.Fatalf("reverting the descriptor did not restore %s", relative)
		}
	}
}
