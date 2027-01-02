package api

import (
	"context"
	"errors"
	"slices"
	"sync"
)

var ErrConnectedTrailPackageUnverified = errors.New("connected Trail package is unverified")

// ConnectedTrailPackageSession shares one publisher comparison among the
// projects of one operation. Its zero value is ready to use and must not be
// copied after use. Each Observe binds the comparison to its own project.
type ConnectedTrailPackageSession struct {
	mu      sync.Mutex
	attempt *connectedTrailDistributionAttempt
}

type connectedTrailFilePin struct {
	path, parent, leaf, digest string
}

type connectedTrailDistributionPin struct {
	installation, version string
	node, metadata, entry connectedTrailFilePin
}

type connectedTrailDistributionAttempt struct {
	pin   connectedTrailDistributionPin
	done  chan struct{}
	proof *connectedTrailDistributionProof
	err   error
}

type connectedTrailDistributionProof struct {
	revalidate func(context.Context) error
	files      []string
}

// ConnectedTrailPackage identifies the physical runtime of one verified
// connected project. Validate checks the original evidence before the caller
// uses these paths in a new operation.
type ConnectedTrailPackage struct {
	NodeExecutable    string
	PackageEntrypoint string
	Installation      string
	Version           string
	GitExecutable     string
	TrailHome         string
	proof             *connectedTrailPackageProof
}

type connectedTrailPackageProof struct {
	packagePin [6]string
	revalidate func(context.Context) error
	files      []string
}

// ObserveConnectedTrailPackage verifies the installed runtime of one project.
func (a *API) ObserveConnectedTrailPackage(ctx context.Context, root string) (*ConnectedTrailPackage, error) {
	var session ConnectedTrailPackageSession
	return session.Observe(ctx, a, root)
}

func (s *ConnectedTrailPackageSession) bindProject(ctx context.Context, result *ConnectedTrailPackage, pin connectedTrailDistributionPin,
	checkProject func(context.Context) error, comparePublisher func(context.Context) (*connectedTrailDistributionProof, error)) (*ConnectedTrailPackage, error) {
	attempt, err := s.publisherAttempt(ctx, pin, comparePublisher)
	if err != nil {
		return nil, errors.Join(ErrConnectedTrailPackageUnverified, err)
	}
	result.proof = &connectedTrailPackageProof{
		packagePin: result.pin(),
		files:      slices.Clone(attempt.proof.files),
		revalidate: func(ctx context.Context) error {
			if err := checkProject(ctx); err != nil {
				return err
			}
			return attempt.proof.revalidate(ctx)
		},
	}
	if err := result.Validate(ctx); err != nil {
		return nil, err
	}
	return result, nil
}

func (s *ConnectedTrailPackageSession) publisherAttempt(ctx context.Context, pin connectedTrailDistributionPin,
	compare func(context.Context) (*connectedTrailDistributionProof, error)) (*connectedTrailDistributionAttempt, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	attempt := s.attempt
	if attempt == nil {
		attempt = &connectedTrailDistributionAttempt{pin: pin, done: make(chan struct{})}
		s.attempt = attempt
		s.mu.Unlock()
		// Keep the outcome even on a failure so every matching project reports
		// it without repeating publisher requests during this operation.
		defer close(attempt.done)
		attempt.proof, attempt.err = compare(ctx)
	} else {
		s.mu.Unlock()
		if attempt.pin != pin {
			return nil, errors.New("installed Trail distribution differs from the operation's selected runtime")
		}
		select {
		case <-attempt.done:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if attempt.err != nil || attempt.proof == nil || attempt.proof.revalidate == nil || len(attempt.proof.files) == 0 {
		return nil, errors.Join(errors.New("installed Trail distribution is unverified"), attempt.err)
	}
	return attempt, ctx.Err()
}

func (p *ConnectedTrailPackage) pin() [6]string {
	return [6]string{p.NodeExecutable, p.PackageEntrypoint, p.Installation, p.Version, p.GitExecutable, p.TrailHome}
}

func (p *ConnectedTrailPackage) Validate(ctx context.Context) error {
	if p == nil || p.proof == nil || p.proof.revalidate == nil || p.proof.packagePin != p.pin() || ctx == nil {
		return ErrConnectedTrailPackageUnverified
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, marketplaceHTTPTimeout)
	defer cancel()
	if err := p.proof.revalidate(ctx); err != nil {
		return errors.Join(ErrConnectedTrailPackageUnverified, err)
	}
	return ctx.Err()
}
