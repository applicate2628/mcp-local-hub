//go:build windows

// hub_mcp_state_read_inode_windows.go — inode-anchored secure read
// for hub-mcp state files. It opens and reads through the same verified
// file handle so no path-based read can race after verification.
//
// Why this exists (work-items/bugs/2026-05-19-state-file-verify-rejects-write-broadened-parent-dacl.md):
//
//   The old read path verified one handle and then performed a path-based
//   os.ReadFile. Between verify-close and os.ReadFile path resolution, a
//   co-resident principal with FILE_DELETE_CHILD on the parent could replace
//   the file with attacker-controlled content; the hub would then read bytes
//   that the verifier never saw. The former mitigation refused parent DACLs
//   that granted WRITE/DAC-edit to non-allowlisted SIDs even in default-relax
//   mode. The side effect: on solo-developer Windows hosts whose
//   %LOCALAPPDATA% parent had a CodexSandboxUsers or orphan AD SID ACE, every
//   state-file read failed, blocking demigrate / strict-mode --recover / any
//   other operator action that consults managed-entries.json.
//
// Fix design:
//
//   This file's readStateFileInodeAnchoredWindows function opens
//   the file via ntOpenRelative against the verified parent handle
//   with FILE_READ_DATA in the desiredAccess mask, then performs
//   the read via windows.ReadFile on the SAME handle. The handle is
//   bound to the verified file inode regardless of subsequent
//   directory-entry changes; an attacker who replaces the entry
//   after our open does not change the inode our handle points to,
//   so the swap window is closed at the kernel level. The relaxed
//   parent-DACL gate becomes safe under default-relax — strict
//   mode (MCPHUB_REQUIRE_SINGLE_USER_HOME=1) still refuses any
//   parent broadening because the underlying ACL diverges from the
//   single-user invariant strict mode promises.

package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"math"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"

	"mcp-local-hub/internal/winvolume"
)

const (
	statusNoSuchFile        windows.NTStatus = 0xC000000F
	statusObjectNameMissing windows.NTStatus = 0xC0000034
	statusObjectPathMissing windows.NTStatus = 0xC000003A
)

// readStateFileInodeAnchoredWindows opens parent + file under the
// verified parent handle, asserts the file is single-user-safe via
// the shared Windows DACL allowlist gate, and reads the
// content via the same handle. No path-based read between verify
// and read, so the TOCTOU swap window the old chain left open is
// closed at the kernel level.
//
// The byte cap is resolved from the state-file kind. Files larger than the
// resolved cap cause the read to surface an error rather than truncate
// silently (the cap is OOM protection).
//
// Parent-DACL gate semantics:
//
//   - Strict mode (MCPHUB_REQUIRE_SINGLE_USER_HOME=1): any
//     non-allowlisted ACE on the parent rejects.
//   - Default-relax mode: read-only broadening logs a warn event
//     and proceeds. Write/DAC-edit broadening ALSO proceeds (the
//     swap window the old verifier rejected on is closed by the
//     inode-anchored read in this function — the
//     attacker can replace the directory entry but not the inode
//     our handle points to). File-DACL broadening is stricter:
//     read-only grants warn and proceed in default-relax mode, while
//     WRITE/DAC/DELETE/owner grants are refused in every mode because
//     a non-allowlisted SID could have modified the file before this
//     read. Strict mode keeps both DACL gates hard. Separate warn
//     events distinguish parent vs file broadening so operators can
//     audit the relaxed read-only cases.
func readStateFileInodeAnchored(path string) ([]byte, error) {
	return readStateFileInodeAnchoredWithStrictPolicy(path, operatorRequiresSingleUserHome)
}

func readStateFileInodeAnchoredWithStrictPolicy(path string, requiresStrict func() bool) ([]byte, error) {
	return readStateFileInodeAnchoredWithOptions(path, requiresStrict, stateFileReadCapBytes(path), true, false, LogHubMcpEvent, stateReadDefaultParentFallbacksObserved)
}

func readStateFileInodeAnchoredWithStrictPolicyNoAudit(path string, requiresStrict func() bool) ([]byte, error) {
	return readStateFileInodeAnchoredWithOptions(path, requiresStrict, stateFileReadCapBytes(path), false, false, LogHubMcpEvent, nil)
}

// readStateFileInodeAnchoredWithOptions's auditSink parameter is the
// destination for the relax-fallback "unhardened-parent/file-fallback" warn
// events below. parentFallbacksObserved is supplied only by the default
// hub-mcp.log path and receives one complete parent-DACL observation per read;
// caller-owned sinks pass nil and keep per-call events.
// A caller that must never write the shared hub-mcp.log (the read-only
// `mcphub route` front daemon) reaches this via
// ReadStateFileInodeAnchoredWithAuditSink / Registry.SetAuditSink /
// LSPWorkspaceRootTrustedWithAuditSink instead, passing
// RouteReadOnlyStderrSink.
func readStateFileInodeAnchoredWithOptions(path string, requiresStrict func() bool, maxBytes int64, auditFallbacks, consume bool, auditSink func(level, event string, fields map[string]any) error, parentFallbacksObserved func(string, []stateReadParentFallbackObservation)) ([]byte, error) {
	return readStateFileInodeAnchoredWithObservation(path, requiresStrict, maxBytes, auditFallbacks, consume, auditSink, parentFallbacksObserved, nil, nil)
}

func readStateFileInodeAnchoredWithObservation(path string, requiresStrict func() bool, maxBytes int64, auditFallbacks, consume bool, auditSink func(level, event string, fields map[string]any) error, parentFallbacksObserved func(string, []stateReadParentFallbackObservation), ctx context.Context, b *stateFileReadBuilder, qualifyOriginal ...func(stateCacheLeaf) error) ([]byte, error) {
	if err := observedStateReadBoundary(ctx, b, "parent-open"); err != nil {
		return nil, err
	}
	parentDir := filepath.Dir(path)

	parentDirW, err := windows.UTF16PtrFromString(winvolume.StatePath(parentDir))
	if err != nil {
		return nil, fmt.Errorf("utf16 parent %q: %w", parentDir, err)
	}
	parentHandle, err := windows.CreateFile(
		parentDirW,
		windows.FILE_LIST_DIRECTORY|windows.READ_CONTROL|windows.SYNCHRONIZE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS,
		0,
	)
	if err != nil {
		if windowsAnchoredReadErrIsNotExist(err) {
			missing := &os.PathError{Op: "open", Path: parentDir, Err: os.ErrNotExist}
			if b != nil {
				b.recordAbsence(StateFileReadParentNotFound, err, missing)
			}
			return nil, missing
		}
		return nil, fmt.Errorf("open parent %s: %w", parentDir, err)
	}
	if b == nil {
		defer windows.CloseHandle(parentHandle)
	} else {
		b.acquire("parent", func() error { return windows.CloseHandle(parentHandle) })
		defer b.closeResource("parent")
		if err := observedStateReadBoundary(ctx, b, "parent-identity"); err != nil {
			return nil, err
		}
		var parentInfo windows.ByHandleFileInformation
		if err := windows.GetFileInformationByHandle(parentHandle, &parentInfo); err != nil {
			return nil, err
		}
		b.identity("parent", observedStateReadWindowsIdentity(parentInfo))
	}
	if err := observedStateReadBoundary(ctx, b, "parent-policy"); err != nil {
		return nil, err
	}

	// Parent-DACL gate. Strict mode rejects any non-allowlisted ACE
	// (same as the old verify); default-relax now tolerates BOTH
	// read-only and write/DAC-edit broadening because the read
	// below is inode-anchored.
	var parentFallbacks []stateReadParentFallbackObservation
	if err := verifyWindowsDACLFromHandleMaskedObserved(parentHandle, windowsDACLSignificantBits, b, "parent-policy"); err != nil {
		if requiresStrict() {
			return nil, fmt.Errorf("parent %s not single-user safe: %w; %s=1 is set, so the strict parent-dir gate is enforced (unset that env var, or tighten the parent's DACL to remove the offending principal, to proceed)",
				parentDir, err, RequireSingleUserHomeEnv)
		}
		if !stateFileParentGateAllowsDefaultRelax(err) {
			return nil, fmt.Errorf("parent %s not single-user safe: %w", parentDir, err)
		}
		// Default-relax. Distinguish write-broadening from
		// read-only-broadening in the audit log so operators can
		// review the more-permissive case.
		reason := "default-relax-on-solo-host (parent grants read-only access to non-allowlisted SID)"
		if wrErr := verifyWindowsDACLFromHandleMaskedObserved(parentHandle, windowsDACLWriteOrAdminBits, b, "parent-policy"); wrErr != nil {
			reason = "default-relax-on-solo-host (parent grants WRITE/DAC-edit access; safe under inode-anchored read because subsequent ReadFile is bound to the file handle, not the path)"
		}
		if auditFallbacks {
			observation := stateReadParentFallbackObservation{level: "warn", event: stateReadUnhardenedParentFallbackEvent, fields: map[string]any{
				"path":   path,
				"parent": parentDir,
				"reason": reason,
				"err":    err.Error(),
				"note":   "file's own DACL verified below; ReadFile is handle-bound so TOCTOU swap window is closed at the kernel level",
			}}
			if parentFallbacksObserved != nil {
				parentFallbacks = append(parentFallbacks, observation)
			} else {
				_ = auditSink(observation.level, observation.event, observation.fields)
			}
		}
	}
	if auditFallbacks && parentFallbacksObserved != nil {
		parentFallbacksObserved(path, parentFallbacks)
	}

	return readStateFileFromAdmittedWindowsParent(ctx, b, path, parentHandle, requiresStrict, maxBytes, auditFallbacks, consume, auditSink, false, qualifyOriginal...)
}

// openExistingStateReadLeafAtWindows opens relative to the caller's admitted
// parent. On success the caller owns the handle and installs its closer before policy.
func openExistingStateReadLeafAtWindows(ctx context.Context, b *stateFileReadBuilder, parentHandle windows.Handle, path string, consume bool) (windows.Handle, error) {
	// Open the file RELATIVE to the parent handle, with
	// FILE_READ_DATA so we can issue ReadFile on the same handle
	// after the verify steps below. SYNCHRONIZE is added by
	// ntOpenRelative internally.
	desiredAccess := uint32(windows.FILE_READ_DATA | windows.READ_CONTROL | windows.FILE_READ_ATTRIBUTES)
	if consume {
		desiredAccess |= windows.DELETE
	}
	return openExistingStateLeafAtWindows(ctx, b, parentHandle, path, desiredAccess)
}

// openExistingStateLeafAtWindows is the same synchronous FILE_OPEN. The
// caller supplies the rights of its operation; no retry changes the request.
func openExistingStateLeafAtWindows(ctx context.Context, b *stateFileReadBuilder, parentHandle windows.Handle, path string, desiredAccess uint32) (windows.Handle, error) {
	if err := observedStateReadBoundary(ctx, b, "leaf-open"); err != nil {
		return 0, err
	}
	fileHandle, err := ntOpenRelative(
		parentHandle,
		filepath.Base(path),
		desiredAccess,
	)
	if err != nil {
		if windowsAnchoredReadErrIsNotExist(err) {
			missing := &os.PathError{Op: "open", Path: path, Err: os.ErrNotExist}
			if b != nil {
				b.recordAbsence(StateFileReadLeafNotFound, err, missing)
			}
			return 0, missing
		}
		// FILE_NON_DIRECTORY_FILE inside ntOpenRelative makes NT
		// fail the open with STATUS_FILE_IS_A_DIRECTORY (0xC00000BA)
		// when the target is a directory. Map that to our portable
		// ErrIrregularFile sentinel.
		if ns, ok := err.(windows.NTStatus); ok && ns == 0xC00000BA {
			return 0, ErrIrregularFile
		}
		if errors.Is(err, windows.ERROR_DIRECTORY) {
			return 0, ErrIrregularFile
		}
		return 0, fmt.Errorf("open %s: %w", path, err)
	}
	return fileHandle, nil
}

// qualifyOpenedStateReadLeafWindows inspects only the supplied handle. The
// caller still owns it after either result and uses fi only on success.
func qualifyOpenedStateReadLeafWindows(
	ctx context.Context,
	b *stateFileReadBuilder,
	fileHandle windows.Handle,
	fi *windows.ByHandleFileInformation,
	path string,
	requiresStrict func() bool,
	auditFallbacks bool,
	auditSink func(level, event string, fields map[string]any) error,
) error {
	if err := observedStateReadBoundary(ctx, b, "leaf-identity"); err != nil {
		return err
	}

	// Reject reparse points / symlinks via the file attributes.
	if err := windows.GetFileInformationByHandle(fileHandle, fi); err != nil {
		return fmt.Errorf("file info %s: %w", path, err)
	}
	if b != nil {
		b.identity("leaf", observedStateReadWindowsIdentity(*fi))
	}
	if fi.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return ErrIrregularFile
	}
	if fi.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0 {
		return ErrIrregularFile
	}

	// File-DACL gate. Strict mode preserves the single-user DACL
	// invariant. Default-relax mirrors the write side: inherited
	// non-allowlisted principals on normal temp/state files warn but
	// do not block the handle-bound read. Wrong-owner remains hard.
	if err := observedStateReadBoundary(ctx, b, "leaf-policy"); err != nil {
		return err
	}
	if err := verifyWindowsDACLFromHandleMaskedObserved(fileHandle, windowsDACLSignificantBits, b, "leaf-policy"); err != nil {
		if requiresStrict() {
			return fmt.Errorf("file %s not single-user safe: %w; %s=1 is set, so the strict file-DACL gate is enforced (unset that env var, or tighten the file's DACL to remove the offending principal, to proceed)",
				path, err, RequireSingleUserHomeEnv)
		}
		if errors.Is(err, ErrWrongOwner) {
			return err
		}
		if wrErr := verifyWindowsDACLFromHandleMaskedObserved(fileHandle, windowsDACLWriteOrAdminBits, b, "leaf-policy"); wrErr != nil {
			return fmt.Errorf("file %s not single-user safe: %w; default-relax refuses file WRITE/DAC/DELETE access granted to a non-allowlisted SID because the state file is tampering-capable.%s", path, wrErr, stateFileReadRemediation(path, wrErr))
		}
		if isSecretBearingStateFilePath(path) {
			return fmt.Errorf("file %s not single-user safe: %w; default-relax refuses read access granted to a non-allowlisted SID because the state file is secret-bearing.%s", path, err, stateFileReadRemediation(path, err))
		}
		if auditFallbacks {
			reason := "default-relax-on-solo-host (file grants read-only access to non-allowlisted SID)"
			_ = auditSink("warn", "hub-mcp-state-read-unhardened-file-fallback", map[string]any{
				"path":   path,
				"parent": filepath.Dir(path),
				"reason": reason,
				"err":    err.Error(),
				"note":   "ReadFile is handle-bound; symlink/reparse refusal and inode anchoring remain enforced",
			})
		}
	}
	return nil
}

// readStateFileFromAdmittedWindowsParent owns the leaf only. Its caller
// retains the checked parent and owns parent observation and closure.
func readStateFileFromAdmittedWindowsParent(
	ctx context.Context,
	b *stateFileReadBuilder,
	path string,
	parentHandle windows.Handle,
	requiresStrict func() bool,
	maxBytes int64,
	auditFallbacks, consume bool,
	auditSink func(level, event string, fields map[string]any) error,
	exactOpenedSize bool,
	qualifyOriginal ...func(stateCacheLeaf) error,
) ([]byte, error) {
	if len(qualifyOriginal) > 1 || len(qualifyOriginal) == 1 && qualifyOriginal[0] == nil {
		return nil, fmt.Errorf("expected at most one non-nil state leaf observer")
	}
	digestOnly := b != nil && b.retention == stateFileReadRetainDigest
	if digestOnly && (consume || exactOpenedSize || b.leafCapture != nil || len(qualifyOriginal) != 0) {
		return nil, errors.New("digest retention cannot use raw state options")
	}
	fileHandle, err := openExistingStateReadLeafAtWindows(ctx, b, parentHandle, path, consume)
	if err != nil {
		return nil, err
	}
	if b == nil {
		defer windows.CloseHandle(fileHandle)
	} else {
		b.acquire("leaf", func() error { return windows.CloseHandle(fileHandle) })
		defer b.closeResource("leaf")
	}
	var fi windows.ByHandleFileInformation
	if err := qualifyOpenedStateReadLeafWindows(ctx, b, fileHandle, &fi, path, requiresStrict, auditFallbacks, auditSink); err != nil {
		return nil, err
	}
	if len(qualifyOriginal) == 1 {
		if err := qualifyOriginal[0](stateCacheLeaf{fileHandle, fi}); err != nil {
			return nil, err
		}
	}
	if consume {
		// FILE_DISPOSITION_INFORMATION marks this exact opened kernel file
		// object for deletion when the retained handle closes. A directory-entry
		// replacement after open cannot redirect deletion to a different file.
		if err := setFileDeleteOnClose(fileHandle); err != nil {
			return nil, fmt.Errorf("unlink consumed state secret %s: %w", path, err)
		}
		if fi.NumberOfLinks != 1 {
			return nil, fmt.Errorf("consume state secret %s: opened file has %d links, want exactly one", path, fi.NumberOfLinks)
		}
	}
	if b != nil {
		b.view.PolicyQualified = true
	}

	// Read the content via the verified handle. windows.ReadFile
	// fills a single buffer; loop until EOF or the size cap fires.
	// Pre-allocate based on the file size we already have from
	// GetFileInformationByHandle to avoid reslicing.
	fileSize := int64(fi.FileSizeHigh)<<32 | int64(fi.FileSizeLow)
	if digestOnly {
		if err := observedStateReadBoundary(ctx, b, "digest-extent"); err != nil {
			return nil, err
		}
		if err := windows.GetFileInformationByHandle(fileHandle, &fi); err != nil {
			return nil, fmt.Errorf("digest extent: %w", err)
		}
		extent := uint64(fi.FileSizeHigh)<<32 | uint64(fi.FileSizeLow)
		if extent >= uint64(math.MaxInt64) {
			return nil, errors.New("original digest extent plus probe is not representable")
		}
		fileSize = int64(extent)
		b.digestExtent, b.digestExtentDefined = fileSize, true
	}
	if consume && fileSize != maxBytes {
		return nil, fmt.Errorf("consume state secret %s: size = %d, want %d bytes", path, fileSize, maxBytes)
	}
	if !digestOnly && fileSize > maxBytes {
		return nil, fmt.Errorf("hub-mcp state read %s: file size %d exceeds cap %d (OOM-protection)", path, fileSize, maxBytes)
	}
	if fileSize < 0 {
		return nil, fmt.Errorf("hub-mcp state read %s: invalid file size %d", path, fileSize)
	}
	var buf []byte
	var streamed hash.Hash
	var streamedCount int64
	if digestOnly {
		streamed = sha256.New()
	} else {
		buf = make([]byte, 0, fileSize)
	}
	readSucceeded := false
	defer func() {
		if b != nil && !digestOnly {
			b.captureBytes(buf)
		}
		if !readSucceeded {
			zeroStateSecretBytes(buf)
		}
	}()
	chunk := make([]byte, 4096)
	defer zeroStateSecretBytes(chunk)
	for {
		if err := observedStateReadBoundary(ctx, b, "read"); err != nil {
			return nil, err
		}
		var read uint32
		requested := len(chunk)
		if digestOnly {
			remaining := fileSize - streamedCount
			if remaining < 0 {
				return nil, errors.New("digest read exceeded original extent")
			}
			if remaining+1 < int64(requested) {
				requested = int(remaining + 1)
			}
		}
		err := windows.ReadFile(fileHandle, chunk[:requested], &read, nil)
		if digestOnly {
			// Preserve bytes+error/probe facts before cancellation or interpretation.
			_, _ = streamed.Write(chunk[:read])
			streamedCount += int64(read)
			b.captureDigest(streamedCount, hex.EncodeToString(streamed.Sum(nil)))
		}
		if contextErr := observedStateReadBoundary(ctx, b, "read"); contextErr != nil {
			if !digestOnly && read > 0 {
				buf = append(buf, chunk[:read]...)
			}
			return nil, errors.Join(err, contextErr)
		}
		if digestOnly && streamedCount > fileSize {
			return nil, errors.Join(err, errors.New("digest asset grew beyond original extent"))
		}
		if err != nil {
			// ERROR_HANDLE_EOF (38) or zero-read on a regular file
			// means EOF — both signal "we got everything".
			if errors.Is(err, windows.ERROR_HANDLE_EOF) {
				break
			}
			return nil, fmt.Errorf("read %s: %w", path, err)
		}
		if read == 0 {
			break
		}
		if digestOnly {
			continue
		}
		buf = append(buf, chunk[:read]...)
		if int64(len(buf)) > maxBytes {
			return nil, fmt.Errorf("hub-mcp state read %s: content exceeds cap %d (OOM-protection)", path, maxBytes)
		}
	}
	if digestOnly {
		if streamedCount != fileSize {
			return nil, errors.New("digest asset ended before original extent")
		}
		if err := observedStateReadBoundary(ctx, b, "digest-after-read"); err != nil {
			return nil, err
		}
		var after windows.ByHandleFileInformation
		if err := windows.GetFileInformationByHandle(fileHandle, &after); err != nil {
			return nil, fmt.Errorf("digest after-read identity/extent: %w", err)
		}
		if observedStateReadWindowsIdentity(after) != observedStateReadWindowsIdentity(fi) || after.FileSizeHigh != fi.FileSizeHigh || after.FileSizeLow != fi.FileSizeLow || after.LastWriteTime != fi.LastWriteTime || after.NumberOfLinks != fi.NumberOfLinks {
			return nil, errors.New("digest original identity/extent/write metadata changed")
		}
		if err := observedStateReadBoundary(ctx, b, "digest-after-read"); err != nil {
			return nil, err
		}
		return nil, nil
	}
	if exactOpenedSize && int64(len(buf)) != fileSize {
		return nil, errors.New("bounded config read changed size from original opened leaf")
	}
	// io.ReadAll-style invariant: a successful read of an empty
	// file returns an empty non-nil slice, not nil.
	if buf == nil {
		buf = []byte{}
	}
	if b != nil && b.leafCapture != nil {
		if err := observedStateReadBoundary(ctx, b, "leaf-compensation-capture"); err != nil {
			return nil, err
		}
		if err := b.leafCapture(uintptr(fileHandle), buf); err != nil {
			return nil, err
		}
		if err := observedStateReadBoundary(ctx, b, "leaf-compensation-capture"); err != nil {
			return nil, err
		}
	}
	readSucceeded = true
	return buf, nil
}

func windowsAnchoredReadErrIsNotExist(err error) bool {
	if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) ||
		errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
		return true
	}
	var status windows.NTStatus
	if errors.As(err, &status) {
		switch status {
		case statusNoSuchFile, statusObjectNameMissing, statusObjectPathMissing:
			return true
		}
	}
	return false
}

func stateFileReadRemediation(path string, cause error) string {
	details := StateFileDACLRemediationDetailsFor(path, cause)
	sidText := ""
	if details.OffendingSID != "" {
		sidText = fmt.Sprintf(" offending SID %s.", details.OffendingSID)
	}
	return fmt.Sprintf(" Remediate: file %s failed the owner-only DACL allowlist.%s %s",
		details.Path, sidText, StateFileDACLRunbookPointer)
}
