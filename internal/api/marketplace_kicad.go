package api

import (
	"maps"
	"path"
	"strings"

	"mcp-local-hub/internal/config"
)

const (
	kiCadProduct                  = "KiCad"
	kiCadExecutable               = "kicad-cli.exe"
	kiCadPublishedProbeLayout     = `/Program Files/` + kiCadProduct + `/`
	kiCadPublishedProbeLeaf       = `/bin/` + kiCadExecutable
	kiCadCLIEnvironment           = "KICAD_MCP_KICAD_CLI"
	kiCadInteroperableEnvironment = "KICAD_CLI_PATH"
	kiCadMarketplaceRepo          = "https://github.com/oaslananka/kicad-mcp-pro"
	kiCadMarketplaceRepoAlias     = "https://github.com/oaslananka/kicad-mcp"
)

// GitHub redirects the former repository URL to the current upstream. Keep it
// accepted for default-registry catalogs cached before the rename.
func kiCadMarketplaceSourceRepo(repo string) bool {
	return repo == kiCadMarketplaceRepo || repo == kiCadMarketplaceRepoAlias
}

// The fallback is part of the curated KiCad entry's activation. An identical
// glob in a different entry or manifest keeps its ordinary literal-root meaning.
func kiCadMarketplaceInstallGlob(e *MarketplaceEntry) string {
	if e == nil || !e.fromDefaultRegistry || e.ID != "kicad" || e.Transport != "stdio" ||
		e.VendoredSource == nil || !kiCadMarketplaceSourceRepo(e.VendoredSource.Repo) || e.InstallProbe == nil ||
		(e.Availability != config.AvailabilityWatch && e.Availability != config.AvailabilityDisabledUntilProbe) {
		return ""
	}
	for _, glob := range e.InstallProbe.FileGlobs {
		normalized := strings.ReplaceAll(glob, `\`, `/`)
		const drivePrefixLength = 2 // Windows drive letter plus colon.
		if len(normalized) <= drivePrefixLength+len(kiCadPublishedProbeLayout)+len(kiCadPublishedProbeLeaf) ||
			normalized[1] != ':' || !config.IsAbsolutePathShape(normalized) {
			continue
		}
		layout := normalized[drivePrefixLength : drivePrefixLength+len(kiCadPublishedProbeLayout)]
		leaf := normalized[len(normalized)-len(kiCadPublishedProbeLeaf):]
		if !strings.EqualFold(layout, kiCadPublishedProbeLayout) || !strings.EqualFold(leaf, kiCadPublishedProbeLeaf) {
			continue
		}
		selector := normalized[drivePrefixLength+len(layout) : len(normalized)-len(leaf)]
		if strings.IndexFunc(selector, func(r rune) bool {
			return (r < '0' || r > '9') && !strings.ContainsRune("[]^-*?", r)
		}) < 0 {
			if _, err := path.Match(selector, ""); err == nil {
				return glob
			}
		}
	}
	return ""
}

type kiCadInstallBinding struct {
	path   string
	envKey string
}

func (b kiCadInstallBinding) project(e *MarketplaceEntry, marker string) *MarketplaceEntry {
	entry := *e
	entry.Env = make(map[string]string, len(e.Env)+2)
	maps.Copy(entry.Env, e.Env)
	if strings.EqualFold(b.envKey, kiCadCLIEnvironment) {
		// Replace any alternate casing of the canonical key on Windows.
		delete(entry.Env, b.envKey)
	} else {
		entry.Env[b.envKey] = b.path
	}
	// The provider checks the canonical key first. Bind it even when the
	// selected path came from the alias so inherited values cannot shadow it.
	entry.Env[kiCadCLIEnvironment] = b.path
	probe := *e.InstallProbe
	probe.Files = append(append([]string(nil), probe.Files...), b.path)
	probe.FileGlobs = nil
	for _, glob := range e.InstallProbe.FileGlobs {
		if glob != marker {
			probe.FileGlobs = append(probe.FileGlobs, glob)
		}
	}
	entry.InstallProbe = &probe
	return &entry
}
