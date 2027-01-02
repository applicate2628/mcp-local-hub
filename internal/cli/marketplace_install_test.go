package cli

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mcp-local-hub/internal/api"
	appinstall "mcp-local-hub/internal/app/install"
)

func TestMarketplaceTrailInstallRegistration(t *testing.T) {
	root := NewRootCmd()
	for _, name := range []string{"search", "show", "generate", "refresh", "install"} {
		command, _, err := root.Find([]string{"marketplace", name})
		if err != nil || command.Name() != name {
			t.Fatalf("marketplace %s unavailable (command %v, error %v)", name, command, err)
		}
	}
	root.SetArgs([]string{"marketplace", "install", "--help"})
	var help bytes.Buffer
	root.SetOut(&help)
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(help.String(), "--project-root") || !strings.Contains(help.String(), "--connected-projects") || !strings.Contains(help.String(), "--action-timeout") {
		t.Fatalf("missing install usage in help: %q", help.String())
	}
}

func TestMarketplaceTrailInstallRejectsBeforeOpeningOwner(t *testing.T) {
	root := t.TempDir()
	for _, tc := range []struct {
		name string
		args []string
		want string
		code error
	}{
		{"missing provider", []string{}, "accepts 1 arg", nil},
		{"unlisted provider", []string{"graphify", "--project-root", root}, "only supports trail", nil},
		{"direct mode", []string{"trail", "--project-root", root, "--mode", "direct"}, "unknown flag", nil},
		{"registry override", []string{"trail", "--project-root", root, "--registry", "fixture"}, "unknown flag", nil},
		{"missing root", []string{"trail", "--action-timeout", "1m"}, "--project-root must specify an absolute project path", nil},
		{"disabled connected selector", []string{"trail", "--connected-projects=false", "--action-timeout", "1m"}, "--project-root must specify an absolute project path", nil},
		{"conflicting selectors", []string{"trail", "--connected-projects", "--project-root", root}, "mutually exclusive", nil},
		{"relative root", []string{"trail", "--project-root", "relative"}, "--project-root must specify an absolute project path", nil},
		{"missing budget", []string{"trail", "--project-root", root}, "mcphub marketplace install trail --project-root <absolute-path> --action-timeout 5m", api.ErrCodexSharedStdioActionBudgetRequired},
		{"connected selector missing budget", []string{"trail", "--connected-projects"}, "mcphub marketplace install trail --connected-projects --action-timeout 5m", api.ErrCodexSharedStdioActionBudgetRequired},
		{"invalid budget", []string{"trail", "--project-root", root, "--action-timeout=0s"}, "action timeout must be a positive Go duration", api.ErrCodexSharedStdioActionBudgetInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			command := newMarketplaceInstallCmd(func() *api.API {
				t.Fatal("invalid install attempt opened the API lifetime")
				return nil
			})
			var output bytes.Buffer
			command.SetOut(&output)
			command.SetErr(&output)
			command.SilenceErrors = true
			command.SilenceUsage = true
			command.SetArgs(tc.args)
			err := command.Execute()
			if err == nil || !strings.Contains(err.Error(), tc.want) || (tc.code != nil && !errors.Is(err, tc.code)) {
				t.Fatalf("error = %v, want %q (cause %v)", err, tc.want, tc.code)
			}
			if output.Len() != 0 {
				t.Fatalf("refusal wrote output: %q", output.String())
			}
		})
	}
}

func TestMarketplaceTrailInstallUsesAPIWithParentBudget(t *testing.T) {
	root := t.TempDir()
	t.Setenv("MCPHUB_MANIFEST_DIR_OVERRIDE", t.TempDir())
	for _, tc := range []struct {
		name, project string
		canceled      bool
		want          api.MarketplaceInstallFailure
	}{
		{"selected project", root, false, api.MarketplaceUnavailable},
		{"missing directory", filepath.Join(root, "missing"), false, ""},
		{"canceled parent", root, true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			if tc.canceled {
				cancel()
			}
			calls := 0
			command := newMarketplaceInstallCmd(func() *api.API {
				calls++
				return api.NewAPIWithSerenaAndProjectServicePreparation(nil, newProjectServiceLaunchPreparationReader())
			})
			command.SetArgs([]string{"trail", "--project-root", tc.project})
			command.SilenceErrors = true
			command.SilenceUsage = true
			err := command.ExecuteContext(ctx)
			if tc.canceled {
				if calls != 0 || !errors.Is(err, context.Canceled) {
					t.Fatalf("canceled invocation opened %d owners and returned %v", calls, err)
				}
				return
			}
			if tc.want == "" {
				if calls != 1 || err == nil || !strings.Contains(err.Error(), "Trail setup could not be verified") || strings.Contains(err.Error(), root) {
					t.Fatalf("missing directory opened %d owners and returned %v", calls, err)
				}
				return
			}
			var failure *api.MarketplaceInstallError
			if calls != 1 || !errors.As(err, &failure) || failure.Kind != tc.want {
				t.Fatalf("opened %d owners and returned %v, want API failure %s", calls, err, tc.want)
			}
		})
	}
}

func TestMarketplaceTrailConnectedOutput(t *testing.T) {
	for _, tc := range []struct {
		name     string
		project  appinstall.MarketplaceProjectResult
		guidance string
		cause    error
		want     string
	}{
		{
			name:    "configured",
			project: appinstall.MarketplaceProjectResult{ProjectID: "project", Status: "configured", WiringVerified: true, HookRegistrationVerified: true},
			want:    "wiring_verified=true hook_registration_verified=true dispatch_observed=false status=configured",
		},
		{
			name:     "trust pending",
			project:  appinstall.MarketplaceProjectResult{ProjectID: "project", Status: "trust_pending", WiringVerified: true},
			guidance: "Review the Trail registrations in /hooks.",
			cause:    appinstall.ErrTrailCodexHookTrustPending,
			want:     "wiring_verified=true hook_registration_verified=false dispatch_observed=false status=trust_pending",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var output bytes.Buffer
			err := writeMarketplaceConnectedProjects(&output, &appinstall.MarketplaceConnectedProjectsResult{
				DiscoveryComplete: true, Projects: []appinstall.MarketplaceProjectResult{tc.project}, Guidance: tc.guidance,
			}, tc.cause)
			if !errors.Is(err, tc.cause) || !strings.Contains(output.String(), tc.want) || !strings.Contains(output.String(), tc.guidance) {
				t.Fatalf("output = %q, error = %v", output.String(), err)
			}
		})
	}
}

func TestMarketplaceTrailInstallPendingIsFailure(t *testing.T) {
	private := errors.New("private fixture diagnostic")
	for _, stage := range []string{"project_provider_package", "project_native_wiring", "project_service", "project_http"} {
		t.Run(stage, func(t *testing.T) {
			result := api.MarketplaceInstallResult{PendingStage: stage}
			for _, cause := range []error{nil, private} {
				err := marketplaceTrailInstallOutcome(result, cause)
				if err == nil || !strings.Contains(err.Error(), stage) || strings.Contains(err.Error(), private.Error()) {
					t.Fatalf("pending stage %s returned %v", stage, err)
				}
				if cause != nil && !errors.Is(err, cause) {
					t.Fatalf("pending stage %s lost underlying cause", stage)
				}
			}
		})
	}
}
