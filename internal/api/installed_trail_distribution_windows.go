package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
)

const connectedTrailPublicBin = "dist/bin/trail.js"

// verifyConnectedTrailDistribution qualifies physical Node and every reachable
// dependency against its exact publisher inventory. Generated package-manager
// files are checked for local currentness and excluded from the module paths.
func verifyConnectedTrailDistribution(ctx context.Context, nodeExecutable, installation, version string) (*connectedTrailDistributionProof, error) {
	transport := newMarketplaceFetchTransportWithResolver(nil, true)
	defer transport.CloseIdleConnections()
	// Use the direct dial guard and normal system TLS verification regardless
	// of the process-wide default client's custom TLS or proxy settings.
	transport.direct.TLSClientConfig = nil
	transport.direct.DisableKeepAlives = true
	return verifyConnectedTrailDistributionWithClient(ctx, nodeExecutable, installation, version, transport)
}

func verifyConnectedTrailDistributionWithClient(ctx context.Context, nodeExecutable, installation, version string, transport http.RoundTripper) (*connectedTrailDistributionProof, error) {
	if !strings.EqualFold(filepath.Base(nodeExecutable), "node.exe") || !connectedTrailPhysicalPath(installation) ||
		!projectProviderNPMReleaseVersion.MatchString(version) || transport == nil {
		return nil, errors.New("connected Trail distribution identity is incomplete")
	}
	node, err := readConnectedTrailNode(ctx, nodeExecutable)
	if err != nil {
		return nil, fmt.Errorf("inspect physical Node executable: %w", err)
	}
	client := newConnectedTrailPublisherClient(transport)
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
	metadata, err := fetchConnectedNPMReleaseMetadata(ctx, client, name, version)
	if err != nil {
		return nil, fmt.Errorf("fetch official Trail package metadata: %w", err)
	}
	release, err := parseProjectProviderRelease(metadata, name, bin)
	if err != nil || release.version != version || release.binPath != connectedTrailPublicBin {
		return nil, errors.Join(err, errors.New("official Trail release differs from the selected version or entry point"))
	}
	published, err := fetchConnectedTrailArchive(ctx, client, release)
	if err != nil {
		return nil, fmt.Errorf("verify official Trail package contents: %w", err)
	}
	local, paths, err := qualifyConnectedTrailDependencies(ctx, installation, published,
		connectedTrailDependencyRelease{name: name, version: version},
		func(ctx context.Context, name, version string) (map[string]connectedTrailPackageEntry, []byte, error) {
			return readConnectedDependencyRelease(ctx, client, name, version)
		})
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
	// Publisher requests can outlast the first local inventory. Issue proof
	// only after the executable and full package still match that inventory.
	if err := revalidate(ctx); err != nil {
		return nil, err
	}
	return &connectedTrailDistributionProof{revalidate: revalidate, files: paths}, nil
}

// The operation uses one publisher client for Node, Trail and dependencies.
// Its direct transport is supplied by the distribution owner. Redirects,
// cookies and unbounded requests are unavailable through this client.
func newConnectedTrailPublisherClient(transport http.RoundTripper) *http.Client {
	return &http.Client{
		Transport: projectProviderMetadataTransport{transport},
		Timeout:   marketplaceHTTPTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func fetchConnectedNPMReleaseMetadata(ctx context.Context, client *http.Client, name, version string) ([]byte, error) {
	if !projectProviderNPMPackageName.MatchString(name) || !projectProviderNPMReleaseVersion.MatchString(version) {
		return nil, errors.New("official npm release requires an exact package name and version")
	}
	address := projectProviderNPMRegistry + "/" + strings.Replace(name, "/", "%2f", 1) + "/" + url.PathEscape(version)
	return fetchConnectedTrailOfficial(ctx, client, address)
}

func fetchConnectedTrailOfficial(ctx context.Context, client *http.Client, address string) ([]byte, error) {
	var body []byte
	err := consumeConnectedTrailOfficial(ctx, client, address, func(source io.Reader) error {
		var err error
		body, err = readBoundedMarketplaceBody(source)
		return err
	})
	return body, err
}

func consumeConnectedTrailOfficial(ctx context.Context, client *http.Client, address string, consume func(io.Reader) error) error {
	if ctx == nil || client == nil || client.Transport == nil {
		return errors.New("official distribution requires an operation publisher client and context")
	}
	result, err := marketplaceConsumeWithClient(ctx, client, address, "", nil, true, func(body io.Reader, finalURL string) error {
		if finalURL != address {
			return errors.New("official distribution did not return a fresh direct response")
		}
		return consume(body)
	})
	if err != nil {
		return err
	}
	if result.Status != http.StatusOK {
		return errors.New("official distribution did not return a fresh direct response")
	}
	return nil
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
