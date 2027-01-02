//go:build windows

package api

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

const archiveTestManifest = "{\"name\":\"@sample/provider\",\"version\":\"1.2.3\",\"bin\":{\"provider\":\"./bin/provider.js\"}}\n"
const archiveTestBin = "#!node\n// fixture\n"

type projectProviderArchiveTestEntry struct {
	name string
	body string
	kind byte
	link string
}

func projectProviderArchiveTestFixture(t *testing.T, entries ...projectProviderArchiveTestEntry) (string, []byte, projectProviderRelease, map[string]any) {
	t.Helper()
	var contents bytes.Buffer
	gz := gzip.NewWriter(&contents)
	tw := tar.NewWriter(gz)
	files := make([]map[string]any, 0, len(entries))
	var unpackedSize int
	for _, entry := range entries {
		h := &tar.Header{Name: "package/" + entry.name, Size: int64(len(entry.body)), Mode: 0644,
			Typeflag: entry.kind, Linkname: entry.link}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(entry.body)); err != nil {
			t.Fatal(err)
		}
		unpackedSize += len(entry.body)
		files = append(files, map[string]any{"path": entry.name, "size": len(entry.body), "mode": h.Mode})
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}

	release := projectProviderRelease{name: "@sample/provider", version: "1.2.3", bin: "provider", binPath: "bin/provider.js"}
	release.digest = sha512.Sum512(contents.Bytes())
	release.integrity = "sha512-" + base64.StdEncoding.EncodeToString(release.digest[:])
	name := "sample-provider-1.2.3.tgz"
	stage := filepath.Join(t.TempDir(), "ancestor", "stage")
	if err := os.MkdirAll(stage, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(stage, name)
	if err := os.WriteFile(file, contents.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	pack := map[string]any{"id": release.name + "@" + release.version, "name": release.name, "version": release.version,
		"filename": name, "integrity": release.integrity, "size": contents.Len(), "unpackedSize": unpackedSize,
		"entryCount": len(files), "bundled": []string{}, "files": files}
	return file, contents.Bytes(), release, pack
}

func projectProviderArchiveTestPackJSON(t *testing.T, obj any) []byte {
	t.Helper()
	data, err := json.Marshal(obj)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestProjectProviderArchiveRetainsWindowsPath(t *testing.T) {
	file, contents, release, pack := projectProviderArchiveTestFixture(t,
		projectProviderArchiveTestEntry{name: "package.json", body: archiveTestManifest},
		projectProviderArchiveTestEntry{name: "bin/", kind: tar.TypeDir},
		projectProviderArchiveTestEntry{name: "bin/provider.js", body: archiveTestBin})
	raw := projectProviderArchiveTestPackJSON(t, map[string]any{release.name: pack})
	stage := filepath.Dir(file)
	archive, err := openProjectProviderArchive(t.Context(), stage, raw, &release)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := archive.Close(); err != nil {
			t.Error(err)
		}
	})
	if archive.Path() != file {
		t.Fatal("archive did not return the expected install path")
	}
	got, err := os.ReadFile(archive.Path())
	if err != nil || !bytes.Equal(got, contents) {
		t.Fatalf("an independent path reader could not read the admitted bytes: %v", err)
	}
	if err := os.WriteFile(file, contents, 0600); !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
		t.Fatalf("archive write was not rejected by its retained handle: %v", err)
	}
	for _, path := range []string{file, stage, filepath.Dir(stage)} {
		if err := os.Rename(path, path+"-renamed"); !errors.Is(err, windows.ERROR_SHARING_VIOLATION) &&
			!errors.Is(err, windows.ERROR_ACCESS_DENIED) {
			t.Fatalf("expected retained name %s to deny renaming: %v", filepath.Base(path), err)
		}
	}
	if err := archive.Close(); err != nil || archive.Path() != "" {
		t.Fatalf("archive path remained active after close: %v", err)
	}
	binSHA := fmt.Sprintf("%x", sha256.Sum256([]byte(archiveTestBin)))
	if !archive.MatchesInstalled([]byte(archiveTestManifest), binSHA) ||
		archive.MatchesInstalled([]byte(strings.TrimSpace(archiveTestManifest)), binSHA) ||
		archive.MatchesInstalled([]byte(archiveTestManifest), "f"+binSHA[1:]) {
		t.Fatal("installed observations must match archive manifest bytes and bin digest")
	}
	if err := os.Rename(stage, stage+"-renamed"); err != nil {
		t.Fatalf("archive did not release the stage after close: %v", err)
	}
}

func TestProjectProviderArchiveRejectsFalseEvidence(t *testing.T) {
	manifest := projectProviderArchiveTestEntry{name: "package.json", body: archiveTestManifest}
	bin := projectProviderArchiveTestEntry{name: "bin/provider.js", body: archiveTestBin}
	for _, tc := range []struct {
		name    string
		entries []projectProviderArchiveTestEntry
		alter   func(*projectProviderRelease, map[string]any)
	}{
		{name: "wrong digest", alter: func(r *projectProviderRelease, _ map[string]any) { r.digest[0] ^= 1 }},
		{name: "different pack integrity", alter: func(_ *projectProviderRelease, p map[string]any) { p["integrity"] = "sha512-false" }},
		{name: "alternate stream", alter: func(_ *projectProviderRelease, p map[string]any) { p["filename"] = "candidate.tgz:other" }},
		{name: "wrong inventory size", alter: func(_ *projectProviderRelease, p map[string]any) { p["files"].([]map[string]any)[0]["size"] = 1 }},
		{name: "case-folded duplicate", entries: []projectProviderArchiveTestEntry{manifest, bin, {name: "BIN/PROVIDER.JS", body: archiveTestBin}}},
		{name: "missing bin", entries: []projectProviderArchiveTestEntry{manifest}},
		{name: "traversal", entries: []projectProviderArchiveTestEntry{manifest, bin, {name: "../escape", body: "x"}}},
		{name: "wrong manifest version", entries: []projectProviderArchiveTestEntry{{name: "package.json", body: strings.Replace(archiveTestManifest, "1.2.3", "1.2.4", 1)}, bin}},
		{name: "wrong manifest bin", entries: []projectProviderArchiveTestEntry{{name: "package.json", body: strings.Replace(archiveTestManifest, "bin/provider.js", "bin/different.js", 1)}, bin}},
		{name: "symlink in tar", entries: []projectProviderArchiveTestEntry{manifest, bin, {name: "link", kind: tar.TypeSymlink, link: "bin/provider.js"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			entries := tc.entries
			if entries == nil {
				entries = []projectProviderArchiveTestEntry{manifest, bin}
			}
			file, _, release, pack := projectProviderArchiveTestFixture(t, entries...)
			if tc.alter != nil {
				tc.alter(&release, pack)
			}
			raw := projectProviderArchiveTestPackJSON(t, []any{pack})
			archive, err := openProjectProviderArchive(t.Context(), filepath.Dir(file), raw, &release)
			if archive != nil {
				_ = archive.Close()
			}
			if err == nil || archive != nil {
				t.Fatal("archive was admitted with contradictory evidence")
			}
			if err := os.Rename(file, file+"-renamed"); err != nil {
				t.Fatalf("rejected archive retained a handle: %v", err)
			}
		})
	}
}

func TestProjectProviderArchiveRejectsConcurrentWriter(t *testing.T) {
	file, _, release, pack := projectProviderArchiveTestFixture(t,
		projectProviderArchiveTestEntry{name: "package.json", body: archiveTestManifest},
		projectProviderArchiveTestEntry{name: "bin/provider.js", body: archiveTestBin})
	writer, err := os.OpenFile(file, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = writer.Close() })
	raw := projectProviderArchiveTestPackJSON(t, []any{pack})
	if archive, err := openProjectProviderArchive(t.Context(), filepath.Dir(file), raw, &release); archive != nil {
		_ = archive.Close()
		t.Fatal("archive with an existing writer was admitted")
	} else if !errors.Is(err, windows.STATUS_SHARING_VIOLATION) {
		t.Fatalf("expected sharing violation for an existing writer: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	archive, err := openProjectProviderArchive(t.Context(), filepath.Dir(file), raw, &release)
	if err != nil {
		t.Fatal(err)
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
}
