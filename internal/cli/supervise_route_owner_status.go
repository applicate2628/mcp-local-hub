package cli

import (
	"context"
	"errors"

	"mcp-local-hub/internal/api"
)

// routeOwnerLaunch retains the exact canonical descriptor and its V6 source
// binding from launch. It is immutable after publication on the operation.
type routeOwnerLaunch struct {
	descriptor   api.SupervisorDaemon
	sourceDigest string
}

func (r *daemonCreatorRecords) verifyRouteOwnerStatus(ctx context.Context, tracker *DaemonRuntimeTracker,
	checkPeer func(context.Context, *routeAggregateBinding, *DaemonRuntimeTracker) error,
	observeListener func(context.Context, uint16) (uint32, error),
) (api.RouteOwnerStatus, error) {
	var zero api.RouteOwnerStatus
	s := r.routeAggregate
	if !s.ownerScan.TryLock() {
		return zero, errAggregateBusy
	}
	defer s.ownerScan.Unlock()

	r.mu.Lock()
	b := s.binding
	if b == nil || !b.ready || b.operation.routeOwnerLaunch == nil {
		r.mu.Unlock()
		return zero, errAggregateUnavailable
	}
	launch := b.operation.routeOwnerLaunch
	r.mu.Unlock()

	digest, err := bindMCPFrontRouteDescriptor("source", &launch.descriptor)
	if err != nil || digest != launch.sourceDigest {
		return zero, errors.Join(errAggregateUnavailable, err)
	}
	port := uint16(launch.descriptor.Port)
	if err := checkPeer(ctx, b, tracker); err != nil {
		return zero, err
	}
	firstPID, scanErr := observeListener(ctx, port)
	var secondPID uint32
	if scanErr == nil && ctx.Err() == nil {
		secondPID, scanErr = observeListener(ctx, port)
	}
	if err := checkPeer(ctx, b, tracker); err != nil {
		return zero, errors.Join(err, scanErr)
	}
	if scanErr != nil {
		return zero, errors.Join(errAggregateUnavailable, scanErr)
	}

	verdict := api.RouteOwnerUnverified
	if firstPID != 0 && firstPID == secondPID && uint64(firstPID) == uint64(b.originalPID) {
		verdict = api.RouteOwnerVerified
	}
	return api.RouteOwnerStatus{Verdict: verdict, Port: port, Generation: b.generation}, ctx.Err()
}
