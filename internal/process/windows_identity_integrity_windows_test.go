//go:build windows

package process

import (
	"errors"
	"testing"

	"golang.org/x/sys/windows"
)

func TestQueryWindowsIdentityIntegrityRIDCurrentProcess(t *testing.T) {
	if _, err := QueryWindowsIdentityIntegrityRID(windows.GetCurrentProcessToken()); err != nil {
		t.Fatalf("query current process token integrity RID: %v", err)
	}
	if rid, err := QueryWindowsIdentityIntegrityRID(0); rid != 0 || !errors.Is(err, windows.ERROR_INVALID_HANDLE) {
		t.Fatalf("invalid token returned RID %d and error %v, want ERROR_INVALID_HANDLE", rid, err)
	}
}

func TestWindowsIntegrityRIDFromSIDText(t *testing.T) {
	for _, tt := range []struct {
		text string
		want uint32
	}{
		{"S-1-16-0", 0},
		{"S-1-16-8448", 8448},
		{"S-1-16-4294967295", 4294967295},
	} {
		if rid, err := windowsIntegrityRIDFromSIDText(tt.text); err != nil || rid != tt.want {
			t.Errorf("integrity RID from %q = %d, %v, want %d", tt.text, rid, err, tt.want)
		}
	}
	for _, text := range []string{"", "S-1-5-8192", "S-2-16-8192", "S-1-16-", "S-1-16-1-8192", "S-1-16-08192", "S-1-16-4294967296"} {
		if rid, err := windowsIntegrityRIDFromSIDText(text); err == nil || rid != 0 {
			t.Errorf("invalid integrity SID %q returned RID %d, error %v", text, rid, err)
		}
	}
}
