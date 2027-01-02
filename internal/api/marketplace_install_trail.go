package api

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

const (
	marketplaceTrailPackageStage      = "project_provider_package"
	marketplaceTrailNativeWiringStage = "project_native_wiring"
	marketplaceTrailProjectStage      = "project_service"
	marketplaceTrailHTTPStage         = "project_http"
)

var (
	errMarketplaceTrailPackageUnverified = errors.New("MARKETPLACE_TRAIL_PACKAGE_UNVERIFIED")
	errMarketplaceTrailProjectChanged    = errors.New("MARKETPLACE_TRAIL_PROJECT_CHANGED")
	errMarketplaceTrailProjectPending    = errors.New("MARKETPLACE_TRAIL_PROJECT_SERVICE_PENDING")
	errMarketplaceTrailNativeWiring      = errors.New("MARKETPLACE_TRAIL_NATIVE_WIRING_PENDING")
	errMarketplaceTrailComponentsPending = errors.New("MARKETPLACE_TRAIL_COMPONENTS_PENDING")
)

type marketplaceTrailNativeWiringError struct{ cause error }

func (*marketplaceTrailNativeWiringError) Error() string {
	return errMarketplaceTrailNativeWiring.Error()
}
func (e *marketplaceTrailNativeWiringError) Unwrap() error { return e.cause }
func (*marketplaceTrailNativeWiringError) Is(target error) bool {
	return target == errMarketplaceTrailNativeWiring
}

func (a *API) installMarketplaceTrail(ctx context.Context, req MarketplaceInstallRequest, bindComponents func(context.Context, MarketplaceProviderComponentObserver) (MarketplaceProviderComponentCheck, error)) (MarketplaceInstallResult, error) {
	result := MarketplaceInstallResult{Mode: "hub", Name: strings.TrimSpace(req.Name)}
	if result.Name == "" {
		result.Name = "trail"
	}

	actionCtx, cancel, err := ResolveCodexSharedStdioActionContext(ctx, nil)
	if err != nil {
		return result, &MarketplaceInstallError{MarketplaceInvalid, err}
	}
	defer cancel()
	if !sameProjectServiceContext(actionCtx, actionCtx) {
		return result, &MarketplaceInstallError{MarketplaceInvalid, errors.New("PROJECT_SERVICE_ACTION_CONTEXT_IDENTITY_REQUIRED")}
	}

	project := observeProjectBindingRoot(req.ProjectSourceRoot)
	if project.err != nil {
		return result, &MarketplaceInstallError{MarketplaceInvalid, project.err}
	}

	selection, err := a.selectTrailPackageForPreparation(actionCtx)
	if err != nil {
		return result, &MarketplaceInstallError{MarketplaceUnavailable, err}
	}
	if err := actionCtx.Err(); err != nil {
		return result, err
	}
	if err := recheckMarketplaceTrailProject(req.ProjectSourceRoot, project); err != nil {
		return result, &MarketplaceInstallError{MarketplaceInvalid, err}
	}

	result.PendingStage = marketplaceTrailPackageStage
	packageResult, installed, err := a.prepareSelectedTrailPackageObserved(actionCtx, selection)
	result.ProjectProviderPackage = &packageResult
	if err != nil {
		return result, err
	}
	if installed == nil {
		return result, errMarketplaceTrailPackageUnverified
	}

	result.PendingStage = marketplaceTrailProjectStage
	if err := recheckMarketplaceTrailProject(req.ProjectSourceRoot, project); err != nil {
		return result, err
	}
	contextOverride := os.Getenv("GRAFT_DIR")
	read := a.marketplaceTrailComponentReader(actionCtx, req.ProjectSourceRoot, project, installed, contextOverride)
	verifyComponents, err := bindMarketplaceTrailComponents(actionCtx, read, bindComponents)
	if err != nil {
		if errors.Is(err, errMarketplaceTrailNativeWiring) {
			result.PendingStage = marketplaceTrailNativeWiringStage
		}
		return result, err
	}

	state, err := a.continueMarketplaceTrailProject(actionCtx, req.ProjectSourceRoot, project, installed, contextOverride, verifyComponents)
	if state != "" {
		result.ProjectService = &ProjectServicePlanInfo{Service: ProjectServiceTrail, Intent: ProjectServiceDefineStopped, State: state}
	}
	switch {
	case state == AdoptOperationStateDefined && err == errMarketplaceTrailProjectPending:
		result.PendingStage = marketplaceTrailHTTPStage
	case !errors.Is(err, errMarketplaceTrailProjectPending) && errors.Is(err, errMarketplaceTrailNativeWiring):
		result.PendingStage = marketplaceTrailNativeWiringStage
	}
	return result, err
}

func recheckMarketplaceTrailProject(root string, original projectBindingRoot) error {
	current := observeProjectBindingRoot(root)
	if current.err != nil || current.path != original.path || current.selector != original.selector {
		return errors.Join(errMarketplaceTrailProjectChanged, current.err)
	}
	return nil
}

func (a *API) marketplaceTrailComponentReader(actionCtx context.Context, root string, original projectBindingRoot, installed *projectProviderInstalledObservation, contextOverride string) marketplaceProviderComponentRead {
	return func(ctx context.Context) (MarketplaceProviderRelease, error) {
		if !sameProjectServiceContext(ctx, actionCtx) {
			return MarketplaceProviderRelease{}, errMarketplaceProviderComponentObserverStale
		}
		if err := ctx.Err(); err != nil {
			return MarketplaceProviderRelease{}, err
		}
		if err := recheckMarketplaceTrailProject(root, original); err != nil {
			return MarketplaceProviderRelease{}, err
		}
		if os.Getenv("GRAFT_DIR") != contextOverride {
			return MarketplaceProviderRelease{}, errors.New("TRAIL_READINESS_CONTEXT_OVERRIDE_CHANGED")
		}
		if err := installed.validateOriginal(ctx, a); err != nil {
			return MarketplaceProviderRelease{}, err
		}
		metadata, err := installed.inspectOriginalFiles(ctx)
		if err != nil {
			return MarketplaceProviderRelease{}, err
		}
		if err := recheckMarketplaceTrailProject(root, original); err != nil {
			return MarketplaceProviderRelease{}, err
		}
		if os.Getenv("GRAFT_DIR") != contextOverride {
			return MarketplaceProviderRelease{}, errors.New("TRAIL_READINESS_CONTEXT_OVERRIDE_CHANGED")
		}
		physical := metadata.inspection
		packageRoot := filepath.Join(physical.root, filepath.FromSlash(physical.packageName))
		return MarketplaceProviderRelease{
			Provider: installed.operation.entry.Service, Installation: packageRoot,
			Source: packageRoot, Version: metadata.version, ProjectRoot: original.path,
		}, nil
	}
}

func bindMarketplaceTrailComponents(ctx context.Context, read marketplaceProviderComponentRead, bind func(context.Context, MarketplaceProviderComponentObserver) (MarketplaceProviderComponentCheck, error)) (func(context.Context) error, error) {
	if bind == nil {
		return nil, marketplaceTrailComponentFailure(errMarketplaceProviderComponentOwnerRequired)
	}
	var check MarketplaceProviderComponentCheck
	err := runMarketplaceProviderComponentPhase(ctx, read, func(ctx context.Context, observer MarketplaceProviderComponentObserver) error {
		var err error
		check, err = bind(ctx, observer)
		if err == nil && check == nil {
			return errMarketplaceProviderComponentOwnerRequired
		}
		return err
	})
	if err != nil {
		return nil, marketplaceTrailComponentFailure(err)
	}
	return func(ctx context.Context) error {
		return marketplaceTrailComponentFailure(runMarketplaceProviderComponentPhase(ctx, read, check))
	}, nil
}

func marketplaceTrailComponentFailure(err error) error {
	if err == nil || errors.Is(err, errMarketplaceTrailProjectChanged) {
		return err
	}
	return &marketplaceTrailNativeWiringError{cause: errors.Join(errMarketplaceTrailComponentsPending, err)}
}

// Setup consumes the observation issued by this Marketplace invocation.
// HTTP readiness remains a separate requirement for install success.
func (a *API) continueMarketplaceTrailProject(ctx context.Context, root string, original projectBindingRoot, installed *projectProviderInstalledObservation, contextOverride string, verifyComponents func(context.Context) error) (AdoptOperationState, error) {
	if err := a.recheckInstalledTrailWiring(ctx, root, original, installed, contextOverride); err != nil {
		return "", err
	}
	plan, err := a.buildInstalledTrailStoppedPlan(ctx, root, original, installed, contextOverride, verifyComponents)
	if err != nil {
		if errors.Is(err, errMarketplaceTrailComponentsPending) || errors.Is(err, errMarketplaceTrailProjectChanged) {
			return "", err
		}
		var failure *projectServiceLaunchObservationFailure
		if errors.As(err, &failure) && failure.operation != nil {
			return failure.operation.receivedState, errors.Join(errMarketplaceTrailProjectPending, err)
		}
		return "", errors.Join(errMarketplaceTrailProjectPending, err)
	}
	if err := a.ExecuteAdoptWithOpts(plan, nil, ExecuteAdoptOpts{Context: ctx}); err != nil {
		if errors.Is(err, errMarketplaceTrailComponentsPending) || errors.Is(err, errMarketplaceTrailProjectChanged) {
			return plan.projectService.receivedState, err
		}
		return plan.projectService.receivedState, errors.Join(errMarketplaceTrailProjectPending, err)
	}
	return plan.projectService.receivedState, errMarketplaceTrailProjectPending
}

func (a *API) recheckInstalledTrailWiring(ctx context.Context, root string, original projectBindingRoot, installed *projectProviderInstalledObservation, contextOverride string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := recheckMarketplaceTrailProject(root, original); err != nil {
		return err
	}
	if err := installed.validateOriginal(ctx, a); err != nil {
		return err
	}
	metadata, err := installed.recheckFiles(ctx)
	if err != nil {
		return err
	}
	if os.Getenv("GRAFT_DIR") != contextOverride {
		return &marketplaceTrailNativeWiringError{cause: errors.New("TRAIL_READINESS_CONTEXT_OVERRIDE_CHANGED")}
	}
	wiringErr := qualifyProjectServiceTrailNativeWiring(ctx, original.path, contextOverride, metadata)
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := recheckMarketplaceTrailProject(root, original); err != nil {
		return err
	}
	if wiringErr != nil {
		return &marketplaceTrailNativeWiringError{cause: wiringErr}
	}
	if _, err := installed.recheckFiles(ctx); err != nil {
		return err
	}
	if os.Getenv("GRAFT_DIR") != contextOverride {
		return &marketplaceTrailNativeWiringError{cause: errors.New("TRAIL_READINESS_CONTEXT_OVERRIDE_CHANGED")}
	}
	return nil
}
