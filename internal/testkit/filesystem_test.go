package testkit

import (
	"maps"
	"os"
	"path/filepath"
	"testing"
)

func TestSnapshotTreeEmptyDirectory(t *testing.T) {
	root := t.TempDir()
	parent := filepath.Join(root, "parent")
	if err := os.Mkdir(parent, 0700); err != nil {
		t.Fatal(err)
	}
	before := SnapshotTree(t, root)
	child := filepath.Join(parent, "empty")
	if err := os.Mkdir(child, 0700); err != nil {
		t.Fatal(err)
	}
	created := SnapshotTree(t, root)
	if maps.Equal(before, created) {
		t.Fatal("creating an empty child left the snapshot unchanged")
	}
	if err := os.Remove(child); err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(before, SnapshotTree(t, root)) {
		t.Fatal("removing the empty child did not restore the snapshot")
	}
}
