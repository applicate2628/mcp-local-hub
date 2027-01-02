package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"debug/pe"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

type connectedTrailNode struct {
	version, platform, digest string
	device, fileID            string
}

func readConnectedTrailNode(ctx context.Context, target string) (node connectedTrailNode, retErr error) {
	retErr = withConnectedTrailPath(ctx, target, false, func(h windows.Handle) error {
		identity, err := serenaTreeHandleIdentity(h, nil)
		if err != nil || identity.Directory || identity.Links != 1 {
			return errors.Join(err, errors.New("Node executable must be an ordinary single-link file"))
		}
		if kind, err := windows.GetFileType(h); err != nil || kind != windows.FILE_TYPE_DISK {
			return errors.Join(err, errors.New("Node executable must be a disk file"))
		}
		f, err := duplicateConnectedTrailReadFile(h, target)
		if err != nil {
			return err
		}
		node.platform, err = connectedTrailNodePlatform(f, identity.Bytes)
		if err = errors.Join(err, f.Close()); err != nil {
			return err
		}
		node.version, err = connectedTrailNodeVersion(target)
		if err != nil {
			return err
		}
		node.digest, err = serenaTreeContentHash(ctx, h, identity)
		node.device, node.fileID = identity.Device, identity.FileID
		return err
	})
	return node, retErr
}

// Only the bounded DOS and PE signature and machine fields are needed from
// this untrusted candidate. The publisher checksum qualifies the whole image.
func connectedTrailNodePlatform(r io.ReaderAt, size int64) (string, error) {
	var dos [64]byte
	if _, err := r.ReadAt(dos[:], 0); err != nil || string(dos[:2]) != "MZ" {
		return "", errors.Join(err, errors.New("Node executable has no DOS image header"))
	}
	offset := int64(binary.LittleEndian.Uint32(dos[60:]))
	var header [6]byte
	if offset < int64(len(dos)) || offset > size-int64(len(header)) {
		return "", errors.New("Node executable has an invalid PE header offset")
	}
	if _, err := r.ReadAt(header[:], offset); err != nil || !bytes.Equal(header[:4], []byte{'P', 'E', 0, 0}) {
		return "", errors.Join(err, errors.New("Node executable has no PE signature"))
	}
	switch binary.LittleEndian.Uint16(header[4:]) {
	case pe.IMAGE_FILE_MACHINE_AMD64:
		return "win-x64", nil
	case pe.IMAGE_FILE_MACHINE_ARM64:
		return "win-arm64", nil
	case pe.IMAGE_FILE_MACHINE_I386:
		return "win-x86", nil
	default:
		return "", errors.New("Node executable uses an unsupported Windows architecture")
	}
}

func connectedTrailNodeVersion(path string) (string, error) {
	var ignored windows.Handle
	size, err := windows.GetFileVersionInfoSize(path, &ignored)
	if err != nil || size == 0 || size > marketplaceCacheMaxBodyBytes {
		return "", errors.Join(err, errors.New("Node executable version resource is unavailable or oversized"))
	}
	data := make([]byte, size)
	if err := windows.GetFileVersionInfo(path, 0, size, unsafe.Pointer(&data[0])); err != nil {
		return "", err
	}
	var info *windows.VS_FIXEDFILEINFO
	var length uint32
	if err := windows.VerQueryValue(unsafe.Pointer(&data[0]), `\`, unsafe.Pointer(&info), &length); err != nil ||
		info == nil || uintptr(length) < unsafe.Sizeof(*info) || info.Signature != 0xfeef04bd {
		return "", errors.Join(err, errors.New("Node executable has no valid fixed version resource"))
	}
	if info.FileVersionMS != info.ProductVersionMS || info.FileVersionLS != info.ProductVersionLS || info.FileVersionLS&0xffff != 0 {
		return "", errors.New("Node executable does not identify an exact stable distribution version")
	}
	return fmt.Sprintf("%d.%d.%d", info.FileVersionMS>>16, info.FileVersionMS&0xffff, info.FileVersionLS>>16), nil
}

func connectedTrailPhysicalPath(target string) bool {
	volume := filepath.VolumeName(target)
	if !isDriveVolume(volume) || !filepath.IsAbs(target) || filepath.Clean(target) != target || len(target) <= len(volume)+1 {
		return false
	}
	for component := range strings.SplitSeq(target[len(volume)+1:], `\`) {
		if !projectProviderArchiveComponent(component) {
			return false
		}
	}
	return true
}

// Retain the ordinary absolute path while reading, and open each child
// relative to its parent without following reparse points. Files deny write
// and delete sharing until their bytes have been verified.
func withConnectedTrailPath(ctx context.Context, target string, directory bool, read func(windows.Handle) error) (retErr error) {
	var held connectedTrailHandles
	defer func() { retErr = errors.Join(retErr, held.close()) }()
	leaf, err := held.openPath(ctx, target, directory, windows.FILE_SHARE_READ)
	if err != nil {
		return err
	}
	return read(leaf)
}

type connectedTrailHandles []windows.Handle

func (held *connectedTrailHandles) close() (err error) {
	for _, handle := range slices.Backward(*held) {
		err = errors.Join(err, windows.CloseHandle(handle))
	}
	*held = nil
	return err
}

func (held *connectedTrailHandles) openPath(ctx context.Context, target string, directory bool, share uint32) (windows.Handle, error) {
	if err := ctx.Err(); err != nil {
		return windows.InvalidHandle, err
	}
	if !connectedTrailPhysicalPath(target) {
		return windows.InvalidHandle, errors.New("connected Trail requires an ordinary absolute Windows path")
	}
	volume, components, err := decomposeResolvedParentWindows(target)
	if err != nil {
		return windows.InvalidHandle, err
	}
	driveRoot := volume + `\`
	driveName, err := windows.UTF16PtrFromString(driveRoot)
	if err != nil {
		return windows.InvalidHandle, err
	}
	if drive := windows.GetDriveType(driveName); drive != windows.DRIVE_FIXED && drive != windows.DRIVE_REMOVABLE {
		return windows.InvalidHandle, errors.New("connected Trail path must be on a local disk")
	}
	const traverse = windows.FILE_TRAVERSE | windows.FILE_READ_ATTRIBUTES
	const ancestorShare = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE
	h, err := ntOpenStateReadRootMode(driveRoot, traverse, ancestorShare)
	if err != nil {
		return windows.InvalidHandle, err
	}
	*held = append(*held, h)
	dir := true
	for _, component := range components {
		if err := ctx.Err(); err != nil {
			return windows.InvalidHandle, err
		}
		if err := refuseReparsePointHandle(h); err != nil {
			return windows.InvalidHandle, err
		}
		h, err = ntOpenStateReadRelativeMode(h, component, traverse, &dir, windows.FILE_OPEN, ancestorShare, nil)
		if err != nil {
			return windows.InvalidHandle, err
		}
		*held = append(*held, h)
	}
	if err := refuseReparsePointHandle(h); err != nil {
		return windows.InvalidHandle, err
	}
	leaf, err := ntOpenStateReadRelativeMode(h, filepath.Base(target), connectedTrailEntryAccess, &directory, windows.FILE_OPEN, share, nil)
	if err != nil {
		return windows.InvalidHandle, err
	}
	*held = append(*held, leaf)
	if directory {
		if err := refuseReparsePointHandle(leaf); err != nil {
			return windows.InvalidHandle, err
		}
	} else {
		var info windows.ByHandleFileInformation
		if err := windows.GetFileInformationByHandle(leaf, &info); err != nil {
			return windows.InvalidHandle, err
		}
		if info.FileAttributes&(windows.FILE_ATTRIBUTE_REPARSE_POINT|windows.FILE_ATTRIBUTE_DIRECTORY) != 0 {
			return windows.InvalidHandle, errors.New("connected Trail file leaf is a reparse point or directory")
		}
	}
	return leaf, nil
}

// FILE_LIST_DIRECTORY and FILE_READ_DATA are the same access bit.
const connectedTrailEntryAccess = windows.FILE_READ_DATA | windows.FILE_READ_ATTRIBUTES

func openConnectedTrailEntry(parent windows.Handle, name string, directory *bool) (windows.Handle, error) {
	if !projectProviderArchiveComponent(name) {
		return windows.InvalidHandle, errors.New("connected Trail path has an unsupported component")
	}
	return ntOpenStateReadRelativeMode(parent, name, connectedTrailEntryAccess, directory, windows.FILE_OPEN, windows.FILE_SHARE_READ, nil)
}

func duplicateConnectedTrailReadFile(h windows.Handle, name string) (*os.File, error) {
	var duplicate windows.Handle
	process := windows.CurrentProcess()
	if err := windows.DuplicateHandle(process, h, process, &duplicate, 0, false, windows.DUPLICATE_SAME_ACCESS); err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(duplicate), name)
	if f == nil {
		return nil, errors.Join(errors.New("cannot wrap connected Trail file handle"), windows.CloseHandle(duplicate))
	}
	return f, nil
}

type connectedTrailPackageRead struct {
	ctx       context.Context
	root      string
	published map[string]connectedTrailPackageEntry
	matched   int
	inventory hash.Hash
	inspect   func(string, connectedTrailPackageEntry)
}

func readConnectedTrailPackage(ctx context.Context, root string, published map[string]connectedTrailPackageEntry) (string, error) {
	return scanConnectedTrailPackage(ctx, root, published, nil)
}

func scanConnectedTrailPackage(ctx context.Context, root string, published map[string]connectedTrailPackageEntry,
	inspect func(string, connectedTrailPackageEntry)) (string, error) {
	read := connectedTrailPackageRead{ctx: ctx, root: root, published: published, inventory: sha256.New(), inspect: inspect}
	err := withConnectedTrailPath(ctx, root, true, func(h windows.Handle) error {
		return walkConnectedTrailTree(ctx, root, "", h, nil, read.visit)
	})
	if err != nil {
		return "", err
	}
	if read.matched != len(published) {
		return "", errors.New("installed Trail package is missing publisher entries")
	}
	return hex.EncodeToString(read.inventory.Sum(nil)), ctx.Err()
}

func (r *connectedTrailPackageRead) visit(h windows.Handle, relative string, identity SerenaTreeObject) error {
	if err := checkConnectedTrailHeldEntry(r.ctx, r.root, relative, identity); err != nil {
		return err
	}
	installed := connectedTrailPackageEntry{directory: identity.Directory}
	first, _, _ := strings.Cut(relative, "/")
	expected, found := r.published[relative]
	qualifiedByTopRelease := relative != "" && (first != "node_modules" || found)
	if relative == "node_modules" && !identity.Directory {
		return errors.New("installed Trail dependencies must occupy an ordinary directory")
	}
	if !identity.Directory {
		installed.size = identity.Bytes
		if qualifiedByTopRelease {
			if !found || expected.directory || expected.size != installed.size {
				return fmt.Errorf("installed Trail file differs from the official inventory: %q", relative)
			}
		}
		var err error
		installed.digest, err = serenaTreeContentHash(r.ctx, h, identity)
		if err != nil {
			return err
		}
	}
	if qualifiedByTopRelease {
		if !found || expected != installed {
			return fmt.Errorf("installed Trail path differs from the official inventory: %q", relative)
		}
		r.matched++
	}
	if r.inspect != nil {
		r.inspect(relative, installed)
	}
	fmt.Fprintf(r.inventory, "%q %t %d %s %s %s %d %d\n", relative, installed.directory, installed.size,
		installed.digest, identity.Device, identity.FileID, identity.Links, identity.Modified)
	return nil
}

func walkConnectedTrailTree(ctx context.Context, root, relative string, h windows.Handle, held *connectedTrailHandles, visit func(windows.Handle, string, SerenaTreeObject) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	identity, err := serenaTreeHandleIdentity(h, nil)
	if err != nil {
		return err
	}
	if kind, err := windows.GetFileType(h); err != nil || kind != windows.FILE_TYPE_DISK || !identity.Directory && identity.Links != 1 {
		return errors.Join(err, errors.New("installed Trail inventory contains a non-disk object or linked file"))
	}
	if err := visit(h, relative, identity); err != nil || !identity.Directory {
		return err
	}
	physical := filepath.Join(root, filepath.FromSlash(relative))
	names, err := connectedTrailDirectoryNames(ctx, h, physical)
	if err != nil {
		return err
	}
	for _, name := range names {
		child, err := openConnectedTrailEntry(h, name, nil)
		if err != nil {
			return err
		}
		childPath := name
		if relative != "" {
			childPath = relative + "/" + name
		}
		if held != nil {
			*held = append(*held, child)
		}
		visitErr := walkConnectedTrailTree(ctx, root, childPath, child, held, visit)
		if held == nil {
			visitErr = errors.Join(visitErr, windows.CloseHandle(child))
		}
		if err := visitErr; err != nil {
			return err
		}
	}
	after, err := serenaTreeHandleIdentity(h, nil)
	if err != nil || !sameSerenaTreeObject(identity, after) {
		return errors.Join(err, errors.New("installed Trail directory changed during verification"))
	}
	return nil
}

func connectedTrailDirectoryNames(ctx context.Context, h windows.Handle, physical string) (names []string, retErr error) {
	f, err := duplicateConnectedTrailReadFile(h, physical)
	if err != nil {
		return nil, err
	}
	defer func() { retErr = errors.Join(retErr, f.Close()) }()
	seen := make(map[string]bool)
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		batch, err := f.Readdirnames(64)
		for _, name := range batch {
			folded := strings.ToUpper(name)
			if !projectProviderArchiveComponent(name) || seen[folded] {
				return nil, errors.New("installed Trail directory has an invalid or ambiguous entry")
			}
			seen[folded] = true
			names = append(names, name)
		}
		if errors.Is(err, io.EOF) {
			slices.Sort(names)
			return names, nil
		}
		if err != nil {
			return nil, err
		}
	}
}
