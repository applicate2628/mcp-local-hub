package gui

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"mcp-local-hub/internal/api"
)

type cancellingOrphanBackend struct {
	fakeCleanupAPI
	phase func(context.Context, api.CleanupOpts) ([]api.OrphanProcess, error)
}

func (f cancellingOrphanBackend) CleanupOrphans(ctx context.Context, opts api.CleanupOpts) ([]api.OrphanProcess, error) {
	return f.phase(ctx, opts)
}

func TestOrphanPreviewHandlerForwardsOnlyPreviewCancellation(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		dry        bool
	}{
		{"summary", `{"summary_only":true,"apply":false}`, true},
		{"preview", `{"apply":false}`, true},
		{"apply", `{"apply":true}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			req := httptest.NewRequest(http.MethodPost, "/api/cleanup/orphans", strings.NewReader(tc.body)).WithContext(ctx)
			rec := httptest.NewRecorder()
			called := false
			s := &Server{cleanup: cancellingOrphanBackend{phase: func(got context.Context, opts api.CleanupOpts) ([]api.OrphanProcess, error) {
				called = true
				cancel()
				if opts.DryRun != tc.dry || (got.Err() == context.Canceled) != tc.dry {
					t.Errorf("dry=%t observed cancellation=%v; expected both to be %t", opts.DryRun, got.Err(), tc.dry)
				}
				if tc.dry {
					return []api.OrphanProcess{{PID: 321, Server: "fixture"}}, nil
				}
				return []api.OrphanProcess{}, nil
			}}}
			s.cleanupOrphansHandler(rec, req)
			if !called {
				t.Fatalf("handler never reached backend; status=%d", rec.Code)
			}
			if tc.dry {
				if rec.Body.Len() != 0 {
					t.Fatalf("canceled %s published a response: %s", tc.name, rec.Body.String())
				}
			} else if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"orphans":[]`) {
				t.Fatalf("manual apply response: %d %s", rec.Code, rec.Body.String())
			}
		})
	}
}
