//go:build windows

package api

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"mcp-local-hub/internal/config"
	"mcp-local-hub/internal/secrets"
)

func TestSerenaBuildEnvironmentWindowsExecutablePolicy(t *testing.T) {
	// Runtime and host settings must not broaden package preparation.
	t.Setenv("PATHEXT", ".BAT;.CMD")
	t.Setenv("GIT_CONFIG_COUNT", "2")
	t.Setenv("GIT_CONFIG_KEY_0", "core.longpaths")
	t.Setenv("GIT_CONFIG_VALUE_0", "false")
	t.Setenv("GIT_CONFIG_KEY_1", "core.pager")
	t.Setenv("GIT_CONFIG_VALUE_1", "false")
	t.Setenv("GIT_CONFIG_PARAMETERS", "'core.longpaths=false'")
	keys := SerenaBuildBootstrapDeclarationKeys()
	if !reflect.DeepEqual(keys, []string{"SYSTEMROOT", "WINDIR", "COMSPEC", "PATH"}) {
		t.Fatalf("caller bootstrap contract changed: %v", keys)
	}
	bootstrap := map[string]string{}
	for _, key := range keys {
		bootstrap[key] = os.Getenv(key)
		if bootstrap[key] == "" {
			t.Fatalf("required bootstrap input unavailable: %s", key)
		}
	}
	// The real native source qualifies this physical command directory; no
	// process, test publisher or synthetic source issuer is created.
	bootstrap["PATH"] = filepath.Dir(bootstrap["COMSPEC"])
	raw, err := NewAPI().CatalogManifestGet("serena")
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := config.ParseManifest(strings.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	var baselineSHA string
	for _, tc := range []struct {
		name         string
		declarations map[string]string
	}{
		{"ambient", nil},
		{"declared", map[string]string{"PATHEXT": ".BAT;.CMD"}},
		{"mixed-case-declared", map[string]string{"pAtHeXt": ".BAT;.CMD"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for key := range tc.declarations {
				if IsSerenaPreparationBuildDeclaration(key) {
					t.Fatalf("runtime extension declaration became a caller build input: %s", key)
				}
			}
			source, err := NewSerenaPreparationEnvironmentSource(ctx, manifest, secrets.NewResolver(nil, nil), tc.declarations, nil, bootstrap)
			if err != nil {
				t.Fatal(err)
			}
			projection, execution, err := BuildSerenaBuildEnvironmentProjection(ctx, source, DefaultSerenaPreparationPolicy())
			if err != nil {
				t.Fatal(err)
			}
			values := preparedSerenaEnvironmentMap(execution.values)
			if err := ValidatePreparedSerenaEnvironment(values); err != nil {
				t.Fatal("fixed subprocess policy conflicts with prepared environment", err)
			}
			identity, err := projection.SHA256()
			if err != nil {
				t.Fatal(err)
			}
			for key := range values {
				if strings.HasPrefix(key, "GIT_") && key != "GIT_CONFIG_COUNT" && key != "GIT_CONFIG_KEY_0" && key != "GIT_CONFIG_VALUE_0" {
					t.Fatalf("ambient Git setting entered package preparation: %s", key)
				}
			}
			if baselineSHA == "" {
				baselineSHA = identity
			} else if identity != baselineSHA {
				t.Fatal("runtime extension declarations changed package build identity")
			}
			for _, policy := range []struct{ key, value, rule, different string }{
				{"PATHEXT", ".EXE", "serena-windows-executable-rule-v1:pathext=.EXE", ".BAT;.CMD"},
				{"GIT_CONFIG_COUNT", "1", "serena-windows-git-config-rule-v1:count=1;key.0=core.longpaths;value.0=true", "2"},
				{"GIT_CONFIG_KEY_0", "core.longpaths", "serena-windows-git-config-rule-v1:count=1;key.0=core.longpaths;value.0=true", "core.pager"},
				{"GIT_CONFIG_VALUE_0", "true", "serena-windows-git-config-rule-v1:count=1;key.0=core.longpaths;value.0=true", "false"},
			} {
				if values[policy.key] != policy.value {
					t.Fatalf("package subprocess policy %s = %q, want %q", policy.key, values[policy.key], policy.value)
				}
				want := SerenaBuildEnvironmentEntryV1{
					Key: policy.key, ValueKind: "policy", SourceKind: "hub-policy",
					SourceRefSHA256: preparedSerenaHash([]byte(policy.rule)),
					ValueSHA256:     preparedSerenaHash([]byte(values[policy.key])),
				}
				entryIndex := -1
				for i, entry := range projection.Entries {
					if entry.Key == policy.key {
						if entryIndex >= 0 || entry != want {
							t.Fatalf("subprocess policy provenance differs: %+v", entry)
						}
						entryIndex = i
					}
				}
				if entryIndex < 0 {
					t.Fatalf("subprocess policy %s is absent from the build identity", policy.key)
				}
				// Each fixed field changes the existing identity codec. No native
				// authority is manufactured when comparing these value records.
				omitted := projection
				omitted.Entries = append([]SerenaBuildEnvironmentEntryV1(nil), projection.Entries[:entryIndex]...)
				omitted.Entries = append(omitted.Entries, projection.Entries[entryIndex+1:]...)
				oldIdentity, err := omitted.SHA256()
				if err != nil || oldIdentity == identity {
					t.Fatalf("omitted %s policy collided with current identity: %v", policy.key, err)
				}
				altered := projection
				altered.Entries = append([]SerenaBuildEnvironmentEntryV1(nil), projection.Entries...)
				altered.Entries[entryIndex].ValueSHA256 = preparedSerenaHash([]byte(policy.different))
				alteredIdentity, err := altered.SHA256()
				if err != nil || alteredIdentity == identity {
					t.Fatalf("different %s policy collided with current identity: %v", policy.key, err)
				}
			}
		})
	}
	for _, declarations := range []map[string]string{
		{"GIT_CONFIG_COUNT": "1"},
		{"git_config_key_0": "core.longpaths"},
		{"GIT_CONFIG_VALUE_0": "true"},
		{"GIT_CONFIG_COUNT": "1", "GIT_CONFIG_KEY_0": "core.longpaths", "GIT_CONFIG_VALUE_0": "true"},
		{"GIT_CONFIG_KEY_1": "core.pager"},
		{"GIT_CONFIG_PARAMETERS": "'core.longpaths=true'"},
	} {
		source, err := NewSerenaPreparationEnvironmentSource(ctx, manifest, secrets.NewResolver(nil, nil), declarations, nil, bootstrap)
		if err == nil {
			_, _, err = BuildSerenaBuildEnvironmentProjection(ctx, source, DefaultSerenaPreparationPolicy())
		}
		if err == nil || !strings.Contains(err.Error(), "SERENA_BUILD_INPUT_UNSUPPORTED") {
			t.Fatalf("manifest Git configuration was not refused: %v", err)
		}
	}
}

func TestSerenaBuildEnvironmentPythonPreference(t *testing.T) {
	bootstrap := map[string]string{}
	for _, key := range SerenaBuildBootstrapDeclarationKeys() {
		bootstrap[key] = os.Getenv(key)
		if bootstrap[key] == "" {
			t.Fatalf("required bootstrap input unavailable: %s", key)
		}
	}
	bootstrap["PATH"] = filepath.Dir(bootstrap["COMSPEC"])
	raw, err := NewAPI().CatalogManifestGet("serena")
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := config.ParseManifest(strings.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	project := func(declarations map[string]string) (SerenaBuildEnvironmentProjectionV1, SerenaPreparationEnvironment, error) {
		source, err := NewSerenaPreparationEnvironmentSource(ctx, manifest, secrets.NewResolver(nil, nil), declarations, nil, bootstrap)
		if err != nil {
			return SerenaBuildEnvironmentProjectionV1{}, SerenaPreparationEnvironment{}, err
		}
		return BuildSerenaBuildEnvironmentProjection(ctx, source, DefaultSerenaPreparationPolicy())
	}
	identities := map[string]string{}
	var baseline map[string]string
	for _, tc := range []struct {
		name, key, value string
	}{
		{"omitted", "", ""},
		{"managed", "UV_PYTHON_PREFERENCE", "managed"},
		{"only-managed", "UV_PYTHON_PREFERENCE", "only-managed"},
		{"system", "UV_PYTHON_PREFERENCE", "system"},
		{"only-system", "UV_PYTHON_PREFERENCE", "only-system"},
		{"mixed-case-key", "uV_pYtHoN_pReFeReNcE", "system"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			declarations := map[string]string{}
			if tc.key != "" {
				if !IsSerenaPreparationBuildDeclaration(tc.key) {
					t.Fatal("interpreter preference lost build classification")
				}
				declarations[tc.key] = tc.value
			}
			projection, execution, err := project(declarations)
			if err != nil {
				t.Fatal(err)
			}
			values := preparedSerenaEnvironmentMap(execution.values)
			if err := ValidatePreparedSerenaEnvironment(values); err != nil {
				t.Fatal(err)
			}
			got, present := values["UV_PYTHON_PREFERENCE"]
			if present != (tc.key != "") || got != tc.value {
				t.Fatalf("execution preference = %q, present=%t", got, present)
			}
			delete(values, "UV_PYTHON_PREFERENCE")
			if baseline == nil {
				baseline = values
			} else if !reflect.DeepEqual(values, baseline) {
				t.Fatal("interpreter preference changed unrelated build inputs")
			}
			entries := 0
			for _, entry := range projection.Entries {
				if entry.Key != "UV_PYTHON_PREFERENCE" {
					continue
				}
				entries++
				want := SerenaBuildEnvironmentEntryV1{
					Key: "UV_PYTHON_PREFERENCE", ValueKind: "enum", SourceKind: "literal",
					SourceRefSHA256: preparedSerenaHash([]byte("literal:UV_PYTHON_PREFERENCE")),
					ValueSHA256:     preparedSerenaHash([]byte(tc.value)),
				}
				if entry != want {
					t.Fatalf("preference provenance differs: %+v", entry)
				}
			}
			if (tc.key == "" && entries != 0) || (tc.key != "" && entries != 1) {
				t.Fatalf("preference projection entries = %d", entries)
			}
			identity, err := projection.SHA256()
			if err != nil {
				t.Fatal(err)
			}
			for value, known := range identities {
				if (value == tc.value) != (known == identity) {
					t.Fatal("omitted/different preference or key spelling lost canonical identity")
				}
			}
			identities[tc.value] = identity
		})
	}
	for _, value := range []string{"", "SYSTEM", "Only-System", " system", "system ", "automatic", "only_system"} {
		if _, _, err := project(map[string]string{"UV_PYTHON_PREFERENCE": value}); err == nil {
			t.Fatalf("invalid preference admitted: %q", value)
		}
	}
	if _, _, err := project(map[string]string{"UV_PYTHON_PREFERENCE": "system", "uv_python_preference": "system"}); err == nil {
		t.Fatal("case aliases admitted as distinct declarations")
	}
}
