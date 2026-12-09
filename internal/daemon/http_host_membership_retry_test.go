//go:build windows

package daemon

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

type startupMembershipPollTicket struct {
	preparedDiagnosticTicket
	observe func() (MCPOriginalHostEndpointEvidence, error)
}

func (p *startupMembershipPollTicket) ObserveOriginalListener(context.Context, *HTTPHost, *HTTPHostStartReceipt) (MCPOriginalHostEndpointEvidence, error) {
	return p.observe()
}

func TestPreparedListenerRetainsOneMembershipChangeAcrossPolls(t *testing.T) {
	start := &HTTPHostStartReceipt{}
	ticket := &startupMembershipPollTicket{}
	state := &httpHostPreparedState{endpointDone: make(chan struct{}), acquisitionDone: make(chan struct{}), ticket: ticket}
	close(state.acquisitionDone)
	host := &HTTPHost{cfg: HTTPHostConfig{HealthTimeout: 5 * time.Second}, prepared: state}
	start.owner = host
	first := &httpHostStartupMemberChange{start: start}
	later := &httpHostStartupMemberChange{start: start}
	lastEndpoint := &qualificationEndpointFixture{}
	stop := errors.New("second change during startup")
	calls := 0
	ticket.observe = func() (MCPOriginalHostEndpointEvidence, error) {
		calls++
		if calls == 1 {
			if !state.retainStartupMemberChange(first) {
				t.Fatal("startup did not retain its first observation")
			}
			return &qualificationEndpointFixture{}, &ticket.preparedDiagnosticTicket
		}
		if calls != 2 || state.retainStartupMemberChange(later) {
			t.Fatal("later listener poll received a second retry")
		}
		return lastEndpoint, stop
	}
	if err := host.waitForPreparedOriginalListener(t.Context(), state, start); !errors.Is(err, stop) {
		t.Fatalf("final listener result: %v", err)
	}
	if calls != 2 || state.endpoint != lastEndpoint || state.startupMemberChange != first {
		t.Fatal("last listener and first failed observation must both be retained")
	}
	// Neither of these policy fixtures owns native resources. In particular,
	// observing a later endpoint must not qualify the missing first close.
	release, err := host.ReleaseOriginalEndpointObserved(t.Context())
	if release == nil || err == nil || !strings.Contains(err.Error(), "HTTPHOST_PRIOR_MEMBERSHIP_CLOSE_UNQUALIFIED") || release.Snapshot().Complete {
		t.Fatalf("unqualified first close: %v", err)
	}
	other := &httpHostPreparedState{endpointStart: &HTTPHostStartReceipt{}}
	if other.retainStartupMemberChange(first) || other.startupMemberChange != nil {
		t.Fatal("another startup admitted a foreign observation")
	}
	finished := &httpHostPreparedState{endpointStart: start, endpointDone: make(chan struct{})}
	finished.finishEndpointAcquisition(host)
	if finished.retainStartupMemberChange(first) || finished.startupMemberChange != nil || release.prior != first {
		t.Fatal("an ended acquisition modified the evidence of an earlier release")
	}
}
