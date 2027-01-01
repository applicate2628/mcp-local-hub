//go:build windows

package api

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func TestStateCacheLongPathIsNotAbsence(t *testing.T) {
	root := t.TempDir()
	dir := root
	for len(dir) < windows.MAX_PATH {
		dir = filepath.Join(dir, "long-directory")
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, strings.Repeat("x", 24)+".yaml")
	raw := []byte("workspaces: []")
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	stamp, err := statStateCacheFile(path)
	if err != nil || stamp.size != int64(len(raw)) || stamp.irregular {
		t.Fatalf("long path lost its metadata: %+v %v", stamp, err)
	}
	short := filepath.Join(root, "short.yaml")
	if err := os.WriteFile(short, raw, 0600); err != nil {
		t.Fatal(err)
	}
	control, err := statStateCacheFile(short)
	if err != nil {
		t.Fatal(err)
	}
	if control.matches(control) && !stamp.matches(stamp) {
		t.Fatal("same volume lost identity for long name")
	}
	data, opened, err := readStateCacheFile(path, nil)
	if err != nil || string(data) != string(raw) || !stamp.consistent(opened) || stamp.id != opened.id {
		t.Fatalf("long opened identity: %v", err)
	}
}
