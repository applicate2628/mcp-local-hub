//go:build windows

package api

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"

	"mcp-local-hub/internal/autostart"
	"mcp-local-hub/internal/binaryadmission"
	"mcp-local-hub/internal/scheduler"
)

type observedInstalledAutostartBackend struct {
	*fakeInstallAutostartBackend
	observe func()
}

func (b *observedInstalledAutostartBackend) Enable(opts autostart.Options) error {
	b.observe()
	return b.fakeInstallAutostartBackend.Enable(opts)
}

func (b *observedInstalledAutostartBackend) Status(opts autostart.Options) (autostart.State, error) {
	b.observe()
	return b.fakeInstallAutostartBackend.Status(opts)
}

func (b *observedInstalledAutostartBackend) StatusSnapshot(opts autostart.Options) (autostart.StatusSnapshot, error) {
	b.observe()
	return b.fakeInstallAutostartBackend.StatusSnapshot(opts)
}

func assertInstalledAutostartOriginalsHeld(t *testing.T, files map[string]string) {
	t.Helper()
	for path := range files {
		f, err := os.OpenFile(path, os.O_WRONLY, 0)
		if err == nil {
			_ = f.Close()
			t.Fatalf("installed original is writable during autostart consumption: %s", path)
		}
		if !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
			t.Fatalf("unexpected held-original refusal: %s: %v", path, err)
		}
	}
}

func TestAutostartInstalledEntryProductionComposition(t *testing.T) {
	for _, operation := range []string{"enable", "status", "snapshot", "explicit-target"} {
		t.Run(operation, func(t *testing.T) {
			binding, entry, files := weeklyInstalledFixture(t)
			invoking := os.Getenv("MCPHUB_LIVENESS_TEST_INVOKING_FIXTURE")
			if invoking == "" || strings.EqualFold(entry, invoking) {
				t.Fatal("a distinct qualified invoking Product is required")
			}
			selfMcphubImage.once.Do(func() { selfMcphubImage.path = invoking })
			if got, err := RuntimeMcphubExecutable(); err != nil || got != invoking {
				t.Fatalf("runtime resolver changed: %q: %v", got, err)
			}
			fake := &fakeInstallAutostartBackend{statusReturn: autostart.StateEnabledStopped}
			observations, factories := 0, 0
			selected := &observedInstalledAutostartBackend{fake, func() {
				assertInstalledAutostartOriginalsHeld(t, files)
				observations++
			}}
			want := entry
			err := WithInstalledAutostartBackend(t.Context(), binding, func() (autostart.Backend, error) {
				factories++
				return selected, nil
			}, func(backend autostart.Backend) error {
				opts := autostart.Options{StrictMode: true, OwnerMode: OwnerModeSupervise}
				switch operation {
				case "status":
					_, err := backend.Status(opts)
					return err
				case "snapshot":
					_, err := backend.StatusSnapshot(opts)
					return err
				case "explicit-target":
					// An outer upgrade transaction owns this explicit admitted
					// target; the adapter must not replace that transaction's input.
					want = filepath.Join(filepath.Dir(entry), "owned-upgrade-target.exe")
					opts.MCPHubPath = want
				}
				return backend.Enable(opts)
			})
			if err != nil || factories != 1 || observations != 1 {
				t.Fatalf("composition: err=%v factories=%d observations=%d", err, factories, observations)
			}
			options := append(append([]autostart.Options(nil), fake.enableOpts...), fake.statusOpts...)
			if len(options) != 1 || options[0].MCPHubPath != want || !options[0].StrictMode || options[0].OwnerMode != OwnerModeSupervise {
				t.Fatalf("canonical path or policy lost: %+v want=%q", options, want)
			}
			weeklyInstalledOriginalsReleased(t, files)
		})
	}
}

func TestAutostartInstalledEntryRefusesBeforeBackend(t *testing.T) {
	binding, _, files := weeklyInstalledFixture(t)
	wrong, err := binaryadmission.NewWindowsCanonicalEntryBuildBindingV1(binding.BuildID(), strings.Repeat("0", 64), binding.ReverseProjection())
	if err != nil {
		t.Fatal(err)
	}
	for _, candidate := range []binaryadmission.WindowsCanonicalEntryBuildBindingV1{{}, wrong} {
		factories, operations := 0, 0
		err := WithInstalledAutostartBackend(t.Context(), candidate, func() (autostart.Backend, error) {
			factories++
			return &fakeInstallAutostartBackend{}, nil
		}, func(autostart.Backend) error { operations++; return nil })
		if err == nil || factories != 0 || operations != 0 || errors.Is(err, ErrPersistentTaskAppliedEntrySettlementUnconfirmed) {
			t.Fatalf("invalid binding reached an effect: factories=%d operations=%d error=%v", factories, operations, err)
		}
		weeklyInstalledOriginalsReleased(t, files)
	}
}

func TestAutostartInstalledEntrySettlementTracksTaskProjection(t *testing.T) {
	for _, scenario := range []string{"applied", "read-only", "enable-failed", "applied-then-failed"} {
		t.Run(scenario, func(t *testing.T) {
			binding, _, files := weeklyInstalledFixture(t)
			cause := errors.New("private autostart operation failure")
			fake := &fakeInstallAutostartBackend{statusReturn: autostart.StateEnabledStopped}
			if scenario == "enable-failed" {
				fake.enableErr = cause
			}
			wantApplied := scenario == "applied" || scenario == "applied-then-failed"
			err := withInstalledEntryForPersistentTask(t.Context(), binding, func(owner *binaryadmission.WindowsCanonicalEntryDispatchSetV2) (bool, error) {
				backend, err := newInstalledAutostartBackend(fake, owner)
				if err != nil {
					return false, err
				}
				if scenario == "read-only" {
					_, err = backend.Status(autostart.Options{})
				} else {
					err = backend.Enable(autostart.Options{})
				}
				if scenario == "applied-then-failed" {
					err = errors.Join(err, cause)
				}
				// Controlled early Close makes final verification fail. It
				// does not claim a spontaneous native Close syscall failure.
				return backend.applied, errors.Join(err, owner.Close())
			})
			if err == nil || errors.Is(err, ErrPersistentTaskAppliedEntrySettlementUnconfirmed) != wantApplied || errors.Is(err, ErrLockReleaseUnconfirmed) {
				t.Fatalf("settlement falsely promoted or lost a Task projection: %v", err)
			}
			if strings.Contains(scenario, "failed") && !errors.Is(err, cause) {
				t.Fatalf("operation cause lost behind settlement: %v", err)
			}
			if fake.disableCalls != 0 {
				t.Fatal("settlement attempted rollback")
			}
			weeklyInstalledOriginalsReleased(t, files)
		})
	}
}

func TestAutostartInstalledEntryAPIKeepsImmutableInput(t *testing.T) {
	fake := &fakeInstallAutostartBackend{}
	installFakeAutostartBackend(t, fake)
	binding, entry, files := weeklyInstalledFixture(t)
	input := InstalledWindowsEntryInput{Binding: binding}
	a := NewAPIWithSerenaPreparation(nil, input)
	input.Binding = binaryadmission.WindowsCanonicalEntryBuildBindingV1{}
	input.BindingError = errors.New("later caller input")
	observations := 0
	selected := &observedInstalledAutostartBackend{fake, func() {
		assertInstalledAutostartOriginalsHeld(t, files)
		observations++
	}}
	installAutostartBackendFactoryFn = func() (autostart.Backend, error) { return selected, nil }
	var warnings bytes.Buffer
	a.ensureGlobalInstallAutostartOwner(t.Context(), &warnings, true, OwnerModeSupervise)
	if warnings.Len() != 0 || observations != 1 || fake.enableCalls != 1 || fake.enableOpts[0].MCPHubPath != entry || len(fake.statusOpts) != 0 {
		t.Fatalf("late install lost captured input: warnings=%q observations=%d enable=%v status=%v", warnings.String(), observations, fake.enableOpts, fake.statusOpts)
	}
	weeklyInstalledOriginalsReleased(t, files)
}

func TestAutostartInstalledEntryOffNeedsNoBinding(t *testing.T) {
	fake := &fakeInstallAutostartBackend{statusReturn: autostart.StateEnabledStopped}
	installFakeAutostartBackend(t, fake)
	before := []byte("gui.autorun_enabled: \"false\"\nother.preference: retained\n")
	if err := os.MkdirAll(filepath.Dir(SettingsPath()), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(SettingsPath(), before, 0600); err != nil {
		t.Fatal(err)
	}
	cause := errors.New("binding unavailable during explicit OFF")
	a := NewAPIWithSerenaPreparation(nil, InstalledWindowsEntryInput{BindingError: cause})
	var warnings bytes.Buffer
	a.ensureGlobalInstallAutostartOwner(t.Context(), &warnings, false, OwnerModeGUI)
	if warnings.Len() != 0 || fake.disableCalls != 1 || fake.enableCalls != 0 || len(fake.statusOpts) != 1 || fake.statusReturn != autostart.StateAbsent {
		t.Fatalf("OFF acquired launch authority or lost absence verification: warning=%q fake=%+v", warnings.String(), fake)
	}
	after, err := os.ReadFile(SettingsPath())
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("OFF preference changed: %v", err)
	}
}

func TestAutostartInstalledEntryLateRefusalKeepsCommittedInstall(t *testing.T) {
	daemonIntentTestHelper(t)
	preparePreflightBinaryChecks(t)
	fakeScheduler := newInstallFakeScheduler()
	installFakeScheduler(t, fakeScheduler)
	previousWeeklyFactory := testSchedulerFactory
	testSchedulerFactory = func() (testScheduler, error) { return fakeScheduler, nil }
	t.Cleanup(func() { testSchedulerFactory = previousWeeklyFactory })
	legacy, legacyErr := newScheduler()
	weekly, weeklyErr := schedulerNewForRegister()
	if legacyErr != nil || weeklyErr != nil || legacy != fakeScheduler || weekly != fakeScheduler {
		t.Fatal("late install escaped the selected fake Scheduler")
	}
	fake := &fakeInstallAutostartBackend{}
	installFakeAutostartBackend(t, fake)
	t.Cleanup(setSupervisorReconcileApplyHookForTest(func(context.Context, bool) (ReconcileResponse, error) { return ReconcileResponse{}, nil }))
	cause := errors.New("private immutable autostart binding refusal")
	a := NewAPIWithSerenaPreparation(nil, InstalledWindowsEntryInput{BindingError: cause})
	manifest := globalTwoDaemonManifest()
	plan, err := BuildPlan(manifest, "")
	if err != nil {
		t.Fatal(err)
	}
	var warnings bytes.Buffer
	if err := a.installPlanCore(t.Context(), manifest, bindTestPlanManifestHash(plan), "", false, &warnings); err != nil {
		t.Fatalf("best-effort autostart recast the committed installation: %v", err)
	}
	if fake.enableCalls != 0 || fake.disableCalls != 0 || !strings.Contains(warnings.String(), cause.Error()) {
		t.Fatalf("late refusal reached Task projection or was lost: warning=%q fake=%+v", warnings.String(), fake)
	}
}

func TestAutostartInstalledEntryProspectiveObservationsOwnSeparateScopes(t *testing.T) {
	fake := &fakeInstallAutostartBackend{statusReturn: autostart.StateEnabledStopped}
	installFakeAutostartBackend(t, fake)
	binding, entry, files := weeklyInstalledFixture(t)
	selected := &observedInstalledAutostartBackend{fake, func() { assertInstalledAutostartOriginalsHeld(t, files) }}
	installAutostartBackendFactoryFn = func() (autostart.Backend, error) { return selected, nil }
	sch := newInstallFakeScheduler()
	t.Cleanup(SetTestSchedulerFactoryFn(func() (scheduler.Scheduler, error) { return sch, nil }))
	if got, err := newScheduler(); err != nil || got != sch {
		t.Fatal("prospective observation escaped the selected fake Scheduler")
	}
	a := NewAPIWithSerenaAndProjectServicePreparation(nil, nil, InstalledWindowsEntryInput{Binding: binding})
	intent := &SupervisorIntentFile{Version: 1, OwnerMode: OwnerModeGUI}
	for observation := 0; observation < 2; observation++ {
		if err := a.checkProjectBackendLateEffects(t.Context(), globalTwoDaemonManifest(), "alpha", intent); err != nil {
			t.Fatal(err)
		}
		// Each call has completed Verify/Close. This test makes no claim
		// that ownership continues between pre- and post-observations.
		weeklyInstalledOriginalsReleased(t, files)
	}
	if len(fake.statusOpts) != 2 || fake.statusOpts[0].MCPHubPath != entry || fake.statusOpts[1].MCPHubPath != entry || fake.enableCalls != 0 || fake.disableCalls != 0 {
		t.Fatalf("prospective reads changed autostart: %+v", fake)
	}
}
