package api

import (
	"context"
	"errors"
	"testing"
)

// This fixture can only receive closes. It deliberately cannot validate or
// issue a native namespace, publisher, policy, or installation capability.
type integrationCloseOnlyPlatform struct {
	calls int
	err   error
}

func (*integrationCloseOnlyPlatform) validate(context.Context) error {
	return errors.New("close-only fixture has no native authority")
}
func (*integrationCloseOnlyPlatform) identities() (SerenaTreeObject, SerenaTreeObject) {
	return SerenaTreeObject{}, SerenaTreeObject{}
}
func (*integrationCloseOnlyPlatform) principalSHA256() string { return "" }
func (p *integrationCloseOnlyPlatform) close() error {
	p.calls++
	return p.err
}

func TestIntegrationStateNamespaceCloseRequiresOriginalSource(t *testing.T) {
	platform := &integrationCloseOnlyPlatform{}
	source := &IntegrationStateNamespaceObservation{platform: platform}
	proof, err := source.CloseObserved()
	if err != nil || proof.Validate(source) != nil || platform.calls != 1 {
		t.Fatalf("original own-handle close was not received: %v", err)
	}
	if proof.Validate(&IntegrationStateNamespaceObservation{platform: platform}) == nil {
		t.Fatal("a different namespace borrowed the original close proof")
	}
	again, err := source.CloseObserved()
	if err != nil || again != proof || platform.calls != 1 {
		t.Fatal("receiving the original close replayed its physical close")
	}
	if source.Validate(context.Background()) == nil || source.Snapshot().Acquired {
		t.Fatal("own-handle closure manufactured namespace acquisition")
	}
}

func TestIntegrationStateNamespaceCloseRetainsOriginalFailure(t *testing.T) {
	cause := errors.New("original close failed")
	platform := &integrationCloseOnlyPlatform{err: cause}
	source := &IntegrationStateNamespaceObservation{platform: platform}
	proof, err := source.CloseObserved()
	again, repeated := source.CloseObserved()
	if !errors.Is(err, cause) || !errors.Is(repeated, cause) || proof != again || platform.calls != 1 {
		t.Fatal("failed original close was substituted or retried")
	}
	if proof.Validate(source) == nil || source.Snapshot().OwnHandlesClosed {
		t.Fatal("failed close became a positive namespace-close observation")
	}
}

func TestIntegrationStateNamespaceClosePreservesActiveConsumer(t *testing.T) {
	platform := &integrationCloseOnlyPlatform{}
	source := &IntegrationStateNamespaceObservation{platform: platform, borrows: 1}
	proof, err := source.CloseObserved()
	if err == nil || proof != nil || platform.calls != 0 || source.Snapshot().OwnHandlesClosed {
		t.Fatal("namespace closed while its original consumer still held a borrow")
	}
}

func TestIntegrationConsumerRetainsNamespaceUntilCompleteClose(t *testing.T) {
	calls := 0
	cause := errors.New("original namespace close failed")
	consumer := &PreparedSerenaConsumerInvocation{integrationRelease: func() error {
		calls++
		return cause
	}}
	view := PreparedSerenaConsumerInvocationCloseSnapshot{Pending: true}
	consumer.receiveIntegrationNamespaceClose(&view)
	if calls != 0 || consumer.integrationRelease == nil || !view.Pending {
		t.Fatal("pending consumer resources released the original namespace")
	}
	view.Complete = true
	consumer.receiveIntegrationNamespaceClose(&view)
	if calls != 1 || consumer.integrationRelease != nil || !errors.Is(view.Error, cause) || view.Complete || !view.Pending {
		t.Fatal("namespace close failure was lost at the consumer close boundary")
	}
	consumer.receiveIntegrationNamespaceClose(&view)
	if calls != 1 {
		t.Fatal("receiving an incomplete result replayed namespace close")
	}
}
