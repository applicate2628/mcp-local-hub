package binaryadmission

import (
	"context"
	"errors"
)

type canonicalEntryRuntimeParentV1 interface {
	validateOriginalRuntime(context.Context, int, bool) error
	verifyOriginalRuntimeProcess(int, bool, uintptr) error
}

// Runtime is a borrowed view of original file handles. It has no Close method,
// duplicates no native handle and is invalidated when its owning set closes.
// Artifact is historical DATA; validation supplies current original-object
// authority under the original owners' mutual-exclusion lifetime.
type WindowsCanonicalEntryRuntimeV1 struct {
	owner    canonicalEntryRuntimeParentV1
	member   int
	complete bool
	artifact WindowsArtifact
}

// Preserve the prior-runtime API for existing recovery callers. Successor
// receiving uses the same concrete view, issued by its staged original owner.
type WindowsCanonicalEntryPriorRuntimeV1 = WindowsCanonicalEntryRuntimeV1

func (v *WindowsCanonicalEntryRuntimeV1) Artifact() WindowsArtifact {
	if v == nil {
		return WindowsArtifact{}
	}
	return v.artifact
}

// VerifyOriginalProductProcessHandleContext checks the original file set and
// the borrowed process image for this observation. It retains neither proof
// nor process handle across calls.
func (v *WindowsCanonicalEntryRuntimeV1) VerifyOriginalProductProcessHandleContext(ctx context.Context, handle uintptr) error {
	if ctx == nil {
		return errors.New("original process image verification requires context")
	}
	if v == nil || v.owner == nil {
		return errors.New("missing borrowed prior runtime view")
	}
	if handle == 0 {
		return errors.New("missing original process handle")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if owner, ok := v.owner.(interface {
		verifyOriginalRuntimeProcessContext(context.Context, int, bool, uintptr) error
	}); ok {
		return errors.Join(owner.verifyOriginalRuntimeProcessContext(ctx, v.member, v.complete, handle), ctx.Err())
	}
	// Older owners retain their existing validation and image checks.
	if err := v.ValidateOriginal(ctx); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return errors.Join(v.VerifyOriginalProductProcessHandle(handle), ctx.Err())
}
