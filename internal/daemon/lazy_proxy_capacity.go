package daemon

import (
	"context"
	"errors"
	"fmt"
	"time"

	"mcp-local-hub/internal/api"
)

var errLazyProxyBackendUnsettled = errors.New("previous lazy proxy backend capacity remains unsettled")

// Admission failures occurred before Materialize and must not be cached as a
// backend failure by the singleflight gate.
type lazyProxyAdmissionRefusal struct{ err error }

func (p *LazyProxy) reserveBackendRuntime(ctx context.Context) (*api.LSPRuntimeWriter, bool, error) {
	base := p.runtimeWriter()
	writer, applied, err := base, false, error(nil)
	if p.reserveRuntimeSlotFn != nil {
		writer, applied, err = p.reserveRuntimeSlotFn(ctx)
	} else {
		// A joining caller waits for the same detached flight instead of
		// entering this method. A distinct winner cannot borrow an old epoch.
		writer, applied, err = base.ReserveMaterializedSlot(ctx, p.cfg.MaterializedHardCap,
			p.cfg.ColdStartConcurrency, nil, materializedSlotPortLiveFn)
	}
	uncertain := !applied && err != nil && writer.HasMaterializedEpoch()
	if !applied && !uncertain {
		if err == nil {
			err = errors.New("lazy proxy backend reservation was not applied")
		}
		return nil, false, err
	}
	p.mu.Lock()
	p.runtimeCharge = &writer
	p.runtimeChargeUncertain = uncertain
	p.runtimeChargeErr = err
	if applied {
		p.startingSince = time.Now().UTC()
		p.lastWrittenLifecycle = ""
	}
	p.mu.Unlock()
	return &writer, applied, err
}

// reconcileUnstartedRuntime is called by the materialization or shutdown
// owner. This candidate was never passed to native creation.
func (p *LazyProxy) reconcileUnstartedRuntime(ctx context.Context, generation uint64) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.endpointGeneration != generation || !p.runtimeChargeUncertain {
		return nil
	}
	if err := p.runtimeCharge.ReconcileUnstartedReservation(ctx); err != nil {
		return errors.Join(p.runtimeChargeErr, err)
	}
	p.clearRuntimeChargeLocked()
	return nil
}

func (p *LazyProxy) runtimeWriterLocked() api.LSPRuntimeWriter {
	if p.runtimeCharge != nil {
		return *p.runtimeCharge
	}
	return p.runtimeWriter()
}

func (p *LazyProxy) backendUnsettled(err error) bool {
	if observer, ok := p.cfg.Lifecycle.(interface{ BackendUnsettled() bool }); ok {
		return observer.BackendUnsettled()
	}
	return err != nil
}

// settleBackendRuntime operates on the writer captured by the backend owner.
// An unproved Stop keeps the charge and prevents a replacement from starting.
func (p *LazyProxy) settleBackendRuntime(charge *api.LSPRuntimeWriter, generation uint64, state string, cause error, unsettled bool) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.runtimeCharge != charge || p.endpointGeneration != generation || p.runtimeChargeUncertain || (charge == nil && p.cfg.ProjectProxy != nil) {
		return nil
	}
	writer := p.runtimeWriterLocked()
	if unsettled {
		if cause == nil {
			cause = p.runtimeChargeErr
			if cause == nil {
				cause = errLazyProxyBackendUnsettled
			}
		}
		writeErr := writer.PutUnsettled(cause.Error())
		p.runtimeChargeErr = errors.Join(cause, writeErr)
		return writeErr
	}
	reason := ""
	if state != api.LifecycleConfigured && cause != nil {
		reason = cause.Error()
	}
	if err := writer.PutLifecycle(state, reason); err != nil &&
		(!errors.Is(err, api.ErrLSPRuntimeStale) || errors.Is(err, api.ErrLockReleaseUnconfirmed)) {
		p.runtimeChargeErr = errors.Join(cause, err)
		return err
	}
	p.clearRuntimeChargeLocked()
	return nil
}

func (p *LazyProxy) clearRuntimeChargeLocked() {
	p.runtimeCharge = nil
	p.runtimeChargeErr = nil
	p.runtimeChargeUncertain = false
	p.startingSince = time.Time{}
	p.lastWrittenLifecycle = ""
}

func (p *LazyProxy) finishStoppedBackend(charge *api.LSPRuntimeWriter, generation uint64, state string, cause, stopErr error) error {
	unsettled := p.backendUnsettled(stopErr)
	if stopErr != nil {
		if cause == nil {
			cause = fmt.Errorf("lifecycle stop: %w", stopErr)
		} else {
			cause = fmt.Errorf("%w: lifecycle stop: %w", cause, stopErr)
		}
	}
	if stopErr != nil || unsettled {
		state = api.LifecycleFailed
	}
	return p.settleBackendRuntime(charge, generation, state, cause, unsettled)
}

func (p *LazyProxy) admitBackendRuntime(ctx context.Context, generation uint64) (*api.LSPRuntimeWriter, error) {
	charge, applied, err := p.reserveBackendRuntime(ctx)
	if err == nil {
		err = ctx.Err()
	}
	if err == nil {
		return charge, nil
	}
	if !applied && charge != nil && !errors.Is(err, api.ErrLockReleaseUnconfirmed) {
		// Recover promptly when the prior lock is released. The original
		// request still fails even if its unstarted reservation is settled.
		if recoveryErr := p.reconcileUnstartedRuntime(context.WithoutCancel(ctx), generation); recoveryErr != nil {
			return nil, recoveryErr
		}
	}
	if applied && p.cfg.ProjectProxy == nil && errors.Is(err, api.ErrLockReleaseUnconfirmed) &&
		ctx.Err() == nil && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
		fmt.Fprintln(daemonDiagWriter(), "warn: lazy_proxy: materialized slot reservation applied; registry lock release unconfirmed; continuing materialization (restart mcphub before another cold start)")
		return charge, nil
	}
	if applied {
		if errors.Is(err, api.ErrLockReleaseUnconfirmed) {
			p.mu.Lock()
			if p.runtimeCharge == charge && p.endpointGeneration == generation {
				p.runtimeChargeErr = err
			}
			p.mu.Unlock()
		} else if releaseErr := p.settleBackendRuntime(charge, generation, api.LifecycleConfigured, err, false); releaseErr != nil {
			// Neither a lost reservation acknowledgement nor cancellation can
			// authorize native creation. Settle the already applied epoch.
			err = errors.Join(err, releaseErr)
		}
	}
	return nil, err
}
