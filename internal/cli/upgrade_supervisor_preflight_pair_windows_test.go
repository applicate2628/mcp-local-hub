//go:build windows

package cli

import (
	"context"
	"errors"
	"io"
	"os/exec"
	"strings"
	"testing"

	"mcp-local-hub/internal/binaryadmission"
	"mcp-local-hub/internal/gui"
)

func TestUpgradeGUIOwnedPairCurrentPreflightRefusalPreservesPrior(t *testing.T) {
	f, verifyPrior := newQualifiedCurrentUpgradeCommandFixture(t)
	targets, err := binaryadmission.CanonicalEntryTargetsV2(f.target)
	if err != nil {
		t.Fatal(err)
	}
	useQualifiedUpgradeCommandTransaction(t, f, targets.ProductPath, targets.IdentityPath, true)
	cmd := newUpgradeCmdReal()
	cmd.SetContext(t.Context())
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	for _, flag := range []string{"terminate-gui-for-upgrade", "stop-gui-owned-fleet-for-upgrade"} {
		if err := cmd.Flags().Set(flag, "true"); err != nil {
			t.Fatal(err)
		}
	}

	refused := errors.New("injected supervisor independence refusal")
	attempts := 0
	deps := upgradeGUIFencedDepsForCommand(cmd)
	deps.PreflightPair = func(ctx context.Context, exe string, source upgradeSupervisorProbeSource) error {
		if exe != f.candidate || source == nil || f.factoryCalls != 1 {
			t.Fatal("preflight did not receive the executing Product after admission")
		}
		// Verify the retained original image against the real parent handle.
		// Refuse at the launch boundary without creating a child.
		return preflightUpgradeSupervisorWithStart(ctx, exe, source, func(probe *exec.Cmd, _ func() *exec.Cmd) (*exec.Cmd, error) {
			attempts++
			if probe.Path != exe {
				t.Fatal("preflight selected a different supervisor image")
			}
			return nil, refused
		})
	}
	deps.ObservePair = func(context.Context, string, string) (*upgradeGUIHeldTopology, error) {
		t.Fatal("observed the incumbent pair despite preflight refusal")
		return nil, nil
	}
	deps.ExitPair = func(context.Context, *upgradeGUIHeldTopology, *WindowsProductTxn) (gui.OwnedSingleInstanceLease, error) {
		t.Fatal("stopped the incumbent pair despite preflight refusal")
		return nil, nil
	}
	deps.ExitAndReserve = func(context.Context, string, string) (gui.OwnedSingleInstanceLease, error) {
		t.Fatal("fell back to independent GUI exit")
		return nil, nil
	}
	previous := runInstallUpgradeWindowsFn
	t.Cleanup(func() { runInstallUpgradeWindowsFn = previous })
	runInstallUpgradeWindowsFn = func(context.Context, UpgradeOpts) error {
		t.Fatal("upgrade lifecycle began despite preflight refusal")
		return nil
	}

	err = runV5UpgradeWindowsWithPathsAndDepsAndInput(cmd, f.candidate, f.target, deps, f.input)
	if !errors.Is(err, refused) || !strings.Contains(err.Error(), "UPGRADE_GUI_SUPERVISOR_INDEPENDENCE_UNPROVEN") || attempts != 1 {
		t.Fatalf("preflight refusal: attempts=%d err=%v", attempts, err)
	}
	if f.txn.prepared != nil || len(*f.order) != 0 || !f.tasks.closed || f.tasks.discarded {
		t.Fatalf("unexpected lifecycle work: prepared=%t order=%v tasks=%+v", f.txn.prepared != nil, *f.order, f.tasks)
	}
	if present, err := inspectWindowsProductRecoveryLeaves(f.stateDir); err != nil || present {
		t.Fatalf("recovery journal after refusal: present=%t err=%v", present, err)
	}
	verifyPrior()
}
