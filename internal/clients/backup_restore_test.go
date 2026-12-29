package clients

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gofrs/flock"
)

// TestFindLatestBackupSkipsSentinel locks in the fix for the lexicographic
// sort pitfall: the pristine `-original` sentinel shares the
// `.bak-mcp-local-hub-` prefix with timestamped backups but must never be
// returned by findLatestBackup. "original" sorts AFTER any digit-prefixed
// timestamp (letters > digits in ASCII), so without the explicit skip the
// function would hand back the pristine copy and a `rollback` would
// silently revert all the way to the first-ever install instead of the
// most recent change.
func TestFindLatestBackupSkipsSentinel(t *testing.T) {
	dir := t.TempDir()
	live := filepath.Join(dir, "config.json")

	// The live file isn't read by findLatestBackup, but the test mirrors
	// how the caller constructs the base prefix (filepath.Base of live).
	if err := os.WriteFile(live, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	write := func(suffix string) string {
		p := live + ".bak-mcp-local-hub-" + suffix
		if err := os.WriteFile(p, []byte("{}"), 0600); err != nil {
			t.Fatal(err)
		}
		return p
	}

	_ = write("original")              // pristine sentinel
	_ = write("20260101-000000")       // first timestamped
	newest := write("20260418-030645") // most recent — expected result
	_ = write("20260215-120000")       // middle

	got, err := findLatestBackup(live)
	if err != nil {
		t.Fatalf("findLatestBackup: %v", err)
	}
	if got != newest {
		t.Errorf("got %q, want %q (lexicographic sort picked %q instead — sentinel leaked?)",
			filepath.Base(got), filepath.Base(newest), filepath.Base(got))
	}
}

// TestFindLatestBackupAcceptsCollisionSuffixedBackups locks in the fable
// acceptance MEDIUM-1 fix: nextBackupPath appends a "-%09d" collision counter
// when two backups of the same file land within one second, and rollback's
// latest-backup scan must SEE those names. Before the fix the counter form
// failed the bare time.Parse gate and was skipped — `mcphub rollback` then
// silently restored the second-newest snapshot (or found no backup at all if
// pruning had kept only counter-suffixed names).
func TestFindLatestBackupAcceptsCollisionSuffixedBackups(t *testing.T) {
	dir := t.TempDir()
	live := filepath.Join(dir, "config.json")
	if err := os.WriteFile(live, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	write := func(suffix string) string {
		p := live + ".bak-mcp-local-hub-" + suffix
		if err := os.WriteFile(p, []byte("{}"), 0600); err != nil {
			t.Fatal(err)
		}
		return p
	}

	_ = write("original")
	_ = write("20260708-153000")                 // same-second bare form (older)
	newest := write("20260708-153000-000000002") // same-second collision form (newer)
	_ = write("20260708-152959")                 // earlier second
	_ = write("20260708-153000-bogus")           // malformed counter — must be ignored
	_ = write("20260708-1530")                   // malformed timestamp — must be ignored

	got, err := findLatestBackup(live)
	if err != nil {
		t.Fatalf("findLatestBackup: %v", err)
	}
	if got != newest {
		t.Errorf("got %q, want the collision-suffixed newest %q",
			filepath.Base(got), filepath.Base(newest))
	}
}

// TestFindLatestBackupNoBackups exercises the empty-result path (no
// sentinel, no timestamped backups) so the function returns "" not error.
func TestFindLatestBackupNoBackups(t *testing.T) {
	dir := t.TempDir()
	live := filepath.Join(dir, "config.json")
	if err := os.WriteFile(live, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := findLatestBackup(live)
	if err != nil {
		t.Fatalf("findLatestBackup: %v", err)
	}
	if got != "" {
		t.Errorf("expected empty string (no backups), got %q", got)
	}
}

// TestFindLatestBackupSentinelOnly covers the case where only the pristine
// sentinel exists (user has installed but never changed anything). Since
// we skip the sentinel, findLatestBackup must return "" — `rollback`
// without --original then prints "no backup found, skipping" and leaves
// the pristine copy untouched.
func TestFindLatestBackupSentinelOnly(t *testing.T) {
	dir := t.TempDir()
	live := filepath.Join(dir, "config.json")
	if err := os.WriteFile(live, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(live+".bak-mcp-local-hub-original", []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := findLatestBackup(live)
	if err != nil {
		t.Fatalf("findLatestBackup: %v", err)
	}
	if got != "" {
		t.Errorf("expected empty (only sentinel present), got %q", got)
	}
}

func TestFindLatestBackupSkipsInvalidAndNonRegularEntries(t *testing.T) {
	dir := t.TempDir()
	live := filepath.Join(dir, "config.json")
	if err := os.WriteFile(live, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	base := live + ".bak-mcp-local-hub-"
	if err := os.Mkdir(base+"99999999-999999", 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(base+"not-a-timestamp", []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	want := base + "20260418-030645"
	if err := os.WriteFile(want, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}

	got, err := findLatestBackup(live)
	if err != nil {
		t.Fatalf("findLatestBackup: %v", err)
	}
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestRestoreConfigBackupSnapshotsAndReplacesUnderOneLock(t *testing.T) {
	live := filepath.Join(t.TempDir(), "config.json")
	backup := live + backupSuffixPrefix + "20260101-000000"
	before := []byte("{\r\n \"before\": true, \"mcpServers\": {}\r\n}\r\n")
	source := []byte("{\r\n \"restored\": true, \"mcpServers\": {}\r\n}\r\n")
	if err := os.WriteFile(live, before, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(backup, source, 0600); err != nil {
		t.Fatal(err)
	}
	client := newLockingClient(&claudeCode{path: live})

	atReplacement := make(chan struct{})
	allowReplacement := make(chan struct{})
	previousWriter := WriteConfigFile
	WriteConfigFile = func(path string, data []byte) error {
		if path == live && string(data) == string(source) {
			close(atReplacement)
			<-allowReplacement
		}
		return previousWriter(path, data)
	}
	t.Cleanup(func() { WriteConfigFile = previousWriter })

	type releaseObservation struct {
		data []byte
		err  error
	}
	releases := make(chan releaseObservation, 3)
	previousUnlock := configFlockUnlockFn
	configFlockUnlockFn = func(fl *flock.Flock) error {
		if fl.Path() == live+".lock" {
			data, err := os.ReadFile(live)
			releases <- releaseObservation{data, err}
		}
		return previousUnlock(fl)
	}
	t.Cleanup(func() { configFlockUnlockFn = previousUnlock })

	type restoreOutcome struct {
		result BackupRestoreResult
		err    error
	}
	restored := make(chan restoreOutcome, 1)
	go func() {
		result, err := RestoreConfigBackup(client, BackupRestoreRequest{
			Source: RestoreSelectedBackup, Path: backup, SnapshotBeforeRestore: true,
		})
		restored <- restoreOutcome{result, err}
	}()
	select {
	case <-atReplacement:
	case result := <-restored:
		t.Fatalf("restore completed before reaching replacement: %+v", result)
	}

	// The competing adapter must read the restored config before applying
	// its edit. Capture the first release's bytes to catch any lock gap
	// without relying on either goroutine being scheduled in that gap.
	competitor := make(chan error, 1)
	competing := make(chan struct{})
	go func() {
		close(competing)
		competitor <- client.AddEntry(MCPEntry{Name: "competitor", URL: "http://127.0.0.1:1/mcp"})
	}()
	<-competing
	close(allowReplacement)
	outcome := <-restored
	competitorErr := <-competitor
	if outcome.err != nil || competitorErr != nil {
		t.Fatalf("restore=%v competitor=%v", outcome.err, competitorErr)
	}
	firstRelease := <-releases
	if firstRelease.err != nil || string(firstRelease.data) != string(source) || len(releases) != 1 {
		t.Fatalf("first release bytes=%q read error=%v further releases=%d", firstRelease.data, firstRelease.err, len(releases))
	}
	snapshot, err := os.ReadFile(outcome.result.SnapshotPath)
	if err != nil || string(snapshot) != string(before) {
		t.Fatalf("snapshot bytes=%q read error=%v", snapshot, err)
	}
	got, err := os.ReadFile(live)
	if err != nil || !bytes.Contains(got, []byte("\"restored\"")) || !bytes.Contains(got, []byte("\"competitor\"")) {
		t.Fatalf("final bytes=%q read error=%v", got, err)
	}
}

func TestRestoreConfigBackupRetainsSnapshotOnWriteFailure(t *testing.T) {
	live := filepath.Join(t.TempDir(), "config.json")
	backup := live + backupSuffixPrefix + "20260101-000000"
	const before = "exact current bytes\r\n"
	const source = "exact selected bytes\n"
	if err := os.WriteFile(live, []byte(before), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(backup, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	client := newLockingClient(&claudeCode{path: live})

	writer := WriteConfigFile
	t.Cleanup(func() { WriteConfigFile = writer })
	injected := errors.New("injected before replacement")
	WriteConfigFile = func(path string, data []byte) error { return injected }
	req := BackupRestoreRequest{Source: RestoreSelectedBackup, Path: backup, SnapshotBeforeRestore: true}
	result, err := RestoreConfigBackup(client, req)
	if !errors.Is(err, injected) || result.BackupPath != backup || result.SnapshotPath == "" {
		t.Fatalf("restore result=%+v error=%v", result, err)
	}
	for path, expect := range map[string]string{live: before, backup: source, result.SnapshotPath: before} {
		got, err := os.ReadFile(path)
		if err != nil || string(got) != expect {
			t.Fatalf("%s bytes=%q read error=%v", filepath.Base(path), got, err)
		}
	}

	WriteConfigFile = writer
	if _, err := RestoreConfigBackup(client, req); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(live)
	if err != nil || string(got) != source {
		t.Fatalf("retry bytes=%q read error=%v", got, err)
	}
}

func TestRestoreConfigBackupPreservesPochiOwnership(t *testing.T) {
	for _, tc := range []struct {
		name      string
		live      string
		wantError bool
	}{
		{"unrelated", "{\"theme\":\"dark\"}\r\n", true},
		{"pochi config", "{\"mcp\":{},\"theme\":\"dark\"}\r\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			live := filepath.Join(t.TempDir(), "config.json")
			selected := live + backupSuffixPrefix + "20260101-000000"
			const source = "{\"mcp\":{},\"restored\":true}\n"
			for path, data := range map[string]string{live: tc.live, selected: source} {
				if err := os.WriteFile(path, []byte(data), 0600); err != nil {
					t.Fatal(err)
				}
			}
			client := newLockingClient(&pochiClient{jsonMCPClient: &jsonMCPClient{
				path: live, clientName: "pochi", serversKey: "mcp",
			}})
			result, err := RestoreConfigBackup(client, BackupRestoreRequest{
				Source: RestoreSelectedBackup, Path: selected, SnapshotBeforeRestore: true,
			})
			data, readErr := os.ReadFile(live)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if tc.wantError {
				if err == nil || !strings.Contains(err.Error(), "lacks top-level") || result.SnapshotPath != "" || string(data) != tc.live {
					t.Fatalf("foreign live bytes=%q result=%+v error=%v", data, result, err)
				}
				if _, statErr := os.Lstat(live + originalSentinelSuffix); !os.IsNotExist(statErr) {
					t.Fatalf("foreign config created a pristine copy: %v", statErr)
				}
				return
			}
			if err != nil || string(data) != source {
				t.Fatalf("live bytes=%q result=%+v error=%v", data, result, err)
			}
			snapshot, err := os.ReadFile(result.SnapshotPath)
			if err != nil || string(snapshot) != tc.live {
				t.Fatalf("snapshot bytes=%q error=%v", snapshot, err)
			}
		})
	}
}

func TestRestoreConfigBackupReportsAppliedReleaseFailure(t *testing.T) {
	live := filepath.Join(t.TempDir(), "config.json")
	selected := live + backupSuffixPrefix + "20260101-000000"
	const prior = "previous\r\n"
	const source = "restored\n"
	for path, data := range map[string]string{live: prior, selected: source} {
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	lockPath := live + ".lock"
	injected := errors.New("injected release confirmation failure")
	unlock := configFlockUnlockFn
	var stranded *flock.Flock
	configFlockUnlockFn = func(fl *flock.Flock) error {
		if fl.Path() == lockPath {
			stranded = fl
			return injected
		}
		return unlock(fl)
	}
	t.Cleanup(func() {
		configFlockUnlockFn = unlock
		if stranded != nil {
			if err := stranded.Unlock(); err != nil {
				t.Error(err)
			}
		}
		unconfirmedConfigLockReleasesMu.Lock()
		delete(unconfirmedConfigLockReleases, lockPath)
		unconfirmedConfigLockReleasesMu.Unlock()
	})
	client := newLockingClient(&claudeCode{path: live})
	result, err := RestoreConfigBackup(client, BackupRestoreRequest{
		Source: RestoreSelectedBackup, Path: selected, SnapshotBeforeRestore: true,
	})
	if !result.Applied || result.SnapshotPath == "" || !errors.Is(err, injected) ||
		ClassifyClientMutation(err) != ClientMutationAppliedReleaseUnconfirmed {
		t.Fatalf("restore=%+v error=%v", result, err)
	}
	for path, want := range map[string]string{live: source, result.SnapshotPath: prior} {
		got, readErr := os.ReadFile(path)
		if readErr != nil || string(got) != want {
			t.Fatalf("%s bytes=%q read error=%v", filepath.Base(path), got, readErr)
		}
	}
}
