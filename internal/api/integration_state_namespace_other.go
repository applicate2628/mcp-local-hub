//go:build !windows

package api

import (
	"context"
	"errors"
)

func acquireIntegrationStateNamespacePlatform(context.Context, *IntegrationStateNamespaceObservation) (integrationStateNamespacePlatform, error) {
	return nil, errors.New("INTEGRATION_STATE_NATIVE_WINDOWS_REQUIRED")
}
