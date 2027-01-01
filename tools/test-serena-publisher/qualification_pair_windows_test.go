//go:build windows && serena_qualification

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
	"mcp-local-hub/internal/binaryadmission"
	"mcp-local-hub/internal/process"
)

// Explicit test-only controller. The builder never runs a child test.
// Only caller-selected, independently pinned inputs are executable.
func TestSerenaQualificationPair(t *testing.T) {
	if err := runSerenaPair(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func runSerenaPair(ctx context.Context) (retErr error) {
	mode := os.Getenv("HUB_PAIR")
	if mode != "registration" && mode != "cold" && mode != "maintenance" {
		return errors.New("select registration, cold or maintenance")
	}
	publisher, publisherHash := os.Getenv("HUB_PUBLISHER"), os.Getenv("HUB_PUBLISHER_SHA256")
	fixture, fixtureHash := os.Getenv("HUB_FIXTURE"), os.Getenv("HUB_FIXTURE_SHA256")
	product, productSHA := os.Getenv("HUB_PRODUCT"), os.Getenv("HUB_PRODUCT_SHA256")
	root := os.Getenv("HUB_PAIR_ROOT")
	systemRoot := os.Getenv("SystemRoot")
	runtimePath := os.Getenv("HUB_FIXTURE_UV")
	if !filepath.IsAbs(systemRoot) || runtimePath == "" {
		return errors.New("system root and managed tool path required")
	}
	for _, part := range filepath.SplitList(runtimePath) {
		if !filepath.IsAbs(part) {
			return errors.New("absolute tool directories required")
		}
	}
	if !filepath.IsAbs(root) || filepath.Clean(root) != root || root == filepath.VolumeName(root)+string(filepath.Separator) {
		return errors.New("fresh private work root required")
	}
	var pins []windows.Handle
	defer func() {
		for i := len(pins) - 1; i >= 0; i-- {
			retErr = errors.Join(retErr, windows.CloseHandle(pins[i]))
		}
	}()
	pin := func(path string, directory bool) error {
		if !filepath.IsAbs(path) || filepath.Clean(path) != path {
			return errors.New("canonical absolute input required")
		}
		handles, err := pinOrdinaryPath(path, directory)
		pins = append(pins, handles...)
		return err
	}
	for _, file := range []string{publisher, fixture, product} {
		if err := pin(file, false); err != nil {
			return err
		}
	}
	image, err := os.ReadFile(publisher)
	if err != nil {
		return err
	}
	sha := sha256.Sum256(image)
	if hex.EncodeToString(sha[:]) != publisherHash {
		return errors.New("publisher digest mismatch")
	}
	issuer, err := binaryadmission.ParseWindowsPublisherSourceIdentity(image)
	if err != nil || issuer.Role != binaryadmission.WindowsArtifactRoleSerenaQualification {
		return errors.Join(err, errors.New("source-issued publisher required"))
	}
	var metadata struct {
		Entry struct {
			ProductRoot string `json:"product_root"`
			BuildID     string `json:"build_id"`
			Reverse     string `json:"reverse_projection"`
			LauncherSHA string `json:"canonical_entry_sha256"`
			ProductSHA  string `json:"product_sha256"`
			Epoch       string `json:"source_epoch"`
		} `json:"entry_set"`
	}
	rawMetadata, err := os.ReadFile(fixture)
	if err != nil {
		return err
	}
	metadataSHA := sha256.Sum256(rawMetadata)
	if hex.EncodeToString(metadataSHA[:]) != fixtureHash {
		return errors.New("fixture drift")
	}
	if err = json.Unmarshal(rawMetadata, &metadata); err != nil {
		return err
	}
	m := metadata.Entry
	binding, err := binaryadmission.NewWindowsCanonicalEntryBuildBindingV1(m.BuildID, m.LauncherSHA, m.Reverse)
	if err != nil {
		return err
	}
	entry := filepath.Join(m.ProductRoot, binaryadmission.WindowsCanonicalEntryRelativePathV1)
	targets, err := binaryadmission.CanonicalEntryTargetsV2(entry)
	if err != nil {
		return err
	}

	held, err := binaryadmission.AdmitWindowsCanonicalEntrySetV2(ctx, entry, binding)
	if held != nil {
		defer func() { retErr = errors.Join(retErr, held.VerifyUnchanged(), held.Close()) }()
	}
	if err != nil {
		return err
	}
	if held == nil {
		return errors.New("no retained Product")
	}
	snapshot, err := held.Snapshot()
	if err != nil {
		return err
	}
	identity, err := binaryadmission.ParseWindowsProductIdentityV2(snapshot.IdentityBytes)
	if err != nil {
		return err
	}
	if identity.SourceEpoch != m.Epoch || m.Epoch == "" || snapshot.Product.SHA256 != m.ProductSHA || identity.SourceEpoch != issuer.SourceEpoch || identity.Commit != issuer.Commit {
		return errors.New("Product epoch or digest mismatch")
	}

	admittedInfo, err := os.Stat(targets.ProductPath)
	if err != nil {
		return err
	}
	selectedInfo, err := os.Stat(product)
	if err != nil {
		return err
	}
	if !os.SameFile(admittedInfo, selectedInfo) || !strings.EqualFold(targets.ProductPath, product) || productSHA != m.ProductSHA {
		return errors.New("Product input differs from retained entry")
	}
	if err = pin(filepath.Dir(root), true); err != nil {
		return err
	}
	if err = createPrivateRoot(root); err != nil {
		return err
	}
	if err = pin(root, true); err != nil {
		return err
	}
	for _, leaf := range []string{"state", "home", "appdata", "localappdata", "codex", "cache", "proof"} {
		path := filepath.Join(root, leaf)
		if err = createPrivateRoot(path); err != nil {
			return err
		}
		if err = pin(path, true); err != nil {
			return err
		}
	}
	state := filepath.Join(root, "state")
	phase := func(name, executable, selected, intentSHA string) error {
		if err := held.VerifyUnchanged(); err != nil {
			return err
		}
		if intentSHA == "" {
			entries, err := os.ReadDir(state)
			if err != nil || len(entries) != 0 {
				return errors.Join(err, errors.New("publisher requires pristine state"))
			}
		}
		// The seven-minute qualification fixture covers preparation, its
		// cleanup reserve, profile setup and assertion reporting. Give the
		// test five more seconds to report its own timeout; runStage owns
		// the separate native cleanup deadline.
		const timeout = 7 * time.Minute
		child, cancel := context.WithTimeout(ctx, timeout+5*time.Second)
		defer cancel()
		tmp := root
		profile := filepath.Join(root, "home")
		systemBin := filepath.Join(systemRoot, "System32")
		cmd := exec.Command(executable, "-test.v", "-test.run=^"+selected+"$", "-test.count=1", "-test.timeout="+timeout.String())
		cmd.Dir = root
		cmd.Env = []string{
			"SYSTEMROOT=" + systemRoot,
			"WINDIR=" + systemRoot,
			"SYSTEMDRIVE=" + filepath.VolumeName(systemRoot),
			"COMSPEC=" + filepath.Join(systemBin, "cmd.exe"),
			"PATH=" + systemBin + ";" + runtimePath,
			"PATHEXT=.EXE",
			"TEMP=" + tmp,
			"TMP=" + tmp,
			"TMPDIR=" + tmp,
			"HOME=" + profile,
			"USERPROFILE=" + profile,
			"HOMEDRIVE=" + filepath.VolumeName(profile),
			"HOMEPATH=" + strings.TrimPrefix(profile, filepath.VolumeName(profile)),
			"APPDATA=" + filepath.Join(root, "appdata"),
			"LOCALAPPDATA=" + filepath.Join(root, "localappdata"),
			"CODEX_HOME=" + filepath.Join(root, "codex"),
			"XDG_CACHE_HOME=" + filepath.Join(root, "cache"),
			"GOPROXY=off",
			"GOENV=off",
			"GOTELEMETRY=off",
			"UV_OFFLINE=1",
			"MCPHUB_E2E_SCHEDULER=none",
			"MCPHUB_SUPPRESS_BROWSER_LAUNCH=1",
			"MCPHUB_SERENA_QUALIFICATION_RUN_ROOT=" + root,
			"MCPHUB_STATE_DIR_OVERRIDE=" + state,
			"MCPHUB_CANONICAL_COMMAND_FIXTURE=" + fixture,
			"MCPHUB_CANONICAL_COMMAND_FIXTURE_REQUIRED=1",
		}

		if intentSHA != "" {
			cmd.Env = append(cmd.Env, "MCPHUB_SERENA_COLD_INTENT_SHA256="+intentSHA)
		}
		if err := runStage(child, root, name, cmd); err != nil {
			return err
		}
		if err := errors.Join(child.Err(), held.VerifyUnchanged()); err != nil {
			return err
		}
		return receiveSerenaPhase(root, name, selected)
	}
	if mode == "registration" {
		if err = phase("product", product, "TestWorkspaceRegisterSerena_ProductSelfAdmission", ""); err != nil {
			return fmt.Errorf("self admission: %w", err)
		}
		return phase("registration", publisher, "TestWorkspaceRegisterSerena_SourceQualifiedPublisherToTerminalFrame", "")
	}
	first, second := "TestMigrateSerena_CallsInstallParsedManifest_NotDiskWrite", "TestSerenaColdWorkspaceConsumer"
	if mode == "maintenance" {
		first, second = "TestSerenaMaintenanceWithRealPreparation", "TestSerenaMaintenanceAfterPublisherExit"
	}
	if err = phase("migration", publisher, first, ""); err != nil {
		return fmt.Errorf("migration: %w", err)
	}
	raw, err := os.ReadFile(filepath.Join(state, "supervisor-intent.json"))
	if err != nil {
		return err
	}
	digest := sha256.Sum256(raw)
	return phase("cold", publisher, second, hex.EncodeToString(digest[:]))
}

func receiveSerenaPhase(root, name, selected string) error {
	proof, err := os.ReadFile(filepath.Join(root, "proof", name+".settlement.json"))
	if err != nil {
		return err
	}
	var r struct {
		Native   process.ContainedNativeSnapshot
		IO       process.ContainedIOSettlement
		Root     process.ContainedRootIdentity
		RootWait bool `json:"root_wait_known"`
		Exit     *int `json:"exit_code"`
		Complete bool `json:"process_and_io_complete"`
	}
	if err = json.Unmarshal(proof, &r); err != nil {
		return err
	}
	native := r.Native
	if !r.Complete || !r.Root.Known || !r.RootWait || r.Exit == nil || *r.Exit != 0 ||
		native.TerminalAction != "not-requested" || native.InitialTotal < 1 || !native.AccountingKnown || !native.MembersExited || !native.HandlesClosed || native.FinalActive != 0 || !r.IO.Stdout.EOF || !r.IO.Stderr.EOF {
		return errors.New("incomplete original child settlement")
	}
	transcript, err := os.ReadFile(filepath.Join(root, "proof", name+".stdout.log"))
	if err != nil {
		return err
	}
	runs, matches := 0, 0
	for _, line := range strings.Split(string(transcript), "\n") {
		line = strings.TrimSpace(line)
		if line == "=== RUN   "+selected {
			runs++
		}
		if strings.HasPrefix(line, "--- PASS: "+selected+" (") {
			matches++
		}
		if strings.HasPrefix(line, "--- SKIP:") || strings.HasPrefix(line, "--- FAIL:") {
			return errors.New("case did not pass")
		}
	}
	if runs != 1 || matches != 1 || !strings.HasSuffix(strings.TrimSpace(string(transcript)), "\nPASS") {
		return errors.New("missing exact test result")
	}

	return nil
}

// The second phase must not accept a different directory at the same path.
func TestSerenaPairRetainsStateDirectory(t *testing.T) {
	parent := t.TempDir()
	path, other := filepath.Join(parent, "state"), filepath.Join(parent, "other")
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	pins, err := pinOrdinaryPath(path, true)
	if err != nil {
		t.Fatal(err)
	}
	tmp := filepath.Join(path, "pending")
	if err := os.WriteFile(tmp, []byte("ready"), 0600); err != nil {
		t.Error(err)
	} else if err = os.Rename(tmp, filepath.Join(path, "published")); err != nil {
		t.Errorf("pinned directory refused child publication: %v", err)
	}
	moved := os.Rename(path, other)
	for i := len(pins) - 1; i >= 0; i-- {
		if err := windows.CloseHandle(pins[i]); err != nil {
			t.Error(err)
		}
	}
	if moved == nil {
		t.Fatal("retained directory could be renamed")
	}
	if !errors.Is(moved, windows.ERROR_SHARING_VIOLATION) && !errors.Is(moved, windows.ERROR_ACCESS_DENIED) {
		t.Fatalf("unexpected rename failure: %v", moved)
	}
	if err := os.Rename(path, other); err != nil {
		t.Fatalf("directory still pinned after release: %v", err)
	}
}
