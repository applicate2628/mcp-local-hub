package api

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"mcp-local-hub/internal/clients"
)

func TestUninstallEntryReplacedBeforeLock(t *testing.T) {
	const installed = `{"url":"http://localhost:9128/mcp","custom":1}`
	const retired = `{"command":"mcphub","args":["relay","--server","gdb","--daemon","default"]}`
	for _, tc := range []struct {
		name, server, replacement string
	}{
		{"same URL, opaque member changed", "time", `{"url":"http://localhost:9128/mcp","custom":2}`},
		{"foreign URL", "time", `{"url":"https://user.invalid/new"}`},
		{"retired name replaced", "gdb", `{"command":"user-owned"}`},
		{"removed concurrently", "time", ""},
		{"same binding", "time", installed},
		{"retired relay unchanged", "gdb", retired},
	} {
		t.Run(tc.name, func(t *testing.T) {
			phaseFStateDir(t)
			installFakeScheduler(t, newInstallFakeScheduler())
			home := hardenedTempDir(t)
			t.Setenv("HOME", home)
			t.Setenv("USERPROFILE", home)
			factory := clients.NewClaudeCode
			if tc.server == "gdb" {
				factory = clients.NewAntigravity
			}
			client, err := factory()
			if err != nil {
				t.Fatal(err)
			}
			path := client.ConfigPath()
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			sibling := `"sibling":{"command":"untouched"}`
			config := func(member string) string {
				if member != "" {
					member = `"` + tc.server + `":` + member + ","
				}
				return `{"mcpServers":{` + member + sibling + `},"other":"preserved"}`
			}
			original := installed
			if tc.server == "gdb" {
				original = retired
			}
			if err := os.WriteFile(path, []byte(config(original)), 0600); err != nil {
				t.Fatal(err)
			}
			if tc.server == "time" {
				pinUninstallReceipt(t, client, tc.server)
			}
			// Switch the live target exactly at entry into the creating lock,
			// after uninstall has checked ownership but before the locked read.
			prev := clients.SecureCreateParentDir
			t.Cleanup(func() { clients.SecureCreateParentDir = prev })
			swapped := false
			clients.SecureCreateParentDir = func(dir string) error {
				if !swapped && filepath.Clean(dir) == filepath.Dir(path) {
					swapped = true
					if err := os.WriteFile(path, []byte(config(tc.replacement)), 0600); err != nil {
						return err
					}
				}
				return prev(dir)
			}
			run := func() (*UninstallReport, error) {
				if tc.server == "gdb" {
					return NewAPI().uninstallWithoutManifest(tc.server)
				}
				return NewAPI().Uninstall(tc.server)
			}
			report, err := run()
			if err != nil || !swapped {
				t.Fatalf("uninstall failed to exercise the client lock: %+v, %v", report, err)
			}
			got, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if tc.replacement == original {
				if !slices.Contains(report.ClientsUpdated, client.Name()) || strings.Contains(string(got), `"`+tc.server+`"`) || !strings.Contains(string(got), "untouched") || !strings.Contains(string(got), "preserved") {
					t.Fatalf("unchanged entry outcome: %+v, %s", report, got)
				}
				return
			}
			if string(got) != config(tc.replacement) || slices.Contains(report.ClientsUpdated, client.Name()) {
				t.Fatalf("changed entry was removed or credited: %+v, %s", report, got)
			}
			if tc.replacement == "" && len(report.ClientWarns) != 0 {
				t.Fatalf("concurrent absence should be a no-op: %+v", report)
			}
			if tc.replacement != "" && !strings.Contains(strings.Join(report.ClientWarns, " "), "conflict") {
				t.Fatalf("missing conflict: %+v", report)
			}

			report, err = run()
			again, readErr := os.ReadFile(path)
			if err != nil || readErr != nil || string(again) != string(got) || slices.Contains(report.ClientsUpdated, client.Name()) {
				t.Fatalf("retry affected a replacement: %+v, %v, %v", report, err, readErr)
			}
		})
	}
}

func pinUninstallReceipt(t *testing.T, client clients.Client, server string) {
	t.Helper()
	snapshot, err := client.(clients.ManagedRegistrationClient).SnapshotManagedRegistration(context.Background(), server)
	if err != nil || !snapshot.Exists {
		t.Fatalf("managed receipt: %+v, %v", snapshot, err)
	}
	entry := ManagedEntry{
		Client: client.Name(), Server: server, Owner: "hub-supervisor", Exists: true,
		Transport: snapshot.Transport, EnabledState: snapshot.EnabledState, IdentityState: snapshot.IdentityState,
		EntrySHA256: snapshot.EntrySHA256, ConfigSHA256: snapshot.ConfigSHA256,
		DesiredProjectionSHA256: snapshot.DesiredProjectionSHA256, ConfigPathSHA256: snapshot.ConfigPathSHA256,
		EntryKeySHA256: snapshot.EntryKeySHA256, TargetIdentitySHA256: snapshot.TargetIdentitySHA256,
	}
	if err := withManagedEntriesLock(func() error {
		return writeManagedEntries(&ManagedEntries{Version: managedEntriesSchemaVersion, Entries: []ManagedEntry{entry}})
	}); err != nil {
		t.Fatal(err)
	}
}

func TestUninstallRetiredRefusesForeignRelayLookalikes(t *testing.T) {
	for _, entry := range []string{
		`{"command":"foreign","args":["relay","--server","gdb","--daemon","default"]}`,
		`{"command":"mcphub","args":["status","--server","gdb","--daemon","default"]}`,
		`{"command":"mcphub","args":["relay","--url","https://foreign.invalid","--server","gdb","--daemon","default"]}`,
		`{"command":"mcphub","args":["relay","--server","other","--server","gdb","--daemon","default"]}`,
		`{"command":"mcphub","args":["relay","--server","gdb","--daemon","other","--daemon","default"]}`,
		`{"command":"mcphub","args":["relay","--server","gdb","--daemon","default","--unknown"]}`,
	} {
		t.Run(entry, func(t *testing.T) {
			phaseFStateDir(t)
			installFakeScheduler(t, newInstallFakeScheduler())
			home := hardenedTempDir(t)
			t.Setenv("HOME", home)
			t.Setenv("USERPROFILE", home)
			client, err := clients.NewAntigravity()
			if err != nil {
				t.Fatal(err)
			}
			path := client.ConfigPath()
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			data := `{"mcpServers":{"gdb":` + entry + `}}`
			if err := os.WriteFile(path, []byte(data), 0600); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				report, err := NewAPI().uninstallWithoutManifest("gdb")
				got, readErr := os.ReadFile(path)
				if err != nil || readErr != nil || string(got) != data || len(report.ClientsUpdated) != 0 || len(report.ClientWarns) == 0 {
					t.Fatalf("foreign relay outcome: %+v, %v, %v, %s", report, err, readErr, got)
				}
			}
		})
	}
}

func TestUninstallActualRelayProjections(t *testing.T) {
	phaseFStateDir(t)
	for _, factory := range []func() (clients.Client, error){
		clients.NewAntigravity, clients.NewAider, clients.NewPi, clients.NewPochi, clients.NewZencoder,
	} {
		home := hardenedTempDir(t)
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)
		t.Setenv("APPDATA", home)
		t.Setenv("XDG_CONFIG_HOME", home)
		adapter, err := factory()
		if err != nil {
			t.Fatal(err)
		}
		t.Run(adapter.Name(), func(t *testing.T) {
			if err := os.MkdirAll(filepath.Dir(adapter.ConfigPath()), 0700); err != nil {
				t.Fatal(err)
			}
			entry := clients.MCPEntry{
				Name: "gdb", RelayExePath: filepath.Join(home, "mcphub.exe"),
				RelayServer: "gdb", RelayDaemon: "default",
			}
			if err := adapter.AddEntry(entry); err != nil {
				t.Fatal(err)
			}
			exact, err := os.ReadFile(adapter.ConfigPath())
			if err != nil {
				t.Fatal(err)
			}
			if adapter.Name() == "aider" {
				// Aider GetEntry reads one row, but removal filters all rows
				// by name. A second user-owned match makes the delete unsafe.
				duplicate := string(exact) + "    - name: gdb\n      command: user-owned\n"
				if err := os.WriteFile(adapter.ConfigPath(), []byte(duplicate), 0600); err != nil {
					t.Fatal(err)
				}
				live, err := adapter.GetEntry(entry.Name)
				if err != nil || live == nil || live.RelayServer != entry.RelayServer {
					t.Fatalf("duplicate fixture projection: %+v, %v", live, err)
				}
				removed, err := removeUninstallEntry(adapter, entry.Name, func(actual *clients.MCPEntry) bool {
					return isHubOwnedEntry(actual, entry.Name, entry.RelayDaemon, "")
				})
				got, readErr := os.ReadFile(adapter.ConfigPath())
				if removed || err == nil || readErr != nil || string(got) != duplicate {
					t.Fatalf("ambiguous aider removal: removed=%v err=%v read=%v", removed, err, readErr)
				}
			}
			for _, tc := range []struct{ before, after string }{
				{"mcphub.exe", "foreign.exe"}, {"relay", "status"}, {"", ""},
			} {
				testBytes := strings.Replace(string(exact), tc.before, tc.after, 1)
				if tc.before != "" && testBytes == string(exact) {
					t.Fatalf("emitted member missing %q", tc.before)
				}
				if err := os.WriteFile(adapter.ConfigPath(), []byte(testBytes), 0600); err != nil {
					t.Fatal(err)
				}
				current, err := adapter.GetEntry(entry.Name)
				if err != nil || current == nil || current.RelayServer != entry.RelayServer || current.RelayDaemon != entry.RelayDaemon {
					t.Fatalf("tuple projection: %+v, %v", current, err)
				}
				removed, err := removeUninstallEntry(adapter, entry.Name, func(actual *clients.MCPEntry) bool {
					return isHubOwnedEntry(actual, entry.Name, entry.RelayDaemon, "")
				})
				if tc.before != "" {
					got, readErr := os.ReadFile(adapter.ConfigPath())
					if removed || err == nil || readErr != nil || string(got) != testBytes {
						t.Fatalf("foreign %s: removed=%v err=%v read=%v file=%s", tc.after, removed, err, readErr, got)
					}
					continue
				}
				if !removed || err != nil {
					t.Fatalf("unchanged emitted entry was refused: %v, %v", removed, err)
				}
				if live, err := adapter.GetEntry(entry.Name); err != nil || live != nil {
					t.Fatalf("target survived: %v, %v", live, err)
				}
			}
		})
	}
}
