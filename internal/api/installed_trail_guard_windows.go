package api

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"

	"golang.org/x/sys/windows"
)

// WithInputsHeld revalidates an observed runtime, then retains its physical
// input files and their named directory chains until run and final validation
// finish. run must settle its effects before returning. Directory handles
// prevent replacement of existing names, while fresh validation detects new
// entries that remain in the namespace. The handles do not prohibit creating
// a child under a directory or guarantee publisher provenance for dependencies.
func (p *ConnectedTrailPackage) WithInputsHeld(ctx context.Context, run func(context.Context) error) (retErr error) {
	if p == nil || p.proof == nil || p.proof.revalidate == nil || p.proof.packagePin != p.pin() || ctx == nil || run == nil {
		return ErrConnectedTrailPackageUnverified
	}
	guard := connectedTrailInputGuard{root: p.Installation, entries: make(map[string]connectedTrailHeldEntry)}
	defer func() {
		guard.closed.Store(true)
		retErr = errors.Join(retErr, guard.handles.close())
	}()
	if err := guard.acquire(ctx, p); err != nil {
		return errors.Join(ErrConnectedTrailPackageUnverified, err)
	}
	heldCtx := context.WithValue(ctx, connectedTrailInputGuardKey{}, &guard)
	if err := p.Validate(heldCtx); err != nil {
		return err
	}
	runErr := run(heldCtx)
	return errors.Join(runErr, p.Validate(heldCtx))
}

type connectedTrailInputGuardKey struct{}

type connectedTrailHeldEntry struct {
	device, fileID string
	directory      bool
}

type connectedTrailInputGuard struct {
	root    string
	entries map[string]connectedTrailHeldEntry
	handles connectedTrailHandles
	closed  atomic.Bool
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
