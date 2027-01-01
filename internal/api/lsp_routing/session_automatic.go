package lsp_routing

import (
	"context"
	"errors"
	"strings"

	"mcp-local-hub/internal/api"
)

// AutomaticProjectTarget is one live routing generation. Both joins hold that
// exact generation. Only JoinBoundOperation can grant a tool call.
type AutomaticProjectTarget struct {
	RegistrationID     string
	Port               int
	JoinOperation      func(context.Context) (func(context.Context) error, error)
	JoinBoundOperation func(context.Context, api.ProjectOperationBinding) (api.ProjectOperationGrant, func(context.Context) error, error)
}

var errAutomaticProjectTarget = errors.New("invalid automatic LSP project target")

// AcquireAutomaticConsumer shares a consumer open among concurrent tool calls.
// The first accepted hold pins the registration ID, while a subsequent cold
// open for that ID may return a different port.
func (p *ProjectSession) AcquireAutomaticConsumer(ctx context.Context, open func(context.Context, string) (AutomaticProjectTarget, func(), error)) (AutomaticProjectTarget, error) {
	if open == nil {
		return AutomaticProjectTarget{}, errAutomaticProjectTarget
	}
	target, _, err := p.acquireProjectConsumer(ctx, projectRegistration{automatic: true}, func(ctx context.Context, expectedID string) (AutomaticProjectTarget, func(), error) {
		target, release, err := open(ctx, expectedID)
		if err != nil {
			return AutomaticProjectTarget{}, release, err
		}
		if expectedID != "" && expectedID != target.RegistrationID {
			return AutomaticProjectTarget{}, release, ErrProjectSessionRegistration
		}
		if target.RegistrationID == "" || target.RegistrationID != strings.TrimSpace(target.RegistrationID) ||
			target.Port <= 0 || target.Port > 65535 || target.JoinOperation == nil || release == nil {
			return AutomaticProjectTarget{}, release, errAutomaticProjectTarget
		}
		return target, release, nil
	})
	return target, err
}

// AutomaticPinned reports the automatic registration mode of this live
// session, including when its consumer has gone idle.
func (p *ProjectSession) AutomaticPinned() bool {
	s := p.router
	s.mu.Lock()
	defer s.mu.Unlock()
	pinned := p.binding.registration
	return s.sessions[p.sessionID] == p.binding && pinned != nil && pinned.automatic
}

// OrdinaryProjectPinned reports whether this live session has an ordinary
// registration and port pin. The pin persists after its consumer goes idle.
func (p *ProjectSession) OrdinaryProjectPinned() bool {
	s := p.router
	s.mu.Lock()
	defer s.mu.Unlock()
	pinned := p.binding.registration
	return s.sessions[p.sessionID] == p.binding && pinned != nil && !pinned.automatic
}

// BorrowAutomaticNotification returns a live target for a detached forward.
// The caller finishes the borrow after forwarding. A closed or idle session
// offers no target, and a successful borrow never opens a consumer.
func (p *ProjectSession) BorrowAutomaticNotification() (AutomaticProjectTarget, func(), bool) {
	s := p.router
	b := p.binding
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sessions[p.sessionID] != b || b.idleReleaseDue {
		return AutomaticProjectTarget{}, nil, false
	}
	current := b.consumer
	if current == nil || !current.registration.automatic || !current.retained || current.release == nil {
		return AutomaticProjectTarget{}, nil, false
	}
	b.notifications++
	finished := false
	finish := func() {
		s.mu.Lock()
		if finished {
			s.mu.Unlock()
			return
		}
		finished = true
		b.notifications--
		var release func()
		if b.notifications == 0 && s.sessions[p.sessionID] != b && b.consumer == current {
			release = s.claimConsumerReleaseLocked(b, current)
		}
		s.mu.Unlock()
		if release != nil {
			release()
		}
	}
	return current.target, finish, true
}
