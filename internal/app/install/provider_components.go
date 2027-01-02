package install

import (
	"context"
	"fmt"
	"slices"

	"mcp-local-hub/internal/api"
)

// MarketplaceProviderComponentHost resolves the qualified owner of the release
// and project observed inside this Marketplace operation. Resolution is read-only.
// The host supplies independent package observations and a declared component
// catalogue, including an explicitly empty catalogue where appropriate.
// Package and component reads also run under the activation owner's leases
// and must not attempt to acquire those same leases.
type MarketplaceProviderComponentHost func(context.Context, api.MarketplaceProviderRelease) (ProviderUpdateOwner, error)

type marketplaceProviderComponentBinding struct {
	release api.MarketplaceProviderRelease
	owner   ProviderUpdateOwner
}

func (h MarketplaceProviderComponentHost) check(ctx context.Context, observer api.MarketplaceProviderComponentObserver) (api.MarketplaceProviderComponentCheck, error) {
	binding, err := h.bind(ctx, observer.Observe)
	if err != nil {
		return nil, err
	}
	return func(ctx context.Context, observer api.MarketplaceProviderComponentObserver) error {
		return binding.settle(ctx, observer.Observe, false)
	}, nil
}

func (h MarketplaceProviderComponentHost) bind(ctx context.Context, observe func(context.Context) (api.MarketplaceProviderRelease, error)) (marketplaceProviderComponentBinding, error) {
	release, err := observe(ctx)
	if err != nil {
		return marketplaceProviderComponentBinding{}, err
	}
	owner, err := h(ctx, release)
	if err != nil {
		return marketplaceProviderComponentBinding{}, err
	}
	if owner.ObservePackage == nil {
		return marketplaceProviderComponentBinding{}, fmt.Errorf("%w: provider package owner unavailable", ErrProviderUpdateEvidence)
	}
	if owner.componentProjectRoot != "" && owner.componentProjectRoot != release.ProjectRoot {
		return marketplaceProviderComponentBinding{}, fmt.Errorf("%w: Marketplace provider component owner belongs to another project", ErrProviderUpdateStale)
	}
	owner.RequiredComponents = slices.Clone(owner.RequiredComponents)
	binding := marketplaceProviderComponentBinding{release: release, owner: owner}
	if err := binding.settle(ctx, observe, true); err != nil {
		return marketplaceProviderComponentBinding{}, err
	}
	return binding, nil
}

func (b marketplaceProviderComponentBinding) settle(ctx context.Context, observe func(context.Context) (api.MarketplaceProviderRelease, error), prepare bool) error {
	owner := b.owner
	owner.ObservePackage = func(ctx context.Context) (ProviderUpdatePackage, error) {
		pack, err := b.owner.ObservePackage(ctx)
		if err != nil {
			return ProviderUpdatePackage{}, err
		}
		current, err := observe(ctx)
		if err != nil {
			return ProviderUpdatePackage{}, err
		}
		if current != b.release {
			return ProviderUpdatePackage{}, fmt.Errorf("%w: Marketplace provider release or project changed", ErrProviderUpdateStale)
		}
		return pack, nil
	}
	if !prepare {
		owner.PrepareComponent = nil
	}
	pin := ProviderUpdatePackage{
		Installation: b.release.Installation,
		Target:       ProviderUpdateRelease{Source: b.release.Source, Version: b.release.Version},
	}
	// Apply enables the owner's current observations. Without the preparation
	// operation the same owner verifies the catalogue without modifying it.
	_, err := owner.SettleProviderComponents(ctx, ProviderUpdateOptions{Apply: true}, pin)
	return err
}
