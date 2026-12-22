//go:build linux

package api

import (
	"context"
	"errors"
)

// withExistingSupervisorIntentObservation lends the original version-one intent
// and its byte digest under the ordinary supervisor-intent lock for the admitted
// state root. It does not resolve another owner, normalize, or repair state.
// Only a nil return confirms closure; it cannot authorize an install.
func withExistingSupervisorIntentObservation(ctx context.Context, stateRoot string, visit func(*SupervisorIntentFile, string) error) error {
	if ctx == nil || visit == nil {
		return ErrSupervisorRuntimeIntentUnavailable
	}
	if err := ctx.Err(); err != nil {
		return errors.Join(ErrSupervisorRuntimeIntentUnavailable, err)
	}
	path := joinStateFilePath(stateRoot, supervisorIntentFileLeaf)
	if _, err := observedStateFileLeasePath(path); err != nil {
		return errors.Join(ErrSupervisorRuntimeIntentUnavailable, err)
	}
	err := withExistingLedgeredStateRead(ctx, path, stateFileReadCapBytes(path), func(raw []byte) error {
		intent, err := decodeOriginalSupervisorIntentFile(path, raw)
		if err != nil {
			return err
		}
		if intent.Version != 1 || intent.IntentGeneration == 0 || !intent.OwnerMode.Valid() {
			return errors.New("original supervisor intent revision or owner unavailable")
		}
		return visit(intent, stateFileReadObservationDigest(raw))
	})
	if err != nil {
		return errors.Join(ErrSupervisorRuntimeIntentUnavailable, err)
	}
	return nil
}
