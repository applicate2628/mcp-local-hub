package install

import (
	"context"
	"errors"
	"testing"
	"time"

	"mcp-local-hub/internal/api"
)

func newMarketplaceProviderFixture(t *testing.T) (context.Context, *providerUpdateFixture, api.MarketplaceProviderRelease) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	t.Cleanup(cancel)
	fixture := newProviderUpdateFixture(t, "provider-fixture")
	fixture.writeDisk(fixture.pack.Target.Version)
	return ctx, fixture, api.MarketplaceProviderRelease{
		Provider: "provider-fixture", ProjectRoot: t.TempDir(), Installation: fixture.pack.Installation,
		Source: fixture.pack.Target.Source, Version: fixture.pack.Target.Version,
	}
}

func TestMarketplaceProviderComponentsPrepareOnceAndReadAgainForActivation(t *testing.T) {
	ctx, fixture, release := newMarketplaceProviderFixture(t)
	owner := fixture.owner()
	owner.RequiredComponents = []string{"managed-component"}
	state := ProviderUpdateComponentMissing
	var resolutions, preparations, reads int
	owner.VerifyComponent = func(_ context.Context, installation string, target ProviderUpdateRelease, component string) (ProviderUpdateComponentState, error) {
		reads++
		if installation != fixture.pack.Installation || target != fixture.pack.Target || component != "managed-component" {
			t.Fatalf("unexpected component verification target: %q, %+v, %q", installation, target, component)
		}
		return state, nil
	}
	owner.PrepareComponent = func(_ context.Context, installation string, target ProviderUpdateRelease, component string) error {
		preparations++
		if installation != fixture.pack.Installation || target != fixture.pack.Target || component != "managed-component" || state != ProviderUpdateComponentMissing {
			t.Fatalf("unexpected component preparation target: %q, %+v, %q (%s)", installation, target, component, state)
		}
		state = ProviderUpdateComponentVerified
		return nil
	}
	host := MarketplaceProviderComponentHost(func(_ context.Context, observed api.MarketplaceProviderRelease) (ProviderUpdateOwner, error) {
		resolutions++
		if observed != release {
			t.Fatalf("host received release %+v, want %+v", observed, release)
		}
		return owner, nil
	})
	observe := func(context.Context) (api.MarketplaceProviderRelease, error) { return release, nil }
	binding, err := host.bind(ctx, observe)
	if err != nil || reads < 2 || resolutions != 1 || preparations != 1 {
		t.Fatalf("bind: error=%v, reads=%d, hosts=%d, preparations=%d", err, reads, resolutions, preparations)
	}
	owner.RequiredComponents[0] = "different-catalogue"
	before := reads
	if err := binding.settle(ctx, observe, false); err != nil || reads <= before {
		t.Fatalf("activation: error=%v, reads before=%d after=%d", err, before, reads)
	}
	state = ProviderUpdateComponentMissing
	if err := binding.settle(ctx, observe, false); !errors.Is(err, ErrProviderUpdateEvidence) {
		t.Fatalf("activation with missing component: %v", err)
	}
	if preparations != 1 || resolutions != 1 || len(fixture.effects) != 0 {
		t.Fatalf("activation repeated effects: preparations=%d, hosts=%d, package effects=%v", preparations, resolutions, fixture.effects)
	}
}

func TestMarketplaceProviderComponentsRequireDeclaredCatalogueAndPackageOwner(t *testing.T) {
	ctx, fixture, release := newMarketplaceProviderFixture(t)
	observe := func(context.Context) (api.MarketplaceProviderRelease, error) { return release, nil }
	declared := fixture.owner()
	for _, tc := range []struct {
		name  string
		owner ProviderUpdateOwner
		want  error
	}{
		{"absent owner", ProviderUpdateOwner{}, ErrProviderUpdateEvidence},
		{"undeclared catalogue", ProviderUpdateOwner{ObservePackage: declared.ObservePackage}, ErrProviderUpdateEvidence},
		{"declared empty", declared, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			host := MarketplaceProviderComponentHost(func(context.Context, api.MarketplaceProviderRelease) (ProviderUpdateOwner, error) {
				return tc.owner, nil
			})
			binding, err := host.bind(ctx, observe)
			if !errors.Is(err, tc.want) {
				t.Fatalf("binding error=%v, want %v", err, tc.want)
			}
			if err == nil {
				if err := binding.settle(ctx, observe, false); err != nil {
					t.Fatalf("declared empty catalogue could not be rechecked: %v", err)
				}
			}
		})
	}
}

func TestMarketplaceProviderComponentsRefuseChangedObservation(t *testing.T) {
	ctx, fixture, release := newMarketplaceProviderFixture(t)
	owner := fixture.owner()
	observation := release
	observe := func(context.Context) (api.MarketplaceProviderRelease, error) { return observation, nil }
	host := MarketplaceProviderComponentHost(func(context.Context, api.MarketplaceProviderRelease) (ProviderUpdateOwner, error) { return owner, nil })
	binding, err := host.bind(ctx, observe)
	if err != nil {
		t.Fatal(err)
	}
	observation.ProjectRoot = t.TempDir()
	if err := binding.settle(ctx, observe, false); !errors.Is(err, ErrProviderUpdateStale) {
		t.Fatalf("activation with changed project: %v", err)
	}
	observation = release
	fixture.writeDisk("1.0.0")
	if err := binding.settle(ctx, observe, false); !errors.Is(err, ErrProviderUpdateStale) {
		t.Fatalf("activation with changed installed release: %v", err)
	}
}

func TestMarketplaceProviderComponentsLeavePreparedButUntrustedPending(t *testing.T) {
	ctx, fixture, release := newMarketplaceProviderFixture(t)
	owner := fixture.owner()
	owner.RequiredComponents = []string{"managed-component"}
	var preparations int
	owner.VerifyComponent = func(context.Context, string, ProviderUpdateRelease, string) (ProviderUpdateComponentState, error) {
		if preparations == 0 {
			return ProviderUpdateComponentMissing, nil
		}
		return ProviderUpdateComponentUnverified, ErrTrailCodexHookTrustPending
	}
	owner.PrepareComponent = func(context.Context, string, ProviderUpdateRelease, string) error {
		preparations++
		return nil
	}
	host := MarketplaceProviderComponentHost(func(context.Context, api.MarketplaceProviderRelease) (ProviderUpdateOwner, error) { return owner, nil })
	observe := func(context.Context) (api.MarketplaceProviderRelease, error) { return release, nil }
	for range 2 {
		if _, err := host.bind(ctx, observe); !errors.Is(err, ErrTrailCodexHookTrustPending) {
			t.Fatalf("untrusted preparation returned %v", err)
		}
	}
	if preparations != 1 || len(fixture.effects) != 0 {
		t.Fatalf("retry repeated effects: preparations=%d, package effects=%v", preparations, fixture.effects)
	}
}
