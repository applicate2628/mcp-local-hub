//go:build windows

package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gofrs/flock"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/autostart"
	"mcp-local-hub/internal/binaryadmission"
	"mcp-local-hub/internal/gui"
)

func TestFinishIndependentUpgradeGUI(t *testing.T) {
	requestFailure := errors.New("scheduler submission outcome unavailable")
	verifyFailure := errors.New("installed GUI generation refused")
	leaseFailure := errors.New("GUI reservation release unavailable")
	for _, tc := range []struct {
		name                   string
		settings               string
		intent                 string
		requestErr, verifyErr  error
		leaseErr, wantCause    error
		wantError              string
		wantRequest, wantProof bool
	}{
		{name: "installed GUI verified under fence", intent: guiOwnerUpgradeIntent, wantRequest: true, wantProof: true},
		{name: "active task observed without replay", intent: guiOwnerUpgradeIntent, requestErr: fmt.Errorf("owned run: %w", autostart.ErrOwnerAlreadyStarting), wantRequest: true, wantProof: true},
		{name: "manual Quit skips task", settings: "gui.run_desired: stopped\ngui.stop_cause: tray-quit\n", intent: guiOwnerUpgradeIntent},
		{name: "autorun off skips task", settings: "gui.autorun_enabled: \"false\"\n", intent: guiOwnerUpgradeIntent},
		{name: "supervise task is ineligible", intent: `{"version":1,"owner_mode":"supervise"}`},
		{name: "missing intent refuses task", wantError: "read installed supervisor intent"},
		{name: "invalid owner mode refuses task", intent: `{"version":1,"owner_mode":"bad"}`, wantError: "invalid installed supervisor owner mode"},
		{name: "uncertain scheduler outcome stops", intent: guiOwnerUpgradeIntent, requestErr: requestFailure, wantCause: requestFailure, wantRequest: true},
		{name: "unconfirmed readiness retains commit", intent: guiOwnerUpgradeIntent, verifyErr: verifyFailure, wantCause: verifyFailure, wantRequest: true, wantProof: true},
		{name: "uncertain GUI lease release stops", intent: guiOwnerUpgradeIntent, leaseErr: leaseFailure, wantCause: leaseFailure},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("LOCALAPPDATA", dir)
			settingsPath := api.SettingsPath()
			if err := os.MkdirAll(filepath.Dir(settingsPath), 0o700); err != nil {
				t.Fatal(err)
			}
			writeStateSidecarBytes(t, settingsPath, []byte(tc.settings))
			if tc.intent != "" {
				writeStateSidecarBytes(t, filepath.Join(dir, "supervisor-intent.json"), []byte(tc.intent))
			}

			prior := upgradeGUIReservedOwner{pidportPath: filepath.Join(dir, "gui.pidport"), generation: "prior-generation"}
			record := gui.GUIOwnerRecord{Version: 2, State: "active", PID: 42, StartTime: time.Now().UTC(), Port: 14111, Generation: prior.generation}
			writeUpgradeGUIFinalizerOwner(t, prior.pidportPath, record)
			installed := binaryadmission.WindowsArtifact{
				Path: filepath.Join(dir, "private", "installed-product.exe"), Role: binaryadmission.WindowsArtifactRoleProduct,
				Version: "0.4.67-test", Commit: "installed-commit", SHA256: strings.Repeat("a", 64),
			}
			committed := WindowsProductCommitted{Schema: UpgradeReceiptSchemaV3, Outcome: WindowsProductPairCommittedOutcome, Artifact: installed}
			fence, err := api.AcquireUpgradeFence(t.Context(), dir)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := fence.Release(); err != nil {
					t.Error(err)
				}
			})
			checkFence := func() {
				t.Helper()
				probe, acquired, err := api.TryAcquireUpgradeFence(t.Context(), dir)
				if acquired {
					t.Fatalf("upgrade fence was released before GUI finalization: %v", probe.Release())
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			checkSettingsLock := func(wantUnlocked bool) {
				t.Helper()
				lock := flock.New(settingsPath + ".lock")
				acquired, err := lock.TryLock()
				if acquired {
					err = errors.Join(err, lock.Unlock())
				}
				if err != nil || acquired != wantUnlocked {
					t.Fatalf("settings lock available=%v, want %v: %v", acquired, wantUnlocked, err)
				}
			}

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			lease := &upgradeGUITestLease{releaseErr: tc.leaseErr, onRelease: checkFence}
			requests, proofs := 0, 0
			err = finishIndependentUpgradeGUI(ctx, dir, prior, committed, lease,
				func(limit context.Context, product string, opts autostart.Options, mode ...autostart.OwnerStartRequestOption) error {
					requests++
					checkFence()
					checkSettingsLock(false)
					deadline, bounded := limit.Deadline()
					if requests != 1 || lease.released != 1 || !bounded || time.Until(deadline) > defaultSupervisorLockReleaseTimeout ||
						product != installed.Path || opts.OwnerMode != autostart.OwnerModeGUI || !opts.StrictMode ||
						len(mode) != 1 || mode[0] != autostart.OwnerStartUnlessActive {
						t.Fatalf("invalid GUI task submission for %q, opts=%+v, mode=%v", product, opts, mode)
					}
					if tc.wantProof {
						record.Generation, record.PID, record.Port = "new-generation", 43, 14112
						writeUpgradeGUIFinalizerOwner(t, prior.pidportPath, record)
					}
					return tc.requestErr
				},
				func(_ context.Context, path, product, version, commit string, port int) error {
					proofs++
					checkFence()
					checkSettingsLock(true)
					if requests != 1 || proofs != 1 || path != prior.pidportPath || product != installed.Path ||
						version != installed.Version || commit != installed.Commit || port != 14112 {
						t.Fatalf("readiness did not bind to the new generation of the installed Product: %q %q %q %q %d", path, product, version, commit, port)
					}
					if tc.verifyErr != nil {
						cancel()
					}
					return tc.verifyErr
				})
			if (requests == 1) != tc.wantRequest || (proofs == 1) != tc.wantProof || lease.released != 1 {
				t.Fatalf("GUI finalization calls requests=%d proofs=%d lease releases=%d, error=%v", requests, proofs, lease.released, err)
			}
			switch {
			case tc.wantCause != nil:
				if !errors.Is(err, tc.wantCause) {
					t.Fatalf("error=%v, want cause %v", err, tc.wantCause)
				}
			case tc.wantError != "":
				if err == nil || !strings.Contains(err.Error(), tc.wantError) {
					t.Fatalf("error=%v, want %q", err, tc.wantError)
				}
			default:
				if err != nil {
					t.Fatal(err)
				}
			}
			settings, err := os.ReadFile(settingsPath)
			if err != nil || string(settings) != tc.settings {
				t.Fatalf("GUI policy changed: %q, %v", settings, err)
			}
		})
	}
}

const guiOwnerUpgradeIntent = `{"version":1,"owner_mode":"gui","strict_mode":true}`

func writeUpgradeGUIFinalizerOwner(t *testing.T, path string, record gui.GUIOwnerRecord) {
	t.Helper()
	raw, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestFinishIndependentUpgradeGUIPreparedOutputFailure(t *testing.T) {
	outputErr := errors.New("stderr unavailable")
	cleanupErr := errors.New("owner release unconfirmed")
	guiErr := errors.New("installed GUI generation unconfirmed")
	for _, tc := range []struct {
		name         string
		operationErr error
		finishErr    error
		wantFinish   bool
	}{
		{name: "verified commit still returns GUI", wantFinish: true},
		{name: "GUI return failure preserves reporting error", finishErr: guiErr, wantFinish: true},
		{name: "uncertain ownership blocks GUI return", operationErr: cleanupErr},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var preparedOutputErr error
			report := upgradeGUIPreparedStageReporter(upgradeGUIOutputFailure{err: outputErr}, &preparedOutputErr)
			if err := report(); err != nil || !errors.Is(preparedOutputErr, outputErr) {
				t.Fatalf("prepared reporter returned %v and latched %v", err, preparedOutputErr)
			}
			calls := 0
			err := finishUpgradeGUIBeforeReporting(tc.operationErr, preparedOutputErr, func() error {
				calls++
				return tc.finishErr
			})
			wantCalls := 0
			if tc.wantFinish {
				wantCalls = 1
			}
			if calls != wantCalls || !errors.Is(err, outputErr) ||
				errors.Is(err, cleanupErr) != (tc.operationErr != nil) ||
				errors.Is(err, guiErr) != (tc.finishErr != nil) {
				t.Fatalf("GUI return called %d times, want %d, combined error=%v", calls, wantCalls, err)
			}
		})
	}
}
