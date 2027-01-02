package gui

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"mcp-local-hub/internal/api"
	appinstall "mcp-local-hub/internal/app/install"
)

func TestMarketplaceInstall_TrailProjectRequest(t *testing.T) {
	root := t.TempDir()
	t.Setenv("MCPHUB_MANIFEST_DIR_OVERRIDE", t.TempDir())
	for _, tc := range []struct {
		name       string
		fields     map[string]string
		deadline   bool
		wantStatus int
		wantCode   string
		wantError  string
	}{
		{"missing budget", map[string]string{"project_root": root}, false, http.StatusBadRequest, "BAD_REQUEST", "H6_ACTION_BUDGET_REQUIRED"},
		{"missing project", map[string]string{"action_timeout": "1s"}, false, http.StatusBadRequest, "BAD_REQUEST", "project binding root unavailable"},
		{"invalid project", map[string]string{"project_root": "private-relative-canary", "action_timeout": "1s"}, false, http.StatusBadRequest, "BAD_REQUEST", "project binding root unavailable"},
		{"invalid budget", map[string]string{"project_root": root, "action_timeout": "0s"}, false, http.StatusBadRequest, "BAD_REQUEST", "H6_ACTION_BUDGET_INVALID"},
		{"explicit budget and project", map[string]string{"project_root": root, "action_timeout": "1s"}, false, http.StatusPreconditionFailed, "AVAILABILITY_PROBE_PENDING", "Trail package selection is unavailable."},
		{"caller deadline and project", map[string]string{"project_root": root}, true, http.StatusPreconditionFailed, "AVAILABILITY_PROBE_PENDING", "Trail package selection is unavailable."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// A fresh API has no package preparation composition. A valid root
			// reaches that admission without a catalog request or subprocess.
			s := &Server{mux: http.NewServeMux(), api: api.NewAPI()}
			registerMarketplaceInstallRoutes(s)
			fields := map[string]string{"id": " trail ", "mode": " hub "}
			for key, value := range tc.fields {
				fields[key] = value
			}
			payload, err := json.Marshal(fields)
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodPost, "/api/marketplace/install", strings.NewReader(string(payload)))
			req.Header.Set("Content-Type", "application/json")
			if tc.deadline {
				ctx, cancel := context.WithTimeout(req.Context(), time.Second)
				defer cancel()
				req = req.WithContext(ctx)
			}
			rec := httptest.NewRecorder()
			s.mux.ServeHTTP(rec, req)
			var body map[string]string
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if rec.Code != tc.wantStatus || body["code"] != tc.wantCode || !strings.Contains(body["error"], tc.wantError) {
				t.Fatalf("status=%d body=%s, want %d %s with %q", rec.Code, rec.Body.String(), tc.wantStatus, tc.wantCode, tc.wantError)
			}
			if len(body) != 2 || strings.Contains(body["error"], root) || strings.Contains(body["error"], "private-relative-canary") {
				t.Fatalf("unexpected response fields or private details: %s", rec.Body.String())
			}
		})
	}
}

func TestMarketplaceInstall_TrailConnectedRequestGuards(t *testing.T) {
	for _, tc := range []struct {
		name   string
		body   string
		origin string
		status int
		want   string
	}{
		{"cross-origin", `{"id":"trail","mode":"hub","connected_projects":true}`, "cross-site", http.StatusForbidden, ""},
		{"conflicting selectors", `{"id":"trail","mode":"hub","connected_projects":true,"project_root":"private-project"}`, "same-origin", http.StatusBadRequest, "cannot be combined with a project root"},
		{"direct mode", `{"id":"trail","mode":"direct","connected_projects":true}`, "same-origin", http.StatusBadRequest, "requires Trail hub mode"},
		{"different provider", `{"id":"other","mode":"hub","connected_projects":true}`, "same-origin", http.StatusBadRequest, "requires Trail hub mode"},
		{"missing budget", `{"id":"trail","mode":"hub","connected_projects":true}`, "same-origin", http.StatusBadRequest, "H6_ACTION_BUDGET_REQUIRED"},
		{"disabled selector", `{"id":"trail","mode":"hub","connected_projects":false,"action_timeout":"1s"}`, "same-origin", http.StatusBadRequest, "project binding root unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &Server{mux: http.NewServeMux(), api: api.NewAPI()}
			registerMarketplaceInstallRoutes(s)
			rec := postInstall(t, s, tc.body, tc.origin)
			if rec.Code != tc.status || !strings.Contains(rec.Body.String(), tc.want) || strings.Contains(rec.Body.String(), "private-project") {
				t.Fatalf("status=%d body=%s, want %d with %q", rec.Code, rec.Body, tc.status, tc.want)
			}
		})
	}
}

func TestMarketplaceInstall_TrailConnectedOutcome(t *testing.T) {
	t.Run("empty cohort", func(t *testing.T) {
		rec := httptest.NewRecorder()
		writeMarketplaceConnectedProjects(rec, &appinstall.MarketplaceConnectedProjectsResult{
			DiscoveryComplete: true, Projects: []appinstall.MarketplaceProjectResult{},
		}, nil)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"projects":[]`) {
			t.Fatalf("empty cohort status=%d body=%s", rec.Code, rec.Body)
		}
	})
	t.Run("configured cohort", func(t *testing.T) {
		rec := httptest.NewRecorder()
		project := appinstall.MarketplaceProjectResult{ProjectID: "12345678", Status: "configured", WiringVerified: true, HookRegistrationVerified: true}
		writeMarketplaceConnectedProjects(rec, &appinstall.MarketplaceConnectedProjectsResult{
			DiscoveryComplete: true, Projects: []appinstall.MarketplaceProjectResult{project},
		}, nil)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"hook_registration_verified":true`) ||
			!strings.Contains(rec.Body.String(), `"dispatch_observed":false`) || !strings.Contains(rec.Body.String(), `"status":"configured"`) {
			t.Fatalf("configured cohort status=%d body=%s", rec.Code, rec.Body)
		}
	})
	t.Run("pending cohort", func(t *testing.T) {
		rec := httptest.NewRecorder()
		projects := []appinstall.MarketplaceProjectResult{
			{ProjectID: "12345678", Status: "trust_pending", WiringVerified: true},
			{ProjectID: "87654321", Status: "connection_unverified"},
		}
		guidance := "Review the Trail registrations in /hooks."
		writeMarketplaceConnectedProjects(rec, &appinstall.MarketplaceConnectedProjectsResult{Projects: projects, Guidance: guidance}, errors.New("private-path and raw hook arguments"))
		var response struct {
			appinstall.MarketplaceConnectedProjectsResult
			Code string `json:"code"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		if rec.Code != http.StatusInternalServerError || response.Code != "INSTALL_FAILED" || response.DiscoveryComplete || response.Guidance != guidance ||
			!reflect.DeepEqual(response.Projects, projects) || strings.Contains(rec.Body.String(), "private-path") {
			t.Fatalf("pending cohort status=%d body=%s", rec.Code, rec.Body)
		}
	})
}

func TestMarketplaceInstall_TrailPendingUsesStageGuidance(t *testing.T) {
	for _, tc := range []struct {
		stage, message string
	}{
		{"project_provider_package", "Trail package preparation could not be verified."},
		{"project_native_wiring", "Trail native wiring is unverified for the selected project."},
		{"project_service", "Trail setup could not be verified for the selected project service."},
		{"project_http", "Trail project HTTP readiness could not be verified."},
	} {
		t.Run(tc.stage, func(t *testing.T) {
			rec := httptest.NewRecorder()
			result := api.MarketplaceInstallResult{
				PendingStage: tc.stage, Name: "private-project-name",
				Settlement: api.CommandSettlementV1{CommitState: api.CommandCommitStateCommittedUnverified},
			}
			cause := errors.Join(errors.New("private-path and launch-arguments"), api.ErrManifestHashMismatch)
			writeMarketplaceInstallFailure(context.Background(), rec, "trail", result, cause)
			var body map[string]string
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			want := map[string]string{"code": "INSTALL_FAILED", "error": tc.message}
			if rec.Code != http.StatusInternalServerError || !reflect.DeepEqual(body, want) {
				t.Fatalf("status=%d body=%s, want status 500 and %v", rec.Code, rec.Body.String(), want)
			}
		})
	}
}
