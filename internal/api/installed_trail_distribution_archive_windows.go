package api

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"path"
	"strings"
	"unicode/utf8"
)

type connectedTrailPackageEntry struct {
	directory bool
	size      int64
	digest    string
}

func readConnectedTrailArchive(ctx context.Context, raw []byte, release *projectProviderRelease) (map[string]connectedTrailPackageEntry, error) {
	if release == nil || release.bin == "" || release.binPath == "" {
		return nil, errors.New("official Trail tarball requires its public entry point")
	}
	entries, _, err := readConnectedNPMArchive(ctx, raw, release, "package")
	return entries, err
}

// Authenticate the whole compressed object before decoding. Retain only the
// manifest and file inventory, and stream all other member bytes into digests.
func readConnectedNPMArchive(ctx context.Context, raw []byte, release *projectProviderRelease, archiveRoot string) (map[string]connectedTrailPackageEntry, []byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if release == nil {
		return nil, nil, errors.New("official npm tarball requires an exact registry release")
	}
	if sha512.Sum512(raw) != release.digest {
		return nil, nil, errors.New("official npm tarball fails release SHA-512 integrity")
	}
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
	archive := &projectProviderArchiveReader{ctx: ctx, reader: bytes.NewReader(raw)}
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
