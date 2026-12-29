//go:build windows

package binaryadmission

import (
	"context"
	"errors"

	"golang.org/x/sys/windows"

	"mcp-local-hub/internal/process"
)

// RuntimeProduct returns nil,nil only when ALL three original slots were
// positively observed absent. The caller still must receive its existing native
// runtime-absence oracle before any stop/no-op decision. Partial sets refuse.
func (p *WindowsCanonicalEntryPriorSetV1) RuntimeProduct(ctx context.Context) (*WindowsCanonicalEntryPriorRuntimeV1, error) {
	if p == nil {
		return nil, errors.New("missing original prior owner")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.ready || p.closed {
		return nil, errors.New("original prior runtime owner is not ready/open")
	}
	if ctx == nil {
		return nil, errors.New("nil original prior runtime context")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !p.present[0] && !p.present[1] && !p.present[2] {
		return nil, nil
	}
	for i, present := range p.present {
		if present && (p.members[i] == nil || p.members[i].file == nil) {
			return nil, errors.New("prior runtime original member has already been disposed or is unavailable")
		}
	}
	if !p.present[0] {
		return nil, errors.New("prior runtime Product is partial or ambiguous")
	}
	entry := p.members[0]
	info, err := entry.file.Stat()
	if err != nil {
		return nil, err
	}
	header, err := readWindowsPEHeader(entry.file, info.Size())
	if err != nil {
		return nil, err
	}
	if header.characteristics&windowsPEDLLCharacteristic != 0 {
		return nil, errors.New("prior canonical entry is a DLL")
	}
	view := &WindowsCanonicalEntryPriorRuntimeV1{owner: p}
	switch header.subsystem {
	case WindowsGUISubsystem:
		metadata, err := readWindowsBuildIdentityAt(entry.file, info.Size())
		if err != nil {
			return nil, err
		}
		if metadata.Role != WindowsArtifactRoleProduct {
			return nil, errors.New("legacy prior runtime is not the admitted GUI Product role")
		}
		view.artifact = WindowsArtifact{Path: entry.path, Role: metadata.Role, Version: metadata.Version, Commit: metadata.Commit, BuildDate: metadata.BuildDate, SHA256: p.sha256[0], Machine: header.machine, Subsystem: header.subsystem}
	case WindowsCUISubsystem:
		if !p.present[1] || !p.present[2] {
			return nil, errors.New("prior canonical entry set is incomplete")
		}
		// This checker BORROWS the same three original objects; it has no files
		// to close and never replaces/duplicates the prior owner's capability.
		checker := &WindowsCanonicalEntrySetV1{entry: p.members[0], product: p.members[1], identity: p.members[2]}
		if err := checker.receive(ctx, nil, ""); err != nil {
			return nil, err
		}
		view.member = 1
		view.complete = true
		view.artifact = checker.snapshot.ProductArtifact
	default:
		return nil, errors.New("prior canonical entry has no admitted runtime role")
	}
	if err := validateCanonicalEntryRuntimeLocked(ctx, p, view.member, view.complete); err != nil {
		return nil, err
	}
	return view, nil
}

func validateCanonicalEntryRuntimeLocked(ctx context.Context, p *WindowsCanonicalEntryPriorSetV1, member int, complete bool) error {
	if p == nil || !p.ready || p.closed {
		return errors.New("borrowed prior runtime owner is unavailable/closed")
	}
	if ctx == nil {
		return errors.New("nil original prior runtime validation context")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	indices := []int{member}
	if complete {
		indices = []int{0, 1, 2}
	}
	for _, index := range indices {
		if err := canonicalEntryVerifyOriginalMember(p.members[index], p.sha256[index]); err != nil {
			return err
		}
		_, _, closeErr, err := canonicalEntryCurrentMember(p.root, p.parent, p.members[index])
		if err = errors.Join(err, closeErr); err != nil {
			return err
		}
	}
	return ctx.Err()
}

func (v *WindowsCanonicalEntryPriorRuntimeV1) ValidateOriginal(ctx context.Context) error {
	if v == nil || v.owner == nil {
		return errors.New("missing borrowed prior runtime view")
	}
	return v.owner.validateOriginalRuntime(ctx, v.member, v.complete)
}

func (v *WindowsCanonicalEntryPriorRuntimeV1) VerifyOriginalProductProcessHandle(borrowedProcessHandle uintptr) error {
	if v == nil || v.owner == nil {
		return errors.New("missing borrowed prior runtime view")
	}
	return v.owner.verifyOriginalRuntimeProcess(v.member, v.complete, borrowedProcessHandle)
}

func (p *WindowsCanonicalEntryPriorSetV1) validateOriginalRuntime(ctx context.Context, member int, complete bool) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return validateCanonicalEntryRuntimeLocked(ctx, p, member, complete)
}

func (p *WindowsCanonicalEntryPriorSetV1) verifyOriginalRuntimeProcess(member int, complete bool, handle uintptr) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := validateCanonicalEntryRuntimeLocked(context.Background(), p, member, complete); err != nil {
		return err
	}
	return verifyCanonicalEntryOriginalProductProcessHandle(p.members[member], handle, p)
}

// VerifyOriginalProductProcesses receives the live images of distinct process
// owners in order. Each borrow ends before the next begins. An ordinary V2
// bank is verified before and after the image checks in this observation.
func (v *WindowsCanonicalEntryRuntimeV1) VerifyOriginalProductProcesses(ctx context.Context, borrowers []process.HeldOriginalProcessHandleBorrower) error {
	if ctx == nil || v == nil || v.owner == nil {
		return errors.New("original prior runtime topology context/view unavailable")
	}
	if len(borrowers) == 0 {
		return errors.New("original prior runtime topology has no process owners")
	}
	for _, borrower := range borrowers {
		if borrower == nil {
			return errors.New("original held process does not support an identity-bound handle borrow")
		}
	}

	verifyImage := v.VerifyOriginalProductProcessHandleContext
	validateFinal := v.ValidateOriginal
	if prior, ok := v.owner.(*WindowsCanonicalEntryPriorSetV2); ok {
		image, err := prior.observeRuntimeProcessImage(ctx)
		if err != nil {
			return err
		}
		if image.member != nil {
			verifyImage = func(ctx context.Context, handle uintptr) error {
				return prior.verifyObservedRuntimeProcessImage(ctx, image, handle)
			}
			validateFinal = func(ctx context.Context) error { return prior.verifyObservedRuntimeProcessBank(ctx, image) }
		}
	}
	// Legacy and recovery owners retain separate full proofs and final readback.
	handles := make(map[uintptr]bool, len(borrowers))
	for _, borrower := range borrowers {
		if err := ctx.Err(); err != nil {
			return err
		}
		var called bool
		verification := errors.New("original process handle was not verified")
		err := borrower.BorrowOriginalProcessHandle(func(handle uintptr) error {
			switch {
			case called:
				verification = errors.Join(verification, errors.New("original process handle was borrowed more than once"))
			case handle == 0 || windows.Handle(handle) == windows.InvalidHandle:
				verification = errors.New("missing original process handle")
			case handles[handle]:
				verification = errors.New("duplicate original process handle")
			default:
				handles[handle] = true
				verification = verifyImage(ctx, handle)
			}
			called = true
			return verification
		})
		if err != nil {
			return err
		}
		if verification != nil {
			return verification
		}
	}
	return validateFinal(ctx)
}

type priorV2RuntimeProcessImage struct {
	member   *canonicalEntryOwnedMemberV2
	original *canonicalEntryNativeFile
	evidence WindowsCanonicalEntryMemberEvidenceV2
}

// Observe the ordinary original Product under its bank guard. A
// recovery bank needs every existing journal- and file-backed check.
func (p *WindowsCanonicalEntryPriorSetV2) observeRuntimeProcessImage(ctx context.Context) (priorV2RuntimeProcessImage, error) {
	c := &p.original
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.source != nil {
		return priorV2RuntimeProcessImage{}, nil
	}
	if err := c.verify(ctx); err != nil {
		return priorV2RuntimeProcessImage{}, err
	}
	m := c.members[p.runtimeMember]
	if m == nil || m.original == nil {
		return priorV2RuntimeProcessImage{}, errors.New("prior original Product unavailable")
	}
	return priorV2RuntimeProcessImage{member: m, original: m.original, evidence: m.evidence}, nil
}

func (p *WindowsCanonicalEntryPriorSetV2) verifyObservedRuntimeProcessImage(ctx context.Context, image priorV2RuntimeProcessImage, handle uintptr) error {
	c := &p.original
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := p.verifyRuntimeProcessImageCustodyLocked(image); err != nil {
		return err
	}
	return errors.Join(p.verifyOriginalRuntimeProcessImageLocked(image.member, handle), ctx.Err())
}

func (p *WindowsCanonicalEntryPriorSetV2) verifyObservedRuntimeProcessBank(ctx context.Context, image priorV2RuntimeProcessImage) error {
	c := &p.original
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := p.verifyRuntimeProcessImageCustodyLocked(image); err != nil {
		return err
	}
	return c.verify(ctx)
}

func (p *WindowsCanonicalEntryPriorSetV2) verifyRuntimeProcessImageCustodyLocked(image priorV2RuntimeProcessImage) error {
	c := &p.original
	if !c.ready || c.closed || c.root == nil || c.root.closed || c.source != nil {
		return errors.New("original prior runtime bank is no longer open for image verification")
	}
	member := c.members[p.runtimeMember]
	if member == nil || member != image.member || member.original != image.original ||
		member.original.file == nil || member.evidence != image.evidence {
		return errors.New("original prior Product custody changed during image verification")
	}
	return nil
}

func (p *WindowsCanonicalEntryPriorSetV2) verifyOriginalRuntimeProcessContext(ctx context.Context, _ int, _ bool, handle uintptr) error {
	c := &p.original
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.verify(ctx); err != nil {
		return err
	}
	m := c.members[p.runtimeMember]
	if m == nil {
		return errors.New("prior original Product unavailable")
	}
	return p.verifyOriginalRuntimeProcessImageLocked(m, handle)
}

func (p *WindowsCanonicalEntryPriorSetV2) verifyOriginalRuntimeProcessImageLocked(member *canonicalEntryOwnedMemberV2, handle uintptr) error {
	c := &p.original
	if _, retained := c.recoveryRetained[p.runtimeMember]; retained {
		return verifyCanonicalEntryProductProcessImageInNamespace(member.original, handle, windows.FILE_SHARE_READ, nil, c.directories)
	}
	// Borrow the actual retained DELETE object without acquiring or closing it.
	borrow := &WindowsCanonicalEntryPriorSetV1{root: c.root, ready: true, members: [3]*canonicalEntryNativeFile{member.original}}
	return verifyCanonicalEntryOriginalProductProcessHandle(member.original, handle, borrow)
}
