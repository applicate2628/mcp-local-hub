package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/sync/errgroup"
	"golang.org/x/sys/windows"
)

type connectedTrailDependencyFetcher func(context.Context, string, string) (map[string]connectedTrailPackageEntry, []byte, error)

type connectedTrailInstalledDependency struct {
	path     string
	owner    *connectedTrailInstalledDependency
	release  connectedTrailDependencyRelease
	manifest connectedTrailDependencyManifest
}

type connectedTrailPublishedDependency struct {
	entries  map[string]connectedTrailPackageEntry
	manifest connectedTrailDependencyManifest
}

type connectedTrailDependencyTree struct {
	root       string
	installed  map[string]connectedTrailPackageEntry
	admitted   map[string]bool // true only for files covered by an exact publisher archive
	placements map[string]*connectedTrailInstalledDependency
	published  map[connectedTrailDependencyRelease]connectedTrailPublishedDependency
}

func qualifyConnectedTrailDependencies(ctx context.Context, root string, publisherEntries map[string]connectedTrailPackageEntry,
	release connectedTrailDependencyRelease, fetch connectedTrailDependencyFetcher) (string, []string, error) {
	if fetch == nil {
		return "", nil, errors.New("Trail dependency publisher receiver is required")
	}
	tree := connectedTrailDependencyTree{
		root: root, installed: make(map[string]connectedTrailPackageEntry), admitted: map[string]bool{"": false},
		placements: make(map[string]*connectedTrailInstalledDependency),
		published:  make(map[connectedTrailDependencyRelease]connectedTrailPublishedDependency),
	}
	local, err := scanConnectedTrailPackage(ctx, root, publisherEntries, func(relative string, entry connectedTrailPackageEntry) {
		tree.installed[relative] = entry
	})
	if err != nil {
		return "", nil, err
	}
	// Only the top archive's authenticated package.json can grant the first
	// dependency edges. The captured file has already matched that archive.
	rootMetadata, err := tree.readManifest(ctx, "package.json", publisherEntries["package.json"])
	if err != nil {
		return "", nil, err
	}
	manifest, err := parseConnectedTrailDependencyManifest(rootMetadata)
	if err != nil || manifest.release != release {
		return "", nil, errors.Join(errors.New("installed Trail metadata differs from the selected release"), err)
	}
	rootPackage := &connectedTrailInstalledDependency{release: release, manifest: manifest}
	tree.placements[""] = rootPackage
	tree.published[release] = connectedTrailPublishedDependency{entries: publisherEntries, manifest: manifest}
	if err := tree.admitPackage(rootPackage, publisherEntries); err != nil {
		return "", nil, err
	}
	for frontier := []*connectedTrailInstalledDependency{rootPackage}; len(frontier) != 0; {
		var next []*connectedTrailInstalledDependency
		for _, source := range frontier {
			for _, edge := range source.manifest.edges {
				dependency, newlyFound, err := tree.resolve(ctx, source, edge)
				if err != nil {
					return "", nil, fmt.Errorf("dependency %q of %q: %w", edge.slot, source.release.name, err)
				}
				if newlyFound {
					next = append(next, dependency)
				}
			}
		}
		if err := tree.qualifyReleases(ctx, next, fetch); err != nil {
			return "", nil, err
		}
		for _, dependency := range next {
			publisher := tree.published[dependency.release]
			dependency.manifest = publisher.manifest
			if err := tree.admitPackage(dependency, publisher.entries); err != nil {
				return "", nil, err
			}
		}
		frontier = next
	}
	tree.admitPackageManagerFiles()
	paths := make([]string, 0, len(tree.admitted))
	for relative := range tree.installed {
		covered, admitted := tree.admitted[relative]
		if !admitted {
			return "", nil, fmt.Errorf("installed Trail contains an unqualified path: %q", relative)
		}
		if covered {
			paths = append(paths, relative)
		}
	}
	slices.Sort(paths)
	return local, paths, ctx.Err()
}

func (tree *connectedTrailDependencyTree) resolve(ctx context.Context, source *connectedTrailInstalledDependency,
	edge connectedTrailDependencyEdge) (*connectedTrailInstalledDependency, bool, error) {
	owner := source
	if edge.peer && source.owner != nil {
		owner = source.owner
	}
	for ; owner != nil; owner = owner.owner {
		relative := path.Join(owner.path, "node_modules", edge.slot)
		entry, exists := tree.installed[relative]
		if !exists {
			continue
		}
		if !entry.directory {
			return nil, false, errors.New("dependency placement is not a package directory")
		}
		dependency := tree.placements[relative]
		newlyFound := dependency == nil
		if newlyFound {
			metadataPath := path.Join(relative, "package.json")
			raw, err := tree.readManifest(ctx, metadataPath, tree.installed[metadataPath])
			if err != nil {
				return nil, false, err
			}
			fields, err := projectProviderNPMObjectFields(raw)
			if err != nil {
				return nil, false, err
			}
			release, err := connectedTrailDependencyIdentity(fields)
			if err != nil {
				return nil, false, err
			}
			dependency = &connectedTrailInstalledDependency{path: relative, owner: owner, release: release}
		}
		if dependency.release.name != edge.name {
			return nil, false, errors.New("installed npm package name differs from its authenticated dependency edge")
		}
		matches, err := connectedTrailDependencyVersionMatches(edge.selector, dependency.release.version)
		if err != nil || !matches {
			return nil, false, errors.Join(errors.New("installed npm version does not satisfy its authenticated dependency edge"), err)
		}
		if newlyFound {
			tree.placements[relative] = dependency
		}
		return dependency, newlyFound, nil
	}
	if edge.optional {
		return nil, false, nil
	}
	return nil, false, errors.New("required dependency is missing from the package-local resolution tree")
}

func (tree *connectedTrailDependencyTree) qualifyReleases(ctx context.Context, placements []*connectedTrailInstalledDependency, fetch connectedTrailDependencyFetcher) error {
	var missing []connectedTrailDependencyRelease
	seen := make(map[connectedTrailDependencyRelease]bool)
	for _, instance := range placements {
		id := instance.release
		if _, found := tree.published[id]; found || seen[id] {
			continue
		}
		seen[id] = true
		missing = append(missing, id)
	}
	results := make([]connectedTrailPublishedDependency, len(missing))
	group, groupCtx := errgroup.WithContext(ctx)
	// Each lookup holds one of the marketplace's bounded response bodies.
	// Limit concurrent HTTP buffers to eight; total installed packages are
	// independent of this concurrency limit.
	group.SetLimit(8)
	for i, id := range missing {
		if groupCtx.Err() != nil {
			break
		}
		group.Go(func() error {
			if err := groupCtx.Err(); err != nil {
				return err
			}
			entries, raw, err := fetch(groupCtx, id.name, id.version)
			if err != nil {
				return fmt.Errorf("verify official dependency %s@%s: %w", id.name, id.version, err)
			}
			if !connectedTrailManifestMatches(raw, entries["package.json"]) {
				return errors.New("official dependency manifest does not match its authenticated inventory")
			}
			manifest, err := parseConnectedTrailDependencyManifest(raw)
			if err != nil || manifest.release != id {
				return errors.Join(errors.New("official dependency manifest differs from the selected release"), err)
			}
			results[i] = connectedTrailPublishedDependency{entries: entries, manifest: manifest}
			return nil
		})
	}
	if err := errors.Join(group.Wait(), ctx.Err()); err != nil {
		return err
	}
	for i, id := range missing {
		tree.published[id] = results[i]
	}
	return nil
}

func (tree *connectedTrailDependencyTree) admitPackage(instance *connectedTrailInstalledDependency, publisher map[string]connectedTrailPackageEntry) error {
	if instance.owner != nil {
		tree.admitted[instance.path] = false
		parent := path.Dir(instance.path)
		if strings.HasPrefix(path.Base(parent), "@") {
			tree.admitted[parent] = false
		}
	}
	modules := path.Join(instance.path, "node_modules")
	if entry, exists := tree.installed[modules]; exists {
		if !entry.directory {
			return errors.New("Trail dependencies require an ordinary node_modules directory")
		}
		tree.admitted[modules] = false
	}
	for relative, expected := range publisher {
		installedPath := path.Join(instance.path, relative)
		if actual, exists := tree.installed[installedPath]; !exists || actual != expected {
			return fmt.Errorf("installed Trail dependency entry differs from its official archive: %q", installedPath)
		}
		// An archive can include bundled node_modules. It can corroborate
		// those bytes; the corresponding manifest edge must still reach them.
		if relative != "node_modules" && !strings.HasPrefix(relative, "node_modules/") {
			tree.admitted[installedPath] = !expected.directory
		}
	}
	return nil
}

func (tree *connectedTrailDependencyTree) admitPackageManagerFiles() {
	for _, instance := range tree.placements {
		modules := path.Join(instance.path, "node_modules")
		lock := path.Join(modules, ".package-lock.json")
		if entry, exists := tree.installed[lock]; exists && !entry.directory {
			tree.admitted[lock] = false
		}
		bin := path.Join(modules, ".bin")
		if entry, exists := tree.installed[bin]; exists && entry.directory {
			tree.admitted[bin] = false
		}
		if instance.owner == nil {
			continue
		}
		bin = path.Join(instance.owner.path, "node_modules", ".bin")
		for name, target := range instance.manifest.bins {
			if !tree.admitted[path.Join(instance.path, target)] {
				continue
			}
			for _, suffix := range []string{"", ".cmd", ".ps1"} {
				shim := path.Join(bin, name+suffix)
				if entry, exists := tree.installed[shim]; exists && !entry.directory {
					tree.admitted[shim] = false
				}
			}
		}
	}
}

func (tree *connectedTrailDependencyTree) readManifest(ctx context.Context, relative string, expected connectedTrailPackageEntry) ([]byte, error) {
	if expected.directory || expected.size <= 0 || expected.size > marketplaceCacheMaxBodyBytes || expected.digest == "" {
		return nil, errors.New("installed Trail dependency metadata is missing or oversized")
	}
	physical := filepath.Join(tree.root, filepath.FromSlash(relative))
	var raw []byte
	err := withConnectedTrailPath(ctx, physical, false, func(h windows.Handle) (retErr error) {
		identity, err := serenaTreeHandleIdentity(h, nil)
		if err != nil || identity.Directory || identity.Links != 1 || identity.Bytes != expected.size {
			return errors.Join(errors.New("installed Trail dependency metadata changed after inventory"), err)
		}
		file, err := duplicateConnectedTrailReadFile(h, physical)
		if err != nil {
			return err
		}
		defer func() { retErr = errors.Join(retErr, file.Close()) }()
		raw, err = io.ReadAll(io.NewSectionReader(file, 0, expected.size))
		if err != nil || !connectedTrailManifestMatches(raw, expected) {
			return errors.Join(errors.New("installed Trail dependency metadata failed inventory digest verification"), err)
		}
		return ctx.Err()
	})
	return raw, err
}

func connectedTrailManifestMatches(raw []byte, expected connectedTrailPackageEntry) bool {
	if len(raw) == 0 || expected.directory || int64(len(raw)) != expected.size {
		return false
	}
	digest := sha256.Sum256(raw)
	return hex.EncodeToString(digest[:]) == expected.digest
}
