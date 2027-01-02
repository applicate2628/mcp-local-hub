package api

import (
	"context"
	"errors"
	"testing"
)

func TestConnectedTrailPackageValidateRequiresMatchingObservation(t *testing.T) {
	p := &ConnectedTrailPackage{NodeExecutable: "selected-node", Version: "1.2.3"}
	if err := p.Validate(t.Context()); !errors.Is(err, ErrConnectedTrailPackageUnverified) {
		t.Fatalf("constructor data was treated as evidence: %v", err)
	}
	calls := 0
	p.proof = &connectedTrailPackageProof{
		packagePin: p.pin(),
		revalidate: func(context.Context) error { calls++; return nil },
	}
	if err := p.Validate(t.Context()); err != nil || calls != 1 {
		t.Fatalf("matching observation did not invoke revalidation: calls=%d, err=%v", calls, err)
	}
	p.NodeExecutable = "different-node"
	if err := p.Validate(t.Context()); !errors.Is(err, ErrConnectedTrailPackageUnverified) || calls != 1 {
		t.Fatalf("mutated observation reached runtime revalidation: calls=%d, err=%v", calls, err)
	}
}

func TestConnectedTrailPackageSessionSharesPublisherProofAcrossProjects(t *testing.T) {
	var session ConnectedTrailPackageSession
	pin := connectedTrailDistributionPin{
		installation: "selected-installation", version: "1.2.3",
		node: connectedTrailFilePin{path: "selected-node.exe", leaf: "selected-node-identity", digest: "selected-node-content"},
	}
	publisherComparisons, localDistributionChecks := 0, 0
	comparePublisher := func(context.Context) (*connectedTrailDistributionProof, error) {
		publisherComparisons++
		return &connectedTrailDistributionProof{revalidate: func(context.Context) error { localDistributionChecks++; return nil }, files: []string{"package.json"}}, nil
	}
	checks := map[string]int{}
	staleRoot := ""
	routeChanged := errors.New("project route changed")
	bind := func(root string, release connectedTrailDistributionPin) (*ConnectedTrailPackage, error) {
		return session.bindProject(t.Context(), &ConnectedTrailPackage{
			NodeExecutable: release.node.path, Installation: release.installation, Version: release.version,
		}, release, func(context.Context) error {
			checks[root]++
			if root == staleRoot {
				return routeChanged
			}
			return nil
		}, comparePublisher)
	}
	first, err := bind("first-project", pin)
	if err != nil {
		t.Fatal(err)
	}
	second, err := bind("second-project", pin)
	if err != nil {
		t.Fatal(err)
	}
	if publisherComparisons != 1 || localDistributionChecks != 2 || checks["first-project"] != 1 || checks["second-project"] != 1 {
		t.Fatalf("publisher comparisons=%d local release checks=%d project checks=%v", publisherComparisons, localDistributionChecks, checks)
	}
	staleRoot = "first-project"
	if err := first.Validate(t.Context()); !errors.Is(err, routeChanged) {
		t.Fatalf("stale route passed shared release check: %v", err)
	}
	if err := second.Validate(t.Context()); err != nil {
		t.Fatalf("independent project route could not validate: %v", err)
	}
	replacement := pin
	replacement.node.leaf = "replacement-node-identity"
	if _, err := bind("replacement-project", replacement); !errors.Is(err, ErrConnectedTrailPackageUnverified) || publisherComparisons != 1 {
		t.Fatalf("replacement received or repeated publisher proof: comparisons=%d err=%v", publisherComparisons, err)
	}
}

func TestConnectedTrailPackageSessionRetainsPublisherFailure(t *testing.T) {
	var session ConnectedTrailPackageSession
	pin := connectedTrailDistributionPin{installation: "selected-installation", version: "1.2.3"}
	publisherComparisons := 0
	failed := errors.New("publisher unavailable")
	compare := func(context.Context) (*connectedTrailDistributionProof, error) {
		publisherComparisons++
		return nil, failed
	}
	for range 2 {
		if _, err := session.publisherAttempt(t.Context(), pin, compare); !errors.Is(err, failed) {
			t.Fatalf("publisher failure changed: %v", err)
		}
	}
	if publisherComparisons != 1 {
		t.Fatalf("publisher called %d times after an error", publisherComparisons)
	}
}
