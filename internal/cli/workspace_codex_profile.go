package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/pelletier/go-toml/v2"
	"github.com/spf13/cobra"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/api/lsp_routing"
	"mcp-local-hub/internal/clients"
	"mcp-local-hub/internal/config"
)

const codexProfileBuildServer = "mcp-cbuild"

// WorkspaceProfileReads is the read-only Hub service used by codex-profile.
type WorkspaceProfileReads interface {
	ManifestGet(name string) (string, error)
	StatusContext(ctx context.Context) ([]api.DaemonStatus, error)
	ResolveMCPFrontPort() (int, error)
}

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
					if err != nil || !codexProfilePortValid(port) {
						return fmt.Errorf("--%s must be between 1 and 65535", flag)
					}
				}
			}
			if language == "" || url.PathEscape(language) != language || strings.ContainsAny(language, "/\\.?#%") {
				return fmt.Errorf("invalid --language %q", language)
			}
			var hub WorkspaceProfileReads
			if profile != nil {
				hub = profile()
			}
			if hub == nil {
				return errors.New("Codex profile read service is not configured")
			}
			observer, err := api.NewProjectBindingObserver()
			if err != nil {
				return err
			}
			root := projectRoot
			if !cmd.Flags().Changed("project-root") {
				root, err = codexProfileWorkingRoot(hub, observer, language)
				if err != nil {
					return err
				}
			}
			if root == "" {
				return errors.New("--project-root must name the registered project directory")
			}
			root, err = filepath.Abs(root)
			if err != nil {
				return fmt.Errorf("resolve project root: %w", err)
			}
			selector, err := api.ProjectBindingSelector(root)
			if err != nil {
				return err
			}
			entry, err := api.ResolveProjectBinding(observer, selector, language)
			if err != nil {
				return fmt.Errorf("resolve project registration for %s: %w", language, err)
			}
			// The shared build route accepts any registered language, so also
			// reject a registration set that its language-independent lookup
			// would refuse.
			if _, err := api.ResolveProjectBinding(observer, selector, ""); err != nil {
				return fmt.Errorf("resolve build project registration: %w", err)
			}
			route, build, err := codexProfilePorts(cmd.Context(), hub, routePort, buildPort)
			if err != nil {
				return err
			}
			profile, err := renderCodexProjectProfile(language, selector, route, build)
			if err != nil {
				return err
			}
			if !apply {
				_, err := cmd.OutOrStdout().Write(profile)
				return err
			}
			return applyCodexProjectProfile(cmd.Context(), entry.WorkspacePath, selector, profile)
		},
	}
	cmd.Flags().StringVar(&projectRoot, "project-root", "", "Registered project root (default: discover from the current directory)")
	cmd.Flags().StringVar(&language, "language", "clangd", "Registered language server")
	cmd.Flags().IntVar(&routePort, "route-port", 0, "Override the Hub route port")
	cmd.Flags().IntVar(&buildPort, "cbuild-port", 0, "Override the mcp-cbuild daemon port")
	cmd.Flags().BoolVar(&apply, "apply", false, "Create the project .codex/config.toml when absent")
	return cmd
}

func codexProfileWorkingRoot(hub WorkspaceProfileReads, observer *api.RegistrySnapshotObserver, language string) (string, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("find current directory: %w", err)
	}
	manifest, err := codexProfileManifest(hub, "mcp-language-server")
	if err != nil {
		return "", err
	}
	resolver := lsp_routing.NewWorkspaceResolverWithObserver(observer, manifest.Languages)
	return resolver.ProjectBindingRootFromDirectory(cwd, language)
}

func codexProfileManifest(hub WorkspaceProfileReads, name string) (*config.ServerManifest, error) {
	raw, err := hub.ManifestGet(name)
	if err != nil {
		return nil, fmt.Errorf("read %s manifest: %w", name, err)
	}
	manifest, err := config.ParseManifest(strings.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("parse %s manifest: %w", name, err)
	}
	if manifest.Name != name {
		return nil, fmt.Errorf("manifest name %q does not match %s", manifest.Name, name)
	}
	return manifest, nil
}

func codexProfilePorts(ctx context.Context, hub WorkspaceProfileReads, routePort, buildPort int) (int, int, error) {
	if routePort != 0 && buildPort != 0 {
		return routePort, buildPort, nil
	}
	var buildDaemon *config.DaemonSpec
	if buildPort == 0 {
		manifest, err := codexProfileManifest(hub, codexProfileBuildServer)
		if err != nil {
			return 0, 0, err
		}
		var daemonName string
		for _, binding := range manifest.ClientBindings {
			if binding.Client != "codex-cli" {
				continue
			}
			if daemonName != "" || binding.Daemon == "" {
				return 0, 0, errors.New("mcp-cbuild manifest has an invalid or ambiguous Codex client binding")
			}
			daemonName = binding.Daemon
		}
		for i := range manifest.Daemons {
			daemon := &manifest.Daemons[i]
			if daemon.Name != daemonName || daemonName == "" {
				continue
			}
			if buildDaemon != nil || !codexProfilePortValid(daemon.Port) {
				return 0, 0, errors.New("mcp-cbuild manifest has an invalid or ambiguous Codex daemon port")
			}
			buildDaemon = daemon
		}
		if buildDaemon == nil {
			return 0, 0, errors.New("mcp-cbuild manifest is missing a daemon bound to Codex")
		}
	}

	rows, err := hub.StatusContext(ctx)
	if err != nil && !errors.Is(err, api.ErrSupervisorDown) {
		return 0, 0, fmt.Errorf("observe active Hub endpoints: %w", err)
	}
	if routePort == 0 {
		routePort, err = codexProfileActivePort(rows, api.BuiltinRouteServer, api.BuiltinRouteDaemonName)
		if err != nil {
			return 0, 0, err
		}
		if routePort == 0 {
			routePort, err = hub.ResolveMCPFrontPort()
			if err != nil {
				return 0, 0, err
			}
		}
	}
	if buildDaemon != nil {
		buildPort, err = codexProfileActivePort(rows, codexProfileBuildServer, buildDaemon.Name)
		if err != nil {
			return 0, 0, err
		}
		if buildPort == 0 {
			buildPort = buildDaemon.Port
		}
	}
	return routePort, buildPort, nil
}

func codexProfileActivePort(rows []api.DaemonStatus, server, daemon string) (int, error) {
	var port int
	for _, row := range rows {
		if row.Server != server || row.Daemon != daemon || row.IsMaintenance || row.Workspace != "" ||
			(row.State != "Running" && row.State != "Ready") {
			continue
		}
		if port != 0 || !codexProfilePortValid(row.Port) {
			return 0, fmt.Errorf("invalid or ambiguous active port for %s/%s", server, daemon)
		}
		port = row.Port
	}
	return port, nil
}

func codexProfilePortValid(port int) bool { return port > 0 && port <= 65535 }

func renderCodexProjectProfile(language, selector string, routePort, buildPort int) ([]byte, error) {
	type server struct {
		URL     string `toml:"url"`
		Enabled bool   `toml:"enabled"`
	}
	return toml.Marshal(struct {
		Servers map[string]server `toml:"mcp_servers"`
	}{Servers: map[string]server{
		api.LSPRouterEntryName(language): {URL: api.LSPRouterURL(routePort, language) + "/project/" + selector, Enabled: true},
		codexProfileBuildServer:          {URL: fmt.Sprintf("http://127.0.0.1:%d/mcp/project/%s", buildPort, selector), Enabled: true},
	}})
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
