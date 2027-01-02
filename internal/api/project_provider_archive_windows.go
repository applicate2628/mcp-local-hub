//go:build windows

package api

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"golang.org/x/sys/windows"
)

// projectProviderArchive owns the immutable leaf and the directory chain used
// by npm to reopen its name. The invocation owner closes it after process
// settlement, before disposing the private pack stage.
type projectProviderArchive struct {
	path     string
	file     *os.File
	dirs     []windows.Handle
	closeErr error
	manifest []byte
	binSHA   string
}

func (a *projectProviderArchive) Path() string { return a.path }

// MatchesInstalled validates the original manifest and binary digest even
// after the archive closes.
func (a *projectProviderArchive) MatchesInstalled(manifest []byte, binSHA string) bool {
	return a != nil && a.binSHA != "" && a.binSHA == binSHA && bytes.Equal(a.manifest, manifest)
}

func (a *projectProviderArchive) Close() error {
	if a.file != nil {
		a.closeErr = errors.Join(a.closeErr, a.file.Close())
		a.file = nil
	}
	for i := len(a.dirs) - 1; i >= 0; i-- {
		a.closeErr = errors.Join(a.closeErr, windows.CloseHandle(a.dirs[i]))
	}
	a.dirs = nil
	a.path = ""
	return a.closeErr
}

func openProjectProviderArchive(ctx context.Context, dir string, packJSON []byte, release *projectProviderRelease) (_ *projectProviderArchive, retErr error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	pack, err := parseProjectProviderPack(packJSON, release)
	if err != nil {
		return nil, err
	}
	archive := &projectProviderArchive{}
	defer func() {
		if retErr != nil {
			retErr = errors.Join(retErr, archive.Close())
		}
	}()

	target := filepath.Join(dir, pack.name)
	volume, components, err := decomposeResolvedParentWindows(target)
	if err != nil || !filepath.IsAbs(dir) || filepath.Clean(dir) != dir ||
		len(volume) != 2 || volume[1] != ':' || len(components) == 0 {
		return nil, errors.New("npm pack stage must be an ordinary local directory")
	}

	// Deny deletion of every named ancestor while npm can reopen the path.
	// The pack stage itself and the archive also deny write sharing.
	const dirAccess = windows.FILE_TRAVERSE | windows.FILE_READ_ATTRIBUTES
	const ancestorShare = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE
	root, err := ntOpenStateReadRootMode(volume+string(filepath.Separator), dirAccess, ancestorShare)
	if err != nil {
		return nil, fmt.Errorf("open npm pack volume: %w", err)
	}
	archive.dirs = append(archive.dirs, root)
	if err := refuseReparsePointHandle(root); err != nil {
		return nil, fmt.Errorf("verify npm pack volume: %w", err)
	}
	parent := root
	directory := true
	for i, component := range components {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !projectProviderArchiveComponent(component) {
			return nil, errors.New("npm pack stage contains an invalid directory name")
		}
		share := uint32(ancestorShare)
		if i == len(components)-1 {
			share = windows.FILE_SHARE_READ
		}
		child, err := ntOpenStateReadRelativeMode(parent, component, dirAccess, &directory, windows.FILE_OPEN, share, nil)
		if err != nil {
			return nil, fmt.Errorf("open npm pack stage: %w", err)
		}
		archive.dirs = append(archive.dirs, child)
		if err := refuseReparsePointHandle(child); err != nil {
			return nil, fmt.Errorf("verify npm pack stage: %w", err)
		}
		parent = child
	}
	directory = false
	handle, err := ntOpenStateReadRelativeMode(parent, pack.name, windows.FILE_READ_DATA|windows.FILE_READ_ATTRIBUTES,
		&directory, windows.FILE_OPEN, windows.FILE_SHARE_READ, nil)
	if err != nil {
		return nil, fmt.Errorf("open npm pack archive: %w", err)
	}
	archive.file = os.NewFile(uintptr(handle), target)
	info, err := serenaTreeHandleIdentity(handle, nil)
	if err != nil || info.Directory || info.Links != 1 || info.Bytes != pack.size {
		return nil, errors.Join(err, errors.New("npm pack archive is not the expected ordinary single-link file"))
	}

	hash := sha512.New()
	read := &projectProviderArchiveReader{ctx: ctx, reader: archive.file}
	n, err := io.Copy(hash, read)
	if err != nil {
		return nil, fmt.Errorf("read npm pack archive: %w", err)
	}
	if n != pack.size || !bytes.Equal(hash.Sum(nil), release.digest[:]) {
		return nil, errors.New("npm pack archive fails release SHA-512 integrity")
	}
	if _, err := archive.file.Seek(0, io.SeekStart); err != nil {
		return nil, fmt.Errorf("rewind npm pack archive: %w", err)
	}
	archive.manifest, archive.binSHA, err = verifyProjectProviderTar(ctx, read, pack.files, release)
	if err != nil {
		return nil, fmt.Errorf("verify npm pack archive: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	archive.path = target
	return archive, nil
}

type projectProviderPack struct {
	name  string
	size  int64
	files map[string]int64
}

func parseProjectProviderPack(raw []byte, release *projectProviderRelease) (projectProviderPack, error) {
	var result projectProviderPack
	invalid := errors.New("npm pack did not report the selected release archive")
	if release == nil || release.name == "" || release.version == "" || release.bin == "" ||
		release.integrity == "" || !projectProviderArchivePath(release.binPath) ||
		release.binPath == "package.json" {
		return result, invalid
	}
	var rows []json.RawMessage
	var row json.RawMessage
	if json.Unmarshal(raw, &rows) == nil && len(rows) == 1 {
		row = rows[0]
	} else {
		keyed, err := projectProviderNPMObjectFields(raw)
		if err != nil || len(keyed) != 1 {
			return result, invalid
		}
		row = keyed[release.name]
	}
	fields, err := projectProviderNPMObjectFields(row)
	if err != nil || fields["error"] != nil {
		return result, invalid
	}
	var id, name, version, integrity string
	var files []json.RawMessage
	var count int
	if json.Unmarshal(fields["id"], &id) != nil || id != release.name+"@"+release.version ||
		json.Unmarshal(fields["name"], &name) != nil || name != release.name ||
		json.Unmarshal(fields["version"], &version) != nil || version != release.version ||
		json.Unmarshal(fields["integrity"], &integrity) != nil || integrity != release.integrity ||
		json.Unmarshal(fields["filename"], &result.name) != nil ||
		json.Unmarshal(fields["size"], &result.size) != nil || result.size <= 0 ||
		json.Unmarshal(fields["files"], &files) != nil ||
		json.Unmarshal(fields["entryCount"], &count) != nil || count != len(files) {
		return projectProviderPack{}, invalid
	}
	// npm flattens the package scope into the name of the produced file.
	expectedName := strings.Replace(strings.TrimPrefix(release.name, "@"), "/", "-", 1) + "-" + release.version + ".tgz"
	if result.name != expectedName || !projectProviderArchiveComponent(result.name) {
		return projectProviderPack{}, invalid
	}
	result.files = make(map[string]int64, len(files))
	seen := make(map[string]struct{}, len(files))
	for _, rawFile := range files {
		entry, err := projectProviderNPMObjectFields(rawFile)
		if err != nil {
			return projectProviderPack{}, invalid
		}
		var path string
		var size *int64
		if json.Unmarshal(entry["path"], &path) != nil || !projectProviderArchivePath(strings.TrimSuffix(path, "/")) ||
			json.Unmarshal(entry["size"], &size) != nil || size == nil || *size < 0 {
			return projectProviderPack{}, invalid
		}
		key := strings.ToUpper(strings.TrimSuffix(path, "/"))
		if _, exists := seen[key]; exists {
			return projectProviderPack{}, invalid
		}
		seen[key] = struct{}{}
		result.files[path] = *size
	}
	if result.files["package.json"] <= 0 || result.files[release.binPath] <= 0 {
		return projectProviderPack{}, invalid
	}
	return result, nil
}

func projectProviderArchiveComponent(name string) bool {
	return serenaTreeName(name) && filepath.IsLocal(name) &&
		!strings.HasSuffix(name, ".") && !strings.HasSuffix(name, " ") &&
		!strings.ContainsAny(name, "<>:\"|?*") && strings.IndexFunc(name, unicode.IsControl) < 0
}

func projectProviderArchivePath(path string) bool {
	for _, component := range strings.Split(path, "/") {
		if !projectProviderArchiveComponent(component) {
			return false
		}
	}
	return true
}

type projectProviderArchiveReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r *projectProviderArchiveReader) Read(buf []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(buf)
}

func verifyProjectProviderTar(ctx context.Context, source io.Reader, files map[string]int64, release *projectProviderRelease) ([]byte, string, error) {
	if release == nil || release.bin == "" || release.binPath == "" || files["package.json"] <= 0 || files[release.binPath] <= 0 {
		return nil, "", errors.New("provider tar requires its manifest and public bin")
	}
	var manifest []byte
	var binSHA string
	err := walkProjectProviderTar(ctx, source, "package", func(name string, header *tar.Header, entry io.Reader) error {
		size, expected := files[name]
		if !expected || size != header.Size {
			return errors.New("tar contents differ from npm pack inventory")
		}
		switch name {
		case "package.json":
			raw, err := io.ReadAll(entry)
			if err != nil {
				return err
			}
			if err := verifyProjectProviderTarManifest(raw, release); err != nil {
				return err
			}
			manifest = raw
		case release.binPath:
			hash := sha256.New()
			if _, err := io.Copy(hash, entry); err != nil {
				return err
			}
			binSHA = hex.EncodeToString(hash.Sum(nil))
		}
		delete(files, name)
		return nil
	})
	if err != nil {
		return nil, "", err
	}
	if len(files) != 0 {
		return nil, "", errors.New("tar is missing npm pack inventory entries")
	}
	return manifest, binSHA, nil
}

func verifyProjectProviderTarManifest(manifest []byte, release *projectProviderRelease) error {
	meta, err := parseGlobalProjectProviderMetadata(manifest, release.name, release.bin)
	if err != nil || meta.version != release.version || meta.binPath != release.binPath {
		return errors.Join(err, errors.New("tar manifest differs from the selected release"))
	}
	return nil
}

// An empty root selects the archive's single ordinary top-level directory.
// Provider installs pass "package" to retain their exact packaging contract.
// Visit runs synchronously with the current entry's streaming reader.
func walkProjectProviderTar(ctx context.Context, source io.Reader, root string, visit func(string, *tar.Header, io.Reader) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	compressed := bufio.NewReader(source)
	gz, err := gzip.NewReader(compressed)
	if err != nil {
		return err
	}
	defer gz.Close()
	gz.Multistream(false)
	contents := &projectProviderArchiveReader{ctx: ctx, reader: gz}
	tarball := tar.NewReader(contents)
	allowRootEntry := root == ""
	for {
		header, err := tarball.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		component, name, underRoot := strings.Cut(header.Name, "/")
		if root == "" && projectProviderArchiveComponent(component) {
			root = component
		}
		if !underRoot || component != root || root == "" {
			return errors.New("tar does not contain a single supported package root")
		}
		if name == "" && allowRootEntry && header.Typeflag == tar.TypeDir && header.Size == 0 && header.Linkname == "" {
			allowRootEntry = false
			continue
		}
		if !projectProviderArchivePath(strings.TrimSuffix(name, "/")) || header.Linkname != "" {
			return errors.New("tar contains a link or an unsupported inventory path")
		}
		for key := range header.PAXRecords {
			if strings.HasPrefix(key, "GNU.sparse.") {
				return errors.New("tar contains an unsupported sparse entry")
			}
		}
		switch header.Typeflag {
		case tar.TypeDir:
			if header.Size != 0 || !strings.HasSuffix(name, "/") {
				return errors.New("tar directory lacks an ordinary inventory path")
			}
		case tar.TypeReg:
			if strings.HasSuffix(name, "/") {
				return errors.New("tar file lacks an ordinary inventory path")
			}
		default:
			return errors.New("tar contains an unsupported entry type")
		}
		if err := visit(name, header, tarball); err != nil {
			return err
		}
	}
	// Read the gzip checksum after tar EOF. Only ordinary tar block padding
	// may follow the end marker, and no second gzip stream may follow it.
	var padding [8192]byte
	for {
		n, err := contents.Read(padding[:])
		for _, b := range padding[:n] {
			if b != 0 {
				return errors.New("nonzero data follows tar end marker")
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
	}
	if _, err := compressed.Peek(1); !errors.Is(err, io.EOF) {
		return errors.Join(err, errors.New("unexpected bytes after gzip stream"))
	}
	return ctx.Err()
}
