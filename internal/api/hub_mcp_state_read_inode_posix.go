//go:build !windows

// hub_mcp_state_read_inode_posix.go — inode-anchored secure read
// for hub-mcp state files on POSIX, mirror of the Windows leg in
// hub_mcp_state_read_inode_windows.go.
//
// POSIX openat with O_NOFOLLOW gives us an inode-bound fd. This file
// keeps verify + read on that single fd so the contract matches the
// Windows leg and no path-based read occurs after verification.

package api

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/unix"
)

// readStateFileInodeAnchored opens the file via openat against
// the verified parent fd, runs the owner/mode allowlist gate, and reads
// the content via the same fd. No path-based read between verify and read.
//
// The byte cap is resolved from the state-file kind so intent/vault reads do
// not inherit the small hub-state ceiling.
func readStateFileInodeAnchored(path string) ([]byte, error) {
	return readStateFileInodeAnchoredWithStrictPolicy(path, operatorRequiresSingleUserHome)
}

func readStateFileInodeAnchoredWithStrictPolicy(path string, requiresStrict func() bool) ([]byte, error) {
	return readStateFileInodeAnchoredWithOptions(path, requiresStrict, stateFileReadCapBytes(path), true, false, LogHubMcpEvent, stateReadDefaultParentFallbacksObserved)
}

func readStateFileInodeAnchoredWithStrictPolicyNoAudit(path string, requiresStrict func() bool) ([]byte, error) {
	return readStateFileInodeAnchoredWithOptions(path, requiresStrict, stateFileReadCapBytes(path), false, false, LogHubMcpEvent, nil)
}

// readStateFileInodeAnchoredWithOptions's auditSink parameter mirrors the
// Windows leg (hub_mcp_state_read_inode_windows.go). parentFallbacksObserved
// is non-nil only for the default hub-mcp.log path; caller-owned sinks keep
// their established per-call fallback events.
func readStateFileInodeAnchoredWithOptions(path string, requiresStrict func() bool, maxBytes int64, auditFallbacks, consume bool, auditSink func(level, event string, fields map[string]any) error, parentFallbacksObserved func(string, []stateReadParentFallbackObservation)) ([]byte, error) {
	return readStateFileInodeAnchoredWithObservation(path, requiresStrict, maxBytes, auditFallbacks, consume, auditSink, parentFallbacksObserved, nil, nil)
}

func readStateFileInodeAnchoredWithObservation(path string, requiresStrict func() bool, maxBytes int64, auditFallbacks, consume bool, auditSink func(level, event string, fields map[string]any) error, parentFallbacksObserved func(string, []stateReadParentFallbackObservation), ctx context.Context, b *stateFileReadBuilder, qualifyOriginal ...func(unix.Stat_t) error) ([]byte, error) {
	if err := observedStateReadBoundary(ctx, b, "parent-open"); err != nil {
		return nil, err
	}
	parentPath := filepath.Dir(path)

	pfd, err := unix.Open(parentPath, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			missing := &os.PathError{Op: "open", Path: parentPath, Err: os.ErrNotExist}
			if b != nil {
				b.recordAbsence(StateFileReadParentNotFound, err, missing)
			}
			return nil, missing
		}
		return nil, fmt.Errorf("open parent %s: %w", parentPath, err)
	}
	if b == nil {
		defer unix.Close(pfd)
	} else {
		b.acquire("parent", func() error { return unix.Close(pfd) })
		defer b.closeResource("parent")
	}

	var pst unix.Stat_t
	if err := unix.Fstat(pfd, &pst); err != nil {
		return nil, fmt.Errorf("fstat parent %s: %w", parentPath, err)
	}
	if b != nil {
		b.identity("parent", observedStateReadPOSIXIdentity(pst))
	}
	if err := observedStateReadBoundary(ctx, b, "parent-policy"); err != nil {
		return nil, err
	}
	pmode := uint32(pst.Mode)
	if int(pst.Uid) != os.Getuid() {
		parentErr := fmt.Errorf("%w: parent=%s uid=%d (need current uid %d)", ErrWrongOwner, parentPath, pst.Uid, os.Getuid())
		if !stateFileParentGateAllowsDefaultRelax(parentErr) {
			return nil, parentErr
		}
	}
	var parentFallbacks []stateReadParentFallbackObservation
	if pmode&0o022 != 0 {
		parentErr := fmt.Errorf("%w: parent=%s mode=%04o grants group/world write", ErrTooLoose, parentPath, pmode&0o777)
		// Write/DAC-edit broadening on parent — safe under the
		// inode-anchored read (the openat below pins the fd to the
		// verified inode regardless of subsequent directory-entry
		// changes; an attacker who replaces the file via a writable
		// parent does not change the inode our fd points to).
		// Strict mode (MCPHUB_REQUIRE_SINGLE_USER_HOME=1) still
		// refuses any parent broadening because the underlying mode
		// diverges from the single-user invariant strict mode
		// promises.
		if requiresStrict() {
			return nil, fmt.Errorf("%w: parent=%s mode=%04o grants group/world write; %s=1 enforces refusal", ErrTooLoose, parentPath, pmode&0o777, RequireSingleUserHomeEnv)
		}
		if !stateFileParentGateAllowsDefaultRelax(parentErr) {
			return nil, parentErr
		}
		if auditFallbacks {
			observation := stateReadParentFallbackObservation{level: "warn", event: stateReadUnhardenedParentFallbackEvent, fields: map[string]any{
				"path":        path,
				"parent":      parentPath,
				"reason":      "default-relax-on-solo-host (parent grants group/world write; safe under inode-anchored read because subsequent read(2) is bound to the openat fd, not the path)",
				"parent_mode": fmt.Sprintf("%04o", pmode&0o777),
			}}
			if parentFallbacksObserved != nil {
				parentFallbacks = append(parentFallbacks, observation)
			} else {
				_ = auditSink(observation.level, observation.event, observation.fields)
			}
		}
	}
	if pmode&0o055 != 0 {
		parentErr := fmt.Errorf("%w: parent=%s mode=%04o exposes read/exec bits to group/world", ErrTooLoose, parentPath, pmode&0o777)
		if requiresStrict() {
			return nil, parentErr
		}
		if !stateFileParentGateAllowsDefaultRelax(parentErr) {
			return nil, parentErr
		}
		if auditFallbacks {
			observation := stateReadParentFallbackObservation{level: "warn", event: stateReadUnhardenedParentFallbackEvent, fields: map[string]any{
				"path":        path,
				"parent":      parentPath,
				"reason":      "default-relax-on-solo-host (parent group/world read/exec bits set; write bits cleared)",
				"parent_mode": fmt.Sprintf("%04o", pmode&0o777),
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
	return readStateFileLeafFromAdmittedParentPOSIX(pfd, path, requiresStrict, maxBytes, auditFallbacks, consume, auditSink, ctx, b, qualifyOriginal...)
}

// openExistingStateReadLeafAtPOSIX opens relative to the caller's admitted
// parent. On success the caller owns fd and installs its closer before policy.
func openExistingStateReadLeafAtPOSIX(ctx context.Context, b *stateFileReadBuilder, pfd int, path string) (int, error) {
	if err := observedStateReadBoundary(ctx, b, "leaf-open"); err != nil {
		return -1, err
	}
	fd, err := unix.Openat(pfd, filepath.Base(path), unix.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			missing := &os.PathError{Op: "open", Path: path, Err: os.ErrNotExist}
			if b != nil {
				b.recordAbsence(StateFileReadLeafNotFound, err, missing)
			}
			return -1, missing
		}
		if errors.Is(err, syscall.ELOOP) {
			return -1, ErrIrregularFile
		}
		return -1, err
	}
	return fd, nil
}

// qualifyOpenedStateReadLeafPOSIX only inspects the supplied fd. The caller
// still owns it after either result and uses st only on success.
func qualifyOpenedStateReadLeafPOSIX(ctx context.Context, b *stateFileReadBuilder, fd int, st *unix.Stat_t, path string, requiresStrict func() bool, auditFallbacks bool, auditSink func(level, event string, fields map[string]any) error) error {
	if err := unix.Fstat(fd, st); err != nil {
		return fmt.Errorf("hub-mcp state verify: fstat: %w", err)
	}
	if b != nil {
		b.identity("leaf", observedStateReadPOSIXIdentity(*st))
	}
	if err := observedStateReadBoundary(ctx, b, "leaf-policy"); err != nil {
		return err
	}
	mode := os.FileMode(st.Mode & 0o777)
	switch st.Mode & syscall.S_IFMT {
	case syscall.S_IFLNK:
		return ErrIrregularFile
	case syscall.S_IFREG:
		// regular file — proceed
	default:
		return ErrIrregularFile
	}
	if int(st.Uid) != os.Getuid() {
		return fmt.Errorf("%w: path=%s uid=%d (need current uid %d)", ErrWrongOwner, path, st.Uid, os.Getuid())
	}
	if mode&0o022 != 0 {
		return fmt.Errorf("%w: path=%s mode=%04o grants group/world write.%s", ErrTooLoose, path, mode, stateFileReadRemediation(path))
	}
	if mode&0o055 != 0 {
		if requiresStrict() {
			return fmt.Errorf("%w: path=%s mode=%04o exposes read/exec bits to group/world.%s", ErrTooLoose, path, mode, stateFileReadRemediation(path))
		}
		if isSecretBearingStateFilePath(path) {
			return fmt.Errorf("%w: path=%s mode=%04o exposes read/exec bits to group/world on secret-bearing state file.%s", ErrTooLoose, path, mode, stateFileReadRemediation(path))
		}
		if auditFallbacks {
			_ = auditSink("warn", "hub-mcp-state-read-unhardened-file-fallback", map[string]any{
				"path":      path,
				"parent":    filepath.Dir(path),
				"reason":    "default-relax-on-solo-host (file group/world read/exec bits set; write bits cleared)",
				"file_mode": fmt.Sprintf("%04o", mode),
			})
		}
	}
	if b != nil {
		b.view.PolicyQualified = true
	}
	return nil
}

// readStateFileLeafFromAdmittedParentPOSIX owns only the relative leaf. The
// caller keeps the admitted descriptor for filepath.Dir(path) open throughout.
func readStateFileLeafFromAdmittedParentPOSIX(pfd int, path string, requiresStrict func() bool, maxBytes int64, auditFallbacks, consume bool, auditSink func(level, event string, fields map[string]any) error, ctx context.Context, b *stateFileReadBuilder, qualifyOriginal ...func(unix.Stat_t) error) ([]byte, error) {
	return readStateFileLeafFromAdmittedParentModePOSIX(pfd, path, requiresStrict, maxBytes, auditFallbacks, consume, auditSink, ctx, b, false, qualifyOriginal...)
}

// An exact-size request compares the final byte count with fstat on this same
// opened leaf. Ordinary state reads keep their existing EOF semantics. An
// optional qualification receives the same opened object's original fstat.
func readStateFileLeafFromAdmittedParentModePOSIX(pfd int, path string, requiresStrict func() bool, maxBytes int64, auditFallbacks, consume bool, auditSink func(level, event string, fields map[string]any) error, ctx context.Context, b *stateFileReadBuilder, exactOpenedSize bool, qualifyOriginal ...func(unix.Stat_t) error) ([]byte, error) {
	if len(qualifyOriginal) > 1 || len(qualifyOriginal) == 1 && qualifyOriginal[0] == nil {
		return nil, errors.New("invalid original state read qualification")
	}
	fd, err := openExistingStateReadLeafAtPOSIX(ctx, b, pfd, path)
	if err != nil {
		return nil, err
	}
	if b == nil {
		defer unix.Close(fd)
	} else {
		b.acquire("leaf", func() error { return unix.Close(fd) })
		defer b.closeResource("leaf")
	}

	var st unix.Stat_t
	if err := qualifyOpenedStateReadLeafPOSIX(ctx, b, fd, &st, path, requiresStrict, auditFallbacks, auditSink); err != nil {
		return nil, err
	}
	if len(qualifyOriginal) == 1 {
		if err := qualifyOriginal[0](st); err != nil {
			return nil, err
		}
	}
	if consume {
		basename := filepath.Base(path)
		// The strict parent and file gates above make the basename owner-only.
		// A different-user actor therefore cannot rename or replace the entry. A
		// same-user rename between revalidation and unlink remains possible with
		// pathname transport, but that actor is the owner and can already read the
		// nonce; it is an accepted non-threat. The retained fd and post-unlink
		// nlink/size checks fail closed if such a race leaves the opened inode live.
		var entry unix.Stat_t
		if err := unix.Fstatat(pfd, basename, &entry, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			return nil, fmt.Errorf("revalidate consumed state secret %s: %w", path, err)
		}
		if entry.Dev != st.Dev || entry.Ino != st.Ino {
			return nil, fmt.Errorf("consume state secret %s: directory entry changed after open", path)
		}
		if err := unix.Unlinkat(pfd, basename, 0); err != nil {
			return nil, fmt.Errorf("unlink consumed state secret %s: %w", path, err)
		}
		var consumed unix.Stat_t
		if err := unix.Fstat(fd, &consumed); err != nil {
			return nil, fmt.Errorf("verify unlinked state secret %s: %w", path, err)
		}
		if consumed.Nlink != 0 {
			return nil, fmt.Errorf("consume state secret %s: opened inode still has %d links after unlink", path, consumed.Nlink)
		}
		if consumed.Size != st.Size || consumed.Size != maxBytes {
			return nil, fmt.Errorf("consume state secret %s: size changed or is truncated (opened=%d post-unlink=%d want=%d)", path, st.Size, consumed.Size, maxBytes)
		}
	}

	// Read via the verified fd. unix.Read in a loop until EOF or
	// the cap fires. Pre-allocate based on Stat_t.Size.
	if st.Size > maxBytes {
		return nil, fmt.Errorf("hub-mcp state read %s: file size %d exceeds cap %d (OOM-protection)", path, st.Size, maxBytes)
	}
	if st.Size < 0 {
		return nil, fmt.Errorf("hub-mcp state read %s: invalid file size %d", path, st.Size)
	}
	buf := make([]byte, 0, st.Size)
	readSucceeded := false
	defer func() {
		if b != nil {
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
		n, err := unix.Read(fd, chunk)
		if contextErr := observedStateReadBoundary(ctx, b, "read"); contextErr != nil {
			if n > 0 {
				buf = append(buf, chunk[:n]...)
			}
			return nil, errors.Join(err, contextErr)
		}
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", path, err)
		}
		if n == 0 {
			break
		}
		buf = append(buf, chunk[:n]...)
		if int64(len(buf)) > maxBytes {
			return nil, fmt.Errorf("hub-mcp state read %s: content exceeds cap %d (OOM-protection)", path, maxBytes)
		}
	}
	if exactOpenedSize && int64(len(buf)) != st.Size {
		return nil, errors.New("bounded config read changed size from original opened leaf")
	}
	if buf == nil {
		buf = []byte{}
	}
	readSucceeded = true
	return buf, nil
}

func stateFileReadRemediation(path string) string {
	return fmt.Sprintf(" Remediate: file %s is not owner-only. %s", path, StateFileDACLRunbookPointer)
}
