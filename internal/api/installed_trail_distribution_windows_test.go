package api

import (
	"bytes"
	"context"
	"debug/pe"
	"encoding/binary"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConnectedTrailNodeDistributionSelector(t *testing.T) {
	header := make([]byte, 128)
	copy(header, "MZ")
	binary.LittleEndian.PutUint32(header[60:], 64)
	copy(header[64:], "PE\x00\x00")
	for _, tc := range []struct {
		machine uint16
		want    string
	}{
		{pe.IMAGE_FILE_MACHINE_AMD64, "win-x64"},
		{pe.IMAGE_FILE_MACHINE_ARM64, "win-arm64"},
		{pe.IMAGE_FILE_MACHINE_I386, "win-x86"},
		{0xffff, ""},
	} {
		binary.LittleEndian.PutUint16(header[68:], tc.machine)
		got, err := connectedTrailNodePlatform(bytes.NewReader(header), int64(len(header)))
		if got != tc.want || (err != nil) != (tc.want == "") {
			t.Errorf("machine %x: platform=%q, err=%v", tc.machine, got, err)
		}
	}
	binary.LittleEndian.PutUint32(header[60:], 129)
	if _, err := connectedTrailNodePlatform(bytes.NewReader(header), int64(len(header))); err == nil {
		t.Fatal("accepted out-of-file PE offset")
	}
	const nodePath = "win-x64/node.exe"
	checksum := strings.Repeat("12", 32)
	line := checksum + "  " + nodePath + "\r\n"
	got, err := connectedTrailNodeChecksum([]byte(line), nodePath)
	if err != nil || got != checksum {
		t.Fatalf("exact checksum: %q, %v", got, err)
	}
	for _, invalid := range []string{line + line, "invalid " + nodePath, checksum + " win-x86/node.exe"} {
		if _, err := connectedTrailNodeChecksum([]byte(invalid), nodePath); err == nil {
			t.Errorf("accepted invalid checksum list %q", invalid)
		}
	}
}

func TestConnectedTrailDistributionRejectsRedirect(t *testing.T) {
	var requests int
	transport := projectProviderMetadataTransport{roundTripFunc(func(req *http.Request) (*http.Response, error) {
		requests++
		resp := projectProviderReleaseTestResponse(req, http.StatusTemporaryRedirect, "")
		resp.Header.Set("Location", "https://elsewhere.example.org/payload")
		return resp, nil
	})}
	client := &http.Client{Transport: transport, Timeout: marketplaceHTTPTimeout}
	if _, err := fetchConnectedTrailOfficial(context.Background(), client, "https://nodejs.org/dist/v1.2.3/SHASUMS256.txt"); err == nil || requests != 1 {
		t.Fatalf("redirect was not refused on the first request, requests=%d err=%v", requests, err)
	}
}

func TestConnectedTrailDistributionPackageInventory(t *testing.T) {
	isolateConnectedNPMScratch(t)
	ctx := context.Background()
	const support = "bin/support.js"
	const dependency = "node_modules/dependency/index.js"
	_, compressed, release, _ := projectProviderArchiveTestFixture(t,
		projectProviderArchiveTestEntry{name: "package.json", body: archiveTestManifest},
		projectProviderArchiveTestEntry{name: "bin/provider.js", body: archiveTestBin},
		projectProviderArchiveTestEntry{name: support, body: "official"},
	)
	badArchive := bytes.Clone(compressed)
	badArchive[len(badArchive)-1] ^= 1
	release.tarball = projectProviderNPMRegistry + "/@sample/provider/-/provider-1.2.3.tgz"
	fetch := func(archive []byte) (map[string]connectedTrailPackageEntry, error) {
		client := newConnectedTrailPublisherClient(roundTripFunc(func(req *http.Request) (*http.Response, error) {
			return projectProviderReleaseTestResponse(req, http.StatusOK, string(archive)), nil
		}))
		return fetchConnectedTrailArchive(ctx, client, &release)
	}
	if _, err := fetch(badArchive); err == nil || !strings.Contains(err.Error(), "SHA-512 integrity") {
		t.Fatalf("bad integrity was not refused before decoding: %v", err)
	}
	published, err := fetch(compressed)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	write := func(name, body string) {
		t.Helper()
		target := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("package.json", archiveTestManifest)
	write("bin/provider.js", archiveTestBin)
	write(support, "official")
	write(dependency, "a dependency")
	before, err := readConnectedTrailPackage(ctx, root, published)
	if err != nil || before == "" {
		t.Fatalf("expected an exact publisher inventory and a separate local dependency observation: %v", err)
	}
	after, err := readConnectedTrailPackage(ctx, root, published)
	if err != nil || after != before {
		t.Fatalf("unchanged inventory moved, err=%v", err)
	}
	write(dependency, "b dependency")
	after, err = readConnectedTrailPackage(ctx, root, published)
	if err != nil || after == before {
		t.Fatalf("failed to observe same-size dependency change, err=%v", err)
	}
	write(support, "modified")
	if _, err := readConnectedTrailPackage(ctx, root, published); err == nil {
		t.Fatal("accepted modified publisher file outside the entry point")
	}
	write(support, "official")
	write("bin/extra.js", "additional code")
	if _, err := readConnectedTrailPackage(ctx, root, published); err == nil {
		t.Fatal("accepted additional publisher-tree code")
	}
}

func TestConnectedTrailDistributionRejectsDependencyLink(t *testing.T) {
	root := t.TempDir()
	out := filepath.Join(t.TempDir(), "outside.js")
	if err := os.WriteFile(out, []byte("outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "node_modules"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(out, filepath.Join(root, "node_modules", "outside.js")); err != nil {
		t.Skipf("hard links are unavailable in the test directory: %v", err)
	}
	if _, err := readConnectedTrailPackage(context.Background(), root, nil); err == nil {
		t.Fatal("accepted a dependency entry hard-linked outside the package")
	}
}
