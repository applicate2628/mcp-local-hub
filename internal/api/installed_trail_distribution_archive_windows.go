package api

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"golang.org/x/sys/windows"

	"mcp-local-hub/internal/hubtemp"
)

type connectedTrailPackageEntry struct {
	directory bool
	size      int64
	digest    string
}

func fetchConnectedTrailArchive(ctx context.Context, client *http.Client, release *projectProviderRelease) (map[string]connectedTrailPackageEntry, error) {
	if release == nil || release.bin == "" || release.binPath == "" {
		return nil, errors.New("official Trail tarball requires its public entry point")
	}
	entries, _, err := fetchConnectedNPMArchive(ctx, client, release, "package")
	return entries, err
}

// Download and authenticate the whole compressed object before decoding it.
// The same exclusive handle is used from creation through decoding.
func fetchConnectedNPMArchive(ctx context.Context, client *http.Client, release *projectProviderRelease, archiveRoot string) (entries map[string]connectedTrailPackageEntry, manifest []byte, retErr error) {
	if release == nil {
		return nil, nil, errors.New("official npm tarball requires an exact registry release")
	}
	var archive *os.File
	defer func() {
		if archive != nil {
			if err := archive.Close(); err != nil {
				entries, manifest = nil, nil
				retErr = errors.Join(retErr, fmt.Errorf("close official npm tarball: %w", err))
			}
		}
	}()
	err := consumeConnectedTrailOfficial(ctx, client, release.tarball, func(body io.Reader) error {
		var err error
		archive, err = createConnectedNPMScratchFile()
		if err != nil {
			return fmt.Errorf("create scratch file for official npm tarball: %w", err)
		}
		hash := sha512.New()
		source := &projectProviderArchiveReader{ctx: ctx, reader: body}
		if _, err := io.Copy(io.MultiWriter(archive, hash), source); err != nil {
			return fmt.Errorf("stream official npm tarball: %w", err)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if !bytes.Equal(hash.Sum(nil), release.digest[:]) {
			return errors.New("official npm tarball fails release SHA-512 integrity")
		}
		return nil
	})
	if err != nil {
		return nil, nil, fmt.Errorf("fetch official npm tarball: %w", err)
	}
	if _, err := archive.Seek(0, io.SeekStart); err != nil {
		return nil, nil, fmt.Errorf("rewind official npm tarball: %w", err)
	}
	return decodeConnectedNPMArchive(ctx, archive, release, archiveRoot)
}

const connectedNPMScratchSubdir = "trail-distribution"

func createConnectedNPMScratchFile() (*os.File, error) {
	dir, ok := hubtemp.Dir(connectedNPMScratchSubdir)
	if !ok {
		return nil, errors.New("hub scratch directory is unavailable")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	name := filepath.Join(dir, rand.Text()+".tgz")
	p, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return nil, err
	}
	// No other opener can read, mutate, replace or retain the live file.
	handle, err := windows.CreateFile(p, windows.GENERIC_READ|windows.GENERIC_WRITE|windows.DELETE, 0, nil,
		windows.CREATE_NEW, windows.FILE_ATTRIBUTE_NORMAL|windows.FILE_FLAG_DELETE_ON_CLOSE, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(handle), name), nil
}

// Retain only the manifest and file inventory, and stream all other member
// bytes from the authenticated archive into digests.
func decodeConnectedNPMArchive(ctx context.Context, source io.Reader, release *projectProviderRelease, archiveRoot string) (map[string]connectedTrailPackageEntry, []byte, error) {
	entries := make(map[string]connectedTrailPackageEntry)
	seen := make(map[string]struct{})
	caseNames := make(map[string]string)
	add := func(name string, entry connectedTrailPackageEntry) error {
		folded := strings.ToUpper(name)
		if other, found := caseNames[folded]; found && (other != name || entries[name] != entry) {
			return errors.New("official npm tarball has conflicting Windows paths")
		}
		caseNames[folded] = name
		entries[name] = entry
		return nil
	}
	var manifest []byte
	archive := &projectProviderArchiveReader{ctx: ctx, reader: source}
	err := walkProjectProviderTar(ctx, archive, archiveRoot, func(name string, header *tar.Header, data io.Reader) error {
		clean := strings.TrimSuffix(name, "/")
		first, _, _ := strings.Cut(clean, "/")
		if release.bin != "" && strings.EqualFold(first, "node_modules") {
			return errors.New("official Trail tarball path falls outside the supported publisher tree")
		}
		if _, duplicate := seen[clean]; duplicate {
			return errors.New("official npm tarball contains a duplicate path")
		}
		seen[clean] = struct{}{}
		entry := connectedTrailPackageEntry{directory: header.Typeflag == tar.TypeDir, size: header.Size}
		switch {
		case clean == "package.json":
			if entry.directory || header.Size <= 0 || header.Size > marketplaceCacheMaxBodyBytes {
				return errors.New("official npm tarball manifest is not a bounded regular file")
			}
			raw, err := io.ReadAll(data)
			if err != nil {
				return err
			}
			if err := verifyConnectedNPMArchiveManifest(raw, release); err != nil {
				return err
			}
			manifest = raw
			digest := sha256.Sum256(manifest)
			entry.digest = hex.EncodeToString(digest[:])
		case !entry.directory:
			hash := sha256.New()
			if _, err := io.Copy(hash, data); err != nil {
				return err
			}
			entry.digest = hex.EncodeToString(hash.Sum(nil))
		}
		if err := add(clean, entry); err != nil {
			return err
		}
		for parent := path.Dir(clean); parent != "."; parent = path.Dir(parent) {
			if existing := entries[parent]; existing.directory {
				break
			}
			if err := add(parent, connectedTrailPackageEntry{directory: true}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	if len(manifest) == 0 || release.bin != "" && entries[release.binPath].size <= 0 {
		return nil, nil, errors.New("official npm tarball lacks its manifest or required public entry point")
	}
	return entries, manifest, ctx.Err()
}

func verifyConnectedNPMArchiveManifest(raw []byte, release *projectProviderRelease) error {
	if release.bin != "" {
		return verifyProjectProviderTarManifest(raw, release)
	}
	if !utf8.Valid(raw) {
		return errors.New("official npm tarball manifest is not UTF-8 JSON")
	}
	fields, err := projectProviderNPMObjectFields(raw)
	var name, version string
	if err != nil || json.Unmarshal(fields["name"], &name) != nil || name != release.name ||
		json.Unmarshal(fields["version"], &version) != nil || version != release.version {
		return errors.Join(err, errors.New("official npm tarball manifest differs from the exact registry release"))
	}
	return nil
}
