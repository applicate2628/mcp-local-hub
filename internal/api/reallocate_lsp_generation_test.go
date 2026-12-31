package api

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestReallocateLSPRegistrationGeneration(t *testing.T) {
	const first, successor = "first", "second"

	for _, tc := range []struct {
		name            string
		rowID, intentID string
		changedCommand  bool
		freshDispatch   bool
		interrupted     bool
	}{
		{name: "both replaced", rowID: successor, intentID: successor},
		{name: "row replaced", rowID: successor, intentID: first},
		{name: "intent replaced", rowID: first, intentID: successor},
		{name: "command changed", rowID: first, intentID: first, changedCommand: true},
		{name: "matching successor then duplicate", rowID: successor, intentID: successor, freshDispatch: true},
		{name: "interrupted move", rowID: first, intentID: first, interrupted: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := hardenedTempDir(t)
			regPath := filepath.Join(dir, "workspaces.yaml")
			intentPath := filepath.Join(dir, "supervisor-intent.json")
			hub := filepath.Join(dir, "hub-test")
			setPortAvailableForTest(t, map[int]bool{9401: false}, true)

			entry := WorkspaceEntry{
				WorkspaceKey:      WorkspaceKey(dir),
				WorkspacePath:     dir,
				Language:          "go",
				Backend:           "mcp-language-server",
				Port:              9401,
				LSPRegistrationID: first,
			}
			entry.TaskName = LSPTaskNameForWorkspaceLanguage(entry.WorkspaceKey, entry.Language)
			d := BuildSupervisorDaemonForLSP(entry, hub)
			reg := NewRegistry(regPath)
			save := func(e WorkspaceEntry) {
				t.Helper()
				reg.Put(e)
				if err := reg.Save(); err != nil {
					t.Fatalf("save registry: %v", err)
				}
			}
			save(entry)
			seedReallocIntent(t, intentPath, d)

			row := entry
			row.LSPRegistrationID = tc.rowID
			if tc.interrupted {
				row.Port = 9402
			}
			if row.LSPRegistrationID != entry.LSPRegistrationID || row.Port != entry.Port {
				save(row)
			}

			intentEntry := entry
			intentEntry.LSPRegistrationID = tc.intentID
			intentHub := hub
			if tc.changedCommand {
				intentHub = filepath.Join(dir, "hub-other")
			}
			if tc.intentID != first || tc.changedCommand {
				seedReallocIntent(t, intentPath, BuildSupervisorDaemonForLSP(intentEntry, intentHub))
			}
			if tc.freshDispatch {
				d = BuildSupervisorDaemonForLSP(intentEntry, hub)
			}

			paths := [...]string{regPath, intentPath}
			snapshot := func() (data [2][]byte) {
				t.Helper()
				for i, path := range paths {
					b, err := os.ReadFile(path)
					if err != nil {
						t.Fatalf("read %s: %v", filepath.Base(path), err)
					}
					data[i] = b
				}
				return data
			}
			assertRefused := func(before [2][]byte) {
				t.Helper()
				if port, err := ReallocateDynamicPoolPort(regPath, intentPath, d); err == nil {
					t.Errorf("expected reallocation to be refused, got port %d", port)
				}
				after := snapshot()
				for i, path := range paths {
					if !bytes.Equal(before[i], after[i]) {
						t.Errorf("refused reallocation changed %s", filepath.Base(path))
					}
				}
			}

			before := snapshot()
			if !tc.freshDispatch && !tc.interrupted {
				assertRefused(before)
				return
			}

			port, err := ReallocateDynamicPoolPort(regPath, intentPath, d)
			if err != nil {
				t.Fatalf("expected matching dispatch to move: %v", err)
			}
			if port <= 0 || port == entry.Port || port == row.Port {
				t.Errorf("expected a new port, got %d", port)
			}
			after := snapshot()
			for i, path := range paths {
				if bytes.Equal(before[i], after[i]) {
					t.Errorf("successful reallocation did not update %s", filepath.Base(path))
				}
			}
			if tc.freshDispatch {
				d = BuildSupervisorDaemonForLSP(intentEntry, hub)
				assertRefused(after)
			}
		})
	}
}

func TestReallocateLSPPreservesWinningIntent(t *testing.T) {
	for _, name := range []string{"stopped", "replaced"} {
		t.Run(name, func(t *testing.T) {
			dir := hardenedTempDir(t)
			setPortAvailableForTest(t, map[int]bool{9401: false}, true)
			regPath := filepath.Join(dir, "workspaces.yaml")
			intentPath := filepath.Join(dir, "supervisor-intent.json")
			entry := WorkspaceEntry{
				WorkspaceKey:      WorkspaceKey(dir),
				WorkspacePath:     dir,
				Language:          "go",
				Backend:           "mcp-language-server",
				Port:              9401,
				LSPRegistrationID: "first",
			}
			entry.TaskName = LSPTaskNameForWorkspaceLanguage(entry.WorkspaceKey, entry.Language)
			d := BuildSupervisorDaemonForLSP(entry, filepath.Join(dir, "hub-test"))
			reg := NewRegistry(regPath)
			reg.Put(entry)
			if err := reg.Save(); err != nil {
				t.Fatal(err)
			}
			seedReallocIntent(t, intentPath, d)

			read := func(path string) []byte {
				t.Helper()
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				return data
			}
			originalRegistry := read(regPath)

			previous := reallocMutateIntentFn
			t.Cleanup(func() { reallocMutateIntentFn = previous })
			var injected bool
			var winningIntent []byte
			reallocMutateIntentFn = func(path string, mutate func(*SupervisorIntentFile) (bool, error)) error {
				if !injected {
					injected = true
					if bytes.Equal(read(regPath), originalRegistry) {
						t.Fatal("registry update was not staged before intent mutation")
					}
					if err := previous(path, func(f *SupervisorIntentFile) (bool, error) {
						if name == "stopped" {
							f.Stops = map[string]DaemonIntent{
								d.TaskName: {
									Desired:   IntentDesiredStopped,
									Reason:    IntentReasonUserStop,
									UpdatedAt: time.Now().UTC(),
								},
							}
						} else {
							f.Daemons[0].LSPRegistrationID = "second"
						}
						return true, nil
					}); err != nil {
						t.Fatalf("commit winning intent: %v", err)
					}
					winningIntent = read(path)
				}
				return previous(path, mutate)
			}

			if port, err := ReallocateDynamicPoolPort(regPath, intentPath, d); err == nil {
				t.Fatalf("reallocation succeeded with port %d after intent changed", port)
			}
			if !injected {
				t.Fatal("reallocation did not reach the intent mutation seam")
			}
			if !bytes.Equal(read(regPath), originalRegistry) {
				t.Fatal("compensation did not restore the original registry row and its port and registration ID")
			}
			if !bytes.Equal(read(intentPath), winningIntent) {
				t.Fatal("reallocation changed the winning intent")
			}
		})
	}
}

func TestReallocateLSPRejectsEquivalentTaskNameDuplicates(t *testing.T) {
	dir := hardenedTempDir(t)
	entry := WorkspaceEntry{
		WorkspaceKey:      WorkspaceKey(dir),
		WorkspacePath:     dir,
		Language:          "go",
		Backend:           "mcp-language-server",
		Port:              9401,
		LSPRegistrationID: "first",
	}
	entry.TaskName = LSPTaskNameForWorkspaceLanguage(entry.WorkspaceKey, entry.Language)
	d := BuildSupervisorDaemonForLSP(entry, filepath.Join(dir, "hub-test"))
	bare := d
	bare.TaskName = strings.TrimLeft(d.TaskName, `\`)
	d.TaskName = `\` + bare.TaskName

	f := &SupervisorIntentFile{Daemons: []SupervisorDaemon{bare, d}}
	if _, err := checkLSPReallocationIntent(f, d); !errors.Is(err, ErrLSPReallocationStale) {
		t.Fatalf("duplicate task names: got %v, want ErrLSPReallocationStale", err)
	}
	f.Daemons = f.Daemons[:1]
	if index, err := checkLSPReallocationIntent(f, d); err != nil || index != 0 {
		t.Fatalf("single equivalent bare task: got (%d, %v), want (0, nil)", index, err)
	}
}
