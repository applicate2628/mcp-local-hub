//go:build windows

package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/api/lsp_routing"
	"mcp-local-hub/internal/config"
)

const (
	nativeProjectDemandAutomaticFile = "demand-check-automatic-join"
	nativeProjectAutomaticFailure    = "automatic-child-failure"
)

func nativeAutomaticChildFailurePhase(dir string) string {
	raw, err := os.ReadFile(filepath.Join(dir, nativeProjectAutomaticFailure))
	if err != nil {
		return ""
	}
	switch phase := string(raw); phase {
	case "open-first", "open-sibling", "join-first", "release-seed", "release-first",
		"refuse-first", "join-sibling", "release-sibling", "refuse-sibling", "release-operation", "refuse-cold-open":
		return phase
	default:
		return "unknown"
	}
}

func nativeAutomaticProjectLookup(registry *api.Registry, path string) automaticProjectLookup {
	resolver := lsp_routing.NewReadOnlyWorkspaceResolver(registry, path, []config.LanguageSpec{
		{Name: "go", Backend: "gopls-mcp", ProjectMarkers: []string{"go.mod"}},
	})
	return func(ctx context.Context, in api.ProjectDemandEnrollment) (api.WorkspaceEntry, error) {
		if in.Language != "go" {
			return api.WorkspaceEntry{}, errors.New("native automatic fixture requires Go")
		}
		root, selector, err := resolver.ResolveProjectDirectory(ctx, in.Directory)
		if err != nil {
			return api.WorkspaceEntry{}, err
		}
		if selector == "" || selector != in.Selector {
			return api.WorkspaceEntry{}, errors.New("native automatic fixture locator does not match its original selector")
		}
		row, err := resolver.ResolveProjectDemand(ctx, selector, in.Language)
		if err != nil {
			return api.WorkspaceEntry{}, err
		}
		if row == nil || row.WorkspacePath != root || row.ProjectSelector != selector || row.Language != in.Language {
			return api.WorkspaceEntry{}, errors.New("native automatic fixture registration does not match its trusted root")
		}
		return *row, nil
	}
}

func (f *nativeProjectDemandFixture) verifyNativeAutomaticProject(t *testing.T, ctx context.Context, dir string) {
	t.Helper()
	demand := &f.h.ctrl.projectDemand
	seed := demand.current(f.active)
	original, found := f.h.tracker.Get(f.active)
	if seed == nil || !found || original.CurrentPID == 0 {
		t.Fatal("standard consumer did not prepare an automatic-join generation")
	}
	check := func(consumers, operations int) {
		t.Helper()
		demand.mu.Lock()
		generation := demand.byTask[f.active]
		ready := generation == seed && generation.phase == projectDemandReady &&
			len(generation.consumers) == consumers && len(generation.operations) == operations
		dormant := demand.byTask[f.dormant] != nil
		demand.mu.Unlock()
		current, found := f.h.tracker.Get(f.active)
		if !ready || dormant || !found || current.CurrentPID != original.CurrentPID ||
			current.PIDGeneration != original.PIDGeneration || !current.StartedAt.Equal(original.StartedAt) ||
			f.h.spawnCalls.Load() != 1 || f.terminated.Load() != 0 {
			t.Fatalf("expected original ready generation with %d consumers and %d operations; ready=%t dormant=%t launches=%d terminations=%d",
				consumers, operations, ready, dormant, f.h.spawnCalls.Load(), f.terminated.Load())
		}
	}
	publishNativeProjectDemandPhase(t, dir, "release-consumer")
	awaitNativeProjectDemandPhase(t, ctx, dir, "automatic-opened")
	check(2, 1)
	publishNativeProjectDemandPhase(t, dir, "automatic-release-first")
	awaitNativeProjectDemandPhase(t, ctx, dir, "automatic-stale-refused")
	check(1, 1)
	publishNativeProjectDemandPhase(t, dir, "automatic-release-sibling")
	awaitNativeProjectDemandPhase(t, ctx, dir, "automatic-operation-held")
	check(0, 1)
	publishNativeProjectDemandPhase(t, dir, "automatic-release-operation")
}

func runNativeAutomaticProjectChild(t *testing.T, ctx context.Context, dir string, row api.WorkspaceEntry, releaseSeed func(context.Context) error) {
	t.Helper()
	phase := "open-first"
	defer func() {
		if t.Failed() {
			if err := os.WriteFile(filepath.Join(dir, nativeProjectAutomaticFailure), []byte(phase), 0o600); err != nil {
				t.Error("could not record the automatic child failure phase")
			}
		}
	}()
	in := api.ProjectDemandEnrollment{Directory: row.WorkspacePath, Selector: row.ProjectSelector, Language: row.Language}
	retain := func(release func(context.Context) error) {
		if release == nil {
			return
		}
		t.Cleanup(func() {
			cleanup, cancel := context.WithTimeout(context.Background(), api.SupervisorAggregateStatusTimeout)
			defer cancel()
			if err := release(cleanup); err != nil {
				t.Errorf("native automatic hold cleanup: %v", err)
			}
		})
	}
	open := func(expectedID string) (lsp_routing.AutomaticProjectTarget, func(context.Context) error) {
		t.Helper()
		target, release, err := routeAutomaticProject(ctx, in, expectedID)
		retain(release)
		if err != nil || release == nil || target.RegistrationID != row.LSPRegistrationID || target.Port != row.Port || target.JoinOperation == nil {
			t.Fatalf("automatic open did not return the seeded registration and operation join: %v", err)
		}
		return target, release
	}
	join := func(target lsp_routing.AutomaticProjectTarget) func(context.Context) error {
		t.Helper()
		release, err := target.JoinOperation(ctx)
		retain(release)
		if err != nil || release == nil {
			t.Fatalf("automatic operation did not join its consumer: %v", err)
		}
		return release
	}
	release := func(hold func(context.Context) error) {
		t.Helper()
		if err := hold(ctx); err != nil {
			t.Fatalf("release native automatic hold: %v", err)
		}
	}
	refused := func(hold func(context.Context) error, err error) {
		t.Helper()
		retain(hold)
		var refusal *api.IPCErr
		if hold != nil || !errors.As(err, &refusal) || refusal.Code != "PROJECT_DEMAND_UNAVAILABLE" {
			t.Fatalf("automatic hold request did not receive a Supervisor refusal: %v", err)
		}
	}
	first, releaseFirst := open("")
	phase = "open-sibling"
	sibling, releaseSibling := open(row.LSPRegistrationID)
	phase = "join-first"
	operation := join(first)
	phase = "release-seed"
	release(releaseSeed)
	publishNativeProjectDemandPhase(t, dir, "automatic-opened")
	awaitNativeProjectDemandPhase(t, ctx, dir, "automatic-release-first")
	phase = "release-first"
	release(releaseFirst)
	phase = "refuse-first"
	refused(first.JoinOperation(ctx))
	phase = "join-sibling"
	release(join(sibling))
	publishNativeProjectDemandPhase(t, dir, "automatic-stale-refused")
	awaitNativeProjectDemandPhase(t, ctx, dir, "automatic-release-sibling")
	phase = "release-sibling"
	release(releaseSibling)
	phase = "refuse-sibling"
	refused(sibling.JoinOperation(ctx))
	publishNativeProjectDemandPhase(t, dir, "automatic-operation-held")
	awaitNativeProjectDemandPhase(t, ctx, dir, "automatic-release-operation")
	phase = "release-operation"
	release(operation)
	phase = "refuse-cold-open"
	_, hold, err := routeAutomaticProject(ctx, in, row.LSPRegistrationID)
	refused(hold, err)
}
