package install

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/api/apitest"
	"mcp-local-hub/internal/api/daemon_env_overlay"
	"mcp-local-hub/internal/config"
)

func TestMarketplaceCompositionConsumesPublishedRevisionAndSeedsOverlay(t *testing.T) {
	const name = "overlay-composition-fixture"
	const binary = "mcphub-overlay-fixture-tool"
	root := apitest.HardenedTempDir(t)
	home := t.TempDir()
	for _, key := range []string{"HOME", "USERPROFILE", "ProgramFiles", "APPDATA", "LOCALAPPDATA"} {
		t.Setenv(key, home)
	}
	t.Cleanup(api.SetDaemonStateRootForTest(root))
	binDir := filepath.Join(home, ".cargo", "bin")
	if err := os.MkdirAll(binDir, 0700); err != nil {
		t.Fatal(err)
	}
	executable := binary
	if runtime.GOOS == "windows" {
		executable += ".exe"
	}
	if err := os.WriteFile(filepath.Join(binDir, executable), []byte("synthetic discovery candidate"), 0700); err != nil {
		t.Fatal(err)
	}

	a := api.NewAPI()
	var published string
	applied := 0
	result, err := marketplace(context.Background(), a, api.MarketplaceInstallRequest{
		ID: name, Mode: "hub", GUIPort: 9136,
	}, api.MarketplaceInstallHooks{
		LoadEntry: func(context.Context, string) (*api.MarketplaceEntry, bool, error) {
			return &api.MarketplaceEntry{ID: name, Name: "Fixture", Transport: "stdio", Command: binary}, true, nil
		},
		ServerExists:   func(string) (bool, error) { return false, nil },
		PickGlobalPort: func(int) (int, error) { return 9207, nil },
		CreateManifest: func(_ string, yaml string) (string, error) {
			published = api.ManifestHashContent([]byte(yaml))
			return published, nil
		},
	}, func(ctx context.Context, handle *api.API, opts api.InstallOpts) (api.CommandSettlementV1, error) {
		applied++
		if handle != a || opts.Server != name || opts.ExpectedManifestHash != published || published == "" ||
			opts.GUIPort != 9136 || opts.SeedOverlay == nil {
			t.Fatalf("composed install lost its owner, published revision, routing port, or seeder: %+v", opts)
		}
		// The mutation fixture enters the existing post-commit hook without
		// starting a daemon or writing any client configuration.
		if err := opts.SeedOverlay(ctx, &config.ServerManifest{
			Name: name, Kind: config.KindGlobal, Transport: config.TransportStdioBridge,
			Command: binary, RequiredBinaries: []string{binary},
		}, opts.DaemonFilter); err != nil {
			return api.CommandSettlementV1{}, err
		}
		return api.CommandSettlementV1{CommitState: "settled"}, nil
	})
	if err != nil || result.ManifestHash != published || result.Settlement.CommitState != "settled" || applied != 1 {
		t.Fatalf("result=%+v err=%v attempts=%d", result, err, applied)
	}
	overlay, err := daemon_env_overlay.Load(filepath.Join(root, "daemon-env-overrides.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	key := daemon_env_overlay.NormalizeOverlayKey("mcp-local-hub-" + name + "-default")
	row := overlay.Daemons[key]
	if want := binDir + string(os.PathListSeparator) + "${parent_path}"; row.Source != "auto-discovery" || row.Env["PATH"] != want {
		t.Fatalf("overlay row=%+v, want auto-discovery PATH %q", row, want)
	}
}
