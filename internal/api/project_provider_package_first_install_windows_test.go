//go:build windows

package api

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const trailFirstInstallManifest = "{\"name\":\"@trailhq/trail-code\",\"version\":\"1.2.3\",\"bin\":{\"trail\":\"cli.js\"}}"

func writeTrailFirstInstallFixture(t *testing.T, root string) string {
	t.Helper()
	return writeTrailPackageArchiveFixture(t, root, trailFirstInstallManifest, "cli.js", "fixture")
}

func writeTrailPackageArchiveFixture(t *testing.T, root, manifest, binPath, binContents string) string {
	t.Helper()
	var raw bytes.Buffer
	zipped := gzip.NewWriter(&raw)
	tarball := tar.NewWriter(zipped)
	type file struct {
		Path string `json:"path"`
		Size int    `json:"size"`
	}
	var files []file
	for _, item := range []struct{ name, content string }{
		{"package.json", manifest},
		{binPath, binContents},
	} {
		if err := tarball.WriteHeader(&tar.Header{Name: "package/" + item.name, Size: int64(len(item.content)), Mode: 0600}); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(tarball, item.content); err != nil {
			t.Fatal(err)
		}
		files = append(files, file{Path: item.name, Size: len(item.content)})
	}
	if err := tarball.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zipped.Close(); err != nil {
		t.Fatal(err)
	}
	digest := sha512.Sum512(raw.Bytes())
	integrity := "sha512-" + base64.StdEncoding.EncodeToString(digest[:])
	report, err := json.Marshal([]map[string]any{{
		"id": "@trailhq/trail-code@1.2.3", "name": "@trailhq/trail-code", "version": "1.2.3",
		"filename": "trailhq-trail-code-1.2.3.tgz", "integrity": integrity, "size": raw.Len(),
		"entryCount": len(files), "files": files,
	}})
	if err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string][]byte{"fixture-tar": raw.Bytes(), "fixture-pack-json": report} {
		if err := os.WriteFile(filepath.Join(root, name), body, 0600); err != nil {
			t.Fatal(err)
		}
	}
	return integrity
}

func trailFixtureReleaseClient(integrity string, latestVersion func() string) *http.Client {
	return trailFixtureReleaseClientForBin(integrity, "cli.js", latestVersion)
}

func trailFixtureReleaseClientForBin(integrity, binPath string, latestVersion func() string) *http.Client {
	return &http.Client{Transport: healthProbeRoundTripper(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodGet || req.URL.String() != projectProviderNPMRegistry+"/@trailhq%2ftrail-code/latest" {
			return nil, errors.New("unexpected release lookup")
		}
		version := latestVersion()
		const metadata = "{\"name\":\"@trailhq/trail-code\",\"version\":\"%s\",\"bin\":{\"trail\":%q},\"dist\":{\"tarball\":\"%s/@trailhq/trail-code/-/trail-code-%s.tgz\",\"integrity\":\"%s\"}}"
		body := fmt.Sprintf(metadata, version, binPath, projectProviderNPMRegistry, version, integrity)
		return &http.Response{StatusCode: http.StatusOK, Request: req, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
}

func TestTrailProjectProviderFirstInstallFromQualifiedArchiveOffline(t *testing.T) {
	for _, scenario := range []struct {
		name, marker, wantState, wantError string
		wantInstall, wantPending           bool
	}{
		{name: "settled", wantState: "prepared", wantInstall: true},
		{name: "shim appeared during pack", marker: "fixture-shim-drift", wantState: "preparation-failed", wantError: "PROJECT_PROVIDER_GLOBAL_SHIM_CONFLICT"},
		{name: "installed bin bytes changed", marker: "fixture-bin-drift", wantState: "committed-unverified", wantError: "PROJECT_PROVIDER_GLOBAL_READBACK_UNVERIFIED", wantInstall: true},
		{name: "npm install exited nonzero", marker: "fixture-install-fail", wantState: "committed-unverified", wantError: "npm install exited with code 17", wantInstall: true},
		{name: "lifecycle approval denied", wantState: "preparation-failed", wantError: "PROJECT_PROVIDER_LIFECYCLE_APPROVAL_REQUIRED"},
		{name: "canceled before install", wantState: "preparation-failed", wantError: "context canceled"},
		{name: "incomplete pack report", wantState: "settlement-pending", wantError: "PROJECT_PROVIDER_PACK_ARCHIVE_UNVERIFIED", wantPending: true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			root, executable := makeTrailPackageFixture(t)
			integrity := writeTrailFirstInstallFixture(t, root)
			if scenario.wantPending {
				if err := os.WriteFile(filepath.Join(root, "fixture-pack-json"), []byte("{}"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if scenario.marker != "" {
				if err := os.WriteFile(filepath.Join(root, scenario.marker), nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			a := NewAPI()
			releaseReads, approvalCalls := 0, 0
			latestVersion := "1.2.3"
			var installRun *globalProjectProviderRun
			a.projectProviderPackageComposition = &projectProviderPackageComposition{
				catalogClient: &http.Client{Transport: healthProbeRoundTripper(func(req *http.Request) (*http.Response, error) {
					const catalog = "{\"schema_version\":\"3\",\"entries\":[" + trailPackageTestRow + "]}"
					return &http.Response{StatusCode: http.StatusOK, Request: req, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(catalog))}, nil
				})},
				releaseClient: trailFixtureReleaseClient(integrity, func() string {
					releaseReads++
					return latestVersion
				}),
				approveLifecycle: func(_ context.Context, release projectProviderRelease) error {
					approvalCalls++
					if release.integrity != integrity || release.name != "@trailhq/trail-code" || release.version != "1.2.3" {
						return errors.New("unexpected release approval input")
					}
					if scenario.name == "lifecycle approval denied" {
						return errors.New("fixture denied lifecycle")
					}
					return nil
				},
				executable: executable, workingDir: root,
				prepareRun: func(ctx context.Context, run *globalProjectProviderRun) error {
					if len(run.args) != 0 && run.args[0] == "install" {
						installRun = run
						if scenario.name == "canceled before install" {
							cancel()
							return ctx.Err()
						}
					}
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
			if result.State != scenario.wantState || result.SettlementComplete == scenario.wantPending ||
				result.CleanupPending != scenario.wantPending || releaseReads != 1 || approvalCalls != 1 {
				t.Fatalf("outcome=%+v issued=%v reads=%d approvals=%d err=%v", result, observation != nil, releaseReads, approvalCalls, err)
			}
			if scenario.wantError == "" {
				if err != nil || observation == nil || !result.Published || !result.ReadbackVerified ||
					result.ResolvedVersion != "1.2.3" || result.VersionState != "current" {
					t.Fatalf("successful install proof: outcome=%+v issued=%v err=%v", result, observation != nil, err)
				}
				if _, _, err = observation.installedPaths(ctx, a); err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), scenario.wantError) || observation != nil || result.ReadbackVerified {
				t.Fatalf("failure proof: outcome=%+v issued=%v err=%v", result, observation != nil, err)
			}
			calls, err := os.ReadFile(filepath.Join(root, "calls"))
			if err != nil {
				t.Fatal(err)
			}
			trail := string(calls)
			hasInstall := strings.Contains(trail, "\ninstall --global -- ")
			if hasInstall != scenario.wantInstall || strings.Contains(trail, "\nview ") ||
				strings.Contains(trail, "\npack ") != (scenario.name != "lifecycle approval denied") {
				t.Fatalf("unexpected invocations: %s", trail)
			}
			closeErr := a.CloseOwnedOperations(context.Background())
			if (closeErr != nil) != scenario.wantPending {
				t.Fatalf("close outcome for pending=%v: %v", scenario.wantPending, closeErr)
			}
			if scenario.marker == "fixture-install-fail" {
				if installRun == nil || !installRun.result.Root.Known || installRun.result.Root.ExitCode != 17 ||
					!installRun.preserved || installRun.id == "" || result.FailureID != installRun.id {
					t.Fatalf("failed install diagnostic did not retain the original process: result=%+v", result)
				}
				for _, stream := range []struct{ role, contents string }{
					{"stdout", "exact install stdout"}, {"stderr", "exact install stderr"},
				} {
					data, err := os.ReadFile(filepath.Join(root, ".mcphub-npm-"+installRun.id+"-"+stream.role))
					if err != nil || string(data) != stream.contents {
						t.Fatalf("original %s = %q, err=%v", stream.role, data, err)
					}
				}
			}
			retryWithNewOwner := func(wantState, wantVersionState, wantFailure string, wantPack bool) {
				t.Helper()
				fresh := NewAPI()
				fresh.projectProviderPackageComposition = a.projectProviderPackageComposition
				freshSelection, err := fresh.selectTrailPackageForPreparation(ctx)
				if err != nil {
					t.Fatal(err)
				}
				previousReads, previousApprovals := releaseReads, approvalCalls
				retry, issued, err := fresh.prepareSelectedTrailPackageObserved(ctx, freshSelection)
				wantIssued := wantFailure == ""
				if (err == nil) != wantIssued || (issued != nil) != wantIssued || retry.State != wantState ||
					retry.VersionState != wantVersionState || retry.FailureID != wantFailure ||
					retry.ReadbackVerified != wantIssued || !retry.SettlementComplete || retry.CleanupPending || retry.Published {
					t.Fatalf("fresh API result=%+v issued=%v err=%v", retry, issued != nil, err)
				}
				nextCalls, err := os.ReadFile(filepath.Join(root, "calls"))
				if err != nil || !bytes.HasPrefix(nextCalls, calls) {
					t.Fatalf("new invocation log unavailable: %v", err)
				}
				tail := string(nextCalls[len(calls):])
				wantPackCalls := 0
				if wantPack {
					wantPackCalls = 1
				}
				if strings.Contains(tail, "install --global") || strings.Contains(tail, "view ") ||
					strings.Count(tail, "pack ") != wantPackCalls || releaseReads != previousReads+1 || approvalCalls != previousApprovals {
					t.Fatalf("fresh reuse invocations: %s (release reads=%d approvals=%d)", tail, releaseReads, approvalCalls)
				}
				calls = nextCalls
				if err := fresh.CloseOwnedOperations(context.Background()); err != nil {
					t.Fatal(err)
				}
			}
			switch scenario.marker {
			case "fixture-bin-drift":
				retryWithNewOwner("preparation-failed", "unknown", "PROJECT_PROVIDER_INSTALLED_RELEASE_MISMATCH", true)
				pkg := filepath.Join(root, "node_modules", "@trailhq", "trail-code")
				if err := os.WriteFile(filepath.Join(pkg, "cli.js"), []byte("fixture"), 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(pkg, "package.json"), []byte(trailFirstInstallManifest+"\n"), 0600); err != nil {
					t.Fatal(err)
				}
				retryWithNewOwner("preparation-failed", "unknown", "PROJECT_PROVIDER_INSTALLED_RELEASE_MISMATCH", true)
			case "":
				if scenario.name == "settled" {
					retryWithNewOwner("already-prepared", "current", "", true)
					latestVersion = "1.2.4"
					retryWithNewOwner("preparation-failed", "update-pending", "PROJECT_PROVIDER_UPDATE_PENDING", false)
				}
			}
			entries, err := os.ReadDir(root)
			if err != nil {
				t.Fatal(err)
			}
			packStages := 0
			for _, entry := range entries {
				if entry.IsDir() && strings.HasSuffix(entry.Name(), "-pack") {
					packStages++
					leaf := filepath.Join(root, entry.Name(), "trailhq-trail-code-1.2.3.tgz")
					if _, err := os.Stat(leaf); err != nil {
						t.Fatalf("retained unresolved artifact: %v", err)
					}
				}
			}
			if (packStages == 1) != scenario.wantPending || packStages > 1 {
				t.Fatalf("retained stages=%d pending=%v", packStages, scenario.wantPending)
			}
		})
	}
}
