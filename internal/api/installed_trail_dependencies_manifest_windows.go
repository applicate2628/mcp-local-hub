package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/Masterminds/semver/v3"
)

type connectedTrailDependencyRelease struct {
	name, version string
}

type connectedTrailDependencyEdge struct {
	slot, name, selector string
	optional, peer       bool
}

type connectedTrailDependencyManifest struct {
	release connectedTrailDependencyRelease
	edges   []connectedTrailDependencyEdge
	bins    map[string]string
}

func connectedTrailDependencyIdentity(fields map[string]json.RawMessage) (connectedTrailDependencyRelease, error) {
	var id connectedTrailDependencyRelease
	if json.Unmarshal(fields["name"], &id.name) != nil || !projectProviderNPMPackageName.MatchString(id.name) ||
		json.Unmarshal(fields["version"], &id.version) != nil || !projectProviderNPMReleaseVersion.MatchString(id.version) {
		return id, errors.New("installed Trail dependency lacks an exact npm release identity")
	}
	if _, err := semver.StrictNewVersion(id.version); err != nil {
		return id, err
	}
	return id, nil
}

func parseConnectedTrailDependencyManifest(raw []byte) (connectedTrailDependencyManifest, error) {
	var result connectedTrailDependencyManifest
	fields, err := projectProviderNPMObjectFields(raw)
	if err != nil {
		return result, err
	}
	result.release, err = connectedTrailDependencyIdentity(fields)
	if err != nil {
		return result, err
	}
	dependencies, err := connectedTrailStringMembers(fields["dependencies"])
	if err != nil {
		return result, fmt.Errorf("invalid dependencies: %w", err)
	}
	optional, err := connectedTrailStringMembers(fields["optionalDependencies"])
	if err != nil {
		return result, fmt.Errorf("invalid optional dependencies: %w", err)
	}
	peers, err := connectedTrailStringMembers(fields["peerDependencies"])
	if err != nil {
		return result, fmt.Errorf("invalid peer dependencies: %w", err)
	}
	optionalPeers, err := connectedTrailOptionalPeers(fields["peerDependenciesMeta"])
	if err != nil {
		return result, fmt.Errorf("invalid peer dependency metadata: %w", err)
	}
	for slot, spec := range dependencies {
		if _, overrides := optional[slot]; !overrides {
			result.edges = append(result.edges, connectedTrailDependencyEdge{slot: slot, selector: spec})
		}
	}
	for slot, spec := range optional {
		result.edges = append(result.edges, connectedTrailDependencyEdge{slot: slot, selector: spec, optional: true})
	}
	for slot, spec := range peers {
		result.edges = append(result.edges, connectedTrailDependencyEdge{slot: slot, selector: spec, optional: optionalPeers[slot], peer: true})
	}
	slices.SortFunc(result.edges, func(a, b connectedTrailDependencyEdge) int {
		if order := strings.Compare(a.slot, b.slot); order != 0 {
			return order
		}
		if a.peer == b.peer {
			return 0
		}
		if a.peer {
			return 1
		}
		return -1
	})
	for i := range result.edges {
		edge := &result.edges[i]
		edge.name = edge.slot
		if ref, alias := strings.CutPrefix(edge.selector, "npm:"); alias {
			edge.name, edge.selector = ref, "*"
			if at := strings.LastIndexByte(ref, '@'); at > 0 {
				edge.name, edge.selector = ref[:at], ref[at+1:]
			}
		}
		if !connectedTrailDependencySlot(edge.slot) || !projectProviderNPMPackageName.MatchString(edge.name) {
			return result, errors.New("unsupported Trail dependency package name or alias")
		}
	}
	result.bins, err = connectedTrailDependencyBins(fields["bin"], result.release.name)
	return result, err
}

func connectedTrailDependencySlot(name string) bool {
	if !projectProviderNPMPackageName.MatchString(name) {
		return false
	}
	parts := strings.Split(name, "/")
	return parts[len(parts)-1] != "node_modules"
}

func connectedTrailStringMembers(raw []byte) (map[string]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	fields, err := projectProviderNPMObjectFields(raw)
	if err != nil {
		return nil, err
	}
	values := make(map[string]string, len(fields))
	for name, raw := range fields {
		var value *string
		if json.Unmarshal(raw, &value) != nil || value == nil {
			return nil, errors.New("expected string field")
		}
		values[name] = *value
	}
	return values, nil
}

func connectedTrailOptionalPeers(raw []byte) (map[string]bool, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	fields, err := projectProviderNPMObjectFields(raw)
	if err != nil {
		return nil, err
	}
	optional := make(map[string]bool, len(fields))
	for name, raw := range fields {
		meta, err := projectProviderNPMObjectFields(raw)
		if err != nil {
			return nil, err
		}
		if flag, present := meta["optional"]; present {
			var value *bool
			if json.Unmarshal(flag, &value) != nil || value == nil {
				return nil, errors.New("expected boolean peer optional flag")
			}
			optional[name] = *value
		}
	}
	return optional, nil
}

func connectedTrailDependencyBins(raw []byte, name string) (map[string]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var single *string
	var bins map[string]string
	if json.Unmarshal(raw, &single) == nil && single != nil {
		if _, unscoped, ok := strings.Cut(name, "/"); ok {
			name = unscoped
		}
		bins = map[string]string{name: *single}
	} else {
		var err error
		bins, err = connectedTrailStringMembers(raw)
		if err != nil {
			return nil, fmt.Errorf("invalid dependency bin declaration: %w", err)
		}
	}
	for name, target := range bins {
		target = strings.TrimPrefix(target, "./")
		if !projectProviderArchiveComponent(name) || !projectProviderArchivePath(target) || path.Clean(target) != target {
			return nil, errors.New("unsupported dependency bin declaration")
		}
		bins[name] = target
	}
	return bins, nil
}

var connectedTrailNPMRangeVersion = regexp.MustCompile(`^v?(?:0|[1-9][0-9]*|[xX*])(?:\.(?:0|[1-9][0-9]*|[xX*])){0,2}(?:-[0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*)?(?:\+[0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*)?$`)

// npm stable ranges supported here are exact/partial, wildcard, caret, tilde,
// comparator sets, hyphen ranges and unions. The guard excludes npm tags and
// non-registry descriptors as well as Masterminds-only constraint syntax.
func connectedTrailDependencyVersionMatches(selector, installed string) (bool, error) {
	version, err := semver.StrictNewVersion(installed)
	if err != nil {
		return false, err
	}
	selector = strings.TrimSpace(selector)
	if selector == "" {
		selector = "*"
	}
	for _, alternative := range strings.Split(selector, "||") {
		fields := strings.Fields(alternative)
		if len(fields) == 3 && fields[1] == "-" && connectedTrailNPMRangeVersion.MatchString(fields[0]) && connectedTrailNPMRangeVersion.MatchString(fields[2]) {
			continue
		}
		if len(fields) == 0 {
			return false, errors.New("empty npm range alternative is unsupported")
		}
		for i := 0; i < len(fields); i++ {
			value := fields[i]
			for _, prefix := range []string{"<=", ">=", "<", ">", "=", "^", "~"} {
				if rest, ok := strings.CutPrefix(value, prefix); ok {
					value = rest
					if value == "" && i+1 < len(fields) {
						i++
						value = fields[i]
					}
					break
				}
			}
			if !connectedTrailNPMRangeVersion.MatchString(value) {
				return false, errors.New("unsupported npm dependency range")
			}
		}
	}
	if version.Prerelease() != "" {
		// npm admits a prerelease via a comparator set only if that set opts
		// into the same version tuple. Accept exact prerelease pins, and keep
		// other prerelease combinations pending until their rules are qualified.
		exact, err := semver.StrictNewVersion(strings.TrimSpace(strings.TrimPrefix(selector, "=")))
		if err != nil {
			return false, errors.New("npm prerelease ranges require an exact prerelease pin")
		}
		return version.Equal(exact), nil
	}
	constraint, err := semver.NewConstraint(selector)
	if err != nil {
		return false, err
	}
	return constraint.Check(version), nil
}
