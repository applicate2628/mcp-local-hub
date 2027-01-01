package cli

import (
	"errors"
	"testing"
)

func TestAutomaticProjectProxyReadinessRequiresItsOwnPostBindProof(t *testing.T) {
	var fixture, first, second automaticCreatorTicket
	if err := fixture.checkProxyBindForReadiness(); err != nil {
		t.Fatalf("a creator without an issued proxy selector was blocked: %v", err)
	}
	first.proxyRequired.Store(true)
	second.proxyRequired.Store(true)
	if err := first.checkProxyBindForReadiness(); !errors.Is(err, errAutomaticProjectProxyBindPending) {
		t.Fatalf("an issued selector alone permitted readiness: %v", err)
	}
	first.proxyClaimed.Store(true)
	if err := first.checkProxyBindForReadiness(); !errors.Is(err, errAutomaticProjectProxyBindPending) {
		t.Fatalf("bootstrap authorization alone permitted readiness: %v", err)
	}
	second.proxyClaimed.Store(true)
	second.proxyBound.Store(true)
	if err := first.checkProxyBindForReadiness(); !errors.Is(err, errAutomaticProjectProxyBindPending) {
		t.Fatalf("another creator's bind proof permitted readiness: %v", err)
	}
	if err := second.checkProxyBindForReadiness(); err != nil {
		t.Fatalf("the original creator's bind proof was refused: %v", err)
	}
}
