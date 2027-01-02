package api

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/pelletier/go-toml/v2"

	"mcp-local-hub/internal/clients"
	"mcp-local-hub/internal/config"
)

const legacyTrailProjectManifestPrefix = "trail-project-"

// ErrNoConnectedTrailProject reports that verification found no enabled Hub
// Trail route for the selected root. A refusal or an incomplete read is returned
// as its own error.
var ErrNoConnectedTrailProject = errors.New("Trail project has no enabled Codex route to its Hub daemon")

type connectedTrailRoute struct {
	name        string
	source      *ManifestSourceObservation
	manifest    *config.ServerManifest
	daemon      config.DaemonSpec
	projectRoot string
}

type connectedTrailInventory struct {
	projects   map[string][]connectedTrailRoute
	portOwners map[int][]string
}

// ConnectedTrailProjects returns trusted project roots with an enabled Codex
// project route to the Hub's Trail daemon for that exact root. A per-project
// failure is returned alongside any independently verified roots.
func (a *API) ConnectedTrailProjects(ctx context.Context) ([]string, error) {
	roots, err := clients.TrustedCodexProjectRoots(ctx)
	if err != nil || len(roots) == 0 {
		return nil, err
	}
	inventory, inventoryErr := a.readConnectedTrailInventory(ctx)
	if inventory == nil {
		return nil, inventoryErr
	}
	var found []string
	var failures []error
	if inventoryErr != nil {
		failures = append(failures, inventoryErr)
	}
	seen := make(map[string]bool, len(roots))
	for _, root := range roots {
		key := clients.CanonicalProjectKey(root)
		if seen[key] {
			continue
		}
		seen[key] = true
		route, err := a.connectedTrailProject(ctx, root, inventory)
		if err != nil {
			failures = append(failures, fmt.Errorf("connected Trail project %q: %w", root, err))
		} else if route != nil {
			found = append(found, route.projectRoot)
		}
	}
	slices.Sort(found)
	return found, errors.Join(errors.Join(failures...), ctx.Err())
}

// VerifyConnectedTrailProject rechecks current trust and routing for the one
// selected project immediately before a caller performs project wiring.
func (a *API) VerifyConnectedTrailProject(ctx context.Context, projectRoot string) error {
	_, err := a.verifyConnectedTrailProjectRoute(ctx, projectRoot)
	return err
}

func (a *API) verifyConnectedTrailProjectRoute(ctx context.Context, projectRoot string) (*connectedTrailRoute, error) {
	if !filepath.IsAbs(projectRoot) || filepath.Clean(projectRoot) != projectRoot {
		return nil, errors.New("connected Trail project root must be absolute and clean")
	}
	if ctx == nil {
		return nil, clients.ErrProjectClientInvalid
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	canonical, err := CanonicalWorkspacePath(projectRoot)
	if err != nil || !sameProjectServicePath(canonical, projectRoot) {
		return nil, errors.Join(errors.New("Trail project root is no longer canonical"), err)
	}
	inventory, inventoryErr := a.readConnectedTrailInventory(ctx)
	if inventory == nil {
		return nil, inventoryErr
	}
	// With no matching Hub manifest, the complete inventory can establish
	// absence without requiring Codex trust for a new single-project setup.
	if len(inventory.projects[clients.CanonicalProjectKey(projectRoot)]) != 0 {
		roots, err := clients.TrustedCodexProjectRoots(ctx)
		if err != nil {
			return nil, err
		}
		if !slices.ContainsFunc(roots, func(root string) bool { return sameProjectServicePath(root, projectRoot) }) {
			return nil, errors.New("Trail project is no longer trusted by Codex")
		}
	}
	route, err := a.connectedTrailProject(ctx, projectRoot, inventory)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if route == nil {
		if inventoryErr != nil {
			return nil, inventoryErr
		}
		return nil, ErrNoConnectedTrailProject
	}
	return route, nil
}

func (a *API) readConnectedTrailInventory(ctx context.Context) (*connectedTrailInventory, error) {
	names, err := listManifestNamesEmbedFirstStrict()
	if err != nil {
		return nil, fmt.Errorf("list Hub manifests for Trail projects: %w", err)
	}
	inventory := &connectedTrailInventory{
		projects:   make(map[string][]connectedTrailRoute),
		portOwners: make(map[int][]string),
	}
	var failures []error
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return nil, errors.Join(errors.Join(failures...), err)
		}
		legacyKey, legacy := strings.CutPrefix(name, legacyTrailProjectManifestPrefix)
		legacy = legacy && IsManagedTrailManifestName(managedTrailManifestPrefix+legacyKey)
		trail := legacy || IsManagedTrailManifestName(name)
		source, err := a.ManifestGetObserved(ctx, name)
		if err != nil {
			if trail {
				failures = append(failures, fmt.Errorf("read Hub Trail manifest %q: %w", name, err))
			}
			continue
		}
		manifest, err := config.ParseManifest(bytes.NewReader(source.Bytes()))
		if err != nil {
			if trail {
				failures = append(failures, fmt.Errorf("parse Hub Trail manifest %q: %w", name, err))
			}
			continue
		}
		for _, daemon := range manifest.Daemons {
			inventory.portOwners[daemon.Port] = append(inventory.portOwners[daemon.Port], name)
		}
		if !trail {
			continue
		}
		if manifest.Name != name || manifest.Kind != config.KindGlobal ||
			manifest.Transport != config.TransportStdioBridge || len(manifest.Daemons) != 1 {
			failures = append(failures, fmt.Errorf("Hub Trail manifest %q has an unexpected server or daemon definition", name))
			continue
		}
		daemon := manifest.Daemons[0]
		root := daemon.Cwd
		if !filepath.IsAbs(root) || daemon.Port <= 0 || daemon.Port > 65535 ||
			legacy && !legacyConnectedTrailLaunch(manifest, daemon) {
			failures = append(failures, fmt.Errorf("Hub Trail manifest %q has no unambiguous Trail project binding", name))
			continue
		}
		key := clients.CanonicalProjectKey(root)
		inventory.projects[key] = append(inventory.projects[key], connectedTrailRoute{name: name, source: source, manifest: manifest, daemon: daemon})
	}
	return inventory, errors.Join(failures...)
}

func legacyConnectedTrailLaunch(manifest *config.ServerManifest, daemon config.DaemonSpec) bool {
	// The pre-project-service bridge passes the root explicitly and uses it
	// as the subprocess working directory. A listener or a name alone does
	// not identify which project the server will use.
	command := strings.ToLower(filepath.Base(manifest.Command))
	return (command == "trail" || command == "trail.exe") &&
		(manifest.Command == filepath.Base(manifest.Command) || filepath.IsAbs(manifest.Command)) &&
		len(manifest.BaseArgsTemplate) == 0 && len(daemon.ExtraArgs) == 0 &&
		len(manifest.BaseArgs) == 2 && manifest.BaseArgs[0] == "mcp" &&
		filepath.IsAbs(manifest.BaseArgs[1]) && sameProjectServicePath(manifest.BaseArgs[1], daemon.Cwd)
}

func (a *API) connectedTrailProject(ctx context.Context, root string, inventory *connectedTrailInventory) (*connectedTrailRoute, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	routes := inventory.projects[clients.CanonicalProjectKey(root)]
	if len(routes) == 0 {
		return nil, nil
	}
	original := observeProjectBindingRoot(root)
	if original.err != nil || !sameProjectServicePath(original.path, root) {
		return nil, errors.Join(errors.New("Trail project root is no longer canonical"), original.err)
	}
	configDir := filepath.Join(original.path, ".codex")
	info, err := os.Lstat(configDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, recheckMarketplaceTrailProject(original.path, original)
	}
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("Trail project Codex configuration directory is not a real directory")
	}
	if _, err := os.Lstat(filepath.Join(configDir, "config.toml")); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, recheckMarketplaceTrailProject(original.path, original)
		}
		return nil, err
	}
	snapshot, err := clients.ReadCodexProjectConfigSnapshot(original.path)
	if err != nil {
		return nil, err
	}
	var document struct {
		Servers map[string]any `toml:"mcp_servers"`
	}
	if err := toml.Unmarshal(snapshot.Bytes(), &document); err != nil {
		return nil, fmt.Errorf("parse project Codex routes: %w", err)
	}
	var selected *connectedTrailRoute
	names := make([]string, 0, len(document.Servers))
	for name := range document.Servers {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		raw, _ := document.Servers[name].(map[string]any)
		url, _ := raw["url"].(string)
		for i := range routes {
			route := &routes[i]
			// Project service manifests have no Codex binding metadata. Their
			// bridge has the default MCP path; the client owns its timeout.
			binding := config.ClientBinding{Daemon: route.daemon.Name}
			if matches, _ := liveEntryMatchesManifestBinding(&clients.MCPEntry{URL: url}, route.name, binding, route.manifest); !matches {
				continue
			}
			entry, err := snapshot.Entry(name)
			if err != nil {
				return nil, fmt.Errorf("invalid project Codex entry %q: %w", name, err)
			}
			if entry == nil {
				return nil, fmt.Errorf("missing project Codex entry %q in the captured configuration", name)
			}
			for _, flag := range []string{"enabled", "disabled"} {
				if value, exists := raw[flag]; exists {
					if _, valid := value.(bool); !valid {
						return nil, fmt.Errorf("invalid project Codex entry %q: %s must be boolean", name, flag)
					}
				}
			}
			if entry.Disabled {
				continue
			}
			if selected != nil || len(inventory.portOwners[route.daemon.Port]) != 1 {
				return nil, fmt.Errorf("ambiguous enabled project Codex route to Hub Trail manifest %q", route.name)
			}
			selected = route
		}
	}
	if selected == nil {
		return nil, recheckMarketplaceTrailProject(original.path, original)
	}
	if IsManagedTrailManifestName(selected.name) {
		record, err := readTrailRuntimeRecord(selected.name)
		if err != nil {
			return nil, err
		}
		if record.ProjectService.WorkspacePath != original.path ||
			selected.name != projectServiceSlot(projectServiceSubject{workspace: original.path, service: ProjectServiceTrail}) {
			return nil, errors.New("Hub Trail manifest belongs to a different project")
		}
		if _, err := validateTrailRuntimeManifest(ctx, selected.source, record, original.path); err != nil {
			return nil, err
		}
	}
	current, err := a.ManifestGetObserved(ctx, selected.name)
	if err != nil || !selected.source.SameSelection(current) {
		return nil, errors.Join(errors.New("Hub Trail manifest changed during route verification"), err)
	}
	currentConfig, err := clients.ReadCodexProjectConfigSnapshot(original.path)
	if err != nil || currentConfig.ConfigSHA256() != snapshot.ConfigSHA256() {
		return nil, errors.Join(errors.New("project Codex configuration changed during Trail route verification"), err)
	}
	if err := recheckMarketplaceTrailProject(original.path, original); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	verified := *selected
	verified.source = current
	verified.projectRoot = original.path
	return &verified, nil
}
