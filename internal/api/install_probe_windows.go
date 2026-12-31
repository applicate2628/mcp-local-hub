package api

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	"mcp-local-hub/internal/binaryadmission"
)

func resolveKiCadMarketplaceInstall(entry *MarketplaceEntry, marker string) (kiCadInstallBinding, string) {
	return resolveKiCadMarketplaceInstallWithVersion(entry, marker, kiCadExecutableVersion)
}

func resolveKiCadMarketplaceInstallWithVersion(entry *MarketplaceEntry, marker string, readVersion func(string) string) (kiCadInstallBinding, string) {
	versionDirectory := filepath.Dir(filepath.Dir(filepath.FromSlash(marker)))
	selector := filepath.Base(versionDirectory)
	if key, override, ambiguous := kiCadExplicitOverride(entry.Env); key != "" {
		binding := kiCadInstallBinding{envKey: key}
		if ambiguous || !kiCadSupportedExecutable(override, selector, readVersion) {
			return binding, "override " + key + " does not identify a supported local KiCad executable"
		}
		binding.path = override
		return binding, ""
	}

	legacyProgramFolder := filepath.Dir(filepath.Dir(versionDirectory))
	if path := kiCadInstallInProgramFolder(legacyProgramFolder, selector, readVersion); path != "" {
		return kiCadInstallBinding{path: path, envKey: kiCadCLIEnvironment}, ""
	}
	for _, folder := range []*windows.KNOWNFOLDERID{
		windows.FOLDERID_ProgramFiles,
		windows.FOLDERID_ProgramFilesX64,
		windows.FOLDERID_ProgramFilesX86,
		windows.FOLDERID_UserProgramFiles,
	} {
		root, err := windows.KnownFolderPath(folder, windows.KF_FLAG_DONT_VERIFY)
		if err == nil && !strings.EqualFold(root, legacyProgramFolder) {
			if path := kiCadInstallInProgramFolder(root, selector, readVersion); path != "" {
				return kiCadInstallBinding{path: path, envKey: kiCadCLIEnvironment}, ""
			}
		}
	}
	if path := registeredKiCadInstall(selector, readVersion); path != "" {
		return kiCadInstallBinding{path: path, envKey: kiCadCLIEnvironment}, ""
	}
	return kiCadInstallBinding{}, "does not exist"
}

func kiCadExplicitOverride(env map[string]string) (key, value string, ambiguous bool) {
	// Entry declarations are more specific than the Hub's inherited environment.
	// Within each source the package's canonical variable takes precedence.
	keys := [...]string{kiCadCLIEnvironment, kiCadInteroperableEnvironment}
	for _, candidate := range keys {
		key, value = "", ""
		for declaredKey, declaredValue := range env {
			if strings.EqualFold(declaredKey, candidate) {
				if key != "" {
					return candidate, "", true
				}
				key, value = declaredKey, declaredValue
			}
		}
		if key != "" {
			return key, value, false
		}
	}
	for _, candidate := range keys {
		if value, present := os.LookupEnv(candidate); present {
			return candidate, value, false
		}
	}
	return "", "", false
}

func kiCadExecutableVersion(path string) string {
	var ignored windows.Handle
	size, err := windows.GetFileVersionInfoSize(path, &ignored)
	if err != nil || size == 0 {
		return ""
	}
	data := make([]byte, size)
	if err := windows.GetFileVersionInfo(path, 0, size, unsafe.Pointer(&data[0])); err != nil {
		return ""
	}
	var info *windows.VS_FIXEDFILEINFO
	var length uint32
	if err := windows.VerQueryValue(unsafe.Pointer(&data[0]), `\`, unsafe.Pointer(&info), &length); err != nil ||
		info == nil || uintptr(length) < unsafe.Sizeof(*info) || info.Signature != 0xfeef04bd {
		return ""
	}
	return strconv.FormatUint(uint64(info.ProductVersionMS>>16), 10)
}

func isDriveVolume(volume string) bool {
	return len(volume) == 2 && volume[1] == ':' && ((volume[0] >= 'A' && volume[0] <= 'Z') || (volume[0] >= 'a' && volume[0] <= 'z'))
}

func kiCadInstallInProgramFolder(root, selector string, readVersion func(string) string) string {
	if !ordinaryLocalInstallPath(root, true) {
		return ""
	}
	dir := filepath.Join(root, kiCadProduct)
	if !ordinaryLocalInstallPath(dir, true) {
		return ""
	}
	versions, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	for _, entry := range versions {
		if entry.IsDir() && kiCadVersionMatches(selector, entry.Name()) {
			if path := kiCadMarker(filepath.Join(dir, entry.Name()), selector, readVersion); path != "" {
				return path
			}
		}
	}
	return ""
}

func registeredKiCadInstall(selector string, readVersion func(string) string) string {
	const uninstallPath = `SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall`
	for _, h := range []struct {
		key  registry.Key
		view uint32
	}{
		{registry.CURRENT_USER, 0},
		{registry.LOCAL_MACHINE, registry.WOW64_64KEY},
		{registry.LOCAL_MACHINE, registry.WOW64_32KEY},
	} {
		key, err := registry.OpenKey(h.key, uninstallPath, registry.ENUMERATE_SUB_KEYS|h.view)
		if err != nil {
			continue
		}
		names, err := key.ReadSubKeyNames(-1)
		if err != nil {
			key.Close()
			continue
		}
		path := kiCadInstallInUninstallKey(names, selector, func(name, major string) string {
			return kiCadInstallFromRegistration(key, h.view, name, selector, major, readVersion)
		})
		key.Close()
		if path != "" {
			return path
		}
	}
	return ""
}

func kiCadInstallInUninstallKey(names []string, selector string, candidate func(name, major string) string) string {
	// Registry enumeration does not promise an order. Sort within the
	// current hive and view, preserving the caller's source priority.
	slices.Sort(names)
	for _, name := range names {
		major := kiCadUninstallKeyMajor(name)
		if kiCadVersionMatches(selector, major) {
			if path := candidate(name, major); path != "" {
				return path
			}
		}
	}
	return ""
}

func kiCadInstallFromRegistration(key registry.Key, view uint32, name, selector, major string, readVersion func(string) string) string {
	entry, err := registry.OpenKey(key, name, registry.QUERY_VALUE|view)
	if err != nil {
		return ""
	}
	version, _, versionErr := entry.GetStringValue("DisplayVersion")
	root, kind, rootErr := entry.GetStringValue("InstallLocation")
	entry.Close()
	if versionErr != nil || rootErr != nil {
		return ""
	}
	if kind == registry.EXPAND_SZ {
		root, err = registry.ExpandString(root)
		if err != nil {
			return ""
		}
	}
	return kiCadRegisteredMarker(selector, major, version, root, readVersion)
}

func kiCadRegisteredMarker(selector, keyMajor, version, root string, readVersion func(string) string) string {
	if !kiCadVersionMatches(selector, keyMajor) || kiCadVersionMajor(version) != keyMajor {
		return ""
	}
	return kiCadMarker(root, selector, readVersion)
}

func kiCadUninstallKeyMajor(name string) string {
	product, version, ok := strings.Cut(name, " ")
	if !ok || !strings.EqualFold(product, kiCadProduct) {
		return ""
	}
	return kiCadVersionMajor(version)
}

func kiCadVersionMatches(selector, version string) bool {
	major := kiCadVersionMajor(version)
	match, err := filepath.Match(selector, major)
	return major != "" && err == nil && match
}

func kiCadVersionMajor(version string) string {
	majorText, _, _ := strings.Cut(version, ".")
	if majorText == "" || majorText[0] == '0' {
		return ""
	}
	for part := range strings.SplitSeq(version, ".") {
		if part == "" || strings.IndexFunc(part, func(r rune) bool { return r < '0' || r > '9' }) >= 0 {
			return ""
		}
	}
	return majorText
}

func kiCadMarker(root, selector string, readVersion func(string) string) string {
	root = strings.TrimRight(root, `/\`)
	if ordinaryLocalInstallPath(root, true) {
		if path := filepath.Join(root, "bin", kiCadExecutable); kiCadSupportedExecutable(path, selector, readVersion) {
			return path
		}
	}
	return ""
}

// Directory and registration versions are discovery hints. The selected file
// must be a native process image with a product version supported by the catalog.
func kiCadSupportedExecutable(path, selector string, readVersion func(string) string) bool {
	return strings.EqualFold(filepath.Base(path), kiCadExecutable) &&
		kiCadUsableMarker(path) &&
		binaryadmission.ValidateWindowsNativeImage(path) == nil &&
		kiCadVersionMatches(selector, readVersion(path))
}

func kiCadUsableMarker(path string) bool {
	// Manifest environment values are expanded on read. A path that is
	// interpreted as a variable cannot bind the same file for launch.
	return !containsUnsafeMarketplaceText(path) && os.Expand(path, func(string) string { return "" }) == path && ordinaryLocalInstallPath(path, false)
}

// A registry string is only a hint. Validate drive and components before I/O,
// and inspect ancestors in order so a redirect cannot turn a local install
// hint into a filesystem probe of an unrelated or remote path.
func ordinaryLocalInstallPath(path string, directory bool) bool {
	path = filepath.FromSlash(path)
	volume := filepath.VolumeName(path)
	if !isDriveVolume(volume) || !filepath.IsAbs(path) || filepath.Clean(path) != path || len(path) <= len(volume)+1 {
		return false
	}
	root := volume + `\`
	relative := path[len(root):]
	if !filepath.IsLocal(relative) || strings.ContainsAny(relative, `:*?"<>|`) {
		return false
	}
	rootUTF16, err := windows.UTF16PtrFromString(root)
	if err != nil {
		return false
	}
	if drive := windows.GetDriveType(rootUTF16); drive != windows.DRIVE_FIXED && drive != windows.DRIVE_REMOVABLE {
		return false
	}
	for component := range strings.SplitSeq(relative, `\`) {
		if strings.HasSuffix(component, ".") || strings.HasSuffix(component, " ") {
			return false
		}
		root = filepath.Join(root, component)
		p, err := windows.UTF16PtrFromString(root)
		if err != nil {
			return false
		}
		attrs, err := windows.GetFileAttributes(p)
		if err != nil || attrs&(windows.FILE_ATTRIBUTE_REPARSE_POINT|windows.FILE_ATTRIBUTE_DEVICE) != 0 {
			return false
		}
		if wantDir := root != path || directory; (attrs&windows.FILE_ATTRIBUTE_DIRECTORY != 0) != wantDir {
			return false
		}
	}
	return true
}
