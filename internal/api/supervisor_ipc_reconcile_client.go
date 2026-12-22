package api

// Phase A.3 (plan v10 §A.3, 2026-05-20) — IPC client for the `reconcile`
// verb. Mirrors DialSupervisorIPCStatus (supervisor_ipc_status_client.go)
// in shape: read supervisor.lock owner, validate hello-frame handshake,
// send a single IPCRequest, decode the response Body into the typed
// ReconcileResponse, return.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"time"
)

// validateStopBatchEcho rejects an older/enqueue-only supervisor response and
// any response that is not for this exact ordered transaction.  Success is
// impossible without one same-order settlement per target.
func validateStopBatchEcho(command StopBatchCommandV1, result *StopBatchResultV1) error {
	if result == nil {
		return errors.New("supervisor stop_batch capability unsupported: response missing stop_batch")
	}
	if command.ProtocolVersion != 1 || result.ProtocolVersion != command.ProtocolVersion || result.BatchID != command.BatchID {
		return errors.New("supervisor stop_batch response does not echo protocol_version and batch_id")
	}
	if !reflect.DeepEqual(result.Targets, command.Targets) {
		return errors.New("supervisor stop_batch response targets do not exactly echo request order")
	}
	if result.IntentGeneration != command.IntentGeneration || !reflect.DeepEqual(result.SupervisorIntent, command.SupervisorIntent) || !reflect.DeepEqual(result.UnifiedStops, command.UnifiedStops) {
		return errors.New("supervisor stop_batch response does not exactly echo authoritative intent snapshot")
	}
	if len(result.Settlements) != len(command.Targets) {
		return errors.New("supervisor stop_batch response settlement count does not match request")
	}
	for i, target := range command.Targets {
		if result.Settlements[i].TaskName != target.TaskName {
			return fmt.Errorf("supervisor stop_batch response settlement %d does not match target order", i)
		}
	}
	return nil
}

// DefaultReconcileTimeout is the operator-facing default deadline for
// `mcphub reconcile`. Plan §A.3 acceptance criterion: "returns within
// 30s OR explicit timeout error". The supervisor handler itself does
// not have a long-running phase (one scheduler.List call + a fixed
// number of EvIntentUpdate Posts onto a buffered channel), so 30s is
// a generous bound that still leaves the operator a clear bailout on
// a hung supervisor.
const DefaultReconcileTimeout = 30 * time.Second

// DefaultTargetedReconcileTimeout covers first bind and the control-plane
// response margin once the target runtime has been prepared.
const DefaultTargetedReconcileTimeout = time.Duration(serenaStartupBindDeadlineSeconds)*time.Second + DefaultReconcileTimeout

// TargetedReconcileTimeout includes preparation and cleanup when Apply can
// install a missing Serena runtime before settling the target.
func TargetedReconcileTimeout(apply bool) time.Duration {
	if !apply {
		return DefaultTargetedReconcileTimeout
	}
	preparation := DefaultSerenaPreparationPolicy()
	return preparation.WorkLimit + preparation.CleanupLimit + DefaultTargetedReconcileTimeout
}

// DialSupervisorIPCReconcile sends a reconcile request to the running
// supervisor and decodes the response. When apply is true the
// supervisor posts EvIntentUpdate per drift entry; when false the
// request is dry-run.
//
// The caller may supply ctx with a deadline to override the default
// 30s timeout. A nil ctx falls back to context.Background() +
// DefaultReconcileTimeout.
//
// Errors returned:
//   - ErrSupervisorIPCUnavailable wrapped — supervisor.lock.owner.json
//     missing or pipe/socket does not accept the dial. The CLI maps
//     this to an actionable "supervisor not running" message.
//   - wire / handshake / version / decode errors propagated verbatim
//     so operators see the precise failure cause in stderr.
func DialSupervisorIPCReconcile(ctx context.Context, apply bool) (ReconcileResponse, error) {
	return dialSupervisorIPCReconcile(ctx, apply, nil, nil)
}

// DialSupervisorIPCReconcileTarget requests controller-owned settlement for
// one exact workspace generation. The existing DialSupervisorIPCReconcile
// entry point deliberately omits the additive target and retains its original
// wire shape.
func DialSupervisorIPCReconcileTarget(ctx context.Context, apply bool, target ReconcileTarget) (ReconcileResponse, error) {
	return dialSupervisorIPCReconcile(ctx, apply, &target, nil)
}

// DialSupervisorIPCStopBatch runs the versioned terminal-stop transaction and
// refuses any supervisor that cannot echo the exact command and settlements.
func DialSupervisorIPCStopBatch(ctx context.Context, command StopBatchCommandV1) (StopBatchResultV1, error) {
	return dialSupervisorIPCStopBatchExpected(ctx, command, nil)
}

func DialSupervisorIPCStopBatchExpected(ctx context.Context, command StopBatchCommandV1, expected SupervisorLockOwner) (StopBatchResultV1, error) {
	if expected.PID <= 0 || expected.StartedAt == "" {
		return StopBatchResultV1{}, ErrSupervisorControlGenerationChanged
	}
	return dialSupervisorIPCStopBatchExpected(ctx, command, &expected)
}

func dialSupervisorIPCStopBatchExpected(ctx context.Context, command StopBatchCommandV1, expected *SupervisorLockOwner) (StopBatchResultV1, error) {
	if command.ProtocolVersion != 1 || command.BatchID == "" || len(command.Targets) == 0 || command.IntentGeneration == 0 || command.SupervisorIntent == nil || command.UnifiedStops == nil {
		return StopBatchResultV1{}, errors.New("supervisor stop_batch: invalid v1 command")
	}
	response, err := dialSupervisorIPCReconcile(ctx, true, nil, &command, expected)
	if err != nil {
		return StopBatchResultV1{}, err
	}
	if err := validateStopBatchEcho(command, response.StopBatch); err != nil {
		return StopBatchResultV1{}, err
	}
	return *response.StopBatch, nil
}

func dialSupervisorIPCReconcile(ctx context.Context, apply bool, target *ReconcileTarget, stopBatch *StopBatchCommandV1, expected ...*SupervisorLockOwner) (ReconcileResponse, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		timeout := DefaultReconcileTimeout
		if target != nil {
			timeout = TargetedReconcileTimeout(apply)
		}
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	stateDir, err := stateDirForIntegrationOperation(ctx)
	if err != nil {
		return ReconcileResponse{}, fmt.Errorf("supervisor IPC reconcile: resolve state dir: %w", err)
	}
	return dialSupervisorIPCReconcileFromStateDirWithTargets(ctx, stateDir, apply, target, stopBatch, expected...)
}

// dialSupervisorIPCReconcileFromStateDir is the state-dir-injected
// inner helper so tests can target a temp directory. Production
// callers go through DialSupervisorIPCReconcile.
func dialSupervisorIPCReconcileFromStateDir(ctx context.Context, stateDir string, apply bool) (ReconcileResponse, error) {
	return dialSupervisorIPCReconcileFromStateDirWithTargets(ctx, stateDir, apply, nil, nil)
}

func dialSupervisorIPCReconcileFromStateDirWithTarget(ctx context.Context, stateDir string, apply bool, target *ReconcileTarget) (ReconcileResponse, error) {
	return dialSupervisorIPCReconcileFromStateDirWithTargets(ctx, stateDir, apply, target, nil)
}

func dialSupervisorIPCReconcileFromStateDirWithTargets(ctx context.Context, stateDir string, apply bool, target *ReconcileTarget, stopBatch *StopBatchCommandV1, expected ...*SupervisorLockOwner) (out ReconcileResponse, resultErr error) {
	lockPath := filepath.Join(stateDir, "supervisor.lock")
	owner, err := ReadSupervisorLockOwner(lockPath)
	if err != nil {
		if os.IsNotExist(err) {
			return ReconcileResponse{}, fmt.Errorf("supervisor IPC reconcile: supervisor.lock.owner.json not found at %s.owner.json: %w: %w",
				lockPath, ErrSupervisorIPCUnavailable, err)
		}
		return ReconcileResponse{}, fmt.Errorf("supervisor IPC reconcile: read %s.owner.json: %w", lockPath, err)
	}
	var bound *SupervisorLockOwner
	if len(expected) > 1 {
		return ReconcileResponse{}, ErrSupervisorControlGenerationChanged
	}
	if len(expected) == 1 {
		bound = expected[0]
	}
	if bound != nil && owner != *bound {
		return ReconcileResponse{}, ErrSupervisorControlGenerationChanged
	}
	address := SupervisorIPCAddress(stateDir)
	conn, err := dialSupervisorIPC(ctx, address)
	if err != nil {
		if os.IsNotExist(err) {
			return ReconcileResponse{}, fmt.Errorf("supervisor IPC reconcile: dial %s: %w: %w", address, ErrSupervisorIPCUnavailable, err)
		}
		return ReconcileResponse{}, fmt.Errorf("supervisor IPC reconcile: dial %s: %w", address, err)
	}
	defer func() {
		closeErr := conn.Close()
		resultErr = errors.Join(resultErr, closeErr)

	}()
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}

	if err := validateSupervisorIPCHello(conn, owner); err != nil {
		return ReconcileResponse{}, fmt.Errorf("supervisor IPC reconcile: %w", err)
	}
	args := map[string]any{
		"apply": apply,
	}
	if target != nil {
		args["settle_target"] = *target
	}
	if stopBatch != nil {
		args["stop_batch"] = *stopBatch
	}
	req := IPCRequest{
		Version: 1,
		ID:      time.Now().UnixNano(),
		Cmd:     "reconcile",
		Args:    args,
	}
	if bound != nil {
		// The HELLO was checked against this expected generation on this very
		// connection. Recheck its durable owner immediately before send; never
		// authenticate on one connection then signal through a replacement.
		current, err := ReadSupervisorLockOwner(lockPath)
		if err != nil {
			return ReconcileResponse{}, err
		}
		if current != *bound {
			return ReconcileResponse{}, ErrSupervisorControlGenerationChanged
		}
	}
	if err := writeSupervisorIPCRequest(conn, req); err != nil {
		return ReconcileResponse{}, fmt.Errorf("supervisor IPC reconcile: send request: %w", err)
	}
	resp, err := readSupervisorIPCResponse(conn)
	if err != nil {
		// Ctx-deadline expiry surfaces here as a wrapped i/o timeout
		// because the connection deadline was bound from ctx above.
		// Wrap ctx.Err() so callers can use errors.Is(err, context.DeadlineExceeded).
		if ctxErr := ctx.Err(); errors.Is(ctxErr, context.DeadlineExceeded) {
			return ReconcileResponse{}, fmt.Errorf("supervisor IPC reconcile: %w: %w", ctxErr, err)
		}
		return ReconcileResponse{}, fmt.Errorf("supervisor IPC reconcile: read response: %w", err)
	}
	if resp.ID != req.ID {
		return ReconcileResponse{}, fmt.Errorf("supervisor IPC reconcile: response id mismatch: got %d want %d", resp.ID, req.ID)
	}
	var responseErr error
	if resp.Error != nil {
		responseErr = fmt.Errorf("supervisor IPC reconcile: %s: %s", resp.Error.Code, resp.Error.Message)
	} else if !resp.OK {
		responseErr = fmt.Errorf("supervisor IPC reconcile: non-OK response without error")
	}
	// Correlation and HELLO have already been received. Decode any available
	// typed result independently of remote failure; later errors never erase it.
	if len(resp.Result) == 0 || bytes.Equal(bytes.TrimSpace(resp.Result), []byte("null")) {
		return out, errors.Join(responseErr, fmt.Errorf("supervisor IPC reconcile: empty result body"))
	}
	if decodeErr := json.Unmarshal(resp.Result, &out); decodeErr != nil {
		return out, errors.Join(responseErr, fmt.Errorf("supervisor IPC reconcile: decode result: %w", decodeErr))
	}
	return out, responseErr
}
