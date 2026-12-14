package api

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gofrs/flock"
)

func tmpSettings(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	return filepath.Join(dir, "gui-preferences.yaml")
}

type guiStopAdmissionContext struct {
	context.Context
	checked chan struct{}
	once    sync.Once
}

func (ctx *guiStopAdmissionContext) Err() error {
	err := ctx.Context.Err()
	ctx.once.Do(func() { close(ctx.checked) })
	return err
}

func TestGUIStopCancellationAfterSettingsWaitCannotCommit(t *testing.T) {
	path := tmpSettings(t)
	caller, cancel := context.WithCancel(context.Background())
	defer cancel()
	ctx := &guiStopAdmissionContext{Context: caller, checked: make(chan struct{})}
	type received struct {
		result GUIOwnerControlResult
		err    error
	}
	done := make(chan received, 1)
	settingsMu.Lock()
	go func() {
		result, err := NewAPI().RecordGUIStopIn(ctx, path, strings.Repeat("d", 64), "cli-quit")
		done <- received{result, err}
	}()
	// The initial actual context check observed nil, but the genuine settings
	// owner is unavailable. Cancel before allowing final semantic admission.
	<-ctx.checked
	cancel()
	settingsMu.Unlock()
	got := <-done
	if got.result.Applied || got.result.NewlyStopped || !errors.Is(got.err, context.Canceled) {
		t.Fatalf("late commit=%#v %v", got.result, got.err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("canceled request wrote intent: %v", err)
	}
}

func TestGUIAutomaticAdmissionRetainsPostAdmissionReleaseFailure(t *testing.T) {
	for _, tc := range []struct {
		name  string
		admit func(*API, func() error) error
	}{
		{"gui", (*API).AdmitGUIAutomaticStart},
		{"autorun", (*API).AdmitGUIAutomaticStartForAutorun},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("LOCALAPPDATA", t.TempDir())
			lockPath := SettingsPath() + ".lock"
			previousUnlock := flockUnlockFn
			releaseCause := errors.New("controlled post-admission release failure")
			var owned *flock.Flock
			flockUnlockFn = func(lock *flock.Flock) error {
				if lock.Path() == lockPath {
					owned = lock
					return releaseCause
				}
				return previousUnlock(lock)
			}
			t.Cleanup(func() {
				flockUnlockFn = previousUnlock
				if owned != nil {
					if err := owned.Unlock(); err != nil {
						t.Error(err)
						return
					}
					if err := owned.Close(); err != nil {
						t.Error(err)
						return
					}
				}
				unconfirmedLockReleasesMu.Lock()
				delete(unconfirmedLockReleases, lockPath)
				unconfirmedLockReleasesMu.Unlock()
			})
			admissions := 0
			err := tc.admit(NewAPI(), func() error { admissions++; return nil })
			var outcome *GUIAutomaticStartError
			if admissions != 1 || !errors.As(err, &outcome) || !outcome.Admitted || !errors.Is(err, ErrLockReleaseUnconfirmed) || !errors.Is(err, releaseCause) {
				t.Fatalf("lost original admission: calls=%d error=%v", admissions, err)
			}
		})
	}
}

func TestGUIOwnerControlPreservesLegacyOffAndUnrelatedSettings(t *testing.T) {
	path := tmpSettings(t)
	a := NewAPI()
	if err := a.WithGUIOwnerControlIn(path, func(c GUIOwnerControl) error {
		if c.RunDesired != GUIRunRunning || c.AutorunEnabled != nil {
			t.Fatalf("legacy = %#v", c)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("read created settings: %v", err)
	}
	if err := mutateRawSettingsMapLocked(path, func(raw map[string]string) error {
		raw["foreign.synthetic"] = "keep"
		raw[GUIAutorunEnabledKey] = "false"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	generation := strings.Repeat("a", 64)
	stopped, err := a.RecordGUIStopIn(context.Background(), path, generation, "tray-quit")
	if err != nil || !stopped.Applied || !stopped.NewlyStopped || stopped.Control.AutorunEnabled == nil || *stopped.Control.AutorunEnabled {
		t.Fatalf("stop=%#v err=%v", stopped, err)
	}
	replayed, err := a.RecordGUIStopIn(context.Background(), path, generation, "tray-quit-and-stop-all")
	if err != nil || !replayed.Applied || replayed.NewlyStopped || !equalGUIOwnerControl(replayed.Control, stopped.Control) {
		t.Fatalf("replay=%#v err=%v", replayed, err)
	}
	for _, key := range []string{GUIRunDesiredKey, GUIAutorunEnabledKey, GUIStopCauseKey, GUIStopGenerationKey} {
		if err := a.SettingsSetIn(path, key, "running"); err == nil {
			t.Fatalf("generic edit admitted %s", key)
		}
	}
	if _, err := a.ResumeGUIOwnerIn(path, GUIOwnerControl{RunDesired: GUIRunRunning}); !errors.Is(err, ErrGUIControlConflict) {
		t.Fatalf("stale resume = %v", err)
	}
	resumed, err := a.ResumeGUIOwnerIn(path, stopped.Control)
	if err != nil || !resumed.Applied || resumed.Control.RunDesired != GUIRunRunning || resumed.Control.StopCause != "" || resumed.Control.StopGeneration != "" || resumed.Control.AutorunEnabled == nil || *resumed.Control.AutorunEnabled {
		t.Fatalf("resume=%#v err=%v", resumed, err)
	}
	raw, err := readRawSettingsMap(path)
	if err != nil || raw["foreign.synthetic"] != "keep" {
		t.Fatalf("unrelated lost: %v %#v", err, raw)
	}
	if err := mutateRawSettingsMapLocked(path, func(raw map[string]string) error { raw[GUIRunDesiredKey] = ""; return nil }); err != nil {
		t.Fatal(err)
	}
	called := false
	if err := a.WithGUIOwnerControlIn(path, func(GUIOwnerControl) error { called = true; return nil }); err == nil || called {
		t.Fatalf("malformed value admitted: %v", err)
	}
}

func TestGUIOwnerControlFinalAdmissionSerializesWithQuit(t *testing.T) {
	for _, tc := range []struct {
		name  string
		admit func(*API, func() error) error
	}{
		{"gui", (*API).AdmitGUIAutomaticStart},
		{"autorun", (*API).AdmitGUIAutomaticStartForAutorun},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("LOCALAPPDATA", t.TempDir())
			a := NewAPI()
			entered, release, launchDone, stopDone := make(chan struct{}), make(chan struct{}), make(chan error, 1), make(chan error, 1)
			go func() { launchDone <- tc.admit(a, func() error { close(entered); <-release; return nil }) }()
			<-entered
			go func() {
				_, err := a.RecordGUIStop(context.Background(), strings.Repeat("b", 64), "cli-quit")
				stopDone <- err
			}()
			close(release)
			if err := <-launchDone; err != nil {
				t.Fatal(err)
			}
			if err := <-stopDone; err != nil {
				t.Fatal(err)
			}
			called := false
			if err := tc.admit(a, func() error { called = true; return nil }); !errors.Is(err, ErrGUIStoppedByUser) || called {
				t.Fatalf("stale launch admitted: %v", err)
			}
		})
	}
}

func TestGUIStopNewlyStoppedFactSerializesAndPreservesAutorun(t *testing.T) {
	path := tmpSettings(t)
	if err := mutateRawSettingsMapLocked(path, func(raw map[string]string) error {
		raw[GUIAutorunEnabledKey] = "true"
		raw["foreign.synthetic"] = "keep"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	type received struct {
		result GUIOwnerControlResult
		err    error
	}
	done := make(chan received, 2)
	for range 2 {
		go func() {
			result, err := NewAPI().RecordGUIStopIn(context.Background(), path, "", "cli-quit-and-stop-all")
			done <- received{result, err}
		}()
	}
	newTransitions := 0
	for range 2 {
		got := <-done
		if got.err != nil || !got.result.Applied || got.result.Control.AutorunEnabled == nil || !*got.result.Control.AutorunEnabled || !got.result.Control.GUIStopIncludesDaemons() {
			t.Errorf("received stop=%#v err=%v", got.result, got.err)
		}
		if got.result.NewlyStopped {
			newTransitions++
		}
	}
	if newTransitions != 1 {
		t.Errorf("received new transitions=%d, want one", newTransitions)
	}
	raw, err := readRawSettingsMap(path)
	if err != nil || raw[GUIAutorunEnabledKey] != "true" || raw["foreign.synthetic"] != "keep" {
		t.Fatalf("retained settings=%#v err=%v", raw, err)
	}
}

func TestGUIStopRetainsNewlyStoppedFactAfterReleaseFailure(t *testing.T) {
	path := tmpSettings(t)
	lockPath := path + ".lock"
	previousUnlock := flockUnlockFn
	releaseCause := errors.New("controlled post-stop release failure")
	var owned *flock.Flock
	flockUnlockFn = func(lock *flock.Flock) error {
		if lock.Path() == lockPath {
			owned = lock
			return releaseCause
		}
		return previousUnlock(lock)
	}
	t.Cleanup(func() {
		flockUnlockFn = previousUnlock
		if owned != nil {
			if err := owned.Unlock(); err != nil {
				t.Error(err)
				return
			}
			if err := owned.Close(); err != nil {
				t.Error(err)
				return
			}
		}
		unconfirmedLockReleasesMu.Lock()
		delete(unconfirmedLockReleases, lockPath)
		unconfirmedLockReleasesMu.Unlock()
	})
	result, err := NewAPI().RecordGUIStopIn(context.Background(), path, "", "cli-quit-and-stop-all")
	if !result.Applied || !result.NewlyStopped || !result.Control.GUIStopIncludesDaemons() || !errors.Is(err, ErrLockReleaseUnconfirmed) || !errors.Is(err, releaseCause) {
		t.Fatalf("lost received transition=%#v err=%v", result, err)
	}
	refused, later := NewAPI().RecordGUIStopIn(context.Background(), path, "", "cli-quit-and-stop-all")
	if refused.Applied || refused.NewlyStopped || !errors.Is(later, ErrLockReleaseUnconfirmed) {
		t.Fatalf("release-unconfirmed replay=%#v err=%v", refused, later)
	}
}

func TestSettingsWritersFailBeforeSettingsMuOnPoison(t *testing.T) {
	controlPath := tmpSettings(t)
	if err := NewAPI().SettingsSetIn(controlPath, "appearance.theme", "dark"); err != nil {
		t.Fatalf("control SettingsSetIn: %v", err)
	}
	if err := NewAPI().setLSPRouterClientDisabledIn(controlPath, "antigravity", true); err != nil {
		t.Fatalf("control client preference writer: %v", err)
	}
	controlRaw, err := os.ReadFile(controlPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(controlRaw), "appearance.theme: dark") || !strings.Contains(string(controlRaw), "antigravity") {
		t.Fatalf("control writers did not persist both settings: %q", controlRaw)
	}

	path := tmpSettings(t)
	lockPath := path + ".lock"
	releaseCause := errors.New("injected settings unlock failure")
	previousUnlock := flockUnlockFn
	var stranded *flock.Flock
	flockUnlockFn = func(fl *flock.Flock) error {
		if fl.Path() == lockPath {
			stranded = fl
			return releaseCause
		}
		return previousUnlock(fl)
	}
	t.Cleanup(func() {
		flockUnlockFn = previousUnlock
		if stranded != nil {
			_ = stranded.Unlock()
		}
		unconfirmedLockReleasesMu.Lock()
		delete(unconfirmedLockReleases, lockPath)
		unconfirmedLockReleasesMu.Unlock()
	})

	err = NewAPI().SettingsSetIn(path, "appearance.theme", "dark")
	if !errors.Is(err, ErrLockReleaseUnconfirmed) || !IsAppliedLockReleaseUnconfirmed(err) {
		t.Fatalf("first write error=%v, want applied release-unconfirmed", err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	settingsMu.Lock()
	writers := []struct {
		name string
		call func() error
	}{
		{"SettingsSetIn", func() error { return NewAPI().SettingsSetIn(path, "appearance.theme", "light") }},
		{"client preference", func() error { return NewAPI().setLSPRouterClientDisabledIn(path, "antigravity", true) }},
	}
	for _, writer := range writers {
		done := make(chan error, 1)
		go func(call func() error) { done <- call() }(writer.call)
		select {
		case later := <-done:
			if !errors.Is(later, ErrLockReleaseUnconfirmed) {
				settingsMu.Unlock()
				t.Fatalf("%s error=%v, want fail-fast poison", writer.name, later)
			}
		case <-time.After(time.Second):
			settingsMu.Unlock()
			t.Fatalf("%s waited on settingsMu instead of fail-fast ledger check", writer.name)
		}
	}
	settingsMu.Unlock()
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatalf("poisoned later writer changed bytes: before=%q after=%q", before, after)
	}
}

func seedSettingsFile(t *testing.T, path string, raw []byte) {
	t.Helper()
	if err := WriteStateFileBytesAtomic(path, raw); err != nil {
		t.Fatal(err)
	}
}

func TestSettings_DefaultsResolve(t *testing.T) {
	a := &API{}
	all, err := a.SettingsListIn(tmpSettings(t))
	if err != nil {
		t.Fatal(err)
	}
	if all["appearance.theme"] != "system" {
		t.Errorf("expected default 'system', got %q", all["appearance.theme"])
	}
	if all[PruneIdleHoursSettingKey] != "168" {
		t.Errorf("expected default idle-prune threshold 168 hours (7 days), got %q", all[PruneIdleHoursSettingKey])
	}
	if _, has := all["advanced.open_app_data_folder"]; has {
		t.Error("action keys must not appear in SettingsList output")
	}
}

func TestSettings_PruneIdleHoursExplicitValues(t *testing.T) {
	a := &API{}
	for _, tc := range []struct {
		name  string
		value string
	}{
		{name: "zero disables", value: "0"},
		{name: "custom threshold", value: "72"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := tmpSettings(t)
			if err := a.SettingsSetIn(path, PruneIdleHoursSettingKey, tc.value); err != nil {
				t.Fatalf("SettingsSetIn(%s): %v", tc.value, err)
			}
			all, err := a.SettingsListIn(path)
			if err != nil {
				t.Fatal(err)
			}
			if all[PruneIdleHoursSettingKey] != tc.value {
				t.Fatalf("persisted value = %q, want %q", all[PruneIdleHoursSettingKey], tc.value)
			}
		})
	}
}

func TestSettings_PruneIdleHoursInvalidPersistedValueFails(t *testing.T) {
	a := &API{}
	for _, tc := range []struct {
		name      string
		yaml      string
		wantCause string
	}{
		{name: "empty", yaml: `""`, wantCause: "not an integer"},
		{name: "non-numeric", yaml: `"many"`, wantCause: "not an integer"},
		{name: "negative", yaml: `"-1"`, wantCause: "below min 0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := tmpSettings(t)
			seeded := []byte(PruneIdleHoursSettingKey + ": " + tc.yaml + "\n")
			seedSettingsFile(t, path, seeded)
			_, err := a.SettingsListIn(path)
			if err == nil || !strings.Contains(err.Error(), PruneIdleHoursSettingKey) {
				t.Fatalf("SettingsListIn error = %v, want visible error naming %s", err, PruneIdleHoursSettingKey)
			}
			cause := errors.Unwrap(err)
			if cause == nil || !strings.Contains(cause.Error(), tc.wantCause) {
				t.Fatalf("SettingsListIn cause = %v, want validator error containing %q", cause, tc.wantCause)
			}
			if err := a.SettingsSetIn(path, PruneIdleHoursSettingKey, "0"); err != nil {
				t.Fatalf("SettingsSetIn must repair the invalid persisted value: %v", err)
			}
			all, err := a.SettingsListIn(path)
			if err != nil || all[PruneIdleHoursSettingKey] != "0" {
				t.Fatalf("repaired setting = %q, err = %v; want 0 and no error", all[PruneIdleHoursSettingKey], err)
			}
		})
	}
}

func TestSettings_MissingParentDirReturnsDefaults(t *testing.T) {
	a := &API{}
	path := filepath.Join(t.TempDir(), "missing", "mcp-local-hub", "gui-preferences.yaml")
	all, err := a.SettingsListIn(path)
	if err != nil {
		t.Fatalf("SettingsListIn missing parent dir err = %v, want defaults", err)
	}
	if all["appearance.theme"] != "system" {
		t.Errorf("expected default 'system', got %q", all["appearance.theme"])
	}
	if _, statErr := os.Stat(filepath.Dir(path)); !os.IsNotExist(statErr) {
		t.Errorf("missing settings read created or touched parent dir %s (stat err = %v)", filepath.Dir(path), statErr)
	}
}

func TestSettings_SetAndGet(t *testing.T) {
	a := &API{}
	path := tmpSettings(t)
	if err := a.SettingsSetIn(path, "appearance.theme", "dark"); err != nil {
		t.Fatal(err)
	}
	got, err := a.SettingsGetIn(path, "appearance.theme")
	if err != nil {
		t.Fatal(err)
	}
	if got != "dark" {
		t.Errorf("expected 'dark', got %q", got)
	}
}

func TestSettingsSetInReadsUnderStateFileFlock(t *testing.T) {
	a := &API{}
	path := tmpSettings(t)
	if err := WriteStateFileBytesAtomic(path, []byte("appearance.theme: [")); err != nil {
		t.Fatal(err)
	}

	lock := flock.New(path + ".lock")
	if err := lock.Lock(); err != nil {
		t.Fatalf("lock settings state file: %v", err)
	}

	done := make(chan error, 1)
	go func() {
		done <- a.SettingsSetIn(path, "appearance.density", "compact")
	}()

	select {
	case err := <-done:
		_ = lock.Unlock()
		t.Fatalf("SettingsSetIn returned before the flock holder published a valid file; err=%v", err)
	case <-time.After(200 * time.Millisecond):
	}

	if err := WriteStateFileBytesLockHeld(path, []byte("appearance.theme: light\n")); err != nil {
		_ = lock.Unlock()
		t.Fatalf("publish valid settings under held flock: %v", err)
	}
	if err := lock.Unlock(); err != nil {
		t.Fatalf("unlock settings state file: %v", err)
	}

	if err := <-done; err != nil {
		t.Fatalf("SettingsSetIn after flock release: %v", err)
	}
	raw, err := readRawSettingsMap(path)
	if err != nil {
		t.Fatalf("read settings: %v", err)
	}
	if raw["appearance.theme"] != "light" {
		t.Fatalf("appearance.theme = %q, want light", raw["appearance.theme"])
	}
	if raw["appearance.density"] != "compact" {
		t.Fatalf("appearance.density = %q, want compact", raw["appearance.density"])
	}
}

func TestSettings_Set_RejectsUnknownKey(t *testing.T) {
	a := &API{}
	err := a.SettingsSetIn(tmpSettings(t), "no.such.key", "x")
	if err == nil || !contains(err.Error(), "unknown setting") {
		t.Fatalf("expected unknown-setting error, got %v", err)
	}
}

func TestSettings_Set_RejectsBadValue(t *testing.T) {
	a := &API{}
	err := a.SettingsSetIn(tmpSettings(t), "appearance.theme", "puce")
	if err == nil || !contains(err.Error(), "invalid value") {
		t.Fatalf("expected validation error, got %v", err)
	}
}

func TestSettings_Set_RejectsAction(t *testing.T) {
	a := &API{}
	err := a.SettingsSetIn(tmpSettings(t), "advanced.open_app_data_folder", "anything")
	if err == nil {
		t.Fatal("expected action-set rejection")
	}
}

func TestSettings_Set_PreservesUnknownKeys(t *testing.T) {
	// Codex r1 P2.1: a stale or future-unknown key must round-trip.
	a := &API{}
	path := tmpSettings(t)
	// Seed a file with a known + an unknown key.
	seeded := []byte("appearance.theme: dark\nfuture_unknown.key: hello\n")
	seedSettingsFile(t, path, seeded)
	// Mutate a known key.
	if err := a.SettingsSetIn(path, "appearance.theme", "light"); err != nil {
		t.Fatal(err)
	}
	// Reload raw and assert the unknown key survived.
	raw, err := readRawSettingsMap(path)
	if err != nil {
		t.Fatal(err)
	}
	if raw["appearance.theme"] != "light" {
		t.Errorf("known-key write lost: got %q", raw["appearance.theme"])
	}
	if raw["future_unknown.key"] != "hello" {
		t.Errorf("unknown-key NOT preserved on rewrite (Codex r1 P2.1): got %q", raw["future_unknown.key"])
	}
	// And ensure SettingsList still doesn't expose the unknown.
	all, err := a.SettingsListIn(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, has := all["future_unknown.key"]; has {
		t.Error("SettingsList must not expose unknown keys")
	}
}

func TestSettings_Concurrent_DistinctKeys(t *testing.T) {
	// Codex r1 P1.5 + r3 P2.2: 10 settable registry keys, 10 goroutines,
	// each writing one distinct key concurrently. After Wait, every key
	// must still be present in the file.
	a := &API{}
	path := tmpSettings(t)

	type kv struct{ k, v string }
	pairs := []kv{
		{"appearance.theme", "dark"},
		{"appearance.density", "compact"},
		{"appearance.shell", "bash"},
		{"appearance.default_home", "/home/x"},
		{"gui_server.browser_on_launch", "false"},
		{"gui_server.port", "9999"},
		{"gui_server.tray", "false"},
		{"daemons.weekly_schedule", "weekly Mon 04:00"},
		{"daemons.retry_policy", "linear"},
		{"backups.keep_n", "12"},
	}
	var wg sync.WaitGroup
	for _, p := range pairs {
		wg.Add(1)
		go func(p kv) {
			defer wg.Done()
			if err := a.SettingsSetIn(path, p.k, p.v); err != nil {
				t.Errorf("set %q: %v", p.k, err)
			}
		}(p)
	}
	wg.Wait()
	raw, err := readRawSettingsMap(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range pairs {
		if raw[p.k] != p.v {
			t.Errorf("lost write: %q expected %q got %q", p.k, p.v, raw[p.k])
		}
	}
}

func TestSettings_Concurrent_SameKey(t *testing.T) {
	// Codex r3 P2.2: 20 goroutines writing the same key; round-robin
	// through 3 valid enum values. File must always parse cleanly and
	// final value must be one of the 3.
	a := &API{}
	path := tmpSettings(t)
	values := []string{"light", "dark", "system"}
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if err := a.SettingsSetIn(path, "appearance.theme", values[i%3]); err != nil {
				t.Errorf("set %d: %v", i, err)
			}
		}(i)
	}
	wg.Wait()
	raw, err := readRawSettingsMap(path)
	if err != nil {
		t.Fatalf("file did not parse cleanly after concurrent writes: %v", err)
	}
	got := raw["appearance.theme"]
	ok := false
	for _, v := range values {
		if got == v {
			ok = true
			break
		}
	}
	if !ok {
		t.Errorf("final value %q not in %v (torn write?)", got, values)
	}
}

func TestSettings_Concurrent_ReadWriteAtomicity(t *testing.T) {
	// Codex PR #20 r3 P1: SettingsListIn must not observe partial YAML
	// during a concurrent SettingsSetIn write. Without the read lock,
	// os.WriteFile's truncate+write window allows yaml.Unmarshal to fail
	// on the half-written file. With settingsMu wrapping reads, the reader
	// either sees the old map or the new map, never partial.
	a := &API{}
	path := tmpSettings(t)
	if err := a.SettingsSetIn(path, "appearance.theme", "system"); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var listErrs int64
	var setCount int64
	deadline := time.Now().Add(2 * time.Second)
	// 4 readers continuously list while 4 writers continuously toggle the theme.
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for time.Now().Before(deadline) {
				if _, err := a.SettingsListIn(path); err != nil {
					atomic.AddInt64(&listErrs, 1)
				}
			}
		}()
	}
	values := []string{"light", "dark", "system"}
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			n := 0
			for time.Now().Before(deadline) {
				_ = a.SettingsSetIn(path, "appearance.theme", values[n%3])
				n++
				atomic.AddInt64(&setCount, 1)
			}
		}(i)
	}
	wg.Wait()
	if listErrs != 0 {
		t.Errorf("SettingsListIn observed %d unmarshal failures across %d concurrent writes", listErrs, atomic.LoadInt64(&setCount))
	}
	if atomic.LoadInt64(&setCount) == 0 {
		t.Fatal("test did not exercise concurrent writes")
	}
}

func TestSettings_MigratesLegacyKeys(t *testing.T) {
	// Codex PR #20 r4 P2: pre-A4 gui-preferences.yaml files used
	// unqualified keys (theme, shell, default-home). After upgrade the
	// resolver expects canonical keys (appearance.theme etc.). Migration
	// happens transparently on first read and is persisted on next write.
	a := &API{}
	path := tmpSettings(t)
	seeded := []byte("theme: dark\nshell: bash\ndefault-home: /home/example/legacy-home\n")
	seedSettingsFile(t, path, seeded)
	// SettingsListIn should expose the legacy values under canonical keys.
	all, err := a.SettingsListIn(path)
	if err != nil {
		t.Fatal(err)
	}
	if all["appearance.theme"] != "dark" {
		t.Errorf("expected appearance.theme=dark from legacy theme key, got %q", all["appearance.theme"])
	}
	if all["appearance.shell"] != "bash" {
		t.Errorf("expected appearance.shell=bash from legacy shell key, got %q", all["appearance.shell"])
	}
	if all["appearance.default_home"] != "/home/example/legacy-home" {
		t.Errorf("expected appearance.default_home=/home/example/legacy-home from legacy default-home key, got %q", all["appearance.default_home"])
	}
	// Trigger a write of an unrelated key — should persist migration.
	if err := a.SettingsSetIn(path, "appearance.density", "compact"); err != nil {
		t.Fatal(err)
	}
	raw, err := readRawSettingsMap(path)
	if err != nil {
		t.Fatal(err)
	}
	// Legacy keys must be GONE from disk after the migration write.
	for _, legacy := range []string{"theme", "shell", "default-home"} {
		if _, has := raw[legacy]; has {
			t.Errorf("legacy key %q must be removed from disk after migration", legacy)
		}
	}
	// Canonical keys carry the migrated values.
	if raw["appearance.theme"] != "dark" {
		t.Errorf("canonical appearance.theme not persisted: %q", raw["appearance.theme"])
	}
}

func TestSettings_MigratesLegacyKeys_CanonicalWins(t *testing.T) {
	// If both legacy AND canonical key are present, canonical wins
	// (legacy is dropped). This is defensive — shouldn't happen in
	// practice but the migration must be deterministic.
	a := &API{}
	path := tmpSettings(t)
	seeded := []byte("theme: light\nappearance.theme: dark\n")
	seedSettingsFile(t, path, seeded)
	all, err := a.SettingsListIn(path)
	if err != nil {
		t.Fatal(err)
	}
	if all["appearance.theme"] != "dark" {
		t.Errorf("expected dark (canonical wins over legacy), got %q", all["appearance.theme"])
	}
}

func TestSettings_ListIn_FallsBackToDefaultOnInvalidPersistedValue(t *testing.T) {
	// Codex PR #20 r7 P2: legacy / hand-edited gui-preferences.yaml may
	// contain out-of-domain values that pre-A4 didn't validate. After
	// upgrade, SettingsListIn must NOT surface them to the GUI; it must
	// fall back to the registry default silently.
	a := &API{}
	path := tmpSettings(t)
	seeded := []byte("appearance.theme: blue\nappearance.shell: sidebar\ngui_server.port: not-a-number\n")
	seedSettingsFile(t, path, seeded)
	all, err := a.SettingsListIn(path)
	if err != nil {
		t.Fatal(err)
	}
	if all["appearance.theme"] != "system" {
		t.Errorf("expected default 'system' (invalid 'blue' rejected), got %q", all["appearance.theme"])
	}
	if all["appearance.shell"] != "pwsh" {
		t.Errorf("expected default 'pwsh' (invalid 'sidebar' rejected), got %q", all["appearance.shell"])
	}
	if all["gui_server.port"] != "9125" {
		t.Errorf("expected default '9125' (invalid 'not-a-number' rejected), got %q", all["gui_server.port"])
	}
}

func TestSettings_ListIn_AcceptsValidPersistedValue(t *testing.T) {
	// Sanity: the validator-on-read path must NOT regress valid values.
	a := &API{}
	path := tmpSettings(t)
	seeded := []byte("appearance.theme: dark\nappearance.shell: bash\ngui_server.port: 9300\n")
	seedSettingsFile(t, path, seeded)
	all, err := a.SettingsListIn(path)
	if err != nil {
		t.Fatal(err)
	}
	if all["appearance.theme"] != "dark" {
		t.Errorf("valid 'dark' must round-trip, got %q", all["appearance.theme"])
	}
	if all["appearance.shell"] != "bash" {
		t.Errorf("valid 'bash' must round-trip, got %q", all["appearance.shell"])
	}
	if all["gui_server.port"] != "9300" {
		t.Errorf("valid '9300' must round-trip, got %q", all["gui_server.port"])
	}
}

// contains is a tiny substring helper (avoids importing strings just here).
func contains(haystack, needle string) bool {
	return len(haystack) >= len(needle) && (haystack == needle ||
		(len(haystack) > len(needle) && (haystack[:len(needle)] == needle ||
			haystack[len(haystack)-len(needle):] == needle ||
			indexOf(haystack, needle) >= 0)))
}
func indexOf(h, n string) int {
	for i := 0; i+len(n) <= len(h); i++ {
		if h[i:i+len(n)] == n {
			return i
		}
	}
	return -1
}

func TestSettingsRegistry_WeeklyRefreshDefault(t *testing.T) {
	def := findDef("daemons.weekly_refresh_default")
	if def == nil {
		t.Fatal("daemons.weekly_refresh_default not in registry")
	}
	if def.Type != TypeBool {
		t.Errorf("type = %v, want bool", def.Type)
	}
	if def.Default != "false" {
		t.Errorf("default = %q, want false (D1: opt-in default)", def.Default)
	}
	if def.Section != "daemons" {
		t.Errorf("section = %q, want daemons", def.Section)
	}
}

func TestSettingsRegistry_WeeklySchedulePatternBounds(t *testing.T) {
	def := findDef("daemons.weekly_schedule")
	if def == nil {
		t.Fatal("daemons.weekly_schedule missing")
	}
	if def.Deferred {
		t.Error("daemons.weekly_schedule still Deferred:true; A4-b PR #1 must flip to false")
	}
	cases := []struct {
		in    string
		valid bool
	}{
		{"weekly Sun 03:00", true},
		{"weekly Mon 14:30", true},
		{"weekly sun 03:00", true},
		{"weekly Sun 24:00", false},
		{"weekly Sun 99:99", false},
		{"weekly Sun 23:60", false},
		{"daily 03:00", false},
		{"weekly Funday 03:00", false},
		{"weekly Sun 03:00 ", false}, // trailing space rejected by $ anchor
		{"", false},
	}
	for _, c := range cases {
		err := validate(def, c.in)
		got := err == nil
		if got != c.valid {
			t.Errorf("validate(%q): got valid=%v, want %v (err=%v)", c.in, got, c.valid, err)
		}
	}
}

// Memo §13 acceptance #4: four pre-existing Deferred flags flipped;
// force_kill_* keys added in this same task without Deferred.
func TestSettingsRegistry_DeferredFlipsForA4bPR1(t *testing.T) {
	mustNotBeDeferred := []string{
		"daemons.weekly_schedule",
		"daemons.retry_policy",
		"backups.clean_now",
		"advanced.export_config_bundle",
	}
	for _, k := range mustNotBeDeferred {
		def := findDef(k)
		if def == nil {
			t.Errorf("key %q missing from registry", k)
			continue
		}
		if def.Deferred {
			t.Errorf("key %q still Deferred:true (A4-b PR #1 must flip)", k)
		}
	}
}

// TestSettingsRegistry_RetryPolicyRuntimeApplied locks the A4-b
// PR #2 runtime-applier shipping contract: retry_policy's Help text
// must describe what the policy DOES (per-window attempt cap), not
// the prior "saved only / deferred" placeholder. The "saved only"
// language was pre-tag honesty wording from the time the applier
// hadn't shipped yet; with the applier wired in
// internal/cli/watchdog.go::runWatchdogOnceInner, the field is
// fully active and the help text must reflect that.
func TestSettingsRegistry_RetryPolicyRuntimeApplied(t *testing.T) {
	def := findDef("daemons.retry_policy")
	if def == nil {
		t.Fatal("daemons.retry_policy missing from registry")
	}
	low := strings.ToLower(def.Help)
	// Help must NOT carry the pre-A4-b "saved only" disclaimer
	// anymore — that would lie to operators about whether the
	// setting takes effect.
	if strings.Contains(low, "saved only") {
		t.Errorf("Help still says 'saved only' but the runtime applier has shipped in A4-b PR #2; got %q", def.Help)
	}
	// Help SHOULD mention the attempt cap or the watchdog cadence
	// so operators understand the runtime semantic.
	if !strings.Contains(low, "attempt") {
		t.Errorf("Help must describe the attempt cap so operators understand the runtime semantic; got %q", def.Help)
	}
	if def.Deferred {
		t.Errorf("def.Deferred should be false (applier shipped); got true")
	}
}

// D14: force_kill_* keys use RenderCustom because the default single-button
// affordance is insufficient for a two-step diagnose-then-kill flow.
func TestSettingsRegistry_ForceKillCustomRender(t *testing.T) {
	for _, k := range []string{"advanced.force_kill_diagnose", "advanced.force_kill"} {
		def := findDef(k)
		if def == nil {
			t.Errorf("key %q missing from registry", k)
			continue
		}
		if def.Type != TypeAction {
			t.Errorf("key %q type = %v, want action", k, def.Type)
		}
		if def.RenderKind != RenderCustom {
			t.Errorf("key %q RenderKind = %q, want %q", k, def.RenderKind, RenderCustom)
		}
	}
}

func TestGUIAutorunAdmissionCurrentPolicy(t *testing.T) {
	for _, tc := range []struct {
		name, policy string
		stopped      bool
		want         error
	}{
		{name: "legacy"},
		{name: "on", policy: "true"},
		{name: "off", policy: "false", want: ErrGUIAutorunDisabled},
		{name: "quit_on", policy: "true", stopped: true, want: ErrGUIStoppedByUser},
		{name: "quit_off", policy: "false", stopped: true, want: ErrGUIStoppedByUser},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("LOCALAPPDATA", t.TempDir())
			if tc.policy != "" || tc.stopped {
				if err := mutateRawSettingsMapLocked(SettingsPath(), func(raw map[string]string) error {
					if tc.policy != "" {
						raw[GUIAutorunEnabledKey] = tc.policy
					}
					if tc.stopped {
						raw[GUIRunDesiredKey] = GUIRunStopped
						raw[GUIStopCauseKey] = "cli-quit"
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			calls := 0
			err := NewAPI().AdmitGUIAutomaticStartForAutorun(func() error { calls++; return nil })
			if !errors.Is(err, tc.want) || (tc.want == nil && calls != 1) || (tc.want != nil && calls != 0) {
				t.Fatalf("calls=%d error=%v, want=%v", calls, err, tc.want)
			}
		})
	}
}
