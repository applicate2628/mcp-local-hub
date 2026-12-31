package api

import (
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestProjectBindingWindowsSelectorIncludesCreationTimeOfHeldObject(t *testing.T) {
	root := projectBindingFixtureDir(t, filepath.Join(t.TempDir(), "project"))
	initial := projectBindingFixtureSelector(t, root)
	path, err := windows.UTF16PtrFromString(root)
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(path, windows.FILE_READ_ATTRIBUTES|windows.FILE_WRITE_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := windows.CloseHandle(h); err != nil {
			t.Error(err)
		}
	})
	initialID, err := queryConfigParentDirectoryIdentity(h)
	if err != nil {
		t.Fatal(err)
	}
	initialIdentity, err := projectBindingDirectoryIdentityFromHandle(h)
	if err != nil {
		t.Fatal(err)
	}
	if fromHandle, err := projectBindingSelectorForIdentity(root, initialIdentity); err != nil || fromHandle != initial {
		t.Fatalf("selector for held directory %q, want %q (err=%v)", fromHandle, initial, err)
	}

	// Change only creation time, keeping the same handle and full file ID.
	var metadata windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &metadata); err != nil {
		t.Fatal(err)
	}
	changed := windows.NsecToFiletime(metadata.CreationTime.Nanoseconds() - int64(24*time.Hour))
	if err := windows.SetFileTime(h, &changed, nil, nil); err != nil {
		t.Fatal(err)
	}
	if currentID, err := queryConfigParentDirectoryIdentity(h); err != nil || currentID != initialID {
		t.Fatalf("test changed native ID: current=%+v initial=%+v err=%v", currentID, initialID, err)
	}
	if current := projectBindingFixtureSelector(t, root); current == initial {
		t.Fatal("changed creation time with the same file ID kept the original selector")
	}
}
