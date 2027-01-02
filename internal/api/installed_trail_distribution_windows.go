package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
)

const connectedTrailPublicBin = "dist/bin/trail.js"

// verifyConnectedTrailDistribution qualifies the physical Node executable and
// every file shipped in the exact official Trail package. Installed third-party
// node_modules have a separate local currentness check, with no publisher
// provenance claim. The returned check rereads the same paths and contents
// without another network request. It does not pin paths across a later launch.
func verifyConnectedTrailDistribution(ctx context.Context, nodeExecutable, installation, version string) (func(context.Context) error, error) {
	transport := newMarketplaceFetchTransportWithResolver(nil, true)
	defer transport.CloseIdleConnections()
	// Use the direct dial guard and normal system TLS verification regardless
	// of the process-wide default client's custom TLS or proxy settings.
	transport.direct.TLSClientConfig = nil
	transport.direct.DisableKeepAlives = true
	return verifyConnectedTrailDistributionWithClient(ctx, nodeExecutable, installation, version, transport)
}

func verifyConnectedTrailDistributionWithClient(ctx context.Context, nodeExecutable, installation, version string, transport http.RoundTripper) (func(context.Context) error, error) {
	if !strings.EqualFold(filepath.Base(nodeExecutable), "node.exe") || !connectedTrailPhysicalPath(installation) ||
		!projectProviderNPMReleaseVersion.MatchString(version) || transport == nil {
		return nil, errors.New("connected Trail distribution identity is incomplete")
	}
	node, err := readConnectedTrailNode(ctx, nodeExecutable)
	if err != nil {
		return nil, fmt.Errorf("inspect physical Node executable: %w", err)
	}
	client := &http.Client{
		Transport: projectProviderMetadataTransport{transport},
		Timeout:   marketplaceHTTPTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	nodeURL := "https://nodejs.org/dist/v" + node.version + "/SHASUMS256.txt"
	sums, err := fetchConnectedTrailOfficial(ctx, client, nodeURL)
	if err != nil {
		return nil, fmt.Errorf("fetch official Node checksums: %w", err)
	}
	expected, err := connectedTrailNodeChecksum(sums, node.platform+"/node.exe")
	if err != nil || expected != node.digest {
		return nil, errors.Join(err, errors.New("installed Node executable does not match the official release checksum"))
	}

	name, bin, _ := projectProviderOfficialPackage("trail")
	metadataURL := projectProviderNPMRegistry + "/" + strings.Replace(name, "/", "%2f", 1) + "/" + url.PathEscape(version)
	metadata, err := fetchConnectedTrailOfficial(ctx, client, metadataURL)
	if err != nil {
		return nil, fmt.Errorf("fetch official Trail package metadata: %w", err)
	}
	release, err := parseProjectProviderRelease(metadata, name, bin)
	if err != nil || release.version != version || release.binPath != connectedTrailPublicBin {
		return nil, errors.Join(err, errors.New("official Trail release differs from the selected version or entry point"))
	}
	archive, err := fetchConnectedTrailOfficial(ctx, client, release.tarball)
	if err != nil {
		return nil, fmt.Errorf("fetch official Trail package archive: %w", err)
	}
	published, err := readConnectedTrailArchive(ctx, archive, release)
	if err != nil {
		return nil, fmt.Errorf("verify official Trail package contents: %w", err)
	}
	local, err := readConnectedTrailPackage(ctx, installation, published)
	if err != nil {
		return nil, fmt.Errorf("verify installed Trail package contents: %w", err)
	}
	revalidate := func(ctx context.Context) error {
		currentNode, err := readConnectedTrailNode(ctx, nodeExecutable)
		if err != nil || currentNode != node {
			return errors.Join(err, errors.New("verified Node executable changed"))
		}
		currentLocal, err := readConnectedTrailPackage(ctx, installation, published)
		if err != nil {
			return fmt.Errorf("recheck verified Trail package: %w", err)
		}
		if currentLocal != local {
			return errors.New("installed Trail dependency inventory changed")
		}
		return ctx.Err()
	}
	// Network retrieval can outlast the first executable observation. Do not
	// issue a result based on an executable changed during those requests.
	currentNode, err := readConnectedTrailNode(ctx, nodeExecutable)
	if err != nil || currentNode != node {
		return nil, errors.Join(err, errors.New("verified Node executable changed"))
	}
	return revalidate, ctx.Err()
}

func fetchConnectedTrailOfficial(ctx context.Context, client *http.Client, address string) ([]byte, error) {
	var effectiveURL string
	result, err := marketplaceFetchWithClient(ctx, client, address, "", nil, &effectiveURL)
	if err != nil {
		return nil, err
	}
	if result.Status != http.StatusOK || effectiveURL != address {
		return nil, errors.New("official distribution did not return a fresh direct response")
	}
	return result.Body, nil
}

func connectedTrailNodeChecksum(raw []byte, target string) (string, error) {
	var digest string
	for line := range strings.SplitSeq(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 || strings.TrimPrefix(fields[len(fields)-1], "*") != target {
			continue
		}
		if len(fields) != 2 || digest != "" {
			return "", errors.New("official Node checksum entry is ambiguous")
		}
		decoded, err := hex.DecodeString(fields[0])
		if err != nil || len(decoded) != sha256.Size {
			return "", errors.New("official Node checksum entry is invalid")
		}
		digest = hex.EncodeToString(decoded)
	}
	if digest == "" {
		return "", errors.New("official checksum list has no matching Node executable")
	}
	return digest, nil
}
