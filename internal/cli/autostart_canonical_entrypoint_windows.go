//go:build windows

package cli

import (
	"context"
	"errors"
	"fmt"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/autostart"
	"mcp-local-hub/internal/binaryadmission"
)

func newAutostartBackendForCLI() (autostart.Backend, error) {
	backend, err := autostart.New()
	if err != nil {
		return nil, err
	}
	return newCanonicalAutostartBackend(backend, func() (string, error) { return api.CanonicalAutostartEntrypoint() }), nil
}

type canonicalAutostartBackend struct {
	backend autostart.Backend
	resolve func() (string, error)
}

func newCanonicalAutostartBackend(backend autostart.Backend, resolve func() (string, error)) autostart.Backend {
	return &canonicalAutostartBackend{backend: backend, resolve: resolve}
}

func (b *canonicalAutostartBackend) withCanonical(opts autostart.Options) (autostart.Options, error) {
	if opts.MCPHubPath != "" {
		return opts, nil
	}
	path, err := b.resolve()
	if err != nil {
		return autostart.Options{}, fmt.Errorf("E_AUTOSTART_CANONICAL_ENTRYPOINT_UNAVAILABLE: %w", err)
	}
	opts.MCPHubPath = path
	return opts, nil
}

func (b *canonicalAutostartBackend) Enable(opts autostart.Options) error {
	resolved, err := b.withCanonical(opts)
	if err != nil {
		return err
	}
	return b.backend.Enable(resolved)
}
func (b *canonicalAutostartBackend) Disable() error { return b.backend.Disable() }
func (b *canonicalAutostartBackend) Status(opts autostart.Options) (autostart.State, error) {
	resolved, err := b.withCanonical(opts)
	if err != nil {
		return autostart.StateAbsent, err
	}
	return b.backend.Status(resolved)
}
func (b *canonicalAutostartBackend) StatusSnapshot(opts autostart.Options) (autostart.StatusSnapshot, error) {
	resolved, err := b.withCanonical(opts)
	if err != nil {
		return autostart.StatusSnapshot{State: autostart.StateAbsent}, err
	}
	return b.backend.StatusSnapshot(resolved)
}

// The observer borrows the existing read-only dispatch owner. It cannot stage,
// replace or execute an installed Product or a Task.
type ensureAliveGUIInstalledDispatch interface {
	DispatchSnapshot() (binaryadmission.WindowsCanonicalEntryDispatchSnapshotV2, error)
	VerifyUnchanged() error
	Close() error
}

var ensureAliveGUIAutostartObserveFn = autostart.VerifyExistingWindowsGUIAutostart
var ensureAliveGUIInstalledDispatchAcquireFn = func(ctx context.Context, launcher string, binding binaryadmission.WindowsCanonicalEntryBuildBindingV1) (ensureAliveGUIInstalledDispatch, error) {
	owner, err := binaryadmission.AcquireInstalledWindowsCanonicalEntryDispatchSetV2(ctx, launcher, binding)
	if owner == nil {
		return nil, err
	}
	return owner, err
}

// verifyEnsureAliveGUIOwnerTask accepts the canonical registration or an
// enabled incumbent pointing at the retained, unchanged current Product. Both
// use the same full GUI Task comparator; neither grants mutation authority.
func verifyEnsureAliveGUIOwnerTask(ctx context.Context, input windowsCanonicalEntryCommandInput, opts autostart.Options) (retErr error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	launcher, err := api.LocalInstallMcphubPath()
	if err != nil {
		return fmt.Errorf("resolve canonical GUI autostart path: %w", err)
	}
	opts.MCPHubPath = launcher
	canonicalErr := ensureAliveGUIAutostartObserveFn(opts)
	if canonicalErr == nil {
		return ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return errors.Join(canonicalErr, err)
	}
	var refusal *autostart.ObservedTaskReplacementRefusal
	if !errors.As(canonicalErr, &refusal) || refusal.TaskName != autostart.WindowsTaskName || refusal.Cause != nil {
		return canonicalErr
	}
	if input.bindingErr != nil {
		return errors.Join(canonicalErr, input.bindingErr)
	}
	installed, err := ensureAliveGUIInstalledDispatchAcquireFn(ctx, launcher, input.binding)
	if installed != nil {
		defer func() {
			if closeErr := installed.Close(); closeErr != nil {
				if retErr == nil {
					retErr = canonicalErr
				}
				retErr = errors.Join(retErr, closeErr)
			}
			if ctxErr := ctx.Err(); ctxErr != nil && !errors.Is(retErr, ctxErr) {
				if retErr == nil {
					retErr = canonicalErr
				}
				retErr = errors.Join(retErr, ctxErr)
			}
		}()
	}
	if err != nil {
		return errors.Join(canonicalErr, err)
	}
	if installed == nil {
		return errors.Join(canonicalErr, errors.New("GUI autostart observation acquired no installed dispatch owner"))
	}
	if err := ctx.Err(); err != nil {
		return errors.Join(canonicalErr, err)
	}
	current, err := installed.DispatchSnapshot()
	if err != nil {
		return errors.Join(canonicalErr, err)
	}
	if current.Product.Path == "" {
		return errors.Join(canonicalErr, errors.New("GUI autostart observation has no current Product path"))
	}
	opts.MCPHubPath = current.Product.Path
	if err := ensureAliveGUIAutostartObserveFn(opts); err != nil {
		return errors.Join(canonicalErr, err)
	}
	if err := ctx.Err(); err != nil {
		return errors.Join(canonicalErr, err)
	}
	if err := installed.VerifyUnchanged(); err != nil {
		return errors.Join(canonicalErr, err)
	}
	if err := ctx.Err(); err != nil {
		return errors.Join(canonicalErr, err)
	}
	return nil
}
