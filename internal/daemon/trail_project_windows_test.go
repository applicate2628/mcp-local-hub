package daemon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"golang.org/x/sys/windows"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/winvolume"
)

const trailQualificationEntry = "dist/bin/trail.js"

// TestTrailProjectNativeStartupQualification uses an explicitly selected
// private workspace with a prebuilt Trail cache. No package installation,
// project initialization, profile updates or hook setup runs in this test.
func TestTrailProjectNativeStartupQualification(t *testing.T) {
	private := os.Getenv("MCPHUB_TRAIL_QUALIFY_ROOT")
	if private == "" {
		t.Skip("explicit private Trail startup qualification required")
	}
	private = canonicalTrailQualificationDir(t, private)
	if tmp := canonicalTrailQualificationDir(t, os.TempDir()); tmp != private {
		t.Fatal("the Go temp root must be the selected private Trail qualification root")
	}
	workspace := canonicalTrailQualificationDir(t, os.Getenv("MCPHUB_TRAIL_QUALIFY_WORKSPACE"))
	if rel, err := filepath.Rel(private, workspace); err != nil || rel == "." || !filepath.IsLocal(rel) {
		t.Fatal("the Trail fixture workspace must be inside the private qualification root")
	}
	cache := trailQualificationCache(t, workspace)
	_ = trailQualificationTree(t, cache, "")
	wantQuery := os.Getenv("MCPHUB_TRAIL_QUALIFY_QUERY")
	wantMatch := os.Getenv("MCPHUB_TRAIL_QUALIFY_MATCH")
	if strings.TrimSpace(wantQuery) == "" || strings.TrimSpace(wantMatch) == "" {
		t.Fatal("the fixture requires an explicit known query and result witness")
	}
	node := trailQualificationRegularFile(t, os.Getenv("MCPHUB_TRAIL_QUALIFY_NODE"))
	if !strings.EqualFold(filepath.Base(node), "node.exe") {
		t.Fatal("select the installed Node image directly")
	}
	packageJSON := trailQualificationRegularFile(t, os.Getenv("MCPHUB_TRAIL_QUALIFY_PACKAGE_JSON"))
	packageRoot := filepath.Dir(packageJSON)
	if filepath.Base(packageJSON) != "package.json" || filepath.Base(packageRoot) != "trail-code" || filepath.Base(filepath.Dir(packageRoot)) != "@trailhq" {
		t.Fatal("select the qualified @trailhq/trail-code package.json")
	}
	metadata, err := os.ReadFile(packageJSON)
	if err != nil {
		t.Fatal(err)
	}
	var pkg struct {
		Name    string            `json:"name"`
		Version string            `json:"version"`
		Bin     map[string]string `json:"bin"`
	}
	if err := json.Unmarshal(metadata, &pkg); err != nil || pkg.Name != "@trailhq/trail-code" || pkg.Version == "" || pkg.Bin["trail"] != trailQualificationEntry {
		t.Fatal("the installed package does not match the qualified Trail entry layout")
	}
	// Stage the installed package bytes in private storage before running the
	// real entry point. The running process need not write to the installed
	// package to resolve any of its own files.
	beforePackage := trailQualificationTree(t, packageRoot, "")
	fixture := t.TempDir()
	staged := filepath.Join(fixture, "provider")
	if err := os.CopyFS(staged, os.DirFS(packageRoot)); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(beforePackage, trailQualificationTree(t, staged, "")) {
		t.Fatal("the staged Trail package differs from the selected installed source")
	}
	entry := filepath.Join(staged, filepath.FromSlash(trailQualificationEntry))
	nodeDigest := trailQualificationDigest(t, node)
	beforeWorkspace := trailQualificationTree(t, workspace, cache)
	home, temp := filepath.Join(fixture, "home"), filepath.Join(fixture, "temp")
	directories := []string{temp}
	if provisioned := os.Getenv("MCPHUB_TRAIL_QUALIFY_HOME"); provisioned != "" {
		home = canonicalTrailQualificationDir(t, provisioned)
		rel, err := filepath.Rel(private, home)
		insideHome, homeErr := filepath.Rel(home, workspace)
		insideWorkspace, workspaceErr := filepath.Rel(workspace, home)
		if err != nil || rel == "." || !filepath.IsLocal(rel) ||
			homeErr == nil && filepath.IsLocal(insideHome) || workspaceErr == nil && filepath.IsLocal(insideWorkspace) {
			t.Fatal("a provisioned Trail profile must be a separate directory inside the private qualification root")
		}
	} else {
		directories = append(directories, filepath.Join(home, "AppData", "Local"), filepath.Join(home, "AppData", "Roaming"))
	}
	for _, dir := range directories {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	beforeHome := trailQualificationTree(t, home, "")
	t.Cleanup(func() {
		assertTrailQualificationTreeUnchanged(t, "synthetic workspace outside its cache", beforeWorkspace, trailQualificationTree(t, workspace, cache), true)
		assertTrailQualificationTreeUnchanged(t, "private profile", beforeHome, trailQualificationTree(t, home, ""), true)
		assertTrailQualificationTreeUnchanged(t, "installed package", beforePackage, trailQualificationTree(t, packageRoot, ""), false)
		_ = trailQualificationTree(t, cache, "")
	})
	state := filepath.Join(fixture, "hub-state")
	t.Cleanup(api.SetDaemonStateRootForTest(state))
	if err := api.BlessDefaultTrustedRoot(workspace); err != nil {
		t.Fatal(err)
	}
	selector, err := api.ProjectBindingSelector(workspace)
	if err != nil {
		t.Fatal(err)
	}
	component, stopComponent := context.WithCancel(t.Context())
	defer stopComponent()
	ctx, cancel := context.WithTimeout(component, api.DefaultReconcileTimeout)
	defer cancel()
	parent, err := CaptureStdioLaunchContext(component)
	if err != nil {
		t.Fatal(err)
	}
	env, unset := trailQualificationEnvironment(t, parent, home, temp)
	prepares, starts := 0, 0
	var original *StdioHost
	backend, err := NewTrailProjectStdio(component, TrailProjectStdioConfig{
		Workspace: workspace, Selector: selector,
		Prepare: func(lifetime context.Context) (*StdioHost, error) {
			prepares++
			var err error
			original, err = NewPreparedTrailProjectHost(lifetime, StdioLaunchInputs{Context: parent, Config: HostConfig{
				Command: node, Args: []string{entry, "mcp", workspace}, WorkingDir: workspace,
				Env: env, UnsetEnv: unset, LogPath: filepath.Join(fixture, "trail-stderr.log"),
			}})
			return original, err
		},
		GuardStart: func(_ context.Context, lifetime context.Context, prepared api.ProjectServicePreparedLaunch, start func() error) error {
			if !trailProjectTrackingOptedOut(prepared) {
				t.Fatal("the original prepared Trail launch is missing the managed tracking opt-out")
			}
			profile, err := prepared.ProjectServiceExecutionProfile(lifetime)
			if err != nil || profile.CommandPath != node || profile.WorkingDirectory != workspace ||
				!reflect.DeepEqual(profile.Arguments, []string{entry, "mcp", workspace}) {
				t.Fatal("the original prepared Trail launch differs from the selected qualification input")
			}
			if trailQualificationDigest(t, node) != nodeDigest || !reflect.DeepEqual(beforePackage, trailQualificationTree(t, staged, "")) {
				t.Fatal("the original Trail source changed before launch")
			}
			for key, value := range env {
				if present, exact := prepared.EnvironmentValueMatches(key, value); !present || !exact {
					t.Fatalf("prepared private environment differs at %s", key)
				}
			}
			for _, key := range []string{"NODE_OPTIONS", "NODE_PATH", "GRAFT_DIR", "MCPHUB_PROJECT_PROXY_LAUNCH"} {
				if present, _ := prepared.EnvironmentValueMatches(key, ""); present {
					t.Fatalf("prepared Trail launch inherited %s", key)
				}
			}
			starts++
			return start()
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := backend.Stop(); err != nil {
			t.Errorf("Trail backend cleanup: %v", err)
		}
	})
	if prepares != 0 || starts != 0 || original != nil || backend.(*trailProjectStdio).BackendUnsettled() {
		t.Fatal("Trail backend acquired resources before first use")
	}
	endpoint, err := backend.Materialize(ctx)
	if err != nil {
		t.Fatalf("Trail startup and initialize: %v", err)
	}
	defer endpoint.Close()
	identity, _, recorded := original.NativeExit()
	if !recorded || !identity.Known || identity.NativeBirthFILETIME == 0 || prepares != 1 || starts != 1 {
		t.Fatal("the first real operation did not publish exactly one original native child")
	}
	list := trailQualificationRPC(t, ctx, endpoint, "tools/list", nil)
	var catalog struct{ Tools []struct{ Name string } }
	if err := json.Unmarshal(list, &catalog); err != nil {
		t.Fatal("Trail tools/list returned an invalid catalog")
	}
	found := false
	for _, tool := range catalog.Tools {
		if tool.Name == "trail_find_code" {
			found = true
		}
	}
	if !found {
		t.Fatal("the original Trail backend did not list trail_find_code")
	}
	params, err := json.Marshal(map[string]any{"name": "trail_find_code", "arguments": map[string]string{"query": wantQuery}})
	if err != nil {
		t.Fatal(err)
	}
	if result := trailQualificationRPC(t, ctx, endpoint, "tools/call", params); !bytes.Contains(result, []byte(wantMatch)) {
		t.Fatal("Trail did not return the private project fixture witness")
	}
	first := original
	second, err := backend.Materialize(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	secondIdentity, _, recorded := original.NativeExit()
	if !recorded || original != first || secondIdentity != identity || prepares != 1 || starts != 1 {
		t.Fatal("same-workspace acquisition replaced its original Trail backend")
	}
	if result := trailQualificationRPC(t, ctx, second, "tools/call", params); !bytes.Contains(result, []byte(wantMatch)) {
		t.Fatal("reused Trail backend did not return the same project fixture witness")
	}
	if err := backend.Stop(); err != nil {
		t.Fatal(err)
	}
	cleanup, done := context.WithTimeout(context.Background(), api.DefaultReconcileTimeout)
	defer done()
	receipt, err := first.StopObserved(cleanup)
	if err != nil || !receipt.Complete() || receipt.NoNativeAttempt || receipt.OriginalIdentity != identity ||
		receipt.NativeSettlement == nil || receipt.NativeSettlement.Snapshot().FinalActive != 0 || backend.(*trailProjectStdio).BackendUnsettled() {
		t.Fatalf("the exact Trail original Job did not settle: %v", err)
	}
}

func trailQualificationCache(t *testing.T, workspace string) string {
	t.Helper()
	// Trail's provisioned owner recognizes the wired .trail/cache layout
	// and the unwired graft fallback. Qualify one prebuilt context per run.
	var cache string
	for _, candidate := range []string{filepath.Join(workspace, ".trail", "cache"), filepath.Join(workspace, "graft")} {
		if _, err := os.Lstat(candidate); errors.Is(err, fs.ErrNotExist) {
			continue
		} else if err != nil {
			t.Fatal(err)
		}
		if cache != "" || canonicalTrailQualificationDir(t, candidate) != candidate {
			t.Fatal("Trail qualification requires one physically local prebuilt context")
		}
		cache = candidate
	}
	if cache == "" {
		t.Fatal("the prebuilt Trail project context is missing")
	}
	return cache
}

func canonicalTrailQualificationDir(t *testing.T, path string) string {
	t.Helper()
	path = filepath.Clean(path)
	volume := filepath.VolumeName(path)
	if len(volume) != 2 || volume[1] != ':' || !filepath.IsAbs(path) {
		t.Fatal("Trail qualification directories must be absolute local drive paths")
	}
	current := volume + `\`
	for _, segment := range strings.Split(strings.TrimPrefix(path[len(volume):], `\`), `\`) {
		if segment == "" {
			continue
		}
		current = filepath.Join(current, segment)
		checkTrailQualificationDirectory(t, current)
	}
	canonical, err := api.CanonicalWorkspacePath(path)
	if err != nil {
		t.Fatal(err)
	}
	return canonical
}

func checkTrailQualificationDirectory(t *testing.T, path string) {
	t.Helper()
	ptr, err := windows.UTF16PtrFromString(winvolume.Win32Path(path))
	if err != nil {
		t.Fatal(err)
	}
	attrs, err := windows.GetFileAttributes(ptr)
	if err != nil || attrs&windows.FILE_ATTRIBUTE_DIRECTORY == 0 || attrs&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		t.Fatalf("Trail qualification requires ordinary directories: %v", err)
	}
}

func trailQualificationRegularFile(t *testing.T, path string) string {
	t.Helper()
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || len(filepath.VolumeName(path)) != 2 {
		t.Fatal("Trail qualification requires an explicit absolute file path")
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		t.Fatalf("the selected Trail qualification input is not an ordinary file: %v", err)
	}
	return path
}

func trailQualificationDigest(t *testing.T, path string) [sha256.Size]byte {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	hash := sha256.New()
	_, err = io.Copy(hash, file)
	closeErr := file.Close()
	if err != nil || closeErr != nil {
		t.Fatalf("Trail qualification could not digest selected bytes: read=%v close=%v", err, closeErr)
	}
	return [sha256.Size]byte(hash.Sum(nil))
}

type trailQualificationTreeEntry struct {
	directory bool
	digest    [sha256.Size]byte
}

func assertTrailQualificationTreeUnchanged(t *testing.T, label string, before, after map[string]trailQualificationTreeEntry, reportPaths bool) {
	t.Helper()
	var added, removed, changed []string
	for path, original := range before {
		current, exists := after[path]
		switch {
		case !exists:
			removed = append(removed, filepath.ToSlash(path))
		case current != original:
			changed = append(changed, filepath.ToSlash(path))
		}
	}
	for path := range after {
		if _, exists := before[path]; !exists {
			added = append(added, filepath.ToSlash(path))
		}
	}
	if len(added)+len(removed)+len(changed) == 0 {
		return
	}
	if !reportPaths {
		t.Errorf("Trail changed %s: added=%d removed=%d changed=%d", label, len(added), len(removed), len(changed))
		return
	}
	sort.Strings(added)
	sort.Strings(removed)
	sort.Strings(changed)
	t.Errorf("Trail changed %s: added=%q removed=%q changed=%q", label, added, removed, changed)
}

func trailQualificationTree(t *testing.T, root, skip string) map[string]trailQualificationTreeEntry {
	t.Helper()
	tree := make(map[string]trailQualificationTreeEntry)
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == skip {
			return filepath.SkipDir
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if entry.IsDir() {
			checkTrailQualificationDirectory(t, path)
			tree[rel] = trailQualificationTreeEntry{directory: true}
			return nil
		}
		if !entry.Type().IsRegular() {
			return fs.ErrInvalid
		}
		tree[rel] = trailQualificationTreeEntry{digest: trailQualificationDigest(t, path)}
		return nil
	})
	if err != nil {
		t.Fatalf("Trail qualification inventory requires ordinary files: %v", err)
	}
	return tree
}

func trailQualificationEnvironment(t *testing.T, parent *StdioLaunchContext, home, temp string) (map[string]string, []string) {
	t.Helper()
	system, _ := parent.LookupEnvironment("SystemRoot")
	if !filepath.IsAbs(system) {
		t.Fatal("the native Trail qualification requires SystemRoot")
	}
	path := filepath.Join(system, "System32")
	if git := os.Getenv("MCPHUB_TRAIL_QUALIFY_GIT"); git != "" {
		git = trailQualificationRegularFile(t, git)
		path += string(os.PathListSeparator) + filepath.Dir(git)
	}
	env := map[string]string{
		"SystemRoot": system, "WINDIR": system, "PATH": path,
		"HOME": home, "USERPROFILE": home, "HOMEDRIVE": filepath.VolumeName(home),
		"HOMEPATH": home[len(filepath.VolumeName(home)):], "APPDATA": filepath.Join(home, "AppData", "Roaming"),
		"LOCALAPPDATA": filepath.Join(home, "AppData", "Local"), "CODEX_HOME": filepath.Join(home, ".codex"),
		"XDG_CONFIG_HOME": filepath.Join(home, ".config"), "XDG_CACHE_HOME": filepath.Join(home, ".cache"),
		"XDG_DATA_HOME": filepath.Join(home, ".local", "share"), "XDG_STATE_HOME": filepath.Join(home, ".local", "state"),
		"TEMP": temp, "TMP": temp, "TMPDIR": temp,
		"GIT_CONFIG_GLOBAL": filepath.Join(home, ".gitconfig"), "GIT_CONFIG_NOSYSTEM": "1",
	}
	var unset []string
	for _, entry := range parent.environment {
		key, _, ok := splitStdioEnvironmentEntry(entry)
		if !ok {
			t.Fatal("unable to remove an unrecognized ambient environment entry")
		}
		unset = append(unset, key)
	}
	return env, unset
}

func trailQualificationRPC(t *testing.T, ctx context.Context, endpoint MCPEndpoint, method string, params json.RawMessage) json.RawMessage {
	t.Helper()
	res, err := endpoint.SendRequest(ctx, &JSONRPCRequest{Jsonrpc: "2.0", ID: json.RawMessage("1"), Method: method, Params: params})
	if err != nil || res == nil || res.Error != nil || !json.Valid(res.Result) {
		t.Fatalf("the original Trail backend refused %s: %v", method, err)
	}
	var tool struct {
		IsError bool `json:"isError"`
	}
	if err := json.Unmarshal(res.Result, &tool); err != nil || tool.IsError {
		t.Fatalf("the original Trail backend returned an unsuccessful %s result", method)
	}
	return res.Result
}
