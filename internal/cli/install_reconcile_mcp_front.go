// internal/cli/install_reconcile_mcp_front.go
//
// `mcphub install --reconcile-mcp-front[/--rollback]` — sub-increment 2a of
// the MCP front-daemon decision
// (work-items/decisions/2026-07-25-increment2-mcp-front-port-ownership.md).
//
// This is the ONE operator-gated write path that rewrites in-scope client
// serena/LSP entries from the GUI's own port to the settings-owned
// mcp_front.port (the supervisor-managed `mcphub route` front daemon's
// port). It is a THIN composition over the existing, tested
// api.ReconcileSerenaClientsToRouter + api.EnsureLSPRouterClientEntries
// (forward) and api.RestoreSerenaReconcileApplied +
// api.RestoreLSPRouterClientEntriesSnapshot (--rollback) — no reconcile/
// backup/rollback logic is reimplemented here.
//
// # Fail-closed gate, in three parts, ALL before any client write
//
//  1. Port ownership by a KNOWN OTHER owner (codex bot PR #588 P2). The
//     mcp_front.port setting accepts any value in [1024,65535], including the
//     GUI's own port. The liveness probe below only proves "SOMETHING at this
//     port speaks the /serena/mcp protocol shape" — and the GUI speaks it too,
//     so a port set to gui_server.port would satisfy the probe while the route
//     child could never bind it, leaving every reconciled client on a
//     GUI-dependent endpoint that dies with the GUI (exactly the guarantee this
//     cutover exists to provide). assertMCPFrontPortNotForeignOwned refuses
//     that and every other known-owner collision BEFORE the probe runs.
//
//  2. Port ownership by the SUPERVISOR (adversarial review finding 3).
//     Refusing every known other owner is not the same as proving the right
//     owner. A bare `mcphub route --port N` typed in a terminal is the real
//     route server: it collides with nothing and answers the probe perfectly,
//     yet nothing restarts it, so the cutover would rewrite every client onto
//     a port that goes dark when that shell closes. api.AssertMCPFrontPort-
//     SupervisorOwned requires the canonical built-in route descriptor at this
//     exact port AND an OS-level binding from the port to the supervisor's own
//     recorded child PID. Protocol shape is not ownership; only ownership
//     carries the survival guarantee this whole increment is for.
//
//  3. Liveness. ReconcileSerenaClientsToRouter's own port-liveness proof
//     (resolveSerenaReconcilePort -> defaultRouterReadinessPing, which
//     performs BOTH the HEAD/405 same-router-shape check AND a real MCP
//     `initialize` round-trip) runs UNCONDITIONALLY before any client write,
//     regardless of how many serena clients are actually present — so calling
//     the serena reconcile FIRST doubles as the whole command's shared
//     liveness gate. If it returns ErrSerenaReconcileRouteNotLive (a whole-run
//     blocker, distinct from a per-client Failed row), this file aborts BEFORE
//     touching LSP at all — nothing is written on either surface when the
//     route isn't proven live.
//
// # The recovery record's lifecycle (adversarial review findings 1, 2, 5, 7)
//
// Those four findings are one question wearing four hats: WHEN IS THE RECOVERY
// RECORD TRUSTWORTHY? A record that is written after the mutation it protects,
// that points at files a retention sweep may already have deleted, that can be
// consumed with a whole section missing, or that stays active after a rollback
// believes it consumed it, is not a recovery record — it is a note that
// usually happens to be right. So the record is treated as ONE artifact with
// one lifecycle, and all four are properties of that lifecycle rather than
// four independent patches:
//
//   - WRITE-AHEAD (finding 2). Nothing is mutated before its recovery row is
//     durable. The LSP pre-state is captured and persisted before the LSP
//     reconcile; each serena client's backup is journaled through
//     SerenaReconcileOpts.OnBackupCaptured — which fires after that client's
//     backup exists and before its config is touched — so a failed record
//     write PREVENTS the mutation instead of orphaning it.
//
//   - PINNED INPUTS (finding 1). The record's serena rows point at a byte-copy
//     of each first-generation backup, pinned under mcp-front-reconcile-pins/
//     and checksummed, not at the rolling `.bak-mcp-local-hub-<ts>` file. The
//     rolling backups are retention-managed (BackupKeep prunes to
//     backups.keep_n, and a single forward run takes TWO of them per client —
//     one in the serena leg, one in the LSP leg), so the file the record
//     depends on is otherwise deleted after a few re-runs of the retry this
//     command itself recommends. A record must not depend on state governed by
//     a policy that does not know the record exists.
//
//   - COMPLETENESS MARKER (finding 5). SnapshotComplete plus a POINTER-typed
//     LSP section make "this record has every section" checkable rather than
//     inferable. Go marshals a nil slice and an empty one to `null` and `[]`,
//     which the pre-fix reader could not tell apart — so a record with no LSP
//     section at all validated, restored serena, performed a zero-row LSP
//     restore, and was deleted while the LSP clients sat on the front port.
//     Every required section is now validated BEFORE any restoration write.
//
//   - ATOMIC RETIREMENT (finding 7). A consumed record leaves the active
//     namespace by rename, and a rename that cannot complete FAILS the
//     rollback. Warning about a failed delete and returning success left a
//     completed generation active, so the next forward run merged against a
//     stale baseline and ITS rollback restored the pre-PREVIOUS state.
//
// The unifying rule the four share: a generation is consumed only when its
// restoration is COMPLETE (no failed rows, no pending rows) and its record has
// atomically left the active namespace. Anything less keeps the record.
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
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/gui"
	"mcp-local-hub/internal/process"

	"github.com/spf13/cobra"
)

// mcpFrontReconcileSerenaReportLeaf is the state-file basename the forward
// reconcile persists its pre-reconcile record under, so a LATER, separate
// `--rollback` invocation can restore each rewritten client from the exact
// state the forward run captured. Lives alongside the other install-side
// state-bookkeeping files under DaemonStateDir(), written through the same
// hardened WriteStateFileAtomic pipeline every other state file uses.
//
// (The basename still says "serena-report" for byte-compatibility with the
// path this branch already wrote; the artifact now carries the LSP pre-state
// and the pinned serena backups too — see mcpFrontReconcileReport.)
const mcpFrontReconcileSerenaReportLeaf = "mcp-front-reconcile-serena-report.json"

// mcpFrontReconcilePinDirLeaf is the directory, sibling to the report, holding
// the pinned first-generation client-config backups the record's serena rows
// restore from. It deliberately lives OUTSIDE the client-config directory and
// carries none of the `.bak-mcp-local-hub-` naming, so no rolling-retention
// pass can see it (pruneOldTimestamped keys on that prefix next to the live
// config).
//
// It holds whole client-config copies, which can contain header tokens and
// stdio `env` secrets, so every pin is written through
// api.WriteStateFileBytesAtomic (handle-bound owner-only DACL) — the same
// posture as the adopt-provenance snapshots documented in CLAUDE.md, and for
// the same reason.
const mcpFrontReconcilePinDirLeaf = "mcp-front-reconcile-pins"

// mcpFrontReconcileReportVersion is the newest schema this binary understands.
// Initial GUI-to-front generation writes remain explicitly version 4; only a
// conditional front-to-front rebase emits version 5 and its route activation.
//
// Version 3 makes recovery authority per exact row. Version 4 adds the
// recoverable cross-file generation-admission handshake. Version 5 adds the
// pre-activation route handoff used only for a front-to-front rebase. Versions 1 and 2 lack the
// immutable `(surface, client, language, entry_name)` row, active plan,
// pre/intended attempt, and effective applied receipt needed to distinguish a
// successful write from a retry that did not write. They are read-only refused
// with `legacy-ownership-unproven`; neither is upgraded in place.
const mcpFrontReconcileReportVersion = 6

const (
	mcpFrontReconcileVersion4 = 4
	mcpFrontReconcileVersion5 = 5
	mcpFrontReconcileVersion6 = mcpFrontReconcileReportVersion
)

// The state-file reader caps ordinary control files at 1 MiB. Refuse a
// recovery record before publishing it when the same reader could not load it
// on the next invocation.
const mcpFrontReconcileReportMaxBytes = 1 << 20

const mcpFrontReconcileVersion3 = 3

const mcpFrontReconcileVersion2 = 2

// mcpFrontReconcileLegacyReportVersion is the pre-pinning artifact schema.
const mcpFrontReconcileLegacyReportVersion = 1

// mcpFrontReconcileReport is the persisted pre-reconcile record.
//
// Rows own the durable contract. Each row keeps its first baseline immutable,
// its current generation's exact prepared attempt, the latest proven applied
// receipt for that row, and its durable rollback disposition. ActivePlan is
// one complete captured population for Generation; it is published before the
// first write and cannot be replaced while any attempt is uncertain.
//
// No top-level compatibility projection is persisted: Rows are the only
// mutation and rollback authority. A rollback retires the artifact only after
// a durable re-read shows every row in a terminal disposition.
type mcpFrontReconcileReport struct {
	Version             int                             `json:"version"`
	SnapshotComplete    bool                            `json:"snapshot_complete"`
	Generation          int                             `json:"generation,omitempty"`
	Rows                map[string]mcpFrontReconcileRow `json:"rows"`
	ActivePlan          *mcpFrontReconcilePlan          `json:"active_plan,omitempty"`
	Settled             bool                            `json:"settled,omitempty"`
	GenerationAdmission *mcpFrontGenerationAdmission    `json:"generation_admission,omitempty"`
	RouteActivation     *mcpFrontRouteActivation        `json:"route_activation,omitempty"`
}

func writeMCPFrontReconcileReport(path string, report *mcpFrontReconcileReport) error {
	raw, err := marshalMCPFrontReconcileReport(report)
	if err != nil {
		return err
	}
	return api.WriteStateFileBytesAtomic(path, raw)
}

func marshalMCPFrontReconcileReport(report *mcpFrontReconcileReport) ([]byte, error) {
	raw, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("marshal recovery report: %w", err)
	}
	if len(raw) > mcpFrontReconcileReportMaxBytes {
		return nil, fmt.Errorf("recovery report size %d exceeds readable cap %d", len(raw), mcpFrontReconcileReportMaxBytes)
	}
	return raw, nil
}

type mcpFrontGenerationAdmission struct {
	Phase       string                            `json:"phase"`
	FromEpoch   api.MCPFrontRoutingTargetSnapshot `json:"from_epoch"`
	ToEpoch     api.MCPFrontRoutingTargetSnapshot `json:"to_epoch"`
	Descriptors *mcpFrontRouteDescriptorBinding   `json:"route_descriptors,omitempty"`
}

const mcpFrontGenerationAdmissionPrepared = "prepared"

type mcpFrontRouteActivation struct {
	Phase       string                            `json:"phase"`
	FromEpoch   api.MCPFrontRoutingTargetSnapshot `json:"from_epoch"`
	ToEpoch     api.MCPFrontRoutingTargetSnapshot `json:"to_epoch"`
	Descriptors *mcpFrontRouteDescriptorBinding   `json:"route_descriptors,omitempty"`
}

const mcpFrontRouteActivationPrepared = "prepared"

type mcpFrontRouteDescriptorBinding struct {
	Mode        string `json:"mode"`
	Source      string `json:"source_sha256,omitempty"`
	Destination string `json:"destination_sha256"`
}

const (
	mcpFrontRouteProjected = "owned-projection"
	mcpFrontRouteObserved  = "observed-destination"
)

// Canonical row encoding from the bound Route activation work.
func mcpFrontRouteDescriptorDigest(d api.SupervisorDaemon) (string, error) {
	if !api.IsBuiltinRouteDaemon(d) || d.Command == "" || d.Port <= 0 {
		return "", errors.New("invalid canonical Route activation descriptor")
	}
	raw, err := json.Marshal(d)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(raw)), nil
}

func bindMCPFrontRouteDescriptor(role string, row *api.SupervisorDaemon) (string, error) {
	if row == nil {
		return "", errors.New("missing route descriptor for evidence")
	}
	digest, err := mcpFrontRouteDescriptorDigest(*row)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte("mcp-front-v6-route-descriptor/"+role+"\x00"+digest))), nil
}

func newMCPFrontRouteDescriptorBinding(before, after *api.SupervisorDaemon, projected bool) (*mcpFrontRouteDescriptorBinding, error) {
	destination, err := bindMCPFrontRouteDescriptor("destination", after)
	if err != nil {
		return nil, err
	}
	binding := &mcpFrontRouteDescriptorBinding{Mode: mcpFrontRouteObserved, Destination: destination}
	if projected {
		source, err := bindMCPFrontRouteDescriptor("source", before)
		if err != nil {
			return nil, err
		}
		binding.Mode = mcpFrontRouteProjected
		binding.Source = source
	}
	return binding, nil
}

func validateMCPFrontRouteDescriptorBinding(version int, binding *mcpFrontRouteDescriptorBinding, requireProjection bool) error {
	if version < mcpFrontReconcileVersion6 && binding == nil {
		return nil
	}
	if version != mcpFrontReconcileVersion6 || binding == nil {
		return errors.New("route descriptor evidence requires a complete version-6 marker")
	}
	valid := func(digest string) bool {
		raw, err := hex.DecodeString(digest)
		return err == nil && len(raw) == sha256.Size && hex.EncodeToString(raw) == digest
	}
	if !valid(binding.Destination) {
		return errors.New("invalid destination route descriptor evidence")
	}
	switch binding.Mode {
	case mcpFrontRouteProjected:
		if !valid(binding.Source) {
			return errors.New("invalid source route descriptor evidence")
		}
	case mcpFrontRouteObserved:
		if requireProjection || binding.Source != "" {
			return errors.New("observed destination cannot establish expected route projection")
		}
	default:
		return errors.New("invalid route descriptor evidence mode")
	}
	return nil
}

type mcpFrontRouteActivationRecoveryError struct {
	Reason     string
	Activation *mcpFrontRouteActivation
	Err        error
}

func (e *mcpFrontRouteActivationRecoveryError) Error() string {
	if e == nil {
		return ""
	}
	return fmt.Sprintf("mcp-front-route-activation-%s: %v", e.Reason, e.Err)
}

func (e *mcpFrontRouteActivationRecoveryError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

func newMCPFrontRouteActivationRecoveryError(reason string, activation *mcpFrontRouteActivation, err error) error {
	var copied *mcpFrontRouteActivation
	if activation != nil {
		value := *activation
		copied = &value
	}
	return &mcpFrontRouteActivationRecoveryError{Reason: reason, Activation: copied, Err: err}
}

func mcpFrontRouteActivationRecoveryReason(ctx context.Context, err error, fallback string) string {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
		return "cancelled"
	}
	return fallback
}

type mcpFrontRouteActivationRecoveryOps struct {
	acquireLock      func(context.Context, string) (func(), error)
	readReport       func(string) (*mcpFrontReconcileReport, error)
	routingState     func() (api.MCPFrontRoutingTargetSnapshot, error)
	projectRoute     func(context.Context, mcpFrontRouteActivation) error
	reconcile        func(context.Context) error
	preflight        func(context.Context, int) error
	assertAbsent     func(context.Context, int) error
	verifyDescriptor func(mcpFrontRouteActivation, int) error
	persist          func(string, *mcpFrontReconcileReport) error
	emit             func(api.SupervisorEvent) error
}

func recoverMCPFrontRouteActivationLocked(ctx context.Context, reportPath string, ops mcpFrontRouteActivationRecoveryOps) (*mcpFrontRouteActivation, error) {
	if err := ctx.Err(); err != nil {
		return nil, newMCPFrontRouteActivationRecoveryError("cancelled", nil, err)
	}
	if ops.readReport == nil || ops.routingState == nil || ops.projectRoute == nil || ops.reconcile == nil || ops.preflight == nil || ops.assertAbsent == nil || ops.verifyDescriptor == nil || ops.persist == nil {
		return nil, newMCPFrontRouteActivationRecoveryError("dependencies-unavailable", nil, errors.New("recovery dependencies are unavailable"))
	}
	report, err := ops.readReport(reportPath)
	if err != nil {
		return nil, newMCPFrontRouteActivationRecoveryError("decode-version-refusal", nil, err)
	}
	if report == nil || report.RouteActivation == nil {
		return nil, nil
	}
	activation := *report.RouteActivation
	if err := validateMCPFrontReconcileReport(report, reportPath); err != nil {
		return nil, newMCPFrontRouteActivationRecoveryError("decode-version-refusal", &activation, err)
	}
	routing, err := ops.routingState()
	if err != nil {
		return nil, newMCPFrontRouteActivationRecoveryError(mcpFrontRouteActivationRecoveryReason(ctx, err, "routing-epoch-mismatch"), &activation, err)
	}
	if !mcpFrontRoutingEpochEqual(routing, activation.FromEpoch) {
		return nil, newMCPFrontRouteActivationRecoveryError("routing-epoch-mismatch", &activation, fmt.Errorf("routing=%+v from=%+v", routing, activation.FromEpoch))
	}
	if err := ops.projectRoute(ctx, activation); err != nil {
		reason := "descriptor-mismatch"
		if strings.Contains(err.Error(), "routing-epoch-mismatch") {
			reason = "routing-epoch-mismatch"
		}
		reason = mcpFrontRouteActivationRecoveryReason(ctx, err, reason)
		return nil, newMCPFrontRouteActivationRecoveryError(reason, &activation, err)
	}
	if activation.Descriptors != nil {
		if err := ctx.Err(); err != nil {
			return nil, newMCPFrontRouteActivationRecoveryError("cancelled", &activation, err)
		}
		if err := ops.reconcile(ctx); err != nil {
			return nil, newMCPFrontRouteActivationRecoveryError(mcpFrontRouteActivationRecoveryReason(ctx, err, "reconcile-failed"), &activation, err)
		}
	}
	if err := ops.preflight(ctx, activation.FromEpoch.Port); err != nil {
		return nil, newMCPFrontRouteActivationRecoveryError(mcpFrontRouteActivationRecoveryReason(ctx, err, "settlement-failed"), &activation, err)
	}
	if err := ops.assertAbsent(ctx, activation.ToEpoch.Port); err != nil {
		return nil, newMCPFrontRouteActivationRecoveryError(mcpFrontRouteActivationRecoveryReason(ctx, err, "settlement-failed"), &activation, err)
	}
	routing, err = ops.routingState()
	if err != nil || !mcpFrontRoutingEpochEqual(routing, activation.FromEpoch) {
		if err == nil {
			err = fmt.Errorf("routing=%+v from=%+v", routing, activation.FromEpoch)
		}
		return nil, newMCPFrontRouteActivationRecoveryError("routing-epoch-mismatch", &activation, err)
	}
	if err := ops.verifyDescriptor(activation, activation.FromEpoch.Port); err != nil {
		return nil, newMCPFrontRouteActivationRecoveryError(mcpFrontRouteActivationRecoveryReason(ctx, err, "descriptor-mismatch"), &activation, err)
	}
	if err := ctx.Err(); err != nil {
		return nil, newMCPFrontRouteActivationRecoveryError("cancelled", &activation, err)
	}
	durable, err := ops.readReport(reportPath)
	if err != nil || durable == nil || !reflect.DeepEqual(durable, report) {
		if err == nil {
			err = errors.New("route activation report changed during recovery")
		}
		return nil, newMCPFrontRouteActivationRecoveryError("routing-epoch-mismatch", &activation, err)
	}
	cleared := *durable
	cleared.RouteActivation = nil
	if err := ops.persist(reportPath, &cleared); err != nil {
		return nil, newMCPFrontRouteActivationRecoveryError("clear-failed", &activation, err)
	}
	verified, err := ops.readReport(reportPath)
	if err != nil || verified == nil || !reflect.DeepEqual(verified, &cleared) {
		if err == nil {
			err = errors.New("route activation clear did not persist exactly")
		}
		return nil, newMCPFrontRouteActivationRecoveryError("clear-failed", &activation, err)
	}
	return &activation, nil
}

const mcpFrontRouteActivationLockRetryDelay = 50 * time.Millisecond

func acquireMCPFrontReconcileLockContext(ctx context.Context, path string) (func(), error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		lock, err := api.AcquireSupervisorLock(path)
		if err == nil {
			return lock.Release, nil
		}
		if !strings.Contains(err.Error(), "supervisor.lock held") {
			return nil, err
		}
		timer := time.NewTimer(mcpFrontRouteActivationLockRetryDelay)
		select {
		case <-ctx.Done():
			if !timer.Stop() {
				<-timer.C
			}
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
}

var errMCPFrontRouteProjectionRefused = errors.New("route descriptor projection refused")

func validateMCPFrontRouteDescriptorAtPorts(intent *api.SupervisorIntentFile, command string, ports ...int) error {
	row, err := api.UniqueBuiltinRouteDaemon(intent)
	if err != nil {
		return err
	}
	if row == nil {
		return errors.New("descriptor-mismatch: built-in route descriptor is absent")
	}
	for _, port := range ports {
		if row.Command == command && row.Port == port {
			return nil
		}
	}
	return errors.New("descriptor-mismatch: built-in route descriptor is not an admitted endpoint")
}

func projectMCPFrontRouteActivationSource(ctx context.Context, stateDir string, a *api.API, activation mcpFrontRouteActivation) error {
	command, err := mcpFrontRouteRuntimeImageFn(stateDir)
	if err != nil {
		return fmt.Errorf("descriptor-mismatch: resolve supervisor runtime image: %w", err)
	}
	if command == "" {
		return errors.New("descriptor-mismatch: supervisor runtime image is empty")
	}
	return projectMCPFrontRouteActivationSourceWithCommand(ctx, stateDir, a, activation, command)
}

// Forward staging writes a canonical destination. Recover the exact source
// spelling from the two supported preimages without normalizing the evidence.
func preparedMCPFrontRouteRows(activation mcpFrontRouteActivation, command string) (api.SupervisorDaemon, api.SupervisorDaemon, error) {
	source := api.BuildBuiltinRouteDaemon(command, activation.FromEpoch.Port)
	destination := api.BuildBuiltinRouteDaemon(command, activation.ToEpoch.Port)
	for _, name := range []string{api.BuiltinRouteTaskName, strings.TrimPrefix(api.BuiltinRouteTaskName, `\`)} {
		source.TaskName = name
		binding, err := newMCPFrontRouteDescriptorBinding(&source, &destination, true)
		if err != nil {
			return source, destination, err
		}
		if *binding == *activation.Descriptors {
			return source, destination, nil
		}
	}
	return source, destination, errors.New("descriptor-mismatch: authenticated runtime image differs from prepared route descriptors")
}

func projectMCPFrontRouteActivationSourceWithCommand(ctx context.Context, stateDir string, a *api.API, activation mcpFrontRouteActivation, command string) error {
	epoch := api.MCPFrontRouteDaemonTarget(activation.FromEpoch)
	if activation.Descriptors == nil {
		// A legacy marker can verify an existing source but cannot prove ownership of B.
		intent, err := api.ReadSupervisorIntent(filepath.Join(stateDir, "supervisor-intent.json"))
		if err != nil {
			return err
		}
		if err := validateMCPFrontRouteDescriptorAtPorts(intent, command, epoch.Port); err != nil {
			return err
		}
		row, err := api.UniqueBuiltinRouteDaemon(intent)
		if err != nil {
			return err
		}
		return projectMCPFrontRouteDescriptor(ctx, filepath.Join(stateDir, "supervisor-intent.json"), a, epoch, row, row, true, nil)
	}
	source, destination, err := preparedMCPFrontRouteRows(activation, command)
	if err != nil {
		return err
	}
	return projectMCPFrontRouteDescriptor(ctx, filepath.Join(stateDir, "supervisor-intent.json"), a, epoch, &destination, &source, true, nil)
}

// Both forward staging and recovery compare the route row inside the intent
// mutation while the shared route epoch lease is held. Callers own any later IPC.
func projectMCPFrontRouteDescriptor(ctx context.Context, intentPath string, a *api.API, epoch api.MCPFrontRouteDaemonTarget, before, after *api.SupervisorDaemon, allowAlreadyApplied bool, beforeWrite func() error) error {
	mayPublish := false
	err := a.WithMCPFrontRouteDaemonTargetLease(ctx, func(target api.MCPFrontRouteDaemonTarget) error {
		if target != epoch {
			return fmt.Errorf("routing-epoch-mismatch: target=%+v observed=%+v", target, epoch)
		}
		result, err := api.MutateSupervisorIntentIfChangedReturning(intentPath, func(intent *api.SupervisorIntentFile) (bool, error) {
			if err := ctx.Err(); err != nil {
				return false, err
			}
			row, err := api.UniqueBuiltinRouteDaemon(intent)
			if err != nil {
				return false, err
			}
			matchesBefore := reflect.DeepEqual(row, before)
			if reflect.DeepEqual(row, after) && (matchesBefore || allowAlreadyApplied) {
				return false, nil
			}
			if !matchesBefore {
				return false, errors.New("descriptor-mismatch: built-in route descriptor changed since observation")
			}
			if err := ctx.Err(); err != nil {
				return false, err
			}
			mayPublish = true
			if beforeWrite != nil {
				if err := beforeWrite(); err != nil {
					return false, err
				}
			}
			if err := ctx.Err(); err != nil {
				return false, err
			}
			if after == nil || !api.IsBuiltinRouteDaemon(*after) || after.Command == "" || after.Port <= 0 || after.Port > 65535 {
				return false, errors.New("descriptor-mismatch: invalid Route projection")
			}
			if row != nil {
				*row = *after
				return true, nil
			}
			return api.EnsureBuiltinRouteDaemon(intent, after.Command, after.Port)
		})
		if err != nil {
			return err
		}
		persisted := result.Intent
		if result.Changed {
			persisted, err = api.ReadSupervisorIntentIfPresentObserved(ctx, intentPath)
			if err != nil {
				return fmt.Errorf("read back route descriptor: %w", err)
			}
		}
		row, err := api.UniqueBuiltinRouteDaemon(persisted)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(row, after) {
			return errors.New("descriptor-mismatch: persisted route descriptor differs from the admitted projection")
		}
		return nil
	})
	if err != nil && !mayPublish {
		return fmt.Errorf("%w: %w", errMCPFrontRouteProjectionRefused, err)
	}
	return err
}

func verifyMCPFrontRouteActivationDescriptor(stateDir string, activation mcpFrontRouteActivation, port int) error {
	command, err := mcpFrontRouteRuntimeImageFn(stateDir)
	if err != nil {
		return fmt.Errorf("descriptor-mismatch: resolve supervisor runtime image: %w", err)
	}
	if command == "" {
		return errors.New("descriptor-mismatch: supervisor runtime image is empty")
	}
	return verifyMCPFrontRouteActivationDescriptorWithCommand(stateDir, activation, port, command)
}

func verifyMCPFrontRouteActivationDescriptorWithCommand(stateDir string, activation mcpFrontRouteActivation, port int, command string) error {
	intent, err := api.ReadSupervisorIntent(filepath.Join(stateDir, "supervisor-intent.json"))
	if err != nil {
		return err
	}
	if activation.Descriptors != nil {
		source, _, err := preparedMCPFrontRouteRows(activation, command)
		if err != nil {
			return err
		}
		row, err := api.UniqueBuiltinRouteDaemon(intent)
		if err != nil {
			return err
		}
		if port != source.Port || !reflect.DeepEqual(row, &source) {
			return errors.New("descriptor-mismatch: restored Route source differs from prepared evidence")
		}
		return nil
	}
	return validateMCPFrontRouteDescriptorAtPorts(intent, command, port)
}

func assertMCPFrontRouteListenerAbsent(ctx context.Context, port int) error {
	if port <= 0 || port > 65535 {
		return fmt.Errorf("destination listener port %d is invalid", port)
	}
	_, listening, err := api.LoopbackPortOwnerPIDContext(ctx, port)
	if err != nil {
		return fmt.Errorf("verify destination listener absence on port %d: %w", port, err)
	}
	if listening {
		return fmt.Errorf("destination listener on port %d still has a kernel owner", port)
	}
	return ctx.Err()
}

func newMCPFrontRouteActivationRecoveryOps(a *api.API, stateDir string, events *api.SupervisorEventLog) mcpFrontRouteActivationRecoveryOps {
	ops := mcpFrontRouteActivationRecoveryOps{
		acquireLock:  acquireMCPFrontReconcileLockContext,
		readReport:   readMCPFrontReconcileReport,
		routingState: a.MCPFrontRoutingTargetSnapshot,
		projectRoute: func(ctx context.Context, activation mcpFrontRouteActivation) error {
			return projectMCPFrontRouteActivationSource(ctx, stateDir, a, activation)
		},
		reconcile: func(ctx context.Context) error {
			_, err := mcpFrontSupervisorReconcileFn(ctx, true)
			return err
		},
		preflight: func(ctx context.Context, port int) error {
			return preflightMCPFrontReconcile(ctx, a, port)
		},
		assertAbsent: assertMCPFrontRouteListenerAbsent,
		verifyDescriptor: func(activation mcpFrontRouteActivation, port int) error {
			return verifyMCPFrontRouteActivationDescriptor(stateDir, activation, port)
		},
		persist: writeMCPFrontReconcileReport,
	}
	if events != nil {
		ops.emit = func(event api.SupervisorEvent) error {
			return events.EmitWithTimeout(event, time.Second)
		}
	}
	return ops
}

func emitMCPFrontRouteActivationRecovery(ops mcpFrontRouteActivationRecoveryOps, severity, event string, activation *mcpFrontRouteActivation, reason string, err error) {
	if ops.emit == nil {
		return
	}
	body := map[string]any{"reason": reason}
	if activation != nil {
		body["from_generation"] = activation.FromEpoch.Generation
		body["from_port"] = activation.FromEpoch.Port
		body["to_generation"] = activation.ToEpoch.Generation
		body["to_port"] = activation.ToEpoch.Port
	}
	if err != nil {
		body["err"] = err.Error()
	}
	_ = ops.emit(api.SupervisorEvent{Severity: severity, Source: "reconcile", Event: event, TaskName: api.BuiltinRouteTaskName, Body: body})
}

func recoverMCPFrontRouteActivation(ctx context.Context, stateDir string, ops mcpFrontRouteActivationRecoveryOps) error {
	if ops.acquireLock == nil {
		err := newMCPFrontRouteActivationRecoveryError("dependencies-unavailable", nil, errors.New("transaction lock dependency is unavailable"))
		emitMCPFrontRouteActivationRecovery(ops, "warn", "mcp-front-route-activation-recovery-failed", nil, "dependencies-unavailable", err)
		return err
	}
	release, err := ops.acquireLock(ctx, filepath.Join(stateDir, mcpFrontReconcileLockLeaf))
	if err != nil {
		reason := "lock-timeout"
		if errors.Is(err, context.Canceled) {
			reason = "cancelled"
		}
		wrapped := newMCPFrontRouteActivationRecoveryError(reason, nil, err)
		emitMCPFrontRouteActivationRecovery(ops, "warn", "mcp-front-route-activation-recovery-failed", nil, reason, wrapped)
		return wrapped
	}
	defer release()
	return recoverMCPFrontRouteActivationUnderHeldLock(ctx, filepath.Join(stateDir, mcpFrontReconcileSerenaReportLeaf), ops)
}

func recoverMCPFrontRouteActivationUnderHeldLock(ctx context.Context, reportPath string, ops mcpFrontRouteActivationRecoveryOps) error {
	recovered, err := recoverMCPFrontRouteActivationLocked(ctx, reportPath, ops)
	if err != nil {
		var recoveryErr *mcpFrontRouteActivationRecoveryError
		reason := "recovery-failed"
		var activation *mcpFrontRouteActivation
		if errors.As(err, &recoveryErr) {
			reason = recoveryErr.Reason
			activation = recoveryErr.Activation
		}
		emitMCPFrontRouteActivationRecovery(ops, "warn", "mcp-front-route-activation-recovery-failed", activation, reason, err)
		return err
	}
	if recovered != nil {
		emitMCPFrontRouteActivationRecovery(ops, "info", "mcp-front-route-activation-recovered", recovered, "recovered", nil)
	}
	return nil
}

type mcpFrontReconcileRow struct {
	Surface     string                       `json:"surface"`
	Client      string                       `json:"client"`
	Language    string                       `json:"language,omitempty"`
	EntryName   string                       `json:"entry_name"`
	Baseline    mcpFrontEntryState           `json:"baseline"`
	BaselineSet bool                         `json:"baseline_set"`
	Pin         *mcpFrontSerenaPin           `json:"pin,omitempty"`
	Attempt     *mcpFrontReconcileAttempt    `json:"attempt,omitempty"`
	Applied     *mcpFrontAppliedReceipt      `json:"applied,omitempty"`
	Disposition *mcpFrontRollbackDisposition `json:"disposition,omitempty"`
}

type mcpFrontReconcilePlan struct {
	Generation int                       `json:"generation"`
	Port       int                       `json:"port"`
	Rows       []string                  `json:"rows"`
	Operations []mcpFrontReconcilePlanOp `json:"operations"`
}

type mcpFrontReconcilePlanOp struct {
	RowKey        string             `json:"row_key"`
	Operation     string             `json:"operation"`
	PreState      mcpFrontEntryState `json:"pre_state"`
	IntendedState mcpFrontEntryState `json:"intended_state"`
	PinBound      bool               `json:"pin_bound"`
	Pin           *mcpFrontSerenaPin `json:"pin,omitempty"`
}

type mcpFrontEntryState struct {
	Present     bool                        `json:"present"`
	Fingerprint string                      `json:"fingerprint,omitempty"`
	LSP         *api.LSPRouterEntrySnapshot `json:"lsp,omitempty"`
}

type mcpFrontReconcileAttempt struct {
	Generation    int                `json:"generation"`
	Operation     string             `json:"operation"`
	PreState      mcpFrontEntryState `json:"pre_state"`
	IntendedState mcpFrontEntryState `json:"intended_state"`
	State         string             `json:"state"`
}

type mcpFrontAppliedReceipt struct {
	Generation int                `json:"generation"`
	Port       int                `json:"port"`
	PostState  mcpFrontEntryState `json:"post_state"`
}

type mcpFrontRollbackDisposition struct {
	State               string `json:"state"`
	Reason              string `json:"reason,omitempty"`
	DependencyEntryName string `json:"dependency_entry_name,omitempty"`
}

const (
	mcpFrontSurfaceSerena = "serena"
	mcpFrontSurfaceLSP    = "lsp"

	mcpFrontAttemptPrepared             = "prepared"
	mcpFrontAttemptConfirmedNoWrite     = "confirmed-no-write"
	mcpFrontAttemptApplied              = "applied"
	mcpFrontAttemptConflict             = "conflict"
	mcpFrontAttemptPreconditionConflict = "precondition-conflict"

	mcpFrontDispositionBaselineOnly = "baseline-only"
	mcpFrontDispositionRestored     = "restored"
	mcpFrontDispositionConflict     = "skipped-conflict"
	mcpFrontDispositionPending      = "pending"
	mcpFrontDispositionFailed       = "failed"
)

func mcpFrontReconcileRowKey(surface, client, language, entryName string) string {
	return surface + "\x00" + client + "\x00" + language + "\x00" + entryName
}

func mcpFrontRowKey(row mcpFrontReconcileRow) string {
	return mcpFrontReconcileRowKey(row.Surface, row.Client, row.Language, row.EntryName)
}

func snapshotEntryNameCLI(row api.LSPRouterEntrySnapshot) string {
	if row.EntryName != "" {
		return row.EntryName
	}
	return api.LSPRouterEntryName(row.Language)
}

func mcpFrontLSPState(row api.LSPRouterEntrySnapshot) mcpFrontEntryState {
	copy := row
	return mcpFrontEntryState{Present: row.Present, LSP: &copy}
}

func mcpFrontSerenaState(fingerprint string) mcpFrontEntryState {
	return mcpFrontEntryState{Present: fingerprint != "", Fingerprint: fingerprint}
}

func mcpFrontStateEqual(a, b mcpFrontEntryState) bool {
	return a.Present == b.Present &&
		a.Fingerprint == b.Fingerprint &&
		reflect.DeepEqual(a.LSP, b.LSP)
}

// mcpFrontSerenaPinBinding is the single owner of the relationship between a
// Serena row's retained pin and its current ActivePlan operation. A false
// PinBound is deliberately distinguishable from a current explicit pinless
// operation: unshipped v3 artifacts that never captured the binding must be
// read-only refused rather than upgraded from mutable row metadata.
type mcpFrontSerenaPinBinding string

const (
	mcpFrontSerenaPinBoundPinless mcpFrontSerenaPinBinding = "bound-pinless"
	mcpFrontSerenaPinBoundPresent mcpFrontSerenaPinBinding = "bound-present"
	mcpFrontSerenaPinUnbound      mcpFrontSerenaPinBinding = "unbound"
	mcpFrontSerenaPinInvalid      mcpFrontSerenaPinBinding = "invalid"
)

func cloneMCPFrontSerenaPin(pin *mcpFrontSerenaPin) *mcpFrontSerenaPin {
	if pin == nil {
		return nil
	}
	copy := *pin
	return &copy
}

func mcpFrontSerenaPinEqual(a, b *mcpFrontSerenaPin) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Client == b.Client &&
		a.Origin == b.Origin &&
		a.Path == b.Path &&
		a.SHA256 == b.SHA256
}

// mcpFrontPlanOperationForRow constructs the only persisted plan operation
// shape. Serena operations copy the exact first-baseline pin instead of
// sharing a pointer with the mutable row value; LSP has no Serena authority.
func mcpFrontPlanOperationForRow(
	key string,
	row mcpFrontReconcileRow,
	operation string,
	preState, intendedState mcpFrontEntryState,
) mcpFrontReconcilePlanOp {
	op := mcpFrontReconcilePlanOp{
		RowKey: key, Operation: operation, PreState: preState, IntendedState: intendedState,
	}
	if row.Surface == mcpFrontSurfaceSerena {
		op.PinBound = true
		op.Pin = cloneMCPFrontSerenaPin(row.Pin)
	}
	return op
}

func mcpFrontPlanOperationEqual(a, b mcpFrontReconcilePlanOp) bool {
	return a.RowKey == b.RowKey &&
		a.Operation == b.Operation &&
		mcpFrontStateEqual(a.PreState, b.PreState) &&
		mcpFrontStateEqual(a.IntendedState, b.IntendedState) &&
		a.PinBound == b.PinBound &&
		mcpFrontSerenaPinEqual(a.Pin, b.Pin)
}

func mcpFrontSerenaPinMetadataValid(row mcpFrontReconcileRow, pin *mcpFrontSerenaPin) bool {
	if pin == nil || pin.Client == "" || pin.Client != row.Client || pin.Origin == "" || pin.Path == "" {
		return false
	}
	digest, err := hex.DecodeString(pin.SHA256)
	return err == nil && len(digest) == sha256.Size && hex.EncodeToString(digest) == pin.SHA256
}

// classifyMCPFrontSerenaPinBinding verifies both exact equality and the Pin's
// immutable metadata before any classifier, validator, or loader relies on it.
func classifyMCPFrontSerenaPinBinding(row mcpFrontReconcileRow, op mcpFrontReconcilePlanOp) mcpFrontSerenaPinBinding {
	if !op.PinBound {
		return mcpFrontSerenaPinUnbound
	}
	if row.Pin == nil && op.Pin == nil {
		return mcpFrontSerenaPinBoundPinless
	}
	if !mcpFrontSerenaPinEqual(row.Pin, op.Pin) {
		return mcpFrontSerenaPinInvalid
	}
	if !mcpFrontSerenaPinMetadataValid(row, row.Pin) {
		return mcpFrontSerenaPinInvalid
	}
	return mcpFrontSerenaPinBoundPresent
}

func requireMCPFrontSerenaPinBinding(key string, row mcpFrontReconcileRow, op mcpFrontReconcilePlanOp) (mcpFrontSerenaPinBinding, error) {
	binding := classifyMCPFrontSerenaPinBinding(row, op)
	switch binding {
	case mcpFrontSerenaPinBoundPinless, mcpFrontSerenaPinBoundPresent:
		return binding, nil
	case mcpFrontSerenaPinUnbound:
		return binding, fmt.Errorf("serena-pin-set-invalid: row %q has unbound pin binding", key)
	default:
		if row.Pin == nil || op.Pin == nil || !mcpFrontSerenaPinEqual(row.Pin, op.Pin) {
			return binding, fmt.Errorf("serena-pin-set-invalid: row %q has mismatched pin binding", key)
		}
		return binding, fmt.Errorf("serena-pin-set-invalid: row %q has malformed pin binding", key)
	}
}

// mcpFrontAttemptUncertain is the SINGLE OWNER of the question "may this
// durable attempt have written a client entry, with nothing on this host able
// to prove whether it did?".
//
// WHY IT IS A FUNCTION AND NOT THREE `case` LISTS. The two uncertain states
// arrive by different roads and look unrelated at each individual call site.
// `prepared` is an attempt whose process never came back to record an outcome;
// `conflict` is an attempt that DID come back, and whose same-call readback saw
// a third value that is neither the pre-state nor the intended state. Both mean
// exactly one thing downstream — no receipt may be synthesised and no later
// generation may bury the row (I4, I10) — and three separate consumers
// independently decided which states qualify:
//
//   - effectiveMCPFrontAppliedReceipt classified BOTH as uncertain;
//   - validateMCPFrontReconcileReport refused BOTH from a superseded generation;
//   - settleMCPFrontReconcileAttempts filtered on `prepared` ALONE.
//
// The odd one out was not a style difference. A `conflict` row skipped by
// settlement was copied into the next generation verbatim while the active plan
// advanced, which produced an artifact the validator then refused — closing the
// forward path AND `--rollback` on clients already sitting on the front port.
// One owner makes the three consumers agree by construction, and makes a sixth
// attempt state a compile-adjacent decision here rather than three silent ones
// elsewhere.
func mcpFrontAttemptUncertain(state string) bool {
	switch state {
	case mcpFrontAttemptPrepared, mcpFrontAttemptConflict:
		return true
	default:
		return false
	}
}

func effectiveMCPFrontAppliedReceipt(row mcpFrontReconcileRow) (*mcpFrontAppliedReceipt, bool) {
	if row.Attempt != nil {
		if mcpFrontAttemptUncertain(row.Attempt.State) {
			return nil, true
		}
		switch row.Attempt.State {
		case mcpFrontAttemptPreconditionConflict:
			// A no-invocation conflict creates no new authority. If an older applied
			// receipt exists, it remains the sole rollback authority.
			return row.Applied, false
		case mcpFrontAttemptApplied:
			if row.Applied == nil {
				return nil, true
			}
		case mcpFrontAttemptConfirmedNoWrite:
			// The previous successful receipt remains the effective owner.
		default:
			return nil, true
		}
	}
	return row.Applied, false
}

// mcpFrontSerenaConflictClass is the sole classifier for the admissible
// no-invocation Serena conflict shapes. Callers must not reconstruct the
// authority decision from a complementary boolean: the retained-pin cases
// carry different rollback obligations from a first-generation conflict.
type mcpFrontSerenaConflictClass string

const (
	mcpFrontSerenaConflictNotPreconditionConflict   mcpFrontSerenaConflictClass = "not-precondition-conflict"
	mcpFrontSerenaConflictFreshAuthorityFreePinless mcpFrontSerenaConflictClass = "fresh-authority-free-pinless"
	mcpFrontSerenaConflictRetainedPinnedNoReceipt   mcpFrontSerenaConflictClass = "retained-pinned-no-receipt"
	mcpFrontSerenaConflictRetainedPriorApplied      mcpFrontSerenaConflictClass = "retained-prior-applied"
	mcpFrontSerenaConflictInvalid                   mcpFrontSerenaConflictClass = "invalid"
)

func classifyMCPFrontSerenaConflict(report *mcpFrontReconcileReport, key string, row mcpFrontReconcileRow) mcpFrontSerenaConflictClass {
	if row.Attempt == nil || row.Attempt.State != mcpFrontAttemptPreconditionConflict {
		return mcpFrontSerenaConflictNotPreconditionConflict
	}
	if row.Disposition == nil ||
		(row.Disposition.State != mcpFrontDispositionConflict && row.Disposition.State != mcpFrontDispositionPending) {
		return mcpFrontSerenaConflictInvalid
	}
	if report == nil || report.ActivePlan == nil || row.Surface != mcpFrontSurfaceSerena ||
		row.Client == "" || row.Language != "" || row.EntryName != "serena" ||
		!row.BaselineSet || row.Baseline.LSP != nil ||
		row.Baseline.Present != (row.Baseline.Fingerprint != "") ||
		row.Disposition.DependencyEntryName != "" ||
		row.Attempt.Generation != report.Generation ||
		report.ActivePlan.Generation != report.Generation ||
		row.Attempt.Operation != "add" {
		return mcpFrontSerenaConflictInvalid
	}
	op, found := activeMCPFrontPlanOperation(report.ActivePlan, key)
	if !found || !mcpFrontPlanOperationEqual(op, mcpFrontPlanOperationForRow(
		key, row, row.Attempt.Operation, row.Attempt.PreState, row.Attempt.IntendedState,
	)) {
		return mcpFrontSerenaConflictInvalid
	}
	pinBinding := classifyMCPFrontSerenaPinBinding(row, op)
	switch {
	case pinBinding == mcpFrontSerenaPinBoundPinless && row.Applied == nil &&
		mcpFrontStateEqual(row.Baseline, row.Attempt.PreState) &&
		row.Disposition.State == mcpFrontDispositionConflict &&
		row.Disposition.Reason == "forward-plan-precondition-conflict":
		return mcpFrontSerenaConflictFreshAuthorityFreePinless
	case pinBinding == mcpFrontSerenaPinBoundPresent && row.Applied == nil &&
		row.Disposition.State == mcpFrontDispositionConflict &&
		row.Disposition.Reason == "forward-plan-precondition-conflict":
		return mcpFrontSerenaConflictRetainedPinnedNoReceipt
	case pinBinding == mcpFrontSerenaPinBoundPresent && row.Applied != nil &&
		row.Applied.Generation > 0 && row.Applied.Generation < row.Attempt.Generation &&
		row.Applied.Port > 0 && mcpFrontStateEqual(row.Applied.PostState, row.Attempt.PreState) &&
		row.Disposition.State == mcpFrontDispositionPending &&
		row.Disposition.Reason == "forward-precondition-conflict-prior-owned":
		return mcpFrontSerenaConflictRetainedPriorApplied
	default:
		return mcpFrontSerenaConflictInvalid
	}
}

// settleMCPFrontReconcileAttempts classifies every attempt that survived
// process re-entry and durably marks each uncertain row pending. Current value
// equality is not mutation causation: only the same-call ConditionalEntryMutator
// observation may create an applied receipt (I4).
//
// IT CLASSIFIES; IT DOES NOT DECIDE (invariant I11). It returns the sorted keys
// of the uncertain rows and lets each caller apply its own policy, because the
// two callers genuinely want opposite things from the same fact:
//
//   - FORWARD refuses. A row that may already have written a client entry
//     cannot be buried under a new generation, so one uncertain row anywhere
//     blocks the whole run — nothing has been mutated yet, and refusing costs
//     the operator a rollback.
//   - ROLLBACK continues. It is the one operation that can actually settle an
//     uncertain row, and every OTHER row is owed its inverse regardless. The
//     per-row machinery for this already exists on both surfaces
//     (effectiveMCPFrontAppliedReceipt marks a serena row pending and moves on;
//     LSPRouterRecoveryRow.Uncertain does the same per group).
//
// This function used to return a plain error for BOTH callers, which the
// rollback path could only treat as fatal. One client's transient post-write
// readback failure — no crash required — therefore aborted before the serena
// loop and restored NOTHING, leaving every other client stranded on the front
// port with no `--force` and no per-row escape. That is the whole of B2: not a
// missing feature, a caller-policy decision taken in the wrong place.
//
// The returned error is reserved for a DURABILITY failure. If the pending
// markers cannot be written, no later per-row disposition can be trusted
// either, so that one genuinely is global.
func settleMCPFrontReconcileAttempts(reportPath string, report *mcpFrontReconcileReport) ([]string, error) {
	if report == nil {
		return nil, nil
	}
	changed := false
	var uncertain []string
	for key, row := range report.Rows {
		if row.Attempt == nil || !mcpFrontAttemptUncertain(row.Attempt.State) {
			continue
		}
		uncertain = append(uncertain, key)
		// A pending disposition written by the run that CAUSED the uncertainty
		// is strictly more informative than anything this pass can say —
		// `forward-ownership-unknown` names the failed post-write readback that
		// produced it, and the failure-mode table keys on that discriminator.
		// Only a row with no pending marker yet gets the generic reason.
		if row.Disposition != nil && row.Disposition.State == mcpFrontDispositionPending {
			continue
		}
		row.Disposition = &mcpFrontRollbackDisposition{
			State: mcpFrontDispositionPending, Reason: "pending-ownership-unknown",
		}
		report.Rows[key] = row
		changed = true
	}
	sort.Strings(uncertain)
	if changed {
		if err := writeMCPFrontReconcileReport(reportPath, report); err != nil {
			return uncertain, fmt.Errorf("settle recovery attempts: %w", err)
		}
	}
	return uncertain, nil
}

// describeMCPFrontRowKeys renders raw NUL-separated row keys in the same
// `surface/client/language/entry` shape every other operator-facing message in
// this file uses.
func describeMCPFrontRowKeys(keys []string) string {
	out := make([]string, 0, len(keys))
	for _, key := range keys {
		out = append(out, strings.ReplaceAll(key, "\x00", "/"))
	}
	return strings.Join(out, ", ")
}

// mcpFrontSerenaPin is one client's retention-immune pre-reconcile backup.
type mcpFrontSerenaPin struct {
	Client string `json:"client"`
	Origin string `json:"origin"`
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

// mcpFrontReconcileTimeout bounds the whole reconcile-mcp-front run
// (liveness probe + every in-scope client write for both serena and LSP).
// Generous relative to the two per-request 2s budgets
// defaultRouterReadinessPing/mcpInitializeProbe use internally, since this
// wraps a full client-config walk across the fixed client set, not a
// single HTTP round-trip.
const mcpFrontReconcileTimeout = 30 * time.Second

// mcpFrontReconcileSerenaReportPathFn is a package-level test seam (mirrors
// resolveMCPFrontPortFn / reconcileSpawnFn's style elsewhere in this
// package). api.DaemonStateDir() resolves the Windows path via
// SHGetKnownFolderPath in a production build, which does NOT honor
// LOCALAPPDATA / MCPHUB_STATE_DIR_OVERRIDE unless the whole test binary is
// compiled with -tags test_state_path_env — an in-process test of this
// command that does not control its own build tags must not rely on that.
// Overriding this var lets a test point report persistence at a t.TempDir()
// directly, with zero risk of touching a real operator's state dir
// regardless of how the test binary was built.
//
// The pin directory is derived from the resolved report path, so it follows
// the seam automatically and a test never scatters pinned client configs
// outside its own temp dir.
var mcpFrontReconcileSerenaReportPathFn = mcpFrontReconcileSerenaReportPath

func mcpFrontReconcileSerenaReportPath() (string, error) {
	dir, err := api.DaemonStateDir()
	if err != nil {
		return "", fmt.Errorf("resolve state dir: %w", err)
	}
	return filepath.Join(dir, mcpFrontReconcileSerenaReportLeaf), nil
}

func mcpFrontReconcilePinDir(reportPath string) string {
	return filepath.Join(filepath.Dir(reportPath), mcpFrontReconcilePinDirLeaf)
}

// mcpFrontReconcileLockLeaf is the basename (sans the `.lock` /
// `.owner.json` suffixes api.AcquireSupervisorLock appends) of the flock that
// serializes ONE recovery transaction — a whole forward run, or a whole
// rollback — against any other invocation of this command.
//
// WHY (codex bot PR #588). The transaction is read-modify-write across several
// files: read the prior generation, capture the LSP pre-state, journal each
// serena backup, rewrite client configs, and finally retire the record by
// rename. Two concurrent invocations interleave on all of it. Both read the
// same prior generation and each writes a record missing the other's rows; a
// forward run racing a rollback can journal rows into a record the rollback is
// about to retire, so those clients end up rewritten with their recovery rows
// in a retired file. Every one of those outcomes leaves a client mutated with
// no usable way back — the exact property the whole record lifecycle exists to
// guarantee.
//
// It reuses api.AcquireSupervisorLock, the repo's existing state-dir flock
// primitive (internal/api/supervisor_lock.go, the same one the serena
// migrate/cutover interlock borrows), rather than inventing a second
// mechanism. It is a NEW basename, deliberately not supervisor.lock and not
// migration.lock: this command must not contend with the supervisor's own
// singleton (api.AssertMCPFrontPortSupervisorOwned PROBES supervisor.lock to
// prove a supervisor is live — holding it ourselves would make our own gate
// report no supervisor) and must not block, or be blocked by, a serena migrate
// holding migration.lock.
//
// NO DEADLOCK IS POSSIBLE: AcquireSupervisorLock is a TRY-lock. A second
// invocation fails immediately with the holder's PID rather than waiting, so a
// concurrent reader is never parked behind this one — and this command spawns
// no child process and is bounded by mcpFrontReconcileTimeout, so the hold is
// short and self-limiting. It is also the only lock this command takes, so it
// participates in no lock-ordering cycle.
const mcpFrontReconcileLockLeaf = "mcp-front-reconcile"

// runReconcileMCPFront dispatches to the forward reconcile or its rollback,
// with the WHOLE transaction serialized under one flock (see
// mcpFrontReconcileLockLeaf).
func runReconcileMCPFront(cmd *cobra.Command, rollback bool) error {
	a := api.NewAPI()
	reportPath, perr := mcpFrontReconcileSerenaReportPathFn()
	if perr != nil {
		return fmt.Errorf("reconcile-mcp-front: %w", perr)
	}
	// The lock lives beside the record it protects, so it follows the report
	// path seam automatically and a test is isolated without extra wiring.
	lock, lerr := api.AcquireSupervisorLock(filepath.Join(filepath.Dir(reportPath), mcpFrontReconcileLockLeaf))
	if lerr != nil {
		return fmt.Errorf("reconcile-mcp-front: another `mcphub install --reconcile-mcp-front` invocation is already running (%v); refusing to run two recovery transactions at once — they would interleave on the same pre-reconcile record and could leave a client rewritten with no usable rollback row. Wait for it to finish, then re-run", lerr)
	}
	defer lock.Release()

	if rollback {
		return runRollbackMCPFront(cmd, a, reportPath)
	}
	return runForwardReconcileMCPFront(cmd, a, reportPath)
}

// preflightMCPFrontReconcile establishes EVERY precondition the forward pass
// is about to depend on, before it mutates anything.
//
// WHY THIS IS ONE STEP (codex bot PR #588). Two of that round's findings were
// the same structural mistake seen from different sides: the command's only
// liveness proof lived INSIDE its first mutating call. ReconcileSerenaClients-
// ToRouter probes /serena/mcp as part of doing the serena rewrite, and that
// probe was treated as the whole command's gate — so the LSP leg, which points
// clients at a completely different route (/lsp/<language>/mcp) served by an
// independently-wired router, ran with no proof of its own. A gate that is a
// side effect of one surface's mutation can only ever cover that surface, and
// silently under-covers every surface added later.
//
// So the proof is hoisted out of the mutation and made explicit and total: one
// side-effect-free block that establishes ownership and liveness for EVERY
// endpoint this run will write into a client config. Adding a third surface
// later means adding its probe here, which is a visible, reviewable omission
// rather than an invisible one.
//
// Ordering is cheapest-and-most-decisive first: the two ownership assertions
// are local file/OS reads, the two liveness probes are loopback round-trips.
// Every failure returns before any write, so a refused run leaves ZERO side
// effects (in particular, no recovery record is created).
func preflightMCPFrontReconcile(ctx context.Context, a *api.API, port int) error {
	if oerr := assertMCPFrontPortNotForeignOwned(a, port); oerr != nil {
		return oerr
	}
	if serr := api.AssertMCPFrontPortSupervisorOwned(port); serr != nil {
		return serr
	}
	// ReconcileSerenaClientsToRouter re-proves Serena internally before its own
	// writes, but this command owns both Serena and LSP client surfaces. Its
	// gate must therefore establish their shared front-readiness invariant once.
	if perr := api.AssertMCPFrontRoutesLive(ctx, port); perr != nil {
		return perr
	}
	return nil
}

type mcpFrontRouteStage struct {
	epoch       api.MCPFrontRouteDaemonTarget
	before      *api.SupervisorDaemon
	after       *api.SupervisorDaemon
	reconcile   bool
	beforeWrite func() error
}

var mcpFrontSupervisorReconcileFn = api.DialSupervisorIPCReconcile
var mcpFrontRouteRuntimeImageFn = resolveLiveMCPFrontRuntimeImage

func resolveLiveMCPFrontRuntimeImage(stateDir string) (string, error) {
	lockPath := filepath.Join(stateDir, "supervisor.lock")
	readOwner := func() (api.SupervisorLockOwner, error) {
		running, _, err := api.SupervisorRunningUnderStateDir(stateDir)
		if err != nil {
			return api.SupervisorLockOwner{}, err
		}
		if !running {
			return api.SupervisorLockOwner{}, api.ErrSupervisorIPCUnavailable
		}
		return api.ReadSupervisorLockOwner(lockPath)
	}
	before, err := readOwner()
	if err != nil {
		return "", err
	}
	var image string
	if runtime.GOOS == "linux" {
		image, err = api.SelfMcphubExecutable()
		if err == nil {
			err = process.VerifyPIDIdentity(process.PIDIdentityProof{
				PID: before.PID, ExecutablePath: image, StartedAt: before.StartedAt,
			})
		}
	} else {
		image, err = api.RuntimeMcphubExecutable()
	}
	if err != nil {
		return "", err
	}
	after, err := readOwner()
	if err != nil {
		return "", err
	}
	if before != after {
		return "", errors.New("supervisor owner generation changed during route image admission")
	}
	return image, nil
}

func observeMCPFrontRouteStage(ctx context.Context, stateDir string, routing api.MCPFrontRoutingTargetSnapshot, port int, admissionRetry bool) (mcpFrontRouteStage, error) {
	if port <= 0 || port > 65535 {
		return mcpFrontRouteStage{}, fmt.Errorf("route staging port %d is invalid", port)
	}
	intent, err := api.ReadSupervisorIntentIfPresentObserved(ctx, filepath.Join(stateDir, "supervisor-intent.json"))
	if err != nil {
		return mcpFrontRouteStage{}, err
	}
	before, err := api.UniqueBuiltinRouteDaemon(intent)
	if err != nil {
		return mcpFrontRouteStage{}, err
	}
	if before != nil && (before.Command == "" || before.Port <= 0 || before.Port > 65535 ||
		!api.IsBuiltinRouteDaemon(*before)) {
		return mcpFrontRouteStage{}, errors.New("descriptor-mismatch: existing route descriptor is not a complete built-in row")
	}
	epoch := api.MCPFrontRouteDaemonTarget(routing)
	if routing.State == api.MCPFrontRoutingTargetGUI {
		epoch.Port = port
	}
	crossPort := routing.Port != 0 && routing.Port != port
	atRequestedPort := before != nil && before.Port == port
	if atRequestedPort {
		stage := mcpFrontRouteStage{epoch: epoch, before: before, after: before}
		if !admissionRetry && !crossPort {
			stage.reconcile = assertMCPFrontRouteListenerAbsent(ctx, port) == nil
		}
		return stage, nil
	}
	if admissionRetry && !crossPort {
		return mcpFrontRouteStage{}, errors.New("descriptor-mismatch: pending generation requires its exact destination descriptor")
	}
	if crossPort && (before == nil || before.Port != routing.Port) {
		return mcpFrontRouteStage{}, errors.New("descriptor-mismatch: built-in route descriptor is outside the observed and requested endpoints")
	}
	if !crossPort && routing.Port != 0 && before != nil {
		return mcpFrontRouteStage{}, errors.New("descriptor-mismatch: built-in route descriptor is outside the admitted epoch")
	}
	// A live, unowned listener cannot gain authority from our descriptor write.
	if err := assertMCPFrontRouteListenerAbsent(ctx, port); err != nil {
		if ctx.Err() != nil {
			return mcpFrontRouteStage{}, ctx.Err()
		}
		if err := api.AssertMCPFrontPortSupervisorOwned(port); err != nil {
			return mcpFrontRouteStage{}, err
		}
	}
	// Startup and recovery use the authenticated runtime image.
	var command string
	if crossPort {
		command, err = mcpFrontRouteRuntimeImageFn(stateDir)
	} else {
		command = canonicalMcphubPath()
	}
	if err != nil {
		return mcpFrontRouteStage{}, fmt.Errorf("resolve supervisor runtime image for route staging: %w", err)
	}
	if command == "" {
		return mcpFrontRouteStage{}, errors.New("resolve mcphub binary path for route staging")
	}
	if crossPort && before.Command != command {
		return mcpFrontRouteStage{}, errors.New("descriptor-mismatch: source route descriptor cannot be restored by activation recovery")
	}
	after := api.BuildBuiltinRouteDaemon(command, port)
	return mcpFrontRouteStage{epoch: epoch, before: before, after: &after, reconcile: true}, nil
}

func stageMCPFrontRouteDaemonWithOps(ctx context.Context, stateDir string, a *api.API, stage mcpFrontRouteStage, reconcile func(context.Context, bool) (api.ReconcileResponse, error)) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("%w: %w", errMCPFrontRouteProjectionRefused, err)
	}
	if stage.after == nil || stage.reconcile && reconcile == nil {
		return fmt.Errorf("%w: route staging dependencies are unavailable", errMCPFrontRouteProjectionRefused)
	}
	intentPath := filepath.Join(stateDir, "supervisor-intent.json")
	port := stage.after.Port
	if err := projectMCPFrontRouteDescriptor(ctx, intentPath, a, stage.epoch, stage.before, stage.after, false, stage.beforeWrite); err != nil {
		return fmt.Errorf("persist built-in route descriptor at port %d: %w", port, err)
	}
	if stage.reconcile {
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, err := reconcile(ctx, true); err != nil {
			return fmt.Errorf("apply built-in route descriptor at port %d: %w", port, err)
		}
	}
	return nil
}

func newMCPFrontRouteActivationOps(a *api.API, stateDir string) mcpFrontRouteActivationOps {
	return mcpFrontRouteActivationOps{
		stage: func(ctx context.Context, stage mcpFrontRouteStage) error {
			return stageMCPFrontRouteDaemonWithOps(ctx, stateDir, a, stage, mcpFrontSupervisorReconcileFn)
		},
		waitListener: waitForMCPFrontRouteListener,
		preflight: func(ctx context.Context, port int) error {
			return preflightMCPFrontReconcile(ctx, a, port)
		},
	}
}

type mcpFrontRouteActivationOps struct {
	stage        func(context.Context, mcpFrontRouteStage) error
	waitListener func(context.Context, int) error
	preflight    func(context.Context, int) error
}

var errMCPFrontRouteActivationUncertain = errors.New("route activation outcome requires recovery")

func activateMCPFrontRoute(ctx context.Context, stage mcpFrontRouteStage, ops mcpFrontRouteActivationOps) error {
	if stage.after == nil || ops.stage == nil || ops.waitListener == nil || ops.preflight == nil {
		return fmt.Errorf("%w: route activation dependencies are unavailable", errMCPFrontRouteProjectionRefused)
	}
	if err := ops.stage(ctx, stage); err != nil {
		if errors.Is(err, errMCPFrontRouteProjectionRefused) {
			return err
		}
		return fmt.Errorf("%w: %w", errMCPFrontRouteActivationUncertain, err)
	}
	port := stage.after.Port
	if err := ops.waitListener(ctx, port); err != nil {
		return err
	}
	return ops.preflight(ctx, port)
}

const mcpFrontRouteListenerPollInterval = 50 * time.Millisecond

func waitForMCPFrontRouteListener(ctx context.Context, port int) error {
	if port <= 0 || port > 65535 {
		return fmt.Errorf("wait for built-in route listener: port %d is invalid", port)
	}
	address := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	var lastErr error
	for {
		conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", address)
		if err == nil {
			if closeErr := conn.Close(); closeErr != nil {
				return fmt.Errorf("close built-in route readiness connection on port %d: %w", port, closeErr)
			}
			return nil
		}
		lastErr = err

		timer := time.NewTimer(mcpFrontRouteListenerPollInterval)
		select {
		case <-ctx.Done():
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			return fmt.Errorf("wait for built-in route listener on port %d: %w", port, errors.Join(ctx.Err(), lastErr))
		case <-timer.C:
		}
	}
}

func verifyMCPFrontIntendedStates(report *mcpFrontReconcileReport) error {
	if report == nil || report.ActivePlan == nil {
		return errors.New("active recovery plan is missing")
	}
	for _, op := range report.ActivePlan.Operations {
		row, ok := report.Rows[op.RowKey]
		if !ok {
			return fmt.Errorf("active plan references missing row %q", op.RowKey)
		}
		var live mcpFrontEntryState
		switch row.Surface {
		case mcpFrontSurfaceSerena:
			fingerprint, err := api.SerenaClientEntryFingerprint(row.Client, nil)
			if err != nil {
				return fmt.Errorf("read intended serena row %q: %w", op.RowKey, err)
			}
			live = mcpFrontSerenaState(fingerprint)
		case mcpFrontSurfaceLSP:
			snapshot, err := api.ReadLSPRouterEntrySnapshot(row.Client, row.Language, row.EntryName, nil)
			if err != nil {
				return fmt.Errorf("read intended lsp row %q: %w", op.RowKey, err)
			}
			live = mcpFrontLSPState(snapshot)
		default:
			return fmt.Errorf("row %q has unknown surface %q", op.RowKey, row.Surface)
		}
		if !mcpFrontStateEqual(live, op.IntendedState) {
			return fmt.Errorf("row %q does not match its journaled intended state", op.RowKey)
		}
	}
	return nil
}

func mcpFrontRoutingEpochEqual(a, b api.MCPFrontRoutingTargetSnapshot) bool {
	return a.State == b.State && a.Generation == b.Generation && a.Port == b.Port
}

type mcpFrontGenerationDecision struct {
	Generation  int
	Port        int
	FromEpoch   api.MCPFrontRoutingTargetSnapshot
	ToEpoch     api.MCPFrontRoutingTargetSnapshot
	Admission   bool
	Settled     bool
	Descriptors *mcpFrontRouteDescriptorBinding
}

type mcpFrontGenerationAdmissionOps struct {
	guardRoute          func(context.Context, api.MCPFrontRoutingTargetSnapshot, mcpFrontGenerationAdmission) (*api.SupervisorDaemon, error)
	readReport          func(string) (*mcpFrontReconcileReport, error)
	routingState        func() (api.MCPFrontRoutingTargetSnapshot, error)
	transition          func(context.Context, api.MCPFrontRoutingTargetSnapshot, api.MCPFrontRoutingTargetSnapshot) error
	transitionWithRoute func(context.Context, api.MCPFrontRoutingTargetSnapshot, api.MCPFrontRoutingTargetSnapshot, api.SupervisorDaemon) error
	persist             func(string, *mcpFrontReconcileReport) error
}

func newMCPFrontGenerationAdmissionOps(a *api.API) mcpFrontGenerationAdmissionOps {
	return mcpFrontGenerationAdmissionOps{
		readReport:          readMCPFrontReconcileReport,
		routingState:        a.MCPFrontRoutingTargetSnapshot,
		transition:          a.TransitionMCPFrontRoutingEpochContext,
		transitionWithRoute: a.TransitionMCPFrontRoutingEpochWithRouteDescriptor,
		persist: func(path string, report *mcpFrontReconcileReport) error {
			return writeMCPFrontReconcileReport(path, report)
		},
	}
}

func mcpFrontPriorForwardTerminal(prior *mcpFrontReconcileReport, routing api.MCPFrontRoutingTargetSnapshot) error {
	if prior == nil || prior.ActivePlan == nil {
		return errors.New("forward-generation-not-terminal: prior generation has no active plan")
	}
	if prior.Generation != prior.ActivePlan.Generation || routing.Generation != prior.Generation || routing.Port != prior.ActivePlan.Port {
		return fmt.Errorf("%w: routing-epoch-mismatch journal=%d/%d routing=%s/%d/%d",
			api.ErrMCPFrontTargetConflict, prior.Generation, prior.ActivePlan.Port, routing.State, routing.Generation, routing.Port)
	}
	if prior.Settled {
		if routing.State != api.MCPFrontRoutingTargetFront {
			return fmt.Errorf("%w: routing-epoch-mismatch settled journal requires front", api.ErrMCPFrontTargetConflict)
		}
	} else if routing.State != api.MCPFrontRoutingTargetFrontPreparing {
		return fmt.Errorf("%w: routing-epoch-mismatch unsettled journal requires front-preparing", api.ErrMCPFrontTargetConflict)
	}
	for _, key := range prior.ActivePlan.Rows {
		row := prior.Rows[key]
		if row.Disposition != nil {
			return fmt.Errorf("forward-recovery-disposition-active: row %q carries rollback disposition", key)
		}
		if row.Attempt == nil || row.Attempt.Generation != prior.Generation {
			return fmt.Errorf("forward-generation-not-terminal: row %q is unattempted in generation %d", key, prior.Generation)
		}
		switch row.Attempt.State {
		case mcpFrontAttemptApplied:
			if row.Applied == nil || row.Applied.Generation != prior.Generation || row.Applied.Port != prior.ActivePlan.Port {
				return fmt.Errorf("forward-generation-not-terminal: row %q has no exact applied receipt", key)
			}
		case mcpFrontAttemptConfirmedNoWrite:
		default:
			return fmt.Errorf("forward-generation-not-terminal: row %q attempt is %q", key, row.Attempt.State)
		}
	}
	return nil
}

func classifyMCPFrontGeneration(prior *mcpFrontReconcileReport, routing api.MCPFrontRoutingTargetSnapshot, requestedPort int) (mcpFrontGenerationDecision, error) {
	if requestedPort <= 0 {
		return mcpFrontGenerationDecision{}, fmt.Errorf("requested mcp-front port %d is invalid", requestedPort)
	}
	if prior == nil {
		gui := api.MCPFrontRoutingTargetSnapshot{State: api.MCPFrontRoutingTargetGUI}
		if !mcpFrontRoutingEpochEqual(routing, gui) {
			return mcpFrontGenerationDecision{}, fmt.Errorf("%w: routing-epoch-mismatch without journal: %s/%d/%d", api.ErrMCPFrontTargetConflict, routing.State, routing.Generation, routing.Port)
		}
		to := api.MCPFrontRoutingTargetSnapshot{State: api.MCPFrontRoutingTargetFrontPreparing, Generation: 1, Port: requestedPort}
		return mcpFrontGenerationDecision{Generation: 1, Port: requestedPort, FromEpoch: gui, ToEpoch: to, Admission: true}, nil
	}
	if prior.ActivePlan == nil || prior.Generation != prior.ActivePlan.Generation || routing.Generation != prior.Generation || routing.Port != prior.ActivePlan.Port {
		return mcpFrontGenerationDecision{}, fmt.Errorf("%w: routing-epoch-mismatch journal=%d/%d routing=%s/%d/%d", api.ErrMCPFrontTargetConflict, prior.Generation, func() int {
			if prior.ActivePlan == nil {
				return 0
			}
			return prior.ActivePlan.Port
		}(), routing.State, routing.Generation, routing.Port)
	}
	if requestedPort == prior.ActivePlan.Port {
		switch routing.State {
		case api.MCPFrontRoutingTargetFrontPreparing:
			return mcpFrontGenerationDecision{Generation: prior.Generation, Port: requestedPort, FromEpoch: routing, ToEpoch: routing}, nil
		case api.MCPFrontRoutingTargetFront:
			return mcpFrontGenerationDecision{Generation: prior.Generation, Port: requestedPort, FromEpoch: routing, ToEpoch: routing, Settled: true}, nil
		default:
			return mcpFrontGenerationDecision{}, fmt.Errorf("%w: routing-epoch-mismatch for retry: %s", api.ErrMCPFrontTargetConflict, routing.State)
		}
	}
	if err := mcpFrontPriorForwardTerminal(prior, routing); err != nil {
		return mcpFrontGenerationDecision{}, err
	}
	maxInt := int(^uint(0) >> 1)
	if prior.Generation == maxInt {
		return mcpFrontGenerationDecision{}, errors.New("journal-generation-overflow")
	}
	to := api.MCPFrontRoutingTargetSnapshot{State: api.MCPFrontRoutingTargetFrontPreparing, Generation: prior.Generation + 1, Port: requestedPort}
	return mcpFrontGenerationDecision{Generation: to.Generation, Port: requestedPort, FromEpoch: routing, ToEpoch: to, Admission: true}, nil
}

func guardMCPFrontGenerationRoute(ctx context.Context, stateDir string, routing api.MCPFrontRoutingTargetSnapshot, admission mcpFrontGenerationAdmission, verified *api.SupervisorDaemon, activationOps mcpFrontRouteActivationOps, activate func(context.Context, mcpFrontRouteStage, mcpFrontRouteActivationOps) error) (*api.SupervisorDaemon, error) {
	stage, err := observeMCPFrontRouteStage(ctx, stateDir, routing, admission.ToEpoch.Port, true)
	if err != nil {
		return nil, err
	}
	binding := admission.Descriptors
	if stage.reconcile {
		if binding == nil || binding.Mode != mcpFrontRouteProjected || routing != admission.FromEpoch {
			return nil, errors.New("descriptor-mismatch: pending admission cannot republish its destination from this source")
		}
		actual, err := newMCPFrontRouteDescriptorBinding(stage.before, stage.after, true)
		if err != nil {
			return nil, err
		}
		if *actual != *binding {
			return nil, errors.New("descriptor-mismatch: recovery endpoints differ from prepared route descriptors")
		}
	} else if binding != nil {
		destination, err := bindMCPFrontRouteDescriptor("destination", stage.after)
		if err != nil {
			return nil, err
		}
		if destination != binding.Destination {
			return nil, errors.New("descriptor-mismatch: route destination differs from prepared evidence")
		}
	}
	if verified != nil && !stage.reconcile && reflect.DeepEqual(stage.after, verified) {
		// This exact row already passed readiness. Recheck currentness after
		// publishing admission without repeating the same readiness probe.
		return stage.after, activationOps.stage(ctx, stage)
	}
	return stage.after, activate(ctx, stage, activationOps)
}

func reconcileMCPFrontGenerationAdmission(ctx context.Context, reportPath string, report *mcpFrontReconcileReport, ops mcpFrontGenerationAdmissionOps) error {
	admission := report.GenerationAdmission
	if admission == nil {
		return nil
	}
	routing, err := ops.routingState()
	if err != nil {
		return fmt.Errorf("MCP_FRONT_GENERATION_ADMISSION_INCOMPLETE: read routing epoch: %w", err)
	}
	from := mcpFrontRoutingEpochEqual(routing, admission.FromEpoch)
	if !from && !mcpFrontRoutingEpochEqual(routing, admission.ToEpoch) {
		return fmt.Errorf("MCP_FRONT_GENERATION_ADMISSION_INCOMPLETE: routing %s/%d/%d matches neither from %s/%d/%d nor to %s/%d/%d",
			routing.State, routing.Generation, routing.Port,
			admission.FromEpoch.State, admission.FromEpoch.Generation, admission.FromEpoch.Port,
			admission.ToEpoch.State, admission.ToEpoch.Generation, admission.ToEpoch.Port)
	}
	if ops.guardRoute == nil && report.Version >= mcpFrontReconcileVersion6 {
		return errors.New("generation-admission route guard is unavailable")
	}
	var destination *api.SupervisorDaemon
	if ops.guardRoute != nil {
		destination, err = ops.guardRoute(ctx, routing, *admission)
		if err != nil {
			return fmt.Errorf("recover generation admission route activation: %w", err)
		}
	}
	if from {
		if ops.guardRoute != nil {
			if destination == nil || ops.transitionWithRoute == nil {
				return errors.New("verified route destination is unavailable for generation transition")
			}
			err = ops.transitionWithRoute(ctx, admission.FromEpoch, admission.ToEpoch, *destination)
		} else {
			err = ops.transition(ctx, admission.FromEpoch, admission.ToEpoch)
		}
		if err != nil {
			return fmt.Errorf("generation-admission-transition-failed: %w", err)
		}
		if ops.guardRoute != nil {
			if _, err := ops.guardRoute(ctx, admission.ToEpoch, *admission); err != nil {
				return fmt.Errorf("verify route after generation admission transition: %w", err)
			}
		}
	}
	report.GenerationAdmission = nil
	if err := ops.persist(reportPath, report); err != nil {
		report.GenerationAdmission = admission
		return fmt.Errorf("generation-admission-finalize-failed: %w", err)
	}
	return nil
}

func admitMCPFrontGeneration(ctx context.Context, journal *mcpFrontReconcileJournal, decision mcpFrontGenerationDecision, ops mcpFrontGenerationAdmissionOps) error {
	if !decision.Admission {
		return nil
	}
	journal.record.GenerationAdmission = &mcpFrontGenerationAdmission{
		Phase: mcpFrontGenerationAdmissionPrepared, FromEpoch: decision.FromEpoch, ToEpoch: decision.ToEpoch, Descriptors: decision.Descriptors,
	}
	if err := ops.persist(journal.reportPath, &journal.record); err != nil {
		return fmt.Errorf("generation-admission-not-durable: %w", err)
	}
	if ops.readReport != nil {
		durable, err := ops.readReport(journal.reportPath)
		if err != nil {
			return fmt.Errorf("read back prepared generation admission: %w", err)
		}
		if !reflect.DeepEqual(durable, &journal.record) {
			return errors.New("prepared generation admission did not persist exactly")
		}
	}
	return reconcileMCPFrontGenerationAdmission(ctx, journal.reportPath, &journal.record, ops)
}

type mcpFrontRoutingMigrationOps struct {
	verify     func(*mcpFrontReconcileReport) error
	preflight  func(context.Context, int) error
	transition func(context.Context, api.MCPFrontRoutingTargetSnapshot, api.MCPFrontRoutingTargetSnapshot) error
}

func bindMCPFrontRoutingPortForMigration(ctx context.Context, a *api.API, prior *mcpFrontReconcileReport, routing api.MCPFrontRoutingTargetSnapshot) (api.MCPFrontRoutingTargetSnapshot, error) {
	return bindMCPFrontRoutingPortForMigrationWithOps(ctx, prior, routing, mcpFrontRoutingMigrationOps{
		verify:     verifyMCPFrontIntendedStates,
		preflight:  func(ctx context.Context, port int) error { return preflightMCPFrontReconcile(ctx, a, port) },
		transition: a.TransitionMCPFrontRoutingEpochContext,
	})
}

func bindMCPFrontRoutingPortForMigrationWithOps(ctx context.Context, prior *mcpFrontReconcileReport, routing api.MCPFrontRoutingTargetSnapshot, ops mcpFrontRoutingMigrationOps) (api.MCPFrontRoutingTargetSnapshot, error) {
	if routing.State == api.MCPFrontRoutingTargetGUI || routing.Port > 0 {
		return routing, nil
	}
	if prior == nil || prior.ActivePlan == nil || prior.Generation != routing.Generation || prior.ActivePlan.Generation != prior.Generation || prior.ActivePlan.Port <= 0 {
		return routing, errors.New("generation-migration-unproven: journal cannot bind the missing admitted port")
	}
	if routing.State == api.MCPFrontRoutingTargetFront {
		if ops.verify == nil || ops.preflight == nil {
			return routing, errors.New("generation-migration-unproven: stable front proof dependencies are unavailable")
		}
		if err := ops.verify(prior); err != nil {
			return routing, fmt.Errorf("generation-migration-unproven: intended state: %w", err)
		}
		if err := ops.preflight(ctx, prior.ActivePlan.Port); err != nil {
			return routing, fmt.Errorf("generation-migration-unproven: stable front readiness: %w", err)
		}
	} else if routing.State != api.MCPFrontRoutingTargetFrontPreparing && routing.State != api.MCPFrontRoutingTargetGUIRestoring {
		return routing, fmt.Errorf("generation-migration-unproven: unsupported state %q", routing.State)
	}
	bound := routing
	bound.Port = prior.ActivePlan.Port
	if ops.transition == nil {
		return routing, errors.New("generation-migration-unproven: routing transition dependency is unavailable")
	}
	if err := ops.transition(ctx, routing, bound); err != nil {
		return routing, fmt.Errorf("generation-migration-unproven: bind admitted port: %w", err)
	}
	return bound, nil
}

func runForwardReconcileMCPFront(cmd *cobra.Command, a *api.API, reportPath string) error {
	stateDir, err := api.DaemonStateDir()
	if err != nil {
		return fmt.Errorf("reconcile-mcp-front: resolve supervisor state directory: %w", err)
	}
	return runForwardReconcileMCPFrontWithOps(
		cmd,
		a,
		stateDir,
		reportPath,
		newMCPFrontRouteActivationOps(a, stateDir),
		newMCPFrontGenerationAdmissionOps(a),
		activateMCPFrontRoute,
	)
}

func runForwardReconcileMCPFrontWithOps(
	cmd *cobra.Command,
	a *api.API,
	stateDir, reportPath string,
	activationOps mcpFrontRouteActivationOps,
	admissionOps mcpFrontGenerationAdmissionOps,
	activateRoute func(context.Context, mcpFrontRouteStage, mcpFrontRouteActivationOps) error,
) error {
	port, err := a.ResolveMCPFrontPort()
	if err != nil {
		return fmt.Errorf("reconcile-mcp-front: resolve mcp_front.port: %w", err)
	}

	ctx, cancel := context.WithTimeout(cmd.Context(), mcpFrontReconcileTimeout)
	defer cancel()
	keepN := effectiveBackupKeepN()
	// Read any prior, not-yet-rolled-back generation BEFORE anything is
	// written. A prior artifact that exists but cannot be read/parsed is a
	// HARD refusal, not a "start fresh": overwriting it would destroy the
	// only record of the pre-reconcile state, which is precisely the failure
	// mode this merge exists to prevent.
	prior, priorErr := readMCPFrontReconcileReport(reportPath)
	if priorErr != nil {
		return fmt.Errorf("reconcile-mcp-front: a prior reconcile report exists at %s but could not be read: %w; refusing to run (overwriting it would destroy the pre-reconcile state `--rollback` restores from) — roll back or move that file aside first", reportPath, priorErr)
	}
	if prior != nil {
		if prior.RouteActivation != nil {
			return errors.New("reconcile-mcp-front: route-activation-recovery-active: the prior report retains a pre-activation handoff; wait for the supervisor recovery task or run --rollback")
		}
		if hasMCPFrontRecoveryDisposition(prior) {
			return fmt.Errorf("reconcile-mcp-front: forward-recovery-disposition-active: a prior reconcile report has rollback disposition state; refusing before plan capture or generation replacement. Run `mcphub install --reconcile-mcp-front --rollback` first")
		}
		uncertain, settleErr := settleMCPFrontReconcileAttempts(reportPath, prior)
		if settleErr != nil {
			return fmt.Errorf("reconcile-mcp-front: %w", settleErr)
		}
		// FORWARD POLICY. A row that may already have written a client entry
		// cannot be carried into a new generation: the generation increment
		// below would stamp it against a plan it does not belong to, and the
		// validator refuses that artifact from then on — closing both the
		// forward path and `--rollback`. Refuse here instead, while nothing has
		// been written and the record is still consumable.
		if len(uncertain) > 0 {
			return fmt.Errorf("reconcile-mcp-front: forward-previous-attempt-uncertain: %d row(s) from a previous run may have written a client entry with no same-call receipt to prove it, so a new generation cannot supersede them: %s. Run `mcphub install --reconcile-mcp-front --rollback` first — it settles each of those rows individually and restores every client it still owns — then re-run this command",
				len(uncertain), describeMCPFrontRowKeys(uncertain))
		}
	}
	var verifiedRoute *api.SupervisorDaemon
	admissionOps.guardRoute = func(ctx context.Context, routing api.MCPFrontRoutingTargetSnapshot, admission mcpFrontGenerationAdmission) (*api.SupervisorDaemon, error) {
		return guardMCPFrontGenerationRoute(ctx, stateDir, routing, admission, verifiedRoute, activationOps, activateRoute)
	}
	targetState, stateErr := a.MCPFrontRoutingTargetSnapshotForMigration()
	if stateErr != nil {
		return fmt.Errorf("reconcile-mcp-front: read routing target: %w", stateErr)
	}
	if prior != nil && prior.GenerationAdmission != nil {
		if err := reconcileMCPFrontGenerationAdmission(ctx, reportPath, prior, admissionOps); err != nil {
			return fmt.Errorf("reconcile-mcp-front: %w", err)
		}
		targetState, stateErr = a.MCPFrontRoutingTargetSnapshot()
		if stateErr != nil {
			return fmt.Errorf("reconcile-mcp-front: re-read routing target after admission recovery: %w", stateErr)
		}
	}
	targetState, stateErr = bindMCPFrontRoutingPortForMigration(ctx, a, prior, targetState)
	if stateErr != nil {
		return fmt.Errorf("reconcile-mcp-front: %w", stateErr)
	}
	// Refuse a port already owned by a known foreign process before publishing
	// a recovery generation. Listener liveness and supervisor ownership are
	// proved only after the requested descriptor has been staged below.
	if oerr := assertMCPFrontPortNotForeignOwned(a, port); oerr != nil {
		return fmt.Errorf("reconcile-mcp-front: refusing to write any client config: %w", oerr)
	}
	if targetState.State == api.MCPFrontRoutingTargetGUIRestoring {
		return fmt.Errorf("reconcile-mcp-front: %w", &api.MCPFrontTransitionActiveError{State: targetState.State, Generation: targetState.Generation})
	}
	if prior != nil && prior.ActivePlan != nil && prior.Settled && port != prior.ActivePlan.Port {
		if err := verifyMCPFrontIntendedStates(prior); err != nil {
			return fmt.Errorf("reconcile-mcp-front: forward-generation-not-terminal: settled predecessor intended-state verification failed: %w", err)
		}
	}
	decision, decisionErr := classifyMCPFrontGeneration(prior, targetState, port)
	if decisionErr != nil {
		return fmt.Errorf("reconcile-mcp-front: %w", decisionErr)
	}
	if decision.Settled {
		if verr := verifyMCPFrontIntendedStates(prior); verr != nil {
			return fmt.Errorf("reconcile-mcp-front: settled target does not match durable intended state: %w", verr)
		}
		if gerr := preflightMCPFrontReconcile(ctx, a, decision.Port); gerr != nil {
			return fmt.Errorf("reconcile-mcp-front: settled target readiness failed: %w", gerr)
		}
		if !prior.Settled {
			prior.Settled = true
			if err := writeMCPFrontReconcileReport(reportPath, prior); err != nil {
				return fmt.Errorf("reconcile-mcp-front: repair settled journal marker: %w", err)
			}
		}
		fmt.Fprintf(cmd.OutOrStdout(), "mcp-front reconcile: generation=%d already settled on port=%d; rollback remains required before downgrade\n", prior.Generation, decision.Port)
		return nil
	}
	frontTarget := api.ClientRoutingTarget{Mode: api.MCPFrontRoutingTargetFront, Port: decision.Port, Generation: decision.Generation}

	// Freeze the complete eligible LSP population and every exact pre-state
	// once. Apply uses only this plan and never re-enumerates clients.
	lspPlan, planErr := a.PlanLSPRouterClientEntriesForMCPFrontTransaction(api.LSPClientRouterOpts{
		RoutingTarget: &frontTarget,
		BackupKeepN:   keepN,
	})
	if planErr != nil {
		return fmt.Errorf("reconcile-mcp-front: capture-incomplete: %w (nothing was written)", planErr)
	}
	if len(lspPlan.CaptureFailures) > 0 {
		return fmt.Errorf("reconcile-mcp-front: capture-incomplete: %d lsp row(s) could not be captured (nothing was written)", len(lspPlan.CaptureFailures))
	}
	recordVersion := mcpFrontReconcileVersion4
	if prior != nil && decision.Admission {
		recordVersion = mcpFrontReconcileVersion6
	} else if prior != nil && !decision.Admission {
		recordVersion = prior.Version
	}
	journal, journalErr := newMCPFrontV3Journal(reportPath, prior, recordVersion, decision.Generation, decision.Port, lspPlan)
	if journalErr != nil {
		return fmt.Errorf("reconcile-mcp-front: build recovery plan: %w", journalErr)
	}
	if _, sizeErr := marshalMCPFrontReconcileReport(&journal.record); sizeErr != nil {
		return fmt.Errorf("reconcile-mcp-front: recovery plan is not readable: %w (nothing was written)", sizeErr)
	}
	stage, err := observeMCPFrontRouteStage(ctx, stateDir, targetState, decision.Port, false)
	if err != nil {
		return fmt.Errorf("reconcile-mcp-front: observe route staging preimage: %w", err)
	}
	if prior != nil && decision.Admission {
		decision.Descriptors, err = newMCPFrontRouteDescriptorBinding(stage.before, stage.after, stage.reconcile)
		if err != nil {
			return fmt.Errorf("reconcile-mcp-front: bind route activation descriptors: %w", err)
		}
	}
	preparesRouteActivation := prior != nil && decision.Admission && stage.reconcile
	if preparesRouteActivation {
		prepared := *prior
		prepared.Version = mcpFrontReconcileVersion6
		prepared.RouteActivation = &mcpFrontRouteActivation{
			Phase: mcpFrontRouteActivationPrepared, FromEpoch: decision.FromEpoch, ToEpoch: decision.ToEpoch, Descriptors: decision.Descriptors,
		}
		if err := validateMCPFrontReconcileReport(&prepared, reportPath); err != nil {
			return fmt.Errorf("reconcile-mcp-front: prepare route activation: %w", err)
		}
		// Read back the recovery record after the source comparison and
		// before changing the descriptor, with both owner locks held.
		stage.beforeWrite = func() error {
			if err := writeMCPFrontReconcileReport(reportPath, &prepared); err != nil {
				return fmt.Errorf("persist route activation before activation: %w", err)
			}
			durable, err := readMCPFrontReconcileReport(reportPath)
			if err != nil {
				return fmt.Errorf("read back prepared route activation: %w", err)
			}
			if !reflect.DeepEqual(durable, &prepared) {
				return errors.New("prepared route activation did not persist exactly")
			}
			return nil
		}
	}
	if err := activateRoute(ctx, stage, activationOps); err != nil {
		activationErr := fmt.Errorf("reconcile-mcp-front: route activation failed before generation admission: %w", err)
		if !preparesRouteActivation || errors.Is(err, errMCPFrontRouteProjectionRefused) || errors.Is(err, errMCPFrontRouteActivationUncertain) {
			return activationErr
		}
		// A readiness failure after successful staging uses the same durable
		// recovery owner used after caller loss.
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		recoveryOps := newMCPFrontRouteActivationRecoveryOps(a, stateDir, nil)
		_, recoverErr := recoverMCPFrontRouteActivationLocked(cleanupCtx, reportPath, recoveryOps)
		return errors.Join(activationErr, recoverErr)
	}
	verifiedRoute = stage.after
	// Admission failures may have replaced the prepared activation or
	// committed the destination epoch. Their durable owner settles that state.
	if decision.Admission {
		if err := admitMCPFrontGeneration(ctx, journal, decision, admissionOps); err != nil {
			return fmt.Errorf("reconcile-mcp-front: %w", err)
		}
	} else if persistErr := journal.persist(); persistErr != nil {
		return fmt.Errorf("reconcile-mcp-front: persist active recovery plan: %w (no client config was written)", persistErr)
	}

	// Serena first. Its own port-liveness proof (Port>0 path,
	// serena_client_reconcile.go's resolveSerenaReconcilePort) still runs
	// inside this call as defense-in-depth, but it is NO LONGER this command's
	// gate — preflightMCPFrontReconcile above established both routes before
	// anything here could write a client config (codex bot PR #588; a gate embedded in one
	// surface's mutation cannot cover the other surface). RemoveLegacy is
	// deliberately false: the pre-dynamic-pool legacy port-9121 daemon is an
	// unrelated lifecycle concern this reconcile does not touch.
	//
	// OnBackupCaptured is the write-ahead hand-off: it fires once per client,
	// after that client's backup exists and before its config is mutated, and
	// a failure there aborts THAT CLIENT'S rewrite rather than leaving it
	// mutated with no durable way back.
	serenaReport, serr := api.ReconcileSerenaClientsToRouterForMCPFrontTransaction(ctx, api.SerenaReconcileOpts{
		RoutingTarget: &frontTarget,
		BackupKeepN:   keepN,
		OnAttemptPrepared: func(result api.SerenaReconcileAttemptResult) error {
			return journal.prepareSerenaAttemptWithContext(ctx, result)
		},
		OnAttemptFinished: journal.finishSerenaAttempt,
	})
	if serr != nil {
		if errors.Is(serr, api.ErrSerenaReconcileRouteNotLive) {
			return fmt.Errorf("reconcile-mcp-front: refusing to write any client config: %w", serr)
		}
		return fmt.Errorf("reconcile-mcp-front: serena client reconcile: %w", serr)
	}

	lspReport, lerr := a.ApplyLSPRouterClientPlan(lspPlan, api.LSPRouterApplyCallbacks{
		OnPrepared:             journal.prepareLSPOperation,
		OnFinished:             journal.finishLSPOperation,
		OnPreconditionConflict: journal.finishLSPOperation,
	})
	if lerr != nil {
		// The serena rewrite already committed (each client individually
		// backed up and journaled) — an LSP-side failure does NOT roll back
		// serena. Report both surfaces so the operator can see exactly what
		// landed before deciding whether to retry or roll back.
		fmt.Fprintf(cmd.OutOrStdout(), "serena: %d applied, %d failed (port %d)\n", len(serenaReport.Applied), len(serenaReport.Failed), port)
		return fmt.Errorf("reconcile-mcp-front: lsp client router reconcile: %w", lerr)
	}
	// The routes are checked again after every client write and its own readback.
	// A front that disappeared or lost its LSP mount during the transaction must
	// not be reported as a successful cutover; the durable journal remains for
	// explicit retry or rollback.
	if len(serenaReport.Failed) > 0 || len(lspReport.Failed) > 0 {
		return fmt.Errorf("reconcile-mcp-front: %d serena + %d lsp per-client failure(s); routing remains front-preparing and this generation will resume on retry",
			len(serenaReport.Failed), len(lspReport.Failed))
	}
	if verr := verifyMCPFrontIntendedStates(&journal.record); verr != nil {
		return fmt.Errorf("reconcile-mcp-front: final intended-state verification failed; routing remains front-preparing: %w", verr)
	}
	if verr := preflightMCPFrontReconcile(ctx, a, decision.Port); verr != nil {
		return fmt.Errorf("reconcile-mcp-front: final mcp-front route readiness verification failed after client writes: %w", verr)
	}
	preparingEpoch := api.MCPFrontRoutingTargetSnapshot{State: api.MCPFrontRoutingTargetFrontPreparing, Generation: journal.record.Generation, Port: journal.record.ActivePlan.Port}
	frontEpoch := api.MCPFrontRoutingTargetSnapshot{State: api.MCPFrontRoutingTargetFront, Generation: journal.record.Generation, Port: journal.record.ActivePlan.Port}
	if transitionErr := a.TransitionMCPFrontRoutingEpochContext(ctx, preparingEpoch, frontEpoch); transitionErr != nil {
		return fmt.Errorf("reconcile-mcp-front: settle front routing target: %w", transitionErr)
	}
	journal.record.Settled = true
	if persistErr := journal.persist(); persistErr != nil {
		return fmt.Errorf("reconcile-mcp-front: routing target settled, but durable journal marker could not be updated: %w; re-run repairs the marker", persistErr)
	}

	_ = api.LogHubMcpEvent("info", "mcp-front-reconciled", map[string]any{
		"action":         "reconcile",
		"port":           port,
		"serena_applied": len(serenaReport.Applied),
		"serena_failed":  len(serenaReport.Failed),
		"lsp_applied":    len(lspReport.Applied),
		"lsp_removed":    len(lspReport.Removed),
		"lsp_failed":     len(lspReport.Failed),
	})

	fmt.Fprintf(cmd.OutOrStdout(),
		"mcp-front reconcile: port=%d serena(applied=%d failed=%d) lsp(applied=%d removed=%d failed=%d)\n",
		port, len(serenaReport.Applied), len(serenaReport.Failed), len(lspReport.Applied), len(lspReport.Removed), len(lspReport.Failed))
	fmt.Fprintln(cmd.OutOrStdout(), "downgrade safety: run `mcphub install --reconcile-mcp-front --rollback` and verify it completes before installing a version that does not understand the front routing target")
	return nil
}

func hasMCPFrontRecoveryDisposition(report *mcpFrontReconcileReport) bool {
	if report == nil {
		return false
	}
	for key, row := range report.Rows {
		if row.Surface == mcpFrontSurfaceSerena {
			switch classifyMCPFrontSerenaConflict(report, key, row) {
			case mcpFrontSerenaConflictFreshAuthorityFreePinless,
				mcpFrontSerenaConflictRetainedPinnedNoReceipt,
				mcpFrontSerenaConflictRetainedPriorApplied:
				return true
			}
		}
		if row.Disposition != nil {
			return true
		}
	}
	return false
}

func persistMCPFrontDisposition(
	reportPath string,
	report *mcpFrontReconcileReport,
	key, state, reason, dependencyEntryName string,
) error {
	row, ok := report.Rows[key]
	if !ok {
		return fmt.Errorf("unknown recovery row %q", key)
	}
	disposition := &mcpFrontRollbackDisposition{
		State: state, Reason: reason, DependencyEntryName: dependencyEntryName,
	}
	// A precondition-conflict attempt is valid only while its exact forward
	// conflict/pending disposition establishes what authority remains. Once this
	// rollback records a new terminal result, that forward attempt is consumed.
	// Clearing it in the same atomic write keeps the fail-closed classifier from
	// rejecting a terminal artifact this owner just produced.
	if row.Surface == mcpFrontSurfaceSerena && row.Attempt != nil &&
		row.Attempt.State == mcpFrontAttemptPreconditionConflict &&
		terminalMCPFrontDisposition(disposition) {
		row.Attempt = nil
	}
	row.Disposition = disposition
	report.Rows[key] = row
	if err := writeMCPFrontReconcileReport(reportPath, report); err != nil {
		return fmt.Errorf("persist rollback disposition for %q: %w", key, err)
	}
	return nil
}

func terminalMCPFrontDisposition(disposition *mcpFrontRollbackDisposition) bool {
	if disposition == nil {
		return false
	}
	switch disposition.State {
	case mcpFrontDispositionBaselineOnly, mcpFrontDispositionRestored, mcpFrontDispositionConflict:
		return true
	default:
		return false
	}
}

func canRetireMCPFrontReconcileReport(report *mcpFrontReconcileReport) bool {
	// Production callers pass only records accepted by
	// validateMCPFrontReconcileReport. An accepted generation with no planned
	// client rows is complete by construction; malformed empty records are
	// rejected by that complete-record gate before this terminal-state check.
	if report == nil {
		return false
	}
	for _, row := range report.Rows {
		if !terminalMCPFrontDisposition(row.Disposition) {
			return false
		}
	}
	return true
}

func describePendingMCPFrontRows(report *mcpFrontReconcileReport) string {
	if report == nil {
		return ""
	}
	var labels []string
	for _, row := range report.Rows {
		if terminalMCPFrontDisposition(row.Disposition) {
			continue
		}
		label := row.Client
		if row.Language != "" {
			label += "/" + row.Language
		} else {
			label += "/" + row.EntryName
		}
		labels = append(labels, label)
	}
	sort.Strings(labels)
	return strings.Join(labels, ", ")
}

// mcpFrontConflictFamily names WHY a row reached the terminal `skipped-conflict`
// disposition. The disposition state alone cannot say, and the difference is
// the whole content of the message the operator reads.
//
// Three unrelated situations land on that one state:
//
//   - a ROLLBACK-time compare-and-swap refusal — the live entry no longer
//     equals what the forward run recorded writing, so somebody edited it and
//     restoring would discard that edit;
//   - a FORWARD-time precondition refusal — the forward run's own precondition
//     check rejected before any write, so the reconcile never touched this
//     entry at all;
//   - a route-preservation refusal (I8) — the inverse was skipped because
//     restoring the pre-reconcile entry would have left that language with no
//     reachable route.
//
// Reporting all three as the first one tells an operator their config "was
// edited after the reconcile ran … restoring would have discarded that edit"
// when, for the second family, no reconcile write ever touched the row. That is
// a false accusation that sends them hunting for an edit they did not make, and
// it fires on every run for a host carrying such rows.
type mcpFrontConflictFamily int

const (
	// mcpFrontConflictDiverged: live state moved away from the recorded write.
	mcpFrontConflictDiverged mcpFrontConflictFamily = iota
	// mcpFrontConflictNeverWritten: the forward run wrote nothing to this row.
	mcpFrontConflictNeverWritten
	// mcpFrontConflictRouteProtected: the inverse was withheld to keep a route.
	mcpFrontConflictRouteProtected
	// mcpFrontConflictUnclassified: a reason this build does not recognise. It
	// gets its own neutral sentence rather than being folded into a family,
	// because folding is exactly how the wrong story got told; the reason
	// string travels with the label so the gap is diagnosable.
	mcpFrontConflictUnclassified
)

var mcpFrontConflictFamilyOrder = []mcpFrontConflictFamily{
	mcpFrontConflictDiverged,
	mcpFrontConflictNeverWritten,
	mcpFrontConflictRouteProtected,
	mcpFrontConflictUnclassified,
}

// mcpFrontConflictFamilyFor maps a durable disposition reason to its family.
// The reasons come from exactly two owners: this file's own forward/rollback
// dispositions, and internal/api/lsp_client_router_snapshot.go's restore
// results.
func mcpFrontConflictFamilyFor(reason string) mcpFrontConflictFamily {
	switch reason {
	case "rollback-cas-conflict", "rollback-live-diverged":
		return mcpFrontConflictDiverged
	case "forward-plan-precondition-conflict", "dependency-precondition-conflict":
		return mcpFrontConflictNeverWritten
	case "legacy-baseline-not-routable":
		return mcpFrontConflictRouteProtected
	default:
		return mcpFrontConflictUnclassified
	}
}

func mcpFrontConflictFamilySentence(family mcpFrontConflictFamily, count int) string {
	plural := count != 1
	were := map[bool]string{true: "were", false: "was"}[plural]
	switch family {
	case mcpFrontConflictDiverged:
		return fmt.Sprintf("%d edited after the reconcile ran, so restoring would have discarded that edit and the current value %s kept — if the pre-reconcile value is the one you want, set it by hand:", count, were)
	case mcpFrontConflictNeverWritten:
		return fmt.Sprintf("%d never written by the reconcile at all — its own precondition check refused before any write — so there was nothing to restore and the value you see is the one that was already there:", count)
	case mcpFrontConflictRouteProtected:
		return fmt.Sprintf("%d kept in place to preserve a live language-server route: restoring the pre-reconcile entry would have left that language with no reachable route:", count)
	default:
		return fmt.Sprintf("%d left untouched by the inverse; the current value %s kept:", count, were)
	}
}

// conflictMCPFrontRowLabels groups every terminal skipped-conflict row by the
// family of its reason. An unclassified reason is carried in the label so it
// reaches the operator instead of being silently absorbed.
func conflictMCPFrontRowLabels(report *mcpFrontReconcileReport) map[mcpFrontConflictFamily][]string {
	if report == nil {
		return nil
	}
	families := map[mcpFrontConflictFamily][]string{}
	for _, row := range report.Rows {
		if row.Disposition == nil || row.Disposition.State != mcpFrontDispositionConflict {
			continue
		}
		label := strings.Join([]string{
			row.Surface, row.Client, row.Language, row.EntryName,
		}, "/")
		family := mcpFrontConflictFamilyFor(row.Disposition.Reason)
		if family == mcpFrontConflictUnclassified && row.Disposition.Reason != "" {
			label += " (" + row.Disposition.Reason + ")"
		}
		families[family] = append(families[family], label)
	}
	for family := range families {
		sort.Strings(families[family])
	}
	return families
}

func countMCPFrontConflictRows(families map[mcpFrontConflictFamily][]string) int {
	total := 0
	for _, labels := range families {
		total += len(labels)
	}
	return total
}

// describeMCPFrontConflictFamilies renders one clause per family PRESENT, in a
// stable order, so a report never carries a sentence about a situation that did
// not occur.
func describeMCPFrontConflictFamilies(families map[mcpFrontConflictFamily][]string) string {
	var clauses []string
	for _, family := range mcpFrontConflictFamilyOrder {
		labels := families[family]
		if len(labels) == 0 {
			continue
		}
		clauses = append(clauses, mcpFrontConflictFamilySentence(family, len(labels))+" "+strings.Join(labels, ", ")+".")
	}
	return strings.Join(clauses, " ")
}

func sortedMCPFrontRowKeys(report *mcpFrontReconcileReport, surface string) []string {
	var keys []string
	for key, row := range report.Rows {
		if surface == "" || row.Surface == surface {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	return keys
}

// mcpFrontRollbackOps is the immutable per-call rollback dependency set. It
// gives command-level tests a truthful zero-mutation oracle without adding a
// package-global hook or changing either API owner.
type mcpFrontRollbackOps struct {
	transitionWithRoute    func(context.Context, api.MCPFrontRoutingTargetSnapshot, api.MCPFrontRoutingTargetSnapshot, api.SupervisorDaemon) error
	guardAdmissionRoute    func(context.Context, api.MCPFrontRoutingTargetSnapshot, mcpFrontGenerationAdmission) (*api.SupervisorDaemon, error)
	readStateFile          func(context.Context, string, []string, string) ([]byte, error)
	restoreSerena          func([]api.SerenaOwnedRestoreRequest) ([]api.SerenaOwnedRestoreResult, error)
	restoreLSP             func([]api.LSPRouterRecoveryRow, api.LSPClientRouterOpts, api.LSPRouterRestoreCallbacks) (*api.LSPClientRouterReport, []api.LSPRouterRestoreRowResult, error)
	routingState           func() (api.MCPFrontRoutingTargetSnapshot, error)
	transition             func(context.Context, api.MCPFrontRoutingTargetSnapshot, api.MCPFrontRoutingTargetSnapshot) error
	persist                func(string, *mcpFrontReconcileReport) error
	bindMigration          func(context.Context, *mcpFrontReconcileReport, api.MCPFrontRoutingTargetSnapshot) (api.MCPFrontRoutingTargetSnapshot, error)
	recoverRouteActivation func(context.Context, string) error
}

func newMCPFrontRollbackOps(a *api.API) mcpFrontRollbackOps {
	return mcpFrontRollbackOps{
		readStateFile: api.ReadClientConfigBackupBeneathRootNoFollow,
		restoreSerena: func(requests []api.SerenaOwnedRestoreRequest) ([]api.SerenaOwnedRestoreResult, error) {
			return api.RestoreSerenaReconcileAppliedOwned(requests, nil)
		},
		restoreLSP: func(rows []api.LSPRouterRecoveryRow, opts api.LSPClientRouterOpts, callbacks api.LSPRouterRestoreCallbacks) (*api.LSPClientRouterReport, []api.LSPRouterRestoreRowResult, error) {
			return a.RestoreLSPRouterRecoveryRows(rows, opts, callbacks)
		},
		routingState:        a.MCPFrontRoutingTargetSnapshotForMigration,
		transition:          a.TransitionMCPFrontRoutingEpochContext,
		transitionWithRoute: a.TransitionMCPFrontRoutingEpochWithRouteDescriptor,
		persist: func(path string, report *mcpFrontReconcileReport) error {
			return writeMCPFrontReconcileReport(path, report)
		},
		bindMigration: func(ctx context.Context, report *mcpFrontReconcileReport, routing api.MCPFrontRoutingTargetSnapshot) (api.MCPFrontRoutingTargetSnapshot, error) {
			return bindMCPFrontRoutingPortForMigration(ctx, a, report, routing)
		},
		guardAdmissionRoute: func(ctx context.Context, routing api.MCPFrontRoutingTargetSnapshot, admission mcpFrontGenerationAdmission) (*api.SupervisorDaemon, error) {
			stateDir, err := api.DaemonStateDir()
			if err != nil {
				return nil, fmt.Errorf("resolve supervisor state directory: %w", err)
			}
			return guardMCPFrontGenerationRoute(ctx, stateDir, routing, admission, nil, newMCPFrontRouteActivationOps(a, stateDir), activateMCPFrontRoute)
		},
		recoverRouteActivation: func(ctx context.Context, reportPath string) error {
			stateDir, err := api.DaemonStateDir()
			if err != nil {
				return fmt.Errorf("resolve supervisor state directory: %w", err)
			}
			recoveryOps := newMCPFrontRouteActivationRecoveryOps(a, stateDir, nil)
			recoveryOps.emit = func(event api.SupervisorEvent) error {
				return api.LogHubMcpEvent(event.Severity, event.Event, event.Body)
			}
			return recoverMCPFrontRouteActivationUnderHeldLock(ctx, reportPath, recoveryOps)
		},
	}
}

func runRollbackMCPFront(cmd *cobra.Command, a *api.API, reportPath string) error {
	return runRollbackMCPFrontWithOps(cmd, reportPath, newMCPFrontRollbackOps(a))
}

// runRollbackMCPFrontWithReader keeps the verified-pin reader as an immutable
// per-call dependency so tests can prove that a loaded pin is never reopened
// by pathname before the owned inverse consumes its verified bytes.
func runRollbackMCPFrontWithReader(
	cmd *cobra.Command,
	a *api.API,
	reportPath string,
	readStateFile func(context.Context, string, []string, string) ([]byte, error),
) error {
	ops := newMCPFrontRollbackOps(a)
	ops.readStateFile = readStateFile
	return runRollbackMCPFrontWithOps(cmd, reportPath, ops)
}

func runRollbackMCPFrontWithOps(cmd *cobra.Command, reportPath string, ops mcpFrontRollbackOps) error {
	raw, rerr := api.ReadStateFileInodeAnchored(reportPath)
	if rerr != nil {
		if os.IsNotExist(rerr) {
			return fmt.Errorf("reconcile-mcp-front --rollback: no prior reconcile report at %s; nothing to roll back (run `mcphub install --reconcile-mcp-front` first)", reportPath)
		}
		return fmt.Errorf("reconcile-mcp-front --rollback: read %s: %w", reportPath, rerr)
	}
	decoded, decodeErr := decodeMCPFrontReconcileReport(raw, reportPath)
	if decodeErr != nil {
		return fmt.Errorf("reconcile-mcp-front --rollback: parse %s: %w", reportPath, decodeErr)
	}
	persisted := *decoded

	// EVERY required section is validated, and every pinned input is proven
	// present and intact, BEFORE the first restoration write. A rollback that
	// starts writing and only then discovers a missing section or a vanished
	// backup leaves the host half-restored across two surfaces, which is a
	// worse state than either endpoint.
	if verr := validateMCPFrontReconcileReport(&persisted, reportPath); verr != nil {
		return fmt.Errorf("reconcile-mcp-front --rollback: %w", verr)
	}
	if persisted.RouteActivation != nil {
		if ops.recoverRouteActivation == nil {
			return errors.New("reconcile-mcp-front --rollback: route activation recovery dependency is unavailable")
		}
		recoveryCtx, recoveryCancel := context.WithTimeout(cmd.Context(), mcpFrontReconcileTimeout)
		err := ops.recoverRouteActivation(recoveryCtx, reportPath)
		recoveryCancel()
		if err != nil {
			return fmt.Errorf("reconcile-mcp-front --rollback: recover pending route activation first: %w", err)
		}
		reread, err := readMCPFrontReconcileReport(reportPath)
		if err != nil || reread == nil || reread.RouteActivation != nil {
			if err == nil {
				err = errors.New("route activation recovery did not durably clear the phase")
			}
			return fmt.Errorf("reconcile-mcp-front --rollback: verify pending route activation recovery: %w", err)
		}
		persisted = *reread
	}
	if persisted.GenerationAdmission != nil {
		if ops.routingState == nil || ops.transition == nil || ops.persist == nil {
			return errors.New("reconcile-mcp-front --rollback: MCP_FRONT_GENERATION_ADMISSION_INCOMPLETE: admission recovery dependencies are unavailable")
		}
		if err := reconcileMCPFrontGenerationAdmission(cmd.Context(), reportPath, &persisted, mcpFrontGenerationAdmissionOps{
			routingState: ops.routingState, transition: ops.transition, persist: ops.persist, guardRoute: ops.guardAdmissionRoute, transitionWithRoute: ops.transitionWithRoute,
		}); err != nil {
			return fmt.Errorf("reconcile-mcp-front --rollback: %w", err)
		}
	}
	// ROLLBACK POLICY (invariant I11). Uncertainty is recorded per row and then
	// CARRIED INTO the per-row loops below, never used to abort. Only a failure
	// to make those markers durable stops the rollback here: if the record
	// cannot be written, no later disposition can be trusted either.
	if _, settleErr := settleMCPFrontReconcileAttempts(reportPath, &persisted); settleErr != nil {
		return fmt.Errorf("reconcile-mcp-front --rollback: %w", settleErr)
	}
	verifiedPins, verr := loadMCPFrontVerifiedSerenaPinsWithReader(cmd.Context(), &persisted, reportPath, ops.readStateFile)
	if verr != nil {
		return fmt.Errorf("reconcile-mcp-front --rollback: %w", verr)
	}
	defer zeroMCPFrontVerifiedSerenaPins(verifiedPins)
	if ops.routingState != nil && ops.transition != nil {
		state, stateErr := ops.routingState()
		if stateErr != nil {
			return fmt.Errorf("reconcile-mcp-front --rollback: read routing target: %w", stateErr)
		}
		if state.Port == 0 && state.State != api.MCPFrontRoutingTargetGUI {
			if ops.bindMigration == nil {
				return errors.New("reconcile-mcp-front --rollback: generation-migration-unproven: admitted-port binding dependency is unavailable")
			}
			state, stateErr = ops.bindMigration(cmd.Context(), &persisted, state)
			if stateErr != nil {
				return fmt.Errorf("reconcile-mcp-front --rollback: %w", stateErr)
			}
		}
		switch state.State {
		case api.MCPFrontRoutingTargetGUI:
			if !canRetireMCPFrontReconcileReport(&persisted) {
				next := api.MCPFrontRoutingTargetSnapshot{State: api.MCPFrontRoutingTargetGUIRestoring, Generation: persisted.Generation, Port: persisted.ActivePlan.Port}
				if err := ops.transition(cmd.Context(), state, next); err != nil {
					return fmt.Errorf("reconcile-mcp-front --rollback: enter gui-restoring: %w", err)
				}
			}
		case api.MCPFrontRoutingTargetFront, api.MCPFrontRoutingTargetFrontPreparing:
			if state.Generation != persisted.Generation || state.Port != persisted.ActivePlan.Port {
				return fmt.Errorf("reconcile-mcp-front --rollback: %w", &api.MCPFrontTargetConflictError{Expected: state.State, Actual: state.State, Generation: persisted.Generation, ActualGeneration: state.Generation})
			}
			next := api.MCPFrontRoutingTargetSnapshot{State: api.MCPFrontRoutingTargetGUIRestoring, Generation: persisted.Generation, Port: persisted.ActivePlan.Port}
			if err := ops.transition(cmd.Context(), state, next); err != nil {
				return fmt.Errorf("reconcile-mcp-front --rollback: enter gui-restoring: %w", err)
			}
		case api.MCPFrontRoutingTargetGUIRestoring:
			if state.Generation != persisted.Generation {
				return fmt.Errorf("reconcile-mcp-front --rollback: %w", &api.MCPFrontTargetConflictError{Expected: api.MCPFrontRoutingTargetGUIRestoring, Actual: state.State, Generation: persisted.Generation, ActualGeneration: state.Generation})
			}
		default:
			return fmt.Errorf("reconcile-mcp-front --rollback: unsupported routing state %q", state.State)
		}
	}
	serenaRestored := 0
	for _, key := range sortedMCPFrontRowKeys(&persisted, mcpFrontSurfaceSerena) {
		row := persisted.Rows[key]
		switch classifyMCPFrontSerenaConflict(&persisted, key, row) {
		case mcpFrontSerenaConflictFreshAuthorityFreePinless:
			continue
		case mcpFrontSerenaConflictRetainedPinnedNoReceipt:
			if err := persistMCPFrontDisposition(reportPath, &persisted, key, mcpFrontDispositionBaselineOnly, "no-effective-applied-receipt", ""); err != nil {
				return fmt.Errorf("reconcile-mcp-front --rollback: %w", err)
			}
			continue
		case mcpFrontSerenaConflictInvalid:
			return fmt.Errorf("reconcile-mcp-front --rollback: serena conflict row %q has an invalid authority shape", key)
		}
		if terminalMCPFrontDisposition(row.Disposition) {
			continue
		}
		receipt, uncertain := effectiveMCPFrontAppliedReceipt(row)
		if uncertain {
			if err := persistMCPFrontDisposition(reportPath, &persisted, key, mcpFrontDispositionPending, "pending-ownership-unknown", ""); err != nil {
				return fmt.Errorf("reconcile-mcp-front --rollback: %w", err)
			}
			continue
		}
		if receipt == nil {
			if err := persistMCPFrontDisposition(reportPath, &persisted, key, mcpFrontDispositionBaselineOnly, "no-effective-applied-receipt", ""); err != nil {
				return fmt.Errorf("reconcile-mcp-front --rollback: %w", err)
			}
			continue
		}
		results, restoreErr := ops.restoreSerena([]api.SerenaOwnedRestoreRequest{{
			Client:                     row.Client,
			BaselineBytes:              verifiedPins[key],
			ExpectedAppliedFingerprint: receipt.PostState.Fingerprint,
			BaselinePresent:            row.Baseline.Present,
		}})
		if restoreErr != nil {
			if err := persistMCPFrontDisposition(reportPath, &persisted, key, mcpFrontDispositionPending, "rollback-write-failed", ""); err != nil {
				return fmt.Errorf("reconcile-mcp-front --rollback: %w", err)
			}
			continue
		}
		if len(results) != 1 {
			if err := persistMCPFrontDisposition(reportPath, &persisted, key, mcpFrontDispositionPending, "rollback-result-missing", ""); err != nil {
				return fmt.Errorf("reconcile-mcp-front --rollback: %w", err)
			}
			continue
		}
		switch results[0].Status {
		case api.SerenaOwnedRestoreRestored:
			live, liveErr := api.SerenaClientEntryFingerprint(row.Client, nil)
			if liveErr != nil || !mcpFrontStateEqual(mcpFrontSerenaState(live), row.Baseline) {
				if err := persistMCPFrontDisposition(reportPath, &persisted, key, mcpFrontDispositionPending, "rollback-verify-failed", ""); err != nil {
					return fmt.Errorf("reconcile-mcp-front --rollback: %w", err)
				}
				continue
			}
			if err := persistMCPFrontDisposition(reportPath, &persisted, key, mcpFrontDispositionRestored, "inverse-verified", ""); err != nil {
				return fmt.Errorf("reconcile-mcp-front --rollback: %w", err)
			}
			serenaRestored++
		case api.SerenaOwnedRestoreConflict:
			if err := persistMCPFrontDisposition(reportPath, &persisted, key, mcpFrontDispositionConflict, "rollback-cas-conflict", ""); err != nil {
				return fmt.Errorf("reconcile-mcp-front --rollback: %w", err)
			}
		default:
			if err := persistMCPFrontDisposition(reportPath, &persisted, key, mcpFrontDispositionPending, "rollback-write-failed", ""); err != nil {
				return fmt.Errorf("reconcile-mcp-front --rollback: %w", err)
			}
		}
	}

	var recoveryRows []api.LSPRouterRecoveryRow
	for _, key := range sortedMCPFrontRowKeys(&persisted, mcpFrontSurfaceLSP) {
		row := persisted.Rows[key]
		receipt, uncertain := effectiveMCPFrontAppliedReceipt(row)
		recovery := api.LSPRouterRecoveryRow{Baseline: *row.Baseline.LSP, Uncertain: uncertain}
		if row.Disposition != nil {
			recovery.Disposition = row.Disposition.State
			recovery.DispositionReason = row.Disposition.Reason
			recovery.DependencyEntryName = row.Disposition.DependencyEntryName
		}
		if receipt != nil && receipt.PostState.LSP != nil {
			applied := *receipt.PostState.LSP
			recovery.Applied = &applied
		}
		recoveryRows = append(recoveryRows, recovery)
	}
	lspReport, _, lerr := ops.restoreLSP(
		recoveryRows,
		api.LSPClientRouterOpts{BackupKeepN: effectiveBackupKeepN()},
		api.LSPRouterRestoreCallbacks{
			BeforeMutation: func(result api.LSPRouterRestoreRowResult) error {
				key := mcpFrontReconcileRowKey(mcpFrontSurfaceLSP, result.Client, result.Language, result.EntryName)
				return persistMCPFrontDisposition(reportPath, &persisted, key, mcpFrontDispositionPending, result.Reason, result.DependencyEntryName)
			},
			OnDisposition: func(result api.LSPRouterRestoreRowResult) error {
				key := mcpFrontReconcileRowKey(mcpFrontSurfaceLSP, result.Client, result.Language, result.EntryName)
				switch result.Status {
				case api.LSPRouterRestoreBaselineOnly:
					return persistMCPFrontDisposition(reportPath, &persisted, key, mcpFrontDispositionBaselineOnly, result.Reason, result.DependencyEntryName)
				case api.LSPRouterRestoreRestored:
					return persistMCPFrontDisposition(reportPath, &persisted, key, mcpFrontDispositionRestored, result.Reason, result.DependencyEntryName)
				case api.LSPRouterRestoreConflict:
					return persistMCPFrontDisposition(reportPath, &persisted, key, mcpFrontDispositionConflict, result.Reason, result.DependencyEntryName)
				default:
					return persistMCPFrontDisposition(reportPath, &persisted, key, mcpFrontDispositionPending, result.Reason, result.DependencyEntryName)
				}
			},
		},
	)
	lspRestored := len(lspReport.Applied) + len(lspReport.Restored)
	if lerr != nil && len(lspReport.Pending) == 0 && len(lspReport.Failed) == 0 {
		return fmt.Errorf("reconcile-mcp-front --rollback: lsp rollback: %w", lerr)
	}

	durable, durableErr := mcpFrontReadReportForRetirementFn(reportPath)
	if durableErr != nil {
		return fmt.Errorf("reconcile-mcp-front --rollback: re-read durable report: %w", durableErr)
	}
	if !canRetireMCPFrontReconcileReport(durable) {
		fmt.Fprintf(cmd.OutOrStdout(), "mcp-front rollback: serena(restored=%d) lsp(restored=%d removed=%d pending=%d failed=%d)\n",
			serenaRestored, lspRestored, len(lspReport.Removed), len(lspReport.Pending), len(lspReport.Failed))
		return fmt.Errorf("reconcile-mcp-front --rollback: recovery remains pending; rows not reachable right now or with unresolved ownership/write evidence: %s; the active report %s was kept",
			describePendingMCPFrontRows(durable), reportPath)
	}
	conflictRows := conflictMCPFrontRowLabels(durable)
	if ops.routingState != nil && ops.transition != nil {
		state, stateErr := ops.routingState()
		if stateErr != nil {
			return fmt.Errorf("reconcile-mcp-front --rollback: re-read routing target before settle: %w", stateErr)
		}
		if state.State == api.MCPFrontRoutingTargetGUIRestoring {
			if err := ops.transition(cmd.Context(), state, api.MCPFrontRoutingTargetSnapshot{State: api.MCPFrontRoutingTargetGUI}); err != nil {
				return fmt.Errorf("reconcile-mcp-front --rollback: settle gui routing target: %w", err)
			}
		} else if state.State != api.MCPFrontRoutingTargetGUI {
			return fmt.Errorf("reconcile-mcp-front --rollback: routing target changed before settle: %w", &api.MCPFrontTargetConflictError{Expected: api.MCPFrontRoutingTargetGUIRestoring, Actual: state.State, Generation: persisted.Generation, ActualGeneration: state.Generation})
		}
	}

	// ATOMIC RETIREMENT. Move the record out of the active namespace before
	// reporting success, and FAIL if that transition cannot complete. The
	// pre-fix code warned on a failed delete and returned success, which left
	// a fully-consumed generation active: the next forward run then merged
	// against that stale baseline and its own rollback restored the
	// pre-PREVIOUS state instead of the new generation's pre-state.
	retiredPath, terr := mcpFrontRetireReportFn(reportPath)
	if terr != nil {
		return fmt.Errorf("reconcile-mcp-front --rollback: every client was restored, but the reconcile report %s could NOT be retired: %w. It is still ACTIVE, so a later `--reconcile-mcp-front` would merge against this already-consumed generation and its rollback would restore the wrong state. Remove or move that file aside before running the forward command again", reportPath, terr)
	}
	// Best-effort cleanup, deliberately AFTER the rename: the active namespace
	// is already clear, so neither of these can leave a stale record behind.
	// Leftovers here are bounded, owner-only, and operator-removable.
	if rmErr := os.Remove(retiredPath); rmErr != nil && !os.IsNotExist(rmErr) {
		fmt.Fprintf(cmd.OutOrStdout(), "reconcile-mcp-front --rollback: note: retired report kept at %s (%v)\n", retiredPath, rmErr)
	}
	if rmErr := os.RemoveAll(mcpFrontReconcilePinDir(reportPath)); rmErr != nil {
		fmt.Fprintf(cmd.OutOrStdout(), "reconcile-mcp-front --rollback: note: pinned backups kept at %s (%v)\n", mcpFrontReconcilePinDir(reportPath), rmErr)
	}

	_ = api.LogHubMcpEvent("info", "mcp-front-reconciled", map[string]any{
		"action":          "rollback",
		"port":            persisted.ActivePlan.Port,
		"serena_restored": serenaRestored,
		"lsp_restored":    lspRestored,
		"lsp_removed":     len(lspReport.Removed),
		"lsp_failed":      len(lspReport.Failed),
	})

	fmt.Fprintf(cmd.OutOrStdout(), "mcp-front rollback: serena(restored=%d) lsp(restored=%d removed=%d failed=%d)\n",
		serenaRestored, lspRestored, len(lspReport.Removed), len(lspReport.Failed))
	if total := countMCPFrontConflictRows(conflictRows); total > 0 {
		// A skipped-conflict row is an inverse that deliberately did not write,
		// and the operator's next move depends entirely on WHY. Reporting the
		// reason family is not a wording preference: the compare-and-swap
		// refusal (I7) and the forward-time precondition refusal lead to
		// opposite conclusions about whether anything of theirs was at risk.
		return fmt.Errorf("reconcile-mcp-front --rollback: rollback completed, but %d entr%s left untouched; the rest of the rollback completed normally. %s",
			total, map[bool]string{true: "y was", false: "ies were"}[total == 1],
			describeMCPFrontConflictFamilies(conflictRows))
	}
	return nil
}

// describeLSPChanges renders a short, operator-readable "client/language" list.
func describeLSPChanges(changes []api.LSPClientRouterChange) string {
	parts := make([]string, 0, len(changes))
	for _, c := range changes {
		parts = append(parts, c.Client+"/"+c.Language)
	}
	return strings.Join(parts, ", ")
}

// validateMCPFrontReconcileReport is the rollback's complete-record gate. It
// runs BEFORE any restoration write and refuses anything it cannot fully
// interpret.
//
// Each check answers a question the pre-fix reader simply did not ask, and the
// answers are independent — which is why they are enumerated rather than
// collapsed into one "looks fine" predicate.
func validateMCPFrontReconcileReport(persisted *mcpFrontReconcileReport, reportPath string) error {
	// Defence in depth: every production caller decodes first, and the decoder
	// already refuses a foreign version. Routing this through the same owner
	// keeps ONE refusal wording for the operator instead of two that disagree
	// about what to do next.
	if persisted.Version != mcpFrontReconcileVersion3 && persisted.Version != mcpFrontReconcileVersion4 && persisted.Version != mcpFrontReconcileVersion5 && persisted.Version != mcpFrontReconcileVersion6 {
		return mcpFrontArtifactRefusal(reportPath, persisted.Version,
			fmt.Sprintf("it declares version %d", persisted.Version))
	}
	if persisted.Version == mcpFrontReconcileVersion3 && persisted.GenerationAdmission != nil {
		return fmt.Errorf("%s version-3 journal carries version-4 generation admission", reportPath)
	}
	if persisted.Version < mcpFrontReconcileVersion5 && persisted.RouteActivation != nil {
		return fmt.Errorf("%s route activation requires version 5", reportPath)
	}
	if !persisted.SnapshotComplete {
		return fmt.Errorf("%s is not marked snapshot-complete: the run that wrote it did not finish capturing every recovery section, so consuming it would restore only part of the host and then delete the record of the rest. Re-run `mcphub install --reconcile-mcp-front` (which merges into this record without overwriting it) so the missing section is captured, or move the file aside and restore by hand", reportPath)
	}
	if persisted.Generation <= 0 {
		return fmt.Errorf("%s has no valid generation", reportPath)
	}
	if persisted.Rows == nil {
		return fmt.Errorf("%s carries no version-3 row map", reportPath)
	}
	if persisted.ActivePlan == nil || persisted.ActivePlan.Generation <= 0 {
		return fmt.Errorf("%s carries no active generation plan", reportPath)
	}
	if persisted.ActivePlan.Generation != persisted.Generation {
		return fmt.Errorf("%s active plan generation %d does not match artifact generation %d",
			reportPath, persisted.ActivePlan.Generation, persisted.Generation)
	}
	if persisted.ActivePlan.Port <= 0 {
		return fmt.Errorf("%s active generation plan has no valid port", reportPath)
	}
	if len(persisted.ActivePlan.Rows) != len(persisted.ActivePlan.Operations) {
		return fmt.Errorf("%s active generation plan has %d row references but %d operations",
			reportPath, len(persisted.ActivePlan.Rows), len(persisted.ActivePlan.Operations))
	}
	if admission := persisted.GenerationAdmission; admission != nil {
		if persisted.Version != mcpFrontReconcileVersion4 && persisted.Version != mcpFrontReconcileVersion5 && persisted.Version != mcpFrontReconcileVersion6 {
			return fmt.Errorf("%s generation admission requires version 4 or 5", reportPath)
		}
		if err := validateMCPFrontRouteDescriptorBinding(persisted.Version, admission.Descriptors, false); err != nil {
			return fmt.Errorf("%s generation admission: %w", reportPath, err)
		}
		if admission.Phase != mcpFrontGenerationAdmissionPrepared {
			return fmt.Errorf("%s generation admission has unknown phase %q", reportPath, admission.Phase)
		}
		if admission.FromEpoch.State != api.MCPFrontRoutingTargetFront && admission.FromEpoch.State != api.MCPFrontRoutingTargetFrontPreparing && admission.FromEpoch.State != api.MCPFrontRoutingTargetGUI {
			return fmt.Errorf("%s generation admission has invalid from state %q", reportPath, admission.FromEpoch.State)
		}
		if admission.ToEpoch.State != api.MCPFrontRoutingTargetFrontPreparing || admission.ToEpoch.Generation <= 0 || admission.ToEpoch.Port <= 0 {
			return fmt.Errorf("%s generation admission has invalid to epoch", reportPath)
		}
		if admission.FromEpoch.State == api.MCPFrontRoutingTargetGUI {
			if admission.FromEpoch.Generation != 0 || admission.FromEpoch.Port != 0 || admission.ToEpoch.Generation != 1 {
				return fmt.Errorf("%s initial generation admission has an invalid epoch step", reportPath)
			}
		} else {
			if admission.FromEpoch.Generation <= 0 || admission.FromEpoch.Port <= 0 || admission.FromEpoch.Generation == int(^uint(0)>>1) || admission.ToEpoch.Generation != admission.FromEpoch.Generation+1 {
				return fmt.Errorf("%s generation admission is not an exact generation increment", reportPath)
			}
			if admission.ToEpoch.Port == admission.FromEpoch.Port {
				return fmt.Errorf("%w: %s generation admission must change admitted port for an N+1 transition", api.ErrMCPFrontTargetInvalid, reportPath)
			}
		}
		if persisted.Generation != admission.ToEpoch.Generation || persisted.ActivePlan.Generation != admission.ToEpoch.Generation || persisted.ActivePlan.Port != admission.ToEpoch.Port || persisted.Settled {
			return fmt.Errorf("%s staged generation admission does not match its active plan", reportPath)
		}
		for key, row := range persisted.Rows {
			if row.Disposition != nil {
				return fmt.Errorf("%s staged generation admission row %q carries rollback disposition", reportPath, key)
			}
			if row.Attempt == nil {
				if row.Applied != nil {
					return fmt.Errorf("%s staged generation admission row %q has receipt without retained attempt", reportPath, key)
				}
				continue
			}
			if row.Attempt.Generation == admission.ToEpoch.Generation {
				return fmt.Errorf("%s staged generation admission row %q already carries a new-generation attempt", reportPath, key)
			}
			if admission.FromEpoch.State == api.MCPFrontRoutingTargetGUI || row.Attempt.Generation != admission.FromEpoch.Generation {
				return fmt.Errorf("%s staged generation admission row %q does not belong to the retained generation", reportPath, key)
			}
			switch row.Attempt.State {
			case mcpFrontAttemptApplied:
				if row.Applied == nil || row.Applied.Generation != admission.FromEpoch.Generation || row.Applied.Port != admission.FromEpoch.Port {
					return fmt.Errorf("%s staged generation admission row %q lacks its exact retained receipt", reportPath, key)
				}
			case mcpFrontAttemptConfirmedNoWrite:
			default:
				return fmt.Errorf("%s staged generation admission row %q is not forward-terminal", reportPath, key)
			}
		}
	}
	if activation := persisted.RouteActivation; activation != nil {
		if persisted.GenerationAdmission != nil {
			return fmt.Errorf("%s route activation and generation admission cannot coexist", reportPath)
		}
		if err := validateMCPFrontRouteDescriptorBinding(persisted.Version, activation.Descriptors, true); err != nil {
			return fmt.Errorf("%s route activation: %w", reportPath, err)
		}
		if activation.Phase != mcpFrontRouteActivationPrepared {
			return fmt.Errorf("%s route activation has unknown phase %q", reportPath, activation.Phase)
		}
		maxInt := int(^uint(0) >> 1)
		if activation.FromEpoch.State != api.MCPFrontRoutingTargetFront || activation.FromEpoch.Generation <= 0 || activation.FromEpoch.Generation == maxInt || activation.FromEpoch.Port <= 0 || activation.FromEpoch.Port > 65535 {
			return fmt.Errorf("%s route activation has invalid from epoch", reportPath)
		}
		if activation.ToEpoch.State != api.MCPFrontRoutingTargetFrontPreparing || activation.ToEpoch.Generation <= 0 || activation.ToEpoch.Generation != activation.FromEpoch.Generation+1 || activation.ToEpoch.Port <= 0 || activation.ToEpoch.Port > 65535 || activation.ToEpoch.Port == activation.FromEpoch.Port {
			return fmt.Errorf("%s route activation has invalid to epoch", reportPath)
		}
		if !persisted.Settled || persisted.Generation != activation.FromEpoch.Generation || persisted.ActivePlan.Generation != activation.FromEpoch.Generation || persisted.ActivePlan.Port != activation.FromEpoch.Port {
			return fmt.Errorf("%s route activation does not preserve the complete from epoch", reportPath)
		}
		if err := mcpFrontPriorForwardTerminal(persisted, activation.FromEpoch); err != nil {
			return fmt.Errorf("%s route activation retained baseline is not terminal: %w", reportPath, err)
		}
	}
	planRows := make(map[string]bool, len(persisted.ActivePlan.Rows))
	for _, key := range persisted.ActivePlan.Rows {
		if key == "" || planRows[key] {
			return fmt.Errorf("%s active generation plan has an empty or duplicate row reference %q", reportPath, key)
		}
		if _, ok := persisted.Rows[key]; !ok {
			return fmt.Errorf("%s active generation plan references missing row %q", reportPath, key)
		}
		planRows[key] = true
	}
	planOps := make(map[string]mcpFrontReconcilePlanOp, len(persisted.ActivePlan.Operations))
	for _, op := range persisted.ActivePlan.Operations {
		row, ok := persisted.Rows[op.RowKey]
		if !ok || !planRows[op.RowKey] {
			return fmt.Errorf("%s active generation operation references unplanned row %q", reportPath, op.RowKey)
		}
		if _, duplicate := planOps[op.RowKey]; duplicate {
			return fmt.Errorf("%s active generation has duplicate operation for row %q", reportPath, op.RowKey)
		}
		if err := validateMCPFrontOperation(row.Surface, op.Operation); err != nil {
			return fmt.Errorf("%s active generation row %q: %w", reportPath, op.RowKey, err)
		}
		switch row.Surface {
		case mcpFrontSurfaceSerena:
			if _, err := requireMCPFrontSerenaPinBinding(op.RowKey, row, op); err != nil {
				return err
			}
		case mcpFrontSurfaceLSP:
			if op.PinBound || op.Pin != nil {
				return fmt.Errorf("%s active generation lsp row %q carries a serena pin binding", reportPath, op.RowKey)
			}
		}
		if err := validateMCPFrontEntryState(row, op.PreState); err != nil {
			return fmt.Errorf("%s active generation row %q has invalid pre-state: %w", reportPath, op.RowKey, err)
		}
		if err := validateMCPFrontEntryState(row, op.IntendedState); err != nil {
			return fmt.Errorf("%s active generation row %q has invalid intended state: %w", reportPath, op.RowKey, err)
		}
		if op.Operation == "add" && !op.IntendedState.Present {
			return fmt.Errorf("%s active generation add row %q has an absent intended state", reportPath, op.RowKey)
		}
		if op.Operation == "remove" && op.IntendedState.Present {
			return fmt.Errorf("%s active generation remove row %q has a present intended state", reportPath, op.RowKey)
		}
		planOps[op.RowKey] = op
	}
	for key, row := range persisted.Rows {
		if key != mcpFrontRowKey(row) {
			return fmt.Errorf("%s row %q does not match its exact identity", reportPath, key)
		}
		switch row.Surface {
		case mcpFrontSurfaceSerena:
			if row.Client == "" || row.Language != "" || row.EntryName != "serena" {
				return fmt.Errorf("%s row %q has an incomplete serena baseline", reportPath, key)
			}
			switch classifyMCPFrontSerenaConflict(persisted, key, row) {
			case mcpFrontSerenaConflictInvalid:
				return fmt.Errorf("%s serena conflict row %q has an invalid authority shape", reportPath, key)
			case mcpFrontSerenaConflictFreshAuthorityFreePinless:
				if row.Pin != nil {
					return fmt.Errorf("%s authority-free serena conflict row %q carries a pin", reportPath, key)
				}
			case mcpFrontSerenaConflictRetainedPinnedNoReceipt,
				mcpFrontSerenaConflictRetainedPriorApplied:
				if row.Pin == nil {
					return fmt.Errorf("%s retained serena conflict row %q has no row-owned pin", reportPath, key)
				}
			case mcpFrontSerenaConflictNotPreconditionConflict:
				if row.Pin == nil {
					return fmt.Errorf("%s serena row %q has no row-owned pin", reportPath, key)
				}
			}
		case mcpFrontSurfaceLSP:
			if row.Client == "" || row.Language == "" || row.EntryName == "" || row.Pin != nil {
				return fmt.Errorf("%s row %q has an incomplete lsp baseline", reportPath, key)
			}
		default:
			return fmt.Errorf("%s row %q has unknown surface %q", reportPath, key, row.Surface)
		}
		if !row.BaselineSet {
			return fmt.Errorf("%s row %q has no immutable baseline marker", reportPath, key)
		}
		if err := validateMCPFrontEntryState(row, row.Baseline); err != nil {
			return fmt.Errorf("%s row %q has invalid immutable baseline: %w", reportPath, key, err)
		}
		if row.Attempt != nil {
			if row.Attempt.Generation <= 0 || row.Attempt.Generation > persisted.Generation {
				return fmt.Errorf("%s row %q has an incomplete attempt", reportPath, key)
			}
			if err := validateMCPFrontOperation(row.Surface, row.Attempt.Operation); err != nil {
				return fmt.Errorf("%s row %q attempt: %w", reportPath, key, err)
			}
			if err := validateMCPFrontEntryState(row, row.Attempt.PreState); err != nil {
				return fmt.Errorf("%s row %q has invalid attempt pre-state: %w", reportPath, key, err)
			}
			if err := validateMCPFrontEntryState(row, row.Attempt.IntendedState); err != nil {
				return fmt.Errorf("%s row %q has invalid attempt intended state: %w", reportPath, key, err)
			}
			switch row.Attempt.State {
			case mcpFrontAttemptPrepared, mcpFrontAttemptConfirmedNoWrite,
				mcpFrontAttemptApplied, mcpFrontAttemptConflict,
				mcpFrontAttemptPreconditionConflict:
			default:
				return fmt.Errorf("%s row %q has unknown attempt state %q", reportPath, key, row.Attempt.State)
			}
			if row.Attempt.Generation == persisted.ActivePlan.Generation {
				op, ok := planOps[key]
				if !ok {
					return fmt.Errorf("%s current-generation attempt row %q is not referenced by the active plan", reportPath, key)
				}
				if !mcpFrontPlanOperationEqual(op, mcpFrontPlanOperationForRow(
					key, row, row.Attempt.Operation, row.Attempt.PreState, row.Attempt.IntendedState,
				)) {
					return fmt.Errorf("%s current-generation attempt row %q differs from its active-plan operation", reportPath, key)
				}
			}
			if mcpFrontAttemptUncertain(row.Attempt.State) &&
				row.Attempt.Generation != persisted.ActivePlan.Generation {
				return fmt.Errorf("%s uncertain row %q belongs to generation %d, not the active generation %d",
					reportPath, key, row.Attempt.Generation, persisted.ActivePlan.Generation)
			}
		}
		if row.Applied != nil {
			if row.Applied.Generation <= 0 || row.Applied.Generation > persisted.Generation || row.Applied.Port <= 0 {
				return fmt.Errorf("%s row %q has an invalid applied receipt", reportPath, key)
			}
			if err := validateMCPFrontEntryState(row, row.Applied.PostState); err != nil {
				return fmt.Errorf("%s row %q has an invalid applied post-state: %w", reportPath, key, err)
			}
			if row.Attempt != nil && row.Attempt.State == mcpFrontAttemptApplied &&
				(row.Applied.Generation != row.Attempt.Generation ||
					!mcpFrontStateEqual(row.Applied.PostState, row.Attempt.IntendedState)) {
				return fmt.Errorf("%s row %q applied receipt differs from its applied attempt", reportPath, key)
			}
		}
		if row.Disposition != nil {
			switch row.Disposition.State {
			case mcpFrontDispositionBaselineOnly, mcpFrontDispositionRestored,
				mcpFrontDispositionConflict, mcpFrontDispositionPending, mcpFrontDispositionFailed:
			default:
				return fmt.Errorf("%s row %q has unknown rollback disposition %q",
					reportPath, key, row.Disposition.State)
			}
			dependencyName := row.Disposition.DependencyEntryName
			switch row.Disposition.Reason {
			case "dependency-precondition-conflict", "skipped-dependency-conflict", "rollback-ownership-unknown":
				if dependencyName == "" {
					return fmt.Errorf("%s row %q has a dependency disposition without the dependency identity", reportPath, key)
				}
			}
			if dependencyName != "" {
				if row.Surface != mcpFrontSurfaceLSP || dependencyName == row.EntryName {
					return fmt.Errorf("%s row %q has an invalid dependency identity", reportPath, key)
				}
				dependencyKey := mcpFrontReconcileRowKey(mcpFrontSurfaceLSP, row.Client, row.Language, dependencyName)
				if _, ok := persisted.Rows[dependencyKey]; !ok {
					return fmt.Errorf("%s row %q references absent dependency row %q", reportPath, key, dependencyName)
				}
			}
		}
	}
	return nil
}

func validateMCPFrontOperation(surface, operation string) error {
	switch surface {
	case mcpFrontSurfaceSerena:
		if operation != "add" {
			return fmt.Errorf("serena operation %q is not supported", operation)
		}
	case mcpFrontSurfaceLSP:
		if operation != "add" && operation != "remove" {
			return fmt.Errorf("lsp operation %q is not supported", operation)
		}
	default:
		return fmt.Errorf("unknown surface %q", surface)
	}
	return nil
}

func validateMCPFrontEntryState(row mcpFrontReconcileRow, state mcpFrontEntryState) error {
	switch row.Surface {
	case mcpFrontSurfaceSerena:
		if state.LSP != nil {
			return errors.New("serena state carries an lsp projection")
		}
		if state.Present != (state.Fingerprint != "") {
			return errors.New("serena presence and fingerprint disagree")
		}
	case mcpFrontSurfaceLSP:
		if state.Fingerprint != "" || state.LSP == nil {
			return errors.New("lsp state lacks its exact projection")
		}
		if state.Present != state.LSP.Present {
			return errors.New("lsp presence and projection disagree")
		}
		if state.LSP.Client != row.Client ||
			state.LSP.Language != row.Language ||
			snapshotEntryNameCLI(*state.LSP) != row.EntryName {
			return errors.New("lsp projection identity differs from its recovery row")
		}
	default:
		return fmt.Errorf("unknown surface %q", row.Surface)
	}
	return nil
}

// loadMCPFrontVerifiedSerenaPins opens every required Serena pin beneath the
// report-owned root before any rollback mutation. Each returned slice is the
// exact checksum-verified content of one retained no-follow final handle.
func loadMCPFrontVerifiedSerenaPins(ctx context.Context, persisted *mcpFrontReconcileReport, reportPath string) (map[string][]byte, error) {
	return loadMCPFrontVerifiedSerenaPinsWithReader(ctx, persisted, reportPath, api.ReadClientConfigBackupBeneathRootNoFollow)
}

func loadMCPFrontVerifiedSerenaPinsWithReader(
	ctx context.Context,
	persisted *mcpFrontReconcileReport,
	reportPath string,
	readStateFile func(context.Context, string, []string, string) ([]byte, error),
) (map[string][]byte, error) {
	pinRoot, rootErr := filepath.Abs(mcpFrontReconcilePinDir(reportPath))
	if rootErr != nil {
		return nil, fmt.Errorf("serena-pin-set-invalid: resolve pin root: %w", rootErr)
	}
	seenPaths := map[string]string{}
	loaded := map[string][]byte{}
	for _, key := range sortedMCPFrontRowKeys(persisted, "") {
		row := persisted.Rows[key]
		op, found := activeMCPFrontPlanOperation(persisted.ActivePlan, key)
		if !found {
			zeroMCPFrontVerifiedSerenaPins(loaded)
			return nil, fmt.Errorf("serena-pin-set-invalid: row %q has unbound pin binding", key)
		}
		if row.Surface == mcpFrontSurfaceLSP {
			if row.Pin != nil || op.PinBound || op.Pin != nil {
				zeroMCPFrontVerifiedSerenaPins(loaded)
				return nil, fmt.Errorf("serena-pin-set-invalid: lsp row %q carries a serena pin binding", key)
			}
			continue
		}
		if row.Surface != mcpFrontSurfaceSerena {
			zeroMCPFrontVerifiedSerenaPins(loaded)
			return nil, fmt.Errorf("serena-pin-set-invalid: row %q has unknown surface %q", key, row.Surface)
		}
		if _, err := requireMCPFrontSerenaPinBinding(key, row, op); err != nil {
			zeroMCPFrontVerifiedSerenaPins(loaded)
			return nil, err
		}
		conflictClass := classifyMCPFrontSerenaConflict(persisted, key, row)
		switch conflictClass {
		case mcpFrontSerenaConflictFreshAuthorityFreePinless:
			if row.Pin != nil {
				zeroMCPFrontVerifiedSerenaPins(loaded)
				return nil, fmt.Errorf("serena-pin-set-invalid: authority-free serena conflict row %q carries a pin", key)
			}
			continue
		case mcpFrontSerenaConflictInvalid:
			zeroMCPFrontVerifiedSerenaPins(loaded)
			return nil, fmt.Errorf("serena-pin-set-invalid: serena conflict row %q has an invalid authority shape", key)
		case mcpFrontSerenaConflictRetainedPinnedNoReceipt,
			mcpFrontSerenaConflictRetainedPriorApplied,
			mcpFrontSerenaConflictNotPreconditionConflict:
			if row.Pin == nil {
				zeroMCPFrontVerifiedSerenaPins(loaded)
				return nil, fmt.Errorf("serena-pin-set-invalid: serena row %q has no row-owned pin", key)
			}
		}
		pin := *row.Pin
		absolutePin, absErr := filepath.Abs(pin.Path)
		if absErr != nil {
			zeroMCPFrontVerifiedSerenaPins(loaded)
			return nil, fmt.Errorf("serena-pin-set-invalid: serena row %q pin path: %w", key, absErr)
		}
		rel, relErr := filepath.Rel(pinRoot, absolutePin)
		if relErr != nil || rel == "." || filepath.IsAbs(rel) || rel == ".." ||
			strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			zeroMCPFrontVerifiedSerenaPins(loaded)
			return nil, fmt.Errorf("serena-pin-set-invalid: serena row %q pin escapes the report pin directory", key)
		}
		cleanPin := filepath.Clean(absolutePin)
		if owner, duplicate := seenPaths[cleanPin]; duplicate {
			zeroMCPFrontVerifiedSerenaPins(loaded)
			return nil, fmt.Errorf("serena-pin-set-invalid: serena rows %q and %q share a pin path", owner, key)
		}
		seenPaths[cleanPin] = key
		components := strings.Split(rel, string(filepath.Separator))
		bytes, err := readStateFile(ctx, pinRoot, components, pin.SHA256)
		if err != nil {
			zeroMCPFrontVerifiedSerenaPins(loaded)
			return nil, fmt.Errorf("%s: row %q: %w", mcpFrontSerenaPinReadDiagnostic(err), key, err)
		}
		loaded[key] = bytes
	}
	return loaded, nil
}

func mcpFrontSerenaPinReadDiagnostic(err error) string {
	var readErr *api.StateFileReadError
	if !errors.As(err, &readErr) {
		return "serena-pin-open-unsafe"
	}
	switch readErr.Category {
	case api.StateFileReadErrorInvalidInput:
		return "serena-pin-set-invalid"
	case api.StateFileReadErrorCanceled:
		return "serena-pin-read-canceled"
	case api.StateFileReadErrorTooLarge:
		return "serena-pin-too-large"
	case api.StateFileReadErrorChecksumMismatch:
		return "serena-pin-checksum-mismatch"
	case api.StateFileReadErrorUnsafeObjectOrIO:
		return "serena-pin-open-unsafe"
	default:
		return "serena-pin-open-unsafe"
	}
}

func zeroMCPFrontVerifiedSerenaPins(pins map[string][]byte) {
	for _, bytes := range pins {
		for i := range bytes {
			bytes[i] = 0
		}
	}
}

// mcpFrontReadReportForRetirementFn is the narrow retirement-gate test seam.
// Production always resolves it to the canonical report reader. Focused tests
// use it to make the durable re-read remain pending after the rollback's local
// copy became terminal, proving that the caller gates retirement on durable
// evidence rather than its stale in-memory copy.
var mcpFrontReadReportForRetirementFn = readMCPFrontReconcileReport

// mcpFrontRetireReportFn is the retirement test seam (same package-level style
// as mcpFrontReconcileSerenaReportPathFn).
//
// It exists because the behavior finding 7 is about is the CALLER's reaction
// to a retirement that cannot complete — the pre-fix code printed a warning
// and returned success — and the only portable way to produce a failing rename
// is to inject one. The retirement mechanism itself is covered directly by
// TestMCPFrontReview_RetirementClearsTheActiveNamespace.
var mcpFrontRetireReportFn = retireMCPFrontReconcileReport

// retireMCPFrontReconcileReport moves a fully-consumed record out of the
// active namespace by rename, returning the retired path.
//
// Rename (not unlink) is the operation that matters: it is the single
// filesystem step that makes the active name stop resolving, so either the
// generation is consumed or it is not — there is no state in which the
// rollback reported success while the record it consumed is still the one the
// next forward run will merge into.
//
// The timestamp carries nanoseconds AND a disambiguating counter because
// Windows rename fails when the destination exists, and a caller must never be
// told "retirement failed" over a name collision.
func retireMCPFrontReconcileReport(reportPath string) (string, error) {
	base := reportPath + ".retired-" + time.Now().UTC().Format("20060102-150405.000000000")
	for i := 0; i < 1000; i++ {
		candidate := base
		if i > 0 {
			candidate = fmt.Sprintf("%s-%03d", base, i)
		}
		if _, err := os.Stat(candidate); err == nil {
			continue
		} else if !os.IsNotExist(err) {
			return "", fmt.Errorf("probe retirement path %s: %w", candidate, err)
		}
		if err := os.Rename(reportPath, candidate); err != nil {
			return "", fmt.Errorf("rename %s -> %s: %w", reportPath, candidate, err)
		}
		return candidate, nil
	}
	return "", fmt.Errorf("could not find a free retirement path next to %s after 1000 attempts", reportPath)
}

// readMCPFrontReconcileReport loads a previously persisted record.
//
// (nil, nil) means "no prior generation" — the only absence this function
// treats as benign. Every other read/parse failure is returned as an error so
// the caller can refuse rather than silently start a fresh record on top of an
// artifact it could not read.
func readMCPFrontReconcileReport(path string) (*mcpFrontReconcileReport, error) {
	raw, err := api.ReadStateFileInodeAnchored(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	out, decodeErr := decodeMCPFrontReconcileReport(raw, path)
	if decodeErr != nil {
		return nil, decodeErr
	}
	if err := validateMCPFrontReconcileReport(out, path); err != nil {
		return nil, err
	}
	return out, nil
}

// mcpFrontLegacyBodyKeys are the top-level keys of the version-1/version-2
// journal body. Version 3 persists none of them (I2: the `rows` map is the only
// authority, and no top-level compatibility projection is written), so seeing
// any of them proves the bytes on disk are a pre-version-3 body regardless of
// what the `version` field claims.
//
// This exists because the two ways an operator meets a legacy artifact are NOT
// the same failure: a genuine version-1/2 file declares its own version, while
// a file written by a pre-release interim build can declare version 3 and still
// carry the old body. The strict decoder reports the second one as
// `json: unknown field "lsp"`, which names neither the file's real problem nor
// anything the operator can do about it.
var mcpFrontLegacyBodyKeys = []string{"serena", "lsp", "pins", "port"}

// mcpFrontLegacyBodyKeysPresent returns the version-1/2 body keys carried by
// raw, in mcpFrontLegacyBodyKeys order. An unparseable body returns nothing:
// the caller then falls back to the exact decoder error, which is the honest
// diagnostic for bytes that are not a journal at all.
func mcpFrontLegacyBodyKeysPresent(raw []byte) []string {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		return nil
	}
	var found []string
	for _, key := range mcpFrontLegacyBodyKeys {
		if _, ok := top[key]; ok {
			found = append(found, key)
		}
	}
	return found
}

// mcpFrontArtifactRefusal is the SINGLE OWNER of the operator-facing refusal
// for an mcp-front reconcile journal this binary cannot consume.
//
// THE MIGRATION DECISION IT IMPLEMENTS: version 3 REFUSES a foreign-version
// artifact; it never upgrades, downgrades, or guesses at one
// (work-items/decisions/2026-07-27-mcp-front-reconcile-v3-row-journal.md,
// "Compatibility and migration"). The reason is not schema tidiness. A
// version-1/2 journal records which entries were CAPTURED, never which client
// write actually landed — it has no per-row attempt, no same-call applied
// receipt, and no generation. Synthesising version-3 rows from it would
// manufacture rollback authority that was never proven, and the first thing
// that authority does is overwrite a live client entry. Refusing costs the
// operator one manual step; upgrading can silently destroy an entry this hub
// never wrote.
//
// What the refusal MUST carry, and what a bare `json: unknown field "lsp"` or a
// bare "artifact version 2 cannot be consumed by version 3" did not: the file's
// absolute path, why the upgrade is refused rather than attempted, the fact
// that nothing was read and no client was touched, and the concrete moves that
// get the operator out of it.
//
// TWO ARMS, BECAUSE THE REMEDY IS OPPOSITE. An OLDER artifact means the file
// was written before this binary and the recovery binary is the older one; a
// NEWER artifact means the operator downgraded (or ran a different install) and
// the recovery binary is the newer one. Telling a version-4 holder to "roll
// back with the older mcphub" sends them to the exact binary that cannot read
// their file. `declared` therefore selects the arm; it is never assumed.
func mcpFrontArtifactRefusal(path string, declared int, detail string) error {
	return mcpFrontArtifactRefusalForVersion(path, declared, mcpFrontReconcileReportVersion, detail)
}

func mcpFrontArtifactRefusalForVersion(path string, declared, understood int, detail string) error {
	if declared > understood {
		return fmt.Errorf(
			"legacy-ownership-unproven: %s carries artifact version %d and this mcphub understands version %d — the file was written by a NEWER mcphub than the one you are running. "+
				"This binary will not guess at a format it does not know: it would be building rollback authority out of fields it cannot interpret, and the first thing that authority does is overwrite a live client entry. "+
				"Nothing was read from the file and no client config was touched. "+
				"Run `mcphub install --reconcile-mcp-front --rollback` with the NEWER mcphub that wrote it (upgrade this install, or use the binary you ran before), "+
				"or move the file aside (rename it to %s.unsupported) and restore the entries by hand before re-running this command",
			path, declared, understood, path)
	}
	return fmt.Errorf(
		"legacy-ownership-unproven: %s is a pre-version-%d mcp-front reconcile journal (%s). "+
			"This binary will NOT upgrade it in place: the older format records which client entries were captured, "+
			"never which client write actually landed, so building version-%d rollback authority from it would let "+
			"`--rollback` overwrite an entry this hub never wrote. Nothing was read from the file and no client config was touched. "+
			"Do ONE of these: (1) run `mcphub install --reconcile-mcp-front --rollback` with the OLDER mcphub binary that wrote "+
			"this file — it understands the format and will put your clients back; or (2) move the file aside "+
			"(rename it to %s.legacy) and restore the entries by hand — it is plain JSON, and its `serena` and `lsp` sections "+
			"name every client together with its pre-reconcile URL. Then re-run `mcphub install --reconcile-mcp-front` to start "+
			"a fresh version-%d journal",
		path, mcpFrontReconcileVersion3, detail,
		mcpFrontReconcileVersion3, path, mcpFrontReconcileVersion3)
}

func decodeMCPFrontReconcileReport(raw []byte, path string) (*mcpFrontReconcileReport, error) {
	var envelope struct {
		Version int `json:"version"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return nil, err
	}
	if envelope.Version != mcpFrontReconcileVersion3 && envelope.Version != mcpFrontReconcileVersion4 && envelope.Version != mcpFrontReconcileVersion5 && envelope.Version != mcpFrontReconcileVersion6 {
		return nil, mcpFrontArtifactRefusal(path, envelope.Version,
			fmt.Sprintf("it declares version %d", envelope.Version))
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var out mcpFrontReconcileReport
	if err := decoder.Decode(&out); err != nil {
		// A declared version 3 carrying the OLD body is the interim-build case:
		// same refusal, same remedy, but the version field cannot be trusted to
		// say so, and the raw decoder error names only the first stray key.
		if legacy := mcpFrontLegacyBodyKeysPresent(raw); len(legacy) > 0 {
			return nil, mcpFrontArtifactRefusal(path, envelope.Version, fmt.Sprintf(
				"it declares version %d but carries the pre-version-%d body shape: top-level %s",
				envelope.Version, mcpFrontReconcileVersion3, strings.Join(legacy, ", ")))
		}
		return nil, fmt.Errorf("decode strict version-%d row journal %s: %w", envelope.Version, path, err)
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		if err == nil {
			err = errors.New("unexpected trailing JSON value")
		}
		return nil, fmt.Errorf("decode strict version-%d row journal %s: %w", envelope.Version, path, err)
	}
	return &out, nil
}

// mcpFrontReconcileJournal owns the recovery record for ONE forward run.
//
// It exists so the record can be made durable INCREMENTALLY, ahead of each
// mutation, instead of once at the end. Its state is the accumulating record
// plus its exact row map. The constructor and prepare methods preserve every
// earlier immutable baseline and replace only the current attempt/receipt.
type mcpFrontReconcileJournal struct {
	reportPath             string
	port                   int
	record                 mcpFrontReconcileReport
	currentPlanRows        map[string]bool
	readClientConfigBackup func(context.Context, string, []string, string) ([]byte, error)
	writeClientConfigPin   func(string, []byte) error
}

// carryForwardMCPFrontActivePlan builds the next generation's complete row
// binding from the prior generation's persisted authority. Every retained row
// must keep its exact operation (including a deep-copied Serena pin binding)
// until a current-generation operation for that row replaces it. Missing or
// asymmetric bindings are refused; reconstructing one from mutable row fields
// would manufacture rollback authority the persisted plan never proved.
func carryForwardMCPFrontActivePlan(
	prior *mcpFrontReconcileReport,
	generation, port int,
) (*mcpFrontReconcilePlan, error) {
	active := &mcpFrontReconcilePlan{Generation: generation, Port: port}
	if prior == nil {
		return active, nil
	}
	if prior.ActivePlan == nil {
		return nil, errors.New("prior journal has no active plan")
	}
	if len(prior.ActivePlan.Rows) != len(prior.ActivePlan.Operations) {
		return nil, fmt.Errorf("prior active plan has %d row references but %d operations",
			len(prior.ActivePlan.Rows), len(prior.ActivePlan.Operations))
	}

	rowRefs := make(map[string]bool, len(prior.ActivePlan.Rows))
	for _, key := range prior.ActivePlan.Rows {
		if key == "" || rowRefs[key] {
			return nil, fmt.Errorf("prior active plan has an empty or duplicate row reference %q", key)
		}
		if _, ok := prior.Rows[key]; !ok {
			return nil, fmt.Errorf("prior active plan references missing row %q", key)
		}
		rowRefs[key] = true
		active.Rows = append(active.Rows, key)
	}

	opRefs := make(map[string]bool, len(prior.ActivePlan.Operations))
	for _, op := range prior.ActivePlan.Operations {
		if op.RowKey == "" || opRefs[op.RowKey] || !rowRefs[op.RowKey] {
			return nil, fmt.Errorf("prior active plan has an empty, duplicate, or unbound operation for row %q", op.RowKey)
		}
		op.Pin = cloneMCPFrontSerenaPin(op.Pin)
		opRefs[op.RowKey] = true
		active.Operations = append(active.Operations, op)
	}
	for key := range prior.Rows {
		if !rowRefs[key] || !opRefs[key] {
			return nil, fmt.Errorf("prior row %q has no inherited active-plan operation", key)
		}
	}
	return active, nil
}

func newMCPFrontV3Journal(
	reportPath string,
	prior *mcpFrontReconcileReport,
	version, generation int,
	port int,
	plan *api.LSPRouterClientPlan,
) (*mcpFrontReconcileJournal, error) {
	record := mcpFrontReconcileReport{
		Version: version, SnapshotComplete: true, Generation: generation,
		Rows: map[string]mcpFrontReconcileRow{},
	}
	if prior != nil {
		raw, cloneErr := json.Marshal(prior)
		if cloneErr != nil {
			return nil, fmt.Errorf("clone prior journal: %w", cloneErr)
		}
		if cloneErr := json.Unmarshal(raw, &record); cloneErr != nil {
			return nil, fmt.Errorf("clone prior journal: %w", cloneErr)
		}
		record.Version = version
		record.Generation = generation
		record.Settled = false
		record.GenerationAdmission = nil
		record.RouteActivation = nil
		if record.Rows == nil {
			record.Rows = map[string]mcpFrontReconcileRow{}
		}
	}
	active, activeErr := carryForwardMCPFrontActivePlan(prior, record.Generation, port)
	if activeErr != nil {
		return nil, activeErr
	}
	record.ActivePlan = active
	journal := &mcpFrontReconcileJournal{
		reportPath: reportPath, port: port, record: record,
		currentPlanRows:        map[string]bool{},
		readClientConfigBackup: api.ReadClientConfigBackupBeneathRootNoFollow,
		writeClientConfigPin:   api.WriteStateFileBytesAtomic,
	}
	if plan != nil {
		if len(plan.CaptureFailures) > 0 {
			return nil, fmt.Errorf("capture-incomplete: %d lsp plan row(s) failed", len(plan.CaptureFailures))
		}
		for _, op := range plan.Operations {
			key := mcpFrontReconcileRowKey(mcpFrontSurfaceLSP, op.Client, op.Language, op.EntryName)
			if journal.currentPlanRows[key] {
				return nil, fmt.Errorf("current lsp plan has duplicate row %q", key)
			}
			if existing, ok := journal.record.Rows[key]; ok {
				if existing.Surface != mcpFrontSurfaceLSP || existing.Baseline.LSP == nil {
					return nil, fmt.Errorf("row %q has no immutable lsp baseline", key)
				}
			} else {
				baseline := op.PreState
				journal.record.Rows[key] = mcpFrontReconcileRow{
					Surface: mcpFrontSurfaceLSP, Client: op.Client, Language: op.Language,
					EntryName: op.EntryName, Baseline: mcpFrontLSPState(baseline), BaselineSet: true,
				}
			}
			if err := journal.bindCurrentPlanOperation(key, mcpFrontPlanOperationForRow(
				key, journal.record.Rows[key], op.Operation,
				mcpFrontLSPState(op.PreState), mcpFrontLSPState(op.IntendedState),
			)); err != nil {
				return nil, err
			}
		}
	}
	return journal, nil
}

func (j *mcpFrontReconcileJournal) persist() error {
	return writeMCPFrontReconcileReport(j.reportPath, &j.record)
}

func (j *mcpFrontReconcileJournal) prepareSerenaAttempt(result api.SerenaReconcileAttemptResult) error {
	return j.prepareSerenaAttemptWithContext(context.Background(), result)
}

func (j *mcpFrontReconcileJournal) prepareSerenaAttemptWithContext(ctx context.Context, result api.SerenaReconcileAttemptResult) error {
	key := mcpFrontReconcileRowKey(mcpFrontSurfaceSerena, result.Client, "", "serena")
	row, ok := j.record.Rows[key]
	var createdPin *mcpFrontSerenaPin
	if ok {
		if row.Surface != mcpFrontSurfaceSerena || row.Pin == nil {
			return fmt.Errorf("journal-prepare-failed: serena row %q has no row-owned pinned baseline", key)
		}
	} else {
		pin, pinErr := j.pinBackup(ctx, result.Client, result.BackupPath)
		if pinErr != nil {
			return fmt.Errorf("journal-prepare-failed: pin serena baseline for %s: %w", result.Client, pinErr)
		}
		createdPin = &pin
		row = mcpFrontReconcileRow{
			Surface: mcpFrontSurfaceSerena, Client: result.Client, EntryName: "serena",
			Baseline: mcpFrontSerenaState(result.PreFingerprint), BaselineSet: true, Pin: &pin,
		}
	}
	row.Attempt = &mcpFrontReconcileAttempt{
		Generation: j.record.Generation, Operation: "add",
		PreState:      mcpFrontSerenaState(result.PreFingerprint),
		IntendedState: mcpFrontSerenaState(result.IntendedFingerprint),
		State:         mcpFrontAttemptPrepared,
	}
	row.Disposition = nil
	if err := j.bindCurrentPlanOperation(key, mcpFrontPlanOperationForRow(
		key, row, "add", row.Attempt.PreState, row.Attempt.IntendedState,
	)); err != nil {
		if createdPin != nil {
			_ = reclaimOrphanedPin(*createdPin, j.reportPath)
		}
		return fmt.Errorf("journal-prepare-failed: bind serena row %q: %w", key, err)
	}
	j.record.Rows[key] = row
	if err := j.persist(); err != nil {
		if createdPin != nil {
			delete(j.record.Rows, key)
			if cleanupErr := reclaimOrphanedPin(*createdPin, j.reportPath); cleanupErr != nil {
				return fmt.Errorf("journal-prepare-failed: persist row: %w; reclaim unreferenced pin: %v", err, cleanupErr)
			}
		}
		return fmt.Errorf("journal-prepare-failed: persist row: %w", err)
	}
	return nil
}

func (j *mcpFrontReconcileJournal) finishSerenaAttempt(result api.SerenaReconcileAttemptResult) error {
	key := mcpFrontReconcileRowKey(mcpFrontSurfaceSerena, result.Client, "", "serena")
	preState := mcpFrontSerenaState(result.PreFingerprint)
	initial := mcpFrontReconcileRow{
		Surface: mcpFrontSurfaceSerena, Client: result.Client, EntryName: "serena",
		Baseline: preState, BaselineSet: true,
	}
	planRow := initial
	if existing, found := j.record.Rows[key]; found {
		planRow = existing
	}
	planned := mcpFrontPlanOperationForRow(
		key, planRow, "add", preState, mcpFrontSerenaState(result.IntendedFingerprint),
	)
	return j.finishAttempt(
		key,
		planned,
		&initial,
		mcpFrontSerenaState(result.ObservedFingerprint),
		result.Invoked,
		result.PreconditionConflict,
		result.ObservationErr,
		"",
	)
}

func (j *mcpFrontReconcileJournal) prepareLSPOperation(op api.LSPRouterPlannedOperation) error {
	key := mcpFrontReconcileRowKey(mcpFrontSurfaceLSP, op.Client, op.Language, op.EntryName)
	row, ok := j.record.Rows[key]
	if !ok || row.Baseline.LSP == nil {
		return fmt.Errorf("journal-prepare-failed: lsp row %q has no immutable baseline", key)
	}
	row.Attempt = &mcpFrontReconcileAttempt{
		Generation: j.record.Generation, Operation: op.Operation,
		PreState: mcpFrontLSPState(op.PreState), IntendedState: mcpFrontLSPState(op.IntendedState),
		State: mcpFrontAttemptPrepared,
	}
	if err := j.bindCurrentPlanOperation(key, mcpFrontPlanOperationForRow(
		key, row, op.Operation, row.Attempt.PreState, row.Attempt.IntendedState,
	)); err != nil {
		return fmt.Errorf("journal-prepare-failed: bind lsp row %q: %w", key, err)
	}
	row.Disposition = nil
	j.record.Rows[key] = row
	return j.persist()
}

func (j *mcpFrontReconcileJournal) finishLSPOperation(obs api.LSPRouterMutationObservation) error {
	key := mcpFrontReconcileRowKey(
		mcpFrontSurfaceLSP, obs.Operation.Client, obs.Operation.Language, obs.Operation.EntryName)
	planRow := j.record.Rows[key]
	planned := mcpFrontPlanOperationForRow(
		key, planRow, obs.Operation.Operation,
		mcpFrontLSPState(obs.Operation.PreState), mcpFrontLSPState(obs.Operation.IntendedState),
	)
	dependencyEntryName := ""
	if obs.PreconditionConflictScope == "dependency" {
		dependencyEntryName = obs.PreconditionConflictEntryName
	}
	if obs.DependencyFailure != nil {
		dependencyEntryName = obs.DependencyFailure.EntryName
	}
	return j.finishAttempt(
		key,
		planned,
		nil,
		mcpFrontLSPState(obs.ObservedState),
		obs.Invoked,
		obs.PreconditionConflict,
		obs.ObservationErr,
		dependencyEntryName,
	)
}

func (j *mcpFrontReconcileJournal) finishAttempt(
	key string,
	planned mcpFrontReconcilePlanOp,
	initial *mcpFrontReconcileRow,
	observed mcpFrontEntryState,
	invoked bool,
	preconditionConflict bool,
	observationErr error,
	dependencyEntryName string,
) error {
	row, ok := j.record.Rows[key]
	if !ok {
		if !invoked && preconditionConflict && initial != nil {
			if err := j.ensureActivePlanOperation(key, planned); err != nil {
				return err
			}
			row = *initial
			ok = true
		} else {
			return fmt.Errorf("promotion-not-durable: row %q is absent", key)
		}
	}
	if !invoked {
		if !preconditionConflict {
			return nil
		}
		if err := j.ensureActivePlanOperation(key, planned); err != nil {
			return err
		}
		op, found := activeMCPFrontPlanOperation(j.record.ActivePlan, key)
		if !found || !mcpFrontPlanOperationEqual(op, planned) {
			return fmt.Errorf("forward-plan-precondition-conflict-not-durable: row %q is not in the active plan", key)
		}
		row.Attempt = &mcpFrontReconcileAttempt{
			Generation:    j.record.Generation,
			Operation:     op.Operation,
			PreState:      op.PreState,
			IntendedState: op.IntendedState,
			State:         mcpFrontAttemptPreconditionConflict,
		}
		if row.Applied != nil {
			row.Disposition = &mcpFrontRollbackDisposition{
				State: mcpFrontDispositionPending, Reason: "forward-precondition-conflict-prior-owned",
				DependencyEntryName: dependencyEntryName,
			}
		} else {
			reason := "forward-plan-precondition-conflict"
			if dependencyEntryName != "" {
				reason = "dependency-precondition-conflict"
			}
			row.Disposition = &mcpFrontRollbackDisposition{
				State: mcpFrontDispositionConflict, Reason: reason,
				DependencyEntryName: dependencyEntryName,
			}
		}
		if row.Surface == mcpFrontSurfaceSerena &&
			classifyMCPFrontSerenaConflict(&j.record, key, row) == mcpFrontSerenaConflictInvalid {
			return fmt.Errorf("forward-plan-precondition-conflict-not-durable: serena row %q has an invalid authority shape", key)
		}
		j.record.Rows[key] = row
		if err := j.persist(); err != nil {
			return fmt.Errorf("forward-plan-precondition-conflict-not-durable: %w", err)
		}
		return nil
	}
	if row.Attempt == nil || row.Attempt.State != mcpFrontAttemptPrepared {
		return fmt.Errorf("promotion-not-durable: row %q has no durable prepared attempt", key)
	}
	if observationErr != nil || dependencyEntryName != "" {
		row.Disposition = &mcpFrontRollbackDisposition{
			State: mcpFrontDispositionPending, Reason: "forward-ownership-unknown",
			DependencyEntryName: dependencyEntryName,
		}
		j.record.Rows[key] = row
		if err := j.persist(); err != nil {
			return err
		}
		return fmt.Errorf("forward-ownership-unknown: %s", key)
	}
	switch {
	case mcpFrontStateEqual(observed, row.Attempt.IntendedState):
		row.Attempt.State = mcpFrontAttemptApplied
		row.Applied = &mcpFrontAppliedReceipt{
			Generation: row.Attempt.Generation, Port: j.port, PostState: row.Attempt.IntendedState,
		}
		row.Disposition = nil
	case mcpFrontStateEqual(observed, row.Attempt.PreState):
		row.Attempt.State = mcpFrontAttemptConfirmedNoWrite
		row.Disposition = nil
	default:
		row.Attempt.State = mcpFrontAttemptConflict
		row.Disposition = &mcpFrontRollbackDisposition{
			State: mcpFrontDispositionPending, Reason: "forward-ownership-unknown",
			DependencyEntryName: dependencyEntryName,
		}
	}
	j.record.Rows[key] = row
	if err := j.persist(); err != nil {
		return fmt.Errorf("promotion-not-durable: %w", err)
	}
	if row.Attempt.State == mcpFrontAttemptConflict {
		return fmt.Errorf("forward-ownership-unknown: %s", key)
	}
	return nil
}

func (j *mcpFrontReconcileJournal) ensureActivePlanOperation(key string, planned mcpFrontReconcilePlanOp) error {
	return j.bindCurrentPlanOperation(key, planned)
}

// bindCurrentPlanOperation replaces a carried-forward operation exactly once
// when this generation actually plans the same row. Later binds in the same
// generation must be byte-for-byte equivalent; a disagreement is a plan
// integrity failure, not permission to overwrite the durable precondition.
func (j *mcpFrontReconcileJournal) bindCurrentPlanOperation(key string, planned mcpFrontReconcilePlanOp) error {
	if j.record.ActivePlan == nil || j.record.ActivePlan.Generation != j.record.Generation {
		return fmt.Errorf("forward-plan-precondition-conflict-not-durable: active plan is missing or not current")
	}
	if planned.RowKey != key {
		return fmt.Errorf("forward-plan-precondition-conflict-not-durable: operation row %q does not match binding key %q", planned.RowKey, key)
	}
	if len(j.record.ActivePlan.Rows) != len(j.record.ActivePlan.Operations) {
		return fmt.Errorf("forward-plan-precondition-conflict-not-durable: active plan row/operation counts differ")
	}
	rowFound := false
	for _, planKey := range j.record.ActivePlan.Rows {
		if planKey == key {
			if rowFound {
				return fmt.Errorf("forward-plan-precondition-conflict-not-durable: duplicate row %q", key)
			}
			rowFound = true
		}
	}
	opIndex := -1
	for i, op := range j.record.ActivePlan.Operations {
		if op.RowKey == key {
			if opIndex >= 0 {
				return fmt.Errorf("forward-plan-precondition-conflict-not-durable: duplicate operation for row %q", key)
			}
			opIndex = i
		}
	}
	if rowFound != (opIndex >= 0) {
		return fmt.Errorf("forward-plan-precondition-conflict-not-durable: row %q has an asymmetric plan binding", key)
	}
	if opIndex >= 0 {
		existing := j.record.ActivePlan.Operations[opIndex]
		if !j.currentPlanRows[key] {
			planned.Pin = cloneMCPFrontSerenaPin(planned.Pin)
			j.record.ActivePlan.Operations[opIndex] = planned
			j.currentPlanRows[key] = true
			return nil
		}
		if !mcpFrontPlanOperationEqual(existing, planned) {
			return fmt.Errorf("forward-plan-precondition-conflict-not-durable: row %q conflicts with the active plan", key)
		}
		return nil
	}
	j.record.ActivePlan.Rows = append(j.record.ActivePlan.Rows, key)
	planned.Pin = cloneMCPFrontSerenaPin(planned.Pin)
	j.record.ActivePlan.Operations = append(j.record.ActivePlan.Operations, planned)
	j.currentPlanRows[key] = true
	return nil
}

func activeMCPFrontPlanOperation(plan *mcpFrontReconcilePlan, key string) (mcpFrontReconcilePlanOp, bool) {
	if plan == nil {
		return mcpFrontReconcilePlanOp{}, false
	}
	for _, op := range plan.Operations {
		if op.RowKey == key {
			return op, true
		}
	}
	return mcpFrontReconcilePlanOp{}, false
}

// reclaimOrphanedPin removes a pin that was published but never referenced by
// a durable record, plus the per-client directory it lived in when that leaves
// the directory empty.
//
// Deliberately conservative about directories: only the client-scoped leaf and
// the pin root are considered, and only when they are already empty, so a
// concurrent generation's pins (or an unrelated file an operator dropped in)
// are never removed as collateral.
func reclaimOrphanedPin(pin mcpFrontSerenaPin, reportPath string) error {
	if pin.Path == "" {
		return nil
	}
	if err := os.Remove(pin.Path); err != nil && !os.IsNotExist(err) {
		return err
	}
	// The hardened atomic writer leaves a `<path>.lock` flock sidecar next to
	// every file it publishes. Removing only the payload would still leave the
	// per-client directory non-empty (so it could never be reclaimed) and leave
	// a growing trail of lock leaves across retries.
	if err := os.Remove(pin.Path + ".lock"); err != nil && !os.IsNotExist(err) {
		return err
	}
	// os.Remove on a directory succeeds only when it is empty, which is exactly
	// the condition we want — a non-empty directory fails and is left alone.
	pinRoot := mcpFrontReconcilePinDir(reportPath)
	clientDir := filepath.Dir(pin.Path)
	if clientDir != pinRoot && strings.HasPrefix(clientDir, pinRoot) {
		_ = os.Remove(clientDir)
	}
	_ = os.Remove(pinRoot)
	return nil
}

// pinBackup copies a rolling client-config backup into the record-owned pin
// directory and returns its provenance + checksum.
//
// The copy is what takes the record's input out of rolling-retention's reach.
// It is written through the hardened owner-only state-file pipeline because a
// client config can carry header tokens and stdio `env` secrets — the same
// reason the adopt-provenance snapshots use it (CLAUDE.md, "Adopt
// provenance").
func (j *mcpFrontReconcileJournal) pinBackup(ctx context.Context, client, backupPath string) (mcpFrontSerenaPin, error) {
	if backupPath == "" {
		return mcpFrontSerenaPin{}, errors.New("no backup path was captured for this client")
	}
	segment, err := safeClientPathSegment(client)
	if err != nil {
		return mcpFrontSerenaPin{}, err
	}
	absoluteBackup, absErr := filepath.Abs(backupPath)
	if absErr != nil {
		return mcpFrontSerenaPin{}, fmt.Errorf("resolve pre-reconcile backup %s: %w", backupPath, absErr)
	}
	readBackup := j.readClientConfigBackup
	if readBackup == nil {
		readBackup = api.ReadClientConfigBackupBeneathRootNoFollow
	}
	raw, rerr := readBackup(ctx, filepath.Dir(absoluteBackup), []string{filepath.Base(absoluteBackup)}, "")
	if rerr != nil {
		return mcpFrontSerenaPin{}, fmt.Errorf("read pre-reconcile backup %s: %w", backupPath, rerr)
	}
	defer zeroMCPFrontPinBytes(raw)
	pinPath := filepath.Join(mcpFrontReconcilePinDir(j.reportPath), segment, filepath.Base(backupPath))
	sum := sha256.Sum256(raw)
	writePin := j.writeClientConfigPin
	if writePin == nil {
		writePin = api.WriteStateFileBytesAtomic
	}
	if werr := writePin(pinPath, raw); werr != nil {
		return mcpFrontSerenaPin{}, fmt.Errorf("pin pre-reconcile backup to %s: %w", pinPath, werr)
	}
	return mcpFrontSerenaPin{
		Client: client,
		Origin: backupPath,
		Path:   pinPath,
		SHA256: hex.EncodeToString(sum[:]),
	}, nil
}

func zeroMCPFrontPinBytes(bytes []byte) {
	for i := range bytes {
		bytes[i] = 0
	}
}

// safeClientPathSegment refuses a client name that could escape or collide
// inside the pin directory. Client names come from the compile-time
// clients.AllClients() key set, so this is defense-in-depth against a future
// caller (or a hand-edited record) rather than a live threat — but a pin
// directory is written with operator-secret contents, so "cannot be talked
// into writing elsewhere" is worth the six lines.
func safeClientPathSegment(client string) (string, error) {
	trimmed := strings.TrimSpace(client)
	if trimmed == "" || trimmed == "." || trimmed == ".." {
		return "", fmt.Errorf("client name %q cannot be used as a pin directory name", client)
	}
	if strings.ContainsAny(trimmed, `/\:`) || strings.Contains(trimmed, "..") {
		return "", fmt.Errorf("client name %q contains path separators; refusing to pin outside the pin directory", client)
	}
	return trimmed, nil
}

func fileSHA256(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

// assertMCPFrontPortNotForeignOwned refuses a mcp_front.port that a DIFFERENT
// listener already owns (codex bot PR #588 P2).
//
// The liveness probe this command relies on proves only that something at the
// port speaks the /serena/mcp protocol shape — and the GUI serves that exact
// route, so a mcp_front.port set to the GUI's port passes the probe while the
// route child can never bind it. Every client would then be reconciled onto a
// GUI-dependent endpoint that dies with the GUI, silently defeating the whole
// point of moving the data plane off the GUI process. The probe cannot
// distinguish the two listeners; ownership can, so it is checked here first.
//
// Three known owners are consulted, each independently sufficient to refuse:
//
//  1. the gui_server.port SETTING — catches a collision even while the GUI is
//     down;
//  2. the GUI's LIVE bound port from the pidport file — catches a `--port 0`
//     or explicit-flag GUI launch whose actual port differs from the setting;
//  3. any OTHER supervisor-intent descriptor claiming the port — catches a
//     collision with a managed daemon (the built-in route row itself is
//     skipped: that IS the intended owner).
//
// This gate looks for a NEGATIVE (no known other owner), which is why each
// probe is best-effort on its own read errors — an unreadable
// gui-preferences.yaml / pidport / supervisor-intent is not evidence of a
// collision and must not block a legitimate reconcile — while a POSITIVE
// collision is always fatal. Its mirror image,
// api.AssertMCPFrontPortSupervisorOwned, looks for a POSITIVE (the supervisor
// owns this port) and therefore fails closed on the same read errors. Both
// run; they are not redundant, and they cannot be collapsed because their
// error polarity is opposite.
func assertMCPFrontPortNotForeignOwned(a *api.API, port int) error {
	if raw, err := a.SettingsGet("gui_server.port"); err == nil {
		if n, cerr := strconv.Atoi(strings.TrimSpace(raw)); cerr == nil && n == port {
			return fmt.Errorf("mcp_front.port %d is the GUI's own gui_server.port; the `mcphub route` front daemon could never bind it, and the liveness probe would be satisfied by the GUI itself — leaving every reconciled client on an endpoint that dies with the GUI. Set mcp_front.port to a free port (`mcphub settings set %s <port>`; default %d) and re-run", port, api.MCPFrontPortSettingKey, api.DefaultMCPFrontPort)
		}
	}
	if pidportPath, err := gui.PidportPathNoCreate(); err == nil {
		if _, boundPort, rerr := gui.ReadPidport(pidportPath); rerr == nil && boundPort == port {
			return fmt.Errorf("mcp_front.port %d is the port the running GUI is bound to right now (per %s); the `mcphub route` front daemon could never bind it, and the liveness probe would be satisfied by the GUI itself. Set mcp_front.port to a free port (`mcphub settings set %s <port>`; default %d) and re-run", port, pidportPath, api.MCPFrontPortSettingKey, api.DefaultMCPFrontPort)
		}
	}
	if intentPath, err := api.DefaultSupervisorIntentPath(); err == nil {
		if intent, rerr := api.ReadSupervisorIntent(intentPath); rerr == nil && intent != nil {
			for _, d := range intent.Daemons {
				if d.Port != port {
					continue
				}
				if strings.TrimPrefix(d.TaskName, `\`) == strings.TrimPrefix(api.BuiltinRouteTaskName, `\`) {
					continue // the built-in route row IS the intended owner
				}
				return fmt.Errorf("mcp_front.port %d is already claimed by supervisor-managed daemon %q (server %q, daemon %q) in %s; the `mcphub route` front daemon could never bind it. Set mcp_front.port to a free port (`mcphub settings set %s <port>`; default %d) and re-run", port, d.TaskName, d.Server, d.Daemon, intentPath, api.MCPFrontPortSettingKey, api.DefaultMCPFrontPort)
			}
		}
	}
	return nil
}
