//go:build darwin || dragonfly || freebsd || illumos || linux || netbsd || openbsd

package api

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

type posixInstallAttemptFileIdentity struct {
	device, inode uint64
	change        unix.Timespec
}

type posixInstallAttemptSlot struct {
	path, base, lockName string
	parentFD, lockFD     int
	parent               posixManifestDirectoryIdentity
	lock                 posixInstallAttemptFileIdentity
	record               *posixInstallAttemptFileIdentity // nil denotes absence once observed
	recordObserved       bool
}

func openInstallAttemptBoundSlot(ctx context.Context, path string) (installAttemptBoundSlot, error) {
	parentDir, base := filepath.Dir(path), filepath.Base(path)
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || validateStateFileName(base) != nil {
		return nil, errors.New("install attempt: invalid state record path")
	}
	root, err := DaemonStateDirReadOnly()
	if err != nil {
		return nil, err
	}
	if root != parentDir {
		return nil, errors.New("install attempt: path outside daemon state root")
	}
	fd, err := takeSecureExistingPosixStateRoot(ctx, parentDir)
	if err != nil {
		return nil, err
	}
	parent, err := qualifiedPosixAdoptLeaseDirIdentity(fd)
	if err != nil {
		return nil, errors.Join(err, unix.Close(fd))
	}
	return &posixInstallAttemptSlot{
		path: path, base: base, lockName: base + ".lock", parentFD: fd, lockFD: -1, parent: parent,
	}, nil
}

func posixInstallAttemptIdentity(st unix.Stat_t) (posixInstallAttemptFileIdentity, error) {
	if st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink != 1 || int(st.Uid) != os.Getuid() || st.Mode&0o077 != 0 {
		return posixInstallAttemptFileIdentity{}, errors.New("install attempt: private regular single-link leaf required")
	}
	return posixInstallAttemptFileIdentity{device: uint64(st.Dev), inode: uint64(st.Ino), change: st.Ctim}, nil
}

func (s *posixInstallAttemptSlot) leafIdentity(name string) (posixInstallAttemptFileIdentity, error) {
	var st unix.Stat_t
	if err := unix.Fstatat(s.parentFD, name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return posixInstallAttemptFileIdentity{}, err
	}
	return posixInstallAttemptIdentity(st)
}

func (s *posixInstallAttemptSlot) verifyName(name string, want *posixInstallAttemptFileIdentity) error {
	current, err := s.leafIdentity(name)
	if errors.Is(err, fs.ErrNotExist) {
		if want == nil {
			return nil
		}
		return fmt.Errorf("install attempt: state entry %q disappeared", name)
	}
	if err == nil && want != nil && current == *want {
		return nil
	}
	return errors.Join(fmt.Errorf("install attempt: state entry %q changed", name), err)
}

func (s *posixInstallAttemptSlot) verifyBinding(ctx context.Context) error {
	if s.parentFD < 0 {
		return errors.New("install attempt: state slot closed")
	}
	// Re-walk solely for identity validation. All leaf actions use parentFD.
	currentFD, err := takeSecureExistingPosixStateRoot(ctx, filepath.Dir(s.path))
	if errors.Is(err, fs.ErrNotExist) {
		return errors.New("install attempt: daemon state root disappeared")
	}
	if err != nil {
		return fmt.Errorf("install attempt: revalidate daemon state root: %w", err)
	}
	current, err := qualifiedPosixAdoptLeaseDirIdentity(currentFD)
	if err := errors.Join(err, unix.Close(currentFD)); err != nil {
		return err
	}
	if current != s.parent {
		return errors.New("install attempt: daemon state root changed")
	}
	if s.lockFD >= 0 {
		if err := s.verifyName(s.lockName, &s.lock); err != nil {
			return err
		}
	}
	return ctx.Err()
}

func (s *posixInstallAttemptSlot) readRecord(ctx context.Context, limit int64) ([]byte, error) {
	s.recordObserved = false
	if err := s.verifyBinding(ctx); err != nil {
		return nil, err
	}
	var record *posixInstallAttemptFileIdentity
	qualify := func(st unix.Stat_t) error {
		observed, err := posixInstallAttemptIdentity(st)
		if err == nil {
			record = &observed
		}
		return err
	}
	raw, err := readStateFileLeafFromAdmittedParentModePOSIX(s.parentFD, s.path, func() bool { return true }, limit, false, false, nil, ctx, nil, true, qualify)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	if bindErr := s.verifyBinding(ctx); bindErr != nil {
		return nil, bindErr
	}
	if bindErr := s.verifyName(s.base, record); bindErr != nil {
		return nil, bindErr
	}
	s.record, s.recordObserved = record, true
	return raw, err
}

func (s *posixInstallAttemptSlot) lockExists(ctx context.Context) (bool, error) {
	if err := s.verifyBinding(ctx); err != nil {
		return false, err
	}
	_, err := s.leafIdentity(s.lockName)
	if errors.Is(err, fs.ErrNotExist) && s.lockFD < 0 {
		return false, nil
	}
	return err == nil, err
}

func (s *posixInstallAttemptSlot) tryLock(ctx context.Context, allowCreate bool) (_ string, _ bool, resultErr error) {
	if s.lockFD >= 0 {
		return "", false, errors.New("install attempt: state slot already locked")
	}
	if err := s.verifyBinding(ctx); err != nil {
		return "", false, err
	}
	flags := unix.O_RDWR | unix.O_NOFOLLOW | unix.O_NONBLOCK | unix.O_CLOEXEC
	fd, err := unix.Openat(s.parentFD, s.lockName, flags, 0)
	created := false
	if allowCreate && errors.Is(err, fs.ErrNotExist) {
		// The domain may grant creation only for a pristine record it has read.
		if !s.recordObserved || s.record == nil {
			return "", false, errors.New("install attempt: state lock needs an initialized record")
		}
		if err := s.verifyName(s.base, s.record); err != nil {
			return "", false, err
		}
		fd, err = unix.Openat(s.parentFD, s.lockName, flags|unix.O_CREAT|unix.O_EXCL, 0o600)
		created = err == nil
	}
	if err != nil {
		return "", false, fmt.Errorf("install attempt: open state lock: %w", err)
	}
	locked := false
	defer func() {
		if fd >= 0 {
			resultErr = errors.Join(resultErr, settlePosixInstallAttemptLock(fd, locked))
		}
	}()
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return "", false, err
	}
	identity, err := posixInstallAttemptIdentity(st)
	if err != nil {
		return "", false, err
	}
	locked, err = lockPosixAdoptLease(fd, true)
	if err != nil {
		return "", false, err
	}
	if locked && created {
		if st.Mode&0o777 != 0o600 {
			if err := unix.Fchmod(fd, 0o600); err != nil {
				return "", false, err
			}
			if err := unix.Fstat(fd, &st); err != nil {
				return "", false, err
			}
			identity, err = posixInstallAttemptIdentity(st)
			if err != nil {
				return "", false, err
			}
		}
		if err := errors.Join(unix.Fsync(fd), unix.Fsync(s.parentFD)); err != nil {
			return "", false, fmt.Errorf("install attempt: sync new state lock: %w", err)
		}
	}
	if err := s.verifyBinding(ctx); err != nil {
		return "", false, err
	}
	if err := s.verifyName(s.lockName, &identity); err != nil || !locked {
		return "", false, err
	}
	if created {
		if err := s.verifyName(s.base, s.record); err != nil {
			return "", false, err
		}
	}
	// The file is empty and never rewritten. Change time augments dev/inode
	// to distinguish recycling across releases; flock leaves these fields alone.
	digest := sha256.Sum256(fmt.Appendf(nil, "posix:%d:%d:%d:%d:%d:%d", s.parent.device, s.parent.inode,
		identity.device, identity.inode, identity.change.Sec, identity.change.Nsec))
	s.lockFD, s.lock, s.recordObserved = fd, identity, false
	fd = -1
	return fmt.Sprintf("%x", digest), true, nil
}

func (s *posixInstallAttemptSlot) replaceRecord(ctx context.Context, raw []byte) error {
	if !s.recordObserved {
		return errors.New("install attempt: state record preimage unavailable")
	}
	s.recordObserved = false
	if err := s.verifyBinding(ctx); err != nil {
		return err
	}
	if err := s.verifyName(s.base, s.record); err != nil {
		return err
	}
	if s.record == nil {
		if err := s.verifyName(s.lockName, nil); err != nil {
			return err
		}
		created, err := secureCreateClientConfigAt(s.parentFD, filepath.Dir(s.path), s.base, raw, false)
		if err != nil {
			return err
		}
		if !created {
			return errors.New("install attempt: state record appeared during creation")
		}
	} else {
		if s.lockFD < 0 {
			return errors.New("install attempt: replacement requires the state lock")
		}
		if err := s.replaceExistingRecord(ctx, raw); err != nil {
			return err
		}
	}
	return errors.Join(unix.Fsync(s.parentFD), s.verifyBinding(ctx))
}

// The client-config writer may unlink the canonical name after failed
// post-rename qualification. Attempt recovery must preserve that name on
// uncertainty and leave canonical readback to the domain.
func (s *posixInstallAttemptSlot) replaceExistingRecord(ctx context.Context, raw []byte) (resultErr error) {
	var suffix [16]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return err
	}
	temp := fmt.Sprintf(".%s.tmp.%x", s.base, suffix)
	fd, err := unix.Openat(s.parentFD, temp, unix.O_CREAT|unix.O_EXCL|unix.O_WRONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return err
	}
	published := false
	defer func() {
		if !published {
			resultErr = errors.Join(resultErr, s.unlinkUnpublishedRecord(fd, temp))
		}
		resultErr = errors.Join(resultErr, unix.Close(fd))
	}()
	if err := unix.Fchmod(fd, 0o600); err != nil {
		return err
	}
	if err := writeAllUnix(fd, raw); err != nil {
		return err
	}
	if err := unix.Fsync(fd); err != nil {
		return err
	}
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return err
	}
	identity, err := posixInstallAttemptIdentity(st)
	if err != nil {
		return err
	}
	if err := s.verifyBinding(ctx); err != nil {
		return err
	}
	if err := s.verifyName(s.base, s.record); err != nil {
		return err
	}
	if err := s.verifyName(temp, &identity); err != nil {
		return err
	}
	if err := unix.Renameat(s.parentFD, temp, s.parentFD, s.base); err != nil {
		return err
	}
	published = true
	// Rename may advance ctime. Compare the entry with the still-open object.
	if err := unix.Fstat(fd, &st); err != nil {
		return err
	}
	identity, err = posixInstallAttemptIdentity(st)
	if err != nil {
		return err
	}
	return s.verifyName(s.base, &identity)
}

func (s *posixInstallAttemptSlot) unlinkUnpublishedRecord(fd int, temp string) error {
	var opened, entry unix.Stat_t
	if err := unix.Fstat(fd, &opened); err != nil {
		return err
	}
	err := unix.Fstatat(s.parentFD, temp, &entry, unix.AT_SYMLINK_NOFOLLOW)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if opened.Dev != entry.Dev || opened.Ino != entry.Ino {
		return errors.New("install attempt: unpublished record name changed")
	}
	return unix.Unlinkat(s.parentFD, temp, 0)
}

func settlePosixInstallAttemptLock(fd int, locked bool) error {
	var unlockErr error
	if locked {
		unlockErr = unlockPosixAdoptLease(fd)
	}
	if err := errors.Join(unlockErr, unix.Close(fd)); err != nil {
		return errors.Join(ErrLockReleaseUnconfirmed, err)
	}
	return nil
}

func (s *posixInstallAttemptSlot) close() error {
	var err error
	if s.lockFD >= 0 {
		err = s.verifyBinding(context.Background())
		fd := s.lockFD
		s.lockFD = -1
		err = errors.Join(err, settlePosixInstallAttemptLock(fd, true))
	}
	if s.parentFD >= 0 {
		fd := s.parentFD
		s.parentFD = -1
		err = errors.Join(err, unix.Close(fd))
	}
	return err
}
