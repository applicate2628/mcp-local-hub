package api

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"

	"mcp-local-hub/internal/binaryadmission"
)

// ErrPersistentTaskAppliedEntrySettlementUnconfirmed records a committed task
// (and settings, where applicable) whose installed-image verification or Close
// failed. This is distinct from the flock ledger's poisoned-lock disposition.
// The caller must retain the applied result, not retry or roll it back.
var ErrPersistentTaskAppliedEntrySettlementUnconfirmed = errors.New("persistent task applied; installed entry settlement is unconfirmed")

// persistentWeeklyEntrypoint borrows a read-only V4 owner. The composition
// retains it through the entire task/settings transaction and closes it once.
// Its verified launcher path confers no task replacement/deletion authority.
func persistentWeeklyEntrypoint(installed ...*binaryadmission.WindowsCanonicalEntryDispatchSetV2) (string, error) {
	if runtime.GOOS != "windows" || testCanonicalMcphubPathOverride != "" {
		return canonicalMcphubPath()
	}
	if len(installed) != 1 || installed[0] == nil {
		return "", errors.New("persistent weekly task requires an admitted installed Windows canonical entry")
	}
	owner := installed[0]
	snapshot, err := owner.DispatchSnapshot()
	if err != nil {
		return "", err
	}
	canonical, err := LocalInstallMcphubPath()
	if err != nil {
		return "", err
	}
	if !strings.EqualFold(filepath.Clean(snapshot.CanonicalEntry.Path), filepath.Clean(canonical)) {
		return "", errors.New("admitted weekly entry is not the canonical installed launcher")
	}
	if err := owner.VerifyUnchanged(); err != nil {
		return "", err
	}
	return snapshot.CanonicalEntry.Path, nil
}

// Legacy scheduler-management entrypoints also required an existing runtime
// image on non-Windows platforms. Preserve that contract independently of the
// Windows installed-entry capability.
func persistentSchedulerEntrypoint(installed ...*binaryadmission.WindowsCanonicalEntryDispatchSetV2) (string, error) {
	if runtime.GOOS != "windows" {
		return ensureCanonicalMcphubPresent()
	}
	return persistentWeeklyEntrypoint(installed...)
}

// The only new acquisition scope. It owns the installed originals, including a
// partial acquisition, while the existing API task owner borrows them. No
// process-global binding, runtime fallback, or second Scheduler owner is used.
func withInstalledEntryForPersistentTask(ctx context.Context, binding binaryadmission.WindowsCanonicalEntryBuildBindingV1, work func(*binaryadmission.WindowsCanonicalEntryDispatchSetV2) (bool, error)) (retErr error) {
	if ctx == nil || work == nil {
		return errors.New("persistent task context and operation are required")
	}
	installed, err := acquireInstalledEntryForWeeklyRefresh(ctx, binding)
	admitted := err == nil
	applied := false
	if installed != nil {
		defer func() {
			var verifyErr error
			if admitted {
				verifyErr = installed.VerifyUnchanged()
			}
			settlementErr := errors.Join(verifyErr, installed.Close())
			if settlementErr != nil {
				retErr = errors.Join(retErr, fmt.Errorf("settle installed persistent entry: %w", settlementErr))
				if applied {
					retErr = errors.Join(retErr, ErrPersistentTaskAppliedEntrySettlementUnconfirmed)
				}
			}
		}()
	}
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	applied, retErr = work(installed)
	return retErr
}

func (a *API) EnsureWeeklyRefreshTaskForInstalledProduct(ctx context.Context, binding binaryadmission.WindowsCanonicalEntryBuildBindingV1) error {
	return withInstalledEntryForPersistentTask(ctx, binding, func(installed *binaryadmission.WindowsCanonicalEntryDispatchSetV2) (bool, error) {
		err := a.EnsureWeeklyRefreshTask(installed)
		return err == nil || IsAppliedLockReleaseUnconfirmed(err), err
	})
}

func (a *API) ApplyWeeklyRefreshScheduleForInstalledProduct(ctx context.Context, binding binaryadmission.WindowsCanonicalEntryBuildBindingV1, schedule *ScheduleSpec) (restoreStatus string, err error) {
	restoreStatus = "n/a"
	if schedule == nil || schedule.Kind != ScheduleWeekly {
		return restoreStatus, errors.New("weekly schedule is required")
	}
	err = withInstalledEntryForPersistentTask(ctx, binding, func(installed *binaryadmission.WindowsCanonicalEntryDispatchSetV2) (bool, error) {
		var applyErr error
		restoreStatus, applyErr = a.ApplyWeeklyRefreshSchedule(schedule, installed)
		return applyErr == nil || IsAppliedLockReleaseUnconfirmed(applyErr), applyErr
	})
	return restoreStatus, err
}

func (a *API) WeeklyRefreshSetForInstalledProduct(ctx context.Context, binding binaryadmission.WindowsCanonicalEntryBuildBindingV1, schedule string) error {
	if _, _, _, err := parseWeeklyRefreshSchedule(schedule); err != nil {
		return err
	}
	return withInstalledEntryForPersistentTask(ctx, binding, func(installed *binaryadmission.WindowsCanonicalEntryDispatchSetV2) (bool, error) {
		err := a.WeeklyRefreshSet(schedule, installed)
		return err == nil || IsAppliedLockReleaseUnconfirmed(err), err
	})
}

func (a *API) SchedulerUpgradeForInstalledProduct(ctx context.Context, binding binaryadmission.WindowsCanonicalEntryBuildBindingV1) (results []SchedulerUpgradeResult, err error) {
	err = withInstalledEntryForPersistentTask(ctx, binding, func(installed *binaryadmission.WindowsCanonicalEntryDispatchSetV2) (bool, error) {
		var upgradeErr error
		results, upgradeErr = a.SchedulerUpgrade(installed)
		applied := false
		for _, result := range results {
			applied = applied || result.NewCmd != ""
		}
		return applied, upgradeErr
	})
	return results, err
}
