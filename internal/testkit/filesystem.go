package testkit

import (
	"os"
	"path/filepath"
	"testing"
)

// SnapshotTree records paths relative to root without following symlinks.
// Files retain their size and nanosecond modification time. Subdirectories
// use a negative size marker so only their presence affects the snapshot.
func SnapshotTree(t *testing.T, root string) map[string][2]int64 {
	t.Helper()
	out := map[string][2]int64{}
	err := filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, rerr := filepath.Rel(root, p)
		if rerr != nil {
			return rerr
		}
		if info.IsDir() {
			if rel != "." {
				out[rel] = [2]int64{-1, 0}
			}
			return nil
		}
		out[rel] = [2]int64{info.Size(), info.ModTime().UnixNano()}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	return out
}
