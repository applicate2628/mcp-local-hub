package binaryadmission

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func TestCanonicalEntryMemberDirectoryBorrowBindsWalkParent(t *testing.T) {
	ctx := context.Background()
	base := t.TempDir()
	foreignPath := t.TempDir()
	if err := os.Mkdir(filepath.Join(base, "child"), 0700); err != nil {
		t.Fatal(err)
	}

	c := newCanonicalEntryMembersV2()
	t.Cleanup(func() {
		if err := c.close(); err != nil {
			t.Error(err)
		}
		for _, d := range c.directoryOwners() {
			if err := d.Close(); err != nil {
				t.Error(err)
			}
		}
	})

	var err error
	c.parent, err = c.root.openAbsolute(base, true)
	if err != nil {
		t.Fatal(err)
	}
	issued, err := c.directoryRead(ctx, "child", false, nil, nil, c.parent)
	if err != nil {
		t.Fatal(err)
	}

	// Matching bookkeeping paths cannot turn a different retained directory
	// into the walk's actual original parent.
	foreign, err := c.root.openAbsolute(foreignPath, true)
	if err != nil {
		t.Fatal(err)
	}
	alias := *foreign
	alias.path = c.parent.path
	_, err = c.directoryRead(ctx, "child", false, nil, nil, &alias)
	if err == nil || !strings.Contains(err.Error(), "member directory original parent changed") {
		t.Fatalf("different walk parent was not refused: %v", err)
	}
	current, err := c.directoryRead(ctx, "child", false, nil, nil, c.parent)
	if err != nil || current != issued {
		t.Fatalf("original directory no longer resolves: %v", err)
	}
}

func TestCanonicalEntryMemberVerifyParentsRefreshAndFence(t *testing.T) {
	base := t.TempDir()
	pathHandle, err := os.Open(base)
	if err != nil {
		t.Fatal(err)
	}
	var primary, filesystem [windows.MAX_PATH]uint16
	handle := windows.Handle(pathHandle.Fd())
	size, queryErr := windows.GetFinalPathNameByHandle(handle, &primary[0], uint32(len(primary)), 0)
	volumeErr := windows.GetVolumeInformationByHandle(handle, nil, 0, nil, nil, nil, &filesystem[0], uint32(len(filesystem)))
	if err := errors.Join(queryErr, volumeErr, pathHandle.Close()); err != nil || size == 0 || size >= uint32(len(primary)) {
		t.Fatalf("resolve fixture primary path: %d, %v", size, err)
	}
	if name := windows.UTF16ToString(filesystem[:]); name != "NTFS" {
		t.Skipf("qualified prefix verification requires NTFS, fixture is on %q", name)
	}
	dosPrefix := `\\?\`
	base = strings.TrimPrefix(windows.UTF16ToString(primary[:size]), dosPrefix)
	if err := os.MkdirAll(filepath.Join(base, "runtime", "lib"), 0700); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	c := newCanonicalEntryMembersV2()
	t.Cleanup(func() {
		if err := c.close(); err != nil {
			t.Error(err)
		}
		for _, directory := range c.directoryOwners() {
			if err := directory.Close(); err != nil {
				t.Error(err)
			}
		}
	})
	c.parent, err = c.root.openAbsolute(base, true)
	if err != nil {
		t.Fatal(err)
	}

	c.keys = []string{"runtime/lib/a", "runtime/lib/b"}
	c.root.memberFinalPaths = c.keys
	for _, key := range c.keys {
		if err := os.WriteFile(filepath.Join(base, filepath.FromSlash(key)), []byte(key), 0600); err != nil {
			t.Fatal(err)
		}
		_, absent, err := c.openMember(ctx, key, key)
		if err != nil || absent != nil {
			t.Fatalf("acquire %s: %v %v", key, absent, err)
		}
	}
	c.ready = true
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.verify(ctx); err != nil {
		t.Fatal(err)
	}

	parents := planCanonicalEntryClosePriorParentsV2(c.root, c.parent)
	if parents == nil {
		t.Fatal("local primary directory did not qualify")
	}
	parent, leaf, err := parents.finalParent(c.keys[0])
	if err != nil || parent == nil || leaf != "a" || len(parents.byPath) != 2 {
		t.Fatalf("observe exact prefix: %v, %q, %v", parent, leaf, err)
	}
	if err := parents.verifyBindings(ctx); err != nil {
		t.Fatal(err)
	}

	h, err := canonicalEntryOpenNative(windows.Handle(c.parent.file.Fd()), "runtime", true,
		windows.FILE_WRITE_ATTRIBUTES, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, windows.FILE_OPEN)
	if err != nil {
		t.Fatal(err)
	}
	var information windows.ByHandleFileInformation
	infoErr := windows.GetFileInformationByHandle(h, &information)
	var writeErr error
	if infoErr == nil {
		creation := information.CreationTime
		creation.LowDateTime ^= 1 << 28
		writeErr = windows.SetFileTime(h, &creation, nil, nil)
	}
	if err := errors.Join(infoErr, writeErr, windows.CloseHandle(h)); err != nil {
		t.Fatal(err)
	}

	if _, _, err := parents.finalParent(c.keys[1]); err == nil {
		t.Fatal("reused prefix accepted changed ancestor metadata")
	}
	if err := parents.verifyBindings(ctx); err == nil {
		t.Fatal("final rooted binding check accepted changed ancestor metadata")
	}
	if err := c.verify(ctx); err == nil {
		t.Fatal("a later verification accepted changed ancestor metadata")
	}
}
