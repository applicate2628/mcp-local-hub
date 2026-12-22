//go:build windows

package api

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"

	"mcp-local-hub/internal/binaryadmission"
)

func TestRuntimeProductSelectionDuringUpgrade(t *testing.T) {
	_, entry, files := weeklyInstalledFixture(t)
	bundle := filepath.Join(filepath.Dir(entry), "mcphub-product")
	product := filepath.Join(bundle, "mcphub.exe")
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
		{"malformed image", filepath.Join(bundle, "windows-product-identity.json"), binaryadmission.WindowsPEFormatErrorID},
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
	weeklyInstalledOriginalsReleased(t, files)
}
