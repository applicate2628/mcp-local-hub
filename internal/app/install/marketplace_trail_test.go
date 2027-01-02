package install

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"mcp-local-hub/internal/api"
)

func TestMarketplaceTrailUsesHubWithExplicitProjectContext(t *testing.T) {
	root := t.TempDir()
	bounded, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	canceled, cancelNow := context.WithCancel(bounded)
	cancelNow()
	a := api.NewAPI()

	for _, tc := range []struct {
		name, mode, root string
		ctx              context.Context
		failure          api.MarketplaceInstallFailure
		cause            error
	}{
		{"direct", "direct", root, bounded, api.MarketplaceDirectTransport, nil},
		{"missing project", "hub", "", bounded, api.MarketplaceInvalid, nil},
		{"relative project", "hub", "project", bounded, api.MarketplaceInvalid, nil},
		{"missing directory", "hub", filepath.Join(root, "absent"), bounded, api.MarketplaceInvalid, nil},
		{"missing deadline", "hub", root, context.Background(), api.MarketplaceInvalid, api.ErrCodexSharedStdioActionBudgetRequired},
		{"canceled", "hub", root, canceled, api.MarketplaceInvalid, context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, err := Marketplace(tc.ctx, a, api.MarketplaceInstallRequest{
				ID: "trail", Mode: tc.mode, ProjectSourceRoot: tc.root,
			}, api.MarketplaceInstallHooks{
				LoadEntry: func(context.Context, string) (*api.MarketplaceEntry, bool, error) {
					t.Fatal("Trail entered the ordinary catalog")
					return nil, false, nil
				},
				Install: func(context.Context, string, string, int) (api.CommandSettlementV1, error) {
					t.Fatal("Trail invoked the ordinary install executor")
					return api.CommandSettlementV1{}, nil
				},
			})

			var failure *api.MarketplaceInstallError
			if !errors.As(err, &failure) || failure.Kind != tc.failure || (tc.cause != nil && !errors.Is(err, tc.cause)) {
				t.Fatalf("Marketplace Trail error = %v, want %s cause %v", err, tc.failure, tc.cause)
			}
			if result.ProjectProviderPackage != nil || result.ManifestHash != "" || result.PendingStage != "" {
				t.Fatalf("input refusal unexpectedly returned a package operation: %+v", result)
			}
		})
	}
}
