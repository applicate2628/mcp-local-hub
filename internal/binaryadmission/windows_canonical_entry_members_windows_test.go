package binaryadmission

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
