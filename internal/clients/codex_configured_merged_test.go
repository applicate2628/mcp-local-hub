package clients

import (
	"encoding/json"
	"maps"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"
)

type configuredContributorFixture struct {
	projectPath           string
	before, after         codexConfiguredContext
	merged, origins       map[string]any
	user, project, system map[string]any
	layers                []map[string]any
}

func newConfiguredContributorFixture(t *testing.T, projectEntry map[string]any) *configuredContributorFixture {
	t.Helper()
	root := t.TempDir()
	globalPath := filepath.Join(root, "home", ".codex", "config.toml")
	projectPath := filepath.Join(root, "project", ".codex", "config.toml")
	systemPath := filepath.Join(root, "system", "OpenAI", "Codex", "config.toml")
	globalEntry := map[string]any{
		"command": "synthetic-user", "args": []any{"global-one", "global-two"},
		"enabled": true, "startup_timeout_sec": 17.0,
	}
	merged := maps.Clone(globalEntry)
	maps.Copy(merged, projectEntry)
	user := map[string]any{"name": map[string]any{"type": "user", "file": globalPath, "profile": nil}, "version": "user-v1"}
	project := map[string]any{"name": map[string]any{"type": "project", "dotCodexFolder": filepath.Dir(projectPath)}, "version": "project-v1"}
	system := map[string]any{"name": map[string]any{"type": "system", "file": systemPath}, "version": "system-v1"}
	before := codexConfiguredContext{
		globalEntry: globalEntry, projectEntry: projectEntry, systemConfigPath: systemPath, layerSHA: "captured",
		files: []codexConfiguredFile{
			{globalBinding: &codexConfiguredGlobalBinding{logicalPath: globalPath, referentPath: globalPath}},
			{layer: codexConfiguredLayer{PathSHA256: codexAttachmentSHA([]byte(CanonicalProjectKey(projectPath)))}},
			{layer: codexConfiguredLayer{PathSHA256: codexAttachmentSHA([]byte(CanonicalProjectKey(systemPath)))}},
		},
	}
	layers := []map[string]any{maps.Clone(project), maps.Clone(user), maps.Clone(system)}
	layers[0]["config"] = configuredContributorDocument(projectEntry)
	layers[1]["config"] = configuredContributorDocument(globalEntry)
	layers[2]["config"] = map[string]any{}
	origins := make(map[string]any)
	for key := range merged {
		winner := user
		if _, retained := projectEntry[key]; retained {
			winner = project
		}
		switch key {
		case "args":
			for i := range merged[key].([]any) {
				origins["mcp_servers.graphify.args."+strconv.Itoa(i)] = winner
			}
		default:
			origins["mcp_servers.graphify."+key] = winner
		}
	}
	merged["environment_id"] = "local"
	merged["tool_timeout_sec"] = nil
	return &configuredContributorFixture{
		projectPath: projectPath, before: before, after: before,
		merged: merged, origins: origins, user: user, project: project, system: system, layers: layers,
	}
}

func configuredContributorDocument(entry map[string]any) map[string]any {
	if entry == nil {
		return map[string]any{}
	}
	return map[string]any{"mcp_servers": map[string]any{"graphify": entry}}
}

func (f *configuredContributorFixture) wire(t *testing.T) []byte {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"id": 1, "result": map[string]any{
		"config": configuredContributorDocument(f.merged), "origins": f.origins, "layers": f.layers,
	}})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestCodexConfiguredMergedContributorProof(t *testing.T) {
	for _, tc := range []struct {
		name        string
		project     map[string]any
		command     string
		args        []string
		userEnabled bool
	}{
		{"inherited-enabled", nil, "synthetic-user", []string{"global-one", "global-two"}, true},
		{"inherited-disabled", nil, "synthetic-user", []string{"global-one", "global-two"}, false},
		{"project-overrides", map[string]any{"command": "synthetic-project", "args": []any{"local-one", "local-two"}, "enabled": false},
			"synthetic-project", []string{"local-one", "local-two"}, true},
		{"project-enables", map[string]any{"enabled": true}, "synthetic-user", []string{"global-one", "global-two"}, false},
		{"explicit-empty-args", map[string]any{"args": []any{}}, "synthetic-user", []string{}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newConfiguredContributorFixture(t, tc.project)
			f.before.globalEntry["enabled"] = tc.userEnabled
			if _, explicitlySet := tc.project["enabled"]; !explicitlySet {
				f.merged["enabled"] = tc.userEnabled
			}
			entry, layerSHA, err := decodeCodexConfiguredMergedContributors(f.wire(t), "graphify", f.projectPath, f.before, f.after)
			if err != nil || layerSHA == "" {
				t.Fatalf("proof refused: %v", err)
			}
			var command string
			var args []string
			if json.Unmarshal(entry["command"], &command) != nil || command != tc.command ||
				json.Unmarshal(entry["args"], &args) != nil || !reflect.DeepEqual(args, tc.args) ||
				string(entry["startup_timeout_sec"]) != "17" || !codexConfiguredWireEqual(entry["enabled"], f.merged["enabled"]) {
				t.Fatalf("selected declaration differs: %s %v", command, args)
			}
		})
	}
}

func TestCodexConfiguredMergedRejectsUnprovenContributors(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*configuredContributorFixture)
	}{
		{"merged-command-changed", func(f *configuredContributorFixture) { f.merged["command"] = "other" }},
		{"merged-argument-reordered", func(f *configuredContributorFixture) { f.merged["args"] = []any{"second", "first"} }},
		{"missing-argument-origin", func(f *configuredContributorFixture) { delete(f.origins, "mcp_servers.graphify.args.1") }},
		{"aggregate-cannot-replace-index", func(f *configuredContributorFixture) {
			delete(f.origins, "mcp_servers.graphify.args.1")
			f.origins["mcp_servers.graphify.args"] = f.project
		}},
		{"argument-origin-index-out-of-range", func(f *configuredContributorFixture) { f.origins["mcp_servers.graphify.args.2"] = f.project }},
		{"argument-index-alias-conflict", func(f *configuredContributorFixture) { f.origins["mcp_servers.graphify.args[0]"] = f.project }},
		{"argument-origin-user-instead-of-project", func(f *configuredContributorFixture) { f.origins["mcp_servers.graphify.args.0"] = f.user }},
		{"same-enabled-value-wrong-origin", func(f *configuredContributorFixture) { f.origins["mcp_servers.graphify.enabled"] = f.user }},
		{"timeout-origin-project-instead-of-user", func(f *configuredContributorFixture) {
			f.origins["mcp_servers.graphify.startup_timeout_sec"] = f.project
		}},
		{"neutral-environment-has-origin", func(f *configuredContributorFixture) { f.origins["mcp_servers.graphify.environment_id"] = f.user }},
		{"neutral-timeout-has-origin", func(f *configuredContributorFixture) { f.origins["mcp_servers.graphify.tool_timeout_sec"] = f.user }},
		{"unknown-environment", func(f *configuredContributorFixture) { f.merged["environment_id"] = "other" }},
		{"unknown-timeout-default", func(f *configuredContributorFixture) { f.merged["tool_timeout_sec"] = 31.0 }},
		{"source-currentness-drift", func(f *configuredContributorFixture) { f.after.policySHA = "drift" }},
		{"layer-version-conflict", func(f *configuredContributorFixture) { f.layers[0]["version"] = "project-v2" }},
		{"layer-untrusted", func(f *configuredContributorFixture) { f.layers[0]["disabledReason"] = "synthetic refusal" }},
		{"unexpected-project-origin-field", func(f *configuredContributorFixture) { f.origins["mcp_servers.graphify.unknown"] = f.project }},
		{"system-origin-for-unrelated-key", func(f *configuredContributorFixture) { f.origins["unrelated"] = f.system }},
		{"system-layer-nonempty", func(f *configuredContributorFixture) { f.layers[2]["config"] = map[string]any{"profile": "synthetic"} }},
		{"system-layer-unknown-loader", func(f *configuredContributorFixture) { f.layers[2]["loader"] = "synthetic" }},
		{"system-file-not-observed-after", func(f *configuredContributorFixture) { f.after.systemConfigPath = "" }},
		{"system-layer-duplicate", func(f *configuredContributorFixture) { f.layers = append(f.layers, f.layers[2]) }},
		{"layer-unknown", func(f *configuredContributorFixture) {
			f.layers[2]["name"] = map[string]any{"type": "unknown"}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			project := map[string]any{"command": "synthetic-project", "args": []any{"first", "second"}, "enabled": true}
			f := newConfiguredContributorFixture(t, project)
			tc.change(f)
			entry, layerSHA, err := decodeCodexConfiguredMergedContributors(f.wire(t), "graphify", f.projectPath, f.before, f.after)
			if err == nil || entry != nil || layerSHA != "" {
				t.Fatal("unproven contributor received proof")
			}
		})
	}
}

func TestCodexConfiguredMergedObservedEnabledDefault(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*configuredContributorFixture)
		reject bool
	}{
		{name: "true-without-origin"},
		{name: "false-without-authored-value", change: func(f *configuredContributorFixture) { f.merged["enabled"] = false }, reject: true},
		{name: "null", change: func(f *configuredContributorFixture) { f.merged["enabled"] = nil }, reject: true},
		{name: "string-true", change: func(f *configuredContributorFixture) { f.merged["enabled"] = "true" }, reject: true},
		{name: "field-origin", change: func(f *configuredContributorFixture) {
			f.origins["mcp_servers.graphify.enabled"] = f.user
		}, reject: true},
		{name: "descendant-origin", change: func(f *configuredContributorFixture) {
			f.origins["mcp_servers.graphify.enabled.0"] = f.project
		}, reject: true},
		{name: "shadowed-contributor", change: func(f *configuredContributorFixture) {
			f.before.globalEntry["enabled"] = false
		}, reject: true},
		{name: "uncaptured-contributor-in-reported-layer", change: func(f *configuredContributorFixture) {
			reported := maps.Clone(f.before.globalEntry)
			reported["enabled"] = true
			f.layers[1]["config"] = configuredContributorDocument(reported)
		}, reject: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newConfiguredContributorFixture(t, map[string]any{"command": "synthetic-project"})
			delete(f.before.globalEntry, "enabled")
			delete(f.origins, "mcp_servers.graphify.enabled")
			if tc.change != nil {
				tc.change(f)
			}
			entry, layerSHA, err := decodeCodexConfiguredMergedContributors(f.wire(t), "graphify", f.projectPath, f.before, f.after)
			if tc.reject {
				if err == nil || entry != nil || layerSHA != "" {
					t.Fatal("an unproved enabled value received source proof")
				}
				return
			}
			if err != nil || layerSHA == "" || string(entry["enabled"]) != "true" {
				t.Fatalf("native default did not retain its proof: %q, %v", entry["enabled"], err)
			}
			configured, err := decodeCodexConfiguredMergedStdio(entry, "graphify")
			if err != nil || !configured.enabled {
				t.Fatalf("native true was lost from the configured observation: %v", err)
			}
		})
	}
}

func TestCodexConfiguredMergedObservedEmptyArgsDefault(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*configuredContributorFixture)
		reject bool
	}{
		{name: "empty-without-origin"},
		{name: "absent-observation", change: func(f *configuredContributorFixture) { delete(f.merged, "args") }},
		{name: "null", change: func(f *configuredContributorFixture) { f.merged["args"] = nil }, reject: true},
		{name: "nonempty", change: func(f *configuredContributorFixture) { f.merged["args"] = []string{"native-only"} }, reject: true},
		{name: "attributed-empty", change: func(f *configuredContributorFixture) {
			f.origins["mcp_servers.graphify.args"] = f.user
		}, reject: true},
		{name: "attributed-index", change: func(f *configuredContributorFixture) {
			f.origins["mcp_servers.graphify.args[0]"] = f.project
		}, reject: true},
		{name: "shadowed-args", change: func(f *configuredContributorFixture) {
			f.before.globalEntry["args"] = []any{"authored"}
		}, reject: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newConfiguredContributorFixture(t, map[string]any{"command": "synthetic-project"})
			delete(f.before.globalEntry, "args")
			delete(f.origins, "mcp_servers.graphify.args.0")
			delete(f.origins, "mcp_servers.graphify.args.1")
			f.merged["args"] = []any{}
			if tc.change != nil {
				tc.change(f)
			}
			entry, layerSHA, err := decodeCodexConfiguredMergedContributors(f.wire(t), "graphify", f.projectPath, f.before, f.after)
			if tc.reject {
				if err == nil || entry != nil || layerSHA != "" {
					t.Fatal("unproved arguments received source proof")
				}
				return
			}
			if err != nil || layerSHA == "" {
				t.Fatalf("proof refused: %v", err)
			}
			if _, present := f.merged["args"]; present {
				if string(entry["args"]) != "[]" {
					t.Fatal("the observed empty args field was lost")
				}
			} else if _, present := entry["args"]; present {
				t.Fatal("an absent observation was materialized as empty args")
			}
		})
	}
}

func TestCodexConfiguredMergedComparesExactTimeoutValues(t *testing.T) {
	const authored = int64(9007199254740993)
	for _, tc := range []struct {
		name     string
		received json.Number
		reject   bool
	}{
		{"equal-integer", "9007199254740993", false},
		{"equal-decimal", "9007199254740993.0", false},
		{"equal-exponent", "9.007199254740993e15", false},
		{"different-integer", "9007199254740992", true},
		{"different-fraction", "9007199254740992.1", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newConfiguredContributorFixture(t, map[string]any{"command": "synthetic-project"})
			f.before.globalEntry["startup_timeout_sec"] = authored
			f.merged["startup_timeout_sec"] = tc.received
			entry, layerSHA, err := decodeCodexConfiguredMergedContributors(f.wire(t), "graphify", f.projectPath, f.before, f.after)
			if tc.reject {
				if err == nil || entry != nil || layerSHA != "" {
					t.Fatal("a different numeric value received source proof")
				}
			} else if err != nil || layerSHA == "" || string(entry["startup_timeout_sec"]) != string(tc.received) {
				t.Fatalf("an equivalent numeric value was refused or rewritten: %v", err)
			}
		})
	}
}
