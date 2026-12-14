package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"mcp-local-hub/internal/process"
	"time"
)

type HTTPHostEndpointReleaseSnapshot struct {
	Attempted, NoEndpointAcquisition, Complete bool
	Error                                      error
	PriorMembershipChange                      *process.OriginalJobMemberSnapshotV1      `json:"prior_membership_change,omitempty"`
	PriorMembershipClose                       *process.OriginalJobMemberCloseSnapshotV1 `json:"prior_membership_close,omitempty"`
}

type httpHostStartupMemberChange struct {
	start   *HTTPHostStartReceipt
	source  process.OriginalJobMemberSource
	members *process.OriginalJobMemberObservation
	close   *process.OriginalJobMemberCloseObservation
}

// ObserveOriginalListenerMembers samples the preparing host's original Job. A
// live membership change can receive one new sample after its original close.
func (h *HTTPHost) ObserveOriginalListenerMembers(ctx context.Context, start *HTTPHostStartReceipt) (process.OriginalJobMemberSource, *process.OriginalJobMemberObservation, error) {
	if err := start.ValidateOriginalHost(ctx, h); err != nil {
		return nil, nil, err
	}
	h.mu.Lock()
	p := h.prepared
	// A refused concurrent StartObserved also returns a receipt owned by h.
	// Only the active listener ticket can read the published creator.
	if h.stopped || p == nil || !p.acceptsListenerObservation(start) ||
		!start.StartAttempted || !start.OriginalStart.Complete() || p.original == nil {
		h.mu.Unlock()
		return nil, nil, errors.New("HTTPHOST_ORIGINAL_LISTENER_START_UNAVAILABLE")
	}
	creator := p.original
	h.mu.Unlock()
	source, err := creator.OriginalMemberSource(ctx)
	if err != nil {
		return nil, nil, err
	}
	members, err := source.ObserveOriginalMembers(ctx)
	if err != nil {
		proof := members.ClosedMembershipChange(source)
		if proof == nil {
			return source, members, err
		}
		h.mu.Lock()
		retry := !h.stopped && h.prepared == p && p.original == creator && ctx.Err() == nil &&
			p.retainStartupMemberChange(&httpHostStartupMemberChange{start, source, members, proof})
		h.mu.Unlock()
		if !retry {
			return source, members, err
		}
		// Both samples use the exact source returned by this creator.
		members, err = source.ObserveOriginalMembers(ctx)
		if err != nil {
			return source, members, err
		}
	}
	h.mu.Lock()
	same := !h.stopped && h.prepared == p && p.original == creator && p.acceptsListenerObservation(start)
	h.mu.Unlock()
	if !same {
		return source, members, errors.New("HTTPHOST_ORIGINAL_LISTENER_SOURCE_CHANGED")
	}
	return source, members, ctx.Err()
}

// Listener acquisition and its final close check this window under the host lock.
func (p *httpHostPreparedState) acceptsListenerObservation(start *HTTPHostStartReceipt) bool {
	if p.endpointStart != start || p.endpointDone == nil {
		return false
	}
	select {
	case <-p.endpointDone:
		return false
	default:
		return true
	}
}

func (p *httpHostPreparedState) retainStartupMemberChange(change *httpHostStartupMemberChange) bool {
	if !p.acceptsListenerObservation(change.start) || p.startupMemberChange != nil {
		return false
	}
	p.startupMemberChange = change
	return true
}

type HTTPHostEndpointReleaseObservation struct {
	owner    *HTTPHost
	state    *httpHostPreparedState
	start    *HTTPHostStartReceipt
	evidence MCPOriginalHostEndpointEvidence
	proof    *process.OriginalJobMemberCloseObservation
	prior    *httpHostStartupMemberChange
	view     HTTPHostEndpointReleaseSnapshot
}

func (o *HTTPHostEndpointReleaseObservation) Snapshot() HTTPHostEndpointReleaseSnapshot {
	if o == nil {
		return HTTPHostEndpointReleaseSnapshot{}
	}
	v := o.view
	if change := o.prior; change != nil {
		memberSnapshot, closeSnapshot := change.members.Snapshot(), change.close.Snapshot()
		v.PriorMembershipChange, v.PriorMembershipClose = &memberSnapshot, &closeSnapshot
	}
	return v
}
func (o *HTTPHostEndpointReleaseObservation) complete() bool {
	return o != nil && o.owner != nil && o.state != nil && o.state.endpointRelease == o && o.view.Complete && o.view.Error == nil
}
func (o *HTTPHostEndpointReleaseObservation) Validate(ctx context.Context, h *HTTPHost, start *HTTPHostStartReceipt) error {
	if ctx == nil || ctx.Err() != nil || o == nil || o.owner != h || start == nil || o.start == nil || start.OriginalStart != o.start.OriginalStart || !o.complete() {
		return errors.New("HTTPHOST_ENDPOINT_RELEASE_UNQUALIFIED")
	}
	return nil
}
func (p *httpHostPreparedState) finishEndpointAcquisition(h *HTTPHost) {
	p.endpointDoneOnce.Do(func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		close(p.endpointDone)
	})
}
func originalHostStartSHA(start *HTTPHostStartReceipt) (string, error) {
	if start == nil || start.OriginalStart == nil {
		return "", errors.New("HTTPHOST_ENDPOINT_ORIGINAL_START_MISSING")
	}
	raw, err := json.Marshal(start.OriginalStart.Identity())
	if err != nil {
		return "", err
	}
	return qualificationSHA(raw), nil
}
func (h *HTTPHost) ReleaseOriginalEndpointObserved(ctx context.Context) (*HTTPHostEndpointReleaseObservation, error) {
	if h == nil || ctx == nil {
		return nil, errors.New("HTTPHOST_ENDPOINT_RELEASE_CONTEXT_MISSING")
	}
	h.mu.Lock()
	p := h.prepared
	h.mu.Unlock()
	if p == nil {
		return nil, errors.New("HTTPHOST_ENDPOINT_RELEASE_OWNER_MISSING")
	}
	select {
	case <-p.acquisitionDone:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	select {
	case <-p.endpointDone:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	p.endpointReleaseOnce.Do(func() {
		o := &HTTPHostEndpointReleaseObservation{owner: h, state: p, start: p.endpointStart, evidence: p.endpoint, prior: p.startupMemberChange, view: HTTPHostEndpointReleaseSnapshot{Attempted: true}}
		if p.endpoint == nil {
			o.view.NoEndpointAcquisition = !p.endpointAttempted
			if p.endpointAttempted {
				o.view.Error = errors.New("HTTPHOST_PARTIAL_ENDPOINT_OWNER_UNAVAILABLE")
			}
		} else {
			var closeErr error
			o.proof, closeErr = p.endpoint.CloseObserved(ctx)
			startSHA, bindErr := originalHostStartSHA(p.endpointStart)
			o.view.Error = errors.Join(closeErr, bindErr, p.endpoint.ValidateOriginalClose(ctx, o.proof, startSHA))
		}
		if prior := o.prior; prior != nil {
			if prior.start != p.endpointStart || prior.close == nil || prior.members.ClosedMembershipChange(prior.source) != prior.close {
				o.view.Error = errors.Join(o.view.Error, errors.New("HTTPHOST_PRIOR_MEMBERSHIP_CLOSE_UNQUALIFIED"))
			}
		}
		o.view.Error = errors.Join(o.view.Error, ctx.Err())
		o.view.Complete = o.view.Error == nil
		p.endpointRelease = o
	})
	return p.endpointRelease, p.endpointRelease.view.Error
}

var errPreparedChildExitedBeforeListener = errors.New("subprocess exited before original listener ready")

func (h *HTTPHost) waitForPreparedOriginalListener(ctx context.Context, p *httpHostPreparedState, start *HTTPHostStartReceipt) error {
	end := time.Now().Add(h.cfg.HealthTimeout)
	if deadline, ok := ctx.Deadline(); ok && deadline.Before(end) {
		end = deadline
	}
	work, cancel := context.WithDeadline(ctx, end)
	defer cancel()
	defer p.finishEndpointAcquisition(h)
	for {
		if err := work.Err(); err != nil {
			return err
		}
		h.mu.Lock()
		p.endpointAttempted = true
		p.endpointStart = start
		h.mu.Unlock()
		evidence, err := p.ticket.ObserveOriginalListener(work, h, start)
		h.mu.Lock()
		p.endpoint = evidence
		h.mu.Unlock()
		if err == nil {
			if evidence == nil {
				return errors.New("HTTPHOST_ORIGINAL_LISTENER_EVIDENCE_MISSING")
			}
			start.endpoint = evidence
			return nil
		}
		var notListening OriginalListenerNotListeningEvidence
		if !errors.As(err, &notListening) || notListening.ValidateOriginalNotListening(work, h, start) != nil {
			return err
		}
		timer := time.NewTimer(200 * time.Millisecond)
		select {
		case <-work.Done():
			timer.Stop()
			return errors.Join(err, work.Err())
		case <-h.childExited:
			timer.Stop()
			return errors.Join(err, errPreparedChildExitedBeforeListener)
		case <-timer.C:
		}
		if !time.Now().Before(end) {
			return fmt.Errorf("original listener not ready after %v: %w", h.cfg.HealthTimeout, err)
		}
	}
}
