package gui

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"

	"mcp-local-hub/internal/api"
	appinstall "mcp-local-hub/internal/app/install"
)

type marketplaceEntryLoader interface {
	LoadEntry(context.Context, string) (*api.MarketplaceEntry, bool, error)
	LoadDocsOnly(context.Context, string) (*api.DocsOnlyEntry, bool, error)
}

type globalPortPicker interface {
	PickGlobalPort(int) (int, error)
}

type serverNamePresence interface {
	ServerExists(string) (bool, error)
}

type directClientWriter interface {
	WriteDirect(*api.MarketplaceEntry, []string) ([]string, []directFailure)
}

type directFailure = api.MarketplaceDirectFailure

type marketplaceInstallRequest struct {
	ID                string   `json:"id"`
	Mode              string   `json:"mode"`
	Name              string   `json:"name"`
	Port              int      `json:"port"`
	Clients           []string `json:"clients"`
	ProjectRoot       string   `json:"project_root,omitempty"`
	ConnectedProjects bool     `json:"connected_projects,omitempty"`
	ActionTimeout     *string  `json:"action_timeout,omitempty"`
}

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
		actionCtx := r.Context()
		if strings.TrimSpace(req.ID) == "trail" && strings.TrimSpace(req.Mode) == "hub" && req.ActionTimeout != nil {
			ctx, cancel, err := api.ResolveCodexSharedStdioActionContext(actionCtx, req.ActionTimeout)
			if err != nil {
				writeAPIError(w, err, http.StatusBadRequest, "BAD_REQUEST")
				return
			}
			defer cancel()
			actionCtx = ctx
		}
		var hooks api.MarketplaceInstallHooks
		switch creator := s.manifestCreator; creator.(type) {
		case nil, realManifestCreator:
			// The API default admits the attempt under the same lease as publication.
		default:
			hooks.CreateManifest = creator.ManifestCreateWithHash
		}
		if s.installer != nil {
			hooks.Install = s.installer.Install
		}
		if s.marketplaceInstallLoader != nil {
			hooks.LoadEntry = s.marketplaceInstallLoader.LoadEntry
			hooks.LoadDocsOnly = s.marketplaceInstallLoader.LoadDocsOnly
		}
		if s.marketplacePortPicker != nil {
			hooks.PickGlobalPort = s.marketplacePortPicker.PickGlobalPort
		}
		if s.marketplaceNamePresence != nil {
			hooks.ServerExists = s.marketplaceNamePresence.ServerExists
		}
		if s.marketplaceDirectWriter != nil {
			hooks.WriteDirect = s.marketplaceDirectWriter.WriteDirect
		}
		result, projects, err := appinstall.MarketplaceWithProjectSelection(actionCtx, s.api, api.MarketplaceInstallRequest{
			ID: req.ID, Mode: req.Mode, Name: req.Name, Port: req.Port, Clients: req.Clients, GUIPort: s.Port(),
			ProjectSourceRoot: req.ProjectRoot,
		}, hooks, req.ConnectedProjects)
		if projects != nil {
			writeMarketplaceConnectedProjects(w, projects, err)
			return
		}
		for _, warning := range result.Warnings {
			log.Printf("/api/marketplace/install draft warning name=%q: %s", result.Name, warning)
		}
		if err != nil {
			writeMarketplaceInstallFailure(r.Context(), w, req.ID, result, err)
			return
		}
		if result.Mode == "hub" {
			writeJSON(w, http.StatusCreated, map[string]any{
				"name": result.Name, "port": result.Port, "mode": result.Mode, "warnings": result.Warnings,
			})
			return
		}
		if result.ClientsUpdated == nil {
			result.ClientsUpdated = []string{}
		}
		if result.ClientsFailed == nil {
			result.ClientsFailed = []api.MarketplaceDirectFailure{}
		}
		status := http.StatusOK
		if len(result.ClientsFailed) > 0 {
			status = http.StatusMultiStatus
		}
		writeJSON(w, status, map[string]any{
			"clients_updated": result.ClientsUpdated, "clients_failed": result.ClientsFailed, "mode": result.Mode,
		})
	}))
}

func writeMarketplaceConnectedProjects(w http.ResponseWriter, result *appinstall.MarketplaceConnectedProjectsResult, err error) {
	status := http.StatusOK
	body := map[string]any{
		"name": "trail", "mode": "hub", "discovery_complete": result.DiscoveryComplete, "projects": result.Projects,
	}
	if result.Guidance != "" {
		body["guidance"] = result.Guidance
	}
	if err != nil {
		status = http.StatusInternalServerError
		body["code"] = "INSTALL_FAILED"
		body["error"] = "Trail setup could not be verified for all selected connected projects."
	}
	writeJSON(w, status, body)
}

func writeMarketplaceInstallFailure(ctx context.Context, w http.ResponseWriter, id string, result api.MarketplaceInstallResult, err error) {
	isTrail := strings.TrimSpace(id) == "trail"
	if result.PendingStage != "" {
		if isTrail {
			message := "Trail installation could not be verified."
			switch result.PendingStage {
			case "project_provider_package":
				message = "Trail package preparation could not be verified."
			case "project_native_wiring":
				message = "Trail native wiring is unverified for the selected project."
			case "project_service":
				message = "Trail setup could not be verified for the selected project service."
			case "project_http":
				message = "Trail project HTTP readiness could not be verified."
			}
			writeAPIError(w, errors.New(message), http.StatusInternalServerError, "INSTALL_FAILED")
			return
		}
		writeMarketplaceInstallPending(w, result.Name, result.PendingStage, result.ManifestHash, result.Settlement, err)
		return
	}
	if ctxErr := ctx.Err(); ctxErr != nil && err == ctxErr {
		return
	}
	var failure *api.MarketplaceInstallError
	if !errors.As(err, &failure) {
		log.Printf("/api/marketplace/install id=%q: %v", id, err)
		writeAPIError(w, errors.New("internal error installing marketplace entry"), http.StatusInternalServerError, "INSTALL_FAILED")
		return
	}
	switch failure.Kind {
	case api.MarketplaceInvalid:
		writeAPIError(w, err, http.StatusBadRequest, "BAD_REQUEST")
	case api.MarketplaceCatalogUnavailable:
		log.Printf("/api/marketplace/install catalog id=%q: %v", id, err)
		writeAPIError(w, errors.New("marketplace catalog unavailable"), http.StatusBadGateway, "CATALOG_UNAVAILABLE")
	case api.MarketplaceDocsOnly:
		writeAPIError(w, err, http.StatusBadRequest, "DOCS_ONLY_NOT_INSTALLABLE")
	case api.MarketplaceEntryMissing:
		writeAPIError(w, err, http.StatusNotFound, "ENTRY_NOT_FOUND")
	case api.MarketplaceUnavailable:
		if isTrail {
			err = errors.New("Trail package selection is unavailable.")
		}
		writeAPIError(w, err, http.StatusPreconditionFailed, "AVAILABILITY_PROBE_PENDING")
	case api.MarketplaceNameLookupFailed:
		log.Printf("/api/marketplace/install ServerExists name=%q: %v", result.Name, err)
		writeAPIError(w, errors.New("internal error checking server name"), http.StatusInternalServerError, "INSTALL_FAILED")
	case api.MarketplaceNameConflict:
		writeJSON(w, http.StatusConflict, map[string]string{"error_code": "NAME_CONFLICT", "suggested_name": result.SuggestedName})
	case api.MarketplaceBadEntry:
		writeAPIError(w, err, http.StatusBadRequest, "BAD_ENTRY")
	case api.MarketplacePortUnavailable:
		writeAPIError(w, err, http.StatusConflict, "PORT_UNAVAILABLE")
	case api.MarketplaceDraftFailed:
		log.Printf("/api/marketplace/install prepare name=%q: %v", result.Name, err)
		writeAPIError(w, errors.New("internal error preparing manifest"), http.StatusInternalServerError, "INSTALL_FAILED")
	case api.MarketplaceRequiredSecret:
		var admission *api.AdmissionError
		if errors.As(err, &admission) && admission.ID == "secrets-vault-readable" {
			log.Printf("/api/marketplace/install required-secret gate name=%q: %v", result.Name, err)
			err = errors.New("the secrets vault could not be read — check it on the Secrets screen")
		}
		writeAPIError(w, err, http.StatusPreconditionFailed, "REQUIRED_SECRET_MISSING")
	case api.MarketplaceCreateFailed:
		if writeInstallAttemptError(w, err) {
			return
		}
		name := result.Name
		if errors.Is(err, api.ErrManifestNameEmbedded) {
			writeAPIError(w, fmt.Errorf("%q is a built-in shipped server; installing it would draft a disk manifest the hub ignores in favor of the shipped one — pick a different name (e.g. %q) to install a customized copy", name, name+"-custom"), http.StatusBadRequest, "EMBEDDED_NAME_COLLISION")
			return
		}
		if !writeRetryableManifestLeaseConflict(w, err) {
			log.Printf("/api/marketplace/install ManifestCreate name=%q: %v", name, err)
			writeAPIError(w, errors.New("internal error creating manifest"), http.StatusInternalServerError, "INSTALL_FAILED")
		}
	case api.MarketplaceDirectTransport:
		writeAPIError(w, err, http.StatusBadRequest, "DIRECT_MODE_UNSUPPORTED_TRANSPORT")
	default:
		log.Printf("/api/marketplace/install id=%q: %v", id, err)
		writeAPIError(w, errors.New("internal error installing marketplace entry"), http.StatusInternalServerError, "INSTALL_FAILED")
	}
}

// Creation has committed. Only the existing-server install action may continue
// this operation, even when an underlying lease error is independently retryable.
func writeMarketplaceInstallPending(w http.ResponseWriter, name, stage, hash string, settlement api.CommandSettlementV1, err error) {
	status := http.StatusInternalServerError
	body := map[string]any{
		"code":      "MANIFEST_CREATED_INSTALL_PENDING",
		"name":      name,
		"stage":     stage,
		"hash":      hash,
		"retryable": false,
	}
	var failure *api.LeaseFailure
	switch {
	case stage == "manifest_release":
		log.Printf("/api/marketplace/install ManifestCreate name=%q: %v", name, err)
		body["error"] = fmt.Sprintf("manifest %q was created, but cleanup or lock release is unconfirmed; once resolved, use Install for this server on the Servers screen instead of creating it again", name)
	case errors.Is(err, api.ErrManifestHashMismatch):
		status = http.StatusConflict
		body["failure_id"] = "MANIFEST_HASH_MISMATCH"
		body["error"] = fmt.Sprintf("manifest %q was changed after creation; review the current manifest on the Servers screen before installing it", name)
	case errors.As(err, &failure) && failure != nil && failure.Retryable:
		status = http.StatusConflict
		body["error"] = fmt.Sprintf("manifest %q was created, but another operation blocked installation; after it completes, use Install for this server on the Servers screen instead of creating it again", name)
		body["failure_id"] = failure.FailureID
	default:
		log.Printf("/api/marketplace/install Install name=%q: %v", name, err)
		body["error"] = fmt.Sprintf("manifest %q was created, but installation returned an error; review this server on the Servers screen before using Install again", name)
	}
	if settlement.CommitState == api.CommandCommitStateCommittedUnverified {
		body["commit_state"] = settlement.CommitState
		body["error"] = committedInstallGuidance
	}
	writeJSON(w, status, body)
}
