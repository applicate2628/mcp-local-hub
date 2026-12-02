package cli

import (
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/binaryadmission"
)

func TestSetupServerWindowsAutostartBinding(t *testing.T) {
	binding, err := binaryadmission.NewWindowsCanonicalEntryBuildBindingV1(
		strings.Repeat("a", 32), strings.Repeat("b", 64), binaryadmission.WindowsCanonicalEntryReverseProjectionV1,
	)
	if err != nil {
		t.Fatal(err)
	}
	bindingFailure := errors.New("fixture: invalid executing build binding")
	for _, tc := range []struct {
		name        string
		args        []string
		supplied    bool
		wantInstall bool
		bindingErr  error
	}{
		{"bound server", []string{"--server", "memory"}, true, true, nil},
		{"bound invalid server", []string{"--server", "memory"}, true, false, bindingFailure},
		{"unbound server", []string{"--server", "memory"}, false, true, nil},
		{"bound plain setup", nil, true, false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("LOCALAPPDATA", t.TempDir())
			seedSetupInstallManifests(t, "memory")
			stubSetupSideEffects(t)
			resetEphemeralRangeCache(t)
			setEphemeralProbeForTest(t, "", errors.New("fixture: do not run netsh"))
			var order []string
			setupBootstrapFn = func(io.Writer) error {
				order = append(order, "bootstrap")
				return nil
			}
			setupLSPClientRouterFn = func(bool) (*api.LSPClientRouterReport, error) {
				order = append(order, "lsp")
				return &api.LSPClientRouterReport{}, nil
			}
			setupWatchdogFn = func(io.Writer, bool) error {
				order = append(order, "watchdog")
				return nil
			}
			var observed api.InstallOpts
			setupInstallServerFn = func(opts api.InstallOpts) error {
				order = append(order, "install")
				observed = opts
				return nil
			}
			input := windowsCanonicalEntryCommandInput{}
			if tc.supplied {
				input.supplied = true
				input.bindingErr = tc.bindingErr
				if tc.bindingErr == nil {
					input.binding = binding
				}
			}
			cmd := newSetupCmdRealWithWindowsCanonicalEntryInput(input)
			cmd.SetArgs(tc.args)
			cmd.SetOut(io.Discard)
			cmd.SetErr(io.Discard)
			err := cmd.Execute()
			if tc.bindingErr != nil {
				if err != tc.bindingErr || len(order) != 0 {
					t.Fatalf("invalid binding: err = %v, side effects = %v", err, order)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			want := []string{"bootstrap", "lsp", "watchdog"}
			if tc.wantInstall {
				want = append(want, "install")
			}
			if !reflect.DeepEqual(order, want) {
				t.Fatalf("setup order = %v; want %v", order, want)
			}
			if !tc.wantInstall {
				return
			}
			if observed.Server != "memory" || observed.GUIPort != 0 {
				t.Fatalf("unexpected installer options: %+v", observed)
			}
			got := observed.WindowsAutostart
			if tc.supplied {
				if got == nil || got.Binding != binding || got.Err != nil {
					t.Fatalf("installer lost executing build binding: %+v", got)
				}
			} else if got != nil {
				t.Fatalf("unbound setup invented a build binding: %+v", got)
			}
		})
	}
}
