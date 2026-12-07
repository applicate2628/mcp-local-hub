package api

import (
	"context"
	"errors"
	"os"

	"mcp-local-hub/internal/buildinfo"
)

// These helpers receive the opaque operation issued by the SAME API. Neither
// a caller's state path nor an environment override constructs this scope.
func integrationStateOperationFromContext(ctx context.Context) (*integrationStateOperation, error) {
	if _, err := integrationStateNamespaceFromContext(ctx); err != nil {
		return nil, err
	}
	if ctx == nil {
		return nil, nil
	}
	op, _ := ctx.Value(integrationStateOperationKey{}).(*integrationStateOperation)
	return op, nil
}

func (o *IntegrationStateNamespaceObservation) validateOperationContext(ctx context.Context) error {
	actual, err := integrationStateNamespaceFromContext(ctx)
	if err != nil {
		return err
	}
	if o == nil || actual != o {
		return errors.New("INTEGRATION_STATE_OPERATION_NAMESPACE_MISMATCH")
	}
	return nil
}

func integrationPublisherSource(ctx context.Context, namespace *IntegrationStateNamespaceObservation) (*buildinfo.PublisherSourceObservation, error) {
	if err := namespace.validateOperationContext(ctx); err != nil {
		return nil, err
	}
	source := namespace.publisher.qualification.source
	if source == nil || source.Purpose() != buildinfo.PublisherPurposeIntegration {
		return nil, errors.New("INTEGRATION_STATE_PUBLISHER_SOURCE_MISSING")
	}
	if err := source.Validate(namespace.publisher.SourceEpoch()); err != nil {
		return nil, err
	}
	return source, nil
}

func rejectIntegrationStateContext(ctx context.Context) error {
	namespace, err := integrationStateNamespaceFromContext(ctx)
	if err != nil {
		return err
	}
	if namespace != nil {
		return errors.New("INTEGRATION_STATE_EXPLICIT_ENTRY_REQUIRED")
	}
	return nil
}

func resolveInstallRuntimeProductForOperation(bypass *InstallParsedManifestBypass, operation *integrationStateOperation) (path string, err error) {
	if operation == nil {
		return resolveInstallRuntimeProduct(bypass)
	}
	defer func() {
		if err != nil {
			err = &RuntimeProductImageError{Cause: err}
		}
	}()
	if !operation.active.Load() || operation.api == nil || operation.namespace == nil || operation.api.integrationStateNamespace != operation.namespace || operation.namespace.api != operation.api {
		return "", errors.New("INTEGRATION_STATE_INSTALL_OPERATION_UNAVAILABLE")
	}
	root, err := operation.namespace.StateDir(operation.ctx)
	if err != nil {
		return "", err
	}
	// This remains an exclusion proof, independently of Product admission.
	if bypass != nil && !bypass.holdsSupervisorLock(root) {
		return "", errors.New("runtime product supervisor exclusion is absent, released, or belongs to another state directory")
	}
	return integrationRuntimeProductPath(operation.ctx, operation.namespace.publisher, operation.api.integrationRuntimeProduct)
}

func ensureRuntimeMcphubPresentForOperation(bypass *InstallParsedManifestBypass, operation *integrationStateOperation) (string, error) {
	if operation == nil {
		return ensureRuntimeMcphubPresent(bypass)
	}
	path, err := resolveInstallRuntimeProductForOperation(bypass, operation)
	if err != nil {
		return "", err
	}
	if _, err = os.Stat(path); err != nil {
		return "", err
	}
	return path, nil
}

func stateDirForIntegrationOperation(ctx context.Context) (string, error) {
	namespace, err := integrationStateNamespaceFromContext(ctx)
	if err != nil {
		return "", err
	}
	if namespace == nil {
		return DaemonStateDir()
	}
	return namespace.StateDir(ctx)
}

// IntegrationCommandProductPath returns a DATA path borrowed from the original
// complete-set owner; it does not turn the integration self into a Product.
func (a *API) IntegrationCommandProductPath(ctx context.Context) (path string, retErr error) {
	if a == nil || a.integrationStateNamespace == nil {
		return "", errors.New("INTEGRATION_STATE_API_INPUT_INVALID")
	}
	work, release, err := a.integrationStateOperation(ctx)
	if err != nil {
		return "", err
	}
	defer func() { retErr = errors.Join(retErr, release()) }()
	operation, err := integrationStateOperationFromContext(work)
	if err != nil {
		return "", err
	}
	return resolveInstallRuntimeProductForOperation(nil, operation)
}

func (a *API) DialIntegrationSupervisorIPCReconcileTarget(ctx context.Context, apply bool, target ReconcileTarget) (response ReconcileResponse, retErr error) {
	if a == nil || a.integrationStateNamespace == nil {
		return response, errors.New("INTEGRATION_STATE_API_INPUT_INVALID")
	}
	work, release, err := a.integrationStateOperation(ctx)
	if err != nil {
		return response, err
	}
	defer func() { retErr = errors.Join(retErr, release()) }()
	return DialSupervisorIPCReconcileTarget(work, apply, target)
}
