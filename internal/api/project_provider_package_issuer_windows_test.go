//go:build windows

package api

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"mcp-local-hub/internal/process"
)

// This offline executable implements the observed npm read commands. Every
// invocation is recorded in its private fixture root.
const trailPackageFixtureProgram = `package main

import ("bytes"; "fmt"; "os"; "path/filepath"; "slices"; "strings")

func main() {
	calls, err := os.OpenFile("calls", os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil { panic(err) }
	if _, err = fmt.Fprintln(calls, strings.Join(os.Args[1:], " ")); err != nil { panic(err) }
	if err = calls.Close(); err != nil { panic(err) }
	root, err := filepath.Abs("node_modules")
	if err != nil { panic(err) }
	switch os.Args[1] {
	case "root":
		fmt.Println(root)
	case "prefix":
		fmt.Println(filepath.Dir(root))
	case "list":
		_, err := os.Stat(filepath.Join(root, "@trailhq", "trail-code", "package.json"))
		if os.IsNotExist(err) { fmt.Print("{}"); os.Exit(1) }
		if err != nil { panic(err) }
		fmt.Print("{\"dependencies\":{\"@trailhq/trail-code\":{\"version\":\"1.2.3\"}}}")
	case "pack":
		if len(os.Args) != 7 || !slices.Equal(os.Args[1:6], []string{"pack", "@trailhq/trail-code@1.2.3", "--json", "--ignore-scripts", "--pack-destination"}) || !filepath.IsAbs(os.Args[6]) {
			os.Exit(3)
		}
		raw, err := os.ReadFile("fixture-tar")
		if err != nil { panic(err) }
		if err := os.WriteFile(filepath.Join(os.Args[6], "trailhq-trail-code-1.2.3.tgz"), raw, 0600); err != nil { panic(err) }
		report, err := os.ReadFile("fixture-pack-json")
		if err != nil { panic(err) }
		if _, err := os.Stat("fixture-shim-drift"); err == nil {
			if err := os.WriteFile("trail.cmd", []byte("foreign"), 0600); err != nil { panic(err) }
		}
		fmt.Print(string(report))
	case "install":
		if len(os.Args) != 5 || !slices.Equal(os.Args[1:4], []string{"install", "--global", "--"}) || !filepath.IsAbs(os.Args[4]) {
			os.Exit(4)
		}
		raw, err := os.ReadFile(os.Args[4])
		if err != nil { panic(err) }
		expected, err := os.ReadFile("fixture-tar")
		if err != nil || !bytes.Equal(raw, expected) { os.Exit(5) }
		if _, err := os.Stat("fixture-install-fail"); err == nil {
			fmt.Print("exact install stdout")
			fmt.Fprint(os.Stderr, "exact install stderr")
			os.Exit(17)
		}
		pkg := filepath.Join(root, "@trailhq", "trail-code")
		if err := os.MkdirAll(pkg, 0700); err != nil { panic(err) }
		if err := os.WriteFile(filepath.Join(pkg,"package.json"), []byte(` + "`" + `{"name":"@trailhq/trail-code","version":"1.2.3","bin":{"trail":"cli.js"}}` + "`" + `), 0600); err != nil { panic(err) }
		bin := []byte("fixture")
		if _, err := os.Stat("fixture-bin-drift"); err == nil { bin = []byte("changed") }
		if err := os.WriteFile(filepath.Join(pkg,"cli.js"), bin, 0600); err != nil { panic(err) }
	default:
		os.Exit(2)
	}
}`

func makeTrailPackageFixture(t *testing.T) (root, executable string) {
	t.Helper()
	root = hardenedTempDir(t)
	executable = filepath.Join(root, "fixture.exe")
	source := filepath.Join(root, "fixture.go")
	if err := os.WriteFile(source, []byte(trailPackageFixtureProgram), 0600); err != nil {
		t.Fatal(err)
	}
	goExecutable, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	deadline, ok := t.Deadline()
	if !ok {
		t.Fatal("fixture build requires the parent test deadline")
	}
	ctx, cancel := context.WithDeadline(context.Background(), deadline.Add(-process.RetainedTerminationAllowance()))
	defer cancel()
	build := exec.Command(goExecutable, "build", "-o", executable, source)
	build.Dir = root
	build.Env = append(os.Environ(), "GOPROXY=off", "GOWORK=off")
	// Preserve the existing issuer fixture's per-stream build budget.
	const streamBudget = 8 * 1024 * 1024
	result, err := process.RunStrictlyContained(ctx, process.StrictRunInvocation{
		Command: build, Input: []byte{}, InputLimit: streamBudget,
		StdoutLimit: streamBudget, StderrLimit: streamBudget,
	})
	if err != nil || result.SettledExit == nil || result.SettledExit.ExitCode != 0 ||
		result.SettledExit.TimedOut || result.Stdout.Truncated || result.Stderr.Truncated {
		t.Fatalf("offline fixture build: error=%v exit=%+v stdout=%s stderr=%s",
			err, result.SettledExit, result.Stdout.Prefix, result.Stderr.Prefix)
	}
	return root, executable
}

func TestTrailProjectProviderIssuesSettledObservationOffline(t *testing.T) {
	root, executable := makeTrailPackageFixture(t)
	integrity := writeTrailFirstInstallFixture(t, root)
	pkg := filepath.Join(root, "node_modules", "@trailhq", "trail-code")
	if err := os.MkdirAll(pkg, 0700); err != nil {
		t.Fatal(err)
	}
	manifest, bin := filepath.Join(pkg, "package.json"), filepath.Join(pkg, "cli.js")
	const manifestBytes = `{"name":"@trailhq/trail-code","version":"1.2.3","bin":{"trail":"cli.js"}}`
	const binBytes = "fixture"
	if err := os.WriteFile(manifest, []byte(manifestBytes), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bin, []byte(binBytes), 0600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a := NewAPI()
	if selection, err := a.selectTrailPackageForPreparation(ctx); selection != nil || !errors.Is(err, errProjectProviderNativeHeld) {
		t.Fatalf("default native hold: selection=%v err=%v", selection != nil, err)
	}
	a.projectProviderPackageComposition = &projectProviderPackageComposition{
		catalogClient: &http.Client{Transport: healthProbeRoundTripper(func(req *http.Request) (*http.Response, error) {
			const catalog = `{"schema_version":"3","entries":[` + trailPackageTestRow + `]}`
			return &http.Response{
				StatusCode: http.StatusOK, Request: req, Header: make(http.Header),
				Body: io.NopCloser(strings.NewReader(catalog)),
			}, nil
		})},
		releaseClient: trailFixtureReleaseClient(integrity, func() string { return "1.2.3" }),
		executable:    executable,
		workingDir:    root,
		prepareRun: func(ctx context.Context, run *globalProjectProviderRun) error {
			if err := run.openCaptureRoot(ctx, root); err != nil {
				return err
			}
			return run.createFiles(ctx, root)
		},
	}

	selection, err := a.selectTrailPackageForPreparation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	result, observation, err := a.prepareSelectedTrailPackageObserved(ctx, selection)
	if err != nil || observation == nil || result.State != "already-prepared" ||
		!result.ReadbackVerified || !result.SettlementComplete || result.CleanupPending || result.Published ||
		result.ResolvedVersion != "1.2.3" || result.VersionState != "current" {
		t.Fatalf("installed observation: result=%+v issued=%v err=%v", result, observation != nil, err)
	}
	checked, err := observation.recheckFiles(ctx)
	if err != nil {
		t.Fatalf("recheck original files: %v", err)
	}
	binDigest := fmt.Sprintf("%x", sha256.Sum256([]byte(binBytes)))
	if inspection := checked.inspection; inspection == nil || inspection == observation.read.metadata.inspection ||
		string(inspection.manifestBytes) != manifestBytes || inspection.binSHA != binDigest || inspection.binBytes != int64(len(binBytes)) {
		t.Fatal("recheck did not return a fresh inspection of the original manifest and bin contents")
	}
	gotManifest, gotBin, err := observation.installedPaths(ctx, a)
	if err != nil || gotManifest != manifest || gotBin != bin {
		t.Fatalf("original installed paths: manifest=%q bin=%q err=%v", gotManifest, gotBin, err)
	}
	copyObservation := *observation
	if err := copyObservation.validateOriginal(ctx, a); err == nil {
		t.Fatal("a copied observation retained authority")
	}
	if err := observation.validateOriginal(ctx, NewAPI()); err == nil {
		t.Fatal("an unrelated API could use the observation")
	}
	foreign, cancelForeign := context.WithCancel(ctx)
	defer cancelForeign()
	if err := observation.validateOriginal(foreign, a); err == nil {
		t.Fatal("an unrelated invocation could use the observation")
	}
	assertChanged := func(t *testing.T) {
		t.Helper()
		const changed = "PROJECT_SERVICE_INSTALLED_PACKAGE_CHANGED"
		if checked, err := observation.recheckFiles(ctx); err == nil || !strings.Contains(err.Error(), changed) || checked != (globalProjectProviderMetadata{}) {
			t.Fatalf("a changed package returned an accepted inspection: %v", err)
		}
		if gotManifest, gotBin, err := observation.installedPaths(ctx, a); err == nil || !strings.Contains(err.Error(), changed) || gotManifest != "" || gotBin != "" {
			t.Fatalf("a changed package returned installed paths: manifest=%q bin=%q err=%v", gotManifest, gotBin, err)
		}
	}
	t.Run("changed contents", func(t *testing.T) {
		if err := os.WriteFile(bin, []byte("changed"), 0600); err != nil {
			t.Fatal(err)
		}
		assertChanged(t)
	})
	t.Run("same bytes on a different file", func(t *testing.T) {
		if err := os.Rename(bin, filepath.Join(root, "previous-cli.js")); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(bin, []byte(binBytes), 0600); err != nil {
			t.Fatal(err)
		}
		assertChanged(t)
	})
	for _, path := range []string{manifest, bin, pkg} {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	a.projectProviderPackageComposition.releaseClient = nil
	selection, err = a.selectTrailPackageForPreparation(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// Getting to the write boundary with a genuinely absent package must not
	// launch an install before the exact release and integrity are admitted.
	result, observation, err = a.prepareSelectedTrailPackageObserved(ctx, selection)
	if !errors.Is(err, errProjectProviderReleaseHeld) || observation != nil ||
		result.State != "preparation-failed" || result.Published || !result.SettlementComplete ||
		result.CleanupPending || result.FailureID != errProjectProviderReleaseHeld.Error() {
		t.Fatalf("immutable release hold: result=%+v issued=%v err=%v", result, observation != nil, err)
	}
	if err := a.CloseOwnedOperations(ctx); err != nil {
		t.Fatalf("settle original API: %v", err)
	}
	calls, err := os.ReadFile(filepath.Join(root, "calls"))
	if err != nil {
		t.Fatal(err)
	}
	const rootCall = "root --global --loglevel=silent"
	const listCall = "list --global @trailhq/trail-code --depth=0 --json --loglevel=silent"
	const prefixCall = "prefix --global --loglevel=silent"
	const packCall = "pack @trailhq/trail-code@1.2.3 --json --ignore-scripts --pack-destination "
	got := strings.Split(strings.TrimSpace(string(calls)), "\n")
	want := []string{rootCall, listCall, packCall, rootCall, listCall, rootCall, listCall, prefixCall, rootCall, prefixCall, listCall}
	if len(got) != len(want) || !strings.HasPrefix(got[2], packCall) ||
		!reflect.DeepEqual(got[:2], want[:2]) || !reflect.DeepEqual(got[3:], want[3:]) {
		t.Fatalf("original invocation order: got %q, want %q", got, want)
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".mcphub-npm-") {
			t.Errorf("unsettled capture %q", entry.Name())
		}
	}
}
