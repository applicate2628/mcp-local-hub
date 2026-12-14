//go:build windows && amd64 && cgo && ffi_native_faults

package caller

import (
	"errors"
	"fmt"
	"path/filepath"
	"syscall"
	"testing"
)

const stdoutProtectedFromClose = 2

func stdioFileID(h syscall.Handle) ([3]uint32, error) {
	var info syscall.ByHandleFileInformation
	err := syscall.GetFileInformationByHandle(h, &info)
	return [3]uint32{info.VolumeSerialNumber, info.FileIndexHigh, info.FileIndexLow}, err
}

type heldStdoutCopy struct {
	source          syscall.Handle
	fileID          [3]uint32
	observations    int
	handle          syscall.Handle
	protectionErr   error
	recoveryAttempt bool
	recovered       bool
}

// Runs synchronously at the entry to the real close. Return normally on fixture
// failure so the adapter can still close every copy and return any native owner.
func (g *heldStdoutCopy) observe(copies stdioCopies) {
	g.observations++
	h := copies[1]
	if g.observations != 1 || h == 0 || h == g.source {
		g.protectionErr = fmt.Errorf("unexpected stdout copy or observation count %d", g.observations)
		return
	}
	id, err := stdioFileID(h)
	if err != nil || id != g.fileID {
		g.protectionErr = fmt.Errorf("stdout copy file identity %v, error %v", id, err)
		return
	}
	flags, err := nativeFlags(h)
	if err != nil || flags&stdoutProtectedFromClose != 0 {
		g.protectionErr = fmt.Errorf("original stdout copy flags %d, error %v", flags, err)
		return
	}
	if g.protectionErr = setCloseProtection(h, true); g.protectionErr == nil {
		g.handle = h
	}
}

func (g *heldStdoutCopy) recover(t *testing.T) {
	t.Helper()
	if g.handle == 0 || g.recoveryAttempt {
		return
	}
	g.recoveryAttempt = true
	flags, flagsErr := nativeFlags(g.handle)
	id, idErr := stdioFileID(g.handle)
	if flagsErr != nil || flags&stdoutProtectedFromClose == 0 || idErr != nil || id != g.fileID {
		t.Errorf("refusing ambiguous stdout copy recovery: flags %d, identity %v, errors %v/%v", flags, id, flagsErr, idErr)
		return
	}
	if err := setCloseProtection(g.handle, false); err != nil {
		t.Errorf("clear protection on the retained stdout copy: %v", err)
		return
	}
	if err := syscall.CloseHandle(g.handle); err != nil {
		t.Errorf("explicit stdout copy recovery close: %v", err)
		return
	}
	g.recovered = true
	g.handle = 0
}

func joinedStdioLeafCount(err error) int {
	if err == nil {
		return 0
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		count := 0
		for _, e := range joined.Unwrap() {
			count += joinedStdioLeafCount(e)
		}
		return count
	}
	return 1
}

func TestPublicStdioCreationPreservesTemporaryCloseFailure(t *testing.T) {
	for _, scenario := range []string{"missing-image", "transferred-owner"} {
		t.Run(scenario, func(t *testing.T) {
			lib, program, dir, closeLibrary := setupWithClose(t)
			streams := streamFiles(t, dir)
			before := [3]uint32{flagsOf(t, streams.Stdin), flagsOf(t, streams.Stdout), flagsOf(t, streams.Stderr)}
			fileID, err := stdioFileID(syscall.Handle(streams.Stdout.Fd()))
			if err != nil || fileID == ([3]uint32{}) {
				t.Fatalf("identify caller stdout: %v %v", fileID, err)
			}

			marker := filepath.Join(dir, "must-not-run")
			args := []string{"stdio", marker}
			var baseline Outcome
			if scenario == "missing-image" {
				program = filepath.Join(dir, "missing.exe")
				ordinary, out, baseErr := lib.NewWithStdio(program, dir, args, nil, streams)
				if ordinary != nil {
					own(t, ordinary)
					t.Fatal("missing-image control returned an owner")
				}
				var primary *CallError
				if !errors.As(baseErr, &primary) || primary.Status != nativeFailure ||
					primary.Native == 0 || out.NativeError != primary.Native || joinedStdioLeafCount(baseErr) != 1 {
					t.Fatalf("unprotected missing-image control: %+v, %v", out, baseErr)
				}
				baseline = out
			}
			g := heldStdoutCopy{source: syscall.Handle(streams.Stdout.Fd()), fileID: fileID}
			t.Cleanup(func() { g.recover(t) })
			if qualificationBeforeStdioClose != nil {
				t.Fatal("qualification hook is occupied")
			}
			qualificationBeforeStdioClose = g.observe
			var o *Owner
			var initial Outcome
			func() {
				defer func() { qualificationBeforeStdioClose = nil }()
				o, initial, err = lib.NewWithStdio(program, dir, args, nil, streams)
			}()
			if o != nil {
				own(t, o)
			}
			if g.observations != 1 || g.protectionErr != nil || g.handle == 0 {
				t.Fatalf("controlled stdout protection: observations %d, error %v", g.observations, g.protectionErr)
			}
			after := [3]uint32{flagsOf(t, streams.Stdin), flagsOf(t, streams.Stdout), flagsOf(t, streams.Stderr)}
			if after != before {
				t.Fatalf("caller stream flags changed: %v to %v", before, after)
			}
			var copyErr *StdioCopyError
			if !errors.As(err, &copyErr) || copyErr.Operation != "close" || copyErr.Stream != 1 {
				t.Fatalf("public stdout copy close error missing: %v", err)
			}
			closeCode, ok := copyErr.Err.(syscall.Errno)
			if !ok || closeCode == 0 || !errors.Is(err, closeCode) {
				t.Fatalf("native CloseHandle errno lost: %v", err)
			}
			g.recover(t)
			if !g.recovered {
				t.Fatal("retained protected stdout copy was not recovered")
			}
			if _, e := streams.Stdout.Write([]byte("caller still owns stdout")); e != nil {
				t.Fatalf("caller-owned stdout write: %v", e)
			}

			var primary *CallError
			if scenario == "missing-image" {
				if o != nil || lib.live != 0 || initial != baseline || !errors.As(err, &primary) ||
					primary.Status != nativeFailure || primary.Native != baseline.NativeError ||
					joinedStdioLeafCount(err) != 2 {
					t.Fatalf("native create failure and close failure did not both survive: %+v, %v", initial, err)
				}
			} else {
				if o == nil || lib.live != 1 || initial.PID == 0 || errors.As(err, &primary) ||
					joinedStdioLeafCount(err) != 1 || lib.Close() == nil {
					t.Fatalf("late close error lost successful creation or library custody: %+v, %v", initial, err)
				}
				absent(t, marker)
				_, denyErr := o.Admit(false)
				requireStatus(t, denyErr, denied)
				if _, e := o.Stop(73); e != nil {
					t.Fatal(e)
				}
				settled, e := o.Finish(3000)
				if e != nil || settled.State != complete || settled.RootExit != 73 || settled.Active != 0 {
					t.Fatalf("settle original denied owner: %+v, %v", settled, e)
				}
				if e = o.Release(); e != nil || lib.live != 0 {
					t.Fatalf("release original owner: live %d, %v", lib.live, e)
				}
				absent(t, marker)
			}
			if err := closeLibrary(); err != nil || lib.raw != nil {
				t.Fatalf("explicit library close: %v", err)
			}
			t.Logf("C26_STDIO_CUSTODY case=%s pid=%d native_create=%d stdout_close=%d explicit_copy_recovery=true live_after=%d", scenario, initial.PID, initial.NativeError, uint32(closeCode), lib.live)
		})
	}
}
