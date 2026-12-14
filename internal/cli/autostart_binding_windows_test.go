//go:build windows

package cli

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/autostart"
	"mcp-local-hub/internal/binaryadmission"
)

// Reuse the exact inert V4 cohort and isolated API/Scheduler harness already
// used by normal/restart GUI composition. No fixture executable is launched.
func autostartCLIInstalledInput(t *testing.T) (windowsCanonicalEntryCommandInput, string, map[string]string) {
	t.Helper()
	input, probe := weeklyGUIBindingProbe(t)
	if probe == nil {
		t.Skip("the qualified existing CLI V4 fixture was not selected")
	}
	entry, err := api.LocalInstallMcphubPath()
	if err != nil {
		t.Fatal(err)
	}
	files := make(map[string]string)
	for _, rel := range []string{"mcphub.exe", "mcphub-product/mcphub.exe", "mcphub-product/windows-product-identity.json", "mcphub-product/runtime-payload.json"} {
		path := filepath.Join(filepath.Dir(entry), filepath.FromSlash(rel))
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		files[path] = binaryadmission.RuntimeDigest(raw)
	}
	return input, entry, files
}

func assertAutostartCLIOriginals(t *testing.T, files map[string]string, held bool) {
	t.Helper()
	for path, digest := range files {
		raw, err := os.ReadFile(path)
		if err != nil || binaryadmission.RuntimeDigest(raw) != digest {
			t.Fatalf("installed CLI original changed: %s: %v", path, err)
		}
		f, err := os.OpenFile(path, os.O_WRONLY, 0)
		if held {
			if err == nil {
				_ = f.Close()
				t.Fatalf("installed original is writable during CLI transaction: %s", path)
			}
			if !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
				t.Fatalf("unexpected held-original error: %s: %v", path, err)
			}
		} else {
			if err != nil {
				t.Fatalf("CLI retained an original after settlement: %s: %v", path, err)
			}
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestAutostartInstalledEntryRootComposition(t *testing.T) {
	for _, operation := range []string{"enable", "status", "strict", "recover"} {
		t.Run(operation, func(t *testing.T) {
			input, entry, files := autostartCLIInstalledInput(t)
			fixture := setupSupervisorFixture(t)
			t.Cleanup(api.SetDaemonStateRootForTest(fixture.stateDir))
			observations, factories := 0, 0
			fixture.backend.onEnable = func() error {
				assertAutostartCLIOriginals(t, files, true)
				observations++
				return nil
			}
			fixture.backend.statusFn = func(opts autostart.Options) (autostart.State, error) {
				assertAutostartCLIOriginals(t, files, true)
				observations++
				if opts.MCPHubPath != entry {
					t.Fatalf("Status/Snapshot lost borrowed canonical entry: %+v", opts)
				}
				if fixture.backend.installed {
					return autostart.StateEnabledStopped, nil
				}
				return autostart.StateAbsent, nil
			}
			previous := autostartBackendFactoryFn
			autostartBackendFactoryFn = func() (autostart.Backend, error) {
				factories++
				// Exercise the production adapter as well: the outer scope
				// must supply an explicit borrowed path at every consumption.
				return newCanonicalAutostartBackend(fixture.backend, func() (string, error) {
					return "", errors.New("unborrowed path resolver was reached")
				}), nil
			}
			t.Cleanup(func() { autostartBackendFactoryFn = previous })
			command := newRootCmdWithWindowsCanonicalEntryInput(input)
			input.binding = binaryadmission.WindowsCanonicalEntryBuildBindingV1{}
			input.bindingErr = errors.New("caller changed its input after construction")
			command.SetOut(io.Discard)
			command.SetErr(io.Discard)
			switch operation {
			case "enable":
				command.SetArgs([]string{"autostart", "enable", "--owner-mode", "supervise", "--strict-mode"})
			case "status":
				command.SetArgs([]string{"autostart", "status", "--details"})
			case "strict":
				command.SetArgs([]string{"strict-mode", "enable"})
			case "recover":
				if err := writeStrictModeBreadcrumb(fixture.breadcrumbPath, &strictModeBreadcrumb{Intended: true}); err != nil {
					t.Fatal(err)
				}
				choice := filepath.Join(fixture.stateDir, "recover-choice.txt")
				if err := os.WriteFile(choice, []byte("A\n"), 0600); err != nil {
					t.Fatal(err)
				}
				file, err := os.Open(choice)
				if err != nil {
					t.Fatal(err)
				}
				previousInput := os.Stdin
				os.Stdin = file
				t.Cleanup(func() { os.Stdin = previousInput; _ = file.Close() })
				command.SetArgs([]string{"strict-mode", "--recover"})
			}
			if err := command.Execute(); err != nil {
				t.Fatal(err)
			}
			if factories != 1 || observations == 0 {
				t.Fatalf("CLI scope was lost or acquired a duplicate backend: factories=%d observations=%d", factories, observations)
			}
			if operation != "status" {
				if len(fixture.backend.enableCalls) != 1 || fixture.backend.enableCalls[0].MCPHubPath != entry || !fixture.backend.enableCalls[0].StrictMode {
					t.Fatalf("CLI did not project canonical strict policy: %+v", fixture.backend.enableCalls)
				}
				intent, err := api.ReadSupervisorIntent(fixture.intentPath)
				if err != nil || !intent.StrictMode {
					t.Fatalf("CLI policy did not commit: %+v: %v", intent, err)
				}
				if _, err := os.Stat(fixture.breadcrumbPath); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("successful CLI transaction retained breadcrumb: %v", err)
				}
			}
			assertAutostartCLIOriginals(t, files, false)
		})
	}
}

func TestAutostartInstalledEntryBindingRefusalPrecedesPolicyWrites(t *testing.T) {
	for _, args := range [][]string{{"autostart", "enable"}, {"autostart", "status"}, {"strict-mode", "enable"}, {"strict-mode", "--recover"}} {
		t.Run(args[0]+"-"+args[1], func(t *testing.T) {
			fixture := setupSupervisorFixture(t)
			t.Cleanup(api.SetDaemonStateRootForTest(fixture.stateDir))
			before, err := os.ReadFile(fixture.intentPath)
			if err != nil {
				t.Fatal(err)
			}
			factories := 0
			previous := autostartBackendFactoryFn
			autostartBackendFactoryFn = func() (autostart.Backend, error) { factories++; return fixture.backend, nil }
			t.Cleanup(func() { autostartBackendFactoryFn = previous })
			cause := errors.New("private invalid immutable binding")
			command := newRootCmdWithWindowsCanonicalEntryInput(windowsCanonicalEntryCommandInput{bindingErr: cause})
			command.SetOut(io.Discard)
			command.SetErr(io.Discard)
			command.SetArgs(args)
			if err := command.Execute(); !errors.Is(err, cause) || factories != 0 {
				t.Fatalf("binding refusal was lost or crossed backend acquisition: %v factories=%d", err, factories)
			}
			after, err := os.ReadFile(fixture.intentPath)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatalf("binding refusal changed intent: %v", err)
			}
			if _, err := os.Stat(fixture.breadcrumbPath); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("binding refusal published a breadcrumb: %v", err)
			}
		})
	}
}

func TestAutostartInstalledEntryDisableNeedsNoBinding(t *testing.T) {
	fake := &fakeBackend{}
	withFakeBackend(t, fake)
	command := newRootCmdWithWindowsCanonicalEntryInput(windowsCanonicalEntryCommandInput{bindingErr: errors.New("binding unavailable during disable")})
	command.SetOut(io.Discard)
	command.SetErr(io.Discard)
	command.SetArgs([]string{"autostart", "disable"})
	if err := command.Execute(); err != nil || fake.disableCalls != 1 || len(fake.enableCalls) != 0 || len(fake.statusCalls) != 0 {
		t.Fatalf("explicit disable acquired launch authority: err=%v fake=%+v", err, fake)
	}
	if value, err := api.NewAPI().SettingsGet("gui.autorun_enabled"); err != nil || value != "false" {
		t.Fatalf("disable lost persisted OFF: value=%q err=%v", value, err)
	}
}

// No fixture executable or real Task is launched. The existing qualified V4
// cohort supplies actual retained originals; only Task-query outcomes are
// controlled. The fast unit table covers synthetic owner failures separately.
func TestEnsureAliveGUIIncumbentInstalledOriginals(t *testing.T) {
	for _, rejectProduct := range []bool{false, true} {
		name := "matching_product"
		if rejectProduct {
			name = "rejected_product"
		}
		t.Run(name, func(t *testing.T) {
			input, entry, files := autostartCLIInstalledInput(t)
			product := filepath.Join(filepath.Dir(entry), "mcphub-product", "mcphub.exe")
			canonicalRefusal := autostart.NewObservedTaskReplacementRefusal(autostart.WindowsTaskName, []byte("controlled Product registration"), nil)
			productRefusal := errors.New("controlled full Product Task rejection")
			previous := ensureAliveGUIAutostartObserveFn
			t.Cleanup(func() { ensureAliveGUIAutostartObserveFn = previous })
			queries := 0
			ensureAliveGUIAutostartObserveFn = func(opts autostart.Options) error {
				queries++
				if opts.OwnerMode != autostart.OwnerModeGUI || opts.StrictMode {
					t.Fatalf("GUI observation changed policy: %+v", opts)
				}
				switch opts.MCPHubPath {
				case entry:
					assertAutostartCLIOriginals(t, files, false)
					return canonicalRefusal
				case product:
					assertAutostartCLIOriginals(t, files, true)
					if rejectProduct {
						return productRefusal
					}
					return nil
				default:
					t.Fatalf("observation escaped qualified namespace: %+v", opts)
					return nil
				}
			}
			err := verifyEnsureAliveGUIOwnerTask(t.Context(), input, autostart.Options{OwnerMode: autostart.OwnerModeGUI})
			if rejectProduct {
				if !errors.Is(err, canonicalRefusal) || !errors.Is(err, productRefusal) {
					t.Fatalf("original rejection causes changed: %v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if queries != 2 {
				t.Fatalf("full task comparisons=%d, want2", queries)
			}
			assertAutostartCLIOriginals(t, files, false)
		})
	}
}
