//go:build windows

package cli

import (
	"context"
	"errors"
	"fmt"
	"time"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/process"
)

// retireCommittedAdoptedSupervisor runs only under the committed repair
// owner's fence and GUI reservation. The caller retains the original topology.
// Its Job observation lacks SYNCHRONIZE; pin a query/wait-only observation of
// the same generation before dispatch. Never resolve another generation.
func retireCommittedAdoptedSupervisor(ctx context.Context, held *upgradeGUIHeldTopology, digest string) (retErr error) {
	if ctx == nil || held == nil || held.Supervisor == nil || !validLowerHexSHA256(digest) || held.SupervisorOwner.PID <= 0 || held.SupervisorOwner.PID != held.Identity.Supervisor.PID || !held.Identity.SupervisorInAnyJob {
		return errors.New("committed adopted supervisor proof unavailable")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	owner := held.SupervisorOwner
	observer, err := process.HoldPIDForObservation(owner.PID)
	if err != nil {
		return fmt.Errorf("hold original adopted supervisor for settlement: %w", err)
	}
	defer func() { retErr = errors.Join(retErr, observer.Close()) }()
	original, ok := observer.(process.HeldOriginalProcessHandleBorrower)
	if !ok {
		return errors.New("original supervisor wait observation unavailable")
	}
	proof := process.PIDIdentityProof{PID: owner.PID, ExecutablePath: held.Identity.Target, StartedAt: owner.StartedAt, StartTolerance: time.Nanosecond}
	if err := observer.VerifyIdentity(proof); err != nil {
		return err
	}
	expected := supervisorExpectation(held.StateDir, held.Identity.Target, digest)
	peer, err := api.ObserveSupervisorProcessIdentityV1(owner.PID)
	if err != nil {
		return err
	}
	occupied, err := api.ReadOccupiedSupervisorLockOwner(held.StateDir)
	if err != nil || occupied != owner {
		return errors.Join(errors.New("original supervisor namespace changed"), err)
	}
	if _, err := observeCreatedSupervisorControl(ctx, expected, owner, peer, func(generation api.SupervisorLockOwner) error {
		return validateCreatedSupervisorNativeControl(ctx, expected, generation)
	}, api.ReadSupervisorLockOwner); err != nil {
		return fmt.Errorf("committed Product supervisor control: %w", err)
	}
	if err := recheckCommittedAdoptedSupervisor(ctx, held); err != nil {
		return err
	}
	if err := observer.VerifyIdentity(proof); err != nil {
		return err
	}

	return settleCommittedAdoptedSupervisor(ctx, func(c context.Context) (bool, error) {
		return api.DialSupervisorIPCExitForPeerFinal(c, expected.StateDir, owner, peer, defaultExitTimeoutMs)
	}, func(c context.Context) error {
		return original.BorrowOriginalProcessHandle(func(handle uintptr) error {
			observed, err := process.WaitRetainedProcessExit(c, handle)
			if err != nil {
				return err
			}
			if !observed.Exited || !observed.ExitCodeAvailable {
				return errors.New("original adopted supervisor exit is unconfirmed")
			}
			return nil
		})
	}, func(c context.Context) error {
		if err := recheckUpgradeGUIAndTrayAbsent(c, held); err != nil {
			return err
		}
		if err := waitGUIRestartNamespaceReleased(c, defaultSupervisorLockReleaseTimeout, held.StateDir); err != nil {
			return fmt.Errorf("release adopted supervisor namespace: %w", err)
		}
		if _, err := observeWindowsProductIntentPorts(c, held.Identity.Target, held.FrozenPorts, true); err != nil {
			return fmt.Errorf("frozen fleet release: %w", err)
		}
		running, _, err := api.SupervisorRunningUnderStateDir(held.StateDir)
		if err != nil || running {
			return errors.Join(errors.New("supervisor namespace reclaimed or uncertain"), err)
		}
		return c.Err()
	})
}

// Cancellation before writing admits no effect. Once a write could have
// entered, receive the original exit and namespace outcome on the existing
// handoff budget, even if the caller cancelled or the acknowledgement was lost.
// Missing acknowledgement or caller cancellation still forbids promotion.
func settleCommittedAdoptedSupervisor(ctx context.Context, exit func(context.Context) (bool, error), wait, released func(context.Context) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	sendCtx, stopSend := context.WithTimeout(ctx, time.Duration(defaultExitTimeoutMs)*time.Millisecond)
	entered, sendErr := exit(sendCtx)
	stopSend()
	if !entered {
		return errors.Join(errors.New("adopted supervisor graceful exit not dispatched"), sendErr, ctx.Err())
	}
	limit, cancel := context.WithTimeout(context.WithoutCancel(ctx), defaultSupervisorLockReleaseTimeout)
	defer cancel()
	if err := wait(limit); err != nil {
		return errors.Join(sendErr, ctx.Err(), fmt.Errorf("original adopted supervisor exit: %w", err))
	}
	releaseErr := released(limit)
	return errors.Join(sendErr, ctx.Err(), releaseErr, limit.Err())
}
