package api

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"mcp-local-hub/internal/clients"
	"mcp-local-hub/internal/config"
)

// MarketplaceInstallRequest describes an explicit install. Generating a draft
// remains a separate, read-only operation.
type MarketplaceInstallRequest struct {
	ID, Mode, Name    string
	Port, GUIPort     int
	Clients           []string
	ProjectSourceRoot string `json:",omitempty"`
}

type MarketplaceDirectFailure struct {
	Client string `json:"client"`
	Error  string `json:"error"`
}

// MarketplaceInstallResult carries facts already acquired, including the
// published revision even if release or subsequent install failed.
type MarketplaceInstallResult struct {
	Mode, Name, ManifestHash, PendingStage, SuggestedName string
	Port                                                  int
	Warnings, ClientsUpdated                              []string
	ClientsFailed                                         []MarketplaceDirectFailure
	Settlement                                            CommandSettlementV1
	ProjectProviderPackage                                *ProjectProviderPackageResult `json:",omitempty"`
	// ProjectService reports the last verified definition stage for Trail.
	ProjectService *ProjectServicePlanInfo `json:",omitempty"`
}

type MarketplaceInstallFailure string

const (
	MarketplaceInvalid            MarketplaceInstallFailure = "invalid"
	MarketplaceCatalogUnavailable MarketplaceInstallFailure = "catalog_unavailable"
	MarketplaceDocsOnly           MarketplaceInstallFailure = "docs_only"
	MarketplaceEntryMissing       MarketplaceInstallFailure = "entry_missing"
	MarketplaceUnavailable        MarketplaceInstallFailure = "entry_unavailable"
	MarketplaceNameLookupFailed   MarketplaceInstallFailure = "name_lookup_failed"
	MarketplaceNameConflict       MarketplaceInstallFailure = "name_conflict"
	MarketplaceBadEntry           MarketplaceInstallFailure = "bad_entry"
	MarketplacePortUnavailable    MarketplaceInstallFailure = "port_unavailable"
	MarketplaceDraftFailed        MarketplaceInstallFailure = "draft_failed"
	MarketplaceRequiredSecret     MarketplaceInstallFailure = "required_secret"
	MarketplaceCreateFailed       MarketplaceInstallFailure = "create_failed"
	MarketplaceDirectTransport    MarketplaceInstallFailure = "direct_transport"
)

type MarketplaceInstallError struct {
	Kind  MarketplaceInstallFailure
	Cause error
}

func (e *MarketplaceInstallError) Error() string { return e.Cause.Error() }
func (e *MarketplaceInstallError) Unwrap() error { return e.Cause }

var ErrMarketplaceInstallPortRequired = errors.New("marketplace hub install requires a composed install command")

// MarketplaceInstallHooks lets callers compose the hub install command and
// substitute effectful dependencies. Other omitted hooks use the API defaults.
type MarketplaceInstallHooks struct {
	LoadEntry      func(context.Context, string) (*MarketplaceEntry, bool, error)
	LoadDocsOnly   func(context.Context, string) (*DocsOnlyEntry, bool, error)
	ServerExists   func(string) (bool, error)
	PickGlobalPort func(int) (int, error)
	// CreateManifest substitutes publication under the API's manifest lease.
	// It must not reacquire that lease. Nil uses canonical manifest storage.
	CreateManifest func(string, string) (string, error)
	Install        func(context.Context, string, string, int) (CommandSettlementV1, error)
	WriteDirect    func(*MarketplaceEntry, []string) ([]string, []MarketplaceDirectFailure)
	// ProviderComponents settles the qualified provider's required components
	// and returns a read-only recheck for the same owner and release. Both
	// calls must read their supplied observer within the call. The recheck
	// runs under the project-service leases and must not reacquire them.
	ProviderComponents func(context.Context, MarketplaceProviderComponentObserver) (MarketplaceProviderComponentCheck, error)
}

// InstallMarketplace runs the same admission, publication, and settlement
// sequence for graphical and non-graphical callers.
func (a *API) InstallMarketplace(ctx context.Context, req MarketplaceInstallRequest, hooks MarketplaceInstallHooks) (MarketplaceInstallResult, error) {
	id, mode := strings.TrimSpace(req.ID), strings.TrimSpace(req.Mode)
	if id == "" {
		return MarketplaceInstallResult{}, &MarketplaceInstallError{MarketplaceInvalid, errors.New("id required")}
	}
	if mode != "hub" && mode != "direct" {
		return MarketplaceInstallResult{}, &MarketplaceInstallError{MarketplaceInvalid, errors.New("mode must be \"hub\" or \"direct\"")}
	}
	if id == "trail" {
		if mode == "direct" {
			return MarketplaceInstallResult{}, &MarketplaceInstallError{MarketplaceDirectTransport, errors.New("Trail project provider requires hub mode")}
		}
		return a.installMarketplaceTrail(ctx, req, hooks.ProviderComponents)
	}
	if mode == "hub" && hooks.Install == nil {
		return MarketplaceInstallResult{}, ErrMarketplaceInstallPortRequired
	}
	if hooks.LoadEntry == nil {
		hooks.LoadEntry = (marketplaceInstallCatalog{}).LoadEntry
	}
	entry, found, err := hooks.LoadEntry(ctx, id)
	if err != nil {
		return MarketplaceInstallResult{}, &MarketplaceInstallError{MarketplaceCatalogUnavailable, err}
	}
	// A cached catalog lookup can succeed after cancellation.
	if err := ctx.Err(); err != nil {
		return MarketplaceInstallResult{}, err
	}
	if !found {
		if hooks.LoadDocsOnly == nil {
			hooks.LoadDocsOnly = (marketplaceInstallCatalog{}).LoadDocsOnly
		}
		docs, docsFound, err := hooks.LoadDocsOnly(ctx, id)
		if err != nil {
			return MarketplaceInstallResult{}, &MarketplaceInstallError{MarketplaceCatalogUnavailable, err}
		}
		if docsFound {
			pointer, err := DocsOnlyPointerText(docs)
			if err != nil {
				pointer = "This server is a manual-install pointer and cannot be installed through mcphub; see its homepage for setup steps."
			}
			return MarketplaceInstallResult{}, &MarketplaceInstallError{MarketplaceDocsOnly, errors.New(pointer)}
		}
		return MarketplaceInstallResult{}, &MarketplaceInstallError{MarketplaceEntryMissing, fmt.Errorf("marketplace entry %q not found", id)}
	}
	if entry == nil {
		return MarketplaceInstallResult{}, &MarketplaceInstallError{MarketplaceCatalogUnavailable, errors.New("catalog returned an empty entry")}
	}
	entry, err = PrepareMarketplaceEntryInstall(entry)
	if err != nil {
		return MarketplaceInstallResult{}, &MarketplaceInstallError{MarketplaceUnavailable, err}
	}
	if err := ctx.Err(); err != nil {
		return MarketplaceInstallResult{}, err
	}
	if mode == "direct" {
		return installMarketplaceDirect(req, entry, hooks.WriteDirect)
	}
	return a.installMarketplaceHub(ctx, req, entry, hooks)
}

func (a *API) installMarketplaceHub(ctx context.Context, req MarketplaceInstallRequest, entry *MarketplaceEntry, hooks MarketplaceInstallHooks) (MarketplaceInstallResult, error) {
	result := MarketplaceInstallResult{Mode: "hub", Name: strings.TrimSpace(req.Name)}
	if result.Name == "" {
		result.Name = entry.ID
	}
	if hooks.ServerExists == nil {
		hooks.ServerExists = a.marketplaceServerExists
	}
	exists, err := hooks.ServerExists(result.Name)
	if err != nil {
		return result, &MarketplaceInstallError{MarketplaceNameLookupFailed, err}
	}
	if exists {
		result.SuggestedName = result.Name + "-2"
		return result, &MarketplaceInstallError{MarketplaceNameConflict, errors.New("manifest name already exists")}
	}

	draft, warnings, err := GenerateDraftManifest(entry, GenerateOpts{})
	if err != nil {
		return result, &MarketplaceInstallError{MarketplaceBadEntry, err}
	}
	result.Warnings = warnings
	var manifest string
	if entry.Transport == "stdio" || entry.Transport == "native-http" {
		if hooks.PickGlobalPort == nil {
			hooks.PickGlobalPort = a.pickMarketplaceGlobalPort
		}
		result.Port, err = hooks.PickGlobalPort(req.Port)
		if err != nil {
			return result, &MarketplaceInstallError{MarketplacePortUnavailable, fmt.Errorf("resolve hub daemon port: %w", err)}
		}
		manifest, err = substituteDraftDaemonPort(draft, result.Name, result.Port)
	} else {
		manifest, err = rewriteDraftName(draft, result.Name)
	}
	if err != nil {
		return result, &MarketplaceInstallError{MarketplaceDraftFailed, err}
	}

	parsed, err := config.ParseManifest(strings.NewReader(manifest))
	if err != nil {
		return result, &MarketplaceInstallError{MarketplaceBadEntry, fmt.Errorf("resolved manifest is invalid: %w", err)}
	}
	if err := RequiredSecretAdmission(parsed); err != nil {
		return result, &MarketplaceInstallError{MarketplaceRequiredSecret, err}
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	result.ManifestHash, err = a.createMarketplaceInstallManifest(ctx, result.Name, manifest, hooks.CreateManifest)
	if err != nil {
		if err == ctx.Err() {
			return result, err
		}
		var created *ManifestCreatedError
		if errors.As(err, &created) {
			result.PendingStage = "manifest_release"
			return result, err
		}
		return result, &MarketplaceInstallError{MarketplaceCreateFailed, err}
	}
	if result.ManifestHash == "" {
		result.PendingStage = "install"
		return result, errors.New("manifest creation did not provide its published revision")
	}
	result.Settlement, err = hooks.Install(ctx, result.Name, result.ManifestHash, req.GUIPort)
	if err != nil {
		result.PendingStage = "install"
	}
	return result, err
}

func (a *API) createMarketplaceInstallManifest(ctx context.Context, name, manifest string, create func(string, string) (string, error)) (string, error) {
	admit := func() error {
		if err := admitInstallAttemptLeaseHeld(ctx, name, "", "", nil); err != nil {
			return err
		}
		return ctx.Err()
	}
	return a.manifestCreateWithAdmission(name, manifest, manifestMutationLeaseOwner{}, admit, create)
}

func installMarketplaceDirect(req MarketplaceInstallRequest, entry *MarketplaceEntry, write func(*MarketplaceEntry, []string) ([]string, []MarketplaceDirectFailure)) (MarketplaceInstallResult, error) {
	if entry.Transport != "http" {
		return MarketplaceInstallResult{}, &MarketplaceInstallError{MarketplaceDirectTransport,
			fmt.Errorf("direct-mode install supports http servers only (this entry is transport=%q) — use hub mode for daemon-backed servers", entry.Transport)}
	}
	targets := make([]string, 0, len(req.Clients))
	for _, client := range req.Clients {
		if client = strings.TrimSpace(client); client != "" {
			targets = append(targets, client)
		}
	}
	if len(targets) == 0 {
		return MarketplaceInstallResult{}, &MarketplaceInstallError{MarketplaceInvalid, errors.New("clients required for direct-mode install")}
	}
	if write == nil {
		write = (marketplaceDirectClientWriter{}).WriteDirect
	}
	updated, failed := write(entry, targets)
	return MarketplaceInstallResult{Mode: "direct", ClientsUpdated: updated, ClientsFailed: failed}, nil
}

// substituteDraftDaemonPort parses the stdio draft YAML, replaces the
// daemons[0].port (0 → the resolved hub-band port), optionally renames the
// top-level `name` to the operator-chosen final name, and re-marshals. The
// generator's leading `# ...` comment header is dropped — it was an operator
// reminder for the manual CLI flow; the one-click install path resolves those
// edits itself, so the persisted manifest is the clean resolved YAML.
func substituteDraftDaemonPort(draft, name string, port int) (string, error) {
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(draft), &doc); err != nil {
		return "", fmt.Errorf("parse draft manifest: %w", err)
	}
	doc["name"] = name
	daemonsRaw, ok := doc["daemons"].([]any)
	if !ok || len(daemonsRaw) == 0 {
		return "", fmt.Errorf("draft manifest has no daemons block to assign a port")
	}
	first, ok := daemonsRaw[0].(map[string]any)
	if !ok {
		return "", fmt.Errorf("draft manifest daemons[0] is not a mapping")
	}
	first["port"] = port
	out, err := yaml.Marshal(doc)
	if err != nil {
		return "", fmt.Errorf("re-marshal manifest: %w", err)
	}
	return string(out), nil
}

// rewriteDraftName parses a draft manifest YAML, sets its top-level `name` to
// the operator-chosen final name, and re-marshals. Used for the remote-http
// hub-install path (which has no daemons block to substitute): the generator
// defaults `name:` to the catalog id, but ManifestCreate's parseManifestForName
// gate rejects any YAML whose name differs from the requested storage name, so
// an explicit ?name override would otherwise be refused. The leading `# ...`
// comment header is dropped (same rationale as substituteDraftDaemonPort).
func rewriteDraftName(draft, name string) (string, error) {
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(draft), &doc); err != nil {
		return "", fmt.Errorf("parse draft manifest: %w", err)
	}
	doc["name"] = name
	out, err := yaml.Marshal(doc)
	if err != nil {
		return "", fmt.Errorf("re-marshal manifest: %w", err)
	}
	return string(out), nil
}

// sortedClientNames returns clientNames sorted so the direct-write order (and
// thus the response order) is deterministic across runs.
func sortedClientNames(clientNames []string) []string {
	out := append([]string(nil), clientNames...)
	sort.Strings(out)
	return out
}

// ---------------------------------------------------------------------------
// Production adapters
// ---------------------------------------------------------------------------

// marketplaceInstallCatalog loads the full catalog entry by id from the
// curated registry (the same LoadMarketplaceCatalog path GET
// /api/marketplace uses). A 24h-TTL cache hit returns immediately.
type marketplaceInstallCatalog struct{}

func (marketplaceInstallCatalog) LoadEntry(ctx context.Context, id string) (*MarketplaceEntry, bool, error) {
	cat, _, err := LoadMarketplaceCatalog(ctx, DefaultMarketplaceRegistryURL)
	if err != nil {
		return nil, false, err
	}
	for i := range cat.Entries {
		if cat.Entries[i].ID == id {
			e := cat.Entries[i]
			return &e, true, nil
		}
	}
	return nil, false, nil
}

// LoadDocsOnly resolves an id in the SEPARATE top-level docs_only[] array (S4).
// A docs_only row is a manual-install pointer never installed by the hub; this
// lets the install handler refuse a hand-crafted install of a pointer id with a
// clear DOCS_ONLY_NOT_INSTALLABLE instead of a misleading 404.
func (marketplaceInstallCatalog) LoadDocsOnly(ctx context.Context, id string) (*DocsOnlyEntry, bool, error) {
	cat, _, err := LoadMarketplaceCatalog(ctx, DefaultMarketplaceRegistryURL)
	if err != nil {
		return nil, false, err
	}
	for i := range cat.DocsOnly {
		if cat.DocsOnly[i].ID == id {
			d := cat.DocsOnly[i]
			return &d, true, nil
		}
	}
	return nil, false, nil
}

// pickMarketplaceGlobalPort honors an in-band requested port if no
// installed manifest claims it, or allocates the first free in-band port.
func (a *API) pickMarketplaceGlobalPort(requested int) (int, error) {
	taken, err := a.installedGlobalDaemonPorts()
	if err != nil {
		return 0, err
	}
	if requested != 0 {
		if !PortInGlobalDaemonBand(requested) {
			return 0, fmt.Errorf("requested port %d is outside the hub daemon band", requested)
		}
		if taken[requested] {
			return 0, fmt.Errorf("requested port %d is already used by an installed daemon", requested)
		}
		// An OS-level bind collision on the requested port is caught loud at
		// Install time (Install fails when the daemon cannot bind), so a
		// second probe here would only duplicate that check.
		return requested, nil
	}
	return AllocateSingleGlobalPort(taken)
}

// installedGlobalDaemonPorts scans every installed manifest's daemons[] and
// returns the set of ports they declare, so the allocator skips them. A
// manifest that fails to load/parse is skipped (best-effort) — a single
// malformed dev manifest must not block a one-click install.
func (a *API) installedGlobalDaemonPorts() (map[int]bool, error) {
	names, err := a.ManifestList()
	if err != nil {
		return nil, err
	}
	taken := map[int]bool{}
	for _, name := range names {
		raw, err := a.ManifestGet(name)
		if err != nil {
			continue
		}
		m, err := parseManifestPorts(raw)
		if err != nil {
			continue
		}
		for _, p := range m {
			if p > 0 {
				taken[p] = true
			}
		}
	}
	return taken, nil
}

// marketplaceServerExists checks both installed manifest sources via ManifestList.
func (a *API) marketplaceServerExists(name string) (bool, error) {
	names, err := a.ManifestList()
	if err != nil {
		return false, err
	}
	for _, n := range names {
		if n == name {
			return true, nil
		}
	}
	return false, nil
}

// marketplaceDirectClientWriter writes native HTTP entries through the
// selected clients' existing secured configuration writers.
type marketplaceDirectClientWriter struct {
	clients                map[string]clients.Client
	classifyClientMutation func(error) clients.ClientMutationSettlement
}

func (w marketplaceDirectClientWriter) WriteDirect(entry *MarketplaceEntry, clientNames []string) (updated []string, failed []MarketplaceDirectFailure) {
	all := w.clients
	if all == nil {
		all = clients.AllClients()
	}
	classify := w.classifyClientMutation
	if classify == nil {
		classify = clients.ClassifyClientMutation
	}
	for _, name := range sortedClientNames(clientNames) {
		c, ok := all[name]
		if !ok {
			failed = append(failed, MarketplaceDirectFailure{Client: name, Error: "unknown or unavailable client"})
			continue
		}
		if err := writeDirectEntry(c, entry); err != nil {
			if classify(err) == clients.ClientMutationAppliedReleaseUnconfirmed {
				updated = append(updated, name)
				failed = append(failed, MarketplaceDirectFailure{Client: name, Error: fmt.Sprintf("configuration applied; lock release unconfirmed: %v", err)})
				continue
			}
			failed = append(failed, MarketplaceDirectFailure{Client: name, Error: err.Error()})
			continue
		}
		updated = append(updated, name)
	}
	return updated, failed
}
