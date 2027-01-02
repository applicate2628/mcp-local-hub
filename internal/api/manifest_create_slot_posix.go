//go:build darwin || dragonfly || freebsd || illumos || linux || netbsd || openbsd

package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"golang.org/x/sys/unix"
)

type posixManifestCreateSlot struct {
	path     string
	fd       int
	identity string
	stages   map[string]*os.File
}

func openManifestCreateSlot(ctx context.Context, path string) (manifestCreateSlot, error) {
	if ctx == nil || !filepath.IsAbs(path) || filepath.Clean(path) != path || filepath.Dir(path) == path {
		return nil, errors.New("manifest create: clean absolute slot directory required")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	fd, identity, err := openPosixManifestCreateDirectory(path)
	if err != nil {
		return nil, err
	}
	slot := &posixManifestCreateSlot{path: path, fd: fd, identity: identity, stages: make(map[string]*os.File)}
	if err := slot.VerifyBinding(ctx); err != nil {
		return nil, errors.Join(err, slot.Close())
	}
	return slot, nil
}

func openPosixManifestCreateDirectory(path string) (int, string, error) {
	// The existing no-follow component walker opens the parent of the
	// supplied target. This operand merely selects the slot directory.
	fd, err := openResolvedParentByComponentDescentPosix(filepath.Join(path, "manifest.yaml"))
	if err != nil {
		return -1, "", err
	}
	identity, err := posixManifestCreateDirectoryIdentity(fd, path)
	if err != nil {
		return -1, "", errors.Join(err, unix.Close(fd))
	}
	return fd, identity, nil
}

func posixManifestCreateDirectoryIdentity(fd int, path string) (string, error) {
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		return "", err
	}
	if err := posixDirSanityCheckAttributes(path, stat.Mode&unix.S_IFMT == unix.S_IFDIR, uint32(stat.Mode)&0o777, int(stat.Uid), true); err != nil {
		return "", err
	}
	return posixManifestCreateIdentity(stat), nil
}

func posixManifestCreateIdentity(stat unix.Stat_t) string {
	return fmt.Sprintf("posix:%d:%d", stat.Dev, stat.Ino)
}

func (s *posixManifestCreateSlot) Identity() string { return s.identity }

func (s *posixManifestCreateSlot) VerifyBinding(ctx context.Context) error {
	if s.fd < 0 || ctx == nil {
		return errors.New("manifest create: slot unavailable")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	fd, identity, err := openPosixManifestCreateDirectory(s.path)
	if err != nil {
		return err
	}
	closeErr := unix.Close(fd)
	if identity != s.identity {
		return errors.Join(errors.New("manifest create: slot directory replaced"), closeErr)
	}
	return errors.Join(ctx.Err(), closeErr)
}

func (s *posixManifestCreateSlot) lstat(name string) (unix.Stat_t, error) {
	var stat unix.Stat_t
	if validateStateFileName(name) != nil || strings.ContainsRune(name, 0) {
		return stat, errors.New("manifest create: slot leaf required")
	}
	err := unix.Fstatat(s.fd, name, &stat, unix.AT_SYMLINK_NOFOLLOW)
	return stat, err
}

func posixManifestCreateEntry(name string, stat unix.Stat_t) (manifestCreateSlotEntry, error) {
	if stat.Mode&unix.S_IFMT != unix.S_IFREG || stat.Nlink != 1 || stat.Size < 0 {
		return manifestCreateSlotEntry{}, errors.New("manifest create: ordinary single-link leaf required")
	}
	return manifestCreateSlotEntry{Name: name, Identity: posixManifestCreateIdentity(stat), Size: stat.Size}, nil
}

func (s *posixManifestCreateSlot) Census(ctx context.Context) (_ []manifestCreateSlotEntry, resultErr error) {
	if err := s.VerifyBinding(ctx); err != nil {
		return nil, err
	}
	// Open a new directory stream so repeated censuses start at the first entry.
	fd, err := openExistingRealDirAt(s.fd, ".")
	if err != nil {
		return nil, err
	}
	dir := os.NewFile(uintptr(fd), s.path)
	defer func() { resultErr = errors.Join(resultErr, dir.Close()) }()

	var before unix.Stat_t
	if err := unix.Fstat(fd, &before); err != nil {
		return nil, err
	}
	var entries []manifestCreateSlotEntry
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		names, readErr := dir.Readdirnames(64)
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return nil, readErr
		}
		for _, name := range names {
			stat, err := s.lstat(name)
			if err != nil {
				return nil, err
			}
			entry, err := posixManifestCreateEntry(name, stat)
			if err != nil {
				return nil, err
			}
			entries = append(entries, entry)
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
	}
	var after unix.Stat_t
	if err := unix.Fstat(fd, &after); err != nil {
		return nil, err
	}
	if before.Ctim != after.Ctim || before.Mtim != after.Mtim {
		return nil, errors.New("manifest create: slot census changed")
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name < entries[j].Name })
	return entries, s.VerifyBinding(ctx)
}

func (s *posixManifestCreateSlot) CreateStage(ctx context.Context, name string) (*os.File, string, error) {
	if err := s.VerifyBinding(ctx); err != nil {
		return nil, "", err
	}
	if validateStateFileName(name) != nil || strings.ContainsRune(name, 0) || s.stages[name] != nil {
		return nil, "", errors.New("manifest create: unused stage leaf required")
	}
	fd, err := unix.Openat(s.fd, name, unix.O_RDWR|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o644)
	if err != nil {
		return nil, "", err
	}
	writer := os.NewFile(uintptr(fd), name)
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		return nil, "", errors.Join(err, writer.Close())
	}
	entry, err := posixManifestCreateEntry(name, stat)
	if err != nil {
		return nil, "", errors.Join(err, writer.Close())
	}
	// Keep the inode pinned after the caller closes the stage writer. This
	// prevents recycled inode numbers from satisfying the cleanup identity.
	pin, err := unix.FcntlInt(uintptr(fd), unix.F_DUPFD_CLOEXEC, 0)
	if err != nil {
		cleanupErr := s.unlinkStage(name, writer, entry.Identity)
		return nil, "", errors.Join(err, cleanupErr, writer.Close())
	}
	s.stages[name] = os.NewFile(uintptr(pin), name)
	current, statErr := s.lstat(name)
	selected, entryErr := posixManifestCreateEntry(name, current)
	if err := errors.Join(statErr, entryErr, s.VerifyBinding(ctx)); err != nil || selected != entry || entry.Size != 0 {
		return nil, "", errors.Join(errors.New("manifest create: newly opened stage changed"), err, writer.Close(), s.RemoveOwnedStage(ctx, name, entry.Identity))
	}
	return writer, entry.Identity, nil
}

func (s *posixManifestCreateSlot) PublishStageNoReplace(ctx context.Context, stage manifestCreateSlotEntry, final string) (bool, error) {
	if err := s.VerifyBinding(ctx); err != nil {
		return false, err
	}
	file := s.stages[stage.Name]
	if file == nil || validateStateFileName(final) != nil || strings.ContainsRune(final, 0) || stage.Name == final {
		return false, errors.New("manifest create: owned stage and distinct final leaf required")
	}
	hash := sha256.New()
	expected := stage
	expected.SHA256 = ""
	entry, err := s.readExactEntry(ctx, expected, file, hash)
	if err != nil {
		return false, err
	}
	entry.SHA256 = hex.EncodeToString(hash.Sum(nil))
	if entry != stage {
		return false, errors.New("manifest create: stage preimage changed")
	}
	// Linkat makes the destination visible atomically and fails with EEXIST
	// for any winner, including a symlink. The original link still needs
	// explicit settlement through RemoveOwnedStage.
	return false, unix.Linkat(s.fd, stage.Name, s.fd, final, 0)
}

func (s *posixManifestCreateSlot) RemoveOwnedStage(_ context.Context, name, identity string) error {
	file := s.stages[name]
	if file == nil || s.fd < 0 {
		return errors.New("manifest create: owned stage unavailable")
	}
	if err := s.unlinkStage(name, file, identity); err != nil {
		return err
	}
	delete(s.stages, name)
	return file.Close()
}

func (s *posixManifestCreateSlot) unlinkStage(name string, file *os.File, identity string) error {
	directory, err := posixManifestCreateDirectoryIdentity(s.fd, s.path)
	if err != nil || directory != s.identity {
		return errors.Join(errors.New("manifest create: retained slot no longer qualifies for cleanup"), err)
	}
	var opened unix.Stat_t
	if err := unix.Fstat(int(file.Fd()), &opened); err != nil {
		return err
	}
	if identity == "" || posixManifestCreateIdentity(opened) != identity {
		return errors.New("manifest create: stage owner identity differs")
	}
	entry, err := s.lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	// Publication via Linkat temporarily leaves two links. The name and
	// retained inode must still agree, even when the directory was renamed.
	if entry.Mode&unix.S_IFMT != unix.S_IFREG || posixManifestCreateIdentity(entry) != identity {
		return errors.New("manifest create: stage leaf replaced")
	}
	if err := unix.Unlinkat(s.fd, name, 0); err != nil {
		return err
	}
	return unix.Fsync(s.fd)
}

func (s *posixManifestCreateSlot) ReadManifest(ctx context.Context, name string) (_ []byte, entry manifestCreateSlotEntry, resultErr error) {
	if err := s.VerifyBinding(ctx); err != nil {
		return nil, entry, err
	}
	before, err := s.lstat(name)
	if err != nil {
		return nil, entry, err
	}
	original, err := posixManifestCreateEntry(name, before)
	if err != nil {
		return nil, entry, err
	}
	fd, err := unix.Openat(s.fd, name, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, entry, err
	}
	file := os.NewFile(uintptr(fd), name)
	defer func() { resultErr = errors.Join(resultErr, file.Close()) }()
	var raw bytes.Buffer
	entry, err = s.readExactEntry(ctx, original, file, &raw)
	if err != nil {
		return nil, entry, err
	}
	entry.SHA256 = ManifestHashContent(raw.Bytes())
	return raw.Bytes(), entry, nil
}

func (s *posixManifestCreateSlot) readExactEntry(ctx context.Context, expected manifestCreateSlotEntry, file *os.File, dst io.Writer) (manifestCreateSlotEntry, error) {
	var before unix.Stat_t
	if err := unix.Fstat(int(file.Fd()), &before); err != nil {
		return manifestCreateSlotEntry{}, err
	}
	entry, err := posixManifestCreateEntry(expected.Name, before)
	if err != nil || entry != expected {
		return entry, errors.Join(errors.New("manifest create: opened leaf differs from selection"), err)
	}
	reader := io.NewSectionReader(file, 0, entry.Size)
	for remaining := entry.Size; remaining > 0; {
		if err := ctx.Err(); err != nil {
			return entry, err
		}
		// Regular-file reads are streamed with context checks between chunks.
		written, err := io.CopyN(dst, reader, min(remaining, 32*1024))
		if err != nil {
			return entry, err
		}
		remaining -= written
	}
	if err := s.VerifyBinding(ctx); err != nil {
		return entry, err
	}
	after, err := s.lstat(entry.Name)
	if err != nil {
		return entry, err
	}
	current, err := posixManifestCreateEntry(entry.Name, after)
	if err != nil {
		return entry, err
	}
	if current != entry || before.Ctim != after.Ctim || before.Mtim != after.Mtim {
		return entry, errors.New("manifest create: opened leaf changed")
	}
	return entry, ctx.Err()
}

func (s *posixManifestCreateSlot) Close() error {
	var err error
	for name, file := range s.stages {
		delete(s.stages, name)
		err = errors.Join(err, file.Close())
	}
	if s.fd >= 0 {
		fd := s.fd
		s.fd = -1
		err = errors.Join(err, unix.Close(fd))
	}
	return err
}
