package api

import (
	"context"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"
)

const projectProviderNPMRegistry = "https://registry.npmjs.org"

// npm metadata supplies an exact SemVer. Ranges, tags and abbreviated versions
// cannot identify an immutable tarball.
var projectProviderNPMReleaseVersion = regexp.MustCompile(
	"^(0|[1-9][0-9]*)\\.(0|[1-9][0-9]*)\\.(0|[1-9][0-9]*)" +
		"(?:-(?:0|[1-9][0-9]*|[0-9]*[A-Za-z-][0-9A-Za-z-]*)(?:\\.(?:0|[1-9][0-9]*|[0-9]*[A-Za-z-][0-9A-Za-z-]*))*)?" +
		"(?:\\+[0-9A-Za-z-]+(?:\\.[0-9A-Za-z-]+)*)?$",
)

// projectProviderRelease is the registry's release observation for one install
// attempt. binPath is relative to the package root.
type projectProviderRelease struct {
	name, version, bin, binPath, tarball, integrity string
	digest                                          [sha512.Size]byte
}

// resolveOfficialProjectProviderRelease accepts an entry from V3 catalog
// selection. The approved identity is mapped to one fresh, direct public GET.
func resolveOfficialProjectProviderRelease(ctx context.Context, client *http.Client, entry MarketplaceEntry) (*projectProviderRelease, error) {
	name, bin, official := projectProviderOfficialPackage(entry.Service)
	if !official || entry.ID != entry.Service || entry.Kind != MarketplaceProjectProviderKind || entry.Package == nil ||
		*entry.Package != (MarketplaceProjectPackage{Manager: "npm", Name: name, Bin: bin, Channel: "latest"}) {
		return nil, errors.New("PROJECT_PROVIDER_OFFICIAL_PACKAGE_MISMATCH")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	metadataURL := projectProviderNPMRegistry + "/" + strings.Replace(name, "/", "%2f", 1) + "/latest"
	metadataClient := &http.Client{}
	// Reuse the guarded direct transport without inherited proxy credentials,
	// cookies or redirect policy. A private caller can inject a test transport.
	if client != nil {
		metadataClient.Timeout = client.Timeout
		metadataClient.Transport = client.Transport
	}
	switch transport := metadataClient.Transport.(type) {
	case nil:
		guarded := newMarketplaceFetchTransportWithResolver(nil, true)
		defer guarded.CloseIdleConnections()
		metadataClient.Transport = guarded
	case *marketplaceFetchTransport:
		metadataClient.Transport = transport.direct
	}
	metadataClient.Transport = projectProviderMetadataTransport{metadataClient.Transport}

	fetchCtx, cancel := context.WithTimeout(ctx, marketplaceHTTPTimeout)
	defer cancel()
	var effectiveURL string
	result, err := marketplaceFetchWithClient(fetchCtx, metadataClient, metadataURL, "", nil, &effectiveURL)
	if err != nil {
		return nil, fmt.Errorf("resolve official npm release: %w", err)
	}
	if result.Status != http.StatusOK || effectiveURL != metadataURL {
		return nil, errors.New("official npm registry did not return fresh release metadata")
	}
	return parseProjectProviderRelease(result.Body, name, bin)
}

type projectProviderMetadataTransport struct {
	http.RoundTripper
}

func (t projectProviderMetadataTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.RoundTripper.RoundTrip(req)
	if resp != nil && resp.StatusCode >= 300 && resp.StatusCode < 400 {
		// net/http parses Location before consulting CheckRedirect. Keep the
		// status for the fetch error, without parsing or following the URL.
		resp.Header.Del("Location")
	}
	return resp, err
}
func parseProjectProviderRelease(raw []byte, name, bin string) (*projectProviderRelease, error) {
	release, fields, err := parseOfficialNPMRelease(raw, name)
	if err != nil {
		return nil, err
	}
	bins, err := marketplaceProviderObjectFields(fields["bin"])
	if err != nil || bin == "" || json.Unmarshal(bins[bin], &release.binPath) != nil || !validProjectProviderReleaseBinPath(release.binPath) {
		return nil, errors.New("official npm release metadata has no valid public bin")
	}
	for key := range bins {
		if key != bin && strings.EqualFold(key, bin) {
			return nil, errors.New("official npm release metadata has ambiguous public bins")
		}
	}
	release.bin = bin
	return release, nil
}

// Generic dependencies do not need a public bin. The registry origin, exact
// package identity and one canonical SHA-512 integrity apply to every release.
func parseOfficialNPMRelease(raw []byte, name string) (*projectProviderRelease, map[string]json.RawMessage, error) {
	if !utf8.Valid(raw) || !json.Valid(raw) {
		return nil, nil, errors.New("official npm release metadata is not a single JSON document")
	}
	fields, err := marketplaceProviderObjectFields(raw)
	if err != nil {
		return nil, nil, errors.New("official npm release metadata is ambiguous or malformed")
	}

	release := &projectProviderRelease{}
	if !projectProviderNPMPackageName.MatchString(name) || json.Unmarshal(fields["name"], &release.name) != nil || release.name != name ||
		json.Unmarshal(fields["version"], &release.version) != nil || !projectProviderNPMReleaseVersion.MatchString(release.version) {
		return nil, nil, errors.New("official npm release metadata has the wrong package name or an invalid version")
	}

	dist, err := marketplaceProviderObjectFields(fields["dist"])
	tarballURL := projectProviderNPMRegistry + "/" + name + "/-/" + path.Base(name) + "-" + release.version + ".tgz"
	if err != nil || json.Unmarshal(dist["tarball"], &release.tarball) != nil || release.tarball != tarballURL {
		return nil, nil, errors.New("official npm release metadata has an invalid tarball URL")
	}
	if json.Unmarshal(dist["integrity"], &release.integrity) != nil {
		return nil, nil, errors.New("official npm release metadata has invalid integrity")
	}
	encoded, sha512Integrity := strings.CutPrefix(release.integrity, "sha512-")
	digest, err := base64.StdEncoding.Strict().DecodeString(encoded)
	if !sha512Integrity || err != nil || len(digest) != len(release.digest) || base64.StdEncoding.EncodeToString(digest) != encoded {
		return nil, nil, errors.New("official npm release metadata requires one canonical SHA-512 integrity value")
	}
	copy(release.digest[:], digest)
	return release, fields, nil
}

func validProjectProviderReleaseBinPath(binPath string) bool {
	if binPath == "." || strings.ContainsAny(binPath, "\\:*?\"<>|") {
		return false
	}
	if _, err := filepath.Localize(binPath); err != nil {
		return false
	}
	if _, unsafe := firstUnsafeMarketplaceTextRune(binPath); unsafe {
		return false
	}
	for part := range strings.SplitSeq(binPath, "/") {
		if rejectWindowsReservedManifestName(part) != nil {
			return false
		}
	}
	return true
}
