package api

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
)

type connectedTrailPackageEntry struct {
	directory bool
	size      int64
	digest    string
}

// The registry's SRI qualifies the whole compressed object before decoding.
// Unlike npm pack, a direct registry response has no local pack inventory.
// Derive the inventory and content hashes from the authenticated archive,
// then use the shared tar verifier for the manifest and complete framing.
func readConnectedTrailArchive(ctx context.Context, raw []byte, release *projectProviderRelease) (map[string]connectedTrailPackageEntry, error) {
	if sha512.Sum512(raw) != release.digest {
		return nil, errors.New("official Trail tarball fails release SHA-512 integrity")
	}
	reader, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	reader.Multistream(false)
	archive := tar.NewReader(&projectProviderArchiveReader{ctx: ctx, reader: reader})
	entries := make(map[string]connectedTrailPackageEntry)
	fileSizes := make(map[string]int64)
	caseNames := make(map[string]string)
	add := func(name string, entry connectedTrailPackageEntry) error {
		folded := strings.ToUpper(name)
		if other, found := caseNames[folded]; found && (other != name || entries[name] != entry) {
			return errors.New("official Trail tarball has conflicting Windows paths")
		}
		caseNames[folded] = name
		entries[name] = entry
		return nil
	}
	for {
		header, err := archive.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		name, inPackage := strings.CutPrefix(header.Name, "package/")
		clean := strings.TrimSuffix(name, "/")
		first, _, _ := strings.Cut(clean, "/")
		if !inPackage || !projectProviderArchivePath(clean) || strings.EqualFold(first, "node_modules") {
			return nil, errors.New("official Trail tarball path falls outside the supported publisher tree")
		}
		if _, duplicate := fileSizes[name]; duplicate {
			return nil, errors.New("official Trail tarball contains a duplicate path")
		}
		entry := connectedTrailPackageEntry{size: header.Size}
		switch header.Typeflag {
		case tar.TypeDir:
			if name == clean || header.Size != 0 {
				return nil, errors.New("official Trail tarball contains an invalid directory")
			}
			entry.directory = true
		case tar.TypeReg:
			if name != clean || header.Linkname != "" || (name == "package.json" && header.Size > marketplaceCacheMaxBodyBytes) {
				return nil, errors.New("official Trail tarball contains an invalid regular file")
			}
			hash := sha256.New()
			if _, err := io.Copy(hash, archive); err != nil {
				return nil, err
			}
			entry.digest = hex.EncodeToString(hash.Sum(nil))
		default:
			return nil, errors.New("official Trail tarball contains a link or unsupported entry")
		}
		if err := add(clean, entry); err != nil {
			return nil, err
		}
		for parent := path.Dir(clean); parent != "."; parent = path.Dir(parent) {
			if err := add(parent, connectedTrailPackageEntry{directory: true}); err != nil {
				return nil, err
			}
		}
		fileSizes[name] = header.Size
	}
	if fileSizes["package.json"] <= 0 || fileSizes[release.binPath] <= 0 {
		return nil, errors.New("official Trail tarball lacks its manifest or public entry point")
	}
	fullArchive := &projectProviderArchiveReader{ctx: ctx, reader: bytes.NewReader(raw)}
	if _, digest, err := verifyProjectProviderTar(ctx, fullArchive, fileSizes, release); err != nil || digest != entries[release.binPath].digest {
		return nil, fmt.Errorf("verify complete Trail tar framing and release manifest: %w", errors.Join(err, errors.New("Trail archive verification failed")))
	}
	return entries, ctx.Err()
}
