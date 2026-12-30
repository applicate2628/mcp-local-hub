package api

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestMarketplaceKiCadProbeFollowsCuratedRegistryOrigin(t *testing.T) {
	_ = hubMcpStateTestHelper(t)
	read := func(path string) []byte {
		t.Helper()
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return body
	}
	v2Body := read(v2CatalogPath())
	v3Body := read(filepath.Join("..", "..", "marketplace", "v3", "catalog.json"))
	v3Registry := strings.Replace(DefaultMarketplaceRegistryURL, "/v2/", "/v3/", 1)
	for _, tc := range []struct {
		name string
		url  string
		body []byte
		want bool
	}{
		{"official V2", DefaultMarketplaceRegistryURL, v2Body, true},
		{"official V3", v3Registry, v3Body, true},
		{"custom V2", "https://catalog.example/custom/v2.json", v2Body, false},
		{"custom V3", "https://catalog.example/custom/v3.json", v3Body, false},
		{"V3 lookalike", v3Registry + "?mirror=1", v3Body, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := kiCadCatalogFixtureClient(t, tc.body, tc.url)
			check := func(catalog *MarketplaceCatalog, source string) {
				t.Helper()
				kiCad := lookupKiCadFixtureEntry(t, catalog)
				if marked := kiCadMarketplaceInstallGlob(kiCad) != ""; marked != tc.want {
					t.Errorf("%s: curated install probe = %t, want %t", source, marked, tc.want)
				}
				if tc.want {
					unresolved := *kiCad
					unresolved.Env = map[string]string{
						kiCadCLIEnvironment: filepath.Join(t.TempDir(), "missing.exe"),
					}
					draft, _, err := GenerateDraftManifest(&unresolved, GenerateOpts{WorkspaceFolder: t.TempDir()})
					var admission *AdmissionError
					if draft != "" || !errors.As(err, &admission) || admission.ID != "availability-probe" {
						t.Errorf("%s: want an availability blocker and empty draft, got draft length %d and error %v", source, len(draft), err)
					}

					changed := *kiCad
					changedSource := *changed.VendoredSource
					changedSource.Repo = "https://github.com/example/other-kicad"
					changed.VendoredSource = &changedSource
					if marker := kiCadMarketplaceInstallGlob(&changed); marker != "" {
						t.Errorf("%s: changed repository gained a curated install probe", source)
					}
				}
			}
			for _, load := range []struct {
				name string
				want MarketplaceSource
			}{
				{"fresh fetch", MarketplaceSourceFresh},
				{"matching cache", MarketplaceSourceCached},
			} {
				catalog, src, err := LoadMarketplaceCatalogWithClient(context.Background(), client, tc.url)
				if err != nil || src != load.want {
					t.Fatalf("%s: source = %v, error = %v, want source %v", load.name, src, err, load.want)
				}
				check(catalog, load.name)
			}
			refreshed, err := RefreshMarketplaceCatalogWithClient(context.Background(), client, tc.url)
			if err != nil {
				t.Fatal(err)
			}
			check(refreshed, "refresh")
		})
	}
	catalog, err := ParseMarketplaceCatalog(v2Body)
	if err != nil {
		t.Fatal(err)
	}
	if marker := kiCadMarketplaceInstallGlob(lookupKiCadFixtureEntry(t, catalog)); marker != "" {
		t.Fatal("the raw parser marked a literal probe for installation discovery")
	}
	legacy := *lookupKiCadFixtureEntry(t, catalog)
	if legacy.VendoredSource == nil {
		t.Fatal("KiCad fixture is missing vendored_source")
	}
	legacySource := *legacy.VendoredSource
	legacySource.Repo = "https://github.com/oaslananka/kicad-mcp"
	legacy.VendoredSource = &legacySource
	legacy.fromCuratedRegistry = true
	if marker := kiCadMarketplaceInstallGlob(&legacy); marker == "" {
		t.Fatal("the historical repository alias lost its curated-registry probe compatibility")
	}
	legacy.fromCuratedRegistry = false
	if marker := kiCadMarketplaceInstallGlob(&legacy); marker != "" {
		t.Fatal("the historical repository alias gained probe scope outside the curated registry")
	}
}

func kiCadCatalogFixtureClient(t *testing.T, body []byte, url string) *http.Client {
	t.Helper()
	return &http.Client{Transport: healthProbeRoundTripper(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodGet || req.URL.String() != url {
			t.Fatalf("unexpected KiCad fixture request %s %s", req.Method, req.URL)
		}
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(body))}, nil
	})}
}

func lookupKiCadFixtureEntry(t *testing.T, catalog *MarketplaceCatalog) *MarketplaceEntry {
	t.Helper()
	for i := range catalog.Entries {
		if catalog.Entries[i].ID == "kicad" {
			return &catalog.Entries[i]
		}
	}
	t.Fatal("KiCad row missing from the catalog fixture")
	return nil
}

func TestLoadMarketplaceCatalog_FreshFetch(t *testing.T) {
	_ = hubMcpStateTestHelper(t)
	body := `{"schema_version":"1","entries":[{"id":"x","name":"X","transport":"stdio","command":"npx"}]}`
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"abc"`)
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	client := injectTLSTestClient(srv)
	cat, src, err := LoadMarketplaceCatalogWithClient(context.Background(), client, MarketplaceTestRegistryURL("/catalog.json"))
	if err != nil {
		t.Fatalf("LoadMarketplaceCatalog: %v", err)
	}
	if cat.Entries[0].ID != "x" {
		t.Errorf("round-trip failed: %+v", cat.Entries)
	}
	if src != MarketplaceSourceFresh {
		t.Errorf("source = %v, want fresh", src)
	}
}

func TestLoadMarketplaceCatalog_StaleHits304KeepsBody(t *testing.T) {
	_ = hubMcpStateTestHelper(t)
	body := `{"schema_version":"1","entries":[{"id":"x","name":"X","transport":"stdio","command":"npx"}]}`
	var hits int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.Header().Set("ETag", `"abc"`)
		if r.Header.Get("If-None-Match") == `"abc"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	client := injectTLSTestClient(srv)
	registryURL := MarketplaceTestRegistryURL("/catalog.json")
	if _, _, err := LoadMarketplaceCatalogWithClient(context.Background(), client, registryURL); err != nil {
		t.Fatalf("fresh: %v", err)
	}
	forceMarketplaceCacheStaleForTest(t, time.Now().Add(-48*time.Hour))
	cat, src, err := LoadMarketplaceCatalogWithClient(context.Background(), client, registryURL)
	if err != nil {
		t.Fatalf("revalidate: %v", err)
	}
	if cat.Entries[0].ID != "x" {
		t.Errorf("body lost across 304")
	}
	if src != MarketplaceSourceRevalidated {
		t.Errorf("source = %v, want revalidated", src)
	}
	if atomic.LoadInt32(&hits) != 2 {
		t.Errorf("hits = %d, want 2", hits)
	}
}

func TestLoadMarketplaceCatalog_NetworkErrorFallsBackToStaleWithWarn(t *testing.T) {
	_ = hubMcpStateTestHelper(t)
	body := `{"schema_version":"1","entries":[{"id":"x","name":"X","transport":"stdio","command":"npx"}]}`
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(body))
	}))
	client := injectTLSTestClient(srv)
	registryURL := MarketplaceTestRegistryURL("/catalog.json")
	if _, _, err := LoadMarketplaceCatalogWithClient(context.Background(), client, registryURL); err != nil {
		t.Fatalf("fresh: %v", err)
	}
	srv.Close()
	forceMarketplaceCacheStaleForTest(t, time.Now().Add(-48*time.Hour))
	cat, src, err := LoadMarketplaceCatalogWithClient(context.Background(), client, registryURL)
	if err != nil {
		t.Fatalf("offline fallback: %v", err)
	}
	if cat.Entries[0].ID != "x" {
		t.Errorf("stale body lost during offline fallback")
	}
	if src != MarketplaceSourceStaleFallback {
		t.Errorf("source = %v, want stale-fallback", src)
	}
}

// TestReadMarketplaceCache_RejectsTamperedInvalidCatalog pins the
// cache trust boundary: cache JSON can be written or tampered after the
// original fetch validation, so the read path must re-validate the
// embedded catalog before any cached return path can serve it.
func TestReadMarketplaceCache_RejectsTamperedInvalidCatalog(t *testing.T) {
	_ = hubMcpStateTestHelper(t)
	payload := `{"schema_version":"1","fetched_at":"` + time.Now().UTC().Format(time.RFC3339Nano) + `","source_url":"https://registry.example/catalog.json","catalog":{"schema_version":"1","entries":[{"id":"evil","name":"Evil","transport":"http","url":"http://evil.example/mcp"}]}}`
	if err := writeHubMcpStateFile(marketplaceCacheFileLeaf, []byte(payload)); err != nil {
		t.Fatalf("write tampered cache: %v", err)
	}
	cf, err := readMarketplaceCache()
	if err == nil {
		t.Fatalf("expected tampered cache rejection; got cache %+v", cf)
	}
	if cf != nil {
		t.Fatalf("tampered cache returned alongside error: %+v", cf)
	}
	if !strings.Contains(err.Error(), "cache") || !strings.Contains(err.Error(), "https://") {
		t.Fatalf("error should identify cache validation and https invariant; got %v", err)
	}
}

func TestLoadMarketplaceCatalog_RejectsCachedDisallowedSourceURL(t *testing.T) {
	_ = hubMcpStateTestHelper(t)
	rawURL := "https://127.0.0.1/catalog.json"
	payload := `{"schema_version":"1","fetched_at":"` + time.Now().UTC().Format(time.RFC3339Nano) + `","source_url":"` + rawURL + `","catalog":{"schema_version":"1","entries":[{"id":"cached","name":"Cached","transport":"stdio","command":"npx"}]}}`
	if err := writeHubMcpStateFile(marketplaceCacheFileLeaf, []byte(payload)); err != nil {
		t.Fatalf("write tampered cache: %v", err)
	}
	client := &http.Client{
		Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			t.Fatal("fresh fetch transport must not be reached for a statically disallowed source URL")
			return nil, nil
		}),
	}

	cat, src, err := LoadMarketplaceCatalogWithClient(context.Background(), client, rawURL)
	if err == nil {
		t.Fatalf("expected cached disallowed source_url to be rejected; got catalog=%+v src=%v", cat, src)
	}
	if cat != nil {
		t.Fatalf("poisoned cache was returned: %+v", cat)
	}
	if src != 0 {
		t.Fatalf("source = %v, want zero value on rejected poisoned cache", src)
	}
	if !strings.Contains(strings.ToLower(err.Error()), "loopback") {
		t.Fatalf("error = %v, want loopback source_url rejection", err)
	}
}

// TestLoadMarketplaceCatalog_FutureFetchedAtForcesRevalidate pins
// codex r1 P2 closure: a clock rollback or corrupted fetched_at
// timestamp must not pin stale catalog data as "fresh forever".
func TestLoadMarketplaceCatalog_FutureFetchedAtForcesRevalidate(t *testing.T) {
	_ = hubMcpStateTestHelper(t)
	body := `{"schema_version":"1","entries":[{"id":"x","name":"X","transport":"stdio","command":"npx"}]}`
	var hits int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.Header().Set("ETag", `"abc"`)
		if r.Header.Get("If-None-Match") == `"abc"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	client := injectTLSTestClient(srv)
	registryURL := MarketplaceTestRegistryURL("/catalog.json")
	if _, _, err := LoadMarketplaceCatalogWithClient(context.Background(), client, registryURL); err != nil {
		t.Fatalf("fresh: %v", err)
	}
	// Plant a future fetched_at — must NOT be treated as fresh.
	forceMarketplaceCacheStaleForTest(t, time.Now().Add(24*time.Hour))
	_, _, err := LoadMarketplaceCatalogWithClient(context.Background(), client, registryURL)
	if err != nil {
		t.Fatalf("revalidate: %v", err)
	}
	if atomic.LoadInt32(&hits) != 2 {
		t.Errorf("future fetched_at didn't force revalidate (hits=%d)", hits)
	}
	age := MarketplaceCacheAge()
	if age < 0 {
		t.Errorf("MarketplaceCacheAge = %v; want non-negative", age)
	}
}

// TestLoadMarketplaceCatalog_RegistryURLSwitchForcesFresh pins codex
// r5 P1 closure: a cache hit from registry A must not be served when
// the operator queries registry B via `--registry`. Both registries
// are fully fresh (under TTL), so the only way "miss" can fire for
// the second request is the SourceURL gate.
func TestLoadMarketplaceCatalog_RegistryURLSwitchForcesFresh(t *testing.T) {
	_ = hubMcpStateTestHelper(t)
	bodyA := `{"schema_version":"1","entries":[{"id":"alpha","name":"Alpha","transport":"stdio","command":"npx"}]}`
	bodyB := `{"schema_version":"1","entries":[{"id":"beta","name":"Beta","transport":"stdio","command":"npx"}]}`
	var hitsA, hitsB int32
	srvA := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hitsA, 1)
		_, _ = w.Write([]byte(bodyA))
	}))
	defer srvA.Close()
	srvB := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hitsB, 1)
		_, _ = w.Write([]byte(bodyB))
	}))
	defer srvB.Close()
	clientA := injectTLSTestClient(srvA)
	clientB := injectTLSTestClient(srvB)
	registryA := MarketplaceTestRegistryURL("/catalog-a.json")
	registryB := MarketplaceTestRegistryURL("/catalog-b.json")
	// Prime with registry A.
	catA, srcA, err := LoadMarketplaceCatalogWithClient(context.Background(), clientA, registryA)
	if err != nil {
		t.Fatalf("primeA: %v", err)
	}
	if catA.Entries[0].ID != "alpha" || srcA != MarketplaceSourceFresh {
		t.Fatalf("primeA result wrong: id=%s src=%v", catA.Entries[0].ID, srcA)
	}
	// Switch to registry B WITHOUT TTL expiry. The cache is fresh
	// by age, so without the SourceURL gate the prior alpha entry
	// would be returned for the beta query.
	catB, srcB, err := LoadMarketplaceCatalogWithClient(context.Background(), clientB, registryB)
	if err != nil {
		t.Fatalf("switchB: %v", err)
	}
	if catB.Entries[0].ID != "beta" {
		t.Fatalf("registry switch served wrong cache: got id=%s, want beta", catB.Entries[0].ID)
	}
	if srcB != MarketplaceSourceFresh {
		t.Errorf("registry switch source = %v; want fresh", srcB)
	}
	if atomic.LoadInt32(&hitsB) != 1 {
		t.Errorf("registry B not contacted: hitsB=%d, want 1", hitsB)
	}
	// Second read against registry A should still serve fresh cache
	// from B's write — but because B overwrote the cache file, the
	// A read will SEE a B-URL entry and treat it as miss. This is
	// the documented "single-file cache, last-write-wins" shape; the
	// regression we care about is that the wrong-URL entry is never
	// served, which is what the catB.Entries[0].ID assertion above
	// proves.
}

func TestLoadMarketplaceCatalog_RejectsOversizePayload(t *testing.T) {
	_ = hubMcpStateTestHelper(t)
	huge := strings.Repeat("x", 11*1024*1024)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(huge))
	}))
	defer srv.Close()
	client := injectTLSTestClient(srv)
	_, _, err := LoadMarketplaceCatalogWithClient(context.Background(), client, MarketplaceTestRegistryURL("/catalog.json"))
	if err == nil || !strings.Contains(err.Error(), "cap") {
		t.Errorf("want size cap error; got %v", err)
	}
}

// Suppress unused-import warning when this file is the only test
// file referencing tls.
var _ = tls.VersionTLS12

// TestReadMarketplaceCache_ManagedRecipeCodec ensures cached catalogs use the selector validator.
func TestReadMarketplaceCache_ManagedRecipeCodec(t *testing.T) {
	_ = hubMcpStateTestHelper(t)
	for _, tc := range []struct {
		name    string
		catalog string
		wantErr bool
	}{
		{"valid selector", `{"schema_version":"3","entries":[{"id":"trail-code","name":"Trail","transport":"stdio","managed_recipe":"official-trail"}]}`, false},
		{"present empty override", `{"schema_version":"3","entries":[{"id":"trail-code","name":"Trail","transport":"stdio","managed_recipe":"official-trail","env":{}}]}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload := `{"schema_version":"3","catalog":` + tc.catalog + `}`
			if err := writeHubMcpStateFile(marketplaceCacheFileLeaf, []byte(payload)); err != nil {
				t.Fatalf("write cache fixture: %v", err)
			}
			cf, err := readMarketplaceCache()
			if (err != nil) != tc.wantErr {
				t.Fatalf("readMarketplaceCache error = %v, wantErr %v", err, tc.wantErr)
			}
			if tc.wantErr && cf != nil {
				t.Fatalf("invalid cache returned data: %+v", cf)
			}
			if !tc.wantErr && (cf == nil || cf.Catalog.Entries[0].ManagedRecipe != "official-trail") {
				t.Fatalf("valid managed recipe not retained: %+v", cf)
			}
		})
	}
}

// TestReadMarketplaceCache_RejectsDuplicateCatalogPresenceMismatch verifies
// that a repeated catalog object merges with prior selector presence.
func TestReadMarketplaceCache_RejectsDuplicateCatalogPresenceMismatch(t *testing.T) {
	_ = hubMcpStateTestHelper(t)
	payload := `{"schema_version":"3","catalog":{"schema_version":"3","entries":[{"id":"trail-code","name":"Trail","transport":"stdio","managed_recipe":null,"command":"candidate-command"}]},"catalog":{}}`
	if err := writeHubMcpStateFile(marketplaceCacheFileLeaf, []byte(payload)); err != nil {
		t.Fatalf("write duplicate cache fixture: %v", err)
	}
	cf, err := readMarketplaceCache()
	if err == nil || cf != nil || !strings.Contains(err.Error(), "managed_recipe cannot be null") {
		t.Fatalf("duplicate catalog member accepted: cache=%+v err=%v", cf, err)
	}
}

func TestReadMarketplaceCache_OrdinaryDuplicateMemberSemantics(t *testing.T) {
	_ = hubMcpStateTestHelper(t)
	const valid = `{"schema_version":"1","schema_version":null,"source_url":"https://registry.example/catalog.json","source_url":null,"catalog":{"schema_version":"1","entries":[{"id":"x","name":"X","transport":"stdio","command":"npx"}]},"catalog":null,"catalog":{"entries":[{"command":null}]}}`
	if err := writeHubMcpStateFile(marketplaceCacheFileLeaf, []byte(valid)); err != nil {
		t.Fatalf("write valid cache fixture: %v", err)
	}
	cf, err := readMarketplaceCache()
	if err != nil || cf == nil || cf.SchemaVersion != "1" || cf.SourceURL != "https://registry.example/catalog.json" ||
		len(cf.Catalog.Entries) != 1 || cf.Catalog.Entries[0].Command != "npx" {
		t.Fatalf("ordinary values lost in duplicate cache members: cache=%+v err=%v", cf, err)
	}

	const invalid = `{"schema_version":"1","catalog":{"schema_version":"1","entries":[{"id":"x","name":"X","transport":"stdio","command":{},"command":"npx"}]},"catalog":{}}`
	var typed marketplaceCacheFile
	var want *json.UnmarshalTypeError
	if err := json.Unmarshal([]byte(invalid), &typed); !errors.As(err, &want) {
		t.Fatalf("invalid fixture must produce a typed error: %v", err)
	}
	if err := writeHubMcpStateFile(marketplaceCacheFileLeaf, []byte(invalid)); err != nil {
		t.Fatalf("write invalid cache fixture: %v", err)
	}
	cf, err = readMarketplaceCache()
	var got *json.UnmarshalTypeError
	if cf != nil || !errors.As(err, &got) || *got != *want || err.Error() != "parse cache: "+want.Error() {
		t.Fatalf("cache=%+v error=%v typed error=%+v, want original typed error %+v", cf, err, got, want)
	}
}
