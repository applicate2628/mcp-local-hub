package gui

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/config"
)

// fakeManifestCreator and fakeManifestValidator are Server-local test doubles.
// They shadow the real api.API calls via the interfaces injected into Server.
type fakeManifestCreator struct {
	name   string
	yaml   string
	err    error
	called bool
}

func (f *fakeManifestCreator) ManifestCreateWithHash(name, yaml string) (string, error) {
	f.called = true
	f.name, f.yaml = name, yaml
	var created *api.ManifestCreatedError
	if f.err != nil && !errors.As(f.err, &created) {
		return "", f.err
	}
	return api.ManifestHashContent([]byte(yaml)), f.err
}

type fakeManifestValidator struct {
	lastYAML string
	out      []string
}

func (f *fakeManifestValidator) ManifestValidate(yaml string) []string {
	f.lastYAML = yaml
	return f.out
}

func newManifestTestServer(create *fakeManifestCreator, validate *fakeManifestValidator) *Server {
	s := &Server{mux: http.NewServeMux(), manifestCreator: create, manifestValidator: validate}
	registerManifestRoutes(s)
	return s
}

type persistedManifestTestStore struct {
	root        string
	createCalls int
}

func (s *persistedManifestTestStore) ManifestCreateWithHash(name, yaml string) (string, error) {
	s.createCalls++
	if err := api.NewAPI().ManifestCreateIn(s.root, name, yaml); err != nil {
		return "", err
	}
	return api.ManifestHashContent([]byte(yaml)), nil
}

func (s *persistedManifestTestStore) ManifestGetWithHash(name string) (string, string, error) {
	return api.NewAPI().ManifestGetInWithHash(s.root, name)
}

func newPersistedManifestTestServer(root string) (*Server, *persistedManifestTestStore) {
	store := &persistedManifestTestStore{root: root}
	s := &Server{
		mux:               http.NewServeMux(),
		manifestCreator:   store,
		manifestValidator: &fakeManifestValidator{},
		manifestGetter:    store,
	}
	registerManifestRoutes(s)
	return s, store
}

type lostManifestReplyWriter struct {
	header         http.Header
	status         int
	attemptedBytes int
	writeErr       error
}

func (w *lostManifestReplyWriter) Header() http.Header { return w.header }

func (w *lostManifestReplyWriter) WriteHeader(status int) { w.status = status }

func (w *lostManifestReplyWriter) Write(raw []byte) (int, error) {
	w.attemptedBytes += len(raw)
	w.writeErr = errors.New("simulated lost HTTP reply")
	return 0, w.writeErr
}

func postJSON(t *testing.T, s *Server, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	return rec
}

// ---- /api/manifest/create ----

func TestManifestCreateHandler_RejectsNonPOST(t *testing.T) {
	s := newManifestTestServer(&fakeManifestCreator{}, &fakeManifestValidator{})
	req := httptest.NewRequest(http.MethodGet, "/api/manifest/create", nil)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", rec.Code)
	}
}

func TestManifestCreateHandler_RejectsCrossOrigin(t *testing.T) {
	s := newManifestTestServer(&fakeManifestCreator{}, &fakeManifestValidator{})
	req := httptest.NewRequest(http.MethodPost, "/api/manifest/create",
		bytes.NewBufferString(`{"name":"x","yaml":"name: x"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", rec.Code)
	}
}

func TestManifestCreateHandler_ForwardsNameAndYAML(t *testing.T) {
	create := &fakeManifestCreator{}
	s := newManifestTestServer(create, &fakeManifestValidator{})
	rec := postJSON(t, s, "/api/manifest/create",
		`{"name":"demo","yaml":"name: demo\nkind: global\n"}`)
	// R4-2: create now returns 200 + {restart_required, hub_live} (was 204) so
	// a gate-ON republish failure can surface restart_required to the operator.
	// Gate-OFF here (no hubMcpComp) → both false.
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%q", rec.Code, rec.Body.String())
	}
	var body manifestWriteResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode create response: %v (body=%q)", err, rec.Body.String())
	}
	if body.Hash != api.ManifestHashContent([]byte(create.yaml)) {
		t.Fatalf("create response hash=%q, want exact bytes passed to the publication owner", body.Hash)
	}
	if body.RestartRequired || body.HubLive {
		t.Fatalf("gate-OFF create must report restart_required=false hub_live=false, got %+v", body)
	}
	if create.name != "demo" || create.yaml != "name: demo\nkind: global\n" {
		t.Errorf("got name=%q yaml=%q", create.name, create.yaml)
	}
}

func TestManifestCreateHandler_SurfacesCreateError(t *testing.T) {
	// After Codex R1 P2 sanitization, the 500 body contains a stable
	// "internal error ..." message and the MANIFEST_CREATE_FAILED code,
	// NOT the raw backend error text. The real error is logged server-side.
	// TestManifestCreateHandler_500DoesNotLeakErrorDetails covers the leak-
	// prevention invariant specifically.
	create := &fakeManifestCreator{err: errors.New("manifest \"demo\" already exists at ...")}
	s := newManifestTestServer(create, &fakeManifestValidator{})
	rec := postJSON(t, s, "/api/manifest/create", `{"name":"demo","yaml":"name: demo"}`)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "MANIFEST_CREATE_FAILED") {
		t.Errorf("body=%q missing error code", body)
	}
	if !strings.Contains(body, "internal error") {
		t.Errorf("body=%q missing sanitized message", body)
	}
}

func TestManifestCreateHandler_ReportsCommittedFailure(t *testing.T) {
	const privateDetail = "synthetic-private-cleanup-detail"
	for _, tc := range []struct {
		name  string
		cause error
	}{
		{name: "cleanup", cause: errors.New(privateDetail)},
		{name: "nested retryable cause", cause: fmt.Errorf("%s: %w", privateDetail, &api.LeaseFailure{
			FailureID: "E_ADOPT_LEASE_BUSY", Retryable: true,
		})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			created := &api.ManifestCreatedError{Cause: tc.cause}
			fake := &fakeManifestCreator{err: fmt.Errorf("manifest owner: %w", created)}
			s := newManifestTestServer(fake, &fakeManifestValidator{})
			rec := postJSON(t, s, "/api/manifest/create", `{"name":"demo","yaml":"name: demo"}`)
			var body struct {
				Code      string `json:"code"`
				Error     string `json:"error"`
				Hash      string
				Retryable *bool `json:"retryable"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("decode committed result: %v; body=%q", err, rec.Body.String())
			}
			if rec.Code != http.StatusInternalServerError || body.Code != "MANIFEST_CREATED_RELEASE_UNCONFIRMED" ||
				body.Retryable == nil || *body.Retryable || body.Hash != api.ManifestHashContent([]byte(fake.yaml)) {
				t.Fatalf("committed-create response not preserved: status=%d body=%q", rec.Code, rec.Body.String())
			}
			if !fake.called || fake.name != "demo" || !strings.Contains(body.Error, `manifest "demo" was created`) ||
				!strings.Contains(body.Error, "existing server instead of creating it again") ||
				strings.Contains(rec.Body.String(), privateDetail) {
				t.Fatalf("committed-create guidance missing or detail leaked: %q", rec.Body.String())
			}
		})
	}
}

func TestManifestCreateHandler_LostReplyRecoversFromFreshReceiver(t *testing.T) {
	const name = "lost-reply-fixture"
	const submitted = "name: lost-reply-fixture\nkind: global\ntransport: stdio-bridge\ncommand: echo\ndaemons:\n  - name: default\n    port: 9202\nclient_bindings: []\nweekly_refresh: false\n"
	root := t.TempDir()
	first, firstStore := newPersistedManifestTestServer(root)
	requestBody, err := json.Marshal(map[string]string{"name": name, "yaml": submitted})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/manifest/create", bytes.NewReader(requestBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	lost := &lostManifestReplyWriter{header: make(http.Header)}
	first.mux.ServeHTTP(lost, req)
	if lost.status != http.StatusOK || lost.attemptedBytes == 0 || lost.writeErr == nil {
		t.Fatalf("fixture did not lose the post-publication reply: status=%d bytes=%d err=%v", lost.status, lost.attemptedBytes, lost.writeErr)
	}
	if firstStore.createCalls != 1 {
		t.Fatalf("initial request invoked create %d times, want 1", firstStore.createCalls)
	}
	target := filepath.Join(root, name, "manifest.yaml")
	if raw, err := os.ReadFile(target); err != nil || string(raw) != submitted {
		t.Fatalf("committed manifest differs from submitted bytes: err=%v", err)
	}

	// A new receiver has only the durable manifest root, just like a restarted
	// GUI process. Recovery reads the committed request bytes instead of replaying
	// the create operation.
	restarted, restartedStore := newPersistedManifestTestServer(root)
	get := httptest.NewRequest(http.MethodGet, "/api/manifest/get?name="+name, nil)
	get.Header.Set("Sec-Fetch-Site", "same-origin")
	got := httptest.NewRecorder()
	restarted.mux.ServeHTTP(got, get)
	var recovered struct {
		YAML string `json:"yaml"`
		Hash string `json:"hash"`
	}
	if got.Code != http.StatusOK || json.Unmarshal(got.Body.Bytes(), &recovered) != nil || recovered.YAML != submitted || recovered.Hash == "" {
		t.Fatalf("fresh receiver did not recover the committed request: status=%d body=%q", got.Code, got.Body.String())
	}
	if restartedStore.createCalls != 0 {
		t.Fatalf("recovery retried create %d times, want no retry", restartedStore.createCalls)
	}

	changed := strings.Replace(submitted, "command: echo", "command: printf", 1)
	changedBody, err := json.Marshal(map[string]string{"name": name, "yaml": changed})
	if err != nil {
		t.Fatal(err)
	}
	refused := postJSON(t, restarted, "/api/manifest/create", string(changedBody))
	if refused.Code != http.StatusInternalServerError || !strings.Contains(refused.Body.String(), "MANIFEST_CREATE_FAILED") {
		t.Fatalf("changed same-name input was not refused: status=%d body=%q", refused.Code, refused.Body.String())
	}
	if restartedStore.createCalls != 1 {
		t.Fatalf("changed-input request invoked create %d times, want 1 refusal attempt", restartedStore.createCalls)
	}
	if raw, err := os.ReadFile(target); err != nil || string(raw) != submitted {
		t.Fatalf("changed input altered the committed manifest: err=%v", err)
	}
	entries, err := os.ReadDir(filepath.Dir(target))
	if err != nil || len(entries) != 1 || entries[0].Name() != "manifest.yaml" {
		t.Fatalf("duplicate or temporary publication residue remains: entries=%v err=%v", entries, err)
	}
}

// F1 (Fable pre-bot review of 27bcb3b9) — the AddServer Save path must surface
// the embed-vs-disk collision refusal as a loud, actionable 400 (code +
// rename hint), NOT collapse it into the generic 500 MANIFEST_CREATE_FAILED
// "internal error" which strips the hint. The fake returns a WRAPPED sentinel
// (the real ManifestCreateIn wraps ErrManifestNameEmbedded with fmt.Errorf %w)
// so the handler's errors.Is unwrapping is exercised.
func TestManifestCreateHandler_EmbeddedNameCollision400(t *testing.T) {
	create := &fakeManifestCreator{
		err: fmt.Errorf("manifest %q collides with a shipped (built-in) server: %w", "wolfram", api.ErrManifestNameEmbedded),
	}
	s := newManifestTestServer(create, &fakeManifestValidator{})
	rec := postJSON(t, s, "/api/manifest/create", `{"name":"wolfram","yaml":"name: wolfram"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body=%q", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "EMBEDDED_NAME_COLLISION") {
		t.Errorf("body=%q missing EMBEDDED_NAME_COLLISION code", body)
	}
	if !strings.Contains(body, "wolfram-custom") {
		t.Errorf("body=%q missing the rename hint", body)
	}
	if strings.Contains(body, "internal error") {
		t.Errorf("body=%q still carries the opaque internal-error message", body)
	}
}

func TestManifestCreateHandler_RejectsBadJSON(t *testing.T) {
	s := newManifestTestServer(&fakeManifestCreator{}, &fakeManifestValidator{})
	rec := postJSON(t, s, "/api/manifest/create", `{not-json`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
}

func TestManifestCreateHandler_RejectsEmptyName(t *testing.T) {
	s := newManifestTestServer(&fakeManifestCreator{}, &fakeManifestValidator{})
	rec := postJSON(t, s, "/api/manifest/create", `{"name":"   ","yaml":"name: x"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
}

// ---- /api/manifest/validate ----

func TestManifestValidateHandler_RejectsNonPOST(t *testing.T) {
	s := newManifestTestServer(&fakeManifestCreator{}, &fakeManifestValidator{})
	req := httptest.NewRequest(http.MethodGet, "/api/manifest/validate", nil)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", rec.Code)
	}
}

func TestManifestValidateHandler_ReturnsWarnings(t *testing.T) {
	validate := &fakeManifestValidator{out: []string{"no daemons declared"}}
	s := newManifestTestServer(&fakeManifestCreator{}, validate)
	rec := postJSON(t, s, "/api/manifest/validate", `{"yaml":"name: demo"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var body struct {
		Warnings []string `json:"warnings"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(body.Warnings) != 1 || body.Warnings[0] != "no daemons declared" {
		t.Errorf("warnings = %v", body.Warnings)
	}
	if validate.lastYAML != "name: demo" {
		t.Errorf("validator saw yaml=%q", validate.lastYAML)
	}
}

func TestManifestValidateHandler_EmptyWarningsIsNonNullArray(t *testing.T) {
	validate := &fakeManifestValidator{out: nil}
	s := newManifestTestServer(&fakeManifestCreator{}, validate)
	rec := postJSON(t, s, "/api/manifest/validate", `{"yaml":"name: demo\nkind: global\n"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	// Body must contain "warnings":[] — a JSON null would force frontend
	// to special-case the response.
	if !strings.Contains(rec.Body.String(), `"warnings":[]`) {
		t.Errorf("body=%q missing warnings:[] shape", rec.Body.String())
	}
}

type fakeManifestGetter struct {
	yaml string
	hash string
	err  error
}

type fakeManifestViewer struct {
	yaml  string
	err   error
	name  string
	calls int
}

func (f *fakeManifestViewer) ManifestGet(name string) (string, error) {
	f.name = name
	f.calls++
	return f.yaml, f.err
}

func TestManifestViewHandler(t *testing.T) {
	for _, tc := range []struct {
		name   string
		method string
		query  string
		host   string
		origin string
		fetch  string
		yaml   string
		err    error
		status int
		code   string
		calls  int
		seen   string
	}{
		{name: "shipped", query: "?name=mcp-cbuild", yaml: "name: mcp-cbuild\n", status: 200, calls: 1, seen: "mcp-cbuild"},
		{name: "custom", query: "?name=%20custom%20", yaml: "name: custom\n# UTF-8: λ\n", status: 200, calls: 1, seen: "custom"},
		{name: "empty yaml", query: "?name=empty", status: 200, calls: 1, seen: "empty"},
		{name: "missing name", status: 400, code: "BAD_REQUEST"},
		{name: "blank name", query: "?name=%20%20", status: 400, code: "BAD_REQUEST"},
		{name: "method", method: http.MethodPost, query: "?name=demo", status: 405},
		{name: "origin", query: "?name=demo", origin: "http://example.invalid", status: 403, code: "CROSS_ORIGIN"},
		{name: "fetch site", query: "?name=demo", fetch: "cross-site", status: 403, code: "CROSS_ORIGIN"},
		{name: "host", query: "?name=demo", host: "example.invalid:9081", status: 403, code: "HOST_NOT_ALLOWED"},
		{name: "owner error", query: "?name=demo", err: errors.New("synthetic private path: permission denied"), status: 500, code: "MANIFEST_VIEW_FAILED", calls: 1, seen: "demo"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			viewer := &fakeManifestViewer{yaml: tc.yaml, err: tc.err}
			s := &Server{cfg: Config{Port: 9081}, mux: http.NewServeMux(), manifestViewer: viewer}
			registerManifestRoutes(s)
			method := tc.method
			if method == "" {
				method = http.MethodGet
			}
			req := httptest.NewRequest(method, "http://127.0.0.1:9081/api/manifest/view"+tc.query, nil)
			if tc.host != "" {
				req.Host = tc.host
			}
			req.Header.Set("Origin", tc.origin)
			req.Header.Set("Sec-Fetch-Site", tc.fetch)
			rec := httptest.NewRecorder()
			s.ServeHTTP(rec, req)
			if rec.Code != tc.status || viewer.calls != tc.calls || viewer.name != tc.seen {
				t.Fatalf("status/calls/name = %d/%d/%q, want %d/%d/%q; body=%s", rec.Code, viewer.calls, viewer.name, tc.status, tc.calls, tc.seen, rec.Body.String())
			}
			if tc.status == http.StatusMethodNotAllowed {
				if rec.Header().Get("Allow") != "GET" {
					t.Errorf("Allow = %q, want GET", rec.Header().Get("Allow"))
				}
				return
			}
			if rec.Header().Get("Content-Type") != "application/json" {
				t.Errorf("Content-Type = %q", rec.Header().Get("Content-Type"))
			}
			var body map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if tc.status == http.StatusOK {
				yaml, isString := body["yaml"].(string)
				if !isString || yaml != tc.yaml || len(body) != 1 {
					t.Errorf("body = %#v, want only yaml string %q", body, tc.yaml)
				}
			} else if body["code"] != tc.code {
				t.Errorf("code = %#v, want %q", body["code"], tc.code)
			}
			if tc.err != nil && (body["error"] != "internal error reading manifest" || strings.Contains(rec.Body.String(), tc.err.Error())) {
				t.Errorf("unsafe owner failure body = %s", rec.Body.String())
			}
		})
	}
}

func (f *fakeManifestGetter) ManifestGetWithHash(name string) (string, string, error) {
	return f.yaml, f.hash, f.err
}

type fakeManifestEditor struct {
	seenName         string
	seenYAML         string
	seenExpectedHash string
	returnHash       string // injected to assert handler forwards backend's hash into response body
	err              error
}

func (f *fakeManifestEditor) ManifestEditWithHash(name, yaml, expectedHash string) (string, error) {
	f.seenName, f.seenYAML, f.seenExpectedHash = name, yaml, expectedHash
	return f.returnHash, f.err
}

func newManifestTestServerFull(
	create *fakeManifestCreator,
	validate *fakeManifestValidator,
	getter *fakeManifestGetter,
	editor *fakeManifestEditor,
) *Server {
	s := &Server{
		mux:               http.NewServeMux(),
		manifestCreator:   create,
		manifestValidator: validate,
		manifestGetter:    getter,
		manifestEditor:    editor,
	}
	registerManifestRoutes(s)
	return s
}

// ---- /api/manifest/get ----

func TestManifestGetHandler_RejectsNonGET(t *testing.T) {
	s := newManifestTestServerFull(&fakeManifestCreator{}, &fakeManifestValidator{},
		&fakeManifestGetter{yaml: "name: x", hash: "h"}, &fakeManifestEditor{})
	req := httptest.NewRequest(http.MethodPost, "/api/manifest/get?name=x", nil)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", rec.Code)
	}
}

func TestManifestGetHandler_ReturnsYAMLAndHash(t *testing.T) {
	getter := &fakeManifestGetter{yaml: "name: demo\n", hash: "abc123"}
	s := newManifestTestServerFull(&fakeManifestCreator{}, &fakeManifestValidator{},
		getter, &fakeManifestEditor{})
	req := httptest.NewRequest(http.MethodGet, "/api/manifest/get?name=demo", nil)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	var body manifestGetResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if body.YAML != "name: demo\n" || body.Hash != "abc123" {
		t.Errorf("body = %+v", body)
	}
}

func TestManifestGetHandler_EmptyName_400(t *testing.T) {
	s := newManifestTestServerFull(&fakeManifestCreator{}, &fakeManifestValidator{},
		&fakeManifestGetter{}, &fakeManifestEditor{})
	req := httptest.NewRequest(http.MethodGet, "/api/manifest/get?name=", nil)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
}

// ---- /api/manifest/edit (Appendix P1-3: 200 + {hash} instead of 204) ----

func TestManifestEditHandler_ForwardsNameYAMLAndHash(t *testing.T) {
	editor := &fakeManifestEditor{returnHash: "new-hash-xyz"}
	s := newManifestTestServerFull(&fakeManifestCreator{}, &fakeManifestValidator{},
		&fakeManifestGetter{}, editor)
	rec := postJSON(t, s, "/api/manifest/edit",
		`{"name":"demo","yaml":"name: demo\nkind: global\n","expected_hash":"abc"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%q", rec.Code, rec.Body.String())
	}
	if editor.seenName != "demo" || editor.seenYAML != "name: demo\nkind: global\n" || editor.seenExpectedHash != "abc" {
		t.Errorf("got name=%q yaml=%q hash=%q", editor.seenName, editor.seenYAML, editor.seenExpectedHash)
	}
	var body manifestWriteResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if body.Hash != "new-hash-xyz" {
		t.Errorf("body.Hash = %q, want %q", body.Hash, "new-hash-xyz")
	}
}

func TestManifestEditHandler_HashMismatch_Returns409(t *testing.T) {
	editor := &fakeManifestEditor{err: api.ErrManifestHashMismatch}
	s := newManifestTestServerFull(&fakeManifestCreator{}, &fakeManifestValidator{},
		&fakeManifestGetter{}, editor)
	rec := postJSON(t, s, "/api/manifest/edit",
		`{"name":"demo","yaml":"name: demo","expected_hash":"stale"}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "MANIFEST_HASH_MISMATCH") {
		t.Errorf("body missing error code: %q", rec.Body.String())
	}
}

func TestManifestEditHandler_OtherError_Returns500(t *testing.T) {
	editor := &fakeManifestEditor{err: errors.New("disk full")}
	s := newManifestTestServerFull(&fakeManifestCreator{}, &fakeManifestValidator{},
		&fakeManifestGetter{}, editor)
	rec := postJSON(t, s, "/api/manifest/edit",
		`{"name":"demo","yaml":"name: demo","expected_hash":""}`)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d", rec.Code)
	}
}

func TestManifestEditHandler_NotFound_Returns404(t *testing.T) {
	cases := []struct {
		name string
		err  error
	}{
		{
			name: "os-not-exist",
			err:  &os.PathError{Op: "open", Path: `/home/example/.mcphub/servers/ghost/manifest.yaml`, Err: os.ErrNotExist},
		},
		{
			name: "api-not-found",
			err:  errors.New(`manifest "ghost" does not exist; use create instead`),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			editor := &fakeManifestEditor{err: tc.err}
			s := newManifestTestServerFull(&fakeManifestCreator{}, &fakeManifestValidator{},
				&fakeManifestGetter{}, editor)
			rec := postJSON(t, s, "/api/manifest/edit",
				`{"name":"ghost","yaml":"name: ghost","expected_hash":"old-hash"}`)
			if rec.Code != http.StatusNotFound {
				t.Fatalf("status = %d, want 404, body=%q", rec.Code, rec.Body.String())
			}
			body := rec.Body.String()
			if !strings.Contains(body, "MANIFEST_NOT_FOUND") {
				t.Errorf("body=%q missing MANIFEST_NOT_FOUND code", body)
			}
			if strings.Contains(body, "/home/example") || strings.Contains(body, "use create instead") {
				t.Errorf("body leaks backend not-found detail: %q", body)
			}
		})
	}
}

// Codex R1 (#16 P2): 500 responses must not echo raw err.Error() because
// backend errors on disk-bound calls wrap *os.PathError and leak absolute
// filesystem paths. Verify the three handlers all sanitize before responding.

func TestManifestGetHandler_500DoesNotLeakErrorDetails(t *testing.T) {
	leaky := errors.New("open /home/example/.secret/manifests/demo/manifest.yaml: permission denied")
	getter := &fakeManifestGetter{err: leaky}
	s := newManifestTestServerFull(&fakeManifestCreator{}, &fakeManifestValidator{},
		getter, &fakeManifestEditor{})
	req := httptest.NewRequest(http.MethodGet, "/api/manifest/get?name=demo", nil)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	body := rec.Body.String()
	if strings.Contains(body, "/home/example") || strings.Contains(body, "permission denied") {
		t.Errorf("response body leaks filesystem path or raw error: %q", body)
	}
	if !strings.Contains(body, "internal error") {
		t.Errorf("response body missing generic message: %q", body)
	}
}

func TestManifestEditHandler_500DoesNotLeakErrorDetails(t *testing.T) {
	leaky := errors.New("atomic rename: rename /var/lib/mcphub/servers/demo/manifest.yaml.tmp: no space left on device")
	editor := &fakeManifestEditor{err: leaky}
	s := newManifestTestServerFull(&fakeManifestCreator{}, &fakeManifestValidator{},
		&fakeManifestGetter{}, editor)
	rec := postJSON(t, s, "/api/manifest/edit",
		`{"name":"demo","yaml":"name: demo","expected_hash":""}`)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	body := rec.Body.String()
	if strings.Contains(body, "/var/lib") || strings.Contains(body, "no space left") {
		t.Errorf("response body leaks filesystem path or raw error: %q", body)
	}
	if !strings.Contains(body, "internal error") {
		t.Errorf("response body missing generic message: %q", body)
	}
}

func TestManifestEditHandler_HashMismatch_PassesThrough(t *testing.T) {
	// Hash-mismatch is a legitimate client-facing signal with a generic
	// message; the sanitization must NOT apply to it.
	editor := &fakeManifestEditor{err: api.ErrManifestHashMismatch}
	s := newManifestTestServerFull(&fakeManifestCreator{}, &fakeManifestValidator{},
		&fakeManifestGetter{}, editor)
	rec := postJSON(t, s, "/api/manifest/edit",
		`{"name":"demo","yaml":"name: demo","expected_hash":"stale"}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "MANIFEST_HASH_MISMATCH") {
		t.Errorf("hash-mismatch code missing from body: %q", rec.Body.String())
	}
}

func TestManifestCreateHandler_500DoesNotLeakErrorDetails(t *testing.T) {
	leaky := errors.New("mkdir /etc/secret/servers/demo: permission denied")
	creator := &fakeManifestCreator{err: leaky}
	s := newManifestTestServerFull(creator, &fakeManifestValidator{},
		&fakeManifestGetter{}, &fakeManifestEditor{})
	rec := postJSON(t, s, "/api/manifest/create",
		`{"name":"demo","yaml":"name: demo"}`)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	body := rec.Body.String()
	if strings.Contains(body, "/etc/secret") || strings.Contains(body, "permission denied") {
		t.Errorf("response body leaks filesystem path or raw error: %q", body)
	}
	if !strings.Contains(body, "internal error") {
		t.Errorf("response body missing generic message: %q", body)
	}
}

// Codex R7 (a2b-combined-pr-followups item #3): three coverage gaps on
// /api/manifest/edit that parallel the already-covered get/create handlers.

func TestManifestEditHandler_EmptyName_400(t *testing.T) {
	s := newManifestTestServerFull(&fakeManifestCreator{}, &fakeManifestValidator{},
		&fakeManifestGetter{}, &fakeManifestEditor{})
	rec := postJSON(t, s, "/api/manifest/edit",
		`{"name":"","yaml":"name: demo","expected_hash":""}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "BAD_REQUEST") {
		t.Errorf("body=%q missing BAD_REQUEST code", rec.Body.String())
	}
}

func TestManifestEditHandler_MalformedJSON_400(t *testing.T) {
	s := newManifestTestServerFull(&fakeManifestCreator{}, &fakeManifestValidator{},
		&fakeManifestGetter{}, &fakeManifestEditor{})
	rec := postJSON(t, s, "/api/manifest/edit", `{not-json`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "BAD_REQUEST") {
		t.Errorf("body=%q missing BAD_REQUEST code", rec.Body.String())
	}
}

func TestManifestEditHandler_RejectsNonPOST_405(t *testing.T) {
	s := newManifestTestServerFull(&fakeManifestCreator{}, &fakeManifestValidator{},
		&fakeManifestGetter{}, &fakeManifestEditor{})
	req := httptest.NewRequest(http.MethodGet, "/api/manifest/edit", nil)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", rec.Code)
	}
	if got := rec.Header().Get("Allow"); got != "POST" {
		t.Errorf("Allow header = %q, want POST", got)
	}
}

// ---- GET /api/manifests + DELETE /api/manifest/:name ----

type fakeManifestLister struct {
	called bool
	out    []string
	err    error
}

func (f *fakeManifestLister) ManifestList() ([]string, error) {
	f.called = true
	return f.out, f.err
}

type fakeManifestDeleter struct {
	called   bool
	seenName string
	err      error
}

func (f *fakeManifestDeleter) ManifestDelete(name string) error {
	f.called = true
	f.seenName = name
	return f.err
}

type fakeCatalogLister struct {
	called bool
	out    []config.CatalogFields
	err    error
}

func (f *fakeCatalogLister) CatalogList() ([]config.CatalogFields, error) {
	f.called = true
	return f.out, f.err
}

// newManifestListDeleteTestServer wires only the list + delete subsets plus
// the four create/validate/get/edit fakes the shared registerManifestRoutes
// references at registration time. The create/validate/get/edit handlers are
// never exercised here, but registerManifestRoutes runs all of them, so the
// fields must be non-nil to avoid a nil dereference if a stray request hits.
func newManifestListDeleteTestServer(lister *fakeManifestLister, deleter *fakeManifestDeleter) *Server {
	s := &Server{
		mux:               http.NewServeMux(),
		manifestCreator:   &fakeManifestCreator{},
		manifestValidator: &fakeManifestValidator{},
		manifestGetter:    &fakeManifestGetter{},
		manifestEditor:    &fakeManifestEditor{},
		manifestLister:    lister,
		manifestDeleter:   deleter,
		catalogLister:     &fakeCatalogLister{},
	}
	registerManifestRoutes(s)
	return s
}

// newCatalogTestServer wires the catalog subset plus the create/validate/
// get/edit/list/delete fakes the shared registerManifestRoutes references
// at registration time (so a stray request can't nil-deref). Only the
// /api/catalog handler is exercised here.
func newCatalogTestServer(catalog *fakeCatalogLister) *Server {
	s := &Server{
		mux:               http.NewServeMux(),
		manifestCreator:   &fakeManifestCreator{},
		manifestValidator: &fakeManifestValidator{},
		manifestGetter:    &fakeManifestGetter{},
		manifestEditor:    &fakeManifestEditor{},
		manifestLister:    &fakeManifestLister{},
		manifestDeleter:   &fakeManifestDeleter{},
		catalogLister:     catalog,
	}
	registerManifestRoutes(s)
	return s
}

func TestManifestListHandler_RejectsNonGET(t *testing.T) {
	s := newManifestListDeleteTestServer(&fakeManifestLister{}, &fakeManifestDeleter{})
	req := httptest.NewRequest(http.MethodPost, "/api/manifests", nil)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", rec.Code)
	}
	if got := rec.Header().Get("Allow"); got != "GET" {
		t.Errorf("Allow header = %q, want GET", got)
	}
}

func TestManifestListHandler_RejectsCrossOrigin(t *testing.T) {
	s := newManifestListDeleteTestServer(&fakeManifestLister{}, &fakeManifestDeleter{})
	req := httptest.NewRequest(http.MethodGet, "/api/manifests", nil)
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", rec.Code)
	}
}

func TestManifestListHandler_ReturnsNames(t *testing.T) {
	lister := &fakeManifestLister{out: []string{"memory", "time", "serena"}}
	s := newManifestListDeleteTestServer(lister, &fakeManifestDeleter{})
	req := httptest.NewRequest(http.MethodGet, "/api/manifests", nil)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%q", rec.Code, rec.Body.String())
	}
	var body manifestListResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(body.Manifests) != 3 || body.Manifests[0] != "memory" {
		t.Errorf("manifests = %v", body.Manifests)
	}
}

func TestManifestListHandler_EmptyIsNonNullArray_200(t *testing.T) {
	// Empty set is 200 [] (NOT 404) — "no manifests yet" is a normal state.
	lister := &fakeManifestLister{out: nil}
	s := newManifestListDeleteTestServer(lister, &fakeManifestDeleter{})
	req := httptest.NewRequest(http.MethodGet, "/api/manifests", nil)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `"manifests":[]`) {
		t.Errorf("empty list must serialize as []: %q", rec.Body.String())
	}
}

func TestManifestListHandler_BackendError_500Sanitized(t *testing.T) {
	lister := &fakeManifestLister{err: errors.New("readdir /home/example/.local/share/mcphub/servers: permission denied")}
	s := newManifestListDeleteTestServer(lister, &fakeManifestDeleter{})
	req := httptest.NewRequest(http.MethodGet, "/api/manifests", nil)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	body := rec.Body.String()
	if strings.Contains(body, "/home/example") || strings.Contains(body, "permission denied") {
		t.Errorf("body leaks filesystem path or raw error: %q", body)
	}
	if !strings.Contains(body, "MANIFEST_LIST_FAILED") {
		t.Errorf("body=%q missing MANIFEST_LIST_FAILED code", body)
	}
}

// ---- GET /api/catalog (§10 v2a — Catalog descriptions) ----

func TestCatalogHandler_ReturnsEnrichedEntries(t *testing.T) {
	catalog := &fakeCatalogLister{out: []config.CatalogFields{
		{Name: "serena", Description: "Semantic code toolkit.", Kind: "global"},
		{Name: "mcp-language-server", Description: "Language-server backend.", Kind: "workspace-scoped"},
	}}
	s := newCatalogTestServer(catalog)
	req := httptest.NewRequest(http.MethodGet, "/api/catalog", nil)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%q", rec.Code, rec.Body.String())
	}
	if !catalog.called {
		t.Error("CatalogList was not called")
	}
	var body catalogListResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(body.Catalog) != 2 {
		t.Fatalf("catalog len = %d, want 2: %+v", len(body.Catalog), body.Catalog)
	}
	if body.Catalog[0].Name != "serena" || body.Catalog[0].Description != "Semantic code toolkit." || body.Catalog[0].Kind != "global" {
		t.Errorf("entry[0] = %+v", body.Catalog[0])
	}
	if body.Catalog[1].Kind != "workspace-scoped" {
		t.Errorf("entry[1].Kind = %q, want workspace-scoped", body.Catalog[1].Kind)
	}
}

func TestCatalogHandler_EmptyIsNonNullArray_200(t *testing.T) {
	// Empty set is 200 {"catalog":[]} (NOT 404) — "no servers yet" is normal.
	s := newCatalogTestServer(&fakeCatalogLister{out: nil})
	req := httptest.NewRequest(http.MethodGet, "/api/catalog", nil)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `"catalog":[]`) {
		t.Errorf("empty catalog must serialize as []: %q", rec.Body.String())
	}
}

func TestCatalogHandler_RejectsNonGET(t *testing.T) {
	s := newCatalogTestServer(&fakeCatalogLister{})
	req := httptest.NewRequest(http.MethodPost, "/api/catalog", nil)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", rec.Code)
	}
	if got := rec.Header().Get("Allow"); got != "GET" {
		t.Errorf("Allow header = %q, want GET", got)
	}
}

func TestCatalogHandler_RejectsCrossOrigin(t *testing.T) {
	s := newCatalogTestServer(&fakeCatalogLister{})
	req := httptest.NewRequest(http.MethodGet, "/api/catalog", nil)
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", rec.Code)
	}
}

func TestCatalogHandler_BackendError_500Sanitized(t *testing.T) {
	catalog := &fakeCatalogLister{err: errors.New("readdir /home/example/.local/share/mcphub/servers: permission denied")}
	s := newCatalogTestServer(catalog)
	req := httptest.NewRequest(http.MethodGet, "/api/catalog", nil)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	body := rec.Body.String()
	if strings.Contains(body, "/home/example") || strings.Contains(body, "permission denied") {
		t.Errorf("body leaks filesystem path or raw error: %q", body)
	}
	if !strings.Contains(body, "CATALOG_LIST_FAILED") {
		t.Errorf("body=%q missing CATALOG_LIST_FAILED code", body)
	}
}

func TestManifestDeleteHandler_RejectsNonDELETE(t *testing.T) {
	deleter := &fakeManifestDeleter{}
	s := newManifestListDeleteTestServer(&fakeManifestLister{}, deleter)
	req := httptest.NewRequest(http.MethodGet, "/api/manifest/demo", nil)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", rec.Code)
	}
	if got := rec.Header().Get("Allow"); got != "DELETE" {
		t.Errorf("Allow header = %q, want DELETE", got)
	}
	if deleter.called {
		t.Error("deleter must NOT be called on a method-rejected request")
	}
}

func TestManifestDeleteHandler_RejectsCrossOrigin(t *testing.T) {
	deleter := &fakeManifestDeleter{}
	s := newManifestListDeleteTestServer(&fakeManifestLister{}, deleter)
	req := httptest.NewRequest(http.MethodDelete, "/api/manifest/demo", nil)
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", rec.Code)
	}
	if deleter.called {
		t.Error("deleter must NOT be called on a CSRF-rejected request")
	}
}

func TestManifestDeleteHandler_Success_200AndForwardsName(t *testing.T) {
	deleter := &fakeManifestDeleter{}
	s := newManifestListDeleteTestServer(&fakeManifestLister{}, deleter)
	req := httptest.NewRequest(http.MethodDelete, "/api/manifest/demo", nil)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	// R4-2: delete now returns 200 + {restart_required, hub_live} (was 204).
	// Gate-OFF here (no hubMcpComp) → both false.
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200, body=%q", rec.Code, rec.Body.String())
	}
	var body manifestMutationResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode delete response: %v (body=%q)", err, rec.Body.String())
	}
	if body.RestartRequired || body.HubLive {
		t.Fatalf("gate-OFF delete must report restart_required=false hub_live=false, got %+v", body)
	}
	if !deleter.called || deleter.seenName != "demo" {
		t.Fatalf("deleter saw name=%q called=%v, want demo/true", deleter.seenName, deleter.called)
	}
}

func TestManifestDeleteHandler_EmptyName_400(t *testing.T) {
	deleter := &fakeManifestDeleter{}
	s := newManifestListDeleteTestServer(&fakeManifestLister{}, deleter)
	req := httptest.NewRequest(http.MethodDelete, "/api/manifest/", nil)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
	if deleter.called {
		t.Error("deleter must NOT be called when no name is given")
	}
}

func TestManifestDeleteHandler_NotFound_404(t *testing.T) {
	deleter := &fakeManifestDeleter{err: errors.New(`manifest "ghost" does not exist`)}
	s := newManifestListDeleteTestServer(&fakeManifestLister{}, deleter)
	req := httptest.NewRequest(http.MethodDelete, "/api/manifest/ghost", nil)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404, body=%q", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "MANIFEST_NOT_FOUND") {
		t.Errorf("body=%q missing MANIFEST_NOT_FOUND code", rec.Body.String())
	}
}

func TestManifestDeleteHandler_BackendError_500Sanitized(t *testing.T) {
	deleter := &fakeManifestDeleter{err: errors.New("remove /var/lib/mcphub/servers/demo: directory not empty")}
	s := newManifestListDeleteTestServer(&fakeManifestLister{}, deleter)
	req := httptest.NewRequest(http.MethodDelete, "/api/manifest/demo", nil)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	body := rec.Body.String()
	if strings.Contains(body, "/var/lib") || strings.Contains(body, "directory not empty") {
		t.Errorf("body leaks filesystem path or raw error: %q", body)
	}
	if !strings.Contains(body, "MANIFEST_DELETE_FAILED") {
		t.Errorf("body=%q missing MANIFEST_DELETE_FAILED code", body)
	}
}

// Coexistence guard: the /api/manifest/ subtree DELETE handler must NOT
// shadow the exact-path create/validate/get/edit handlers. A POST to
// /api/manifest/create still routes to the create handler (which forwards
// to the create fake), not the delete subtree (which would 405 on POST).
func TestManifestDeleteSubtree_DoesNotShadowExactPaths(t *testing.T) {
	create := &fakeManifestCreator{}
	deleter := &fakeManifestDeleter{}
	s := &Server{
		mux:               http.NewServeMux(),
		manifestCreator:   create,
		manifestValidator: &fakeManifestValidator{},
		manifestGetter:    &fakeManifestGetter{},
		manifestEditor:    &fakeManifestEditor{},
		manifestLister:    &fakeManifestLister{},
		manifestDeleter:   deleter,
	}
	registerManifestRoutes(s)
	rec := postJSON(t, s, "/api/manifest/create",
		`{"name":"demo","yaml":"name: demo\nkind: global\n"}`)
	// R4-2: create returns 200 (was 204) — the exact-path handler still wins.
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/manifest/create status = %d, want 200 (exact path must win)", rec.Code)
	}
	if create.name != "demo" {
		t.Error("create handler should have run (recorded name), not the delete subtree")
	}
	if deleter.called {
		t.Error("delete subtree must NOT have intercepted POST /api/manifest/create")
	}
}

func TestManifestCreateHandler_RetryableLeaseConflict409(t *testing.T) {
	const canary = "C:\\synthetic\\private-lease-path"
	create := &fakeManifestCreator{err: fmt.Errorf("%s: %w", canary, &api.LeaseFailure{
		FailureID: "E_ADOPT_LEASE_BUSY",
		Retryable: true,
	})}
	s := newManifestTestServer(create, &fakeManifestValidator{})
	rec := postJSON(t, s, "/api/manifest/create", `{"name":"demo","yaml":"name: demo"}`)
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
	if body.Code != "MANIFEST_LEASE_BUSY" || body.FailureID != "E_ADOPT_LEASE_BUSY" || !body.Retryable {
		t.Fatalf("lease conflict body=%+v", body)
	}
	if !strings.Contains(body.Error, "retry") {
		t.Fatalf("lease conflict is not actionable: %+v", body)
	}
	if strings.Contains(rec.Body.String(), canary) {
		t.Fatalf("lease conflict leaked wrapped backend details: %q", rec.Body.String())
	}
}
