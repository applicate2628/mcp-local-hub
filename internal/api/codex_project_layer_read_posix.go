//go:build !windows

package api

import (
	"context"
	"errors"
	"fmt"

	"golang.org/x/sys/unix"

	"mcp-local-hub/internal/clients"
)

var errCodexProjectLayerNotSingleLinkPOSIX = errors.New("original project config is not single-linked")

type codexProjectLayerDirectoryPOSIX struct {
	fd       int
	identity string
}

func withCodexProjectLayerBytes(ctx context.Context, root, workingDir string, expected []string, visit codexProjectLayerVisit) error {
	return runCodexProjectLayerBytes(ctx, root, workingDir, expected, withCodexProjectLayerBytesPlatform, visit)
}

// The existing observation supplies the digest of the original native ID.
// Add its domain for the project scope without changing state-file digests.
func codexProjectLayerIdentityPOSIX(digest string) string {
	return "posix-file-object-v1:" + digest
}

// withCodexProjectLayerBytesPlatform uses the strict opt-in observation.
// Candidate paths determine layer order only. Original root and cwd identities
// and layers come from one live no-follow chain, never from a pathname stat.
// The ordinary resolver does not use this gate. Separate reads are not atomic.
func withCodexProjectLayerBytesPlatform(ctx context.Context, root string, parts, expected []string, visit codexProjectLayerNativeVisit) error {
	return withCodexProjectLayerDirectoriesPOSIX(ctx, root, parts, func(dirs []codexProjectLayerDirectoryPOSIX) error {
		return visit(dirs[0].identity, dirs[len(dirs)-1].identity, func(i int) ([]byte, bool, string, error) {
			return readCodexProjectLayerFromDirectoryPOSIX(ctx, dirs[i].fd, expected[i])
		})
	})
}

// withCodexProjectLayerDirectoriesPOSIX borrows the original admitted root
// and owns its descendants. The latter stay live through the whole visit and
// close exactly once before the original root is closed by its own owner.
func withCodexProjectLayerDirectoriesPOSIX(ctx context.Context, root string, parts []string, visit func([]codexProjectLayerDirectoryPOSIX) error) error {
	visited := false
	exists, err := secureParentDirAnywhereModeVisit(ctx, root, false, false, func(rootFD int) (retErr error) {
		dirs := make([]codexProjectLayerDirectoryPOSIX, 0, len(parts)+1)
		dirs = append(dirs, codexProjectLayerDirectoryPOSIX{fd: rootFD})
		defer func() {
			for i := len(dirs) - 1; i > 0; i-- {
				if err := unix.Close(dirs[i].fd); err != nil {
					retErr = errors.Join(retErr, fmt.Errorf("close original project directory: %w", err))
				}
			}
		}()
		seen := make(map[string]struct{}, len(parts)+1)
		for i := 0; i <= len(parts); i++ {
			if err := ctx.Err(); err != nil {
				return err
			}
			if i > 0 {
				fd, err := openExistingRealDirAt(dirs[i-1].fd, parts[i-1])
				if err != nil {
					return fmt.Errorf("open original project directory: %w", err)
				}
				dirs = append(dirs, codexProjectLayerDirectoryPOSIX{fd: fd})
			}
			var st unix.Stat_t
			if err := unix.Fstat(dirs[i].fd, &st); err != nil {
				return fmt.Errorf("identify original project directory: %w", err)
			}
			if st.Mode&unix.S_IFMT != unix.S_IFDIR || st.Ino == 0 {
				return errors.New("original project directory identity unavailable")
			}
			id := codexProjectLayerIdentityPOSIX(observedStateReadPOSIXIdentity(st))
			if _, duplicate := seen[id]; duplicate {
				return errors.New("repeated original project directory identity")
			}
			seen[id] = struct{}{}
			dirs[i].identity = id
		}
		visited = true
		return visit(dirs)
	})
	if err != nil {
		if !visited {
			return fmt.Errorf("%w: original project scope: %w", clients.ErrCodexLayerRootUnresolved, err)
		}
		return err
	}
	if !exists {
		return clients.ErrCodexLayerRootUnresolved
	}
	return ctx.Err()
}

func readCodexProjectLayerFromDirectoryPOSIX(ctx context.Context, dirFD int, path string) (data []byte, present bool, identity string, retErr error) {
	if err := ctx.Err(); err != nil {
		return nil, false, "", err
	}
	parent, err := openExistingRealDirAt(dirFD, ".codex")
	if errors.Is(err, unix.ENOENT) {
		return nil, false, "", ctx.Err()
	}
	if err != nil {
		return nil, false, "", fmt.Errorf("%w: open existing project layer directory: %w", clients.ErrCodexLayerParseFailed, err)
	}
	var raw []byte
	defer func() {
		if err := unix.Close(parent); err != nil {
			retErr = errors.Join(retErr, fmt.Errorf("%w: close original project layer directory: %w", clients.ErrCodexLayerParseFailed, err))
		}
		if retErr == nil {
			retErr = ctx.Err()
		}
		if retErr != nil {
			zeroStateSecretBytes(raw)
			data, present, identity = nil, false, ""
		}
	}()
	if err := verifyPosixParentDirFromFd(parent); err != nil {
		return nil, false, "", fmt.Errorf("%w: project layer directory admission: %w", clients.ErrCodexLayerParseFailed, err)
	}

	const audit, consume, exactOpenedSize = false, false, true
	b := newStateFileReadBuilder(ctx, path, maxStateFileBytes)
	raw, err = readStateFileLeafFromAdmittedParentModePOSIX(parent, path, func() bool { return true }, maxStateFileBytes, audit, consume, nil, ctx, b, exactOpenedSize, func(st unix.Stat_t) error {
		if st.Nlink != 1 {
			return errCodexProjectLayerNotSingleLinkPOSIX
		}
		return nil
	})
	leaf := b.resource("leaf")
	if leaf.view.Acquired && (!leaf.view.CloseAttempted || !leaf.view.CloseResultDefined || !leaf.view.Closed || leaf.closeErr != nil) {
		return nil, false, "", errors.Join(clients.ErrCodexLayerParseFailed, err, leaf.closeErr, errors.New("original project config close unconfirmed"))
	}
	if err != nil {
		if !leaf.view.Acquired && err == b.absenceResult && errors.Is(b.absenceNative, unix.ENOENT) {
			return nil, false, "", ctx.Err()
		}
		return nil, false, "", fmt.Errorf("%w: read original project config: %w", clients.ErrCodexLayerParseFailed, err)
	}
	if !leaf.view.Acquired || !leaf.view.IdentityDefined || leaf.view.IdentitySHA256 == nil || !b.view.PolicyQualified || raw == nil {
		return nil, false, "", fmt.Errorf("%w: original project config observation incomplete", clients.ErrCodexLayerParseFailed)
	}
	if err := ctx.Err(); err != nil {
		return nil, false, "", err
	}
	return raw, true, codexProjectLayerIdentityPOSIX(*leaf.view.IdentitySHA256), nil
}
