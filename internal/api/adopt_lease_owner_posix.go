//go:build !windows

package api

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

type posixAdoptLease struct {
	namespace, handle int
	leaf, stateRoot   string
	dev, ino          uint64
	readRoot          *posixManifestLeaseRoot
}

type posixManifestLeaseRoot struct{ fd int }

func (r *posixManifestLeaseRoot) close() error {
	if r == nil || r.fd < 0 {
		return nil
	}
	fd := r.fd
	r.fd = -1
	return unix.Close(fd)
}

func acquireOriginalPosixInstallManifestLease(ctx context.Context, manifest string) (adoptManifestLeasePlatform, bool, error) {
	lease, acquired, err := acquirePosixAdoptManifestLeaseWithRoot(ctx, manifest, false, &posixManifestLeaseRoot{fd: -1})
	if err != nil || !acquired {
		return nil, acquired, err
	}
	return lease, true, nil
}

// acquireAdoptManifestLeasePlatform serializes cooperators through the
// persistent, owner-only namespace guard before it opens a manifest slot.
func acquireAdoptManifestLeasePlatform(manifest string) (adoptManifestLeasePlatform, bool, error) {
	lease, acquired, err := acquirePosixAdoptManifestLease(manifest, true)
	if err != nil || !acquired {
		return nil, acquired, err
	}
	return lease, true, nil
}

// withExistingPosixManifestMutationLease lends the ordinary owner only for a
// synchronous read-only observation and lends the admitted state-root path.
// A visitor result is tentative until the retained slot and handles settle.
func withExistingPosixManifestMutationLease(ctx context.Context, manifest string, visit func(string) error) (resultErr error) {
	if ctx == nil || visit == nil {
		return newLeaseFailure(adoptLeaseFailureNamespaceRefused, false, false)
	}
	if err := checkManifestName(manifest); err != nil {
		return newLeaseFailure(adoptLeaseFailureNamespaceRefused, false, false, err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	lease, acquired, err := acquirePosixAdoptManifestLease(manifest, false)
	if err != nil {
		return err
	}
	if !acquired || lease == nil {
		return newLeaseFailure(adoptLeaseFailureNamespaceRefused, false, false)
	}
	defer func() { resultErr = errors.Join(resultErr, lease.settleRetainingSlot(), ctx.Err()) }()
	if err := ctx.Err(); err != nil {
		return err
	}
	return visit(lease.stateRoot)
}

func acquirePosixAdoptManifestLease(manifest string, create bool) (*posixAdoptLease, bool, error) {
	return acquirePosixAdoptManifestLeaseWithRoot(nil, manifest, create, nil)
}

func acquirePosixAdoptManifestLeaseWithRoot(ctx context.Context, manifest string, create bool, readRoot *posixManifestLeaseRoot) (_ *posixAdoptLease, acquired bool, retErr error) {
	defer func() {
		if !acquired {
			if err := readRoot.close(); err != nil {
				retErr = leaseCleanupFailure(retErr, err)
			}
		}
	}()
	ns, root, err := openPosixAdoptLeaseNamespace(ctx, create, readRoot)
	if err != nil {
		return nil, false, newLeaseFailure(adoptLeaseFailureNamespaceRefused, false, false, err)
	}
	openLeaf := openPosixExistingAdoptLeaseLeaf
	if create {
		openLeaf = openOrCreatePosixAdoptLeaseLeaf
	}
	leafOpenFailure := func(primary, cleanup error) error {
		if !create && cleanup == nil {
			return newLeaseFailure(adoptLeaseFailureNamespaceRefused, false, false, primary)
		}
		return leaseCleanupFailure(primary, cleanup)
	}
	guard, err := openLeaf(ns, adoptLeaseNamespaceLockLeaf)
	if err != nil {
		return nil, false, leafOpenFailure(err, unix.Close(ns))
	}
	guardLocked, err := lockPosixAdoptLease(guard, true)
	if err != nil {
		return nil, false, leaseCleanupFailure(err, unix.Close(guard), unix.Close(ns))
	}
	if !guardLocked {
		if cleanup := errors.Join(unix.Close(guard), unix.Close(ns)); cleanup != nil {
			return nil, false, leaseCleanupFailure(cleanup)
		}
		return nil, false, newLeaseFailure(adoptLeaseFailureGuardBusy, true, false)
	}
	guardCleanup := func() error { return errors.Join(unlockPosixAdoptLease(guard), unix.Close(guard)) }
	if adoptLeaseBeforeSlotOpenHook != nil {
		if err := adoptLeaseBeforeSlotOpenHook(); err != nil {
			return nil, false, leaseCleanupFailure(err, guardCleanup(), unix.Close(ns))
		}
	}
	leaf := manifest + adoptManifestLeaseSuffix
	h, err := openLeaf(ns, leaf)
	if err != nil {
		return nil, false, leafOpenFailure(err, errors.Join(guardCleanup(), unix.Close(ns)))
	}
	locked, err := lockPosixAdoptLease(h, true)
	if err != nil {
		return nil, false, leaseCleanupFailure(err, unix.Close(h), guardCleanup(), unix.Close(ns))
	}
	if !locked {
		if cleanup := errors.Join(unix.Close(h), guardCleanup(), unix.Close(ns)); cleanup != nil {
			return nil, false, leaseCleanupFailure(cleanup)
		}
		return nil, false, newLeaseFailure(adoptLeaseFailureBusy, true, false)
	}
	var st unix.Stat_t
	if err := unix.Fstat(h, &st); err != nil {
		return nil, false, leaseCleanupFailure(err, unlockPosixAdoptLease(h), unix.Close(h), guardCleanup(), unix.Close(ns))
	}
	if err := guardCleanup(); err != nil {
		return nil, false, leaseCleanupFailure(err, unlockPosixAdoptLease(h), unix.Close(h), unix.Close(ns))
	}
	return &posixAdoptLease{namespace: ns, handle: h, leaf: leaf, stateRoot: root, dev: uint64(st.Dev), ino: st.Ino, readRoot: readRoot}, true, nil
}

func openPosixAdoptLeaseNamespace(ctx context.Context, create bool, readRoot *posixManifestLeaseRoot) (int, string, error) {
	if create && readRoot != nil {
		return -1, "", errors.New("adopt lease namespace: retained root requires an existing owner")
	}
	resolveRoot := DaemonStateDir
	if !create {
		resolveRoot = DaemonStateDirReadOnly
	}
	root, err := resolveRoot()
	if err != nil {
		return -1, "", fmt.Errorf("adopt lease namespace: state root unavailable")
	}
	var rfd int
	if readRoot != nil {
		rfd, err = takeSecureExistingPosixStateRoot(ctx, root)
		if err != nil {
			return -1, "", fmt.Errorf("adopt lease namespace: state root denied: %w", err)
		}
	} else {
		if !create {
			if !filepath.IsAbs(root) || filepath.Clean(root) != root {
				return -1, "", fmt.Errorf("adopt lease namespace: state root denied")
			}
			if err := posixDirSanityCheck(filepath.Dir(root)); err != nil {
				return -1, "", fmt.Errorf("adopt lease namespace: state parent denied: %w", err)
			}
		}
		rfd, err = unix.Open(root, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
		if err != nil {
			return -1, "", fmt.Errorf("adopt lease namespace: state root denied")
		}
		if err := verifyPosixAdoptLeaseDir(rfd); err != nil {
			return -1, "", errors.Join(err, unix.Close(rfd))
		}
	}
	if create {
		if err := unix.Mkdirat(rfd, adoptProvenanceSnapshotSubdir, 0o700); err != nil && !errors.Is(err, unix.EEXIST) {
			return -1, "", errors.Join(fmt.Errorf("adopt lease namespace: create failed"), err, unix.Close(rfd))
		}
	}
	ns, err := unix.Openat(rfd, adoptProvenanceSnapshotSubdir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	var closeErr error
	if err != nil || readRoot == nil {
		closeErr = unix.Close(rfd)
	} else {
		readRoot.fd = rfd // the acquisition owns the original root on every later exit
	}
	if err != nil {
		return -1, "", errors.Join(fmt.Errorf("adopt lease namespace: open failed"), err, closeErr)
	}
	if err := verifyPosixAdoptLeaseDir(ns); err != nil {
		return -1, "", errors.Join(err, unix.Close(ns), closeErr)
	}
	if closeErr != nil {
		return -1, "", errors.Join(fmt.Errorf("adopt lease namespace: state root close failed"), unix.Close(ns), closeErr)
	}
	return ns, root, nil
}

type posixManifestDirectoryIdentity struct{ device, inode uint64 }

func verifyPosixAdoptLeaseDir(fd int) error {
	_, err := qualifiedPosixAdoptLeaseDirIdentity(fd)
	return err
}

func qualifiedPosixAdoptLeaseDirIdentity(fd int) (posixManifestDirectoryIdentity, error) {
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil || st.Mode&unix.S_IFMT != unix.S_IFDIR || int(st.Uid) != os.Getuid() || st.Mode&0o077 != 0 {
		return posixManifestDirectoryIdentity{}, fmt.Errorf("adopt lease namespace: directory refused")
	}
	return posixManifestDirectoryIdentity{device: uint64(st.Dev), inode: st.Ino}, nil
}

type posixManifestRootObservation struct {
	root, namespace posixManifestDirectoryIdentity
}

// observeOriginalPosixManifestRoot reports identity only; it lends no fd,
// pathname authority, or permission after the enclosing borrow settles.
func (b *installManifestLeaseBorrow) observeOriginalPosixManifestRoot(ctx context.Context, manifest string) (posixManifestRootObservation, error) {
	var empty posixManifestRootObservation
	if ctx == nil || !b.holds(manifest) {
		return empty, newLeaseFailure(adoptLeaseFailureNamespaceRefused, false, false)
	}
	if err := ctx.Err(); err != nil {
		return empty, err
	}
	l, ok := b.original.impl.(*posixAdoptLease)
	if !ok || l.handle < 0 || l.namespace < 0 || l.readRoot == nil || l.readRoot.fd < 0 {
		return empty, newLeaseFailure(adoptLeaseFailureNamespaceRefused, false, false)
	}
	root, err := qualifiedPosixAdoptLeaseDirIdentity(l.readRoot.fd)
	if err != nil {
		return empty, newLeaseFailure(adoptLeaseFailureNamespaceRefused, false, false, err)
	}
	namespace, err := qualifiedPosixAdoptLeaseDirIdentity(l.namespace)
	if err != nil {
		return empty, newLeaseFailure(adoptLeaseFailureNamespaceRefused, false, false, err)
	}
	ns, err := unix.Openat(l.readRoot.fd, adoptProvenanceSnapshotSubdir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return empty, newLeaseFailure(adoptLeaseFailureNamespaceRefused, false, false, err)
	}
	current, identityErr := qualifiedPosixAdoptLeaseDirIdentity(ns)
	if closeErr := unix.Close(ns); closeErr != nil {
		return empty, leaseCleanupFailure(identityErr, closeErr)
	}
	if identityErr != nil || current != namespace {
		return empty, newLeaseFailure(adoptLeaseFailureNamespaceRefused, false, false, identityErr)
	}
	if err := ctx.Err(); err != nil {
		return empty, err
	}
	return posixManifestRootObservation{root: root, namespace: namespace}, nil
}

func openOrCreatePosixAdoptLeaseLeaf(ns int, leaf string) (int, error) {
	fd, err := unix.Openat(ns, leaf, unix.O_RDWR|unix.O_CREAT|unix.O_EXCL|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0o600)
	if errors.Is(err, unix.EEXIST) {
		fd, err = unix.Openat(ns, leaf, unix.O_RDWR|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	}
	if err != nil {
		return -1, fmt.Errorf("adopt lease: leaf open denied")
	}
	if err := verifyPosixAdoptLeaseLeaf(fd); err != nil {
		return -1, errors.Join(err, unix.Close(fd))
	}
	return fd, nil
}

func openPosixExistingAdoptLeaseLeaf(ns int, leaf string) (int, error) {
	fd, err := unix.Openat(ns, leaf, unix.O_RDWR|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return -1, fmt.Errorf("adopt lease: leaf open denied")
	}
	if err := verifyPosixAdoptLeaseLeaf(fd); err != nil {
		return -1, errors.Join(err, unix.Close(fd))
	}
	return fd, nil
}

func verifyPosixAdoptLeaseLeaf(fd int) error {
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil || st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink != 1 || int(st.Uid) != os.Getuid() || st.Mode&0o077 != 0 {
		return fmt.Errorf("adopt lease: leaf identity refused")
	}
	return nil
}

func lockPosixAdoptLease(fd int, nonBlocking bool) (bool, error) {
	mode := unix.LOCK_EX
	if nonBlocking {
		mode |= unix.LOCK_NB
	}
	if err := unix.Flock(fd, mode); err != nil {
		if nonBlocking && (errors.Is(err, unix.EWOULDBLOCK) || errors.Is(err, unix.EAGAIN)) {
			return false, nil
		}
		return false, fmt.Errorf("adopt lease: lock failed")
	}
	return true, nil
}

func unlockPosixAdoptLease(fd int) error { return unix.Flock(fd, unix.LOCK_UN) }

func (l *posixAdoptLease) unlock() error {
	if l == nil || l.handle < 0 {
		return nil
	}
	h, ns, root := l.handle, l.namespace, l.readRoot
	l.handle, l.namespace, l.readRoot = -1, -1, nil
	return errors.Join(unlockPosixAdoptLease(h), unix.Close(h), unix.Close(ns), injectedAdoptLeaseUnlockFailure(), root.close())
}

func (l *posixAdoptLease) releaseAndRemove() error {
	if l != nil && l.readRoot != nil {
		// The opted-in original Install lease has the lock-only lifecycle.
		return leaseCleanupFailure(errors.New("adopt lease: root borrow requires lock-only settlement"), l.unlock())
	}
	return l.settleRetainingSlot()
}

func (l *posixAdoptLease) settleRetainingSlot() error {
	if l == nil || l.handle < 0 || l.namespace < 0 {
		return leaseCleanupFailure(fmt.Errorf("adopt lease: missing settlement handle"))
	}
	guard, err := openPosixExistingAdoptLeaseLeaf(l.namespace, adoptLeaseNamespaceLockLeaf)
	if err != nil {
		return leaseCleanupFailure(err, l.unlock())
	}
	guardLocked, err := lockPosixAdoptLease(guard, true)
	if err != nil {
		return leaseCleanupFailure(err, unix.Close(guard), l.unlock())
	}
	if !guardLocked {
		if cleanup := errors.Join(unix.Close(guard), l.unlock()); cleanup != nil {
			return leaseCleanupFailure(cleanup)
		}
		return newLeaseFailure(adoptLeaseFailureGuardBusy, true, false)
	}
	guardCleanup := func() error { return errors.Join(unlockPosixAdoptLease(guard), unix.Close(guard)) }
	var primary error
	if adoptLeaseBeforeSettlementHook != nil {
		primary = adoptLeaseBeforeSettlementHook()
	}
	current, openErr := openPosixExistingAdoptLeaseLeaf(l.namespace, l.leaf)
	if openErr != nil {
		// POSIX has no descriptor-bound unlink primitive. A canonical-name open
		// failure therefore means replacement/compromise, never permission to
		// touch the name by unlink or rename.
		primary = errors.Join(primary, newLeaseFailure(adoptLeaseFailureSlotReplaced, false, true, openErr))
	} else {
		var st unix.Stat_t
		if err := unix.Fstat(current, &st); err != nil || uint64(st.Dev) != l.dev || st.Ino != l.ino {
			primary = errors.Join(primary, newLeaseFailure(adoptLeaseFailureSlotReplaced, false, true, err))
		}
		primary = errors.Join(primary, unix.Close(current))
	}
	h := l.handle
	l.handle = -1
	cleanup := errors.Join(unlockPosixAdoptLease(h), unix.Close(h))
	if primary == nil && cleanup == nil {
		if adoptLeaseBeforeFinalReadbackHook != nil {
			cleanup = errors.Join(cleanup, adoptLeaseBeforeFinalReadbackHook())
		}
		current, err := openPosixExistingAdoptLeaseLeaf(l.namespace, l.leaf)
		if err != nil {
			cleanup = errors.Join(cleanup, newLeaseFailure(adoptLeaseFailureSlotReplaced, false, true, err))
		} else {
			var st unix.Stat_t
			if err := unix.Fstat(current, &st); err != nil || uint64(st.Dev) != l.dev || st.Ino != l.ino {
				cleanup = errors.Join(cleanup, newLeaseFailure(adoptLeaseFailureSlotReplaced, false, true, err))
			}
			cleanup = errors.Join(cleanup, unix.Close(current))
		}
	}
	guardErr := guardCleanup()
	ns := l.namespace
	l.namespace = -1
	nsErr := unix.Close(ns)
	result := errors.Join(primary, cleanup, guardErr, nsErr)
	if result != nil {
		if hasLeaseFailureID(result, adoptLeaseFailureSlotReplaced) {
			return newLeaseFailure(adoptLeaseFailureSlotReplaced, false, true, result)
		}
		return leaseCleanupFailure(result)
	}
	return nil
}
