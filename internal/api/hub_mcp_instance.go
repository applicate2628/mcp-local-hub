// hub_mcp_instance.go — Phase 2 Task 2.3 (G4 unified hub MCP).
//
// Persistent hub instance id + endpoint state file
// (<state-dir>/hub-mcp.endpoint.json). The instance_id is generated
// ONCE on first start (when the endpoint file is created) and
// persisted across hub restarts. Operators only re-install client
// configs on explicit rotation events:
//
//   - Token compromise → `mcphub hub-mcp regenerate-token --client X`
//     (Phase 5 CLI; rotates one client's token without touching
//     instance_id).
//   - Instance compromise → `mcphub hub-mcp regenerate-instance-id`
//     (Phase 5 CLI; invalidates ALL existing clients in one shot via
//     RotateHubInstanceID below).
//
// The auth gate (Phase 4 HTTP handler) still rejects requests carrying
// a mismatched X-Mcphub-Instance-Id, but the routine restart path
// doesn't require operator action because the instance_id survives the
// restart. This resolves the v2 contradiction between "install once"
// and "every restart needs reinstall" (codex r3 security F-S1 closure).
//
// `--reset-port` (ResetHubPort) clears Port WITHOUT touching
// instance_id. The recovery workflow for a pre-bind credential-leak
// is `--reset-port` + `regenerate-token` + `regenerate-instance-id`
// + `mcphub install --reconcile-hub-mode` per the spec's burn-down
// sequence. The closing `--reconcile-hub-mode` step is load-bearing:
// it rewrites every gated client's endpoint to the new InstanceID AND
// clears the durable `reconcile_pending` marker a rotation sets (see
// ClearHubReconcilePendingLocked); ending on a per-client
// `mcphub install <client>` instead would leave `reconcile_pending`
// true forever and the needs-reconcile badge stuck on.
//
// State-mutating paths serialize on hub-mcp.lock via acquireHubMcpLock.
//
// Spec: §"Hub instance ID — persistent across restarts".
// Plan: Task 2.3.

package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"
)

// ErrHubPortResetBlocked means the reset was intentionally skipped because a
// fresh dependency probe could not prove that clearing the port is safe.
var ErrHubPortResetBlocked = errors.New("hub port reset blocked by dependencies")

// ErrHubEndpointRouteWitnessPresent means the endpoint is reserved for a Route
// qualification transaction and a legacy operation cannot mutate it.
var ErrHubEndpointRouteWitnessPresent = errors.New("hub endpoint carries a route qualification witness; legacy mutation refused")

// HubEndpointFieldDecodeError identifies the typed decode failure of an
// unwitnessed JSON object. Gate-OFF restore can proceed without using the
// ordinary endpoint fields and reports this error after restoring clients.
type HubEndpointFieldDecodeError struct {
	cause error
}

func (e *HubEndpointFieldDecodeError) Error() string { return e.cause.Error() }
func (e *HubEndpointFieldDecodeError) Unwrap() error { return e.cause }

// HubEndpoint is the on-disk shape of hub-mcp.endpoint.json. Persistent
// across restarts; rotated only by explicit RotateHubInstanceID. Port
// rotates only via ResetHubPort (or via callers passing a new
// ephemeralPort to EnsureHubEndpoint after a listener allocation).
//
// StartedAt is an RFC3339Nano UTC timestamp written on every Ensure /
// Rotate call — it records when the CURRENT hub process started,
// independent of when the file was first created. The instance_id is
// the long-lived identity; StartedAt is operational metadata for
// `mcphub hub-mcp status`.
type HubEndpoint struct {
	Port             int    `json:"port"`
	InstanceID       string `json:"instance_id"`
	PID              int    `json:"pid"`
	StartedAt        string `json:"started_at"` // RFC3339Nano UTC
	ReconcilePending bool   `json:"reconcile_pending,omitempty"`
}

// EnsureHubEndpoint loads or generates hub-mcp.endpoint.json under
// hub-mcp.lock. Returns the post-write struct.
//
// Caller convention:
//   - ephemeralPort=0 means "preserve the loaded Port (or leave at 0
//     if there isn't one yet)". Useful on the very first call before
//     the listener has bound, or after ResetHubPort cleared Port.
//   - ephemeralPort>0 means "overwrite Port with this value". Callers
//     pass listener.Addr().(*net.TCPAddr).Port AFTER the OS assigned
//     a port for an ephemeral bind.
//
// PID is always overwritten (the current process owns the file). The
// instance_id is generated only when the loaded record is empty (first
// start). Existing records preserve instance_id across every call.
func EnsureHubEndpoint(ephemeralPort, pid int) (HubEndpoint, error) {
	lk, err := acquireHubMcpLock()
	if err != nil {
		return HubEndpoint{}, err
	}
	defer func() { _ = lk.Unlock() }()
	ep, missing, err := LoadHubEndpointForLegacyMutationLocked()
	if err != nil && !missing {
		return HubEndpoint{}, err
	}
	return persistEnsuredHubEndpointLocked(ep, missing, ephemeralPort, pid)
}

// persistEnsuredHubEndpointLocked uses the endpoint admitted under the same
// hub-mcp.lock acquisition. The caller must hold the lock until persistence.
func persistEnsuredHubEndpointLocked(ep HubEndpoint, missing bool, ephemeralPort, pid int) (HubEndpoint, error) {
	if missing {
		// First-start path: file didn't exist; generate a fresh
		// instance_id and write a new endpoint record.
		fresh, gerr := generateHexToken()
		if gerr != nil {
			return HubEndpoint{}, gerr
		}
		ep.InstanceID = fresh
	} else if ep.InstanceID == "" {
		// Codex bot r4 P2 closure: file loaded successfully but
		// JSON is valid + InstanceID is blank → semantic corruption.
		// Earlier code path treated this as first-start and silently
		// rotated the identity, invalidating every installed client.
		// Refuse and surface — operator must investigate via
		// `mcphub hub-mcp regenerate-instance-id` (explicit rotation)
		// or restore the file from a backup.
		return HubEndpoint{}, fmt.Errorf("hub-mcp endpoint corruption: instance_id is empty in %s (use `mcphub hub-mcp regenerate-instance-id` to explicitly rotate, or restore the file)", hubMcpEndpointFileLeaf)
	}
	if ephemeralPort > 0 {
		ep.Port = ephemeralPort
	}
	ep.PID = pid
	ep.StartedAt = time.Now().UTC().Format(time.RFC3339Nano)

	payload, perr := json.Marshal(ep)
	if perr != nil {
		return HubEndpoint{}, fmt.Errorf("marshal hub-mcp endpoint: %w", perr)
	}
	if werr := writeHubMcpStateFile(hubMcpEndpointFileLeaf, payload); werr != nil {
		return HubEndpoint{}, werr
	}
	return ep, nil
}

// LoadHubEndpoint reads <state-dir>/hub-mcp.endpoint.json WITHOUT
// mutating or generating. Used by `mcphub hub-mcp status` and the
// install reconciler (Phase 5). Returns an error if the file is
// absent OR fails the load-time DACL/owner/mode gate.
//
// LoadHubEndpoint does NOT acquire hub-mcp.lock. Callers that need
// strict read-modify-write semantics should call EnsureHubEndpoint
// (which holds the lock internally). For status / inspection it's
// safe to read without the lock; the worst case is a torn read across
// an atomic rename, and the unmarshal would surface that as a parse
// error which the CLI can report.
func LoadHubEndpoint() (HubEndpoint, error) {
	ep, _, err := readHubEndpointRecordLocked(nil)
	return ep, err
}

// readHubEndpointRecordLocked reads the endpoint once through the secure
// state-file owner. Mutation callers must hold hub-mcp.lock across the read
// and subsequent effects. Raw bytes are available even on a decoding error.
func readHubEndpointRecordLocked(selected *HubReconcileEndpoint) (HubEndpoint, []byte, error) {
	var stamp *stateCacheStamp
	if selected != nil {
		stamp = &selected.stamp
	}
	raw, err := readHubMcpStateFileWithIdentity(hubMcpEndpointFileLeaf, stamp)
	if err != nil {
		return HubEndpoint{}, nil, err
	}
	var ep HubEndpoint
	if err := json.Unmarshal(raw, &ep); err != nil {
		return HubEndpoint{}, raw, fmt.Errorf("hub-mcp.endpoint.json corrupt: %w", err)
	}
	if selected != nil {
		selected.endpoint, selected.raw = ep, raw
	}
	return ep, raw, nil
}

// HubReconcileEndpoint binds an ordinary endpoint to the exact file and
// contents read while holding hub-mcp.lock. It grants no Route authority.
type HubReconcileEndpoint struct {
	endpoint HubEndpoint
	raw      []byte
	stamp    stateCacheStamp
}

func (s HubReconcileEndpoint) Endpoint() HubEndpoint { return s.endpoint }

// SelectHubReconcileEndpointLocked keeps legacy witness refusal and records
// the preimage for the final acknowledgement under the same Hub lock.
func SelectHubReconcileEndpointLocked() (selected HubReconcileEndpoint, missing bool, err error) {
	_, missing, err = loadLegacyHubEndpointLocked(&selected)
	if err != nil {
		selected = HubReconcileEndpoint{}
	}
	return
}

func (s HubReconcileEndpoint) verifyCurrentLocked() error {
	current, missing, err := SelectHubReconcileEndpointLocked()
	if err != nil {
		return err
	}
	if missing || !s.stamp.matches(current.stamp) || !bytes.Equal(s.raw, current.raw) {
		return errors.New("hub endpoint changed during reconciliation")
	}
	return nil
}

// LoadHubEndpointForLegacyMutationLocked admits a legacy operation against the
// current endpoint. Hold hub-mcp.lock from this read through all effects.
// Missing is true only for a genuine missing-file error.
func LoadHubEndpointForLegacyMutationLocked() (ep HubEndpoint, missing bool, err error) {
	return loadLegacyHubEndpointLocked(nil)
}

func loadLegacyHubEndpointLocked(selected *HubReconcileEndpoint) (ep HubEndpoint, missing bool, err error) {
	ep, witnessed, missing, err := inspectLegacyHubEndpointLocked(selected)
	if witnessed {
		return HubEndpoint{}, false, ErrHubEndpointRouteWitnessPresent
	}
	return ep, missing, err
}

// inspectLegacyHubEndpointLocked separates object shape, witness presence and
// ordinary fields using one securely read record. The caller holds hub-mcp.lock.
func inspectLegacyHubEndpointLocked(selected *HubReconcileEndpoint) (ep HubEndpoint, witnessed, missing bool, err error) {
	ep, raw, err := readHubEndpointRecordLocked(selected)
	if raw == nil {
		return ep, false, isMissingEndpointErr(err), err
	}

	var fields map[string]json.RawMessage
	if shapeErr := json.Unmarshal(raw, &fields); shapeErr != nil {
		return HubEndpoint{}, false, false, fmt.Errorf("hub-mcp.endpoint.json must be a JSON object: %w", shapeErr)
	}
	if fields == nil {
		return HubEndpoint{}, false, false, errors.New("hub-mcp.endpoint.json must be a JSON object")
	}

	// Presence blocks legacy mutation regardless of the witness value.
	if _, witnessed := fields["route_qualification_transaction_id"]; witnessed {
		return ep, true, false, err
	}
	if err != nil {
		return ep, false, false, &HubEndpointFieldDecodeError{cause: err}
	}
	return ep, false, false, nil
}

// RotateHubInstanceID generates a fresh instance_id and rewrites the
// endpoint file under hub-mcp.lock. Triggered by
// `mcphub hub-mcp regenerate-instance-id` (Phase 5). Every client
// whose stored instance_id no longer matches gets 401 from the next
// bind and must be re-installed.
//
// PID is overwritten with the current process PID; StartedAt is
// refreshed to the rotate moment so `mcphub hub-mcp status` shows
// the burn-down timestamp.
func RotateHubInstanceID() (HubEndpoint, error) {
	lk, err := acquireHubMcpLock()
	if err != nil {
		return HubEndpoint{}, err
	}
	defer func() { _ = lk.Unlock() }()
	return rotateHubInstanceIDLocked(context.Background())
}

// RotateHubInstanceIDContext is the context-aware rotation path for long-lived
// GUI work. It uses the cancellable hub-mcp.lock acquisition and rechecks ctx
// immediately before the endpoint write, so shutdown cannot resume a rotation
// that was waiting behind another process's lock.
func RotateHubInstanceIDContext(ctx context.Context) (HubEndpoint, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	lk, err := acquireHubMcpLockContext(ctx)
	if err != nil {
		return HubEndpoint{}, err
	}
	defer func() { _ = lk.Unlock() }()
	return rotateHubInstanceIDLocked(ctx)
}

func rotateHubInstanceIDLocked(ctx context.Context) (HubEndpoint, error) {
	if err := ctx.Err(); err != nil {
		return HubEndpoint{}, fmt.Errorf("rotate hub InstanceID: %w", err)
	}
	ep, missing, err := LoadHubEndpointForLegacyMutationLocked()
	if err != nil && !missing {
		return HubEndpoint{}, err
	}
	fresh, gerr := generateHexToken()
	if gerr != nil {
		return HubEndpoint{}, gerr
	}
	ep.InstanceID = fresh
	ep.StartedAt = time.Now().UTC().Format(time.RFC3339Nano)
	// InstanceID and the durable reconcile requirement share one endpoint-record
	// write, so a shutdown immediately after persistence cannot lose the operator
	// signal while leaving clients on the old identity.
	ep.ReconcilePending = true
	// PID refresh on rotate (codex bot r2 P2 closure): rotation is
	// typically invoked from the `mcphub hub-mcp regenerate-instance-id`
	// CLI process, which has a DIFFERENT PID from the running hub
	// daemon. Leaving the stale daemon PID (or zero on first-write
	// rotation) in the endpoint file gives status readers incorrect
	// ownership metadata. Set PID to the calling process so subsequent
	// `mcphub hub-mcp status` reflects who-rotated-last.
	ep.PID = os.Getpid()

	payload, perr := json.Marshal(ep)
	if perr != nil {
		return HubEndpoint{}, fmt.Errorf("marshal rotated hub-mcp endpoint: %w", perr)
	}
	if err := ctx.Err(); err != nil {
		return HubEndpoint{}, fmt.Errorf("rotate hub InstanceID: %w", err)
	}
	if werr := writeHubMcpStateFile(hubMcpEndpointFileLeaf, payload); werr != nil {
		return HubEndpoint{}, werr
	}
	return ep, nil
}

// ClearHubReconcilePendingLocked clears the durable client-reconcile marker in
// hub-mcp.endpoint.json. The caller MUST already hold hub-mcp.lock; the install
// reconciler keeps that lock from its endpoint/token snapshot through client
// config application and this final acknowledgement, preventing a concurrent
// rotation from being cleared by an older reconcile transaction.
//
// A missing endpoint is a no-op: gate-OFF reconcile is valid on a first-run
// system where no hub endpoint has ever been created.
func ClearHubReconcilePendingLocked() error {
	ep, witnessed, missing, err := inspectLegacyHubEndpointLocked(nil)
	if missing || (err == nil && !ep.ReconcilePending) {
		return nil
	}
	if witnessed {
		err = ErrHubEndpointRouteWitnessPresent
	}
	if err != nil {
		return fmt.Errorf("clear hub reconcile pending: %w", err)
	}
	return clearPendingHubEndpoint(ep)
}

func (s HubReconcileEndpoint) acknowledgeLocked() error {
	if err := s.verifyCurrentLocked(); err != nil {
		return fmt.Errorf("clear hub reconcile pending: %w", err)
	}
	return clearPendingHubEndpoint(s.endpoint)
}

func clearPendingHubEndpoint(ep HubEndpoint) error {
	ep.ReconcilePending = false
	payload, err := json.Marshal(ep)
	if err != nil {
		return fmt.Errorf("marshal hub endpoint after reconcile: %w", err)
	}
	if err := writeHubMcpStateFile(hubMcpEndpointFileLeaf, payload); err != nil {
		return fmt.Errorf("clear hub reconcile pending: %w", err)
	}
	return nil
}

// ResetHubPort is the blocking wrapper for short CLI flows. Threads
// context.Background() through to ResetHubPortContext.
func ResetHubPort() error {
	return ResetHubPortContext(context.Background())
}

// ResetHubPortContext clears the persisted Port (sets it to 0) without
// touching InstanceID. Triggered by `mcphub gui --reset-port` (Phase 5
// CLI) and by the hub-listener rollback path (internal/gui/hub_listener.go)
// when post-bind setup fails. The next listener-factory call will pass
// ephemeralPort=0 to the OS, get a fresh allocation, then call
// EnsureHubEndpoint with the new port to record it.
//
// Holds hub-mcp.lock across the fresh dependency probe and read-modify-write so
// a concurrent group commit cannot land between the safety decision and the
// port mutation, and EnsureHubEndpoint cannot overwrite the cleared Port.
//
// codex bot phase4 r12 P1 closure on PR #158: the lock acquisition is
// bounded by ctx so the rollback path inside startHubMcpListener does
// not block past Server.Start's shutdown budget when a sibling
// process is holding hub-mcp.lock. CLI callers can pass
// context.Background() — they tolerate blocking — but
// listener-rollback callers MUST pass the Start ctx so the goroutine
// unwinds promptly on ctx cancellation.
func ResetHubPortContext(ctx context.Context) error {
	lk, err := acquireHubMcpLockContext(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = lk.Unlock() }()

	ep, _, err := LoadHubEndpointForLegacyMutationLocked()
	if err != nil {
		// If the file doesn't exist, there's nothing to reset. Return
		// the underlying error so the CLI can surface "hub has not
		// run yet" if appropriate.
		return err
	}
	deps := ProbeHubPortDependencies()
	if deps.State != DependencyStateClear {
		return fmt.Errorf("%w: state=%d", ErrHubPortResetBlocked, deps.State)
	}
	// Port-only mutation (codex bot r2 P2 closure): do NOT rewrite
	// StartedAt or PID. ResetHubPort runs from the `mcphub gui
	// --reset-port` CLI; the hub process (if any) is unchanged, so
	// the on-disk StartedAt should still reflect when the daemon
	// actually started. Status readers + restart-detection logic that
	// keys off StartedAt would otherwise see a spurious "fresh hub"
	// signal every time an operator resets the port.
	ep.Port = 0

	payload, perr := json.Marshal(ep)
	if perr != nil {
		return fmt.Errorf("marshal hub-mcp endpoint on reset: %w", perr)
	}
	return writeHubMcpStateFile(hubMcpEndpointFileLeaf, payload)
}

// generateHexToken returns a 64-lower-hex string from crypto/rand 32
// bytes. Shared by EnsureHubEndpoint (instance_id), RotateHubInstanceID,
// and EnsureHubTokens (per-client tokens, Task 2.4). One place to
// audit randomness sourcing.
func generateHexToken() (string, error) {
	var buf [32]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", fmt.Errorf("crypto/rand: %w", err)
	}
	return hex.EncodeToString(buf[:]), nil
}

// isMissingEndpointErr decides whether a load failure is "the file
// hasn't been written yet" (acceptable; EnsureHubEndpoint generates a
// fresh record) versus "the file exists but is corrupt or has bad
// DACL" (refuse to silently regenerate per spec §"Bind ordering"
// step 4).
//
// Routing through isHubMcpStateMissingErr keeps the POSIX
// (os.ErrNotExist) + Windows (NTStatus / Win32 errno) detection logic
// in one place — see hub_mcp_state_{posix,windows}.go.
func isMissingEndpointErr(err error) bool {
	return isHubMcpStateMissingErr(err)
}
