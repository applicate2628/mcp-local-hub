package daemon

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"mcp-local-hub/internal/api"
)

type failedGatedReapLifecycle struct{ *gatedStopLifecycle }

func (f failedGatedReapLifecycle) Stop() error {
	_ = f.gatedStopLifecycle.Stop()
	return errors.New("fixture stop failed")
}

func TestLazyProxyTerminalReapFailureRespectsCurrentGeneration(t *testing.T) {
	for _, mode := range []string{"idle", "probation", "send"} {
		for _, closed := range []bool{false, true} {
			label := mode + "/current"
			if closed {
				label = mode + "/closed"
			}
			t.Run(label, func(t *testing.T) {
				pth := filepath.Join(t.TempDir(), "registry.yaml")
				reg := api.NewRegistry(pth)
				reg.Put(api.WorkspaceEntry{WorkspaceKey: "abcd1234", WorkspacePath: "D:/test/ws", Language: "python", Lifecycle: api.LifecycleActive})
				if err := reg.Save(); err != nil {
					t.Fatal(err)
				}
				f := failedGatedReapLifecycle{&gatedStopLifecycle{stopEntered: make(chan struct{}), releaseStop: make(chan struct{})}}
				var releaseOnce sync.Once
				release := func() { releaseOnce.Do(func() { close(f.releaseStop) }) }
				defer release()
				p := NewLazyProxy(LazyProxyConfig{WorkspaceKey: "abcd1234", WorkspacePath: "D:/test/ws", Language: "python", BackendKind: "mcp-language-server", Lifecycle: f, RegistryPath: pth, IdleBackendTTL: time.Second, ColdStartMaxProbation: time.Second})
				stopProxyOnCleanup(t, p)
				now := time.Now().UTC()
				p.mu.Lock()
				p.endpoint = &fakeEndpoint{parent: &fakeLifecycle{kind: "mcp-language-server"}}
				p.endpointGeneration = 1
				p.warmed = mode != "probation"
				p.endpointPublishedAt = now.Add(-time.Hour)
				p.lastBackendActivity = now.Add(-time.Hour)
				p.mu.Unlock()
				done := make(chan struct{})
				go func() {
					defer close(done)
					switch mode {
					case "idle":
						p.reapIdleBackend(now)
					case "probation":
						p.reapWedgedProbation(now)
					case "send":
						p.onSendFailure(1, errors.New("fixture send failed"))
					}
				}()
				select {
				case <-f.stopEntered:
				case <-time.After(2 * time.Second):
					t.Fatal("owned stop not reached")
				}
				if closed {
					ctx, cancel := context.WithCancel(t.Context())
					cancel() // model a caller whose bounded shutdown has already expired
					_ = p.Stop(ctx)
					if err := reg.PutLifecycle("abcd1234", "python", api.LifecycleStarting, ""); err != nil {
						t.Fatal(err)
					}
				}
				release()
				select {
				case <-done:
				case <-time.After(2 * time.Second):
					t.Fatal("owned reap did not finish")
				}
				p.mu.Lock()
				reaping := p.reaping
				p.mu.Unlock()
				if reaping {
					t.Fatal("terminal owner retained its reap reservation")
				}
				e := readEntry(t, pth)
				if closed {
					if e.Lifecycle != api.LifecycleStarting || e.LastError != "" {
						t.Fatalf("superseded reap wrote lifecycle=%s last_error=%s", e.Lifecycle, e.LastError)
					}
					return
				}
				want := map[string]string{"idle": "fixture stop failed", "probation": "never served", "send": "fixture send failed"}[mode]
				if e.Lifecycle != api.LifecycleFailed || !strings.Contains(e.LastError, want) || mode == "send" && !strings.Contains(e.LastError, "fixture stop failed") {
					t.Fatalf("current reap did not preserve failure: lifecycle=%s last_error=%s", e.Lifecycle, e.LastError)
				}
			})
		}
	}
}
