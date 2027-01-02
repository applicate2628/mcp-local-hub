//go:build !windows

package api

import "context"

func readStateFileDigestInodeAnchoredObserved(ctx context.Context, path string) (*stateFileDigestObservation, error) {
	b := newStateFileReadBuilder(ctx, path, 0)
	b.retention = stateFileReadRetainDigest
	_, physical, err := b.finish(nil, errStateFileDigestUnsupported)
	return issueStateFileDigestObservation(physical, err), err
}
