package api

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"mcp-local-hub/internal/clients"
	"mcp-local-hub/internal/config"
)

// TestW10_SyntheticReceivingCrossesFrozenInstallFileBoundary proves the one
// admitted synthetic receiving path: public frozen-plan mutation, materializer,
// real managed core, temporary Codex file, v2 journal/projection/event, and
// existing receiver. It never starts a task, listener, or external process.
func TestW10_SyntheticReceivingCrossesFrozenInstallFileBoundary(t *testing.T) {
	preparePreflightBinaryChecks(t)
	t.Setenv(AllowClientConfigSymlinkEnv, "0")
	priorConsent := InteractiveSymlinkConsent
	InteractiveSymlinkConsent = nil
	t.Cleanup(func() { InteractiveSymlinkConsent = priorConsent })
	fixture := newW10NativeColdObservationFixture(t)
	// Global already speaks HTTP: only the real project stdio table can require an alias.
	const globalConfig = "[mcp_servers.w10-fixture]\nurl = \"http://127.0.0.1:9292/mcp\"\nenabled = false\ntool_timeout_sec = 45\n"
	if err := os.WriteFile(fixture.client.ConfigPath(), []byte(globalConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	projectRoot, err := filepath.EvalSymlinks(hardenedTempDir(t))
	if err != nil {
		t.Fatal(err)
	}
	projectCodex := filepath.Join(projectRoot, ".codex")
	if err := SecureCreateParentDirForConfigLock(projectCodex); err != nil {
		t.Fatal(err)
	}
	projectPath := filepath.Join(projectCodex, "config.toml")
	const projectConfig = "[mcp_servers.w10-fixture]\ncommand = \"uvx\"\nargs = [\"w10-fixture\"]\nenabled = true\n"
	if err := SecureWriteClientConfig(projectPath, []byte(projectConfig)); err != nil {
		t.Fatal(err)
	}
	assertProjectUnchanged := func() {
		t.Helper()
		got, err := os.ReadFile(projectPath)
		if err != nil || string(got) != projectConfig {
			t.Fatalf("project Codex config changed or became unreadable: %v", err)
		}
	}
	rawManifest, err := yaml.Marshal(fixture.manifest)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := buildRawManifestInstallPlan(fixture.manifest, BuildPlanOpts{
		ClientsInclude:   []string{"codex-cli"},
		CodexProjectRoot: projectRoot,
		CodexWorkingDir:  projectRoot,
	}, rawManifest)
	if err != nil {
		t.Fatalf("plan first managed install against the project layer: %v", err)
	}
	if len(plan.ClientUpdates) != 1 {
		t.Fatalf("first plan has %d client updates, want 1", len(plan.ClientUpdates))
	}
	update := plan.ClientUpdates[0]
	if update.Client != "codex-cli" || update.Path != fixture.client.ConfigPath() ||
		update.EntryName != "w10-fixture-mcphub" || update.codexAlreadyConfigured {
		t.Fatalf("first plan did not freeze a new global Codex alias: %+v", update)
	}
	assertProjectUnchanged()
	// Keep the existing fixture-owned relay path; all binding decisions come from the planner.
	plan.installRelayExePath = fixture.plan.installRelayExePath
	fixture.plan = plan
	beforeConfig, err := os.ReadFile(fixture.client.ConfigPath())
	if err != nil || string(beforeConfig) != globalConfig {
		t.Fatalf("planning changed the global Codex config or made it unreadable: %v", err)
	}
	core := &w10SyntheticReceivingCore{inner: managedRegistrationInstallCoreV1{api: fixture.api}}
	codex, ok := clients.AsCodexTransportClient(fixture.client)
	if !ok {
		t.Fatalf("temporary client %T cannot relocate Codex entries", fixture.client)
	}
	materializeCalls := 0
	materializeRows := -1
	var firstProjectSHA256 string
	deps := fixture.deps(core, func(_ context.Context, _ *API, manifest *config.ServerManifest, plan *Plan, _ InstallOpts, _ ClientRoutingAuthorityRequest, _ io.Writer) error {
		materializeCalls++
		materializeRows = len(plan.ClientUpdates)
		if materializeRows != 1 {
			t.Fatalf("materializer received %d client updates, want 1", materializeRows)
		}
		update := plan.ClientUpdates[0]
		capture := plan.managedCodexActivation
		if capture == nil {
			t.Fatal("real fixture relocation has no managed receipt collector")
		}
		result, err := codex.RelocateHTTPEntry(clients.CodexHTTPRelocation{
			SourceEntryName: manifest.Name,
			TargetEntryName: update.EntryName,
			Entry:           installClientEntryV1(manifest.Name, update, plan.installRelayExePath),
			ExpectedSource:  clients.CodexTransportHTTP,
			WriteConfig:     capture.firstProjectWriter(manifest.Name, update.EntryName, clients.CodexTransportHTTP, nil),
		})
		if err != nil {
			return err
		}
		firstProjectSHA256 = capture.projectSHA256
		capture.observe(result)
		return nil
	})
	mutation := &w10InstallCommandMutation{fixture: fixture, deps: deps}
	receiver := &commandReceiverFake{settlement: CommandSettlementV1{CommitState: "settled"}}
	settlement, err := (CommandCoordinator{Mutation: mutation, Receiver: receiver}).Install(context.Background(), fixture.opts)
	if err != nil || settlement.CommitState != "settled" {
		t.Fatalf("synthetic receiving settlement = %#v, %v", settlement, err)
	}
	if mutation.calls != 1 || materializeCalls != 1 || materializeRows != 1 || core.calls != 1 || receiver.calls != 1 {
		t.Fatalf("mutation/materialize/rows/core/receiver = %d/%d/%d/%d/%d", mutation.calls, materializeCalls, materializeRows, core.calls, receiver.calls)
	}
	if core.report == nil || len(core.report.Rows) != 1 || core.report.Rows[0].Settlement != clients.ManagedRegistrationSettlementSettled || len(core.report.Events) != 1 || core.report.Events[0].EventID != "managed-registration-reconcile-settled.v2" {
		t.Fatalf("managed core report = %#v", core.report)
	}
	afterConfig, err := os.ReadFile(fixture.client.ConfigPath())
	if err != nil || string(afterConfig) == string(beforeConfig) {
		t.Fatalf("temporary client config did not cross boundary: %q, %v", afterConfig, err)
	}
	assertProjectUnchanged()
	reader, ok := fixture.client.(interface {
		GetEntry(string) (*clients.MCPEntry, error)
	})
	if !ok {
		t.Fatalf("temporary client %T cannot read Codex entries", fixture.client)
	}
	logical, err := reader.GetEntry("w10-fixture")
	if err != nil || logical != nil {
		t.Fatalf("logical entry after receiving = %#v, %v", logical, err)
	}
	physical, err := reader.GetEntry("w10-fixture-mcphub")
	if err != nil || physical == nil || physical.ToolTimeoutSec != 45 {
		t.Fatalf("physical entry after receiving = %#v, %v", physical, err)
	}
	journal, err := newManagedRegistrationJournalStore(fixture.stateDir)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := journal.read(context.Background())
	if err != nil || !managedRegistrationJournalSettled(stored) {
		t.Fatalf("v2 journal = %#v, %v", stored, err)
	}
	if len(stored.Rows) != 1 {
		t.Fatalf("journal rows = %d, want one", len(stored.Rows))
	}
	settled := stored.Rows[0]
	if settled.After.EnabledState != clients.ManagedRegistrationDisabled {
		t.Fatalf("first managed settlement lost explicit disabled state: %v", settled.After.EnabledState)
	}
	receipt, err := managedRegistrationCodexAliasRelocationV1(stored, settled, fixture.manifest.Name, fixture.plan.ClientUpdates[0].EntryName)
	if err != nil || receipt.String() == "" || settled.CodexAliasRelocationV1 != receipt {
		t.Fatalf("settled journal misses the exact first-relocation witness: %v", err)
	}
	pending := settled
	pending.Settlement = managedRegistrationSettlementProjectionDone
	if _, err := managedRegistrationCodexAliasRelocationV1(stored, pending, fixture.manifest.Name, fixture.plan.ClientUpdates[0].EntryName); err == nil {
		t.Fatal("a not-yet-settled row qualified for an alias witness")
	}
	rawEntries, err := ReadStateFileInodeAnchored(fixture.stateDir + string(os.PathSeparator) + managedEntriesFileLeaf)
	if err != nil {
		t.Fatal(err)
	}
	var entries ManagedEntries
	if err := json.Unmarshal(rawEntries, &entries); err != nil || len(entries.Entries) != 1 {
		t.Fatalf("enriched managed entries = %#v, %v", entries, err)
	}
	entry := entries.Entries[0]
	if entry.Client != "codex-cli" || entry.Server != "w10-fixture" || entry.DesiredProjectionSHA256.String() == "" || entry.ConfigPathSHA256.String() == "" || entry.EntryKeySHA256.String() == "" {
		t.Fatalf("enriched managed entry = %#v", entry)
	}
	if _, err := os.Lstat(projectPath + ".lock"); !os.IsNotExist(err) {
		t.Fatalf("observing the project created a config lock or the outcome is unknown: %v", err)
	}
	version, commit, _ := deps.BuildInfo()
	checkW10NativeColdObservation(t, fixture, update, managedRegistrationReleaseIdentity{Version: version, Commit: commit}, rawManifest, afterConfig, journal, stored)
	assertProjectUnchanged()
	t.Run("first context is exact and absent from legacy rows", func(t *testing.T) {
		ctx := context.Background()
		version, commit, _ := deps.BuildInfo()
		product := managedRegistrationReleaseIdentity{Version: version, Commit: commit}
		source := fixture.plan.managedCodexFirstSource
		declared := source.firstInput(product)
		first := managedCodexPhysicalFirstInput(declared, firstProjectSHA256)
		if first == "" {
			t.Fatal("the exact first relocation did not settle its physical project observation")
		}
		observe := func(required *string) error {
			_, err := readManagedRegistrationCodexAliasOrigin(ctx, journal, fixture.stateDir, fixture.manifest.Name, fixture.plan.ClientUpdates[0].EntryName, settled.TargetGroupIdentitySHA256, required)
			return err
		}
		if err := observe(&first); err != nil {
			t.Fatalf("original first-write context was not read: %v", err)
		}
		if err := observe(&declared); err == nil {
			t.Fatal("path-only input matched a physical first write")
		}
		other := source
		other.workingDir = filepath.Join(projectRoot, "other")
		wrong := managedCodexPhysicalFirstInput(other.firstInput(product), firstProjectSHA256)
		if err := observe(&wrong); err == nil {
			t.Fatal("changed declared working directory matched the first write")
		}
		other = source
		other.revision = ManifestHashContent(append(append([]byte(nil), rawManifest...), '\n'))
		wrong = managedCodexPhysicalFirstInput(other.firstInput(product), firstProjectSHA256)
		if err := observe(&wrong); err == nil {
			t.Fatal("changed raw manifest revision matched the first write")
		}
		// Both the original V1 row and the later declared-only R2 row are
		// readable, but cannot satisfy a physical first-context observation.
		old := stored
		old.Rows = append([]managedRegistrationJournalRow(nil), stored.Rows...)
		declaredOnly, err := managedRegistrationFingerprintFromHex(settled.codexFirstContext(declared))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := journal.write(ctx, stored); err != nil {
				t.Errorf("restore fixture journal: %v", err)
			}
		})
		for _, marker := range []clients.ManagedRegistrationFingerprint{{}, declaredOnly} {
			old.Rows[0].CodexFirstContextV1 = marker
			if err := journal.write(ctx, old); err != nil {
				t.Fatal(err)
			}
			if err := observe(nil); err != nil {
				t.Fatalf("legacy V1 origin is no longer readable: %v", err)
			}
			if err := observe(&first); err == nil {
				t.Fatal("legacy row qualified as physical first-context evidence")
			}
		}
	})
	t.Run("interactive write route skips the optional project scope", func(t *testing.T) {
		t.Setenv(RequireSingleUserHomeEnv, "0")
		consent, writer := InteractiveSymlinkConsent, clients.WriteConfigFile
		t.Cleanup(func() {
			InteractiveSymlinkConsent = consent
			clients.WriteConfigFile = writer
		})
		InteractiveSymlinkConsent = func(string, string, string) bool {
			t.Fatal("an observation must not ask for consent")
			return false
		}
		const image = "fixture default writer image"
		path, calls := fixture.client.ConfigPath(), 0
		clients.WriteConfigFile = func(gotPath string, gotImage []byte) error {
			calls++
			if gotPath != path || string(gotImage) != image {
				t.Fatal("the original default writer did not receive its exact request")
			}
			return nil
		}
		capture := &managedInstallCodexActivation{firstSource: fixture.plan.managedCodexFirstSource, projectContext: t.Context()}
		write := capture.firstProjectWriter(fixture.manifest.Name, fixture.plan.ClientUpdates[0].EntryName, clients.CodexTransportHTTP, nil)
		if err := write(path, []byte(image)); err != nil || calls != 1 || capture.projectSHA256 != "" {
			t.Fatalf("interactive route writer calls = %d, has project origin = %t, err = %v", calls, capture.projectSHA256 != "", err)
		}
	})
	t.Run("recovery does not revive a retired alias witness", func(t *testing.T) {
		ctx := context.Background()
		managed, ok := clients.AsManagedRegistrationClient(fixture.client)
		if !ok {
			t.Fatal("temporary client has no managed registration capability")
		}
		reconciler, err := NewManagedRegistrationReconciler(ManagedRegistrationReconcilerOptions{
			StateDir: fixture.stateDir,
			Clients:  map[string]clients.ManagedRegistrationClient{settled.ClientID: managed},
			Now:      func() time.Time { return fixture.now },
			BackupIO: managedRegistrationBackupIO{},
			ResolveRecoveryEntryName: func(ctx context.Context, _ string, snapshot clients.ManagedRegistrationEntrySnapshot) (string, error) {
				return managed.ResolveManagedRegistrationEntryName(ctx, []string{fixture.plan.ClientUpdates[0].EntryName}, snapshot)
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := reconciler.Recover(ctx); err != nil {
			t.Fatal(err)
		}
		stationary, err := journal.read(ctx)
		if err != nil || len(stationary.Rows) != 1 || stationary.Rows[0].CodexAliasRelocationV1 != receipt {
			t.Fatalf("stationary settled journal lost its witness: %v", err)
		}

		conflict := settled
		conflict.Settlement = clients.ManagedRegistrationSettlementConflict
		conflict.Phase = ManagedRegistrationPhaseRecover
		conflict.FailureID = ManagedRegistrationFailurePreconditionConflict
		rawConflict, err := json.Marshal(conflict)
		if err != nil {
			t.Fatal(err)
		}
		var oldRow managedRegistrationJournalRowWire
		if err := json.Unmarshal(rawConflict, &oldRow); err != nil || oldRow.CodexAliasRelocationV1 != nil || oldRow.CodexFirstContextV1 != nil {
			t.Fatalf("a conflicted row persisted its witness: %v", err)
		}

		// Simulate an older transition that persisted the witness before revoking it.
		oldRow.CodexAliasRelocationV1 = &receipt
		oldRow.CodexFirstContextV1 = &settled.CodexFirstContextV1
		rawHistory, err := json.Marshal(map[string]any{
			"schema":                  stored.Schema,
			"generation_id":           stored.GenerationID,
			"release_identity_sha256": stored.ReleaseIdentitySHA256,
			"rows":                    []managedRegistrationJournalRowWire{oldRow},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := WriteStateFileBytesAtomic(journal.path, rawHistory); err != nil {
			t.Fatal(err)
		}
		if _, err := reconciler.Recover(ctx); err != nil {
			t.Fatal(err)
		}
		recovered, err := journal.read(ctx)
		if err != nil || !managedRegistrationJournalSettled(recovered) || len(recovered.Rows) != 1 ||
			recovered.Rows[0].CodexAliasRelocationV1.String() != "" || recovered.Rows[0].CodexFirstContextV1.String() != "" {
			t.Fatalf("recovered journal did not settle without the retired witness: %v", err)
		}
	})
}

type w10SyntheticReceivingCore struct {
	inner  managedRegistrationInstallCore
	calls  int
	report *ManagedRegistrationReconcileReport
}

func (c *w10SyntheticReceivingCore) ReconcileInstall(ctx context.Context, input managedRegistrationFrozenInstallInput) (*ManagedRegistrationReconcileReport, error) {
	c.calls++
	report, err := c.inner.ReconcileInstall(ctx, input)
	c.report = report
	return report, err
}
