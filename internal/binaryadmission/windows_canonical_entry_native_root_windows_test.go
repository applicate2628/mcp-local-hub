//go:build windows

package binaryadmission

import (
	"errors"
	"os"
	"slices"
	"testing"

	"golang.org/x/sys/windows"
)

type canonicalEntryTestDriveRoot struct {
	path   string
	verify func(windows.Handle) error
}

func (root canonicalEntryTestDriveRoot) NativePath() string { return root.path }

func (root canonicalEntryTestDriveRoot) VerifyHeld(handle windows.Handle) error {
	return root.verify(handle)
}

func TestCanonicalEntryResolvesAndVerifiesHeldDriveRootBeforeDescent(t *testing.T) {
	resolveFailed := errors.New("drive binding unavailable")
	verifyFailed := errors.New("held root differs from drive binding")
	descended := errors.New("stop after first relative open")
	for _, test := range []struct {
		name                  string
		resolveErr, verifyErr error
		wantErr               error
		wantOrder             []string
	}{
		{name: "resolve refusal", resolveErr: resolveFailed, wantErr: resolveFailed, wantOrder: []string{"resolve"}},
		{name: "held root refusal", verifyErr: verifyFailed, wantErr: verifyFailed, wantOrder: []string{"resolve", "open root", "retain root", "verify"}},
		{name: "verified descent", wantErr: descended, wantOrder: []string{"resolve", "open root", "retain root", "verify", "borrow", "open child"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			// The drive and native path below are synthetic. The only real handle
			// is a duplicate of this test's isolated temporary directory.
			source, err := os.Open(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := source.Close(); err != nil {
					t.Error(err)
				}
			})

			const nativeRoot = `\Device\TestVolume\`
			var order []string
			var rootHandle windows.Handle
			owner := &WindowsCanonicalEntrySetV1{}
			retained := false
			t.Cleanup(func() {
				if rootHandle != 0 && !retained {
					if err := windows.CloseHandle(rootHandle); err != nil {
						t.Error(err)
					}
				}
				if err := owner.Close(); err != nil {
					t.Error(err)
				}
			})
			resolve := func(volume string) (canonicalEntryLocalDriveRoot, error) {
				order = append(order, "resolve")
				if volume != "C:" {
					t.Fatalf("resolved drive %q", volume)
				}
				if test.resolveErr != nil {
					return nil, test.resolveErr
				}
				return canonicalEntryTestDriveRoot{path: nativeRoot, verify: func(handle windows.Handle) error {
					order = append(order, "verify")
					if handle != rootHandle || !retained {
						t.Fatal("verification did not receive the original retained root")
					}
					return test.verifyErr
				}}, nil
			}
			open := func(parent windows.Handle, name string, directory bool, access, share, disposition uint32) (windows.Handle, error) {
				if parent != 0 {
					order = append(order, "open child")
					if parent != rootHandle || name != "nested" || !directory || disposition != windows.FILE_OPEN_IF {
						t.Fatal("relative open did not keep its parent and directory options")
					}
					return 0, descended
				}
				order = append(order, "open root")
				if name != nativeRoot || !directory || access != windows.FILE_TRAVERSE ||
					share != windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE || disposition != windows.FILE_OPEN || rootHandle != 0 {
					t.Fatalf("unexpected root open %q: directory=%v access=%#x share=%#x disposition=%#x", name, directory, access, share, disposition)
				}
				process := windows.CurrentProcess()
				err := windows.DuplicateHandle(process, windows.Handle(source.Fd()), process, &rootHandle, 0, false, windows.DUPLICATE_SAME_ACCESS)
				return rootHandle, err
			}
			retain := func(handle windows.Handle, path string, directory bool) (*canonicalEntryNativeFile, error) {
				order = append(order, "retain root")
				if path != `C:\` || handle != rootHandle || !directory {
					t.Fatalf("retained root differs from requested drive: %q", path)
				}
				file, err := owner.retain(handle, path, directory)
				retained = true
				return file, err
			}
			borrow := func(*canonicalEntryNativeFile, string) (*canonicalEntryNativeFile, bool, error) {
				order = append(order, "borrow")
				return nil, false, nil
			}
			file, err := canonicalEntryOpenAbsoluteWithRootResolver(`C:\nested\entry.exe`, false, windows.FILE_SHARE_READ,
				windows.FILE_OPEN_IF, retain, borrow, open, resolve)
			if file != nil || !errors.Is(err, test.wantErr) || !slices.Equal(order, test.wantOrder) {
				t.Fatalf("file=%v error=%v order=%v, want %v and %v", file, err, order, test.wantErr, test.wantOrder)
			}
			if err := owner.Close(); err != nil {
				t.Fatal(err)
			}
			if rootHandle != 0 {
				var info windows.ByHandleFileInformation
				if err := windows.GetFileInformationByHandle(rootHandle, &info); !errors.Is(err, windows.ERROR_INVALID_HANDLE) {
					t.Fatalf("retained root handle survived owner close: %v", err)
				}
			}
		})
	}
}

func TestCanonicalEntryRootWithoutDriveResolutionKeepsOriginalAnchor(t *testing.T) {
	probed := errors.New("stop at original root open")
	for _, test := range []struct {
		path, anchor string
		wantResolve  bool
	}{
		{path: `C:\entry.exe`, anchor: `\??\C:\`, wantResolve: true},
		{path: `\\server\share\entry.exe`, anchor: `\??\UNC\server\share\`},
	} {
		var resolved, opens int
		resolve := func(string) (canonicalEntryLocalDriveRoot, error) {
			resolved++
			return nil, nil
		}
		open := func(parent windows.Handle, name string, directory bool, access, share, disposition uint32) (windows.Handle, error) {
			opens++
			if parent != 0 || name != test.anchor || !directory || access != windows.FILE_TRAVERSE ||
				share != windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE || disposition != windows.FILE_OPEN {
				t.Fatalf("changed original root open for %q: %q", test.path, name)
			}
			return 0, probed
		}
		file, err := canonicalEntryOpenAbsoluteWithRootResolver(test.path, false, windows.FILE_SHARE_READ,
			windows.FILE_OPEN, nil, nil, open, resolve)
		if file != nil || !errors.Is(err, probed) || opens != 1 || resolved > 1 || (resolved == 1) != test.wantResolve {
			t.Fatalf("original root %q: file=%v error=%v opens=%d resolver calls=%d", test.path, file, err, opens, resolved)
		}
	}
}
