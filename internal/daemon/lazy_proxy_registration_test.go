package daemon

import (
	"bytes"
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"mcp-local-hub/internal/api"
)

func TestLazyProxyRegistrationSuccessor(t *testing.T) {
	const backend = "mcp-language-server"

	readFile := func(t *testing.T, path string) []byte {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal("could not read registry file")
		}
		return data
	}

	stop := func(t *testing.T, p *LazyProxy) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := p.Stop(ctx); err != nil {
			t.Error("Stop returned an error")
		}
	}

	reserve := func(t *testing.T, p *LazyProxy) {
		t.Helper()
		ep, generation, err := p.ensureMaterialized(t.Context())
		if ep != nil {
			p.endBackendRequest()
		}
		if ep != nil || generation != 0 || !errors.Is(err, api.ErrLSPRuntimeStale) {
			t.Errorf("ensureMaterialized: endpoint=%T generation=%d err=%v, want stale registration refusal", ep, generation, err)
		}
	}

	for _, tc := range []struct {
		name        string
		disableCaps bool
		check       func(*testing.T, *LazyProxy)
	}{
		{"tools-call-timestamp", false, func(_ *testing.T, p *LazyProxy) {
			p.debounceWriteToolsCallTimestamp()
		}},
		{"is-starting", false, func(t *testing.T, p *LazyProxy) {
			starting, err := p.registryRowIsStarting()
			if starting || err != nil {
				t.Errorf("registryRowIsStarting: starting=%t, error present=%t; want false, false", starting, err != nil)
			}
		}},
		{"reserve-with-caps", false, reserve},
		{"reserve-without-caps", true, reserve},
		{"stop", false, stop},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, path := newTestProxy(t, backend, &fakeLifecycle{kind: backend})
			if tc.disableCaps {
				p.cfg.ColdStartConcurrency = 0
				p.cfg.MaterializedHardCap = 0
			}

			row := readEntry(t, path)
			row.LSPRegistrationID = "successor"
			row.Lifecycle = api.LifecycleStarting
			row.LastError = "owned-by-new"

			r := api.NewRegistry(path)
			if err := r.Load(); err != nil {
				t.Fatal("could not load seeded registry")
			}
			r.Put(row)
			if err := r.Save(); err != nil {
				t.Fatal("could not save successor row")
			}
			before := readFile(t, path)

			tc.check(t, p)

			if !bytes.Equal(before, readFile(t, path)) {
				t.Error("stale proxy changed the successor registry file")
			}
		})
	}

	t.Run("stop-does-not-resurrect-removed-row", func(t *testing.T) {
		p, path := newTestProxy(t, backend, &fakeLifecycle{kind: backend})
		if err := api.NewRegistry(path).Save(); err != nil {
			t.Fatal("could not replace seeded registry with an empty registry")
		}
		before := readFile(t, path)

		stop(t, p)

		if !bytes.Equal(before, readFile(t, path)) {
			t.Error("Stop changed the empty registry after the row was removed")
		}
	})
}
