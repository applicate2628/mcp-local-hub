package cli

import (
	"context"
	"fmt"
	"io"
	"strings"

	"mcp-local-hub/internal/api"

	"github.com/spf13/cobra"
)

type deAdoptCLIAPI interface {
	BuildDeAdoptPlanWithContext(context.Context, string) (*api.DeAdoptPlan, error)
	ExecuteDeAdoptWithOpts(string, io.Writer, api.ExecuteDeAdoptOpts) (*api.DeAdoptReport, error)
}

func newDeAdoptCmdReal() *cobra.Command {
	return newDeAdoptCmdWithAPI(func() deAdoptCLIAPI { return api.NewAPI() })
}

func newDeAdoptCmdWithAPI(newAPI func() deAdoptCLIAPI) *cobra.Command {
	var actionTimeout string
	var yes bool
	var acceptConflictClients []string
	cmd := &cobra.Command{
		Use:     "de-adopt <server>",
		Aliases: []string{"deadopt"},
		Short:   "Restore client entries and remove an adopt-owned manifest",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			actionCtx := cmd.Context()
			if cmd.Flags().Changed("action-timeout") {
				resolved, cancel, err := api.ResolveCodexSharedStdioActionContext(actionCtx, &actionTimeout)
				if err != nil {
					return err
				}
				defer cancel()
				actionCtx = resolved
			}
			a := newAPI()
			plan, err := a.BuildDeAdoptPlanWithContext(actionCtx, args[0])
			if err != nil {
				return err
			}
			if plan == nil {
				return fmt.Errorf("de-adopt plan for %q was empty", args[0])
			}
			if plan.Routing == api.DeAdoptRoutingRefuse {
				api.PrintDeAdoptPlan(cmd.OutOrStdout(), plan)
				return fmt.Errorf("de-adopt refused: %s", plan.RefusalReason)
			}
			if !yes {
				api.PrintDeAdoptPlan(cmd.OutOrStdout(), plan)
				providerRecovery := plan.ProviderRecoveryExecutable()
				blockers := make([]string, 0)
				if !plan.Manifest.HashReady && !providerRecovery {
					blockers = append(blockers, fmt.Sprintf("manifest is not delete-ready (%s)", plan.Manifest.Reason))
				}
				failures := make([]string, 0)
				for _, client := range plan.Clients {
					if client.Disposition == api.DeAdoptClientFailed {
						failures = append(failures, fmt.Sprintf("%s (%s)", client.Client, client.Reason))
					}
				}
				if len(failures) != 0 {
					blockers = append(blockers, fmt.Sprintf("%d client(s) would fail; %s", len(failures), strings.Join(failures, "; ")))
				}
				if len(blockers) != 0 {
					return fmt.Errorf("de-adopt plan is not executable: %s", strings.Join(blockers, "; "))
				}
				if providerRecovery && !plan.Manifest.HashReady {
					fmt.Fprintln(cmd.OutOrStdout(), "No changes made. Re-run with --yes to apply.")
				}
				return nil
			}

			report, err := a.ExecuteDeAdoptWithOpts(args[0], cmd.OutOrStdout(), api.ExecuteDeAdoptOpts{Context: actionCtx, AcceptConflictClients: acceptConflictClients})
			if err != nil {
				return err
			}
			if report == nil {
				return fmt.Errorf("de-adopt did not complete: executor returned no report")
			}
			if len(report.Failed) != 0 {
				failures := make([]string, 0, len(report.Failed))
				for _, failure := range report.Failed {
					failures = append(failures, fmt.Sprintf("%s (%s)", failure.Client, failure.Reason))
				}
				return fmt.Errorf("de-adopt did not complete: %d client(s) failed; %s", len(report.Failed), strings.Join(failures, "; "))
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&actionTimeout, "action-timeout", "", "positive Go duration for a shared stdio action; no default")
	cmd.Flags().BoolVar(&yes, "yes", false, "execute the de-adopt plan; without this the command is a dry-run")
	cmd.Flags().StringArrayVar(&acceptConflictClients, "accept-conflict", nil, "accept a genuine conflict for this client (repeatable)")
	return cmd
}
