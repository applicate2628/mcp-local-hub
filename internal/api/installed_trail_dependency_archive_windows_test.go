package api

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"os"
	"strings"
	"testing"

	"mcp-local-hub/internal/hubtemp"
)

const dependencyArchiveManifest = "{\n  \"name\": \"@fixture/module\", \"version\": \"1.2.3\"\n}\n"

func TestReadConnectedDependencyReleaseExactScopedPackage(t *testing.T) {
	isolateConnectedNPMScratch(t)
	const archiveRoot = "published-content/"
	const support = "lib/index.js"
	const payload = "export const example = true;\n"
	archive := dependencyArchiveFixture(t,
		archiveRoot+"package.json", dependencyArchiveManifest,
		archiveRoot+support, payload,
	)
	wantMetadataURL := projectProviderNPMRegistry + "/@fixture%2fmodule/1.2.3"
	wantTarballURL := projectProviderNPMRegistry + "/@fixture/module/-/module-1.2.3.tgz"
	metadata := dependencyReleaseMetadata(archive, wantTarballURL, "1.2.3")
	var requests []string
	client := newConnectedTrailPublisherClient(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		requests = append(requests, req.URL.String())
		if req.Method != http.MethodGet || req.Header.Get("Accept-Encoding") != "identity" || req.Header.Get("Cache-Control") != "no-cache, no-store" {
			t.Errorf("unexpected official request: %s %q", req.Method, req.Header)
		}
		switch req.URL.String() {
		case wantMetadataURL:
			return projectProviderReleaseTestResponse(req, http.StatusOK, metadata), nil
		case wantTarballURL:
			return projectProviderReleaseTestResponse(req, http.StatusOK, string(archive)), nil
		default:
			t.Fatalf("unexpected official URL %s", req.URL)
			return nil, nil
		}
	}))
	entries, raw, err := readConnectedDependencyRelease(t.Context(), client, "@fixture/module", "1.2.3")
	if err != nil || string(raw) != dependencyArchiveManifest {
		t.Fatalf("exact manifest was not returned: %q, %v", raw, err)
	}
	digest := sha256.Sum256([]byte(payload))
	if len(entries) != 3 || !entries["lib"].directory ||
		entries[support] != (connectedTrailPackageEntry{size: int64(len(payload)), digest: hex.EncodeToString(digest[:])}) ||
		entries["package.json"].size != int64(len(raw)) {
		t.Fatalf("unexpected relative inventory: %#v", entries)
	}
	if len(requests) != 2 || requests[0] != wantMetadataURL || requests[1] != wantTarballURL {
		t.Fatalf("unexpected requests: %v", requests)
	}
}

func TestReadConnectedDependencyReleaseRefusesContradictoryEvidence(t *testing.T) {
	isolateConnectedNPMScratch(t)
	const tarball = projectProviderNPMRegistry + "/@fixture/module/-/module-1.2.3.tgz"
	archive := dependencyArchiveFixture(t, "package/package.json", dependencyArchiveManifest, "package/data", "data")
	wrongManifest := dependencyArchiveFixture(t, "package/package.json", strings.Replace(dependencyArchiveManifest, "1.2.3", "1.2.4", 1))
	conflicting := dependencyArchiveFixture(t, "package/package.json", dependencyArchiveManifest, "package/dir/index.js", "first", "package/DIR/Index.js", "second")
	splitRoot := dependencyArchiveFixture(t, "package/package.json", dependencyArchiveManifest, "other/index.js", "other")
	trailing := append(bytes.Clone(archive), archive...)
	for _, tc := range []struct {
		name, metadata string
		payload        []byte
		redirect       bool
		wantRequests   int
	}{
		{name: "wrong registry version", metadata: dependencyReleaseMetadata(archive, strings.Replace(tarball, "-1.2.3.tgz", "-1.2.4.tgz", 1), "1.2.4"), wantRequests: 1},
		{name: "wrong tarball host", metadata: dependencyReleaseMetadata(archive, "https://elsewhere.example.org/module.tgz", "1.2.3"), wantRequests: 1},
		{name: "redirect", redirect: true, wantRequests: 1},
		{name: "wrong integrity", metadata: dependencyReleaseMetadata(archive, tarball, "1.2.3"), payload: wrongManifest, wantRequests: 2},
		{name: "wrong tar manifest version", payload: wrongManifest, wantRequests: 2},
		{name: "ambiguous Windows paths", payload: conflicting, wantRequests: 2},
		{name: "split archive root", payload: splitRoot, wantRequests: 2},
		{name: "second gzip member", payload: trailing, wantRequests: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requests := 0
			metadata := tc.metadata
			if metadata == "" {
				metadata = dependencyReleaseMetadata(tc.payload, tarball, "1.2.3")
			}
			client := newConnectedTrailPublisherClient(roundTripFunc(func(req *http.Request) (*http.Response, error) {
				requests++
				if requests == 1 && tc.redirect {
					resp := projectProviderReleaseTestResponse(req, http.StatusTemporaryRedirect, "")
					resp.Header.Set("Location", "https://elsewhere.example.org/metadata")
					return resp, nil
				}
				if requests == 1 {
					return projectProviderReleaseTestResponse(req, http.StatusOK, metadata), nil
				}
				return projectProviderReleaseTestResponse(req, http.StatusOK, string(tc.payload)), nil
			}))
			entries, raw, err := readConnectedDependencyRelease(t.Context(), client, "@fixture/module", "1.2.3")
			if err == nil || entries != nil || raw != nil || requests != tc.wantRequests {
				t.Fatalf("contradictory evidence was not refused: entries=%v raw=%q err=%v requests=%d", entries, raw, err, requests)
			}
		})
	}
}

func TestConnectedTrailArchiveStillRequiresPublisherBin(t *testing.T) {
	isolateConnectedNPMScratch(t)
	release := &projectProviderRelease{name: "@fixture/module", version: "1.2.3", bin: "module", binPath: "lib/index.js",
		tarball: projectProviderNPMRegistry + "/@fixture/module/-/module-1.2.3.tgz"}
	for _, tc := range []struct{ manifest, member string }{
		{dependencyArchiveManifest, "package/lib/index.js"},
		{`{"name":"@fixture/module","version":"1.2.3","bin":{"module":"lib/index.js"}}`, "package/lib/other.js"},
	} {
		archive := dependencyArchiveFixture(t, "package/package.json", tc.manifest, tc.member, "source")
		release.digest = sha512.Sum512(archive)
		client := newConnectedTrailPublisherClient(roundTripFunc(func(req *http.Request) (*http.Response, error) {
			return projectProviderReleaseTestResponse(req, http.StatusOK, string(archive)), nil
		}))
		if entries, err := fetchConnectedTrailArchive(t.Context(), client, release); err == nil || entries != nil {
			t.Fatalf("accepted a publisher archive without the required bin: %v, %v", entries, err)
		}
	}
}

func TestReadConnectedDependencyReleaseStreamsLargeTarball(t *testing.T) {
	isolateConnectedNPMScratch(t)
	payload := make([]byte, marketplaceCacheMaxBodyBytes+4096)
	_, _ = rand.NewChaCha8([32]byte{1}).Read(payload)
	archive := dependencyArchiveFixture(t, "package/package.json", dependencyArchiveManifest, "package/parser.wasm", string(payload))
	if len(archive) <= int(marketplaceCacheMaxBodyBytes) {
		t.Fatalf("compressed fixture must exceed the metadata cap, got %d bytes", len(archive))
	}
	const tarball = projectProviderNPMRegistry + "/@fixture/module/-/module-1.2.3.tgz"
	body := &connectedNPMScratchTestBody{Reader: bytes.NewReader(archive)}
	requests := 0
	client := newConnectedTrailPublisherClient(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		requests++
		if req.URL.String() != tarball {
			return projectProviderReleaseTestResponse(req, http.StatusOK, dependencyReleaseMetadata(archive, tarball, "1.2.3")), nil
		}
		resp := projectProviderReleaseTestResponse(req, http.StatusOK, "")
		resp.Body = body
		resp.ContentLength = -1
		return resp, nil
	}))
	entries, manifest, err := readConnectedDependencyRelease(t.Context(), client, "@fixture/module", "1.2.3")
	digest := sha256.Sum256(payload)
	want := connectedTrailPackageEntry{size: int64(len(payload)), digest: hex.EncodeToString(digest[:])}
	if err != nil || entries["parser.wasm"] != want || string(manifest) != dependencyArchiveManifest || requests != 2 || !body.closed {
		t.Fatalf("large tarball: entries=%v manifest=%q requests=%d closed=%t err=%v", entries, manifest, requests, body.closed, err)
	}
}

func TestConnectedNPMArchiveSettlesScratchOnRejectedDownload(t *testing.T) {
	release := &projectProviderRelease{tarball: projectProviderNPMRegistry + "/@fixture/module/-/module-1.2.3.tgz"}
	for _, tc := range []struct {
		name       string
		cancelRead bool
	}{
		{name: "bad integrity"},
		{name: "canceled download", cancelRead: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateConnectedNPMScratch(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			body := &connectedNPMScratchTestBody{Reader: strings.NewReader("not an authenticated gzip object")}
			if tc.cancelRead {
				body.afterRead = cancel
			}
			client := newConnectedTrailPublisherClient(roundTripFunc(func(req *http.Request) (*http.Response, error) {
				resp := projectProviderReleaseTestResponse(req, http.StatusOK, "")
				resp.Body = body
				return resp, nil
			}))
			entries, manifest, err := fetchConnectedNPMArchive(ctx, client, release, "")
			if entries != nil || manifest != nil || err == nil || !body.closed {
				t.Fatalf("failed download: entries=%v manifest=%q err=%v closed=%t", entries, manifest, err, body.closed)
			}
			if tc.cancelRead && !errors.Is(err, context.Canceled) || !tc.cancelRead && !strings.Contains(err.Error(), "SHA-512 integrity") {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

func TestConnectedTrailOfficialMetadataRetainsSizeGuard(t *testing.T) {
	const address = projectProviderNPMRegistry + "/@fixture%2fmodule/1.2.3"
	body := &connectedNPMScratchTestBody{Reader: strings.NewReader(strings.Repeat(" ", marketplaceCacheMaxBodyBytes+1))}
	client := newConnectedTrailPublisherClient(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		resp := projectProviderReleaseTestResponse(req, http.StatusOK, "")
		resp.Body = body
		return resp, nil
	}))
	raw, err := fetchConnectedTrailOfficial(t.Context(), client, address)
	if raw != nil || err == nil || !strings.Contains(err.Error(), "byte cap") || !body.closed {
		t.Fatalf("oversize metadata: returned %d bytes, err=%v closed=%t", len(raw), err, body.closed)
	}
}

type connectedNPMScratchTestBody struct {
	io.Reader
	afterRead func()
	closed    bool
}

func (b *connectedNPMScratchTestBody) Read(buf []byte) (int, error) {
	n, err := b.Reader.Read(buf)
	if b.afterRead != nil {
		b.afterRead()
	}
	return n, err
}

func (b *connectedNPMScratchTestBody) Close() error {
	b.closed = true
	return nil
}

func isolateConnectedNPMScratch(t *testing.T) {
	t.Helper()
	t.Setenv("LOCALAPPDATA", t.TempDir())
	dir, ok := hubtemp.Dir(connectedNPMScratchSubdir)
	if !ok {
		t.Fatal("fixture scratch directory is unavailable")
	}
	t.Cleanup(func() {
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) != 0 {
			t.Errorf("tarball scratch did not settle: entries=%v err=%v", entries, err)
		}
	})
}

func dependencyReleaseMetadata(archive []byte, tarball, version string) string {
	digest := sha512.Sum512(archive)
	return fmt.Sprintf(`{"name":"@fixture/module","version":%q,"dist":{"tarball":%q,"integrity":%q}}`,
		version, tarball, "sha512-"+base64.StdEncoding.EncodeToString(digest[:]))
}

func dependencyArchiveFixture(t *testing.T, files ...string) []byte {
	t.Helper()
	var out bytes.Buffer
	gzipWriter := gzip.NewWriter(&out)
	tarWriter := tar.NewWriter(gzipWriter)
	for i := 0; i < len(files); i += 2 {
		name, contents := files[i], files[i+1]
		if err := tarWriter.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(contents))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tarWriter.Write([]byte(contents)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tarWriter.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gzipWriter.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}
