package buildinfo

import (
	"errors"
	"strings"
	"testing"
)

func TestPublisherSourcePurposeCannotCrossConsumers(t *testing.T) {
	oldVersion, oldCommit, oldDate := version, commit, date
	oldEpoch, oldPurpose := publisherSourceEpoch, publisherSourcePurpose
	t.Cleanup(func() {
		version, commit, date = oldVersion, oldCommit, oldDate
		publisherSourceEpoch, publisherSourcePurpose = oldEpoch, oldPurpose
	})
	version, commit, date = "0.4.65", strings.Repeat("a", 40), "2026-12-03T00:00:00Z"
	publisherSourceEpoch = strings.Repeat("b", 64)

	// Old ordinary builders omit purpose. Their issued source remains valid.
	publisherSourcePurpose = ""
	ordinary, err := CurrentPublisherSource()
	if err != nil || ordinary.Purpose() != PublisherPurposeProduct {
		t.Fatalf("ordinary source: %v", err)
	}
	if _, err = CurrentIntegrationPublisherSource(); !errors.Is(err, ErrPublisherSourcePurpose) {
		t.Fatalf("ordinary source gained integration authority: %v", err)
	}

	publisherSourcePurpose = string(PublisherPurposeIntegration)
	integration, err := CurrentIntegrationPublisherSource()
	if err != nil || integration.Purpose() != PublisherPurposeIntegration {
		t.Fatalf("integration source: %v", err)
	}
	if _, err = CurrentPublisherSource(); !errors.Is(err, ErrPublisherSourcePurpose) {
		t.Fatalf("integration source gained ordinary authority: %v", err)
	}
	if err = ordinary.Validate(publisherSourceEpoch); !errors.Is(err, ErrPublisherSourcePurpose) {
		t.Fatalf("stale ordinary observation crossed purpose: %v", err)
	}
	if err = integration.Validate(publisherSourceEpoch); err != nil {
		t.Fatalf("current integration observation: %v", err)
	}
	publisherSourcePurpose = ""
	if err = integration.Validate(publisherSourceEpoch); !errors.Is(err, ErrPublisherSourcePurpose) {
		t.Fatalf("integration observation survived rollback to ordinary purpose: %v", err)
	}

	publisherSourcePurpose = "unknown-integration-v2"
	for _, issue := range []func() (*PublisherSourceObservation, error){CurrentPublisherSource, CurrentIntegrationPublisherSource} {
		if _, err = issue(); !errors.Is(err, ErrPublisherSourcePurpose) {
			t.Fatalf("unknown purpose was accepted: %v", err)
		}
	}
	if err = (&PublisherSourceObservation{}).Validate(publisherSourceEpoch); !errors.Is(err, ErrPublisherSourceUnmarked) {
		t.Fatalf("unissued source observation was accepted: %v", err)
	}
}
