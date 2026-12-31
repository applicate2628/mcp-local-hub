//go:build windows && cst_vptr_probe

package process

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The manifest is the Go observer's independent readback of the transfer's
// project-plus-Result unit. A path lookup or hash-only scan is insufficient.
func TestCSTD1NoFollowManifestRejectsLinkedSourceRow(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source")
	result := filepath.Join(source, "probe", "Result")
	if err := os.MkdirAll(result, 0o700); err != nil {
		t.Fatal(err)
	}
	project := filepath.Join(source, "probe.cst")
	if err := os.WriteFile(project, []byte("abc"), 0o600); err != nil {
		t.Fatal(err)
	}
	frame := filepath.Join(result, "frame.m3d")
	if err := os.WriteFile(frame, []byte("def"), 0o600); err != nil {
		t.Fatal(err)
	}
	manifest, err := cstD1NoFollowBundle(project, false)
	if err != nil || len(manifest.Rows) != 2 || manifest.Rows[0].Path != "probe.cst" ||
		manifest.Rows[0].SHA256 != "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" {
		t.Fatalf("safe source readback failed: manifest=%+v err=%v", manifest, err)
	}
	outside := filepath.Join(root, "outside.bin")
	if err := os.WriteFile(outside, []byte("outside sentinel"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(frame); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(outside, frame); err != nil {
		t.Fatal(err)
	}
	_, err = cstD1NoFollowBundle(project, false)
	if err == nil || !strings.Contains(err.Error(), "multi_link") {
		t.Fatalf("outside hardlink was read as a source row: %v", err)
	}
}

type cstD1ManifestRow struct {
	Path, Type, Stream, SHA256 string
	Size, ModifiedNS           int64
}

type cstD1Manifest struct {
	Rows            []cstD1ManifestRow
	AggregateSHA256 string
}
