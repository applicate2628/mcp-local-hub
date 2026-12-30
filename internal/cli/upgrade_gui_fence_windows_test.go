//go:build windows

package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/sys/windows"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/api/apitest"
	"mcp-local-hub/internal/autostart"
	"mcp-local-hub/internal/binaryadmission"
	"mcp-local-hub/internal/gui"
	"mcp-local-hub/internal/process"
)

type upgradeGUIOutputFailure struct {
	err   error
	short bool
}

type upgradeGUICommandWriter func([]byte) (int, error)

func (w upgradeGUICommandWriter) Write(p []byte) (int, error) { return w(p) }

type upgradeGUICommandC3Fixture struct {
	stateDir, candidate, target string
	order                       *[]string
	tasks                       *productPairTaskFake
	txn                         *WindowsProductTxn
	fault                       error
	factoryCalls                int
	priorBytes                  []byte
}

func writeUpgradeGUIAdmittedProduct(t *testing.T, path, tag string, comments ...string) {
	t.Helper()
	children := [][]byte{
		recoveryVersionString("ProductName", "mcp-local-hub"),
		recoveryVersionString("ProductVersion", "0.4.38"),
		recoveryVersionString("PrivateBuild", "mcphub-build-v1;commit=abcdef1234567890abcdef1234567890abcdef12;build_date=2026-09-28T00:00:00Z"),
		recoveryVersionString("SpecialBuild", "mcphub-role-v1;role=product"),
		recoveryVersionString("InternalName", "mcphub"),
		recoveryVersionString("OriginalFilename", "mcphub.exe"),
	}
	for _, value := range comments {
		children = append(children, recoveryVersionString("Comments", value))
	}
	stringInfo := recoveryVersionBlock("StringFileInfo", nil, 0, 1, recoveryVersionBlock("040904B0", nil, 0, 1, children...))
	translation := []byte{0x09, 0x04, 0xb0, 0x04}
	varInfo := recoveryVersionBlock("VarFileInfo", nil, 0, 1, recoveryVersionBlock("Translation", translation, uint16(len(translation)), 0))
	fixed := make([]byte, 52)
	binary.LittleEndian.PutUint32(fixed[0:4], 0xFEEF04BD)
	binary.LittleEndian.PutUint32(fixed[4:8], 0x00010000)
	versionResource := recoveryVersionBlock("VS_VERSION_INFO", fixed, uint16(len(fixed)), 0, stringInfo, varInfo)
	const peOffset, optionalSize, rawOffset, resourceRVA, resourceDataOffset = 0x80, 0xf0, 0x200, 0x1000, 0x80
	data := make([]byte, rawOffset+resourceDataOffset+len(versionResource))
	copy(data, "MZ")
	binary.LittleEndian.PutUint32(data[0x3c:0x40], peOffset)
	copy(data[peOffset:], "PE\x00\x00")
	binary.LittleEndian.PutUint16(data[peOffset+4:peOffset+6], 0x8664)
	binary.LittleEndian.PutUint16(data[peOffset+6:peOffset+8], 1)
	binary.LittleEndian.PutUint16(data[peOffset+20:peOffset+22], optionalSize)
	optional := data[peOffset+24 : peOffset+24+optionalSize]
	binary.LittleEndian.PutUint16(optional[0:2], 0x20b)
	binary.LittleEndian.PutUint16(optional[68:70], binaryadmission.WindowsGUISubsystem)
	binary.LittleEndian.PutUint32(optional[108:112], 16)
	binary.LittleEndian.PutUint32(optional[128:132], resourceRVA)
	binary.LittleEndian.PutUint32(optional[132:136], uint32(resourceDataOffset+len(versionResource)))
	section := data[peOffset+24+optionalSize : peOffset+24+optionalSize+40]
	copy(section[0:8], ".rsrc")
	binary.LittleEndian.PutUint32(section[8:12], uint32(resourceDataOffset+len(versionResource)))
	binary.LittleEndian.PutUint32(section[12:16], resourceRVA)
	binary.LittleEndian.PutUint32(section[16:20], uint32(resourceDataOffset+len(versionResource)))
	binary.LittleEndian.PutUint32(section[20:24], rawOffset)
	resource := data[rawOffset:]
	binary.LittleEndian.PutUint16(resource[14:16], 1)
	binary.LittleEndian.PutUint32(resource[16:20], 16)
	binary.LittleEndian.PutUint32(resource[20:24], 0x80000020)
	binary.LittleEndian.PutUint16(resource[0x20+14:0x20+16], 1)
	binary.LittleEndian.PutUint32(resource[0x30:0x34], 1)
	binary.LittleEndian.PutUint32(resource[0x34:0x38], 0x80000040)
	binary.LittleEndian.PutUint16(resource[0x40+14:0x40+16], 1)
	binary.LittleEndian.PutUint32(resource[0x50:0x54], 0x0409)
	binary.LittleEndian.PutUint32(resource[0x54:0x58], 0x60)
	binary.LittleEndian.PutUint32(resource[0x60:0x64], resourceRVA+resourceDataOffset)
	binary.LittleEndian.PutUint32(resource[0x64:0x68], uint32(len(versionResource)))
	copy(resource[resourceDataOffset:], versionResource)
	if err := os.WriteFile(path, append(data, tag...), 0o600); err != nil {
		t.Fatal(err)
	}
}

func newUpgradeGUICommandC3Fixture(t *testing.T) *upgradeGUICommandC3Fixture {
	t.Helper()
	withNoopSchedulerEnv(t)
	priorGUIProbe := findRunningGUIsOnTargetFn
	findRunningGUIsOnTargetFn = func(string) ([]api.ProcessInfo, error) { return nil, nil }
	t.Cleanup(func() { findRunningGUIsOnTargetFn = priorGUIProbe })
	// The Product finalizer now observes GUI settings through their real owner.
	t.Setenv("LOCALAPPDATA", apitest.HardenedTempDir(t))
	f := &upgradeGUICommandC3Fixture{stateDir: withTempStateDir(t), candidate: filepath.Join(t.TempDir(), "mcphub.exe"), order: new([]string)}
	writeUpgradeGUIAdmittedProduct(t, f.candidate, "C3-CANDIDATE")
	f.target = filepath.Join(t.TempDir(), "mcphub.exe")
	writeUpgradeGUIAdmittedProduct(t, f.target, "C3-PRIOR")
	t.Logf("C3 test-owned GUI PE candidate=%s target=%s", f.candidate, f.target)
	var readErr error
	f.priorBytes, readErr = os.ReadFile(f.target)
	if readErr != nil {
		t.Fatal(readErr)
	}
	writeStateSidecarBytes(t, filepath.Join(f.stateDir, "supervisor-intent.json"), []byte(`{"version":1,"updated_at":"2026-09-28T00:00:00Z","daemons":[],"strict_mode":false}`))
	priorFactory := newWindowsProductTxnFn
	t.Cleanup(func() { newWindowsProductTxnFn = priorFactory })
	newWindowsProductTxnFn = func(req windowsProductTxnRequest) (*WindowsProductTxn, error) {
		f.factoryCalls++
		if req.StateDir != f.stateDir || req.ProductPath != f.target || req.Mode != WindowsProductPairModeUpgrade {
			t.Fatalf("unexpected Product request: %+v", req)
		}
		f.tasks = &productPairTaskFake{order: f.order}
		deps := productTxnTestDeps(f.order)
		if f.fault != nil {
			deps.Fault = func(stage WindowsProductStage) error {
				if stage == WindowsProductStageProductPromoted {
					return f.fault
				}
				return nil
			}
		}
		f.txn = &WindowsProductTxn{Opts: WindowsProductTxnOpts{JournalAllowance: productJournalFixtureAllowance(), Context: productJournalFixtureContext(), StateDir: req.StateDir, ProductPath: req.ProductPath, LegacyWindowlessPath: req.LegacyWindowlessPath, StagedProduct: req.StagedProduct, Mode: req.Mode, Tasks: f.tasks, Deps: deps}}
		return f.txn, nil
	}
	return f
}

func newQualifiedUpgradeAutorunOffFixture(t *testing.T) (*qualifiedUpgradeGUICommandFixture, func()) {
	t.Helper()
	_, legacySet := os.LookupEnv(canonicalEntryFixtureEnv)
	_, currentSet := os.LookupEnv(canonicalCommandFixtureEnv)
	_, priorSet := os.LookupEnv(canonicalPriorCommandFixtureEnv)
	if legacySet && !currentSet && !priorSet {
		f := newQualifiedUpgradeGUICommandFixture(t)
		useQualifiedUpgradeAutorunOffGUIAbsence(t, f.target)
		return f, nil
	}

	f, verifyPriorRestored := newQualifiedCurrentUpgradeCommandFixture(t)
	targets, err := binaryadmission.CanonicalEntryTargetsV2(f.target)
	if err != nil {
		t.Fatal(err)
	}
	useQualifiedUpgradeCommandTransaction(t, f, targets.ProductPath, targets.IdentityPath, true)
	useQualifiedUpgradeAutorunOffGUIAbsence(t, targets.ProductPath)
	return f, verifyPriorRestored
}

func useQualifiedUpgradeAutorunOffGUIAbsence(t *testing.T, priorPath string) {
	t.Helper()
	priorProbe := findRunningGUIsOnTargetFn
	probed := false
	t.Cleanup(func() {
		findRunningGUIsOnTargetFn = priorProbe
		if !probed {
			t.Error("upgrade did not probe GUI absence for its private prior runtime")
		}
	})
	// Only the fixture's admitted private prior runtime is known to have no GUI.
	findRunningGUIsOnTargetFn = func(target string) ([]api.ProcessInfo, error) {
		if !cleanAbsolutePath(target) || !samePath(target, priorPath) {
			return nil, fmt.Errorf("GUI probe target %q differs from private prior runtime %q", target, priorPath)
		}
		probed = true
		return nil, nil
	}
}

type upgradeAutorunOffFixtureDeps struct {
	UpgradeDeps
	rejectPriorStart func(string) (SupervisorLaunch, error)
}

func (d upgradeAutorunOffFixtureDeps) StartSupervisor(path string) (SupervisorLaunch, error) {
	return d.rejectPriorStart(path)
}

func TestUpgradeCurrentAutorunOffSettlesBeforeOuterFenceRelease(t *testing.T) {
	for _, tc := range []struct {
		name                      string
		rollback, readbackFailure bool
	}{
		{name: "ordinary committed Product"},
		{name: "committed Product retains later policy failure", readbackFailure: true},
		{name: "rollback projects OFF after exact restoration", rollback: true},
		{name: "rollback retains later policy failure", rollback: true, readbackFailure: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, verifyPriorRestored := newQualifiedUpgradeAutorunOffFixture(t)
			useQualifiedUpgradeCommandSuccessorBackend(t, f)
			rejectPriorStart := func(path string) (SupervisorLaunch, error) {
				err := fmt.Errorf("unexpected prior supervisor start at %q", path)
				t.Error(err)
				return nil, err
			}
			runFixture := runInstallUpgradeWindowsFn
			t.Cleanup(func() { runInstallUpgradeWindowsFn = runFixture })
			runInstallUpgradeWindowsFn = func(ctx context.Context, opts UpgradeOpts) error {
				opts.Deps = upgradeAutorunOffFixtureDeps{UpgradeDeps: opts.Deps, rejectPriorStart: rejectPriorStart}
				return runFixture(ctx, opts)
			}
			cmd := newUpgradeCmdReal()
			cmd.SetContext(t.Context())
			cmd.SetErr(io.Discard)
			var output bytes.Buffer
			cmd.SetOut(&output)
			settings := api.SettingsPath()
			if err := os.MkdirAll(filepath.Dir(settings), 0o700); err != nil {
				t.Fatal(err)
			}
			before := []byte("gui.autorun_enabled: \"false\"\nother.preference: retained\n")
			writeStateSidecarBytes(t, settings, before)
			readbackErr := errors.New("injected OFF absence readback failure")
			projections := 0
			cleanupDigest := strings.Repeat("d", 64)
			newFixtureTxn := newWindowsProductTxnFn
			newWindowsProductTxnFn = func(req windowsProductTxnRequest) (*WindowsProductTxn, error) {
				txn, err := newFixtureTxn(req)
				if err != nil || txn == nil {
					return txn, err
				}
				txn.Opts.Deps.RestartPrior = rejectPriorStart
				txn.Opts.Tasks = &upgradeGUIProjectedTaskFake{
					WindowsProductTaskTxn: txn.Opts.Tasks,
					verify:                func(string, bool) (string, error) { return cleanupDigest, nil },
					settle: func(expected string) error {
						projections++
						if expected != cleanupDigest || f.tasks.closed || f.tasks.restored || f.successorReady != 1 {
							t.Fatalf("OFF outside committed Product task lease: tasks=%+v expected=%q", f.tasks, expected)
						}
						raw, err := os.ReadFile(filepath.Join(f.stateDir, WindowsProductRecoveryFileLeafV3))
						if err != nil {
							return err
						}
						journal, err := decodeWindowsProductRecoveryJournalV3(raw)
						if err != nil || journal.Phase != WindowsProductRecoverySettledCommit {
							t.Fatalf("OFF preceded durable handoff: phase=%s error=%v", journal.Phase, err)
						}
						if verifyPriorRestored != nil && journal.EntryBundle == nil {
							t.Fatal("settled commit omitted the V2 bundle journal")
						}
						probe, acquired, err := api.TryAcquireUpgradeFence(context.Background(), f.stateDir)
						if acquired {
							return errors.Join(errors.New("outer fence released before OFF readback"), probe.Release())
						}
						if err != nil {
							return err
						}
						if tc.readbackFailure {
							return readbackErr
						}
						return nil
					},
					settleRestored: func() error {
						projections++
						if f.tasks.closed || !f.tasks.restored || !f.tasks.discarded {
							t.Fatalf("OFF preceded exact rollback cleanup: tasks=%+v", f.tasks)
						}
						if _, err := os.Stat(filepath.Join(f.stateDir, WindowsProductRecoveryFileLeafV3)); !errors.Is(err, os.ErrNotExist) {
							t.Fatalf("OFF preceded rollback journal removal: %v", err)
						}
						if verifyPriorRestored != nil {
							verifyPriorRestored()
						}
						probe, acquired, err := api.TryAcquireUpgradeFence(context.Background(), f.stateDir)
						if acquired {
							return errors.Join(errors.New("outer fence released before restored OFF readback"), probe.Release())
						}
						if err != nil {
							return err
						}
						if tc.readbackFailure {
							return readbackErr
						}
						return nil
					},
				}
				return txn, nil
			}
			if tc.rollback {
				f.fault = errors.New("injected Product promotion failure")
			}
			err := runV5UpgradeWindowsWithPathsAndDepsAndInput(cmd, f.candidate, f.target, upgradeGUIFencedDepsForCommand(cmd), f.input)
			if tc.rollback {
				if !errors.Is(err, f.fault) || !f.tasks.restored || f.successorStarts != 0 || projections != 1 || output.Len() != 0 || errors.Is(err, readbackErr) != tc.readbackFailure {
					t.Fatalf("rollback changed original task settlement: err=%v projections=%d output=%q", err, projections, output.String())
				}
				if _, statErr := os.Stat(filepath.Join(f.stateDir, UpgradeReceiptSchemaV3+".json")); !errors.Is(statErr, os.ErrNotExist) {
					t.Fatalf("rollback left committed receipt: %v", statErr)
				}
			} else {
				if tc.readbackFailure {
					if !errors.Is(err, readbackErr) || output.Len() != 0 {
						t.Fatalf("policy failure/corresponding completion lost: err=%v output=%q", err, output.String())
					}
				} else if err != nil || output.String() != "Upgrade complete.\n" {
					t.Fatalf("clean OFF completion: err=%v output=%q", err, output.String())
				}
				if projections != 1 || f.tasks.restored || f.successorStarts != 1 || f.successorReady != 1 {
					t.Fatalf("committed Product handoff or OFF count: projections=%d", projections)
				}
				if _, statErr := os.Stat(filepath.Join(f.stateDir, UpgradeReceiptSchemaV3+".json")); statErr != nil {
					t.Fatalf("committed receipt lost: %v", statErr)
				}
			}
			probe, acquired, probeErr := api.TryAcquireUpgradeFence(context.Background(), f.stateDir)
			if probeErr != nil || !acquired {
				t.Fatalf("outer fence not settled: %v", probeErr)
			}
			if releaseErr := probe.Release(); releaseErr != nil {
				t.Fatal(releaseErr)
			}
			after, readErr := os.ReadFile(settings)
			if readErr != nil || !bytes.Equal(before, after) {
				t.Fatalf("current policy bytes changed: %v", readErr)
			}
		})
	}
}

func TestAutorunOffProjectionReceivesAllFailuresAndRequiresAbsence(t *testing.T) {
	off, on := false, true
	if err := autostart.ProjectAutorunDisabled(nil, nil, autostart.Options{}); err != nil {
		t.Fatal(err)
	}
	if err := autostart.ProjectAutorunDisabled(&on, nil, autostart.Options{}); err != nil {
		t.Fatal(err)
	}
	deleteErr, readErr := errors.New("delete partially failed"), errors.New("absence unavailable")
	backend := &fakeBackend{disableErr: deleteErr, statusErr: readErr}
	err := autostart.ProjectAutorunDisabled(&off, backend, autostart.Options{})
	if !errors.Is(err, deleteErr) || !errors.Is(err, readErr) || backend.disableCalls != 1 || len(backend.statusCalls) != 1 {
		t.Fatalf("delete/readback outcomes lost: err=%v backend=%+v", err, backend)
	}
	backend.disableErr, backend.statusErr = nil, nil
	backend.statusReturn = autostart.StateEnabledStopped
	if err := autostart.ProjectAutorunDisabled(&off, backend, autostart.Options{}); err == nil {
		t.Fatal("enabled but stopped Task was accepted as autorun OFF")
	}
}

func TestUpgradeDefaultCompletionOutputCompatibility(t *testing.T) {
	for _, tc := range []struct {
		name     string
		writeErr error
		short    bool
	}{
		{name: "short write", short: true},
		{name: "writer error", writeErr: errors.New("stdout unavailable")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newQualifiedUpgradeGUICommandFixture(t)
			useQualifiedUpgradeCommandSuccessorBackend(t, f)
			cmd := newUpgradeCmdReal()
			cmd.SetContext(t.Context())
			cmd.SetErr(io.Discard)
			var attempted string
			cmd.SetOut(upgradeGUICommandWriter(func(p []byte) (int, error) {
				attempted = string(p)
				if tc.short {
					return len(p) - 1, nil
				}
				return 0, tc.writeErr
			}))
			err := runV5UpgradeWindowsWithPathsAndDepsAndInput(cmd, f.candidate, f.target, upgradeGUIFencedDepsForCommand(cmd), f.input)
			if err != nil {
				t.Fatalf("default settled Product result changed on stdout failure: %v", err)
			}
			if attempted != "Upgrade complete.\n" {
				t.Fatalf("default completion attempt=%q", attempted)
			}
			if f.factoryCalls != 1 || f.txn == nil || f.tasks == nil || !f.tasks.closed || f.successorStarts != 1 || f.successorReady != 1 {
				t.Fatalf("Product did not settle once: calls=%d txn=%v tasks=%v", f.factoryCalls, f.txn, f.tasks)
			}
			if _, err := os.Stat(filepath.Join(f.stateDir, UpgradeReceiptSchemaV3+".json")); err != nil {
				t.Fatalf("committed receipt unavailable: %v", err)
			}
		})
	}
}

type upgradeGUICommandLease struct {
	stateDir   string
	released   int
	order      *[]string
	releaseErr error
	owned      gui.OwnedSingleInstanceLease
}

func (l *upgradeGUICommandLease) Release() { _ = l.ReleaseErr() }
func (l *upgradeGUICommandLease) ReleaseErr() error {
	lease, acquired, err := api.TryAcquireUpgradeFence(context.Background(), l.stateDir)
	if acquired {
		_ = lease.Release()
		return errors.New("upgrade fence released before GUI reservation")
	}
	if err != nil {
		return err
	}
	l.released++
	*l.order = append(*l.order, "gui-release")
	if l.owned != nil {
		return errors.Join(l.owned.ReleaseErr(), l.releaseErr)
	}
	return l.releaseErr
}

// Prepared-journal timing and continuing after a reporter failure are covered
// by TestRunInstallUpgradePersistsInitialV3JournalBeforeLifecycleMutation. This
// command boundary owns propagation of that settled result and resource/output
// ordering, independently of the live independent-supervisor admission path.
func TestUpgradeGUICommandFinalizationSettlesBeforeCompletion(t *testing.T) {
	for _, tc := range []struct {
		name                                                                         string
		preparedFailure, priorFailure, projectionFailure, releaseFailure, finalShort bool
		finalErr                                                                     error
	}{
		{name: "settled completion"},
		{name: "prepared output after commit", preparedFailure: true},
		{name: "prepared output and rollback result", preparedFailure: true, priorFailure: true},
		{name: "short final output after commit", finalShort: true},
		{name: "failed final output after commit", finalErr: errors.New("stdout unavailable")},
		{name: "operation policy and release failures remain joined", priorFailure: true, projectionFailure: true, releaseFailure: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stateDir := withTempStateDir(t)
			fence, err := api.AcquireUpgradeFence(t.Context(), stateDir)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := fence.Release(); err != nil {
					t.Error(err)
				}
			})
			leasePath := filepath.Join(stateDir, "gui.pidport")
			ownedLease, err := gui.AcquireSingleInstanceLockOnlyAt(leasePath)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := ownedLease.ReleaseErr(); err != nil {
					t.Error(err)
				}
			})
			var order []string
			lease := &upgradeGUICommandLease{stateDir: stateDir, order: &order, owned: ownedLease}
			var priorErr, projectionErr, releaseErr, preparedErr error
			if tc.priorFailure {
				priorErr = errors.New("settled Product rollback cause")
			}
			if tc.projectionFailure {
				projectionErr = errors.New("autorun OFF readback unavailable")
			}
			if tc.releaseFailure {
				releaseErr = errors.New("GUI release outcome unavailable")
				lease.releaseErr = releaseErr
			}
			if tc.preparedFailure {
				preparedErr = errors.New("prepared stderr unavailable")
			}
			var preparedOutputErr error
			if preparedErr != nil {
				if err := upgradeGUIPreparedStageReporter(upgradeGUIOutputFailure{err: preparedErr}, &preparedOutputErr)(); err != nil {
					t.Fatalf("prepared reporting aborted Product settlement: %v", err)
				}
			}
			cmd := newUpgradeCmdReal()
			var completionAttempt string
			cmd.SetOut(upgradeGUICommandWriter(func(p []byte) (int, error) {
				completionAttempt = string(p)
				order = append(order, "completion-write")
				unheld, err := gui.ProbeSingleInstanceLockUnheld(leasePath)
				if err != nil || !unheld || lease.released != 1 {
					return 0, errors.New("real GUI reservation remains during completion")
				}
				probe, acquired, err := api.TryAcquireUpgradeFence(t.Context(), stateDir)
				if err != nil || !acquired {
					return 0, fmt.Errorf("fence remains during completion: %v", err)
				}
				if err := probe.Release(); err != nil {
					return 0, err
				}
				if tc.finalShort {
					return len(p) - 1, nil
				}
				if tc.finalErr != nil {
					return 0, tc.finalErr
				}
				return len(p), nil
			}))
			const completion = "UPGRADE_GUI_TXN_SETTLED: requested Product transaction complete"
			err = finishV5UpgradeWindowsCommand(cmd, true, completion, errors.Join(priorErr, preparedOutputErr, projectionErr), lease, fence)
			for _, cause := range []error{priorErr, preparedErr, projectionErr, releaseErr, tc.finalErr} {
				if cause != nil && !errors.Is(err, cause) {
					t.Fatalf("finalization lost original cause %v: %v", cause, err)
				}
			}
			if tc.finalShort && !errors.Is(err, io.ErrShortWrite) {
				t.Fatalf("short completion was accepted: %v", err)
			}
			if preparedErr != nil || priorErr != nil || projectionErr != nil || releaseErr != nil {
				if completionAttempt != "" || strings.Join(order, ">") != "gui-release" {
					t.Fatalf("unsettled output/order: output=%q order=%v", completionAttempt, order)
				}
			} else {
				if completionAttempt != completion+"\n" || strings.Join(order, ">") != "gui-release>completion-write" {
					t.Fatalf("settled output/order: output=%q order=%v", completionAttempt, order)
				}
				if tc.finalErr == nil && !tc.finalShort && err != nil {
					t.Fatal(err)
				}
			}
			if lease.released != 1 {
				t.Fatalf("GUI lease release calls=%d", lease.released)
			}
			unheld, probeErr := gui.ProbeSingleInstanceLockUnheld(leasePath)
			if probeErr != nil || !unheld {
				t.Fatalf("finalization left real GUI reservation held: %v", probeErr)
			}
			probe, acquired, probeErr := api.TryAcquireUpgradeFence(t.Context(), stateDir)
			if probeErr != nil || !acquired {
				t.Fatalf("finalization left outer fence held: %v", probeErr)
			}
			if err := probe.Release(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func (w upgradeGUIOutputFailure) Write(p []byte) (int, error) {
	if w.short {
		return len(p) - 1, nil
	}
	return 0, w.err
}

func TestUpgradeGUIOutputFailureAfterProductSettlement(t *testing.T) {
	stageWriteErr := errors.New("prepared output unavailable")
	var recorded error
	prepared := upgradeGUIPreparedStageReporter(upgradeGUIOutputFailure{err: stageWriteErr}, &recorded)
	if err := prepared(); err != nil {
		t.Fatalf("prepared reporting aborts Product: %v", err)
	}
	if !errors.Is(recorded, stageWriteErr) || !strings.Contains(recorded.Error(), "UPGRADE_GUI_STAGE_OUTPUT_UNCONFIRMED") {
		t.Fatalf("prepared output error was not retained: %v", recorded)
	}
	if err := writeUpgradeGUICompletion(upgradeGUIOutputFailure{short: true}, "UPGRADE_GUI_TXN_SETTLED: requested Product transaction complete"); err == nil || !strings.Contains(err.Error(), "UPGRADE_GUI_COMPLETION_OUTPUT_UNCONFIRMED") {
		t.Fatalf("short final completion write was accepted: %v", err)
	}
	if err := writeUpgradeGUICompletion(io.Discard, "UPGRADE_GUI_TXN_SETTLED: requested Product transaction complete"); err != nil {
		t.Fatal(err)
	}
}

type upgradeGUITestLease struct {
	released   int
	releaseErr error
	onRelease  func()
}

func (l *upgradeGUITestLease) Release() { l.released++ }
func (l *upgradeGUITestLease) ReleaseErr() error {
	l.released++
	if l.onRelease != nil {
		l.onRelease()
	}
	return l.releaseErr
}

type upgradeGUITestHeldGeneration struct {
	pid          int
	role         string
	order        *[]string
	terminateErr error
}

func (h *upgradeGUITestHeldGeneration) PID() int                                      { return h.pid }
func (h *upgradeGUITestHeldGeneration) VerifyIdentity(process.PIDIdentityProof) error { return nil }
func (h *upgradeGUITestHeldGeneration) Terminate() (bool, error) {
	*h.order = append(*h.order, "terminate-"+h.role)
	return h.terminateErr == nil, h.terminateErr
}
func (h *upgradeGUITestHeldGeneration) Close() error {
	*h.order = append(*h.order, "close-"+h.role)
	return nil
}

type upgradeGUITestHeldJob struct{ order *[]string }

func (h *upgradeGUITestHeldJob) VerifyIdentity(process.PIDIdentityProof) error { return nil }
func (h *upgradeGUITestHeldJob) InAnyJob() (bool, error)                       { return false, nil }
func (h *upgradeGUITestHeldJob) Close() error {
	*h.order = append(*h.order, "close-supervisor")
	return nil
}

type upgradeGUITestIdentityReader struct{ identity process.PIDHandleIdentity }

func (h upgradeGUITestIdentityReader) Identity() (process.PIDHandleIdentity, error) {
	return h.identity, nil
}

func TestUpgradeGUIHeldIdentityRejectsSubSecondSwap(t *testing.T) {
	started := time.Date(2026, 9, 28, 8, 0, 0, 0, time.UTC)
	target := `C:\product\mcphub.exe`
	base := process.PIDHandleIdentity{PID: 101, ExecutablePath: target, StartedAt: started}
	for _, tc := range []struct {
		name          string
		held, current process.PIDHandleIdentity
		wantErr       bool
	}{
		{name: "stable exact generation", held: base, current: base},
		{name: "nomination changed before hold", held: process.PIDHandleIdentity{PID: 101, ExecutablePath: target, StartedAt: started.Add(500 * time.Millisecond)}, current: base, wantErr: true},
		{name: "PID changed while metadata read", held: base, current: process.PIDHandleIdentity{PID: 101, ExecutablePath: target, StartedAt: started.Add(500 * time.Millisecond)}, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			readCurrent := 0
			_, err := verifyUpgradeGUIHeldIdentity(upgradeGUITestIdentityReader{tc.held}, 101, target, started, func(int) (process.PIDHandleIdentity, error) { readCurrent++; return tc.current, nil })
			if (err != nil) != tc.wantErr {
				t.Fatalf("exact held check=%v, want error=%v", err, tc.wantErr)
			}
			if !tc.wantErr && readCurrent != 1 {
				t.Fatalf("current generation checks=%d", readCurrent)
			}
		})
	}
}

type upgradeGUIAuthorityHold struct {
	identity           process.PIDHandleIdentity
	closed, terminated int
}

func (h *upgradeGUIAuthorityHold) PID() int { return h.identity.PID }
func (h *upgradeGUIAuthorityHold) Identity() (process.PIDHandleIdentity, error) {
	return h.identity, nil
}
func (h *upgradeGUIAuthorityHold) VerifyIdentity(process.PIDIdentityProof) error { return nil }
func (h *upgradeGUIAuthorityHold) Terminate() (bool, error)                      { h.terminated++; return true, nil }
func (h *upgradeGUIAuthorityHold) Close() error                                  { h.closed++; return nil }

type upgradeGUIAuthorityJobHold struct {
	identity              process.PIDHandleIdentity
	closed, queries       int
	member                bool
	queryErr              error
	identityErr, closeErr error
}

func (h *upgradeGUIAuthorityJobHold) Identity() (process.PIDHandleIdentity, error) {
	return h.identity, h.identityErr
}
func (h *upgradeGUIAuthorityJobHold) VerifyIdentity(proof process.PIDIdentityProof) error {
	if proof.PID != h.identity.PID || proof.StartedAt != h.identity.StartedAt.Format(time.RFC3339Nano) {
		return process.ErrProcessIdentityMismatch
	}
	return nil
}
func (h *upgradeGUIAuthorityJobHold) InAnyJob() (bool, error) {
	h.queries++
	return h.member, h.queryErr
}
func (h *upgradeGUIAuthorityJobHold) Close() error { h.closed++; return h.closeErr }
func (h *upgradeGUIAuthorityJobHold) OwnerSID() (string, error) {
	return "", errors.New("unexpected owner SID query")
}
func (h *upgradeGUIAuthorityJobHold) Wait() (process.PIDWaitObservation, error) {
	return process.PIDWaitObservation{}, errors.New("unexpected wait")
}

func syntheticGUICommands(lookup func(int) (process.ProcessIdentity, error)) func(context.Context, []int) (map[int]process.ProcessIdentity, error) {
	return func(_ context.Context, pids []int) (map[int]process.ProcessIdentity, error) {
		rows := make(map[int]process.ProcessIdentity, len(pids))
		for _, pid := range pids {
			row, err := lookup(pid)
			if err != nil {
				return nil, err
			}
			rows[pid] = row
		}
		return rows, nil
	}
}

func TestUpgradeGUIHeldGenerationAuthority(t *testing.T) {
	for _, tc := range []struct {
		name                                                      string
		mutate                                                    func(*upgradeGUIObservationInputs, *upgradeGUIAuthorityHold, *upgradeGUIAuthorityHold, *upgradeGUIAuthorityJobHold, string, time.Time)
		wantGUI, wantTray, wantJob                                int
		wantID                                                    string
		pair                                                      bool
		adopted, driftParent, driftJob, driftIntent, newer, child bool
		cancelPortOwners, cancelRecheck                           bool
		lateCancel, driftGeneration                               bool
		missing, mismatched                                       int
		recheckOnly, wrongChronology                              bool
	}{
		{name: "stable v2 owner and pre-exit recheck", wantGUI: 1, wantTray: 1, wantJob: 1},
		{name: "PortOwners cancellation retains acquired cleanup", cancelPortOwners: true, wantGUI: 1, wantTray: 1, wantJob: 1, wantID: "UPGRADE_GUI_IDENTITY_AMBIGUOUS"},
		{name: "PortOwners recheck cancellation retains acquired cleanup", cancelRecheck: true, wantGUI: 1, wantTray: 1, wantJob: 1},
		{name: "committed adopted older Job supervisor", adopted: true, wantGUI: 1, wantTray: 1, wantJob: 1},
		{name: "committed adopted parent changed", adopted: true, driftParent: true, wantGUI: 1, wantTray: 1, wantJob: 1},
		{name: "committed adopted Job changed", adopted: true, driftJob: true, wantGUI: 1, wantTray: 1, wantJob: 1},
		{name: "committed adopted intent changed", adopted: true, driftIntent: true, wantGUI: 1, wantTray: 1, wantJob: 1},
		{name: "adopted refuses younger Job supervisor", adopted: true, newer: true, wantGUI: 1, wantTray: 1, wantJob: 1, wantID: "UPGRADE_GUI_SUPERVISOR_INDEPENDENCE_UNPROVEN"},
		{name: "adopted refuses GUI parent", adopted: true, child: true, wantGUI: 1, wantTray: 1, wantJob: 1, wantID: "committed adopted supervisor requires"},
		{name: "held younger GUI-child Job pair", pair: true, wantGUI: 1, wantTray: 1, wantJob: 1},
		{name: "missing v2 owner record", mutate: func(in *upgradeGUIObservationInputs, _, _ *upgradeGUIAuthorityHold, _ *upgradeGUIAuthorityJobHold, target string, _ time.Time) {
			in.OwnerPath = func() (string, error) { return filepath.Join(filepath.Dir(target), "absent-owner"), nil }
		}, wantID: "UPGRADE_GUI_IDENTITY_AMBIGUOUS"},
		{name: "legacy owner record", mutate: func(in *upgradeGUIObservationInputs, _, _ *upgradeGUIAuthorityHold, _ *upgradeGUIAuthorityJobHold, target string, _ time.Time) {
			in.OwnerPath = func() (string, error) {
				path := filepath.Join(filepath.Dir(target), "legacy-owner")
				return path, os.WriteFile(path, []byte("101 8721"), 0o600)
			}
		}, wantID: "UPGRADE_GUI_IDENTITY_AMBIGUOUS"},
		{name: "missing GUI hold result", mutate: func(in *upgradeGUIObservationInputs, _, _ *upgradeGUIAuthorityHold, _ *upgradeGUIAuthorityJobHold, _ string, _ time.Time) {
			in.HoldTermination = func(int) (process.HeldPIDGeneration, error) { return nil, nil }
		}, wantID: "UPGRADE_GUI_IDENTITY_AMBIGUOUS"},
		{name: "GUI nomination swapped 500ms before hold", mutate: func(_ *upgradeGUIObservationInputs, guiHold, _ *upgradeGUIAuthorityHold, _ *upgradeGUIAuthorityJobHold, _ string, _ time.Time) {
			guiHold.identity.StartedAt = guiHold.identity.StartedAt.Add(500 * time.Millisecond)
		}, wantGUI: 1, wantID: "UPGRADE_GUI_IDENTITY_AMBIGUOUS"},
		{name: "tray nomination swapped 500ms before hold", mutate: func(_ *upgradeGUIObservationInputs, _, trayHold *upgradeGUIAuthorityHold, _ *upgradeGUIAuthorityJobHold, _ string, _ time.Time) {
			trayHold.identity.StartedAt = trayHold.identity.StartedAt.Add(500 * time.Millisecond)
		}, wantGUI: 1, wantTray: 1, wantID: "UPGRADE_GUI_IDENTITY_AMBIGUOUS"},
		{name: "current GUI generation drifts 500ms during metadata", mutate: func(in *upgradeGUIObservationInputs, _, _ *upgradeGUIAuthorityHold, _ *upgradeGUIAuthorityJobHold, _ string, _ time.Time) {
			old := in.CurrentIdentity
			calls := 0
			in.CurrentIdentity = func(pid int) (process.PIDHandleIdentity, error) {
				id, err := old(pid)
				if pid == 101 {
					calls++
					if calls == 2 {
						id.StartedAt = id.StartedAt.Add(500 * time.Millisecond)
					}
				}
				return id, err
			}
		}, wantGUI: 1, wantID: "UPGRADE_GUI_IDENTITY_AMBIGUOUS"},
		{name: "GUI role contradicts held metadata", mutate: func(in *upgradeGUIObservationInputs, _, _ *upgradeGUIAuthorityHold, _ *upgradeGUIAuthorityJobHold, target string, _ time.Time) {
			original := in.CommandIdentities
			in.CommandIdentities = func(ctx context.Context, pids []int) (map[int]process.ProcessIdentity, error) {
				rows, err := original(ctx, pids)
				row := rows[101]
				row.CommandLine = target + " daemon"
				rows[101] = row
				return rows, err
			}
		}, wantGUI: 1, wantTray: 1, wantJob: 1, wantID: "UPGRADE_GUI_IDENTITY_AMBIGUOUS"},
		{name: "GUI SID contradicts held metadata", mutate: func(in *upgradeGUIObservationInputs, _, _ *upgradeGUIAuthorityHold, _ *upgradeGUIAuthorityJobHold, _ string, _ time.Time) {
			in.SIDMatches = func(pid int) (bool, error) { return pid != 101, nil }
		}, wantGUI: 1, wantID: "UPGRADE_GUI_IDENTITY_AMBIGUOUS"},
		{name: "cancelled metadata after GUI hold", mutate: func(in *upgradeGUIObservationInputs, _, _ *upgradeGUIAuthorityHold, _ *upgradeGUIAuthorityJobHold, _ string, _ time.Time) {
			in.CommandIdentities = func(context.Context, []int) (map[int]process.ProcessIdentity, error) {
				return nil, context.Canceled
			}
		}, wantGUI: 1, wantTray: 1, wantJob: 1, wantID: "UPGRADE_GUI_IDENTITY_AMBIGUOUS"},
		{name: "missing tray row", missing: 102, wantGUI: 1, wantTray: 1, wantJob: 1, wantID: "UPGRADE_GUI_IDENTITY_AMBIGUOUS"},
		{name: "wrong supervisor row PID", mismatched: 100, wantGUI: 1, wantTray: 1, wantJob: 1, wantID: "UPGRADE_GUI_SUPERVISOR_INDEPENDENCE_UNPROVEN"},
		{name: "wrong supervisor chronology before command collection", wrongChronology: true, wantGUI: 1, wantTray: 1, wantJob: 1, wantID: "UPGRADE_GUI_SUPERVISOR_INDEPENDENCE_UNPROVEN"},
		{name: "fresh pre-exit batch missing GUI", recheckOnly: true, missing: 101, wantGUI: 1, wantTray: 1, wantJob: 1, wantID: "UPGRADE_GUI_IDENTITY_AMBIGUOUS"},
		{name: "late successful command set after cancellation", lateCancel: true, wantGUI: 1, wantTray: 1, wantJob: 1, wantID: "UPGRADE_GUI_IDENTITY_AMBIGUOUS"},
		{name: "GUI generation changed while reading commands", driftGeneration: true, wantGUI: 1, wantTray: 1, wantJob: 1, wantID: "UPGRADE_GUI_IDENTITY_AMBIGUOUS"},
		{name: "tray parent contradicts held metadata", mutate: func(in *upgradeGUIObservationInputs, _, _ *upgradeGUIAuthorityHold, _ *upgradeGUIAuthorityJobHold, _ string, _ time.Time) {
			in.ParentPID = func(int) (int, error) { return 999, nil }
		}, wantGUI: 1, wantTray: 1, wantJob: 1, wantID: "UPGRADE_GUI_IDENTITY_AMBIGUOUS"},
		{name: "supervisor sidecar wrong generation", mutate: func(in *upgradeGUIObservationInputs, _, _ *upgradeGUIAuthorityHold, _ *upgradeGUIAuthorityJobHold, _ string, supervisorStart time.Time) {
			old := in.SupervisorOwner
			in.SupervisorOwner = func(path string) (api.SupervisorLockOwner, error) {
				owner, err := old(path)
				owner.StartedAt = supervisorStart.Add(500 * time.Millisecond).Format(time.RFC3339Nano)
				return owner, err
			}
		}, wantGUI: 1, wantTray: 1, wantJob: 1, wantID: "UPGRADE_GUI_SUPERVISOR_INDEPENDENCE_UNPROVEN"},
		{name: "missing supervisor query hold result", mutate: func(in *upgradeGUIObservationInputs, _, _ *upgradeGUIAuthorityHold, _ *upgradeGUIAuthorityJobHold, _ string, _ time.Time) {
			in.HoldJob = func(int) (process.HeldPIDJobObservation, error) { return nil, nil }
		}, wantGUI: 1, wantTray: 1, wantID: "UPGRADE_GUI_SUPERVISOR_INDEPENDENCE_UNPROVEN"},
		{name: "ordinary admission refuses older adopted Job supervisor", mutate: func(in *upgradeGUIObservationInputs, _, _ *upgradeGUIAuthorityHold, job *upgradeGUIAuthorityJobHold, _ string, _ time.Time) {
			job.member = true
			in.ParentPID = func(pid int) (int, error) {
				if pid == 100 {
					return 77, nil
				}
				return 101, nil
			}
		}, wantGUI: 1, wantTray: 1, wantJob: 1, wantID: "UPGRADE_GUI_SUPERVISOR_INDEPENDENCE_UNPROVEN"},
		{name: "supervisor Job owned", mutate: func(_ *upgradeGUIObservationInputs, _, _ *upgradeGUIAuthorityHold, job *upgradeGUIAuthorityJobHold, _ string, _ time.Time) {
			job.member = true
			job.closeErr = os.ErrPermission
		}, wantGUI: 1, wantTray: 1, wantJob: 1, wantID: "UPGRADE_GUI_SUPERVISOR_INDEPENDENCE_UNPROVEN"},
		{name: "supervisor Job unknown", mutate: func(_ *upgradeGUIObservationInputs, _, _ *upgradeGUIAuthorityHold, job *upgradeGUIAuthorityJobHold, _ string, _ time.Time) {
			job.queryErr = os.ErrPermission
		}, wantGUI: 1, wantTray: 1, wantJob: 1, wantID: "UPGRADE_GUI_SUPERVISOR_INDEPENDENCE_UNPROVEN"},
		{name: "process inventory unavailable", mutate: func(in *upgradeGUIObservationInputs, _, _ *upgradeGUIAuthorityHold, _ *upgradeGUIAuthorityJobHold, _ string, _ time.Time) {
			in.ListProcesses = func(context.Context, []string) ([]api.ProcessInfo, error) { return nil, os.ErrPermission }
		}, wantID: "UPGRADE_GUI_DUPLICATE"},
		{name: "failure after GUI hold", mutate: func(in *upgradeGUIObservationInputs, _, _ *upgradeGUIAuthorityHold, _ *upgradeGUIAuthorityJobHold, _ string, _ time.Time) {
			lookup := in.CurrentIdentity
			in.CurrentIdentity = func(pid int) (process.PIDHandleIdentity, error) {
				if pid == 102 {
					return process.PIDHandleIdentity{}, os.ErrPermission
				}
				return lookup(pid)
			}
		}, wantGUI: 1, wantID: "UPGRADE_GUI_IDENTITY_AMBIGUOUS"},
		{name: "failure after tray hold", mutate: func(in *upgradeGUIObservationInputs, _, _ *upgradeGUIAuthorityHold, _ *upgradeGUIAuthorityJobHold, _ string, _ time.Time) {
			in.ParentPID = func(int) (int, error) { return 0, os.ErrPermission }
		}, wantGUI: 1, wantTray: 1, wantID: "UPGRADE_GUI_IDENTITY_AMBIGUOUS"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			stateDir := withTempStateDir(t)
			target := filepath.Join(t.TempDir(), "mcphub.exe")
			ownerPath := filepath.Join(stateDir, "test-gui-pidport")
			t.Logf("A_TEST_STATE_DIR=%s OWNER_RECORD=%s TARGET=%s", stateDir, ownerPath, target)
			guiStart := time.Date(2026, 9, 28, 8, 0, 0, 0, time.UTC)
			trayStart := guiStart.Add(time.Second)
			supervisorStart := guiStart.Add(-time.Hour)
			if tc.pair || tc.newer {
				supervisorStart = guiStart.Add(2 * time.Second)
			}
			record := gui.GUIOwnerRecord{Version: 2, State: "active", PID: 101, StartTime: guiStart, Port: 8721, Generation: "test-owned-v2"}
			raw, err := json.Marshal(record)
			if err != nil {
				t.Fatal(err)
			}
			writeStateSidecarBytes(t, ownerPath, raw)
			guiHold := &upgradeGUIAuthorityHold{identity: process.PIDHandleIdentity{PID: 101, ExecutablePath: target, StartedAt: guiStart}}
			trayHold := &upgradeGUIAuthorityHold{identity: process.PIDHandleIdentity{PID: 102, ExecutablePath: target, StartedAt: trayStart}}
			jobHold := &upgradeGUIAuthorityJobHold{identity: process.PIDHandleIdentity{PID: 100, ExecutablePath: target, StartedAt: supervisorStart}}
			base := map[int]process.PIDHandleIdentity{101: guiHold.identity, 102: trayHold.identity, 100: jobHold.identity}
			inventoryCalls := 0
			guiRow := api.ProcessInfo{PID: 101, Cmdline: target + " gui"}
			trayRow := api.ProcessInfo{PID: 102, Cmdline: target + " tray"}
			inventoryRows := []api.ProcessInfo{guiRow, trayRow}
			inventory := func(received context.Context, patterns []string) ([]api.ProcessInfo, error) {
				if received != ctx || len(patterns) != 1 || patterns[0] != "mcphub.exe" {
					t.Fatal("expected the existing mcphub.exe inventory under the caller context")
				}
				inventoryCalls++
				return inventoryRows, nil
			}
			inputs := upgradeGUIObservationInputs{
				OwnerPath:        func() (string, error) { return ownerPath, nil },
				VerifyListener:   func(context.Context, string, int, int) error { return nil },
				ProbeLeaseUnheld: func(string) (bool, error) { return false, nil },
				FindGUIs: func(ctx context.Context, target string) ([]api.ProcessInfo, error) {
					rows, err := inventory(ctx, []string{"mcphub.exe"})
					var guis []api.ProcessInfo
					for _, row := range rows {
						if cmdlineIsGUIOnTarget(row.Cmdline, target) {
							guis = append(guis, row)
						}
					}
					return guis, err
				},
				ListProcesses: inventory,
				HoldTermination: func(pid int) (process.HeldPIDGeneration, error) {
					if pid == 101 {
						return guiHold, nil
					}
					if pid == 102 {
						return trayHold, nil
					}
					return nil, os.ErrNotExist
				},
				HoldJob: func(pid int) (process.HeldPIDJobObservation, error) {
					if pid != 100 {
						return nil, os.ErrNotExist
					}
					return jobHold, nil
				},
				CurrentIdentity: func(pid int) (process.PIDHandleIdentity, error) {
					id, ok := base[pid]
					if !ok {
						return id, os.ErrNotExist
					}
					return id, nil
				},
				CommandIdentities: syntheticGUICommands(func(pid int) (process.ProcessIdentity, error) {
					id, ok := base[pid]
					if !ok {
						return process.ProcessIdentity{}, os.ErrNotExist
					}
					role := map[int]string{100: "supervise", 101: "gui", 102: "tray"}[pid]
					return process.ProcessIdentity{PID: pid, ExecutablePath: target, CommandLine: target + " " + role, CreationDateUnix: id.StartedAt.Unix()}, nil
				}),
				SIDMatches: func(int) (bool, error) { return true, nil },
				ParentPID:  func(int) (int, error) { return 101, nil },
				SupervisorOwner: func(string) (api.SupervisorLockOwner, error) {
					return api.SupervisorLockOwner{PID: 100, StartedAt: supervisorStart.Format(time.RFC3339Nano)}, nil
				},
				TaskActions: func(context.Context, string) ([]upgradeGUITaskAction, error) {
					return []upgradeGUITaskAction{{Name: "\\mcphub-test", Command: target, XMLSHA256: [32]byte{1}}}, nil
				},
				PortOwners: func(context.Context, string, string, int) ([32]byte, []windowsProductIntentPortV1, []upgradeGUIPortOwner, error) {
					return [32]byte{1}, []windowsProductIntentPortV1{{TaskName: "\\mcphub-test", Port: 9137}}, []upgradeGUIPortOwner{{TaskName: "\\mcphub-test", Port: 9137, PID: 104, ParentPID: 100, StartedAt: supervisorStart}}, nil
				},
			}
			cancelPrimary, cancelCleanup := errors.New("PRIVATE_PORT_PRIMARY"), errors.New("PRIVATE_PORT_CLOSE")
			cancelHold := &upgradeGUIAuthorityJobHold{closeErr: cancelCleanup}
			if tc.cancelPortOwners || tc.cancelRecheck {
				basis := &pendingRuntimeReceiving{intentSHA256: strings.Repeat("a", 64), stopSHA256: strings.Repeat("b", 64), guiSHA256: strings.Repeat("c", 64), observedAt: guiStart}
				inputs.PendingRuntime = basis
				originalPorts, calls := inputs.PortOwners, 0
				inputs.PortOwners = func(probeCtx context.Context, sd, target string, pid int) ([32]byte, []windowsProductIntentPortV1, []upgradeGUIPortOwner, error) {
					calls++
					if tc.cancelPortOwners || calls > 1 {
						failure := pendingRuntimeCloseError(cancelPrimary, basis, cancelHold.Close())
						cancel()
						return [32]byte{}, nil, nil, failure
					}
					return originalPorts(probeCtx, sd, target, pid)
				}
			}
			if tc.mutate != nil {
				tc.mutate(&inputs, guiHold, trayHold, jobHold, target, supervisorStart)
			}
			commands, commandCalls := inputs.CommandIdentities, 0
			inputs.CommandIdentities = func(received context.Context, pids []int) (map[int]process.ProcessIdentity, error) {
				commandCalls++
				if received != ctx || len(pids) != 3 || pids[0] != 101 || pids[1] != 102 || pids[2] != 100 {
					t.Fatal("expected one command set for the three held roles under the caller context")
				}
				rows, err := commands(received, pids)
				if !tc.recheckOnly || commandCalls > 1 {
					if tc.missing != 0 {
						delete(rows, tc.missing)
					}
					if tc.mismatched != 0 {
						row := rows[tc.mismatched]
						row.PID++
						rows[tc.mismatched] = row
					}
				}
				if tc.lateCancel {
					cancel()
				}
				if tc.driftGeneration {
					guiHold.identity.StartedAt = guiHold.identity.StartedAt.Add(500 * time.Millisecond)
				}
				return rows, err
			}
			if tc.wrongChronology {
				inputs.SupervisorOwner = func(string) (api.SupervisorLockOwner, error) {
					return api.SupervisorLockOwner{PID: 100, StartedAt: guiStart.Format(time.RFC3339Nano)}, nil
				}
			}
			if tc.pair || tc.adopted {
				jobHold.member = true
			}
			if tc.adopted && !tc.child {
				inputs.ParentPID = func(pid int) (int, error) {
					if pid == 100 {
						return 77, nil
					}
					return 101, nil
				}
			}
			if tc.adopted && tc.wantID == "" {
				held, err := observeUpgradeGUIHeldTopologyWithInputsMode(ctx, stateDir, target, inputs, upgradeGUICommittedAdopted)
				if err != nil {
					t.Fatal(err)
				}
				defer func() {
					if err := held.Close(); err != nil || guiHold.closed != 1 || trayHold.closed != 1 || jobHold.closed != 1 {
						t.Fatalf("adopted cleanup: %v", err)
					}
				}()
				if validateUpgradeGUIIdentitySnapshot(held.Identity) == nil || validateUpgradeGUIOwnedPairIdentitySnapshot(held.Identity) == nil {
					t.Fatal("committed adopted owner admitted as ordinary topology")
				}
				if err := recheckUpgradeGUIBeforeExit(ctx, held); err == nil {
					t.Fatal("ordinary pre-exit admitted the repair topology")
				}
				if err := recheckUpgradeGUIIncumbent(ctx, held); err != nil {
					t.Fatal(err)
				}
				if tc.driftParent {
					held.inputs.ParentPID = func(int) (int, error) { return 78, nil }
				}
				if tc.driftJob {
					jobHold.member = false
				}
				if tc.driftIntent {
					held.IntentHash[0]++
				}
				if tc.driftParent || tc.driftJob || tc.driftIntent {
					if err := recheckUpgradeGUIIncumbent(ctx, held); err == nil || guiHold.terminated+trayHold.terminated != 0 {
						t.Fatal("metadata drift reached GUI termination")
					}
					return
				}
				check := held.inputs.CommandIdentities
				held.inputs.CommandIdentities = func(ctx context.Context, pids []int) (map[int]process.ProcessIdentity, error) {
					if len(pids) != 1 || pids[0] != 100 {
						t.Fatal("post-exit command proof must target the surviving original supervisor")
					}
					return commands(ctx, pids)
				}
				held.inputs.FindGUIs = func(context.Context, string) ([]api.ProcessInfo, error) { return nil, nil }
				held.inputs.ListProcesses = func(context.Context, []string) ([]api.ProcessInfo, error) { return nil, nil }
				if err := recheckCommittedAdoptedSupervisor(ctx, held); err != nil || jobHold.queries != 3 {
					t.Fatalf("retained post-exit supervisor proof=%v calls=%d", err, jobHold.queries)
				}
				held.inputs.CommandIdentities = check
				held.inputs.ParentPID = func(int) (int, error) { return 101, nil }
				if err := recheckCommittedAdoptedSupervisor(ctx, held); err == nil || jobHold.queries != 4 {
					t.Fatal("post-exit supervisor drift escaped observation")
				}
				return
			}
			if tc.wantID == "" {
				var held *upgradeGUIHeldTopology
				var err error
				if tc.pair {
					held, err = observeUpgradeGUIOwnedPairHeldTopologyWithInputs(ctx, stateDir, target, inputs)
				} else {
					held, err = observeUpgradeGUIHeldTopologyWithInputs(ctx, stateDir, target, inputs)
				}
				if err != nil {
					t.Fatal(err)
				}
				if inventoryCalls != 1 {
					t.Errorf("admission took %d process inventories, want one fresh GUI/tray census", inventoryCalls)
				}
				recheckErr := recheckUpgradeGUIBeforeExit(ctx, held)
				if tc.cancelRecheck {
					if !errors.Is(recheckErr, context.Canceled) || !errors.Is(recheckErr, cancelPrimary) || !errors.Is(recheckErr, cancelCleanup) || !pendingRuntimeStopsRecovery(recheckErr) || cancelHold.closed != 1 {
						t.Fatalf("cancelled recheck lost acquired outcomes: %v", recheckErr)
					}
				} else if recheckErr != nil {
					t.Fatalf("stable v2 pre-exit recheck: %v", recheckErr)
				}
				if inventoryCalls != 2 {
					t.Errorf("admission and pre-exit took %d inventories, want one fresh census per observation", inventoryCalls)
				}
				if !tc.cancelRecheck {
					inventoryRows = nil
					if err := recheckUpgradeGUIAndTrayAbsent(ctx, held); err != nil || inventoryCalls != 3 {
						t.Errorf("post-exit absence=%v, total inventories=%d, want nil and three", err, inventoryCalls)
					}
					for _, relaunched := range []api.ProcessInfo{guiRow, trayRow} {
						inventoryRows = []api.ProcessInfo{relaunched}
						before := inventoryCalls
						err := recheckUpgradeGUIAndTrayAbsent(ctx, held)
						if err == nil || !strings.Contains(err.Error(), "UPGRADE_GUI_RELAUNCH_RACE") || inventoryCalls != before+1 {
							t.Errorf("post-exit PID %d refusal=%v, inventories=%d", relaunched.PID, err, inventoryCalls-before)
						}
					}
					held.inputs.ListProcesses = func(context.Context, []string) ([]api.ProcessInfo, error) {
						cancel()
						return nil, os.ErrPermission
					}
					if err := recheckUpgradeGUIAndTrayAbsent(ctx, held); !errors.Is(err, context.Canceled) || !errors.Is(err, os.ErrPermission) || !errors.Is(err, api.ErrProbeTimeout) {
						t.Errorf("post-exit inventory lost cancellation or collector failure: %v", err)
					}
				}
				if err := held.Close(); err != nil {
					t.Fatal(err)
				}
				if commandCalls != 2 {
					t.Fatalf("command set calls=%d, want one at admission and another before exit", commandCalls)
				}
				if jobHold.queries != 2 {
					t.Fatalf("stable same-handle Job query count=%d, want admission and recheck", jobHold.queries)
				}
			} else {
				terminates, reserves := 0, 0
				_, err := exitAndReserveUpgradeGUIWithOps(ctx, stateDir, target, upgradeGUIExitOps{
					Observe: func(ctx context.Context, sd, target string) (*upgradeGUIHeldTopology, error) {
						if tc.adopted {
							return observeUpgradeGUIHeldTopologyWithInputsMode(ctx, sd, target, inputs, upgradeGUICommittedAdopted)
						}
						return observeUpgradeGUIHeldTopologyWithInputs(ctx, sd, target, inputs)
					},
					PreExitCheck:  recheckUpgradeGUIBeforeExit,
					Reserve:       func(string) (gui.OwnedSingleInstanceLease, error) { reserves++; return &upgradeGUITestLease{}, nil },
					PostExitCheck: func(context.Context, *upgradeGUIHeldTopology) error { return nil },
				})
				terminates = guiHold.terminated + trayHold.terminated
				if err == nil || !strings.Contains(err.Error(), tc.wantID) || terminates != 0 || reserves != 0 {
					t.Fatalf("refusal=%v terminations=%d reservations=%d", err, terminates, reserves)
				}
				if (tc.wrongChronology && commandCalls != 0) || (tc.recheckOnly && commandCalls != 2) ||
					(!tc.recheckOnly && !tc.wrongChronology && (tc.missing != 0 || tc.mismatched != 0) && commandCalls != 1) {
					t.Fatalf("unexpected command set calls: %d", commandCalls)
				}
				if jobHold.closeErr != nil && (!errors.Is(err, errUpgradeGUIObservationRelease) || !errors.Is(err, jobHold.closeErr)) {
					t.Fatal("admission failure dropped the acquired release failure")
				}
				if tc.lateCancel && !errors.Is(err, context.Canceled) {
					t.Fatalf("lost command cancellation: %v", err)
				}
				if tc.cancelPortOwners && (!errors.Is(err, context.Canceled) || !errors.Is(err, cancelPrimary) || !errors.Is(err, cancelCleanup) || !pendingRuntimeStopsRecovery(err) || cancelHold.closed != 1) {
					t.Fatalf("cancelled initial PortOwners lost acquired outcomes: %v", err)
				}
			}
			if guiHold.closed != tc.wantGUI || trayHold.closed != tc.wantTray || jobHold.closed != tc.wantJob {
				t.Fatalf("held cleanup gui=%d tray=%d supervisor=%d, want %d/%d/%d", guiHold.closed, trayHold.closed, jobHold.closed, tc.wantGUI, tc.wantTray, tc.wantJob)
			}
			if jobHold.queries > 0 && tc.wantJob != 1 {
				t.Fatalf("Job query without held supervisor: %d", jobHold.queries)
			}
		})
	}
}

func TestCommittedAdoptedObservationRetainsForwardGuards(t *testing.T) {
	fixture, _, _ := committedRecoveryFixture(t)
	req := windowsProductRecoveryRequest{StateDir: fixture.stateDir, Context: context.Background()}
	bindAdoptedSupervisorRepairObservation(&req)
	for _, change := range []string{"wrong phase", "different Product"} {
		t.Run(change, func(t *testing.T) {
			journal := fixture.journal
			want := "no committed GUI-owned obligation"
			if change == "wrong phase" {
				journal.Phase = WindowsProductRecoveryPrepared
			} else {
				journal.Product.NewSHA256 = strings.Repeat("0", 64)
				want = "committed Product readback differs"
			}
			err := req.RestoreSettledGUI(journal)
			if !errors.Is(err, ErrWindowsProductRecoveryPending) || !strings.Contains(err.Error(), want) {
				t.Fatalf("repair observation missed guard: %v", err)
			}
		})
	}
	for _, phase := range []WindowsProductRecoveryPhase{WindowsProductRecoveryCommitDecided, WindowsProductRecoverySettledCommit} {
		t.Run(string(phase), func(t *testing.T) {
			journal := fixture.journal
			journal.Phase = phase
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			observations := 0
			err := checkGUIOwnedForwardWithObserver(ctx, journal, func() error {
				t.Fatal("observation released the GUI lease")
				return nil
			}, func(limit context.Context) error {
				observations++
				if _, bounded := limit.Deadline(); !bounded {
					t.Fatal("committed GUI proof lost its owner deadline")
				}
				cancel()
				return nil
			}, false)
			if observations != 1 || !errors.Is(err, context.Canceled) || !errors.Is(err, ErrWindowsProductRecoveryPending) {
				t.Fatalf("late cancellation or observer count lost: calls=%d err=%v", observations, err)
			}
		})
	}
}

func TestUpgradeGUIObservationReleaseStopsForwardHealth(t *testing.T) {
	primary := errors.New("UPGRADE_GUI_TASK_DRIFT: private observation")
	cleanup := errors.New("private handle cleanup")
	if err := (&upgradeGUIHeldTopology{Supervisor: &upgradeGUIAuthorityJobHold{}}).Close(); err != nil {
		t.Fatalf("clean release failed: %v", err)
	}
	for _, first := range []bool{true, false} {
		t.Run(fmt.Sprintf("initial=%t", first), func(t *testing.T) {
			hold := &upgradeGUIAuthorityJobHold{closeErr: cleanup}
			held := &upgradeGUIHeldTopology{Supervisor: hold}
			observations := 0
			observe := func() error {
				observations++
				if observations > 1 {
					t.Fatal("cleanup failure was polled again")
				}
				return errors.Join(primary, held.Close())
			}
			var err error
			if first {
				fixture, _, _ := committedRecoveryFixture(t)
				prev := findRunningGUIsOnTargetFn
				t.Cleanup(func() { findRunningGUIsOnTargetFn = prev })
				findRunningGUIsOnTargetFn = func(string) ([]api.ProcessInfo, error) {
					t.Fatal("release failure triggered a relaunch probe")
					return nil, nil
				}
				err = restoreGUIOwnedForwardWithObserver(context.Background(), fixture.journal, func() error {
					t.Fatal("release failure transferred GUI reservation")
					return nil
				}, func(context.Context) error { return observe() })
			} else {
				ctx, cancel := context.WithCancel(context.Background())
				cancel()
				err = waitUpgradeGUIForwardHealth(ctx, observe)
			}
			if observations != 1 || hold.closed != 1 || !errors.Is(err, errUpgradeGUIObservationRelease) ||
				!errors.Is(err, primary) || !errors.Is(err, cleanup) || !errors.Is(err, ErrWindowsProductRecoveryPending) ||
				errors.Is(err, context.Canceled) || strings.Contains(err.Error(), "private") {
				t.Fatalf("release classification lost: observations=%d closes=%d err=%v", observations, hold.closed, err)
			}
		})
	}
}

func TestUpgradeGUIHeldGenerationAuthorityIncompleteInputsRefuseBeforeReads(t *testing.T) {
	reads := 0
	in := upgradeGUIObservationInputs{OwnerPath: func() (string, error) { reads++; return "", nil }}
	_, err := observeUpgradeGUIHeldTopologyWithInputs(context.Background(), t.TempDir(), filepath.Join(t.TempDir(), "mcphub.exe"), in)
	if err == nil || !strings.Contains(err.Error(), "UPGRADE_GUI_IDENTITY_AMBIGUOUS") || reads != 0 {
		t.Fatalf("partial observer inputs=(%v), production read count=%d", err, reads)
	}
}

func TestUpgradeGUIHeldExitTargetsOnlyGUIAndTray(t *testing.T) {
	for _, tc := range []struct {
		name          string
		preErr        error
		jobOwned      bool
		younger       bool
		stageErr      error
		guiErr        error
		wantTerminate int
	}{
		{name: "exact target", wantTerminate: 2},
		{name: "pre-exit drift", preErr: os.ErrPermission},
		{name: "job-owned supervisor", jobOwned: true},
		{name: "younger job-owned supervisor", jobOwned: true, younger: true},
		{name: "stage write failure", stageErr: os.ErrPermission},
		{name: "GUI terminate failure", guiErr: os.ErrPermission, wantTerminate: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var order []string
			identity := upgradeGUIIdentitySnapshot{
				Target:             `C:\\product\\mcphub.exe`,
				GUI:                upgradeGUIProcessIdentity{PID: 101, Role: "gui", Image: `C:\\product\\mcphub.exe`, StartedAt: time.Date(2026, 9, 28, 8, 0, 0, 0, time.UTC), SameUser: true},
				Tray:               upgradeGUIProcessIdentity{PID: 102, Role: "tray", Image: `C:\\product\\mcphub.exe`, StartedAt: time.Date(2026, 9, 28, 8, 0, 1, 0, time.UTC), ParentPID: 101, SameUser: true},
				Supervisor:         upgradeGUIProcessIdentity{PID: 100, Role: "supervise", Image: `C:\\product\\mcphub.exe`, StartedAt: time.Date(2026, 9, 28, 7, 0, 0, 0, time.UTC), SameUser: true},
				SupervisorInAnyJob: tc.jobOwned,
			}
			if tc.younger {
				identity.Supervisor.StartedAt = identity.GUI.StartedAt.Add(time.Second)
				identity.Supervisor.ParentPID = identity.GUI.PID
			}
			lease := &upgradeGUITestLease{}
			gotLease, err := exitAndReserveUpgradeGUIWithOps(context.Background(), "state", identity.Target, upgradeGUIExitOps{
				Observe: func(context.Context, string, string) (*upgradeGUIHeldTopology, error) {
					return &upgradeGUIHeldTopology{
						Identity: identity, PidportPath: "pidport",
						GUI:        &upgradeGUITestHeldGeneration{pid: 101, role: "GUI", order: &order, terminateErr: tc.guiErr},
						Tray:       &upgradeGUITestHeldGeneration{pid: 102, role: "tray", order: &order},
						Supervisor: &upgradeGUITestHeldJob{order: &order},
					}, nil
				},
				PreExitCheck:    func(context.Context, *upgradeGUIHeldTopology) error { order = append(order, "pre"); return tc.preErr },
				OnExitRequested: func() error { order = append(order, "stage"); return tc.stageErr },
				Reserve: func(string) (gui.OwnedSingleInstanceLease, error) {
					order = append(order, "reserve")
					return lease, nil
				},
				PostExitCheck: func(context.Context, *upgradeGUIHeldTopology) error { order = append(order, "post"); return nil },
			})
			terminations := 0
			for _, step := range order {
				if strings.HasPrefix(step, "terminate-") {
					terminations++
				}
			}
			if terminations != tc.wantTerminate {
				t.Fatalf("order=%v, want %d terminations", order, tc.wantTerminate)
			}
			if tc.wantTerminate == 2 {
				if err != nil || gotLease != lease || strings.Join(order[:5], ",") != "pre,stage,terminate-GUI,terminate-tray,reserve" {
					t.Fatalf("held exit=(%v,%v), order=%v", gotLease, err, order)
				}
				if releaseErr := gotLease.ReleaseErr(); releaseErr != nil {
					t.Fatal(releaseErr)
				}
			} else if err == nil || gotLease != nil {
				t.Fatalf("refused exit=(%v,%v)", gotLease, err)
			}
			for _, required := range []string{"close-GUI", "close-tray", "close-supervisor"} {
				found := false
				for _, step := range order {
					if step == required {
						found = true
					}
				}
				if !found {
					t.Fatalf("handle %s not closed: %v", required, order)
				}
			}
		})
	}
}

func TestUpgradeGUIOwnedPairIdentityRequiresExactChildJobTopology(t *testing.T) {
	base := upgradeGUIIdentitySnapshot{
		Target:             `C:\product\mcphub.exe`,
		GUI:                upgradeGUIProcessIdentity{PID: 101, Role: "gui", Image: `C:\product\mcphub.exe`, StartedAt: time.Date(2026, 9, 28, 8, 0, 0, 0, time.UTC), SameUser: true},
		Tray:               upgradeGUIProcessIdentity{PID: 102, Role: "tray", Image: `C:\product\mcphub.exe`, StartedAt: time.Date(2026, 9, 28, 8, 0, 1, 0, time.UTC), ParentPID: 101, SameUser: true},
		Supervisor:         upgradeGUIProcessIdentity{PID: 103, Role: "supervise", Image: `C:\product\mcphub.exe`, StartedAt: time.Date(2026, 9, 28, 8, 0, 2, 0, time.UTC), ParentPID: 101, SameUser: true},
		SupervisorInAnyJob: true,
	}
	for _, tc := range []struct {
		name      string
		change    func(*upgradeGUIIdentitySnapshot)
		wantError bool
	}{
		{name: "exact GUI child Job pair"},
		{name: "independent supervisor", change: func(s *upgradeGUIIdentitySnapshot) { s.SupervisorInAnyJob = false }, wantError: true},
		{name: "wrong supervisor parent", change: func(s *upgradeGUIIdentitySnapshot) { s.Supervisor.ParentPID = 999 }, wantError: true},
		{name: "older supervisor", change: func(s *upgradeGUIIdentitySnapshot) { s.Supervisor.StartedAt = s.GUI.StartedAt.Add(-time.Second) }, wantError: true},
		{name: "foreign supervisor image", change: func(s *upgradeGUIIdentitySnapshot) { s.Supervisor.Image = `C:\foreign\mcphub.exe` }, wantError: true},
		{name: "different user", change: func(s *upgradeGUIIdentitySnapshot) { s.Supervisor.SameUser = false }, wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			identity := base
			if tc.change != nil {
				tc.change(&identity)
			}
			if err := validateUpgradeGUIOwnedPairIdentitySnapshot(identity); (err != nil) != tc.wantError {
				t.Fatalf("pair identity error=%v, wantError=%v", err, tc.wantError)
			}
		})
	}
}

func TestUpgradeGUIOwnedPairPreparePersistsLivePreimage(t *testing.T) {
	f := newUpgradeGUICommandC3Fixture(t)
	txn, err := newWindowsProductTxnFn(windowsProductTxnRequest{JournalAllowance: productJournalFixtureAllowance(),
		Context: context.Background(), StateDir: f.stateDir, ProductPath: f.target,
		LegacyWindowlessPath: filepath.Join(filepath.Dir(f.target), "mcphub-windowless.exe"),
		StagedProduct:        f.candidate, Mode: WindowsProductPairModeUpgrade,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer txn.Close()
	guiStart := time.Date(2026, 9, 28, 8, 0, 0, 0, time.UTC)
	held := &upgradeGUIHeldTopology{
		SupervisorOwner: api.SupervisorLockOwner{PID: 103, StartedAt: guiStart.Add(2 * time.Second).Format(time.RFC3339Nano)},
		Identity: upgradeGUIIdentitySnapshot{
			Target:             f.target,
			GUI:                upgradeGUIProcessIdentity{PID: 101, Role: "gui", Image: f.target, StartedAt: guiStart, SameUser: true},
			Tray:               upgradeGUIProcessIdentity{PID: 102, Role: "tray", Image: f.target, StartedAt: guiStart.Add(time.Second), ParentPID: 101, SameUser: true},
			Supervisor:         upgradeGUIProcessIdentity{PID: 103, Role: "supervise", Image: f.target, StartedAt: guiStart.Add(2 * time.Second), ParentPID: 101, SameUser: true},
			SupervisorInAnyJob: true,
		},
		FrozenPorts: []windowsProductIntentPortV1{{TaskName: `\mcphub-running`, Port: 9137, ArgvSHA256: strings.Repeat("a", 64)}, {TaskName: `\mcphub-stopped`, Port: 9138, ArgvSHA256: strings.Repeat("b", 64)}},
		PortOwners:  []upgradeGUIPortOwner{{TaskName: `\mcphub-running`, Port: 9137, PID: 104, ParentPID: 103, StartedAt: guiStart.Add(3 * time.Second), ArgvSHA256: strings.Repeat("a", 64)}, {TaskName: `\mcphub-stopped`, Port: 9138}},
	}
	if err := prepareUpgradeGUIOwnedPairTransaction(txn, held); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(f.stateDir, WindowsProductRecoveryFileLeafV3))
	if err != nil {
		t.Fatal(err)
	}
	journal, err := decodeWindowsProductRecoveryJournalV3(raw)
	if err != nil {
		t.Fatal(err)
	}
	if journal.Phase != WindowsProductRecoveryGUIOwnedStopPending || journal.PriorFleetReaped ||
		journal.PreSettlement == nil || journal.PreSettlement.GUIOwner != windowsProductGUIOwnerConfirmedPresent ||
		journal.PreSettlement.Supervisor.Generation == nil || journal.PreSettlement.Supervisor.Generation.PID != 103 ||
		len(journal.PreSettlement.Ports) != 2 || journal.PreSettlement.Ports[0].PrePID != 104 || journal.PreSettlement.Ports[1].PreState != windowsProductPortUnbound ||
		len(journal.FrozenPorts) != 2 {
		t.Fatalf("incomplete read-back GUI-owned V3 preimage: %+v", journal)
	}
}

func TestUpgradeGUIOwnedPriorHealthRejectsLivenessWithoutFrozenFleet(t *testing.T) {
	journal := windowsProductRecoveryJournalV3{
		FrozenPorts: []api.SupervisorFrozenPort{{TaskName: `\mcphub-running`, Port: 9137, ArgvSHA256: strings.Repeat("a", 64)}, {TaskName: `\mcphub-stopped`, Port: 9138, ArgvSHA256: strings.Repeat("b", 64)}},
		PreSettlement: &windowsProductPreSettlementV3{GUIOwner: windowsProductGUIOwnerConfirmedPresent,
			Ports: []windowsProductPortSettlementV1{{TaskName: `\mcphub-running`, Port: 9137, PreState: windowsProductPortCanonicalOwned, PrePID: 104}, {TaskName: `\mcphub-stopped`, Port: 9138, PreState: windowsProductPortUnbound}}},
		Tasks: WindowsProductPairTaskRecovery{Backups: []WindowsProductPairTaskBackup{{TaskName: `\mcphub-gui`, SHA256: strings.Repeat("c", 64)}}},
	}
	held := &upgradeGUIHeldTopology{
		Identity:    upgradeGUIIdentitySnapshot{Target: `C:\product\mcphub.exe`, GUI: upgradeGUIProcessIdentity{PID: 101}, Tray: upgradeGUIProcessIdentity{PID: 102}, Supervisor: upgradeGUIProcessIdentity{PID: 103}},
		TaskActions: []upgradeGUITaskAction{{Name: `\mcphub-gui`, XMLSHA256: [32]byte{0xcc}}},
		FrozenPorts: []windowsProductIntentPortV1{{TaskName: `\mcphub-running`, Port: 9137, ArgvSHA256: strings.Repeat("a", 64)}, {TaskName: `\mcphub-stopped`, Port: 9138, ArgvSHA256: strings.Repeat("b", 64)}},
		PortOwners:  []upgradeGUIPortOwner{{TaskName: `\mcphub-running`, Port: 9137, PID: 204, ParentPID: 103, ArgvSHA256: strings.Repeat("a", 64)}, {TaskName: `\mcphub-stopped`, Port: 9138}},
	}
	journal.PreSettlement.Ports[0], journal.PreSettlement.Ports[1] = journal.PreSettlement.Ports[1], journal.PreSettlement.Ports[0]
	journal.Tasks.Backups[0].SHA256 = strings.Repeat("c", 64)
	for i := range held.TaskActions[0].XMLSHA256 {
		held.TaskActions[0].XMLSHA256[i] = 0xcc
	}
	if err := validateUpgradeGUIOwnedPriorHealth(journal, held); err != nil {
		t.Fatalf("healthy frozen rows: %v", err)
	}
	held.PortOwners[0].PID = 0
	if err := validateUpgradeGUIOwnedPriorHealth(journal, held); err == nil {
		t.Fatal("mere GUI/supervisor liveness accepted with running daemon absent")
	}
	held.PortOwners[0].PID = 204
	held.PortOwners[1].PID = 205
	if err := validateUpgradeGUIOwnedPriorHealth(journal, held); err == nil {
		t.Fatal("intentionally stopped row became bound")
	}
	held.PortOwners[1].PID = 0
	held.TaskActions[0].XMLSHA256[0] = 0
	if err := validateUpgradeGUIOwnedPriorHealth(journal, held); err == nil {
		t.Fatal("task XML drift accepted")
	}
}

func TestUpgradeGUIOwnedPriorRecoveryRequiresReadbackAndHealth(t *testing.T) {
	journal := windowsProductRecoveryJournalV3{PreSettlement: &windowsProductPreSettlementV3{GUIOwner: windowsProductGUIOwnerConfirmedPresent}}
	for _, tc := range []struct {
		name        string
		readbackErr error
		healthErr   error
		guiAbsent   bool
		state       guiOwnedPriorSupervisorState
		wantStarts  int
		wantPending bool
	}{
		{name: "product readback fails", readbackErr: errors.New("prior Product differs"), guiAbsent: true, state: guiOwnedPriorSupervisorAbsent, wantPending: true},
		{name: "live GUI but running fleet missing", healthErr: errors.New("running daemon port unbound"), state: guiOwnedPriorSupervisorSame, wantPending: true},
		{name: "absent GUI and fleet restored", healthErr: errors.New("GUI absent"), guiAbsent: true, state: guiOwnedPriorSupervisorAbsent, wantStarts: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			starts := 0
			healthCalls := 0
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			err := recoverGUIOwnedPriorSettlementWithOps(ctx, journal, guiOwnedPriorRecoveryOps{
				Readback: func(windowsProductRecoveryJournalV3) error { return tc.readbackErr },
				ObserveHealthy: func(context.Context, windowsProductRecoveryJournalV3) error {
					healthCalls++
					if starts == tc.wantStarts && tc.wantStarts > 0 {
						return nil
					}
					return tc.healthErr
				},
				Reservation: func(context.Context) (gui.OwnedSingleInstanceLease, error) {
					if !tc.guiAbsent {
						return nil, errors.New("GUI remains live")
					}
					return &upgradeGUITestLease{}, nil
				},
				SupervisorState: func(context.Context, windowsProductRecoveryJournalV3) (guiOwnedPriorSupervisorState, error) {
					return tc.state, nil
				},
				SettleSame:          func(context.Context, windowsProductRecoveryJournalV3) error { return nil },
				ProveAbsent:         func(context.Context, windowsProductRecoveryJournalV3) error { return nil },
				StartSupervisor:     func() (SupervisorLaunch, error) { starts++; return &fixtureSupervisorLaunch{}, nil },
				WaitSupervisorReady: func(context.Context) error { return nil },
				ProveIndependent:    func(context.Context, windowsProductRecoveryJournalV3) error { return nil },
				StartGUI:            func() error { starts++; return nil },
				PollInterval:        time.Millisecond,
			})
			if tc.wantPending && (!errors.Is(err, ErrWindowsProductRecoveryPending) || starts != 0) {
				t.Fatalf("pending recovery=(%v, starts=%d), want no start and typed pending", err, starts)
			}
			if !tc.wantPending && (err != nil || starts != tc.wantStarts || healthCalls < 2) {
				t.Fatalf("recovery=(%v, starts=%d, healthCalls=%d)", err, starts, healthCalls)
			}
		})
	}
}

func guiPriorDiagnosticOpsFixture(t *testing.T) (guiOwnedPriorRecoveryOps, *upgradeGUITestLease, *fixtureSupervisorLaunch) {
	t.Helper()
	lease, launch := &upgradeGUITestLease{}, &fixtureSupervisorLaunch{}
	return guiOwnedPriorRecoveryOps{
		Readback:       func(windowsProductRecoveryJournalV3) error { return nil },
		ObserveHealthy: func(context.Context, windowsProductRecoveryJournalV3) error { return nil },
		Reservation:    func(context.Context) (gui.OwnedSingleInstanceLease, error) { return lease, nil },
		SupervisorState: func(context.Context, windowsProductRecoveryJournalV3) (guiOwnedPriorSupervisorState, error) {
			return guiOwnedPriorSupervisorAbsent, nil
		},
		SettleSame:          func(context.Context, windowsProductRecoveryJournalV3) error { return nil },
		ProveAbsent:         func(context.Context, windowsProductRecoveryJournalV3) error { return nil },
		StartSupervisor:     func() (SupervisorLaunch, error) { return launch, nil },
		WaitSupervisorReady: func(context.Context) error { return nil },
		ProveIndependent:    func(context.Context, windowsProductRecoveryJournalV3) error { return nil },
		StartGUI:            func() error { return nil },
	}, lease, launch
}

func TestUpgradeGUIPriorDiagnosticKeepsInitialHealthAndReservationCause(t *testing.T) {
	journal := windowsProductRecoveryJournalV3{PreSettlement: &windowsProductPreSettlementV3{GUIOwner: windowsProductGUIOwnerConfirmedPresent}}
	initial := errors.New("UPGRADE_GUI_TASK_DRIFT: PRIVATE_PATH_X SID-S-1-5-21 injected E_FAKE")
	terminal := &os.PathError{Op: "reserve", Path: "PRIVATE_PATH_X", Err: os.ErrPermission}
	ops, lease, launch := guiPriorDiagnosticOpsFixture(t)
	ops.ObserveHealthy = func(context.Context, windowsProductRecoveryJournalV3) error { return initial }
	ops.Reservation = func(context.Context) (gui.OwnedSingleInstanceLease, error) { return nil, terminal }
	err := recoverGUIOwnedPriorSettlementWithOps(context.Background(), journal, ops)
	var diagnostic *upgradeGUIPriorSettlementError
	if !errors.As(err, &diagnostic) || diagnostic.operation != upgradeGUIPriorReservation || diagnostic.initialHealth != initial || diagnostic.lastHealth != nil || !errors.Is(err, terminal) || !errors.Is(err, initial) || !errors.Is(err, ErrWindowsProductRecoveryPending) || lease.released != 0 || launch.binds != 0 || launch.aborts != 0 {
		t.Fatal("prior reservation failure lost real cause/health or changed effects")
	}
	public := committedRecoveryCommandError(committedRecoveryOwnerFailureID(err), "recover pending prior settlement", err)
	if got := public.Error(); got != "E_WINDOWS_PRODUCT_RECOVERY_PENDING: recover pending prior settlement; recovery_result=OWNER_ERROR; failed_operation=RESERVATION; reservation_step=UNCLASSIFIED; initial_failed_predicate=UPGRADE_GUI_TASK_DRIFT" {
		t.Fatalf("safe prior projection=%q", got)
	}
	for _, value := range []any{diagnostic, *diagnostic} {
		encoded, marshalErr := json.Marshal(value)
		if marshalErr != nil || string(encoded) != "{}" {
			t.Fatal("private prior diagnostic serialized its causes")
		}
		for _, verb := range []string{"%v", "%+v", "%#v"} {
			formatted := fmt.Sprintf(verb, value)
			if strings.Contains(formatted, "PRIVATE_PATH_X") || strings.Contains(formatted, "SID-S-1-5-21") || strings.Contains(formatted, "E_FAKE") {
				t.Fatal("private prior diagnostic formatting exposed causes")
			}
		}
	}
}

func TestUpgradeGUIPriorDiagnosticKeepsTerminalAndCleanupOrder(t *testing.T) {
	journal := windowsProductRecoveryJournalV3{PreSettlement: &windowsProductPreSettlementV3{GUIOwner: windowsProductGUIOwnerConfirmedPresent}}
	initial, terminal := errors.New("initial private health"), errors.New("terminal private readiness")
	abortCause, releaseCause := errors.New("private abort"), errors.New("private lease release")
	ops, lease, launch := guiPriorDiagnosticOpsFixture(t)
	ops.ObserveHealthy = func(context.Context, windowsProductRecoveryJournalV3) error { return initial }
	ops.WaitSupervisorReady = func(context.Context) error { return terminal }
	launch.abortErr, lease.releaseErr = abortCause, releaseCause
	err := recoverGUIOwnedPriorSettlementWithOps(context.Background(), journal, ops)
	var diagnostic *upgradeGUIPriorSettlementError
	if !errors.As(err, &diagnostic) || diagnostic.operation != upgradeGUIPriorReadiness || !errors.Is(err, initial) || !errors.Is(err, terminal) || !errors.Is(err, abortCause) || !errors.Is(err, releaseCause) || launch.aborts != 1 || lease.released != 1 {
		t.Fatal("terminal/secondary failure or original cleanup count changed")
	}
	outer, ok := diagnostic.cause.(interface{ Unwrap() []error })
	if !ok || len(outer.Unwrap()) != 2 || outer.Unwrap()[1] != releaseCause {
		t.Fatal("lease release is no longer the final original secondary")
	}
	inner, ok := outer.Unwrap()[0].(interface{ Unwrap() []error })
	if !ok || len(inner.Unwrap()) != 2 || !errors.Is(inner.Unwrap()[1], abortCause) || !errors.Is(inner.Unwrap()[1], errSupervisorLaunchSettlement) || !errors.Is(inner.Unwrap()[0], terminal) {
		t.Fatal("terminal then abort ordering was not preserved")
	}
}

func TestUpgradeGUIPriorDiagnosticSeparatesFinalReadbackAndHealth(t *testing.T) {
	for _, healthFails := range []bool{false, true} {
		name := "readback"
		if healthFails {
			name = "health"
		}
		t.Run(name, func(t *testing.T) {
			journal := windowsProductRecoveryJournalV3{PreSettlement: &windowsProductPreSettlementV3{GUIOwner: windowsProductGUIOwnerConfirmedPresent}}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			initial := errors.New("UPGRADE_GUI_TASK_DRIFT: private initial")
			last := errors.New("UPGRADE_GUI_IDENTITY_AMBIGUOUS: private final")
			ops, lease, launch := guiPriorDiagnosticOpsFixture(t)
			reads, observations := 0, 0
			ops.Readback = func(windowsProductRecoveryJournalV3) error {
				reads++
				if reads > 1 && !healthFails {
					cancel()
					return last
				}
				return nil
			}
			ops.ObserveHealthy = func(context.Context, windowsProductRecoveryJournalV3) error {
				observations++
				if observations == 1 {
					return initial
				}
				cancel()
				return last
			}
			err := recoverGUIOwnedPriorSettlementWithOps(ctx, journal, ops)
			var diagnostic *upgradeGUIPriorSettlementError
			if !errors.As(err, &diagnostic) || diagnostic.initialHealth != initial || !errors.Is(err, last) || !errors.Is(err, context.Canceled) || lease.released != 1 || launch.aborts != 1 || launch.handoffs != 0 {
				t.Fatal("final failure lost actual observation/context/cleanup")
			}
			want := upgradeGUIPriorFinalReadback
			if healthFails {
				want = upgradeGUIPriorFinalHealth
			}
			if diagnostic.operation != want || healthFails && diagnostic.lastHealth != last || !healthFails && diagnostic.lastHealth != nil {
				t.Fatal("final failed operation or last health attribution changed")
			}
		})
	}
}

func TestUpgradeGUIOwnedPriorSurvivingJobMustSettleBeforeIndependentRestart(t *testing.T) {
	journal := windowsProductRecoveryJournalV3{PreSettlement: &windowsProductPreSettlementV3{GUIOwner: windowsProductGUIOwnerConfirmedPresent,
		Supervisor: windowsProductSupervisorSettlementV1{State: windowsProductSupervisorGracefullySettled, Generation: &windowsProductSupervisorGenerationV1{PID: 103, StartedAt: "2026-09-29T00:00:00Z"}}}}
	steps := []string{}
	lease := &upgradeGUITestLease{onRelease: func() { steps = append(steps, "release-lease") }}
	health := false
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	err := recoverGUIOwnedPriorSettlementWithOps(ctx, journal, guiOwnedPriorRecoveryOps{
		Readback: func(windowsProductRecoveryJournalV3) error { return nil },
		ObserveHealthy: func(context.Context, windowsProductRecoveryJournalV3) error {
			if health {
				return nil
			}
			return errors.New("old GUI-child Job topology cannot be adopted")
		},
		Reservation: func(context.Context) (gui.OwnedSingleInstanceLease, error) { return lease, nil },
		SupervisorState: func(context.Context, windowsProductRecoveryJournalV3) (guiOwnedPriorSupervisorState, error) {
			steps = append(steps, "original-same")
			return guiOwnedPriorSupervisorSame, nil
		},
		SettleSame: func(context.Context, windowsProductRecoveryJournalV3) error {
			steps = append(steps, "settle-original")
			return nil
		},
		ProveAbsent: func(context.Context, windowsProductRecoveryJournalV3) error {
			steps = append(steps, "lock-ports-free")
			return nil
		},
		StartSupervisor: func() (SupervisorLaunch, error) {
			steps = append(steps, "start-independent")
			return &fixtureSupervisorLaunch{}, nil
		},
		WaitSupervisorReady: func(context.Context) error { steps = append(steps, "ready-independent"); return nil },
		ProveIndependent: func(context.Context, windowsProductRecoveryJournalV3) error {
			steps = append(steps, "independent-fleet-healthy")
			return nil
		},
		StartGUI: func() error {
			steps = append(steps, "start-gui-task")
			if strings.Join(steps, ",") != "original-same,settle-original,lock-ports-free,start-independent,ready-independent,independent-fleet-healthy,release-lease,start-gui-task" {
				return fmt.Errorf("surviving Job was not settled before GUI restart: %v", steps)
			}
			health = true
			return nil
		},
		PollInterval: time.Millisecond,
	})
	if err != nil {
		t.Fatalf("exact survivor settlement: %v", err)
	}
}

func TestUpgradeGUIOwnedPriorReservationAcceptsOwnedLeaseButRejectsForeignHolder(t *testing.T) {
	owned := &upgradeGUITestLease{}
	acquires := 0
	ops := guiOwnedPriorReservationOps{
		ProveNoGUIOrTray: func(context.Context) error { return nil },
		AcquireExact: func() (gui.OwnedSingleInstanceLease, error) {
			acquires++
			return nil, gui.ErrSingleInstanceBusy
		},
	}
	lease, err := acquireGUIOwnedPriorReservation(context.Background(), owned, ops)
	if err != nil || lease != owned || acquires != 0 || owned.released != 0 {
		t.Fatalf("caller-held absence reservation=(%v,%v), acquire=%d release=%d", lease, err, acquires, owned.released)
	}
	lease, err = acquireGUIOwnedPriorReservation(context.Background(), nil, ops)
	if lease != nil || !errors.Is(err, ErrWindowsProductRecoveryPending) || acquires != 1 {
		t.Fatalf("foreign holder was accepted: lease=%v err=%v acquires=%d", lease, err, acquires)
	}
	ops.ProveNoGUIOrTray = func(context.Context) error { return errors.New("stale tray generation") }
	lease, err = acquireGUIOwnedPriorReservation(context.Background(), owned, ops)
	if lease != nil || !errors.Is(err, ErrWindowsProductRecoveryPending) || acquires != 1 {
		t.Fatalf("stale GUI/tray was accepted: lease=%v err=%v acquires=%d", lease, err, acquires)
	}
}

func TestUpgradeGUIOwnedPriorRollbackUsesHeldReservationBeforeGUIReturn(t *testing.T) {
	journal := windowsProductRecoveryJournalV3{PreSettlement: &windowsProductPreSettlementV3{GUIOwner: windowsProductGUIOwnerConfirmedPresent}}
	steps := []string{}
	owned := &upgradeGUITestLease{onRelease: func() { steps = append(steps, "release-owned") }}
	health := false
	err := recoverGUIOwnedPriorSettlementWithOps(context.Background(), journal, guiOwnedPriorRecoveryOps{
		Readback: func(windowsProductRecoveryJournalV3) error { return nil },
		ObserveHealthy: func(context.Context, windowsProductRecoveryJournalV3) error {
			if health {
				return nil
			}
			return errors.New("GUI is absent")
		},
		Reservation: func(ctx context.Context) (gui.OwnedSingleInstanceLease, error) {
			steps = append(steps, "prove-absence-under-owned-lease")
			return acquireGUIOwnedPriorReservation(ctx, owned, guiOwnedPriorReservationOps{
				ProveNoGUIOrTray: func(context.Context) error { return nil },
				AcquireExact: func() (gui.OwnedSingleInstanceLease, error) {
					t.Fatal("foreign lease probe while caller owns reservation")
					return nil, nil
				},
			})
		},
		SupervisorState: func(context.Context, windowsProductRecoveryJournalV3) (guiOwnedPriorSupervisorState, error) {
			steps = append(steps, "supervisor-absent")
			return guiOwnedPriorSupervisorAbsent, nil
		},
		SettleSame: func(context.Context, windowsProductRecoveryJournalV3) error {
			t.Fatal("absent branch reaped a process")
			return nil
		},
		ProveAbsent: func(context.Context, windowsProductRecoveryJournalV3) error { return nil },
		StartSupervisor: func() (SupervisorLaunch, error) {
			steps = append(steps, "restart-prior")
			return &fixtureSupervisorLaunch{}, nil
		},
		WaitSupervisorReady: func(context.Context) error { steps = append(steps, "ready-prior"); return nil },
		ProveIndependent:    func(context.Context, windowsProductRecoveryJournalV3) error { return nil },
		StartGUI:            func() error { steps = append(steps, "start-canonical-gui"); health = true; return nil },
		PollInterval:        time.Millisecond,
	})
	if err != nil || strings.Join(steps, ",") != "prove-absence-under-owned-lease,supervisor-absent,restart-prior,ready-prior,release-owned,start-canonical-gui" || owned.released != 1 {
		t.Fatalf("held reservation rollback err=%v steps=%v releases=%d", err, steps, owned.released)
	}
}

func TestUpgradeGUIOwnedExactPriorReaperBindsFallbackToRecordedGeneration(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "mcphub.exe")
	lockPath := filepath.Join(root, "supervisor.lock")
	started := time.Date(2026, 9, 29, 8, 0, 0, 0, time.UTC)
	expected := api.SupervisorLockOwner{PID: 103, StartedAt: started.Format(time.RFC3339Nano)}
	if err := api.WriteStateFileAtomic(lockPath+".owner.json", expected); err != nil {
		t.Fatal(err)
	}
	swapProcessLookupForTest(t, process.ProcessIdentity{Basename: "mcphub.exe", CommandLine: `"` + target + `" supervise`, ExecutablePath: target, CreationDateUnix: started.Unix()}, nil)
	swapReapOwnerSIDForTest(t, true, nil)
	killed := swapKillPIDViaTaskkillForTest(t)
	deps := &v5UpgradeDeps{exePath: target, supervisorLockDir: lockPath, pipePath: "test-owned-pipe",
		readSupervisorOwner: func(string) (api.SupervisorLockOwner, error) { return api.ReadSupervisorLockOwner(lockPath) },
		sendIPC: func(_ context.Context, _ string, owner api.SupervisorLockOwner, _ string, _ map[string]any, _ time.Duration) (api.IPCResponse, error) {
			if owner != expected {
				t.Fatalf("IPC target changed: %+v", owner)
			}
			return api.IPCResponse{}, errors.New("injected IPC failure")
		},
	}
	reaper := guiOwnedExactPriorReap{deps: deps, expected: expected}
	if err := api.ReapSupervisor(context.Background(), api.SupervisorReapOpts{PipePath: deps.pipePath, Deps: reaper}); err != nil || len(*killed) != 1 || (*killed)[0] != 103 {
		t.Fatalf("exact fallback err=%v targets=%v", err, *killed)
	}
	if err := api.WriteStateFileAtomic(lockPath+".owner.json", api.SupervisorLockOwner{PID: 999, StartedAt: expected.StartedAt}); err != nil {
		t.Fatal(err)
	}
	if err := api.ReapSupervisor(context.Background(), api.SupervisorReapOpts{PipePath: deps.pipePath, Deps: reaper}); err == nil || len(*killed) != 1 {
		t.Fatalf("drifted generation reaped: err=%v targets=%v", err, *killed)
	}
}

func TestUpgradeGUIOwnedIndependentFleetProvesFortyOneRunningOneStopped(t *testing.T) {
	const supervisorPID = 500
	journal := windowsProductRecoveryJournalV3{PreSettlement: &windowsProductPreSettlementV3{GUIOwner: windowsProductGUIOwnerConfirmedPresent}}
	var observed []windowsProductIntentPortV1
	var owners []upgradeGUIPortOwner
	for i := 0; i < 42; i++ {
		name := fmt.Sprintf(`\mcp-%02d`, i)
		port := 9100 + i
		argv := fmt.Sprintf("%064x", i+1)
		journal.FrozenPorts = append(journal.FrozenPorts, api.SupervisorFrozenPort{TaskName: name, Port: port, ArgvSHA256: argv})
		observed = append(observed, windowsProductIntentPortV1{TaskName: name, Port: port, ArgvSHA256: argv})
		pre := windowsProductPortSettlementV1{TaskName: name, Port: port, PreState: windowsProductPortCanonicalOwned, PrePID: 100 + i}
		owner := upgradeGUIPortOwner{TaskName: name, Port: port, PID: 200 + i, ParentPID: supervisorPID, ArgvSHA256: argv}
		if i == 41 {
			pre.PreState, pre.PrePID = windowsProductPortUnbound, 0
			owner.PID, owner.ParentPID, owner.ArgvSHA256 = 0, 0, ""
		}
		journal.PreSettlement.Ports = append(journal.PreSettlement.Ports, pre)
		owners = append(owners, owner)
	}
	for i, j := 0, len(journal.PreSettlement.Ports)-1; i < j; i, j = i+1, j-1 {
		journal.PreSettlement.Ports[i], journal.PreSettlement.Ports[j] = journal.PreSettlement.Ports[j], journal.PreSettlement.Ports[i]
	}
	if err := validateGUIOwnedIndependentFleet(journal, observed, owners, supervisorPID); err != nil {
		t.Fatalf("41 running/1 stopped: %v", err)
	}
	owners[41].PID = 999
	if err := validateGUIOwnedIndependentFleet(journal, observed, owners, supervisorPID); err == nil {
		t.Fatal("stopped intent port became bound")
	}
	owners[41].PID = 0
	owners[0].PID = 0
	if err := validateGUIOwnedIndependentFleet(journal, observed, owners, supervisorPID); err == nil {
		t.Fatal("running intent port remained unbound")
	}
	owners[0].PID = 200
	owners[0].ParentPID = 999
	if err := validateGUIOwnedIndependentFleet(journal, observed, owners, supervisorPID); err == nil {
		t.Fatal("running port owned by another supervisor")
	}
}

func TestUpgradeGUIOwnedPriorProductReadbackRejectsDrift(t *testing.T) {
	root := t.TempDir()
	product := filepath.Join(root, "mcphub.exe")
	prior := []byte("test-owned prior Product")
	if err := os.WriteFile(product, prior, 0o600); err != nil {
		t.Fatal(err)
	}
	journal := windowsProductRecoveryJournalV3{
		Product:          windowsProductRecoveryArtifactV3{Target: product, PriorPresent: true, PriorSHA256: fmt.Sprintf("%x", sha256.Sum256(prior))},
		LegacyWindowless: windowsProductRecoveryLegacyWindowlessV3{Target: filepath.Join(root, "mcphub-windowless.exe")},
		Receipts: windowsProductRecoveryReceiptsV3{
			V3: windowsProductPairRecoveryReceipt{Path: filepath.Join(root, "upgrade-receipt-v3.json")},
			V2: windowsProductPairRecoveryReceipt{Path: filepath.Join(root, "upgrade-receipt-v2.json")},
		},
	}
	if err := readbackGUIOwnedPriorProduct(journal); err != nil {
		t.Fatalf("unchanged prior readback: %v", err)
	}
	if err := os.WriteFile(product, []byte("changed Product"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := readbackGUIOwnedPriorProduct(journal); err == nil {
		t.Fatal("changed prior Product accepted")
	}
}

// During the live command, originals deliberately deny cold acquisition. Check
// that the durable checkpoint records the actual held directory here; cold
// readmission after release is covered by TestCanonicalPrepareFirstJournalContainsOriginalDirectory.
func assertCanonicalPrepareHeldDirectory(t *testing.T, txn *WindowsProductTxn) {
	t.Helper()
	if txn.prepared == nil || txn.prepared.entrySet == nil || txn.prepared.entrySet.directory == nil {
		t.Fatal("prepared command has no original directory owner")
	}
	raw, err := api.ReadStateFileInodeAnchored(filepath.Join(txn.Opts.StateDir, WindowsProductRecoveryFileLeafV3))
	if err != nil {
		t.Fatal(err)
	}
	j, err := decodeWindowsProductRecoveryJournalV3(raw)
	if err != nil || j.EntrySet == nil || j.EntrySet.PayloadDirectory.Original == nil {
		t.Fatalf("durable checkpoint has no original directory identity: %v", err)
	}
	actual, err := txn.prepared.entrySet.directory.Snapshot()
	if err != nil || !reflect.DeepEqual(actual, *j.EntrySet.PayloadDirectory.Original) {
		t.Fatalf("durable checkpoint does not describe the held directory: %v", err)
	}
}

func TestUpgradeGUIOwnedPairCallerPersistsBeforeExitAndRetainsPendingOnFailedRecovery(t *testing.T) {
	f := newQualifiedUpgradeGUICommandFixture(t)
	actors := startQualifiedUpgradeGUIActors(t, f, f.target)
	held := actors.held
	cmd := newUpgradeCmdReal()
	cmd.SetContext(t.Context())
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	for _, flag := range []string{"terminate-gui-for-upgrade", "stop-gui-owned-fleet-for-upgrade"} {
		if err := cmd.Flags().Set(flag, "true"); err != nil {
			t.Fatal(err)
		}
	}
	stops, callbacks := 0, 0
	var firstJournal []byte
	var settlementErr error
	trigger := errors.New("injected predecision failure")
	priorRunner := runInstallUpgradeWindowsFn
	t.Cleanup(func() { runInstallUpgradeWindowsFn = priorRunner })
	runInstallUpgradeWindowsFn = func(_ context.Context, opts UpgradeOpts) error {
		if !opts.GUIOwnedPending || opts.WindowsProduct != f.txn || f.txn.prepared == nil || f.txn.prepared.journal.Phase != WindowsProductRecoveryGUIOwnedStopPending || stops != 1 {
			t.Fatalf("Product run did not receive held pending preimage after exact exit")
		}
		recoverPrior := f.txn.prepared.deps.RecoverPriorSettlement
		if recoverPrior == nil {
			t.Fatal("complete-set command did not bind native prior recovery")
		}
		f.txn.prepared.deps.RecoverPriorSettlement = func(journal windowsProductRecoveryJournalV3) error {
			callbacks++
			settlementErr = recoverPrior(journal)
			return settlementErr
		}
		return f.txn.rollback(trigger)
	}
	deps := upgradeGUIFencedDeps{
		Classify: func(string, string, string) (upgradeGUIProductOutcome, error) {
			return upgradeGUINewTransactionRequired, nil
		},
		PublishCurrent: func(string, string, string, WindowsProductPairMode) (bool, error) {
			t.Fatal("unexpected current publication")
			return false, nil
		},
		OnNewTransaction: func() error { return nil },
		ExitAndReserve: func(context.Context, string, string) (gui.OwnedSingleInstanceLease, error) {
			t.Fatal("old independent exit path used")
			return nil, nil
		},
		PreflightPair: func(context.Context, string, upgradeSupervisorProbeSource) error { return nil },
		ObservePair:   func(context.Context, string, string) (*upgradeGUIHeldTopology, error) { return held, nil },
		ExitPair: func(ctx context.Context, got *upgradeGUIHeldTopology, txn *WindowsProductTxn) (gui.OwnedSingleInstanceLease, error) {
			if got != held || txn != f.txn {
				t.Fatal("exact pair/transaction changed")
			}
			raw, err := os.ReadFile(filepath.Join(f.stateDir, WindowsProductRecoveryFileLeafV3))
			if err != nil {
				t.Fatal(err)
			}
			journal, err := decodeWindowsProductRecoveryJournalV3(raw)
			if err != nil || journal.Phase != WindowsProductRecoveryGUIOwnedStopPending || journal.PreSettlement == nil || journal.PreSettlement.GUIOwner != windowsProductGUIOwnerConfirmedPresent ||
				journal.EntrySet == nil || journal.EntrySet.PayloadDirectory.Original == nil || journal.PreSettlement.Supervisor.Generation == nil || journal.PreSettlement.Supervisor.Generation.PID != held.Identity.Supervisor.PID {
				t.Fatalf("no readback pending journal before stop: %v %+v", err, journal)
			}
			assertCanonicalPrepareHeldDirectory(t, txn)
			firstJournal = append([]byte(nil), raw...)
			if err := verifyUpgradePriorRuntimeTopology(ctx, held.PriorRuntime, held); err != nil {
				t.Fatal(err)
			}
			actors.stop(t)
			stops++
			// Reserve the actual isolated GUI lock. No owner record is supplied:
			// native rollback must retain pending work when absence is unproven.
			path, err := gui.PidportPath()
			if err != nil {
				return nil, err
			}
			return gui.AcquireSingleInstanceLockOnlyAt(path)
		},
		ObserveAfterPair: func(context.Context, string, string, []windowsProductIntentPortV1) (windowsProductQuiescenceObservationV1, error) {
			t.Fatal("runner stub should not observe")
			return windowsProductQuiescenceObservationV1{}, nil
		},
		RecoverPriorPair: func(windowsProductRecoveryJournalV3) error {
			t.Fatal("complete-set recovery used the legacy callback")
			return nil
		},
		AfterCommitPair: func(windowsProductRecoveryJournalV3, func() error) error {
			t.Fatal("predecision failure reached committed GUI return")
			return nil
		},
	}
	err := runV5UpgradeWindowsWithPathsAndDepsAndInput(cmd, f.candidate, f.target, deps, f.input)
	if !errors.Is(err, trigger) || !errors.Is(err, ErrWindowsProductRecoveryPending) || stops != 1 || callbacks != 1 || f.factoryCalls != 1 {
		t.Fatalf("pair predecision result=(%v, stops=%d, callbacks=%d), want typed pending", err, stops, callbacks)
	}
	var diagnostic *upgradeGUIPriorSettlementError
	if !errors.As(settlementErr, &diagnostic) || diagnostic.operation != upgradeGUIPriorReservation || diagnostic.reservationStep != upgradeGUIReservationFirstAbsence || !errors.Is(settlementErr, os.ErrNotExist) {
		t.Fatalf("native recovery did not stop at missing original GUI-owner evidence: %v", settlementErr)
	}
	retained, readErr := os.ReadFile(filepath.Join(f.stateDir, WindowsProductRecoveryFileLeafV3))
	if readErr != nil || !bytes.Equal(retained, firstJournal) {
		t.Fatalf("failed native settlement removed or changed the first pending V3 journal: %v", readErr)
	}
	if !f.tasks.restored || !f.tasks.closed || f.tasks.discarded {
		t.Fatalf("failed recovery task ownership: restored=%v closed=%v discarded=%v", f.tasks.restored, f.tasks.closed, f.tasks.discarded)
	}
	got, err := os.ReadFile(f.target)
	if err != nil || !bytes.Equal(got, f.priorBytes) {
		t.Fatalf("prior Product changed before failed rollback: %v", err)
	}
}

type upgradeGUIProjectedTaskFake struct {
	WindowsProductTaskTxn
	verify         func(string, bool) (string, error)
	settle         func(string) error
	settleRestored func() error
}

func (f *upgradeGUIProjectedTaskFake) verifyUpgradeRuntimeSHA256(expected string, replay bool) (string, error) {
	return f.verify(expected, replay)
}

func (f *upgradeGUIProjectedTaskFake) settleUpgradeAutorun(expected string) error {
	return f.settle(expected)
}

func (f *upgradeGUIProjectedTaskFake) settleRestoredUpgradeAutorun() error {
	if f.settleRestored != nil {
		return f.settleRestored()
	}
	return nil
}

func TestUpgradeGUIOwnedPairCommandSettlesBeforePromotionAndPublishesBeforeGUIHandoff(t *testing.T) {
	t.Run("success", func(t *testing.T) { testUpgradeGUIOwnedTaskProjection(t, false, false) })
	t.Run("failed-gui-proof", func(t *testing.T) { testUpgradeGUIOwnedTaskProjection(t, false, true) })
}

func TestUpgradeGUIOwnedCurrentPairCommandSettlesBeforePromotionAndPublishesBeforeGUIHandoff(t *testing.T) {
	t.Run("success", func(t *testing.T) { testUpgradeGUIOwnedTaskProjection(t, true, false) })
	t.Run("failed-gui-proof", func(t *testing.T) { testUpgradeGUIOwnedTaskProjection(t, true, true) })
}

func testUpgradeGUIOwnedTaskProjection(t *testing.T, current, failGUIProof bool) {
	t.Helper()
	var f *qualifiedUpgradeGUICommandFixture
	var targets binaryadmission.WindowsCanonicalEntrySetTargetsV2
	if current {
		f, _ = newQualifiedCurrentUpgradeCommandFixture(t)
		var err error
		targets, err = binaryadmission.CanonicalEntryTargetsV2(f.target)
		if err != nil {
			t.Fatal(err)
		}
		useQualifiedUpgradeCommandTransaction(t, f, targets.ProductPath, targets.IdentityPath, true)
	} else {
		f = newQualifiedUpgradeGUICommandFixture(t)
	}
	priorPath := f.target
	if current {
		priorPath = targets.ProductPath
	}
	useQualifiedUpgradeCommandSuccessorBackend(t, f)
	actors := startQualifiedUpgradeGUIActors(t, f, priorPath)
	held := actors.held
	cmd := newUpgradeCmdReal()
	cmd.SetContext(t.Context())
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	for _, flag := range []string{"terminate-gui-for-upgrade", "stop-gui-owned-fleet-for-upgrade"} {
		if err := cmd.Flags().Set(flag, "true"); err != nil {
			t.Fatal(err)
		}
	}
	var order []string
	lease := &upgradeGUICommandLease{stateDir: f.stateDir, order: &order}
	stops, forward := 0, 0
	settings := api.SettingsPath()
	if err := os.MkdirAll(filepath.Dir(settings), 0o700); err != nil {
		t.Fatal(err)
	}
	writeStateSidecarBytes(t, settings, []byte("gui.autorun_enabled: \"false\"\n"))
	legacyBackend := &fakeAutostartBackend{installed: true}
	priorBackend := autostartBackendFactoryFn
	autostartBackendFactoryFn = func() (autostart.Backend, error) { return legacyBackend, nil }
	t.Cleanup(func() { autostartBackendFactoryFn = priorBackend })
	failedProof := errors.New("injected failure before GUI readiness")
	journalPath := filepath.Join(f.stateDir, WindowsProductRecoveryFileLeafV3)
	receiptPath := filepath.Join(f.stateDir, UpgradeReceiptSchemaV3+".json")
	var committedJournal windowsProductRecoveryJournalV3
	var journalAtHandoff, receiptAtHandoff []byte
	projectedDigest := strings.Repeat("d", 64)
	taskPresent := true
	projections := 0
	newFixtureTxn := newWindowsProductTxnFn
	newWindowsProductTxnFn = func(req windowsProductTxnRequest) (*WindowsProductTxn, error) {
		txn, err := newFixtureTxn(req)
		if err != nil || txn == nil {
			return txn, err
		}
		txn.Opts.Tasks = &upgradeGUIProjectedTaskFake{
			WindowsProductTaskTxn: txn.Opts.Tasks,
			verify: func(expected string, replay bool) (string, error) {
				if expected != "" || replay || !taskPresent {
					t.Fatalf("initial task projection called with unexpected state: %s %v %v", expected, replay, taskPresent)
				}
				return projectedDigest, nil
			},
			settle: func(expected string) error {
				if expected != projectedDigest || forward != 1 || lease.released != 1 || !taskPresent || f.tasks.closed {
					t.Fatal("OFF preceded verified GUI handoff or used a different task set")
				}
				probe, acquired, err := api.TryAcquireUpgradeFence(t.Context(), f.stateDir)
				if acquired {
					return errors.Join(errors.New("OFF followed outer fence release"), probe.Release())
				}
				if err != nil {
					return err
				}
				raw, err := os.ReadFile(receiptPath)
				if err != nil {
					return err
				}
				if !bytes.Equal(raw, receiptAtHandoff) {
					t.Fatal("receipt changed between GUI handoff and OFF projection")
				}
				taskPresent = false
				projections++
				return nil
			},
		}
		return txn, nil
	}
	deps := upgradeGUIFencedDeps{
		Classify: func(string, string, string) (upgradeGUIProductOutcome, error) {
			return upgradeGUINewTransactionRequired, nil
		},
		PublishCurrent: func(string, string, string, WindowsProductPairMode) (bool, error) {
			t.Fatal("unexpected current publication")
			return false, nil
		},
		OnNewTransaction: func() error { return nil },
		ExitAndReserve: func(context.Context, string, string) (gui.OwnedSingleInstanceLease, error) {
			t.Fatal("old exit path")
			return nil, nil
		},
		PreflightPair: func(context.Context, string, upgradeSupervisorProbeSource) error { return nil },
		ObservePair: func(_ context.Context, stateDir, target string) (*upgradeGUIHeldTopology, error) {
			if stateDir != f.stateDir || target != priorPath {
				t.Fatalf("observed a different prior Product: state=%s target=%s", stateDir, target)
			}
			return held, nil
		},
		ExitPair: func(ctx context.Context, got *upgradeGUIHeldTopology, txn *WindowsProductTxn) (gui.OwnedSingleInstanceLease, error) {
			if got != held || txn != f.txn || txn.prepared == nil || txn.prepared.journal.Phase != WindowsProductRecoveryGUIOwnedStopPending {
				t.Fatal("stop before GUI-owned pending readback")
			}
			if current {
				pending, err := v2TxnReadFixtureJournal(journalPath)
				if err != nil {
					t.Fatal(err)
				}
				e := pending.EntryBundle
				if pending.Phase != WindowsProductRecoveryGUIOwnedStopPending ||
					e.Bundle.BeforeKind != binaryadmission.WindowsCanonicalEntryBeforeBundleV2 || len(e.Moves) != 0 ||
					e.PriorRuntime == nil || e.PriorRuntime.Path != priorPath ||
					e.PriorRuntime.SHA256 != held.PriorRuntime.Artifact().SHA256 || e.Expected.Product.SHA256 != f.candidateDigest {
					t.Fatal("stop preceded durable binding of the original and staged Product")
				}
			} else {
				assertCanonicalPrepareHeldDirectory(t, txn)
			}
			if err := verifyUpgradePriorRuntimeTopology(ctx, held.PriorRuntime, held); err != nil {
				t.Fatal(err)
			}
			actors.stop(t)
			path, err := gui.PidportPath()
			if err != nil {
				return nil, err
			}
			lease.owned, err = gui.AcquireSingleInstanceLockOnlyAt(path)
			if err != nil {
				return nil, err
			}
			stops++
			return lease, nil
		},
		ObserveAfterPair: func(ctx context.Context, stateDir, target string, ports []windowsProductIntentPortV1) (windowsProductQuiescenceObservationV1, error) {
			if stops != 1 || stateDir != f.stateDir || target != priorPath || len(ports) != 0 || f.successorStarts != 0 {
				t.Fatalf("post-stop observation order/ports: stops=%d target=%s ports=%v successor starts=%d", stops, target, ports, f.successorStarts)
			}
			return observeWindowsProductPairQuiescence(ctx, stateDir, target, ports)
		},
		AfterCommitPair: func(journal windowsProductRecoveryJournalV3, release func() error) error {
			forward++
			if !taskPresent || f.successorStarts != 1 || f.successorReady != 1 || lease.released != 0 {
				t.Fatal("GUI handoff requires the ready successor, enabled Task and held reservation")
			}
			if journal.Phase != WindowsProductRecoveryCommitDecided || journal.Quiescence == nil || !journal.PriorFleetReaped ||
				journal.PreSettlement == nil || journal.PreSettlement.GUIOwner != windowsProductGUIOwnerConfirmedPresent {
				t.Fatalf("forward before settled fleet: %+v", journal)
			}
			receiptAtHandoff = mustReadFile(t, receiptPath)
			receipt, err := DecodeUpgradeReceipt(receiptAtHandoff)
			if err != nil || receipt.V3 == nil || receipt.V3.TransactionID != journal.TransactionID ||
				receipt.V3.TaskSetSHA256 != projectedDigest || receipt.V3.Artifact.SHA256 != f.candidateDigest {
				t.Fatalf("GUI handoff lacks the published transaction receipt: %v", err)
			}
			journalAtHandoff = mustReadFile(t, journalPath)
			committedJournal, err = decodeWindowsProductRecoveryJournalV3(journalAtHandoff)
			if err != nil || committedJournal.Phase != WindowsProductRecoveryCommitDecided || committedJournal.TransactionID != journal.TransactionID {
				t.Fatalf("GUI handoff lacks the durable complete-set commit decision: %v", err)
			}
			if current {
				bundle := receipt.V3.EntryBundle
				if committedJournal.EntryBundle == nil || committedJournal.EntrySet != nil || bundle == nil ||
					bundle.TransactionID != journal.TransactionID || bundle.CanonicalEntryPath != f.target ||
					bundle.ProductPath != targets.ProductPath || bundle.IdentityPath != targets.IdentityPath ||
					bundle.IdentitySHA256 != committedJournal.EntryBundle.Expected.Identity.SHA256 {
					t.Fatal("GUI handoff receipt and recovery do not bind the installed V2 entry bundle")
				}
			} else if committedJournal.EntrySet == nil {
				t.Fatal("GUI handoff lacks the legacy entry-set commit decision")
			}
			if err := release(); err != nil {
				return err
			}
			if failGUIProof {
				return failedProof
			}
			return nil
		},
	}
	err := runV5UpgradeWindowsWithPathsAndDepsAndInput(cmd, f.candidate, f.target, deps, f.input)
	if legacyBackend.disableCalls != 0 || !legacyBackend.installed {
		t.Fatalf("GUI readiness path made an unguarded task delete: calls=%d taskPresent=%v", legacyBackend.disableCalls, legacyBackend.installed)
	}
	if stops != 1 || forward != 1 || lease.released != 1 || f.successorStarts != 1 || f.successorReady != 1 || !f.tasks.closed {
		t.Fatalf("command did not settle the expected owners: err=%v stops=%d forward=%d release=%d", err, stops, forward, lease.released)
	}
	if current {
		installed, acquireErr := binaryadmission.AcquireWindowsCanonicalEntrySetV2(t.Context(), targets, committedJournal.EntryBundle.Expected)
		if installed != nil {
			acquireErr = errors.Join(acquireErr, installed.Close())
		}
		if acquireErr != nil || installed == nil {
			t.Fatalf("installed Product and identity do not match the committed bundle: %v", acquireErr)
		}
		v2TxnAssertFixtureRoot(t, filepath.Dir(f.target), targets)
	}
	if failGUIProof {
		if !errors.Is(err, failedProof) || !errors.Is(err, ErrWindowsProductRecoveryPending) ||
			projections != 0 || !taskPresent || f.tasks.discarded || f.txn.prepared.journal.Phase != WindowsProductRecoveryCommitDecided {
			t.Fatalf("failed GUI proof: err=%v projections=%d taskPresent=%v phase=%s", err, projections, taskPresent, f.txn.prepared.journal.Phase)
		}
		if !bytes.Equal(mustReadFile(t, journalPath), journalAtHandoff) ||
			!bytes.Equal(mustReadFile(t, receiptPath), receiptAtHandoff) {
			t.Fatal("failed GUI proof changed the durable commit decision or receipt")
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	if projections != 1 || taskPresent {
		t.Fatalf("OFF projection count=%d, task present=%v", projections, taskPresent)
	}
	if !f.tasks.discarded || f.txn.prepared.journal.Phase != WindowsProductRecoverySettledCommit {
		t.Fatalf("successful GUI handoff left unsettled recovery: phase=%s", f.txn.prepared.journal.Phase)
	}
	if _, err := os.Stat(journalPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("settled journal remains: %v", err)
	}
}

func TestUpgradeGUIOwnedCommittedForwardRetainsJournalUntilGUIProof(t *testing.T) {
	for _, afterDelete := range []bool{false, true} {
		name := "before-OFF-removal"
		if afterDelete {
			name = "after-OFF-removal"
		}
		t.Run(name, func(t *testing.T) {
			testUpgradeGUIOwnedCommitRetryAfterGUIExit(t, afterDelete)
		})
	}
}

func testUpgradeGUIOwnedCommitRetryAfterGUIExit(t *testing.T, afterDelete bool) {
	f := newProductRecoveryV3Fixture(t, WindowsProductRecoveryCommitDecided)
	f.journal.Mode = WindowsProductPairModeUpgrade
	f.journal.PreSettlement = &windowsProductPreSettlementV3{Supervisor: windowsProductSupervisorSettlementV1{State: windowsProductSupervisorGracefullySettled,
		Generation: &windowsProductSupervisorGenerationV1{PID: 103, StartedAt: "2026-09-29T00:00:00Z"}}, GUIOwner: windowsProductGUIOwnerConfirmedPresent}
	receipt, err := mintWindowsProductQuiescenceReceipt(f.product, f.legacy,
		windowsProductPairPreflightV1{PriorCLI: windowsProductPreimageV1{Present: true, SHA256: f.journal.Product.PriorSHA256}, PriorWindowless: windowsProductPreimageV1{Present: true, SHA256: f.journal.LegacyWindowless.PriorSHA256}},
		windowsProductQuiescenceObservationV1{Supervisor: f.journal.PreSettlement.Supervisor, GUIOwner: windowsProductGUIOwnerConfirmedAbsent, SupervisorLockReleased: true},
		func() time.Time { return time.Date(2026, 9, 29, 0, 0, 1, 0, time.UTC) })
	if err != nil {
		t.Fatal(err)
	}
	projection, digest, err := projectWindowsProductRecoveryQuiescence(receipt)
	if err != nil {
		t.Fatal(err)
	}
	f.journal.Quiescence, f.journal.QuiescenceReceiptSHA256, f.journal.PriorFleetReaped = &projection, digest, true
	journalPath := filepath.Join(f.stateDir, WindowsProductRecoveryFileLeafV3)
	if err := persistWindowsProductRecoveryJournalV3(productJournalFixtureContext(), productJournalFixtureAllowance(), journalPath, f.journal, api.WriteStateFileBytesAtomic, api.ReadStateFileInodeAnchored); err != nil {
		t.Fatal(err)
	}
	tasks := &recoveryTaskTxnFake{digest: f.journal.TaskSetSHA256}
	forwardCalls, deletes, reopens := 0, 0, 0
	healthyGUI, healthySupervisor, taskPresent := false, true, true
	crashAtOFF := true
	interrupted := errors.New("injected interruption during committed autorun cleanup")
	originalFull := strings.Repeat("d", 64)
	projectedTasks := &upgradeGUIProjectedTaskFake{
		WindowsProductTaskTxn: tasks,
		verify: func(expected string, replay bool) (string, error) {
			if expected != f.journal.TaskSetSHA256 || !replay {
				t.Fatalf("task recovery expectation=%s replay=%v", expected, replay)
			}
			return expected, nil
		},
		settle: func(expected string) error {
			if expected != f.journal.TaskSetSHA256 || forwardCalls != 2 {
				t.Fatalf("task removed without proved successor: calls=%d digest=%s", forwardCalls, expected)
			}
			raw, err := os.ReadFile(journalPath)
			if err != nil {
				return err
			}
			journal, err := decodeWindowsProductRecoveryJournalV3(raw)
			if err != nil || journal.Phase != WindowsProductRecoverySettledCommit {
				t.Fatalf("task removal preceded durable GUI proof: phase=%s error=%v", journal.Phase, err)
			}
			if crashAtOFF && !afterDelete {
				return interrupted
			}
			if taskPresent {
				deletes++
				taskPresent = false
			}
			if crashAtOFF {
				return interrupted
			}
			return nil
		},
	}
	req := f.request(projectedTasks)
	req.ObserveSuccessorReady = func(context.Context, string, string) (bool, error) { return healthySupervisor, nil }
	req.StartSupervisor = func(string) (SupervisorLaunch, error) {
		t.Fatal("committed recovery tried to relaunch the departed successor")
		return nil, nil
	}
	req.WaitSupervisorReady = func(context.Context, string, string) error {
		t.Fatal("committed cleanup waited for a departed successor")
		return nil
	}
	req.Deps.AdmitProduct = func(input binaryadmission.WindowsArtifact) (binaryadmission.WindowsArtifact, error) {
		hash, err := hashRecoveryFile(input.Path)
		if err != nil || hash != input.SHA256 {
			return binaryadmission.WindowsArtifact{}, errors.Join(errors.New("canonical successor identity differs"), err)
		}
		return binaryadmission.WindowsArtifact{Path: input.Path, Role: input.Role, Machine: 34404,
			Subsystem: binaryadmission.WindowsGUISubsystem, Version: "0.4.38", Commit: strings.Repeat("a", 40),
			BuildDate: "2026-09-29T00:00:00Z", SHA256: hash}, nil
	}
	publish := windowsProductEventPublisher(f.stateDir)
	var publishedReceiptHash string
	req.Deps.PublishCommitted = func(event WindowsProductCommitEvent) (string, error) {
		forwardCalls++
		digest, err := publish(event)
		if err != nil {
			return digest, err
		}
		publishedReceiptHash = event.ReceiptSHA256
		if !healthyGUI {
			return digest, fmt.Errorf("%w: GUI/tray not healthy", ErrWindowsProductRecoveryPending)
		}
		return digest, restoreGUIOwnedForwardWithObserver(t.Context(), f.journal, nil, func(context.Context) error {
			if !healthyGUI || !taskPresent {
				t.Fatal("initial GUI proof obtained after GUI exit or task removal")
			}
			return nil
		})
	}
	req.ReconcileCommitted = func(journal windowsProductRecoveryJournalV3) error {
		raw, err := os.ReadFile(f.receiptV3)
		if err != nil {
			return err
		}
		decoded, err := DecodeUpgradeReceipt(raw)
		if err != nil || decoded.V3 == nil || decoded.V3.TransactionID != journal.TransactionID ||
			decoded.V3.TaskSetSHA256 != journal.TaskSetSHA256 ||
			fmt.Sprintf("%x", sha256.Sum256(raw)) != publishedReceiptHash {
			t.Fatalf("settled receipt diverged from published identity: receipt=%+v error=%v", decoded, err)
		}
		return nil
	}
	req.SettleCommittedAutorun = func(j windowsProductRecoveryJournalV3) (bool, error) {
		return true, completeSettledWindowsProductAutorun(j.TaskSetSHA256, func() (string, string, error) {
			if taskPresent {
				return f.journal.TaskSetSHA256, originalFull, nil
			}
			return f.journal.TaskSetSHA256, f.journal.TaskSetSHA256, nil
		}, func() (WindowsProductTaskTxn, error) {
			reopens++
			if !taskPresent {
				t.Fatal("idempotent cleanup tried to reopen already discarded task material")
			}
			return projectedTasks, nil
		})
	}
	req.RestoreSettledGUI = func(windowsProductRecoveryJournalV3) error {
		t.Fatal("settled OFF recovery tried to prove the departed GUI again")
		return nil
	}
	if _, err := reconcileWindowsProductRecovery(req); err == nil {
		t.Fatal("committed forward falsely settled without GUI proof")
	}
	assertPairFile(t, f.product, f.newProduct)
	if tasks.restoreCalls != 0 || deletes != 0 || !taskPresent {
		t.Fatalf("failed GUI proof changed committed tasks: restored=%d deleted=%d present=%v", tasks.restoreCalls, deletes, taskPresent)
	}
	healthyGUI = true
	if settled, err := reconcileWindowsProductRecovery(req); settled != nil || !errors.Is(err, interrupted) || taskPresent == afterDelete {
		t.Fatalf("OFF interruption result=%+v error=%v deletes=%d present=%v", settled, err, deletes, taskPresent)
	}
	crashAtOFF, healthyGUI, healthySupervisor = false, false, false
	raw, err := os.ReadFile(journalPath)
	if err != nil {
		t.Fatal(err)
	}
	durable, err := decodeWindowsProductRecoveryJournalV3(raw)
	if err != nil || durable.Phase != WindowsProductRecoverySettledCommit || !recoveryCommandAdmitsJournal(windowsRecoveryCommandCommitted, durable) {
		t.Fatalf("cleanup is not durably admitted by the committed recovery command: phase=%s error=%v", durable.Phase, err)
	}
	settled, err := reconcileWindowsProductRecovery(req)
	if err != nil || settled == nil || settled.Outcome != WindowsProductPairRecoverySettledCommit || forwardCalls != 2 ||
		taskPresent || deletes != 1 || reopens != map[bool]int{false: 1, true: 0}[afterDelete] {
		t.Fatalf("retry result=%+v error=%v calls=%d deletes=%d reopens=%d present=%v", settled, err, forwardCalls, deletes, reopens, taskPresent)
	}
	if _, err := os.Stat(journalPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("settled forward journal remains: %v", err)
	}
}

func TestUpgradeGUIReservationErrorReleasesTentativeLease(t *testing.T) {
	var order []string
	lease := &upgradeGUITestLease{releaseErr: os.ErrPermission}
	identity := upgradeGUIIdentitySnapshot{
		Target:     `C:\\product\\mcphub.exe`,
		GUI:        upgradeGUIProcessIdentity{PID: 101, Role: "gui", Image: `C:\\product\\mcphub.exe`, StartedAt: time.Date(2026, 9, 28, 8, 0, 0, 0, time.UTC), SameUser: true},
		Tray:       upgradeGUIProcessIdentity{PID: 102, Role: "tray", Image: `C:\\product\\mcphub.exe`, StartedAt: time.Date(2026, 9, 28, 8, 0, 1, 0, time.UTC), ParentPID: 101, SameUser: true},
		Supervisor: upgradeGUIProcessIdentity{PID: 100, Role: "supervise", Image: `C:\\product\\mcphub.exe`, StartedAt: time.Date(2026, 9, 28, 7, 0, 0, 0, time.UTC), SameUser: true},
	}
	got, err := exitAndReserveUpgradeGUIWithOps(context.Background(), "state", identity.Target, upgradeGUIExitOps{
		Observe: func(context.Context, string, string) (*upgradeGUIHeldTopology, error) {
			return &upgradeGUIHeldTopology{Identity: identity, PidportPath: "pidport", GUI: &upgradeGUITestHeldGeneration{pid: 101, role: "GUI", order: &order}, Tray: &upgradeGUITestHeldGeneration{pid: 102, role: "tray", order: &order}, Supervisor: &upgradeGUITestHeldJob{order: &order}}, nil
		},
		PreExitCheck:  func(context.Context, *upgradeGUIHeldTopology) error { return nil },
		Reserve:       func(string) (gui.OwnedSingleInstanceLease, error) { return lease, os.ErrPermission },
		PostExitCheck: func(context.Context, *upgradeGUIHeldTopology) error { return nil },
	})
	if got != nil || err == nil || !strings.Contains(err.Error(), "UPGRADE_GUI_LEASE_RELEASE_UNCONFIRMED") || lease.released != 1 {
		t.Fatalf("reservation=(%v,%v), release count=%d; want refused and released", got, err, lease.released)
	}
}

func TestUpgradeGUIStageCleanupPreservesJournalBoundSibling(t *testing.T) {
	for _, tc := range []struct {
		name      string
		journal   string
		directory bool
		wantStage bool
		wantErr   bool
	}{
		{name: "unjournaled stage removed"},
		{name: "V3 journal preserves stage", journal: WindowsProductRecoveryFileLeafV3, wantStage: true},
		{name: "uncertain journal preserves stage and reports", journal: WindowsProductPairRecoveryFileLeaf, directory: true, wantStage: true, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stateDir := t.TempDir()
			stage := filepath.Join(t.TempDir(), "mcphub.exe.new")
			body := []byte("test-owned candidate")
			if err := os.WriteFile(stage, body, 0o600); err != nil {
				t.Fatal(err)
			}
			if tc.journal != "" {
				path := filepath.Join(stateDir, tc.journal)
				if tc.directory {
					if err := os.Mkdir(path, 0o700); err != nil {
						t.Fatal(err)
					}
				} else if err := os.WriteFile(path, []byte("journal"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			err := cleanupUpgradeStagedProduct(stateDir, stage, fmt.Sprintf("%x", sha256.Sum256(body)))
			if (err != nil) != tc.wantErr {
				t.Fatalf("cleanup error=%v, want error=%v", err, tc.wantErr)
			}
			_, statErr := os.Stat(stage)
			if tc.wantStage && statErr != nil {
				t.Fatalf("journal-bound stage was removed: %v", statErr)
			}
			if !tc.wantStage && !os.IsNotExist(statErr) {
				t.Fatalf("unjournaled stage remains: %v", statErr)
			}
		})
	}
}

func TestUpgradeGUIOwnerPathBinding(t *testing.T) {
	guiRoot := t.TempDir()
	t.Setenv("LOCALAPPDATA", guiRoot)
	t.Setenv("MCPHUB_GUI_TEST_PIDPORT_DIR", "")
	stateDir := t.TempDir()
	want, err := gui.PidportPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(want, []byte("test-owned owner record"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(want+".lock", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := resolveUpgradeGUIOwnerPath()
	if err != nil || got != want || samePath(got, filepath.Join(stateDir, gui.PidportFileLeaf)) {
		t.Fatalf("GUI path=(%q,%v), want actual GUI resolver path distinct from fence root", got, err)
	}
	t.Setenv("MCPHUB_GUI_TEST_PIDPORT_DIR", t.TempDir())
	if _, err := resolveUpgradeGUIOwnerPath(); err == nil || !strings.Contains(err.Error(), "UPGRADE_GUI_LOCK_PATH_MISMATCH") {
		t.Fatalf("GUI test override error=%v, want path mismatch refusal", err)
	}
}

func TestUpgradeGUIFenceCoversExitToTxn(t *testing.T) {
	for _, tc := range []struct {
		name        string
		journal     string
		outcome     upgradeGUIProductOutcome
		lateJournal bool
		wantError   string
		wantExits   int
	}{
		{name: "v3 pending refuses", journal: WindowsProductRecoveryFileLeafV3, outcome: upgradeGUINewTransactionRequired, wantError: "UPGRADE_GUI_PENDING_RECOVERY"},
		{name: "legacy pending refuses", journal: WindowsProductPairRecoveryFileLeaf, outcome: upgradeGUINewTransactionRequired, wantError: "UPGRADE_GUI_PENDING_RECOVERY"},
		{name: "already current keeps GUI", outcome: upgradeGUIAlreadyCurrent},
		{name: "new candidate exits under fence", outcome: upgradeGUINewTransactionRequired, wantExits: 1},
		{name: "journal appears before exit", outcome: upgradeGUINewTransactionRequired, lateJournal: true, wantError: "UPGRADE_GUI_PENDING_RECOVERY"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stateDir := t.TempDir()
			if tc.journal != "" {
				if err := os.WriteFile(filepath.Join(stateDir, tc.journal), []byte("test-owned"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			fence, err := api.AcquireUpgradeFence(context.Background(), stateDir)
			if err != nil {
				t.Fatal(err)
			}
			defer fence.Release()
			exits, publications, newStages := 0, 0, 0
			var lease *upgradeGUITestLease
			gotLease, gotOutcome, err := runUpgradeGUIFencedPrelude(context.Background(), fence, stateDir, "candidate", "target", upgradeGUIFencedDeps{
				Classify: func(string, string, string) (upgradeGUIProductOutcome, error) {
					if tc.lateJournal {
						if writeErr := os.WriteFile(filepath.Join(stateDir, WindowsProductRecoveryFileLeafV3), []byte("late"), 0o600); writeErr != nil {
							t.Fatal(writeErr)
						}
					}
					return tc.outcome, nil
				},
				PublishCurrent:   func(string, string, string, WindowsProductPairMode) (bool, error) { publications++; return true, nil },
				OnNewTransaction: func() error { newStages++; return nil },
				ExitAndReserve: func(context.Context, string, string) (gui.OwnedSingleInstanceLease, error) {
					exits++
					_, acquired, probeErr := api.TryAcquireUpgradeFence(context.Background(), stateDir)
					if probeErr != nil || acquired {
						t.Fatalf("fence was not held at GUI exit: acquired=%v err=%v", acquired, probeErr)
					}
					lease = &upgradeGUITestLease{}
					return lease, nil
				},
			})
			if tc.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantError) {
					t.Fatalf("prelude error=%v, want %s", err, tc.wantError)
				}
			} else if err != nil || gotOutcome != tc.outcome {
				t.Fatalf("prelude=(%q,%v), want outcome %q", gotOutcome, err, tc.outcome)
			}
			if exits != tc.wantExits {
				t.Fatalf("GUI exits=%d, want %d", exits, tc.wantExits)
			}
			if tc.outcome == upgradeGUIAlreadyCurrent && tc.wantError == "" && publications != 1 {
				t.Fatalf("current event publications=%d, want 1", publications)
			}
			if tc.wantError != "" && publications != 0 {
				t.Fatalf("refusal published current event %d times", publications)
			}
			if newStages != tc.wantExits {
				t.Fatalf("new-transaction stages=%d, want %d before exit", newStages, tc.wantExits)
			}
			if gotLease != nil {
				if releaseErr := gotLease.ReleaseErr(); releaseErr != nil {
					t.Fatal(releaseErr)
				}
			}
			if lease != nil && lease.released != 1 {
				t.Fatalf("GUI lease releases=%d, want 1", lease.released)
			}
		})
	}
}

func TestUpgradeGUIExactGenerationOnly(t *testing.T) {
	base := upgradeGUIIdentitySnapshot{
		Target:     `C:\\product\\mcphub.exe`,
		GUI:        upgradeGUIProcessIdentity{PID: 101, Role: "gui", Image: `C:\\product\\mcphub.exe`, StartedAt: time.Date(2026, 9, 28, 8, 0, 0, 0, time.UTC), SameUser: true},
		Tray:       upgradeGUIProcessIdentity{PID: 102, Role: "tray", Image: `C:\\product\\mcphub.exe`, StartedAt: time.Date(2026, 9, 28, 8, 0, 1, 0, time.UTC), ParentPID: 101, SameUser: true},
		Supervisor: upgradeGUIProcessIdentity{PID: 100, Role: "supervise", Image: `C:\\product\\mcphub.exe`, StartedAt: time.Date(2026, 9, 28, 7, 0, 0, 0, time.UTC), SameUser: true},
	}
	for _, tc := range []struct {
		name      string
		change    func(*upgradeGUIIdentitySnapshot)
		wantError bool
	}{
		{name: "independent exact generations"},
		{name: "job owned supervisor", change: func(s *upgradeGUIIdentitySnapshot) { s.SupervisorInAnyJob = true }, wantError: true},
		{name: "supervisor newer than GUI", change: func(s *upgradeGUIIdentitySnapshot) { s.Supervisor.StartedAt = s.GUI.StartedAt.Add(time.Second) }, wantError: true},
		{name: "tray wrong parent", change: func(s *upgradeGUIIdentitySnapshot) { s.Tray.ParentPID = 999 }, wantError: true},
		{name: "tray foreign image", change: func(s *upgradeGUIIdentitySnapshot) { s.Tray.Image = `C:\\foreign\\mcphub.exe` }, wantError: true},
		{name: "tray foreign owner", change: func(s *upgradeGUIIdentitySnapshot) { s.Tray.SameUser = false }, wantError: true},
		{name: "GUI wrong role", change: func(s *upgradeGUIIdentitySnapshot) { s.GUI.Role = "daemon" }, wantError: true},
		{name: "supervisor targeted as tray", change: func(s *upgradeGUIIdentitySnapshot) { s.Tray.PID = s.Supervisor.PID }, wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			snapshot := base
			if tc.change != nil {
				tc.change(&snapshot)
			}
			err := validateUpgradeGUIIdentitySnapshot(snapshot)
			if (err != nil) != tc.wantError {
				t.Fatalf("identity error=%v, want error=%v", err, tc.wantError)
			}
		})
	}
}

func TestUpgradeGUIPriorOutcomeBeforeExitExactJournalLeaves(t *testing.T) {
	for _, tc := range []struct {
		name        string
		make        func(*testing.T, string)
		wantPresent bool
		wantErr     bool
	}{
		{name: "both absent"},
		{name: "v3 present", make: func(t *testing.T, dir string) {
			t.Helper()
			if err := os.WriteFile(filepath.Join(dir, WindowsProductRecoveryFileLeafV3), []byte("pending"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, wantPresent: true},
		{name: "legacy present", make: func(t *testing.T, dir string) {
			t.Helper()
			if err := os.WriteFile(filepath.Join(dir, WindowsProductPairRecoveryFileLeaf), []byte("pending"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, wantPresent: true},
		{name: "v3 regular and legacy directory is uncertain", make: func(t *testing.T, dir string) {
			t.Helper()
			if err := os.WriteFile(filepath.Join(dir, WindowsProductRecoveryFileLeafV3), []byte("pending"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(filepath.Join(dir, WindowsProductPairRecoveryFileLeaf), 0o700); err != nil {
				t.Fatal(err)
			}
		}, wantErr: true},
		{name: "v3 directory is uncertain", make: func(t *testing.T, dir string) {
			t.Helper()
			if err := os.Mkdir(filepath.Join(dir, WindowsProductRecoveryFileLeafV3), 0o700); err != nil {
				t.Fatal(err)
			}
		}, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if tc.make != nil {
				tc.make(t, dir)
			}
			before, err := os.ReadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			present, err := inspectWindowsProductRecoveryLeaves(dir)
			if (err != nil) != tc.wantErr || (!tc.wantErr && present != tc.wantPresent) {
				t.Fatalf("observation=(%v,%v), want present=%v error=%v", present, err, tc.wantPresent, tc.wantErr)
			}
			after, err := os.ReadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			if len(after) != len(before) {
				t.Fatalf("read-only observation changed leaf count %d -> %d", len(before), len(after))
			}
		})
	}
	missing := filepath.Join(t.TempDir(), "missing-root")
	if _, err := inspectWindowsProductRecoveryLeaves(missing); err == nil || !strings.Contains(err.Error(), "state root") {
		t.Fatalf("missing state root error=%v, want uncertainty", err)
	}
}

func TestUpgradeGUIFlagIsPositiveAndUpgradeOnly(t *testing.T) {
	prior := upgradeDispatcher
	t.Cleanup(func() { upgradeDispatcher = prior })
	var observed []bool
	upgradeDispatcher = func(cmd *cobra.Command) error {
		value, err := cmd.Flags().GetBool("terminate-gui-for-upgrade")
		if err != nil {
			return err
		}
		observed = append(observed, value)
		return nil
	}
	for _, tc := range []struct {
		name    string
		command *cobra.Command
		args    []string
	}{
		{name: "alias default", command: newUpgradeCmdReal()},
		{name: "alias opt in", command: newUpgradeCmdReal(), args: []string{"--terminate-gui-for-upgrade"}},
		{name: "install opt in", command: newInstallCmdReal(), args: []string{"--upgrade", "--terminate-gui-for-upgrade"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.command.SetOut(io.Discard)
			tc.command.SetErr(io.Discard)
			tc.command.SetArgs(tc.args)
			if err := tc.command.Execute(); err != nil {
				t.Fatalf("dispatch: %v", err)
			}
		})
	}
	if len(observed) != 3 || observed[0] || !observed[1] || !observed[2] {
		t.Fatalf("dispatcher opt-in values=%v, want [false true true]", observed)
	}
	install := newInstallCmdReal()
	install.SetOut(io.Discard)
	install.SetErr(io.Discard)
	install.SetArgs([]string{"--terminate-gui-for-upgrade"})
	if err := install.Execute(); err == nil || !strings.Contains(err.Error(), "requires --upgrade") {
		t.Fatalf("flag without upgrade error=%v, want refusal", err)
	}
}

func TestUpgradeGUIOwnedFleetStopRequiresBothPositiveUpgradeFlags(t *testing.T) {
	prior := upgradeDispatcher
	t.Cleanup(func() { upgradeDispatcher = prior })
	dispatches := 0
	upgradeDispatcher = func(cmd *cobra.Command) error {
		dispatches++
		gui, guiErr := cmd.Flags().GetBool("terminate-gui-for-upgrade")
		fleet, fleetErr := cmd.Flags().GetBool("stop-gui-owned-fleet-for-upgrade")
		if guiErr != nil || fleetErr != nil || !gui || !fleet {
			return fmt.Errorf("both positive upgrade grants required: gui=%v fleet=%v guiErr=%v fleetErr=%v", gui, fleet, guiErr, fleetErr)
		}
		return nil
	}
	for _, makeCommand := range []func() *cobra.Command{newUpgradeCmdReal, newInstallCmdReal} {
		cmd := makeCommand()
		args := []string{"--terminate-gui-for-upgrade", "--stop-gui-owned-fleet-for-upgrade"}
		if cmd.Name() == "install" {
			args = append([]string{"--upgrade"}, args...)
		}
		cmd.SetOut(io.Discard)
		cmd.SetErr(io.Discard)
		cmd.SetArgs(args)
		if err := cmd.Execute(); err != nil {
			t.Fatalf("%s two-flag dispatch: %v", cmd.Name(), err)
		}
	}
	if dispatches != 2 {
		t.Fatalf("two-flag dispatches=%d, want 2", dispatches)
	}
	for _, args := range [][]string{{"--stop-gui-owned-fleet-for-upgrade"}, {"--upgrade", "--stop-gui-owned-fleet-for-upgrade"}} {
		cmd := newInstallCmdReal()
		cmd.SetOut(io.Discard)
		cmd.SetErr(io.Discard)
		cmd.SetArgs(args)
		if err := cmd.Execute(); err == nil {
			t.Fatalf("install args %v accepted without both required grants", args)
		}
	}
	if dispatches != 2 {
		t.Fatalf("invalid flags reached upgrade dispatcher: %d", dispatches)
	}
}

func TestUpgradeGUIOptInBypassesOnlyDefaultLiveGUIRefusal(t *testing.T) {
	resetUpgradeSeams(t)
	upgradeExecutableFn = func() (string, error) { return filepath.Join(t.TempDir(), "candidate.exe"), nil }
	upgradeTargetPathFn = func() (string, error) { return filepath.Join(t.TempDir(), "mcphub.exe"), nil }
	findRunningGUIsOnTargetFn = func(string) ([]api.ProcessInfo, error) { return []api.ProcessInfo{{PID: 4321}}, nil }
	prior := v5UpgradeFn
	t.Cleanup(func() { v5UpgradeFn = prior })
	calls := 0
	v5UpgradeFn = func(*cobra.Command) error { calls++; return nil }
	defaultCmd := newUpgradeCmdReal()
	defaultCmd.SetErr(io.Discard)
	if err := runV5UpgradeReal(defaultCmd); err == nil || !strings.Contains(err.Error(), "running mcphub GUI") {
		t.Fatalf("default GUI refusal=%v", err)
	}
	if calls != 0 {
		t.Fatalf("default route entered transaction %d times", calls)
	}
	optInCmd := newUpgradeCmdReal()
	if err := optInCmd.Flags().Set("terminate-gui-for-upgrade", "true"); err != nil {
		t.Fatal(err)
	}
	if err := runV5UpgradeReal(optInCmd); err != nil || calls != 1 {
		t.Fatalf("opt-in dispatch=(%v,%d), want one transaction call", err, calls)
	}
}

func TestUpgradeGUIOptInBuildBindingAdmissionPrecedesFenceWait(t *testing.T) {
	stateDir := withTempStateDir(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	cmd := newUpgradeCmdReal()
	cmd.SetContext(ctx)
	if err := cmd.Flags().Set("terminate-gui-for-upgrade", "true"); err != nil {
		t.Fatal(err)
	}
	err := runV5UpgradeWindowsWithPaths(cmd, filepath.Join(t.TempDir(), "invalid-candidate.exe"), filepath.Join(t.TempDir(), "mcphub.exe"))
	if err == nil || !strings.Contains(err.Error(), "canonical entry build binding is missing or invalid") || errors.Is(err, context.Canceled) {
		t.Fatalf("missing immutable binding did not precede the cancelled fence wait: %v", err)
	}
	entries, readErr := os.ReadDir(stateDir)
	if readErr != nil || len(entries) != 0 {
		t.Fatalf("rejected binding created transaction state: entries=%v error=%v", entries, readErr)
	}
}

func TestUpgradeGUIPriorOutcomeBeforeExitReceipt(t *testing.T) {
	stateDir := t.TempDir()
	candidate := filepath.Join(t.TempDir(), "candidate.exe")
	target := filepath.Join(t.TempDir(), "mcphub.exe")
	for _, path := range []string{candidate, target} {
		if err := os.WriteFile(path, []byte("test-owned requested Product"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	admit := func(input binaryadmission.WindowsArtifact) (binaryadmission.WindowsArtifact, error) {
		body, err := os.ReadFile(input.Path)
		if err != nil {
			return binaryadmission.WindowsArtifact{}, err
		}
		return binaryadmission.WindowsArtifact{
			Path: input.Path, Role: binaryadmission.WindowsArtifactRoleProduct,
			Machine: 34404, Subsystem: binaryadmission.WindowsGUISubsystem,
			Version: "0.4.38", Commit: strings.Repeat("c", 40), BuildDate: "2026-09-28T00:00:00Z",
			SHA256: fmt.Sprintf("%x", sha256.Sum256(body)),
		}, nil
	}
	product, err := admit(binaryadmission.WindowsArtifact{Path: candidate, Role: binaryadmission.WindowsArtifactRoleProduct})
	if err != nil {
		t.Fatal(err)
	}
	receipt := UpgradeReceiptV3{
		Schema: UpgradeReceiptSchemaV3, TransactionID: strings.Repeat("a", 32),
		Mode: WindowsProductPairModeUpgrade, Admission: UpgradeAdmissionLocalProductV3,
		Artifact: UpgradeReceiptArtifactV3{
			Role: binaryadmission.WindowsArtifactRoleProduct, Machine: product.Machine,
			Subsystem: product.Subsystem, Version: product.Version, Commit: product.Commit,
			BuildDate: product.BuildDate, SHA256: product.SHA256,
		},
		TaskSetSHA256: strings.Repeat("b", 64),
		Retired:       UpgradeReceiptRetiredV3{WindowlessAbsent: true, AdmissionHelperAbsentFromPayload: true, RollbackImagesAbsent: true},
		InstalledAt:   "2026-09-28T00:00:01Z",
	}
	raw, err := json.Marshal(receipt)
	if err != nil {
		t.Fatal(err)
	}
	receiptPath := filepath.Join(stateDir, UpgradeReceiptSchemaV3+".json")
	if err := os.WriteFile(receiptPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	outcome, err := inspectWindowsProductUpgradeReceiptWithAdmit(stateDir, candidate, target, admit)
	if err != nil || outcome != upgradeGUIAlreadyCurrent {
		t.Fatalf("matching receipt outcome=(%q,%v), want already current", outcome, err)
	}
	after, err := os.ReadFile(receiptPath)
	if err != nil || string(after) != string(raw) {
		t.Fatalf("classification rewrote receipt: %v", err)
	}
	if err := os.WriteFile(receiptPath, []byte("invalid"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := inspectWindowsProductUpgradeReceiptWithAdmit(stateDir, candidate, target, admit); err == nil || !strings.Contains(err.Error(), "UPGRADE_GUI_PRIOR_STATE_UNVERIFIABLE") {
		t.Fatalf("corrupt receipt error=%v, want typed refusal", err)
	}
	if err := os.WriteFile(receiptPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte("drifted canonical Product"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := inspectWindowsProductUpgradeReceiptWithAdmit(stateDir, candidate, target, admit); err == nil || !strings.Contains(err.Error(), "UPGRADE_GUI_PRIOR_STATE_UNVERIFIABLE") {
		t.Fatalf("canonical/receipt mismatch error=%v, want typed refusal", err)
	}
	if err := os.Remove(receiptPath); err != nil {
		t.Fatal(err)
	}
	outcome, err = inspectWindowsProductUpgradeReceiptWithAdmit(stateDir, candidate, target, admit)
	if err != nil || outcome != upgradeGUINewTransactionRequired {
		t.Fatalf("valid different candidate outcome=(%q,%v), want new transaction", outcome, err)
	}
	if err := os.WriteFile(target, []byte("test-owned requested Product"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := inspectWindowsProductUpgradeReceiptWithAdmit(stateDir, candidate, target, admit); err == nil || !strings.Contains(err.Error(), "UPGRADE_GUI_PRIOR_STATE_UNVERIFIABLE") {
		t.Fatalf("same canonical with missing receipt error=%v, want typed refusal", err)
	}
}

// Original producer/decoder/native file lease; process absence and endpoint
// observation are controlled existing reservation seams, not GUI Functional.
func TestUpgradeGUIPriorReservationConsumesOwnerTerminalRecord(t *testing.T) {
	path := filepath.Join(apitest.HardenedTempDir(t), "gui.pidport")
	original, err := gui.AcquireSingleInstanceAt(path, 9125)
	if err != nil {
		t.Fatal(err)
	}
	originalReleased := false
	t.Cleanup(func() {
		if !originalReleased {
			originalReleased = true
			if err := original.ReleaseErr(); err != nil {
				t.Error(err)
			}
		}
	})
	lifecycle := original.OwnerLifecycle()
	if lifecycle == nil {
		t.Fatal("original acquisition did not retain its lifecycle")
	}
	if err = lifecycle.TerminalSettle(); err != nil {
		t.Fatal(err)
	}
	record, err := gui.ReadGUIOwnerRecord(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, terminal, classifyErr := record.ReservationEndpoint(); classifyErr != nil || !terminal {
		t.Fatal("original producer did not yield a decoded valid terminal record")
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := proveUpgradeGUIOwnerEndpointAbsent(canceled, record, func(context.Context, int) (int, bool, error) {
		t.Fatal("canceled terminal interpretation reached an endpoint probe")
		return 0, false, nil
	}); !errors.Is(err, context.Canceled) {
		t.Fatal("terminal interpretation lost caller cancellation")
	}
	originalReleased = true
	if err = original.ReleaseErr(); err != nil {
		t.Fatal(err)
	}
	var order []string
	checks := 0
	var acquired *gui.SingleInstanceLock
	got, err := acquireGUIOwnedPriorReservation(context.Background(), nil, guiOwnedPriorReservationOps{
		ProveNoGUIOrTray: func(ctx context.Context) error {
			checks++
			order = append(order, "GUI-absent", "tray-absent")
			current, readErr := gui.ReadGUIOwnerRecord(path)
			if readErr != nil {
				return readErr
			}
			return proveUpgradeGUIOwnerEndpointAbsent(ctx, current, func(context.Context, int) (int, bool, error) {
				t.Fatal("terminal record reached a native endpoint/port0 probe")
				return 0, false, errors.New("unexpected endpoint probe")
			})
		},
		AcquireExact: func() (gui.OwnedSingleInstanceLease, error) {
			order = append(order, "acquire-exact")
			var acquireErr error
			acquired, acquireErr = gui.AcquireSingleInstanceLockOnlyAt(path)
			return acquired, acquireErr
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if acquired != nil {
		if releaseErr := acquired.ReleaseErr(); releaseErr != nil {
			t.Fatal(releaseErr)
		}
	}
	if got == nil || got != acquired {
		t.Fatal("reservation did not return its original exact temporary lease")
	}
	if checks != 2 || strings.Join(order, ",") != "GUI-absent,tray-absent,acquire-exact,GUI-absent,tray-absent" {
		t.Fatal("terminal interpretation bypassed absence/acquisition/recheck")
	}
}

func TestUpgradeGUIPriorEndpointKeepsActiveProbeAndRefusesUnsettledRecord(t *testing.T) {
	path := filepath.Join(apitest.HardenedTempDir(t), "gui.pidport")
	owner, err := gui.AcquireSingleInstanceAt(path, 9125)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := owner.ReleaseErr(); err != nil {
			t.Error(err)
		}
	})
	record, err := gui.ReadGUIOwnerRecord(path)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	private := errors.New("PRIVATE_ENDPOINT_CAUSE")
	observer := func(_ context.Context, port int) (int, bool, error) {
		calls++
		if port != record.Port {
			t.Fatal("active endpoint port was substituted")
		}
		return 0, false, private
	}
	if err = proveUpgradeGUIOwnerEndpointAbsent(context.Background(), record, observer); !errors.Is(err, private) || calls != 1 {
		t.Fatal("active positive port bypassed its original observation/cause")
	}
	if err = owner.OwnerLifecycle().BeginHandoff("original-handoff", "original-child", 4321, 9126); err != nil {
		t.Fatal(err)
	}
	if err = owner.OwnerLifecycle().TerminalSettle(); err != nil {
		t.Fatal(err)
	}
	handoff, err := gui.ReadGUIOwnerRecord(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = proveUpgradeGUIOwnerEndpointAbsent(context.Background(), handoff, observer); err == nil || calls != 1 {
		t.Fatal("handoff was treated as absence or probed as active")
	}
	if err = os.WriteFile(path, []byte(`{"version":2,"state":"tombstone","port":0}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err = gui.ReadGUIOwnerRecord(path); err == nil {
		t.Fatal("malformed terminal record was accepted by original decoder")
	}
}

func TestPendingCurrentIntentUsesSameTargetAcrossPriorSettlement(t *testing.T) {
	now := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	path := filepath.Join(apitest.HardenedTempDir(t), "supervisor-intent.json")
	intent := api.SupervisorIntentFile{Version: 1, IntentGeneration: 8, Daemons: []api.SupervisorDaemon{}, Stops: map[string]api.DaemonIntent{}}
	journal := windowsProductRecoveryJournalV3{PreSettlement: &windowsProductPreSettlementV3{GUIOwner: windowsProductGUIOwnerConfirmedPresent,
		Supervisor: windowsProductSupervisorSettlementV1{Generation: &windowsProductSupervisorGenerationV1{PID: 103, StartedAt: now.Add(-time.Hour).UTC().Format(time.RFC3339Nano)}}}}
	for i := 0; i < 41; i++ {
		name := fmt.Sprintf(`\fixture-%d`, i)
		d := api.SupervisorDaemon{TaskName: name, Command: "mcphub.exe", Port: 9500 + i, Args: []string{"daemon", "--server", "fixture", "--daemon", "default"}}
		intent.Daemons = append(intent.Daemons, d)
		journal.FrozenPorts = append(journal.FrozenPorts, api.SupervisorFrozenPort{TaskName: name, Port: d.Port, ArgvSHA256: windowsProductArgvSHA256(append([]string{d.Command}, d.Args...))})
		journal.PreSettlement.Ports = append(journal.PreSettlement.Ports, windowsProductPortSettlementV1{TaskName: name, Port: d.Port, PreState: windowsProductPortCanonicalOwned, PrePID: 500 + i})
	}
	for i := 0; i < 2; i++ {
		name := fmt.Sprintf(`\retired-%d`, i)
		journal.FrozenPorts = append(journal.FrozenPorts, api.SupervisorFrozenPort{TaskName: name, Port: 9600 + i, ArgvSHA256: strings.Repeat("a", 64)})
		journal.PreSettlement.Ports = append(journal.PreSettlement.Ports, windowsProductPortSettlementV1{TaskName: name, Port: 9600 + i, PreState: windowsProductPortCanonicalOwned, PrePID: 600 + i})
	}
	intent.Daemons = append(intent.Daemons, api.SupervisorDaemon{TaskName: `\current-stop`, Command: "mcphub.exe", Port: 9700, Args: []string{"daemon", "--server", "fixture", "--daemon", "default"}}, api.SupervisorDaemon{TaskName: api.WeeklyRefreshTaskName, Command: "mcphub.exe", Args: []string{"workspace-weekly-refresh"}})
	intent.Stops[`\current-stop`] = api.DaemonIntent{Desired: api.IntentDesiredStopped, Reason: api.IntentReasonUserStop, UpdatedAt: now}
	write := func() {
		raw, err := json.Marshal(intent)
		if err != nil {
			t.Fatal(err)
		}
		writeStateSidecarBytes(t, path, raw)
	}
	write()
	ctx := context.Background()
	expected, err := capturePendingRuntimeExpectation(ctx, func() time.Time { return now }, func(ctx context.Context, at time.Time) (*api.SupervisorRuntimeIntent, error) {
		return api.ObserveSupervisorRuntimeIntent(ctx, path, at)
	}, func() (api.GUIOwnerControl, error) { return api.GUIOwnerControl{RunDesired: api.GUIRunRunning}, nil }, new(pendingRuntimeReceiving))
	if err != nil {
		t.Fatal(err)
	}
	observed := expandWindowsProductFrozenPorts(expected.intent.Ports)
	owners := make([]upgradeGUIPortOwner, len(observed))
	for i, row := range observed {
		owners[i] = upgradeGUIPortOwner{TaskName: row.TaskName, Port: row.Port}
		if !expected.intent.Stopped[row.TaskName] {
			owners[i].PID = 1000 + i
			owners[i].ParentPID = 203
			owners[i].StartedAt = now
			owners[i].ArgvSHA256 = row.ArgvSHA256
		}
	}
	if len(journal.FrozenPorts) != 43 || len(observed) != 42 {
		t.Fatal("fixture does not represent evolved population")
	}
	if err := validateGUIOwnedIndependentFleet(journal, observed, owners, 203); err == nil {
		t.Fatal("strict frozen comparator unexpectedly accepts evolved current intent")
	}
	for _, fallback := range []bool{false, true} {
		t.Run(fmt.Sprintf("fallback=%t", fallback), func(t *testing.T) {
			ops, _, _ := guiPriorDiagnosticOpsFixture(t)
			starts := 0
			ops.ObserveHealthy = func(ctx context.Context, _ windowsProductRecoveryJournalV3) error {
				if fallback && starts == 0 {
					return errors.New("GUI absent")
				}
				if err := expected.validate(ctx); err != nil {
					return err
				}
				return expected.validateFleet(observed, owners, 203)
			}
			ops.ProveIndependent = func(ctx context.Context, _ windowsProductRecoveryJournalV3) error {
				if err := expected.validate(ctx); err != nil {
					return err
				}
				return expected.validateFleet(observed, owners, 203)
			}
			ops.StartSupervisor = func() (SupervisorLaunch, error) { starts++; return &fixtureSupervisorLaunch{}, nil }
			if err := recoverGUIOwnedPriorSettlementWithOps(ctx, journal, ops); err != nil {
				t.Fatal(err)
			}
			if starts != map[bool]int{false: 0, true: 1}[fallback] {
				t.Fatalf("unexpected supervisor starts=%d", starts)
			}
		})
	}
	running := -1
	for i, row := range observed {
		if !expected.intent.Stopped[row.TaskName] {
			running = i
			break
		}
	}
	if running < 0 {
		t.Fatal("fixture has no running-required current member")
	}
	runningPID := owners[running].PID
	owners[running].PID = 0
	if err := expected.validateFleet(observed, owners, 203); err == nil {
		t.Fatal("missing running current member accepted")
	}
	owners[running].PID = runningPID
	owners[running].ParentPID++
	if err := expected.validateFleet(observed, owners, 203); err == nil {
		t.Fatal("wrong managed current identity accepted")
	}
	owners[running].ParentPID--
	for i := range owners {
		if expected.intent.Stopped[owners[i].TaskName] {
			owners[i].PID = 9000
			if err := expected.validateFleet(observed, owners, 203); err == nil {
				t.Fatal("current stop resumed")
			}
			owners[i].PID = 0
		}
	}
	// All positive descriptors can legitimately be stopped; none is required-running.
	for _, row := range observed {
		intent.Stops[row.TaskName] = api.DaemonIntent{Desired: api.IntentDesiredStopped, Reason: api.IntentReasonUserStop, UpdatedAt: now}
	}
	write()
	allStopped, err := capturePendingRuntimeExpectation(ctx, func() time.Time { return now }, func(ctx context.Context, at time.Time) (*api.SupervisorRuntimeIntent, error) {
		return api.ObserveSupervisorRuntimeIntent(ctx, path, at)
	}, func() (api.GUIOwnerControl, error) { return api.GUIOwnerControl{RunDesired: api.GUIRunRunning}, nil }, new(pendingRuntimeReceiving))
	if err != nil {
		t.Fatal(err)
	}
	for i := range owners {
		owners[i] = upgradeGUIPortOwner{TaskName: observed[i].TaskName, Port: observed[i].Port}
	}
	if err := allStopped.validateFleet(observed, owners, 203); err != nil {
		t.Fatalf("valid fully-stopped current fleet=%v", err)
	}
	stoppedOps, _, _ := guiPriorDiagnosticOpsFixture(t)
	stoppedOps.ObserveHealthy = func(ctx context.Context, _ windowsProductRecoveryJournalV3) error {
		if err := allStopped.validate(ctx); err != nil {
			return err
		}
		return allStopped.validateFleet(observed, owners, 203)
	}
	stoppedOps.StartSupervisor = func() (SupervisorLaunch, error) {
		t.Fatal("healthy fully-stopped fleet caused a supervisor start")
		return nil, nil
	}
	if err := recoverGUIOwnedPriorSettlementWithOps(ctx, journal, stoppedOps); err != nil {
		t.Fatalf("fully-stopped initial reuse=%v", err)
	}
	now = now.Add(25 * time.Hour)
	var ttlChanged *pendingRuntimeError
	if err := allStopped.validate(ctx); !errors.As(err, &ttlChanged) || ttlChanged.kind != pendingRuntimeChanged {
		t.Fatalf("effective-stop change not bound at receiving: %v", err)
	}
	now = now.Add(-25 * time.Hour)
	intent.IntentGeneration++
	write()
	var changed *pendingRuntimeError
	if err := expected.validate(ctx); !errors.As(err, &changed) || changed.kind != pendingRuntimeChanged {
		t.Fatalf("drift=%v", err)
	}
	// An unrelated occupant of a retired port is not queried; original native
	// absence is independently required. A reused original PID remains unknown.
	lookup := func(int) (process.PIDHandleIdentity, error) {
		return process.PIDHandleIdentity{}, process.ErrProcessNotFound
	}
	if err := validatePendingHistoricalCohort(ctx, journal, api.SupervisorLockOwner{PID: 203, StartedAt: now.UTC().Format(time.RFC3339Nano)}, owners, lookup); err != nil {
		t.Fatal(err)
	}
	lookup = func(pid int) (process.PIDHandleIdentity, error) {
		if pid == 600 {
			return process.PIDHandleIdentity{PID: pid, StartedAt: now}, nil
		}
		return process.PIDHandleIdentity{}, process.ErrProcessNotFound
	}
	if err := validatePendingHistoricalCohort(ctx, journal, api.SupervisorLockOwner{PID: 203, StartedAt: now.UTC().Format(time.RFC3339Nano)}, owners, lookup); err == nil {
		t.Fatal("unknown historical native generation accepted")
	}
	// The record is serialized; native observation is an exact time instant.
	recorded := journal.PreSettlement.Supervisor.Generation
	recordedText := recorded.StartedAt
	nativeStart, parseErr := time.Parse(time.RFC3339Nano, recordedText)
	if parseErr != nil {
		t.Fatal(parseErr)
	}
	live := process.PIDHandleIdentity{PID: recorded.PID, ExecutablePath: filepath.Join(filepath.Dir(path), "mcphub.exe"), StartedAt: nativeStart}
	lookup = func(pid int) (process.PIDHandleIdentity, error) {
		if pid == recorded.PID {
			return live, nil
		}
		return process.PIDHandleIdentity{}, process.ErrProcessNotFound
	}
	current := api.SupervisorLockOwner{PID: 203, StartedAt: now.UTC().Format(time.RFC3339Nano)}
	if err := validatePendingHistoricalCohort(ctx, journal, current, owners, lookup); err == nil {
		t.Fatal("same original native generation was treated as settled")
	}
	live.StartedAt = nativeStart.Add(time.Nanosecond)
	if err := validatePendingHistoricalCohort(ctx, journal, current, owners, lookup); err != nil {
		t.Fatalf("recycled PID with distinct exact instant retained as original: %v", err)
	}
	for _, invalid := range []string{"", "malformed", time.Time{}.Format(time.RFC3339Nano)} {
		recorded.StartedAt = invalid
		if err := validatePendingHistoricalCohort(ctx, journal, current, owners, func(int) (process.PIDHandleIdentity, error) {
			t.Fatal("invalid recorded time reached native lookup")
			return process.PIDHandleIdentity{}, nil
		}); err == nil {
			t.Fatalf("invalid recorded time accepted: %q", invalid)
		}
	}
	recorded.StartedAt = recordedText
}

func TestPendingJoinedHeldCleanupStopsInitialAndFinalReceiving(t *testing.T) {
	basis := &pendingRuntimeReceiving{intentSHA256: strings.Repeat("a", 64), stopSHA256: strings.Repeat("b", 64), guiSHA256: strings.Repeat("c", 64), generation: 8, observedAt: time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)}
	for _, final := range []bool{false, true} {
		t.Run(fmt.Sprintf("final=%t", final), func(t *testing.T) {
			primary, cleanup := errors.New("PRIVATE_PRIMARY_PATH"), errors.New("PRIVATE_CLEANUP_PATH")
			mismatch := pendingRuntimeFailure(pendingRuntimeMismatch, basis, primary)
			hold := &upgradeGUIAuthorityJobHold{closeErr: cleanup}
			held := &upgradeGUIHeldTopology{inputs: upgradeGUIObservationInputs{PendingRuntime: basis}, Supervisor: hold}
			ops, lease, launch := guiPriorDiagnosticOpsFixture(t)
			observations, reservations, starts := 0, 0, 0
			var joined error
			ops.ObserveHealthy = func(observationCtx context.Context, _ windowsProductRecoveryJournalV3) error {
				observations++
				if final && observations == 1 {
					return errors.New("initial GUI absent")
				}
				if observations > map[bool]int{false: 1, true: 2}[final] {
					t.Fatal("fatal held cleanup was re-polled")
				}
				// Same acquired topology Close and ordered join as production health.
				probeCtx, cancelProbe := context.WithCancel(observationCtx)
				defer cancelProbe()
				_, _, received := observeWindowsProductIntentPortsWithInputs(probeCtx, `C:\fixture\mcphub.exe`, []windowsProductIntentPortV1{{TaskName: `\fixture`, Port: 9137}}, false,
					func(context.Context) (map[int]int, error) { return map[int]int{9137: 501}, nil }, func(int) (process.PIDHandleIdentity, error) {
						joined = errors.Join(mismatch, held.Close())
						cancelProbe()
						return process.PIDHandleIdentity{}, joined
					})
				return received
			}
			ops.Reservation = func(context.Context) (gui.OwnedSingleInstanceLease, error) {
				reservations++
				if !final {
					t.Fatal("fatal initial close entered reservation")
				}
				return lease, nil
			}
			ops.StartSupervisor = func() (SupervisorLaunch, error) { starts++; return launch, nil }
			ops.PollInterval = time.Millisecond
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			journal := windowsProductRecoveryJournalV3{PreSettlement: &windowsProductPreSettlementV3{GUIOwner: windowsProductGUIOwnerConfirmedPresent}}
			err := recoverGUIOwnedPriorSettlementWithOps(ctx, journal, ops)
			wantEffects := map[bool]int{false: 0, true: 1}[final]
			if !errors.Is(err, context.Canceled) || !errors.Is(err, primary) || !errors.Is(err, cleanup) || !errors.Is(err, pendingRuntimeMismatch) || !errors.Is(err, pendingRuntimeCleanup) || !pendingRuntimeStopsRecovery(err) || observations != 1+wantEffects || reservations != wantEffects || starts != wantEffects || hold.closed != 1 {
				t.Fatalf("fatal receiving err=%v observations=%d reservations=%d starts=%d closes=%d", err, observations, reservations, starts, hold.closed)
			}
			parts, ok := joined.(interface{ Unwrap() []error })
			if !ok || len(parts.Unwrap()) != 2 || parts.Unwrap()[0] != mismatch || !errors.Is(parts.Unwrap()[1], cleanup) {
				t.Fatal("primary/cleanup ordering changed")
			}
			public := committedRecoveryCommandError("E_WINDOWS_PRODUCT_RECOVERY_PENDING", "recover pending prior settlement", err)
			public.runtime = basis
			message := public.Error()
			if !strings.Contains(message, "runtime_failure=CURRENT_TARGET_MISMATCH") || !strings.Contains(message, "runtime_cleanup=FAILED") || strings.Contains(message, "PRIVATE_") {
				t.Fatalf("safe joined receiving=%q", message)
			}
		})
	}
}

func TestPendingHistoricalAcquiredCleanupSurvivesLaterWrapping(t *testing.T) {
	basis := &pendingRuntimeReceiving{intentSHA256: strings.Repeat("a", 64), stopSHA256: strings.Repeat("b", 64), guiSHA256: strings.Repeat("c", 64), observedAt: time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)}
	for _, acquireFailed := range []bool{false, true} {
		t.Run(fmt.Sprintf("acquisition-error=%t", acquireFailed), func(t *testing.T) {
			var primary error = errors.New("PRIVATE_IDENTITY_OR_ACQUISITION")
			if acquireFailed {
				primary = windows.ERROR_INVALID_PARAMETER
			}
			cleanup := errors.New("PRIVATE_CLOSE")
			hold := &upgradeGUIAuthorityJobHold{identityErr: primary, closeErr: cleanup}
			_, lookupErr := lookupPendingHistoricalIdentityWithHold(501, func(int) (process.HeldPIDObservation, error) {
				if acquireFailed {
					return hold, primary
				}
				return hold, nil
			})
			if !errors.Is(lookupErr, primary) || !errors.Is(lookupErr, cleanup) || !errors.Is(lookupErr, pendingRuntimeCleanup) || hold.closed != 1 {
				t.Fatalf("acquiring owner lost outcomes: %v closes=%d", lookupErr, hold.closed)
			}
			// Native identity receiving must not flatten fatal close to formatted text.
			identity := process.PIDHandleIdentity{PID: 501, ExecutablePath: `C:\fixture\mcphub.exe`, StartedAt: basis.observedAt}
			_, verifiedErr := verifyUpgradeGUIHeldIdentity(upgradeGUITestIdentityReader{identity}, 501, identity.ExecutablePath, identity.StartedAt, func(int) (process.PIDHandleIdentity, error) { return process.PIDHandleIdentity{}, lookupErr })
			if !errors.Is(verifiedErr, primary) || !errors.Is(verifiedErr, cleanup) || !pendingRuntimeStopsRecovery(verifiedErr) {
				t.Fatal("identity receiver erased acquiring-owner cleanup")
			}
			historical := pendingRuntimeFailure(pendingRuntimeHistorical, basis, verifiedErr)
			ops, _, _ := guiPriorDiagnosticOpsFixture(t)
			ops.ObserveHealthy = func(context.Context, windowsProductRecoveryJournalV3) error { return historical }
			ops.Reservation = func(context.Context) (gui.OwnedSingleInstanceLease, error) {
				t.Fatal("historical cleanup entered fallback")
				return nil, nil
			}
			journal := windowsProductRecoveryJournalV3{PreSettlement: &windowsProductPreSettlementV3{GUIOwner: windowsProductGUIOwnerConfirmedPresent}}
			err := recoverGUIOwnedPriorSettlementWithOps(context.Background(), journal, ops)
			if !errors.Is(err, primary) || !errors.Is(err, cleanup) || !errors.Is(err, pendingRuntimeHistorical) || !pendingRuntimeStopsRecovery(err) {
				t.Fatalf("historical wrapper lost fatal cleanup: %v", err)
			}
			public := committedRecoveryCommandError("E_WINDOWS_PRODUCT_RECOVERY_PENDING", "recover pending prior settlement", err)
			public.runtime = basis
			if text := public.Error(); !strings.Contains(text, "runtime_failure=HISTORICAL_COHORT_UNCONFIRMED") || !strings.Contains(text, "runtime_cleanup=FAILED") || strings.Contains(text, "PRIVATE_") {
				t.Fatalf("safe historical receiving=%q", text)
			}
		})
	}
	_, absenceErr := lookupPendingHistoricalIdentityWithHold(501, func(int) (process.HeldPIDObservation, error) { return nil, windows.ERROR_INVALID_PARAMETER })
	if !errors.Is(absenceErr, process.ErrProcessNotFound) || errors.Is(absenceErr, pendingRuntimeCleanup) {
		t.Fatalf("actual no-resource absence=%v", absenceErr)
	}
}

func TestPendingCancellationRetainsRoleAndCurrentPortCaptureOutcomes(t *testing.T) {
	now := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	target := `C:\fixture\mcphub.exe`
	basis := &pendingRuntimeReceiving{intentSHA256: strings.Repeat("a", 64), stopSHA256: strings.Repeat("b", 64), guiSHA256: strings.Repeat("c", 64), observedAt: now}
	t.Run("role-hold identity receiver", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		primary, cleanup := errors.New("PRIVATE_ROLE_PRIMARY"), errors.New("PRIVATE_ROLE_CLOSE")
		query := &upgradeGUIAuthorityJobHold{closeErr: cleanup}
		role := &upgradeGUIAuthorityHold{identity: process.PIDHandleIdentity{PID: 501, ExecutablePath: target, StartedAt: now}}
		inputs := upgradeGUIObservationInputs{PendingRuntime: basis, HoldTermination: func(int) (process.HeldPIDGeneration, error) { return role, nil }, CurrentIdentity: func(int) (process.PIDHandleIdentity, error) {
			failure := pendingRuntimeCloseError(primary, basis, query.Close())
			cancel()
			return process.PIDHandleIdentity{}, failure
		}}
		_, held, err := holdUpgradeGUIRole(ctx, 501, target, now, "gui", inputs)
		if held != nil || !errors.Is(err, context.Canceled) || !errors.Is(err, primary) || !errors.Is(err, cleanup) || !pendingRuntimeStopsRecovery(err) || query.closed != 1 || role.closed != 1 {
			t.Fatalf("cancelled role lost acquired outcomes: %v roleclose=%d queryclose=%d", err, role.closed, query.closed)
		}
	})
	t.Run("current port capture second native identity", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		primary, cleanup := errors.New("PRIVATE_CAPTURE_PRIMARY"), errors.New("PRIVATE_CAPTURE_CLOSE")
		query := &upgradeGUIAuthorityJobHold{closeErr: cleanup}
		identity := process.PIDHandleIdentity{PID: 501, ExecutablePath: target, StartedAt: now}
		argv := []string{target, "daemon", "--server", "fixture", "--daemon", "default"}
		rows := []windowsProductIntentPortV1{{TaskName: `\fixture`, Port: 9137, ArgvSHA256: windowsProductArgvSHA256(argv)}}
		lookups := 0
		inputs := upgradeGUIObservationInputs{PendingRuntime: basis, CurrentIdentity: func(int) (process.PIDHandleIdentity, error) {
			lookups++
			if lookups == 1 {
				return identity, nil
			}
			failure := pendingRuntimeCloseError(primary, basis, query.Close())
			cancel()
			return process.PIDHandleIdentity{}, failure
		}, ParentPID: func(int) (int, error) { return 203, nil }, SIDMatches: func(int) (bool, error) { return true, nil }}
		_, _, _, err := captureUpgradeGUIPortOwnersFromSnapshot(ctx, target, 203, [32]byte{1}, rows, inputs, func(context.Context) (map[int]int, error) { return map[int]int{9137: 501}, nil }, func(context.Context, []int) (map[int]process.ProcessIdentity, error) {
			return map[int]process.ProcessIdentity{501: {PID: 501, ExecutablePath: target, CommandLine: strings.Join(argv, " "), CreationDateUnix: now.Unix()}}, nil
		})
		if !errors.Is(err, context.Canceled) || !errors.Is(err, primary) || !errors.Is(err, cleanup) || !pendingRuntimeStopsRecovery(err) || lookups != 2 || query.closed != 1 {
			t.Fatalf("cancelled capture lost acquired outcomes: %v lookups=%d closes=%d", err, lookups, query.closed)
		}
	})
	t.Run("nil-error cancellation remains cancellation", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		_, _, err := observeWindowsProductIntentPortsWithInputs(ctx, target, []windowsProductIntentPortV1{{TaskName: `\fixture`, Port: 9137}}, false, func(context.Context) (map[int]int, error) { return map[int]int{9137: 501}, nil }, func(int) (process.PIDHandleIdentity, error) {
			cancel()
			return process.PIDHandleIdentity{PID: 501, ExecutablePath: target, StartedAt: now}, nil
		})
		if !errors.Is(err, context.Canceled) || errors.Is(err, pendingRuntimeCleanup) || pendingRuntimeStopsRecovery(err) {
			t.Fatalf("nil-error cancellation changed meaning: %v", err)
		}
	})
}
