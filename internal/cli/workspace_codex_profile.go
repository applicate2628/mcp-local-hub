package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"

	"github.com/pelletier/go-toml/v2"
	"github.com/spf13/cobra"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/app/workspace"
	"mcp-local-hub/internal/clients"
)

func newWorkspaceCodexProfileCmd(profile func() WorkspaceProfileReads) *cobra.Command {
	var projectRoot, language string
	var routePort, buildPort int
	var apply bool
	cmd := &cobra.Command{
		Use:   "codex-profile",
		Short: "Generate a Codex MCP profile for a registered project",
		Long: "Print project-scoped LSP and build endpoints as Codex TOML. With --apply, " +
			"create the project's .codex/config.toml if absent. Codex loads project " +
			"configuration after you trust the project in Codex.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			for _, flag := range []string{"route-port", "cbuild-port"} {
				if cmd.Flags().Changed(flag) {
					port, err := cmd.Flags().GetInt(flag)
					if err != nil || !workspace.ValidPort(port) {
						return fmt.Errorf("--%s must be between 1 and 65535", flag)
					}
				}
			}
			if !workspace.ValidLanguage(language) {
				return fmt.Errorf("invalid --language %q", language)
			}
			if cmd.Flags().Changed("project-root") && projectRoot == "" {
				return errors.New("--project-root must name the registered project directory")
			}
			var hub WorkspaceProfileReads
			if profile != nil {
				hub = profile()
			}
			if hub == nil {
				return errors.New("Codex profile read service is not configured")
			}
			query := workspace.Query{ProjectRoot: projectRoot, Languages: []string{language}}
			endpoints, err := hub.PlanCodexEndpoints(cmd.Context(), query, routePort, buildPort)
			if err != nil {
				return err
			}
			profile, err := renderCodexProjectProfile(endpoints.Endpoints)
			if err != nil {
				return err
			}
			if !apply {
				_, err := cmd.OutOrStdout().Write(profile)
				return err
			}
			return applyCodexProjectProfile(cmd.Context(), endpoints.ProjectRoot, endpoints.Selector, profile)
		},
	}
	cmd.Flags().StringVar(&projectRoot, "project-root", "", "Registered project root (default: discover from the current directory)")
	cmd.Flags().StringVar(&language, "language", "clangd", "Registered language server")
	cmd.Flags().IntVar(&routePort, "route-port", 0, "Override the Hub route port")
	cmd.Flags().IntVar(&buildPort, "cbuild-port", 0, "Override the mcp-cbuild daemon port")
	cmd.Flags().BoolVar(&apply, "apply", false, "Create the project .codex/config.toml when absent")
	return cmd
}

func renderCodexProjectProfile(endpoints []workspace.Endpoint) ([]byte, error) {
	type server struct {
		URL     string `toml:"url"`
		Enabled bool   `toml:"enabled"`
	}
	servers := make(map[string]server, len(endpoints))
	for _, endpoint := range endpoints {
		servers[endpoint.Name] = server{URL: endpoint.URL, Enabled: true}
	}
	return toml.Marshal(struct {
		Servers map[string]server `toml:"mcp_servers"`
	}{Servers: servers})
}

func applyCodexProjectProfile(ctx context.Context, root, selector string, profile []byte) error {
	if current, err := api.ProjectBindingSelector(root); err != nil || current != selector {
		return errors.New("registered project root changed before writing the Codex profile")
	}
	if err := api.SecureCreateCodexProjectProfile(ctx, root, selector, profile); err != nil {
		return err
	}
	snapshot, err := clients.ReadCodexProjectConfigSnapshot(root)
	if err != nil {
		return fmt.Errorf("verify project Codex config: %w", err)
	}
	if current, err := api.ProjectBindingSelector(root); err != nil || current != selector {
		return errors.New("registered project root changed during Codex profile creation")
	}
	if !bytes.Equal(snapshot.Bytes(), profile) {
		return errors.New("project .codex/config.toml already exists with different contents")
	}
	return nil
}
