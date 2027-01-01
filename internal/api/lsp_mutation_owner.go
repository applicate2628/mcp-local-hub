package api

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
)

// The authenticated preflight runs outside the registry lock. Subsequent
// checks (including undo) only sample the singleton and its birth record.
type lspMutationOwner struct {
	expected *SupervisorLockOwner
	check    func() error
	lost     error // once continuity is unproved, this transaction cannot regain it
}

func (o *lspMutationOwner) verify() error {
	if o == nil {
		return nil
	} // No supervised work in legacy or client-only transactions.
	if o.lost == nil {
		o.lost = o.check()
	}
	return o.lost
}

func (o *lspMutationOwner) reconcile(ctx context.Context, fallback func(context.Context, bool) (ReconcileResponse, error)) (ReconcileResponse, error) {
	if err := o.verify(); err != nil {
		return ReconcileResponse{}, err
	}
	if o != nil && o.expected != nil {
		return dialSupervisorIPCReconcile(ctx, true, nil, nil, o.expected)
	}
	return fallback(ctx, true)
}

func acquireLSPMutationOwner(ctx context.Context) (*lspMutationOwner, error) {
	dir, err := DaemonStateDir()
	if err != nil {
		return nil, err
	}
	read := func() (bool, SupervisorLockOwner, error) {
		running, pid, err := SupervisorRunningUnderStateDir(dir)
		if err != nil || !running {
			return running, SupervisorLockOwner{}, err
		}
		owner, err := ReadSupervisorLockOwner(filepath.Join(dir, "supervisor.lock"))
		if err == nil && (pid <= 0 || pid != owner.PID) {
			err = ErrSupervisorControlGenerationChanged
		}
		return true, owner, err
	}
	return acquireLSPMutationOwnerWith(ctx, read, ProbeSupervisorControlCapabilitiesSnapshot)
}

func acquireLSPMutationOwnerWith(ctx context.Context, read func() (bool, SupervisorLockOwner, error), probe func(context.Context) (SupervisorControlProbe, error)) (*lspMutationOwner, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	online, expected, err := read()
	if err != nil {
		return nil, err
	}
	if online {
		if expected.PID <= 0 || expected.StartedAt == "" {
			return nil, ErrSupervisorControlGenerationChanged
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		snapshot, err := probe(ctx)
		if (err == nil || errors.Is(err, ErrSupervisorCapabilityUnsupported) || errors.Is(err, ErrSupervisorCapabilityIncomplete)) && snapshot.Owner != expected {
			return nil, ErrSupervisorControlGenerationChanged
		}
		if err == nil && !snapshot.Capabilities.LSPRegistrationLease {
			err = ErrSupervisorCapabilityIncomplete
		}
		if errors.Is(err, ErrSupervisorCapabilityUnsupported) || errors.Is(err, ErrSupervisorCapabilityIncomplete) {
			return nil, fmt.Errorf("upgrade and restart the running supervisor before changing LSP registrations: %w", err)
		}
		if err != nil {
			return nil, err
		}
	}
	check := func() error {
		held, current, err := read()
		if err != nil {
			return err
		}
		if held != online || (held && current != expected) {
			return ErrSupervisorControlGenerationChanged
		}
		return nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := check(); err != nil {
		return nil, err
	}
	o := &lspMutationOwner{check: check}
	if online {
		o.expected = &expected
	}
	return o, nil
}

func (t *registrationTransaction) checkLSPMutation() error {
	return t.lspOwner.verify()
}
