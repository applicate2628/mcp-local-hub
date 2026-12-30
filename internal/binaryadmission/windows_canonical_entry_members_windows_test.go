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

func TestCanonicalEntryMemberDirectoryDisposalWithPublicationLender(t *testing.T) {
	for _, name := range []string{"empty", "nonempty"} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			base := t.TempDir()
			c := newCanonicalEntryMembersV2()
			t.Cleanup(func() {
				if err := c.close(); err != nil {
					t.Error(err)
				}
				for _, owner := range c.directoryOwners() {
					if err := owner.Close(); err != nil {
						t.Error(err)
					}
				}
			})
			var err error
			c.parent, err = c.root.openAbsolute(base, true)
			if err != nil {
				t.Fatal(err)
			}
			owner, err := c.directory(ctx, "runtime", true, nil)
			if err != nil {
				t.Fatal(err)
			}
			original := owner.directory
			if owner.borrowers != 1 {
				t.Fatalf("publication lender must have one outstanding borrower, got %d", owner.borrowers)
			}
			// A second reader can keep denying DELETE sharing only when the
			// published directory handle itself did not request DELETE.
			reader, err := canonicalEntryOpenNative(windows.Handle(c.parent.file.Fd()), "runtime", true,
				windows.FILE_LIST_DIRECTORY, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, windows.FILE_OPEN)
			if err != nil {
				t.Fatalf("publication requested DELETE access: %v", err)
			}
			if err := windows.CloseHandle(reader); err != nil {
				t.Fatal(err)
			}
			publication, err := canonicalEntryOpenNative(windows.Handle(c.parent.file.Fd()), "runtime", true,
				windows.DELETE, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, windows.FILE_OPEN)
			if !errors.Is(err, windows.STATUS_SHARING_VIOLATION) || publication != 0 {
				if publication != 0 {
					err = errors.Join(err, windows.CloseHandle(publication))
				}
				t.Fatalf("publication lost its delete-sharing guard: %v", err)
			}
			refused, err := owner.DisposeOriginalIfEmpty(ctx)
			if err == nil || refused.Attempted || refused.Applied || !refused.OriginalOwnerPending || owner.directory != original || original.file == nil {
				t.Fatalf("borrowed original was not preserved before native effect: %+v, %v", refused, err)
			}
			if err := c.close(); err != nil {
				t.Fatal(err)
			}
			child := filepath.Join(original.path, "preserve.txt")
			const data = "synthetic directory member"
			if name == "nonempty" {
				if err := os.WriteFile(child, []byte(data), 0600); err != nil {
					t.Fatal(err)
				}
			}
			result, err := owner.DisposeOriginalIfEmpty(ctx)
			if owner.directory != original || original.file != nil || owner.ready {
				t.Fatal("publication handle consumption must retain an unavailable indexed directory")
			}
			if name == "empty" {
				if err != nil || !result.Attempted || !result.Applied || !result.Readback || result.OriginalOwnerPending {
					t.Fatalf("unpublished exact original was not disposed: %+v, %v", result, err)
				}
				if _, err := os.Lstat(original.path); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("removed original name remains: %v", err)
				}
				return
			}
			if !errors.Is(err, windows.STATUS_DIRECTORY_NOT_EMPTY) || !result.Attempted || result.Applied || result.Readback || !result.OriginalOwnerPending || result.CloseError != nil {
				t.Fatalf("native nonempty refusal or pending ownership lost: %+v, %v", result, err)
			}
			if _, err := owner.SnapshotForEntryMembersV2(); err == nil {
				t.Fatal("consumed publication pin still yields ready evidence")
			}
			if got, err := os.ReadFile(child); err != nil || string(got) != data {
				t.Fatalf("nonempty refusal changed the original child: %q, %v", got, err)
			}
			if err := owner.Close(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestCanonicalEntryMemberDirectoryDisposalRejectsHandoffSubstitution(t *testing.T) {
	base := t.TempDir()
	root := &WindowsCanonicalEntrySetV1{}
	t.Cleanup(func() {
		if err := root.Close(); err != nil {
			t.Error(err)
		}
	})
	parent, err := root.openAbsolute(base, true)
	if err != nil {
		t.Fatal(err)
	}
	parentHandle := windows.Handle(parent.file.Fd())
	const leaf = "runtime"
	const denyDelete = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE
	name, moved := filepath.Join(base, leaf), filepath.Join(base, "retained-original")
	if err := os.Mkdir(name, 0700); err != nil {
		t.Fatal(err)
	}
	publication, err := canonicalEntryOpenNative(parentHandle, leaf, true, windows.FILE_TRAVERSE|windows.FILE_LIST_DIRECTORY, denyDelete, windows.FILE_OPEN)
	if err != nil {
		t.Fatal(err)
	}
	original, err := root.retain(publication, name, true)
	if err != nil {
		t.Fatal(err)
	}
	expected, err := canonicalPayloadDirectoryIdentity(original)
	if err != nil {
		t.Fatal(err)
	}
	bridge, closeErr, err := openExactMemberDirectory(parentHandle, leaf, 0, denyDelete|windows.FILE_SHARE_DELETE, expected)
	if err := errors.Join(closeErr, err); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := windows.CloseHandle(bridge); err != nil {
			t.Error(err)
		}
	})
	if err := canonicalEntryCloseOriginalMember(root, original); err != nil {
		t.Fatal(err)
	}
	// Deterministically substitute the name in the interval in which only
	// the original object's metadata bridge remains open.
	if err := os.Rename(name, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(name, 0700); err != nil {
		t.Fatal(err)
	}
	foreign, err := os.Stat(name)
	if err != nil {
		t.Fatal(err)
	}
	operation, closeErr, err := openExactMemberDirectory(parentHandle, leaf, windows.DELETE, denyDelete, expected)
	if operation != 0 {
		closeErr = errors.Join(closeErr, windows.CloseHandle(operation))
	}
	if operation != 0 || closeErr != nil || err == nil || !strings.Contains(err.Error(), "no longer selects its created object") {
		t.Fatalf("foreign operation handle was not refused by identity: %v, close: %v", err, closeErr)
	}
	if actual, err := canonicalPayloadDirectoryHandleIdentity(bridge); err != nil || actual != expected {
		t.Fatalf("bridge lost the original directory identity: %+v, %v", actual, err)
	}
	if after, err := os.Stat(name); err != nil || !os.SameFile(foreign, after) {
		t.Fatalf("foreign directory changed during handoff refusal: %v", err)
	}
	if original, err := os.Stat(moved); err != nil || !original.IsDir() {
		t.Fatalf("original directory was lost during handoff refusal: %v", err)
	}
}

func TestCanonicalEntryMovedMemberRejectsCreationTimeDrift(t *testing.T) {
	ctx := context.Background()
	base := t.TempDir()
	bank := newCanonicalEntryMembersV2()
	t.Cleanup(func() {
		if err := bank.close(); err != nil {
			t.Error(err)
		}
	})
	var err error
	bank.parent, err = bank.root.openAbsolute(base, true)
	if err != nil {
		t.Fatal(err)
	}
	const source = "unpublished.bin"
	const final = "runtime.bin"
	if err := os.WriteFile(filepath.Join(base, source), []byte("synthetic stage bytes"), 0600); err != nil {
		t.Fatal(err)
	}
	// Allow metadata mutation on this fixture handle to simulate creation
	// time drift in the interval between native rename and V2 readback.
	member, absent, err := bank.openMemberWithAccess(ctx, final, source,
		windows.FILE_READ_DATA|windows.DELETE|windows.FILE_WRITE_ATTRIBUTES, nil)
	if err != nil || absent != nil {
		t.Fatalf("fixture stage could not be held: %v", err)
	}
	before := member.evidence
	result, err := canonicalEntryMoveOriginal(ctx, bank.root, bank.parent, member.original, final, final, before.File.SHA256)
	if err != nil || !result.Applied || !result.Readback {
		t.Fatalf("fixture native rename did not apply: %+v, %v", result, err)
	}
	if accepted, err := bank.receiveMovedMember(final, final, member); err != nil || accepted.File.Path != final || accepted.NativeIdentity != before.NativeIdentity {
		t.Fatalf("normal readback failed: %v", err)
	}
	changedTime := before.NativeIdentity.CreationTime ^ (1 << 28)
	stamp := windows.Filetime{LowDateTime: uint32(changedTime), HighDateTime: uint32(changedTime >> 32)}
	if err := windows.SetFileTime(windows.Handle(member.original.file.Fd()), &stamp, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := bank.receiveMovedMember(final, final, member); err == nil || !strings.Contains(err.Error(), "readback differs") {
		t.Fatalf("unexpected creation time did not hold V2 readback: %v", err)
	}
	if member.evidence != before {
		t.Fatal("refused readback changed held pre-move evidence")
	}
}
