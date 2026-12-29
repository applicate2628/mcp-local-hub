//go:build windows

package cli

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/autostart"
	"mcp-local-hub/internal/gui"
	"mcp-local-hub/internal/scheduler"
	"syscall"
)

// The open Product transaction verifies the committed XML digest. The held
// snapshot additionally pins that same live task population across handoffs.
func validateCommittedAdoptedTasks(journal windowsProductRecoveryJournalV3, actions []upgradeGUITaskAction) error {
	if !validLowerHexSHA256(journal.TaskSetSHA256) || journal.Product.Target == "" {
		return errors.New("committed Product task identity unavailable")
	}
	seen := make(map[string]bool, len(actions))
	for _, action := range actions {
		name := strings.ToLower(strings.TrimPrefix(action.Name, `\`))
		if name == "" || seen[name] || !samePath(action.Command, journal.Product.Target) || action.XMLSHA256 == ([32]byte{}) {
			return errors.New("committed Product task action differs")
		}
		seen[name] = true
	}
	if !seen[strings.ToLower(strings.TrimPrefix(autostart.WindowsTaskName, `\`))] {
		return errors.New("canonical GUI task unavailable")
	}
	return nil
}

func committedAdoptedHealth(j windowsProductRecoveryJournalV3, held *upgradeGUIHeldTopology, runtime *pendingRuntimeExpectation) error {
	if held == nil || !samePath(held.Identity.Target, j.Product.Target) || held.Supervisor == nil || held.GUI == nil || held.Tray == nil {
		return errors.New("complete GUI and supervisor generation proof unavailable")
	}
	if err := validateCommittedAdoptedTasks(j, held.TaskActions); err != nil {
		return err
	}
	if err := runtime.validateFleet(held.FrozenPorts, held.PortOwners, held.Identity.Supervisor.PID); err != nil {
		return err
	}
	// The committed task XML can differ from the pre-upgrade backup.
	j.Tasks.Backups = make([]WindowsProductPairTaskBackup, 0, len(held.TaskActions))
	for _, task := range held.TaskActions {
		j.Tasks.Backups = append(j.Tasks.Backups, WindowsProductPairTaskBackup{TaskName: task.Name, SHA256: hex.EncodeToString(task.XMLSHA256[:])})
	}
	return validateUpgradeGUIOwnedPriorHealth(j, held)
}

func checkCommittedRepairTasks(tasks WindowsProductTaskTxn, j windowsProductRecoveryJournalV3) error {
	if tasks == nil || !validLowerHexSHA256(j.TaskSetSHA256) {
		return errors.New("committed task transaction unavailable")
	}
	actual, err := verifyWindowsProductTaskSet(tasks, j.Mode, j.TaskSetSHA256, true)
	if err != nil || actual != j.TaskSetSHA256 {
		return errors.Join(errors.New("committed task digest drift"), err)
	}
	return nil
}

func committedAdoptedControl() (api.GUIOwnerControl, error) {
	control, err := pendingGUIControlSnapshot()
	if err != nil {
		return control, err
	}
	if err := control.ValidateAutomaticStart(); err != nil {
		return control, err
	}
	if control.AutorunEnabled != nil && !*control.AutorunEnabled {
		return control, api.ErrGUIAutorunDisabled
	}
	return control, nil
}

func validateCommittedAdoptedIntent(j windowsProductRecoveryJournalV3, intent *api.SupervisorRuntimeIntent) error {
	if intent == nil || len(intent.Ports) == 0 || !slices.Equal(api.CanonicalSupervisorFrozenPorts(intent.Ports), api.CanonicalSupervisorFrozenPorts(j.FrozenPorts)) {
		return errors.New("committed supervisor intent differs from frozen port set")
	}
	return nil
}

// Called with the exclusive upgrade fence and the already reopened task
// transaction. Initial absence requires a separate, fully verified cold handoff.
func repairCommittedAdoptedSupervisor(ctx context.Context, journal windowsProductRecoveryJournalV3, allowance WindowsProductJournalAllowance, evidence *windowsProductJournalReadEvidence, expectedJournalSHA256 string, tasks WindowsProductTaskTxn) (retErr error) {
	if ctx == nil || journal.PreSettlement == nil || journal.PreSettlement.GUIOwner != windowsProductGUIOwnerConfirmedPresent ||
		journal.Mode != WindowsProductPairModeUpgrade || journal.Phase != WindowsProductRecoveryCommitDecided ||
		!validLowerHexSHA256(journal.Product.NewSHA256) || !validLowerHexSHA256(expectedJournalSHA256) {
		return errors.New("committed GUI-owned repair requires exact forward authority")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	stateDir := filepath.Dir(journal.Receipts.V3.Path)
	target := journal.Product.Target
	intentPath := filepath.Join(stateDir, "supervisor-intent.json")
	runtime, err := capturePendingRuntimeExpectation(ctx, time.Now, func(ctx context.Context, now time.Time) (*api.SupervisorRuntimeIntent, error) {
		return api.ObserveSupervisorRuntimeIntent(ctx, intentPath, now)
	}, committedAdoptedControl, new(pendingRuntimeReceiving))
	if err != nil {
		return err
	}
	if err := validateCommittedAdoptedIntent(journal, runtime.intent); err != nil {
		return err
	}
	verify := func(limit context.Context) error {
		if err := limit.Err(); err != nil {
			return err
		}
		if err := recheckCommittedAdoptedJournal(limit, stateDir, &journal, allowance, evidence, expectedJournalSHA256); err != nil {
			return err
		}
		if digest, err := hashRecoveryFile(target); err != nil || digest != journal.Product.NewSHA256 {
			return errors.Join(errors.New("committed Product changed"), err)
		}
		if err := checkCommittedRepairTasks(tasks, journal); err != nil {
			return err
		}
		if err := runtime.validate(limit); err != nil {
			return err
		}
		return limit.Err()
	}
	if err := verify(ctx); err != nil {
		return &committedAdoptedRepairError{"verify committed journal and runtime inputs", err}
	}
	in := productionUpgradeGUIObservationInputs()
	observeHealthy := func(limit context.Context, pairOnly bool) (retErr error) {
		held, err := observeUpgradeGUIOwnedPairHeldTopologyWithInputs(limit, stateDir, target, in)
		if err != nil && !errors.Is(err, errUpgradeGUIObservationRelease) && held == nil && !pairOnly && limit.Err() == nil {
			held, err = observeUpgradeGUIHeldTopologyWithInputs(limit, stateDir, target, in)
		}
		if held != nil {
			defer func() { retErr = errors.Join(retErr, held.Close()) }()
		}
		if err != nil {
			return err
		}
		if err := committedAdoptedHealth(journal, held, runtime); err != nil {
			return err
		}
		if err := waitCanonicalRecoveredSupervisorReady(limit, stateDir, target, held.SupervisorOwner, held.Supervisor); err != nil {
			return err
		}
		if err := checkCommittedRepairServices(limit, held, runtime.intent); err != nil {
			return &committedAdoptedRepairError{"check authenticated fleet readiness", err}
		}
		if err := recheckUpgradeGUISupervisorAndInputs(limit, held, true); err != nil {
			return err
		}
		return verify(limit)
	}
	start := func() error {
		path, err := resolveUpgradeGUIOwnerPath()
		if err != nil {
			return err
		}
		record, err := gui.ReadGUIOwnerRecord(path)
		if err != nil {
			return err
		}
		if err := proveUpgradeGUIOwnerEndpointAbsent(ctx, record, api.LoopbackPortOwnerPIDContext); err != nil {
			return err
		}
		free, err := gui.ProbeSingleInstanceLockUnheld(path)
		if err != nil || !free {
			return errors.Join(errors.New("GUI reservation unavailable for task handoff"), err)
		}
		frozen := expandWindowsProductFrozenPorts(journal.FrozenPorts)
		absence, err := observeWindowsProductPairQuiescence(ctx, stateDir, target, frozen)
		if err != nil {
			return err
		}
		if err := validateCanonicalEntryRuntimeAbsence(ctx, target, frozen, absence); err != nil {
			return err
		}
		if err := committedRepairPeerAbsent(ctx, stateDir); err != nil {
			return err
		}
		if err := verify(ctx); err != nil {
			return err
		}
		return api.NewAPI().AdmitGUIAutomaticTaskStart(func() error {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := recheckCommittedAdoptedJournal(ctx, stateDir, &journal, allowance, evidence, expectedJournalSHA256); err != nil {
				return err
			}
			if err := checkCommittedRepairGUIReady(ctx); err != nil {
				return err
			}
			return autostart.StartOwnerForExpectedProduct(ctx, target)
		})
	}
	ready := func() error {
		limit, cancel := context.WithTimeout(ctx, supervisorDefaultStartupBindDeadline)
		defer cancel()
		return waitUpgradeGUIForwardHealth(limit, func() error { return observeHealthy(limit, true) })
	}
	// Classify absence before acquiring any process handles. Never reinterpret
	// a failed positive generation observation as permission to start.
	guis, err := in.FindGUIs(ctx, target)
	if err != nil {
		return &committedAdoptedRepairError{"verify GUI process inventory", err}
	}
	if len(guis) == 0 {
		if err := checkCommittedRepairGUIReady(ctx); err != nil {
			return &committedAdoptedRepairError{"confirm idle canonical GUI task before cold recovery", err}
		}
		return runCommittedRepairTask(ctx, start, ready)
	}
	return receiveCommittedRepairObservation(ctx, observeHealthy(ctx, false), func() (retErr error) {
		held, err := observeCommittedAdoptedTopology(ctx, stateDir, target)
		if held != nil {
			defer func() { retErr = errors.Join(retErr, held.Close()) }()
		}
		if err != nil {
			return err
		}
		if held == nil || held.GUI == nil || held.Tray == nil || held.Supervisor == nil {
			return errors.New("adopted topology incomplete")
		}
		if err := validateCommittedAdoptedTopology(journal, held); err != nil {
			return err
		}
		if err := runtime.validateFleet(held.FrozenPorts, held.PortOwners, held.Identity.Supervisor.PID); err != nil {
			return err
		}
		if err := waitCanonicalRecoveredSupervisorReady(ctx, stateDir, target, held.SupervisorOwner, held.Supervisor); err != nil {
			return err
		}
		if err := checkCommittedRepairServices(ctx, held, runtime.intent); err != nil {
			return &committedAdoptedRepairError{"check original authenticated fleet readiness", err}
		}
		if err := verify(ctx); err != nil {
			return err
		}
		return settleCommittedAdoptedRepair(ctx, committedAdoptedRepairOps{
			exit: func() (gui.OwnedSingleInstanceLease, error) {
				return exitAndReserveCommittedAdoptedGUI(ctx, held, &journal, allowance, evidence, expectedJournalSHA256)
			},
			retire: func() error {
				if err := verify(ctx); err != nil {
					return err
				}
				return retireCommittedAdoptedSupervisor(ctx, held, journal.Product.NewSHA256)
			},
			recheck: func() error {
				if err := verify(ctx); err != nil {
					return err
				}
				return recheckUpgradeGUIAndTrayAbsent(ctx, held)
			},
			start: start, ready: ready,
		})

	})
}

type committedAdoptedRepairOps struct {
	exit                          func() (gui.OwnedSingleInstanceLease, error)
	retire, recheck, start, ready func() error
}

// Only this attempt's successful reservation and retirement authorize the
// handoff. A lost reply leaves the journal pending and never triggers replay.
func settleCommittedAdoptedRepair(ctx context.Context, ops committedAdoptedRepairOps) (retErr error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	lease, err := ops.exit()
	if lease != nil {
		defer func() {
			if lease != nil {
				retErr = errors.Join(retErr, lease.ReleaseErr())
			}
		}()
	}
	if err != nil {
		return err
	}
	if lease == nil {
		return errors.New("adopted GUI exit returned no reservation")
	}
	for _, step := range []func() error{ops.retire, ops.recheck} {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := step(); err != nil {
			return err
		}
	}
	err = lease.ReleaseErr()
	lease = nil
	if err != nil {
		return fmt.Errorf("release committed GUI reservation: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return runCommittedRepairTask(ctx, ops.start, ops.ready)
}

// CommittedAdoptedRepairError exposes a fixed predicate and keeps underlying
// process paths and private diagnostics out of command output.
type committedAdoptedRepairError struct {
	Stage string
	cause error
}

func (e *committedAdoptedRepairError) Error() string { return "GUI-owned recovery pending: " + e.Stage }
func (e *committedAdoptedRepairError) Unwrap() error { return e.cause }

func committedRepairGUIReady(rows []scheduler.TaskStatus) error {
	found := false
	for _, row := range rows {
		if !strings.EqualFold(canonicalSupervisorTaskName(row.Name), canonicalSupervisorTaskName(autostart.WindowsTaskName)) {
			continue
		}
		if found || row.RuntimeState != scheduler.TaskRuntimeReady {
			return errors.New("canonical GUI task disabled, queued, active or ambiguous; confirm dispatch status")
		}
		found = true
	}
	if !found {
		return errors.New("owned GUI task status unavailable")
	}
	return nil
}

func checkCommittedRepairGUIReady(ctx context.Context) error {
	s, err := scheduler.New()
	if err != nil {
		return err
	}
	list, ok := s.(scheduler.ContextLister)
	if !ok {
		return errors.New("owned GUI task status observation unavailable")
	}
	rows, err := list.ListContext(ctx, strings.TrimPrefix(autostart.WindowsTaskName, `\`))
	if err != nil {
		return err
	}
	return committedRepairGUIReady(rows)
}

func validateCommittedRepairServices(intent *api.SupervisorRuntimeIntent, owners []upgradeGUIPortOwner, rows []api.DaemonStatus) error {
	if intent == nil || len(intent.Ports) == 0 || len(owners) != len(intent.Ports) {
		return errors.New("service inventory unavailable")
	}
	byName := make(map[string]api.DaemonStatus, len(rows))
	for _, row := range rows {
		key := canonicalSupervisorTaskName(row.TaskName)
		if _, found := byName[key]; found || key == "" {
			return errors.New("ambiguous service status")
		}
		byName[key] = row
	}
	for _, owner := range owners {
		key := canonicalSupervisorTaskName(owner.TaskName)
		row, found := byName[key]
		if !found || owner.Port <= 0 || row.Port != owner.Port || row.PID != owner.PID || !row.ReadinessSettled || row.ReadinessFailure != nil {
			return errors.New("frozen service missing, stale or unsettled")
		}
		// The .11 deferred-provider producer supplies task and PID, but can
		// omit the port. The held listener and outer status must always agree.
		observation := row.ReadinessObservation
		stopped := intent.Stopped[owner.TaskName]
		if observation == nil {
			if !stopped {
				return errors.New("active service observation unavailable")
			}
		} else if canonicalSupervisorTaskName(observation.TaskName) != key || observation.PID != owner.PID || (observation.Port != 0 && observation.Port != owner.Port) {
			return errors.New("nested service observation differs from held listener")
		}
		if stopped {
			if row.PID != 0 || row.ServiceState != api.ServiceStateStopped {
				return errors.New("deliberately stopped service differs")
			}
		} else if row.PID <= 0 || row.ServiceState != api.ServiceStateRunning {
			return errors.New("active frozen service lacks readiness")
		}
		delete(byName, key)
	}
	return nil
}

// Use the generation-authenticated status client. The existing reducer owns
// readiness policy; the held port snapshot pins each service to its listener.
func checkCommittedRepairServices(ctx context.Context, h *upgradeGUIHeldTopology, intent *api.SupervisorRuntimeIntent) error {
	proof, err := api.DialSupervisorIPCRecoveryStatusV1(ctx, h.StateDir)
	if err != nil {
		return err
	}
	if proof.Owner != h.SupervisorOwner || proof.Server.PID != h.Identity.Supervisor.PID || !samePath(proof.Server.ImagePath, h.Identity.Target) {
		return errors.New("supervisor service generation changed")
	}
	if _, err := api.NewAPI().AssessReadinessFromStatusRows(ctx, proof.Status, nil, false, time.Now()); err != nil {
		return err
	}
	return validateCommittedRepairServices(intent, h.PortOwners, proof.Status)
}

// A fresh, explicitly admitted request may restart a completely absent
// topology. Never issue a second Run within an attempt, even on a lost reply.
func runCommittedRepairTask(ctx context.Context, start, ready func() error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := start(); err != nil {
		return &committedAdoptedRepairError{"GUI task handoff unconfirmed; verify scheduler state before retry", err}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := ready(); err != nil {
		return &committedAdoptedRepairError{"confirm GUI-owned supervisor and every desired service before retry", err}
	}
	return ctx.Err()
}

func receiveCommittedRepairObservation(ctx context.Context, observation error, proceed func() error) error {
	if observation == nil || errors.Is(observation, errUpgradeGUIObservationRelease) || ctx.Err() != nil {
		return errors.Join(observation, ctx.Err())
	}
	return proceed()
}

func committedRepairPeerAbsent(ctx context.Context, stateDir string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	conn, err := winioDialPipe(api.SupervisorIPCAddress(stateDir), upgradeSupervisorProbeTimeout)
	if conn != nil {
		return errors.Join(errors.New("supervisor endpoint present"), err, conn.Close())
	}
	if !errors.Is(err, syscall.ERROR_FILE_NOT_FOUND) {
		return errors.Join(errors.New("supervisor endpoint absence unconfirmed"), err)
	}
	return ctx.Err()
}
