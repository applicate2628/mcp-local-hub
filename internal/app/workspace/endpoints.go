package workspace

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/api/lsp_routing"
	"mcp-local-hub/internal/config"
)

const buildServer = "mcp-cbuild"

// Query selects a registered project. An empty ProjectRoot discovers the
// nearest boundary from the current directory. An empty Languages selects all
// proven registrations at that boundary.
type Query struct {
	ProjectRoot string
	Languages   []string
}

type Endpoint struct {
	Name     string `json:"name"`
	Language string `json:"language,omitempty"`
	URL      string `json:"url"`
}

type Endpoints struct {
	ProjectRoot string     `json:"project_root"`
	Endpoints   []Endpoint `json:"endpoints"`
	Selector    string     `json:"-"`
}

type Reader struct {
	hub        *api.API
	readStatus func(context.Context) ([]api.DaemonStatus, error)
}

func NewReader(hub *api.API, readStatus func(context.Context) ([]api.DaemonStatus, error)) *Reader {
	return &Reader{hub: hub, readStatus: readStatus}
}

func ValidLanguage(language string) bool {
	return language != "" && url.PathEscape(language) == language && !strings.ContainsAny(language, "/\\.?#%")
}

// ReadEndpoints returns one observation of the project's ready MCP endpoints.
// It does not activate a service or make client-specific configuration choices.
func (r *Reader) ReadEndpoints(ctx context.Context, query Query) (Endpoints, error) {
	return r.resolve(ctx, query, r.readyPorts)
}

type endpointPorts struct {
	route int
	build int
}

type projectRegistration struct {
	language     string
	workspaceKey string
	port         int
}

type projectSelection struct {
	root, selector string
	registrations  []projectRegistration
}

func (r *Reader) resolve(ctx context.Context, query Query, ports func(context.Context) (endpointPorts, error)) (Endpoints, error) {
	if err := ctx.Err(); err != nil {
		return Endpoints{}, err
	}
	for _, language := range query.Languages {
		if !ValidLanguage(language) {
			return Endpoints{}, fmt.Errorf("invalid --language %q", language)
		}
	}
	manifest, err := r.manifest("mcp-language-server")
	if err != nil {
		return Endpoints{}, err
	}
	root := query.ProjectRoot
	var resolver *lsp_routing.WorkspaceResolver
	if root == "" {
		cwd, err := os.Getwd()
		if err != nil {
			return Endpoints{}, fmt.Errorf("find current directory: %w", err)
		}
		root = cwd
		resolver = lsp_routing.NewWorkspaceResolverWithObserver(nil, manifest.Languages)
	}
	root, err = filepath.Abs(root)
	if err != nil {
		return Endpoints{}, fmt.Errorf("resolve project root: %w", err)
	}
	selected, err := resolveSelection(root, query.Languages, resolver)
	if err != nil {
		return Endpoints{}, err
	}
	for _, registration := range selected.registrations {
		if !slices.ContainsFunc(manifest.Languages, func(spec config.LanguageSpec) bool {
			return spec.Name == registration.language && spec.Backend != ""
		}) {
			return Endpoints{}, fmt.Errorf("registered language %q is unavailable in the Hub LSP router manifest", registration.language)
		}
	}
	selectedPorts, err := ports(ctx)
	if err != nil {
		return Endpoints{}, err
	}

	// Open a fresh observation after port resolution so a removed or replaced
	// registration is never borrowed from the earlier generation.
	current, err := resolveSelection(root, query.Languages, resolver)
	if err != nil {
		return Endpoints{}, fmt.Errorf("recheck project registration: %w", err)
	}
	if current.root != selected.root || current.selector != selected.selector ||
		!slices.Equal(current.registrations, selected.registrations) {
		return Endpoints{}, errors.New("project registration changed while resolving endpoints")
	}
	if err := ctx.Err(); err != nil {
		return Endpoints{}, err
	}
	return makeEndpoints(selected, selectedPorts), nil
}

func resolveSelection(root string, languages []string, resolver *lsp_routing.WorkspaceResolver) (projectSelection, error) {
	observer, err := api.NewProjectBindingObserver()
	if err != nil {
		return projectSelection{}, err
	}
	view, state, err := observer.ObserveView()
	if err != nil {
		return projectSelection{}, fmt.Errorf("read project binding registry: %w", err)
	}
	if state != "" {
		return projectSelection{}, fmt.Errorf("project binding registry unavailable (%s)", state)
	}
	if resolver != nil {
		// Language filters select capabilities only after the nearest project
		// has been identified. They cannot hide a different project's marker.
		root, err = resolver.ProjectBindingRootFromView(root, nil, view)
		if err != nil {
			return projectSelection{}, err
		}
	}
	selector, err := api.ProjectBindingSelector(root)
	if err != nil {
		return projectSelection{}, err
	}
	rows, err := api.ResolveProjectBindingsInView(view, selector, languages)
	if err != nil {
		return projectSelection{}, fmt.Errorf("resolve project registration: %w (verify the project root and, if replacing a stale or legacy LSP registration, explicitly unregister then register the workspace)", err)
	}
	selection := projectSelection{selector: selector}
	for language, row := range rows {
		if !ValidLanguage(language) {
			return projectSelection{}, fmt.Errorf("invalid registered language %q", language)
		}
		if !ValidPort(row.Port) {
			return projectSelection{}, fmt.Errorf("invalid registered LSP port for %s", language)
		}
		selection.root = row.WorkspacePath
		selection.registrations = append(selection.registrations, projectRegistration{language: language, workspaceKey: row.WorkspaceKey, port: row.Port})
	}
	slices.SortFunc(selection.registrations, func(a, b projectRegistration) int {
		return strings.Compare(a.language, b.language)
	})
	return selection, nil
}

func makeEndpoints(selection projectSelection, ports endpointPorts) Endpoints {
	out := Endpoints{ProjectRoot: selection.root, Selector: selection.selector}
	out.Endpoints = append(out.Endpoints, Endpoint{
		Name: buildServer,
		URL:  fmt.Sprintf("http://127.0.0.1:%d/mcp/project/%s", ports.build, selection.selector),
	})
	for _, row := range selection.registrations {
		out.Endpoints = append(out.Endpoints, Endpoint{
			Name:     api.LSPRouterEntryName(row.language),
			Language: row.language,
			URL:      api.LSPRouterURL(ports.route, row.language) + "/project/" + selection.selector,
		})
	}
	return out
}

func (r *Reader) manifest(name string) (*config.ServerManifest, error) {
	raw, err := r.hub.ManifestGet(name)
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

func (r *Reader) status(ctx context.Context) ([]api.DaemonStatus, error) {
	// Preserve the existing status observation deadline when the caller's
	// deadline is longer. No automatic retry or service activation.
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return r.readStatus(ctx)
}

func ValidPort(port int) bool { return port > 0 && port <= 65535 }
