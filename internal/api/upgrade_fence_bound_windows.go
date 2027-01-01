package api

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/gofrs/flock"
	"golang.org/x/sys/windows"
)

var (
	errHubRouteStateUnavailable = errors.New("protected Hub Route state unavailable")
	errHubRouteStateChanged     = errors.New("protected Hub Route state differs from the selected preimage")
)

const hubRouteGuardShare = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE

// The ordinary Product transaction owns this scope. Parent and marker
// handles deny replacement while a contended byte lock is being retried.
type productUpgradeState struct {
	guards   []windows.Handle
	parent   windows.Handle
	parentID ConfigParentDirectoryIdentityV1
	marker   windows.Handle
	markerID ConfigParentDirectoryIdentityV1
	path     string
	retained bool
}

// Only uncertainty about our own native operation retains custody. The
// existing leaf ledger owns the original observations until process exit.
type pendingProductFence struct {
	scope *productUpgradeState
	owner *StateFileObservedLease
	cause error
}

func (p *pendingProductFence) Error() string {
	return "original upgrade fence release unconfirmed: " + p.cause.Error()
}
func (p *pendingProductFence) Unwrap() error { return p.cause }

func (s *productUpgradeState) openParent(ctx context.Context, path string) (ConfigParentDirectoryIdentityV1, error) {
	var zero ConfigParentDirectoryIdentityV1
	if ctx == nil {
		return zero, errHubRouteStateUnavailable
	}
	path = filepath.FromSlash(path)
	clean := filepath.Clean(path)
	if path != clean {
		return zero, errHubRouteStateUnavailable
	}
	volume := filepath.VolumeName(clean)
	// Local drive roots have a kernel-native stable handle anchor. Do not
	// follow UNC, device or relative namespaces through implicit resolution.
	if !filepath.IsAbs(clean) || len(volume) != 2 || volume[1] != ':' || clean == volume+`\` {
		return zero, errHubRouteStateUnavailable
	}
	root, err := windows.UTF16PtrFromString(volume + `\`)
	if err != nil {
		return zero, err
	}
	if drive := windows.GetDriveType(root); drive != windows.DRIVE_FIXED && drive != windows.DRIVE_RAMDISK {
		return zero, errHubRouteStateUnavailable
	}
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	anchor, err := windows.CreateFile(root, traverseOnlyDirAccess|windows.SYNCHRONIZE, hubRouteGuardShare, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return zero, err
	}
	s.guards = append(s.guards, anchor)
	if err := refuseReparsePointHandle(anchor); err != nil {
		return zero, err
	}
	held := anchor
	parts := strings.Split(strings.TrimPrefix(clean[len(volume):], `\`), `\`)
	for i, part := range parts {
		if err := ctx.Err(); err != nil {
			return zero, err
		}
		if !singleWindowsPathComponent(part) || strings.Contains(part, ":") || strings.TrimRight(part, " .") != part {
			return zero, errHubRouteStateUnavailable
		}
		access := uint32(traverseOnlyDirAccess | windows.SYNCHRONIZE)
		if i == len(parts)-1 {
			access |= windows.FILE_LIST_DIRECTORY | windows.READ_CONTROL
		}
		child, err := ntCreateRelativeWithShareAccess(held, part, access, windows.FILE_OPEN,
			windows.FILE_DIRECTORY_FILE|windows.FILE_SYNCHRONOUS_IO_NONALERT|windows.FILE_OPEN_REPARSE_POINT, nil, hubRouteGuardShare)
		if err != nil {
			return zero, fmt.Errorf("open protected Hub directory component %q: %w", part, err)
		}
		s.guards = append(s.guards, child)
		if err := refuseReparsePointHandle(child); err != nil {
			return zero, err
		}
		held = child
	}
	s.parent = held
	if err := verifyWindowsDACLFromHandle(held); err != nil {
		return zero, wrapParentGateRefusal(path, err)
	}
	return queryConfigParentDirectoryIdentity(held)
}

func (s *productUpgradeState) validateParent() error {
	// Every ancestor keeps its no-delete handle until after the lock release.
	// Refuse any reparse status even if a kernel permits in-place alteration.
	for _, guard := range s.guards {
		if err := refuseReparsePointHandle(guard); err != nil {
			return err
		}
	}
	return verifyWindowsDACLFromHandle(s.parent)
}

func hubRouteFileInformation(h windows.Handle) (info windows.ByHandleFileInformation, err error) {
	kind, err := windows.GetFileType(h)
	if err != nil {
		return info, err
	}
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return info, err
	}
	if kind != windows.FILE_TYPE_DISK || info.FileAttributes&(windows.FILE_ATTRIBUTE_DIRECTORY|windows.FILE_ATTRIBUTE_REPARSE_POINT) != 0 || info.NumberOfLinks != 1 {
		return info, errHubRouteStateUnavailable
	}
	return info, nil
}

func verifyHubRouteLock(h windows.Handle) error {
	info, err := hubRouteFileInformation(h)
	if err != nil {
		return err
	}
	if info.FileSizeHigh != 0 || info.FileSizeLow != 0 {
		return errHubRouteStateUnavailable
	}
	// The marker has no payload. Only the actual current token's logon SID
	// may carry the legacy read/execute ACE outside the usual allowlist.
	current, system, admin, err := allowlistSIDs()
	if err != nil {
		return err
	}
	logon, err := hubRouteCurrentLogonSID()
	if err != nil {
		return err
	}
	sd, err := windows.GetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return fmt.Errorf("read original Hub lock owner and DACL: %w", err)
	}
	violations, err := windowsDACLAllowlistViolationsWithReadOnlySID(sd, ^uint32(0), []*windows.SID{current, system, admin}, sidString, logon)
	if err != nil {
		return err
	}
	if len(violations) != 0 {
		return &violations[0]
	}
	return nil
}

func hubRouteCurrentLogonSID() (*windows.SID, error) {
	groups, err := windows.GetCurrentProcessToken().GetTokenGroups()
	if err != nil {
		return nil, fmt.Errorf("read current token logon groups: %w", err)
	}
	var logon *windows.SID
	for _, group := range groups.AllGroups() {
		if group.Attributes&windows.SE_GROUP_LOGON_ID != windows.SE_GROUP_LOGON_ID {
			continue
		}
		if logon != nil || group.Sid == nil || !group.Sid.IsValid() {
			return nil, fmt.Errorf("ambiguous current token logon SID: %w", errHubRouteStateUnavailable)
		}
		logon = group.Sid
	}
	return logon, nil
}

func (*pendingProductFence) retainLockCustody() {}

// A rejected attempt or namespace pin has never issued a byte lock. A
// failed close retains only its own identity, never a right to retry it.
type pendingFenceHandle struct {
	handle windows.Handle
	error
}

func (*pendingFenceHandle) retainLockCustody() {}
func (p *pendingFenceHandle) Unwrap() error    { return p.error }

func (s *productUpgradeState) closeRaw(h windows.Handle, closeHandle func(windows.Handle) error) error {
	if err := closeHandle(h); err != nil {
		return recordUnconfirmedLockRelease(upgradeFenceLedgerKey(s.path), &pendingFenceHandle{h, err})
	}
	return nil
}

func (s *productUpgradeState) close() (err error) {
	if s.retained {
		return unconfirmedLockRelease(upgradeFenceLedgerKey(s.path))
	}
	// The shared wait loop also releases a late acquisition on cancellation.
	if s.marker != 0 {
		err = s.closeRaw(s.marker, windows.CloseHandle)
		s.marker = 0
	}
	guards := s.guards
	s.guards = nil
	s.parent = 0
	for i := len(guards) - 1; i >= 0; i-- {
		err = errors.Join(err, s.closeRaw(guards[i], windows.CloseHandle))
	}
	return err
}

// openMarker never truncates a contender's file. As in the original
// upgrade fence, a missing marker may be created but never replaced.
func (s *productUpgradeState) openMarker(ctx context.Context, create bool) (windows.Handle, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if err := s.validateParent(); err != nil {
		return 0, err
	}
	parentID, err := queryConfigParentDirectoryIdentity(s.parent)
	if err != nil || parentID != s.parentID {
		return 0, errors.Join(errHubRouteStateChanged, err)
	}
	const leaf = UpgradeTransactionLockFileLeaf
	const access = windows.GENERIC_READ | windows.GENERIC_WRITE | windows.READ_CONTROL
	h, err := ntOpenRelativeWithShareAccess(s.parent, leaf, access, hubRouteGuardShare)
	if create && isNotFoundErr(err) {
		sd, err := buildRestrictiveSecurityDescriptor()
		if err != nil {
			return 0, err
		}
		h, err = ntCreateRelativeWithShareAccess(s.parent, leaf, access|windows.SYNCHRONIZE, windows.FILE_CREATE,
			windows.FILE_NON_DIRECTORY_FILE|windows.FILE_SYNCHRONOUS_IO_NONALERT|windows.FILE_OPEN_REPARSE_POINT,
			sd, hubRouteGuardShare)
		if isAlreadyExistsErr(err) {
			h, err = ntOpenRelativeWithShareAccess(s.parent, leaf, access, hubRouteGuardShare)
		}
		if err != nil {
			return 0, err
		}
	} else if err != nil {
		return 0, err
	}
	return h, nil
}

func (s *productUpgradeState) checkMarker(h windows.Handle) (ConfigParentDirectoryIdentityV1, error) {
	if err := verifyHubRouteLock(h); err != nil {
		return ConfigParentDirectoryIdentityV1{}, err
	}
	id, err := queryConfigParentDirectoryIdentity(h)
	if err != nil || id.VolumeSerialNumber != s.parentID.VolumeSerialNumber || s.marker != 0 && id != s.markerID {
		return ConfigParentDirectoryIdentityV1{}, errors.Join(errHubRouteStateChanged, err)
	}
	return id, nil
}

func (s *productUpgradeState) pin(ctx context.Context, dir string) error {
	id, err := s.openParent(ctx, dir)
	if err != nil {
		return err
	}
	s.parentID = id
	h, err := s.openMarker(ctx, true)
	if err != nil {
		return err
	}
	markerID, err := s.checkMarker(h)
	s.marker = h
	if err != nil {
		return err
	}
	s.markerID = markerID
	return ctx.Err()
}

func (s *productUpgradeState) openAttempt(ctx context.Context) (*os.File, error) {
	h, err := s.openMarker(ctx, false)
	if err != nil {
		return nil, err
	}
	if _, err = s.checkMarker(h); err == nil {
		if f := os.NewFile(uintptr(h), s.path); f != nil {
			return f, nil
		}
		err = errHubRouteStateUnavailable
	}
	return nil, errors.Join(err, s.closeRaw(h, windows.CloseHandle))
}

// AcquireBoundUpgradeFence uses the legacy lock and ledger, with each
// native attempt anchored to the originally selected Windows namespace.
func AcquireBoundUpgradeFence(ctx context.Context, stateDir string) (lease *UpgradeFenceLease, retErr error) {
	if ctx == nil || stateDir == "" {
		return nil, errHubRouteStateUnavailable
	}
	s := &productUpgradeState{path: filepath.Join(stateDir, UpgradeTransactionLockFileLeaf)}
	if err := unconfirmedLockRelease(upgradeFenceLedgerKey(s.path)); err != nil {
		return nil, err
	}
	defer func() {
		if lease == nil && !s.retained {
			retErr = errors.Join(retErr, s.close())
		}
	}()
	if err := s.pin(ctx, stateDir); err != nil {
		return nil, err
	}
	return acquireUpgradeFenceWith(ctx, stateDir, s.try)
}

func (s *productUpgradeState) try(ctx context.Context, _ string) (*UpgradeFenceLease, bool, error) {
	key := upgradeFenceLedgerKey(s.path)
	gate := ledgeredLeafGate(key)
	if !gate.TryLock() {
		return nil, false, nil
	}
	if err := unconfirmedLockRelease(key); err != nil {
		gate.Unlock()
		return nil, false, err
	}
	file, err := s.openAttempt(ctx)
	if err != nil {
		gate.Unlock()
		return nil, false, err
	}
	return s.take(ctx, file, gate)
}

// take owns both the admitted original file and the held ledger gate.
// Only a fully confirmed busy-close may return to the wait loop.
func (s *productUpgradeState) take(ctx context.Context, file *os.File, gate *sync.Mutex) (*UpgradeFenceLease, bool, error) {
	key := upgradeFenceLedgerKey(s.path)
	fl, attempt, err := flock.TryLockOwnedFileObserved(ctx, file)
	owner := newObservedLeafOwner(s.path, key, fl, nil)
	owner.retainOnFailure = func(cause error) error {
		s.retained = true
		return &pendingProductFence{scope: s, owner: owner, cause: cause}
	}
	owner.acquisition = attempt
	if err != nil || !attempt.Held {
		_, closeErr := owner.CloseObserved()
		gate.Unlock()
		if err == nil && closeErr == nil && attempt.AcquireError == flock.ErrorLockViolation {
			return nil, false, nil
		}
		return nil, false, errors.Join(errHubRouteStateUnavailable, err, attempt.AcquireError, closeErr)
	}
	release := sync.OnceValue(func() error {
		defer gate.Unlock()
		view, err := owner.CloseObserved()
		if err != nil {
			return err
		}
		if err := view.Validate(owner); err != nil {
			return recordUnconfirmedLockRelease(key, owner.retainOnFailure(err))
		}
		return s.close()
	})
	return &UpgradeFenceLease{release: release}, true, nil
}
