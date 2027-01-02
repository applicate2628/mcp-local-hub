//go:build windows

package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/app/install"
	"mcp-local-hub/internal/config"
)

func TestMarketplaceTrailRechecksHooksAtStoppedActivation(t *testing.T) {
	fixture := api.NewTrailMarketplaceActivationFixtureForTest(t)
	hook := filepath.Join(fixture.Workspace, "fixture-hook-trust")
	preparations := 0
	var previousManifest []byte
	var previousRecord *api.AdoptProvenanceRecord
	for _, tc := range []struct {
		name               string
		refuse             bool
		refuseWithManifest bool
		state              api.AdoptOperationState
	}{
		{name: "trust lost before first write", refuse: true},
		{name: "trust lost after manifest write", refuse: true, refuseWithManifest: true, state: api.AdoptOperationStateAdopting},
		{name: "retry promotes the same stopped definition", state: api.AdoptOperationStateDefined},
		{name: "existing definition requires fresh trust", refuse: true, refuseWithManifest: true, state: api.AdoptOperationStateDefined},
	} {
		if !t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			launchReads := fixture.LaunchReads
			hostCalls := 0
			verifiedBeforeWrite, rejected := false, false
			host := func(_ context.Context, release api.MarketplaceProviderRelease) (install.ProviderUpdateOwner, error) {
				hostCalls++
				want := api.MarketplaceProviderRelease{Provider: "trail", Installation: fixture.PackagePath, Source: fixture.PackagePath, Version: "1.2.3", ProjectRoot: fixture.Workspace}
				if release != want {
					return install.ProviderUpdateOwner{}, fmt.Errorf("component release = %+v, want %+v", release, want)
				}
				target := install.ProviderUpdateRelease{Source: release.Source, Version: release.Version}
				return install.ProviderUpdateOwner{
					RequiredComponents: []string{"hooks"},
					ObservePackage: func(ctx context.Context) (install.ProviderUpdatePackage, error) {
						metadata, err := api.ReadTrailInstalledProjectServiceMetadata(ctx, filepath.Join(fixture.PackagePath, "package.json"))
						if err != nil {
							return install.ProviderUpdatePackage{}, err
						}
						var pkg struct{ Name, Version string }
						if err := json.Unmarshal(metadata.Raw, &pkg); err != nil {
							return install.ProviderUpdatePackage{}, err
						}
						return install.ProviderUpdatePackage{Installation: fixture.PackagePath, Current: install.ProviderUpdateRelease{Source: fixture.PackagePath, Version: pkg.Version},
							Target: target, Qualified: pkg.Name == "@trailhq/trail-code", Settled: true}, nil
					},
					VerifyComponent: func(_ context.Context, installation string, pin install.ProviderUpdateRelease, component string) (install.ProviderUpdateComponentState, error) {
						if installation != release.Installation || pin != target || component != "hooks" {
							return install.ProviderUpdateComponentUnverified, errors.New("unexpected component verification target")
						}
						if fixture.LaunchReads > launchReads {
							_, err := os.Stat(fixture.ManifestPath)
							if err != nil && !errors.Is(err, os.ErrNotExist) {
								return install.ProviderUpdateComponentUnverified, err
							}
							manifestExists := err == nil
							if tc.refuse && manifestExists == tc.refuseWithManifest {
								rejected = true
								return install.ProviderUpdateComponentMissing, nil
							}
							verifiedBeforeWrite = verifiedBeforeWrite || !manifestExists
						}
						raw, err := os.ReadFile(hook)
						if errors.Is(err, os.ErrNotExist) {
							return install.ProviderUpdateComponentMissing, nil
						}
						if err != nil || string(raw) != pin.Version {
							return install.ProviderUpdateComponentUnverified, err
						}
						return install.ProviderUpdateComponentVerified, nil
					},
					PrepareComponent: func(_ context.Context, installation string, pin install.ProviderUpdateRelease, component string) error {
						preparations++
						if preparations != 1 || fixture.LaunchReads != launchReads || installation != release.Installation || pin != target || component != "hooks" {
							return errors.New("unexpected hook preparation")
						}
						return os.WriteFile(hook, []byte(pin.Version), 0600)
					},
				}, nil
			}
			result, err := install.Marketplace(ctx, fixture.API, api.MarketplaceInstallRequest{
				ID: "trail", Mode: "hub", ProjectSourceRoot: fixture.Workspace,
			}, api.MarketplaceInstallHooks{Install: func(context.Context, string, string, int) (api.CommandSettlementV1, error) {
				t.Fatal("stopped activation called the ordinary backend installer")
				return api.CommandSettlementV1{}, nil
			}}, host)
			if hostCalls != 1 || preparations != 1 || fixture.LaunchReads != launchReads+1 {
				t.Fatalf("owner calls = %d, hook preparations = %d, launch reads this attempt = %d, result = %+v, error = %v", hostCalls, preparations, fixture.LaunchReads-launchReads, result, err)
			}
			if result.Settlement.CommitState != "" || len(result.ClientsUpdated) != 0 {
				t.Fatalf("stopped activation returned backend or client effects: %+v", result)
			}
			if tc.refuse {
				if !rejected || result.PendingStage != "project_native_wiring" || !errors.Is(err, install.ErrProviderUpdateEvidence) {
					t.Fatalf("hook trust loss: result = %+v, error = %v, reached refusal = %v", result, err, rejected)
				}
			} else if err == nil || result.PendingStage != "project_http" || result.ProjectService == nil || result.ProjectService.State != api.AdoptOperationStateDefined {
				t.Fatalf("stopped definition with HTTP pending: result = %+v, error = %v", result, err)
			}
			if tc.state == api.AdoptOperationStateAdopting && (!verifiedBeforeWrite || result.ProjectService == nil || result.ProjectService.State != tc.state) {
				t.Fatalf("post-write refusal must retain adopting after a verified pre-write phase: %+v", result)
			}
			record, err := fixture.Association()
			if err != nil {
				t.Fatal(err)
			}
			manifest, err := os.ReadFile(fixture.ManifestPath)
			if tc.state == "" {
				if record != nil || !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("pre-write refusal left an association or manifest: record = %+v, read = %v", record, err)
				}
				return
			}
			if err != nil || record == nil || record.OperationState != tc.state || record.ExpectedManifestHash != api.ManifestHashContent(manifest) {
				t.Fatalf("persisted definition: record = %+v, manifest read = %v, want %s with matching manifest hash", record, err, tc.state)
			}
			parsed, err := config.ParseManifest(bytes.NewReader(manifest))
			if err != nil || parsed.Command != fixture.Node || len(parsed.ClientBindings) != 0 || len(parsed.Daemons) != 1 || parsed.Daemons[0].Cwd != fixture.Workspace {
				t.Fatalf("persisted manifest is not an isolated stopped Trail launch: parse error = %v", err)
			}
			if previousManifest != nil && !bytes.Equal(previousManifest, manifest) {
				t.Fatal("the same project definition changed its persisted manifest bytes")
			}
			if tc.refuse && previousRecord != nil && !reflect.DeepEqual(previousRecord, record) {
				t.Fatal("a refused recheck changed the existing defined association")
			}
			previousManifest, previousRecord = manifest, record
		}) {
			return
		}
	}
}
