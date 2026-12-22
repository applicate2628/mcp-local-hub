package api

import (
	"context"
	"errors"
	"fmt"
	"runtime"

	"mcp-local-hub/internal/autostart"
	"mcp-local-hub/internal/binaryadmission"
)

// InstalledWindowsEntryInput is immutable composition metadata. It neither
// opens an installed image nor grants authority to replace an existing Task.
// The API copies it at construction and acquires originals per operation.
type InstalledWindowsEntryInput struct {
	Binding      binaryadmission.WindowsCanonicalEntryBuildBindingV1
	BindingError error
}

// WithInstalledAutostartBackend retains one installed entry acquisition across
// the caller's complete policy transaction, including recovery and readback.
// Successful backend projections are observed separately from intent writes:
// a late image-settlement error must not claim an unperformed Task operation.
func WithInstalledAutostartBackend(ctx context.Context, binding binaryadmission.WindowsCanonicalEntryBuildBindingV1, factory func() (autostart.Backend, error), work func(autostart.Backend) error) error {
	if ctx == nil || factory == nil || work == nil {
		return errors.New("autostart context, backend factory and operation are required")
	}
	if runtime.GOOS != "windows" {
		backend, err := factory()
		if err != nil {
			return fmt.Errorf("autostart backend: %w", err)
		}
		if backend == nil {
			return errors.New("autostart backend is required")
		}
		return work(backend)
	}
	return withInstalledEntryForPersistentTask(ctx, binding, func(installed *binaryadmission.WindowsCanonicalEntryDispatchSetV2) (bool, error) {
		backend, err := factory()
		if err != nil {
			return false, fmt.Errorf("autostart backend: %w", err)
		}
		bound, err := newInstalledAutostartBackend(backend, installed)
		if err != nil {
			return false, err
		}
		err = work(bound)
		return bound.applied, err
	})
}

// installedAutostartBackend borrows the canonical path only while its outer
// composition holds the admitted originals. An explicit path already supplied
// by an owning transaction is preserved, as in the existing CLI adapter.
type installedAutostartBackend struct {
	backend autostart.Backend
	entry   string
	applied bool
}

func newInstalledAutostartBackend(backend autostart.Backend, installed ...*binaryadmission.WindowsCanonicalEntryDispatchSetV2) (*installedAutostartBackend, error) {
	if backend == nil {
		return nil, errors.New("autostart backend is required")
	}
	entry, err := CanonicalAutostartEntrypoint(installed...)
	if err != nil {
		return nil, err
	}
	return &installedAutostartBackend{backend: backend, entry: entry}, nil
}

func (b *installedAutostartBackend) options(opts autostart.Options) autostart.Options {
	if opts.MCPHubPath == "" {
		opts.MCPHubPath = b.entry
	}
	return opts
}

func (b *installedAutostartBackend) Enable(opts autostart.Options) error {
	err := b.backend.Enable(b.options(opts))
	if err == nil {
		b.applied = true
	}
	return err
}

func (b *installedAutostartBackend) Disable() error {
	err := b.backend.Disable()
	if err == nil {
		b.applied = true
	}
	return err
}

func (b *installedAutostartBackend) Status(opts autostart.Options) (autostart.State, error) {
	return b.backend.Status(b.options(opts))
}

func (b *installedAutostartBackend) StatusSnapshot(opts autostart.Options) (autostart.StatusSnapshot, error) {
	return b.backend.StatusSnapshot(b.options(opts))
}
