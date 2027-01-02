package api

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/Masterminds/semver/v3"
	"golang.org/x/sys/windows/registry"
)

type connectedTrailNVMPreferences struct {
	installRoot, activeVersion string
	autoUse                    bool
	autoDetect                 []string
}

func readConnectedTrailNVMPreferences() (p connectedTrailNVMPreferences, retErr error) {
	const policy = `Software\Policies\Author Software\nvm`
	for _, hive := range []registry.Key{registry.CURRENT_USER, registry.LOCAL_MACHINE} {
		key, err := registry.OpenKey(hive, policy, registry.QUERY_VALUE)
		if err == nil {
			return p, errors.Join(errors.New("NVM shim policy may override the active selection"), key.Close())
		}
		if !errors.Is(err, registry.ErrNotExist) {
			return p, errors.Join(errors.New("NVM shim policy could not be checked"), err)
		}
	}

	const preferences = `Software\Author Software\Preferences\nvm`
	key, err := registry.OpenKey(registry.CURRENT_USER, preferences, registry.QUERY_VALUE)
	if err != nil {
		return p, errors.Join(errors.New("NVM shim preferences could not be read"), err)
	}
	defer func() { retErr = errors.Join(retErr, key.Close()) }()

	mode, kind, err := key.GetStringValue("OperatingMode")
	if err != nil || kind != registry.SZ || mode != "shim" {
		return p, errors.Join(errors.New("NVM operating mode is not configured as shim"), err)
	}
	enabled, kind, err := key.GetIntegerValue("Enabled")
	if err != nil || kind != registry.DWORD || enabled != 1 {
		return p, errors.Join(errors.New("NVM shim operation is not enabled"), err)
	}
	p.installRoot, kind, err = key.GetStringValue("InstallRoot")
	if err != nil || kind != registry.SZ {
		return p, errors.Join(errors.New("NVM shim install root is not configured as a path"), err)
	}
	p.activeVersion, kind, err = key.GetStringValue("ActiveVersion")
	if err != nil || kind != registry.SZ {
		return p, errors.Join(errors.New("NVM shim active version is not configured"), err)
	}
	autoUse, kind, err := key.GetIntegerValue("AutoUse")
	if err != nil || kind != registry.DWORD || autoUse > 1 {
		return p, errors.Join(errors.New("NVM shim AutoUse preference is unverified"), err)
	}
	p.autoUse = autoUse == 1
	if p.autoUse {
		p.autoDetect, kind, err = key.GetStringsValue("AutoDetect")
		if err != nil || kind != registry.MULTI_SZ || len(p.autoDetect) == 0 {
			return p, errors.Join(errors.New("NVM shim AutoUse marker preferences are unverified"), err)
		}
	}
	return p, nil
}

func selectConnectedTrailNVMShimRoot(ctx context.Context, manager, project string,
	readNVM func() (connectedTrailNVMPreferences, error)) (root string, autoUse bool, autoDetect string, err error) {
	if err := ctx.Err(); err != nil {
		return "", false, "", err
	}
	preferences, err := readNVM()
	if err != nil {
		return "", false, "", err
	}
	installs := filepath.Join(manager, "installs")
	if !strings.EqualFold(preferences.installRoot, installs) {
		return "", false, "", errors.New("NVM shim install root does not match the launcher manager")
	}
	if _, err := semver.StrictNewVersion(preferences.activeVersion); err != nil {
		return "", false, "", errors.New("NVM shim active version is not exact")
	}
	root = filepath.Join(installs, "v"+preferences.activeVersion)
	if !ordinaryLocalInstallPath(root, true) {
		return "", false, "", errors.New("NVM shim active version directory is missing or redirected")
	}
	if preferences.autoUse {
		if err := checkConnectedTrailNVMProjectMarkers(ctx, project, preferences.autoDetect); err != nil {
			return "", false, "", err
		}
		autoDetect = strings.Join(preferences.autoDetect, "\x00")
	}
	return root, preferences.autoUse, autoDetect, ctx.Err()
}

func checkConnectedTrailNVMProjectMarkers(ctx context.Context, project string, markers []string) error {
	if !filepath.IsAbs(project) || !isDriveVolume(filepath.VolumeName(project)) || filepath.Clean(project) != project || len(markers) == 0 {
		return errors.New("NVM shim AutoUse marker scope is unverified")
	}
	for _, marker := range markers {
		if !filepath.IsLocal(marker) || filepath.Base(marker) != marker || marker == "." ||
			strings.ContainsAny(marker, ":*?\"<>|\x00") || strings.HasSuffix(marker, ".") || strings.HasSuffix(marker, " ") {
			return errors.New("NVM shim AutoUse marker name is unsupported")
		}
	}
	for dir := project; ; dir = filepath.Dir(dir) {
		for _, marker := range markers {
			if err := ctx.Err(); err != nil {
				return err
			}
			_, err := os.Lstat(filepath.Join(dir, marker))
			if err == nil {
				return errors.New("NVM shim AutoUse project marker makes the global selection ambiguous")
			}
			if !errors.Is(err, fs.ErrNotExist) {
				return errors.Join(errors.New("NVM shim AutoUse project marker could not be checked"), err)
			}
		}
		if filepath.Dir(dir) == dir {
			return nil
		}
	}
}
