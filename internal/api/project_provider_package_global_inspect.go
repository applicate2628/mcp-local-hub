package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
)

// An inspection is issued only by this original filesystem receiver. It keeps
// the actual identities and close outcomes; it is not a public path authority.
type globalProjectProviderInspection struct {
	self                                                                                 *globalProjectProviderInspection
	root, packageName, binName                                                           string
	rootInfo, packageInfo, manifestInfo, binInfo                                         os.FileInfo
	manifestBytes                                                                        []byte
	binSHA                                                                               string
	binBytes                                                                             int64
	rootCloseAttempted, packageCloseAttempted, manifestCloseAttempted, binCloseAttempted bool
	rootCloseErr, packageCloseErr, manifestCloseErr, binCloseErr                         error
	err                                                                                  error
}

func (*globalProjectProviderInspection) String() string {
	return "<private installed package inspection>"
}
func (o *globalProjectProviderInspection) Format(w fmt.State, _ rune) {
	_, _ = io.WriteString(w, o.String())
}

// The npm-reported root and the actual opened package are observed separately.
// os.Root keeps manifest and bin lookups beneath the selected package root.
func inspectGlobalProjectProvider(ctx context.Context, npmRoot, packageName, binName string) (metadata globalProjectProviderMetadata, present bool, retErr error) {
	inspection := &globalProjectProviderInspection{root: npmRoot, packageName: packageName, binName: binName}
	inspection.self = inspection
	defer func() { inspection.err = retErr; metadata.inspection = inspection }()
	if ctx == nil || ctx.Err() != nil || !filepath.IsAbs(npmRoot) || filepath.Clean(npmRoot) != npmRoot || !projectProviderNPMPackageName.MatchString(packageName) || !projectProviderNPMBinName.MatchString(binName) {
		return metadata, false, errors.New("PROJECT_PROVIDER_GLOBAL_ROOT_INVALID")
	}
	root, err := os.OpenRoot(npmRoot)
	if errors.Is(err, os.ErrNotExist) {
		if _, freshErr := os.Lstat(npmRoot); !errors.Is(freshErr, os.ErrNotExist) {
			return metadata, false, errors.Join(freshErr, errors.New("PROJECT_PROVIDER_GLOBAL_TARGET_CHANGED"))
		}
		return metadata, false, nil
	}
	if err != nil {
		return metadata, false, err
	}
	defer func() {
		inspection.rootCloseAttempted = true
		inspection.rootCloseErr = root.Close()
		retErr = errors.Join(retErr, inspection.rootCloseErr)
	}()
	rootBefore, err := root.Stat(".")
	if err != nil || !rootBefore.IsDir() {
		return metadata, false, errors.Join(err, errors.New("PROJECT_PROVIDER_GLOBAL_ROOT_INVALID"))
	}
	inspection.rootInfo = rootBefore
	_, err = root.Lstat(packageName)
	if errors.Is(err, os.ErrNotExist) {
		_, againErr := root.Lstat(packageName)
		currentRoot, rootErr := os.Stat(npmRoot)
		if !errors.Is(againErr, os.ErrNotExist) || rootErr != nil || !os.SameFile(rootBefore, currentRoot) {
			return metadata, false, errors.Join(againErr, rootErr, errors.New("PROJECT_PROVIDER_GLOBAL_TARGET_CHANGED"))
		}
		return metadata, false, nil
	}
	if err != nil {
		return metadata, false, err
	}
	packageBefore, err := root.Stat(packageName)
	if err != nil || !packageBefore.IsDir() {
		return metadata, false, errors.Join(err, errors.New("PROJECT_PROVIDER_PACKAGE_PATH_INVALID"))
	}
	inspection.packageInfo = packageBefore
	pkg, err := root.OpenRoot(packageName)
	if err != nil {
		return metadata, false, err
	}
	defer func() {
		inspection.packageCloseAttempted = true
		inspection.packageCloseErr = pkg.Close()
		retErr = errors.Join(retErr, inspection.packageCloseErr)
	}()
	opened, err := pkg.Stat(".")
	if err != nil || !os.SameFile(packageBefore, opened) {
		return metadata, false, errors.Join(err, errors.New("PROJECT_PROVIDER_PACKAGE_CHANGED"))
	}
	manifest, err := pkg.Open("package.json")
	if err != nil {
		return metadata, false, errors.Join(err, errors.New("PROJECT_PROVIDER_PACKAGE_METADATA_INVALID"))
	}
	before, statErr := manifest.Stat()
	if statErr != nil || !before.Mode().IsRegular() {
		inspection.manifestCloseAttempted = true
		inspection.manifestCloseErr = manifest.Close()
		return metadata, false, errors.Join(statErr, inspection.manifestCloseErr, errors.New("PROJECT_PROVIDER_PACKAGE_METADATA_INVALID"))
	}
	inspection.manifestInfo = before
	var contents bytes.Buffer
	buffer := make([]byte, 32*1024)
	var readErr error
	for readErr == nil {
		if readErr = ctx.Err(); readErr != nil {
			break
		}
		n, nextErr := manifest.Read(buffer)
		if n > 0 {
			_, _ = contents.Write(buffer[:n])
		}
		if errors.Is(nextErr, io.EOF) {
			break
		}
		if n == 0 && nextErr == nil {
			readErr = io.ErrNoProgress
			break
		}
		readErr = nextErr
	}
	raw := contents.Bytes()
	inspection.manifestBytes = bytes.Clone(raw)
	after, afterErr := manifest.Stat()
	closeErr := manifest.Close()
	inspection.manifestCloseAttempted, inspection.manifestCloseErr = true, closeErr
	if readErr != nil || afterErr != nil || closeErr != nil || !os.SameFile(before, after) || before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) || int64(len(raw)) != before.Size() {
		return metadata, false, errors.Join(readErr, afterErr, closeErr, errors.New("PROJECT_PROVIDER_PACKAGE_METADATA_CHANGED"))
	}
	metadata, err = parseGlobalProjectProviderMetadata(raw, packageName, binName)
	if err != nil {
		return metadata, false, err
	}
	bin, err := pkg.Open(path.Clean(metadata.binPath))
	if err != nil {
		return metadata, false, errors.Join(err, errors.New("PROJECT_PROVIDER_BIN_UNAVAILABLE"))
	}
	binInfo, binErr := bin.Stat()
	if binErr != nil || !binInfo.Mode().IsRegular() {
		inspection.binCloseAttempted, inspection.binCloseErr = true, bin.Close()
		return metadata, false, errors.Join(binErr, inspection.binCloseErr, errors.New("PROJECT_PROVIDER_BIN_UNAVAILABLE"))
	}
	inspection.binInfo = binInfo
	hash := sha256.New()
	buffer = make([]byte, 32*1024)
	var binReadErr error
	for binReadErr == nil {
		if binReadErr = ctx.Err(); binReadErr != nil {
			break
		}
		n, nextErr := bin.Read(buffer)
		if n > 0 {
			_, _ = hash.Write(buffer[:n])
			inspection.binBytes += int64(n)
		}
		if errors.Is(nextErr, io.EOF) {
			break
		}
		if n == 0 && nextErr == nil {
			binReadErr = io.ErrNoProgress
			break
		}
		binReadErr = nextErr
	}
	binAfter, afterBinErr := bin.Stat()
	inspection.binCloseAttempted, inspection.binCloseErr = true, bin.Close()
	if binReadErr != nil || afterBinErr != nil || inspection.binCloseErr != nil || !os.SameFile(binInfo, binAfter) || binInfo.Size() != binAfter.Size() || !binInfo.ModTime().Equal(binAfter.ModTime()) || inspection.binBytes != binInfo.Size() {
		return metadata, false, errors.Join(binReadErr, afterBinErr, inspection.binCloseErr, errors.New("PROJECT_PROVIDER_BIN_CHANGED"))
	}
	inspection.binSHA = hex.EncodeToString(hash.Sum(nil))
	currentBin, binErr := pkg.Stat(path.Clean(metadata.binPath))
	currentManifest, manifestErr := pkg.Stat("package.json")
	currentPackage, packageErr := root.Stat(packageName)
	currentRoot, rootErr := os.Stat(npmRoot)
	if binErr != nil || manifestErr != nil || packageErr != nil || rootErr != nil || !os.SameFile(binInfo, currentBin) || !os.SameFile(before, currentManifest) || before.Size() != currentManifest.Size() || !before.ModTime().Equal(currentManifest.ModTime()) || !os.SameFile(packageBefore, currentPackage) || !os.SameFile(rootBefore, currentRoot) {
		return metadata, false, errors.Join(binErr, manifestErr, packageErr, rootErr, errors.New("PROJECT_PROVIDER_GLOBAL_TARGET_CHANGED"))
	}
	if err = ctx.Err(); err != nil {
		return metadata, false, err
	}
	return metadata, true, nil
}
