package gui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/api/daemon_env_overlay"
	appinstall "mcp-local-hub/internal/app/install"
)

// installer is the narrow interface the /api/install handler needs.
// The handler targets "install one server by name" — the GUI always
// knows the manifest name (it just wrote it), so DaemonFilter/DryRun/
// Writer are not exposed here. realInstaller below wires sensible
// defaults: no daemon filter (install every daemon in the manifest),
// DryRun=false, Writer=nil (falls back to os.Stderr inside api.Install).
type installer interface {
	Install(ctx context.Context, name, expectedHash string, guiPort int) (api.CommandSettlementV1, error)
}

type attemptInstaller interface {
	InstallWithAttempt(context.Context, string, string, int, *api.InstallAttemptRequest) (api.CommandSettlementV1, api.InstallAttemptState, *api.InstallAttemptReceipt, error)
}

// realInstaller is the production adapter for /api/install. Follows the
// Server's long-lived API owns every original provisional child, including
// cleanup refusal across requests. api.API.Install takes InstallOpts; we
// populate the server and the bound GUI listener port because the API routing
// owner needs both facts to select the stable client target.
type realInstaller struct{ api *api.API }

func (r realInstaller) Install(ctx context.Context, name, expectedHash string, guiPort int) (api.CommandSettlementV1, error) {
	if r.api == nil {
		return api.CommandSettlementV1{}, errors.New("install: missing GUI API lifetime owner")
	}
	return realInstallerInstall(ctx, r.api, appinstall.ServerOptions(name, expectedHash, guiPort))
}

func (r realInstaller) InstallWithAttempt(ctx context.Context, name, expectedHash string, guiPort int, request *api.InstallAttemptRequest) (api.CommandSettlementV1, api.InstallAttemptState, *api.InstallAttemptReceipt, error) {
	if r.api == nil {
		return api.CommandSettlementV1{}, api.InstallAttemptState{}, nil, errors.New("install: missing GUI API lifetime owner")
	}
	return realInstallerInstallWithAttempt(ctx, r.api, appinstall.ServerOptions(name, expectedHash, guiPort), request)
}

// Package-local seams keep the production adapters testable without letting
// route tests touch the live API state. Production uses the retained Server API.
var realInstallerInstall = appinstall.Server
var realInstallerInstallWithAttempt = appinstall.ServerWithAttempt

// uninstaller is the narrow interface the DELETE /api/install/:server
// handler needs. It returns the structured *api.UninstallReport so the
// handler can surface per-client / per-task warnings as a 207 instead of
// collapsing them into a single error string. realUninstaller below wires
// the lazy api.NewAPI() per call for this resource-free adapter — this
// is the seam that keeps the DESTRUCTIVE api.Uninstall out of the test
// path (manifest_test / install_test inject a fake that records the
// server arg and never touches the live fleet).
type uninstaller interface {
	Uninstall(server string) (*api.UninstallReport, error)
}

// realUninstaller is the production adapter for DELETE /api/install/:server.
type realUninstaller struct{}

func (realUninstaller) Uninstall(server string) (*api.UninstallReport, error) {
	return api.NewAPI().Uninstall(server)
}

type installBulkAPI interface {
	InstallAll(ctx context.Context, servers []string, guiPort int) []api.InstallResult
}

// Both bulk selectors settle through the same per-server install command.
type realInstallBulkAPI struct{ api *api.API }

func (r realInstallBulkAPI) InstallAll(ctx context.Context, servers []string, guiPort int) []api.InstallResult {
	if r.api == nil {
		return []api.InstallResult{{Err: errors.New("install-all: missing GUI API lifetime owner")}}
	}
	opts := api.InstallAllOpts{GUIPort: guiPort, SeedOverlay: daemon_env_overlay.SeedInstalledOverlay}
	if len(servers) == 0 {
		return realInstallBulkAll(ctx, r.api, opts)
	}
	return realInstallBulkBatch(ctx, r.api, servers, opts)
}

var realInstallBulkAll = func(ctx context.Context, a *api.API, opts api.InstallAllOpts) []api.InstallResult {
	return api.NewCommandCoordinator(a).InstallAll(ctx, opts)
}

var realInstallBulkBatch = func(ctx context.Context, a *api.API, servers []string, opts api.InstallAllOpts) []api.InstallResult {
	return api.NewCommandCoordinator(a).InstallBatch(ctx, servers, opts)
}

type installRequest struct {
	Name         string          `json:"name"`
	ExpectedHash json.RawMessage `json:"expected_hash"`
	Attempt      json.RawMessage `json:"attempt"`
	Generation   json.RawMessage `json:"generation"`
	Key          json.RawMessage `json:"key"`
	Token        json.RawMessage `json:"token"`
}

const installAttemptReceiptHeader = "X-MCPHub-Install-Receipt"

func writeInstallAttemptError(w http.ResponseWriter, err error) bool {
	var code string
	var safeError error
	status := http.StatusConflict
	switch {
	case errors.Is(err, api.ErrInstallAttemptInvalid):
		code, status, safeError = "INSTALL_ATTEMPT_INVALID", http.StatusBadRequest, api.ErrInstallAttemptInvalid
	case errors.Is(err, api.ErrInstallAttemptStale):
		code, safeError = "INSTALL_ATTEMPT_STALE", api.ErrInstallAttemptStale
	case errors.Is(err, api.ErrInstallAttemptProtected):
		code, safeError = "INSTALL_ATTEMPT_PROTECTED", api.ErrInstallAttemptProtected
	case errors.Is(err, api.ErrInstallAttemptBusy):
		code, safeError = "INSTALL_ATTEMPT_BUSY", api.ErrInstallAttemptBusy
	case errors.Is(err, api.ErrInstallAttemptUnsettled):
		code, safeError = "INSTALL_ATTEMPT_UNSETTLED", api.ErrInstallAttemptUnsettled
	case errors.Is(err, api.ErrInstallAttemptUnavailable):
		code, status, safeError = "INSTALL_ATTEMPT_UNAVAILABLE", http.StatusInternalServerError, api.ErrInstallAttemptUnavailable
	default:
		return false
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, status, map[string]any{"code": code, "error": safeError.Error(), "retryable": false})
	return true
}

func installAttemptLeaseBusy(err error) bool {
	var failure *api.LeaseFailure
	return errors.As(err, &failure) && failure != nil && failure.Retryable
}

func writeInstallAttemptControlFailure(w http.ResponseWriter, err error) {
	if writeInstallAttemptError(w, err) {
		return
	}
	if installAttemptLeaseBusy(err) {
		writeInstallAttemptError(w, api.ErrInstallAttemptBusy)
		return
	}
	writeInstallAttemptError(w, api.ErrInstallAttemptUnavailable)
}

func registerInstallAttemptRoutes(s *Server) {
	// These patterns leave DELETE /api/install/attempt to the uninstall
	// handler when "attempt" is a manifest name.
	s.mux.HandleFunc("GET /api/install/attempt", s.requireSameOrigin(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", "GET")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		query := r.URL.Query()
		if query.Has("token") {
			writeInstallAttemptError(w, api.ErrInstallAttemptInvalid)
			return
		}
		name := strings.TrimSpace(query.Get("name"))
		if name == "" {
			writeAPIError(w, errors.New("name required"), http.StatusBadRequest, "BAD_REQUEST")
			return
		}
		state, err := api.ReadInstallAttempt(r.Context(), name)
		if err != nil {
			writeInstallAttemptControlFailure(w, err)
			return
		}
		writeJSON(w, http.StatusOK, state)
	}))
	s.mux.HandleFunc("POST /api/install/attempt/ack", s.requireSameOrigin(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.URL.Query().Has("token") {
			writeInstallAttemptError(w, api.ErrInstallAttemptInvalid)
			return
		}
		var req struct {
			Name string `json:"name"`
			api.InstallAttemptAcknowledgment
		}
		if err := decodeJSONBodyLimited(w, r, &req, maxControlBodyBytes); err != nil {
			writeDecodeBodyError(w, err, "BAD_REQUEST")
			return
		}
		name := strings.TrimSpace(req.Name)
		if name == "" {
			writeAPIError(w, errors.New("name required"), http.StatusBadRequest, "BAD_REQUEST")
			return
		}
		state, err := api.AcknowledgeInstallAttempt(r.Context(), name, req.InstallAttemptAcknowledgment)
		if err != nil {
			writeInstallAttemptControlFailure(w, err)
			return
		}
		writeJSON(w, http.StatusOK, state)
	}))
}

// installShadowWarnFn resolves the pre-existing embed-vs-disk collision warning
// for a just-installed server (empty when none). Package-var seam mirroring the
// installer/uninstaller injection idiom so the route tests can drive both the
// no-warning (204) and warning (200-body) shapes deterministically without
// depending on the api package's exe-derived defaultManifestDir. Production
// binds the api single owner.
var installShadowWarnFn = api.EmbeddedDiskShadowWarning

// uninstallResultDTO is the snake_case wire shape for one api.UninstallReport.
// api.UninstallReport carries no JSON tags (Go-default PascalCase), so we map
// it explicitly to keep the /api/* surface snake_case-consistent. Slices are
// normalized to non-nil so the frontend never special-cases null.
type uninstallResultDTO struct {
	Server          string   `json:"server"`
	TasksDeleted    []string `json:"tasks_deleted"`
	TaskDeleteWarns []string `json:"task_delete_warns"`
	ClientsUpdated  []string `json:"clients_updated"`
	ClientWarns     []string `json:"client_warns"`
}

func newUninstallResultDTO(rep *api.UninstallReport) uninstallResultDTO {
	dto := uninstallResultDTO{
		Server:          rep.Server,
		TasksDeleted:    rep.TasksDeleted,
		TaskDeleteWarns: rep.TaskDeleteWarns,
		ClientsUpdated:  rep.ClientsUpdated,
		ClientWarns:     rep.ClientWarns,
	}
	if dto.TasksDeleted == nil {
		dto.TasksDeleted = []string{}
	}
	if dto.TaskDeleteWarns == nil {
		dto.TaskDeleteWarns = []string{}
	}
	if dto.ClientsUpdated == nil {
		dto.ClientsUpdated = []string{}
	}
	if dto.ClientWarns == nil {
		dto.ClientWarns = []string{}
	}
	return dto
}

// installResultDTO is one row of the POST /api/install-all response. Mirrors
// the servers.go bulk-action convention: an empty error string means the
// row succeeded; a non-empty error promotes the overall response to 207.
type installResultDTO struct {
	Server string `json:"server"`
	Error  string `json:"error"`
	// Warning carries the pre-existing embed-vs-disk collision notice (a disk
	// manifest shadowing a shipped name that the embed-first install ignores)
	// so the operator sees it in the response, not only on process stderr
	// (bot PR #494 P2). Empty for the common case; omitted from the wire.
	Warning     string `json:"warning,omitempty"`
	CommitState string `json:"commit_state,omitempty"`
}

const committedInstallGuidance = "Installation changes were applied, but readiness could not be confirmed. Review the server status on the Servers screen."

// registerInstallRoutes wires POST /api/install onto the server's mux.
// The handler accepts `name` via either the query string (`?name=...`)
// or a JSON body. A JSON expected_hash binds the request to that revision.

func registerInstallRoutes(s *Server) {
	s.mux.HandleFunc("/api/install", s.requireSameOrigin(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		query := r.URL.Query()
		if query.Has("expected_hash") {
			writeAPIError(w, errors.New("expected_hash must be supplied in the JSON body"), http.StatusBadRequest, "BAD_REQUEST")
			return
		}
		if query.Has("attempt") || query.Has("generation") || query.Has("key") || query.Has("token") {
			writeAPIError(w, errors.New("install attempt controls must be supplied in the JSON body"), http.StatusBadRequest, "BAD_REQUEST")
			return
		}
		name := strings.TrimSpace(query.Get("name"))
		var req installRequest
		if name == "" || (r.Body != nil && r.Body != http.NoBody) {
			if err := decodeJSONBodyLimited(w, r, &req, maxControlBodyBytes); err != nil {
				writeDecodeBodyError(w, err, "BAD_REQUEST")
				return
			}
			if name == "" {
				name = strings.TrimSpace(req.Name)
			}
		}
		if req.Generation != nil || req.Key != nil || req.Token != nil {
			writeInstallAttemptError(w, api.ErrInstallAttemptInvalid)
			return
		}
		var expectedHash string
		if req.ExpectedHash != nil {
			if err := json.Unmarshal(req.ExpectedHash, &expectedHash); err != nil || strings.TrimSpace(expectedHash) == "" {
				writeAPIError(w, errors.New("expected_hash must be a nonempty string"), http.StatusBadRequest, "BAD_REQUEST")
				return
			}
		}
		if name == "" {
			writeAPIError(w, fmt.Errorf("name required"), http.StatusBadRequest, "BAD_REQUEST")
			return
		}
		var settlement api.CommandSettlementV1
		var receipt *api.InstallAttemptReceipt
		var err error
		if req.Attempt == nil {
			settlement, err = s.installer.Install(r.Context(), name, expectedHash, s.Port())
		} else {
			w.Header().Set("Cache-Control", "no-store")
			var attempt *api.InstallAttemptRequest
			decoder := json.NewDecoder(bytes.NewReader(req.Attempt))
			decoder.DisallowUnknownFields()
			bodyName := strings.TrimSpace(req.Name)
			// Catalog installs name the manifest without pinning a hash. The
			// coordinator binds the selected revision under the manifest lease.
			if decoder.Decode(&attempt) != nil || attempt == nil ||
				(expectedHash == "" && bodyName == "") || (bodyName != "" && bodyName != name) {
				writeInstallAttemptError(w, api.ErrInstallAttemptInvalid)
				return
			}
			backend, ok := s.installer.(attemptInstaller)
			if !ok {
				writeInstallAttemptControlFailure(w, api.ErrInstallAttemptUnavailable)
				return
			}
			settlement, _, receipt, err = backend.InstallWithAttempt(r.Context(), name, expectedHash, s.Port(), attempt)
		}
		if err != nil {
			var finalizationErr error
			if req.Attempt != nil {
				finalizationErr = appinstall.VerifiedAttemptFinalizationError(settlement, err)
			}
			if finalizationErr != nil || settlement.CommitState == api.CommandCommitStateCommittedUnverified {
				s.events.PublishOperatorAction("install", api.CurrentOSUser(), map[string]any{
					"server": name, "commit_state": settlement.CommitState,
				})
				guidance := committedInstallGuidance
				if req.Attempt == nil {
					log.Printf("/api/install name=%q: %v", name, err)
				} else if finalizationErr != nil {
					guidance = finalizationErr.Error()
				}
				writeJSON(w, http.StatusInternalServerError, map[string]any{
					"code": "INSTALL_FAILED", "error": guidance,
					"commit_state": settlement.CommitState, "retryable": false,
				})
				return
			}
			if errors.Is(err, api.ErrManifestHashMismatch) {
				writeAPIError(w, api.ErrManifestHashMismatch, http.StatusConflict, "MANIFEST_HASH_MISMATCH")
				return
			}
			if writeInstallAttemptError(w, err) {
				return
			}
			if req.Attempt != nil {
				if installAttemptLeaseBusy(err) {
					writeInstallAttemptError(w, api.ErrInstallAttemptBusy)
					return
				}
				writeJSON(w, http.StatusInternalServerError, map[string]any{
					"code": "INSTALL_FAILED", "error": "install did not return a verified result; read the attempt status before trying again", "retryable": false,
				})
				return
			}
			if writeRetryableManifestLeaseConflict(w, err) {
				return
			}
			writeAPIError(w, err, http.StatusInternalServerError, "INSTALL_FAILED")
			return
		}
		// gui-events.log audit row (deep-review P3 finding): emit only
		// after Install committed successfully. Identifier is the server
		// name only — no secret material is ever in scope for this route.
		s.events.PublishOperatorAction("install", api.CurrentOSUser(), map[string]any{
			"server": name,
		})
		if req.Attempt != nil {
			if receipt == nil {
				writeInstallAttemptControlFailure(w, api.ErrInstallAttemptUnavailable)
				return
			}
			data, err := json.Marshal(receipt)
			if err != nil {
				writeInstallAttemptControlFailure(w, api.ErrInstallAttemptUnavailable)
				return
			}
			w.Header().Set(installAttemptReceiptHeader, string(data))
		}
		// Surface a pre-existing embed-vs-disk collision to the operator (bot PR
		// #494 P2): the shipped manifest installed, but a shadowing disk copy was
		// ignored. Only then does the route return a body — the common no-collision
		// case keeps the 204 contract the frontend already handles.
		if warn := installShadowWarnFn(name); warn != "" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{"warning": warn})
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))

	registerInstallAttemptRoutes(s)

	// DELETE /api/install/:server — uninstall one server (delete its
	// scheduler tasks / supervisor-intent rows, remove its hub-managed
	// client entries). Registered as the /api/install/ subtree; the exact
	// "/api/install" path above is more specific and takes precedence in
	// net/http.ServeMux, so a POST to /api/install never reaches here.
	//
	// Returns 200 with {"uninstall_results": {...}} on a clean teardown, or
	// 207 Multi-Status when the report carries any per-task or per-client
	// warning — mirroring the demigrate/migrate partial-failure convention
	// (the uninstall still succeeded structurally; the warnings are
	// per-target diagnostics the frontend surfaces).
	s.mux.HandleFunc("/api/install/", s.requireSameOrigin(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete {
			w.Header().Set("Allow", "DELETE")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		server := strings.TrimSpace(strings.TrimPrefix(r.URL.Path, "/api/install/"))
		if server == "" || strings.Contains(server, "/") {
			writeAPIError(w, fmt.Errorf("server name required"), http.StatusBadRequest, "BAD_REQUEST")
			return
		}
		report, err := s.uninstaller.Uninstall(server)
		if err != nil {
			writeAPIError(w, err, http.StatusInternalServerError, "UNINSTALL_FAILED")
			return
		}
		// gui-events.log audit row: uninstall commits real fleet mutations
		// (scheduler/supervisor-intent teardown + hub-managed client-config
		// removal), the same audit class as the single-install row above.
		// Emitted after Uninstall returned nil (structural success) so it
		// covers both the clean 200 and the partial-warning 207 below; the
		// identifier is the server name only (no secret material in scope).
		s.events.PublishOperatorAction("uninstall", api.CurrentOSUser(), map[string]any{
			"server": server,
		})
		dto := newUninstallResultDTO(report)
		status := http.StatusOK
		if len(dto.TaskDeleteWarns) > 0 || len(dto.ClientWarns) > 0 {
			status = http.StatusMultiStatus // 207 — partial teardown
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{"uninstall_results": dto})
	}))

	// POST /api/install-all — install every shipped manifest, or the
	// ?servers=comma,list subset when present. Returns 200 with
	// {"install_results": [{server, error}, ...]}; 207 Multi-Status when any
	// row carries a non-empty error — same bulk-action convention as
	// /api/restart-all in servers.go.
	s.mux.HandleFunc("/api/install-all", s.requireSameOrigin(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		servers := parseServersFilter(r.URL.Query().Get("servers"))
		results := s.installBulk.InstallAll(r.Context(), servers, s.Port())
		rows := make([]installResultDTO, 0, len(results))
		anyFailed := false
		installed := 0
		failed := 0
		committedUnverified := 0
		for _, res := range results {
			row := installResultDTO{Server: res.Server}
			if res.Err != nil {
				row.Error = res.Err.Error()
				if res.Settlement.CommitState == api.CommandCommitStateCommittedUnverified {
					log.Printf("/api/install-all name=%q: %v", res.Server, res.Err)
					row.Error = committedInstallGuidance
					row.CommitState = res.Settlement.CommitState
					committedUnverified++
				}
				anyFailed = true
				failed++
			} else {
				installed++
				// Surface a pre-existing embed-vs-disk collision to the operator in
				// the response row (bot PR #494 P2) — the shipped manifest installed,
				// but a shadowing disk copy was ignored.
				row.Warning = installShadowWarnFn(res.Server)
			}
			rows = append(rows, row)
		}
		// gui-events.log audit row: one summary row for the bulk install
		// (each row is a real fleet mutation, same audit class as the single
		// /api/install row). `requested` is the explicit ?servers subset or
		// "all". Installed counts verified rows. Failed includes committed
		// rows whose readiness remains unverified.
		requested := any("all")
		if len(servers) > 0 {
			requested = servers
		}
		audit := map[string]any{"requested": requested, "installed": installed, "failed": failed}
		if committedUnverified != 0 {
			audit["committed_unverified"] = committedUnverified
		}
		s.events.PublishOperatorAction("install-all", api.CurrentOSUser(), audit)
		status := http.StatusOK
		if anyFailed {
			status = http.StatusMultiStatus // 207
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{"install_results": rows})
	}))
}

// parseServersFilter splits the ?servers=a,b,c query value into a trimmed,
// empties-dropped slice. Empty / absent → nil, which the install-all adapter
// treats as "install everything".
func parseServersFilter(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	var out []string
	for _, part := range strings.Split(raw, ",") {
		if name := strings.TrimSpace(part); name != "" {
			out = append(out, name)
		}
	}
	return out
}
