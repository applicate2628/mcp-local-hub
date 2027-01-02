package install

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"mcp-local-hub/internal/api"
)

func TestMarketplaceConnectedProjectsSettlesIndependentRoots(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	base := t.TempDir()
	first := filepath.Join(base, "private-failed")
	drifted := filepath.Join(base, "private-drifted")
	disconnected := filepath.Join(base, "private-disconnected")
	unowned := filepath.Join(base, "private-no-writer")
	untrusted := filepath.Join(base, "private-trust-required")
	last := filepath.Join(base, "private-verified")
	incompleteDiscovery := errors.New("private-discovery-error")
	connectionLost := errors.New("private-connection-lost")
	pin := ProviderUpdatePackage{
		Installation: "selected-installation", Current: ProviderUpdateRelease{Source: "selected-source", Version: "1.2.3"},
		Target: ProviderUpdateRelease{Source: "selected-source", Version: "1.2.3"}, Qualified: true, Settled: true,
	}
	var bound, observed, prepared, hooksVerified []string
	var preparedLast bool
	assertContext := func(got context.Context) {
		t.Helper()
		if got != ctx {
			t.Fatal("project wiring received a different action context")
		}
	}
	ops := connectedTrailOperations{
		discover: func(got context.Context) ([]string, error) {
			assertContext(got)
			return []string{first, drifted, disconnected, first, unowned, untrusted, last}, incompleteDiscovery
		},
		verify: func(got context.Context, root string) error {
			assertContext(got)
			if root == disconnected {
				return connectionLost
			}
			return nil
		},
		owner: func(got context.Context, root string) (ProviderUpdateOwner, ProviderUpdatePackage, error) {
			assertContext(got)
			bound = append(bound, root)
			observedPin := pin
			if root == drifted {
				// A comparison of only Installation and Target would admit this drift.
				observedPin.Exclusive = true
			}
			return ProviderUpdateOwner{
				componentProjectRoot: root,
				RequiredComponents:   []string{TrailProjectWiringComponent},
				ObservePackage: func(got context.Context) (ProviderUpdatePackage, error) {
					assertContext(got)
					observed = append(observed, root)
					return observedPin, nil
				},
				VerifyComponent: func(got context.Context, installation string, release ProviderUpdateRelease, component string) (ProviderUpdateComponentState, error) {
					assertContext(got)
					if installation != pin.Installation || release != pin.Target || component != TrailProjectWiringComponent {
						t.Fatal("component gate received an unqualified pin")
					}
					if root == untrusted || (root == last && preparedLast) {
						return ProviderUpdateComponentVerified, nil
					}
					return ProviderUpdateComponentMissing, nil
				},
				PrepareComponent: func(got context.Context, _ string, _ ProviderUpdateRelease, _ string) error {
					assertContext(got)
					prepared = append(prepared, root)
					if root == first {
						return ErrTrailProjectWiringPending
					}
					if root == unowned {
						return errTrailProjectWriterUnverified
					}
					preparedLast = true
					return nil
				},
				verifyConnectedHooks: func(got context.Context) error {
					assertContext(got)
					hooksVerified = append(hooksVerified, root)
					if root == untrusted {
						return ErrTrailCodexHookTrustPending
					}
					if root != last || !preparedLast {
						t.Fatal("native registration was queried before project wiring settled")
					}
					return nil
				},
			}, observedPin, nil
		},
	}
	report, err := settleMarketplaceTrailSelection(ctx, "", ops)
	for _, cause := range []error{incompleteDiscovery, ErrTrailProjectWiringPending, ErrProviderUpdateStale, connectionLost, errTrailProjectWriterUnverified, ErrTrailCodexHookTrustPending} {
		if !errors.Is(err, cause) {
			t.Fatalf("connected setup lost a disposition cause %v: %v", cause, err)
		}
	}
	want := []MarketplaceProjectResult{
		{ProjectID: api.WorkspaceKey(first), Status: "wiring_pending"},
		{ProjectID: api.WorkspaceKey(drifted), Status: "package_unverified"},
		{ProjectID: api.WorkspaceKey(disconnected), Status: "connection_unverified"},
		{ProjectID: api.WorkspaceKey(unowned), Status: "wiring_unverified"},
		{ProjectID: api.WorkspaceKey(untrusted), Status: "trust_pending", WiringVerified: true},
		{ProjectID: api.WorkspaceKey(last), Status: "configured", WiringVerified: true, HookRegistrationVerified: true},
	}
	if report.DiscoveryComplete || !reflect.DeepEqual(report.Projects, want) {
		t.Fatalf("report = %+v, want partial report with %+v", report, want)
	}
	if !reflect.DeepEqual(bound, []string{first, drifted, unowned, untrusted, last}) || !reflect.DeepEqual(prepared, []string{first, unowned, last}) {
		t.Fatalf("owner bindings %v, preparation attempts %v", bound, prepared)
	}
	if !reflect.DeepEqual(hooksVerified, []string{untrusted, last}) {
		t.Fatalf("native hook registration reads %v, want reads for both projects with verified wiring", hooksVerified)
	}
	for _, root := range observed {
		if root == drifted || root == disconnected {
			t.Fatalf("observed excluded package for %q", root)
		}
	}
	if !strings.Contains(report.Guidance, "Review and trust") || !strings.Contains(report.Guidance, "exact write targets and exclusive access") {
		t.Fatalf("combined guidance = %q, want both hook trust and writer guidance", report.Guidance)
	}
	encoded, marshalErr := json.Marshal(report)
	if marshalErr != nil || strings.Contains(string(encoded)+err.Error(), "private-") {
		t.Fatalf("connected Marketplace returned unsanitized output %s, %v, %v", encoded, err, marshalErr)
	}
}

func TestMarketplaceConnectedProjectRequiresNativeRegistration(t *testing.T) {
	root := t.TempDir()
	root, err := api.CanonicalWorkspacePath(root)
	if err != nil {
		t.Fatal(err)
	}
	pin := ProviderUpdatePackage{Installation: "qualified", Target: ProviderUpdateRelease{Source: "installed", Version: "1.2.3"}, Qualified: true, Settled: true}
	pin.Current = pin.Target
	private := errors.New("private registration path")
	for _, tc := range []struct {
		name, status string
		verifierErr  error
		wantErr      error
		noVerifier   bool
		cancel       bool
	}{
		{name: "trusted registration", status: "configured"},
		{name: "interactive trust required", status: "trust_pending", verifierErr: ErrTrailCodexHookTrustPending, wantErr: ErrTrailCodexHookTrustPending},
		{name: "missing owner", status: "hooks_unverified", noVerifier: true, wantErr: ErrTrailCodexHookUnverified},
		{name: "incomplete native proof", status: "hooks_unverified", verifierErr: private, wantErr: private},
		{name: "cancelled during inventory", status: "hooks_unverified", cancel: true, wantErr: context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			var nativeReads int
			ops := connectedTrailOperations{
				verify: func(context.Context, string) error { return nil },
				owner: func(context.Context, string) (ProviderUpdateOwner, ProviderUpdatePackage, error) {
					owner := ProviderUpdateOwner{
						componentProjectRoot: root,
						RequiredComponents:   []string{TrailProjectWiringComponent},
						ObservePackage: func(context.Context) (ProviderUpdatePackage, error) {
							return pin, nil
						},
						VerifyComponent: func(context.Context, string, ProviderUpdateRelease, string) (ProviderUpdateComponentState, error) {
							return ProviderUpdateComponentVerified, nil
						},
					}
					if !tc.noVerifier {
						owner.verifyConnectedHooks = func(received context.Context) error {
							nativeReads++
							if received != ctx {
								t.Fatal("hook registration did not inherit the action deadline")
							}
							if tc.cancel {
								cancel()
							}
							return tc.verifierErr
						}
					}
					return owner, pin, nil
				},
			}
			report, err := settleMarketplaceTrailSelection(ctx, root, ops)
			configured := tc.wantErr == nil
			want := MarketplaceProjectResult{ProjectID: api.WorkspaceKey(root), Status: tc.status, WiringVerified: true, HookRegistrationVerified: configured}
			if !errors.Is(err, tc.wantErr) || report == nil || len(report.Projects) != 1 || report.Projects[0] != want {
				t.Fatalf("report = %+v, error = %v, want project %+v and error %v", report, err, want, tc.wantErr)
			}
			if (report.Guidance != "") != (tc.status == "trust_pending") || nativeReads > 1 || (nativeReads == 0) != tc.noVerifier {
				t.Fatalf("guidance = %q, native reads = %d", report.Guidance, nativeReads)
			}
		})
	}
}

func TestMarketplaceExplicitTrailSelectionRejectsInvalidActionContextBeforeLookup(t *testing.T) {
	for _, ctx := range []context.Context{context.Background(), nil} {
		_, report, err := MarketplaceWithProjectSelection(ctx, nil, api.MarketplaceInstallRequest{
			ID: "trail", Mode: "hub", ProjectSourceRoot: t.TempDir(),
		}, api.MarketplaceInstallHooks{}, false)
		var failure *api.MarketplaceInstallError
		if report != nil || !errors.Is(err, api.ErrCodexSharedStdioActionBudgetRequired) || !errors.As(err, &failure) || failure.Kind != api.MarketplaceInvalid {
			t.Fatalf("invalid action context returned report %+v and error %v", report, err)
		}
	}
}

func TestMarketplaceConnectedProjectsDoesNotExtendActionOrSelection(t *testing.T) {
	root := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	checks := 0
	ops := connectedTrailOperations{
		discover: func(context.Context) ([]string, error) {
			t.Fatal("explicit project selection widened into discovery")
			return nil, nil
		},
		verify: func(got context.Context, project string) error {
			if got != ctx {
				t.Fatal("project verification received a different action context")
			}
			if canonical, err := api.CanonicalWorkspacePath(root); err != nil || project != canonical {
				t.Fatalf("checked %q, want selected root %q (%v)", project, canonical, err)
			}
			checks++
			if checks == 2 {
				return context.DeadlineExceeded
			}
			return nil
		},
		owner: func(context.Context, string) (ProviderUpdateOwner, ProviderUpdatePackage, error) {
			t.Fatal("project setup acquired an owner after connection recheck failed")
			return ProviderUpdateOwner{}, ProviderUpdatePackage{}, nil
		},
	}
	report, err := settleMarketplaceTrailSelection(ctx, root, ops)
	if !errors.Is(err, context.DeadlineExceeded) || report == nil || !report.DiscoveryComplete || len(report.Projects) != 1 || report.Projects[0].Status != "connection_unverified" {
		t.Fatalf("selected connected root returned report %+v and error %v", report, err)
	}
}

func TestMarketplaceExplicitTrailSelectionOnlyFallsBackOnConfirmedAbsence(t *testing.T) {
	root := t.TempDir()
	unreadable := errors.New("private-project route could not be read")
	for _, tc := range []struct {
		name       string
		selected   string
		verifyErr  error
		cancel     bool
		wantVerify bool
		wantCause  error
	}{
		{name: "confirmed absence", selected: root, verifyErr: api.ErrNoConnectedTrailProject, wantVerify: true},
		{name: "unreadable route", selected: root, verifyErr: unreadable, wantVerify: true, wantCause: unreadable},
		{name: "mixed evidence", selected: root, verifyErr: errors.Join(api.ErrNoConnectedTrailProject, unreadable), wantVerify: true, wantCause: unreadable},
		{name: "invalid path", selected: filepath.Join(root, "missing")},
		{name: "cancelled before lookup", selected: root, cancel: true, wantCause: context.Canceled},
		{name: "cancelled during absence lookup", selected: root, verifyErr: api.ErrNoConnectedTrailProject, cancel: true, wantVerify: true, wantCause: context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.cancel && !tc.wantVerify {
				cancel()
			}
			verified := false
			report, err := settleMarketplaceTrailSelection(ctx, tc.selected, connectedTrailOperations{
				discover: func(context.Context) ([]string, error) {
					t.Fatal("explicit project selection widened into discovery")
					return nil, nil
				},
				verify: func(context.Context, string) error {
					verified = true
					if tc.cancel {
						cancel()
					}
					return tc.verifyErr
				},
				owner: func(context.Context, string) (ProviderUpdateOwner, ProviderUpdatePackage, error) {
					t.Fatal("unverified project selection acquired a wiring owner")
					return ProviderUpdateOwner{}, ProviderUpdatePackage{}, nil
				},
			})
			if verified != tc.wantVerify {
				t.Fatalf("verification ran = %t, want %t", verified, tc.wantVerify)
			}
			if tc.name == "confirmed absence" {
				if report != nil || err != nil {
					t.Fatalf("confirmed absence returned report %+v, error %v", report, err)
				}
				return
			}
			if report == nil || report.DiscoveryComplete || err == nil || tc.wantCause != nil && !errors.Is(err, tc.wantCause) {
				t.Fatalf("unverified selection returned report %+v, error %v", report, err)
			}
			if strings.Contains(err.Error(), "private-project") || strings.Contains(err.Error(), root) {
				t.Fatalf("selection returned an unsanitized error: %v", err)
			}
		})
	}
}

func TestMarketplaceConnectedProjectsEmptySelectionDoesNotOpenProjectOwner(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	report, err := settleMarketplaceTrailSelection(ctx, "", connectedTrailOperations{
		discover: func(context.Context) ([]string, error) { return nil, nil },
	})
	if err != nil || report == nil || !report.DiscoveryComplete || report.Projects == nil || len(report.Projects) != 0 {
		t.Fatalf("empty cohort report = %+v, error %v", report, err)
	}
}
