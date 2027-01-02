package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/spf13/cobra"

	"mcp-local-hub/internal/api"
	appinstall "mcp-local-hub/internal/app/install"
)

func newMarketplaceInstallCmd(newAPI func() *api.API) *cobra.Command {
	var projectRoot, timeout string
	var connectedProjects bool
	cmd := &cobra.Command{
		Use:   "install trail (--project-root <absolute-path> | --connected-projects) --action-timeout <duration>",
		Short: "Set up Trail through the Hub for one project or all connected projects",
		Example: "  mcphub marketplace install trail --project-root <absolute-path> --action-timeout 5m\n" +
			"  mcphub marketplace install trail --connected-projects --action-timeout 5m",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) (err error) {
			if args[0] != "trail" {
				return errors.New("marketplace install only supports trail")
			}
			if connectedProjects && cmd.Flags().Changed("project-root") {
				return errors.New("--connected-projects and --project-root are mutually exclusive")
			}
			if !connectedProjects && !filepath.IsAbs(projectRoot) {
				return errors.New("--project-root must specify an absolute project path")
			}

			var actionTimeout *string
			if cmd.Flags().Changed("action-timeout") {
				actionTimeout = &timeout
			}
			parent, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			ctx, cancel, err := api.ResolveCodexSharedStdioActionContext(parent, actionTimeout)
			if errors.Is(err, api.ErrCodexSharedStdioActionBudgetRequired) {
				return fmt.Errorf("%w\nRun with an explicit duration, for example\n%s", err, cmd.Example)
			}
			if err != nil {
				return err
			}
			defer cancel()

			a := newAPI()
			defer func() {
				if closeErr := a.CloseStdioBridgeAdmissions(context.Background()); closeErr != nil {
					err = errors.Join(err, closeErr)
				}
			}()
			result, projects, err := appinstall.MarketplaceWithProjectSelection(ctx, a, api.MarketplaceInstallRequest{
				ID: "trail", Mode: "hub", ProjectSourceRoot: projectRoot,
			}, api.MarketplaceInstallHooks{}, connectedProjects)
			if projects != nil {
				return writeMarketplaceConnectedProjects(cmd.OutOrStdout(), projects, err)
			}
			return marketplaceTrailInstallOutcome(result, err)
		},
	}
	cmd.Flags().StringVar(&projectRoot, "project-root", "", "absolute path to the project directory")
	cmd.Flags().BoolVar(&connectedProjects, "connected-projects", false, "set up Trail for all connected projects")
	cmd.Flags().StringVar(&timeout, "action-timeout", "", "maximum action duration (for example, 5m)")
	return cmd
}

func writeMarketplaceConnectedProjects(out io.Writer, projects *appinstall.MarketplaceConnectedProjectsResult, err error) error {
	if len(projects.Projects) == 0 && projects.DiscoveryComplete {
		_, outputErr := fmt.Fprintln(out, "No connected Trail projects found.")
		return errors.Join(err, outputErr)
	}
	for _, project := range projects.Projects {
		if _, outputErr := fmt.Fprintf(out, "Trail project %s wiring_verified=%t hook_registration_verified=%t dispatch_observed=%t status=%s\n",
			project.ProjectID, project.WiringVerified, project.HookRegistrationVerified, project.DispatchObserved, project.Status); outputErr != nil {
			return errors.Join(err, outputErr)
		}
	}
	if !projects.DiscoveryComplete {
		if _, outputErr := fmt.Fprintln(out, "Connected Trail project discovery was incomplete."); outputErr != nil {
			return errors.Join(err, outputErr)
		}
	}
	if projects.Guidance != "" {
		_, outputErr := fmt.Fprintln(out, projects.Guidance)
		return errors.Join(err, outputErr)
	}
	return err
}

func marketplaceTrailInstallOutcome(result api.MarketplaceInstallResult, err error) error {
	if result.PendingStage != "" {
		return &marketplaceTrailInstallPendingError{stage: result.PendingStage, cause: err}
	}
	return err
}

type marketplaceTrailInstallPendingError struct {
	stage string
	cause error
}

func (e *marketplaceTrailInstallPendingError) Error() string {
	return fmt.Sprintf("Trail install incomplete (stage %s)", e.stage)
}

func (e *marketplaceTrailInstallPendingError) Unwrap() error { return e.cause }
