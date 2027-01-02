//go:build !windows

package api

import (
	"context"
	"errors"
)

type projectProviderPackageComposition struct{}

func (a *API) selectTrailPackageForPreparation(context.Context) (*projectProviderPackageSelection, error) {
	return nil, errors.New("PROJECT_PROVIDER_PLATFORM_UNAVAILABLE")
}

func (a *API) prepareSelectedTrailPackage(ctx context.Context, selection *projectProviderPackageSelection) (ProjectProviderPackageResult, error) {
	result, _, err := a.prepareSelectedTrailPackageObserved(ctx, selection)
	return result, err
}

func (a *API) prepareSelectedTrailPackageObserved(context.Context, *projectProviderPackageSelection) (ProjectProviderPackageResult, *projectProviderInstalledObservation, error) {
	return ProjectProviderPackageResult{State: "preparation-failed"}, nil, errors.New("PROJECT_PROVIDER_PLATFORM_UNAVAILABLE")
}

func installedProjectProviderNode(context.Context, *API, *projectProviderInstalledObservation) (string, *stateFileDigestObservation, error) {
	return "", nil, errProjectProviderNativeHeld
}
