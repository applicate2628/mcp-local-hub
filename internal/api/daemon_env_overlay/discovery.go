package daemon_env_overlay

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/api/binary_discovery"
	"mcp-local-hub/internal/config"
)

// SeedInstalledOverlay refreshes the canonical state file after a successful
// server install. Explicit GUI refresh propagates errors to its caller, while
// the installation owner records them as post-commit warnings.
func SeedInstalledOverlay(ctx context.Context, manifest *config.ServerManifest, daemonFilter string) error {
	if len(manifest.RequiredBinaries) == 0 {
		return nil
	}
	state, err := api.DaemonStateDir()
	if err != nil {
		return err
	}
	return SeedFromDiscovery(ctx, []*config.ServerManifest{manifest}, filepath.Join(state, "daemon-env-overrides.yaml"), nil, daemonFilter)
}

// SeedFromDiscovery refreshes server-level daemon paths. Language binaries
// participate in discovery diagnostics but belong to registered workspaces.
// An incomplete scan must never replace complete rows with partial results.
func SeedFromDiscovery(ctx context.Context, manifests []*config.ServerManifest, overlayPath string, hints []string, daemonFilter string) error {
	return seedFromDiscovery(ctx, manifests, overlayPath, hints, daemonFilter, binary_discovery.CompleteDefaultHints)
}

func seedFromDiscovery(ctx context.Context, manifests []*config.ServerManifest, overlayPath string, hints []string, daemonFilter string, defaultHints func() ([]string, error)) error {
	// Collect the union of required binaries across manifests. The
	// per-binary discovery walk is shared (same hints, same result map)
	// so each binary is walked once regardless of how many manifests
	// declared it.
	binaryToServers := map[string][]string{}
	for _, m := range manifests {
		if m == nil {
			continue
		}
		for _, b := range m.RequiredBinaries {
			binaryToServers[b] = append(binaryToServers[b], m.Name)
		}
		for _, lang := range m.Languages {
			for _, b := range lang.RequiredBinaries {
				binaryToServers[b] = append(binaryToServers[b], m.Name)
			}
		}
	}
	if len(binaryToServers) == 0 {
		// No required_binaries declared; nothing to seed.
		return nil
	}

	allBinaries := make([]string, 0, len(binaryToServers))
	for b := range binaryToServers {
		allBinaries = append(allBinaries, b)
	}
	sort.Strings(allBinaries) // deterministic discovery order

	start := time.Now()
	err := ctx.Err()
	if err == nil && hints == nil {
		hints, err = defaultHints()
	}
	var found map[string]string
	if err == nil {
		found, err = binary_discovery.Discover(ctx, allBinaries, hints)
	}
	summary := map[string]any{
		"scan_duration_ms": time.Since(start).Milliseconds(),
		"manifest_count":   len(manifests),
		"binary_count":     len(allBinaries),
	}
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		summary["error"] = err.Error()
		_ = api.LogHubMcpEvent("warn", "binary-discovery-failed", summary)
		return fmt.Errorf("binary discovery scan: %w", err)
	}
	hits := 0
	for _, b := range allBinaries {
		if found[b] != "" {
			hits++
			continue
		}
		_ = api.LogHubMcpEvent("warn", "binary-discovery-missing", map[string]any{
			"binary":        b,
			"servers":       dedupeStrings(binaryToServers[b]),
			"scanned_hints": len(hints),
		})
	}
	summary["hits"] = hits
	summary["misses"] = len(allBinaries) - hits
	_ = api.LogHubMcpEvent("info", "binary-discovery-ran", summary)

	// Use deterministic binary order regardless of manifest iteration order.
	// Build the complete replacement before taking the overlay lock, so a
	// refresh also drops stale auto-discovered directories from earlier scans.
	byTask := map[string][]string{}
	for _, m := range manifests {
		if m == nil || len(m.RequiredBinaries) == 0 {
			continue
		}
		for _, daemon := range manifestDaemonNamesForOverlay(m) {
			if daemonFilter != "" && daemon != daemonFilter {
				continue
			}
			key := NormalizeOverlayKey(fmt.Sprintf("mcp-local-hub-%s-%s", m.Name, daemon))
			// A completed scan with zero matches is still an observation
			// about this daemon. Keep its scope even without any hits.
			if _, ok := byTask[key]; !ok {
				byTask[key] = nil
			}
			for _, binary := range m.RequiredBinaries {
				if found[binary] != "" && !slices.Contains(byTask[key], binary) {
					byTask[key] = append(byTask[key], binary)
				}
			}
		}
	}
	if len(byTask) == 0 {
		return nil
	}
	// Use the existing mutator rollback contract for a successful no-op:
	// a first scan with no matches must not create an empty overlay.
	unchanged := errors.New("discovery made no overlay changes")
	err = WriteOverlay(overlayPath, func(o *Overlay) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		now := time.Now().UTC().Format(time.RFC3339Nano)
		changed := false
		for key, binaries := range byTask {
			row := o.Daemons[key]
			// A hand-authored PATH can predate the source field. Only an
			// automatic row grants authority to replace an existing PATH.
			_, _, hasPath := lookupLogicalPath(row.Env)
			if row.Source == "operator" || (hasPath && row.Source != "auto-discovery") {
				for _, binary := range binaries {
					_ = api.LogHubMcpEvent("info", "daemon-env-overlay-skipped-operator-override", map[string]any{"task_name": key, "binary": binary})
				}
				continue
			}
			if len(binaries) == 0 && !hasPath {
				continue
			}
			for k := range row.Env {
				if isPathKey(k) {
					delete(row.Env, k)
					changed = true
				}
			}
			if len(binaries) == 0 {
				if len(row.Env) == 0 {
					delete(o.Daemons, key)
					changed = true
				}
				continue
			}
			changed = true
			sort.Strings(binaries)
			dirs := make([]string, 0, len(binaries)+1)
			for _, binary := range binaries {
				dir := filepath.Dir(found[binary])
				if !slices.Contains(dirs, dir) {
					dirs = append(dirs, dir)
				}
			}
			if row.Env == nil {
				row.Env = map[string]string{}
			}
			// POSIX processes require the exact uppercase spelling.
			row.Env["PATH"] = strings.Join(append(dirs, parentPathToken), string(os.PathListSeparator))
			row.Source = "auto-discovery"
			row.DiscoveredAt = now
			o.Daemons[key] = row
		}
		if !changed {
			return unchanged
		}
		return nil
	})
	if errors.Is(err, unchanged) {
		return nil
	}
	return err
}

// manifestDaemonNamesForOverlay returns the daemon-name strings that the
// install pipeline uses for SupervisorDaemon.TaskName construction. For
// a manifest with no Daemons entries, the convention is a single
// "default" daemon (mirrors install.go's task-name derivation).
func manifestDaemonNamesForOverlay(m *config.ServerManifest) []string {
	if m == nil {
		return nil
	}
	if len(m.Daemons) == 0 {
		return []string{"default"}
	}
	out := make([]string, 0, len(m.Daemons))
	seen := map[string]struct{}{}
	for _, d := range m.Daemons {
		name := d.Name
		if name == "" {
			name = "default"
		}
		if _, dup := seen[name]; dup {
			continue
		}
		seen[name] = struct{}{}
		out = append(out, name)
	}
	return out
}

// dedupeStrings keeps the first occurrence of each input string and
// preserves order. Used for the binary-discovery-missing event's
// "servers" field so an operator sees each server name once.
func dedupeStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := map[string]struct{}{}
	out := make([]string, 0, len(in))
	for _, s := range in {
		if _, dup := seen[s]; dup {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	return out
}
