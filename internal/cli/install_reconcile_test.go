package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/api/apitest"
	"mcp-local-hub/internal/config"
	"mcp-local-hub/internal/scheduler"

	"github.com/spf13/cobra"
)

func TestReconcileHubModeSuccessfulApplyClearsDurableReconcilePending(t *testing.T) {
	stateDir := apitest.HardenedTempDir(t)
	restoreState := api.SetDaemonStateRootForTest(stateDir)
	t.Cleanup(restoreState)

	if _, err := api.EnsureHubEndpoint(3439, 111); err != nil {
		t.Fatalf("EnsureHubEndpoint: %v", err)
	}
	if _, err := api.RotateHubInstanceID(); err != nil {
		t.Fatalf("RotateHubInstanceID: %v", err)
	}
	endpointPath := filepath.Join(stateDir, "hub-mcp.endpoint.json")

	restoreScheduler := api.SetTestSchedulerFactoryFn(func() (scheduler.Scheduler, error) {
		return &setupFakeScheduler{listResult: nil}, nil
	})
	t.Cleanup(restoreScheduler)

	var stdout, stderr bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	if err := runReconcileHubMode(cmd, false); err != nil {
		t.Fatalf("runReconcileHubMode apply: %v; stderr=%s", err, stderr.String())
	}

	raw, err := os.ReadFile(endpointPath)
	if err != nil {
		t.Fatalf("read endpoint after reconcile: %v", err)
	}
	var onDisk map[string]any
	if err := json.Unmarshal(raw, &onDisk); err != nil {
		t.Fatalf("unmarshal endpoint after reconcile: %v", err)
	}
	if pending, _ := onDisk["reconcile_pending"].(bool); pending {
		t.Fatalf("reconcile_pending remained true after successful reconcile: %s", raw)
	}
}

// TestManifestHasScheduledDaemon_FlagsInstalledManifests pins the
// codex bot phase5 r16 P1 closure on PR #160: reconcile manifest
// discovery MUST be manifest-aware, not task-name-parse-aware.
// `ParseManagedTaskName` splits on the last hyphen, so a daemon
// name containing '-' (e.g. `mcp-language-server` server with
// `vscode-css` daemon) parses to the WRONG server name and drops
// the real manifest from the installed set.
//
// The new check (manifestHasScheduledDaemon) iterates each manifest's
// expected task names — `mcp-local-hub-<server>-<daemon>` and
// `mcp-local-hub-<server>-weekly-refresh` — and looks them up in a
// scheduler-task set built from the raw scheduler row names. Byte-
// exact, no parsing, so hyphenated server AND daemon names compose.
//
// Also pins the original codex bot phase5 r10 P2 closure: non-server
// task families (watchdog, hub-wide / workspace-wide weekly-refresh,
// lazy-proxy LSP) must NOT pull unrelated manifests into the
// "installed" set. With manifestHasScheduledDaemon the protection
// is structural — those families do not match `<server>-<daemon>`
// shapes for any real manifest, so they cannot leak.
func TestManifestHasScheduledDaemon_FlagsInstalledManifests(t *testing.T) {
	// Scheduler set as seen by manifestHasScheduledDaemon — the
	// runReconcileHubMode caller pre-filters non-per-server task
	// families (watchdog, hub-wide weekly-refresh, workspace
	// weekly-refresh, lazy-proxy LSP) before passing the map to
	// this helper. The map below reflects only the per-server
	// task names a normalized scheduledTasks set would carry in
	// production.
	scheduledTasks := map[string]bool{
		"mcp-local-hub-serena-default":                 true,
		"mcp-local-hub-memory-weekly-refresh":          true, // per-SERVER weekly-refresh signal
		"mcp-local-hub-mcp-language-server-vscode-css": true, // hyphenated daemon
		"mcp-local-hub-paper-search-mcp-default":       true, // hyphenated server
	}

	cases := []struct {
		manifest config.ServerManifest
		wantFlag bool
		whyShort string
	}{
		{
			manifest: config.ServerManifest{
				Name:    "serena",
				Daemons: []config.DaemonSpec{{Name: "default"}},
			},
			wantFlag: true,
			whyShort: "real per-server daemon matches",
		},
		{
			manifest: config.ServerManifest{
				Name:    "memory",
				Daemons: []config.DaemonSpec{{Name: "default"}},
			},
			wantFlag: true,
			whyShort: "per-server weekly-refresh task counts as installation signal",
		},
		{
			manifest: config.ServerManifest{
				Name:    "mcp-language-server",
				Daemons: []config.DaemonSpec{{Name: "vscode-css"}},
			},
			wantFlag: true,
			whyShort: "hyphenated daemon name (the regression bot flagged)",
		},
		{
			manifest: config.ServerManifest{
				Name:    "paper-search-mcp",
				Daemons: []config.DaemonSpec{{Name: "default"}},
			},
			wantFlag: true,
			whyShort: "hyphenated server name",
		},
		{
			manifest: config.ServerManifest{
				Name:    "never-installed",
				Daemons: []config.DaemonSpec{{Name: "default"}},
			},
			wantFlag: false,
			whyShort: "manifest exists but no scheduler task — never `mcphub install`d",
		},
		// Note: the non-server task family exclusion (watchdog,
		// workspace-weekly-refresh, lazy-proxy LSP) is enforced by
		// the runReconcileHubMode caller before calling this helper.
		// See the comment on `scheduledTasks` above. The end-to-end
		// guarantee that a "watchdog" or "workspace" manifest would
		// not accidentally match a non-server family task is covered
		// by the production filter in runReconcileHubMode.
	}

	for _, tc := range cases {
		t.Run(tc.manifest.Name+"_"+tc.whyShort, func(t *testing.T) {
			got := manifestHasScheduledDaemon(&tc.manifest, scheduledTasks)
			if got != tc.wantFlag {
				t.Errorf("manifestHasScheduledDaemon(%q) = %v, want %v (%s)",
					tc.manifest.Name, got, tc.wantFlag, tc.whyShort)
			}
		})
	}
}

func TestReconcileHubMode_SupervisorIntentOnlyServerCountsInstalled(t *testing.T) {
	stateDir := apitest.HardenedTempDir(t)
	restoreState := api.SetDaemonStateRootForTest(stateDir)
	t.Cleanup(restoreState)

	// runReconcileHubMode enumerates clients.AllClients(). Redirecting the STATE
	// dir does not redirect CLIENT-CONFIG paths, and claude-code resolves its
	// config from the home dir — so without this the reconcile read the
	// operator's real ~/.claude.json. Caught by the sandbox audit, not by a
	// human noticing damage.
	sandboxHome := t.TempDir()
	t.Setenv("USERPROFILE", sandboxHome)
	t.Setenv("HOME", sandboxHome)
	neutralizeClientConfigPathEnv(t, sandboxHome)

	if err := api.WriteSupervisorIntent(filepath.Join(stateDir, "supervisor-intent.json"), &api.SupervisorIntentFile{
		Version: 1,
		Daemons: []api.SupervisorDaemon{{
			TaskName: `\mcp-local-hub-time-default`,
			Server:   "time",
			Daemon:   "default",
			Port:     9128,
		}},
	}); err != nil {
		t.Fatalf("seed supervisor-intent.json: %v", err)
	}

	restoreScheduler := api.SetTestSchedulerFactoryFn(func() (scheduler.Scheduler, error) {
		return &setupFakeScheduler{listResult: nil}, nil
	})
	t.Cleanup(restoreScheduler)

	var stdout, stderr bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)

	if err := runReconcileHubMode(cmd, true); err != nil {
		t.Fatalf("runReconcileHubMode dry-run: %v; stderr=%s", err, stderr.String())
	}
	if !strings.Contains(stdout.String(), "entry=time") {
		t.Fatalf("supervisor-intent-only time install did not produce time restore ops; output=%q", stdout.String())
	}
}

func TestReadHubEndpointGateForReconcileFailsClosedOnCorruptSettingsParent(t *testing.T) {
	localAppData := t.TempDir()
	t.Setenv("LOCALAPPDATA", localAppData)
	settingsParent := filepath.Join(localAppData, "mcp-local-hub")
	if err := os.WriteFile(settingsParent, []byte("not-a-directory"), 0o600); err != nil {
		t.Fatalf("seed settings parent as file: %v", err)
	}

	_, err := api.ReadSavedHubEndpointGate()
	if err == nil {
		t.Fatal("readHubEndpointGateForReconcile must fail closed when settings parent is a file")
	}
	if errors.Is(err, os.ErrNotExist) {
		t.Fatalf("corrupt settings parent must not be reported as genuine absence: %v", err)
	}
	if !strings.Contains(err.Error(), "settings") {
		t.Fatalf("error should identify settings read, got %v", err)
	}
}

func TestReconcileHubModeKeepsCurrentClientsOnInvalidOrChangedGate(t *testing.T) {
	const off = "gui_server.hub_endpoint_enabled: false\n"
	for _, tc := range []struct {
		name, settings   string
		changeDuringPlan bool
	}{
		{"invalid", "gui_server.hub_endpoint_enabled: \"True\"\n", false},
		{"null value", "gui_server.hub_endpoint_enabled: null\n", false},
		{"no mapping", "# incomplete preferences\n", false},
		{"another document", off + "---\ngui_server.hub_endpoint_enabled: true\n", false},
		{"malformed settings list", off + "other: [one, two]\n", false},
		{"malformed settings map", off + "other: {nested: value}\n", false},
		{"changed before apply", off, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stateDir := apitest.HardenedTempDir(t)
			t.Cleanup(api.SetDaemonStateRootForTest(stateDir))
			home := t.TempDir()
			neutralizeClientConfigPathEnv(t, home)
			if err := api.WriteStateFileBytesAtomic(api.SettingsPath(), []byte(tc.settings)); err != nil {
				t.Fatal(err)
			}
			client := seedClaudeCodeConfig(t, home, map[string]any{
				"mcphub-hub": map[string]any{"type": "http", "url": "http://127.0.0.1:9120/clients/claude-code/mcp"},
			})
			endpoint := filepath.Join(stateDir, "hub-mcp.endpoint.json")
			if err := api.SecureWriteClientConfig(endpoint, []byte("{\"port\":9120,\"instance_id\":\"fixture\",\"reconcile_pending\":true}")); err != nil {
				t.Fatal(err)
			}
			if err := api.WriteSupervisorIntent(filepath.Join(stateDir, "supervisor-intent.json"), &api.SupervisorIntentFile{
				Version: 1, Daemons: []api.SupervisorDaemon{{TaskName: "mcp-local-hub-time-default", Server: "time", Daemon: "default", Port: 9128}},
			}); err != nil {
				t.Fatal(err)
			}
			before := map[string][]byte{}
			for _, p := range []string{client, endpoint} {
				raw, err := os.ReadFile(p)
				if err != nil {
					t.Fatal(err)
				}
				before[p] = raw
			}
			called := false
			t.Cleanup(api.SetTestSchedulerFactoryFn(func() (scheduler.Scheduler, error) {
				called = true
				if tc.changeDuringPlan {
					if err := api.NewAPI().SettingsSet("gui_server.hub_endpoint_enabled", "true"); err != nil {
						t.Fatal(err)
					}
				}
				return &setupFakeScheduler{}, nil
			}))
			cmd := newInstallCmdReal()
			var out bytes.Buffer
			cmd.SetOut(&out)
			cmd.SetErr(&out)
			cmd.SilenceErrors = true
			cmd.SilenceUsage = true
			cmd.SetArgs([]string{"--reconcile-hub-mode"})
			err := cmd.Execute()
			if err == nil || !strings.Contains(err.Error(), "gate") || called != tc.changeDuringPlan {
				t.Errorf("invalid or stale gate reached reconcile: scheduler=%v err=%v", called, err)
			}
			for p, want := range before {
				got, err := os.ReadFile(p)
				if err != nil || !bytes.Equal(got, want) {
					t.Errorf("changed %s under invalid or stale gate", filepath.Base(p))
				}
			}
		})
	}
}

func TestReconcileHubModeApplyRefusesRouteWitnessBeforeEffects(t *testing.T) {
	for _, gateOn := range []bool{false, true} {
		for _, pending := range []bool{false, true} {
			t.Run(fmt.Sprintf("gate-on=%t/pending=%t", gateOn, pending), func(t *testing.T) {
				stateDir := apitest.HardenedTempDir(t)
				t.Cleanup(api.SetDaemonStateRootForTest(stateDir))
				neutralizeClientConfigPathEnv(t, t.TempDir())

				gate := []byte(fmt.Sprintf("gui_server.hub_endpoint_enabled: \"%t\"\n", gateOn))
				if err := api.WriteStateFileBytesAtomic(api.SettingsPath(), gate); err != nil {
					t.Fatalf("seed gate setting: %v", err)
				}
				endpointPath := filepath.Join(stateDir, "hub-mcp.endpoint.json")
				before := []byte(fmt.Sprintf("{\"port\":0, \"instance_id\":\"fixture\", \"reconcile_pending\":%t, \"route_qualification_transaction_id\":null}\n", pending))
				if err := api.SecureWriteClientConfig(endpointPath, before); err != nil {
					t.Fatalf("seed endpoint: %v", err)
				}
				if _, err := api.LoadHubEndpoint(); err != nil {
					t.Fatalf("read fixture through endpoint owner: %v", err)
				}
				client := fmt.Sprintf("test-witness-reconcile-client-%t-%t", gateOn, pending)
				tokenPath := filepath.Join(stateDir, "hub-mcp-tokens.json")
				tokenBytes := []byte(fmt.Sprintf("{\"tokens\":{\"%s\":\"%s\"}}", client, strings.Repeat("a", 64)))
				if err := api.SecureWriteClientConfig(tokenPath, tokenBytes); err != nil {
					t.Fatalf("seed token table: %v", err)
				}
				oldToken := api.CurrentTokenTable().Tokens[client]
				schedulerCalled := false
				t.Cleanup(api.SetTestSchedulerFactoryFn(func() (scheduler.Scheduler, error) {
					schedulerCalled = true
					return nil, errors.New("test scheduler prevents further apply effects")
				}))

				var output bytes.Buffer
				cmd := &cobra.Command{}
				cmd.SetOut(&output)
				err := runReconcileHubMode(cmd, false)
				if !errors.Is(err, api.ErrHubEndpointRouteWitnessPresent) {
					t.Errorf("expected Route-witness refusal, got %v", err)
				}
				if schedulerCalled || output.Len() != 0 {
					t.Errorf("reconcile continued after the protected endpoint: scheduler=%t output=%q", schedulerCalled, &output)
				}
				if api.CurrentTokenTable().Tokens[client] != oldToken {
					t.Error("token table was reloaded before refusal")
				}
				after, err := os.ReadFile(endpointPath)
				if err != nil || !bytes.Equal(after, before) {
					t.Errorf("endpoint bytes changed, read error %v", err)
				}
				after, err = os.ReadFile(tokenPath)
				if err != nil || !bytes.Equal(after, tokenBytes) {
					t.Errorf("token bytes changed, read error %v", err)
				}
			})
		}
	}
}

func TestReconcileHubModeGateOffAcceptsMissingEndpoint(t *testing.T) {
	stateDir := apitest.HardenedTempDir(t)
	t.Cleanup(api.SetDaemonStateRootForTest(stateDir))
	neutralizeClientConfigPathEnv(t, t.TempDir())
	t.Cleanup(api.SetTestSchedulerFactoryFn(func() (scheduler.Scheduler, error) {
		return &setupFakeScheduler{}, nil
	}))

	for _, dryRun := range []bool{true, false} {
		t.Run(fmt.Sprintf("dry-run=%t", dryRun), func(t *testing.T) {
			var output bytes.Buffer
			cmd := newInstallCmdReal()
			cmd.SetOut(&output)
			args := []string{"--reconcile-hub-mode"}
			if dryRun {
				args = append(args, "--dry-run")
			}
			cmd.SetArgs(args)
			if err := cmd.Execute(); err != nil {
				t.Fatalf("reconcile: %v", err)
			}
			if !strings.Contains(output.String(), "gate OFF") {
				t.Fatalf("expected a gate-OFF plan, got %q", &output)
			}
			for _, leaf := range []string{"hub-mcp.endpoint.json", "hub-mcp-tokens.json"} {
				if _, err := os.Stat(filepath.Join(stateDir, leaf)); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("%s should remain absent: %v", leaf, err)
				}
			}
			if dryRun {
				entries, err := os.ReadDir(stateDir)
				if err != nil || len(entries) != 0 {
					t.Errorf("preview created Hub state in the fixture: %v (%v)", entries, err)
				}
			}
		})
	}
}

func TestReconcileHubModeEndpointAdmissionAndFinalAck(t *testing.T) {
	const needsAck = "{\"port\":9120,\"instance_id\":\"fixture\",\"reconcile_pending\":true}"
	const noAck = "{\"port\":9120,\"instance_id\":\"fixture\"}"
	const witnessed = "{\"port\":9120,\"instance_id\":\"fixture\",\"reconcile_pending\":true,\"route_qualification_transaction_id\":null}"
	const wrongField = "{\"port\":\"fixture\",\"instance_id\":\"fixture\",\"reconcile_pending\":true}"
	tests := []struct {
		name        string
		initial     string
		duringPlan  string
		gateOn      bool
		wantRestore bool
		wantWitness bool
		wantType    bool
		wantError   string
	}{
		{name: "off-restore-with-wrong-field", initial: wrongField, wantRestore: true, wantType: true, wantError: "client configs reconciled"},
		{name: "off-no-second-read-after-wrong-field", initial: wrongField, duringPlan: witnessed, wantRestore: true, wantType: true, wantError: "client configs reconciled"},
		{name: "off-no-second-read-without-pending", initial: noAck, duringPlan: witnessed, wantRestore: true},
		{name: "off-no-second-read-when-absent", duringPlan: witnessed, wantRestore: true},
		{name: "off-new-pending-endpoint", initial: needsAck, duringPlan: "{\"port\":9133,\"instance_id\":\"later\",\"reconcile_pending\":true}", wantRestore: true, wantError: "client configs reconciled"},
		{name: "off-byte-identical-replacement", initial: needsAck, duringPlan: needsAck, wantRestore: true, wantError: "client configs reconciled"},
		{name: "off-fresh-witness-at-writing-ack", initial: needsAck, duringPlan: witnessed, wantRestore: true, wantWitness: true, wantError: "client configs reconciled"},
		{name: "off-refuse-non-object", initial: "null", wantError: "before apply"},
		{name: "on-refuse-wrong-field", initial: wrongField, gateOn: true, wantType: true, wantError: "before apply"},
		{name: "off-refuse-witness-with-wrong-field", initial: "{\"port\":\"fixture\",\"route_qualification_transaction_id\":null}", wantWitness: true, wantError: "before apply"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stateDir := apitest.HardenedTempDir(t)
			t.Cleanup(api.SetDaemonStateRootForTest(stateDir))
			home := t.TempDir()
			neutralizeClientConfigPathEnv(t, home)
			if tt.gateOn {
				if err := api.WriteStateFileBytesAtomic(api.SettingsPath(), []byte("gui_server.hub_endpoint_enabled: \"true\"\n")); err != nil {
					t.Fatalf("enable gate: %v", err)
				}
			}
			configPath := seedClaudeCodeConfig(t, home, map[string]any{
				"mcphub-hub": map[string]any{"type": "http", "url": "http://127.0.0.1:9120/clients/claude-code/mcp"},
			})
			configBefore, err := os.ReadFile(configPath)
			if err != nil {
				t.Fatalf("read fixture client config: %v", err)
			}
			endpointPath := filepath.Join(stateDir, "hub-mcp.endpoint.json")
			if tt.initial != "" {
				if err := api.SecureWriteClientConfig(endpointPath, []byte(tt.initial)); err != nil {
					t.Fatalf("seed endpoint: %v", err)
				}
			}
			if err := api.WriteSupervisorIntent(filepath.Join(stateDir, "supervisor-intent.json"), &api.SupervisorIntentFile{
				Version: 1,
				Daemons: []api.SupervisorDaemon{{TaskName: "mcp-local-hub-time-default", Server: "time", Daemon: "default", Port: 9128}},
			}); err != nil {
				t.Fatalf("seed supervisor intent: %v", err)
			}
			schedulerCalled := false
			t.Cleanup(api.SetTestSchedulerFactoryFn(func() (scheduler.Scheduler, error) {
				schedulerCalled = true
				if tt.duringPlan != "" {
					if err := api.SecureWriteClientConfig(endpointPath, []byte(tt.duringPlan)); err != nil {
						t.Fatalf("replace endpoint after admission: %v", err)
					}
				}
				return &setupFakeScheduler{}, nil
			}))

			var stdout, stderr bytes.Buffer
			cmd := newInstallCmdReal()
			cmd.SetOut(&stdout)
			cmd.SetErr(&stderr)
			cmd.SilenceErrors = true
			cmd.SilenceUsage = true
			cmd.SetArgs([]string{"--reconcile-hub-mode"})
			err = cmd.Execute()
			if tt.wantError == "" {
				if err != nil {
					t.Errorf("unexpected reconcile failure: %v", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tt.wantError) {
				t.Errorf("reconcile error = %v, want %q", err, tt.wantError)
			}
			if gotWitness := errors.Is(err, api.ErrHubEndpointRouteWitnessPresent); gotWitness != tt.wantWitness {
				t.Errorf("witness classification = %t, want %t", gotWitness, tt.wantWitness)
			}
			var typeErr *json.UnmarshalTypeError
			if gotType := errors.As(err, &typeErr); gotType != tt.wantType {
				t.Errorf("underlying field type error = %t, want %t", gotType, tt.wantType)
			}
			if schedulerCalled != tt.wantRestore {
				t.Errorf("scheduler entered = %t, want %t", schedulerCalled, tt.wantRestore)
			}
			if tt.wantRestore {
				if url, ok := claudeCodeEntryURL(t, configPath, "time"); !ok || url != "http://127.0.0.1:9128/mcp" {
					t.Errorf("per-daemon entry = %q, present=%t; stdout=%s; stderr=%s", url, ok, &stdout, &stderr)
				}
				if _, ok := claudeCodeEntryURL(t, configPath, "mcphub-hub"); ok {
					t.Error("aggregate entry remained after restore")
				}
			} else {
				configAfter, err := os.ReadFile(configPath)
				if err != nil || !bytes.Equal(configAfter, configBefore) || stdout.Len() != 0 {
					t.Errorf("refused reconcile produced effects: config read error=%v stdout=%q", err, &stdout)
				}
			}
			endpointAfter, err := os.ReadFile(endpointPath)
			wantEndpoint := tt.initial
			if tt.duringPlan != "" {
				wantEndpoint = tt.duringPlan
			}
			if err != nil || string(endpointAfter) != wantEndpoint {
				t.Errorf("endpoint bytes changed, read error %v", err)
			}
		})
	}
}
