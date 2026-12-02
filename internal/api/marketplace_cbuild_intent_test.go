package api

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"mcp-local-hub/internal/config"
)

func TestCBuildMarketplaceDraftPreservesDaemonIntent(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(SetTestCanonicalMcphubPath(exe))
	for _, version := range []string{"v2", "v3"} {
		t.Run(version, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join("..", "..", "marketplace", version, "catalog.json"))
			if err != nil {
				t.Fatal(err)
			}
			cat, err := ParseMarketplaceCatalog(raw)
			if err != nil {
				t.Fatal(err)
			}
			var entry *MarketplaceEntry
			for i := range cat.Entries {
				if cat.Entries[i].ID == "mcp-cbuild" {
					if entry != nil {
						t.Fatal("duplicate entry")
					}
					entry = &cat.Entries[i]
				}
			}
			if entry == nil {
				t.Fatal("missing entry")
			}
			draft, warnings, err := GenerateDraftManifest(entry, GenerateOpts{})
			if err != nil || len(warnings) != 0 {
				t.Fatalf("generate: %v %v", err, warnings)
			}
			if !strings.Contains(draft, "port: 0") {
				t.Fatal("draft unexpectedly selected a port")
			}
			draft = strings.Replace(draft, "port: 0", "port: 9311", 1)
			m, err := config.ParseManifest(strings.NewReader(draft))
			if err != nil {
				t.Fatal(err)
			}
			if m.Transport != config.TransportStdioBridge || m.Command != "mcphub" || !slices.Equal(m.BaseArgs, []string{"cbuild"}) || m.Availability != config.AvailabilityDisabledUntilProbe || m.InstallProbe == nil || !slices.Equal(m.InstallProbe.Binaries, []string{"mcphub", "cmake"}) {
				t.Fatal("wrong transport, launcher, or prerequisites")
			}
			plan, err := BuildPlan(m, "")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := supervisorDaemonsFromPlan(m, plan, ""); err == nil {
				t.Fatal("accepted plan without exact manifest hash")
			}
			hash := ManifestHashContent([]byte(draft))
			bindPlanSupervisorIntentManifestHash(plan, hash)
			rows, err := supervisorDaemonsFromPlan(m, plan, "")
			if err != nil || len(rows) != 1 {
				t.Fatalf("plan: rows=%d err=%v", len(rows), err)
			}
			got := rows[0]
			if got.Command != exe || got.WorkingDir != filepath.Dir(exe) || got.Port != 9311 || got.ManifestHash != hash || !slices.Equal(got.Args, []string{"daemon", "--server", "mcp-cbuild", "--daemon", m.Daemons[0].Name}) {
				t.Fatal("descriptor diverged from selected executable, daemon, or manifest")
			}
			t.Log("unbound rejected; bound stdio route descriptor preserves runtime image, port, and exact manifest hash")
		})
	}
}
