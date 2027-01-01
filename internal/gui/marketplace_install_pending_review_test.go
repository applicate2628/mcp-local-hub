package gui

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mcp-local-hub/internal/api"
)

// Creation and name presence share real isolated manifest storage. Only the
// process-install side effect is substituted; it must consume that same file.
type pendingMarketplaceFixture struct {
	dir           string
	creates       int
	installs      int
	installErr    error
	releaseErr    error
	installedYAML []byte
}

func (f *pendingMarketplaceFixture) ManifestCreateWithHash(name, yaml string) (string, error) {
	if err := api.NewAPI().ManifestCreateIn(f.dir, name, yaml); err != nil {
		return "", err
	}
	f.creates++
	hash := api.ManifestHashContent([]byte(yaml))
	if f.releaseErr != nil {
		return hash, &api.ManifestCreatedError{Cause: f.releaseErr}
	}
	return hash, nil
}

func (f *pendingMarketplaceFixture) ServerExists(name string) (bool, error) {
	_, err := os.Stat(filepath.Join(f.dir, name, "manifest.yaml"))
	if os.IsNotExist(err) {
		return false, nil
	}
	return err == nil, err
}

func (f *pendingMarketplaceFixture) Install(_ context.Context, name, expectedHash string, _ int) (api.CommandSettlementV1, error) {
	f.installs++
	raw, err := os.ReadFile(filepath.Join(f.dir, name, "manifest.yaml"))
	if err != nil {
		return api.CommandSettlementV1{}, err
	}
	if expectedHash != "" && expectedHash != api.ManifestHashContent(raw) {
		return api.CommandSettlementV1{}, api.ErrManifestHashMismatch
	}
	if f.installErr != nil {
		return api.CommandSettlementV1{}, f.installErr
	}
	f.installedYAML = raw
	return api.CommandSettlementV1{CommitState: "settled"}, nil
}

func TestMarketplaceInstallPendingUsesExistingManifestContinuation(t *testing.T) {
	const canary = "C:\\private\\operator\\lease"
	for _, tc := range []struct {
		stage                    string
		status                   int
		releaseErr, errorInstall error
	}{
		{"manifest_release", http.StatusInternalServerError, fmt.Errorf("%s: %w", canary, &api.LeaseFailure{FailureID: "E_ADOPT_LEASE_BUSY", Retryable: true}), nil},
		{"install", http.StatusInternalServerError, nil, fmt.Errorf("%s", canary)},
		{"install", http.StatusConflict, nil, fmt.Errorf("%s: %w", canary, &api.LeaseFailure{FailureID: "E_ADOPT_LEASE_BUSY", Retryable: true})},
	} {
		t.Run(tc.stage+http.StatusText(tc.status), func(t *testing.T) {
			const name = "pending-review-fixture"
			fixture := &pendingMarketplaceFixture{dir: t.TempDir(), installErr: tc.errorInstall, releaseErr: tc.releaseErr}
			s := newMarketplaceInstallTestServer(&fakeMarketplaceEntryLoader{entry: stdioEntry(name), found: true}, &fakeGlobalPortPicker{port: 9207}, &fakeServerNamePresence{}, &fakeDirectClientWriter{}, &fakeManifestCreator{}, &fakeInstaller{})
			s.manifestCreator, s.marketplaceNamePresence, s.installer = fixture, fixture, fixture
			registerInstallRoutes(s)
			previous := installShadowWarnFn
			installShadowWarnFn = func(string) string { return "" }
			t.Cleanup(func() { installShadowWarnFn = previous })

			rec := postInstall(t, s, `{"id":"`+name+`","mode":"hub"}`, "same-origin")
			if rec.Code != tc.status {
				t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
			}
			var body map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if body["code"] != "MANIFEST_CREATED_INSTALL_PENDING" || body["retryable"] != false || body["name"] != name || body["stage"] != tc.stage || (tc.status == http.StatusConflict && body["failure_id"] != "E_ADOPT_LEASE_BUSY") {
				t.Errorf("post-create refusal advertises wrong recovery: %s", rec.Body.String())
			}
			message, _ := body["error"].(string)
			if !strings.Contains(message, "Servers") || !strings.Contains(message, "Install") || !strings.Contains(message, name) {
				t.Errorf("missing existing-server recovery action: %q", message)
			}
			if strings.Contains(rec.Body.String(), canary) || body["suggested_name"] != nil {
				t.Errorf("response leaked backend details or suggests duplicate creation: %s", rec.Body.String())
			}
			path := filepath.Join(fixture.dir, name, "manifest.yaml")
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if exists, err := fixture.ServerExists(name); err != nil || !exists {
				t.Fatalf("created manifest not visible: exists=%v err=%v", exists, err)
			}

			// The recovery action is install-existing, not a second marketplace create.
			fixture.installErr = nil
			req := httptest.NewRequest(http.MethodPost, "/api/install?name="+name, nil)
			req.Header.Set("Sec-Fetch-Site", "same-origin")
			continued := httptest.NewRecorder()
			s.mux.ServeHTTP(continued, req)
			if continued.Code != http.StatusNoContent {
				t.Fatalf("existing install status=%d body=%s", continued.Code, continued.Body.String())
			}
			after, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(before, after) || !bytes.Equal(before, fixture.installedYAML) {
				t.Fatalf("continuation changed or replaced the created manifest: %v", err)
			}
			wantInstalls := 2
			if tc.releaseErr != nil {
				wantInstalls = 1
			}
			entries, err := os.ReadDir(fixture.dir)
			if err != nil || len(entries) != 1 || entries[0].Name() != name || fixture.creates != 1 || fixture.installs != wantInstalls {
				t.Fatalf("continuation duplicated work: entries=%v creates=%d installs=%d err=%v", entries, fixture.creates, fixture.installs, err)
			}
		})
	}
}
