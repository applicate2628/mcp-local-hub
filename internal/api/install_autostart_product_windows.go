package api

import (
	"context"
	"errors"
	"fmt"
	"io"

	"mcp-local-hub/internal/autostart"
	"mcp-local-hub/internal/binaryadmission"
)

func ensureBoundGlobalInstallAutostartOwner(ctx context.Context, w io.Writer, strictMode bool, ownerMode OwnerMode, input InstallWindowsAutostartBinding) {
	err := withInstallAutostartGUIControl(func(allow bool) error {
		return reconcileBoundInstallAutostart(allow, autostart.Options{StrictMode: strictMode, OwnerMode: ownerMode}, installAutostartBackendFactoryFn,
			func(use func(string) error) error { return withInstalledAutostartProduct(ctx, input, use) })
	})
	if err != nil {
		warnAutostartOwner(w, "reconcile policy", err)
	}
}

func reconcileBoundInstallAutostart(allow bool, opts autostart.Options, factory func() (autostart.Backend, error), withProduct func(func(string) error) error) error {
	backend, err := factory()
	if err != nil {
		return fmt.Errorf("resolve backend: %w", err)
	}
	if !allow {
		return autostart.ProjectAutorunDisabled(&allow, backend, opts)
	}
	return withProduct(func(path string) error {
		opts.MCPHubPath = path
		if err := RetainAutostartTaskReplacementRefusal(backend.Enable(opts)); err != nil {
			return fmt.Errorf("enable: %w", err)
		}
		return nil
	})
}

func withInstalledAutostartProduct(ctx context.Context, input InstallWindowsAutostartBinding, use func(string) error) (result error) {
	unavailable := func(err error) error {
		return fmt.Errorf("E_AUTOSTART_CANONICAL_ENTRYPOINT_UNAVAILABLE: %w", err)
	}
	if input.Err != nil {
		return unavailable(input.Err)
	}
	launcher, err := LocalInstallMcphubPath()
	if err != nil {
		return unavailable(err)
	}
	installed, err := binaryadmission.AcquireInstalledWindowsCanonicalEntryDispatchSetV2(ctx, launcher, input.Binding)
	if installed != nil {
		defer func() {
			if err := installed.Close(); err != nil {
				if result == nil {
					err = fmt.Errorf("autostart enabled or retained; release installed Product proof: %w", err)
				} else {
					err = fmt.Errorf("release installed Product proof: %w", err)
				}
				result = errors.Join(result, err)
			}
		}()
	}
	if err != nil {
		return unavailable(err)
	}
	if installed == nil {
		return unavailable(errors.New("missing installed Product proof"))
	}
	snapshot, err := installed.DispatchSnapshot()
	if err != nil {
		return unavailable(err)
	}
	if err := installed.VerifyUnchanged(); err != nil {
		return unavailable(err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return use(snapshot.Product.Path)
}
