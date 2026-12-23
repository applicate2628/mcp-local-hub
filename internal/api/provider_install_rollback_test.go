package api

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"mcp-local-hub/internal/clients"
)

func setupProviderInstallFailureFixture(t *testing.T, name string) (string, string, string, *AdoptPlan, *providerLifecycleFake, providerTransactionDeps) {
	t.Helper()
	clientPath, dir, state := setupAdoptTestEnv(t, name, "[mcp_servers]\n")
	preparePreflightBinaryChecks(t)
	installFakeScheduler(t, newInstallFakeScheduler())
	installFakeAutostartBackend(t, &fakeInstallAutostartBackend{})
	t.Cleanup(setSupervisorReconcileApplyHookForTest(func(context.Context, bool) (ReconcileResponse, error) { return ReconcileResponse{}, nil }))
	oldAdmission := frozenStdioBridgeAdmissionFn
	t.Cleanup(func() { frozenStdioBridgeAdmissionFn = oldAdmission })
	frozenStdioBridgeAdmissionFn = func(context.Context, []FrozenStdioBridgeAdmissionRequest) error { return nil }
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cwd := t.TempDir()
	provider := &providerLifecycleFake{entry: clients.ProviderMCPEntryV1{
		ProviderClient: "codex-cli", PluginRef: "fixture@catalog", ServerName: name,
		Transport: clients.ProviderMCPTransportStdio, Command: exe, WorkingDir: &cwd,
		Scope: clients.ProviderMCPScopeUser, Enabled: true,
		ReceiptFingerprint: "receipt", ActivationFingerprint: "activation",
		ActivationEnabledPresent: true, ActivationEnabled: true,
		DisabledActivationFingerprint: "disabled", PolicyState: clients.ProviderMCPPolicyNone, PolicyFingerprint: "policy",
	}}
	port := nextBindableAdoptPortForTest(t, collectUsedAdoptPorts())
	var plan *AdoptPlan
	if providerDirectProcessObservationSupported() {
		plan, err = NewAPI().buildProviderAdoptPlan(AdoptOpts{EntryName: name, Client: "codex-cli", ManifestName: name, ProviderPluginRef: "fixture@catalog", Port: port}, nil, provider)
		if err != nil {
			t.Fatal(err)
		}
	} else {
		// Shared Install and recovery tests start from captured provider state.
		// The native planner has its own Windows integration and POSIX refusal tests.
		plan = recordedProviderInstallTestPlan(provider.entry, port)
	}
	deps := providerTransactionDeps{source: provider, observer: func(context.Context, providerDirectProcessIdentityV1, []providerProcessGenerationV1) providerDirectProcessObservationV1 {
		return providerDirectProcessObservationV1{State: providerProcessObservationComplete}
	}}
	return clientPath, dir, state, plan, provider, deps
}

// recordedProviderInstallTestPlan describes the same state consumed by captureAdoptProvenance
// after native provider planning. Callers still capture, persist, install and recover through
// their ordinary owners. TestRecordedProviderInstallPlanMatchesNativePlanner checks the record.
func recordedProviderInstallTestPlan(entry clients.ProviderMCPEntryV1, port int) *AdoptPlan {
	adoptClients := []string{entry.ProviderClient}
	bindings := adoptClientBindingsWithToolTimeout(adoptClients, entry.ProviderClient, entry.ToolTimeoutSec, nil)
	return &AdoptPlan{
		EntryName:           entry.ServerName,
		SourceClient:        entry.ProviderClient,
		ManifestName:        entry.ServerName,
		Port:                port,
		AdoptClients:        adoptClients,
		ManifestYAML:        renderProviderStdioBridgeManifestYAML(entry.ServerName, entry.Command, entry.Args, entry.Env, entry.EnvForwardLocal, *entry.WorkingDir, port, bindings, ""),
		TargetEntryNames:    map[string]string{entry.ProviderClient: entry.ServerName},
		toolTimeoutByClient: adoptToolTimeoutByClient(bindings),
		providerSource: &ProviderSourceProvenanceV1{
			ProviderClient:              entry.ProviderClient,
			PluginRef:                   entry.PluginRef,
			ServerName:                  entry.ServerName,
			Scope:                       string(entry.Scope),
			ReceiptFingerprint:          entry.ReceiptFingerprint,
			ActivationFingerprint:       entry.ActivationFingerprint,
			PolicyFingerprint:           entry.PolicyFingerprint,
			PriorEnabledPresent:         entry.ActivationEnabledPresent,
			PriorEnabled:                entry.ActivationEnabled,
			ExpectedDisabledFingerprint: entry.DisabledActivationFingerprint,
			DisablePhase:                "disable_planned",
		},
	}
}

func TestProviderInstallSettledHistoryWithRetainedDescriptorUsesManagedRecovery(t *testing.T) {
	const name = "provider-settled-interrupted-phase"
	dir, state, rec, provider := setupProviderPreInstallRecoveryFixture(t, name, AdoptOperationStateDeAdopting)
	// Persisted stop succeeded, but the process exited before recording the
	// separate managed_stop_settled phase. The exact descriptor still exists.
	if err := writeProviderInstallPhase(name, providerInstallPhaseManagedSettled); err != nil {
		t.Fatal(err)
	}
	task := "\\mcp-local-hub-" + name + "-" + adoptDefaultDaemonName
	intent := &SupervisorIntentFile{Version: 1, Daemons: []SupervisorDaemon{{TaskName: task, Server: name, Daemon: adoptDefaultDaemonName, Port: rec.Port, ManifestHash: rec.ExpectedManifestHash}}}
	intentPath := filepath.Join(state, supervisorIntentFileLeaf)
	if err := WriteSupervisorIntent(intentPath, intent); err != nil {
		t.Fatal(err)
	}
	plan, err := NewAPI().BuildDeAdoptPlan(name)
	if err != nil {
		t.Fatal(err)
	}
	if plan.providerRecovery {
		t.Error("settled history with a retained descriptor was misrouted to provider-only recovery")
	}
	stops := 0
	provider.onCAS = func() {
		if stops != 1 {
			t.Errorf("provider restore observed %d settled stops, want 1", stops)
		}
		current, err := ReadSupervisorIntent(intentPath)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Errorf("read supervisor intent before provider restore: %v", err)
		} else if current != nil && current.FindSupervisorDaemonByTaskName(task) != nil {
			t.Errorf("provider restore started before retiring supervisor task %q", task)
		}
	}
	_, err = NewAPI().executeDeAdoptPlanWithOpts(plan, io.Discard, ExecuteDeAdoptOpts{providerDeps: providerTransactionDeps{source: provider, stop: func(_ context.Context, frozen SupervisorDaemon) (StoppedSettlement, error) {
		stops++
		return StoppedSettlement{TaskName: frozen.TaskName, State: StoppedSettlementStopped, Reason: StoppedSettlementReasonStopped}, nil
	}}})
	if err != nil {
		t.Fatalf("interrupted managed phase did not resume: %v", err)
	}
	if stops != 1 || provider.calls != 1 || !provider.entry.Enabled {
		t.Fatalf("managed retry: stops=%d provider restore calls=%d provider enabled=%v", stops, provider.calls, provider.entry.Enabled)
	}
	assertDeAdoptClosed(t, dir, state, *rec)
}

// A pending provider receipt can also be resumed by ordinary Install, whose
// explicit project authority can select a Codex alias. An event append failure
// retains that real client transaction, so it must not become rollback evidence.
func TestProviderInstallRetainedCodexSettlementIsNotRollback(t *testing.T) {
	const name = "provider-retained-codex-settlement"
	clientPath, dir, state, adoptPlan, _, _ := setupProviderInstallFailureFixture(t, name)
	original := []byte("[mcp_servers." + name + "]\nurl = \"http://127.0.0.1:9292/mcp\"\nenabled = false\n")
	if err := os.WriteFile(clientPath, original, 0o600); err != nil {
		t.Fatal(err)
	}
	api := NewAPI()
	if _, err := api.captureAdoptProvenance(adoptPlan); err != nil {
		t.Fatal(err)
	}
	if err := api.ManifestCreate(name, adoptPlan.ManifestYAML); err != nil {
		t.Fatal(err)
	}
	projectRoot := t.TempDir()
	projectPath := filepath.Join(projectRoot, ".codex", "config.toml")
	if err := os.MkdirAll(filepath.Dir(projectPath), 0o700); err != nil {
		t.Fatal(err)
	}
	projectBytes := []byte("[mcp_servers." + name + "]\ncommand = \"go\"\nargs = [\"version\"]\n")
	if err := os.WriteFile(projectPath, projectBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	// Fail only the settlement-event sink; the separate admission audit and
	// the actual Codex transaction continue to use their production owners.
	eventPath := filepath.Join(state, SupervisorEventLogFileLeaf)
	if err := os.Remove(eventPath); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if err := os.Mkdir(eventPath, 0o700); err != nil {
		t.Fatal(err)
	}
	err := api.Install(InstallOpts{
		Server: name, ClientsInclude: []string{"codex-cli"}, Writer: io.Discard,
		CodexProjectRoot: projectRoot, CodexWorkingDir: projectRoot,
	})
	if !errors.Is(err, ErrClientConfigSettlementEventFailed) {
		t.Fatalf("expected retained settlement-event failure, got %v", err)
	}
	var rolledBack *providerInstallUnpublishedRollbackError
	if errors.As(err, &rolledBack) {
		t.Error("retained Codex client mutation was certified as unpublished rollback")
	}
	client := clients.AllClients()["codex-cli"]
	alias, readErr := client.GetEntry(name + "-mcphub")
	if readErr != nil || alias == nil || alias.URL == "" {
		t.Fatalf("real retained alias missing: entry=%+v err=%v", alias, readErr)
	}
	if source, readErr := client.GetEntry(name); readErr != nil || source != nil {
		t.Fatalf("logical source was not relocated: entry=%+v err=%v", source, readErr)
	}
	if got := string(mustReadFileForAdoptTest(t, projectPath)); got != string(projectBytes) {
		t.Error("read-only project layer was changed")
	}
	if phase, readErr := readProviderInstallPhase(name); readErr != nil || phase != providerInstallPhaseStarted {
		t.Errorf("retained client mutation lost started history: phase=%q err=%v", phase, readErr)
	}
	if _, statErr := os.Stat(filepath.Join(state, supervisorIntentFileLeaf)); !os.IsNotExist(statErr) {
		t.Errorf("test did not isolate the pre-intent error: %v", statErr)
	}
	if _, statErr := os.Stat(filepath.Join(dir, name, "manifest.yaml")); statErr != nil {
		t.Errorf("retained mutation lost manifest: %v", statErr)
	}
	if _, found, readErr := ReadAdoptProvenance(name); readErr != nil || !found {
		t.Errorf("retained mutation lost provenance: found=%v err=%v", found, readErr)
	}
	snapshotPath := filepath.Join(state, adoptProvenanceSnapshotSubdir, name, "codex-cli"+adoptSnapshotFileSuffix)
	if got := string(mustReadFileForAdoptTest(t, snapshotPath)); got != string(original) {
		t.Error("retained mutation lost its exact pre-install recovery snapshot")
	}
}
