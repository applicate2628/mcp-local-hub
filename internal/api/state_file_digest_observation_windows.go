//go:build windows

package api

import "context"

func readStateFileDigestInodeAnchoredObserved(ctx context.Context, path string) (*stateFileDigestObservation, error) {
	_, physical, err := readStateFileInodeAnchoredObservedRetention(ctx, path, 0, nil, stateFileReadRetainDigest)
	return issueStateFileDigestObservation(physical, err), err
}
