package gui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"mcp-local-hub/internal/api"
)

// TestMarketplaceInstall_InertEntryBlockedBeforeDispatch is the per-path D-3
// regression for the marketplace one-click install handler (Tier-0 catalog
// findings, finding 1). An inert (availability=watch / disabled-until-probe)
// catalog entry whose install-probe has NOT passed must be refused by the shared
// availability admission gate (api.AvailabilityAdmissionEntry) immediately after
// LoadEntry and BEFORE either dispatch path runs — the direct path writes client
// configs without ever reaching the manifest AdmissionCheck, so without this gate
// it would bypass D-3 entirely. The probe binary is a definitely-absent name so
// it cannot pass on any host. Asserts BOTH modes are blocked and that no
// downstream seam (direct writer / installer) was reached.
func TestMarketplaceInstall_InertEntryBlockedBeforeDispatch(t *testing.T) {
	inertProbe := &api.CatalogAvailabilityProbe{Binaries: []string{"definitely-not-on-path-xyz"}}

	t.Run("direct", func(t *testing.T) {
		entry := &api.MarketplaceEntry{
			ID:           "inert-http",
			Name:         "Inert HTTP",
			Transport:    "http",
			URL:          "https://example.com/mcp",
			Availability: "watch",
			InstallProbe: inertProbe,
		}
		loader := &fakeMarketplaceEntryLoader{entry: entry, found: true}
		writer := &fakeDirectClientWriter{updated: []string{"claude-code"}}
		s := newMarketplaceInstallTestServer(loader, &fakeGlobalPortPicker{}, &fakeServerNamePresence{}, writer, &fakeManifestCreator{}, &fakeInstaller{})

		rec := postInstall(t, s, `{"id":"inert-http","mode":"direct","clients":["claude-code"]}`, "same-origin")
		// 412 Precondition Failed (NOT 409) — the host-probe precondition is unmet.
		// 409 is the NAME_CONFLICT status the frontend branches on by HTTP code, so
		// the probe-pending gate uses a distinct status to avoid misrouting.
		if rec.Code != http.StatusPreconditionFailed {
			t.Fatalf("status = %d, want 412 (inert entry blocked), body=%q", rec.Code, rec.Body.String())
		}
		if writer.called {
			t.Fatalf("direct client writer was reached for an inert entry — D-3 gate bypassed")
		}
		var body struct {
			Code string `json:"code"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		if body.Code != "AVAILABILITY_PROBE_PENDING" {
			t.Errorf("code = %q, want AVAILABILITY_PROBE_PENDING; body=%q", body.Code, rec.Body.String())
		}
	})

	t.Run("hub", func(t *testing.T) {
		entry := &api.MarketplaceEntry{
			ID:           "inert-stdio",
			Name:         "Inert Stdio",
			Transport:    "stdio",
			Command:      "npx",
			Args:         []string{"-y", "@example/inert"},
			Availability: "disabled-until-probe",
			InstallProbe: inertProbe,
		}
		loader := &fakeMarketplaceEntryLoader{entry: entry, found: true}
		creator := &fakeManifestCreator{}
		installer := &fakeInstaller{}
		s := newMarketplaceInstallTestServer(loader, &fakeGlobalPortPicker{port: 9207}, &fakeServerNamePresence{}, &fakeDirectClientWriter{}, creator, installer)

		rec := postInstall(t, s, `{"id":"inert-stdio","mode":"hub"}`, "same-origin")
		// 412 Precondition Failed (NOT 409) — see the direct subtest rationale.
		if rec.Code != http.StatusPreconditionFailed {
			t.Fatalf("status = %d, want 412 (inert entry blocked), body=%q", rec.Code, rec.Body.String())
		}
		if creator.name != "" {
			t.Fatalf("ManifestCreate was reached for an inert entry (name=%q) — D-3 gate bypassed", creator.name)
		}
		if installer.called {
			t.Fatalf("Install was reached for an inert entry — D-3 gate bypassed")
		}
	})
}

type cancelAfterMarketplaceCatalogLoad struct {
	*fakeMarketplaceEntryLoader
	cancel context.CancelFunc
}

func (l cancelAfterMarketplaceCatalogLoad) LoadEntry(ctx context.Context, id string) (*api.MarketplaceEntry, bool, error) {
	entry, found, err := l.fakeMarketplaceEntryLoader.LoadEntry(ctx, id)
	l.cancel()
	return entry, found, err
}

func TestMarketplaceInstall_CanceledCatalogResultDoesNotPrepareOrDispatch(t *testing.T) {
	cases := []struct {
		mode    string
		entry   *api.MarketplaceEntry
		loadErr error
	}{
		{"direct", &api.MarketplaceEntry{
			ID:           "pending",
			Name:         "Pending",
			Transport:    "http",
			URL:          "https://example.com/mcp",
			Availability: "watch",
			InstallProbe: &api.CatalogAvailabilityProbe{Files: []string{filepath.Join(t.TempDir(), "missing.marker")}},
		}, nil},
		{"direct", &api.MarketplaceEntry{ID: "direct", Name: "Direct", Transport: "http", URL: "https://example.com/mcp"}, nil},
		{"hub", stdioEntry("hub"), nil},
		{"hub", stdioEntry("catalog-error"), errors.New("fixture catalog failure")},
		{"hub", stdioEntry("catalog-canceled"), context.Canceled},
	}
	for _, tc := range cases {
		t.Run(tc.entry.ID, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			loader := &fakeMarketplaceEntryLoader{entry: tc.entry, found: tc.loadErr == nil, err: tc.loadErr}
			writer := &fakeDirectClientWriter{updated: []string{"claude-code"}}
			presence := &fakeServerNamePresence{}
			creator := &fakeManifestCreator{}
			installer := &fakeInstaller{}
			s := newMarketplaceInstallTestServer(loader, &fakeGlobalPortPicker{port: 9207}, presence, writer, creator, installer)
			s.marketplaceInstallLoader = cancelAfterMarketplaceCatalogLoad{fakeMarketplaceEntryLoader: loader, cancel: cancel}

			body, err := json.Marshal(marketplaceInstallRequest{ID: tc.entry.ID, Mode: tc.mode, Clients: []string{"claude-code"}})
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/marketplace/install", bytes.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Sec-Fetch-Site", "same-origin")
			rec := httptest.NewRecorder()
			s.mux.ServeHTTP(rec, req)

			if !loader.called || ctx.Err() != context.Canceled {
				t.Fatal("catalog loader did not cancel the request before returning the entry")
			}
			if tc.loadErr != nil {
				if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "CATALOG_UNAVAILABLE") {
					t.Errorf("canceled request lost the catalog error: status=%d body=%q", rec.Code, rec.Body.String())
				}
			} else if rec.Code != http.StatusOK || rec.Body.Len() != 0 {
				t.Errorf("canceled catalog result wrote a response: status=%d body=%q", rec.Code, rec.Body.String())
			}
			if writer.called || presence.seenName != "" || creator.name != "" || installer.called {
				t.Error("canceled request reached install dispatch")
			}
		})
	}
}

// TestMarketplaceInstall_AbsentAvailabilityFieldsByteIdentical confirms the
// additive guarantee: an entry with NO availability / install_probe (every
// current catalog row) passes the new gate untouched and reaches the same
// downstream dispatch it did before Tier-0. The direct-http happy path must
// still 200 and reach the client writer.
func TestMarketplaceInstall_AbsentAvailabilityFieldsByteIdentical(t *testing.T) {
	entry := &api.MarketplaceEntry{
		ID:        "qt-docs",
		Name:      "Qt Docs",
		Transport: "http",
		URL:       "https://example.com/qt-docs/mcp",
		// No Availability / InstallProbe — absent == ready.
	}
	loader := &fakeMarketplaceEntryLoader{entry: entry, found: true}
	writer := &fakeDirectClientWriter{updated: []string{"claude-code"}}
	s := newMarketplaceInstallTestServer(loader, &fakeGlobalPortPicker{}, &fakeServerNamePresence{}, writer, &fakeManifestCreator{}, &fakeInstaller{})

	rec := postInstall(t, s, `{"id":"qt-docs","mode":"direct","clients":["claude-code"]}`, "same-origin")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (absent fields == ready, byte-identical), body=%q", rec.Code, rec.Body.String())
	}
	if !writer.called {
		t.Fatalf("direct client writer not reached for a ready entry — gate over-blocked")
	}
}
