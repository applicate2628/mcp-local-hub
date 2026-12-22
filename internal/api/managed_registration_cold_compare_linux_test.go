//go:build linux

package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"

	"mcp-local-hub/internal/clients"
)

func newW10NativeColdObservationFixture(t *testing.T) w10InstallCompositionFixture {
	t.Helper()
	root, err := filepath.EvalSymlinks(hardenedTempDir(t))
	if err != nil {
		t.Fatal(err)
	}
	fixture := newW10InstallCompositionFixtureAt(t, root, SecureCreateParentDirForConfigLock)
	journal, err := newManagedRegistrationJournalStore(fixture.stateDir)
	if err != nil {
		t.Fatal(err)
	}
	// The actual writer and the later reader use these same fixture leaves.
	for _, lockPath := range []string{fixture.client.ConfigPath() + ".lock", supervisorIntentLockPath(journal.path)} {
		if err := SecureWriteClientConfig(lockPath, []byte{}); err != nil {
			t.Fatal(err)
		}
	}
	return fixture
}

func checkW10NativeColdObservation(t *testing.T, fixture w10InstallCompositionFixture, update ClientUpdatePlan, release managedRegistrationReleaseIdentity, rawManifest, afterConfig []byte, journal managedRegistrationJournalStore, stored managedRegistrationJournalFile) {
	t.Helper()
	desired := installClientEntryV1(fixture.manifest.Name, update, fixture.plan.installRelayExePath)
	settled := stored.Rows[0]
	readOriginal := sync.OnceValues(func() (managedRegistrationCodexAliasOriginObservation, error) {
		return readManagedRegistrationCodexAliasOrigin(t.Context(), journal, fixture.stateDir, fixture.manifest.Name, desired.Name, settled.TargetGroupIdentitySHA256, nil)
	})
	source := fixture.plan.managedCodexFirstSource
	t.Run("guarded comparison matches only the owned original image", func(t *testing.T) {
		ctx := t.Context()
		original, err := readOriginal()
		if err != nil {
			t.Fatal(err)
		}
		compare := func() (ManagedRegistrationReconcileReport, error) {
			return compareManagedRegistrationCodexRepeatOrigin(ctx, fixture.stateDir, source, release, fixture.manifest.Name, update.DaemonName, fixture.client, desired, original)
		}
		report, err := compare()
		if err != nil {
			t.Fatalf("comparison of the settled original failed: %v", err)
		}
		if want := managedRegistrationReport(stored); !reflect.DeepEqual(report, want) {
			t.Fatalf("comparison returned a different settled report: got %#v, want %#v", report, want)
		}
		// Even that exact comparison is not install admission.
		if _, err := buildRawManifestInstallPlan(fixture.manifest, BuildPlanOpts{
			ClientsInclude:   []string{"codex-cli"},
			CodexProjectRoot: source.projectRoot,
			CodexWorkingDir:  source.workingDir,
		}, rawManifest); !errors.Is(err, clients.ErrCodexTargetNameConflict) {
			t.Fatalf("ordinary install no longer refused an alias without a scoped apply owner: %v", err)
		}
		// An otherwise exact public-facing projection must not trigger
		// the legacy read-only relaxation or append a fallback audit event.
		func() {
			t.Setenv(RequireSingleUserHomeEnv, "0")
			auditRoot := t.TempDir()
			restoreState := SetDaemonStateRootForTest(auditRoot)
			resetStrictModeIntentCacheForTest()
			defer func() {
				restoreState()
				resetStrictModeIntentCacheForTest()
			}()
			if operatorRequiresSingleUserHome() {
				t.Fatal("an explicit strict compare must distinguish the fixture's default read policy")
			}
			projectionPath := filepath.Join(fixture.stateDir, managedEntriesFileLeaf)
			before, err := os.ReadFile(projectionPath)
			if err != nil {
				t.Fatal(err)
			}
			info, err := os.Stat(projectionPath)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(projectionPath, 0o644); err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := os.Chmod(projectionPath, info.Mode().Perm()); err != nil {
					t.Errorf("restore fixture projection mode: %v", err)
				}
			}()
			if report, err := compare(); err == nil || !reflect.DeepEqual(report, ManagedRegistrationReconcileReport{}) {
				t.Fatalf("a non-strict projection returned a comparison report or was accepted: report=%#v, err=%v", report, err)
			}
			after, err := os.ReadFile(projectionPath)
			if err != nil || !bytes.Equal(after, before) {
				t.Fatalf("strict comparison changed the fixture projection: %v", err)
			}
			for _, leaf := range []string{hubMcpLogFileLeaf, hubMcpLogLockFileLeaf} {
				if _, err := os.Lstat(filepath.Join(auditRoot, leaf)); !os.IsNotExist(err) {
					t.Fatalf("strict comparison touched the audit route for %s: %v", leaf, err)
				}
			}
		}()
		t.Cleanup(func() {
			if err := SecureWriteClientConfig(fixture.client.ConfigPath(), afterConfig); err != nil {
				t.Errorf("restore fixture config: %v", err)
			}
		})
		changed := append(append([]byte(nil), afterConfig...), "\n# an unrelated fixture comment\n"...)
		if err := SecureWriteClientConfig(fixture.client.ConfigPath(), changed); err != nil {
			t.Fatal(err)
		}
		if report, err := compare(); err == nil || !reflect.DeepEqual(report, ManagedRegistrationReconcileReport{}) {
			t.Fatalf("changed TOML returned a comparison report or was accepted: report=%#v, err=%v", report, err)
		}
		current, err := journal.read(ctx)
		if err != nil || current.GenerationID != stored.GenerationID || len(current.Rows) != 1 || current.Rows[0] != settled {
			t.Fatalf("read-only comparison changed the original settlement: %v", err)
		}
	})
	t.Run("existing owners observe the same frozen revision", func(t *testing.T) {
		t.Cleanup(SetDaemonStateRootForTest(fixture.stateDir))
		original, err := readOriginal()
		if err != nil {
			t.Fatal(err)
		}
		logical, daemon := fixture.manifest.Name, update.DaemonName
		rows, err := supervisorDaemonsFromPlan(fixture.manifest, fixture.plan, daemon)
		if err != nil || len(rows) != 1 {
			t.Fatalf("fixture frozen supervisor descriptor: rows=%d err=%v", len(rows), err)
		}
		// Seed both outer anchors through their real ordinary owners, after
		// the enclosing fixture has settled the actual Codex registration.
		lease, acquired, err := tryAcquireManifestMutationLease(logical)
		if err != nil || !acquired {
			t.Fatalf("ordinary manifest fixture owner: acquired=%v err=%v", acquired, err)
		}
		if err := lease.ReleaseAndRemove(); err != nil {
			t.Fatal(err)
		}
		intentPath := filepath.Join(fixture.stateDir, supervisorIntentFileLeaf)
		legacyStop := DaemonIntent{Desired: IntentDesiredStopped, Reason: IntentReasonUserStop, UpdatedAt: fixture.now.Add(-2 * StopIntentTTL)}
		intent := &SupervisorIntentFile{
			Version: 1, OwnerMode: OwnerModeSupervise, Daemons: rows,
			LegacyStopWatermarks: map[string]DaemonIntent{canonicalIntentTaskKey("mcp-local-hub-fixture-old"): legacyStop},
		}
		if err := WriteSupervisorIntent(intentPath, intent); err != nil {
			t.Fatal(err)
		}
		read := func(path string) []byte {
			t.Helper()
			image, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			return image
		}
		before := map[string][]byte{fixture.client.ConfigPath(): afterConfig}
		for _, path := range []string{intentPath, journal.path, filepath.Join(fixture.stateDir, managedEntriesFileLeaf)} {
			before[path] = read(path)
		}
		observe := func() (managedCodexRepeatOwnersObservation, error) {
			return observeManagedCodexRepeatOwners(t.Context(), source, release, logical, daemon, fixture.client, desired, original)
		}
		got, err := observe()
		if err != nil || got.intentGeneration != intent.IntentGeneration || got.intentOwnerMode != intent.OwnerMode ||
			got.intentSHA256 != stateFileReadObservationDigest(before[intentPath]) || !reflect.DeepEqual(got.report, managedRegistrationReport(stored)) {
			t.Fatalf("joined observation did not describe the original intent and journal: err=%v", err)
		}

		// A private move of this fixture's state directory proves that a
		// read using the old resolved path cannot stand in for the held fd.
		moveDir, err := os.MkdirTemp(filepath.Dir(fixture.stateDir), "held-original-state-")
		if err != nil {
			t.Fatal(err)
		}
		heldState := filepath.Join(moveDir, "state")
		ctx := t.Context()
		journalVisits := 0
		err = withOriginalPosixInstallManifestLease(ctx, fixture.opts, func(_ InstallOpts, borrow *installManifestLeaseBorrow) error {
			return borrow.withOriginalSupervisorIntentObservation(ctx, logical, func(*SupervisorIntentFile, string) (retErr error) {
				if err := os.Rename(fixture.stateDir, heldState); err != nil {
					return err
				}
				defer func() { retErr = errors.Join(retErr, os.Rename(heldState, fixture.stateDir)) }()
				return borrow.withOriginalManagedRegistrationJournal(ctx, logical, func(actual managedRegistrationJournalFile) error {
					journalVisits++
					if !reflect.DeepEqual(actual, stored) {
						return errors.New("held root did not yield the original settled journal")
					}
					// Different lexical key, but the same physical existing
					// sidecar used by the ordinary writer.
					unlock, acquired, err := tryLockSupervisorIntent(filepath.Join(heldState, managedRegistrationJournalLeaf))
					if acquired {
						return errors.Join(errors.New("original native journal sidecar was not held"), err, unlock())
					}
					return err
				})
			})
		})
		if err != nil || journalVisits != 1 {
			t.Fatalf("original manifest, intent and journal did not settle together: visits=%d err=%v", journalVisits, err)
		}

		previous := adoptLeaseBeforeSettlementHook
		t.Cleanup(func() { adoptLeaseBeforeSettlementHook = previous })
		settleFault := errors.New("fixture manifest owner did not settle")
		adoptLeaseBeforeSettlementHook = func() error { return settleFault }
		got, err = observe()
		adoptLeaseBeforeSettlementHook = previous
		if !errors.Is(err, settleFault) || !hasLeaseFailureID(err, adoptLeaseFailureCleanup) ||
			!reflect.DeepEqual(got, managedCodexRepeatOwnersObservation{}) {
			t.Fatalf("late manifest close returned a tentative report or hid its failure: err=%v", err)
		}
		for path, want := range before {
			if !bytes.Equal(read(path), want) {
				t.Fatalf("joined observation changed the original %s", filepath.Base(path))
			}
		}

		task := rows[0].TaskName
		for _, tc := range []struct {
			name       string
			stops      map[string]DaemonIntent
			watermarks map[string]DaemonIntent
		}{
			{name: "existing stop record", stops: map[string]DaemonIntent{task: legacyStop}},
			{name: "noncanonical unrelated watermark", watermarks: map[string]DaemonIntent{"mcp-local-hub-fixture-old": legacyStop}},
		} {
			// Seed historical bytes without the current writer's normalization.
			changed := *intent
			changed.Stops, changed.LegacyStopWatermarks = tc.stops, tc.watermarks
			image, err := json.Marshal(&changed)
			if err != nil {
				t.Fatal(err)
			}
			if err := WriteStateFileBytesAtomic(intentPath, image); err != nil {
				t.Fatal(err)
			}
			if got, err := observe(); !errors.Is(err, ErrSupervisorRuntimeIntentUnavailable) ||
				!reflect.DeepEqual(got, managedCodexRepeatOwnersObservation{}) {
				t.Fatalf("%s would require a stop-intent write but qualified for observation: err=%v", tc.name, err)
			}
			if !bytes.Equal(read(intentPath), image) {
				t.Fatalf("observation repaired the %s", tc.name)
			}
		}

		intent.Daemons[0].ManifestHash = ManifestHashContent([]byte("different fixture manifest"))
		if err := WriteSupervisorIntent(intentPath, intent); err != nil {
			t.Fatal(err)
		}
		if got, err := observe(); !errors.Is(err, ErrSupervisorRuntimeIntentUnavailable) ||
			!reflect.DeepEqual(got, managedCodexRepeatOwnersObservation{}) {
			t.Fatalf("a different intent revision qualified for the original journal: err=%v", err)
		}
	})
}
