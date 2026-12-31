package workspace

import (
	"context"
	"errors"
	"fmt"
	"time"

	"mcp-local-hub/internal/api"
)

func (r *Reader) readyPorts(ctx context.Context) (endpointPorts, error) {
	rows, err := r.status(ctx)
	if err != nil {
		return endpointPorts{}, endpointObservationError{action: "observe ready Hub endpoints", cause: err}
	}
	var candidates []api.DaemonStatus
	for _, row := range rows {
		if row.IsMaintenance || row.Workspace != "" {
			continue
		}
		if row.Server == buildServer || (row.Server == api.BuiltinRouteServer && row.Daemon == api.BuiltinRouteDaemonName) {
			candidates = append(candidates, row)
		}
	}
	readiness, err := r.hub.AssessReadinessFromStatusRows(ctx, candidates, nil, false, time.Now().UTC())
	if err != nil {
		return endpointPorts{}, endpointObservationError{action: "assess Hub endpoint readiness", cause: err}
	}
	byTask := make(map[string]api.DaemonReadinessV1)
	for _, row := range readiness.Daemons {
		if _, duplicate := byTask[row.TaskName]; duplicate {
			return endpointPorts{}, errors.New("ambiguous Hub endpoint task identity")
		}
		byTask[row.TaskName] = row
	}
	var ports endpointPorts
	for _, row := range candidates {
		observed := byTask[row.TaskName]
		if observed.ServiceState != api.ServiceStateRunning {
			continue
		}
		if row.TaskName == "" || row.Daemon == "" || row.Port != observed.Port ||
			(row.State != "Running" && row.State != "Ready") ||
			(row.Server == api.BuiltinRouteServer && row.TaskName != api.BuiltinRouteTaskName) ||
			row.PID <= 0 || row.PID != observed.PID ||
			row.Server != observed.Server || row.Daemon != observed.Daemon || !ValidPort(row.Port) {
			return endpointPorts{}, fmt.Errorf("inconsistent ready target for %s", row.Server)
		}
		port := &ports.route
		if row.Server == buildServer {
			port = &ports.build
		}
		if *port != 0 {
			return endpointPorts{}, fmt.Errorf("ambiguous ready targets for %s", row.Server)
		}
		*port = row.Port
	}
	if ports.route == 0 {
		return endpointPorts{}, errors.New("no ready Hub LSP router")
	}
	if ports.build == 0 {
		return endpointPorts{}, errors.New("no ready mcp-cbuild daemon")
	}
	if ports.route == ports.build {
		return endpointPorts{}, errors.New("Hub LSP router and mcp-cbuild share one observed port")
	}
	return ports, nil
}

// The transport's diagnostics can carry raw IPC bytes. Keep the causal
// error available to Go callers without putting those bytes on the terminal.
type endpointObservationError struct {
	action string
	cause  error
}

func (e endpointObservationError) Error() string {
	cause := "supervisor observation failed"
	switch {
	case errors.Is(e.cause, context.Canceled):
		cause = "canceled"
	case errors.Is(e.cause, context.DeadlineExceeded):
		cause = "deadline exceeded"
	case errors.Is(e.cause, api.ErrSupervisorIPCUnavailable):
		cause = "supervisor unavailable"
	case errors.Is(e.cause, api.ErrStatusSetupFailure):
		cause = "supervisor state unavailable"
	}
	return e.action + ": " + cause
}

func (e endpointObservationError) Unwrap() error { return e.cause }
