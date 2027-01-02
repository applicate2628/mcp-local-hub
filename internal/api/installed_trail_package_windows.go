package api

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

type connectedTrailPackageSelection struct {
	node, metadata             string
	gitRoot, trailHome, homeID string
	legacy                     connectedTrailLegacyInstallation
}

type connectedTrailLegacyInstallation struct {
	launcher, root string
	nvmLauncher    bool
	autoUse        bool
	autoDetect     string
}

type connectedTrailPackageFiles struct {
	version                              string
	node, metadata, entry, git, launcher connectedTrailFilePin
}

// Observe selects the verified bridge's installed runtime and binds it to this
// project's route. Discovery reads files without invoking installed software.
func (s *ConnectedTrailPackageSession) Observe(ctx context.Context, a *API, root string) (*ConnectedTrailPackage, error) {
	if s == nil || a == nil || ctx == nil {
		return nil, ErrConnectedTrailPackageUnverified
	}
	if _, bounded := ctx.Deadline(); !bounded {
		return nil, errors.Join(ErrConnectedTrailPackageUnverified, errors.New("installed Trail discovery requires an operation deadline"))
	}
	route, err := a.verifyConnectedTrailProjectRoute(ctx, root)
	if err != nil {
		return nil, errors.Join(ErrConnectedTrailPackageUnverified, err)
	}
	selected, err := selectConnectedTrailPackage(ctx, route)
	if err != nil {
		return nil, errors.Join(ErrConnectedTrailPackageUnverified, err)
	}
	files, err := observeConnectedTrailPackageFiles(ctx, selected)
	if err != nil {
		return nil, errors.Join(ErrConnectedTrailPackageUnverified, err)
	}
	if err := verifyConnectedTrailSignature(ctx, files.git); err != nil {
		return nil, errors.Join(ErrConnectedTrailPackageUnverified, errors.New("installed Git signature is unverified"), err)
	}
	result := &ConnectedTrailPackage{
		NodeExecutable:    selected.node,
		PackageEntrypoint: files.entry.path,
		Installation:      filepath.Dir(selected.metadata),
		Version:           files.version,
		GitExecutable:     files.git.path,
		TrailHome:         selected.trailHome,
	}
	pin := connectedTrailDistributionPin{
		installation: result.Installation,
		version:      result.Version,
		node:         files.node,
		metadata:     files.metadata,
		entry:        files.entry,
	}
	checkProject := func(ctx context.Context) error {
		currentRoute, err := a.verifyConnectedTrailProjectRoute(ctx, root)
		if err != nil || currentRoute.name != route.name || !route.source.SameSelection(currentRoute.source) {
			return errors.Join(errors.New("selected Trail bridge changed"), err)
		}
		current, err := selectConnectedTrailPackage(ctx, currentRoute)
		if err != nil || current != selected {
			return errors.Join(errors.New("installed Trail runtime selection changed"), err)
		}
		currentFiles, err := observeConnectedTrailPackageFiles(ctx, current)
		if err != nil {
			return err
		}
		if files != currentFiles {
			return errors.New("installed Trail runtime files changed")
		}
		return nil
	}
	comparePublisher := func(ctx context.Context) (*connectedTrailDistributionProof, error) {
		if err := verifyConnectedTrailSignature(ctx, files.node); err != nil {
			return nil, errors.Join(errors.New("installed Node signature is unverified"), err)
		}
		return verifyConnectedTrailDistribution(ctx, result.NodeExecutable, result.Installation, result.Version)
	}
	return s.bindProject(ctx, result, pin, checkProject, comparePublisher)
}

func selectConnectedTrailPackage(ctx context.Context, route *connectedTrailRoute) (connectedTrailPackageSelection, error) {
	var result connectedTrailPackageSelection
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if err := checkConnectedTrailEnvironment(route); err != nil {
		return result, err
	}
	var err error
	if IsManagedTrailManifestName(route.name) {
		record, err := readTrailRuntimeRecord(route.name)
		if err != nil {
			return result, err
		}
		result.node, err = validateTrailRuntimeManifest(ctx, route.source, record, route.projectRoot)
		if err != nil {
			return result, err
		}
		result.metadata = record.ProjectService.CreatedOrigin.ProviderPackageJSONPath
	} else {
		if !legacyConnectedTrailLaunch(route.manifest, route.daemon) {
			return result, errors.New("unsupported connected Trail bridge command")
		}
		result.legacy, err = connectedTrailLauncher(ctx, route.manifest.Command, route.projectRoot, readConnectedTrailNVMPreferences)
		if err != nil {
			return result, err
		}
		name, _, _ := projectProviderOfficialPackage(string(ProjectServiceTrail))
		result.node = filepath.Join(result.legacy.root, "node.exe")
		result.metadata = filepath.Join(result.legacy.root, "node_modules", filepath.FromSlash(name), "package.json")
	}
	if !strings.EqualFold(filepath.Base(result.node), "node.exe") || !ordinaryLocalInstallPath(result.node, false) ||
		!ordinaryLocalInstallPath(result.metadata, false) {
		return result, errors.New("physical Node executable and Trail package metadata are required")
	}
	profile, err := windows.KnownFolderPath(windows.FOLDERID_Profile, 0)
	if err != nil {
		return result, err
	}
	result.trailHome = filepath.Join(profile, ".trail")
	if override := os.Getenv("TRAIL_HOME"); override != "" && !strings.EqualFold(override, result.trailHome) {
		return result, errors.New("unsupported TRAIL_HOME override")
	}
	if !ordinaryLocalInstallPath(result.trailHome, true) {
		return result, errors.New("physical Trail home is required")
	}
	result.homeID, err = projectBindingDirectoryIdentity(result.trailHome)
	if err != nil {
		return result, err
	}
	programFiles, err := windows.KnownFolderPath(windows.FOLDERID_ProgramFiles, 0)
	if err != nil {
		return result, err
	}
	result.gitRoot = filepath.Join(programFiles, "Git")
	return result, ctx.Err()
}

func observeConnectedTrailGit(ctx context.Context, root string) (selected connectedTrailFilePin, err error) {
	cmd := filepath.Join(root, "cmd", "git.exe")
	if !ordinaryLocalInstallPath(cmd, false) || strings.ContainsRune(filepath.Dir(cmd), os.PathListSeparator) {
		return selected, errors.New("physical Git for Windows installation is required")
	}
	err = withConnectedTrailPath(ctx, cmd, false, func(h windows.Handle) error {
		identity, err := serenaTreeHandleIdentity(h, nil)
		if err != nil {
			return err
		}
		if identity.Links <= 1 {
			selected, err = readConnectedTrailRuntimeFile(ctx, cmd, connectedTrailAssetOptions{}, nil)
			return err
		}
		// Git for Windows can hard-link cmd/git.exe to another command. Use
		// it only as a byte reference for the single-link copy in bin.
		if kind, err := windows.GetFileType(h); err != nil || kind != windows.FILE_TYPE_DISK {
			return errors.Join(errors.New("installed Git byte reference must be a disk file"), err)
		}
		digest, err := serenaTreeContentHash(ctx, h, identity)
		if err != nil {
			return err
		}
		bin := filepath.Join(root, "bin", "git.exe")
		if !ordinaryLocalInstallPath(bin, false) {
			return errors.New("physical Git for Windows bin executable is required when cmd has multiple links")
		}
		candidate, err := readConnectedTrailRuntimeFile(ctx, bin, connectedTrailAssetOptions{}, nil)
		if err != nil {
			return err
		}
		if candidate.digest != digest {
			return errors.New("installed Git bin executable differs from cmd")
		}
		selected = candidate
		return nil
	})
	return selected, err
}

func checkConnectedTrailEnvironment(route *connectedTrailRoute) error {
	if len(route.manifest.EnvForwardLocal) != 0 {
		return errors.New("connected Trail bridge forwards environment overrides")
	}
	for key, value := range route.manifest.Env {
		if key != "DO_NOT_TRACK" || value != "1" {
			return errors.New("connected Trail bridge has an unsupported environment override")
		}
	}
	for _, key := range []string{"NODE_OPTIONS", "NODE_PATH", "NODE_COMPILE_CACHE", "NODE_V8_COVERAGE", "GRAFT_DIR", "GRAFT_HOME", "TRAIL_DIR"} {
		if os.Getenv(key) != "" {
			return errors.New("unsupported environment override: " + key)
		}
	}
	return nil
}

// The bridge's bare command requires a lookup. The resulting path is a hint
// only. An NVM shim can identify a launcher in a separate directory from the
// Node installation selected by the manager.
func connectedTrailLauncher(ctx context.Context, command, project string,
	readNVM func() (connectedTrailNVMPreferences, error)) (connectedTrailLegacyInstallation, error) {
	var selected connectedTrailLegacyInstallation
	path := command
	if !filepath.IsAbs(command) {
		if !strings.EqualFold(command, "trail.exe") && !strings.EqualFold(command, "trail") {
			return selected, errors.New("unsupported Trail launcher command")
		}
		for _, name := range []string{command, "trail.exe", "trail.com", "trail.bat", "trail.cmd"} {
			if _, err := os.Lstat(filepath.Join(project, name)); !errors.Is(err, fs.ErrNotExist) {
				return selected, errors.New("Trail launcher is ambiguous in the project directory")
			}
		}
		var err error
		path, err = exec.LookPath(command)
		if err != nil {
			return selected, err
		}
	}
	if !strings.EqualFold(filepath.Base(path), "trail.exe") || !isDriveVolume(filepath.VolumeName(path)) ||
		!filepath.IsAbs(path) || filepath.Clean(path) != path {
		return selected, errors.New("physical Windows Trail launcher is required")
	}
	base := filepath.Dir(path)
	selected.root = base
	if !ordinaryLocalInstallPath(base, true) {
		manager := filepath.Dir(base)
		if !strings.EqualFold(filepath.Base(base), ".nodejs") || !ordinaryLocalInstallPath(manager, true) {
			return selected, errors.New("unsupported Trail launcher directory")
		}
		// Read the native substitute name. Go's path evaluator treats Windows
		// mount-point junctions as irregular files and leaves them unresolved.
		target, relative, err := readRegisteredProjectLink(base)
		physical := strings.TrimPrefix(target, `\??\`)
		direct := strings.EqualFold(filepath.Dir(physical), filepath.Join(manager, "installs"))
		shim := strings.EqualFold(physical, filepath.Join(manager, ".shim"))
		if err != nil || relative || (!direct && !shim) || !ordinaryLocalInstallPath(physical, true) {
			return selected, errors.Join(errors.New("unsupported Trail runtime junction"), err)
		}
		path = filepath.Join(physical, filepath.Base(path))
		selected.nvmLauncher = true
		selected.root = physical
		if shim {
			selected.root, selected.autoUse, selected.autoDetect, err = selectConnectedTrailNVMShimRoot(ctx, manager, project, readNVM)
			if err != nil {
				return selected, err
			}
		}
	}
	if !ordinaryLocalInstallPath(path, false) {
		return selected, errors.New("Trail launcher file is missing or redirected")
	}
	selected.launcher = path
	return selected, ctx.Err()
}

func observeConnectedTrailPackageFiles(ctx context.Context, s connectedTrailPackageSelection) (connectedTrailPackageFiles, error) {
	var result connectedTrailPackageFiles
	name, bin, _ := projectProviderOfficialPackage(string(ProjectServiceTrail))
	installation := filepath.Dir(s.metadata)
	npmRoot := filepath.Dir(filepath.Dir(installation))
	if s.metadata != filepath.Join(npmRoot, filepath.FromSlash(name), "package.json") {
		return result, errors.New("installed Trail metadata path is unverified")
	}
	// Reuse the installed project service's metadata extent budget.
	const metadataMaxBytes = 64 << 20
	var err error
	result.metadata, err = readConnectedTrailRuntimeFile(ctx, s.metadata, connectedTrailAssetOptions{maxBytes: metadataMaxBytes},
		func(h windows.Handle, size int64, _ connectedTrailFilePin) (retErr error) {
			file, err := duplicateConnectedTrailReadFile(h, s.metadata)
			if err != nil {
				return err
			}
			defer func() { retErr = errors.Join(retErr, file.Close()) }()
			raw, err := io.ReadAll(io.NewSectionReader(file, 0, size))
			if err != nil || int64(len(raw)) != size {
				return errors.Join(errors.New("installed Trail metadata read is incomplete"), err)
			}
			metadata, err := parseGlobalProjectProviderMetadata(raw, name, bin)
			if err != nil || metadata.binPath != connectedTrailPublicBin {
				return errors.Join(errors.New("installed Trail package entrypoint is unverified"), err)
			}
			result.version = metadata.version
			return nil
		})
	if err != nil {
		return result, err
	}
	entry := filepath.Join(installation, filepath.FromSlash(connectedTrailPublicBin))
	for _, input := range []struct {
		path string
		pin  *connectedTrailFilePin
	}{{s.node, &result.node}, {entry, &result.entry}} {
		*input.pin, err = readConnectedTrailRuntimeFile(ctx, input.path, connectedTrailAssetOptions{}, nil)
		if err != nil {
			return result, err
		}
	}
	result.git, err = observeConnectedTrailGit(ctx, s.gitRoot)
	if err != nil {
		return result, err
	}
	if s.legacy.launcher != "" {
		// The verified NVM launcher is a hard-linked shim. Discovery observes
		// its identity and content without executing or loading it.
		result.launcher, err = readConnectedTrailRuntimeFile(ctx, s.legacy.launcher, connectedTrailAssetOptions{allowShimLinks: s.legacy.nvmLauncher}, nil)
		if err != nil {
			return result, err
		}
	}
	return result, ctx.Err()
}

type connectedTrailAssetOptions struct {
	maxBytes       int64
	allowShimLinks bool
}

// Runtime inputs are public installed assets. Retain the ordinary path and
// both file identities while reading, independent of Hub state ACLs.
func readConnectedTrailRuntimeFile(ctx context.Context, target string, options connectedTrailAssetOptions,
	use func(windows.Handle, int64, connectedTrailFilePin) error) (pin connectedTrailFilePin, retErr error) {
	var held connectedTrailHandles
	defer func() { retErr = errors.Join(retErr, held.close()) }()
	h, err := held.openPath(ctx, target, false, windows.FILE_SHARE_READ)
	if err != nil {
		return pin, err
	}
	leaf, err := serenaTreeHandleIdentity(h, nil)
	if err != nil {
		return pin, err
	}
	allowShimLinks := options.allowShimLinks && strings.EqualFold(filepath.Base(target), "trail.exe")
	if leaf.Directory || leaf.Links == 0 || leaf.Links != 1 && !allowShimLinks {
		return pin, errors.New("installed Trail input must be an ordinary single-link file")
	}
	if kind, err := windows.GetFileType(h); err != nil || kind != windows.FILE_TYPE_DISK {
		return pin, errors.Join(errors.New("installed Trail input must be a disk file"), err)
	}
	if options.maxBytes > 0 && (leaf.Bytes <= 0 || leaf.Bytes > options.maxBytes) {
		return pin, errors.New("installed Trail metadata is absent or oversized")
	}
	// openPath keeps the immediate parent immediately before the leaf.
	parent, err := serenaTreeHandleIdentity(held[len(held)-2], nil)
	if err != nil || !parent.Directory {
		return pin, errors.Join(errors.New("installed Trail input parent identity is unavailable"), err)
	}
	digest, err := serenaTreeContentHash(ctx, h, leaf)
	if err != nil {
		return pin, err
	}
	pin = connectedTrailFilePin{path: target, parent: parent.Device + ":" + parent.FileID, leaf: leaf.Device + ":" + leaf.FileID, digest: digest}
	if use != nil {
		return pin, errors.Join(use(h, leaf.Bytes, pin), ctx.Err())
	}
	return pin, ctx.Err()
}

func verifyConnectedTrailSignature(ctx context.Context, expected connectedTrailFilePin) error {
	_, err := readConnectedTrailRuntimeFile(ctx, expected.path, connectedTrailAssetOptions{}, func(h windows.Handle, _ int64, current connectedTrailFilePin) error {
		if current != expected {
			return errors.New("installed executable changed before signature verification")
		}
		if _, err := windows.SetFilePointer(h, 0, nil, windows.FILE_BEGIN); err != nil {
			return err
		}
		widePath, err := windows.UTF16PtrFromString(expected.path)
		if err != nil {
			return err
		}
		file := windows.WinTrustFileInfo{FilePath: widePath, File: h}
		file.Size = uint32(unsafe.Sizeof(file))
		data := windows.WinTrustData{
			UIChoice:                        windows.WTD_UI_NONE,
			UnionChoice:                     windows.WTD_CHOICE_FILE,
			FileOrCatalogOrBlobOrSgnrOrCert: unsafe.Pointer(&file),
			StateAction:                     windows.WTD_STATEACTION_VERIFY,
			ProvFlags:                       windows.WTD_CACHE_ONLY_URL_RETRIEVAL | windows.WTD_DISABLE_MD2_MD4,
		}
		data.Size = uint32(unsafe.Sizeof(data))
		verifyErr := windows.WinVerifyTrustEx(0, &windows.WINTRUST_ACTION_GENERIC_VERIFY_V2, &data)
		data.StateAction = windows.WTD_STATEACTION_CLOSE
		return errors.Join(verifyErr, windows.WinVerifyTrustEx(0, &windows.WINTRUST_ACTION_GENERIC_VERIFY_V2, &data), ctx.Err())
	})
	return err
}
