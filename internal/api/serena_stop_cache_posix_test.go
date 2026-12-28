//go:build !windows

package api

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"

	"mcp-local-hub/internal/api/apitest"
)

func TestReadSerenaUnifiedStopForTask_SameMetadata(t *testing.T) {
	for _, scenario := range []string{"atomic_replacement", "bounded_in_place", "locked_mutation"} {
		t.Run(scenario, func(t *testing.T) {
			dir := apitest.HardenedTempDir(t)
			defer SetDaemonStateRootForTest(dir)()
			path := filepath.Join(dir, supervisorIntentFileLeaf)
			original := canonicalIntentTaskKey(`\mcp-local-hub-serena-cache-a`)
			updated := canonicalIntentTaskKey(`\mcp-local-hub-serena-cache-b`)

			a := NewAPI()
			stamp := time.Unix(1_700_000_000, 0)
			if err := a.WriteSerenaIdleStop(original, stamp); err != nil {
				t.Fatalf("seed idle stop: %v", err)
			}
			if err := os.Chtimes(path, stamp, stamp); err != nil {
				t.Fatalf("set original mtime: %v", err)
			}
			before := statOpenedSerenaStopFixture(t, path)
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read fixture: %v", err)
			}
			marker := []byte("mcp-local-hub-serena-cache-a")
			if bytes.Count(raw, marker) != 1 {
				t.Fatal("fixture must contain exactly one original stop")
			}
			replacement := bytes.Replace(raw, marker, []byte("mcp-local-hub-serena-cache-b"), 1)

			assertIdle := func(task string) {
				t.Helper()
				got, err := readSerenaUnifiedStopForTask(task)
				if err != nil || got.Desired != IntentDesiredStopped || got.Reason != IntentReasonIdle {
					t.Fatalf("idle stop for %q: got %+v, err %v", task, got, err)
				}
			}
			assertIdle(original)

			atomicReplacement := scenario == "atomic_replacement"
			if atomicReplacement {
				next := filepath.Join(dir, "replacement.json")
				if err := WriteStateFileBytesLockHeld(next, replacement); err != nil {
					t.Fatalf("write replacement: %v", err)
				}
				if err := os.Chtimes(next, stamp, before.ModTime()); err != nil {
					t.Fatalf("set replacement mtime: %v", err)
				}
				if err := os.Rename(next, path); err != nil {
					t.Fatalf("replace fixture: %v", err)
				}
			} else {
				if err := os.WriteFile(path, replacement, 0o600); err != nil {
					t.Fatalf("write in place: %v", err)
				}
				if err := os.Chtimes(path, stamp, before.ModTime()); err != nil {
					t.Fatalf("restore original mtime: %v", err)
				}
			}
			after := statOpenedSerenaStopFixture(t, path)
			if after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) ||
				os.SameFile(before, after) == atomicReplacement {
				t.Fatal("fixture did not retain metadata and establish the requested object identity")
			}

			if scenario == "locked_mutation" {
				assertIdle(original) // The passive view is deliberately stale.
				ok, err := a.ClearStopIntentIfReason(updated, IntentReasonIdle, "test")
				if err != nil || !ok {
					t.Fatalf("clear new idle stop under lease: ok=%v err=%v", ok, err)
				}
				if len(ReadSupervisorIntentForTest(t, dir).Stops) != 0 {
					t.Fatal("compare-and-clear must act on the new on-disk stop, not the memo")
				}
				return
			}
			if scenario == "bounded_in_place" {
				for i := 0; i < 31; i++ {
					assertIdle(original)
				}
			}
			got, err := readSerenaUnifiedStopForTask(original)
			if err != nil {
				t.Fatalf("refresh stop: %v", err)
			}
			if got.Desired != "" {
				t.Fatalf("same-metadata %s left an obsolete idle stop: %+v", scenario, got)
			}
			assertIdle(updated)
		})
	}
}

func statOpenedSerenaStopFixture(t *testing.T, path string) os.FileInfo {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("open fixture: %v", err)
	}
	info, statErr := f.Stat()
	closeErr := f.Close()
	if statErr != nil || closeErr != nil {
		t.Fatalf("stat/close fixture: %v / %v", statErr, closeErr)
	}
	return info
}
