package api

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

const dependencyArchiveManifest = "{\n  \"name\": \"@fixture/module\", \"version\": \"1.2.3\"\n}\n"

func TestReadConnectedDependencyReleaseExactScopedPackage(t *testing.T) {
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
	release := &projectProviderRelease{name: "@fixture/module", version: "1.2.3", bin: "module", binPath: "lib/index.js"}
	for _, tc := range []struct{ manifest, member string }{
		{dependencyArchiveManifest, "package/lib/index.js"},
		{`{"name":"@fixture/module","version":"1.2.3","bin":{"module":"lib/index.js"}}`, "package/lib/other.js"},
	} {
		archive := dependencyArchiveFixture(t, "package/package.json", tc.manifest, tc.member, "source")
		release.digest = sha512.Sum512(archive)
		if entries, err := readConnectedTrailArchive(t.Context(), archive, release); err == nil || entries != nil {
			t.Fatalf("accepted a publisher archive without the required bin: %v, %v", entries, err)
		}
	}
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
