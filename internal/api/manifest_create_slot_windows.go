package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

type windowsManifestCreateSlot struct {
	dir     string
	handle  windows.Handle
	binding ConfigParentDirectoryIdentityV1
}

func openManifestCreateSlot(ctx context.Context, dir string) (manifestCreateSlot, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
		return nil, errors.New("manifest create slot: canonical absolute directory required")
	}
	h, err := openResolvedParentByComponentDescentWindows(filepath.Join(dir, "manifest.yaml"))
	if err != nil {
		return nil, err
	}
	binding, err := queryConfigParentDirectoryIdentity(h)
	if err != nil {
		return nil, errors.Join(err, windows.CloseHandle(h))
	}
	s := &windowsManifestCreateSlot{dir: dir, handle: h, binding: binding}
	if err := s.VerifyBinding(ctx); err != nil {
		return nil, errors.Join(err, s.Close())
	}
	return s, nil
}

func manifestCreateWindowsIdentity(id ConfigParentDirectoryIdentityV1) string {
	return fmt.Sprintf("%016x:%x", id.VolumeSerialNumber, id.FileID)
}

func (s *windowsManifestCreateSlot) Identity() string {
	return manifestCreateWindowsIdentity(s.binding)
}

func (s *windowsManifestCreateSlot) VerifyBinding(ctx context.Context) (retErr error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.handle == windows.InvalidHandle {
		return errors.New("manifest create slot: closed directory")
	}
	current, err := openResolvedParentByComponentDescentWindows(filepath.Join(s.dir, "manifest.yaml"))
	if err != nil {
		return err
	}
	defer func() { retErr = errors.Join(retErr, windows.CloseHandle(current)) }()
	id, err := queryConfigParentDirectoryIdentity(current)
	if err != nil {
		return err
	}
	if id != s.binding {
		return errors.New("manifest create slot: canonical directory binding changed")
	}
	return ctx.Err()
}

func manifestCreateWindowsLeaf(name string) bool {
	return filepath.IsLocal(name) && singleWindowsPathComponent(name) && strings.TrimRight(name, " .") == name && !strings.ContainsAny(name, `<>:"|?*`)
}

func manifestCreateWindowsEntry(h windows.Handle, name string) (manifestCreateSlotEntry, error) {
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return manifestCreateSlotEntry{}, err
	}
	if info.FileAttributes&(windows.FILE_ATTRIBUTE_DIRECTORY|windows.FILE_ATTRIBUTE_REPARSE_POINT) != 0 || info.NumberOfLinks != 1 {
		return manifestCreateSlotEntry{}, fmt.Errorf("manifest create slot: %q is not an ordinary single-link leaf", name)
	}
	size := uint64(info.FileSizeHigh)<<32 | uint64(info.FileSizeLow)
	if size > math.MaxInt64 {
		return manifestCreateSlotEntry{}, errors.New("manifest create slot: unrepresentable leaf size")
	}
	id, err := queryConfigParentDirectoryIdentity(h)
	if err != nil {
		return manifestCreateSlotEntry{}, err
	}
	return manifestCreateSlotEntry{Name: name, Identity: manifestCreateWindowsIdentity(id), Size: int64(size)}, nil
}

func (s *windowsManifestCreateSlot) openLeaf(name string, access, share uint32) (windows.Handle, error) {
	if !manifestCreateWindowsLeaf(name) {
		return windows.InvalidHandle, errors.New("manifest create slot: invalid leaf name")
	}
	h, err := ntOpenRelativeWithShareAccess(s.handle, name, access, share)
	if windowsAnchoredReadErrIsNotExist(err) {
		return windows.InvalidHandle, errors.Join(os.ErrNotExist, err)
	}
	return h, err
}

func (s *windowsManifestCreateSlot) Census(ctx context.Context) ([]manifestCreateSlotEntry, error) {
	if err := s.VerifyBinding(ctx); err != nil {
		return nil, err
	}
	var dup windows.Handle
	process := windows.CurrentProcess()
	if err := windows.DuplicateHandle(process, s.handle, process, &dup, 0, false, windows.DUPLICATE_SAME_ACCESS); err != nil {
		return nil, err
	}
	dir := os.NewFile(uintptr(dup), s.dir)
	if dir == nil {
		return nil, errors.Join(errors.New("manifest create slot: wrap retained directory"), windows.CloseHandle(dup))
	}
	names, err := dir.Readdirnames(-1)
	if err := errors.Join(err, dir.Close()); err != nil {
		return nil, err
	}
	entries := make([]manifestCreateSlotEntry, 0, len(names))
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		h, err := s.openLeaf(name, windows.FILE_READ_ATTRIBUTES, windows.FILE_SHARE_READ)
		if err != nil {
			return nil, err
		}
		entry, err := manifestCreateWindowsEntry(h, name)
		if err := errors.Join(err, windows.CloseHandle(h)); err != nil {
			return nil, err
		}
		entries = append(entries, entry)
	}
	if err := s.VerifyBinding(ctx); err != nil {
		return nil, err
	}
	return entries, nil
}

func (s *windowsManifestCreateSlot) CreateStage(ctx context.Context, name string) (*os.File, string, error) {
	if err := s.VerifyBinding(ctx); err != nil {
		return nil, "", err
	}
	if !manifestCreateWindowsLeaf(name) {
		return nil, "", errors.New("manifest create slot: invalid stage name")
	}
	h, err := ntCreateRelativeWithShareAccess(s.handle, name,
		windows.GENERIC_WRITE|windows.FILE_READ_ATTRIBUTES|windows.DELETE|windows.SYNCHRONIZE,
		windows.FILE_CREATE, windows.FILE_NON_DIRECTORY_FILE|windows.FILE_SYNCHRONOUS_IO_NONALERT|windows.FILE_OPEN_REPARSE_POINT,
		nil, windows.FILE_SHARE_READ)
	if isAlreadyExistsErr(err) {
		return nil, "", errors.Join(os.ErrExist, err)
	}
	if err != nil {
		return nil, "", err
	}
	entry, err := manifestCreateWindowsEntry(h, name)
	if err := errors.Join(err, ctx.Err()); err != nil {
		return nil, "", errors.Join(err, setFileDeleteOnClose(h), windows.CloseHandle(h))
	}
	f := os.NewFile(uintptr(h), name)
	if f == nil {
		return nil, "", errors.Join(errors.New("manifest create slot: wrap stage writer"), setFileDeleteOnClose(h), windows.CloseHandle(h))
	}
	return f, entry.Identity, nil
}

func manifestCreateWindowsFingerprint(f *os.File, entry manifestCreateSlotEntry, retain io.Writer) (manifestCreateSlotEntry, error) {
	if entry.Size == math.MaxInt64 {
		return manifestCreateSlotEntry{}, errors.New("manifest create slot: unrepresentable read size")
	}
	digest := sha256.New()
	var sink io.Writer = digest
	if retain != nil {
		sink = io.MultiWriter(digest, retain)
	}
	count, err := io.Copy(sink, io.LimitReader(f, entry.Size+1))
	if err != nil {
		return manifestCreateSlotEntry{}, err
	}
	after, err := manifestCreateWindowsEntry(windows.Handle(f.Fd()), entry.Name)
	if err != nil {
		return manifestCreateSlotEntry{}, err
	}
	if after != entry || count != entry.Size {
		return manifestCreateSlotEntry{}, errors.New("manifest create slot: leaf changed during read")
	}
	entry.SHA256 = hex.EncodeToString(digest.Sum(nil))
	return entry, nil
}

func (s *windowsManifestCreateSlot) PublishStageNoReplace(ctx context.Context, stage manifestCreateSlotEntry, finalName string) (sourceConsumed bool, retErr error) {
	if err := s.VerifyBinding(ctx); err != nil {
		return false, err
	}
	if !manifestCreateWindowsLeaf(finalName) || strings.EqualFold(stage.Name, finalName) {
		return false, errors.New("manifest create slot: invalid destination name")
	}
	// Restrict sharing so a still-open writer or a competing mutator cannot
	// coexist with the handle used to verify and publish the completed stage.
	h, err := s.openLeaf(stage.Name, windows.FILE_READ_DATA|windows.FILE_READ_ATTRIBUTES|windows.DELETE, windows.FILE_SHARE_READ)
	if err != nil {
		return false, err
	}
	f := os.NewFile(uintptr(h), stage.Name)
	if f == nil {
		return false, errors.Join(errors.New("manifest create slot: wrap publish source"), windows.CloseHandle(h))
	}
	defer func() { retErr = errors.Join(retErr, f.Close()) }()
	observed, err := manifestCreateWindowsEntry(h, stage.Name)
	if err != nil {
		return false, err
	}
	if observed.Identity != stage.Identity || observed.Size != stage.Size {
		return false, errors.New("manifest create slot: completed stage identity or size differs")
	}
	observed, err = manifestCreateWindowsFingerprint(f, observed, nil)
	if err != nil {
		return false, err
	}
	if observed.SHA256 != stage.SHA256 {
		return false, errors.New("manifest create slot: completed stage contents differ")
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if err := ntRenameRelativeNoReplace(h, s.handle, finalName); err != nil {
		if isAlreadyExistsErr(err) {
			return false, errors.Join(os.ErrExist, err)
		}
		return false, err
	}
	final, err := s.openLeaf(finalName, windows.FILE_READ_ATTRIBUTES, windows.FILE_SHARE_READ|windows.FILE_SHARE_DELETE)
	if err != nil {
		return true, err
	}
	entry, err := manifestCreateWindowsEntry(final, finalName)
	if err := errors.Join(err, windows.CloseHandle(final)); err != nil {
		return true, err
	}
	if entry.Identity != stage.Identity || entry.Size != stage.Size {
		return true, errors.New("manifest create slot: published leaf identity differs")
	}
	return true, s.VerifyBinding(ctx)
}

func (s *windowsManifestCreateSlot) RemoveOwnedStage(ctx context.Context, name, identity string) error {
	if err := s.VerifyBinding(ctx); err != nil {
		return err
	}
	h, err := s.openLeaf(name, windows.FILE_READ_ATTRIBUTES|windows.DELETE, windows.FILE_SHARE_READ)
	if err != nil {
		return err
	}
	entry, err := manifestCreateWindowsEntry(h, name)
	if err == nil && entry.Identity != identity {
		err = errors.New("manifest create slot: cleanup stage identity differs")
	}
	if err := errors.Join(err, ctx.Err()); err != nil {
		return errors.Join(err, windows.CloseHandle(h))
	}
	if err := errors.Join(setFileDeleteOnClose(h), windows.CloseHandle(h)); err != nil {
		return err
	}
	check, err := s.openLeaf(name, windows.FILE_READ_ATTRIBUTES, windows.FILE_SHARE_READ)
	if err == nil {
		return errors.Join(errors.New("manifest create slot: cleanup leaf is still present"), windows.CloseHandle(check))
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return s.VerifyBinding(ctx)
}

func (s *windowsManifestCreateSlot) ReadManifest(ctx context.Context, name string) (raw []byte, entry manifestCreateSlotEntry, retErr error) {
	if err := s.VerifyBinding(ctx); err != nil {
		return nil, manifestCreateSlotEntry{}, err
	}
	h, err := s.openLeaf(name, windows.FILE_READ_DATA|windows.FILE_READ_ATTRIBUTES, windows.FILE_SHARE_READ)
	if err != nil {
		return nil, manifestCreateSlotEntry{}, err
	}
	f := os.NewFile(uintptr(h), name)
	if f == nil {
		return nil, manifestCreateSlotEntry{}, errors.Join(errors.New("manifest create slot: wrap final leaf"), windows.CloseHandle(h))
	}
	defer func() { retErr = errors.Join(retErr, f.Close()) }()
	entry, err = manifestCreateWindowsEntry(h, name)
	if err != nil {
		return nil, manifestCreateSlotEntry{}, err
	}
	if entry.Size >= math.MaxInt {
		return nil, manifestCreateSlotEntry{}, errors.New("manifest create slot: unrepresentable read size")
	}
	var content bytes.Buffer
	entry, err = manifestCreateWindowsFingerprint(f, entry, &content)
	if err != nil {
		return nil, manifestCreateSlotEntry{}, err
	}
	if err := s.VerifyBinding(ctx); err != nil {
		return nil, manifestCreateSlotEntry{}, err
	}
	return content.Bytes(), entry, nil
}

func (s *windowsManifestCreateSlot) Close() error {
	if s.handle == windows.InvalidHandle {
		return nil
	}
	h := s.handle
	s.handle = windows.InvalidHandle
	return windows.CloseHandle(h)
}
