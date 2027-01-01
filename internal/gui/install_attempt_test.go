package gui

import (
	"context"
	"crypto/rand"
	"encoding/hex"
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
)

type installAttemptTestReadiness struct{}

func (installAttemptTestReadiness) Await(context.Context, api.ReceivingReadinessRequestV1) (api.CommandSettlementV1, error) {
	return api.CommandSettlementV1{CommitState: "settled", Snapshot: api.ReadinessSnapshotV1{Settled: true}}, nil
}

func TestInstallAttemptHTTPReceiptAndRecovery(t *testing.T) {
	for _, tc := range []struct {
		name       string
		warning    string
		wantStatus int
		lost       bool
		catalog    bool
	}{
		{"direct", "", http.StatusNoContent, false, false},
		{"catalog-lost-warning", "synthetic shadow warning", http.StatusOK, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const name = "install-attempt-http"
			const requestKey = "b1c55f6ca8a3452bb24ee36ce74be001"
			_, _, stateRoot := setupGUIAdoptTestEnv(t, name, "# synthetic original config\n")
			previousInstall := realInstallerInstallWithAttempt
			realInstallerInstallWithAttempt = func(ctx context.Context, a *api.API, opts api.InstallOpts, req *api.InstallAttemptRequest) (api.CommandSettlementV1, api.InstallAttemptState, *api.InstallAttemptReceipt, error) {
				coordinator := api.NewCommandCoordinator(a)
				// The GUI TestMain owns synthetic autostart and scheduler
				// fixtures. Simulate the readiness observation only, while
				// the attempt reservation and manifest effects are real.
				coordinator.Receiver = installAttemptTestReadiness{}
				return coordinator.InstallWithAttempt(ctx, opts, req)
			}
			t.Cleanup(func() { realInstallerInstallWithAttempt = previousInstall })
			previousWarning := installShadowWarnFn
			installShadowWarnFn = func(string) string { return tc.warning }
			t.Cleanup(func() { installShadowWarnFn = previousWarning })

			newServer := func(port int) *Server {
				a := api.NewAPI()
				s := &Server{mux: http.NewServeMux(), api: a, installer: realInstaller{api: a}}
				s.port.Store(int32(port))
				registerInstallRoutes(s)
				return s
			}
			const startPort = 9125
			s := newServer(startPort)
			testExecutable, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			revision, err := s.api.ManifestCreateWithHash(name,
				fmt.Sprintf("name: %s\nkind: global\ntransport: stdio-bridge\ncommand: %q\ndaemons:\n  - name: default\n    port: 23279\n", name, testExecutable))
			if err != nil {
				t.Fatalf("create synthetic manifest: %v", err)
			}
			request := func(s *Server, method, path, body, origin string) *httptest.ResponseRecorder {
				t.Helper()
				r := httptest.NewRequest(method, fmt.Sprintf("http://127.0.0.1:%d%s", s.Port(), path), strings.NewReader(body))
				if body != "" {
					r.Header.Set("Content-Type", "application/json")
				}
				if origin != "" {
					r.Header.Set("Origin", origin)
				}
				rec := httptest.NewRecorder()
				s.ServeHTTP(rec, r)
				return rec
			}
			read := func(s *Server) api.InstallAttemptState {
				t.Helper()
				rec := request(s, http.MethodGet, "/api/install/attempt?name="+name, "", "")
				var state api.InstallAttemptState
				if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-store" ||
					rec.Header().Get(installAttemptReceiptHeader) != "" || strings.Contains(rec.Body.String(), "token") ||
					json.Unmarshal(rec.Body.Bytes(), &state) != nil {
					t.Fatalf("status read produced an invalid or unsafe response: status=%d", rec.Code)
				}
				return state
			}
			forbidden := request(s, http.MethodGet, "/api/install/attempt?name="+name, "", "https://example.invalid")
			if forbidden.Code != http.StatusForbidden {
				t.Fatalf("cross-origin status read returned %d", forbidden.Code)
			}
			initial := read(s)
			if initial != (api.InstallAttemptState{Generation: api.InstallAttemptInitialGeneration, Status: api.InstallAttemptFree}) {
				t.Fatalf("unexpected initial state: %+v", initial)
			}
			initialJSON, _ := json.Marshal(initial)
			t.Logf("initial GET %s", initialJSON)
			body := fmt.Sprintf(`{"name":%q,"expected_hash":%q,"attempt":{"generation":%q,"key":%q}}`, name, revision, initial.Generation, requestKey)
			if tc.catalog {
				body = fmt.Sprintf(`{"name":%q,"attempt":{"generation":%q,"key":%q}}`, name, initial.Generation, requestKey)
			}
			beforeEffects := testInstallAutostartFixture.snapshot()
			wrongHash := fmt.Sprintf(`{"name":%q,"expected_hash":%q,"attempt":{"generation":%q,"key":%q}}`,
				name, strings.Repeat("0", 64), initial.Generation, requestKey)
			refused := request(s, http.MethodPost, "/api/install", wrongHash, "")
			if refused.Code != http.StatusConflict || !strings.Contains(refused.Body.String(), "MANIFEST_HASH_MISMATCH") ||
				refused.Header().Get(installAttemptReceiptHeader) != "" || read(s) != initial {
				t.Fatalf("explicit revision mismatch changed attempt admission: status=%d", refused.Code)
			}
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			canceledRequest := httptest.NewRequestWithContext(ctx, http.MethodPost,
				fmt.Sprintf("http://127.0.0.1:%d/api/install", startPort), strings.NewReader(body))
			canceledRequest.Header.Set("Content-Type", "application/json")
			canceledResponse := httptest.NewRecorder()
			s.ServeHTTP(canceledResponse, canceledRequest)
			if canceledResponse.Code != http.StatusInternalServerError || canceledResponse.Header().Get(installAttemptReceiptHeader) != "" ||
				read(s) != initial || testInstallAutostartFixture.snapshot() != beforeEffects {
				t.Fatalf("canceled or stale install produced an effect or receipt: status=%d", canceledResponse.Code)
			}
			original := request(s, http.MethodPost, "/api/install", body, fmt.Sprintf("http://127.0.0.1:%d", startPort))
			var receipt api.InstallAttemptReceipt
			if original.Code != tc.wantStatus || original.Header().Get("Cache-Control") != "no-store" ||
				json.Unmarshal([]byte(original.Header().Get(installAttemptReceiptHeader)), &receipt) != nil || receipt.Token == "" ||
				strings.Contains(original.Body.String(), receipt.Token) {
				t.Fatalf("original install response unavailable or unsafe: status=%d", original.Code)
			}
			wantBody := ""
			if tc.warning != "" {
				wantBody = fmt.Sprintf(`{"warning":%q}`+"\n", tc.warning)
			}
			if original.Body.String() != wantBody {
				t.Fatal("install warning/body contract changed")
			}
			redactedReceipt := receipt
			redactedReceipt.Token = "<original-token>"
			receiptJSON, _ := json.Marshal(redactedReceipt)
			t.Logf("original POST status=%d X-MCPHub-Install-Receipt=%s", original.Code, receiptJSON)

			intentPath := filepath.Join(stateRoot, "supervisor-intent.json")
			installed, err := os.ReadFile(intentPath)
			if err != nil || !strings.Contains(string(installed), name) {
				t.Fatalf("the synthetic persisted intent did not acquire the daemon: %v", err)
			}
			appliedEffects := testInstallAutostartFixture.snapshot()
			if appliedEffects.startOwnerCalls != beforeEffects.startOwnerCalls+1 {
				t.Fatal("install did not start the synthetic owner exactly once")
			}
			s = newServer(startPort + 1)
			state := read(s)
			if state.Generation != receipt.Generation || state.Key != requestKey || state.ManifestHash != revision ||
				state.Status != api.InstallAttemptAwaitingAck || state.Result != api.InstallAttemptResultVerified || !state.Reviewable ||
				receipt.Key != state.Key || receipt.ManifestHash != state.ManifestHash || receipt.Status != state.Status || receipt.Result != state.Result {
				t.Fatalf("reopened state does not bind the original verified result: %+v", state)
			}
			stateJSON, _ := json.Marshal(state)
			t.Logf("reopened GET %s", stateJSON)
			for _, replay := range []string{body, fmt.Sprintf(`{"name":%q}`, name)} {
				blocked := request(s, http.MethodPost, "/api/install", replay, "")
				if blocked.Code != http.StatusConflict || !strings.Contains(blocked.Body.String(), "INSTALL_ATTEMPT_PROTECTED") ||
					blocked.Header().Get(installAttemptReceiptHeader) != "" || strings.Contains(blocked.Body.String(), receipt.Token) {
					t.Fatalf("replay did not preserve the hold: status=%d", blocked.Code)
				}
			}

			ackBody := struct {
				Name string `json:"name"`
				api.InstallAttemptAcknowledgment
			}{Name: name, InstallAttemptAcknowledgment: api.InstallAttemptAcknowledgment{
				Generation: state.Generation, Key: state.Key, ManifestHash: state.ManifestHash,
				Status: state.Status, Result: state.Result, Review: tc.lost,
			}}
			if !tc.lost {
				ackBody.Token = receipt.Token
			}
			wrong := ackBody
			wrong.Result = api.InstallAttemptResultUnknown
			wrongJSON, _ := json.Marshal(wrong)
			bad := request(s, http.MethodPost, "/api/install/attempt/ack", string(wrongJSON), "")
			if bad.Code != http.StatusConflict || !strings.Contains(bad.Body.String(), "INSTALL_ATTEMPT_STALE") || read(s) != state {
				t.Fatalf("mismatched result changed the attempt: status=%d", bad.Code)
			}
			ackJSON, _ := json.Marshal(ackBody)
			blocked := request(s, http.MethodPost, "/api/install/attempt/ack", string(ackJSON), "https://example.invalid")
			if blocked.Code != http.StatusForbidden || read(s) != state {
				t.Fatalf("cross-origin ACK changed the attempt: status=%d", blocked.Code)
			}
			rec := request(s, http.MethodPost, "/api/install/attempt/ack", string(ackJSON), "")
			expected := state
			expected.Status, expected.Reviewable = api.InstallAttemptFree, false
			var acknowledged api.InstallAttemptState
			if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-store" ||
				rec.Header().Get(installAttemptReceiptHeader) != "" || strings.Contains(rec.Body.String(), "token") ||
				json.Unmarshal(rec.Body.Bytes(), &acknowledged) != nil || acknowledged != expected || read(s) != expected {
				t.Fatalf("valid acknowledgment did not release the exact result: status=%d", rec.Code)
			}
			t.Logf("ACK result %s", strings.TrimSpace(rec.Body.String()))
			stale := request(s, http.MethodPost, "/api/install", body, "")
			if stale.Code != http.StatusConflict || !strings.Contains(stale.Body.String(), "INSTALL_ATTEMPT_STALE") ||
				stale.Header().Get(installAttemptReceiptHeader) != "" {
				t.Fatalf("consumed generation was accepted: status=%d", stale.Code)
			}
			intent, err := os.ReadFile(intentPath)
			if err != nil || string(intent) != string(installed) || testInstallAutostartFixture.snapshot() != appliedEffects {
				t.Fatal("a refused replay or ACK changed synthetic install effects")
			}
		})
	}
}

func TestInstallAttemptHTTPWithholdsReceiptOnBackendError(t *testing.T) {

	previous := realInstallerInstallWithAttempt
	t.Cleanup(func() { realInstallerInstallWithAttempt = previous })
	for _, tc := range []struct {
		name        string
		commitState string
		settled     bool
		withReceipt bool
		guidance    string
	}{
		{"readiness-unverified", api.CommandCommitStateCommittedUnverified, false, true, committedInstallGuidance},
		{"readiness-verified", api.CommandCommitStateCommittedUnverified, true, true, "Installation and readiness were verified"},
		{"verified-finish-error", "settled", true, false, "Installation and readiness were verified"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var value [16]byte
			rand.Read(value[:])
			token := hex.EncodeToString(value[:])
			var receipt *api.InstallAttemptReceipt
			if tc.withReceipt {
				receipt = &api.InstallAttemptReceipt{Token: token}
			}
			realInstallerInstallWithAttempt = func(context.Context, *api.API, api.InstallOpts, *api.InstallAttemptRequest) (api.CommandSettlementV1, api.InstallAttemptState, *api.InstallAttemptReceipt, error) {
				settlement := api.CommandSettlementV1{
					CommitState: tc.commitState,
					Snapshot:    api.ReadinessSnapshotV1{Settled: tc.settled},
				}
				return settlement, api.InstallAttemptState{}, receipt, errors.Join(api.ErrAppliedLockReleaseUnconfirmed, errors.New(token))
			}
			a := api.NewAPI()
			s := &Server{mux: http.NewServeMux(), api: a, installer: realInstaller{api: a}}
			registerInstallRoutes(s)
			body := fmt.Sprintf(`{"name":"attempt","attempt":{"generation":"0","key":%q}}`, strings.Repeat("a", 32))
			rec := postJSON(t, s, "/api/install", body)
			var result struct {
				Error       string `json:"error"`
				CommitState string `json:"commit_state"`
				Retryable   bool   `json:"retryable"`
				Warning     string `json:"warning"`
			}
			if rec.Code != http.StatusInternalServerError || rec.Header().Get(installAttemptReceiptHeader) != "" ||
				strings.Contains(rec.Body.String(), token) || json.Unmarshal(rec.Body.Bytes(), &result) != nil ||
				result.CommitState != tc.commitState || !strings.Contains(result.Error, tc.guidance) ||
				result.Retryable || result.Warning != "" {
				t.Fatalf("failed finalization lost the verified readiness fact or exposed its receipt: status=%d", rec.Code)
			}
		})
	}
}

func TestInstallAttemptInputDoesNotFallBackToLegacy(t *testing.T) {
	inst := &fakeInstaller{}
	s := newInstallTestServer(inst)
	for _, request := range []struct{ path, body string }{
		{"/api/install?name=attempt&attempt=x", ""},
		{"/api/install?name=attempt&generation=0", ""},
		{"/api/install?name=attempt&token=synthetic", ""},
		{"/api/install", `{"name":"attempt","generation":"0"}`},
		{"/api/install", `{"name":"attempt","key":null}`},
		{"/api/install", `{"name":"attempt","token":false}`},
		{"/api/install", `{"name":"attempt","token":null,"attempt":{"generation":"0","key":"0123456789abcdef0123456789abcdef"}}`},
		{"/api/install", `{"name":"attempt","expected_hash":null,"attempt":{"generation":"0","key":"0123456789abcdef0123456789abcdef"}}`},
		{"/api/install", `{"name":"attempt","expected_hash":"","attempt":{"generation":"0","key":"0123456789abcdef0123456789abcdef"}}`},
		{"/api/install", `{"name":"attempt","expected_hash":{},"attempt":{"generation":"0","key":"0123456789abcdef0123456789abcdef"}}`},
		{"/api/install", `{"name":"attempt","attempt":{"generation":"0","key":"0123456789abcdef0123456789abcdef","token":"misplaced"}}`},
		{"/api/install?name=attempt", `{"attempt":{"generation":"0","key":"0123456789abcdef0123456789abcdef"}}`},
		{"/api/install", `{"name":"attempt","attempt":null}`},
		{"/api/install", `{"name":"attempt","attempt":"wrong","expected_hash":"expected"}`},
		{"/api/install?name=attempt", `{"name":"other","attempt":{},"expected_hash":"expected"}`},
	} {
		rec := postJSON(t, s, request.path, request.body)
		if rec.Code != http.StatusBadRequest || inst.called {
			t.Fatalf("malformed install attempt reached legacy=%v: status=%d", inst.called, rec.Code)
		}
	}
}

func TestInstallAttemptControlsPreserveUnrelatedLegacyFields(t *testing.T) {
	inst := &fakeInstaller{}
	s := newInstallTestServer(inst)
	rec := postJSON(t, s, "/api/install?name=attempt", `{"legacy_hint":null}`)
	if rec.Code != http.StatusNoContent || !inst.called || inst.seenName != "attempt" {
		t.Fatalf("unrelated legacy request fields changed query-name install: status=%d", rec.Code)
	}
}

func TestInstallAttemptRoutePreservesDeleteByName(t *testing.T) {
	u := &fakeUninstaller{report: &api.UninstallReport{}}
	s := newUninstallTestServer(u)
	rec := deleteReq(t, s, "/api/install/attempt")
	if rec.Code != http.StatusOK || !u.called || u.seenServer != "attempt" {
		t.Fatalf("manifest named attempt did not reach uninstall: status=%d, name=%s", rec.Code, u.seenServer)
	}
}
