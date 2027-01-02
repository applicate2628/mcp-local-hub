package install

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"mcp-local-hub/internal/api"
)

type providerUpdateFixture struct {
	t              *testing.T
	disk           string
	pack           ProviderUpdatePackage
	cohort         ProviderUpdateCohort
	serving        map[int]string
	effects        []string
	verifiedProbes []string
	afterInstall   func() error
	afterReport    func(ProviderUpdateInstance) error
	afterReplace   func(ProviderUpdateInstance) error
}

func newProviderUpdateFixture(t *testing.T, provider string) *providerUpdateFixture {
	t.Helper()
	disk := filepath.Join(t.TempDir(), provider+".package")
	source := provider + "-qualified-source"
	f := &providerUpdateFixture{
		t: t, disk: disk,
		pack: ProviderUpdatePackage{
			Installation: disk,
			Current:      ProviderUpdateRelease{Source: source, Version: "1.0.0"},
			Target:       ProviderUpdateRelease{Source: source, Version: "2.0.0"},
			Qualified:    true, Exclusive: true, Settled: true,
		},
		cohort:  ProviderUpdateCohort{Complete: true, Settled: true},
		serving: make(map[int]string),
	}
	f.writeDisk(f.pack.Current.Version)
	return f
}

func (f *providerUpdateFixture) writeDisk(version string) {
	f.t.Helper()
	if err := os.WriteFile(f.disk, []byte(version), 0600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *providerUpdateFixture) diskVersion() string {
	f.t.Helper()
	body, err := os.ReadFile(f.disk)
	if err != nil {
		f.t.Fatal(err)
	}
	return string(body)
}

func (f *providerUpdateFixture) addInstance(task string, pid int, serving string, active, stopped bool) {
	instance := ProviderUpdateInstance{
		Installation: f.pack.Installation, Source: f.pack.Target.Source, TaskName: task,
		Supervisor:     api.SupervisorLockOwner{PID: 100, StartedAt: "2026-01-01T00:00:00Z"},
		DescriptorHash: api.ManifestHashContent([]byte(task)), Active: active, Stopped: stopped,
	}
	if active {
		instance.PID, instance.StartedAt, instance.Generation = pid, "2026-01-01T00:00:01Z", 10
	}
	f.cohort.Instances = append(f.cohort.Instances, instance)
	if serving != "" {
		f.serving[pid] = serving
	}
}

func (f *providerUpdateFixture) owner() ProviderUpdateOwner {
	return ProviderUpdateOwner{
		RequiredComponents: []string{},
		ObservePackage: func(context.Context) (ProviderUpdatePackage, error) {
			pack := f.pack
			pack.Current.Version = f.diskVersion()
			return pack, nil
		},
		ObserveCohort: func(_ context.Context, installation string) (ProviderUpdateCohort, error) {
			if installation != f.pack.Installation {
				f.t.Fatalf("observed unrelated installation %q", installation)
			}
			cohort := f.cohort
			cohort.Instances = slices.Clone(cohort.Instances)
			return cohort, nil
		},
		ReportedVersion: func(_ context.Context, instance ProviderUpdateInstance) (string, error) {
			if !slices.Contains(f.cohort.Instances, instance) || !instance.Active || instance.Stopped || instance.Installation != f.pack.Installation || instance.Source != f.pack.Target.Source {
				f.t.Fatalf("probed an unrelated, inactive or stale process: %+v", instance)
			}
			if f.afterReport != nil {
				if err := f.afterReport(instance); err != nil {
					return "", err
				}
			}
			version := f.serving[instance.PID]
			if version == f.pack.Target.Version {
				f.verifiedProbes = append(f.verifiedProbes, instance.TaskName)
			}
			return version, nil
		},
		Install: func(_ context.Context, pack ProviderUpdatePackage, _ ProviderUpdateCohort) error {
			f.effects = append(f.effects, "install")
			if pack.Installation != f.pack.Installation || pack.Target != f.pack.Target || f.diskVersion() == pack.Target.Version {
				f.t.Fatalf("install was repeated or applied to an unrelated target: %+v", pack)
			}
			f.writeDisk(pack.Target.Version)
			if f.afterInstall != nil {
				return f.afterInstall()
			}
			return nil
		},
		Replace: func(_ context.Context, before ProviderUpdateInstance, target ProviderUpdateRelease) (ProviderUpdateInstance, error) {
			f.effects = append(f.effects, "replace:"+before.TaskName)
			index := slices.Index(f.cohort.Instances, before)
			if index < 0 || !before.Active || before.Stopped || before.Installation != f.pack.Installation || before.Source != f.pack.Target.Source || target != f.pack.Target || f.diskVersion() != target.Version {
				f.t.Fatalf("replace target or predecessor changed: %+v", before)
			}
			after := before
			after.PID += 1000
			after.StartedAt = "2026-01-01T00:00:02Z"
			after.Generation++
			f.cohort.Instances[index] = after
			f.serving[after.PID] = target.Version
			if f.afterReplace != nil {
				if err := f.afterReplace(before); err != nil {
					return ProviderUpdateInstance{}, err
				}
			}
			return after, nil
		},
	}
}

func (f *providerUpdateFixture) update(apply bool) (ProviderUpdateResult, error) {
	f.t.Helper()
	return f.updateAs(apply, f.owner())
}

func (f *providerUpdateFixture) updateAs(apply bool, owner ProviderUpdateOwner) (ProviderUpdateResult, error) {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(f.t.Context(), 5*time.Second)
	defer cancel()
	return UpdateProvider(ctx, ProviderUpdateOptions{Apply: apply}, owner)
}

func (f *providerUpdateFixture) requireEffects(want ...string) {
	f.t.Helper()
	if !slices.Equal(f.effects, want) {
		f.t.Fatalf("effects = %v, want %v", f.effects, want)
	}
}

func TestProviderUpdateAppliesOneDiskReleaseAndCanPreviewNoOp(t *testing.T) {
	for _, provider := range []string{"fixture-a", "fixture-b"} {
		t.Run(provider, func(t *testing.T) {
			f := newProviderUpdateFixture(t, provider)
			f.addInstance("cold-owned", 0, "", false, false)
			f.addInstance("stopped-owned", 0, "", false, true)
			f.addInstance("foreign-running", 201, "1.0.0", true, false)
			f.cohort.Instances[2].Installation += "-other"
			before := slices.Clone(f.cohort.Instances)

			preview, err := f.update(false)
			if err != nil || preview.Target != f.pack.Target || !preview.InstallRequired || preview.InstallAttempted || len(preview.Planned) != 0 {
				t.Fatalf("preview for old disk release = %+v, %v", preview, err)
			}
			f.requireEffects()
			if f.diskVersion() != "1.0.0" {
				t.Fatal("preview changed the installed release")
			}
			updated, err := f.update(true)
			if err != nil || !updated.InstallRequired || !updated.InstallAttempted || !updated.PackageVerified || f.diskVersion() != "2.0.0" {
				t.Fatalf("apply result = %+v, %v, installed %q", updated, err, f.diskVersion())
			}
			f.requireEffects("install")
			if !slices.Equal(f.cohort.Instances, before) {
				t.Fatal("disk update changed a stopped, cold or unrelated instance")
			}
			for _, apply := range []bool{false, true} {
				noop, err := f.update(apply)
				if err != nil || noop.Target != f.pack.Target || noop.InstallRequired || noop.InstallAttempted || !noop.PackageVerified || len(noop.Planned) != 0 {
					t.Fatalf("current release apply=%t produced %+v, %v", apply, noop, err)
				}
			}
			f.requireEffects("install")
		})
	}
}

func TestProviderUpdateRefreshesOnlyStaleRunningInstancesOnFreshDisk(t *testing.T) {
	f := newProviderUpdateFixture(t, "fixture-provider")
	f.writeDisk(f.pack.Target.Version)
	f.addInstance("a-running-old", 201, "1.0.0", true, false)
	f.addInstance("b-running-old", 202, "1.0.0", true, false)
	f.addInstance("running-current", 203, "2.0.0", true, false)
	f.addInstance("cold-owned", 0, "", false, false)
	f.addInstance("stopped-owned", 0, "", false, true)
	f.addInstance("foreign-running", 204, "1.0.0", true, false)
	f.cohort.Instances[5].Installation += "-other"
	before := slices.Clone(f.cohort.Instances)
	f.afterReplace = func(instance ProviderUpdateInstance) error {
		if instance.TaskName == "b-running-old" && !slices.Contains(f.verifiedProbes, "a-running-old") {
			t.Fatal("second process was replaced before the first successor's version was verified")
		}
		return nil
	}

	preview, err := f.update(false)
	if err != nil || preview.InstallRequired || preview.InstallAttempted || !slices.Equal(preview.Planned, before[:2]) {
		t.Fatalf("refresh preview = %+v, %v", preview, err)
	}
	f.requireEffects()
	updated, err := f.update(true)
	if err != nil || updated.InstallRequired || updated.InstallAttempted || !updated.PackageVerified ||
		!slices.Equal(updated.Verified, f.cohort.Instances[:2]) || f.diskVersion() != f.pack.Target.Version {
		t.Fatalf("refresh result = %+v, %v", updated, err)
	}
	f.requireEffects("replace:a-running-old", "replace:b-running-old")
	if !slices.Equal(f.cohort.Instances[2:], before[2:]) {
		t.Fatal("update touched an already current, stopped, cold or unrelated instance")
	}
}

func TestProviderUpdateRefusesInPlaceWriteWhileConsumerStillRuns(t *testing.T) {
	f := newProviderUpdateFixture(t, "fixture-provider")
	f.addInstance("operator-stopped-process-still-live", 201, "1.0.0", true, true)
	if result, err := f.update(true); err == nil || result.InstallAttempted || f.diskVersion() != "1.0.0" {
		t.Fatalf("in-place update without quiescence = %+v, %v", result, err)
	}
	f.requireEffects()
}

func TestProjectBoundProviderUpdateUsesFullCensusAndReplacesOnlySelectedProject(t *testing.T) {
	f := newProviderUpdateFixture(t, "fixture-provider")
	projectA, projectB := t.TempDir(), t.TempDir()
	f.addInstance("project-b", 201, "1.0.0", true, false)
	f.cohort.Instances[0].ProjectRoot = projectB
	foreign := f.cohort.Instances[0]
	f.afterReport = func(instance ProviderUpdateInstance) error {
		if instance.ProjectRoot != projectA {
			t.Fatalf("project A's update probed an unrelated consumer: %+v", instance)
		}
		return nil
	}
	owner := f.owner()
	owner.componentProjectRoot = projectA
	blocked, err := f.updateAs(true, owner)
	if !errors.Is(err, ErrProviderUpdateUnsafe) || blocked.InstallAttempted || len(blocked.Planned) != 0 {
		t.Fatalf("project B's active consumer did not block the in-place write: %+v, %v", blocked, err)
	}
	f.requireEffects()

	f.writeDisk(f.pack.Target.Version)
	f.addInstance("project-a", 202, "1.0.0", true, false)
	f.cohort.Instances[1].ProjectRoot = projectA
	preview, err := f.updateAs(false, owner)
	if err != nil || !slices.Equal(preview.Planned, f.cohort.Instances[1:]) || len(preview.Skipped) != 0 {
		t.Fatalf("project A preview = %+v, %v", preview, err)
	}
	updated, err := f.updateAs(true, owner)
	if err != nil || !slices.Equal(updated.Verified, f.cohort.Instances[1:]) || f.cohort.Instances[0] != foreign {
		t.Fatalf("project A update = %+v, %v; foreign consumer = %+v", updated, err, f.cohort.Instances[0])
	}
	f.requireEffects("replace:project-a")
}

func TestProjectBoundProviderUpdateRejectsUnknownActiveProject(t *testing.T) {
	f := newProviderUpdateFixture(t, "fixture-provider")
	f.writeDisk(f.pack.Target.Version)
	f.addInstance("unknown-project", 201, "1.0.0", true, false)
	owner := f.owner()
	owner.componentProjectRoot = t.TempDir()
	for _, root := range []string{"", "relative-project", owner.componentProjectRoot + string(filepath.Separator)} {
		f.cohort.Instances[0].ProjectRoot = root
		for _, apply := range []bool{false, true} {
			result, err := f.updateAs(apply, owner)
			if !errors.Is(err, ErrProviderUpdateEvidence) || result.InstallAttempted || len(result.Planned) != 0 {
				t.Fatalf("unknown project %q apply=%t: %+v, %v", root, apply, result, err)
			}
		}
	}
	f.requireEffects()
}

func TestProjectBoundProviderUpdateRejectsProjectDrift(t *testing.T) {
	for _, stage := range []string{"original recheck", "reported successor", "successor readback"} {
		t.Run(stage, func(t *testing.T) {
			f := newProviderUpdateFixture(t, "fixture-provider")
			f.writeDisk(f.pack.Target.Version)
			f.addInstance("project-a", 201, "1.0.0", true, false)
			owner := f.owner()
			projectA, projectB := t.TempDir(), t.TempDir()
			owner.componentProjectRoot = projectA
			f.cohort.Instances[0].ProjectRoot = projectA
			original := f.cohort.Instances[0]
			want := ErrProviderUpdateStale
			if stage == "reported successor" {
				replace := owner.Replace
				owner.Replace = func(ctx context.Context, before ProviderUpdateInstance, target ProviderUpdateRelease) (ProviderUpdateInstance, error) {
					successor, err := replace(ctx, before, target)
					successor.ProjectRoot = projectB
					f.cohort.Instances[0] = successor
					return successor, err
				}
				want = ErrProviderUpdateEvidence
			} else {
				f.afterReport = func(instance ProviderUpdateInstance) error {
					if stage == "original recheck" || instance.Generation > original.Generation {
						f.cohort.Instances[0].ProjectRoot = projectB
					}
					return nil
				}
			}
			result, err := f.updateAs(true, owner)
			if !errors.Is(err, want) || len(result.Verified) != 0 {
				t.Fatalf("project drift at %s: %+v, %v", stage, result, err)
			}
			if stage == "original recheck" {
				f.requireEffects()
			} else {
				f.requireEffects("replace:project-a")
				if result.UnverifiedReplacement == nil || *result.UnverifiedReplacement != original {
					t.Fatalf("lost the unsettled predecessor after %s: %+v", stage, result)
				}
			}
			if stage == "reported successor" && len(f.verifiedProbes) != 0 {
				t.Fatalf("reported version was read from an unrelated successor: %v", f.verifiedProbes)
			}
		})
	}
}

func TestProviderUpdateStopsOnUnverifiedSuccessor(t *testing.T) {
	for _, test := range []struct {
		name      string
		reportErr error
	}{
		{name: "version read failed", reportErr: errors.New("successor initialize version unavailable")},
		{name: "version absent"},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newProviderUpdateFixture(t, "fixture-provider")
			f.writeDisk(f.pack.Target.Version)
			f.addInstance("a-running-old", 201, "1.0.0", true, false)
			f.addInstance("b-running-old", 202, "1.0.0", true, false)
			predecessor := f.cohort.Instances[0]
			f.afterReport = func(instance ProviderUpdateInstance) error {
				if instance.TaskName == predecessor.TaskName && instance.Generation > predecessor.Generation {
					delete(f.serving, instance.PID)
					return test.reportErr
				}
				return nil
			}
			got, err := f.update(true)
			if err == nil || (test.reportErr != nil && !errors.Is(err, test.reportErr)) || len(got.Verified) != 0 || got.UnverifiedReplacement == nil {
				t.Fatalf("unverified successor result = %+v, %v", got, err)
			}
			f.requireEffects("replace:a-running-old")
		})
	}
}

func TestProviderUpdateRefusesDriftBeforeReplacement(t *testing.T) {
	for _, drift := range []string{"package source", "running generation"} {
		t.Run(drift, func(t *testing.T) {
			f := newProviderUpdateFixture(t, "fixture-provider")
			f.writeDisk(f.pack.Target.Version)
			f.addInstance("a-running-old", 201, "1.0.0", true, false)
			f.afterReport = func(ProviderUpdateInstance) error {
				f.afterReport = nil
				if drift == "package source" {
					f.pack.Target.Source += "-changed"
				} else {
					f.cohort.Instances[0].Generation++
				}
				return nil
			}
			got, err := f.update(true)
			if err == nil || got.InstallAttempted || len(got.Verified) != 0 {
				t.Fatalf("update after %s drift = %+v, %v", drift, got, err)
			}
			f.requireEffects()
		})
	}
}

func TestProviderUpdateReconcilesUnknownInstallWithoutRepeatingIt(t *testing.T) {
	f := newProviderUpdateFixture(t, "fixture-provider")
	lost := errors.New("package installation acknowledgement lost")
	f.afterInstall = func() error {
		f.pack.Settled = false
		return lost
	}
	unknown, err := f.update(true)
	if !errors.Is(err, lost) || !unknown.InstallAttempted || unknown.PackageVerified || f.diskVersion() != "2.0.0" {
		t.Fatalf("ambiguous install result = %+v, %v", unknown, err)
	}
	f.requireEffects("install")
	if pending, err := f.update(true); err == nil || pending.InstallAttempted || pending.PackageVerified {
		t.Fatalf("proceeded without a settled package observation: %+v, %v", pending, err)
	}
	f.requireEffects("install")
	f.pack.Settled = true
	resumed, err := f.update(true)
	if err != nil || resumed.InstallRequired || resumed.InstallAttempted || !resumed.PackageVerified {
		t.Fatalf("install resume result = %+v, %v", resumed, err)
	}
	f.requireEffects("install")
}

func TestProviderUpdateResumesFromSettledProcessesAfterLostReplacement(t *testing.T) {
	f := newProviderUpdateFixture(t, "fixture-provider")
	f.writeDisk(f.pack.Target.Version)
	f.addInstance("a-running-old", 201, "1.0.0", true, false)
	f.addInstance("b-running-old", 202, "1.0.0", true, false)
	f.addInstance("c-running-old", 203, "1.0.0", true, false)
	before := slices.Clone(f.cohort.Instances)
	lost := errors.New("replacement acknowledgement lost")
	f.afterReplace = func(instance ProviderUpdateInstance) error {
		if instance.TaskName == "b-running-old" {
			f.cohort.Settled = false
			return lost
		}
		return nil
	}
	partial, err := f.update(true)
	if !errors.Is(err, lost) || !slices.Equal(partial.Verified, f.cohort.Instances[:1]) ||
		partial.UnverifiedReplacement == nil || *partial.UnverifiedReplacement != before[1] {
		t.Fatalf("partial replacement result = %+v, %v", partial, err)
	}
	f.requireEffects("replace:a-running-old", "replace:b-running-old")
	if _, err := f.update(true); err == nil {
		t.Fatal("continued the update without a settled process observation")
	}
	f.requireEffects("replace:a-running-old", "replace:b-running-old")
	settledPrefix := slices.Clone(f.cohort.Instances[:2])
	f.cohort.Settled = true
	f.afterReplace = nil
	resumed, err := f.update(true)
	if err != nil || resumed.InstallAttempted || !slices.Equal(resumed.Verified, f.cohort.Instances[2:]) ||
		!slices.Equal(f.cohort.Instances[:2], settledPrefix) || f.cohort.Instances[2].Generation <= before[2].Generation {
		t.Fatalf("replacement resume result = %+v, %v", resumed, err)
	}
	f.requireEffects("replace:a-running-old", "replace:b-running-old", "replace:c-running-old")
}

func TestProviderUpdatePreparesMissingComponentOnlyOnApplyAndVerifiesBeforeReplacement(t *testing.T) {
	f := newProviderUpdateFixture(t, "fixture-provider")
	f.writeDisk(f.pack.Target.Version)
	f.addInstance("a-running-old", 201, "1.0.0", true, false)
	const component = "provider-hook"
	var steps []string
	prepared := false
	owner := f.owner()
	owner.RequiredComponents = []string{component}
	checkPin := func(installation string, release ProviderUpdateRelease, name string) {
		t.Helper()
		if installation != f.pack.Installation || release != f.pack.Target || name != component || f.diskVersion() != release.Version {
			t.Fatalf("component action received a different installation, release or requirement: %q, %+v, %q", installation, release, name)
		}
	}
	owner.VerifyComponent = func(_ context.Context, installation string, release ProviderUpdateRelease, name string) (ProviderUpdateComponentState, error) {
		checkPin(installation, release, name)
		if !prepared {
			steps = append(steps, "missing")
			return ProviderUpdateComponentMissing, nil
		}
		steps = append(steps, "verified")
		return ProviderUpdateComponentVerified, nil
	}
	owner.PrepareComponent = func(_ context.Context, installation string, release ProviderUpdateRelease, name string) error {
		checkPin(installation, release, name)
		steps = append(steps, "prepare")
		prepared = true
		return nil
	}
	prepareAndVerify := []string{"missing", "prepare", "verified"}
	f.afterReplace = func(ProviderUpdateInstance) error {
		if !slices.Equal(steps, prepareAndVerify) {
			t.Fatalf("replacement preceded component verification: %v", steps)
		}
		return nil
	}

	preview, err := f.updateAs(false, owner)
	if err != nil || preview.ComponentsVerified || len(steps) != 0 || !slices.Equal(preview.Components, []ProviderUpdateComponentResult{{Name: component, State: ProviderUpdateComponentUnverified}}) {
		t.Fatalf("component preview = %+v, %v, actions %v", preview, err, steps)
	}
	f.requireEffects()
	got, err := f.updateAs(true, owner)
	want := []ProviderUpdateComponentResult{{Name: component, State: ProviderUpdateComponentVerified, PrepareAttempted: true}}
	if err != nil || !got.PackageVerified || !got.ComponentsVerified || !slices.Equal(got.Components, want) || !slices.Equal(steps, prepareAndVerify) || len(got.Verified) != 1 {
		t.Fatalf("component update = %+v, %v, actions %v", got, err, steps)
	}
	f.requireEffects("replace:a-running-old")
}

func TestProviderUpdateBlocksUnverifiedComponentWithoutReplay(t *testing.T) {
	const component = "provider-hook"
	probeFailure := errors.New("component probe status unknown")
	prepareFailure := errors.New("component preparation acknowledgement lost")
	for _, test := range []struct {
		name        string
		state       ProviderUpdateComponentState
		probeErr    error
		prepareErr  error
		noPreparer  bool
		wantProbe   int
		wantPrepare int
	}{
		{name: "unknown", state: ProviderUpdateComponentUnverified, wantProbe: 1},
		{name: "missing reported alongside error", state: ProviderUpdateComponentMissing, probeErr: probeFailure, wantProbe: 1},
		{name: "missing without preparer", state: ProviderUpdateComponentMissing, noPreparer: true, wantProbe: 1},
		{name: "uncertain preparation", state: ProviderUpdateComponentMissing, prepareErr: prepareFailure, wantProbe: 1, wantPrepare: 1},
		{name: "still missing after preparation", state: ProviderUpdateComponentMissing, wantProbe: 2, wantPrepare: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newProviderUpdateFixture(t, "fixture-provider")
			f.writeDisk(f.pack.Target.Version)
			f.addInstance("a-running-old", 201, "1.0.0", true, false)
			owner := f.owner()
			owner.RequiredComponents = []string{component}
			probes, preparations := 0, 0
			owner.VerifyComponent = func(context.Context, string, ProviderUpdateRelease, string) (ProviderUpdateComponentState, error) {
				probes++
				return test.state, test.probeErr
			}
			if !test.noPreparer {
				owner.PrepareComponent = func(context.Context, string, ProviderUpdateRelease, string) error {
					preparations++
					return test.prepareErr
				}
			}
			got, err := f.updateAs(true, owner)
			if err == nil || !got.PackageVerified || got.ComponentsVerified || len(got.Verified) != 0 || len(got.Components) != 1 ||
				got.Components[0].Name != component || got.Components[0].State == ProviderUpdateComponentVerified ||
				got.Components[0].PrepareAttempted != (test.wantPrepare > 0) || probes != test.wantProbe || preparations != test.wantPrepare {
				t.Fatalf("component settlement = %+v, %v, probes=%d preparations=%d", got, err, probes, preparations)
			}
			for _, cause := range []error{test.probeErr, test.prepareErr} {
				if cause != nil && !errors.Is(err, cause) {
					t.Fatalf("component settlement lost its original failure: %v", err)
				}
			}
			f.requireEffects()
		})
	}
}

func TestProviderUpdateRequiresVerifierOnlyWhenProviderDeclaresComponents(t *testing.T) {
	t.Run("missing verifier prevents package mutation", func(t *testing.T) {
		f := newProviderUpdateFixture(t, "fixture-provider")
		owner := f.owner()
		owner.RequiredComponents = []string{"provider-hook"}
		got, err := f.updateAs(true, owner)
		if err == nil || got.InstallAttempted || got.ComponentsVerified || f.diskVersion() != f.pack.Current.Version {
			t.Fatalf("update with missing verifier = %+v, %v", got, err)
		}
		f.requireEffects()
	})
	t.Run("provider without components needs no callbacks", func(t *testing.T) {
		f := newProviderUpdateFixture(t, "fixture-provider")
		owner := f.owner()
		owner.VerifyComponent = func(context.Context, string, ProviderUpdateRelease, string) (ProviderUpdateComponentState, error) {
			t.Fatal("no declared component to verify")
			return ProviderUpdateComponentUnverified, nil
		}
		owner.PrepareComponent = func(context.Context, string, ProviderUpdateRelease, string) error {
			t.Fatal("no declared component to prepare")
			return nil
		}
		got, err := f.updateAs(true, owner)
		if err != nil || !got.ComponentsVerified || len(got.Components) != 0 || !got.PackageVerified || f.diskVersion() != f.pack.Target.Version {
			t.Fatalf("ordinary provider update = %+v, %v", got, err)
		}
		f.requireEffects("install")
	})
}

func TestProviderUpdateComponentSettlementForExistingInstallation(t *testing.T) {
	f := newProviderUpdateFixture(t, "fixture-provider")
	f.writeDisk(f.pack.Target.Version)
	pin := f.pack
	pin.Current = pin.Target
	owner := f.owner()
	owner.RequiredComponents = []string{"provider-hook"}
	probes := 0
	owner.VerifyComponent = func(_ context.Context, installation string, release ProviderUpdateRelease, name string) (ProviderUpdateComponentState, error) {
		probes++
		if installation != pin.Installation || release != pin.Target || name != owner.RequiredComponents[0] {
			t.Fatal("standalone component check lost the installed release pin")
		}
		return ProviderUpdateComponentVerified, nil
	}
	owner.PrepareComponent = func(context.Context, string, ProviderUpdateRelease, string) error {
		t.Fatal("already verified component required no preparation")
		return nil
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	got, err := owner.SettleProviderComponents(ctx, ProviderUpdateOptions{Apply: true}, pin)
	if err != nil || probes != 1 || !slices.Equal(got, []ProviderUpdateComponentResult{{Name: "provider-hook", State: ProviderUpdateComponentVerified}}) {
		t.Fatalf("standalone component settlement = %+v, %v, probes=%d", got, err, probes)
	}
	f.requireEffects()
}

func TestProviderUpdateRejectsUndeclaredComponentCatalogue(t *testing.T) {
	f := newProviderUpdateFixture(t, "fixture-provider")
	owner := f.owner()
	owner.RequiredComponents = nil
	for _, apply := range []bool{false, true} {
		got, err := f.updateAs(apply, owner)
		if !errors.Is(err, ErrProviderUpdateEvidence) || got.ComponentsVerified || got.InstallAttempted {
			t.Fatalf("update with omitted catalogue apply=%t = %+v, %v", apply, got, err)
		}
	}
	f.requireEffects()
}

func TestProviderUpdateEmptyComponentSettlementRequiresQualifiedTarget(t *testing.T) {
	f := newProviderUpdateFixture(t, "fixture-provider")
	f.writeDisk(f.pack.Target.Version)
	owner := f.owner()
	owner.VerifyComponent = func(context.Context, string, ProviderUpdateRelease, string) (ProviderUpdateComponentState, error) {
		t.Fatal("an explicitly empty settled catalogue has no component to verify")
		return ProviderUpdateComponentUnverified, nil
	}
	owner.PrepareComponent = func(context.Context, string, ProviderUpdateRelease, string) error {
		t.Fatal("an explicitly empty settled catalogue has no component to prepare")
		return nil
	}
	opts := ProviderUpdateOptions{Apply: true}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if got, err := owner.SettleProviderComponents(ctx, opts, f.pack); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("qualified empty settlement = %+v, %v", got, err)
	}
	if _, err := owner.SettleProviderComponents(context.Background(), opts, f.pack); !errors.Is(err, ErrProviderUpdateEvidence) {
		t.Fatalf("unbounded empty settlement = %v", err)
	}
	f.writeDisk(f.pack.Current.Version)
	if _, err := owner.SettleProviderComponents(ctx, opts, f.pack); !errors.Is(err, ErrProviderUpdateStale) {
		t.Fatalf("empty component settlement with uninstalled target = %v", err)
	}
	f.requireEffects()
}

func TestProviderUpdateRechecksEarlierComponentAfterLaterPreparation(t *testing.T) {
	probeErr := errors.New("earlier component verification unavailable")
	for _, tc := range []struct {
		name  string
		state ProviderUpdateComponentState
		cause error
	}{
		{name: "still verified", state: ProviderUpdateComponentVerified},
		{name: "now missing", state: ProviderUpdateComponentMissing},
		{name: "now unverified", state: ProviderUpdateComponentUnverified},
		{name: "verification failed", state: ProviderUpdateComponentUnverified, cause: probeErr},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newProviderUpdateFixture(t, "fixture-provider")
			f.writeDisk(f.pack.Target.Version)
			f.addInstance("a-running-old", 201, "1.0.0", true, false)
			owner := f.owner()
			owner.RequiredComponents = []string{"a", "b"}
			var steps []string
			preparedB := false
			owner.VerifyComponent = func(_ context.Context, installation string, release ProviderUpdateRelease, name string) (ProviderUpdateComponentState, error) {
				if installation != f.pack.Installation || release != f.pack.Target {
					t.Fatal("component verification used the wrong release")
				}
				steps = append(steps, "verify:"+name)
				if name == "a" && preparedB {
					return tc.state, tc.cause
				}
				if name == "b" && !preparedB {
					return ProviderUpdateComponentMissing, nil
				}
				return ProviderUpdateComponentVerified, nil
			}
			owner.PrepareComponent = func(_ context.Context, installation string, release ProviderUpdateRelease, name string) error {
				if installation != f.pack.Installation || release != f.pack.Target || name != "b" || preparedB {
					t.Fatal("component preparation was repeated or used the wrong component or release")
				}
				steps = append(steps, "prepare:"+name)
				preparedB = true
				return nil
			}
			got, err := f.updateAs(true, owner)
			wantSteps := []string{"verify:a", "verify:b", "prepare:b", "verify:b", "verify:a"}
			if !slices.Equal(steps, wantSteps) {
				t.Fatalf("component observations = %v, want %v", steps, wantSteps)
			}
			verified := tc.state == ProviderUpdateComponentVerified
			if got.ComponentsVerified != verified || len(got.Components) != 2 || got.Components[0].State != tc.state || !got.Components[1].PrepareAttempted {
				t.Fatalf("component evidence = %+v, err=%v", got.Components, err)
			}
			if verified {
				if err != nil || got.Components[1].State != ProviderUpdateComponentVerified {
					t.Fatalf("completed catalogue = %+v, %v", got.Components, err)
				}
				f.requireEffects("replace:a-running-old")
				return
			}
			wantErr := ErrProviderUpdateEvidence
			if tc.cause != nil {
				wantErr = tc.cause
			}
			if !errors.Is(err, wantErr) || got.Components[1].State != ProviderUpdateComponentUnverified {
				t.Fatalf("incomplete catalogue retained earlier credit: %+v, %v", got.Components, err)
			}
			f.requireEffects()
		})
	}
}

func TestProviderUpdateRechecksTargetAfterCohortBeforeReplacement(t *testing.T) {
	f := newProviderUpdateFixture(t, "fixture-provider")
	f.writeDisk(f.pack.Target.Version)
	f.addInstance("a-running-old", 201, "1.0.0", true, false)
	owner := f.owner()
	observeCohort := owner.ObserveCohort
	observations, replacements := 0, 0
	owner.ObserveCohort = func(ctx context.Context, installation string) (ProviderUpdateCohort, error) {
		cohort, err := observeCohort(ctx, installation)
		observations++
		if observations == 2 {
			f.writeDisk("3.0.0")
		}
		return cohort, err
	}
	owner.Replace = func(context.Context, ProviderUpdateInstance, ProviderUpdateRelease) (ProviderUpdateInstance, error) {
		replacements++
		return ProviderUpdateInstance{}, errors.New("replace should not be entered")
	}
	got, err := f.updateAs(true, owner)
	if !errors.Is(err, ErrProviderUpdateStale) || observations != 2 || replacements != 0 || got.UnverifiedReplacement != nil {
		t.Fatalf("refusal after source drift = %+v, %v, observations=%d replacements=%d", got, err, observations, replacements)
	}
}
