//go:build windows

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func digestAssetFixture(t *testing.T) (context.Context, string) {
	t.Helper()
	statePathsHelper(t)
	daemonStateRootOverride = hardenedTempDir(t)
	t.Setenv(RequireSingleUserHomeEnv, "1")
	deadline, finite := t.Deadline()
	if !finite {
		t.Fatal("digest fixture requires the original finite test deadline")
	}
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	t.Cleanup(cancel)
	return ctx, hardenedTempDir(t)
}

func digestAssetWrite(t *testing.T, path string, raw []byte) {
	t.Helper()
	if created, err := SecureCreateOwnerOnlyFile(path, raw); err != nil || !created {
		t.Fatalf("fixture original create: created=%v error=%v", created, err)
	}
}

func TestStateFileDigestLargeAssetRawControlsAndPrivacy(t *testing.T) {
	ctx, root := digestAssetFixture(t)
	// The fixture exceeds its separately selected raw read allowance.
	const selectedMax = int64(169599)
	raw := bytes.Repeat([]byte("asset"), int(selectedMax/5)+1)
	path := filepath.Join(root, "asset")
	digestAssetWrite(t, path, raw)
	want := ManifestHashContent(raw)
	o, err := readStateFileDigestInodeAnchoredObserved(ctx, path)
	if err != nil || o == nil {
		t.Fatalf("original digest: %v", err)
	}
	if err := o.validate(ctx, path, want); err != nil {
		t.Fatal(err)
	}
	s := o.snapshot()
	if !s.Complete || !s.OwnedResourcesComplete || !s.BorrowedResourcesComplete || s.BytesRead == nil || *s.BytesRead != int64(len(raw)) || s.ContentSHA256 == nil || *s.ContentSHA256 != want {
		t.Fatal("closed original count/hash/policy evidence missing")
	}
	*s.BytesRead = -1
	*s.ContentSHA256 = "changed detached DATA"
	if err := o.validate(ctx, path, want); err != nil {
		t.Fatal("snapshot mutation reached original", err)
	}
	if o.validate(ctx, path, ManifestHashContent([]byte("wrong"))) == nil {
		t.Fatal("wrong pin passed")
	}
	copy := *o
	if copy.validate(ctx, path, want) == nil || (&stateFileDigestObservation{}).validate(ctx, path, want) == nil {
		t.Fatal("copied/default original passed")
	}
	if o.physical.Validate(ctx, path, 0, nil, want) == nil {
		t.Fatal("digest became raw State authority")
	}
	encoded, err := json.Marshal(o)
	if err != nil || string(encoded) != "{}" || bytes.Contains([]byte(fmt.Sprintf("%+v %#v", o, o)), []byte(path)) {
		t.Fatal("nominal digest leaked original fields", err)
	}
	if cappedRaw, capped, capErr := ReadStateFileInodeAnchoredObserved(ctx, path, selectedMax); capErr == nil || cappedRaw != nil || capped == nil {
		t.Fatal("raw State cap was enlarged or failed evidence lost")
	}
	metadata := filepath.Join(root, "metadata")
	digestAssetWrite(t, metadata, []byte("{}"))
	got, original, err := ReadStateFileInodeAnchoredObserved(ctx, metadata, selectedMax)
	if err != nil || original == nil || !bytes.Equal(got, []byte("{}")) {
		t.Fatal("raw State control failed", err)
	}
	if err := original.Validate(ctx, metadata, selectedMax, got, ManifestHashContent(got)); err != nil {
		t.Fatalf("raw State evidence failed: %v", err)
	}
	applyFileDACLWithAuthUsersWriteACE(t, path)
	denied, err := readStateFileDigestInodeAnchoredObserved(ctx, path)
	if err == nil || denied == nil || denied.validate(ctx, path, want) == nil {
		t.Fatal("digest weakened strict State DACL admission")
	}
	directory, err := readStateFileDigestInodeAnchoredObserved(ctx, root)
	if err == nil || directory == nil || directory.snapshot().Complete {
		t.Fatal("directory admitted as strict digest file")
	}
}

func TestStateFileDigestCurrentnessOriginalReplacementAndEmpty(t *testing.T) {
	ctx, root := digestAssetFixture(t)
	path := filepath.Join(root, "asset")
	raw := []byte("original")
	digestAssetWrite(t, path, raw)
	original, err := readStateFileDigestInodeAnchoredObserved(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	want := ManifestHashContent(raw)
	deadline, _ := ctx.Deadline()
	replacement, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	if original.validate(replacement, path, want) == nil {
		t.Fatal("independent context with the same deadline was credited")
	}
	unbounded, err := readStateFileDigestInodeAnchoredObserved(context.Background(), path)
	if err == nil || unbounded == nil || unbounded.snapshot().ReadAttempted {
		t.Fatal("read began without a finite context deadline", err)
	}
	fresh, err := readStateFileDigestInodeAnchoredObserved(ctx, path)
	if err != nil || fresh.validateSameRead(ctx, original) != nil {
		t.Fatal("unchanged completed originals rejected", err)
	}
	if err := os.Rename(path, path+".original"); err != nil {
		t.Fatal(err)
	}
	digestAssetWrite(t, path, raw)
	replaced, err := readStateFileDigestInodeAnchoredObserved(ctx, path)
	if err != nil || replaced.validateSameRead(ctx, original) == nil {
		t.Fatal("byte-identical new leaf credited as original", err)
	}
	if err := os.Rename(root, root+".original"); err != nil {
		t.Fatal(err)
	}
	// Retain the moved original for t.TempDir's existing cleanup owner.
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	entries, err := allowlistExplicitAccess()
	if err != nil {
		t.Fatal(err)
	}
	applyProtectedDACLFromEntries(t, root, entries)
	digestAssetWrite(t, path, raw)
	parentReplaced, err := readStateFileDigestInodeAnchoredObserved(ctx, path)
	if err != nil || parentReplaced.validateSameRead(ctx, replaced) == nil {
		t.Fatal("new parent credited as original", err)
	}
	if err := os.WriteFile(path, []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	changed, err := readStateFileDigestInodeAnchoredObserved(ctx, path)
	if err != nil || changed.validateSameRead(ctx, parentReplaced) == nil {
		t.Fatal("changed content credited as original", err)
	}
	emptyPath := filepath.Join(root, "empty")
	digestAssetWrite(t, emptyPath, []byte{})
	empty, err := readStateFileDigestInodeAnchoredObserved(ctx, emptyPath)
	if err != nil || empty.validate(ctx, emptyPath, ManifestHashContent([]byte{})) != nil || empty.snapshot().BytesRead == nil || *empty.snapshot().BytesRead != 0 {
		t.Fatal("actual empty asset confused with absent/unread", err)
	}
}

// The existing per-call context boundary deterministically observes the real
// native loop. It adds no production hook, writer, fake ReadFile or kernel error.
type digestBoundaryContext struct {
	context.Context
	b    *stateFileReadBuilder
	when func(*stateFileReadBuilder) bool
	once func()
}

func (c *digestBoundaryContext) Err() error {
	if c.b != nil && c.once != nil && c.when(c.b) {
		action := c.once
		c.once = nil
		action()
	}
	return c.Context.Err()
}

func digestBoundaryRead(t *testing.T, path string, c *digestBoundaryContext) (*stateFileDigestObservation, error) {
	t.Helper()
	b := newStateFileReadBuilder(c, path, 0)
	b.retention = stateFileReadRetainDigest
	c.b = b
	policy, err := ResolveStateReadPolicyObserved(c)
	if err != nil || policy == nil {
		_, _, finalErr := b.finish(nil, err)
		t.Fatal("fixture policy", finalErr)
	}
	b.policy = policy
	if policy.bootstrap != nil {
		b.borrowed = append(b.borrowed, policy.bootstrap)
	}
	if err := policy.Validate(c, policy.view.EnvIdentitySHA256); err != nil {
		_, _, finalErr := b.finish(nil, err)
		t.Fatal("fixture policy validation", finalErr)
	}
	b.view.PolicyQualified, b.view.ReadAttempted = true, true
	raw, readErr := readStateFileInodeAnchoredWithObservation(path, func() bool { return policy.view.EffectiveStrict }, 0, false, false, nil, nil, c, b)
	raw, physical, finalErr := b.finish(raw, readErr)
	if raw != nil {
		t.Fatal("digest retained payload")
	}
	return issueStateFileDigestObservation(physical, finalErr), finalErr
}

func TestStateFileDigestActualPartialCancelAndPostRealClose(t *testing.T) {
	ctx, root := digestAssetFixture(t)
	path := filepath.Join(root, "partial")
	raw := bytes.Repeat([]byte("p"), 2*4096)
	digestAssetWrite(t, path, raw)
	base, cancel := context.WithCancel(ctx)
	defer cancel()
	postClose := errors.New("named fixture after actual leaf close")
	var actualClose error
	c := &digestBoundaryContext{Context: base, when: func(b *stateFileReadBuilder) bool {
		return b.view.Stage == "read" && b.view.BytesDefined && b.view.BytesRead != nil && *b.view.BytesRead > 0
	}}
	c.once = func() {
		leaf := c.b.resource("leaf")
		closer := leaf.close
		leaf.close = func() error { actualClose = closer(); return errors.Join(actualClose, postClose) }
		cancel()
	}
	o, err := digestBoundaryRead(t, path, c)
	if actualClose != nil || !errors.Is(err, context.Canceled) || !errors.Is(err, postClose) {
		t.Fatal("actual cancel/real-close/post-close causes lost", err, actualClose)
	}
	s := o.snapshot()
	if s.BytesRead == nil || *s.BytesRead != 4096 || s.ContentSHA256 == nil || *s.ContentSHA256 != ManifestHashContent(raw[:4096]) || s.Complete || s.OwnedResourcesComplete || o.validate(c, path, *s.ContentSHA256) == nil {
		t.Fatal("acquired partial digest/count or failed close withheld")
	}
	for _, r := range s.Resources {
		if r.Acquired && !r.CloseAttempted {
			t.Fatal("cancellation skipped original close", r.Slot)
		}
	}
}

func TestStateFileDigestOriginalExtentGrowthAndShrink(t *testing.T) {
	for _, delta := range []int64{-1, 1} {
		t.Run(fmt.Sprint(delta), func(t *testing.T) {
			ctx, root := digestAssetFixture(t)
			path := filepath.Join(root, "extent")
			raw := bytes.Repeat([]byte("x"), 2*4096)
			digestAssetWrite(t, path, raw)
			var mutationErr error
			c := &digestBoundaryContext{Context: ctx, when: func(b *stateFileReadBuilder) bool {
				return b.view.Stage == "read" && b.digestExtentDefined && !b.view.BytesDefined
			}}
			c.once = func() { mutationErr = os.Truncate(path, int64(len(raw))+delta) }
			o, err := digestBoundaryRead(t, path, c)
			if mutationErr != nil || c.once != nil {
				t.Fatal("actual same-original extent fixture not reached", mutationErr)
			}
			s := o.snapshot()
			if err == nil || s.Complete || s.BytesRead == nil || *s.BytesRead != int64(len(raw))+delta || s.ContentSHA256 == nil || !s.OwnedResourcesComplete {
				t.Fatal("grow/shrink accepted or actual count/close lost", err)
			}
			actual := raw[:len(raw)-1]
			if delta > 0 {
				actual = append(bytes.Clone(raw), 0)
			}
			if *s.ContentSHA256 != ManifestHashContent(actual) || o.validate(c, path, *s.ContentSHA256) == nil {
				t.Fatal("growth probe/short read digest lost or qualified")
			}
		})
	}
}
