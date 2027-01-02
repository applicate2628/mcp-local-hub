//go:build windows

package api

import (
	"context"
	"errors"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
	"mcp-local-hub/internal/process"
)

var (
	errProjectProviderNodeInput   = errors.New("PROJECT_PROVIDER_NODE_INVOCATION_UNQUALIFIED")
	errProjectProviderNodeChanged = errors.New("PROJECT_PROVIDER_NODE_INVOCATION_CHANGED")
)

// The ordinary installation owner supplies these original reads. Neither a
// PATH candidate nor the direct executable runner issues this invocation.
type projectProviderNodeInvocation struct {
	stateFileDigestPrivacy
	self         *projectProviderNodeInvocation
	ctx          context.Context
	node, cli    *stateFileDigestObservation
	prefix, root string
}

func newProjectProviderNodeInvocation(ctx context.Context, node, cli *stateFileDigestObservation, prefix, root string) (*projectProviderNodeInvocation, error) {
	i := &projectProviderNodeInvocation{ctx: ctx, node: node, cli: cli, prefix: prefix, root: root}
	i.self = i
	if err := i.validate(ctx); err != nil {
		return nil, err
	}
	return i, nil
}

func (i *projectProviderNodeInvocation) validate(ctx context.Context) error {
	if i == nil || i.self != i || !sameProjectServiceContext(i.ctx, ctx) ||
		!filepath.IsAbs(i.prefix) || filepath.Clean(i.prefix) != i.prefix ||
		len(filepath.VolumeName(i.prefix)) != 2 || filepath.Dir(i.prefix) == i.prefix ||
		!globalProjectProviderRootMatchesPrefix(i.root, i.prefix) || filepath.Clean(i.root) != i.root {
		return errProjectProviderNodeInput
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	for index, input := range []*stateFileDigestObservation{i.node, i.cli} {
		if input == nil || input.physical == nil {
			return errProjectProviderNodeInput
		}
		view := input.snapshot()
		path := input.physical.path
		names := [...]string{"node.exe", "npm-cli.js"}
		if !filepath.IsAbs(path) || len(filepath.VolumeName(path)) != 2 ||
			!strings.EqualFold(filepath.Base(path), names[index]) || view.ContentSHA256 == nil ||
			input.validate(ctx, path, *view.ContentSHA256) != nil {
			return errProjectProviderNodeInput
		}
	}
	return nil
}

type projectProviderNodeAsset struct {
	original     *stateFileDigestObservation
	parent, leaf windows.Handle
}

// The operation owns this guard, from the first command through settlement.
type projectProviderNodeGuard struct {
	invocation     *projectProviderNodeInvocation
	node, cli      projectProviderNodeAsset
	closeAttempted bool
	closeErr       error
}

func (g *projectProviderNodeGuard) acquire(ctx context.Context) error {
	g.node.original, g.cli.original = g.invocation.node, g.invocation.cli
	for _, asset := range []*projectProviderNodeAsset{&g.node, &g.cli} {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := asset.acquire(); err != nil {
			return errors.Join(errProjectProviderNodeChanged, err)
		}
		if err := recheckProjectProviderNodeAsset(g.invocation.ctx, asset.original); err != nil {
			return err
		}
	}
	return ctx.Err()
}

func (a *projectProviderNodeAsset) acquire() error {
	path := a.original.physical.path
	const directoryAccess = windows.FILE_TRAVERSE | windows.FILE_READ_ATTRIBUTES
	const directoryShare = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE
	parent, err := ntOpenStateReadRootMode(filepath.Dir(path), directoryAccess, directoryShare)
	if err != nil {
		return err
	}
	a.parent = parent
	const leafAccess = windows.FILE_READ_DATA | windows.FILE_READ_ATTRIBUTES
	directory := false
	leaf, err := ntOpenStateReadRelativeMode(parent, filepath.Base(path), leafAccess, &directory, windows.FILE_OPEN, windows.FILE_SHARE_READ, nil)
	if err != nil {
		return err
	}
	a.leaf = leaf
	return a.verify()
}

func recheckProjectProviderNodeAsset(ctx context.Context, original *stateFileDigestObservation) error {
	actual, err := readStateFileDigestInodeAnchoredObserved(ctx, original.physical.path)
	if err != nil || actual.validateSameRead(ctx, original) != nil {
		return errors.Join(ctx.Err(), errProjectProviderNodeChanged)
	}
	return nil
}

func (a *projectProviderNodeAsset) verify() error {
	view := a.original.physical.view
	parentID, err := stateReadBeneathNativeIdentity(a.parent)
	if err != nil || parentID != *view.ParentIdentitySHA256 {
		return errors.Join(errProjectProviderNodeChanged, err)
	}
	leafID, err := stateReadBeneathNativeIdentity(a.leaf)
	if err != nil || leafID != *view.LeafIdentitySHA256 {
		return errors.Join(errProjectProviderNodeChanged, err)
	}
	// A retained leaf alone does not prove current absolute ancestry.
	found, err := ntOpenStateReadRootMode(filepath.Dir(a.original.physical.path),
		windows.FILE_TRAVERSE|windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE)
	if err != nil {
		return errors.Join(errProjectProviderNodeChanged, err)
	}
	foundID, idErr := stateReadBeneathNativeIdentity(found)
	closeErr := windows.CloseHandle(found)
	if idErr != nil || closeErr != nil || parentID != foundID {
		return errors.Join(errProjectProviderNodeChanged, idErr, closeErr)
	}
	return nil
}

func (g *projectProviderNodeGuard) verify(ctx context.Context) error {
	if g.closeAttempted || g.node.leaf == 0 || g.cli.leaf == 0 {
		return errProjectProviderNodeInput
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return errors.Join(g.node.verify(), g.cli.verify(), ctx.Err())
}

func (g *projectProviderNodeGuard) close() error {
	if !g.closeAttempted {
		g.closeAttempted = true
		for _, handle := range []windows.Handle{g.cli.leaf, g.cli.parent, g.node.leaf, g.node.parent} {
			if handle != 0 {
				g.closeErr = errors.Join(g.closeErr, windows.CloseHandle(handle))
			}
		}
	}
	return g.closeErr
}

func (i *projectProviderNodeInvocation) commandArgs(logical []string) []string {
	native := []string{i.cli.physical.path}
	// Root and prefix report the ordinary config before any pin is applied.
	// Global list and install then stay on that same verified destination.
	if len(logical) > 0 && (logical[0] == "list" || logical[0] == "install") {
		native = append(native, logical[0], "--prefix", i.prefix)
		return append(native, logical[1:]...)
	}
	return append(native, logical...)
}

type projectProviderNodeCreateAdmission struct {
	ctx      context.Context
	guard    *projectProviderNodeGuard
	verified bool
}

func (a *projectProviderNodeCreateAdmission) AfterCreateBeforeResume(original *process.AtCreateJobProcess) error {
	if err := a.guard.verify(a.ctx); err != nil {
		return err
	}
	err := original.BorrowOriginalProcessHandle(func(handle uintptr) error {
		_, image, err := providerProcessHandleGeneration(windows.Handle(handle))
		if err != nil || !providerExecutableEqual(a.guard.invocation.node.physical.path, image) {
			return errors.Join(errProjectProviderNodeChanged, err)
		}
		return a.ctx.Err()
	})
	a.verified = err == nil
	return err
}

// Admission borrows the operation guard and owns no independent handles.
func (*projectProviderNodeCreateAdmission) Close() error { return nil }

func installedProjectProviderNode(ctx context.Context, owner *API, observation *projectProviderInstalledObservation) (string, *stateFileDigestObservation, error) {
	if err := observation.validateOriginal(ctx, owner); err != nil {
		return "", nil, err
	}
	runtime, ok := observation.source.(*windowsGlobalProjectProviderRuntime)
	if !ok {
		return "", nil, errProjectProviderNodeInput
	}
	invocation := runtime.nodeInvocation
	if invocation == nil && runtime.executable != "" {
		return "", nil, nil
	}
	if err := invocation.validate(ctx); err != nil {
		return "", nil, err
	}
	if err := recheckProjectProviderNodeAsset(ctx, invocation.node); err != nil {
		return "", nil, err
	}
	return invocation.node.physical.path, invocation.node, nil
}
