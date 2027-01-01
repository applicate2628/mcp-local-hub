//go:build windows

package cli

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/autostart"
	"mcp-local-hub/internal/binaryadmission"
	"mcp-local-hub/internal/gui"
)

type upgradeGUIReservedOwner struct {
	pidportPath string
	generation  string
}

// An output failure after the prepared journal was read back must be reported
// after the committed GUI handoff. Operational and owner cleanup errors still
// bar the handoff.
func finishUpgradeGUIBeforeReporting(operationErr, preparedOutputErr error, finishGUI func() error) error {
	if operationErr == nil && finishGUI != nil {
		operationErr = finishGUI()
	}
	if operationErr == nil {
		return preparedOutputErr
	}
	if preparedOutputErr == nil {
		return operationErr
	}
	return errors.Join(operationErr, preparedOutputErr)
}

// finishIndependentUpgradeGUI runs after Product settlement while the outer
// upgrade fence is still held. Failure here means the Product committed and
// GUI return is unconfirmed.
func finishIndependentUpgradeGUI(
	ctx context.Context, stateDir string, prior upgradeGUIReservedOwner, committed WindowsProductCommitted, lease gui.OwnedSingleInstanceLease,
	request func(context.Context, string, autostart.Options, ...autostart.OwnerStartRequestOption) error,
	verify func(context.Context, string, string, string, string, int) error,
) error {
	if lease == nil {
		return errors.New("UPGRADE_GUI_RETURN_UNCONFIRMED: GUI reservation missing after Product commit")
	}
	if err := lease.ReleaseErr(); err != nil {
		return fmt.Errorf("UPGRADE_GUI_LEASE_RELEASE_UNCONFIRMED: release after Product commit: %w", err)
	}
	product := committed.Artifact
	if committed.Schema != UpgradeReceiptSchemaV3 || committed.Outcome != WindowsProductPairCommittedOutcome ||
		!cleanAbsolutePath(product.Path) || product.Role != binaryadmission.WindowsArtifactRoleProduct ||
		product.Version == "" || product.Commit == "" || !validLowerHexSHA256(product.SHA256) ||
		!cleanAbsolutePath(prior.pidportPath) || prior.generation == "" {
		return errors.New("UPGRADE_GUI_RETURN_UNCONFIRMED: committed Product or prior GUI identity is incomplete")
	}

	// Use the bounded Windows upgrade health budget for the native task request
	// and strict endpoint proof. Each stage inherits command cancellation.
	limit, cancel := context.WithTimeout(ctx, defaultSupervisorLockReleaseTimeout)
	defer cancel()
	observe := false
	err := api.NewAPI().AdmitGUIAutomaticTaskStart(func() error {
		if err := limit.Err(); err != nil {
			return err
		}
		intent, err := api.ReadSupervisorIntent(filepath.Join(stateDir, "supervisor-intent.json"))
		if err != nil {
			return fmt.Errorf("read installed supervisor intent: %w", err)
		}
		mode := intent.EffectiveOwnerMode()
		if !mode.Valid() {
			return fmt.Errorf("invalid installed supervisor owner mode %q", mode)
		}
		if mode != autostart.OwnerModeGUI {
			return nil
		}
		opts := autostart.Options{OwnerMode: mode, StrictMode: intent.StrictMode}
		if err := request(limit, product.Path, opts, autostart.OwnerStartUnlessActive); err != nil && !errors.Is(err, autostart.ErrOwnerAlreadyStarting) {
			return err
		}
		observe = true
		return nil
	})
	if ensureAliveStartSuppressionReason(err) != "" {
		return nil
	}
	if err != nil {
		return fmt.Errorf("UPGRADE_GUI_RETURN_UNCONFIRMED: GUI task admission or submission after Product commit: %w", err)
	}
	if !observe {
		return nil
	}

	// The GUI needs the settings lock to start. Wait after its release and
	// require the new owner record to survive installed Product verification.
	_, err = waitEnsureAliveGUIReadiness(limit, prior.generation, func() (gui.GUIOwnerRecord, error) {
		return gui.ReadGUIOwnerRecord(prior.pidportPath)
	}, func(ctx context.Context, port int) error {
		return verify(ctx, prior.pidportPath, product.Path, product.Version, product.Commit, port)
	})
	if err != nil {
		return fmt.Errorf("UPGRADE_GUI_RETURN_UNCONFIRMED: after Product commit: %w", err)
	}
	return nil
}
