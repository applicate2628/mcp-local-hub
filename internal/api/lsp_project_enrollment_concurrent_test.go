package api

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"testing/synctest"
)

func TestEnrollProjectDemandConcurrentJoinAndIndependentProgress(t *testing.T) {
	h := newRegisterHarness(t)
	defer h.restore()
	base := t.TempDir()
	rootA := projectBindingFixtureDir(t, filepath.Join(base, "a"))
	rootB := projectBindingFixtureDir(t, filepath.Join(base, "b"))
	selectorA := projectBindingFixtureSelector(t, rootA)
	selectorB := projectBindingFixtureSelector(t, rootB)
	for _, root := range []string{rootA, rootB} {
		if err := BlessDefaultTrustedRoot(root); err != nil {
			t.Fatal(err)
		}
	}

	synctest.Test(t, func(t *testing.T) {
		type enrollmentResult struct {
			activation WorkspaceEntry
			releases   int
			err        error
		}
		start := func(root, selector string, pause func(context.Context, WorkspaceEntry) error) <-chan enrollmentResult {
			done := make(chan enrollmentResult, 1)
			go func() {
				var result enrollmentResult
				owner := ProjectEnrollmentOwner{
					Executable: testCanonicalMcphubPathOverride,
					Verify:     func(context.Context) error { return nil },
					Activate: func(ctx context.Context, row WorkspaceEntry, descriptor SupervisorDaemon, lookup func(context.Context) (WorkspaceEntry, error)) (func(context.Context) error, error) {
						result.activation = row
						projected, err := lookup(ctx)
						if err != nil {
							return nil, err
						}
						if projected.ProjectSelector != selector || projected.LSPRegistrationID != row.LSPRegistrationID || projected.Port != row.Port || !MatchProjectDemandBinding(projected, descriptor) {
							return nil, fmt.Errorf("activation saw a different binding: row=%+v projected=%+v", row, projected)
						}
						if pause != nil {
							if err := pause(ctx, row); err != nil {
								return nil, err
							}
						}
						return func(context.Context) error {
							result.releases++
							return nil
						}, nil
					},
				}
				release, err := enrollProjectDemandFixture(t.Context(), root, selector, "go", owner)
				if release != nil {
					err = errors.Join(err, release(t.Context()))
				}
				result.err = err
				done <- result
			}()
			return done
		}
		checkResult := func(name string, result enrollmentResult) WorkspaceEntry {
			t.Helper()
			if result.err != nil || result.releases != 1 {
				t.Fatalf("%s enrollment: releases=%d err=%v", name, result.releases, result.err)
			}
			return result.activation
		}
		checkRow := func(name string, got, draft WorkspaceEntry, selector string) {
			t.Helper()
			if got.ProjectSelector != selector || got.LSPRegistrationID != draft.LSPRegistrationID || got.Port != draft.Port {
				t.Fatalf("%s: row=%+v, want selector=%q id=%q port=%d", name, got, selector, draft.LSPRegistrationID, draft.Port)
			}
		}

		firstActivated := make(chan WorkspaceEntry, 1)
		firstReady := make(chan struct{})
		resumeFirst := sync.OnceFunc(func() { close(firstReady) })
		defer resumeFirst()
		first := start(rootA, selectorA, func(ctx context.Context, row WorkspaceEntry) error {
			firstActivated <- row
			select {
			case <-firstReady:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
		var draftA WorkspaceEntry
		select {
		case draftA = <-firstActivated:
		case early := <-first:
			t.Fatalf("first enrollment returned before activation: %v", early.err)
		}
		if draftA.ProjectSelector != "" || draftA.LSPRegistrationID == "" || draftA.Port <= 0 {
			t.Fatalf("first enrollment did not receive a draft: %+v", draftA)
		}

		second := start(rootA, selectorA, nil)
		// Let the contender run until it blocks while the first call still owns A.
		synctest.Wait()
		select {
		case early := <-second:
			t.Fatalf("second enrollment returned while the first A activation was pending: %+v", early)
		default:
		}

		independent := start(rootB, selectorB, nil)
		synctest.Wait()
		var draftB WorkspaceEntry
		select {
		case result := <-independent:
			draftB = checkResult("independent B", result)
		default:
			t.Fatal("independent B enrollment is blocked by pending A activation")
		}
		if draftB.ProjectSelector != "" || draftB.LSPRegistrationID == "" || draftB.LSPRegistrationID == draftA.LSPRegistrationID || draftB.Port <= 0 || draftB.Port == draftA.Port {
			t.Fatalf("independent B did not receive a distinct draft: %+v", draftB)
		}
		checkRow("A remains provisional", demandEnrollmentTestRow(t, h.regPath, rootA), draftA, "")
		checkRow("B published while A was pending", demandEnrollmentTestRow(t, h.regPath, rootB), draftB, selectorB)

		resumeFirst()
		checkResult("first A", <-first)
		checkRow("second A joined the first registration", checkResult("second A", <-second), draftA, selectorA)
		checkRow("committed A", demandEnrollmentTestRow(t, h.regPath, rootA), draftA, selectorA)
		checkRow("committed B", demandEnrollmentTestRow(t, h.regPath, rootB), draftB, selectorB)
		reg := NewRegistry(h.regPath)
		if err := reg.Load(); err != nil {
			t.Fatal(err)
		}
		if len(reg.Workspaces) != 2 {
			t.Fatalf("one registration per project required, found %d rows", len(reg.Workspaces))
		}
	})
}
