//go:build windows

// Package cli — Windows-only production wiring for the `mcphub install
// --upgrade` cold-restart flow (v0.5.x → v0.5.x rename-aside + IPC handoff).
//
// The cross-platform dispatcher has one optional managed-transaction adapter.
// This file installs the Windows implementation; unsupported platforms keep it
// nil and fail closed before mutation.
//
// v0.6 Phase F NOTE: the v0.4.x→v0.5.0 forward-migration engine and the
// `mcphub install --rollback-to-legacy` demotion path were deleted in Phase F
// (the internal/migration package is gone). This file used to also wire
// forwardMigrationFn / rollbackMigrationFn / enumerateAllMcphubTasksFn into the
// migration package; those are removed. Only the cold-restart upgrade wiring
// (RunInstallUpgrade) remains.
package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"time"
	"unsafe"

	"github.com/Microsoft/go-winio"
	"github.com/spf13/cobra"
	"golang.org/x/sys/windows"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/autostart"
	"mcp-local-hub/internal/binaryadmission"
	"mcp-local-hub/internal/buildinfo"
	"mcp-local-hub/internal/gui"
	"mcp-local-hub/internal/process"
	"mcp-local-hub/internal/scheduler"
)

func init() {
	v5UpgradeFn = runV5UpgradeWindows
	v5UpgradeWithWindowsCanonicalEntryInputFn = runV5UpgradeWindowsWithWindowsCanonicalEntryInput
}

type upgradeGUIFencedDeps struct {
	Classify         func(string, string, string) (upgradeGUIProductOutcome, error)
	PublishCurrent   func(string, string, string, WindowsProductPairMode) (bool, error)
	OnNewTransaction func() error
	ExitAndReserve   func(context.Context, string, string) (gui.OwnedSingleInstanceLease, error)
	PreflightPair    func(context.Context, string, upgradeSupervisorProbeSource) error
	ObservePair      func(context.Context, string, string) (*upgradeGUIHeldTopology, error)
	ExitPair         func(context.Context, *upgradeGUIHeldTopology, *WindowsProductTxn) (gui.OwnedSingleInstanceLease, error)
	ObserveAfterPair func(context.Context, string, string, []windowsProductIntentPortV1) (windowsProductQuiescenceObservationV1, error)
	RecoverPriorPair func(windowsProductRecoveryJournalV3) error
	AfterCommitPair  func(windowsProductRecoveryJournalV3, func() error) error
}

type upgradeGUIProcessIdentity struct {
	PID       int
	Role      string
	Image     string
	StartedAt time.Time
	ParentPID int
	SameUser  bool
}

type upgradeGUIIdentitySnapshot struct {
	Target             string
	GUI                upgradeGUIProcessIdentity
	Tray               upgradeGUIProcessIdentity
	Supervisor         upgradeGUIProcessIdentity
	SupervisorInAnyJob bool
}

type upgradeGUIOwnership uint8

const (
	upgradeGUIIndependent upgradeGUIOwnership = iota
	upgradeGUIOwnedPair
	upgradeGUICommittedAdopted
)

type upgradeGUIHeldTopology struct {
	ownership       upgradeGUIOwnership
	PriorRuntime    *binaryadmission.WindowsCanonicalEntryPriorRuntimeV1
	inputs          upgradeGUIObservationInputs
	StateDir        string
	Identity        upgradeGUIIdentitySnapshot
	PidportPath     string
	OwnerRecord     gui.GUIOwnerRecord
	SupervisorOwner api.SupervisorLockOwner
	TaskActions     []upgradeGUITaskAction
	IntentHash      [32]byte
	FrozenPorts     []windowsProductIntentPortV1
	PortOwners      []upgradeGUIPortOwner
	GUI             process.HeldPIDGeneration
	Tray            process.HeldPIDGeneration
	Supervisor      process.HeldPIDJobObservation
}

// upgradeGUIObservationInputs binds only the impure observation leaves of the
// existing admission path. A complete value is required for every invocation;
// a missing test leaf can never silently fall through to the live OS.
type upgradeGUIObservationInputs struct {
	OwnerPath         func() (string, error)
	VerifyListener    func(context.Context, string, int, int) error
	ProbeLeaseUnheld  func(string) (bool, error)
	FindGUIs          func(context.Context, string) ([]api.ProcessInfo, error)
	ListProcesses     func(context.Context, []string) ([]api.ProcessInfo, error)
	HoldTermination   func(int) (process.HeldPIDGeneration, error)
	HoldJob           func(int) (process.HeldPIDJobObservation, error)
	CurrentIdentity   func(int) (process.PIDHandleIdentity, error)
	CommandIdentities func(context.Context, []int) (map[int]process.ProcessIdentity, error)
	SIDMatches        func(int) (bool, error)
	ParentPID         func(int) (int, error)
	ManagedParentPIDs func(context.Context, []int) (map[int]int, error)
	SupervisorOwner   func(string) (api.SupervisorLockOwner, error)
	TaskActions       func(context.Context, string) ([]upgradeGUITaskAction, error)
	PortOwners        func(context.Context, string, string, int) ([32]byte, []windowsProductIntentPortV1, []upgradeGUIPortOwner, error)
	PendingRuntime    *pendingRuntimeReceiving
}

func (in upgradeGUIObservationInputs) complete() bool {
	return in.OwnerPath != nil && in.VerifyListener != nil && in.ProbeLeaseUnheld != nil &&
		in.FindGUIs != nil && in.ListProcesses != nil && in.HoldTermination != nil && in.HoldJob != nil &&
		in.CurrentIdentity != nil && in.CommandIdentities != nil && in.SIDMatches != nil && in.ParentPID != nil &&
		in.SupervisorOwner != nil && in.TaskActions != nil && in.PortOwners != nil
}

func productionUpgradeGUIObservationInputs() upgradeGUIObservationInputs {
	return upgradeGUIObservationInputs{
		OwnerPath:        resolveUpgradeGUIOwnerPath,
		VerifyListener:   gui.VerifyGUIOwnerListener,
		ProbeLeaseUnheld: gui.ProbeSingleInstanceLockUnheld,
		FindGUIs: func(ctx context.Context, target string) ([]api.ProcessInfo, error) {
			return findRunningGUIsOnTargetContext(ctx, api.NewAPI(), target)
		},
		ListProcesses: func(ctx context.Context, patterns []string) ([]api.ProcessInfo, error) {
			return api.NewAPI().ListMatchingProcessesContext(ctx, patterns)
		},
		HoldTermination:   process.HoldPIDForTermination,
		HoldJob:           process.HoldPIDForJobObservation,
		CurrentIdentity:   process.LookupPIDHandleIdentity,
		CommandIdentities: process.LookupProcessIdentitiesContext,
		SIDMatches:        process.ProcessOwnerSIDMatchesCurrent,
		ParentPID:         retainedGenerationParentPID,
		ManagedParentPIDs: func(ctx context.Context, pids []int) (map[int]int, error) {
			return productProcessParentPIDs(ctx, pids, nativeProductProcessSnapshotOps())
		},
		SupervisorOwner: api.ReadSupervisorLockOwner,
		TaskActions:     captureUpgradeGUITaskActions,
		PortOwners:      captureUpgradeGUIPortOwners,
	}
}

type upgradeGUITaskAction struct {
	Name, Command string
	XMLSHA256     [32]byte
}
type upgradeGUIPortOwner struct {
	TaskName             string
	Port, PID, ParentPID int
	StartedAt            time.Time
	ArgvSHA256           string
}

func captureUpgradeGUITaskActions(ctx context.Context, target string) ([]upgradeGUITaskAction, error) {
	refs, err := scheduler.ScanOwnedEntrypointTaskReferences(ctx, scheduler.WindowsLegacyEntrypointPath(target), target)
	if err != nil {
		return nil, err
	}
	if len(refs) == 0 {
		return nil, errors.New("no exact-owned Product task actions were found")
	}
	rows := make([]upgradeGUITaskAction, 0, len(refs))
	for _, ref := range refs {
		rows = append(rows, upgradeGUITaskAction{Name: ref.TaskName, Command: ref.Command, XMLSHA256: ref.XMLSHA256})
	}
	return rows, nil
}

func captureUpgradeGUIPortOwners(ctx context.Context, stateDir, target string, supervisorPID int) ([32]byte, []windowsProductIntentPortV1, []upgradeGUIPortOwner, error) {
	return captureUpgradeGUIPortOwnersWithInputs(ctx, stateDir, target, supervisorPID, productionUpgradeGUIObservationInputs(), api.LoopbackPortOwnersSnapshotContext, process.LookupProcessIdentitiesContext)
}

func captureUpgradeGUIPortOwnersWithInputs(ctx context.Context, stateDir, target string, supervisorPID int, in upgradeGUIObservationInputs, snapshot windowsProductPortSnapshot, commandIdentities func(context.Context, []int) (map[int]process.ProcessIdentity, error)) ([32]byte, []windowsProductIntentPortV1, []upgradeGUIPortOwner, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return [32]byte{}, nil, nil, err
	}
	if in.CurrentIdentity == nil || (in.ParentPID == nil && in.ManagedParentPIDs == nil) || in.SIDMatches == nil || snapshot == nil || commandIdentities == nil {
		return [32]byte{}, nil, nil, errors.New("managed capture observation inputs unavailable")
	}
	intentPath := filepath.Join(stateDir, "supervisor-intent.json")
	intent, err := api.ReadSupervisorIntent(intentPath)
	if err != nil || intent == nil || len(intent.Daemons) == 0 {
		return [32]byte{}, nil, nil, fmt.Errorf("daemon-bearing supervisor intent unavailable: %v", err)
	}
	raw, err := api.ReadStateFileInodeAnchored(intentPath)
	if err != nil {
		return [32]byte{}, nil, nil, err
	}
	frozen := make([]windowsProductIntentPortV1, 0, len(intent.Daemons))
	for _, daemon := range intent.Daemons {
		if port, ok := api.EffectiveDaemonPort(daemon); ok && port > 0 {
			frozen = append(frozen, windowsProductIntentPortV1{TaskName: daemon.TaskName, Port: port, ArgvSHA256: windowsProductArgvSHA256(append([]string{daemon.Command}, daemon.Args...))})
		}
	}
	return captureUpgradeGUIPortOwnersFromSnapshot(ctx, target, supervisorPID, sha256.Sum256(raw), frozen, in, snapshot, commandIdentities)
}

func captureUpgradeGUIPortOwnersFromSnapshot(ctx context.Context, target string, supervisorPID int, intentHash [32]byte, frozen []windowsProductIntentPortV1, in upgradeGUIObservationInputs, snapshot windowsProductPortSnapshot, commandIdentities func(context.Context, []int) (map[int]process.ProcessIdentity, error)) ([32]byte, []windowsProductIntentPortV1, []upgradeGUIPortOwner, error) {
	observed, anchors, err := observeWindowsProductIntentPortsWithInputs(ctx, target, frozen, false, snapshot, in.CurrentIdentity)
	if err != nil {
		return [32]byte{}, nil, nil, err
	}
	pids := make([]int, 0, len(observed))
	seen := make(map[int]struct{}, len(observed))
	for _, row := range observed {
		if row.PrePID > 0 {
			if _, exists := seen[row.PrePID]; !exists {
				seen[row.PrePID] = struct{}{}
				pids = append(pids, row.PrePID)
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return [32]byte{}, nil, nil, err
	}
	identities, err := commandIdentities(ctx, pids)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return [32]byte{}, nil, nil, errors.Join(err, ctxErr)
	}
	if err != nil {
		return [32]byte{}, nil, nil, err
	}
	owners := make([]upgradeGUIPortOwner, 0, len(observed))
	var parents map[int]int
	for i, row := range observed {
		owner := upgradeGUIPortOwner{TaskName: frozen[i].TaskName, Port: frozen[i].Port, PID: row.PrePID}
		if row.PrePID > 0 {
			if err := ctx.Err(); err != nil {
				return [32]byte{}, nil, nil, err
			}
			identity, present := identities[row.PrePID]
			if !present {
				return [32]byte{}, nil, nil, fmt.Errorf("managed port %d owner absent: %w", owner.Port, process.ErrProcessNotFound)
			}
			owner.ArgvSHA256 = windowsProductArgvSHA256(process.TokenizeWindowsCommandLine(identity.CommandLine))
			if owner.ArgvSHA256 != frozen[i].ArgvSHA256 {
				return [32]byte{}, nil, nil, fmt.Errorf("foreign listener command on managed port %d", owner.Port)
			}
			verifyGeneration := func() error {
				if err := ctx.Err(); err != nil {
					return err
				}
				handleID, err := in.CurrentIdentity(row.PrePID)
				if ctxErr := ctx.Err(); ctxErr != nil {
					return errors.Join(err, ctxErr)
				}
				if err != nil {
					return fmt.Errorf("managed port %d generation unverifiable: %w", owner.Port, err)
				}
				if handleID.PID != row.PrePID || handleID.StartedAt.IsZero() || !samePath(handleID.ExecutablePath, target) || !samePath(handleID.ExecutablePath, anchors[i].ExecutablePath) || !handleID.StartedAt.Equal(anchors[i].StartedAt) || identity.CreationDateUnix != handleID.StartedAt.Unix() {
					return fmt.Errorf("managed port %d generation unverifiable", owner.Port)
				}
				owner.StartedAt = handleID.StartedAt
				return nil
			}
			if err := verifyGeneration(); err != nil {
				return [32]byte{}, nil, nil, err
			}
			if err := ctx.Err(); err != nil {
				return [32]byte{}, nil, nil, err
			}
			if in.ManagedParentPIDs == nil {
				owner.ParentPID, err = in.ParentPID(row.PrePID)
			} else {
				if parents == nil {
					parents, err = in.ManagedParentPIDs(ctx, pids)
					if err == nil && ctx.Err() == nil {
						// The first row must also bind its native generation after
						// this census, as each subsequent row already does.
						if err := verifyGeneration(); err != nil {
							return [32]byte{}, nil, nil, err
						}
					}
				}
				if err == nil {
					var found bool
					owner.ParentPID, found = parents[row.PrePID]
					if !found {
						err = process.ErrProcessNotFound
					}
				}
			}
			if ctxErr := ctx.Err(); ctxErr != nil {
				return [32]byte{}, nil, nil, errors.Join(err, ctxErr)
			}
			if err != nil {
				return [32]byte{}, nil, nil, fmt.Errorf("managed port %d parent differs: %w", owner.Port, err)
			}
			if owner.ParentPID != supervisorPID {
				return [32]byte{}, nil, nil, fmt.Errorf("managed port %d parent differs", owner.Port)
			}
			if err := ctx.Err(); err != nil {
				return [32]byte{}, nil, nil, err
			}
			sameUser, err := in.SIDMatches(row.PrePID)
			if ctxErr := ctx.Err(); ctxErr != nil {
				return [32]byte{}, nil, nil, errors.Join(err, ctxErr)
			}
			if err != nil {
				return [32]byte{}, nil, nil, fmt.Errorf("managed port %d user identity differs: %w", owner.Port, err)
			}
			if !sameUser {
				return [32]byte{}, nil, nil, fmt.Errorf("managed port %d user identity differs", owner.Port)
			}
		}
		owners = append(owners, owner)
	}
	if err := ctx.Err(); err != nil {
		return [32]byte{}, nil, nil, err
	}
	return intentHash, frozen, owners, nil
}

func verifyUpgradeGUIHeldIdentity(held process.HeldPIDIdentity, pid int, target string, startedAt time.Time, lookupCurrent func(int) (process.PIDHandleIdentity, error)) (process.PIDHandleIdentity, error) {
	handleID, err := held.Identity()
	if pendingRuntimeStopsRecovery(err) {
		return process.PIDHandleIdentity{}, fmt.Errorf("UPGRADE_GUI_IDENTITY_AMBIGUOUS: held identity cleanup unconfirmed: %w", err)
	}
	if err != nil || handleID.PID != pid || !samePath(handleID.ExecutablePath, target) || (!startedAt.IsZero() && !handleID.StartedAt.Equal(startedAt.UTC())) {
		return process.PIDHandleIdentity{}, fmt.Errorf("UPGRADE_GUI_IDENTITY_AMBIGUOUS: held process generation differs from recorded identity: %v", err)
	}
	current, err := lookupCurrent(pid)
	if pendingRuntimeStopsRecovery(err) {
		return process.PIDHandleIdentity{}, fmt.Errorf("UPGRADE_GUI_IDENTITY_AMBIGUOUS: current identity cleanup unconfirmed: %w", err)
	}
	if err != nil || current.PID != handleID.PID || !samePath(current.ExecutablePath, handleID.ExecutablePath) || !current.StartedAt.Equal(handleID.StartedAt) {
		return process.PIDHandleIdentity{}, fmt.Errorf("UPGRADE_GUI_IDENTITY_AMBIGUOUS: PID differs from held generation: %v", err)
	}
	return handleID, nil
}

func heldUpgradeGUIIdentity(held any, pid int, target string, startedAt time.Time, lookupCurrent func(int) (process.PIDHandleIdentity, error)) (process.PIDHandleIdentity, error) {
	reader, ok := held.(process.HeldPIDIdentity)
	if !ok {
		return process.PIDHandleIdentity{}, errors.New("UPGRADE_GUI_IDENTITY_AMBIGUOUS: process hold lacks exact handle identity")
	}
	return verifyUpgradeGUIHeldIdentity(reader, pid, target, startedAt, lookupCurrent)
}

func holdUpgradeGUIRole(ctx context.Context, pid int, target string, startedAt time.Time, role string, in upgradeGUIObservationInputs) (result upgradeGUIProcessIdentity, held process.HeldPIDGeneration, retErr error) {
	if err := ctx.Err(); err != nil {
		return result, nil, err
	}
	held, err := in.HoldTermination(pid)
	if err != nil {
		if held != nil {
			err = errors.Join(err, upgradeGUIObservationCloseError(in.PendingRuntime, held.Close()))
		}
		return result, nil, err
	}
	if held == nil {
		return result, nil, fmt.Errorf("UPGRADE_GUI_IDENTITY_AMBIGUOUS: %s hold returned no process generation", role)
	}
	owned := held
	defer func() {
		if retErr != nil {
			retErr = errors.Join(retErr, upgradeGUIObservationCloseError(in.PendingRuntime, owned.Close()))
			held = nil
		}
	}()
	if err := ctx.Err(); err != nil {
		return result, nil, err
	}
	handleID, err := heldUpgradeGUIIdentity(held, pid, target, startedAt, in.CurrentIdentity)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return result, nil, fmt.Errorf("%s kernel image identity: %w", role, errors.Join(err, ctxErr))
	}
	if err != nil {
		return result, nil, fmt.Errorf("%s kernel image identity: %w", role, err)
	}
	sameUser, err := in.SIDMatches(pid)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return result, nil, fmt.Errorf("%s user identity differs: %w", role, errors.Join(err, ctxErr))
	}
	if err != nil || !sameUser {
		return result, nil, fmt.Errorf("%s user identity differs: %v", role, err)
	}
	if _, err := heldUpgradeGUIIdentity(held, pid, target, handleID.StartedAt, in.CurrentIdentity); err != nil {
		return result, nil, err
	}
	if err := ctx.Err(); err != nil {
		return result, nil, err
	}
	return upgradeGUIProcessIdentity{PID: pid, Role: role, Image: handleID.ExecutablePath, StartedAt: handleID.StartedAt, SameUser: true}, held, nil
}

// Each phase takes one fresh command snapshot after its generations are held.
// The post-exit phase has only the independent Supervisor left to verify.
func verifyUpgradeGUICommands(ctx context.Context, held *upgradeGUIHeldTopology, includeGUI bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	snapshot := held.Identity
	pids := []int{snapshot.Supervisor.PID}
	if includeGUI {
		pids = []int{snapshot.GUI.PID, snapshot.Tray.PID, snapshot.Supervisor.PID}
	}
	rows, err := held.inputs.CommandIdentities(ctx, pids)
	if err = errors.Join(err, ctx.Err()); err != nil {
		if includeGUI {
			return fmt.Errorf("UPGRADE_GUI_IDENTITY_AMBIGUOUS: command set: %w", err)
		}
		return fmt.Errorf("UPGRADE_GUI_SUPERVISOR_INDEPENDENCE_UNPROVEN: supervisor command: %w", err)
	}
	check := func(role string, original upgradeGUIProcessIdentity, handle any) error {
		row, ok := rows[original.PID]
		if !ok || row.PID != original.PID || !samePath(row.ExecutablePath, snapshot.Target) || row.CreationDateUnix != original.StartedAt.Unix() {
			return fmt.Errorf("%s command generation differs", role)
		}
		if role == "gui" {
			actual := supervisorCommandLineSubcommand(row.CommandLine)
			if !cmdlineIsGUIOnTarget(row.CommandLine, snapshot.Target) || (actual != "" && actual != "gui") {
				return errors.New("GUI command role differs")
			}
		} else if supervisorCommandLineSubcommand(row.CommandLine) != role {
			return fmt.Errorf("%s command role differs", role)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		_, err := heldUpgradeGUIIdentity(handle, original.PID, snapshot.Target, original.StartedAt, held.inputs.CurrentIdentity)
		return errors.Join(err, ctx.Err())
	}
	if includeGUI {
		if err := check("gui", snapshot.GUI, held.GUI); err != nil {
			return fmt.Errorf("UPGRADE_GUI_IDENTITY_AMBIGUOUS: GUI: %w", err)
		}
		if err := check("tray", snapshot.Tray, held.Tray); err != nil {
			return fmt.Errorf("UPGRADE_GUI_IDENTITY_AMBIGUOUS: tray: %w", err)
		}
	}
	if err := check("supervise", snapshot.Supervisor, held.Supervisor); err != nil {
		return fmt.Errorf("UPGRADE_GUI_SUPERVISOR_INDEPENDENCE_UNPROVEN: supervisor role: %w", err)
	}
	return nil
}

func observeUpgradeGUIHeldTopology(ctx context.Context, stateDir, target string) (result *upgradeGUIHeldTopology, retErr error) {
	return observeUpgradeGUIHeldTopologyWithInputs(ctx, stateDir, target, productionUpgradeGUIObservationInputs())
}

func observeUpgradeGUIHeldTopologyWithInputs(ctx context.Context, stateDir, target string, in upgradeGUIObservationInputs) (result *upgradeGUIHeldTopology, retErr error) {
	return observeUpgradeGUIHeldTopologyWithInputsMode(ctx, stateDir, target, in, upgradeGUIIndependent)
}

func observeUpgradeGUIOwnedPairHeldTopologyWithInputs(ctx context.Context, stateDir, target string, in upgradeGUIObservationInputs) (*upgradeGUIHeldTopology, error) {
	return observeUpgradeGUIHeldTopologyWithInputsMode(ctx, stateDir, target, in, upgradeGUIOwnedPair)
}

// Only the explicit committed recovery route may admit this topology. Unlike
// a GUI-owned child, the older Supervisor must survive the GUI reservation.
func observeCommittedAdoptedTopology(ctx context.Context, stateDir, target string) (*upgradeGUIHeldTopology, error) {
	return observeUpgradeGUIHeldTopologyWithInputsMode(ctx, stateDir, target, productionUpgradeGUIObservationInputs(), upgradeGUICommittedAdopted)
}

func validateCommittedAdoptedTopology(journal windowsProductRecoveryJournalV3, held *upgradeGUIHeldTopology) error {
	if held == nil || held.ownership != upgradeGUICommittedAdopted || held.Supervisor == nil ||
		journal.Mode != WindowsProductPairModeUpgrade || journal.Phase != WindowsProductRecoveryCommitDecided ||
		journal.PreSettlement == nil || journal.PreSettlement.GUIOwner != windowsProductGUIOwnerConfirmedPresent ||
		!samePath(journal.Product.Target, held.Identity.Target) {
		return errors.New("committed adopted recovery requires the matching GUI-owned upgrade")
	}
	if err := validateCommittedAdoptedIdentity(held.Identity); err != nil {
		return err
	}
	if err := validateCommittedAdoptedTasks(journal, held.TaskActions); err != nil {
		return err
	}
	return validateGUIOwnedIndependentFleet(journal, held.FrozenPorts, held.PortOwners, held.Identity.Supervisor.PID)
}

// The repair caller retains the original generations across GUI exit and the
// later graceful observation. It owns Close and any returned lease on all paths.
func exitAndReserveCommittedAdoptedGUI(ctx context.Context, held *upgradeGUIHeldTopology, journal *windowsProductRecoveryJournalV3, allowance WindowsProductJournalAllowance, evidence *windowsProductJournalReadEvidence, expectedJournalSHA256 string) (gui.OwnedSingleInstanceLease, error) {
	if ctx == nil || held == nil || journal == nil || !held.inputs.complete() || !validLowerHexSHA256(expectedJournalSHA256) {
		return nil, errors.New("committed adopted GUI exit requires bound recovery evidence")
	}
	if err := validateCommittedAdoptedTopology(*journal, held); err != nil {
		return nil, err
	}
	return exitAndReserveHeldUpgradeGUI(ctx, held, validateCommittedAdoptedIdentity, upgradeGUIExitOps{
		PreExitCheck: func(ctx context.Context, held *upgradeGUIHeldTopology) (retErr error) {
			if err := recheckUpgradeGUIIncumbent(ctx, held); err != nil {
				return err
			}
			return recheckCommittedAdoptedJournal(ctx, held.StateDir, journal, allowance, evidence, expectedJournalSHA256)
		},
		Reserve:       reserveUpgradeGUIOwnerPath,
		PostExitCheck: recheckCommittedAdoptedSupervisor,
	})
}

func recheckCommittedAdoptedJournal(ctx context.Context, stateDir string, journal *windowsProductRecoveryJournalV3, allowance WindowsProductJournalAllowance, evidence *windowsProductJournalReadEvidence, expectedJournalSHA256 string) (retErr error) {
	if ctx == nil || !cleanAbsolutePath(stateDir) || journal == nil || journal.Phase != WindowsProductRecoveryCommitDecided || !validLowerHexSHA256(expectedJournalSHA256) {
		return errors.New("committed adopted GUI journal identity missing")
	}
	defer func() { retErr = withWindowsProductJournalEvidence(retErr, evidence) }()
	path := filepath.Join(stateDir, WindowsProductRecoveryFileLeafV3)
	raw, original, err := readWindowsProductRecoveryJournal(ctx, path, allowance)
	evidence.retain(windowsProductJournalReadOutcome{phase: string(journal.Phase), path: path, allowance: allowance, original: original, readError: err})
	if err != nil {
		return fmt.Errorf("committed adopted GUI journal read: %w", err)
	}
	if fmt.Sprintf("%x", sha256.Sum256(raw)) != expectedJournalSHA256 {
		return errors.New("committed adopted GUI journal bytes changed")
	}
	current, err := decodeWindowsProductRecoveryJournalV3(raw)
	if err != nil || !reflect.DeepEqual(current, *journal) {
		return fmt.Errorf("committed adopted GUI journal does not match admission: %v", err)
	}
	return ctx.Err()
}

func recheckCommittedAdoptedSupervisor(ctx context.Context, held *upgradeGUIHeldTopology) error {
	if ctx == nil || held == nil || held.ownership != upgradeGUICommittedAdopted || held.Supervisor == nil {
		return errors.New("committed adopted supervisor observation missing")
	}
	if err := validateCommittedAdoptedIdentity(held.Identity); err != nil {
		return err
	}
	return recheckUpgradeGUIAfterExit(ctx, held)
}

// GUI and tray population checks consume one fresh inventory per observation.
// The held-generation, command, and listener proofs remain independent.
func (in upgradeGUIObservationInputs) listGUIAndTrayCandidates(ctx context.Context, target string) (guis, all []api.ProcessInfo, err error) {
	if ctx == nil {
		return nil, nil, errors.New("GUI process inventory context required")
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, errors.Join(api.ErrProbeTimeout, err)
	}
	all, err = in.ListProcesses(ctx, []string{"mcphub.exe"})
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, nil, errors.Join(api.ErrProbeTimeout, ctxErr, err)
	}
	if err != nil {
		return nil, nil, err
	}
	for _, row := range all {
		if err := ctx.Err(); err != nil {
			return nil, nil, errors.Join(api.ErrProbeTimeout, err)
		}
		if cmdlineIsGUIOnTarget(row.Cmdline, target) {
			guis = append(guis, row)
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, errors.Join(api.ErrProbeTimeout, err)
	}
	return guis, all, nil
}

func observeUpgradeGUIHeldTopologyWithInputsMode(ctx context.Context, stateDir, target string, in upgradeGUIObservationInputs, ownership upgradeGUIOwnership) (result *upgradeGUIHeldTopology, retErr error) {
	pair := ownership == upgradeGUIOwnedPair
	if !in.complete() {
		return nil, errors.New("UPGRADE_GUI_IDENTITY_AMBIGUOUS: incomplete held-topology observation inputs")
	}
	path, err := in.OwnerPath()
	if err != nil {
		return nil, err
	}
	record, err := gui.ReadGUIOwnerRecord(path)
	if err != nil || record.Legacy || record.State != "active" || record.PID <= 0 {
		return nil, fmt.Errorf("UPGRADE_GUI_IDENTITY_AMBIGUOUS: active GUI owner record unavailable: %v", err)
	}
	if err := in.VerifyListener(ctx, path, record.PID, record.Port); err != nil {
		return nil, fmt.Errorf("UPGRADE_GUI_IDENTITY_AMBIGUOUS: GUI listener proof: %w", err)
	}
	unheld, err := in.ProbeLeaseUnheld(path)
	if err != nil || unheld {
		return nil, fmt.Errorf("UPGRADE_GUI_LOCK_PATH_MISMATCH: incumbent GUI lease is not held at its owner path: %v", err)
	}
	guis, all, err := in.listGUIAndTrayCandidates(ctx, target)
	if err != nil || len(guis) != 1 || guis[0].PID != record.PID {
		if err != nil {
			return nil, fmt.Errorf("UPGRADE_GUI_DUPLICATE: expected one exact incumbent GUI; count=%d error=%w", len(guis), err)
		}
		return nil, fmt.Errorf("UPGRADE_GUI_DUPLICATE: expected one exact incumbent GUI; count=%d error=%v", len(guis), err)
	}
	held := &upgradeGUIHeldTopology{ownership: ownership, inputs: in, StateDir: stateDir, PidportPath: path, OwnerRecord: record}
	defer func() {
		if retErr != nil {
			retErr = errors.Join(retErr, held.Close())
		}
	}()
	held.Identity.Target = target
	held.Identity.GUI, held.GUI, err = holdUpgradeGUIRole(ctx, record.PID, target, record.StartTime, "gui", in)
	if err != nil {
		return nil, fmt.Errorf("UPGRADE_GUI_IDENTITY_AMBIGUOUS: hold GUI: %w", err)
	}
	trayPID := 0
	var trayStartedAt time.Time
	for _, p := range all {
		if supervisorCommandLineSubcommand(p.Cmdline) != "tray" {
			continue
		}
		id, idErr := in.CurrentIdentity(p.PID)
		if idErr != nil {
			return nil, fmt.Errorf("UPGRADE_GUI_IDENTITY_AMBIGUOUS: tray image uncertain: %w", idErr)
		}
		if samePath(id.ExecutablePath, target) {
			if trayPID != 0 {
				return nil, errors.New("UPGRADE_GUI_DUPLICATE: multiple target tray processes")
			}
			trayPID = p.PID
			trayStartedAt = id.StartedAt
		}
	}
	if trayPID <= 0 {
		return nil, errors.New("UPGRADE_GUI_IDENTITY_AMBIGUOUS: bound tray process is missing")
	}
	held.Identity.Tray, held.Tray, err = holdUpgradeGUIRole(ctx, trayPID, target, trayStartedAt, "tray", in)
	if err != nil {
		return nil, fmt.Errorf("UPGRADE_GUI_IDENTITY_AMBIGUOUS: hold tray: %w", err)
	}
	held.Identity.Tray.ParentPID, err = in.ParentPID(trayPID)
	if err != nil {
		return nil, fmt.Errorf("UPGRADE_GUI_IDENTITY_AMBIGUOUS: tray parent: %w", err)
	}
	if _, err := heldUpgradeGUIIdentity(held.Tray, trayPID, target, held.Identity.Tray.StartedAt, in.CurrentIdentity); err != nil {
		return nil, fmt.Errorf("UPGRADE_GUI_IDENTITY_AMBIGUOUS: tray generation changed during parent read: %w", err)
	}
	owner, err := in.SupervisorOwner(filepath.Join(stateDir, "supervisor.lock"))
	if err != nil || owner.PID <= 0 {
		return nil, fmt.Errorf("UPGRADE_GUI_SUPERVISOR_INDEPENDENCE_UNPROVEN: lock owner: %v", err)
	}
	held.SupervisorOwner = owner
	held.Supervisor, err = in.HoldJob(owner.PID)
	if err != nil {
		return nil, fmt.Errorf("UPGRADE_GUI_SUPERVISOR_INDEPENDENCE_UNPROVEN: hold supervisor: %w", err)
	}
	if held.Supervisor == nil {
		return nil, errors.New("UPGRADE_GUI_SUPERVISOR_INDEPENDENCE_UNPROVEN: supervisor hold returned no process generation")
	}
	ownerStarted, err := time.Parse(time.RFC3339Nano, owner.StartedAt)
	if err != nil || (!pair && !ownerStarted.Before(record.StartTime)) || (pair && !record.StartTime.Before(ownerStarted)) {
		return nil, fmt.Errorf("UPGRADE_GUI_SUPERVISOR_INDEPENDENCE_UNPROVEN: supervisor chronology: %v", err)
	}
	supervisorID, err := heldUpgradeGUIIdentity(held.Supervisor, owner.PID, target, ownerStarted, in.CurrentIdentity)
	if err != nil {
		return nil, fmt.Errorf("UPGRADE_GUI_SUPERVISOR_INDEPENDENCE_UNPROVEN: supervisor kernel identity: %w", err)
	}
	held.Identity.Supervisor = upgradeGUIProcessIdentity{PID: owner.PID, Role: "supervise", Image: supervisorID.ExecutablePath, StartedAt: supervisorID.StartedAt}
	if err := verifyUpgradeGUICommands(ctx, held, true); err != nil {
		return nil, err
	}
	sameUser, err := in.SIDMatches(owner.PID)
	if err != nil || !sameUser {
		return nil, fmt.Errorf("UPGRADE_GUI_SUPERVISOR_INDEPENDENCE_UNPROVEN: supervisor user: %v", err)
	}
	if _, err := heldUpgradeGUIIdentity(held.Supervisor, owner.PID, target, ownerStarted, in.CurrentIdentity); err != nil {
		return nil, fmt.Errorf("UPGRADE_GUI_SUPERVISOR_INDEPENDENCE_UNPROVEN: supervisor generation changed during metadata: %w", err)
	}
	if err := held.Supervisor.VerifyIdentity(process.PIDIdentityProof{PID: owner.PID, ExecutablePath: target, StartedAt: owner.StartedAt, StartTolerance: time.Nanosecond}); err != nil {
		return nil, fmt.Errorf("UPGRADE_GUI_SUPERVISOR_INDEPENDENCE_UNPROVEN: verify held supervisor: %w", err)
	}
	inJob, err := held.Supervisor.InAnyJob()
	if err != nil || inJob != (pair || ownership == upgradeGUICommittedAdopted) {
		return nil, fmt.Errorf("UPGRADE_GUI_SUPERVISOR_INDEPENDENCE_UNPROVEN: any-Job query member=%v error=%v", inJob, err)
	}
	held.Identity.Supervisor.SameUser = true
	if pair || ownership == upgradeGUICommittedAdopted {
		held.Identity.Supervisor.ParentPID, err = in.ParentPID(owner.PID)
		if err != nil {
			return nil, fmt.Errorf("UPGRADE_GUI_PAIR_TOPOLOGY_UNPROVEN: supervisor parent: %w", err)
		}
	}
	held.Identity.SupervisorInAnyJob = inJob
	validate := validateUpgradeGUIIdentitySnapshot
	if pair {
		validate = validateUpgradeGUIOwnedPairIdentitySnapshot
	} else if ownership == upgradeGUICommittedAdopted {
		validate = validateCommittedAdoptedIdentity
	}
	if err := validate(held.Identity); err != nil {
		return nil, err
	}
	held.TaskActions, err = in.TaskActions(ctx, target)
	if err != nil {
		return nil, fmt.Errorf("UPGRADE_GUI_TASK_DRIFT: pre-exit task actions: %w", err)
	}
	held.IntentHash, held.FrozenPorts, held.PortOwners, err = in.PortOwners(ctx, stateDir, target, owner.PID)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, fmt.Errorf("UPGRADE_GUI_IDENTITY_AMBIGUOUS: managed intent/listeners: %w", errors.Join(err, ctxErr))
	}
	if err != nil {
		return nil, fmt.Errorf("UPGRADE_GUI_IDENTITY_AMBIGUOUS: managed listener preimage: %w", err)
	}
	for _, port := range held.PortOwners {
		if port.PID == held.Identity.GUI.PID || port.PID == held.Identity.Tray.PID {
			return nil, errors.New("UPGRADE_GUI_IDENTITY_AMBIGUOUS: GUI/tray overlaps a managed listener")
		}
	}
	return held, nil
}

func recheckUpgradeGUISupervisorAndInputs(ctx context.Context, held *upgradeGUIHeldTopology, includeGUI bool) error {
	if held == nil || !held.inputs.complete() {
		return errors.New("UPGRADE_GUI_IDENTITY_AMBIGUOUS: incomplete held-topology recheck inputs")
	}
	in := held.inputs
	owner, err := in.SupervisorOwner(filepath.Join(held.StateDir, "supervisor.lock"))
	if err != nil || owner != held.SupervisorOwner {
		return fmt.Errorf("UPGRADE_GUI_SUPERVISOR_INDEPENDENCE_UNPROVEN: supervisor lock generation changed: %v", err)
	}
	if _, err := heldUpgradeGUIIdentity(held.Supervisor, owner.PID, held.Identity.Target, held.Identity.Supervisor.StartedAt, in.CurrentIdentity); err != nil {
		return fmt.Errorf("UPGRADE_GUI_SUPERVISOR_INDEPENDENCE_UNPROVEN: held generation changed: %w", err)
	}
	if err := held.Supervisor.VerifyIdentity(process.PIDIdentityProof{PID: owner.PID, ExecutablePath: held.Identity.Target, StartedAt: owner.StartedAt, StartTolerance: time.Nanosecond}); err != nil {
		return fmt.Errorf("UPGRADE_GUI_SUPERVISOR_INDEPENDENCE_UNPROVEN: held generation changed: %w", err)
	}
	inJob, err := held.Supervisor.InAnyJob()
	if err != nil || inJob != held.Identity.SupervisorInAnyJob {
		return fmt.Errorf("UPGRADE_GUI_SUPERVISOR_INDEPENDENCE_UNPROVEN: any-Job query member=%v error=%v", inJob, err)
	}
	if held.ownership == upgradeGUICommittedAdopted {
		if err := validateCommittedAdoptedIdentity(held.Identity); err != nil {
			return err
		}
		parent, err := in.ParentPID(owner.PID)
		if err != nil || parent != held.Identity.Supervisor.ParentPID {
			return fmt.Errorf("committed adopted supervisor parent changed: %v", err)
		}
		sameUser, err := in.SIDMatches(owner.PID)
		if err != nil || !sameUser {
			return fmt.Errorf("committed adopted supervisor owner changed: %v", err)
		}
	} else if held.Identity.SupervisorInAnyJob {
		parent, err := in.ParentPID(owner.PID)
		if err != nil || parent != held.Identity.GUI.PID {
			return fmt.Errorf("UPGRADE_GUI_PAIR_TOPOLOGY_UNPROVEN: supervisor parent changed: %v", err)
		}
		if err := validateUpgradeGUIOwnedPairIdentitySnapshot(held.Identity); err != nil {
			return err
		}
	}
	if err := verifyUpgradeGUICommands(ctx, held, includeGUI); err != nil {
		return err
	}
	tasks, err := in.TaskActions(ctx, held.Identity.Target)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return fmt.Errorf("UPGRADE_GUI_TASK_DRIFT: exact task actions changed: %w", errors.Join(err, ctxErr))
	}
	if err != nil {
		return fmt.Errorf("UPGRADE_GUI_TASK_DRIFT: exact task actions changed: %w", err)
	}
	if !reflect.DeepEqual(tasks, held.TaskActions) {
		return errors.New("UPGRADE_GUI_TASK_DRIFT: exact task actions changed")
	}
	intentHash, frozen, ports, err := in.PortOwners(ctx, held.StateDir, held.Identity.Target, owner.PID)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return fmt.Errorf("UPGRADE_GUI_IDENTITY_AMBIGUOUS: managed intent/listeners changed: %w", errors.Join(err, ctxErr))
	}
	if err != nil {
		return fmt.Errorf("UPGRADE_GUI_IDENTITY_AMBIGUOUS: managed intent/listeners changed: %w", err)
	}
	if intentHash != held.IntentHash || !reflect.DeepEqual(frozen, held.FrozenPorts) || !reflect.DeepEqual(ports, held.PortOwners) {
		return errors.New("UPGRADE_GUI_IDENTITY_AMBIGUOUS: managed intent/listeners changed")
	}
	return nil
}

func recheckUpgradeGUIBeforeExit(ctx context.Context, held *upgradeGUIHeldTopology) error {
	return recheckUpgradeGUIBeforeExitWithJournal(ctx, held, nil)
}

func recheckUpgradeGUIBeforeExitWithJournal(ctx context.Context, held *upgradeGUIHeldTopology, pending *windowsProductRecoveryJournalV3) error {
	allowance, err := resolveWindowsProductJournalAllowance()
	if err != nil {
		return err
	}
	return recheckUpgradeGUIBeforeExitWithBoundedJournal(ctx, held, pending, allowance, nil)
}

func recheckUpgradeGUIBeforeExitWithBoundedJournal(ctx context.Context, held *upgradeGUIHeldTopology, pending *windowsProductRecoveryJournalV3, allowance WindowsProductJournalAllowance, evidence *windowsProductJournalReadEvidence) (retErr error) {
	defer func() { retErr = withWindowsProductJournalEvidence(retErr, evidence) }()
	if held == nil || !held.inputs.complete() {
		return errors.New("UPGRADE_GUI_IDENTITY_AMBIGUOUS: incomplete held-topology recheck inputs")
	}
	if held.ownership == upgradeGUICommittedAdopted {
		return errors.New("committed adopted GUI requires the dedicated journal-bound exit")
	}
	if pending == nil {
		if present, err := inspectWindowsProductRecoveryLeaves(held.StateDir); err != nil || present {
			return fmt.Errorf("UPGRADE_GUI_PENDING_RECOVERY: exact journal state changed: present=%v error=%v", present, err)
		}
	} else {
		raw, original, err := readWindowsProductRecoveryJournal(ctx, filepath.Join(held.StateDir, WindowsProductRecoveryFileLeafV3), allowance)
		evidence.retain(windowsProductJournalReadOutcome{phase: string(pending.Phase), path: filepath.Join(held.StateDir, WindowsProductRecoveryFileLeafV3), allowance: allowance, original: original, readError: err})
		if err != nil {
			return fmt.Errorf("UPGRADE_GUI_PAIR_PREIMAGE_UNRECOVERABLE: read pending V3 journal: %w", err)
		}
		current, err := decodeWindowsProductRecoveryJournalV3(raw)
		if err != nil || !reflect.DeepEqual(current, *pending) || current.Phase != WindowsProductRecoveryGUIOwnedStopPending {
			return fmt.Errorf("UPGRADE_GUI_PAIR_PREIMAGE_UNRECOVERABLE: pending V3 journal changed: %v", err)
		}
	}
	return recheckUpgradeGUIIncumbent(ctx, held)
}

func recheckUpgradeGUIIncumbent(ctx context.Context, held *upgradeGUIHeldTopology) error {
	in := held.inputs
	record, err := gui.ReadGUIOwnerRecord(held.PidportPath)
	if err != nil || record != held.OwnerRecord {
		return fmt.Errorf("UPGRADE_GUI_IDENTITY_AMBIGUOUS: GUI owner record changed: %v", err)
	}
	if err := in.VerifyListener(ctx, held.PidportPath, record.PID, record.Port); err != nil {
		return err
	}
	unheld, err := in.ProbeLeaseUnheld(held.PidportPath)
	if err != nil || unheld {
		return fmt.Errorf("UPGRADE_GUI_LOCK_PATH_MISMATCH: incumbent lease changed: %v", err)
	}
	guis, err := in.FindGUIs(ctx, held.Identity.Target)
	if err != nil || len(guis) != 1 || guis[0].PID != record.PID {
		if err != nil {
			return fmt.Errorf("UPGRADE_GUI_DUPLICATE: GUI population changed count=%d error=%w", len(guis), err)
		}
		return fmt.Errorf("UPGRADE_GUI_DUPLICATE: GUI population changed count=%d error=%v", len(guis), err)
	}
	if _, err := heldUpgradeGUIIdentity(held.GUI, record.PID, held.Identity.Target, record.StartTime, in.CurrentIdentity); err != nil {
		return err
	}
	if _, err := heldUpgradeGUIIdentity(held.Tray, held.Identity.Tray.PID, held.Identity.Target, held.Identity.Tray.StartedAt, in.CurrentIdentity); err != nil {
		return err
	}
	parent, err := in.ParentPID(held.Identity.Tray.PID)
	if err != nil || parent != record.PID {
		return fmt.Errorf("UPGRADE_GUI_IDENTITY_AMBIGUOUS: tray parent changed: %v", err)
	}
	if _, err := heldUpgradeGUIIdentity(held.Tray, held.Identity.Tray.PID, held.Identity.Target, held.Identity.Tray.StartedAt, in.CurrentIdentity); err != nil {
		return err
	}
	if held.ownership == upgradeGUICommittedAdopted {
		for _, pid := range []int{record.PID, held.Identity.Tray.PID} {
			sameUser, err := in.SIDMatches(pid)
			if err != nil || !sameUser {
				return fmt.Errorf("committed adopted GUI/tray user changed: %v", err)
			}
		}
	}
	return recheckUpgradeGUISupervisorAndInputs(ctx, held, true)
}

func recheckUpgradeGUIAfterExit(ctx context.Context, held *upgradeGUIHeldTopology) error {
	if err := recheckUpgradeGUIAndTrayAbsent(ctx, held); err != nil {
		return err
	}
	if held.Identity.SupervisorInAnyJob && held.ownership != upgradeGUICommittedAdopted {
		return nil
	}
	return recheckUpgradeGUISupervisorAndInputs(ctx, held, false)
}

func recheckUpgradeGUIAndTrayAbsent(ctx context.Context, held *upgradeGUIHeldTopology) error {
	if held == nil || !held.inputs.complete() {
		return errors.New("UPGRADE_GUI_IDENTITY_AMBIGUOUS: incomplete held-topology recheck inputs")
	}
	in := held.inputs
	guis, all, err := in.listGUIAndTrayCandidates(ctx, held.Identity.Target)
	if err != nil || len(guis) != 0 {
		if err != nil {
			return fmt.Errorf("UPGRADE_GUI_RELAUNCH_RACE: GUI process remains count=%d error=%w", len(guis), err)
		}
		return fmt.Errorf("UPGRADE_GUI_RELAUNCH_RACE: GUI process remains count=%d error=%v", len(guis), err)
	}
	for _, p := range all {
		if supervisorCommandLineSubcommand(p.Cmdline) != "tray" {
			continue
		}
		id, idErr := in.CurrentIdentity(p.PID)
		if idErr != nil {
			return fmt.Errorf("UPGRADE_GUI_RELAUNCH_RACE: tray identity uncertain: %w", idErr)
		}
		if samePath(id.ExecutablePath, held.Identity.Target) {
			return errors.New("UPGRADE_GUI_RELAUNCH_RACE: target tray process remains")
		}
	}
	return ctx.Err()
}

func reserveUpgradeGUIOwnerPath(observedPath string) (gui.OwnedSingleInstanceLease, error) {
	path, err := gui.PidportPath()
	if err != nil {
		return nil, err
	}
	if !samePath(path, observedPath) {
		return nil, errors.New("UPGRADE_GUI_LOCK_PATH_MISMATCH: reservation path differs from incumbent owner path")
	}
	return gui.AcquireSingleInstanceLockOnlyAt(path)
}

func exitAndReserveUpgradeGUIWithStage(ctx context.Context, stateDir, target string, emitExitRequested func() error) (gui.OwnedSingleInstanceLease, error) {
	return exitAndReserveUpgradeGUIWithOriginalRuntime(ctx, stateDir, target, nil, emitExitRequested, nil)
}

func exitAndReserveUpgradeGUIWithOriginalRuntime(ctx context.Context, stateDir, target string, prior *binaryadmission.WindowsCanonicalEntryPriorRuntimeV1, emitExitRequested func() error, reserved *upgradeGUIReservedOwner) (gui.OwnedSingleInstanceLease, error) {
	return exitAndReserveUpgradeGUIWithOps(ctx, stateDir, target, upgradeGUIExitOps{
		Observe: func(ctx context.Context, stateDir, target string) (*upgradeGUIHeldTopology, error) {
			held, err := observeUpgradeGUIHeldTopology(ctx, stateDir, target)
			if held != nil {
				held.PriorRuntime = prior
			}
			return held, err
		},
		PreExitCheck:    recheckUpgradeGUIBeforeExit,
		OnExitRequested: emitExitRequested,
		Reserve:         reserveUpgradeGUIOwnerPath,
		PostExitCheck: func(ctx context.Context, held *upgradeGUIHeldTopology) error {
			if err := recheckUpgradeGUIAfterExit(ctx, held); err != nil {
				return err
			}
			if reserved != nil {
				*reserved = upgradeGUIReservedOwner{pidportPath: held.PidportPath, generation: held.OwnerRecord.Generation}
			}
			return nil
		},
	})
}

func exitAndReserveUpgradeGUIOwnedPair(ctx context.Context, held *upgradeGUIHeldTopology, txn *WindowsProductTxn, emitExitRequested func() error) (gui.OwnedSingleInstanceLease, error) {
	if held == nil || txn == nil || txn.prepared == nil || txn.prepared.journal.Phase != WindowsProductRecoveryGUIOwnedStopPending {
		return nil, errors.New("UPGRADE_GUI_PAIR_PREIMAGE_UNRECOVERABLE: durable pending Product transaction is missing")
	}
	return exitAndReserveUpgradeGUIWithOps(ctx, held.StateDir, held.Identity.Target, upgradeGUIExitOps{
		AllowPair: true,
		Observe:   func(context.Context, string, string) (*upgradeGUIHeldTopology, error) { return held, nil },
		PreExitCheck: func(ctx context.Context, held *upgradeGUIHeldTopology) error {
			return recheckUpgradeGUIBeforeExitWithBoundedJournal(ctx, held, &txn.prepared.journal, txn.prepared.journalAllowance, txn.journalReadEvidence)
		},
		OnExitRequested: emitExitRequested,
		Reserve:         reserveUpgradeGUIOwnerPath,
		PostExitCheck:   recheckUpgradeGUIAfterExit,
	})
}

// A failed release invalidates this observation even if another topology or
// a later probe would be healthy. The creator's actual close cause stays joined.
var errUpgradeGUIObservationRelease = errors.New("GUI observation generation release unconfirmed")

func upgradeGUIObservationCloseError(receiving *pendingRuntimeReceiving, closeErr error) error {
	if closeErr == nil {
		return nil
	}
	err := errors.Join(errUpgradeGUIObservationRelease, closeErr)
	if receiving != nil {
		return pendingRuntimeCloseError(nil, receiving, err)
	}
	return err
}

func (h *upgradeGUIHeldTopology) Close() error {
	if h == nil {
		return nil
	}
	var errs []error
	if h.GUI != nil {
		errs = append(errs, h.GUI.Close())
	}
	if h.Tray != nil {
		errs = append(errs, h.Tray.Close())
	}
	if h.Supervisor != nil {
		errs = append(errs, h.Supervisor.Close())
	}
	return upgradeGUIObservationCloseError(h.inputs.PendingRuntime, errors.Join(errs...))
}

type upgradeGUIExitOps struct {
	AllowPair       bool
	Observe         func(context.Context, string, string) (*upgradeGUIHeldTopology, error)
	PreExitCheck    func(context.Context, *upgradeGUIHeldTopology) error
	OnExitRequested func() error
	Reserve         func(string) (gui.OwnedSingleInstanceLease, error)
	PostExitCheck   func(context.Context, *upgradeGUIHeldTopology) error
}

func resolveUpgradeGUIOwnerPath() (string, error) {
	if os.Getenv("MCPHUB_GUI_TEST_PIDPORT_DIR") != "" {
		return "", errors.New("UPGRADE_GUI_LOCK_PATH_MISMATCH: GUI pidport override cannot bind the installed owner")
	}
	path, err := gui.PidportPathNoCreate()
	if err != nil {
		return "", fmt.Errorf("UPGRADE_GUI_LOCK_PATH_MISMATCH: resolve incumbent GUI owner path: %w", err)
	}
	for _, leaf := range []string{filepath.Dir(path), path, path + ".lock"} {
		info, err := os.Lstat(leaf)
		if err != nil {
			return "", fmt.Errorf("UPGRADE_GUI_LOCK_PATH_MISMATCH: inspect GUI lease path: %w", err)
		}
		if (leaf == filepath.Dir(path) && !info.IsDir()) || (leaf != filepath.Dir(path) && !info.Mode().IsRegular()) || info.Mode()&os.ModeSymlink != 0 {
			return "", errors.New("UPGRADE_GUI_LOCK_PATH_MISMATCH: GUI lease path is not ordinary")
		}
		resolved, err := process.CanonicalizePathStrict(leaf)
		if err != nil || !samePath(resolved, leaf) {
			return "", fmt.Errorf("UPGRADE_GUI_LOCK_PATH_MISMATCH: GUI lease path reparse or resolution drift: %v", err)
		}
	}
	return path, nil
}

func exitAndReserveUpgradeGUIWithOps(ctx context.Context, stateDir, target string, ops upgradeGUIExitOps) (lease gui.OwnedSingleInstanceLease, retErr error) {
	if ctx == nil || ops.Observe == nil || ops.PreExitCheck == nil || ops.Reserve == nil || ops.PostExitCheck == nil {
		return nil, errors.New("UPGRADE_GUI_IDENTITY_AMBIGUOUS: exit observation dependencies are incomplete")
	}
	held, err := ops.Observe(ctx, stateDir, target)
	if err != nil {
		if held != nil {
			err = errors.Join(err, held.Close())
		}
		return nil, err
	}
	if held == nil {
		return nil, errors.New("UPGRADE_GUI_IDENTITY_AMBIGUOUS: no held topology returned")
	}
	defer func() { retErr = errors.Join(retErr, held.Close()) }()
	if held.ownership == upgradeGUICommittedAdopted {
		return nil, errors.New("committed adopted GUI requires a dedicated recovery exit")
	}
	validate := validateUpgradeGUIIdentitySnapshot
	if ops.AllowPair {
		validate = validateUpgradeGUIOwnedPairIdentitySnapshot
	}
	return exitAndReserveHeldUpgradeGUI(ctx, held, validate, ops)
}

func exitAndReserveHeldUpgradeGUI(ctx context.Context, held *upgradeGUIHeldTopology, validate func(upgradeGUIIdentitySnapshot) error, ops upgradeGUIExitOps) (gui.OwnedSingleInstanceLease, error) {
	if held.GUI == nil || held.Tray == nil || held.Supervisor == nil || held.GUI.PID() != held.Identity.GUI.PID || held.Tray.PID() != held.Identity.Tray.PID {
		return nil, errors.New("UPGRADE_GUI_IDENTITY_AMBIGUOUS: held process generations differ from admission")
	}
	if err := validate(held.Identity); err != nil {
		return nil, err
	}
	if err := ops.PreExitCheck(ctx, held); err != nil {
		return nil, fmt.Errorf("UPGRADE_GUI_IDENTITY_AMBIGUOUS: pre-exit generation drift: %w", err)
	}
	if held.PriorRuntime != nil {
		if err := verifyUpgradePriorRuntimeTopology(ctx, held.PriorRuntime, held); err != nil {
			return nil, err
		}
	}
	if ops.OnExitRequested != nil {
		if err := ops.OnExitRequested(); err != nil {
			return nil, fmt.Errorf("UPGRADE_GUI_EXIT_UNCONFIRMED: report force-exit stage before termination: %w", err)
		}
	}
	if committed, err := held.GUI.Terminate(); err != nil {
		return nil, fmt.Errorf("UPGRADE_GUI_EXIT_UNCONFIRMED: GUI termination committed=%v: %w", committed, err)
	}
	if err := settleUpgradeTrayExit(ctx, held.Tray); err != nil {
		return nil, fmt.Errorf("UPGRADE_GUI_EXIT_UNCONFIRMED: %w", err)
	}
	lease, err := ops.Reserve(held.PidportPath)
	if err != nil {
		if lease != nil {
			if releaseErr := lease.ReleaseErr(); releaseErr != nil {
				err = errors.Join(err, fmt.Errorf("UPGRADE_GUI_LEASE_RELEASE_UNCONFIRMED: tentative reservation release: %w", releaseErr))
			}
		}
		return nil, fmt.Errorf("UPGRADE_GUI_RELAUNCH_RACE: reserve incumbent GUI lease: %w", err)
	}
	if lease == nil {
		return nil, errors.New("UPGRADE_GUI_RESERVATION_HELD: GUI lease was not returned")
	}
	if err := ops.PostExitCheck(ctx, held); err != nil {
		return lease, fmt.Errorf("UPGRADE_GUI_IDENTITY_AMBIGUOUS: post-exit generation drift: %w", err)
	}
	return lease, nil
}

func validateUpgradeGUIIdentitySnapshot(s upgradeGUIIdentitySnapshot) error {
	if err := validateOlderUpgradeGUISupervisor(s); err != nil {
		return err
	}
	if s.SupervisorInAnyJob {
		return errors.New("UPGRADE_GUI_SUPERVISOR_INDEPENDENCE_UNPROVEN: supervisor belongs to a Windows Job")
	}
	return nil
}

func validateCommittedAdoptedIdentity(s upgradeGUIIdentitySnapshot) error {
	if err := validateOlderUpgradeGUISupervisor(s); err != nil {
		return err
	}
	parent := s.Supervisor.ParentPID
	if !s.SupervisorInAnyJob || parent <= 0 || parent == s.GUI.PID || parent == s.Tray.PID || parent == s.Supervisor.PID {
		return errors.New("committed adopted supervisor requires an observed non-GUI parent and Windows Job membership")
	}
	return nil
}

func validateOlderUpgradeGUISupervisor(s upgradeGUIIdentitySnapshot) error {
	invalid := func(reason string) error { return fmt.Errorf("UPGRADE_GUI_IDENTITY_AMBIGUOUS: %s", reason) }
	if s.Target == "" || s.GUI.PID <= 0 || s.Tray.PID <= 0 || s.Supervisor.PID <= 0 ||
		s.GUI.PID == s.Tray.PID || s.GUI.PID == s.Supervisor.PID || s.Tray.PID == s.Supervisor.PID {
		return invalid("target or process generations overlap")
	}
	if !s.GUI.SameUser || !s.Tray.SameUser || !s.Supervisor.SameUser ||
		(s.GUI.Role != "gui" && s.GUI.Role != "") || s.Tray.Role != "tray" || s.Supervisor.Role != "supervise" ||
		!samePath(s.GUI.Image, s.Target) || !samePath(s.Tray.Image, s.Target) || !samePath(s.Supervisor.Image, s.Target) {
		return invalid("process role, owner, or image differs")
	}
	if s.GUI.StartedAt.IsZero() || s.Tray.StartedAt.IsZero() || s.Supervisor.StartedAt.IsZero() ||
		!s.Supervisor.StartedAt.Before(s.GUI.StartedAt) || s.Tray.StartedAt.Before(s.GUI.StartedAt) || s.Tray.ParentPID != s.GUI.PID {
		return invalid("process chronology or tray parent differs")
	}
	return nil
}

func validateUpgradeGUIOwnedPairIdentitySnapshot(s upgradeGUIIdentitySnapshot) error {
	invalid := func(reason string) error { return fmt.Errorf("UPGRADE_GUI_PAIR_TOPOLOGY_UNPROVEN: %s", reason) }
	if s.Target == "" || s.GUI.PID <= 0 || s.Tray.PID <= 0 || s.Supervisor.PID <= 0 ||
		s.GUI.PID == s.Tray.PID || s.GUI.PID == s.Supervisor.PID || s.Tray.PID == s.Supervisor.PID {
		return invalid("target or process generations overlap")
	}
	if !s.GUI.SameUser || !s.Tray.SameUser || !s.Supervisor.SameUser ||
		(s.GUI.Role != "gui" && s.GUI.Role != "") || s.Tray.Role != "tray" || s.Supervisor.Role != "supervise" ||
		!samePath(s.GUI.Image, s.Target) || !samePath(s.Tray.Image, s.Target) || !samePath(s.Supervisor.Image, s.Target) {
		return invalid("process role, owner, or image differs")
	}
	if s.GUI.StartedAt.IsZero() || s.Tray.StartedAt.IsZero() || s.Supervisor.StartedAt.IsZero() ||
		!s.GUI.StartedAt.Before(s.Supervisor.StartedAt) || s.Tray.StartedAt.Before(s.GUI.StartedAt) ||
		s.Tray.ParentPID != s.GUI.PID || s.Supervisor.ParentPID != s.GUI.PID || !s.SupervisorInAnyJob {
		return invalid("GUI child chronology, parent, or Job membership differs")
	}
	return nil
}

func prepareUpgradeGUIOwnedPairTransaction(txn *WindowsProductTxn, held *upgradeGUIHeldTopology) error {
	if txn == nil || held == nil || txn.prepared != nil || txn.Opts.Mode != WindowsProductPairModeUpgrade {
		return errors.New("UPGRADE_GUI_PAIR_PREIMAGE_UNRECOVERABLE: Product transaction or held pair is unavailable")
	}
	priorTarget := txn.Opts.ProductPath
	if txn.Opts.EntryBundle != nil {
		if txn.Opts.EntrySet != nil || txn.Opts.EntryBundle.prior == nil {
			return errors.New("UPGRADE_GUI_PAIR_PREIMAGE_UNRECOVERABLE: current original prior owner is unavailable or mixed")
		}
		priorRuntime, err := txn.Opts.EntryBundle.prior.RuntimeProduct(txn.Opts.Context)
		if err != nil || priorRuntime == nil {
			return errors.Join(err, errors.New("UPGRADE_GUI_PAIR_PREIMAGE_UNRECOVERABLE: current original prior runtime is unavailable"))
		}
		if err := priorRuntime.ValidateOriginal(txn.Opts.Context); err != nil {
			return err
		}
		priorTarget = priorRuntime.Artifact().Path
	} else if txn.Opts.EntrySet != nil {
		if txn.Opts.EntrySet.prior == nil {
			return errors.New("UPGRADE_GUI_PAIR_PREIMAGE_UNRECOVERABLE: original prior entry-set owner is unavailable")
		}
		priorRuntime, err := txn.Opts.EntrySet.prior.RuntimeProduct(txn.Opts.Context)
		if err != nil {
			return fmt.Errorf("UPGRADE_GUI_PAIR_PREIMAGE_UNRECOVERABLE: original prior runtime: %w", err)
		}
		if priorRuntime == nil {
			return errors.New("UPGRADE_GUI_PAIR_PREIMAGE_UNRECOVERABLE: original prior runtime is absent")
		}
		priorTarget = priorRuntime.Artifact().Path
	}
	if !samePath(priorTarget, held.Identity.Target) {
		return errors.New("UPGRADE_GUI_PAIR_PREIMAGE_UNRECOVERABLE: Product transaction or held pair is unavailable")
	}
	if err := validateUpgradeGUIOwnedPairIdentitySnapshot(held.Identity); err != nil {
		return err
	}
	ports, err := projectPriorPortOwners(held.FrozenPorts, held.PortOwners, held.Identity.Supervisor.PID)
	if err != nil {
		return err
	}
	txn.Opts.FrozenPorts = append([]windowsProductIntentPortV1(nil), held.FrozenPorts...)
	txn.Opts.PreSettlement = &windowsProductQuiescenceObservationV1{
		Supervisor: windowsProductSupervisorSettlementV1{State: windowsProductSupervisorGracefullySettled,
			Generation: &windowsProductSupervisorGenerationV1{PID: held.Identity.Supervisor.PID, StartedAt: held.SupervisorOwner.StartedAt, IPCRequestVersion: 0}},
		Ports: ports, GUIOwner: windowsProductGUIOwnerConfirmedPresent,
	}
	if err := txn.Prepare(); err != nil {
		return fmt.Errorf("UPGRADE_GUI_PAIR_PREIMAGE_UNRECOVERABLE: %w", err)
	}
	return nil
}

func validateUpgradeGUIOwnedPriorHealth(journal windowsProductRecoveryJournalV3, held *upgradeGUIHeldTopology) error {
	if held == nil || held.Identity.GUI.PID <= 0 || held.Identity.Tray.PID <= 0 || held.Identity.Supervisor.PID <= 0 ||
		journal.PreSettlement == nil || journal.PreSettlement.GUIOwner != windowsProductGUIOwnerConfirmedPresent ||
		len(journal.FrozenPorts) != len(held.FrozenPorts) || len(journal.FrozenPorts) != len(held.PortOwners) ||
		len(journal.FrozenPorts) != len(journal.PreSettlement.Ports) || len(journal.Tasks.Backups) != len(held.TaskActions) {
		return errors.New("UPGRADE_GUI_PAIR_RECOVERY_UNCONFIRMED: GUI, task, or fleet population differs")
	}
	if err := validateGUIOwnedIndependentFleet(journal, held.FrozenPorts, held.PortOwners, held.Identity.Supervisor.PID); err != nil {
		return fmt.Errorf("UPGRADE_GUI_PAIR_RECOVERY_UNCONFIRMED: %w", err)
	}
	return validateGUIOwnedPriorTasks(journal, held.TaskActions)
}

func validateGUIOwnedPriorTasks(journal windowsProductRecoveryJournalV3, actions []upgradeGUITaskAction) error {
	if len(journal.Tasks.Backups) != len(actions) {
		return errors.New("UPGRADE_GUI_PAIR_RECOVERY_UNCONFIRMED: task population differs")
	}
	backups := make(map[string]string, len(journal.Tasks.Backups))
	for _, backup := range journal.Tasks.Backups {
		if _, exists := backups[backup.TaskName]; exists {
			return errors.New("UPGRADE_GUI_PAIR_RECOVERY_UNCONFIRMED: duplicate frozen task")
		}
		backups[backup.TaskName] = backup.SHA256
	}
	for _, action := range actions {
		want, exists := backups[action.Name]
		if !exists || want != hex.EncodeToString(action.XMLSHA256[:]) {
			return errors.New("UPGRADE_GUI_PAIR_RECOVERY_UNCONFIRMED: exact task XML differs")
		}
		delete(backups, action.Name)
	}
	if len(backups) != 0 {
		return errors.New("UPGRADE_GUI_PAIR_RECOVERY_UNCONFIRMED: frozen task missing")
	}
	return nil
}

func projectPriorPortOwners(intents []windowsProductIntentPortV1, owners []upgradeGUIPortOwner, supervisorPID int) ([]windowsProductPortSettlementV1, error) {
	if len(intents) != len(owners) {
		return nil, errors.New("UPGRADE_GUI_PAIR_TOPOLOGY_UNPROVEN: frozen intent and listener populations differ")
	}
	ports := make([]windowsProductPortSettlementV1, 0, len(intents))
	for i, frozen := range intents {
		owner := owners[i]
		if frozen.TaskName != owner.TaskName || frozen.Port != owner.Port || frozen.Port <= 0 || frozen.ArgvSHA256 == "" {
			return nil, errors.New("UPGRADE_GUI_PAIR_TOPOLOGY_UNPROVEN: frozen intent/listener identity differs")
		}
		row := windowsProductPortSettlementV1{TaskName: frozen.TaskName, Port: frozen.Port, PreState: windowsProductPortUnbound}
		if owner.PID != 0 {
			if owner.ParentPID != supervisorPID || owner.StartedAt.IsZero() || owner.ArgvSHA256 != frozen.ArgvSHA256 {
				return nil, errors.New("UPGRADE_GUI_PAIR_TOPOLOGY_UNPROVEN: running daemon owner proof differs")
			}
			row.PreState, row.PrePID = windowsProductPortCanonicalOwned, owner.PID
		}
		ports = append(ports, row)
	}
	return ports, nil
}

func validateGUIOwnedIndependentFleet(journal windowsProductRecoveryJournalV3, observed []windowsProductIntentPortV1, owners []upgradeGUIPortOwner, supervisorPID int) error {
	if journal.PreSettlement == nil || supervisorPID <= 0 || len(journal.FrozenPorts) != len(observed) ||
		len(observed) != len(owners) || len(observed) != len(journal.PreSettlement.Ports) {
		return errors.New("frozen independent fleet population differs")
	}
	pre := make(map[string]windowsProductPortSettlementV1, len(journal.PreSettlement.Ports))
	for _, row := range journal.PreSettlement.Ports {
		key := fmt.Sprintf("%s\x00%d", row.TaskName, row.Port)
		if _, exists := pre[key]; exists {
			return errors.New("duplicate frozen prior port")
		}
		pre[key] = row
	}
	want := make(map[string]api.SupervisorFrozenPort, len(journal.FrozenPorts))
	for _, row := range journal.FrozenPorts {
		key := fmt.Sprintf("%s\x00%d", row.TaskName, row.Port)
		if _, exists := want[key]; exists {
			return errors.New("duplicate frozen intent port")
		}
		want[key] = row
	}
	for i, row := range observed {
		key := fmt.Sprintf("%s\x00%d", row.TaskName, row.Port)
		frozen, found := want[key]
		prior, present := pre[key]
		owner := owners[i]
		if !found || !present || frozen.ArgvSHA256 != row.ArgvSHA256 || owner.TaskName != row.TaskName || owner.Port != row.Port {
			return errors.New("frozen independent fleet identity differs")
		}
		switch prior.PreState {
		case windowsProductPortCanonicalOwned:
			if prior.PrePID <= 0 || owner.PID <= 0 || owner.ParentPID != supervisorPID || owner.ArgvSHA256 != frozen.ArgvSHA256 {
				return errors.New("prior running daemon is not independently owned")
			}
		case windowsProductPortUnbound:
			if prior.PrePID != 0 || owner.PID != 0 {
				return errors.New("intentionally stopped daemon became bound")
			}
		default:
			return errors.New("unsupported prior daemon port state")
		}
		delete(want, key)
		delete(pre, key)
	}
	if len(want) != 0 || len(pre) != 0 {
		return errors.New("frozen independent fleet row missing")
	}
	return nil
}

type guiOwnedPriorSupervisorState string

const (
	guiOwnedPriorSupervisorSame                 guiOwnedPriorSupervisorState = "same"
	guiOwnedPriorSupervisorAbsent               guiOwnedPriorSupervisorState = "absent"
	guiOwnedPriorSupervisorRecoveredIndependent guiOwnedPriorSupervisorState = "recovered-independent"
)

type guiOwnedPriorReservationOps struct {
	ProveNoGUIOrTray func(context.Context) error
	AcquireExact     func() (gui.OwnedSingleInstanceLease, error)
}

func acquireGUIOwnedPriorReservation(ctx context.Context, owned gui.OwnedSingleInstanceLease, ops guiOwnedPriorReservationOps) (gui.OwnedSingleInstanceLease, error) {
	if ctx == nil || ops.ProveNoGUIOrTray == nil || ops.AcquireExact == nil {
		return nil, fmt.Errorf("%w: GUI absence/reservation owner is incomplete", ErrWindowsProductRecoveryPending)
	}
	if err := ops.ProveNoGUIOrTray(ctx); err != nil {
		return nil, &upgradeGUIPriorSettlementError{operation: upgradeGUIPriorReservation, reservationStep: upgradeGUIReservationFirstAbsence,
			cause:              fmt.Errorf("%w: exact GUI/tray absence unproven: %w", ErrWindowsProductRecoveryPending, err),
			reservationAbsence: err}
	}
	if owned != nil {
		return owned, nil
	}
	lease, err := ops.AcquireExact()
	if err != nil || lease == nil {
		return nil, &upgradeGUIPriorSettlementError{operation: upgradeGUIPriorReservation, reservationStep: upgradeGUIReservationAcquireExact,
			cause: errors.Join(fmt.Errorf("%w: exact GUI reservation unavailable", ErrWindowsProductRecoveryPending), err)}
	}
	if err := ops.ProveNoGUIOrTray(ctx); err != nil {
		releaseErr := lease.ReleaseErr()
		return nil, &upgradeGUIPriorSettlementError{operation: upgradeGUIPriorReservation, reservationStep: upgradeGUIReservationSecondAbsence,
			cause:              errors.Join(fmt.Errorf("%w: GUI/tray appeared during reservation: %w", ErrWindowsProductRecoveryPending, err), releaseErr),
			reservationAbsence: err,
			reservationRelease: releaseErr}
	}
	return lease, nil
}

// The GUI record owns state interpretation; this existing consumer operation
// owns only the original active endpoint observation after GUI/tray absence.
func proveUpgradeGUIOwnerEndpointAbsent(ctx context.Context, record gui.GUIOwnerRecord, observe func(context.Context, int) (int, bool, error)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	port, terminal, err := record.ReservationEndpoint()
	if err != nil {
		return err
	}
	if terminal {
		return nil
	}
	pid, bound, err := observe(ctx, port)
	if err != nil {
		return err
	}
	if bound {
		return fmt.Errorf("GUI listener port remains bound by PID %d", pid)
	}
	return nil
}

func readbackGUIOwnedPriorProduct(journal windowsProductRecoveryJournalV3) error {
	return readbackGUIOwnedPriorWithOriginal(context.Background(), journal, nil)
}

func readbackGUIOwnedPriorWithOriginal(ctx context.Context, journal windowsProductRecoveryJournalV3, original *binaryadmission.WindowsCanonicalEntryPriorRuntimeV1) error {
	priorPath, priorSHA, priorPresent, err := windowsProductRecoveryPriorRuntime(journal)
	if err != nil {
		return err
	}
	type priorArtifact struct {
		path  string
		prior windowsProductPreimageV1
	}
	artifacts := []priorArtifact{
		{journal.LegacyWindowless.Target, windowsProductPreimageV1{Present: journal.LegacyWindowless.PriorPresent, SHA256: journal.LegacyWindowless.PriorSHA256}},
	}
	if hasCanonicalEntryArm(journal) {
		if original == nil {
			return errors.New("original native GUI prior runtime is required for new-arm readback")
		}
		if err := original.ValidateOriginal(ctx); err != nil {
			return err
		}
		artifact := original.Artifact()
		if !priorPresent || !samePath(artifact.Path, priorPath) || artifact.SHA256 != priorSHA {
			return errors.New("native GUI prior runtime differs from journal-bound prior projection")
		}
	} else {
		artifacts = append([]priorArtifact{{priorPath, windowsProductPreimageV1{Present: priorPresent, SHA256: priorSHA}}}, artifacts...)
	}
	for _, artifact := range artifacts {
		if !cleanAbsolutePath(artifact.path) {
			return errors.New("UPGRADE_GUI_PAIR_RECOVERY_UNCONFIRMED: prior Product path is invalid")
		}
		snapshot, err := snapshotProductPairFile(artifact.path)
		if err != nil || windowsProductPreimage(snapshot) != artifact.prior {
			return fmt.Errorf("UPGRADE_GUI_PAIR_RECOVERY_UNCONFIRMED: prior Product preimage changed at %s: %v", artifact.path, err)
		}
	}
	for _, receipt := range []windowsProductPairRecoveryReceipt{journal.Receipts.V3, journal.Receipts.V2} {
		if !cleanAbsolutePath(receipt.Path) {
			return errors.New("UPGRADE_GUI_PAIR_RECOVERY_UNCONFIRMED: prior receipt path is invalid")
		}
		raw, err := os.ReadFile(receipt.Path)
		if errors.Is(err, os.ErrNotExist) && !receipt.PriorPresent {
			continue
		}
		if err != nil || !receipt.PriorPresent || !bytes.Equal(raw, receipt.PriorBytes) {
			return fmt.Errorf("UPGRADE_GUI_PAIR_RECOVERY_UNCONFIRMED: prior receipt changed at %s: %v", receipt.Path, err)
		}
	}
	return nil
}

type guiOwnedPriorRecoveryOps struct {
	Readback            func(windowsProductRecoveryJournalV3) error
	ObserveHealthy      func(context.Context, windowsProductRecoveryJournalV3) error
	Reservation         func(context.Context) (gui.OwnedSingleInstanceLease, error)
	SupervisorState     func(context.Context, windowsProductRecoveryJournalV3) (guiOwnedPriorSupervisorState, error)
	SettleSame          func(context.Context, windowsProductRecoveryJournalV3) error
	ProveAbsent         func(context.Context, windowsProductRecoveryJournalV3) error
	StartSupervisor     func() (SupervisorLaunch, error)
	SupervisorExpected  SupervisorControlExpectation
	WaitSupervisorReady func(context.Context) error
	ProveIndependent    func(context.Context, windowsProductRecoveryJournalV3) error
	StartGUI            func() error
	PollInterval        time.Duration
}

type upgradeGUIPriorOperation string

const (
	upgradeGUIPriorInput              upgradeGUIPriorOperation = "INPUT"
	upgradeGUIPriorReadback           upgradeGUIPriorOperation = "READBACK"
	upgradeGUIPriorReservation        upgradeGUIPriorOperation = "RESERVATION"
	upgradeGUIPriorSupervisorState    upgradeGUIPriorOperation = "SUPERVISOR_STATE"
	upgradeGUIPriorSettleSame         upgradeGUIPriorOperation = "SETTLE_SAME"
	upgradeGUIPriorAbsence            upgradeGUIPriorOperation = "ABSENCE"
	upgradeGUIPriorSupervisorStart    upgradeGUIPriorOperation = "SUPERVISOR_START"
	upgradeGUIPriorControl            upgradeGUIPriorOperation = "CONTROL"
	upgradeGUIPriorReadiness          upgradeGUIPriorOperation = "READINESS"
	upgradeGUIPriorIndependentFleet   upgradeGUIPriorOperation = "INDEPENDENT_FLEET"
	upgradeGUIPriorReservationRelease upgradeGUIPriorOperation = "RESERVATION_RELEASE"
	upgradeGUIPriorGUIStart           upgradeGUIPriorOperation = "GUI_START"
	upgradeGUIPriorFinalReadback      upgradeGUIPriorOperation = "FINAL_READBACK"
	upgradeGUIPriorFinalHealth        upgradeGUIPriorOperation = "FINAL_HEALTH"
	upgradeGUIPriorHandoff            upgradeGUIPriorOperation = "HANDOFF"
)

func isUpgradeGUIPriorOperation(operation upgradeGUIPriorOperation) bool {
	switch operation {
	case upgradeGUIPriorInput, upgradeGUIPriorReadback, upgradeGUIPriorReservation,
		upgradeGUIPriorSupervisorState, upgradeGUIPriorSettleSame, upgradeGUIPriorAbsence,
		upgradeGUIPriorSupervisorStart, upgradeGUIPriorControl, upgradeGUIPriorReadiness,
		upgradeGUIPriorIndependentFleet, upgradeGUIPriorReservationRelease, upgradeGUIPriorGUIStart,
		upgradeGUIPriorFinalReadback, upgradeGUIPriorFinalHealth, upgradeGUIPriorHandoff:
		return true
	default:
		return false
	}
}

type upgradeGUIPriorReservationStep string

const (
	upgradeGUIReservationFirstAbsence  upgradeGUIPriorReservationStep = "FIRST_ABSENCE"
	upgradeGUIReservationAcquireExact  upgradeGUIPriorReservationStep = "ACQUIRE_EXACT"
	upgradeGUIReservationSecondAbsence upgradeGUIPriorReservationStep = "SECOND_ABSENCE"
)

func isUpgradeGUIPriorReservationStep(step upgradeGUIPriorReservationStep) bool {
	switch step {
	case upgradeGUIReservationFirstAbsence, upgradeGUIReservationAcquireExact, upgradeGUIReservationSecondAbsence:
		return true
	default:
		return false
	}
}

// The terminal chain keeps its primary and cleanup ordering. Health observations
// are prerequisites retained only when the fallback ultimately fails.
type upgradeGUIPriorSettlementError struct {
	reservationStep           upgradeGUIPriorReservationStep
	reservationAbsence        error
	reservationRelease        error
	operation                 upgradeGUIPriorOperation
	cause                     error
	initialHealth, lastHealth error
}

func (*upgradeGUIPriorSettlementError) Error() string {
	return "E_WINDOWS_PRODUCT_RECOVERY_PENDING: prior GUI settlement unconfirmed"
}
func (upgradeGUIPriorSettlementError) String() string {
	return "prior GUI settlement diagnostic (private)"
}
func (e upgradeGUIPriorSettlementError) GoString() string { return e.String() }
func (e *upgradeGUIPriorSettlementError) Unwrap() []error {
	if e == nil {
		return nil
	}
	return []error{e.cause, e.initialHealth, e.lastHealth}
}

func recoverGUIOwnedPriorSettlementWithOps(ctx context.Context, journal windowsProductRecoveryJournalV3, ops guiOwnedPriorRecoveryOps) (retErr error) {
	operation := upgradeGUIPriorInput
	var initialHealth, lastHealth error
	defer func() {
		if retErr != nil {
			diagnostic := &upgradeGUIPriorSettlementError{operation: operation, cause: retErr, initialHealth: initialHealth, lastHealth: lastHealth}
			var reservation *upgradeGUIPriorSettlementError
			if operation == upgradeGUIPriorReservation && errors.As(retErr, &reservation) && reservation.operation == upgradeGUIPriorReservation {
				diagnostic.reservationStep = reservation.reservationStep
				diagnostic.reservationAbsence = reservation.reservationAbsence
				diagnostic.reservationRelease = reservation.reservationRelease
			}
			retErr = diagnostic
		}
	}()
	if ctx == nil || journal.PreSettlement == nil || journal.PreSettlement.GUIOwner != windowsProductGUIOwnerConfirmedPresent ||
		ops.Readback == nil || ops.ObserveHealthy == nil || ops.Reservation == nil || ops.SupervisorState == nil ||
		ops.SettleSame == nil || ops.ProveAbsent == nil || ops.StartSupervisor == nil ||
		ops.WaitSupervisorReady == nil || ops.ProveIndependent == nil || ops.StartGUI == nil {
		return fmt.Errorf("%w: GUI-owned prior recovery inputs are incomplete", ErrWindowsProductRecoveryPending)
	}
	operation = upgradeGUIPriorReadback
	if err := ops.Readback(journal); err != nil {
		return fmt.Errorf("%w: prior Product or receipt readback: %w", ErrWindowsProductRecoveryPending, err)
	}
	initialHealth = ops.ObserveHealthy(ctx, journal)
	if initialHealth == nil {
		return nil
	}
	if pendingRuntimeStopsRecovery(initialHealth) {
		return initialHealth
	}
	operation = upgradeGUIPriorReservation
	lease, err := ops.Reservation(ctx)
	if err != nil || lease == nil {
		return errors.Join(fmt.Errorf("%w: GUI absence/reservation unproven", ErrWindowsProductRecoveryPending), err)
	}
	released := false
	defer func() {
		if !released {
			retErr = errors.Join(retErr, lease.ReleaseErr())
		}
	}()
	operation = upgradeGUIPriorSupervisorState
	state, err := ops.SupervisorState(ctx, journal)
	if err != nil || (state != guiOwnedPriorSupervisorSame && state != guiOwnedPriorSupervisorAbsent && state != guiOwnedPriorSupervisorRecoveredIndependent) {
		return errors.Join(fmt.Errorf("%w: original supervisor state is ambiguous", ErrWindowsProductRecoveryPending), err)
	}
	var launch SupervisorLaunch
	var binding SupervisorControlBinding
	handedOff := false
	if state != guiOwnedPriorSupervisorRecoveredIndependent {
		if state == guiOwnedPriorSupervisorSame {
			operation = upgradeGUIPriorSettleSame
			if err := ops.SettleSame(ctx, journal); err != nil {
				return fmt.Errorf("%w: exact original supervisor reap unconfirmed: %w", ErrWindowsProductRecoveryPending, err)
			}
		}
		operation = upgradeGUIPriorAbsence
		if err := ops.ProveAbsent(ctx, journal); err != nil {
			return fmt.Errorf("%w: prior supervisor lock/ports remain: %w", ErrWindowsProductRecoveryPending, err)
		}
		operation = upgradeGUIPriorSupervisorStart
		launch, err = ops.StartSupervisor()
		if err != nil || launch == nil {
			return errors.Join(fmt.Errorf("%w: independent prior supervisor start unconfirmed: %w", ErrWindowsProductRecoveryPending, errors.Join(err, missingSupervisorLaunch(launch))), abortStartedSupervisor(launch))
		}
		defer func() {
			if !handedOff {
				retErr = errors.Join(retErr, abortStartedSupervisor(launch))
			}
		}()
		operation = upgradeGUIPriorControl
		binding, err = launch.BindControl(ctx, ops.SupervisorExpected)
		if err != nil {
			return fmt.Errorf("%w: prior supervisor control unconfirmed: %w", ErrWindowsProductRecoveryPending, err)
		}
		operation = upgradeGUIPriorReadiness
		if err := ops.WaitSupervisorReady(ctx); err != nil {
			return fmt.Errorf("%w: prior supervisor readiness unconfirmed: %w", ErrWindowsProductRecoveryPending, err)
		}
	}
	operation = upgradeGUIPriorIndependentFleet
	if err := ops.ProveIndependent(ctx, journal); err != nil {
		return fmt.Errorf("%w: independent prior fleet health unconfirmed: %w", ErrWindowsProductRecoveryPending, err)
	}
	operation = upgradeGUIPriorReservationRelease
	if err := lease.ReleaseErr(); err != nil {
		return fmt.Errorf("%w: release GUI reservation before canonical task: %w", ErrWindowsProductRecoveryPending, err)
	}
	released = true
	operation = upgradeGUIPriorGUIStart
	if err := ops.StartGUI(); err != nil {
		return fmt.Errorf("%w: start canonical GUI task: %w", ErrWindowsProductRecoveryPending, err)
	}
	interval := ops.PollInterval
	if interval <= 0 {
		interval = 200 * time.Millisecond
	}
	limit := ctx
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		limit, cancel = context.WithTimeout(ctx, defaultSupervisorLockReleaseTimeout)
		defer cancel()
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	var lastObservation error
	for {
		operation = upgradeGUIPriorFinalReadback
		if readbackErr := ops.Readback(journal); readbackErr == nil {
			operation = upgradeGUIPriorFinalHealth
			if healthErr := ops.ObserveHealthy(limit, journal); healthErr == nil {
				if launch != nil {
					operation = upgradeGUIPriorHandoff
					if err := launch.Handoff(limit, binding); err != nil {
						return fmt.Errorf("%w: prior supervisor managed handoff: %w", ErrWindowsProductRecoveryPending, err)
					}
					handedOff = true
				}
				return nil
			} else {
				lastHealth, lastObservation = healthErr, healthErr
				if pendingRuntimeStopsRecovery(healthErr) {
					return healthErr
				}
			}
		} else {
			lastObservation = readbackErr
			if pendingRuntimeStopsRecovery(readbackErr) {
				return readbackErr
			}
		}
		select {
		case <-limit.Done():
			return fmt.Errorf("%w: prior GUI/fleet readback remained unconfirmed: %w", ErrWindowsProductRecoveryPending, errors.Join(lastObservation, limit.Err()))
		case <-ticker.C:
		}
	}
}

func upgradeGUIPreparedStageReporter(w io.Writer, recorded *error) func() error {
	const message = "UPGRADE_GUI_PREPARED: Product, receipt and exact task XML snapshot plus V3 journal read back"
	return func() error {
		n, err := fmt.Fprintln(w, message)
		if err == nil && n != len(message)+1 {
			err = io.ErrShortWrite
		}
		if err != nil {
			*recorded = fmt.Errorf("UPGRADE_GUI_STAGE_OUTPUT_UNCONFIRMED: Product transaction will settle before reporting failure: %w", err)
		}
		return nil
	}
}

func writeUpgradeGUICompletion(w io.Writer, message string) error {
	n, err := fmt.Fprintln(w, message)
	if err == nil && n != len(message)+1 {
		err = io.ErrShortWrite
	}
	if err != nil {
		return fmt.Errorf("UPGRADE_GUI_COMPLETION_OUTPUT_UNCONFIRMED: Product state is settled; completion output failed: %w", err)
	}
	return nil
}

// runUpgradeGUIFencedPrelude is the no-journal window between one held Product
// fence and the unchanged transaction. The caller owns any returned GUI lease,
// including on a post-exit error, and releases it before releasing the fence.
func runUpgradeGUIFencedPrelude(ctx context.Context, fence *api.UpgradeFenceLease, stateDir, exe, target string, deps upgradeGUIFencedDeps) (gui.OwnedSingleInstanceLease, upgradeGUIProductOutcome, error) {
	if ctx == nil || fence == nil || deps.Classify == nil || deps.PublishCurrent == nil || deps.ExitAndReserve == nil {
		return nil, "", errors.New("UPGRADE_GUI_PRIOR_STATE_UNVERIFIABLE: incomplete fenced upgrade window")
	}
	checkJournals := func(afterExit bool) error {
		present, err := inspectWindowsProductRecoveryLeaves(stateDir)
		if err != nil {
			if afterExit {
				return fmt.Errorf("UPGRADE_GUI_JOURNAL_DRIFT_AFTER_EXIT: journal identity unknown after GUI exit: %w", err)
			}
			return fmt.Errorf("UPGRADE_GUI_PRIOR_STATE_UNVERIFIABLE: exact journal observation: %w", err)
		}
		if present {
			if afterExit {
				return errors.New("UPGRADE_GUI_JOURNAL_DRIFT_AFTER_EXIT: recovery journal appeared after GUI exit")
			}
			return errors.New("UPGRADE_GUI_PENDING_RECOVERY: exact Product recovery journal exists")
		}
		return nil
	}
	if err := checkJournals(false); err != nil {
		return nil, "", err
	}
	outcome, err := deps.Classify(stateDir, exe, target)
	if err != nil {
		return nil, "", err
	}
	if err := checkJournals(false); err != nil {
		return nil, "", err
	}
	if outcome == upgradeGUIAlreadyCurrent {
		matched, err := deps.PublishCurrent(stateDir, exe, target, WindowsProductPairModeUpgrade)
		if err != nil {
			return nil, "", fmt.Errorf("UPGRADE_GUI_PRIOR_STATE_UNVERIFIABLE: reconcile committed Product event: %w", err)
		}
		if !matched {
			return nil, "", errors.New("UPGRADE_GUI_PRIOR_STATE_UNVERIFIABLE: committed Product changed before event readback")
		}
		return nil, outcome, nil
	}
	if outcome != upgradeGUINewTransactionRequired {
		return nil, "", fmt.Errorf("UPGRADE_GUI_PRIOR_STATE_UNVERIFIABLE: unexpected Product outcome %q", outcome)
	}
	if deps.OnNewTransaction != nil {
		if err := deps.OnNewTransaction(); err != nil {
			return nil, "", fmt.Errorf("UPGRADE_GUI_PRIOR_STATE_UNVERIFIABLE: report new transaction before GUI exit: %w", err)
		}
	}
	lease, err := deps.ExitAndReserve(ctx, stateDir, target)
	if err != nil {
		return lease, "", err
	}
	if lease == nil {
		return nil, "", errors.New("UPGRADE_GUI_RESERVATION_HELD: no GUI absence lease was returned")
	}
	if err := checkJournals(true); err != nil {
		return lease, "", err
	}
	return lease, outcome, nil
}

var runInstallUpgradeWindowsFn = RunInstallUpgrade

// runV5UpgradeWindows wires cli.RunInstallUpgrade with the production
// rename-aside + IPC + supervisor-spawn callbacks. The caller already verified
// supervisor-intent.json is present (the routing branch's discriminator), so
// this path is the "v0.5.x → v0.5.x same-version upgrade" flow per spec
// §"Upgrade sequence".
func runV5UpgradeWindows(cmd *cobra.Command) error {
	return runV5UpgradeWindowsWithWindowsCanonicalEntryInput(cmd, windowsCanonicalEntryCommandInput{})
}

func runV5UpgradeWindowsWithWindowsCanonicalEntryInput(cmd *cobra.Command, input windowsCanonicalEntryCommandInput) error {
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("v0.5 upgrade: resolve executable: %w", err)
	}
	target, err := setupTargetPath()
	if err != nil {
		return fmt.Errorf("v0.5 upgrade: resolve canonical target: %w", err)
	}
	return runV5UpgradeWindowsWithPathsAndDepsAndInput(cmd, exe, target, upgradeGUIFencedDepsForCommand(cmd), input)
}

// runV5UpgradeWindowsWithPaths is the internal, hermetic entry point for the
// upgrade sequence. Production resolves exe and target through the canonical
// owners above; focused tests provide an admitted GUI PE and a temporary target
// so they can reach post-staging failure paths without touching the running
// test binary or the installed product.
func runV5UpgradeWindowsWithPaths(cmd *cobra.Command, exe, target string) error {
	return runV5UpgradeWindowsWithPathsAndDeps(cmd, exe, target, upgradeGUIFencedDepsForCommand(cmd))
}

func upgradeGUIFencedDepsForCommand(cmd *cobra.Command) upgradeGUIFencedDeps {
	return upgradeGUIFencedDeps{
		Classify:       inspectWindowsProductUpgradeReceipt,
		PublishCurrent: reconcileWindowsProductReceipt,
		OnNewTransaction: func() error {
			_, err := fmt.Fprintln(cmd.ErrOrStderr(), "UPGRADE_GUI_NEW_TRANSACTION_REQUIRED: requested candidate differs from verified installed Product")
			return err
		},
		ExitAndReserve: func(ctx context.Context, stateDir, target string) (gui.OwnedSingleInstanceLease, error) {
			return exitAndReserveUpgradeGUIWithStage(ctx, stateDir, target, func() error {
				_, err := fmt.Fprintln(cmd.ErrOrStderr(), "UPGRADE_GUI_EXIT_REQUESTED: force-exiting exact GUI/tray; unsaved GUI-only work may be lost")
				return err
			})
		},
		PreflightPair: preflightUpgradeSupervisor,
		ObservePair: func(ctx context.Context, stateDir, target string) (*upgradeGUIHeldTopology, error) {
			return observeUpgradeGUIOwnedPairHeldTopologyWithInputs(ctx, stateDir, target, productionUpgradeGUIObservationInputs())
		},
		ExitPair: func(ctx context.Context, held *upgradeGUIHeldTopology, txn *WindowsProductTxn) (gui.OwnedSingleInstanceLease, error) {
			return exitAndReserveUpgradeGUIOwnedPair(ctx, held, txn, func() error {
				_, err := fmt.Fprintln(cmd.ErrOrStderr(), "UPGRADE_GUI_EXIT_REQUESTED: force-exiting exact GUI/tray with durable GUI-owned fleet recovery pending")
				return err
			})
		},
		ObserveAfterPair: observeWindowsProductPairQuiescence,
		AfterCommitPair: func(journal windowsProductRecoveryJournalV3, release func() error) error {
			return restoreGUIOwnedForward(context.Background(), journal, release)
		},
	}
}

func runV5UpgradeWindowsWithPathsAndDeps(cmd *cobra.Command, exe, target string, guiDeps upgradeGUIFencedDeps) error {
	return runV5UpgradeWindowsWithPathsAndDepsAndInput(cmd, exe, target, guiDeps, windowsCanonicalEntryCommandInput{})
}

// Report completion only after the Product transaction has settled and the
// command has released both the GUI reservation and the outer upgrade fence.
func finishV5UpgradeWindowsCommand(cmd *cobra.Command, optIn bool, completionText string, retErr error, guiLease gui.OwnedSingleInstanceLease, fence *api.UpgradeFenceLease) error {
	if guiLease != nil {
		if releaseErr := guiLease.ReleaseErr(); releaseErr != nil {
			retErr = errors.Join(retErr, fmt.Errorf("UPGRADE_GUI_LEASE_RELEASE_UNCONFIRMED: %w", releaseErr))
		}
	}
	if fence == nil {
		// No outer reservation was acquired on this path.
	} else if optIn {
		if releaseErr := fence.Release(); releaseErr != nil {
			retErr = errors.Join(retErr, fmt.Errorf("UPGRADE_FENCE_RELEASE_UNCONFIRMED: %w", releaseErr))
		}
	} else if retErr != nil {
		api.ReleaseAndJoin(&retErr, fence.Release, "release upgrade transaction fence")
	} else if releaseErr := fence.Release(); releaseErr != nil {
		retErr = fmt.Errorf("v0.5 upgrade: release upgrade transaction fence: %w", releaseErr)
	}
	if retErr == nil && completionText != "" {
		if optIn {
			retErr = writeUpgradeGUICompletion(cmd.OutOrStdout(), completionText)
		} else {
			_, _ = fmt.Fprintln(cmd.OutOrStdout(), completionText)
		}
	}
	return retErr
}

// Only an ordinary current Product with the saved aggregate enabled needs
// the original namespace. No legacy retry is permitted after that selection.
func prepareWindowsProductUpgradeFence(current, guiRequested bool) (string, func(context.Context) (*api.UpgradeFenceLease, error), error) {
	resolve, acquire := api.DaemonStateDir, api.AcquireUpgradeFence
	eligible := current && !guiRequested
	var gate api.SavedHubEndpointGate
	if eligible {
		var err error
		gate, err = api.ReadSavedHubEndpointGate()
		if err != nil {
			return "", nil, fmt.Errorf("read saved hub endpoint gate: %w", err)
		}
		if gate.Enabled() {
			resolve, acquire = api.DaemonStateDirReadOnly, api.AcquireBoundUpgradeFence
		}
	}
	dir, err := resolve()
	if err != nil {
		return "", nil, fmt.Errorf("v0.5 upgrade: resolve state-dir: %w", err)
	}
	return dir, func(ctx context.Context) (*api.UpgradeFenceLease, error) {
		fence, err := acquire(ctx, dir)
		if err != nil {
			return nil, err
		}
		if eligible {
			after, err := api.ReadSavedHubEndpointGate()
			if err != nil || after != gate || ctx.Err() != nil {
				return nil, errors.Join(errors.New("saved hub endpoint gate unconfirmed after upgrade fence acquisition"), err, ctx.Err(), fence.Release())
			}
		}
		return fence, nil
	}, nil
}

func runV5UpgradeWindowsWithPathsAndDepsAndInput(cmd *cobra.Command, exe, target string, guiDeps upgradeGUIFencedDeps, input windowsCanonicalEntryCommandInput) (retErr error) {
	if input.bindingErr != nil {
		return input.bindingErr
	}
	if _, err := binaryadmission.NewWindowsCanonicalEntryBuildBindingV1(input.binding.BuildID(), input.binding.ExpectedCanonicalEntrySHA256(), input.binding.ReverseProjection()); err != nil {
		return err
	}
	current, err := windowsProductUsesCurrentRegistry()
	if err != nil {
		return err
	}
	allowance, err := resolveWindowsProductJournalAllowance()
	if err != nil {
		return err
	}
	evidence := &windowsProductJournalReadEvidence{}
	defer func() { retErr = withWindowsProductJournalEvidence(retErr, evidence) }()
	ctx := cmd.Context()
	if ctx == nil {
		ctx = context.Background()
	}
	optIn := upgradeGUIRequested(cmd)
	pairOptIn := upgradeGUIOwnedFleetStopRequested(cmd)
	if pairOptIn && !optIn {
		return errors.New("--stop-gui-owned-fleet-for-upgrade requires --terminate-gui-for-upgrade")
	}
	stateDir, acquireFence, err := prepareWindowsProductUpgradeFence(current, optIn)
	if err != nil {
		return err
	}
	if optIn && (guiDeps.Classify == nil || guiDeps.PublishCurrent == nil || guiDeps.OnNewTransaction == nil || guiDeps.ExitAndReserve == nil) {
		return errors.New("UPGRADE_GUI_PRIOR_STATE_UNVERIFIABLE: GUI upgrade dependencies are incomplete")
	}
	if pairOptIn && (guiDeps.PreflightPair == nil || guiDeps.ObservePair == nil || guiDeps.ExitPair == nil || guiDeps.ObserveAfterPair == nil || guiDeps.AfterCommitPair == nil) {
		return errors.New("UPGRADE_GUI_PAIR_TOPOLOGY_UNPROVEN: GUI-owned pair dependencies are incomplete")
	}
	fenceCtx := ctx
	if optIn {
		var cancel context.CancelFunc
		fenceCtx, cancel = context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
	}
	fence, err := acquireFence(fenceCtx)
	if err != nil {
		if optIn {
			if errors.Is(err, context.DeadlineExceeded) {
				return fmt.Errorf("UPGRADE_GUI_FENCE_TIMEOUT: %w", err)
			}
			return fmt.Errorf("UPGRADE_GUI_PRIOR_STATE_UNVERIFIABLE: acquire upgrade fence: %w", err)
		}
		return fmt.Errorf("v0.5 upgrade: acquire upgrade transaction fence: %w", err)
	}
	if err := requireWindowsProductWithoutBackendHold(ctx, stateDir); err != nil {
		return finishV5UpgradeWindowsCommand(cmd, optIn, "", err, nil, fence)
	}
	var guiLease gui.OwnedSingleInstanceLease
	var independentGUI upgradeGUIReservedOwner
	var finishGUI func() error
	var preparedOutputErr error
	completionText := ""
	defer func() {
		retErr = finishUpgradeGUIBeforeReporting(retErr, preparedOutputErr, finishGUI)
		retErr = finishV5UpgradeWindowsCommand(cmd, optIn, completionText, retErr, guiLease, fence)
	}()
	if optIn {
		if _, err := fmt.Fprintln(cmd.ErrOrStderr(), "UPGRADE_GUI_FENCE_HELD: one upgrade fence acquired"); err != nil {
			return fmt.Errorf("UPGRADE_GUI_PRIOR_STATE_UNVERIFIABLE: report held fence: %w", err)
		}
	}
	legacyWindowlessTarget := scheduler.WindowsLegacyEntrypointPath(target)
	var original *binaryadmission.WindowsCanonicalEntrySetV2
	var probeSource upgradeSupervisorProbeSource
	if current {
		original, err = binaryadmission.AcquireExecutingWindowsCanonicalEntrySetV2(ctx, input.binding)
		if original != nil {
			defer api.ReleaseAndJoin(&retErr, original.Close, "close upgrade original entry-set acquisition")
		}
		if err != nil || original == nil {
			return errors.Join(err, errors.New("upgrade original entry-set owner unavailable"))
		}
	} else if err := verifyWindowsLegacyCallerSource(ctx, input.binding); err != nil {
		return err
	}
	// Recover or refuse pending publication before staging a new candidate.
	if !optIn {
		recoveryRequest, err := windowsCanonicalEntryRecoveryRequestForDomain(ctx, stateDir, target, legacyWindowlessTarget, current, allowance, evidence)
		if err != nil {
			return err
		}
		if current {
			bindWindowsProductSuccessorQuiescence(&recoveryRequest, original)
		}
		if _, err := reconcileWiredWindowsProductRecovery(recoveryRequest); err != nil {
			return ordinaryWindowsProductRecoveryError(err)
		}
	} else if present, err := inspectWindowsProductRecoveryLeaves(stateDir); err != nil || present {
		return fmt.Errorf("UPGRADE_GUI_PENDING_RECOVERY: pending=%v error=%v", present, err)
	}
	request := windowsProductTxnRequest{
		Context: ctx, StateDir: stateDir, LegacyWindowlessPath: legacyWindowlessTarget, Mode: WindowsProductPairModeUpgrade,
		JournalAllowance: allowance, journalReadEvidence: evidence,
	}
	var successorSource windowsCanonicalSuccessorRuntimeSource
	var priorRuntime *binaryadmission.WindowsCanonicalEntryPriorRuntimeV1
	if current {
		carrier, err := stageCurrentEntryBundleForUpgrade(ctx, original, target)
		if carrier != nil {
			request.EntryBundle = carrier
			defer api.ReleaseAndJoin(&retErr, carrier.Close, "close upgrade original entry-set carrier")
		}
		if err != nil {
			return err
		}

		stage := carrier.original
		request.StagedProduct, err = currentStageProductPath(stage)
		if err != nil {
			return err
		}
		targets, err := stage.DestinationTargets()
		if err != nil {
			return err
		}
		request.CanonicalEntryPath, request.ProductPath, request.IdentityPath = targets.CanonicalEntryPath, targets.ProductPath, targets.IdentityPath
		if pairOptIn {
			probeSource = original
		} else if err := original.Close(); err != nil {
			return err
		}
		prior, err := request.EntryBundle.acquirePrior(ctx)
		if err != nil {
			return err
		}
		priorRuntime, err = prior.RuntimeProduct(ctx)
		if err != nil {
			return err
		}
		successorSource = stage
	} else {
		legacySource, err := acquireWindowsLegacyCallerSource(ctx, input.binding)
		if legacySource != nil {
			defer api.ReleaseAndJoin(&retErr, legacySource.Close, "close upgrade original legacy entry-set acquisition")
		}
		if err != nil {
			return err
		}
		stage, err := legacySource.Stage(ctx, target)
		if stage != nil {
			defer api.ReleaseAndJoin(&retErr, stage.Close, "close upgrade original entry-set stage")
		}
		if err != nil || stage == nil {
			return errors.Join(err, errors.New("upgrade original entry-set stage unavailable"))
		}
		stageTargets, err := stage.Targets()
		if err != nil {
			return err
		}
		targets, err := stage.DestinationTargets()
		if err != nil {
			return err
		}
		request.CanonicalEntryPath, request.ProductPath, request.IdentityPath = targets.CanonicalEntryPath, targets.ProductPath, targets.IdentityPath
		request.StagedProduct = stageTargets.ProductPath
		if pairOptIn {
			probeSource = legacySource
		} else if err := legacySource.Close(); err != nil {
			return err
		}
		request.EntrySet = &stagedWindowsCanonicalEntrySetV1{original: stage}
		prior, err := request.EntrySet.acquirePrior(ctx)
		if prior != nil {
			defer api.ReleaseAndJoin(&retErr, prior.Close, "close upgrade original prior entry set")
		}
		if err != nil {
			return err
		}
		priorRuntime, err = prior.RuntimeProduct(ctx)
		if err != nil {
			return err
		}
		successorSource = stage
	}
	priorPath := target // used only by the existing native absence oracle if no runtime exists
	if priorRuntime != nil {
		if err := priorRuntime.ValidateOriginal(ctx); err != nil {
			return err
		}
		priorPath = priorRuntime.Artifact().Path
	}
	deps := buildV5UpgradeDeps(priorPath, stateDir)
	deps.originalRuntime, deps.originalContext = priorRuntime, ctx
	successorDeps := buildV5UpgradeDeps(request.ProductPath, stateDir)
	// The transaction starts and receives one branch at a time. Equal Product
	// bytes at the same path can still be different native file objects.
	readinessDeps := successorDeps
	request.StartSupervisor = func(path string) (SupervisorLaunch, error) {
		readinessDeps = successorDeps
		return successorDeps.startCanonicalEntrySuccessorFromOriginal(ctx, path, successorSource)
	}
	request.RestartPrior = func(string) (SupervisorLaunch, error) {
		readinessDeps = deps
		return deps.StartSupervisor(priorPath)
	}
	request.SettleSuccessor = func(string) error {
		err := successorDeps.ForceKillSupervisor(successorDeps.pipePath)
		if isAlreadyExitedError(err) {
			return nil
		}
		return err
	}
	request.WaitSupervisorReady = func(ctx context.Context, path string, product binaryadmission.WindowsArtifact) error {
		return readinessDeps.WaitSupervisorReady(ctx, defaultSupervisorLockReleaseTimeout, path, UpgradeCandidateV1{Admission: UpgradeAdmissionLocalProduct, Version: product.Version, Commit: product.Commit, BuildDate: product.BuildDate, SHA256: product.SHA256})
	}
	productTxn, err := newWindowsProductTxnFn(request)
	if productTxn != nil {
		defer api.ReleaseAndJoin(&retErr, productTxn.Close, "close upgrade complete-set transaction")
	}
	if err != nil {
		return err
	}
	if productTxn == nil {
		return errors.New("upgrade complete-set transaction unavailable")
	}
	var same bool
	if !current {
		same, err = reconcileWindowsCanonicalEntryNoop(ctx, stateDir, WindowsProductPairModeUpgrade, request.EntrySet, productTxn.Opts.Tasks)
	} else {
		same, err = reconcileWindowsCurrentEntryNoop(ctx, stateDir, WindowsProductPairModeUpgrade, request.EntryBundle, productTxn.Opts.Tasks)
	}
	if err != nil {
		return err
	}
	if same {
		completionText = string(upgradeGUIAlreadyCurrent)
		return nil
	}
	if optIn && priorRuntime == nil {
		return errors.New("UPGRADE_GUI_PRIOR_STATE_UNVERIFIABLE: no original prior runtime exists for GUI-owned stop")
	}
	var pairHeld *upgradeGUIHeldTopology
	if pairOptIn {
		present, journalErr := inspectWindowsProductRecoveryLeaves(stateDir)
		if journalErr != nil || present {
			return fmt.Errorf("UPGRADE_GUI_PENDING_RECOVERY: pair-stop admission journal present=%v error=%v", present, journalErr)
		}
		// Prove the new launch policy before observing or disturbing the old pair.
		// Both original admission owners retain the executing Product until here.
		if err := guiDeps.PreflightPair(ctx, exe, probeSource); err != nil {
			return fmt.Errorf("UPGRADE_GUI_SUPERVISOR_INDEPENDENCE_UNPROVEN: cannot confirm an independent supervisor; retry the upgrade from a normal interactive Windows terminal before stopping the GUI or services: %w", err)
		}
		if err := probeSource.Close(); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		pairHeld, err = guiDeps.ObservePair(ctx, stateDir, priorPath)
		if err != nil {
			return fmt.Errorf("UPGRADE_GUI_PAIR_TOPOLOGY_UNPROVEN: hold exact pair: %w", err)
		}
		if pairHeld == nil {
			return errors.New("UPGRADE_GUI_PAIR_TOPOLOGY_UNPROVEN: pair observer returned no holds")
		}
		pairHeld.PriorRuntime = priorRuntime
		if err := verifyUpgradePriorRuntimeTopology(ctx, priorRuntime, pairHeld); err != nil {
			return errors.Join(err, pairHeld.Close())
		}
		defer func() {
			if pairHeld != nil {
				retErr = errors.Join(retErr, pairHeld.Close())
			}
		}()
	} else if optIn {
		if err := guiDeps.OnNewTransaction(); err != nil {
			return err
		}
		guiLease, err = exitAndReserveUpgradeGUIWithOriginalRuntime(ctx, stateDir, priorPath, priorRuntime, func() error {
			_, err := fmt.Fprintln(cmd.ErrOrStderr(), "UPGRADE_GUI_EXIT_REQUESTED: force-exiting exact GUI/tray; unsaved GUI-only work may be lost")
			return err
		}, &independentGUI)
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintln(cmd.ErrOrStderr(), "UPGRADE_GUI_RESERVATION_HELD: exact incumbent GUI lease reserved"); err != nil {
			return err
		}
	}
	// Resolve expected daemon ports from supervisor-intent.json so the
	// post-force-kill verification (codex-r2-c-p1-8 fix) can prove no
	// zombie children survived.
	//
	// Codex round-3 Lane C P1 #3: the routing layer chose this path
	// because supervisor-intent.json existed (`os.Stat` returned
	// success). A subsequent ReadSupervisorIntent failure here is NOT
	// best-effort — it means the file the routing discriminator
	// relied on is now unreadable (corrupt JSON, EBUSY race, permission
	// drift). Returning a no-verify upgrade in that case would let the
	// new supervisor start without proving the old daemon ports
	// unbound, which is exactly the zombie-children regression the
	// codex-r2-c-p1-8 fix exists to prevent. Fail closed.
	intentPath := filepath.Join(stateDir, "supervisor-intent.json")
	intent, err := api.ReadSupervisorIntent(intentPath)
	if err != nil {
		return fmt.Errorf("v0.5 upgrade: supervisor-intent.json present but unreadable at %s: %w (routing chose v5 upgrade because the file existed; refusing to skip post-force-kill port verification)", intentPath, err)
	}
	if intent == nil {
		return fmt.Errorf("v0.5 upgrade: supervisor-intent.json at %s decoded to nil (corrupt envelope); refusing to skip post-force-kill port verification", intentPath)
	}
	var expectedPorts []int
	var frozenPorts []windowsProductIntentPortV1
	for _, d := range intent.Daemons {
		// Resolve the EFFECTIVE port through the owner, not the raw field: a legacy
		// Port=0 row (no longer backfilled since F5's deletion) still declares a
		// manifest port that its daemon binds, and this list gates the post-
		// force-terminate unbound check (ROLLBACK_DETACHED_DAEMONS_REMAIN). Reading
		// the raw field would silently drop every legacy row from verification, so a
		// transient that survived /T and still holds the port goes undetected and the
		// new supervisor spawns a duplicate → EADDRINUSE cycle (commission fable-F1).
		if port, ok := api.EffectiveDaemonPort(d); ok && port > 0 {
			expectedPorts = append(expectedPorts, port)
			frozenPorts = append(frozenPorts, windowsProductIntentPortV1{TaskName: d.TaskName, Port: port, ArgvSHA256: windowsProductArgvSHA256(append([]string{d.Command}, d.Args...))})
		}
	}
	txnEntered := false
	if optIn {
		defer func() {
			if !txnEntered {
				retErr = errors.Join(retErr, productTxn.Close())
			}
		}()
	}
	if pairOptIn {
		publish := productTxn.Opts.Deps.PublishCommitted
		productTxn.Opts.Deps.PublishCommitted = func(event WindowsProductCommitEvent) (string, error) {
			digest, err := publish(event)
			if err != nil {
				return digest, err
			}
			journal := productTxn.prepared.journal
			err = guiDeps.AfterCommitPair(journal, func() error {
				if guiLease == nil {
					return nil
				}
				releaseErr := guiLease.ReleaseErr()
				if releaseErr == nil {
					guiLease = nil
				}
				return releaseErr
			})
			if err != nil {
				return digest, fmt.Errorf("%w: GUI/tray forward proof: %w", ErrWindowsProductRecoveryPending, err)
			}
			return digest, nil
		}
		productTxn.Opts.Deps.RecoverPriorSettlement = func(journal windowsProductRecoveryJournalV3) error {
			if guiDeps.RecoverPriorPair != nil && !hasCanonicalEntryArm(journal) {
				return guiDeps.RecoverPriorPair(journal)
			}
			return recoverGUIOwnedPriorSettlementWithOriginal(context.Background(), stateDir, priorPath, journal, guiLease, nil, priorRuntime)
		}
		if err := prepareUpgradeGUIOwnedPairTransaction(productTxn, pairHeld); err != nil {
			return err
		}
		pairPrepared := true
		defer func() {
			if pairPrepared && retErr != nil {
				retErr = productTxn.rollback(retErr)
			}
		}()
		if _, err := fmt.Fprintln(cmd.ErrOrStderr(), "UPGRADE_GUI_PREPARED: GUI-owned Product/task/receipt/fleet V3 preimage read back before exit"); err != nil {
			return fmt.Errorf("UPGRADE_GUI_PAIR_PREIMAGE_UNRECOVERABLE: report prepared preimage: %w", err)
		}
		guiLease, err = guiDeps.ExitPair(ctx, pairHeld, productTxn)
		pairHeld = nil
		if err != nil {
			return err
		}
		if guiLease == nil {
			return errors.New("UPGRADE_GUI_RELAUNCH_RACE: pair exit returned no reserved GUI lease")
		}
		if _, err := fmt.Fprintln(cmd.ErrOrStderr(), "UPGRADE_GUI_RESERVATION_HELD: exact incumbent GUI lease reserved"); err != nil {
			return fmt.Errorf("UPGRADE_GUI_RESERVATION_HELD: report pair reservation: %w", err)
		}
		defer func() {
			if txnEntered {
				pairPrepared = false
			}
		}()
	} else if optIn {
		present, journalErr := inspectWindowsProductRecoveryLeaves(stateDir)
		if journalErr != nil || present {
			return fmt.Errorf("UPGRADE_GUI_JOURNAL_DRIFT_AFTER_EXIT: pre-transaction journal present=%v error=%v", present, journalErr)
		}
		if err := priorRuntime.ValidateOriginal(ctx); err != nil {
			return err
		}
	}

	var emitProductPrepared func() error
	if optIn && !pairOptIn {
		emitProductPrepared = upgradeGUIPreparedStageReporter(cmd.ErrOrStderr(), &preparedOutputErr)
		if _, err := fmt.Fprintln(cmd.ErrOrStderr(), "UPGRADE_GUI_TXN_ENTERED: entering existing Product transaction"); err != nil {
			return fmt.Errorf("UPGRADE_GUI_PREPARE_FAILED: report transaction entry: %w", err)
		}
	}
	onProductPrepared := func() error {
		if emitProductPrepared != nil {
			return emitProductPrepared()
		}
		return nil
	}
	txnEntered = true
	observePair := func(ctx context.Context, target string, ports []windowsProductIntentPortV1) (windowsProductQuiescenceObservationV1, error) {
		if pairOptIn {
			return guiDeps.ObserveAfterPair(ctx, stateDir, target, ports)
		}
		observation, err := observeWindowsProductPairWithOwner(ctx, stateDir, target, ports, observePreStopFleet)
		if err == nil && priorRuntime == nil && observation.Supervisor.State != windowsProductSupervisorKnownAbsent {
			return observation, errors.New("prior files absent without native runtime absence")
		}
		return observation, err
	}
	var admitPrior func(string) (string, error) = admitV5UpgradePrior
	var verifyPrior func(string, string) error = verifyV5UpgradePrior
	if priorRuntime == nil {
		admitPrior = nil
		verifyPrior = nil
	}
	var productResult WindowsProductCommitted
	var receiveProductResult *WindowsProductCommitted
	if optIn && !pairOptIn {
		receiveProductResult = &productResult
	}
	txnErr := runInstallUpgradeWindowsFn(ctx, UpgradeOpts{
		WindowsProduct:    productTxn,
		committedProduct:  receiveProductResult,
		priorRuntime:      priorRuntime,
		StateDir:          stateDir,
		GUIOwnedPending:   pairOptIn,
		OnProductPrepared: onProductPrepared,
		WindowsProductPairLifecycle: &windowsProductPairLifecycleHooks{
			FrozenPorts: frozenPorts,
			Observe: func(ctx context.Context, target string, ports []windowsProductIntentPortV1) (windowsProductQuiescenceObservationV1, error) {
				return observePair(ctx, target, ports)
			},
			Retained: &retainedGenerationLifecycleHooks{
				RequestVersion: 0,
				Observe: func(ctx context.Context, cliPath, windowlessPath string, ports []windowsProductIntentPortV1) (*retainedGenerationObservationV1, error) {
					if priorRuntime == nil {
						return nil, nil
					}
					return observeRetainedGenerationWithDeps(ctx, stateDir, cliPath, windowlessPath, ports, productionRetainedGenerationObservationDeps())
				},
				HoldSupervisor: process.HoldPIDForTermination,
				Send: func(ctx context.Context, owner api.SupervisorLockOwner, version int, cmd string, args map[string]any, timeoutMs int) (retainedGenerationIPCExchangeV1, error) {
					return sendRetainedGenerationIPC(ctx, deps.pipePath, owner, version, cmd, args, timeoutMs)
				},
				PublishSettled: retainedGenerationEventPublisher(stateDir),
			},
			Now: func() time.Time { return time.Now().UTC() },
		},
		BinaryPath:                 priorPath,
		PipePath:                   deps.pipePath,
		Deps:                       deps,
		ExpectedPorts:              expectedPorts,
		VerifyPortsUnbound:         verifyPortsUnboundForUpgrade,
		WaitSupervisorLockReleased: deps.WaitSupervisorLockReleased,
		AdmitPrior:                 admitPrior,
		VerifyPrior:                verifyPrior,
		WithRollbackStopSettlementFence: func(ctx context.Context, critical func() error) error {
			return api.WithEmptyStopSettlementFence(ctx, filepath.Join(stateDir, "supervisor-state.json"), critical)
		},
	})
	if txnErr != nil {
		if pairOptIn && productTxn.prepared != nil && productTxn.prepared.journal.Phase == WindowsProductRecoveryCommitDecided {
			return errors.Join(fmt.Errorf("%w: committed Product requires forward GUI/tray recovery", ErrWindowsProductRecoveryPending), txnErr)
		}
		if optIn && productTxn.prepared == nil {
			return fmt.Errorf("UPGRADE_GUI_PREPARE_FAILED: %w", txnErr)
		}
		return fmt.Errorf("v0.5 upgrade: %w", txnErr)
	}
	if receiveProductResult != nil {
		finishGUI = func() error {
			lease := guiLease
			guiLease = nil
			return finishIndependentUpgradeGUI(ctx, stateDir, independentGUI, productResult, lease,
				autostart.RequestOwnerForExpectedOptions, gui.VerifyManagedRouterGeneration)
		}
	}
	if optIn {
		completionText = "UPGRADE_GUI_TXN_SETTLED: requested Product transaction complete"
	} else {
		completionText = "Upgrade complete."
	}
	return nil
}

func retainedGenerationEventPublisher(stateDir string) func(retainedGenerationSettledEventV1) (string, error) {
	return func(event retainedGenerationSettledEventV1) (string, error) {
		portRows := make([]map[string]any, 0, len(event.Ports))
		for _, row := range event.Ports {
			portRows = append(portRows, map[string]any{
				"task_name": row.TaskName, "port": row.Port, "pid": row.PID, "started_at": row.StartedAt,
				"image_path_sha256": row.ImagePathSHA256, "argv_sha256": row.ArgvSHA256,
			})
		}
		log, err := api.OpenSupervisorEventLog(filepath.Join(stateDir, api.SupervisorEventLogFileLeaf))
		if err != nil {
			return "", err
		}
		defer log.Close()
		prepared, err := api.PrepareSupervisorEvent(api.SupervisorEvent{
			SchemaVersion: api.SupervisorEventSchemaVersion,
			TS:            event.SettledAtUTC.Format(time.RFC3339Nano),
			Severity:      api.SupervisorEventSeverityInfo,
			Source:        api.SupervisorEventSourceMigration,
			Event:         "windows-product-generation-quiescence-settled",
			Body: map[string]any{
				"reason_id": event.ReasonID, "observation_receipt_sha256": event.ObservationSHA256,
				"supervisor_pid": event.SupervisorPID, "supervisor_started_at": event.SupervisorStartedAt,
				"supervisor_image_path_sha256": event.SupervisorImageSHA256,
				"supervisor_command_sha256":    event.SupervisorCommandSHA256,
				"ports":                        portRows,
			},
		})
		if err != nil {
			return "", err
		}
		digest, err := log.PersistPendingVerified(prepared)
		if err != nil {
			return digest, err
		}
		_ = log.TryReplayPending()
		return digest, nil
	}
}

type retainedGenerationObservationDeps struct {
	TrySupervisorAbsent func(string) (bool, error)
	ReadSupervisorOwner func(string) (api.SupervisorLockOwner, error)
	LookupIdentity      func(int) (process.ProcessIdentity, error)
	OwnerMatchesCurrent func(int) (bool, error)
	ConfirmGUIAbsent    func(context.Context, string) error
	HandleIdentity      func(int) (process.PIDHandleIdentity, error)
	ParentPID           func(int) (int, error)
	PortSnapshot        windowsProductPortSnapshot
	CurrentPairReceipt  func(string) (windowsProductPreimageV1, error)
	Now                 func() time.Time
}

func productionRetainedGenerationObservationDeps() retainedGenerationObservationDeps {
	return retainedGenerationObservationDeps{
		TrySupervisorAbsent: func(lockPath string) (bool, error) {
			lock, err := api.AcquireSupervisorLockQuiet(lockPath)
			if err != nil {
				return false, nil
			}
			lock.Release()
			return true, nil
		},
		ReadSupervisorOwner: api.ReadSupervisorLockOwner,
		LookupIdentity:      processLookupIdentityFn,
		OwnerMatchesCurrent: process.ProcessOwnerMatchesCurrent,
		ConfirmGUIAbsent: func(ctx context.Context, target string) error {
			processes, err := findRunningGUIsOnTargetContext(ctx, api.NewAPI(), target)
			if err != nil {
				return err
			}
			if len(processes) != 0 {
				return fmt.Errorf("%d GUI owner process(es) still use the canonical target", len(processes))
			}
			return nil
		},
		HandleIdentity: process.LookupPIDHandleIdentity,
		ParentPID:      retainedGenerationParentPID,
		PortSnapshot:   api.LoopbackPortOwnersSnapshotContext,
		CurrentPairReceipt: func(path string) (windowsProductPreimageV1, error) {
			snapshot, err := snapshotProductPairFile(path)
			if err != nil {
				return windowsProductPreimageV1{}, err
			}
			return windowsProductPreimage(snapshot), nil
		},
		Now: func() time.Time { return time.Now().UTC() },
	}
}

func observeRetainedGenerationWithDeps(ctx context.Context, stateDir, cliPath, windowlessPath string, frozen []windowsProductIntentPortV1, d retainedGenerationObservationDeps) (*retainedGenerationObservationV1, error) {
	if d.ConfirmGUIAbsent == nil {
		return nil, errors.New("E_UPGRADE_GUI_OWNER_PRESENT: retained-generation GUI owner probe is unavailable")
	}
	if d.TrySupervisorAbsent == nil || d.ReadSupervisorOwner == nil || d.LookupIdentity == nil || d.OwnerMatchesCurrent == nil || d.HandleIdentity == nil || d.ParentPID == nil || d.PortSnapshot == nil || d.CurrentPairReceipt == nil || d.Now == nil {
		return nil, fmt.Errorf("%w: retained-generation identity dependencies are incomplete", ErrRetainedGenerationChanged)
	}
	if err := d.ConfirmGUIAbsent(ctx, cliPath); err != nil {
		return nil, fmt.Errorf("E_UPGRADE_GUI_OWNER_PRESENT: %w", err)
	}
	lockPath := filepath.Join(stateDir, "supervisor.lock")
	absent, err := d.TrySupervisorAbsent(lockPath)
	if err != nil {
		return nil, fmt.Errorf("%w: supervisor lock absence probe: %v", ErrRetainedGenerationChanged, err)
	}
	if absent {
		return nil, nil
	}
	owner, err := d.ReadSupervisorOwner(lockPath)
	if err != nil {
		return nil, fmt.Errorf("%w: supervisor lock generation: %v", ErrRetainedGenerationChanged, err)
	}
	supervisorIdentity, err := d.LookupIdentity(owner.PID)
	if err != nil {
		return nil, fmt.Errorf("%w: supervisor WMI identity: %v", ErrRetainedGenerationChanged, err)
	}
	ownerMatch, err := d.OwnerMatchesCurrent(owner.PID)
	if err != nil || !ownerMatch {
		return nil, fmt.Errorf("%w: supervisor owner is not the current user", ErrRetainedGenerationChanged)
	}
	supervisorHandleIdentity, err := d.HandleIdentity(owner.PID)
	if err != nil {
		return nil, fmt.Errorf("%w: supervisor handle identity: %v", ErrRetainedGenerationChanged, err)
	}
	if supervisorHandleIdentity.PID != owner.PID || !cleanAbsolutePath(supervisorHandleIdentity.ExecutablePath) || supervisorHandleIdentity.StartedAt.IsZero() || supervisorHandleIdentity.StartedAt.Location() != time.UTC {
		return nil, fmt.Errorf("%w: supervisor handle identity is invalid", ErrRetainedGenerationChanged)
	}
	supervisorImagePath := supervisorHandleIdentity.ExecutablePath
	if samePath(supervisorImagePath, cliPath) {
		return nil, nil
	}
	ownerStartedUnix, ok := parseSidecarStartedAtUnix(owner.StartedAt)
	if !ok || supervisorIdentity.CreationDateUnix <= 0 || supervisorIdentity.CreationDateUnix > ownerStartedUnix || supervisorCommandLineSubcommand(supervisorIdentity.CommandLine) != "supervise" {
		return nil, fmt.Errorf("%w: supervisor WMI generation differs from lock owner", ErrRetainedGenerationChanged)
	}
	currentReceipt, err := d.CurrentPairReceipt(filepath.Join(stateDir, UpgradeReceiptSchemaV2+".json"))
	if err != nil {
		return nil, fmt.Errorf("%w: current pair receipt preimage: %v", ErrRetainedGenerationChanged, err)
	}
	observedAt := d.Now().UTC()
	owners, err := d.PortSnapshot.observe(ctx, frozen)
	if err != nil {
		return nil, fmt.Errorf("%w: probe frozen intent ports: %w", ErrRetainedGenerationPortPopulationMismatch, err)
	}
	rows := make([]retainedGenerationPortObservationV1, 0, len(frozen))
	for _, intent := range frozen {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("%w: probe %s/%d: %w", ErrRetainedGenerationPortPopulationMismatch, intent.TaskName, intent.Port, err)
		}
		pid, bound := owners[intent.Port]
		if !bound {
			rows = append(rows, retainedGenerationPortObservationV1{TaskName: intent.TaskName, Port: intent.Port, State: windowsProductPortUnbound})
			continue
		}
		identity, err := d.LookupIdentity(pid)
		if err != nil {
			return nil, fmt.Errorf("%w: listener %s/%d identity: %v", ErrRetainedGenerationPortPopulationMismatch, intent.TaskName, intent.Port, err)
		}
		ownerMatch, err := d.OwnerMatchesCurrent(pid)
		if err != nil || !ownerMatch {
			return nil, fmt.Errorf("%w: listener %s/%d owner is not the current user", ErrRetainedGenerationPortPopulationMismatch, intent.TaskName, intent.Port)
		}
		handleIdentity, err := d.HandleIdentity(pid)
		if err != nil {
			return nil, fmt.Errorf("%w: listener %s/%d handle identity: %v", ErrRetainedGenerationChanged, intent.TaskName, intent.Port, err)
		}
		if handleIdentity.PID != pid || !cleanAbsolutePath(handleIdentity.ExecutablePath) || handleIdentity.StartedAt.IsZero() || handleIdentity.StartedAt.Location() != time.UTC {
			return nil, fmt.Errorf("%w: listener %s/%d handle identity is invalid", ErrRetainedGenerationChanged, intent.TaskName, intent.Port)
		}
		imagePath := handleIdentity.ExecutablePath
		parentPID, err := d.ParentPID(pid)
		if err != nil {
			return nil, fmt.Errorf("%w: listener %s/%d parent: %v", ErrRetainedGenerationParentMismatch, intent.TaskName, intent.Port, err)
		}
		state := windowsProductPortStateV1("")
		switch {
		case samePath(imagePath, cliPath):
			state = windowsProductPortCanonicalOwned
		case samePath(imagePath, supervisorImagePath):
			state = windowsProductPortRetainedOwned
		default:
			return nil, fmt.Errorf("%w: listener %s/%d image differs from canonical and retained paths", ErrRetainedGenerationImageMismatch, intent.TaskName, intent.Port)
		}
		rows = append(rows, retainedGenerationPortObservationV1{
			TaskName: intent.TaskName, Port: intent.Port, State: state, PID: pid,
			StartedAt: handleIdentity.StartedAt.UTC().Format(time.RFC3339Nano),
			ParentPID: parentPID, ObservedImagePath: imagePath,
			ArgvSHA256: windowsProductArgvSHA256(process.TokenizeWindowsCommandLine(identity.CommandLine)),
		})
	}
	observation := &retainedGenerationObservationV1{
		CanonicalCLIPath: cliPath, CanonicalWindowlessPath: windowlessPath,
		SupervisorPID: owner.PID, SupervisorStartedAt: owner.StartedAt, SupervisorImagePath: supervisorImagePath,
		SupervisorCommandSHA256: windowsProductArgvSHA256(process.TokenizeWindowsCommandLine(supervisorIdentity.CommandLine)),
		GUIOwner:                windowsProductGUIOwnerConfirmedAbsent,
		CurrentPairReceipt:      currentReceipt, Ports: rows, ObservedAtUTC: observedAt,
	}
	observation.ReceiptID = "r-" + retainedGenerationObservationSHA256(*observation)
	if err := validateRetainedGenerationObservation(*observation, frozen, cliPath, windowlessPath); err != nil {
		return nil, err
	}
	return observation, nil
}

func windowsProductArgvSHA256(argv []string) string {
	raw, _ := json.Marshal(argv)
	return fmt.Sprintf("%x", sha256.Sum256(raw))
}

func retainedGenerationParentPID(pid int) (int, error) {
	parent := 0
	found := false
	err := walkProductProcessSnapshot(context.Background(), nativeProductProcessSnapshotOps(), func(entry *windows.ProcessEntry32) (bool, error) {
		if int(entry.ProcessID) != pid {
			return true, nil
		}
		parent, found = int(entry.ParentProcessID), true
		return false, nil
	})
	if err != nil {
		return 0, err
	}
	if !found {
		return 0, process.ErrProcessNotFound
	}
	return parent, nil
}

// Missing selected PIDs are absent in the completed census. Each caller
// applies that evidence in its own proof order.
func productProcessParentPIDs(ctx context.Context, pids []int, ops productProcessSnapshotOps) (map[int]int, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	selected := make(map[int]struct{}, len(pids))
	for _, pid := range pids {
		if _, duplicate := selected[pid]; pid <= 0 || duplicate {
			return nil, fmt.Errorf("invalid selected process snapshot PID %d", pid)
		}
		selected[pid] = struct{}{}
	}
	parents := make(map[int]int, len(pids))
	if len(selected) == 0 {
		return parents, nil
	}
	err := walkProductProcessSnapshot(ctx, ops, func(entry *windows.ProcessEntry32) (bool, error) {
		pid := int(entry.ProcessID)
		if _, requested := selected[pid]; requested {
			if _, duplicate := parents[pid]; duplicate {
				return false, fmt.Errorf("duplicate process snapshot PID %d", pid)
			}
			parents[pid] = int(entry.ParentProcessID)
		}
		return true, nil
	})
	if err != nil {
		return nil, err
	}
	return parents, nil
}

type productProcessSnapshotOps struct {
	open  func(uint32, uint32) (windows.Handle, error)
	first func(windows.Handle, *windows.ProcessEntry32) error
	next  func(windows.Handle, *windows.ProcessEntry32) error
	close func(windows.Handle) error
}

func nativeProductProcessSnapshotOps() productProcessSnapshotOps {
	return productProcessSnapshotOps{windows.CreateToolhelp32Snapshot, windows.Process32First, windows.Process32Next, windows.CloseHandle}
}

func walkProductProcessSnapshot(ctx context.Context, ops productProcessSnapshotOps, visit func(*windows.ProcessEntry32) (bool, error)) (retErr error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	snapshot, err := ops.open(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return err
	}
	if snapshot == 0 || snapshot == windows.InvalidHandle {
		return errors.New("process snapshot has no native handle")
	}
	defer func() { retErr = errors.Join(retErr, ops.close(snapshot), ctx.Err()) }()
	entry := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	if err := ops.first(snapshot, &entry); err != nil {
		return err
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		more, err := visit(&entry)
		if err != nil || !more {
			return err
		}
		if err := ops.next(snapshot, &entry); err != nil {
			if errors.Is(err, windows.ERROR_NO_MORE_FILES) {
				return nil
			}
			return err
		}
	}
}

func sendRetainedGenerationIPC(ctx context.Context, pipePath string, owner api.SupervisorLockOwner, version int, cmdName string, args map[string]any, timeoutMs int) (retainedGenerationIPCExchangeV1, error) {
	if version != 0 && version != 1 {
		return retainedGenerationIPCExchangeV1{}, ErrRetainedGenerationProtocolUnsupported
	}
	if cmdName != "quiesce-timers" && cmdName != "exit" {
		return retainedGenerationIPCExchangeV1{}, ErrRetainedGenerationProtocolUnsupported
	}
	timeout := time.Duration(timeoutMs+5000) * time.Millisecond
	conn, err := winio.DialPipe(pipePath, durPtr(timeout))
	if err != nil {
		return retainedGenerationIPCExchangeV1{}, err
	}
	defer conn.Close()
	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(timeout)
	}
	if err := conn.SetDeadline(deadline); err != nil {
		return retainedGenerationIPCExchangeV1{}, err
	}
	line, err := readLine(conn, 4096)
	if err != nil {
		return retainedGenerationIPCExchangeV1{}, err
	}
	var helloEnvelope struct {
		Hello api.IPCHello `json:"hello"`
	}
	if err := json.Unmarshal(line, &helloEnvelope); err != nil {
		return retainedGenerationIPCExchangeV1{}, fmt.Errorf("decode retained-generation hello: %w", err)
	}
	if helloEnvelope.Hello.Version != 1 || !api.ValidateHandshake(helloEnvelope.Hello, owner) {
		return retainedGenerationIPCExchangeV1{Hello: helloEnvelope.Hello}, ErrRetainedGenerationProtocolUnsupported
	}
	request := api.IPCRequest{Version: version, ID: time.Now().UnixNano(), Cmd: cmdName, Args: args}
	if err := api.ValidateRequestEnvelope(request); err != nil {
		return retainedGenerationIPCExchangeV1{}, err
	}
	if err := writeFrame(conn, request); err != nil {
		return retainedGenerationIPCExchangeV1{}, err
	}
	for {
		response, err := readFrame(conn)
		exchange := retainedGenerationIPCExchangeV1{Request: request, Hello: helloEnvelope.Hello, Response: response}
		if err != nil {
			return exchange, err
		}
		if response.ID != request.ID || !response.OK || response.Error != nil {
			return exchange, ErrRetainedGenerationProtocolUnsupported
		}
		if response.Final {
			return exchange, nil
		}
	}
}

// The occupied lock alone identifies only a candidate. Before the first
// stop, require the original generation to answer on the existing control
// pipe. Recovery already checks this when receiving bound readiness.
func observePreStopFleet(ctx context.Context, stateDir, target string, owner api.SupervisorLockOwner, frozen []windowsProductIntentPortV1) ([]windowsProductPortSettlementV1, error) {
	peer, err := api.ObserveSupervisorProcessIdentityV1(owner.PID)
	if err != nil {
		return nil, err
	}
	if err := api.ValidateSupervisorStatusServerIdentityV1(owner, peer, peer.UserSID, peer.SessionID, target); err != nil {
		return nil, err
	}
	if err := api.VerifySupervisorControlGenerationForPeerFromStateDir(ctx, stateDir, owner, peer); err != nil {
		return nil, err
	}
	return observePriorFleet(ctx, stateDir, target, owner, frozen)
}

// observePriorFleet checks the frozen command and its native listener under
// the same supervisor generation. No live intent reload selects different rows.
func observePriorFleet(ctx context.Context, stateDir, target string, owner api.SupervisorLockOwner, frozen []windowsProductIntentPortV1) (result []windowsProductPortSettlementV1, retErr error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	held := make(map[int]process.HeldPIDObservation)
	defer func() {
		for _, h := range held {
			if err := h.Close(); err != nil {
				retErr = errors.Join(retErr, err)
				result = nil
			}
		}
	}()
	// A PID lookup cannot bridge two listener samples. Pin each generation
	// on its first native observation and keep it through the final sample.
	hold := func(pid int) (process.PIDHandleIdentity, error) {
		h := held[pid]
		if h == nil {
			var err error
			h, err = process.HoldPIDForObservation(pid)
			if err != nil {
				return process.PIDHandleIdentity{}, err
			}
			held[pid] = h
		}
		return h.Identity()
	}
	supervisor, err := hold(owner.PID)
	if err != nil {
		return nil, err
	}
	if err := held[owner.PID].VerifyIdentity(process.PIDIdentityProof{PID: owner.PID, ExecutablePath: target, StartedAt: owner.StartedAt, StartTolerance: time.Nanosecond}); err != nil {
		return nil, err
	}
	caller, err := api.ObserveSupervisorProcessIdentityV1(os.Getpid())
	if err != nil || caller.UserSID == "" {
		return nil, errors.Join(ErrWindowsProductRecoveryIdentity, err)
	}
	sameUser := func(pid int) (bool, error) {
		h := held[pid]
		if h == nil {
			return false, ErrWindowsProductRecoveryIdentity
		}
		sid, err := h.OwnerSID()
		return strings.EqualFold(sid, caller.UserSID), err
	}
	if ok, err := sameUser(owner.PID); err != nil || !ok {
		return nil, errors.Join(ErrWindowsProductRecoveryIdentity, err)
	}
	var owners []upgradeGUIPortOwner
	var occupancy error
	var final map[int]int
	if len(frozen) > 0 {
		in := productionUpgradeGUIObservationInputs()
		in.CurrentIdentity = hold
		in.SIDMatches = sameUser
		_, _, owners, err = captureUpgradeGUIPortOwnersFromSnapshot(ctx, target, owner.PID, [32]byte{}, frozen, in, api.LoopbackPortOwnersSnapshotContext, process.LookupProcessIdentitiesContext)
		if err != nil {
			return nil, err
		}
		for _, r := range owners {
			if r.PID == 0 {
				continue
			}
			h := held[r.PID]
			if h == nil || r.PID == owner.PID || !r.StartedAt.After(supervisor.StartedAt) {
				return nil, ErrWindowsProductRecoveryIdentity
			}
			if err := h.VerifyIdentity(process.PIDIdentityProof{PID: r.PID, ExecutablePath: target, StartedAt: r.StartedAt.UTC().Format(time.RFC3339Nano), StartTolerance: time.Nanosecond}); err != nil {
				return nil, err
			}
		}
		final, err = api.LoopbackPortOwnersSnapshotContext(ctx)
		if err != nil {
			return nil, err
		}
		occupancy = matchPriorListeners(owners, final)
	}
	current, err := api.ReadOccupiedSupervisorLockOwner(stateDir)
	if err != nil || current != owner {
		return nil, errors.Join(ErrWindowsProductRecoveryIdentity, errSupervisorControlGenerationChanged, err, occupancy)
	}
	for pid, h := range held {
		status, err := h.Wait()
		if err != nil {
			return nil, errors.Join(err, occupancy)
		}
		if status.Result == uint32(windows.WAIT_TIMEOUT) {
			continue
		}
		if pid == owner.PID || status.Result != windows.WAIT_OBJECT_0 || !errors.Is(occupancy, errPriorListenerTransition) {
			return nil, errors.Join(ErrWindowsProductRecoveryIdentity, occupancy)
		}
		// Only the disappearance of this exact listener permits a fresh
		// sample. Another port changing does not qualify an exited owner.
		for _, row := range owners {
			if row.PID == pid && final[row.Port] != 0 {
				return nil, errors.Join(ErrWindowsProductRecoveryIdentity, occupancy)
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, errors.Join(err, occupancy)
	}
	if occupancy != nil {
		return nil, occupancy
	}
	return projectPriorPortOwners(frozen, owners, owner.PID)
}

var errPriorListenerTransition = errors.New("prior listener changed occupancy during observation")

func matchPriorListeners(before []upgradeGUIPortOwner, final map[int]int) error {
	if final == nil {
		return ErrWindowsProductRecoveryIdentity
	}
	var transition error
	for _, was := range before {
		pid, bound := final[was.Port]
		if bound && (pid <= 0 || was.PID != 0 && pid != was.PID) {
			return fmt.Errorf("%w: prior listener %q changed owner", ErrWindowsProductRecoveryIdentity, was.TaskName)
		}
		if pid != was.PID {
			transition = fmt.Errorf("%w: %q", errPriorListenerTransition, was.TaskName)
		}
	}
	return transition
}

func waitPriorFleet(ctx context.Context, stateDir, path string, owner api.SupervisorLockOwner, ports []windowsProductIntentPortV1) (result error) {
	limit, cancel := context.WithTimeout(ctx, defaultSupervisorLockReleaseTimeout)
	defer cancel()
	var last error
	defer func() {
		if result != nil {
			result = errors.Join(ErrWindowsProductRecoveryPending, last, result, limit.Err())
		}
	}()
	for {
		if err := limit.Err(); err != nil {
			return err
		}
		current, err := api.ReadOccupiedSupervisorLockOwner(stateDir)
		if err != nil || current != owner {
			return errors.Join(ErrWindowsProductRecoveryIdentity, errSupervisorControlGenerationChanged, err)
		}
		rows, err := observePriorFleet(limit, stateDir, path, owner, ports)
		if err == nil {
			for _, row := range rows {
				if row.PreState == windowsProductPortUnbound {
					err = fmt.Errorf("prior listener %q still absent", row.TaskName)
					break
				}
			}
			if err == nil {
				return limit.Err()
			}
		} else if errors.Unwrap(err) != errPriorListenerTransition {
			// Missing process metadata alone does not prove a vacant port.
			// Do not retry an identity failure or a denied observation.
			return err
		}
		last = err
		select {
		case <-limit.Done():
			return limit.Err()
		case <-time.After(supervisorReadyPollInterval):
		}
	}
}

func observeWindowsProductPairQuiescence(ctx context.Context, stateDir, target string, frozen []windowsProductIntentPortV1) (windowsProductQuiescenceObservationV1, error) {
	return observeWindowsProductPairWithOwner(ctx, stateDir, target, frozen, func(ctx context.Context, _, target string, _ api.SupervisorLockOwner, ports []windowsProductIntentPortV1) ([]windowsProductPortSettlementV1, error) {
		return observeWindowsProductIntentPorts(ctx, target, ports, false)
	})
}

func observeWindowsProductPairWithOwner(ctx context.Context, stateDir, target string, frozen []windowsProductIntentPortV1,
	observe func(context.Context, string, string, api.SupervisorLockOwner, []windowsProductIntentPortV1) ([]windowsProductPortSettlementV1, error)) (windowsProductQuiescenceObservationV1, error) {
	guiProcesses, err := findRunningGUIsOnTargetContext(ctx, api.NewAPI(), target)
	if err != nil {
		return windowsProductQuiescenceObservationV1{}, fmt.Errorf("E_UPGRADE_GUI_OWNER_PRESENT: GUI owner absence is unverified: %w", err)
	}
	if len(guiProcesses) != 0 {
		return windowsProductQuiescenceObservationV1{}, fmt.Errorf("E_UPGRADE_GUI_OWNER_PRESENT: %d GUI owner process(es) still use the canonical target", len(guiProcesses))
	}

	lockPath := filepath.Join(stateDir, "supervisor.lock")
	lock, lockErr := api.AcquireSupervisorLockQuiet(lockPath)
	if lockErr == nil {
		lock.Release()
		ports, err := observeWindowsProductIntentPorts(ctx, target, frozen, true)
		if err != nil {
			return windowsProductQuiescenceObservationV1{}, err
		}
		return windowsProductQuiescenceObservationV1{
			Supervisor:             windowsProductSupervisorSettlementV1{State: windowsProductSupervisorKnownAbsent},
			Ports:                  ports,
			GUIOwner:               windowsProductGUIOwnerConfirmedAbsent,
			SupervisorLockReleased: true,
		}, nil
	}

	owner, err := api.ReadSupervisorLockOwner(lockPath)
	if err != nil {
		return windowsProductQuiescenceObservationV1{}, fmt.Errorf("supervisor lock is held or unavailable but its generation is unverified: %w", err)
	}
	if owner.PID <= 0 || strings.TrimSpace(owner.StartedAt) == "" {
		return windowsProductQuiescenceObservationV1{}, errors.New("supervisor lock owner generation is invalid")
	}
	ports, err := observe(ctx, stateDir, target, owner, frozen)
	if err != nil {
		return windowsProductQuiescenceObservationV1{}, err
	}
	return windowsProductQuiescenceObservationV1{
		Supervisor: windowsProductSupervisorSettlementV1{
			State:      windowsProductSupervisorGracefullySettled,
			Generation: &windowsProductSupervisorGenerationV1{PID: owner.PID, StartedAt: owner.StartedAt, IPCRequestVersion: 0},
		},
		Ports:    ports,
		GUIOwner: windowsProductGUIOwnerConfirmedAbsent,
	}, nil
}

// Each proof takes its own listener table. Reusing a status cache here could
// hide a rebind between preflight, settlement and recovery.
type windowsProductPortSnapshot func(context.Context) (map[int]int, error)

func (snapshot windowsProductPortSnapshot) observe(ctx context.Context, frozen []windowsProductIntentPortV1) (map[int]int, error) {
	if len(frozen) == 0 {
		return nil, nil
	}
	for _, intent := range frozen {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if intent.Port <= 0 || intent.Port > 65535 {
			return nil, fmt.Errorf("invalid frozen intent port %s/%d", intent.TaskName, intent.Port)
		}
	}
	owners, err := snapshot(ctx)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, errors.Join(err, ctxErr)
	}
	if err != nil {
		return nil, err
	}
	if owners == nil {
		return nil, errors.New("loopback port owner snapshot unavailable")
	}
	return owners, nil
}

func observeWindowsProductIntentPorts(ctx context.Context, target string, frozen []windowsProductIntentPortV1, requireUnbound bool) ([]windowsProductPortSettlementV1, error) {
	rows, _, err := observeWindowsProductIntentPortsWithInputs(ctx, target, frozen, requireUnbound, api.LoopbackPortOwnersSnapshotContext, process.LookupPIDHandleIdentity)
	return rows, err
}

// Exact native anchors are local observation data, not persisted settlements or
// termination authority. Every image-only sibling uses this one ordered loop.
func observeWindowsProductIntentPortsWithInputs(ctx context.Context, target string, frozen []windowsProductIntentPortV1, requireUnbound bool, snapshot windowsProductPortSnapshot, nativeIdentity func(int) (process.PIDHandleIdentity, error)) ([]windowsProductPortSettlementV1, []process.PIDHandleIdentity, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if snapshot == nil || nativeIdentity == nil {
		return nil, nil, errors.New("image-only observation inputs unavailable")
	}
	owners, err := snapshot.observe(ctx, frozen)
	if err != nil {
		return nil, nil, fmt.Errorf("probe frozen intent ports: %w", err)
	}
	rows := make([]windowsProductPortSettlementV1, 0, len(frozen))
	anchors := make([]process.PIDHandleIdentity, 0, len(frozen))
	for _, intent := range frozen {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		pid, bound := owners[intent.Port]
		if !bound {
			rows = append(rows, windowsProductPortSettlementV1{TaskName: intent.TaskName, Port: intent.Port, PreState: windowsProductPortUnbound, PostUnbound: requireUnbound})
			anchors = append(anchors, process.PIDHandleIdentity{})
			continue
		}
		if requireUnbound {
			return nil, nil, fmt.Errorf("known-absent supervisor has bound frozen intent port %s/%d owned by PID %d", intent.TaskName, intent.Port, pid)
		}
		if pid <= 0 {
			return nil, nil, fmt.Errorf("frozen intent port %s/%d returned an invalid owner PID %d", intent.TaskName, intent.Port, pid)
		}
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		identity, err := nativeIdentity(pid)
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, nil, errors.Join(err, ctxErr)
		}
		if err != nil {
			return nil, nil, fmt.Errorf("resolve frozen intent port %s/%d owner PID %d: %w", intent.TaskName, intent.Port, pid, err)
		}
		if identity.PID != pid || identity.StartedAt.IsZero() {
			return nil, nil, fmt.Errorf("frozen intent port %s/%d owner generation unavailable", intent.TaskName, intent.Port)
		}
		if !samePath(identity.ExecutablePath, target) {
			return nil, nil, fmt.Errorf("frozen intent port %s/%d owner PID %d image %s differs from canonical target %s", intent.TaskName, intent.Port, pid, identity.ExecutablePath, target)
		}
		rows = append(rows, windowsProductPortSettlementV1{TaskName: intent.TaskName, Port: intent.Port, PreState: windowsProductPortCanonicalOwned, PrePID: pid})
		anchors = append(anchors, identity)
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	return rows, anchors, nil
}

func admitV5UpgradeCandidate(path string) (UpgradeCandidateV1, error) {
	if err := binaryadmission.AdmitWindowsGUI(path); err != nil {
		return UpgradeCandidateV1{}, fmt.Errorf("admit Windows product PE: %w", err)
	}
	version, commit, buildDate, err := legacyRuntimeUpgradeMetadata()
	if err != nil {
		return UpgradeCandidateV1{}, err
	}
	hash, err := hashFile(path)
	if err != nil {
		return UpgradeCandidateV1{}, fmt.Errorf("hash staged product binary: %w", err)
	}
	return UpgradeCandidateV1{
		Admission: UpgradeAdmissionLocalProduct,
		Version:   version,
		Commit:    commit,
		BuildDate: buildDate,
		SHA256:    hex.EncodeToString(hash),
	}, nil
}

// legacyRuntimeUpgradeMetadata is confined to the historical single-image
// compatibility control path. New Windows product-pair admission never calls
// it and derives all receipt identity from the two candidate PE resources.
func legacyRuntimeUpgradeMetadata() (version, commit, buildDate string, err error) {
	version, commit, buildDate = buildinfo.Get()
	for _, field := range []struct{ name, value string }{
		{name: "version", value: version}, {name: "commit", value: commit}, {name: "build_date", value: buildDate},
	} {
		trimmed := strings.TrimSpace(field.value)
		if trimmed == "" || strings.EqualFold(trimmed, "dev") || strings.EqualFold(trimmed, "unknown") {
			return "", "", "", fmt.Errorf("admit legacy runtime upgrade: %s is placeholder %q", field.name, field.value)
		}
	}
	return version, commit, buildDate, nil
}

func verifyV5UpgradeCanonical(path string, candidate UpgradeCandidateV1) error {
	if err := binaryadmission.AdmitWindowsGUI(path); err != nil {
		return fmt.Errorf("re-admit promoted Windows product PE: %w", err)
	}
	hash, err := hashFile(path)
	if err != nil {
		return fmt.Errorf("hash promoted canonical binary: %w", err)
	}
	if got := hex.EncodeToString(hash); got != candidate.SHA256 {
		return fmt.Errorf("canonical SHA-256 mismatch: got %s want %s", got, candidate.SHA256)
	}
	return nil
}

func admitV5UpgradePrior(path string) (string, error) {
	if err := binaryadmission.AdmitWindowsUpgradePrior(path); err != nil {
		return "", err
	}
	hash, err := hashFile(path)
	if err != nil {
		return "", fmt.Errorf("hash prior canonical binary: %w", err)
	}
	return hex.EncodeToString(hash), nil
}

func verifyV5UpgradePrior(path, expectedSHA256 string) error {
	if err := binaryadmission.AdmitWindowsUpgradePrior(path); err != nil {
		return err
	}
	hash, err := hashFile(path)
	if err != nil {
		return err
	}
	if got := hex.EncodeToString(hash); got != expectedSHA256 {
		return fmt.Errorf("prior SHA-256 mismatch: got %s want %s", got, expectedSHA256)
	}
	return nil
}

// stageV5UpgradeBinary copies the running candidate into the canonical target
// directory before rename-aside. MoveFileEx cannot move a file across Windows
// volumes, while RenameAsideReplace's contract requires newSrc to be a sibling
// staged by the caller. copyExe provides the existing tempfile+atomic-rename
// pipeline, so a failed copy never exposes a partial .new file.
func stageV5UpgradeBinary(exe, target string) (string, error) {
	staged := target + ".new"
	if err := copySingleBinaryPlatformArtifact(exe, staged); err != nil {
		return "", err
	}
	return staged, nil
}

func cleanupUpgradeStagedProduct(stateDir, staged, expectedSHA256 string) error {
	present, err := inspectWindowsProductRecoveryLeaves(stateDir)
	if err != nil {
		return fmt.Errorf("UPGRADE_GUI_STAGE_CLEANUP_UNCONFIRMED: journal state unknown; preserve staged Product: %w", err)
	}
	if present {
		return nil
	} // A durable Product recovery journal may need the staged image.
	info, err := os.Lstat(staged)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || !info.Mode().IsRegular() {
		return fmt.Errorf("UPGRADE_GUI_STAGE_CLEANUP_UNCONFIRMED: staged Product identity unknown: %v", err)
	}
	actual, err := hashFile(staged)
	if err != nil || expectedSHA256 == "" || hex.EncodeToString(actual) != expectedSHA256 {
		return fmt.Errorf("UPGRADE_GUI_STAGE_CLEANUP_UNCONFIRMED: staged Product SHA-256 changed: %v", err)
	}
	if err := os.Remove(staged); err != nil {
		return fmt.Errorf("UPGRADE_GUI_STAGE_CLEANUP_UNCONFIRMED: remove exact staged Product: %w", err)
	}
	return nil
}

// buildV5UpgradeDeps constructs the production v5UpgradeDeps for the
// `mcphub install --upgrade` cold-restart flow.
//
// SEC-F1: the IPC dial path is the SID-based canonical resolver
// api.SupervisorIPCAddress(stateDir) — the SAME pipe the supervisor LISTENS
// on (supervise_pipe_windows.go → api.SupervisorIPCAddress) and the same pipe
// the status/exit clients dial. The previous wiring built
// `\\.\pipe\mcphub-supervisor-<USERNAME>` via superviseIPCPipePath, but the
// listener keys the pipe NAME off the kernel-authoritative user SID
// (S-1-5-21-…), not the USERNAME env var (PR #212 r3 SID-consistency
// migration). USERNAME ≠ SID, so every quiesce-timers/exit{graceful} handshake
// dialed a pipe no supervisor listened on, timed out, and fell through to the
// force-kill fallback — bypassing the graceful drain and opening the
// orphan-daemon window the quiesce path exists to avoid (it surfaced in the
// field as "supervisor won't restart after install --upgrade; recovery needs
// manual schtasks /Run").
//
// stateDir is passed through so the test-isolation discriminator
// (api.EnableSupervisorIPCTestPipeIsolation) can redirect the dial onto a per-
// test pipe; production ignores the arg and always derives the SID.
func buildV5UpgradeDeps(canonicalTarget, stateDir string) *v5UpgradeDeps {
	return &v5UpgradeDeps{
		// Force-kill identity is transaction-bound to the canonical target,
		// never to the updater image returned by os.Executable.
		exePath:             canonicalTarget,
		supervisorLockDir:   filepath.Join(stateDir, "supervisor.lock"),
		pipePath:            api.SupervisorIPCAddress(stateDir),
		readSupervisorOwner: api.ReadSupervisorLockOwner,
		sendIPC:             sendIPCWithResponse,
		sendIPCPeer:         sendIPCWithResponseForPeer,
	}
}

func windowsProductPairRecoveryRuntimeRequest(ctx context.Context, stateDir, cliPath, windowlessPath string) windowsProductPairRecoveryRequest {
	return windowsProductPairRecoveryRuntimeRequestWithJournal(ctx, stateDir, cliPath, windowlessPath,
		WindowsProductJournalAllowance{maxEncodedBytes: defaultWindowsProductJournalMaxBytes}, nil)
}

func windowsProductPairRecoveryRuntimeRequestWithJournal(ctx context.Context, stateDir, cliPath, windowlessPath string, allowance WindowsProductJournalAllowance, evidence *windowsProductJournalReadEvidence) windowsProductPairRecoveryRequest {
	if evidence == nil {
		evidence = &windowsProductJournalReadEvidence{}
	}
	deps := buildV5UpgradeDeps(cliPath, stateDir)
	return windowsProductPairRecoveryRequest{
		JournalAllowance: allowance, journalReadEvidence: evidence,
		Context:        ctx,
		StateDir:       stateDir,
		CLIPath:        cliPath,
		WindowlessPath: windowlessPath,
		SettleSuccessor: func(string) error {
			err := deps.ForceKillSupervisor(deps.pipePath)
			if isAlreadyExitedError(err) {
				return nil
			}
			return err
		},
		ObservePriorReady: func(ctx context.Context, binaryPath, sha256 string) (bool, error) {
			ready, err := deps.probeUpgradeReadyOnce(ctx, binaryPath, UpgradeCandidateV1{SHA256: sha256}, false)
			if errors.Is(err, os.ErrNotExist) || errors.Is(err, process.ErrProcessNotFound) {
				return false, nil
			}
			return ready, err
		},
		RestartPrior: deps.StartSupervisor,
		WaitPriorReady: func(ctx context.Context, binaryPath, sha256 string) error {
			return deps.WaitSupervisorReady(ctx, defaultSupervisorLockReleaseTimeout, binaryPath, UpgradeCandidateV1{SHA256: sha256})
		},
	}
}

type pendingRuntimeCause string

const (
	pendingRuntimeUnavailable pendingRuntimeCause = "CURRENT_TARGET_UNAVAILABLE"
	pendingRuntimeInvalid     pendingRuntimeCause = "CURRENT_TARGET_INVALID"
	pendingRuntimeChanged     pendingRuntimeCause = "CURRENT_INTENT_CHANGED"
	pendingRuntimeMismatch    pendingRuntimeCause = "CURRENT_TARGET_MISMATCH"
	pendingRuntimeMaterial    pendingRuntimeCause = "PRIOR_MATERIAL_MISMATCH"
	pendingRuntimeReadiness   pendingRuntimeCause = "PRIOR_READINESS_FAILED"
	pendingRuntimeHistorical  pendingRuntimeCause = "HISTORICAL_COHORT_UNCONFIRMED"
	pendingRuntimeCleanup     pendingRuntimeCause = "RUNTIME_CLEANUP_FAILED"
)

type pendingRuntimeReceiving struct {
	intentSHA256, stopSHA256, guiSHA256 string
	generation                          uint64
	observedAt                          time.Time
}

func (r *pendingRuntimeReceiving) projection() string {
	if r == nil || !validLowerHexSHA256(r.intentSHA256) || !validLowerHexSHA256(r.stopSHA256) || !validLowerHexSHA256(r.guiSHA256) || r.observedAt.IsZero() {
		return "; runtime_basis=current-intent; runtime_snapshot=UNAVAILABLE"
	}
	return fmt.Sprintf("; runtime_basis=current-intent; runtime_intent_sha256=%s; runtime_stop_sha256=%s; runtime_gui_sha256=%s; runtime_intent_generation=%d; runtime_observed_at=%s", r.intentSHA256, r.stopSHA256, r.guiSHA256, r.generation, r.observedAt.UTC().Format(time.RFC3339Nano))
}

type pendingRuntimeError struct {
	kind      pendingRuntimeCause
	receiving *pendingRuntimeReceiving
	cause     error
}

func (e *pendingRuntimeError) Error() string {
	return "E_WINDOWS_PRODUCT_RECOVERY_PENDING: " + currentPendingRuntimeStage + pendingRuntimeProjection(e, e.receiving)
}
func (e *pendingRuntimeError) GoString() string { return e.Error() }
func (e *pendingRuntimeError) Unwrap() error {
	return errors.Join(ErrWindowsProductRecoveryPending, e.cause)
}

// Closed cause values are standard errors.Is targets; matching traverses every
// retained Join branch instead of selecting the first error of this type.
func (kind pendingRuntimeCause) Error() string { return string(kind) }
func (e *pendingRuntimeError) Is(target error) bool {
	kind, ok := target.(pendingRuntimeCause)
	return ok && e != nil && e.kind == kind
}

func pendingRuntimeFailure(kind pendingRuntimeCause, receiving *pendingRuntimeReceiving, cause error) error {
	return &pendingRuntimeError{kind: kind, receiving: receiving, cause: cause}
}

func pendingRuntimeStopsRecovery(err error) bool {
	return errors.Is(err, pendingRuntimeChanged) || errors.Is(err, pendingRuntimeCleanup) || errors.Is(err, errUpgradeGUIObservationRelease)
}

// The acquiring owner retains the primary first and classifies actual cleanup
// before any higher-level wrapper can obscure its fatal meaning.
func pendingRuntimeCloseError(primary error, receiving *pendingRuntimeReceiving, cleanup error) error {
	if cleanup == nil {
		return primary
	}
	if !errors.Is(cleanup, pendingRuntimeCleanup) {
		cleanup = pendingRuntimeFailure(pendingRuntimeCleanup, receiving, cleanup)
	}
	return errors.Join(primary, cleanup)
}

type pendingRuntimeExpectation struct {
	intent     *api.SupervisorRuntimeIntent
	receiving  *pendingRuntimeReceiving
	now        func() time.Time
	observe    func(context.Context, time.Time) (*api.SupervisorRuntimeIntent, error)
	observeGUI func() (api.GUIOwnerControl, error)
}

func pendingGUIControlSnapshot() (api.GUIOwnerControl, error) {
	var control api.GUIOwnerControl
	err := api.NewAPI().WithGUIOwnerControl(func(current api.GUIOwnerControl) error {
		control = current
		if current.AutorunEnabled != nil {
			enabled := *current.AutorunEnabled
			control.AutorunEnabled = &enabled
		}
		return nil
	})
	return control, err
}

func capturePendingRuntimeExpectation(ctx context.Context, now func() time.Time, observe func(context.Context, time.Time) (*api.SupervisorRuntimeIntent, error), observeGUI func() (api.GUIOwnerControl, error), receiving *pendingRuntimeReceiving) (*pendingRuntimeExpectation, error) {
	if ctx == nil || now == nil || observe == nil || observeGUI == nil || receiving == nil {
		return nil, pendingRuntimeFailure(pendingRuntimeUnavailable, receiving, nil)
	}
	// Settings is observed and released before acquiring intent; no lock spans IPC.
	control, err := observeGUI()
	if err != nil {
		return nil, pendingRuntimeFailure(pendingRuntimeUnavailable, receiving, err)
	}
	intent, err := observe(ctx, now())
	if errors.Is(err, api.ErrSupervisorRuntimeIntentUnavailable) {
		return nil, pendingRuntimeFailure(pendingRuntimeUnavailable, receiving, err)
	}
	if err != nil || intent == nil {
		return nil, pendingRuntimeFailure(pendingRuntimeInvalid, receiving, err)
	}
	if !validLowerHexSHA256(intent.SHA256) || !validLowerHexSHA256(intent.StopSHA256) || intent.Ports == nil || intent.ObservedAt.IsZero() {
		return nil, pendingRuntimeFailure(pendingRuntimeInvalid, receiving, nil)
	}
	guiRaw, err := json.Marshal(control)
	if err != nil {
		return nil, pendingRuntimeFailure(pendingRuntimeInvalid, receiving, err)
	}
	guiHash := sha256.Sum256(guiRaw)
	*receiving = pendingRuntimeReceiving{intentSHA256: intent.SHA256, stopSHA256: intent.StopSHA256, guiSHA256: hex.EncodeToString(guiHash[:]), generation: intent.Generation, observedAt: intent.ObservedAt}
	if err := control.ValidateAutomaticStart(); err != nil {
		return nil, pendingRuntimeFailure(pendingRuntimeMismatch, receiving, err)
	}
	return &pendingRuntimeExpectation{intent: intent, receiving: receiving, now: now, observe: observe, observeGUI: observeGUI}, nil
}

func (e *pendingRuntimeExpectation) validate(ctx context.Context) error {
	if e == nil || e.intent == nil || e.receiving == nil {
		return pendingRuntimeFailure(pendingRuntimeUnavailable, nil, nil)
	}
	current, err := capturePendingRuntimeExpectation(ctx, e.now, e.observe, e.observeGUI, new(pendingRuntimeReceiving))
	if err != nil {
		return pendingRuntimeFailure(pendingRuntimeChanged, e.receiving, err)
	}
	if e.receiving.intentSHA256 != current.receiving.intentSHA256 || e.receiving.stopSHA256 != current.receiving.stopSHA256 || e.receiving.guiSHA256 != current.receiving.guiSHA256 || e.receiving.generation != current.receiving.generation {
		return pendingRuntimeFailure(pendingRuntimeChanged, e.receiving, nil)
	}
	return nil
}

func (e *pendingRuntimeExpectation) validateFleet(observed []windowsProductIntentPortV1, owners []upgradeGUIPortOwner, supervisorPID int) error {
	if e == nil || e.receiving == nil {
		return pendingRuntimeFailure(pendingRuntimeUnavailable, nil, nil)
	}
	if e.intent == nil || supervisorPID <= 0 || len(e.intent.Ports) != len(observed) || len(observed) != len(owners) {
		return pendingRuntimeFailure(pendingRuntimeMismatch, e.receiving, nil)
	}
	want := make(map[string]api.SupervisorFrozenPort, len(e.intent.Ports))
	for _, row := range e.intent.Ports {
		want[row.TaskName] = row
	}
	for i, row := range observed {
		expected, ok := want[row.TaskName]
		owner := owners[i]
		if !ok || expected.Port != row.Port || expected.ArgvSHA256 != row.ArgvSHA256 || owner.TaskName != row.TaskName || owner.Port != row.Port {
			return pendingRuntimeFailure(pendingRuntimeMismatch, e.receiving, nil)
		}
		if e.intent.Stopped[row.TaskName] {
			if owner.PID != 0 {
				return pendingRuntimeFailure(pendingRuntimeMismatch, e.receiving, nil)
			}
		} else if owner.PID <= 0 || owner.StartedAt.IsZero() || owner.ParentPID != supervisorPID || owner.ArgvSHA256 != row.ArgvSHA256 {
			return pendingRuntimeFailure(pendingRuntimeMismatch, e.receiving, nil)
		}
		delete(want, row.TaskName)
	}
	if len(want) != 0 {
		return pendingRuntimeFailure(pendingRuntimeMismatch, e.receiving, nil)
	}
	return nil
}

// The existing query/synchronize owner separates failure to acquire from
// identity or close failure. Only original OpenProcess absence with no acquired
// resource is absence; a close error can never be reclassified as process exit.
func lookupPendingHistoricalIdentity(pid int) (process.PIDHandleIdentity, error) {
	return lookupPendingHistoricalIdentityWithHold(pid, process.HoldPIDForObservation)
}

func lookupPendingHistoricalIdentityWithHold(pid int, hold func(int) (process.HeldPIDObservation, error)) (process.PIDHandleIdentity, error) {
	if pid <= 0 || hold == nil {
		return process.PIDHandleIdentity{}, errors.New("historical PID/observation owner unavailable")
	}
	held, err := hold(pid)
	if held == nil {
		if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
			return process.PIDHandleIdentity{}, process.ErrProcessNotFound
		}
		return process.PIDHandleIdentity{}, errors.Join(err, errors.New("historical query handle unavailable"))
	}
	if err != nil {
		return process.PIDHandleIdentity{}, pendingRuntimeCloseError(err, nil, held.Close())
	}
	identity, identityErr := held.Identity()
	closeErr := held.Close()
	if identityErr != nil || closeErr != nil {
		return process.PIDHandleIdentity{}, pendingRuntimeCloseError(identityErr, nil, closeErr)
	}
	return identity, nil
}

// An old port becoming free is not a process-closure proof, nor is a later
// occupant a stop target. A reused historical daemon PID without creation
// evidence remains unknown. Only actual absent PIDs or the genuinely observed
// original supervisor/current managed cohort can discharge these obligations.
func validatePendingHistoricalCohort(ctx context.Context, journal windowsProductRecoveryJournalV3, supervisor api.SupervisorLockOwner, owners []upgradeGUIPortOwner, lookup func(int) (process.PIDHandleIdentity, error)) error {
	if ctx == nil || journal.PreSettlement == nil || lookup == nil {
		return errors.New("historical cohort observation unavailable")
	}
	// The original owner already acquired and bound closure before promotion.
	// Reuse that receipt; later PID/port reuse cannot invalidate completed work.
	if journal.PriorFleetReaped {
		if err := validateWindowsProductRecoveryJournalV3(journal); err != nil {
			return err
		}
		return nil
	}
	original := journal.PreSettlement.Supervisor.Generation
	if original == nil {
		return errors.New("historical supervisor generation unavailable")
	}
	originalStarted, parseErr := time.Parse(time.RFC3339Nano, original.StartedAt)
	if parseErr != nil || originalStarted.IsZero() {
		return errors.New("historical supervisor creation time unavailable")
	}
	for _, row := range journal.PreSettlement.Ports {
		if err := ctx.Err(); err != nil {
			return err
		}
		if row.PreState == windowsProductPortUnbound && row.PrePID == 0 {
			continue
		}
		if row.PreState != windowsProductPortCanonicalOwned || row.PrePID <= 0 {
			return errors.New("historical port state unavailable")
		}
		identity, err := lookup(row.PrePID)
		if errors.Is(err, process.ErrProcessNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		if identity.PID != row.PrePID || identity.StartedAt.IsZero() || identity.ExecutablePath == "" {
			return errors.New("historical daemon native identity unavailable")
		}
		matched := false
		if supervisor.PID == original.PID && supervisor.StartedAt == original.StartedAt {
			for _, owner := range owners {
				if owner.TaskName == row.TaskName && owner.Port == row.Port && owner.PID == identity.PID && owner.ParentPID == supervisor.PID && owner.StartedAt.Equal(identity.StartedAt) && samePath(identity.ExecutablePath, journal.Product.Target) {
					matched = true
					break
				}
			}
		}
		if !matched {
			return errors.New("historical daemon generation or closure unconfirmed")
		}
	}
	if supervisor.PID == original.PID && supervisor.StartedAt == original.StartedAt {
		return nil
	}
	identity, err := lookup(original.PID)
	if errors.Is(err, process.ErrProcessNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if identity.PID != original.PID || identity.StartedAt.IsZero() || identity.ExecutablePath == "" {
		return errors.New("historical supervisor native identity unavailable")
	}
	if !identity.StartedAt.Equal(originalStarted) {
		return nil
	}
	return errors.New("historical supervisor generation remains")
}

func windowsCanonicalEntryRecoveryRuntimeRequest(ctx context.Context, stateDir, canonicalEntry, legacy string) (windowsProductRecoveryRequest, error) {
	allowance, err := resolveWindowsProductJournalAllowance()
	if err != nil {
		return windowsProductRecoveryRequest{}, err
	}
	return windowsCanonicalEntryRecoveryRequestForDomain(ctx, stateDir, canonicalEntry, legacy, false, allowance, nil)
}

func windowsCanonicalEntryRecoveryRequestForDomain(ctx context.Context, stateDir, canonicalEntry, legacy string, current bool, allowance WindowsProductJournalAllowance, evidence *windowsProductJournalReadEvidence) (windowsProductRecoveryRequest, error) {
	if evidence == nil {
		evidence = &windowsProductJournalReadEvidence{}
	}
	var productPath, entryPath, identityPath string
	if current {
		targets, err := binaryadmission.CanonicalEntryTargetsV2(canonicalEntry)
		if err != nil {
			return windowsProductRecoveryRequest{}, err
		}
		productPath, entryPath = targets.ProductPath, targets.CanonicalEntryPath
		// The selected journal arm admits its own exact typed identity target.
	} else {
		targets, err := binaryadmission.CanonicalEntryTargetsV1(canonicalEntry)
		if err != nil {
			return windowsProductRecoveryRequest{}, err
		}
		productPath, entryPath, identityPath = targets.ProductPath, targets.CanonicalEntryPath, targets.IdentityPath
	}
	req := windowsProductRecoveryRuntimeRequestWithJournal(ctx, stateDir, productPath, legacy, allowance, evidence)
	req.CanonicalEntryPath, req.IdentityPath = entryPath, identityPath
	req.Legacy = windowsProductPairRecoveryRuntimeRequestWithJournal(ctx, stateDir, canonicalEntry, legacy, allowance, evidence)
	if current {
		bindWindowsProductSuccessorQuiescence(&req, nil)
	}
	return req, nil
}
func recoverWindowsCanonicalEntryPriorRuntime(ctx context.Context, stateDir string, journal windowsProductRecoveryJournalV3, original *binaryadmission.WindowsCanonicalEntryPriorRuntimeV1) error {
	runtimePath := journal.Product.Target
	if original != nil {
		runtimePath = original.Artifact().Path
	}
	deps := buildV5UpgradeDeps(runtimePath, stateDir)
	deps.originalRuntime, deps.originalContext = original, ctx
	return recoverWindowsCanonicalEntryPriorRuntimeWithLaunch(ctx, stateDir, journal, original, deps.StartSupervisor,
		func(ctx context.Context, path, digest string) error {
			return deps.WaitSupervisorReady(ctx, defaultSupervisorLockReleaseTimeout, path, UpgradeCandidateV1{SHA256: digest})
		})
}

func recoverWindowsCanonicalEntryPriorRuntimeWithLaunch(ctx context.Context, stateDir string, journal windowsProductRecoveryJournalV3, original *binaryadmission.WindowsCanonicalEntryPriorRuntimeV1, start func(string) (SupervisorLaunch, error), ready func(context.Context, string, string) error) (retErr error) {
	if ctx == nil {
		return fmt.Errorf("%w: prior runtime recovery context unavailable", ErrWindowsProductRecoveryPending)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	switch journal.Mode {
	case WindowsProductPairModeSetup, WindowsProductPairModeCanonicalize:
		// These producers do not stop a prior runtime or persist its projection.
		return nil
	case WindowsProductPairModeUpgrade:
	default:
		return fmt.Errorf("%w: unsupported prior runtime recovery mode", ErrWindowsProductRecoveryIdentity)
	}
	if !hasCanonicalEntryArm(journal) || (journal.EntrySet != nil && journal.EntryBundle != nil) {
		return fmt.Errorf("%w: complete-set prior runtime recovery requires exactly one canonical entry arm", ErrWindowsProductRecoveryIdentity)
	}
	pre := journal.PreSettlement
	if pre == nil {
		return fmt.Errorf("%w: original runtime settlement is missing", ErrWindowsProductRecoveryPending)
	}
	path, digest, present, err := windowsProductRecoveryPriorRuntime(journal)
	if err != nil {
		return err
	}
	if !present {
		path = canonicalJournalEntryPath(journal)
	}
	if pre.Supervisor.State != windowsProductSupervisorKnownAbsent && pre.Supervisor.State != windowsProductSupervisorGracefullySettled {
		return fmt.Errorf("%w: unsupported prior supervisor state", ErrWindowsProductRecoveryIdentity)
	}
	if pre.Supervisor.State == windowsProductSupervisorGracefullySettled || pre.GUIOwner == windowsProductGUIOwnerConfirmedPresent {
		if !present || original == nil {
			return fmt.Errorf("%w: original recovery runtime view unavailable for a previously live runtime", ErrWindowsProductRecoveryPending)
		}
		if err := original.ValidateOriginal(ctx); err != nil {
			return err
		}
		artifact := original.Artifact()
		if !samePath(artifact.Path, path) || artifact.SHA256 != digest {
			return fmt.Errorf("%w: original runtime differs from journal-bound prior", ErrWindowsProductRecoveryIdentity)
		}
	}
	if pre.GUIOwner == windowsProductGUIOwnerConfirmedPresent {
		return recoverGUIOwnedPriorSettlementWithOriginal(ctx, stateDir, path, journal, nil, nil, original)
	}
	if pre.GUIOwner != windowsProductGUIOwnerConfirmedAbsent {
		return fmt.Errorf("%w: original GUI ownership is unknown", ErrWindowsProductRecoveryIdentity)
	}
	frozen := expandWindowsProductFrozenPorts(journal.FrozenPorts)
	current, err := observeWindowsProductPairQuiescence(ctx, stateDir, path, frozen)
	if err != nil {
		return err
	}
	if err := validateWindowsProductQuiescenceObservation(current, frozen); err != nil {
		return err
	}
	if current.Supervisor.State == windowsProductSupervisorKnownAbsent {
		if err := validateCanonicalEntryRuntimeAbsence(ctx, path, frozen, current); err != nil {
			return err
		}
		if pre.Supervisor.State == windowsProductSupervisorKnownAbsent {
			return ctx.Err()
		}
	} else if pre.Supervisor.State == windowsProductSupervisorKnownAbsent {
		return fmt.Errorf("%w: prior known-absent state changed", ErrWindowsProductRecoveryIdentity)
	}
	if start == nil || ready == nil {
		return fmt.Errorf("%w: prior supervisor launch operations unavailable", ErrWindowsProductRecoveryPending)
	}
	recorded := pre.Supervisor.Generation
	if recorded == nil {
		return fmt.Errorf("%w: recorded original supervisor is missing", ErrWindowsProductRecoveryIdentity)
	}
	if current.Supervisor.State == windowsProductSupervisorGracefullySettled {
		live := current.Supervisor.Generation
		if live.PID != recorded.PID || live.StartedAt != recorded.StartedAt {
			// A prior recovery may have restarted the original before its journal
			// was retired. Accept only that original image, independent and ready;
			// a different generation is never termination authority.
			held, err := process.HoldPIDForJobObservation(live.PID)
			if err != nil {
				return err
			}
			defer func() { retErr = errors.Join(retErr, held.Close()) }()
			proof := process.PIDIdentityProof{PID: live.PID, ExecutablePath: path, StartedAt: live.StartedAt, StartTolerance: time.Nanosecond}
			if err := held.VerifyIdentity(proof); err != nil {
				return err
			}
			if err := verifyUpgradePriorRuntimeHeld(ctx, original, held); err != nil {
				return err
			}
			if inJob, err := held.InAnyJob(); err != nil || inJob {
				return errors.Join(fmt.Errorf("%w: recovered supervisor independence unproved: member=%v", ErrWindowsProductRecoveryIdentity, inJob), err)
			}
			owner := api.SupervisorLockOwner{PID: live.PID, StartedAt: live.StartedAt}
			if err := waitCanonicalRecoveredSupervisorReady(ctx, stateDir, path, owner, held); err != nil {
				return err
			}
			ports, err := priorServingPorts(journal)
			if err != nil {
				return err
			}
			if err := waitPriorFleet(ctx, stateDir, path, owner, ports); err != nil {
				return err
			}
			return verifyUpgradePriorRuntimeHeld(ctx, original, held)
		}
		held, err := process.HoldPIDForTermination(recorded.PID)
		if err != nil {
			return err
		}
		defer func() { retErr = errors.Join(retErr, held.Close()) }()
		if err := held.VerifyIdentity(process.PIDIdentityProof{PID: recorded.PID, ExecutablePath: path, StartedAt: recorded.StartedAt}); err != nil {
			return err
		}
		if err := verifyUpgradePriorRuntimeHeld(ctx, original, held); err != nil {
			return err
		}
		if _, err := held.Terminate(); err != nil {
			return err
		}
	}
	// The recorded generation may already be gone. Proven current absence
	// permits a restart, but cannot itself satisfy an originally live state.
	if err := waitV5SupervisorLockReleased(ctx, defaultSupervisorLockReleaseTimeout, filepath.Join(stateDir, "supervisor.lock")); err != nil {
		return err
	}
	settled, err := observeWindowsProductPairQuiescence(ctx, stateDir, path, frozen)
	if err != nil {
		return err
	}
	if err := validateCanonicalEntryRuntimeAbsence(ctx, path, frozen, settled); err != nil {
		return err
	}
	if err := original.ValidateOriginal(ctx); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	launch, err := start(path)
	if err != nil {
		return errors.Join(ErrWindowsProductRecoveryPending, err, abortStartedSupervisor(launch))
	}
	return receiveStartedPriorSupervisor(ctx, launch, supervisorExpectation(stateDir, path, digest), &journal, func() error {
		return ready(ctx, path, digest)
	})
}

// Replayed recovery observes an existing generation; it has no creator launch
// binding. Read readiness only from that generation's actual native pipe peer.
func waitCanonicalRecoveredSupervisorReady(ctx context.Context, stateDir, path string, owner api.SupervisorLockOwner, held process.HeldPIDJobObservation) error {
	if ctx == nil || held == nil {
		return fmt.Errorf("%w: recovered supervisor observation unavailable", ErrWindowsProductRecoveryPending)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	peer, err := api.ObserveSupervisorProcessIdentityV1(owner.PID)
	if err != nil {
		return err
	}
	if err := api.ValidateSupervisorStatusServerIdentityV1(owner, peer, peer.UserSID, peer.SessionID, path); err != nil {
		return fmt.Errorf("%w: recovered supervisor peer: %w", ErrWindowsProductRecoveryIdentity, err)
	}
	proof := process.PIDIdentityProof{PID: owner.PID, ExecutablePath: path, StartedAt: owner.StartedAt, StartTolerance: time.Nanosecond}
	if err := held.VerifyIdentity(proof); err != nil {
		return err
	}
	limit, cancel := context.WithTimeout(ctx, defaultSupervisorLockReleaseTimeout)
	defer cancel()
	for {
		readiness, err := api.ReadSupervisorControlReadinessForPeerFromStateDir(limit, stateDir, owner, peer)
		if err != nil {
			return err
		}
		if readiness.ReconcileReadyPresent && readiness.ReconcileReadyValid && readiness.ReconcileReady {
			return held.VerifyIdentity(proof)
		}
		select {
		case <-limit.Done():
			return limit.Err()
		case <-time.After(supervisorReadyPollInterval):
		}
	}
}

func validateCanonicalEntryRuntimeAbsence(ctx context.Context, path string, frozen []windowsProductIntentPortV1, observation windowsProductQuiescenceObservationV1) error {
	if observation.Supervisor.State != windowsProductSupervisorKnownAbsent || observation.GUIOwner != windowsProductGUIOwnerConfirmedAbsent || !observation.SupervisorLockReleased {
		return fmt.Errorf("%w: original runtime absence unproved", ErrWindowsProductRecoveryPending)
	}
	if err := validateWindowsProductQuiescenceObservation(observation, frozen); err != nil {
		return err
	}
	// The lock/port and GUI observations do not own the tray role. Also refuse
	// an unbound supervisor process before accepting absence or restarting.
	rows, err := api.NewAPI().ListMatchingProcessesContext(ctx, []string{"mcphub.exe", "mcphub-windowless.exe"})
	if err != nil {
		return err
	}
	for _, row := range rows {
		if err := ctx.Err(); err != nil {
			return err
		}
		role := supervisorCommandLineSubcommand(row.Cmdline)
		if role != "gui" && role != "tray" && role != "supervise" {
			continue
		}
		identity, err := process.LookupPIDHandleIdentity(row.PID)
		if err != nil {
			return err
		}
		if samePath(identity.ExecutablePath, path) {
			return fmt.Errorf("%w: original runtime process still exists", ErrWindowsProductRecoveryPending)
		}
	}
	return ctx.Err()
}

func windowsProductRecoveryPriorRuntime(j windowsProductRecoveryJournalV3) (path, digest string, present bool, err error) {
	if j.EntryBundle != nil {
		prior := canonicalJournalPriorRuntime(j)
		if prior == nil {
			return "", "", false, errors.New("current recovery has no bound original prior runtime")
		}
		return prior.Path, prior.SHA256, prior.Present, nil
	}
	if j.EntrySet == nil {
		return j.Product.Target, j.Product.PriorSHA256, j.Product.PriorPresent, nil
	}
	if j.EntrySet.PriorRuntime == nil {
		return "", "", false, errors.New("complete-set recovery has no bound original prior runtime")
	}
	prior := j.EntrySet.PriorRuntime
	return prior.Path, prior.SHA256, prior.Present, nil
}
func windowsProductRecoveryRuntimeRequest(ctx context.Context, stateDir, productPath, legacyWindowlessPath string) windowsProductRecoveryRequest {
	return windowsProductRecoveryRuntimeRequestWithJournal(ctx, stateDir, productPath, legacyWindowlessPath,
		WindowsProductJournalAllowance{maxEncodedBytes: defaultWindowsProductJournalMaxBytes}, nil)
}

func windowsProductRecoveryRuntimeRequestWithJournal(ctx context.Context, stateDir, productPath, legacyWindowlessPath string, allowance WindowsProductJournalAllowance, evidence *windowsProductJournalReadEvidence) windowsProductRecoveryRequest {
	if evidence == nil {
		evidence = &windowsProductJournalReadEvidence{}
	}
	deps := buildV5UpgradeDeps(productPath, stateDir)
	legacy := windowsProductPairRecoveryRuntimeRequestWithJournal(ctx, stateDir, productPath, legacyWindowlessPath, allowance, evidence)
	req := windowsProductRecoveryRequest{
		JournalAllowance: allowance, journalReadEvidence: evidence,
		Context: ctx, StateDir: stateDir, ProductPath: productPath, PendingRuntime: new(pendingRuntimeReceiving),
		RecoverPriorSettlementOriginal: func(ctx context.Context, journal windowsProductRecoveryJournalV3, original *binaryadmission.WindowsCanonicalEntryPriorRuntimeV1) error {
			return recoverWindowsCanonicalEntryPriorRuntime(ctx, stateDir, journal, original)
		},
		LegacyWindowlessPath: legacyWindowlessPath, Legacy: legacy,
		PreparePendingRuntime: func(ctx context.Context, journal windowsProductRecoveryJournalV3, receiving *pendingRuntimeReceiving) (func(context.Context, windowsProductRecoveryJournalV3) error, error) {
			if hasCanonicalEntryArm(journal) {
				return nil, nil
			} // new arm receives its original runtime through the typed callback
			expectation, err := capturePendingRuntimeExpectation(ctx, time.Now, func(ctx context.Context, now time.Time) (*api.SupervisorRuntimeIntent, error) {
				return api.ObserveSupervisorRuntimeIntent(ctx, filepath.Join(stateDir, "supervisor-intent.json"), now)
			}, pendingGUIControlSnapshot, receiving)
			if err != nil {
				return nil, err
			}
			if journal.PreSettlement.GUIOwner != windowsProductGUIOwnerConfirmedPresent {
				return nil, pendingRuntimeFailure(pendingRuntimeMismatch, receiving, errors.New("current runtime recovery requires its GUI-owned settlement owner"))
			}
			return func(ctx context.Context, journal windowsProductRecoveryJournalV3) error {
				priorPath, _, present, err := windowsProductRecoveryPriorRuntime(journal)
				if err != nil {
					return err
				}
				if !present {
					return errors.New("GUI-owned recovery has no original prior runtime")
				}
				return recoverGUIOwnedPriorSettlementForExpectation(ctx, stateDir, priorPath, journal, nil, expectation)
			}, nil
		},
		ReconcileCommitted: func(journal windowsProductRecoveryJournalV3) error {
			var matched bool
			var err error
			if journal.EntryBundle != nil {
				matched, err = reconcileCurrentEntryCommitReceipt(ctx, stateDir, journal, withWindowsProductDefaults(WindowsProductTxnDeps{PublishCommitted: windowsProductEventPublisher(stateDir)}))
			} else if journal.EntrySet != nil {
				matched, err = reconcileCanonicalEntryCommitReceipt(ctx, stateDir, journal, withWindowsProductDefaults(WindowsProductTxnDeps{PublishCommitted: windowsProductEventPublisher(stateDir)}))
			} else {
				matched, err = reconcileSettledWindowsProductReceipt(stateDir, productPath, journal)
			}
			if err != nil || !matched {
				return fmt.Errorf("committed Product receipt no longer matches: matched=%v error=%v", matched, err)
			}
			return nil
		},
		RecoverPriorSettlement: func(ctx context.Context, journal windowsProductRecoveryJournalV3) error {
			if hasCanonicalEntryArm(journal) {
				return fmt.Errorf("%w: complete-set recovery requires its original-runtime callback", ErrWindowsProductRecoveryPending)
			}
			runtimePath, runtimeSHA, present, err := windowsProductRecoveryPriorRuntime(journal)
			if err != nil {
				return err
			}
			if !present && hasCanonicalEntryArm(journal) {
				runtimePath = canonicalJournalEntryPath(journal)
			}
			priorDeps := buildV5UpgradeDeps(runtimePath, stateDir)
			if journal.Mode != WindowsProductPairModeUpgrade || journal.PreSettlement == nil {
				return nil
			}
			if journal.PreSettlement.GUIOwner == windowsProductGUIOwnerConfirmedPresent {
				return recoverGUIOwnedPriorSettlement(ctx, stateDir, runtimePath, journal, nil)
			}
			frozen := expandWindowsProductFrozenPorts(journal.FrozenPorts)
			current, err := observeWindowsProductPairQuiescence(ctx, stateDir, runtimePath, frozen)
			if err != nil {
				return err
			}
			pre := journal.PreSettlement
			switch pre.Supervisor.State {
			case windowsProductSupervisorKnownAbsent:
				if err := validateWindowsProductQuiescenceObservation(current, frozen); err != nil ||
					current.Supervisor.State != windowsProductSupervisorKnownAbsent {
					return fmt.Errorf("%w: prior known-absent state changed", ErrWindowsProductRecoveryIdentity)
				}
				return nil
			case windowsProductSupervisorGracefullySettled:
				recorded := pre.Supervisor.Generation
				if recorded == nil {
					return fmt.Errorf("%w: recorded prior generation is missing", ErrWindowsProductRecoveryIdentity)
				}
				if current.Supervisor.State == windowsProductSupervisorGracefullySettled {
					live := current.Supervisor.Generation
					if live == nil || live.PID != recorded.PID || live.StartedAt != recorded.StartedAt {
						return fmt.Errorf("%w: a different supervisor generation is live", ErrWindowsProductRecoveryIdentity)
					}
					held, err := process.HoldPIDForTermination(recorded.PID)
					if err != nil {
						return fmt.Errorf("%w: hold recorded prior generation: %v", ErrWindowsProductRecoveryIdentity, err)
					}
					defer held.Close()
					if err := held.VerifyIdentity(process.PIDIdentityProof{
						PID: recorded.PID, ExecutablePath: runtimePath, StartedAt: recorded.StartedAt,
					}); err != nil {
						return fmt.Errorf("%w: verify recorded prior generation: %v", ErrWindowsProductRecoveryIdentity, err)
					}
					if _, err := held.Terminate(); err != nil {
						return fmt.Errorf("settle recorded prior generation: %w", err)
					}
				} else if current.Supervisor.State != windowsProductSupervisorKnownAbsent {
					return fmt.Errorf("%w: prior generation state is ambiguous", ErrWindowsProductRecoveryIdentity)
				}
				if err := priorDeps.WaitSupervisorLockReleased(ctx, defaultSupervisorLockReleaseTimeout); err != nil {
					return err
				}
				ports := make([]int, 0, len(frozen))
				for _, row := range frozen {
					ports = append(ports, row.Port)
				}
				if len(ports) != 0 {
					if err := verifyPortsUnboundForUpgrade(ports, defaultPostForceKillPortVerifyTimeout); err != nil {
						return err
					}
				}
				launch, err := priorDeps.StartSupervisor(runtimePath)
				if err != nil {
					return errors.Join(ErrWindowsProductRecoveryPending, err, abortStartedSupervisor(launch))
				}
				return receiveStartedPriorSupervisor(ctx, launch, supervisorExpectation(stateDir, runtimePath, runtimeSHA), &journal, func() error {
					return priorDeps.WaitSupervisorReady(ctx, defaultSupervisorLockReleaseTimeout, runtimePath, UpgradeCandidateV1{SHA256: runtimeSHA})
				})
			default:
				return fmt.Errorf("%w: unsupported prior supervisor state", ErrWindowsProductRecoveryIdentity)
			}
		},
		ObserveSuccessorReady: func(ctx context.Context, path, digest string) (bool, error) {
			return deps.probeUpgradeReadyOnce(ctx, path, UpgradeCandidateV1{SHA256: digest}, true)
		},
		StartSupervisor: deps.StartSupervisor,
		WaitSupervisorReady: func(ctx context.Context, path, digest string) error {
			return deps.WaitSupervisorReady(ctx, defaultSupervisorLockReleaseTimeout, path, UpgradeCandidateV1{SHA256: digest})
		},
	}
	bindWindowsProductGUIRecoveryObservation(&req, windowsProductEventPublisher(stateDir), func(ctx context.Context, journal windowsProductRecoveryJournalV3) error {
		return restoreGUIOwnedForward(ctx, journal, nil)
	})
	return req
}

func bindAdoptedSupervisorRepairObservation(req *windowsProductRecoveryRequest) {
	bindWindowsProductGUIRecoveryObservation(req, windowsProductEventPublisher(req.StateDir), observeRepairedCommittedGUI)
}

func bindWindowsProductGUIRecoveryObservation(req *windowsProductRecoveryRequest, publish func(WindowsProductCommitEvent) (string, error), observe func(context.Context, windowsProductRecoveryJournalV3) error) {
	ctx, stateDir, allowance, evidence := req.Context, req.StateDir, req.JournalAllowance, req.journalReadEvidence
	req.RestoreSettledGUI = func(journal windowsProductRecoveryJournalV3) error {
		if journal.PreSettlement != nil && journal.PreSettlement.GUIOwner == windowsProductGUIOwnerConfirmedPresent {
			return observe(ctx, journal)
		}
		return nil
	}
	req.Deps.PublishCommitted = func(event WindowsProductCommitEvent) (string, error) {
		digest, err := publish(event)
		if err != nil {
			return digest, err
		}
		raw, original, err := readWindowsProductRecoveryJournal(ctx, filepath.Join(stateDir, WindowsProductRecoveryFileLeafV3), allowance)
		evidence.retain(windowsProductJournalReadOutcome{phase: "committed-publication", path: filepath.Join(stateDir, WindowsProductRecoveryFileLeafV3), allowance: allowance, original: original, readError: err})
		if err != nil {
			return digest, err
		}
		journal, err := decodeWindowsProductRecoveryJournalV3(raw)
		if err != nil {
			return digest, err
		}
		if journal.PreSettlement != nil && journal.PreSettlement.GUIOwner == windowsProductGUIOwnerConfirmedPresent {
			if err := observe(ctx, journal); err != nil {
				return digest, err
			}
		}
		return digest, nil
	}
}

type guiOwnedExactPriorReap struct {
	deps     *v5UpgradeDeps
	expected api.SupervisorLockOwner
}

func (r guiOwnedExactPriorReap) send(ctx context.Context, pipePath, command string, args map[string]any, timeoutMs int) (api.IPCResponse, error) {
	owner, err := r.deps.ownerReader()(r.deps.supervisorLockDir)
	if err != nil || owner != r.expected {
		return api.IPCResponse{}, fmt.Errorf("original supervisor generation changed before %s: %v", command, err)
	}
	return r.deps.ipcSender()(ctx, pipePath, r.expected, command, args, time.Duration(timeoutMs+5000)*time.Millisecond)
}

func (r guiOwnedExactPriorReap) QuiesceTimers(ctx context.Context, pipePath string, timeoutMs int) (api.IPCResponse, error) {
	return r.send(ctx, pipePath, "quiesce-timers", map[string]any{"timeout_ms": timeoutMs}, timeoutMs)
}

func (r guiOwnedExactPriorReap) ExitGraceful(ctx context.Context, pipePath string, timeoutMs int) (api.IPCResponse, error) {
	return r.send(ctx, pipePath, "exit", map[string]any{"graceful": true, "timeout_ms": timeoutMs}, timeoutMs)
}

func (r guiOwnedExactPriorReap) ForceKillSupervisor(string) error {
	return r.deps.forceKillSupervisorForOwner(r.expected)
}

func recoverGUIOwnedPriorSettlement(ctx context.Context, stateDir, productPath string, journal windowsProductRecoveryJournalV3, ownedLease gui.OwnedSingleInstanceLease) error {
	return recoverGUIOwnedPriorSettlementForExpectation(ctx, stateDir, productPath, journal, ownedLease, nil)
}

func recoverGUIOwnedPriorSettlementForExpectation(ctx context.Context, stateDir, productPath string, journal windowsProductRecoveryJournalV3, ownedLease gui.OwnedSingleInstanceLease, expectation *pendingRuntimeExpectation) error {
	return recoverGUIOwnedPriorSettlementWithOriginal(ctx, stateDir, productPath, journal, ownedLease, expectation, nil)
}

func recoverGUIOwnedPriorSettlementWithOriginal(ctx context.Context, stateDir, productPath string, journal windowsProductRecoveryJournalV3, ownedLease gui.OwnedSingleInstanceLease, expectation *pendingRuntimeExpectation, original *binaryadmission.WindowsCanonicalEntryPriorRuntimeV1) error {
	ops, err := buildGUIOwnedPriorRecoveryOps(ctx, stateDir, productPath, journal, ownedLease, expectation, original)
	if err != nil {
		return err
	}
	return recoverGUIOwnedPriorSettlementWithOps(ctx, journal, ops)
}

func buildGUIOwnedPriorRecoveryOps(ctx context.Context, stateDir, productPath string, journal windowsProductRecoveryJournalV3, ownedLease gui.OwnedSingleInstanceLease, expectation *pendingRuntimeExpectation, original *binaryadmission.WindowsCanonicalEntryPriorRuntimeV1) (guiOwnedPriorRecoveryOps, error) {
	selectedPath, selectedSHA, present, projectionErr := windowsProductRecoveryPriorRuntime(journal)
	if projectionErr != nil {
		return guiOwnedPriorRecoveryOps{}, projectionErr
	}
	if hasCanonicalEntryArm(journal) {
		if !present || !samePath(productPath, selectedPath) {
			return guiOwnedPriorRecoveryOps{}, errors.New("original GUI prior runtime projection differs from recovery target")
		}
	} else {
		selectedPath = productPath
	}
	deps := buildV5UpgradeDeps(productPath, stateDir)
	deps.originalRuntime, deps.originalContext = original, ctx
	frozen := expandWindowsProductFrozenPorts(journal.FrozenPorts)
	if expectation != nil {
		frozen = expandWindowsProductFrozenPorts(expectation.intent.Ports)
	}
	observationInputs := productionUpgradeGUIObservationInputs()
	if expectation != nil {
		observationInputs.PendingRuntime = expectation.receiving
		observationInputs.CurrentIdentity = lookupPendingHistoricalIdentity
	}
	capture := func(ctx context.Context, supervisorPID int) ([32]byte, []windowsProductIntentPortV1, []upgradeGUIPortOwner, error) {
		if expectation == nil {
			return captureUpgradeGUIPortOwners(ctx, stateDir, productPath, supervisorPID)
		}
		if err := expectation.validate(ctx); err != nil {
			return [32]byte{}, nil, nil, err
		}
		digestBytes, err := hex.DecodeString(expectation.intent.SHA256)
		if err != nil || len(digestBytes) != sha256.Size {
			return [32]byte{}, nil, nil, pendingRuntimeFailure(pendingRuntimeInvalid, expectation.receiving, err)
		}
		var digest [32]byte
		copy(digest[:], digestBytes)
		return captureUpgradeGUIPortOwnersFromSnapshot(ctx, productPath, supervisorPID, digest, frozen, observationInputs, api.LoopbackPortOwnersSnapshotContext, process.LookupProcessIdentitiesContext)
	}
	proveHistorical := func(ctx context.Context, supervisor api.SupervisorLockOwner, owners []upgradeGUIPortOwner) error {
		if expectation == nil {
			return nil
		}
		if err := validatePendingHistoricalCohort(ctx, journal, supervisor, owners, lookupPendingHistoricalIdentity); err != nil {
			return pendingRuntimeFailure(pendingRuntimeHistorical, expectation.receiving, err)
		}
		return nil
	}
	// A resumed attempt observes this generation; it never acquires its creator
	// capability or rewrites the original generation in the durable journal.
	var recoveredSupervisor *api.SupervisorLockOwner
	return guiOwnedPriorRecoveryOps{
		Readback: func(journal windowsProductRecoveryJournalV3) error {
			if expectation != nil {
				if err := expectation.validate(ctx); err != nil {
					return err
				}
			}
			if err := readbackGUIOwnedPriorWithOriginal(ctx, journal, original); err != nil {
				if expectation != nil {
					return pendingRuntimeFailure(pendingRuntimeMaterial, expectation.receiving, err)
				}
				return err
			}
			return nil
		},
		ObserveHealthy: func(ctx context.Context, journal windowsProductRecoveryJournalV3) (retErr error) {
			in := observationInputs
			if expectation != nil {
				in.PortOwners = func(ctx context.Context, _, _ string, pid int) ([32]byte, []windowsProductIntentPortV1, []upgradeGUIPortOwner, error) {
					return capture(ctx, pid)
				}
			}
			held, pairErr := observeUpgradeGUIOwnedPairHeldTopologyWithInputs(ctx, stateDir, productPath, in)
			if pairErr != nil {
				if pendingRuntimeStopsRecovery(pairErr) {
					return pairErr
				}
				var independentErr error
				held, independentErr = observeUpgradeGUIHeldTopologyWithInputs(ctx, stateDir, productPath, in)
				if independentErr != nil {
					return errors.Join(pairErr, independentErr)
				}
			}
			defer func() {
				closeErr := held.Close()
				if expectation != nil && closeErr != nil {
					retErr = pendingRuntimeCloseError(retErr, expectation.receiving, closeErr)
				} else {
					retErr = errors.Join(retErr, closeErr)
				}
			}()
			if original != nil {
				if err := verifyUpgradePriorRuntimeTopology(ctx, original, held); err != nil {
					return err
				}
			}
			if recoveredSupervisor != nil && held.SupervisorOwner != *recoveredSupervisor {
				return errors.New("recovered independent supervisor changed before GUI health")
			}
			if expectation == nil {
				return validateUpgradeGUIOwnedPriorHealth(journal, held)
			}
			if err := validateGUIOwnedPriorTasks(journal, held.TaskActions); err != nil {
				return pendingRuntimeFailure(pendingRuntimeMaterial, expectation.receiving, err)
			}
			if err := expectation.validateFleet(held.FrozenPorts, held.PortOwners, held.Identity.Supervisor.PID); err != nil {
				return err
			}
			if err := proveHistorical(ctx, held.SupervisorOwner, held.PortOwners); err != nil {
				return err
			}
			return expectation.validate(ctx)
		},
		Reservation: func(ctx context.Context) (gui.OwnedSingleInstanceLease, error) {
			return acquireGUIOwnedPriorReservation(ctx, ownedLease, guiOwnedPriorReservationOps{
				ProveNoGUIOrTray: func(ctx context.Context) error {
					processes, err := findRunningGUIsOnTargetContext(ctx, api.NewAPI(), productPath)
					if err != nil {
						return err
					}
					if len(processes) != 0 {
						return errors.New("target GUI process remains")
					}
					all, err := api.NewAPI().ListMatchingProcessesContext(ctx, []string{"mcphub.exe"})
					if err != nil {
						return err
					}
					for _, candidate := range all {
						if supervisorCommandLineSubcommand(candidate.Cmdline) != "tray" {
							continue
						}
						identity, err := process.LookupPIDHandleIdentity(candidate.PID)
						if err != nil {
							return err
						}
						if samePath(identity.ExecutablePath, productPath) {
							return errors.New("target tray process remains")
						}
					}
					path, err := resolveUpgradeGUIOwnerPath()
					if err != nil {
						return err
					}
					record, err := gui.ReadGUIOwnerRecord(path)
					if err != nil {
						return err
					}
					return proveUpgradeGUIOwnerEndpointAbsent(ctx, record, api.LoopbackPortOwnerPIDContext)
				},
				AcquireExact: func() (gui.OwnedSingleInstanceLease, error) {
					path, err := resolveUpgradeGUIOwnerPath()
					if err != nil {
						return nil, err
					}
					return gui.AcquireSingleInstanceLockOnlyAt(path)
				},
			})
		},
		SupervisorState: func(ctx context.Context, journal windowsProductRecoveryJournalV3) (result guiOwnedPriorSupervisorState, retErr error) {
			lockPath := filepath.Join(stateDir, "supervisor.lock")
			lock, err := api.AcquireSupervisorLockQuiet(lockPath)
			if err == nil {
				lock.Release()
				if _, portErr := observeWindowsProductIntentPorts(ctx, productPath, frozen, true); portErr != nil {
					return "", portErr
				}
				if err := proveHistorical(ctx, api.SupervisorLockOwner{}, nil); err != nil {
					return "", err
				}
				return guiOwnedPriorSupervisorAbsent, nil
			}
			owner, err := api.ReadSupervisorLockOwner(lockPath)
			if err != nil {
				return "", err
			}
			recorded := journal.PreSettlement.Supervisor.Generation
			if recorded == nil {
				return "", errors.New("original supervisor generation is missing")
			}
			sameGeneration := owner.PID == recorded.PID && owner.StartedAt == recorded.StartedAt
			if !sameGeneration && original == nil {
				return "", errors.New("original supervisor generation changed")
			}
			held, err := process.HoldPIDForJobObservation(owner.PID)
			if err != nil {
				return "", err
			}
			defer func() {
				closeErr := held.Close()
				if expectation != nil {
					retErr = pendingRuntimeCloseError(retErr, expectation.receiving, closeErr)
				} else if original != nil {
					retErr = errors.Join(retErr, closeErr)
				}
			}()
			if err := held.VerifyIdentity(process.PIDIdentityProof{PID: owner.PID, ExecutablePath: productPath, StartedAt: owner.StartedAt, StartTolerance: time.Nanosecond}); err != nil {
				return "", err
			}
			if original != nil {
				if err := verifyUpgradePriorRuntimeHeld(ctx, original, held); err != nil {
					return "", err
				}
			}
			inJob, err := held.InAnyJob()
			if err != nil || inJob != sameGeneration {
				return "", errors.Join(fmt.Errorf("prior supervisor Job membership unconfirmed: original=%v member=%v", sameGeneration, inJob), err)
			}
			sameUser, err := process.ProcessOwnerSIDMatchesCurrent(owner.PID)
			if err != nil || !sameUser {
				return "", fmt.Errorf("original supervisor user changed: %v", err)
			}
			identity, err := process.LookupProcessIdentity(owner.PID)
			if err != nil || !samePath(identity.ExecutablePath, productPath) || supervisorCommandLineSubcommand(identity.CommandLine) != "supervise" {
				return "", fmt.Errorf("original supervisor image or role changed: %v", err)
			}
			if !sameGeneration {
				if err := waitCanonicalRecoveredSupervisorReady(ctx, stateDir, productPath, owner, held); err != nil {
					return "", err
				}
				current, err := api.ReadSupervisorLockOwner(lockPath)
				if err != nil || current != owner {
					return "", errors.Join(errors.New("recovered independent supervisor changed during readiness"), err)
				}
				if err := verifyUpgradePriorRuntimeHeld(ctx, original, held); err != nil {
					return "", err
				}
				recoveredSupervisor = &owner
				return guiOwnedPriorSupervisorRecoveredIndependent, nil
			}
			return guiOwnedPriorSupervisorSame, nil
		},
		SettleSame: func(ctx context.Context, journal windowsProductRecoveryJournalV3) error {
			recorded := journal.PreSettlement.Supervisor.Generation
			if recorded == nil {
				return errors.New("original supervisor generation is missing")
			}
			expected := api.SupervisorLockOwner{PID: recorded.PID, StartedAt: recorded.StartedAt}
			ports := make([]int, 0, len(frozen))
			for _, row := range frozen {
				ports = append(ports, row.Port)
			}
			return api.ReapSupervisor(ctx, api.SupervisorReapOpts{
				PipePath: deps.pipePath, ExpectedPorts: ports,
				VerifyPortsUnbound: verifyPortsUnboundForUpgrade,
				IsAlreadyExited:    isAlreadyExitedError,
				Deps:               guiOwnedExactPriorReap{deps: deps, expected: expected},
			})
		},
		ProveAbsent: func(ctx context.Context, _ windowsProductRecoveryJournalV3) error {
			lock, err := api.AcquireSupervisorLockQuiet(filepath.Join(stateDir, "supervisor.lock"))
			if err != nil {
				return fmt.Errorf("supervisor lock remains held or unknown: %w", err)
			}
			lock.Release()
			if err := proveHistorical(ctx, api.SupervisorLockOwner{}, nil); err != nil {
				return err
			}
			_, err = observeWindowsProductIntentPorts(ctx, productPath, frozen, true)
			return err
		},
		StartSupervisor: func() (SupervisorLaunch, error) {
			if expectation != nil {
				if err := expectation.validate(ctx); err != nil {
					return nil, err
				}
			}
			return deps.StartSupervisor(productPath)
		},
		SupervisorExpected: supervisorExpectation(stateDir, selectedPath, selectedSHA),
		WaitSupervisorReady: func(ctx context.Context) error {
			if expectation != nil {
				if err := expectation.validate(ctx); err != nil {
					return err
				}
			}
			if err := deps.WaitSupervisorReady(ctx, defaultSupervisorLockReleaseTimeout, selectedPath, UpgradeCandidateV1{SHA256: selectedSHA}); err != nil {
				if expectation != nil {
					return pendingRuntimeFailure(pendingRuntimeReadiness, expectation.receiving, err)
				}
				return err
			}
			if expectation != nil {
				return expectation.validate(ctx)
			}
			return nil
		},
		ProveIndependent: func(ctx context.Context, journal windowsProductRecoveryJournalV3) error {
			limit, cancel := context.WithTimeout(ctx, defaultSupervisorLockReleaseTimeout)
			defer cancel()
			var lastErr error
			for {
				owner, err := api.ReadSupervisorLockOwner(filepath.Join(stateDir, "supervisor.lock"))
				if err != nil {
					return err
				}
				if owner.PID <= 0 || (journal.PreSettlement.Supervisor.Generation != nil && owner.PID == journal.PreSettlement.Supervisor.Generation.PID && owner.StartedAt == journal.PreSettlement.Supervisor.Generation.StartedAt) {
					return errors.New("independent prior supervisor generation was not created")
				}
				if recoveredSupervisor != nil && owner != *recoveredSupervisor {
					return errors.New("recovered independent supervisor changed before fleet proof")
				}
				held, err := process.HoldPIDForJobObservation(owner.PID)
				if err != nil {
					return err
				}
				identityErr := held.VerifyIdentity(process.PIDIdentityProof{PID: owner.PID, ExecutablePath: productPath, StartedAt: owner.StartedAt, StartTolerance: time.Nanosecond})
				if identityErr == nil && recoveredSupervisor != nil {
					identityErr = verifyUpgradePriorRuntimeHeld(limit, original, held)
				}
				inJob, jobErr := held.InAnyJob()
				closeErr := held.Close()
				if identityErr != nil || jobErr != nil || inJob || closeErr != nil {
					if expectation != nil {
						primary := errors.Join(identityErr, jobErr)
						if inJob {
							primary = errors.Join(primary, errors.New("independent supervisor remains in a Job"))
						}
						if primary != nil {
							primary = pendingRuntimeFailure(pendingRuntimeMismatch, expectation.receiving, primary)
						}
						return pendingRuntimeCloseError(primary, expectation.receiving, closeErr)
					}
					return fmt.Errorf("independent supervisor identity/Job unconfirmed: identity=%v job=%v member=%v close=%v", identityErr, jobErr, inJob, closeErr)
				}
				sameUser, err := process.ProcessOwnerSIDMatchesCurrent(owner.PID)
				if err != nil || !sameUser {
					return fmt.Errorf("independent supervisor user unconfirmed: %v", err)
				}
				identity, err := process.LookupProcessIdentity(owner.PID)
				if err != nil || !samePath(identity.ExecutablePath, productPath) || supervisorCommandLineSubcommand(identity.CommandLine) != "supervise" {
					return fmt.Errorf("independent supervisor image/role unconfirmed: %v", err)
				}
				_, observedFrozen, owners, err := capture(limit, owner.PID)
				if err == nil {
					if expectation == nil {
						err = validateGUIOwnedIndependentFleet(journal, observedFrozen, owners, owner.PID)
					} else {
						err = expectation.validateFleet(observedFrozen, owners, owner.PID)
						if err == nil {
							err = proveHistorical(limit, owner, owners)
						}
						if err == nil {
							err = expectation.validate(limit)
						}
					}
				}
				if err == nil {
					return nil
				}
				if pendingRuntimeStopsRecovery(err) {
					return err
				}
				lastErr = err
				select {
				case <-limit.Done():
					return fmt.Errorf("independent prior fleet did not match frozen running/stopped rows: %v: %w", lastErr, limit.Err())
				case <-time.After(200 * time.Millisecond):
				}
			}
		},
		StartGUI: func() error {
			if expectation != nil {
				if err := expectation.validate(ctx); err != nil {
					return err
				}
			}
			return autostart.StartOwnerForExpectedProduct(ctx, productPath)
		},
	}, nil
}

func restoreGUIOwnedForward(ctx context.Context, journal windowsProductRecoveryJournalV3, releaseLease func() error) error {
	return restoreGUIOwnedForwardWithObserver(ctx, journal, releaseLease, func(limit context.Context) error {
		return observeCommittedGUITopology(limit, journal)
	})
}

// This observer never starts a task or releases GUI ownership. Only the
// normal forward recovery route may decide to relaunch an absent GUI.
func observeRepairedCommittedGUI(ctx context.Context, journal windowsProductRecoveryJournalV3) error {
	return checkGUIOwnedForwardWithObserver(ctx, journal, nil, func(limit context.Context) error {
		return observeCommittedGUITopology(limit, journal)
	}, false)
}

func observeCommittedGUITopology(ctx context.Context, journal windowsProductRecoveryJournalV3) (retErr error) {
	stateDir := filepath.Dir(journal.Receipts.V3.Path)
	productPath := journal.Product.Target
	in := productionUpgradeGUIObservationInputs()
	held, pairErr := observeUpgradeGUIOwnedPairHeldTopologyWithInputs(ctx, stateDir, productPath, in)
	if pairErr != nil {
		if errors.Is(pairErr, errUpgradeGUIObservationRelease) {
			return pairErr
		}
		var independentErr error
		held, independentErr = observeUpgradeGUIHeldTopologyWithInputs(ctx, stateDir, productPath, in)
		if independentErr != nil {
			return errors.Join(pairErr, independentErr)
		}
	}
	defer func() { retErr = errors.Join(retErr, held.Close()) }()
	forward := journal
	forward.Tasks.Backups = make([]WindowsProductPairTaskBackup, 0, len(held.TaskActions))
	for _, task := range held.TaskActions {
		forward.Tasks.Backups = append(forward.Tasks.Backups, WindowsProductPairTaskBackup{TaskName: task.Name, SHA256: hex.EncodeToString(task.XMLSHA256[:])})
	}
	return validateUpgradeGUIOwnedPriorHealth(forward, held)
}

func restoreGUIOwnedForwardWithObserver(ctx context.Context, journal windowsProductRecoveryJournalV3, releaseLease func() error, observe func(context.Context) error) error {
	return checkGUIOwnedForwardWithObserver(ctx, journal, releaseLease, observe, true)
}

func checkGUIOwnedForwardWithObserver(ctx context.Context, journal windowsProductRecoveryJournalV3, releaseLease func() error, observe func(context.Context) error, allowStart bool) error {
	if journal.PreSettlement == nil || journal.PreSettlement.GUIOwner != windowsProductGUIOwnerConfirmedPresent ||
		(journal.Phase != WindowsProductRecoveryCommitDecided && journal.Phase != WindowsProductRecoverySettledCommit) {
		return fmt.Errorf("%w: forward GUI recovery has no committed GUI-owned obligation", ErrWindowsProductRecoveryPending)
	}
	if observe == nil {
		return fmt.Errorf("%w: forward GUI health observer unavailable", ErrWindowsProductRecoveryPending)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	limit, cancel := context.WithTimeout(ctx, defaultSupervisorLockReleaseTimeout)
	defer cancel()
	productPath := journal.Product.Target
	if digest, err := hashRecoveryFile(productPath); err != nil || digest != journal.Product.NewSHA256 {
		return fmt.Errorf("%w: committed Product readback differs: %v", ErrWindowsProductRecoveryPending, err)
	}
	if err := limit.Err(); err != nil {
		return fmt.Errorf("%w: committed GUI health observation: %w", ErrWindowsProductRecoveryPending, err)
	}
	lastHealthErr := observe(limit)
	if !allowStart {
		lastHealthErr = errors.Join(lastHealthErr, limit.Err())
		if lastHealthErr == nil {
			return nil
		}
		return &upgradeGUIForwardHealthError{
			predicate: upgradeGUIForwardHealthPredicate(lastHealthErr),
			summary:   "committed GUI/tray/fleet observation unconfirmed",
			observer:  lastHealthErr,
		}
	}
	if lastHealthErr == nil {
		return nil
	}
	if errors.Is(lastHealthErr, errUpgradeGUIObservationRelease) {
		return &upgradeGUIForwardHealthError{
			predicate: upgradeGUIForwardHealthPredicate(lastHealthErr),
			summary:   "GUI observation release unconfirmed",
			observer:  lastHealthErr,
		}
	}
	processes, err := findRunningGUIsOnTargetContext(limit, api.NewAPI(), productPath)
	if err != nil || len(processes) != 0 {
		observer := lastHealthErr
		if err != nil {
			observer = errors.Join(observer, err)
		}
		return &upgradeGUIForwardHealthError{
			predicate: upgradeGUIForwardHealthPredicate(lastHealthErr),
			summary:   "GUI present without forward fleet health or owner unknown",
			observer:  observer,
		}
	}
	if releaseLease != nil {
		if err := releaseLease(); err != nil {
			return fmt.Errorf("%w: release GUI reservation: %v", ErrWindowsProductRecoveryPending, err)
		}
	}
	path, err := resolveUpgradeGUIOwnerPath()
	if err != nil {
		return fmt.Errorf("%w: GUI lease path: %v", ErrWindowsProductRecoveryPending, err)
	}
	free, err := gui.ProbeSingleInstanceLockUnheld(path)
	if err != nil || !free {
		return fmt.Errorf("%w: GUI lease not free before canonical task: %v", ErrWindowsProductRecoveryPending, err)
	}
	if err := autostart.StartOwnerForExpectedProduct(limit, productPath); err != nil {
		return fmt.Errorf("%w: start canonical GUI task: %v", ErrWindowsProductRecoveryPending, err)
	}
	return waitUpgradeGUIForwardHealth(limit, func() error { return observe(limit) })
}

func waitUpgradeGUIForwardHealth(limit context.Context, observe func() error) error {
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for {
		lastHealthErr := observe()
		if lastHealthErr == nil {
			return nil
		}
		if errors.Is(lastHealthErr, errUpgradeGUIObservationRelease) {
			return &upgradeGUIForwardHealthError{
				predicate: upgradeGUIForwardHealthPredicate(lastHealthErr),
				summary:   "GUI observation release unconfirmed",
				observer:  lastHealthErr,
			}
		}
		select {
		case <-limit.Done():
			return &upgradeGUIForwardHealthError{
				predicate: upgradeGUIForwardHealthPredicate(lastHealthErr),
				summary:   "GUI/tray/fleet forward health unconfirmed",
				observer:  lastHealthErr,
				deadline:  limit.Err(),
			}
		case <-ticker.C:
		}
	}
}

// upgradeGUIForwardHealthError keeps private observer details in the error
// chain while exposing only the classified failure predicate in its text.
type upgradeGUIForwardHealthError struct {
	predicate string
	summary   string
	observer  error
	deadline  error
}

func (e *upgradeGUIForwardHealthError) Error() string {
	message := ErrWindowsProductRecoveryPending.Error() + ": " + e.summary
	if isUpgradeGUIForwardHealthPredicate(e.predicate) {
		message += "; last_failed_predicate=" + e.predicate
	}
	return message
}

func (e *upgradeGUIForwardHealthError) Unwrap() []error {
	if e.deadline == nil {
		return []error{ErrWindowsProductRecoveryPending, e.observer}
	}
	return []error{ErrWindowsProductRecoveryPending, e.observer, e.deadline}
}

const upgradeGUIForwardHealthUnclassified = "GUI_FORWARD_HEALTH_UNCLASSIFIED"

func upgradeGUIForwardHealthPredicateIDs() [7]string {
	return [7]string{
		"UPGRADE_GUI_IDENTITY_AMBIGUOUS", "UPGRADE_GUI_LOCK_PATH_MISMATCH",
		"UPGRADE_GUI_DUPLICATE", "UPGRADE_GUI_SUPERVISOR_INDEPENDENCE_UNPROVEN",
		"UPGRADE_GUI_PAIR_TOPOLOGY_UNPROVEN", "UPGRADE_GUI_TASK_DRIFT",
		"UPGRADE_GUI_PAIR_RECOVERY_UNCONFIRMED",
	}
}

func isUpgradeGUIForwardHealthPredicate(predicate string) bool {
	if predicate == upgradeGUIForwardHealthUnclassified {
		return true
	}
	for _, code := range upgradeGUIForwardHealthPredicateIDs() {
		if predicate == code {
			return true
		}
	}
	return false
}

// Only an exact ID on the last outer observation crosses the diagnostic
// boundary; nested probe text can contain other IDs and private values.
func upgradeGUIForwardHealthPredicate(err error) string {
	if err == nil {
		return "NONE"
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		var last error
		for _, child := range joined.Unwrap() {
			if child != nil {
				last = child
			}
		}
		if last == nil {
			return upgradeGUIForwardHealthUnclassified
		}
		err = last
	}
	message := err.Error()
	for _, candidate := range upgradeGUIForwardHealthPredicateIDs() {
		if strings.HasPrefix(message, candidate+": ") {
			return candidate
		}
	}
	return upgradeGUIForwardHealthUnclassified
}

// ---------------------------------------------------------------------------
// Kill-target identity gate (shared by v5UpgradeDeps.ForceKillSupervisor).
// ---------------------------------------------------------------------------

// processLookupIdentityFn is a test seam over process.LookupProcessIdentity.
// Production wires it to the real Windows implementation; tests inject a fake.
// It backs supervisorPIDIsLiveMcphubSupervisor's kill-target identity gate (bot
// PR #276 r3 P2).
var processLookupIdentityFn = process.LookupProcessIdentity

// killPIDViaTaskkillFn is a test seam over killPIDViaTaskkill so the
// supervisor-reaper identity-gate tests (bot PR #276 r3 P2) can observe WHICH
// PID — if any — the reaper would force-kill WITHOUT ever shelling `taskkill`
// against a real process. Production wires the real helper; a test swaps it to
// record the call. The interlock/reuse hazard tests must never actually kill
// anything (CLAUDE.md: the developer runs ~21 live production daemons under
// their supervisor), so the kill is mediated through this seam.
var killPIDViaTaskkillFn = killPIDViaTaskkill

// supervisorReapInstallDirFn is the test seam for the install-dir anchor of the
// kill-target identity gate's path check (Gate 4). Production resolves it to the
// directory of the running mcphub binary. Tests inject a deterministic dir so
// the path gate can be exercised without touching the real executable layout.
// An empty result disables Gate 4 — fail-open on the path axis only, never on
// the identity axes.
var supervisorReapInstallDirFn = defaultSupervisorReapInstallDir

// reapOwnerSIDMatchesCurrentFn is the test seam for the SEC-F3 owner-SID arm
// (Gate 5) of the kill-target identity gate. Production delegates to the single
// shared owner-SID helper process.ProcessOwnerSIDMatchesCurrent so the SID
// logic has one owner across api + cli + gui. Tests inject same-SID /
// different-SID / unverifiable verdicts without touching real process tokens.
var reapOwnerSIDMatchesCurrentFn = process.ProcessOwnerSIDMatchesCurrent

func defaultSupervisorReapInstallDir() string {
	exe := canonicalMcphubPath()
	if exe == "" {
		return ""
	}
	return filepath.Dir(exe)
}

// supervisorPIDIsLiveMcphubSupervisor validates that the PID recorded in
// supervisor.lock.owner.json is actually a LIVE mcphub supervisor process —
// the SAME process the sidecar was written for — before any caller
// force-kills it (bot PR #276 r3 P2; hardened to four-gate parity per the
// fable-5 #276 security review). It is the kill-target identity gate the
// supervisor reaper (v5UpgradeDeps.ForceKillSupervisor) consults.
//
// WHY this gate exists: the owner sidecar is best-effort and SURVIVES a
// supervisor crash (an OS-killed supervisor never tidies it). If that crashed
// supervisor's PID is later REUSED by an unrelated OS process, a reaper that
// blindly trusts the sidecar PID would `taskkill /F /T` that unrelated process.
// So the reaper must NAME and VALIDATE its target and refuse to kill anything
// that fails, treating a stale/reused/unrelated PID as "no supervisor to reap"
// (no-op), exactly as a genuinely-absent supervisor is treated.
//
// The four gates:
//
//	Gate 1 (image basename)  — mcphub(.exe), case-insensitive.
//	Gate 2 (argv token)      — argv[1] == "supervise" EXACTLY (token, not
//	                           substring).
//	Gate 3 (creation-time)   — the process's CreationDateUnix must PRECEDE the
//	                           StartedAt the sidecar recorded. A PID created AFTER
//	                           the sidecar write cannot be the process the sidecar
//	                           was written for, so it is a reuse — refuse.
//	Gate 4 (executable path)  — ExecutablePath under the mcphub install dir,
//	                           anchoring against a same-user attacker who spoofs
//	                           name+argv from another directory.
//	Gate 5 (owner SID)        — SEC-F3: the target's owner SID must equal the
//	                           current user's SID. A different-owner supervisor
//	                           (a multi-user host where an admin-token mcphub
//	                           could otherwise taskkill another user's
//	                           supervisor) is refused; an unverifiable owner
//	                           propagates as a reap failure. Mirrors the POSIX
//	                           reaper's UID gate (supervise_reaper_posix.go).
//
// Tri-state return:
//
//	(true,  nil) — proven live supervisor → kill.
//	(false, nil) — PROVEN not the supervisor (or a different-owner SID) → benign
//	               no-op.
//	(false, err) — UNPROVABLE: a transient lookup error OR an unverifiable owner
//	               SID means the reaper cannot prove the supervisor is gone, so
//	               it must propagate as a reap FAILURE rather than silently
//	               report success.
func supervisorPIDIsLiveMcphubSupervisor(pid int, sidecarStartedAt string, transactionInstallDir ...string) (bool, error) {
	if pid <= 0 {
		return false, nil
	}
	ident, err := processLookupIdentityFn(pid)
	if err != nil {
		if errors.Is(err, process.ErrProcessNotFound) {
			return false, errUpgradeSupervisorAlreadyExited
		}
		// Transient / probe error. We CANNOT prove the recorded PID is dead, so
		// we must NOT report "nothing to kill". Propagate as a reap failure.
		return false, fmt.Errorf("supervisor kill-target identity probe failed for PID %d: %w", pid, err)
	}
	// Gate 1: image basename is mcphub(.exe), case-insensitive.
	base := strings.TrimSpace(ident.Basename)
	if !strings.EqualFold(base, "mcphub.exe") && !strings.EqualFold(base, "mcphub") {
		return false, nil
	}
	// Gate 2: argv[1] is EXACTLY "supervise" (token, not substring).
	if supervisorCommandLineSubcommand(ident.CommandLine) != "supervise" {
		return false, nil
	}
	// Gate 3: the process creation time PRECEDES the StartedAt the sidecar
	// recorded. An empty/unparseable StartedAt cannot anchor this defense →
	// fail closed (no-op).
	startedAtUnix, ok := parseSidecarStartedAtUnix(sidecarStartedAt)
	if !ok {
		return false, nil
	}
	if ident.CreationDateUnix == 0 || ident.CreationDateUnix > startedAtUnix {
		return false, nil
	}
	// Gate 4: ExecutablePath under the mcphub install dir. When the install
	// dir cannot be resolved (empty) the gate is skipped — fail-open on the
	// path axis only, never on the identity axes above.
	installDir := ""
	if len(transactionInstallDir) > 0 {
		installDir = strings.TrimSpace(transactionInstallDir[0])
	} else {
		installDir = supervisorReapInstallDirFn()
	}
	if installDir != "" {
		absInstall, _ := filepath.Abs(installDir)
		absExe, _ := filepath.Abs(ident.ExecutablePath)
		if !supervisorPathHasPrefix(absExe, absInstall) {
			return false, nil
		}
	}
	// Gate 5 (SEC-F3 owner SID): refuse to taskkill a supervisor owned by a
	// DIFFERENT user even when its image/argv/creation-time/path all match.
	//   - SID matches              → proceed (fall through to the live verdict).
	//   - proven different-owner    → benign no-op (false, nil): not OUR
	//     supervisor to reap, so treat it like an identity mismatch.
	//   - target GONE (pr301 r4 Finding 2): the supervisor exited between Gate
	//     1's identity probe and this gate's OpenProcess (a TOCTOU window). The
	//     SID gate returns ErrProcessAlreadyExited. Treat it as a benign no-op
	//     (false, nil) — IDENTICAL to Gate 1's ErrProcessNotFound branch above:
	//     a gone supervisor is "nothing to reap", so the reaper reports success
	//     by skipping it rather than ABORTING install --upgrade.
	//   - owner unverifiable (err)  → propagate as a reap failure (false, err),
	//     consistent with the transient-probe-error contract above.
	// Error-first: resolve the already-dead sentinel BEFORE the generic error
	// path so a gone target is never misread as an unverifiable live one.
	match, sidErr := reapOwnerSIDMatchesCurrentFn(pid)
	if sidErr != nil {
		if errors.Is(sidErr, process.ErrProcessAlreadyExited) {
			return false, errUpgradeSupervisorAlreadyExited
		}
		return false, fmt.Errorf("supervisor kill-target owner-SID gate failed for PID %d: %w", pid, sidErr)
	}
	if !match {
		return false, nil
	}
	return true, nil
}

// supervisorCommandLineSubcommand extracts argv[1] (the cobra subcommand token)
// from a process command-line, honoring quoted-image paths so a
// `"C:\Program Files\mcphub.exe" supervise` form yields "supervise". Returns ""
// when there is no argv[1]. Keys on the precise daemon/command shape rather than
// a substring (fable-5 #276 Finding 3).
func supervisorCommandLineSubcommand(cmdline string) string {
	rest := strings.TrimSpace(cmdline)
	if rest == "" {
		return ""
	}
	// Strip the image (argv[0]). A leading double-quote means the image path
	// is quoted and may contain spaces — consume up to the closing quote.
	if strings.HasPrefix(rest, `"`) {
		if end := strings.IndexByte(rest[1:], '"'); end >= 0 {
			rest = rest[1+end+1:]
		} else {
			// Unterminated quote — no parseable argv[1].
			return ""
		}
	} else if idx := strings.IndexAny(rest, " \t"); idx >= 0 {
		rest = rest[idx:]
	} else {
		// Image only, no argv[1].
		return ""
	}
	rest = strings.TrimLeft(rest, " \t")
	if rest == "" {
		return ""
	}
	// argv[1] is the next whitespace-delimited token.
	if idx := strings.IndexAny(rest, " \t"); idx >= 0 {
		return rest[:idx]
	}
	return rest
}

// parseSidecarStartedAtUnix parses SupervisorLockOwner.StartedAt (RFC3339Nano
// UTC) into Unix SECONDS so it compares against
// process.ProcessIdentity.CreationDateUnix (also Unix seconds). Returns
// (0, false) on empty or unparseable input so the caller fails closed.
func parseSidecarStartedAtUnix(startedAt string) (int64, bool) {
	s := strings.TrimSpace(startedAt)
	if s == "" {
		return 0, false
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return 0, false
	}
	return t.Unix(), true
}

// supervisorPathHasPrefix reports whether path is prefix itself or any nested
// child, case-insensitively (Windows).
func supervisorPathHasPrefix(path, prefix string) bool {
	cleanPath := filepath.Clean(path)
	cleanPrefix := filepath.Clean(prefix)
	if strings.EqualFold(cleanPath, cleanPrefix) {
		return true
	}
	if !strings.HasSuffix(cleanPrefix, string(filepath.Separator)) {
		cleanPrefix += string(filepath.Separator)
	}
	if len(cleanPath) < len(cleanPrefix) {
		return false
	}
	return strings.EqualFold(cleanPath[:len(cleanPrefix)], cleanPrefix)
}

// killPIDViaTaskkill kills a process by PID via `taskkill /F /T /PID`.
// /T also kills the process tree so child npx-cache node.exe instances
// (legitimate child of mcphub.exe daemon, per CLAUDE.md
// feedback_kosyak_npx_cache_processes_can_be_active_daemons.md) are
// reaped together.
func killPIDViaTaskkill(pid int) error {
	cmd := exec.Command("taskkill", "/F", "/T", "/PID", strconv.Itoa(pid))
	process.NoConsole(cmd)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("taskkill PID %d: %w: %s", pid, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// verifyPortsUnboundForUpgrade is the production wiring for
// cli.UpgradeOpts.VerifyPortsUnbound. After a force-kill fallback in
// the upgrade flow, every prior-daemon listening port must release
// before the new supervisor spawns (otherwise zombie children would
// collide with the supervisor's reconcile loop). Polls each port with
// portBindWaitForRelease; returns the first per-port timeout error.
func verifyPortsUnboundForUpgrade(ports []int, perPortTimeout time.Duration) error {
	for _, p := range ports {
		if err := portBindWaitForRelease(p, perPortTimeout); err != nil {
			return err
		}
	}
	return nil
}

// portBindWaitForRelease blocks until 127.0.0.1:port is unbound OR
// timeout elapses. Polling cadence: 100 ms; total budget bounded by
// timeout. Returns nil on unbound, non-nil error on timeout (or hard
// listen failure other than EADDRINUSE).
func portBindWaitForRelease(port int, timeout time.Duration) error {
	if port <= 0 {
		return nil
	}
	deadline := time.Now().Add(timeout)
	for {
		l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
		if err == nil {
			// Port was unbound — close immediately so the daemon can re-bind.
			_ = l.Close()
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("port %d not released within %s: %w", port, timeout, err)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// ---------------------------------------------------------------------------
// Supervisor spawn wiring.
// ---------------------------------------------------------------------------

// newInstallSupervisorCmd builds the detached `<exe> supervise [--strict-mode]`
// command for the install/upgrade path. Package-level (rather than an inline
// closure) so the spawn CONFIGURATION can be asserted without starting a
// supervisor.
//
// Process detachment preserves supervisor lifetime independently of the caller.
// process.NoConsole adds the shared CREATE_NO_WINDOW child contract, and the
// product's ordinary startup policy never attaches or allocates a console.
// Every degraded retry rebuilds through this function and therefore reapplies
// the same no-window contract without environment markers or argv propagation.
func newInstallSupervisorCmd(exePath string, args []string) *exec.Cmd {
	return newInstallSupervisorCmdContext(context.Background(), exePath, args)
}

func newInstallSupervisorCmdContext(ctx context.Context, exePath string, args []string) *exec.Cmd {
	c := exec.CommandContext(ctx, exePath, args...)
	c.SysProcAttr = &windows.SysProcAttr{
		CreationFlags: windows.DETACHED_PROCESS | windows.CREATE_NEW_PROCESS_GROUP,
	}
	process.NoConsole(c)
	return c
}

// installSupervisorCmdBuilder returns the builder the spawn path hands to
// startSupervisorDetachedBreakaway. Package-level so a test can invoke the
// builder REPEATEDLY and assert that each rebuild — not merely the first
// attempt — carries the no-window child contract.
func installSupervisorCmdBuilder(exePath string, strictMode bool) func() *exec.Cmd {
	args := []string{"supervise"}
	if strictMode {
		args = append(args, "--strict-mode")
	}
	return func() *exec.Cmd { return newInstallSupervisorCmd(exePath, args) }
}

// ---------------------------------------------------------------------------
// v5UpgradeDeps: production wiring for cli.UpgradeDeps.
// ---------------------------------------------------------------------------

// v5UpgradeDeps is the production implementation of UpgradeDeps that
// drives the rename-aside + IPC + supervisor-spawn flow on Windows.
// Field semantics match the cli.UpgradeOpts shape exactly.
type supervisorPeerIPCSender func(context.Context, string, api.SupervisorLockOwner, api.SupervisorProcessIdentityV1, string, map[string]any, time.Duration) (api.IPCResponse, error)

var errSupervisorPeerIPCSenderRequired = errors.New("original-created supervisor requires a strict peer IPC sender")

type v5UpgradeDeps struct {
	originalRuntime *binaryadmission.WindowsCanonicalEntryRuntimeV1
	originalContext context.Context
	// exePath is the canonical transaction target used to start and identify
	// the managed supervisor. It is deliberately not the updater executable.
	exePath             string
	supervisorLockDir   string
	pipePath            string
	readSupervisorOwner func(string) (api.SupervisorLockOwner, error)
	sendIPC             func(context.Context, string, api.SupervisorLockOwner, string, map[string]any, time.Duration) (api.IPCResponse, error)
	sendIPCPeer         supervisorPeerIPCSender
}

func (d *v5UpgradeDeps) RenameAsideBinary(target, newSrc string) (api.RenameAsideResult, error) {
	if err := binaryadmission.AdmitWindowsUpgradePrior(target); err != nil {
		return api.RenameAsideResult{}, fmt.Errorf("admit prior canonical binary: %w", err)
	}
	if err := binaryadmission.AdmitWindowsGUI(newSrc); err != nil {
		return api.RenameAsideResult{}, fmt.Errorf("admit staged successor binary: %w", err)
	}
	priorHash, err := hashFile(target)
	if err != nil {
		return api.RenameAsideResult{}, fmt.Errorf("hash prior canonical binary: %w", err)
	}
	result, err := api.RenameAsideReplaceWithResult(target, newSrc)
	if err != nil {
		return result, err
	}
	retainedHash, err := hashFile(result.RetainedPrior)
	if err != nil {
		return result, fmt.Errorf("hash exact retained prior %s after promotion: %w", result.RetainedPrior, err)
	}
	if !bytes.Equal(retainedHash, priorHash) {
		return result, fmt.Errorf("exact retained prior SHA-256 mismatch after promotion")
	}
	return result, nil
}

func (d *v5UpgradeDeps) RestoreRetainedBinary(target, retainedPrior string) error {
	return copyExeWithWindowsAdmission(retainedPrior, target, binaryadmission.AdmitWindowsUpgradePrior)
}

func (d *v5UpgradeDeps) QuiesceTimers(ctx context.Context, pipePath string, timeoutMs int) (api.IPCResponse, error) {
	owner, err := observedV5UpgradeIPCOwner("quiesce-timers", d.supervisorLockDir, d.ownerReader())
	if err != nil {
		return api.IPCResponse{}, err
	}
	return d.ipcSender()(ctx, pipePath, owner, "quiesce-timers", map[string]any{"timeout_ms": timeoutMs}, time.Duration(timeoutMs+5000)*time.Millisecond)
}

func (d *v5UpgradeDeps) ExitGraceful(ctx context.Context, pipePath string, timeoutMs int) (api.IPCResponse, error) {
	owner, err := observedV5UpgradeIPCOwner("exit", d.supervisorLockDir, d.ownerReader())
	if err != nil {
		return api.IPCResponse{}, err
	}
	return d.ipcSender()(ctx, pipePath, owner, "exit", map[string]any{"graceful": true, "timeout_ms": timeoutMs}, time.Duration(timeoutMs+5000)*time.Millisecond)
}

func (d *v5UpgradeDeps) ownerReader() func(string) (api.SupervisorLockOwner, error) {
	if d != nil && d.readSupervisorOwner != nil {
		return d.readSupervisorOwner
	}
	return api.ReadSupervisorLockOwner
}

func (d *v5UpgradeDeps) ipcSender() func(context.Context, string, api.SupervisorLockOwner, string, map[string]any, time.Duration) (api.IPCResponse, error) {
	if d != nil && d.sendIPC != nil {
		return d.sendIPC
	}
	return sendIPCWithResponse
}

func (d *v5UpgradeDeps) peerIPCSender() (supervisorPeerIPCSender, error) {
	if d == nil {
		return nil, errSupervisorPeerIPCSenderRequired
	}
	if d.sendIPCPeer != nil {
		return d.sendIPCPeer, nil
	}
	if d.sendIPC != nil {
		return nil, errSupervisorPeerIPCSenderRequired
	}
	return sendIPCWithResponseForPeer, nil
}

func observedV5UpgradeIPCOwner(operation, lockDir string, readSupervisorOwner func(string) (api.SupervisorLockOwner, error)) (api.SupervisorLockOwner, error) {
	owner, err := readSupervisorOwner(lockDir)
	if err != nil {
		return api.SupervisorLockOwner{}, fmt.Errorf("%s: read supervisor lock owner: %w", operation, err)
	}
	if owner.PID <= 0 || strings.TrimSpace(owner.StartedAt) == "" {
		return api.SupervisorLockOwner{}, fmt.Errorf("%s: supervisor lock owner is invalid", operation)
	}
	return owner, nil
}

func (d *v5UpgradeDeps) ForceKillSupervisor(pipePath string) error {
	// Codex round-4 Lane C P1 (codex-r4-c-p1): the historical
	// implementation collapsed every ReadSupervisorLockOwner error
	// onto benign nil — including permission denied, corrupt JSON,
	// and non-positive PID values. Under the now-strict
	// RunInstallUpgrade path that swallow hides real failures from
	// the orchestrator (which relies on a non-nil return to escalate
	// to verifyPortsUnbound / abort). Only the os.IsNotExist branch
	// represents a proven "no supervisor running" condition; every
	// other read failure or corrupt-sidecar shape must propagate.
	owner, err := api.ReadSupervisorLockOwner(d.supervisorLockDir)
	if err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("%w: supervisor lock owner is absent", errUpgradeSupervisorAlreadyExited)
		}
		return fmt.Errorf("force-kill: read supervisor lock owner: %w", err)
	}
	if owner.PID <= 0 {
		return fmt.Errorf("force-kill: supervisor.lock.owner.json has invalid PID %d (corrupt sidecar)", owner.PID)
	}
	return d.forceKillSupervisorForOwner(owner)
}

// forceKillSupervisorForOwner permits compatibility handoffs to bind the
// exact authenticated legacy generation. A different sidecar owner means the
// old supervisor already yielded; never kill the replacement generation.
func (d *v5UpgradeDeps) forceKillSupervisorForOwner(expected api.SupervisorLockOwner) (retErr error) {
	current, err := d.ownerReader()(d.supervisorLockDir)
	if err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("%w: supervisor lock owner is absent", errUpgradeSupervisorAlreadyExited)
		}
		return fmt.Errorf("force-kill: read supervisor lock owner: %w", err)
	}
	if current != expected {
		return fmt.Errorf("force-kill: refusing generation change: got pid=%d started_at=%s want pid=%d started_at=%s", current.PID, current.StartedAt, expected.PID, expected.StartedAt)
	}
	// Kill-target identity gate (bot PR #276 r3 P2; hardened to four-gate
	// parity per fable-5 #276). The owner sidecar survives a supervisor crash
	// and its PID can be REUSED by an unrelated process. Validate the PID is the
	// live mcphub supervisor the sidecar names before force-killing it:
	//   - process-gone → typed already-exited outcome consumed by orchestration.
	//   - identity mismatch → explicit refusal; never report a kill.
	//   - transient probe error → propagate (fable-5 #276 Finding 2).
	installDir := ""
	if strings.TrimSpace(d.exePath) != "" {
		installDir = filepath.Dir(d.exePath)
	}
	live, err := supervisorPIDIsLiveMcphubSupervisor(expected.PID, expected.StartedAt, installDir)
	if err != nil {
		return fmt.Errorf("force-kill: %w", err)
	}
	if !live {
		return fmt.Errorf("force-kill: refusing PID %d because its live process identity does not match the transaction canonical target %s", expected.PID, d.exePath)
	}
	if d.originalRuntime != nil {
		if d.originalContext == nil {
			return errors.New("original supervisor stop context unavailable")
		}
		return terminateOriginalUpgradeSupervisor(d.originalContext, expected, d.originalRuntime.Artifact().Path, process.HoldPIDForTermination,
			func(ctx context.Context, held process.HeldPIDGeneration) error {
				return verifyUpgradePriorRuntimeHeld(ctx, d.originalRuntime, held)
			})
	}
	return killPIDViaTaskkillFn(expected.PID)
}

// This effect owner is entered only after the existing exact-role/current-user
// predicate accepts. Dependencies are per call; only its retained generation
// can receive the effect, never a later PID occupant or the legacy PID sink.
func terminateOriginalUpgradeSupervisor(ctx context.Context, expected api.SupervisorLockOwner, path string, hold func(int) (process.HeldPIDGeneration, error), verifyOriginal func(context.Context, process.HeldPIDGeneration) error) (retErr error) {
	if ctx == nil || hold == nil || verifyOriginal == nil {
		return errors.New("original supervisor stop dependencies unavailable")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	held, err := hold(expected.PID)
	if err != nil {
		return err
	}
	if held == nil {
		return errors.New("original supervisor hold unavailable")
	}
	defer func() { retErr = errors.Join(retErr, held.Close()) }()
	if held.PID() != expected.PID {
		return errors.New("original supervisor hold belongs to a different generation")
	}
	if err := held.VerifyIdentity(process.PIDIdentityProof{PID: expected.PID, ExecutablePath: path, StartedAt: expected.StartedAt}); err != nil {
		return err
	}
	if err := verifyOriginal(ctx, held); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	_, err = held.Terminate()
	return err
}

func (d *v5UpgradeDeps) supervisorLaunchDependencies() (supervisorLaunchDependencies, error) {
	sender, err := d.peerIPCSender()
	if err != nil {
		return supervisorLaunchDependencies{}, err
	}
	lockPath := d.supervisorLockDir
	deps := supervisorLaunchDependencies{
		exePath:            d.exePath,
		originalRuntime:    d.originalRuntime,
		supervisorLockPath: lockPath,
		pipePath:           d.pipePath,
		readOwner:          d.ownerReader(),
		sendIPCPeer:        sender,
		waitLockReleased: func(ctx context.Context, timeout time.Duration) error {
			return waitV5SupervisorLockReleased(ctx, timeout, lockPath)
		},
	}
	if err := deps.validate(); err != nil {
		return supervisorLaunchDependencies{}, err
	}
	return deps, nil
}

// Receive the published successor from its still-held transaction originals
// before launch. Both control and readiness retain this same view; an ordinary
// path reader cannot reopen these DELETE-owned objects while rollback is armed.
type windowsCanonicalSuccessorRuntimeSource interface {
	SuccessorRuntimeProduct(context.Context) (*binaryadmission.WindowsCanonicalEntryRuntimeV1, error)
}

func (d *v5UpgradeDeps) startCanonicalEntrySuccessor(ctx context.Context, binaryPath string, source *stagedWindowsCanonicalEntrySetV1) (SupervisorLaunch, error) {
	if source == nil || source.original == nil {
		return nil, errors.New("original successor entry-set owner unavailable")
	}
	return d.startCanonicalEntrySuccessorFromOriginal(ctx, binaryPath, source.original)
}

func (d *v5UpgradeDeps) startCanonicalEntrySuccessorFromOriginal(ctx context.Context, binaryPath string, source windowsCanonicalSuccessorRuntimeSource) (SupervisorLaunch, error) {
	if source == nil {
		return nil, errors.New("original successor entry-set owner unavailable")
	}
	original, err := source.SuccessorRuntimeProduct(ctx)
	if err != nil {
		return nil, fmt.Errorf("receive original successor runtime: %w", err)
	}
	if original == nil || !samePath(original.Artifact().Path, binaryPath) {
		return nil, errors.New("original successor runtime differs from launch target")
	}
	d.originalRuntime, d.originalContext = original, ctx
	return d.StartSupervisor(binaryPath)
}

func (d *v5UpgradeDeps) StartSupervisor(binaryPath string) (SupervisorLaunch, error) {
	launchDeps, err := d.supervisorLaunchDependencies()
	if err != nil {
		return nil, err
	}
	stateDir, err := api.DaemonStateDir()
	if err != nil {
		return nil, fmt.Errorf("resolve state-dir: %w", err)
	}
	if !samePath(stateDir, filepath.Dir(launchDeps.supervisorLockPath)) || !samePath(binaryPath, launchDeps.exePath) {
		return nil, errors.New("supervisor launch namespace/target differs from adapter")
	}
	ports, err := supervisorCompatExpectedPorts(stateDir)
	if err != nil {
		return nil, err
	}
	strictMode, _ := readPreMigrationStrictMode(stateDir)
	build := installSupervisorCmdBuilder(binaryPath, strictMode)
	started, err := startSupervisorDetachedBreakaway(build(), build, nil, process.BreakawayRequired)
	if err != nil {
		return nil, fmt.Errorf("spawn supervisor: %w", err)
	}
	launch, err := newOwnedSupervisorLaunch(started, launchDeps, ports)
	if err != nil {
		// Even a failed first identity observation leaves the actual creator
		// with its caller, which owns bounded settlement of that start.
		return launch, err
	}
	return launch, nil
}

func (d *v5UpgradeDeps) WaitSupervisorLockReleased(ctx context.Context, timeout time.Duration) error {
	return waitV5SupervisorLockReleased(ctx, timeout, d.supervisorLockDir)
}

func waitV5SupervisorLockReleased(ctx context.Context, timeout time.Duration, lockPath string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var lastErr error
	for {
		lk, err := api.AcquireSupervisorLockQuiet(lockPath)
		if err == nil {
			lk.Release()
			return nil
		}
		lastErr = err
		select {
		case <-waitCtx.Done():
			if lastErr != nil {
				return fmt.Errorf("%w (last lock probe: %v)", waitCtx.Err(), lastErr)
			}
			return waitCtx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

func (d *v5UpgradeDeps) WaitSupervisorReady(ctx context.Context, timeout time.Duration, binaryPath string, candidate UpgradeCandidateV1) error {
	if ctx == nil {
		ctx = context.Background()
	}
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var lastErr error
	for {
		ready, err := d.probeUpgradeReadyOnce(waitCtx, binaryPath, candidate, false)
		if err == nil && ready {
			return nil
		}
		lastErr = err
		select {
		case <-waitCtx.Done():
			if lastErr != nil {
				return fmt.Errorf("%w (last IPC status probe: %v)", waitCtx.Err(), lastErr)
			}
			return fmt.Errorf("%w (supervisor status never reported reconcile_ready=true)", waitCtx.Err())
		case <-time.After(200 * time.Millisecond):
		}
	}
}

func (d *v5UpgradeDeps) probeUpgradeReadyOnce(ctx context.Context, binaryPath string, candidate UpgradeCandidateV1, allowMissingOwner bool) (bool, error) {
	if ctx == nil {
		return false, errors.New("supervisor readiness requires operation context")
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	owner, err := api.ReadSupervisorLockOwner(d.supervisorLockDir)
	if err != nil {
		// Only the initial V3 observation may find no successor yet. A missing
		// sidecar alone cannot distinguish a free lock from a quiet holder.
		missing, ok := err.(*os.PathError)
		if allowMissingOwner && ok && missing.Op == "open" && missing.Path == d.supervisorLockDir+".owner.json" && missing.Err == os.ErrNotExist {
			if err := ctx.Err(); err != nil {
				return false, err
			}
			running, _, probeErr := api.SupervisorRunningUnderStateDir(filepath.Dir(d.supervisorLockDir))
			if probeErr != nil {
				return false, fmt.Errorf("verify absent successor owner: %w", probeErr)
			}
			if running {
				return false, fmt.Errorf("successor supervisor lock held without a verified owner: %w", err)
			}
			return false, ctx.Err()
		}
		return false, fmt.Errorf("read successor supervisor lock owner: %w", err)
	}
	peer, err := d.validateUpgradeSupervisorIdentity(ctx, binaryPath, candidate, owner)
	if err != nil {
		return false, err
	}
	if d.originalRuntime != nil {
		stateDir := filepath.Dir(d.supervisorLockDir)
		if !samePath(binaryPath, d.exePath) || d.pipePath != api.SupervisorIPCAddress(stateDir) {
			return false, errors.New("original supervisor readiness namespace/target differs from adapter")
		}
		readiness, err := api.ReadSupervisorControlReadinessForPeerFromStateDir(ctx, stateDir, owner, peer)
		return readiness.ReconcileReady, err
	}
	return probeReconcileReadyOnceWithOwner(d.pipePath, &owner)
}

func (d *v5UpgradeDeps) validateUpgradeSupervisorIdentity(ctx context.Context, binaryPath string, candidate UpgradeCandidateV1, owner api.SupervisorLockOwner) (api.SupervisorProcessIdentityV1, error) {
	if d.originalRuntime != nil {
		return observeOriginalSupervisorRuntime(ctx, binaryPath, candidate.SHA256, owner, d.originalRuntime)
	}
	return api.SupervisorProcessIdentityV1{}, validateSupervisorImageIdentity(binaryPath, candidate.SHA256, owner, processLookupIdentityFn)
}

// sendIPCWithResponse is the response-returning IPC sender used by
// v5UpgradeDeps. Returns the final-frame response (or the only frame for
// single-frame commands).
func sendIPCWithResponse(ctx context.Context, pipePath string, owner api.SupervisorLockOwner, cmdName string, args map[string]any, timeout time.Duration) (api.IPCResponse, error) {
	return sendIPCWithResponseProjection(ctx, pipePath, owner, nil, cmdName, args, timeout)
}

func sendIPCWithResponseForPeer(ctx context.Context, pipePath string, owner api.SupervisorLockOwner, expected api.SupervisorProcessIdentityV1, cmdName string, args map[string]any, timeout time.Duration) (api.IPCResponse, error) {
	return sendIPCWithResponseProjection(ctx, pipePath, owner, &expected, cmdName, args, timeout)
}

// supervisorIPCDispatchError describes only its producing strict invocation.
// Only the immediate result of a direct production sender call is evidence;
// custom callbacks, matching operands and errors.As over causal history cannot
// establish that this observation belongs to their current invocation.
type supervisorIPCDispatchError struct {
	owner               api.SupervisorLockOwner
	peer                api.SupervisorProcessIdentityV1
	command             string
	requestWriteEntered bool
	cause               error
}

func (e *supervisorIPCDispatchError) Error() string { return e.cause.Error() }
func (e *supervisorIPCDispatchError) Unwrap() error { return e.cause }

func sendIPCWithResponseProjection(ctx context.Context, pipePath string, owner api.SupervisorLockOwner, peer *api.SupervisorProcessIdentityV1, cmdName string, args map[string]any, timeout time.Duration) (api.IPCResponse, error) {
	var dispatch *supervisorIPCDispatchError
	if peer != nil {
		dispatch = &supervisorIPCDispatchError{owner: owner, peer: *peer, command: cmdName}
		if ctx == nil || timeout <= 0 {
			dispatch.cause = errors.New("strict supervisor IPC requires context and positive timeout")
			return api.IPCResponse{}, dispatch
		}
		if err := ctx.Err(); err != nil {
			dispatch.cause = err
			return api.IPCResponse{}, dispatch
		}
	}
	conn, err := winio.DialPipe(pipePath, durPtr(timeout))
	if err != nil {
		if dispatch != nil {
			dispatch.cause = fmt.Errorf("DialPipe: %w", err)
			return api.IPCResponse{}, dispatch
		}
		return api.IPCResponse{}, fmt.Errorf("DialPipe: %w", err)
	}
	return exchangeSupervisorIPCResponse(ctx, conn, owner, peer, cmdName, args, timeout)
}

// This existing exchange owns the passed actual connection on every return.
// Dial projections, including the strict Product sender, share its sole body.
func exchangeSupervisorIPCResponse(ctx context.Context, conn net.Conn, owner api.SupervisorLockOwner, peer *api.SupervisorProcessIdentityV1, cmdName string, args map[string]any, timeout time.Duration) (response api.IPCResponse, retErr error) {
	var dispatch *supervisorIPCDispatchError
	if peer == nil {
		defer conn.Close()
	} else {
		dispatch = &supervisorIPCDispatchError{owner: owner, peer: *peer, command: cmdName}
		defer func() {
			if err := errors.Join(retErr, conn.Close()); err != nil {
				dispatch.cause = err
				retErr = dispatch
			}
		}()
		if ctx == nil || timeout <= 0 {
			return api.IPCResponse{}, errors.New("strict supervisor IPC requires context and positive timeout")
		}
		if err := ctx.Err(); err != nil {
			return api.IPCResponse{}, err
		}
	}
	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(timeout)
	}
	if err := conn.SetDeadline(deadline); peer != nil && err != nil {
		return api.IPCResponse{}, fmt.Errorf("set supervisor IPC deadline: %w", err)
	}
	if peer != nil {
		if err := api.ValidateSupervisorControlPeerConnectionV1(conn, owner, *peer); err != nil {
			return api.IPCResponse{}, err
		}
		if err := ctx.Err(); err != nil {
			return api.IPCResponse{}, err
		}
	}

	if err := verifyHelloFrame(conn, owner); err != nil {
		return api.IPCResponse{}, fmt.Errorf("hello: %w", err)
	}
	if peer != nil {
		if err := ctx.Err(); err != nil {
			return api.IPCResponse{}, err
		}
	}
	req := api.IPCRequest{ID: time.Now().UnixNano(), Cmd: cmdName, Args: args}
	if err := writeFrameWithDispatch(conn, req, dispatch); err != nil {
		return api.IPCResponse{}, fmt.Errorf("send %s: %w", cmdName, err)
	}
	// Loop for the final frame.
	for {
		resp, err := readFrame(conn)
		if err != nil {
			if peer != nil {
				return response, fmt.Errorf("read %s: %w", cmdName, err)
			}
			return api.IPCResponse{}, fmt.Errorf("read %s: %w", cmdName, err)
		}
		if peer != nil {
			response = resp
		}
		if resp.Final {
			return resp, nil
		}
		if !resp.OK && resp.Error != nil {
			return resp, fmt.Errorf("%s: %s: %s", cmdName, resp.Error.Code, resp.Error.Message)
		}
		// Continue: this was the immediate accepted-frame for the
		// two-frame command shape.
	}
}

// ---------------------------------------------------------------------------
// Reconcile-ready IPC poll (shared with migrate_serena_restart_windows.go).
// ---------------------------------------------------------------------------

// waitReconcileReadyViaIPC returns a closure that polls supervisor IPC
// `status` until `reconcile_ready: true` is observed in the response result
// map OR the timeout elapses. Used by the serena migrate START driver
// (migrate_serena_restart_windows.go) after it (re)starts the supervisor.
//
// Production note: the supervisor's IPC `status` handler includes a
// `reconcile_ready` bool that transitions from false → true after the first
// successful reconcile pass. The poll interval here is 200 ms.
func waitReconcileReadyViaIPC(pipePath string) func(timeout time.Duration) error {
	return func(timeout time.Duration) error {
		deadline := time.Now().Add(timeout)
		var lastErr error
		for {
			ready, err := probeReconcileReadyOnce(pipePath)
			if err == nil && ready {
				return nil
			}
			lastErr = err
			if time.Now().After(deadline) {
				if lastErr != nil {
					return fmt.Errorf("reconcile-ready poll timed out after %s; last error: %w", timeout, lastErr)
				}
				return fmt.Errorf("reconcile-ready poll timed out after %s (supervisor never reported reconcile_ready=true)", timeout)
			}
			time.Sleep(200 * time.Millisecond)
		}
	}
}

// probeReconcileReadyOnce dials the supervisor IPC pipe and issues one
// `status` request, returning (ready, err). `err` reports transport-level
// failure (dial, JSON, timeout); ready reports the supervisor's reported
// state. The caller's poll loop tolerates non-nil errors during the
// supervisor's startup window.
func probeReconcileReadyOnce(pipePath string) (bool, error) {
	return probeReconcileReadyOnceWithOwner(pipePath, nil)
}

func probeReconcileReadyOnceWithOwner(pipePath string, expectedOwner *api.SupervisorLockOwner) (bool, error) {
	conn, err := winio.DialPipe(pipePath, durPtr(2*time.Second))
	if err != nil {
		return false, fmt.Errorf("DialPipe: %w", err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))

	var helloErr error
	if expectedOwner != nil {
		helloErr = verifyHelloFrame(conn, *expectedOwner)
	} else {
		helloErr = skipHelloFrame(conn)
	}
	if helloErr != nil {
		return false, fmt.Errorf("hello: %w", helloErr)
	}
	// Send status request.
	req := api.IPCRequest{ID: 1, Cmd: "status"}
	if err := writeFrame(conn, req); err != nil {
		return false, fmt.Errorf("send status: %w", err)
	}
	resp, err := readFrame(conn)
	if err != nil {
		return false, fmt.Errorf("read response: %w", err)
	}
	if !resp.OK {
		return false, nil
	}
	result, _ := resp.Result.(map[string]any)
	if result == nil {
		return false, nil
	}
	if v, ok := result["reconcile_ready"].(bool); ok {
		return v, nil
	}
	return false, nil
}

// ---------------------------------------------------------------------------
// Low-level IPC frame I/O.
// ---------------------------------------------------------------------------

// skipHelloFrame reads + discards the supervisor's hello frame at
// connection start.
func skipHelloFrame(conn net.Conn) error {
	var buf [4096]byte
	for i := 0; i < 4096; i++ {
		n, err := conn.Read(buf[i : i+1])
		if err != nil {
			return err
		}
		if n == 0 {
			continue
		}
		if buf[i] == '\n' {
			return nil
		}
	}
	return fmt.Errorf("hello frame exceeded 4 KiB")
}

// verifyHelloFrame reads the hello frame and validates it against the
// expected supervisor.lock owner. Mismatch returns an error; the
// caller closes the connection.
func verifyHelloFrame(conn net.Conn, expected api.SupervisorLockOwner) error {
	line, err := readLine(conn, 4096)
	if err != nil {
		return err
	}
	var env struct {
		Hello api.IPCHello `json:"hello"`
	}
	if err := json.Unmarshal(line, &env); err != nil {
		return fmt.Errorf("decode hello: %w (raw=%q)", err, string(line))
	}
	if expected.PID == 0 && expected.StartedAt == "" {
		// No owner sidecar to compare against — best-effort, accept.
		return nil
	}
	if !api.ValidateHandshake(env.Hello, expected) {
		return fmt.Errorf("hello mismatch: got pid=%d started_at=%s expected pid=%d started_at=%s",
			env.Hello.PID, env.Hello.StartedAt, expected.PID, expected.StartedAt)
	}
	return nil
}

// writeFrame JSON-encodes req + appends a trailing newline (the
// supervisor's frame delimiter per spec §"Wire format").
func writeFrame(conn net.Conn, req api.IPCRequest) error {
	return writeFrameWithDispatch(conn, req, nil)
}

func writeFrameWithDispatch(conn net.Conn, req api.IPCRequest, dispatch *supervisorIPCDispatchError) error {
	raw, err := json.Marshal(req)
	if err != nil {
		return fmt.Errorf("marshal request: %w", err)
	}
	raw = append(raw, '\n')
	if dispatch != nil {
		dispatch.requestWriteEntered = true
	}
	if _, err := conn.Write(raw); err != nil {
		return err
	}
	return nil
}

// readFrame reads one JSON line from conn and decodes it into an
// IPCResponse.
func readFrame(conn net.Conn) (api.IPCResponse, error) {
	line, err := readLine(conn, api.SupervisorIPCResponseMaxBytes)
	if err != nil {
		return api.IPCResponse{}, err
	}
	var resp api.IPCResponse
	if err := json.Unmarshal(line, &resp); err != nil {
		return api.IPCResponse{}, fmt.Errorf("decode response: %w (raw=%q)", err, string(line))
	}
	return resp, nil
}

// readLine reads bytes until '\n' or max is hit. Returns the line
// WITHOUT the trailing newline. Returns error on max exceeded.
func readLine(conn net.Conn, max int) ([]byte, error) {
	buf := make([]byte, 0, 256)
	for i := 0; i < max; i++ {
		var b [1]byte
		n, err := conn.Read(b[:])
		if err != nil {
			return nil, err
		}
		if n == 0 {
			continue
		}
		if b[0] == '\n' {
			return buf, nil
		}
		buf = append(buf, b[0])
	}
	return buf, fmt.Errorf("line exceeded %d bytes", max)
}

// ---------------------------------------------------------------------------
// Misc helpers.
// ---------------------------------------------------------------------------

// SEC-F1 removed the USERNAME-based superviseIPCPipePath + currentWindowsUsername
// helpers. Every IPC dial in the upgrade/migrate flow now uses the SID-based
// canonical resolver api.SupervisorIPCAddress (the path the supervisor LISTENS
// on), closing the PR #212 r3 SID-consistency propagation gap.

// readPreMigrationStrictMode reads strict_mode from supervisor-intent.json
// if present. Returns false when the file is missing.
func readPreMigrationStrictMode(stateDir string) (bool, error) {
	path := filepath.Join(stateDir, "supervisor-intent.json")
	intent, err := api.ReadSupervisorIntent(path)
	if err != nil {
		if os.IsNotExist(err) || errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		// Surface other errors so the caller can decide whether to
		// abort or proceed with strict_mode=false.
		return false, err
	}
	return intent.StrictMode, nil
}

// durPtr returns a pointer to d. winio.DialPipe takes a *time.Duration
// (nil = no timeout); the helper saves the callsite from a local var.
func durPtr(d time.Duration) *time.Duration {
	return &d
}
