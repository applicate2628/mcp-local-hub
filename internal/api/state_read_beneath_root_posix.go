//go:build !windows

package api

import (
	"context"
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

func stateReadOpenCauseIsNotExist(cause error) bool {
	return cause == unix.ENOENT
}

// ReadStateFileBeneathRootNoFollow reads one bounded regular state file through
// a no-follow descriptor chain rooted at root. The returned bytes are exactly
// the bytes whose digest was verified; no pathname is reopened after loading.
func ReadStateFileBeneathRootNoFollow(ctx context.Context, root string, relativeComponents []string, expectedSHA256 string) ([]byte, error) {
	return readStateFileBeneathRootNoFollow(ctx, root, relativeComponents, expectedSHA256, nil)
}

// ReadClientConfigBackupBeneathRootNoFollow reads one bounded client-config
// backup through the same retained no-follow descriptor chain as state files.
// expectedSHA256 is empty only while capturing a fresh forward backup; callers
// restoring a persisted pin must pass its persisted SHA-256.
func ReadClientConfigBackupBeneathRootNoFollow(ctx context.Context, root string, relativeComponents []string, expectedSHA256 string) ([]byte, error) {
	return readStateFileBeneathRootNoFollowWithPolicy(ctx, root, relativeComponents, stateReadBeneathRootPolicy{
		maxBytes: MaxClientConfigBackupBytes, expectedSHA256: expectedSHA256, allowEmptyExpectedSHA256: true,
	}, nil)
}

// readStateFileBeneathRootNoFollow accepts a per-call test step between
// retained-handle operations. The exported reader always passes nil; no
// process-global hook is retained.
func readStateFileBeneathRootNoFollow(
	ctx context.Context,
	root string,
	relativeComponents []string,
	expectedSHA256 string,
	step stateReadBeneathRootStepFunc,
) (result []byte, retErr error) {
	return readStateFileBeneathRootNoFollowWithPolicy(ctx, root, relativeComponents, stateReadBeneathRootPolicy{
		maxBytes: maxStateFileBytes, expectedSHA256: expectedSHA256,
	}, step)
}

// Only final stat and close are injected per invocation. The public readers
// always supply the native operations; no process-global hook is retained.
type stateReadBeneathRootNative struct {
	statFinal func(int, *unix.Stat_t) error
	close     func(int) error
}

func readStateFileBeneathRootNoFollowWithPolicy(
	ctx context.Context,
	root string,
	relativeComponents []string,
	policy stateReadBeneathRootPolicy,
	step stateReadBeneathRootStepFunc,
) ([]byte, error) {
	return readStateFileBeneathRootNoFollowWithClose(ctx, root, relativeComponents, policy, step, unix.Close)
}

func readStateFileBeneathRootNoFollowWithClose(
	ctx context.Context,
	root string,
	relativeComponents []string,
	policy stateReadBeneathRootPolicy,
	step stateReadBeneathRootStepFunc,
	closeFD func(int) error,
) (result []byte, retErr error) {
	return readStateFileBeneathRootNoFollowWithNative(ctx, root, relativeComponents, policy, step, stateReadBeneathRootNative{statFinal: unix.Fstat, close: closeFD})
}

func readStateFileBeneathRootNoFollowWithNative(
	ctx context.Context,
	root string,
	relativeComponents []string,
	policy stateReadBeneathRootPolicy,
	step stateReadBeneathRootStepFunc,
	native stateReadBeneathRootNative,
) (result []byte, retErr error) {
	if err := validateStateReadBeneathRootInputWithPolicy(root, relativeComponents, policy); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, newStateFileReadError(StateFileReadErrorCanceled, "before-root-open", "", err)
	}
	rootFD, err := unix.Open(root, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, newStateFileReadError(StateFileReadErrorUnsafeObjectOrIO, "open-root", "", err)
	}
	currentFD := rootFD
	defer func() {
		result, retErr = completeStateReadPOSIXClose(result, retErr, "close-parent", "", native.close(currentFD))
	}()

	for i, component := range relativeComponents[:len(relativeComponents)-1] {
		if err := ctx.Err(); err != nil {
			return nil, newStateFileReadError(StateFileReadErrorCanceled, "before-component-open", component, err)
		}
		if err := invokeStateReadBeneathRootStep(step, stateReadBeneathRootStep{
			Event: stateReadBeneathRootBeforeComponentOpen, ComponentIndex: i, Component: component,
		}); err != nil {
			return nil, err
		}
		nextFD, openErr := unix.Openat(currentFD, component, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if openErr != nil {
			return nil, newStateFileReadError(StateFileReadErrorUnsafeObjectOrIO, "open-component", component, openErr)
		}
		// The close attempt consumes the old ownership even if its result is uncertain.
		previousFD := currentFD
		currentFD = nextFD
		if closeErr := native.close(previousFD); closeErr != nil {
			return completeStateReadPOSIXClose(nil, nil, "close-parent", component, closeErr)
		}
	}
	finalComponent := relativeComponents[len(relativeComponents)-1]
	if err := ctx.Err(); err != nil {
		return nil, newStateFileReadError(StateFileReadErrorCanceled, "before-final-open", finalComponent, err)
	}
	if err := invokeStateReadBeneathRootStep(step, stateReadBeneathRootStep{
		Event: stateReadBeneathRootBeforeComponentOpen, ComponentIndex: len(relativeComponents) - 1, Component: finalComponent,
	}); err != nil {
		return nil, err
	}
	// A FIFO must not wait for a writer before Fstat can reject its type.
	finalFD, err := unix.Openat(currentFD, finalComponent, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, newStateFileReadError(StateFileReadErrorUnsafeObjectOrIO, "open-final", finalComponent, err)
	}
	defer func() {
		result, retErr = completeStateReadPOSIXClose(result, retErr, "close-final", finalComponent, native.close(finalFD))
	}()
	var st unix.Stat_t
	if err := native.statFinal(finalFD, &st); err != nil {
		return nil, newStateFileReadError(StateFileReadErrorUnsafeObjectOrIO, "stat-final", finalComponent, err)
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG {
		return nil, newStateFileReadError(StateFileReadErrorUnsafeObjectOrIO, "stat-final", finalComponent, nil)
	}
	if st.Size > int64(policy.maxBytes) {
		return nil, newStateFileReadError(StateFileReadErrorTooLarge, "stat-final", finalComponent, nil)
	}
	// Restore blocking reads on the same verified regular file descriptor.
	if err := unix.SetNonblock(finalFD, false); err != nil {
		return nil, newStateFileReadError(StateFileReadErrorUnsafeObjectOrIO, "set-blocking-final", finalComponent, err)
	}
	buf := make([]byte, 0, minStateReadCapacity(st.Size, policy.maxBytes))
	chunk := make([]byte, stateReadChunkSize)
	defer zeroStateSecretBytes(chunk)
	for {
		if err := ctx.Err(); err != nil {
			zeroStateSecretBytes(buf)
			return nil, newStateFileReadError(StateFileReadErrorCanceled, "before-read", finalComponent, err)
		}
		requested := stateReadRequestLimitWithCap(len(buf), len(chunk), policy.maxBytes)
		if requested == 0 {
			zeroStateSecretBytes(buf)
			return nil, newStateFileReadError(StateFileReadErrorTooLarge, "before-read", finalComponent, nil)
		}
		if err := invokeStateReadBeneathRootStep(step, stateReadBeneathRootStep{
			Event: stateReadBeneathRootBeforeRead, ComponentIndex: len(relativeComponents) - 1,
			Component: finalComponent, Requested: requested,
		}); err != nil {
			zeroStateSecretBytes(buf)
			return nil, err
		}
		n, readErr := unix.Read(finalFD, chunk[:requested])
		remaining := policy.maxBytes - len(buf)
		if n > remaining {
			zeroStateSecretBytes(buf)
			return nil, newStateFileReadError(StateFileReadErrorTooLarge, "read-final", finalComponent, nil)
		}
		if n > 0 {
			buf = append(buf, chunk[:n]...)
		}
		if readErr != nil {
			zeroStateSecretBytes(buf)
			return nil, newStateFileReadError(StateFileReadErrorUnsafeObjectOrIO, "read-final", finalComponent, readErr)
		}
		if n == 0 {
			break
		}
	}
	if buf == nil {
		buf = []byte{}
	}
	if policy.expectedSHA256 != "" && !stateReadChecksumMatches(buf, policy.expectedSHA256) {
		zeroStateSecretBytes(buf)
		return nil, newStateFileReadError(StateFileReadErrorChecksumMismatch, "verify-checksum", finalComponent, nil)
	}
	return buf, nil
}

// Retain native causes for diagnostics without projecting an unconfirmed close
// as an ordinary missing file. In particular, do not expose an Unwrap path
// that would let errors.Is treat mixed open/close failure as absence.
type stateReadPOSIXCloseCause struct {
	err error
}

func (c stateReadPOSIXCloseCause) Error() string { return c.err.Error() }

func (c stateReadPOSIXCloseCause) Is(target error) bool {
	return target != os.ErrNotExist && errors.Is(c.err, target)
}

func (c stateReadPOSIXCloseCause) As(target any) bool {
	return errors.As(c.err, target)
}

func completeStateReadPOSIXClose(result []byte, primary error, operation, component string, closeErr error) ([]byte, error) {
	if closeErr == nil {
		return result, primary
	}
	zeroStateSecretBytes(result)

	failure := newStateFileReadError(StateFileReadErrorUnsafeObjectOrIO, operation, component, closeErr)
	if readErr, ok := primary.(*StateFileReadError); ok && readErr != nil {
		combined := *readErr
		combined.Cause = stateReadPOSIXCloseCause{err: errors.Join(readErr, failure)}
		return nil, &combined
	}
	failure.Cause = stateReadPOSIXCloseCause{err: errors.Join(primary, closeErr)}
	return nil, failure
}
