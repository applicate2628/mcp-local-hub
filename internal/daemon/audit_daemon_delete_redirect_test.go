package daemon

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestAuditHTTPHostDeleteDoesNotFollowProviderRedirect(t *testing.T) {
	const locationMarker = "inert-delete-location"
	for _, test := range []struct {
		name, location string
		code           int
		wantDiagnostic string
	}{
		{"302", "/" + locationMarker, http.StatusFound, "warn: upstream DELETE not confirmed: HTTP status 302"},
		{"307", "/" + locationMarker, http.StatusTemporaryRedirect, "warn: upstream DELETE not confirmed: HTTP status 307"},
		{"malformed Location", "http://[" + locationMarker, http.StatusTemporaryRedirect, "warn: upstream DELETE: request failed"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var diagnostics bytes.Buffer
			restore := SetDaemonDiagWriterForTest(&diagnostics)
			defer restore()
			var attempted, other atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/mcp" {
					attempted.Add(1)
					w.Header().Set("Location", test.location)
					w.WriteHeader(test.code)
					return
				}
				other.Add(1)
				w.WriteHeader(http.StatusNoContent)
			}))
			defer upstream.Close()
			h := newHTTPHostAgainstURL(upstream.URL+"/mcp", upstream.Client())
			req := httptest.NewRequest(http.MethodDelete, "http://localhost/mcp", nil)
			req.Header.Set("Mcp-Session-Id", "fixture-sid")
			response := httptest.NewRecorder()
			h.HTTPHandler().ServeHTTP(response, req)
			if response.Code != http.StatusNoContent || attempted.Load() != 1 || other.Load() != 0 {
				t.Fatalf("bridge repeated DELETE or changed its acknowledgement: status=%d upstream=%d redirected=%d", response.Code, attempted.Load(), other.Load())
			}
			wantDiagnostic := test.wantDiagnostic + " (local DELETE response remains 204)\n"
			if got := diagnostics.String(); got != wantDiagnostic {
				t.Fatalf("DELETE diagnostic = %q, want %q", got, wantDiagnostic)
			}
			if strings.Contains(response.Body.String(), locationMarker) {
				t.Fatalf("bridge response exposed the provider Location: %q", response.Body.String())
			}
		})
	}
}
