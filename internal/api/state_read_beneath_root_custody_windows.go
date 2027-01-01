//go:build windows

package api

import (
	"sync"

	"golang.org/x/sys/windows"
)

// The two beneath-root Readers also have stateless callers that discard errors.
// Keep failed original owners independently of those errors, until process exit.
// Unknown close failures confer no permission to retry a numeric handle.
var stateReadProcessCustody stateReadHandleCustody

type stateReadHandleCustody struct {
	mu     sync.Mutex
	failed []*serenaTreeHandle
}

func (c *stateReadHandleCustody) admit() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.failed) == 0 {
		return nil
	}
	return newStateFileReadError(StateFileReadErrorUnsafeObjectOrIO, "cleanup-unconfirmed", "", &stateReadCleanupCause{primary: c.failed[0].close.Error})
}

func (c *stateReadHandleCustody) retain(h *serenaTreeHandle) {
	c.mu.Lock()
	defer c.mu.Unlock()
	// closeOnce has completed; its first result will never be changed. This
	// publication is the admission barrier. Previously admitted calls still
	// own their cleanup, even if they begin their native I/O after publication.
	c.failed = append(c.failed, h)
}

type stateReadBeforeCloseFunc func(*serenaTreeHandle, string, string)

// Only one invocation changes these slots. A closed intermediate parent is
// discarded; a failed original is transferred before any caller sees its error.
type stateReadHandles struct {
	custody        *stateReadHandleCustody
	current        *serenaTreeHandle
	other          *serenaTreeHandle
	otherOperation string
	otherComponent string
	closes         []*StateFileReadError
	beforeClose    stateReadBeforeCloseFunc
}

func (r *stateReadHandles) closeRoot(h windows.Handle) error {
	return r.close(&serenaTreeHandle{handle: h}, "close-root", "")
}

func (r *stateReadHandles) close(h *serenaTreeHandle, operation, component string) error {
	if h == nil {
		return nil
	}
	if h.close.Attempted {
		return h.close.Error
	}
	if r.beforeClose != nil {
		r.beforeClose(h, operation, component)
	}
	_, err := h.closeOnce()
	if err != nil {
		// Account by this original owner, not by its error value: two handles
		// may have the same native error. A cached visit never reaches here.
		r.closes = append(r.closes, newStateFileReadError(StateFileReadErrorUnsafeObjectOrIO, operation, component, err))
		r.custody.retain(h)
	}
	return err
}

func (r *stateReadHandles) finish(result []byte, primary error) ([]byte, error) {
	_ = r.close(r.other, r.otherOperation, r.otherComponent)
	_ = r.close(r.current, "close-parent", "")
	if len(r.closes) == 0 {
		return result, primary
	}
	zeroStateSecretBytes(result)
	return nil, stateReadWithCleanupError(primary, r.closes)
}
