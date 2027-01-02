package api

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"runtime"
	"strings"
)

// This private port is supplied by the original npm process owner. A fake is
// used only for in-memory tests; no caller can submit a process observation.
type globalProjectProviderRuntime interface {
	root(context.Context) (string, error)
	prefix(context.Context) (string, error)
	list(context.Context, string) ([]byte, int, error)
	inspect(context.Context, string, string, string) (globalProjectProviderMetadata, bool, error)
	shimsAbsent(context.Context, string, string) (bool, error)
	install(context.Context, *globalProjectProviderRead, string) (globalProjectProviderInstallOutcome, error)
}

type globalProjectProviderInstallOutcome struct {
	started, settled, exited bool
	exitCode                 int
	version, binPath         string
	matchesInstalled         func([]byte, string) bool
}

type globalProjectProviderRead struct {
	root             string
	list             []byte
	exit             int
	metadata         globalProjectProviderMetadata
	present          bool
	rootRun, listRun int
	err              error
}

func (*globalProjectProviderRead) String() string               { return "<private npm package read>" }
func (r *globalProjectProviderRead) Format(w fmt.State, _ rune) { _, _ = io.WriteString(w, r.String()) }

type globalProjectProviderReadReceiver interface {
	retainPackageRead(*globalProjectProviderRead)
}

// Preparation and latest-version readback both use this observation.
// An absent package never grants permission to start an installation.
func observeGlobalProjectProvider(ctx context.Context, name, bin string, runtime globalProjectProviderRuntime) (read *globalProjectProviderRead, retErr error) {
	read = &globalProjectProviderRead{rootRun: -1, listRun: -1}
	defer func() {
		read.err = retErr
		if receiver, ok := runtime.(globalProjectProviderReadReceiver); ok {
			receiver.retainPackageRead(read)
		}
	}()
	if ctx == nil || ctx.Err() != nil || !projectProviderOriginalObject(runtime) || !projectProviderNPMPackageName.MatchString(name) || !projectProviderNPMBinName.MatchString(bin) {
		return read, errors.New("PROJECT_PROVIDER_CONTEXT_UNAVAILABLE")
	}
	var err error
	read.root, err = runtime.root(ctx)
	if err != nil || !filepath.IsAbs(read.root) || filepath.Clean(read.root) != read.root || strings.ContainsAny(read.root, "\x00\r\n") {
		return read, errors.Join(err, errors.New("PROJECT_PROVIDER_GLOBAL_ROOT_INVALID"))
	}
	list, exit, err := runtime.list(ctx, name)
	read.list, read.exit = bytes.Clone(list), exit
	if err != nil {
		return read, err
	}
	version, listed, err := parseGlobalProjectProviderList(read.list, read.exit, name)
	if err != nil {
		return read, err
	}
	read.metadata, read.present, err = runtime.inspect(ctx, read.root, name, bin)
	if err != nil {
		return read, err
	}
	if listed != read.present || read.present && read.metadata.version != version {
		return read, errors.New("PROJECT_PROVIDER_GLOBAL_OBSERVATION_CONFLICT")
	}
	return read, ctx.Err()
}

func prepareGlobalProjectProvider(ctx context.Context, req ProjectProviderPackageRequest, entry MarketplaceEntry, runtime globalProjectProviderRuntime) (ProjectProviderPackageResult, error) {
	result := ProjectProviderPackageResult{State: "preparation-failed"}
	if ctx == nil || ctx.Err() != nil || runtime == nil || entry.Package == nil {
		return result, errors.New("PROJECT_PROVIDER_CONTEXT_UNAVAILABLE")
	}
	name, bin, official := projectProviderOfficialPackage(entry.Service)
	if !official || entry.ID != req.EntryID || entry.Kind != "project-provider" || entry.Package.Manager != "npm" || entry.Package.Channel != "latest" || entry.Package.Name != name || entry.Package.Bin != bin {
		return result, errors.New("PROJECT_PROVIDER_OFFICIAL_PACKAGE_MISMATCH")
	}
	result.PackageName, result.BinName = name, bin
	if req.Update {
		result.FailureID = "PROJECT_PROVIDER_UPDATE_REQUIRES_EXCLUSION"
		return result, errors.New(result.FailureID)
	}
	initial, err := observeGlobalProjectProvider(ctx, name, bin, runtime)
	if err != nil {
		return result, err
	}
	root := initial.root
	if initial.present {
		result.State, result.ResolvedVersion = "already-prepared", initial.metadata.version
		result.SettlementComplete = true
		return result, nil
	}
	if err = ctx.Err(); err != nil {
		return result, err
	}
	prefix, err := runtime.prefix(ctx)
	if err != nil || !globalProjectProviderRootMatchesPrefix(root, prefix) {
		return result, errors.Join(err, errors.New("PROJECT_PROVIDER_GLOBAL_PREFIX_CONFLICT"))
	}
	absent, err := runtime.shimsAbsent(ctx, prefix, bin)
	if err != nil || !absent {
		return result, errors.Join(err, errors.New("PROJECT_PROVIDER_GLOBAL_SHIM_CONFLICT"))
	}
	// Re-read the selected package and prefix immediately before npm may write.
	currentRoot, err := runtime.root(ctx)
	if err != nil || currentRoot != root {
		return result, errors.Join(err, errors.New("PROJECT_PROVIDER_GLOBAL_ROOT_CHANGED"))
	}
	currentPrefix, err := runtime.prefix(ctx)
	if err != nil || currentPrefix != prefix {
		return result, errors.Join(err, errors.New("PROJECT_PROVIDER_GLOBAL_PREFIX_CONFLICT"))
	}
	list, exit, err := runtime.list(ctx, name)
	if err != nil {
		return result, err
	}
	_, listed, err := parseGlobalProjectProviderList(list, exit, name)
	if err != nil || listed {
		return result, errors.Join(err, errors.New("PROJECT_PROVIDER_GLOBAL_OBSERVATION_CONFLICT"))
	}
	_, present, err := runtime.inspect(ctx, root, name, bin)
	if err != nil || present {
		return result, errors.Join(err, errors.New("PROJECT_PROVIDER_GLOBAL_OBSERVATION_CONFLICT"))
	}
	absent, err = runtime.shimsAbsent(ctx, prefix, bin)
	if err != nil || !absent {
		return result, errors.Join(err, errors.New("PROJECT_PROVIDER_GLOBAL_SHIM_CONFLICT"))
	}
	if err = ctx.Err(); err != nil {
		return result, err
	}
	outcome, err := runtime.install(ctx, initial, prefix)
	if outcome.started {
		result.State = "committed-unverified"
	}
	if !outcome.settled {
		result.State, result.CleanupPending = "settlement-pending", true
	}
	result.SettlementComplete = outcome.settled
	if err != nil || !outcome.started || !outcome.settled || !outcome.exited || outcome.exitCode != 0 {
		return result, errors.Join(err, errors.New("PROJECT_PROVIDER_INSTALL_UNVERIFIED"))
	}
	currentRoot, err = runtime.root(ctx)
	if err != nil || currentRoot != root {
		return result, errors.Join(err, errors.New("PROJECT_PROVIDER_GLOBAL_ROOT_CHANGED"))
	}
	final, err := observeGlobalProjectProvider(ctx, name, bin, runtime)
	if err != nil || final == nil || final.root != root || !final.present ||
		final.metadata.version != outcome.version || final.metadata.binPath != outcome.binPath ||
		final.metadata.inspection == nil || outcome.matchesInstalled == nil ||
		!outcome.matchesInstalled(final.metadata.inspection.manifestBytes, final.metadata.inspection.binSHA) {
		return result, errors.Join(err, errors.New("PROJECT_PROVIDER_GLOBAL_READBACK_UNVERIFIED"))
	}
	finalPrefix, err := runtime.prefix(ctx)
	if err != nil || finalPrefix != prefix {
		return result, errors.Join(err, errors.New("PROJECT_PROVIDER_GLOBAL_PREFIX_CONFLICT"))
	}
	result.State, result.ResolvedVersion = "prepared", final.metadata.version
	result.Published, result.ReadbackVerified = true, true
	return result, nil
}

func globalProjectProviderRootMatchesPrefix(root, prefix string) bool {
	if !filepath.IsAbs(prefix) || filepath.Clean(prefix) != prefix || strings.ContainsAny(prefix, "\x00\r\n") {
		return false
	}
	expected := filepath.Join(prefix, "node_modules")
	if runtime.GOOS == "windows" {
		return strings.EqualFold(root, expected)
	}
	return root == expected
}
