//go:build windows

package api

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func TestRepairStateFileDACL_WindowsRepairsBroadCurrentUserFileAndHardenedReadPasses(t *testing.T) {
	stateDir := isolateStateDir(t)
	t.Setenv(RequireSingleUserHomeEnv, "1")

	target := filepath.Join(stateDir, "workspaces.yaml")
	if err := os.WriteFile(target, []byte("version: 1\nworkspaces: []\n"), 0o600); err != nil {
		t.Fatalf("write stale registry: %v", err)
	}
	setCurrentUserOwnerForTest(t, target, false)
	applyFileDACLWithAuthUsersWriteACE(t, target)

	if _, err := readStateFileInodeAnchored(target); err == nil {
		t.Fatalf("strict hardened read must reject write-broadened stale file before repair")
	} else if !errors.Is(err, ErrDaclOutsideAllowlist) {
		t.Fatalf("pre-repair read err = %v, want ErrDaclOutsideAllowlist", err)
	}

	report, err := RepairStateFileDACL(target)
	if err != nil {
		t.Fatalf("RepairStateFileDACL: %v", err)
	}
	if report.Status != StateFileDACLRepairStatusRepaired {
		t.Fatalf("repair status = %q, want %q (report=%+v)", report.Status, StateFileDACLRepairStatusRepaired, report)
	}
	if !containsRepairSID(report.RemovedSIDs, "S-1-5-11") {
		t.Fatalf("removed SIDs = %v, want Authenticated Users SID S-1-5-11", report.RemovedSIDs)
	}
	assertWindowsFileDACLAllowlist(t, target)

	data, err := readStateFileInodeAnchored(target)
	if err != nil {
		t.Fatalf("hardened read after repair: %v", err)
	}
	if string(data) != "version: 1\nworkspaces: []\n" {
		t.Fatalf("repaired file content = %q", data)
	}

	eventsPath := filepath.Join(stateDir, SupervisorEventLogFileLeaf)
	if _, statErr := os.Stat(eventsPath); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("repair created supervisor-events.log at %s: %v", eventsPath, statErr)
	}
}

func TestRepairStateFileDACL_WindowsHeldOpenFileRefusesAndLeavesDACLUnchanged(t *testing.T) {
	stateDir := isolateStateDir(t)
	target := filepath.Join(stateDir, "workspaces.yaml")
	if err := os.WriteFile(target, []byte("version: 1\nworkspaces: []\n"), 0o600); err != nil {
		t.Fatalf("write stale registry: %v", err)
	}
	setCurrentUserOwnerForTest(t, target, false)
	applyFileDACLWithAuthUsersWriteACE(t, target)

	held := openWindowsFileForShareConflictTest(t, target)
	defer windows.CloseHandle(held)

	report, err := RepairStateFileDACL(target)
	if err == nil {
		t.Fatalf("RepairStateFileDACL unexpectedly succeeded while file was held open (report=%+v)", report)
	}
	if !errors.Is(err, ErrStateFileDACLSharingViolation) {
		t.Fatalf("err = %v, want ErrStateFileDACLSharingViolation", err)
	}
	if !strings.Contains(err.Error(), "a process currently holds") {
		t.Fatalf("sharing refusal message = %q, want operator guidance", err.Error())
	}
	if report.Status != StateFileDACLRepairStatusRefused {
		t.Fatalf("repair status = %q, want refused (report=%+v)", report.Status, report)
	}
	if verifyErr := verifyWriteBroadenedDACLStillPresent(target); verifyErr != nil {
		t.Fatalf("held-open refusal changed the stale DACL: %v", verifyErr)
	}
}

func TestRepairStateFileDACL_WindowsRefusesCurrentUserWriteDACOnlyStaleDACLWithRunbookPointer(t *testing.T) {
	stateDir := isolateStateDir(t)
	t.Setenv(RequireSingleUserHomeEnv, "1")

	target := filepath.Join(stateDir, "workspaces.yaml")
	if err := os.WriteFile(target, []byte("version: 1\nworkspaces: []\n"), 0o600); err != nil {
		t.Fatalf("write stale registry: %v", err)
	}
	setCurrentUserOwnerForTest(t, target, false)
	applyRepairableCurrentUserWriteDACOnlyDACL(t, target)

	parentHandle, err := openDirHandleNoReparse(filepath.Dir(target))
	if err != nil {
		t.Fatalf("open parent: %v", err)
	}
	strongAccess := uint32(windows.FILE_WRITE_DATA | windows.DELETE | windows.WRITE_DAC | windows.READ_CONTROL | windows.FILE_READ_ATTRIBUTES)
	oldHandle, oldErr := ntOpenRelativeWithShareAccess(parentHandle, filepath.Base(target), strongAccess, 0)
	_ = windows.CloseHandle(parentHandle)
	if oldErr == nil {
		_ = windows.CloseHandle(oldHandle)
		t.Fatalf("fixture unexpectedly allows the strong repair access mask with FILE_WRITE_DATA and DELETE")
	}

	report, err := RepairStateFileDACL(target)
	if err == nil {
		t.Fatalf("RepairStateFileDACL unexpectedly repaired WRITE_DAC-only stale DACL (report=%+v)", report)
	}
	if !strings.Contains(err.Error(), "strong writer-excluding open") {
		t.Fatalf("refusal message = %q, want strong-open context", err.Error())
	}
	if !strings.Contains(err.Error(), "icacls") || !strings.Contains(err.Error(), StateFileDACLRunbookTitle) {
		t.Fatalf("refusal message = %q, want icacls runbook pointer", err.Error())
	}
	if report.Status != StateFileDACLRepairStatusRefused {
		t.Fatalf("repair status = %q, want refused (report=%+v)", report.Status, report)
	}
	if verifyErr := verifyWriteBroadenedDACLStillPresent(target); verifyErr != nil {
		t.Fatalf("WRITE_DAC-only refusal changed the stale DACL: %v", verifyErr)
	}
}

func TestRepairStateFileDACL_WindowsReportsAllRemovedSIDs(t *testing.T) {
	stateDir := isolateStateDir(t)
	t.Setenv(RequireSingleUserHomeEnv, "1")

	target := filepath.Join(stateDir, "workspaces.yaml")
	if err := os.WriteFile(target, []byte("version: 1\nworkspaces: []\n"), 0o600); err != nil {
		t.Fatalf("write stale registry: %v", err)
	}
	setCurrentUserOwnerForTest(t, target, false)
	applyFileDACLWithAuthUsersAndEveryoneWriteACEs(t, target)

	report, err := RepairStateFileDACL(target)
	if err != nil {
		t.Fatalf("RepairStateFileDACL: %v", err)
	}
	if report.Status != StateFileDACLRepairStatusRepaired {
		t.Fatalf("repair status = %q, want %q (report=%+v)", report.Status, StateFileDACLRepairStatusRepaired, report)
	}
	for _, want := range []string{"S-1-5-11", "S-1-1-0"} {
		if !containsRepairSID(report.RemovedSIDs, want) {
			t.Fatalf("removed SIDs = %v, want %s", report.RemovedSIDs, want)
		}
	}

	assertWindowsFileDACLAllowlist(t, target)
}

func TestRepairStateFileDACL_WindowsForeignOwnerPredicateAndIntegration(t *testing.T) {
	stateDir := isolateStateDir(t)
	target := filepath.Join(stateDir, "foreign-owner.yaml")
	if err := os.WriteFile(target, []byte("x"), 0o600); err != nil {
		t.Fatalf("write target: %v", err)
	}
	setCurrentUserOwnerForTest(t, target, false)
	applyAllowlistOnlyDACL(t, target)

	h := openWindowsFileForDACLTest(t, target, windows.READ_CONTROL|windows.WRITE_OWNER)
	defer func() {
		if h != windows.InvalidHandle {
			_ = windows.CloseHandle(h)
		}
	}()
	owned, err := stateFileOwnerIsCurrentUser(h)
	if err != nil {
		t.Fatalf("stateFileOwnerIsCurrentUser current-owned file: %v", err)
	}
	if !owned {
		t.Fatalf("stateFileOwnerIsCurrentUser returned false for current-user-owned test file")
	}

	foreignOwner, err := windows.StringToSid("S-1-5-11") // Authenticated Users
	if err != nil {
		t.Fatalf("Authenticated Users SID: %v", err)
	}
	setOwner := func(sid *windows.SID) error {
		return windows.SetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION, sid, nil, nil, nil)
	}
	err = setOwner(foreignOwner)
	if errors.Is(err, windows.ERROR_INVALID_OWNER) {
		t.Logf("Authenticated Users cannot own the fixture with this token: %v", err)
		foreignOwner = foreignOwnerGroupForTest(t)
		err = setOwner(foreignOwner)
	}
	if err != nil {
		t.Fatalf("set foreign fixture owner %s: %v", sidString(foreignOwner), err)
	}

	sd, err := windows.GetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		t.Fatalf("read foreign fixture owner: %v", err)
	}
	owner, _, err := sd.Owner()
	if err != nil {
		t.Fatalf("get foreign fixture owner SID: %v", err)
	}
	if owner == nil || !owner.Equals(foreignOwner) {
		t.Fatalf("fixture owner = %s, want %s", sidString(owner), sidString(foreignOwner))
	}
	owned, err = stateFileOwnerIsCurrentUser(h)
	if err != nil {
		t.Fatalf("stateFileOwnerIsCurrentUser foreign-owned file: %v", err)
	}
	if owned {
		t.Fatal("stateFileOwnerIsCurrentUser returned true for a foreign-owned file")
	}
	if err := windows.CloseHandle(h); err != nil {
		t.Fatalf("close setup handle before repair: %v", err)
	}
	h = windows.InvalidHandle

	report, err := RepairStateFileDACL(target)
	if err == nil {
		t.Fatalf("RepairStateFileDACL unexpectedly repaired a foreign-owned file (report=%+v)", report)
	}
	if !errors.Is(err, ErrWrongOwner) {
		t.Fatalf("err = %v, want ErrWrongOwner", err)
	}
	if report.Status != StateFileDACLRepairStatusRefused {
		t.Fatalf("status = %q, want refused", report.Status)
	}
}

func foreignOwnerGroupForTest(t *testing.T) *windows.SID {
	t.Helper()
	current, err := currentUserSID()
	if err != nil {
		t.Fatalf("current fixture user SID: %v", err)
	}
	groups, err := windows.GetCurrentProcessToken().GetTokenGroups()
	if err != nil {
		t.Fatalf("read fixture token groups: %v", err)
	}
	const required = windows.SE_GROUP_ENABLED | windows.SE_GROUP_OWNER
	for _, group := range groups.AllGroups() {
		if group.Attributes&required == required && group.Attributes&windows.SE_GROUP_USE_FOR_DENY_ONLY == 0 &&
			group.Sid != nil && !group.Sid.Equals(current) {
			return group.Sid
		}
	}
	t.Skip("current token has no enabled foreign group eligible to own the fixture")
	return nil
}

func assertWindowsFileDACLAllowlist(t *testing.T, target string) {
	t.Helper()
	h := openWindowsFileForDACLTest(t, target, windows.READ_CONTROL)
	defer windows.CloseHandle(h)
	if err := verifyWindowsDACLFromHandle(h); err != nil {
		t.Fatalf("verifyWindowsDACLFromHandle(%s): %v", target, err)
	}
}

func verifyWriteBroadenedDACLStillPresent(target string) error {
	pathW, err := windows.UTF16PtrFromString(target)
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(
		pathW,
		windows.READ_CONTROL,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_ATTRIBUTE_NORMAL,
		0,
	)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	if err := verifyWindowsDACLFromHandleWriteOrAdmin(h); !errors.Is(err, ErrDaclOutsideAllowlist) {
		return err
	}
	return nil
}

func openWindowsFileForDACLTest(t *testing.T, target string, access uint32) windows.Handle {
	t.Helper()
	pathW, err := windows.UTF16PtrFromString(target)
	if err != nil {
		t.Fatalf("UTF16PtrFromString: %v", err)
	}
	h, err := windows.CreateFile(
		pathW,
		access,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_ATTRIBUTE_NORMAL,
		0,
	)
	if err != nil {
		t.Fatalf("CreateFile(%s): %v", target, err)
	}
	return h
}

func openWindowsFileForShareConflictTest(t *testing.T, target string) windows.Handle {
	t.Helper()
	pathW, err := windows.UTF16PtrFromString(target)
	if err != nil {
		t.Fatalf("UTF16PtrFromString: %v", err)
	}
	h, err := windows.CreateFile(
		pathW,
		windows.GENERIC_WRITE,
		windows.FILE_SHARE_WRITE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_ATTRIBUTE_NORMAL,
		0,
	)
	if err != nil {
		t.Fatalf("CreateFile share-conflict fixture: %v", err)
	}
	return h
}

func applyFileDACLWithAuthUsersAndEveryoneWriteACEs(t *testing.T, target string) {
	t.Helper()
	currentSID, err := currentUserSID()
	if err != nil {
		t.Fatalf("currentUserSID: %v", err)
	}
	authUsersSID, err := windows.StringToSid("S-1-5-11")
	if err != nil {
		t.Fatalf("Authenticated Users sid: %v", err)
	}
	everyoneSID, err := windows.StringToSid("S-1-1-0")
	if err != nil {
		t.Fatalf("Everyone sid: %v", err)
	}

	entries := []windows.EXPLICIT_ACCESS{
		explicitAccessAllow(currentSID, windows.TRUSTEE_IS_USER, windows.GENERIC_ALL),
		explicitAccessAllow(authUsersSID, windows.TRUSTEE_IS_WELL_KNOWN_GROUP, windows.GENERIC_WRITE),
		explicitAccessAllow(everyoneSID, windows.TRUSTEE_IS_WELL_KNOWN_GROUP, windows.GENERIC_READ),
	}
	applyProtectedDACLFromEntries(t, target, entries)
}

func applyRepairableCurrentUserWriteDACOnlyDACL(t *testing.T, target string) {
	t.Helper()
	currentSID, err := currentUserSID()
	if err != nil {
		t.Fatalf("currentUserSID: %v", err)
	}
	authUsersSID, err := windows.StringToSid("S-1-5-11")
	if err != nil {
		t.Fatalf("Authenticated Users sid: %v", err)
	}

	entries := []windows.EXPLICIT_ACCESS{
		explicitAccessAllow(currentSID, windows.TRUSTEE_IS_USER, windows.WRITE_DAC|windows.READ_CONTROL|windows.FILE_READ_ATTRIBUTES),
		explicitAccessAllow(authUsersSID, windows.TRUSTEE_IS_WELL_KNOWN_GROUP, windows.GENERIC_READ),
	}
	applyProtectedDACLFromEntries(t, target, entries)
}

func containsRepairSID(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}
