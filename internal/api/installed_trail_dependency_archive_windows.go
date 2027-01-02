package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
)

// readConnectedDependencyRelease reads the exact official npm release of
// the package identified by name and version. A caller derives that identity
// independently of the installed folder name and supplies the distribution's
// operation publisher client. The returned manifest is the original member.
func readConnectedDependencyRelease(ctx context.Context, client *http.Client, name, version string) (map[string]connectedTrailPackageEntry, []byte, error) {
	metadata, err := fetchConnectedNPMReleaseMetadata(ctx, client, name, version)
	if err != nil {
		return nil, nil, fmt.Errorf("fetch exact dependency metadata: %w", err)
	}
	release, _, err := parseOfficialNPMRelease(metadata, name)
	if err != nil || release.version != version {
		return nil, nil, errors.Join(err, errors.New("official npm metadata differs from the requested dependency release"))
	}
	raw, err := fetchConnectedTrailOfficial(ctx, client, release.tarball)
	if err != nil {
		return nil, nil, fmt.Errorf("fetch exact dependency tarball: %w", err)
	}
	entries, manifest, err := readConnectedNPMArchive(ctx, raw, release, "")
	if err != nil {
		return nil, nil, fmt.Errorf("verify exact dependency tarball: %w", err)
	}
	return entries, manifest, nil
}
