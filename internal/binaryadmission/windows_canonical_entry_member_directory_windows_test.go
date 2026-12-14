//go:build windows

package binaryadmission

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestCanonicalMemberDirectoryBorrowOriginals(t *testing.T) {
	for _, name := range []string{"member custody", "equivalent parent handle", "different parent object", "parent creation evidence", "canceled"} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			root := t.TempDir()
			directory := filepath.Join(root, "bundle", "nested")
			if err := os.MkdirAll(directory, 0700); err != nil {
				t.Fatal(err)
			}
			body := []byte("original member")
			for _, leaf := range []string{"first", "second"} {
				if err := os.WriteFile(filepath.Join(directory, leaf), body, 0600); err != nil {
					t.Fatal(err)
				}
			}
			bank := newCanonicalEntryMembersV2()
			closeOwners := func() error {
				err := bank.close()
				for _, owner := range bank.directoryOwners() {
					err = errors.Join(err, owner.Close())
				}
				return err
			}
			t.Cleanup(func() {
				if err := closeOwners(); err != nil {
					t.Error(err)
				}
			})
			var err error
			bank.parent, err = bank.root.openAbsolute(root, true)
			if err != nil {
				t.Fatal(err)
			}
			first, absent, err := bank.openMember(ctx, "bundle/nested/first", "bundle/nested/first")
			if err != nil || absent != nil || first == nil {
				t.Fatalf("receive original first member: absent=%+v error=%v", absent, err)
			}
			d := bank.directories.owners["bundle"]
			if d == nil || d.memberSnapshot == nil {
				t.Fatal("original parent directory was not retained")
			}
			switch name {
			case "member custody":
				second, absent, err := bank.openMember(ctx, "bundle/nested/second", "bundle/nested/second")
				if err != nil || absent != nil || second == nil {
					t.Fatalf("receive sibling member: absent=%+v error=%v", absent, err)
				}
				parent, err := canonicalPayloadDirectoryIdentity(bank.directories.owners["bundle/nested"].directory)
				if err != nil {
					t.Fatal(err)
				}
				for _, member := range []*canonicalEntryOwnedMemberV2{first, second} {
					if member.evidence.File.SHA256 != RuntimeDigest(body) || member.evidence.Size != int64(len(body)) || member.evidence.ParentIdentity != parent {
						t.Fatalf("member lost its original bytes, extent, or parent: %+v", member.evidence)
					}
				}
				if first.evidence.NativeIdentity == second.evidence.NativeIdentity {
					t.Fatal("distinct equal-byte members shared one native identity")
				}
				if err := d.Close(); err == nil {
					t.Fatal("directory close ignored the member bank's retained borrow")
				}
				bundle := filepath.Join(root, "bundle")
				if err := os.Rename(bundle, bundle+".moved"); err == nil {
					t.Fatal("retained directory allowed its original name to move")
				}
				if err := closeOwners(); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(bundle, bundle+".moved"); err != nil {
					t.Fatalf("original handles remained after borrowers settled: %v", err)
				}
			case "equivalent parent handle":
				alias, err := bank.root.openAbsolute(root, true)
				if err != nil {
					t.Fatal(err)
				}
				got, matched, err := canonicalEntryBorrowMemberDirectoryReadV2(ctx, bank.root, alias, "bundle", nil)
				if err != nil || !matched || got != d.directory {
					t.Fatalf("independent handle to the original parent was refused: %v", err)
				}
			case "different parent object":
				foreignPath := filepath.Join(root, "foreign-parent")
				if err := os.Mkdir(foreignPath, 0700); err != nil {
					t.Fatal(err)
				}
				foreign, err := bank.root.openAbsolute(foreignPath, true)
				if err != nil {
					t.Fatal(err)
				}
				other := *foreign
				other.path = root // A matching display path cannot replace native identity.
				if _, matched, err := canonicalEntryBorrowMemberDirectoryReadV2(ctx, bank.root, &other, "bundle", nil); err == nil || matched {
					t.Fatal("different native parent borrowed the original directory", err)
				}
				original := bank.parent
				bank.parent = &other
				member, absent, err := bank.openMember(ctx, "bundle/nested/second", "bundle/nested/second")
				bank.parent = original
				if err == nil || member != nil || absent != nil {
					t.Fatal("member traversal accepted a different native root parent", err)
				}
			case "parent creation evidence":
				original := d.memberSnapshot.ParentIdentity
				d.memberSnapshot.ParentIdentity.CreationTime ^= 1
				_, matched, err := canonicalEntryBorrowMemberDirectoryReadV2(ctx, bank.root, d.parent, "bundle", nil)
				d.memberSnapshot.ParentIdentity = original
				if err == nil || matched {
					t.Fatal("the exact retained parent pointer bypassed creation identity", err)
				}
			case "canceled":
				canceled, cancel := context.WithCancel(ctx)
				cancel()
				if _, matched, err := canonicalEntryBorrowMemberDirectoryReadV2(canceled, bank.root, d.parent, "bundle", nil); !errors.Is(err, context.Canceled) || matched {
					t.Fatal("retained parent borrow ignored cancellation", err)
				}
			}
		})
	}
}
