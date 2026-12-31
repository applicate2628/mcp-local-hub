package gui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"mcp-local-hub/internal/api"
)

// ---- DELETE /api/install/:server (uninstall) ----
//
// These tests inject a FAKE uninstaller so the DESTRUCTIVE api.Uninstall is
// never reached against the live fleet. Each success-path test asserts the
// fake recorded the exact server arg the URL carried.

type fakeUninstaller struct {
	seenServer string
	called     bool
	report     *api.UninstallReport
	err        error
}

func (f *fakeUninstaller) Uninstall(server string) (*api.UninstallReport, error) {
	f.called = true
	f.seenServer = server
	return f.report, f.err
}

func newUninstallTestServer(u *fakeUninstaller) *Server {
	s := &Server{mux: http.NewServeMux(), uninstaller: u, installBulk: &fakeInstallBulk{}}
	registerInstallRoutes(s)
	return s
}

func newInstallTestServer(installer *fakeInstaller) *Server {
	s := &Server{mux: http.NewServeMux(), installer: installer, uninstaller: &fakeUninstaller{}, installBulk: &fakeInstallBulk{}}
	registerInstallRoutes(s)
	return s
}

// deleteReq builds a same-origin DELETE request through the mux.
func deleteReq(t *testing.T, s *Server, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodDelete, path, nil)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	return rec
}

func TestInstallHandler_OversizedBodyRejected(t *testing.T) {
	inst := &fakeInstaller{}
	s := newInstallTestServer(inst)
	body := `{"name":"` + strings.Repeat("A", int(maxControlBodyBytes)+1) + `"}`
	req := httptest.NewRequest(http.MethodPost, "/api/install", strings.NewReader(body))
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413; body=%q", rec.Code, rec.Body.String())
	}
	if inst.called {
		t.Fatalf("installer called with %q; oversized body must be rejected before install", inst.seenName)
	}
}

func TestInstallHandler_ForwardsBoundGUIPort(t *testing.T) {
	inst := &fakeInstaller{}
	s := newInstallTestServer(inst)
	s.port.Store(9125)

	req := httptest.NewRequest(http.MethodPost, "/api/install?name=serena", nil)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204; body=%q", rec.Code, rec.Body.String())
	}
	if !inst.called || inst.seenName != "serena" {
		t.Fatalf("installer saw name=%q called=%v, want serena/true", inst.seenName, inst.called)
	}
	if inst.seenGUIPort != 9125 {
		t.Fatalf("installer saw guiPort=%d, want 9125", inst.seenGUIPort)
	}
}

func TestInstallHandler_PreservesCommittedUnverifiedWithoutReplay(t *testing.T) {
	const private = "synthetic private install diagnostic"
	inst := &fakeInstaller{settlement: api.CommandSettlementV1{CommitState: api.CommandCommitStateCommittedUnverified}, err: errors.New(private)}
	s := newInstallTestServer(inst)
	rec := postNoBody(t, s, "/api/install?name=serena")
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusInternalServerError || body["code"] != "INSTALL_FAILED" ||
		body["commit_state"] != api.CommandCommitStateCommittedUnverified || body["retryable"] != false ||
		strings.Contains(rec.Body.String(), private) {
		t.Fatalf("committed install lost or exposed evidence: status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestInstallHandler_StaleManifestConflict409(t *testing.T) {
	inst := &fakeInstaller{err: api.ErrManifestHashMismatch}
	s := newInstallTestServer(inst)
	rec := postJSON(t, s, "/api/install", "{\"name\":\"demo\",\"expected_hash\":\"revision-a\"}")
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "MANIFEST_HASH_MISMATCH") {
		t.Fatalf("status=%d body=%q, want 409 MANIFEST_HASH_MISMATCH", rec.Code, rec.Body.String())
	}
	if !inst.called || inst.seenExpectedHash != "revision-a" {
		t.Fatalf("install received revision %q", inst.seenExpectedHash)
	}
}

func TestInstallHandler_RejectsExplicitEmptyManifestRevision(t *testing.T) {
	for _, value := range []string{"\"\"", "null"} {
		t.Run(value, func(t *testing.T) {
			inst := &fakeInstaller{}
			s := newInstallTestServer(inst)
			rec := postJSON(t, s, "/api/install?name=demo", "{\"expected_hash\":"+value+"}")
			if rec.Code != http.StatusBadRequest || inst.called {
				t.Fatalf("status=%d installCalled=%t, want refusal before install", rec.Code, inst.called)
			}
		})
	}
}

func TestInstallHandler_RetryableManifestLeaseConflict409(t *testing.T) {
	const canary = "C:\\private-install-lease-path"
	inst := &fakeInstaller{err: fmt.Errorf("%s: %w", canary, &api.LeaseFailure{
		FailureID: "E_ADOPT_LEASE_BUSY",
		Retryable: true,
	})}
	s := newInstallTestServer(inst)
	s.port.Store(9125)
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:9125/api/install?name=filesystem", nil)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)

	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409; body=%q", rec.Code, rec.Body.String())
	}
	var body struct {
		Error     string `json:"error"`
		Code      string `json:"code"`
		FailureID string `json:"failure_id"`
		Retryable bool   `json:"retryable"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode lease conflict: %v; body=%q", err, rec.Body.String())
	}
	if body.Error != "another operation is changing this manifest; retry after it completes" || body.Code != manifestLeaseBusyCode || body.FailureID != "E_ADOPT_LEASE_BUSY" || !body.Retryable {
		t.Fatalf("lease conflict body=%+v", body)
	}
	if !inst.called || inst.seenName != "filesystem" {
		t.Fatalf("installer called=%v name=%q, want true/filesystem", inst.called, inst.seenName)
	}
}

func TestInstallHandler_NonRetryableFailureKeepsInstallFailed500(t *testing.T) {
	tests := []struct {
		name      string
		err       error
		wantError string
	}{
		{
			name: "nonretryable lease",
			err: fmt.Errorf("wrapped: %w", &api.LeaseFailure{
				FailureID: "E_ADOPT_LEASE_CLEANUP",
				Retryable: false,
			}),
			wantError: "wrapped: E_ADOPT_LEASE_CLEANUP",
		},
		{
			name:      "unrelated error",
			err:       errors.New("synthetic installer failure"),
			wantError: "synthetic installer failure",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newInstallTestServer(&fakeInstaller{err: tt.err})
			s.port.Store(9125)
			req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:9125/api/install?name=filesystem", nil)
			req.Header.Set("Sec-Fetch-Site", "same-origin")
			rec := httptest.NewRecorder()
			s.ServeHTTP(rec, req)

			if rec.Code != http.StatusInternalServerError {
				t.Fatalf("status = %d, want 500; body=%q", rec.Code, rec.Body.String())
			}
			var body map[string]json.RawMessage
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("decode fallback body: %v; body=%q", err, rec.Body.String())
			}
			var code, message string
			if err := json.Unmarshal(body["code"], &code); err != nil {
				t.Fatalf("decode fallback code: %v", err)
			}
			if err := json.Unmarshal(body["error"], &message); err != nil {
				t.Fatalf("decode fallback error: %v", err)
			}
			if code != "INSTALL_FAILED" || message != tt.wantError {
				t.Fatalf("fallback body code=%q error=%q, want INSTALL_FAILED/%q", code, message, tt.wantError)
			}
			if _, ok := body["failure_id"]; ok {
				t.Fatalf("fallback body unexpectedly has failure_id: %q", rec.Body.String())
			}
			if _, ok := body["retryable"]; ok {
				t.Fatalf("fallback body unexpectedly has retryable: %q", rec.Body.String())
			}
		})
	}
}

func TestUninstallHandler_RejectsNonDELETE(t *testing.T) {
	u := &fakeUninstaller{}
	s := newUninstallTestServer(u)
	req := httptest.NewRequest(http.MethodGet, "/api/install/demo", nil)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", rec.Code)
	}
	if got := rec.Header().Get("Allow"); got != "DELETE" {
		t.Errorf("Allow header = %q, want DELETE", got)
	}
	if u.called {
		t.Error("uninstaller must NOT be called on a method-rejected request")
	}
}

func TestUninstallHandler_RejectsCrossOrigin(t *testing.T) {
	u := &fakeUninstaller{}
	s := newUninstallTestServer(u)
	req := httptest.NewRequest(http.MethodDelete, "/api/install/demo", nil)
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", rec.Code)
	}
	if u.called {
		t.Error("uninstaller must NOT be called on a CSRF-rejected request")
	}
}

func TestUninstallHandler_EmptyServer_400(t *testing.T) {
	u := &fakeUninstaller{}
	s := newUninstallTestServer(u)
	rec := deleteReq(t, s, "/api/install/")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
	if u.called {
		t.Error("uninstaller must NOT be called when no server name is given")
	}
}

func TestUninstallHandler_CleanReport_200AndForwardsServer(t *testing.T) {
	u := &fakeUninstaller{report: &api.UninstallReport{
		Server:         "demo",
		TasksDeleted:   []string{"\\mcp-local-hub-demo-default"},
		ClientsUpdated: []string{"claude"},
	}}
	s := newUninstallTestServer(u)
	rec := deleteReq(t, s, "/api/install/demo")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200, body=%q", rec.Code, rec.Body.String())
	}
	if !u.called || u.seenServer != "demo" {
		t.Fatalf("uninstaller saw server=%q called=%v, want demo/true", u.seenServer, u.called)
	}
	var body struct {
		UninstallResults uninstallResultDTO `json:"uninstall_results"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if body.UninstallResults.Server != "demo" {
		t.Errorf("report.server = %q, want demo", body.UninstallResults.Server)
	}
	if len(body.UninstallResults.TasksDeleted) != 1 || body.UninstallResults.TasksDeleted[0] != "\\mcp-local-hub-demo-default" {
		t.Errorf("tasks_deleted = %v", body.UninstallResults.TasksDeleted)
	}
	// nil slices in the report must serialize as [] not null.
	if !strings.Contains(rec.Body.String(), `"task_delete_warns":[]`) {
		t.Errorf("nil report slice should serialize as []: %q", rec.Body.String())
	}
}

func TestUninstallHandler_ReportWithWarns_207(t *testing.T) {
	u := &fakeUninstaller{report: &api.UninstallReport{
		Server:      "demo",
		ClientWarns: []string{"refusing to remove demo from cursor: not hub-managed"},
	}}
	s := newUninstallTestServer(u)
	rec := deleteReq(t, s, "/api/install/demo")
	if rec.Code != http.StatusMultiStatus {
		t.Fatalf("status = %d, want 207", rec.Code)
	}
	var body struct {
		UninstallResults uninstallResultDTO `json:"uninstall_results"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(body.UninstallResults.ClientWarns) != 1 {
		t.Errorf("client_warns = %v", body.UninstallResults.ClientWarns)
	}
}

func TestUninstallHandler_BackendError_500Envelope(t *testing.T) {
	u := &fakeUninstaller{err: errors.New("load manifest demo: not found")}
	s := newUninstallTestServer(u)
	rec := deleteReq(t, s, "/api/install/demo")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "UNINSTALL_FAILED") {
		t.Errorf("body=%q missing UNINSTALL_FAILED code", body)
	}
	// writeAPIError envelope: {"error":...,"code":...}
	if !strings.Contains(body, `"error"`) || !strings.Contains(body, `"code"`) {
		t.Errorf("body=%q not a writeAPIError envelope", body)
	}
}

// ---- POST /api/install-all ----
//
// These tests inject a FAKE installBulkAPI so the DESTRUCTIVE api.InstallAll
// is never reached against the live fleet. The success-path tests assert the
// fake recorded the servers filter parsed from ?servers=.

type fakeInstallBulk struct {
	seenServers []string
	seenGUIPort int
	called      bool
	results     []api.InstallResult
}

func (f *fakeInstallBulk) InstallAll(_ context.Context, servers []string, guiPort int) []api.InstallResult {
	f.called = true
	f.seenServers = servers
	f.seenGUIPort = guiPort
	return f.results
}

func TestRealInstallAdaptersCarryBoundGUIPort(t *testing.T) {
	previousSingle := realInstallerInstall
	previousAll := realInstallBulkAll
	previousSubset := realInstallBulkBatch
	t.Cleanup(func() {
		realInstallerInstall = previousSingle
		realInstallBulkAll = previousAll
		realInstallBulkBatch = previousSubset
	})

	const boundPort = 19425
	s := newEphemeralServer(t, Config{})
	if creator, ok := s.manifestCreator.(realManifestCreator); !ok || creator.api != s.api {
		t.Fatal("manifest create discarded the Server API lifetime owner")
	}
	t.Cleanup(func() {
		if err := s.api.CloseStdioBridgeAdmissions(context.Background()); err != nil {
			t.Errorf("GUI API custody close: %v", err)
		}
	})
	var single api.InstallOpts
	realInstallerInstall = func(_ context.Context, a *api.API, opts api.InstallOpts) (api.CommandSettlementV1, error) {
		if a != s.api {
			t.Fatal("single install discarded the Server API lifetime owner")
		}
		single = opts
		return api.CommandSettlementV1{CommitState: "settled"}, nil
	}
	if _, err := s.installer.Install(context.Background(), "serena", "fixture-revision", boundPort); err != nil {
		t.Fatalf("single install: %v", err)
	}
	if single.SeedOverlay == nil {
		t.Fatal("GUI install skipped binary discovery")
	}
	if single.Server != "serena" || single.GUIPort != boundPort || single.ExpectedManifestHash != "fixture-revision" {
		t.Fatalf("single opts = %+v, want server serena and GUI port %d", single, boundPort)
	}

	var all api.InstallAllOpts
	realInstallBulkAll = func(_ context.Context, a *api.API, opts api.InstallAllOpts) []api.InstallResult {
		if a != s.api {
			t.Fatal("bulk install discarded the Server API lifetime owner")
		}
		all = opts
		return nil
	}
	if got := s.installBulk.InstallAll(context.Background(), nil, boundPort); got != nil {
		t.Fatalf("empty-filter results = %+v, want nil", got)
	}
	if all.SeedOverlay == nil {
		t.Fatal("GUI install skipped binary discovery")
	}
	if all.GUIPort != boundPort {
		t.Fatalf("empty-filter opts = %+v, want GUI port %d", all, boundPort)
	}

	var subset []string
	realInstallBulkBatch = func(_ context.Context, a *api.API, names []string, opts api.InstallAllOpts) []api.InstallResult {
		if a != s.api || opts.GUIPort != boundPort || opts.SeedOverlay == nil {
			t.Fatalf("filtered batch discarded owner or options: %+v", opts)
		}
		subset = append(subset, names...)
		return []api.InstallResult{{Server: names[0]}, {Server: names[1]}}
	}
	if got := s.installBulk.InstallAll(context.Background(), []string{"serena", "memory"}, boundPort); len(got) != 2 {
		t.Fatalf("subset results = %+v, want two rows", got)
	}
	if strings.Join(subset, ",") != "serena,memory" {
		t.Fatalf("batch received names %q", subset)
	}
}

func newInstallAllTestServer(b *fakeInstallBulk) *Server {
	s := &Server{mux: http.NewServeMux(), installBulk: b, uninstaller: &fakeUninstaller{}}
	registerInstallRoutes(s)
	return s
}

func postNoBody(t *testing.T, s *Server, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, nil)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	return rec
}

func TestInstallAllHandler_RejectsNonPOST(t *testing.T) {
	b := &fakeInstallBulk{}
	s := newInstallAllTestServer(b)
	req := httptest.NewRequest(http.MethodGet, "/api/install-all", nil)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", rec.Code)
	}
	if got := rec.Header().Get("Allow"); got != "POST" {
		t.Errorf("Allow header = %q, want POST", got)
	}
	if b.called {
		t.Error("installBulk must NOT be called on a method-rejected request")
	}
}

func TestInstallAllHandler_RejectsCrossOrigin(t *testing.T) {
	b := &fakeInstallBulk{}
	s := newInstallAllTestServer(b)
	req := httptest.NewRequest(http.MethodPost, "/api/install-all", nil)
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", rec.Code)
	}
	if b.called {
		t.Error("installBulk must NOT be called on a CSRF-rejected request")
	}
}

func TestInstallAllHandler_AllSucceed_200(t *testing.T) {
	b := &fakeInstallBulk{results: []api.InstallResult{
		{Server: "memory", Err: nil},
		{Server: "time", Err: nil},
	}}
	s := newInstallAllTestServer(b)
	s.port.Store(9125)
	rec := postNoBody(t, s, "/api/install-all")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200, body=%q", rec.Code, rec.Body.String())
	}
	if !b.called {
		t.Fatal("installBulk was not called")
	}
	if b.seenServers != nil {
		t.Errorf("no ?servers filter should forward nil, got %v", b.seenServers)
	}
	if b.seenGUIPort != 9125 {
		t.Errorf("installBulk saw guiPort=%d, want 9125", b.seenGUIPort)
	}
	var body struct {
		InstallResults []installResultDTO `json:"install_results"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(body.InstallResults) != 2 {
		t.Fatalf("install_results len = %d, want 2", len(body.InstallResults))
	}
	if body.InstallResults[0].Server != "memory" || body.InstallResults[0].Error != "" {
		t.Errorf("row[0] = %+v", body.InstallResults[0])
	}
}

func TestInstallAllHandler_PreservesPerServerCommittedUnverified(t *testing.T) {
	const private = "synthetic private bulk-install diagnostic"
	b := &fakeInstallBulk{results: []api.InstallResult{
		{Server: "committed", Err: errors.New(private), Settlement: api.CommandSettlementV1{CommitState: api.CommandCommitStateCommittedUnverified}},
		{Server: "blocked", Err: errors.New("precommit failure")},
	}}
	rec := postNoBody(t, newInstallAllTestServer(b), "/api/install-all?servers=committed,blocked")
	var body map[string][]installResultDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	rows := body["install_results"]
	if rec.Code != http.StatusMultiStatus || len(rows) != 2 ||
		rows[0].CommitState != api.CommandCommitStateCommittedUnverified ||
		rows[1].CommitState != "" || rows[1].Error != "precommit failure" ||
		strings.Contains(rec.Body.String(), private) {
		t.Fatalf("bulk settlement lost row polarity: status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestInstallAllHandler_PartialFailure_207(t *testing.T) {
	b := &fakeInstallBulk{results: []api.InstallResult{
		{Server: "memory", Err: nil},
		{Server: "time", Err: errors.New("port 9131 already in use")},
	}}
	s := newInstallAllTestServer(b)
	rec := postNoBody(t, s, "/api/install-all")
	if rec.Code != http.StatusMultiStatus {
		t.Fatalf("status = %d, want 207, body=%q", rec.Code, rec.Body.String())
	}
	var body struct {
		InstallResults []installResultDTO `json:"install_results"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if body.InstallResults[1].Error != "port 9131 already in use" {
		t.Errorf("row[1].error = %q, want the port error", body.InstallResults[1].Error)
	}
}

func TestInstallAllHandler_ServersFilter_ForwardedToBackend(t *testing.T) {
	b := &fakeInstallBulk{results: []api.InstallResult{{Server: "memory"}, {Server: "time"}}}
	s := newInstallAllTestServer(b)
	rec := postNoBody(t, s, "/api/install-all?servers=memory,%20time%20,,")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%q", rec.Code, rec.Body.String())
	}
	// "memory, time ,," → trimmed, empties dropped → ["memory","time"].
	if len(b.seenServers) != 2 || b.seenServers[0] != "memory" || b.seenServers[1] != "time" {
		t.Errorf("backend saw servers=%v, want [memory time]", b.seenServers)
	}
}

func TestInstallAllHandler_EmptyResults_200EmptyArray(t *testing.T) {
	b := &fakeInstallBulk{results: nil}
	s := newInstallAllTestServer(b)
	rec := postNoBody(t, s, "/api/install-all")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `"install_results":[]`) {
		t.Errorf("empty results must serialize as []: %q", rec.Body.String())
	}
}

// ---- operator-action audit rows (bug
// 2026-07-01-gui-events-coverage-gaps-uninstall-cleanbackups) ----
//
// The single-install /api/install route already emits a gui-events.log
// operator-action row (install.go), but its two sibling fleet-mutation
// routes — DELETE /api/install/:server (uninstall) and POST /api/install-all
// (bulk) — did not. Both commit real fleet mutations, so both must leave an
// audit row via the single-owner PublishOperatorAction. The other install
// test servers build a bare &Server{} whose events *Broadcaster is nil (the
// row no-ops); these tests wire a LIVE Broadcaster so the row is observable.

func newAuditingInstallRoutesServer(t *testing.T, u *fakeUninstaller, b *fakeInstallBulk) *Server {
	t.Helper()
	s := &Server{mux: http.NewServeMux(), uninstaller: u, installBulk: b, events: newEphemeralBroadcaster(t)}
	registerInstallRoutes(s)
	return s
}

func TestUninstallHandler_EmitsOperatorActionAudit(t *testing.T) {
	u := &fakeUninstaller{report: &api.UninstallReport{Server: "demo"}}
	s := newAuditingInstallRoutesServer(t, u, &fakeInstallBulk{})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch := s.Broadcaster().Subscribe(ctx)

	rec := deleteReq(t, s, "/api/install/demo")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	select {
	case ev := <-ch:
		if ev.Type != "operator-action" || ev.Body["action"] != "uninstall" {
			t.Fatalf("event = %+v, want operator-action/uninstall", ev)
		}
		if ev.Body["server"] != "demo" {
			t.Errorf("server = %v, want demo", ev.Body["server"])
		}
		if actor, _ := ev.Body["actor"].(string); actor == "" {
			t.Errorf("actor empty, want the OS user")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no operator-action event after a successful uninstall")
	}
}

func TestInstallAllHandler_EmitsOperatorActionAudit(t *testing.T) {
	// One row succeeds, one fails → a single summary row with installed=1,
	// failed=1, and the explicit ?servers subset echoed as `requested`.
	b := &fakeInstallBulk{results: []api.InstallResult{
		{Server: "memory"},
		{Server: "time", Err: errors.New("port 9131 already in use")},
	}}
	s := newAuditingInstallRoutesServer(t, &fakeUninstaller{}, b)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch := s.Broadcaster().Subscribe(ctx)

	rec := postNoBody(t, s, "/api/install-all?servers=memory,time")
	if rec.Code != http.StatusMultiStatus {
		t.Fatalf("status = %d, want 207; body=%s", rec.Code, rec.Body.String())
	}
	select {
	case ev := <-ch:
		if ev.Type != "operator-action" || ev.Body["action"] != "install-all" {
			t.Fatalf("event = %+v, want operator-action/install-all", ev)
		}
		// Subscribe delivers the live Event struct (no JSON round-trip), so
		// the counts stay the original Go ints.
		if inst, _ := ev.Body["installed"].(int); inst != 1 {
			t.Errorf("installed = %v, want 1", ev.Body["installed"])
		}
		if failed, _ := ev.Body["failed"].(int); failed != 1 {
			t.Errorf("failed = %v, want 1", ev.Body["failed"])
		}
		reqd, _ := ev.Body["requested"].([]string)
		if len(reqd) != 2 || reqd[0] != "memory" || reqd[1] != "time" {
			t.Errorf("requested = %v, want [memory time]", ev.Body["requested"])
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no operator-action event after install-all")
	}
}

func TestInstallAllHandler_AuditRequestedAllWhenNoFilter(t *testing.T) {
	b := &fakeInstallBulk{results: []api.InstallResult{{Server: "memory"}}}
	s := newAuditingInstallRoutesServer(t, &fakeUninstaller{}, b)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch := s.Broadcaster().Subscribe(ctx)

	rec := postNoBody(t, s, "/api/install-all")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	select {
	case ev := <-ch:
		if ev.Body["requested"] != "all" {
			t.Errorf("requested = %v, want \"all\" when no ?servers filter", ev.Body["requested"])
		}
		if inst, _ := ev.Body["installed"].(int); inst != 1 {
			t.Errorf("installed = %v, want 1", ev.Body["installed"])
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no operator-action event after install-all")
	}
}

// ---- embed-vs-disk collision warning surfacing (bot PR #494 P2) ----
//
// The install shadow warning must reach the operator through the HTTP
// RESPONSE, not only api.Install's nil-Writer→os.Stderr fallback. These drive
// the installShadowWarnFn seam so both shapes are deterministic without
// depending on the api package's exe-derived defaultManifestDir.

func TestInstallHandler_EmbeddedShadowWarningSurfacedAs200Body(t *testing.T) {
	prev := installShadowWarnFn
	installShadowWarnFn = func(name string) string {
		if name == "wolfram" {
			return `disk manifest for shipped server "wolfram" is ignored; the shipped built-in manifest is what installs — rename your copy to customize`
		}
		return ""
	}
	t.Cleanup(func() { installShadowWarnFn = prev })

	inst := &fakeInstaller{}
	s := newInstallTestServer(inst)
	rec := postNoBody(t, s, "/api/install?name=wolfram")

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (warning body); body=%q", rec.Code, rec.Body.String())
	}
	var body struct {
		Warning string `json:"warning"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v; raw=%q", err, rec.Body.String())
	}
	if !strings.Contains(body.Warning, "is ignored") || !strings.Contains(body.Warning, "rename") {
		t.Fatalf("warning body missing the shadow notice + rename hint: %q", body.Warning)
	}
	if !inst.called {
		t.Fatal("install must still run (embed manifest installs); the warning is post-success")
	}
}

func TestInstallHandler_NoShadowKeeps204(t *testing.T) {
	prev := installShadowWarnFn
	installShadowWarnFn = func(string) string { return "" }
	t.Cleanup(func() { installShadowWarnFn = prev })

	inst := &fakeInstaller{}
	s := newInstallTestServer(inst)
	rec := postNoBody(t, s, "/api/install?name=serena")

	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204 (no collision → unchanged contract); body=%q", rec.Code, rec.Body.String())
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("204 must carry no body; got %q", rec.Body.String())
	}
}

func TestInstallAllHandler_EmbeddedShadowWarningInRow(t *testing.T) {
	prev := installShadowWarnFn
	installShadowWarnFn = func(name string) string {
		if name == "wolfram" {
			return `disk manifest for shipped server "wolfram" is ignored`
		}
		return ""
	}
	t.Cleanup(func() { installShadowWarnFn = prev })

	b := &fakeInstallBulk{results: []api.InstallResult{
		{Server: "wolfram"},
		{Server: "fetch"},
	}}
	s := newInstallAllTestServer(b)
	rec := postNoBody(t, s, "/api/install-all")

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%q", rec.Code, rec.Body.String())
	}
	var body struct {
		InstallResults []installResultDTO `json:"install_results"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	var wolframWarn, fetchWarn string
	for _, r := range body.InstallResults {
		switch r.Server {
		case "wolfram":
			wolframWarn = r.Warning
		case "fetch":
			fetchWarn = r.Warning
		}
	}
	if !strings.Contains(wolframWarn, "is ignored") {
		t.Fatalf("wolfram row missing the shadow warning: %q", wolframWarn)
	}
	if fetchWarn != "" {
		t.Fatalf("non-colliding fetch row must have no warning; got %q", fetchWarn)
	}
}
