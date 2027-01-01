package api

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"

	"gopkg.in/yaml.v3"
)

// settingsMu serializes read-validate-write over gui-preferences.yaml.
// Mirrors vaultMutex in secrets.go. Memo §6.2 (Codex r1 P1.5): without
// this, concurrent PUT /api/settings/<a> and PUT /api/settings/<b> can
// each read {x:1, y:2}, modify their own key, and the slower writer
// silently drops the faster writer's change.
var settingsMu sync.Mutex

type weeklyScheduleSettingsMode uint8

const (
	weeklyScheduleSettingsRead weeklyScheduleSettingsMode = iota
	weeklyScheduleSettingsUpdate
)

// withWeeklyScheduleSettings owns the narrow settings side of the combined
// weekly-schedule/task transaction. It keeps the settings mutex and file lock
// through fn, so callers acquire settings ownership before the weekly-task
// lock. Update mode supplies an exact-byte rollback for a failed task change;
// read mode never rewrites the settings file.
func (a *API) withWeeklyScheduleSettings(mode weeklyScheduleSettingsMode, desired string, fn func(current string, rollback func() error) error) (err error) {
	if fn == nil {
		return errors.New("weekly schedule settings callback is required")
	}
	def := findDef("daemons.weekly_schedule")
	if def == nil {
		return errors.New("weekly schedule setting is not registered")
	}
	settingsMu.Lock()
	defer settingsMu.Unlock()

	path := SettingsPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("mkdir settings dir: %w", err)
	}
	lockPath := path + ".lock"
	release, err := lockLeafLedgered(lockPath)
	if err != nil {
		return fmt.Errorf("settings flock %s: %w", path, err)
	}
	defer ReleaseAndJoin(&err, release, fmt.Sprintf("release settings flock %s", lockPath))

	original, readErr := readStateFileInodeAnchored(path)
	originalExists := readErr == nil
	if readErr != nil && !os.IsNotExist(readErr) {
		return readErr
	}
	raw := map[string]string{}
	if originalExists {
		if err := yaml.Unmarshal(original, &raw); err != nil {
			return err
		}
		migrateLegacyKeys(raw)
	}
	current, exists := raw[def.Key]
	if !exists {
		current = def.Default
	} else if err := validate(def, current); err != nil {
		return fmt.Errorf("invalid persisted weekly schedule: %w", err)
	}
	if _, err := ParseSchedule(current); err != nil {
		return fmt.Errorf("invalid persisted weekly schedule: %w", err)
	}
	if mode == weeklyScheduleSettingsRead {
		return fn(current, func() error { return nil })
	}
	if mode != weeklyScheduleSettingsUpdate {
		return fmt.Errorf("unknown weekly schedule settings mode %d", mode)
	}
	if err := validate(def, desired); err != nil {
		return fmt.Errorf("invalid weekly schedule update: %w", err)
	}
	raw[def.Key] = desired
	updated, err := yaml.Marshal(raw)
	if err != nil {
		return err
	}
	if err := WriteStateFileBytesLockHeld(path, updated); err != nil {
		return fmt.Errorf("write settings file: %w", err)
	}
	rollback := func() error {
		if originalExists {
			if err := WriteStateFileBytesLockHeld(path, original); err != nil {
				return fmt.Errorf("restore settings file: %w", err)
			}
			return nil
		}
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("remove newly created settings file: %w", err)
		}
		return nil
	}
	return fn(current, rollback)
}

// SettingsPath returns the canonical preferences file location (in the
// per-user data dir — same as secrets).
func SettingsPath() string {
	if v := os.Getenv("LOCALAPPDATA"); v != "" {
		return filepath.Join(v, "mcp-local-hub", "gui-preferences.yaml")
	}
	if v := os.Getenv("XDG_DATA_HOME"); v != "" {
		return filepath.Join(v, "mcp-local-hub", "gui-preferences.yaml")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "gui-preferences.yaml"
	}
	return filepath.Join(home, ".local", "share", "mcp-local-hub", "gui-preferences.yaml")
}

// SettingsList returns the schema-resolved snapshot: every registry key
// (settable + action) mapped to either the persisted value or its
// registry default. Unknown keys in the YAML file are NOT included in
// the returned map (they are preserved on disk via SettingsSet, but not
// exposed through the schema-resolved API).
func (a *API) SettingsList() (map[string]string, error) {
	return a.SettingsListIn(SettingsPath())
}

// SettingsListIn is the tempdir-capable form.
func (a *API) SettingsListIn(path string) (map[string]string, error) {
	// Codex PR #20 r3 P1: lock reads with the same mutex that serializes
	// writes. Without this, SettingsSetIn's truncate-then-write window
	// lets a concurrent reader observe partial YAML, causing yaml.Unmarshal
	// to fail and returning a 500 from /api/settings. Each read is
	// microseconds; mcphub-GUI is single-user low-throughput.
	settingsMu.Lock()
	defer settingsMu.Unlock()
	raw, err := readRawSettingsMap(path)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, def := range SettingsRegistry {
		if def.Type == TypeAction {
			continue
		}
		if v, ok := raw[def.Key]; ok {
			// Codex PR #20 r7 P2: validate persisted value before exposing
			// it to the GUI. Pre-A4 had no validation; legacy or hand-edited
			// YAML may contain out-of-domain values (e.g., shell: sidebar,
			// theme: blue) that would render as broken enum controls. Fall
			// back to the registry default silently — defaults always pass
			// their own validators (asserted by TestRegistry_DefaultsValidate).
			// Go 1.22+ loop-var semantics: &def is per-iteration stable.
			validationErr := validate(&def, v)
			if validationErr == nil {
				out[def.Key] = v
				continue
			}
			if def.ReadOnly {
				return nil, fmt.Errorf("invalid persisted read-only setting %s=%q", def.Key, v)
			}
			if def.Key == PruneIdleHoursSettingKey {
				return nil, fmt.Errorf("invalid persisted setting %s=%q: %w", def.Key, v, validationErr)
			}
			// Invalid persisted value — fall through to default below.
		}
		out[def.Key] = def.Default
	}
	return out, nil
}

// SettingsGet returns the value for a key (registry default if not
// persisted). Returns an error if the key is unknown or is an action.
func (a *API) SettingsGet(key string) (string, error) {
	return a.SettingsGetIn(SettingsPath(), key)
}

// SettingsGetIn is the tempdir-capable form.
func (a *API) SettingsGetIn(path, key string) (string, error) {
	def := findDef(key)
	if def == nil {
		return "", fmt.Errorf("unknown setting %q", key)
	}
	if def.Type == TypeAction {
		return "", fmt.Errorf("%q is an action; use 'mcp settings invoke' (coming in A4-b)", key)
	}
	all, err := a.SettingsListIn(path)
	if err != nil {
		return "", err
	}
	return all[key], nil
}

// SettingsSet writes a key=value pair, creating the file if needed.
// Validates against the registry, preserves unknown keys on the way
// through (memo §2.2 Codex r1 P2.1), and serializes the read-modify-write
// via settingsMu (memo §6.2 Codex r1 P1.5).
func (a *API) SettingsSet(key, value string) error {
	return a.SettingsSetIn(SettingsPath(), key, value)
}

// SettingsSetIn is the tempdir-capable form.
func (a *API) SettingsSetIn(path, key, value string) error {
	def := findDef(key)
	if def == nil {
		return fmt.Errorf("unknown setting %q", key)
	}
	if def.ReadOnly {
		return fmt.Errorf("setting %q is read-only; use its owning operation", key)
	}
	if err := validate(def, value); err != nil {
		return fmt.Errorf("invalid value for %s: %v", key, err)
	}
	return mutateRawSettingsMapLocked(path, func(raw map[string]string) error {
		raw[key] = value
		return nil
	})
}

// mutateRawSettingsMapLocked owns gui-preferences.yaml read-modify-write
// serialization. It combines the in-process settingsMu with the per-file flock
// so API, GUI, CLI, and sibling-process writers share one RMW boundary.
func mutateRawSettingsMapLocked(path string, mutate func(map[string]string) error) error {
	return mutateRawSettingsMapLockedThen(path, mutate, nil)
}

// mutateRawSettingsMapLockedThen performs the same serialized settings
// read-modify-write as mutateRawSettingsMapLocked, then runs after while the
// same in-process mutex and per-file flock are still held. It is for operations
// whose correctness spans the settings write plus an immediate side effect.
// The after hook must not read or write settings, directly or transitively:
// SettingsList/SettingsGet/SettingsSet and mutateRawSettingsMap* all need the
// same non-reentrant settingsMu and may also need this settings-file flock.
// Resolve every settings-derived value before calling this helper, or derive it
// from the raw map passed to the hook.
func mutateRawSettingsMapLockedThen(path string, mutate func(map[string]string) error, after func(map[string]string) error) error {
	return mutateSettingsMapLockedThen(path, readRawSettingsMap, mutate, after)
}

func mutateSettingsMapLockedThen(path string, read func(string) (map[string]string, error), mutate func(map[string]string) error, after func(map[string]string) error) (err error) {
	return withSettingsFileLocked(path, func(applied *bool) error {
		raw, err := read(path)
		if err != nil {
			return err
		}
		if mutate != nil {
			if err := mutate(raw); err != nil {
				return err
			}
		}
		// A nil mutation is a locked read/operation, never a settings rewrite.
		// Both modes retain the same mutex/flock and release-error owner.
		if mutate == nil {
			if after != nil {
				return after(raw)
			}
			return nil
		}
		data, err := yaml.Marshal(raw)
		if err != nil {
			return err
		}
		// G9 P3: route through the single hardened state-file owner
		// (WriteStateFileBytesLockHeld — already-held per-file flock +
		// handle-bound DACL +
		// parent-dir relax-gate + audit event) instead of the prior
		// hand-rolled os.CreateTemp+Chmod(0600)+os.Rename. It still writes
		// atomically (temp+rename in the destination directory) so a
		// cross-process reader never observes a partially-truncated
		// settings.yaml — the property the codex bot phase5 r15 P2 closure on
		// PR #160 established for this path — and now also installs the
		// owner-only DACL on the file handle before any bytes hit disk.
		if err := WriteStateFileBytesLockHeld(path, data); err != nil {
			return fmt.Errorf("write settings file: %w", err)
		}
		*applied = true
		if after != nil {
			persisted, readErr := read(path)
			if readErr != nil {
				return fmt.Errorf("re-read persisted settings file: %w", readErr)
			}
			if err := after(persisted); err != nil {
				return err
			}
		}
		return nil
	})
}

// withSettingsFileLocked keeps the ledger and release outcome with the
// settings writer. Callers must not reenter settings while holding this lease.
func withSettingsFileLocked(path string, op func(applied *bool) error) (err error) {
	lockPath := path + ".lock"
	// Check before settingsMu so a known ghost holder never waits behind an
	// unrelated in-process writer. lockLeafLedgered rechecks after the mutex.
	if ghost := unconfirmedLockRelease(lockPath); ghost != nil {
		return fmt.Errorf("settings flock %s: %w", lockPath, ghost)
	}
	settingsMu.Lock()
	defer settingsMu.Unlock()

	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("mkdir settings dir: %w", err)
	}
	release, lockErr := lockLeafLedgered(lockPath)
	if lockErr != nil {
		return fmt.Errorf("settings flock %s: %w", lockPath, lockErr)
	}
	applied := false
	defer func() { releaseAndJoinApplied(&err, release, "release settings flock", applied) }()

	return op(&applied)
}

// legacyKeyMap maps pre-A4 unqualified keys to their canonical
// (section-prefixed) registry equivalents. Documented historical keys
// from the previous CLI long help: theme, shell, default-home.
//
// Codex PR #20 r4 P2: existing gui-preferences.yaml files with these
// unqualified keys would otherwise be silently ignored after upgrade
// (resolver looks only for appearance.theme etc.); first read promotes
// them to canonical keys, and the next SettingsSetIn rewrite persists
// the migration to disk.
var legacyKeyMap = map[string]string{
	"theme":        "appearance.theme",
	"shell":        "appearance.shell",
	"default-home": "appearance.default_home",
}

// ResolveLegacyKey returns the canonical registry key for a legacy pre-A4
// name (theme, shell, default-home). Returns the input unchanged if it is
// not a known legacy key. The CLI calls this so `mcp settings get theme`
// works identically to `mcp settings get appearance.theme`, preserving
// compatibility with existing user scripts (Codex PR #20 r13 P2).
func ResolveLegacyKey(name string) string {
	if canonical, ok := legacyKeyMap[name]; ok {
		return canonical
	}
	return name
}

// migrateLegacyKeys promotes pre-A4 unqualified keys to their canonical
// equivalents in-place. If both the legacy and canonical key are present
// the canonical value wins (legacy is dropped). Operates on the map
// returned by yaml.Unmarshal before any caller sees it.
func migrateLegacyKeys(raw map[string]string) {
	for legacy, canonical := range legacyKeyMap {
		if v, hasLegacy := raw[legacy]; hasLegacy {
			if _, hasCanonical := raw[canonical]; !hasCanonical {
				raw[canonical] = v
			}
			delete(raw, legacy)
		}
	}
}

// readRawSettingsMap reads the file as a flat map[string]string. Unknown
// keys (e.g., a typo or a future-deferred entry written by CLI ahead of
// A4-b's GUI editor) are preserved verbatim. Returns an empty map if
// the file does not exist.
func readRawSettingsMap(path string) (map[string]string, error) {
	out, present, err := readRawSettingsMapPresence(path)
	if !present && os.IsNotExist(err) {
		return map[string]string{}, nil
	}
	return out, err
}

// Presence comes from the same inode-anchored read as the decoded map.
func readRawSettingsMapPresence(path string) (map[string]string, bool, error) {
	data, err := readStateFileInodeAnchored(path)
	if err != nil {
		return nil, !os.IsNotExist(err), err
	}
	out := map[string]string{}
	if err := yaml.Unmarshal(data, &out); err != nil {
		return nil, true, err
	}
	migrateLegacyKeys(out)
	return out, true, nil
}

var errInvalidSettingsDocument = errors.New("cannot verify complete settings document")

// Protected settings consumers must verify the full stream before using or
// exporting values from its only document. Keep decoder diagnostics private.
func decodeSingleSettingsDocument(data []byte) (map[string]string, error) {
	raw := map[string]string{}
	if err := decodeSettingsDocumentInto(data, &raw); err != nil {
		return nil, err
	}
	return raw, nil
}

func decodeSettingsDocumentInto(data []byte, dst any) error {
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	if err := decoder.Decode(dst); err != nil && !errors.Is(err, io.EOF) {
		return errInvalidSettingsDocument
	}
	var trailing yaml.Node
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return errInvalidSettingsDocument
	}
	return nil
}

const hubEndpointGateKey = "gui_server.hub_endpoint_enabled"

// SavedHubEndpointGate is the initial routing preference, not permission
// to bind a listener or update clients. Apply checks the same settings path.
type SavedHubEndpointGate struct {
	path    string
	enabled bool
}

func (g SavedHubEndpointGate) Enabled() bool { return g.enabled }

// ReadSavedHubEndpointGate is non-creating, including for first-run previews.
// Only genuine absence selects the registry default. An unreadable preference
// cannot authorize removal of existing aggregate client entries.
func ReadSavedHubEndpointGate() (SavedHubEndpointGate, error) {
	settingsMu.Lock()
	defer settingsMu.Unlock()
	path := SettingsPath()
	enabled, err := readHubEndpointGateAt(path)
	if err != nil {
		return SavedHubEndpointGate{}, err
	}
	return SavedHubEndpointGate{path: path, enabled: enabled}, nil
}

func readHubEndpointGateAt(path string) (bool, error) {
	data, err := readStateFileInodeAnchored(path)
	var fields map[string]*string
	if errors.Is(err, os.ErrNotExist) {
		info, statErr := os.Lstat(filepath.Dir(path))
		if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
			return false, fmt.Errorf("inspect settings parent: %w", statErr)
		}
		if statErr == nil && !info.IsDir() {
			return false, errors.New("settings parent is not a directory")
		}
	} else if err != nil {
		return false, fmt.Errorf("read settings: %w", err)
	} else {
		// The settings writer owns a flat scalar map. Reject malformed
		// documents as before, but validate the domain of only this key.
		// Pointers distinguish explicit null from an omitted preference.
		if err := decodeSettingsDocumentInto(data, &fields); err != nil || fields == nil {
			return false, errInvalidSettingsDocument
		}
	}
	def := findDef(hubEndpointGateKey)
	if def == nil || def.Type != TypeBool {
		return false, errors.New("hub endpoint gate definition unavailable")
	}
	value := def.Default
	if saved, present := fields[hubEndpointGateKey]; present {
		if saved == nil {
			return false, errInvalidSettingsDocument
		}
		value = *saved
	}
	if err := validate(def, value); err != nil {
		return false, fmt.Errorf("invalid hub endpoint gate: %w", err)
	}
	return value == "true", nil
}
