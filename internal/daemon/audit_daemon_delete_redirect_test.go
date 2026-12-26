package daemon

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestAuditHTTPHostDeleteDoesNotFollowProviderRedirect(t *testing.T) {
	for _, code := range []int{http.StatusFound, http.StatusTemporaryRedirect} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			var attempted, other atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/mcp" {
					attempted.Add(1)
					w.Header().Set("Location", "/not-the-session-endpoint")
					w.WriteHeader(code)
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
		})
	}
}
