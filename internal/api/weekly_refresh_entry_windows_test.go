//go:build windows

package api

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"

	"mcp-local-hub/internal/binaryadmission"
	"mcp-local-hub/internal/scheduler"
)

// The existing binaryadmission V4 exporter supplies inert, admitted fixture
// bytes. The native qualification pins its snapshot and compiled registry;
// this test never executes the launcher, Product, or runtime files.
func weeklyInstalledFixture(t *testing.T) (binaryadmission.WindowsCanonicalEntryBuildBindingV1, string, map[string]string) {
	t.Helper()
	fixture := os.Getenv("MCPHUB_WEEKLY_INSTALLED_FIXTURE")
	if fixture == "" {
		t.Skip("the qualified existing V4 fixture was not selected")
	}
	raw, err := os.ReadFile(filepath.Join(fixture, "snapshot.json"))
	if err != nil {
		t.Fatal(err)
	}
	if expected := os.Getenv("MCPHUB_WEEKLY_INSTALLED_FIXTURE_SHA256"); expected == "" || binaryadmission.RuntimeDigest(raw) != expected {
		t.Fatal("qualified V4 snapshot digest differs")
	}
	var snapshot struct {
		BuildID           string                                      `json:"build_id"`
		ReverseProjection string                                      `json:"reverse_projection"`
		CanonicalEntry    binaryadmission.WindowsCanonicalEntryFileV1 `json:"canonical_entry"`
		Product           binaryadmission.WindowsCanonicalEntryFileV1 `json:"product"`
		Identity          binaryadmission.WindowsCanonicalEntryFileV1 `json:"identity"`
		RuntimePayload    binaryadmission.WindowsCanonicalEntryFileV1 `json:"runtime_payload"`
	}
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		t.Fatal(err)
	}
	binding, err := binaryadmission.NewWindowsCanonicalEntryBuildBindingV1(snapshot.BuildID, snapshot.CanonicalEntry.SHA256, snapshot.ReverseProjection)
	if err != nil {
		t.Fatal(err)
	}
	home := hardenedTempDir(t)
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
	t.Cleanup(SetTestCanonicalMcphubPath(""))
	entry, err := LocalInstallMcphubPath()
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Dir(entry)
	cohort := filepath.Join(fixture, "cohort")
	if err := filepath.WalkDir(cohort, func(path string, item fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(cohort, path)
		if err != nil || !filepath.IsLocal(rel) {
			return errors.New("fixture member escaped its cohort")
		}
		if item.IsDir() {
			return os.MkdirAll(filepath.Join(root, rel), 0700)
		}
		if !item.Type().IsRegular() {
			return errors.New("fixture member is not an ordinary file")
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(root, rel), data, 0600)
	}); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		entry: snapshot.CanonicalEntry.SHA256,
		filepath.Join(root, "mcphub-product", "mcphub.exe"):                    snapshot.Product.SHA256,
		filepath.Join(root, "mcphub-product", "windows-product-identity.json"): snapshot.Identity.SHA256,
		filepath.Join(root, "mcphub-product", "runtime-payload.json"):          snapshot.RuntimePayload.SHA256,
	}
	weeklyInstalledOriginalsReleased(t, files)
	return binding, entry, files
}

func weeklyInstalledOriginalsReleased(t *testing.T, files map[string]string) {
	t.Helper()
	for path, digest := range files {
		raw, err := os.ReadFile(path)
		if err != nil || binaryadmission.RuntimeDigest(raw) != digest {
			t.Fatalf("fixture original changed: %s: %v", path, err)
		}
		f, err := os.OpenFile(path, os.O_WRONLY, 0)
		if err != nil {
			t.Fatalf("fixture original still held after settlement: %s: %v", path, err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

type weeklyInstalledUpgradeScheduler struct{ *weeklyAtomicScheduler }

func (s *weeklyInstalledUpgradeScheduler) List(string) ([]scheduler.TaskStatus, error) {
	// A stale list entry is allowed; the real owner must freshly confirm absence.
	return []scheduler.TaskStatus{{Name: WeeklyRefreshTaskName}}, nil
}

func TestWeeklyInstalledEntryProductionComposition(t *testing.T) {
	for _, scenario := range []string{"ensure", "apply", "set", "upgrade"} {
		t.Run(scenario, func(t *testing.T) {
			sch := &weeklyAtomicScheduler{xml: map[string][]byte{}}
			selected := &weeklyInstalledUpgradeScheduler{sch}
			installWeeklyAtomicHarness(t, selected)
			t.Cleanup(SetTestSchedulerFactoryFn(func() (scheduler.Scheduler, error) { return selected, nil }))
			// Weekly transactions and legacy set/upgrade use distinct existing
			// factories. Seal and receive both before any task operation.
			weekly, weeklyErr := testSchedulerFactory()
			legacy, legacyErr := newScheduler()
			if weeklyErr != nil || legacyErr != nil || weekly != selected || legacy != selected {
				t.Fatal("the selected fake Scheduler does not own both task factories")
			}
			binding, entry, files := weeklyInstalledFixture(t)
			setWeeklyScheduleForAtomicTest(t, "weekly Tue 14:30")
			invoking := os.Getenv("MCPHUB_LIVENESS_TEST_INVOKING_FIXTURE")
			if invoking == "" || strings.EqualFold(invoking, entry) {
				t.Fatal("a distinct qualified invoking Product is required")
			}
			selfMcphubImage.once.Do(func() { selfMcphubImage.path = invoking })
			if got, err := RuntimeMcphubExecutable(); err != nil || got != invoking {
				t.Fatalf("runtime resolver changed: path=%q error=%v", got, err)
			}
			heldChecks := 0
			sch.operationHook = func(string) {
				for path := range files {
					f, err := os.OpenFile(path, os.O_WRONLY, 0)
					if err == nil {
						_ = f.Close()
						t.Fatalf("installed original is writable during the transaction: %s", path)
					}
					if !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
						t.Fatalf("unexpected held-original refusal: %v", err)
					}
					heldChecks++
				}
			}
			a := NewAPI()
			task := WeeklyRefreshTaskName
			want := &ScheduleSpec{Kind: ScheduleWeekly, DayOfWeek: 2, Hour: 14, Minute: 30}
			var operationErr error
			switch scenario {
			case "ensure":
				operationErr = a.EnsureWeeklyRefreshTaskForInstalledProduct(t.Context(), binding)
			case "apply":
				_, operationErr = a.ApplyWeeklyRefreshScheduleForInstalledProduct(t.Context(), binding, want)
			case "set":
				task = "mcp-local-hub-weekly-refresh"
				operationErr = a.WeeklyRefreshSetForInstalledProduct(t.Context(), binding, "TUE 14:30")
			case "upgrade":
				var rows []SchedulerUpgradeResult
				rows, operationErr = a.SchedulerUpgradeForInstalledProduct(t.Context(), binding)
				if len(rows) != 1 || rows[0].NewCmd != entry || rows[0].Err != "" {
					t.Fatalf("upgrade result lost the installed path: %+v: %v", rows, operationErr)
				}
			}
			if operationErr != nil || heldChecks == 0 || sch.createCalls != 1 || sch.deleteCalls != 0 || sch.importCalls != 0 {
				t.Fatalf("installed composition: err=%v held=%d create/delete/import=%d/%d/%d", operationErr, heldChecks, sch.createCalls, sch.deleteCalls, sch.importCalls)
			}
			sch.operationHook = nil
			raw, err := sch.ExportXML(task)
			if err != nil {
				t.Fatal(err)
			}
			spec := weeklyRefreshTaskSpec(entry, want)
			if scenario == "upgrade" {
				// Existing upgrade semantics give a newly absent task the default
				// calendar; this handoff does not change that scheduling policy.
				spec = weeklyRefreshTaskSpec(entry, nil)
			}
			if scenario == "set" {
				spec.Name = task
				spec.Description = "mcp-local-hub: weekly refresh (restart --all)"
				spec.Args = []string{"restart", "--all"}
			}
			if matches, err := weeklyTaskXMLMatchesSpec(raw, spec); err != nil || !matches {
				t.Fatalf("installed command, directory, calendar, principal or settings differ: %v: %s", err, raw)
			}
			weeklyInstalledOriginalsReleased(t, files)
		})
	}
}

func TestWeeklyInstalledEntryWrongBindingHasNoMutation(t *testing.T) {
	sch := &weeklyAtomicScheduler{xml: map[string][]byte{}}
	installWeeklyAtomicHarness(t, sch)
	binding, _, files := weeklyInstalledFixture(t)
	before := setWeeklyScheduleForAtomicTest(t, "weekly Tue 14:30")
	wrong, err := binaryadmission.NewWindowsCanonicalEntryBuildBindingV1(binding.BuildID(), strings.Repeat("0", 64), binding.ReverseProjection())
	if err != nil {
		t.Fatal(err)
	}
	_, err = NewAPI().ApplyWeeklyRefreshScheduleForInstalledProduct(t.Context(), wrong, &ScheduleSpec{Kind: ScheduleWeekly, DayOfWeek: 4, Hour: 7, Minute: 15})
	if err == nil || sch.operations() != 0 || errors.Is(err, ErrPersistentTaskAppliedEntrySettlementUnconfirmed) {
		t.Fatalf("wrong binding reached mutation or gained an applied marker: operations=%d error=%v", sch.operations(), err)
	}
	after, readErr := os.ReadFile(SettingsPath())
	if readErr != nil || string(after) != string(before) {
		t.Fatalf("wrong binding changed settings: %v", readErr)
	}
	weeklyInstalledOriginalsReleased(t, files)
}

func TestWeeklyInstalledEntryLateVerificationRetainsAppliedResult(t *testing.T) {
	sch := &weeklyAtomicScheduler{xml: map[string][]byte{}}
	installWeeklyAtomicHarness(t, sch)
	binding, _, files := weeklyInstalledFixture(t)
	setWeeklyScheduleForAtomicTest(t, "weekly Tue 14:30")
	err := withInstalledEntryForPersistentTask(context.Background(), binding, func(owner *binaryadmission.WindowsCanonicalEntryDispatchSetV2) (bool, error) {
		if err := NewAPI().EnsureWeeklyRefreshTask(owner); err != nil {
			return false, err
		}
		// A controlled late-close fault makes the scope's final Verify fail;
		// its original Close still settles idempotently. This is not a claim
		// that the native Close syscall itself failed.
		return true, owner.Close()
	})
	if !errors.Is(err, ErrPersistentTaskAppliedEntrySettlementUnconfirmed) || errors.Is(err, ErrLockReleaseUnconfirmed) || sch.createCalls != 1 || sch.deleteCalls != 0 {
		t.Fatalf("late verification lost the applied result or triggered rollback: %v", err)
	}
	if _, err := sch.ExportXML(WeeklyRefreshTaskName); err != nil {
		t.Fatal(err)
	}
	weeklyInstalledOriginalsReleased(t, files)
}
