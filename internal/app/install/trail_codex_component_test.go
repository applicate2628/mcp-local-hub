package install

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestTrailCodexComponentRepairsPrivateProfile(t *testing.T) {
	packageRoot := os.Getenv("MCPHUB_TEST_TRAIL_CODEX_PACKAGE")
	node := os.Getenv("MCPHUB_TEST_TRAIL_CODEX_NODE")
	if packageRoot == "" && node == "" {
		t.Skip("requires an admitted local Trail package and Node executable")
	}
	if !filepath.IsAbs(packageRoot) || !filepath.IsAbs(node) {
		t.Fatal("both opt-in fixture paths must be absolute")
	}
	packageRoot, node = filepath.Clean(packageRoot), filepath.Clean(node)
	metadataPath := filepath.Join(packageRoot, "package.json")
	metadataBytes := readTrailCodexTestFile(t, metadataPath)
	var metadata struct {
		Name    string `json:"name"`
		Version string `json:"version"`
	}
	if json.Unmarshal(metadataBytes, &metadata) != nil || metadata.Name != "@trailhq/trail-code" || metadata.Version == "" {
		t.Fatal("opt-in package fixture has no official Trail release identity")
	}
	if info, err := os.Stat(node); err != nil || !info.Mode().IsRegular() {
		t.Fatalf("opt-in Node executable is unavailable: %v", err)
	}

	root := t.TempDir()
	home := filepath.Join(root, "home")
	codexHome := filepath.Join(home, ".codex")
	trailHome := filepath.Join(home, ".trail")
	priorPackage := filepath.Join(root, "prior-package")
	priorDist := filepath.Join(priorPackage, "dist", "claude")
	hooks := filepath.Join(codexHome, "hooks.json")
	config := filepath.Join(codexHome, "config.toml")
	shim := filepath.Join(codexHome, "hooks", "graft", "graft-hooks.cjs")
	hint := filepath.Join(trailHome, "install.json")
	if err := os.MkdirAll(filepath.Dir(shim), 0700); err != nil {
		t.Fatal(err)
	}
	writeTrailCodexTestFile(t, filepath.Join(priorPackage, "package.json"), []byte(`{"name":"@trailhq/trail-code","version":"0.0.0"}`))
	for _, entry := range []string{"hooks.js", "pre-bash.js"} {
		writeTrailCodexTestFile(t, filepath.Join(priorDist, entry), []byte("export {};\n"))
	}
	registration := trailCodexHookTestRegistrations(t, shim)
	configBytes := []byte("# private fixture profile\n")
	oldHint, err := json.MarshalIndent(map[string]string{"claudeDist": priorDist}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	writeTrailCodexTestFile(t, hooks, registration)
	writeTrailCodexTestFile(t, config, configBytes)
	writeTrailCodexTestFile(t, hint, oldHint)

	release := ProviderUpdateRelease{Source: packageRoot, Version: metadata.Version}
	pin := ProviderUpdatePackage{Installation: packageRoot, Current: release, Target: release, Qualified: true, Exclusive: true, Settled: true}
	scope := TrailCodexHookScope{
		Home: home, TrailHome: trailHome, PackageRoot: packageRoot,
		HooksPath: hooks, HooksRealPath: hooks, ShimPath: shim, HintPath: hint, PriorDist: priorDist,
	}
	checkProfile := func() {
		t.Helper()
		if !bytes.Equal(readTrailCodexTestFile(t, hooks), registration) || !bytes.Equal(readTrailCodexTestFile(t, config), configBytes) {
			t.Fatal("component wrote to the private Codex configuration or hook registrations")
		}
	}
	base := ProviderUpdateOwner{
		ObservePackage:     func(context.Context) (ProviderUpdatePackage, error) { return pin, nil },
		RequiredComponents: []string{},
	}
	type admissionContextKey struct{}
	terminalRefusal := errors.New("fixture admission no longer current at release")
	preparations, observations := 0, 0
	lastAdmission, activeAdmission := 0, 0
	trustedFixture, dispatchedFixture := false, false
	owner, err := WithTrailCodexHooks(base, TrailCodexHookAdmission{
		Installation: packageRoot, Release: release, NodeExecutable: node, Scope: scope,
		WithAdmission: func(ctx context.Context, writing bool, run func(context.Context) error) error {
			checkProfile()
			if writing {
				preparations++
			}
			lastAdmission++
			activeAdmission = lastAdmission
			defer func() { activeAdmission = 0 }()
			before := observations
			err := run(context.WithValue(ctx, admissionContextKey{}, activeAdmission))
			if observations == before {
				return err
			}
			switch {
			case !trustedFixture:
				if !errors.Is(err, ErrTrailCodexHookTrustPending) {
					t.Fatalf("admission callback did not expose pending trust: %v", err)
				}
			case !dispatchedFixture:
				if !errors.Is(err, ErrTrailCodexHookDispatchUnverified) {
					t.Fatalf("admission callback did not expose unverified dispatch: %v", err)
				}
			default:
				if err != nil {
					t.Fatalf("fixture's exact positive evidence failed before the terminal check: %v", err)
				}
				return terminalRefusal
			}
			return err
		},
		ObserveDispatch: func(ctx context.Context) (TrailCodexHookDispatchEvidence, error) {
			if activeAdmission == 0 || ctx.Value(admissionContextKey{}) != activeAdmission {
				t.Fatal("dispatch observation escaped its active admission or derived context")
			}
			observations++
			return TrailCodexHookDispatchEvidence{
				Installation: packageRoot, Release: release, Scope: scope, Trusted: trustedFixture, Dispatched: dispatchedFixture,
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("admit the private Trail hook component: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	preview, err := owner.SettleProviderComponents(ctx, ProviderUpdateOptions{}, pin)
	if err != nil || !slices.Equal(preview, []ProviderUpdateComponentResult{{Name: TrailCodexHooksComponent, State: ProviderUpdateComponentUnverified}}) || preparations != 0 || observations != 0 {
		t.Fatalf("private hook preview = %+v, %v, preparations=%d observations=%d", preview, err, preparations, observations)
	}
	if _, err := os.Lstat(shim); !errors.Is(err, os.ErrNotExist) || !bytes.Equal(readTrailCodexTestFile(t, hint), oldHint) {
		t.Fatal("preview changed the original hint or created the missing shim")
	}
	checkProfile()
	settled, err := owner.SettleProviderComponents(ctx, ProviderUpdateOptions{Apply: true}, pin)
	wantPending := ProviderUpdateComponentResult{Name: TrailCodexHooksComponent, State: ProviderUpdateComponentUnverified, PrepareAttempted: true}
	if !errors.Is(err, ErrTrailCodexHookTrustPending) || !slices.Equal(settled, []ProviderUpdateComponentResult{wantPending}) || preparations != 1 || observations == 0 {
		t.Fatalf("private hook repair = %+v, %v, preparations=%d observations=%d", settled, err, preparations, observations)
	}
	shimBytes := readTrailCodexTestFile(t, shim)
	hintBytes := readTrailCodexTestFile(t, hint)
	var installedHint struct {
		ClaudeDist string `json:"claudeDist"`
	}
	if json.Unmarshal(hintBytes, &installedHint) != nil || filepath.Clean(installedHint.ClaudeDist) != filepath.Join(packageRoot, "dist", "claude") || bytes.Equal(hintBytes, oldHint) {
		t.Fatal("prepared hook did not select the admitted package distribution")
	}
	checkProfile()

	// Simulate trust evidence alone. Host dispatch still requires an actual
	// Codex event, outside this filesystem preparation fixture.
	trustedFixture = true
	settled, err = owner.SettleProviderComponents(ctx, ProviderUpdateOptions{Apply: true}, pin)
	wantPending.PrepareAttempted = false
	if !errors.Is(err, ErrTrailCodexHookDispatchUnverified) || !slices.Equal(settled, []ProviderUpdateComponentResult{wantPending}) || preparations != 1 {
		t.Fatalf("private hook repeat = %+v, %v, preparations=%d", settled, err, preparations)
	}

	// Even synthetic positive host evidence has no effect if its admission
	// owner refuses at the terminal check.
	dispatchedFixture = true
	settled, err = owner.SettleProviderComponents(ctx, ProviderUpdateOptions{Apply: true}, pin)
	if !errors.Is(err, terminalRefusal) || !slices.Equal(settled, []ProviderUpdateComponentResult{wantPending}) || preparations != 1 {
		t.Fatalf("refused terminal admission = %+v, %v, preparations=%d", settled, err, preparations)
	}
	if !bytes.Equal(readTrailCodexTestFile(t, shim), shimBytes) || !bytes.Equal(readTrailCodexTestFile(t, hint), hintBytes) || !bytes.Equal(readTrailCodexTestFile(t, metadataPath), metadataBytes) {
		t.Fatal("repeat changed hook artifacts or package metadata")
	}
	checkProfile()
	var files []string
	if err := filepath.WalkDir(codexHome, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		relative, err := filepath.Rel(codexHome, path)
		if err == nil {
			files = append(files, filepath.ToSlash(relative))
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(files, []string{"config.toml", "hooks/graft/graft-hooks.cjs", "hooks.json"}) {
		t.Fatalf("unexpected files under private Codex home: %v", files)
	}
}

func trailCodexHookTestRegistrations(t *testing.T, shim string) []byte {
	t.Helper()
	type handler struct {
		Type    string `json:"type"`
		Command string `json:"command"`
	}
	type registration struct {
		Matcher string    `json:"matcher,omitempty"`
		Hooks   []handler `json:"hooks"`
	}
	entry := func(matcher, arg string) registration {
		command := fmt.Sprintf(`node "%s" %s || exit 0`, filepath.ToSlash(shim), arg)
		return registration{Matcher: matcher, Hooks: []handler{{Type: "command", Command: command}}}
	}
	data, err := json.MarshalIndent(struct {
		Hooks map[string][]registration `json:"hooks"`
	}{Hooks: map[string][]registration{
		"SessionStart":     {entry("startup|resume|clear|compact", "session-start")},
		"UserPromptSubmit": {entry("", "prompt")},
		"PostToolUse":      {entry("apply_patch|Write|Edit|MultiEdit", "post-edit"), entry("Bash", "codex-post-bash")},
		"PreToolUse":       {entry("Bash", "pre-bash")},
		"Stop":             {entry("", "stop")},
	}}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func writeTrailCodexTestFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
}

func readTrailCodexTestFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}
