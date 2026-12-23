package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"mcp-local-hub/internal/clients"
	"mcp-local-hub/internal/config"
)

type fakeProviderMCPSource struct {
	entries  []clients.ProviderMCPEntryV1
	casCalls *int
}

type providerLifecycleFake struct {
	entry                 clients.ProviderMCPEntryV1
	calls                 int
	driftReceiptOnDisable bool
	failRestore           bool
	onCAS                 func()
}

func TestProviderProcessIdentityWindowsRejectsScriptsAndKeepsNativeCommandArgs(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows native-image admission is platform-specific")
	}
	cwd := t.TempDir()
	for _, name := range []string{"extensionless-shell", "text-named-exe.exe", "script.ps1", "script.sh"} {
		path := filepath.Join(cwd, name)
		if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 42\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := providerProcessIdentityFromEntry(clients.ProviderMCPEntryV1{Command: path, WorkingDir: &cwd}); err == nil || !strings.Contains(err.Error(), "E_PROVIDER_LIFECYCLE_UNSUPPORTED") {
			t.Fatalf("script %q admission error=%v", name, err)
		}
	}

	native, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	extensionless := filepath.Join(cwd, "native-image")
	image, err := os.ReadFile(native)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(extensionless, image, 0o700); err != nil {
		t.Fatalf("copy extensionless native image: %v", err)
	}
	args := []string{"provider-script.py", "--stdio"}
	identity, err := providerProcessIdentityFromEntry(clients.ProviderMCPEntryV1{Command: extensionless, Args: args, WorkingDir: &cwd})
	if err != nil {
		t.Fatalf("extensionless native command rejected: %v", err)
	}
	if identity.ExecutablePath == "" || !reflect.DeepEqual(identity.Args, args) || !identity.WorkingDirectoryObject.valid {
		t.Fatalf("native identity=%+v, want command, unchanged script arguments, and canonical working-directory key", identity)
	}
}

func (f *providerLifecycleFake) ListProviderMCPEntries(context.Context) ([]clients.ProviderMCPEntryV1, error) {
	return []clients.ProviderMCPEntryV1{f.entry}, nil
}

func (f *providerLifecycleFake) CompareAndSetProviderMCPActivation(_ context.Context, req clients.ProviderMCPActivationCASV1) (clients.ProviderMCPActivationResultV1, error) {
	f.calls++
	if f.onCAS != nil {
		f.onCAS()
	}
	if req.ExpectedActivationFingerprint != f.entry.ActivationFingerprint || req.ExpectedPolicyFingerprint != f.entry.PolicyFingerprint {
		return clients.ProviderMCPActivationResultV1{}, errors.New("fingerprint drift")
	}
	result := clients.ProviderMCPActivationResultV1{PriorEnabledPresent: f.entry.ActivationEnabledPresent, PriorEnabled: f.entry.ActivationEnabled}
	if req.DesiredEnabledPresent && !req.DesiredEnabled {
		f.entry.Enabled = false
		f.entry.ActivationEnabledPresent = true
		f.entry.ActivationEnabled = false
		f.entry.ActivationFingerprint = f.entry.DisabledActivationFingerprint
		if f.driftReceiptOnDisable {
			f.entry.ReceiptFingerprint = "drift"
		}
		result.ActivationFingerprint = f.entry.ActivationFingerprint
		return result, nil
	}
	if f.failRestore {
		return clients.ProviderMCPActivationResultV1{}, errors.New("restore failure")
	}
	f.entry.Enabled = req.DesiredEnabled
	f.entry.ActivationEnabledPresent = req.DesiredEnabledPresent
	f.entry.ActivationEnabled = req.DesiredEnabled
	f.entry.ActivationFingerprint = "activation"
	result.ActivationFingerprint = f.entry.ActivationFingerprint
	return result, nil
}

func (f fakeProviderMCPSource) ListProviderMCPEntries(context.Context) ([]clients.ProviderMCPEntryV1, error) {
	return f.entries, nil
}
func (f fakeProviderMCPSource) CompareAndSetProviderMCPActivation(context.Context, clients.ProviderMCPActivationCASV1) (clients.ProviderMCPActivationResultV1, error) {
	if f.casCalls == nil {
		panic("planning must not mutate provider activation")
	}
	*f.casCalls++
	return clients.ProviderMCPActivationResultV1{}, nil
}

func TestBuildProviderAdoptPlanReadOnlyValidationMatrix(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("provider lifecycle planning is Windows-only; TestBuildProviderAdoptPlanRejectsUnsupportedObservationPlatform covers the unsupported contract")
	}
	cwd := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	valid := clients.ProviderMCPEntryV1{ProviderClient: "codex-cli", PluginRef: "arbitrary@catalog", ServerName: "reader", Transport: clients.ProviderMCPTransportStdio, Command: exe, Args: []string{"--stdio"}, Env: map[string]string{"MODE": "read"}, EnvForwardLocal: []string{"OPTIONAL_TOKEN"}, WorkingDir: &cwd, ToolTimeoutSec: 41, Scope: clients.ProviderMCPScopeUser, Enabled: true, ReceiptFingerprint: "receipt", ActivationFingerprint: "activation", ActivationEnabledPresent: true, ActivationEnabled: true, DisabledActivationFingerprint: "disabled", PolicyState: clients.ProviderMCPPolicyNone, PolicyFingerprint: "policy"}
	base := AdoptOpts{EntryName: "reader", Client: "codex-cli", ManifestName: "reader", ProviderPluginRef: "arbitrary@catalog", Port: nextBindableAdoptPortForTest(t, collectUsedAdoptPorts()), MCPProtocolCompatibilityProfile: "stdio-http-legacy-2024-11-05", MCPProtocolCompatibilityProfileExplicit: true}
	cases := []struct {
		name    string
		entries []clients.ProviderMCPEntryV1
		want    string
	}{
		{"ambiguous", []clients.ProviderMCPEntryV1{valid, valid}, "E_PROVIDER_ENTRY_AMBIGUOUS"},
		{"disabled", []clients.ProviderMCPEntryV1{func() clients.ProviderMCPEntryV1 { x := valid; x.Enabled = false; return x }()}, "E_PROVIDER_ENTRY_DISABLED"},
		{"http", []clients.ProviderMCPEntryV1{func() clients.ProviderMCPEntryV1 {
			x := valid
			x.Transport = clients.ProviderMCPTransportHTTP
			return x
		}()}, "E_PROVIDER_TRANSPORT_ALREADY_HTTP"},
		{"scope", []clients.ProviderMCPEntryV1{func() clients.ProviderMCPEntryV1 { x := valid; x.Scope = "workspace"; return x }()}, "E_PROVIDER_SCOPE_UNSUPPORTED"},
		{"policy", []clients.ProviderMCPEntryV1{func() clients.ProviderMCPEntryV1 {
			x := valid
			x.PolicyState = clients.ProviderMCPPolicyUnrepresentable
			return x
		}()}, "E_PROVIDER_POLICY_UNREPRESENTABLE"},
		{"empty forwarded name", []clients.ProviderMCPEntryV1{func() clients.ProviderMCPEntryV1 { x := valid; x.EnvForwardLocal = []string{""}; return x }()}, "E_PROVIDER_METADATA_INCOMPLETE"},
		{"nul forwarded name", []clients.ProviderMCPEntryV1{func() clients.ProviderMCPEntryV1 {
			x := valid
			x.EnvForwardLocal = []string{"TOKEN\x00VALUE"}
			return x
		}()}, "E_PROVIDER_METADATA_INCOMPLETE"},
		{"equals forwarded name", []clients.ProviderMCPEntryV1{func() clients.ProviderMCPEntryV1 { x := valid; x.EnvForwardLocal = []string{"TOKEN=VALUE"}; return x }()}, "E_PROVIDER_METADATA_INCOMPLETE"},
		{"duplicate forwarded name", []clients.ProviderMCPEntryV1{func() clients.ProviderMCPEntryV1 {
			x := valid
			x.EnvForwardLocal = []string{"TOKEN", "TOKEN"}
			return x
		}()}, "E_PROVIDER_METADATA_INCOMPLETE"},
		{"env collision", []clients.ProviderMCPEntryV1{func() clients.ProviderMCPEntryV1 { x := valid; x.EnvForwardLocal = []string{"MODE"}; return x }()}, "E_PROVIDER_ENV_AMBIGUOUS"},
		{"static expansion", []clients.ProviderMCPEntryV1{func() clients.ProviderMCPEntryV1 { x := valid; x.Env = map[string]string{"MODE": "${HOME}"}; return x }()}, "E_PROVIDER_STATIC_ENV_UNREPRESENTABLE"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := (&API{}).buildProviderAdoptPlan(base, nil, fakeProviderMCPSource{entries: tc.entries})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error=%v want %s", err, tc.want)
			}
		})
	}
	wrapper := filepath.Join(t.TempDir(), "launcher.cmd")
	if err := os.WriteFile(wrapper, []byte("placeholder"), 0o600); err != nil {
		t.Fatal(err)
	}
	wrapperEntry := valid
	wrapperEntry.Command = wrapper
	if _, err := (&API{}).buildProviderAdoptPlan(base, nil, fakeProviderMCPSource{entries: []clients.ProviderMCPEntryV1{wrapperEntry}}); err == nil || !strings.Contains(err.Error(), "E_PROVIDER_LIFECYCLE_UNSUPPORTED") {
		t.Fatalf("wrapper plan error=%v, want E_PROVIDER_LIFECYCLE_UNSUPPORTED", err)
	}
	plan, err := (&API{}).buildProviderAdoptPlan(base, nil, fakeProviderMCPSource{entries: []clients.ProviderMCPEntryV1{valid}})
	if err != nil {
		t.Fatal(err)
	}
	if plan.MCPProtocolCompatibilityProfile != "stdio-http-legacy-2024-11-05" {
		t.Fatalf("provider plan profile=%q", plan.MCPProtocolCompatibilityProfile)
	}
	if _, err := (&API{}).buildProviderAdoptPlan(func() AdoptOpts { x := base; x.Clients = []string{"codex-cli", "claude-code"}; return x }(), nil, fakeProviderMCPSource{entries: []clients.ProviderMCPEntryV1{valid}}); err == nil || !strings.Contains(err.Error(), "E_PROVIDER_CLIENT_FANOUT_UNSUPPORTED") {
		t.Fatalf("provider fanout error=%v", err)
	}
	if _, err := (&API{}).buildProviderAdoptPlan(func() AdoptOpts { x := base; x.Clients = []string{"codex-cli"}; return x }(), nil, fakeProviderMCPSource{entries: []clients.ProviderMCPEntryV1{valid}}); err != nil {
		t.Fatalf("explicit source-only provider selection: %v", err)
	}
	manifest, err := config.ParseManifest(strings.NewReader(plan.ManifestYAML))
	if err != nil {
		t.Fatal(err)
	}
	if manifest.EnvForwardLocal[0] != "OPTIONAL_TOKEN" || manifest.Daemons[0].Cwd != cwd || manifest.ClientBindings[0].ToolTimeoutSec != 41 {
		t.Fatalf("manifest lost provider fields: %#v", manifest)
	}
}

func TestBuildProviderAdoptPlanRejectsUnsupportedObservationPlatform(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("provider process observation is available on Windows")
	}
	cwd := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	entry := clients.ProviderMCPEntryV1{
		ProviderClient: "codex-cli", PluginRef: "fixture@catalog", ServerName: "linux-provider",
		Transport: clients.ProviderMCPTransportStdio, Command: exe, WorkingDir: &cwd,
		Scope: clients.ProviderMCPScopeUser, Enabled: true, ReceiptFingerprint: "receipt",
		ActivationFingerprint: "activation", ActivationEnabledPresent: true, ActivationEnabled: true,
		DisabledActivationFingerprint: "disabled", PolicyState: clients.ProviderMCPPolicyNone, PolicyFingerprint: "policy",
	}
	_, err = (&API{}).buildProviderAdoptPlan(AdoptOpts{
		EntryName: entry.ServerName, Client: entry.ProviderClient, ManifestName: entry.ServerName,
		ProviderPluginRef: entry.PluginRef, Port: nextBindableAdoptPortForTest(t, collectUsedAdoptPorts()),
	}, nil, fakeProviderMCPSource{entries: []clients.ProviderMCPEntryV1{entry}})
	if err == nil || !strings.Contains(err.Error(), "E_PROVIDER_LIFECYCLE_UNSUPPORTED") {
		t.Fatalf("non-Windows provider plan error=%v, want E_PROVIDER_LIFECYCLE_UNSUPPORTED", err)
	}
}

func TestAdoptPlanProviderPreviewIsNotSerialized(t *testing.T) {
	plan := AdoptPlan{EntryName: "reader", providerPreview: &ProviderAdoptPreview{ProviderClient: "codex-cli", PluginRef: "fixture@catalog", EnvKeys: []string{"TOKEN"}}}
	raw, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "ProviderPreview") || strings.Contains(string(raw), "fixture@catalog") || strings.Contains(string(raw), "TOKEN") {
		t.Fatalf("provider preview leaked into plan JSON: %s", raw)
	}
}

func TestPrintAdoptPlanProviderPreviewIsRedacted(t *testing.T) {
	plan := AdoptPlan{EntryName: "reader", providerPreview: &ProviderAdoptPreview{ProviderClient: "codex-cli", PluginRef: "fixture@catalog", ServerName: "reader", ReceiptFingerprint: "receipt", ActivationFingerprint: "activation", PolicyFingerprint: "policy", EnvKeys: []string{"STATIC_TOKEN", "OPTIONAL_TOKEN"}, WorkingDirPresent: true, ToolTimeoutSec: 41, Scope: "user"}}
	var out bytes.Buffer
	PrintAdoptPlan(&out, &plan)
	printed := out.String()
	for _, want := range []string{"provider plugin: fixture@catalog", "provider env keys: STATIC_TOKEN,OPTIONAL_TOKEN", "provider working_dir_present: true", "provider tool timeout seconds: 41", "provider scope: user"} {
		if !strings.Contains(printed, want) {
			t.Fatalf("preview missing %q: %s", want, printed)
		}
	}
}

func TestExpectedAdoptBindingsRequireExactlyOneRecordedClientBinding(t *testing.T) {
	rec := &AdoptProvenanceRecord{ManifestName: "binding-contract", AdoptClients: []string{"codex-cli"}}
	valid := config.ClientBinding{Client: "codex-cli", Daemon: adoptDefaultDaemonName, URLPath: adoptDefaultURLPath, ToolTimeoutSec: 30}
	if bindings, err := expectedAdoptBindings(rec, []config.ClientBinding{valid}); err != nil || len(bindings) != 1 || bindings[0].ToolTimeoutSec != 30 {
		t.Fatalf("exact binding = %#v, %v", bindings, err)
	}
	if _, err := expectedAdoptBindings(rec, nil); err == nil {
		t.Fatal("missing binding was accepted")
	}
	if _, err := expectedAdoptBindings(rec, []config.ClientBinding{valid, valid}); err == nil {
		t.Fatal("ambiguous binding was accepted")
	}
	legacy := config.ClientBinding{Client: "codex-cli", Daemon: adoptDefaultDaemonName, URLPath: adoptDefaultURLPath}
	if bindings, err := expectedAdoptBindings(rec, []config.ClientBinding{legacy}); err != nil || len(bindings) != 1 || bindings[0].ToolTimeoutSec != 0 {
		t.Fatalf("legacy zero binding = %#v, %v", bindings, err)
	}
}

func TestBuildAdoptPlanExistingGenericRefusesProviderFlag(t *testing.T) {
	entry := "generic-provider-flag"
	_, manifestRoot, _ := setupAdoptTestEnv(t, entry, "[mcp_servers]\n")
	manifest := renderStdioBridgeManifestYAML(entry, "go", []string{"version"}, nil, 9367, adoptClientBindings([]string{"codex-cli"}))
	if err := os.MkdirAll(filepath.Join(manifestRoot, entry), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(manifestRoot, entry, "manifest.yaml"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	hash := ManifestHashContent([]byte(manifest))
	if err := writeAdoptedEntries(&AdoptedEntries{Records: []AdoptProvenanceRecord{{ManifestName: entry, SourceClient: "codex-cli", SourceEntryName: entry, Port: 9367, AdoptClients: []string{"codex-cli"}, AdoptManifestHash: hash, ExpectedManifestHash: hash, OperationState: AdoptOperationStateAdopted, Clients: []AdoptClientProvenance{{Client: "codex-cli", TargetEntryName: entry, OriginalState: AdoptOriginalStateAbsent, RestoreMode: AdoptRestoreModeNA}}}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := NewAPI().BuildAdoptPlan(AdoptOpts{EntryName: entry, Client: "codex-cli", ManifestName: entry, ProviderPluginRef: "other@catalog"}); err == nil || !strings.Contains(err.Error(), "provider plugin") {
		t.Fatalf("generic existing provider flag error=%v", err)
	}
}
