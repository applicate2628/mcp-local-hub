//go:build !windows

// internal/api/secure_create_parent_anywhere_posix.go
//
// POSIX leg of SecureCreateParentDirForConfigLock (bot PR #420 finding 1 + its
// residual F1). Creates the missing parent-directory chain of a client config
// WRITE TARGET COMPONENT-BY-COMPONENT, descending from the VOLUME ROOT "/"
// (NOT the user home — see the package doc in secure_create_parent_anywhere.go
// for why the home-containment bound is dropped here; NOT the nearest existing
// ancestor re-opened by absolute path — see the F1-residual note in that same
// package doc for why an absolute-path anchor re-open followed intermediate
// symlinks), refusing to follow any symlink at EVERY component.
//
// It reuses the SAME single-owner per-component create-or-open primitives
// (unix.Mkdirat + openExistingRealDirAt from
// secure_create_client_config_parent_posix.go — the two steps that
// mkdirOrOpenRealDirAt itself composes) as the G17 home-bounded creator, so the
// symlink-refusing mkdirat-0700 + O_NOFOLLOW open walk is NOT re-implemented —
// only the trust anchor differs (the volume root vs the user home). They are
// composed directly here (rather than calling mkdirOrOpenRealDirAt) ONLY so the
// existed-vs-created verdict can be surfaced for the single strict-mode gate;
// the create/open/fchmod semantics are byte-identical to mkdirOrOpenRealDirAt.

package api

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

func secureCreateParentDirAnywhereImpl(dir string, skipParentGate bool) error {
	_, err := secureParentDirAnywhereMode(nil, dir, skipParentGate, true)
	return err
}

func secureParentDirAnywhereMode(ctx context.Context, dir string, skipParentGate, createMissing bool) (bool, error) {
	return secureParentDirAnywhereModeVisit(ctx, dir, skipParentGate, createMissing, nil)
}

// secureParentDirAnywhereModeVisit borrows the admitted final parent only for
// the synchronous visitor. The visitor neither owns nor may retain its fd.
func secureParentDirAnywhereModeVisit(ctx context.Context, dir string, skipParentGate, createMissing bool, visit func(int) error) (bool, error) {
	return walkSecurePosixParentDir(ctx, dir, skipParentGate, createMissing, visit, nil)
}

// takeSecureExistingPosixStateRoot transfers the final descriptor of the
// same strict walk only after its other descriptors have settled. It does
// not create a directory, follow an ancestor symlink, or reopen the result.
func takeSecureExistingPosixStateRoot(ctx context.Context, dir string) (int, error) {
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir || filepath.Dir(dir) == dir {
		return -1, errors.New("secure state root requires a canonical non-volume-root directory")
	}
	fd := -1
	found, err := walkSecurePosixParentDir(ctx, dir, false, false, nil, &fd)
	if err != nil {
		return -1, err
	}
	if !found {
		return -1, &os.PathError{Op: "open", Path: dir, Err: os.ErrNotExist}
	}
	if fd < 0 {
		return -1, errors.New("secure state root walk did not transfer a descriptor")
	}
	return fd, nil
}

func walkSecurePosixParentDir(ctx context.Context, dir string, skipParentGate, createMissing bool, visit func(int) error, takeStateRoot *int) (exists bool, retErr error) {
	settleWalk := visit != nil || takeStateRoot != nil
	if settleWalk && (ctx == nil || skipParentGate || createMissing || (visit != nil && takeStateRoot != nil)) {
		return false, errors.New("secure mkparent: parent visit requires strict existing-only mode and context")
	}
	if ctx != nil && ctx.Err() != nil {
		return false, ctx.Err()
	}
	cleaned := filepath.Clean(dir)
	if cleaned == "" || cleaned == "." {
		return false, fmt.Errorf("secure mkparent: empty dir")
	}
	if !filepath.IsAbs(cleaned) {
		return false, fmt.Errorf("secure mkparent: dir %q is not absolute; cannot descend from volume root", dir)
	}

	// Split into components below the volume root. The LAST component IS part of
	// the descent (`dir` is the directory to create, not a file whose base is
	// dropped). Empty / "." entries are skipped defensively (filepath.Clean
	// already collapses them).
	rel := strings.TrimPrefix(cleaned, "/")
	parts := strings.Split(rel, "/")

	// Volume-root anchor. O_NOFOLLOW|O_DIRECTORY keep the descent uniform (the
	// root is never a symlink). The root carries no strict gate — the "deepest
	// existing prefix" verification (what the removed nearest-existing-ancestor
	// anchor used to gate) moves INTO the descent: the held parent fd at the
	// moment of the FIRST created component is gated once below. Plain read fd
	// (NOT the resolve-lane O_PATH search-only split) because this creator MUST
	// mkdirat into the deepest existing prefix and fchmod fresh dirs, exactly as
	// the G17 creator does from its home anchor.
	anchorFd, err := unix.Open("/", unix.O_DIRECTORY|unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return false, fmt.Errorf("secure mkparent: open volume-root anchor /: %w", err)
	}
	var walkCloseErr error
	anchorOpen := true
	closeAnchor := func() error {
		if !anchorOpen {
			return nil
		}
		anchorOpen = false
		return unix.Close(anchorFd)
	}
	defer func() {
		if err := closeAnchor(); settleWalk && err != nil {
			walkCloseErr = errors.Join(walkCloseErr, fmt.Errorf("secure mkparent: close volume-root anchor /: %w", err))
		}
		if walkCloseErr != nil {
			exists = false
			retErr = errors.Join(retErr, walkCloseErr)
		}
	}()

	// Descend every component fd-relative, creating each missing one. curFd is
	// always an open fd on the current real directory. gated tracks that the
	// single strict-mode parent-dir gate has fired so it runs at most once, on
	// the deepest existing prefix (the held parent fd of the first created
	// component). When `dir` already fully exists, no component is created and
	// the gate fires on `dir` itself's deepest existing parent — i.e. the last
	// existing prefix before the (already-existing) target, preserving the old
	// "gate the nearest existing ancestor" semantics.
	curFd := anchorFd
	closeCur := func() {
		if curFd != anchorFd {
			if err := unix.Close(curFd); settleWalk && err != nil {
				walkCloseErr = errors.Join(walkCloseErr, fmt.Errorf("secure mkparent: close walked parent: %w", err))
			}
		}
	}
	curPath := "/"
	gated := skipParentGate // skip lane: treat the gate as already satisfied.

	for _, comp := range parts {
		if ctx != nil && ctx.Err() != nil {
			closeCur()
			return false, ctx.Err()
		}
		if comp == "" || comp == "." {
			continue
		}
		nextPath := curPath
		if curPath == "/" {
			nextPath = "/" + comp
		} else {
			nextPath = curPath + "/" + comp
		}

		if takeStateRoot != nil && nextPath == cleaned {
			// Preserve the ordinary state-root owner's ancestor policy without
			// re-resolving it by name. The root itself still passes the strict gate.
			var st unix.Stat_t
			if err := unix.Fstat(curFd, &st); err != nil {
				closeCur()
				return false, fmt.Errorf("fstat state root parent %s: %w", curPath, err)
			}
			if err := posixDirSanityCheckAttributes(curPath, st.Mode&unix.S_IFMT == unix.S_IFDIR, uint32(st.Mode)&0o777, int(st.Uid), true); err != nil {
				closeCur()
				return false, err
			}
		}

		// mkdirat IS the atomic existence probe + create. EEXIST → the component
		// already exists (existing prefix); nil → freshly created (so curFd, its
		// parent, is the deepest existing prefix and must be gated before we
		// trust it as the create root).
		var mkErr error
		if createMissing {
			mkErr = unix.Mkdirat(curFd, comp, 0o700)
		}
		created := createMissing && mkErr == nil
		if mkErr != nil && !errors.Is(mkErr, unix.EEXIST) {
			closeCur()
			return false, fmt.Errorf("secure mkparent: mkdirat %s: %w", nextPath, mkErr)
		}

		if created && !gated {
			// curFd is the deepest existing prefix (parent of the first created
			// component). Strict gate: it must be owner-only. This is the single
			// gate that replaces the removed nearest-existing-ancestor anchor
			// gate; created dirs are 0700 by construction so only this existing
			// prefix needs verifying (the documented POSIX divergence — see
			// secure_create_client_config_parent_posix.go's package doc).
			if verr := verifyPosixParentDirFromFd(curFd); verr != nil {
				closeCur()
				return false, wrapParentGateRefusal(curPath, verr)
			}
			gated = true
		}

		// Open the component fd-relative O_NOFOLLOW so a symlink at this slot
		// (pre-existing OR race-planted between mkdirat-EEXIST and here) is
		// refused (ELOOP) and a non-dir fails (ENOTDIR). Same shared descent step
		// the G17 creator uses.
		nextFd, openErr := openExistingRealDirAt(curFd, comp)
		if openErr != nil {
			closeCur()
			if !createMissing && errors.Is(openErr, unix.ENOENT) {
				return false, nil
			}
			if created {
				// Created it but cannot re-open as a real dir — a hostile swap in
				// the microsecond window. Surface loud.
				return false, fmt.Errorf(
					"secure mkparent: created %s but re-open as real dir failed (possible concurrent swap): %w",
					nextPath, openErr,
				)
			}
			// EEXIST path: the existing entry is a symlink (ELOOP) or non-dir
			// (ENOTDIR). Refuse — never follow it.
			return false, fmt.Errorf(
				"secure mkparent: refuse to descend through non-directory or symlink at %s: %w",
				nextPath, openErr,
			)
		}
		if created {
			// Freshly created — re-assert 0700 against umask drift (matches
			// mkdirOrOpenRealDirAt).
			if cherr := unix.Fchmod(nextFd, 0o700); cherr != nil {
				_ = unix.Close(nextFd)
				closeCur()
				return false, fmt.Errorf("secure mkparent: fchmod %s: %w", nextPath, cherr)
			}
		}
		closeCur()
		curFd = nextFd
		curPath = nextPath
		if walkCloseErr != nil {
			// The preceding fd was already closed once. Settle its successor
			// once as well, then return both outcomes via the anchor finalizer.
			closeCur()
			return false, nil
		}
	}

	// `dir` fully existed (nothing created) and strict mode requested but the
	// gate never fired (no first-created component): gate the final held fd,
	// which is `dir` itself — its own owner-only posture is the deepest existing
	// prefix in that all-exists case. (Mirrors the old impl, which gated the
	// nearest existing ancestor = `dir` when `dir` already existed.)
	if !gated {
		if verr := verifyPosixParentDirFromFd(curFd); verr != nil {
			closeCur()
			return false, wrapParentGateRefusal(curPath, verr)
		}
	}
	if takeStateRoot != nil {
		if curFd == anchorFd {
			return false, errors.New("secure mkparent: cannot transfer the volume root")
		}
		if err := ctx.Err(); err != nil {
			closeCur()
			return false, err
		}
		if err := closeAnchor(); err != nil {
			closeCur()
			return false, fmt.Errorf("secure mkparent: close volume-root anchor /: %w", err)
		}
		if err := ctx.Err(); err != nil {
			closeCur()
			return false, err
		}
		*takeStateRoot = curFd
		return true, nil
	}
	if visit != nil {
		if curFd != anchorFd {
			defer func() {
				if err := unix.Close(curFd); err != nil {
					exists = false
					retErr = errors.Join(retErr, fmt.Errorf("secure mkparent: close admitted parent %s: %w", curPath, err))
				}
			}()
		}
		if err := ctx.Err(); err != nil {
			return false, err
		}
		if err := visit(curFd); err != nil {
			return false, err
		}
		if err := ctx.Err(); err != nil {
			return false, err
		}
		return true, nil
	}
	closeCur()
	return true, nil
}
