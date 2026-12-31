//go:build windows

package api

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gofrs/flock"
	"mcp-local-hub/internal/clients"
)

func TestExecuteProviderAdoptRestoresActivationOnPostCASMetadataDrift(t *testing.T) {
	entryName := "provider-post-cas-drift"
	_, manifestRoot, _ := setupAdoptTestEnv(t, entryName, `[mcp_servers.keep]
command = "go"
args = ["version"]
`)
	cwd := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	provider := &providerLifecycleFake{driftReceiptOnDisable: true, entry: clients.ProviderMCPEntryV1{ProviderClient: "codex-cli", PluginRef: "fixture@catalog", ServerName: entryName, Transport: clients.ProviderMCPTransportStdio, Command: exe, WorkingDir: &cwd, Scope: clients.ProviderMCPScopeUser, Enabled: true, ReceiptFingerprint: "receipt", ActivationFingerprint: "activation", ActivationEnabledPresent: true, ActivationEnabled: true, DisabledActivationFingerprint: "disabled", PolicyState: clients.ProviderMCPPolicyNone, PolicyFingerprint: "policy"}}
	plan, err := NewAPI().buildProviderAdoptPlan(AdoptOpts{EntryName: entryName, Client: "codex-cli", ManifestName: entryName, ProviderPluginRef: "fixture@catalog", Port: nextBindableAdoptPortForTest(t, collectUsedAdoptPorts())}, nil, provider)
	if err != nil {
		t.Fatal(err)
	}
	observer := func(context.Context, providerDirectProcessIdentityV1, []providerProcessGenerationV1) providerDirectProcessObservationV1 {
		return providerDirectProcessObservationV1{State: providerProcessObservationComplete}
	}
	err = NewAPI().ExecuteAdoptWithOpts(plan, nil, ExecuteAdoptOpts{providerDeps: providerTransactionDeps{source: provider, observer: observer}})
	if err == nil || !strings.Contains(err.Error(), "E_PROVIDER_SOURCE_CHANGED") {
		t.Fatalf("error=%v", err)
	}
	if provider.calls != 2 || !provider.entry.Enabled {
		t.Fatalf("provider calls=%d entry=%+v", provider.calls, provider.entry)
	}
	if _, statErr := os.Stat(filepath.Join(manifestRoot, entryName, "manifest.yaml")); !os.IsNotExist(statErr) {
		t.Fatalf("manifest created despite post-CAS drift: %v", statErr)
	}
	if _, found, readErr := ReadAdoptProvenance(entryName); readErr != nil || found {
		t.Fatalf("provenance after restored metadata drift: found=%t err=%v", found, readErr)
	}
}

func TestExecuteProviderAdoptPreflightFailureSettlesLeaseBeforeProviderMutation(t *testing.T) {
	entry := "provider-execution-refused"
	codexPath, manifestRoot, _ := setupAdoptTestEnv(t, entry, `[mcp_servers.keep]
command = "provider-tool"
args = ["--stdio"]
`)
	cwd := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	casCalls := 0
	provider := fakeProviderMCPSource{
		entries: []clients.ProviderMCPEntryV1{{
			ProviderClient:                "codex-cli",
			PluginRef:                     "arbitrary@catalog",
			ServerName:                    entry,
			Transport:                     clients.ProviderMCPTransportStdio,
			Command:                       exe,
			Args:                          []string{"--stdio"},
			Env:                           map[string]string{"MODE": "read"},
			EnvForwardLocal:               []string{"OPTIONAL_TOKEN"},
			WorkingDir:                    &cwd,
			ToolTimeoutSec:                41,
			Scope:                         clients.ProviderMCPScopeUser,
			Enabled:                       true,
			ReceiptFingerprint:            "receipt",
			ActivationFingerprint:         "activation",
			ActivationEnabledPresent:      true,
			ActivationEnabled:             true,
			DisabledActivationFingerprint: "disabled",
			PolicyState:                   clients.ProviderMCPPolicyNone,
			PolicyFingerprint:             "policy",
		}},
		casCalls: &casCalls,
	}
	plan, err := NewAPI().buildProviderAdoptPlan(AdoptOpts{
		EntryName:         entry,
		Client:            "codex-cli",
		ManifestName:      entry,
		ProviderPluginRef: "arbitrary@catalog",
		Port:              nextBindableAdoptPortForTest(t, collectUsedAdoptPorts()),
	}, nil, provider)
	if err != nil {
		t.Fatalf("buildProviderAdoptPlan: %v", err)
	}
	if plan == nil || plan.providerSource == nil {
		t.Fatalf("provider plan = %#v, want non-nil provider provenance", plan)
	}
	provider.entries[0].PolicyFingerprint = "source-drift"

	clientRoot := filepath.Dir(filepath.Dir(codexPath))
	beforeClient := snapshotRegularFiles(t, clientRoot)
	beforeManifest := snapshotRegularFiles(t, manifestRoot)
	result, err := NewAPI().ExecuteAdoptResultWithOpts(plan, nil, ExecuteAdoptOpts{providerDeps: providerTransactionDeps{source: provider}})
	if err == nil {
		t.Fatal("ExecuteAdoptResultWithOpts accepted provider plan")
	}
	var staged *AdoptStageError
	if !errors.As(err, &staged) || staged.Stage != "provider-revalidate" || staged.CommitState != "uncommitted" {
		t.Fatalf("error = %v, staged = %#v, want provider-revalidate/uncommitted", err, staged)
	}
	if staged.Cause == nil || !strings.Contains(staged.Cause.Error(), "E_PROVIDER_SOURCE_CHANGED") {
		t.Fatalf("cause = %v, want E_PROVIDER_SOURCE_CHANGED", staged.Cause)
	}
	if casCalls != 0 {
		t.Fatalf("provider CAS calls=%d, want zero", casCalls)
	}
	if !reflect.DeepEqual(result, AdoptExecutionResultV1{}) {
		t.Fatalf("execution result mutated before refusal: %#v", result)
	}
	if after := snapshotRegularFiles(t, clientRoot); !reflect.DeepEqual(after, beforeClient) {
		t.Fatalf("client fixture mutated\nbefore=%#v\nafter=%#v", beforeClient, after)
	}
	if after := snapshotRegularFiles(t, manifestRoot); !reflect.DeepEqual(after, beforeManifest) {
		t.Fatalf("manifest fixture mutated\nbefore=%#v\nafter=%#v", beforeManifest, after)
	}
	leasePath, err := adoptManifestLeasePath(entry)
	if err != nil {
		t.Fatalf("adoptManifestLeasePath: %v", err)
	}
	if _, err := os.Lstat(leasePath); !os.IsNotExist(err) {
		t.Fatalf("provider preflight refusal left lease file behind: %v", err)
	}
	lease, acquired, acquireErr := tryAcquireAdoptManifestLease(entry)
	if acquireErr != nil || !acquired {
		t.Fatalf("provider preflight refusal left lease handle held: acquired=%v err=%v", acquired, acquireErr)
	}
	if releaseErr := lease.ReleaseAndRemove(); releaseErr != nil {
		t.Fatalf("release verification lease: %v", releaseErr)
	}
}

func TestExecuteProviderAdoptRollsBackActivationWhenDirectRootSurvives(t *testing.T) {
	entryName := "provider-direct-root"
	_, manifestRoot, _ := setupAdoptTestEnv(t, entryName, `[mcp_servers.keep]
command = "go"
args = ["version"]
`)
	cwd := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	provider := &providerLifecycleFake{entry: clients.ProviderMCPEntryV1{ProviderClient: "codex-cli", PluginRef: "fixture@catalog", ServerName: entryName, Transport: clients.ProviderMCPTransportStdio, Command: exe, WorkingDir: &cwd, Scope: clients.ProviderMCPScopeUser, ToolTimeoutSec: 30, Enabled: true, ReceiptFingerprint: "receipt", ActivationFingerprint: "activation", ActivationEnabledPresent: true, ActivationEnabled: true, DisabledActivationFingerprint: "disabled", PolicyState: clients.ProviderMCPPolicyNone, PolicyFingerprint: "policy"}}
	plan, err := NewAPI().buildProviderAdoptPlan(AdoptOpts{EntryName: entryName, Client: "codex-cli", ManifestName: entryName, ProviderPluginRef: "fixture@catalog", Port: nextBindableAdoptPortForTest(t, collectUsedAdoptPorts())}, nil, provider)
	if err != nil {
		t.Fatal(err)
	}
	observations := 0
	observer := func(context.Context, providerDirectProcessIdentityV1, []providerProcessGenerationV1) providerDirectProcessObservationV1 {
		observations++
		if observations == 1 {
			return providerDirectProcessObservationV1{State: providerProcessObservationComplete}
		}
		return providerDirectProcessObservationV1{State: providerProcessObservationComplete, Active: []providerProcessGenerationV1{{PID: 7, RootPID: 7, StartedAt: time.Now(), ExecutablePath: exe, CommandLine: exe}}}
	}
	err = NewAPI().ExecuteAdoptWithOpts(plan, nil, ExecuteAdoptOpts{providerDeps: providerTransactionDeps{source: provider, observer: observer}})
	if err == nil || !strings.Contains(err.Error(), "E_PROVIDER_SOURCE_STILL_RUNNING") {
		t.Fatalf("error=%v", err)
	}
	if provider.calls != 2 || provider.entry.Enabled != true || provider.entry.ActivationFingerprint != "activation" {
		t.Fatalf("provider calls=%d entry=%+v", provider.calls, provider.entry)
	}
	if _, statErr := os.Stat(filepath.Join(manifestRoot, entryName, "manifest.yaml")); !os.IsNotExist(statErr) {
		t.Fatalf("manifest created despite surviving direct root: %v", statErr)
	}
	if _, found, readErr := ReadAdoptProvenance(entryName); readErr != nil || found {
		t.Fatalf("provenance after restored pre-install refusal: found=%t err=%v", found, readErr)
	}
}

func TestExecuteProviderAdoptPreservesProvenanceWhenPostDisableRestoreFails(t *testing.T) {
	entryName := "provider-restore-failure"
	_, manifestRoot, stateRoot := setupAdoptTestEnv(t, entryName, `[mcp_servers.keep]
command = "go"
args = ["version"]

[mcp_servers.provider-restore-failure]
command = "provider-tool"
args = ["--stdio"]
`)
	cwd := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	provider := &providerLifecycleFake{failRestore: true, entry: clients.ProviderMCPEntryV1{ProviderClient: "codex-cli", PluginRef: "fixture@catalog", ServerName: entryName, Transport: clients.ProviderMCPTransportStdio, Command: exe, WorkingDir: &cwd, Scope: clients.ProviderMCPScopeUser, Enabled: true, ReceiptFingerprint: "receipt", ActivationFingerprint: "activation", ActivationEnabledPresent: true, ActivationEnabled: true, DisabledActivationFingerprint: "disabled", PolicyState: clients.ProviderMCPPolicyNone, PolicyFingerprint: "policy"}}
	plan, err := NewAPI().buildProviderAdoptPlan(AdoptOpts{EntryName: entryName, Client: "codex-cli", ManifestName: entryName, ProviderPluginRef: "fixture@catalog", Port: nextBindableAdoptPortForTest(t, collectUsedAdoptPorts())}, nil, provider)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	observer := func(context.Context, providerDirectProcessIdentityV1, []providerProcessGenerationV1) providerDirectProcessObservationV1 {
		calls++
		if calls == 1 {
			return providerDirectProcessObservationV1{State: providerProcessObservationComplete}
		}
		return providerDirectProcessObservationV1{State: providerProcessObservationComplete, Active: []providerProcessGenerationV1{{PID: 7, RootPID: 7, StartedAt: time.Now(), ExecutablePath: exe, CommandLine: exe}}}
	}
	err = NewAPI().ExecuteAdoptWithOpts(plan, nil, ExecuteAdoptOpts{providerDeps: providerTransactionDeps{source: provider, observer: observer}})
	if err == nil || !strings.Contains(err.Error(), "E_PROVIDER_RECOVERY_REQUIRED") {
		t.Fatalf("error=%v", err)
	}
	if provider.entry.Enabled || provider.entry.ActivationFingerprint != "disabled" {
		t.Fatalf("provider unexpectedly restored: %+v", provider.entry)
	}
	if _, err := os.Stat(filepath.Join(manifestRoot, entryName, "manifest.yaml")); !os.IsNotExist(err) {
		t.Fatalf("manifest created: %v", err)
	}
	rec, found, readErr := ReadAdoptProvenance(entryName)
	if readErr != nil || !found || rec.ProviderSource == nil || rec.ProviderSource.DisablePhase != "disable_applied" {
		t.Fatalf("recovery record=%+v found=%t err=%v", rec, found, readErr)
	}
	if _, err := os.Stat(filepath.Join(stateRoot, adoptProvenanceSnapshotSubdir, entryName)); err != nil {
		t.Fatalf("provider recovery snapshots missing: %v", err)
	}
}

func TestExecuteProviderAdoptTracksPreCASGenerationAcrossReparent(t *testing.T) {
	entryName := "provider-reparented-child"
	_, manifestRoot, _ := setupAdoptTestEnv(t, entryName, `[mcp_servers.keep]
command = "go"
args = ["version"]
`)
	cwd := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	provider := &providerLifecycleFake{entry: clients.ProviderMCPEntryV1{ProviderClient: "codex-cli", PluginRef: "fixture@catalog", ServerName: entryName, Transport: clients.ProviderMCPTransportStdio, Command: exe, WorkingDir: &cwd, Scope: clients.ProviderMCPScopeUser, Enabled: true, ReceiptFingerprint: "receipt", ActivationFingerprint: "activation", ActivationEnabledPresent: true, ActivationEnabled: true, DisabledActivationFingerprint: "disabled", PolicyState: clients.ProviderMCPPolicyNone, PolicyFingerprint: "policy"}}
	plan, err := NewAPI().buildProviderAdoptPlan(AdoptOpts{EntryName: entryName, Client: "codex-cli", ManifestName: entryName, ProviderPluginRef: "fixture@catalog", Port: nextBindableAdoptPortForTest(t, collectUsedAdoptPorts())}, nil, provider)
	if err != nil {
		t.Fatal(err)
	}
	pre := providerProcessGenerationV1{PID: 71, ParentPID: 1, RootPID: 71, StartedAt: time.Now(), ExecutablePath: exe, CommandLine: exe}
	calls := 0
	observer := func(_ context.Context, _ providerDirectProcessIdentityV1, prior []providerProcessGenerationV1) providerDirectProcessObservationV1 {
		calls++
		if calls == 1 {
			return providerDirectProcessObservationV1{State: providerProcessObservationComplete, Active: []providerProcessGenerationV1{pre}}
		}
		if len(prior) != 1 || prior[0].PID != pre.PID {
			t.Fatalf("post-CAS prior=%+v, want captured generation", prior)
		}
		return providerDirectProcessObservationV1{State: providerProcessObservationComplete, Active: []providerProcessGenerationV1{{PID: pre.PID, ParentPID: 999, RootPID: pre.RootPID, StartedAt: pre.StartedAt, ExecutablePath: pre.ExecutablePath, CommandLine: pre.CommandLine}}}
	}
	err = NewAPI().ExecuteAdoptWithOpts(plan, nil, ExecuteAdoptOpts{providerDeps: providerTransactionDeps{source: provider, observer: observer}})
	if err == nil || !strings.Contains(err.Error(), "E_PROVIDER_SOURCE_STILL_RUNNING") {
		t.Fatalf("error=%v", err)
	}
	if provider.calls != 2 || !provider.entry.Enabled {
		t.Fatalf("provider=%+v calls=%d", provider.entry, provider.calls)
	}
	if _, err := os.Stat(filepath.Join(manifestRoot, entryName, "manifest.yaml")); !os.IsNotExist(err) {
		t.Fatalf("manifest created: %v", err)
	}
}

func TestExecuteProviderAdoptCommitsDisabledProviderAndRepeatIsNoop(t *testing.T) {
	entryName := "provider-apply-repeat"
	codexPath, manifestRoot, stateRoot := setupAdoptTestEnv(t, entryName, `[mcp_servers.keep]
command = "go"
args = ["version"]
`)
	preparePreflightBinaryChecks(t)
	installFakeScheduler(t, newInstallFakeScheduler())
	installFakeAutostartBackend(t, &fakeInstallAutostartBackend{})
	t.Cleanup(setSupervisorReconcileApplyHookForTest(func(context.Context, bool) (ReconcileResponse, error) { return ReconcileResponse{}, nil }))
	cwd := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	provider := &providerLifecycleFake{entry: clients.ProviderMCPEntryV1{ProviderClient: "codex-cli", PluginRef: "fixture@catalog", ServerName: entryName, Transport: clients.ProviderMCPTransportStdio, Command: exe, WorkingDir: &cwd, Scope: clients.ProviderMCPScopeUser, ToolTimeoutSec: 30, Enabled: true, ReceiptFingerprint: "receipt", ActivationFingerprint: "activation", ActivationEnabledPresent: true, ActivationEnabled: true, DisabledActivationFingerprint: "disabled", PolicyState: clients.ProviderMCPPolicyNone, PolicyFingerprint: "policy"}}
	port := nextBindableAdoptPortForTest(t, collectUsedAdoptPorts())
	plan, err := NewAPI().buildProviderAdoptPlan(AdoptOpts{EntryName: entryName, Client: "codex-cli", ManifestName: entryName, ProviderPluginRef: "fixture@catalog", Port: port}, nil, provider)
	if err != nil {
		t.Fatal(err)
	}
	observer := func(context.Context, providerDirectProcessIdentityV1, []providerProcessGenerationV1) providerDirectProcessObservationV1 {
		return providerDirectProcessObservationV1{State: providerProcessObservationComplete}
	}
	if err := NewAPI().ExecuteAdoptWithOpts(plan, nil, ExecuteAdoptOpts{providerDeps: providerTransactionDeps{source: provider, observer: observer}}); err != nil {
		t.Fatalf("provider apply: %v", err)
	}
	if provider.calls != 1 || provider.entry.Enabled || provider.entry.ActivationFingerprint != "disabled" {
		t.Fatalf("provider after apply=%+v", provider.entry)
	}
	rec, found, err := ReadAdoptProvenance(entryName)
	if err != nil || !found || rec.ProviderSource == nil || rec.ProviderSource.DisablePhase != "disable_applied" {
		t.Fatalf("provider provenance=%+v found=%t err=%v", rec, found, err)
	}
	if len(rec.Clients) != 1 || rec.Clients[0].OriginalState != AdoptOriginalStateAbsent || rec.Clients[0].ToolTimeoutSec != 30 {
		t.Fatalf("absent-source provenance=%+v; want one absent client with expected timeout 30", rec.Clients)
	}
	if _, err := os.Stat(filepath.Join(manifestRoot, entryName, "manifest.yaml")); err != nil {
		t.Fatalf("manifest missing: %v", err)
	}
	repeat, err := NewAPI().BuildAdoptPlan(AdoptOpts{EntryName: entryName, Client: "codex-cli", ManifestName: entryName, ProviderPluginRef: "fixture@catalog", Port: port})
	if err != nil || !repeat.alreadyAdopted {
		t.Fatalf("repeat plan=%+v err=%v", repeat, err)
	}
	if _, err := NewAPI().BuildAdoptPlan(AdoptOpts{EntryName: entryName, Client: "codex-cli", ManifestName: entryName, ProviderPluginRef: "different@catalog", Port: port}); err == nil || !strings.Contains(err.Error(), "provider plugin") {
		t.Fatalf("provider repeat plugin mismatch error=%v", err)
	}
	if err := NewAPI().ExecuteAdoptWithOpts(repeat, nil, ExecuteAdoptOpts{providerDeps: providerTransactionDeps{source: provider, observer: observer}}); err != nil {
		t.Fatalf("repeat execute: %v", err)
	}
	if provider.calls != 1 {
		t.Fatalf("repeat touched provider activation: calls=%d", provider.calls)
	}
	raw, err := os.ReadFile(codexPath)
	if err != nil {
		t.Fatal(err)
	}
	drifted := bytes.Replace(raw, []byte("tool_timeout_sec = 30.0"), []byte("tool_timeout_sec = 31.0"), 1)
	if bytes.Equal(drifted, raw) {
		t.Fatal("provider fixture did not contain the expected timeout 30")
	}
	if err := os.WriteFile(codexPath, drifted, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := NewAPI().ExecuteAdoptWithOpts(repeat, nil, ExecuteAdoptOpts{providerDeps: providerTransactionDeps{source: provider, observer: observer}}); err == nil || !strings.Contains(err.Error(), "existing adopted receiver state does not match its durable receipt") {
		t.Fatalf("timeout-drift repeat error=%v", err)
	}
	if err := os.WriteFile(codexPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	provider.entry.Enabled = true
	provider.entry.ActivationFingerprint = "activation"
	if err := NewAPI().ExecuteAdoptWithOpts(repeat, nil, ExecuteAdoptOpts{providerDeps: providerTransactionDeps{source: provider, observer: observer}}); err == nil || !strings.Contains(err.Error(), "E_PROVIDER_SOURCE_CHANGED") {
		t.Fatalf("re-enabled provider repeat error=%v", err)
	}
	if provider.calls != 1 {
		t.Fatalf("re-enabled repeat touched provider activation: calls=%d", provider.calls)
	}
	_ = stateRoot
}

func providerManagedInstallTestPlan(t *testing.T, entry string) (*AdoptPlan, *providerLifecycleFake, providerDirectProcessObserver) {
	t.Helper()
	setupAdoptTestEnv(t, entry, "[mcp_servers."+entry+"]\ncommand = \"go\"\nargs = [\"version\"]\n")
	cwd := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	provider := &providerLifecycleFake{entry: clients.ProviderMCPEntryV1{
		ProviderClient: "codex-cli", PluginRef: "fixture@catalog", ServerName: entry,
		Transport: clients.ProviderMCPTransportStdio, Command: exe, WorkingDir: &cwd,
		Scope: clients.ProviderMCPScopeUser, Enabled: true,
		ReceiptFingerprint: "receipt", ActivationFingerprint: "activation",
		ActivationEnabledPresent: true, ActivationEnabled: true,
		DisabledActivationFingerprint: "disabled", PolicyState: clients.ProviderMCPPolicyNone,
		PolicyFingerprint: "policy",
	}}
	providerSource := &ProviderSourceProvenanceV1{
		ProviderClient: "codex-cli", PluginRef: "fixture@catalog", ServerName: entry,
		Scope: "user", ReceiptFingerprint: "receipt", ActivationFingerprint: "activation",
		PolicyFingerprint: "policy", PriorEnabledPresent: true, PriorEnabled: true,
		ExpectedDisabledFingerprint: "disabled", DisablePhase: "disable_planned",
	}
	plan := &AdoptPlan{
		EntryName: entry, SourceClient: "codex-cli", ManifestName: entry, Port: deAdoptTestPort,
		AdoptClients: []string{"codex-cli"}, ManifestYAML: string(deAdoptManagedManifest(entry, 0)),
		TargetEntryNames: map[string]string{"codex-cli": entry}, presentAtBuild: []string{"codex-cli"},
		providerSource: providerSource,
	}
	observer := func(context.Context, providerDirectProcessIdentityV1, []providerProcessGenerationV1) providerDirectProcessObservationV1 {
		return providerDirectProcessObservationV1{State: providerProcessObservationComplete}
	}
	return plan, provider, observer
}
func TestProviderManagedInstallStateAdvancesBeforeInstall(t *testing.T) {
	t.Run("persisted before install call", func(t *testing.T) {
		entry := "provider-install-state-before-call"
		plan, provider, observer := providerManagedInstallTestPlan(t, entry)
		installCalls := 0
		installErr := errors.New("injected install failure")
		err := NewAPI().ExecuteAdoptWithOpts(plan, nil, ExecuteAdoptOpts{
			providerDeps: providerTransactionDeps{source: provider, observer: observer},
			installFn: func(_ context.Context, _ *API, _ InstallOpts) error {
				installCalls++
				persisted, found, readErr := ReadAdoptProvenance(entry)
				if readErr != nil || !found || persisted.ProviderSource == nil {
					t.Fatalf("read provenance at Install boundary: found=%t row=%+v err=%v", found, persisted, readErr)
				}
				if got := persisted.ProviderSource.ManagedInstallState; got != ProviderManagedInstallMayHaveApplied {
					t.Fatalf("managed install state at Install boundary=%q, want install_may_have_applied", got)
				}
				return installErr
			},
		})
		if !errors.Is(err, installErr) || installCalls != 1 {
			t.Fatalf("ExecuteAdoptWithOpts err=%v install calls=%d, want injected failure after one call", err, installCalls)
		}
	})

	t.Run("stale durable state prevents install call", func(t *testing.T) {
		entry := "provider-install-state-cas-refusal"
		plan, provider, observer := providerManagedInstallTestPlan(t, entry)
		injected := false
		provider.onCAS = func() {
			if provider.calls != 1 {
				return
			}
			persisted, found, err := ReadAdoptProvenance(entry)
			if err != nil || !found || persisted.ProviderSource == nil {
				t.Fatalf("read provenance before injected conflict: found=%t row=%+v err=%v", found, persisted, err)
			}
			if persisted.OperationState != AdoptOperationStateAdopting || persisted.ProviderSource.ManagedInstallState != ProviderManagedInstallPreInstall {
				t.Fatal("fixture did not reach the pre-install transition")
			}
			persisted.ProviderSource.ManagedInstallState = ProviderManagedInstallUnknown
			if err := writeAdoptedEntries(&AdoptedEntries{Records: []AdoptProvenanceRecord{*persisted}}); err != nil {
				t.Fatalf("inject durable state conflict: %v", err)
			}
			injected = true
		}
		installCalls := 0
		err := NewAPI().ExecuteAdoptWithOpts(plan, nil, ExecuteAdoptOpts{
			providerDeps: providerTransactionDeps{source: provider, observer: observer},
			installFn: func(_ context.Context, _ *API, _ InstallOpts) error {
				installCalls++
				return errors.New("install invoked despite durable state conflict")
			},
		})
		want := fmt.Sprintf("provider managed install state: manifest %q changed state", entry)
		if !injected || installCalls != 0 || err == nil || !strings.Contains(err.Error(), "E_PROVIDER_RECOVERY_REQUIRED") || !strings.Contains(err.Error(), want) {
			t.Fatalf("ExecuteAdoptWithOpts err=%v injected=%t install calls=%d, want durable CAS refusal before Install", err, injected, installCalls)
		}
	})
}

func TestProviderManagedInstallWinsLeaseAgainstNoStopRecovery(t *testing.T) {
	name := "provider-install-wins-lease"
	plan, adoptProvider, observer := providerManagedInstallTestPlan(t, name)
	installEntered := make(chan struct{})
	releaseInstall := make(chan struct{})
	adoptSettled := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseInstall) }) }
	t.Cleanup(func() {
		release()
		select {
		case <-adoptSettled:
		case <-time.After(5 * time.Second):
			t.Errorf("adopt worker did not settle during cleanup")
		}
	})
	installErr := errors.New("injected install boundary stop")
	installCalls := 0
	adoptDone := make(chan error, 1)
	go func() {
		defer close(adoptSettled)
		adoptDone <- NewAPI().ExecuteAdoptWithOpts(plan, io.Discard, ExecuteAdoptOpts{
			providerDeps: providerTransactionDeps{source: adoptProvider, observer: observer},
			installFn: func(context.Context, *API, InstallOpts) error {
				installCalls++
				close(installEntered)
				<-releaseInstall
				return installErr
			},
		})
	}()
	select {
	case <-installEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("adopt did not reach the Install boundary")
	}

	recoveryPlan, err := NewAPI().BuildDeAdoptPlan(name)
	if err != nil {
		t.Fatal(err)
	}
	recoveryProvider := &providerLifecycleFake{entry: adoptProvider.entry}
	stopCalls := 0
	report, recoveryErr := NewAPI().executeDeAdoptPlanWithOpts(recoveryPlan, io.Discard, ExecuteDeAdoptOpts{providerDeps: providerTransactionDeps{
		source: recoveryProvider,
		stop: func(context.Context, SupervisorDaemon) (StoppedSettlement, error) {
			stopCalls++
			return StoppedSettlement{}, errors.New("recovery must not stop while adopt owns the lease")
		},
	}})
	if recoveryErr == nil || !strings.Contains(recoveryErr.Error(), "concurrent operation") || report != nil {
		t.Fatalf("recovery while Install owns lease: report=%+v err=%v", report, recoveryErr)
	}
	if stopCalls != 0 || recoveryProvider.calls != 0 {
		t.Fatalf("recovery advanced while Install owned lease: stop=%d provider=%d", stopCalls, recoveryProvider.calls)
	}

	release()
	select {
	case adoptErr := <-adoptDone:
		if !errors.Is(adoptErr, installErr) || installCalls != 1 {
			t.Fatalf("adopt result=%v install calls=%d, want injected Install failure after one call", adoptErr, installCalls)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("adopt did not settle after releasing Install boundary")
	}
}

func TestProviderInstallRolledBackFailureRemainsRecoverable(t *testing.T) {
	const name = "provider-rollback-restore-retry"
	clientPath, dir, state, plan, provider, deps := setupProviderInstallFailureFixture(t, name)
	seam := seedInstallWriteSeam(t, map[string]clientWriteSpec{clientPath: {addEntry: addEntryFailMutated, restore: restoreSucceed}})
	provider.failRestore = true
	if err := NewAPI().ExecuteAdoptWithOpts(plan, io.Discard, ExecuteAdoptOpts{providerDeps: deps}); err == nil {
		t.Fatal("injected install failure was lost")
	}
	if seam.writeN[filepath.Clean(clientPath)] != 2 {
		t.Fatalf("test did not execute actual client rollback: writes=%v", seam.writeN)
	}
	entry, err := clients.AllClients()["codex-cli"].GetEntry(name)
	if err != nil || entry != nil {
		t.Fatalf("client not rolled back: entry=%+v err=%v", entry, err)
	}
	rec, found, err := ReadAdoptProvenance(name)
	if err != nil || !found {
		t.Fatalf("recovery provenance missing: found=%v err=%v", found, err)
	}
	phase, err := readProviderInstallPhase(name)
	if err != nil || phase != providerInstallPhaseManagedSettled {
		t.Errorf("successful unpublished rollback lost its durable proof: phase=%q err=%v", phase, err)
	}
	if _, err := os.Stat(filepath.Join(dir, name, "manifest.yaml")); !os.IsNotExist(err) {
		t.Fatalf("rolled-back manifest remains: %v", err)
	}
	if provider.entry.Enabled {
		t.Fatal("failed restore unexpectedly enabled provider")
	}
	provider.failRestore = false
	recovery, err := NewAPI().BuildDeAdoptPlan(name)
	if err != nil {
		t.Fatalf("real rollback recovery cannot be planned: %v", err)
	}
	if _, err := NewAPI().executeDeAdoptPlanWithOpts(recovery, io.Discard, ExecuteDeAdoptOpts{providerDeps: deps}); err != nil {
		t.Fatalf("real rollback recovery failed: %v", err)
	}
	if !provider.entry.Enabled {
		t.Fatal("recovery did not restore provider")
	}
	assertDeAdoptClosed(t, dir, state, *rec)
}

func TestProviderInstallAppliedIntentReleaseFailurePreservesAdoption(t *testing.T) {
	const name = "provider-intent-release-failure"
	clientPath, dir, state, plan, provider, deps := setupProviderInstallFailureFixture(t, name)
	intentPath := filepath.Join(state, supervisorIntentFileLeaf)
	lockPath := supervisorIntentLockPath(intentPath)
	oldUnlock := flockUnlockFn
	cause := errors.New("injected applied supervisor-intent release failure")
	var stranded *flock.Flock
	flockUnlockFn = func(fl *flock.Flock) error {
		if fl.Path() == lockPath {
			if _, err := os.Stat(intentPath); err == nil {
				stranded = fl
				return cause
			}
		}
		return oldUnlock(fl)
	}
	t.Cleanup(func() {
		flockUnlockFn = oldUnlock
		if stranded != nil {
			_ = stranded.Unlock()
		}
		unconfirmedLockReleasesMu.Lock()
		delete(unconfirmedLockReleases, lockPath)
		unconfirmedLockReleasesMu.Unlock()
	})
	err := NewAPI().ExecuteAdoptWithOpts(plan, io.Discard, ExecuteAdoptOpts{providerDeps: deps})
	if !errors.Is(err, cause) || !errors.Is(err, ErrAppliedLockReleaseUnconfirmed) {
		t.Fatalf("expected applied intent release failure: %v", err)
	}
	if stranded == nil {
		t.Fatal("release injection did not hit committed intent")
	}
	if provider.entry.Enabled || provider.calls != 1 {
		t.Errorf("provider restored while committed managed owner remained: enabled=%v calls=%d", provider.entry.Enabled, provider.calls)
	}
	if _, err := os.Stat(filepath.Join(dir, name, "manifest.yaml")); err != nil {
		t.Errorf("committed install manifest was removed: %v", err)
	}
	if _, found, err := ReadAdoptProvenance(name); err != nil || !found {
		t.Errorf("committed install lost recovery provenance: found=%v err=%v", found, err)
	}
	if phase, err := readProviderInstallPhase(name); err != nil || phase != providerInstallPhaseStarted {
		t.Errorf("uncertain install incorrectly settled: phase=%q err=%v", phase, err)
	}
	if !strings.Contains(string(mustReadFileForAdoptTest(t, clientPath)), "http://127.0.0.1") {
		t.Fatal("fixture did not commit the managed binding")
	}
}

func TestProviderInstallPublishedWriteFailurePreservesAdoption(t *testing.T) {
	const name = "provider-published-write-failure"
	_, dir, state, plan, provider, deps := setupProviderInstallFailureFixture(t, name)
	intentPath := filepath.Join(state, supervisorIntentFileLeaf)
	old := postRenameOpenFailHook
	cause := errors.New("injected post-publication reopen failure")
	fired := false
	postRenameOpenFailHook = func() error {
		// Preflight and client/snapshot writes pass. Refuse readback only once
		// the actual supervisor-intent file has been published.
		if _, err := os.Stat(intentPath); err == nil && !fired {
			fired = true
			return cause
		}
		return nil
	}
	t.Cleanup(func() { postRenameOpenFailHook = old })
	err := NewAPI().ExecuteAdoptWithOpts(plan, io.Discard, ExecuteAdoptOpts{providerDeps: deps})
	postRenameOpenFailHook = old
	if !fired || err == nil {
		t.Fatalf("post-publication fault was not exercised: fired=%v err=%v", fired, err)
	}
	if provider.entry.Enabled || provider.calls != 1 {
		t.Errorf("provider restored after uncertain intent publication: enabled=%v calls=%d", provider.entry.Enabled, provider.calls)
	}
	if _, err := os.Stat(filepath.Join(dir, name, "manifest.yaml")); err != nil {
		t.Errorf("uncertain intent lost its manifest: %v", err)
	}
	if _, found, err := ReadAdoptProvenance(name); err != nil || !found {
		t.Errorf("uncertain intent lost provenance: found=%v err=%v", found, err)
	}
	if phase, err := readProviderInstallPhase(name); err != nil || phase != providerInstallPhaseStarted {
		t.Errorf("uncertain publication was called settled: phase=%q err=%v", phase, err)
	}
}
