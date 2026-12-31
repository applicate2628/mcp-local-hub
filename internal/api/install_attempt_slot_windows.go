package api

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
)

// The domain serializes calls on this slot. Each native operation uses the
// retained parent and, once acquired, the original attempt lock.
type windowsInstallAttemptSlot struct {
	parent   windows.Handle
	parentID ConfigParentDirectoryIdentityV1
	base     string
	lock     windows.Handle

	recordObserved bool
	recordID       *ConfigParentDirectoryIdentityV1
}

func openInstallAttemptBoundSlot(ctx context.Context, path string) (installAttemptBoundSlot, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	base := filepath.Base(path)
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || !filepath.IsLocal(base) || !singleWindowsPathComponent(base) {
		return nil, errors.New("install attempt: canonical absolute record path required")
	}
	// The state directory comes from the domain. Descend without following
	// reparse points and apply the adopted lease owner's state-root checks
	// to the original retained handle.
	parent, err := openResolvedParentByComponentDescentWindows(path)
	if err != nil {
		return nil, fmt.Errorf("install attempt: open state parent: %w", err)
	}
	if err := refuseReparsePointHandle(parent); err != nil {
		return nil, errors.Join(fmt.Errorf("install attempt: state parent kind: %w", err), windows.CloseHandle(parent))
	}
	if err := verifyWindowsDACLFromHandle(parent); err != nil {
		return nil, errors.Join(fmt.Errorf("install attempt: state parent access: %w", err), windows.CloseHandle(parent))
	}
	id, err := queryConfigParentDirectoryIdentity(parent)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("install attempt: identify state parent: %w", err), windows.CloseHandle(parent))
	}
	if err := ctx.Err(); err != nil {
		return nil, errors.Join(err, windows.CloseHandle(parent))
	}
	return &windowsInstallAttemptSlot{parent: parent, parentID: id, base: base, lock: windows.InvalidHandle}, nil
}

func (s *windowsInstallAttemptSlot) lockExists(ctx context.Context) (exists bool, retErr error) {
	if err := s.checkOpen(ctx); err != nil {
		return false, err
	}
	// Inspect disk metadata only. ReadFile would conflict with a held
	// byte-range lock even when the lock leaf is empty.
	h, err := ntOpenRelative(s.parent, s.base+".lock", windows.FILE_READ_ATTRIBUTES|windows.READ_CONTROL)
	if windowsAnchoredReadErrIsNotExist(err) {
		return false, ctx.Err()
	}
	if err != nil {
		return false, fmt.Errorf("install attempt: inspect lock leaf: %w", err)
	}
	defer func() { retErr = errors.Join(retErr, windows.CloseHandle(h)) }()
	if err := verifyWindowsAdoptLeaseLeaf(h); err != nil {
		return false, fmt.Errorf("install attempt: qualify lock leaf: %w", err)
	}
	return true, ctx.Err()
}

func (s *windowsInstallAttemptSlot) tryLock(ctx context.Context, allowCreate bool) (identity string, acquired bool, retErr error) {
	if err := s.checkOpen(ctx); err != nil {
		return "", false, err
	}
	if s.lock != windows.InvalidHandle {
		return "", false, errors.New("install attempt: slot already holds the lock")
	}

	const access = windows.GENERIC_READ | windows.GENERIC_WRITE | windows.READ_CONTROL
	const share = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE
	leaf := s.base + ".lock"
	h, err := ntOpenRelativeWithShareAccess(s.parent, leaf, access, share)
	if allowCreate && windowsAnchoredReadErrIsNotExist(err) {
		if err := ctx.Err(); err != nil {
			return "", false, err
		}
		sd, sdErr := buildRestrictiveSecurityDescriptor()
		if sdErr != nil {
			return "", false, fmt.Errorf("install attempt: secure lock creation: %w", sdErr)
		}
		h, err = ntCreateRelativeWithShareAccess(s.parent, leaf, access|windows.SYNCHRONIZE, windows.FILE_CREATE,
			windows.FILE_NON_DIRECTORY_FILE|windows.FILE_SYNCHRONOUS_IO_NONALERT|windows.FILE_OPEN_REPARSE_POINT, sd, share)
		if isAlreadyExistsErr(err) {
			h, err = ntOpenRelativeWithShareAccess(s.parent, leaf, access, share)
		}
	}
	if err != nil {
		if windowsAnchoredReadErrIsNotExist(err) {
			err = errors.Join(os.ErrNotExist, err)
		}
		return "", false, fmt.Errorf("install attempt: open lock leaf: %w", err)
	}
	locked := false
	defer func() {
		if s.lock == h {
			return
		}
		var unlockErr error
		if locked {
			unlockErr = unlockWindowsAdoptLease(h)
		}
		if cleanupErr := errors.Join(unlockErr, windows.CloseHandle(h)); cleanupErr != nil {
			retErr = errors.Join(retErr, ErrLockReleaseUnconfirmed, cleanupErr)
		}
	}()
	if err := verifyWindowsAdoptLeaseLeaf(h); err != nil {
		return "", false, fmt.Errorf("install attempt: qualify opened lock leaf: %w", err)
	}
	lockID, err := queryConfigParentDirectoryIdentity(h)
	if err != nil {
		return "", false, fmt.Errorf("install attempt: identify opened lock leaf: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return "", false, err
	}
	locked, err = lockWindowsAdoptLease(h, true)
	if err != nil {
		return "", false, fmt.Errorf("install attempt: acquire lock: %w", err)
	}
	if err := ctx.Err(); err != nil || !locked {
		return "", false, err
	}

	var key [48]byte // Two fixed-width FILE_ID_INFO identities, parent then lock.
	binary.LittleEndian.PutUint64(key[:8], s.parentID.VolumeSerialNumber)
	copy(key[8:24], s.parentID.FileID[:])
	binary.LittleEndian.PutUint64(key[24:32], lockID.VolumeSerialNumber)
	copy(key[32:], lockID.FileID[:])
	sum := sha256.Sum256(key[:])
	s.lock = h
	return hex.EncodeToString(sum[:]), true, nil
}

func (s *windowsInstallAttemptSlot) readRecord(ctx context.Context, maxBytes int64) (contents []byte, retErr error) {
	s.recordObserved, s.recordID = false, nil
	if err := s.checkOpen(ctx); err != nil {
		return nil, err
	}
	if maxBytes < 0 || maxBytes == math.MaxInt64 {
		return nil, errors.New("install attempt: a bounded record size is required")
	}

	h, err := ntOpenRelative(s.parent, s.base, windows.FILE_READ_DATA|windows.FILE_READ_ATTRIBUTES|windows.READ_CONTROL)
	if windowsAnchoredReadErrIsNotExist(err) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		s.recordObserved = true
		return nil, os.ErrNotExist
	}
	if err != nil {
		return nil, fmt.Errorf("install attempt: open record: %w", err)
	}
	f := os.NewFile(uintptr(h), s.base)
	if f == nil {
		return nil, errors.Join(errors.New("install attempt: wrap opened record"), windows.CloseHandle(h))
	}
	var id ConfigParentDirectoryIdentityV1
	defer func() {
		retErr = errors.Join(retErr, f.Close(), ctx.Err())
		if retErr == nil {
			s.recordObserved, s.recordID = true, &id
		} else {
			contents = nil
		}
	}()
	if err := verifyWindowsAdoptLeaseLeaf(h); err != nil {
		return nil, fmt.Errorf("install attempt: qualify opened record: %w", err)
	}
	id, err = queryConfigParentDirectoryIdentity(h)
	if err != nil {
		return nil, fmt.Errorf("install attempt: identify opened record: %w", err)
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("install attempt: read record: %w", err)
	}
	if int64(len(raw)) > maxBytes {
		return nil, errors.New("install attempt: record exceeds byte limit")
	}
	return raw, nil
}

func (s *windowsInstallAttemptSlot) replaceRecord(ctx context.Context, contents []byte) (retErr error) {
	if err := s.checkOpen(ctx); err != nil {
		return err
	}
	if !s.recordObserved || (s.recordID != nil && s.lock == windows.InvalidHandle) {
		return errors.New("install attempt: record write has no qualified preimage")
	}
	before := s.recordID
	s.recordObserved, s.recordID = false, nil

	sd, err := buildRestrictiveSecurityDescriptor()
	if err != nil {
		return fmt.Errorf("install attempt: secure record creation: %w", err)
	}
	temp, err := ntCreateRelative(s.parent, "."+s.base+"."+rand.Text()+".tmp",
		windows.DELETE|windows.GENERIC_WRITE|windows.READ_CONTROL|windows.FILE_READ_ATTRIBUTES|windows.SYNCHRONIZE,
		windows.FILE_CREATE, windows.FILE_NON_DIRECTORY_FILE|windows.FILE_SYNCHRONOUS_IO_NONALERT, sd)
	if err != nil {
		return fmt.Errorf("install attempt: create record temporary: %w", err)
	}
	published := false
	defer func() {
		if !published {
			retErr = errors.Join(retErr, setFileDeleteOnClose(temp))
		}
		retErr = errors.Join(retErr, windows.CloseHandle(temp))
	}()
	if err := verifyWindowsAdoptLeaseLeaf(temp); err != nil {
		return fmt.Errorf("install attempt: qualify record temporary: %w", err)
	}
	if err := windowsWriteAll(temp, contents); err != nil {
		return fmt.Errorf("install attempt: write record temporary: %w", err)
	}
	if err := windows.FlushFileBuffers(temp); err != nil {
		return fmt.Errorf("install attempt: flush record temporary: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if before == nil {
		err = ntRenameRelativeNoReplace(temp, s.parent, s.base)
	} else {
		if err := s.checkRecordPreimage(*before); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		err = ntRenameRelative(temp, s.parent, s.base)
	}
	if err != nil {
		return fmt.Errorf("install attempt: publish record: %w", err)
	}
	published = true
	return nil
}

// The manifest and attempt locks serialize cooperative writers. Before
// replacing, refuse an absent or changed entry observed inside that boundary.
func (s *windowsInstallAttemptSlot) checkRecordPreimage(want ConfigParentDirectoryIdentityV1) (retErr error) {
	h, err := ntOpenRelative(s.parent, s.base, windows.FILE_READ_ATTRIBUTES|windows.READ_CONTROL)
	if err != nil {
		return fmt.Errorf("install attempt: reopen record preimage: %w", err)
	}
	defer func() { retErr = errors.Join(retErr, windows.CloseHandle(h)) }()
	if err := verifyWindowsAdoptLeaseLeaf(h); err != nil {
		return fmt.Errorf("install attempt: qualify record preimage: %w", err)
	}
	id, err := queryConfigParentDirectoryIdentity(h)
	if err != nil {
		return fmt.Errorf("install attempt: identify record preimage: %w", err)
	}
	if id != want {
		return errors.New("install attempt: record preimage changed")
	}
	return nil
}

func (s *windowsInstallAttemptSlot) checkOpen(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.parent == windows.InvalidHandle {
		return errors.New("install attempt: slot is closed")
	}
	return nil
}

func (s *windowsInstallAttemptSlot) close() error {
	parent, lock := s.parent, s.lock
	s.parent, s.lock = windows.InvalidHandle, windows.InvalidHandle
	var err error
	if lock != windows.InvalidHandle {
		err = errors.Join(unlockWindowsAdoptLease(lock), windows.CloseHandle(lock))
	}
	if parent != windows.InvalidHandle {
		err = errors.Join(err, windows.CloseHandle(parent))
	}
	return err
}
