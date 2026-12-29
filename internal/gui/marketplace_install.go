package gui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/clients"
	"mcp-local-hub/internal/config"
)

// ---------------------------------------------------------------------------
// POST /api/marketplace/install — one-click marketplace install (roadmap §B
// #1, slices 1+2). Two modes:
//
//   - mode="hub": draft a manifest from the catalog entry (api.GenerateDraftManifest),
//     resolve a free hub-band daemon port, persist the manifest (ManifestCreate),
//     and install it (Install) so the server runs as a hub-owned daemon. This is
//     the process-tail-compression path: ONE hub daemon every client routes to.
//   - mode="direct": write the client-native entry straight into each selected
//     client's config (the SecureWriteClientConfig pipeline) with NO manifest,
//     NO daemon, NO supervisor-intent row. The classic "each client spawns its
//     own copy" path, offered for operators who want it.
//
// All live-fleet-touching work is behind Server-local interfaces so the handler
// test injects fakes and never reaches the real fleet (mirrors install.go /
// manifest.go).
// ---------------------------------------------------------------------------

// marketplaceEntryLoader loads the FULL api.MarketplaceEntry for an id (the
// install handler needs transport/command/args/url/env, which the read-only
// GET /api/marketplace DTO omits). Returns (entry, found, err): found=false
// means the id is not an installable entry; err is reserved for a fetch/parse
// failure (handler → 502). Production loads the curated catalog via
// api.LoadMarketplaceCatalog — the same catalog-load path GET /api/marketplace
// and the refresh handler use.
//
// LoadDocsOnly resolves an id in the SEPARATE top-level docs_only[] array (S4).
// A docs_only row is a manual-install POINTER never installed by the hub, so it
// is NOT in entries[]: a normal install request for such an id finds nothing in
// entries[] (LoadEntry found=false), and the handler then checks LoadDocsOnly so
// a hand-crafted request to install a pointer is refused with a 400
// DOCS_ONLY_NOT_INSTALLABLE (rather than a misleading 404). found=false means the
// id is not a docs_only row either.
type marketplaceEntryLoader interface {
	LoadEntry(ctx context.Context, id string) (*api.MarketplaceEntry, bool, error)
	LoadDocsOnly(ctx context.Context, id string) (*api.DocsOnlyEntry, bool, error)
}

// globalPortPicker resolves the daemon port for a hub-mode install. It honors
// a non-zero requested port when it is in-band AND free, otherwise auto-picks
// the lowest free hub-band port (scanning installed manifests' daemon ports +
// the OS bind probe via api.AllocateSingleGlobalPort). Returns a typed error
// the handler maps to a 4xx/5xx.
type globalPortPicker interface {
	PickGlobalPort(requested int) (int, error)
}

// serverNamePresence reports whether a server name already has an installed
// manifest — the NAME_CONFLICT 409 gate. Production consults ManifestList.
type serverNamePresence interface {
	ServerExists(name string) (bool, error)
}

// directClientWriter writes the client-native entry for a direct-mode install
// into each named client config (the SecureWriteClientConfig pipeline via the
// clients package). Returns per-client updated / failed outcomes so the handler
// can 200 (all updated) or 207 (partial). The slices overlap only when a write
// applied but config-lock release was unconfirmed: the actual update and its
// lifecycle failure are both reported. It never touches the hub daemon set or
// supervisor-intent.
type directClientWriter interface {
	WriteDirect(entry *api.MarketplaceEntry, clientNames []string) (updated []string, failed []directFailure)
}

// directFailure pairs a client name with the reason its direct write failed,
// surfaced in the 207 body so the operator sees which client to fix.
type directFailure struct {
	Client string `json:"client"`
	Error  string `json:"error"`
}

// marketplaceInstallRequest is the POST body. mode is required; name/port are
// optional hub-mode overrides; clients is the direct-mode target list.
type marketplaceInstallRequest struct {
	ID      string   `json:"id"`
	Mode    string   `json:"mode"`
	Name    string   `json:"name"`
	Port    int      `json:"port"`
	Clients []string `json:"clients"`
}

// registerMarketplaceInstallRoutes wires POST /api/marketplace/install onto the
// mux. Same requireSameOrigin guard as the other mutating /api/* routes.
func registerMarketplaceInstallRoutes(s *Server) {
	s.mux.HandleFunc("/api/marketplace/install", s.requireSameOrigin(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var req marketplaceInstallRequest
		if err := decodeJSONBodyLimited(w, r, &req, maxControlBodyBytes); err != nil {
			writeDecodeBodyError(w, err, "BAD_REQUEST")
			return
		}
		id := strings.TrimSpace(req.ID)
		if id == "" {
			writeAPIError(w, fmt.Errorf("id required"), http.StatusBadRequest, "BAD_REQUEST")
			return
		}
		mode := strings.TrimSpace(req.Mode)
		if mode != "hub" && mode != "direct" {
			writeAPIError(w, fmt.Errorf("mode must be \"hub\" or \"direct\""), http.StatusBadRequest, "BAD_REQUEST")
			return
		}

		// Load the FULL catalog entry once; both modes need it.
		entry, found, err := s.marketplaceInstallLoader.LoadEntry(r.Context(), id)
		if err != nil {
			// A fetch/parse failure is upstream-degraded, not the client's
			// fault. Log server-side; return a stable 502 (no raw error leak).
			log.Printf("/api/marketplace/install LoadEntry id=%q: %v", id, err)
			writeAPIError(w, errors.New("marketplace catalog unavailable"), http.StatusBadGateway, "CATALOG_UNAVAILABLE")
			return
		}
		if !found {
			// S4 docs_only guard: a docs_only id is NOT an installable entry (it lives
			// in the separate top-level docs_only[] array, never entries[]), so it never
			// reaches the install path through the normal flow. But a hand-crafted
			// request could still POST a docs_only id — refuse it loud with a stable 400
			// DOCS_ONLY_NOT_INSTALLABLE + the pointer text in the body, rather than a
			// misleading 404, so a docs_only pointer can NEVER produce a manifest /
			// daemon / client-config write. DocsOnlyPointerText degrades to a generic
			// message on a hostile-rune refusal so the row still refuses install.
			docs, docsFound, docsErr := s.marketplaceInstallLoader.LoadDocsOnly(r.Context(), id)
			if docsErr != nil {
				log.Printf("/api/marketplace/install LoadDocsOnly id=%q: %v", id, docsErr)
				writeAPIError(w, errors.New("marketplace catalog unavailable"), http.StatusBadGateway, "CATALOG_UNAVAILABLE")
				return
			}
			if docsFound {
				pointer, ptrErr := api.DocsOnlyPointerText(docs)
				if ptrErr != nil {
					pointer = "This server is a manual-install pointer and cannot be installed through mcphub; see its homepage for setup steps."
				}
				writeAPIError(w, errors.New(pointer), http.StatusBadRequest, "DOCS_ONLY_NOT_INSTALLABLE")
				return
			}
			writeAPIError(w, fmt.Errorf("marketplace entry %q not found", id), http.StatusNotFound, "ENTRY_NOT_FOUND")
			return
		}

		// Do not start discovery or installation for an already canceled request.
		// A successful catalog load may have returned a cached entry.
		if r.Context().Err() != nil {
			return
		}

		// D-3 availability admission gate (shared single owner), run BEFORE both
		// the hub and direct dispatch. A watch / disabled-until-probe entry whose
		// host-app install-probe has not passed must NOT install — the direct path
		// writes client configs without ever reaching the manifest AdmissionCheck,
		// so without this gate it would bypass D-3 entirely. Gating at the entry
		// keeps both modes consistent and refuses inert rows with a stable code.
		// ADDITIVE: an entry with no availability/install_probe (every current
		// catalog row) returns nil immediately.
		//
		// Status 412 Precondition Failed — NOT 409. The host-probe precondition (the
		// server's host app/tool must be detected) is unmet. 409 Conflict is already
		// the NAME_CONFLICT status the frontend's install helper branches on by
		// HTTP code; a 409 here would collide with that branch and misroute the
		// probe-pending gate to the name-conflict retry UI. 412 keeps the
		// AVAILABILITY_PROBE_PENDING code on a distinct status the frontend renders
		// as its own "probe pending / host app not detected" message.
		entry, err = api.PrepareMarketplaceEntryInstall(entry)
		if err != nil {
			writeAPIError(w, err, http.StatusPreconditionFailed, "AVAILABILITY_PROBE_PENDING")
			return
		}

		switch mode {
		case "hub":
			s.handleMarketplaceHubInstall(w, &req, entry)
		case "direct":
			s.handleMarketplaceDirectInstall(w, &req, entry)
		}
	}))
}

// handleMarketplaceHubInstall drafts → port-resolves → ManifestCreate → Install.
func (s *Server) handleMarketplaceHubInstall(w http.ResponseWriter, req *marketplaceInstallRequest, entry *api.MarketplaceEntry) {
	// The server name defaults to the catalog id; an explicit ?name overrides.
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = entry.ID
	}

	// NAME_CONFLICT gate: refuse if a server with this name is already
	// installed, suggesting a "-2" variant so the frontend can offer a
	// one-click retry under a fresh name.
	exists, err := s.marketplaceNamePresence.ServerExists(name)
	if err != nil {
		log.Printf("/api/marketplace/install ServerExists name=%q: %v", name, err)
		writeAPIError(w, errors.New("internal error checking server name"), http.StatusInternalServerError, "INSTALL_FAILED")
		return
	}
	if exists {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"error_code":     "NAME_CONFLICT",
			"suggested_name": name + "-2",
		})
		return
	}

	// Draft the manifest YAML from the catalog entry. The generator emits a
	// global daemon manifest with daemons[0].port:0 for stdio/native-http
	// transports (which manifest-create rejects), or a remote-http manifest
	// with no daemon for http transport.
	draft, genWarnings, err := api.GenerateDraftManifest(entry, api.GenerateOpts{})
	if err != nil {
		// A generator refusal (hostile registry runes, empty url, getwd
		// failure) is a bad-entry condition; surface it as a 400 with the
		// generator's own message — it names the catalog defect.
		writeAPIError(w, err, http.StatusBadRequest, "BAD_ENTRY")
		return
	}
	// Don't silently drop the generator's warnings on the hub-install path
	// (e.g. the kind:global ${workspaceFolder} freeze-to-CWD footgun): log them
	// server-side and return them in the install response so the GUI can show
	// the operator what to review on the freshly-installed manifest.
	for _, gw := range genWarnings {
		log.Printf("/api/marketplace/install draft warning name=%q: %s", name, gw)
	}

	finalYAML := draft
	resolvedPort := 0
	if entry.Transport == "stdio" || entry.Transport == "native-http" {
		// daemon drafts carry daemons[0].port:0 — substitute the resolved
		// hub-band port AND rewrite the top-level name to the operator's
		// final choice (ManifestCreate rejects a name/YAML mismatch).
		port, err := s.marketplacePortPicker.PickGlobalPort(req.Port)
		if err != nil {
			writeAPIError(w, fmt.Errorf("resolve hub daemon port: %w", err), http.StatusConflict, "PORT_UNAVAILABLE")
			return
		}
		substituted, err := substituteDraftDaemonPort(draft, name, port)
		if err != nil {
			log.Printf("/api/marketplace/install substitute port name=%q: %v", name, err)
			writeAPIError(w, errors.New("internal error preparing manifest"), http.StatusInternalServerError, "INSTALL_FAILED")
			return
		}
		finalYAML = substituted
		resolvedPort = port
	} else {
		// remote-http drafts have no daemons block (no port to resolve), but
		// the in-YAML name still defaults to the catalog id — rewrite it to
		// the operator's final name so ManifestCreate's name/YAML-name match
		// gate (parseManifestForName) accepts the write under an override.
		rewritten, err := rewriteDraftName(draft, name)
		if err != nil {
			log.Printf("/api/marketplace/install rewrite name name=%q: %v", name, err)
			writeAPIError(w, errors.New("internal error preparing manifest"), http.StatusInternalServerError, "INSTALL_FAILED")
			return
		}
		finalYAML = rewritten
	}

	// Required-secret install gate, run BEFORE ManifestCreate so a blocked
	// install writes NOTHING (no manifest left behind). The production
	// Install→Preflight gate also enforces required_secrets, but it runs INSIDE
	// s.installer.Install — AFTER ManifestCreate has already persisted the
	// manifest to disk, so a one-click install of a required-secret server (e.g.
	// suno) with no token would leave the manifest file behind (codex finding 2).
	// Parse the resolved finalYAML into a manifest and run the SAME required-secret
	// AdmissionCheck owner here, on the parsed-but-unpersisted manifest, so the
	// gate decides before any disk write. ParseManifest also re-validates the
	// resolved draft (port substituted, name rewritten) — a structurally invalid
	// draft is surfaced as a 400 BAD_ENTRY rather than reaching ManifestCreate.
	parsed, err := config.ParseManifest(strings.NewReader(finalYAML))
	if err != nil {
		writeAPIError(w, fmt.Errorf("resolved manifest is invalid: %w", err), http.StatusBadRequest, "BAD_ENTRY")
		return
	}
	if err := api.RequiredSecretAdmission(parsed); err != nil {
		// 412 Precondition Failed (NOT 409 — that is NAME_CONFLICT, which the
		// frontend branches on by HTTP code): the required-secret precondition is
		// unmet. RequiredSecretAdmission surfaces TWO findings (admission_check.go):
		//   - "required-secret"        — Reason names the KEY only (no path); safe to
		//                                surface verbatim as the actionable fix.
		//   - "secrets-vault-readable" — Reason wraps the raw OpenVaultOptional error,
		//                                which embeds the absolute vault/key FILE PATH
		//                                (DefaultKeyPath/DefaultVaultPath) and on
		//                                corp-managed hosts the AD username in
		//                                C:\Users\<name>\... (codex finding 1). Echoing
		//                                it to the HTTP body leaks that path, so the
		//                                vault-unreadable case gets a REDACTED generic
		//                                message (matching readiness.go:879's posture)
		//                                while the raw error is logged server-side for
		//                                diagnosis.
		var admErr *api.AdmissionError
		if errors.As(err, &admErr) && admErr.ID == "secrets-vault-readable" {
			log.Printf("/api/marketplace/install required-secret gate name=%q: %v", name, err)
			writeAPIError(w, errors.New("the secrets vault could not be read — check it on the Secrets screen"), http.StatusPreconditionFailed, "REQUIRED_SECRET_MISSING")
			return
		}
		writeAPIError(w, err, http.StatusPreconditionFailed, "REQUIRED_SECRET_MISSING")
		return
	}

	if err := s.manifestCreator.ManifestCreate(name, finalYAML); err != nil {
		var created *api.ManifestCreatedError
		if errors.As(err, &created) {
			log.Printf("/api/marketplace/install ManifestCreate name=%q: %v", name, err)
			writeMarketplaceInstallPending(w, name, "manifest_release", err)
			return
		}
		// Graceful embed-vs-disk collision handling (decision 2026-07-03): if the
		// resolved name collides with a shipped (built-in) server, ManifestCreateIn
		// refuses with ErrManifestNameEmbedded. Map it to a friendly 400 naming the
		// collision + a rename suggestion rather than letting it fall through to the
		// generic 500 below. We do NOT silently route to Install of the shipped
		// manifest: the catalog draft's command/args/env may differ from the shipped
		// one, so installing the shipped server under the hood would give the operator
		// something other than what the catalog described, with no signal — an honest
		// refusal lets them decide (rename to keep the catalog draft, or use the
		// already-shipped server directly). In production a colliding name is usually
		// already refused by the NAME_CONFLICT gate above (ManifestList unions the
		// embed set); this maps the write-gate refusal for the residual path.
		if errors.Is(err, api.ErrManifestNameEmbedded) {
			writeAPIError(w, fmt.Errorf("%q is a built-in shipped server; installing it would draft a disk manifest the hub ignores in favor of the shipped one — pick a different name (e.g. %q) to install a customized copy", name, name+"-custom"), http.StatusBadRequest, "EMBEDDED_NAME_COLLISION")
			return
		}
		if writeRetryableManifestLeaseConflict(w, err) {
			return
		}
		log.Printf("/api/marketplace/install ManifestCreate name=%q: %v", name, err)
		writeAPIError(w, errors.New("internal error creating manifest"), http.StatusInternalServerError, "INSTALL_FAILED")
		return
	}
	if err := s.installer.Install(name, s.Port()); err != nil {
		writeMarketplaceInstallPending(w, name, "install", err)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"name":     name,
		"port":     resolvedPort,
		"mode":     "hub",
		"warnings": genWarnings,
	})
}

// Creation has committed. Only the existing-server install action may continue
// this operation, even when an underlying lease error is independently retryable.
func writeMarketplaceInstallPending(w http.ResponseWriter, name, stage string, err error) {
	status := http.StatusInternalServerError
	body := map[string]any{
		"code":      "MANIFEST_CREATED_INSTALL_PENDING",
		"name":      name,
		"stage":     stage,
		"retryable": false,
	}
	var failure *api.LeaseFailure
	switch {
	case stage == "manifest_release":
		body["error"] = fmt.Sprintf("manifest %q was created, but cleanup or lock release is unconfirmed; once resolved, use Install for this server on the Servers screen instead of creating it again", name)
	case errors.As(err, &failure) && failure != nil && failure.Retryable:
		status = http.StatusConflict
		body["error"] = fmt.Sprintf("manifest %q was created, but another operation blocked installation; after it completes, use Install for this server on the Servers screen instead of creating it again", name)
		body["failure_id"] = failure.FailureID
	default:
		log.Printf("/api/marketplace/install Install name=%q: %v", name, err)
		body["error"] = fmt.Sprintf("manifest %q was created, but installation returned an error; review this server on the Servers screen before using Install again", name)
	}
	writeJSON(w, status, body)
}

// handleMarketplaceDirectInstall writes the client-native entry into each
// selected client config — no manifest, no daemon, no supervisor row.
func (s *Server) handleMarketplaceDirectInstall(w http.ResponseWriter, req *marketplaceInstallRequest, entry *api.MarketplaceEntry) {
	// Direct mode writes the server straight into client configs with no hub
	// daemon. Only http (remote-URL) entries have ONE client-native shape every
	// adapter owns (via AddEntry). A stdio entry's native shape varies per
	// client — mcpServers (claude/cursor), servers (vscode), context_servers
	// (zed), mcp (opencode), mcp_servers (hermes), TOML (codex) — so a single
	// hardcoded direct-stdio write would silently land in the wrong key for
	// several clients (batch-2 review finding). Until the clients adapter
	// interface grows a per-client stdio writer, direct mode is http-only;
	// stdio servers install correctly via hub mode (one shared daemon every
	// client routes to). Fail loud so the frontend can gate the toggle.
	if entry.Transport != "http" {
		writeAPIError(w, fmt.Errorf("direct-mode install supports http servers only (this entry is transport=%q) — use hub mode for daemon-backed servers", entry.Transport), http.StatusBadRequest, "DIRECT_MODE_UNSUPPORTED_TRANSPORT")
		return
	}

	clientNames := make([]string, 0, len(req.Clients))
	for _, c := range req.Clients {
		if c = strings.TrimSpace(c); c != "" {
			clientNames = append(clientNames, c)
		}
	}
	if len(clientNames) == 0 {
		writeAPIError(w, fmt.Errorf("clients required for direct-mode install"), http.StatusBadRequest, "BAD_REQUEST")
		return
	}

	updated, failed := s.marketplaceDirectWriter.WriteDirect(entry, clientNames)
	if updated == nil {
		updated = []string{}
	}
	if failed == nil {
		failed = []directFailure{}
	}
	status := http.StatusOK
	if len(failed) > 0 {
		status = http.StatusMultiStatus // 207 — partial direct write
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"clients_updated": updated,
		"clients_failed":  failed,
		"mode":            "direct",
	})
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

// realMarketplaceEntryLoader loads the full catalog entry by id from the
// curated registry (the same api.LoadMarketplaceCatalog path GET
// /api/marketplace uses). A 24h-TTL cache hit returns immediately.
type realMarketplaceEntryLoader struct{}

func (realMarketplaceEntryLoader) LoadEntry(ctx context.Context, id string) (*api.MarketplaceEntry, bool, error) {
	cat, _, err := api.LoadMarketplaceCatalog(ctx, defaultMarketplaceRegistryURL)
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
func (realMarketplaceEntryLoader) LoadDocsOnly(ctx context.Context, id string) (*api.DocsOnlyEntry, bool, error) {
	cat, _, err := api.LoadMarketplaceCatalog(ctx, defaultMarketplaceRegistryURL)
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

// realGlobalPortPicker resolves a hub-band daemon port. It honors a non-zero
// requested port when it is in-band AND not already claimed by an installed
// manifest daemon AND OS-free; otherwise it auto-picks the lowest free band
// port. The installed-daemon-port set is scanned from every installed
// manifest's daemons[] so a one-click install never collides with an existing
// hub daemon.
type realGlobalPortPicker struct{}

func (realGlobalPortPicker) PickGlobalPort(requested int) (int, error) {
	taken, err := installedGlobalDaemonPorts()
	if err != nil {
		return 0, err
	}
	if requested != 0 {
		if !api.PortInGlobalDaemonBand(requested) {
			return 0, fmt.Errorf("requested port %d is outside the hub daemon band", requested)
		}
		if taken[requested] {
			return 0, fmt.Errorf("requested port %d is already used by an installed daemon", requested)
		}
		// An OS-level bind collision on the requested port is caught loud at
		// Install time (api.Install fails when the daemon cannot bind), so a
		// second probe here would only duplicate that check.
		return requested, nil
	}
	return api.AllocateSingleGlobalPort(taken)
}

// installedGlobalDaemonPorts scans every installed manifest's daemons[] and
// returns the set of ports they declare, so the allocator skips them. A
// manifest that fails to load/parse is skipped (best-effort) — a single
// malformed dev manifest must not block a one-click install.
func installedGlobalDaemonPorts() (map[int]bool, error) {
	a := api.NewAPI()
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

// realServerNamePresence reports name collisions via ManifestList.
type realServerNamePresence struct{}

func (realServerNamePresence) ServerExists(name string) (bool, error) {
	names, err := api.NewAPI().ManifestList()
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

// realDirectClientWriter writes the client-native entry into each selected
// client's config through the clients package (whose WriteConfigFile is the
// production SecureWriteClientConfig pipeline). http entries become a remote
// URL entry via the adapter's AddEntry; stdio entries become a
// {command,args,env} entry written into the JSON family's `mcpServers` map.
type realDirectClientWriter struct {
	clients                map[string]clients.Client
	classifyClientMutation func(error) clients.ClientMutationSettlement
}

func (w realDirectClientWriter) WriteDirect(entry *api.MarketplaceEntry, clientNames []string) (updated []string, failed []directFailure) {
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
			failed = append(failed, directFailure{Client: name, Error: "unknown or unavailable client"})
			continue
		}
		if err := writeDirectEntry(c, entry); err != nil {
			if classify(err) == clients.ClientMutationAppliedReleaseUnconfirmed {
				updated = append(updated, name)
				failed = append(failed, directFailure{Client: name, Error: fmt.Sprintf("configuration applied; lock release unconfirmed: %v", err)})
				continue
			}
			failed = append(failed, directFailure{Client: name, Error: err.Error()})
			continue
		}
		updated = append(updated, name)
	}
	return updated, failed
}
