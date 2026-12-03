package cli

import (
	"context"
	"errors"
	"fmt"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/autostart"
	"mcp-local-hub/internal/binaryadmission"
	"mcp-local-hub/internal/scheduler"
)

type ensureAliveWindowsOwnerTaskDeps struct {
	currentRegistry func() (bool, error)
	verifyLegacy    func(context.Context, binaryadmission.WindowsCanonicalEntryBuildBindingV1) error
	withInstalled   func(context.Context, binaryadmission.WindowsCanonicalEntryBuildBindingV1, func(string) error) error
	verifyTask      func(autostart.Options) (scheduler.TaskStatus, error)
}

func newEnsureAliveOwnerTaskPrepare(ctx context.Context, input windowsCanonicalEntryCommandInput) ensureAliveOwnerTaskPrepare {
	return newEnsureAliveWindowsOwnerTaskPrepare(ctx, input, ensureAliveWindowsOwnerTaskDeps{
		currentRegistry: windowsProductUsesCurrentRegistry,
		verifyLegacy:    verifyWindowsLegacyCallerSource,
		withInstalled:   withEnsureAliveInstalledProduct,
		verifyTask:      autostart.ObserveExistingWindowsAutostart,
	})
}

func newEnsureAliveWindowsOwnerTaskPrepare(ctx context.Context, input windowsCanonicalEntryCommandInput,
	deps ensureAliveWindowsOwnerTaskDeps,
) ensureAliveOwnerTaskPrepare {
	return func(opts autostart.Options) (ensureAliveOwnerTaskSubmit, error) {
		if !input.supplied {
			return prepareEnsureAliveLegacyOwnerTask(opts)
		}
		if input.bindingErr != nil {
			return nil, input.bindingErr
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		current, err := deps.currentRegistry()
		if err != nil {
			return nil, err
		}
		if !current {
			if err := deps.verifyLegacy(ctx, input.binding); err != nil {
				return nil, err
			}
			return prepareEnsureAliveLegacyOwnerTask(opts)
		}
		return func(run func() error) (pending bool, retErr error) {
			retErr = deps.withInstalled(ctx, input.binding, func(path string) error {
				if path == "" {
					return errors.New("missing admitted installed Product path")
				}
				boundOpts := opts
				boundOpts.MCPHubPath = path
				status, err := deps.verifyTask(boundOpts)
				if err != nil {
					return fmt.Errorf("verify installed headless owner task: %w", err)
				}
				if err := ctx.Err(); err != nil {
					return err
				}
				switch status.RuntimeState {
				case scheduler.TaskRuntimeRunning, scheduler.TaskRuntimeQueued:
					// StopExisting could interrupt a task that has not yet
					// taken its supervisor lock. Observe it without Run.
					pending = true
					return nil
				case scheduler.TaskRuntimeReady:
					return run()
				default:
					return errors.New("unverified installed headless task runtime state")
				}
			})
			return pending, retErr
		}, nil
	}
}

// The tick already owns the upgrade fence and the caller holds final
// settings admission. Retain the admitted installed originals through the
// verified read and Run acknowledgment. This does not freeze Scheduler state.
func withEnsureAliveInstalledProduct(ctx context.Context, binding binaryadmission.WindowsCanonicalEntryBuildBindingV1,
	use func(string) error,
) (result error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	launcher, err := api.LocalInstallMcphubPath()
	if err != nil {
		return err
	}
	installed, err := binaryadmission.AcquireInstalledWindowsCanonicalEntryDispatchSetV2(ctx, launcher, binding)
	if installed != nil {
		defer api.ReleaseAndJoin(&result, installed.Close, "release installed canonical Product observation")
	}
	if err != nil {
		return err
	}
	if installed == nil {
		return errors.New("installed Product owner unavailable")
	}
	snapshot, err := installed.DispatchSnapshot()
	if err != nil {
		return err
	}
	if err := installed.VerifyUnchanged(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return use(snapshot.Product.Path)
}
