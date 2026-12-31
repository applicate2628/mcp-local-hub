//go:build windows

package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/autostart"
	"mcp-local-hub/internal/binaryadmission"
	"mcp-local-hub/internal/scheduler"
)

type windowsProductTxnRequest struct {
	JournalAllowance     WindowsProductJournalAllowance
	journalReadEvidence  *windowsProductJournalReadEvidence
	EntryBundle          *stagedWindowsCanonicalEntrySetV2
	Context              context.Context
	StateDir             string
	ProductPath          string
	CanonicalEntryPath   string
	IdentityPath         string
	EntrySet             *stagedWindowsCanonicalEntrySetV1
	LegacyWindowlessPath string
	StagedProduct        string
	Mode                 WindowsProductPairMode
	ReplacementAuthority windowsProductReplacementAuthority
	StartSupervisor      func(string) (SupervisorLaunch, error)
	WaitSupervisorReady  func(context.Context, string, binaryadmission.WindowsArtifact) error
	RestartPrior         func(string) (SupervisorLaunch, error)
	SettleSuccessor      func(string) error
}

var newWindowsProductTxnFn = newWindowsProductTxn

func newWindowsProductTxn(req windowsProductTxnRequest) (*WindowsProductTxn, error) {
	return newWindowsProductTxnWith(req, newWindowsProductPairTaskStore, scheduler.BeginOwnedEntrypointTaskTxnWithStore)
}

func newWindowsProductTxnWith(
	req windowsProductTxnRequest,
	createStore func(string) (*windowsProductPairTaskStore, error),
	beginTasks func(context.Context, string, string, string, scheduler.RetainedTaskXMLStore) (*scheduler.OwnedEntrypointTaskTxn, error),
) (*WindowsProductTxn, error) {
	if req.Context == nil {
		req.Context = context.Background()
	}
	missingStage := req.StagedProduct == "" && (req.EntryBundle == nil || !req.EntryBundle.selective)
	if req.StateDir == "" || req.ProductPath == "" || req.LegacyWindowlessPath == "" || missingStage {
		return nil, errors.New("Windows product wiring: state and artifact paths are required")
	}
	if req.EntrySet != nil && req.EntryBundle != nil {
		return nil, errors.New("legacy and current entry stages coexist")
	}
	if err := validateWindowsProductJournalOperation(req.Context, req.JournalAllowance); err != nil {
		return nil, err
	}
	if req.journalReadEvidence == nil {
		req.journalReadEvidence = &windowsProductJournalReadEvidence{}
	}
	store, err := createStore(req.StateDir)
	if err != nil {
		if store != nil {
			if cleanupErr := store.Close(); cleanupErr != nil {
				err = errors.Join(err, fmt.Errorf("UPGRADE_GUI_TASK_STORE_CLEANUP_UNCONFIRMED: constructor task store: %w", cleanupErr))
			}
		}
		return nil, err
	}
	var taskTxn *scheduler.OwnedEntrypointTaskTxn
	if req.EntrySet != nil || req.EntryBundle != nil {
		if req.EntrySet != nil && req.EntrySet.original == nil || req.EntryBundle != nil && req.EntryBundle.original == nil || req.CanonicalEntryPath == "" || req.IdentityPath == "" || samePath(req.CanonicalEntryPath, req.ProductPath) {
			return nil, errors.Join(errors.New("Windows complete-set wiring requires original stage and distinct explicit paths"), store.Close())
		}
		taskTxn, err = scheduler.BeginOwnedEntrypointTaskTxnForCanonicalEntrySetWithStore(req.Context,
			filepath.Join(req.StateDir, "windows-product-entrypoint.lock"), req.CanonicalEntryPath, req.LegacyWindowlessPath, req.ProductPath, store)
	} else {
		taskTxn, err = beginTasks(req.Context, filepath.Join(req.StateDir, "windows-product-entrypoint.lock"), req.LegacyWindowlessPath, req.ProductPath, store)
	}
	if err != nil {
		if cleanupErr := store.Close(); cleanupErr != nil {
			return nil, errors.Join(err, fmt.Errorf("UPGRADE_GUI_TASK_STORE_CLEANUP_UNCONFIRMED: constructor task store: %w", cleanupErr))
		}
		return nil, err
	}
	tasks := &windowsProductPairTaskOwner{txn: taskTxn, store: store}
	return &WindowsProductTxn{journalReadEvidence: req.journalReadEvidence, constructorStore: store, Opts: WindowsProductTxnOpts{
		JournalAllowance: req.JournalAllowance, journalReadEvidence: req.journalReadEvidence,
		Context: req.Context, StateDir: req.StateDir, ProductPath: req.ProductPath,
		CanonicalEntryPath: req.CanonicalEntryPath, IdentityPath: req.IdentityPath, EntrySet: req.EntrySet, EntryBundle: req.EntryBundle,
		LegacyWindowlessPath: req.LegacyWindowlessPath, StagedProduct: req.StagedProduct,
		ReceiptV3Path: filepath.Join(req.StateDir, UpgradeReceiptSchemaV3+".json"),
		ReceiptV2Path: filepath.Join(req.StateDir, UpgradeReceiptSchemaV2+".json"),
		Mode:          req.Mode, ReplacementAuthority: req.ReplacementAuthority, Tasks: tasks,
		Deps: WindowsProductTxnDeps{
			StartSupervisor: req.StartSupervisor, WaitSupervisorReady: req.WaitSupervisorReady,
			RestartPrior: req.RestartPrior, SettleSuccessor: req.SettleSuccessor,
			PublishCommitted: windowsProductEventPublisher(req.StateDir),
		},
	}}, nil
}

func windowsProductEventPublisher(stateDir string) func(WindowsProductCommitEvent) (string, error) {
	return func(event WindowsProductCommitEvent) (string, error) {
		if event.EntrySet != nil && event.EntryBundle != nil {
			return "", errors.New("legacy and current committed event arms coexist")
		}
		log, err := api.OpenSupervisorEventLog(filepath.Join(stateDir, api.SupervisorEventLogFileLeaf))
		if err != nil {
			return "", err
		}
		defer log.Close()
		record := api.SupervisorEvent{
			SchemaVersion: api.SupervisorEventSchemaVersion,
			TS:            event.InstalledAt, Severity: api.SupervisorEventSeverityInfo,
			Source: api.SupervisorEventSourceMigration, Event: "windows-product-committed",
			Body: map[string]any{
				"schema": event.Schema, "transaction_id": event.TransactionID,
				"mode": string(event.Mode), "receipt_sha256": event.ReceiptSHA256,
				"artifact": map[string]any{
					"role": event.Artifact.Role, "subsystem": event.Artifact.Subsystem,
					"machine": event.Artifact.Machine,
					"version": event.Artifact.Version, "commit": event.Artifact.Commit,
					"build_date": event.Artifact.BuildDate, "sha256": event.Artifact.SHA256,
				},
				"task_set_sha256": event.TaskSetSHA256,
				"retired": map[string]any{
					"windowless_absent":                    event.Retired.WindowlessAbsent,
					"admission_helper_absent_from_payload": event.Retired.AdmissionHelperAbsentFromPayload,
					"rollback_images_absent":               event.Retired.RollbackImagesAbsent,
				},
			},
		}
		if event.EntrySet != nil {
			record.Body["entry_set"] = event.EntrySet
		}
		if event.EntryBundle != nil {
			record.Body["entry_set"] = event.EntryBundle
		}
		prepared, err := api.PrepareSupervisorEvent(record)
		if err != nil {
			return "", err
		}
		digest, err := log.PersistPendingVerified(prepared)
		if err != nil {
			return digest, err
		}
		_ = log.TryReplayPending()
		return digest, nil
	}
}

type upgradeGUIProductOutcome string

const (
	upgradeGUIAlreadyCurrent         upgradeGUIProductOutcome = "UPGRADE_GUI_ALREADY_CURRENT"
	upgradeGUINewTransactionRequired upgradeGUIProductOutcome = "UPGRADE_GUI_NEW_TRANSACTION_REQUIRED"
)

type windowsProductReceiptEvidence struct {
	present                 bool
	match                   bool
	canonicalMatchesReceipt bool
	sourceMatchesCanonical  bool
	targetErr               error
	raw                     []byte
	receipt                 *UpgradeReceiptV3
}

// inspectWindowsProductReceiptEvidence shares the Product-owned read-only
// match with event reconciliation. Publication remains the existing writer.
func inspectWindowsProductReceiptEvidence(stateDir, sourceProduct, targetProduct string, mode WindowsProductPairMode, admit func(binaryadmission.WindowsArtifact) (binaryadmission.WindowsArtifact, error)) (windowsProductReceiptEvidence, error) {
	raw, err := os.ReadFile(filepath.Join(stateDir, UpgradeReceiptSchemaV3+".json"))
	if errors.Is(err, os.ErrNotExist) {
		return windowsProductReceiptEvidence{}, nil
	}
	if err != nil {
		return windowsProductReceiptEvidence{}, fmt.Errorf("read committed Windows product receipt: %w", err)
	}
	evidence := windowsProductReceiptEvidence{present: true}
	source, err := admit(binaryadmission.WindowsArtifact{
		Path: sourceProduct, Role: binaryadmission.WindowsArtifactRoleProduct,
	})
	if err != nil {
		return evidence, fmt.Errorf("admit source product for committed-event reconciliation: %w", err)
	}
	target, err := admit(binaryadmission.WindowsArtifact{
		Path: targetProduct, Role: binaryadmission.WindowsArtifactRoleProduct,
	})
	if err != nil {
		evidence.targetErr = err
		return evidence, nil
	}
	decoded, err := DecodeUpgradeReceipt(raw)
	if err != nil || decoded.V3 == nil {
		return evidence, fmt.Errorf("decode committed Windows product receipt: %w", err)
	}
	receipt := decoded.V3
	evidence.raw, evidence.receipt = raw, receipt
	evidence.sourceMatchesCanonical = sameWindowsProductIdentity(source, target)
	evidence.canonicalMatchesReceipt = target.SHA256 == receipt.Artifact.SHA256 &&
		target.Machine == receipt.Artifact.Machine &&
		target.Subsystem == receipt.Artifact.Subsystem &&
		target.Version == receipt.Artifact.Version &&
		target.Commit == receipt.Artifact.Commit &&
		target.BuildDate == receipt.Artifact.BuildDate
	evidence.match = windowsProductPairReceiptModeMatches(receipt.Mode, mode) && evidence.sourceMatchesCanonical && evidence.canonicalMatchesReceipt
	return evidence, nil
}

func inspectWindowsProductUpgradeReceiptWithAdmit(stateDir, sourceProduct, targetProduct string, admit func(binaryadmission.WindowsArtifact) (binaryadmission.WindowsArtifact, error)) (upgradeGUIProductOutcome, error) {
	source, err := admit(binaryadmission.WindowsArtifact{Path: sourceProduct, Role: binaryadmission.WindowsArtifactRoleProduct})
	if err != nil {
		return "", fmt.Errorf("UPGRADE_GUI_PRIOR_STATE_UNVERIFIABLE: admit requested Product: %w", err)
	}
	target, err := admit(binaryadmission.WindowsArtifact{Path: targetProduct, Role: binaryadmission.WindowsArtifactRoleProduct})
	if err != nil {
		return "", fmt.Errorf("UPGRADE_GUI_PRIOR_STATE_UNVERIFIABLE: admit prior canonical Product: %w", err)
	}
	evidence, err := inspectWindowsProductReceiptEvidence(stateDir, sourceProduct, targetProduct, WindowsProductPairModeUpgrade, admit)
	if err != nil || evidence.targetErr != nil {
		return "", fmt.Errorf("UPGRADE_GUI_PRIOR_STATE_UNVERIFIABLE: receipt/canonical proof: %w", errors.Join(err, evidence.targetErr))
	}
	if evidence.match {
		return upgradeGUIAlreadyCurrent, nil
	}
	if evidence.present && !evidence.canonicalMatchesReceipt {
		return "", errors.New("UPGRADE_GUI_PRIOR_STATE_UNVERIFIABLE: prior canonical Product and V3 receipt disagree")
	}
	if !evidence.present && sameWindowsProductIdentity(source, target) {
		return "", errors.New("UPGRADE_GUI_PRIOR_STATE_UNVERIFIABLE: requested Product occupies canonical path without V3 receipt")
	}
	return upgradeGUINewTransactionRequired, nil
}

func inspectWindowsProductUpgradeReceipt(stateDir, sourceProduct, targetProduct string) (upgradeGUIProductOutcome, error) {
	return inspectWindowsProductUpgradeReceiptWithAdmit(stateDir, sourceProduct, targetProduct, binaryadmission.AdmitWindowsRole)
}

func reconcileWindowsProductReceipt(stateDir, sourceProduct, targetProduct string, mode WindowsProductPairMode) (bool, error) {
	evidence, err := inspectWindowsProductReceiptEvidence(stateDir, sourceProduct, targetProduct, mode, binaryadmission.AdmitWindowsRole)
	if err != nil || !evidence.match {
		return false, err
	}
	return publishWindowsProductReceipt(stateDir, evidence.raw, evidence.receipt)
}

func reconcileSettledWindowsProductReceipt(stateDir, targetProduct string, journal windowsProductRecoveryJournalV3) (bool, error) {
	evidence, err := inspectWindowsProductReceiptEvidence(stateDir, targetProduct, targetProduct, journal.Mode, binaryadmission.AdmitWindowsRole)
	if err != nil || !evidence.match {
		return false, err
	}
	receipt := evidence.receipt
	if receipt.TransactionID != journal.TransactionID || receipt.Mode != journal.Mode ||
		receipt.Artifact.SHA256 != journal.Product.NewSHA256 || receipt.TaskSetSHA256 != journal.TaskSetSHA256 {
		return false, fmt.Errorf("%w: settled Product receipt differs from its journal", ErrWindowsProductRecoveryIdentity)
	}
	return publishWindowsProductReceipt(stateDir, evidence.raw, receipt)
}

func publishWindowsProductReceipt(stateDir string, raw []byte, receipt *UpgradeReceiptV3) (bool, error) {
	digest := fmt.Sprintf("%x", sha256.Sum256(raw))
	event := WindowsProductCommitEvent{
		Schema: receipt.Schema, TransactionID: receipt.TransactionID, Mode: receipt.Mode,
		Artifact: receipt.Artifact, TaskSetSHA256: receipt.TaskSetSHA256,
		Retired: receipt.Retired, ReceiptSHA256: digest, InstalledAt: receipt.InstalledAt,
	}
	if _, err := windowsProductEventPublisher(stateDir)(event); err != nil {
		return false, fmt.Errorf("%w: reconcile receipt_sha256=%s: %v", ErrWindowsProductPairCommittedObservabilityFailed, digest, err)
	}
	return true, nil
}

func reconcileWindowsCanonicalEntryNoop(ctx context.Context, stateDir string, mode WindowsProductPairMode, source *stagedWindowsCanonicalEntrySetV1, tasks WindowsProductTaskTxn) (bool, error) {
	return reconcileStagedCanonicalEntryNoop(ctx, stateDir, mode, source, func(receipt UpgradeReceiptV3) error { return receiveCanonicalNoopReceipt(stateDir, tasks, receipt) })
}

func reconcileWindowsCurrentEntryNoop(ctx context.Context, stateDir string, mode WindowsProductPairMode, source *stagedWindowsCanonicalEntrySetV2, tasks WindowsProductTaskTxn) (bool, error) {
	return reconcileStagedCurrentEntryNoop(ctx, stateDir, mode, source, func(receipt UpgradeReceiptV3) error { return receiveCanonicalNoopReceipt(stateDir, tasks, receipt) })
}

func receiveCanonicalNoopReceipt(stateDir string, tasks WindowsProductTaskTxn, receipt UpgradeReceiptV3) error {
	if tasks == nil {
		return errors.New("complete-set no-op requires its original Task transaction")
	}
	if err := tasks.InventoryExport(); err != nil {
		return err
	}
	digest, err := verifyWindowsProductTaskSet(tasks, receipt.Mode, receipt.TaskSetSHA256, false)
	if err != nil {
		return err
	}
	if digest != receipt.TaskSetSHA256 {
		return errors.New("complete-set no-op Task runtime differs from committed receipt")
	}
	raw, err := api.ReadStateFileInodeAnchored(filepath.Join(stateDir, UpgradeReceiptSchemaV3+".json"))
	if err != nil {
		return err
	}
	decoded, err := DecodeUpgradeReceipt(raw)
	if err != nil || decoded.V3 == nil {
		return errors.Join(errors.New("complete-set no-op receipt readback unavailable"), err)
	}
	actual, err := json.Marshal(decoded.V3)
	if err != nil {
		return err
	}
	expected, err := json.Marshal(receipt)
	if err != nil {
		return err
	}
	if !bytes.Equal(actual, expected) {
		return errors.New("complete-set no-op receipt changed during Task receiving")
	}
	event := WindowsProductCommitEvent{Schema: receipt.Schema, TransactionID: receipt.TransactionID, Mode: receipt.Mode, Artifact: receipt.Artifact, EntrySet: receipt.EntrySet, EntryBundle: receipt.EntryBundle,
		TaskSetSHA256: receipt.TaskSetSHA256, Retired: receipt.Retired, ReceiptSHA256: fmt.Sprintf("%x", sha256.Sum256(raw)), InstalledAt: receipt.InstalledAt}
	if _, err := windowsProductEventPublisher(stateDir)(event); err != nil {
		return err
	}
	if err := settleWindowsProductAutorun(tasks, receipt.Mode, receipt.TaskSetSHA256); err != nil {
		return fmt.Errorf("settle complete-set no-op GUI autorun projection: %w", err)
	}
	return tasks.DiscardRecoveryStore()
}

func reconcileWiredWindowsProductPairRecovery(req windowsProductPairRecoveryRequest) (*WindowsProductPairRecoverySettled, error) {
	if req.Context == nil {
		req.Context = context.Background()
	}
	if req.Deps.ReopenTasks == nil {
		req.Deps.ReopenTasks = func(ctx context.Context, recovery WindowsProductPairTaskRecovery) (WindowsProductPairTaskTxn, error) {
			store, err := reopenWindowsProductPairTaskStore(req.StateDir, recovery, true)
			if err != nil {
				return nil, err
			}
			backups := make([]scheduler.OwnedEntrypointTaskBackup, 0, len(recovery.Backups))
			for _, backup := range recovery.Backups {
				backups = append(backups, scheduler.OwnedEntrypointTaskBackup{TaskName: backup.TaskName, Ref: backup.Ref, SHA256: backup.SHA256})
			}
			txn, err := scheduler.ReopenOwnedEntrypointTaskTxnWithStore(
				ctx,
				filepath.Join(req.StateDir, "windows-product-pair-entrypoint.lock"),
				req.CLIPath,
				req.WindowlessPath,
				store,
				backups,
			)
			if err != nil {
				return nil, err
			}
			return &windowsProductPairTaskOwner{txn: txn, store: store}, nil
		}
	}
	if req.Deps.DiscardTaskStore == nil {
		req.Deps.DiscardTaskStore = func(recovery WindowsProductPairTaskRecovery) error {
			store, err := reopenWindowsProductPairTaskStore(req.StateDir, recovery, false)
			if err != nil {
				return err
			}
			return store.Close()
		}
	}
	if req.ReconcileCommitted == nil {
		req.ReconcileCommitted = func(journal windowsProductPairRecoveryJournal) error {
			raw, err := api.ReadStateFileInodeAnchored(journal.Receipt.Path)
			if err != nil {
				return fmt.Errorf("read recovered committed Windows product pair receipt: %w", err)
			}
			pair, err := binaryadmission.AdmitWindowsProductPair(
				binaryadmission.WindowsArtifact{Path: req.CLIPath, Role: binaryadmission.WindowsArtifactRoleCLI, SHA256: journal.CLI.NewSHA256},
				binaryadmission.WindowsArtifact{Path: req.WindowlessPath, Role: binaryadmission.WindowsArtifactRoleWindowless, SHA256: journal.Windowless.NewSHA256},
			)
			if err != nil {
				return fmt.Errorf("admit recovered committed Windows product pair: %w", err)
			}
			reconciled, err := reconcileWindowsProductPairCommit(raw, pair, pair, journal.Mode, windowsProductPairEventPublisher(req.StateDir))
			if err != nil {
				return err
			}
			if !reconciled {
				return errors.New("recovered committed Windows product pair receipt no longer matches its canonical pair")
			}
			return nil
		}
	}
	return reconcileWindowsProductPairRecovery(req)
}

func reconcileWiredWindowsProductRecovery(req windowsProductRecoveryRequest) (*WindowsProductPairRecoverySettled, error) {
	return reconcileWindowsProductRecovery(wireWindowsProductRecoveryRequest(req))
}

func wireWindowsProductRecoveryRequest(req windowsProductRecoveryRequest) windowsProductRecoveryRequest {
	if req.Context == nil {
		req.Context = context.Background()
	}
	if req.Deps.ReopenTasks == nil {
		req.Deps.ReopenTasks = func(ctx context.Context, recovery WindowsProductPairTaskRecovery) (WindowsProductTaskTxn, error) {
			store, err := reopenWindowsProductPairTaskStore(req.StateDir, recovery, true)
			if err != nil {
				return nil, err
			}
			backups := make([]scheduler.OwnedEntrypointTaskBackup, 0, len(recovery.Backups))
			for _, backup := range recovery.Backups {
				backups = append(backups, scheduler.OwnedEntrypointTaskBackup{
					TaskName: backup.TaskName, Ref: backup.Ref, SHA256: backup.SHA256,
				})
			}
			txn, err := scheduler.ReopenOwnedEntrypointTaskTxnWithStore(
				ctx, filepath.Join(req.StateDir, "windows-product-entrypoint.lock"),
				req.LegacyWindowlessPath, req.ProductPath, store, backups,
			)
			if err != nil {
				return nil, err
			}
			return &windowsProductPairTaskOwner{txn: txn, store: store}, nil
		}
	}
	if req.Deps.ReopenEntrySetTasks == nil {
		req.Deps.ReopenEntrySetTasks = func(ctx context.Context, recovery WindowsProductPairTaskRecovery, targets binaryadmission.WindowsCanonicalEntrySetTargetsV1) (WindowsProductTaskTxn, error) {
			return reopenCanonicalEntryTasks(ctx, req.StateDir, req.LegacyWindowlessPath, recovery, targets.CanonicalEntryPath, targets.ProductPath)
		}
	}
	if req.Deps.ReopenEntryBundleTasks == nil {
		req.Deps.ReopenEntryBundleTasks = func(ctx context.Context, recovery WindowsProductPairTaskRecovery, targets binaryadmission.WindowsCanonicalEntrySetTargetsV2) (WindowsProductTaskTxn, error) {
			return reopenCanonicalEntryTasks(ctx, req.StateDir, req.LegacyWindowlessPath, recovery, targets.CanonicalEntryPath, targets.ProductPath)
		}
	}
	if req.Deps.DiscardTaskStore == nil {
		req.Deps.DiscardTaskStore = func(recovery WindowsProductPairTaskRecovery) error {
			store, err := reopenWindowsProductPairTaskStore(req.StateDir, recovery, false)
			if err != nil {
				return err
			}
			return store.Close()
		}
	}
	if req.Deps.PublishCommitted == nil {
		req.Deps.PublishCommitted = windowsProductEventPublisher(req.StateDir)
	}
	if req.SettleCommittedAutorun == nil {
		req.SettleCommittedAutorun = func(journal windowsProductRecoveryJournalV3) (bool, error) {
			if journal.Mode != WindowsProductPairModeUpgrade {
				return false, nil
			}
			var off bool
			err := (&api.API{}).WithGUIOwnerControl(func(control api.GUIOwnerControl) error {
				off = control.AutorunEnabled != nil && !*control.AutorunEnabled
				return nil
			})
			if err != nil || !off {
				return off, err
			}
			prior, additional := req.LegacyWindowlessPath, ""
			if hasCanonicalEntryArm(journal) {
				prior, additional = canonicalJournalEntryPath(journal), req.LegacyWindowlessPath
			}
			err = completeSettledWindowsProductAutorun(journal.TaskSetSHA256, func() (string, string, error) {
				return scheduler.ObserveOwnedGUIAutorunTaskSet(req.Context,
					filepath.Join(req.StateDir, "windows-product-entrypoint.lock"),
					prior, additional, req.ProductPath, autostart.WindowsTaskName)
			}, func() (WindowsProductTaskTxn, error) {
				return reopenWindowsProductRecoveryTasks(req, req.Deps, journal)
			})
			return true, err
		}
	}
	if req.ReconcileCommitted == nil {
		req.ReconcileCommitted = func(journal windowsProductRecoveryJournalV3) error {
			if journal.EntryBundle != nil {
				matched, err := reconcileCurrentEntryCommitReceipt(req.Context, req.StateDir, journal, withWindowsProductDefaults(WindowsProductTxnDeps{PublishCommitted: windowsProductEventPublisher(req.StateDir)}))
				if err != nil {
					return err
				}
				if !matched {
					return errors.New("recovered current receipt no longer matches original journal")
				}
				return nil
			} else if journal.EntrySet != nil {
				matched, err := reconcileCanonicalEntryCommitReceipt(req.Context, req.StateDir, journal, withWindowsProductDefaults(WindowsProductTxnDeps{PublishCommitted: windowsProductEventPublisher(req.StateDir)}))
				if err != nil {
					return err
				}
				if !matched {
					return errors.New("recovered complete-set receipt no longer matches its original journal")
				}
				return nil
			}
			reconciled, err := reconcileSettledWindowsProductReceipt(req.StateDir, req.ProductPath, journal)
			if err != nil {
				return err
			}
			if !reconciled {
				return errors.New("recovered committed Windows product receipt no longer matches canonical product")
			}
			return nil
		}
	}
	return req
}

func validateWiredWindowsProductPendingRecovery(req windowsProductRecoveryRequest, j windowsProductRecoveryJournalV3) error {
	return validateWindowsProductPendingRecovery(wireWindowsProductRecoveryRequest(req), j)
}

func windowsProductPairEventPublisher(stateDir string) func(WindowsProductPairCommitEvent) (string, error) {
	return func(event WindowsProductPairCommitEvent) (string, error) {
		log, err := api.OpenSupervisorEventLog(filepath.Join(stateDir, api.SupervisorEventLogFileLeaf))
		if err != nil {
			return "", err
		}
		defer log.Close()
		prepared, err := api.PrepareSupervisorEvent(api.SupervisorEvent{
			SchemaVersion: api.SupervisorEventSchemaVersion,
			TS:            event.InstalledAt,
			Severity:      api.SupervisorEventSeverityInfo,
			Source:        api.SupervisorEventSourceMigration,
			Event:         "windows-product-pair-committed",
			Body: map[string]any{
				"schema": event.Schema, "mode": string(event.Mode), "receipt_schema": event.ReceiptSchema,
				"receipt_sha256": event.ReceiptSHA256, "version": event.Pair.CLI.Version,
				"commit": event.Pair.CLI.Commit, "build_date": event.Pair.CLI.BuildDate,
				"cli":        map[string]any{"role": event.Pair.CLI.Role, "subsystem": binaryadmission.WindowsCUISubsystem, "sha256": event.Pair.CLI.SHA256},
				"windowless": map[string]any{"role": event.Pair.Windowless.Role, "subsystem": binaryadmission.WindowsGUISubsystem, "sha256": event.Pair.Windowless.SHA256},
			},
		})
		if err != nil {
			return "", err
		}
		digest, err := log.PersistPendingVerified(prepared)
		if err != nil {
			return digest, err
		}
		_ = log.TryReplayPending()
		return digest, nil
	}
}

func reconcileWindowsProductPairCommit(raw []byte, source, target binaryadmission.WindowsProductPair, mode WindowsProductPairMode, publish func(WindowsProductPairCommitEvent) (string, error)) (bool, error) {
	decoded, err := DecodeUpgradeReceipt(raw)
	if err != nil || decoded.V2 == nil {
		return false, fmt.Errorf("decode committed Windows product pair receipt: %w", err)
	}
	if !windowsProductPairReceiptModeMatches(decoded.V2.Mode, mode) {
		return false, nil
	}
	if !sameProductPairIdentity(source, target) || !sameProductPairIdentity(target, decoded.V2.Artifacts) {
		return false, nil
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(raw))
	event := WindowsProductPairCommitEvent{
		Schema: WindowsProductPairCommittedSchemaV1, Mode: mode, ReceiptSchema: UpgradeReceiptSchemaV2,
		ReceiptSHA256: digest, InstalledAt: decoded.V2.InstalledAt, Pair: target,
	}
	if _, err := publish(event); err != nil {
		return false, fmt.Errorf("%w: reconcile receipt_sha256=%s: %v", ErrWindowsProductPairCommittedObservabilityFailed, digest, err)
	}
	return true, nil
}

type windowsProductPairTaskOwner struct {
	txn   *scheduler.OwnedEntrypointTaskTxn
	store *windowsProductPairTaskStore
}

func (o *windowsProductPairTaskOwner) InventoryExport() error { return o.txn.InventoryExport() }
func (o *windowsProductPairTaskOwner) RecoveryDescriptor() (WindowsProductPairTaskRecovery, error) {
	backups := o.txn.Backups()
	converted := make([]WindowsProductPairTaskBackup, 0, len(backups))
	for _, backup := range backups {
		converted = append(converted, WindowsProductPairTaskBackup{TaskName: backup.TaskName, Ref: backup.Ref, SHA256: backup.SHA256})
	}
	return WindowsProductPairTaskRecovery{StoreRoot: o.store.RootPath(), Backups: converted}, nil
}
func (o *windowsProductPairTaskOwner) RewriteCommand() error { return o.txn.RewriteCommand() }
func (o *windowsProductPairTaskOwner) VerifyRuntime() error  { return o.txn.VerifyRuntime() }
func (o *windowsProductPairTaskOwner) VerifyRuntimeSHA256() (string, error) {
	return o.txn.VerifyRuntimeSHA256()
}

// Current settings and the Product task lease jointly authorize the one
// permitted disappearance. An absent preference uses the ordinary task set.
func (o *windowsProductPairTaskOwner) verifyUpgradeRuntimeSHA256(expected string, replay bool) (digest string, retErr error) {
	retErr = (&api.API{}).WithGUIOwnerControl(func(control api.GUIOwnerControl) error {
		if control.AutorunEnabled == nil || *control.AutorunEnabled {
			var err error
			digest, err = o.VerifyRuntimeSHA256()
			return err
		}
		projected, full, err := o.txn.VerifyRuntimeAfterGUIAutorunRemoval(autostart.WindowsTaskName, replay)
		if err != nil {
			return err
		}
		digest = projected
		if expected != "" && expected == full {
			// A historical journal can bind the original full set while the
			// original task is still present and independently verified.
			digest = full
		}
		if expected != "" && full == "" && digest != expected {
			return errors.New("GUI autorun task is absent and the surviving task set does not match the committed digest")
		}
		return nil
	})
	return digest, retErr
}

// The settled digest can prove continued absence even if task material has
// already been discarded. Any pending deletion still needs the original XML.
func completeSettledWindowsProductAutorun(expected string, observe func() (projected, full string, err error), reopen func() (WindowsProductTaskTxn, error)) (retErr error) {
	projected, full, err := observe()
	if err != nil {
		return err
	}
	if expected == full {
		return nil
	}
	if expected != projected {
		return errors.New("observed task set differs from settled Product digest")
	}
	tasks, err := reopen()
	if err != nil {
		return err
	}
	defer func() { retErr = errors.Join(retErr, tasks.Close()) }()
	owner, ok := tasks.(windowsProductUpgradeTaskOwner)
	if !ok {
		return errors.New("settled GUI autorun task owner is unavailable")
	}
	return owner.settleUpgradeAutorun(expected)
}

func (o *windowsProductPairTaskOwner) settleUpgradeAutorun(expected string) error {
	return (&api.API{}).WithGUIOwnerControl(func(control api.GUIOwnerControl) error {
		if control.AutorunEnabled == nil || *control.AutorunEnabled {
			digest, err := o.VerifyRuntimeSHA256()
			if err == nil && digest != expected {
				err = errors.New("current GUI autorun policy differs from the committed task set")
			}
			return err
		}
		return o.txn.SettleGUIAutorunRemoval(autostart.WindowsTaskName, expected)
	})
}

func (o *windowsProductPairTaskOwner) settleRestoredUpgradeAutorun() error {
	return (&api.API{}).WithGUIOwnerControl(func(control api.GUIOwnerControl) error {
		if control.AutorunEnabled == nil || *control.AutorunEnabled {
			return nil
		}
		return o.txn.SettleRestoredGUIAutorunRemoval(autostart.WindowsTaskName)
	})
}

func (o *windowsProductPairTaskOwner) RestoreImport() error        { return o.txn.RestoreImport() }
func (o *windowsProductPairTaskOwner) DiscardRecoveryStore() error { return o.store.Close() }
func (o *windowsProductPairTaskOwner) Close() error                { return o.txn.Close() }

type windowsProductPairTaskStore = api.RetainedTaskXMLMaterialStore

func newWindowsProductPairTaskStore(stateDir string) (*windowsProductPairTaskStore, error) {
	return api.CreateRetainedTaskXMLStore(stateDir)
}

func reopenWindowsProductPairTaskStore(stateDir string, recovery WindowsProductPairTaskRecovery, requireRoot bool) (*windowsProductPairTaskStore, error) {
	hashes := make(map[string]string, len(recovery.Backups))
	for _, backup := range recovery.Backups {
		if backup.Ref == "" || filepath.Base(backup.Ref) != backup.Ref || strings.ContainsAny(backup.Ref, `/\`) || backup.SHA256 == "" {
			return nil, errors.New("retained task rollback descriptor contains an invalid opaque ref")
		}
		if prior, exists := hashes[backup.Ref]; exists && prior != backup.SHA256 {
			return nil, errors.New("retained task rollback descriptor repeats an opaque ref with different identity")
		}
		hashes[backup.Ref] = backup.SHA256
	}
	return api.ReopenRetainedTaskXMLStore(stateDir, recovery.StoreRoot, hashes, requireRoot)
}

func reopenCanonicalEntryTasks(ctx context.Context, stateDir, legacy string, recovery WindowsProductPairTaskRecovery, canonical, product string) (WindowsProductTaskTxn, error) {
	store, err := reopenWindowsProductPairTaskStore(stateDir, recovery, true)
	if err != nil {
		return nil, err
	}
	backups := make([]scheduler.OwnedEntrypointTaskBackup, 0, len(recovery.Backups))
	for _, backup := range recovery.Backups {
		backups = append(backups, scheduler.OwnedEntrypointTaskBackup{TaskName: backup.TaskName, Ref: backup.Ref, SHA256: backup.SHA256})
	}
	txn, err := scheduler.ReopenOwnedEntrypointTaskTxnForCanonicalEntrySetWithStore(ctx,
		filepath.Join(stateDir, "windows-product-entrypoint.lock"), canonical, legacy, product, store, backups)
	if err != nil {
		// Keep the journal-owned XML available for the next recovery attempt.
		return nil, err
	}
	return &windowsProductPairTaskOwner{txn: txn, store: store}, nil
}
