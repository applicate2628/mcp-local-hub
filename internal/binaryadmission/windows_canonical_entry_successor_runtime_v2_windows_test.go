//go:build windows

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

type runtimeProcessProofSource struct {
	WindowsCanonicalRecoverySourceV2
	validations int
	err         error
}

func (s *runtimeProcessProofSource) ValidateOriginalRecovery(ctx context.Context) error {
	s.validations++
	return errors.Join(ctx.Err(), s.err)
}

func openRuntimeProcessProofFixture(t *testing.T, image string) (*WindowsCanonicalEntryRuntimeV1, *runtimeProcessProofSource) {
	t.Helper()
	name := filepath.Base(image)
	prior := &WindowsCanonicalEntryPriorSetV2{original: newCanonicalEntryMembersV2(), runtimeMember: name}
	t.Cleanup(func() {
		if err := prior.Close(); err != nil {
			t.Error(err)
		}
	})
	bank := &prior.original
	var err error
	bank.parent, err = bank.root.openAbsolute(filepath.Dir(image), true)
	if err != nil {
		t.Fatal(err)
	}
	if member, absence, err := bank.openMember(t.Context(), name, name); err != nil || absence != nil || member == nil {
		t.Fatalf("retain native Product fixture: member=%v absence=%v err=%v", member != nil, absence != nil, err)
	}
	bank.keys = []string{name}
	bank.ready = true
	source := &runtimeProcessProofSource{}
	bank.source = source
	return &WindowsCanonicalEntryRuntimeV1{owner: prior}, source
}

func TestOriginalPriorV2ProcessProofReceivesNativeBankOncePerObservation(t *testing.T) {
	image, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	var current windows.Handle
	if err := windows.DuplicateHandle(windows.CurrentProcess(), windows.CurrentProcess(), windows.CurrentProcess(),
		&current, windows.PROCESS_QUERY_LIMITED_INFORMATION, false, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := windows.CloseHandle(current); err != nil {
			t.Error(err)
		}
	})

	body, err := os.ReadFile(image)
	if err != nil {
		t.Fatal(err)
	}
	otherImage := filepath.Join(t.TempDir(), filepath.Base(image))
	if err := os.WriteFile(otherImage, body, 0600); err != nil {
		t.Fatal(err)
	}

	runtime, source := openRuntimeProcessProofFixture(t, image)
	if err := runtime.VerifyOriginalProductProcessHandleContext(t.Context(), uintptr(current)); err != nil || source.validations != 1 {
		t.Fatalf("first observation of the live image: validations=%d err=%v", source.validations, err)
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if err := runtime.VerifyOriginalProductProcessHandleContext(canceled, uintptr(current)); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled observation: %v", err)
	}
	if err := runtime.VerifyOriginalProductProcessHandleContext(t.Context(), 0); err == nil || source.validations != 1 {
		t.Fatalf("missing handle supplied a proof or read the bank: validations=%d err=%v", source.validations, err)
	}
	source.err = errors.New("original file authority revoked between observations")
	if err := runtime.VerifyOriginalProductProcessHandleContext(t.Context(), uintptr(current)); !errors.Is(err, source.err) || source.validations != 2 {
		t.Fatalf("later observation reused earlier file authority: validations=%d err=%v", source.validations, err)
	}

	other, otherSource := openRuntimeProcessProofFixture(t, otherImage)
	if err := other.VerifyOriginalProductProcessHandleContext(t.Context(), uintptr(current)); err == nil ||
		!strings.Contains(err.Error(), "actual original process image differs from retained Product") || otherSource.validations != 1 {
		t.Fatalf("same bytes under a different native image identity: validations=%d err=%v", otherSource.validations, err)
	}
}
