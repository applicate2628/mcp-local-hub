//go:build windows

package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"unicode/utf16"

	"golang.org/x/sys/windows"
)

type preparedSerenaFileCloseError struct {
	handle windows.Handle
	cause  error
}

func (e *preparedSerenaFileCloseError) Error() string { return "SERENA_PREPARED_FILE_CLOSE_UNSETTLED" }
func (e *preparedSerenaFileCloseError) Unwrap() error { return e.cause }
func preparedSerenaQualifiedFileMissing(err error) bool {
	var closeErr *preparedSerenaFileCloseError
	return err != nil && !errors.As(err, &closeErr) && windowsAnchoredReadErrIsNotExist(err)
}
func preparedSerenaCloseFileHandle(handle windows.Handle) error {
	if err := windows.CloseHandle(handle); err != nil {
		return &preparedSerenaFileCloseError{handle: handle, cause: err}
	}
	return nil
}

// Qualification reads the bytes and identity from one no-follow leaf handle.
// Each ancestor is opened relative to its retained predecessor. This does not
// apply the application-state DACL policy to an installed third-party image.
func qualifyPreparedSerenaFile(ctx context.Context, path string, capBytes int64) (result PreparedSerenaFile, raw []byte, err error) {
	return qualifyPreparedSerenaPath(ctx, path, capBytes, false)
}
func qualifyPreparedSerenaDirectory(ctx context.Context, path string) (PreparedSerenaFile, error) {
	identity, _, err := qualifyPreparedSerenaPath(ctx, path, 1, true)
	return identity, err
}
func qualifyPreparedSerenaPath(ctx context.Context, path string, capBytes int64, directory bool) (result PreparedSerenaFile, raw []byte, err error) {
	if capBytes <= 0 {
		return result, nil, errors.New("SERENA_PREPARED_FILE_INPUT_INVALID")
	}
	err = withPreparedSerenaPath(ctx, path, directory, func(leaf windows.Handle) error {
		var readErr error
		result, raw, readErr = qualifyPreparedSerenaHandle(ctx, path, capBytes, directory, leaf)
		return readErr
	})
	return result, raw, err
}

// The leaf and its final parent remain open for the entire callback.
func withPreparedSerenaPath(ctx context.Context, path string, directory bool, use func(windows.Handle) error) error {
	if ctx == nil || !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return errors.New("SERENA_PREPARED_FILE_INPUT_INVALID")
	}
	volume := filepath.VolumeName(path)
	parts := strings.Split(strings.TrimPrefix(strings.TrimPrefix(path, volume), string(filepath.Separator)), string(filepath.Separator))
	if len(parts) == 0 {
		return errors.New("SERENA_PREPARED_FILE_LEAF_MISSING")
	}
	parent, err := ntOpenStateReadRootMode(volume+string(filepath.Separator), windows.FILE_LIST_DIRECTORY|windows.FILE_READ_ATTRIBUTES, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE)
	if err != nil {
		return err
	}
	return withPreparedSerenaPathFromParent(ctx, parts, directory, parent, true, use)
}

// A relative caller may retain its own root instead of transferring ownership.
func withPreparedSerenaPathFromParent(ctx context.Context, parts []string, directory bool, parent windows.Handle, parentOwned bool, use func(windows.Handle) error) (err error) {
	defer func() {
		if parentOwned {
			err = errors.Join(err, preparedSerenaCloseFileHandle(parent))
		}
	}()
	for _, name := range parts[:len(parts)-1] {
		if !serenaTreeName(name) {
			return errors.New("SERENA_PREPARED_FILE_COMPONENT_INVALID")
		}
		if err = ctx.Err(); err != nil {
			return err
		}
		dir := true
		next, openErr := ntOpenStateReadRelativeMode(parent, name, windows.FILE_LIST_DIRECTORY|windows.FILE_READ_ATTRIBUTES, &dir, windows.FILE_OPEN, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil)
		if openErr != nil {
			return openErr
		}
		var closeErr error
		if parentOwned {
			closeErr = preparedSerenaCloseFileHandle(parent)
		}
		parent = next
		parentOwned = true
		if closeErr != nil {
			return closeErr
		}
	}
	name := parts[len(parts)-1]
	if !serenaTreeName(name) {
		return errors.New("SERENA_PREPARED_FILE_COMPONENT_INVALID")
	}
	fileKind := directory
	access := uint32(windows.FILE_READ_DATA | windows.FILE_READ_ATTRIBUTES)
	leaf, err := ntOpenStateReadRelativeMode(parent, name, access, &fileKind, windows.FILE_OPEN, windows.FILE_SHARE_READ, nil)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, preparedSerenaCloseFileHandle(leaf)) }()
	return use(leaf)
}

// The caller owns the no-follow leaf and its close result throughout this read.
func qualifyPreparedSerenaHandle(ctx context.Context, path string, capBytes int64, directory bool, leaf windows.Handle) (result PreparedSerenaFile, raw []byte, err error) {
	before, err := serenaTreeHandleIdentity(leaf, nil)
	if err != nil {
		return result, nil, err
	}
	if before.Directory != directory || before.Bytes < 0 || (!directory && before.Bytes > capBytes) {
		return result, nil, errors.New("SERENA_PREPARED_FILE_SIZE_INVALID")
	}
	if directory {
		after, checkErr := serenaTreeHandleIdentity(leaf, nil)
		if checkErr != nil || !sameSerenaTreeObject(before, after) {
			return result, nil, errors.Join(checkErr, errors.New("SERENA_PREPARED_DIRECTORY_IDENTITY_DRIFT"))
		}
		binding := []byte(before.Device + ":" + before.FileID)
		result = PreparedSerenaFile{Path: path, SHA256: preparedSerenaHash(binding), Device: before.Device, FileID: before.FileID}
		return result, nil, ctx.Err()
	}
	raw = make([]byte, 0, int(before.Bytes))
	buffer := make([]byte, 32768)
	for {
		if err = ctx.Err(); err != nil {
			return result, nil, err
		}
		var n uint32
		readErr := windows.ReadFile(leaf, buffer, &n, nil)
		if readErr != nil && !errors.Is(readErr, windows.ERROR_HANDLE_EOF) {
			return result, nil, readErr
		}
		if int64(len(raw))+int64(n) > capBytes {
			return result, nil, errors.New("SERENA_PREPARED_FILE_SIZE_INVALID")
		}
		raw = append(raw, buffer[:n]...)
		if n == 0 || errors.Is(readErr, windows.ERROR_HANDLE_EOF) {
			break
		}
	}
	after, err := serenaTreeHandleIdentity(leaf, nil)
	if err != nil {
		return result, nil, err
	}
	if !sameSerenaTreeObject(before, after) || int64(len(raw)) != before.Bytes {
		return result, nil, errors.New("SERENA_PREPARED_FILE_IDENTITY_DRIFT")
	}
	h := sha256.Sum256(raw)
	result = PreparedSerenaFile{Path: path, SHA256: hex.EncodeToString(h[:]), Device: before.Device, FileID: before.FileID}
	return result, raw, nil
}

// A live DELETE-owning root cannot be reopened by the strict absolute reader:
// Windows applies sharing checks in both directions. Duplicate the original
// capability instead, retaining it until every descendant read has closed.
func (w *windowsSerenaOwnedTree) qualifyFile(ctx context.Context, path string, capBytes int64) (result PreparedSerenaFile, raw []byte, err error) {
	if ctx == nil || w.readExisting || w.request.Kind != "generation" || !filepath.IsAbs(path) || filepath.Clean(path) != path || capBytes <= 0 {
		return result, nil, errors.New("SERENA_PREPARED_GENERATION_FILE_INPUT_INVALID")
	}
	rootPath, err := w.workingDirectory(ctx)
	if err != nil {
		return result, nil, err
	}
	relative, err := filepath.Rel(rootPath, path)
	if err != nil || relative == "." || relative == ".." || filepath.IsAbs(relative) || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return result, nil, errors.Join(err, errors.New("SERENA_PREPARED_FILE_OUTSIDE_GENERATION"))
	}
	parts := strings.Split(relative, string(filepath.Separator))
	// This walk holds the original parent/root, one root duplicate, and a
	// leaf. A nested leaf also needs one retained descendant parent; earlier
	// descendant handles close as the walk advances.
	openHandles := 4
	if len(parts) > 1 {
		openHandles++
	}
	if len(parts) > w.request.Limits.Depth || openHandles > w.request.Limits.OpenHandles {
		return result, nil, errors.New("SERENA_TREE_DEPTH_HANDLE_LIMIT")
	}
	var pathBytes int64
	for _, part := range parts {
		encodedBytes := int64(len(utf16.Encode([]rune(part)))) * 2
		if encodedBytes > w.request.Limits.EncodedPathBytes-pathBytes {
			return result, nil, errors.New("SERENA_TREE_RECORD_LIMIT")
		}
		pathBytes += encodedBytes
	}
	var parent windows.Handle
	if err = windows.DuplicateHandle(windows.CurrentProcess(), w.root.handle, windows.CurrentProcess(), &parent, 0, false, windows.DUPLICATE_SAME_ACCESS); err != nil {
		return result, nil, err
	}
	defer func() {
		err = errors.Join(err, preparedSerenaCloseFileHandle(parent))
		var closeErr *preparedSerenaFileCloseError
		if errors.As(err, &closeErr) {
			// The same original owner retains an uncertain temporary close.
			// Neither a successful later read nor root close can erase it.
			w.fileReadCloseError = errors.Join(w.fileReadCloseError, err)
		}
	}()
	err = withPreparedSerenaPathFromParent(ctx, parts, false, parent, false, func(leaf windows.Handle) error {
		var readErr error
		result, raw, readErr = qualifyPreparedSerenaHandle(ctx, path, capBytes, false, leaf)
		return readErr
	})
	return result, raw, err
}

func revalidatePreparedSerenaFile(ctx context.Context, expected PreparedSerenaFile) error {
	actual, _, err := qualifyPreparedSerenaFile(ctx, expected.Path, 64<<20)
	if err != nil {
		return err
	}
	if actual != expected {
		return fmt.Errorf("SERENA_PREPARED_FILE_IDENTITY_DRIFT")
	}
	return nil
}
