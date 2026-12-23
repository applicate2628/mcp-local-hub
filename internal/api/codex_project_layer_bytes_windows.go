//go:build windows

package api

import (
	"context"
	"errors"
	"fmt"

	"golang.org/x/sys/windows"
)

func withCodexProjectLayerBytes(ctx context.Context, root, workingDir string, expected []string, visit codexProjectLayerVisit) error {
	return runCodexProjectLayerBytes(ctx, root, workingDir, expected, withCodexProjectLayerBytesPlatform, visit)
}

// The caller already admitted this project scope. The strict root and all
// descendants remain held for the visit; the path list only labels the
// predetermined reads. No product-state policy, retry or creation is involved.
func withCodexProjectLayerBytesPlatform(ctx context.Context, root string, parts, expected []string, visit codexProjectLayerNativeVisit) error {
	b := newStateFileReadBuilder(ctx, root, 0)
	outcome := &configParentDescentOutcome{}
	exists, walkErr := secureParentDirAnywhereModeObservedWithFinalParent(ctx, root, false, false, b, outcome,
		func(rootHandle windows.Handle, rootID ConfigParentDirectoryIdentityV1) error {
			if b.borrowedErr != nil {
				return b.borrowedErr
			}
			dirs := make([]windows.Handle, 1, len(expected))
			dirs[0] = rootHandle
			seen := map[ConfigParentDirectoryIdentityV1]struct{}{rootID: {}}
			workingID := rootID
			for _, name := range parts {
				slot := parentDescentSlot(b, "project-directory")
				h, err := openExistingRealDirAtObserved(dirs[len(dirs)-1], name, b, slot)
				if err != nil {
					return fmt.Errorf("open original Codex project directory: %w", err)
				}
				// The outer closure check consumes each original close result.
				defer closeParentDirectory(b, slot, h)
				id, err := queryConfigParentDirectoryIdentity(h)
				if err != nil {
					return err
				}
				if _, repeated := seen[id]; id.VolumeSerialNumber != rootID.VolumeSerialNumber || repeated {
					return errors.New("original Codex project directory identity differs")
				}
				seen[id] = struct{}{}
				dirs = append(dirs, h)
				workingID = id
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			return visit(windowsCodexProjectObjectDigest(rootID), windowsCodexProjectObjectDigest(workingID),
				func(i int) ([]byte, bool, string, error) {
					return readWindowsCodexProjectLayer(ctx, dirs[i], expected[i], rootID.VolumeSerialNumber)
				})
		})
	if err := errors.Join(walkErr, validateExistingWindowsReadClosures(b), ctx.Err()); err != nil {
		return err
	}
	if !exists || outcome.identity == nil {
		return errors.New("original strict Codex project root is unavailable")
	}
	return nil
}

func windowsCodexProjectObjectDigest(id ConfigParentDirectoryIdentityV1) string {
	const domain = "windows-file-object-v1"
	raw := fmt.Sprintf("%s|%d|%x", domain, id.VolumeSerialNumber, id.FileID)
	return domain + ":" + stateFileReadObservationDigest([]byte(raw))
}

// Both opens are single-component relative opens. Only a native missing name
// is optional here; a missing path, unqualified parent or failed close isn't.
func readWindowsCodexProjectLayer(ctx context.Context, dir windows.Handle, path string, volume uint64) (image []byte, present bool, fileID string, retErr error) {
	b := newStateFileReadBuilder(ctx, path, maxStateFileBytes)
	h, openErr := openExistingRealDirAtObserved(dir, ".codex", b, "parent")
	if openErr != nil {
		if err := errors.Join(validateExistingWindowsReadClosures(b), ctx.Err()); err != nil {
			return nil, false, "", errors.Join(openErr, err)
		}
		if windowsCodexProjectNameAbsent(openErr) {
			return nil, false, "", nil
		}
		return nil, false, "", openErr
	}
	defer func() {
		absent := retErr != nil && retErr == b.absenceResult && !b.resource("leaf").view.Acquired && windowsCodexProjectNameAbsent(b.absenceNative)
		var observed *StateFileReadObservation
		image, observed, retErr = b.finish(image, retErr)
		if absent && observed.ValidateAbsence(ctx, path, StateFileReadLeafNotFound) == nil {
			retErr = nil
		}
		if retErr == nil && present && (!observed.view.Complete || fileID == "") {
			zeroStateSecretBytes(image)
			image, present, fileID = nil, false, ""
			retErr = errors.New("original Codex project layer read is incomplete")
		}
		if retErr != nil {
			present, fileID = false, ""
		}
	}()
	id, err := queryConfigParentDirectoryIdentity(h)
	if err != nil {
		return nil, false, "", err
	}
	if id.VolumeSerialNumber != volume {
		return nil, false, "", errors.New("original Codex project layer parent is on another volume")
	}
	b.identity("parent", windowsCodexProjectObjectDigest(id))
	if err := verifyWindowsDACLFromHandleMaskedObserved(h, windowsDACLSignificantBits, b, "parent-policy"); err != nil {
		return nil, false, "", err
	}
	b.view.PolicyQualified = true
	b.view.ReadAttempted = true
	// Capture the link count and FILE_ID_INFO from the actual reader before
	// its sole closer, never by a fresh path lookup.
	b.leafCapture = func(handle uintptr, _ []byte) error {
		leaf := windows.Handle(handle)
		var info windows.ByHandleFileInformation
		if err := windows.GetFileInformationByHandle(leaf, &info); err != nil {
			return err
		}
		if info.NumberOfLinks != 1 {
			return fmt.Errorf("%w: original Codex project layer has %d links, want exactly one", ErrIrregularFile, info.NumberOfLinks)
		}
		leafID, err := queryConfigParentDirectoryIdentity(leaf)
		if err != nil {
			return err
		}
		if leafID.VolumeSerialNumber != volume {
			return errors.New("original Codex project layer is on another volume")
		}
		fileID = windowsCodexProjectObjectDigest(leafID)
		return nil
	}
	const audit, consume, exactOpenedSize = false, false, true
	raw, err := readStateFileFromAdmittedWindowsParent(ctx, b, path, h, func() bool { return true },
		maxStateFileBytes, audit, consume, nil, exactOpenedSize)
	return raw, err == nil, fileID, err
}

func windowsCodexProjectNameAbsent(err error) bool {
	// Don't match a joined secondary error, including a close/cancel error.
	switch cause := err.(type) {
	case windows.NTStatus:
		return cause == statusObjectNameMissing || cause == statusNoSuchFile
	case windows.Errno:
		return cause == windows.ERROR_FILE_NOT_FOUND
	default:
		return false
	}
}
