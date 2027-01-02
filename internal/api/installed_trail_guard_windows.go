package api

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"

	"golang.org/x/sys/windows"

	"mcp-local-hub/internal/clients"
	"mcp-local-hub/internal/process"
)

// WithInputsHeld revalidates an observed runtime, then retains its physical
// input files and their named directory chains until run and final validation
// finish. run must settle its effects before returning. Directory handles
// prevent replacement of existing names, while fresh validation detects new
// entries that remain in the namespace. The held module paths include only
// files covered by publisher evidence.
func (p *ConnectedTrailPackage) WithInputsHeld(ctx context.Context, run func(context.Context) error) (retErr error) {
	if p == nil || p.proof == nil || p.proof.revalidate == nil || p.proof.packagePin != p.pin() || ctx == nil || run == nil {
		return ErrConnectedTrailPackageUnverified
	}
	guard := connectedTrailInputGuard{root: p.Installation, entries: make(map[string]connectedTrailHeldEntry)}
	defer func() {
		if op, _ := ctx.Value(connectedTrailInitOperationKey{}).(*connectedTrailInitOperation); op != nil && op.original != nil {
			op.closeInputs = guard.close
			return
		}
		retErr = errors.Join(retErr, guard.close())
	}()
	if err := guard.acquire(ctx, p); err != nil {
		return errors.Join(ErrConnectedTrailPackageUnverified, err)
	}
	heldCtx := context.WithValue(ctx, connectedTrailInputGuardKey{}, &guard)
	if err := p.Validate(heldCtx); err != nil {
		return err
	}
	for _, relative := range p.proof.files {
		if entry, found := guard.entries[relative]; !found || entry.directory {
			return errors.Join(ErrConnectedTrailPackageUnverified, errors.New("publisher-qualified Trail file is missing from the held inputs"))
		}
	}
	guard.files = slices.Clone(p.proof.files)
	runErr := run(heldCtx)
	return errors.Join(runErr, p.Validate(heldCtx))
}

// HeldTrailModulePaths returns the publisher-qualified relative file names for
// the exact installation in an active WithInputsHeld callback.
func HeldTrailModulePaths(ctx context.Context, installation string) ([]string, error) {
	if ctx == nil || ctx.Err() != nil {
		return nil, ErrConnectedTrailPackageUnverified
	}
	guard, _ := ctx.Value(connectedTrailInputGuardKey{}).(*connectedTrailInputGuard)
	if guard == nil || guard.root != installation || guard.closed.Load() || len(guard.files) == 0 {
		return nil, ErrConnectedTrailPackageUnverified
	}
	return slices.Clone(guard.files), nil
}

type connectedTrailInputGuardKey struct{}
type connectedTrailInitOperationKey struct{}

type connectedTrailHeldEntry struct {
	device, fileID string
	directory      bool
}

type connectedTrailInputGuard struct {
	root    string
	entries map[string]connectedTrailHeldEntry
	handles connectedTrailHandles
	files   []string
	closed  atomic.Bool
}

func (g *connectedTrailInputGuard) close() error {
	g.closed.Store(true)
	return g.handles.close()
}

// WithConnectedTrailInitCustody reserves the API's original-operation owner
// before an installed-project init can start. An incomplete original stays
// in that owner after the request returns.
func (a *API) WithConnectedTrailInitCustody(ctx context.Context, root string, p *ConnectedTrailPackage, run func(context.Context) error) (retErr error) {
	if a == nil || ctx == nil || p == nil || run == nil {
		return ErrConnectedTrailPackageUnverified
	}
	if ctx.Value(connectedTrailInitOperationKey{}) != nil {
		return ErrConnectedTrailPackageUnverified
	}
	canonical, err := CanonicalWorkspacePath(root)
	if err != nil || canonical != root {
		return ErrConnectedTrailPackageUnverified
	}
	if _, bounded := ctx.Deadline(); !bounded {
		return ErrConnectedTrailPackageUnverified
	}
	workCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	op := &connectedTrailInitOperation{cancel: cancel}
	key := "connected-trail-init:" + fmt.Sprintf("%x", sha256.Sum256([]byte(clients.CanonicalProjectKey(root))))
	c := &a.stdioBridgeAdmissions
	c.mu.Lock()
	if c.closed || ctx.Err() != nil {
		c.mu.Unlock()
		return errors.Join(ErrConnectedTrailPackageUnverified, ctx.Err())
	}
	if current := c.entries[key]; current != nil {
		c.mu.Unlock()
		return a.ownedOperationUnsettled(current, errors.New("connected Trail init already has an owner"))
	}
	if c.entries == nil {
		c.entries = make(map[string]*stdioBridgeAdmissionOwner)
	}
	entry := &stdioBridgeAdmissionOwner{task: key, trailInit: op, active: true}
	c.entries[key] = entry
	c.notifyLocked()
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if op.original == nil {
			delete(c.entries, key)
		} else {
			entry.active = false
			entry.cause = retErr
			retErr = a.ownedOperationUnsettled(entry, retErr)
		}
		c.notifyLocked()
	}()
	return p.WithInputsHeld(context.WithValue(workCtx, connectedTrailInitOperationKey{}, op), run)
}

// RequireTrailInitCustody verifies that the scoped callback can retain an
// original process and its input guards before the command is started.
func RequireTrailInitCustody(ctx context.Context, installation string) error {
	if ctx == nil || ctx.Err() != nil {
		return ErrConnectedTrailPackageUnverified
	}
	op, _ := ctx.Value(connectedTrailInitOperationKey{}).(*connectedTrailInitOperation)
	guard, _ := ctx.Value(connectedTrailInputGuardKey{}).(*connectedTrailInputGuard)
	if op == nil || op.original != nil || guard == nil || guard.closed.Load() || guard.root != installation {
		return ErrConnectedTrailPackageUnverified
	}
	return nil
}

type connectedTrailInitOriginal struct {
	initial     process.ForegroundResult
	native      process.ContainedNativeSnapshot
	root        process.OriginalRootWait
	settlement  *process.ContainedProcessSettlement
	closeLoader func(process.ContainedNativeSnapshot) (receiptErr, closeErr error)
	receiptErr  error
	closeErr    error
}

// RetainTrailInitOriginal transfers the original process capability and
// loader together. Transfer remains available after request cancellation.
// The settlement owner only closes inputs after the original process receipt.
func RetainTrailInitOriginal(ctx context.Context, result process.ForegroundResult, native *process.ContainedNativeSnapshot,
	root *process.OriginalRootWait, settled *process.ContainedProcessSettlement, closeLoader func(process.ContainedNativeSnapshot) (error, error)) (bool, error) {
	if result.Settlement.Complete() || settled.Complete() {
		return false, nil
	}
	if ctx == nil || closeLoader == nil || result.Original == nil {
		return false, ErrConnectedTrailPackageUnverified
	}
	op, _ := ctx.Value(connectedTrailInitOperationKey{}).(*connectedTrailInitOperation)
	guard, _ := ctx.Value(connectedTrailInputGuardKey{}).(*connectedTrailInputGuard)
	if op == nil || op.original != nil || guard == nil || guard.closed.Load() {
		return false, ErrConnectedTrailPackageUnverified
	}
	original := &connectedTrailInitOriginal{
		initial: result, native: result.Native, root: result.Root,
		settlement: result.Settlement, closeLoader: closeLoader,
	}
	if native != nil {
		original.native = *native
	}
	if root != nil {
		original.root = *root
	}
	if settled != nil {
		original.settlement = settled
	}
	op.original = original
	return true, nil
}

func (original *connectedTrailInitOriginal) settleOriginal(ctx context.Context) (bool, error, error) {
	ctx, cancel := context.WithTimeout(ctx, process.RetainedTerminationAllowance())
	defer cancel()
	var err error
	if original.settlement == nil {
		processOwner := original.initial.Original
		if !original.native.NoChildKnown && !original.native.MembersExited {
			original.native, err = processOwner.ObserveOriginal(ctx, false)
		}
		if !original.native.NoChildKnown && !original.root.Known && processOwner.Created() && ctx.Err() == nil {
			original.root = processOwner.WaitOriginalContext(ctx)
			err = errors.Join(err, original.root.Error)
		}
		if !original.native.NoChildKnown && (!original.root.Known || !original.native.MembersExited || !original.native.AccountingKnown || original.native.FinalActive != 0) {
			return false, nil, errors.Join(err, ctx.Err(), errors.New("connected Trail init original exit is unconfirmed"))
		}
		var releaseErr error
		original.settlement, releaseErr = processOwner.ReleaseOriginal()
		err = errors.Join(err, releaseErr)
	}
	if !original.settlement.Complete() {
		return false, nil, errors.Join(err, original.settlement.Snapshot().Error, errors.New("connected Trail init original release is unconfirmed"))
	}
	if original.closeLoader != nil {
		original.receiptErr, original.closeErr = original.closeLoader(original.settlement.Snapshot())
		original.closeLoader = nil
	}
	return true, errors.Join(err, original.receiptErr), original.closeErr
}

func (g *connectedTrailInputGuard) acquire(ctx context.Context, p *ConnectedTrailPackage) error {
	for _, input := range []struct{ name, path string }{
		{"Node", p.NodeExecutable},
		{"Git", p.GitExecutable},
	} {
		h, err := g.handles.openPath(ctx, input.path, false, windows.FILE_SHARE_READ)
		if err != nil {
			return fmt.Errorf("hold verified %s input: %w", input.name, err)
		}
		identity, err := serenaTreeHandleIdentity(h, nil)
		if err != nil || identity.Directory || identity.Links != 1 {
			return errors.Join(err, fmt.Errorf("verified %s input must be an ordinary single-link file", input.name))
		}
		if kind, err := windows.GetFileType(h); err != nil || kind != windows.FILE_TYPE_DISK {
			return errors.Join(err, fmt.Errorf("verified %s input must be a disk file", input.name))
		}
	}
	// Init publishes data beneath Trail home. Retain that directory and its
	// ancestry while leaving data creation and ordinary writes available.
	if _, err := g.handles.openPath(ctx, p.TrailHome, true, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE); err != nil {
		return fmt.Errorf("hold verified Trail home: %w", err)
	}
	root, err := g.handles.openPath(ctx, p.Installation, true, windows.FILE_SHARE_READ)
	if err != nil {
		return fmt.Errorf("hold verified Trail package directory: %w", err)
	}
	return walkConnectedTrailTree(ctx, p.Installation, "", root, &g.handles, func(_ windows.Handle, relative string, identity SerenaTreeObject) error {
		g.entries[relative] = connectedTrailHeldIdentity(identity)
		return nil
	})
}

func connectedTrailHeldIdentity(o SerenaTreeObject) connectedTrailHeldEntry {
	return connectedTrailHeldEntry{device: o.Device, fileID: o.FileID, directory: o.Directory}
}

// A fresh distribution read must only admit names that were held before
// validation. Even the same inode moved into a newly observed name does not
// get the guard's authority unless that exact name was retained.
func checkConnectedTrailHeldEntry(ctx context.Context, root, relative string, identity SerenaTreeObject) error {
	guard, _ := ctx.Value(connectedTrailInputGuardKey{}).(*connectedTrailInputGuard)
	if guard == nil || !strings.EqualFold(guard.root, root) {
		return nil
	}
	if guard.closed.Load() {
		return errors.New("verified Trail input guard has already been released")
	}
	if held, ok := guard.entries[relative]; !ok || held != connectedTrailHeldIdentity(identity) {
		return fmt.Errorf("installed Trail path differs from the retained identity: %q", relative)
	}
	return nil
}
