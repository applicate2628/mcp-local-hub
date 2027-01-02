package cli

import (
	"context"
	"errors"
	"fmt"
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
	cmd := &cobra.Command{
		Use:     "install trail --project-root <absolute-path> --action-timeout <duration>",
		Short:   "Install Trail through the Hub for one project",
		Example: "  mcphub marketplace install trail --project-root <absolute-path> --action-timeout 5m",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) (err error) {
			if args[0] != "trail" {
				return errors.New("marketplace install only supports trail")
			}
			if !filepath.IsAbs(projectRoot) {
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
			result, err := appinstall.Marketplace(ctx, a, api.MarketplaceInstallRequest{
				ID: "trail", Mode: "hub", ProjectSourceRoot: projectRoot,
			}, api.MarketplaceInstallHooks{})
			return marketplaceTrailInstallOutcome(result, err)
		},
	}
	cmd.Flags().StringVar(&projectRoot, "project-root", "", "absolute path to the project directory")
	cmd.Flags().StringVar(&timeout, "action-timeout", "", "maximum action duration (for example, 5m)")
	return cmd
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
