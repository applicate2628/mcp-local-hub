package api

import (
	"net/url"
	"reflect"
	"strings"
	"testing"

	"mcp-local-hub/internal/config"
)

func TestV2KiCadRecipeAndProvenanceAreConsistent(t *testing.T) {
	entry := v2CatalogByID(t)["kicad"]
	if entry == nil {
		t.Fatal("v2 catalog missing KiCad entry")
	}
	if entry.VendoredSource == nil {
		t.Fatal("KiCad row is missing vendored_source")
	}
	source := entry.VendoredSource
	if !gitSHA40.MatchString(source.PinnedRef) {
		t.Fatalf("KiCad pinned_ref %q is not a full lowercase git SHA", source.PinnedRef)
	}
	repoURL, err := url.Parse(source.Repo)
	if err != nil || repoURL.Scheme != "https" || repoURL.Host != "github.com" || repoURL.User != nil ||
		repoURL.RawQuery != "" || repoURL.Fragment != "" || strings.Count(strings.Trim(repoURL.Path, "/"), "/") != 1 {
		t.Fatalf("KiCad repository %q is not an HTTPS GitHub owner/repository URL (parse error: %v)", source.Repo, err)
	}
	if entry.Homepage != source.Repo {
		t.Fatalf("KiCad homepage %q does not match vendored repository %q", entry.Homepage, source.Repo)
	}
	wantReadmeURL := "https://raw.githubusercontent.com" + strings.TrimSuffix(repoURL.EscapedPath(), "/") + "/" + source.PinnedRef + "/README.md"
	if entry.ReadmeURL != wantReadmeURL {
		t.Fatalf("KiCad readme URL %q does not bind the repository and pinned ref; want %q", entry.ReadmeURL, wantReadmeURL)
	}
	if entry.License != "AGPL-3.0-only" {
		t.Fatalf("KiCad license = %q, want %q", entry.License, "AGPL-3.0-only")
	}
	const packageName = "kicad-mcp-pro"
	if entry.Command != "uvx" || len(entry.Args) != 3 || entry.Args[0] != "--from" || entry.Args[2] != packageName {
		t.Fatalf("KiCad package launch shape is invalid: command=%q args=%q", entry.Command, entry.Args)
	}
	const specPrefix = packageName + "=="
	if !strings.HasPrefix(entry.Args[1], specPrefix) {
		t.Fatalf("KiCad package spec %q must pin an exact %s version", entry.Args[1], packageName)
	}
	version := strings.TrimPrefix(entry.Args[1], specPrefix)
	if version == "" || version != strings.TrimSpace(version) || strings.ContainsAny(version, "<>!~=,*;") {
		t.Fatalf("KiCad package spec %q has no valid exact version", entry.Args[1])
	}
	wantEnv := map[string]string{
		"KICAD_MCP_PROFILE":           "default",
		"KICAD_MCP_OPERATING_MODE":    "readonly",
		"KICAD_MCP_TELEMETRY_ENABLED": "false",
		"OTEL_EXPORTER_OTLP_ENDPOINT": "",
	}
	if !reflect.DeepEqual(entry.Env, wantEnv) {
		t.Fatalf("KiCad safe launch environment = %#v, want %#v", entry.Env, wantEnv)
	}
	launch := strings.Join(append([]string{entry.Command}, entry.Args...), " ")
	if source.InstallCmd != launch || source.RunCmd != launch || source.LicenseStatus != "confirmed" {
		t.Fatalf("KiCad vendored source recipe/provenance = %#v, want launch %q and confirmed license", source, launch)
	}

	draft, _, err := GenerateDraftManifest(entry, GenerateOpts{WorkspaceFolder: t.TempDir()})
	if err != nil {
		t.Fatalf("generate KiCad manifest: %v", err)
	}
	ready := strings.Replace(draft, "port: 0", "port: 9311", 1)
	manifest, err := config.ParseManifest(strings.NewReader(ready))
	if err != nil {
		t.Fatalf("generated KiCad manifest failed validation: %v\n---\n%s", err, ready)
	}
	if manifest.Command != entry.Command || !reflect.DeepEqual(manifest.BaseArgs, entry.Args) || !reflect.DeepEqual(manifest.Env, wantEnv) {
		t.Fatalf("generated KiCad launch = command %q args %q env %#v, want command %q args %q env %#v", manifest.Command, manifest.BaseArgs, manifest.Env, entry.Command, entry.Args, wantEnv)
	}
	if manifest.VendoredSource == nil || manifest.VendoredSource.Repo != source.Repo ||
		manifest.VendoredSource.PinnedRef != source.PinnedRef || manifest.VendoredSource.InstallCmd != source.InstallCmd ||
		manifest.VendoredSource.RunCmd != source.RunCmd || manifest.VendoredSource.LicenseStatus != source.LicenseStatus {
		t.Fatalf("generated KiCad source provenance = %#v, want catalog source %#v", manifest.VendoredSource, source)
	}
}
