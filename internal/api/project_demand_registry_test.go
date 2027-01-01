package api

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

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
	path, err := DefaultSupervisorIntentPathReadOnly()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("legacy Supervisor intent must remain absent: %v", err)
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
