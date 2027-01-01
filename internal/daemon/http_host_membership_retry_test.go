//go:build windows

package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

type membershipTestTicket struct {
	release  string
	terminal HTTPHostTerminalReceipt
}

func (p *membershipTestTicket) BeforeCreate(context.Context, HTTPHostPreparedInput) (HTTPHostPreparedTicket, error) {
	return p, nil
}

func (*membershipTestTicket) Started(context.Context, HTTPHostStartReceipt) error { return nil }
func (p *membershipTestTicket) Terminal(_ context.Context, terminal HTTPHostTerminalReceipt) error {
	p.terminal = terminal
	return nil
}

func (p *membershipTestTicket) ObserveOriginalListener(_ context.Context, _ *HTTPHost, start *HTTPHostStartReceipt) (MCPOriginalHostEndpointEvidence, error) {
	if !start.OriginalStart.Complete() {
		return nil, errors.New("fixture lost its original start")
	}
	// Let the original child exit only after its live start was observed.
	if err := os.WriteFile(p.release, nil, 0600); err != nil {
		return nil, err
	}
	return nil, p
}

func (*membershipTestTicket) Error() string { return "fixture child has no listener" }
func (*membershipTestTicket) ValidateOriginalNotListening(ctx context.Context, _ *HTTPHost, _ *HTTPHostStartReceipt) error {
	return ctx.Err()
}

type startupMembershipPollTicket struct {
	membershipTestTicket
	observe func() (MCPOriginalHostEndpointEvidence, error)
}

type concurrentStartAdmission struct {
	membershipTestTicket
	entered chan struct{}
	proceed chan struct{}
}

func (a *concurrentStartAdmission) BeforeCreate(ctx context.Context, _ HTTPHostPreparedInput) (HTTPHostPreparedTicket, error) {
	close(a.entered)
	select {
	case <-a.proceed:
		return &a.membershipTestTicket, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func TestPreparedListenerRejectsConcurrentStartReceipt(t *testing.T) {
	dir := t.TempDir()
	system, err := windows.GetSystemDirectory()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	end, err := PreparedHTTPHostStartupCleanupDeadline(ctx)
	if err != nil {
		t.Fatal(err)
	}
	a := &concurrentStartAdmission{entered: make(chan struct{}), proceed: make(chan struct{})}
	a.release = filepath.Join(dir, "release.marker")
	host, err := NewHTTPHost(HTTPHostConfig{
		Command: filepath.Join(system, "cmd.exe"), Args: []string{"/d", "/q", "/c", "exit", "23"},
		WorkingDir: dir, UpstreamPort: 1, LogPath: filepath.Join(dir, "host.log"),
		PreparedAdmission: a, PreparedStartupCleanupDeadline: end,
	})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan HTTPHostStartReceipt, 1)
	go func() {
		first, _ := host.StartObserved(ctx)
		done <- first
	}()
	select {
	case <-a.entered:
	case <-ctx.Done():
		<-done
		t.Fatal(ctx.Err())
	}
	second, duplicateErr := host.StartObserved(ctx)
	if duplicateErr == nil || second.ValidateOriginalHost(ctx, host) != nil {
		close(a.proceed)
		<-done
		t.Fatal("expected a refused second start on the same host")
	}
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		<-a.proceed
		source, members, err := host.ObserveOriginalListenerMembers(ctx, &second)
		if err == nil || source != nil || members != nil {
			t.Error("a refused start acquired listener members")
		}
		// Canceled calls inspect the creator while it is being published
		// without acquiring native member handles of their own.
		stopped, stop := context.WithCancel(ctx)
		stop()
		if src, err := host.OriginalMemberSource(stopped); src != nil || err == nil {
			t.Error("canceled source request succeeded")
		}
		if observation, err := host.ObserveOriginalMembers(stopped); observation != nil || err == nil {
			t.Error("canceled member observation succeeded")
		}
	}()
	close(a.proceed)
	first := <-done
	<-readDone
	if !first.StartAttempted || !a.terminal.RootWait.Known || a.terminal.RootWait.ExitCode != 23 ||
		!a.terminal.NativeSettlement.Complete() || !a.terminal.IOSettlement.Complete() {
		t.Fatal("first start did not retain and settle its original process and streams")
	}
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
	lastEndpoint := &qualificationEndpointBindingProbe{}
	stop := errors.New("second change during startup")
	calls := 0
	ticket.observe = func() (MCPOriginalHostEndpointEvidence, error) {
		calls++
		if calls == 1 {
			if !state.retainStartupMemberChange(first) {
				t.Fatal("startup did not retain its first observation")
			}
			return &qualificationEndpointBindingProbe{}, &ticket.membershipTestTicket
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
	other := &httpHostPreparedState{endpointStart: &HTTPHostStartReceipt{}, endpointDone: make(chan struct{})}
	if other.retainStartupMemberChange(first) || other.startupMemberChange != nil {
		t.Fatal("another startup admitted a foreign observation")
	}
	finished := &httpHostPreparedState{endpointStart: start, endpointDone: make(chan struct{})}
	finished.finishEndpointAcquisition(host)
	if finished.retainStartupMemberChange(first) || finished.startupMemberChange != nil || release.prior != first {
		t.Fatal("an ended acquisition modified the evidence of an earlier release")
	}
}
