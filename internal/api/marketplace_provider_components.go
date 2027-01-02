package api

import (
	"context"
	"errors"
	"sync"
)

var (
	errMarketplaceProviderComponentOwnerRequired = errors.New("MARKETPLACE_PROVIDER_COMPONENT_OWNER_REQUIRED")
	errMarketplaceProviderComponentReadRequired  = errors.New("MARKETPLACE_PROVIDER_COMPONENT_READ_REQUIRED")
	errMarketplaceProviderComponentObserverStale = errors.New("MARKETPLACE_PROVIDER_COMPONENT_OBSERVER_STALE")
)

// MarketplaceProviderRelease describes the package and project rechecked by an
// observer. Its values can identify the release to a component owner, but do
// not carry installation authority.
type MarketplaceProviderRelease struct {
	Provider, Installation, Source, Version, ProjectRoot string
}

// MarketplaceProviderComponentObserver rechecks the exact installation and
// project with the original action context, only during its supplied call.
// Its zero value and retained copies cannot observe an installation.
type MarketplaceProviderComponentObserver struct {
	phase *marketplaceProviderComponentPhase
}

func (MarketplaceProviderComponentObserver) String() string {
	return "<private Marketplace provider component observer>"
}

func (o MarketplaceProviderComponentObserver) GoString() string { return o.String() }

func (o MarketplaceProviderComponentObserver) Observe(ctx context.Context) (MarketplaceProviderRelease, error) {
	if o.phase == nil {
		return MarketplaceProviderRelease{}, errMarketplaceProviderComponentObserverStale
	}
	phase := o.phase
	phase.mu.Lock()
	defer phase.mu.Unlock()
	if phase.read == nil {
		return MarketplaceProviderRelease{}, errMarketplaceProviderComponentObserverStale
	}
	release, err := phase.read(ctx)
	if err == nil {
		phase.observed = true
	} else if phase.readErr == nil {
		phase.readErr = err
	}
	return release, err
}

// MarketplaceProviderComponentCheck verifies the same owner's required
// components without preparing them. It must read the newly supplied observer.
type MarketplaceProviderComponentCheck func(context.Context, MarketplaceProviderComponentObserver) error

type marketplaceProviderComponentRead func(context.Context) (MarketplaceProviderRelease, error)

type marketplaceProviderComponentPhase struct {
	mu       sync.Mutex
	read     marketplaceProviderComponentRead
	observed bool
	readErr  error
}

func (p *marketplaceProviderComponentPhase) call(ctx context.Context, check MarketplaceProviderComponentCheck) error {
	defer func() {
		p.mu.Lock()
		p.read = nil
		p.mu.Unlock()
	}()
	return check(ctx, MarketplaceProviderComponentObserver{phase: p})
}

func runMarketplaceProviderComponentPhase(ctx context.Context, read marketplaceProviderComponentRead, check MarketplaceProviderComponentCheck) error {
	phase := &marketplaceProviderComponentPhase{read: read}
	checkErr := phase.call(ctx, check)
	if checkErr == nil && phase.readErr == nil && !phase.observed {
		checkErr = errMarketplaceProviderComponentReadRequired
	}
	// The component owner may have just prepared assets. Recheck the original
	// release and project again before crediting its outcome.
	_, currentErr := read(ctx)
	return errors.Join(checkErr, phase.readErr, currentErr)
}
