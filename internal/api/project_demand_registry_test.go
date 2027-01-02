package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gofrs/flock"

	"mcp-local-hub/internal/config"
)

func TestProjectDemandReservationHandoffKeepsOnlyTupleLease(t *testing.T) {
	h := newRegisterHarness(t)
	defer h.restore()
	reg := NewRegistry(h.regPath)
	root, selector := trustedDemandRegistryProject(t, t.TempDir(), "project")
	ctx := t.Context()
	trustPath, err := DefaultLSPTrustedRootsPathReadOnly()
	if err != nil {
		t.Fatal(err)
	}
	var first ProjectDemandReservation
	var descriptor SupervisorDaemon
	err = reg.WithProjectDemandReservation(ctx, root, selector, "go", "", func(reservation ProjectDemandReservation, fresh bool) error {
		if !fresh {
			t.Fatal("first handoff did not get a fresh reservation")
		}
		first = reservation
		if err := reg.StartProjectDemandReservation(ctx, reservation, func() error {
			t.Fatal("starter entered before tuple release")
			return nil
		}); !errors.Is(err, errProjectDemandRegistryChanged) {
			t.Fatalf("unreleased tuple granted start: %v", err)
		}
		var err error
		descriptor, err = reservation.Descriptor(testCanonicalMcphubPathOverride)
		if err != nil {
			return err
		}
		if descriptor.ProjectDemandSelector != selector || descriptor.LSPRegistrationID != reservation.value.Definition.RegistrationID {
			t.Fatal("descriptor does not identify the reserved project")
		}
		file, _, err := reg.readProjectDemandRegistry()
		if err != nil {
			return err
		}
		if _, err := file.matches(reservation.value); err != nil {
			return err
		}
		lease, acquired, err := reg.TryLSPRegistrationLease(LSPRegistrationKey{WorkspaceKey: WorkspaceKey(root), Language: "go"})
		if err != nil {
			return err
		}
		if acquired {
			return errors.Join(errors.New("tuple lease was released before handoff"), lease.Release())
		}
		unlock, locked, err := reg.TryLock()
		if err != nil || !locked {
			return errors.Join(errors.New("registry lock was held at handoff"), err)
		}
		if err := unlock(); err != nil {
			return err
		}
		trust := flock.New(trustPath + lspTrustedRootsLockSuffix)
		locked, err = trust.TryLock()
		if err != nil || !locked {
			return errors.Join(errors.New("trust lock was held at handoff"), err, trust.Close())
		}
		return trust.Close()
	})
	if err != nil {
		t.Fatal(err)
	}
	before, err := reg.readProjectDemandBytes()
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{"", descriptor.LSPRegistrationID} {
		if err := reg.WithProjectDemandReservation(ctx, root, selector, "go", expected, func(reservation ProjectDemandReservation, fresh bool) error {
			if fresh || !reservation.SameAttempt(first) {
				return errors.New("existing attempt was replaced")
			}
			if err := reg.AbandonProjectDemandReservation(ctx, reservation); !errors.Is(err, errProjectDemandRegistryChanged) {
				return errors.New("existing attempt could be abandoned")
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	advanced := first
	advanced.value.Phase, advanced.value.Launch = projectDemandDispatched, demandRegistryFixtureLaunch(1)
	if !first.SameAttempt(advanced) || first.SameAttempt(ProjectDemandReservation{}) {
		t.Fatal("attempt identity depends on phase or accepts a zero token")
	}
	if _, err := reg.reserveProjectDemand(ctx, root, selector, "go"); !errors.Is(err, errProjectDemandRegistryChanged) {
		t.Fatalf("private reserve changed its existing-attempt rule: %v", err)
	}
	after, err := reg.readProjectDemandBytes()
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("existing-attempt handoff rewrote the registry: %v", err)
	}
	startErr := errors.New("fixture starter failed after entry")
	if err := reg.StartProjectDemandReservation(ctx, first, func() error {
		if err := reg.AbandonProjectDemandReservation(ctx, first); !errors.Is(err, errProjectDemandRegistryChanged) {
			t.Fatalf("starter entry did not consume abandonment authority: %v", err)
		}
		return startErr
	}); !errors.Is(err, startErr) {
		t.Fatalf("controlled start error lost: %v", err)
	}
	if err := reg.StartProjectDemandReservation(ctx, first, func() error {
		t.Fatal("controlled start was replayed")
		return nil
	}); !errors.Is(err, errProjectDemandRegistryChanged) {
		t.Fatalf("start error allowed replay: %v", err)
	}
	if err := reg.AbandonProjectDemandReservation(ctx, first); !errors.Is(err, errProjectDemandRegistryChanged) {
		t.Fatalf("start error granted abandonment: %v", err)
	}
	launch := demandRegistryFixtureLaunch(1)
	if _, err := reg.DispatchProjectDemandReservation(ctx, first, launch.Owner, launch.CreatorGeneration); !errors.Is(err, errProjectDemandRegistryChanged) {
		t.Fatalf("finished start callback granted late dispatch: %v", err)
	}
	assertDemandRegistryPorts(t, reg, descriptor.Port)
}

func TestProjectDemandReservationDispatchAndSettleExactCreator(t *testing.T) {
	for _, test := range []struct {
		name    string
		outcome ProjectDemandCreatorOutcome
	}{
		{"never created", ProjectDemandNeverCreated},
		{"creator closed", ProjectDemandCreatorClosed},
	} {
		t.Run(test.name, func(t *testing.T) {
			h := newRegisterHarness(t)
			defer h.restore()
			reg := NewRegistry(h.regPath)
			ctx := t.Context()
			root, selector := trustedDemandRegistryProject(t, t.TempDir(), "project")
			reserved := attachDemandRegistryFixture(t, reg, root, selector)
			copyOfReserved := reserved
			launch := demandRegistryFixtureLaunch(1)
			if _, err := reg.DispatchProjectDemandReservation(ctx, reserved, launch.Owner, launch.CreatorGeneration); !errors.Is(err, errProjectDemandRegistryChanged) {
				t.Fatalf("dispatch before controlled start was accepted: %v", err)
			}
			wrongRegistry := NewRegistry(filepath.Join(t.TempDir(), "workspaces.yaml"))
			var dispatched ProjectDemandReservation
			if err := reg.StartProjectDemandReservation(ctx, reserved, func() error {
				if _, err := wrongRegistry.DispatchProjectDemandReservation(ctx, reserved, launch.Owner, launch.CreatorGeneration); !errors.Is(err, errProjectDemandRegistryChanged) {
					t.Fatalf("dispatch accepted a different registry: %v", err)
				}
				if _, err := reg.DispatchProjectDemandReservation(ctx, reserved, launch.Owner, 0); !errors.Is(err, errProjectDemandRegistryChanged) {
					t.Fatalf("dispatch accepted a missing creator ID: %v", err)
				}
				if _, err := reg.DispatchProjectDemandReservation(ctx, reserved, SupervisorLockOwner{}, launch.CreatorGeneration); !errors.Is(err, errProjectDemandRegistryChanged) {
					t.Fatalf("dispatch accepted a missing Supervisor owner: %v", err)
				}
				var err error
				dispatched, err = reg.DispatchProjectDemandReservation(ctx, reserved, launch.Owner, launch.CreatorGeneration)
				if err != nil {
					return err
				}
				if _, err := reg.DispatchProjectDemandReservation(ctx, copyOfReserved, launch.Owner, launch.CreatorGeneration+1); !errors.Is(err, errProjectDemandRegistryChanged) {
					t.Fatalf("copied permit allowed a second dispatch: %v", err)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if !dispatched.SameAttempt(reserved) || dispatched.value.Phase != projectDemandDispatched || dispatched.value.Launch != launch {
				t.Fatal("dispatch did not retain the attempt and exact creator")
			}
			file, _, err := reg.readProjectDemandRegistry()
			if err != nil {
				t.Fatal(err)
			}
			index, err := file.matches(dispatched.value)
			if err != nil || file.Projects[index].Published {
				t.Fatalf("dispatch was not persisted as an unpublished attempt: %v", err)
			}
			wrongOwner := launch.Owner
			wrongOwner.StartedAt = "2026-01-01T00:00:01Z"
			for _, wrong := range []struct {
				registry    *Registry
				reservation ProjectDemandReservation
				owner       SupervisorLockOwner
				creatorID   uint64
				outcome     ProjectDemandCreatorOutcome
			}{
				{reg, reserved, launch.Owner, launch.CreatorGeneration, test.outcome},
				{reg, dispatched, wrongOwner, launch.CreatorGeneration, test.outcome},
				{reg, dispatched, launch.Owner, launch.CreatorGeneration + 1, test.outcome},
				{reg, dispatched, launch.Owner, launch.CreatorGeneration, 0},
				{wrongRegistry, dispatched, launch.Owner, launch.CreatorGeneration, test.outcome},
			} {
				if err := wrong.registry.SettleDispatchedProjectDemandReservation(ctx, wrong.reservation, wrong.owner, wrong.creatorID, wrong.outcome); !errors.Is(err, errProjectDemandRegistryChanged) {
					t.Fatalf("stale or incomplete creator proof settled the attempt: %v", err)
				}
			}
			assertDemandRegistryPorts(t, reg, reserved.value.Port)
			if err := reg.SettleDispatchedProjectDemandReservation(ctx, dispatched, launch.Owner, launch.CreatorGeneration, test.outcome); err != nil {
				t.Fatal(err)
			}
			assertDemandRegistryPorts(t, reg)
			replacement := attachDemandRegistryFixture(t, reg, root, selector)
			if replacement.value.Port != reserved.value.Port || replacement.SameAttempt(reserved) {
				t.Fatal("exact settlement did not permit an independent reservation on the same port")
			}
			if err := reg.SettleDispatchedProjectDemandReservation(ctx, dispatched, launch.Owner, launch.CreatorGeneration, test.outcome); !errors.Is(err, errProjectDemandRegistryChanged) {
				t.Fatalf("stale settlement affected a replacement: %v", err)
			}
			assertDemandRegistryPorts(t, reg, replacement.value.Port)
		})
	}
}

func attachDemandRegistryFixture(t *testing.T, reg *Registry, root, selector string) ProjectDemandReservation {
	t.Helper()
	var reserved ProjectDemandReservation
	if err := reg.WithProjectDemandReservation(t.Context(), root, selector, "go", "", func(reservation ProjectDemandReservation, fresh bool) error {
		if !fresh {
			t.Fatal("expected a fresh reservation")
		}
		reserved = reservation
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return reserved
}

func dispatchDemandRegistryFixture(t *testing.T, reg *Registry, root, selector string, launch projectDemandLaunch) ProjectDemandReservation {
	t.Helper()
	reserved := attachDemandRegistryFixture(t, reg, root, selector)
	var dispatched ProjectDemandReservation
	if err := reg.StartProjectDemandReservation(t.Context(), reserved, func() error {
		var err error
		dispatched, err = reg.DispatchProjectDemandReservation(t.Context(), reserved, launch.Owner, launch.CreatorGeneration)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return dispatched
}

func TestProjectDemandReservationConfirmBeforeCreatorClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newRegisterHarness(t)
		defer h.restore()
		writeDemandConfirmationIntentFixture(t)
		reg := NewRegistry(h.regPath)
		root, selector := trustedDemandRegistryProject(t, t.TempDir(), "project")
		launch := demandRegistryFixtureLaunch(1)
		dispatched := dispatchDemandRegistryFixture(t, reg, root, selector, launch)
		proofEntered, proofRelease := make(chan struct{}), make(chan struct{})
		release := sync.OnceFunc(func() { close(proofRelease) })
		defer release()
		type confirmation struct {
			snapshot ProjectDemandReservation
			err      error
		}
		confirmed := make(chan confirmation, 1)
		go func() {
			snapshot, err := reg.ConfirmProjectDemandReservation(t.Context(), dispatched, launch.Owner, launch.CreatorGeneration, func() error {
				close(proofEntered)
				<-proofRelease
				return nil
			})
			confirmed <- confirmation{snapshot, err}
		}()
		select {
		case <-proofEntered:
		case result := <-confirmed:
			t.Fatalf("confirmation never reached proof: %v", result.err)
		}
		closed := make(chan error, 1)
		go func() {
			closed <- reg.SettleDispatchedProjectDemandReservation(t.Context(), dispatched, launch.Owner, launch.CreatorGeneration, ProjectDemandCreatorClosed)
		}()
		synctest.Wait()
		select {
		case err := <-closed:
			t.Fatalf("close completed while confirmation held the tuple: %v", err)
		default:
		}
		release()
		result := <-confirmed
		if result.err != nil || !result.snapshot.Confirmed() || !result.snapshot.SameAttempt(dispatched) || dispatched.Confirmed() {
			t.Fatalf("confirmation snapshot does not identify the verified attempt: %v", result.err)
		}
		if err := <-closed; err != nil {
			t.Fatal(err)
		}
		assertClosedPublishedDemand(t, reg, dispatched)
		cold := attachDemandRegistryFixture(t, reg, root, selector)
		if cold.Confirmed() || cold.SameAttempt(dispatched) || cold.value.Definition != dispatched.value.Definition {
			t.Fatal("a new attempt did not retain the published definition")
		}
	})
}

func TestProjectDemandReservationCreatorCloseBeforeConfirm(t *testing.T) {
	h := newRegisterHarness(t)
	defer h.restore()
	reg := NewRegistry(h.regPath)
	root, selector := trustedDemandRegistryProject(t, t.TempDir(), "project")
	launch := demandRegistryFixtureLaunch(1)
	dispatched := dispatchDemandRegistryFixture(t, reg, root, selector, launch)
	if err := reg.SettleDispatchedProjectDemandReservation(t.Context(), dispatched, launch.Owner, launch.CreatorGeneration, ProjectDemandCreatorClosed); err != nil {
		t.Fatal(err)
	}
	check := func() error {
		t.Fatal("closed attempt reached readiness proof")
		return nil
	}
	if snapshot, err := reg.ConfirmProjectDemandReservation(t.Context(), dispatched, launch.Owner, launch.CreatorGeneration, check); !errors.Is(err, errProjectDemandRegistryChanged) || snapshot.Confirmed() {
		t.Fatalf("confirmation admitted a closed attempt: %v", err)
	}
	assertDemandRegistryPorts(t, reg)
	if _, published, err := reg.projectDemandDefinition(selector, "go"); err != nil || published {
		t.Fatalf("closure published an unconfirmed definition: published=%t err=%v", published, err)
	}
}

func assertClosedPublishedDemand(t *testing.T, reg *Registry, dispatched ProjectDemandReservation) {
	t.Helper()
	assertDemandRegistryPorts(t, reg)
	expected := dispatched.value.Definition
	if definition, present, err := reg.projectDemandDefinition(expected.Selector, expected.Language); err != nil || !present || definition != expected {
		t.Fatalf("exact close did not retain the published definition: present=%t err=%v", present, err)
	}
}

func TestProjectDemandReservationLostConfirmationReceiptCanCloseWithoutReplay(t *testing.T) {
	h := newRegisterHarness(t)
	defer h.restore()
	writeDemandConfirmationIntentFixture(t)
	reg := NewRegistry(h.regPath)
	root, selector := trustedDemandRegistryProject(t, t.TempDir(), "project")
	launch := demandRegistryFixtureLaunch(1)
	dispatched := dispatchDemandRegistryFixture(t, reg, root, selector, launch)
	ctx := t.Context()
	wrongOwner := launch.Owner
	wrongOwner.StartedAt = "2026-01-01T00:00:01Z"
	wrongRegistry := NewRegistry(filepath.Join(t.TempDir(), "workspaces.yaml"))
	refuseProof := func() error {
		t.Fatal("invalid or repeated confirmation reached readiness proof")
		return nil
	}
	for _, wrong := range []struct {
		registry *Registry
		owner    SupervisorLockOwner
		id       uint64
	}{
		{reg, wrongOwner, launch.CreatorGeneration},
		{reg, launch.Owner, launch.CreatorGeneration + 1},
		{wrongRegistry, launch.Owner, launch.CreatorGeneration},
	} {
		if snapshot, err := wrong.registry.ConfirmProjectDemandReservation(ctx, dispatched, wrong.owner, wrong.id, refuseProof); !errors.Is(err, errProjectDemandRegistryChanged) || snapshot.Confirmed() {
			t.Fatalf("confirmation accepted a different registry or original creator: %v", err)
		}
	}
	confirmCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	previous := flockUnlockFn
	lockPath := reg.LockPath()
	var persisted bool
	var readbackErr error
	expected := dispatched.value
	expected.Phase = projectDemandConfirmed
	flockUnlockFn = func(lock *flock.Flock) error {
		if lock.Path() == lockPath && !persisted {
			file, _, err := reg.readProjectDemandRegistry()
			readbackErr = err
			if err == nil {
				index, matchErr := file.matches(expected)
				if matchErr == nil && file.Projects[index].Published {
					persisted = true
					cancel()
				}
			}
		}
		return previous(lock)
	}
	t.Cleanup(func() { flockUnlockFn = previous })
	snapshot, err := reg.ConfirmProjectDemandReservation(confirmCtx, dispatched, launch.Owner, launch.CreatorGeneration, func() error { return nil })
	if err != context.Canceled || snapshot.Confirmed() || !persisted || readbackErr != nil {
		t.Fatalf("confirmed write did not survive lost receipt: persisted=%t err=%v read=%v", persisted, err, readbackErr)
	}
	if _, err := reg.ConfirmProjectDemandReservation(ctx, dispatched, launch.Owner, launch.CreatorGeneration, refuseProof); !errors.Is(err, errProjectDemandRegistryChanged) {
		t.Fatalf("lost receipt allowed confirmation replay: %v", err)
	}
	if err := reg.SettleDispatchedProjectDemandReservation(ctx, dispatched, launch.Owner, launch.CreatorGeneration, ProjectDemandNeverCreated); !errors.Is(err, errProjectDemandRegistryChanged) {
		t.Fatalf("confirmed attempt accepted a never-created assertion: %v", err)
	}
	if err := reg.settleProjectDemand(ctx, dispatched.value, projectDemandSettlement{AttemptID: dispatched.value.AttemptID, Launch: launch, Kind: projectDemandCreatorClosed}); !errors.Is(err, errProjectDemandRegistryChanged) {
		t.Fatalf("private settlement accepted a changed preimage: %v", err)
	}
	if err := reg.SettleDispatchedProjectDemandReservation(ctx, dispatched, launch.Owner, launch.CreatorGeneration, ProjectDemandCreatorClosed); err != nil {
		t.Fatal(err)
	}
	assertClosedPublishedDemand(t, reg, dispatched)
}

func writeDemandConfirmationIntentFixture(t *testing.T) string {
	t.Helper()
	path, err := DefaultSupervisorIntentPathReadOnly()
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteSupervisorIntent(path, &SupervisorIntentFile{Version: 1}); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestProjectDemandConfirmationRefusesBusyIntentWithoutWaiting(t *testing.T) {
	h := newRegisterHarness(t)
	defer h.restore()
	path := writeDemandConfirmationIntentFixture(t)
	reg := NewRegistry(h.regPath)
	root, selector := trustedDemandRegistryProject(t, t.TempDir(), "project")
	launch := demandRegistryFixtureLaunch(1)
	dispatched := dispatchDemandRegistryFixture(t, reg, root, selector, launch)
	unlock, err := lockSupervisorIntent(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = unlock() }()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := reg.ConfirmProjectDemandReservation(ctx, dispatched, launch.Owner, launch.CreatorGeneration, func() error { return nil })
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, errProjectDemandIntent) {
			t.Fatalf("confirmation did not refuse a busy intent writer: %v", err)
		}
	case <-ctx.Done():
		_ = unlock()
		<-done
		t.Fatal("confirmation waited for intent while holding the registry lock")
	}
	free, locked, err := reg.TryLock()
	if err != nil || !locked {
		t.Fatalf("busy intent refusal retained registry lock: %v", err)
	}
	if err := free(); err != nil {
		t.Fatal(err)
	}
	assertUnpublishedDispatch(t, reg, dispatched)
}

func TestProjectDemandConfirmationRereadsPersistedStopAfterVerifier(t *testing.T) {
	h := newRegisterHarness(t)
	defer h.restore()
	path := writeDemandConfirmationIntentFixture(t)
	reg := NewRegistry(h.regPath)
	root, selector := trustedDemandRegistryProject(t, t.TempDir(), "project")
	launch := demandRegistryFixtureLaunch(1)
	dispatched := dispatchDemandRegistryFixture(t, reg, root, selector, launch)
	var stopped bool
	snapshot, err := reg.ConfirmProjectDemandReservation(t.Context(), dispatched, launch.Owner, launch.CreatorGeneration, func() error {
		// Simulate an operator write after the caller has checked process and
		// stop state, before the final publication fence.
		unlock, err := tryProjectDemandIntentLock(path)
		if err != nil {
			return err
		}
		if err := unlock(); err != nil {
			return err
		}
		writeErr := NewAPI().WriteStopIntent(dispatched.value.Definition.TaskName, DaemonIntent{
			Desired: IntentDesiredStopped, Reason: IntentReasonUserStop, UpdatedAt: time.Now().UTC(),
		}, "operator")
		stopped = writeErr == nil
		return writeErr
	})
	if !stopped || !errors.Is(err, errProjectDemandIntent) || snapshot.Confirmed() {
		t.Fatalf("late persisted stop did not prevent confirmation: written=%t err=%v", stopped, err)
	}
	assertUnpublishedDispatch(t, reg, dispatched)
}

func assertUnpublishedDispatch(t *testing.T, reg *Registry, dispatched ProjectDemandReservation) {
	t.Helper()
	file, _, err := reg.readProjectDemandRegistry()
	if err != nil {
		t.Fatal(err)
	}
	index, err := file.matches(dispatched.value)
	if err != nil || file.Projects[index].Published {
		t.Fatalf("unconfirmed attempt was published or changed: %v", err)
	}
}

func TestProjectDemandConfirmationHoldsIntentThroughPersistedSave(t *testing.T) {
	for _, test := range []struct {
		name      string
		unlockErr error
	}{
		{name: "clean release"},
		{name: "unconfirmed release", unlockErr: errors.New("fixture could not confirm intent unlock")},
	} {
		t.Run(test.name, func(t *testing.T) {
			h := newRegisterHarness(t)
			defer h.restore()
			path := writeDemandConfirmationIntentFixture(t)
			reg := NewRegistry(h.regPath)
			root, selector := trustedDemandRegistryProject(t, t.TempDir(), "project")
			launch := demandRegistryFixtureLaunch(1)
			dispatched := dispatchDemandRegistryFixture(t, reg, root, selector, launch)
			lockPath := supervisorIntentLockPath(path)
			previous := flockUnlockFn
			var readbackErr error
			var publishedAtUnlock bool
			flockUnlockFn = func(lock *flock.Flock) error {
				if lock.Path() != lockPath {
					return previous(lock)
				}
				file, _, err := reg.readProjectDemandRegistry()
				readbackErr = err
				if err == nil {
					expected := dispatched.value
					expected.Phase = projectDemandConfirmed
					index, matchErr := file.matches(expected)
					publishedAtUnlock = matchErr == nil && file.Projects[index].Published
				}
				return errors.Join(previous(lock), test.unlockErr)
			}
			t.Cleanup(func() {
				flockUnlockFn = previous
				unconfirmedLockReleasesMu.Lock()
				delete(unconfirmedLockReleases, lockPath)
				unconfirmedLockReleasesMu.Unlock()
			})
			snapshot, err := reg.ConfirmProjectDemandReservation(t.Context(), dispatched, launch.Owner, launch.CreatorGeneration, func() error { return nil })
			if test.unlockErr == nil {
				if err != nil || !snapshot.Confirmed() {
					t.Fatalf("clean stop fence did not confirm: %v", err)
				}
			} else if !errors.Is(err, test.unlockErr) || !IsAppliedLockReleaseUnconfirmed(err) || snapshot.Confirmed() {
				t.Fatalf("unconfirmed intent release returned readiness or lost its error: %v", err)
			}
			if !publishedAtUnlock || readbackErr != nil {
				t.Fatalf("confirmed attempt was not persisted at the intent unlock: %v", readbackErr)
			}
		})
	}
}

func TestProjectDemandConfirmationRefusesAbsentIntent(t *testing.T) {
	h := newRegisterHarness(t)
	defer h.restore()
	reg := NewRegistry(h.regPath)
	root, selector := trustedDemandRegistryProject(t, t.TempDir(), "project")
	launch := demandRegistryFixtureLaunch(1)
	dispatched := dispatchDemandRegistryFixture(t, reg, root, selector, launch)
	snapshot, err := reg.ConfirmProjectDemandReservation(t.Context(), dispatched, launch.Owner, launch.CreatorGeneration, func() error { return nil })
	if !errors.Is(err, errProjectDemandIntent) || snapshot.Confirmed() {
		t.Fatalf("absent stop authority allowed confirmation: %v", err)
	}
	assertUnpublishedDispatch(t, reg, dispatched)
}

func TestCheckProjectDemandStopUsesNormalizedIntent(t *testing.T) {
	const bare = "project-task"
	canonical := canonicalIntentTaskKey(bare)
	old := time.Unix(1, 0).UTC()
	newer := old.Add(time.Second)
	stopped := DaemonIntent{Desired: IntentDesiredStopped, Reason: IntentReasonUserStop, UpdatedAt: old}
	running := DaemonIntent{Desired: IntentDesiredRunning, UpdatedAt: old}
	for _, test := range []struct {
		name    string
		stops   map[string]DaemonIntent
		blocked bool
	}{
		{name: "absent"},
		{name: "explicit running", stops: map[string]DaemonIntent{canonical: running}},
		{name: "persisted expired stop", stops: map[string]DaemonIntent{bare: stopped}, blocked: true},
		{name: "present empty", stops: map[string]DaemonIntent{canonical: {}}, blocked: true},
		{name: "unknown", stops: map[string]DaemonIntent{canonical: {Desired: "unknown"}}, blocked: true},
		{name: "newer bare stop", stops: map[string]DaemonIntent{canonical: running, bare: {Desired: IntentDesiredStopped, UpdatedAt: newer}}, blocked: true},
		{name: "newer bare running", stops: map[string]DaemonIntent{canonical: stopped, bare: {Desired: IntentDesiredRunning, UpdatedAt: newer}}},
		{name: "canonical running wins tie", stops: map[string]DaemonIntent{canonical: running, bare: stopped}},
		{name: "canonical stop wins tie", stops: map[string]DaemonIntent{canonical: stopped, bare: running}, blocked: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			for _, stops := range []map[string]DaemonIntent{test.stops, normalizeDaemonIntentMapKeys(test.stops)} {
				for _, task := range []string{bare, canonical} {
					err := CheckProjectDemandStop(stops, task)
					if (err != nil) != test.blocked {
						t.Fatalf("stop decision for %q = %v, blocked=%t", task, err, test.blocked)
					}
				}
			}
		})
	}
}

func TestProjectDemandConfirmationRefusesPersistedNullOrExpiredStop(t *testing.T) {
	for _, test := range []struct {
		name string
		stop *DaemonIntent
	}{
		{name: "null"},
		{name: "expired", stop: &DaemonIntent{Desired: IntentDesiredStopped, Reason: IntentReasonUserStop, UpdatedAt: time.Unix(1, 0).UTC()}},
	} {
		t.Run(test.name, func(t *testing.T) {
			h := newRegisterHarness(t)
			defer h.restore()
			reg := NewRegistry(h.regPath)
			root, selector := trustedDemandRegistryProject(t, t.TempDir(), "project")
			launch := demandRegistryFixtureLaunch(1)
			dispatched := dispatchDemandRegistryFixture(t, reg, root, selector, launch)
			path, err := DefaultSupervisorIntentPathReadOnly()
			if err != nil {
				t.Fatal(err)
			}
			intent := struct {
				Version int                      `json:"version"`
				Stops   map[string]*DaemonIntent `json:"stops"`
			}{Version: 1, Stops: map[string]*DaemonIntent{dispatched.value.Definition.TaskName: test.stop}}
			raw, err := json.Marshal(intent)
			if err != nil {
				t.Fatal(err)
			}
			if err := WriteStateFileBytesAtomic(path, raw); err != nil {
				t.Fatal(err)
			}
			snapshot, err := reg.ConfirmProjectDemandReservation(t.Context(), dispatched, launch.Owner, launch.CreatorGeneration, func() error { return nil })
			if !errors.Is(err, errProjectDemandIntent) || snapshot.Confirmed() {
				t.Fatalf("persisted stop entry allowed confirmation: %v", err)
			}
			assertUnpublishedDispatch(t, reg, dispatched)
			if err := reg.SettleDispatchedProjectDemandReservation(t.Context(), dispatched, launch.Owner, launch.CreatorGeneration, ProjectDemandNeverCreated); err != nil {
				t.Fatalf("stop prevented settlement of the original reservation: %v", err)
			}
			assertDemandRegistryPorts(t, reg)
		})
	}
}

func TestProjectProxyRegistryBindsDispatchedAndServesConfirmedAttempt(t *testing.T) {
	h := newRegisterHarness(t)
	defer h.restore()
	intentPath := writeDemandConfirmationIntentFixture(t)
	reg := NewRegistry(h.regPath)
	root, selector := trustedDemandRegistryProject(t, t.TempDir(), "project")
	launch := demandRegistryFixtureLaunch(1)
	dispatched, bootstrap := proxyBootstrapFixture(t, reg, root, selector, launch)
	tryProof := func(WorkspaceEntry) error {
		t.Fatal("an ineligible attempt reached Bind")
		return nil
	}
	if _, err := reg.ProjectProxyBootstrap(dispatched, launch.Owner, launch.CreatorGeneration+1); !errors.Is(err, errProjectDemandRegistryChanged) {
		t.Fatalf("a different creator obtained a projection: %v", err)
	}
	if err := reg.CheckProjectProxyReady(t.Context(), bootstrap); !errors.Is(err, errProjectDemandRegistryChanged) {
		t.Fatalf("dispatched attempt could serve: %v", err)
	}
	before, err := reg.readProjectDemandBytes()
	if err != nil {
		t.Fatal(err)
	}
	trustPath, err := DefaultLSPTrustedRootsPathReadOnly()
	if err != nil {
		t.Fatal(err)
	}
	var bound bool
	if err := reg.WithProjectProxyBind(t.Context(), bootstrap, func(row WorkspaceEntry) error {
		bound = true
		if !registrationRegistryRowsMatch(row, dispatched.value.workspaceEntry()) {
			t.Fatal("Bind did not receive the exact projected row")
		}
		lease, locked, err := reg.TryLSPRegistrationLease(LSPRegistrationKey{WorkspaceKey: row.WorkspaceKey, Language: row.Language})
		if locked {
			_ = lease.Release()
		}
		if err != nil || locked {
			t.Fatalf("Bind did not hold the tuple lease: %v", err)
		}
		for _, check := range []struct {
			name string
			try  func() (func() error, bool, error)
		}{
			{"registry", reg.TryLock},
			{"intent", func() (func() error, bool, error) { return tryLockSupervisorIntent(intentPath) }},
		} {
			unlock, locked, err := check.try()
			if locked {
				_ = unlock()
			}
			if err != nil || locked {
				t.Fatalf("Bind did not hold the %s lock: %v", check.name, err)
			}
		}
		trust := flock.New(trustPath + lspTrustedRootsLockSuffix)
		locked, err = trust.TryLock()
		closeErr := trust.Close()
		if err != nil || closeErr != nil || locked {
			t.Fatalf("Bind did not hold the trust read lock: lock=%v close=%v", err, closeErr)
		}
		return nil
	}); err != nil || !bound {
		t.Fatalf("exact dispatch could not bind: %v", err)
	}
	after, err := reg.readProjectDemandBytes()
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("Bind rewrote the reservation: %v", err)
	}
	if _, err := os.Lstat(h.regPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Bind wrote a legacy registry row: %v", err)
	}
	if _, err := reg.ConfirmProjectDemandReservation(t.Context(), dispatched, launch.Owner, launch.CreatorGeneration, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if err := reg.CheckProjectProxyReady(t.Context(), bootstrap); err != nil {
		t.Fatalf("exact confirmed project could not serve: %v", err)
	}
	if err := reg.WithProjectProxyBind(t.Context(), bootstrap, tryProof); !errors.Is(err, errProjectDemandRegistryChanged) {
		t.Fatalf("confirmed attempt was allowed to bind again: %v", err)
	}
	if err := reg.SettleDispatchedProjectDemandReservation(t.Context(), dispatched, launch.Owner, launch.CreatorGeneration, ProjectDemandCreatorClosed); err != nil {
		t.Fatal(err)
	}
	_, replacement := proxyBootstrapFixture(t, reg, root, selector, demandRegistryFixtureLaunch(2))
	if replacement.RegistrationID != bootstrap.RegistrationID || replacement.AttemptID == bootstrap.AttemptID {
		t.Fatal("replacement lost the stable binding or reused the old attempt")
	}
	if err := reg.WithProjectProxyBind(t.Context(), bootstrap, tryProof); !errors.Is(err, errProjectDemandRegistryChanged) {
		t.Fatalf("stale bootstrap borrowed the replacement: %v", err)
	}
}

func proxyBootstrapFixture(t *testing.T, reg *Registry, root, selector string, launch projectDemandLaunch) (ProjectDemandReservation, ProjectProxyBootstrapV1) {
	t.Helper()
	dispatched := dispatchDemandRegistryFixture(t, reg, root, selector, launch)
	bootstrap, err := reg.ProjectProxyBootstrap(dispatched, launch.Owner, launch.CreatorGeneration)
	if err != nil || !bootstrap.Valid() {
		t.Fatalf("project the exact dispatch: %v", err)
	}
	return dispatched, bootstrap
}

func TestProjectProxyRegistryRejectsStaleOrConflictingBootstrap(t *testing.T) {
	h := newRegisterHarness(t)
	defer h.restore()
	writeDemandConfirmationIntentFixture(t)
	reg := NewRegistry(h.regPath)
	base := t.TempDir()
	root, selector := trustedDemandRegistryProject(t, base, "project")
	_, bootstrap := proxyBootstrapFixture(t, reg, root, selector, demandRegistryFixtureLaunch(1))
	refuse := func(WorkspaceEntry) error {
		t.Fatal("invalid or conflicted bootstrap reached Bind")
		return nil
	}
	for _, edit := range []func(*ProjectProxyBootstrapV1){
		func(b *ProjectProxyBootstrapV1) { b.AttemptID += "-stale" },
		func(b *ProjectProxyBootstrapV1) { b.CreatorID++ },
		func(b *ProjectProxyBootstrapV1) { b.Owner.StartedAt = "2026-01-01T00:00:01Z" },
		func(b *ProjectProxyBootstrapV1) { b.RegistryPath = filepath.Join(base, "other.yaml") },
	} {
		changed := bootstrap
		edit(&changed)
		if err := reg.WithProjectProxyBind(t.Context(), changed, refuse); err == nil {
			t.Fatal("modified bootstrap was accepted")
		}
	}
	legacyRoot := projectBindingFixtureDir(t, filepath.Join(base, "legacy"))
	ordinary := newEnsuredLSPRegistration(WorkspaceKey(legacyRoot), legacyRoot, "go", "mcp-language-server", bootstrap.Port)
	writeOrdinaryDemandRegistryFixture(t, reg, ordinary)
	if err := reg.WithProjectProxyBind(t.Context(), bootstrap, refuse); !errors.Is(err, errProjectDemandRegistryChanged) {
		t.Fatalf("legacy port collision did not veto Bind: %v", err)
	}
}

func TestProjectProxyRegistryRejectsStoppedOrUntrustedBind(t *testing.T) {
	for _, test := range []string{"stopped", "untrusted"} {
		t.Run(test, func(t *testing.T) {
			h := newRegisterHarness(t)
			defer h.restore()
			writeDemandConfirmationIntentFixture(t)
			reg := NewRegistry(h.regPath)
			root, selector := trustedDemandRegistryProject(t, t.TempDir(), "project")
			_, bootstrap := proxyBootstrapFixture(t, reg, root, selector, demandRegistryFixtureLaunch(1))
			want := errProjectDemandUntrusted
			if test == "stopped" {
				want = errProjectDemandIntent
				if err := NewAPI().WriteStopIntent(bootstrap.TaskName, DaemonIntent{Desired: IntentDesiredStopped, Reason: IntentReasonUserStop, UpdatedAt: time.Now().UTC()}, "operator"); err != nil {
					t.Fatal(err)
				}
			} else if err := RemoveDefaultTrustedRoot(root); err != nil {
				t.Fatal(err)
			}
			err := reg.WithProjectProxyBind(t.Context(), bootstrap, func(WorkspaceEntry) error {
				t.Fatal("refused project reached Bind")
				return nil
			})
			if !errors.Is(err, want) {
				t.Fatalf("project admission refusal lost its error: %v", err)
			}
		})
	}
}

func TestProjectProxyRegistryReportsBindLockReleaseFailure(t *testing.T) {
	h := newRegisterHarness(t)
	defer h.restore()
	ctx := t.Context()
	// Keep the kernel-selected port until Bind enters. The harness supplies
	// registry availability so we can exercise this exact port in isolation.
	portProbe, err := NewListenerWithSOExclusiveContext(ctx, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if portProbe != nil {
			_ = portProbe.Close()
		}
	}()
	port := portProbe.Addr().(*net.TCPAddr).Port
	address := portProbe.Addr().String()
	loadManifest := loadLSPRegisterManifestFn
	loadLSPRegisterManifestFn = func(language string) (*config.ServerManifest, config.LanguageSpec, error) {
		manifest, spec, err := loadManifest(language)
		if err != nil {
			return nil, spec, err
		}
		selected := *manifest
		selected.PortPool = &config.PortPool{Start: port, End: port}
		return &selected, spec, nil
	}
	t.Cleanup(func() { loadLSPRegisterManifestFn = loadManifest })
	intentPath := writeDemandConfirmationIntentFixture(t)
	reg := NewRegistry(h.regPath)
	root, selector := trustedDemandRegistryProject(t, t.TempDir(), "project")
	dispatched, bootstrap := proxyBootstrapFixture(t, reg, root, selector, demandRegistryFixtureLaunch(1))
	before, err := reg.readProjectDemandBytes()
	if err != nil {
		t.Fatal(err)
	}
	var listener net.Listener
	defer func() {
		if listener != nil {
			_ = listener.Close()
		}
	}()
	lockPath := supervisorIntentLockPath(intentPath)
	unlockErr := errors.New("fixture could not confirm proxy bind intent unlock")
	previous := flockUnlockFn
	var occupiedAtUnlock bool
	var collisionErr error
	flockUnlockFn = func(lock *flock.Flock) error {
		if lock.Path() != lockPath {
			return previous(lock)
		}
		if listener != nil && listener.Addr().String() == address {
			var competing net.Listener
			competing, collisionErr = NewListenerWithSOExclusiveContext(ctx, address)
			if competing != nil {
				_ = competing.Close()
			}
			occupiedAtUnlock = IsPortBindRefusedErr(collisionErr) || errors.Is(collisionErr, syscall.EADDRINUSE)
		}
		return errors.Join(previous(lock), unlockErr)
	}
	t.Cleanup(func() {
		flockUnlockFn = previous
		unconfirmedLockReleasesMu.Lock()
		delete(unconfirmedLockReleases, lockPath)
		unconfirmedLockReleasesMu.Unlock()
	})
	err = reg.WithProjectProxyBind(ctx, bootstrap, func(row WorkspaceEntry) error {
		if row.Port != port {
			return errors.New("Bind did not receive the allocated loopback port")
		}
		if err := portProbe.Close(); err != nil {
			return err
		}
		portProbe = nil
		var err error
		listener, err = NewListenerWithSOExclusiveContext(ctx, address)
		return err
	})
	if !occupiedAtUnlock || !errors.Is(err, unlockErr) || !errors.Is(err, ErrLockReleaseUnconfirmed) || IsAppliedLockReleaseUnconfirmed(err) {
		t.Fatalf("bound port or exact release error was missing: occupied=%t collision=%v err=%v", occupiedAtUnlock, collisionErr, err)
	}
	// The callback owner reclaims the bound socket after the failed handoff.
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	listener = nil
	probe, err := NewListenerWithSOExclusiveContext(ctx, address)
	if err != nil {
		t.Fatalf("callback owner left the loopback port occupied: %v", err)
	}
	if err := probe.Close(); err != nil {
		t.Fatal(err)
	}
	assertUnpublishedDispatch(t, reg, dispatched)
	after, err := reg.readProjectDemandBytes()
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("failed Bind changed the demand registry: %v", err)
	}
	if _, err := os.Lstat(h.regPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failed Bind wrote the ordinary registry: %v", err)
	}
}

func TestProjectDemandReservationDispatchRefusalCannotReplay(t *testing.T) {
	h := newRegisterHarness(t)
	defer h.restore()
	reg := NewRegistry(h.regPath)
	ctx := t.Context()
	base := t.TempDir()
	root, selector := trustedDemandRegistryProject(t, base, "project")
	reserved := attachDemandRegistryFixture(t, reg, root, selector)
	ordinaryRoot := projectBindingFixtureDir(t, filepath.Join(base, "ordinary"))
	ordinary := newEnsuredLSPRegistration(WorkspaceKey(ordinaryRoot), ordinaryRoot, "go", "mcp-language-server", reserved.value.Port)
	writeOrdinaryDemandRegistryFixture(t, reg, ordinary)
	launch := demandRegistryFixtureLaunch(1)
	if err := reg.StartProjectDemandReservation(ctx, reserved, func() error {
		first, err := reg.DispatchProjectDemandReservation(ctx, reserved, launch.Owner, launch.CreatorGeneration)
		if !errors.Is(err, errProjectDemandRegistryChanged) || first.SameAttempt(reserved) {
			t.Fatalf("dispatch accepted an ordinary port conflict: %v", err)
		}
		ordinary.Port = 65000
		writeOrdinaryDemandRegistryFixture(t, reg, ordinary)
		if _, err := reg.DispatchProjectDemandReservation(ctx, reserved, launch.Owner, launch.CreatorGeneration); !errors.Is(err, errProjectDemandRegistryChanged) {
			t.Fatalf("resolved conflict allowed replay: %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	file, _, err := reg.readProjectDemandRegistry()
	if err != nil {
		t.Fatal(err)
	}
	index, err := file.matches(reserved.value)
	if err != nil || file.Projects[index].Published {
		t.Fatalf("refused dispatch changed the reserved attempt: %v", err)
	}
}

func TestProjectDemandReservationUncertainDispatchCannotSettle(t *testing.T) {
	h := newRegisterHarness(t)
	defer h.restore()
	reg := NewRegistry(h.regPath)
	ctx := t.Context()
	root, selector := trustedDemandRegistryProject(t, t.TempDir(), "project")
	reserved := attachDemandRegistryFixture(t, reg, root, selector)
	lockPath := reg.LockPath()
	unlockErr := errors.New("fixture could not confirm dispatch registry unlock")
	previous := flockUnlockFn
	flockUnlockFn = func(lock *flock.Flock) error {
		err := previous(lock)
		if lock.Path() == lockPath {
			return errors.Join(err, unlockErr)
		}
		return err
	}
	t.Cleanup(func() {
		flockUnlockFn = previous
		unconfirmedLockReleasesMu.Lock()
		delete(unconfirmedLockReleases, lockPath)
		unconfirmedLockReleasesMu.Unlock()
	})
	launch := demandRegistryFixtureLaunch(1)
	var reported ProjectDemandReservation
	err := reg.StartProjectDemandReservation(ctx, reserved, func() error {
		var err error
		reported, err = reg.DispatchProjectDemandReservation(ctx, reserved, launch.Owner, launch.CreatorGeneration)
		if _, retryErr := reg.DispatchProjectDemandReservation(ctx, reserved, launch.Owner, launch.CreatorGeneration); !errors.Is(retryErr, errProjectDemandRegistryChanged) {
			t.Fatalf("uncertain dispatch reissued the authority: %v", retryErr)
		}
		return err
	})
	if !errors.Is(err, unlockErr) || !IsAppliedLockReleaseUnconfirmed(err) || reported.SameAttempt(reserved) {
		t.Fatalf("uncertain dispatch lost its error or returned an actionable snapshot: %v", err)
	}
	if err := reg.SettleDispatchedProjectDemandReservation(ctx, reported, launch.Owner, launch.CreatorGeneration, ProjectDemandNeverCreated); !errors.Is(err, errProjectDemandRegistryChanged) {
		t.Fatalf("uncertain dispatch granted settlement authority: %v", err)
	}
	file, _, err := reg.readProjectDemandRegistry()
	if err != nil {
		t.Fatal(err)
	}
	expected := reserved.value
	expected.Phase, expected.Launch = projectDemandDispatched, launch
	if _, err := file.matches(expected); err != nil {
		t.Fatalf("uncertain settlement did not retain exact dispatch: %v", err)
	}
}

func TestProjectDemandReservationAbandonsFreshUnusedAttempt(t *testing.T) {
	h := newRegisterHarness(t)
	defer h.restore()
	reg := NewRegistry(h.regPath)
	root, selector := trustedDemandRegistryProject(t, t.TempDir(), "project")
	ctx := t.Context()
	if err := reg.WithProjectDemandReservation(ctx, root, selector, "go", "stale", func(ProjectDemandReservation, bool) error {
		t.Fatal("unknown expected registration ID reached attach")
		return nil
	}); !errors.Is(err, errProjectDemandRegistryChanged) {
		t.Fatalf("unknown registration ID was not rejected: %v", err)
	}
	assertDemandRegistryPorts(t, reg)
	rejectedErr := errors.New("attach rejected unused reservation")
	var rejected ProjectDemandReservation
	if err := reg.WithProjectDemandReservation(ctx, root, selector, "go", "", func(reservation ProjectDemandReservation, fresh bool) error {
		if !fresh {
			t.Fatal("expected a fresh reservation after stale request")
		}
		rejected = reservation
		return rejectedErr
	}); !errors.Is(err, rejectedErr) {
		t.Fatalf("original rejection was lost: %v", err)
	}
	if err := reg.StartProjectDemandReservation(ctx, rejected, func() error {
		t.Fatal("rejected handoff entered the starter")
		return nil
	}); !errors.Is(err, errProjectDemandRegistryChanged) {
		t.Fatalf("rejected handoff granted start: %v", err)
	}
	if err := reg.AbandonProjectDemandReservation(ctx, rejected); err != nil {
		t.Fatal(err)
	}
	assertDemandRegistryPorts(t, reg)
	var replacement ProjectDemandReservation
	if err := reg.WithProjectDemandReservation(ctx, root, selector, "go", "", func(reservation ProjectDemandReservation, fresh bool) error {
		if !fresh || reservation.SameAttempt(rejected) {
			t.Fatal("replacement reused the rejected reservation identity")
		}
		replacement = reservation
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := reg.AbandonProjectDemandReservation(ctx, rejected); !errors.Is(err, errProjectDemandRegistryChanged) {
		t.Fatalf("stale abandonment released a replacement: %v", err)
	}
	assertDemandRegistryPorts(t, reg, replacement.value.Port)
	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	if err := reg.StartProjectDemandReservation(canceledCtx, replacement, func() error {
		t.Fatal("canceled start entered the starter")
		return nil
	}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled start lost cancellation: %v", err)
	}
	if err := reg.AbandonProjectDemandReservation(ctx, replacement); err != nil {
		t.Fatalf("attached reservation with no starter entry was not abandonable: %v", err)
	}
	if err := reg.StartProjectDemandReservation(ctx, replacement, func() error {
		t.Fatal("abandoned reservation entered the starter")
		return nil
	}); !errors.Is(err, errProjectDemandRegistryChanged) {
		t.Fatalf("abandonment did not consume start authority: %v", err)
	}
	assertDemandRegistryPorts(t, reg)
}

func TestProjectDemandReservationUnconfirmedLeaseReleaseRetainsAttempt(t *testing.T) {
	h := newRegisterHarness(t)
	defer h.restore()
	reg := NewRegistry(h.regPath)
	root, selector := trustedDemandRegistryProject(t, t.TempDir(), "project")
	paths, err := reg.lspRegistrationLeasePaths([]LSPRegistrationKey{{WorkspaceKey: WorkspaceKey(root), Language: "go"}})
	if err != nil {
		t.Fatal(err)
	}
	lockPath := paths[0]
	unlockErr := errors.New("fixture could not confirm tuple unlock")
	previous := flockUnlockFn
	flockUnlockFn = func(lock *flock.Flock) error {
		err := previous(lock)
		if lock.Path() == lockPath {
			return errors.Join(err, unlockErr)
		}
		return err
	}
	t.Cleanup(func() {
		flockUnlockFn = previous
		unconfirmedLockReleasesMu.Lock()
		delete(unconfirmedLockReleases, lockPath)
		unconfirmedLockReleasesMu.Unlock()
	})
	rejectedErr := errors.New("attach rejected the unused reservation")
	var rejected ProjectDemandReservation
	err = reg.WithProjectDemandReservation(t.Context(), root, selector, "go", "", func(reservation ProjectDemandReservation, fresh bool) error {
		if !fresh {
			t.Fatal("expected fresh reservation")
		}
		rejected = reservation
		return rejectedErr
	})
	if !errors.Is(err, rejectedErr) || !errors.Is(err, unlockErr) || !IsAppliedLockReleaseUnconfirmed(err) {
		t.Fatalf("uncertain release lost outcome: %v", err)
	}
	if err := reg.AbandonProjectDemandReservation(t.Context(), rejected); !errors.Is(err, errProjectDemandRegistryChanged) {
		t.Fatalf("uncertain lease release granted abandonment: %v", err)
	}
	assertDemandRegistryPorts(t, reg, rejected.value.Port)
}

func TestProjectDemandReservationCanceledBeforeHandoffAllowsRetry(t *testing.T) {
	h := newRegisterHarness(t)
	defer h.restore()
	reg := NewRegistry(h.regPath)
	root, selector := trustedDemandRegistryProject(t, t.TempDir(), "project")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var canceled projectDemandReservation
	var readbackErr error
	previous := flockUnlockFn
	flockUnlockFn = func(lock *flock.Flock) error {
		if lock.Path() == reg.LockPath() && canceled.AttemptID == "" {
			file, _, err := reg.readProjectDemandRegistry()
			readbackErr = err
			if err == nil && len(file.Projects) == 1 {
				row := file.Projects[0]
				if row.Definition.Selector == selector && row.Attempt != nil && row.Attempt.Phase == projectDemandReserved {
					canceled = projectDemandReservation{row.Definition, *row.Attempt}
					cancel()
				}
			}
		}
		return previous(lock)
	}
	t.Cleanup(func() { flockUnlockFn = previous })
	err := reg.WithProjectDemandReservation(ctx, root, selector, "go", "", func(ProjectDemandReservation, bool) error {
		t.Fatal("canceled request reached attach")
		return nil
	})
	if err != context.Canceled || canceled.AttemptID == "" || readbackErr != nil {
		t.Fatalf("cancellation did not follow a verified save: err=%v readback=%v", err, readbackErr)
	}
	assertDemandRegistryPorts(t, reg)
	if err := reg.WithProjectDemandReservation(t.Context(), root, selector, "go", "", func(reservation ProjectDemandReservation, fresh bool) error {
		if !fresh || reservation.value.Port != canceled.Port || reservation.value.AttemptID == canceled.AttemptID {
			t.Fatal("clean retry did not create a new attempt on the released port")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestProjectDemandRegistryColdDefinitionRetainsIdentity(t *testing.T) {
	h := newRegisterHarness(t)
	defer h.restore()
	intentPath := writeDemandConfirmationIntentFixture(t)
	intentBefore, err := ReadStateFileInodeAnchoredWithAuditSink(intentPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	reg := NewRegistry(h.regPath)
	ctx := t.Context()
	base := t.TempDir()
	aRoot, aSelector := trustedDemandRegistryProject(t, base, "a")
	bRoot, bSelector := trustedDemandRegistryProject(t, base, "b")

	// Use the ordinary writer before demand enrollment, then pin its actual bytes.
	ordinaryRoot := projectBindingFixtureDir(t, filepath.Join(base, "ordinary"))
	ordinary := newEnsuredLSPRegistration(WorkspaceKey(ordinaryRoot), ordinaryRoot, "go", "mcp-language-server", 65000)
	writeOrdinaryDemandRegistryFixture(t, reg, ordinary)
	before, err := ReadStateFileInodeAnchoredWithAuditSink(h.regPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	reserved := reserveDemandRegistryFixture(t, ctx, reg, aRoot, aSelector)
	if _, visible, err := reg.projectDemandDefinition(aSelector, "go"); err != nil || visible {
		t.Fatalf("reservation was visible as a binding: visible=%t err=%v", visible, err)
	}
	assertDemandRegistryPorts(t, reg, reserved.Port)
	if _, err := reg.reserveProjectDemand(ctx, aRoot, aSelector, "go"); !errors.Is(err, errProjectDemandRegistryChanged) {
		t.Fatalf("same tuple accepted a second attempt: %v", err)
	}
	launch := demandRegistryFixtureLaunch(1)
	dispatched, err := reg.dispatchProjectDemand(ctx, reserved, launch)
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.settleProjectDemand(ctx, reserved, projectDemandSettlement{AttemptID: reserved.AttemptID, Kind: projectDemandAbandonReserved}); !errors.Is(err, errProjectDemandRegistryChanged) {
		t.Fatalf("stale pre-dispatch settlement accepted: %v", err)
	}
	wrong := projectDemandSettlement{AttemptID: dispatched.AttemptID, Launch: demandRegistryFixtureLaunch(2), Kind: projectDemandCreatorClosed}
	if err := reg.settleProjectDemand(ctx, dispatched, wrong); !errors.Is(err, errProjectDemandRegistryChanged) {
		t.Fatalf("different creator settled a reservation: %v", err)
	}
	readinessErr := errors.New("fixture readiness unproved")
	if _, err := reg.confirmProjectDemand(ctx, dispatched, func() error { return readinessErr }); !errors.Is(err, readinessErr) {
		t.Fatalf("confirmation accepted unproved readiness: %v", err)
	}
	assertDemandRegistryPorts(t, reg, reserved.Port)
	if _, visible, err := reg.projectDemandDefinition(aSelector, "go"); err != nil || visible {
		t.Fatalf("dispatched attempt visible before readiness: visible=%t err=%v", visible, err)
	}
	confirmed, err := reg.confirmProjectDemand(ctx, dispatched, func() error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	if definition, visible, err := reg.projectDemandDefinition(aSelector, "go"); err != nil || !visible || definition != confirmed.Definition {
		t.Fatalf("confirmed binding readback: visible=%t err=%v", visible, err)
	}
	closed := projectDemandSettlement{AttemptID: confirmed.AttemptID, Launch: confirmed.Launch, Kind: projectDemandCreatorClosed}
	if err := reg.settleProjectDemand(ctx, confirmed, closed); err != nil {
		t.Fatal(err)
	}
	assertDemandRegistryPorts(t, reg)
	b := reserveDemandRegistryFixture(t, ctx, reg, bRoot, bSelector)
	returned := reserveDemandRegistryFixture(t, ctx, reg, aRoot, aSelector)
	if b.Port != confirmed.Port || returned.Port == confirmed.Port || returned.Definition != confirmed.Definition || returned.AttemptID == confirmed.AttemptID {
		t.Fatalf("cold identity or port handoff changed: prior=%d sibling=%d returned=%d", confirmed.Port, b.Port, returned.Port)
	}
	if err := reg.settleProjectDemand(ctx, confirmed, closed); !errors.Is(err, errProjectDemandRegistryChanged) {
		t.Fatalf("old creator released a replacement attempt: %v", err)
	}
	assertDemandRegistryPorts(t, reg, b.Port, returned.Port)

	for _, reservation := range []projectDemandReservation{b, returned} {
		proof := projectDemandSettlement{AttemptID: reservation.AttemptID, Kind: projectDemandAbandonReserved}
		if err := reg.settleProjectDemand(ctx, reservation, proof); err != nil {
			t.Fatal(err)
		}
	}
	assertDemandRegistryPorts(t, reg)
	if definition, visible, err := reg.projectDemandDefinition(aSelector, "go"); err != nil || !visible || definition != confirmed.Definition {
		t.Fatalf("cold binding disappeared: visible=%t err=%v", visible, err)
	}
	if _, visible, err := reg.projectDemandDefinition(bSelector, "go"); err != nil || visible {
		t.Fatalf("abandoned binding became visible: visible=%t err=%v", visible, err)
	}
	after, err := ReadStateFileInodeAnchoredWithAuditSink(h.regPath, nil)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("demand lifecycle changed ordinary registry bytes: %v", err)
	}
	intentAfter, err := ReadStateFileInodeAnchoredWithAuditSink(intentPath, nil)
	if err != nil || !bytes.Equal(intentBefore, intentAfter) {
		t.Fatalf("demand lifecycle changed the Supervisor intent: %v", err)
	}
}

func TestProjectDemandRegistryRefusesLegacyPortCollisionAtConfirmation(t *testing.T) {
	h := newRegisterHarness(t)
	defer h.restore()
	reg := NewRegistry(h.regPath)
	ctx := t.Context()
	base := t.TempDir()
	root, selector := trustedDemandRegistryProject(t, base, "project")
	reserved := reserveDemandRegistryFixture(t, ctx, reg, root, selector)
	dispatched, err := reg.dispatchProjectDemand(ctx, reserved, demandRegistryFixtureLaunch(1))
	if err != nil {
		t.Fatal(err)
	}
	legacy := projectBindingFixtureDir(t, filepath.Join(base, "legacy"))
	ordinary := newEnsuredLSPRegistration(WorkspaceKey(legacy), legacy, "go", "mcp-language-server", dispatched.Port)
	// A legacy executable can write its own independent row on this port.
	writeOrdinaryDemandRegistryFixture(t, reg, ordinary)
	if _, err := reg.confirmProjectDemand(ctx, dispatched, func() error {
		t.Error("readiness proof requested after the port collision")
		return nil
	}); !errors.Is(err, errProjectDemandRegistryChanged) {
		t.Fatalf("confirmation ignored the legacy port collision: %v", err)
	}
	assertDemandRegistryPorts(t, reg, dispatched.Port)
	if err := RemoveDefaultTrustedRoot(root); err != nil {
		t.Fatal(err)
	}
	proof := projectDemandSettlement{AttemptID: dispatched.AttemptID, Launch: dispatched.Launch, Kind: projectDemandNeverCreated}
	if err := reg.settleProjectDemand(ctx, dispatched, proof); err != nil {
		t.Fatalf("proven settlement must work after trust revocation: %v", err)
	}
	assertDemandRegistryPorts(t, reg)
	if err := reg.Load(); err != nil {
		t.Fatal(err)
	}
	if current, found := reg.Get(ordinary.WorkspaceKey, ordinary.Language); !found || !registrationRegistryRowsMatch(current, ordinary) {
		t.Fatal("settlement changed the legacy writer's row")
	}
}

func TestProjectDemandRegistryRefusesLegacyAlias(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("covered by the Windows junction fixture")
	}
	testProjectDemandRegistryRefusesLegacyAlias(t, os.Symlink)
}

func testProjectDemandRegistryRefusesLegacyAlias(t *testing.T, linkProject func(target, alias string) error) {
	t.Helper()
	for _, stage := range []string{"reserve", "confirm"} {
		t.Run(stage, func(t *testing.T) {
			h := newRegisterHarness(t)
			defer h.restore()
			reg := NewRegistry(h.regPath)
			ctx := t.Context()
			base := t.TempDir()
			root, selector := trustedDemandRegistryProject(t, base, "project")
			alias := filepath.Join(base, "previous-registration-path")
			if err := linkProject(root, alias); err != nil {
				t.Fatalf("create project alias: %v", err)
			}
			t.Cleanup(func() {
				if err := os.Remove(alias); err != nil {
					t.Errorf("remove project alias: %v", err)
				}
			})
			rootInfo, err := os.Stat(root)
			if err != nil {
				t.Fatal(err)
			}
			if aliasInfo, err := os.Stat(alias); err != nil || !os.SameFile(aliasInfo, rootInfo) {
				t.Fatalf("fixture alias does not identify the intended physical directory: %v", err)
			}
			legacyPath, err := CanonicalWorkspacePathLegacyCompat(alias)
			if err != nil {
				t.Fatal(err)
			}
			const legacyPort = 65000
			ordinary := newEnsuredLSPRegistration(WorkspaceKey(legacyPath), legacyPath, "go", "mcp-language-server", legacyPort)
			key := WorkspaceKey(root)
			if ordinary.WorkspaceKey == key || ordinary.TaskName == LSPTaskNameForWorkspaceLanguage(key, "go") || ordinary.ProjectSelector != "" {
				t.Fatal("fixture must use a different ordinary key and task, with no selector")
			}

			var attempt func() error
			if stage == "reserve" {
				if err := WriteStateFileBytesAtomic(reg.projectDemandRegistryPath(), []byte("version: 1\nprojects: []\n")); err != nil {
					t.Fatal(err)
				}
				attempt = func() error {
					_, err := reg.reserveProjectDemand(ctx, root, selector, "go")
					return err
				}
			} else {
				reserved := reserveDemandRegistryFixture(t, ctx, reg, root, selector)
				if reserved.Port == legacyPort {
					t.Fatal("fixture must isolate the alias conflict from port conflicts")
				}
				dispatched, err := reg.dispatchProjectDemand(ctx, reserved, demandRegistryFixtureLaunch(1))
				if err != nil {
					t.Fatal(err)
				}
				attempt = func() error {
					_, err := reg.confirmProjectDemand(ctx, dispatched, func() error {
						t.Error("readiness proof requested after the ordinary alias conflict")
						return nil
					})
					return err
				}
			}
			writeOrdinaryDemandRegistryFixture(t, reg, ordinary)
			paths := []string{reg.path, reg.projectDemandRegistryPath()}
			before := make([][]byte, len(paths))
			for i, path := range paths {
				before[i], err = ReadStateFileInodeAnchoredWithAuditSink(path, nil)
				if err != nil {
					t.Fatal(err)
				}
			}
			if err := attempt(); err == nil {
				t.Errorf("%s accepted the ordinary legacy alias for the same physical project and language", stage)
			}
			for i, path := range paths {
				after, err := ReadStateFileInodeAnchoredWithAuditSink(path, nil)
				if err != nil || !bytes.Equal(before[i], after) {
					t.Errorf("%s changed persisted %s: %v", stage, filepath.Base(path), err)
				}
			}
		})
	}
}

func TestProjectDemandRegistryRequiresExplicitProjects(t *testing.T) {
	h := newRegisterHarness(t)
	defer h.restore()
	reg := NewRegistry(h.regPath)
	pool := config.PortPool{Start: 55000, End: 55000}
	for _, tc := range []struct {
		name     string
		contents string
		valid    bool
	}{
		{name: "missing", contents: "version: 1\n"},
		{name: "null", contents: "version: 1\nprojects: null\n"},
		{name: "empty-list", contents: "version: 1\nprojects: []\n", valid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := WriteStateFileBytesAtomic(reg.projectDemandRegistryPath(), []byte(tc.contents)); err != nil {
				t.Fatal(err)
			}
			check := func(name string, port int, err error) {
				t.Helper()
				if tc.valid {
					if port != pool.Start || err != nil {
						t.Errorf("%s with empty projects list = (%d, %v), want %d", name, port, err, pool.Start)
					}
				} else if port != 0 || !errors.Is(err, errProjectDemandRegistryInvalid) {
					t.Errorf("%s with incomplete projects list = (%d, %v), want invalid registry", name, port, err)
				}
			}
			port, err := AllocatePort(reg, pool)
			check("workspace allocation", port, err)
			port, err = reg.AllocateSerenaPort(pool)
			check("Serena allocation", port, err)
		})
	}
}

func trustedDemandRegistryProject(t *testing.T, base, name string) (string, string) {
	t.Helper()
	root := projectBindingFixtureDir(t, filepath.Join(base, name))
	if err := BlessDefaultTrustedRoot(root); err != nil {
		t.Fatal(err)
	}
	return root, projectBindingFixtureSelector(t, root)
}

func reserveDemandRegistryFixture(t *testing.T, ctx context.Context, reg *Registry, root, selector string) projectDemandReservation {
	t.Helper()
	reservation, err := reg.reserveProjectDemand(ctx, root, selector, "go")
	if err != nil {
		t.Fatal(err)
	}
	return reservation
}

func demandRegistryFixtureLaunch(generation uint64) projectDemandLaunch {
	return projectDemandLaunch{
		Owner:             SupervisorLockOwner{PID: 12345, StartedAt: "2026-01-01T00:00:00Z"},
		CreatorGeneration: generation,
	}
}

func assertDemandRegistryPorts(t *testing.T, reg *Registry, ports ...int) {
	t.Helper()
	got, err := reg.projectDemandPorts()
	if err != nil || len(got) != len(ports) {
		t.Fatalf("demand port readback = %v, want %v, err=%v", got, ports, err)
	}
	for _, port := range ports {
		if !got[port] {
			t.Fatalf("demand port %d missing in %v", port, got)
		}
	}
}

func writeOrdinaryDemandRegistryFixture(t *testing.T, reg *Registry, row WorkspaceEntry) {
	t.Helper()
	unlocked, err := reg.Lock()
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := unlocked(); err != nil {
			t.Error(err)
		}
	}()
	if err := reg.Load(); err != nil {
		t.Fatal(err)
	}
	if err := reg.PutLSP(row); err != nil {
		t.Fatal(err)
	}
	if err := reg.Save(); err != nil {
		t.Fatal(err)
	}
}
