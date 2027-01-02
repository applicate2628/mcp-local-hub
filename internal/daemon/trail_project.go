package daemon

import (
	"context"
	"errors"
	"path/filepath"
	"runtime"
	"time"

	"mcp-local-hub/internal/api"
)

const (
	trailTrackingOptOutKey   = "DO_NOT_TRACK"
	trailTrackingOptOutValue = "1"
)

// NewPreparedTrailProjectHost applies the managed Trail privacy policy before
// the stdio owner captures an execution profile. Trail uses this child-only
// opt-out for both telemetry and update checks.
func NewPreparedTrailProjectHost(ctx context.Context, inputs StdioLaunchInputs) (*StdioHost, error) {
	inputs.Config = cloneStdioLaunchConfig(inputs.Config)
	if inputs.Config.Env == nil {
		inputs.Config.Env = make(map[string]string)
	}
	key := envKeyNorm(trailTrackingOptOutKey)
	for name := range inputs.Config.Env {
		if envKeyNorm(name) == key {
			delete(inputs.Config.Env, name)
		}
	}
	inputs.Config.UnsetEnv = append(inputs.Config.UnsetEnv, trailTrackingOptOutKey)
	inputs.Config.Env[trailTrackingOptOutKey] = trailTrackingOptOutValue
	return NewPreparedStdioHost(ctx, inputs)
}

func trailProjectTrackingOptedOut(launch api.ProjectServicePreparedLaunch) bool {
	present, exact := launch.EnvironmentValueMatches(trailTrackingOptOutKey, trailTrackingOptOutValue)
	return present && exact
}

// TrailProjectStdioConfig consumes a prepared Trail launch from the provider
// owner. Prepare uses NewPreparedTrailProjectHost. GuardStart validates that
// same preparation and invokes start synchronously, at most once and only
// after successful qualification.
type TrailProjectStdioConfig struct {
	Workspace        string
	Selector         string
	Prepare          func(component context.Context) (*StdioHost, error)
	GuardStart       func(operation, component context.Context, launch api.ProjectServicePreparedLaunch, start func() error) error
	HandshakeTimeout time.Duration
}

type trailProjectStdio struct {
	stdioBackend
	component context.Context
	cfg       TrailProjectStdioConfig
}

// NewTrailProjectStdio creates an idle backend lifecycle. Only a caller that
// owns a qualified prepared launch and an operation admission can mount it.
func NewTrailProjectStdio(component context.Context, cfg TrailProjectStdioConfig) (BackendLifecycle, error) {
	if runtime.GOOS != "windows" || component == nil || component.Done() == nil ||
		projectBackendStartFrom(component) != nil ||
		cfg.Prepare == nil || cfg.GuardStart == nil || !filepath.IsAbs(cfg.Workspace) ||
		filepath.Clean(cfg.Workspace) != cfg.Workspace || cfg.Selector == "" {
		return nil, errors.New("Trail project requires an original Windows lifecycle and qualified project launch inputs")
	}
	if err := component.Err(); err != nil {
		return nil, err
	}
	return &trailProjectStdio{component: component, cfg: cfg}, nil
}

func (*trailProjectStdio) Kind() string { return "trail" }

func (b *trailProjectStdio) Materialize(ctx context.Context) (MCPEndpoint, error) {
	if ctx == nil || projectBackendStartFrom(ctx) != nil {
		return nil, errors.New("Trail project requires its own operation context")
	}
	if err := errors.Join(ctx.Err(), b.component.Err()); err != nil {
		return nil, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if endpoint, err := b.cachedEndpointLocked(ctx); endpoint != nil || err != nil {
		if err == nil {
			if err := b.verifyProjectRoot(b.cfg.Workspace); err != nil {
				_ = endpoint.Close()
				return nil, err
			}
			if err := api.CheckProjectDemandTrust(b.cfg.Workspace); err != nil {
				_ = endpoint.Close()
				return nil, err
			}
		}
		return endpoint, err
	}
	if _, finite := ctx.Deadline(); !finite {
		return nil, errors.New("Trail project startup requires an operation deadline")
	}
	host, err := b.cfg.Prepare(b.component)
	if err != nil {
		return nil, err
	}
	if host == nil {
		return nil, errors.New("Trail project prepared host is unavailable")
	}
	prepared, err := host.PreparedLaunch()
	if err != nil {
		return nil, err
	}
	if !trailProjectTrackingOptedOut(prepared) {
		return nil, errors.New("Trail project prepared launch requires the managed telemetry and update opt-out")
	}
	profile, err := prepared.ProjectServiceExecutionProfile(b.component)
	if err != nil {
		return nil, err
	}
	if prepared.consumed.Load() || profile.WorkingDirectory != b.cfg.Workspace {
		return nil, errors.New("Trail project prepared working directory differs from its trusted root")
	}
	return b.startHostLocked(ctx, host, nil, b.cfg.HandshakeTimeout, func() error {
		return b.startQualified(ctx, host, prepared)
	})
}

func (b *trailProjectStdio) verifyProjectRoot(directory string) error {
	selector, err := api.ProjectBindingSelector(directory)
	if err != nil || directory != b.cfg.Workspace || selector != b.cfg.Selector {
		return errors.New("Trail project root identity changed")
	}
	return nil
}

func (b *trailProjectStdio) startQualified(ctx context.Context, host *StdioHost, prepared *StdioLaunchPreparation) error {
	var invoked, started bool
	var startErr, repeated error
	guardErr := b.cfg.GuardStart(ctx, b.component, prepared, func() error {
		if invoked {
			repeated = errors.New("Trail project guard attempted to repeat original creation")
			return repeated
		}
		invoked = true
		startErr = api.WithTrustedProjectLaunch(ctx, b.cfg.Workspace, func() error {
			if err := b.verifyProjectRoot(prepared.WorkingDirectory()); err != nil {
				return err
			}
			if err := errors.Join(ctx.Err(), b.component.Err()); err != nil {
				return err
			}
			err := host.StartPrepared()
			started = err == nil
			return err
		})
		return startErr
	})
	if startErr != nil && !errors.Is(guardErr, startErr) {
		guardErr = errors.Join(guardErr, startErr)
	}
	if repeated != nil && !errors.Is(guardErr, repeated) {
		guardErr = errors.Join(guardErr, repeated)
	}
	if guardErr == nil && !started {
		return errors.New("Trail project guard did not admit original creation")
	}
	if guardErr != nil && started {
		return errors.Join(guardErr, host.Stop())
	}
	return guardErr
}
