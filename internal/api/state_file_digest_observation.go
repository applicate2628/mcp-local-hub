package api

import (
	"context"
	"errors"
	"fmt"
	"io"
)

var errStateFileDigestUnsupported = errors.New("STATE_FILE_DIGEST_PLATFORM_UNSUPPORTED")

type stateFileDigestPrivacy struct{}

func (stateFileDigestPrivacy) String() string               { return "<private original strict asset digest>" }
func (p stateFileDigestPrivacy) GoString() string           { return p.String() }
func (p stateFileDigestPrivacy) Format(s fmt.State, _ rune) { _, _ = io.WriteString(s, p.String()) }
func (stateFileDigestPrivacy) MarshalJSON() ([]byte, error) { return []byte(`{}`), nil }

// Nominal strict-State digest evidence, never raw/provider/DATA/write authority.
type stateFileDigestObservation struct {
	stateFileDigestPrivacy
	self     *stateFileDigestObservation `json:"-"`
	physical *StateFileReadObservation   `json:"-"`
	err      error                       `json:"-"`
}

func issueStateFileDigestObservation(physical *StateFileReadObservation, err error) *stateFileDigestObservation {
	o := &stateFileDigestObservation{physical: physical, err: err}
	o.self = o
	return o
}

func (o *stateFileDigestObservation) snapshot() StateFileReadSnapshotV1 {
	if o == nil || o.self != o || o.physical == nil || o.physical.self != o.physical || o.physical.retention != stateFileReadRetainDigest {
		return StateFileReadSnapshotV1{}
	}
	return copyStateFileReadSnapshot(o.physical.view)
}

func (o *stateFileDigestObservation) validate(ctx context.Context, path, expectedSHA256 string) error {
	if o == nil || o.self != o || o.physical == nil {
		return errors.New("original strict digest observation required")
	}
	r := o.physical
	if r.self != r || r.issuer == nil || r.retention != stateFileReadRetainDigest || !r.finalized || !r.view.Complete || !r.view.PolicyQualified || !r.view.OwnedResourcesComplete || !r.view.BorrowedResourcesComplete || r.view.Absence != "none" || !r.digestExtentDefined || r.digestExtent < 0 || !r.view.BytesDefined || r.view.BytesRead == nil || *r.view.BytesRead != r.digestExtent || r.view.ContentSHA256 == nil || !r.view.ParentIdentityDefined || !r.view.LeafIdentityDefined || r.view.ParentIdentitySHA256 == nil || r.view.LeafIdentitySHA256 == nil || *r.view.ParentIdentitySHA256 == "" || *r.view.LeafIdentitySHA256 == "" {
		return errors.Join(o.err, errors.New("strict original digest policy/extent/identity/finalization incomplete"))
	}
	if ctx == nil || r.originalContext == nil {
		return errors.New("original digest lifetime required")
	}
	if err := errors.Join(ctx.Err(), r.originalContext.Err()); err != nil {
		return err
	}
	deadline, finite := ctx.Deadline()
	if !finite || !r.deadlineDefined || !deadline.Equal(r.deadline) || ctx.Done() != r.originalContext.Done() {
		return errors.New("original digest lifetime renewed or replaced")
	}
	resolved, err := stateReadRequestPath(path)
	if err != nil {
		return err
	}
	if resolved != r.path || r.view.PathIdentitySHA256 == "" || expectedSHA256 == "" || expectedSHA256 != *r.view.ContentSHA256 {
		return errors.New("strict asset original path/digest differs")
	}
	return nil
}

func (o *stateFileDigestObservation) validateSameRead(ctx context.Context, original *stateFileDigestObservation) error {
	if o == nil || original == nil || o.physical == nil || original.physical == nil || o.physical.view.ContentSHA256 == nil || original.physical.view.ContentSHA256 == nil {
		return errors.New("two original strict digest reads required")
	}
	if err := o.validate(ctx, o.physical.path, *o.physical.view.ContentSHA256); err != nil {
		return err
	}
	if err := original.validate(ctx, original.physical.path, *original.physical.view.ContentSHA256); err != nil {
		return err
	}
	a, b := o.physical, original.physical
	if a.path != b.path || a.view.PathIdentitySHA256 != b.view.PathIdentitySHA256 || *a.view.ParentIdentitySHA256 != *b.view.ParentIdentitySHA256 || *a.view.LeafIdentitySHA256 != *b.view.LeafIdentitySHA256 || a.digestExtent != b.digestExtent || *a.view.BytesRead != *b.view.BytesRead || *a.view.ContentSHA256 != *b.view.ContentSHA256 {
		return errors.New("strict asset original identity/extent/content changed")
	}
	return nil
}
