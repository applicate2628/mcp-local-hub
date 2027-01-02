package api

import (
	"bytes"
	"errors"
	"io"
	"path/filepath"
	"testing"
	"time"

	"github.com/gofrs/flock"
	"gopkg.in/yaml.v3"
)

func projectRuntimeFixture(t *testing.T) (*Registry, string, string) {
	t.Helper()
	h := newRegisterHarness(t)
	t.Cleanup(h.restore)
	writeDemandConfirmationIntentFixture(t)
	root, selector := trustedDemandRegistryProject(t, t.TempDir(), "project")
	return NewRegistry(h.regPath), root, selector
}

func confirmProjectRuntimeFixture(t *testing.T, reg *Registry, root, selector string, creatorID uint64) (ProjectDemandReservation, ProjectProxyBootstrapV1) {
	t.Helper()
	launch := demandRegistryFixtureLaunch(creatorID)
	dispatched, bootstrap := proxyBootstrapFixture(t, reg, root, selector, launch)
	confirmed, err := reg.ConfirmProjectDemandReservation(t.Context(), dispatched, launch.Owner, creatorID, func() error { return nil })
	if err != nil || !confirmed.Confirmed() || !confirmed.SameAttempt(dispatched) {
		t.Fatalf("confirm exact runtime fixture: %v", err)
	}
	if err := reg.CheckProjectProxyReady(t.Context(), bootstrap); err != nil {
		t.Fatalf("confirmed fixture did not revalidate: %v", err)
	}
	return dispatched, bootstrap
}

func projectRuntimeReadback(t *testing.T, reg *Registry, bootstrap ProjectProxyBootstrapV1) (projectDemandRecord, []byte) {
	t.Helper()
	file, raw, err := reg.readProjectDemandRegistry()
	if err != nil || len(file.Projects) != 1 {
		t.Fatalf("read runtime fixture: projects=%d err=%v", len(file.Projects), err)
	}
	row := file.Projects[0]
	if !row.Published || row.Definition.RegistrationID != bootstrap.RegistrationID || row.Attempt == nil ||
		row.Attempt.AttemptID != bootstrap.AttemptID || row.Attempt.Phase != projectDemandConfirmed {
		t.Fatal("readback lost the exact confirmed registration and attempt")
	}
	return row, raw
}

func assertProjectRuntimeOldReaderShape(t *testing.T, reg *Registry, registrationID string) {
	t.Helper()
	raw, err := reg.readProjectDemandBytes()
	if err != nil {
		t.Fatal(err)
	}
	// The settled version-1 document uses only the original definition and
	// publication keys. KnownFields rejects any residual attempt or runtime.
	var old struct {
		Version  int `yaml:"version"`
		Projects []struct {
			Definition projectDemandDefinition `yaml:"definition"`
			Published  bool                    `yaml:"published"`
		} `yaml:"projects"`
	}
	decoder := yaml.NewDecoder(bytes.NewReader(raw))
	decoder.KnownFields(true)
	if err := decoder.Decode(&old); err != nil || decoder.Decode(new(any)) != io.EOF ||
		old.Version != projectDemandRegistryVersion || len(old.Projects) != 1 ||
		!old.Projects[0].Published || old.Projects[0].Definition.RegistrationID != registrationID {
		t.Fatalf("settled runtime state does not have the original strict reader shape: %v", err)
	}
	assertDemandRegistryPorts(t, reg)
}

func TestLSPProjectRuntimeWritesOnlyTheExactConfirmedAttempt(t *testing.T) {
	reg, root, selector := projectRuntimeFixture(t)
	ordinaryRoot := projectBindingFixtureDir(t, filepath.Join(t.TempDir(), "ordinary"))
	ordinary := newEnsuredLSPRegistration(WorkspaceKey(ordinaryRoot), ordinaryRoot, "go", "mcp-language-server", 65000)
	writeOrdinaryDemandRegistryFixture(t, reg, ordinary)
	ordinaryBefore, err := ReadStateFileInodeAnchoredWithAuditSink(reg.path, nil)
	if err != nil {
		t.Fatal(err)
	}
	assertOrdinaryUnchanged := func() {
		t.Helper()
		after, err := ReadStateFileInodeAnchoredWithAuditSink(reg.path, nil)
		if err != nil || !bytes.Equal(ordinaryBefore, after) {
			t.Fatalf("automatic runtime changed ordinary registry bytes: %v", err)
		}
	}
	ctx := t.Context()
	first, bootstrap := confirmProjectRuntimeFixture(t, reg, root, selector, 1)
	_, before := projectRuntimeReadback(t, reg, bootstrap)
	foreign := bootstrap
	foreign.CreatorID++
	if _, applied, err := NewProjectProxyRuntimeWriter(foreign).ReserveMaterializedSlot(ctx, 0, 0, nil, nil); err == nil || applied {
		t.Fatal("a different wrapper acquired the current attempt's runtime")
	}
	if _, raw := projectRuntimeReadback(t, reg, bootstrap); !bytes.Equal(before, raw) {
		t.Fatal("rejected wrapper changed the current attempt")
	}

	writer, applied, err := NewProjectProxyRuntimeWriter(bootstrap).ReserveMaterializedSlot(ctx, 0, 0, nil, nil)
	if err != nil || !applied || writer.epoch == "" {
		t.Fatalf("reserve automatic Starting runtime: applied=%t err=%v", applied, err)
	}
	starting, _ := projectRuntimeReadback(t, reg, bootstrap)
	if starting.Runtime == nil || starting.Runtime.Epoch != writer.epoch || starting.Runtime.Lifecycle != LifecycleStarting {
		t.Fatal("Starting was not persisted at the bound backend epoch")
	}
	if live, err := writer.IsStarting(ctx); err != nil || !live {
		t.Fatalf("read exact Starting lifecycle: %t, %v", live, err)
	}
	materializedAt := time.Date(2026, 1, 2, 3, 4, 5, 123, time.FixedZone("fixture", 90*60))
	firstCallAt := materializedAt.Add(time.Second)
	if err := writer.PutLifecycleWithTimestamps(LifecycleActive, "", materializedAt, firstCallAt); err != nil {
		t.Fatal(err)
	}
	active, _ := projectRuntimeReadback(t, reg, bootstrap)
	if active.Runtime == nil || active.Runtime.Lifecycle != LifecycleActive ||
		!active.Runtime.LastMaterializedAt.Equal(materializedAt) || !active.Runtime.LastToolsCallAt.Equal(firstCallAt) {
		t.Fatal("Active did not retain both supplied UTC observations")
	}
	lastCallAt := firstCallAt.Add(time.Second)
	if err := writer.PutLastToolsCallAt(lastCallAt); err != nil {
		t.Fatal(err)
	}
	active, _ = projectRuntimeReadback(t, reg, bootstrap)
	if active.Runtime == nil || active.Runtime.Epoch != writer.epoch || active.Runtime.Lifecycle != LifecycleActive ||
		active.Runtime.LastMaterializedAt != materializedAt.UTC() || active.Runtime.LastToolsCallAt != lastCallAt.UTC() {
		t.Fatal("tools-call timestamp changed the lifecycle, epoch, or materialization observation")
	}
	assertOrdinaryUnchanged()

	const unresolved = "fixture backend stop is unconfirmed"
	if err := writer.PutUnsettled(unresolved); err != nil {
		t.Fatal(err)
	}
	failed, failedBytes := projectRuntimeReadback(t, reg, bootstrap)
	if failed.Runtime == nil || failed.Runtime.Epoch != writer.epoch || failed.Runtime.Lifecycle != LifecycleFailed ||
		failed.Runtime.UnsettledCharge != LifecycleActive || failed.Runtime.LastError != unresolved ||
		failed.Runtime.LastMaterializedAt != materializedAt.UTC() || failed.Runtime.LastToolsCallAt != lastCallAt.UTC() {
		t.Fatal("Failed did not retain the charge, epoch, and previous observations")
	}
	if err := reg.SettleDispatchedProjectDemandReservation(ctx, first, bootstrap.Owner, bootstrap.CreatorID+1, ProjectDemandCreatorClosed); err == nil {
		t.Fatal("another wrapper released the failed attempt")
	}
	if _, after := projectRuntimeReadback(t, reg, bootstrap); !bytes.Equal(failedBytes, after) {
		t.Fatal("unconfirmed settlement changed the charged attempt")
	}
	assertDemandRegistryPorts(t, reg, bootstrap.Port)

	if err := reg.SettleDispatchedProjectDemandReservation(ctx, first, bootstrap.Owner, bootstrap.CreatorID, ProjectDemandCreatorClosed); err != nil {
		t.Fatal(err)
	}
	assertProjectRuntimeOldReaderShape(t, reg, bootstrap.RegistrationID)
	reopened, replacement := confirmProjectRuntimeFixture(t, reg, root, selector, 2)
	if replacement.RegistrationID != bootstrap.RegistrationID || replacement.AttemptID == bootstrap.AttemptID {
		t.Fatal("reopen did not preserve registration identity and change attempt identity")
	}
	current, applied, err := NewProjectProxyRuntimeWriter(replacement).ReserveMaterializedSlot(ctx, 0, 0, nil, nil)
	if err != nil || !applied || current.epoch == "" || current.epoch == writer.epoch {
		t.Fatalf("reserve replacement runtime with a fresh epoch: applied=%t err=%v", applied, err)
	}
	_, replacementBefore := projectRuntimeReadback(t, reg, replacement)
	if err := writer.PutLifecycleWithTimestamps(LifecycleActive, "", materializedAt, firstCallAt); !errors.Is(err, ErrLSPRuntimeStale) {
		t.Fatalf("old lifecycle writer did not refuse the replacement: %v", err)
	}
	if err := writer.PutLastToolsCallAt(lastCallAt); !errors.Is(err, ErrLSPRuntimeStale) {
		t.Fatalf("old timestamp writer did not refuse the replacement: %v", err)
	}
	if _, after := projectRuntimeReadback(t, reg, replacement); !bytes.Equal(replacementBefore, after) {
		t.Fatal("old writer altered the replacement attempt")
	}
	if err := reg.SettleDispatchedProjectDemandReservation(ctx, reopened, replacement.Owner, replacement.CreatorID, ProjectDemandCreatorClosed); err != nil {
		t.Fatal(err)
	}
	assertProjectRuntimeOldReaderShape(t, reg, bootstrap.RegistrationID)
	assertOrdinaryUnchanged()
}

func TestLSPProjectRuntimeLostReleaseReceiptRetainsTheStartingCharge(t *testing.T) {
	reg, root, selector := projectRuntimeFixture(t)
	dispatched, bootstrap := confirmProjectRuntimeFixture(t, reg, root, selector, 1)
	ctx := t.Context()
	lockPath := reg.LockPath()
	receiptErr := errors.New("fixture lost the post-save registry release receipt")
	previousUnlock := flockUnlockFn
	var persistedEpoch string
	var persistedBytes []byte
	var actualReleaseErr error
	var writer LSPRuntimeWriter
	var applied bool
	var err error
	func() {
		flockUnlockFn = func(lock *flock.Flock) error {
			if lock.Path() == lockPath && persistedEpoch == "" {
				file, raw, readErr := reg.readProjectDemandRegistry()
				if readErr == nil && len(file.Projects) == 1 {
					row := file.Projects[0]
					if row.Attempt != nil && row.Attempt.AttemptID == bootstrap.AttemptID &&
						row.Runtime != nil && row.Runtime.Lifecycle == LifecycleStarting && row.Runtime.Epoch != "" {
						persistedEpoch, persistedBytes = row.Runtime.Epoch, raw
						actualReleaseErr = previousUnlock(lock)
						return errors.Join(actualReleaseErr, receiptErr)
					}
				}
			}
			return previousUnlock(lock)
		}
		defer func() {
			flockUnlockFn = previousUnlock
			if persistedEpoch != "" && actualReleaseErr == nil {
				// Only the synthetic unknown is cleared, after real unlock succeeded.
				unconfirmedLockReleasesMu.Lock()
				delete(unconfirmedLockReleases, lockPath)
				unconfirmedLockReleasesMu.Unlock()
			}
		}()
		writer, applied, err = NewProjectProxyRuntimeWriter(bootstrap).ReserveMaterializedSlot(ctx, 0, 0, nil, nil)
	}()
	if persistedEpoch == "" || actualReleaseErr != nil || !applied || writer.epoch != persistedEpoch ||
		!errors.Is(err, receiptErr) || !IsAppliedLockReleaseUnconfirmed(err) {
		t.Fatalf("durable reservation did not retain its exact applied outcome: applied=%t actual release=%v err=%v", applied, actualReleaseErr, err)
	}
	row, after := projectRuntimeReadback(t, reg, bootstrap)
	if row.Runtime == nil || row.Runtime.Epoch != persistedEpoch || row.Runtime.Lifecycle != LifecycleStarting || !bytes.Equal(persistedBytes, after) {
		t.Fatal("failed release receipt changed or cleared the persisted Starting charge")
	}
	assertDemandRegistryPorts(t, reg, bootstrap.Port)
	if err := reg.SettleDispatchedProjectDemandReservation(ctx, dispatched, bootstrap.Owner, bootstrap.CreatorID, ProjectDemandCreatorClosed); err != nil {
		t.Fatal(err)
	}
	assertProjectRuntimeOldReaderShape(t, reg, bootstrap.RegistrationID)
}
