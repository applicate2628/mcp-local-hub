package api

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"mcp-local-hub/internal/clients"
)

func TestInstallMarketplaceCanceledCatalogResult(t *testing.T) {
	for _, tc := range []struct {
		name  string
		entry *MarketplaceEntry
	}{
		{"found", &MarketplaceEntry{
			ID:           "pending",
			Transport:    "http",
			Availability: "watch",
			InstallProbe: &CatalogAvailabilityProbe{Files: []string{filepath.Join(t.TempDir(), "missing.marker")}},
		}},
		{"missing", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			_, err := NewAPI().InstallMarketplace(ctx, MarketplaceInstallRequest{
				ID: "pending", Mode: "direct", Clients: []string{"claude-code"},
			}, MarketplaceInstallHooks{
				LoadEntry: func(context.Context, string) (*MarketplaceEntry, bool, error) {
					cancel()
					return tc.entry, tc.entry != nil, nil
				},
				LoadDocsOnly: func(context.Context, string) (*DocsOnlyEntry, bool, error) {
					t.Fatal("canceled catalog result reached docs-only lookup")
					return nil, false, nil
				},
				WriteDirect: func(*MarketplaceEntry, []string) ([]string, []MarketplaceDirectFailure) {
					t.Fatal("canceled catalog result reached direct install")
					return nil, nil
				},
			})
			if err != context.Canceled {
				t.Fatalf("InstallMarketplace error = %v, want context.Canceled", err)
			}
		})
	}
}

type directSettlementClient struct {
	clients.Client
	entries      map[string]clients.MCPEntry
	addErr       error
	applyOnError bool
}

func (c *directSettlementClient) AddEntry(entry clients.MCPEntry) error {
	if c.addErr != nil {
		if c.applyOnError {
			c.entries[entry.Name] = entry
		}
		return c.addErr
	}
	c.entries[entry.Name] = entry
	return nil
}

func TestInstallMarketplaceDirectAppliedReleaseRecordsUpdatedAndFailed(t *testing.T) {
	induced := errors.New("induced marketplace direct release failure")
	first := &directSettlementClient{entries: map[string]clients.MCPEntry{}, addErr: induced, applyOnError: true}
	second := &directSettlementClient{entries: map[string]clients.MCPEntry{}}
	writer := marketplaceDirectClientWriter{
		clients: map[string]clients.Client{"alpha": first, "beta": second},
		classifyClientMutation: func(err error) clients.ClientMutationSettlement {
			if err == induced {
				return clients.ClientMutationAppliedReleaseUnconfirmed
			}
			return clients.ClassifyClientMutation(err)
		},
	}

	result, err := NewAPI().InstallMarketplace(context.Background(), MarketplaceInstallRequest{
		ID: "remote", Mode: "direct", Clients: []string{"beta", "alpha"},
	}, MarketplaceInstallHooks{
		LoadEntry: func(context.Context, string) (*MarketplaceEntry, bool, error) {
			return &MarketplaceEntry{ID: "remote", Transport: "http", URL: "https://example.invalid/mcp"}, true, nil
		},
		WriteDirect: writer.WriteDirect,
	})
	if err != nil {
		t.Fatal(err)
	}
	updated, failed := result.ClientsUpdated, result.ClientsFailed
	if strings.Join(updated, ",") != "alpha,beta" {
		t.Fatalf("updated = %v, want alpha,beta", updated)
	}
	if len(failed) != 1 || failed[0].Client != "alpha" || !strings.Contains(failed[0].Error, "configuration applied; lock release unconfirmed") {
		t.Fatalf("failed = %+v", failed)
	}
	if first.entries["remote"].URL == "" || second.entries["remote"].URL == "" {
		t.Fatalf("actual writes not recorded: first=%+v second=%+v", first.entries, second.entries)
	}
}

func TestInstallMarketplaceHubUsesPublishedRevisionAndReturnsCommittedUnverified(t *testing.T) {
	const name = "fixture"
	stop := errors.New("fixture stops at readiness verification")
	var published string
	installed := 0
	result, err := NewAPI().InstallMarketplace(context.Background(), MarketplaceInstallRequest{
		ID: name, Mode: "hub", Port: 9207, GUIPort: 9134,
	}, MarketplaceInstallHooks{
		LoadEntry: func(context.Context, string) (*MarketplaceEntry, bool, error) {
			return &MarketplaceEntry{ID: name, Name: "Fixture", Transport: "stdio", Command: "echo"}, true, nil
		},
		ServerExists:   func(string) (bool, error) { return false, nil },
		PickGlobalPort: func(port int) (int, error) { return port, nil },
		CreateManifest: func(createdName, yaml string) (string, error) {
			if createdName != name || !strings.Contains(yaml, "port: 9207") {
				t.Fatalf("create received wrong draft: name=%q yaml=%q", createdName, yaml)
			}
			published = ManifestHashContent([]byte(yaml))
			return published, nil
		},
		Install: func(_ context.Context, installedName, hash string, guiPort int) (CommandSettlementV1, error) {
			installed++
			if installedName != name || hash != published || published == "" || guiPort != 9134 {
				t.Fatalf("install lost the publication identity: name=%q hash=%q port=%d", installedName, hash, guiPort)
			}
			return CommandSettlementV1{CommitState: CommandCommitStateCommittedUnverified}, stop
		},
	})
	if !errors.Is(err, stop) || result.PendingStage != "install" || result.ManifestHash != published ||
		result.Settlement.CommitState != CommandCommitStateCommittedUnverified || installed != 1 {
		t.Fatalf("result=%+v err=%v installs=%d", result, err, installed)
	}
}

func TestInstallMarketplaceHubRefusesMissingInstallPortBeforePublication(t *testing.T) {
	const name = "missing-install-port"
	createAttempted := false
	result, err := NewAPI().InstallMarketplace(context.Background(), MarketplaceInstallRequest{ID: name, Mode: "hub"}, MarketplaceInstallHooks{
		LoadEntry: func(context.Context, string) (*MarketplaceEntry, bool, error) {
			return &MarketplaceEntry{ID: name, Name: "Fixture", Transport: "stdio", Command: "echo"}, true, nil
		},
		ServerExists:   func(string) (bool, error) { return false, nil },
		PickGlobalPort: func(int) (int, error) { return 9207, nil },
		CreateManifest: func(string, string) (string, error) {
			createAttempted = true
			return "", errors.New("fixture stopped publication")
		},
	})
	if !errors.Is(err, ErrMarketplaceInstallPortRequired) || createAttempted || result.ManifestHash != "" {
		t.Fatalf("missing install port reached publication: attempted=%t result=%+v err=%v", createAttempted, result, err)
	}
}
