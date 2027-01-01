//go:build windows

package api

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"

	"mcp-local-hub/internal/binaryadmission"
)

func TestRuntimeProductSelectionDuringUpgrade(t *testing.T) {
	fixture := os.Getenv("MCPHUB_V2_TXN_FIXTURE")
	if fixture == "" {
		t.Skip("requires separately retained private V4 transaction fixture")
	}
	snapshotBytes, err := os.ReadFile(fixture)
	if err != nil {
		t.Fatal(err)
	}
	if binaryadmission.RuntimeDigest(snapshotBytes) != os.Getenv("MCPHUB_V2_TXN_FIXTURE_SHA256") {
		t.Fatal("retained fixture snapshot differs from its supplied digest")
	}
	var snapshot binaryadmission.WindowsCanonicalEntrySetSnapshotV2
	if err := json.Unmarshal(snapshotBytes, &snapshot); err != nil {
		t.Fatal(err)
	}
	private := t.TempDir()
	files := map[string]string{}
	for relative, digest := range map[string]string{
		snapshot.CanonicalEntryRelativePath: snapshot.CanonicalEntry.SHA256,
		snapshot.ProductRelativePath:        snapshot.Product.SHA256,
		snapshot.IdentityRelativePath:       snapshot.Identity.SHA256,
	} {
		if !filepath.IsLocal(relative) {
			t.Fatal("fixture member escaped its cohort")
		}
		source := filepath.Join(filepath.Dir(fixture), "cohort", relative)
		wanted, err := os.ReadFile(source)
		if err != nil || binaryadmission.RuntimeDigest(wanted) != digest {
			t.Fatalf("fixture member differs from admitted bytes: %v", err)
		}
		target := filepath.Join(private, relative)
		if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, wanted, 0600); err != nil {
			t.Fatal(err)
		}
		files[target] = digest
	}
	entry := filepath.Join(private, snapshot.CanonicalEntryRelativePath)
	product := filepath.Join(private, snapshot.ProductRelativePath)
	identity := filepath.Join(private, snapshot.IdentityRelativePath)
	raw, err := os.ReadFile(product)
	if err != nil {
		t.Fatal(err)
	}
	// A distinct, valid invoking image must never mask an owner refusal.
	invoking := filepath.Join(t.TempDir(), "mcphub.exe")
	if err := os.WriteFile(invoking, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if err := admitRuntimeMcphubImage(invoking); err != nil {
		t.Fatal(err)
	}
	selectOwner := func(path string) (string, error) {
		owner := &SupervisorRecoveryStatusV1{Server: SupervisorProcessIdentityV1{ImagePath: path}}
		return selectRuntimeMcphubImage(invoking, owner, admitRuntimeMcphubImage)
	}
	hold := func(t *testing.T, share uint32) {
		t.Helper()
		name, err := windows.UTF16PtrFromString(product)
		if err != nil {
			t.Fatal(err)
		}
		h, err := windows.CreateFile(name, windows.GENERIC_READ|windows.DELETE, share,
			nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := windows.CloseHandle(h); err != nil {
				t.Error(err)
			}
		})
	}

	t.Run("retained delete", func(t *testing.T) {
		hold(t, windows.FILE_SHARE_READ)
		assertBlocked := func() {
			t.Helper()
			f, err := os.Open(product)
			if f != nil {
				if err := f.Close(); err != nil {
					t.Error(err)
				}
			}
			if !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
				t.Fatalf("ordinary Product open lost the sharing conflict: %v", err)
			}
		}
		assertBlocked()
		got, err := selectOwner(product)
		assertBlocked()
		if err != nil || got != product {
			t.Fatalf("retained runtime Product selection: got %q, error %v", got, err)
		}
	})
	t.Run("read denied", func(t *testing.T) {
		hold(t, 0)
		if got, err := selectOwner(product); got != "" || !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
			t.Fatalf("exclusive owner refusal: got %q, error %v", got, err)
		}
	})
	for _, tc := range []struct{ name, path, id string }{
		{"malformed image", identity, binaryadmission.WindowsPEFormatErrorID},
		{"launcher in Product role", entry, binaryadmission.WindowsPESubsystemErrorID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := selectOwner(tc.path)
			var refusal *binaryadmission.Error
			var ioErr *os.PathError
			if got != "" || !errors.As(err, &refusal) || refusal.ID != tc.id || refusal.Path != tc.path || errors.As(err, &ioErr) {
				t.Fatalf("owner image refusal: got %q, error %v", got, err)
			}
		})
	}
	for path, digest := range files {
		body, err := os.ReadFile(path)
		if err != nil || binaryadmission.RuntimeDigest(body) != digest {
			t.Fatalf("fixture original changed: %s: %v", path, err)
		}
		f, err := os.OpenFile(path, os.O_WRONLY, 0)
		if err != nil {
			t.Fatalf("fixture original still held after settlement: %s: %v", path, err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
