package api

import (
	"context"
	"errors"

	"mcp-local-hub/internal/binaryadmission"
)

// InstallLivenessTaskForInstalledProduct keeps a matching incumbent Product
// task only after reading the admitted, current install. It never dispatches
// the incumbent or uses its path for creation.
func (a *API) InstallLivenessTaskForInstalledProduct(ctx context.Context, binding binaryadmission.WindowsCanonicalEntryBuildBindingV1) error {
	_, err := a.ensureLivenessTask(func(launcher string, matches func(product string) (bool, error)) (matched bool, retErr error) {
		installed, err := binaryadmission.AcquireInstalledWindowsCanonicalEntryDispatchSetV2(ctx, launcher, binding)
		if installed != nil {
			defer func() { retErr = errors.Join(retErr, installed.Close()) }()
		}
		if err != nil {
			return false, err
		}
		current, err := installed.DispatchSnapshot()
		if err != nil {
			return false, err
		}
		matched, err = matches(current.Product.Path)
		if err != nil || !matched {
			return false, err
		}
		if err := installed.VerifyUnchanged(); err != nil {
			return false, err
		}
		return true, ctx.Err()
	})
	return err
}
