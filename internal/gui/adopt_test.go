package gui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/api/apitest"
	"mcp-local-hub/internal/clients"
	"mcp-local-hub/internal/config"

	toml "github.com/pelletier/go-toml/v2"
)

func setupGUIAdoptTestEnv(t *testing.T, entryName, codexBody string) (codexPath, manifestRoot, stateRoot string) {
	t.Helper()
	root := t.TempDir()
	home := filepath.Join(root, "home")
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatalf("mkdir client config sandbox root: %v", err)
	}
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("LOCALAPPDATA", filepath.Join(root, "localappdata"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(root, "xdg-data"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(root, "xdg-state"))
	// These tests drive the REAL /api/adopt and /api/deadopt routes. BuildAdoptPlan
	// fans out over DefaultScanConfigPaths and BuildDeAdoptPlan calls ProbeHubGate,
	// which GetEntry's EVERY constructed adapter — so an APPDATA-only widening is
	// not enough: opencode/crush/goose (XDG_CONFIG_HOME on all OSes), copilot-cli,
	// kimi-code-cli and mimocode's %ProgramData% managed layer all read real host
	// files without the full set. neutralizeClientConfigPathEnv
	// (client_config_env_isolation_test.go) owns it, APPDATA included.
	neutralizeClientConfigPathEnv(t, home)
	t.Setenv("MCPHUB_ALLOW_CLIENT_CONFIG_SYMLINK", "")
	t.Setenv("MCPHUB_REQUIRE_SINGLE_USER_HOME", "")
	t.Cleanup(api.ResetStrictModeIntentCacheForTest)

	canonical := filepath.Join(root, "bin", api.MCPHubBinaryName())
	if err := os.MkdirAll(filepath.Dir(canonical), 0o700); err != nil {
		t.Fatalf("mkdir canonical parent: %v", err)
	}
	if err := os.WriteFile(canonical, []byte("test mcphub"), 0o700); err != nil {
		t.Fatalf("write canonical mcphub stub: %v", err)
	}
	t.Cleanup(api.SetTestCanonicalMcphubPath(canonical))

	codexPath = filepath.Join(home, ".codex", "config.toml")
	if err := os.MkdirAll(filepath.Dir(codexPath), 0o700); err != nil {
		t.Fatalf("mkdir codex config parent: %v", err)
	}
	if err := os.WriteFile(codexPath, []byte(codexBody), 0o600); err != nil {
		t.Fatalf("seed codex config: %v", err)
	}

	manifestRoot = guiAdoptDefaultManifestDir(t)
	if err := os.MkdirAll(manifestRoot, 0o700); err != nil {
		t.Fatalf("mkdir manifest root: %v", err)
	}
	t.Setenv("MCPHUB_MANIFEST_DIR_OVERRIDE", manifestRoot)

	stateRoot = apitest.ShortHardenedTempDir(t)
	t.Cleanup(api.SetDaemonStateRootForTest(stateRoot))
	t.Cleanup(func() { _ = os.RemoveAll(filepath.Join(manifestRoot, entryName)) })
	return codexPath, manifestRoot, stateRoot
}

func TestWriteAdoptExecuteErrorProjectsLeaseNamespaceReasonWithoutCause(t *testing.T) {
	canary := `private-path-canary foreign-sid-canary secret-canary`
	err := &api.AdoptStageError{
		Stage: "lease-acquire", CommitState: "uncommitted",
		Cause: &api.LeaseFailure{
			FailureID: "E_ADOPT_LEASE_NAMESPACE_REFUSED",
			ReasonID:  api.AdoptLeaseReasonNamespaceLegacyDACL,
			Action:    api.AdoptLeaseActionMigrateLegacy,
		},
	}
	rec := httptest.NewRecorder()
	writeAdoptExecuteError(rec, fmt.Errorf("%s: %w", canary, err), http.StatusInternalServerError, "ADOPT_FAILED")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, want := range []string{`"error":"E_ADOPT_LEASE_NAMESPACE_REFUSED"`, `"reason_id":"namespace-legacy-dacl"`, `"action":"migrate-legacy-lease-namespace"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %s in %s", want, body)
		}
	}
	for _, forbidden := range []string{"private-path-canary", "foreign-sid-canary", "secret-canary"} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("GUI response leaked %q in %s", forbidden, body)
		}
	}
	common := httptest.NewRecorder()
	private := &adoptOpaqueFailureFixture{cause: errors.Join(err, fs.ErrExist, &api.LeaseFailure{FailureID: "E_ADOPT_LEASE_CLEANUP"})}
	if status, code := adoptExecuteErrorStatus(private); status != http.StatusInternalServerError || code != "ADOPT_FAILED" {
		t.Fatal("generic filesystem existence cause changed the lease classification")
	}
	writeAdoptExecuteError(common, private, http.StatusInternalServerError, "ADOPT_FAILED", projectServiceExecutionFacts(private))
	commonBody := decodeAdoptJSON(t, common)
	if commonBody["project_service_uncommitted"] != true || commonBody["reason_id"] != "namespace-legacy-dacl" || commonBody["action"] != "migrate-legacy-lease-namespace" {
		t.Fatal("common partial outcome replaced the original lease failure channel")
	}
}

type adoptOpaqueFailureFixture struct{ cause error }

func (*adoptOpaqueFailureFixture) Error() string {
	return "synthetic opaque failure"
}
func (e *adoptOpaqueFailureFixture) Unwrap() error {
	return e.cause
}

func TestAdoptManifestNameConflictSurvivesOpaqueFailure(t *testing.T) {
	root := filepath.Join(t.TempDir(), "synthetic-private-name-conflict")
	const name = "common-producer-name-conflict-fixture"
	path := filepath.Join(root, name, "manifest.yaml")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("synthetic-private-manifest-preimage"), 0o600); err != nil {
		t.Fatal(err)
	}
	disk := api.NewAPI().ManifestCreateIn(root, name, "must not replace the existing file")
	if !errors.Is(disk, api.ErrManifestNameExists) {
		t.Fatal("real manifest owner did not issue the expected typed conflict")
	}
	for _, row := range []struct {
		name  string
		cause error
	}{
		{name: "disk", cause: disk},
		{name: "embedded", cause: fmt.Errorf("%s: %w", root, api.ErrManifestNameEmbedded)},
	} {
		t.Run(row.name, func(t *testing.T) {
			stage := &api.AdoptStageError{Stage: "manifest-create", CommitState: "pending", Cause: row.cause}
			// The GUI cannot construct the API's private operation. An opaque
			// error tests this consumer's typed contract without exporting one.
			for _, err := range []error{stage, &adoptOpaqueFailureFixture{cause: errors.Join(stage, context.Canceled)}} {
				planStatus, planCode := adoptPlanErrorStatus(err)
				executeStatus, executeCode := adoptExecuteErrorStatus(err)
				if planStatus != http.StatusConflict || executeStatus != http.StatusConflict || planCode != "NAME_CONFLICT" || executeCode != "NAME_CONFLICT" {
					t.Fatal("manifest name conflict changed classification through an opaque boundary")
				}
				plan := httptest.NewRecorder()
				writeAdoptPlanError(plan, err)
				execute := httptest.NewRecorder()
				writeAdoptExecuteError(execute, err, executeStatus, executeCode, projectServiceExecutionFacts(err))
				if plan.Code != http.StatusConflict || execute.Code != http.StatusConflict || decodeAdoptJSON(t, plan)["code"] != "NAME_CONFLICT" || decodeAdoptJSON(t, execute)["code"] != "NAME_CONFLICT" || decodeAdoptJSON(t, execute)["project_service_publication_pending"] != true {
					t.Fatal("HTTP response lost typed conflict or pending publication facts")
				}
				if strings.Contains(plan.Body.String(), "synthetic-private-name-conflict") || strings.Contains(execute.Body.String(), "synthetic-private-name-conflict") {
					t.Fatal("HTTP error exposed the manifest owner's private path")
				}
			}
		})
	}
}

func TestWriteAdoptExecuteErrorProjectsOpaqueActionBudget(t *testing.T) {
	for _, row := range []struct {
		cause error
		code  string
	}{
		{cause: api.ErrCodexSharedStdioActionBudgetRequired, code: "H6_ACTION_BUDGET_REQUIRED"},
		{cause: api.ErrCodexSharedStdioActionBudgetInvalid, code: "H6_ACTION_BUDGET_INVALID"},
	} {
		t.Run(row.code, func(t *testing.T) {
			err := &adoptOpaqueFailureFixture{cause: errors.Join(row.cause, &api.LeaseFailure{FailureID: "E_ADOPT_LEASE_CLEANUP"})}
			response := httptest.NewRecorder()
			writeAdoptExecuteError(response, err, http.StatusInternalServerError, "ADOPT_FAILED")
			if response.Code != http.StatusBadRequest || decodeAdoptJSON(t, response)["code"] != row.code {
				t.Fatal("opaque failure changed the existing typed action-budget projection")
			}
		})
	}
}

func TestWriteAdoptExecuteErrorProjectsFirstTypedLeaseCleanup(t *testing.T) {
	cleanup := &api.LeaseFailure{FailureID: "E_ADOPT_LEASE_CLEANUP"}
	unknown := &api.LeaseFailure{FailureID: "synthetic-private-unknown-lease-id"}
	namespace := &api.LeaseFailure{FailureID: "E_ADOPT_LEASE_NAMESPACE_REFUSED", ReasonID: api.AdoptLeaseReasonNamespaceLegacyDACL, Action: api.AdoptLeaseActionMigrateLegacy}
	for _, row := range []struct {
		name        string
		cause       error
		wantError   string
		nameClash   bool
		legacyOuter bool
	}{
		{name: "cleanup", cause: cleanup, wantError: "E_ADOPT_LEASE_CLEANUP"},
		{name: "cleanup-joined", cause: errors.Join(cleanup, errors.New("synthetic-private-cleanup-cause")), wantError: "E_ADOPT_LEASE_CLEANUP"},
		{name: "first-cleanup", cause: errors.Join(cleanup, namespace), wantError: "E_ADOPT_LEASE_CLEANUP"},
		{name: "first-unknown", cause: errors.Join(unknown, cleanup), wantError: "internal error"},
		{name: "empty-id", cause: &api.LeaseFailure{}, wantError: "internal error"},
		{name: "private-string-mimic", cause: errors.New("synthetic-private E_ADOPT_LEASE_CLEANUP"), wantError: "internal error"},
		{name: "generic-exists", cause: fs.ErrExist, wantError: "internal error"},
		{name: "manifest-with-cleanup", cause: errors.Join(api.ErrManifestNameExists, cleanup), wantError: "E_ADOPT_LEASE_CLEANUP", nameClash: true},
		{name: "legacy-exact-outer", cause: errors.New("E_ADOPT_LEASE_CLEANUP"), wantError: "E_ADOPT_LEASE_CLEANUP", legacyOuter: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			stage := &api.AdoptStageError{Stage: "lease-release", CommitState: "pending", Cause: row.cause}
			var err error = &adoptOpaqueFailureFixture{cause: errors.Join(stage, context.Canceled)}
			if row.legacyOuter {
				err = row.cause
			}
			status, code := adoptExecuteErrorStatus(err)
			wantStatus, wantCode := http.StatusInternalServerError, "ADOPT_FAILED"
			if row.nameClash {
				wantStatus, wantCode = http.StatusConflict, "NAME_CONFLICT"
			}
			response := httptest.NewRecorder()
			writeAdoptExecuteError(response, err, status, code, projectServiceExecutionFacts(err))
			body := decodeAdoptJSON(t, response)
			if response.Code != wantStatus || body["code"] != wantCode || body["error"] != row.wantError {
				t.Fatalf("typed lease projection changed selected outcome: status=%d body=%#v", response.Code, body)
			}
			if !row.legacyOuter && body["project_service_publication_pending"] != true {
				t.Fatal("typed projection lost the actual stage commit fact")
			}
			if _, exists := body["reason_id"]; exists {
				t.Fatal("projection selected a later namespace lease instead of the first failure")
			}
			if strings.Contains(response.Body.String(), "synthetic-private") {
				t.Fatal("unknown identifier or private cause reached the HTTP body")
			}
		})
	}
}

func TestAdoptTypedReparseRefusalPreservesSafeProjection(t *testing.T) {
	for _, row := range []struct {
		name  string
		cause error
		typed bool
	}{
		{name: "actual-identity", cause: api.ErrSecureWriteReparsePointRefused, typed: true},
		{name: "parent-insecure", cause: api.ErrSecureWriteParentInsecure},
		{name: "private-string-mimic", cause: errors.New("synthetic-private pre-existing reparse point refused")},
		{name: "ordinary-access", cause: fmt.Errorf("synthetic-private path: %w", fs.ErrPermission)},
	} {
		t.Run(row.name, func(t *testing.T) {
			err := &adoptOpaqueFailureFixture{cause: &api.AdoptStageError{Stage: "provenance-capture", CommitState: "pending", Cause: row.cause}}
			planStatus, planCode := adoptPlanErrorStatus(err)
			if planStatus != http.StatusBadRequest || planCode != "BAD_INPUT" {
				t.Fatal("execute-only reparse identity changed plan classification")
			}
			status, code := adoptExecuteErrorStatus(err)
			wantStatus, wantCode, wantError := http.StatusInternalServerError, "ADOPT_FAILED", "internal error"
			if row.typed {
				wantStatus, wantCode, wantError = http.StatusConflict, "SYMLINK_CONSENT_REQUIRED", "pre-existing reparse point refused"
			}
			response := httptest.NewRecorder()
			writeAdoptExecuteError(response, err, status, code, projectServiceExecutionFacts(err))
			body := decodeAdoptJSON(t, response)
			if response.Code != wantStatus || body["code"] != wantCode || body["error"] != wantError || body["project_service_publication_pending"] != true || strings.Contains(response.Body.String(), "synthetic-private") {
				t.Fatal("typed reparse status/body lost its safe class or changed a neighboring failure")
			}
		})
	}
}

func guiAdoptDefaultManifestDir(t *testing.T) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		return filepath.Join(string(os.PathSeparator), "nonexistent", "mcphub", "servers")
	}
	exeDir := filepath.Dir(exe)
	sibling := filepath.Join(exeDir, "servers")
	if st, err := os.Stat(sibling); err == nil && st.IsDir() {
		return sibling
	}
	parent := filepath.Join(exeDir, "..", "servers")
	if st, err := os.Stat(parent); err == nil && st.IsDir() {
		return parent
	}
	return sibling
}

func postAdoptTest(t *testing.T, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	if path == "/api/adopt" {
		setupReadyGUIAdoptSupervisor(t)
	}
	s := newEphemeralServer(t, Config{})
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	return rec
}

func TestProjectServiceRoutesAreExplicitAndRejectUnknownSelectors(t *testing.T) {
	cases := []struct{ path, body, want string }{
		{"/api/adopt/project-service/plan", `{"project_service":"unknown","intent":"define-stopped","entry":"fixture","client":"unsupported-client","action_timeout":"1s"}`, "PROJECT_SERVICE_KIND_INVALID"},
		{"/api/adopt/project-service/execute", `{"project_service":"graft","intent":"unknown","entry":"fixture","client":"unsupported-client","action_timeout":"1s"}`, "PROJECT_SERVICE_INTENT_INVALID"},
	}
	for _, test := range cases {
		t.Run(test.path, func(t *testing.T) {
			s := newEphemeralServer(t, Config{})
			get := httptest.NewRecorder()
			s.mux.ServeHTTP(get, httptest.NewRequest(http.MethodGet, test.path, nil))
			if get.Code != http.StatusMethodNotAllowed || get.Header().Get("Allow") != "POST" {
				t.Fatal("explicit project-service route is missing or changed its method contract")
			}
			request := httptest.NewRequest(http.MethodPost, test.path, strings.NewReader(test.body))
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			s.mux.ServeHTTP(response, request)
			if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), test.want) {
				t.Fatalf("unknown explicit selector reached another operation: status=%d body=%s", response.Code, response.Body.String())
			}
			s.api = nil
			missingOwner := httptest.NewRecorder()
			s.mux.ServeHTTP(missingOwner, httptest.NewRequest(http.MethodPost, test.path, strings.NewReader(`{"project_service":"graft","intent":"define-stopped"}`)))
			if missingOwner.Code != http.StatusInternalServerError {
				t.Fatal("common route substituted a fresh API for its missing original lifetime owner")
			}
		})
	}
}

func TestProjectServiceGuidanceSurvivesRedactedHTTPFailure(t *testing.T) {
	const private = "synthetic-private-token C:/private/profile/config.toml"
	err := &adoptOpaqueFailureFixture{cause: errors.New(private)}
	hint := projectServiceSourceHint{clients.CodexSourceInstallLayoutUnsupported}
	const wantHint = "Hub could not verify the installation layout of the selected Codex executable."
	for _, test := range []struct {
		name         string
		write        func(http.ResponseWriter)
		status       int
		code         string
		wantGuidance bool
	}{
		{"explicit plan", func(w http.ResponseWriter) { writeAdoptPlanError(w, err, hint) }, http.StatusBadRequest, "BAD_INPUT", true},
		{"explicit execute", func(w http.ResponseWriter) {
			writeAdoptExecuteErrorWithGuidance(w, err, http.StatusInternalServerError, "ADOPT_FAILED", hint,
				map[string]bool{"project_service_uncommitted": true})
		}, http.StatusInternalServerError, "ADOPT_FAILED", true},
		{"legacy plan", func(w http.ResponseWriter) { writeAdoptPlanError(w, err) }, http.StatusBadRequest, "BAD_INPUT", false},
		{"legacy execute", func(w http.ResponseWriter) {
			writeAdoptExecuteError(w, err, http.StatusInternalServerError, "ADOPT_FAILED")
		}, http.StatusInternalServerError, "ADOPT_FAILED", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			test.write(rec)
			body := decodeAdoptJSON(t, rec)
			if rec.Code != test.status || body["code"] != test.code || body["error"] != "internal error" ||
				strings.Contains(rec.Body.String(), "synthetic-private-token") || strings.Contains(rec.Body.String(), "C:/private/") {
				t.Fatalf("redacted response changed: status=%d body=%s", rec.Code, rec.Body)
			}
			if text, present := body["project_source_guidance"]; present != test.wantGuidance || (present && text != wantHint) {
				t.Fatalf("unexpected guidance in response: %s", rec.Body)
			}
			if test.name == "explicit execute" && body["project_service_uncommitted"] != true {
				t.Fatalf("guidance displaced existing facts: %s", rec.Body)
			}
		})
	}
}

func TestProjectServicePartialPublicationSurvivesRedactedHTTPFailure(t *testing.T) {
	err := &api.AdoptStageError{Stage: "manifest-verify", CommitState: "committed_unverified", Cause: errors.New("synthetic-private-provider-cause")}
	response := httptest.NewRecorder()
	private := &adoptOpaqueFailureFixture{cause: err}
	writeAdoptExecuteError(response, private, http.StatusInternalServerError, "ADOPT_FAILED", projectServiceExecutionFacts(private))
	body := decodeAdoptJSON(t, response)
	if body["project_service_committed_unverified"] != true || body["error"] != "internal error" || strings.Contains(response.Body.String(), "synthetic-private-provider-cause") {
		t.Fatal("redaction erased the actual partial publication or exposed its cause")
	}
	legacy := httptest.NewRecorder()
	writeAdoptExecuteError(legacy, err, http.StatusInternalServerError, "ADOPT_FAILED")
	if _, exists := decodeAdoptJSON(t, legacy)["project_service_committed_unverified"]; exists {
		t.Fatal("ordinary route acquired an unrequested project-service field")
	}
}

func setupReadyGUIAdoptSupervisor(t *testing.T) {
	t.Helper()
	stateRoot, err := api.DaemonStateDir()
	if err != nil {
		t.Fatalf("resolve test daemon state root: %v", err)
	}
	// ExecuteAdopt's receiving gate requires the post-write intent to be
	// observed through supervisor IPC. Plan-only requests intentionally do not
	// start this fixture: their no-mutation assertion includes absent intent.
	startReadySupervisorFixture(t, stateRoot, nil)
}

func decodeAdoptJSON(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode response: %v\n%s", err, rec.Body.String())
	}
	return body
}

func TestAdoptPlanRouteReturnsPreviewWithoutMutating(t *testing.T) {
	entry := "gui-adopt-plan"
	codexPath, manifestRoot, stateRoot := setupGUIAdoptTestEnv(t, entry, `[profile.default]
model = "gpt-5"

[mcp_servers.gui-adopt-plan]
command = "go"
args = ["version"]
`)
	before, err := os.ReadFile(codexPath)
	if err != nil {
		t.Fatalf("read codex config before plan: %v", err)
	}

	rec := postAdoptTest(t, "/api/adopt/plan", `{"entry":"gui-adopt-plan","client":"codex-cli","port":9321}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	body := decodeAdoptJSON(t, rec)
	if body["ManifestName"] != entry {
		t.Fatalf("ManifestName=%#v, want %q", body["ManifestName"], entry)
	}
	if body["Port"] != float64(9321) {
		t.Fatalf("Port=%#v, want 9321", body["Port"])
	}
	adoptClients, _ := body["AdoptClients"].([]any)
	if len(adoptClients) != 1 || adoptClients[0] != "codex-cli" {
		t.Fatalf("AdoptClients=%#v, want [codex-cli]", body["AdoptClients"])
	}
	if targets, _ := body["symlink_targets"].([]any); len(targets) != 0 {
		t.Fatalf("symlink_targets=%#v, want []", body["symlink_targets"])
	}
	after, err := os.ReadFile(codexPath)
	if err != nil {
		t.Fatalf("read codex config after plan: %v", err)
	}
	if !bytes.Equal(before, after) {
		t.Fatalf("plan route mutated codex config\nbefore:\n%s\nafter:\n%s", before, after)
	}
	if _, err := os.Stat(filepath.Join(manifestRoot, entry, "manifest.yaml")); !os.IsNotExist(err) {
		t.Fatalf("plan route wrote manifest; stat err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(stateRoot, "supervisor-intent.json")); !os.IsNotExist(err) {
		t.Fatalf("plan route wrote supervisor intent; stat err=%v", err)
	}
}

func TestAdoptRouteExecutesManifestIntentAndRepointsClient(t *testing.T) {
	entry := "gui-adopt-execute"
	codexPath, manifestRoot, stateRoot := setupGUIAdoptTestEnv(t, entry, `[profile.default]
model = "gpt-5"

[mcp_servers.keep]
url = "http://example.invalid/mcp"

[mcp_servers.gui-adopt-execute]
command = "go"
args = ["version"]
	`)

	sideEffectsBefore := testInstallAutostartFixture.snapshot()
	rec := postAdoptTest(t, "/api/adopt", `{"entry":"gui-adopt-execute","client":"codex-cli","port":9322}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status=%d, want 201; body=%s", rec.Code, rec.Body.String())
	}
	sideEffectsAfter := testInstallAutostartFixture.snapshot()
	if got := sideEffectsAfter.schedulerFactoryCalls - sideEffectsBefore.schedulerFactoryCalls; got != 1 {
		t.Fatalf("scheduler factory calls delta = %d, want 1", got)
	}
	if got := sideEffectsAfter.schedulerListCalls - sideEffectsBefore.schedulerListCalls; got != 1 {
		t.Fatalf("scheduler List calls delta = %d, want 1", got)
	}
	if got := sideEffectsAfter.schedulerListPrefix; got != "mcp-local-hub-gui-adopt-execute-" {
		t.Fatalf("scheduler List prefix = %q, want %q", got, "mcp-local-hub-gui-adopt-execute-")
	}
	if got := sideEffectsAfter.schedulerDeleteCalls - sideEffectsBefore.schedulerDeleteCalls; got != 0 {
		t.Fatalf("scheduler Delete calls delta = %d, want 0", got)
	}
	if got := sideEffectsAfter.schedulerUnexpectedOps - sideEffectsBefore.schedulerUnexpectedOps; got != 0 {
		t.Fatalf("unexpected scheduler operations delta = %d, want 0", got)
	}
	if got := sideEffectsAfter.statusCalls - sideEffectsBefore.statusCalls; got != 1 {
		t.Fatalf("autostart Status calls delta = %d, want 1", got)
	}
	if got := sideEffectsAfter.enableCalls - sideEffectsBefore.enableCalls; got != 0 {
		t.Fatalf("autostart Enable calls delta = %d, want 0 for an enabled owner", got)
	}
	if got := sideEffectsAfter.startOwnerCalls - sideEffectsBefore.startOwnerCalls; got != 0 {
		t.Fatalf("injected autostart owner start calls delta = %d, want 0 with the ready supervisor fixture", got)
	}
	body := decodeAdoptJSON(t, rec)
	if body["name"] != entry || body["port"] != float64(9322) {
		t.Fatalf("response=%#v, want name %q port 9322", body, entry)
	}

	manifestBytes, err := os.ReadFile(filepath.Join(manifestRoot, entry, "manifest.yaml"))
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	manifest, err := config.ParseManifest(bytes.NewReader(manifestBytes))
	if err != nil {
		t.Fatalf("parse manifest: %v\n%s", err, manifestBytes)
	}
	if manifest.Name != entry || manifest.Daemons[0].Port != 9322 {
		t.Fatalf("manifest name/port = %q/%d, want %q/9322", manifest.Name, manifest.Daemons[0].Port, entry)
	}
	intent, err := api.ReadSupervisorIntent(filepath.Join(stateRoot, "supervisor-intent.json"))
	if err != nil {
		t.Fatalf("ReadSupervisorIntent: %v", err)
	}
	if len(intent.Daemons) != 1 || intent.Daemons[0].Server != entry {
		t.Fatalf("intent daemons=%#v, want one daemon for %q", intent.Daemons, entry)
	}

	var root map[string]any
	after, err := os.ReadFile(codexPath)
	if err != nil {
		t.Fatalf("read codex config: %v", err)
	}
	if err := toml.Unmarshal(after, &root); err != nil {
		t.Fatalf("decode codex TOML: %v\n%s", err, after)
	}
	servers := root["mcp_servers"].(map[string]any)
	adopted := servers[entry].(map[string]any)
	if adopted["url"] != "http://127.0.0.1:9322/mcp" {
		t.Fatalf("adopted url=%#v, want hub URL", adopted["url"])
	}
	if _, hasCommand := adopted["command"]; hasCommand {
		t.Fatalf("adopted client entry still has command: %#v", adopted)
	}
	if _, ok := servers["keep"]; !ok {
		t.Fatalf("foreign mcp_servers.keep table not preserved: %#v", servers)
	}
}

func TestAdoptHandler_GlobalCodexSameNamePathHasNoHSettlement(t *testing.T) {
	entry := "gui-global-only-codex"
	codexPath, _, stateRoot := setupGUIAdoptTestEnv(t, entry, `[mcp_servers.gui-global-only-codex]
command = "go"
args = ["version"]
`)
	rec := postAdoptTest(t, "/api/adopt", `{"entry":"gui-global-only-codex","client":"codex-cli","port":9345}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status=%d, want 201; body=%s", rec.Code, rec.Body.String())
	}
	body := decodeAdoptJSON(t, rec)
	if _, present := body["client_config_settlements"]; present {
		t.Fatalf("global-only GUI response fabricated H field: %#v", body)
	}
	var root map[string]any
	globalBytes, err := os.ReadFile(codexPath)
	if err != nil || toml.Unmarshal(globalBytes, &root) != nil {
		t.Fatalf("read/decode global config: %v", err)
	}
	servers := root["mcp_servers"].(map[string]any)
	if _, ok := servers[entry].(map[string]any); !ok {
		t.Fatalf("same-name global entry missing: %#v", servers)
	}
	if _, ok := servers[entry+"-mcphub"]; ok {
		t.Fatalf("unexpected global alias: %#v", servers)
	}
	if raw, readErr := os.ReadFile(filepath.Join(stateRoot, api.SupervisorEventLogFileLeaf)); readErr == nil && bytes.Contains(raw, []byte(`"event":"client-config-settled"`)) {
		t.Fatalf("global-only GUI emitted H event: %s", raw)
	}
}

func TestAdoptPlanRouteNeverSerializesSecretValues(t *testing.T) {
	entry := "gui-adopt-secret"
	apiKey := "literal-" + "secret-value"
	setupGUIAdoptTestEnv(t, entry, fmt.Sprintf(`[mcp_servers.gui-adopt-secret]
command = "go"
args = ["version"]

[mcp_servers.gui-adopt-secret.env]
API_KEY = %q
VISIBLE = "not-secret"
`, apiKey))

	rec := postAdoptTest(t, "/api/adopt/plan", `{"entry":"gui-adopt-secret","client":"codex-cli","port":9323}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	raw := rec.Body.String()
	if strings.Contains(raw, apiKey) {
		t.Fatalf("plan JSON leaked secret value:\n%s", raw)
	}
	if strings.Contains(raw, "secretValues") {
		t.Fatalf("plan JSON serialized unexported secretValues field:\n%s", raw)
	}
	if !strings.Contains(raw, "GUI_ADOPT_SECRET_API_KEY") {
		t.Fatalf("plan JSON omitted secret-routed key name:\n%s", raw)
	}
}

// Claim 21 (codex bot PR #528 finding 6) — the /api/adopt/plan response must NOT
// serialize the internal presentAtBuild set (a regression of the byte-unchanged
// plan wire shape, design claim 9). The field is UNEXPORTED, so it can never leak
// through adoptPlanResponse's *api.AdoptPlan embed.
func TestAdoptPlanRouteNeverSerializesPresentAtBuild(t *testing.T) {
	entry := "gui-adopt-wire"
	setupGUIAdoptTestEnv(t, entry, `[mcp_servers.gui-adopt-wire]
command = "go"
args = ["version"]
`)
	rec := postAdoptTest(t, "/api/adopt/plan", `{"entry":"gui-adopt-wire","client":"codex-cli","port":9325}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	raw := rec.Body.String()
	for _, forbidden := range []string{"present_at_build", "presentAtBuild", "PresentAtBuild"} {
		if strings.Contains(raw, forbidden) {
			t.Fatalf("plan JSON leaked the internal present-at-build field %q:\n%s", forbidden, raw)
		}
	}
	if !strings.Contains(raw, "gui-adopt-wire") {
		t.Fatalf("plan JSON missing expected preview fields:\n%s", raw)
	}
}

func TestAdoptRouteSymlinkConsentRequiredThenAllowed(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Log("attempting Windows symlink test; host may require Developer Mode or elevation")
	}
	entry := "gui-adopt-symlink"
	codexPath, _, _ := setupGUIAdoptTestEnv(t, entry, `[mcp_servers.gui-adopt-symlink]
command = "go"
args = ["version"]
`)
	realTarget := filepath.Join(filepath.Dir(filepath.Dir(codexPath)), "dotfiles", ".codex", "config.toml")
	if err := os.MkdirAll(filepath.Dir(realTarget), 0o700); err != nil {
		t.Fatalf("mkdir real target parent: %v", err)
	}
	if err := os.Rename(codexPath, realTarget); err != nil {
		t.Fatalf("move codex config to real target: %v", err)
	}
	if err := os.Symlink(realTarget, codexPath); err != nil {
		t.Skipf("symlink unsupported on this host: %v", err)
	}

	plan := postAdoptTest(t, "/api/adopt/plan", `{"entry":"gui-adopt-symlink","client":"codex-cli","port":9324}`)
	if plan.Code != http.StatusOK {
		t.Fatalf("plan status=%d, want 200; body=%s", plan.Code, plan.Body.String())
	}
	planBody := decodeAdoptJSON(t, plan)
	targets, _ := planBody["symlink_targets"].([]any)
	if len(targets) != 1 {
		t.Fatalf("symlink_targets=%#v, want one target", planBody["symlink_targets"])
	}
	target := targets[0].(map[string]any)
	if target["client"] != "codex-cli" || !sameGUIAdoptPath(target["resolved_path"].(string), realTarget) {
		t.Fatalf("symlink target=%#v, want codex-cli -> %s", target, realTarget)
	}

	withoutConsent := postAdoptTest(t, "/api/adopt", `{"entry":"gui-adopt-symlink","client":"codex-cli","port":9324}`)
	if withoutConsent.Code != http.StatusConflict {
		t.Fatalf("status=%d, want 409; body=%s", withoutConsent.Code, withoutConsent.Body.String())
	}
	if code := decodeAdoptJSON(t, withoutConsent)["code"]; code != "SYMLINK_CONSENT_REQUIRED" {
		t.Fatalf("code=%#v, want SYMLINK_CONSENT_REQUIRED", code)
	}

	withConsentBody, err := json.Marshal(map[string]any{
		"entry":           "gui-adopt-symlink",
		"client":          "codex-cli",
		"port":            9324,
		"symlink_consent": targets,
	})
	if err != nil {
		t.Fatalf("marshal consent body: %v", err)
	}
	withConsent := postAdoptTest(t, "/api/adopt", string(withConsentBody))
	if withConsent.Code != http.StatusCreated {
		t.Fatalf("status=%d, want 201; body=%s", withConsent.Code, withConsent.Body.String())
	}
	if api.InteractiveSymlinkConsent != nil {
		t.Fatalf("GUI adopt must not install process-global InteractiveSymlinkConsent")
	}
	if info, err := os.Lstat(codexPath); err != nil {
		t.Fatalf("lstat original codex path: %v", err)
	} else if info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("codex config link type not preserved; mode=%v", info.Mode())
	}
	targetBytes, err := os.ReadFile(realTarget)
	if err != nil {
		t.Fatalf("read real target after adopt: %v", err)
	}
	var root map[string]any
	if err := toml.Unmarshal(targetBytes, &root); err != nil {
		t.Fatalf("decode real target TOML: %v\n%s", err, targetBytes)
	}
	adopted := root["mcp_servers"].(map[string]any)[entry].(map[string]any)
	if adopted["url"] != "http://127.0.0.1:9324/mcp" {
		t.Fatalf("target adopted url=%#v, want hub URL", adopted["url"])
	}
}

func TestAdoptRouteRejectsFreshSymlinkTargetMissingFromReviewedConsent(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Log("attempting Windows symlink test; host may require Developer Mode or elevation")
	}
	entry := "gui-adopt-stale-symlink"
	codexPath, _, _ := setupGUIAdoptTestEnv(t, entry, `[mcp_servers.gui-adopt-stale-symlink]
command = "go"
args = ["version"]
`)
	home := filepath.Dir(filepath.Dir(codexPath))
	cursorPath := filepath.Join(home, ".cursor", "mcp.json")
	if err := os.MkdirAll(filepath.Dir(cursorPath), 0o700); err != nil {
		t.Fatalf("mkdir cursor config parent: %v", err)
	}
	if err := os.WriteFile(cursorPath, []byte(`{
  "mcpServers": {
    "gui-adopt-stale-symlink": {
      "command": "go",
      "args": ["version"]
    }
  }
}
`), 0o600); err != nil {
		t.Fatalf("seed cursor config: %v", err)
	}

	planBody, err := json.Marshal(map[string]any{
		"entry":   entry,
		"client":  "codex-cli",
		"clients": []string{"codex-cli", "cursor"},
		"port":    9326,
	})
	if err != nil {
		t.Fatalf("marshal plan body: %v", err)
	}
	plan := postAdoptTest(t, "/api/adopt/plan", string(planBody))
	if plan.Code != http.StatusOK {
		t.Fatalf("plan status=%d, want 200; body=%s", plan.Code, plan.Body.String())
	}
	if targets, _ := decodeAdoptJSON(t, plan)["symlink_targets"].([]any); len(targets) != 0 {
		t.Fatalf("initial symlink_targets=%#v, want none", targets)
	}

	realTarget := filepath.Join(home, "dotfiles", ".cursor", "mcp.json")
	if err := os.MkdirAll(filepath.Dir(realTarget), 0o700); err != nil {
		t.Fatalf("mkdir cursor real target parent: %v", err)
	}
	if err := os.Rename(cursorPath, realTarget); err != nil {
		t.Fatalf("move cursor config to real target: %v", err)
	}
	if err := os.Symlink(realTarget, cursorPath); err != nil {
		t.Skipf("symlink unsupported on this host: %v", err)
	}

	executeBody, err := json.Marshal(map[string]any{
		"entry":           entry,
		"client":          "codex-cli",
		"clients":         []string{"codex-cli", "cursor"},
		"port":            9326,
		"symlink_consent": []any{},
	})
	if err != nil {
		t.Fatalf("marshal execute body: %v", err)
	}
	rec := postAdoptTest(t, "/api/adopt", string(executeBody))
	if rec.Code != http.StatusConflict {
		t.Fatalf("status=%d, want 409 for unreviewed fresh symlink target; body=%s", rec.Code, rec.Body.String())
	}
	if code := decodeAdoptJSON(t, rec)["code"]; code != "SYMLINK_CONSENT_REQUIRED" {
		t.Fatalf("code=%#v, want SYMLINK_CONSENT_REQUIRED", code)
	}
}

func TestAdoptRouteExecuteFailureRedactsAbsolutePath(t *testing.T) {
	entry := "gui-adopt-redact-path"
	codexPath, _, stateRoot := setupGUIAdoptTestEnv(t, entry, `[mcp_servers.gui-adopt-redact-path]
command = "go"
args = ["version"]
`)
	leakyPath := filepath.Join(filepath.Dir(codexPath), "private-user-path", "config.toml")
	canary := leakyPath + "?token=gui-lease-redaction-canary\x1b[2J" + strings.Repeat("x", 512)
	orig := clients.WriteConfigFile
	clients.WriteConfigFile = func(path string, contents []byte) error {
		return fmt.Errorf("synthetic write failure at %s", canary)
	}
	t.Cleanup(func() { clients.WriteConfigFile = orig })

	rec := postAdoptTest(t, "/api/adopt", `{"entry":"gui-adopt-redact-path","client":"codex-cli","port":9327}`)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status=%d, want 500; body=%s", rec.Code, rec.Body.String())
	}
	body := decodeAdoptJSON(t, rec)
	if body["code"] != "ADOPT_FAILED" {
		t.Fatalf("code=%#v, want ADOPT_FAILED", body["code"])
	}
	if body["error"] != "internal error" {
		t.Fatalf("error=%#v, want redacted internal error", body["error"])
	}
	if strings.Contains(rec.Body.String(), canary) || strings.Contains(rec.Body.String(), leakyPath) {
		t.Fatalf("execute error leaked canary/path in response: %s", rec.Body.String())
	}
	if logBytes, err := os.ReadFile(filepath.Join(stateRoot, api.SupervisorEventLogFileLeaf)); err == nil && strings.Contains(string(logBytes), canary) {
		t.Fatalf("execute error leaked canary into event log: %s", logBytes)
	}
}

type guiCleanupFailureLeaseOwner struct {
	inner api.AdoptLeaseOwner
	cause error
}

func (o guiCleanupFailureLeaseOwner) AcquireAdoptLease(manifest string) (api.AdoptLease, bool, error) {
	lease, acquired, err := o.inner.AcquireAdoptLease(manifest)
	if err != nil || !acquired {
		return lease, acquired, err
	}
	return guiCleanupFailureLease{inner: lease, cause: o.cause}, true, nil
}

type guiCleanupFailureLease struct {
	inner api.AdoptLease
	cause error
}

func (l guiCleanupFailureLease) Unlock() error { return l.inner.Unlock() }
func (l guiCleanupFailureLease) ReleaseAndRemove() error {
	if err := l.inner.ReleaseAndRemove(); err != nil {
		return err
	}
	return l.cause
}

func TestAdoptRouteLeaseCleanupFailureRedactsRealOwnerCanary(t *testing.T) {
	entry := "gui-lease-cleanup"
	secret := "gui-source-" + "secret-DO-NOT-LEAK"
	_, _, stateRoot := setupGUIAdoptTestEnv(t, entry, `[mcp_servers.gui-lease-cleanup]
command = "go"
args = ["version"]
`)
	canaryPath := filepath.Join(t.TempDir(), "gui-lease-cleanup.lease")
	canary := canaryPath + " token=" + "gui-unlock-" + "canary" + "\x1b[2J"
	s := newEphemeralServer(t, Config{AdoptLeaseOwner: guiCleanupFailureLeaseOwner{inner: api.NewAdoptLeaseOwner(), cause: errors.New(canary)}, AdoptReceivingVerifier: func(context.Context, *api.API, *api.AdoptPlan, *api.AdoptProvenanceRecord) error { return nil }})
	req := httptest.NewRequest(http.MethodPost, "/api/adopt", strings.NewReader(`{"entry":"gui-lease-cleanup","client":"codex-cli","port":9343}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status=%d, want 500; body=%s", rec.Code, rec.Body.String())
	}
	body := decodeAdoptJSON(t, rec)
	if body["code"] != "ADOPT_FAILED" || body["error"] != "E_ADOPT_LEASE_CLEANUP" {
		t.Fatalf("response=%#v, want safe typed lease cleanup failure", body)
	}
	if strings.Contains(rec.Body.String(), canary) || strings.Contains(rec.Body.String(), secret) || strings.Contains(rec.Body.String(), canaryPath) {
		t.Fatalf("HTTP body leaked canary/path/secret: %s", rec.Body.String())
	}
	raw, err := os.ReadFile(filepath.Join(stateRoot, api.SupervisorEventLogFileLeaf))
	if err != nil {
		t.Fatalf("read supervisor event log: %v", err)
	}
	if !bytes.Contains(raw, []byte(`"event":"adopt-lease-failed"`)) || !bytes.Contains(raw, []byte(`"failure_id":"E_ADOPT_LEASE_CLEANUP"`)) {
		t.Fatalf("missing safe lease failure event: %s", raw)
	}
	if bytes.Contains(raw, []byte(canary)) || bytes.Contains(raw, []byte(secret)) || bytes.Contains(raw, []byte(`"event":"adopt-executed"`)) {
		t.Fatalf("event log leaked or committed after failed settlement: %s", raw)
	}
}

func sameGUIAdoptPath(a, b string) bool {
	cleanA := filepath.Clean(a)
	cleanB := filepath.Clean(b)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(cleanA, cleanB)
	}
	return cleanA == cleanB
}

func TestAdoptPlanBadInputMaps400(t *testing.T) {
	setupGUIAdoptTestEnv(t, "gui-adopt-bad", `[mcp_servers.gui-adopt-bad]
command = "go"
args = ["version"]
`)
	rec := postAdoptTest(t, "/api/adopt/plan", `{"entry":"gui-adopt-bad","client":"not-a-client"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status=%d, want 400; body=%s", rec.Code, rec.Body.String())
	}
	body := decodeAdoptJSON(t, rec)
	if code := body["code"]; code != "BAD_INPUT" {
		t.Fatalf("code=%#v, want BAD_INPUT", code)
	}
	// bot PR #516 P3: a path-free input-validation failure must surface the
	// ACTIONABLE message, not the opaque redacted "internal error" — otherwise
	// the operator cannot tell what input to fix.
	if msg, _ := body["error"].(string); msg == "internal error" || !strings.Contains(msg, "must be one of") {
		t.Fatalf("error=%#v, want actionable '--client must be one of ...' (not redacted)", body["error"])
	}
}

// TestAdoptErrorMessageHasPath is the P3a redaction discriminator: adopt's
// input-validation errors carry only ids/names (no separator) and must be
// treated as actionable, while any message embedding a filesystem path is
// path-bearing and must be redacted before reaching the wire.
func TestAdoptErrorMessageHasPath(t *testing.T) {
	windowsPath := "C" + `:\fixture-user\AppData`
	actionable := []string{
		"adopt entry name is required",
		`--client must be one of claude-code | codex-cli | cursor`,
		`unknown adopt client "zed" (expected claude-code | codex-cli)`,
		`server "x" in source client "codex-cli" is disabled; enable it first before adopting`,
		`--clients must include source --client "codex-cli"`,
	}
	for _, msg := range actionable {
		if adoptErrorMessageHasPath(msg) {
			t.Errorf("actionable validation message wrongly flagged as path-bearing: %q", msg)
		}
	}
	pathBearing := []string{
		`resolve client config path for "codex-cli": open ` + windowsPath + `\config.toml: denied`,
		`resolve client config path for "codex-cli": open /home/user/.config/x.json: denied`,
		`check existing disk manifest "x": open \\host\share\manifest.yaml: denied`,
		// fable PR #516 P3-A evasion shapes: a quoted POSIX path and a rooted
		// (single-backslash) Windows path the prior regex missed.
		`entry name "` + "/synthetic/evil/secret.toml" + `" is not a valid manifest name`,
		`open \Users\fixture-user\AppData\Local\vault.age: access is denied`,
		`config=/etc/mcphub/secret.yaml unreadable`,
	}
	for _, msg := range pathBearing {
		if !adoptErrorMessageHasPath(msg) {
			t.Errorf("path-bearing message not flagged (would leak path): %q", msg)
		}
	}
}

// TestAdoptPlanErrorIsActionable pins the FAIL-CLOSED contract (fable PR #516
// P3-A/P3-B): a message is forwarded to the operator ONLY when it is a
// recognized, path-free validation/name-conflict phrase; an unrecognized
// message, or any message embedding a path (even one that also contains a
// recognized phrase), is redacted.
func TestAdoptPlanErrorIsActionable(t *testing.T) {
	windowsPath := "C" + `:\fixture-user`
	actionable := []string{
		"adopt entry name is required",
		`--client must be one of claude-code | codex-cli`,
		`unknown adopt client "zed" (expected claude-code | codex-cli)`,
		`server "x" in source client "codex-cli" is disabled; enable it first before adopting`,
		`--clients must include source --client "codex-cli"`,
		`manifest "x" collides with a shipped (built-in) server`,
		`adopt refuses to create manifest "x" because a disk manifest already exists`,
		// adopt Area-3 fail-loud: a requested client's config is unreadable. The
		// reason is a fixed path-free class label, so this must be FORWARDED so the
		// GUI operator learns which client + why (else fail-loud becomes fail-mute).
		`cannot adopt into client "cursor": config could not be read or parsed; fix that config or drop "cursor" from --clients`,
	}
	for _, msg := range actionable {
		if !adoptPlanErrorIsActionable(msg) {
			t.Errorf("recognized path-free validation message wrongly redacted: %q", msg)
		}
	}
	redacted := []string{
		// Unrecognized shape -> default-redact (fail closed), not forwarded.
		`some brand new backend error we never enumerated`,
		// Recognized phrase BUT path-bearing -> redact wins (P3-B: a wrapped OS
		// "already exists: <path>" must not ride the actionable lane).
		`Cannot create a file when that file already exists: ` + windowsPath + `\x.toml`,
		// Path-bearing, no recognized phrase.
		`open /home/user/.config/mcphub/x.json: permission denied`,
		// Even the Area-3 fail-loud phrase must redact if a path ever appears in the
		// reason — adoptErrorMessageHasPath is the fail-closed backstop ahead of the
		// allowlist.
		`cannot adopt into client "cursor": open ` + windowsPath + `\.cursor\mcp.json: denied`,
	}
	for _, msg := range redacted {
		if adoptPlanErrorIsActionable(msg) {
			t.Errorf("message should be redacted (fail closed) but was forwarded: %q", msg)
		}
	}
}

// TestAdoptRoutePublishesOperatorActionEvent guards the P3b audit contract: a
// committed GUI adopt (manifest create + client-config rewrite) must publish an
// operator-action row like the sibling migrate/demigrate routes, so
// gui-events.log can reconstruct that the GUI performed the adoption.
func TestAdoptRoutePublishesOperatorActionEvent(t *testing.T) {
	entry := "gui-adopt-audit"
	setupGUIAdoptTestEnv(t, entry, `[mcp_servers.gui-adopt-audit]
command = "go"
args = ["version"]
`)
	setupReadyGUIAdoptSupervisor(t)
	s := newEphemeralServer(t, Config{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch := s.Broadcaster().Subscribe(ctx)

	req := httptest.NewRequest(http.MethodPost, "/api/adopt",
		strings.NewReader(`{"entry":"gui-adopt-audit","client":"codex-cli","port":9328}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status=%d, want 201; body=%s", rec.Code, rec.Body.String())
	}
	select {
	case ev := <-ch:
		if ev.Type != "operator-action" {
			t.Fatalf("event type=%q, want operator-action", ev.Type)
		}
		if ev.Body["action"] != "adopt" {
			t.Errorf("action=%v, want adopt", ev.Body["action"])
		}
		if _, ok := ev.Body["actor"]; !ok {
			t.Errorf("body missing actor field: %+v", ev.Body)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no operator-action event published after a successful adopt")
	}
}

func TestH6ActionBudgetHTTPWireAndSafeInputErrors(t *testing.T) {
	for _, body := range []string{"{}", "{\"action_timeout\":null}"} {
		var adopt adoptRequest
		var deadopt deAdoptRequest
		if json.Unmarshal([]byte(body), &adopt) != nil || json.Unmarshal([]byte(body), &deadopt) != nil || adopt.ActionTimeout != nil || deadopt.ActionTimeout != nil {
			t.Fatal("omission/null manufactured an action operand")
		}
	}
	var adopt adoptRequest
	var deadopt deAdoptRequest
	if json.Unmarshal([]byte("{\"action_timeout\":42}"), &adopt) == nil || json.Unmarshal([]byte("{\"action_timeout\":42}"), &deadopt) == nil {
		t.Fatal("non-string duration bypassed ordinary decoding")
	}
	server := &Server{}
	for _, handler := range []http.HandlerFunc{server.adoptPlanHandler, server.adoptHandler, server.deAdoptPlanHandler, server.deAdoptHandler} {
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, "/", strings.NewReader("{\"action_timeout\":\"\"}"))
		handler(recorder, request)
		if recorder.Code != http.StatusBadRequest || !strings.Contains(recorder.Body.String(), "\"code\":\"H6_ACTION_BUDGET_INVALID\"") {
			t.Fatal("explicit blank action timeout did not use the fixed400 input channel")
		}
	}
	recorder := httptest.NewRecorder()
	canary := "fixture-private-budget-cause"
	if !writeH6ActionBudgetError(recorder, fmt.Errorf("%s: %w", canary, api.ErrCodexSharedStdioActionBudgetRequired)) {
		t.Fatal("wrapped required-input identity was lost")
	}
	if recorder.Code != http.StatusBadRequest || strings.Contains(recorder.Body.String(), canary) || !strings.Contains(recorder.Body.String(), "H6_ACTION_BUDGET_REQUIRED") {
		t.Fatal("budget projection leaked a cause or lost its stable input class")
	}
}
