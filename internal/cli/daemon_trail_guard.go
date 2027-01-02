package cli

import (
	"context"
	"errors"
	"time"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/config"
	"mcp-local-hub/internal/daemon"
)

func startManagedTrailDaemon(component context.Context, server, daemonName string, spec *config.DaemonSpec, source *api.ManifestSourceObservation, host *daemon.StdioHost) error {
	prepared, err := host.PreparedLaunch()
	if err != nil {
		return err
	}
	// The observed manifest supplied the explicit bound. Omission uses the
	// ordinary global default without resolving a second manifest selection.
	deadline := api.EffectiveStartupBindDeadlineSeconds(api.SupervisorDaemon{StartupBindDeadlineSeconds: spec.StartupBindDeadlineSeconds})
	guard, cancel := context.WithTimeout(component, time.Duration(deadline)*time.Second)
	defer cancel()

	started := false
	err = api.NewAPI().GuardProjectServiceRuntimeStart(guard, component, server, daemonName, source, prepared, func() error {
		startErr := host.StartPrepared()
		started = startErr == nil
		return startErr
	})
	if err != nil && started {
		return errors.Join(err, host.Stop())
	}
	if err == nil && !started {
		return api.ErrTrailRuntimeStartUnavailable
	}
	return err
}
