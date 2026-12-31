//go:build windows

package api

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"

	"mcp-local-hub/internal/winvolume"
)

func stateReadOpenCauseIsNotExist(cause error) bool {
	status, direct := cause.(windows.NTStatus)
	return direct && windowsAnchoredReadErrIsNotExist(status)
}

// ReadStateFileBeneathRootNoFollow reads one bounded regular state file through
// a retained no-follow handle chain. The bytes returned are the bytes hashed
// from the final handle; no pathname is reopened after loading.
func ReadStateFileBeneathRootNoFollow(ctx context.Context, root string, relativeComponents []string, expectedSHA256 string) ([]byte, error) {
	return readStateFileBeneathRootNoFollow(ctx, root, relativeComponents, expectedSHA256, nil)
}

// ReadClientConfigBackupBeneathRootNoFollow reads one bounded client-config
// backup through the same retained no-follow handle chain as state files.
// expectedSHA256 is empty only while capturing a fresh forward backup; callers
// restoring a persisted pin must pass its persisted SHA-256.
func ReadClientConfigBackupBeneathRootNoFollow(ctx context.Context, root string, relativeComponents []string, expectedSHA256 string) ([]byte, error) {
	return readStateFileBeneathRootNoFollowWithPolicy(ctx, root, relativeComponents, stateReadBeneathRootPolicy{
		maxBytes: MaxClientConfigBackupBytes, expectedSHA256: expectedSHA256, allowEmptyExpectedSHA256: true,
	}, nil)
}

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

func readStateFileBeneathRootNoFollowWithPolicy(
	ctx context.Context,
	root string,
	relativeComponents []string,
	policy stateReadBeneathRootPolicy,
	step stateReadBeneathRootStepFunc,
) ([]byte, error) {
	return readStateFileBeneathRootWindowsWithClose(ctx, root, relativeComponents, policy, step, closeStateReadWindowsNative)
}

func closeStateReadWindowsNative(owner *serenaTreeHandle) error {
	_, err := owner.closeOnce()
	return err
}

func readStateFileBeneathRootWindowsWithClose(
	ctx context.Context,
	root string,
	relativeComponents []string,
	policy stateReadBeneathRootPolicy,
	step stateReadBeneathRootStepFunc,
	closeHandle func(*serenaTreeHandle) error,
) (result []byte, retErr error) {
	if err := validateStateReadBeneathRootInputWithPolicy(root, relativeComponents, policy); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, newStateFileReadError(StateFileReadErrorCanceled, "before-root-open", "", err)
	}
	rootHandle, err := ntOpenStateReadRoot(root)
	if err != nil {
		return nil, newStateFileReadError(StateFileReadErrorUnsafeObjectOrIO, "open-root", "", err)
	}
	current := &serenaTreeHandle{handle: rootHandle}
	defer func() {
		result, retErr = completeStateReadWindowsClose(result, retErr, "close-parent", "", closeHandle(current))
	}()
	if err := refuseReparsePointHandle(rootHandle); err != nil {
		return nil, newStateFileReadError(StateFileReadErrorUnsafeObjectOrIO, "open-root", "", err)
	}

	for i, component := range relativeComponents[:len(relativeComponents)-1] {
		if err := ctx.Err(); err != nil {
			return nil, newStateFileReadError(StateFileReadErrorCanceled, "before-component-open", component, err)
		}
		if err := invokeStateReadBeneathRootStep(step, stateReadBeneathRootStep{
			Event: stateReadBeneathRootBeforeComponentOpen, ComponentIndex: i, Component: component,
		}); err != nil {
			return nil, err
		}
		nextHandle, openErr := ntOpenStateReadRelative(current.handle, component, windows.FILE_TRAVERSE|windows.FILE_READ_ATTRIBUTES, true)
		if openErr != nil {
			return nil, newStateFileReadError(StateFileReadErrorUnsafeObjectOrIO, "open-component", component, openErr)
		}
		next := &serenaTreeHandle{handle: nextHandle}
		if infoErr := refuseReparsePointHandle(nextHandle); infoErr != nil {
			primary := newStateFileReadError(StateFileReadErrorUnsafeObjectOrIO, "open-component", component, infoErr)
			return completeStateReadWindowsClose(nil, primary, "close-component", component, closeHandle(next))
		}
		// Transfer once: a failed close is not release, and it never authorizes another attempt.
		previous := current
		current = next
		if closeErr := closeHandle(previous); closeErr != nil {
			return completeStateReadWindowsClose(nil, nil, "close-parent", component, closeErr)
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
	finalHandle, err := ntOpenStateReadRelative(current.handle, finalComponent, windows.FILE_READ_DATA|windows.FILE_READ_ATTRIBUTES, false)
	if err != nil {
		return nil, newStateFileReadError(StateFileReadErrorUnsafeObjectOrIO, "open-final", finalComponent, err)
	}
	final := &serenaTreeHandle{handle: finalHandle}
	defer func() {
		result, retErr = completeStateReadWindowsClose(result, retErr, "close-final", finalComponent, closeHandle(final))
	}()
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(finalHandle, &info); err != nil {
		return nil, newStateFileReadError(StateFileReadErrorUnsafeObjectOrIO, "stat-final", finalComponent, err)
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 || info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0 {
		return nil, newStateFileReadError(StateFileReadErrorUnsafeObjectOrIO, "stat-final", finalComponent, nil)
	}
	size := int64(info.FileSizeHigh)<<32 | int64(info.FileSizeLow)
	if size > int64(policy.maxBytes) {
		return nil, newStateFileReadError(StateFileReadErrorTooLarge, "stat-final", finalComponent, nil)
	}
	buf := make([]byte, 0, minStateReadCapacity(size, policy.maxBytes))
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
		var n uint32
		readErr := windows.ReadFile(finalHandle, chunk[:requested], &n, nil)
		remaining := policy.maxBytes - len(buf)
		if int(n) > remaining {
			zeroStateSecretBytes(buf)
			return nil, newStateFileReadError(StateFileReadErrorTooLarge, "read-final", finalComponent, nil)
		}
		if n > 0 {
			buf = append(buf, chunk[:n]...)
		}
		if readErr != nil {
			if readErr == windows.ERROR_HANDLE_EOF {
				break
			}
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

// Keep native diagnostics, but do not export an Unwrap path that could classify
// uncertain cleanup as ordinary absence. Only a clean open can prove absence.
type stateReadWindowsCloseCause struct {
	err error
}

func (c stateReadWindowsCloseCause) Error() string { return c.err.Error() }

func (c stateReadWindowsCloseCause) Is(target error) bool {
	return target != os.ErrNotExist && errors.Is(c.err, target)
}

func (c stateReadWindowsCloseCause) As(target any) bool {
	return errors.As(c.err, target)
}

func completeStateReadWindowsClose(result []byte, primary error, operation, component string, closeErr error) ([]byte, error) {
	if closeErr == nil {
		return result, primary
	}
	zeroStateSecretBytes(result)

	failure := newStateFileReadError(StateFileReadErrorUnsafeObjectOrIO, operation, component, closeErr)
	if readErr, ok := primary.(*StateFileReadError); ok && readErr != nil {
		combined := *readErr
		combined.Cause = stateReadWindowsCloseCause{err: errors.Join(readErr, failure)}
		return nil, &combined
	}
	failure.Cause = stateReadWindowsCloseCause{err: errors.Join(primary, closeErr)}
	return nil, failure
}

func ntOpenStateReadRelative(parent windows.Handle, name string, desiredAccess uint32, directory bool) (windows.Handle, error) {
	return ntOpenStateReadRelativeMode(parent, name, desiredAccess, &directory, windows.FILE_OPEN, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil)
}

// The owned-tree mode keeps the same anchored NT open and adds explicit
// create/share/type policy; legacy readers retain their original policy.
func ntOpenStateReadRelativeMode(parent windows.Handle, name string, desiredAccess uint32, directory *bool, disposition, share uint32, sd *windows.SECURITY_DESCRIPTOR) (windows.Handle, error) {
	objectName, err := windows.NewNTUnicodeString(name)
	if err != nil {
		return windows.InvalidHandle, err
	}
	oa := &windows.OBJECT_ATTRIBUTES{
		ObjectName: objectName, RootDirectory: parent,
		Attributes: windows.OBJ_CASE_INSENSITIVE | windows.OBJ_DONT_REPARSE,
	}
	if sd != nil {
		oa.SecurityDescriptor = sd
	}
	oa.Length = uint32(unsafe.Sizeof(*oa))
	options := uint32(windows.FILE_SYNCHRONOUS_IO_NONALERT | windows.FILE_OPEN_REPARSE_POINT)
	if directory != nil {
		if *directory {
			options |= windows.FILE_DIRECTORY_FILE
		} else {
			options |= windows.FILE_NON_DIRECTORY_FILE
		}
	}
	var iosb windows.IO_STATUS_BLOCK
	var allocSize int64
	var handle windows.Handle
	if err := windows.NtCreateFile(
		&handle, desiredAccess|windows.SYNCHRONIZE, oa, &iosb, &allocSize,
		windows.FILE_ATTRIBUTE_NORMAL,
		share,
		disposition, options, 0, 0,
	); err != nil {
		return windows.InvalidHandle, err
	}
	return handle, nil
}

func ntOpenStateReadRoot(root string) (windows.Handle, error) {
	return ntOpenStateReadRootMode(root, windows.FILE_TRAVERSE|windows.FILE_READ_ATTRIBUTES, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE)
}

func ntOpenStateReadRootMode(root string, access, share uint32) (windows.Handle, error) {
	cleanRoot := filepath.Clean(root)
	volume := filepath.VolumeName(cleanRoot)
	if filepath.IsAbs(cleanRoot) && len(volume) == 2 && winvolume.NeedsLocalDriveRoot() {
		return ntOpenStateReadLocalRootMode(volume, cleanRoot[len(volume)+1:], access, share)
	}

	nativeRoot := `\??\` + cleanRoot
	if strings.HasPrefix(cleanRoot, `\\`) {
		nativeRoot = `\??\UNC\` + strings.TrimPrefix(cleanRoot, `\\`)
	}
	directory := true
	return ntOpenStateReadRelativeMode(0, nativeRoot, access, &directory, windows.FILE_OPEN, share, nil)
}

// Windows 10 can reject the DOS drive alias itself under OBJ_DONT_REPARSE.
// Open and attest the direct volume root, then keep that protection for every
// directory in the requested root by opening one name from a retained handle.
func ntOpenStateReadLocalRootMode(volume, relative string, access, share uint32) (_ windows.Handle, retErr error) {
	const traverseAccess = windows.FILE_TRAVERSE | windows.FILE_READ_ATTRIBUTES
	const traverseShare = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE

	var components []string
	if relative != "" {
		components = strings.Split(relative, `\`)
		for _, component := range components {
			if !serenaTreeName(component) {
				return windows.InvalidHandle, errors.New("state root contains an invalid directory component")
			}
		}
	}
	drive, err := winvolume.ResolveLocalDriveRoot(volume)
	if err != nil {
		return windows.InvalidHandle, err
	}
	rootAccess, rootShare := access, share
	if len(components) != 0 {
		rootAccess, rootShare = traverseAccess, traverseShare
	}
	directory := true
	current, err := ntOpenStateReadRelativeMode(0, drive.NativePath(), rootAccess, &directory, windows.FILE_OPEN, rootShare, nil)
	if err != nil {
		return windows.InvalidHandle, err
	}
	defer func() {
		if retErr != nil {
			if err := windows.CloseHandle(current); err != nil {
				retErr = errors.Join(retErr, err)
			}
		}
	}()
	if err := drive.VerifyHeld(current); err != nil {
		return windows.InvalidHandle, err
	}

	for i, component := range components {
		nextAccess, nextShare := uint32(traverseAccess), uint32(traverseShare)
		if i == len(components)-1 {
			nextAccess, nextShare = access, share
		}
		next, err := ntOpenStateReadRelativeMode(current, component, nextAccess, &directory, windows.FILE_OPEN, nextShare, nil)
		if err != nil {
			return windows.InvalidHandle, err
		}
		infoErr := refuseReparsePointHandle(next)
		previous := current
		current = next
		if closeErr := windows.CloseHandle(previous); closeErr != nil {
			return windows.InvalidHandle, errors.Join(infoErr, closeErr)
		}
		if infoErr != nil {
			return windows.InvalidHandle, infoErr
		}
	}
	return current, nil
}
